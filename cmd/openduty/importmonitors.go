package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/openduty/openduty/internal/api"
	"github.com/openduty/openduty/internal/importer"
	"github.com/openduty/openduty/internal/tenancy"
)

const importMonitorsUsage = `usage:
  openduty import-monitors plan     SOURCE-FLAGS TARGET-FLAGS [--json]
  openduty import-monitors apply    SOURCE-FLAGS TARGET-FLAGS --plan-digest DIGEST --select all|ID,ID [--partial]
  openduty import-monitors enable   --org ID --run RUN --select ID,ID
  openduty import-monitors verify   --org ID --run RUN
  openduty import-monitors rollback --org ID --run RUN

SOURCE-FLAGS  --source uptime-kuma|uptimerobot|betterstack  --instance NAME
              --file FILE[,FILE...]       saved export or API pages (read nothing from the network), or
              --collect                   read the source API; the token comes from OPENDUTY_IMPORT_TOKEN
TARGET-FLAGS  --org ID  --service SLUG  (--agent-selector key=value[,key=value] | --all-agents)  [--accept CODE[,CODE]]

OPENDUTY_DATABASE_URL must be set. The source is only ever read.`

// runImportMonitors implements `openduty import-monitors`: bring monitors from another tool in as disabled checks,
// after a plan that writes nothing, and take them back out with a rollback that never deletes.
func runImportMonitors(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, importMonitorsUsage)
		return 2
	}
	cmd, args := args[0], args[1:]
	fs := flag.NewFlagSet("import-monitors "+cmd, flag.ContinueOnError)
	source := fs.String("source", "", "uptime-kuma | uptimerobot | betterstack")
	instance := fs.String("instance", "", "name of the source instance or account (part of the identity of every monitor)")
	files := fs.String("file", "", "comma-separated saved export or API response files")
	collect := fs.Bool("collect", false, "read the source API with the token in OPENDUTY_IMPORT_TOKEN")
	org := fs.String("org", os.Getenv("OPENDUTY_ORG_ID"), "organization ID")
	service := fs.String("service", "", "slug of the service the checks go to (use one whose policy pages no one while you validate)")
	selector := fs.String("agent-selector", "", "agent labels that run the checks, key=value[,key=value]")
	allAgents := fs.Bool("all-agents", false, "run the checks on every agent (an empty selector)")
	accept := fs.String("accept", "", "approximations to accept by name, comma-separated")
	asJSON := fs.Bool("json", false, "print the plan as JSON")
	digest := fs.String("plan-digest", "", "digest printed by the dry run this apply is for")
	sel := fs.String("select", "", "all, or source object ids to apply or enable")
	partial := fs.Bool("partial", false, "allow --select all when some items cannot be created")
	run := fs.String("run", "", "import run id")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, importMonitorsUsage)
		return 2
	}
	dbURL := os.Getenv("OPENDUTY_DATABASE_URL")
	if dbURL == "" || *org == "" {
		fmt.Fprintln(os.Stderr, "OPENDUTY_DATABASE_URL and --org (or OPENDUTY_ORG_ID) are required")
		return 2
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer pool.Close()
	srv := &api.Server{Store: tenancy.NewStore(pool)}
	fail := func(err error) int { fmt.Fprintln(os.Stderr, "error:", err); return 1 }

	switch cmd {
	case "enable":
		ids := splitList(*sel)
		if *run == "" {
			return fail(errors.New("--run is required"))
		}
		done, err := srv.EnableImported(ctx, *org, *run, ids)
		if err != nil {
			return fail(err)
		}
		fmt.Printf("enabled %d check(s): %s\n", len(done), strings.Join(done, ", "))
		fmt.Println("They now run on their agents and route to the service's escalation policy.")
		return 0
	case "rollback":
		if *run == "" {
			return fail(errors.New("--run is required"))
		}
		rep, err := srv.RollbackImport(ctx, *org, *run)
		if err != nil {
			return fail(err)
		}
		fmt.Printf("disabled %d check(s) that were still as imported: %s\n", len(rep.Disabled), strings.Join(rep.Disabled, ", "))
		if len(rep.Review) > 0 {
			fmt.Printf("REVIEW %d check(s) edited since the import (left exactly as they are): %s\n", len(rep.Review), strings.Join(rep.Review, ", "))
		}
		if len(rep.Already) > 0 {
			fmt.Printf("%d already rolled back earlier: %s\n", len(rep.Already), strings.Join(rep.Already, ", "))
		}
		fmt.Println("Nothing was deleted and the source was not touched.")
		return 0
	case "verify":
		if *run == "" {
			return fail(errors.New("--run is required"))
		}
		rows, err := srv.VerifyImport(ctx, *org, *run)
		if err != nil {
			return fail(err)
		}
		for _, r := range rows {
			fmt.Printf("%-12s %-30s source=%-10s observed=%-8s enabled=%-5v %s\n", r.Object, r.Name, r.Source, r.Observed, r.Enabled, r.Verdict)
		}
		return 0
	case "plan", "apply":
	default:
		fmt.Fprintln(os.Stderr, importMonitorsUsage)
		return 2
	}

	src, err := readSource(ctx, *source, *instance, *files, *collect)
	if err != nil {
		return fail(err)
	}
	mapping := api.ImportMapping{Service: *service, Selector: map[string]string{}, AllAgents: *allAgents}
	for _, kv := range splitList(*selector) {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return fail(fmt.Errorf("--agent-selector %q: expected key=value", kv))
		}
		mapping.Selector[k] = v
	}
	opt := importer.Options{Accept: map[string]bool{}}
	for _, code := range splitList(*accept) {
		if _, known := importer.ApproxText[code]; !known {
			return fail(fmt.Errorf("--accept %q is not an approximation code (see the plan output for the codes)", code))
		}
		opt.Accept[code] = true
	}
	plan, err := api.PlanMonitorImport(ctx, srv.Store, *org, src, mapping, opt)
	if err != nil {
		return fail(err)
	}
	if cmd == "plan" {
		if *asJSON {
			out, _ := json.MarshalIndent(plan, "", "  ")
			fmt.Println(string(out))
		} else {
			printPlan(plan)
		}
		fmt.Fprintln(os.Stderr, "dry run: nothing was written")
		if len(plan.Blockers) > 0 {
			return 1
		}
		return 0
	}
	selection := api.ImportSelection{Partial: *partial}
	if strings.EqualFold(strings.TrimSpace(*sel), "all") {
		selection.All = true
	} else {
		selection.IDs = splitList(*sel)
	}
	res, err := srv.ApplyMonitorImport(ctx, *org, src, mapping, opt, selection, *digest, "cli:import-monitors")
	if err != nil {
		return fail(err)
	}
	fmt.Printf("run %s: created %d check(s), all DISABLED: %s\n", res.ID, len(res.Created), strings.Join(res.Created, ", "))
	if len(res.Left) > 0 {
		fmt.Printf("left out %d: %s\n", len(res.Left), strings.Join(res.Left, ", "))
	}
	fmt.Printf("Next: enable a small batch with `openduty import-monitors enable --run %s --select ID,ID`, compare with `verify`, and roll back with `rollback` if needed.\n", res.ID)
	return 0
}

func readSource(ctx context.Context, provider, instance, files string, collect bool) (*importer.Source, error) {
	if provider == "" || instance == "" {
		return nil, errors.New("--source and --instance are required")
	}
	if collect == (files != "") {
		return nil, errors.New("give either --file or --collect")
	}
	if collect {
		token := os.Getenv("OPENDUTY_IMPORT_TOKEN")
		if token == "" {
			return nil, errors.New("--collect needs the source token in OPENDUTY_IMPORT_TOKEN (it is never taken from an argument)")
		}
		client := &http.Client{Timeout: 30 * time.Second}
		var src *importer.Source
		var err error
		switch provider {
		case importer.ProviderUptimeRobot:
			src, err = importer.CollectUptimeRobot(ctx, client, token, instance)
		case importer.ProviderBetterStack:
			src, err = importer.CollectBetterStack(ctx, client, token, instance)
		case importer.ProviderUptimeKuma:
			return nil, errors.New("uptime-kuma has no read API to collect from: save its backup export and use --file")
		default:
			return nil, fmt.Errorf("unknown --source %q", provider)
		}
		if err != nil {
			// Whatever was read is still reported so the operator can see what is missing; apply stays blocked.
			fmt.Fprintf(os.Stderr, "warning: the read did not finish: %v\n", err)
			if src == nil {
				return nil, err
			}
			src.Complete = false
		}
		return src, nil
	}
	var parts []*importer.Source
	for _, f := range splitList(files) {
		data, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		var s *importer.Source
		switch provider {
		case importer.ProviderUptimeKuma:
			s, err = importer.ParseUptimeKuma(data, instance)
		case importer.ProviderUptimeRobot:
			s, err = importer.ParseUptimeRobot(data, instance)
		case importer.ProviderBetterStack:
			s, err = importer.ParseBetterStack(data, instance)
		default:
			return nil, fmt.Errorf("unknown --source %q", provider)
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		parts = append(parts, s)
	}
	return importer.MergeSources(parts...)
}

func printPlan(p *api.MonitorPlan) {
	fmt.Printf("source: %s / %s (complete: %v)\n", p.Provider, p.Instance, p.Complete)
	fmt.Printf("target: service %q, escalation policy %q\n", p.Service, p.Policy)
	if len(p.Selector) > 0 {
		fmt.Printf("agents: selector %v matches %d active agent(s)\n", p.Selector, p.MatchedAgents)
	} else {
		fmt.Printf("agents: empty selector, matches every agent (%d active)\n", p.MatchedAgents)
	}
	if len(p.Accepted) > 0 {
		fmt.Printf("accepted approximations: %s\n", strings.Join(p.Accepted, ", "))
	}
	fmt.Printf("capacity: %d existing + %d new checks", p.Capacity.Existing, p.Capacity.New)
	if p.Capacity.Limit != nil {
		fmt.Printf(" (limit %d)", *p.Capacity.Limit)
	}
	fmt.Println()
	fmt.Printf("create %d, unchanged %d, conflict %d, manual %d, unsupported %d\n",
		p.Counts[api.PlanCreate], p.Counts[api.PlanUnchanged], p.Counts[api.PlanConflict], p.Counts[api.PlanManual], p.Counts[api.PlanUnsupported])
	for _, it := range p.Items {
		m := it.Monitor
		fmt.Printf("  %-11s %-12s %-30s %s\n", it.State, m.ObjectID, m.Name, m.Target)
		if m.Paused {
			fmt.Println("              paused in the source: will be created disabled and cannot be enabled by the import")
		}
		for _, r := range it.Reasons {
			fmt.Println("              -", r)
		}
		if it.Conflict != "" {
			fmt.Println("              -", it.Conflict)
		}
		if it.Check != nil {
			fmt.Printf("              -> %s check every %ds, timeout %ds %v\n", it.Check.Kind, it.Check.IntervalSeconds, it.Check.TimeoutSeconds, it.Check.Config)
		}
	}
	for _, w := range p.Warnings {
		fmt.Println("warning:", w)
	}
	for _, b := range p.Blockers {
		fmt.Println("BLOCKED:", b)
	}
	fmt.Printf("plan digest: %s\n", p.Digest)
}
