// Package ical writes an on-call calendar in the iCalendar format (RFC 5545) so shifts can be
// subscribed to from any calendar app. It is pure: no clock, no database.
package ical

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"
	"time"
)

// Shift is one stretch of on-call time on one schedule.
type Shift struct {
	ScheduleID string
	Schedule   string
	Start, End time.Time
	Override   bool
}

// Merge joins shifts on the same schedule that touch or overlap, so a person who is on call
// day after day appears as one calendar entry. Input is not modified.
func Merge(in []Shift) []Shift {
	s := append([]Shift(nil), in...)
	sort.SliceStable(s, func(i, j int) bool {
		if s[i].ScheduleID != s[j].ScheduleID {
			return s[i].ScheduleID < s[j].ScheduleID
		}
		return s[i].Start.Before(s[j].Start)
	})
	var out []Shift
	for _, x := range s {
		if n := len(out); n > 0 && out[n-1].ScheduleID == x.ScheduleID && !x.Start.After(out[n-1].End) {
			if x.End.After(out[n-1].End) {
				out[n-1].End = x.End
			}
			out[n-1].Override = out[n-1].Override && x.Override
			continue
		}
		out = append(out, x)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Start.Before(out[j].Start) })
	return out
}

// Text escapes a TEXT value: backslash, semicolon, comma and newlines.
func Text(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\n' && r != '\r' || r == 0x7f {
			return -1
		}
		return r
	}, s)
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, ";", `\;`)
	s = strings.ReplaceAll(s, ",", `\,`)
	s = strings.ReplaceAll(s, "\r\n", `\n`)
	s = strings.ReplaceAll(s, "\n", `\n`)
	return strings.ReplaceAll(s, "\r", `\n`)
}

// Fold wraps a content line at 75 octets, never inside a UTF-8 character, continuing with a space.
func Fold(line string) string {
	if len(line) <= 75 {
		return line
	}
	var b strings.Builder
	n, limit := 0, 75
	for _, r := range line {
		w := len(string(r))
		if n+w > limit {
			b.WriteString("\r\n ")
			n, limit = 1, 75 // the leading space counts toward the next line
		}
		b.WriteRune(r)
		n += w
	}
	return b.String()
}

const stamp = "20060102T150405Z"

// UID is stable for a given person-independent shift, so calendars update an entry instead of duplicating it.
func UID(scheduleID string, start, end time.Time, domain string) string {
	h := sha256.Sum256([]byte(scheduleID + "|" + start.UTC().Format(stamp) + "|" + end.UTC().Format(stamp)))
	return hex.EncodeToString(h[:12]) + "@" + domain
}

// Calendar renders the feed. now is the DTSTAMP; person and org name the calendar.
func Calendar(person, org string, shifts []Shift, now time.Time, domain string) string {
	var b strings.Builder
	w := func(l string) { b.WriteString(Fold(l)); b.WriteString("\r\n") }
	w("BEGIN:VCALENDAR")
	w("VERSION:2.0")
	w("PRODID:-//OpenDuty//On-call//EN")
	w("CALSCALE:GREGORIAN")
	w("METHOD:PUBLISH")
	w("X-WR-CALNAME:" + Text("On call: "+person+" ("+org+")"))
	w("REFRESH-INTERVAL;VALUE=DURATION:PT1H")
	for _, s := range Merge(shifts) {
		title := "On call: " + s.Schedule
		w("BEGIN:VEVENT")
		w("UID:" + UID(s.ScheduleID, s.Start, s.End, domain))
		w("DTSTAMP:" + now.UTC().Format(stamp))
		w("DTSTART:" + s.Start.UTC().Format(stamp))
		w("DTEND:" + s.End.UTC().Format(stamp))
		w("SUMMARY:" + Text(title))
		if s.Override {
			w("DESCRIPTION:" + Text("Override"))
		}
		w("TRANSP:TRANSPARENT")
		w("END:VEVENT")
	}
	w("END:VCALENDAR")
	return b.String()
}
