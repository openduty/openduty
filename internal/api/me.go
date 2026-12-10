package api

import (
	"context"
	"net/http"

	"github.com/openduty/openduty/internal/tenancy"
)

func (s *Server) meRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/me", s.with(tenancy.ActionRead, s.getMe))
	mux.HandleFunc("GET /api/v1/members", s.with(tenancy.ActionRead, s.listMembers))
}

// getMe tells a client who it is in the selected org, so a UI can hide what the
// role cannot do. The server still enforces every action.
func (s *Server) getMe(ctx context.Context, tx tenancy.TenantTx, userID string, _ *http.Request) (any, int, error) {
	var name, email string
	if err := tx.QueryRow(ctx, `SELECT name, email FROM app_user WHERE id = $1::uuid`, userID).Scan(&name, &email); err != nil {
		return nil, 0, err
	}
	role, err := tx.RoleOf(ctx, userID)
	if err != nil {
		return nil, 0, err
	}
	orgs, err := s.Store.ListUserOrgs(ctx, userID)
	if err != nil {
		return nil, 0, err
	}
	orgList := make([]map[string]string, 0, len(orgs))
	for _, o := range orgs {
		orgList = append(orgList, map[string]string{"id": o.ID, "name": o.Name, "slug": o.Slug, "role": string(o.Role)})
	}
	return map[string]any{
		"user":   map[string]string{"id": userID, "name": name, "email": email},
		"org_id": tx.OrgID(), "role": string(role), "orgs": orgList,
		"can": map[string]bool{
			"respond": tenancy.Can(role, tenancy.ActionRespond),
			"manage":  tenancy.Can(role, tenancy.ActionManage),
		},
	}, http.StatusOK, nil
}

func (s *Server) listMembers(ctx context.Context, tx tenancy.TenantTx, _ string, _ *http.Request) (any, int, error) {
	rows, err := tx.Query(ctx, `SELECT u.id::text, u.name, u.email, m.role FROM membership m JOIN app_user u ON u.id = m.user_id ORDER BY u.name`)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []map[string]string{}
	for rows.Next() {
		var id, name, email, role string
		if err := rows.Scan(&id, &name, &email, &role); err != nil {
			return nil, 0, err
		}
		out = append(out, map[string]string{"id": id, "name": name, "email": email, "role": role})
	}
	return map[string]any{"members": out}, http.StatusOK, rows.Err()
}
