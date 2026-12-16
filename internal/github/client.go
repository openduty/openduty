package github

import (
	"context"
	"crypto"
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
	"regexp"
	"sync"
	"time"
)

var repoRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// Client authenticates as a GitHub App installation. Evidence reads use a
// read-only token separate from workflow dispatch.
type Client struct {
	AppID   int64
	Key     *rsa.PrivateKey
	BaseURL string // default https://api.github.com
	HTTP    *http.Client

	mu     sync.Mutex
	tokens map[int64]cachedToken
}

type cachedToken struct {
	tok string
	exp time.Time
}

// ParseKey parses an RSA private key in PKCS#1 or PKCS#8 PEM form.
func ParseKey(pemBytes []byte) (*rsa.PrivateKey, error) {
	b, _ := pem.Decode(pemBytes)
	if b == nil {
		return nil, errors.New("github: private key is not PEM")
	}
	if k, err := x509.ParsePKCS1PrivateKey(b.Bytes); err == nil {
		return k, nil
	}
	k, err := x509.ParsePKCS8PrivateKey(b.Bytes)
	if err != nil {
		return nil, fmt.Errorf("github: parse private key: %w", err)
	}
	rk, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("github: private key is not RSA")
	}
	return rk, nil
}

func (c *Client) base() string {
	if c.BaseURL != "" {
		return c.BaseURL
	}
	return "https://api.github.com"
}

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 20 * time.Second}
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// appJWT signs a short-lived RS256 JWT identifying the app.
func (c *Client) appJWT(now time.Time) (string, error) {
	hdr, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
	claims, _ := json.Marshal(map[string]any{"iss": c.AppID, "iat": now.Add(-time.Minute).Unix(), "exp": now.Add(9 * time.Minute).Unix()})
	in := b64(hdr) + "." + b64(claims)
	sum := sha256.Sum256([]byte(in))
	sig, err := rsa.SignPKCS1v15(rand.Reader, c.Key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return in + "." + b64(sig), nil
}

func (c *Client) installationToken(ctx context.Context, id int64) (string, error) {
	c.mu.Lock()
	if t, ok := c.tokens[id]; ok && time.Until(t.exp) > time.Minute {
		c.mu.Unlock()
		return t.tok, nil
	}
	c.mu.Unlock()
	jwt, err := c.appJWT(time.Now())
	if err != nil {
		return "", err
	}
	// Request only what we read: repository metadata and Actions, read-only.
	body := `{"permissions":{"actions":"read","checks":"read","metadata":"read"}}`
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("%s/app/installations/%d/access_tokens", c.base(), id), stringsReader(body))
	req.Header.Set("Authorization", "Bearer "+jwt)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := c.http().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusCreated {
		return "", fmt.Errorf("github: installation token: HTTP %d", resp.StatusCode)
	}
	var out struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := json.Unmarshal(b, &out); err != nil || out.Token == "" {
		return "", errors.New("github: malformed installation token response")
	}
	c.mu.Lock()
	if c.tokens == nil {
		c.tokens = map[int64]cachedToken{}
	}
	c.tokens[id] = cachedToken{out.Token, out.ExpiresAt}
	c.mu.Unlock()
	return out.Token, nil
}

func (c *Client) get(ctx context.Context, inst int64, path string, limit int64) ([]byte, error) {
	tok, err := c.installationToken(ctx, inst)
	if err != nil {
		return nil, err
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, c.base()+path, nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := c.http().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("github: GET %s: HTTP %d", path, resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, limit))
}

func (c *Client) FailedJobs(ctx context.Context, inst int64, repo string, runID int64) ([]Job, error) {
	if !repoRE.MatchString(repo) {
		return nil, errors.New("github: invalid repository name")
	}
	b, err := c.get(ctx, inst, fmt.Sprintf("/repos/%s/actions/runs/%d/jobs?filter=latest&per_page=100", repo, runID), 4<<20)
	if err != nil {
		return nil, err
	}
	var out struct {
		Jobs []struct {
			ID         int64  `json:"id"`
			Name       string `json:"name"`
			Conclusion string `json:"conclusion"`
			Steps      []struct {
				Name       string `json:"name"`
				Conclusion string `json:"conclusion"`
			} `json:"steps"`
		} `json:"jobs"`
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	var jobs []Job
	for _, j := range out.Jobs {
		if j.Conclusion != "failure" && j.Conclusion != "timed_out" {
			continue
		}
		job := Job{ID: j.ID, Name: j.Name}
		for _, s := range j.Steps {
			if s.Conclusion == "failure" || s.Conclusion == "timed_out" {
				job.FailedSteps = append(job.FailedSteps, s.Name)
			}
		}
		jobs = append(jobs, job)
	}
	return jobs, nil
}

func (c *Client) JobLog(ctx context.Context, inst int64, repo string, jobID int64) (string, error) {
	if !repoRE.MatchString(repo) {
		return "", errors.New("github: invalid repository name")
	}
	b, err := c.get(ctx, inst, fmt.Sprintf("/repos/%s/actions/jobs/%d/logs", repo, jobID), 2<<20)
	return string(b), err
}
