package tenancy

import (
	"context"
	"crypto/rand"
	"strings"
	"time"
)

// SlackLinkTTL is how long a link code from "/openduty link" works.
const SlackLinkTTL = 10 * time.Minute

// Unambiguous letters and digits: no 0/O, 1/I/L.
const slackCodeAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"

// SlackFirstSeen records a verified Slack request signature and reports whether it is new. False
// means the same signed request was already accepted: a replay.
func (s *Store) SlackFirstSeen(ctx context.Context, signature string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT slack_first_seen($1)`, tokenHash(signature)).Scan(&ok)
	return ok, err
}

// NormalizeSlackCode makes what a person typed comparable: upper case, without spaces or dashes.
func NormalizeSlackCode(c string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '-' || r == ' ':
			return -1
		case r >= 'a' && r <= 'z':
			return r - 32
		}
		return r
	}, c)
}

// SlackLinkBegin mints the code a Slack person enters in OpenDuty to link their accounts, shown as XXXX-XXXX.
func (s *Store) SlackLinkBegin(ctx context.Context, team, slackUser, name string) (string, error) {
	raw := make([]byte, 8)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	code := make([]byte, 8)
	for i, b := range raw {
		code[i] = slackCodeAlphabet[int(b)%len(slackCodeAlphabet)]
	}
	c := string(code)
	if _, err := s.pool.Exec(ctx, `SELECT slack_link_begin($1,$2,$3,$4,$5)`, team, slackUser, name, tokenHash(c), int(SlackLinkTTL.Seconds())); err != nil {
		return "", err
	}
	return c[:4] + "-" + c[4:], nil
}

// SlackLinkComplete links the Slack person behind code to userID. ok is false for a code that is
// unknown, expired or already used.
func (s *Store) SlackLinkComplete(ctx context.Context, userID, code string) (name string, ok bool, err error) {
	var n *string
	if err := s.pool.QueryRow(ctx, `SELECT slack_link_complete($1::uuid, $2)`, userID, tokenHash(NormalizeSlackCode(code))).Scan(&n); err != nil {
		return "", false, err
	}
	if n == nil {
		return "", false, nil
	}
	return *n, true, nil
}

// SlackUser returns the account a Slack person is linked to, or "".
func (s *Store) SlackUser(ctx context.Context, team, slackUser string) (string, error) {
	var u *string
	if err := s.pool.QueryRow(ctx, `SELECT slack_link_user($1,$2)::text`, team, slackUser).Scan(&u); err != nil {
		return "", err
	}
	if u == nil {
		return "", nil
	}
	return *u, nil
}

type SlackLink struct {
	TeamID    string `json:"team_id"`
	SlackUser string `json:"slack_user"`
	Name      string `json:"name"`
	Created   int64  `json:"created"`
}

func (s *Store) SlackLinks(ctx context.Context, userID string) ([]SlackLink, error) {
	rows, err := s.pool.Query(ctx, `SELECT team_id, slack_user, slack_name, created_at FROM slack_links_of($1::uuid)`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SlackLink{}
	for rows.Next() {
		var l SlackLink
		var t time.Time
		if err := rows.Scan(&l.TeamID, &l.SlackUser, &l.Name, &t); err != nil {
			return nil, err
		}
		l.Created = t.Unix()
		out = append(out, l)
	}
	return out, rows.Err()
}

func (s *Store) SlackUnlink(ctx context.Context, userID, team, slackUser string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT slack_unlink($1::uuid,$2,$3)`, userID, team, slackUser).Scan(&ok)
	return ok, err
}

// SlackUnlinkFromSlack removes a link by the Slack person, for "/openduty unlink".
func (s *Store) SlackUnlinkFromSlack(ctx context.Context, team, slackUser string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT slack_unlink_from_slack($1,$2)`, team, slackUser).Scan(&ok)
	return ok, err
}
