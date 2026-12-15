package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/openduty/openduty/internal/api"
	"github.com/openduty/openduty/internal/tenancy"
)

func runApply(args []string) int {
	fs := flag.NewFlagSet("apply", flag.ContinueOnError)
	file := fs.String("f", "", "YAML configuration file")
	org := fs.String("org", os.Getenv("OPENDUTY_ORG_ID"), "organization ID")
	dry := fs.Bool("dry-run", false, "show changes and roll back")
	url := os.Getenv("OPENDUTY_DATABASE_URL")
	if fs.Parse(args) != nil || fs.NArg() != 0 || *file == "" || *org == "" || url == "" {
		fmt.Fprintln(os.Stderr, "usage: OPENDUTY_DATABASE_URL=... openduty apply -f checks.yaml --org ID [--dry-run]")
		return 2
	}
	f, err := os.Open(*file)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer f.Close()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer pool.Close()
	changes, err := api.ApplyConfig(ctx, tenancy.NewStore(pool), *org, f, *dry)
	if err != nil {
		fmt.Fprintln(os.Stderr, "apply failed:", err)
		return 1
	}
	if *dry {
		fmt.Println("Dry run (rolled back)")
	}
	for _, line := range changes {
		fmt.Println(line)
	}
	return 0
}
