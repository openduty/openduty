package api

import (
	"net"
	"net/http"
	"net/url"
	"strings"
)

// Only same-origin JS can set this header. Never accept ambient credentials
// on ingest routes, HTML forms or requests with explicit API credentials.
func browserRequest(r *http.Request) bool { return r.Header.Get("X-OpenDuty-Web") == "1" }

func browserSessions(next http.Handler) http.Handler {
	guard := http.NewCrossOriginProtection()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if browserRequest(r) && strings.HasPrefix(r.URL.Path, "/api/v1/") {
			if guard.Check(r) != nil || (r.Header.Get("Sec-Fetch-Site") != "" && r.Header.Get("Sec-Fetch-Site") != "same-origin") {
				httpErr(w, 403, "cross-origin request")
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			if c, err := r.Cookie("od_web"); err == nil && r.Header.Get("Authorization") == "" {
				r.Header.Set("Authorization", "Bearer "+c.Value)
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) sessionCookie(w http.ResponseWriter, r *http.Request, value string, seconds int) {
	host := (&url.URL{Host: r.Host}).Hostname()
	local := host == "localhost" || net.ParseIP(host).IsLoopback()
	http.SetCookie(w, &http.Cookie{Name: "od_web", Value: value, Path: "/api/v1/", MaxAge: seconds, HttpOnly: true, Secure: !local || s.secureCookies() || r.TLS != nil, SameSite: http.SameSiteLaxMode})
}
