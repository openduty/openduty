// Package ui serves the static web UI (the Next.js export in web/) from inside
// the binary, so a release is still one process and one artifact.
package ui

import (
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

//go:embed all:dist
var dist embed.FS

// Prefix is where the UI is mounted. It must match basePath in web/next.config.ts.
const Prefix = "/app"

// Available reports whether this binary carries a built UI. A build made without the front-end (for example a plain
// go build in a fresh checkout) serves only a placeholder at Prefix.
func Available() bool {
	root, _ := fs.Sub(dist, "dist")
	_, err := fs.Stat(root, "index.html")
	return err == nil
}

// Handler serves the UI under Prefix. Unknown paths get the exported 404 page.
func Handler() http.Handler {
	root, _ := fs.Sub(dist, "dist")
	_, built := fs.Stat(root, "index.html")
	return handler(root, built == nil)
}

func handler(root fs.FS, built bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !built {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusServiceUnavailable)
			b, _ := fs.ReadFile(root, "placeholder.html")
			_, _ = w.Write(b)
			return
		}
		p := strings.TrimPrefix(r.URL.Path, Prefix)
		p = path.Clean("/" + p)[1:]
		if p == "" {
			p = "index.html"
		}
		if st, err := fs.Stat(root, p); err == nil && st.IsDir() {
			p = path.Join(p, "index.html")
		}
		if _, err := fs.Stat(root, p); err != nil {
			w.WriteHeader(http.StatusNotFound)
			if b, err := fs.ReadFile(root, "404.html"); err == nil {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = w.Write(b)
			}
			return
		}
		// Hashed build assets never change; pages must revalidate so a new
		// release is picked up.
		if strings.HasPrefix(p, "_next/static/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		// The operating system's type table may not know .webmanifest; browsers want this exact type.
		if strings.HasSuffix(p, ".webmanifest") {
			w.Header().Set("Content-Type", "application/manifest+json")
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		http.ServeFileFS(w, r, root, p)
	})
}
