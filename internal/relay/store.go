package relay

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"os"
	"sync"
)

// Instance is a registered OpenDuty installation.
type Instance struct {
	ID        string `json:"id"`
	PublicKey []byte `json:"public_key"`
	OrgID     string `json:"org_id"`
}

// Device is a push token held for an instance. The handle is opaque and is
// all the instance ever stores.
type Device struct {
	Handle     string `json:"handle"`
	InstanceID string `json:"instance_id"`
	Platform   string `json:"platform"` // apns | fcm
	Token      string `json:"token"`
}

var (
	ErrNotFound = errors.New("relay: not found")
	ErrConflict = errors.New("relay: instance already registered with a different key")
	ErrLimit    = errors.New("relay: limit reached")
)

// Store persists the relay's small state.
type Store interface {
	PutInstance(Instance) error // idempotent for the same key; ErrConflict for a different one
	Instance(id string) (Instance, error)
	PutDevice(Device) error
	Device(handle string) (Device, error)
	DeleteDevice(instanceID, handle string) error
	CountDevices(instanceID string) int
}

// MemStore is an in-memory Store, optionally persisted to a JSON file.
type MemStore struct {
	mu        sync.Mutex
	path      string
	Instances map[string]Instance `json:"instances"`
	Devices   map[string]Device   `json:"devices"`
}

// NewMemStore returns a store; if path is non-empty it is loaded and saved there (0600).
func NewMemStore(path string) (*MemStore, error) {
	s := &MemStore{path: path, Instances: map[string]Instance{}, Devices: map[string]Device{}}
	if path == "" {
		return s, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return s, nil
		}
		return nil, err
	}
	if err := json.Unmarshal(b, s); err != nil {
		return nil, err
	}
	if s.Instances == nil {
		s.Instances = map[string]Instance{}
	}
	if s.Devices == nil {
		s.Devices = map[string]Device{}
	}
	return s, nil
}

func (s *MemStore) saveLocked() error {
	if s.path == "" {
		return nil
	}
	b, _ := json.Marshal(s)
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func (s *MemStore) PutInstance(i Instance) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if old, ok := s.Instances[i.ID]; ok {
		if !ed25519.PublicKey(old.PublicKey).Equal(ed25519.PublicKey(i.PublicKey)) {
			return ErrConflict
		}
		return nil
	}
	s.Instances[i.ID] = i
	return s.saveLocked()
}

func (s *MemStore) Instance(id string) (Instance, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i, ok := s.Instances[id]
	if !ok {
		return Instance{}, ErrNotFound
	}
	return i, nil
}

func (s *MemStore) PutDevice(d Device) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Devices[d.Handle] = d
	return s.saveLocked()
}

func (s *MemStore) Device(h string) (Device, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.Devices[h]
	if !ok {
		return Device{}, ErrNotFound
	}
	return d, nil
}

func (s *MemStore) DeleteDevice(instanceID, h string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.Devices[h]
	if !ok || d.InstanceID != instanceID {
		return ErrNotFound
	}
	delete(s.Devices, h)
	return s.saveLocked()
}

func (s *MemStore) CountDevices(instanceID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, d := range s.Devices {
		if d.InstanceID == instanceID {
			n++
		}
	}
	return n
}
