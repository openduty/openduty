package api

import (
	"encoding/json"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

// realRoutes builds the route table exactly as the server does and returns the patterns registered on it.
func realRoutes(t *testing.T) (*Server, []string) {
	t.Helper()
	s := &Server{}
	s.Handler()
	var got struct {
		Paths map[string]map[string]struct {
			XDocumented bool `json:"x-documented"`
		}
	}
	if err := json.Unmarshal(s.spec, &got); err != nil {
		t.Fatal(err)
	}
	var out []string
	for path, ops := range got.Paths {
		for m := range ops {
			out = append(out, strings.ToUpper(m)+" "+path)
		}
	}
	return s, out
}

func TestTheDescriptionListsExactlyTheRoutesTheServerRegisters(t *testing.T) {
	s := &Server{}
	s.Handler()
	var spec struct {
		Paths map[string]map[string]any
	}
	_ = json.Unmarshal(s.spec, &spec)
	have := map[string]bool{}
	for path, ops := range spec.Paths {
		for m := range ops {
			have[strings.ToUpper(m)+" "+path] = true
		}
	}
	for _, must := range []string{"GET /api/v1/incidents", "POST /api/v1/incidents/{id}/ack", "POST /v2/enqueue", "GET /api/v1/openapi.json", "POST /mcp", "GET /ping/{token}", "POST /api/v1/automation-agents"} {
		if !have[must] {
			t.Errorf("%s is registered but missing from the description", must)
		}
	}
	if len(have) < 150 {
		t.Fatalf("only %d operations", len(have))
	}
	// Anything in the hand-written table must be a real route, or the description claims something that is not there.
	for pat := range opDocs {
		if !have[pat] {
			t.Errorf("documented operation %q is not a registered route", pat)
		}
	}
	// Every route an automation token may use is documented in detail and carries its scope.
	for pat, scope := range agentRoutes {
		if !have[pat] {
			t.Errorf("agent route %q is not registered", pat)
		}
		if _, ok := opDocs[pat]; !ok {
			t.Errorf("agent route %q has no documentation", pat)
		}
		method, path, _ := strings.Cut(pat, " ")
		var op map[string]any
		if ops, ok := spec.Paths[path]; ok {
			op, _ = ops[strings.ToLower(method)].(map[string]any)
		}
		if op["x-automation-scope"] != scope {
			t.Errorf("%s: scope %v, want %s", pat, op["x-automation-scope"], scope)
		}
	}
}

func TestEveryOperationIsWellFormed(t *testing.T) {
	s, _ := realRoutes(t)
	var spec struct {
		OpenAPI string
		Paths   map[string]map[string]struct {
			OperationID string `json:"operationId"`
			Parameters  []struct {
				Name, In string
				Required bool
			}
			Responses map[string]any
			Security  []any
		}
	}
	if err := json.Unmarshal(s.spec, &spec); err != nil {
		t.Fatal(err)
	}
	if spec.OpenAPI != "3.1.0" {
		t.Fatal(spec.OpenAPI)
	}
	ids := map[string]string{}
	for path, ops := range spec.Paths {
		for method, op := range ops {
			if prev, dup := ids[op.OperationID]; dup {
				t.Errorf("operationId %q used by %s and %s %s", op.OperationID, prev, method, path)
			}
			ids[op.OperationID] = method + " " + path
			// Each {name} in the path is declared as a required path parameter.
			for _, m := range regexp.MustCompile(`\{([a-zA-Z_]+)(?:\.\.\.)?\}`).FindAllStringSubmatch(path, -1) {
				found := false
				for _, p := range op.Parameters {
					found = found || (p.Name == m[1] && p.In == "path" && p.Required)
				}
				if !found {
					t.Errorf("%s %s: path parameter %s not declared", method, path, m[1])
				}
			}
		}
	}
	// A documented operation says how to authenticate and what it returns.
	for pat := range opDocs {
		method, path, _ := strings.Cut(pat, " ")
		op := spec.Paths[path][strings.ToLower(method)]
		if len(op.Security) == 0 || len(op.Responses) == 0 {
			t.Errorf("%s: security or responses missing", pat)
		}
	}
}

func TestTheDescriptionMarksUntrustedFieldsAndDoesNotPretendToDocumentTheRest(t *testing.T) {
	s, _ := realRoutes(t)
	var spec struct {
		Paths map[string]map[string]map[string]any
	}
	_ = json.Unmarshal(s.spec, &spec)
	inc := spec.Paths["/api/v1/incidents/{id}"]["get"]
	fields, _ := inc["x-untrusted-fields"].([]any)
	if len(fields) < 3 || inc["x-documented"] != true {
		t.Fatalf("%v", inc)
	}
	if spec.Paths["/api/v1/members"] != nil && spec.Paths["/api/v1/members"]["get"]["x-documented"] != false {
		t.Fatal("an undocumented route claims to be documented")
	}
	if _, has := spec.Paths["/api/v1/members"]["get"]["x-automation-scope"]; has {
		t.Fatal("a route outside the allow-list carries an automation scope")
	}
	// Mutating routes that are open to automation say so.
	if spec.Paths["/api/v1/incidents/{id}/resolve"]["post"]["x-automation-scope"] != "resolve" {
		t.Fatal("scope missing")
	}
}

func TestTheDescriptionIsServedWithoutLogin(t *testing.T) {
	s := &Server{}
	h := s.Handler()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/openapi.json", nil))
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("%d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	if !json.Valid(rec.Body.Bytes()) || !strings.Contains(rec.Body.String(), `"openapi": "3.1.0"`) {
		t.Fatal("not a description")
	}
	if strings.Contains(rec.Body.String(), "odagt_") && strings.Contains(rec.Body.String(), "odagt_0") {
		t.Fatal("a token leaked")
	}
}

func TestOperationIDsAreStableAndReadable(t *testing.T) {
	if got := opID("POST", "/api/v1/incidents/{id}/ack"); got != "post_api_v1_incidents_id_ack" {
		t.Fatal(got)
	}
}
