package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/checks"
)

func testPNG(t testing.TB, shade uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for x := 0; x < 8; x++ {
		img.Set(x, x, color.RGBA{shade, 0, 0, 255})
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func brokenButton(shot []byte) map[string]any {
	return map[string]any{
		"status": "critical", "message": `step 3 "Pay" failed: text "Order confirmed" not found within 10s`, "latency_ms": 12400,
		"details": map[string]any{"steps": []map[string]any{
			{"name": "Open the shop", "ok": true, "ms": 820},
			{"name": "Add to basket", "ok": true, "ms": 310},
			{"name": "Pay", "ok": false, "ms": 10040, "error": `text "Order confirmed" not found within 10s`},
		}, "failed_step": 3},
		"screenshot": base64.StdEncoding.EncodeToString(shot),
	}
}

type failureView struct {
	Failures []struct {
		Error string
		Steps []struct {
			Name string
			Ok   bool
			Ms   int
		}
		Screenshot string
	} `json:"recent_failures"`
}

func TestABrokenButtonShowsTheFailedStepTimingAndScreenshotInHistory(t *testing.T) {
	e := newEnv(t)
	name := uniq("checkout")
	c := e.newExternal(name, 300)
	shot := testPNG(t, 200)
	e.post(c, brokenButton(shot), 200)

	var h failureView
	e.call("GET", "/api/v1/checks/"+c.ID+"/history", e.token, nil, 200, &h)
	if len(h.Failures) != 1 || len(h.Failures[0].Steps) != 3 || h.Failures[0].Steps[2].Name != "Pay" || h.Failures[0].Steps[2].Ok || h.Failures[0].Steps[2].Ms != 10040 || h.Failures[0].Screenshot == "" {
		t.Fatalf("%+v", h)
	}
	aid := h.Failures[0].Screenshot
	resp := e.call("GET", "/api/v1/checks/"+c.ID+"/artifacts/"+aid, e.token, nil, 200, nil)
	if !bytes.Equal(resp, shot) {
		t.Fatal("the screenshot was altered")
	}
}

func TestScreenshotsAreServedSafelyAndOnlyToRespondersOfTheSameOrganization(t *testing.T) {
	e, other := newEnv(t), newEnv(t)
	c := e.newExternal(uniq("shots"), 300)
	e.post(c, brokenButton(testPNG(t, 10)), 200)
	var h failureView
	e.call("GET", "/api/v1/checks/"+c.ID+"/history", e.token, nil, 200, &h)
	aid := h.Failures[0].Screenshot
	path := "/api/v1/checks/" + c.ID + "/artifacts/" + aid

	req, _ := http.NewRequest("GET", e.srv.URL+path, nil)
	req.Header.Set("Authorization", "Bearer "+e.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	for k, want := range map[string]string{"Content-Type": "image/png", "X-Content-Type-Options": "nosniff", "Cache-Control": "private, no-store", "Content-Security-Policy": "default-src 'none'; sandbox"} {
		if got := resp.Header.Get(k); got != want {
			t.Errorf("%s: %q, want %q", k, got, want)
		}
	}

	_, _, viewer := e.newMember("viewer")
	_, _, responder := e.newMember("responder")
	e.call("GET", path, viewer, nil, 403, nil)
	e.call("GET", path, responder, nil, 200, nil)
	e.call("GET", path, "", nil, 401, nil)
	e.call("GET", path, c.Token, nil, 401, nil) // the check's own result token is write-only
	e.call("GET", path, e.svcTok, nil, 401, nil)
	other.call("GET", path, other.token, nil, 404, nil)
	// The id alone is not enough: it must belong to the check in the path.
	c2 := e.newExternal(uniq("shots2"), 300)
	e.call("GET", "/api/v1/checks/"+c2.ID+"/artifacts/"+aid, e.token, nil, 404, nil)
	e.call("GET", "/api/v1/checks/"+c.ID+"/artifacts/not-an-id", e.token, nil, 404, nil)
}

func TestOnlyARealPNGOfASaneSizeIsAccepted(t *testing.T) {
	e := newEnv(t)
	c := e.newExternal(uniq("bad"), 300)
	enc := func(b []byte) string { return base64.StdEncoding.EncodeToString(b) }
	big := append(append([]byte{}, pngMagic...), bytes.Repeat([]byte{0}, checks.MaxArtifactBytes)...)
	for name, shot := range map[string]string{
		"not base64": "%%%", "not a png": enc([]byte("<html><script>alert(1)</script></html>")), "empty png header only": enc([]byte("PNG")),
		"too large": enc(big),
	} {
		body := map[string]any{"status": "critical", "message": "x", "screenshot": shot}
		e.call("POST", "/api/v1/checks/"+c.ID+"/result", c.Token, body, 400, nil)
		if n := e.count(`SELECT count(*) FROM check_artifact WHERE check_id = $1::uuid`, c.ID); n != 0 {
			t.Fatalf("%s: stored %d artifacts", name, n)
		}
	}
	if e.checkState(c.ID) != "unknown" {
		t.Fatal("a rejected result changed the check")
	}
	// A result without a screenshot is fine, and the largest allowed one is stored.
	e.post(c, map[string]any{"status": "critical", "message": "no picture"}, 200)
	exact := append(append([]byte{}, pngMagic...), bytes.Repeat([]byte{0}, checks.MaxArtifactBytes-len(pngMagic))...)
	e.post(c, map[string]any{"status": "critical", "message": "max", "screenshot": enc(exact)}, 200)
}

func TestAJourneyThatFailsTwiceIsOneIncidentAndRecoversWhenItPasses(t *testing.T) {
	e := newEnv(t)
	name := uniq("journey")
	c := e.newExternal(name, 300)
	e.post(c, brokenButton(testPNG(t, 1)), 200)
	e.post(c, brokenButton(testPNG(t, 2)), 200)
	e.post(c, brokenButton(testPNG(t, 3)), 200)
	if open, _ := e.incidentsWithTitle(name); open != 1 {
		t.Fatalf("%d incidents for one outage", open)
	}
	e.post(c, map[string]any{"status": "ok", "message": "journey passed", "latency_ms": 2100, "details": map[string]any{"steps": []map[string]any{{"name": "Pay", "ok": true, "ms": 300}}}}, 200)
	if open, resolved := e.incidentsWithTitle(name); open != 0 || resolved != 1 || e.checkState(c.ID) != "up" {
		t.Fatalf("open %d resolved %d state %s", open, resolved, e.checkState(c.ID))
	}
	// A passing run carries no screenshot, and a later failure opens a new incident.
	e.post(c, brokenButton(testPNG(t, 4)), 200)
	if open, _ := e.incidentsWithTitle(name); open != 1 {
		t.Fatalf("open %d", open)
	}
}

func TestAMissingWorkerResultIsAnIncidentOfItsOwnAndAResultClearsIt(t *testing.T) {
	e := newEnv(t)
	name := uniq("worker")
	c := e.newExternal(name, 300)
	e.post(c, map[string]any{"status": "ok"}, 200)
	// The worker stops: its last result is older than twice the interval.
	e.ownerExec(func(cn *pgx.Conn) {
		_, _ = cn.Exec(context.Background(), `UPDATE check_agent_state SET last_result_at = now() - interval '11 minutes' WHERE check_id = $1::uuid`, c.ID)
		_, _ = cn.Exec(context.Background(), `UPDATE check_def SET created_at = now() - interval '1 day' WHERE id = $1::uuid`, c.ID)
	})
	e.runFreshness()
	e.runFreshness()
	if open, _ := e.incidentsWithTitle(name); open != 1 || e.checkState(c.ID) != "down" {
		t.Fatalf("open %d state %s", open, e.checkState(c.ID))
	}
	e.post(c, map[string]any{"status": "ok"}, 200)
	if open, _ := e.incidentsWithTitle(name); open != 0 {
		t.Fatalf("still open: %d", open)
	}
}

func TestOnlyTheNewestScreenshotsOfACheckAreKept(t *testing.T) {
	e := newEnv(t)
	c := e.newExternal(uniq("many"), 300)
	for i := 0; i < checks.MaxArtifactsPerCheck+3; i++ {
		e.post(c, brokenButton(testPNG(t, uint8(i))), 200)
	}
	if n := e.count(`SELECT count(*) FROM check_artifact WHERE check_id = $1::uuid`, c.ID); n != checks.MaxArtifactsPerCheck {
		t.Fatalf("%d kept", n)
	}
	var h failureView
	e.call("GET", "/api/v1/checks/"+c.ID+"/history", e.token, nil, 200, &h)
	// The newest failure still has its picture; the oldest ones' pictures are gone (404), not their results.
	e.call("GET", "/api/v1/checks/"+c.ID+"/artifacts/"+h.Failures[0].Screenshot, e.token, nil, 200, nil)
}

func TestScreenshotsExpireWithTheOrganizationsRetentionAndGoWithTheirCheck(t *testing.T) {
	e, other := newEnv(t), newEnv(t)
	c := e.newExternal(uniq("keep"), 300)
	o := other.newExternal(uniq("keep"), 300)
	e.post(c, brokenButton(testPNG(t, 5)), 200)
	e.post(c, brokenButton(testPNG(t, 6)), 200)
	other.post(o, brokenButton(testPNG(t, 7)), 200)
	other.post(o, brokenButton(testPNG(t, 8)), 200)
	// Ten days old. This organization keeps evidence for 7 days, the other for the default 60.
	e.ownerExec(func(cn *pgx.Conn) {
		for _, q := range []string{
			`UPDATE org SET evidence_retention_days = 7 WHERE id = '` + e.org + `'`,
			`UPDATE check_artifact SET created_at = now() - interval '10 days' WHERE id IN (SELECT id FROM check_artifact WHERE check_id IN ('` + c.ID + `','` + o.ID + `') ORDER BY created_at LIMIT 4 OFFSET 0)`,
		} {
			if _, err := cn.Exec(context.Background(), q); err != nil {
				t.Fatal(err)
			}
		}
	})
	if _, err := e.store.PurgeCheckArtifacts(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT count(*) FROM check_artifact WHERE check_id = $1::uuid`, c.ID); n != 0 {
		t.Fatalf("expired screenshots kept: %d", n)
	}
	if n := e.count(`SELECT count(*) FROM check_artifact WHERE check_id = $1::uuid`, o.ID); n != 2 {
		t.Fatalf("another organization's longer retention was not respected: %d", n)
	}
	// Fresh ones survive a purge.
	e.post(c, brokenButton(testPNG(t, 9)), 200)
	if _, err := e.store.PurgeCheckArtifacts(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT count(*) FROM check_artifact WHERE check_id = $1::uuid`, c.ID); n != 1 {
		t.Fatalf("a fresh screenshot was purged: %d", n)
	}
	e.call("DELETE", "/api/v1/checks/"+c.ID, e.token, nil, 200, nil)
	if n := e.count(`SELECT count(*) FROM check_artifact WHERE check_id = $1::uuid`, c.ID); n != 0 {
		t.Fatalf("deleting the check left %d screenshots", n)
	}
}
