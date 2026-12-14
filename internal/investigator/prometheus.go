package investigator

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/openduty/openduty/internal/redact"
)

// Prometheus reads a Prometheus-compatible query API (Prometheus, Mimir, VictoriaMetrics, Thanos). Use a query user
// that can only read.
type Prometheus struct {
	api *readOnly
	Now func() time.Time
}

func NewPrometheus(base, bearer string, client *http.Client) (*Prometheus, error) {
	h := http.Header{}
	if bearer != "" {
		h.Set("Authorization", "Bearer "+bearer)
	}
	r, err := newReadOnly(base, h, client)
	if err != nil {
		return nil, err
	}
	return &Prometheus{api: r, Now: time.Now}, nil
}

func (p *Prometheus) Tools() []Tool {
	return []Tool{{Name: "prometheus_range", Desc: "Metric values around the time the incident started, summarised per series",
		Args: map[string]string{"query": "a PromQL expression", "minutes_before": "1-120, default 30", "minutes_after": "0-60, default 15"}}}
}

const (
	maxQuery  = 500
	maxSeries = 10
)

func (p *Prometheus) Call(ctx context.Context, c Call, at time.Time) (Finding, error) {
	q := strings.TrimSpace(c.Args["query"])
	if q == "" || len(q) > maxQuery {
		return Finding{}, fmt.Errorf("query is required, up to %d characters", maxQuery)
	}
	before, after := clampInt(c.Args["minutes_before"], 30, 1, 120), clampInt(c.Args["minutes_after"], 15, 0, 60)
	now := p.Now()
	start, end := at.Add(-time.Duration(before)*time.Minute), at.Add(time.Duration(after)*time.Minute)
	if end.After(now) {
		end = now
	}
	if !end.After(start) {
		return Finding{}, fmt.Errorf("the window is empty")
	}
	step := int(end.Sub(start).Seconds() / 200)
	if step < 15 {
		step = 15
	}
	f := Finding{Title: "Metric: " + shorten(q, 80), Source: "prometheus", Query: q + fmt.Sprintf("  [%s to %s, step %ds]", start.UTC().Format("15:04"), end.UTC().Format("15:04"), step), At: &at}
	body, err := p.api.get(ctx, "/api/v1/query_range", url.Values{"query": {q}, "start": {ts(start)}, "end": {ts(end)}, "step": {strconv.Itoa(step)}})
	if err != nil {
		return f, err
	}
	var out struct {
		Status string `json:"status"`
		Error  string `json:"error"`
		Data   struct {
			Result []struct {
				Metric map[string]string `json:"metric"`
				Values [][2]any          `json:"values"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.Status != "success" {
		return f, fmt.Errorf("the query was not accepted: %s", redact.Truncate(redact.String(out.Error), 200))
	}
	if len(out.Data.Result) == 0 {
		f.Text = "no series matched"
		return f, nil
	}
	var lines []string
	for i, s := range out.Data.Result {
		if i >= maxSeries {
			lines = append(lines, fmt.Sprintf("… and %d more series", len(out.Data.Result)-maxSeries))
			break
		}
		lines = append(lines, summariseSeries(s.Metric, s.Values, at))
	}
	f.Text = redact.String(strings.Join(lines, "\n"))
	return f, nil
}

func summariseSeries(m map[string]string, vals [][2]any, at time.Time) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		if k != "__name__" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var lab []string
	for i, k := range keys {
		if i >= 4 {
			break
		}
		lab = append(lab, k+"="+shorten(m[k], 40))
	}
	name := m["__name__"]
	if len(vals) == 0 {
		return name + "{" + strings.Join(lab, ",") + "}: no points"
	}
	var first, last, lo, hi, atStart float64
	lo, hi = math.Inf(1), math.Inf(-1)
	atStart = math.NaN()
	n := 0
	for _, p := range vals {
		t, _ := p[0].(float64)
		s, _ := p[1].(string)
		v, err := strconv.ParseFloat(s, 64)
		if err != nil || math.IsNaN(v) {
			continue
		}
		if n == 0 {
			first = v
		}
		last = v
		lo, hi = math.Min(lo, v), math.Max(hi, v)
		if math.IsNaN(atStart) && int64(t) >= at.Unix() {
			atStart = v
		}
		n++
	}
	if n == 0 {
		return name + "{" + strings.Join(lab, ",") + "}: no numeric points"
	}
	s := fmt.Sprintf("%s{%s}: first %s, at start %s, last %s, min %s, max %s (%d points)", name, strings.Join(lab, ","), num(first), num(atStart), num(last), num(lo), num(hi), n)
	return s
}

func num(v float64) string {
	if math.IsNaN(v) {
		return "n/a"
	}
	return strconv.FormatFloat(v, 'g', 5, 64)
}

func ts(t time.Time) string { return strconv.FormatFloat(float64(t.UnixMilli())/1000, 'f', 3, 64) }

func clampInt(s string, def, lo, hi int) int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return def
	}
	if n < lo {
		return lo
	}
	if n > hi {
		return hi
	}
	return n
}

func shorten(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
