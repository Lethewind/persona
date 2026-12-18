package agentexec_test

import (
	"errors"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec"
)

// TestDynamicTableBuiltinWins proves an external registration can never
// overwrite a built-in slot and gets the typed conflict error.
func TestDynamicTableBuiltinWins(t *testing.T) {
	var table agentexec.Table[agentexec.ModelInvoker]
	key := agentexec.AdapterKey{Family: "claude", Protocol: "cli"}
	if err := table.Register(key, invoker{}); err != nil {
		t.Fatal(err)
	}

	h, err := table.RegisterDynamic(key, invoker{})
	if err == nil {
		t.Fatal("dynamic registration over a built-in key succeeded")
	}
	var conflict *agentexec.BuiltinKeyError
	if !errors.As(err, &conflict) || !errors.Is(err, agentexec.ErrBuiltinKey) {
		t.Fatalf("want *BuiltinKeyError wrapping ErrBuiltinKey, got %T: %v", err, err)
	}
	if conflict.Key != key {
		t.Fatalf("conflict key = %+v, want %+v", conflict.Key, key)
	}
	if h != (agentexec.Handle{}) {
		t.Fatal("a rejected registration must return the zero handle")
	}
	// The built-in value is untouched and still revocable only via the
	// assembly path (dynamic Unregister must never remove it).
	if _, ok := table.Lookup(key); !ok {
		t.Fatal("built-in slot lost after rejected dynamic registration")
	}
	if table.Unregister(h) {
		t.Fatal("zero/rejected handle must not unregister anything")
	}
	if _, ok := table.Lookup(key); !ok {
		t.Fatal("built-in slot removed by a rejected handle")
	}
}

// TestDynamicTableGenerationRevocation pins the precise-unregister rule: a
// stale handle from the old connection cannot delete the slot a reconnect
// established.
func TestDynamicTableGenerationRevocation(t *testing.T) {
	var table agentexec.Table[agentexec.ModelInvoker]
	key := agentexec.AdapterKey{Family: "ext.demo.driver", Protocol: "cli"}

	first, err := table.RegisterDynamic(key, invoker{})
	if err != nil {
		t.Fatal(err)
	}
	second, err := table.RegisterDynamic(key, invoker{})
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("each registration must mint a distinct handle")
	}

	// The old connection's late leave arrives after the reconnect replaced the
	// slot: it must be a no-op.
	if table.Unregister(first) {
		t.Fatal("stale generation handle must not revoke the newer slot")
	}
	if _, ok := table.Lookup(key); !ok {
		t.Fatal("newer registration was removed by a stale leave")
	}

	// The current handle revokes exactly once; a second revoke is false.
	if !table.Unregister(second) {
		t.Fatal("current generation handle must revoke its slot")
	}
	if _, ok := table.Lookup(key); ok {
		t.Fatal("slot still present after current handle unregistered")
	}
	if table.Unregister(second) {
		t.Fatal("repeated unregister must report false")
	}
}

// TestDynamicTableDistinctKeysAndEmptyHandle keeps key isolation.
func TestDynamicTableDistinctKeysAndEmptyHandle(t *testing.T) {
	var table agentexec.Table[agentexec.ModelInvoker]
	k1 := agentexec.AdapterKey{Family: "a", Protocol: "cli"}
	k2 := agentexec.AdapterKey{Family: "b", Protocol: "cli"}
	h1, err := table.RegisterDynamic(k1, invoker{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := table.RegisterDynamic(k2, invoker{}); err != nil {
		t.Fatal(err)
	}
	if !table.Unregister(h1) {
		t.Fatal("h1 should remove only k1")
	}
	if _, ok := table.Lookup(k1); ok {
		t.Fatal("k1 not removed")
	}
	if _, ok := table.Lookup(k2); !ok {
		t.Fatal("k2 must survive removal of k1")
	}
	// A handle for an unknown key is false, never a panic.
	if table.Unregister(agentexec.Handle{}) {
		t.Fatal("zero handle must not unregister")
	}
}

// TestDynamicTableConcurrentRegisterLookupUnregister races the dynamic
// lifecycle against readers; run under -race -count=2. Each writer registers,
// observes and revokes its own generation every iteration; a revoke that loses
// to a newer generation is a safe no-op, which the generation test covers.
func TestDynamicTableConcurrentRegisterLookupUnregister(t *testing.T) {
	var r agentexec.Registry
	key := agentexec.AdapterKey{Family: "ext.race.driver", Protocol: "cli"}
	if err := r.ModelInvokers.Register(agentexec.AdapterKey{Family: "builtin", Protocol: "cli"}, invoker{}); err != nil {
		t.Fatal(err)
	}

	const goroutines = 16
	var wg sync.WaitGroup
	for range goroutines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 200 {
				h, err := r.ModelInvokers.RegisterDynamic(key, invoker{})
				if err != nil {
					t.Errorf("register dynamic: %v", err)
					return
				}
				// Presence is not asserted here: a concurrent writer may replace
				// and revoke the shared key in the gap below. The sequential
				// generation tests own those invariants; this loop exists to
				// race the locked map and the copy boundary.
				_, _ = r.ModelInvokers.Lookup(key)
				_ = r.ModelInvokers.Keys()
				_ = r.Descriptors.Keys()
				_ = r.ModelInvokers.Unregister(h) // may be stale if another writer replaced it
			}
		}()
	}
	// Readers concurrently scan descriptors and the invoker table.
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 200 {
				_, _ = r.ModelInvokers.Lookup(key)
				_ = r.ModelInvokers.Keys()
				_, _ = r.DescriptorByFamily("builtin")
			}
		}()
	}
	wg.Wait()
}
