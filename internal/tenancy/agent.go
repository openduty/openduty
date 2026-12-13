package tenancy

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ErrBadEnrolment is returned for an unknown, used or expired enrolment token.
var ErrBadEnrolment = errors.New("invalid enrolment token")

// AgentEnrol exchanges a single-use enrolment token (by hash) for a new agent.
// The org comes from the enrolment row.
func (s *Store) AgentEnrol(ctx context.Context, tokenHash []byte, name string, sessionHash []byte, version string, minor int) (agentID, orgID string, err error) {
	err = s.pool.QueryRow(ctx, `SELECT agent_id::text, org_id::text FROM agent_enrol($1,$2,$3,$4,$5)`, tokenHash, name, sessionHash, version, minor).Scan(&agentID, &orgID)
	if err != nil {
		if isSQLState(err, "28000") {
			return "", "", ErrBadEnrolment
		}
		return "", "", err
	}
	return agentID, orgID, nil
}

// AgentResolve maps a session token hash to its agent and org. Revoked agents
// do not resolve.
func (s *Store) AgentResolve(ctx context.Context, sessionHash []byte) (agentID, orgID string, ok bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT agent_id::text, org_id::text FROM agent_resolve_session($1)`, sessionHash).Scan(&agentID, &orgID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", false, nil
	}
	return agentID, orgID, err == nil, err
}

func (s *Store) AgentRotate(ctx context.Context, agentID string, newHash []byte) error {
	_, err := s.pool.Exec(ctx, `SELECT agent_rotate_session($1::uuid, $2)`, agentID, newHash)
	return err
}

func (s *Store) AgentTouch(ctx context.Context, agentID, version string, minor int, skewMS int64) error {
	_, err := s.pool.Exec(ctx, `SELECT agent_touch($1::uuid,$2,$3,$4)`, agentID, version, minor, skewMS)
	return err
}

func (s *Store) AgentActive(ctx context.Context, agentID string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT agent_is_active($1::uuid)`, agentID).Scan(&ok)
	return ok, err
}

// Maintenance runs partition creation, rollups and pruning for check results.
func (s *Store) CheckMaintenance(ctx context.Context) (created, dropped int, err error) {
	err = s.pool.QueryRow(ctx, `SELECT partitions_created, partitions_dropped FROM check_maintenance()`).Scan(&created, &dropped)
	return
}

// PurgeChangeEvents deletes change events older than their organization's retention and returns how many.
func (s *Store) PurgeChangeEvents(ctx context.Context) (n int64, err error) {
	err = s.pool.QueryRow(ctx, `SELECT purge_change_events()`).Scan(&n)
	return
}

// PurgeCheckArtifacts deletes check artifacts (failure screenshots) older than their organization's evidence
// retention and returns how many.
func (s *Store) PurgeCheckArtifacts(ctx context.Context) (n int64, err error) {
	err = s.pool.QueryRow(ctx, `SELECT purge_check_artifacts()`).Scan(&n)
	return
}

func isSQLState(err error, code string) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == code
}

// SMSCandidate is an open incident that recently notified a phone number.
type SMSCandidate struct{ OrgID, UserID, IncidentID string }

// SMSCandidates resolves an inbound SMS/voice sender to the incidents it may act on.
func (s *Store) SMSCandidates(ctx context.Context, phone string) ([]SMSCandidate, error) {
	rows, err := s.pool.Query(ctx, `SELECT org_id::text, user_id::text, incident_id::text FROM sms_candidates($1)`, phone)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SMSCandidate
	for rows.Next() {
		var c SMSCandidate
		if err := rows.Scan(&c.OrgID, &c.UserID, &c.IncidentID); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
