package oidcauth

import (
	"errors"
	"fmt"
	"strings"
)

// EnvConfig is single sign-on as the operator configured it through the environment.
type EnvConfig struct {
	// Enabled is false when no OIDC variable is set at all.
	Enabled bool
	Config  Config
	// AutoCreate and Role say whether, and as what, a first-time sign-in creates an account.
	AutoCreate bool
	Role       string
	// PasswordLogin is false when the operator turned password sign-in off.
	PasswordLogin bool
}

// FromEnv reads the OPENDUTY_OIDC_* settings. It refuses combinations that would lock people
// out or open the door wider than intended, at startup, where the operator will see it.
//
//	OPENDUTY_OIDC_ISSUER_URL, OPENDUTY_OIDC_CLIENT_ID, OPENDUTY_OIDC_CLIENT_SECRET
//	OPENDUTY_OIDC_SCOPES            extra scopes, space or comma separated
//	OPENDUTY_OIDC_LABEL             text of the sign-in button
//	OPENDUTY_OIDC_ALLOWED_DOMAINS   comma separated email domains; empty means any
//	OPENDUTY_OIDC_AUTO_CREATE       true: first sign-in creates the account (single-organization mode only)
//	OPENDUTY_OIDC_DEFAULT_ROLE      role of created accounts: viewer (default), responder or admin
//	OPENDUTY_OIDC_TRUST_UNVERIFIED_EMAIL  true: accept addresses the provider did not verify
//	OPENDUTY_PASSWORD_LOGIN         false: turn password sign-in off (needs SSO)
func FromEnv(getenv func(string) string, baseURL string, multiTenant bool) (EnvConfig, error) {
	out := EnvConfig{PasswordLogin: true}
	flag := func(k string) (bool, error) {
		switch strings.ToLower(strings.TrimSpace(getenv(k))) {
		case "", "false", "0", "no":
			return false, nil
		case "true", "1", "yes":
			return true, nil
		}
		return false, fmt.Errorf("%s must be true or false", k)
	}
	if v := strings.ToLower(strings.TrimSpace(getenv("OPENDUTY_PASSWORD_LOGIN"))); v != "" {
		switch v {
		case "false", "0", "no":
			out.PasswordLogin = false
		case "true", "1", "yes":
		default:
			return out, errors.New("OPENDUTY_PASSWORD_LOGIN must be true or false")
		}
	}
	issuer := strings.TrimSpace(getenv("OPENDUTY_OIDC_ISSUER_URL"))
	anyOIDC := false
	for _, k := range []string{"OPENDUTY_OIDC_ISSUER_URL", "OPENDUTY_OIDC_CLIENT_ID", "OPENDUTY_OIDC_CLIENT_SECRET", "OPENDUTY_OIDC_ALLOWED_DOMAINS", "OPENDUTY_OIDC_AUTO_CREATE"} {
		if strings.TrimSpace(getenv(k)) != "" {
			anyOIDC = true
		}
	}
	if !anyOIDC {
		if !out.PasswordLogin {
			return out, errors.New("OPENDUTY_PASSWORD_LOGIN=false needs single sign-on configured (OPENDUTY_OIDC_ISSUER_URL and the other OPENDUTY_OIDC_* settings), or nobody could sign in")
		}
		return out, nil
	}
	cid := strings.TrimSpace(getenv("OPENDUTY_OIDC_CLIENT_ID"))
	if issuer == "" || cid == "" {
		return out, errors.New("single sign-on needs both OPENDUTY_OIDC_ISSUER_URL and OPENDUTY_OIDC_CLIENT_ID")
	}
	out.Enabled = true
	out.Config = Config{
		Issuer: issuer, ClientID: cid, ClientSecret: getenv("OPENDUTY_OIDC_CLIENT_SECRET"),
		RedirectURL: strings.TrimRight(baseURL, "/") + CallbackPath,
		Scopes:      splitList(getenv("OPENDUTY_OIDC_SCOPES"), " ,"), Label: strings.TrimSpace(getenv("OPENDUTY_OIDC_LABEL")),
		AllowedDomains: splitList(getenv("OPENDUTY_OIDC_ALLOWED_DOMAINS"), ","),
	}
	var err error
	if out.Config.TrustUnverifiedEmail, err = flag("OPENDUTY_OIDC_TRUST_UNVERIFIED_EMAIL"); err != nil {
		return out, err
	}
	if out.AutoCreate, err = flag("OPENDUTY_OIDC_AUTO_CREATE"); err != nil {
		return out, err
	}
	out.Role = strings.ToLower(strings.TrimSpace(getenv("OPENDUTY_OIDC_DEFAULT_ROLE")))
	if out.Role == "" {
		out.Role = "viewer"
	}
	switch out.Role {
	case "viewer", "responder", "admin":
	default:
		return out, errors.New("OPENDUTY_OIDC_DEFAULT_ROLE must be viewer, responder or admin (an owner cannot be created by sign-in)")
	}
	if out.AutoCreate && multiTenant {
		return out, errors.New("OPENDUTY_OIDC_AUTO_CREATE needs single-organization mode: in a multi-tenant deployment there is no organization for a new account to join")
	}
	return out, nil
}

func splitList(s, seps string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return strings.ContainsRune(seps, r) || r == '\n' || r == '\t' }) {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}
