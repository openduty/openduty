package agent

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

// Entry is one buffered result, in the agent's own clock.
type Entry struct {
	CheckID   string `json:"c"`
	TSMillis  int64  `json:"t"`
	OK        bool   `json:"o"`
	LatencyMS int    `json:"l"`
	Error     string `json:"e,omitempty"`
	Detail    string `json:"d,omitempty"`
	Offline   bool   `json:"x,omitempty"` // produced while the server was unreachable
}

// GapRecord is a hole left by overflow, reported to the server explicitly.
type GapRecord struct {
	FromMillis int64 `json:"from"`
	ToMillis   int64 `json:"to"`
	Dropped    int   `json:"dropped"`
}

// Buffer is a bounded on-disk FIFO of results. When it overflows, the OLDEST
// entries are dropped and the hole is recorded as a gap (never silently).
type Buffer struct {
	mu      sync.Mutex
	path    string
	Max     int
	entries []Entry
	gap     *GapRecord
}

// OpenBuffer loads any results left from a previous run.
func OpenBuffer(dir string, max int) (*Buffer, error) {
	if max <= 0 {
		max = 20000
	}
	b := &Buffer{path: filepath.Join(dir, "buffer.jsonl"), Max: max}
	f, err := os.Open(b.path)
	if err != nil {
		if os.IsNotExist(err) {
			return b, nil
		}
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		var e Entry
		if json.Unmarshal(sc.Bytes(), &e) == nil {
			b.entries = append(b.entries, e)
		}
	}
	if gb, err := os.ReadFile(b.path + ".gap"); err == nil {
		var g GapRecord
		if json.Unmarshal(gb, &g) == nil {
			b.gap = &g
		}
	}
	return b, nil
}

func (b *Buffer) Len() int { b.mu.Lock(); defer b.mu.Unlock(); return len(b.entries) }

// Add appends a result, dropping the oldest if the bound is exceeded.
func (b *Buffer) Add(e Entry) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.entries = append(b.entries, e)
	if len(b.entries) > b.Max {
		drop := len(b.entries) - b.Max
		g := GapRecord{FromMillis: b.entries[0].TSMillis, ToMillis: b.entries[drop-1].TSMillis, Dropped: drop}
		if b.gap != nil {
			if b.gap.FromMillis < g.FromMillis {
				g.FromMillis = b.gap.FromMillis
			}
			g.Dropped += b.gap.Dropped
		}
		b.gap = &g
		b.entries = append([]Entry(nil), b.entries[drop:]...)
		return b.persistLocked()
	}
	return b.appendLocked(e)
}

// Peek returns up to n of the oldest entries without removing them, and the
// pending gap record (if any). They stay until Ack, so a lost connection loses nothing.
func (b *Buffer) Peek(n int) ([]Entry, *GapRecord) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if n > len(b.entries) {
		n = len(b.entries)
	}
	var g *GapRecord
	if b.gap != nil {
		c := *b.gap
		g = &c
	}
	return append([]Entry(nil), b.entries[:n]...), g
}

// Ack removes the first n entries (and the gap, which was sent with the batch).
func (b *Buffer) Ack(n int, gapSent bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if n > len(b.entries) {
		n = len(b.entries)
	}
	b.entries = append([]Entry(nil), b.entries[n:]...)
	if gapSent {
		b.gap = nil
	}
	return b.persistLocked()
}

func (b *Buffer) appendLocked(e Entry) error {
	f, err := os.OpenFile(b.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	line, _ := json.Marshal(e)
	_, err = f.Write(append(line, '\n'))
	return err
}

func (b *Buffer) persistLocked() error {
	tmp := b.path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	for _, e := range b.entries {
		line, _ := json.Marshal(e)
		w.Write(append(line, '\n'))
	}
	if err := w.Flush(); err != nil {
		f.Close()
		return err
	}
	f.Close()
	if err := os.Rename(tmp, b.path); err != nil {
		return err
	}
	if b.gap != nil {
		gb, _ := json.Marshal(b.gap)
		return os.WriteFile(b.path+".gap", gb, 0o600)
	}
	os.Remove(b.path + ".gap")
	return nil
}
