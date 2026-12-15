package status

import (
	"crypto/sha256"
	"encoding/hex"
	"html"
	"html/template"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Badges, an embeddable pill and the script that places it. All of it is built from the Page the public status
// page already shows: component names, their current status and the coarse per-day history. Nothing else is read,
// so a badge can never reveal more than the page. A page that is not public, an unknown slug and an unknown
// component all answer the same 404.

// assetKind says which badge or widget a path asks for, or "" for none. The path is relative to the page: on a
// custom domain it is the request path, otherwise what follows /status/<slug>.
func assetKind(rel string) string {
	switch rel {
	case "/badge.svg", "/uptime.svg", "/embed", "/widget.js":
		return rel
	}
	return ""
}

func (s *Server) assetRoutes(mux *http.ServeMux) {
	for _, k := range []string{"/badge.svg", "/uptime.svg", "/embed", "/widget.js"} {
		k := k
		mux.HandleFunc("GET /status/{slug}"+k, func(w http.ResponseWriter, r *http.Request) {
			page, ok, err := load(r.Context(), s.Pool, r.PathValue("slug"), "", nil, false)
			if err != nil {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return
			}
			if !ok {
				notFound(w) // unknown, unpublished and members-only look the same
				return
			}
			s.serveAsset(w, r, page, k, "/status/"+r.PathValue("slug"))
		})
	}
}

func (s *Server) serveAsset(w http.ResponseWriter, r *http.Request, p Page, kind, link string) {
	var body []byte
	ctype := "image/svg+xml; charset=utf-8"
	csp := "default-src 'none'; style-src 'unsafe-inline'; sandbox"
	q := r.URL.Query()
	switch kind {
	case "/badge.svg", "/uptime.svg":
		var label, value, color string
		comp := q.Get("component")
		var days []string
		status := p.Overall
		name := ""
		if comp != "" {
			c, ok := findComponent(p, comp)
			if !ok {
				notFound(w)
				return
			}
			name, status, days = c.Name, c.Status, c.Days
		} else {
			days = allClearDays(p)
		}
		if kind == "/badge.svg" {
			label, value, color = "status", statusText(status), statusColor(status)
			if name != "" {
				label = name
			}
		} else {
			label = "uptime 90d"
			if name != "" {
				label = name + " uptime 90d"
			}
			value, color = uptimeValue(days)
		}
		if l := cleanLabel(q.Get("label")); l != "" {
			label = l
		}
		body = []byte(renderBadge(label, value, color, q.Get("style") == "flat-square"))
	case "/embed":
		ctype = "text/html; charset=utf-8"
		// The card is meant for an iframe: no script, no remote resources, framable from anywhere.
		csp = "default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'; frame-ancestors *"
		var sb strings.Builder
		_ = embedTmpl.Execute(&sb, map[string]string{"Title": p.Title, "Class": p.Overall, "Text": statusText(p.Overall), "Link": link})
		body = []byte(sb.String())
	case "/widget.js":
		ctype = "application/javascript; charset=utf-8"
		csp = "default-src 'none'"
		body = []byte(widgetJS)
	}
	sum := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(sum[:8]) + `"`
	age := s.MaxAge
	if age <= 0 {
		age = 30 * time.Second
	}
	h := w.Header()
	h.Set("Content-Type", ctype)
	h.Set("ETag", etag)
	h.Set("Cache-Control", "public, max-age="+strconv.Itoa(int(age.Seconds())))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", csp)
	if kind == "/widget.js" {
		h.Set("Cross-Origin-Resource-Policy", "cross-origin")
	}
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = w.Write(body)
}

func findComponent(p Page, name string) (Component, bool) {
	for _, c := range p.Components {
		if c.Name == name {
			return c, true
		}
	}
	return Component{}, false
}

func statusText(s string) string {
	switch s {
	case "major_outage":
		return "major outage"
	case "degraded":
		return "degraded"
	case "maintenance":
		return "maintenance"
	}
	return "operational"
}

func statusColor(s string) string {
	switch s {
	case "major_outage":
		return "#d33"
	case "degraded":
		return "#c80"
	case "maintenance":
		return "#47a"
	}
	return "#2a7"
}

// allClearDays is, for the whole page, each of the last days as operational only if every component was, aligned
// from today backwards.
func allClearDays(p Page) []string {
	n := 0
	for _, c := range p.Components {
		if n == 0 || (len(c.Days) > 0 && len(c.Days) < n) {
			n = len(c.Days)
		}
	}
	out := make([]string, n)
	for i := range out {
		out[i] = "operational"
		for _, c := range p.Components {
			if len(c.Days) < n {
				continue
			}
			if d := c.Days[len(c.Days)-n+i]; d != "operational" {
				out[i] = d
				break
			}
		}
	}
	return out
}

// uptimeValue is the share of days with no incident, the same coarse figure the page shows.
func uptimeValue(days []string) (string, string) {
	if len(days) == 0 {
		return "n/a", "#9f9f9f"
	}
	ok := 0
	for _, d := range days {
		if d == "operational" {
			ok++
		}
	}
	pct := float64(ok) * 100 / float64(len(days))
	v := strconv.FormatFloat(pct, 'f', 1, 64) + "%"
	switch {
	case ok == len(days):
		return "100%", "#2a7"
	case pct >= 95:
		return v, "#c80"
	}
	return v, "#d33"
}

// cleanLabel keeps a caller-chosen label short and printable. It is escaped again when drawn.
func cleanLabel(s string) string {
	var b strings.Builder
	n := 0
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == utf8.RuneError {
			continue
		}
		if n >= 30 {
			break
		}
		b.WriteRune(r)
		n++
	}
	return strings.TrimSpace(b.String())
}

// textWidth estimates the width of 11px Verdana text, which is what the badge is drawn in.
func textWidth(s string) int {
	w := 0.0
	for _, r := range s {
		switch {
		case strings.ContainsRune("il.,:;|!'1 ", r):
			w += 3.7
		case strings.ContainsRune("mwMW%@", r):
			w += 9.6
		case r >= 'A' && r <= 'Z':
			w += 7.4
		case r > 0x2000:
			w += 11
		default:
			w += 6.4
		}
	}
	return int(w + 0.5)
}

func renderBadge(label, value, color string, square bool) string {
	lw, vw := textWidth(label)+12, textWidth(value)+12
	w := lw + vw
	esc := html.EscapeString
	radius, shine, shadow := "3", `<rect width="`+strconv.Itoa(w)+`" height="20" fill="url(#s)"/>`, true
	if square {
		radius, shine, shadow = "0", "", false
	}
	var b strings.Builder
	b.WriteString(`<svg xmlns="http://www.w3.org/2000/svg" width="` + strconv.Itoa(w) + `" height="20" role="img" aria-label="` + esc(label+": "+value) + `">`)
	b.WriteString(`<title>` + esc(label+": "+value) + `</title>`)
	b.WriteString(`<linearGradient id="s" x2="0" y2="100%"><stop offset="0" stop-color="#bbb" stop-opacity=".1"/><stop offset="1" stop-opacity=".1"/></linearGradient>`)
	b.WriteString(`<clipPath id="r"><rect width="` + strconv.Itoa(w) + `" height="20" rx="` + radius + `" fill="#fff"/></clipPath>`)
	b.WriteString(`<g clip-path="url(#r)"><rect width="` + strconv.Itoa(lw) + `" height="20" fill="#555"/><rect x="` + strconv.Itoa(lw) + `" width="` + strconv.Itoa(vw) + `" height="20" fill="` + color + `"/>` + shine + `</g>`)
	b.WriteString(`<g fill="#fff" text-anchor="middle" font-family="Verdana,Geneva,DejaVu Sans,sans-serif" font-size="11">`)
	text := func(cx int, s string) {
		if shadow {
			b.WriteString(`<text x="` + strconv.Itoa(cx) + `" y="15" fill="#010101" fill-opacity=".3">` + esc(s) + `</text>`)
		}
		b.WriteString(`<text x="` + strconv.Itoa(cx) + `" y="14">` + esc(s) + `</text>`)
	}
	text(lw/2, label)
	text(lw+vw/2, value)
	b.WriteString(`</g></svg>`)
	return b.String()
}

var embedTmpl = template.Must(template.New("embed").Parse(`<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>{{.Title}}</title><style>
html,body{margin:0;background:transparent}body{font:13px/1 system-ui,sans-serif}
a{display:inline-flex;align-items:center;gap:.5rem;padding:.45rem .8rem;border:1px solid #d0d7de;border-radius:2rem;background:#fff;color:#1f2328;text-decoration:none;white-space:nowrap}
i{width:.6rem;height:.6rem;border-radius:50%;background:#2a7}.degraded i{background:#c80}.major_outage i{background:#d33}.maintenance i{background:#47a}
</style><body><a class="{{.Class}}" href="{{.Link}}" target="_blank" rel="noopener"><i aria-hidden="true"></i><span>{{.Title}}: {{.Text}}</span></a></body></html>`))

// widgetJS is static: it reads only its own address, and shows the page's card in a sandboxed frame, so nothing from
// the status page is parsed or run inside the page that embeds it.
const widgetJS = `(function () {
  var s = document.currentScript;
  if (!s || !s.src) return;
  var u = new URL(s.src);
  var f = document.createElement("iframe");
  f.src = u.origin + u.pathname.replace(/widget\.js$/, "embed");
  f.title = "Service status";
  f.loading = "lazy";
  f.setAttribute("sandbox", "allow-popups allow-popups-to-escape-sandbox");
  f.referrerPolicy = "no-referrer";
  f.style.cssText = "border:0;width:" + (s.getAttribute("data-width") || "260") + "px;height:40px;color-scheme:normal";
  s.parentNode.insertBefore(f, s);
})();
`
