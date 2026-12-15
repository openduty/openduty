package importer

import (
	"encoding/json"
	"fmt"
	"time"
)

type gUser struct {
	ID       string `json:"id"`
	Email    string `json:"email"`
	Username string `json:"username"`
	TZ       string `json:"timezone"`
}

type gShift struct {
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	Type         any        `json:"type"`
	Frequency    *string    `json:"frequency"`
	Interval     int        `json:"interval"`
	Start        time.Time  `json:"start"`
	Duration     int        `json:"duration"`
	RollingUsers [][]string `json:"rolling_users"`
	Users        []string   `json:"users"`
	TimeZone     string     `json:"time_zone"`
	ByDay        []string   `json:"by_day"`
}

type gFinal struct {
	Email string    `json:"user_email"`
	Start time.Time `json:"shift_start"`
	End   time.Time `json:"shift_end"`
}

type gBundle struct {
	Users     []gUser `json:"users"`
	Schedules []struct {
		ID          string   `json:"id"`
		Name        string   `json:"name"`
		TimeZone    string   `json:"time_zone"`
		Shifts      []string `json:"shifts"`
		FinalShifts []gFinal `json:"final_shifts"`
	} `json:"schedules"`
	Shifts   []gShift                    `json:"on_call_shifts"`
	Chains   []struct{ ID, Name string } `json:"escalation_chains"`
	Policies []struct {
		ID             string   `json:"id"`
		Chain          string   `json:"escalation_chain"`
		Position       int      `json:"position"`
		Type           string   `json:"type"`
		Persons        []string `json:"persons_to_notify"`
		NotifySchedule string   `json:"notify_schedule"`
		ChannelID      string   `json:"openduty_channel_id"`
		Duration       int      `json:"duration"`
	} `json:"escalation_policies"`
	Integrations []struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		Chain string `json:"escalation_chain"`
	} `json:"integrations"`
}

// ParseGrafanaOnCall reads a bundle of Grafana OnCall API responses (see the
// migration guide for how to assemble it) into a Model.
func ParseGrafanaOnCall(data []byte) (*Model, error) {
	var b gBundle
	if err := json.Unmarshal(data, &b); err != nil {
		return nil, fmt.Errorf("grafana bundle: %w", err)
	}
	m := &Model{Source: "grafana-oncall"}
	for _, u := range b.Users {
		m.Users = append(m.Users, User{ExtID: u.ID, Name: u.Username, Email: u.Email, TZ: u.TZ})
	}
	shifts := map[string]gShift{}
	for _, s := range b.Shifts {
		shifts[s.ID] = s
	}
	for _, s := range b.Schedules {
		sc := Schedule{ExtID: s.ID, Name: s.Name, TZ: s.TimeZone}
		for _, f := range s.FinalShifts {
			sc.Expected = append(sc.Expected, Shift{Email: f.Email, Start: f.Start, End: f.End})
		}
		for _, id := range s.Shifts {
			sh, ok := shifts[id]
			if !ok {
				m.warnf("schedule %q: shift %s is missing from the bundle", s.Name, id)
				continue
			}
			if sh.TimeZone == "" {
				sh.TimeZone = sc.TZ
			}
			l, warn := grafanaLayer(sh)
			if warn != "" {
				m.warnf("schedule %q shift %q: %s", s.Name, sh.Name, warn)
			}
			if l != nil {
				sc.Layers = append(sc.Layers, *l)
			}
		}
		m.Schedules = append(m.Schedules, sc)
	}
	// Chains become policies; each chain's steps are ordered by position.
	steps := map[string][]Step{}
	pending := map[string]time.Duration{}
	for _, p := range sortedPolicies(b) {
		switch p.Type {
		case "wait":
			pending[p.Chain] += time.Duration(p.Duration) * time.Second
		case "notify_persons", "notify_person_next_each_time":
			if len(p.Persons) > 0 {
				steps[p.Chain] = append(steps[p.Chain], Step{Delay: pending[p.Chain], TargetKind: "user", TargetExt: p.Persons[0], AdditionalUsers: p.Persons[1:], RoundRobin: p.Type == "notify_person_next_each_time"})
				pending[p.Chain] = 0
			}
		case "notify_on_call_from_schedule":
			steps[p.Chain] = append(steps[p.Chain], Step{Delay: pending[p.Chain], TargetKind: "schedule", TargetExt: p.NotifySchedule})
			pending[p.Chain] = 0
		default:
			if p.ChannelID != "" {
				steps[p.Chain] = append(steps[p.Chain], Step{Delay: pending[p.Chain], TargetKind: "channel", TargetExt: p.ChannelID})
				pending[p.Chain] = 0
				continue
			}
			m.warnf("escalation chain %s: step type %q has no equivalent and was skipped", p.Chain, p.Type)
		}
	}
	for _, c := range b.Chains {
		m.Policies = append(m.Policies, Policy{ExtID: c.ID, Name: c.Name, Steps: steps[c.ID]})
	}
	for _, i := range b.Integrations {
		if i.Chain == "" {
			m.warnf("integration %q has no escalation chain on its default route; skipped", i.Name)
			continue
		}
		m.Services = append(m.Services, Service{Name: i.Name, PolicyExt: i.Chain})
	}
	return m, nil
}

func sortedPolicies(b gBundle) []struct {
	ID             string   `json:"id"`
	Chain          string   `json:"escalation_chain"`
	Position       int      `json:"position"`
	Type           string   `json:"type"`
	Persons        []string `json:"persons_to_notify"`
	NotifySchedule string   `json:"notify_schedule"`
	ChannelID      string   `json:"openduty_channel_id"`
	Duration       int      `json:"duration"`
} {
	ps := append(b.Policies[:0:0], b.Policies...)
	for i := 1; i < len(ps); i++ {
		for j := i; j > 0 && ps[j].Position < ps[j-1].Position; j-- {
			ps[j], ps[j-1] = ps[j-1], ps[j]
		}
	}
	return ps
}

func grafanaLayer(sh gShift) (*Layer, string) {
	if len(sh.RollingUsers) == 0 {
		return nil, "has no rotation (single-user or fixed shifts are not rotations); recreate it as an override or a one-person layer"
	}
	var users []string
	for _, group := range sh.RollingUsers {
		if len(group) > 1 {
			return nil, "a rotation slot with several simultaneous people is not supported"
		}
		if len(group) == 1 {
			users = append(users, group[0])
		}
	}
	if sh.Frequency == nil {
		return nil, "has no frequency"
	}
	iv := sh.Interval
	if iv < 1 {
		iv = 1
	}
	l := &Layer{Anchor: sh.Start, Users: users}
	var period time.Duration
	switch *sh.Frequency {
	case "daily":
		period = 24 * time.Hour * time.Duration(iv)
		if iv == 1 {
			l.Kind = "daily"
		}
	case "weekly":
		period = 7 * 24 * time.Hour * time.Duration(iv)
		if iv == 1 {
			l.Kind = "weekly"
		}
	case "hourly":
		period = time.Hour * time.Duration(iv)
	default:
		return nil, fmt.Sprintf("frequency %q is not supported", *sh.Frequency)
	}
	if l.Kind == "" {
		l.Kind, l.ShiftLength = "custom", period
	}
	return grafanaWindows(sh, l, period)
}
