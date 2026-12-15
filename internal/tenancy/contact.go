package tenancy

import "context"

const AdditionalResponderStep = -2

// PlanStep is one row of a user's effective notification plan for the current
// org. It intentionally carries no address.
type PlanStep struct {
	RuleID          string
	ContactMethodID string
	Kind            string
	DelaySeconds    int
	Urgency         string
}

// EffectivePlan returns the user's notification plan as it applies to the
// transaction's org: the org's overrides if any, else the user's defaults.
func (t TenantTx) EffectivePlan(ctx context.Context, userID string) ([]PlanStep, error) {
	rows, err := t.Query(ctx, `SELECT rule_id::text, contact_method_id::text, kind, delay_seconds, urgency
	                             FROM effective_notification_plan($1::uuid, $2::uuid)`, t.orgID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PlanStep
	for rows.Next() {
		var s PlanStep
		if err := rows.Scan(&s.RuleID, &s.ContactMethodID, &s.Kind, &s.DelaySeconds, &s.Urgency); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// ResolveAddress returns the raw address for a contact method that is part of
// the user's effective plan in this org. Called by the delivery path only.
// ok is false if the method is not reachable from this org.
func (t TenantTx) ResolveAddress(ctx context.Context, userID, contactMethodID string) (kind, address string, ok bool, err error) {
	rows, err := t.Query(ctx, `SELECT kind, address FROM resolve_contact_address($1::uuid, $2::uuid, $3::uuid)`,
		t.orgID, userID, contactMethodID)
	if err != nil {
		return "", "", false, err
	}
	defer rows.Close()
	if rows.Next() {
		if err := rows.Scan(&kind, &address); err != nil {
			return "", "", false, err
		}
		ok = true
	}
	return kind, address, ok, rows.Err()
}

// DropGoneContact removes a web push contact method whose subscription the push service has said no
// longer exists. It only removes a web push method that is in the person's plan for this org; anything
// else (another kind, another person's, another org's plan) is left alone and reported as false.
func (t TenantTx) DropGoneContact(ctx context.Context, userID, contactMethodID string) (bool, error) {
	var ok bool
	err := t.QueryRow(ctx, `SELECT drop_gone_contact($1::uuid, $2::uuid, $3::uuid)`, t.orgID, userID, contactMethodID).Scan(&ok)
	return ok, err
}
