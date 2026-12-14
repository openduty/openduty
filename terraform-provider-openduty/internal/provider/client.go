package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Client is a minimal client for the OpenDuty REST API. It never logs a request body, a header or a token.
type Client struct {
	base  string
	token string
	org   string
	http  *http.Client
}

// APIError is an answer the server refused with. Message is the server's own text.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("OpenDuty answered %d: %s", e.Status, e.Message)
}

// IsNotFound reports a 404.
func IsNotFound(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Status == http.StatusNotFound
}

// checkEndpoint refuses plain http to anything but the local machine, so a token or password is never sent in the
// clear across a network.
func checkEndpoint(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return "", errors.New("endpoint must be a URL such as https://duty.example.com")
	}
	if u.Scheme == "http" {
		host := u.Hostname()
		ip := net.ParseIP(host)
		if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return "", errors.New("endpoint uses http, which would send credentials unencrypted; use https (plain http is accepted only for localhost)")
		}
	}
	u.Path, u.RawQuery, u.Fragment = strings.TrimRight(u.Path, "/"), "", ""
	return u.String(), nil
}

// NewClient builds a client with a session token.
func NewClient(endpoint, token, org string) (*Client, error) {
	base, err := checkEndpoint(endpoint)
	if err != nil {
		return nil, err
	}
	return &Client{base: base, token: token, org: org, http: &http.Client{Timeout: 60 * time.Second}}, nil
}

// Login signs in with an email and password and returns a client for the session. Accounts with two-factor
// sign-in on cannot be used: use a dedicated account without it, or pass a session token.
func Login(ctx context.Context, endpoint, email, password, org string) (*Client, error) {
	c, err := NewClient(endpoint, "", org)
	if err != nil {
		return nil, err
	}
	var out struct {
		Token     string `json:"token"`
		TwoFactor bool   `json:"two_factor_required"`
	}
	if err := c.do(ctx, "POST", "/api/v1/auth/login", map[string]string{"email": email, "password": password}, &out); err != nil {
		var ae *APIError
		if errors.As(err, &ae) && ae.Status == http.StatusUnauthorized {
			return nil, errors.New("sign-in was refused: check the email and password")
		}
		return nil, err
	}
	if out.TwoFactor {
		return nil, errors.New("this account has two-factor sign-in, which a provider cannot complete; use a dedicated account without it, or set token")
	}
	if out.Token == "" {
		return nil, errors.New("the server did not return a session")
	}
	c.token = out.Token
	return c, nil
}

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var rd io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if c.org != "" {
		req.Header.Set("X-OpenDuty-Org", c.org)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		// The URL is not echoed back with the error: it can carry what the user typed.
		return errors.New("could not reach the OpenDuty server")
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode >= 300 {
		var e struct{ Error string }
		_ = json.Unmarshal(body, &e)
		if e.Error == "" {
			e.Error = http.StatusText(resp.StatusCode)
		}
		return &APIError{Status: resp.StatusCode, Message: e.Error}
	}
	if out != nil && len(body) > 0 {
		return json.Unmarshal(body, out)
	}
	return nil
}
