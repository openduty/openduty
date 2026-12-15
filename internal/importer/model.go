// Package importer moves schedules, escalation policies, users and integrations
// from other on-call tools into OpenDuty. Parsers produce a neutral Model;
// Apply writes it; Diff proves the imported on-call matches the source before
// anyone cuts over.
package importer

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/schedule"
	"github.com/openduty/openduty/internal/tenancy"
)

type User struct{ ExtID, Name, Email, TZ string }

type Layer struct {
	Windows     []schedule.Window
	Timezone    string
	Kind        string // daily | weekly | custom
	ShiftLength time.Duration
	Anchor      time.Time
	Users       []string // external user ids, in rotation order
}

type Shift struct {
	Email      string
	Start, End time.Time
}

type Schedule struct {
	ExtID, Name, TZ string
	Layers          []Layer
	// Expected is the source's own final on-call timeline, used by Diff.
	Expected []Shift
}

type Step struct {
	AdditionalUsers []string
	RoundRobin      bool
	Delay           time.Duration
	TargetKind      string // user | schedule | channel
	TargetExt       string
}

type Policy struct {
	ExtID, Name string
	Repeat      int
	Steps       []Step
}

type Service struct{ Name, PolicyExt string }

type Model struct {
	Source    string
	Users     []User
	Schedules []Schedule
	Policies  []Policy
	Services  []Service
	Warnings  []string
}

func (m *Model) warnf(f string, a ...any) { m.Warnings = append(m.Warnings, fmt.Sprintf(f, a...)) }

var slugRE = regexp.MustCompile(`[^a-z0-9]+`)

func slug(s string) string {
	s = strings.Trim(slugRE.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if s == "" {
		s = "service"
	}
	return s
}

// Summary is what Apply did, by name, for the operator to read.
type Summary struct {
	UsersCreated, UsersExisting, Schedules, Policies, Services int
	Skipped                                                    []string
	IngestTokens                                               map[string]string // service name -> token (shown once)
}

// Apply writes the model into the org. Names that already exist are left
// untouched and reported, so a rerun after a partial failure is safe. Users are
// matched by email; imported users get no password (they are invited or set
// one through the owner).
func Apply(ctx context.Context, st *tenancy.Store, orgID string, m *Model, mintToken func(ctx context.Context, tx tenancy.TenantTx, serviceID string) (string, error)) (Summary, error) {
	sum := Summary{IngestTokens: map[string]string{}}
	userIDs := map[string]string{} // ext id -> our id
	byEmail := map[string]string{}

	for _, p := range m.Policies {
		if len(p.Steps) > 0 {
			last := p.Steps[len(p.Steps)-1]
			if last.TargetKind == "channel" && len(last.AdditionalUsers) == 0 {
				return sum, fmt.Errorf("policy %q must end with a person or schedule", p.Name)
			}
		}
	}

	// Users first: creation is a pre-tenant operation.
	for _, u := range m.Users {
		if u.Email == "" {
			sum.Skipped = append(sum.Skipped, "user "+u.ExtID+": no email")
			continue
		}
		email := strings.ToLower(u.Email)
		tz := u.TZ
		if _, err := time.LoadLocation(tz); err != nil || tz == "" {
			tz = "UTC"
		}
		name := u.Name
		if name == "" {
			name = email
		}
		id, err := st.CreateUser(ctx, email, name, tz)
		if err != nil {
			// Already exists: usable only if they are already a member here.
			var existing string
			if qerr := st.InTenant(ctx, orgID, "", func(tx tenancy.TenantTx) error {
				return tx.QueryRow(ctx, `SELECT id::text FROM app_user WHERE lower(email) = $1`, email).Scan(&existing)
			}); qerr == nil && existing != "" {
				userIDs[u.ExtID], byEmail[email] = existing, existing
				sum.UsersExisting++
				continue
			}
			sum.Skipped = append(sum.Skipped, "user "+email+": account exists outside this organization; invite them instead")
			continue
		}
		userIDs[u.ExtID], byEmail[email] = id, id
		sum.UsersCreated++
	}

	err := st.InTenant(ctx, orgID, "", func(tx tenancy.TenantTx) error {
		for _, id := range userIDs {
			// Members read access only; promoting anyone is a deliberate admin act.
			if _, err := tx.Exec(ctx, `INSERT INTO membership (user_id, org_id, role) VALUES ($1::uuid,$2::uuid,'responder') ON CONFLICT DO NOTHING`, id, orgID); err != nil {
				return err
			}
		}
		schedIDs := map[string]string{}
		for _, s := range m.Schedules {
			tz := s.TZ
			if _, err := time.LoadLocation(tz); err != nil || tz == "" {
				tz = "UTC"
			}
			var id string
			err := tx.QueryRow(ctx, `INSERT INTO schedule (org_id, name, timezone) VALUES ($1::uuid,$2,$3) ON CONFLICT (org_id, name) DO NOTHING RETURNING id::text`,
				orgID, s.Name, tz).Scan(&id)
			if err == pgx.ErrNoRows {
				sum.Skipped = append(sum.Skipped, "schedule "+s.Name+": already exists, left unchanged")
				_ = tx.QueryRow(ctx, `SELECT id::text FROM schedule WHERE name = $1`, s.Name).Scan(&id)
				schedIDs[s.ExtID] = id
				continue
			}
			if err != nil {
				return fmt.Errorf("schedule %q: %w", s.Name, err)
			}
			schedIDs[s.ExtID] = id
			for i, l := range s.Layers {
				if l.Windows == nil {
					l.Windows = []schedule.Window{}
				}
				var us []string
				for _, e := range l.Users {
					if uid, ok := userIDs[e]; ok {
						us = append(us, uid)
					}
				}
				if len(us) == 0 {
					sum.Skipped = append(sum.Skipped, fmt.Sprintf("schedule %s layer %d: no importable users", s.Name, i))
					continue
				}
				if _, err := tx.Exec(ctx, `INSERT INTO schedule_layer (org_id, schedule_id, layer_index, rotation_kind, shift_length_seconds, handoff_at_utc, users_json, windows, timezone)
				    VALUES ($1::uuid,$2::uuid,$3,$4,nullif($5,0),$6,$7::jsonb,$8::jsonb,$9)`, orgID, id, i, l.Kind, int(l.ShiftLength.Seconds()), l.Anchor.UTC(), jsonList(us), l.Windows, l.Timezone); err != nil {
					return fmt.Errorf("schedule %q layer %d: %w", s.Name, i, err)
				}
			}
			if err := schedule.Regenerate(ctx, tx, id, time.Now()); err != nil {
				return fmt.Errorf("schedule %q: %w", s.Name, err)
			}
			sum.Schedules++
		}
		if len(m.Schedules) > 0 {
			if err := schedule.EnsureNightlyJob(ctx, tx); err != nil {
				return err
			}
		}
		polIDs := map[string]string{}
		for _, p := range m.Policies {
			var id string
			err := tx.QueryRow(ctx, `INSERT INTO escalation_policy (org_id, name, repeat_count) VALUES ($1::uuid,$2,$3) ON CONFLICT (org_id, name) DO NOTHING RETURNING id::text`,
				orgID, p.Name, p.Repeat).Scan(&id)
			if err == pgx.ErrNoRows {
				sum.Skipped = append(sum.Skipped, "policy "+p.Name+": already exists, left unchanged")
				_ = tx.QueryRow(ctx, `SELECT id::text FROM escalation_policy WHERE name = $1`, p.Name).Scan(&id)
				polIDs[p.ExtID] = id
				continue
			}
			if err != nil {
				return fmt.Errorf("policy %q: %w", p.Name, err)
			}
			idx := 0
			lastChannel := false
			for _, s := range p.Steps {
				var targets []schedule.Target
				seen := map[schedule.Target]bool{}
				add := func(kind, ext string) {
					id := userIDs[ext]
					if kind == "schedule" {
						id = schedIDs[ext]
					}
					if id == "" {
						sum.Skipped = append(sum.Skipped, fmt.Sprintf("policy %s: a %s target (%s) could not be mapped", p.Name, kind, ext))
						return
					}
					t := schedule.Target{Kind: kind, ID: id}
					if !seen[t] {
						seen[t] = true
						targets = append(targets, t)
					}
				}
				if s.TargetKind == "channel" {
					var id string
					if err := tx.QueryRow(ctx, `SELECT id::text FROM escalation_channel WHERE id=$1::uuid FOR KEY SHARE`, s.TargetExt).Scan(&id); err != nil {
						return fmt.Errorf("policy %q: cannot map escalation channel: %w", p.Name, err)
					}
					targets = append(targets, schedule.Target{Kind: "channel", ID: id})
				} else {
					add(s.TargetKind, s.TargetExt)
				}
				for _, ext := range s.AdditionalUsers {
					add("user", ext)
				}
				if len(targets) == 0 {
					continue
				}
				if len(targets) > 32 {
					return fmt.Errorf("policy %q exceeds 32 targets in one step", p.Name)
				}
				lastChannel = targets[0].Kind == "channel" && len(targets) == 1
				routing := "all"
				if s.RoundRobin {
					routing = "round_robin"
				}
				if _, err := tx.Exec(ctx, `INSERT INTO escalation_step (org_id,policy_id,step_index,delay_seconds,target_kind,target_id,additional_targets,routing) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
					orgID, id, idx, int(s.Delay.Seconds()), targets[0].Kind, targets[0].ID, targets[1:], routing); err != nil {
					return fmt.Errorf("policy %q step: %w", p.Name, err)
				}
				idx++
			}
			if lastChannel {
				return fmt.Errorf("policy %q must end with a person or schedule", p.Name)
			}
			if idx == 0 {
				return fmt.Errorf("policy %q has no mappable steps; refusing to create a policy that pages nobody", p.Name)
			}
			polIDs[p.ExtID] = id
			sum.Policies++
		}
		used := map[string]bool{}
		for _, sv := range m.Services {
			pol := polIDs[sv.PolicyExt]
			if pol == "" {
				sum.Skipped = append(sum.Skipped, "integration "+sv.Name+": its escalation policy was not imported")
				continue
			}
			base := slug(sv.Name)
			sl := base
			for n := 2; used[sl]; n++ {
				sl = fmt.Sprintf("%s-%d", base, n)
			}
			used[sl] = true
			var id string
			err := tx.QueryRow(ctx, `INSERT INTO service (org_id, name, slug, escalation_policy_id) VALUES ($1::uuid,$2,$3,$4::uuid) ON CONFLICT DO NOTHING RETURNING id::text`,
				orgID, sv.Name, sl, pol).Scan(&id)
			if err == pgx.ErrNoRows {
				sum.Skipped = append(sum.Skipped, "service "+sv.Name+": already exists, left unchanged")
				continue
			}
			if err != nil {
				return fmt.Errorf("service %q: %w", sv.Name, err)
			}
			if mintToken != nil {
				tok, err := mintToken(ctx, tx, id)
				if err != nil {
					return err
				}
				sum.IngestTokens[sv.Name] = tok
			}
			sum.Services++
		}
		return nil
	})
	return sum, err
}

func jsonList(s []string) string {
	var b strings.Builder
	b.WriteByte('[')
	for i, x := range s {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, "%q", x)
	}
	b.WriteByte(']')
	return b.String()
}

// Mismatch is a stretch of time where OpenDuty and the source disagree.
type Mismatch struct {
	Schedule     string
	Start, End   time.Time
	Source, Ours string // emails; "" means nobody on call
}

// Diff runs the model's layers through OpenDuty's own generator, with no
// database writes, and compares who would be on call against the source's
// timeline, sampled every step, for the given window. It is the cutover
// safety check.
func Diff(m *Model, from time.Time, days int, step time.Duration) ([]Mismatch, error) {
	if step <= 0 {
		step = 15 * time.Minute
	}
	to := from.Add(time.Duration(days) * 24 * time.Hour)
	emailOf := map[string]string{}
	for _, u := range m.Users {
		emailOf[u.ExtID] = strings.ToLower(u.Email)
	}
	var out []Mismatch
	for _, s := range m.Schedules {
		if len(s.Expected) == 0 {
			continue // nothing to compare against
		}
		loc, err := time.LoadLocation(s.TZ)
		if err != nil {
			loc = time.UTC
		}
		var layers []schedule.Layer
		for i, l := range s.Layers {
			layers = append(layers, schedule.Layer{Index: i, Kind: l.Kind, ShiftLength: l.ShiftLength, Anchor: l.Anchor, Users: l.Users, Windows: l.Windows, Timezone: l.Timezone})
		}
		segs, err := schedule.Generate(loc, layers, nil, from, to)
		if err != nil {
			return nil, fmt.Errorf("schedule %q: %w", s.Name, err)
		}
		ours := func(t time.Time) string {
			for _, sg := range segs {
				if !t.Before(sg.Start) && t.Before(sg.End) {
					return emailOf[sg.UserID]
				}
			}
			return ""
		}
		theirs := func(t time.Time) string {
			for _, sh := range s.Expected {
				if !t.Before(sh.Start) && t.Before(sh.End) {
					return strings.ToLower(sh.Email)
				}
			}
			return ""
		}
		var cur *Mismatch
		for t := from; t.Before(to); t = t.Add(step) {
			a, b := theirs(t), ours(t)
			if a == b {
				if cur != nil {
					out = append(out, *cur)
					cur = nil
				}
				continue
			}
			if cur != nil && cur.Source == a && cur.Ours == b {
				cur.End = t.Add(step)
				continue
			}
			if cur != nil {
				out = append(out, *cur)
			}
			cur = &Mismatch{Schedule: s.Name, Start: t, End: t.Add(step), Source: a, Ours: b}
		}
		if cur != nil {
			out = append(out, *cur)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Start.Before(out[j].Start) })
	return out, nil
}
