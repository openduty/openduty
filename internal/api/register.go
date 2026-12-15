package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/openduty/openduty/internal/clientip"
	"github.com/openduty/openduty/internal/subtoken"
	"github.com/openduty/openduty/internal/tenancy"
)

// Stored installation-wide settings. When a switch has nothing stored the operator's startup default applies
// (Server.RegistrationOpen from OPENDUTY_REGISTRATION, Server.RegistrationVerifyEmail from
// OPENDUTY_REGISTRATION_VERIFY_EMAIL), so a fresh install is closed unless asked otherwise.
const (
	settingRegistration   = "registration_open"
	settingVerifyEmail    = "registration_verify_email"
	settingBlockedDomains = "registration_blocked_domains"
	settingQuotaPrefix    = "default_quota_" // + one of tenancy.QuotaKeys
)

func (s *Server) registerRoutes(mux *routeMux) {
	mux.HandleFunc("POST /api/v1/auth/register", s.handleRegister)
	mux.HandleFunc("POST /api/v1/auth/verify", s.handleVerifyEmail)
	mux.HandleFunc("POST /api/v1/auth/verify/resend", s.handleVerifyResend)
	mux.HandleFunc("GET /api/v1/instance/settings", s.instanceAdmin(s.getInstanceSettings))
	mux.HandleFunc("PUT /api/v1/instance/settings", s.instanceAdmin(s.putInstanceSettings))
	mux.HandleFunc("GET /api/v1/instance/admins", s.instanceAdmin(s.listInstanceAdmins))
	mux.HandleFunc("PUT /api/v1/instance/admins", s.instanceAdmin(s.putInstanceAdmin))
	mux.HandleFunc("GET /api/v1/instance/orgs/{id}/quota", s.instanceAdmin(s.getOrgQuota))
	mux.HandleFunc("PUT /api/v1/instance/orgs/{id}/quota", s.instanceAdmin(s.putOrgQuota))
}

// registrationOpen is whether visitors may create accounts right now.
func (s *Server) registrationOpen(ctx context.Context) (bool, error) {
	v, ok, err := s.Store.InstanceSetting(ctx, settingRegistration)
	if err != nil {
		return false, err
	}
	if !ok {
		return s.RegistrationOpen, nil
	}
	return v == "true", nil
}

// RegistrationIsOpen is whether visitors can create accounts right now, for pages outside this package that point to the
// sign-up form. A failure to read the setting counts as closed.
func (s *Server) RegistrationIsOpen(ctx context.Context) bool {
	open, err := s.registrationOpen(ctx)
	return err == nil && open && !s.DisablePasswordLogin
}

// verifyRequired is whether a person who registers must confirm their address before they can sign in.
func (s *Server) verifyRequired(ctx context.Context) (bool, error) {
	v, ok, err := s.Store.InstanceSetting(ctx, settingVerifyEmail)
	if err != nil {
		return false, err
	}
	if !ok {
		return s.RegistrationVerifyEmail, nil
	}
	return v == "true", nil
}

// blockedDomains is the operator's startup list plus the administrator's list from settings.
func (s *Server) blockedDomains(ctx context.Context) ([]string, error) {
	v, _, err := s.Store.InstanceSetting(ctx, settingBlockedDomains)
	if err != nil {
		return nil, err
	}
	out := append([]string(nil), s.RegistrationBlockedDomains...)
	for _, d := range strings.Split(v, "\n") {
		if d = strings.TrimSpace(d); d != "" {
			out = append(out, d)
		}
	}
	return out, nil
}

// domainBlocked reports whether the address's domain, or a parent of it, is on the list.
func domainBlocked(email string, list []string) bool {
	at := strings.LastIndex(email, "@")
	if at < 0 {
		return false
	}
	dom := strings.ToLower(email[at+1:])
	for _, b := range list {
		b = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(b)), "@")
		if b != "" && (dom == b || strings.HasSuffix(dom, "."+b)) {
			return true
		}
	}
	return false
}

var domainShape = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)

// cleanDomains normalises a list typed by an administrator. It refuses anything that is not a domain name.
func cleanDomains(in []string) ([]string, bool) {
	if len(in) > 500 {
		return nil, false
	}
	seen := map[string]bool{}
	var out []string
	for _, d := range in {
		d = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(d)), "@")
		if d == "" {
			continue
		}
		if len(d) > 253 || !domainShape.MatchString(d) {
			return nil, false
		}
		if !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	return out, true
}

// limitKey is the bucket a limit is counted in: a keyed hash, so neither a client address nor an email address is
// stored. Without a signing secret it is a plain hash, which is still not the value itself.
func (s *Server) limitKey(kind, v string) []byte {
	if len(s.Signer.Secret) > 0 {
		return subtoken.Hash(s.Signer.Secret, kind, v)
	}
	h := sha256.Sum256([]byte(kind + "|" + v))
	return h[:]
}

// allow counts one attempt in the shared, database-kept counter. On a refusal it has already answered (429 with
// Retry-After) and returns false.
func (s *Server) allow(w http.ResponseWriter, r *http.Request, kind, v string, limit, windowSeconds int) bool {
	wait, err := s.Store.SignupAllow(r.Context(), s.limitKey(kind, v), limit, windowSeconds)
	if err != nil {
		s.log().Error("sign-up limit", "err", err)
		httpErr(w, http.StatusInternalServerError, "internal error")
		return false
	}
	if wait > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(wait))
		httpErrCode(w, http.StatusTooManyRequests, "rate_limited", "too many attempts; try again later")
		return false
	}
	return true
}

var slugJunk = regexp.MustCompile(`[^a-z0-9]+`)

// orgSlug makes a URL-safe, unique-enough slug: the name's letters and digits plus six random characters. The random
// part means two people choosing the same name never collide, and nobody can guess or squat a name.
func orgSlug(name string) string {
	base := strings.Trim(slugJunk.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if len(base) > 30 {
		base = strings.Trim(base[:30], "-")
	}
	if base == "" {
		base = "team"
	}
	var b [3]byte
	_, _ = rand.Read(b[:])
	return base + "-" + hex.EncodeToString(b[:])
}

func singleLine(s string, max int) (string, bool) {
	s = strings.TrimSpace(s)
	if s == "" || utf8.RuneCountInString(s) > max {
		return "", false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return "", false
		}
	}
	return s, true
}

var emailShape = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)

// Limits on the sign-up routes. Each is counted in the database, so it holds across server processes and restarts.
const (
	signupPerClientMinute = 5  // attempts per client address per minute
	signupPerClientDay    = 40 // and per day
	verifyPerClientHour   = 60 // verification link redemptions per client address per hour
	resendPerClientHour   = 6  // "send it again" requests per client address per hour
	resendPerAddressDay   = 3  // and per email address per day
)

func (s *Server) clientAddr(r *http.Request) string { return clientip.Of(r, s.TrustProxy) }

func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	open, err := s.registrationOpen(ctx)
	if err != nil {
		httpErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	if !open {
		httpErrCode(w, http.StatusForbidden, "registration_closed", "registration is closed on this server; ask an administrator for an invitation")
		return
	}
	if s.DisablePasswordLogin {
		httpErrCode(w, http.StatusForbidden, "password_disabled", "password sign-in is turned off; use single sign-on")
		return
	}
	ip := s.clientAddr(r)
	if !s.allow(w, r, "signup-ip-min", ip, signupPerClientMinute, 60) || !s.allow(w, r, "signup-ip-day", ip, signupPerClientDay, 86400) {
		return
	}
	var in struct {
		Name         string `json:"name"`
		Email        string `json:"email"`
		Password     string `json:"password"`
		Organization string `json:"organization"`
		CaptchaToken string `json:"captcha_token"`
	}
	if !s.decode(w, r, &in) {
		return
	}
	if s.Captcha != nil {
		switch err := s.Captcha.Verify(ctx, in.CaptchaToken, ip); {
		case errors.Is(err, ErrCaptchaFailed):
			httpErrCode(w, http.StatusBadRequest, "captcha_failed", "the check that you are a person was not passed; try again")
			return
		case err != nil:
			s.log().Error("captcha", "err", err)
			httpErrCode(w, http.StatusServiceUnavailable, "captcha_unavailable", "the sign-up check is not available right now; try again later")
			return
		}
	}
	name, ok1 := singleLine(in.Name, 80)
	email, ok2 := singleLine(strings.ToLower(in.Email), 254)
	if !ok1 || !ok2 || !emailShape.MatchString(email) {
		httpErr(w, http.StatusBadRequest, "enter your name and a valid email address")
		return
	}
	blocked, err := s.blockedDomains(ctx)
	if err != nil {
		httpErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	if domainBlocked(email, blocked) {
		httpErrCode(w, http.StatusBadRequest, "email_domain_blocked", "that email domain cannot be used to register; use your work or personal address")
		return
	}
	if len(in.Password) < 8 || len(in.Password) > 200 {
		httpErr(w, http.StatusBadRequest, "the password must be 8 to 200 characters")
		return
	}
	orgName := strings.TrimSpace(in.Organization)
	if orgName == "" {
		orgName = name + "'s team"
	}
	orgName, ok := singleLine(orgName, 80)
	if !ok {
		httpErr(w, http.StatusBadRequest, "the organization name must be 1 to 80 characters")
		return
	}
	verify, err := s.verifyRequired(ctx)
	if err != nil {
		httpErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	if verify && len(s.Signer.Secret) == 0 {
		// Switched on without a signing secret: no link can be made, so nobody could ever finish. Say so.
		httpErrCode(w, http.StatusServiceUnavailable, "verification_unavailable", "registration needs email verification, which is not set up on this server; ask an administrator")
		return
	}
	uid, _, err := s.Store.RegisterAccount(ctx, email, name, in.Password, orgName, orgSlug(orgName), verify)
	if errors.Is(err, tenancy.ErrEmailTaken) {
		httpErrCode(w, http.StatusConflict, "email_taken", "an account with that email already exists; sign in instead")
		return
	}
	if err != nil {
		httpErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	if verify {
		// No session until the address is confirmed. If the message cannot be queued the person can ask for it again.
		if err := s.queueVerification(ctx, uid); err != nil {
			s.log().Error("queue verification", "err", err)
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"verification_required": true, "email": email})
		return
	}
	tok, err := s.Store.Session(ctx, uid, s.sessionTTL())
	if err != nil {
		httpErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.sessionResponse(w, r, tok, uid)
}

// queueVerification puts the "confirm your address" message on the delivery queue. The link is signed and the
// address read when it is sent.
func (s *Server) queueVerification(ctx context.Context, userID string) error {
	return s.Store.QueueAccountVerification(ctx, userID, "Confirm your email address",
		"Someone, hopefully you, created an OpenDuty account with this address. Confirm it to finish setting up. If this was not you, ignore this message: the account cannot be used until the address is confirmed.")
}

// handleVerifyEmail redeems the link from the message. It is a POST that the page sends when the person presses a
// button, so a mail scanner that opens the link cannot confirm anyone. Opening it twice is harmless.
func (s *Server) handleVerifyEmail(w http.ResponseWriter, r *http.Request) {
	if !s.allow(w, r, "verify-ip", s.clientAddr(r), verifyPerClientHour, 3600) {
		return
	}
	var in struct {
		Token string `json:"token"`
	}
	if !s.decode(w, r, &in) {
		return
	}
	uid, ok := subtoken.Verify(s.Signer.Secret, subtoken.VerifyAccount, in.Token)
	if !ok {
		httpErrCode(w, http.StatusBadRequest, "invalid_token", "that link is not valid; ask for a new one")
		return
	}
	changed, err := s.Store.VerifyEmail(r.Context(), uid)
	if err != nil {
		httpErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"verified": true, "already_verified": !changed})
}

// handleVerifyResend sends the confirmation message again. The answer is the same whether or not the address has an
// account waiting, so it cannot be used to find out who is registered.
func (s *Server) handleVerifyResend(w http.ResponseWriter, r *http.Request) {
	if !s.allow(w, r, "resend-ip", s.clientAddr(r), resendPerClientHour, 3600) {
		return
	}
	var in struct {
		Email string `json:"email"`
	}
	if !s.decode(w, r, &in) {
		return
	}
	answer := func() {
		writeJSON(w, http.StatusOK, map[string]any{"sent": true, "message": "if that address is waiting to be confirmed, we have sent the link again"})
	}
	email, ok := singleLine(strings.ToLower(in.Email), 254)
	if !ok || !emailShape.MatchString(email) {
		answer()
		return
	}
	wait, err := s.Store.SignupAllow(r.Context(), s.limitKey("resend-addr", email), resendPerAddressDay, 86400)
	if err != nil {
		httpErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	if wait > 0 || len(s.Signer.Secret) == 0 {
		answer() // one address cannot be mail-bombed; and nothing can be signed without a secret
		return
	}
	uid, err := s.Store.PendingAccountByEmail(r.Context(), email)
	if err != nil {
		httpErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	if uid != "" {
		if err := s.queueVerification(r.Context(), uid); err != nil {
			s.log().Error("queue verification", "err", err)
		}
	}
	answer()
}

// instanceAdmin lets through only people who run the installation (owners of the default organization).
func (s *Server) instanceAdmin(fn func(http.ResponseWriter, *http.Request, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(bearer(r), agentTokenPrefix) {
			httpErr(w, http.StatusForbidden, "forbidden")
			return
		}
		// An administrator of the installation need not belong to any organization, so no organization is asked for.
		uid, ok := s.authenticateUser(w, r)
		if !ok {
			return
		}
		admin, err := s.Store.IsInstanceAdmin(r.Context(), uid)
		if err != nil {
			httpErr(w, http.StatusInternalServerError, "internal error")
			return
		}
		if !admin {
			httpErr(w, http.StatusForbidden, "forbidden")
			return
		}
		fn(w, r, uid)
	}
}

// defaultQuotas are the limits a new organization starts with (absent = unlimited).
func (s *Server) defaultQuotas(ctx context.Context) (map[string]any, error) {
	out := map[string]any{}
	for _, k := range tenancy.QuotaKeys {
		v, ok, err := s.Store.InstanceSetting(ctx, settingQuotaPrefix+k)
		if err != nil {
			return nil, err
		}
		n, perr := strconv.ParseInt(v, 10, 64)
		if ok && perr == nil {
			out[k] = n
		} else {
			out[k] = nil
		}
	}
	return out, nil
}

func (s *Server) instanceSettings(ctx context.Context) (map[string]any, error) {
	open, err := s.registrationOpen(ctx)
	if err != nil {
		return nil, err
	}
	_, stored, err := s.Store.InstanceSetting(ctx, settingRegistration)
	if err != nil {
		return nil, err
	}
	verify, err := s.verifyRequired(ctx)
	if err != nil {
		return nil, err
	}
	_, verifyStored, err := s.Store.InstanceSetting(ctx, settingVerifyEmail)
	if err != nil {
		return nil, err
	}
	v, _, err := s.Store.InstanceSetting(ctx, settingBlockedDomains)
	if err != nil {
		return nil, err
	}
	blocked := []string{}
	for _, d := range strings.Split(v, "\n") {
		if d = strings.TrimSpace(d); d != "" {
			blocked = append(blocked, d)
		}
	}
	quotas, err := s.defaultQuotas(ctx)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"registration_open": open, "registration_default": s.RegistrationOpen, "registration_changed_in_app": stored,
		"registration_verify_email": verify, "registration_verify_default": s.RegistrationVerifyEmail, "registration_verify_changed_in_app": verifyStored,
		// Verification needs a signing secret to make its links, and working email delivery to send them. The first can
		// be seen from here; the second cannot, so the screen says to test it.
		"can_verify_email": len(s.Signer.Secret) > 0,
		"blocked_domains":  blocked, "blocked_domains_from_server": s.RegistrationBlockedDomains,
		"captcha":        s.Captcha != nil,
		"default_quotas": quotas, "quota_keys": tenancy.QuotaKeys,
	}, nil
}

func (s *Server) getInstanceSettings(w http.ResponseWriter, r *http.Request, _ string) {
	out, err := s.instanceSettings(r.Context())
	if err != nil {
		httpErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func boolSetting(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func (s *Server) putInstanceSettings(w http.ResponseWriter, r *http.Request, uid string) {
	var in struct {
		RegistrationOpen        *bool             `json:"registration_open"`
		RegistrationVerifyEmail *bool             `json:"registration_verify_email"`
		BlockedDomains          *[]string         `json:"blocked_domains"`
		DefaultQuotas           map[string]*int64 `json:"default_quotas"`
	}
	if !s.decode(w, r, &in) {
		return
	}
	if in.RegistrationOpen == nil && in.RegistrationVerifyEmail == nil && in.BlockedDomains == nil && in.DefaultQuotas == nil {
		httpErr(w, http.StatusBadRequest, "nothing to change: send registration_open, registration_verify_email, blocked_domains or default_quotas")
		return
	}
	// Check everything before storing anything, so a bad field does not leave the others half applied.
	var domains []string
	if in.BlockedDomains != nil {
		var ok bool
		if domains, ok = cleanDomains(*in.BlockedDomains); !ok {
			httpErr(w, http.StatusBadRequest, "blocked_domains must be domain names such as mailinator.com, at most 500")
			return
		}
	}
	for k, v := range in.DefaultQuotas {
		known := false
		for _, q := range tenancy.QuotaKeys {
			known = known || q == k
		}
		if !known {
			httpErr(w, http.StatusBadRequest, "default_quotas: unknown limit "+strconv.Quote(k)+"; use services, checks or members")
			return
		}
		if v != nil && (*v < 0 || *v > 999_999_999) {
			httpErr(w, http.StatusBadRequest, "default_quotas."+k+" must be between 0 and 999999999, or null for no limit")
			return
		}
	}
	if in.RegistrationVerifyEmail != nil && *in.RegistrationVerifyEmail && len(s.Signer.Secret) == 0 {
		httpErrCode(w, http.StatusBadRequest, "signing_secret_missing", "email verification needs OPENDUTY_SIGNING_SECRET on the server, to sign the links it sends")
		return
	}
	ctx := r.Context()
	set := func(k, v string) bool {
		if err := s.Store.SetInstanceSetting(ctx, k, v, uid); err != nil {
			httpErr(w, http.StatusInternalServerError, "internal error")
			return false
		}
		return true
	}
	if in.RegistrationOpen != nil && !set(settingRegistration, boolSetting(*in.RegistrationOpen)) {
		return
	}
	if in.RegistrationVerifyEmail != nil && !set(settingVerifyEmail, boolSetting(*in.RegistrationVerifyEmail)) {
		return
	}
	if in.BlockedDomains != nil && !set(settingBlockedDomains, strings.Join(domains, "\n")) {
		return
	}
	for k, v := range in.DefaultQuotas {
		val := "" // not a number: unlimited
		if v != nil {
			val = strconv.FormatInt(*v, 10)
		}
		if !set(settingQuotaPrefix+k, val) {
			return
		}
	}
	s.getInstanceSettings(w, r, uid)
}

// ---- the people who run the installation ----

func (s *Server) listInstanceAdmins(w http.ResponseWriter, r *http.Request, _ string) {
	as, err := s.Store.InstanceAdmins(r.Context())
	if err != nil {
		httpErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	out := make([]map[string]string, 0, len(as))
	for _, a := range as {
		out = append(out, map[string]string{"id": a.ID, "email": a.Email, "name": a.Name})
	}
	writeJSON(w, http.StatusOK, map[string]any{"admins": out})
}

// putInstanceAdmin names someone as an administrator of the installation, or takes it away. The person must already
// have an account. The last administrator cannot be removed.
func (s *Server) putInstanceAdmin(w http.ResponseWriter, r *http.Request, _ string) {
	var in struct {
		Email string `json:"email"`
		Admin *bool  `json:"admin"`
	}
	if !s.decode(w, r, &in) {
		return
	}
	email, ok := singleLine(strings.ToLower(in.Email), 254)
	if !ok || in.Admin == nil {
		httpErr(w, http.StatusBadRequest, "email and admin (true or false) are required")
		return
	}
	id, err := s.Store.FindAccount(r.Context(), email)
	if err != nil {
		httpErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	if id == "" {
		httpErrCode(w, http.StatusNotFound, "no_account", "there is no account with that email address")
		return
	}
	switch err := s.Store.SetInstanceAdmin(r.Context(), id, *in.Admin); {
	case errors.Is(err, tenancy.ErrLastAdmin):
		httpErrCode(w, http.StatusConflict, "last_admin", "an installation needs at least one administrator; name another one first")
		return
	case err != nil:
		httpErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.listInstanceAdmins(w, r, "")
}

// ---- limits for one organization ----

func (s *Server) getOrgQuota(w http.ResponseWriter, r *http.Request, _ string) {
	q, err := s.Store.OrgQuotas(r.Context(), r.PathValue("id"))
	if err != nil {
		httpErr(w, http.StatusBadRequest, "not a valid organization id")
		return
	}
	out := map[string]any{}
	for _, k := range tenancy.QuotaKeys {
		if v, ok := q[k]; ok {
			out[k] = v
		} else {
			out[k] = nil
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"limits": out})
}

// putOrgQuota sets limits for one organization: a number sets it, null removes it (no limit), and a limit that is not
// mentioned is left alone. A limit below what the organization already has stops it adding more; it removes nothing.
func (s *Server) putOrgQuota(w http.ResponseWriter, r *http.Request, _ string) {
	var in map[string]*int64
	if !s.decode(w, r, &in) || len(in) == 0 {
		if len(in) == 0 {
			httpErr(w, http.StatusBadRequest, "send one or more of services, checks, members, each a number or null")
		}
		return
	}
	for k, v := range in {
		known := false
		for _, q := range tenancy.QuotaKeys {
			known = known || q == k
		}
		if !known || (v != nil && (*v < 0 || *v > 999_999_999)) {
			httpErr(w, http.StatusBadRequest, "limits are services, checks and members, each 0 to 999999999 or null")
			return
		}
	}
	id := r.PathValue("id")
	for k, v := range in {
		switch err := s.Store.SetOrgQuota(r.Context(), id, k, v); {
		case errors.Is(err, tenancy.ErrNoAccount):
			httpErrCode(w, http.StatusNotFound, "no_org", "there is no organization with that id")
			return
		case err != nil:
			httpErr(w, http.StatusBadRequest, "not a valid organization id")
			return
		}
	}
	s.getOrgQuota(w, r, "")
}
