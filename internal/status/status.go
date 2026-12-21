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

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/openduty/openduty/internal/maintenance"
	"github.com/openduty/openduty/internal/tenancy"
)

type Component struct {
	Key    string `json:"-"`
	Name   string `json:"name"`
	Status string `json:"status"`
	// Days is the last 90 UTC days, oldest first, one of operational|degraded|major_outage.
	Days []string `json:"days,omitempty"`
}

type Post struct {
	Batch      string     `json:"-"`
	Components []string   `json:"-"`
	Title      string     `json:"title"`
	Body       string     `json:"body"`
	State      string     `json:"state"`
	StartedAt  time.Time  `json:"started_at"`
	ResolvedAt *time.Time `json:"resolved_at,omitempty"`
}

// Maint is a window shown on the page: component, time and the author-written
// note. Nothing from incidents.
type Maint struct {
	Component string    `json:"component"`
	Start     time.Time `json:"starts_at"`
	End       time.Time `json:"ends_at"`
	Note      string    `json:"note,omitempty"`
	Active    bool      `json:"active"`
}

type Page struct {
	Title       string      `json:"title"`
	Overall     string      `json:"overall"`
	Components  []Component `json:"components"`
	Posts       []Post      `json:"posts"`
	Maintenance []Maint     `json:"maintenance,omitempty"`

	// Which subscription forms to show, and where they post. Not part of the JSON feed.
	RSS                                    string `json:"-"`
	SubEmail, SubSMS, SubWebhook, SubSlack bool   `json:"-"`
	SubAction                              string `json:"-"`
}

type Server struct {
	BaseURL string
	Pool    *pgxpool.Pool
	// SingleOrg serves /status/<slug>. Without it only custom hostnames resolve
	// (multi-tenant mode), so one org's slug is never browsable on another's domain.
	SingleOrg bool
	MaxAge    time.Duration // default 30s

	// Subscriptions. Secret signs the links sent to subscribers and keys the hashes used for
	// limits; without it the forms are not shown and subscribing is refused. Store queues the
	// confirmation messages. TrustProxy takes the client address from X-Forwarded-For (set it only
	// behind a proxy you control; otherwise every visitor looks like the proxy).
	Secret     []byte
	Store      *tenancy.Store
	TrustProxy bool
}

func (s *Server) Routes(mux *http.ServeMux) {
	if s.SingleOrg {
		mux.HandleFunc("GET /status/{slug}", s.serve)
		mux.HandleFunc("GET /status/{slug}/json", s.serve)
		mux.HandleFunc("GET /status/{slug}/rss", s.serve)
		s.assetRoutes(mux)
		s.subscribeRoutes(mux)
	}
}

// HostHandler wraps next: requests whose Host is a registered custom domain
// are served as that org's status page; everything else goes to next.
func (s *Server) HostHandler(next http.Handler, primaryHost string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := strings.ToLower(hostOnly(r.Host))
		if h != "" && h != strings.ToLower(hostOnly(primaryHost)) && h != "localhost" && net.ParseIP(h) == nil {
			if s.hostSubscribe(w, r, h) {
				return
			}
			asJSON := strings.HasSuffix(r.URL.Path, "/json") || r.URL.Path == "/json"
			kind := assetKind(r.URL.Path)
			if page, ok, err := s.load(r.Context(), "", h); err == nil && ok {
				if kind != "" {
					s.serveAsset(w, r, page, kind, "/")
					return
				}
				s.write(w, r, page, asJSON, false)
				return
			}
			if kind != "" && r.Method == http.MethodGet {
				// A members-only page has no badge or widget: it answers like a page that does not exist.
				var id, org string
				if s.Pool.QueryRow(r.Context(), `SELECT page_id::text, org_id::text FROM status_private_target('', $1)`, h).Scan(&id, &org) == nil {
					notFound(w)
					return
				}
			}
			// A members-only page answers here too, but only to a signed-in member of its organization.
			if r.URL.Path == "/rss" {
				notFound(w)
				return
			}
			if s.private(w, r, "", h, asJSON, true) {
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

// Querier is what the loaders read through: the pool for public pages, a tenant transaction for the
// signed-in view of a members-only page.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// LoadPage reads one page of the transaction's organization by id, for the signed-in view. The
// caller decides whether the person may see it; nothing here checks that.
func LoadPage(ctx context.Context, q Querier, pageID string) (Page, bool, error) {
	return load(ctx, q, "", "", &pageID, false)
}

func (s *Server) load(ctx context.Context, slug, host string) (Page, bool, error) {
	return load(ctx, s.Pool, slug, host, nil, len(s.Secret) > 0)
}

func load(ctx context.Context, q Querier, slug, host string, page *string, subscribe bool) (Page, bool, error) {
	var p Page
	rows, err := q.Query(ctx, `SELECT title, coalesce(component,''), coalesce(status,''), sort_order, coalesce(subscription_key,'') FROM public_status($1, $2, $3::uuid)`, slug, host, page)
	if err != nil {
		return p, false, err
	}
	defer rows.Close()
	found := false
	for rows.Next() {
		var title, comp, st, key string
		var pos *int
		if err := rows.Scan(&title, &comp, &st, &pos, &key); err != nil {
			return p, false, err
		}
		found, p.Title = true, title
		if comp != "" {
			p.Components = append(p.Components, Component{Name: comp, Status: st, Key: key})
		}
	}
	if err := rows.Err(); err != nil || !found {
		return p, false, err
	}
	if page == nil {
		p.RSS = "/rss"
		if slug != "" {
			p.RSS = "/status/" + slug + "/rss"
		}
	}
	if subscribe && page == nil {
		if err := q.QueryRow(ctx, `SELECT email, sms, webhook, slack FROM public_subscribe_options($1, $2)`, slug, host).Scan(&p.SubEmail, &p.SubSMS, &p.SubWebhook, &p.SubSlack); err != nil && err != pgx.ErrNoRows {
			return p, false, err
		}
		p.SubAction = "/subscribe"
		if slug != "" {
			p.SubAction = "/status/" + slug + "/subscribe"
		}
	}
	p.Overall = "operational"
	for _, c := range p.Components {
		if c.Status == "major_outage" {
			p.Overall = "major_outage"
		} else if c.Status == "degraded" && p.Overall == "operational" {
			p.Overall = "degraded"
		}
	}
	if err := loadDays(ctx, q, &p, slug, host, page); err != nil {
		return p, false, err
	}
	if err := loadMaintenance(ctx, q, &p, slug, host, page); err != nil {
		return p, false, err
	}
	pr, err := q.Query(ctx, `SELECT title, body, state, started_at, resolved_at, components, delivery_batch::text FROM public_status_posts($1, $2, $3::uuid)`, slug, host, page)
	if err != nil {
		return p, false, err
	}
	defer pr.Close()
	for pr.Next() {
		var x Post
		if err := pr.Scan(&x.Title, &x.Body, &x.State, &x.StartedAt, &x.ResolvedAt, &x.Components, &x.Batch); err != nil {
			return p, false, err
		}
		p.Posts = append(p.Posts, x)
	}
	return p, true, pr.Err()
}

func loadDays(ctx context.Context, q Querier, p *Page, slug, host string, page *string) error {
	rows, err := q.Query(ctx, `SELECT component, status FROM public_status_days($1, $2, $3::uuid)`, slug, host, page)
	if err != nil {
		return err
	}
	defer rows.Close()
	idx := map[string]int{}
	for i, c := range p.Components {
		idx[c.Name] = i
	}
	for rows.Next() {
		var comp, st string
		if err := rows.Scan(&comp, &st); err != nil {
			return err
		}
		if i, ok := idx[comp]; ok {
			p.Components[i].Days = append(p.Components[i].Days, st)
		}
	}
	return rows.Err()
}

// loadMaintenance lists current and upcoming windows (next 14 days) and marks
// components inside one as "maintenance". Planned work is not an outage, so it
// does not make the overall status worse.
func loadMaintenance(ctx context.Context, q Querier, p *Page, slug, host string, page *string) error {
	rows, err := q.Query(ctx, `SELECT component, starts_at, ends_at, recurrence, repeat_until, timezone, public_note FROM public_maintenance($1, $2, $3::uuid)`, slug, host, page)
	if err != nil {
		return err
	}
	defer rows.Close()
	now := time.Now()
	under := map[string]bool{}
	for rows.Next() {
		var comp, rec, zone, note string
		var w maintenance.Window
		if err := rows.Scan(&comp, &w.Start, &w.End, &rec, &w.Until, &zone, &note); err != nil {
			return err
		}
		w.Recurrence, w.Zone = rec, zone
		if end, ok := w.ActiveAt(now); ok {
			under[comp] = true
			p.Maintenance = append(p.Maintenance, Maint{Component: comp, Start: now, End: end, Note: note, Active: true})
			continue
		}
		if n, ok := w.NextStart(now); ok && n.Sub(now) < 14*24*time.Hour {
			e := w.Upcoming(now, 1)[0][1]
			p.Maintenance = append(p.Maintenance, Maint{Component: comp, Start: n, End: e, Note: note})
		}
	}
	for i, c := range p.Components {
		if under[c.Name] {
			p.Components[i].Status = "maintenance"
		}
	}
	p.Overall = "operational"
	for _, c := range p.Components {
		if c.Status == "major_outage" {
			p.Overall = "major_outage"
		} else if c.Status == "degraded" && p.Overall == "operational" {
			p.Overall = "degraded"
		}
	}
	return rows.Err()
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	asJSON := strings.HasSuffix(r.URL.Path, "/json")
	page, ok, err := s.load(r.Context(), slug, "")
	if err != nil {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	if !ok {
		if r.URL.Path == "/status/"+slug+"/rss" {
			notFound(w)
			return
		}
		if !s.private(w, r, slug, "", asJSON, false) {
			notFound(w)
		}
		return
	}
	s.write(w, r, page, asJSON, false)
}

// notFound is the answer for a page that does not exist and for a members-only page the visitor may
// not read, so the two cannot be told apart. It is never cached.
func notFound(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	http.Error(w, "404 page not found", http.StatusNotFound)
}

// private serves a published members-only page to a signed-in member of its organization. It reports
// whether it wrote the response. A browser cannot send the session token on a plain link, so people
// read the page inside the app; this path is for API clients and scripts that send a bearer token.
// Anyone else (no token, an expired or revoked one, a member of another organization, a person
// removed from this one) gets the same answer as a page that does not exist, except on a custom
// domain, where the host already shows there is a page: there the answer is 401.
func (s *Server) private(w http.ResponseWriter, r *http.Request, slug, host string, asJSON, onHost bool) bool {
	if s.Store == nil {
		return false
	}
	var pageID, orgID string
	if err := s.Pool.QueryRow(r.Context(), `SELECT page_id::text, org_id::text FROM status_private_target($1, $2)`, slug, host).Scan(&pageID, &orgID); err != nil {
		return false // no such members-only page
	}
	deny := func() bool {
		w.Header().Set("Cache-Control", "no-store")
		if onHost {
			w.Header().Set("WWW-Authenticate", `Bearer realm="status"`)
			http.Error(w, "this status page is for members: sign in to OpenDuty and send your session token", http.StatusUnauthorized)
		} else {
			http.Error(w, "404 page not found", http.StatusNotFound)
		}
		return true
	}
	h := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(h) < 8 || !strings.EqualFold(h[:7], "bearer ") {
		return deny()
	}
	userID, err := s.Store.ResolveSession(r.Context(), strings.TrimSpace(h[7:]))
	if err != nil {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return true
	}
	if userID == "" {
		return deny()
	}
	var page Page
	var found bool
	err = s.Store.InTenant(r.Context(), orgID, userID, func(tx tenancy.TenantTx) error {
		role, err := tx.RoleOf(r.Context(), userID)
		if err != nil || role == "" {
			return err
		}
		page, found, err = LoadPage(r.Context(), tx, pageID)
		return err
	})
	if err != nil {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return true
	}
	if !found {
		return deny()
	}
	s.write(w, r, page, asJSON, true)
	return true
}

func (s *Server) write(w http.ResponseWriter, r *http.Request, p Page, asJSON, private bool) {
	var body []byte
	ctype := "text/html; charset=utf-8"
	if !private && r.URL.Path == p.RSS {
		base := strings.TrimRight(s.BaseURL, "/")
		if p.RSS == "/rss" {
			base = "https://" + strings.ToLower(hostOnly(r.Host))
		}
		if base == "" {
			base = "http://" + r.Host
		}
		var ok bool
		body, ok = rss(p, strings.TrimSuffix(base+p.RSS, "/rss"), r.URL.Query().Get("component"))
		if !ok {
			notFound(w)
			return
		}
		ctype = "application/rss+xml; charset=utf-8"
	} else if asJSON {
		body, _ = json.Marshal(p)
		ctype = "application/json"
	} else {
		var sb strings.Builder
		_ = tmpl.Execute(&sb, p)
		body = []byte(sb.String())
	}
	writeStatusBody(w, r, body, ctype, s.MaxAge, private)
}

func writeStatusBody(w http.ResponseWriter, r *http.Request, body []byte, ctype string, age time.Duration, private bool) {
	sum := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(sum[:8]) + `"`
	if age <= 0 {
		age = 30 * time.Second
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("ETag", etag)
	if private {
		// For one signed-in person: no shared cache or proxy may keep it, and a different token must
		// never be answered from a copy made for another.
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("Vary", "Authorization")
	} else {
		w.Header().Set("Cache-Control", "public, max-age="+strconv.Itoa(int(age.Seconds())))
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = w.Write(body)
}

var tmpl = template.Must(template.New("status").Funcs(template.FuncMap{
	"outageDays": func(d []string) int {
		n := 0
		for _, x := range d {
			if x != "operational" {
				n++
			}
		}
		return n
	},
	// uptime is the share of days with no incident, a coarse figure by design:
	// the public page never exposes incident durations.
	"uptime": func(d []string) string {
		if len(d) == 0 {
			return "100%"
		}
		n := 0
		for _, x := range d {
			if x == "operational" {
				n++
			}
		}
		return strconv.FormatFloat(float64(n)*100/float64(len(d)), 'f', 1, 64) + "%"
	},
	"label": func(s string) string {
		switch s {
		case "major_outage":
			return "Major outage"
		case "degraded":
			return "Degraded"
		case "maintenance":
			return "Under maintenance"
		}
		return "Operational"
	},
}).Parse(`<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>{{.Title}}</title>{{if .RSS}}<link rel="alternate" type="application/rss+xml" href="{{.RSS}}" title="{{.Title}}">{{end}}<style>
:root{color-scheme:light dark}body{font:16px/1.5 system-ui,sans-serif;max-width:42rem;margin:2rem auto;padding:0 1rem}
.s{padding:.2rem .6rem;border-radius:1rem;font-size:.85rem;color:#fff}.operational{background:#2a7}.degraded{background:#c80}.major_outage{background:#d33}.maintenance{background:#47a}
li{display:flex;justify-content:space-between;padding:.5rem 0;border-bottom:1px solid #8884;list-style:none}ul{padding:0}
.c{display:block;border-bottom:1px solid #8884;padding:.5rem 0}.c>div{display:flex;justify-content:space-between}.bars{display:flex;gap:1px;margin-top:.4rem;height:1.6rem}.bars i{flex:1;border-radius:1px}.bars .operational{background:#2a7}.bars .degraded{background:#c80}.bars .major_outage{background:#d33}.legend{display:flex;justify-content:space-between;font-size:.75rem;opacity:.7}
</style><body><h1>{{.Title}}</h1><p><span class="s {{.Overall}}">{{label .Overall}}</span></p>
<ul>{{range .Components}}<li class="c"><div><span>{{.Name}}{{if $.RSS}} <small><a href="{{$.RSS}}?component={{.Key}}" aria-label="RSS for {{.Name}}">RSS</a></small>{{end}}</span><span class="s {{.Status}}">{{label .Status}}</span></div>{{if .Days}}<div class="bars" role="img" aria-label="{{.Name}}: last {{len .Days}} days, {{outageDays .Days}} with an outage">{{range .Days}}<i class="{{.}}"></i>{{end}}</div><div class="legend"><span>{{len .Days}} days ago</span><span>{{uptime .Days}} of days incident-free</span><span>Today</span></div>{{end}}</li>{{end}}</ul>
{{if .Maintenance}}<h2>Planned maintenance</h2><ul>{{range .Maintenance}}<li><span>{{.Component}}{{if .Note}}: {{.Note}}{{end}}</span><span>{{if .Active}}now until {{else}}{{.Start.Format "2 Jan 15:04 MST"}} to {{end}}{{.End.Format "2 Jan 15:04 MST"}}</span></li>{{end}}</ul>{{end}}
{{if .Posts}}<h2>Recent updates</h2>{{range .Posts}}<h3>{{.Title}} <small>({{.State}})</small></h3><p>{{.Body}}</p>{{end}}{{end}}
{{if .RSS}}<p><a href="{{.RSS}}">RSS feed for all updates</a></p>{{end}}
{{if or .SubEmail .SubSMS .SubWebhook .SubSlack}}<h2>Get updates</h2><form method="post" action="{{.SubAction}}">
<p><label>Tell me by <select name="channel">{{if .SubEmail}}<option value="email">email</option>{{end}}{{if .SubSMS}}<option value="sms">SMS</option>{{end}}{{if .SubWebhook}}<option value="webhook">webhook</option>{{end}}{{if .SubSlack}}<option value="slack">Slack</option>{{end}}</select></label></p>
<p><label>Destination
<input name="address" required maxlength="2048" autocomplete="off" aria-describedby="hint" style="display:block;margin-top:.25rem;width:100%;max-width:28rem;font:inherit;padding:.4rem"></label>
<small id="hint">{{if .SubEmail}}Email address. {{end}}{{if .SubSMS}}Mobile number with country code. {{end}}{{if .SubWebhook}}Public HTTPS webhook URL. {{end}}{{if .SubSlack}}Slack incoming webhook URL.{{end}}</small></p>
{{if .Components}}<fieldset><legend>Filter by component (optional)</legend>
{{range .Components}}<label style="display:block"><input type="checkbox" name="component" value="{{.Key}}"> {{.Name}}</label>{{end}}
<small>Leave all unchecked for every update. Everyone receives page-wide announcements.</small></fieldset>{{end}}
<input name="website" tabindex="-1" autocomplete="off" aria-hidden="true" style="position:absolute;left:-9999px">
<button type="submit" style="font:inherit;padding:.4rem 1rem">Subscribe</button> <small>You confirm by link first. You can unsubscribe at any time.</small></form>{{end}}</body></html>`))
