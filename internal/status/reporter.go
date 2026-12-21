package status

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/checks"
	"github.com/openduty/openduty/internal/tenancy"
)

var officialStatusURLs = map[string]string{
	"google":        "https://status.search.google.com/",
	"gmail":         "https://www.google.com/appsstatus/dashboard/",
	"github":        "https://www.githubstatus.com/",
	"cloudflare":    "https://www.cloudflarestatus.com/",
	"aws":           "https://health.aws.amazon.com/health/status",
	"chatgpt":       "https://status.openai.com/",
	"openai-api":    "https://status.openai.com/",
	"slack":         "https://slack-status.com/",
	"discord":       "https://discordstatus.com/",
	"zoom":          "https://status.zoom.us/",
	"microsoft-365": "https://status.cloud.microsoft/",
	"x":             "https://developer.x.com/status",
	"stripe":        "https://status.stripe.com/",
	"anthropic-api": "https://status.claude.com/",
	"xai":           "https://status.x.ai/",
	"vercel":        "https://www.vercel-status.com/",
	"twilio":        "https://status.twilio.com/",
	"supabase":      "https://status.supabase.com/",
	"linear":        "https://linearstatus.com/",
	"npm":           "https://status.npmjs.org/",
}

type reporterService struct {
	Service     string           `json:"service"`
	Name        string           `json:"name"`
	Status      string           `json:"status"`
	CheckedAt   *time.Time       `json:"checked_at"`
	Interval    *int             `json:"check_interval_seconds"`
	Regions     []reporterRegion `json:"regions"`
	Uptime24h   *float64         `json:"uptime_24h"`
	Uptime30d   *float64         `json:"uptime_30d"`
	Days        []reporterDay    `json:"days_90"`
	Official    string           `json:"official_status_url"`
	Methodology string           `json:"methodology_url"`
}

type reporterDay struct {
	Date   string `json:"date"`
	Status string `json:"status"`
}

type reporterRegion struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Status     string     `json:"status"`
	HTTPStatus *int       `json:"http_status"`
	Latency    *int       `json:"latency_ms"`
	CheckedAt  *time.Time `json:"checked_at"`
}

func uptimeRatio(u *checks.Uptime) *float64 {
	if u == nil || u.Percent == nil {
		return nil
	}
	ratio := *u.Percent / 100
	return &ratio
}

func (s *reporterService) applyHistory(h checks.History, now time.Time) {
	s.Uptime24h = uptimeRatio(h.Uptime["24h"])
	s.Uptime30d = uptimeRatio(h.Uptime["30d"])
	s.Regions = make([]reporterRegion, 0, len(h.Locations))
	up, down := 0, 0
	for _, l := range h.Locations {
		r := reporterRegion{ID: l.Slug, Name: l.Name, Status: "unknown", CheckedAt: l.At}
		if l.At != nil && (s.CheckedAt == nil || l.At.After(*s.CheckedAt)) {
			s.CheckedAt = l.At
		}
		if l.At != nil && l.OK != nil && !l.ObservationError && s.Interval != nil && now.Sub(*l.At) <= 2*time.Duration(*s.Interval)*time.Second {
			r.HTTPStatus, r.Latency = l.HTTPStatus, l.LatencyMS
			if *l.OK {
				r.Status = "up"
				up++
			} else {
				r.Status = "down"
				down++
			}
		}
		s.Regions = append(s.Regions, r)
	}
	switch {
	case down >= max(1, h.Quorum):
		s.Status = "major_outage"
	case up+down < max(1, h.Quorum):
		s.Status = "unknown"
	case down > 0:
		s.Status = "degraded"
	default:
		s.Status = "operational"
	}
}

func (s *Server) ReporterRoutes(mux *http.ServeMux, org string) {
	org = strings.TrimSpace(org)
	if org == "" {
		return
	}
	handle := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		slug := ""
		if file := r.PathValue("file"); file != "" {
			var ok bool
			slug, ok = strings.CutSuffix(file, ".json")
			if !ok || slug == "" || strings.Contains(slug, "/") {
				http.NotFound(w, r)
				return
			}
		}
		ctx := r.Context()
		var services []reporterService
		err := s.Store.InTenantSnapshot(ctx, org, "", func(tx tenancy.TenantTx) error {
			var err error
			services, err = loadReporter(ctx, tx, slug)
			return err
		})
		if err != nil {
			http.Error(w, "reporter unavailable", http.StatusServiceUnavailable)
			return
		}
		var payload any = map[string]any{"services": services}
		if slug != "" {
			if len(services) == 0 {
				http.NotFound(w, r)
				return
			}
			payload = services[0]
		}
		body, err := json.Marshal(payload)
		if err != nil {
			http.Error(w, "reporter unavailable", http.StatusInternalServerError)
			return
		}
		writeStatusBody(w, r, body, "application/json", time.Minute, false)
	}
	mux.HandleFunc("GET /api/public/reporter.json", handle)
	mux.HandleFunc("GET /api/public/reporter/{file}", handle)
}

func loadReporter(ctx context.Context, tx tenancy.TenantTx, slug string) ([]reporterService, error) {
	rows, err := tx.Query(ctx, `
    WITH sources AS (
      SELECT DISTINCT ON (s.slug) s.slug, c.display_name, c.sort_order, p.id AS page_id,
             d.id::text AS check_id, d.interval_seconds, (d.created_at AT TIME ZONE 'UTC')::date AS since
        FROM service s
        JOIN status_page_component c ON c.service_id=s.id AND c.org_id=s.org_id
        JOIN status_page p ON p.id=c.page_id AND p.org_id=c.org_id
        LEFT JOIN check_def d ON d.service_id=s.id AND d.org_id=s.org_id AND d.enabled AND d.kind='http' AND d.interval_seconds>=120
       WHERE s.org_id=app_org_id() AND s.archived_at IS NULL AND p.published AND p.audience='public' AND ($1='' OR s.slug=$1)
       ORDER BY s.slug, p.id, d.created_at, d.id
    ), days AS MATERIALIZED (
      SELECT p.page_id, d.component, d.sort_order, d.day,
             CASE WHEN count(*)=1 THEN min(d.status) ELSE 'unknown' END AS status
        FROM (SELECT DISTINCT page_id FROM sources) p
        CROSS JOIN LATERAL public_status_days('', '', p.page_id) d
       GROUP BY p.page_id, d.component, d.sort_order, d.day
    )
    SELECT s.slug, s.display_name, s.check_id, s.interval_seconds,
           json_agg(json_build_object('date', d.day, 'status', CASE WHEN d.day>=s.since THEN d.status ELSE 'unknown' END) ORDER BY d.day)
      FROM sources s JOIN days d ON d.page_id=s.page_id AND d.component=s.display_name AND d.sort_order=s.sort_order
     GROUP BY s.slug, s.display_name, s.check_id, s.interval_seconds, s.since
     ORDER BY s.slug`, slug)
	if err != nil {
		return nil, err
	}
	type source struct {
		Slug, Name string
		Check      *string
		Interval   *int
		Days       []reporterDay
	}
	sources, err := pgx.CollectRows(rows, pgx.RowToStructByPos[source])
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	services := make([]reporterService, 0, len(sources))
	for _, src := range sources {
		svc := reporterService{
			Service: src.Slug, Name: src.Name, Interval: src.Interval, Days: src.Days,
			Official: officialStatusURLs[src.Slug], Methodology: "https://openduty.com/status/methodology",
		}
		var h checks.History
		if src.Check != nil {
			h, err = checks.CheckHistory(ctx, tx, *src.Check, "24h", now)
			if err != nil {
				return nil, err
			}
		}
		svc.applyHistory(h, now)
		services = append(services, svc)
	}
	return services, nil
}
