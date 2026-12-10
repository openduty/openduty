package oidcauth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/openduty/openduty/internal/oidcauth/oidctest"
)

var secret = []byte("oidc-test-signing-secret")

func newProv(t *testing.T, f *oidctest.IdP, tweak func(*Config)) *Provider {
	t.Helper()
	cfg := Config{Issuer: f.Issuer(), ClientID: "od-client", ClientSecret: f.Secret, RedirectURL: "https://od.example/api/v1/auth/oidc/callback"}
	if tweak != nil {
		tweak(&cfg)
	}
	p, err := New(cfg, secret)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// signIn runs Start, the provider's side, and Callback. The cookie jar is the single cookie the browser would carry.
func signIn(t *testing.T, p *Provider, f *oidctest.IdP, mutate func(map[string]any, *oidctest.Grant)) (Result, error, *httptest.ResponseRecorder) {
	t.Helper()
	w := httptest.NewRecorder()
	authURL, err := p.Start(context.Background(), w, true, "/incidents/", "app")
	if err != nil {
		t.Fatal(err)
	}
	cb := f.Authorize(authURL, mutate)
	r := httptest.NewRequest("GET", cb.RequestURI(), nil)
	for _, c := range w.Result().Cookies() {
		r.AddCookie(c)
	}
	w2 := httptest.NewRecorder()
	res, err := p.Callback(context.Background(), w2, r, true)
	return res, err, w2
}

func TestSignInHappyPath(t *testing.T) {
	f := oidctest.New(t)
	p := newProv(t, f, nil)

	w := httptest.NewRecorder()
	authURL, err := p.Start(context.Background(), w, true, "/oncall/", "app")
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(authURL)
	q := u.Query()
	if !strings.HasPrefix(authURL, f.Issuer()+"/authorize?") || q.Get("response_type") != "code" || q.Get("client_id") != "od-client" ||
		q.Get("redirect_uri") != "https://od.example/api/v1/auth/oidc/callback" || q.Get("code_challenge_method") != "S256" ||
		q.Get("code_challenge") == "" || q.Get("state") == "" || q.Get("nonce") == "" {
		t.Fatalf("authorization request: %s", authURL)
	}
	for _, sc := range []string{"openid", "email", "profile"} {
		if !strings.Contains(" "+q.Get("scope")+" ", " "+sc+" ") {
			t.Errorf("scope %q missing from %q", sc, q.Get("scope"))
		}
	}
	cs := w.Result().Cookies()
	if len(cs) != 1 || cs[0].Name != CookieName || !cs[0].HttpOnly || !cs[0].Secure || cs[0].SameSite != http.SameSiteLaxMode ||
		cs[0].Path != "/api/v1/auth/oidc/" || cs[0].MaxAge != 600 {
		t.Fatalf("state cookie: %+v", cs)
	}
	if strings.Contains(cs[0].Value, q.Get("state")) || strings.Contains(cs[0].Value, q.Get("nonce")) {
		t.Fatal("the cookie carries state in the clear")
	}
	cb := f.Authorize(authURL, nil)
	r := httptest.NewRequest("GET", cb.RequestURI(), nil)
	r.AddCookie(cs[0])
	w2 := httptest.NewRecorder()
	res, err := p.Callback(context.Background(), w2, r, true)
	if err != nil {
		t.Fatal(err)
	}
	if res.Profile.Issuer != f.Issuer() || res.Profile.Subject != "user-123" || res.Profile.Email != "ann@example.test" ||
		!res.Profile.EmailVerified || res.Profile.Name != "Ann Example" || res.Next != "/oncall/" || res.Client != "app" {
		t.Fatalf("%+v", res)
	}
	// The cookie is cleared whatever happens.
	if c := w2.Result().Cookies(); len(c) != 1 || c[0].MaxAge >= 0 || c[0].Value != "" {
		t.Fatalf("the state cookie was not cleared: %+v", c)
	}
}

func TestStateAndCookieProtections(t *testing.T) {
	f := oidctest.New(t)
	p := newProv(t, f, nil)
	start := func() (string, *http.Cookie) {
		w := httptest.NewRecorder()
		a, err := p.Start(context.Background(), w, false, "", "app")
		if err != nil {
			t.Fatal(err)
		}
		return a, w.Result().Cookies()[0]
	}
	call := func(cb *url.URL, c *http.Cookie) error {
		r := httptest.NewRequest("GET", cb.RequestURI(), nil)
		if c != nil {
			r.AddCookie(c)
		}
		_, err := p.Callback(context.Background(), httptest.NewRecorder(), r, false)
		return err
	}

	a, c := start()
	// No cookie: a callback that was not started in this browser (login CSRF).
	if err := call(f.Authorize(a, nil), nil); !errors.Is(err, ErrState) {
		t.Errorf("no cookie: %v", err)
	}
	// A cookie from another sign-in does not match this callback's state.
	_, c2 := start()
	if err := call(f.Authorize(a, nil), c2); !errors.Is(err, ErrState) {
		t.Errorf("another sign-in's cookie: %v", err)
	}
	// Wrong or missing state parameter.
	cb := f.Authorize(a, nil)
	q := cb.Query()
	q.Set("state", "forged")
	cb.RawQuery = q.Encode()
	if err := call(cb, c); !errors.Is(err, ErrState) {
		t.Errorf("forged state: %v", err)
	}
	q.Del("state")
	cb.RawQuery = q.Encode()
	if err := call(cb, c); !errors.Is(err, ErrState) {
		t.Errorf("no state: %v", err)
	}
	// Tampered, truncated and junk cookies.
	for name, v := range map[string]string{"tampered": c.Value[:len(c.Value)-3] + "AAA", "truncated": c.Value[:20], "junk": "not base64 !!", "empty": ""} {
		bad := *c
		bad.Value = v
		if err := call(f.Authorize(a, nil), &bad); !errors.Is(err, ErrState) {
			t.Errorf("%s cookie: %v", name, err)
		}
	}
	// A cookie sealed for another purpose (or with another key) is not accepted.
	other, _ := New(Config{Issuer: f.Issuer(), ClientID: "od-client", RedirectURL: "https://od.example/cb"}, []byte("another secret"))
	wo := httptest.NewRecorder()
	ao, _ := other.Start(context.Background(), wo, false, "", "app")
	if err := call(f.Authorize(ao, nil), wo.Result().Cookies()[0]); !errors.Is(err, ErrState) {
		t.Errorf("a cookie from a server with another secret: %v", err)
	}
	// Expired: ten minutes and a bit later.
	late := newProv(t, f, func(cf *Config) { cf.Now = func() time.Time { return time.Now().Add(11 * time.Minute) } })
	r := httptest.NewRequest("GET", f.Authorize(a, nil).RequestURI(), nil)
	r.AddCookie(c)
	if _, err := late.Callback(context.Background(), httptest.NewRecorder(), r, false); !errors.Is(err, ErrState) {
		t.Errorf("an expired cookie: %v", err)
	}
	// The real thing still works with the original cookie.
	if err := call(f.Authorize(a, nil), c); err != nil {
		t.Errorf("the genuine callback: %v", err)
	}
}

func TestProviderErrorsAndReplay(t *testing.T) {
	f := oidctest.New(t)
	p := newProv(t, f, nil)
	w := httptest.NewRecorder()
	a, _ := p.Start(context.Background(), w, false, "", "app")
	ck := w.Result().Cookies()[0]
	call := func(rawquery string) error {
		r := httptest.NewRequest("GET", "/api/v1/auth/oidc/callback?"+rawquery, nil)
		r.AddCookie(ck)
		_, err := p.Callback(context.Background(), httptest.NewRecorder(), r, false)
		return err
	}
	st := mustState(t, a)
	if err := call("state=" + st + "&error=access_denied&error_description=%3Cscript%3E"); !errors.Is(err, ErrProvider) {
		t.Errorf("provider error: %v", err)
	} else if strings.Contains(err.Error(), "script") {
		t.Error("provider text echoed in the error")
	}
	if err := call("state=" + st); !errors.Is(err, ErrProvider) {
		t.Errorf("no code: %v", err)
	}
	if err := call("state=" + st + "&code=made-up"); !errors.Is(err, ErrProvider) {
		t.Errorf("unknown code: %v", err)
	}
	// A code works once: the second exchange is refused by the provider.
	cb := f.Authorize(a, nil)
	r := httptest.NewRequest("GET", cb.RequestURI(), nil)
	r.AddCookie(ck)
	if _, err := p.Callback(context.Background(), httptest.NewRecorder(), r, false); err != nil {
		t.Fatal(err)
	}
	r = httptest.NewRequest("GET", cb.RequestURI(), nil)
	r.AddCookie(ck)
	if _, err := p.Callback(context.Background(), httptest.NewRecorder(), r, false); !errors.Is(err, ErrProvider) {
		t.Errorf("a replayed code: %v", err)
	}
	// Wrong client secret: the provider refuses the exchange.
	bad := newProv(t, f, func(c *Config) { c.ClientSecret = "wrong" })
	if _, err, _ := signIn(t, bad, f, nil); !errors.Is(err, ErrProvider) {
		t.Errorf("wrong client secret: %v", err)
	}
}

func mustState(t *testing.T, authURL string) string {
	u, err := url.Parse(authURL)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query().Get("state")
}

func TestIDTokenIsVerified(t *testing.T) {
	f := oidctest.New(t)
	p := newProv(t, f, nil)
	now := time.Now().Unix()
	for name, mut := range map[string]func(map[string]any, *oidctest.Grant){
		"wrong audience":                      func(c map[string]any, _ *oidctest.Grant) { c["aud"] = "someone-else" },
		"audience list without us":            func(c map[string]any, _ *oidctest.Grant) { c["aud"] = []string{"a", "b"} },
		"wrong issuer":                        func(c map[string]any, _ *oidctest.Grant) { c["iss"] = "https://evil.example" },
		"expired":                             func(c map[string]any, _ *oidctest.Grant) { c["exp"] = now - 3600 },
		"no expiry":                           func(c map[string]any, _ *oidctest.Grant) { delete(c, "exp") },
		"wrong nonce":                         func(c map[string]any, _ *oidctest.Grant) { c["nonce"] = "replayed-from-elsewhere" },
		"no nonce":                            func(c map[string]any, _ *oidctest.Grant) { delete(c, "nonce") },
		"no subject":                          func(c map[string]any, _ *oidctest.Grant) { delete(c, "sub") },
		"empty subject":                       func(c map[string]any, _ *oidctest.Grant) { c["sub"] = "" },
		"signed by an unknown key":            func(_ map[string]any, g *oidctest.Grant) { g.Mode = "otherkey" },
		"alg none":                            func(_ map[string]any, g *oidctest.Grant) { g.Mode = "none" },
		"hs256 with the public key as secret": func(_ map[string]any, g *oidctest.Grant) { g.Mode = "hs256" },
	} {
		if res, err, _ := signIn(t, p, f, mut); !errors.Is(err, ErrToken) {
			t.Errorf("%s: accepted (%+v) or wrong error: %v", name, res.Profile, err)
		}
	}
	// A token response without an ID token is not a sign-in.
	f.OmitIDToken = true
	if _, err, _ := signIn(t, p, f, nil); !errors.Is(err, ErrToken) {
		t.Errorf("no id_token: %v", err)
	}
	f.OmitIDToken = false
	// A matching audience in a list is fine; the genuine token still works.
	if _, err, _ := signIn(t, p, f, func(c map[string]any, _ *oidctest.Grant) { c["aud"] = []string{"x", "od-client"} }); err != nil {
		t.Errorf("audience list including us: %v", err)
	}
	if _, err, _ := signIn(t, p, f, nil); err != nil {
		t.Errorf("genuine token: %v", err)
	}
}

func TestEmailClaims(t *testing.T) {
	f := oidctest.New(t)
	p := newProv(t, f, nil)
	get := func(p *Provider, mut func(map[string]any, *oidctest.Grant)) Result {
		t.Helper()
		res, err, _ := signIn(t, p, f, mut)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if r := get(p, func(c map[string]any, _ *oidctest.Grant) { c["email_verified"] = "true" }); !r.Profile.EmailVerified {
		t.Error(`email_verified "true" (a string, as some providers send it) was not accepted`)
	}
	if r := get(p, func(c map[string]any, _ *oidctest.Grant) { c["email_verified"] = "false" }); r.Profile.EmailVerified {
		t.Error(`"false" counted as verified`)
	}
	if r := get(p, func(c map[string]any, _ *oidctest.Grant) { c["email_verified"] = false }); r.Profile.EmailVerified {
		t.Error("false counted as verified")
	}
	if r := get(p, func(c map[string]any, _ *oidctest.Grant) { delete(c, "email_verified") }); r.Profile.EmailVerified {
		t.Error("an absent claim counted as verified")
	}
	// Opting in to unverified addresses.
	trust := newProv(t, f, func(c *Config) { c.TrustUnverifiedEmail = true })
	if r := get(trust, func(c map[string]any, _ *oidctest.Grant) { delete(c, "email_verified") }); !r.Profile.EmailVerified {
		t.Error("TrustUnverifiedEmail had no effect")
	}
	// The name falls back to preferred_username, then to nothing.
	if r := get(p, func(c map[string]any, _ *oidctest.Grant) { delete(c, "name"); c["preferred_username"] = "annx" }); r.Profile.Name != "annx" {
		t.Errorf("%q", r.Profile.Name)
	}
	// Address missing from the ID token: the userinfo endpoint is asked, and only trusted for the same subject.
	f.Userinfo = map[string]any{"sub": "user-123", "email": "from-userinfo@example.test", "email_verified": true, "name": "Ui Name"}
	r := get(p, func(c map[string]any, _ *oidctest.Grant) {
		delete(c, "email")
		delete(c, "email_verified")
		delete(c, "name")
	})
	if r.Profile.Email != "from-userinfo@example.test" || !r.Profile.EmailVerified || r.Profile.Name != "Ui Name" {
		t.Errorf("userinfo fallback: %+v", r.Profile)
	}
	f.Userinfo = map[string]any{"sub": "someone-else", "email": "victim@example.test", "email_verified": true}
	if r := get(p, func(c map[string]any, _ *oidctest.Grant) { delete(c, "email"); delete(c, "email_verified") }); r.Profile.Email != "" || r.Profile.EmailVerified {
		t.Errorf("userinfo for another subject was believed: %+v", r.Profile)
	}
}

func TestAllowedDomains(t *testing.T) {
	f := oidctest.New(t)
	p := newProv(t, f, func(c *Config) { c.AllowedDomains = []string{"Example.Test", " @corp.test "} })
	for email, ok := range map[string]bool{
		"ann@example.test": true, "ANN@EXAMPLE.TEST": true, "bob@corp.test": true,
		"ann@evil.test": false, "ann@sub.example.test": false, "ann@notexample.test": false, "ann@example.test.evil.test": false,
		"example.test": false, "@example.test": false, "": false, "ann@evil.test@example.test": true,
	} {
		_, err, _ := signIn(t, p, f, func(c map[string]any, _ *oidctest.Grant) { c["email"] = email })
		if ok && err != nil {
			t.Errorf("%q refused: %v", email, err)
		}
		if !ok && !errors.Is(err, ErrDomain) {
			t.Errorf("%q: %v", email, err)
		}
	}
	// No list, no restriction.
	open := newProv(t, f, nil)
	if _, err, _ := signIn(t, open, f, func(c map[string]any, _ *oidctest.Grant) { c["email"] = "anyone@anywhere.test" }); err != nil {
		t.Error(err)
	}
}

func TestDiscoveryIsLazyAndChecksTheIssuer(t *testing.T) {
	f := oidctest.New(t)
	// The server starts even when the provider is down.
	url := f.Issuer()
	f.Srv.Close()
	p, err := New(Config{Issuer: url, ClientID: "od-client", RedirectURL: "https://od.example/cb"}, secret)
	if err != nil {
		t.Fatalf("New must not contact the provider: %v", err)
	}
	if _, err := p.Start(context.Background(), httptest.NewRecorder(), false, "", "app"); !errors.Is(err, ErrProvider) {
		t.Fatalf("%v", err)
	}
	// A discovery document that names a different issuer is refused.
	g := oidctest.New(t)
	g.IssuerOverride = "https://not-the-issuer.example"
	if _, err := newProv(t, g, nil).Start(context.Background(), httptest.NewRecorder(), false, "", "app"); !errors.Is(err, ErrProvider) {
		t.Fatalf("issuer mismatch: %v", err)
	}
}

func TestConfigValidationAndNext(t *testing.T) {
	ok := Config{Issuer: "https://idp.example", ClientID: "c", RedirectURL: "https://od.example/cb"}
	for name, mut := range map[string]func(*Config){
		"no issuer": func(c *Config) { c.Issuer = "" }, "no client": func(c *Config) { c.ClientID = "" }, "no redirect": func(c *Config) { c.RedirectURL = "" },
		"issuer not http": func(c *Config) { c.Issuer = "ftp://idp.example" }, "issuer junk": func(c *Config) { c.Issuer = "not a url" },
		"redirect junk": func(c *Config) { c.RedirectURL = "::" },
	} {
		c := ok
		mut(&c)
		if _, err := New(c, secret); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := New(ok, nil); err == nil {
		t.Error("accepted without a signing secret")
	}
	if p, err := New(ok, secret); err != nil || p.Label() != "Sign in with SSO" {
		t.Errorf("%v", err)
	}
	c := ok
	c.Label = "Sign in with Acme"
	if p, _ := New(c, secret); p.Label() != "Sign in with Acme" {
		t.Error("label")
	}
	for in, want := range map[string]string{
		"/incidents/": "/incidents/", "/oncall/?x=1": "/oncall/?x=1", "": "", "incidents": "", "//evil.example": "", "/\\evil.example": "",
		"https://evil.example": "", "/ok\r\nSet-Cookie: x=1": "", "/" + strings.Repeat("a", 400): "",
	} {
		if got := SafeNext(in); got != want {
			t.Errorf("SafeNext(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestClientLabelIsNormalised(t *testing.T) {
	f := oidctest.New(t)
	p := newProv(t, f, nil)
	for in, want := range map[string]string{"web": "web", "app": "app", "": "app", "evil": "app", "WEB": "app", "web\r\n": "app"} {
		w := httptest.NewRecorder()
		a, err := p.Start(context.Background(), w, false, "", in)
		if err != nil {
			t.Fatal(err)
		}
		cb := f.Authorize(a, nil)
		r := httptest.NewRequest("GET", cb.RequestURI(), nil)
		r.AddCookie(w.Result().Cookies()[0])
		res, err := p.Callback(context.Background(), httptest.NewRecorder(), r, false)
		if err != nil || res.Client != want {
			t.Errorf("client %q came back as %q (%v)", in, res.Client, err)
		}
	}
}

func TestADownProviderIsNotHammered(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++; http.Error(w, "down", 503) }))
	defer srv.Close()
	p, err := New(Config{Issuer: srv.URL, ClientID: "c", RedirectURL: "https://od.example/cb"}, secret)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if _, err := p.Start(context.Background(), httptest.NewRecorder(), false, "", "app"); !errors.Is(err, ErrProvider) {
			t.Fatalf("%v", err)
		}
	}
	if hits != 1 {
		t.Fatalf("the provider was contacted %d times in a burst", hits)
	}
	// After the pause it is tried again.
	p.failedAt = time.Now().Add(-11 * time.Second)
	_, _ = p.Start(context.Background(), httptest.NewRecorder(), false, "", "app")
	if hits != 2 {
		t.Fatalf("%d", hits)
	}
}

func TestOnlyAsymmetricSigningAlgorithmsAreAcceptedByDefault(t *testing.T) {
	p, _ := New(Config{Issuer: "https://idp.example", ClientID: "c", RedirectURL: "https://od.example/cb"}, secret)
	if len(p.cfg.SigningAlgs) == 0 {
		t.Fatal("no algorithms")
	}
	for _, a := range p.cfg.SigningAlgs {
		if strings.HasPrefix(a, "HS") || strings.EqualFold(a, "none") || a == "" {
			t.Errorf("%q must never be accepted for ID tokens", a)
		}
	}
}
