package api

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"strings"

	"github.com/openduty/openduty/internal/tenancy"
)

func (s *Server) accountRoutes(mux *routeMux) {
	mux.HandleFunc("POST /api/v1/members/invites", s.with(tenancy.ActionManage, s.inviteMember))
	mux.HandleFunc("POST /api/v1/auth/invite", s.acceptInvite)
	mux.HandleFunc("POST /api/v1/auth/forgot-password", s.forgotPassword)
	mux.HandleFunc("POST /api/v1/auth/reset-password", s.password)
	mux.HandleFunc("POST /api/v1/me/password", s.password)
}

func (s *Server) inviteMember(ctx context.Context, tx tenancy.TenantTx, uid string, r *http.Request) (any, int, error) {
	var in struct{ Email, Role string }
	if decodeBody(r, &in) != nil {
		return nil, 0, bad("enter an email and role")
	}
	email, ok := singleLine(strings.ToLower(in.Email), 254)
	if !ok || !emailShape.MatchString(email) || (in.Role != "admin" && in.Role != "responder" && in.Role != "viewer") {
		return nil, 0, bad("enter a valid email and role")
	}
	token := newToken("odi_")
	digest := sha256.Sum256([]byte(token))
	_, err := tx.Exec(ctx, `INSERT INTO member_invite(org_id,issuer,email,role,token_hash) VALUES($1,$2,$3,$4,$5)
 ON CONFLICT(org_id,email) DO UPDATE SET issuer=excluded.issuer,role=excluded.role,token_hash=excluded.token_hash,expires_at=excluded.expires_at`, tx.OrgID(), uid, email, in.Role, digest[:])
	return map[string]string{"url": strings.TrimRight(s.BaseURL, "/") + "/app/account/#invite=" + token}, 201, err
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
