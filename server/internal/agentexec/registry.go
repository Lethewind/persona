package agentexec

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
)

// ErrBuiltinKey is returned when a dynamic/external registration tries to
// occupy a key a built-in adapter owns. Built-ins always win arbitration;
// callers degrade to the built-in slot instead of overwriting it.
var ErrBuiltinKey = errors.New("agentexec: adapter key is owned by a built-in driver")

// BuiltinKeyError names the reserved key a dynamic registration rejected.
// Use errors.Is(err, ErrBuiltinKey) to classify it.
type BuiltinKeyError struct {
	Key AdapterKey
}

func (e *BuiltinKeyError) Error() string {
	return fmt.Sprintf("%s: %q/%q", ErrBuiltinKey, e.Key.Family, e.Key.Protocol)
}

// Unwrap exposes ErrBuiltinKey for errors.Is.
func (e *BuiltinKeyError) Unwrap() error { return ErrBuiltinKey }

// Table indexes one capability. Built-in entries are registered during
// assembly before concurrent readers use Lookup or Keys; external/remote
// entries may be registered and revoked at runtime through RegisterDynamic
// and Unregister. The zero table is ready to use.
type Table[T any] struct {
	mu      sync.RWMutex
	entries map[AdapterKey]tableEntry[T]
	// generation is the monotonic counter for dynamic slots. Every
	// RegisterDynamic increments it; a Handle carries the generation its
	// registration owned so a stale revoke after replacement is a no-op.
	generation uint64
}

// tableEntry keeps the stored value together with its arbitration and
// revocation metadata.
type tableEntry[T any] struct {
	value   T
	gen     uint64
	builtin bool
}

// Handle is the generation-bound token returned by RegisterDynamic. It is
// opaque outside this package: callers pass it back to Unregister exactly once
// per registration lifetime.
type Handle struct {
	key AdapterKey
	gen uint64
}

// cloner is implemented by value types that own mutable reference fields
// (slices/maps/pointers). A Table deep-copies such a value at Register and
// Lookup boundaries so a caller cannot alias the stored backing data and
// mutate the registry or a package global through a returned result.
type cloner[T any] interface {
	Clone() T
}

// copyOnBoundary returns a deep copy of v when its type implements Clone, and
// v unchanged otherwise (interface capabilities and immutable values).
func copyOnBoundary[T any](v T) T {
	if c, ok := any(v).(cloner[T]); ok {
		return c.Clone()
	}
	return v
}

func (k AdapterKey) valid() bool {
	return strings.TrimSpace(string(k.Family)) != "" && strings.TrimSpace(string(k.Protocol)) != ""
}

// Register adds a built-in capability during assembly. It keeps the
// register-before-Serve invariant: a duplicate key is a programming error,
// and a built-in slot can never be replaced or removed through the dynamic
// path.
func (t *Table[T]) Register(key AdapterKey, capability T) error {
	if !key.valid() {
		return fmt.Errorf("agentexec: incomplete adapter key %q/%q", key.Family, key.Protocol)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, exists := t.entries[key]; exists {
		return fmt.Errorf("agentexec: duplicate registration for %q/%q", key.Family, key.Protocol)
	}
	if t.entries == nil {
		t.entries = make(map[AdapterKey]tableEntry[T])
	}
	t.entries[key] = tableEntry[T]{value: copyOnBoundary(capability), builtin: true}
	return nil
}

// RegisterDynamic adds or replaces an external/remote capability at key.
//
// Arbitration is simple and stable:
//   - a built-in slot is never overwritten; the call returns *BuiltinKeyError
//     wrapping ErrBuiltinKey and the table is unchanged;
//   - an existing external slot is replaced by the newest generation, and the
//     returned Handle is the only token that can revoke the new slot;
//   - a missing key is inserted.
//
// The returned Handle must be retained for the connection's lifetime and
// passed to Unregister on disconnect.
func (t *Table[T]) RegisterDynamic(key AdapterKey, capability T) (Handle, error) {
	if !key.valid() {
		return Handle{}, fmt.Errorf("agentexec: incomplete adapter key %q/%q", key.Family, key.Protocol)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if entry, exists := t.entries[key]; exists && entry.builtin {
		return Handle{}, &BuiltinKeyError{Key: key}
	}
	if t.entries == nil {
		t.entries = make(map[AdapterKey]tableEntry[T])
	}
	t.generation++
	handle := Handle{key: key, gen: t.generation}
	t.entries[key] = tableEntry[T]{value: copyOnBoundary(capability), gen: handle.gen}
	return handle, nil
}

// Unregister removes the dynamic slot owned by handle. It returns false when
// the handle is stale (a newer connection already replaced the slot), unknown,
// or refers to a built-in entry; in every such case the current slot is left
// untouched. This makes a late leave from an old connection unable to delete a
// registration a reconnect established.
func (t *Table[T]) Unregister(handle Handle) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	entry, ok := t.entries[handle.key]
	if !ok || entry.builtin || entry.gen != handle.gen {
		return false
	}
	delete(t.entries, handle.key)
	return true
}

func (t *Table[T]) Lookup(key AdapterKey) (T, bool) {
	t.mu.RLock()
	entry, ok := t.entries[key]
	t.mu.RUnlock()
	if !ok {
		var zero T
		return zero, false
	}
	return copyOnBoundary(entry.value), true
}

// Keys returns a fresh list in family order, then protocol order.
func (t *Table[T]) Keys() []AdapterKey {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return slices.SortedFunc(maps.Keys(t.entries), func(a, b AdapterKey) int {
		return cmp.Or(cmp.Compare(a.Family, b.Family), cmp.Compare(a.Protocol, b.Protocol))
	})
}

// Registry lets an adapter provide exactly the capabilities it implements.
// The same key in two tables can be served by different implementations.
type Registry struct {
	Starters       Table[Starter]
	Senders        Table[Sender]
	Interrupters   Table[Interrupter]
	Stoppers       Table[Stopper]
	Discoverers    Table[Discoverer]
	HistoryReaders Table[HistoryReader]
	ModelCatalogs  Table[ModelCatalog]
	UsageReaders   Table[UsageReader]
	HookInstallers Table[HookInstaller]
	ModelInvokers  Table[ModelInvoker]
	Checkpointers  Table[Checkpointer]
	Restorers      Table[Restorer]
	// Detectors indexes the read-only TerminalDetector per adapter key. Like
	// the other tables it is registered during assembly and read concurrently
	// afterwards; the arbitrator additionally accepts dynamic plugin detectors
	// by runtime id for connect/disconnect revocation.
	Detectors Table[TerminalDetector]
	// Descriptors indexes the read-only DriverDescriptor facts by AdapterKey.
	// Built-in descriptors register at assembly; remote descriptors arrive
	// dynamically with each hello and are revoked by generation on leave.
	Descriptors Table[DriverDescriptor]
}
