package tenancy

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/sealed"
	"github.com/openduty/openduty/internal/totp"
)

// Errors a caller can tell apart. The first three are all "that did not work" to a
// user; they differ so the right message and status can be shown.
var (
	// ErrSecondFactorRequired is what Login returns when the password was right but the
	// account has two-factor on. It carries no session: use LoginStep and CompleteLogin.
	ErrSecondFactorRequired = errors.New("second factor required")
	// ErrInvalidChallenge: the step-two token is unknown, expired, used up or already spent.
	ErrInvalidChallenge = errors.New("sign-in expired; start again")
	// ErrInvalidCode: the code was wrong, already used, or from the wrong time.
	ErrInvalidCode = errors.New("invalid code")
	// ErrTwoFactorUnavailable: this server has no signing secret to protect authenticator seeds with.
	ErrTwoFactorUnavailable = errors.New("two-factor is not available: OPENDUTY_SIGNING_SECRET is not set")
	// ErrTwoFactorEnabled: setup was asked for while it is already on.
	ErrTwoFactorEnabled = errors.New("two-factor is already on")
	// ErrNoEnrollment: confirmation was asked for without a setup in progress.
	ErrNoEnrollment = errors.New("start setup first")
)

// LockedError means too many wrong codes: second-factor attempts are paused.
type LockedError struct{ Until time.Time }

func (e *LockedError) Error() string { return "too many wrong codes; try again later" }

const (
	sealPurposeTOTP = "totp-seed"
	challengeTTL    = 5 * 60
	recoveryCount   = 10
)

// SetSigningSecret gives the store the key that protects authenticator seeds. Without
// it two-factor cannot be set up, and existing authenticators cannot be checked (their
// owners can still sign in with a recovery code).
func (s *Store) SetSigningSecret(secret []byte) { s.key = sealed.Key(secret) }

// TwoFactorAvailable reports whether people can turn two-factor on here.
func (s *Store) TwoFactorAvailable() bool { return len(s.key) == 32 }

func (s *Store) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// SetClock replaces the clock the one-time codes are checked against; for tests.
func (s *Store) SetClock(f func() time.Time) { s.now = f }

// TwoFactorStatus is what a person sees about their own account.
type TwoFactorStatus struct {
	Available    bool `json:"available"`
	Enabled      bool `json:"enabled"`
	Pending      bool `json:"pending"`
	RecoveryLeft int  `json:"recovery_left"`
}

func (s *Store) TwoFactorStatus(ctx context.Context, userID string) (TwoFactorStatus, error) {
	st := TwoFactorStatus{Available: s.TwoFactorAvailable()}
	err := s.pool.QueryRow(ctx, `SELECT enabled, pending, recovery_left FROM tf_status($1::uuid)`, userID).Scan(&st.Enabled, &st.Pending, &st.RecoveryLeft)
	return st, err
}

func newRecoveryCodes() (hashes [][]byte, text []string, err error) {
	enc := base32.StdEncoding.WithPadding(base32.NoPadding)
	for i := 0; i < recoveryCount; i++ {
		raw := make([]byte, 10) // 80 bits
		if _, err = rand.Read(raw); err != nil {
			return nil, nil, err
		}
		c := enc.EncodeToString(raw) // 16 characters
		text = append(text, c[0:4]+"-"+c[4:8]+"-"+c[8:12]+"-"+c[12:16])
		hashes = append(hashes, recoveryHash(c))
	}
	return hashes, text, nil
}

func recoveryHash(normalized string) []byte {
	h := sha256.Sum256([]byte("openduty/recovery/v1:" + normalized))
	return h[:]
}

func normalizeRecovery(s string) string { return strings.ToUpper(totp.Normalize(s)) }

// TwoFactorBegin starts setup and returns the secret in the text form authenticator apps
// take, and the otpauth address for a QR code. Nothing is switched on until
// TwoFactorEnable is given a code from the app.
func (s *Store) TwoFactorBegin(ctx context.Context, userID, issuer, account string) (secret, uri string, err error) {
	if !s.TwoFactorAvailable() {
		return "", "", ErrTwoFactorUnavailable
	}
	raw, err := totp.NewSecret()
	if err != nil {
		return "", "", err
	}
	box, err := sealed.Seal(s.key, sealPurposeTOTP, raw, 0, s.clock())
	if err != nil {
		return "", "", err
	}
	var ok bool
	if err := s.pool.QueryRow(ctx, `SELECT tf_begin($1::uuid, $2)`, userID, box).Scan(&ok); err != nil {
		return "", "", err
	}
	if !ok {
		return "", "", ErrTwoFactorEnabled
	}
	return totp.EncodeSecret(raw), totp.URI(issuer, account, raw), nil
}

// TwoFactorEnable checks the first code from the app, turns two-factor on and returns
// the recovery codes. They are shown once; only hashes are kept.
func (s *Store) TwoFactorEnable(ctx context.Context, userID, code string) ([]string, error) {
	var box []byte
	var confirmed, locked bool
	var last int64
	var until *time.Time
	err := s.pool.QueryRow(ctx, `SELECT secret_enc, confirmed, last_step, locked, locked_until FROM tf_get($1::uuid)`, userID).Scan(&box, &confirmed, &last, &locked, &until)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && confirmed) {
		return nil, ErrNoEnrollment
	}
	if err != nil {
		return nil, err
	}
	secret, err := sealed.Open(s.key, sealPurposeTOTP, box, s.clock())
	if err != nil {
		return nil, ErrTwoFactorUnavailable
	}
	step, ok := totp.Match(secret, totp.Normalize(code), s.clock(), 0)
	if !ok {
		return nil, ErrInvalidCode
	}
	hashes, text, err := newRecoveryCodes()
	if err != nil {
		return nil, err
	}
	var done bool
	if err := s.pool.QueryRow(ctx, `SELECT tf_confirm($1::uuid, $2, $3::bytea[])`, userID, step, hashes).Scan(&done); err != nil {
		return nil, err
	}
	if !done {
		return nil, ErrNoEnrollment
	}
	return text, nil
}

// verifyFactor checks a one-time code or a recovery code for a user with two-factor on,
// counting wrong answers and pausing attempts after too many.
func (s *Store) verifyFactor(ctx context.Context, userID, code string) error {
	var box []byte
	var confirmed, locked bool
	var last int64
	var until *time.Time
	err := s.pool.QueryRow(ctx, `SELECT secret_enc, confirmed, last_step, locked, locked_until FROM tf_get($1::uuid)`, userID).Scan(&box, &confirmed, &last, &locked, &until)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !confirmed) {
		return ErrInvalidCode
	}
	if err != nil {
		return err
	}
	if locked {
		return &LockedError{Until: *until}
	}
	code = totp.Normalize(code)
	if totp.IsCode(code) {
		if secret, err := sealed.Open(s.key, sealPurposeTOTP, box, s.clock()); err == nil {
			if step, ok := totp.Match(secret, code, s.clock(), last); ok {
				var accepted bool
				if err := s.pool.QueryRow(ctx, `SELECT tf_accept($1::uuid, $2)`, userID, step).Scan(&accepted); err != nil {
					return err
				}
				if accepted {
					return nil
				}
			}
		}
	} else if len(code) == 16 {
		var used bool
		if err := s.pool.QueryRow(ctx, `SELECT tf_use_recovery($1::uuid, $2)`, userID, recoveryHash(normalizeRecovery(code))).Scan(&used); err != nil {
			return err
		}
		if used {
			return nil
		}
	}
	var nowLocked bool
	if err := s.pool.QueryRow(ctx, `SELECT tf_fail($1::uuid)`, userID).Scan(&nowLocked); err != nil {
		return err
	}
	if nowLocked {
		return &LockedError{Until: s.clock().Add(15 * time.Minute)}
	}
	return ErrInvalidCode
}

// CompleteLogin is the second step of a password login: the challenge from LoginStep and a
// code from the app (or a recovery code). It returns a session like Login does.
func (s *Store) CompleteLogin(ctx context.Context, challenge, code string, ttlSeconds int) (token, userID string, err error) {
	var uid *string
	if err := s.pool.QueryRow(ctx, `SELECT challenge_attempt($1)::text`, tokenHash(challenge)).Scan(&uid); err != nil {
		return "", "", err
	}
	if uid == nil {
		return "", "", ErrInvalidChallenge
	}
	if err := s.verifyFactor(ctx, *uid, code); err != nil {
		return "", "", err
	}
	if _, err := s.pool.Exec(ctx, `SELECT challenge_done($1)`, tokenHash(challenge)); err != nil {
		return "", "", err
	}
	token, err = s.newSession(ctx, *uid, ttlSeconds)
	return token, *uid, err
}

// TwoFactorRegenerate replaces the recovery codes after proving possession of the authenticator.
func (s *Store) TwoFactorRegenerate(ctx context.Context, userID, code string) ([]string, error) {
	if err := s.verifyFactor(ctx, userID, code); err != nil {
		return nil, err
	}
	hashes, text, err := newRecoveryCodes()
	if err != nil {
		return nil, err
	}
	if _, err := s.pool.Exec(ctx, `SELECT tf_replace_recovery($1::uuid, $2::bytea[])`, userID, hashes); err != nil {
		return nil, err
	}
	return text, nil
}

// TwoFactorDisable turns two-factor off for oneself, after proving possession of the authenticator.
func (s *Store) TwoFactorDisable(ctx context.Context, userID, code string) error {
	if err := s.verifyFactor(ctx, userID, code); err != nil {
		return err
	}
	_, err := s.pool.Exec(ctx, `SELECT tf_disable($1::uuid)`, userID)
	return err
}

// TwoFactorReset turns two-factor off without a code. It is for someone who lost their
// device and recovery codes, so callers must make sure an administrator (or the
// operator at the command line) is the one asking.
func (s *Store) TwoFactorReset(ctx context.Context, userID string) error {
	_, err := s.pool.Exec(ctx, `SELECT tf_disable($1::uuid)`, userID)
	return err
}

// TwoFactorResetByEmail is TwoFactorReset for the operator's command line. False when no such user.
func (s *Store) TwoFactorResetByEmail(ctx context.Context, email string) (bool, error) {
	var found *bool
	if err := s.pool.QueryRow(ctx, `SELECT tf_disable_by_email($1)`, email).Scan(&found); err != nil {
		return false, err
	}
	return found != nil, nil
}

// TwoFactorEnabledAmong says which of the users have two-factor on.
func (s *Store) TwoFactorEnabledAmong(ctx context.Context, userIDs []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(userIDs) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT tf_enabled_among($1::uuid[])::text`, userIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}
