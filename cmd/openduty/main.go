// Command openduty is the core artifact: API, web UI, ingest, agent stream,
// incident engine, timer queue and schedules. Run with --role to split roles.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/openduty/openduty/internal/ackurl"
	"github.com/openduty/openduty/internal/api"
	"github.com/openduty/openduty/internal/core"
	"github.com/openduty/openduty/internal/db"
	"github.com/openduty/openduty/internal/heartbeat"
	"github.com/openduty/openduty/internal/incident"
	"github.com/openduty/openduty/internal/investigate"
	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/timerq"
	"github.com/openduty/openduty/internal/version"
)

func main() {
	role := flag.String("role", "", "comma-separated roles: api,web,timer (default: all)")
	showVersion := flag.Bool("version", false, "print version and exit")
	healthcheck := flag.Bool("healthcheck", false, "probe the local /healthz endpoint and exit 0/1 (for container healthchecks)")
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
	log.Info("openduty starting", "version", version.Version, "roles", roles.String())

	// Migrations run as the owner role, only if its URL is provided.
	if ownerURL := os.Getenv("OPENDUTY_OWNER_DATABASE_URL"); ownerURL != "" {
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
	engine := &incident.Engine{Enrich: investigate.NewEnricher([]investigate.Investigator{investigate.History{}, investigate.Related{}})}

	if id, err := store.EnsureDefaultOrg(ctx); err != nil {
		return fmt.Errorf("default org: %w", err)
	} else if id != "" {
		log.Info("default org ready", "org", id)
	}

	errc := make(chan error, 2)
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
		w := &timerq.Worker{ID: fmt.Sprintf("%s-%d", host, os.Getpid()), Store: store, ClaimPool: claimPool,
			Handlers:  handlers(engine),
			ListenURL: os.Getenv("OPENDUTY_LISTEN_DATABASE_URL"), Log: log}
		go func() { errc <- w.Run(ctx) }()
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
		apiSrv := &api.Server{Store: store, Engine: engine, Signer: ackurl.Signer{Secret: []byte(secret)}, Log: log,
			BaseURL:     env("OPENDUTY_BASE_URL", "http://localhost:8080"),
			SlackSecret: os.Getenv("OPENDUTY_SLACK_SIGNING_SECRET"), TelegramSecret: os.Getenv("OPENDUTY_TELEGRAM_WEBHOOK_SECRET")}
		mux := http.NewServeMux()
		mux.Handle("/", apiSrv.Handler())
		mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
			c, cancel := context.WithTimeout(r.Context(), 2*time.Second)
			defer cancel()
			if err := appPool.Ping(c); err != nil {
				http.Error(w, "database unreachable", http.StatusServiceUnavailable)
				return
			}
			fmt.Fprintln(w, "ok")
		})
		srv := &http.Server{Addr: listen, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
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
func handlers(engine *incident.Engine) map[string]timerq.Handler {
	h := engine.Handlers()
	h[heartbeat.TimerKind] = heartbeat.Handler(engine)
	h[investigate.TimerEvidenceExpiry] = investigate.ExpireHandler
	return h
}
