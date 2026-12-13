package slackroom

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/timerq"
)

// TimerKind is the timer that makes the channel and posts to it. The same kind runs when an incident
// opens and when it resolves: the handler works from the room's recorded state, so running it twice,
// or two workers racing for it, does not make two channels or repeat a post.
const TimerKind = "incident_room"

const maxAttempts = 6

// Config wires the handler.
type Config struct {
	API     API
	BaseURL string // the public address of OpenDuty, for links back
	Now     func() time.Time
}

var nonName = regexp.MustCompile(`[^a-z0-9_-]+`)

// ChannelName is deterministic from the incident, so a retry after a lost response finds the channel
// it already made instead of making another. It carries the service's slug and nothing from the alert.
func ChannelName(incidentID, serviceSlug string) string {
	short := strings.ReplaceAll(incidentID, "-", "")
	if len(short) > 8 {
		short = short[:8]
	}
	slug := nonName.ReplaceAllString(strings.ToLower(serviceSlug), "-")
	slug = strings.Trim(slug, "-_")
	if len(slug) > 40 {
		slug = strings.Trim(slug[:40], "-_")
	}
	name := "inc-" + short
	if slug != "" {
		name += "-" + slug
	}
	return name
}

// mrkdwn makes text safe to put in a Slack message: Slack treats & < > as markup, and <!channel> style
// markup would notify a whole workspace.
func mrkdwn(s string, max int) string {
	if r := []rune(s); len(r) > max {
		s = string(r[:max-1]) + "…"
	}
	s = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\n", " ", "\r", " ").Replace(s)
	return s
}

func urgencyLabel(u string) string {
	if u == "high" {
		return "HIGH"
	}
	return "LOW"
}

// Handler runs one room's work. Slack calls happen here, on the timer worker, never in the request that
// opened the incident. It records its progress as it goes, so a failure half way leaves the channel it
// made on the row and the next attempt carries on from there.
func Handler(cfg Config) timerq.Handler {
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return func(ctx context.Context, h timerq.Handle) (timerq.Outcome, error) {
		tx, id := h.Tx, h.Timer.SubjectID
		var state, channelID, channelName string
		var attempts int
		var opened, resolvedPosted *time.Time
		err := tx.QueryRow(ctx, `SELECT state, coalesce(channel_id,''), coalesce(channel_name,''), attempts, opened_posted_at, resolved_posted_at
		                           FROM incident_room WHERE incident_id = $1::uuid FOR UPDATE`, id).Scan(&state, &channelID, &channelName, &attempts, &opened, &resolvedPosted)
		if errors.Is(err, pgx.ErrNoRows) {
			return timerq.Done, nil
		}
		if err != nil {
			return timerq.Done, err
		}
		if state == "failed" || state == "skipped" {
			return timerq.Done, nil
		}
		var title, urgency, incState, runbook, svcName, slug string
		if err := tx.QueryRow(ctx, `SELECT i.title, i.urgency, i.state, coalesce(s.runbook_url,''), s.name, s.slug
		                              FROM incident i JOIN service s ON s.id = i.service_id AND s.org_id = i.org_id WHERE i.id = $1::uuid`, id).Scan(&title, &urgency, &incState, &runbook, &svcName, &slug); err != nil {
			return timerq.Done, err
		}
		// Long enough for the calls below to finish before the lease would be reclaimed.
		if err := h.Renew(ctx, 3*time.Minute); err != nil {
			return timerq.Done, err
		}
		cctx, cancel := context.WithTimeout(ctx, 90*time.Second)
		defer cancel()

		link := strings.TrimRight(cfg.BaseURL, "/") + "/app/incidents/detail/?id=" + id
		fail := func(err error) (timerq.Outcome, error) {
			if ctx.Err() != nil {
				return timerq.Done, ctx.Err()
			}
			var se *Error
			if !errors.As(err, &se) {
				se = &Error{Code: "network"}
			}
			attempts++
			msg := se.Code
			if hint := Hint(se.Code); hint != "" {
				msg += ": " + hint
			}
			final := se.Permanent || attempts >= maxAttempts
			next := "failed"
			if !final {
				next = state
			}
			if _, e := tx.Exec(ctx, `UPDATE incident_room SET state = $2, attempts = $3, last_error = $4, updated_at = now() WHERE incident_id = $1::uuid`, id, next, attempts, msg); e != nil {
				return timerq.Done, e
			}
			if final {
				// On the incident's timeline, so the people working it can see there is no room and why.
				if _, e := tx.Exec(ctx, `INSERT INTO incident_event (org_id, incident_id, kind, actor, detail_json) VALUES ($1::uuid, $2::uuid, 'room_failed', 'system', jsonb_build_object('error', $3::text))`,
					tx.OrgID(), id, msg); e != nil {
					return timerq.Done, e
				}
				return timerq.Done, nil
			}
			wait := se.RetryAfter
			if wait == 0 {
				wait = 15 * time.Second << uint(attempts-1)
				if wait > 15*time.Minute {
					wait = 15 * time.Minute
				}
			}
			return timerq.RescheduleAfter(wait), nil
		}

		if channelID == "" {
			if incState == "resolved" {
				// It resolved before anyone could use a room: do not make one for a finished incident.
				_, err := tx.Exec(ctx, `UPDATE incident_room SET state = 'skipped', updated_at = now() WHERE incident_id = $1::uuid`, id)
				return timerq.Done, err
			}
			name := ChannelName(id, slug)
			cid, err := cfg.API.CreateChannel(cctx, name)
			var se *Error
			if errors.As(err, &se) && se.Code == "name_taken" {
				// A previous attempt made it and its answer was lost.
				if cid, err = cfg.API.FindChannel(cctx, name); err == nil && cid == "" {
					err = &Error{Code: "name_taken", Permanent: true}
				}
			}
			if err != nil {
				return fail(err)
			}
			channelID, channelName, state = cid, name, "created"
			if _, err := tx.Exec(ctx, `UPDATE incident_room SET state = 'created', channel_id = $2, channel_name = $3, updated_at = now() WHERE incident_id = $1::uuid`, id, channelID, channelName); err != nil {
				return timerq.Done, err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO incident_event (org_id, incident_id, kind, actor, detail_json) VALUES ($1::uuid, $2::uuid, 'room_created', 'system', jsonb_build_object('channel', $3::text))`,
				tx.OrgID(), id, channelName); err != nil {
				return timerq.Done, err
			}
		}

		if opened == nil {
			var b strings.Builder
			fmt.Fprintf(&b, ":rotating_light: *%s* incident: %s\nService: %s\n<%s|Open in OpenDuty>", urgencyLabel(urgency), mrkdwn(title, 200), mrkdwn(svcName, 80), link)
			if runbook != "" {
				fmt.Fprintf(&b, "\n<%s|Runbook>", runbook)
			}
			if err := cfg.API.PostMessage(cctx, channelID, b.String()); err != nil {
				return fail(err)
			}
			_ = cfg.API.SetTopic(cctx, channelID, "Incident room: "+mrkdwn(title, 120)) // a nicety; never a reason to retry
			if _, err := tx.Exec(ctx, `UPDATE incident_room SET opened_posted_at = now(), updated_at = now() WHERE incident_id = $1::uuid`, id); err != nil {
				return timerq.Done, err
			}
		}

		// The state may have changed while Slack was being called, so ask again.
		if err := tx.QueryRow(ctx, `SELECT state FROM incident WHERE id = $1::uuid`, id).Scan(&incState); err != nil {
			return timerq.Done, err
		}
		if incState == "resolved" && resolvedPosted == nil {
			text := fmt.Sprintf(":white_check_mark: Resolved at %s. <%s|View in OpenDuty>", now().UTC().Format("15:04 MST"), link)
			if err := cfg.API.PostMessage(cctx, channelID, text); err != nil {
				return fail(err)
			}
			if _, err := tx.Exec(ctx, `UPDATE incident_room SET resolved_posted_at = now(), updated_at = now() WHERE incident_id = $1::uuid`, id); err != nil {
				return timerq.Done, err
			}
		}
		_, err = tx.Exec(ctx, `UPDATE incident_room SET attempts = 0, last_error = NULL, updated_at = now() WHERE incident_id = $1::uuid`, id)
		return timerq.Done, err
	}
}
