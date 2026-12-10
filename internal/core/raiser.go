package core

import (
	"context"
	"encoding/json"

	"github.com/openduty/openduty/internal/tenancy"
)

// Alert is a request to open (or deduplicate into) an incident.
type Alert struct {
	ServiceID string
	DedupKey  string
	Summary   string
	Severity  string // critical | error | warning | info
	Urgency   string // high | low
	Source    string
	Payload   json.RawMessage
}

// Raiser is how packages that detect problems (checks, heartbeats, ...) open
// and close incidents without importing the incident engine. internal/archtest
// forbids those packages from depending on internal/incident.
type Raiser interface {
	Trigger(ctx context.Context, tx tenancy.TenantTx, a Alert) (incidentID string, err error)
	Resolve(ctx context.Context, tx tenancy.TenantTx, serviceID, dedupKey, source string) error
}
