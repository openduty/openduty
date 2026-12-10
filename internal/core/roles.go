// Package core holds cross-package contracts (interfaces) and the process
// role model shared by the openduty binary. Other internal packages depend on
// the interfaces defined here rather than on each other's internals.
package core

import (
	"fmt"
	"sort"
	"strings"
)

// Role is a function a single openduty process performs.
type Role string

const (
	RoleAPI   Role = "api"   // stateless HTTP surface + agent stream
	RoleWeb   Role = "web"   // embedded UI and server-rendered pages
	RoleTimer Role = "timer" // durable timers, escalation, housekeeping
	// RoleWatchdog tells a human directly when the pipeline cannot page. It is
	// not in the default set: run it as its own process so it survives core.
	RoleWatchdog Role = "watchdog"
)

// DefaultRoles is what a bare `openduty` runs: everything.
func DefaultRoles() RoleSet { return NewRoleSet(RoleAPI, RoleWeb, RoleTimer) }

// RoleSet is an immutable set of roles.
type RoleSet struct{ m map[Role]struct{} }

func NewRoleSet(rs ...Role) RoleSet {
	m := make(map[Role]struct{}, len(rs))
	for _, r := range rs {
		m[r] = struct{}{}
	}
	return RoleSet{m: m}
}

func (s RoleSet) Has(r Role) bool { _, ok := s.m[r]; return ok }

func (s RoleSet) String() string {
	out := make([]string, 0, len(s.m))
	for r := range s.m {
		out = append(out, string(r))
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}

// ParseRoles parses a comma-separated --role value. An empty string yields
// DefaultRoles. Unknown or duplicate-only input is an error.
func ParseRoles(v string) (RoleSet, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return DefaultRoles(), nil
	}
	var rs []Role
	for _, p := range strings.Split(v, ",") {
		p = strings.TrimSpace(p)
		switch Role(p) {
		case RoleAPI, RoleWeb, RoleTimer, RoleWatchdog:
			rs = append(rs, Role(p))
		case "":
			return RoleSet{}, fmt.Errorf("empty role in %q", v)
		default:
			return RoleSet{}, fmt.Errorf("unknown role %q (valid: api, web, timer, watchdog)", p)
		}
	}
	return NewRoleSet(rs...), nil
}
