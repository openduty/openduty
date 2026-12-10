package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/schedule"
	"github.com/openduty/openduty/internal/tenancy"
)

const (
	maxShiftView  = 92 * 24 * time.Hour
	maxSwapLength = 31 * 24 * time.Hour
	maxOpenSwaps  = 10
)

func (s *Server) onCallRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/schedules/{id}/shifts", s.with(tenancy.ActionRead, s.listShifts))
	mux.HandleFunc("GET /api/v1/schedules/{id}/overrides", s.with(tenancy.ActionRead, s.listOverrides))
	mux.HandleFunc("DELETE /api/v1/overrides/{id}", s.with(tenancy.ActionManage, s.deleteOverride))
	mux.HandleFunc("POST /api/v1/schedules/{id}/swaps", s.with(tenancy.ActionRespond, s.createSwap))
	mux.HandleFunc("GET /api/v1/swaps", s.with(tenancy.ActionRead, s.listSwaps))
	mux.HandleFunc("POST /api/v1/swaps/{id}/accept", s.with(tenancy.ActionRespond, s.decideSwap("accept")))
	mux.HandleFunc("POST /api/v1/swaps/{id}/decline", s.with(tenancy.ActionRespond, s.decideSwap("decline")))
	mux.HandleFunc("POST /api/v1/swaps/{id}/cancel", s.with(tenancy.ActionRespond, s.decideSwap("cancel")))
}

func memberNames(ctx context.Context, tx tenancy.TenantTx) (map[string]string, error) {
	rows, err := tx.Query(ctx, `SELECT u.id::text, u.name FROM membership m JOIN app_user u ON u.id = m.user_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		out[id] = name
	}
	return out, rows.Err()
}

func isMember(ctx context.Context, tx tenancy.TenantTx, userID string) (bool, error) {
	var ok bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM membership WHERE user_id = $1::uuid)`, userID).Scan(&ok)
	return ok, err
}

func scheduleExists(ctx context.Context, tx tenancy.TenantTx, id string) (name string, err error) {
	err = tx.QueryRow(ctx, `SELECT name FROM schedule WHERE id = $1::uuid`, id).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", notFound("schedule not found")
	}
	if err != nil {
		return "", bad("schedule id is not valid")
	}
	return name, nil
}

// listShifts returns who is on call when, for one schedule.
func (s *Server) listShifts(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	id := r.PathValue("id")
	if _, err := scheduleExists(ctx, tx, id); err != nil {
		return nil, 0, err
	}
	var now time.Time
	if err := tx.QueryRow(ctx, `SELECT now()`).Scan(&now); err != nil {
		return nil, 0, err
	}
	from, to := now, now.Add(14*24*time.Hour)
	var err error
	if v := r.URL.Query().Get("from"); v != "" {
		if from, err = time.Parse(time.RFC3339, v); err != nil {
			return nil, 0, bad("from must be an RFC 3339 time")
		}
		to = from.Add(14 * 24 * time.Hour)
	}
	if v := r.URL.Query().Get("to"); v != "" {
		if to, err = time.Parse(time.RFC3339, v); err != nil {
			return nil, 0, bad("to must be an RFC 3339 time")
		}
	}
	if !to.After(from) || to.Sub(from) > maxShiftView {
		return nil, 0, bad("to must be after from, and at most 92 days later")
	}
	segs, err := schedule.Segments(ctx, tx, id, from, to)
	if err != nil {
		return nil, 0, err
	}
	names, err := memberNames(ctx, tx)
	if err != nil {
		return nil, 0, err
	}
	out := []map[string]any{}
	for _, sg := range segs {
		out = append(out, map[string]any{"user_id": sg.UserID, "user_name": names[sg.UserID], "starts_at": sg.Start, "ends_at": sg.End, "source": sg.Source})
	}
	return map[string]any{"shifts": out}, http.StatusOK, nil
}

func (s *Server) listOverrides(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	id := r.PathValue("id")
	if _, err := scheduleExists(ctx, tx, id); err != nil {
		return nil, 0, err
	}
	names, err := memberNames(ctx, tx)
	if err != nil {
		return nil, 0, err
	}
	rows, err := tx.Query(ctx, `SELECT id::text, user_id::text, starts_at_utc, ends_at_utc FROM override
	                             WHERE schedule_id = $1::uuid AND ends_at_utc > now() ORDER BY starts_at_utc, id LIMIT 200`, id)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var oid, uid string
		var a, b time.Time
		if err := rows.Scan(&oid, &uid, &a, &b); err != nil {
			return nil, 0, err
		}
		out = append(out, map[string]any{"id": oid, "user_id": uid, "user_name": names[uid], "starts_at": a, "ends_at": b})
	}
	return map[string]any{"overrides": out}, http.StatusOK, rows.Err()
}

func (s *Server) deleteOverride(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	var sched string
	err := tx.QueryRow(ctx, `DELETE FROM override WHERE id = $1::uuid RETURNING schedule_id::text`, r.PathValue("id")).Scan(&sched)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, notFound("override not found")
	}
	if err != nil {
		return nil, 0, bad("override id is not valid")
	}
	if err := schedule.Regenerate(ctx, tx, sched, time.Now()); err != nil {
		return nil, 0, err
	}
	return map[string]string{"status": "deleted"}, http.StatusOK, nil
}

type swapIn struct {
	ToUser string    `json:"to_user_id"`
	Start  time.Time `json:"starts_at"`
	End    time.Time `json:"ends_at"`
	Note   string    `json:"note"`
}

// createSwap asks a colleague to take over some of the caller's own on-call time. The caller must
// really be on call for all of it: this hands time over, it does not conjure it.
func (s *Server) createSwap(ctx context.Context, tx tenancy.TenantTx, me string, r *http.Request) (any, int, error) {
	sid := r.PathValue("id")
	var in swapIn
	if err := decodeBody(r, &in); err != nil || in.ToUser == "" || in.Start.IsZero() || in.End.IsZero() {
		return nil, 0, bad("to_user_id, starts_at and ends_at are required")
	}
	if in.ToUser == me {
		return nil, 0, bad("you cannot swap with yourself")
	}
	if len(in.Note) > 200 {
		return nil, 0, bad("note is limited to 200 characters")
	}
	if !in.End.After(in.Start) || in.End.Sub(in.Start) > maxSwapLength {
		return nil, 0, bad("ends_at must be after starts_at, within 31 days")
	}
	if _, err := scheduleExists(ctx, tx, sid); err != nil {
		return nil, 0, err
	}
	var now time.Time
	if err := tx.QueryRow(ctx, `SELECT now()`).Scan(&now); err != nil {
		return nil, 0, err
	}
	if !in.Start.After(now) {
		return nil, 0, bad("starts_at must be in the future; to change time that has already begun, ask an administrator for an override")
	}
	if ok, err := isMember(ctx, tx, in.ToUser); err != nil {
		return nil, 0, bad("to_user_id is not valid")
	} else if !ok {
		return nil, 0, bad("to_user_id is not a member of this organization")
	}
	segs, err := schedule.Segments(ctx, tx, sid, in.Start, in.End)
	if err != nil {
		return nil, 0, err
	}
	if !schedule.Covers(segs, me, in.Start, in.End) {
		return nil, 0, bad("you are not on call for all of that time on this schedule")
	}
	var open int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM swap_request WHERE from_user = $1::uuid AND state = 'pending' AND starts_at > now()`, me).Scan(&open); err != nil {
		return nil, 0, err
	}
	if open >= maxOpenSwaps {
		return nil, 0, bad("you already have 10 open swap requests; cancel one first")
	}
	var id string
	if err := tx.QueryRow(ctx, `INSERT INTO swap_request (org_id, schedule_id, from_user, to_user, starts_at, ends_at, note)
	    VALUES ($1::uuid,$2::uuid,$3::uuid,$4::uuid,$5,$6,$7) RETURNING id::text`, tx.OrgID(), sid, me, in.ToUser, in.Start, in.End, in.Note).Scan(&id); err != nil {
		return nil, 0, bad("could not create the request")
	}
	return map[string]any{"id": id}, http.StatusCreated, nil
}

// listSwaps returns the requests the caller sent or received: everything pending, and what was decided in the last week.
func (s *Server) listSwaps(ctx context.Context, tx tenancy.TenantTx, me string, _ *http.Request) (any, int, error) {
	names, err := memberNames(ctx, tx)
	if err != nil {
		return nil, 0, err
	}
	rows, err := tx.Query(ctx, `SELECT w.id::text, w.schedule_id::text, s.name, w.from_user::text, w.to_user::text, w.starts_at, w.ends_at, w.note, w.state,
	        (w.state = 'pending' AND w.starts_at <= now()), w.created_at, w.decided_at
	   FROM swap_request w JOIN schedule s ON s.id = w.schedule_id
	  WHERE (w.from_user = $1::uuid OR w.to_user = $1::uuid) AND (w.state = 'pending' OR w.decided_at > now() - interval '7 days')
	  ORDER BY w.starts_at DESC, w.id LIMIT 100`, me)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, sid, sname, from, to, note, state string
		var a, b, created time.Time
		var expired bool
		var decided *time.Time
		if err := rows.Scan(&id, &sid, &sname, &from, &to, &a, &b, &note, &state, &expired, &created, &decided); err != nil {
			return nil, 0, err
		}
		dir := "outgoing"
		if to == me {
			dir = "incoming"
		}
		out = append(out, map[string]any{"id": id, "schedule_id": sid, "schedule": sname, "from_user_id": from, "from_name": names[from], "to_user_id": to, "to_name": names[to],
			"starts_at": a, "ends_at": b, "note": note, "state": state, "expired": expired, "direction": dir, "created_at": created, "decided_at": decided})
	}
	return map[string]any{"swaps": out}, http.StatusOK, rows.Err()
}

func conflict(msg string) error { return apiError{http.StatusConflict, msg} }

// decideSwap handles accept and decline (by the person asked) and cancel (by the person who asked).
// Anyone else gets "not found", so request ids do not leak between colleagues.
func (s *Server) decideSwap(action string) func(context.Context, tenancy.TenantTx, string, *http.Request) (any, int, error) {
	return func(ctx context.Context, tx tenancy.TenantTx, me string, r *http.Request) (any, int, error) {
		var sid, from, to, state string
		var start, end, now time.Time
		err := tx.QueryRow(ctx, `SELECT schedule_id::text, from_user::text, to_user::text, starts_at, ends_at, state, now()
		                           FROM swap_request WHERE id = $1::uuid FOR UPDATE`, r.PathValue("id")).Scan(&sid, &from, &to, &start, &end, &state, &now)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, 0, notFound("swap request not found")
		}
		if err != nil {
			return nil, 0, bad("swap request id is not valid")
		}
		actor := to
		if action == "cancel" {
			actor = from
		}
		if me != actor {
			return nil, 0, notFound("swap request not found")
		}
		if state != "pending" {
			return nil, 0, conflict("this request has already been " + state)
		}
		next := map[string]string{"accept": "accepted", "decline": "declined", "cancel": "cancelled"}[action]
		if action == "accept" {
			if !start.After(now) {
				return nil, 0, conflict("this shift has already started, so it can no longer be swapped")
			}
			// Rotations and overrides may have changed since the request was made.
			segs, err := schedule.Segments(ctx, tx, sid, start, end)
			if err != nil {
				return nil, 0, err
			}
			if !schedule.Covers(segs, from, start, end) {
				return nil, 0, conflict("the person who asked is no longer on call for all of that time")
			}
			if err := schedule.AddOverride(ctx, tx, sid, to, start, end, now); err != nil {
				return nil, 0, bad("could not apply the swap")
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE swap_request SET state = $2, decided_at = now() WHERE id = $1::uuid`, r.PathValue("id"), next); err != nil {
			return nil, 0, err
		}
		return map[string]string{"status": next}, http.StatusOK, nil
	}
}
