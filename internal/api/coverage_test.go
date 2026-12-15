package api

import (
	"testing"
	"time"
)

func TestLayerWindowAPI(t *testing.T) {
	e := newEnv(t)
	var sch struct{ ID string }
	e.call("POST", "/api/v1/schedules", e.token, map[string]string{"name": "office", "timezone": "UTC"}, 201, &sch)
	day := time.Now().UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)
	hours := map[string]any{"days": []int{(int(day.Weekday())+6)%7 + 1}, "start": "09:00", "end": "25:00"}
	layer := map[string]any{"rotation_kind": "daily", "handoff_at": day, "users": []string{e.user}, "windows": []any{hours}}
	path := "/api/v1/schedules/" + sch.ID + "/layers"
	e.call("POST", path, e.token, layer, 400, nil)
	hours["end"] = "17:00"
	e.call("POST", path, e.token, layer, 201, nil)
	for h, want := range map[int]bool{8: false, 9: true, 16: true, 17: false, 34: false} {
		var got struct{ User *struct{ ID string } }
		e.call("GET", "/api/v1/oncall?schedule="+sch.ID+"&at="+day.Add(time.Duration(h)*time.Hour).Format(time.RFC3339), e.token, nil, 200, &got)
		if (got.User != nil) != want {
			t.Errorf("hour %d coverage should be %t", h, want)
		}
	}
}
