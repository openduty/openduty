package tenancy

import "context"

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
