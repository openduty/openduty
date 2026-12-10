// Package status serves public, cacheable status pages rendered on the server
// with html/template. It reads only through the public_status functions, which
// expose component states and human-written posts: never incident titles,
// evidence or anything else from the incident engine.
package status

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"html/template"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type Component struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}

type Post struct {
	Title      string     `json:"title"`
	Body       string     `json:"body"`
	State      string     `json:"state"`
	StartedAt  time.Time  `json:"started_at"`
	ResolvedAt *time.Time `json:"resolved_at,omitempty"`
}

type Page struct {
	Title      string      `json:"title"`
	Overall    string      `json:"overall"`
	Components []Component `json:"components"`
	Posts      []Post      `json:"posts"`
}

type Server struct {
	Pool *pgxpool.Pool
	// SingleOrg serves /status/<slug>. Without it only custom hostnames resolve
	// (multi-tenant mode), so one org's slug is never browsable on another's domain.
	SingleOrg bool
	MaxAge    time.Duration // default 30s
}

func (s *Server) Routes(mux *http.ServeMux) {
	if s.SingleOrg {
		mux.HandleFunc("GET /status/{slug}", s.serve)
		mux.HandleFunc("GET /status/{slug}/json", s.serve)
	}
}

// HostHandler wraps next: requests whose Host is a registered custom domain
// are served as that org's status page; everything else goes to next.
func (s *Server) HostHandler(next http.Handler, primaryHost string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := strings.ToLower(hostOnly(r.Host))
		if h != "" && h != strings.ToLower(hostOnly(primaryHost)) && h != "localhost" && net.ParseIP(h) == nil {
			if page, ok, err := s.load(r.Context(), "", h); err == nil && ok {
				s.write(w, r, page, strings.HasSuffix(r.URL.Path, "/json") || r.URL.Path == "/json")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func hostOnly(h string) string {
	if i := strings.LastIndex(h, ":"); i >= 0 && !strings.Contains(h[i:], "]") {
		return h[:i]
	}
	return h
}

func (s *Server) load(ctx context.Context, slug, host string) (Page, bool, error) {
	var p Page
	rows, err := s.Pool.Query(ctx, `SELECT title, coalesce(component,''), coalesce(status,''), sort_order FROM public_status($1, $2)`, slug, host)
	if err != nil {
		return p, false, err
	}
	defer rows.Close()
	found := false
	for rows.Next() {
		var title, comp, st string
		var pos *int
		if err := rows.Scan(&title, &comp, &st, &pos); err != nil {
			return p, false, err
		}
		found, p.Title = true, title
		if comp != "" {
			p.Components = append(p.Components, Component{comp, st})
		}
	}
	if err := rows.Err(); err != nil || !found {
		return p, false, err
	}
	p.Overall = "operational"
	for _, c := range p.Components {
		if c.Status == "major_outage" {
			p.Overall = "major_outage"
		} else if c.Status == "degraded" && p.Overall == "operational" {
			p.Overall = "degraded"
		}
	}
	pr, err := s.Pool.Query(ctx, `SELECT title, body, state, started_at, resolved_at FROM public_status_posts($1, $2)`, slug, host)
	if err != nil {
		return p, false, err
	}
	defer pr.Close()
	for pr.Next() {
		var x Post
		if err := pr.Scan(&x.Title, &x.Body, &x.State, &x.StartedAt, &x.ResolvedAt); err != nil {
			return p, false, err
		}
		p.Posts = append(p.Posts, x)
	}
	return p, true, pr.Err()
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	page, ok, err := s.load(r.Context(), slug, "")
	if err != nil {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	s.write(w, r, page, strings.HasSuffix(r.URL.Path, "/json"))
}

func (s *Server) write(w http.ResponseWriter, r *http.Request, p Page, asJSON bool) {
	var body []byte
	ctype := "text/html; charset=utf-8"
	if asJSON {
		body, _ = json.Marshal(p)
		ctype = "application/json"
	} else {
		var sb strings.Builder
		_ = tmpl.Execute(&sb, p)
		body = []byte(sb.String())
	}
	sum := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(sum[:8]) + `"`
	age := s.MaxAge
	if age <= 0 {
		age = 30 * time.Second
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "public, max-age="+strconv.Itoa(int(age.Seconds())))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = w.Write(body)
}

var tmpl = template.Must(template.New("status").Funcs(template.FuncMap{
	"label": func(s string) string {
		switch s {
		case "major_outage":
			return "Major outage"
		case "degraded":
			return "Degraded"
		}
		return "Operational"
	},
}).Parse(`<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>{{.Title}}</title><style>
:root{color-scheme:light dark}body{font:16px/1.5 system-ui,sans-serif;max-width:42rem;margin:2rem auto;padding:0 1rem}
.s{padding:.2rem .6rem;border-radius:1rem;font-size:.85rem;color:#fff}.operational{background:#2a7}.degraded{background:#c80}.major_outage{background:#d33}
li{display:flex;justify-content:space-between;padding:.5rem 0;border-bottom:1px solid #8884;list-style:none}ul{padding:0}
</style><body><h1>{{.Title}}</h1><p><span class="s {{.Overall}}">{{label .Overall}}</span></p>
<ul>{{range .Components}}<li><span>{{.Name}}</span><span class="s {{.Status}}">{{label .Status}}</span></li>{{end}}</ul>
{{if .Posts}}<h2>Recent updates</h2>{{range .Posts}}<h3>{{.Title}} <small>({{.State}})</small></h3><p>{{.Body}}</p>{{end}}{{end}}</body></html>`))
