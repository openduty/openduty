package tenancy

import (
	"context"
	"errors"
)

type Role string

const (
	RoleOwner     Role = "owner"
	RoleAdmin     Role = "admin"
	RoleResponder Role = "responder"
	RoleViewer    Role = "viewer"
)

var roleRank = map[Role]int{RoleViewer: 1, RoleResponder: 2, RoleAdmin: 3, RoleOwner: 4}

// Action is a coarse permission. Fine-grained RBAC lives in core later; this
// is the floor every role check builds on.
type Action string

const (
	ActionRead         Action = "read"          // viewer+
	ActionRespond      Action = "respond"       // responder+: ack, resolve, snooze
	ActionManage       Action = "manage"        // admin+: services, schedules, policies, members
	ActionManageOwners Action = "manage_owners" // owner only: promote/demote owners, delete org
)

var minRole = map[Action]Role{
	ActionRead: RoleViewer, ActionRespond: RoleResponder, ActionManage: RoleAdmin, ActionManageOwners: RoleOwner,
}

// Can reports whether role may perform action. Unknown roles/actions are denied.
func Can(role Role, a Action) bool {
	need, ok := minRole[a]
	r := roleRank[role]
	return ok && r != 0 && r >= roleRank[need]
}

var ErrLastOwner = errors.New("an org must keep at least one owner")

// RoleOf returns the user's role in the transaction's org ("" if not a member).
func (t TenantTx) RoleOf(ctx context.Context, userID string) (Role, error) {
	var r string
	rows, err := t.Query(ctx, `SELECT role FROM membership WHERE user_id = $1::uuid`, userID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	if rows.Next() {
		if err := rows.Scan(&r); err != nil {
			return "", err
		}
	}
	return Role(r), rows.Err()
}

// SetRole changes a member's role, refusing to demote the last owner.
func (t TenantTx) SetRole(ctx context.Context, userID string, role Role) error {
	if roleRank[role] == 0 {
		return errors.New("unknown role")
	}
	// Lock all owner rows so two concurrent demotions cannot both pass the check.
	var owners int
	if err := t.QueryRow(ctx, `SELECT count(*) FROM (SELECT 1 FROM membership WHERE role = 'owner' FOR UPDATE) o`).Scan(&owners); err != nil {
		return err
	}
	cur, err := t.RoleOf(ctx, userID)
	if err != nil {
		return err
	}
	if cur == RoleOwner && role != RoleOwner && owners <= 1 {
		return ErrLastOwner
	}
	_, err = t.Exec(ctx, `UPDATE membership SET role = $2 WHERE user_id = $1::uuid`, userID, string(role))
	return err
}

// RemoveMember removes a member, refusing to remove the last owner.
func (t TenantTx) RemoveMember(ctx context.Context, userID string) error {
	var owners int
	if err := t.QueryRow(ctx, `SELECT count(*) FROM (SELECT 1 FROM membership WHERE role = 'owner' FOR UPDATE) o`).Scan(&owners); err != nil {
		return err
	}
	cur, err := t.RoleOf(ctx, userID)
	if err != nil {
		return err
	}
	if cur == RoleOwner && owners <= 1 {
		return ErrLastOwner
	}
	_, err = t.Exec(ctx, `DELETE FROM membership WHERE user_id = $1::uuid`, userID)
	return err
}

// Quota returns the org's limit for key; ok=false means unlimited (the
// self-hosted default).
func (t TenantTx) Quota(ctx context.Context, key string) (limit int64, ok bool, err error) {
	rows, err := t.Query(ctx, `SELECT limit_value FROM org_quota WHERE key = $1`, key)
	if err != nil {
		return 0, false, err
	}
	defer rows.Close()
	if rows.Next() {
		if err := rows.Scan(&limit); err != nil {
			return 0, false, err
		}
		ok = true
	}
	return limit, ok, rows.Err()
}
