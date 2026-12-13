package api

import (
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/tenancy"
)

// getCheckArtifact serves a stored screenshot to a signed-in responder or above. A viewer cannot read it: a
// picture of a failing page can show whatever the page showed. It is sent as an image that cannot run
// anything, is never cached by a shared cache, and a person of another organization sees "not found".
func (s *Server) getCheckArtifact(w http.ResponseWriter, r *http.Request) {
	userID, orgID, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	var body []byte
	var ctype string
	err := s.Store.InTenant(r.Context(), orgID, userID, func(tx tenancy.TenantTx) error {
		role, err := tx.RoleOf(r.Context(), userID)
		if err != nil {
			return err
		}
		if !tenancy.Can(role, tenancy.ActionRespond) {
			return apiError{http.StatusForbidden, "forbidden"}
		}
		e := tx.QueryRow(r.Context(), `SELECT content, content_type FROM check_artifact WHERE id = $2::uuid AND check_id = $1::uuid`,
			r.PathValue("id"), r.PathValue("aid")).Scan(&body, &ctype)
		if errors.Is(e, pgx.ErrNoRows) {
			return notFound("artifact not found")
		}
		if e != nil {
			return notFound("artifact not found") // a malformed id
		}
		return nil
	})
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", ctype)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "private, no-store")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("Content-Disposition", "inline; filename=\"screenshot.png\"")
	_, _ = w.Write(body)
}
