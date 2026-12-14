package investigate

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/openduty/openduty/internal/redact"
	"github.com/openduty/openduty/internal/tenancy"
)

// External hands an incident to an outside investigator over a signed webhook
// and records what it answers. It is deliberately one-way and read-only:
// OpenDuty sends redacted context; the investigator replies with a summary and
// optional details; nothing it returns is ever executed, and it cannot change
// incident state. Any tool that speaks this small contract fits, an
// open-source SRE agent included.
//
// Request  POST <URL>  JSON {incident:{id,title,service,source,state,urgency,triggered_at}, prior_evidence:[{investigator,summary}]}
//
//	X-OpenDuty-Timestamp, X-OpenDuty-Signature: sha256=HMAC(secret, ts + "." + body)
//
// Response 200 JSON {summary: string (<=500 chars), details: any (optional)}
type External struct {
	Label  string // evidence investigator name suffix; default "external"
	URL    string
	Secret string
	Client *http.Client
	// BaseURL is this server's public address. It is sent as evidence_url's host so an investigator that answers
	// 202 can post what it finds later, with an automation token, to {BaseURL}/api/v1/incidents/{id}/evidence.
	BaseURL string
}

const maxResponse = 64 << 10

// investigationBudget is how long an asynchronous investigator is asked to take at most.
const investigationBudget = 90 * time.Second

func (e External) Name() string {
	if e.Label == "" {
		return "external"
	}
	return "external:" + e.Label
}
func (External) Applies(Incident) bool { return true }

func (e External) Collect(ctx context.Context, tx tenancy.TenantTx, inc Incident) (Evidence, error) {
	var urgency string
	var triggered time.Time
	var service string
	if err := tx.QueryRow(ctx, `SELECT i.urgency, i.triggered_at, s.name FROM incident i JOIN service s ON s.id = i.service_id WHERE i.id = $1::uuid`, inc.ID).
		Scan(&urgency, &triggered, &service); err != nil {
		return Evidence{}, err
	}
	rows, err := tx.Query(ctx, `SELECT investigator, coalesce(body_json::text,'') FROM evidence WHERE incident_id = $1::uuid ORDER BY collected_at LIMIT 10`, inc.ID)
	if err != nil {
		return Evidence{}, err
	}
	var prior []map[string]string
	for rows.Next() {
		var who, body string
		if err := rows.Scan(&who, &body); err != nil {
			rows.Close()
			return Evidence{}, err
		}
		prior = append(prior, map[string]string{"investigator": who, "body": redact.Truncate(body, 2048)})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return Evidence{}, err
	}
	body, _ := json.Marshal(map[string]any{
		"incident": map[string]any{"id": inc.ID, "title": redact.String(inc.Title), "service": service, "source": inc.Source,
			"state": inc.State, "urgency": urgency, "triggered_at": triggered},
		"prior_evidence": prior, // already redacted when stored
		// An investigator may answer 202 and post evidence later (it needs an automation token with the note scope
		// for this organization, which is also how an organization opts in), within budget_seconds.
		"org_id": tx.OrgID(), "budget_seconds": int(investigationBudget.Seconds()),
		"evidence_url": strings.TrimRight(e.BaseURL, "/") + "/api/v1/incidents/" + inc.ID + "/evidence",
	})
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	m := hmac.New(sha256.New, []byte(e.Secret))
	m.Write([]byte(ts + "." + string(body)))
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, e.URL, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-OpenDuty-Timestamp", ts)
	req.Header.Set("X-OpenDuty-Signature", "sha256="+hex.EncodeToString(m.Sum(nil)))
	cl := e.Client
	if cl == nil {
		cl = &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	resp, err := cl.Do(req)
	if err != nil {
		return Evidence{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusAccepted {
		return Evidence{}, ErrNothing // nothing to record now; a 202 investigator posts its findings itself
	}
	if resp.StatusCode != http.StatusOK {
		return Evidence{}, fmt.Errorf("investigator answered HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return Evidence{}, err
	}
	if len(raw) > maxResponse {
		return Evidence{}, fmt.Errorf("investigator response exceeds %d bytes", maxResponse)
	}
	var out struct {
		Summary string `json:"summary"`
		Details any    `json:"details"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.Summary == "" {
		return Evidence{}, fmt.Errorf("investigator response is not {summary, details}")
	}
	// Text from outside is data: stored redacted, shown as text, never acted on.
	return Evidence{Body: map[string]any{"summary": redact.Truncate(out.Summary, 500), "details": out.Details, "source": "external"},
		Summary: "external investigator: " + redact.Truncate(out.Summary, 300)}, nil
}
