package main

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// TestMemprofDailyStreamingParity verifies on a synthetic tiered state that runMemprofDaily runs in streaming
// mode (ColdEntriesLoaded == 0) and achieves 100% parity with full AcquireCold on pending count, candidate
// matches, HitSetSHA256, coldKeepIDs, and SelectCold.
func TestMemprofDailyStreamingParity(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "on")
	dir := t.TempDir()
	asOf := "2026-12-02"

	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Lock()
	st.S.ActiveDays = []string{"2026-08-01", asOf}
	st.S.Contacts["person:synthpol"] = &entry.Contact{Person: "person:synthpol", Name: "SynthPol", First: "2026-08-01", Last: asOf}

	hotCls := &entry.Entry{
		ID: "w-hot-cls", Facet: entry.Workflow, Grain: entry.Class, Type: "testing",
		Text: "always run unit tests remotely", Status: entry.Stable, Origin: entry.Behavior,
		Domain: entry.Work, Count: 3, First: "2026-11-01", Last: asOf,
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
	}
	st.S.Entries[hotCls.ID] = hotCls

	// Cold focus-person live card entry + cold overview-retired entry + cold pending actions across batches.
	focusCold := &entry.Entry{
		ID: "p-synthpol-cold", Facet: entry.People, Grain: entry.Class, Person: "person:synthpol", Part: entry.PartFact,
		Text: "SynthPol owns the CI build runner", Status: entry.Dormant, Origin: entry.Behavior,
		Domain: entry.Work, Count: 2, First: "2026-08-01", Last: "2026-08-01",
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/p-a", Day: "2026-08-01", N: 1, Who: entry.WhoSelf, Role: "user", Quote: "SynthPol owns the CI build runner"}},
	}
	st.S.Entries[focusCold.ID] = focusCold

	ovRetTarget := &entry.Entry{
		ID: "w-ov-ret", Facet: entry.Workflow, Grain: entry.Action, Type: "testing",
		Text: "retired overview referenced action", Status: entry.Dormant, Origin: entry.Behavior,
		Domain: entry.Work, Count: 1, First: "2026-08-01", Last: "2026-08-01",
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
	}
	st.S.Entries[ovRetTarget.ID] = ovRetTarget

	for i := 0; i < 600; i++ {
		id := fmt.Sprintf("w-cold-act-%04d", i)
		st.S.Entries[id] = &entry.Entry{
			ID: id, Facet: entry.Workflow, Grain: entry.Action, Type: "testing",
			Text: fmt.Sprintf("synthetic cold workflow action %04d", i), Status: entry.Dormant, Origin: entry.Behavior,
			Domain: entry.Work, Count: 1, First: "2026-08-01", Last: "2026-08-01",
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		}
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if err := st.Retier(asOf); err != nil {
		t.Fatal(err)
	}
	st.Unlock()

	// Write an overview sidecar with a retired pattern referencing ovRetTarget to exercise coldKeepIDs streaming.
	mustWriteJSON(t, filepath.Join(dir, "overview-state.json"), &overview.State{
		Patterns: map[string]*overview.Pattern{
			"pat-ret-1": {
				ID: "pat-ret-1", Lifecycle: overview.Retired, EvidenceIDs: []string{ovRetTarget.ID},
			},
		},
	})

	rep, err := runMemprofDaily(dir, "active", "", false, false, true)
	if err != nil {
		t.Fatalf("runMemprofDaily: %v", err)
	}
	if !rep.StreamingColdPass {
		t.Fatal("expected StreamingColdPass=true")
	}
	if rep.ColdEntriesLoaded != 0 {
		t.Fatalf("expected ColdEntriesLoaded=0, got %d", rep.ColdEntriesLoaded)
	}
	if rep.ColdBatchesRead < 2 {
		t.Fatalf("expected multi-batch cold streaming, got batches=%d", rep.ColdBatchesRead)
	}
	if rep.Parity == nil || !rep.Parity.AllEqual {
		t.Fatalf("expected 100%% daily streaming parity, got %+v", rep.Parity)
	}
}
