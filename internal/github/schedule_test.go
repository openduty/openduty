package github

import (
	"testing"
	"time"
)

func TestNextWorkflow(t *testing.T) {
	s := Schedule{Zone: "Europe/Rome", Cron: "0 2 * * *"}
	for _, tt := range []struct{ from, want string }{
		{"2026-03-28T01:00:00Z", "2026-03-30T00:00:00Z"},
		{"2026-10-25T00:00:00Z", "2026-10-25T01:00:00Z"},
	} {
		from, _ := time.Parse(time.RFC3339, tt.from)
		got, err := s.Next(from)
		if err != nil || got.Format(time.RFC3339) != tt.want {
			t.Fatalf("from %s got %s: %v", tt.from, got, err)
		}
	}
	for _, bad := range []string{"@daily", "0 0 0 * * *", "0 2 31 2 *", "TZ=UTC 0 0 * * *"} {
		s.Cron = bad
		if _, err := s.Next(time.Now()); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}
