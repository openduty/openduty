package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	ma "github.com/multiformats/go-multiaddr"
	"github.com/openduty/openduty/internal/agentsrv"
	"github.com/openduty/openduty/internal/check"
	"github.com/openduty/openduty/internal/checks"
	"github.com/openduty/openduty/internal/hosted"
	"github.com/openduty/openduty/internal/tenancy"
)

func (s *Server) agentRoutes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/public/validator", s.validatorLookup)
	mux.HandleFunc("GET /api/v1/agents", s.with(tenancy.ActionRead, s.listAgents))
	mux.HandleFunc("POST /api/v1/agents/enrolments", s.with(tenancy.ActionManage, s.createEnrolment))
	mux.HandleFunc("POST /api/v1/agents/{id}/revoke", s.with(tenancy.ActionManage, s.revokeAgent))
	mux.HandleFunc("POST /api/v1/agents/{id}/monitor", s.with(tenancy.ActionManage, s.monitorMachine))
	mux.HandleFunc("GET /api/v1/checks", s.with(tenancy.ActionRead, s.listChecks))
	mux.HandleFunc("PATCH /api/v1/checks/{id}", s.with(tenancy.ActionManage, s.updateCheck))
	mux.HandleFunc("GET /api/v1/checks/{id}/history", s.with(tenancy.ActionRead, s.checkHistory))
	mux.HandleFunc("POST /api/v1/checks", s.with(tenancy.ActionManage, s.createCheck))
	mux.HandleFunc("POST /api/v1/checks/{id}/baseline", s.with(tenancy.ActionManage, s.acceptBaseline))
	s.customKindRoutes(mux)
}

func (s *Server) createEnrolment(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	var in struct {
		Labels     map[string]string
		TTLMinutes int `json:"ttl_minutes"`
	}
	_ = decodeBody(r, &in)
	if in.TTLMinutes <= 0 {
		in.TTLMinutes = 60
	}
	if in.TTLMinutes > 24*60 {
		return nil, 0, bad("ttl_minutes may be at most 1440")
	}
	if in.Labels == nil {
		in.Labels = map[string]string{}
	}
	for _, k := range hosted.Reserved { // only an operator's hosted agents may carry these
		if _, taken := in.Labels[k]; taken {
			return nil, 0, bad("the label " + k + " is reserved for hosted locations")
		}
	}
	lb, _ := json.Marshal(in.Labels)
	tok := agentsrv.NewEnrolmentToken()
	if _, err := tx.Exec(ctx, `INSERT INTO agent_enrolment (org_id, token_hash, labels, expires_at) VALUES ($1::uuid,$2,$3::jsonb, now() + make_interval(mins => $4))`,
		tx.OrgID(), agentsrv.HashEnrolmentToken(tok), lb, in.TTLMinutes); err != nil {
		return nil, 0, err
	}
	// Single-use and short-lived; shown once.
	if err := checks.EnsureLivenessJob(ctx, tx); err != nil {
		return nil, 0, err
	}
	return map[string]any{"enrolment_token": tok, "expires_in_minutes": in.TTLMinutes}, http.StatusCreated, nil
}

func (s *Server) listAgents(ctx context.Context, tx tenancy.TenantTx, _ string, _ *http.Request) (any, int, error) {
	rows, err := tx.Query(ctx, `SELECT a.id::text, a.name, a.state, a.version, a.protocol_minor, a.last_seen_at, a.clock_skew_ms, a.labels::text,
	      (SELECT count(*) FROM agent_assignment x WHERE x.agent_id = a.id) FROM agent a ORDER BY a.name`)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, name, state, ver, labels string
		var minor int
		var seen *time.Time
		var skew int64
		var n int
		if err := rows.Scan(&id, &name, &state, &ver, &minor, &seen, &skew, &labels, &n); err != nil {
			return nil, 0, err
		}
		lag := agentsrv.CurrentMinor - minor
		var warn []string
		if lag >= agentsrv.MaxLag {
			warn = append(warn, fmt.Sprintf("protocol is %d minor versions behind; core stops accepting agents more than %d behind", lag, agentsrv.MaxLag))
		} else if lag > 0 {
			warn = append(warn, fmt.Sprintf("protocol is %d minor version(s) behind", lag))
		}
		abs := skew
		if abs < 0 {
			abs = -abs
		}
		if abs > 5000 {
			warn = append(warn, fmt.Sprintf("clock skew %.1fs; the server corrects timestamps, but fix the agent's clock", float64(skew)/1000))
		}
		stale := seen == nil || time.Since(*seen) > checks.StaleAfter
		out = append(out, map[string]any{"id": id, "name": name, "state": state, "version": ver, "protocol_minor": minor, "protocol_lag": lag,
			"last_seen_at": seen, "stale": stale, "assignments": n, "clock_skew_ms": skew, "clock_skew_flag": abs > 5000,
			"warnings": warn, "labels": json.RawMessage(labels)})
	}
	return map[string]any{"agents": out}, http.StatusOK, rows.Err()
}

func (s *Server) revokeAgent(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	tag, err := tx.Exec(ctx, `UPDATE agent SET state = 'revoked' WHERE id = $1::uuid`, r.PathValue("id"))
	if err != nil || tag.RowsAffected() == 0 {
		return nil, 0, notFound("agent not found")
	}
	// Revocation takes effect at the next authentication and on open streams
	// within seconds; its assignments go away now.
	return map[string]string{"state": "revoked"}, http.StatusOK, checks.Reconcile(ctx, tx)
}

type checkIn struct {
	ServiceID             string `json:"service_id"`
	Name, Kind, Target    string
	IntervalSeconds       int               `json:"interval_seconds"`
	TimeoutSeconds        int               `json:"timeout_seconds"`
	Config                map[string]any    `json:"config"`
	AgentSelector         map[string]string `json:"agent_selector"`
	ConfirmQuorum         *int              `json:"confirm_quorum"`
	ConfirmWindowSeconds  int               `json:"confirm_window_seconds"`
	RecoveryQuorum        *int              `json:"recovery_quorum"`
	RecoveryWindowSeconds int               `json:"recovery_window_seconds"`
	// Secrets are credentials (basic auth, bearer token, secret headers). Stored
	// encrypted, never returned.
	Secrets *checks.Secrets `json:"secrets"`
}

var containerName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,254}$`)

func validateTarget(kind, target string) error {
	if checks.IsCustom(kind) {
		return nil // the declaring agent's kind decides what a target means; validateCustomCheck bounds it
	}
	switch kind {
	case "langfuse", "helicone", "llm":
		return check.AITarget(target)
	case "celestia_validator", "cosmos_validator":
		_, _, err := check.ValidatorAddress(kind, target)
		return err
	case "celestia_node":
		return check.CelestiaNode(target)
	case "status_feed":
		u, err := url.Parse(target)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || strings.ContainsAny(target, "?#") {
			return fmt.Errorf("use a public HTTPS feed URL without credentials, query or fragment")
		}
	case "http", "journey":
		u, err := url.Parse(target)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("http target must be an http(s) URL")
		}
		if u.User != nil {
			return fmt.Errorf("do not put credentials in the URL: use secrets.basic_auth, which is stored encrypted")
		}
	case "docker":
		if !containerName.MatchString(target) {
			return fmt.Errorf("docker target must be a container name or ID")
		}
	case "udp", "mqtt":
		host, port, err := net.SplitHostPort(target)
		n, e := strconv.ParseUint(port, 10, 16)
		if err != nil || host == "" || strings.ContainsAny(host, " /@\t\r\n") || e != nil || n == 0 {
			return fmt.Errorf("%s target must be host:port", kind)
		}
	case "tcp", "tls":
		if _, _, err := net.SplitHostPort(target); err != nil {
			return fmt.Errorf("%s target must be host:port", kind)
		}
	case "smtp", "grpc", "postgres", "redis":
		if h, p, err := net.SplitHostPort(target); err != nil || h == "" || p == "" {
			return fmt.Errorf("%s target must be host:port", kind)
		}
	case "libp2p":
		// A hostname with a _dnsaddr record, or a multiaddr such as /dnsaddr/example.org or /ip4/1.2.3.4/tcp/4001/p2p/<id>.
		if target == "" || len(target) > 512 || strings.ContainsAny(target, " \t\r\n") {
			return fmt.Errorf("libp2p target must be a hostname or a multiaddr")
		}
		if strings.HasPrefix(target, "/") {
			if _, err := ma.NewMultiaddr(target); err != nil {
				return fmt.Errorf("libp2p target is not a valid multiaddr")
			}
		}
	case "host":
		metric, path, _ := strings.Cut(target, ":")
		switch {
		case (metric == "cpu" || metric == "memory" || metric == "swap" || metric == "load" || metric == "load5" || metric == "load15") && !strings.Contains(target, ":"):
		case (metric == "disk" || metric == "inodes") && strings.HasPrefix(path, "/") && len(path) <= 256 && !strings.ContainsRune(path, 0):
		default:
			return fmt.Errorf("host target must be cpu, memory, swap, load, load5, load15, disk:/absolute/path or inodes:/absolute/path")
		}
	case "external":
		// Not probed: handled by createExternalCheck.
	case "dns", "icmp", "domain":
		// A bare hostname. ICMP also takes an IP literal, which may contain colons (IPv6).
		if kind == "icmp" && net.ParseIP(target) != nil {
			return nil
		}
		if strings.TrimSpace(target) == "" || strings.ContainsAny(target, " /:") {
			return fmt.Errorf("%s target must be a hostname without a port or path", kind)
		}
	default:
		return fmt.Errorf("kind must be one of %s", strings.Join(checks.Kinds, ", "))
	}
	return nil
}

func (s *Server) createCheck(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	var in checkIn
	if err := decodeBody(r, &in); err != nil || in.ServiceID == "" || in.Name == "" {
		return nil, 0, bad("service_id, name, kind and target are required")
	}
	return s.createCheckFrom(ctx, tx, in)
}

// createCheckFrom validates and creates one check: the body of POST /api/v1/checks, shared with the machine preset.
func (s *Server) createCheckFrom(ctx context.Context, tx tenancy.TenantTx, in checkIn) (any, int, error) {
	if in.Kind == "external" {
		return s.createExternalCheck(ctx, tx, in)
	}
	out, status, err := s.saveCheck(ctx, tx, in, "")
	if err == nil {
		err = checks.Reconcile(ctx, tx)
	}
	return out, status, err
}

// saveCheck shares API validation and defaults with declarative checks.
// Only apply passes a locked existing ID. The caller reconciles assignments
// after saving all checks in the transaction.
func (s *Server) saveCheck(ctx context.Context, tx tenancy.TenantTx, in checkIn, existing string) (any, int, error) {
	if err := validateTarget(in.Kind, in.Target); err != nil {
		return nil, 0, bad(err.Error())
	}
	if err := requireActiveService(ctx, tx, in.ServiceID); err != nil {
		return nil, 0, err
	}
	if in.IntervalSeconds == 0 {
		in.IntervalSeconds = 60
		if in.Kind == "domain" {
			in.IntervalSeconds = 86400
		}
	}
	if min := checks.MinInterval(in.Kind); in.IntervalSeconds < min {
		return nil, 0, bad(fmt.Sprintf("%s checks must run at most every %d seconds (the registry would rate limit more often)", in.Kind, min))
	}
	if in.TimeoutSeconds == 0 {
		in.TimeoutSeconds = 10
		if in.TimeoutSeconds >= in.IntervalSeconds {
			in.TimeoutSeconds = in.IntervalSeconds / 2
		}
	}
	if in.AgentSelector == nil {
		in.AgentSelector = map[string]string{}
	}
	if in.Config == nil {
		in.Config = map[string]any{}
	}
	if checks.IsCustom(in.Kind) {
		if err := s.validateCustomCheck(ctx, tx, in.Kind, in.Target, in.Config, in.Secrets, in.AgentSelector); err != nil {
			return nil, 0, err
		}
	} else {
		if err := checks.ValidateConfig(in.Kind, in.Config); err != nil {
			return nil, 0, bad(err.Error())
		}
		if err := s.validateSecrets(in.Kind, in.Secrets); err != nil {
			return nil, 0, err
		}
	}
	matching, tooOld, err := s.checkAgents(ctx, tx, in, existing)
	if err != nil {
		return nil, 0, err
	}
	sel, _ := json.Marshal(in.AgentSelector)
	cfg, _ := json.Marshal(in.Config)
	// confirm_quorum is an explicit integer. If omitted, default by how many
	// agents match today: 2 when there are at least two, else 1. It is never
	// changed afterwards behind the user's back (see quorum_suggestion).
	cq := 1
	if matching >= 2 { // never true for a host check: it matches exactly one agent
		cq = 2
	}
	if in.ConfirmQuorum != nil {
		cq = *in.ConfirmQuorum
	}
	rq := 1
	if in.RecoveryQuorum != nil {
		rq = *in.RecoveryQuorum
	}
	if in.ConfirmWindowSeconds == 0 {
		in.ConfirmWindowSeconds = 180
	}
	if in.RecoveryWindowSeconds == 0 {
		in.RecoveryWindowSeconds = 180
	}
	if existing != "" {
		tag, err := tx.Exec(ctx, `UPDATE check_def SET target=$2,interval_seconds=$3,timeout_seconds=$4,config_json=$5::jsonb,
 agent_selector_json=$6::jsonb,confirm_quorum=$7,confirm_window_seconds=$8,recovery_quorum=$9,recovery_window_seconds=$10,version=version+1
 WHERE id=$1::uuid AND (target,interval_seconds,timeout_seconds,config_json,agent_selector_json,confirm_quorum,confirm_window_seconds,recovery_quorum,recovery_window_seconds)
 IS DISTINCT FROM ($2,$3,$4,$5::jsonb,$6::jsonb,$7,$8,$9,$10)`, existing, in.Target, in.IntervalSeconds, in.TimeoutSeconds, cfg, sel, cq, in.ConfirmWindowSeconds, rq, in.RecoveryWindowSeconds)
		if err != nil {
			return nil, 0, err
		}
		if tag.RowsAffected() == 0 {
			return nil, http.StatusNotModified, nil
		}
		return nil, http.StatusOK, nil
	}
	var id string
	if err := tx.QueryRow(ctx, `INSERT INTO check_def (org_id, service_id, name, kind, target, interval_seconds, timeout_seconds, config_json, agent_selector_json,
	      confirm_quorum, confirm_window_seconds, recovery_quorum, recovery_window_seconds) VALUES ($1::uuid,$2::uuid,$3,$4,$5,$6,$7,$8::jsonb,$9::jsonb,$10,$11,$12,$13) RETURNING id::text`,
		tx.OrgID(), in.ServiceID, in.Name, in.Kind, in.Target, in.IntervalSeconds, in.TimeoutSeconds, cfg, sel, cq, in.ConfirmWindowSeconds, rq, in.RecoveryWindowSeconds).Scan(&id); err != nil {
		if q, ok := tenancy.AsQuotaError(err); ok {
			return nil, 0, q
		}
		return nil, 0, bad("could not create check (duplicate name, unknown service, timeout must be below the interval, or a value out of range)")
	}
	if in.Secrets != nil && !in.Secrets.Empty() {
		blob, err := s.Secrets.Seal(id, *in.Secrets)
		if err != nil {
			return nil, 0, err
		}
		if _, err := tx.Exec(ctx, `UPDATE check_def SET secret_enc = $2 WHERE id = $1::uuid`, id, blob); err != nil {
			return nil, 0, err
		}
	}
	out := map[string]any{"id": id, "confirm_quorum": cq, "matching_agents": matching}
	if tooOld > 0 {
		out["agents_needing_upgrade"] = tooOld
	}
	return out, http.StatusCreated, nil
}

func (s *Server) checkAgents(ctx context.Context, tx tenancy.TenantTx, in checkIn, existing string) (int, int, error) {
	if selectsHosted(in.AgentSelector) {
		on := map[string]bool{}
		rows, err := tx.Query(ctx, `SELECT location FROM hosted_enable`)
		if err != nil {
			return 0, 0, err
		}
		for rows.Next() {
			var l string
			if err := rows.Scan(&l); err != nil {
				rows.Close()
				return 0, 0, err
			}
			on[l] = true
		}
		rows.Close()
		verified := map[string]bool{}
		drows, err := tx.Query(ctx, `SELECT domain FROM hosted_domain WHERE verified_at IS NOT NULL`)
		if err != nil {
			return 0, 0, err
		}
		for drows.Next() {
			var d string
			if err := drows.Scan(&d); err != nil {
				drows.Close()
				return 0, 0, err
			}
			verified[d] = true
		}
		drows.Close()
		if why := hostedCheckProblem(in.Kind, in.Target, in.Config, in.IntervalSeconds, in.AgentSelector, on, verified, s.HostedVerify); why != "" {
			return 0, 0, bad(why)
		}
		var have int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM check_def WHERE id IS DISTINCT FROM nullif($1,'')::uuid AND (agent_selector_json ? 'hosted' OR agent_selector_json ? 'hosted_location')`, existing).Scan(&have); err != nil {
			return 0, 0, err
		}
		if have >= s.limits().Checks {
			return 0, 0, conflict(fmt.Sprintf("an organization can have at most %d checks that run from hosted locations", s.limits().Checks))
		}
	}
	sel, _ := json.Marshal(in.AgentSelector)

	// Only agents new enough to run this kind count; older ones matching the labels
	// are reported separately so the caller knows an upgrade is needed.
	var matching, tooOld int
	if err := tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE protocol_minor >= $2), count(*) FILTER (WHERE protocol_minor < $2)
	    FROM agent WHERE state = 'active' AND labels @> $1::jsonb
 AND (NOT (labels ? 'hosted') OR $1::jsonb ?| array['hosted','hosted_location'])`, sel, checks.MinProtocolFor(in.Kind, in.Target)).Scan(&matching, &tooOld); err != nil {
		return 0, 0, err
	}
	if in.Kind == "cosmos_validator" && matching == 0 && tooOld > 0 {
		return 0, 0, bad("upgrade a matching agent to protocol 11 for Cosmos Hub")
	}
	if in.Kind == "status_feed" && matching == 0 && tooOld > 0 {
		return 0, 0, bad("upgrade a matching agent to protocol 10 for vendor status feeds")
	}
	if check.IsAI(in.Kind) && matching == 0 && tooOld > 0 {
		return 0, 0, bad("upgrade a matching private agent to protocol 9 for AI checks")
	}
	if (in.Kind == "celestia_validator" || in.Kind == "celestia_node") && matching == 0 && tooOld > 0 {
		return 0, 0, bad("upgrade a matching agent to protocol 8 for Celestia checks")
	}
	// A host check measures the one machine its labels select, so it needs a
	// selector, and that selector must pick out exactly one agent: with several, one
	// healthy host's OK result could resolve another's breach.
	if in.Kind == "host" || in.Kind == "docker" {
		switch {
		case len(in.AgentSelector) == 0:
			return 0, 0, bad("this check measures one machine: give agent_selector labels that select it")
		case matching == 0 && tooOld > 0:
			return 0, 0, bad(fmt.Sprintf("the agent that matches these labels is too old to read %q (it needs protocol %d, see the agents page for its version); upgrade it", in.Target, checks.MinProtocolFor(in.Kind, in.Target)))
		case matching != 1:
			return 0, 0, bad(fmt.Sprintf("agent_selector must select exactly one agent (it selects %d); give each host its own label, for example host=db1", matching))
		}
	}
	return matching, tooOld, nil
}

func (s *Server) validateSecrets(kind string, sec *checks.Secrets) error {
	if check.IsAI(kind) {
		if sec == nil || len(sec.Headers) > 0 || len(sec.Vars) > 0 {
			return bad("provide only the required AI provider credentials")
		}
		if kind == "langfuse" {
			if sec.BasicAuth == nil || strings.TrimSpace(sec.BasicAuth.Username) == "" || strings.TrimSpace(sec.BasicAuth.Password) == "" {
				return bad("Langfuse requires secrets.basic_auth with public and secret keys")
			}
		} else if strings.TrimSpace(sec.BearerToken) == "" {
			return bad("this check requires secrets.bearer_token")
		}
	} else if sec == nil || sec.Empty() {
		return nil
	}
	if !check.IsAI(kind) && kind != "http" && kind != "journey" {
		return bad("credentials are only supported on http, journey and AI checks")
	}
	if kind == "journey" && (sec.BasicAuth != nil || sec.BearerToken != "" || len(sec.Headers) > 0) {
		return bad("a journey keeps its credentials in secrets.vars and uses them in steps as {{secret.name}}")
	}
	if kind == "http" && len(sec.Vars) > 0 {
		return bad("secrets.vars are only for journey checks")
	}
	if s.Secrets == nil {
		return bad("credentials are not enabled on this server: set OPENDUTY_SECRETS_KEY (or OPENDUTY_SIGNING_SECRET)")
	}
	if err := sec.Validate(); err != nil {
		return bad(err.Error())
	}
	return nil
}

// updateCheck changes a check's name, timing, options or credentials. Options
// are replaced as a whole when given. Credentials are kept unless "secrets" is
// sent (replace) or "clear_secrets" is true. Agents pick the change up through
// the check's version.
func (s *Server) updateCheck(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	id := r.PathValue("id")
	var in struct {
		Name            *string           `json:"name"`
		IntervalSeconds *int              `json:"interval_seconds"`
		TimeoutSeconds  *int              `json:"timeout_seconds"`
		Config          map[string]any    `json:"config"`
		Secrets         *checks.Secrets   `json:"secrets"`
		ClearSecrets    bool              `json:"clear_secrets"`
		AgentSelector   map[string]string `json:"agent_selector"`
		Enabled         *bool             `json:"enabled"`
	}
	if err := decodeBody(r, &in); err != nil {
		return nil, 0, bad("invalid body")
	}
	var kind, target string
	var interval int
	var sel map[string]string
	var cfg map[string]any
	if err := tx.QueryRow(ctx, "SELECT kind,target,interval_seconds,agent_selector_json,config_json FROM check_def WHERE id=$1::uuid FOR UPDATE", id).Scan(&kind, &target, &interval, &sel, &cfg); err != nil {
		return nil, 0, notFound("check not found")
	}
	if in.AgentSelector != nil {
		if kind == "external" {
			return nil, 0, bad("external checks have no agents")
		}
		sel = in.AgentSelector
	}
	if in.Config != nil {
		cfg = in.Config
	}
	if in.IntervalSeconds != nil {
		interval = *in.IntervalSeconds
	}
	if checks.IsCustom(kind) {
		if in.Config != nil || in.Secrets != nil || in.AgentSelector != nil {
			if err := s.validateCustomCheck(ctx, tx, kind, target, cfg, in.Secrets, sel); err != nil {
				return nil, 0, err
			}
		}
	} else {
		if in.Config != nil {
			if err := checks.ValidateConfig(kind, in.Config); err != nil {
				return nil, 0, bad(err.Error())
			}
		}
		if check.IsAI(kind) && in.ClearSecrets {
			return nil, 0, bad("AI checks require credentials")
		}
		if in.Secrets != nil {
			if err := s.validateSecrets(kind, in.Secrets); err != nil {
				return nil, 0, err
			}
		}
	}
	if in.IntervalSeconds != nil && *in.IntervalSeconds < checks.MinInterval(kind) {
		return nil, 0, bad(fmt.Sprintf("%s checks must run at most every %d seconds", kind, checks.MinInterval(kind)))
	}
	if in.AgentSelector != nil || (selectsHosted(sel) && (in.Config != nil || in.IntervalSeconds != nil)) {
		if _, _, err := s.checkAgents(ctx, tx, checkIn{Kind: kind, Target: target, Config: cfg, IntervalSeconds: interval, AgentSelector: sel}, id); err != nil {
			return nil, 0, err
		}
	}
	var blob []byte
	switch {
	case in.ClearSecrets:
		blob = []byte{}
	case in.Secrets != nil && !in.Secrets.Empty():
		b, err := s.Secrets.Seal(id, *in.Secrets)
		if err != nil {
			return nil, 0, err
		}
		blob = b
	}
	if _, err := tx.Exec(ctx, `UPDATE check_def SET
	      name = coalesce($2, name), interval_seconds = coalesce($3, interval_seconds), timeout_seconds = coalesce($4, timeout_seconds),
	      config_json = coalesce($5::jsonb, config_json), agent_selector_json=coalesce($7::jsonb,agent_selector_json),
	      secret_enc = CASE WHEN $6::bytea IS NULL THEN secret_enc WHEN length($6::bytea) = 0 THEN NULL ELSE $6::bytea END,
	      version = version + 1
	    WHERE id = $1::uuid`, id, in.Name, in.IntervalSeconds, in.TimeoutSeconds, in.Config, blob, in.AgentSelector); err != nil {
		return nil, 0, bad("could not update check (duplicate name, or timeout must be below the interval)")
	}
	if in.Enabled != nil {
		if *in.Enabled {
			var svc string
			if err := tx.QueryRow(ctx, `SELECT service_id::text FROM check_def WHERE id = $1::uuid`, id).Scan(&svc); err == nil {
				if err := requireActiveService(ctx, tx, svc); err != nil {
					return nil, 0, err
				}
			}
		}
		if err := s.setCheckEnabled(ctx, tx, id, *in.Enabled); err != nil {
			return nil, 0, err
		}
	}
	if in.AgentSelector != nil {
		if err := checks.Reconcile(ctx, tx); err != nil {
			return nil, 0, err
		}
	}
	return map[string]string{"status": "updated"}, http.StatusOK, nil
}

func (s *Server) listChecks(ctx context.Context, tx tenancy.TenantTx, _ string, _ *http.Request) (any, int, error) {
	rows, err := tx.Query(ctx, `SELECT c.id::text, c.name, c.kind, c.target, c.state, c.confirm_quorum, c.interval_seconds,
	      (SELECT count(*) FROM agent_assignment x WHERE x.check_id = c.id), c.config_json, c.secret_enc, c.timeout_seconds, c.enabled, c.service_id::text, c.agent_selector_json FROM check_def c ORDER BY c.name`)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, name, kind, target, state, svc string
		var cq, iv, n, to int
		var enabled bool
		var cfg, selector json.RawMessage
		var enc []byte
		if err := rows.Scan(&id, &name, &kind, &target, &state, &cq, &iv, &n, &cfg, &enc, &to, &enabled, &svc, &selector); err != nil {
			return nil, 0, err
		}
		m := map[string]any{"enabled": enabled, "service_id": svc, "id": id, "name": name, "kind": kind, "target": target, "state": state, "confirm_quorum": cq,
			"interval_seconds": iv, "assigned_agents": n, "timeout_seconds": to, "config": cfg}
		m["agent_selector"] = selector
		// Which credentials are set, by kind and header name. Values are never returned.
		if len(enc) > 0 {
			if sec, err := s.Secrets.Open(id, enc); err == nil {
				m["secrets"] = sec.Summary()
			} else {
				m["secrets"] = map[string]any{"error": "unreadable with the current key"}
			}
		}
		if cq == 1 && n >= 2 {
			// A nudge only: we never rewrite the integer on the user's behalf.
			m["quorum_suggestion"] = "this check runs on 2 or more agents; consider confirm_quorum = 2 to avoid paging on a single vantage point's failure"
		}
		out = append(out, m)
	}
	return map[string]any{"checks": out}, http.StatusOK, rows.Err()
}

// acceptBaseline stores the DNS answer set currently observed as the new baseline.
func (s *Server) acceptBaseline(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	id := r.PathValue("id")
	var kind string
	var cfg []byte
	if err := tx.QueryRow(ctx, `SELECT kind, config_json FROM check_def WHERE id = $1::uuid`, id).Scan(&kind, &cfg); err != nil {
		return nil, 0, notFound("check not found")
	}
	if kind != "dns" {
		return nil, 0, bad("only dns checks have a baseline")
	}
	var observed *string
	if err := tx.QueryRow(ctx, `SELECT detail_json->>'answers' FROM check_result WHERE check_id = $1::uuid AND NOT replayed ORDER BY ts DESC LIMIT 1`, id).Scan(&observed); err != nil || observed == nil {
		return nil, 0, bad("no observed answers yet; wait for a result")
	}
	if _, err := tx.Exec(ctx, `UPDATE check_def SET config_json = jsonb_set(config_json, '{baseline}', to_jsonb($2::text)), version = version + 1, state = 'unknown' WHERE id = $1::uuid`, id, *observed); err != nil {
		return nil, 0, err
	}
	return map[string]string{"baseline": *observed}, http.StatusOK, nil
}

// checkHistory returns uptime, a response-time series, recent failures and agent
// gaps for one check. range is 24h (default), 7d or 30d.
func (s *Server) checkHistory(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	rng := r.URL.Query().Get("range")
	if rng == "" {
		rng = "24h"
	}
	h, err := checks.CheckHistory(ctx, tx, r.PathValue("id"), rng, time.Now())
	switch {
	case errors.Is(err, checks.ErrNotFound):
		return nil, 0, notFound("check not found")
	case err != nil && strings.Contains(err.Error(), "range must"):
		return nil, 0, bad(err.Error())
	case err != nil:
		return nil, 0, bad("invalid check id")
	}
	if len(h.Locations) > 0 {
		catalog := s.catalog()
		for i, result := range h.Locations {
			if l, ok := catalog.Get(result.Slug); ok {
				h.Locations[i].Name = l.Name
			}
		}
	}
	return h, http.StatusOK, nil
}

// presetMetric is one check of the "monitor this machine" preset.
type presetMetric struct {
	label, target string
	config        map[string]any
}

// machinePreset is what monitoring a machine means by default: the four readings that explain most outages. The
// limits are deliberately loose, so that a fresh machine does not page for ordinary load. Tighten them per check.
var machinePreset = []presetMetric{
	{"CPU", "cpu", map[string]any{"max_percent": 90.0}},
	{"memory", "memory", map[string]any{"max_percent": 90.0}},
	{"disk /", "disk:/", map[string]any{"max_percent": 90.0}},
	{"load", "load", map[string]any{"max_per_cpu": 1.5}},
}

// monitorMachine creates the preset's host checks for one agent, in one step. Running it again creates nothing that
// already exists: a check is skipped when the service already has a host check with that target on the same machine,
// or a check already has the name the preset would give it.
func (s *Server) monitorMachine(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	var in struct {
		ServiceID string `json:"service_id"`
	}
	if err := decodeBody(r, &in); err != nil || in.ServiceID == "" {
		return nil, 0, bad("service_id is required")
	}
	var name, state, labelsJSON string
	var minor int
	if err := tx.QueryRow(ctx, `SELECT name, state, protocol_minor, labels::text FROM agent WHERE id = $1::uuid`, r.PathValue("id")).Scan(&name, &state, &minor, &labelsJSON); err != nil {
		return nil, 0, notFound("agent not found")
	}
	if state != "active" {
		return nil, 0, conflict("this agent is revoked")
	}
	var labels map[string]string
	if err := json.Unmarshal([]byte(labelsJSON), &labels); err != nil || len(labels) == 0 {
		return nil, 0, bad("this agent has no labels, so a check cannot single it out: enrol it with a label that only it has, for example host=db1")
	}
	var same int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM agent WHERE state = 'active' AND labels @> $1::jsonb`, labelsJSON).Scan(&same); err != nil {
		return nil, 0, err
	}
	if same != 1 {
		return nil, 0, bad(fmt.Sprintf("this agent's labels also match %d other agent(s), and a host check measures exactly one machine: enrol it with a label that only it has, for example host=db1", same-1))
	}
	if minor < checks.MinProtocol("host") {
		return nil, 0, bad("this agent is too old to run host checks; upgrade it")
	}
	var serviceOK bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM service WHERE id::text = lower($1))`, in.ServiceID).Scan(&serviceOK); err != nil || !serviceOK {
		return nil, 0, notFound("service not found")
	}
	if err := requireActiveService(ctx, tx, in.ServiceID); err != nil {
		return nil, 0, err
	}
	created := []map[string]any{}
	skipped := []map[string]any{}
	for _, m := range machinePreset {
		checkName := name + " " + m.label
		if minor < checks.HostTargetMinProtocol(m.target) {
			skipped = append(skipped, map[string]any{"target": m.target, "reason": fmt.Sprintf("the agent is too old to read %s (needs protocol %d); upgrade it and run this again", m.target, checks.HostTargetMinProtocol(m.target))})
			continue
		}
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM check_def WHERE name = $1
		       OR (service_id = $2::uuid AND kind = 'host' AND target = $3 AND agent_selector_json = $4::jsonb))`, checkName, in.ServiceID, m.target, labelsJSON).Scan(&exists); err != nil {
			return nil, 0, err
		}
		if exists {
			skipped = append(skipped, map[string]any{"target": m.target, "reason": "already monitored"})
			continue
		}
		out, _, err := s.createCheckFrom(ctx, tx, checkIn{ServiceID: in.ServiceID, Name: checkName, Kind: "host", Target: m.target, AgentSelector: labels, Config: m.config})
		if err != nil {
			return nil, 0, err
		}
		created = append(created, map[string]any{"target": m.target, "id": out.(map[string]any)["id"], "name": checkName})
	}
	code := http.StatusCreated
	if len(created) == 0 {
		code = http.StatusOK
	}
	return map[string]any{"created": created, "skipped": skipped}, code, nil
}
