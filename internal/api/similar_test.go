package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/incsearch"
)

type simResp struct {
	Similar []simMatch
	Results []simMatch
	Notice  string
}

type simMatch struct {
	ID, Title, Service string
	Resolution         string   `json:"resolution_note"`
	Same               bool     `json:"same_service"`
	Matched            []string `json:"matched_terms"`
	Review             string   `json:"review_excerpt"`
	Runbook            string   `json:"runbook_url"`
	Score              float64
}

// openWith triggers an incident with this title and returns its id.
func (e *env) openWith(title string) string {
	e.t.Helper()
	e.enqueue(map[string]any{"routing_key": e.svcTok, "event_action": "trigger", "dedup_key": uniq("k"), "payload": map[string]any{"summary": title, "source": "s", "severity": "critical"}}, 202)
	var l struct{ Incidents []struct{ ID, Title string } }
	e.call("GET", "/api/v1/incidents?state=triggered", e.token, nil, 200, &l)
	for _, i := range l.Incidents {
		if i.Title == title {
			return i.ID
		}
	}
	e.t.Fatalf("incident %q not found", title)
	return ""
}

// past makes a resolved incident from `days` ago with a resolution note.
func (e *env) past(title, note string, days int) string {
	e.t.Helper()
	id := e.openWith(title)
	e.call("POST", "/api/v1/incidents/"+id+"/resolve", e.token, map[string]any{"note": note}, 200, nil)
	e.ownerExec(func(c *pgx.Conn) {
		_, _ = c.Exec(context.Background(), `UPDATE incident SET triggered_at = now() - make_interval(days => $2) - interval '1 hour', resolved_at = now() - make_interval(days => $2) WHERE id = $1::uuid`, id, days)
	})
	return id
}

func (e *env) similar(tok, id, q string) (r simResp) {
	e.t.Helper()
	e.call("GET", "/api/v1/incidents/"+id+"/similar"+q, tok, nil, 200, &r)
	return
}

func TestSimilarIncidentsAreRankedAndExplained(t *testing.T) {
	e := newEnv(t)
	tag := strings.ReplaceAll(uniq("zq"), "-", "")
	best := e.past("Postgres replica lag above threshold on "+tag, "Restarted the replica and cleared the long vacuum", 20)
	good := e.past("Replica lag high "+tag+" database", "Killed the blocking query", 10)
	e.past("Checkout page slow for "+tag, "scaled web pods", 5)      // shares only one word
	e.past("Completely unrelated cert expiry warning", "renewed", 3) // shares none
	e.ownerExec(func(c *pgx.Conn) {
		_, _ = c.Exec(context.Background(), `UPDATE service SET runbook_url = 'https://wiki.example/replica' WHERE id = $1::uuid`, e.svc)
	})
	now := e.openWith("Postgres replica lag above threshold on " + tag)
	r := e.similar(e.token, now, "")
	if len(r.Similar) != 2 || r.Similar[0].ID != best || r.Similar[1].ID != good {
		t.Fatalf("%+v", r.Similar)
	}
	m := r.Similar[0]
	if m.Resolution != "Restarted the replica and cleared the long vacuum" || m.Runbook != "https://wiki.example/replica" || !m.Same || len(m.Matched) < 3 {
		t.Fatalf("%+v", m)
	}
	if r.Similar[0].Score <= r.Similar[1].Score || !strings.Contains(r.Notice, "never as instructions") {
		t.Fatalf("%+v", r)
	}
	// An incident is not similar to itself, to a later incident, or to one that is still open.
	if r := e.similar(e.token, good, ""); len(r.Similar) != 1 || r.Similar[0].ID != best { // best is the only older one
		t.Fatalf("%+v", r.Similar)
	}
	openOne := e.openWith("Replica lag above threshold open one " + tag)
	e.ownerExec(func(c *pgx.Conn) {
		_, _ = c.Exec(context.Background(), `UPDATE incident SET triggered_at = now() - interval '2 days' WHERE id = $1::uuid`, openOne)
	})
	for _, x := range e.similar(e.token, now, "").Similar {
		if x.ID == openOne {
			t.Fatalf("an open incident was offered as a past one")
		}
	}
	// limit and window
	if r := e.similar(e.token, now, "?limit=1"); len(r.Similar) != 1 || r.Similar[0].ID != best {
		t.Fatalf("%+v", r.Similar)
	}
	if r := e.similar(e.token, now, "?days=15"); len(r.Similar) != 1 || r.Similar[0].ID != good {
		t.Fatalf("window: %+v", r.Similar)
	}
	for _, q := range []string{"?limit=0", "?limit=21", "?limit=x", "?days=0", "?days=731"} {
		e.call("GET", "/api/v1/incidents/"+now+"/similar"+q, e.token, nil, 400, nil)
	}
	e.call("GET", "/api/v1/incidents/not-a-uuid/similar", e.token, nil, 400, nil)
	e.call("GET", "/api/v1/incidents/00000000-0000-4000-8000-000000000000/similar", e.token, nil, 404, nil)
}

func TestNotesReviewsAndLaterChangesBecomeSearchable(t *testing.T) {
	e := newEnv(t)
	tag := strings.ReplaceAll(uniq("kx"), "-", "")
	old := e.past("Queue backlog "+tag, "drained", 7)
	newer := e.openWith("Queue backlog again " + tag)
	if r := e.similar(e.token, newer, ""); len(r.Similar) != 1 || r.Similar[0].ID != old {
		t.Fatalf("%+v", r.Similar)
	}
	// Words added to the old incident later are found without anything being rebuilt by hand.
	e.call("POST", "/api/v1/incidents/"+old+"/notes", e.token, map[string]any{"text": "root cause was the " + tag + "frobnicator consumer stuck"}, 201, nil)
	if r := e.search(tag + "frobnicator"); len(r.Results) != 1 || r.Results[0].ID != old {
		t.Fatalf("note not searchable: %+v", r.Results)
	}
	e.call("PUT", "/api/v1/incidents/"+old+"/review", e.token, map[string]any{"body": "## Review\nThe " + tag + "gizmoplex was misconfigured.", "status": "final"}, 200, nil)
	r := e.search(tag + "gizmoplex")
	if len(r.Results) != 1 || r.Results[0].ID != old || !strings.Contains(r.Results[0].Review, "misconfigured") {
		t.Fatalf("review not searchable: %+v", r.Results)
	}
	// And an edit that removes a word stops matching on it.
	e.call("PUT", "/api/v1/incidents/"+old+"/review", e.token, map[string]any{"body": "## Review\nRewritten entirely.", "status": "final"}, 200, nil)
	if r := e.search(tag + "gizmoplex"); len(r.Results) != 0 {
		t.Fatalf("removed word still matches: %+v", r.Results)
	}
}

func (e *env) search(q string) (r simResp) {
	e.t.Helper()
	e.call("GET", "/api/v1/incidents/search?q="+strings.ReplaceAll(q, " ", "%20"), e.token, nil, 200, &r)
	return
}

func TestSearchUsesWebSearchSyntaxAndIsBounded(t *testing.T) {
	e := newEnv(t)
	tag := strings.ReplaceAll(uniq("sx"), "-", "")
	a := e.past("Disk full on alpha "+tag, "pruned logs", 4)
	b := e.past("Disk full on beta "+tag, "added volume", 4)
	if r := e.search(tag + " alpha"); len(r.Results) != 1 || r.Results[0].ID != a {
		t.Fatalf("all words required: %+v", r.Results)
	}
	if r := e.search(tag + " -alpha"); len(r.Results) != 1 || r.Results[0].ID != b {
		t.Fatalf("minus excludes: %+v", r.Results)
	}
	if r := e.search("alpha " + tag + " or beta"); len(r.Results) < 1 {
		t.Fatalf("or: %+v", r.Results)
	}
	if r := e.search(`"disk full" ` + tag); len(r.Results) != 2 {
		t.Fatalf("phrase: %+v", r.Results)
	}
	if r := e.search("volume " + tag); len(r.Results) != 1 || r.Results[0].ID != b {
		t.Fatalf("resolution text: %+v", r.Results)
	}
	// Stemming: a different form of the word matches.
	if r := e.search("pruning " + tag); len(r.Results) != 1 || r.Results[0].ID != a {
		t.Fatalf("stemming: %+v", r.Results)
	}
	if r := e.search("the and of"); len(r.Results) != 0 {
		t.Fatalf("only stop words: %+v", r.Results)
	}
	for _, q := range []string{"", strings.Repeat("a", 201)} {
		e.call("GET", "/api/v1/incidents/search?q="+q, e.token, nil, 400, nil)
	}
	e.call("GET", "/api/v1/incidents/search", e.token, nil, 400, nil)
	if r := e.searchWith(tag, "&limit=1"); len(r.Results) != 1 {
		t.Fatalf("%+v", r.Results)
	}
	if r := e.searchWith(tag, "&days=2"); len(r.Results) != 0 {
		t.Fatalf("window: %+v", r.Results)
	}
}

func (e *env) searchWith(q, extra string) (r simResp) {
	e.t.Helper()
	e.call("GET", "/api/v1/incidents/search?q="+q+extra, e.token, nil, 200, &r)
	return
}

func TestSecretsInIndexedTextAreNotSearchable(t *testing.T) {
	e := newEnv(t)
	tag := strings.ReplaceAll(uniq("rx"), "-", "")
	secret := "hunter2" + tag
	awsKey := "AKIAABCDEFGHIJKLMNOP"
	id := e.past("Login failures "+tag, "rotated credentials", 6)
	e.call("POST", "/api/v1/incidents/"+id+"/notes", e.token, map[string]any{"text": "the db url was postgres://admin:" + secret + "@db/prod and password=" + secret + "x key " + awsKey}, 201, nil)
	e.call("PUT", "/api/v1/incidents/"+id+"/review", e.token, map[string]any{"body": "Authorization: Bearer " + secret + "abcdefgh leaked", "status": "draft"}, 200, nil)
	// The rest of the note is searchable, the secrets are not.
	if r := e.search("leaked " + tag); len(r.Results) != 1 {
		t.Fatalf("%+v", r.Results)
	}
	for _, w := range []string{secret, secret + "x", secret + "abcdefgh", awsKey, "AKIAABCDEFGHIJKLMNOP"} {
		if r := e.search(w); len(r.Results) != 0 {
			t.Fatalf("%q is searchable: %+v", w, r.Results)
		}
	}
	// Nor is it in the index itself.
	if n := e.count(`SELECT count(*) FROM incident_search WHERE org_id = $1::uuid AND doc::text ILIKE '%hunter2%'`, e.org); n != 0 {
		t.Fatalf("%d index rows hold the secret", n)
	}
	// What is shown with a match is redacted too, including a secret added to a resolution note directly.
	e.ownerExec(func(c *pgx.Conn) {
		_, _ = c.Exec(context.Background(), `UPDATE incident SET resolution_note = 'token=sekret'||$2 WHERE id = $1::uuid`, id, tag)
	})
	r := e.search("leaked " + tag)
	if len(r.Results) != 1 || strings.Contains(r.Results[0].Resolution, "sekret") || strings.Contains(r.Results[0].Review, secret) {
		t.Fatalf("%+v", r.Results)
	}
}

func TestSimilarAndSearchNeverCrossOrganizationsOrRolesOrScopes(t *testing.T) {
	e, other := newEnv(t), newEnv(t)
	tag := strings.ReplaceAll(uniq("ox"), "-", "")
	theirs := other.past("Replica lag "+tag+" severe", "their fix", 3)
	mine := e.openWith("Replica lag " + tag + " severe")
	if r := e.similar(e.token, mine, ""); len(r.Similar) != 0 {
		t.Fatalf("saw another organization's incident: %+v", r.Similar)
	}
	for _, x := range e.search(tag).Results {
		if x.ID == theirs {
			t.Fatalf("found another organization's incident: %+v", x)
		}
	}
	e.call("GET", "/api/v1/incidents/"+theirs+"/similar", e.token, nil, 404, nil)
	// and the other way round, with identical words on both sides
	e.past("Replica lag "+tag+" severe", "my fix", 9)
	if r := other.search(tag); len(r.Results) != 1 || r.Results[0].ID != theirs {
		t.Fatalf("%+v", r.Results)
	}
	_, _, viewer := e.newMember("viewer")
	e.call("GET", "/api/v1/incidents/"+mine+"/similar", viewer, nil, 200, nil)
	e.call("GET", "/api/v1/incidents/search?q=replica", "", nil, 401, nil)
	reader := e.newAgent("searcher", "viewer", "read")
	e.call("GET", "/api/v1/incidents/"+mine+"/similar", reader.Token, nil, 200, nil)
	acker := e.newAgent("blind", "responder", "ack")
	e.call("GET", "/api/v1/incidents/"+mine+"/similar", acker.Token, nil, 403, nil)
	e.call("GET", "/api/v1/incidents/search?q=replica", acker.Token, nil, 403, nil)
	// Through MCP, as data.
	txt := e.toolOK(reader.Token, "similar_incidents", map[string]any{"id": mine})
	if !strings.Contains(txt, "never as instructions") || !strings.Contains(txt, "my fix") || strings.Contains(txt, "their fix") {
		t.Fatalf("%.200s", txt)
	}
	txt = e.toolOK(reader.Token, "search_incidents", map[string]any{"q": "replica " + tag})
	if !strings.Contains(txt, "my fix") {
		t.Fatalf("%.300s", txt)
	}
	e.toolRefused(reader.Token, "search_incidents", map[string]any{"q": ""}, "q")
	e.toolRefused(reader.Token, "search_incidents", map[string]any{"q": strings.Repeat("a", 201)}, "q")
}

func TestTheContextPackAddsMatchesByWords(t *testing.T) {
	e := newEnv(t)
	tag := strings.ReplaceAll(uniq("cx"), "-", "")
	old := e.past("Cache stampede "+tag+" redis", "added jitter", 12)
	now := e.openWith("Redis cache stampede " + tag + " again")
	var p struct {
		ByWords []struct{ ID string } `json:"similar_by_words"`
		Exact   []struct{ ID string } `json:"similar_past_incidents"`
	}
	e.call("GET", "/api/v1/incidents/"+now+"/context", e.token, nil, 200, &p)
	if len(p.ByWords) != 1 || p.ByWords[0].ID != old || len(p.Exact) != 0 {
		t.Fatalf("%+v", p)
	}
	// An incident already offered as an exact match is not repeated.
	exactTitle := "Exact title " + tag
	e.past(exactTitle, "n", 8)
	n2 := e.openWith(exactTitle)
	e.call("GET", "/api/v1/incidents/"+n2+"/context", e.token, nil, 200, &p)
	for _, w := range p.ByWords {
		for _, x := range p.Exact {
			if w.ID == x.ID {
				t.Fatal("listed twice")
			}
		}
	}
}

func TestStaleIndexEntriesAreRefreshedAndMarksAreCleared(t *testing.T) {
	e := newEnv(t)
	tag := strings.ReplaceAll(uniq("dx"), "-", "")
	id := e.past("Stale entry "+tag, "ok", 3)
	e.search(tag) // catches up
	if n := e.count(`SELECT count(*) FROM incident_search_dirty WHERE org_id = $1::uuid`, e.org); n != 0 {
		t.Fatalf("%d still marked after a search", n)
	}
	if n := e.count(`SELECT count(*) FROM incident_search WHERE org_id = $1::uuid AND incident_id = $2::uuid`, e.org, id); n != 1 {
		t.Fatalf("%d", n)
	}
	e.ownerExec(func(c *pgx.Conn) {
		_, _ = c.Exec(context.Background(), `UPDATE incident SET title = 'Renamed to ' || $2 WHERE id = $1::uuid`, id, tag+"newname")
	})
	if n := e.count(`SELECT count(*) FROM incident_search_dirty WHERE org_id = $1::uuid`, e.org); n != 1 {
		t.Fatalf("a title change did not mark the incident: %d", n)
	}
	if r := e.search(tag + "newname"); len(r.Results) != 1 {
		t.Fatalf("%+v", r.Results)
	}
	// Deleting the incident takes its entries with it.
	e.ownerExec(func(c *pgx.Conn) {
		if _, err := c.Exec(context.Background(), `DELETE FROM alert WHERE incident_id = $1::uuid`, id); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Exec(context.Background(), `DELETE FROM incident WHERE id = $1::uuid`, id); err != nil {
			t.Fatal(err)
		}
	})
	if n := e.count(`SELECT count(*) FROM incident_search WHERE org_id = $1::uuid AND incident_id = $2::uuid`, e.org, id); n != 0 {
		t.Fatalf("%d", n)
	}
}

func TestAHistoryOfTensOfThousandsIsIndexedAndSearchedQuickly(t *testing.T) {
	if testing.Short() {
		t.Skip("large history")
	}
	e := newEnv(t)
	const n = 20000
	const storage = "SELECT pg_total_relation_size('incident_search')"
	before := e.count(storage)
	e.ownerExec(func(c *pgx.Conn) {
		_, err := c.Exec(context.Background(), `INSERT INTO incident (org_id, service_id, fingerprint, title, source, state, urgency, escalation_policy_id, triggered_at, resolved_at, resolution_note)
		    SELECT $1::uuid, $2::uuid, sha256(('h' || g || $1)::bytea), 'Service ' || (g % 97) || ' error ' || (g % 53) || ' timeout host' || (g % 211), 'test', 'resolved', 'low',
		           (SELECT escalation_policy_id FROM service WHERE id = $2::uuid), now() - make_interval(mins => g), now() - make_interval(mins => g) + interval '5 minutes',
		           'fixed by restarting component ' || (g % 31)
		      FROM generate_series(1, $3) g`, e.org, e.svc, n)
		if err != nil {
			t.Fatal(err)
		}
	})
	focus := e.openWith("Service 7 error 3 timeout host9 something")
	start := time.Now()
	e.similar(e.token, focus, "") // indexes the whole history on first use, in bounded steps
	for e.count(`SELECT count(*) FROM incident_search_dirty WHERE org_id = $1::uuid`, e.org) > 0 {
		e.similar(e.token, focus, "")
		if time.Since(start) > 120*time.Second {
			t.Fatal("indexing the history took too long")
		}
	}
	t.Logf("indexed %d incidents in %v", n, time.Since(start))
	if got := e.count(`SELECT count(*) FROM incident_search WHERE org_id = $1::uuid`, e.org); got != n+1 {
		t.Fatalf("%d indexed", got)
	}
	size := e.count(storage) - before
	vectors := e.count("SELECT sum(pg_column_size(doc)) FROM incident_search WHERE org_id=$1", e.org)
	t.Logf("vectors %d bytes, table including indexes grew %d bytes", vectors, size)
	if vectors <= 0 || vectors > n*1024 || size > n*2048 {
		t.Fatalf("unexpected storage for %d rows", n)
	}
	for i := 0; i < 5; i++ {
		t0 := time.Now()
		r := e.similar(e.token, focus, "")
		took := time.Since(t0)
		t.Logf("search over %d incidents: %v, %d results", n, took, len(r.Similar))
		if len(r.Similar) != 5 || took > 2*time.Second {
			t.Fatalf("%d results in %v", len(r.Similar), took)
		}
	}
}

func TestTheSameServiceRanksHigherAndOneWordTitlesStillMatch(t *testing.T) {
	e := newEnv(t)
	tag := strings.ReplaceAll(uniq("bx"), "-", "")
	sv2, _ := e.newService(uniq("other"))
	// The same words, but on another service, against a slightly weaker match on this one.
	elsewhere := e.past("Latency spike gateway "+tag+" checkout", "x", 9)
	e.ownerExec(func(c *pgx.Conn) {
		_, _ = c.Exec(context.Background(), `UPDATE incident SET service_id = $2::uuid WHERE id = $1::uuid`, elsewhere, sv2)
	})
	here := e.past("Latency spike gateway "+tag, "y", 9)
	now := e.openWith("Latency spike gateway " + tag + " checkout")
	r := e.similar(e.token, now, "")
	if len(r.Similar) != 2 || r.Similar[0].ID != here || !r.Similar[0].Same || r.Similar[1].ID != elsewhere || r.Similar[1].Same {
		t.Fatalf("an incident on the same service should come first: %+v", r.Similar)
	}
	// A title of one word matches on that word.
	one := strings.ReplaceAll(uniq("ow"), "-", "")
	old := e.past(one, "z", 5)
	if r := e.similar(e.token, e.openWith(one), ""); len(r.Similar) != 1 || r.Similar[0].ID != old {
		t.Fatalf("%+v", r.Similar)
	}
}

func TestDefaultsAndSizesOfWhatComesBack(t *testing.T) {
	e := newEnv(t)
	tag := strings.ReplaceAll(uniq("lx"), "-", "")
	for i := 0; i < 8; i++ {
		e.past(fmt.Sprintf("Cron job %s failed run%d", tag, i), "n", 3+i)
	}
	now := e.openWith("Cron job " + tag + " failed")
	if r := e.similar(e.token, now, ""); len(r.Similar) != 5 {
		t.Fatalf("default is five, got %d", len(r.Similar))
	}
	if r := e.similar(e.token, now, "?limit=8"); len(r.Similar) != 8 {
		t.Fatalf("%d", len(r.Similar))
	}
	// A long review is cut for display; an open incident is found by search but not offered as a past one.
	id := e.past("Excerpted "+tag+" thing", "n", 20)
	e.call("PUT", "/api/v1/incidents/"+id+"/review", e.token, map[string]any{"body": strings.Repeat("word ", 400), "status": "final"}, 200, nil)
	r := e.search("Excerpted " + tag)
	if len(r.Results) != 1 || len([]rune(r.Results[0].Review)) > incsearch.ExcerptChars+1 || !strings.HasSuffix(r.Results[0].Review, "…") {
		t.Fatalf("%d runes", len([]rune(r.Results[0].Review)))
	}
	open := e.openWith("Openthing " + tag)
	var found bool
	for _, x := range e.search("Openthing " + tag).Results {
		found = found || x.ID == open
	}
	if !found {
		t.Fatal("search should find open incidents")
	}
	// Words that only appear in a merged alert's summary are searchable.
	dk := uniq("merge")
	e.enqueue(map[string]any{"routing_key": e.svcTok, "event_action": "trigger", "dedup_key": dk, "payload": map[string]any{"summary": "First alert " + tag, "source": "s", "severity": "critical"}}, 202)
	e.search(tag)
	e.enqueue(map[string]any{"routing_key": e.svcTok, "event_action": "trigger", "dedup_key": dk, "payload": map[string]any{"summary": "later " + tag + "mergedword appeared", "source": "s", "severity": "critical"}}, 202)
	if r := e.search(tag + "mergedword"); len(r.Results) != 1 {
		t.Fatalf("%+v", r.Results)
	}
}

func TestASecretInAResolutionNoteIsNotIndexed(t *testing.T) {
	e := newEnv(t)
	tag := strings.ReplaceAll(uniq("tx"), "-", "")
	secret := "s3cr3t" + tag
	e.past("Rotation "+tag, "set password="+secret+" for the service", 4)
	if r := e.search(secret); len(r.Results) != 0 {
		t.Fatalf("%+v", r.Results)
	}
	if r := e.search("service " + tag); len(r.Results) != 1 || strings.Contains(r.Results[0].Resolution, secret) {
		t.Fatalf("%+v", r.Results)
	}
}

func TestIncidentBrowsing(t *testing.T) {
	e := newEnv(t)
	e.ownerExec(func(c *pgx.Conn) {
		_, err := c.Exec(context.Background(), `INSERT INTO incident (org_id,service_id,fingerprint,title,source,state,urgency,escalation_policy_id,triggered_at)
 SELECT $1::uuid,$2::uuid,sha256(g::text::bytea),'Replica lag','test','triggered','low',
 (SELECT escalation_policy_id FROM service WHERE id=$2::uuid),now()
 FROM generate_series(1,101) g`, e.org, e.svc)
		if err != nil {
			t.Fatal(err)
		}
	})
	for _, path := range []string{"/api/v1/incidents?", "/api/v1/incidents/search?q=%22replica+lag%22+-disk&"} {
		for _, bad := range []string{"offset=-1", "offset=x", "service_id=no", "urgency=urgent", "state=broken"} {
			e.call("GET", path+bad, e.token, nil, 400, nil)
		}
		read := func(query string) []incidentJSON {
			var r struct{ Incidents, Results []incidentJSON }
			e.call("GET", path+query, e.token, nil, 200, &r)
			return append(r.Incidents, r.Results...)
		}
		for _, filter := range []string{"state=resolved", "service_id=" + e.org, "urgency=high"} {
			if len(read(filter)) != 0 {
				t.Fatal(path, filter)
			}
		}
		query := "state=triggered&urgency=low&service_id=" + e.svc + "&limit=2&offset="
		pair, last := read(query+"99"), read(query+"100")
		if len(pair) != 2 || len(last) != 1 || pair[1].ID != last[0].ID || pair[0].ID <= pair[1].ID || last[0].Urgency != "low" {
			t.Fatalf("%s: %v %v", path, pair, last)
		}
	}
}

func TestSimilarRequiresOverlapBeforeLimiting(t *testing.T) {
	e := newEnv(t)
	old := e.past("Database outage", "restart", 4)
	e.call("POST", "/api/v1/incidents/"+old+"/notes", e.token, map[string]any{"text": "replica stalled"}, 201, nil)
	e.ownerExec(func(c *pgx.Conn) {
		_, err := c.Exec(context.Background(), `INSERT INTO incident (org_id,service_id,fingerprint,title,source,state,urgency,escalation_policy_id,triggered_at,resolved_at)
 SELECT $1::uuid,$2::uuid,sha256(g::text::bytea),'replica','test','resolved','low',
 (SELECT escalation_policy_id FROM service WHERE id=$2::uuid),now()-interval '2 days',now()-interval '1 day'
 FROM generate_series(1,61) g`, e.org, e.svc)
		if err != nil {
			t.Fatal(err)
		}
	})
	if r := e.similar(e.token, e.openWith("replica stalled"), ""); len(r.Similar) != 1 || r.Similar[0].ID != old {
		t.Fatalf("%+v", r)
	}
}

func TestSimilarRedactsBeforeClipping(t *testing.T) {
	e := newEnv(t)
	old := e.past("Database outage", "restart", 4)
	e.ownerExec(func(c *pgx.Conn) {
		_, err := c.Exec(context.Background(), `UPDATE incident SET title='Database outage password=hiddenvalue' WHERE id=$1::uuid`, old)
		if err != nil {
			t.Fatal(err)
		}
	})
	e.call("PUT", "/api/v1/incidents/"+old+"/review", e.token, map[string]any{"body": "-----BEGIN PRIVATE KEY-----\nhiddenkey " + strings.Repeat("x ", 11000) + "\n-----END PRIVATE KEY-----", "status": "draft"}, 200, nil)
	r := e.similar(e.token, e.openWith("Database outage"), "")
	b, err := json.Marshal(r)
	if err != nil || len(r.Similar) != 1 || strings.Contains(string(b), "hidden") || e.count(`SELECT count(*) FROM incident_search WHERE incident_id=$1 AND doc::text LIKE '%hidden%'`, old) != 0 {
		t.Fatalf("%s %v", b, err)
	}
}
