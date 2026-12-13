package api

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/openduty/openduty/internal/browserrun"
)

// This runs the real browser runner against the real API: a broken button pages once, shows its failed step and
// screenshot in history, and a fixed button resolves the incident. It needs Chrome or Chromium and skips without.
func TestBrowserRunnerEndToEndBrokenButtonThenRecovery(t *testing.T) {
	chrome, err := browserrun.FindChrome("")
	if err != nil {
		t.Skip("no Chrome or Chromium on this machine")
	}
	fixed := false
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		onclick := "undefinedFunction()"
		if fixed {
			onclick = "document.getElementById('out').textContent='Order confirmed'"
		}
		_, _ = io.WriteString(w, `<!doctype html><body><h1>Shop</h1><button id="pay" onclick="`+onclick+`">Pay</button><p id="out"></p></body>`)
	}))
	defer site.Close()

	e := newEnv(t)
	name := uniq("checkout-journey")
	c := e.newExternal(name, 300)
	t.Setenv("ODB_E2E_TOKEN", c.Token)
	cfg := &browserrun.Config{Server: e.srv.URL, Chrome: chrome, NoSandbox: true, Journeys: []browserrun.Journey{{
		Name: "checkout", CheckID: c.ID, TokenEnv: "ODB_E2E_TOKEN",
		Steps: []browserrun.Step{
			{Name: "Open the shop", Goto: site.URL},
			{Name: "Pay", Click: "#pay"},
			{Name: "See the confirmation", WaitText: "Order confirmed", Timeout: "1s"},
		}}}}
	run := func() bool {
		ok, err := browserrun.Run(context.Background(), cfg, browserrun.Options{Once: true})
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}

	if run() {
		t.Fatal("a broken button passed")
	}
	if open, _ := e.incidentsWithTitle(name); open != 1 || e.checkState(c.ID) != "down" {
		t.Fatalf("open %d state %s", open, e.checkState(c.ID))
	}
	var h failureView
	e.call("GET", "/api/v1/checks/"+c.ID+"/history", e.token, nil, 200, &h)
	if len(h.Failures) != 1 || len(h.Failures[0].Steps) != 3 || h.Failures[0].Steps[2].Name != "See the confirmation" || h.Failures[0].Steps[2].Ok || h.Failures[0].Screenshot == "" {
		t.Fatalf("%+v", h)
	}
	png := e.call("GET", "/api/v1/checks/"+c.ID+"/artifacts/"+h.Failures[0].Screenshot, e.token, nil, 200, nil)
	if !bytes.HasPrefix(png, []byte("\x89PNG")) {
		t.Fatal("not a PNG")
	}
	e.allowNextResult(c.ID) // results are limited to one a second per check
	run()
	if open, _ := e.incidentsWithTitle(name); open != 1 {
		t.Fatalf("a second failure opened %d incidents", open)
	}

	fixed = true
	e.allowNextResult(c.ID)
	if !run() {
		t.Fatal("the fixed journey failed")
	}
	if open, resolved := e.incidentsWithTitle(name); open != 0 || resolved != 1 || e.checkState(c.ID) != "up" {
		t.Fatalf("open %d resolved %d state %s", open, resolved, e.checkState(c.ID))
	}
}

func (e *env) allowNextResult(checkID string) {
	e.t.Helper()
	e.ownerExec(func(cn *pgx.Conn) {
		_, _ = cn.Exec(context.Background(), `UPDATE check_agent_state SET last_result_at = last_result_at - interval '5 seconds' WHERE check_id = $1::uuid`, checkID)
	})
}
