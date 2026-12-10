package agentsrv_test

import (
	"context"

	"github.com/openduty/openduty/internal/checks"
	"github.com/openduty/openduty/internal/incident"
	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/timerq"
)

// runLiveness executes the liveness handler's body once inside tx.
func runLiveness(ctx context.Context, tx tenancy.TenantTx, e *incident.Engine) error {
	_, err := checks.LivenessHandler(e.Raiser())(ctx, timerq.Handle{Tx: tx})
	return err
}
