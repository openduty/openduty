package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"time"

	"github.com/prometheus/alertmanager/config"
	"github.com/prometheus/alertmanager/dispatch"
	"github.com/prometheus/common/model"
	"go.yaml.in/yaml/v3"
)

const maxBody = 64 << 10

func main() {
	if len(os.Args) == 3 && os.Args[1] == "evaluate" {
		evaluate(os.Args[2])
		return
	}
	addr := os.Getenv("LISTEN_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8080"
	}
	server := http.Server{Addr: addr, Handler: handler(), ReadTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second}
	log.Fatal(server.ListenAndServe())
}

func handler() http.Handler {
	mux := http.NewServeMux()
	slots := make(chan struct{}, 2)
	for _, kind := range []string{"alertmanager", "promql"} {
		mux.HandleFunc("POST /api/playground/"+kind, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", "application/json")
			fail := func(status int, msg string) {
				w.WriteHeader(status)
				json.NewEncoder(w).Encode(map[string]string{"error": msg})
			}
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
			if err != nil {
				fail(413, "cannot read request (maximum 65536 bytes)")
				return
			}
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			default:
				fail(429, "busy, retry later")
				return
			}
			// Parser work is not context-aware. Kill the whole evaluation at the deadline.
			ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
			defer cancel()
			exe, err := os.Executable()
			if err != nil {
				fail(500, "worker unavailable")
				return
			}
			cmd := exec.CommandContext(ctx, exe, "evaluate", kind)
			cmd.Env = []string{"GOMEMLIMIT=96MiB", "GOMAXPROCS=1"}
			cmd.Stdin = bytes.NewReader(body)
			cmd.Stderr = io.Discard
			out, err := cmd.Output()
			if ctx.Err() != nil {
				fail(408, "evaluation exceeded deadline, simplify input")
				return
			}
			if err != nil || len(out) == 0 {
				fail(422, "evaluation failed, check configuration and simplify input")
				return
			}
			var response struct {
				Error string `json:"error"`
			}
			if json.Unmarshal(out, &response) != nil {
				fail(500, "invalid worker response")
				return
			}
			if response.Error != "" {
				w.WriteHeader(400)
			}
			w.Write(out)
		})
	}
	return mux
}

func evaluate(kind string) {
	dec := json.NewDecoder(io.LimitReader(os.Stdin, maxBody))
	dec.DisallowUnknownFields()
	var result any
	var err error
	if kind == "alertmanager" {
		var req routeRequest
		if err = dec.Decode(&req); err == nil {
			result, err = req.match()
		}
	} else {
		var req ruleRequest
		if err = dec.Decode(&req); err == nil {
			result, err = req.run()
		}
	}
	if err == nil && dec.Decode(new(any)) != io.EOF {
		err = errors.New("expected one JSON object")
	}
	if err != nil {
		result = map[string]string{"error": err.Error()}
	}
	out, err := json.Marshal(result)
	if err != nil || len(out) > 256<<10 {
		out = []byte(`{"error":"result exceeds 256 KiB, reduce series or steps"}`)
	}
	os.Stdout.Write(out)
}

type routeRequest struct {
	Config string         `json:"config"`
	Labels model.LabelSet `json:"labels"`
}

func (r routeRequest) match() (any, error) {
	if r.Labels == nil || len(r.Labels) > 64 || r.Labels.Validate() != nil {
		return nil, errors.New("supply labels as an object with up to 64 valid names")
	}
	if len(r.Config) > 32768 {
		return nil, errors.New("config exceeds 32768 bytes")
	}
	var root yaml.Node
	dec := yaml.NewDecoder(bytes.NewBufferString(r.Config))
	if err := dec.Decode(&root); err != nil {
		return nil, fmt.Errorf("config: expected YAML: %w", err)
	}
	if dec.Decode(new(yaml.Node)) != io.EOF {
		return nil, errors.New("config must be one YAML document")
	}
	nodes := 0
	var check func(*yaml.Node, int) error
	check = func(n *yaml.Node, depth int) error {
		nodes++
		if n.Kind == yaml.AliasNode || depth > 32 || nodes > 2048 {
			return fmt.Errorf("config line %d: remove aliases or reduce depth (32) or nodes (2048)", n.Line)
		}
		for _, child := range n.Content {
			if err := check(child, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if err := check(&root, 0); err != nil {
		return nil, err
	}
	cfg, err := config.Load(r.Config)
	if err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	receivers := []string{}
	for _, route := range dispatch.NewRoute(cfg.Route, nil).Match(r.Labels) {
		receivers = append(receivers, route.RouteOpts.Receiver)
	}
	return map[string][]string{"receivers": receivers}, nil
}
