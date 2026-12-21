// Package bridgehub is the AdapterKey-indexed registry of the driver capability
// bridges a RuntimeHost supervises.
//
// Each resident driver (Paseo, Orca, Cindy, T3 Code, Antigravity, OpenCode,
// Kiro, Cursor ACP, ...) registers one Entry keyed by agentexec.AdapterKey. The
// registry owns only the table and its ordering; the concrete bridge state and
// its lifecycle stay in the node package, which supplies State and the Enable /
// Stop hooks. Depending only on agentexec keeps this package node-free so the
// same table shape can later hold plugin or remote drivers (Wave 7).
//
// Registration is assembly-time (NewRuntimeHost, before Serve); the map itself is
// mutex-guarded because Resolve, State and ordered shutdown race with the
// bridges' own goroutines and tests exercise concurrent register/attach/detach.
//
//persona:layer library
package bridgehub

import (
	"errors"
	"fmt"
	"sync"

	"github.com/nwverse/persona/server/internal/agentexec"
)

// Key indexes a bridge. It is the same adapter identity the launcher resolver
// uses, so the bridge table and the launch table never grow separate key types.
type Key = agentexec.AdapterKey

// ProtocolLocal marks a bridge running in the node process. A plugin or remote
// driver registers the same family under a different protocol in a later wave.
const ProtocolLocal agentexec.Protocol = "local-bridge"

// LocalKey builds the key for a driver hosted in this node process. family is
// the stable engine/runtime id already carried on the wire.
func LocalKey(family string) Key {
	return Key{Family: agentexec.Family(family), Protocol: ProtocolLocal}
}

// StateAs returns the concrete *T held for key. For a key absent from the
// table (a zero-value Registry in a white-box fixture) it lazily stores a new
// T, so the pointer stays stable for the registry's lifetime.
func StateAs[T any](r *Registry, key Key) *T {
	return r.State(key, func() any { return new(T) }).(*T)
}

// ErrNotFound is the sentinel wrapped by a missing-registration error. Callers
// use errors.Is to distinguish an unregistered driver from a failed bridge call.
var ErrNotFound = errors.New("bridgehub: bridge not registered")

// ErrDuplicate is wrapped when the same key is registered twice; assembly-time
// duplicate registration is a programming error.
var ErrDuplicate = errors.New("bridgehub: bridge already registered")

// ErrInvalidKey is wrapped when a key lacks a family or protocol.
var ErrInvalidKey = errors.New("bridgehub: invalid adapter key")

// NotFoundError names the key that was not registered.
type NotFoundError struct{ key Key }

// Key is the unregistered key.
func (e *NotFoundError) Key() Key { return e.key }

func (e *NotFoundError) Error() string {
	return fmt.Sprintf("%s: %s/%s", ErrNotFound, e.key.Family, e.key.Protocol)
}

func (e *NotFoundError) Unwrap() error { return ErrNotFound }

// DuplicateError names the key registered twice.
type DuplicateError struct{ key Key }

// Key is the duplicated key.
func (e *DuplicateError) Key() Key { return e.key }

func (e *DuplicateError) Error() string {
	return fmt.Sprintf("%s: %s/%s", ErrDuplicate, e.key.Family, e.key.Protocol)
}

func (e *DuplicateError) Unwrap() error { return ErrDuplicate }

// Entry is one registered driver bridge. The concrete bridge state is owned by
// the registering package; Enable turns the bridge on/off and Stop performs the
// ordered, reason-labelled shutdown. Both hooks may be nil for a state-only
// entry. Fields stay unexported: this is technical registration shape, not a
// domain record.
type Entry struct {
	key    Key
	driver string
	state  any
	enable func(enabled bool)
	stop   func(reason string)
}

// NewEntry builds a bridge entry.
func NewEntry(key Key, driver string, state any, enable func(bool), stop func(string)) Entry {
	return Entry{key: key, driver: driver, state: state, enable: enable, stop: stop}
}

// Key indexes the entry.
func (e *Entry) Key() Key { return e.key }

// Driver is the stable driver/family id.
func (e *Entry) Driver() string { return e.driver }

// State is the registering package's concrete bridge state.
func (e *Entry) State() any { return e.state }

// HooksBound reports whether both lifecycle hooks are supplied.
func (e *Entry) HooksBound() bool { return e.enable != nil && e.stop != nil }

// Enable invokes the on/off hook; a nil hook is a no-op.
func (e *Entry) Enable(on bool) {
	if e.enable != nil {
		e.enable(on)
	}
}

// Stop invokes the shutdown hook; a nil hook is a no-op.
func (e *Entry) Stop(reason string) {
	if e.stop != nil {
		e.stop(reason)
	}
}

// Registry is a concurrency-safe, insertion-ordered map of bridge entries. The
// zero value is usable (its map is initialised lazily).
type Registry struct {
	mu      sync.RWMutex
	entries map[Key]*Entry
	order   []Key
}

// New returns an empty registry.
func New() *Registry { return &Registry{entries: make(map[Key]*Entry)} }

func (r *Registry) initLocked() {
	if r.entries == nil {
		r.entries = make(map[Key]*Entry)
	}
}

// Register adds e under e.Key. An empty family/protocol or a duplicate key is an
// error; the caller (assembly) treats it as a programming fault.
func (r *Registry) Register(e Entry) error {
	if e.key.Family == "" || e.key.Protocol == "" {
		return fmt.Errorf("%w: %q/%q", ErrInvalidKey, e.key.Family, e.key.Protocol)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.initLocked()
	if _, exists := r.entries[e.key]; exists {
		return &DuplicateError{key: e.key}
	}
	entry := e
	r.entries[e.key] = &entry
	r.order = append(r.order, e.key)
	return nil
}

// MustRegister registers e or panics. It is for the fixed assembly table where a
// duplicate or invalid key can only be a compile-time programming mistake.
func (r *Registry) MustRegister(e Entry) {
	if err := r.Register(e); err != nil {
		panic(err)
	}
}

// Resolve returns the entry for key or a *NotFoundError wrapping ErrNotFound.
func (r *Registry) Resolve(key Key) (*Entry, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if e, ok := r.entries[key]; ok {
		return e, nil
	}
	return nil, &NotFoundError{key: key}
}

// MustResolve returns the entry or panics. Use only for keys the assembly table
// is guaranteed to register.
func (r *Registry) MustResolve(key Key) *Entry {
	e, err := r.Resolve(key)
	if err != nil {
		panic(err)
	}
	return e
}

// Has reports whether key is registered.
func (r *Registry) Has(key Key) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.entries[key]
	return ok
}

// State returns the registered state for key. When key is absent it creates a
// bare state with newState and stores it, giving zero-value RuntimeHost fixtures
// a stable, non-nil concrete state without requiring NewRuntimeHost. Production
// registers every key before Serve, so the factory is only reached by tests.
func (r *Registry) State(key Key, newState func() any) any {
	r.mu.RLock()
	if e, ok := r.entries[key]; ok {
		state := e.state
		r.mu.RUnlock()
		return state
	}
	r.mu.RUnlock()

	r.mu.Lock()
	defer r.mu.Unlock()
	r.initLocked()
	if e, ok := r.entries[key]; ok { // a concurrent caller won the lazy create
		return e.state
	}
	state := newState()
	r.entries[key] = &Entry{key: key, state: state}
	r.order = append(r.order, key)
	return state
}

// Keys returns the registered keys in insertion order.
func (r *Registry) Keys() []Key {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return append([]Key(nil), r.order...)
}

// Len returns the number of registered bridges.
func (r *Registry) Len() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.entries)
}

// Range calls fn for each entry in insertion order until fn returns false. The
// entry is a shared pointer: its State is governed by the bridge's own locks.
func (r *Registry) Range(fn func(*Entry) bool) {
	r.mu.RLock()
	keys := append([]Key(nil), r.order...)
	r.mu.RUnlock()
	for _, key := range keys {
		r.mu.RLock()
		e := r.entries[key]
		r.mu.RUnlock()
		if e == nil {
			continue
		}
		if !fn(e) {
			return
		}
	}
}
