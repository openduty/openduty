package llm

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

type Langfuse struct {
	endpoint, public, secret string
	slots                    chan struct{}
}

func LangfuseFromEnv() *Langfuse {
	if os.Getenv("OPENDUTY_LANGFUSE_ENABLED") != "true" {
		return nil
	}
	base := os.Getenv("LANGFUSE_BASE_URL")
	public, secret := os.Getenv("LANGFUSE_PUBLIC_KEY"), os.Getenv("LANGFUSE_SECRET_KEY")
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		(u.Scheme != "https" && !(u.Scheme == "http" && net.ParseIP(u.Hostname()).IsLoopback())) ||
		strings.TrimSpace(public) == "" || strings.TrimSpace(secret) == "" {
		slog.Warn("Langfuse tracing disabled: check LANGFUSE_BASE_URL and project keys")
		return nil
	}
	return &Langfuse{strings.TrimRight(base, "/") + "/api/public/otel/v1/traces", public, secret, make(chan struct{}, 8)}
}

type usage struct {
	Input  *uint64 `json:"prompt_tokens"`
	Output *uint64 `json:"completion_tokens"`
	Total  *uint64 `json:"total_tokens"`
}

func (l *Langfuse) Record(name, model string, start time.Time, success bool, raw json.RawMessage) {
	if l == nil {
		return
	}
	end := time.Now()
	select {
	case l.slots <- struct{}{}:
	default:
		return
	}
	var tokens usage
	if json.Unmarshal(raw, &tokens) != nil {
		tokens = usage{}
	}
	go func() {
		defer func() { <-l.slots }()
		l.export(name, model, start, end, success, tokens)
	}()
}

var exporter = http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func (l *Langfuse) export(name, model string, start, end time.Time, success bool, tokens usage) {
	attrs := []map[string]any{{"key": "gen_ai.request.model", "value": map[string]string{"stringValue": model}}}
	for key, n := range map[string]*uint64{"gen_ai.usage.input_tokens": tokens.Input, "gen_ai.usage.output_tokens": tokens.Output, "gen_ai.usage.total_tokens": tokens.Total} {
		if n != nil {
			attrs = append(attrs, map[string]any{"key": key, "value": map[string]string{"intValue": strconv.FormatUint(*n, 10)}})
		}
	}
	code := 2 // OTLP ERROR
	if success {
		code = 1
	}
	var ids [24]byte
	rand.Read(ids[:])
	span := map[string]any{
		"traceId": hex.EncodeToString(ids[:16]), "spanId": hex.EncodeToString(ids[16:]), "name": name,
		"startTimeUnixNano": strconv.FormatInt(start.UnixNano(), 10), "endTimeUnixNano": strconv.FormatInt(end.UnixNano(), 10),
		"attributes": attrs, "status": map[string]int{"code": code},
	}
	scope := map[string]any{"scope": map[string]string{"name": "openduty"}, "spans": []any{span}}
	body, _ := json.Marshal(map[string]any{"resourceSpans": []any{map[string]any{"scopeSpans": []any{scope}}}})
	req, err := http.NewRequest(http.MethodPost, l.endpoint, bytes.NewReader(body))
	if err != nil {
		return
	}
	req.SetBasicAuth(l.public, l.secret)
	req.Header.Set("Content-Type", "application/json")
	resp, err := exporter.Do(req)
	if err == nil {
		resp.Body.Close()
	}
}
