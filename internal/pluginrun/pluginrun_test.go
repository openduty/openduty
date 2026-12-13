package pluginrun

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// plugin writes an executable shell script into a fresh plugin directory and returns the directory.
func plugin(t *testing.T, name, body string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func chk(args ...string) *Check { return &Check{Run: args} }

func TestExitCodesFollowTheNagiosContract(t *testing.T) {
	for _, c := range []struct {
		code   string
		status string
		msg    string
	}{
		{"0", "ok", "DISK OK"},
		{"1", "warning", "DISK WARNING"},
		{"2", "critical", "DISK CRITICAL"},
		{"3", "critical", "unknown (exit 3) DISK UNKNOWN"},
		{"127", "critical", "unknown (exit 127) DISK UNKNOWN"},
	} {
		dir := plugin(t, "p", `echo "DISK `+strings.ToUpper(map[string]string{"0": "ok", "1": "warning", "2": "critical", "3": "unknown", "127": "unknown"}[c.code])+`"; exit `+c.code)
		r := Exec(context.Background(), dir, chk("p"))
		if r.Status != c.status || r.Message != c.msg || r.ExitCode != atoi(c.code) {
			t.Errorf("exit %s: %+v", c.code, r)
		}
	}
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		n = n*10 + int(c-'0')
	}
	return n
}

func TestOnlyTheFirstLineIsTheMessageAndPerformanceDataIsKeptApart(t *testing.T) {
	dir := plugin(t, "p", `printf 'DISK OK - 41%% used | /=41%%;80;90;0;100 inodes=12\nlong text that is not the message\nmore\n'`)
	r := Exec(context.Background(), dir, chk("p"))
	if r.Message != "DISK OK - 41% used" || r.PerfData != "/=41%;80;90;0;100 inodes=12" || r.Status != "ok" {
		t.Fatalf("%+v", r)
	}
	p := r.Payload()
	d := p["details"].(map[string]any)
	if p["message"] != "DISK OK - 41% used" || d["perfdata"] != "/=41%;80;90;0;100 inodes=12" || d["exit_code"] != 0 {
		t.Fatalf("%v", p)
	}
	if _, has := (Result{Status: "ok"}).Payload()["details"].(map[string]any)["perfdata"]; has {
		t.Fatal("no perfdata key without perfdata")
	}
}

func TestAMessageIsCutAtFiveHundredCharactersNotBytes(t *testing.T) {
	dir := plugin(t, "p", `i=0; while [ $i -lt 700 ]; do printf 'é'; i=$((i+1)); done; echo`)
	r := Exec(context.Background(), dir, chk("p"))
	if n := len([]rune(r.Message)); n != MaxMessage {
		t.Fatalf("%d characters", n)
	}
	if !strings.HasPrefix(r.Message, "éé") {
		t.Fatal("a multi-byte character was split")
	}
}

func TestControlCharactersAreRemovedFromTheMessage(t *testing.T) {
	dir := plugin(t, "p", `printf 'OK \033[31mred\033[0m\ttab \001 end\n'`)
	r := Exec(context.Background(), dir, chk("p"))
	if strings.ContainsAny(r.Message, "\x1b\x01") || !strings.Contains(r.Message, "red") {
		t.Fatalf("%q", r.Message)
	}
}

func TestOutputIsCappedWithoutBlockingThePlugin(t *testing.T) {
	// 5 MB of output: the plugin must still finish, quickly, and only the first 64 KiB is ever held.
	dir := plugin(t, "p", `i=0; while [ $i -lt 5000 ]; do printf '%01023d\n' 7; i=$((i+1)); done; exit 1`)
	start := time.Now()
	r := Exec(context.Background(), dir, chk("p"))
	if time.Since(start) > 10*time.Second || r.Status != "warning" {
		t.Fatalf("%+v after %s", r, time.Since(start))
	}
	cb := &cappedBuffer{max: 10}
	n, err := cb.Write([]byte(strings.Repeat("a", 100)))
	if n != 100 || err != nil || cb.buf.Len() != 10 {
		t.Fatalf("a capped buffer swallows the rest and says it wrote it all: %d %v %d", n, err, cb.buf.Len())
	}
}

func TestATimeoutStopsThePluginAndItsChildren(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "child-alive")
	// The plugin starts a helper that would write a file after two seconds, then waits.
	dir := plugin(t, "p", `(sleep 2; echo alive > `+marker+`) &
sleep 30`)
	k := chk("p")
	k.Timeout = "1s"
	start := time.Now()
	r := Exec(context.Background(), dir, k)
	if r.Status != "critical" || !strings.Contains(r.Message, "timed out after 1s") || time.Since(start) > 8*time.Second {
		t.Fatalf("%+v after %s", r, time.Since(start))
	}
	time.Sleep(2500 * time.Millisecond)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the helper outlived the plugin: the whole process group must be stopped")
	}
}

func TestAPluginThatLeavesAHelperHoldingItsOutputDoesNotHangTheRunner(t *testing.T) {
	dir := plugin(t, "p", `sleep 20 &
echo "OK started a helper"`)
	start := time.Now()
	r := Exec(context.Background(), dir, chk("p"))
	if r.Status != "ok" || time.Since(start) > 10*time.Second {
		t.Fatalf("%+v after %s", r, time.Since(start))
	}
}

func TestThePluginGetsAnEmptyEnvironmentExceptWhatTheConfigLists(t *testing.T) {
	t.Setenv("ODP_SECRET_FROM_RUNNER", "leak-me")
	t.Setenv("ODP_ALLOWED", "from-runner")
	dir := plugin(t, "p", `echo "HOME=[$HOME] USER=[$USER] SECRET=[$ODP_SECRET_FROM_RUNNER] ALLOWED=[$ODP_ALLOWED] LITERAL=[$ODP_LIT] TOKEN=[$ODB_TEST_TOKEN]"`)
	t.Setenv("ODB_TEST_TOKEN", "result-token")
	k := chk("p")
	k.Env = map[string]string{"ODP_LIT": "fixed"}
	k.EnvFrom = []string{"ODP_ALLOWED"}
	r := Exec(context.Background(), dir, k)
	want := "HOME=[] USER=[] SECRET=[] ALLOWED=[from-runner] LITERAL=[fixed] TOKEN=[]"
	if r.Message != want {
		t.Fatalf("%q, want %q", r.Message, want)
	}
}

func TestArgumentsAreNeverInterpretedByAShell(t *testing.T) {
	out := filepath.Join(t.TempDir(), "pwned")
	dir := plugin(t, "p", `printf 'got:%s#%s#%s\n' "$1" "$2" "$#"`)
	r := Exec(context.Background(), dir, chk("p", "; touch "+out, "$(touch "+out+")"))
	if !strings.HasPrefix(r.Message, "got:; touch ") || !strings.HasSuffix(r.Message, "#2") || !strings.Contains(r.Message, "#$(touch ") {
		t.Fatalf("%q", r.Message)
	}
	if _, err := os.Stat(out); err == nil {
		t.Fatal("a shell ran an argument")
	}
}

func TestThePluginSeesNoInput(t *testing.T) {
	dir := plugin(t, "p", `if read x; then echo "OK read [$x]"; else echo "OK end of input"; fi`)
	if r := Exec(context.Background(), dir, chk("p")); r.Message != "OK end of input" {
		t.Fatalf("%q", r.Message)
	}
}

func TestOnlyPlainFilesInsideThePluginDirectoryMayRun(t *testing.T) {
	dir := plugin(t, "good", `echo OK`)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "evil"), []byte("#!/bin/sh\necho EVIL\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.Symlink(filepath.Join(outside, "evil"), filepath.Join(dir, "link-out"))) // leaves the directory
	must(os.Symlink("good", filepath.Join(dir, "link-in")))                          // stays inside
	must(os.Symlink(outside, filepath.Join(dir, "dir-link")))                        // a directory elsewhere
	must(os.Mkdir(filepath.Join(dir, "sub"), 0o755))                                 //
	must(os.WriteFile(filepath.Join(dir, "sub", "nested"), []byte("#!/bin/sh\necho NESTED\n"), 0o755))
	must(os.WriteFile(filepath.Join(dir, "data"), []byte("not a program"), 0o644)) // not executable

	for _, name := range []string{"../evil", "/bin/sh", "/bin/ls", "sub/nested", "dir-link/evil", "..", ".", "", "-rf", "a\\b", "good\x00x", "link-out", "sub", "data", "missing"} {
		r := Exec(context.Background(), dir, chk(name))
		if r.Status != "critical" || !strings.HasPrefix(r.Message, "plugin cannot run:") || r.ExitCode != -1 {
			t.Errorf("%q ran or did not fail clearly: %+v", name, r)
		}
		if strings.Contains(r.Message, "EVIL") || strings.Contains(r.Message, "NESTED") {
			t.Errorf("%q executed", name)
		}
	}
	if r := Exec(context.Background(), dir, chk("link-in")); r.Status != "ok" {
		t.Fatalf("a link that stays inside the directory is fine: %+v", r)
	}
	// A file replaced by a link after the config was read is still caught, because every run resolves again.
	must(os.Remove(filepath.Join(dir, "good")))
	must(os.Symlink(filepath.Join(outside, "evil"), filepath.Join(dir, "good")))
	if r := Exec(context.Background(), dir, chk("good")); r.Status != "critical" || strings.Contains(r.Message, "EVIL") {
		t.Fatalf("%+v", r)
	}
	// The error does not reveal paths outside what the operator configured.
	if r := Exec(context.Background(), dir, chk("missing")); strings.Contains(r.Message, dir) {
		t.Fatalf("the message names a filesystem path: %q", r.Message)
	}
}

func TestAPluginThatCannotStartOrPrintsNothingIsStillReported(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "bad"), []byte("#!/nonexistent/interpreter\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if r := Exec(context.Background(), dir, chk("bad")); r.Status != "critical" || !strings.Contains(r.Message, "could not be started") {
		t.Fatalf("%+v", r)
	}
	quiet := plugin(t, "q", `exit 0`)
	if r := Exec(context.Background(), quiet, chk("q")); r.Status != "ok" || !strings.Contains(r.Message, "printed nothing") {
		t.Fatalf("%+v", r)
	}
	killed := plugin(t, "k", `kill -9 $$`)
	if r := Exec(context.Background(), killed, chk("k")); r.Status != "critical" || !strings.Contains(r.Message, "ended by a signal") {
		t.Fatalf("%+v", r)
	}
	stderrOnly := plugin(t, "e", `echo "boom: no such disk" >&2; exit 2`)
	if r := Exec(context.Background(), stderrOnly, chk("e")); r.Message != "boom: no such disk" {
		t.Fatalf("%+v", r)
	}
}

func TestConfigIsValidatedBeforeAnythingRuns(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ODP_TOKEN", "t")
	id := "00000000-0000-4000-8000-000000000001"
	good := func() *Config {
		return &Config{Server: "https://od.example", PluginDir: dir, Checks: []Check{{ID: id, TokenEnv: "ODP_TOKEN", Run: []string{"check_disk", "-w", "20%"}, Every: "1m"}}}
	}
	if err := good().Validate(); err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string]func(c *Config){
		"server":        func(c *Config) { c.Server = "ftp://x" },
		"dir relative":  func(c *Config) { c.PluginDir = "plugins" },
		"dir missing":   func(c *Config) { c.PluginDir = dir + "/nope" },
		"no checks":     func(c *Config) { c.Checks = nil },
		"id":            func(c *Config) { c.Checks[0].ID = "not-an-id" },
		"token env":     func(c *Config) { c.Checks[0].TokenEnv = "ODP_UNSET" },
		"token name":    func(c *Config) { c.Checks[0].TokenEnv = "a b" },
		"no run":        func(c *Config) { c.Checks[0].Run = nil },
		"path":          func(c *Config) { c.Checks[0].Run[0] = "/usr/lib/nagios/plugins/check_disk" },
		"parent":        func(c *Config) { c.Checks[0].Run[0] = "../check_disk" },
		"option name":   func(c *Config) { c.Checks[0].Run[0] = "-x" },
		"nul arg":       func(c *Config) { c.Checks[0].Run[1] = "a\x00b" },
		"long arg":      func(c *Config) { c.Checks[0].Run[1] = strings.Repeat("a", MaxArgLen+1) },
		"many args":     func(c *Config) { c.Checks[0].Run = append(c.Checks[0].Run, make([]string, MaxArgs)...) },
		"every short":   func(c *Config) { c.Checks[0].Every = "1s" },
		"every long":    func(c *Config) { c.Checks[0].Every = "48h" },
		"every junk":    func(c *Config) { c.Checks[0].Every = "soon" },
		"timeout long":  func(c *Config) { c.Checks[0].Timeout = "10m" },
		"env name":      func(c *Config) { c.Checks[0].Env = map[string]string{"A B": "x"} },
		"env_from name": func(c *Config) { c.Checks[0].EnvFrom = []string{"1X"} },
		"env twice":     func(c *Config) { c.Checks[0].Env = map[string]string{"X": "1"}; c.Checks[0].EnvFrom = []string{"X"} },
		"duplicate id":  func(c *Config) { c.Checks = append(c.Checks, c.Checks[0]) },
	} {
		c := good()
		f(c)
		if err := c.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	p := filepath.Join(t.TempDir(), "p.json")
	_ = os.WriteFile(p, []byte(`{"server":"https://od.example","plugin_dir":"`+dir+`","checks":[{"id":"`+id+`","token_env":"ODP_TOKEN","run":["x"],"shell":true}]}`), 0o600)
	if _, err := LoadConfig(p); err == nil || !strings.Contains(err.Error(), "shell") {
		t.Fatalf("an unknown option is refused: %v", err)
	}
}

func TestRunReportsEachPluginToItsOwnCheckWithItsOwnToken(t *testing.T) {
	dir := t.TempDir()
	for n, body := range map[string]string{"fine": "echo 'ALL GOOD | x=1'", "slow": "echo 'DISK WARNING'; exit 1", "dead": "echo 'DOWN'; exit 2"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	type got struct {
		Path, Auth string
		Body       map[string]any
	}
	var mu sync.Mutex
	seen := map[string]got{}
	od := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		mu.Lock()
		seen[r.URL.Path] = got{r.URL.Path, r.Header.Get("Authorization"), m}
		mu.Unlock()
		_, _ = io.WriteString(w, `{"state":"up"}`)
	}))
	defer od.Close()
	t.Setenv("ODP_T1", "tok-1")
	t.Setenv("ODP_T2", "tok-2")
	t.Setenv("ODP_T3", "tok-3")
	ids := []string{"00000000-0000-4000-8000-000000000001", "00000000-0000-4000-8000-000000000002", "00000000-0000-4000-8000-000000000003"}
	cfg := &Config{Server: od.URL, PluginDir: dir, Checks: []Check{
		{ID: ids[0], TokenEnv: "ODP_T1", Run: []string{"fine"}},
		{ID: ids[1], TokenEnv: "ODP_T2", Run: []string{"slow"}},
		{ID: ids[2], TokenEnv: "ODP_T3", Run: []string{"dead"}},
	}}
	if ok := Run(context.Background(), cfg, Options{Once: true}); ok {
		t.Fatal("not everything was ok")
	}
	for i, want := range []struct{ status, tok string }{{"ok", "tok-1"}, {"warning", "tok-2"}, {"critical", "tok-3"}} {
		g := seen["/api/v1/checks/"+ids[i]+"/result"]
		if g.Body["status"] != want.status || g.Auth != "Bearer "+want.tok {
			t.Errorf("%d: %+v", i, g)
		}
	}
	if d := seen["/api/v1/checks/"+ids[0]+"/result"].Body["details"].(map[string]any); d["perfdata"] != "x=1" {
		t.Fatalf("%v", d)
	}
	// A dry run reports nothing.
	for k := range seen {
		delete(seen, k)
	}
	Run(context.Background(), cfg, Options{Once: true, DryRun: true})
	if len(seen) != 0 {
		t.Fatalf("dry run reported %d", len(seen))
	}
	// A refused report makes the run fail.
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "no", 401) }))
	defer bad.Close()
	cfg.Server = bad.URL
	cfg.Checks = cfg.Checks[:1]
	if ok := Run(context.Background(), cfg, Options{Once: true}); ok {
		t.Fatal("a result OpenDuty refused is not a success")
	}
}

func TestRunKeepsTheScheduleUntilStopped(t *testing.T) {
	dir := plugin(t, "p", `echo OK`)
	var mu sync.Mutex
	n := 0
	od := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		n++
		mu.Unlock()
		_, _ = io.WriteString(w, `{}`)
	}))
	defer od.Close()
	t.Setenv("ODP_T", "t")
	cfg := &Config{Server: od.URL, PluginDir: dir, Checks: []Check{{ID: "00000000-0000-4000-8000-000000000001", TokenEnv: "ODP_T", Run: []string{"p"}, Every: "10s"}}}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	Run(ctx, cfg, Options{})
	mu.Lock()
	defer mu.Unlock()
	if n != 1 {
		t.Fatalf("one run at start, the next after 10s: %d", n)
	}
}
