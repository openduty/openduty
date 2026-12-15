package api

import (
	"strings"
	"testing"
)

const sampleChecks = `checks:
  - name: echo
    service: web
    kind: udp
    target: example.org:7
    config: {payload: ping, expect: ping}
  - name: homepage
    service: web
    kind: http
    target: https://example.org
    config: {expect_status: [200]}
`

func TestReadChecksStrict(t *testing.T) {
	for _, s := range []string{"checks: []", sampleChecks + "---\n{}", sampleChecks + "    typo: true", strings.Replace(sampleChecks, "homepage", "echo", 1), sampleChecks + "    secrets: {bearer_token: test}"} {
		if _, err := readConfig(strings.NewReader(s)); err == nil {
			t.Errorf("accepted %s", s)
		}
	}
	list, err := readConfig(strings.NewReader(sampleChecks))
	if err != nil || list.Checks[0].Name != "echo" {
		t.Fatal(list, err)
	}
}

func TestApplyConfig(t *testing.T) {
	e := newEnv(t)
	apply := func(doc string, dry bool, want string) {
		t.Helper()
		changes, err := ApplyConfig(t.Context(), e.store, e.org, strings.NewReader(doc), dry)
		if err != nil || strings.Join(changes, ",") != want {
			t.Fatal(changes, err)
		}
	}
	apply(sampleChecks, true, "create echo,create homepage")
	apply(sampleChecks, false, "create echo,create homepage")
	apply(sampleChecks, false, "unchanged echo,unchanged homepage")
	changed := strings.Replace(sampleChecks, "example.org:7", "example.org:8", 1)
	if _, err := ApplyConfig(t.Context(), e.store, e.org, strings.NewReader(changed+"    timeout_seconds: 100\n"), false); err == nil {
		t.Fatal("invalid timeout accepted")
	}
	apply(changed, false, "update echo,unchanged homepage")
	if n := e.count("SELECT count(*) FROM check_def WHERE org_id=$1 AND version=2 AND target='example.org:8'", e.org); n != 1 {
		t.Fatal(n)
	}
}

func TestApplyPolicyAndService(t *testing.T) {
	e := newEnv(t)
	doc := `escalation_policies:
  - name: primary
    steps:
      - target_kind: user
        target_id: ` + e.user + `
services:
  - name: Jobs
    slug: jobs
    policy: primary
checks:
  - name: broker
    service: jobs
    kind: mqtt
    target: broker.local:8883
    config: {tls: true}
`
	for _, want := range []string{"create policy primary,create service jobs,create broker", "unchanged policy primary,unchanged service jobs,unchanged broker", "update policy primary,update service jobs,unchanged broker"} {
		if strings.HasPrefix(want, "update") {
			doc = strings.Replace(doc, "steps:", "repeat_count: 2\n    steps:", 1)
			doc = strings.Replace(doc, "Jobs", "Queue", 1)
		}
		got, err := ApplyConfig(t.Context(), e.store, e.org, strings.NewReader(doc), false)
		if err != nil || strings.Join(got, ",") != want {
			t.Fatal(got, err)
		}
	}
}
