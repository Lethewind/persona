package extension

import (
	"encoding/json"
	"fmt"
	"testing"
)

// lookupRegistry has n enabled built-ins: a third offer two tools each, the others only listen to an event.
func lookupRegistry(b *testing.B, n int) *Registry {
	b.Helper()
	r := offersFixture(b, n/3)
	for i := range n - n/3 {
		m := &Manifest{ID: fmt.Sprintf("example-listener-%02d", i), Version: "1.0.0",
			Contributes: map[string]json.RawMessage{"events": json.RawMessage(`[{"id":"main","subscribe":["kb.changed"]}]`)}}
		if i == 0 { // its readiness check reads its secrets too
			m.Runtime = &Runtime{Command: Command{Path: "example"}}
		}
		if err := r.AddBuiltin(m, b.TempDir(), true); err != nil {
			b.Fatal(err)
		}
	}
	return r
}

// BenchmarkOffersBetweenLookups lists the offers once after each kind of lookup or write.
func BenchmarkOffersBetweenLookups(b *testing.B) {
	canonical := func(_ *testing.B, r *Registry) { r.CanonicalID("example-listener-01") }
	missing := func(id string) func(*testing.B, *Registry) {
		return func(b *testing.B, r *Registry) { r.Missing(b.Context(), r.Get(id)) }
	}
	for _, c := range []struct {
		name       string
		extensions int
		between    func(*testing.B, *Registry)
	}{
		{"lookup", 9, canonical},
		{"lookup", 24, canonical},
		{"lookup", 63, canonical},
		{"event", 24, func(_ *testing.B, r *Registry) {
			for _, id := range r.EventSubscribers("kb.changed", nil) {
				r.CanonicalID(id)
			}
		}},
		{"readiness", 24, missing("example-listener-01")},
		{"readiness-with-secrets", 24, missing("example-listener-00")},
		{"write", 24, func(b *testing.B, r *Registry) {
			if err := r.SetEnabled(b.Context(), "example-listener-01", true, "test"); err != nil {
				b.Fatal(err)
			}
		}},
	} {
		b.Run(fmt.Sprintf("%s/extensions=%d", c.name, c.extensions), func(b *testing.B) {
			r := lookupRegistry(b, c.extensions)
			b.ReportAllocs()
			for b.Loop() {
				c.between(b, r)
				for range r.MCPToolOffers() {
				}
			}
		})
	}
}

// BenchmarkRegistryLookup is a lookup with no listing to save anything for, alone and contended.
func BenchmarkRegistryLookup(b *testing.B) {
	r := lookupRegistry(b, 24)
	b.Run("alone", func(b *testing.B) {
		for b.Loop() {
			r.CanonicalID("example-listener-01")
		}
	})
	b.Run("parallel", func(b *testing.B) {
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				r.CanonicalID("example-listener-01")
			}
		})
	})
}
