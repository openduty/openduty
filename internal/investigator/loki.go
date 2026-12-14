package investigator

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/openduty/openduty/internal/redact"
)

// Loki reads a Loki-compatible log query API. Use a query user that can only read.
type Loki struct {
	api *readOnly
	Now func() time.Time
}

func NewLoki(base, bearer string, client *http.Client) (*Loki, error) {
	h := http.Header{}
	if bearer != "" {
		h.Set("Authorization", "Bearer "+bearer)
	}
	r, err := newReadOnly(base, h, client)
	if err != nil {
		return nil, err
	}
	return &Loki{api: r, Now: time.Now}, nil
}

func (l *Loki) Tools() []Tool {
	return []Tool{{Name: "logs_query", Desc: "The most recent matching log lines around the time the incident started",
		Args: map[string]string{"query": "a LogQL expression", "minutes_before": "1-120, default 30", "minutes_after": "0-60, default 15"}}}
}

const (
	maxLogLines = 40
	maxLogLine  = 300
)

func (l *Loki) Call(ctx context.Context, c Call, at time.Time) (Finding, error) {
	q := strings.TrimSpace(c.Args["query"])
	if q == "" || len(q) > maxQuery {
		return Finding{}, fmt.Errorf("query is required, up to %d characters", maxQuery)
	}
	before, after := clampInt(c.Args["minutes_before"], 30, 1, 120), clampInt(c.Args["minutes_after"], 15, 0, 60)
	end := at.Add(time.Duration(after) * time.Minute)
	if now := l.Now(); end.After(now) {
		end = now
	}
	start := at.Add(-time.Duration(before) * time.Minute)
	f := Finding{Title: "Logs: " + shorten(q, 80), Source: "logs", Query: q + fmt.Sprintf("  [%s to %s, up to %d lines]", start.UTC().Format("15:04"), end.UTC().Format("15:04"), maxLogLines), At: &at}
	body, err := l.api.get(ctx, "/loki/api/v1/query_range", url.Values{"query": {q}, "start": {strconv.FormatInt(start.UnixNano(), 10)}, "end": {strconv.FormatInt(end.UnixNano(), 10)},
		"limit": {strconv.Itoa(maxLogLines)}, "direction": {"backward"}})
	if err != nil {
		return f, err
	}
	var out struct {
		Status string `json:"status"`
		Data   struct {
			Result []struct {
				Values [][2]string `json:"values"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.Status != "success" {
		return f, fmt.Errorf("the query was not accepted")
	}
	type line struct {
		ns   int64
		text string
	}
	var all []line
	for _, s := range out.Data.Result {
		for _, v := range s.Values {
			n, _ := strconv.ParseInt(v[0], 10, 64)
			all = append(all, line{n, v[1]})
		}
	}
	if len(all) == 0 {
		f.Text = "no lines matched"
		return f, nil
	}
	sort.Slice(all, func(i, j int) bool { return all[i].ns < all[j].ns })
	if len(all) > maxLogLines {
		all = all[len(all)-maxLogLines:]
	}
	var b strings.Builder
	for _, ln := range all {
		fmt.Fprintf(&b, "%s %s\n", time.Unix(0, ln.ns).UTC().Format("15:04:05"), redact.Truncate(oneLine(ln.text), maxLogLine))
	}
	f.Text = redact.String(strings.TrimRight(b.String(), "\n"))
	return f, nil
}

func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		if r < 32 || r == 0x7f {
			return -1
		}
		return r
	}, s)
}
