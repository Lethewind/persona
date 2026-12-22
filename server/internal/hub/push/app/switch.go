package app

import (
	"context"
	"errors"
	"sync"
	"time"
)

// defaultSwitchTTL matches the hub's gradingConfigTTL: while pushes arrive, a
// cached owner switch is refreshed in the background at most once per interval.
const defaultSwitchTTL = 15 * time.Second

// SwitchRead reads the persisted owner switch. ok is false when the store did
// not answer. A successful read of an absent row returns (true, false, true):
// grading defaults on and was not explicitly configured.
type SwitchRead func() (enabled, explicit, ok bool)

// SwitchWrite persists one owner switch value. The hub adapter owns the store
// timeout and the choice between the versioned switch transaction and a plain
// setting write.
type SwitchWrite func(context.Context, bool) error

// Switch owns the owner's push-grading switch state: the last known value, its
// TTL-bounded background refresh, the generation that fences a read started
// before a newer write, and serialized user writes. A successful Set updates
// the snapshot and invalidates the associated effective-config Cache.
//
// All fields are unexported; callers observe only State/Enabled and change the
// durable value through Set.
type Switch struct {
	mu        sync.Mutex
	now       func() time.Time
	ttl       time.Duration
	available func() bool
	read      SwitchRead
	write     SwitchWrite
	cache     *Cache

	writeMu    sync.Mutex
	cached     *bool
	explicit   bool
	cachedAt   time.Time
	refreshing bool
	version    uint64
}

// NewSwitch builds the switch owner. available reports whether a store is
// attached; nil means a non-nil read port is always available. cache may be nil
// when the caller does not use an effective-config cache.
func NewSwitch(
	ttl time.Duration,
	now func() time.Time,
	cache *Cache,
	available func() bool,
	read SwitchRead,
	write SwitchWrite,
) *Switch {
	if ttl <= 0 {
		ttl = defaultSwitchTTL
	}
	if now == nil {
		now = time.Now
	}
	return &Switch{now: now, ttl: ttl, cache: cache, available: available, read: read, write: write}
}

// State reports the last known switch value without waiting on the store. The
// zero value and a nil receiver default to on and not explicit, matching an
// absent hub.ln_mode row. A stale cached value starts at most one background
// refresh and continues to serve the last known answer.
func (s *Switch) State() (enabled, explicit bool) {
	if s == nil {
		return false, false
	}
	s.mu.Lock()
	startRefresh := false
	var version uint64
	if s.canReadLocked() && !s.refreshing && (s.cached == nil || s.now().Sub(s.cachedAt) >= s.ttl) {
		s.refreshing = true
		version = s.version
		startRefresh = true
	}
	if s.cached == nil {
		enabled, explicit = true, false
	} else {
		enabled, explicit = *s.cached, s.explicit
	}
	s.mu.Unlock()
	if startRefresh {
		go s.refresh(version)
	}
	return enabled, explicit
}

// Enabled reports whether grading is on.
func (s *Switch) Enabled() bool {
	enabled, _ := s.State()
	return enabled
}

// Load performs the startup read synchronously. A failed read leaves the state
// untouched: before the first successful read that is the default-on,
// not-explicit answer.
func (s *Switch) Load() {
	if s == nil || s.read == nil {
		return
	}
	enabled, explicit, ok := s.read()
	if ok {
		s.adopt(enabled, explicit, false)
	}
}

// Refresh performs one refresh synchronously when none is already in flight.
// State starts the same operation in the background; tests and assembly use it
// when they need deterministic completion.
func (s *Switch) Refresh() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.refreshing || !s.canReadLocked() {
		s.mu.Unlock()
		return
	}
	s.refreshing = true
	version := s.version
	s.mu.Unlock()
	s.refresh(version)
}

// Set serializes one durable owner write. A failed write leaves both the cached
// value and the generation untouched. After success it adopts the written
// value as explicit, advances the generation so an older refresh cannot undo
// it, and invalidates the effective-config cache before returning.
func (s *Switch) Set(ctx context.Context, enabled bool) error {
	if s == nil || s.write == nil {
		return errors.New("push settings are not available")
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.write(ctx, enabled); err != nil {
		return err
	}
	s.adopt(enabled, true, true)
	if s.cache != nil {
		s.cache.Invalidate()
	}
	return nil
}

// Override pins an in-memory value and fences any refresh that started before
// it. It does not persist the value or invalidate the effective-config cache.
// Hub tests use it to assemble a pusher without a store; production startup
// reads go through Load and user writes through Set.
func (s *Switch) Override(enabled, explicit bool) {
	if s == nil {
		return
	}
	s.adopt(enabled, explicit, true)
}

func (s *Switch) canReadLocked() bool {
	if s.read == nil {
		return false
	}
	return s.available == nil || s.available()
}

func (s *Switch) adopt(enabled, explicit bool, bumpVersion bool) {
	s.mu.Lock()
	v := enabled
	s.cached = &v
	s.explicit = explicit
	s.cachedAt = s.now()
	if bumpVersion {
		s.version++
	}
	s.mu.Unlock()
}

// refresh applies a read that began at version. A successful Set meanwhile
// advanced the generation, so a mismatched read is discarded wholesale.
func (s *Switch) refresh(version uint64) {
	enabled, explicit, ok := s.read()
	s.mu.Lock()
	s.refreshing = false
	if version != s.version {
		s.mu.Unlock()
		return
	}
	if ok {
		s.storeLocked(enabled, explicit)
	} else if s.cached != nil {
		// Keep the last answer and try again after another TTL interval.
		s.cachedAt = s.now()
	}
	s.mu.Unlock()
}

// storeLocked replaces the cached answer. s.mu is held.
func (s *Switch) storeLocked(enabled, explicit bool) {
	v := enabled
	s.cached = &v
	s.explicit = explicit
	s.cachedAt = s.now()
}
