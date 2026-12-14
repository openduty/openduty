// Command openduty-agent runs checks from a vantage point and reports them to
// core. It only dials out: no listener, no database credentials.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/openduty/openduty/internal/agent"
	"github.com/openduty/openduty/internal/version"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
)

func main() {
	showVersion := flag.Bool("version", false, "print version and exit")
	server := flag.String("server", os.Getenv("OPENDUTY_SERVER"), "core address host:port for the agent protocol")
	enrol := flag.String("enrol-token", os.Getenv("OPENDUTY_ENROL_TOKEN"), "single-use enrolment token (first run only)")
	name := flag.String("name", hostname(), "agent name")
	state := flag.String("state-dir", env("OPENDUTY_STATE_DIR", "/var/lib/openduty-agent"), "directory for identity, assignments and the result buffer")
	plaintext := flag.Bool("insecure", os.Getenv("OPENDUTY_INSECURE") == "true", "connect without TLS (local development only)")
	hostedAPI := flag.String("hosted-api", os.Getenv("OPENDUTY_HOSTED_API"), "operators only: core's HTTP base URL. Runs this process as a shared hosted location serving every organization that enabled it")
	hostedToken := flag.String("hosted-token", os.Getenv("OPENDUTY_HOSTED_TOKEN"), "operators only: this location's token (the hash of it is in core's OPENDUTY_HOSTED_LOCATIONS)")
	hostedName := flag.String("hosted-location", os.Getenv("OPENDUTY_HOSTED_LOCATION"), "operators only: this location's slug, for logs")
	bufMax := flag.Int("buffer-max", 20000, "maximum buffered results before the oldest are dropped (and the gap reported)")
	flag.Parse()
	if *showVersion {
		fmt.Println(version.Version)
		return
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if *server == "" {
		fmt.Fprintln(os.Stderr, "openduty-agent: --server is required")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *hostedAPI != "" {
		if *hostedToken == "" {
			fmt.Fprintln(os.Stderr, "openduty-agent: --hosted-token is required with --hosted-api")
			os.Exit(2)
		}
		if err := runHosted(ctx, log, *server, *hostedAPI, *hostedToken, *hostedName, *state, *plaintext, *bufMax); failed(ctx, err) {
			log.Error("openduty-agent exited", "err", err)
			os.Exit(1)
		}
		return
	}
	if err := run(ctx, log, *server, *enrol, *name, *state, *plaintext, *bufMax); failed(ctx, err) {
		log.Error("openduty-agent exited", "err", err)
		os.Exit(1)
	}
}

// failed reports whether err is a real failure. Once a stop signal has arrived, whatever the agent was waiting on
// returns an error (a gRPC "canceled" status does not wrap context.Canceled), and that is a clean shutdown: exiting 1
// would make systemd mark a normal stop as a failure.
func failed(ctx context.Context, err error) bool {
	return err != nil && ctx.Err() == nil && !errors.Is(err, context.Canceled)
}

func run(ctx context.Context, log *slog.Logger, server, enrol, name, stateDir string, plaintext bool, bufMax int) error {
	creds := credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS12})
	if plaintext {
		creds = insecure.NewCredentials()
		log.Warn("connecting WITHOUT TLS; use this for local development only")
	}
	conn, err := grpc.NewClient(server, grpc.WithTransportCredentials(creds))
	if err != nil {
		return err
	}
	defer conn.Close()
	st, err := agent.LoadState(stateDir)
	if err != nil {
		return err
	}
	if st.Session == "" {
		if enrol == "" {
			return errors.New("not enrolled: pass --enrol-token (single use) on the first run")
		}
		if err := agent.Enroll(ctx, conn, st, enrol, name, version.Version); err != nil {
			return fmt.Errorf("enrol: %w", err)
		}
		log.Info("enrolled", "agent_id", st.AgentID)
	}
	buf, err := agent.OpenBuffer(stateDir, bufMax)
	if err != nil {
		return err
	}
	log.Info("openduty-agent starting", "version", version.Version, "server", server)
	return (&agent.Agent{Conn: conn, State: st, Buffer: buf, Log: log}).Run(ctx)
}

// runHosted serves one shared location: every probe is public-only, and each organization is its own agent.
func runHosted(ctx context.Context, log *slog.Logger, server, api, token, location, stateDir string, plaintext bool, bufMax int) error {
	creds := credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS12})
	if plaintext {
		creds = insecure.NewCredentials()
		log.Warn("connecting WITHOUT TLS; use this for local development only")
	}
	conn, err := grpc.NewClient(server, grpc.WithTransportCredentials(creds))
	if err != nil {
		return err
	}
	defer conn.Close()
	log.Info("openduty-agent starting as a hosted location", "version", version.Version, "server", server, "location", location)
	return (&agent.Hosted{API: strings.TrimRight(api, "/"), Token: token, Location: location, Conn: conn, Dir: stateDir,
		Version: version.Version, BufMax: bufMax, Log: log}).Run(ctx)
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func hostname() string { h, _ := os.Hostname(); return h }
