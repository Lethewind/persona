package memsrc

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// A ledger principle (v0.7: the overview's [原] handed to the ledger) stands in Band 3 as a principle.
// Synthetic, neutral English fixture with zero personal data.
func TestCompileResident_LedgerPrincipleStandsInBand3(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{}}
	extras := []Extra{{LedgerItems: []entry.ResidentLedgerItem{{
		ID: "lr-principle1", Kind: entry.LedgerKindPrinciple, Scope: "global", Status: "active",
		Origin: "overview_synth", Text: "Weigh reversible options before irreversible ones",
	}}}}
	cands, traces := CompileResident(st, extras, 4096)
	stood := false
	for _, c := range cands {
		if c.ID == "lr-principle1" {
			stood = true
			if c.Kind != entry.KindUnderstanding {
				t.Fatalf("principle kind = %q, want understanding", c.Kind)
			}
		}
	}
	if !stood {
		t.Fatalf("an active ledger principle must stand: %+v", traces)
	}
	for _, tr := range traces {
		if tr.ID == "lr-principle1" && tr.Slot != "" && tr.Slot != "band3_principle" {
			t.Fatalf("principle slot = %q, want band3_principle", tr.Slot)
		}
	}
}
