package overview

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// ExitClass and ExitID name exactly what ExitsWithState exports, and ExitsRecallOnly keeps every line in recall
// without making any of them a standing candidate. Synthetic, neutral English fixture with zero personal data.
func TestExitClassAndRecallOnlyMatchExits(t *testing.T) {
	s := newState()
	add := func(id, kind, facet, text string) {
		s.Patterns[id] = &Pattern{ID: id, Kind: kind, Facet: facet, Lifecycle: Core, Text: text,
			ScenesCount: 3, SourcesCount: 4, UniqueQuotes: 4, Created: "2026-11-01"}
	}
	add("ov:1111111111", KindPrinciple, string(entry.Judgement), "Weigh reversible options before irreversible ones")
	add("ov:2222222222", KindContract, string(entry.Interaction), "Do not skip the review step before reporting results")
	add("ov:3333333333", KindProfileCore, string(entry.Persona), "Keeps the south greenhouse seed catalog")
	s.Patterns["ov:4444444444"] = &Pattern{ID: "ov:4444444444", Kind: KindContract, Facet: string(entry.Interaction),
		Lifecycle: "candidate", Text: "Not used yet"}

	exits := ExitsWithState(nil, s)
	ids := map[string]bool{}
	standing := 0
	for _, x := range exits {
		ids[x.Entry.ID] = true
		if x.Kind != "" {
			standing++
		}
	}
	if standing == 0 {
		t.Fatal("the 0.6 exits must offer standing candidates")
	}
	for _, p := range s.Patterns {
		id := ExitID(nil, p)
		if !p.Used() {
			if ExitClass(nil, p) != "" || id != "" {
				t.Fatalf("unused pattern %s has an exit", p.ID)
			}
			continue
		}
		if !ids[id] {
			t.Fatalf("ExitID %q of %s (%s) is not among the exits %v", id, p.ID, ExitClass(nil, p), ids)
		}
	}
	if got := ExitClass(nil, s.Patterns["ov:2222222222"]); got != ExitClassContract {
		t.Fatalf("contract class = %q", got)
	}

	recall := ExitsRecallOnly(nil, s)
	if len(recall) != len(exits) {
		t.Fatalf("recall-only exits %d, want %d", len(recall), len(exits))
	}
	for i, x := range recall {
		if x.Kind != "" || x.L1Kind != "" || x.Hard || x.Entry.ID != exits[i].Entry.ID {
			t.Fatalf("recall-only exit %+v must keep its ID and never stand", x)
		}
	}
}
