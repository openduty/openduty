// Package tenancy is the only door to tenant-scoped data. Tenant queries are
// exposed solely through TenantTx, which cannot be constructed outside this
// package, so a query can never run without app.current_org_id set. The
// connection pool is private; callers never hold a raw *pgxpool.Pool.
package tenancy

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Store wraps a pool that connects as the (RLS-subject) application role.
type Store struct {
	budgets       Budgets
	pingThreshold time.Duration
	pool          *pgxpool.Pool
	key           []byte           // seals authenticator seeds; see SetSigningSecret
	now           func() time.Time // nil means time.Now; see SetClock
}

func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// TenantTx is a transaction with app.current_org_id (and optionally
// app.current_user_id) set via SET LOCAL semantics. It deliberately exposes
// only query methods: no Commit/Rollback and no way to reach the pool.
type TenantTx struct {
	tx    pgx.Tx
	orgID string
}

func (t TenantTx) OrgID() string { return t.orgID }

func (t TenantTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return t.tx.Exec(ctx, sql, args...)
}
func (t TenantTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return t.tx.Query(ctx, sql, args...)
}
func (t TenantTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return t.tx.QueryRow(ctx, sql, args...)
}

// InTenant runs fn in a transaction scoped to orgID. userID may be empty.
// The transaction commits if fn returns nil and rolls back otherwise.
func (s *Store) InTenant(ctx context.Context, orgID, userID string, fn func(TenantTx) error) error {
	if orgID == "" {
		return errors.New("tenancy: empty org id")
	}
	return s.inTx(ctx, orgID, userID, func(tx pgx.Tx) error {
		return fn(TenantTx{tx: tx, orgID: orgID})
	})
}

// UserTx is a transaction with only app.current_user_id set, for user-settings
// flows that run before or outside any org context.
type UserTx struct{ tx pgx.Tx }

func (t UserTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return t.tx.Exec(ctx, sql, args...)
}
func (t UserTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return t.tx.Query(ctx, sql, args...)
}
func (t UserTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return t.tx.QueryRow(ctx, sql, args...)
}

func (s *Store) InUser(ctx context.Context, userID string, fn func(UserTx) error) error {
	if userID == "" {
		return errors.New("tenancy: empty user id")
	}
	return s.inTx(ctx, "", userID, func(tx pgx.Tx) error { return fn(UserTx{tx: tx}) })
}

func (s *Store) inTx(ctx context.Context, orgID, userID string, fn func(pgx.Tx) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	// set_config(..., is_local=true) == SET LOCAL: scoped to this transaction,
	// so it can never leak to another request on a pooled connection.
	if orgID != "" {
		if _, err := tx.Exec(ctx, `SELECT set_config('app.current_org_id', $1, true)`, orgID); err != nil {
			return fmt.Errorf("set org context: %w", err)
		}
	}
	if userID != "" {
		if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', $1, true)`, userID); err != nil {
			return fmt.Errorf("set user context: %w", err)
		}
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// --- Pre-tenant operations: narrow SECURITY DEFINER functions only. ---

type OrgRef struct{ ID, Slug, Name, Role string }

func (s *Store) CreateOrg(ctx context.Context, name, slug string) (id string, err error) {
	err = s.pool.QueryRow(ctx, `SELECT create_org($1, $2)::text`, name, slug).Scan(&id)
	return
}

func (s *Store) CreateUser(ctx context.Context, email, name, tz string) (id string, err error) {
	err = s.pool.QueryRow(ctx, `SELECT create_user($1, $2, $3)::text`, email, name, tz).Scan(&id)
	return
}

func (s *Store) BootstrapOrgOwner(ctx context.Context, orgID, userID string) error {
	_, err := s.pool.Exec(ctx, `SELECT bootstrap_org_owner($1::uuid, $2::uuid)`, orgID, userID)
	return err
}

func (s *Store) ListUserOrgs(ctx context.Context, userID string) ([]OrgRef, error) {
	rows, err := s.pool.Query(ctx, `SELECT org_id::text, slug, name, role FROM list_user_orgs($1::uuid)`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OrgRef
	for rows.Next() {
		var o OrgRef
		if err := rows.Scan(&o.ID, &o.Slug, &o.Name, &o.Role); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// ResolveIngestToken maps the SHA-256 of an ingest token to (org, service).
// ok is false for unknown or revoked tokens.
func (s *Store) ResolveIngestToken(ctx context.Context, tokenHash []byte) (orgID, serviceID string, ok bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT org_id::text, service_id::text FROM resolve_ingest_token($1)`, tokenHash).Scan(&orgID, &serviceID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", false, nil
	}
	return orgID, serviceID, err == nil, err
}

func (s *Store) ResolveEmailAddress(ctx context.Context, hash []byte) (org, service string, err error) {
	err = s.pool.QueryRow(ctx, `SELECT org_id::text, service_id::text FROM resolve_email_address($1)`, hash).Scan(&org, &service)
	return
}

// IncidentOrg returns the org owning an incident (for callbacks that verified
// an HMAC over the incident id but carry no org).
func (s *Store) IncidentOrg(ctx context.Context, incidentID string) (string, error) {
	var org *string
	if err := s.pool.QueryRow(ctx, `SELECT incident_org($1::uuid)::text`, incidentID).Scan(&org); err != nil {
		return "", err
	}
	if org == nil {
		return "", errors.New("unknown incident")
	}
	return *org, nil
}

// PingRecord is the outcome of the heartbeat hot-path statement.
type PingRecord struct {
	OrgID, HeartbeatID, ServiceID string
	WasDown                       bool
	// MaxDuration is the heartbeat's run-time limit, or 0 when it has none.
	MaxDuration time.Duration
	// WasOverrun reports that an overrun incident was open before this ping.
	WasOverrun bool
}

// SetPingThreshold configures the reserved ping store before serving requests.
func (s *Store) SetPingThreshold(d time.Duration) { s.pingThreshold = d }

// RecordPing applies a heartbeat ping (kind: success|start|fail) identified by
// the SHA-256 of its token, in one statement and with no tenant context. ok is
// false for an unknown token.
func (s *Store) RecordPing(ctx context.Context, tokenHash []byte, kind string) (rec PingRecord, ok bool, err error) {
	start := time.Now()
	var dur *int64
	var maxSecs *int32
	err = s.pool.QueryRow(ctx, `SELECT org_id::text, heartbeat_id::text, service_id::text, was_down, duration_ms, max_duration_seconds, was_overrun FROM record_ping($1, $2)`,
		tokenHash, kind).Scan(&rec.OrgID, &rec.HeartbeatID, &rec.ServiceID, &rec.WasDown, &dur, &maxSecs, &rec.WasOverrun)
	if errors.Is(err, pgx.ErrNoRows) {
		return PingRecord{}, false, nil
	}
	if s.pingThreshold > 0 && time.Since(start) >= s.pingThreshold {
		// Keep the normal ping to one statement. Signal even after a timeout,
		// but do not add an unbounded wait to the request.
		signal, cancel := context.WithTimeout(context.WithoutCancel(ctx), 250*time.Millisecond)
		_, _ = s.pool.Exec(signal, "SELECT mark_slow_ping()")
		cancel()
	}
	if maxSecs != nil {
		rec.MaxDuration = time.Duration(*maxSecs) * time.Second
	}
	return rec, err == nil, err
}

// ResolveGitHubRoute maps a GitHub App installation and repository
// ("owner/name") to the org and service that should be paged.
func (s *Store) ResolveGitHubRoute(ctx context.Context, installation int64, repo string) (orgID, serviceID string, ok bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT org_id::text, service_id::text FROM resolve_github_route($1, $2)`, installation, repo).Scan(&orgID, &serviceID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", false, nil
	}
	return orgID, serviceID, err == nil, err
}

// GitHubInstallationOrg returns the org an installation already routes into,
// or "" if it is unclaimed.
func (s *Store) GitHubInstallationOrg(ctx context.Context, installation int64) (string, error) {
	var org *string
	if err := s.pool.QueryRow(ctx, `SELECT github_installation_org($1)::text`, installation).Scan(&org); err != nil {
		return "", err
	}
	if org == nil {
		return "", nil
	}
	return *org, nil
}

// InTenantSnapshot runs fn in a read-only, repeatable-read transaction scoped to orgID: every query in fn sees the
// same moment, and nothing in it can write. It is for reading a lot of tables as one consistent picture (the data
// export). Times are shown in UTC so text output does not depend on the server's setting.
func (s *Store) InTenantSnapshot(ctx context.Context, orgID, userID string, fn func(TenantTx) error) error {
	if orgID == "" {
		return errors.New("tenancy: empty org id")
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	for _, q := range [][2]string{{"app.current_org_id", orgID}, {"app.current_user_id", userID}, {"TimeZone", "UTC"}, {"DateStyle", "ISO, YMD"}} {
		if q[1] == "" {
			continue
		}
		if _, err := tx.Exec(ctx, `SELECT set_config($1, $2, true)`, q[0], q[1]); err != nil {
			return fmt.Errorf("set %s: %w", q[0], err)
		}
	}
	if err := fn(TenantTx{tx: tx, orgID: orgID}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
