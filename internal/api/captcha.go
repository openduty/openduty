package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Captcha is the optional hook that asks a bot-detection service whether a sign-up came from a person. It speaks the
// verification call that Cloudflare Turnstile, hCaptcha and reCAPTCHA share: the server posts the secret and the
// token the visitor's browser got from the widget, and the service answers {"success": true|false}.
//
// The hook is the server side only. Showing a widget and sending its token as captcha_token with the sign-up
// request is up to the front end (or the API client) that the operator uses.
type Captcha struct {
	VerifyURL string // where the token is checked
	Secret    string // the service's secret key
	SiteKey   string // the public key the widget needs; handed to clients in /api/v1/auth/config
	Client    *http.Client
}

// ErrCaptchaFailed is a token the service did not accept.
var ErrCaptchaFailed = errors.New("captcha not accepted")

// ValidateCaptchaURL accepts https URLs, and http only for a local test service.
func ValidateCaptchaURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("not a URL: %q", raw)
	}
	switch {
	case u.Scheme == "https":
		return nil
	case u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"):
		return nil
	}
	return fmt.Errorf("the captcha verification URL must use https (http is allowed for localhost only): %q", raw)
}

// Verify asks the service. ErrCaptchaFailed means the token was refused; any other error means the service could not
// be asked, and the sign-up is refused as well (an outage must not turn the check off).
func (c *Captcha) Verify(ctx context.Context, token, remoteIP string) error {
	if strings.TrimSpace(token) == "" || len(token) > 4096 {
		return ErrCaptchaFailed
	}
	cl := c.Client
	if cl == nil {
		cl = &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	form := url.Values{"secret": {c.Secret}, "response": {token}}
	if remoteIP != "" {
		form.Set("remoteip", remoteIP)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.VerifyURL, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := cl.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("captcha service answered %d", resp.StatusCode)
	}
	var out struct {
		Success bool `json:"success"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&out); err != nil {
		return fmt.Errorf("captcha service answer: %w", err)
	}
	if !out.Success {
		return ErrCaptchaFailed
	}
	return nil
}
