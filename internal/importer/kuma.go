package importer

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ParseUptimeKuma reads the JSON backup that Uptime Kuma 1.x writes from Settings > Backup > Export: an object with
// a "monitorList" array. Newer major versions removed that export; for them a bundle of the same monitor objects
// (as the dashboard's socket "monitorList" event carries them) has the same shape and is read the same way.
//
// The backup does not name the instance it came from, so the caller supplies it: it is part of the key that keeps
// two instances' monitors with the same numeric id apart.
//
// Notification settings, tags, status pages, heartbeat history and credentials are never read: only the fields
// below are decoded, and anything that could hold a secret is reduced to a yes or no.
func ParseUptimeKuma(data []byte, instance string) (*Source, error) {
	if strings.TrimSpace(instance) == "" {
		return nil, errors.New("uptime-kuma: name the instance this backup came from (its host name), so ids from two instances cannot be mixed up")
	}
	var doc struct {
		Version     string          `json:"version"`
		MonitorList json.RawMessage `json:"monitorList"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("uptime-kuma: not a JSON backup: %w", err)
	}
	if len(doc.MonitorList) == 0 {
		return nil, errors.New("uptime-kuma: no monitorList in the file: this is not an Uptime Kuma backup")
	}
	// monitorList is an array in a backup and an object keyed by id in the live event; accept both.
	var raws []json.RawMessage
	if err := json.Unmarshal(doc.MonitorList, &raws); err != nil {
		var byID map[string]json.RawMessage
		if err2 := json.Unmarshal(doc.MonitorList, &byID); err2 != nil {
			return nil, errors.New("uptime-kuma: monitorList is neither a list nor an object")
		}
		for _, r := range byID {
			raws = append(raws, r)
		}
	}
	src := &Source{Provider: ProviderUptimeKuma, Instance: instance, Complete: true}
	type row struct {
		id, parent string
		m          Monitor
		isGroup    bool
	}
	var rows []row
	names := map[string]string{}
	for i, raw := range raws {
		var k kumaMonitor
		if err := json.Unmarshal(raw, &k); err != nil {
			return nil, fmt.Errorf("uptime-kuma: monitor %d is unreadable: %w", i+1, err)
		}
		id := k.ID.String()
		if id == "" {
			return nil, fmt.Errorf("uptime-kuma: monitor %d has no id", i+1)
		}
		names[id] = k.Name
		rows = append(rows, row{id: id, parent: k.Parent.String(), m: k.monitor(instance, id), isGroup: k.Type == "group"})
	}
	for _, r := range rows {
		if r.isGroup {
			continue // a group is a folder, not a check
		}
		r.m.Team = names[r.parent] // "" for a monitor outside any group
		src.Monitors = append(src.Monitors, r.m)
	}
	return src, nil
}

// kumaNumber reads a JSON number, a numeric string or null.
type kumaNumber string

func (n *kumaNumber) UnmarshalJSON(b []byte) error {
	s := strings.Trim(strings.TrimSpace(string(b)), `"`)
	if s == "null" {
		s = ""
	}
	*n = kumaNumber(s)
	return nil
}
func (n kumaNumber) String() string { return string(n) }
func (n kumaNumber) float() (float64, bool) {
	f, err := strconv.ParseFloat(string(n), 64)
	return f, err == nil
}

// kumaBool reads true/false, 0/1 or null.
type kumaBool bool

func (b *kumaBool) UnmarshalJSON(raw []byte) error {
	s := strings.Trim(strings.TrimSpace(string(raw)), `"`)
	*b = s == "true" || s == "1"
	return nil
}

type kumaMonitor struct {
	ID            kumaNumber      `json:"id"`
	Name          string          `json:"name"`
	Type          string          `json:"type"`
	Parent        kumaNumber      `json:"parent"`
	URL           string          `json:"url"`
	Method        string          `json:"method"`
	Hostname      string          `json:"hostname"`
	Port          kumaNumber      `json:"port"`
	Interval      kumaNumber      `json:"interval"`
	Timeout       kumaNumber      `json:"timeout"`
	Active        *kumaBool       `json:"active"`
	ForceInactive kumaBool        `json:"forceInactive"`
	MaxRetries    kumaNumber      `json:"maxretries"`
	MaxRedirects  kumaNumber      `json:"maxredirects"`
	Accepted      []string        `json:"accepted_statuscodes"`
	IgnoreTLS     kumaBool        `json:"ignoreTls"`
	UpsideDown    kumaBool        `json:"upsideDown"`
	Keyword       string          `json:"keyword"`
	InvertKeyword kumaBool        `json:"invertKeyword"`
	Headers       json.RawMessage `json:"headers"`
	Body          json.RawMessage `json:"body"`
	AuthMethod    string          `json:"authMethod"`
	BasicAuthUser string          `json:"basic_auth_user"`
	OAuthClientID string          `json:"oauth_client_id"`
	ProxyID       kumaNumber      `json:"proxyId"`
	JSONPath      string          `json:"jsonPath"`
}

// present reports whether a raw JSON field carries anything: not absent, null, "" or "{}".
func present(r json.RawMessage) bool {
	s := strings.TrimSpace(string(r))
	switch s {
	case "", "null", `""`, "{}", "[]":
		return false
	}
	// Uptime Kuma stores headers and body as JSON text inside a string.
	var inner string
	if json.Unmarshal(r, &inner) == nil {
		t := strings.TrimSpace(inner)
		return t != "" && t != "{}" && t != "[]" && t != "null"
	}
	return true
}

func (k kumaMonitor) monitor(instance, id string) Monitor {
	m := Monitor{Provider: ProviderUptimeKuma, Instance: instance, ObjectID: id, Name: strings.TrimSpace(k.Name), Kind: k.Type, Method: k.Method}
	// "keyword" is an http check with a keyword; "http" and "keyword" are the two types this importer reads as http.
	switch k.Type {
	case "http", "keyword":
		m.Kind = "http"
		m.Target = k.URL
	case "port":
		m.Kind = "tcp"
		m.Target = k.Hostname + ":" + k.Port.String()
		if k.Hostname == "" || k.Port.String() == "" {
			m.Target = ""
		}
	}
	if f, ok := k.Interval.float(); ok {
		m.Interval = time.Duration(f * float64(time.Second))
	}
	if f, ok := k.Timeout.float(); ok {
		m.Timeout = time.Duration(f * float64(time.Second))
	}
	// A monitor is paused when it is not active, or when a parent group forced it off.
	m.Paused = k.Active != nil && !bool(*k.Active) || bool(k.ForceInactive)
	if n, ok := k.MaxRetries.float(); ok && n > 0 {
		m.Retries = int(n)
	}
	if n, ok := k.MaxRedirects.float(); ok {
		v := int(n)
		m.Redirects = &v
	}
	if k.Type == "http" || k.Type == "keyword" {
		// accepted_statuscodes is a list of "200-299" or "404" strings.
		rs, err := ParseStatusRanges(k.Accepted)
		if err != nil {
			m.Unsupported = append(m.Unsupported, "accepted status codes the importer cannot read")
		} else {
			m.Statuses = rs
		}
		m.IgnoreTLS = bool(k.IgnoreTLS)
		if k.Type == "keyword" {
			m.Keyword, m.KeywordNot = k.Keyword, bool(k.InvertKeyword)
			m.CaseFold = false // Uptime Kuma's keyword match is case-sensitive, as OpenDuty's is
		}
		m.HasHeaders = present(k.Headers)
		m.HasBody = present(k.Body)
		m.HasAuth = k.AuthMethod != "" && k.AuthMethod != "null" || k.BasicAuthUser != "" || k.OAuthClientID != ""
	}
	if k.Type == "push" {
		m.Kind = "heartbeat"
		m.Grace = 0 // Uptime Kuma has no separate grace: the interval is the window
	}
	if bool(k.UpsideDown) {
		m.Unsupported = append(m.Unsupported, "upside-down mode (up and down are inverted)")
	}
	if k.ProxyID.String() != "" {
		m.Unsupported = append(m.Unsupported, "the check goes through a proxy")
	}
	if k.Type == "http" && k.JSONPath != "" {
		m.Unsupported = append(m.Unsupported, "a JSON query on the response")
	}
	return m
}
