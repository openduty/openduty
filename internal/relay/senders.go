package relay

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Multi routes by platform.
type Multi map[string]Sender

func (m Multi) Send(ctx context.Context, platform, token string, p Payload) error {
	s, ok := m[platform]
	if !ok {
		return fmt.Errorf("relay: no sender configured for %q", platform)
	}
	return s.Send(ctx, platform, token, p)
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// ---- FCM (HTTP v1) ----

// FCM sends through Firebase Cloud Messaging using a service account.
// It is exercised in tests against a local mock; it has not been run against
// Google's service, which needs credentials this repository does not have.
type FCM struct {
	ProjectID   string
	ClientEmail string
	PrivateKey  *rsa.PrivateKey
	TokenURI    string // default https://oauth2.googleapis.com/token
	APIBase     string // default https://fcm.googleapis.com
	HTTP        *http.Client
	Now         func() time.Time

	mu      sync.Mutex
	token   string
	expires time.Time
}

// FCMFromServiceAccount parses a Google service account JSON file's contents.
func FCMFromServiceAccount(raw []byte) (*FCM, error) {
	var sa struct {
		ProjectID   string `json:"project_id"`
		ClientEmail string `json:"client_email"`
		PrivateKey  string `json:"private_key"`
		TokenURI    string `json:"token_uri"`
	}
	if err := json.Unmarshal(raw, &sa); err != nil {
		return nil, err
	}
	blk, _ := pem.Decode([]byte(sa.PrivateKey))
	if blk == nil {
		return nil, errors.New("relay: service account private_key is not PEM")
	}
	k, err := x509.ParsePKCS8PrivateKey(blk.Bytes)
	if err != nil {
		return nil, err
	}
	rk, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("relay: service account key is not RSA")
	}
	return &FCM{ProjectID: sa.ProjectID, ClientEmail: sa.ClientEmail, PrivateKey: rk, TokenURI: sa.TokenURI}, nil
}

func (f *FCM) now() time.Time {
	if f.Now != nil {
		return f.Now()
	}
	return time.Now()
}

func (f *FCM) http() *http.Client {
	if f.HTTP != nil {
		return f.HTTP
	}
	return &http.Client{Timeout: 10 * time.Second}
}

func (f *FCM) accessToken(ctx context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.token != "" && f.now().Before(f.expires.Add(-time.Minute)) {
		return f.token, nil
	}
	uri := f.TokenURI
	if uri == "" {
		uri = "https://oauth2.googleapis.com/token"
	}
	hdr, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
	claims, _ := json.Marshal(map[string]any{"iss": f.ClientEmail, "scope": "https://www.googleapis.com/auth/firebase.messaging",
		"aud": uri, "iat": f.now().Unix(), "exp": f.now().Add(time.Hour).Unix()})
	signing := b64(hdr) + "." + b64(claims)
	h := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, f.PrivateKey, crypto.SHA256, h[:])
	if err != nil {
		return "", err
	}
	form := "grant_type=urn%3Aietf%3Aparams%3Aoauth%3Agrant-type%3Ajwt-bearer&assertion=" + signing + "." + b64(sig)
	req, _ := http.NewRequestWithContext(ctx, "POST", uri, strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := f.http().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var tr struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if resp.StatusCode != 200 || json.Unmarshal(b, &tr) != nil || tr.AccessToken == "" {
		return "", fmt.Errorf("relay: fcm token exchange failed (%d)", resp.StatusCode)
	}
	f.token, f.expires = tr.AccessToken, f.now().Add(time.Duration(tr.ExpiresIn)*time.Second)
	return f.token, nil
}

func (f *FCM) Send(ctx context.Context, _ string, deviceToken string, p Payload) error {
	tok, err := f.accessToken(ctx)
	if err != nil {
		return err
	}
	base := f.APIBase
	if base == "" {
		base = "https://fcm.googleapis.com"
	}
	prio := "NORMAL"
	if p.Urgency == "high" {
		prio = "HIGH"
	}
	body, _ := json.Marshal(map[string]any{"message": map[string]any{
		"token": deviceToken,
		// Data-only for high urgency so the app can raise its own alarm channel;
		// the notification block carries the constant title for low urgency.
		"data":    map[string]string{"incident_id": p.IncidentID, "urgency": p.Urgency, "title": p.Title},
		"android": map[string]any{"priority": prio},
	}})
	req, _ := http.NewRequestWithContext(ctx, "POST", base+"/v1/projects/"+f.ProjectID+"/messages:send", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := f.http().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	rb, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode == 404 || (resp.StatusCode == 400 && bytes.Contains(rb, []byte("UNREGISTERED"))) {
		return ErrTokenInvalid
	}
	if resp.StatusCode != 200 {
		return fmt.Errorf("relay: fcm returned %d", resp.StatusCode)
	}
	return nil
}

// ---- APNs ----

// APNs sends through Apple's HTTP/2 provider API using a token-based key.
// Like FCM it is tested only against a local mock. Critical alerts additionally
// require an Apple entitlement for the app; without it the system treats them
// as time-sensitive.
type APNs struct {
	KeyID, TeamID, Topic string
	Key                  *ecdsa.PrivateKey
	Base                 string // default https://api.push.apple.com
	HTTP                 *http.Client
	Now                  func() time.Time

	mu    sync.Mutex
	jwt   string
	jwtAt time.Time
}

// APNsFromP8 parses an Apple .p8 key.
func APNsFromP8(p8 []byte, keyID, teamID, topic string) (*APNs, error) {
	blk, _ := pem.Decode(p8)
	if blk == nil {
		return nil, errors.New("relay: apns key is not PEM")
	}
	k, err := x509.ParsePKCS8PrivateKey(blk.Bytes)
	if err != nil {
		return nil, err
	}
	ek, ok := k.(*ecdsa.PrivateKey)
	if !ok {
		return nil, errors.New("relay: apns key is not ECDSA")
	}
	return &APNs{KeyID: keyID, TeamID: teamID, Topic: topic, Key: ek}, nil
}

func (a *APNs) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

func (a *APNs) providerToken() (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.jwt != "" && a.now().Sub(a.jwtAt) < 40*time.Minute { // Apple wants a refresh between 20 and 60 minutes
		return a.jwt, nil
	}
	hdr, _ := json.Marshal(map[string]string{"alg": "ES256", "kid": a.KeyID})
	cl, _ := json.Marshal(map[string]any{"iss": a.TeamID, "iat": a.now().Unix()})
	signing := b64(hdr) + "." + b64(cl)
	h := sha256.Sum256([]byte(signing))
	r, s, err := ecdsa.Sign(rand.Reader, a.Key, h[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	a.jwt, a.jwtAt = signing+"."+b64(sig), a.now()
	return a.jwt, nil
}

func (a *APNs) Send(ctx context.Context, _ string, deviceToken string, p Payload) error {
	jwt, err := a.providerToken()
	if err != nil {
		return err
	}
	base := a.Base
	if base == "" {
		base = "https://api.push.apple.com"
	}
	aps := map[string]any{"alert": map[string]string{"title": p.Title}}
	if p.Urgency == "high" {
		aps["interruption-level"] = "critical"
		aps["sound"] = map[string]any{"critical": 1, "name": "default", "volume": 1.0}
	} else {
		aps["interruption-level"] = "passive"
	}
	body, _ := json.Marshal(map[string]any{"aps": aps, "incident_id": p.IncidentID, "urgency": p.Urgency})
	req, _ := http.NewRequestWithContext(ctx, "POST", base+"/3/device/"+deviceToken, bytes.NewReader(body))
	req.Header.Set("authorization", "bearer "+jwt)
	req.Header.Set("apns-topic", a.Topic)
	req.Header.Set("apns-push-type", "alert")
	if p.Urgency == "high" {
		req.Header.Set("apns-priority", "10")
	} else {
		req.Header.Set("apns-priority", "5")
	}
	c := a.HTTP
	if c == nil {
		c = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	rb, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode == 410 || (resp.StatusCode == 400 && bytes.Contains(rb, []byte("BadDeviceToken"))) {
		return ErrTokenInvalid
	}
	if resp.StatusCode != 200 {
		return fmt.Errorf("relay: apns returned %d", resp.StatusCode)
	}
	return nil
}
