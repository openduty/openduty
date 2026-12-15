package importer

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

func kumaFixture(t *testing.T) *Source {
	t.Helper()
	data, err := os.ReadFile("testdata/uptimekuma-backup.json")
	if err != nil {
		t.Fatal(err)
	}
	src, err := ParseUptimeKuma(data, "kuma.example.org")
	if err != nil {
		t.Fatal(err)
	}
	return src
}

func byID(src *Source, id string) Monitor {
	for _, m := range src.Monitors {
		if m.ObjectID == id {
			return m
		}
	}
	return Monitor{}
}

func TestKumaBackupIsNormalized(t *testing.T) {
	src := kumaFixture(t)
	if src.Provider != ProviderUptimeKuma || src.Instance != "kuma.example.org" || !src.Complete {
		t.Fatalf("%+v", src)
	}
	// 13 objects, one of which (id 1) is a group: a folder, not a monitor.
	if len(src.Monitors) != 12 || byID(src, "1").ObjectID != "" {
		t.Fatalf("%d monitors", len(src.Monitors))
	}
	shop := byID(src, "2")
	if shop.Kind != "http" || shop.Target != "https://shop.example.com/" || shop.Interval != time.Minute || shop.Timeout != 48*time.Second ||
		shop.Team != "Production" || shop.Paused || len(shop.Statuses) != 1 || shop.Statuses[0] != (StatusRange{200, 299}) || shop.Redirects == nil || *shop.Redirects != 10 {
		t.Fatalf("%+v", shop)
	}
	if m := byID(src, "3"); m.Retries != 3 || *m.Redirects != 0 || len(m.Statuses) != 2 {
		t.Fatalf("%+v", m)
	}
	if m := byID(src, "4"); m.Keyword != "All systems operational" || m.KeywordNot {
		t.Fatalf("%+v", m)
	}
	if m := byID(src, "5"); !m.KeywordNot || m.Team != "" {
		t.Fatalf("%+v", m)
	}
	if m := byID(src, "6"); m.Kind != "tcp" || m.Target != "db.example.com:5432" {
		t.Fatalf("%+v", m)
	}
	if m := byID(src, "7"); !m.Paused {
		t.Fatalf("%+v", m)
	}
	if m := byID(src, "10"); m.Kind != "ping" {
		t.Fatalf("%+v", m)
	}
}

func TestKumaPlanSaysWhatEachMonitorBecomes(t *testing.T) {
	src := kumaFixture(t)
	accept := Options{Accept: map[string]bool{ApproxStatus2xx: true, ApproxRetries: true}}
	want := map[string]string{
		"2":  StatusCreate,      // 200-299 accepted by name
		"3":  StatusCreate,      // explicit codes, retries accepted
		"4":  StatusCreate,      // keyword, 200-399
		"5":  StatusCreate,      // keyword must be absent
		"6":  StatusCreate,      // tcp
		"7":  StatusCreate,      // paused: created, always disabled by apply
		"8":  StatusManual,      // credentials
		"9":  StatusManual,      // POST with a body
		"10": StatusUnsupported, // ping
		"11": StatusManual,      // push heartbeat: always by hand
		"12": StatusManual,      // upside down
		"13": StatusManual,      // 5 s interval
	}
	for id, status := range want {
		it := Classify(byID(src, id), accept)
		if it.Status != status {
			t.Errorf("monitor %s (%s): %s want %s: %v", id, it.Monitor.Name, it.Status, status, it.Reasons)
		}
	}
	// Without accepting anything, the 200-299 default and the retries are not imported quietly.
	if it := Classify(byID(src, "2"), Options{}); it.Status != StatusManual {
		t.Fatalf("%+v", it)
	}
	if it := Classify(byID(src, "3"), Options{}); it.Status != StatusManual || it.Approximations[0] != ApproxRetries {
		t.Fatalf("%+v", it)
	}
	// No-redirect monitors keep that setting; an explicit list is exact.
	it := Classify(byID(src, "3"), accept)
	if it.Check.Config["follow_redirects"] != false || len(it.Check.Config["expect_status"].([]any)) != 2 {
		t.Fatalf("%+v", it.Check)
	}
}

// Nothing from the source that could be a secret appears in what the importer keeps or shows.
func TestKumaSecretsNeverReachTheModelOrThePlan(t *testing.T) {
	src := kumaFixture(t)
	all := []Options{{}, {Accept: map[string]bool{ApproxStatus2xx: true, ApproxRetries: true, ApproxPrivateTarget: true}}}
	for _, opt := range all {
		var plan []string
		for _, m := range src.Monitors {
			it := Classify(m, opt)
			it.Monitor.Target = it.Monitor.Redacted()
			b, _ := json.Marshal(it)
			plan = append(plan, string(b))
		}
		out := strings.Join(plan, "\n")
		for _, secret := range []string{"hunter2", "s3cr3t-key", "pa55word", "Bearer abc.def.ghi", "SECRETPUSHTOKEN", "hooks.example.invalid"} {
			if strings.Contains(out, secret) {
				t.Errorf("the plan contains %q", secret)
			}
		}
	}
	raw, _ := json.Marshal(src)
	if strings.Contains(string(raw), "hunter2") || strings.Contains(string(raw), "s3cr3t-key") {
		t.Error("the serialized model carries the URL credentials")
	}
	// The parsed model holds the URL as given (Classify refuses to create a check from it), but never a header,
	// body, password or token.
	for _, secret := range []string{"pa55word", "Bearer abc.def.ghi", "SECRETPUSHTOKEN", "hooks.example.invalid", "svc"} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("the model contains %q", secret)
		}
	}
}

func TestKumaInputErrorsAreSpecific(t *testing.T) {
	good := `{"monitorList":[{"id":1,"name":"a","type":"http","url":"https://a.example.com/","interval":60}]}`
	if _, err := ParseUptimeKuma([]byte(good), ""); err == nil || !strings.Contains(err.Error(), "instance") {
		t.Fatalf("%v", err)
	}
	for body, want := range map[string]string{
		`not json`:                       "not a JSON backup",
		`{}`:                             "no monitorList",
		`{"monitorList":"x"}`:            "neither a list nor an object",
		`{"monitorList":[{"name":"a"}]}`: "no id",
		`{"monitorList":[5]}`:            "unreadable",
	} {
		if _, err := ParseUptimeKuma([]byte(body), "k"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", body, err)
		}
	}
	// The live event keys monitors by id.
	src, err := ParseUptimeKuma([]byte(`{"monitorList":{"5":{"id":5,"name":"a","type":"http","url":"https://a.example.com/","interval":"60","active":true}}}`), "k")
	if err != nil || len(src.Monitors) != 1 || src.Monitors[0].Interval != time.Minute || src.Monitors[0].Paused {
		t.Fatalf("%+v %v", src, err)
	}
}

func FuzzParseUptimeKuma(f *testing.F) {
	data, _ := os.ReadFile("testdata/uptimekuma-backup.json")
	f.Add(data)
	f.Add([]byte(`{"monitorList":[]}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		src, err := ParseUptimeKuma(b, "k")
		if err != nil {
			return
		}
		for _, m := range src.Monitors {
			_ = Classify(m, Options{})
		}
	})
}

// A backup captured from a real Uptime Kuma 1.23.17 (fake monitors and secrets, sanitized, every field name and type
// as the server sent it). Real defaults matter: every monitor, of every type, carries accepted_statuscodes
// ["200-299"], and active/upsideDown are booleans.
func TestRealKumaBackupParsesAndPlansHonestly(t *testing.T) {
	data, err := os.ReadFile("testdata/uptimekuma-real-monitorlist.json")
	if err != nil {
		t.Fatal(err)
	}
	src, err := ParseUptimeKuma(data, "real.example.org")
	if err != nil {
		t.Fatal(err)
	}
	if !src.Complete || len(src.Monitors) < 12 {
		t.Fatalf("%d monitors", len(src.Monitors))
	}
	counts := map[string]int{}
	for _, m := range src.Monitors {
		it := Classify(m, Options{})
		counts[it.Status]++
		if it.Status == StatusCreate && m.Kind == "http" {
			t.Errorf("a default 200-299 http monitor %q was created without accepting the approximation", m.Name)
		}
		b, _ := json.Marshal(it)
		for _, secret := range []string{"hunter2", "REDACTED-basic_auth_pass", "REDACTED-pushToken"} {
			if strings.Contains(string(b), secret) {
				t.Errorf("%q: plan contains %s", m.Name, secret)
			}
		}
	}
	if counts[StatusCreate] == 0 || counts[StatusManual] == 0 || counts[StatusUnsupported] == 0 {
		t.Fatalf("%v", counts)
	}
	// With the status approximation accepted, plain real http monitors can be created.
	created := 0
	for _, m := range src.Monitors {
		if m.Kind == "http" && !m.HasAuth && !m.HasHeaders && !m.HasBody && len(m.Unsupported) == 0 && m.Retries == 0 && m.Redirects != nil {
			if it := Classify(m, Options{Accept: map[string]bool{ApproxStatus2xx: true}}); it.Status == StatusCreate {
				created++
			}
		}
	}
	if created == 0 {
		t.Fatal("no real http monitor could be imported even with the approximation accepted")
	}
}
