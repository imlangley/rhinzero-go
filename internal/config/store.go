package config

import (
	"encoding/json"
	"errors"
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
	// version counts accepted updates, so an editor can tell that the config
	// moved under it.
	version  atomic.Uint64
	onChange func(origin string, before, after *FileConfig)
}

// ErrConfigChanged means the config moved since the caller read it.
var ErrConfigChanged = errors.New("config: changed since it was read")

// NewManager wraps an already-loaded config, persisted at path on Update.
func NewManager(path string, cfg *FileConfig) *Manager {
	m := &Manager{path: path}
	m.version.Store(1)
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
	return m.UpdateFrom("", 0, fn)
}

// Version identifies the current snapshot; it never is 0.
func (m *Manager) Version() uint64 { return m.version.Load() }

// SetOnChange installs the observer of accepted updates. Call it once at boot.
func (m *Manager) SetOnChange(fn func(origin string, before, after *FileConfig)) {
	m.updateMu.Lock()
	defer m.updateMu.Unlock()
	m.onChange = fn
}

// UpdateFrom is Update with an origin for the observer. A nonzero version must
// still be current, or nothing changes and ErrConfigChanged is returned.
func (m *Manager) UpdateFrom(origin string, version uint64, fn func(*FileConfig) error) error {
	if fn == nil {
		return nil
	}
	m.updateMu.Lock()
	defer m.updateMu.Unlock()
	if version != 0 && version != m.version.Load() {
		return ErrConfigChanged
	}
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
	m.version.Add(1)
	if m.onChange != nil {
		m.onChange(origin, current, next)
	}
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
