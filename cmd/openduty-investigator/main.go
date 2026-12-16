// Command openduty-investigator is the optional reference first-responder investigator. See guides/investigator.md.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/openduty/openduty/internal/investigator"
	"github.com/openduty/openduty/internal/llm"
	"github.com/openduty/openduty/internal/version"
)

func main() {
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(version.Version)
		return
	}
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func orgTokens() (map[string]string, error) {
	out := map[string]string{}
	if f := os.Getenv("OPENDUTY_INVESTIGATOR_ORG_TOKENS_FILE"); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(b, &out); err != nil {
			return nil, fmt.Errorf("%s must be a JSON object of organization id to token: %w", f, err)
		}
	}
	for _, pair := range strings.Split(os.Getenv("OPENDUTY_INVESTIGATOR_ORG_TOKENS"), ",") {
		if org, tok, ok := strings.Cut(strings.TrimSpace(pair), "="); ok && org != "" && tok != "" {
			out[org] = tok
		}
	}
	return out, nil
}

func run() error {
	secret, base := os.Getenv("OPENDUTY_INVESTIGATOR_SECRET"), os.Getenv("OPENDUTY_URL")
	if secret == "" || base == "" {
		return errors.New("OPENDUTY_INVESTIGATOR_SECRET and OPENDUTY_URL are required")
	}
	tokens, err := orgTokens()
	if err != nil {
		return err
	}
	if len(tokens) == 0 {
		return errors.New("no organization has given this investigator a token: set OPENDUTY_INVESTIGATOR_ORG_TOKENS (org-id=token,...) or OPENDUTY_INVESTIGATOR_ORG_TOKENS_FILE")
	}
	r := &investigator.Runner{Log: log.Printf, GitHubRepo: map[string]string{}}
	if u := os.Getenv("OPENDUTY_INVESTIGATOR_PROMETHEUS_URL"); u != "" {
		c, err := investigator.NewPrometheus(u, os.Getenv("OPENDUTY_INVESTIGATOR_PROMETHEUS_TOKEN"), nil)
		if err != nil {
			return fmt.Errorf("prometheus: %w", err)
		}
		r.Connectors = append(r.Connectors, c)
	}
	if u := os.Getenv("OPENDUTY_INVESTIGATOR_LOKI_URL"); u != "" {
		c, err := investigator.NewLoki(u, os.Getenv("OPENDUTY_INVESTIGATOR_LOKI_TOKEN"), nil)
		if err != nil {
			return fmt.Errorf("loki: %w", err)
		}
		r.Connectors = append(r.Connectors, c)
	}
	if os.Getenv("OPENDUTY_INVESTIGATOR_KUBE") == "true" {
		u := os.Getenv("OPENDUTY_INVESTIGATOR_KUBE_URL")
		if u == "" {
			u = "https://kubernetes.default.svc"
		}
		c, err := investigator.NewKube(u, os.Getenv("OPENDUTY_INVESTIGATOR_KUBE_TOKEN_FILE"), os.Getenv("OPENDUTY_INVESTIGATOR_KUBE_CA_FILE"))
		if err != nil {
			return fmt.Errorf("kubernetes: %w", err)
		}
		r.Connectors = append(r.Connectors, c)
	}
	if tok := os.Getenv("OPENDUTY_INVESTIGATOR_GITHUB_TOKEN"); tok != "" {
		for _, pair := range strings.Split(os.Getenv("OPENDUTY_INVESTIGATOR_GITHUB_REPOS"), ",") {
			if svc, repo, ok := strings.Cut(strings.TrimSpace(pair), "="); ok {
				r.GitHubRepo[svc] = repo
			}
		}
		c, err := investigator.NewGitHub(os.Getenv("OPENDUTY_INVESTIGATOR_GITHUB_URL"), tok, r.GitHubRepo, nil)
		if err != nil {
			return fmt.Errorf("github: %w", err)
		}
		r.Connectors = append(r.Connectors, c)
	}
	if len(r.Connectors) == 0 {
		return errors.New("no connector is configured: set at least one of OPENDUTY_INVESTIGATOR_PROMETHEUS_URL, _LOKI_URL, _KUBE=true, _GITHUB_TOKEN")
	}
	if ep, model := os.Getenv("OPENDUTY_INVESTIGATOR_LLM_ENDPOINT"), os.Getenv("OPENDUTY_INVESTIGATOR_LLM_MODEL"); ep != "" && model != "" {
		r.Model = investigator.Chat{Endpoint: ep, ModelName: model, APIKey: os.Getenv("OPENDUTY_INVESTIGATOR_LLM_API_KEY"), Tracer: llm.LangfuseFromEnv()}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	s := &investigator.Server{Secret: secret, Base: base, OrgTokens: tokens, Runner: r, Ctx: ctx}
	addr := os.Getenv("OPENDUTY_INVESTIGATOR_LISTEN")
	if addr == "" {
		addr = ":8088"
	}
	srv := &http.Server{Addr: addr, Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	log.Printf("openduty-investigator listening on %s with %d connector(s), model: %t", addr, len(r.Connectors), r.Model != nil)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
