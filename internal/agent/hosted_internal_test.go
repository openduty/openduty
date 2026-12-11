package agent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// Core's answer is data: an id that is not a plain organization id must never become a path or an enrolment.
func TestHostedIgnoresMalformedOrganizationIDs(t *testing.T) {
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(401)
			return
		}
		_, _ = w.Write([]byte(`{"tenants":["../escape","","a/b","11111111-1111-1111-1111-11111111111G","11111111-1111-1111-1111-111111111111/../x"]}`))
	}))
	defer core.Close()
	root := t.TempDir()
	dir := filepath.Join(root, "state")
	h := &Hosted{API: core.URL, Token: "tok", Dir: dir}
	h.tenants = map[string]*tenant{}
	if err := h.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(h.tenants) != 0 {
		t.Fatalf("started %d tenants from malformed ids", len(h.tenants))
	}
	if entries, _ := os.ReadDir(root); len(entries) != 0 {
		t.Fatalf("something was created: %v", entries)
	}
	// A wrong token is an error, not an empty list.
	bad := &Hosted{API: core.URL, Token: "wrong", Dir: dir, tenants: map[string]*tenant{}}
	if err := bad.Sync(context.Background()); err == nil {
		t.Fatal("a rejected token was not reported")
	}
}
