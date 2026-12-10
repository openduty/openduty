package api

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
)

// post sends a raw payload to an inbound mapping and returns status and body.
func (e *env) inbound(name, tok, query, payload string) (int, string) {
	req, _ := http.NewRequest("POST", e.srv.URL+"/api/v1/inbound/"+name+query, bytes.NewReader([]byte(payload)))
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	var b bytes.Buffer
	b.ReadFrom(resp.Body)
	return resp.StatusCode, b.String()
}

func TestInboundMappingTriggerDedupResolveIgnoreAndErrors(t *testing.T) {
	e := newEnv(t)
	cfg := map[string]any{
		"summary": "{{$.monitor.name}} is {{$.monitor.status}}", "dedup_key": "$.monitor.id",
		"severity": "$.monitor.priority", "severity_map": map[string]string{"P1": "critical", "P4": "info"},
		"action": "$.event", "resolve_when": []string{"recovered"}, "ignore_when": []string{"test"},
	}
	// The dry run explains a mapping without creating anything.
	var dry struct {
		OK                                 bool
		Summary, Severity, Urgency, Action string
	}
	e.call("POST", "/api/v1/inbound-mappings/test", e.token, map[string]any{"config": cfg,
		"payload": map[string]any{"event": "alert", "monitor": map[string]any{"id": 7, "name": "API", "status": "down", "priority": "P1"}}}, 200, &dry)
	if !dry.OK || dry.Summary != "API is down" || dry.Severity != "critical" || dry.Urgency != "high" {
		t.Fatalf("%+v", dry)
	}
	if n := len(e.openIncidents()); n != 0 {
		t.Fatalf("a dry run opened %d incidents", n)
	}
	// A config the engine could not evaluate is refused up front.
	e.call("POST", "/api/v1/inbound-mappings", e.token, map[string]any{"service_id": e.svc, "name": "bad",
		"config": map[string]any{"summary": "$.a[?(@.x)]"}}, 400, nil)
	e.call("POST", "/api/v1/inbound-mappings", e.token, map[string]any{"service_id": e.svc, "name": "Bad Name", "config": cfg}, 400, nil)
	e.call("POST", "/api/v1/inbound-mappings", e.token, map[string]any{"service_id": e.svc, "name": "uptime", "config": cfg}, 201, nil)
	e.call("POST", "/api/v1/inbound-mappings", e.token, map[string]any{"service_id": e.svc, "name": "uptime", "config": cfg}, 400, nil) // duplicate

	trig := `{"event":"alert","monitor":{"id":7,"name":"API","status":"down","priority":"P1"}}`
	code, body := e.inbound("uptime", e.svcTok, "", trig)
	if code != 202 || !strings.Contains(body, `"dedup_key":"7"`) {
		t.Fatalf("%d %s", code, body)
	}
	// The same payload again is the same incident (dedup), and the token may ride in the URL.
	if code, _ := e.inbound("uptime", "", "?token="+e.svcTok, trig); code != 202 {
		t.Fatalf("query token: %d", code)
	}
	open := e.openIncidents()
	if len(open) != 1 || open[0].Title != "API is down" {
		t.Fatalf("%+v", open)
	}
	if code, body := e.inbound("uptime", e.svcTok, "", `{"event":"TEST"}`); code != 200 || !strings.Contains(body, "ignored") {
		t.Fatalf("%d %s", code, body)
	}
	if code, _ := e.inbound("uptime", e.svcTok, "", `{"event":"recovered","monitor":{"id":7}}`); code != 202 {
		t.Fatalf("resolve: %d", code)
	}
	if n := len(e.openIncidents()); n != 0 {
		t.Fatalf("resolve did not close the incident: %d open", n)
	}
	// Failures say what is wrong, and are not 5xx (the sender should not retry forever).
	if code, body := e.inbound("uptime", e.svcTok, "", `{"event":"alert"}`); code != 422 || !strings.Contains(body, "summary") {
		t.Fatalf("%d %s", code, body)
	}
	if code, _ := e.inbound("uptime", e.svcTok, "", `not json`); code != 422 {
		t.Fatalf("invalid JSON: %d", code)
	}
	if code, _ := e.inbound("nope", e.svcTok, "", trig); code != 404 {
		t.Fatalf("unknown mapping: %d", code)
	}
	if code, _ := e.inbound("uptime", "odk_wrong", "", trig); code != 401 {
		t.Fatalf("bad token: %d", code)
	}
	if code, _ := e.inbound("uptime", "", "", trig); code != 401 {
		t.Fatalf("no token: %d", code)
	}
}
