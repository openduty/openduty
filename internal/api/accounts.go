package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/openduty/openduty/internal/tenancy"
)

func (s *Server) accountRoutes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/members/invites", s.with(tenancy.ActionManage, s.pendingInvites))
	mux.HandleFunc("DELETE /api/v1/member-invites/{id}", s.with(tenancy.ActionManage, s.cancelInvite))
	mux.HandleFunc("POST /api/v1/members/invites", s.with(tenancy.ActionManage, s.inviteMember))
	mux.HandleFunc("POST /api/v1/auth/invite", s.acceptInvite)
	mux.HandleFunc("POST /api/v1/auth/forgot-password", s.forgotPassword)
	mux.HandleFunc("POST /api/v1/auth/reset-password", s.password)
	mux.HandleFunc("POST /api/v1/me/password", s.password)
}

func (s *Server) inviteMember(ctx context.Context, tx tenancy.TenantTx, uid string, r *http.Request) (any, int, error) {
	var in struct {
		Email, Role string
		Send        bool `json:"send_email"`
	}
	if decodeBody(r, &in) != nil {
		return nil, 0, bad("enter an email and role")
	}
	email, ok := singleLine(strings.ToLower(in.Email), 254)
	if !ok || !emailShape.MatchString(email) || (in.Role != "admin" && in.Role != "responder" && in.Role != "viewer") {
		return nil, 0, bad("enter a valid email and role")
	}
	token := newToken("odi_")
	digest := sha256.Sum256([]byte(token))
	var id string
	if err := tx.QueryRow(ctx, `INSERT INTO member_invite(org_id,issuer,email,role,token_hash) VALUES($1,$2,$3,$4,$5)
 ON CONFLICT(org_id,email) DO UPDATE SET id=excluded.id,issuer=excluded.issuer,role=excluded.role,token_hash=excluded.token_hash,expires_at=excluded.expires_at,delivery_token=NULL RETURNING id::text`, tx.OrgID(), uid, email, in.Role, digest[:]).Scan(&id); err != nil {
		return nil, 0, err
	}
	if err := tx.Audit(ctx, "user:"+uid, "member_invite.create", id, map[string]any{"role": in.Role, "email_delivery": in.Send}); err != nil {
		return nil, 0, err
	}
	if in.Send {
		blob, err := s.Store.SealOutbound("invite/"+tx.OrgID()+"/"+id, []byte(token), 48*time.Hour)
		if err != nil {
			return nil, 0, bad("set OPENDUTY_SIGNING_SECRET on core and notify")
		}
		if _, err := tx.Exec(ctx, `UPDATE member_invite SET delivery_token=$2 WHERE id=$1`, id, blob); err != nil {
			return nil, 0, err
		}
		_, err = tx.Exec(ctx, `INSERT INTO notification(org_id,purpose,kind,urgency,idempotency_key,send_after,subject,message) VALUES($1,'member_invite','email','low',$2,now(),$3,'Invitation')`, tx.OrgID(), "invite:"+id, id)
		return map[string]any{"id": id, "queued": true}, 201, err
	}
	return map[string]string{"id": id, "url": strings.TrimRight(s.BaseURL, "/") + "/app/account/#invite=" + token}, 201, nil
}

func (s *Server) pendingInvites(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	var result json.RawMessage
	err := tx.QueryRow(ctx, `SELECT coalesce(json_agg(t),'[]') FROM (SELECT i.id,i.email,i.role,i.expires_at,coalesce(n.state,'link') state FROM member_invite i LEFT JOIN notification n ON n.org_id=i.org_id AND n.idempotency_key='invite:'||i.id::text WHERE i.expires_at>now() ORDER BY i.email) t`).Scan(&result)
	return map[string]any{"invites": result}, 200, err
}
func (s *Server) cancelInvite(ctx context.Context, tx tenancy.TenantTx, _ string, r *http.Request) (any, int, error) {
	id, err := validID(r, "invitation")
	if err != nil {
		return nil, 0, err
	}
	tag, err := tx.Exec(ctx, "DELETE FROM member_invite WHERE id=$1", id)
	if err != nil {
		return nil, 0, err
	}
	if tag.RowsAffected() == 0 {
		return nil, 0, notFound("invitation not found")
	}
	_, err = tx.Exec(ctx, `UPDATE notification SET state='cancelled' WHERE purpose='member_invite' AND subject=$1 AND state='pending'`, id)
	return map[string]bool{"cancelled": true}, 200, err
}

func (s *Server) acceptInvite(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token, Name, Password string
		Existing              bool
	}
	if !s.decode(w, r, &in) {
		return
	}
	if !s.allow(w, r, "invite", s.clientAddr(r), 30, 600) {
		return
	}
	var uid string
	if in.Existing {
		var ok bool
		uid, ok = s.authenticateUser(w, r)
		if !ok {
			return
		}
	} else {
		name, ok := singleLine(in.Name, 80)
		if !ok || s.DisablePasswordLogin || len(in.Password) < 8 || len(in.Password) > 200 {
			httpErr(w, 400, "enter a name and a password of 8 to 200 bytes or sign in first")
			return
		}
		in.Name = name
	}
	org, err := s.Store.AcceptInvite(r.Context(), in.Token, uid, in.Name, in.Password)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	if org == "" {
		httpErr(w, 400, "invitation invalid or expired, or account mismatch. Existing users must sign in with the invited address first.")
		return
	}
	writeJSON(w, 200, map[string]string{"org_id": org})
}

func (s *Server) forgotPassword(w http.ResponseWriter, r *http.Request) {
	var in struct{ Email string }
	if !s.decode(w, r, &in) || !s.allow(w, r, "forgot-ip", s.clientAddr(r), 20, 3600) {
		return
	}
	email := strings.ToLower(strings.TrimSpace(in.Email))
	if !s.DisablePasswordLogin && len(email) <= 254 && emailShape.MatchString(email) {
		wait, err := s.Store.SignupAllow(r.Context(), s.limitKey("forgot-address", email), 3, 3600)
		if err == nil && wait == 0 {
			err = s.Store.QueuePasswordReset(r.Context(), email)
		}
		if err != nil {
			s.log().Error("password reset queue failed", "err", err)
		}
	}
	w.WriteHeader(http.StatusAccepted)
}

func (s *Server) password(w http.ResponseWriter, r *http.Request) {
	var uid string
	change := r.URL.Path == "/api/v1/me/password"
	if change {
		var ok bool
		uid, ok = s.authenticateUser(w, r)
		if !ok {
			return
		}
	}
	if s.DisablePasswordLogin {
		httpErr(w, 403, "password sign-in disabled")
		return
	}
	var in struct{ Token, Current, Password string }
	if !s.decode(w, r, &in) || !s.allow(w, r, "password", s.clientAddr(r), 20, 600) {
		return
	}
	if len(in.Password) < 8 || len(in.Password) > 200 {
		httpErr(w, 400, "use a password of 8 to 200 bytes")
		return
	}
	var err error
	if change {
		if !s.allow(w, r, "change-user", uid, 8, 600) {
			return
		}
		err = s.Store.ChangePassword(r.Context(), uid, in.Current, in.Password)
	} else {
		err = s.Store.ResetPassword(r.Context(), in.Token, in.Password)
	}
	if errors.Is(err, tenancy.ErrInvalidCredentials) {
		httpErr(w, 400, "incorrect current password or expired reset link")
		return
	}
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	if browserRequest(r) {
		s.sessionCookie(w, r, "", -1)
	}
	w.WriteHeader(204)
}
