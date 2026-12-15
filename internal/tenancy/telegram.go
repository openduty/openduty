package tenancy

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"time"
)

// Telegram linking works like Slack's (see slack.go): the bot hands a person a short code in a private chat, and
// the person enters it while signed in to OpenDuty.

// TelegramLinkTTL is how long a code from the bot works.
const TelegramLinkTTL = SlackLinkTTL

// TelegramLinkBegin mints the code a Telegram person enters in OpenDuty, shown as XXXX-XXXX.
func (s *Store) TelegramLinkBegin(ctx context.Context, tgUser int64, name string) (string, error) {
	raw := make([]byte, 8)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	code := make([]byte, 8)
	for i, b := range raw {
		code[i] = slackCodeAlphabet[int(b)%len(slackCodeAlphabet)]
	}
	c := string(code)
	if _, err := s.pool.Exec(ctx, `SELECT telegram_link_begin($1,$2,$3,$4)`, tgUser, name, tokenHash("tg:"+c), int(TelegramLinkTTL.Seconds())); err != nil {
		return "", err
	}
	return c[:4] + "-" + c[4:], nil
}

// TelegramLinkComplete links the Telegram person behind code to userID. ok is false for a code that is unknown,
// expired or already used. A Slack code does not work here and the reverse: the hashes are namespaced.
func (s *Store) TelegramLinkComplete(ctx context.Context, userID, code string) (name string, ok bool, err error) {
	var n *string
	if err := s.pool.QueryRow(ctx, `SELECT telegram_link_complete($1::uuid, $2)`, userID, tokenHash("tg:"+NormalizeSlackCode(code))).Scan(&n); err != nil {
		return "", false, err
	}
	if n == nil {
		return "", false, nil
	}
	return *n, true, nil
}

// TelegramInviteBegin mints the one-time token that goes in a t.me/<bot>?start=<token> link for userID. It is 128
// random bits (22 URL-safe characters, which Telegram allows in a start parameter) and only its hash is stored.
func (s *Store) TelegramInviteBegin(ctx context.Context, userID string) (string, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	tok := base64.RawURLEncoding.EncodeToString(raw)
	if _, err := s.pool.Exec(ctx, `SELECT telegram_invite_begin($1::uuid,$2,$3)`, userID, tokenHash("tgi:"+tok), int(TelegramLinkTTL.Seconds())); err != nil {
		return "", err
	}
	return tok, nil
}

// TelegramInviteRedeem links the Telegram person to the account that made the invite. ok is false for a token that
// is unknown, expired or already used.
func (s *Store) TelegramInviteRedeem(ctx context.Context, tgUser int64, name, token string) (ok bool, err error) {
	var u *string
	if err := s.pool.QueryRow(ctx, `SELECT telegram_invite_redeem($1,$2,$3)::text`, tgUser, name, tokenHash("tgi:"+token)).Scan(&u); err != nil {
		return false, err
	}
	return u != nil, nil
}

// TelegramUser returns the account a Telegram person is linked to, or "".
func (s *Store) TelegramUser(ctx context.Context, tgUser int64) (string, error) {
	var u *string
	if err := s.pool.QueryRow(ctx, `SELECT telegram_link_user($1)::text`, tgUser).Scan(&u); err != nil {
		return "", err
	}
	if u == nil {
		return "", nil
	}
	return *u, nil
}

type TelegramLink struct {
	TgUser  int64  `json:"tg_user"`
	Name    string `json:"name"`
	Created int64  `json:"created"`
}

func (s *Store) TelegramLinks(ctx context.Context, userID string) ([]TelegramLink, error) {
	rows, err := s.pool.Query(ctx, `SELECT tg_user, tg_name, created_at FROM telegram_links_of($1::uuid)`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TelegramLink{}
	for rows.Next() {
		var l TelegramLink
		var t time.Time
		if err := rows.Scan(&l.TgUser, &l.Name, &t); err != nil {
			return nil, err
		}
		l.Created = t.Unix()
		out = append(out, l)
	}
	return out, rows.Err()
}

func (s *Store) TelegramUnlink(ctx context.Context, userID string, tgUser int64) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT telegram_unlink($1::uuid,$2)`, userID, tgUser).Scan(&ok)
	return ok, err
}

// TelegramUnlinkFromTelegram removes a link by the Telegram person, for "/unlink" sent to the bot.
func (s *Store) TelegramUnlinkFromTelegram(ctx context.Context, tgUser int64) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT telegram_unlink_from_telegram($1)`, tgUser).Scan(&ok)
	return ok, err
}

// WebPushRenew replaces the subscription of one web push contact method after the browser rotated it. The caller
// has already checked the renewal token. It is false when the contact method is gone or holds some other endpoint.
func (s *Store) WebPushRenew(ctx context.Context, contactMethodID, oldEndpoint, newAddress string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT webpush_renew($1::uuid,$2,$3)`, contactMethodID, oldEndpoint, newAddress).Scan(&ok)
	return ok, err
}
