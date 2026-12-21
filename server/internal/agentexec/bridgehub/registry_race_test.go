package bridgehub

import (
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
)

// TestRegistryConcurrentAccess runs resolve/enable/stop/state/range concurrently
// against the same table. It must pass under -race with no reports.
func TestRegistryConcurrentAccess(t *testing.T) {
	r := New()
	const drivers = 16
	keys := make([]Key, drivers)
	var calls atomic.Int64
	for i := range drivers {
		id := strconv.Itoa(i)
		key := testKey("d" + id)
		keys[i] = key
		r.MustRegister(NewEntry(key, "d"+id, &fakeState{id: "d" + id},
			func(bool) { calls.Add(1) }, func(string) { calls.Add(1) }))
	}

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 2000 {
				for _, key := range keys {
					e, err := r.Resolve(key)
					if err != nil {
						t.Errorf("Resolve: %v", err)
						return
					}
					e.Enable(true)
					e.Enable(false)
					if _, ok := e.State().(*fakeState); !ok {
						t.Errorf("state type %T", e.State())
						return
					}
				}
			}
		}()
	}
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 2000 {
				r.Range(func(e *Entry) bool {
					e.Stop("race")
					return true
				})
				_ = r.Keys()
				_ = r.Len()
			}
		}()
	}
	// Concurrent lazy state on a key that is never registered.
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			key := testKey("lazy-race")
			for range 1000 {
				r.State(key, func() any { return &fakeState{id: "lazy-race"} })
			}
		}()
	}
	wg.Wait()
	if r.Len() != drivers+1 {
		t.Fatalf("Len = %d, want %d", r.Len(), drivers+1)
	}
}
