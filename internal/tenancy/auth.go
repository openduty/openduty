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

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/argon2"
)

// ErrInvalidCredentials is returned for any login failure, whether the user
// is unknown or the password is wrong, so callers cannot enumerate accounts.
var ErrInvalidCredentials = errors.New("invalid credentials")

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

// Login verifies credentials and returns a new session token (shown once;
// only its SHA-256 is stored).
func (s *Store) Login(ctx context.Context, email, password string, ttlSeconds int) (token, userID string, err error) {
	var hash *string
	err = s.pool.QueryRow(ctx, `SELECT user_id::text, password_hash FROM get_login($1)`, email).Scan(&userID, &hash)
	if errors.Is(err, pgx.ErrNoRows) {
		verifyPassword(password, dummyHash)
		return "", "", ErrInvalidCredentials
	}
	if err != nil {
		return "", "", err
	}
	if hash == nil || !verifyPassword(password, *hash) {
		return "", "", ErrInvalidCredentials
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", "", err
	}
	token = base64.RawURLEncoding.EncodeToString(raw)
	if _, err := s.pool.Exec(ctx, `SELECT create_session($1::uuid, $2, $3)`, userID, tokenHash(token), ttlSeconds); err != nil {
		return "", "", err
	}
	return token, userID, nil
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
	if _, err := s.Register(ctx, orgID, email, "Owner", password); err != nil {
		return false, err
	}
	return true, nil
}
