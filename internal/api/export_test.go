package api

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func (e *env) rawGet(path, tok string) (int, http.Header, []byte) {
	e.t.Helper()
	req, _ := http.NewRequest("GET", e.srv.URL+path, nil)
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, b
}

// Every table that holds an organization's rows is either exported or exempt with a reason, and every column of an
// exported table is either exported or withheld on purpose. A new table or column fails this until someone decides.
func TestExportCoversEveryTableAndColumn(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	exported := map[string]exportSet{}
	names := map[string]bool{}
	for _, s := range exportSets {
		if names[s.Name] {
			t.Errorf("export name %q is used twice", s.Name)
		}
		names[s.Name] = true
		if s.Table != "" {
			exported[s.Table] = s
		}
	}
	sensitive := regexp.MustCompile(`(?i)hash|secret|token|password|totp|salt|_enc$|private|credential`)
	e.ownerExec(func(c *pgx.Conn) {
		rows, err := c.Query(ctx, `SELECT c.table_name, c.column_name FROM information_schema.columns c JOIN information_schema.tables t USING (table_schema, table_name)
			WHERE c.table_schema = 'public' AND t.table_type = 'BASE TABLE' ORDER BY c.table_name, c.ordinal_position`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		columns := map[string][]string{}
		for rows.Next() {
			var tb, col string
			if err := rows.Scan(&tb, &col); err != nil {
				t.Fatal(err)
			}
			columns[tb] = append(columns[tb], col)
		}
		for tb, cs := range columns {
			hasOrg := false
			for _, c := range cs {
				hasOrg = hasOrg || c == "org_id"
			}
			if !hasOrg || strings.HasPrefix(tb, "check_result") {
				continue // not an organization's rows, or raw check results (partitioned by day, exempt as a family)
			}
			s, isExported := exported[tb]
			_, isExempt := exportExempt[tb]
			switch {
			case isExported && isExempt:
				t.Errorf("%s is both exported and exempt", tb)
			case !isExported && !isExempt:
				t.Errorf("table %s holds organization rows but is neither exported nor in exportExempt: decide which, and why", tb)
			}
			if !isExported {
				continue
			}
			want := map[string]string{"org_id": "left out"}
			for _, c := range s.Cols {
				want[c] = "exported"
				if sensitive.MatchString(c) && c != "token_hint" {
					t.Errorf("%s.%s looks like a credential but is exported", tb, c)
				}
			}
			for _, c := range s.Withheld {
				if want[c] != "" {
					t.Errorf("%s.%s is both exported and withheld", tb, c)
				}
				want[c] = "withheld"
			}
			for _, c := range cs {
				if want[c] == "" {
					t.Errorf("column %s.%s is neither exported nor listed as withheld: decide which", tb, c)
				}
				delete(want, c)
			}
			for c := range want {
				t.Errorf("export lists %s.%s, which does not exist", tb, c)
			}
		}
		for tb := range exportExempt {
			if _, ok := columns[tb]; !ok {
				t.Errorf("exportExempt lists %s, which is not a table", tb)
			}
		}
		for tb := range exported {
			if _, ok := columns[tb]; !ok {
				t.Errorf("export lists table %s, which does not exist", tb)
			}
		}
	})
}

func TestExportDownloadsEverythingAndNothingSecret(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	svcID, svcTok := e.newService("Checkout")
	_, inc := e.send(svcTok, ruleBody{"summary": `=HYPERLINK("http://evil.test","click")`, "dedup_key": uniq("k")})
	if inc == "" {
		t.Fatal("no incident")
	}
	_, memberEmail, _ := e.newMember("responder")

	// A second organization has its own service: it must not appear.
	other, err := e.store.CreateOrg(ctx, "Elsewhere", uniq("else"))
	if err != nil {
		t.Fatal(err)
	}
	e.ownerExec(func(c *pgx.Conn) {
		if _, err := c.Exec(ctx, `INSERT INTO langfuse_hook(org_id,service_id,project_id,secret_enc,secret_hash)
 SELECT org_id,id,'export-project','sealed',gen_random_uuid()::text::bytea FROM service WHERE id=$1`, svcID); err != nil {
			t.Fatal(err)
		}
		var pol string
		if err := c.QueryRow(ctx, `INSERT INTO escalation_policy (org_id, name) VALUES ($1::uuid,'p') RETURNING id::text`, other).Scan(&pol); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Exec(ctx, `INSERT INTO service (org_id, name, slug, escalation_policy_id) VALUES ($1::uuid,'Other org service','os',$2::uuid)`, other, pol); err != nil {
			t.Fatal(err)
		}
	})

	// JSON.
	status, hdr, body := e.rawGet("/api/v1/export", e.token)
	if status != 200 || !strings.HasPrefix(hdr.Get("Content-Disposition"), `attachment; filename="openduty-export-`) || hdr.Get("Content-Type") != "application/json" || hdr.Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %v", status, hdr)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatalf("not valid JSON: %v", err)
	}
	for _, s := range exportSets {
		if _, ok := doc[s.Name]; !ok {
			t.Errorf("missing section %q", s.Name)
		}
	}
	if !bytes.Contains(doc["langfuse_hooks"], []byte("export-project")) || bytes.Contains(doc["langfuse_hooks"], []byte("secret_hash")) {
		t.Errorf("unexpected Langfuse hook fields in export")
	}
	var services []struct {
		ID, Name string
	}
	json.Unmarshal(doc["services"], &services)
	found := false
	for _, s := range services {
		found = found || (s.ID == svcID && s.Name == "Checkout")
	}
	if !found {
		t.Errorf("the service is missing: %s", doc["services"])
	}
	if !bytes.Contains(doc["members"], []byte(memberEmail)) {
		t.Errorf("the member is missing: %s", doc["members"])
	}
	var incidents []struct{ ID, Title string }
	json.Unmarshal(doc["incidents"], &incidents)
	if len(incidents) == 0 || !strings.Contains(string(doc["incident_events"]), inc) {
		t.Errorf("incident or its timeline missing: %s", doc["incidents"])
	}
	// Nothing from another organization, no credentials of ours.
	for _, bad := range []string{"Other org service", svcTok, "token_hash", "fingerprint", "secret_enc", "ping_token_hash", "session_hash", "password"} {
		if i := bytes.Index(body, []byte(bad)); i >= 0 {
			t.Errorf("the export contains %q: ...%s...", bad, body[max(0, i-80):min(len(body), i+80)])
		}
	}
	var counts map[string]int
	json.Unmarshal(doc["counts"], &counts)
	if counts["services"] < 1 || counts["incidents"] < 1 {
		t.Errorf("counts: %v", counts)
	}

	// CSV: a zip with one file per section and a manifest; a cell that starts like a formula is defanged.
	status, hdr, zipBody := e.rawGet("/api/v1/export?format=csv", e.token)
	if status != 200 || hdr.Get("Content-Type") != "application/zip" || !strings.HasSuffix(hdr.Get("Content-Disposition"), `.zip"`) {
		t.Fatalf("%d %v", status, hdr)
	}
	zr, err := zip.NewReader(bytes.NewReader(zipBody), int64(len(zipBody)))
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	read := func(name string) [][]string {
		for _, f := range zr.File {
			if f.Name == name {
				rc, _ := f.Open()
				defer rc.Close()
				recs, err := csv.NewReader(rc).ReadAll()
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				return recs
			}
		}
		t.Fatalf("no %s in the archive", name)
		return nil
	}
	for _, f := range zr.File {
		files = append(files, f.Name)
	}
	sort.Strings(files)
	if len(files) != len(exportSets)+1 {
		t.Errorf("files: %v", files)
	}
	recs := read("incidents.csv")
	if len(recs) < 2 || recs[0][0] != "id" {
		t.Fatalf("%v", recs)
	}
	titleCol := -1
	for i, c := range recs[0] {
		if c == "title" {
			titleCol = i
		}
	}
	if got := recs[1][titleCol]; !strings.HasPrefix(got, "'=") {
		t.Errorf("a title starting with = must be defanged for spreadsheets, got %q", got)
	}
	if bytes.Contains(zipBody, []byte("Other org service")) {
		t.Error("another organization's data is in the archive")
	}

	// The audit log records it, with who and which format.
	_, _, body = e.rawGet("/api/v1/export", e.token)
	var again map[string]json.RawMessage
	json.Unmarshal(body, &again)
	if !bytes.Contains(again["audit_log"], []byte("export.create")) {
		t.Errorf("no export.create in the audit log")
	}
}

func TestExportIsForAdministratorsOnly(t *testing.T) {
	e := newEnv(t)
	for _, role := range []string{"viewer", "responder"} {
		_, _, tok := e.newMember(role)
		if st, _, _ := e.rawGet("/api/v1/export", tok); st != 403 {
			t.Errorf("%s: %d", role, st)
		}
	}
	if st, _, _ := e.rawGet("/api/v1/export", ""); st != 401 {
		t.Errorf("no login: %d", st)
	}
	if st, _, _ := e.rawGet("/api/v1/export?format=xml", e.token); st != 400 {
		t.Errorf("bad format: %d", st)
	}
	// An automation token, even one with every scope, is refused.
	var a struct{ Token string }
	e.call("POST", "/api/v1/automation-agents", e.token, map[string]any{"name": "ex", "role": "responder", "scopes": []string{"read", "ack", "note"}}, 201, &a)
	if st, _, _ := e.rawGet("/api/v1/export", a.Token); st != 403 {
		t.Errorf("automation token: %d", st)
	}
	// One export of an organization at a time.
	e.exportBusyFor(e.org, func() {
		if st, h, _ := e.rawGet("/api/v1/export", e.token); st != 429 || h.Get("Retry-After") == "" {
			t.Errorf("second export while one runs: %d", st)
		}
	})
	if st, _, _ := e.rawGet("/api/v1/export", e.token); st != 200 {
		t.Errorf("after it finished: %d", st)
	}
}

func (e *env) exportBusyFor(org string, fn func()) {
	exportBusy.Store(org, struct{}{})
	defer exportBusy.Delete(org)
	fn()
}
