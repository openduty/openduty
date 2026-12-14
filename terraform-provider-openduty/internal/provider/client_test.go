package provider

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPlainHTTPIsAcceptedOnlyForTheLocalMachine(t *testing.T) {
	for url, ok := range map[string]bool{
		"https://duty.example.com":   true,
		"https://duty.example.com/":  true,
		"http://localhost:8080":      true,
		"http://127.0.0.1:8080":      true,
		"http://[::1]:8080":          true,
		"http://duty.example.com":    false,
		"http://10.0.0.5":            false,
		"http://localhost.evil.test": false,
		"ftp://duty.example.com":     false,
		"duty.example.com":           false,
		"":                           false,
	} {
		_, err := checkEndpoint(url)
		if (err == nil) != ok {
			t.Errorf("%q: err=%v, want ok=%v", url, err, ok)
		}
	}
	if got, _ := checkEndpoint("https://duty.example.com/base/?x=1#f"); got != "https://duty.example.com/base" {
		t.Fatalf("%q", got)
	}
}

func TestLoginRefusesWhatAProviderCannotDoAndNeverEchoesSecrets(t *testing.T) {
	const pw = "s3cret-password-value"
	var sawAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAuth = r.Header.Get("Authorization")
		switch {
		case r.URL.Path == "/api/v1/auth/login":
			var b struct{ Email, Password string }
			_ = decodeJSON(r, &b)
			switch b.Email {
			case "twofactor@x":
				w.Write([]byte(`{"two_factor_required":true,"challenge":"c"}`))
			case "ok@x":
				w.Write([]byte(`{"token":"tok-123"}`))
			default:
				w.WriteHeader(401)
				w.Write([]byte(`{"error":"invalid credentials, you sent ` + b.Password + `"}`))
			}
		case r.URL.Path == "/api/v1/ping":
			w.WriteHeader(403)
			w.Write([]byte(`{"error":"requires manage"}`))
		}
	}))
	defer srv.Close()
	ctx := context.Background()

	if _, err := Login(ctx, srv.URL, "twofactor@x", pw, ""); err == nil || !strings.Contains(err.Error(), "two-factor") {
		t.Fatalf("%v", err)
	}
	_, err := Login(ctx, srv.URL, "bad@x", pw, "")
	if err == nil || strings.Contains(err.Error(), pw) {
		t.Fatalf("a refused sign-in must not repeat the password: %v", err)
	}
	c, err := Login(ctx, srv.URL, "ok@x", pw, "")
	if err != nil {
		t.Fatal(err)
	}
	err = c.do(ctx, "GET", "/api/v1/ping", nil, nil)
	if sawAuth != "Bearer tok-123" || err == nil || strings.Contains(err.Error(), "tok-123") {
		t.Fatalf("%q %v", sawAuth, err)
	}
	var ae *APIError
	if !asAPI(err, &ae) || ae.Status != 403 || ae.Message != "requires manage" {
		t.Fatalf("%v", err)
	}
	if IsNotFound(err) {
		t.Fatal("403 is not not-found")
	}
}

func TestAnUnreachableServerIsReportedWithoutTheAddressOrToken(t *testing.T) {
	c, err := NewClient("http://127.0.0.1:1", "tok-secret", "org-secret")
	if err != nil {
		t.Fatal(err)
	}
	err = c.do(context.Background(), "GET", "/x", nil, nil)
	if err == nil || strings.Contains(err.Error(), "tok-secret") || strings.Contains(err.Error(), "127.0.0.1") {
		t.Fatalf("%v", err)
	}
}

func TestTheOrganizationHeaderIsSentOnlyWhenSet(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = r.Header.Get("X-OpenDuty-Org") }))
	defer srv.Close()
	c, _ := NewClient(srv.URL, "t", "")
	_ = c.do(context.Background(), "GET", "/", nil, nil)
	if got != "" {
		t.Fatal(got)
	}
	c, _ = NewClient(srv.URL, "t", "org-1")
	_ = c.do(context.Background(), "GET", "/", nil, nil)
	if got != "org-1" {
		t.Fatal(got)
	}
}

func asAPI(err error, target **APIError) bool { return errors.As(err, target) }

func decodeJSON(r *http.Request, v any) error { return json.NewDecoder(r.Body).Decode(v) }
