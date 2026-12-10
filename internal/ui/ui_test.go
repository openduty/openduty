package ui

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
)

func get(h http.Handler, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
	return w
}

func TestServesBuiltExportUnderPrefix(t *testing.T) {
	root := fstest.MapFS{
		"index.html":                 {Data: []byte("<h1>home</h1>")},
		"incidents/index.html":       {Data: []byte("<h1>incidents</h1>")},
		"404.html":                   {Data: []byte("nope")},
		"_next/static/chunks/app.js": {Data: []byte("x")},
	}
	h := handler(root, true)
	if w := get(h, "/app/"); w.Code != 200 || w.Body.String() != "<h1>home</h1>" {
		t.Fatalf("%d %q", w.Code, w.Body)
	}
	if w := get(h, "/app/incidents/"); w.Code != 200 || w.Body.String() != "<h1>incidents</h1>" {
		t.Fatalf("%d %q", w.Code, w.Body)
	}
	if w := get(h, "/app/_next/static/chunks/app.js"); w.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Fatalf("asset cache: %q", w.Header().Get("Cache-Control"))
	}
	if w := get(h, "/app/incidents/"); w.Header().Get("Cache-Control") != "no-cache" {
		t.Fatal("pages must revalidate")
	}
	if w := get(h, "/app/missing/"); w.Code != 404 || w.Body.String() != "nope" {
		t.Fatalf("%d %q", w.Code, w.Body)
	}
	// Traversal cannot escape the export.
	if w := get(h, "/app/../../etc/passwd"); w.Code != 404 {
		t.Fatalf("traversal: %d", w.Code)
	}
}

func TestUnbuiltBinaryExplainsItself(t *testing.T) {
	w := get(handler(fstest.MapFS{"placeholder.html": {Data: []byte("make ui")}}, false), "/app/")
	if w.Code != http.StatusServiceUnavailable || w.Body.String() != "make ui" {
		t.Fatalf("%d %q", w.Code, w.Body)
	}
}
