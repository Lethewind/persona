package bridgehub

import (
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec"
)

func testKey(family string) Key {
	return Key{Family: agentexec.Family(family), Protocol: ProtocolLocal}
}

// TestRegistryRegisterResolveTable drives the register/resolve/attach/detach
// (Enable on/off) lifecycle for every driver shape the node table carries. The
// nine rows mirror the RuntimeHost bridge set; the concrete node-side equivalence
// is asserted in the node root package.
func TestRegistryRegisterResolveTable(t *testing.T) {
	drivers := []string{
		"paseo", "orca", "cindy", "t3code",
		"agy", "antigravity-desktop", "opencode", "kiro", "cursor-acp",
	}

	r := New()
	enabled := map[string]bool{}
	var enableMu sync.Mutex
	stops := []string{}
	var stopMu sync.Mutex

	for _, id := range drivers {
		id := id
		key := testKey(id)
		state := &fakeState{id: id}
		err := r.Register(NewEntry(key, id, state, func(on bool) {
			enableMu.Lock()
			enabled[id] = on
			enableMu.Unlock()
		}, func(reason string) {
			stopMu.Lock()
			stops = append(stops, id+":"+reason)
			stopMu.Unlock()
		}))
		if err != nil {
			t.Fatalf("Register(%s): %v", id, err)
		}
	}

	if got := r.Len(); got != len(drivers) {
		t.Fatalf("Len = %d, want %d", got, len(drivers))
	}
	keys := r.Keys()
	if len(keys) != len(drivers) {
		t.Fatalf("Keys len = %d, want %d", len(keys), len(drivers))
	}
	for i, id := range drivers {
		if keys[i].Family != agentexec.Family(id) {
			t.Fatalf("Keys[%d] = %q, want %q (insertion order)", i, keys[i].Family, id)
		}
	}

	for _, id := range drivers {
		key := testKey(id)
		e, err := r.Resolve(key)
		if err != nil {
			t.Fatalf("Resolve(%s): %v", id, err)
		}
		if e.Driver() != id {
			t.Fatalf("Resolve(%s).Driver = %q", id, e.Driver())
		}
		state, ok := e.State().(*fakeState)
		if !ok || state.id != id {
			t.Fatalf("Resolve(%s).State = %#v, want *fakeState{%s}", id, e.State(), id)
		}
		// Attach/enable then detach/disable through the registered hook.
		e.Enable(true)
		e.Enable(false)
		e.Stop("shutdown")
	}

	enableMu.Lock()
	defer enableMu.Unlock()
	for _, id := range drivers {
		if enabled[id] {
			t.Fatalf("driver %s left enabled after detach", id)
		}
	}
	if len(stops) != len(drivers) {
		t.Fatalf("stop calls = %d, want %d", len(stops), len(drivers))
	}
}

type fakeState struct{ id string }

func TestRegistryMissingRegistrationIsTypedError(t *testing.T) {
	r := New()
	key := testKey("absent")
	if _, err := r.Resolve(key); err == nil {
		t.Fatal("Resolve missing key returned nil error")
	} else {
		var nf *NotFoundError
		if !errors.As(err, &nf) {
			t.Fatalf("error %T is not *NotFoundError: %v", err, err)
		}
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("error does not wrap ErrNotFound: %v", err)
		}
		if nf.Key() != key {
			t.Fatalf("NotFoundError.Key = %+v, want %+v", nf.Key(), key)
		}
	}
	if r.Has(key) {
		t.Fatal("Has(missing) = true")
	}
	if _, ok := func() (any, bool) {
		defer func() { recover() }()
		r.MustResolve(key)
		return nil, true
	}(); ok {
		t.Fatal("MustResolve missing key did not panic")
	}
}

func TestRegistryRejectsDuplicateAndInvalidKey(t *testing.T) {
	r := New()
	key := testKey("agy")
	if err := r.Register(NewEntry(key, "", nil, nil, nil)); err != nil {
		t.Fatal(err)
	}
	if err := r.Register(NewEntry(key, "", nil, nil, nil)); err == nil {
		t.Fatal("duplicate Register succeeded")
	} else if !errors.Is(err, ErrDuplicate) {
		t.Fatalf("duplicate error %v does not wrap ErrDuplicate", err)
	}
	if err := r.Register(NewEntry(Key{Family: "x"}, "", nil, nil, nil)); err == nil || !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("empty protocol error = %v, want ErrInvalidKey", err)
	}
	if err := r.Register(NewEntry(Key{Protocol: ProtocolLocal}, "", nil, nil, nil)); err == nil || !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("empty family error = %v, want ErrInvalidKey", err)
	}
}

func TestRegistryStateGetOrCreateIsStable(t *testing.T) {
	r := New()
	key := testKey("lazy")
	calls := 0
	first := r.State(key, func() any {
		calls++
		return &fakeState{id: "lazy"}
	})
	second := r.State(key, func() any {
		calls++
		return &fakeState{id: "lazy-other"}
	})
	if first != second {
		t.Fatal("State returned different pointers for the same key")
	}
	if calls != 1 {
		t.Fatalf("factory calls = %d, want 1", calls)
	}
	if !r.Has(key) {
		t.Fatal("lazy State did not register the key")
	}
}

func TestRegistryRangeStops(t *testing.T) {
	r := New()
	for i := range 5 {
		r.MustRegister(NewEntry(testKey(fmt.Sprintf("d%d", i)), fmt.Sprintf("d%d", i), nil, nil, nil))
	}
	seen := 0
	r.Range(func(*Entry) bool {
		seen++
		return seen < 3
	})
	if seen != 3 {
		t.Fatalf("Range visited %d, want 3 after stop", seen)
	}
}
