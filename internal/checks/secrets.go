package checks

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// Secrets are a check's credentials: HTTP basic auth, a bearer token and secret
// headers. They are stored encrypted, never returned by the API (only which
// kinds are set, and header *names*), and merged into the config only when the
// check is handed to an agent.
type Secrets struct {
	BasicAuth   *BasicAuth        `json:"basic_auth,omitempty"`
	BearerToken string            `json:"bearer_token,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	// Vars are named secret values a journey uses as {{secret.name}} in its steps.
	Vars map[string]string `json:"vars,omitempty"`
}

type BasicAuth struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func (s Secrets) Empty() bool {
	return s.BasicAuth == nil && s.BearerToken == "" && len(s.Headers) == 0 && len(s.Vars) == 0
}

// Summary says what is set without revealing it.
func (s Secrets) Summary() map[string]any {
	names := make([]string, 0, len(s.Headers))
	for k := range s.Headers {
		names = append(names, k)
	}
	sort.Strings(names)
	vars := make([]string, 0, len(s.Vars))
	for k := range s.Vars {
		vars = append(vars, k)
	}
	sort.Strings(vars)
	return map[string]any{"basic_auth": s.BasicAuth != nil, "bearer_token": s.BearerToken != "", "header_names": names, "var_names": vars}
}

var headerName = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

var varName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,31}$`)

func (s Secrets) Validate() error {
	if s.BasicAuth != nil && (s.BasicAuth.Username == "" || len(s.BasicAuth.Username) > 256 || len(s.BasicAuth.Password) > 1024 || strings.Contains(s.BasicAuth.Username, ":")) {
		return errors.New("basic_auth needs a username (without ':') and a password under 1024 bytes")
	}
	if len(s.BearerToken) > 4096 || strings.ContainsAny(s.BearerToken, "\r\n") {
		return errors.New("bearer_token is invalid")
	}
	if s.BearerToken != "" && s.BasicAuth != nil {
		return errors.New("use either basic_auth or bearer_token, not both: they share the Authorization header")
	}
	if len(s.Vars) > 10 {
		return errors.New("at most 10 secret variables")
	}
	for k, v := range s.Vars {
		if !varName.MatchString(k) || v == "" || len(v) > 4096 || strings.ContainsAny(v, "\r\n") {
			return fmt.Errorf("secret variable %q is invalid: use a name of letters, digits and underscores starting with a letter, and a value of up to 4096 bytes without line breaks", k)
		}
	}
	if len(s.Headers) > 20 {
		return errors.New("at most 20 secret headers")
	}
	for k, v := range s.Headers {
		if !headerName.MatchString(k) || strings.ContainsAny(v, "\r\n") || len(v) > 4096 {
			return fmt.Errorf("secret header %q is invalid", k)
		}
		if strings.EqualFold(k, "authorization") && (s.BasicAuth != nil || s.BearerToken != "") {
			return errors.New("Authorization is already set by basic_auth/bearer_token")
		}
	}
	return nil
}

// Merge returns cfg with the secrets applied, ready for a probe. cfg is not modified.
func (s Secrets) Merge(cfg map[string]any) map[string]any {
	out := make(map[string]any, len(cfg)+4)
	for k, v := range cfg {
		out[k] = v
	}
	if s.BasicAuth != nil {
		out["basic_auth"] = map[string]any{"username": s.BasicAuth.Username, "password": s.BasicAuth.Password}
	}
	if s.BearerToken != "" {
		out["bearer_token"] = s.BearerToken
	}
	if len(s.Vars) > 0 {
		v := make(map[string]any, len(s.Vars))
		for k, x := range s.Vars {
			v[k] = x
		}
		out["secret_vars"] = v
	}
	if len(s.Headers) > 0 {
		h := map[string]any{}
		if old, ok := cfg["headers"].(map[string]any); ok {
			for k, v := range old {
				h[k] = v
			}
		}
		for k, v := range s.Headers {
			h[k] = v
		}
		out["headers"] = h
		names := make([]any, 0, len(s.Headers))
		for k := range s.Headers {
			names = append(names, k)
		}
		out["secret_headers"] = names
	}
	return out
}

// Box encrypts secrets with AES-256-GCM. The check id is bound as additional
// data, so a ciphertext copied onto another check will not open.
type Box struct{ aead cipher.AEAD }

// NewBox takes a 32-byte key.
func NewBox(key []byte) (*Box, error) {
	if len(key) != 32 {
		return nil, errors.New("secrets key must be 32 bytes")
	}
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	g, err := cipher.NewGCM(b)
	if err != nil {
		return nil, err
	}
	return &Box{g}, nil
}

// BoxFromEnv uses OPENDUTY_SECRETS_KEY (base64, 32 bytes) when set; otherwise it
// derives a key from the signing secret. With neither, secrets are unavailable (nil Box).
func BoxFromEnv(secretsKey, signingSecret string) (*Box, error) {
	if secretsKey != "" {
		k, err := base64.StdEncoding.DecodeString(secretsKey)
		if err != nil || len(k) != 32 {
			return nil, errors.New("OPENDUTY_SECRETS_KEY must be 32 bytes, base64-encoded")
		}
		return NewBox(k)
	}
	if signingSecret == "" {
		return nil, nil
	}
	k, err := hkdf.Key(sha256.New, []byte(signingSecret), nil, "openduty check secrets v1", 32)
	if err != nil {
		return nil, err
	}
	return NewBox(k)
}

func (b *Box) Seal(checkID string, s Secrets) ([]byte, error) {
	if b == nil {
		return nil, errors.New("secrets are not enabled: set OPENDUTY_SECRETS_KEY (or OPENDUTY_SIGNING_SECRET)")
	}
	plain, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return b.aead.Seal(nonce, nonce, plain, []byte(checkID)), nil
}

func (b *Box) Open(checkID string, blob []byte) (Secrets, error) {
	var s Secrets
	if b == nil {
		return s, errors.New("secrets are not enabled")
	}
	n := b.aead.NonceSize()
	if len(blob) < n {
		return s, errors.New("secret blob too short")
	}
	plain, err := b.aead.Open(nil, blob[:n], blob[n:], []byte(checkID))
	if err != nil {
		return s, errors.New("cannot decrypt check secrets (wrong key, or the data was moved)")
	}
	return s, json.Unmarshal(plain, &s)
}
