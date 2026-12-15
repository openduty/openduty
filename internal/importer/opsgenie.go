package importer

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

type ogBundle struct {
	Users []struct {
		ID       string `json:"id"`
		Username string `json:"username"`
		FullName string `json:"fullName"`
		TimeZone string `json:"timeZone"`
	} `json:"users"`
	Schedules []struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		Timezone  string `json:"timezone"`
		Rotations []struct {
			Name         string    `json:"name"`
			Type         string    `json:"type"`
			Length       int       `json:"length"`
			StartDate    time.Time `json:"startDate"`
			Participants []struct {
				Type     string `json:"type"`
				ID       string `json:"id"`
				Username string `json:"username"`
			} `json:"participants"`
			TimeRestriction *json.RawMessage `json:"timeRestriction"`
		} `json:"rotations"`
		Timeline []struct {
			User  string    `json:"user"`
			Start time.Time `json:"start"`
			End   time.Time `json:"end"`
		} `json:"timeline"`
	} `json:"schedules"`
	Escalations []struct {
		ID     string `json:"id"`
		Name   string `json:"name"`
		Repeat *struct {
			Count int `json:"count"`
		} `json:"repeat"`
		Rules []struct {
			Delay struct {
				TimeAmount int    `json:"timeAmount"`
				TimeUnit   string `json:"timeUnit"`
			} `json:"delay"`
			Recipient struct {
				Type     string `json:"type"`
				ID       string `json:"id"`
				Username string `json:"username"`
			} `json:"recipient"`
		} `json:"rules"`
	} `json:"escalations"`
	Integrations []struct {
		ID         string `json:"id"`
		Name       string `json:"name"`
		Escalation string `json:"escalation"`
	} `json:"integrations"`
}

// ParseOpsgenie reads a bundle of Opsgenie API responses into a Model.
func ParseOpsgenie(data []byte) (*Model, error) {
	var b ogBundle
	if err := json.Unmarshal(data, &b); err != nil {
		return nil, fmt.Errorf("opsgenie bundle: %w", err)
	}
	m := &Model{Source: "opsgenie"}
	// Opsgenie identifies users by username (their email); use it as the id.
	for _, u := range b.Users {
		m.Users = append(m.Users, User{ExtID: strings.ToLower(u.Username), Name: u.FullName, Email: u.Username, TZ: u.TimeZone})
	}
	for _, s := range b.Schedules {
		sc := Schedule{ExtID: s.ID, Name: s.Name, TZ: s.Timezone}
		for _, t := range s.Timeline {
			sc.Expected = append(sc.Expected, Shift{Email: t.User, Start: t.Start, End: t.End})
		}
		for _, r := range s.Rotations {
			var users []string
			for _, p := range r.Participants {
				if p.Type != "user" {
					m.warnf("schedule %q rotation %q: participant of type %q is not supported", s.Name, r.Name, p.Type)
					continue
				}
				users = append(users, strings.ToLower(p.Username))
			}
			n := r.Length
			if n < 1 {
				n = 1
			}
			l := Layer{Anchor: r.StartDate, Users: users}
			switch r.Type {
			case "daily":
				l.Kind = "daily"
				if n != 1 {
					l.Kind, l.ShiftLength = "custom", time.Duration(n)*24*time.Hour
				}
			case "weekly":
				l.Kind = "weekly"
				if n != 1 {
					l.Kind, l.ShiftLength = "custom", time.Duration(n)*7*24*time.Hour
				}
			case "hourly":
				l.Kind, l.ShiftLength = "custom", time.Duration(n)*time.Hour
			default:
				m.warnf("schedule %q rotation %q: type %q is not supported", s.Name, r.Name, r.Type)
				continue
			}
			if r.TimeRestriction != nil {
				windows, err := opsWindows(*r.TimeRestriction)
				if err != nil {
					m.warnf("schedule %q rotation %q skipped due to invalid time restriction (%v)", s.Name, r.Name, err)
					continue
				}
				l.Windows = windows
			}
			sc.Layers = append(sc.Layers, l)
		}
		m.Schedules = append(m.Schedules, sc)
	}
	for _, e := range b.Escalations {
		p := Policy{ExtID: e.ID, Name: e.Name}
		if e.Repeat != nil {
			p.Repeat = e.Repeat.Count
		}
		for i, r := range e.Rules {
			d := time.Duration(r.Delay.TimeAmount) * time.Minute
			if strings.EqualFold(r.Delay.TimeUnit, "hours") {
				d = time.Duration(r.Delay.TimeAmount) * time.Hour
			}
			st := Step{Delay: d}
			switch r.Recipient.Type {
			case "user":
				st.TargetKind, st.TargetExt = "user", strings.ToLower(r.Recipient.Username)
			case "schedule":
				st.TargetKind, st.TargetExt = "schedule", r.Recipient.ID
			default:
				m.warnf("escalation %q rule %d: recipient type %q is not supported and was skipped", e.Name, i, r.Recipient.Type)
				continue
			}
			p.Steps = append(p.Steps, st)
		}
		m.Policies = append(m.Policies, p)
	}
	for _, i := range b.Integrations {
		if i.Escalation == "" {
			m.warnf("integration %q routes to no escalation; skipped", i.Name)
			continue
		}
		m.Services = append(m.Services, Service{Name: i.Name, PolicyExt: i.Escalation})
	}
	return m, nil
}
