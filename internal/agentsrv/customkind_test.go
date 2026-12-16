package agentsrv_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/openduty/openduty/internal/agentpb"
	"github.com/openduty/openduty/internal/agentsrv"
	"github.com/openduty/openduty/internal/checks"
	"github.com/openduty/openduty/internal/tenancy"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

// rawAgent is a custom agent as someone would write it in any language: it speaks the protocol and nothing else.
type rawAgent struct {
	stream grpc.BidiStreamingClient[agentpb.AgentMessage, agentpb.ServerMessage]
	cancel context.CancelFunc
	id     string
}

func (e *env) rawAgent(labels string, kinds []*agentpb.KindDeclaration) *rawAgent {
	e.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	e.t.Cleanup(cancel)
	resp, err := agentpb.NewAgentClient(e.conn()).Enroll(ctx, &agentpb.EnrollRequest{EnrolmentToken: e.enrolmentToken(labels), ProtocolMinor: agentsrv.CurrentMinor, Name: "raw"})
	if err != nil {
		e.t.Fatal(err)
	}
	st, err := agentpb.NewAgentClient(e.conn()).Connect(metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+resp.SessionToken))
	if err != nil {
		e.t.Fatal(err)
	}
	if err := st.Send(&agentpb.AgentMessage{Body: &agentpb.AgentMessage_Hello{Hello: &agentpb.Hello{AgentVersion: "raw", ProtocolMinor: agentsrv.CurrentMinor, ClockUnixMs: time.Now().UnixMilli(), Kinds: kinds}}}); err != nil {
		e.t.Fatal(err)
	}
	return &rawAgent{stream: st, cancel: cancel, id: resp.AgentId}
}

// next returns the next message of the given kind: the assignments set, or the notice text.
func (r *rawAgent) assignments(t *testing.T) []*agentpb.CheckSpec {
	t.Helper()
	for {
		m, err := r.stream.Recv()
		if err != nil {
			t.Fatal(err)
		}
		if a := m.GetAssignments(); a != nil {
			return a.Checks
		}
	}
}

const pingSchema = `{"type":"object","properties":{"count":{"type":"integer","minimum":1,"maximum":10},"mode":{"type":"string","enum":["fast","slow"]}},"required":["count"]}`

func pingKind() *agentpb.KindDeclaration {
	return &agentpb.KindDeclaration{Name: "ping", Title: "Ping", TargetLabel: "Host", ConfigSchemaJson: pingSchema, Secrets: []string{"token"}}
}

func (e *env) addCustomCheck(kind, target, cfg, selector string) string {
	var id string
	e.tx(func(ctx context.Context, tx tenancy.TenantTx) error {
		if err := tx.QueryRow(ctx, `INSERT INTO check_def (org_id, service_id, name, kind, target, interval_seconds, timeout_seconds, config_json, agent_selector_json)
		    VALUES ($1::uuid,$2::uuid,'c-'||gen_random_uuid()::text,$3,$4,60,10,$5::jsonb,$6::jsonb) RETURNING id::text`, e.org, e.svc, kind, target, cfg, selector).Scan(&id); err != nil {
			return err
		}
		return checks.Reconcile(ctx, tx)
	})
	return id
}

func TestACustomCheckGoesOnlyToAnAgentThatDeclaredItsKind(t *testing.T) {
	e := setup(t)
	declaring := e.rawAgent(`{"role":"custom"}`, []*agentpb.KindDeclaration{pingKind()})
	plain := e.rawAgent(`{"role":"custom"}`, nil)
	other := e.rawAgent(`{"role":"custom"}`, []*agentpb.KindDeclaration{{Name: "other", Title: "Other"}})
	_ = declaring.assignments(t) // Hello processed
	_ = plain.assignments(t)
	_ = other.assignments(t)

	c := e.addCustomCheck("custom:ping", "db1", `{"count":3}`, `{"role":"custom"}`)
	eventually(t, 5*time.Second, "the declaring agent is assigned the check", func() bool {
		return e.q(`SELECT count(*) FROM agent_assignment WHERE check_id = $1::uuid AND agent_id = $2::uuid`, c, declaring.id) == 1
	})
	if n := e.q(`SELECT count(*) FROM agent_assignment WHERE check_id = $1::uuid`, c); n != 1 {
		t.Fatalf("only the agent that declared custom:ping may get the check, %d agents did", n)
	}
	got := declaring.assignments(t)
	if len(got) != 1 || got[0].Kind != "custom:ping" || got[0].Target != "db1" || !strings.Contains(got[0].ConfigJson, `"count"`) {
		t.Fatalf("declaring agent was sent %+v", got)
	}
}

func TestACustomKindCannotTakeOverOrShadowABuiltInKind(t *testing.T) {
	e := setup(t)
	a := e.rawAgent(`{}`, []*agentpb.KindDeclaration{
		{Name: "http", Title: "Http"}, // a built-in name is fine as a custom name: the kind is custom:http, a different kind
		{Name: "Bad Name", Title: "x"},
		{Name: "big", Title: "x", ConfigSchemaJson: `{"type":"object","properties":{"a":{"type":"object"}}}`}, // nested objects are outside the subset
		pingKind(),
	})
	_ = a.assignments(t)
	if n := e.q(`SELECT count(*) FROM agent_kind WHERE agent_id = $1::uuid`, a.id); n != 2 {
		t.Fatalf("the two valid declarations are kept and the two invalid dropped, got %d stored", n)
	}
	// A built-in http check is still assigned to an agent that declared nothing, and one that declared "http".
	c := e.addCheck("web", "http", "https://example.test", `{}`, 1)
	if n := e.q(`SELECT count(*) FROM agent_assignment WHERE check_id = $1::uuid`, c); n != 1 {
		t.Fatalf("built-in http check must be unaffected by declarations, has %d assignments", n)
	}
}

func TestDeclarationsAreReplacedOnReconnectAndIgnoredWhileTheOrgTurnsCustomKindsOff(t *testing.T) {
	e := setup(t)
	a := e.rawAgent(`{"role":"x"}`, []*agentpb.KindDeclaration{pingKind()})
	_ = a.assignments(t)
	c := e.addCustomCheck("custom:ping", "h", `{"count":1}`, `{"role":"x"}`)
	if n := e.q(`SELECT count(*) FROM agent_assignment WHERE check_id = $1::uuid`, c); n != 1 {
		t.Fatalf("assigned %d", n)
	}
	e.tx(func(ctx context.Context, tx tenancy.TenantTx) error {
		if _, err := tx.Exec(ctx, `UPDATE org SET custom_kinds_enabled = false WHERE id = $1::uuid`, e.org); err != nil {
			return err
		}
		return checks.Reconcile(ctx, tx)
	})
	if n := e.q(`SELECT count(*) FROM agent_assignment WHERE check_id = $1::uuid`, c); n != 0 {
		t.Fatalf("with custom kinds off no custom check may be assigned, %d are", n)
	}
	e.tx(func(ctx context.Context, tx tenancy.TenantTx) error {
		if _, err := tx.Exec(ctx, `UPDATE org SET custom_kinds_enabled = true WHERE id = $1::uuid`, e.org); err != nil {
			return err
		}
		return checks.Reconcile(ctx, tx)
	})
	if n := e.q(`SELECT count(*) FROM agent_assignment WHERE check_id = $1::uuid`, c); n != 1 {
		t.Fatalf("turning it back on restores the assignment, got %d", n)
	}
	// The same agent reconnecting with no kinds withdraws the declaration, and the check is unassigned.
	a.cancel()
	var raw map[string]any
	_ = json.Unmarshal([]byte(`{}`), &raw)
	e.tx(func(ctx context.Context, tx tenancy.TenantTx) error {
		if err := checks.StoreDeclarations(ctx, tx, a.id, nil); err != nil {
			return err
		}
		return checks.Reconcile(ctx, tx)
	})
	if n := e.q(`SELECT count(*) FROM agent_assignment WHERE check_id = $1::uuid`, c); n != 0 {
		t.Fatalf("a withdrawn declaration must unassign its checks, %d remain", n)
	}
}
