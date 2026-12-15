package schedule

import (
	"context"
	"fmt"
	"time"

	"github.com/openduty/openduty/internal/tenancy"
)

// Target is one destination in an escalation step.
type Target struct {
	Kind string `json:"target_kind"`
	ID   string `json:"target_id"`
}

// ResolveTargets uses one instant for the whole step. Return gaps separately
// so escalation can report them without dropping other reachable responders.
func ResolveTargets(ctx context.Context, tx tenancy.TenantTx, targets []Target, at time.Time) (users, gaps, channels []string, err error) {
	seen := map[string]bool{}
	for _, target := range targets {
		id := target.ID
		switch target.Kind {
		case "channel":
			channels = append(channels, id)
			continue
		case "user":
		case "schedule":
			var found bool
			id, found, err = OnCall(ctx, tx, target.ID, at)
			if err != nil {
				return nil, nil, nil, err
			}
			if !found {
				gaps = append(gaps, target.ID)
				continue
			}
		default:
			return nil, nil, nil, fmt.Errorf("unsupported escalation target %q", target.Kind)
		}
		if !seen[id] {
			users = append(users, id)
			seen[id] = true
		}
	}
	return users, gaps, channels, nil
}
