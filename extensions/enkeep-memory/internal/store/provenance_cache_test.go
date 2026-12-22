package store

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unsafe"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestEnsureProvenanceCacheRecomputesAndIsIdempotent(t *testing.T) {
	st := &State{
		Version: Version,
		SeenSessions: map[string]*SeenSession{
			"host-a/ses-auto": {
				ByPersona:    true,
				SessionClass: entry.SessionDispatchedTask,
			},
			"host-a/ses-human": {
				SessionClass: entry.SessionDirectHuman,
			},
		},
		Entries: map[string]*entry.Entry{
			"e-polluted": {
				ID:                 "e-polluted",
				Facet:              entry.Interaction,
				Grain:              entry.Action,
				Status:             entry.Stable,
				ObservedUserWeeks:  []string{"2026-W49", "2026-W50"}, // W49 came from automated session
				ObservedSceneTypes: []string{entry.SceneAgentWorkflow, entry.SceneAssistantChat},
				Evidence: []entry.Evidence{
					{
						Source:    entry.SrcAgent,
						Ref:       "agents/host-a/ses-auto",
						Day:       "2026-12-02", // 2026-W49
						Who:       entry.WhoSelf,
						Role:      "user",
						Authority: entry.AuthDirectSelfStatement,
						Quote:     "Automated prompt line",
					},
					{
						Source:       entry.SrcAssistant,
						Ref:          "chats/c1",
						Day:          "2026-12-09", // 2026-W50
						Who:          entry.WhoSelf,
						Role:         "user",
						Authority:    entry.AuthDirectSelfStatement,
						SessionClass: entry.SessionDirectHuman,
						Quote:        "Direct human quote",
					},
				},
			},
			// Detached cold MemberSummary with polluted automated refs.
			"e-cold-summary": {
				ID:      "e-cold-summary",
				Facet:   entry.Interaction,
				Grain:   entry.Class,
				Status:  entry.Stable,
				Members: []string{"cold-leaf-1"},
				MemberSummary: &entry.MemberSummary{
					Ledger: &entry.MemberLedgerSummary{
						Leaves: []entry.MemberLeafEvent{
							{Day: "2026-12-02", Ref: "agents/host-a/ses-auto", LeafID: "cold-leaf-1"},
							{Day: "2026-12-09", Ref: "agents/host-a/ses-human", LeafID: "cold-leaf-2"},
						},
					},
					Overview: &entry.MemberOverviewSummary{
						Sources: []entry.MemberOverviewSource{
							{Day: "2026-12-02", Ref: "agents/host-a/ses-auto", Group: "agents/host-a/ses-auto"},
							{Day: "2026-12-09", Ref: "agents/host-a/ses-human", Group: "agents/host-a/ses-human"},
						},
						CorrRefs: []string{"agents/host-a/ses-auto@2026-12-02", "agents/host-a/ses-human@2026-12-09"},
					},
				},
			},
		},
	}

	rep1 := EnsureProvenanceCache(st)
	if rep1.Skipped {
		t.Fatalf("first EnsureProvenanceCache unexpectedly skipped")
	}
	if st.Version != Version {
		t.Fatalf("State.Version changed to %d, want %d", st.Version, Version)
	}
	if st.ProvenanceCacheVersion != CurrentProvenanceCacheVersion {
		t.Fatalf("ProvenanceCacheVersion = %d, want %d", st.ProvenanceCacheVersion, CurrentProvenanceCacheVersion)
	}
	e := st.Entries["e-polluted"]
	if !slices.Equal(e.ObservedUserWeeks, []string{"2026-W50"}) {
		t.Fatalf("ObservedUserWeeks = %v, want [2026-W50]", e.ObservedUserWeeks)
	}
	if !slices.Equal(e.ObservedSceneTypes, []string{entry.SceneAssistantChat}) {
		t.Fatalf("ObservedSceneTypes = %v, want [%s]", e.ObservedSceneTypes, entry.SceneAssistantChat)
	}
	if rep1.WeeksRemoved != 1 || rep1.ScenesRemoved != 1 {
		t.Fatalf("expected WeeksRemoved=1 ScenesRemoved=1, got %+v", rep1)
	}

	ms := st.Entries["e-cold-summary"].MemberSummary
	if len(ms.Ledger.Leaves) != 1 || ms.Ledger.Leaves[0].Ref != "agents/host-a/ses-human" {
		t.Fatalf("detached MemberSummary.Ledger.Leaves not scrubbed: %+v", ms.Ledger.Leaves)
	}
	if len(ms.Overview.Sources) != 1 || ms.Overview.Sources[0].Ref != "agents/host-a/ses-human" {
		t.Fatalf("detached MemberSummary.Overview.Sources not scrubbed: %+v", ms.Overview.Sources)
	}
	if len(ms.Overview.CorrRefs) != 1 || ms.Overview.CorrRefs[0] != "agents/host-a/ses-human@2026-12-09" {
		t.Fatalf("detached MemberSummary.Overview.CorrRefs not scrubbed: %+v", ms.Overview.CorrRefs)
	}

	// Second call must be a strict zero-work no-op.
	rep2 := EnsureProvenanceCache(st)
	if !rep2.Skipped || rep2.EntriesUpdated != 0 {
		t.Fatalf("second EnsureProvenanceCache was not a no-op: %+v", rep2)
	}
}

func countOSOpenFDsUnderDir(dir string) (int, bool) {
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return 0, false
	}
	prefix := filepath.Clean(dir) + string(filepath.Separator)
	n := 0
	for _, e := range entries {
		link, err := os.Readlink(filepath.Join("/proc/self/fd", e.Name()))
		if err == nil && strings.HasPrefix(filepath.Clean(link), prefix) {
			n++
		}
	}
	return n, true
}

// TestEnsureProvenanceCacheLocked_BoundedColdScansParityAndZeroFDLeak verifies
// that EnsureProvenanceCacheLocked Pass 2 uses a pass-scoped, byte-budgeted
// summary lookup cache so:
//   - Snapshots with entries_index incur 0 full cold scans (ColdScanHook == 0);
//   - Legacy snapshots without entries_index incur at most 1 full cold scan
//     (ColdScanHook <= 1) regardless of container/member count;
//   - Every unique cold member, depth-2 grandchild, and counter is read at most
//     once from cold storage across all hot containers (within budget);
//   - Rebuilt MemberSummary values match direct ColdEntryByID rebuilds 100%
//     across work-method facets, untagged non-work-method facets, and abstract
//     hydrate fields;
//   - Zero cold segment file descriptors remain open after return.
func TestEnsureProvenanceCacheLocked_BoundedColdScansParityAndZeroFDLeak(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "on")
	const asOf = "2026-12-14"
	const oldDay = "2026-08-05"

	buildTieredFixture := func(t *testing.T, stripIndex bool) (dir string, containerIDs []string) {
		t.Helper()
		dir = t.TempDir()
		s, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		s.Lock()
		s.S.ActiveDays = []string{oldDay, asOf}
		s.S.SeenSessions = map[string]*SeenSession{
			"node-synth/ses-auto":  {ByPersona: true, SessionClass: entry.SessionDispatchedTask},
			"node-synth/ses-human": {SessionClass: entry.SessionDirectHuman},
		}

		makeColdLeaf := func(id, facetText, quote, ref string, sessClass entry.SessionClass) *entry.Entry {
			return &entry.Entry{
				ID:      id,
				Facet:   entry.Interaction,
				Kind:    entry.KindRule,
				Grain:   entry.Action,
				Status:  entry.Dormant,
				Origin:  entry.Behavior,
				Text:    facetText,
				Why:     "Synthetic why rationale for " + id,
				Pitfall: "Synthetic pitfall note for " + id,
				Fix:     "Synthetic fix step for " + id,
				First:   oldDay,
				Last:    oldDay,
				Count:   2,
				Evidence: []entry.Evidence{{
					Source:       entry.SrcAgent,
					Ref:          ref,
					Day:          oldDay,
					N:            1,
					Who:          entry.WhoSelf,
					Role:         "user",
					Authority:    entry.AuthDirectSelfStatement,
					SessionClass: sessClass,
					Quote:        quote,
				}},
			}
		}

		// Shared cold leaves, depth-2 cold grandchild + cold parent container,
		// cold counter, and dead cold entry.
		coldLeafA := makeColdLeaf("synth-prov-cold-a", "Prefer concise changelogs", "Always keep changelog bullets short", "agents/node-synth/ses-human", entry.SessionDirectHuman)
		coldLeafB := makeColdLeaf("synth-prov-cold-b", "Avoid noisy wrappers", "Skip redundant wrapper logs", "agents/node-synth/ses-human", entry.SessionDirectHuman)
		coldLeafAuto := makeColdLeaf("synth-prov-cold-auto", "Automated prompt echo", "Dispatched task boilerplate", "agents/node-synth/ses-auto", "")
		coldGrandLeaf := makeColdLeaf("synth-prov-cold-grand", "Verify checksums before upload", "Double check sha256 before publishing", "agents/node-synth/ses-human", entry.SessionDirectHuman)
		coldMidContainer := &entry.Entry{
			ID:      "synth-prov-cold-mid",
			Facet:   entry.Interaction,
			Kind:    entry.KindRule,
			Grain:   entry.Class,
			Status:  entry.Dormant,
			Origin:  entry.Behavior,
			Text:    "Synthetic intermediate cold container",
			Members: []string{coldGrandLeaf.ID, coldLeafA.ID},
			First:   oldDay,
			Last:    oldDay,
			Count:   2,
		}
		coldCounterLive := makeColdLeaf("synth-prov-cold-ctr-live", "Counter example keeping verbose output", "Exception when debugging trace failures", "agents/node-synth/ses-human", entry.SessionDirectHuman)
		coldCounterDead := &entry.Entry{
			ID:     "synth-prov-cold-ctr-dead",
			Facet:  entry.Interaction,
			Kind:   entry.KindRule,
			Grain:  entry.Action,
			Status: entry.Retired,
			Origin: entry.Behavior,
			Text:   "Retired counter example",
			First:  oldDay,
			Last:   oldDay,
			Count:  1,
		}
		coldDeadMember := &entry.Entry{
			ID:     "synth-prov-cold-dead",
			Facet:  entry.Interaction,
			Kind:   entry.KindRule,
			Grain:  entry.Action,
			Status: entry.Retired,
			Origin: entry.Behavior,
			Text:   "Retired cold member",
			First:  oldDay,
			Last:   oldDay,
			Count:  1,
		}

		for _, e := range []*entry.Entry{
			coldLeafA, coldLeafB, coldLeafAuto, coldGrandLeaf,
			coldMidContainer, coldCounterLive, coldCounterDead, coldDeadMember,
		} {
			s.S.Entries[e.ID] = e
		}

		// Create 6 hot containers sharing overlapping cold members & counters so
		// uncached ColdEntryByID would scan cold segments dozens of times.
		for i := 0; i < 6; i++ {
			cid := fmt.Sprintf("synth-prov-hot-cont-%02d", i)
			containerIDs = append(containerIDs, cid)
			s.S.Entries[cid] = &entry.Entry{
				ID:       cid,
				Facet:    entry.Interaction,
				Kind:     entry.KindRule,
				Grain:    entry.Class,
				Status:   entry.Stable,
				Origin:   entry.Behavior,
				Text:     fmt.Sprintf("Synthetic hot summary container %02d", i),
				Members:  []string{coldLeafA.ID, coldLeafB.ID, coldLeafAuto.ID, coldMidContainer.ID, coldDeadMember.ID, "synth-prov-dangling"},
				Counters: []string{coldCounterLive.ID, coldCounterDead.ID},
				First:    oldDay,
				Last:     asOf,
				Count:    4,
			}
		}

		if err := s.Save(); err != nil {
			t.Fatal(err)
		}
		if err := s.Retier(asOf); err != nil {
			t.Fatal(err)
		}
		s.Unlock()
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		if stripIndex {
			stripColdEntriesIndexForTest(t, dir)
		}
		return dir, containerIDs
	}

	for _, tc := range []struct {
		name         string
		stripIndex   bool
		wantMaxScans int64
	}{
		{name: "with_entries_index", stripIndex: false, wantMaxScans: 0},
		{name: "legacy_without_entries_index", stripIndex: true, wantMaxScans: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, containerIDs := buildTieredFixture(t, tc.stripIndex)

			reopened, err := Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = reopened.Close() }()

			if !reopened.S.HasColdStore() {
				t.Fatal("expected cold store attached after Retier")
			}
			if tc.stripIndex && reopened.S.HasColdEntriesIndex() {
				t.Fatal("expected stripped fixture to report HasColdEntriesIndex()==false")
			}
			if !tc.stripIndex && !reopened.S.HasColdEntriesIndex() {
				t.Fatal("expected indexed fixture to report HasColdEntriesIndex()==true")
			}

			// Verify cold members were actually tiered off hot heap.
			for _, coldID := range []string{"synth-prov-cold-a", "synth-prov-cold-mid", "synth-prov-cold-grand", "synth-prov-cold-ctr-live"} {
				if reopened.S.Entries[coldID] != nil {
					t.Fatalf("expected %s to be tiered to cold, still hot", coldID)
				}
			}

			// Compute direct uncached reference MemberSummary for every container on an independent handle.
			refHandle, err := Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = refHandle.Close() }()
			hotMap := make(map[string]bool, len(refHandle.S.Entries))
			for id := range refHandle.S.Entries {
				hotMap[id] = true
			}
			bareLookup := func(id string) *entry.Entry {
				if e := refHandle.S.Entries[id]; e != nil {
					return e
				}
				return refHandle.S.ColdEntryByID(id)
			}
			getMerges := func() []entry.PersonMerge {
				return mergePersonGroups(refHandle.S.PersonMerges, graphPersonMerges(refHandle.S))
			}
			wantSummaries := make(map[string]*entry.MemberSummary, len(containerIDs))
			for _, cid := range containerIDs {
				ms := buildEntryMemberSummaryWith(refHandle.S, hotMap, refHandle.S.Entries[cid], getMerges, bareLookup)
				if ms != nil && !ms.IsEmpty() {
					internMemberSummary(ms)
					wantSummaries[cid] = ms
				}
			}

			var coldScans atomic.Int64
			var lookupMu sync.Mutex
			lookupHits := make(map[string]int)
			reopened.S.ColdScanHook = func() { coldScans.Add(1) }
			reopened.S.ColdLookupHook = func(id string) {
				lookupMu.Lock()
				lookupHits[id]++
				lookupMu.Unlock()
			}

			reopened.Lock()
			reopened.S.ProvenanceCacheVersion = 0
			rep := reopened.EnsureProvenanceCacheLocked()
			reopened.Unlock()

			if rep.Skipped {
				t.Fatalf("EnsureProvenanceCacheLocked unexpectedly skipped: %+v", rep)
			}
			if rep.SummariesRebuilt != len(containerIDs) {
				t.Fatalf("SummariesRebuilt = %d, want %d", rep.SummariesRebuilt, len(containerIDs))
			}
			if gotScans := coldScans.Load(); gotScans > tc.wantMaxScans {
				t.Fatalf("%s: ColdScanHook = %d, want <= %d", tc.name, gotScans, tc.wantMaxScans)
			}
			if tc.stripIndex && coldScans.Load() != 1 {
				t.Fatalf("%s: expected exactly 1 cold offset-index scan, got %d", tc.name, coldScans.Load())
			}
			// Every unique cold ID (including depth-2 grandchild & counters) must be read at most once.
			if len(lookupHits) == 0 {
				t.Fatalf("%s: expected cold lookups during Pass 2, got 0", tc.name)
			}
			for id, cnt := range lookupHits {
				if cnt > 1 {
					t.Fatalf("%s: cold entry %q looked up %d times during Pass 2, want <= 1", tc.name, id, cnt)
				}
			}

			// Rebuilt MemberSummary must match the direct uncached ColdEntryByID reference 100%.
			for _, cid := range containerIDs {
				gotMS := reopened.S.Entries[cid].MemberSummary
				wantMS := wantSummaries[cid]
				if !reflect.DeepEqual(gotMS, wantMS) {
					t.Fatalf("%s: container %s MemberSummary mismatch:\ngot:  %+v\nwant: %+v", tc.name, cid, gotMS, wantMS)
				}
			}

			// Zero cold segment file descriptors may remain open after EnsureProvenanceCacheLocked returns.
			coldDir := filepath.Join(dir, ColdDirName)
			if openFDs, supported := countOSOpenFDsUnderDir(coldDir); supported && openFDs != 0 {
				t.Fatalf("%s: %d open cold-tier FDs remain after EnsureProvenanceCacheLocked, want 0", tc.name, openFDs)
			}
		})
	}
}

// TestSummaryEntryLookupCacheTrimParityAndByteBudgetEviction verifies:
//  1. Targeted trimming in newSummaryEntryLookupCacheWithBudget preserves 100%
//     MemberSummary field-by-field parity with bare st.ColdEntryByID across
//     work-method facets (with large dropped prose), untagged non-work-method
//     facets (whose Why/Pitfall/Fix feed PayloadCategories), inline quotes,
//     and abstract hydrate metadata (ActiveDays/ObservedUserWeeks/ObservedSceneTypes).
//  2. Traversing cold entries exceeding both maxEntries and maxBytes (including
//     a single oversized entry larger than maxBytes) strictly enforces
//     cache.Bytes() <= maxBytes, cache.Len() <= maxEntries, LRU eviction,
//     bounded cold scans (0 indexed / <= 1 legacy), and 0 leaked cold FDs.
func TestSummaryEntryLookupCacheTrimParityAndByteBudgetEviction(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "on")
	const asOf = "2026-12-14"
	const oldDay = "2026-08-05"

	buildFixture := func(t *testing.T, stripIndex bool) (dir string, coldIDs []string, oversizedID string, containerIDs []string) {
		t.Helper()
		dir = t.TempDir()
		s, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		s.Lock()
		s.S.ActiveDays = []string{oldDay, asOf}
		s.S.SeenSessions = map[string]*SeenSession{
			"node-budget/ses-human": {SessionClass: entry.SessionDirectHuman},
		}

		// 1. Work-method cold leaves with large unused prose fields and inline quotes.
		longProse := strings.Repeat("synthetic rationale padding ", 60)
		var wmMembers []string
		for i := 0; i < 40; i++ {
			id := fmt.Sprintf("synth-bud-wm-%03d", i)
			coldIDs = append(coldIDs, id)
			wmMembers = append(wmMembers, id)
			s.S.Entries[id] = &entry.Entry{
				ID:                 id,
				Facet:              entry.Interaction,
				Kind:               entry.KindRule,
				Grain:              entry.Action,
				Status:             entry.Dormant,
				Origin:             entry.Behavior,
				Text:               fmt.Sprintf("Synthetic work method habit %03d", i),
				Why:                longProse,
				Pitfall:            longProse,
				Fix:                longProse,
				Default:            longProse,
				Rejected:           longProse,
				Subject:            "unused-subject",
				Predicate:          "unused-predicate",
				Target:             "unused-target",
				ActiveDays:         []string{oldDay},
				ObservedUserWeeks:  []string{"2026-W32"},
				ObservedSceneTypes: []string{entry.SceneAssistantChat},
				First:              oldDay,
				Last:               oldDay,
				Count:              2,
				Evidence: []entry.Evidence{{
					Source:       entry.SrcAssistant,
					Ref:          "agents/node-budget/ses-human",
					Day:          oldDay,
					N:            1,
					Who:          entry.WhoSelf,
					Role:         "user",
					Authority:    entry.AuthDirectSelfStatement,
					SessionClass: entry.SessionDirectHuman,
					Quote:        fmt.Sprintf("Inline synthetic quote %03d %s", i, strings.Repeat("x", 180)),
					SourceRev:    "rev-unused",
				}},
			}
		}

		// 2. Untagged non-work-method cold leaf whose Why carries a sensitivity
		// cue that PayloadCategories must still detect after summary trimming.
		personaColdID := "synth-bud-persona-untagged"
		coldIDs = append(coldIDs, personaColdID)
		s.S.Entries[personaColdID] = &entry.Entry{
			ID:     personaColdID,
			Facet:  entry.Persona,
			Kind:   entry.KindTrait,
			Grain:  entry.Action,
			Status: entry.Dormant,
			Origin: entry.Behavior,
			Text:   "Synthetic personal routine note",
			Why:    "Blood pressure medication schedule reminder",
			First:  oldDay,
			Last:   oldDay,
			Count:  2,
			Evidence: []entry.Evidence{{
				Source:       entry.SrcAssistant,
				Ref:          "agents/node-budget/ses-human",
				Day:          oldDay,
				N:            1,
				Who:          entry.WhoSelf,
				Role:         "user",
				Authority:    entry.AuthDirectSelfStatement,
				SessionClass: entry.SessionDirectHuman,
				Quote:        "Personal synthetic quote",
			}},
		}

		// 2b. Tagged non-work-method leaf (Tagged: true, len(Members) == 0)
		// exercising the cp.Tagged && len(cp.Members) == 0 prose-trim branch.
		personaTaggedColdID := "synth-bud-persona-tagged"
		coldIDs = append(coldIDs, personaTaggedColdID)
		s.S.Entries[personaTaggedColdID] = &entry.Entry{
			ID:       personaTaggedColdID,
			Facet:    entry.Persona,
			Kind:     entry.KindTrait,
			Grain:    entry.Action,
			Status:   entry.Dormant,
			Origin:   entry.Behavior,
			Tagged:   true,
			Text:     "Synthetic tagged personal routine note",
			Why:      longProse,
			Pitfall:  longProse,
			Fix:      longProse,
			Rejected: longProse,
			Object:   "unused-tagged-object",
			First:    oldDay,
			Last:     oldDay,
			Count:    2,
			Evidence: []entry.Evidence{{
				Source:       entry.SrcAssistant,
				Ref:          "agents/node-budget/ses-human",
				Day:          oldDay,
				N:            1,
				Who:          entry.WhoSelf,
				Role:         "user",
				Authority:    entry.AuthDirectSelfStatement,
				SessionClass: entry.SessionDirectHuman,
				Quote:        "Tagged personal synthetic quote",
			}},
		}

		// 2c. People cold members with non-empty SourceRev, QuoteRef (externalized
		// by Retier), and Reported/ReportedBy to verify People TailQuotes parity.
		peopleColdID1 := "synth-bud-people-01"
		peopleColdID2 := "synth-bud-people-02"
		coldIDs = append(coldIDs, peopleColdID1, peopleColdID2)
		s.S.Entries[peopleColdID1] = &entry.Entry{
			ID:     peopleColdID1,
			Facet:  entry.People,
			Kind:   entry.KindTrait,
			Grain:  entry.Action,
			Part:   entry.PartFact,
			Person: "person:synth-x",
			Status: entry.Dormant,
			Origin: entry.Behavior,
			Text:   "Synthetic person coordinate note one",
			First:  oldDay,
			Last:   oldDay,
			Count:  2,
			Evidence: []entry.Evidence{{
				Source:         entry.SrcRecording,
				Ref:            "recordings/synth-rec-01",
				Day:            oldDay,
				N:              1,
				Speaker:        "Alex Synth",
				Who:            "person:synth-rep",
				Role:           "other",
				Reported:       true,
				ReportedBy:     "person:synth-rep",
				Space:          "space-orchard",
				SourceRev:      "rev-rec-001",
				MinutesVersion: 2,
				Ch:             entry.ChannelASR,
				Era:            entry.EraHistory,
				Authority:      entry.AuthDirectSelfStatement,
				SessionClass:   entry.SessionDirectHuman,
				Quote:          "Synthetic recorded fact about person x number one",
			}},
		}
		s.S.Entries[peopleColdID2] = &entry.Entry{
			ID:     peopleColdID2,
			Facet:  entry.People,
			Kind:   entry.KindTrait,
			Grain:  entry.Action,
			Part:   entry.PartFact,
			Person: "person:synth-x",
			Status: entry.Dormant,
			Origin: entry.Behavior,
			Text:   "Synthetic person coordinate note two",
			First:  oldDay,
			Last:   oldDay,
			Count:  2,
			Evidence: []entry.Evidence{{
				Source:       entry.SrcRecording,
				Ref:          "recordings/synth-rec-02",
				Day:          oldDay,
				N:            2,
				Speaker:      "Morgan Synth",
				Who:          entry.WhoSelf,
				Role:         "user",
				Reported:     true,
				ReportedBy:   "person:synth-rep-2",
				Space:        "space-orchard",
				SourceRev:    "rev-rec-002",
				Ch:           entry.ChannelASR,
				Authority:    entry.AuthDirectSelfStatement,
				SessionClass: entry.SessionDirectHuman,
				Quote:        "Synthetic recorded fact about person x number two",
			}},
		}

		// 3. Single oversized cold entry exceeding the test cache maxBytes.
		oversizedID = "synth-bud-oversized"
		coldIDs = append(coldIDs, oversizedID)
		s.S.Entries[oversizedID] = &entry.Entry{
			ID:     oversizedID,
			Facet:  entry.Interaction,
			Kind:   entry.KindRule,
			Grain:  entry.Action,
			Status: entry.Dormant,
			Origin: entry.Behavior,
			Text:   strings.Repeat("oversized-synthetic-body-", 1200), // > 30 KiB retained Text
			First:  oldDay,
			Last:   oldDay,
			Count:  2,
			Evidence: []entry.Evidence{{
				Source:       entry.SrcAssistant,
				Ref:          "agents/node-budget/ses-human",
				Day:          oldDay,
				N:            1,
				Who:          entry.WhoSelf,
				Role:         "user",
				Authority:    entry.AuthDirectSelfStatement,
				SessionClass: entry.SessionDirectHuman,
				Quote:        "Oversized entry quote",
			}},
		}

		// Hot containers referencing work-method leaves (including oversized),
		// an Abstract container reading ActiveDays/Observed*, Persona containers
		// (untagged + tagged leaf), and a People card container with SourceRev.
		contWM := "synth-bud-cont-wm"
		contAbstract := "synth-bud-cont-abs"
		contPersona := "synth-bud-cont-persona"
		contPersonaTagged := "synth-bud-cont-persona-tagged"
		contPeople := "synth-bud-cont-people"
		containerIDs = []string{contWM, contAbstract, contPersona, contPersonaTagged, contPeople}
		s.S.Entries[contWM] = &entry.Entry{
			ID:      contWM,
			Facet:   entry.Interaction,
			Kind:    entry.KindRule,
			Grain:   entry.Class,
			Status:  entry.Stable,
			Origin:  entry.Behavior,
			Text:    "Synthetic work-method budget container",
			Members: append(slices.Clone(wmMembers), oversizedID),
			First:   oldDay,
			Last:    asOf,
			Count:   4,
		}
		s.S.Entries[contAbstract] = &entry.Entry{
			ID:      contAbstract,
			Facet:   entry.Interaction,
			Kind:    entry.KindRule,
			Grain:   entry.Abstract,
			Status:  entry.Stable,
			Origin:  entry.Behavior,
			Text:    "Synthetic abstract hydrate container",
			Members: slices.Clone(wmMembers[:10]),
			First:   oldDay,
			Last:    asOf,
			Count:   4,
		}
		s.S.Entries[contPersona] = &entry.Entry{
			ID:      contPersona,
			Facet:   entry.Persona,
			Kind:    entry.KindTrait,
			Grain:   entry.Class,
			Status:  entry.Stable,
			Origin:  entry.Behavior,
			Text:    "Synthetic persona container",
			Members: []string{personaColdID},
			First:   oldDay,
			Last:    asOf,
			Count:   2,
		}
		s.S.Entries[contPersonaTagged] = &entry.Entry{
			ID:      contPersonaTagged,
			Facet:   entry.Persona,
			Kind:    entry.KindTrait,
			Grain:   entry.Class,
			Status:  entry.Stable,
			Origin:  entry.Behavior,
			Text:    "Synthetic tagged persona container",
			Members: []string{personaTaggedColdID},
			First:   oldDay,
			Last:    asOf,
			Count:   2,
		}
		s.S.Entries[contPeople] = &entry.Entry{
			ID:      contPeople,
			Facet:   entry.People,
			Kind:    entry.KindTrait,
			Grain:   entry.Class,
			Part:    entry.PartFact,
			Person:  "person:synth-x",
			Status:  entry.Stable,
			Origin:  entry.Behavior,
			Text:    "Synthetic people card container",
			Members: []string{peopleColdID1, peopleColdID2},
			First:   oldDay,
			Last:    asOf,
			Count:   4,
		}

		if err := s.Save(); err != nil {
			t.Fatal(err)
		}
		if err := s.Retier(asOf); err != nil {
			t.Fatal(err)
		}
		s.Unlock()
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		if stripIndex {
			stripColdEntriesIndexForTest(t, dir)
		}
		return dir, coldIDs, oversizedID, containerIDs
	}

	for _, tc := range []struct {
		name         string
		stripIndex   bool
		wantMaxScans int64
	}{
		{name: "indexed", stripIndex: false, wantMaxScans: 0},
		{name: "legacy_unindexed", stripIndex: true, wantMaxScans: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, coldIDs, oversizedID, containerIDs := buildFixture(t, tc.stripIndex)

			h, err := Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = h.Close() }()

			ref, err := Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = ref.Close() }()

			hotMap := make(map[string]bool, len(h.S.Entries))
			for id := range h.S.Entries {
				hotMap[id] = true
			}
			getMerges := func() []entry.PersonMerge {
				return mergePersonGroups(h.S.PersonMerges, graphPersonMerges(h.S))
			}
			bareLookup := func(id string) *entry.Entry {
				if e := ref.S.Entries[id]; e != nil {
					return e
				}
				return ref.S.ColdEntryByID(id)
			}

			var coldScans atomic.Int64
			h.S.ColdScanHook = func() { coldScans.Add(1) }

			const maxEntries = 64
			const maxBytes = 16 * 1024 // 16 KiB strict byte cap (triggers byte eviction well before maxEntries; oversizedID > 30 KiB)
			cache := newSummaryEntryLookupCacheWithBudget(h.S, maxEntries, maxBytes)

			// 1. Walk all cold IDs + oversized entry and verify strict caps & eviction.
			sawEviction := false
			prevLen := 0
			for _, id := range coldIDs {
				e := cache.Lookup(id)
				if e == nil {
					t.Fatalf("%s: expected cold entry %q to resolve", tc.name, id)
				}
				if gotBytes := cache.Bytes(); gotBytes > maxBytes {
					t.Fatalf("%s: cache.Bytes()=%d exceeded maxBytes=%d after %q", tc.name, gotBytes, maxBytes, id)
				}
				if gotLen := cache.Len(); gotLen > maxEntries {
					t.Fatalf("%s: cache.Len()=%d exceeded maxEntries=%d after %q", tc.name, gotLen, maxEntries, id)
				}
				if cache.Len() <= prevLen && prevLen > 0 && id != oversizedID {
					sawEviction = true
				}
				prevLen = cache.Len()
				// Work-method entries and tagged non-work-method leaves must drop
				// unused prose fields while preserving hydrate slices & SourceRev.
				if strings.HasPrefix(id, "synth-bud-wm-") {
					if e.Why != "" || e.Pitfall != "" || e.Fix != "" || e.Default != "" || e.Rejected != "" {
						t.Fatalf("%s: expected work-method prose fields trimmed on %q", tc.name, id)
					}
					if len(e.ActiveDays) == 0 || len(e.ObservedUserWeeks) == 0 || len(e.ObservedSceneTypes) == 0 {
						t.Fatalf("%s: expected hydrate metadata preserved on %q", tc.name, id)
					}
				}
				if id == "synth-bud-persona-tagged" {
					if e.Why != "" || e.Pitfall != "" || e.Fix != "" || e.Rejected != "" || e.Object != "" {
						t.Fatalf("%s: expected tagged non-work-method leaf prose fields trimmed on %q", tc.name, id)
					}
				}
				if id == "synth-bud-persona-untagged" {
					if e.Why == "" {
						t.Fatalf("%s: expected untagged non-work-method leaf Why preserved on %q", tc.name, id)
					}
				}
				if strings.HasPrefix(id, "synth-bud-people-") {
					if len(e.Evidence) == 0 || e.Evidence[0].SourceRev == "" {
						t.Fatalf("%s: expected Evidence.SourceRev preserved on %q", tc.name, id)
					}
				}
			}
			if !sawEviction || cache.Len() >= maxEntries {
				t.Fatalf("%s: expected byte-budget LRU eviction across %d cold entries (len=%d/%d bytes=%d/%d)", tc.name, len(coldIDs), cache.Len(), maxEntries, cache.Bytes(), maxBytes)
			}

			// 2. Oversized single entry must be returned cleanly without being pinned in cache.
			bytesBefore := cache.Bytes()
			lenBefore := cache.Len()
			if ov := cache.Lookup(oversizedID); ov == nil || len(ov.Text) < 20000 {
				t.Fatalf("%s: oversized entry failed to resolve intact", tc.name)
			}
			if cache.Bytes() != bytesBefore || cache.Len() != lenBefore {
				t.Fatalf("%s: oversized entry should not enter cache (before=%d/%d after=%d/%d)",
					tc.name, lenBefore, bytesBefore, cache.Len(), cache.Bytes())
			}

			// 3. MemberSummary built via trimmed budgeted cache must match bare ColdEntryByID 100%.
			for _, cid := range containerIDs {
				gotMS := buildEntryMemberSummaryWith(h.S, hotMap, h.S.Entries[cid], getMerges, cache.Lookup)
				if gotMS != nil && !gotMS.IsEmpty() {
					internMemberSummary(gotMS)
				}
				wantMS := buildEntryMemberSummaryWith(ref.S, hotMap, ref.S.Entries[cid], getMerges, bareLookup)
				if wantMS != nil && !wantMS.IsEmpty() {
					internMemberSummary(wantMS)
				}
				if !reflect.DeepEqual(gotMS, wantMS) {
					t.Fatalf("%s: container %s trimmed-cache MemberSummary mismatch:\ngot:  %+v\nwant: %+v", tc.name, cid, gotMS, wantMS)
				}
				if cid == "synth-bud-cont-people" {
					if gotMS == nil || gotMS.People == nil || len(gotMS.People.TailQuotes) < 2 {
						t.Fatalf("%s: expected people container TailQuotes >= 2, got %+v", tc.name, gotMS)
					}
					for i, tq := range gotMS.People.TailQuotes {
						if tq.SourceRev == "" {
							t.Fatalf("%s: people TailQuotes[%d].SourceRev unexpectedly empty: %+v", tc.name, i, tq)
						}
						if tq.SourceRev != wantMS.People.TailQuotes[i].SourceRev {
							t.Fatalf("%s: people TailQuotes[%d].SourceRev=%q != want %q", tc.name, i, tq.SourceRev, wantMS.People.TailQuotes[i].SourceRev)
						}
					}
				}
				if cache.Bytes() > maxBytes || cache.Len() > maxEntries {
					t.Fatalf("%s: budget exceeded during container %s rebuild: len=%d/%d bytes=%d/%d",
						tc.name, cid, cache.Len(), maxEntries, cache.Bytes(), maxBytes)
				}
			}

			if gotScans := coldScans.Load(); gotScans > tc.wantMaxScans {
				t.Fatalf("%s: ColdScanHook=%d, want <= %d even with LRU eviction", tc.name, gotScans, tc.wantMaxScans)
			}

			cache.Close()
			if cache.Bytes() != 0 || cache.Len() != 0 {
				t.Fatalf("%s: Close did not clear cache state (len=%d bytes=%d)", tc.name, cache.Len(), cache.Bytes())
			}

			coldDir := filepath.Join(dir, ColdDirName)
			if openFDs, supported := countOSOpenFDsUnderDir(coldDir); supported && openFDs != 0 {
				t.Fatalf("%s: %d open cold FDs leaked after Close, want 0", tc.name, openFDs)
			}
		})
	}
}

// TestTrimColdEntryForSummaryCacheQuoteDedupAndParity directly exercises the
// un-externalized (Quote != "" && QuoteRef != "") deduplication branch in
// trimColdEntryForSummaryCache (both live sidecar hits and redacted tombstones)
// along with inline-only Quote preservation, SourceRev preservation, exact
// unsafe.Sizeof byte estimation, and MemberSummary parity.
func TestTrimColdEntryForSummaryCacheQuoteDedupAndParity(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	const asOf = "2026-12-14"
	const oldDay = "2026-08-05"
	qLive := "Synthetic externalized live quote text for dedup branch"
	qRedacted := "Synthetic redacted quote text for dedup branch"
	qInlineOnly := "Synthetic inline-only quote without sidecar ref"
	refLive := entry.QuoteRefFor(qLive)
	refRedacted := entry.QuoteRefFor(qRedacted)

	qs := s.ensureQuoteSidecar()
	if _, err := qs.AppendBatch(map[string]string{
		refLive:     qLive,
		refRedacted: qRedacted,
	}); err != nil {
		t.Fatalf("AppendBatch: %v", err)
	}
	if _, err := qs.AppendRedactions([]QuoteRedactionTombstone{{
		QuoteRef: refRedacted,
		Reason:   "synthetic-redaction",
		Redacted: true,
		At:       asOf + "T00:00:00Z",
	}}); err != nil {
		t.Fatalf("AppendRedactions: %v", err)
	}

	rawCold := &entry.Entry{
		ID:       "synth-dedup-cold-people",
		Facet:    entry.People,
		Kind:     entry.KindTrait,
		Grain:    entry.Action,
		Part:     entry.PartFact,
		Person:   "person:synth-dedup",
		Status:   entry.Dormant,
		Origin:   entry.Behavior,
		Text:     "Synthetic people cold leaf with duplicate inline quotes",
		User:     &entry.UserEdit{Text: "User edited text", At: asOf + "T00:00:00Z"},
		Seed:     &entry.SeedInfo{Source: "synthetic", ID: "seed-1", Kind: "fact", Text: "Seed text payload"},
		Vt:       &entry.ValidTime{F: oldDay, P: entry.VTPrecDay, B: entry.VTBasisStated},
		Leverage: &entry.Leverage{Reach: entry.ReachCrossProject, Horizon: "long", Principle: "synthetic"},
		Flags:    []string{"flag-alpha"},
		First:    oldDay,
		Last:     oldDay,
		Count:    3,
		Evidence: []entry.Evidence{
			{
				Source:       entry.SrcRecording,
				Ref:          "recordings/synth-dedup-1",
				Day:          oldDay,
				N:            1,
				Speaker:      "Jordan Synth",
				Who:          "person:synth-rep",
				Role:         "other",
				Reported:     true,
				ReportedBy:   "person:synth-rep",
				Space:        "space-main",
				SourceRev:    "rev-dedup-1",
				Ch:           entry.ChannelASR,
				Era:          entry.EraHistory,
				Quote:        qLive,
				QuoteRef:     refLive,
				Authority:    entry.AuthDirectSelfStatement,
				SessionClass: entry.SessionDirectHuman,
			},
			{
				Source:       entry.SrcAssistant,
				Ref:          "chats/synth-dedup-2",
				Day:          oldDay,
				N:            2,
				Who:          entry.WhoSelf,
				Role:         "user",
				SourceRev:    "rev-inline-2",
				Quote:        qInlineOnly,
				Authority:    entry.AuthDirectSelfStatement,
				SessionClass: entry.SessionDirectHuman,
			},
			{
				Source:       entry.SrcRecording,
				Ref:          "recordings/synth-dedup-3",
				Day:          oldDay,
				N:            3,
				Who:          entry.WhoSelf,
				Role:         "user",
				SourceRev:    "rev-redact-3",
				Quote:        qRedacted,
				QuoteRef:     refRedacted,
				Authority:    entry.AuthDirectSelfStatement,
				SessionClass: entry.SessionDirectHuman,
			},
		},
	}

	trimmed := trimColdEntryForSummaryCache(s.S, rawCold)
	if trimmed == nil || len(trimmed.Evidence) != 3 {
		t.Fatalf("unexpected trimmed entry: %+v", trimmed)
	}
	// 1. Live sidecar-backed evidence: inline Quote cleared, QuoteRef & SourceRev kept, QuoteOf identical.
	if trimmed.Evidence[0].Quote != "" || trimmed.Evidence[0].QuoteRef != refLive || trimmed.Evidence[0].SourceRev != "rev-dedup-1" {
		t.Fatalf("ev[0] dedup mismatch: %+v", trimmed.Evidence[0])
	}
	if got, want := s.S.QuoteOf(trimmed.Evidence[0]), s.S.QuoteOf(rawCold.Evidence[0]); got != want || got != qLive {
		t.Fatalf("ev[0] QuoteOf mismatch: got=%q want=%q", got, want)
	}
	// 2. Inline-only evidence (no QuoteRef): Quote and SourceRev preserved intact.
	if trimmed.Evidence[1].Quote != qInlineOnly || trimmed.Evidence[1].SourceRev != "rev-inline-2" {
		t.Fatalf("ev[1] inline preservation mismatch: %+v", trimmed.Evidence[1])
	}
	if got, want := s.S.QuoteOf(trimmed.Evidence[1]), s.S.QuoteOf(rawCold.Evidence[1]); got != want || got != qInlineOnly {
		t.Fatalf("ev[1] QuoteOf mismatch: got=%q want=%q", got, want)
	}
	// 3. Redacted sidecar-backed evidence: inline Quote cleared, SourceRev kept, QuoteOf remains empty.
	if trimmed.Evidence[2].Quote != "" || trimmed.Evidence[2].QuoteRef != refRedacted || trimmed.Evidence[2].SourceRev != "rev-redact-3" {
		t.Fatalf("ev[2] redacted dedup mismatch: %+v", trimmed.Evidence[2])
	}
	if got, want := s.S.QuoteOf(trimmed.Evidence[2]), s.S.QuoteOf(rawCold.Evidence[2]); got != want || got != "" {
		t.Fatalf("ev[2] QuoteOf mismatch: got=%q want=%q", got, want)
	}

	// 4. MemberSummary on a hot People container must be 100% field-identical.
	hotCont := &entry.Entry{
		ID:      "synth-dedup-hot-people-cont",
		Facet:   entry.People,
		Kind:    entry.KindTrait,
		Grain:   entry.Class,
		Part:    entry.PartFact,
		Person:  "person:synth-dedup",
		Status:  entry.Stable,
		Origin:  entry.Behavior,
		Text:    "Synthetic people container for quote dedup parity",
		Members: []string{rawCold.ID},
		First:   oldDay,
		Last:    asOf,
		Count:   3,
	}
	s.S.Entries[hotCont.ID] = hotCont
	hotMap := map[string]bool{hotCont.ID: true}
	getMerges := func() []entry.PersonMerge { return nil }

	gotMS := buildEntryMemberSummaryWith(s.S, hotMap, hotCont, getMerges, func(id string) *entry.Entry {
		if id == rawCold.ID {
			return trimmed
		}
		return s.S.Entries[id]
	})
	wantMS := buildEntryMemberSummaryWith(s.S, hotMap, hotCont, getMerges, func(id string) *entry.Entry {
		if id == rawCold.ID {
			return rawCold
		}
		return s.S.Entries[id]
	})
	if !reflect.DeepEqual(gotMS, wantMS) {
		t.Fatalf("quote-dedup MemberSummary mismatch:\ngot:  %+v\nwant: %+v", gotMS, wantMS)
	}
	if gotMS == nil || gotMS.People == nil || len(gotMS.People.TailQuotes) != 2 {
		t.Fatalf("expected 2 live TailQuotes (live + inline, redacted skipped), got %+v", gotMS)
	}
	if gotMS.People.TailQuotes[0].SourceRev != "rev-dedup-1" || gotMS.People.TailQuotes[1].SourceRev != "rev-inline-2" {
		t.Fatalf("expected preserved SourceRev in TailQuotes, got %+v", gotMS.People.TailQuotes)
	}

	// 5. Verify estimateEntryCacheBytes accounts for full struct sizes and retained fields.
	minFloor := int(unsafe.Sizeof(entry.Entry{})) + 96 + len(trimmed.Evidence)*int(unsafe.Sizeof(entry.Evidence{}))
	if gotBytes := estimateEntryCacheBytes(trimmed); gotBytes <= minFloor {
		t.Fatalf("estimateEntryCacheBytes(trimmed)=%d, want > struct floor %d", gotBytes, minFloor)
	}
}
