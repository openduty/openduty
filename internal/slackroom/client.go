// Package slackroom creates a Slack channel for a qualifying incident and keeps it informed. It talks
// to Slack with a bot token and is driven by a timer on the timer worker, so a slow or broken Slack
// can never delay a page: the incident's own transaction only queues a row.
package slackroom

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"
)

// Error is a failure reported by Slack or the network. Permanent errors (a bad or under-scoped token)
// are not retried: retrying cannot fix them, and the failure is shown to administrators instead.
type Error struct {
	Code       string // Slack's error code, or "http_<status>" / "network"
	Permanent  bool
	RetryAfter time.Duration // set on rate limits
}

func (e *Error) Error() string { return e.Code }

// Hint says what to do about a Slack error code, in words an administrator can act on.
func Hint(code string) string {
	switch code {
	case "missing_scope":
		return "the Slack app needs the channels:manage and chat:write scopes (groups:write for private channels): add them and reinstall the app"
	case "not_authed", "invalid_auth", "token_revoked", "account_inactive", "token_expired":
		return "the Slack bot token was refused: check OPENDUTY_SLACK_BOT_TOKEN"
	case "restricted_action", "not_allowed_token_type":
		return "the Slack workspace does not let this app create channels: ask a workspace admin to allow it"
	case "ratelimited":
		return "Slack is rate limiting this app; it will be retried"
	}
	return ""
}

// API is the part of Slack's Web API the incident rooms use.
type API interface {
	CreateChannel(ctx context.Context, name string) (id string, err error)
	// FindChannel returns the id of an existing channel with this name, or "" if there is none.
	FindChannel(ctx context.Context, name string) (id string, err error)
	PostMessage(ctx context.Context, channel, text string) error
	SetTopic(ctx context.Context, channel, topic string) error
}

// Client is the real Slack Web API.
type Client struct {
	Token   string
	BaseURL string // default https://slack.com/api
	HTTP    *http.Client
}

func (c *Client) call(ctx context.Context, method string, in, out any) error {
	base := c.BaseURL
	if base == "" {
		base = "https://slack.com/api"
	}
	cl := c.HTTP
	if cl == nil {
		cl = &http.Client{Timeout: 10 * time.Second}
	}
	b, _ := json.Marshal(in)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/"+method, bytes.NewReader(b))
	if err != nil {
		return &Error{Code: "network", Permanent: true}
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("Authorization", "Bearer "+c.Token)
	resp, err := cl.Do(req)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return ctx.Err()
		}
		return &Error{Code: "network"}
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusTooManyRequests {
		wait := 30 * time.Second
		if n, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && n > 0 && n <= 3600 {
			wait = time.Duration(n) * time.Second
		}
		return &Error{Code: "ratelimited", RetryAfter: wait}
	}
	if resp.StatusCode >= 500 {
		return &Error{Code: fmt.Sprintf("http_%d", resp.StatusCode)}
	}
	var env struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return &Error{Code: fmt.Sprintf("http_%d", resp.StatusCode)}
	}
	if !env.OK {
		return &Error{Code: env.Error, Permanent: permanent[env.Error]}
	}
	if out != nil {
		return json.Unmarshal(body, out)
	}
	return nil
}

var permanent = map[string]bool{
	"missing_scope": true, "not_authed": true, "invalid_auth": true, "token_revoked": true, "account_inactive": true,
	"token_expired": true, "restricted_action": true, "not_allowed_token_type": true, "invalid_name_specials": true,
	"invalid_name": true, "invalid_name_maxlength": true, "channel_not_found": true, "is_archived": true,
}

func (c *Client) CreateChannel(ctx context.Context, name string) (string, error) {
	var out struct {
		Channel struct {
			ID string `json:"id"`
		} `json:"channel"`
	}
	if err := c.call(ctx, "conversations.create", map[string]any{"name": name, "is_private": false}, &out); err != nil {
		return "", err
	}
	return out.Channel.ID, nil
}

// FindChannel pages through public channels (at most 20 pages of 200) for one with this name.
func (c *Client) FindChannel(ctx context.Context, name string) (string, error) {
	cursor := ""
	for page := 0; page < 20; page++ {
		var out struct {
			Channels []struct{ ID, Name string } `json:"channels"`
			Meta     struct {
				Next string `json:"next_cursor"`
			} `json:"response_metadata"`
		}
		if err := c.call(ctx, "conversations.list", map[string]any{"types": "public_channel", "exclude_archived": false, "limit": 200, "cursor": cursor}, &out); err != nil {
			return "", err
		}
		for _, ch := range out.Channels {
			if ch.Name == name {
				return ch.ID, nil
			}
		}
		if out.Meta.Next == "" {
			return "", nil
		}
		cursor = out.Meta.Next
	}
	return "", nil
}

func (c *Client) PostMessage(ctx context.Context, channel, text string) error {
	return c.call(ctx, "chat.postMessage", map[string]any{"channel": channel, "text": text, "unfurl_links": false, "unfurl_media": false}, nil)
}

func (c *Client) SetTopic(ctx context.Context, channel, topic string) error {
	return c.call(ctx, "conversations.setTopic", map[string]any{"channel": channel, "topic": topic}, nil)
}
