// Package ackurl creates and verifies the signed, expiring tokens carried by
// "acknowledge / snooze / resolve" links and buttons in notifications. It has
// no dependencies so both core (which verifies) and notify (which mints) can
// use it without linking each other.
package ackurl

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

type Action string

const (
	Ack      Action = "ack"
	Snooze1h Action = "snooze1h"
	Snooze2h Action = "snooze2h"
	Resolve  Action = "resolve"
	ViewOnly Action = "view"
)

func (a Action) valid() bool {
	switch a {
	case Ack, Snooze1h, Snooze2h, Resolve, ViewOnly:
		return true
	}
	return false
}

// Claims is what a token authorises: one action on one incident, for one user.
type Claims struct {
	OrgID, IncidentID, UserID string
	Action                    Action
	Expires                   time.Time
}

var (
	ErrInvalid = errors.New("ackurl: invalid token")
	ErrExpired = errors.New("ackurl: token expired")
)

type Signer struct{ Secret []byte }

func (s Signer) mac(payload string) []byte {
	m := hmac.New(sha256.New, s.Secret)
	m.Write([]byte(payload))
	return m.Sum(nil)
}

// Sign returns an opaque URL-safe token.
func (s Signer) Sign(c Claims) string {
	payload := strings.Join([]string{c.OrgID, c.IncidentID, c.UserID, string(c.Action), strconv.FormatInt(c.Expires.Unix(), 10)}, "|")
	return base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." + base64.RawURLEncoding.EncodeToString(s.mac(payload))
}

// Verify checks signature (constant time) and expiry.
func (s Signer) Verify(token string, now time.Time) (Claims, error) {
	if len(s.Secret) == 0 {
		return Claims{}, fmt.Errorf("%w: no secret configured", ErrInvalid)
	}
	p, sig, ok := strings.Cut(token, ".")
	if !ok {
		return Claims{}, ErrInvalid
	}
	raw, err1 := base64.RawURLEncoding.DecodeString(p)
	got, err2 := base64.RawURLEncoding.DecodeString(sig)
	if err1 != nil || err2 != nil || !hmac.Equal(got, s.mac(string(raw))) {
		return Claims{}, ErrInvalid
	}
	f := strings.Split(string(raw), "|")
	if len(f) != 5 {
		return Claims{}, ErrInvalid
	}
	exp, err := strconv.ParseInt(f[4], 10, 64)
	c := Claims{OrgID: f[0], IncidentID: f[1], UserID: f[2], Action: Action(f[3]), Expires: time.Unix(exp, 0)}
	if err != nil || !c.Action.valid() {
		return Claims{}, ErrInvalid
	}
	if !now.Before(c.Expires) {
		return c, ErrExpired
	}
	return c, nil
}

// ShortSign / ShortVerify produce a compact tag for channels with tiny payload
// limits (Telegram callback_data is 64 bytes). The tag binds one action to
// one incident and nothing else; the channel itself authenticates the caller.
func (s Signer) ShortSign(incidentID string, a Action) string {
	return string(a) + "|" + incidentID + "|" + base64.RawURLEncoding.EncodeToString(s.mac("short|" + incidentID + "|" + string(a)))[:11]
}

func (s Signer) ShortVerify(tag string) (incidentID string, a Action, err error) {
	f := strings.Split(tag, "|")
	if len(f) != 3 || !Action(f[0]).valid() || len(s.Secret) == 0 {
		return "", "", ErrInvalid
	}
	want := base64.RawURLEncoding.EncodeToString(s.mac("short|" + f[1] + "|" + f[0]))[:11]
	if !hmac.Equal([]byte(want), []byte(f[2])) {
		return "", "", ErrInvalid
	}
	return f[1], Action(f[0]), nil
}

// smsAlphabet omits characters that are easy to confuse when typed from a phone screen.
const smsAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

// SMSCode is a short per-incident code for SMS replies. It only disambiguates
// between one person's open incidents; the sender's phone number is what
// identifies them, so the code is not a credential.
func (s Signer) SMSCode(incidentID string) string {
	m := s.mac("sms|" + incidentID)
	out := make([]byte, 4)
	for i := range out {
		out[i] = smsAlphabet[int(m[i])%len(smsAlphabet)]
	}
	return string(out)
}

// Tag is a signature over a purpose and some values, for capabilities that are checked by recomputing them rather
// than looking them up. Each value is length-prefixed so that ("ab","c") and ("a","bc") never sign alike, and the
// purpose keeps a tag made for one use from being accepted for another.
func (s Signer) Tag(purpose string, parts ...string) string {
	var b strings.Builder
	b.WriteString("tag|" + purpose)
	for _, p := range parts {
		b.WriteString("|" + strconv.Itoa(len(p)) + ":" + p)
	}
	return base64.RawURLEncoding.EncodeToString(s.mac(b.String()))
}

// TagOK reports whether tag is the Tag for these values. It is false when the server has no signing secret.
func (s Signer) TagOK(tag, purpose string, parts ...string) bool {
	return len(s.Secret) > 0 && hmac.Equal([]byte(tag), []byte(s.Tag(purpose, parts...)))
}
