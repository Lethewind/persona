package recall

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// TestCheckEntryGateMatchesContactAndWeakRelationRules pins the shared gate
// diagnostics for normalized/removed contacts and weak relation triples.
func TestCheckEntryGateMatchesContactAndWeakRelationRules(t *testing.T) {
	const today = "2026-12-12"
	personEntry := func(id, person string) *entry.Entry {
		return &entry.Entry{
			ID: id, Facet: entry.People, Status: entry.Stable, Origin: entry.SelfReport,
			Person: person, Type: "note", Text: "Synthetic long-form project research notes",
			First: "2026-11-01", Last: today, Count: 2,
		}
	}
	st := &store.State{Contacts: map[string]*entry.Contact{
		"person-active":  {Person: "person-active", Name: "person:people:someone"},
		"person-removed": {Person: "person-removed", Name: "person:people:someone", Manual: "removed"},
		"person-named":   {Person: "person-named", Name: "person:Alice"},
	}}
	q := Query{Today: today}

	if got := CheckEntryGate(st, personEntry("synth-person-active", "person-active"), q, today); got != EntryGateGenericPeopleNoise {
		t.Fatalf("normalized generic contact gate = %q, want %q", got, EntryGateGenericPeopleNoise)
	}
	if got := CheckEntryGate(st, personEntry("synth-person-removed", "person-removed"), q, today); got != EntryGateAllowed {
		t.Fatalf("removed contact must not contribute a generic name: gate = %q, want allowed", got)
	}
	if got := CheckEntryGate(st, personEntry("synth-person-named", "person-named"), q, today); got != EntryGateAllowed {
		t.Fatalf("concrete contact should remain eligible: gate = %q, want allowed", got)
	}

	weak := &entry.Entry{
		ID: "synth-weak-about", Facet: entry.World, Predicate: "about", Status: entry.Stable,
		Origin: entry.SelfReport, Text: "Synthetic project association",
		First: "2026-11-01", Last: today, Count: 1,
	}
	if got := CheckEntryGate(st, weak, q, today); got != EntryGateWeakRelation {
		t.Fatalf("weak relation gate = %q, want %q", got, EntryGateWeakRelation)
	}
}
