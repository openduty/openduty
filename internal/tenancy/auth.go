package tenancy

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/crypto/argon2"
)

// ErrInvalidCredentials is returned for any login failure, whether the user
// is unknown or the password is wrong, so callers cannot enumerate accounts.
var ErrInvalidCredentials = errors.New("invalid credentials")

// ErrEmailUnverified means the password was right but the account registered itself and has not confirmed its
// address yet, so no session is given. It is only returned after the password is proven, so it cannot be used to find
// out which addresses have accounts.
var ErrEmailUnverified = errors.New("email address not verified")

// ErrQuotaExceeded means an organization has reached a limit the operator set for it.
var ErrQuotaExceeded = errors.New("organization quota exceeded")

// ErrLastAdmin means a change would leave the installation with no administrator.
var ErrLastAdmin = errors.New("an installation needs at least one administrator")

// ErrNoAccount means there is no account with that address.
var ErrNoAccount = errors.New("no such account")

// Application-defined SQLSTATEs raised by the database (migration 0058).
const (
	sqlstateUnverified = "OD401"
	sqlstateQuota      = "OD402"
	sqlstateLastAdmin  = "OD403"
	sqlstateNoAccount  = "OD404"
)

// QuotaError names the limit that was hit, for the response.
type QuotaError struct{ Key string }

func (e *QuotaError) Error() string   { return "this organization has reached its limit of " + e.Key }
func (e *QuotaError) Is(t error) bool { return t == ErrQuotaExceeded }

// AsQuotaError reports whether err came from an organization quota, and which one. Handlers use it so a limit is
// answered as a limit, not as a generic failure.
func AsQuotaError(err error) (*QuotaError, bool) {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == sqlstateQuota {
		return &QuotaError{Key: pe.Hint}, true
	}
	return nil, false
}

// argon2id parameters (OWASP-recommended minimum class).
const (
	argonTime    = 2
	argonMemKiB  = 19 * 1024
	argonThreads = 1
	argonKeyLen  = 32
)

func HashPassword(pw string) (string, error) {
	if len(pw) < 8 {
		return "", errors.New("password must be at least 8 characters")
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(pw), salt, argonTime, argonMemKiB, argonThreads, argonKeyLen)
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s", argonMemKiB, argonTime, argonThreads,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key)), nil
}

func verifyPassword(pw, encoded string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false
	}
	var m, t uint32
	var p uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &m, &t, &p); err != nil {
		return false
	}
	salt, err1 := base64.RawStdEncoding.DecodeString(parts[4])
	want, err2 := base64.RawStdEncoding.DecodeString(parts[5])
	if err1 != nil || err2 != nil {
		return false
	}
	got := argon2.IDKey([]byte(pw), salt, t, m, p, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}

// dummyHash is verified against when the email is unknown, so unknown-user and
// wrong-password logins cost about the same.
var dummyHash, _ = HashPassword("not-a-real-password")

func tokenHash(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}

// EnsureDefaultOrg creates the default org on first boot (no real org yet).
// Returns "" in a multi-tenant deployment that has orgs but no default one.
func (s *Store) EnsureDefaultOrg(ctx context.Context) (string, error) {
	var id *string
	if err := s.pool.QueryRow(ctx, `SELECT ensure_default_org()::text`).Scan(&id); err != nil {
		return "", err
	}
	if id == nil {
		return "", nil
	}
	return *id, nil
}

// Register creates a user with a password. If the org has no members yet the
// user becomes its owner (the first-boot flow); otherwise membership must be
// granted by an admin.
func (s *Store) Register(ctx context.Context, orgID, email, name, password string) (userID string, err error) {
	hash, err := HashPassword(password)
	if err != nil {
		return "", err
	}
	if userID, err = s.CreateUser(ctx, email, name, "UTC"); err != nil {
		return "", err
	}
	if _, err = s.pool.Exec(ctx, `SELECT set_password($1::uuid, $2)`, userID, hash); err != nil {
		return "", err
	}
	if orgID != "" {
		// Fails (and is ignored) if the org already has members.
		_ = s.BootstrapOrgOwner(ctx, orgID, userID)
	}
	return userID, nil
}

// LoginResult is the outcome of a correct password. Exactly one of Token and
// Challenge is set: a session, or the step-two token for an account with two-factor on.
type LoginResult struct{ Token, UserID, Challenge string }

// LoginStep verifies credentials. An account with two-factor on gets a short-lived
// challenge instead of a session, to be exchanged with CompleteLogin and a code.
func (s *Store) LoginStep(ctx context.Context, email, password string, ttlSeconds int) (LoginResult, error) {
	var userID string
	var hash *string
	err := s.pool.QueryRow(ctx, `SELECT user_id::text, password_hash FROM get_login($1)`, email).Scan(&userID, &hash)
	if errors.Is(err, pgx.ErrNoRows) {
		verifyPassword(password, dummyHash)
		return LoginResult{}, ErrInvalidCredentials
	}
	if err != nil {
		return LoginResult{}, err
	}
	if hash == nil || !verifyPassword(password, *hash) {
		return LoginResult{}, ErrInvalidCredentials
	}
	var unverified bool
	if err := s.pool.QueryRow(ctx, `SELECT account_pending_verify($1::uuid)`, userID).Scan(&unverified); err != nil {
		return LoginResult{}, err
	}
	if unverified {
		return LoginResult{UserID: userID}, ErrEmailUnverified
	}
	var enabled, pending bool
	var left int
	if err := s.pool.QueryRow(ctx, `SELECT enabled, pending, recovery_left FROM tf_status($1::uuid)`, userID).Scan(&enabled, &pending, &left); err != nil {
		return LoginResult{}, err
	}
	if enabled {
		raw := make([]byte, 32)
		if _, err := rand.Read(raw); err != nil {
			return LoginResult{}, err
		}
		ch := base64.RawURLEncoding.EncodeToString(raw)
		if _, err := s.pool.Exec(ctx, `SELECT challenge_create($1::uuid, $2, $3)`, userID, tokenHash(ch), challengeTTL); err != nil {
			return LoginResult{}, err
		}
		return LoginResult{UserID: userID, Challenge: ch}, nil
	}
	token, err := s.newSession(ctx, userID, ttlSeconds)
	return LoginResult{Token: token, UserID: userID}, err
}

// Login verifies credentials and returns a new session token (shown once; only its
// SHA-256 is stored). It never returns a session for an account with two-factor on:
// that is ErrSecondFactorRequired, so a caller that predates two-factor cannot bypass it.
func (s *Store) Login(ctx context.Context, email, password string, ttlSeconds int) (token, userID string, err error) {
	r, err := s.LoginStep(ctx, email, password, ttlSeconds)
	if err != nil {
		return "", "", err
	}
	if r.Challenge != "" {
		return "", r.UserID, ErrSecondFactorRequired
	}
	return r.Token, r.UserID, nil
}

func (s *Store) newSession(ctx context.Context, userID string, ttlSeconds int) (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	if _, err := s.pool.Exec(ctx, `SELECT create_session($1::uuid, $2, $3)`, userID, tokenHash(token), ttlSeconds); err != nil {
		if isSQLState(err, sqlstateUnverified) {
			return "", ErrEmailUnverified
		}
		return "", err
	}
	return token, nil
}

// ResolveSession maps a session token to a user; "" if invalid/expired/revoked.
func (s *Store) ResolveSession(ctx context.Context, token string) (string, error) {
	var id *string
	if err := s.pool.QueryRow(ctx, `SELECT resolve_session($1)::text`, tokenHash(token)).Scan(&id); err != nil {
		return "", err
	}
	if id == nil {
		return "", nil
	}
	return *id, nil
}

func (s *Store) Logout(ctx context.Context, token string) error {
	_, err := s.pool.Exec(ctx, `SELECT revoke_session($1)`, tokenHash(token))
	return err
}

// ShowOrgSwitcher is false for single-org users: self-hosters never see "org".
func (s *Store) ShowOrgSwitcher(ctx context.Context, userID string) (bool, error) {
	orgs, err := s.ListUserOrgs(ctx, userID)
	return len(orgs) > 1, err
}

// BootstrapFirstOwner creates the first owner of the default org from
// operator-supplied credentials. It is a no-op (created=false) when the default
// org already has a member or does not exist, so changing the environment
// later cannot be used to add accounts.
func (s *Store) BootstrapFirstOwner(ctx context.Context, email, password string) (created bool, err error) {
	orgID, err := s.EnsureDefaultOrg(ctx)
	if err != nil || orgID == "" {
		return false, err
	}
	var members int
	if err := s.InTenant(ctx, orgID, "", func(tx TenantTx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM membership`).Scan(&members)
	}); err != nil {
		return false, err
	}
	if members > 0 {
		return false, nil
	}
	uid, err := s.Register(ctx, orgID, email, "Owner", password)
	if err != nil {
		return false, err
	}
	// The person who sets the installation up runs it. This does not depend on the organization being called
	// "default" now or later.
	if err := s.SetInstanceAdmin(ctx, uid, true); err != nil {
		return false, err
	}
	return true, nil
}

// AgentPrincipal is an automation agent resolved from its token.
type AgentPrincipal struct {
	ID, OrgID, Name, Role string
	Scopes                []string
	RatePerMinute         int
}

// HasScope reports whether the agent was granted the scope.
func (p *AgentPrincipal) HasScope(s string) bool {
	for _, x := range p.Scopes {
		if x == s {
			return true
		}
	}
	return false
}

// ResolveAutomationToken finds the agent a token belongs to. An unknown, revoked or expired token gives nil.
func (s *Store) ResolveAutomationToken(ctx context.Context, token string) (*AgentPrincipal, error) {
	var p AgentPrincipal
	err := s.pool.QueryRow(ctx, `SELECT id::text, org_id::text, name, role, scopes, rate_per_minute FROM resolve_automation_token($1)`,
		tokenHash(token)).Scan(&p.ID, &p.OrgID, &p.Name, &p.Role, &p.Scopes, &p.RatePerMinute)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// HashAutomationToken is the digest stored for a token.
func HashAutomationToken(token string) []byte { return tokenHash(token) }

// ErrEmailTaken means an account with that email (in any letter case) already exists.
var ErrEmailTaken = errors.New("an account with that email already exists")

// RegisterAccount creates a person, their password and a new organization they own, in one transaction.
// slug must already be unique-ish and valid; the caller adds a random suffix.
//
// With pendingVerify the account cannot sign in until its address is confirmed (VerifyEmail). The new organization
// gets the operator's default limits, in the same transaction.
func (s *Store) RegisterAccount(ctx context.Context, email, name, password, orgName, slug string, pendingVerify bool) (userID, orgID string, err error) {
	hash, err := HashPassword(password)
	if err != nil {
		return "", "", err
	}
	err = s.pool.QueryRow(ctx, `SELECT user_id::text, org_id::text FROM register_account($1,$2,$3,$4,$5,$6)`,
		email, name, hash, orgName, slug, pendingVerify).Scan(&userID, &orgID)
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "23505" {
		return "", "", ErrEmailTaken
	}
	return userID, orgID, err
}

// Session starts a session for a person already known to be who they say they are (just registered).
func (s *Store) Session(ctx context.Context, userID string, ttlSeconds int) (string, error) {
	return s.newSession(ctx, userID, ttlSeconds)
}

// InstanceSetting returns a stored installation-wide setting, and whether one is stored.
func (s *Store) InstanceSetting(ctx context.Context, key string) (string, bool, error) {
	var v *string
	if err := s.pool.QueryRow(ctx, `SELECT get_instance_setting($1)`, key).Scan(&v); err != nil {
		return "", false, err
	}
	if v == nil {
		return "", false, nil
	}
	return *v, true, nil
}

func (s *Store) SetInstanceSetting(ctx context.Context, key, value, userID string) error {
	_, err := s.pool.Exec(ctx, `SELECT set_instance_setting($1,$2,$3::uuid)`, key, value, userID)
	return err
}

// IsInstanceAdmin reports whether the person is named as an administrator of the installation.
func (s *Store) IsInstanceAdmin(ctx context.Context, userID string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT is_instance_admin($1::uuid)`, userID).Scan(&ok)
	return ok, err
}

// VerifyEmail confirms an account's address. It reports whether this call changed anything, so opening a link twice
// is harmless.
func (s *Store) VerifyEmail(ctx context.Context, userID string) (bool, error) {
	var changed bool
	err := s.pool.QueryRow(ctx, `SELECT verify_email($1::uuid)`, userID).Scan(&changed)
	return changed, err
}

// PendingAccountByEmail returns the id of the account with that address when it is still waiting for confirmation,
// and "" otherwise (no such account, or already confirmed).
func (s *Store) PendingAccountByEmail(ctx context.Context, email string) (string, error) {
	var id *string
	if err := s.pool.QueryRow(ctx, `SELECT pending_account_by_email($1)::text`, email).Scan(&id); err != nil {
		return "", err
	}
	if id == nil {
		return "", nil
	}
	return *id, nil
}

// QueueAccountVerification puts a verification message for the account on the delivery queue. The address is read and
// the link signed when it is sent, by the delivery worker, so neither sits on the queue row.
func (s *Store) QueueAccountVerification(ctx context.Context, userID, subject, text string) error {
	var org *string
	if err := s.pool.QueryRow(ctx, `SELECT account_home_org($1::uuid)::text`, userID).Scan(&org); err != nil {
		return err
	}
	if org == nil {
		return ErrNoAccount
	}
	return s.InTenant(ctx, *org, "", func(tx TenantTx) error {
		_, err := tx.Exec(ctx, `INSERT INTO notification (org_id, user_id, kind, urgency, idempotency_key, send_after, purpose, subject, message)
		    VALUES ($1::uuid, $2::uuid, 'email', 'low', $3, now(), 'account_verify', $4, $5)`,
			*org, userID, fmt.Sprintf("accountverify:%s:%d", userID, time.Now().UnixNano()), subject, text)
		return err
	})
}

// SignupAllow counts one attempt against a bucket (a keyed hash of a client or an address). It returns 0 when the
// attempt is allowed, or how many seconds to wait. The counters are in the database, so every server process shares
// them.
func (s *Store) SignupAllow(ctx context.Context, bucket []byte, limit, windowSeconds int) (retryAfter int, err error) {
	err = s.pool.QueryRow(ctx, `SELECT signup_allow($1, $2, $3)`, bucket, limit, windowSeconds).Scan(&retryAfter)
	return retryAfter, err
}

// InstanceAdmin is a person who runs the installation.
type InstanceAdmin struct{ ID, Email, Name string }

// InstanceAdmins lists the people who run the installation.
func (s *Store) InstanceAdmins(ctx context.Context) ([]InstanceAdmin, error) {
	rows, err := s.pool.Query(ctx, `SELECT user_id::text, email, name FROM list_instance_admins()`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []InstanceAdmin
	for rows.Next() {
		var a InstanceAdmin
		if err := rows.Scan(&a.ID, &a.Email, &a.Name); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// FindAccount returns the id of the account with that address, or "" when there is none.
func (s *Store) FindAccount(ctx context.Context, email string) (string, error) {
	var id *string
	if err := s.pool.QueryRow(ctx, `SELECT find_account_by_email($1)::text`, email).Scan(&id); err != nil {
		return "", err
	}
	if id == nil {
		return "", nil
	}
	return *id, nil
}

// SetInstanceAdmin names someone as an administrator, or takes that away. ErrLastAdmin when it would leave none.
func (s *Store) SetInstanceAdmin(ctx context.Context, userID string, admin bool) error {
	_, err := s.pool.Exec(ctx, `SELECT set_instance_admin($1::uuid, $2)`, userID, admin)
	switch {
	case isSQLState(err, sqlstateLastAdmin):
		return ErrLastAdmin
	case isSQLState(err, sqlstateNoAccount):
		return ErrNoAccount
	}
	return err
}

// QuotaKeys are the limits that are enforced, in the order they are shown.
var QuotaKeys = []string{"services", "checks", "members"}

// SetOrgQuota sets one organization's limit; a nil limit removes it (unlimited).
func (s *Store) SetOrgQuota(ctx context.Context, orgID, key string, limit *int64) error {
	_, err := s.pool.Exec(ctx, `SELECT set_org_quota($1::uuid, $2, $3)`, orgID, key, limit)
	if isSQLState(err, sqlstateNoAccount) {
		return ErrNoAccount
	}
	return err
}

// OrgQuotas returns the limits set for an organization. A key that is absent is unlimited.
func (s *Store) OrgQuotas(ctx context.Context, orgID string) (map[string]int64, error) {
	rows, err := s.pool.Query(ctx, `SELECT key, limit_value FROM get_org_quotas($1::uuid)`, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var k string
		var v int64
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}
