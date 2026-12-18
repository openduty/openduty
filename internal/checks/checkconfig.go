package checks

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/openduty/openduty/internal/check"
)

// allowedConfig lists the non-secret options each check kind understands. An
// unknown key is rejected rather than silently ignored, so a typo like
// "keywrod" cannot leave a check passing without the assertion you meant.
var allowedConfig = map[string][]string{
	"status_feed":        {"title_contains"},
	"langfuse":           {"metric", "threshold", "window_minutes", "min_spend_usd"},
	"helicone":           {"metric", "threshold", "window_minutes", "min_spend_usd"},
	"llm":                {"model", "prompt", "expect_contains"},
	"cosmos_validator":   {"missed_blocks", "min_signed_percent", "missed_window_limit", "max_age_seconds"},
	"celestia_validator": {"missed_blocks", "min_signed_percent", "missed_window_limit", "max_age_seconds"},
	"celestia_node":      {"max_lag", "max_age_seconds", "min_peers"},
	"external":           {},
	"http":               {"method", "headers", "body", "expect_status", "keyword", "keyword_absent", "body_regex", "json_path", "json_equals", "json_min", "json_max", "expect_headers", "max_response_ms", "max_ttfb_ms", "min_body_bytes", "min_kbps", "follow_redirects", "insecure_skip_verify"},
	"journey":            {"steps", "insecure_skip_verify"},
	"tcp":                {},
	"docker":             {},
	"mqtt":               {"tls", "server_name"},
	"udp":                {"payload", "expect"},
	"tls":                {"server_name", "ca_pem", "insecure_skip_verify", "pin_txt", "resolvers", "warn_days"},
	"dns":                {"record", "resolvers", "baseline"},

	"icmp":     {"count", "max_loss_percent", "max_rtt_ms"},
	"smtp":     {"tls", "starttls", "server_name", "insecure_skip_verify"},
	"grpc":     {"service", "tls", "server_name", "insecure_skip_verify"},
	"postgres": {"require_tls"},
	"redis":    {"tls", "server_name", "insecure_skip_verify"},
	"domain":   {"warn_days", "rdap_base"},
	"host":     {"max_percent", "sample_ms", "max_per_cpu"},
	"libp2p":   {"min_up", "min_peers", "resolvers"},
}

// MaxMinBodyBytes is the largest body a check may insist on (it is read and discarded, not stored).
const MaxMinBodyBytes = 64 << 20

// MinRateBytes is the smallest transfer a transfer-rate limit may be measured over.
const MinRateBytes = 64 << 10

// Kinds lists every check kind, in the order the UI offers them.
var Kinds = []string{"cosmos_validator", "status_feed", "celestia_node", "celestia_validator", "http", "tcp", "docker", "udp", "mqtt", "tls", "dns", "icmp", "smtp", "grpc", "postgres", "redis", "domain", "host", "libp2p", "journey", "langfuse", "helicone", "llm", "external"}

// kindMinProtocol is the agent protocol minor each newer kind first appeared in.
// Kinds not listed predate versioning and any agent core accepts can run them.
var kindMinProtocol = map[string]int{"cosmos_validator": 11, "status_feed": 10, "langfuse": 9, "helicone": 9, "llm": 9, "celestia_validator": 8, "celestia_node": 8, "icmp": 2, "smtp": 2, "grpc": 2, "postgres": 2, "redis": 2, "domain": 2, "host": 2, "libp2p": 3, "journey": 4, "docker": 7, "mqtt": 7, "udp": 7}

// Host targets that older agents do not know. The load targets arrived after protocol 3 and swap and inodes after 4, with
// no bump of their own, so the agent protocol is what tells core whether an agent can read them.
const (
	hostLoadMinProtocol  = 4
	hostSwapMinProtocol  = 5
	hostInodeMinProtocol = 5
)

// HostTargetMinProtocol is the lowest protocol minor that can read a host check's target. An older agent answers
// "unknown host metric" and the check fails.
func HostTargetMinProtocol(target string) int {
	switch metric, _, _ := strings.Cut(target, ":"); {
	case strings.HasPrefix(metric, "load"):
		return hostLoadMinProtocol
	case metric == "swap":
		return hostSwapMinProtocol
	case metric == "inodes":
		return hostInodeMinProtocol
	}
	return MinProtocol("host")
}

// MinProtocolFor is MinProtocol for a particular check: a host check's target can need a newer agent than the kind.
func MinProtocolFor(kind, target string) int {
	if kind == "host" {
		return HostTargetMinProtocol(target)
	}
	return MinProtocol(kind)
}

// MinProtocol is the lowest agent protocol minor that can run a check of kind.
func MinProtocol(kind string) int {
	if n, ok := kindMinProtocol[kind]; ok {
		return n
	}
	return 0
}

// minProtocolSQL is MinProtocol as a SQL expression over check_def c, built from
// the same map so the two cannot drift apart. The kinds are code constants, never
// user input.
var minProtocolSQL = func() string {
	base := MinProtocol("") // what every kind not listed in the map needs
	s := "(CASE c.kind"
	for _, k := range Kinds {
		if n := MinProtocol(k); n != base {
			s += fmt.Sprintf(" WHEN '%s' THEN %d", k, n)
		}
	}
	s += fmt.Sprintf(" ELSE %d END)", base)
	// A host check's target can need more than its kind does.
	return fmt.Sprintf("GREATEST(%s, CASE WHEN c.kind = 'host' AND c.target LIKE 'load%%' THEN %d"+
		" WHEN c.kind = 'host' AND c.target = 'swap' THEN %d WHEN c.kind = 'host' AND c.target LIKE 'inodes:%%' THEN %d ELSE 0 END)",
		s, hostLoadMinProtocol, hostSwapMinProtocol, hostInodeMinProtocol)
}()

// MinInterval is the shortest allowed interval, in seconds. Domain expiry is
// read from a public registry service, so it is limited to hourly.
func MinInterval(kind string) int {
	if kind == "status_feed" {
		return 60
	}
	if kind == "domain" {
		return 3600
	}
	return 10
}

var sensitiveHeader = regexp.MustCompile(`(?i)(auth|token|secret|key|password|cookie|session|credential)`)

// IsSensitiveHeader reports header names that must go in secrets, not config.
func IsSensitiveHeader(name string) bool { return sensitiveHeader.MatchString(name) }

var methods = map[string]bool{"GET": true, "HEAD": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true, "OPTIONS": true}

// ValidateConfig checks the shape and bounds of a check's non-secret config.
func ValidateConfig(kind string, cfg map[string]any) error {
	allowed := map[string]bool{}
	for _, k := range allowedConfig[kind] {
		allowed[k] = true
	}
	for k := range cfg {
		if !allowed[k] {
			return fmt.Errorf("config.%s is not an option for %s checks", k, kind)
		}
	}
	if check.IsAI(kind) {
		return check.AIConfig(kind, cfg)
	}
	str := func(k string, max int) error {
		if v, ok := cfg[k]; ok {
			s, isStr := v.(string)
			if !isStr || len(s) > max {
				return fmt.Errorf("config.%s must be text of at most %d bytes", k, max)
			}
		}
		return nil
	}
	if kind == "status_feed" {
		return str("title_contains", 200)
	}
	boolean := func(k string) error {
		if v, ok := cfg[k]; ok {
			if _, isB := v.(bool); !isB {
				return fmt.Errorf("config.%s must be true or false", k)
			}
		}
		return nil
	}
	for _, f := range []error{str("payload", 1400), str("expect", 4096), str("keyword", 512), str("keyword_absent", 512), str("body_regex", 512), str("json_path", 256), str("body", 8192),
		str("server_name", 253), str("pin_txt", 253), str("ca_pem", 32768), str("record", 16), str("baseline", 4096),
		boolean("follow_redirects"), boolean("insecure_skip_verify"), boolean("tls"), boolean("starttls"), boolean("require_tls"), str("service", 256), str("rdap_base", 512)} {
		if f != nil {
			return f
		}
	}
	if kind == "udp" && (cfg["payload"] == nil || cfg["payload"] == "") {
		return fmt.Errorf("config.payload is required for UDP checks")
	}
	if m, ok := cfg["method"].(string); ok && !methods[strings.ToUpper(m)] {
		return fmt.Errorf("config.method must be one of GET, HEAD, POST, PUT, PATCH, DELETE, OPTIONS")
	}
	if v, ok := cfg["method"]; ok {
		if _, isStr := v.(string); !isStr {
			return fmt.Errorf("config.method must be text")
		}
	}
	if v, ok := cfg["expect_status"]; ok {
		list, isList := v.([]any)
		if !isList || len(list) == 0 || len(list) > 20 {
			return fmt.Errorf("config.expect_status must be a list of 1-20 HTTP status codes")
		}
		for _, x := range list {
			n, isNum := x.(float64)
			if !isNum || n < 100 || n > 599 || n != float64(int(n)) {
				return fmt.Errorf("config.expect_status has %v, which is not an HTTP status code", x)
			}
		}
	}
	if _, ok := cfg["json_equals"]; ok {
		if _, has := cfg["json_path"]; !has {
			return fmt.Errorf("config.json_equals needs config.json_path")
		}
		switch cfg["json_equals"].(type) {
		case string, float64, bool:
		default:
			return fmt.Errorf("config.json_equals must be a string, number or true/false")
		}
	}
	whole := func(k string, lo, hi int) error {
		if v, ok := cfg[k]; ok {
			n, isNum := v.(float64)
			if !isNum || n < float64(lo) || n > float64(hi) || n != float64(int(n)) {
				return fmt.Errorf("config.%s must be a whole number from %d to %d", k, lo, hi)
			}
		}
		return nil
	}
	if v, ok := cfg["max_per_cpu"]; ok {
		n, isNum := v.(float64)
		if !isNum || n < 0.05 || n > 1000 {
			return fmt.Errorf("config.max_per_cpu must be a number from 0.05 to 1000 (load average per logical CPU)")
		}
	}
	for _, f := range []error{whole("min_signed_percent", 1, 100), whole("missed_blocks", 1, 20), whole("missed_window_limit", 1, 1000000), whole("max_lag", 1, 1000000), whole("max_age_seconds", 5, 86400), whole("count", 1, 10), whole("max_loss_percent", 0, 100), whole("max_rtt_ms", 1, 60000), whole("warn_days", 1, 365), whole("max_percent", 1, 100), whole("sample_ms", 200, 5000), whole("min_up", 1, 50), whole("min_peers", 1, 50)} {
		if f != nil {
			return f
		}
	}
	if cfg["tls"] == true && cfg["starttls"] == true {
		return fmt.Errorf("config.tls and config.starttls cannot both be set: tls is for implicit TLS ports, starttls upgrades a plain connection")
	}
	if v, ok := cfg["rdap_base"].(string); ok && v != "" {
		if u, err := url.Parse(v); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("config.rdap_base must be an http(s) URL")
		}
	}
	if v, ok := cfg["body_regex"].(string); ok && v != "" {
		if _, err := regexp.Compile(v); err != nil {
			return fmt.Errorf("config.body_regex is not a valid pattern: %v", err)
		}
	}
	for _, k := range []string{"json_min", "json_max"} {
		if v, ok := cfg[k]; ok {
			if _, isNum := v.(float64); !isNum {
				return fmt.Errorf("config.%s must be a number", k)
			}
			if _, has := cfg["json_path"]; !has {
				return fmt.Errorf("config.%s needs config.json_path", k)
			}
		}
	}
	if v, ok := cfg["max_response_ms"]; ok {
		n, isNum := v.(float64)
		if !isNum || n < 1 || n > 60000 || n != float64(int(n)) {
			return fmt.Errorf("config.max_response_ms must be a whole number of milliseconds from 1 to 60000")
		}
	}
	if v, ok := cfg["max_ttfb_ms"]; ok {
		n, isNum := v.(float64)
		if !isNum || n < 1 || n > 60000 || n != float64(int(n)) {
			return fmt.Errorf("config.max_ttfb_ms must be a whole number of milliseconds from 1 to 60000")
		}
	}
	if v, ok := cfg["min_body_bytes"]; ok {
		n, isNum := v.(float64)
		if !isNum || n < 1 || n > MaxMinBodyBytes || n != float64(int64(n)) {
			return fmt.Errorf("config.min_body_bytes must be a whole number of bytes from 1 to %d", MaxMinBodyBytes)
		}
	}
	if v, ok := cfg["min_kbps"]; ok {
		n, isNum := v.(float64)
		if !isNum || n < 1 || n > 10_000_000 || n != float64(int64(n)) {
			return fmt.Errorf("config.min_kbps must be a whole number of kilobits per second from 1 to 10000000")
		}
		// A rate over a few bytes means nothing: connection setup dominates.
		if mb, has := cfg["min_body_bytes"].(float64); !has || mb < MinRateBytes {
			return fmt.Errorf("config.min_kbps needs config.min_body_bytes of at least %d, so the rate is measured over a real transfer", MinRateBytes)
		}
	}
	if v, ok := cfg["expect_headers"]; ok {
		h, isMap := v.(map[string]any)
		if !isMap || len(h) == 0 || len(h) > 10 {
			return fmt.Errorf("config.expect_headers must be an object of 1-10 header names and the text each must contain")
		}
		for name, val := range h {
			if s, isStr := val.(string); !headerName.MatchString(name) || !isStr || s == "" || len(s) > 512 {
				return fmt.Errorf("config.expect_headers[%q] is invalid", name)
			}
		}
	}
	if kind == "journey" {
		if err := validateJourney(cfg); err != nil {
			return err
		}
	}
	if v, ok := cfg["headers"]; ok {
		h, isMap := v.(map[string]any)
		if !isMap || len(h) > 20 {
			return fmt.Errorf("config.headers must be an object of at most 20 headers")
		}
		for name, val := range h {
			s, isStr := val.(string)
			if !headerName.MatchString(name) || !isStr || len(s) > 2048 || strings.ContainsAny(s, "\r\n") {
				return fmt.Errorf("config.headers[%q] is invalid", name)
			}
			if IsSensitiveHeader(name) {
				return fmt.Errorf("header %q looks like a credential: put it under secrets.headers so it is stored encrypted and never shown", name)
			}
			if http.CanonicalHeaderKey(name) == "Host" {
				return fmt.Errorf("the Host header cannot be set")
			}
		}
	}
	if rs, ok := cfg["resolvers"]; ok {
		list, isList := rs.([]any)
		if !isList || len(list) > 5 {
			return fmt.Errorf("config.resolvers must be a list of at most 5 host:port strings")
		}
		for _, x := range list {
			if s, isStr := x.(string); !isStr || len(s) > 255 {
				return fmt.Errorf("config.resolvers has an invalid entry")
			}
		}
	}
	return nil
}

// Limits for a journey, repeated in the probe because an agent runs whatever it is handed.
const (
	maxJourneySteps = 10
	maxVarNameLen   = 32
)

var journeyVarRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,31}$`)
var journeyTemplateRE = regexp.MustCompile(`\{\{\s*(var|secret)\.([A-Za-z][A-Za-z0-9_]{0,31})\s*\}\}`)

// validateJourney checks config.steps. A step's url is a path on the check's host (or an absolute URL, which the
// probe refuses unless it is the same host). Headers that look like credentials must take their value from a
// secret or an extracted variable so a literal credential is never stored in the readable configuration.
func validateJourney(cfg map[string]any) error {
	raw, ok := cfg["steps"].([]any)
	if !ok || len(raw) == 0 || len(raw) > maxJourneySteps {
		return fmt.Errorf("config.steps must be a list of 1-%d steps", maxJourneySteps)
	}
	extracted := map[string]bool{}
	for i, r := range raw {
		at := fmt.Sprintf("config.steps[%d]", i)
		st, ok := r.(map[string]any)
		if !ok {
			return fmt.Errorf("%s must be an object", at)
		}
		for k := range st {
			switch k {
			case "name", "method", "url", "headers", "body", "expect_status", "keyword", "keyword_absent", "json_path", "json_equals", "extract", "max_ms", "timeout_ms":
			default:
				return fmt.Errorf("%s.%s is not an option for a journey step", at, k)
			}
		}
		for k, max := range map[string]int{"name": 100, "method": 16, "url": 2048, "body": 8192, "keyword": 512, "keyword_absent": 512, "json_path": 256} {
			if v, has := st[k]; has {
				if s, isStr := v.(string); !isStr || len(s) > max {
					return fmt.Errorf("%s.%s must be text of at most %d bytes", at, k, max)
				}
			}
		}
		u, _ := st["url"].(string)
		if u == "" {
			return fmt.Errorf("%s.url is required (a path such as /login, on the check's host)", at)
		}
		if !strings.HasPrefix(u, "/") {
			if p, err := url.Parse(u); err != nil || (p.Scheme != "http" && p.Scheme != "https") || p.Host == "" || p.User != nil {
				return fmt.Errorf("%s.url must be a path starting with / or a full http(s) URL on the same host", at)
			}
		}
		if m, has := st["method"].(string); has && !methods[strings.ToUpper(m)] {
			return fmt.Errorf("%s.method must be one of GET, HEAD, POST, PUT, PATCH, DELETE, OPTIONS", at)
		}
		if v, has := st["expect_status"]; has {
			list, isList := v.([]any)
			if !isList || len(list) == 0 || len(list) > 20 {
				return fmt.Errorf("%s.expect_status must be a list of 1-20 HTTP status codes", at)
			}
			for _, x := range list {
				if n, isNum := x.(float64); !isNum || n < 100 || n > 599 || n != float64(int(n)) {
					return fmt.Errorf("%s.expect_status has %v, which is not an HTTP status code", at, x)
				}
			}
		}
		if _, has := st["json_equals"]; has {
			if _, hp := st["json_path"]; !hp {
				return fmt.Errorf("%s.json_equals needs json_path", at)
			}
			switch st["json_equals"].(type) {
			case string, float64, bool:
			default:
				return fmt.Errorf("%s.json_equals must be a string, number or true/false", at)
			}
		}
		for _, k := range []string{"max_ms", "timeout_ms"} {
			if v, has := st[k]; has {
				if n, isNum := v.(float64); !isNum || n < 1 || n > 60000 || n != float64(int(n)) {
					return fmt.Errorf("%s.%s must be a whole number of milliseconds from 1 to 60000", at, k)
				}
			}
		}
		// Templates may only name variables an earlier step extracts (or a secret, which is checked when saved
		// credentials are provided and again at run time).
		check := func(where, text string) error {
			for _, m := range journeyTemplateRE.FindAllStringSubmatch(text, -1) {
				if m[1] == "var" && !extracted[m[2]] {
					return fmt.Errorf("%s uses {{var.%s}}, which no earlier step extracts", where, m[2])
				}
			}
			return nil
		}
		if err := check(at+".url", u); err != nil {
			return err
		}
		if b, _ := st["body"].(string); b != "" {
			if err := check(at+".body", b); err != nil {
				return err
			}
		}
		if v, has := st["headers"]; has {
			h, isMap := v.(map[string]any)
			if !isMap || len(h) > 20 {
				return fmt.Errorf("%s.headers must be an object of at most 20 headers", at)
			}
			for name, val := range h {
				s, isStr := val.(string)
				if !headerName.MatchString(name) || !isStr || len(s) > 2048 || strings.ContainsAny(s, "\r\n") {
					return fmt.Errorf("%s.headers[%q] is invalid", at, name)
				}
				if http.CanonicalHeaderKey(name) == "Host" {
					return fmt.Errorf("the Host header cannot be set")
				}
				if IsSensitiveHeader(name) && !journeyTemplateRE.MatchString(s) {
					return fmt.Errorf("%s.headers[%q] looks like a credential: take its value from a secret ({{secret.name}}) or an extracted value ({{var.name}}), not a literal", at, name)
				}
				if err := check(fmt.Sprintf("%s.headers[%q]", at, name), s); err != nil {
					return err
				}
			}
		}
		if v, has := st["extract"]; has {
			ex, isMap := v.(map[string]any)
			if !isMap || len(ex) == 0 || len(ex) > 10 {
				return fmt.Errorf("%s.extract must be an object of 1-10 variables", at)
			}
			for name, srcv := range ex {
				src, isStr := srcv.(string)
				kind, arg, _ := strings.Cut(src, ":")
				if !journeyVarRE.MatchString(name) || !isStr || (kind != "json" && kind != "header") || arg == "" || len(arg) > 256 {
					return fmt.Errorf(`%s.extract[%q] must be like "json:$.token" or "header:X-Session"`, at, name)
				}
				if kind == "header" && !headerName.MatchString(arg) {
					return fmt.Errorf("%s.extract[%q] names an invalid header", at, name)
				}
			}
			// A step's own extractions are available to later steps only.
			for name := range ex {
				extracted[name] = true
			}
		}
	}
	return nil
}
