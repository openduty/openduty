package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/openduty/openduty/internal/tenancy"
)

// settingRegistration is the stored installation-wide switch. When nothing is stored the operator's startup default
// (Server.RegistrationOpen, from OPENDUTY_REGISTRATION) applies, so a fresh install is closed unless asked otherwise.
const settingRegistration = "registration_open"

func (s *Server) registerRoutes(mux *routeMux) {
	mux.HandleFunc("POST /api/v1/auth/register", s.handleRegister)
	mux.HandleFunc("GET /api/v1/instance/settings", s.instanceAdmin(s.getInstanceSettings))
	mux.HandleFunc("PUT /api/v1/instance/settings", s.instanceAdmin(s.putInstanceSettings))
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

// regLimit is how many sign-ups one address may attempt per minute.
const regLimit = 5

func clientHost(r *http.Request) string {
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return h
}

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
	if ok, wait := s.regRL.allow("register:"+clientHost(r), regLimit, time.Now()); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		httpErrCode(w, http.StatusTooManyRequests, "rate_limited", "too many attempts; try again in a minute")
		return
	}
	var in struct{ Name, Email, Password, Organization string }
	if !s.decode(w, r, &in) {
		return
	}
	name, ok1 := singleLine(in.Name, 80)
	email, ok2 := singleLine(strings.ToLower(in.Email), 254)
	if !ok1 || !ok2 || !emailShape.MatchString(email) {
		httpErr(w, http.StatusBadRequest, "enter your name and a valid email address")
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
	uid, _, err := s.Store.RegisterAccount(ctx, email, name, in.Password, orgName, orgSlug(orgName))
	if errors.Is(err, tenancy.ErrEmailTaken) {
		httpErrCode(w, http.StatusConflict, "email_taken", "an account with that email already exists; sign in instead")
		return
	}
	if err != nil {
		httpErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	tok, err := s.Store.Session(ctx, uid, s.sessionTTL())
	if err != nil {
		httpErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.sessionResponse(w, r, tok, uid)
}

// instanceAdmin lets through only people who run the installation (owners of the default organization).
func (s *Server) instanceAdmin(fn func(http.ResponseWriter, *http.Request, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(bearer(r), agentTokenPrefix) {
			httpErr(w, http.StatusForbidden, "forbidden")
			return
		}
		uid, _, ok := s.authenticate(w, r)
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

func (s *Server) instanceSettings(ctx context.Context) (map[string]any, error) {
	open, err := s.registrationOpen(ctx)
	if err != nil {
		return nil, err
	}
	_, stored, err := s.Store.InstanceSetting(ctx, settingRegistration)
	if err != nil {
		return nil, err
	}
	return map[string]any{"registration_open": open, "registration_default": s.RegistrationOpen, "registration_changed_in_app": stored}, nil
}

func (s *Server) getInstanceSettings(w http.ResponseWriter, r *http.Request, _ string) {
	out, err := s.instanceSettings(r.Context())
	if err != nil {
		httpErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) putInstanceSettings(w http.ResponseWriter, r *http.Request, uid string) {
	var in struct {
		RegistrationOpen *bool `json:"registration_open"`
	}
	if !s.decode(w, r, &in) {
		return
	}
	if in.RegistrationOpen == nil {
		httpErr(w, http.StatusBadRequest, "registration_open is required")
		return
	}
	v := "false"
	if *in.RegistrationOpen {
		v = "true"
	}
	if err := s.Store.SetInstanceSetting(r.Context(), settingRegistration, v, uid); err != nil {
		httpErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.getInstanceSettings(w, r, uid)
}
