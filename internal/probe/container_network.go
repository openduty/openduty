package probe

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"regexp"
)

func runUDP(ctx context.Context, s Spec) Result {
	payload := cfgString(s.Config, "payload", "")
	if len(payload) == 0 || len(payload) > 1400 {
		return Result{Error: "invalid UDP payload length"}
	}
	c, err := dialerFor(s).DialContext(ctx, "udp", s.Target)
	if err != nil {
		return Result{Error: err.Error()}
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	if _, err = c.Write([]byte(payload)); err != nil {
		return Result{Error: err.Error()}
	}
	// A connected UDP socket only receives replies from this peer.
	buf := make([]byte, 65535)
	n, err := c.Read(buf)
	if err != nil {
		return Result{Error: err.Error()}
	}
	if expect := cfgString(s.Config, "expect", ""); expect != "" && string(buf[:n]) != expect {
		return Result{Error: "unexpected UDP reply"}
	}
	return Result{OK: true, Detail: map[string]any{"reply_bytes": n}}
}

func runMQTT(ctx context.Context, s Spec) Result {
	c, err := dialConn(ctx, s, cfgBool(s.Config, "tls"))
	if err != nil {
		return Result{Error: err.Error()}
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	// MQTT 3.1.1 CONNECT, clean session, no credentials. A fresh client ID
	// avoids disconnecting another agent probing the same broker.
	var nonce [8]byte
	rand.Read(nonce[:])
	id := "od" + hex.EncodeToString(nonce[:])
	packet := []byte{0x10, byte(12 + len(id)), 0, 4, 'M', 'Q', 'T', 'T', 4, 2, 0, 30, 0, byte(len(id))}
	if _, err = c.Write(append(packet, id...)); err != nil {
		return Result{Error: err.Error()}
	}
	var ack [4]byte
	if _, err = io.ReadFull(c, ack[:]); err != nil {
		return Result{Error: err.Error()}
	}
	if ack[0] != 0x20 || ack[1] != 2 || ack[2] != 0 {
		return Result{Error: "invalid MQTT CONNACK"}
	}
	if ack[3] != 0 {
		return Result{Error: fmt.Sprintf("MQTT connection refused (code %d)", ack[3])}
	}
	_, _ = c.Write([]byte{0xe0, 0})
	return Result{OK: true}
}

var dockerTarget = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,254}$`)

func runDocker(ctx context.Context, s Spec) Result {
	socket := os.Getenv("OPENDUTY_DOCKER_SOCKET")
	if socket == "" {
		return Result{Error: "set OPENDUTY_DOCKER_SOCKET on the agent"}
	}
	if !dockerTarget.MatchString(s.Target) {
		return Result{Error: "invalid container name or ID"}
	}
	// Only the operator can choose the socket. Never follow redirects or
	// expose inspect output (which can include environment credentials).
	tr := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	req, err := http.NewRequestWithContext(ctx, "GET", "http://docker/v1.44/containers/"+s.Target+"/json", nil)
	if err != nil {
		return Result{Error: "invalid Docker request"}
	}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		return Result{Error: "cannot inspect container on Docker socket"}
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return Result{Error: fmt.Sprintf("Docker inspect returned HTTP %d", resp.StatusCode)}
	}
	var info struct {
		State struct {
			Running, Paused, Restarting, Dead bool
			Health                            *struct{ Status string }
		}
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&info) != nil {
		return Result{Error: "invalid Docker inspect response"}
	}
	st := info.State
	if !st.Running || st.Paused || st.Restarting || st.Dead {
		return Result{Error: "container is not running normally"}
	}
	if st.Health != nil && st.Health.Status != "healthy" && st.Health.Status != "none" {
		return Result{Error: "container health check is not passing"}
	}
	return Result{OK: true}
}
