package pluginrun

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

// Result of one run, ready to report.
type Result struct {
	Status    string // ok, warning or critical
	Message   string
	PerfData  string
	ExitCode  int // -1 when the plugin did not exit normally
	LatencyMS int
}

// Payload is the body of the result request.
func (r Result) Payload() map[string]any {
	d := map[string]any{"exit_code": r.ExitCode}
	if r.PerfData != "" {
		d["perfdata"] = r.PerfData
	}
	p := map[string]any{"status": r.Status, "message": r.Message, "latency_ms": r.LatencyMS, "details": d}
	return p
}

// Resolve turns a plugin name into the path to run, or says why it may not run. The name must be a plain file
// name; the file must be a regular, executable file directly in dir; and if it is a symbolic link, what it
// finally points at must still be inside dir. Nothing outside the directory can be reached this way.
func Resolve(dir, name string) (string, error) {
	if !PlainName(name) {
		return "", errors.New("the plugin must be a plain file name inside plugin_dir")
	}
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", errors.New("plugin_dir cannot be read")
	}
	p := filepath.Join(root, name)
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", fmt.Errorf("%s was not found in plugin_dir", name)
	}
	if filepath.Dir(real) != root {
		return "", fmt.Errorf("%s points outside plugin_dir", name)
	}
	st, err := os.Stat(real)
	if err != nil || !st.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", name)
	}
	if st.Mode().Perm()&0o111 == 0 {
		return "", fmt.Errorf("%s is not executable", name)
	}
	return real, nil
}

// cappedBuffer keeps the first max bytes and throws the rest away, without ever blocking the writer: a
// plugin that prints without end is read to the end of its time, not held up by us.
type cappedBuffer struct {
	buf bytes.Buffer
	max int
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if room := c.max - c.buf.Len(); room > 0 {
		if len(p) < room {
			room = len(p)
		}
		c.buf.Write(p[:room])
	}
	return len(p), nil
}

// environment is everything the plugin gets: the listed variables and nothing else.
func environment(k *Check) []string {
	env := make([]string, 0, len(k.Env)+len(k.EnvFrom))
	for n, v := range k.Env {
		env = append(env, n+"="+v)
	}
	for _, n := range k.EnvFrom {
		if v, ok := os.LookupEnv(n); ok {
			env = append(env, n+"="+v)
		}
	}
	return env
}

// Exec runs the plugin once and applies the Nagios contract: exit 0 is ok, 1 warning, 2 critical, anything else
// critical with "unknown". A plugin that cannot be run, times out or is killed is critical with the reason, so a
// broken plugin is visible instead of silent.
func Exec(ctx context.Context, dir string, k *Check) Result {
	path, err := Resolve(dir, k.Run[0])
	if err != nil {
		return Result{Status: "critical", Message: clipRunes("plugin cannot run: "+err.Error(), MaxMessage), ExitCode: -1}
	}
	timeout := k.TimeoutDur()
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, path, k.Run[1:]...)
	cmd.Dir = dir
	cmd.Env = environment(k)
	cmd.Stdin = nil // the null device: a plugin that reads input sees the end at once
	out, errOut := &cappedBuffer{max: MaxOutput}, &cappedBuffer{max: 4096}
	cmd.Stdout, cmd.Stderr = out, errOut
	setupProcess(cmd)
	// A plugin may leave a child holding its output open; do not wait for that forever.
	cmd.WaitDelay = 2 * time.Second
	start := time.Now()
	err = cmd.Run()
	ms := int(time.Since(start).Milliseconds())
	res := Result{LatencyMS: ms, ExitCode: -1}

	if errors.Is(cctx.Err(), context.DeadlineExceeded) {
		res.Status, res.Message = "critical", fmt.Sprintf("plugin timed out after %s and was stopped", timeout)
		return res
	}
	var ee *exec.ExitError
	switch {
	case err == nil:
		res.ExitCode = 0
	case errors.As(err, &ee):
		res.ExitCode = ee.ExitCode() // -1 if it was ended by a signal
	case errors.Is(err, exec.ErrWaitDelay):
		res.ExitCode = cmd.ProcessState.ExitCode()
	default:
		res.Status, res.Message = "critical", clipRunes("plugin could not be started: "+err.Error(), MaxMessage)
		return res
	}
	line, perf := firstLine(out.buf.Bytes())
	if line == "" && res.ExitCode != 0 {
		line, _ = firstLine(errOut.buf.Bytes())
	}
	res.PerfData = perf
	switch res.ExitCode {
	case 0:
		res.Status = "ok"
	case 1:
		res.Status = "warning"
	case 2:
		res.Status = "critical"
	case -1:
		res.Status = "critical"
		line = strings.TrimSpace("plugin was ended by a signal. " + line)
	default:
		res.Status = "critical"
		line = strings.TrimSpace(fmt.Sprintf("unknown (exit %d) %s", res.ExitCode, line))
	}
	if line == "" {
		line = map[string]string{"ok": "OK", "warning": "WARNING", "critical": "CRITICAL"}[res.Status] + " (the plugin printed nothing)"
	}
	res.Message = clipRunes(line, MaxMessage)
	return res
}

// firstLine returns the first line of the output without control characters, split at the first "|" into the
// message and the performance data (Nagios puts measurements after it).
func firstLine(b []byte) (msg, perf string) {
	s := strings.ToValidUTF8(string(b), "�")
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	s = strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\t' || r == 0x7f {
			return -1
		}
		return r
	}, s)
	msg = s
	if i := strings.Index(s, "|"); i >= 0 {
		msg, perf = s[:i], s[i+1:]
	}
	perf = strings.TrimSpace(perf)
	if len(perf) > MaxPerfData {
		perf = strings.ToValidUTF8(perf[:MaxPerfData], "")
	}
	return strings.TrimSpace(msg), perf
}

func clipRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}
