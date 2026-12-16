// Package broadcast defines the public bytes shared by incident signers.
package broadcast

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/openduty/openduty/internal/redact"
)

const Schema = "openduty.incident.v1"

// Field order is part of the v1 wire format.
type Announcement struct {
	Schema            string `json:"schema"`
	Issuer            string `json:"issuer"`
	EventID           string `json:"event_id"`
	IncidentID        string `json:"incident_id"`
	Sequence          int64  `json:"sequence"`
	Network           string `json:"network"`
	Service           string `json:"service"`
	Event             string `json:"event"`
	Severity          string `json:"severity"`
	Status            string `json:"status"`
	Summary           string `json:"summary"`
	IssuedAt          int64  `json:"issued_at"`
	ExpiresAt         int64  `json:"expires_at"`
	PreviousEventHash string `json:"previous_event_hash"`
}

var (
	issuer  = regexp.MustCompile(`^https://([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}(/[a-z0-9][a-z0-9_-]{0,62})?$`)
	uuid    = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	network = regexp.MustCompile(`^(eip155:[1-9][0-9]{0,31}|cosmos:[a-zA-Z0-9_-]{1,32})$`)
	service = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	digest  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

func ValidIssuer(value string) bool { return len(value) <= 255 && issuer.MatchString(value) }

func ValidNetwork(value string) bool { return network.MatchString(value) }

func (a Announcement) Canonical() ([]byte, error) {
	if a.Schema != Schema || !ValidIssuer(a.Issuer) ||
		!uuid.MatchString(a.EventID) || !uuid.MatchString(a.IncidentID) || a.EventID == a.IncidentID ||
		!ValidNetwork(a.Network) || !service.MatchString(a.Service) {
		return nil, errors.New("invalid announcement identity")
	}
	if a.Sequence < 1 || a.Sequence > 1<<53-1 || a.IssuedAt <= 0 || a.ExpiresAt <= a.IssuedAt || a.ExpiresAt > 1<<53-1 {
		return nil, errors.New("invalid sequence or validity interval")
	}
	if a.Sequence == 1 {
		if a.Event != "opened" || a.PreviousEventHash != "" {
			return nil, errors.New("invalid opening event")
		}
	} else if (a.Event != "updated" && a.Event != "resolved") || !digest.MatchString(a.PreviousEventHash) {
		return nil, errors.New("invalid follow-up event")
	}
	switch a.Severity {
	case "info", "warning", "error", "critical":
	default:
		return nil, errors.New("invalid severity")
	}
	if a.Event == "resolved" && a.Status != "operational" ||
		a.Event != "resolved" && a.Status != "degraded" && a.Status != "outage" {
		return nil, errors.New("invalid incident status")
	}
	if a.Summary == "" || len(a.Summary) > 1024 || !utf8.ValidString(a.Summary) ||
		strings.TrimSpace(a.Summary) != a.Summary || strings.IndexFunc(a.Summary, unicode.IsControl) >= 0 {
		return nil, errors.New("invalid public summary")
	}
	return json.Marshal(a)
}

// PublicationBytes applies local disclosure policy before signing. Changes to
// redaction rules must not invalidate previously published signatures.
func (a Announcement) PublicationBytes() ([]byte, error) {
	b, err := a.Canonical()
	if err != nil {
		return nil, err
	}
	for _, v := range []string{a.Summary, a.Service, a.Network, a.Issuer} {
		if redact.String(v) != v {
			return nil, errors.New("possible credential in announcement")
		}
	}
	return b, nil
}

func Parse(b []byte) (Announcement, error) {
	var a Announcement
	if len(b) > 8192 || json.Unmarshal(b, &a) != nil {
		return Announcement{}, errors.New("invalid announcement JSON")
	}
	canonical, err := a.Canonical()
	if err != nil {
		return Announcement{}, err
	}
	if !bytes.Equal(b, canonical) {
		return Announcement{}, errors.New("noncanonical announcement")
	}
	return a, nil
}

// CheckNext checks a verified event against the last accepted event. The caller
// pins the issuer and persists event IDs and the latest sequence atomically.
func (a Announcement) CheckNext(previous *Announcement, now int64) error {
	if _, err := a.Canonical(); err != nil {
		return err
	}
	if now < a.IssuedAt || now >= a.ExpiresAt {
		return errors.New("announcement outside validity interval")
	}
	if previous == nil {
		if a.Sequence != 1 {
			return errors.New("missing previous event")
		}
		return nil
	}
	p := *previous
	if p.Issuer != a.Issuer || p.IncidentID != a.IncidentID || p.Network != a.Network || p.Service != a.Service ||
		p.Event == "resolved" || p.Sequence+1 != a.Sequence || p.EventID == a.EventID || p.IssuedAt > a.IssuedAt {
		return errors.New("invalid event transition")
	}
	b, err := p.Canonical()
	if err != nil {
		return err
	}
	sum := sha256.Sum256(b)
	if a.PreviousEventHash != hex.EncodeToString(sum[:]) {
		return errors.New("previous event hash mismatch")
	}
	return nil
}
