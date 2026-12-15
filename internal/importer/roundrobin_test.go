package importer

import (
	"strings"
	"testing"
	"time"
)

func TestGrafanaRoundRobin(t *testing.T) {
	raw := strings.Replace(string(grafanaBundle(t, "weekly", 7*86400, nil)), `"notify_persons","persons_to_notify":["U2"]`, `"notify_person_next_each_time","persons_to_notify":["U2","U1"]`, 1)
	m, err := ParseGrafanaOnCall([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	steps := m.Policies[0].Steps
	if len(steps) != 2 || !steps[1].RoundRobin || steps[1].TargetExt != "U2" || len(steps[1].AdditionalUsers) != 1 || steps[1].AdditionalUsers[0] != "U1" || steps[1].Delay != 5*time.Minute {
		t.Fatal(steps)
	}
}
