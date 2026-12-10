package api

import (
	"context"
	"strings"
	"testing"

	"github.com/openduty/openduty/internal/tenancy"
)

func (e *env) viewerToken() string {
	e.t.Helper()
	ctx := context.Background()
	email := uniq("v") + "@x.test"
	uid, err := e.store.Register(ctx, e.org, email, "Viewer", "correct-horse-1")
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		_, err := tx.Exec(ctx, `INSERT INTO membership (user_id, org_id, role) VALUES ($1,$2,'viewer')`, uid, e.org)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	var l struct{ Token string }
	e.call("POST", "/api/v1/auth/login", "", map[string]any{"email": email, "password": "correct-horse-1"}, 200, &l)
	return l.Token
}

func (e *env) serviceRunbook(id string) string {
	e.t.Helper()
	var l struct {
		Services []struct {
			ID      string `json:"id"`
			Runbook string `json:"runbook_url"`
		}
	}
	e.call("GET", "/api/v1/services", e.token, nil, 200, &l)
	for _, s := range l.Services {
		if s.ID == id {
			return s.Runbook
		}
	}
	e.t.Fatal("service not listed")
	return ""
}

func (e *env) incidentRunbook(id string) string {
	e.t.Helper()
	var r struct {
		Incident struct {
			Runbook string `json:"runbook_url"`
		}
	}
	e.call("GET", "/api/v1/incidents/"+id, e.token, nil, 200, &r)
	return r.Incident.Runbook
}

func TestRunbookURLIsValidatedStoredAndShownOnIncidents(t *testing.T) {
	e := newEnv(t)
	bad := []string{
		"javascript:alert(1)", "data:text/html,<script>1</script>", "ftp://files.test/rb", "//rb.test/x", "rb.test/x", "https://",
		"https://user:pw@wiki.test/rb", "https://wiki.test/a b", "https://wiki.test/\r\nX: y", "https://wiki.test/" + strings.Repeat("a", 2100),
	}
	for _, u := range bad {
		e.call("PATCH", "/api/v1/services/"+e.svc, e.token, ruleBody{"runbook_url": u}, 400, nil)
		e.call("POST", "/api/v1/services", e.token, ruleBody{"name": "n", "slug": uniq("s"), "escalation_policy_id": e.policy, "runbook_url": u}, 400, nil)
	}
	if got := e.serviceRunbook(e.svc); got != "" {
		t.Fatalf("a refused URL must not be stored, got %q", got)
	}

	e.call("PATCH", "/api/v1/services/"+e.svc, e.token, ruleBody{"runbook_url": "https://wiki.test/runbooks/web?x=1#top"}, 200, nil)
	if got := e.serviceRunbook(e.svc); got != "https://wiki.test/runbooks/web?x=1#top" {
		t.Fatal(got)
	}
	_, id := e.alert("trigger", "rb")
	if got := e.incidentRunbook(id); got != "https://wiki.test/runbooks/web?x=1#top" {
		t.Fatalf("incident detail: %q", got)
	}
	var l struct {
		Incidents []struct {
			ID      string `json:"id"`
			Runbook string `json:"runbook_url"`
		}
	}
	e.call("GET", "/api/v1/incidents", e.token, nil, 200, &l)
	found := false
	for _, i := range l.Incidents {
		if i.ID == id {
			found = true
			if i.Runbook == "" {
				t.Fatal("incident list must carry the runbook too")
			}
		}
	}
	if !found {
		t.Fatal("incident not listed")
	}

	// Changing something else keeps it; an empty string clears it.
	e.call("PATCH", "/api/v1/services/"+e.svc, e.token, ruleBody{"name": "renamed"}, 200, nil)
	if got := e.serviceRunbook(e.svc); got == "" {
		t.Fatal("a PATCH that does not mention runbook_url must keep it")
	}
	e.call("PATCH", "/api/v1/services/"+e.svc, e.token, ruleBody{"runbook_url": ""}, 200, nil)
	if got := e.serviceRunbook(e.svc); got != "" || e.incidentRunbook(id) != "" {
		t.Fatal("an empty string clears the runbook")
	}

	// Created with one.
	var out struct{ ID string }
	e.call("POST", "/api/v1/services", e.token, ruleBody{"name": "with rb", "slug": uniq("s"), "escalation_policy_id": e.policy, "runbook_url": "http://wiki.test/x"}, 201, &out)
	if e.serviceRunbook(out.ID) != "http://wiki.test/x" {
		t.Fatal("create")
	}
	e.call("PATCH", "/api/v1/services/"+e.svc, e.token, ruleBody{"name": "  "}, 400, nil)
	e.call("PATCH", "/api/v1/services/00000000-0000-0000-0000-000000000000", e.token, ruleBody{"name": "x"}, 404, nil)
}

func TestServiceEditsAreManagerOnlyAndTenantIsolated(t *testing.T) {
	a, b := newEnv(t), newEnv(t)
	_, responder := a.newResponder()
	a.call("PATCH", "/api/v1/services/"+a.svc, responder, ruleBody{"runbook_url": "https://x.test"}, 403, nil)
	b.call("PATCH", "/api/v1/services/"+a.svc, b.token, ruleBody{"runbook_url": "https://evil.test"}, 404, nil)
	if a.serviceRunbook(a.svc) != "" {
		t.Fatal("another org changed this service")
	}
}

type reviewResp struct {
	Review struct {
		Saved     bool   `json:"saved"`
		Body      string `json:"body"`
		Status    string `json:"status"`
		UpdatedBy string `json:"updated_by"`
	} `json:"review"`
	Draft    string `json:"draft"`
	Resolved bool   `json:"resolved"`
}

func (e *env) review(id string) (r reviewResp) {
	e.t.Helper()
	e.call("GET", "/api/v1/incidents/"+id+"/review", e.token, nil, 200, &r)
	return
}

func TestReviewStartsAsADraftFromTheTimelineAndKeepsEdits(t *testing.T) {
	e := newEnv(t)
	_, id := e.alert("trigger", "disk")
	e.call("POST", "/api/v1/incidents/"+id+"/ack", e.token, nil, 200, nil)
	e.call("POST", "/api/v1/incidents/"+id+"/resolve", e.token, ruleBody{"note": "freed space"}, 200, nil)

	r := e.review(id)
	if r.Review.Saved || r.Review.Body != r.Draft || r.Review.Status != "draft" || !r.Resolved {
		t.Fatalf("unsaved review should be the draft: %+v", r.Review)
	}
	for _, want := range []string{"# Post-incident review: db down disk", "| Service | web |", "| Severity | critical |", "Triggered", "Acknowledged by Owner", "Resolved by Owner", "freed space", "## Root cause", "## Action items"} {
		if !strings.Contains(r.Draft, want) {
			t.Errorf("draft lacks %q:\n%s", want, r.Draft)
		}
	}
	if strings.Contains(r.Draft, "user:") {
		t.Errorf("actors must be shown as names, not ids:\n%s", r.Draft)
	}

	edited := strings.Replace(r.Draft, "_What happened, in a sentence or two._", "Disk filled by logs.", 1)
	e.call("PUT", "/api/v1/incidents/"+id+"/review", e.token, ruleBody{"body": edited, "status": "final"}, 200, nil)
	r2 := e.review(id)
	if !r2.Review.Saved || r2.Review.Body != edited || r2.Review.Status != "final" || r2.Review.UpdatedBy != "Owner" {
		t.Fatalf("%+v", r2.Review)
	}
	if r2.Draft != r.Draft {
		t.Fatal("the fresh draft is still offered beside the saved review")
	}
	// Saving again replaces it rather than adding a second review.
	e.call("PUT", "/api/v1/incidents/"+id+"/review", e.token, ruleBody{"body": edited + "\nmore", "status": "draft"}, 200, nil)
	if r3 := e.review(id); r3.Review.Body != edited+"\nmore" || r3.Review.Status != "draft" {
		t.Fatalf("%+v", r3.Review)
	}
	var n int
	ctx := context.Background()
	if err := e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM incident_review WHERE incident_id = $1::uuid`, id).Scan(&n)
	}); err != nil || n != 1 {
		t.Fatalf("%d reviews, %v", n, err)
	}
}

func TestReviewValidationAndFinalNeedsAResolvedIncident(t *testing.T) {
	e := newEnv(t)
	_, id := e.alert("trigger", "rv")
	put := func(body ruleBody, want int) []byte {
		return e.call("PUT", "/api/v1/incidents/"+id+"/review", e.token, body, want, nil)
	}
	if b := put(ruleBody{"body": "notes", "status": "final"}, 400); !strings.Contains(string(b), "resolve the incident") {
		t.Fatalf("%s", b)
	}
	put(ruleBody{"body": "working notes while it is open"}, 200) // a draft of an open incident is fine
	put(ruleBody{"body": ""}, 400)
	put(ruleBody{"body": "   \n "}, 400)
	put(ruleBody{"body": "x", "status": "published"}, 400)
	put(ruleBody{"body": strings.Repeat("é", 50001)}, 400)
	put(ruleBody{"body": strings.Repeat("é", 50000)}, 200) // the limit counts characters, not bytes
	e.call("POST", "/api/v1/incidents/"+id+"/resolve", e.token, nil, 200, nil)
	put(ruleBody{"body": "done", "status": "final"}, 200)
	e.call("PUT", "/api/v1/incidents/00000000-0000-0000-0000-000000000000/review", e.token, ruleBody{"body": "x"}, 404, nil)
	e.call("GET", "/api/v1/incidents/00000000-0000-0000-0000-000000000000/review", e.token, nil, 404, nil)
	e.call("GET", "/api/v1/incidents/not-a-uuid/review", e.token, nil, 400, nil)
}

func TestReviewPermissionsAndTenantIsolation(t *testing.T) {
	a, b := newEnv(t), newEnv(t)
	_, id := a.alert("trigger", "perm")
	_, responder := a.newResponder()
	viewer := a.viewerToken()
	a.call("GET", "/api/v1/incidents/"+id+"/review", viewer, nil, 200, nil)
	a.call("PUT", "/api/v1/incidents/"+id+"/review", viewer, ruleBody{"body": "x"}, 403, nil)
	a.call("PUT", "/api/v1/incidents/"+id+"/review", responder, ruleBody{"body": "from a responder"}, 200, nil)
	if got := a.review(id).Review.Body; got != "from a responder" {
		t.Fatal(got)
	}
	b.call("GET", "/api/v1/incidents/"+id+"/review", b.token, nil, 404, nil)
	b.call("PUT", "/api/v1/incidents/"+id+"/review", b.token, ruleBody{"body": "hijack"}, 404, nil)
	if got := a.review(id).Review.Body; got != "from a responder" {
		t.Fatal("another org changed the review")
	}
}

func TestADraftNeverCopiesRecipientsOrPayloads(t *testing.T) {
	e := newEnv(t)
	_, id := e.send(e.svcTok, ruleBody{"dedup_key": "leak", "summary": "x", "severity": "critical", "details": ruleBody{"password": "hunter2-secret", "email": "victim@x.test"}})
	d := e.review(id).Draft
	for _, secret := range []string{"hunter2-secret", "victim@x.test", "+15550001"} {
		if strings.Contains(d, secret) {
			t.Fatalf("the draft leaked %q:\n%s", secret, d)
		}
	}
}
