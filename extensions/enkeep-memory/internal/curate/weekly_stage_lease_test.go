package curate

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/people"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func seedSplitColdPeopleStore(t *testing.T, dir string) {
	t.Helper()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	st.S.ActiveDays = []string{"2026-11-01", "2026-11-05", "2026-12-10"}
	st.S.Contacts[pA] = &entry.Contact{
		Person: pA,
		Name:   "Synthetic Alpha",
		Ties:   map[string]int{people.TieDM: 4},
		Score:  12,
		First:  "2026-10-01",
		Last:   "2026-12-10",
	}
	st.S.Contacts[pB] = &entry.Contact{
		Person: pB,
		Name:   "Synthetic Bravo",
		Ties:   map[string]int{people.TieDM: 3},
		Score:  10,
		First:  "2026-10-01",
		Last:   "2026-12-10",
	}
	// Seed lazy ledger domains so we can assert unrelated domains remain unloaded during S10.
	if st.S.Admitted == nil {
		st.S.Admitted = map[string][]string{}
	}
	st.S.Admitted["2026-11-01"] = []string{"chats/seed"}
	st.S.Digests["chats/seed@2026-11-01"] = &store.Digest{
		Chat:   "chats/seed",
		Day:    "2026-11-01",
		Points: []store.Point{{Text: "synthetic digest note"}},
	}
	st.S.Rejections = append(st.S.Rejections, store.Rejection{
		Key:   "rej-1",
		Class: "fact",
		Code:  "synthetic",
		Claim: "synthetic rejected claim",
		Day:   "2026-11-01",
	})
	if st.S.Graph == nil {
		st.S.Graph = &store.Graph{Nodes: map[string]*store.Node{}, Assertions: map[string]*store.Assertion{}}
	}
	st.S.Graph.Nodes["n-proj-1"] = &store.Node{ID: "n-proj-1", Type: "project", Name: "Alpha", Status: "active"}
	st.S.Corrections = append(st.S.Corrections, entry.Correction{
		ID:     "corr-1",
		At:     "2026-11-05T10:00:00Z",
		Day:    "2026-11-05",
		Source: entry.SrcChat,
		Ref:    "chats/seed",
		Quote:  "synthetic correction quote",
	})
	st.MarkLedgerDirty(
		store.LedgerDomainAdmitted,
		store.LedgerDomainDigests,
		store.LedgerDomainRejections,
		store.LedgerDomainGraph,
		store.LedgerDomainCorrections,
		store.LedgerDomainProposals,
		store.LedgerDomainApplied,
	)

	// Hot recent action for pA.
	st.PutNewEntry(&entry.Entry{
		ID:     "e-hot-alpha-1",
		Facet:  entry.People,
		Grain:  entry.Action,
		Person: pA,
		Part:   entry.PartFact,
		Type:   "role",
		Text:   "coordinates release checklists",
		Domain: entry.Work,
		Status: entry.Candidate,
		Origin: entry.Behavior,
		First:  "2026-12-08",
		Last:   "2026-12-10",
		Count:  2,
		Flags:  []string{"durable"},
		Impact: entry.Impact{Moment: "kb_lookup"},
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat,
			Ref:    "chats/team-alpha",
			Day:    "2026-12-10",
			N:      1,
			Who:    pA,
			Quote:  "I coordinate release checklists",
		}},
	})
	// Old low-signal action for pA that will migrate to cold tier.
	st.PutNewEntry(&entry.Entry{
		ID:     "e-cold-alpha-2",
		Facet:  entry.People,
		Grain:  entry.Action,
		Person: pA,
		Part:   entry.PartFact,
		Type:   "role",
		Text:   "maintains build scripts",
		Domain: entry.Work,
		Status: entry.Candidate,
		Origin: entry.Behavior,
		First:  "2026-10-01",
		Last:   "2026-10-05",
		Count:  1,
		Impact: entry.Impact{Moment: "kb_lookup"},
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat,
			Ref:    "chats/team-build",
			Day:    "2026-10-05",
			N:      1,
			Who:    pA,
			Quote:  "I maintain build scripts",
		}},
	})
	// Old low-signal action for pB that will migrate to cold tier.
	st.PutNewEntry(&entry.Entry{
		ID:     "e-cold-bravo-1",
		Facet:  entry.People,
		Grain:  entry.Action,
		Person: pB,
		Part:   entry.PartInferred,
		Type:   "style",
		Text:   "prefers written summaries before meetings",
		Domain: entry.Work,
		Status: entry.Candidate,
		Origin: entry.Behavior,
		First:  "2026-10-02",
		Last:   "2026-10-06",
		Count:  1,
		Impact: entry.Impact{Moment: "kb_lookup"},
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat,
			Ref:    "chats/team-bravo",
			Day:    "2026-10-06",
			N:      1,
			Who:    pB,
			Quote:  "please send a written summary first",
		}},
	})
	// Extra cold non-people entries to verify they stay cold and unhydrated.
	for i := 1; i <= 10; i++ {
		st.PutNewEntry(&entry.Entry{
			ID:     "e-cold-bg-" + string(rune('a'+i-1)),
			Facet:  entry.Workflow,
			Grain:  entry.Action,
			Text:   "background dormant workflow item",
			Status: entry.Dormant,
			Origin: entry.Behavior,
			First:  "2026-09-01",
			Last:   "2026-09-10",
			Count:  1,
			Evidence: []entry.Evidence{{
				Source: entry.SrcChat,
				Ref:    "chats/bg",
				Day:    "2026-09-10",
				Who:    entry.WhoSelf,
				Quote:  "background quote",
			}},
		})
	}

	if err := st.Save(); err != nil {
		t.Fatalf("Save seed: %v", err)
	}
	if _, err := st.MigrateToSplit(store.SplitMigrateOptions{}); err != nil {
		t.Fatalf("MigrateToSplit: %v", err)
	}
	if err := st.Retier("2026-12-10"); err != nil {
		t.Fatalf("Retier: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close seed: %v", err)
	}
}

func deterministicCardsModel(onCall func(person string)) *funcModel {
	return cardsAnswer(func(in map[string]any) any {
		person, _ := in["person"].(string)
		if onCall != nil {
			onCall(person)
		}
		items, _ := cardIDs(in)
		texts := make([]string, 0, len(items))
		for txt := range items {
			texts = append(texts, txt)
		}
		sort.Strings(texts)
		var lines []any
		for i, txt := range texts {
			lines = append(lines, map[string]any{
				"line":  "",
				"key":   "k" + string(rune('1'+i)),
				"part":  "fact",
				"dim":   "role",
				"text":  "folded: " + txt,
				"items": []string{items[txt]},
			})
		}
		return map[string]any{
			"lines":  lines,
			"skip":   []string{},
			"advice": "keep updates concise",
		}
	})
}

type peopleCardsSnapshot struct {
	Lines     []string
	Proposals []string
}

func snapshotPeopleCardsAndProposals(st *store.Store) peopleCardsSnapshot {
	var lines []string
	for _, e := range st.S.Entries {
		if e != nil && e.Facet == entry.People && e.Grain == entry.Class && e.Live() {
			b, _ := json.Marshal(map[string]any{
				"person": e.Person,
				"part":   e.Part,
				"type":   e.Type,
				"text":   e.Text,
				"status": e.Status,
			})
			lines = append(lines, string(b))
		}
	}
	sort.Strings(lines)

	var props []string
	for _, p := range st.S.Proposals {
		if p != nil {
			b, _ := json.Marshal(map[string]any{
				"kind":   p.Kind,
				"target": p.Target,
				"title":  p.Title,
				"status": p.Status,
			})
			props = append(props, string(b))
		}
	}
	sort.Strings(props)
	return peopleCardsSnapshot{Lines: lines, Proposals: props}
}

// TestWeeklyResumeS10ZeroColdZeroHydrateAndEquivalence verifies P1:
// resuming RunWeekly from completed=9/12 (S01..S09 done, entering S10_weekly_people):
//  1. Never calls holdCold() (ColdLoaded() remains false throughout S10).
//  2. Never calls HydrateAllEntriesLocked() (HydrateAllCount() == 0 throughout S10).
//  3. Keeps unrelated lazy ledgers (admitted, digests, rejections, graph, corrections) unloaded.
//  4. Produces 100% equivalent people card lines and proposals vs. a full-loaded control group.
func TestWeeklyResumeS10ZeroColdZeroHydrateAndEquivalence(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "force")

	fixedNow := func() time.Time { return time.Date(2026, 12, 13, 2, 0, 0, 0, time.UTC) }

	// Control group: full cold + full hydrate before S10.
	ctrlDir := t.TempDir()
	seedSplitColdPeopleStore(t, ctrlDir)
	ctrlSt, err := store.Open(ctrlDir)
	if err != nil {
		t.Fatalf("Open ctrl: %v", err)
	}
	defer ctrlSt.Close()

	ctrlCur := &Curator{St: ctrlSt, Model: deterministicCardsModel(nil), Cards: PeopleCards{}, Loc: time.UTC, Now: fixedNow}
	ctrlSt.Lock()
	relCold, err := ctrlSt.AcquireCold()
	if err != nil {
		ctrlSt.Unlock()
		t.Fatalf("ctrl AcquireCold: %v", err)
	}
	relProps, err := ctrlSt.AcquireLedger(store.LedgerDomainProposals, store.LedgerDomainApplied)
	if err != nil {
		relCold()
		ctrlSt.Unlock()
		t.Fatalf("ctrl AcquireLedger: %v", err)
	}
	ctrlSt.HydrateAllEntriesLocked()
	ctrlSt.Unlock()

	if err := ctrlCur.runCardsUnlocked(context.Background(), ctrlCur.Model, "2026-12-13", &store.Run{Counts: map[string]int{}}, nil); err != nil {
		ctrlSt.Lock()
		relProps()
		relCold()
		ctrlSt.Unlock()
		t.Fatalf("ctrl runCardsUnlocked: %v", err)
	}
	ctrlSt.Lock()
	ctrlSnap := snapshotPeopleCardsAndProposals(ctrlSt)
	relProps()
	relCold()
	ctrlSt.Unlock()

	if len(ctrlSnap.Lines) < 3 {
		t.Fatalf("control group expected >= 3 folded lines (hot + cold for pA and pB), got %+v", ctrlSnap.Lines)
	}

	// Experiment group: write weekly-checkpoint.json with S01..S09 completed (9/12), stop after S10.
	expDir := t.TempDir()
	seedSplitColdPeopleStore(t, expDir)
	cp := &WeeklyCheckpoint{
		Version:   WeeklyCheckpointVersion,
		Week:      "2026-W50",
		RunID:     "resume-s10-test",
		StartedAt: "2026-12-10T01:00:00Z",
		UpdatedAt: "2026-12-10T01:10:00Z",
		Stage:     StageS09HealthPropose,
		CompletedStages: []string{
			StageS01ItemsAge,
			StageS02Consolidate,
			StageS03MergeClasses,
			StageS04LiftAbstracts,
			StageS05ReviewImpact,
			StageS06ItemsConsolidate,
			StageS07GraphAge,
			StageS08Reconcile,
			StageS09HealthPropose,
		},
		Counts: map[string]int{},
	}
	if err := SaveWeeklyCheckpoint(expDir, cp); err != nil {
		t.Fatalf("SaveWeeklyCheckpoint: %v", err)
	}

	expSt, err := store.OpenWithOptions(expDir, store.OpenOptions{
		LazyEvidence:      true,
		LazyLedgers:       true,
		LazyMemberSummary: true,
		SlimServeEntries:  true,
	})
	if err != nil {
		t.Fatalf("Open exp: %v", err)
	}
	defer expSt.Close()

	var observedCalls atomic.Int32
	var sawColdLoaded atomic.Bool
	var sawHydrateAll atomic.Bool
	var loadedUnrelated []store.LedgerDomain

	unrelated := []store.LedgerDomain{
		store.LedgerDomainAdmitted,
		store.LedgerDomainDigests,
		store.LedgerDomainRejections,
		store.LedgerDomainGraph,
		store.LedgerDomainCorrections,
		store.LedgerDomainTelemetry,
	}

	expCur := &Curator{
		St:    expSt,
		Cards: PeopleCards{},
		Loc:   time.UTC,
		Now:   fixedNow,
		Model: deterministicCardsModel(func(_ string) {
			observedCalls.Add(1)
			expSt.Lock()
			if expSt.ColdLoaded() {
				sawColdLoaded.Store(true)
			}
			if expSt.HydrateAllCount() > 0 {
				sawHydrateAll.Store(true)
			}
			for _, d := range unrelated {
				if expSt.LedgerLoaded(d) && !slices.Contains(loadedUnrelated, d) {
					loadedUnrelated = append(loadedUnrelated, d)
				}
			}
			expSt.Unlock()
		}),
		WeeklyHook: func(stage string, _ *WeeklyCheckpoint) error {
			if stage == StageS10WeeklyPeople {
				return context.Canceled // stop right after S10 so S11/S12 do not mutate state
			}
			return nil
		},
	}

	_, err = expCur.RunWeekly(context.Background(), "2026-W50", false)
	if err == nil {
		t.Fatal("expected hook abort at S10 completion")
	}

	if observedCalls.Load() < 2 {
		t.Fatalf("expected S10 to invoke cards model for both focus people, got %d calls", observedCalls.Load())
	}
	if sawColdLoaded.Load() {
		t.Fatal("S10 loaded the full cold tier (ColdLoaded() == true), expected zero holdCold()")
	}
	if sawHydrateAll.Load() || expSt.HydrateAllCount() != 0 {
		t.Fatalf("S10 called HydrateAllEntriesLocked (count=%d), expected 0", expSt.HydrateAllCount())
	}
	if len(loadedUnrelated) > 0 {
		t.Fatalf("S10 loaded unrelated lazy ledger domains: %v", loadedUnrelated)
	}

	// Verify equivalence with the full-loaded control group.
	expSt.Lock()
	relExpProps, perr := expSt.AcquireLedger(store.LedgerDomainProposals)
	if perr != nil {
		expSt.Unlock()
		t.Fatalf("exp AcquireLedger proposals: %v", perr)
	}
	expSnap := snapshotPeopleCardsAndProposals(expSt)
	relExpProps()
	expSt.Unlock()

	if !reflect.DeepEqual(expSnap.Lines, ctrlSnap.Lines) {
		t.Fatalf("S10 people card lines differ from full-loaded control:\ngot:  %v\nwant: %v", expSnap.Lines, ctrlSnap.Lines)
	}
	if !reflect.DeepEqual(expSnap.Proposals, ctrlSnap.Proposals) {
		t.Fatalf("S10 people card proposals differ from full-loaded control:\ngot:  %v\nwant: %v", expSnap.Proposals, ctrlSnap.Proposals)
	}
}

// TestWeeklyFullRunReleasesColdBeforeS10AndAvoidsFlattenedLeak verifies that a full S01..S12
// weekly run releases the cold tier after S05 and S09 before entering S10, executes S10 without
// holdCold or HydrateAllEntriesLocked, and finishes with ColdLoaded() == false and ColdFlattened() == false.
func TestWeeklyFullRunReleasesColdBeforeS10AndAvoidsFlattenedLeak(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "force")
	dir := t.TempDir()
	seedSplitColdPeopleStore(t, dir)

	st, err := store.OpenWithOptions(dir, store.OpenOptions{
		LazyEvidence:      true,
		LazyLedgers:       true,
		LazyMemberSummary: true,
		SlimServeEntries:  true,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	var hydrateBeforeS10 int64
	var s10SawCold atomic.Bool
	var s10HydrateDelta atomic.Int64
	var stagesSeen []string

	cur := &Curator{
		St:    st,
		Cards: PeopleCards{},
		Loc:   time.UTC,
		Now:   func() time.Time { return time.Date(2026, 12, 13, 2, 0, 0, 0, time.UTC) },
		Model: deterministicCardsModel(func(_ string) {
			st.Lock()
			if st.ColdLoaded() {
				s10SawCold.Store(true)
			}
			s10HydrateDelta.Store(st.HydrateAllCount() - hydrateBeforeS10)
			st.Unlock()
		}),
		WeeklyHook: func(stage string, _ *WeeklyCheckpoint) error {
			stagesSeen = append(stagesSeen, stage)
			if stage == StageS09HealthPropose {
				hydrateBeforeS10 = st.HydrateAllCount()
			}
			return nil
		},
	}

	if _, err := cur.RunWeekly(context.Background(), "2026-W50", false); err != nil {
		t.Fatalf("RunWeekly full: %v", err)
	}
	if !slices.Contains(stagesSeen, StageS10WeeklyPeople) {
		t.Fatalf("expected S10 to run, stagesSeen=%v", stagesSeen)
	}
	if s10SawCold.Load() {
		t.Fatal("S10 saw ColdLoaded() == true during full weekly run; S09 failed to release cold lease before S10")
	}
	if s10HydrateDelta.Load() != 0 {
		t.Fatalf("S10 incremented HydrateAllCount by %d, want 0", s10HydrateDelta.Load())
	}

	st.Lock()
	coldLoaded := st.ColdLoaded()
	coldFlattened := st.ColdFlattened()
	st.Unlock()
	if coldLoaded {
		t.Fatal("ColdLoaded() == true after RunWeekly exit")
	}
	if coldFlattened {
		t.Fatal("ColdFlattened() == true after RunWeekly exit")
	}
}

// TestNeverForCardScansColdRetiredUserEvalAndInferred verifies that when the cold tier is unloaded,
// neverForCard still scans cold non-live/retired PartUserEval and PartInferred rows for persons so
// QuotesCard blocks repeating them.
func TestNeverForCardScansColdRetiredUserEvalAndInferred(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "force")
	dir := t.TempDir()

	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	st.S.ActiveDays = []string{"2026-10-01", "2026-12-10"}
	st.PutNewEntry(&entry.Entry{
		ID:      "e-cold-retired-eval",
		Facet:   entry.People,
		Grain:   entry.Action,
		Person:  pA,
		Part:    entry.PartUserEval,
		Text:    "moves slowly on design reviews",
		Status:  entry.Dormant,
		Origin:  entry.Behavior,
		First:   "2026-09-01",
		Last:    "2026-09-05",
		ValidTo: "2026-09-10", // non-live / retired
		Count:   1,
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat,
			Ref:    "chats/private-note",
			Day:    "2026-09-05",
			Who:    entry.WhoSelf,
			Quote:  "they move way too slowly on design reviews",
		}},
	})
	st.PutNewEntry(&entry.Entry{
		ID:      "e-cold-retired-inferred",
		Facet:   entry.People,
		Grain:   entry.Action,
		Person:  pA,
		Part:    entry.PartInferred,
		Text:    "hesitates to approve scope changes",
		Status:  entry.Dormant,
		Origin:  entry.Behavior,
		First:   "2026-09-02",
		Last:    "2026-09-06",
		ValidTo: "2026-09-12", // non-live / retired
		Count:   1,
	})
	if err := st.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if err := st.Retier("2026-12-10"); err != nil {
		t.Fatalf("Retier: %v", err)
	}
	defer st.Close()

	if st.ColdLoaded() {
		t.Fatal("expected cold tier unloaded")
	}
	if st.S.Entries["e-cold-retired-eval"] != nil || st.S.Entries["e-cold-retired-inferred"] != nil {
		t.Fatal("expected retired eval/inferred entries to reside in cold tier only")
	}

	never := neverForCard(st.S, []string{pA})
	if !QuotesCard("moves slowly on design reviews", never) {
		t.Fatalf("QuotesCard missed cold retired PartUserEval text; never=%v", never)
	}
	if !QuotesCard("they move way too slowly on design reviews", never) {
		t.Fatalf("QuotesCard missed cold retired PartUserEval self quote; never=%v", never)
	}
	if !QuotesCard("hesitates to approve scope changes", never) {
		t.Fatalf("QuotesCard missed cold retired PartInferred text; never=%v", never)
	}
	// Verify zero hot-pool pollution.
	if st.S.Entries["e-cold-retired-eval"] != nil || st.S.Entries["e-cold-retired-inferred"] != nil {
		t.Fatal("neverForCard must not fault cold entries into the hot map")
	}
}

// TestRunCardsUnlockedMidLoopSaveRetierDoesNotSkipRemainingFocusPeople verifies that when
// commitLocked -> Save() at person #10 triggers an auto re-tier evicting cold-eligible actions of
// persons #11..#12 back to the cold tier, runCardsUnlocked re-faults each remaining person on demand
// and folds all 12 Focus contacts without silently skipping them.
func TestRunCardsUnlockedMidLoopSaveRetierDoesNotSkipRemainingFocusPeople(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "")
	// Threshold 18: 12 initial actions start below threshold (no cold tier yet); after 10 people
	// each add 1 folded Class line, len(Entries) hits 22 >= 18 and the commit at person #10
	// triggers Save() -> RetierIfNeededLocked(), evicting persons #11 and #12's old actions to cold!
	defer store.SetColdTierMinEntriesForTest(18)()

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	st.S.ActiveDays = []string{"2026-10-01", "2026-12-10"}
	for i := 1; i <= 12; i++ {
		pid := fmt.Sprintf("person:focus-%02d", i)
		st.S.Contacts[pid] = &entry.Contact{
			Person: pid,
			Name:   fmt.Sprintf("Synthetic Person %02d", i),
			Ties:   map[string]int{people.TieDM: 3},
			Score:  20 - i,
			First:  "2026-10-01",
			Last:   "2026-12-10",
		}
		// Old low-signal Candidate action (cold-eligible once auto re-tier kicks in at Save #10).
		st.PutNewEntry(&entry.Entry{
			ID:     fmt.Sprintf("act-focus-%02d", i),
			Facet:  entry.People,
			Grain:  entry.Action,
			Person: pid,
			Part:   entry.PartFact,
			Type:   "role",
			Text:   fmt.Sprintf("handles module %02d", i),
			Domain: entry.Work,
			Status: entry.Candidate,
			Origin: entry.Behavior,
			First:  "2026-10-01",
			Last:   "2026-10-05",
			Count:  1,
			Impact: entry.Impact{Moment: "kb_lookup"},
			Evidence: []entry.Evidence{{
				Source: entry.SrcChat,
				Ref:    fmt.Sprintf("chats/mod-%02d", i),
				Day:    "2026-10-05",
				N:      1,
				Who:    pid,
				Quote:  fmt.Sprintf("I handle module %02d", i),
			}},
		})
	}
	if err := st.Save(); err != nil {
		t.Fatalf("Save seed: %v", err)
	}

	var retierCalls atomic.Int32
	st.ColdRetierHook = func() { retierCalls.Add(1) }
	defer func() { st.ColdRetierHook = nil }()

	var foldedCalls atomic.Int32
	cur := &Curator{
		St:    st,
		Cards: PeopleCards{},
		Loc:   time.UTC,
		Now:   func() time.Time { return time.Date(2026, 12, 13, 2, 0, 0, 0, time.UTC) },
		Model: deterministicCardsModel(func(_ string) { foldedCalls.Add(1) }),
	}
	run := &store.Run{ID: "r-midloop", Kind: "weekly", Period: "2026-W50", Counts: map[string]int{}}
	w := &weeklyRunner{
		c:     cur,
		cp:    &WeeklyCheckpoint{Version: WeeklyCheckpointVersion, Week: "2026-W50", RunID: "r-midloop", Counts: map[string]int{}},
		run:   run,
		usage: &bufferedUsage{},
	}
	if err := cur.runCardsUnlocked(context.Background(), cur.Model, "2026-12-13", run, w); err != nil {
		t.Fatalf("runCardsUnlocked: %v", err)
	}
	if retierCalls.Load() == 0 {
		t.Fatal("expected commit at person #10 to trigger mid-loop auto re-tier")
	}
	if foldedCalls.Load() != 12 {
		t.Fatalf("foldedCalls = %d, want 12 (persons #11-#12 must not be skipped after mid-loop re-tier)", foldedCalls.Load())
	}
	if run.Counts["cards_people"] != 12 {
		t.Fatalf("cards_people = %d, want 12", run.Counts["cards_people"])
	}
}
