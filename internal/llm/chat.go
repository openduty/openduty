package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
)

func Request(ctx context.Context, endpoint, key, model, system, user string, maxTokens int) (*http.Request, error) {
	body, _ := json.Marshal(map[string]any{"model": model, "temperature": 0, "max_tokens": maxTokens,
		"messages": []map[string]string{{"role": "system", "content": system}, {"role": "user", "content": user}}})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(endpoint, "/")+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	return req, nil
}

type Response struct {
	Usage   json.RawMessage `json:"usage"`
	Choices []struct {
		Message struct{ Content string } `json:"message"`
	} `json:"choices"`
}
