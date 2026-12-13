package browserrun

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// FindChrome returns the browser to run: the configured path, $OPENDUTY_BROWSER, or the first well-known
// Chrome or Chromium on this machine.
func FindChrome(configured string) (string, error) {
	cands := []string{configured, os.Getenv("OPENDUTY_BROWSER")}
	cands = append(cands, "google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "chrome", "headless-shell")
	if runtime.GOOS == "darwin" {
		cands = append(cands, "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome", "/Applications/Chromium.app/Contents/MacOS/Chromium")
	}
	for _, c := range cands {
		if c == "" {
			continue
		}
		if p, err := exec.LookPath(c); err == nil {
			return p, nil
		}
	}
	return "", errors.New("no Chrome or Chromium found: install one, or set OPENDUTY_BROWSER to its path")
}

// browser is a running headless browser with its own throwaway profile.
type browser struct {
	cmd *exec.Cmd
	dir string
	ws  string // the browser's DevTools WebSocket URL
}

type launchOpts struct {
	Path          string
	Width, Height int
	NoSandbox     bool
	Stderr        *os.File // optional: where the browser's own output goes
}

// launch starts the browser with a fresh profile and waits for its DevTools endpoint. Every run starts from
// nothing: no cookies, cache or sessions from an earlier journey.
func launch(ctx context.Context, o launchOpts) (*browser, error) {
	dir, err := os.MkdirTemp("", "odbrowser-")
	if err != nil {
		return nil, err
	}
	args := []string{
		"--headless=new", "--disable-gpu", "--no-first-run", "--no-default-browser-check", "--disable-extensions",
		"--disable-background-networking", "--disable-sync", "--disable-translate", "--mute-audio", "--hide-scrollbars",
		"--disable-dev-shm-usage", "--remote-debugging-port=0", "--user-data-dir=" + dir,
		fmt.Sprintf("--window-size=%d,%d", o.Width, o.Height), "about:blank",
	}
	if o.NoSandbox {
		args = append(args, "--no-sandbox")
	}
	cmd := exec.Command(o.Path, args...)
	if o.Stderr != nil {
		cmd.Stderr = o.Stderr
	}
	if err := cmd.Start(); err != nil {
		_ = os.RemoveAll(dir)
		return nil, fmt.Errorf("start browser: %w", err)
	}
	b := &browser{cmd: cmd, dir: dir}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-exited:
			b.close()
			return nil, errors.New("the browser exited while starting (in a container, run as non-root or set no_sandbox)")
		case <-ctx.Done():
			b.close()
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
		f, err := os.Open(filepath.Join(dir, "DevToolsActivePort"))
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		var port, path string
		if sc.Scan() {
			port = strings.TrimSpace(sc.Text())
		}
		if sc.Scan() {
			path = strings.TrimSpace(sc.Text())
		}
		f.Close()
		if port != "" && path != "" {
			b.ws = "ws://127.0.0.1:" + port + path
			// The endpoint file appears slightly before the socket accepts; one cheap probe settles it.
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+port+"/json/version", nil)
			if resp, err := http.DefaultClient.Do(req); err == nil {
				resp.Body.Close()
				return b, nil
			}
		}
	}
	b.close()
	return nil, errors.New("the browser did not open its DevTools port in time")
}

func (b *browser) close() {
	if b.cmd != nil && b.cmd.Process != nil {
		_ = b.cmd.Process.Kill()
	}
	_ = os.RemoveAll(b.dir)
}
