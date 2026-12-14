package investigator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// Duty talks to OpenDuty with an automation token. The organization opts in by creating a token with the read and
// note scopes for this investigator; without one, the investigator does nothing for that organization.
type Duty struct {
	Base   string
	Token  string
	Client *http.Client
}

func (d Duty) do(ctx context.Context, method, path string, in, out any) error {
	var rd io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(d.Base, "/")+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+d.Token)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	cl := d.Client
	if cl == nil {
		cl = &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	resp, err := cl.Do(req)
	if err != nil {
		return errors.New("OpenDuty could not be reached")
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 300 {
		var e struct{ Error string }
		_ = json.Unmarshal(b, &e)
		return fmt.Errorf("OpenDuty answered %d: %s", resp.StatusCode, e.Error)
	}
	if out != nil {
		return json.Unmarshal(b, out)
	}
	return nil
}

// Incident reads the context pack of an incident.
func (d Duty) Incident(ctx context.Context, id string) (Incident, error) {
	if !uuidRE.MatchString(id) {
		return Incident{}, errors.New("not an incident id")
	}
	var c struct {
		Incident struct {
			ID          string    `json:"id"`
			Title       string    `json:"title"`
			ServiceID   string    `json:"service_id"`
			TriggeredAt time.Time `json:"triggered_at"`
		} `json:"incident"`
		Service struct{ Name string } `json:"service"`
		Alerts  struct {
			Items []struct {
				Summary string            `json:"summary"`
				Labels  map[string]string `json:"labels"`
			} `json:"items"`
		} `json:"alerts"`
		Changes []struct {
			Kind   string `json:"kind"`
			Title  string `json:"title"`
			URL    string `json:"url"`
			Offset int    `json:"offset_minutes"`
		} `json:"changes"`
	}
	if err := d.do(ctx, "GET", "/api/v1/incidents/"+url.PathEscape(id)+"/context", nil, &c); err != nil {
		return Incident{}, err
	}
	inc := Incident{ID: c.Incident.ID, Title: c.Incident.Title, Service: c.Service.Name, ServiceID: c.Incident.ServiceID, Started: c.Incident.TriggeredAt, Labels: map[string]string{}}
	for _, a := range c.Alerts.Items {
		inc.Alerts = append(inc.Alerts, a.Summary)
		keys := make([]string, 0, len(a.Labels))
		for k := range a.Labels {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if _, ok := inc.Labels[k]; !ok { // the first alert's value wins
				inc.Labels[k] = a.Labels[k]
			}
		}
	}
	for i, ch := range c.Changes {
		if i >= 5 {
			break
		}
		inc.Changes = append(inc.Changes, Finding{Title: "Change: " + shorten(ch.Title, 100), Source: "openduty", Text: fmt.Sprintf("%s, %d minutes from the start", ch.Kind, ch.Offset), Link: ch.URL})
	}
	return inc, nil
}

// PostEvidence adds the findings to the incident.
func (d Duty) PostEvidence(ctx context.Context, id, summary, model string, items []Finding) error {
	return d.do(ctx, "POST", "/api/v1/incidents/"+url.PathEscape(id)+"/evidence", map[string]any{"summary": summary, "model": model, "items": items}, nil)
}
