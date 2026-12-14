// Package related suggests that two incidents may be part of the same problem, from facts OpenDuty already holds:
// they started close together and share a dependency between their services, a host or namespace or cluster named
// in their alerts, or a recent change. It only ever suggests. Nothing here merges, silences, delays or re-routes a
// page; a person decides, and the decision is a link that shows the incidents together.
//
// The rules favour few false suggestions: starting close together is required but never enough on its own, and a
// weak signal (same cluster, same service) needs a second one.
package related

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Window is how close in time two incidents must start for any signal to count.
const Window = 30 * time.Minute

// ChangeLookback is how far before the earlier incident a change still counts.
const ChangeLookback = 2 * time.Hour

// Strength of a signal. A pair is suggested when the strengths add to at least Threshold.
const (
	Weak      = 1
	Medium    = 2
	Threshold = 2
)

// Reason is one fact that makes two incidents look related.
type Reason struct {
	Signal   string `json:"signal"`   // dependency, indirect_dependency, host, namespace, cluster, change, same_service
	Strength int    `json:"strength"` // Weak or Medium
	Text     string `json:"text"`
}

// Facts are what is known about one incident for comparison.
type Facts struct {
	ID        string
	Title     string
	ServiceID string
	Service   string
	Triggered time.Time
	Labels    Labels
}

// Dep is "Service depends on Upstream", directly (Hops 1) or through other services (Hops 2 or 3).
type Dep struct {
	Service, Upstream string
	Hops              int
}

// MaxHops is how far through other services a dependency is followed.
const MaxHops = 3

// Change is a recorded change to a service.
type Change struct {
	ID, ServiceID, Title string
	At                   time.Time
}

// Labels are the few alert labels that say where a problem is, normalized for comparison.
type Labels struct{ Host, Namespace, Cluster string }

// generic values say nothing about where: they are on every alert.
var generic = map[string]bool{"": true, "default": true, "localhost": true, "unknown": true, "none": true, "null": true, "n/a": true, "-": true,
	"127.0.0.1": true, "::1": true, "kube-system": true}

func clean(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	if len(v) > 100 || generic[v] {
		return ""
	}
	return v
}

// stripPort turns "db-1.internal:9100" into "db-1.internal" (and leaves IPv6 alone).
func stripPort(v string) string {
	if strings.Count(v, ":") == 1 {
		if i := strings.LastIndex(v, ":"); i > 0 {
			return v[:i]
		}
	}
	return v
}

// ParseLabels reads the location labels out of a stored alert payload: an Alertmanager-style "labels" object, or
// the top level of the details a sender attached.
func ParseLabels(payload []byte) Labels {
	var top map[string]any
	if json.Unmarshal(payload, &top) != nil {
		return Labels{}
	}
	src := []map[string]any{top}
	if l, ok := top["labels"].(map[string]any); ok {
		src = []map[string]any{l, top} // labels win
	}
	get := func(keys ...string) string {
		for _, m := range src {
			for _, k := range keys {
				for mk, mv := range m {
					if strings.EqualFold(mk, k) {
						if s, ok := mv.(string); ok && clean(s) != "" {
							return clean(s)
						}
					}
				}
			}
		}
		return ""
	}
	var l Labels
	l.Host = clean(stripPort(get("host", "hostname", "node", "nodename", "instance")))
	l.Namespace = get("namespace", "kubernetes_namespace")
	l.Cluster = get("cluster", "cluster_name")
	return l
}

// Merge keeps the first non-empty value of each label.
func (l Labels) Merge(o Labels) Labels {
	if l.Host == "" {
		l.Host = o.Host
	}
	if l.Namespace == "" {
		l.Namespace = o.Namespace
	}
	if l.Cluster == "" {
		l.Cluster = o.Cluster
	}
	return l
}

func abs(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

func mins(d time.Duration) int { return int(abs(d).Minutes()) }

// Compare returns why x and y might be related. A pair that did not start within Window of each other has no
// reasons, whatever else they share. The result is empty unless the strengths reach Threshold.
func Compare(x, y Facts, deps []Dep, changes []Change) []Reason {
	if x.ID == y.ID || abs(x.Triggered.Sub(y.Triggered)) > Window {
		return nil
	}
	gap := mins(x.Triggered.Sub(y.Triggered))
	var out []Reason
	add := func(signal string, strength int, format string, a ...any) {
		out = append(out, Reason{signal, strength, fmt.Sprintf(format, a...)})
	}
	if x.ServiceID != y.ServiceID {
		direct, indirect := false, 0
		var down, up string
		for _, d := range deps {
			var from, to string
			switch {
			case d.Service == x.ServiceID && d.Upstream == y.ServiceID:
				from, to = x.Service, y.Service
			case d.Service == y.ServiceID && d.Upstream == x.ServiceID:
				from, to = y.Service, x.Service
			default:
				continue
			}
			if d.Hops <= 1 {
				direct = true
				add("dependency", Medium, "%s depends on %s, and both started within %d minute(s) of each other", from, to, gap)
			} else if d.Hops <= MaxHops && (indirect == 0 || d.Hops < indirect) {
				indirect, down, up = d.Hops, from, to
			}
		}
		// Through other services is a weaker claim: it counts on its own as a hint only with a second signal.
		if !direct && indirect > 0 {
			add("indirect_dependency", Weak, "%s depends on %s through %d other service(s), and both started within %d minute(s) of each other", down, up, indirect-1, gap)
		}
	} else {
		add("same_service", Weak, "the same service, %d minute(s) apart", gap)
	}
	if x.Labels.Host != "" && x.Labels.Host == y.Labels.Host {
		add("host", Medium, "both alerts name the host %s", x.Labels.Host)
	}
	if x.Labels.Namespace != "" && x.Labels.Namespace == y.Labels.Namespace {
		add("namespace", Medium, "both alerts name the namespace %s", x.Labels.Namespace)
	}
	if x.Labels.Cluster != "" && x.Labels.Cluster == y.Labels.Cluster {
		add("cluster", Weak, "both alerts name the cluster %s", x.Labels.Cluster)
	}
	// A change to something both depend on (or one of them is, and the other depends on), made before both began.
	// A change to only one of them says nothing about the other.
	first := x.Triggered
	if y.Triggered.Before(first) {
		first = y.Triggered
	}
	reach := func(id string) map[string]bool {
		m := map[string]bool{id: true}
		for _, d := range deps {
			if d.Service == id && d.Hops <= 1 {
				m[d.Upstream] = true
			}
		}
		return m
	}
	rx, ry := reach(x.ServiceID), reach(y.ServiceID)
	for _, c := range changes {
		if rx[c.ServiceID] && ry[c.ServiceID] && !c.At.After(first) && first.Sub(c.At) <= ChangeLookback {
			add("change", Medium, "both followed the change %q, %d minute(s) before the first of them", c.Title, mins(first.Sub(c.At)))
			break // one is enough to say
		}
	}
	total := 0
	for _, r := range out {
		total += r.Strength
	}
	if total < Threshold {
		return nil
	}
	return out
}
