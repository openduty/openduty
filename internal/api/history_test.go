package api

import (
	"context"
	"testing"
	"time"

	"github.com/openduty/openduty/internal/tenancy"
)

func TestCheckHistoryAcrossStorageTiersWithQuorumAndGaps(t *testing.T) {
	e := newEnv(t)
	zone := uniq("hz")
	e.enrolAgent(map[string]string{"zone": zone})
	e.enrolAgent(map[string]string{"zone": zone})
	var c struct {
		ID string
		CQ int `json:"confirm_quorum"`
	}
	e.call("POST", "/api/v1/checks", e.token, map[string]any{"service_id": e.svc, "name": uniq("h"), "kind": "tcp",
		"target": "db.example.com:5432", "agent_selector": map[string]string{"zone": zone}}, 201, &c)
	if c.CQ != 2 {
		t.Fatalf("quorum %d", c.CQ)
	}
	now := time.Now().UTC()
	ctx := context.Background()
	err := e.store.InTenant(ctx, e.org, "", func(tx tenancy.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT id::text FROM agent WHERE labels @> jsonb_build_object('zone', $1::text) ORDER BY id`, zone)
		if err != nil {
			return err
		}
		var ag []string
		for rows.Next() {
			var id string
			rows.Scan(&id)
			ag = append(ag, id)
		}
		rows.Close()
		if len(ag) != 2 {
			t.Fatalf("agents %v", ag)
		}
		x := func(q string, args ...any) {
			if _, err := tx.Exec(ctx, q, args...); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
		// Tier 1 (raw): ten minutes ago, ag[0] fails alone (not downtime at quorum 2); five minutes ago both fail.
		for i := 1; i <= 10; i++ {
			ts := now.Add(-time.Duration(i) * time.Minute).Truncate(time.Minute).Add(5 * time.Second)
			f0 := true
			f1 := i <= 5
			x(`INSERT INTO check_result (org_id, check_id, agent_id, ts, received_at, ok, latency_ms, error) VALUES ($1::uuid,$2::uuid,$3::uuid,$4,$4,$5,120,$6)`, e.org, c.ID, ag[0], ts, !f0, "connection refused")
			x(`INSERT INTO check_result (org_id, check_id, agent_id, ts, received_at, ok, latency_ms, error) VALUES ($1::uuid,$2::uuid,$3::uuid,$4,$4,$5,80,$6)`, e.org, c.ID, ag[1], ts, !f1, "timeout")
		}
		// Tier 2 (1m rollups) three days ago, healthy.
		for _, a := range ag {
			x(`INSERT INTO check_rollup_1m (org_id, check_id, agent_id, bucket, total, failed, latency_sum_ms, latency_max_ms) VALUES ($1::uuid,$2::uuid,$3::uuid,$4,1,0,50,50)`,
				e.org, c.ID, a, now.Add(-72*time.Hour).Truncate(time.Minute))
		}
		// Tier 3 (hourly rollups) twenty days ago, healthy.
		x(`INSERT INTO check_rollup_1h (org_id, check_id, agent_id, bucket, total, failed, latency_sum_ms, latency_max_ms) VALUES ($1::uuid,$2::uuid,$3::uuid,$4,60,0,3000,90)`,
			e.org, c.ID, ag[0], now.Add(-20*24*time.Hour).Truncate(time.Hour))
		// An agent gap.
		x(`INSERT INTO check_gap (org_id, agent_id, from_ts, to_ts, dropped) VALUES ($1::uuid,$2::uuid,$3,$4,40)`, e.org, ag[0], now.Add(-2*time.Hour), now.Add(-time.Hour))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	var h struct {
		Range  string
		Quorum int `json:"confirm_quorum"`
		Uptime map[string]struct {
			Percent  *float64
			Coverage float64
		}
		Series   []struct{ Total, Failed int }
		Failures []struct{ Agent, Error string } `json:"recent_failures"`
		Gaps     []struct {
			Agent   string
			Dropped int
		}
	}
	e.call("GET", "/api/v1/checks/"+c.ID+"/history", e.token, nil, 200, &h)
	if h.Range != "24h" || h.Quorum != 2 {
		t.Fatalf("%+v", h)
	}
	// Both agents failed in 5 of the 10 observed minutes: 50% up. ag[0] alone failing earlier does not count.
	u := h.Uptime["24h"]
	if u.Percent == nil || *u.Percent < 49 || *u.Percent > 51 {
		t.Fatalf("24h uptime %+v", u)
	}
	if u7 := h.Uptime["7d"]; u7.Percent == nil || *u7.Percent <= *u.Percent {
		t.Fatalf("7d must include the healthy rollup tier: %+v", u7)
	}
	if u30 := h.Uptime["30d"]; u30.Percent == nil || u30.Coverage <= 0 {
		t.Fatalf("30d must include the hourly tier: %+v", u30)
	}
	total := 0
	for _, p := range h.Series {
		total += p.Total
	}
	if total != 20 {
		t.Fatalf("24h series holds %d probes, want the 20 raw ones", total)
	}
	if len(h.Failures) == 0 || h.Failures[0].Error == "" || h.Failures[0].Agent == "" {
		t.Fatalf("%+v", h.Failures)
	}
	if len(h.Gaps) != 1 || h.Gaps[0].Dropped != 40 {
		t.Fatalf("gaps %+v", h.Gaps)
	}
	// A 30d view reaches the hourly tier.
	e.call("GET", "/api/v1/checks/"+c.ID+"/history?range=30d", e.token, nil, 200, &h)
	total = 0
	for _, p := range h.Series {
		total += p.Total
	}
	if total != 20+2+60 {
		t.Fatalf("30d series holds %d probes, want raw 20 + 1m 2 + hourly 60", total)
	}
	e.call("GET", "/api/v1/checks/"+c.ID+"/history?range=1y", e.token, nil, 400, nil)
	e.call("GET", "/api/v1/checks/00000000-0000-0000-0000-000000000000/history", e.token, nil, 404, nil)
	e.call("GET", "/api/v1/checks/"+c.ID+"/history", "", nil, 401, nil)
}
