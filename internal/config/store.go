package config

import (
	"encoding/json"
	"sync"
	"sync/atomic"
)

// Manager is a thread-safe holder of the current FileConfig. Snapshot reads
// are a single atomic pointer load — safe on the bot's hot path with zero
// locking. Update serializes mutations and persists each accepted change.
type Manager struct {
	path string
	ptr  atomic.Pointer[FileConfig]
	// updateMu serializes Update: lost updates are impossible because each
	// mutation copies-then-stores under this lock.
	updateMu sync.Mutex
}

// NewManager wraps an already-loaded config, persisted at path on Update.
func NewManager(path string, cfg *FileConfig) *Manager {
	m := &Manager{path: path}
	m.ptr.Store(cfg)
	return m
}

// Snapshot returns the current config. The returned pointer is treated as
// read-only; callers must not mutate it (mutate via Update).
func (m *Manager) Snapshot() *FileConfig {
	return m.ptr.Load()
}

// Update applies fn to a deep copy of the snapshot; if fn returns nil, the new
// state is persisted atomically and becomes the published snapshot. The copy
// shares no state with the published snapshot, so concurrent readers never
// observe partial writes.
func (m *Manager) Update(fn func(*FileConfig) error) error {
	if fn == nil {
		return nil
	}
	m.updateMu.Lock()
	defer m.updateMu.Unlock()
	current := m.ptr.Load()
	next, err := deepCopyFileConfig(current)
	if err != nil {
		return err
	}
	if err := fn(next); err != nil {
		return err
	}
	if err := SaveFileAtomic(m.path, next); err != nil {
		return err
	}
	m.ptr.Store(next)
	return nil
}

// deepCopyFileConfig round-trips through JSON — extras preservation is part of
// MarshalJSON/UnmarshalJSON, so unknown operator fields survive every update.
func deepCopyFileConfig(cfg *FileConfig) (*FileConfig, error) {
	if cfg == nil {
		return nil, ErrConfigNil
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	var out FileConfig
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
