// Package oidctest is a fake OpenID Connect provider for tests: it signs real tokens, enforces
// one-time codes, PKCE and client authentication, and can produce bad tokens on request.
// Nothing but tests imports it.
package oidctest

import (
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// IdP is an OpenID Connect provider that signs real tokens, enforces one-time codes,
// PKCE and client authentication, and can be told to produce bad tokens.
type IdP struct {
	t      *testing.T
	Srv    *httptest.Server
	key    *rsa.PrivateKey
	other  *rsa.PrivateKey // a key the provider does not publish
	Secret string

	mu    sync.Mutex
	codes map[string]*Grant
	// Overrides for the discovery document.
	IssuerOverride string
	OmitIDToken    bool
	Userinfo       map[string]any
}

type Grant struct {
	challenge string
	nonce     string
	Claims    map[string]any
	Mode      string // how to sign: "", "otherkey", "none", "hs256"
	used      bool
}

func New(t *testing.T) *IdP {
	t.Helper()
	k, _ := rsa.GenerateKey(rand.Reader, 2048)
	o, _ := rsa.GenerateKey(rand.Reader, 2048)
	f := &IdP{t: t, key: k, other: o, Secret: "client-secret", codes: map[string]*Grant{}}
	f.Srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Srv.Close)
	return f
}

func (f *IdP) Issuer() string { return f.Srv.URL }

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func (f *IdP) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/.well-known/openid-configuration":
		iss := f.Issuer()
		if f.IssuerOverride != "" {
			iss = f.IssuerOverride
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": iss, "authorization_endpoint": f.Issuer() + "/authorize", "token_endpoint": f.Issuer() + "/token",
			"jwks_uri": f.Issuer() + "/jwks", "userinfo_endpoint": f.Issuer() + "/userinfo",
			"id_token_signing_alg_values_supported": []string{"RS256"}, "response_types_supported": []string{"code"}, "subject_types_supported": []string{"public"},
		})
	case "/jwks":
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "alg": "RS256", "use": "sig", "kid": "k1",
			"n": b64(f.key.N.Bytes()), "e": b64(big.NewInt(int64(f.key.E)).Bytes()),
		}}})
	case "/token":
		f.token(w, r)
	case "/userinfo":
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			http.Error(w, "no", 401)
			return
		}
		_ = json.NewEncoder(w).Encode(f.Userinfo)
	default:
		http.NotFound(w, r)
	}
}

func (f *IdP) token(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	fail := func(msg string) {
		w.WriteHeader(400)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant", "error_description": msg})
	}
	id, sec, ok := r.BasicAuth()
	if f.Secret != "" && (!ok || url.QueryEscape(id) != "od-client" || sec != f.Secret) {
		w.WriteHeader(401)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_client"})
		return
	}
	f.mu.Lock()
	g := f.codes[r.PostForm.Get("code")]
	if g != nil && g.used {
		fail("code already used")
		f.mu.Unlock()
		return
	}
	if g != nil {
		g.used = true
	}
	f.mu.Unlock()
	if r.PostForm.Get("grant_type") != "authorization_code" || g == nil {
		fail("unknown code")
		return
	}
	sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
	if b64(sum[:]) != g.challenge {
		fail("PKCE verification failed")
		return
	}
	if r.PostForm.Get("redirect_uri") == "" {
		fail("redirect_uri missing")
		return
	}
	out := map[string]any{"access_token": "at-" + r.PostForm.Get("code"), "token_type": "Bearer", "expires_in": 3600}
	if !f.OmitIDToken {
		out["id_token"] = f.sign(g)
	}
	_ = json.NewEncoder(w).Encode(out)
}

func (f *IdP) sign(g *Grant) string {
	hdr := map[string]any{"alg": "RS256", "typ": "JWT", "kid": "k1"}
	switch g.Mode {
	case "none":
		hdr["alg"] = "none"
	case "hs256":
		hdr["alg"] = "HS256" // signed with the public key as the HMAC secret
	}
	h, _ := json.Marshal(hdr)
	p, _ := json.Marshal(g.Claims)
	signing := b64(h) + "." + b64(p)
	switch g.Mode {
	case "none":
		return signing + "."
	case "hs256":
		m := hmac.New(sha256.New, f.key.N.Bytes())
		m.Write([]byte(signing))
		return signing + "." + b64(m.Sum(nil))
	}
	key := f.key
	if g.Mode == "otherkey" {
		key = f.other
	}
	d := sha256.Sum256([]byte(signing))
	sig, _ := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, d[:])
	return signing + "." + b64(sig)
}

// authorize plays the provider's side of the browser leg: given the address Start returned it
// issues a code bound to that request's nonce and PKCE challenge, and returns the callback address.
// mutate may change the claims or the way the token is signed.
func (f *IdP) Authorize(authURL string, mutate func(c map[string]any, g *Grant)) *url.URL {
	f.t.Helper()
	u, err := url.Parse(authURL)
	if err != nil {
		f.t.Fatal(err)
	}
	q := u.Query()
	now := time.Now().Unix()
	g := &Grant{challenge: q.Get("code_challenge"), nonce: q.Get("nonce"), Claims: map[string]any{
		"iss": f.Issuer(), "aud": "od-client", "sub": "user-123", "exp": now + 300, "iat": now, "nonce": q.Get("nonce"),
		"email": "ann@example.test", "email_verified": true, "name": "Ann Example",
	}}
	if mutate != nil {
		mutate(g.Claims, g)
	}
	code := b64([]byte(time.Now().String() + g.nonce))[:24]
	f.mu.Lock()
	f.codes[code] = g
	f.mu.Unlock()
	cb, _ := url.Parse(q.Get("redirect_uri"))
	cq := cb.Query()
	cq.Set("code", code)
	cq.Set("state", q.Get("state"))
	cb.RawQuery = cq.Encode()
	return cb
}
