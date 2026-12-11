package tenancy

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// HostedTenants lists the organizations that enabled a hosted location.
func (s *Store) HostedTenants(ctx context.Context, location string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT hosted_tenants($1)::text`, location)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// HostedIssueEnrolment prepares an enrolment for the location's agent in that organization, replacing any
// earlier agent there. False when the organization has not enabled the location.
func (s *Store) HostedIssueEnrolment(ctx context.Context, location, orgID string, tokenHash []byte) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT hosted_issue_enrolment($1, $2::uuid, $3)`, location, orgID, tokenHash).Scan(&ok)
	return ok, err
}

// ResolveResultToken maps the SHA-256 of an external check's result token to (org, check).
// ok is false for an unknown token or a disabled check.
func (s *Store) ResolveResultToken(ctx context.Context, tokenHash []byte) (orgID, checkID string, ok bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT org_id::text, check_id::text FROM resolve_result_token($1)`, tokenHash).Scan(&orgID, &checkID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", false, nil
	}
	return orgID, checkID, err == nil, err
}
