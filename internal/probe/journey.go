package probe

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// A journey is an ordered list of HTTP steps against one host, run with one cookie jar, so a login in step 1 is
// still in effect in step 2. A step can pull a value out of its response (a JSON field or a header) and later
// steps can use it as {{var.name}}. Stored secrets are available as {{secret.name}}.
//
// Nothing a step extracted and no secret is ever put in a result: error text and the per-step detail carry the
// step's name, status and timing only, and every known secret or extracted value is scrubbed from what is left as
// a second line of defence (an upstream error that echoes a request URL, say).

// MaxJourneySteps and the other limits are enforced when a check is saved and again here, because an agent
// runs whatever it is handed.
const (
	MaxJourneySteps = 10
	MaxVarBytes     = 4096
)

var templateRE = regexp.MustCompile(`\{\{\s*(var|secret)\.([A-Za-z][A-Za-z0-9_]{0,31})\s*\}\}`)

type journeyState struct {
	vars    map[string]string // extracted by earlier steps
	secrets map[string]string
}

// scrub hides every secret and extracted value in s.
func (j *journeyState) scrub(s string) string {
	for _, m := range []map[string]string{j.secrets, j.vars} {
		for _, v := range m {
			if len(v) >= 3 {
				s = strings.ReplaceAll(s, v, "***")
			}
		}
	}
	return s
}

// expand fills in {{var.x}} and {{secret.x}}. escape turns the value into something safe at that spot.
func (j *journeyState) expand(in string, escape func(string) string) (string, error) {
	var missing string
	out := templateRE.ReplaceAllStringFunc(in, func(m string) string {
		g := templateRE.FindStringSubmatch(m)
		src := j.vars
		if g[1] == "secret" {
			src = j.secrets
		}
		v, ok := src[g[2]]
		if !ok {
			if missing == "" {
				missing = g[1] + "." + g[2]
			}
			return ""
		}
		return escape(v)
	})
	if missing != "" {
		return "", fmt.Errorf("%s is not set", missing)
	}
	return out, nil
}

func jsonEscape(v string) string {
	b, _ := json.Marshal(v)
	return string(b[1 : len(b)-1])
}

func ident(v string) string { return v }

type journeyStep struct {
	name, method, rawURL, body string
	headers                    map[string]string
	expect                     []int
	keyword, keywordAbsent     string
	jsonPath                   string
	jsonEquals                 any
	hasJSONEquals              bool
	extract                    map[string]string // variable -> "json:$.path" | "header:Name"
	maxMS, timeoutMS           int
}

func parseSteps(cfg map[string]any) ([]journeyStep, error) {
	raw, ok := cfg["steps"].([]any)
	if !ok || len(raw) == 0 {
		return nil, fmt.Errorf("a journey needs at least one step")
	}
	if len(raw) > MaxJourneySteps {
		return nil, fmt.Errorf("a journey has at most %d steps", MaxJourneySteps)
	}
	var out []journeyStep
	for i, r := range raw {
		m, ok := r.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("step %d is not an object", i+1)
		}
		st := journeyStep{name: cfgString(m, "name", fmt.Sprintf("step %d", i+1)), method: strings.ToUpper(cfgString(m, "method", "GET")),
			rawURL: cfgString(m, "url", ""), body: cfgString(m, "body", ""), keyword: cfgString(m, "keyword", ""),
			keywordAbsent: cfgString(m, "keyword_absent", ""), jsonPath: cfgString(m, "json_path", ""),
			expect: intList(m["expect_status"]), headers: stringMap(m["headers"]), extract: stringMap(m["extract"]),
			maxMS: cfgInt(m, "max_ms", 0), timeoutMS: cfgInt(m, "timeout_ms", 0)}
		st.jsonEquals, st.hasJSONEquals = m["json_equals"]
		out = append(out, st)
	}
	return out, nil
}

func runJourney(ctx context.Context, s Spec) Result {
	steps, err := parseSteps(s.Config)
	if err != nil {
		return Result{Error: err.Error()}
	}
	base, err := url.Parse(s.Target)
	if err != nil || base.Host == "" || (base.Scheme != "http" && base.Scheme != "https") {
		return Result{Error: "the journey's target must be an http(s) URL"}
	}
	jar, _ := cookiejar.New(nil)
	client := &http.Client{
		Jar: jar,
		Transport: &http.Transport{
			DialContext:           dialerWithTimeout(s).DialContext,
			TLSHandshakeTimeout:   s.Timeout,
			ResponseHeaderTimeout: s.Timeout,
			DisableKeepAlives:     true,
			TLSClientConfig:       &tls.Config{InsecureSkipVerify: cfgBool(s.Config, "insecure_skip_verify")},
		},
		// Credentials and cookies stay on the one host: a redirect elsewhere is not followed, and the step then
		// fails on its status, so a journey cannot be steered into sending a session somewhere else.
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) > 5 || r.URL.Host != base.Host {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}
	defer client.CloseIdleConnections()
	j := &journeyState{vars: map[string]string{}, secrets: map[string]string{}}
	if sv, ok := s.Config["secret_vars"].(map[string]any); ok {
		for k, v := range sv {
			if str, ok := v.(string); ok {
				j.secrets[k] = str
			}
		}
	}
	start := time.Now()
	var details []map[string]any
	for i, st := range steps {
		d := map[string]any{"name": st.name}
		details = append(details, d)
		status, ms, err := j.runStep(ctx, client, base, st)
		d["ms"] = ms
		if status != 0 {
			d["status"] = status
		}
		if err != nil {
			msg := j.scrub(oneLine(err.Error()))
			d["ok"], d["error"] = false, msg
			return Result{LatencyMS: int(time.Since(start) / time.Millisecond), Error: fmt.Sprintf("step %d (%s): %s", i+1, j.scrub(st.name), msg),
				Detail: map[string]any{"steps": details, "failed_step": i + 1}}
		}
		d["ok"] = true
	}
	return Result{OK: true, LatencyMS: int(time.Since(start) / time.Millisecond), Detail: map[string]any{"steps": details}}
}

// runStep returns the status and how long it took. An error never contains an extracted or secret value
// (and is scrubbed again by the caller).
func (j *journeyState) runStep(ctx context.Context, client *http.Client, base *url.URL, st journeyStep) (int, int, error) {
	t0 := time.Now()
	ms := func() int { return int(time.Since(t0) / time.Millisecond) }
	target := st.rawURL
	if strings.HasPrefix(target, "/") {
		target = base.Scheme + "://" + base.Host + target
	}
	target, err := j.expand(target, url.QueryEscape)
	if err != nil {
		return 0, ms(), fmt.Errorf("variable %v", err)
	}
	u, err := url.Parse(target)
	if err != nil || u.Host != base.Host || (u.Scheme != "http" && u.Scheme != "https") {
		return 0, ms(), fmt.Errorf("the step's url must be a path on %s", base.Host)
	}
	var body io.Reader
	if st.body != "" {
		esc := ident
		if t := strings.TrimSpace(st.body); strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[") {
			esc = jsonEscape
		}
		b, err := j.expand(st.body, esc)
		if err != nil {
			return 0, ms(), fmt.Errorf("variable %v", err)
		}
		body = strings.NewReader(b)
	}
	sctx := ctx
	if st.timeoutMS > 0 {
		var cancel context.CancelFunc
		sctx, cancel = context.WithTimeout(ctx, time.Duration(st.timeoutMS)*time.Millisecond)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(sctx, st.method, u.String(), body)
	if err != nil {
		return 0, ms(), fmt.Errorf("bad request")
	}
	for k, v := range st.headers {
		val, err := j.expand(v, ident)
		if err != nil {
			return 0, ms(), fmt.Errorf("variable %v", err)
		}
		if strings.ContainsAny(val, "\r\n") {
			return 0, ms(), fmt.Errorf("header %s has a line break in its value", k)
		}
		req.Header.Set(k, val)
	}
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", "OpenDuty-Agent/1")
	}
	resp, err := client.Do(req)
	if err != nil {
		if sctx.Err() == context.DeadlineExceeded {
			return 0, ms(), fmt.Errorf("timed out")
		}
		return 0, ms(), fmt.Errorf("request failed: %s", oneLine(urlErrorText(err)))
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, MaxBody))
	elapsed := ms()
	if sctx.Err() == context.DeadlineExceeded {
		return resp.StatusCode, elapsed, fmt.Errorf("timed out")
	}

	okStatus := resp.StatusCode >= 200 && resp.StatusCode < 400
	if len(st.expect) > 0 {
		okStatus = false
		for _, e := range st.expect {
			okStatus = okStatus || e == resp.StatusCode
		}
	}
	if !okStatus {
		return resp.StatusCode, elapsed, fmt.Errorf("unexpected status %d", resp.StatusCode)
	}
	if st.keyword != "" && !strings.Contains(string(data), st.keyword) {
		return resp.StatusCode, elapsed, fmt.Errorf("keyword not found in response")
	}
	if st.keywordAbsent != "" && strings.Contains(string(data), st.keywordAbsent) {
		return resp.StatusCode, elapsed, fmt.Errorf("forbidden keyword present in response")
	}
	var doc any
	var docErr error
	parsed := false
	parse := func() (any, error) {
		if !parsed {
			docErr = json.Unmarshal(data, &doc)
			parsed = true
		}
		return doc, docErr
	}
	if st.jsonPath != "" {
		d, err := parse()
		if err != nil {
			return resp.StatusCode, elapsed, fmt.Errorf("response is not JSON")
		}
		v, found := jsonPath(d, st.jsonPath)
		if !found {
			return resp.StatusCode, elapsed, fmt.Errorf("json_path %s not found", st.jsonPath)
		}
		// The actual value is not reported: it may be a token.
		if st.hasJSONEquals && fmt.Sprint(v) != fmt.Sprint(st.jsonEquals) {
			return resp.StatusCode, elapsed, fmt.Errorf("json_path %s is not the expected value", st.jsonPath)
		}
	}
	for name, src := range st.extract {
		kind, arg, _ := strings.Cut(src, ":")
		var val string
		switch kind {
		case "json":
			d, err := parse()
			if err != nil {
				return resp.StatusCode, elapsed, fmt.Errorf("cannot extract %s: response is not JSON", name)
			}
			v, found := jsonPath(d, arg)
			if !found {
				return resp.StatusCode, elapsed, fmt.Errorf("cannot extract %s: json_path %s not found", name, arg)
			}
			switch v.(type) {
			case string, float64, bool:
				val = fmt.Sprint(v)
			default:
				return resp.StatusCode, elapsed, fmt.Errorf("cannot extract %s: json_path %s is not a single value", name, arg)
			}
		case "header":
			if val = resp.Header.Get(arg); val == "" {
				return resp.StatusCode, elapsed, fmt.Errorf("cannot extract %s: header %s is missing", name, arg)
			}
		default:
			return resp.StatusCode, elapsed, fmt.Errorf("cannot extract %s: unknown source", name)
		}
		if len(val) > MaxVarBytes || strings.ContainsAny(val, "\r\n") {
			return resp.StatusCode, elapsed, fmt.Errorf("cannot extract %s: value is too long or has a line break", name)
		}
		j.vars[name] = val
	}
	if st.maxMS > 0 && elapsed > st.maxMS {
		return resp.StatusCode, elapsed, fmt.Errorf("took %dms, slower than the %dms limit", elapsed, st.maxMS)
	}
	return resp.StatusCode, elapsed, nil
}

// urlErrorText drops the request URL from a transport error: it can carry a substituted secret in its query.
func urlErrorText(err error) string {
	if ue, ok := err.(*url.Error); ok {
		return ue.Err.Error()
	}
	return err.Error()
}
