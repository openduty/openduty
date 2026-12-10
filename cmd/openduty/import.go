package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/openduty/openduty/internal/api"
	"github.com/openduty/openduty/internal/importer"
	"github.com/openduty/openduty/internal/tenancy"
)

// runImport implements `openduty import`. It never touches the source system:
// it reads a bundle of that system's API responses from a file.
func runImport(args []string) int {
	fs := flag.NewFlagSet("import", flag.ContinueOnError)
	source := fs.String("source", "", "grafana-oncall | opsgenie")
	file := fs.String("file", "", "bundle JSON file")
	org := fs.String("org", "", "target organization id (required unless --dry-run)")
	dry := fs.Bool("dry-run", false, "parse and diff only; write nothing")
	days := fs.Int("diff-days", 14, "days of on-call to compare against the source")
	requireClean := fs.Bool("require-clean-diff", false, "refuse to apply if the on-call diff is not empty")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *source == "" || *file == "" {
		fmt.Fprintln(os.Stderr, "usage: openduty import --source grafana-oncall|opsgenie --file bundle.json [--org ID] [--dry-run]")
		return 2
	}
	data, err := os.ReadFile(*file)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	var m *importer.Model
	switch *source {
	case "grafana-oncall", "grafana":
		m, err = importer.ParseGrafanaOnCall(data)
	case "opsgenie":
		m, err = importer.ParseOpsgenie(data)
	default:
		fmt.Fprintln(os.Stderr, "unknown --source")
		return 2
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Printf("parsed: %d users, %d schedules, %d escalation policies, %d services\n", len(m.Users), len(m.Schedules), len(m.Policies), len(m.Services))
	for _, w := range m.Warnings {
		fmt.Println("warning:", w)
	}
	mm, err := importer.Diff(m, time.Now(), *days, 15*time.Minute)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if len(mm) == 0 {
		fmt.Printf("on-call diff (%d days): identical to the source\n", *days)
	} else {
		fmt.Printf("on-call diff (%d days): %d differing stretch(es)\n", *days, len(mm))
		for i, x := range mm {
			if i == 20 {
				fmt.Printf("  ... and %d more\n", len(mm)-20)
				break
			}
			fmt.Printf("  %s  %s -> %s  source=%q openduty=%q\n", x.Schedule, x.Start.UTC().Format("2006-01-02 15:04"), x.End.UTC().Format("15:04"), x.Source, x.Ours)
		}
	}
	if *dry {
		fmt.Println("dry run: nothing was written")
		return 0
	}
	if *requireClean && len(mm) > 0 {
		fmt.Fprintln(os.Stderr, "refusing to import: on-call differs from the source (omit --require-clean-diff to import anyway)")
		return 1
	}
	if *org == "" || os.Getenv("OPENDUTY_DATABASE_URL") == "" {
		fmt.Fprintln(os.Stderr, "--org and OPENDUTY_DATABASE_URL are required to apply")
		return 2
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, os.Getenv("OPENDUTY_DATABASE_URL"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer pool.Close()
	sum, err := importer.Apply(ctx, tenancy.NewStore(pool), *org, m, api.MintServiceToken)
	if err != nil {
		fmt.Fprintln(os.Stderr, "import failed (nothing in the failed step was kept):", err)
		return 1
	}
	fmt.Printf("imported: %d users created (%d existing), %d schedules, %d policies, %d services\n",
		sum.UsersCreated, sum.UsersExisting, sum.Schedules, sum.Policies, sum.Services)
	for _, s := range sum.Skipped {
		fmt.Println("skipped:", s)
	}
	for name, tok := range sum.IngestTokens {
		fmt.Printf("ingest token for %q (shown once): %s\n", name, tok)
	}
	return 0
}
