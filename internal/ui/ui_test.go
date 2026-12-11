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

// The installable app: a manifest, a service worker that is never cached, and icons.
func TestServesTheManifestAndServiceWorker(t *testing.T) {
	root := fstest.MapFS{
		"index.html":           {Data: []byte("home")},
		"manifest.webmanifest": {Data: []byte(`{"name":"OpenDuty"}`)},
		"sw.js":                {Data: []byte("self.addEventListener('push',()=>{})")},
		"icon-192.png":         {Data: []byte("\x89PNG")},
	}
	h := handler(root, true)
	m := get(h, "/app/manifest.webmanifest")
	if m.Code != 200 || m.Header().Get("Content-Type") != "application/manifest+json" || m.Body.String() != `{"name":"OpenDuty"}` {
		t.Fatalf("%d %q %q", m.Code, m.Header().Get("Content-Type"), m.Body)
	}
	if m.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("manifest cache: %q", m.Header().Get("Cache-Control"))
	}
	sw := get(h, "/app/sw.js")
	if sw.Code != 200 || sw.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("a stale worker would keep an old version running: %d %q", sw.Code, sw.Header().Get("Cache-Control"))
	}
	if ct := sw.Header().Get("Content-Type"); ct != "text/javascript; charset=utf-8" && ct != "application/javascript" {
		t.Fatalf("worker content type %q: browsers refuse to register a worker that is not JavaScript", ct)
	}
	if w := get(h, "/app/icon-192.png"); w.Code != 200 || w.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("%d %q", w.Code, w.Header().Get("Content-Type"))
	}
	// A manifest-looking name elsewhere is not special-cased into a wrong type.
	if w := get(h, "/app/"); w.Header().Get("Content-Type") == "application/manifest+json" {
		t.Fatal("home page served as a manifest")
	}
}
