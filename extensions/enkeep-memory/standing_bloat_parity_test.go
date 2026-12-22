package main

import (
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestStandingWireNoSendCrossPathParityAndAuditStats(t *testing.T) {
	memsrc.ClearPagePoolCache()
	t.Cleanup(memsrc.ClearPagePoolCache)
	t.Setenv(curate.WireApplicabilityEnv, "")
	t.Setenv(curate.ClaimsReadEnv, "")
	t.Setenv(memsrc.StandingProfileEnv, "")

	const asOf = "2026-12-14"
	dir := t.TempDir()
	stH, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = stH.Close() })

	mainCoord := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Cls: string(entry.SessionDirectHuman), Ro: "user"}
	globalKey := entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true}

	noSendText := "Inspect orchard drip manifolds before frost: " + strings.Repeat("valve-check ", 56)
	noSendEntry := &entry.Entry{
		ID: "synth-parity-nosend", Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.SelfReport,
		Text: noSendText, Choice: noSendText, Count: 5, Pinned: true, First: "2026-10-01", Last: "2026-12-13",
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-parity-nosend", Day: "2026-12-13",
			SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf, Quote: noSendText,
		}},
	}
	noSendEntry.Claims = buildRootApplicabilityClaims(t, noSendEntry, globalKey, mainCoord, "2026-12-13")

	keepText := "Label cedar seed trays with harvest month before storing"
	keepEntry := &entry.Entry{
		ID: "synth-parity-keep", Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.SelfReport,
		Text: keepText, Choice: keepText, Count: 3, Pinned: true, First: "2026-10-01", Last: "2026-12-10",
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-parity-keep", Day: "2026-12-10",
			SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf, Quote: keepText,
		}},
	}
	keepEntry.Claims = buildRootApplicabilityClaims(t, keepEntry, globalKey, mainCoord, "2026-12-10")

	stH.Lock()
	stH.S.ActiveDays = []string{"2026-12-10", "2026-12-13", asOf}
	stH.S.Entries[noSendEntry.ID] = noSendEntry
	stH.S.Entries[keepEntry.ID] = keepEntry
	stH.S.Exits = &entry.Exits{Projects: []entry.KBProject{{ID: "proj-orchard", Name: "Orchard"}}}
	if err := stH.Save(); err != nil {
		stH.Unlock()
		t.Fatalf("stH.Save: %v", err)
	}
	stH.Unlock()

	ev := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At:        "2026-12-13T10:00:00Z",
		Type:      settle.ApplicabilityNotHere,
		Group:     noSendEntry.ID,
		Dimension: settle.CorrectionDimensionPlace,
		Place:     &settle.Place{System: settle.SystemPersona, Project: "proj-unknown-shed"},
		By:        settle.ApplicabilityByUser,
		Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-parity-u", Day: "2026-12-13", N: 1},
	})
	if _, _, err := store.AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{ev}); err != nil {
		t.Fatalf("AppendApplicabilityCorrections: %v", err)
	}

	cfg := curate.Defaults()
	cfg.ClaimsRead = curate.ClaimsReadOn
	cfg.StandingProfile = memsrc.StandingProfileApplicability
	cfg.WireApplicability = true
	cfg.ResidentBytes = memsrc.MinResidentBytes

	a := newApp()
	a.dataDir = dir
	a.c = &curate.Curator{St: stH, Cfg: cfg, Loc: time.UTC, Live: &curate.Live{}, Lang: "en"}
	a.setHubCapabilities([]string{wire.HubCapabilityMemoryApplicability, wire.HubCapabilityMemoryApplicabilityReincluded})
	t.Cleanup(a.Close)

	idxUnaligned := memsrc.BuildWirePlaceIndex([]entry.KBProject{{ID: "proj-orchard", Name: "Orchard"}}, nil, nil, nil)
	a.setWirePlaceIndex(idxUnaligned)
	stH.Lock()
	a.c.Publish()
	stH.Unlock()

	standingFromPage := func() []string {
		res, _, err := a.memoryPage(memsrc.Params{
			Contribution:  memorySourceID,
			Limit:         50,
			ResidentBytes: memsrc.MinResidentBytes,
		})
		if err != nil {
			t.Fatalf("memoryPage: %v", err)
		}
		var ids []string
		for _, e := range res.Entries {
			if e.Standing {
				ids = append(ids, e.ID)
			}
		}
		sort.Strings(ids)
		return ids
	}
	standingFromTraces := func() []string {
		snap := a.c.Live.Snapshot()
		cands, _ := a.exitTraces(snap.State)
		ids := make([]string, 0, len(cands))
		for _, c := range cands {
			ids = append(ids, c.ID)
		}
		sort.Strings(ids)
		return ids
	}

	// 1. With unaligned exclusion, exitTraces and HubPageWith must match (only keepEntry survives).
	pageIDs1 := standingFromPage()
	traceIDs1 := standingFromTraces()
	if !slices.Equal(pageIDs1, []string{keepEntry.ID}) {
		t.Fatalf("memoryPage standing (unaligned) = %v, want [%s]", pageIDs1, keepEntry.ID)
	}
	if !slices.Equal(traceIDs1, pageIDs1) {
		t.Fatalf("exitTraces standing (unaligned) = %v, want parity with memoryPage %v", traceIDs1, pageIDs1)
	}

	// 2. Updating WirePlaceIndex to align the excluded project invalidates exitTraces cache via wireFoldKey
	// and restores parity with memoryPage (noSendEntry now fits and displaces keepEntry under 800 B).
	idxAligned := memsrc.BuildWirePlaceIndex([]entry.KBProject{
		{ID: "proj-orchard", Name: "Orchard"},
		{ID: "proj-unknown-shed", Name: "Shed"},
	}, nil, nil, nil)
	a.setWirePlaceIndex(idxAligned)
	pageIDs2 := standingFromPage()
	traceIDs2 := standingFromTraces()
	if !slices.Equal(pageIDs2, []string{noSendEntry.ID}) {
		t.Fatalf("memoryPage standing (aligned) = %v, want [%s]", pageIDs2, noSendEntry.ID)
	}
	if !slices.Equal(traceIDs2, pageIDs2) {
		t.Fatalf("exitTraces standing (aligned) = %v, want parity with memoryPage %v", traceIDs2, pageIDs2)
	}

	// 3. Offline exit-audit observes WireNoSend=1 on the real production compile path.
	rep, err := runExitAudit(exitAuditOpts{
		State:         dir,
		Today:         asOf,
		Lang:          "en",
		ResidentBytes: memsrc.ApplicabilityMaxResidentBytes,
		List:          memsrc.StandingProfileApplicability,
		ClaimsRead:    curate.ClaimsReadOn,
	})
	if err != nil {
		t.Fatalf("runExitAudit: %v", err)
	}
	if rep.PerTurn.YieldedByTier == nil || rep.PerTurn.YieldedByTier.WireNoSend != 1 {
		t.Fatalf("exit-audit YieldedByTier.WireNoSend = %+v, want 1", rep.PerTurn.YieldedByTier)
	}
}
