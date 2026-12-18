package probe

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestAIProviders(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		kind, metric string
		limit        float64
		responses    []string
		ok           bool
	}{
		{"langfuse", "tokens", 10, []string{`{"data":[{"count_count":2,"sum_totalTokens":11}]}`}, false},
		{"langfuse", "tokens", 10, []string{`{"data":[{"count_count":"2","sum_totalTokens":"10"}]}`}, true},
		{"langfuse", "latency_ms", 100, []string{`{"data":[{"count_count":2,"avg_latency":98}]}`}, true},
		{"langfuse", "cost_usd", 1, []string{`{"data":[{"count_count":0,"sum_totalCost":0}]}`}, false},
		{"langfuse", "cost_usd", 1, []string{`{"data":[{"count_count":1,"sum_totalCost":0}]}`}, true},
		{"langfuse", "spend_ratio", 2, []string{`{"data":[{"count_count":1,"sum_totalCost":10}]}`, `{"data":[{"count_count":1,"sum_totalCost":5}]}`}, true},
		{"helicone", "latency_ms", 10, []string{`{"data":[{"delay_ms":5},{"delay_ms":15}]}`}, true},
		{"helicone", "error_percent", 49, []string{`{"data":[{"response_status":400},{"response_status":200}]}`}, false},
		{"helicone", "error_percent", 50, []string{`{"data":[{"response_status":500},{"response_status":200}]}`}, true},
		{"helicone", "cost_usd", 5, []string{`{"data":[{"cost":3},{"cost":3}]}`}, false},
		{"helicone", "cost_usd", 0.3, []string{`{"data":[{"cost":0.1},{"cost":0.2}]}`}, true},
		{"helicone", "cost_usd", 5, []string{`{"data":[{"cost":null}]}`}, false},
		{"helicone", "cost_usd", 5, []string{`{"data":[]}`}, false},
		{"helicone", "cost_usd", 5, []string{`{"data":[{"cost":5}]}`}, true},
		{"helicone", "spend_ratio", 2, []string{`{"data":[{"cost":5}]}`, `{"data":[{"cost":0}]}`}, false},
		{"helicone", "spend_ratio", 2, []string{`{"data":[{"cost":4}]}`, `{"data":[{"cost":0}]}`}, true},
		{"helicone", "spend_ratio", 2, []string{`{"data":[{"cost":9}]}`, `{"data":[]}`}, false},
		{"helicone", "spend_ratio", 2, []string{`{"data":[{"cost":11}]}`, `{"data":[{"cost":5}]}`}, false},
		{"llm", "", 0, []string{`{"choices":[{"message":{"content":"private reply"}}]}`}, false},
		{"llm", "", 0, []string{`{"choices":[{"message":{"content":"private pong"}}]}`}, true},
		{"llm", "", 0, []string{`{"choices":[{"message":{"content":"PONG"}},{"message":{"content":"pong"}}]}`}, false},
		{"llm", "", 0, []string{"failure"}, false},
		{"llm", "", 0, []string{"private malformed"}, false},
		{"llm", "", 0, []string{"timeout"}, false},
		{"llm", "", 0, []string{"timeout-body"}, false},
		{"llm", "", 0, []string{"redirect"}, false},
		{"llm", "", 0, []string{strings.Repeat("x", 2<<20+1)}, false},
		{"helicone", "cost_usd", 5, []string{`{"data":[` + strings.Repeat(`{"cost":0},`, 999) + `{"cost":0}]}`}, false},
		{"helicone", "cost_usd", 5, []string{"failure"}, false},
		{"langfuse", "cost_usd", 5, []string{"failure"}, false},
	} {
		t.Run(tc.kind+"/"+tc.metric, func(t *testing.T) {
			calls := 0
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				start := now.Add(-time.Duration(calls+1) * time.Hour).Format(time.RFC3339)
				end := now.Add(-time.Duration(calls) * time.Hour).Format(time.RFC3339)
				if calls >= len(tc.responses) {
					t.Error("extra request")
					return
				}
				reply := tc.responses[calls]
				calls++
				if tc.kind == "langfuse" {
					u, p, _ := r.BasicAuth()
					q := r.URL.Query().Get("query")
					if u != "pk" || p != "private" || r.Method != "GET" || r.URL.Path != "/api/public/v2/metrics" || !strings.Contains(q, `"fromTimestamp":"`+start+`"`) || !strings.Contains(q, `"toTimestamp":"`+end+`"`) || !strings.Contains(q, `"view":"observations"`) {
						t.Error("bad Langfuse query")
					}
				} else {
					var body map[string]any
					if r.Header.Get("Authorization") != "Bearer private" || r.Method != "POST" || json.NewDecoder(r.Body).Decode(&body) != nil {
						t.Error("bad request")
					}
					if tc.kind == "llm" {
						want := map[string]any{"model": "test", "stream": false, "max_completion_tokens": float64(64), "messages": []any{map[string]any{"role": "user", "content": "private ping"}}}
						if r.URL.Path != "/v1/chat/completions" || !reflect.DeepEqual(body, want) {
							t.Error("bad completion")
						}
					} else {
						filter, _ := json.Marshal(body["filter"])
						if r.URL.Path != "/v1/request/query-clickhouse" || body["limit"] != float64(1000) || !strings.Contains(string(filter), `"gte":"`+start+`"`) || !strings.Contains(string(filter), `"lt":"`+end+`"`) {
							t.Error("bad Helicone query")
						}
					}
				}
				switch reply {
				case "redirect":
					http.Redirect(w, r, "/other", 307)
				case "failure":
					http.Error(w, "private", 429)
				case "timeout-body":
					w.WriteHeader(200)
					w.(http.Flusher).Flush()
					fallthrough
				case "timeout":
					<-r.Context().Done()
				default:
					w.WriteHeader(201)
					fmt.Fprint(w, reply)
				}
			}))

			s := Spec{Kind: tc.kind, Target: server.URL, Config: map[string]any{"metric": tc.metric, "threshold": tc.limit, "window_minutes": float64(60)}}
			if tc.metric == "spend_ratio" {
				s.Config["min_spend_usd"] = float64(5)
			}
			if tc.kind == "llm" {
				s.Target += "/v1/"
				s.Config = map[string]any{"model": "test", "prompt": "private ping", "expect_contains": "pong"}
			}
			if tc.kind == "langfuse" {
				s.Config["basic_auth"] = map[string]any{"username": "pk", "password": "private"}
			} else {
				s.Config["bearer_token"] = "private"
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			got := runAI(ctx, s, server.Client().Transport, now)
			server.Close()
			if calls != len(tc.responses) || got.OK != tc.ok || strings.Contains(got.Error+got.DetailJSON(), "private") || strings.HasPrefix(tc.responses[0], "timeout") && got.Error != "timeout" {
				t.Fatalf("calls=%d result=%+v", calls, got)
			}
			if tc.kind == "llm" && (got.DetailJSON() != "{}" || strings.Contains(tc.responses[0], "choices") && !tc.ok && got.Error != "completion did not contain expected text") {
				t.Fatal(got)
			}
			if tc.metric == "spend_ratio" && tc.responses[1] != `{"data":[]}` && got.Detail["current_usd"] == nil {
				t.Fatal("missing comparison")
			}
			s.Public = true
			if r := Run(t.Context(), s); !strings.Contains(r.Error, "hosted") {
				t.Fatal(r)
			}
		})
	}
}
