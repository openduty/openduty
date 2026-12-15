package watchdog

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/openduty/openduty/internal/sealed"
)

func (w *Watchdog) maxAge() time.Duration {
	if w.MaxAge > 0 {
		return w.MaxAge
	}
	return time.Hour
}

func (w *Watchdog) usable(s Snapshot) bool {
	age := w.now().Sub(s.At)
	return len(s.Targets) > 0 && age >= 0 && age < w.maxAge()
}

// Healthy is for a local readiness check. Snapshot contents never leave the watchdog.
func (w *Watchdog) Healthy() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return !w.alarming && w.usable(w.snap)
}

// Restore only accepts this organization's authenticated snapshot, even if
// files are swapped. Always check the configured maximum age again on send.
func (w *Watchdog) Restore() error {
	b, err := os.ReadFile(w.SnapshotPath)
	if err != nil {
		return err
	}
	raw, err := sealed.Open(w.SnapshotKey, "watchdog/v1/"+w.OrgID, b, w.now())
	if err != nil {
		return err
	}
	var s Snapshot
	if json.Unmarshal(raw, &s) != nil || !w.usable(s) {
		return sealed.ErrInvalid
	}
	w.mu.Lock()
	w.snap = s
	w.mu.Unlock()
	return nil
}

func (w *Watchdog) save(s Snapshot) error {
	if w.SnapshotPath == "" {
		return nil
	}
	if len(s.Targets) == 0 {
		err := os.Remove(w.SnapshotPath)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	b, err := sealed.Seal(w.SnapshotKey, "watchdog/v1/"+w.OrgID, raw, w.maxAge(), s.At)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(w.SnapshotPath), ".watchdog-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return fmt.Errorf("write snapshot: %w", err)
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), w.SnapshotPath)
}
