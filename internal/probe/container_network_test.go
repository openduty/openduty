package probe

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"testing"
	"time"
)

func TestUDPReply(t *testing.T) {
	c, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	go func() {
		buf := make([]byte, 16)
		for range 2 {
			n, peer, err := c.ReadFrom(buf)
			if err != nil {
				return
			}
			if string(buf[:n]) == "ping" {
				c.WriteTo([]byte("pong"), peer)
			}
		}
	}()
	for _, expect := range []string{"pong", "wrong"} {
		r := Run(t.Context(), Spec{Kind: "udp", Target: c.LocalAddr().String(), Timeout: time.Second, Config: map[string]any{"payload": "ping", "expect": expect}})
		if r.OK != (expect == "pong") {
			t.Fatal(r)
		}
	}
	if r := Run(t.Context(), Spec{Kind: "udp", Target: c.LocalAddr().String(), Timeout: 50 * time.Millisecond, Config: map[string]any{"payload": "ping"}}); r.OK {
		t.Fatal("silence counted as success")
	}
}

func TestMQTTHandshake(t *testing.T) {
	for _, code := range []byte{0, 5} {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		go func() {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close()
			c.SetDeadline(time.Now().Add(time.Second))
			var head [2]byte
			if _, err := io.ReadFull(c, head[:]); err != nil || head[0] != 16 {
				return
			}
			body := make([]byte, head[1])
			if _, err := io.ReadFull(c, body); err != nil || len(body) < 12 || string(body[2:6]) != "MQTT" || body[6] != 4 || int(body[11]) != len(body)-12 {
				return
			}
			c.Write([]byte{32, 2, 0, code})
		}()
		r := Run(t.Context(), Spec{Kind: "mqtt", Target: ln.Addr().String(), Timeout: time.Second})
		if r.OK != (code == 0) {
			t.Fatal(code, r)
		}
	}
}

func TestDockerInspect(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "d")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENDUTY_DOCKER_SOCKET", sock)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1.44/containers/web/json":
			fmt.Fprint(w, `{"State":{"Running":true,"Health":{"Status":"healthy"}}}`)
		case "/v1.44/containers/broken/json":
			fmt.Fprint(w, `{"State":{"Running":true,"Health":{"Status":"unhealthy"}}}`)
		case "/v1.44/containers/stopped/json":
			fmt.Fprint(w, `{"State":{"Running":false}}`)
		default:
			http.NotFound(w, r)
		}
	})}
	go server.Serve(ln)
	defer server.Close()
	for _, target := range []string{"web", "broken", "stopped", "missing", "../web"} {
		r := Run(t.Context(), Spec{Kind: "docker", Target: target, Timeout: time.Second})
		if r.OK != (target == "web") {
			t.Fatal(target, r)
		}
	}
	for _, kind := range []string{"docker", "udp", "mqtt"} {
		if refusePublic(Spec{Kind: kind}) == "" {
			t.Fatal(kind)
		}
	}
}
