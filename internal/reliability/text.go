package reliability

import (
	"fmt"
	"strings"
	"time"
)

// Subject is the email subject line.
func (r *Report) Subject(org string) string {
	loc, err := time.LoadLocation(r.Period.TimeZone)
	if err != nil {
		loc = time.UTC
	}
	s := fmt.Sprintf("Reliability report: %s to %s", r.Period.From.In(loc).Format("2 Jan"), r.Period.To.In(loc).Format("2 Jan 2006"))
	if org != "" {
		s += " (" + org + ")"
	}
	return clip(strings.NewReplacer("\r", " ", "\n", " ").Replace(s), 300)
}

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

func dur(sec *float64) string {
	if sec == nil {
		return "n/a"
	}
	d := time.Duration(*sec * float64(time.Second)).Round(time.Second)
	switch {
	case d < time.Minute:
		return d.String()
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%.1fd", d.Hours()/24)
}

func pct(f float64) string { return fmt.Sprintf("%.0f%%", f*100) }

func delta(cur, prev int) string {
	switch d := cur - prev; {
	case d > 0:
		return fmt.Sprintf("+%d vs previous period (%d)", d, prev)
	case d < 0:
		return fmt.Sprintf("%d vs previous period (%d)", d, prev)
	}
	return fmt.Sprintf("same as previous period (%d)", prev)
}

// maxBody keeps the text under what the notification queue accepts, with room for the footer.
const maxBody = 28000

// Text renders the report as plain text, which reads the same in a terminal, an email and a chat message.
func (r *Report) Text(viewURL string) string {
	loc, err := time.LoadLocation(r.Period.TimeZone)
	if err != nil {
		loc = time.UTC
	}
	f := func(t time.Time) string { return t.In(loc).Format("Mon 2 Jan 15:04") }
	var b strings.Builder
	t, p := r.Totals, r.Previous
	fmt.Fprintf(&b, "Reliability report\n%s to %s (%s)\n\n", f(r.Period.From), f(r.Period.To), r.Period.TimeZone)

	b.WriteString("THE PERIOD IN NUMBERS\n")
	if p != nil {
		fmt.Fprintf(&b, "  Alerts received:   %d  %s\n  Incidents:         %d  %s\n  Pages sent out:    %d  %s\n", t.Alerts, delta(t.Alerts, p.Alerts), t.Incidents, delta(t.Incidents, p.Incidents), t.Paged, delta(t.Paged, p.Paged))
	} else {
		fmt.Fprintf(&b, "  Alerts received:   %d\n  Incidents:         %d\n  Pages sent out:    %d\n", t.Alerts, t.Incidents, t.Paged)
	}
	fmt.Fprintf(&b, "  After hours:       %d of %d pages (%s)\n", t.AfterHours, t.Paged, pct(Share(t.AfterHours, t.Paged)))
	fmt.Fprintf(&b, "  Self-cleared:      %d of %d pages (%s), a hint of noise, not confirmed\n", t.SelfCleared, t.Paged, pct(Share(t.SelfCleared, t.Paged)))
	fmt.Fprintf(&b, "  Median to acknowledge: %s (over %d)   Median to resolve: %s (over %d)\n\n", dur(t.MTTAMedianSec), t.AckedPaged, dur(t.MTTRMedianSec), t.ResolvedPaged)

	b.WriteString("WHERE THE PAGES CAME FROM\n")
	if len(r.Services) == 0 {
		b.WriteString("  Nothing was received.\n")
	}
	for i, s := range r.Services {
		if i == 10 {
			fmt.Fprintf(&b, "  ... and %d more services in the report online\n", len(r.Services)-10)
			break
		}
		name := s.Name
		if s.Archived {
			name += " (archived)"
		}
		fmt.Fprintf(&b, "  %-28s %3d pages (%s of %d)  %d alerts  %d incidents\n", clip(name, 28), s.Paged, pct(s.ShareOfPage), t.Paged, s.Alerts, s.Incidents)
		if s.Note != "" {
			fmt.Fprintf(&b, "      %s\n", s.Note)
		}
	}
	b.WriteString("\nWHAT KEEPS COMING BACK\n")
	if len(r.Repeats) == 0 {
		fmt.Fprintf(&b, "  Nothing repeated %d or more times.\n", RepeatAt)
	}
	for _, x := range r.Repeats {
		fmt.Fprintf(&b, "  %dx  %s: %s  (previous period: %d)\n", x.Count, x.Service, clip(x.Title, 100), x.Before)
		for _, u := range x.URLs {
			fmt.Fprintf(&b, "      %s\n", u)
		}
	}
	b.WriteString("\nERROR BUDGETS (least left first)\n")
	if len(r.SLOs) == 0 {
		b.WriteString("  No objectives set up.\n")
	}
	for _, s := range r.SLOs {
		if s.BudgetRemaining == nil || s.SLI == nil {
			fmt.Fprintf(&b, "  %-28s no results in the last %d days\n", clip(s.Name, 28), s.WindowDays)
			continue
		}
		fmt.Fprintf(&b, "  %-28s %.2f%% against %.2f%%  budget left %.0f%%  (%d failed of %d, %d days)\n", clip(s.Name, 28), *s.SLI, s.Target, *s.BudgetRemaining, s.Failed, s.Events, s.WindowDays)
	}
	b.WriteString("\nWHAT THIS DOES NOT COVER\n")
	for _, m := range r.Missing {
		fmt.Fprintf(&b, "  - %s\n", m)
	}
	b.WriteString("\nHOW THE NUMBERS ARE MADE\n")
	for _, d := range r.Definitions {
		fmt.Fprintf(&b, "  - %s\n", d)
	}
	if viewURL != "" {
		fmt.Fprintf(&b, "\nOpen it in OpenDuty: %s\n", viewURL)
	}
	out := b.String()
	if len(out) > maxBody {
		out = strings.ToValidUTF8(out[:maxBody], "") + "\n[cut: the report is longer than a message may be; open it in OpenDuty]\n"
	}
	return out
}
