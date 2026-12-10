package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/openduty/openduty/internal/relay"
	"github.com/openduty/openduty/internal/tenancy"
)

func (s *Server) deviceRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/me/devices", s.with(tenancy.ActionRead, s.registerDevice))
	mux.HandleFunc("DELETE /api/v1/me/devices/{id}", s.with(tenancy.ActionRead, s.unregisterDevice))
}

// registerDevice is what a mobile app calls after it obtains an APNs/FCM
// token. The token goes to the relay; this instance keeps only the opaque
// handle, as an ordinary "push" contact method.
func (s *Server) registerDevice(ctx context.Context, tx tenancy.TenantTx, userID string, r *http.Request) (any, int, error) {
	if s.Push == nil {
		return nil, 0, apiError{http.StatusServiceUnavailable, "push is not configured on this instance"}
	}
	var in struct{ Platform, Token string }
	if err := decodeBody(r, &in); err != nil || (in.Platform != "apns" && in.Platform != "fcm") || len(in.Token) < 8 || len(in.Token) > 4096 {
		return nil, 0, bad("platform (apns|fcm) and token are required")
	}
	handle, err := s.Push.AddDevice(ctx, in.Platform, in.Token)
	if err != nil {
		s.log().Warn("push relay: add device failed", "err", err)
		return nil, 0, apiError{http.StatusBadGateway, "the push relay did not accept the device"}
	}
	var id string
	if err := tx.QueryRow(ctx, `INSERT INTO contact_method (user_id, kind, address) VALUES ($1::uuid,'push',$2) RETURNING id::text`, userID, handle).Scan(&id); err != nil {
		_ = s.Push.RemoveDevice(ctx, handle) // do not leave an orphan at the relay
		return nil, 0, err
	}
	return map[string]any{"contact_method_id": id, "note": "push is never your only contact method: add a rule for another kind first"}, http.StatusCreated, nil
}

func (s *Server) unregisterDevice(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	var handle string
	if err := tx.QueryRow(ctx, `SELECT address FROM contact_method WHERE id = $1::uuid AND kind = 'push'`, r.PathValue("id")).Scan(&handle); err != nil {
		return nil, 0, notFound("device not found")
	}
	if s.Push != nil {
		if err := s.Push.RemoveDevice(ctx, handle); err != nil && !errors.Is(err, relay.ErrDeviceGone) {
			return nil, 0, apiError{http.StatusBadGateway, "the push relay could not remove the device"}
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM contact_method WHERE id = $1::uuid`, r.PathValue("id")); err != nil {
		return nil, 0, err
	}
	return map[string]string{"status": "deleted"}, http.StatusOK, nil
}
