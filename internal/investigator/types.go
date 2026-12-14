package investigator

import (
	"context"
	"regexp"
	"time"
)

// Finding is one thing found, with how to check it.
type Finding struct {
	Title  string     `json:"title"`
	Source string     `json:"source"`
	Text   string     `json:"text"`
	Query  string     `json:"query,omitempty"`
	Link   string     `json:"link,omitempty"`
	At     *time.Time `json:"at,omitempty"`
}

// Call is one read the investigation asks a connector to make.
type Call struct {
	Tool string            `json:"tool"`
	Args map[string]string `json:"args"`
}

// Tool describes a read tool a connector offers.
type Tool struct {
	Name string
	Desc string
	Args map[string]string // argument name -> what it is
}

// Connector is a read-only source of evidence.
type Connector interface {
	Tools() []Tool
	// Call makes one read. It must honour ctx, and must not write anywhere.
	Call(ctx context.Context, c Call, at time.Time) (Finding, error)
}

// Incident is what the investigation knows when it starts, taken from the incident's context pack. Everything in it
// that came from alerts is untrusted text.
type Incident struct {
	ID        string
	Title     string
	Service   string
	ServiceID string
	Started   time.Time
	Labels    map[string]string // merged alert labels
	Alerts    []string
	Changes   []Finding
}

var safeName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@-]{0,127}$`)
var dns1123 = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$`)
