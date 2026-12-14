package web

import (
	"net/http"
	"net/url"
	"regexp"
)

// appPrefix is where the styled app is mounted (internal/ui.Prefix; it is not imported so this package stays free of
// the embedded files).
const appPrefix = "/app"

// These addresses used to serve the plain pages. Emailed, chat and push links and bookmarks still point at them, and
// a single sign-in that began on the plain login page finishes there, so each one now sends the browser to the same
// place in the app. The redirects are relative, so they work behind any reverse proxy and on any host name. Only GET
// is handled: nothing here reads a form.
func redirectRoutes(mux *http.ServeMux) {
	to := func(path string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { send(w, r, path) }
	}
	mux.HandleFunc("GET /{$}", to(appPrefix+"/"))
	mux.HandleFunc("GET /login", func(w http.ResponseWriter, r *http.Request) {
		q := url.Values{}
		// Only a known fixed reason is carried over, and only a same-site path: nothing else from the address.
		if e := r.URL.Query().Get("sso_error"); ssoErrorKnown(e) {
			q.Set("sso_error", e)
		}
		if n := r.URL.Query().Get("next"); sameSitePath(n) {
			q.Set("next", n)
		}
		send(w, r, withQuery(appPrefix+"/login/", q))
	})
	// The single sign-on ticket cookie is already set; the app exchanges it.
	mux.HandleFunc("GET /login/sso", to(appPrefix+"/login/?sso=1"))
	mux.HandleFunc("GET /agents", to(appPrefix+"/agents/"))
	mux.HandleFunc("GET /incidents/{id}", func(w http.ResponseWriter, r *http.Request) {
		if id := r.PathValue("id"); uuidShape.MatchString(id) {
			send(w, r, appPrefix+"/incidents/detail/?id="+url.QueryEscape(id))
			return
		}
		send(w, r, appPrefix+"/incidents/")
	})
}

var uuidShape = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func ssoErrorKnown(v string) bool { _, ok := ssoErrors[v]; return ok }

// sameSitePath accepts a path on this site only: it starts with a single slash, and holds no backslash or control
// character that a browser could read as another site.
func sameSitePath(p string) bool {
	if len(p) == 0 || len(p) > 500 || p[0] != '/' || (len(p) > 1 && p[1] == '/') {
		return false
	}
	for i := 0; i < len(p); i++ {
		if p[i] < 0x20 || p[i] == 0x7f || p[i] == '\\' {
			return false
		}
	}
	return true
}

func withQuery(path string, q url.Values) string {
	if len(q) == 0 {
		return path
	}
	return path + "?" + q.Encode()
}

func send(w http.ResponseWriter, r *http.Request, dest string) {
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, dest, http.StatusFound)
}
