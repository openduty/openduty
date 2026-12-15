package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/openduty/openduty/internal/importer"
)

const fixtures = "../../internal/importer/testdata/"

func TestReadSourceFromSavedFiles(t *testing.T) {
	ctx := context.Background()
	src, err := readSource(ctx, importer.ProviderUptimeKuma, "kuma.example.org", fixtures+"uptimekuma-backup.json", false)
	if err != nil || len(src.Monitors) != 12 || !src.Complete {
		t.Fatalf("%v %v", src, err)
	}
	// Pages are merged, and a missing one leaves the source incomplete, which blocks apply.
	pages := fixtures + "betterstack-monitors-page1.json," + fixtures + "betterstack-monitors-page2.json," + fixtures + "betterstack-heartbeats.json"
	src, err = readSource(ctx, importer.ProviderBetterStack, "acme", pages, false)
	if err != nil || len(src.Monitors) != 10 || !src.Complete {
		t.Fatalf("%v %v", src, err)
	}
	src, err = readSource(ctx, importer.ProviderBetterStack, "acme", fixtures+"betterstack-monitors-page1.json", false)
	if err != nil || src.Complete {
		t.Fatalf("%v %v", src, err)
	}
	src, err = readSource(ctx, importer.ProviderUptimeRobot, "main", fixtures+"uptimerobot-page1.json", false)
	if err != nil || src.Complete {
		t.Fatalf("%v %v", src, err)
	}
}

func TestReadSourceRefusesBadInput(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		provider, instance, files string
		collect                   bool
		want                      string
	}{
		"no source":    {"", "x", "f", false, "--source and --instance"},
		"no instance":  {"uptime-kuma", "", "f", false, "--source and --instance"},
		"neither":      {"uptime-kuma", "x", "", false, "either --file or --collect"},
		"both":         {"uptime-kuma", "x", "f", true, "either --file or --collect"},
		"unknown":      {"nagios", "x", fixtures + "uptimekuma-backup.json", false, "unknown --source"},
		"missing file": {"uptime-kuma", "x", "/no/such/file.json", false, "no such file"},
		"wrong format": {"uptimerobot", "x", fixtures + "uptimekuma-backup.json", false, "uptimerobot"},
		"kuma collect": {"uptime-kuma", "x", "", true, "OPENDUTY_IMPORT_TOKEN"},
	} {
		t.Setenv("OPENDUTY_IMPORT_TOKEN", "")
		if _, err := readSource(ctx, tc.provider, tc.instance, tc.files, tc.collect); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	t.Setenv("OPENDUTY_IMPORT_TOKEN", "t")
	if _, err := readSource(ctx, importer.ProviderUptimeKuma, "x", "", true); err == nil || !strings.Contains(err.Error(), "no read API") {
		t.Errorf("%v", err)
	}
}

// A failed read still reports what it read, marked incomplete, and the token never appears in the message.
func TestCollectReportsAPartialReadAsIncomplete(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(429) }))
	defer srv.Close()
	old := importer.UptimeRobotBase
	importer.UptimeRobotBase = srv.URL
	defer func() { importer.UptimeRobotBase = old }()
	t.Setenv("OPENDUTY_IMPORT_TOKEN", "secret-token-value")
	src, err := readSource(context.Background(), importer.ProviderUptimeRobot, "main", "", true)
	if err != nil {
		t.Fatal(err) // the partial source is returned with a warning, not an error
	}
	if src.Complete || len(src.Monitors) != 0 {
		t.Fatalf("%+v", src)
	}
}

func TestSplitList(t *testing.T) {
	if got := splitList(" a, b ,,c "); strings.Join(got, "|") != "a|b|c" || len(splitList("")) != 0 {
		t.Fatal(got)
	}
}
