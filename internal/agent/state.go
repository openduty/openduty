package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

// State is what the agent persists between runs: its identity and rotating
// session token, the last batch number, and the cached assignment set (so
// checks keep running while the server is unreachable).
type State struct {
	mu          sync.Mutex
	dir         string
	AgentID     string `json:"agent_id"`
	Session     string `json:"session_token"`
	BatchSeq    uint64 `json:"batch_seq"`
	Assignments []Spec `json:"assignments"`
}

// Spec is one assigned check (a copy of the wire message, decoupled from it).
type Spec struct {
	ID              string `json:"id"`
	Kind            string `json:"kind"`
	Target          string `json:"target"`
	IntervalSeconds uint32 `json:"interval"`
	TimeoutSeconds  uint32 `json:"timeout"`
	ConfigJSON      string `json:"config"`
	Version         uint64 `json:"version"`
}

func LoadState(dir string) (*State, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &State{dir: dir}
	b, err := os.ReadFile(filepath.Join(dir, "agent.json"))
	if err == nil {
		_ = json.Unmarshal(b, s)
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	return s, nil
}

func (s *State) save() error {
	b, _ := json.Marshal(struct {
		AgentID     string `json:"agent_id"`
		Session     string `json:"session_token"`
		BatchSeq    uint64 `json:"batch_seq"`
		Assignments []Spec `json:"assignments"`
	}{s.AgentID, s.Session, s.BatchSeq, s.Assignments})
	tmp := filepath.Join(s.dir, "agent.json.tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(s.dir, "agent.json"))
}

func (s *State) Update(fn func(*State)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(s)
	return s.save()
}

func (s *State) Snapshot() (agentID, session string, seq uint64, specs []Spec) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.AgentID, s.Session, s.BatchSeq, append([]Spec(nil), s.Assignments...)
}
