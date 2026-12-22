package curate

import (
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stub"
)

func TestRunSettleV2_UsesPassEntryLookupCache(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "on")
	t.Setenv(ClaimsReadEnv, "")
	t.Setenv(SettleV2Env, "")

	const asOf = "2026-12-12"
	dir := t.TempDir()
	stH, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	stH.Lock()
	stH.S.ActiveDays = []string{"2026-12-10", "2026-12-11", asOf}

	// Create 8 dormant cold members referenced by 4 hot core-slot Class entries.
	for i := 0; i < 8; i++ {
		cid := fmt.Sprintf("sv2-lc-cold-%02d", i)
		stH.S.Entries[cid] = &entry.Entry{
			ID:        cid,
			Facet:     entry.Persona,
			Grain:     entry.Action,
			Type:      "career.level",
			Subject:   "self",
			Predicate: "career.level",
			Target:    fmt.Sprintf("level-%02d", i),
			Kind:      entry.KindState,
			Status:    entry.Dormant,
			Origin:    entry.SelfReport,
			Text:      fmt.Sprintf("Synthetic cold career level %02d", i),
			First:     "2026-07-01",
			Last:      "2026-07-05",
			Count:     1,
			Evidence: []entry.Evidence{{
				Source: entry.SrcAssistant, Ref: "chats/" + cid, Day: "2026-07-05",
				Who: entry.WhoSelf, Role: "user",
				SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
			}},
		}
	}
	for g := 0; g < 4; g++ {
		clsID := fmt.Sprintf("sv2-lc-cls-%02d", g)
		stH.S.Entries[clsID] = &entry.Entry{
			ID:        clsID,
			Facet:     entry.Persona,
			Grain:     entry.Class,
			Type:      "career.level",
			Subject:   "self",
			Predicate: "career.level",
			Target:    fmt.Sprintf("level-cls-%02d", g),
			Kind:      entry.KindState,
			Status:    entry.Stable,
			Origin:    entry.SelfReport,
			Text:      fmt.Sprintf("Synthetic hot career class %02d", g),
			First:     "2026-11-01",
			Last:      asOf,
			Count:     2,
			Members:   []string{fmt.Sprintf("sv2-lc-cold-%02d", g*2), fmt.Sprintf("sv2-lc-cold-%02d", g*2+1)},
			Evidence: []entry.Evidence{{
				Source: entry.SrcAssistant, Ref: "chats/" + clsID, Day: asOf,
				Who: entry.WhoSelf, Role: "user",
				SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
			}},
		}
	}
	if err := stH.Save(); err != nil {
		stH.Unlock()
		t.Fatal(err)
	}
	if err := stH.Retier(asOf); err != nil {
		stH.Unlock()
		t.Fatal(err)
	}
	stH.Unlock()
	if err := stH.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	if !reopened.S.HasColdStore() {
		t.Fatal("expected cold store after Retier")
	}

	var scans atomic.Int64
	reopened.S.ColdScanHook = func() { scans.Add(1) }

	cfg := Defaults()
	cfg.SettleV2 = SettleV2Shadow
	cfg.ClaimsRead = ClaimsReadShadow
	cur := &Curator{
		St:    reopened,
		Model: &stub.Model{},
		Now:   func() time.Time { return time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC) },
		Cfg:   cfg,
	}
	rep, err := cur.RunSettleV2(asOf, &store.Run{ID: "sv2-lc-run", Kind: "daily", Period: asOf, Counts: map[string]int{}})
	if err != nil {
		t.Fatalf("RunSettleV2: %v", err)
	}
	if rep == nil || len(rep.Slots) == 0 {
		t.Fatalf("expected non-empty SettleV2Report, got %+v", rep)
	}
	if got := scans.Load(); got > 1 {
		t.Fatalf("RunSettleV2 triggered %d cold scans across 4 class entries, want <= 1", got)
	}
}
