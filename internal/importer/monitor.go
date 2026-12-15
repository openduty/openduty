package importer

// Monitor import: a common model for uptime monitors read from another tool, and a pure classifier that says, for
// each one, whether it can be created in OpenDuty exactly, needs a person to look at it, or cannot be imported.
//
// The rules this file enforces, so that they hold for every provider adapter:
//
//   - Nothing is silently changed. An interval OpenDuty cannot run as given, a status range it cannot express, an
//     assertion it has no equivalent for: each makes the item "manual" or "unsupported" with a reason, never a
//     rounded or dropped value.
//   - A difference that is small and well understood is an "approximation" with a stable code. An item with
//     approximations is manual until the operator accepts that code by name, and the accepted codes are recorded.
//   - Credentials never travel. A URL with a user name, a secret in a query string, a credential-bearing header or
//     a request body is reported (redacted) and needs manual work: this importer has nowhere safe to put them.
//   - A paused monitor is created disabled and can never be enabled by the import.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/openduty/openduty/internal/checks"
	"github.com/openduty/openduty/internal/publicnet"
)

// Provider names, as used in plans and manifests.
const (
	ProviderUptimeKuma  = "uptime-kuma"
	ProviderUptimeRobot = "uptimerobot"
	ProviderBetterStack = "betterstack"
)

// Monitor is one monitor from a source tool, normalized. Fields a source does not have stay zero.
type Monitor struct {
	Provider string `json:"provider"`
	Instance string `json:"instance"` // source instance or account: a host name, account id or team slug
	Team     string `json:"team"`     // group or team inside the instance, "" when there is none
	ObjectID string `json:"object_id"`
	Name     string `json:"name"`
	Kind     string `json:"kind"` // http | tcp | heartbeat | the source's own type for anything else
	// Target is a URL for http, host:port for tcp, "" for a heartbeat. It is stored as read; Redacted is the
	// version that may be shown or serialized.
	Target     string        `json:"target"`
	Method     string        `json:"method,omitempty"`
	Interval   time.Duration `json:"interval"`
	Timeout    time.Duration `json:"timeout,omitempty"`
	Paused     bool          `json:"paused"`
	Grace      time.Duration `json:"grace,omitempty"` // heartbeats: how late a ping may be
	Statuses   []StatusRange `json:"statuses,omitempty"`
	Redirects  *int          `json:"max_redirects,omitempty"` // nil: the source did not say
	IgnoreTLS  bool          `json:"ignore_tls,omitempty"`
	Keyword    string        `json:"keyword,omitempty"`
	KeywordNot bool          `json:"keyword_absent,omitempty"` // the keyword must NOT be present
	CaseFold   bool          `json:"keyword_case_insensitive,omitempty"`
	// Things the source has that OpenDuty cannot carry over. They are facts about the source monitor, set by the
	// adapter, and each one makes the item manual: Headers and Body can hold credentials, the rest change what is measured.
	HasHeaders   bool     `json:"has_headers,omitempty"`
	HasBody      bool     `json:"has_body,omitempty"`
	HasAuth      bool     `json:"has_auth,omitempty"`
	Unsupported  []string `json:"unsupported,omitempty"` // each entry names one source feature with no equivalent
	SourceStatus string   `json:"source_status,omitempty"`
	// Retries is how many consecutive failures the source waits for before it reports down. OpenDuty decides with
	// its own confirmation quorum and window, so a source that retries is an approximation, not a copy.
	Retries int `json:"retries,omitempty"`
}

// StatusRange is an inclusive range of HTTP status codes the source treats as up.
type StatusRange struct{ From, To int }

// Source is everything read from one source in one run.
type Source struct {
	Provider string    `json:"provider"`
	Instance string    `json:"instance"`
	Complete bool      `json:"complete"` // false: a page was missing or a read was interrupted; apply is blocked
	Monitors []Monitor `json:"monitors"`
	Warnings []string  `json:"warnings,omitempty"`
	// Expected is the number of monitors the source says exist (0 when it does not say).
	Expected int `json:"expected,omitempty"`
	// pages describes the saved responses this source was read from, so merging several can tell whether the set is whole.
	pages []page
}

type page struct {
	family  string // "monitors" or "heartbeats"
	pending bool   // the response announces a next page
}

// MergeSources joins the sources read from several saved pages of the same account into one. The result is complete
// only if the pages form whole sets: for a source that numbers its monitors, every one of them is present; for one
// that links its pages, each family of pages has exactly one last page and every other page links to a next.
func MergeSources(parts ...*Source) (*Source, error) {
	if len(parts) == 0 {
		return nil, errors.New("nothing to merge")
	}
	out := &Source{Provider: parts[0].Provider, Instance: parts[0].Instance, Complete: true}
	families := map[string][2]int{} // family -> pages, pending
	seen := map[string]bool{}
	for _, p := range parts {
		if p.Provider != out.Provider || p.Instance != out.Instance {
			return nil, fmt.Errorf("these files are from different sources (%s/%s and %s/%s)", out.Provider, out.Instance, p.Provider, p.Instance)
		}
		for _, m := range p.Monitors {
			// The same monitor in two files (a page given twice) is counted once, so it cannot stand in for a missing one.
			k := m.Team + "\x1f" + m.ObjectID
			if seen[k] {
				out.Warnings = append(out.Warnings, "monitor "+m.ObjectID+" appears in more than one file: kept once")
				continue
			}
			seen[k] = true
			out.Monitors = append(out.Monitors, m)
		}
		out.Warnings = append(out.Warnings, p.Warnings...)
		if p.Expected > out.Expected {
			out.Expected = p.Expected
		}
		for _, pg := range p.pages {
			c := families[pg.family]
			c[0]++
			if pg.pending {
				c[1]++
			}
			families[pg.family] = c
		}
	}
	switch {
	case out.Expected > 0:
		out.Complete = len(out.Monitors) == out.Expected
		if !out.Complete {
			out.Warnings = append(out.Warnings, fmt.Sprintf("the source says it has %d monitors and %d were read", out.Expected, len(out.Monitors)))
		}
	default:
		for fam, c := range families {
			if c[1] != c[0]-1 {
				out.Complete = false
				out.Warnings = append(out.Warnings, fmt.Sprintf("the %s pages are not a whole set: %d file(s), %d announcing a next page (a whole set has one last page and every other page links to the next)", fam, c[0], c[1]))
			}
		}
	}
	return out, nil
}

// Status of one planned item.
const (
	StatusCreate      = "create"
	StatusManual      = "manual"
	StatusUnsupported = "unsupported"
)

// Approximation codes: differences small enough to accept by name, never silently.
const (
	ApproxStatus2xx        = "status_2xx_vs_200_399"     // source: 200-299, OpenDuty: 200-399 after redirects
	ApproxPrivateTarget    = "private_target"            // the target is a private or internal address
	ApproxTimeoutDefault   = "timeout_not_in_source"     // the source gave no timeout; the OpenDuty default is used
	ApproxRetries          = "source_retries"            // the source retries before alerting; OpenDuty confirms by quorum
	ApproxRedirectsUnknown = "redirect_handling_unknown" // the source does not say whether it follows redirects
)

// Item is the plan for one monitor.
type Item struct {
	Monitor Monitor `json:"monitor"`
	Status  string  `json:"status"`
	// Reasons explain a manual or unsupported item, one sentence each. They never contain a secret.
	Reasons []string `json:"reasons,omitempty"`
	// Approximations are the codes the operator must accept for this item to be created.
	Approximations []string `json:"approximations,omitempty"`
	// Check is what would be created. Only set for a create item.
	Check *CheckSpec `json:"check,omitempty"`
}

// CheckSpec is the OpenDuty check an item becomes.
type CheckSpec struct {
	Name            string         `json:"name"`
	Kind            string         `json:"kind"`
	Target          string         `json:"target"`
	IntervalSeconds int            `json:"interval_seconds"`
	TimeoutSeconds  int            `json:"timeout_seconds"`
	Config          map[string]any `json:"config,omitempty"`
}

// Options are the operator's decisions for one run.
type Options struct {
	// Accept lists the approximation codes the operator accepts.
	Accept map[string]bool
}

// MarshalJSON writes the redacted target, so a monitor can never be serialized with a credential in its URL: not
// into a plan file, a report or a log. The unredacted target exists only in memory, and only for items that
// Classify accepted, which have none.
func (m Monitor) MarshalJSON() ([]byte, error) {
	type plain Monitor
	p := plain(m)
	p.Target = m.Redacted()
	return json.Marshal(p)
}

// Redacted returns the target with anything secret removed, for plans, reports and logs.
func (m Monitor) Redacted() string {
	switch m.Kind {
	case "http":
		return redactURL(m.Target)
	}
	return m.Target
}

var secretParam = []string{"token", "key", "apikey", "api_key", "secret", "password", "passwd", "pwd", "signature", "sig", "auth", "access_token", "credential", "session"}

func secretName(n string) bool {
	n = strings.ToLower(n)
	for _, s := range secretParam {
		if n == s || strings.Contains(n, s) {
			return true
		}
	}
	return false
}

// redactURL removes a user name and password and the values of query parameters that look like secrets.
func redactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "(unreadable URL)"
	}
	if u.User != nil {
		u.User = url.User("REDACTED")
	}
	if u.RawQuery != "" {
		q := u.Query()
		for k := range q {
			if secretName(k) {
				q.Set(k, "REDACTED")
			}
		}
		u.RawQuery = q.Encode()
	}
	return u.String()
}

// credentialsInURL reports whether the URL carries something that must not be copied into a check.
func credentialsInURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	if u.User != nil {
		return true
	}
	for k := range u.Query() {
		if secretName(k) {
			return true
		}
	}
	return false
}

// Classify turns one monitor into a plan item. It does not touch a database: capacity, name clashes and the
// agent selector are checked against the organization afterwards.
func Classify(m Monitor, opt Options) Item {
	it := Item{Monitor: m, Status: StatusManual}
	manual := func(f string, a ...any) { it.Reasons = append(it.Reasons, fmt.Sprintf(f, a...)) }
	approx := func(code string) {
		for _, c := range it.Approximations {
			if c == code {
				return
			}
		}
		it.Approximations = append(it.Approximations, code)
	}

	if m.Kind == "heartbeat" {
		manual("a heartbeat gets a new ping URL in OpenDuty and starts alerting as soon as it is overdue, so it cannot be created disabled: create it by hand (expected every %s, %s grace) and point the job at the new URL", m.Interval, m.Grace)
		return it
	}
	if m.Kind != "http" && m.Kind != "tcp" {
		it.Status = StatusUnsupported
		kind := m.Kind
		if kind == "" {
			kind = "unknown"
		}
		manual("monitor type %q is not imported yet: only http(s) GET checks and tcp checks are", kind)
		return it
	}
	if strings.TrimSpace(m.Name) == "" || m.ObjectID == "" {
		it.Status = StatusUnsupported
		manual("the source monitor has no name or id")
		return it
	}
	for _, u := range m.Unsupported {
		manual("source feature with no equivalent: %s", u)
	}

	spec := &CheckSpec{Name: m.Name, Kind: m.Kind, Config: map[string]any{}}
	if m.Retries > 0 {
		approx(ApproxRetries)
	}
	switch m.Kind {
	case "http":
		classifyHTTP(m, spec, manual, approx)
	case "tcp":
		host, port, err := net.SplitHostPort(m.Target)
		if err != nil || host == "" || port == "" {
			manual("tcp target %q is not host:port", m.Target)
		} else {
			spec.Target = net.JoinHostPort(host, port)
			if why := publicnet.LiteralProblem(host); why != "" {
				approx(ApproxPrivateTarget)
				_ = why
			}
		}
	}

	// Timing. Never rounded: a value OpenDuty cannot run exactly makes the item manual.
	switch {
	case m.Interval <= 0:
		manual("the source did not give an interval")
	case m.Interval%time.Second != 0:
		manual("interval %s is not a whole number of seconds", m.Interval)
	case int(m.Interval/time.Second) < checks.MinInterval(m.Kind):
		manual("interval %s is shorter than the %d seconds OpenDuty allows", m.Interval, checks.MinInterval(m.Kind))
	case m.Interval > 24*time.Hour:
		manual("interval %s is longer than the 24 hours OpenDuty allows", m.Interval)
	default:
		spec.IntervalSeconds = int(m.Interval / time.Second)
	}
	switch {
	case m.Timeout <= 0:
		// The source gave none. Pick OpenDuty's creation default, say so, and require acceptance.
		approx(ApproxTimeoutDefault)
		if spec.IntervalSeconds > 0 {
			spec.TimeoutSeconds = 10
			if spec.TimeoutSeconds >= spec.IntervalSeconds {
				spec.TimeoutSeconds = spec.IntervalSeconds / 2
			}
		}
	case m.Timeout%time.Second != 0:
		manual("timeout %s is not a whole number of seconds", m.Timeout)
	case m.Timeout < time.Second || m.Timeout > 60*time.Second:
		manual("timeout %s is outside the 1 to 60 seconds OpenDuty allows", m.Timeout)
	case spec.IntervalSeconds > 0 && int(m.Timeout/time.Second) >= spec.IntervalSeconds:
		manual("timeout %s is not shorter than the interval %s", m.Timeout, m.Interval)
	default:
		spec.TimeoutSeconds = int(m.Timeout / time.Second)
	}

	sort.Strings(it.Approximations)
	if len(it.Reasons) > 0 {
		return it
	}
	// Approximations the operator has not accepted keep the item manual, with the codes shown.
	var open []string
	for _, c := range it.Approximations {
		if !opt.Accept[c] {
			open = append(open, c)
		}
	}
	if len(open) > 0 {
		for _, c := range open {
			manual("%s", ApproxText[c])
		}
		return it
	}
	it.Status = StatusCreate
	it.Check = spec
	return it
}

// ApproxText says what each approximation means, in a sentence a plan can show.
var ApproxText = map[string]string{
	ApproxStatus2xx:        "the source treats 200-299 as up; OpenDuty treats 200-399 as up after following redirects (accept " + ApproxStatus2xx + " to import anyway)",
	ApproxPrivateTarget:    "the target is a private or internal address; confirm the agents that will run it can reach it and that it should be checked from there (accept " + ApproxPrivateTarget + ")",
	ApproxTimeoutDefault:   "the source gave no timeout; OpenDuty would use its default (accept " + ApproxTimeoutDefault + " to import anyway)",
	ApproxRetries:          "the source retries a failing check before it reports down; OpenDuty confirms with its own quorum and window instead (accept " + ApproxRetries + ")",
	ApproxRedirectsUnknown: "the source does not say whether it follows redirects; OpenDuty follows them (accept " + ApproxRedirectsUnknown + " to import anyway)",
}

func classifyHTTP(m Monitor, spec *CheckSpec, manual func(string, ...any), approx func(string)) {
	u, err := url.Parse(m.Target)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		manual("target %q is not an http(s) URL", redactURL(m.Target))
		return
	}
	if credentialsInURL(m.Target) {
		manual("the URL carries credentials or a secret query parameter: OpenDuty cannot take them over from an import, recreate the check by hand with secrets set")
	}
	if m.HasAuth {
		manual("the source monitor uses authentication: recreate the check by hand with secrets set")
	}
	if m.HasHeaders {
		manual("the source monitor sends custom headers, which can hold credentials: recreate the check by hand")
	}
	if m.HasBody {
		manual("the source monitor sends a request body: only plain GET checks are imported")
	}
	switch strings.ToUpper(m.Method) {
	case "", "GET":
	default:
		manual("the source monitor uses %s: only GET is imported", strings.ToUpper(m.Method))
	}
	if why := publicnet.LiteralProblem(u.Hostname()); why != "" {
		approx(ApproxPrivateTarget) // acceptable by name: a private target is often exactly what a self-hosted install monitors

	}
	// Strip a credential from the target that would be stored; for a clean URL this is the URL as given.
	spec.Target = m.Target
	if m.IgnoreTLS {
		spec.Config["insecure_skip_verify"] = true
	}
	if m.Redirects != nil && *m.Redirects == 0 {
		spec.Config["follow_redirects"] = false
	} else if m.Redirects == nil {
		approx(ApproxRedirectsUnknown)
	}
	if m.Keyword != "" {
		if m.CaseFold {
			manual("the keyword match ignores case: OpenDuty's keyword match is case-sensitive")
		} else if m.KeywordNot {
			spec.Config["keyword_absent"] = m.Keyword
		} else {
			spec.Config["keyword"] = m.Keyword
		}
	}
	classifyStatuses(m, spec, manual, approx)
}

// classifyStatuses maps the source's accepted status codes. OpenDuty's default is 200-399 after redirects; an
// explicit list of up to 20 codes is exact; anything else is either a named approximation or manual work.
func classifyStatuses(m Monitor, spec *CheckSpec, manual func(string, ...any), approx func(string)) {
	if len(m.Statuses) == 0 {
		manual("the source did not say which status codes count as up")
		return
	}
	norm := mergeRanges(m.Statuses)
	if len(norm) == 1 && norm[0] == (StatusRange{200, 399}) {
		return // exactly OpenDuty's default
	}
	total := 0
	for _, r := range norm {
		if r.From < 100 || r.To > 599 || r.From > r.To {
			manual("status range %d-%d is not valid", r.From, r.To)
			return
		}
		total += r.To - r.From + 1
	}
	if total <= 20 {
		codes := make([]any, 0, total)
		for _, r := range norm {
			for c := r.From; c <= r.To; c++ {
				codes = append(codes, float64(c))
			}
		}
		spec.Config["expect_status"] = codes
		return
	}
	switch {
	case len(norm) == 1 && norm[0] == (StatusRange{200, 299}):
		approx(ApproxStatus2xx)
	case len(norm) == 1 && norm[0] == (StatusRange{200, 399}):
	default:
		manual("accepted status codes %s cannot be expressed exactly (OpenDuty takes 200-399 or a list of at most 20 codes)", rangesText(norm))
	}
}

func mergeRanges(in []StatusRange) []StatusRange {
	rs := append([]StatusRange(nil), in...)
	sort.Slice(rs, func(i, j int) bool { return rs[i].From < rs[j].From })
	var out []StatusRange
	for _, r := range rs {
		if n := len(out); n > 0 && r.From <= out[n-1].To+1 {
			if r.To > out[n-1].To {
				out[n-1].To = r.To
			}
			continue
		}
		out = append(out, r)
	}
	return out
}

func rangesText(rs []StatusRange) string {
	parts := make([]string, len(rs))
	for i, r := range rs {
		if r.From == r.To {
			parts[i] = fmt.Sprint(r.From)
		} else {
			parts[i] = fmt.Sprintf("%d-%d", r.From, r.To)
		}
	}
	return strings.Join(parts, ", ")
}

// ParseStatusRanges reads a list such as "200-299", "301" or "200-299,404" into ranges.
func ParseStatusRanges(items []string) ([]StatusRange, error) {
	var out []StatusRange
	for _, s := range items {
		for _, part := range strings.Split(s, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			a, b, isRange := strings.Cut(part, "-")
			from, err1 := strconv.Atoi(strings.TrimSpace(a))
			to, err2 := from, error(nil)
			if isRange {
				to, err2 = strconv.Atoi(strings.TrimSpace(b))
			}
			if err1 != nil || err2 != nil || from < 100 || to > 599 || from > to {
				return nil, fmt.Errorf("status range %q", part)
			}
			out = append(out, StatusRange{from, to})
		}
	}
	return out, nil
}
