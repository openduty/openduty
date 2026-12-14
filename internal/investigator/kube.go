package investigator

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/openduty/openduty/internal/redact"
)

// Kube reads pod state and warning events through the Kubernetes API with a read-only service account (a Role with
// get, list and watch on pods and events, nothing else). Namespaces and pod names come from alert labels and are
// checked against the DNS-1123 name rules, so they cannot reach any other path.
type Kube struct {
	api *readOnly
}

// NewKube builds the connector. tokenFile and caFile default to the in-cluster service account.
func NewKube(base, tokenFile, caFile string) (*Kube, error) {
	if tokenFile == "" {
		tokenFile = "/var/run/secrets/kubernetes.io/serviceaccount/token"
	}
	if caFile == "" {
		caFile = "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt"
	}
	tok, err := os.ReadFile(tokenFile)
	if err != nil {
		return nil, fmt.Errorf("kubernetes token: %w", err)
	}
	client := &http.Client{}
	if pem, err := os.ReadFile(caFile); err == nil {
		pool := x509.NewCertPool()
		pool.AppendCertsFromPEM(pem)
		client.Transport = &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}
	}
	h := http.Header{}
	h.Set("Authorization", "Bearer "+strings.TrimSpace(string(tok)))
	r, err := newReadOnly(base, h, client)
	if err != nil {
		return nil, err
	}
	return &Kube{api: r}, nil
}

func (k *Kube) Tools() []Tool {
	return []Tool{
		{Name: "kube_pods", Desc: "State, restarts and last termination reason of the pods in a namespace",
			Args: map[string]string{"namespace": "a namespace", "pod": "optional pod name prefix"}},
		{Name: "kube_events", Desc: "Recent warning events in a namespace",
			Args: map[string]string{"namespace": "a namespace", "object": "optional object name prefix"}},
	}
}

func (k *Kube) Call(ctx context.Context, c Call, at time.Time) (Finding, error) {
	ns, prefix := c.Args["namespace"], c.Args["pod"]
	if c.Tool == "kube_events" {
		prefix = c.Args["object"]
	}
	if !dns1123.MatchString(ns) || (prefix != "" && !dns1123.MatchString(prefix)) {
		return Finding{}, fmt.Errorf("namespace and name must be valid Kubernetes names")
	}
	switch c.Tool {
	case "kube_pods":
		return k.pods(ctx, ns, prefix)
	case "kube_events":
		return k.events(ctx, ns, prefix)
	}
	return Finding{}, fmt.Errorf("unknown tool")
}

func (k *Kube) pods(ctx context.Context, ns, prefix string) (Finding, error) {
	f := Finding{Title: "Pods in " + ns, Source: "kubernetes", Query: "GET /api/v1/namespaces/" + ns + "/pods"}
	body, err := k.api.get(ctx, "/api/v1/namespaces/"+ns+"/pods", url.Values{"limit": {"200"}})
	if err != nil {
		return f, err
	}
	var out struct {
		Items []struct {
			Metadata struct{ Name string } `json:"metadata"`
			Status   struct {
				Phase             string `json:"phase"`
				ContainerStatuses []struct {
					Name         string `json:"name"`
					Ready        bool   `json:"ready"`
					RestartCount int    `json:"restartCount"`
					State        struct {
						Waiting *struct{ Reason string } `json:"waiting"`
					} `json:"state"`
					LastState struct {
						Terminated *struct {
							Reason     string
							ExitCode   int       `json:"exitCode"`
							FinishedAt time.Time `json:"finishedAt"`
						} `json:"terminated"`
					} `json:"lastState"`
				} `json:"containerStatuses"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return f, fmt.Errorf("the answer was not understood")
	}
	var lines []string
	for _, p := range out.Items {
		if prefix != "" && !strings.HasPrefix(p.Metadata.Name, prefix) {
			continue
		}
		var cs []string
		for _, c := range p.Status.ContainerStatuses {
			s := fmt.Sprintf("%s ready=%t restarts=%d", c.Name, c.Ready, c.RestartCount)
			if c.State.Waiting != nil && c.State.Waiting.Reason != "" {
				s += " waiting=" + c.State.Waiting.Reason
			}
			if t := c.LastState.Terminated; t != nil {
				s += fmt.Sprintf(" last_exit=%s(%d) at %s", t.Reason, t.ExitCode, t.FinishedAt.UTC().Format("15:04:05"))
			}
			cs = append(cs, s)
		}
		lines = append(lines, fmt.Sprintf("%s %s: %s", p.Metadata.Name, p.Status.Phase, strings.Join(cs, "; ")))
	}
	sort.Strings(lines)
	if len(lines) == 0 {
		f.Text = "no pods matched"
		return f, nil
	}
	if len(lines) > 25 {
		lines = append(lines[:25], fmt.Sprintf("… and %d more pods", len(lines)-25))
	}
	f.Text = redact.String(strings.Join(lines, "\n"))
	return f, nil
}

func (k *Kube) events(ctx context.Context, ns, prefix string) (Finding, error) {
	f := Finding{Title: "Warning events in " + ns, Source: "kubernetes", Query: "GET /api/v1/namespaces/" + ns + "/events"}
	body, err := k.api.get(ctx, "/api/v1/namespaces/"+ns+"/events", url.Values{"limit": {"300"}})
	if err != nil {
		return f, err
	}
	var out struct {
		Items []struct {
			Type, Reason, Message string
			Count                 int
			LastTimestamp         time.Time                   `json:"lastTimestamp"`
			InvolvedObject        struct{ Kind, Name string } `json:"involvedObject"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return f, fmt.Errorf("the answer was not understood")
	}
	type ev struct {
		at   time.Time
		text string
	}
	var evs []ev
	for _, e := range out.Items {
		if e.Type != "Warning" || (prefix != "" && !strings.HasPrefix(e.InvolvedObject.Name, prefix)) {
			continue
		}
		evs = append(evs, ev{e.LastTimestamp, fmt.Sprintf("%s %s/%s %s x%d: %s", e.LastTimestamp.UTC().Format("15:04:05"), e.InvolvedObject.Kind, e.InvolvedObject.Name, e.Reason, e.Count, shorten(oneLine(e.Message), 200))})
	}
	sort.Slice(evs, func(i, j int) bool { return evs[i].at.After(evs[j].at) })
	if len(evs) == 0 {
		f.Text = "no warning events"
		return f, nil
	}
	if len(evs) > 15 {
		evs = evs[:15]
	}
	var lines []string
	for _, e := range evs {
		lines = append(lines, e.text)
	}
	f.Text = redact.String(strings.Join(lines, "\n"))
	return f, nil
}
