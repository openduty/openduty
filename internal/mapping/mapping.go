// Package mapping turns an arbitrary JSON alert payload into an OpenDuty alert
// using a small declarative config, so a new alert source needs no code.
//
// Paths are a deliberately tiny JSONPath subset: $ (whole body), .key, ['key'],
// and [index]. No filters, wildcards or scripts: a mapping is data, and
// evaluating one cannot loop, allocate unboundedly or run anything.
package mapping

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const (
	maxPathLen = 256
	maxTplLen  = 1024
	maxValue   = 1024 // truncation of any single extracted string
)

// Config is stored per mapping.
type Config struct {
	// Summary is the incident title: a path ("$.alert.name") or a template
	// ("{{$.alert.name}} on {{$.host}}"). Required.
	Summary string `json:"summary"`
	// DedupKey groups repeats and lets a later "resolved" payload find its incident.
	// Strongly recommended: without it every payload opens a new incident.
	DedupKey string `json:"dedup_key"`
	// Severity is a path or template. SeverityMap translates the source's values
	// into critical|error|warning|info (matched case-insensitively). Unmapped
	// values use SeverityDefault, or "error".
	Severity        string            `json:"severity"`
	SeverityMap     map[string]string `json:"severity_map"`
	SeverityDefault string            `json:"severity_default"`
	// Action: a path whose value, if one of ResolveWhen (case-insensitive), resolves.
	Action      string   `json:"action"`
	ResolveWhen []string `json:"resolve_when"`
	// IgnoreWhen drops payloads whose Action value is one of these (e.g. "test", "ping").
	IgnoreWhen []string `json:"ignore_when"`
}

// Alert is the result of applying a Config.
type Alert struct {
	Action   string // trigger | resolve
	Summary  string
	DedupKey string
	Severity string
	Ignored  bool
}

var validSeverity = map[string]bool{"critical": true, "error": true, "warning": true, "info": true}

// Validate reports a problem with the config itself, before any payload is seen.
func (c Config) Validate() error {
	if strings.TrimSpace(c.Summary) == "" {
		return errors.New("summary is required")
	}
	for name, v := range map[string]string{"summary": c.Summary, "dedup_key": c.DedupKey, "severity": c.Severity, "action": c.Action} {
		if v == "" {
			continue
		}
		if len(v) > maxTplLen {
			return fmt.Errorf("%s is too long", name)
		}
		if err := checkTemplate(v); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	for from, to := range c.SeverityMap {
		if !validSeverity[strings.ToLower(to)] {
			return fmt.Errorf("severity_map[%q]: %q is not critical, error, warning or info", from, to)
		}
	}
	if c.SeverityDefault != "" && !validSeverity[strings.ToLower(c.SeverityDefault)] {
		return errors.New("severity_default must be critical, error, warning or info")
	}
	if len(c.ResolveWhen) > 0 && c.Action == "" {
		return errors.New("resolve_when needs action")
	}
	if len(c.IgnoreWhen) > 0 && c.Action == "" {
		return errors.New("ignore_when needs action")
	}
	if len(c.SeverityMap) > 64 || len(c.ResolveWhen) > 64 || len(c.IgnoreWhen) > 64 {
		return errors.New("too many entries")
	}
	return nil
}

// Apply evaluates the config against one payload.
func (c Config) Apply(body []byte) (Alert, error) {
	var doc any
	if err := json.Unmarshal(body, &doc); err != nil {
		return Alert{}, errors.New("payload is not valid JSON")
	}
	var a Alert
	a.Action = "trigger"
	if c.Action != "" {
		v := strings.ToLower(render(c.Action, doc))
		if in(c.IgnoreWhen, v) {
			a.Ignored = true
			return a, nil
		}
		if in(c.ResolveWhen, v) {
			a.Action = "resolve"
		}
	}
	a.DedupKey = render(c.DedupKey, doc)
	if a.Action == "resolve" && a.DedupKey == "" {
		return a, errors.New("resolve payload has no dedup key: check the dedup_key path")
	}
	if a.Action == "trigger" {
		a.Summary = render(c.Summary, doc)
		if strings.TrimSpace(a.Summary) == "" {
			return a, errors.New("summary is empty for this payload: check the summary path")
		}
	}
	a.Severity = c.severity(doc)
	return a, nil
}

func (c Config) severity(doc any) string {
	def := strings.ToLower(c.SeverityDefault)
	if def == "" {
		def = "error"
	}
	if c.Severity == "" {
		return def
	}
	raw := strings.ToLower(strings.TrimSpace(render(c.Severity, doc)))
	for from, to := range c.SeverityMap {
		if strings.ToLower(from) == raw {
			return strings.ToLower(to)
		}
	}
	if validSeverity[raw] {
		return raw
	}
	return def
}

func in(list []string, v string) bool {
	for _, x := range list {
		if strings.ToLower(x) == v {
			return true
		}
	}
	return false
}

// render evaluates a bare path or a template with {{path}} holes.
func render(tpl string, doc any) string {
	if tpl == "" {
		return ""
	}
	if !strings.Contains(tpl, "{{") {
		if strings.HasPrefix(tpl, "$") {
			return trunc(stringify(lookup(tpl, doc)))
		}
		return trunc(tpl) // a literal
	}
	var out strings.Builder
	found := false
	for {
		i := strings.Index(tpl, "{{")
		if i < 0 {
			out.WriteString(tpl)
			break
		}
		j := strings.Index(tpl[i:], "}}")
		if j < 0 {
			out.WriteString(tpl)
			break
		}
		out.WriteString(tpl[:i])
		v := stringify(lookup(strings.TrimSpace(tpl[i+2:i+j]), doc))
		found = found || v != ""
		out.WriteString(v)
		tpl = tpl[i+j+2:]
	}
	// A template whose every field is missing would render as stray words like
	// " is ": treat it as empty so the caller reports the bad mapping instead.
	if !found {
		return ""
	}
	return trunc(out.String())
}

func checkTemplate(tpl string) error {
	if !strings.Contains(tpl, "{{") {
		if strings.HasPrefix(tpl, "$") {
			_, err := parsePath(tpl)
			return err
		}
		return nil
	}
	rest := tpl
	for {
		i := strings.Index(rest, "{{")
		if i < 0 {
			return nil
		}
		j := strings.Index(rest[i:], "}}")
		if j < 0 {
			return errors.New("unclosed {{")
		}
		if _, err := parsePath(strings.TrimSpace(rest[i+2 : i+j])); err != nil {
			return err
		}
		rest = rest[i+j+2:]
	}
}

func trunc(s string) string {
	if len(s) > maxValue {
		return s[:maxValue]
	}
	return s
}

func stringify(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	default:
		b, _ := json.Marshal(x)
		return string(b)
	}
}

type step struct {
	key   string
	index int
	isIdx bool
}

func parsePath(p string) ([]step, error) {
	if len(p) > maxPathLen {
		return nil, errors.New("path too long")
	}
	if !strings.HasPrefix(p, "$") {
		return nil, fmt.Errorf("path %q must start with $", p)
	}
	var out []step
	s := p[1:]
	for s != "" {
		switch s[0] {
		case '.':
			s = s[1:]
			n := strings.IndexAny(s, ".[")
			if n < 0 {
				n = len(s)
			}
			if n == 0 {
				return nil, fmt.Errorf("path %q has an empty key", p)
			}
			out = append(out, step{key: s[:n]})
			s = s[n:]
		case '[':
			end := strings.IndexByte(s, ']')
			if end < 0 {
				return nil, fmt.Errorf("path %q has an unclosed [", p)
			}
			inner := s[1:end]
			s = s[end+1:]
			switch {
			case len(inner) >= 2 && (inner[0] == '\'' || inner[0] == '"') && inner[len(inner)-1] == inner[0]:
				out = append(out, step{key: inner[1 : len(inner)-1]})
			default:
				n, err := strconv.Atoi(inner)
				if err != nil || n < 0 {
					return nil, fmt.Errorf("path %q: %q is not an index or quoted key (filters and wildcards are not supported)", p, inner)
				}
				out = append(out, step{index: n, isIdx: true})
			}
		default:
			return nil, fmt.Errorf("path %q: unexpected %q", p, string(s[0]))
		}
	}
	return out, nil
}

// lookup returns nil for anything missing: a payload that lacks a field is not an error.
func lookup(path string, doc any) any {
	steps, err := parsePath(path)
	if err != nil {
		return nil
	}
	cur := doc
	for _, st := range steps {
		switch x := cur.(type) {
		case map[string]any:
			if st.isIdx {
				return nil
			}
			cur = x[st.key]
		case []any:
			if !st.isIdx || st.index >= len(x) {
				return nil
			}
			cur = x[st.index]
		default:
			return nil
		}
	}
	return cur
}

// ValidatePath reports whether p is a path this package can evaluate, so other
// packages that accept paths (alert rules) share one definition of "a valid path".
func ValidatePath(p string) error {
	_, err := parsePath(p)
	return err
}

// Extract returns the value at path as text and whether it was present and not
// null. Anything missing is simply absent, never an error.
func Extract(path string, doc any) (string, bool) {
	v := lookup(path, doc)
	if v == nil {
		return "", false
	}
	return trunc(stringify(v)), true
}
