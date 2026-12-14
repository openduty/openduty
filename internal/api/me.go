package api

import (
	"context"
	"net/http"

	"github.com/openduty/openduty/internal/tenancy"
)

func (s *Server) meRoutes(mux *routeMux) {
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
	admin, err := s.Store.IsInstanceAdmin(ctx, userID)
	if err != nil {
		return nil, 0, err
	}
	return map[string]any{
		"instance_admin": admin,
		"user":           map[string]string{"id": userID, "name": name, "email": email},
		"org_id":         tx.OrgID(), "role": string(role), "orgs": orgList,
		"can": map[string]bool{
			"respond": tenancy.Can(role, tenancy.ActionRespond),
			"manage":  tenancy.Can(role, tenancy.ActionManage),
		},
	}, http.StatusOK, nil
}

func (s *Server) listMembers(ctx context.Context, tx tenancy.TenantTx, userID string, _ *http.Request) (any, int, error) {
	rows, err := tx.Query(ctx, `SELECT u.id::text, u.name, u.email, m.role FROM membership m JOIN app_user u ON u.id = m.user_id ORDER BY u.name`)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []map[string]any{}
	ids := []string{}
	for rows.Next() {
		var id, name, email, role string
		if err := rows.Scan(&id, &name, &email, &role); err != nil {
			return nil, 0, err
		}
		out = append(out, map[string]any{"id": id, "name": name, "email": email, "role": role})
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	rows.Close()
	// Who has two-factor on is for the people who can reset it.
	if me, err := tx.RoleOf(ctx, userID); err == nil && tenancy.Can(me, tenancy.ActionManage) {
		on, err := s.Store.TwoFactorEnabledAmong(ctx, ids)
		if err != nil {
			return nil, 0, err
		}
		for _, m := range out {
			m["two_factor"] = on[m["id"].(string)]
		}
	}
	return map[string]any{"members": out}, http.StatusOK, nil
}
