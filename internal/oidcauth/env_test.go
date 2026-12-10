package oidcauth

import (
	"strings"
	"testing"
)

func envOf(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestFromEnv(t *testing.T) {
	base := map[string]string{"OPENDUTY_OIDC_ISSUER_URL": "https://idp.example", "OPENDUTY_OIDC_CLIENT_ID": "cid"}
	with := func(kv ...string) map[string]string {
		m := map[string]string{}
		for k, v := range base {
			m[k] = v
		}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}
	// Nothing set: off, password on.
	if c, err := FromEnv(envOf(nil), "https://od.example", false); err != nil || c.Enabled || !c.PasswordLogin {
		t.Fatalf("%+v %v", c, err)
	}
	// Minimal.
	c, err := FromEnv(envOf(base), "https://od.example/", false)
	if err != nil || !c.Enabled || c.Config.Issuer != "https://idp.example" || c.Config.ClientID != "cid" ||
		c.Config.RedirectURL != "https://od.example/api/v1/auth/oidc/callback" || !c.PasswordLogin || c.AutoCreate || c.Role != "viewer" ||
		c.Config.TrustUnverifiedEmail || len(c.Config.AllowedDomains) != 0 {
		t.Fatalf("%+v %v", c, err)
	}
	// Everything.
	c, err = FromEnv(envOf(with("OPENDUTY_OIDC_CLIENT_SECRET", "s3", "OPENDUTY_OIDC_SCOPES", "groups, offline_access  roles", "OPENDUTY_OIDC_LABEL", " Sign in with Acme ",
		"OPENDUTY_OIDC_ALLOWED_DOMAINS", "a.test, @b.test ,,", "OPENDUTY_OIDC_AUTO_CREATE", "TRUE", "OPENDUTY_OIDC_DEFAULT_ROLE", "Responder",
		"OPENDUTY_OIDC_TRUST_UNVERIFIED_EMAIL", "yes", "OPENDUTY_PASSWORD_LOGIN", "false")), "https://od.example", false)
	if err != nil {
		t.Fatal(err)
	}
	if c.Config.ClientSecret != "s3" || strings.Join(c.Config.Scopes, "|") != "groups|offline_access|roles" || c.Config.Label != "Sign in with Acme" ||
		strings.Join(c.Config.AllowedDomains, "|") != "a.test|@b.test" || !c.AutoCreate || c.Role != "responder" || !c.Config.TrustUnverifiedEmail || c.PasswordLogin {
		t.Fatalf("%+v", c)
	}
	// Refusals.
	for name, m := range map[string]map[string]string{
		"password off without sso": {"OPENDUTY_PASSWORD_LOGIN": "false"},
		"issuer without client":    {"OPENDUTY_OIDC_ISSUER_URL": "https://idp.example"},
		"client without issuer":    {"OPENDUTY_OIDC_CLIENT_ID": "cid"},
		"only a secret":            {"OPENDUTY_OIDC_CLIENT_SECRET": "x"},
		"bad role":                 with("OPENDUTY_OIDC_DEFAULT_ROLE", "superuser"),
		"owner role":               with("OPENDUTY_OIDC_DEFAULT_ROLE", "owner"),
		"bad auto create":          with("OPENDUTY_OIDC_AUTO_CREATE", "maybe"),
		"bad trust flag":           with("OPENDUTY_OIDC_TRUST_UNVERIFIED_EMAIL", "sure"),
		"bad password flag":        with("OPENDUTY_PASSWORD_LOGIN", "off"),
	} {
		if _, err := FromEnv(envOf(m), "https://od.example", false); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// Account creation needs an organization to join.
	if _, err := FromEnv(envOf(with("OPENDUTY_OIDC_AUTO_CREATE", "true")), "https://od.example", true); err == nil {
		t.Error("auto create accepted in multi-tenant mode")
	}
	if c, err := FromEnv(envOf(with()), "https://od.example", true); err != nil || !c.Enabled {
		t.Errorf("sso without auto create in multi-tenant mode: %+v %v", c, err)
	}
}
