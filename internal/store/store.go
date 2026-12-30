// Package store provides transactional persistence for Wasl MVP-1 state.
package store

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/0x-70da/wasl/internal/model"
)

// State is the complete persisted state of the backend.
type State struct {
	Intents        map[string]*model.Intent          `json:"intents"`
	Events         map[string]*model.Event           `json:"events"` // keyed by event_hash
	Nonces         map[string]int64                  `json:"nonces"` // nonce -> expiry unix seconds
	Matches        map[string]*model.Match           `json:"matches"`
	ReviewItems    map[string]*model.ReviewItem      `json:"review_items"`
	Deliveries     map[string]*model.WebhookDelivery `json:"deliveries"`
	SenderBindings map[string]*model.SenderBinding   `json:"sender_bindings"`
	Devices        map[string]*model.Device          `json:"devices"`
}

func NewState() *State {
	return &State{
		Intents:        make(map[string]*model.Intent),
		Events:         make(map[string]*model.Event),
		Nonces:         make(map[string]int64),
		Matches:        make(map[string]*model.Match),
		ReviewItems:    make(map[string]*model.ReviewItem),
		Deliveries:     make(map[string]*model.WebhookDelivery),
		SenderBindings: make(map[string]*model.SenderBinding),
		Devices:        make(map[string]*model.Device),
	}
}

// Clone returns a deep copy of the state via JSON round-trip.
func (s *State) Clone() (*State, error) {
	b, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	var out State
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	if out.Intents == nil {
		out.Intents = make(map[string]*model.Intent)
	}
	if out.Events == nil {
		out.Events = make(map[string]*model.Event)
	}
	if out.Nonces == nil {
		out.Nonces = make(map[string]int64)
	}
	if out.Matches == nil {
		out.Matches = make(map[string]*model.Match)
	}
	if out.ReviewItems == nil {
		out.ReviewItems = make(map[string]*model.ReviewItem)
	}
	if out.Deliveries == nil {
		out.Deliveries = make(map[string]*model.WebhookDelivery)
	}
	if out.SenderBindings == nil {
		out.SenderBindings = make(map[string]*model.SenderBinding)
	}
	if out.Devices == nil {
		out.Devices = make(map[string]*model.Device)
	}
	return &out, nil
}

// Store exposes read-only and transactional-mutation access to state.
// Callers must never mutate the State passed to View.
type Store interface {
	View(fn func(*State) error) error
	Update(fn func(*State) error) error
}

// JSONFileStore is an embedded, mutex-guarded JSON-file store. Every Update
// applies fn to a copy and commits it with an atomic rename, so neither an
// error in fn nor a failed write can leave partially-updated state.
type JSONFileStore struct {
	mu    sync.Mutex
	path  string
	state *State
}

// Open loads an existing JSON state file or creates an empty one at path.
func Open(path string) (*JSONFileStore, error) {
	if path == "" {
		return nil, fmt.Errorf("store: empty path")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("store: mkdir: %w", err)
	}
	s := &JSONFileStore{path: path, state: NewState()}
	b, err := os.ReadFile(path)
	if err == nil {
		if err := json.Unmarshal(b, s.state); err != nil {
			return nil, fmt.Errorf("store: load %s: %w", path, err)
		}
		// Ensure all maps are initialized for older/partial state files.
		fresh := NewState()
		if s.state.Intents == nil {
			s.state.Intents = fresh.Intents
		}
		if s.state.Events == nil {
			s.state.Events = fresh.Events
		}
		if s.state.Nonces == nil {
			s.state.Nonces = fresh.Nonces
		}
		if s.state.Matches == nil {
			s.state.Matches = fresh.Matches
		}
		if s.state.ReviewItems == nil {
			s.state.ReviewItems = fresh.ReviewItems
		}
		if s.state.Deliveries == nil {
			s.state.Deliveries = fresh.Deliveries
		}
		if s.state.SenderBindings == nil {
			s.state.SenderBindings = fresh.SenderBindings
		}
		if s.state.Devices == nil {
			s.state.Devices = fresh.Devices
		}
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("store: read %s: %w", path, err)
	} else if err := s.persist(s.state); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *JSONFileStore) Path() string { return s.path }

func (s *JSONFileStore) View(fn func(*State) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return fn(s.state)
}

func (s *JSONFileStore) Update(fn func(*State) error) error {
	if fn == nil {
		return fmt.Errorf("store: nil update function")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next, err := s.state.Clone()
	if err != nil {
		return fmt.Errorf("store: clone: %w", err)
	}
	if err := fn(next); err != nil {
		return err
	}
	if err := s.persist(next); err != nil {
		return err
	}
	s.state = next
	return nil
}

func (s *JSONFileStore) persist(st *State) error {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("store: marshal: %w", err)
	}
	b = append(b, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".wasl-state-*.tmp")
	if err != nil {
		return fmt.Errorf("store: temp file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("store: chmod: %w", err)
	}
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("store: write: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("store: sync: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("store: close: %w", err)
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		return fmt.Errorf("store: rename: %w", err)
	}
	cleanup = false
	if dir, err := os.Open(filepath.Dir(s.path)); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	return nil
}

// PurgeExpiredNonces removes nonces whose replay-protection window has elapsed.
func (s *State) PurgeExpiredNonces(now time.Time) {
	unix := now.Unix()
	for nonce, exp := range s.Nonces {
		if exp < unix {
			delete(s.Nonces, nonce)
		}
	}
}
