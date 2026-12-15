package importer

// Adapters for two hosted monitoring services, UptimeRobot and Better Stack. Each has two halves: a parser that
// turns one API response into monitors (so a saved response can be imported offline) and a collector that reads
// every page with a least-privilege read-only token.
//
// The collectors only ever read. The token comes from the caller (the command reads it from the environment, never
// from an argument), is sent only to the service's own host, and is never part of an error message, a log line or
// the Source they return.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Errors a collector reports. Each says how to fix the situation and none contains the token.
var (
	ErrPermission  = errors.New("the source refused the token: check that it is valid and that it can read monitors")
	ErrRateLimited = errors.New("the source is rate limiting this token: wait and run again")
)

const (
	maxPage  = 8 << 20
	maxPages = 200
)

// Doer is the part of http.Client the collectors use.
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

func readPage(resp *http.Response) ([]byte, error) {
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxPage+1))
	if err != nil {
		return nil, fmt.Errorf("the read was interrupted: %w", scrub(err))
	}
	if len(b) > maxPage {
		return nil, errors.New("a page is larger than the 8 MiB limit")
	}
	return b, nil
}

// scrub removes a URL from a transport error: it can hold a query string, and a token must not end up in a message.
func scrub(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return fmt.Errorf("%s: %w", ue.Op, ue.Err)
	}
	return err
}

func statusError(code int) error {
	switch {
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return ErrPermission
	case code == http.StatusTooManyRequests:
		return ErrRateLimited
	}
	return fmt.Errorf("the source answered HTTP %d", code)
}

// ---- UptimeRobot (API v2) ----

// UptimeRobotBase is the API address. Tests replace it with a local server.
var UptimeRobotBase = "https://api.uptimerobot.com/v2/getMonitors"

// CollectUptimeRobot reads every monitor, 50 at a time. The key goes in the request body, as the API expects, and
// is never put in an address. If a page cannot be read, the monitors read so far are returned with Complete false
// next to the error, so the operator can see what was missed and apply stays blocked.
func CollectUptimeRobot(ctx context.Context, c Doer, apiKey, instance string) (*Source, error) {
	src := &Source{Provider: ProviderUptimeRobot, Instance: instance}
	offset, total := 0, -1
	for page := 0; total < 0 || offset < total; page++ {
		if page >= maxPages {
			return src, errors.New("more than 200 pages: stopping")
		}
		form := url.Values{"api_key": {apiKey}, "format": {"json"}, "offset": {strconv.Itoa(offset)}, "limit": {"50"},
			"logs": {"0"}, "response_times": {"0"}, "alert_contacts": {"0"}, "custom_http_headers": {"1"}, "custom_http_statuses": {"1"}}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, UptimeRobotBase, strings.NewReader(form.Encode()))
		if err != nil {
			return src, err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Cache-Control", "no-cache")
		resp, err := c.Do(req)
		if err != nil {
			return src, fmt.Errorf("uptimerobot: %w", scrub(err))
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return src, fmt.Errorf("uptimerobot: %w", statusError(resp.StatusCode))
		}
		body, err := readPage(resp)
		if err != nil {
			return src, fmt.Errorf("uptimerobot: %w", err)
		}
		got, n, err := parseUptimeRobotPage(body, instance)
		if err != nil {
			return src, err
		}
		src.Monitors = append(src.Monitors, got...)
		if total < 0 {
			total = n
		}
		if len(got) == 0 && offset < total {
			return src, errors.New("uptimerobot: a page came back empty before all monitors were read")
		}
		offset += len(got) // the server may return fewer than the limit; never skip or repeat a monitor
	}
	src.Complete = len(src.Monitors) == total
	if !src.Complete {
		return src, fmt.Errorf("uptimerobot: read %d of %d monitors", len(src.Monitors), total)
	}
	return src, nil
}

// ParseUptimeRobot reads one saved getMonitors response. It is complete only if it holds every monitor the
// response says exist.
func ParseUptimeRobot(data []byte, instance string) (*Source, error) {
	if strings.TrimSpace(instance) == "" {
		return nil, errors.New("uptimerobot: name the account this came from, so ids from two accounts cannot be mixed up")
	}
	mons, total, err := parseUptimeRobotPage(data, instance)
	if err != nil {
		return nil, err
	}
	return &Source{Provider: ProviderUptimeRobot, Instance: instance, Monitors: mons, Expected: total, Complete: len(mons) == total,
		pages: []page{{family: "monitors"}}}, nil
}

func parseUptimeRobotPage(data []byte, instance string) ([]Monitor, int, error) {
	var doc struct {
		Stat       string `json:"stat"`
		Pagination struct {
			Total int `json:"total"`
		} `json:"pagination"`
		Error *struct {
			Type string `json:"type"`
		} `json:"error"` // the message and passed_value are never read: they can echo the key
		Monitors []urMonitor `json:"monitors"`
	}
	if err := json.NewDecoder(bytes.NewReader(data)).Decode(&doc); err != nil {
		return nil, 0, fmt.Errorf("uptimerobot: the response is not JSON: %w", err)
	}
	if doc.Stat != "ok" {
		kind := "unknown"
		if doc.Error != nil {
			kind = doc.Error.Type
		}
		if kind == "invalid_parameter" || kind == "not_authorized" || kind == "api_key_not_found" {
			return nil, 0, fmt.Errorf("uptimerobot: %w", ErrPermission)
		}
		if kind == "rate_limit" {
			return nil, 0, fmt.Errorf("uptimerobot: %w", ErrRateLimited)
		}
		return nil, 0, fmt.Errorf("uptimerobot: the API reported an error (%s)", kind)
	}
	out := make([]Monitor, 0, len(doc.Monitors))
	for _, r := range doc.Monitors {
		out = append(out, r.monitor(instance))
	}
	return out, doc.Pagination.Total, nil
}

type urMonitor struct {
	ID           json.Number     `json:"id"`
	Name         string          `json:"friendly_name"`
	URL          string          `json:"url"`
	Type         int             `json:"type"`
	SubType      json.RawMessage `json:"sub_type"`
	Port         json.RawMessage `json:"port"`
	KeywordType  json.Number     `json:"keyword_type"`
	KeywordCase  json.Number     `json:"keyword_case_type"`
	KeywordValue string          `json:"keyword_value"`
	Interval     json.Number     `json:"interval"`
	Timeout      json.Number     `json:"timeout"`
	Status       json.Number     `json:"status"`
	Method       json.Number     `json:"http_method"`
	Username     string          `json:"http_username"`
	AuthType     json.Number     `json:"http_auth_type"`
	PostValue    json.RawMessage `json:"post_value"`
	Headers      json.RawMessage `json:"custom_http_headers"`
	Statuses     json.RawMessage `json:"custom_http_statuses"`
}

func (r urMonitor) monitor(instance string) Monitor {
	m := Monitor{Provider: ProviderUptimeRobot, Instance: instance, ObjectID: r.ID.String(), Name: strings.TrimSpace(r.Name)}
	if n, err := r.Interval.Int64(); err == nil {
		m.Interval = time.Duration(n) * time.Second
	}
	if n, err := r.Timeout.Int64(); err == nil && n > 0 {
		m.Timeout = time.Duration(n) * time.Second
	}
	// 0 paused, 1 not checked yet, 2 up, 8 seems down, 9 down.
	st, _ := r.Status.Int64()
	m.Paused = st == 0
	m.SourceStatus = map[int64]string{0: "paused", 1: "not checked", 2: "up", 8: "seems down", 9: "down"}[st]
	switch r.Type {
	case 1, 2: // HTTP(s) and keyword
		m.Kind, m.Target = "http", r.URL
		// UptimeRobot calls 2xx and 3xx up. Whether it follows a redirect first is not in the response.
		m.Statuses = []StatusRange{{200, 399}}
		if r.Type == 2 {
			m.Keyword = r.KeywordValue
			m.KeywordNot = r.KeywordType.String() == "2"
			m.CaseFold = r.KeywordCase.String() == "1"
		}
		if name, ok := map[string]string{"1": "HEAD", "2": "GET", "3": "POST", "4": "PUT", "5": "PATCH", "6": "DELETE", "7": "OPTIONS"}[r.Method.String()]; ok {
			m.Method = name
		} else if r.Method.String() != "" && r.Method.String() != "0" {
			m.Method = "method " + r.Method.String() // not GET, so the item is manual and says so
		}
		m.HasAuth = r.Username != ""
		m.HasBody = present(r.PostValue)
		m.HasHeaders = present(r.Headers)
		if present(r.Statuses) {
			m.Unsupported = append(m.Unsupported, "custom status code rules")
		}
	case 4: // port
		m.Kind = "tcp"
		sub := strings.Trim(string(r.SubType), `"`)
		port := strings.Trim(string(r.Port), `"`)
		host := r.URL
		if sub != "99" && sub != "" { // a well-known service type (HTTP, FTP, SMTP, ...): a plain tcp connect is not the same check
			m.Unsupported = append(m.Unsupported, "a service-specific port check (not a plain tcp connect)")
		}
		if host != "" && port != "" {
			m.Target = host + ":" + port
		}
	case 5:
		m.Kind = "heartbeat"
		m.Grace = 0
	case 3:
		m.Kind = "ping"
	default:
		m.Kind = fmt.Sprintf("type-%d", r.Type)
	}
	return m
}

// ---- Better Stack (Uptime API v2) ----

// BetterStackBase is the API origin. Tests replace it with a local server.
var BetterStackBase = "https://uptime.betterstack.com"

// CollectBetterStack reads every monitor and heartbeat, following the service's own next links. The token is sent
// only to the origin it was given for: a next link to another host stops the read rather than carry the token
// there.
func CollectBetterStack(ctx context.Context, c Doer, token, instance string) (*Source, error) {
	src := &Source{Provider: ProviderBetterStack, Instance: instance}
	base, err := url.Parse(BetterStackBase)
	if err != nil {
		return src, err
	}
	for _, path := range []string{"/api/v2/monitors", "/api/v2/heartbeats"} {
		next := base.String() + path + "?per_page=50"
		for page := 0; next != ""; page++ {
			if page >= maxPages {
				return src, errors.New("betterstack: more than 200 pages: stopping")
			}
			u, err := url.Parse(next)
			if err != nil || u.Host != base.Host || u.Scheme != base.Scheme {
				return src, errors.New("betterstack: a next link points to another host: stopping instead of sending the token there")
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
			if err != nil {
				return src, err
			}
			req.Header.Set("Authorization", "Bearer "+token)
			resp, err := c.Do(req)
			if err != nil {
				return src, fmt.Errorf("betterstack: %w", scrub(err))
			}
			if resp.StatusCode != http.StatusOK {
				resp.Body.Close()
				return src, fmt.Errorf("betterstack: %w", statusError(resp.StatusCode))
			}
			body, err := readPage(resp)
			if err != nil {
				return src, fmt.Errorf("betterstack: %w", err)
			}
			mons, nxt, err := parseBetterStackPage(body, instance)
			if err != nil {
				return src, err
			}
			src.Monitors = append(src.Monitors, mons...)
			next = nxt
		}
	}
	src.Complete = true
	return src, nil
}

// ParseBetterStack reads one saved list response, monitors or heartbeats (it tells them apart by their fields). It is
// complete only if the response has no next page.
func ParseBetterStack(data []byte, instance string) (*Source, error) {
	if strings.TrimSpace(instance) == "" {
		return nil, errors.New("betterstack: name the account this came from, so ids from two accounts cannot be mixed up")
	}
	mons, next, err := parseBetterStackPage(data, instance)
	if err != nil {
		return nil, err
	}
	fam := "monitors"
	if len(mons) > 0 && mons[0].Kind == "heartbeat" {
		fam = "heartbeats"
	}
	return &Source{Provider: ProviderBetterStack, Instance: instance, Monitors: mons, Complete: next == "", pages: []page{{family: fam, pending: next != ""}}}, nil
}

type bsDoc struct {
	Data []struct {
		ID         string `json:"id"`
		Type       string `json:"type"`
		Attributes struct {
			Name      string          `json:"name"`
			Pronounce string          `json:"pronounceable_name"`
			URL       string          `json:"url"`
			Type      string          `json:"monitor_type"`
			Frequency json.Number     `json:"check_frequency"`
			Timeout   json.Number     `json:"request_timeout"`
			Paused    bool            `json:"paused"`
			Status    string          `json:"status"`
			Codes     []int           `json:"expected_status_codes"`
			Keyword   string          `json:"required_keyword"`
			Port      json.RawMessage `json:"port"`
			Method    string          `json:"http_method"`
			Headers   json.RawMessage `json:"request_headers"`
			Body      string          `json:"request_body"`
			Follow    *bool           `json:"follow_redirects"`
			VerifySSL *bool           `json:"verify_ssl"`
			AuthUser  string          `json:"auth_username"`
			BasicUser string          `json:"basic_auth_username"`
			Team      string          `json:"team_name"`
			Period    json.Number     `json:"period"`
			Grace     json.Number     `json:"grace"`
			Confirm   json.Number     `json:"confirmation_period"`
			Recovery  json.Number     `json:"recovery_period"`
			Cookies   bool            `json:"remember_cookies"`
		} `json:"attributes"`
	} `json:"data"`
	Pagination struct {
		Next string `json:"next"`
	} `json:"pagination"`
}

func parseBetterStackPage(data []byte, instance string) ([]Monitor, string, error) {
	var doc bsDoc
	if err := json.NewDecoder(bytes.NewReader(data)).Decode(&doc); err != nil {
		return nil, "", fmt.Errorf("betterstack: the response is not JSON: %w", err)
	}
	var out []Monitor
	for _, d := range doc.Data {
		a := d.Attributes
		m := Monitor{Provider: ProviderBetterStack, Instance: instance, Team: a.Team, ObjectID: d.ID, Paused: a.Paused || a.Status == "paused", SourceStatus: a.Status}
		if d.Type == "heartbeat" || (a.Type == "" && a.Period != "") {
			// A heartbeat's ping address holds its secret token: the URL is deliberately never read.
			m.Name, m.Kind = strings.TrimSpace(a.Name), "heartbeat"
			if n, err := a.Period.Int64(); err == nil {
				m.Interval = time.Duration(n) * time.Second
			}
			if n, err := a.Grace.Int64(); err == nil {
				m.Grace = time.Duration(n) * time.Second
			}
			out = append(out, m)
			continue
		}
		m.Name = strings.TrimSpace(a.Pronounce)
		if m.Name == "" {
			m.Name = strings.TrimSpace(a.URL)
		}
		if n, err := a.Frequency.Int64(); err == nil {
			m.Interval = time.Duration(n) * time.Second
		}
		m.Method = strings.ToUpper(a.Method)
		switch a.Type {
		case "status", "expected_status_code", "keyword", "keyword_absence":
			m.Kind, m.Target = "http", a.URL
			if n, err := a.Timeout.Int64(); err == nil && n > 0 {
				m.Timeout = time.Duration(n) * time.Second
			}
			switch a.Type {
			case "status":
				m.Statuses = []StatusRange{{200, 299}}
			case "expected_status_code":
				for _, c := range a.Codes {
					m.Statuses = append(m.Statuses, StatusRange{c, c})
				}
			default:
				// Which status codes a keyword monitor accepts is not in the API: left empty, so the item is manual.
				m.Keyword, m.KeywordNot = a.Keyword, a.Type == "keyword_absence"
			}
			if a.Follow != nil {
				n := 0
				if *a.Follow {
					n = 10
				}
				m.Redirects = &n
			}
			m.IgnoreTLS = a.VerifySSL != nil && !*a.VerifySSL
			m.HasAuth = a.AuthUser != "" || a.BasicUser != ""
			m.HasHeaders = present(a.Headers)
			m.HasBody = a.Body != ""
			if a.Cookies {
				m.Unsupported = append(m.Unsupported, "the monitor keeps cookies between checks")
			}
		case "tcp":
			m.Kind = "tcp"
			port := strings.Trim(string(a.Port), `"`)
			host := strings.TrimPrefix(strings.TrimPrefix(a.URL, "tcp://"), "//")
			if host != "" && port != "" && !strings.Contains(host, ":") {
				m.Target = host + ":" + port
			} else {
				m.Target = host
			}
		default:
			m.Kind = a.Type
		}
		if n, err := a.Confirm.Int64(); err == nil && n > 0 {
			m.Retries = 1 // a confirmation period is retrying by another name
		}
		out = append(out, m)
	}
	return out, doc.Pagination.Next, nil
}
