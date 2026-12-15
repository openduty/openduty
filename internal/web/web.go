// Package web is the server-rendered UI: login, incident list and detail with
// acknowledge / snooze / resolve. It uses html/template (contextual escaping),
// no JavaScript and no third-party assets, so it works on a phone over a bad
// connection and loads nothing from anywhere else.
package web

import (
	"context"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/agentsrv"
	"github.com/openduty/openduty/internal/checks"
	"github.com/openduty/openduty/internal/clientip"
	"github.com/openduty/openduty/internal/incident"
	"github.com/openduty/openduty/internal/oidcauth"
	"github.com/openduty/openduty/internal/tenancy"
)

const (
	sessCookie = "od_session"
	orgCookie  = "od_org"
)

type Server struct {
	TrustProxy bool
	Store      *tenancy.Store
	Engine     *incident.Engine
	BaseURL    string
	SessionTTL int // seconds; default 12h

	// DisablePasswordLogin hides and refuses password sign-in (single sign-on only).
	DisablePasswordLogin bool
	// Classic serves these plain pages as the sign-in and incident screens. By default they are not: the styled app is
	// the entry, and the same addresses redirect to it. Classic is the explicit fallback, for a binary built without
	// the front-end or for someone who wants pages that need no JavaScript.
	Classic bool
	// SSOLabel, when set, offers single sign-on on the login page with this text.
	SSOLabel string
	// RegistrationOpen, when set and true, adds a "Create an account" pointer to the login page. Sign-up itself is a
	// form in the styled app, so the plain page links to it instead of carrying a second copy of the form.
	RegistrationOpen func() bool
}

func (s *Server) ttl() int {
	if s.SessionTTL > 0 {
		return s.SessionTTL
	}
	return 12 * 3600
}

func (s *Server) secure() bool { return strings.HasPrefix(s.BaseURL, "https://") }

// Routes registers the UI on mux.
func (s *Server) Routes(mux *http.ServeMux) {
	if !s.Classic {
		redirectRoutes(mux)
		return
	}
	mux.HandleFunc("GET /login", s.loginPage)
	mux.HandleFunc("POST /login", s.loginPost)
	mux.HandleFunc("POST /login/2fa", s.login2FA)
	mux.HandleFunc("GET /login/sso", s.loginSSO)
	mux.HandleFunc("POST /logout", s.logout)
	mux.HandleFunc("GET /{$}", s.authed(s.index))
	mux.HandleFunc("GET /incidents/{id}", s.authed(s.detail))
	mux.HandleFunc("POST /incidents/{id}/{action}", s.authed(s.act))
	mux.HandleFunc("POST /org", s.authed(s.switchOrg))
	mux.HandleFunc("GET /agents", s.authed(s.agents))
}

type ctxKey struct{}

type session struct {
	UserID string
	OrgID  string
	Orgs   []tenancy.OrgRef
	Role   string
}

func (s *Server) authed(h func(http.ResponseWriter, *http.Request, session)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(sessCookie)
		if err != nil {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		uid, err := s.Store.ResolveSession(r.Context(), c.Value)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if uid == "" {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		orgs, err := s.Store.ListUserOrgs(r.Context(), uid)
		if err != nil || len(orgs) == 0 {
			http.Error(w, "no organization", http.StatusForbidden)
			return
		}
		cur := orgs[0]
		if oc, err := r.Cookie(orgCookie); err == nil {
			for _, o := range orgs {
				if o.ID == oc.Value {
					cur = o
				}
			}
		}
		if r.Method == http.MethodPost && !s.sameOrigin(r) {
			http.Error(w, "cross-origin request refused", http.StatusForbidden)
			return
		}
		h(w, r, session{UserID: uid, OrgID: cur.ID, Orgs: orgs, Role: cur.Role})
	}
}

// sameOrigin is a defence in depth on top of SameSite=Strict cookies: a state
// changing POST must come from our own origin.
func (s *Server) sameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		o = r.Header.Get("Referer")
	}
	if o == "" {
		return false
	}
	u, err := url.Parse(o)
	if err != nil {
		return false
	}
	b, err := url.Parse(s.BaseURL)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Host, b.Host) || strings.EqualFold(u.Host, r.Host)
}

func (s *Server) setCookie(w http.ResponseWriter, name, val string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: val, Path: "/", MaxAge: maxAge, HttpOnly: true,
		Secure: s.secure(), SameSite: http.SameSiteStrictMode})
}

// ssoErrors are the only reasons shown after a failed single sign-on; the address carries
// a code and never the text, so nothing a stranger puts in a link is displayed.
var ssoErrors = map[string]string{
	"denied":         "There is no account for that sign-in. Ask an administrator to add you.",
	"no_access":      "Your account does not belong to any organization yet.",
	"domain":         "That email domain is not allowed to sign in here.",
	"expired":        "The sign-in took too long or was not started here. Try again.",
	"provider":       "The sign-in provider could not be reached or refused the request. Try again.",
	"not_configured": "Single sign-on is not set up on this server.",
	"failed":         "Sign-in failed. Try again.",
}

func (s *Server) loginData(extra map[string]any) map[string]any {
	d := map[string]any{"Password": !s.DisablePasswordLogin, "SSOLabel": s.SSOLabel,
		"Register": !s.DisablePasswordLogin && s.RegistrationOpen != nil && s.RegistrationOpen()}
	for k, v := range extra {
		d[k] = v
	}
	return d
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	d := s.loginData(nil)
	if msg, ok := ssoErrors[r.URL.Query().Get("sso_error")]; ok {
		d["Error"] = msg
	}
	render(w, 200, "login", d)
}

func (s *Server) formPost(w http.ResponseWriter, r *http.Request) bool {
	if !s.sameOrigin(r) {
		http.Error(w, "cross-origin request refused", http.StatusForbidden)
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return false
	}
	return true
}

func (s *Server) startSession(w http.ResponseWriter, r *http.Request, tok string) {
	s.setCookie(w, sessCookie, tok, s.ttl())
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) loginPost(w http.ResponseWriter, r *http.Request) {
	if !s.formPost(w, r) {
		return
	}
	if s.DisablePasswordLogin {
		render(w, http.StatusForbidden, "login", s.loginData(map[string]any{"Error": "Password sign-in is turned off. Use single sign-on."}))
		return
	}
	wait, err := s.Store.LoginBudget(r.Context(), clientip.Of(r, s.TrustProxy), r.PostForm.Get("email"))
	if err != nil {
		http.Error(w, "temporarily unavailable", 503)
		return
	}
	if wait > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(wait))
		render(w, http.StatusTooManyRequests, "login", s.loginData(map[string]any{"Error": "Too many attempts. Try again later."}))
		return
	}
	res, err := s.Store.LoginStep(r.Context(), r.PostForm.Get("email"), r.PostForm.Get("password"), s.ttl())
	if errors.Is(err, tenancy.ErrInvalidCredentials) {
		render(w, http.StatusUnauthorized, "login", s.loginData(map[string]any{"Error": "Wrong email or password."}))
		return
	}
	if errors.Is(err, tenancy.ErrEmailUnverified) {
		render(w, http.StatusForbidden, "login", s.loginData(map[string]any{"Error": "Confirm your email address first: open the link we sent you. You can ask for it again in the app."}))
		return
	}
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if res.Challenge != "" {
		render(w, http.StatusOK, "login2fa", map[string]any{"Challenge": res.Challenge})
		return
	}
	s.startSession(w, r, res.Token)
}

// login2FA is the second step: the challenge from the password step, and a code.
func (s *Server) login2FA(w http.ResponseWriter, r *http.Request) {
	if !s.formPost(w, r) {
		return
	}
	if s.DisablePasswordLogin {
		render(w, http.StatusForbidden, "login", s.loginData(map[string]any{"Error": "Password sign-in is turned off. Use single sign-on."}))
		return
	}
	ch := r.PostForm.Get("challenge")
	tok, _, err := s.Store.CompleteLogin(r.Context(), ch, r.PostForm.Get("code"), s.ttl())
	var locked *tenancy.LockedError
	switch {
	case err == nil:
		s.startSession(w, r, tok)
	case errors.Is(err, tenancy.ErrInvalidChallenge):
		render(w, http.StatusUnauthorized, "login", s.loginData(map[string]any{"Error": "That sign-in expired. Enter your password again."}))
	case errors.Is(err, tenancy.ErrInvalidCode):
		render(w, http.StatusUnauthorized, "login2fa", map[string]any{"Challenge": ch, "Error": "That code is not right."})
	case errors.As(err, &locked):
		render(w, http.StatusTooManyRequests, "login2fa", map[string]any{"Challenge": ch, "Error": "Too many wrong codes. Try again in a few minutes."})
	default:
		http.Error(w, "internal error", http.StatusInternalServerError)
	}
}

// loginSSO is where single sign-on lands: it swaps the one-time ticket cookie for a session cookie.
func (s *Server) loginSSO(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: oidcauth.TicketCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: s.secure(), SameSite: http.SameSiteLaxMode})
	c, err := r.Cookie(oidcauth.TicketCookie)
	if err != nil {
		render(w, http.StatusUnauthorized, "login", s.loginData(map[string]any{"Error": ssoErrors["expired"]}))
		return
	}
	tok, _, err := s.Store.RedeemSSOTicket(r.Context(), c.Value, s.ttl())
	if errors.Is(err, tenancy.ErrInvalidChallenge) {
		render(w, http.StatusUnauthorized, "login", s.loginData(map[string]any{"Error": ssoErrors["expired"]}))
		return
	}
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	s.startSession(w, r, tok)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if !s.sameOrigin(r) {
		http.Error(w, "cross-origin request refused", http.StatusForbidden)
		return
	}
	if c, err := r.Cookie(sessCookie); err == nil {
		_ = s.Store.Logout(r.Context(), c.Value)
	}
	s.setCookie(w, sessCookie, "", -1)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (s *Server) switchOrg(w http.ResponseWriter, r *http.Request, se session) {
	_ = r.ParseForm()
	want := r.PostForm.Get("org")
	for _, o := range se.Orgs {
		if o.ID == want {
			s.setCookie(w, orgCookie, o.ID, 30*24*3600)
		}
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

type incRow struct {
	ID, Title, State, Urgency string
	At                        time.Time
}

func (s *Server) index(w http.ResponseWriter, r *http.Request, se session) {
	state := r.URL.Query().Get("state")
	if state == "" {
		state = "open"
	}
	var rows []incRow
	err := s.Store.InTenant(r.Context(), se.OrgID, se.UserID, func(tx tenancy.TenantTx) error {
		q := `SELECT id::text, title, state, urgency, triggered_at FROM incident `
		switch state {
		case "open":
			q += `WHERE state IN ('triggered','acknowledged') `
		case "resolved":
			q += `WHERE state = 'resolved' `
		}
		q += `ORDER BY triggered_at DESC LIMIT 100`
		rs, err := tx.Query(r.Context(), q)
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			var x incRow
			if err := rs.Scan(&x.ID, &x.Title, &x.State, &x.Urgency, &x.At); err != nil {
				return err
			}
			rows = append(rows, x)
		}
		return rs.Err()
	})
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	render(w, 200, "index", map[string]any{"Rows": rows, "State": state, "S": se, "Switcher": len(se.Orgs) > 1})
}

type agentRow struct {
	Name, State, Version, Labels string
	Lag, Assignments             int
	SkewMS                       int64
	SkewFlag, Stale, TooOld      bool
	Seen                         *time.Time
}

// agents is the liveness panel: which vantage points are alive, how far behind
// their protocol is, and whether their clocks need attention.
func (s *Server) agents(w http.ResponseWriter, r *http.Request, se session) {
	var rows []agentRow
	err := s.Store.InTenant(r.Context(), se.OrgID, se.UserID, func(tx tenancy.TenantTx) error {
		rs, err := tx.Query(r.Context(), `SELECT a.name, a.state, a.version, a.protocol_minor, a.last_seen_at, a.clock_skew_ms, a.labels::text,
		      (SELECT count(*) FROM agent_assignment x WHERE x.agent_id = a.id) FROM agent a ORDER BY a.name`)
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			var x agentRow
			var minor int
			if err := rs.Scan(&x.Name, &x.State, &x.Version, &minor, &x.Seen, &x.SkewMS, &x.Labels, &x.Assignments); err != nil {
				return err
			}
			x.Lag = agentsrv.CurrentMinor - minor
			x.TooOld = x.Lag >= agentsrv.MaxLag
			abs := x.SkewMS
			if abs < 0 {
				abs = -abs
			}
			x.SkewFlag = abs > 5000
			x.Stale = x.State == "active" && (x.Seen == nil || time.Since(*x.Seen) > checks.StaleAfter)
			rows = append(rows, x)
		}
		return rs.Err()
	})
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	render(w, 200, "agents", map[string]any{"Rows": rows, "S": se})
}

type evidenceRow struct {
	Name, Body string
	At         time.Time
	Generated  bool
}

type evRow struct {
	At          time.Time
	Kind, Actor string
	Summary     string
}

func (s *Server) detail(w http.ResponseWriter, r *http.Request, se session) {
	id := r.PathValue("id")
	var inc incRow
	var events []evRow
	var evidence []evidenceRow
	err := s.Store.InTenant(r.Context(), se.OrgID, se.UserID, func(tx tenancy.TenantTx) error {
		if err := tx.QueryRow(r.Context(), `SELECT id::text, title, state, urgency, triggered_at FROM incident WHERE id = $1::uuid`, id).
			Scan(&inc.ID, &inc.Title, &inc.State, &inc.Urgency, &inc.At); err != nil {
			return err
		}
		rs, err := tx.Query(r.Context(), `SELECT ts, kind, actor, coalesce(detail_json->>'summary', detail_json->>'note', '') FROM incident_event WHERE incident_id = $1::uuid ORDER BY ts, id`, id)
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			var e evRow
			if err := rs.Scan(&e.At, &e.Kind, &e.Actor, &e.Summary); err != nil {
				return err
			}
			events = append(events, e)
		}
		if err := rs.Err(); err != nil {
			return err
		}
		rs.Close()
		ev, err := tx.Query(r.Context(), `SELECT investigator, collected_at, jsonb_pretty(body_json), coalesce(body_json->>'generated','') = 'true' FROM evidence WHERE incident_id = $1::uuid ORDER BY collected_at`, id)
		if err != nil {
			return err
		}
		defer ev.Close()
		for ev.Next() {
			var e evidenceRow
			if err := ev.Scan(&e.Name, &e.At, &e.Body, &e.Generated); err != nil {
				return err
			}
			evidence = append(evidence, e)
		}
		return ev.Err()
	})
	if errors.Is(err, pgx.ErrNoRows) || (err != nil && strings.Contains(err.Error(), "invalid input syntax")) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	render(w, 200, "detail", map[string]any{"Inc": inc, "Events": events, "Evidence": evidence, "S": se, "CanAct": tenancy.Can(tenancy.Role(se.Role), tenancy.ActionRespond)})
}

func (s *Server) act(w http.ResponseWriter, r *http.Request, se session) {
	id, action := r.PathValue("id"), r.PathValue("action")
	_ = r.ParseForm()
	err := s.Store.InTenant(r.Context(), se.OrgID, se.UserID, func(tx tenancy.TenantTx) error {
		role, err := tx.RoleOf(r.Context(), se.UserID)
		if err != nil {
			return err
		}
		if !tenancy.Can(role, tenancy.ActionRespond) {
			return errForbidden
		}
		actor := "user:" + se.UserID
		switch action {
		case "ack":
			err = s.Engine.Ack(r.Context(), tx, id, se.UserID, actor)
		case "snooze":
			err = s.Engine.Snooze(r.Context(), tx, id, se.UserID, actor, time.Hour)
		case "resolve":
			err = s.Engine.Resolve(r.Context(), tx, id, se.UserID, actor, strings.TrimSpace(r.PostForm.Get("note")))
		default:
			return errUnknown
		}
		if err != nil {
			return err
		}
		return tx.Audit(r.Context(), actor, "incident."+action, id, nil)
	})
	switch {
	case errors.Is(err, errForbidden):
		http.Error(w, "you do not have permission to do that", http.StatusForbidden)
	case errors.Is(err, errUnknown):
		http.NotFound(w, r)
	case err != nil && !errors.Is(err, incident.ErrInvalidState):
		http.Error(w, "could not complete that", http.StatusInternalServerError)
	default: // success, or already handled: show the current state either way
		http.Redirect(w, r, "/incidents/"+url.PathEscape(id), http.StatusSeeOther)
	}
}

var (
	errForbidden = errors.New("forbidden")
	errUnknown   = errors.New("unknown action")
)

func render(w http.ResponseWriter, code int, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = tmpl.ExecuteTemplate(w, name, data)
}

var _ = context.Background

var tmpl = template.Must(template.New("").Funcs(template.FuncMap{
	"ts":    func(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 UTC") },
	"deref": func(t *time.Time) time.Time { return *t },
}).Parse(`
{{define "head"}}<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>OpenDuty</title>
<style>
:root{color-scheme:light dark}body{font:16px/1.5 system-ui,sans-serif;max-width:46rem;margin:0 auto;padding:1rem}
header{display:flex;gap:1rem;align-items:center;justify-content:space-between;flex-wrap:wrap}
a{color:inherit}table{width:100%;border-collapse:collapse}td,th{padding:.5rem .4rem;border-bottom:1px solid #8884;text-align:left}
.pill{padding:.1rem .5rem;border-radius:1rem;font-size:.85rem;border:1px solid #8886}
.triggered{background:#d33;color:#fff;border-color:#d33}.acknowledged{background:#c80;color:#fff;border-color:#c80}.resolved{opacity:.7}
button{font:inherit;padding:.6rem 1rem;margin:.2rem .2rem .2rem 0}input,select{font:inherit;padding:.5rem;margin:.2rem 0;width:100%;box-sizing:border-box}
.err{color:#d33}
</style><body>{{end}}
{{define "login"}}{{template "head"}}<h1>OpenDuty</h1>
{{if .Password}}<form method="post" action="/login"><label>Email<input name="email" type="email" autocomplete="username" required></label>
<label>Password<input name="password" type="password" autocomplete="current-password" required></label>
{{if .Error}}<p class="err">{{.Error}}</p>{{end}}<button>Sign in</button></form>
{{else if .Error}}<p class="err">{{.Error}}</p>{{end}}
{{if .SSOLabel}}<p><a href="/api/v1/auth/oidc/start?client=web">{{.SSOLabel}}</a></p>{{end}}
{{if .Register}}<p>New here? <a href="/app/register/">Create an account</a></p>{{end}}</body></html>{{end}}
{{define "login2fa"}}{{template "head"}}<h1>OpenDuty</h1><p>Enter the code from your authenticator app, or one of your recovery codes.</p>
<form method="post" action="/login/2fa"><input type="hidden" name="challenge" value="{{.Challenge}}">
<label>Code<input name="code" inputmode="numeric" autocomplete="one-time-code" autocapitalize="characters" required autofocus></label>
{{if .Error}}<p class="err">{{.Error}}</p>{{end}}<button>Sign in</button></form>
<p><a href="/login">Start again</a></p></body></html>{{end}}
{{define "index"}}{{template "head"}}<header><h1>Incidents</h1>
<form method="post" action="/logout"><button>Sign out</button></form></header>
{{if .Switcher}}<form method="post" action="/org"><select name="org" onchange="this.form.submit()">{{range .S.Orgs}}<option value="{{.ID}}" {{if eq .ID $.S.OrgID}}selected{{end}}>{{.Name}}</option>{{end}}</select><noscript><button>Switch</button></noscript></form>{{end}}
<p><a href="/agents">agents</a> · <a href="/?state=open">open</a> · <a href="/?state=resolved">resolved</a> · <a href="/?state=all">all</a></p>
{{if .Rows}}<table>{{range .Rows}}<tr><td><a href="/incidents/{{.ID}}">{{.Title}}</a></td><td><span class="pill {{.State}}">{{.State}}</span></td><td>{{ts .At}}</td></tr>{{end}}</table>
{{else}}<p>Nothing here.</p>{{end}}</body></html>{{end}}
{{define "agents"}}{{template "head"}}<p><a href="/">&larr; Incidents</a></p><h1>Agents</h1>
{{if .Rows}}<table><tr><th>Name</th><th>Status</th><th>Last seen</th><th>Checks</th><th>Notes</th></tr>
{{range .Rows}}<tr><td>{{.Name}}<br><small>{{.Labels}}</small></td>
<td>{{if eq .State "revoked"}}<span class="pill">revoked</span>{{else if .Stale}}<span class="pill triggered">stale</span>{{else}}<span class="pill resolved">alive</span>{{end}}</td>
<td>{{if .Seen}}{{ts (deref .Seen)}}{{else}}never{{end}}</td><td>{{.Assignments}}</td>
<td>{{if .TooOld}}protocol {{.Lag}} behind: <b>will be rejected, upgrade</b>{{else if gt .Lag 0}}protocol {{.Lag}} behind{{end}}
{{if .SkewFlag}} clock off by {{.SkewMS}} ms{{end}}</td></tr>{{end}}</table>
{{else}}<p>No agents have enrolled yet.</p>{{end}}</body></html>{{end}}
{{define "detail"}}{{template "head"}}<p><a href="/">&larr; Incidents</a></p><h1>{{.Inc.Title}}</h1>
<p><span class="pill {{.Inc.State}}">{{.Inc.State}}</span> · {{.Inc.Urgency}} urgency · {{ts .Inc.At}}</p>
{{if .CanAct}}{{if eq .Inc.State "triggered"}}<form method="post" action="/incidents/{{.Inc.ID}}/ack" style="display:inline"><button>Acknowledge</button></form>{{end}}
{{if ne .Inc.State "resolved"}}<form method="post" action="/incidents/{{.Inc.ID}}/snooze" style="display:inline"><button>Snooze 1h</button></form>
<form method="post" action="/incidents/{{.Inc.ID}}/resolve"><input name="note" placeholder="What fixed it? (optional)"><button>Resolve</button></form>{{end}}{{end}}
{{if .Evidence}}<h2>Evidence</h2>{{range .Evidence}}<details><summary>{{.Name}}{{if .Generated}} <span class="pill">AI generated</span>{{end}} · {{ts .At}}</summary><pre style="white-space:pre-wrap;overflow-x:auto">{{.Body}}</pre></details>{{end}}{{end}}
<h2>Timeline</h2><table>{{range .Events}}<tr><td>{{ts .At}}</td><td>{{.Kind}}</td><td>{{.Actor}}</td><td>{{.Summary}}</td></tr>{{end}}</table></body></html>{{end}}
`))
