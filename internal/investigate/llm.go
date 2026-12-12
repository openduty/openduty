package investigate

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/openduty/openduty/internal/redact"
	"github.com/openduty/openduty/internal/tenancy"
)

// LLM asks an OpenAI-compatible endpoint (your own, bring-your-own key) to
// explain the evidence the deterministic investigators already collected. It
// explains; it never decides. It cannot page, acknowledge, resolve, route or
// change anything: its output is stored as one more piece of evidence and
// shown on the timeline, labelled as generated.
//
// It is off unless an operator explicitly configures it. It runs inside the
// asynchronous enrichment job, after paging has been queued, so an unreachable
// or slow endpoint delays only this evidence.
//
// Everything sent is redacted again immediately before the prompt is built,
// and the exact prompt is stored next to the response so a person can see what
// the model was given.
type LLM struct {
	Endpoint string // base URL of an OpenAI-compatible API, e.g. https://llm.internal/v1
	APIKey   string
	Model    string
	Client   *http.Client
}

const llmSystem = "You help an on-call engineer read the findings below, which were collected by deterministic checks. " +
	"Explain in plain language what the findings suggest and what a person might look at next. " +
	"Use only the findings given. If they are not enough to say, say so. Do not invent causes, commands or facts. " +
	"You do not make decisions and nothing you write is executed. Keep it under 150 words."

func (LLM) Name() string          { return "llm_explain" }
func (LLM) Applies(Incident) bool { return true }

// Prompt is exactly what is sent to the model.
type Prompt struct {
	System string `json:"system"`
	User   string `json:"user"`
}

// BuildPrompt assembles the redacted prompt from the incident title and the
// evidence collected so far.
func BuildPrompt(title string, evidence []map[string]any) Prompt {
	b, _ := json.MarshalIndent(map[string]any{"incident_title": title, "findings": evidence}, "", "  ")
	return Prompt{System: llmSystem, User: redact.String(string(b))}
}

func (l LLM) Collect(ctx context.Context, tx tenancy.TenantTx, inc Incident) (Evidence, error) {
	u, err := url.Parse(l.Endpoint)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || l.Model == "" {
		return Evidence{}, fmt.Errorf("llm is misconfigured")
	}
	rows, err := tx.Query(ctx, `SELECT investigator, coalesce(body_json::text,'{}') FROM evidence
	                             WHERE incident_id = $1::uuid AND investigator <> 'llm_explain' ORDER BY collected_at LIMIT 10`, inc.ID)
	if err != nil {
		return Evidence{}, err
	}
	var ev []map[string]any
	for rows.Next() {
		var name, body string
		if err := rows.Scan(&name, &body); err != nil {
			rows.Close()
			return Evidence{}, err
		}
		var v any
		_ = json.Unmarshal([]byte(body), &v)
		ev = append(ev, map[string]any{"investigator": name, "data": v})
	}
	rows.Close()
	if len(ev) == 0 {
		return Evidence{}, ErrNothing // nothing deterministic to explain
	}
	prompt := BuildPrompt(redact.String(inc.Title), ev)
	text, err := l.Chat(ctx, prompt, 400, 18*time.Second)
	if err != nil {
		return Evidence{}, err
	}
	answer := redact.Truncate(text, 2000)
	first, _, _ := strings.Cut(strings.TrimSpace(answer), "\n")
	return Evidence{
		Body: map[string]any{
			"generated": true, "note": "Written by a language model from the findings above. It explains; it did not decide anything.",
			"model": l.Model, "endpoint_host": u.Host, "prompt": prompt, "response": answer,
		},
		Summary: "AI explanation (generated): " + redact.Truncate(first, 200),
	}, nil
}

// Chat sends one prompt to the endpoint and returns the model's answer. Errors never contain the endpoint's response
// body, which could echo the prompt back.
func (l LLM) Chat(ctx context.Context, prompt Prompt, maxTokens int, timeout time.Duration) (string, error) {
	u, err := url.Parse(l.Endpoint)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || l.Model == "" {
		return "", fmt.Errorf("llm is misconfigured")
	}
	reqBody, _ := json.Marshal(map[string]any{
		"model": l.Model, "temperature": 0, "max_tokens": maxTokens,
		"messages": []map[string]string{{"role": "system", "content": prompt.System}, {"role": "user", "content": prompt.User}},
	})
	req, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(l.Endpoint, "/")+"/chat/completions", bytes.NewReader(reqBody))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if l.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+l.APIKey)
	}
	c := l.Client
	if c == nil {
		c = &http.Client{Timeout: timeout}
	}
	resp, err := c.Do(req)
	if err != nil {
		return "", fmt.Errorf("llm endpoint unreachable")
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("llm endpoint returned HTTP %d", resp.StatusCode)
	}
	var out struct {
		Choices []struct {
			Message struct{ Content string } `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(raw, &out) != nil || len(out.Choices) == 0 || strings.TrimSpace(out.Choices[0].Message.Content) == "" {
		return "", fmt.Errorf("llm endpoint returned no answer")
	}
	return out.Choices[0].Message.Content, nil
}
