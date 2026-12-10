package tenancy

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
)

// ErrSSODenied: the identity provider vouched for someone this server has no account for
// (and may not create one), or whose address it did not verify.
var ErrSSODenied = errors.New("no account for this sign-in")

// ErrSSONoAccess: the account exists but belongs to no organization.
var ErrSSONoAccess = errors.New("this account has no access to any organization")

const ssoTicketTTL = 60

// SSOProfile is what an identity provider said about the person signing in.
type SSOProfile struct {
	Issuer, Subject string
	Email, Name     string
	EmailVerified   bool
}

// SSOPolicy says whether a first-time sign-in may create an account, and where.
type SSOPolicy struct {
	AutoCreate bool
	OrgID      string // organization a created account joins
	Role       string // admin, responder or viewer; never owner
}

// SSOLogin resolves a verified identity to a user: a known (issuer, subject) pair, then
// an existing account with the same verified email (linked once, by subject, from then
// on), then a new account if the policy allows. It returns created=true for the last.
func (s *Store) SSOLogin(ctx context.Context, p SSOProfile, pol SSOPolicy) (userID string, created bool, err error) {
	if p.Issuer == "" || p.Subject == "" {
		return "", false, ErrSSODenied
	}
	email := strings.TrimSpace(p.Email)
	var uid *string
	if err := s.pool.QueryRow(ctx, `SELECT sso_resolve($1, $2, $3, $4)::text`, p.Issuer, p.Subject, email, p.EmailVerified).Scan(&uid); err != nil {
		return "", false, err
	}
	if uid == nil {
		if !pol.AutoCreate || !p.EmailVerified || email == "" || pol.OrgID == "" {
			return "", false, ErrSSODenied
		}
		name := strings.TrimSpace(p.Name)
		if name == "" {
			name = email
		}
		var id string
		err := s.pool.QueryRow(ctx, `SELECT sso_create_user($1, $2, $3, $4, $5::uuid, $6)::text`, p.Issuer, p.Subject, email, name, pol.OrgID, pol.Role).Scan(&id)
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "23505" {
			return "", false, ErrSSODenied // the address was claimed between the lookup and the insert
		}
		if err != nil {
			return "", false, err
		}
		return id, true, nil
	}
	orgs, err := s.ListUserOrgs(ctx, *uid)
	if err != nil {
		return "", false, err
	}
	if len(orgs) == 0 {
		return "", false, ErrSSONoAccess
	}
	return *uid, false, nil
}

// SSOTicket makes the one-time code a browser exchanges for a session after a
// single sign-on. It lives sixty seconds and works once.
func (s *Store) SSOTicket(ctx context.Context, userID string) (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	t := base64.RawURLEncoding.EncodeToString(raw)
	_, err := s.pool.Exec(ctx, `SELECT sso_ticket_create($1::uuid, $2, $3)`, userID, tokenHash(t), ssoTicketTTL)
	return t, err
}

// RedeemSSOTicket exchanges a ticket for a session. ErrInvalidChallenge when it is
// unknown, expired or already used.
func (s *Store) RedeemSSOTicket(ctx context.Context, ticket string, ttlSeconds int) (token, userID string, err error) {
	var uid *string
	if err := s.pool.QueryRow(ctx, `SELECT sso_ticket_redeem($1)::text`, tokenHash(ticket)).Scan(&uid); err != nil {
		return "", "", err
	}
	if uid == nil {
		return "", "", ErrInvalidChallenge
	}
	token, err = s.newSession(ctx, *uid, ttlSeconds)
	return token, *uid, err
}
