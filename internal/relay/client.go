package relay

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// Errors the caller distinguishes: a gone device will never work again; a
// transient failure is worth retrying later (and the next contact method in
// the user's plan covers the gap).
var (
	ErrDeviceGone  = errors.New("relay: device is gone")
	ErrRateLimited = errors.New("relay: rate limited")
)

// Client is how a core instance talks to a relay.
type Client struct {
	BaseURL    string
	InstanceID string
	Key        ed25519.PrivateKey
	HTTP       *http.Client
	Now        func() time.Time
}

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Client) client() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 10 * time.Second}
}

func (c *Client) do(ctx context.Context, method, path string, payload any, out any) (int, error) {
	var body []byte
	if payload != nil {
		body, _ = json.Marshal(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.BaseURL, "/")+path, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	SignRequest(req, c.InstanceID, c.Key, body, c.now())
	resp, err := c.client().Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if out != nil && resp.StatusCode < 300 {
		_ = json.Unmarshal(b, out)
	}
	return resp.StatusCode, nil
}

func statusErr(code int, what string) error {
	switch {
	case code == http.StatusNotFound || code == http.StatusGone:
		return ErrDeviceGone
	case code == http.StatusTooManyRequests:
		return ErrRateLimited
	}
	return fmt.Errorf("relay: %s failed with status %d", what, code)
}

// Register announces this instance and its public key (self-signed).
func (c *Client) Register(ctx context.Context, orgID string) error {
	pub := c.Key.Public().(ed25519.PublicKey)
	code, err := c.do(ctx, "POST", "/v1/instances", map[string]string{
		"instance_id": c.InstanceID, "public_key": base64.StdEncoding.EncodeToString(pub), "org_id": orgID}, nil)
	if err != nil {
		return err
	}
	if code != http.StatusCreated {
		return fmt.Errorf("relay: register failed with status %d", code)
	}
	return nil
}

// AddDevice stores a device token at the relay and returns the opaque handle.
func (c *Client) AddDevice(ctx context.Context, platform, token string) (string, error) {
	var out struct{ Handle string }
	code, err := c.do(ctx, "POST", "/v1/devices", map[string]string{"platform": platform, "token": token}, &out)
	if err != nil {
		return "", err
	}
	if code != http.StatusCreated || out.Handle == "" {
		return "", fmt.Errorf("relay: add device failed with status %d", code)
	}
	return out.Handle, nil
}

// RemoveDevice forgets a device at the relay.
func (c *Client) RemoveDevice(ctx context.Context, handle string) error {
	code, err := c.do(ctx, "DELETE", "/v1/devices/"+url.PathEscape(handle), nil, nil)
	if err != nil {
		return err
	}
	if code != http.StatusOK {
		return statusErr(code, "remove device")
	}
	return nil
}

// Push asks the relay to notify a device. Only the incident id and urgency are sent.
func (c *Client) Push(ctx context.Context, handle, incidentID, urgency string) error {
	code, err := c.do(ctx, "POST", "/v1/push", map[string]string{"handle": handle, "incident_id": incidentID, "urgency": urgency}, nil)
	if err != nil {
		return err
	}
	if code != http.StatusOK {
		return statusErr(code, "push")
	}
	return nil
}

// LoadOrCreateKey reads an Ed25519 key (base64 seed) from path, creating one
// (mode 0600) when the file does not exist.
func LoadOrCreateKey(path string) (ed25519.PrivateKey, error) {
	b, err := os.ReadFile(path)
	if err == nil {
		seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b)))
		if err != nil || len(seed) != ed25519.SeedSize {
			return nil, errors.New("relay: key file is not a base64 Ed25519 seed")
		}
		return ed25519.NewKeyFromSeed(seed), nil
	}
	if !os.IsNotExist(err) {
		return nil, err
	}
	seed := make([]byte, ed25519.SeedSize)
	if _, err := rand.Read(seed); err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, []byte(base64.StdEncoding.EncodeToString(seed)+"\n"), 0o600); err != nil {
		return nil, err
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

// ClientFromEnv builds a client from OPENDUTY_PUSH_RELAY_URL,
// OPENDUTY_PUSH_INSTANCE_ID and OPENDUTY_PUSH_KEY_FILE. It returns nil when
// push is not configured.
func ClientFromEnv() (*Client, error) {
	u, id, kf := os.Getenv("OPENDUTY_PUSH_RELAY_URL"), os.Getenv("OPENDUTY_PUSH_INSTANCE_ID"), os.Getenv("OPENDUTY_PUSH_KEY_FILE")
	if u == "" || id == "" || kf == "" {
		return nil, nil
	}
	b, err := os.ReadFile(kf)
	if err != nil {
		return nil, err
	}
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, errors.New("relay: OPENDUTY_PUSH_KEY_FILE is not a base64 Ed25519 seed")
	}
	return &Client{BaseURL: u, InstanceID: id, Key: ed25519.NewKeyFromSeed(seed)}, nil
}
