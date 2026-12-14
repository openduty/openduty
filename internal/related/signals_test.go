package related

import (
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

func fx(id, svc string, at time.Duration, l Labels) Facts {
	return Facts{ID: id, Title: id, ServiceID: svc, Service: "svc-" + svc, Triggered: t0.Add(at), Labels: l}
}

func signals(rs []Reason) string {
	var s []string
	for _, r := range rs {
		s = append(s, r.Signal)
	}
	return strings.Join(s, ",")
}

func TestParseLabelsReadsAlertmanagerAndPlainDetails(t *testing.T) {
	cases := map[string]Labels{
		`{"labels":{"instance":"DB-1.internal:9100","namespace":"Payments","cluster":"prod-eu"}}`: {Host: "db-1.internal", Namespace: "payments", Cluster: "prod-eu"},
		`{"host":"web-3","namespace":"shop"}`:                                                     {Host: "web-3", Namespace: "shop"},
		`{"labels":{"node":"n1"},"host":"other"}`:                                                 {Host: "n1"}, // labels win
		`{"hostname":"  H1  "}`:                                                                   {Host: "h1"},
		`{"labels":{"namespace":"default","instance":"localhost:9100","cluster":"unknown"}}`:      {},
		`{"labels":{"instance":"::1"}}`:                                                           {},
		`{"labels":{"instance":"fe80::1"}}`:                                                       {Host: "fe80::1"}, // IPv6 keeps its colons
		`{"host":5,"namespace":["a"]}`:                                                            {},
		`not json`:                                                                                {},
		`{}`:                                                                                      {},
		`{"kubernetes_namespace":"kube-system"}`:                                                  {},
		`{"kubernetes_namespace":"payments"}`:                                                     {Namespace: "payments"},
		`{"cluster_name":"c1"}`:                                                                   {Cluster: "c1"},
	}
	for in, want := range cases {
		if got := ParseLabels([]byte(in)); got != want {
			t.Errorf("%s: %+v want %+v", in, got, want)
		}
	}
	if got := ParseLabels([]byte(`{"host":"` + strings.Repeat("a", 101) + `"}`)); got.Host != "" {
		t.Errorf("an overlong value is ignored: %+v", got)
	}
	a, b := Labels{Host: "h"}, Labels{Host: "x", Namespace: "n", Cluster: "c"}
	if m := a.Merge(b); m != (Labels{Host: "h", Namespace: "n", Cluster: "c"}) {
		t.Errorf("%+v", m)
	}
}

func TestEachSignalOnItsOwn(t *testing.T) {
	x := fx("x", "A", 0, Labels{})
	// A dependency, in either direction, with both starting close together.
	y := fx("y", "B", 5*time.Minute, Labels{})
	for _, dep := range []Dep{{"A", "B", 1}, {"B", "A", 1}} {
		if got := signals(Compare(x, y, []Dep{dep}, nil)); got != "dependency" {
			t.Errorf("%+v: %q", dep, got)
		}
	}
	// A shared host or namespace is enough; a shared cluster is not.
	if got := signals(Compare(fx("x", "A", 0, Labels{Host: "h1"}), fx("y", "B", time.Minute, Labels{Host: "h1"}), nil, nil)); got != "host" {
		t.Errorf("%q", got)
	}
	if got := signals(Compare(fx("x", "A", 0, Labels{Namespace: "n"}), fx("y", "B", time.Minute, Labels{Namespace: "n"}), nil, nil)); got != "namespace" {
		t.Errorf("%q", got)
	}
	if got := Compare(fx("x", "A", 0, Labels{Cluster: "c"}), fx("y", "B", time.Minute, Labels{Cluster: "c"}), nil, nil); got != nil {
		t.Errorf("a shared cluster alone is not enough: %+v", got)
	}
	// The same service alone is not enough either.
	if got := Compare(x, fx("y", "A", time.Minute, Labels{}), nil, nil); got != nil {
		t.Errorf("%+v", got)
	}
	// A change to something both depend on, before both, is enough.
	ch := []Change{{ID: "c1", ServiceID: "U", Title: "deploy v9", At: t0.Add(-20 * time.Minute)}}
	deps := []Dep{{"A", "U", 1}, {"B", "U", 1}}
	got := Compare(x, y, deps, ch)
	if signals(got) != "change" || !strings.Contains(got[0].Text, "deploy v9") || !strings.Contains(got[0].Text, "20 minute") {
		t.Errorf("%+v", got)
	}
	// Two weak signals together are enough.
	if got := signals(Compare(fx("x", "A", 0, Labels{Cluster: "c"}), fx("y", "A", time.Minute, Labels{Cluster: "c"}), nil, nil)); got != "same_service,cluster" {
		t.Errorf("%q", got)
	}
}

func TestNothingCountsWithoutBeingClose(t *testing.T) {
	x := fx("x", "A", 0, Labels{Host: "h"})
	for _, gap := range []time.Duration{Window + time.Second, -Window - time.Second, 3 * time.Hour} {
		y := fx("y", "B", gap, Labels{Host: "h"})
		if got := Compare(x, y, []Dep{{"A", "B", 1}}, nil); got != nil {
			t.Errorf("gap %v: %+v", gap, got)
		}
	}
	// The edge itself is included, both ways round.
	if got := Compare(x, fx("y", "B", Window, Labels{Host: "h"}), nil, nil); got == nil {
		t.Error("exactly at the window")
	}
	if got := Compare(x, fx("y", "B", -Window, Labels{Host: "h"}), nil, nil); got == nil {
		t.Error("exactly at the window, earlier")
	}
	if got := Compare(x, x, nil, nil); got != nil {
		t.Error("an incident is not related to itself")
	}
}

func TestAChangeToOnlyOneSideIsNotEvidence(t *testing.T) {
	x, y := fx("x", "A", 0, Labels{}), fx("y", "B", time.Minute, Labels{})
	// A deploy of A before both says nothing about B, which does not depend on A.
	if got := Compare(x, y, nil, []Change{{ServiceID: "A", Title: "d", At: t0.Add(-10 * time.Minute)}}); got != nil {
		t.Errorf("%+v", got)
	}
	// But if B depends on A, a deploy of A is shared.
	if got := Compare(x, y, []Dep{{"B", "A", 1}}, []Change{{ServiceID: "A", Title: "d", At: t0.Add(-10 * time.Minute)}}); !strings.Contains(signals(got), "change") {
		t.Errorf("%+v", got)
	}
	shared := []Dep{{"A", "U", 1}, {"B", "U", 1}}
	late := []Change{{ServiceID: "U", Title: "d", At: t0.Add(5 * time.Minute)}}    // after the first incident
	old := []Change{{ServiceID: "U", Title: "d", At: t0.Add(-ChangeLookback - 1)}} // too long before
	for _, ch := range [][]Change{late, old} {
		if got := Compare(x, y, shared, ch); got != nil {
			t.Errorf("%+v", got)
		}
	}
	edge := []Change{{ServiceID: "U", Title: "d", At: t0.Add(-ChangeLookback)}}
	if got := Compare(x, y, shared, edge); got == nil {
		t.Error("exactly at the look-back")
	}
	atFirst := []Change{{ServiceID: "U", Title: "d", At: t0}}
	if got := Compare(x, y, shared, atFirst); got == nil {
		t.Error("a change at the same instant as the first incident")
	}
}

func TestSimilarTitlesOnUnrelatedServicesAreNotSuggested(t *testing.T) {
	x := Facts{ID: "x", Title: "Database connection timeout", ServiceID: "A", Triggered: t0}
	y := Facts{ID: "y", Title: "Database connection timeout", ServiceID: "B", Triggered: t0.Add(time.Minute)}
	if got := Compare(x, y, nil, nil); got != nil {
		t.Fatalf("matching text alone must not relate two unrelated services: %+v", got)
	}
}

func TestStrengthsAddUpToTheThreshold(t *testing.T) {
	if Threshold != Medium || Weak*2 < Threshold || Weak >= Threshold {
		t.Fatalf("the thresholds changed meaning: %d %d %d", Weak, Medium, Threshold)
	}
}

func TestADependencyThroughOtherServicesIsOnlyAWeakSignal(t *testing.T) {
	x, y := fx("x", "A", 0, Labels{}), fx("y", "C", time.Minute, Labels{})
	via := []Dep{{"A", "B", 1}, {"B", "C", 1}, {"A", "C", 2}}
	// On its own it is not enough: a long chain explains too many pairs.
	if got := Compare(x, y, via, nil); got != nil {
		t.Errorf("one indirect dependency alone was suggested: %+v", got)
	}
	// With a second signal it is, and the reason says how far.
	y.Labels = Labels{Cluster: "c"}
	x.Labels = Labels{Cluster: "c"}
	got := Compare(x, y, via, nil)
	if signals(got) != "indirect_dependency,cluster" || !strings.Contains(got[0].Text, "through 1 other service") {
		t.Errorf("%+v", got)
	}
	// The same chain the other way round reads the same.
	if got := Compare(y, x, via, nil); signals(got) != "indirect_dependency,cluster" {
		t.Errorf("%+v", got)
	}
	// Too far is ignored, and a direct dependency wins over an indirect one.
	far := []Dep{{"A", "C", MaxHops + 1}}
	if got := Compare(x, y, far, nil); got != nil {
		t.Errorf("a dependency beyond MaxHops counted: %+v", got)
	}
	both := []Dep{{"A", "C", 3}, {"A", "C", 1}}
	if got := Compare(x, y, both, nil); signals(got) != "dependency,cluster" {
		t.Errorf("%+v", got)
	}
}
