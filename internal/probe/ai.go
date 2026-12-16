package probe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/openduty/openduty/internal/check"
)

var errNoMetric = errors.New("missing or invalid AI metric data")

func runAI(ctx context.Context, s Spec, transport http.RoundTripper, now time.Time) Result {
	if err := check.AITarget(s.Target); err != nil {
		return Result{Error: err.Error()}
	}
	if err := check.AIConfig(s.Kind, s.Config); err != nil {
		return Result{Error: err.Error()}
	}
	if s.Kind == "llm" {
		var reply struct {
			Choices []struct{ Message struct{ Content string } }
		}
		body := map[string]any{"model": s.Config["model"], "messages": []any{map[string]any{"role": "user", "content": s.Config["prompt"]}}, "max_completion_tokens": 64, "stream": false}
		if err := aiRequest(ctx, s, transport, "/chat/completions", body, &reply); err != nil {
			return Result{Error: err.Error()}
		}
		if len(reply.Choices) == 0 || !strings.Contains(reply.Choices[0].Message.Content, s.Config["expect_contains"].(string)) {
			return Result{Error: "completion did not contain expected text"}
		}
		return Result{OK: true}
	}
	metric := s.Config["metric"].(string)
	limit := s.Config["threshold"].(float64)
	window := time.Duration(cfgInt(s.Config, "window_minutes", 0)) * time.Minute
	end := now.Truncate(time.Millisecond)
	start := end.Add(-window)
	query := langfuseMetric
	if s.Kind == "helicone" {
		query = heliconeMetric
	}
	value, err := query(ctx, s, transport, metric, start, end)
	if err != nil {
		return Result{Error: err.Error()}
	}
	detail := map[string]any{"metric": metric, "threshold": limit}
	breach := value > limit
	if metric == "spend_ratio" {
		previous, err := query(ctx, s, transport, metric, start.Add(-window), start)
		if err != nil {
			return Result{Error: "previous window: " + err.Error()}
		}
		detail["current_usd"], detail["previous_usd"] = value, previous
		breach = value >= s.Config["min_spend_usd"].(float64) && value > limit*previous
		if previous > 0 && !math.IsInf(value/previous, 0) {
			detail["value"] = value / previous
		}
	} else {
		detail["value"] = value
	}
	if breach {
		return Result{Error: metric + " exceeded threshold", Detail: detail}
	}
	return Result{OK: true, Detail: detail}
}

// RoundTrip makes a single request without following redirects with credentials or prompt data.
func aiRequest(ctx context.Context, s Spec, transport http.RoundTripper, path string, body, out any) error {
	method := http.MethodGet
	var data []byte
	if body != nil {
		method = http.MethodPost
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			return errors.New("invalid AI request")
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(s.Target, "/")+path, bytes.NewReader(data))
	if err != nil {
		return errors.New("invalid AI endpoint")
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if s.Kind == "langfuse" {
		auth, _ := s.Config["basic_auth"].(map[string]any)
		user, password := cfgString(auth, "username", ""), cfgString(auth, "password", "")
		if strings.TrimSpace(user) == "" || strings.TrimSpace(password) == "" {
			return errors.New("missing Langfuse credentials")
		}
		req.SetBasicAuth(user, password)
	} else {
		key := cfgString(s.Config, "bearer_token", "")
		if strings.TrimSpace(key) == "" {
			return errors.New("missing AI API key")
		}
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := transport.RoundTrip(req)
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return errors.New("timeout")
		}
		return errors.New("AI provider request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("AI provider HTTP %d", resp.StatusCode)
	}
	const maxBody = 2 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if ctx.Err() == context.DeadlineExceeded {
		return errors.New("timeout")
	}
	if err != nil || len(raw) > maxBody || json.Unmarshal(raw, out) != nil {
		return errors.New("invalid or oversized AI provider response")
	}
	return nil
}

func langfuseMetric(ctx context.Context, s Spec, transport http.RoundTripper, metric string, start, end time.Time) (float64, error) {
	measure, agg := "totalCost", "sum"
	switch metric {
	case "latency_ms":
		measure, agg = "latency", "avg"
	case "tokens":
		measure = "totalTokens"
	}
	q, _ := json.Marshal(map[string]any{"view": "observations", "fromTimestamp": start, "toTimestamp": end,
		"metrics": []map[string]string{{"measure": measure, "aggregation": agg}, {"measure": "count", "aggregation": "count"}}})
	var response struct{ Data []map[string]json.Number }
	if err := aiRequest(ctx, s, transport, "/api/public/v2/metrics?query="+url.QueryEscape(string(q)), nil, &response); err != nil {
		return 0, err
	}
	if len(response.Data) != 1 {
		return 0, errNoMetric
	}
	row := response.Data[0]
	count, countErr := row["count_count"].Int64()
	v, valueErr := row[agg+"_"+measure].Float64()
	if countErr != nil || count <= 0 || valueErr != nil || v < 0 {
		return 0, errNoMetric
	}
	return v, nil
}

func heliconeMetric(ctx context.Context, s Spec, transport http.RoundTripper, metric string, start, end time.Time) (float64, error) {
	const limit = 1000
	bound := func(op string, t time.Time) any {
		return map[string]any{"request_response_rmt": map[string]any{"request_created_at": map[string]time.Time{op: t}}}
	}
	body := map[string]any{"filter": map[string]any{"left": bound("gte", start), "operator": "and", "right": bound("lt", end)}, "limit": limit, "offset": 0, "includeInputs": false}
	var response struct {
		Error *string
		Data  []struct {
			Cost   *float64
			Delay  *float64 `json:"delay_ms"`
			Status *int     `json:"response_status"`
		}
	}
	if err := aiRequest(ctx, s, transport, "/v1/request/query-clickhouse", body, &response); err != nil {
		return 0, err
	}
	n := len(response.Data)
	if response.Error != nil || n == 0 {
		return 0, errNoMetric
	}
	if n >= limit {
		return 0, errors.New("Helicone request limit reached: shorten the window")
	}
	var sum float64
	for _, row := range response.Data {
		switch metric {
		case "error_percent":
			if row.Status == nil || *row.Status < 100 || *row.Status > 599 {
				return 0, errNoMetric
			}
			if *row.Status >= 400 {
				sum += 100
			}
		case "latency_ms":
			if row.Delay == nil || *row.Delay < 0 {
				return 0, errNoMetric
			}
			sum += *row.Delay
		default:
			if row.Cost == nil || *row.Cost < 0 {
				return 0, errNoMetric
			}
			// Helicone stores costs in billionths of a dollar. Sum in those units so equality passes.
			sum += math.Round(*row.Cost * 1e9)
		}
	}
	if math.IsInf(sum, 0) {
		return 0, errNoMetric
	}
	if metric == "latency_ms" || metric == "error_percent" {
		sum /= float64(n)
	} else {
		sum /= 1e9
	}
	return sum, nil
}
