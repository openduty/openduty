// Command openduty-mcp lets a client that only speaks MCP over standard input and output use an OpenDuty server.
// It reads one JSON-RPC message per line from stdin, posts it to the server's /mcp endpoint with an automation
// token, and writes the answer as one line to stdout. It holds no logic of its own: scopes, rate limits and audit
// are the server's.
//
//	OPENDUTY_URL=https://duty.example.com OPENDUTY_TOKEN=odagt_... openduty-mcp
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

func main() {
	base, token := strings.TrimRight(os.Getenv("OPENDUTY_URL"), "/"), os.Getenv("OPENDUTY_TOKEN")
	if base == "" || token == "" {
		fmt.Fprintln(os.Stderr, "set OPENDUTY_URL (the server's address) and OPENDUTY_TOKEN (an automation token)")
		os.Exit(2)
	}
	if err := run(os.Stdin, os.Stdout, os.Stderr, base, token, os.Getenv("OPENDUTY_ORG")); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(in io.Reader, out, errOut io.Writer, base, token, org string) error {
	client := &http.Client{Timeout: 60 * time.Second}
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		req, err := http.NewRequest("POST", base+"/mcp", bytes.NewReader(line))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		if org != "" {
			req.Header.Set("X-OpenDuty-Org", org)
		}
		resp, err := client.Do(req)
		if err != nil {
			fmt.Fprintln(errOut, "request failed:", err)
			writeError(out, line, "could not reach the OpenDuty server")
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		switch {
		case resp.StatusCode == http.StatusAccepted:
			// a notification: nothing to answer
		case resp.StatusCode != http.StatusOK:
			var e struct{ Error string }
			_ = json.Unmarshal(body, &e)
			fmt.Fprintf(errOut, "server answered %d: %s\n", resp.StatusCode, e.Error)
			writeError(out, line, fmt.Sprintf("server answered %d: %s", resp.StatusCode, e.Error))
		default:
			out.Write(append(bytes.TrimSpace(body), '\n'))
		}
	}
	return sc.Err()
}

// writeError answers a request that could not be completed, so the client does not wait for it.
func writeError(out io.Writer, line []byte, msg string) {
	var req struct {
		ID json.RawMessage `json:"id"`
	}
	if json.Unmarshal(line, &req) != nil || len(req.ID) == 0 {
		return // a notification has no one waiting
	}
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32000, "message": msg}})
	out.Write(append(b, '\n'))
}
