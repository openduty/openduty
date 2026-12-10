package probe

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// MaxBody is the hard limit on bytes read from any response.
const MaxBody = 1 << 20

// runHTTP: config keys method, headers, body, expect_status (list), keyword,
// keyword_absent, body_regex, json_path, json_equals, json_min, json_max,
// expect_headers, max_response_ms, max_ttfb_ms, min_body_bytes, min_kbps,
// follow_redirects (default true),
// insecure_skip_verify.
func runHTTP(ctx context.Context, s Spec) Result {
	method := strings.ToUpper(cfgString(s.Config, "method", "GET"))
	var body io.Reader
	if b := cfgString(s.Config, "body", ""); b != "" {
		body = strings.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.Target, body)
	if err != nil {
		return Result{Error: "bad request: " + err.Error()}
	}
	if h, ok := s.Config["headers"].(map[string]any); ok {
		for k, v := range h {
			if sv, ok := v.(string); ok {
				req.Header.Set(k, sv)
			}
		}
	}
	// Credentials. Basic auth and a bearer token both use Authorization.
	if ba, ok := s.Config["basic_auth"].(map[string]any); ok {
		u, _ := ba["username"].(string)
		p, _ := ba["password"].(string)
		req.SetBasicAuth(u, p)
	} else if bt, ok := s.Config["bearer_token"].(string); ok && bt != "" {
		req.Header.Set("Authorization", "Bearer "+bt)
	}
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", "OpenDuty-Agent/1")
	}
	var gotFirst time.Time
	start := time.Now()
	req = req.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotFirstResponseByte: func() { gotFirst = time.Now() },
	}))
	maxRedirects := 5
	if v, ok := s.Config["follow_redirects"].(bool); ok && !v {
		maxRedirects = 0
	}
	client := &http.Client{
		// Tuned per check: a fresh connection every time (we measure the path, not a pooled
		// connection), no shared state between checks, and the check's own deadline.
		Transport: &http.Transport{
			DialContext:           (&net.Dialer{Timeout: s.Timeout}).DialContext,
			TLSHandshakeTimeout:   s.Timeout,
			ResponseHeaderTimeout: s.Timeout,
			DisableKeepAlives:     true,
			TLSClientConfig:       &tls.Config{InsecureSkipVerify: cfgBool(s.Config, "insecure_skip_verify")},
		},
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) > maxRedirects {
				return http.ErrUseLastResponse
			}
			// Go forwards custom headers across hosts (it only drops Authorization and
			// Cookie). A credential must never follow a redirect to another host.
			if r.URL.Host != via[0].URL.Host {
				r.Header.Del("Authorization")
				if names, ok := s.Config["secret_headers"].([]any); ok {
					for _, n := range names {
						if name, ok := n.(string); ok {
							r.Header.Del(name)
						}
					}
				}
			}
			return nil
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return Result{Error: oneLine(err.Error())}
	}
	defer resp.Body.Close()
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, MaxBody))
	read := int64(len(data))
	// A body-size check may need more than MaxBody: keep counting (not keeping) up to that size.
	minBytes, _ := s.Config["min_body_bytes"].(float64)
	if readErr == nil && minBytes > float64(read) && read == MaxBody {
		n, err := io.Copy(io.Discard, io.LimitReader(resp.Body, int64(minBytes)-read))
		read, readErr = read+n, err
	}
	end := time.Now()
	total := end.Sub(start)
	detail := map[string]any{"status": resp.StatusCode, "bytes": int(read)}
	if !gotFirst.IsZero() {
		detail["ttfb_ms"] = gotFirst.Sub(start).Milliseconds()
	}
	r := Result{LatencyMS: int(total / time.Millisecond), Detail: detail}

	expect := intList(s.Config["expect_status"])
	okStatus := resp.StatusCode >= 200 && resp.StatusCode < 400
	if len(expect) > 0 {
		okStatus = false
		for _, e := range expect {
			if e == resp.StatusCode {
				okStatus = true
			}
		}
	}
	if !okStatus {
		r.Error = fmt.Sprintf("unexpected status %d", resp.StatusCode)
		return r
	}
	// Truncation only fails a check that asked about size or speed; other checks keep judging what they received.
	_, wantRate := s.Config["min_kbps"]
	if (minBytes > 0 || wantRate) && readErr != nil {
		r.Error = fmt.Sprintf("response was cut off after %d bytes: %s", read, oneLine(readErr.Error()))
		return r
	}
	if minBytes > 0 && float64(read) < minBytes {
		r.Error = fmt.Sprintf("response is %d bytes, smaller than the %d byte minimum", read, int64(minBytes))
		return r
	}
	for name, want := range stringMap(s.Config["expect_headers"]) {
		if got := resp.Header.Get(name); !strings.Contains(strings.ToLower(got), strings.ToLower(want)) {
			r.Error = fmt.Sprintf("header %s is %q, expected it to contain %q", http.CanonicalHeaderKey(name), got, want)
			return r
		}
	}
	if kw := cfgString(s.Config, "keyword", ""); kw != "" && !strings.Contains(string(data), kw) {
		r.Error = "keyword not found in response"
		return r
	}
	if kw := cfgString(s.Config, "keyword_absent", ""); kw != "" && strings.Contains(string(data), kw) {
		r.Error = "forbidden keyword present in response"
		return r
	}
	if pat := cfgString(s.Config, "body_regex", ""); pat != "" {
		// Go's regexp is RE2: linear time, so a bad pattern cannot hang the agent.
		re, err := regexp.Compile(pat)
		if err != nil {
			r.Error = "body_regex is not a valid pattern"
			return r
		}
		if !re.Match(data) {
			r.Error = "body does not match body_regex"
			return r
		}
	}
	if p := cfgString(s.Config, "json_path", ""); p != "" {
		var doc any
		if err := json.Unmarshal(data, &doc); err != nil {
			r.Error = "response is not JSON"
			return r
		}
		v, found := jsonPath(doc, p)
		if !found {
			r.Error = "json_path " + p + " not found"
			return r
		}
		if want, has := s.Config["json_equals"]; has && fmt.Sprint(v) != fmt.Sprint(want) {
			r.Error = fmt.Sprintf("json_path %s is %v, expected %v", p, v, want)
			return r
		}
		for _, bound := range []struct {
			key string
			bad func(v, limit float64) bool
			msg string
		}{
			{"json_min", func(v, l float64) bool { return v < l }, "below the minimum"},
			{"json_max", func(v, l float64) bool { return v > l }, "above the maximum"},
		} {
			limit, has := s.Config[bound.key].(float64)
			if !has {
				continue
			}
			n, isNum := v.(float64)
			if !isNum {
				r.Error = fmt.Sprintf("json_path %s is %v, which is not a number", p, v)
				return r
			}
			if bound.bad(n, limit) {
				r.Error = fmt.Sprintf("json_path %s is %v, %s %v", p, v, bound.msg, limit)
				return r
			}
		}
	}
	if max, has := s.Config["max_response_ms"].(float64); has && total > time.Duration(max*float64(time.Millisecond)) {
		r.Error = fmt.Sprintf("response took %dms, slower than the %dms limit", r.LatencyMS, int(max))
		return r
	}
	if max, has := s.Config["max_ttfb_ms"].(float64); has {
		if gotFirst.IsZero() {
			r.Error = "no response byte was received"
			return r
		}
		if ttfb := gotFirst.Sub(start); ttfb > time.Duration(max*float64(time.Millisecond)) {
			r.Error = fmt.Sprintf("first byte took %dms, slower than the %dms limit", ttfb.Milliseconds(), int(max))
			return r
		}
	}
	if min, has := s.Config["min_kbps"].(float64); has {
		from := gotFirst
		if from.IsZero() {
			from = start
		}
		if secs := end.Sub(from).Seconds(); secs > 0 {
			kbps := float64(read) * 8 / 1000 / secs
			detail["kbps"] = int(kbps)
			if kbps < min {
				r.Error = fmt.Sprintf("body transferred at %d kbit/s, slower than the %d kbit/s minimum", int(kbps), int(min))
				return r
			}
		}
	}
	r.OK = true
	return r
}

func stringMap(v any) map[string]string {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	out := map[string]string{}
	for k, x := range m {
		if sv, ok := x.(string); ok {
			out[k] = sv
		}
	}
	return out
}

func cfgBool(c map[string]any, k string) bool { v, _ := c[k].(bool); return v }

func intList(v any) []int {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	var out []int
	for _, x := range arr {
		if f, ok := x.(float64); ok {
			out = append(out, int(f))
		}
	}
	return out
}

func oneLine(s string) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}

// jsonPath resolves a small, explicit subset: $.a.b, $.a[0].b. No filters or
// wildcards: a check assertion should be unambiguous.
func jsonPath(doc any, path string) (any, bool) {
	if !strings.HasPrefix(path, "$") {
		return nil, false
	}
	cur := doc
	rest := path[1:]
	for rest != "" {
		switch {
		case strings.HasPrefix(rest, "."):
			rest = rest[1:]
			end := strings.IndexAny(rest, ".[")
			key := rest
			if end >= 0 {
				key, rest = rest[:end], rest[end:]
			} else {
				rest = ""
			}
			m, ok := cur.(map[string]any)
			if !ok {
				return nil, false
			}
			cur, ok = m[key]
			if !ok {
				return nil, false
			}
		case strings.HasPrefix(rest, "["):
			end := strings.Index(rest, "]")
			if end < 0 {
				return nil, false
			}
			i, err := strconv.Atoi(rest[1:end])
			arr, ok := cur.([]any)
			if err != nil || !ok || i < 0 || i >= len(arr) {
				return nil, false
			}
			cur, rest = arr[i], rest[end+1:]
		default:
			return nil, false
		}
	}
	return cur, true
}
