package probe

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

type feedEntry struct {
	Title       string `xml:"title"`
	Description string `xml:"description"`
	Content     string `xml:"content"`
	Summary     string `xml:"summary"`
	Published   string `xml:"pubDate"`
}

var statusLabel = regexp.MustCompile(`(?i)<strong(?:[[:space:]][^>]*)?>([^<]*)</strong>`)
var feedPrefix = regexp.MustCompile(`(?i)^\[?(resolved|completed|scheduled|in progress|verifying|investigating|identified|monitoring|degraded|outage|disruption|service disruption|service degradation|service impact|performance issues|informational message|restored|operational)\b`)

// Statuspage puts the newest update first, followed by earlier states.
func feedState(e feedEntry) string {
	body := e.Content
	if body == "" {
		body = e.Description
	}
	if body == "" {
		body = e.Summary
	}
	if m := statusLabel.FindStringSubmatch(body); m != nil {
		return strings.ToLower(strings.TrimSpace(m[1]))
	}
	for _, v := range []string{e.Title, body} {
		if m := feedPrefix.FindStringSubmatch(strings.TrimSpace(v)); m != nil {
			return strings.ToLower(m[1])
		}
	}
	return ""
}

func parseStatusFeed(raw []byte, filter string, now time.Time) Result {
	var doc struct {
		XMLName xml.Name
		Title   string      `xml:"title"`
		Entries []feedEntry `xml:"entry"`
		Channel *struct {
			Title     string      `xml:"title"`
			Generator string      `xml:"generator"`
			Items     []feedEntry `xml:"item"`
		} `xml:"channel"`
	}
	decoder := xml.NewDecoder(bytes.NewReader(raw))
	if decoder.Decode(&doc) != nil {
		return Result{Error: "invalid status feed XML"}
	}
	for {
		tok, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if text, ok := tok.(xml.CharData); ok && len(bytes.TrimSpace(text)) == 0 {
			continue
		}
		if _, ok := tok.(xml.Comment); ok {
			continue
		}
		return Result{Error: "invalid status feed XML"}
	}
	entries := doc.Entries
	aws := false
	switch {
	case doc.XMLName.Local == "rss" && doc.Channel != nil && doc.Channel.Title != "":
		entries = doc.Channel.Items
		aws = strings.HasPrefix(doc.Channel.Generator, "AWS Service Health Dashboard")
	case doc.XMLName.Local == "feed" && doc.Title != "":
	default:
		return Result{Error: "expected RSS channel or Atom feed"}
	}
	unknown := false
	for _, e := range entries {
		title := strings.Join(strings.Fields(e.Title), " ")
		if title == "" {
			unknown = true
			continue
		}
		if !strings.Contains(strings.ToLower(title), strings.ToLower(filter)) {
			continue
		}
		state := feedState(e)
		switch state {
		case "resolved", "completed", "scheduled", "in progress", "verifying", "informational message", "restored", "operational":
			continue
		case "investigating", "identified", "monitoring", "degraded", "outage", "disruption", "service disruption", "service degradation", "service impact", "performance issues":
		default:
			unknown = true
			continue
		}
		if aws {
			// AWS retains old notices and uses PST/PDT instead of numeric offsets.
			stamp := strings.NewReplacer(" PDT", " -0700", " PST", " -0800").Replace(e.Published)
			published, err := time.Parse(time.RFC1123Z, stamp)
			if err != nil || published.After(now.Add(5*time.Minute)) {
				unknown = true
				continue
			}
			if now.Sub(published) > 24*time.Hour {
				continue
			}
		}
		return Result{Error: fmt.Sprintf("Vendor %s: %.180s", state, title), Detail: map[string]any{"vendor_incident": true}}
	}
	if unknown {
		return Result{Error: "unrecognized vendor status"}
	}
	return Result{OK: true}
}

func runStatusFeed(ctx context.Context, s Spec) Result {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.Target, nil)
	if err != nil {
		return Result{Error: "invalid feed URL"}
	}
	client := http.Client{Transport: publicTransport(s), CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return Result{Error: "status feed request failed"}
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return Result{Error: fmt.Sprintf("status feed HTTP %d", resp.StatusCode)}
	}
	const limit = 2 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(raw) > limit {
		return Result{Error: "unreadable or oversized status feed"}
	}
	return parseStatusFeed(raw, strings.TrimSpace(cfgString(s.Config, "title_contains", "")), time.Now())
}
