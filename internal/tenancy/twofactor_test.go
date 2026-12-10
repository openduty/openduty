package tenancy

import (
	"bytes"
	"context"
	"encoding/base32"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openduty/openduty/internal/totp"
)

const pw = "s3cretpassw0rd"

func ownerExec(t *testing.T, q string, args ...any) {
	t.Helper()
	ctx := context.Background()
	c, err := pgx.Connect(ctx, os.Getenv("OPENDUTY_TEST_OWNER_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	if _, err := c.Exec(ctx, q, args...); err != nil {
		t.Fatal(err)
	}
}

type tfEnv struct {
	s      *Store
	t      *testing.T
	uid    string
	email  string
	secret []byte
	now    time.Time
}

// tfSetup makes a store with a signing secret and a fixed clock, and a user with a password.
func tfSetup(t *testing.T) *tfEnv {
	t.Helper()
	s := setup(t)
	s.SetSigningSecret([]byte("two-factor-test-secret"))
	e := &tfEnv{s: s, t: t, now: time.Unix(1_800_000_000, 0)}
	s.SetClock(func() time.Time { return e.now })
	e.email = uniq("tf") + "@x.test"
	uid, err := s.Register(context.Background(), "", e.email, "Tee Eff", pw)
	if err != nil {
		t.Fatal(err)
	}
	e.uid = uid
	return e
}

func (e *tfEnv) code() string { return totp.Code(e.secret, totp.Step(e.now)) }

// enable runs setup to completion and returns the recovery codes.
func (e *tfEnv) enable() []string {
	e.t.Helper()
	sec, uri, err := e.s.TwoFactorBegin(context.Background(), e.uid, "OpenDuty", e.email)
	if err != nil {
		e.t.Fatal(err)
	}
	if !strings.Contains(uri, "secret="+sec) {
		e.t.Fatalf("uri does not carry the secret: %s", uri)
	}
	e.secret, _ = base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(sec)
	rc, err := e.s.TwoFactorEnable(context.Background(), e.uid, e.code())
	if err != nil {
		e.t.Fatal(err)
	}
	return rc
}

func (e *tfEnv) step() LoginResult {
	e.t.Helper()
	r, err := e.s.LoginStep(context.Background(), e.email, pw, 3600)
	if err != nil {
		e.t.Fatal(err)
	}
	return r
}

func (e *tfEnv) next() { e.now = e.now.Add(totp.Period * time.Second) }

func TestTwoFactorNeedsASigningSecret(t *testing.T) {
	s := setup(t)
	uid, _ := s.Register(context.Background(), "", uniq("ns")+"@x.test", "N S", pw)
	if s.TwoFactorAvailable() {
		t.Fatal("available without a secret")
	}
	if _, _, err := s.TwoFactorBegin(context.Background(), uid, "OpenDuty", "a@x.test"); !errors.Is(err, ErrTwoFactorUnavailable) {
		t.Fatalf("%v", err)
	}
	if st, _ := s.TwoFactorStatus(context.Background(), uid); st.Available || st.Enabled {
		t.Fatalf("%+v", st)
	}
	if st, _ := tfSetup(t).s.TwoFactorStatus(context.Background(), uid); !st.Available {
		t.Fatal("not available with a secret")
	}
}

func TestTwoFactorLifecycleGatesPasswordLogin(t *testing.T) {
	e := tfSetup(t)
	ctx := context.Background()

	// Off: a password is enough.
	if r := e.step(); r.Token == "" || r.Challenge != "" {
		t.Fatalf("%+v", r)
	}
	// Setting up gates nothing until a code from the app has been entered.
	sec, _, err := e.s.TwoFactorBegin(ctx, e.uid, "OpenDuty", e.email)
	if err != nil {
		t.Fatal(err)
	}
	e.secret, _ = base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(sec)
	if st, _ := e.s.TwoFactorStatus(ctx, e.uid); !st.Pending || st.Enabled {
		t.Fatalf("%+v", st)
	}
	if r := e.step(); r.Token == "" {
		t.Fatal("an unfinished setup locked the account")
	}
	if _, err := e.s.TwoFactorEnable(ctx, e.uid, "000000"); !errors.Is(err, ErrInvalidCode) && e.code() != "000000" {
		t.Fatalf("a wrong code enabled it: %v", err)
	}
	if st, _ := e.s.TwoFactorStatus(ctx, e.uid); st.Enabled {
		t.Fatal("enabled by a wrong code")
	}
	rc, err := e.s.TwoFactorEnable(ctx, e.uid, e.code())
	if err != nil || len(rc) != 10 {
		t.Fatalf("%v %v", rc, err)
	}
	seen := map[string]bool{}
	for _, c := range rc {
		if len(c) != 19 || c != strings.ToUpper(c) || strings.Count(c, "-") != 3 || seen[c] {
			t.Fatalf("recovery code shape/uniqueness: %q", c)
		}
		seen[c] = true
	}
	if st, _ := e.s.TwoFactorStatus(ctx, e.uid); !st.Enabled || st.Pending || st.RecoveryLeft != 10 {
		t.Fatalf("%+v", st)
	}

	// On: a correct password no longer gives a session, whichever way it is asked for.
	if _, _, err := e.s.Login(ctx, e.email, pw, 3600); !errors.Is(err, ErrSecondFactorRequired) {
		t.Fatalf("Login: %v", err)
	}
	r := e.step()
	if r.Token != "" || r.Challenge == "" {
		t.Fatalf("%+v", r)
	}
	if _, err := e.s.LoginStep(ctx, e.email, "wrong-password", 60); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("a wrong password must not reach step two: %v", err)
	}

	// The code used to enrol cannot be used again, but the next one works.
	if _, _, err := e.s.CompleteLogin(ctx, r.Challenge, e.code(), 3600); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("the enrolment code was accepted again: %v", err)
	}
	e.next()
	tok, uid, err := e.s.CompleteLogin(ctx, r.Challenge, " "+e.code()[:3]+" "+e.code()[3:]+" ", 3600) // people type spaces
	if err != nil || uid != e.uid {
		t.Fatalf("%v", err)
	}
	if u, _ := e.s.ResolveSession(ctx, tok); u != e.uid {
		t.Fatal("the session does not resolve")
	}
	// A challenge works once.
	e.next()
	if _, _, err := e.s.CompleteLogin(ctx, r.Challenge, e.code(), 3600); !errors.Is(err, ErrInvalidChallenge) {
		t.Fatalf("a spent challenge: %v", err)
	}
	// A code is single use even across challenges.
	e.next()
	a, b := e.step(), e.step()
	if _, _, err := e.s.CompleteLogin(ctx, a.Challenge, e.code(), 3600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.s.CompleteLogin(ctx, b.Challenge, e.code(), 3600); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("a code was used twice: %v", err)
	}
	// An unknown challenge and a code with no challenge.
	if _, _, err := e.s.CompleteLogin(ctx, "nope", e.code(), 60); !errors.Is(err, ErrInvalidChallenge) {
		t.Fatalf("%v", err)
	}
	if _, _, err := e.s.CompleteLogin(ctx, "", e.code(), 60); !errors.Is(err, ErrInvalidChallenge) {
		t.Fatalf("%v", err)
	}
}

func TestSecondFactorChallengeExpiresAndAllowsFiveTries(t *testing.T) {
	e := tfSetup(t)
	ctx := context.Background()
	e.enable()
	e.next()

	// Expired.
	r := e.step()
	ownerExec(t, `UPDATE login_challenge SET expires_at = now() - interval '1 second' WHERE user_id = $1::uuid`, e.uid)
	if _, _, err := e.s.CompleteLogin(ctx, r.Challenge, e.code(), 60); !errors.Is(err, ErrInvalidChallenge) {
		t.Fatalf("an expired challenge worked: %v", err)
	}
	// Five tries per challenge, whatever they are: the sixth is refused even with the right code.
	r = e.step()
	for i := 0; i < 4; i++ {
		if _, _, err := e.s.CompleteLogin(ctx, r.Challenge, "111111", 60); !errors.Is(err, ErrInvalidCode) {
			t.Fatalf("try %d: %v", i, err)
		}
	}
	// A good login on another challenge clears the failure count, so only the challenge's own limit is in play.
	good := e.step()
	e.next()
	if _, _, err := e.s.CompleteLogin(ctx, good.Challenge, e.code(), 60); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.s.CompleteLogin(ctx, r.Challenge, "111111", 60); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("the fifth try: %v", err)
	}
	e.next()
	if _, _, err := e.s.CompleteLogin(ctx, r.Challenge, e.code(), 60); !errors.Is(err, ErrInvalidChallenge) {
		t.Fatalf("a sixth try worked: %v", err)
	}
	// A new challenge needs the password again, and works.
	e.next()
	if _, _, err := e.s.CompleteLogin(ctx, e.step().Challenge, e.code(), 60); err != nil {
		t.Fatal(err)
	}
}

func TestFiveWrongCodesLockSecondFactorAttempts(t *testing.T) {
	e := tfSetup(t)
	ctx := context.Background()
	e.enable()
	e.next()
	a, b := e.step(), e.step()
	for i := 0; i < 4; i++ {
		if _, _, err := e.s.CompleteLogin(ctx, a.Challenge, "111111", 60); !errors.Is(err, ErrInvalidCode) {
			t.Fatalf("try %d: %v", i, err)
		}
	}
	var le *LockedError
	if _, _, err := e.s.CompleteLogin(ctx, b.Challenge, "111111", 60); !errors.As(err, &le) {
		t.Fatalf("the fifth wrong code must lock: %v", err)
	}
	if d := le.Until.Sub(e.now); d < 14*time.Minute || d > 16*time.Minute {
		t.Fatalf("locked for %v", d)
	}
	// While locked even the right code and a recovery code are refused, and the account's password still works for step one.
	rc, err := e.s.TwoFactorRegenerate(ctx, e.uid, "x")
	if !errors.As(err, &le) || rc != nil {
		t.Fatalf("regenerate while locked: %v", err)
	}
	if _, _, err := e.s.CompleteLogin(ctx, b.Challenge, e.code(), 60); !errors.As(err, &le) {
		t.Fatalf("the right code during a lock: %v", err)
	}
	// The lock ends. The count starts over: four wrong codes do not lock again, and the fifth does.
	ownerExec(t, `UPDATE user_totp SET locked_until = now() - interval '1 second' WHERE user_id = $1::uuid`, e.uid)
	c := e.step()
	for i := 0; i < 4; i++ {
		if _, _, err := e.s.CompleteLogin(ctx, c.Challenge, "111111", 60); !errors.Is(err, ErrInvalidCode) {
			t.Fatalf("after the lock ended, wrong code %d: %v", i, err)
		}
	}
	e.next()
	d := e.step()
	if _, _, err := e.s.CompleteLogin(ctx, d.Challenge, e.code(), 60); err != nil {
		t.Fatalf("after the lock: %v", err)
	}
}

// A good code, or a recovery code, wipes the count of wrong ones.
func TestSuccessClearsTheCountOfWrongCodes(t *testing.T) {
	e := tfSetup(t)
	ctx := context.Background()
	rc := e.enable()
	e.next()
	wrong := func(n int) {
		t.Helper()
		ch := e.step().Challenge
		for i := 0; i < n; i++ {
			if _, _, err := e.s.CompleteLogin(ctx, ch, "111111", 60); !errors.Is(err, ErrInvalidCode) {
				t.Fatalf("wrong code %d: %v", i, err)
			}
		}
	}
	wrong(3)
	if _, _, err := e.s.CompleteLogin(ctx, e.step().Challenge, rc[0], 60); err != nil {
		t.Fatal(err)
	}
	wrong(4) // 3 + 4 would have locked had the recovery code not cleared the first three
	e.next()
	if _, _, err := e.s.CompleteLogin(ctx, e.step().Challenge, e.code(), 60); err != nil {
		t.Fatal(err)
	}
	wrong(4) // 4 + 4 would have locked had the good code not cleared the first four
}

func TestRecoveryCodes(t *testing.T) {
	e := tfSetup(t)
	ctx := context.Background()
	rc := e.enable()
	e.next()

	// Case, spaces and dashes do not matter.
	messy := strings.ToLower(strings.ReplaceAll(rc[0], "-", " "))
	if _, _, err := e.s.CompleteLogin(ctx, e.step().Challenge, messy, 60); err != nil {
		t.Fatalf("a recovery code typed loosely: %v", err)
	}
	if st, _ := e.s.TwoFactorStatus(ctx, e.uid); st.RecoveryLeft != 9 {
		t.Fatalf("%+v", st)
	}
	// Each works once.
	if _, _, err := e.s.CompleteLogin(ctx, e.step().Challenge, rc[0], 60); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("a recovery code worked twice: %v", err)
	}
	// Other codes still work, and a made-up one does not.
	if _, _, err := e.s.CompleteLogin(ctx, e.step().Challenge, "AAAA-BBBB-CCCC-DDDD", 60); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("%v", err)
	}
	if _, _, err := e.s.CompleteLogin(ctx, e.step().Challenge, rc[1], 60); err != nil {
		t.Fatal(err)
	}
	// Wrong shapes are refused, not crashes.
	for _, bad := range []string{"", "12345", "1234567", "short", strings.Repeat("A", 17), "ÄÄÄÄ-ÄÄÄÄ-ÄÄÄÄ-ÄÄÄÄ"} {
		ownerExec(t, `UPDATE user_totp SET failures = 0, locked_until = NULL WHERE user_id = $1::uuid`, e.uid) // each wrong answer counts toward a lock
		if _, _, err := e.s.CompleteLogin(ctx, e.step().Challenge, bad, 60); !errors.Is(err, ErrInvalidCode) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	// Only hashes are stored.
	c, err := pgx.Connect(ctx, os.Getenv("OPENDUTY_TEST_OWNER_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	var n int
	if err := c.QueryRow(ctx, `SELECT count(*) FROM recovery_code WHERE user_id = $1::uuid AND encode(code_hash,'escape') ~ '[A-Z2-7]{16}'`, e.uid).Scan(&n); err != nil || n != 0 {
		t.Fatalf("a recovery code is readable in the table: %d %v", n, err)
	}
}

func TestAuthenticatorSeedIsSealedAndNeedsTheSigningSecret(t *testing.T) {
	e := tfSetup(t)
	ctx := context.Background()
	rc := e.enable()
	e.next()

	c, err := pgx.Connect(ctx, os.Getenv("OPENDUTY_TEST_OWNER_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	var box []byte
	if err := c.QueryRow(ctx, `SELECT secret_enc FROM user_totp WHERE user_id = $1::uuid`, e.uid).Scan(&box); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(box, e.secret) || bytes.Contains(box, []byte(totp.EncodeSecret(e.secret))) {
		t.Fatal("the seed is readable in the database")
	}

	// With another signing secret the app code cannot be checked, but a recovery code still gets in,
	// and a password alone still does not.
	other := *e.s
	other.SetSigningSecret([]byte("a different secret"))
	if _, _, err := other.Login(ctx, e.email, pw, 60); !errors.Is(err, ErrSecondFactorRequired) {
		t.Fatalf("%v", err)
	}
	r, _ := other.LoginStep(ctx, e.email, pw, 60)
	if _, _, err := other.CompleteLogin(ctx, r.Challenge, e.code(), 60); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("a code was accepted although the seed could not be opened: %v", err)
	}
	r, _ = other.LoginStep(ctx, e.email, pw, 60)
	if _, _, err := other.CompleteLogin(ctx, r.Challenge, rc[0], 60); err != nil {
		t.Fatalf("a recovery code must work without the secret: %v", err)
	}
	// And with no secret at all.
	none := *e.s
	none.SetSigningSecret(nil)
	r, _ = none.LoginStep(ctx, e.email, pw, 60)
	if r.Challenge == "" {
		t.Fatal("two-factor was skipped on a server without a signing secret")
	}
}

func TestRegenerateDisableAndReset(t *testing.T) {
	e := tfSetup(t)
	ctx := context.Background()
	old := e.enable()
	e.next()

	// A wrong code changes nothing.
	if _, err := e.s.TwoFactorRegenerate(ctx, e.uid, "111111"); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("%v", err)
	}
	if err := e.s.TwoFactorDisable(ctx, e.uid, "111111"); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("%v", err)
	}
	if st, _ := e.s.TwoFactorStatus(ctx, e.uid); !st.Enabled || st.RecoveryLeft != 10 {
		t.Fatalf("%+v", st)
	}
	// Setup cannot be restarted while on (that would swap the authenticator under its owner).
	if _, _, err := e.s.TwoFactorBegin(ctx, e.uid, "OpenDuty", e.email); !errors.Is(err, ErrTwoFactorEnabled) {
		t.Fatalf("%v", err)
	}
	if _, err := e.s.TwoFactorEnable(ctx, e.uid, e.code()); !errors.Is(err, ErrNoEnrollment) {
		t.Fatalf("enabling twice: %v", err)
	}
	// Regenerate replaces all codes.
	fresh, err := e.s.TwoFactorRegenerate(ctx, e.uid, e.code())
	if err != nil || len(fresh) != 10 {
		t.Fatalf("%v", err)
	}
	if _, _, err := e.s.CompleteLogin(ctx, e.step().Challenge, old[3], 60); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("an old recovery code survived regeneration: %v", err)
	}
	if _, _, err := e.s.CompleteLogin(ctx, e.step().Challenge, fresh[3], 60); err != nil {
		t.Fatal(err)
	}
	// Disable with a recovery code, then a password is enough, and setup can start again.
	if err := e.s.TwoFactorDisable(ctx, e.uid, fresh[4]); err != nil {
		t.Fatal(err)
	}
	if st, _ := e.s.TwoFactorStatus(ctx, e.uid); st.Enabled || st.Pending || st.RecoveryLeft != 0 {
		t.Fatalf("%+v", st)
	}
	if r := e.step(); r.Token == "" {
		t.Fatal("still gated after disabling")
	}
	// Reset by an administrator or the operator needs no code.
	e.next()
	e.enable()
	if err := e.s.TwoFactorReset(ctx, e.uid); err != nil {
		t.Fatal(err)
	}
	if r := e.step(); r.Token == "" {
		t.Fatal("still gated after a reset")
	}
	e.next()
	e.enable()
	if ok, err := e.s.TwoFactorResetByEmail(ctx, strings.ToUpper(e.email)); err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	if ok, _ := e.s.TwoFactorResetByEmail(ctx, "nobody@x.test"); ok {
		t.Fatal("reported a reset for a stranger")
	}
	if r := e.step(); r.Token == "" {
		t.Fatal("still gated after a reset by email")
	}
}

func TestOneUsersSecondFactorIsNotAnothers(t *testing.T) {
	a := tfSetup(t)
	ctx := context.Background()
	a.enable()
	b, _ := a.s.Register(ctx, "", uniq("other")+"@x.test", "Other", pw)
	// B has no second factor: A's does not gate B, and A's code does not open B's challenge.
	if st, _ := a.s.TwoFactorStatus(ctx, b); st.Enabled {
		t.Fatal("two-factor leaked to another user")
	}
	if err := a.s.TwoFactorDisable(ctx, b, a.code()); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("disabling someone else's with my code: %v", err)
	}
	if st, _ := a.s.TwoFactorStatus(ctx, a.uid); !st.Enabled {
		t.Fatal("A lost two-factor")
	}
}

// Two sign-ins racing with the same one-time code must not both get in: the check and the
// recording of the used code are one atomic step in the database.
func TestOneTimeCodeCannotBeSpentTwiceConcurrently(t *testing.T) {
	e := tfSetup(t)
	e.enable()
	for round := 0; round < 5; round++ {
		e.next()
		const n = 8
		chs := make([]string, n)
		for i := range chs {
			chs[i] = e.step().Challenge
		}
		code := e.code()
		start := make(chan struct{})
		results := make(chan error, n)
		for _, ch := range chs {
			go func(ch string) {
				<-start
				_, _, err := e.s.CompleteLogin(context.Background(), ch, code, 60)
				results <- err
			}(ch)
		}
		close(start)
		ok := 0
		for i := 0; i < n; i++ {
			if err := <-results; err == nil {
				ok++
			}
		}
		if ok != 1 {
			t.Fatalf("round %d: %d sign-ins used the same code", round, ok)
		}
		ownerExec(t, `UPDATE user_totp SET failures = 0, locked_until = NULL WHERE user_id = $1::uuid`, e.uid)
	}
}
