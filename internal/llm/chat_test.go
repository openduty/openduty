package llm_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/openduty/openduty/internal/investigate"
	"github.com/openduty/openduty/internal/investigator"
	"github.com/openduty/openduty/internal/llm"
)

func TestTracingOptIn(t *testing.T) {
	t.Setenv("LANGFUSE_BASE_URL", "https://example.invalid")
	t.Setenv("LANGFUSE_PUBLIC_KEY", "pk")
	t.Setenv("LANGFUSE_SECRET_KEY", "sk")
	t.Setenv("OPENDUTY_LANGFUSE_ENABLED", "")
	if llm.LangfuseFromEnv() != nil {
		t.Fatal("enabled by default")
	}
	t.Setenv("OPENDUTY_LANGFUSE_ENABLED", "true")
	t.Setenv("LANGFUSE_BASE_URL", "http://example.invalid")
	if llm.LangfuseFromEnv() != nil {
		t.Fatal("accepted plaintext remote exporter")
	}
	t.Setenv("LANGFUSE_BASE_URL", "https://example.invalid")
	t.Setenv("LANGFUSE_SECRET_KEY", "")
	if llm.LangfuseFromEnv() != nil {
		t.Fatal("accepted missing secret")
	}
}

func TestInvestigationClients(t *testing.T) {
	for _, client := range []string{"core", "investigator"} {
		t.Run(client, func(t *testing.T) {
			traces := make(chan string, 2)
			release := make(chan struct{})
			collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				pk, sk, ok := r.BasicAuth()
				if !ok || pk != "private-public" || sk != "private-secret" || r.Method != "POST" || r.URL.RequestURI() != "/api/public/otel/v1/traces" || r.Header.Get("Content-Type") != "application/json" {
					t.Error("wrong OTLP request")
				}
				b, _ := io.ReadAll(r.Body)
				traces <- string(b)
				<-release
				w.WriteHeader(503)
			}))
			defer collector.Close()
			defer close(release)
			t.Setenv("OPENDUTY_LANGFUSE_ENABLED", "true")
			t.Setenv("LANGFUSE_BASE_URL", collector.URL+"/")
			t.Setenv("LANGFUSE_PUBLIC_KEY", "private-public")
			t.Setenv("LANGFUSE_SECRET_KEY", "private-secret")
			tracer := llm.LangfuseFromEnv()
			limit := 400
			if client == "investigator" {
				limit = 800
			}
			gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" || r.URL.RequestURI() != "/chat/completions" || r.Header.Get("Authorization") != "Bearer private-gateway" || r.Header.Get("Content-Type") != "application/json" {
					t.Error("wrong gateway request")
				}
				var body struct {
					Model       string
					Temperature *float64
					Max         int `json:"max_tokens"`
					Messages    []struct{ Role, Content string }
				}
				if json.NewDecoder(r.Body).Decode(&body) != nil || body.Model != "test-model" || body.Temperature == nil || *body.Temperature != 0 || body.Max != limit || len(body.Messages) != 2 || body.Messages[0].Role != "system" || body.Messages[0].Content != "private-system" || body.Messages[1].Role != "user" {
					t.Error("wrong chat payload")
					return
				}
				if body.Messages[1].Content == "private-error" {
					http.Error(w, "private-error", 429)
					return
				}
				if body.Messages[1].Content != "private-incident" {
					t.Error("wrong user message")
				}
				io.WriteString(w, `{"model":"private-echo","choices":[{"message":{"content":"private-answer"}}],"usage":{"prompt_tokens":12,"completion_tokens":3,"total_tokens":15,"extra":"private-extra"}}`)
			}))
			defer gateway.Close()
			call := func(user string) (string, error) {
				if client == "core" {
					c := investigate.LLM{Endpoint: gateway.URL + "/", APIKey: "private-gateway", Model: "test-model", Tracer: tracer}
					return c.Chat(context.Background(), investigate.Prompt{System: "private-system", User: user}, limit, time.Second)
				}
				c := investigator.Chat{Endpoint: gateway.URL, APIKey: "private-gateway", ModelName: "test-model", Tracer: tracer}
				return c.Complete(context.Background(), "private-system", user)
			}
			for i, user := range []string{"private-incident", "private-error"} {
				start := time.Now()
				answer, err := call(user)
				if time.Since(start) > 2*time.Second {
					t.Fatal("blocked on exporter")
				}
				if i == 0 && (err != nil || answer != "private-answer") || i == 1 && (err == nil || !strings.Contains(err.Error(), "429")) {
					t.Fatalf("unexpected call result %q %v", answer, err)
				}
				select {
				case raw := <-traces:
					if strings.Contains(raw, "private-") {
						t.Fatal("sensitive trace")
					}
					var data struct {
						ResourceSpans []struct {
							ScopeSpans []struct {
								Spans []struct {
									Start      int64 `json:"startTimeUnixNano,string"`
									End        int64 `json:"endTimeUnixNano,string"`
									Status     struct{ Code int }
									Attributes []struct {
										Key   string
										Value struct{ StringValue, IntValue string }
									}
								}
							}
						}
					}
					if err := json.Unmarshal([]byte(raw), &data); err != nil {
						t.Fatal(err)
					}
					span := data.ResourceSpans[0].ScopeSpans[0].Spans[0]
					attrs := map[string]string{}
					for _, a := range span.Attributes {
						attrs[a.Key] = a.Value.StringValue + a.Value.IntValue
					}
					if span.Start <= 0 || span.End < span.Start || span.Status.Code != i+1 || attrs["gen_ai.request.model"] != "test-model" {
						t.Fatal(raw)
					}
					if i == 0 && (attrs["gen_ai.usage.input_tokens"] != "12" || attrs["gen_ai.usage.output_tokens"] != "3" || attrs["gen_ai.usage.total_tokens"] != "15") {
						t.Fatal(raw)
					}
				case <-time.After(time.Second):
					t.Fatal("missing trace")
				}
			}
		})
	}
}
