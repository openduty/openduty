package api

import (
	"testing"
	"time"
)

func TestRotationWindowsAndReminders(t *testing.T) {
	e := newEnv(t)
	r := e.remSetup(60)
	path := "/api/v1/schedules/" + r.sched + "/layers"
	start := time.Now().UTC().Truncate(time.Minute).Add(30 * time.Minute)
	day := int(start.Weekday()+6)%7 + 1
	win := []ruleBody{{"days": []int{day}, "start": start.Format("15:04"), "end": start.Add(time.Hour).Format("15:04")}}
	e.call("POST", path, e.token, ruleBody{"rotation_kind": "daily", "handoff_at": start.Add(-time.Hour), "users": []string{e.user}, "windows": win}, 201, nil)
	check := func(at time.Time, want bool) {
		t.Helper()
		var result struct{ User *struct{ ID string } }
		e.call("GET", "/api/v1/oncall?schedule="+r.sched+"&at="+at.Format(time.RFC3339), e.token, nil, 200, &result)
		if (result.User != nil) != want || want && result.User.ID != e.user {
			t.Fatal(at, result)
		}
	}
	check(start.Add(-time.Second), false)
	check(start, true)
	check(start.Add(time.Hour), false)
	e.queue()
	if len(e.reminders(e.user)) != 1 {
		t.Fatal("missing reminder")
	}
	var data struct{ Layers []layerHours }
	e.call("GET", path, e.token, nil, 200, &data)
	if len(data.Layers) != 1 || len(data.Layers[0].Windows) != 1 {
		t.Fatal(data)
	}
	put := path + "/0/windows"
	e.call("PUT", put, e.viewerToken(), ruleBody{"windows": []any{}}, 403, nil)
	e.call("PUT", put, e.token, ruleBody{"windows": []ruleBody{{"days": []int{8}, "start": "01:00", "end": "02:00"}}}, 400, nil)
	check(start.Add(time.Hour), false)
	e.call("PUT", put, e.token, ruleBody{"windows": []any{}}, 200, nil)
	check(start.Add(time.Hour), true)
}
