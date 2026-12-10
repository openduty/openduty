package tenancy

import (
	"context"
	"encoding/json"
)

// Audit appends an entry to the org's audit log inside the current
// transaction, so an action and its audit record commit or roll back together.
func (t TenantTx) Audit(ctx context.Context, actor, action, subject string, detail any) error {
	b, err := json.Marshal(detail)
	if err != nil || detail == nil {
		b = []byte("{}")
	}
	_, err = t.Exec(ctx, `INSERT INTO audit_log (org_id, actor, action, subject, detail_json) VALUES ($1::uuid,$2,$3,$4,$5::jsonb)`,
		t.orgID, actor, action, subject, b)
	return err
}
