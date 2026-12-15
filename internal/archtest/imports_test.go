// Package archtest enforces artifact and package boundaries as a test, since
// internal/ boundaries inside one module are otherwise only convention.
package archtest

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
)

const mod = "github.com/openduty/openduty/"

type pkg struct {
	ImportPath string
	Deps       []string
}

func listPackages(t *testing.T) map[string]pkg {
	t.Helper()
	// go test runs in the package directory; list from the module root.
	cmd := exec.Command("go", "list", "-json", "./...")
	cmd.Dir = "../.."
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	pkgs := map[string]pkg{}
	dec := json.NewDecoder(strings.NewReader(string(out)))
	for dec.More() {
		var p pkg
		if err := dec.Decode(&p); err != nil {
			t.Fatal(err)
		}
		pkgs[strings.TrimPrefix(p.ImportPath, mod)] = p
	}
	return pkgs
}

// rule: packages matching `from` (prefix) must not transitively depend on any
// import path matching a `forbid` prefix (module-relative or external).
type rule struct {
	why    string
	from   string
	forbid []string
}

var rules = []rule{
	{
		why:    "regional checks cannot access customer state or send pages",
		from:   "cmd/openduty-probe",
		forbid: []string{"internal/api", "internal/db", "internal/incident", "internal/tenancy", "internal/notify", "internal/schedule", "github.com/jackc/pgx", "database/sql"},
	},
	{
		why:    "check and notify must not reach into incident internals; use interfaces in internal/core",
		from:   "internal/check",
		forbid: []string{"internal/incident"},
	},
	{
		why:    "check and notify must not reach into incident internals; use interfaces in internal/core",
		from:   "internal/notify",
		forbid: []string{"internal/incident"},
	},
	{
		why:  "the agent must never be able to reach Postgres or the tenant/incident/notify internals",
		from: "cmd/openduty-agent",
		forbid: []string{
			"github.com/jackc/pgx", "database/sql", "github.com/lib/pq",
			"internal/incident", "internal/notify", "internal/tenancy", "internal/schedule",
		},
	},
	{
		// The plain HTTP/SMTP adapters in internal/notify are allowed in core
		// (the watchdog's direct-notification path needs them). Anything that
		// pulls in a vendor SDK lives under internal/notify/vendor.
		why:  "core must not link vendor SDKs (they live under internal/notify/vendor, openduty-notify only)",
		from: "cmd/openduty",
		forbid: []string{"internal/notify/vendor", "github.com/twilio", "github.com/slack-go",
			"github.com/go-telegram-bot-api", "github.com/sideshow/apns2", "firebase.google.com"},
	},
	{
		why:    "the agent must never link notification adapters",
		from:   "cmd/openduty-agent",
		forbid: []string{"internal/notify", "internal/api"},
	},
	{
		// There is no agent auto-update, and no way to push code to an agent: it
		// can neither spawn processes nor load plugins, so a compromised core
		// cannot turn the fleet into a remote-execution channel.
		why:    "the agent must not be able to run other programs or load code (no auto-update, no plugins)",
		from:   "cmd/openduty-agent",
		forbid: []string{"os/exec", "plugin", "debug/elf", "internal/relay", "internal/twilio"},
	},
	{
		// The browser runner starts a browser, the most exposed program OpenDuty ever runs. It is a client of the
		// public API only: no database, no tenant, incident or notification code, so a compromised page cannot
		// reach any of it, and core never links a browser driver.
		why:  "the browser runner must stay an API client: no database, tenancy, incident, notify or API server code",
		from: "cmd/openduty-browser",
		forbid: []string{"github.com/jackc/pgx", "database/sql", "internal/incident", "internal/notify", "internal/tenancy",
			"internal/schedule", "internal/api", "internal/agentsrv", "internal/checks"},
	},
	{
		// The stdio shim only forwards lines to the server's HTTP endpoint.
		why:    "the MCP stdio shim must stay a plain HTTP forwarder: no database, tenancy, incident, notify or API server code",
		from:   "cmd/openduty-mcp",
		forbid: []string{"github.com/jackc/pgx", "database/sql", "internal/incident", "internal/notify", "internal/tenancy", "internal/schedule", "internal/api", "os/exec"},
	},
	{
		// The plugin runner starts programs written by other people. It is an API client with no database, tenant,
		// incident or notification code, and neither core nor the standard agent can link it: the agent must never
		// run external code.
		why:  "the plugin runner must stay an API client: no database, tenancy, incident, notify or API server code",
		from: "cmd/openduty-plugins",
		forbid: []string{"github.com/jackc/pgx", "database/sql", "internal/incident", "internal/notify", "internal/tenancy",
			"internal/schedule", "internal/api", "internal/agentsrv", "internal/checks", "internal/browserrun"},
	},
	{
		// The investigator reads from metrics, cluster and log systems with read-only credentials, and may call a
		// model. It is an API client of OpenDuty with no database, tenant, incident or notification code, starts no
		// programs, and nothing else links it.
		why:  "the investigator must stay an API client: no database, tenancy, incident, notify or API server code, and it starts no programs",
		from: "cmd/openduty-investigator",
		forbid: []string{"github.com/jackc/pgx", "database/sql", "internal/incident", "internal/notify", "internal/tenancy", "internal/schedule",
			"internal/api", "internal/agentsrv", "internal/checks", "internal/browserrun", "internal/pluginrun", "os/exec", "plugin"},
	},
	{
		why:    "core and the agent must never link the investigator's connectors or model client",
		from:   "cmd/openduty",
		forbid: []string{"internal/investigator"},
	},
	{
		why:    "the agent must never link the investigator",
		from:   "cmd/openduty-agent",
		forbid: []string{"internal/investigator"},
	},
	{
		why:    "core, the agent and the notify worker must not link the plugin runner or the program-starting code in it",
		from:   "cmd/openduty",
		forbid: []string{"internal/pluginrun"},
	},
	{
		why:    "the agent must never run other people's programs",
		from:   "cmd/openduty-agent",
		forbid: []string{"internal/pluginrun", "internal/extreport"},
	},
	{
		why:    "core and the standard agent must not link the browser runner",
		from:   "cmd/openduty",
		forbid: []string{"internal/browserrun", "github.com/gorilla/websocket"},
	},
	{
		why:    "core and the standard agent must not link the browser runner",
		from:   "cmd/openduty-agent",
		forbid: []string{"internal/browserrun", "github.com/gorilla/websocket"},
	},
	{
		why:    "notify must not link the DNS/check stack or the incident engine",
		from:   "cmd/openduty-notify",
		forbid: []string{"internal/check", "internal/incident", "github.com/miekg/dns"},
	},
}

func matches(importPath, prefix string) bool {
	p := strings.TrimPrefix(importPath, mod)
	return p == prefix || strings.HasPrefix(p, prefix+"/")
}

func TestImportBoundaries(t *testing.T) {
	pkgs := listPackages(t)
	if _, ok := pkgs["cmd/openduty-agent"]; !ok {
		t.Fatalf("package listing is incomplete (got %d packages); rules would pass vacuously", len(pkgs))
	}
	for _, r := range rules {
		for name, p := range pkgs {
			if !matches(name, r.from) {
				continue
			}
			for _, dep := range p.Deps {
				for _, f := range r.forbid {
					if matches(dep, f) {
						t.Errorf("%s imports %s: %s", name, dep, r.why)
					}
				}
			}
		}
	}
}

// OpenDuty makes no outbound calls the operator did not configure: no
// analytics or crash-reporting SDKs may be linked into any binary.
func TestNoTelemetryDependencies(t *testing.T) {
	cmd := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}}", "./cmd/...")
	cmd.Dir = "../.."
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	deps := string(out)
	if !strings.Contains(deps, "github.com/openduty/openduty/internal/") {
		t.Fatal("vacuous: dependency listing is missing our own packages")
	}
	for _, bad := range []string{"sentry", "segment.io", "posthog", "mixpanel", "amplitude", "datadog", "newrelic",
		"bugsnag", "rollbar", "honeycomb", "opentelemetry", "google-analytics", "plausible"} {
		for _, line := range strings.Split(deps, "\n") {
			// These generated wire types decode inbound exports. Keep the
			// SDK, exporters and all other telemetry packages forbidden.
			switch line {
			case "go.opentelemetry.io/proto/otlp/common/v1",
				"go.opentelemetry.io/proto/otlp/resource/v1",
				"go.opentelemetry.io/proto/otlp/trace/v1",
				"go.opentelemetry.io/proto/otlp/metrics/v1",
				"go.opentelemetry.io/proto/otlp/collector/trace/v1",
				"go.opentelemetry.io/proto/otlp/collector/metrics/v1":
				continue
			}
			if strings.Contains(strings.ToLower(line), bad) {
				t.Errorf("telemetry-capable dependency linked: %s", line)
			}
		}
	}
}
