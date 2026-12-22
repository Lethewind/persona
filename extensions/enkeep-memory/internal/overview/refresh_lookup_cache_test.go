package overview

import (
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestRefreshWithOptions_UsesPassEntryLookupCache(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "on")
	t.Setenv(curate.ClaimsReadEnv, "")

	const asOf = "2026-12-12"
	dir := t.TempDir()
	stH, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	stH.Lock()
	stH.S.ActiveDays = []string{"2026-12-10", "2026-12-11", asOf}

	// Create 12 dormant cold members referenced by 6 hot class containers.
	for i := 0; i < 12; i++ {
		cid := fmt.Sprintf("ov-lc-cold-%02d", i)
		ev := []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/" + cid, Day: "2026-07-05",
			Who: entry.WhoSelf, Role: "user",
			SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
		}}
		cl := entry.NewClaims()
		obs, err := entry.NewClaimObs(
			entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
			"", "", "chats/"+cid, "2026-07-05", false,
			[]entry.ClaimCoord{{S: entry.SrcAssistant, Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
		)
		if err != nil {
			stH.Unlock()
			t.Fatal(err)
		}
		if _, err := cl.Observe(obs); err != nil {
			stH.Unlock()
			t.Fatal(err)
		}
		cl.SetSeen(ev)
		stH.S.Entries[cid] = &entry.Entry{
			ID:       cid,
			Facet:    entry.Workflow,
			Kind:     entry.KindRule,
			Grain:    entry.Action,
			Status:   entry.Dormant,
			Origin:   entry.SelfReport,
			Text:     fmt.Sprintf("Synthetic cold member rule %02d", i),
			First:    "2026-07-01",
			Last:     "2026-07-05",
			Count:    1,
			Scopes:   []entry.Scope{{Kind: entry.ScopeGlobal}},
			Evidence: ev,
			Claims:   cl,
		}
	}
	ovSt := &State{Patterns: map[string]*Pattern{}}
	for g := 0; g < 6; g++ {
		clsID := fmt.Sprintf("ov-lc-cls-%02d", g)
		m1 := fmt.Sprintf("ov-lc-cold-%02d", g*2)
		m2 := fmt.Sprintf("ov-lc-cold-%02d", g*2+1)
		stH.S.Entries[clsID] = &entry.Entry{
			ID:      clsID,
			Facet:   entry.Workflow,
			Kind:    entry.KindRule,
			Grain:   entry.Class,
			Status:  entry.Stable,
			Origin:  entry.SelfReport,
			Text:    fmt.Sprintf("Synthetic container rule %02d", g),
			First:   "2026-11-01",
			Last:    asOf,
			Count:   3,
			Members: []string{m1, m2},
			Scopes:  []entry.Scope{{Kind: entry.ScopeGlobal}},
			Evidence: []entry.Evidence{{
				Source: entry.SrcAssistant, Ref: "chats/" + clsID, Day: asOf,
				Who: entry.WhoSelf, Role: "user",
				SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
			}},
		}
		pid := fmt.Sprintf("ov:pattern:lc-%02d", g)
		ovSt.Patterns[pid] = &Pattern{
			ID:          pid,
			Facet:       string(entry.Interaction),
			Kind:        KindContract,
			Lifecycle:   Core,
			Text:        fmt.Sprintf("Synthetic overview pattern %02d", g),
			EvidenceIDs: []string{clsID},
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
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)

	// 1. RefreshWithOptions (legacy merge + claims_read=shadow) scans cold tier at most once.
	scans.Store(0)
	_ = RefreshWithOptions(reopened.S, ovSt.Clone(), now, RefreshOptions{
		StateDir:           dir,
		ApplicabilityMerge: ApplicabilityMergeOff,
		ClaimsRead:         curate.ClaimsReadShadow,
	})
	if got := scans.Load(); got > 1 {
		t.Fatalf("RefreshWithOptions(shadow) triggered %d cold scans across 6 patterns, want <= 1", got)
	}

	// 2. RefreshWithOptions (scoped merge on + claims_read=on) scans cold tier at most once.
	scans.Store(0)
	_ = RefreshWithOptions(reopened.S, ovSt.Clone(), now, RefreshOptions{
		StateDir:           dir,
		ApplicabilityMerge: ApplicabilityMergeOn,
		ClaimsRead:         curate.ClaimsReadOn,
	})
	if got := scans.Load(); got > 1 {
		t.Fatalf("RefreshWithOptions(scoped/on) triggered %d cold scans across 6 patterns, want <= 1", got)
	}

	// 3. patternHasExplicitUnlimitedPlaceWithMode reuses claimsSrc.Lookup when attached.
	scans.Store(0)
	lookupCache := store.NewEntryLookupCache(reopened.S)
	defer lookupCache.Close()
	_, src := loadOverviewClaimsSourceWithLookup(reopened.S, dir, curate.ClaimsReadOn, nil, lookupCache.Func())
	for g := 0; g < 6; g++ {
		m1 := fmt.Sprintf("ov-lc-cold-%02d", g*2)
		m2 := fmt.Sprintf("ov-lc-cold-%02d", g*2+1)
		ok, _ := patternHasExplicitUnlimitedPlaceWithMode(reopened.S, []string{m1, m2}, curate.ClaimsReadOn, src)
		if !ok {
			t.Fatalf("group %d: expected unlimited place reading via cached lookup", g)
		}
	}
	if got := scans.Load(); got > 1 {
		t.Fatalf("patternHasExplicitUnlimitedPlaceWithMode triggered %d cold scans, want <= 1", got)
	}
}
