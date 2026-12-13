package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/slackroom"
	"github.com/openduty/openduty/internal/tenancy"
	"github.com/openduty/openduty/internal/timerq"
)

// incidentRoomOf describes an incident's Slack channel for the incident page: nil when the incident has
// none. A failure is part of it, with the reason, so people can see that coordination is happening
// somewhere else, or that it is not.
func incidentRoomOf(ctx context.Context, tx tenancy.TenantTx, incidentID string) (map[string]any, error) {
	var state, channelID, channelName, lastErr string
	var attempts int
	err := tx.QueryRow(ctx, `SELECT state, coalesce(channel_id,''), coalesce(channel_name,''), attempts, coalesce(last_error,'')
	                           FROM incident_room WHERE incident_id = $1::uuid`, incidentID).Scan(&state, &channelID, &channelName, &attempts, &lastErr)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := map[string]any{"state": state, "attempts": attempts}
	if channelID != "" {
		out["channel"] = channelName
		out["url"] = "https://slack.com/app_redirect?channel=" + channelID
	}
	if lastErr != "" {
		out["error"] = lastErr
	}
	return out, nil
}

// retryIncidentRoom tries again for a room that failed, for example after the Slack app was given the
// missing permission. It carries on from where the failure left off: a channel already made is reused.
func (s *Server) retryIncidentRoom(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	if !s.SlackRooms {
		return nil, 0, conflict("incident channels are not configured on this server")
	}
	var state string
	if err := tx.QueryRow(ctx, `SELECT state FROM incident_room WHERE incident_id = $1::uuid FOR UPDATE`, r.PathValue("id")).Scan(&state); err != nil {
		return nil, 0, notFound("this incident has no Slack channel to retry")
	}
	if state != "failed" {
		return nil, 0, conflict("the channel is " + state + ", not failed")
	}
	if _, err := tx.Exec(ctx, `UPDATE incident_room SET state = 'pending', attempts = 0, last_error = NULL, updated_at = now() WHERE incident_id = $1::uuid`, r.PathValue("id")); err != nil {
		return nil, 0, err
	}
	if _, err := timerq.Schedule(ctx, tx, timerq.Spec{Kind: slackroom.TimerKind, SubjectID: r.PathValue("id"), MaxAttempts: 5, DedupeKey: "room:" + r.PathValue("id")}); err != nil {
		return nil, 0, err
	}
	return map[string]string{"status": "retrying"}, http.StatusAccepted, nil
}
