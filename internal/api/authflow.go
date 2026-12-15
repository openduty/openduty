package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/openduty/openduty/internal/oidcauth"
	"github.com/openduty/openduty/internal/tenancy"
)

// SSO is the single sign-on setup. A zero value means it is off.
type SSO struct {
	Provider *oidcauth.Provider
	// AutoCreate lets a first-time sign-in create an account in OrgID with Role.
	AutoCreate bool
	OrgID      string
	Role       string
}

func (s *Server) authRoutes(mux *routeMux) {
	mux.HandleFunc("GET /api/v1/auth/config", s.authConfig)
	mux.HandleFunc("POST /api/v1/auth/login/2fa", s.handleLogin2FA)
	mux.HandleFunc("GET /api/v1/auth/oidc/start", s.oidcStart)
	mux.HandleFunc("GET "+oidcauth.CallbackPath, s.oidcCallback)
	mux.HandleFunc("POST /api/v1/auth/oidc/exchange", s.oidcExchange)

	mux.HandleFunc("GET /api/v1/me/two-factor", s.with(tenancy.ActionRead, s.twoFactorStatus))
	mux.HandleFunc("POST /api/v1/me/two-factor/setup", s.with(tenancy.ActionRead, s.twoFactorSetup))
	mux.HandleFunc("POST /api/v1/me/two-factor/enable", s.with(tenancy.ActionRead, s.twoFactorEnable))
	mux.HandleFunc("POST /api/v1/me/two-factor/recovery-codes", s.with(tenancy.ActionRead, s.twoFactorRegenerate))
	mux.HandleFunc("POST /api/v1/me/two-factor/disable", s.with(tenancy.ActionRead, s.twoFactorDisable))

	mux.HandleFunc("PATCH /api/v1/members/{id}", s.with(tenancy.ActionManage, s.updateMember))
	mux.HandleFunc("DELETE /api/v1/members/{id}", s.with(tenancy.ActionManage, s.removeMember))
	mux.HandleFunc("DELETE /api/v1/members/{id}/two-factor", s.with(tenancy.ActionManage, s.resetMemberTwoFactor))
}

// httpErrCode is httpErr with a machine-readable code, for the few failures a login
// screen has to tell apart (restart, retry, wait).
func httpErrCode(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]string{"error": msg, "code": code})
}

func (s *Server) ssoOn() bool { return s.SSO.Provider != nil }

// authConfig tells a sign-in page what to offer. It is public and holds nothing secret.
func (s *Server) authConfig(w http.ResponseWriter, r *http.Request) {
	open, _ := s.registrationOpen(r.Context())
	out := map[string]any{"password": !s.DisablePasswordLogin, "registration": open && !s.DisablePasswordLogin, "two_factor": s.Store.TwoFactorAvailable(), "sso": map[string]any{"enabled": false}}
	if open && !s.DisablePasswordLogin {
		verify, _ := s.verifyRequired(r.Context())
		out["registration_requires_verification"] = verify
		if s.Captcha != nil {
			out["captcha"] = map[string]any{"enabled": true, "site_key": s.Captcha.SiteKey}
		}
	}
	if s.ssoOn() {
		out["sso"] = map[string]any{"enabled": true, "label": s.SSO.Provider.Label(), "start_url": "/api/v1/auth/oidc/start"}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

// sessionResponse is what a finished sign-in returns.
func (s *Server) sessionResponse(w http.ResponseWriter, r *http.Request, token, uid string) {
	orgs, _ := s.Store.ListUserOrgs(r.Context(), uid)
	if browserRequest(r) {
		s.sessionCookie(w, r, token, s.sessionTTL())
		writeJSON(w, http.StatusOK, map[string]any{"user_id": uid, "orgs": orgs, "show_org_switcher": len(orgs) > 1})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"token": token, "user_id": uid, "orgs": orgs, "show_org_switcher": len(orgs) > 1})
}

func (s *Server) handleLogin2FA(w http.ResponseWriter, r *http.Request) {
	if s.DisablePasswordLogin {
		httpErrCode(w, http.StatusForbidden, "password_disabled", "password sign-in is turned off; use single sign-on")
		return
	}
	var in struct{ Challenge, Code string }
	if !s.decode(w, r, &in) {
		return
	}
	tok, uid, err := s.Store.CompleteLogin(r.Context(), in.Challenge, in.Code, s.sessionTTL())
	if s.secondFactorErr(w, err) {
		return
	}
	s.sessionResponse(w, r, tok, uid)
}

// secondFactorErr answers a failed second-factor check. It reports whether it wrote a response.
func (s *Server) secondFactorErr(w http.ResponseWriter, err error) bool {
	var locked *tenancy.LockedError
	switch {
	case err == nil:
		return false
	case errors.Is(err, tenancy.ErrInvalidChallenge):
		httpErrCode(w, http.StatusUnauthorized, "challenge_expired", "that sign-in has expired; enter your password again")
	case errors.Is(err, tenancy.ErrEmailUnverified):
		httpErrCode(w, http.StatusForbidden, "email_unverified", "confirm your email address first: open the link we sent you, or ask for it again")
	case errors.Is(err, tenancy.ErrInvalidCode):
		httpErrCode(w, http.StatusUnauthorized, "invalid_code", "that code is not right")
	case errors.As(err, &locked):
		w.Header().Set("Retry-After", strconv.Itoa(max(1, int(time.Until(locked.Until).Seconds()))))
		httpErrCode(w, http.StatusTooManyRequests, "locked", "too many wrong codes; try again in a few minutes")
	default:
		s.logger().Error("second factor", "err", err)
		httpErr(w, http.StatusInternalServerError, "internal error")
	}
	return true
}

func (s *Server) logger() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

// ---- single sign-on ----

func (s *Server) secureCookies() bool { return strings.HasPrefix(s.BaseURL, "https://") }

// loginPage is where a browser lands after single sign-on: the app's login screen, or
// the server-rendered one for people on the plain pages.
func loginPage(client string, q url.Values) string {
	base := "/app/login/"
	if client == "web" {
		base = "/login"
	}
	if len(q) == 0 {
		return base
	}
	return base + "?" + q.Encode()
}

func (s *Server) ssoFail(w http.ResponseWriter, r *http.Request, client, reason string) {
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, loginPage(client, url.Values{"sso_error": {reason}}), http.StatusFound)
}

func (s *Server) oidcStart(w http.ResponseWriter, r *http.Request) {
	client := r.URL.Query().Get("client")
	if !s.ssoOn() {
		s.ssoFail(w, r, client, "not_configured")
		return
	}
	to, err := s.SSO.Provider.Start(r.Context(), w, s.secureCookies(), r.URL.Query().Get("next"), client)
	if err != nil {
		s.logger().Warn("sso start", "err", err)
		s.ssoFail(w, r, client, "provider")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, to, http.StatusFound)
}

func (s *Server) oidcCallback(w http.ResponseWriter, r *http.Request) {
	if !s.ssoOn() {
		s.ssoFail(w, r, "", "not_configured")
		return
	}
	res, err := s.SSO.Provider.Callback(r.Context(), w, r, s.secureCookies())
	if err != nil {
		reason := "failed"
		switch {
		case errors.Is(err, oidcauth.ErrState):
			reason = "expired"
		case errors.Is(err, oidcauth.ErrDomain):
			reason = "domain"
		case errors.Is(err, oidcauth.ErrProvider):
			reason = "provider"
		}
		s.logger().Warn("sso callback", "reason", reason, "err", err)
		s.ssoFail(w, r, res.Client, reason)
		return
	}
	pol := tenancy.SSOPolicy{AutoCreate: s.SSO.AutoCreate, OrgID: s.SSO.OrgID, Role: s.SSO.Role}
	uid, created, err := s.Store.SSOLogin(r.Context(), res.Profile, pol)
	switch {
	case errors.Is(err, tenancy.ErrSSODenied):
		s.logger().Info("sso: no account", "issuer", res.Profile.Issuer, "verified", res.Profile.EmailVerified)
		s.ssoFail(w, r, res.Client, "denied")
		return
	case errors.Is(err, tenancy.ErrSSONoAccess):
		s.ssoFail(w, r, res.Client, "no_access")
		return
	case err != nil:
		s.logger().Error("sso login", "err", err)
		s.ssoFail(w, r, res.Client, "failed")
		return
	}
	if created {
		s.logger().Info("sso: account created", "user", uid, "role", s.SSO.Role)
	}
	ticket, err := s.Store.SSOTicket(r.Context(), uid)
	if err != nil {
		s.logger().Error("sso ticket", "err", err)
		s.ssoFail(w, r, res.Client, "failed")
		return
	}
	http.SetCookie(w, &http.Cookie{Name: oidcauth.TicketCookie, Value: ticket, Path: "/", MaxAge: 60, HttpOnly: true, Secure: s.secureCookies(), SameSite: http.SameSiteLaxMode})
	q := url.Values{"sso": {"1"}}
	if res.Next != "" {
		q.Set("next", res.Next)
	}
	dest := loginPage(res.Client, q)
	if res.Client == "web" {
		dest = "/login/sso"
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, dest, http.StatusFound)
}

// oidcExchange swaps the ticket cookie the callback set for a session. The ticket is in a
// cookie, not the request, so it only works from the browser that signed in.
func (s *Server) oidcExchange(w http.ResponseWriter, r *http.Request) {
	c, err := r.Cookie(oidcauth.TicketCookie)
	http.SetCookie(w, &http.Cookie{Name: oidcauth.TicketCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: s.secureCookies(), SameSite: http.SameSiteLaxMode})
	w.Header().Set("Cache-Control", "no-store")
	if err != nil {
		httpErrCode(w, http.StatusUnauthorized, "ticket_expired", "that sign-in has expired; start again")
		return
	}
	tok, uid, err := s.Store.RedeemSSOTicket(r.Context(), c.Value, s.sessionTTL())
	if errors.Is(err, tenancy.ErrInvalidChallenge) {
		httpErrCode(w, http.StatusUnauthorized, "ticket_expired", "that sign-in has expired; start again")
		return
	}
	if errors.Is(err, tenancy.ErrEmailUnverified) {
		httpErrCode(w, http.StatusForbidden, "email_unverified", "confirm your email address first: open the link we sent you, or ask for it again")
		return
	}
	if err != nil {
		httpErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.sessionResponse(w, r, tok, uid)
}

// ---- two-factor, for oneself ----

func (s *Server) twoFactorStatus(ctx context.Context, _ tenancy.TenantTx, userID string, _ *http.Request) (any, int, error) {
	st, err := s.Store.TwoFactorStatus(ctx, userID)
	return st, http.StatusOK, err
}

// twoFactorErr maps store errors onto responses. Wrong codes here are 400, never 401:
// the person is signed in, and a 401 would sign them out.
func twoFactorErr(err error) error {
	var locked *tenancy.LockedError
	switch {
	case errors.Is(err, tenancy.ErrInvalidCode):
		return apiError{http.StatusBadRequest, "that code is not right"}
	case errors.As(err, &locked):
		return apiError{http.StatusTooManyRequests, "too many wrong codes; try again in a few minutes"}
	case errors.Is(err, tenancy.ErrTwoFactorUnavailable):
		return apiError{http.StatusServiceUnavailable, err.Error()}
	case errors.Is(err, tenancy.ErrTwoFactorEnabled), errors.Is(err, tenancy.ErrNoEnrollment):
		return apiError{http.StatusConflict, err.Error()}
	}
	return err
}

func (s *Server) twoFactorSetup(ctx context.Context, tx tenancy.TenantTx, userID string, _ *http.Request) (any, int, error) {
	var email string
	if err := tx.QueryRow(ctx, `SELECT email FROM app_user WHERE id = $1::uuid`, userID).Scan(&email); err != nil {
		return nil, 0, err
	}
	secret, uri, err := s.Store.TwoFactorBegin(ctx, userID, "OpenDuty", email)
	if err != nil {
		return nil, 0, twoFactorErr(err)
	}
	return map[string]string{"secret": secret, "uri": uri}, http.StatusOK, nil
}

type codeBody struct{ Code string }

func (s *Server) twoFactorEnable(ctx context.Context, _ tenancy.TenantTx, userID string, r *http.Request) (any, int, error) {
	var in codeBody
	if err := decodeBody(r, &in); err != nil {
		return nil, 0, err
	}
	codes, err := s.Store.TwoFactorEnable(ctx, userID, in.Code)
	if err != nil {
		return nil, 0, twoFactorErr(err)
	}
	return map[string]any{"recovery_codes": codes}, http.StatusOK, nil
}

func (s *Server) twoFactorRegenerate(ctx context.Context, _ tenancy.TenantTx, userID string, r *http.Request) (any, int, error) {
	var in codeBody
	if err := decodeBody(r, &in); err != nil {
		return nil, 0, err
	}
	codes, err := s.Store.TwoFactorRegenerate(ctx, userID, in.Code)
	if err != nil {
		return nil, 0, twoFactorErr(err)
	}
	return map[string]any{"recovery_codes": codes}, http.StatusOK, nil
}

func (s *Server) twoFactorDisable(ctx context.Context, _ tenancy.TenantTx, userID string, r *http.Request) (any, int, error) {
	var in codeBody
	if err := decodeBody(r, &in); err != nil {
		return nil, 0, err
	}
	if err := s.Store.TwoFactorDisable(ctx, userID, in.Code); err != nil {
		return nil, 0, twoFactorErr(err)
	}
	return map[string]bool{"enabled": false}, http.StatusOK, nil
}

// ---- members ----

var memberRoles = map[string]bool{"viewer": true, "responder": true, "admin": true, "owner": true}

// memberTarget loads a member's role, and refuses an administrator touching an owner.
func (s *Server) memberTarget(ctx context.Context, tx tenancy.TenantTx, caller, target string) (tenancy.Role, error) {
	role, err := tx.RoleOf(ctx, target)
	if err != nil {
		return "", bad("invalid member id")
	}
	if role == "" {
		return "", notFound("member not found")
	}
	if role == tenancy.RoleOwner {
		me, err := tx.RoleOf(ctx, caller)
		if err != nil {
			return "", err
		}
		if !tenancy.Can(me, tenancy.ActionManageOwners) {
			return "", apiError{http.StatusForbidden, "only an owner can change an owner"}
		}
	}
	return role, nil
}

func (s *Server) updateMember(ctx context.Context, tx tenancy.TenantTx, userID string, r *http.Request) (any, int, error) {
	var in struct{ Role string }
	if err := decodeBody(r, &in); err != nil {
		return nil, 0, err
	}
	if !memberRoles[in.Role] {
		return nil, 0, bad("role must be viewer, responder, admin or owner")
	}
	target := r.PathValue("id")
	if _, err := s.memberTarget(ctx, tx, userID, target); err != nil {
		return nil, 0, err
	}
	if in.Role == "owner" {
		me, err := tx.RoleOf(ctx, userID)
		if err != nil {
			return nil, 0, err
		}
		if !tenancy.Can(me, tenancy.ActionManageOwners) {
			return nil, 0, apiError{http.StatusForbidden, "only an owner can make an owner"}
		}
	}
	if err := tx.SetRole(ctx, target, tenancy.Role(in.Role)); err != nil {
		if errors.Is(err, tenancy.ErrLastOwner) {
			return nil, 0, apiError{http.StatusConflict, "an organization needs at least one owner"}
		}
		return nil, 0, err
	}
	return map[string]string{"id": target, "role": in.Role}, http.StatusOK, nil
}

func (s *Server) removeMember(ctx context.Context, tx tenancy.TenantTx, userID string, r *http.Request) (any, int, error) {
	target := r.PathValue("id")
	if _, err := s.memberTarget(ctx, tx, userID, target); err != nil {
		return nil, 0, err
	}
	if target == userID {
		return nil, 0, bad("you cannot remove yourself")
	}
	if err := tx.RemoveMember(ctx, target); err != nil {
		if errors.Is(err, tenancy.ErrLastOwner) {
			return nil, 0, apiError{http.StatusConflict, "an organization needs at least one owner"}
		}
		return nil, 0, err
	}
	return map[string]bool{"removed": true}, http.StatusOK, nil
}

// resetMemberTwoFactor switches two-factor off for someone who lost their device and
// recovery codes. Because two-factor belongs to the person, not the organization, it is
// refused for people who also belong to other organizations: those would be having
// their protection removed by someone with no say over their other accounts.
func (s *Server) resetMemberTwoFactor(ctx context.Context, tx tenancy.TenantTx, userID string, r *http.Request) (any, int, error) {
	target := r.PathValue("id")
	if _, err := s.memberTarget(ctx, tx, userID, target); err != nil {
		return nil, 0, err
	}
	orgs, err := s.Store.ListUserOrgs(ctx, target)
	if err != nil {
		return nil, 0, err
	}
	if len(orgs) > 1 {
		return nil, 0, apiError{http.StatusConflict, "this person belongs to other organizations; they must reset two-factor themselves, or the server's operator can"}
	}
	if err := s.Store.TwoFactorReset(ctx, target); err != nil {
		return nil, 0, err
	}
	return map[string]bool{"reset": true}, http.StatusOK, nil
}
