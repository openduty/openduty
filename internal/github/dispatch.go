package github

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
)

// Targets are operator-approved. A tenant-created webhook route alone cannot
// authorize executing code with a GitHub App installation.
type Target struct {
	Org          string `json:"org_id,omitempty"`
	Installation int64  `json:"installation_id"`
	Repo         string `json:"repository"`
	Workflow     string `json:"workflow"`
	Ref          string `json:"ref"`
}

var filename = regexp.MustCompile(`^[a-zA-Z0-9_-][a-zA-Z0-9_.-]*\.ya?ml$`)

func (t Target) Valid() bool {
	return t.Installation > 0 && repoRE.MatchString(t.Repo) && filename.MatchString(t.Workflow) && t.Ref != ""
}

// Dispatch returns a run ID or a failure category. Never retry a lost response
// after sending a POST: GitHub does not offer a dispatch idempotency key.
func (c *Client) Dispatch(ctx context.Context, t Target, inputs map[string]string) (int64, string) {
	if c == nil || !t.Valid() {
		return 0, "not_configured"
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	jwt, err := c.appJWT(time.Now())
	if err != nil {
		return 0, "authentication_failed"
	}
	client := *c.http()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	post := func(path, token string, data any) (int, []byte, bool) {
		b, err := json.Marshal(data)
		if err != nil {
			return 0, nil, false
		}
		var wrote atomic.Bool
		trace := &httptrace.ClientTrace{WroteHeaders: func() { wrote.Store(true) }}
		req, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), "POST", c.base()+path, bytes.NewReader(b))
		if err != nil {
			return 0, nil, false
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("X-GitHub-Api-Version", "2026-03-10")
		res, err := client.Do(req)
		if err != nil {
			return 0, nil, wrote.Load()
		}
		defer res.Body.Close()
		body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
		if err != nil {
			return res.StatusCode, nil, true
		}
		return res.StatusCode, body, true
	}
	code, b, _ := post(fmt.Sprintf("/app/installations/%d/access_tokens", t.Installation), jwt, map[string]any{
		"repositories": []string{t.Repo[strings.Index(t.Repo, "/")+1:]}, "permissions": map[string]string{"actions": "write"},
	})
	var auth struct{ Token string }
	if code != 201 || json.Unmarshal(b, &auth) != nil || auth.Token == "" {
		return 0, "authentication_failed"
	}
	code, b, sent := post("/repos/"+t.Repo+"/actions/workflows/"+t.Workflow+"/dispatches", auth.Token, map[string]any{"ref": t.Ref, "inputs": inputs})
	var run struct {
		ID int64 `json:"workflow_run_id"`
	}
	switch {
	case code == 200 && json.Unmarshal(b, &run) == nil && run.ID > 0:
		return run.ID, ""
	case !sent || code == 429 || code == 503:
		return 0, "unavailable"
	case code >= 400 && code < 500:
		return 0, "rejected"
	default:
		return 0, "dispatch_uncertain"
	}
}
