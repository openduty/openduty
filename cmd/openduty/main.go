// Command openduty is the core artifact: API, web UI, ingest, agent stream,
// incident engine, timer queue and schedules. Run with --role to split roles.
package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/openduty/openduty/internal/ackurl"
	"github.com/openduty/openduty/internal/agentpb"
	"github.com/openduty/openduty/internal/agentsrv"
	"github.com/openduty/openduty/internal/api"
	"github.com/openduty/openduty/internal/checks"
	"github.com/openduty/openduty/internal/core"
	"github.com/openduty/openduty/internal/db"
	"github.com/openduty/openduty/internal/github"
	"github.com/openduty/openduty/internal/heartbeat"
	"github.com/openduty/openduty/internal/hosted"
	"github.com/openduty/openduty/internal/incident"
	"github.com/openduty/openduty/internal/investigate"
	"github.com/openduty/openduty/internal/llm"
	"github.com/openduty/openduty/internal/relay"
	"github.com/openduty/openduty/internal/reliability"
	"github.com/openduty/openduty/internal/schedule"
	"github.com/openduty/openduty/internal/selfmon"
	"github.com/openduty/openduty/internal/slackroom"
	"github.com/openduty/openduty/internal/status"
	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/timerq"
	"github.com/openduty/openduty/internal/ui"
	"github.com/openduty/openduty/internal/version"
	"github.com/openduty/openduty/internal/watchdog"
	"github.com/openduty/openduty/internal/web"
	"github.com/openduty/openduty/internal/webpush"
	"github.com/openduty/openduty/internal/workqueue"
)

func main() {
	if len(os.Args) > 1 && (os.Args[1] == "paste" || os.Args[1] == "send-file") {
		os.Exit(runShare(os.Args[1], os.Args[2:], os.Stdin, os.Stdout, os.Stderr, "https://openduty.com"))
	}
	if len(os.Args) > 1 && os.Args[1] == "verify-incident" {
		os.Exit(runVerifyIncident(os.Args[2:], os.Stdout))
	}
	if len(os.Args) > 1 && os.Args[1] == "migrate" {
		os.Exit(runMigrate())
	}
	if len(os.Args) > 2 && os.Args[1] == "push" && os.Args[2] == "register" {
		os.Exit(runPushRegister(os.Args[3:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "webpush" {
		os.Exit(runWebPush(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "auth" {
		os.Exit(runAuth(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "apply" {
		os.Exit(runApply(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "import" {
		os.Exit(runImport(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "import-monitors" {
		os.Exit(runImportMonitors(os.Args[2:]))
	}
	role := flag.String("role", "", "comma-separated roles: api,web,timer,watchdog (default: api,web,timer)")
	showVersion := flag.Bool("version", false, "print version and exit")
	healthcheck := flag.Bool("healthcheck", false, "probe the local /healthz endpoint and exit 0/1 (for container health probes)")
	flag.Parse()

	listen := env("OPENDUTY_LISTEN", ":8080")
	switch {
	case *showVersion:
		fmt.Println(version.Version)
		return
	case *healthcheck:
		os.Exit(probe(listen))
	}
	roles, err := core.ParseRoles(*role)
	if err != nil {
		fmt.Fprintln(os.Stderr, "openduty:", err)
		os.Exit(2)
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, log, roles, listen); err != nil && !errors.Is(err, context.Canceled) {
		log.Error("openduty exited", "err", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, log *slog.Logger, roles core.RoleSet, listen string) error {
	var targets github.Targets
	if raw := os.Getenv("OPENDUTY_GITHUB_WORKFLOWS"); raw != "" {
		if json.Unmarshal([]byte(raw), &targets) != nil {
			return errors.New("invalid OPENDUTY_GITHUB_WORKFLOWS JSON")
		}
		for _, target := range targets {
			if !target.Valid() || target.Org == "" {
				return errors.New("invalid GitHub workflow target")
			}
		}
		if roles.Has(core.RoleTimer) && githubClient() == nil {
			return errors.New("GitHub workflow dispatch requires an App ID and private key on timer workers")
		}
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	log.Info("openduty starting", "version", version.Version, "roles", roles.String())

	// Migrations run as the owner role, only if its URL is provided.
	watchdogOnly := roles.Has(core.RoleWatchdog) && !roles.Has(core.RoleTimer) && !roles.Has(core.RoleWeb) && !roles.Has(core.RoleAPI)
	if ownerURL := os.Getenv("OPENDUTY_OWNER_DATABASE_URL"); ownerURL != "" && !watchdogOnly {
		conn, err := connectRetry(ctx, ownerURL)
		if err != nil {
			return fmt.Errorf("owner connection: %w", err)
		}
		applied, err := db.Migrate(ctx, conn)
		conn.Close(ctx)
		if err != nil {
			return fmt.Errorf("migrate: %w", err)
		}
		log.Info("migrations applied", "count", len(applied))
	}

	appURL := os.Getenv("OPENDUTY_DATABASE_URL")
	if appURL == "" {
		return errors.New("OPENDUTY_DATABASE_URL is required")
	}
	appPool, err := pgxpool.New(ctx, appURL)
	if err != nil {
		return err
	}
	defer appPool.Close()
	store := tenancy.NewStore(appPool)
	// Protects authenticator seeds and the single sign-on state cookie. Unset: two-factor
	// and single sign-on are unavailable (the per-process fallback secret below would not survive a restart).
	store.SetSigningSecret([]byte(os.Getenv("OPENDUTY_SIGNING_SECRET")))
	invs := []investigate.Investigator{investigate.History{}, investigate.Related{}, investigate.AgentSpread{}}
	if u := os.Getenv("OPENDUTY_INVESTIGATOR_URL"); u != "" {
		invs = append(invs, investigate.External{URL: u, Secret: os.Getenv("OPENDUTY_INVESTIGATOR_SECRET"), Label: os.Getenv("OPENDUTY_INVESTIGATOR_LABEL"),
			BaseURL: env("OPENDUTY_BASE_URL", "http://localhost:8080")})
	}
	// Last on purpose: it explains what the investigators above collected.
	// Off unless explicitly enabled AND configured.
	tracer := llm.LangfuseFromEnv()
	llmEndpoint, llmModel, llmKey := os.Getenv("OPENDUTY_LLM_ENDPOINT"), os.Getenv("OPENDUTY_LLM_MODEL"), os.Getenv("OPENDUTY_LLM_API_KEY")
	if os.Getenv("OPENDUTY_LLM_ENABLED") == "true" {
		if llmEndpoint != "" && llmModel != "" {
			invs = append(invs, investigate.LLM{Endpoint: llmEndpoint, Model: llmModel, APIKey: llmKey, Tracer: tracer})
			log.Info("LLM explanations enabled", "model", llmModel)
		} else {
			log.Warn("OPENDUTY_LLM_ENABLED=true but OPENDUTY_LLM_ENDPOINT or OPENDUTY_LLM_MODEL is missing; LLM stays off")
		}
	}
	// Root-cause drafts are separate: they send more (the whole timeline and recent changes) and only when a person
	// asks, so they have their own switch.
	var rcaLLM *investigate.LLM
	if os.Getenv("OPENDUTY_LLM_RCA") == "true" {
		if llmEndpoint != "" && llmModel != "" {
			rcaLLM = &investigate.LLM{Endpoint: llmEndpoint, Model: llmModel, APIKey: llmKey, Tracer: tracer}
			log.Info("root-cause drafts enabled", "model", llmModel)
		} else {
			log.Warn("OPENDUTY_LLM_RCA=true but OPENDUTY_LLM_ENDPOINT or OPENDUTY_LLM_MODEL is missing; root-cause drafts stay off")
		}
	}
	engine := &incident.Engine{Enrich: investigate.NewEnricher(invs)}

	// A standalone watchdog must start even when Postgres is offline.
	if !watchdogOnly {
		if id, err := store.EnsureDefaultOrg(ctx); err != nil {
			return fmt.Errorf("default org: %w", err)
		} else if id != "" {
			log.Info("default org ready", "org", id)
		}
		// First-boot owner. Only acts while the default org has no members, so it
		// cannot be used later to add accounts by editing the environment.
		if email, pw := os.Getenv("OPENDUTY_ADMIN_EMAIL"), os.Getenv("OPENDUTY_ADMIN_PASSWORD"); email != "" && pw != "" {
			switch created, err := store.BootstrapFirstOwner(ctx, email, pw); {
			case err != nil:
				return fmt.Errorf("bootstrap owner: %w", err)
			case created:
				log.Info("first owner created", "email_set", true)
			}
		}

	}
	errc := make(chan error, 4)
	if roles.Has(core.RoleTimer) {
		claimURL := os.Getenv("OPENDUTY_CLAIM_DATABASE_URL")
		if claimURL == "" {
			return errors.New("OPENDUTY_CLAIM_DATABASE_URL is required for the timer role")
		}
		claimPool, err := pgxpool.New(ctx, claimURL)
		if err != nil {
			return err
		}
		defer claimPool.Close()
		host, _ := os.Hostname()
		slots, err := workqueue.Concurrency("OPENDUTY_TIMER_CONCURRENCY", 6)
		if err != nil {
			return err
		}
		// Handlers run inside tenant transactions. Lease renewal and maintenance
		// need an additional connection while the transaction is still open.
		timerPool, err := reservedPool(ctx, appURL, "OPENDUTY_TIMER_DB_CONNS", slots+2, slots+1)
		if err != nil {
			return err
		}
		defer timerPool.Close()
		store := tenancy.NewStore(timerPool)
		store.SetSigningSecret([]byte(os.Getenv("OPENDUTY_SIGNING_SECRET")))
		w := &timerq.Worker{Concurrency: slots, ID: fmt.Sprintf("%s-%d", host, os.Getpid()), Store: store, ClaimPool: claimPool,
			Handlers:  handlers(engine, store, targets),
			ListenURL: os.Getenv("OPENDUTY_LISTEN_DATABASE_URL"), Log: log}
		// Partitions must exist before the first result arrives, so do not wait for the timer.
		if _, _, err := store.CheckMaintenance(ctx); err != nil {
			return fmt.Errorf("check maintenance: %w", err)
		}
		// Check-result partitions, rollups and pruning run from a system timer.
		if err := store.InTenant(ctx, SystemOrgID, "", func(tx tenancy.TenantTx) error {
			_, err := timerq.Schedule(ctx, tx, timerq.Spec{Kind: checks.TimerMaintenance, DedupeKey: checks.TimerMaintenance, Delay: time.Minute})
			return err
		}); err != nil {
			return fmt.Errorf("arm check maintenance: %w", err)
		}
		if err := store.InTenant(ctx, SystemOrgID, "", func(tx tenancy.TenantTx) error {
			_, err := timerq.Schedule(ctx, tx, timerq.Spec{Kind: schedule.ReminderKind, DedupeKey: schedule.ReminderKind, Delay: time.Minute})
			return err
		}); err != nil {
			return fmt.Errorf("arm shift reminders: %w", err)
		}
		go func() { errc <- w.Run(ctx) }()
	}
	if roles.Has(core.RoleAPI) {
		gs, err := agentServer()
		if err != nil {
			return err
		}
		addr := env("OPENDUTY_GRPC_LISTEN", ":9090")
		lis, err := net.Listen("tcp", addr)
		if err != nil {
			return fmt.Errorf("agent listener: %w", err)
		}

		agentpb.RegisterAgentServer(gs, &agentsrv.Server{BatchSlots: make(chan struct{}, max(1, appPool.Config().MaxConns/2)), Store: store, Raiser: engine.Raiser(), Log: log, Secrets: secretsBox(log)})
		go func() { <-ctx.Done(); gs.GracefulStop() }()
		go func() {
			log.Info("agent gRPC listening", "addr", addr)
			if err := gs.Serve(lis); err != nil {
				errc <- err
			}
		}()
	}
	var watchdogs []*watchdog.Watchdog
	if roles.Has(core.RoleWatchdog) {
		watchdogs, err = startWatchdogs(ctx, log, appPool, store)
		if err != nil {
			return err
		}
	}
	if addr := os.Getenv("OPENDUTY_WATCHDOG_HEALTH_LISTEN"); watchdogOnly && addr != "" {
		mux := http.NewServeMux()
		mux.HandleFunc("GET /healthz", watchdogHealth(watchdogs))
		health := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
		defer health.Close()
		go func() {
			if err := health.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errc <- err
			}
		}()
	}
	if u := os.Getenv("OPENDUTY_SELF_HEARTBEAT_URL"); u != "" && roles.Has(core.RoleTimer) {
		p := &selfmon.Pinger{URL: u, Interval: envDuration("OPENDUTY_SELF_HEARTBEAT_INTERVAL", time.Minute), Pool: appPool, Log: log,
			Thresholds: selfmon.Thresholds{StallAfter: envDuration("OPENDUTY_STALL_AFTER", time.Minute)}}
		go p.Run(ctx)
	}
	if roles.Has(core.RoleAPI) || roles.Has(core.RoleWeb) {
		secret := os.Getenv("OPENDUTY_SIGNING_SECRET")
		if secret == "" {
			// Without a stable secret, ack links stop working across restarts
			// and replicas. Fine for a trial; set it for anything else.
			b := make([]byte, 32)
			_, _ = rand.Read(b)
			secret = hex.EncodeToString(b)
			log.Warn("OPENDUTY_SIGNING_SECRET is not set; using a random per-process secret (ack links will not survive restarts)")
		}
		pingPool, err := reservedPool(ctx, appURL, "OPENDUTY_PING_DB_CONNS", 4, 1)
		if err != nil {
			return err
		}
		defer pingPool.Close()
		pingStore := tenancy.NewStore(pingPool)
		pingStore.SetPingThreshold(envDuration("OPENDUTY_PING_SLOW_AFTER", 2*time.Second))
		if err := configureBudgets(store); err != nil {
			return err
		}
		apiSrv := &api.Server{WorkflowTargets: targets, PingStore: pingStore, PingTimeout: envDuration("OPENDUTY_PING_TIMEOUT", 5*time.Second), Store: store, Engine: engine, Signer: ackurl.Signer{Secret: []byte(secret)}, Log: log,
			BroadcastSecret: []byte(os.Getenv("OPENDUTY_SIGNING_SECRET")),
			BaseURL:         env("OPENDUTY_BASE_URL", "http://localhost:8080"), Secrets: secretsBox(log),
			StatusSingleOrg: os.Getenv("OPENDUTY_MULTI_TENANT") != "true", StatusSubscribers: os.Getenv("OPENDUTY_SIGNING_SECRET") != "", SlackRooms: slackRoomAPI() != nil,
			EmailDomain: os.Getenv("OPENDUTY_INBOUND_EMAIL_DOMAIN"), EmailBridgeSecret: os.Getenv("OPENDUTY_INBOUND_EMAIL_SECRET"),
			SlackSecret: os.Getenv("OPENDUTY_SLACK_SIGNING_SECRET"), TwilioAuthToken: os.Getenv("OPENDUTY_TWILIO_AUTH_TOKEN"),
			VonageSignatureSecret: os.Getenv("OPENDUTY_VONAGE_SIGNATURE_SECRET"), VonageSignatureMethod: os.Getenv("OPENDUTY_VONAGE_SIGNATURE_METHOD"), TelegramSecret: os.Getenv("OPENDUTY_TELEGRAM_WEBHOOK_SECRET"), TelegramBot: strings.TrimPrefix(os.Getenv("OPENDUTY_TELEGRAM_BOT_USERNAME"), "@")}
		if f := os.Getenv("OPENDUTY_HOSTED_LOCATIONS_FILE"); f != "" {
			src, err := hosted.NewSource(f)
			if err != nil {
				return err
			}
			src.OnError = func(err error) {
				log.Error("hosted locations file not reloaded; keeping the previous list", "err", err)
			}
			apiSrv.HostedSource = src
		} else {
			catalog, err := hosted.Parse(os.Getenv("OPENDUTY_HOSTED_LOCATIONS"))
			if err != nil {
				return err
			}
			apiSrv.Hosted = catalog
		}
		lim, err := hosted.ParseLimits(os.Getenv)
		if err != nil {
			return err
		}
		apiSrv.HostedLimits = lim
		apiSrv.RCA = rcaLLM
		apiSrv.RegistrationOpen = os.Getenv("OPENDUTY_REGISTRATION") == "open"
		apiSrv.RegistrationVerifyEmail = os.Getenv("OPENDUTY_REGISTRATION_VERIFY_EMAIL") == "true"
		apiSrv.RegistrationBlockedDomains = splitList(os.Getenv("OPENDUTY_REGISTRATION_BLOCKED_DOMAINS"))
		// Behind a reverse proxy the connection comes from the proxy; sign-up and subscription limits then count
		// the address the proxy reports. Only set it when a proxy you control sets X-Forwarded-For.
		apiSrv.TrustProxy = os.Getenv("OPENDUTY_TRUST_PROXY_HEADERS") == "true"
		if v := os.Getenv("OPENDUTY_REGISTRATION_CAPTCHA_VERIFY_URL"); v != "" {
			if err := api.ValidateCaptchaURL(v); err != nil {
				return err
			}
			secret := os.Getenv("OPENDUTY_REGISTRATION_CAPTCHA_SECRET")
			if secret == "" {
				return fmt.Errorf("OPENDUTY_REGISTRATION_CAPTCHA_SECRET is required with OPENDUTY_REGISTRATION_CAPTCHA_VERIFY_URL")
			}
			apiSrv.Captcha = &api.Captcha{VerifyURL: v, Secret: secret, SiteKey: os.Getenv("OPENDUTY_REGISTRATION_CAPTCHA_SITE_KEY")}
		}
		apiSrv.HostedVerify = os.Getenv("OPENDUTY_HOSTED_VERIFY_DOMAINS") != "false"
		sso, err := ssoFromEnv(ctx, log, store, apiSrv.BaseURL, os.Getenv("OPENDUTY_MULTI_TENANT") == "true")
		if err != nil {
			return err
		}
		apiSrv.SSO, apiSrv.DisablePasswordLogin = sso.sso, !sso.passwordLogin
		if gs := os.Getenv("OPENDUTY_GITHUB_WEBHOOK_SECRET"); gs != "" {
			apiSrv.GitHub = &github.Handler{Targets: targets, Store: store, Engine: engine, Secret: gs}
		}
		if rc, err := relay.ClientFromEnv(); err != nil {
			log.Error("push relay config", "err", err)
			return err
		} else if rc != nil {
			apiSrv.Push = rc
		}
		if wp, err := webpush.FromEnv(os.Getenv("OPENDUTY_BLOCK_PRIVATE_NETS") == "true"); err != nil {
			log.Error("web push config", "err", err)
			return err
		} else if wp != nil {
			apiSrv.WebPush = wp
		}
		mux := http.NewServeMux()
		mux.Handle("/", apiSrv.Handler())
		if roles.Has(core.RoleWeb) {
			// Exact-path UI routes take precedence over the API's catch-all.
			mux.Handle(ui.Prefix+"/", ui.Handler())
			(&web.Server{Store: store, TrustProxy: apiSrv.TrustProxy, Engine: engine, BaseURL: env("OPENDUTY_BASE_URL", "http://localhost:8080"),
				DisablePasswordLogin: !sso.passwordLogin, SSOLabel: ssoLabel(sso.sso),
				RegistrationOpen: func() bool {
					ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
					defer cancel()
					return apiSrv.RegistrationIsOpen(ctx)
				},
				// The styled app is the entry. The plain pages serve only when asked for, or when this binary has no front-end.
				Classic: os.Getenv("OPENDUTY_CLASSIC_UI") == "true" || !ui.Available()}).Routes(mux)
		}
		mux.Handle("/metrics", metricsAuth(os.Getenv("OPENDUTY_METRICS_TOKEN"), selfmon.MetricsHandler(appPool)))
		mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
			for _, wd := range watchdogs {
				if !wd.Healthy() {
					http.Error(w, "watchdog degraded", http.StatusServiceUnavailable)
					return
				}
			}
			c, cancel := context.WithTimeout(r.Context(), 2*time.Second)
			defer cancel()
			if err := appPool.Ping(c); err != nil {
				http.Error(w, "database unreachable", http.StatusServiceUnavailable)
				return
			}
			fmt.Fprintln(w, "ok")
		})
		// Public status pages: /status/<slug> in single-org mode; custom hostnames
		// in multi-tenant mode (OPENDUTY_MULTI_TENANT=true).
		// Subscriber links need a signing secret that survives restarts and matches the delivery worker's,
		// so the random fallback used above does not count: without OPENDUTY_SIGNING_SECRET, subscribing is off.
		st := &status.Server{BaseURL: env("OPENDUTY_BASE_URL", "http://localhost:8080"), Pool: appPool, SingleOrg: os.Getenv("OPENDUTY_MULTI_TENANT") != "true",
			Store: store, Secret: []byte(os.Getenv("OPENDUTY_SIGNING_SECRET")), TrustProxy: os.Getenv("OPENDUTY_TRUST_PROXY_HEADERS") == "true"}
		st.Routes(mux)
		var root http.Handler = mux
		if u, err := url.Parse(env("OPENDUTY_BASE_URL", "http://localhost:8080")); err == nil {
			root = st.HostHandler(mux, u.Host)
		}
		srv := &http.Server{Addr: listen, Handler: root, ReadHeaderTimeout: 10 * time.Second}
		go func() {
			<-ctx.Done()
			sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = srv.Shutdown(sctx)
		}()
		go func() {
			log.Info("http listening", "addr", listen)
			if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errc <- err
			}
		}()
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-errc:
		return err
	}
}

func connectRetry(ctx context.Context, url string) (*pgx.Conn, error) {
	var err error
	for i := 0; i < 30; i++ {
		var c *pgx.Conn
		if c, err = pgx.Connect(ctx, url); err == nil {
			return c, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return nil, err
}

func probe(listen string) int {
	addr := listen
	if len(addr) > 0 && addr[0] == ':' {
		addr = "127.0.0.1" + addr
	}
	c := http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get("http://" + addr + "/healthz")
	if err != nil || resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// handlers collects every timer handler core runs.
func handlers(engine *incident.Engine, store *tenancy.Store, targets github.Targets) map[string]timerq.Handler {
	h := engine.Handlers()
	h[checks.TimerMaintenance] = checks.MaintenanceHandler(store)
	h[schedule.ReminderKind] = schedule.ReminderHandler(store)
	h[heartbeat.TimerKind] = heartbeat.Handler(engine)
	h[heartbeat.OverrunTimerKind] = heartbeat.OverrunHandler(engine)
	h[investigate.TimerEvidenceExpiry] = investigate.ExpireHandler
	h[checks.TimerLiveness] = checks.LivenessHandler(engine.Raiser())
	h[checks.TimerExternal] = checks.ExternalFreshnessHandler(engine.Raiser())
	h[checks.TimerSLO] = checks.SLOHandler(engine.Raiser())
	h[reliability.TimerKind] = reliability.Handler(reliability.Config{BaseURL: strings.TrimRight(env("OPENDUTY_BASE_URL", "http://localhost:8080"), "/")})
	api := githubClient()
	scheduler := github.Scheduler{Targets: targets, Client: api, Engine: engine}
	h[github.Tick] = scheduler.Tick
	h[github.Execute] = scheduler.Execute
	if api != nil {
		h[github.TimerEvidence] = github.EvidenceHandler(api)
	}
	if api := slackRoomAPI(); api != nil {
		h[slackroom.TimerKind] = slackroom.Handler(slackroom.Config{API: api, BaseURL: env("OPENDUTY_BASE_URL", "http://localhost:8080")})
	}
	for _, kind := range []string{checks.TimerMaintenance, schedule.RegenerateKind, github.TimerEvidence, incident.TimerEnrich, reliability.TimerKind, schedule.ReminderKind} {
		if handler := h[kind]; handler != nil {
			h[kind] = timerq.WithRenewal(handler, 10*time.Minute)
		}
	}
	return h
}

func envDuration(k string, def time.Duration) time.Duration {
	if v := os.Getenv(k); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
	}
	return def
}

// metricsAuth requires a bearer token when one is configured. The gauges hold
// no tenant data, so with no token the endpoint is open (bind it to a private
// network).
func metricsAuth(token string, next http.Handler) http.Handler {
	if token == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// githubClient is configured only when an App id and private key are given;
// without them webhooks still page, just without log evidence.
// slackRoomAPI is the Slack client for incident channels, or nil when no bot token is set or the
// instance is multi-tenant (one workspace token cannot serve several organizations).
func slackRoomAPI() slackroom.API {
	tok := os.Getenv("OPENDUTY_SLACK_BOT_TOKEN")
	if tok == "" || os.Getenv("OPENDUTY_MULTI_TENANT") == "true" {
		return nil
	}
	return &slackroom.Client{Token: tok, BaseURL: os.Getenv("OPENDUTY_SLACK_API_URL")}
}

func githubClient() *github.Client {
	id, keyPath := os.Getenv("OPENDUTY_GITHUB_APP_ID"), os.Getenv("OPENDUTY_GITHUB_APP_KEY_FILE")
	if id == "" || keyPath == "" {
		return nil
	}
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return nil
	}
	pemBytes, err := os.ReadFile(keyPath)
	if err != nil {
		return nil
	}
	key, err := github.ParseKey(pemBytes)
	if err != nil {
		return nil
	}
	return &github.Client{AppID: n, Key: key, BaseURL: os.Getenv("OPENDUTY_GITHUB_API_URL")}
}

// SystemOrgID owns system-wide timers (maintenance, rollups).
const SystemOrgID = "00000000-0000-0000-0000-000000000000"

// secretsBox builds the key used to encrypt check credentials: OPENDUTY_SECRETS_KEY
// if set, else derived from OPENDUTY_SIGNING_SECRET. With neither, credentials on
// checks are refused (never stored in the clear).
func secretsBox(log *slog.Logger) *checks.Box {
	b, err := checks.BoxFromEnv(os.Getenv("OPENDUTY_SECRETS_KEY"), os.Getenv("OPENDUTY_SIGNING_SECRET"))
	if err != nil {
		log.Error("check secrets disabled", "err", err)
		return nil
	}
	if b == nil {
		log.Warn("check credentials are disabled: set OPENDUTY_SECRETS_KEY or OPENDUTY_SIGNING_SECRET")
	}
	return b
}

// splitList splits a setting that is a list written with commas, spaces or new lines.
func splitList(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\t' })
}
