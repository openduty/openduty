package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/prometheus/common/model"
)

func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == "evaluate" {
		main()
		return
	}
	os.Exit(m.Run())
}

func TestPlayground(t *testing.T) {
	h := handler()
	check := func(kind, body string, status int, want string) {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("POST", "/api/playground/"+kind, strings.NewReader(body)))
		if w.Code != status || w.Header().Get("Cache-Control") != "no-store" || !json.Valid(w.Body.Bytes()) || !strings.Contains(w.Body.String(), want) {
			t.Errorf("expected %d %q, got %d %.500s", status, want, w.Code, w.Body.String())
		}
	}
	config := `route:
  receiver: fallback
  routes:
    - receiver: ops
      matchers: ['severity=~"crit.*"']
      continue: true
    - receiver: db
      matchers: ['team="db"']
    - receiver: unreachable
receivers:
  - name: fallback
  - name: ops
    webhook_configs:
      - url: https://example.invalid/never
  - name: db
  - name: unreachable
`
	route := func(cfg string) string {
		data, _ := json.Marshal(routeRequest{Config: cfg, Labels: model.LabelSet{"severity": "critical", "team": "db"}})
		return string(data)
	}
	check("alertmanager", route(config), 200, `{"receivers":["ops","db"]}`)
	check("alertmanager", route("route: {receiver: root, routes: [{match: {team: db}}]}\nreceivers: [{name: root}]"), 200, `{"receivers":["root"]}`)
	check("alertmanager", route("route: {receiver: missing}"), 400, "missing")
	check("alertmanager", route("route: &x {}\nreceivers: [*x]"), 400, "aliases")
	rule := `{"expr":"up == 0","step":"1m","for":"1m","series":[{"labels":{"__name__":"up","job":"api"},"values":[0,0,0,1,0,0]}]}`
	check("promql", rule, 200, `{"alerts":[{"labels":{"job":"api"},"firing_ms":[60000,120000,300000]}]}`)
	for _, tc := range []struct {
		expr string
		code int
		want string
	}{
		{"sum_over_time(up[2m]) > 0", 200, "[240000]"},
		{"absent(missing)", 200, "[60000,120000,180000,240000,300000]"},
		{"up > 3", 200, `{"alerts":[]}`},
		{"up +", 400, "expr"},
		{"1", 400, "vector"},
		{"max_over_time(up[5m:1ms])", 400, "subqueries"},
	} {
		check("promql", strings.Replace(rule, "up == 0", tc.expr, 1), tc.code, tc.want)
	}
	check("promql", strings.Replace(rule, "0,0", "null,0", 1), 400, "values[0]")
	check("promql", strings.Replace(rule, "1m", "0s", 1), 400, "step")
	check("promql", strings.Replace(rule, "up == 0", strings.Repeat("x", 1025), 1), 400, "1024")
	check("promql", strings.Replace(rule, "0,0,0,1,0,0", strings.Repeat("0,", 240)+"0", 1), 400, "240")
	check("promql", `{"expr":"sum(up{job=~\"a.*\"}) > 1","step":"1m","series":[{"labels":{"__name__":"up","job":"api"},"values":[1,1]},{"labels":{"__name__":"up","job":"app"},"values":[0,1]},{"labels":{"__name__":"up","job":"db"},"values":[1,1]}]}`, 200, `"firing_ms":[60000]`)
	check("promql", rule+"{}", 400, "one JSON")
	check("promql", strings.Repeat(" ", maxBody+1), 413, "65536")
}
