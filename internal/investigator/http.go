// Package investigator is the reference first-responder investigator: a separate, optional process that, when an
// incident opens, gathers the evidence an engineer would otherwise collect by hand (metrics around the start time,
// pod state, error logs, recent deploys) and posts it to the incident.
//
// It is deliberately small in what it can do:
//
//   - Read-only by construction. Every connector sends GET requests only, to one fixed base address, with a
//     credential that should itself be read-only (a Kubernetes role with get/list/watch, a metrics query user). A
//     manipulated model could therefore not change anything even if it tried.
//   - Alert and log text is untrusted. It is redacted, fenced as data in any prompt, and a model's output is used
//     for two things only: choosing among a fixed list of read tools, and a summary a person reads. It cannot call
//     anything that writes.
//   - Everything is bounded: calls per incident, time per call and per investigation, bytes read, items posted.
//   - Every finding carries the query that produced it, and the server labels it machine-gathered.
package investigator

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

const (
	maxBody     = 256 << 10 // bytes read from any connector
	callTimeout = 10 * time.Second
)

// readOnly is the only way a connector talks to the network: GET requests to a fixed base address. A request of any
// other method is refused before it is sent, whatever calls it.
type readOnly struct {
	base   *url.URL
	header http.Header
	client *http.Client
}

func newReadOnly(base string, header http.Header, client *http.Client) (*readOnly, error) {
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("address must be an http(s) URL")
	}
	if client == nil {
		client = &http.Client{}
	}
	c := *client
	c.Timeout = callTimeout
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse } // never follow a redirect elsewhere
	return &readOnly{base: u, header: header, client: &c}, nil
}

// get fetches base+path with the given query. path is built by the connector from fixed segments and validated
// names, never from model text.
func (r *readOnly) get(ctx context.Context, path string, q url.Values) ([]byte, error) {
	u := *r.base
	u.Path = u.Path + path
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	if req.Method != http.MethodGet {
		return nil, errors.New("only GET requests are made")
	}
	for k, v := range r.header {
		req.Header[k] = v
	}
	req.Header.Set("Accept", "application/json")
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, errors.New("the service could not be reached or did not answer in time")
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, errors.New("the answer could not be read")
	}
	if len(b) > maxBody {
		return nil, fmt.Errorf("the answer is larger than %d KiB; ask for less", maxBody>>10)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("answered HTTP %d", resp.StatusCode)
	}
	return b, nil
}
