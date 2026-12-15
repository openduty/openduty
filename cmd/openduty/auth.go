package main

import (
	"bufio"
	"context"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/openduty/openduty/internal/api"
	"github.com/openduty/openduty/internal/oidcauth"
	"github.com/openduty/openduty/internal/tenancy"
)

type ssoSetup struct {
	sso           api.SSO
	passwordLogin bool
}

func ssoLabel(s api.SSO) string {
	if s.Provider == nil {
		return ""
	}
	return s.Provider.Label()
}

// ssoFromEnv builds single sign-on from the OPENDUTY_OIDC_* settings. A bad combination is
// an error, so the operator hears about it at startup instead of finding people locked out.
func ssoFromEnv(ctx context.Context, log *slog.Logger, store *tenancy.Store, baseURL string, multiTenant bool) (ssoSetup, error) {
	ec, err := oidcauth.FromEnv(os.Getenv, baseURL, multiTenant)
	if err != nil {
		return ssoSetup{}, fmt.Errorf("sign-in settings: %w", err)
	}
	out := ssoSetup{passwordLogin: ec.PasswordLogin}
	if !ec.Enabled {
		return out, nil
	}
	p, err := oidcauth.New(ec.Config, []byte(os.Getenv("OPENDUTY_SIGNING_SECRET")))
	if err != nil {
		return ssoSetup{}, fmt.Errorf("sign-in settings: %w", err)
	}
	out.sso = api.SSO{Provider: p, AutoCreate: ec.AutoCreate, Role: ec.Role}
	if ec.AutoCreate {
		org, err := store.EnsureDefaultOrg(ctx)
		if err != nil || org == "" {
			return ssoSetup{}, fmt.Errorf("sign-in settings: no default organization for new accounts to join: %v", err)
		}
		out.sso.OrgID = org
	}
	log.Info("single sign-on enabled", "issuer", ec.Config.Issuer, "auto_create", ec.AutoCreate, "role", ec.Role,
		"domains", len(ec.Config.AllowedDomains), "password_login", ec.PasswordLogin, "redirect_uri", ec.Config.RedirectURL)
	return out, nil
}

// runAuth implements `openduty auth ...`, the operator's way in when someone is locked out.
func runAuth(args []string) int {
	if len(args) == 2 && (args[0] == "reset-2fa" || args[0] == "reset-password") {
		url := os.Getenv("OPENDUTY_DATABASE_URL")
		if url == "" {
			fmt.Fprintln(os.Stderr, "openduty auth: OPENDUTY_DATABASE_URL is required")
			return 2
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		pool, err := pgxpool.New(ctx, url)
		if err != nil {
			fmt.Fprintln(os.Stderr, "openduty auth:", err)
			return 1
		}
		defer pool.Close()
		if args[0] == "reset-password" {
			if info, err := os.Stdin.Stat(); err != nil || info.Mode()&os.ModeCharDevice != 0 {
				fmt.Fprintln(os.Stderr, "pipe the new password on stdin to avoid displaying it in the terminal")
				return 2
			}
			input := bufio.NewScanner(os.Stdin)
			if !input.Scan() {
				fmt.Fprintln(os.Stderr, "pipe the new password on stdin")
				return 2
			}
			if err := tenancy.NewStore(pool).OperatorResetPassword(ctx, args[1], input.Text()); err != nil {
				fmt.Fprintln(os.Stderr, "openduty auth:", err)
				return 1
			}
			fmt.Println("Password changed. Existing sessions revoked.")
			return 0
		}
		ok, err := tenancy.NewStore(pool).TwoFactorResetByEmail(ctx, args[1])
		switch {
		case err != nil:
			fmt.Fprintln(os.Stderr, "openduty auth:", err)
			return 1
		case !ok:
			fmt.Fprintln(os.Stderr, "openduty auth: no user with that email address")
			return 1
		}
		fmt.Printf("two-factor is off for %s; they can sign in with their password and set it up again\n", args[1])
		return 0
	}
	fmt.Fprintln(os.Stderr, "usage: openduty auth reset-2fa EMAIL | reset-password EMAIL < password-file")
	return 2
}
