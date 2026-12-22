package curate

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func openDualLazyCurateStores(t *testing.T, entries []*entry.Entry) (eager, lazy *store.Store) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	st.Lock()
	for _, e := range entries {
		st.S.Entries[e.ID] = e
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatalf("Save: %v", err)
	}
	if _, err := st.MigrateToSplit(store.SplitMigrateOptions{}); err != nil {
		st.Unlock()
		t.Fatalf("MigrateToSplit: %v", err)
	}
	st.Unlock()
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	eager, err = store.OpenWithOptions(dir, store.OpenOptions{LazyEvidence: false})
	if err != nil {
		t.Fatalf("OpenWithOptions eager: %v", err)
	}
	t.Cleanup(func() { _ = eager.Close() })
	lazy, err = store.OpenWithOptions(dir, store.OpenOptions{
		LazyEvidence:      true,
		LazyLedgers:       true,
		LazyMemberSummary: true,
		SlimServeEntries:  true,
	})
	if err != nil {
		t.Fatalf("OpenWithOptions lazy: %v", err)
	}
	t.Cleanup(func() { _ = lazy.Close() })
	return eager, lazy
}

func TestFastFactCorrectionEventsLazyBaseEquivalence(t *testing.T) {
	// Incumbent core single-slot entry holding value "synth-level-old".
	incumbent := wp14LevelEntry("e-incumbent", "synth-level-old", entry.Stable, "",
		wp14Evidence(entry.SrcChat, "chats/inc-1", "2026-10-01", 1, entry.WhoSelf, "user", nil))

	// Existing multi-row candidate entry whose earlier row [1] is a historical qualifying
	// correction row, while row [2] is a non-qualifying agent row. When base is dehydrated
	// in serve mode, len(baseE.Evidence) == 1 even though base actually holds 3 rows.
	existing := wp14LevelEntry("e-existing-cand", "synth-level-new", entry.Candidate, entry.KindState,
		wp14Evidence(entry.SrcChat, "chats/old-0", "2026-11-01", 1, entry.WhoSelf, "user", nil),
		wp14Evidence(entry.SrcChat, "chats/old-1", "2026-11-10", 2, entry.WhoSelf, "user",
			func(ev *entry.Evidence) {
				ev.Chg = true
				ev.Quote = "Historical correction: my level is synth-level-new."
			}),
		wp14Evidence(entry.SrcAgent, "agents/old-2", "2026-11-20", 3, "other", "assistant", nil),
	)

	eagerSt, lazySt := openDualLazyCurateStores(t, []*entry.Entry{incumbent, existing})
	if !lazySt.S.IsEvidenceLazy(lazySt.S.Entries[existing.ID]) {
		t.Fatalf("expected %s to be lazy in base", existing.ID)
	}

	// Case A: fast pass appends only a non-qualifying agent row (row [3]). Neither eager nor lazy
	// base may re-slice historical row [1] as a new fast-pass correction!
	stagedNoQual := &store.State{Entries: map[string]*entry.Entry{}}
	stagedA := existing.Clone()
	stagedA.Evidence = append(stagedA.Evidence,
		wp14Evidence(entry.SrcAgent, "agents/fast-3", "2026-12-10", 4, "other", "assistant", nil))
	stagedNoQual.Entries[stagedA.ID] = stagedA

	gotEagerA := FastFactCorrectionEvents(eagerSt.S, stagedNoQual, "2026-12-10T08:00:00Z")
	gotLazyA := FastFactCorrectionEvents(lazySt.S, stagedNoQual, "2026-12-10T08:00:00Z")
	if len(gotEagerA) != 0 || len(gotLazyA) != 0 {
		t.Fatalf("non-qualifying trailing row must emit 0 events: eager=%d lazy=%d", len(gotEagerA), len(gotLazyA))
	}

	// Case B: fast pass appends a genuine qualifying user correction row (row [3]). Both eager and
	// lazy base must emit the exact same single correction referencing row [3] (not historical row [1]).
	stagedQual := &store.State{Entries: map[string]*entry.Entry{}}
	stagedB := existing.Clone()
	stagedB.Evidence = append(stagedB.Evidence,
		wp14Evidence(entry.SrcChat, "chats/fast-qual-3", "2026-12-10", 5, entry.WhoSelf, "user",
			func(ev *entry.Evidence) {
				ev.Chg = true
				ev.Quote = "Actually I am now synth-level-new."
			}))
	stagedQual.Entries[stagedB.ID] = stagedB

	gotEagerB := FastFactCorrectionEvents(eagerSt.S, stagedQual, "2026-12-10T08:00:00Z")
	gotLazyB := FastFactCorrectionEvents(lazySt.S, stagedQual, "2026-12-10T08:00:00Z")
	if len(gotEagerB) != 1 || len(gotLazyB) != 1 {
		t.Fatalf("qualifying trailing row must emit 1 event: eager=%d lazy=%d", len(gotEagerB), len(gotLazyB))
	}
	if gotLazyB[0].Ref.Ref != "chats/fast-qual-3" || gotEagerB[0].Ref.Ref != "chats/fast-qual-3" {
		t.Fatalf("expected ref chats/fast-qual-3, got eager=%q lazy=%q", gotEagerB[0].Ref.Ref, gotLazyB[0].Ref.Ref)
	}
	// Normalize random event ID before full JSON byte comparison.
	gotEagerB[0].ID = "fixed"
	gotLazyB[0].ID = "fixed"
	bE, _ := json.Marshal(gotEagerB)
	bL, _ := json.Marshal(gotLazyB)
	if !bytes.Equal(bE, bL) {
		t.Fatalf("FastFactCorrectionEvents byte mismatch:\neager=%s\nlazy =%s", string(bE), string(bL))
	}
}

func TestScopePartyAndHistoryRuleLazyEquivalence(t *testing.T) {
	// Self-reported explicit-global entry carrying two about/ birth-channel rows (Count == 2).
	// Under lazy dehydration (1 row in RAM), stateless EntryHasExplicitGlobal sees Count=2 > len=1
	// and falsely returns false, whereas scopePartyOfInState reads all 2 rows and returns true.
	explicitGlobal := &entry.Entry{
		ID:             "ent-explicit-global-1",
		Facet:          entry.Workflow,
		Grain:          entry.Action,
		Type:           "rule",
		Kind:           entry.KindRule,
		Status:         entry.Stable,
		Origin:         entry.SelfReport,
		Text:           "Always run synthetic checks before opening a pull request",
		Scopes:         []entry.Scope{{Kind: entry.ScopeGlobal}},
		ScopeDefaulted: false,
		First:          "2026-11-01",
		Last:           "2026-12-01",
		Count:          2,
		Evidence: []entry.Evidence{
			{Source: entry.SrcAbout, Ref: "about/self-report-0", Day: "2026-11-01", N: 1, Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement, Quote: "About me: always run synthetic checks first."},
			{Source: entry.SrcAbout, Ref: "about/self-report-1", Day: "2026-12-01", N: 2, Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement, Quote: "Reiterated in profile settings."},
		},
	}
	// Cross-channel SelfReport entry whose row [0] is a chat row and trailing row [1] is about/ (Count == 1):
	// stateless check only sees trailing about/ and falsely returns true, whereas InState sees row [0] and returns false.
	mixedBirth := &entry.Entry{
		ID:             "ent-mixed-birth-1",
		Facet:          entry.Workflow,
		Grain:          entry.Action,
		Type:           "rule",
		Kind:           entry.KindRule,
		Status:         entry.Stable,
		Origin:         entry.SelfReport,
		Text:           "Keep cross-channel entries non-explicit-global",
		Scopes:         []entry.Scope{{Kind: entry.ScopeGlobal}},
		ScopeDefaulted: false,
		First:          "2026-11-01",
		Last:           "2026-12-01",
		Count:          1,
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/non-birth-0", Day: "2026-11-01", N: 1, Who: entry.WhoSelf},
			{Source: entry.SrcAbout, Ref: "about/self-tail-1", Day: "2026-12-01", N: 2, Who: entry.WhoSelf},
		},
	}
	// Pure-history rule entry with 2 history rows vs mixed rule entry with history row [0] and live row [1].
	histRule := &entry.Entry{
		ID:     "ent-hist-rule-1",
		Facet:  entry.Workflow,
		Grain:  entry.Action,
		Type:   "rule",
		Kind:   entry.KindRule,
		Status: entry.Candidate,
		Origin: entry.Behavior,
		Text:   "Historical release checklist item",
		First:  "2025-02-01",
		Last:   "2025-03-01",
		Count:  2,
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/h-1", Day: "2025-02-01", N: 1, Who: entry.WhoSelf, Era: entry.EraHistory},
			{Source: entry.SrcChat, Ref: "chats/h-2", Day: "2025-03-01", N: 2, Who: entry.WhoSelf, Era: entry.EraHistory},
		},
	}
	mixedRule := &entry.Entry{
		ID:     "ent-mixed-rule-1",
		Facet:  entry.Workflow,
		Grain:  entry.Action,
		Type:   "rule",
		Kind:   entry.KindRule,
		Status: entry.Candidate,
		Origin: entry.Behavior,
		Text:   "Live-and-history checklist item",
		First:  "2026-11-01",
		Last:   "2025-03-01",
		Count:  2,
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/live-0", Day: "2026-11-01", N: 1, Who: entry.WhoSelf},
			{Source: entry.SrcChat, Ref: "chats/hist-tail", Day: "2025-03-01", N: 2, Who: entry.WhoSelf, Era: entry.EraHistory},
		},
	}

	eagerSt, lazySt := openDualLazyCurateStores(t, []*entry.Entry{explicitGlobal, mixedBirth, histRule, mixedRule})
	for _, id := range []string{explicitGlobal.ID, mixedBirth.ID, histRule.ID, mixedRule.ID} {
		if !lazySt.S.IsEvidenceLazy(lazySt.S.Entries[id]) {
			t.Fatalf("expected %s to be lazy", id)
		}
	}

	// 1. scopePartyOfInState & accumulateScopesForMode equivalence (both positive and negative birth-channel cases).
	pE := scopePartyOfInState(eagerSt.S, eagerSt.S.Entries[explicitGlobal.ID])
	pL := scopePartyOfInState(lazySt.S, lazySt.S.Entries[explicitGlobal.ID])
	if !pE.ExplicitGlobal || pL.ExplicitGlobal != pE.ExplicitGlobal {
		t.Fatalf("ExplicitGlobal mismatch: eager=%v lazy=%v (want true)", pE.ExplicitGlobal, pL.ExplicitGlobal)
	}
	mE := scopePartyOfInState(eagerSt.S, eagerSt.S.Entries[mixedBirth.ID])
	mL := scopePartyOfInState(lazySt.S, lazySt.S.Entries[mixedBirth.ID])
	if mE.ExplicitGlobal || mL.ExplicitGlobal {
		t.Fatalf("mixedBirth ExplicitGlobal must be false in both modes: eager=%v lazy=%v", mE.ExplicitGlobal, mL.ExplicitGlobal)
	}
	otherScoped := ScopeParty{Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "Orchard"}}}
	scE, defE := accumulateScopesForMode(ApplicabilityMergeOn, pE, otherScoped)
	scL, defL := accumulateScopesForMode(ApplicabilityMergeOn, pL, otherScoped)
	bScE, _ := json.Marshal(scE)
	bScL, _ := json.Marshal(scL)
	if defE != defL || !bytes.Equal(bScE, bScL) {
		t.Fatalf("accumulated scopes mismatch: eager=(%s,%v) lazy=(%s,%v)", string(bScE), defE, string(bScL), defL)
	}

	// 2. HistoryOnlyRuleOrTraitInState equivalence (especially mixedRule whose trailing row is EraHistory).
	if !HistoryOnlyRuleOrTraitInState(eagerSt.S, eagerSt.S.Entries[histRule.ID]) || !HistoryOnlyRuleOrTraitInState(lazySt.S, lazySt.S.Entries[histRule.ID]) {
		t.Fatal("histRule must be HistoryOnlyRuleOrTraitInState == true in both modes")
	}
	if HistoryOnlyRuleOrTraitInState(eagerSt.S, eagerSt.S.Entries[mixedRule.ID]) || HistoryOnlyRuleOrTraitInState(lazySt.S, lazySt.S.Entries[mixedRule.ID]) {
		t.Fatal("mixedRule with live row [0] and history tail [1] must be HistoryOnlyRuleOrTraitInState == false in both modes")
	}
}
