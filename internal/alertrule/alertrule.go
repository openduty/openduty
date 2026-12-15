// Package alertrule holds the per-service rules that run on every inbound
// alert before an incident is opened: suppress it, send it to another service,
// change its urgency or severity, or group it with related alerts.
//
// It is pure: no database, no clock. Rules are data and evaluating one cannot
// loop, allocate without bound or run anything. Conditions use the same tiny
// JSON-path subset as inbound mappings, and regular expressions are RE2, so a
// bad pattern cannot hang the engine.
package alertrule

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/openduty/openduty/internal/mapping"
)

const (
	ActionSuppress = "suppress" // drop the alert: no incident, no page
	ActionApply    = "apply"    // route, re-prioritise and/or group

	MaxConditions = 10
	MaxGroupBy    = 5
	maxValueLen   = 512
	maxRegexLen   = 256
	maxMatchLen   = 4096 // longest text a condition is evaluated against
)

// Fields every alert has. Anything starting with $ is a path into its payload.
var BuiltinFields = []string{"source", "severity", "summary", "urgency", "dedup_key"}

var (
	Operators  = []string{"eq", "ne", "contains", "not_contains", "regex", "exists"}
	severities = map[string]bool{"critical": true, "error": true, "warning": true, "info": true}
)

// Condition is one test on one field. All of a rule's conditions must hold.
type Condition struct {
	Field string `json:"field"`
	Op    string `json:"op"`
	Value string `json:"value,omitempty"`
}

// Rule is one stored rule.
type Rule struct {
	ID                 string      `json:"id"`
	ServiceID          string      `json:"service_id"`
	Name               string      `json:"name"`
	Position           int         `json:"position"`
	Enabled            bool        `json:"enabled"`
	Conditions         []Condition `json:"conditions"`
	Action             string      `json:"action"`
	RouteServiceID     string      `json:"route_service_id,omitempty"`
	SetUrgency         string      `json:"set_urgency,omitempty"`
	SetSeverity        string      `json:"set_severity,omitempty"`
	GroupWindowSeconds int         `json:"group_window_seconds,omitempty"`
	GroupBy            []string    `json:"group_by,omitempty"`
	ExpiresAt          *time.Time  `json:"expires_at,omitempty"`
}

// Alert is the view of an inbound alert that rules can see.
type Alert struct {
	Source, Severity, Summary, Urgency, DedupKey string
	Payload                                      any // decoded JSON, or nil
}

func validField(f string) error {
	for _, b := range BuiltinFields {
		if f == b {
			return nil
		}
	}
	if strings.HasPrefix(f, "$") {
		return mapping.ValidatePath(f)
	}
	return fmt.Errorf("field %q must be one of %s, or a payload path starting with $", f, strings.Join(BuiltinFields, ", "))
}

// Validate checks a rule's shape before it is stored.
func (r Rule) Validate() error {
	if n := len(strings.TrimSpace(r.Name)); n == 0 || len(r.Name) > 80 {
		return fmt.Errorf("name must be 1 to 80 characters")
	}
	if len(r.Conditions) > MaxConditions {
		return fmt.Errorf("a rule can have at most %d conditions", MaxConditions)
	}
	for i, c := range r.Conditions {
		if err := validField(c.Field); err != nil {
			return fmt.Errorf("condition %d: %v", i+1, err)
		}
		known := false
		for _, o := range Operators {
			known = known || o == c.Op
		}
		if !known {
			return fmt.Errorf("condition %d: operator must be one of %s", i+1, strings.Join(Operators, ", "))
		}
		switch {
		case c.Op == "exists":
			if c.Value != "" {
				return fmt.Errorf("condition %d: exists takes no value", i+1)
			}
		case c.Value == "" || len(c.Value) > maxValueLen:
			return fmt.Errorf("condition %d: value must be 1 to %d characters", i+1, maxValueLen)
		case c.Op == "regex":
			if len(c.Value) > maxRegexLen {
				return fmt.Errorf("condition %d: pattern is longer than %d characters", i+1, maxRegexLen)
			}
			if _, err := regexp.Compile(c.Value); err != nil {
				return fmt.Errorf("condition %d: not a valid pattern: %v", i+1, err)
			}
		}
	}
	if r.GroupWindowSeconds < 0 || r.GroupWindowSeconds > 604800 {
		return fmt.Errorf("group_window_seconds must be between 0 and 604800")
	}
	if r.GroupWindowSeconds != 0 && len(r.GroupBy) == 0 {
		return fmt.Errorf("group_window_seconds requires group_by")
	}
	switch r.Action {
	case ActionSuppress:
		if len(r.Conditions) == 0 {
			return fmt.Errorf("a suppress rule needs at least one condition, or it would drop every alert")
		}
		if r.RouteServiceID != "" || r.SetUrgency != "" || r.SetSeverity != "" || len(r.GroupBy) > 0 {
			return fmt.Errorf("a suppress rule drops the alert, so it cannot also route, re-prioritise or group")
		}
	case ActionApply:
		if r.RouteServiceID == "" && r.SetUrgency == "" && r.SetSeverity == "" && len(r.GroupBy) == 0 {
			return fmt.Errorf("an apply rule must do something: route to a service, set urgency or severity, or group")
		}
		if r.SetUrgency != "" && r.SetUrgency != "high" && r.SetUrgency != "low" {
			return fmt.Errorf("set_urgency must be high or low")
		}
		if r.SetSeverity != "" && !severities[r.SetSeverity] {
			return fmt.Errorf("set_severity must be critical, error, warning or info")
		}
		if r.RouteServiceID == r.ServiceID && r.RouteServiceID != "" {
			return fmt.Errorf("a rule cannot route a service to itself")
		}
		if len(r.GroupBy) > MaxGroupBy {
			return fmt.Errorf("group by at most %d fields", MaxGroupBy)
		}
		seen := map[string]bool{}
		for _, f := range r.GroupBy {
			if err := validField(f); err != nil {
				return fmt.Errorf("group_by: %v", err)
			}
			if seen[f] {
				return fmt.Errorf("group_by lists %q twice", f)
			}
			seen[f] = true
		}
	default:
		return fmt.Errorf("action must be %s or %s", ActionSuppress, ActionApply)
	}
	return nil
}

// Field returns the value of a field on the alert, and whether it is present.
func (a Alert) Field(name string) (string, bool) {
	var v string
	switch name {
	case "source":
		v = a.Source
	case "severity":
		v = a.Severity
	case "summary":
		v = a.Summary
	case "urgency":
		v = a.Urgency
	case "dedup_key":
		v = a.DedupKey
	default:
		if strings.HasPrefix(name, "$") {
			return mapping.Extract(name, a.Payload)
		}
		return "", false
	}
	return v, v != ""
}

func clip(s string) string {
	if len(s) > maxMatchLen {
		return s[:maxMatchLen]
	}
	return s
}

// holds reports whether one condition is true for the alert. eq, ne, contains
// and not_contains ignore case, because severities and names arrive as "Critical",
// "CRITICAL" and "critical" from different sources. A missing field is empty text.
func (c Condition) holds(a Alert) bool {
	got, present := a.Field(c.Field)
	got = clip(got)
	switch c.Op {
	case "exists":
		return present
	case "eq":
		return strings.EqualFold(got, c.Value)
	case "ne":
		return !strings.EqualFold(got, c.Value)
	case "contains":
		return strings.Contains(strings.ToLower(got), strings.ToLower(c.Value))
	case "not_contains":
		return !strings.Contains(strings.ToLower(got), strings.ToLower(c.Value))
	case "regex":
		re, err := regexp.Compile(c.Value)
		return err == nil && re.MatchString(got)
	}
	return false
}

// Matches reports whether every condition holds. A rule with none matches every alert.
func (r Rule) Matches(a Alert) bool {
	for _, c := range r.Conditions {
		if !c.holds(a) {
			return false
		}
	}
	return true
}

// Active reports whether the rule is switched on and not past its end time.
func (r Rule) Active(now time.Time) bool {
	return r.Enabled && (r.ExpiresAt == nil || r.ExpiresAt.After(now))
}

// FirstMatch returns the first active rule, in order, that matches, or nil.
// The first match decides: later rules are not consulted.
func FirstMatch(rules []Rule, a Alert, now time.Time) *Rule {
	for i := range rules {
		if rules[i].Active(now) && rules[i].Matches(a) {
			return &rules[i]
		}
	}
	return nil
}

// GroupKey is a stable identifier for alerts that share the rule's group_by
// values. Fields are length-prefixed so ("a","bc") and ("ab","c") differ. An
// alert missing a field groups with others missing it.
func (r Rule) GroupKey(a Alert) string {
	h := sha256.New()
	for _, f := range r.GroupBy {
		v, _ := a.Field(f)
		var n [4]byte
		binary.BigEndian.PutUint32(n[:], uint32(len(v)))
		h.Write(n[:])
		h.Write([]byte(v))
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}
