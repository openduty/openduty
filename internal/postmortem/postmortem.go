// Package postmortem builds the starting text of a post-incident review from
// an incident and its timeline. It is pure: the same input always gives the
// same text, which is what lets a person edit it and regenerate it for comparison.
//
// The text is Markdown. Anything that came from outside (titles, alert
// summaries, notes) is flattened to a single line and trimmed, so an alert
// payload cannot inject headings or table cells into a document people trust.
package postmortem

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

const (
	MaxBody       = 50000 // characters of a saved review
	maxTimeline   = 150   // lines before the rest is summarised
	maxDetailText = 200
)

// Incident is what the draft needs to know about the incident.
type Incident struct {
	Title, Service, Severity, Urgency, Source, Note string
	TriggeredAt                                     time.Time
	AckedAt, ResolvedAt                             *time.Time
}

// Event is one timeline entry. Actor is already a display name, or empty for the system.
type Event struct {
	TS     time.Time
	Kind   string
	Actor  string
	Detail map[string]any
}

var kindLabel = map[string]string{
	"triggered": "Triggered", "acknowledged": "Acknowledged", "resolved": "Resolved", "snoozed": "Snoozed",
	"escalated": "Escalated", "notified": "Notification sent", "ack_expired": "Acknowledgement expired",
	"reopened": "Reopened", "flapping": "Flap control engaged", "suppressed": "Suppressed",
	"held": "Held for maintenance (not paged)", "maintenance_ended": "Maintenance ended while still open",
	"resolve_received": "Clear signal received", "rule_applied": "Alert rule applied",
}

// Duplicates are folded into one line: a flapping check can append thousands.
var folded = map[string]bool{"alert_appended": true, "deduped": true}

// oneLine flattens text to a single trimmed line of bounded length.
func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > maxDetailText {
		s = string(r[:maxDetailText]) + "…"
	}
	return s
}

// cell makes text safe inside a Markdown table cell.
func cell(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(oneLine(s), "|", `\|`), "`", "'")
}

func stamp(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05") + "Z" }

// Span renders a duration compactly: 45s, 4m 12s, 1h 03m, 2d 4h.
func Span(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	d = d.Round(time.Second)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm %02ds", int(d.Minutes()), int(d.Seconds())%60)
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh %02dm", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%dd %dh", int(d.Hours())/24, int(d.Hours())%24)
}

// detailNote picks the few detail fields that are meant to be read by people.
func detailNote(d map[string]any) string {
	for _, k := range []string{"summary", "note", "reason", "rule"} {
		if v, ok := d[k].(string); ok && strings.TrimSpace(v) != "" {
			return oneLine(v)
		}
	}
	return ""
}

// Draft returns the pre-filled review. Sections that need a person's judgement are left as prompts.
func Draft(inc Incident, events []Event) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Post-incident review: %s\n\n", oneLine(inc.Title))
	b.WriteString("| | |\n|---|---|\n")
	row := func(k, v string) { fmt.Fprintf(&b, "| %s | %s |\n", k, v) }
	row("Service", cell(inc.Service))
	row("Severity", cell(inc.Severity))
	row("Urgency", cell(inc.Urgency))
	row("Detected via", cell(inc.Source))
	row("Started", stamp(inc.TriggeredAt))
	if inc.AckedAt != nil {
		row("Acknowledged", fmt.Sprintf("%s (%s after it started)", stamp(*inc.AckedAt), Span(inc.AckedAt.Sub(inc.TriggeredAt))))
	} else {
		row("Acknowledged", "never")
	}
	if inc.ResolvedAt != nil {
		row("Resolved", fmt.Sprintf("%s (%s after it started)", stamp(*inc.ResolvedAt), Span(inc.ResolvedAt.Sub(inc.TriggeredAt))))
	} else {
		row("Resolved", "still open")
	}
	b.WriteString("\n## Summary\n\n_What happened, in a sentence or two._\n\n## Impact\n\n_Who or what was affected, and for how long?_\n\n")

	b.WriteString("## Timeline (UTC)\n\n")
	sort.SliceStable(events, func(i, j int) bool { return events[i].TS.Before(events[j].TS) })
	var dups int
	var dupFirst, dupLast time.Time
	lines := 0
	omitted := 0
	for _, e := range events {
		if folded[e.Kind] {
			if dups == 0 {
				dupFirst = e.TS
			}
			dups++
			dupLast = e.TS
			continue
		}
		if lines >= maxTimeline {
			omitted++
			continue
		}
		label := kindLabel[e.Kind]
		if label == "" {
			label = oneLine(strings.ReplaceAll(e.Kind, "_", " "))
			if label != "" {
				label = strings.ToUpper(label[:1]) + label[1:]
			}
		}
		line := fmt.Sprintf("- %s  %s", e.TS.UTC().Format("15:04:05"), label)
		if e.Actor != "" {
			line += " by " + oneLine(e.Actor)
		}
		if n := detailNote(e.Detail); n != "" {
			line += ": " + n
		}
		b.WriteString(line + "\n")
		lines++
	}
	if dups > 0 {
		fmt.Fprintf(&b, "- %d duplicate alert(s) merged into this incident, from %s to %s\n", dups, dupFirst.UTC().Format("15:04:05"), dupLast.UTC().Format("15:04:05"))
	}
	if omitted > 0 {
		fmt.Fprintf(&b, "- … %d more events not listed here\n", omitted)
	}
	if inc.Note != "" {
		fmt.Fprintf(&b, "\nResolution note: %s\n", oneLine(inc.Note))
	}
	b.WriteString("\n## Root cause\n\n_Why did it happen?_\n\n## What went well\n\n- \n\n## What went wrong\n\n- \n\n## Action items\n\n- [ ] \n")
	return b.String()
}
