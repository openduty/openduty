package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/tenancy"
)

// reminderKinds are the contact types a shift reminder may use: plain text that reads fine without
// an incident behind it. Phone calls and app pushes are for pages.
var reminderKinds = map[string]bool{"email": true, "sms": true, "ntfy": true, "pushover": true, "telegram": true, "slack_dm": true}

const (
	minReminderMinutes = 5
	maxReminderMinutes = 2880 // two days
)

func (s *Server) reminderRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/me/shift-reminder", s.with(tenancy.ActionRead, s.getReminder))
	mux.HandleFunc("PUT /api/v1/me/shift-reminder", s.with(tenancy.ActionRead, s.putReminder))
	mux.HandleFunc("DELETE /api/v1/me/shift-reminder", s.with(tenancy.ActionRead, s.deleteReminder))
}

func (s *Server) getReminder(ctx context.Context, tx tenancy.TenantTx, me string, _ *http.Request) (any, int, error) {
	var mins int
	var cm, kind string
	err := tx.QueryRow(ctx, `SELECT minutes_before, contact_method_id::text, kind FROM shift_reminder_pref WHERE user_id = $1::uuid`, me).Scan(&mins, &cm, &kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return map[string]any{"enabled": false}, http.StatusOK, nil
	}
	return map[string]any{"enabled": true, "minutes_before": mins, "contact_method_id": cm, "kind": kind}, http.StatusOK, err
}

func (s *Server) putReminder(ctx context.Context, tx tenancy.TenantTx, me string, r *http.Request) (any, int, error) {
	var in struct {
		Minutes int    `json:"minutes_before"`
		Method  string `json:"contact_method_id"`
	}
	if err := decodeBody(r, &in); err != nil || in.Method == "" {
		return nil, 0, bad("minutes_before and contact_method_id are required")
	}
	if in.Minutes < minReminderMinutes || in.Minutes > maxReminderMinutes {
		return nil, 0, bad("minutes_before must be between 5 and 2880")
	}
	// Contact methods are readable only by their owner, so this also proves the method is the caller's own.
	var kind string
	err := tx.QueryRow(ctx, `SELECT kind FROM contact_method WHERE id = $1::uuid AND user_id = $2::uuid`, in.Method, me).Scan(&kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, bad("contact_method_id is not one of your contact methods")
	}
	if err != nil {
		return nil, 0, bad("contact_method_id is not valid")
	}
	if !reminderKinds[kind] {
		return nil, 0, bad("reminders can go by email, SMS, ntfy, Pushover, Telegram or Slack, not by " + kind)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO shift_reminder_pref (org_id, user_id, minutes_before, contact_method_id, kind)
	    VALUES ($1::uuid, $2::uuid, $3, $4::uuid, $5)
	    ON CONFLICT (org_id, user_id) DO UPDATE SET minutes_before = EXCLUDED.minutes_before, contact_method_id = EXCLUDED.contact_method_id, kind = EXCLUDED.kind`,
		tx.OrgID(), me, in.Minutes, in.Method, kind); err != nil {
		return nil, 0, err
	}
	return map[string]any{"enabled": true, "minutes_before": in.Minutes, "contact_method_id": in.Method, "kind": kind}, http.StatusOK, nil
}

func (s *Server) deleteReminder(ctx context.Context, tx tenancy.TenantTx, me string, _ *http.Request) (any, int, error) {
	_, err := tx.Exec(ctx, `DELETE FROM shift_reminder_pref WHERE user_id = $1::uuid`, me)
	return map[string]string{"status": "off"}, http.StatusOK, err
}
