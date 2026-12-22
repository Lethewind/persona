package main

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// Synthetic English integration tests for v0.8 cold-tier storage:
//   - MemberSummary + person_index + tightened sidecar keep preserve 100% byte-identical exits
//     (including longtail_person_cards) across shadow and active modes.
//   - Concurrent warmMemoryPoolAsync, ensureLedger, ledgerSnapshot, and memoryPage pass under -race.

func TestV08TierColdExitsParityWithColdMembersAndLongTailPeople(t *testing.T) {
	dir := t.TempDir()
	day := "2026-11-30"
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Lock()
	st.S.ActiveDays = []string{"2026-09-01", "2026-10-15", "2026-11-10", day}
	st.S.Switches = map[string]entry.SwitchSetting{
		entry.K14People:   {Value: "on"},
		entry.K15Inferred: {Value: "on"},
	}

	// 1. Hot stable class with cold dormant member (tests MemberSummary across memsrc, overview, portrait, ledger).
	coldLeaf := &entry.Entry{
		ID: "e-leaf-cold", Facet: entry.Interaction, Grain: entry.Action, Type: "correction",
		Text: "Never force-push shared release branches", Status: entry.Dormant, Origin: entry.Behavior,
		Domain: entry.Work, First: "2026-09-01", Last: "2026-09-10", Count: 2,
		ActiveDays: []string{"2026-09-01", "2026-09-10"},
		Scopes:     []entry.Scope{{Kind: entry.ScopeProject, Name: "release-pipeline"}},
		Evidence: []entry.Evidence{
			{Source: entry.SrcAssistant, Ref: "assistant/s1", Day: "2026-09-01", N: 1, Who: entry.WhoSelf, Role: "user", Quote: "never force-push the release branch"},
			{Source: entry.SrcAgent, Ref: "agents/host1/s2", Day: "2026-09-10", N: 2, Who: entry.WhoSelf, Role: "user", Quote: "stop pushing force updates to release"},
		},
	}
	hotClass := &entry.Entry{
		ID: "e-class-hot", Facet: entry.Interaction, Grain: entry.Class, Type: "correction",
		Text: "Always preserve release branch history without force-push", Status: entry.Stable, Origin: entry.Behavior,
		Domain: entry.Work, First: "2026-09-01", Last: day, Count: 3, Members: []string{"e-leaf-cold"},
		Impact: entry.Impact{Moment: "use_object", Action: "preserve history", Object: "git"},
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/team-eng", Day: day, N: 5, Who: entry.WhoSelf, Role: "user", Quote: "never force push release"},
		},
	}
	hotAbstract := &entry.Entry{
		ID: "e-abs-hot", Facet: entry.Interaction, Grain: entry.Abstract, Type: "correction",
		Text: "Keep shared git history linear and safe", Status: entry.Stable, Origin: entry.Behavior,
		Domain: entry.Work, First: "2026-09-01", Last: day, Count: 3, Members: []string{"e-class-hot", "e-leaf-cold"},
		Impact: entry.Impact{Moment: "use_object", Action: "keep linear history", Object: "git"},
	}

	// 2. Focus person (hot class with cold folded member) + long-tail person (all entries cold via person_index).
	st.S.Contacts["person:p-focus"] = &entry.Contact{
		Person: "person:p-focus", Name: "Vortex Dumley", PortraitTier: entry.PortraitTierFocus,
		Ties: map[string]int{"dm": 30}, Score: 90, First: "2026-09-01", Last: day,
	}
	st.S.Contacts["person:p-tail"] = &entry.Contact{
		Person: "person:p-tail", Name: "Photon Nebula",
		Ties: map[string]int{"group": 1}, Score: 3, First: "2026-09-01", Last: "2026-09-02",
	}
	// Add 26 extra higher-scoring contacts so p-tail is strictly outside the FocusRoster(25).
	for i := 0; i < 26; i++ {
		pid := "person:p-top-" + string(rune('a'+i))
		st.S.Contacts[pid] = &entry.Contact{
			Person: pid, Name: "Contact " + string(rune('A'+i)),
			Ties: map[string]int{"dm": 20}, Score: 60 - i, First: "2026-09-01", Last: day,
		}
	}
	focusMember := &entry.Entry{
		ID: "pf-act-1", Facet: entry.People, Grain: entry.Action, Person: "person:p-focus",
		Part: entry.PartFact, Text: "Leads backend deployments", Status: entry.Dormant, Origin: entry.Behavior,
		Parent: "pf-cls-1", First: "2026-09-01", Last: "2026-09-05", Count: 2,
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/eng", Day: "2026-09-05", N: 1, Who: "person:p-focus", Quote: "I handle backend deployments"}},
	}
	focusClass := &entry.Entry{
		ID: "pf-cls-1", Facet: entry.People, Grain: entry.Class, Person: "person:p-focus",
		Part: entry.PartFact, Text: "Leads backend deployment pipeline", Status: entry.Stable, Origin: entry.Behavior,
		Members: []string{"pf-act-1"}, First: "2026-09-01", Last: day, Count: 2,
	}
	tailMember := &entry.Entry{
		ID: "pt-act-1", Facet: entry.People, Grain: entry.Action, Person: "person:p-tail",
		Part: entry.PartFact, Text: "Reviews quarterly vendor invoices", Status: entry.Dormant, Origin: entry.Behavior,
		Parent: "pt-cls-1", First: "2026-09-01", Last: "2026-09-02", Count: 1,
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/ops", Day: "2026-09-02", N: 3, Who: "person:p-tail", Quote: "Send vendor invoices to me"}},
	}
	tailClass := &entry.Entry{
		ID: "pt-cls-1", Facet: entry.People, Grain: entry.Class, Person: "person:p-tail",
		Part: entry.PartFact, Text: "Handles quarterly vendor invoice reviews", Status: entry.Dormant, Origin: entry.Behavior,
		Members: []string{"pt-act-1"}, First: "2026-09-01", Last: "2026-09-02", Count: 1,
	}

	for _, e := range []*entry.Entry{coldLeaf, hotClass, hotAbstract, focusMember, focusClass, tailMember, tailClass} {
		st.S.Entries[e.ID] = e
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()

	// Seed sidecars (ledger + overview + portrait).
	ls := &ledger.State{
		Version: ledger.StateVersion,
		Rules: map[string]*ledger.LedgerRule{
			"lr-1": {
				ID: "lr-1", Kind: ledger.KindRule, Text: "Never force-push shared release branches",
				Scope: "global", Status: ledger.StatusActive, Origin: ledger.OriginExtracted,
				EvidenceIDs: []string{"e-abs-hot"}, FirstSeen: "2026-09-01", LastEvidenceAt: day,
				DistinctDays: []string{"2026-09-01", "2026-09-10", day},
			},
		},
	}
	mustWriteJSON(t, filepath.Join(dir, "ledger-state.json"), ls)

	ov := &overview.State{
		Patterns: map[string]*overview.Pattern{
			"ov-1": {
				ID: "ov-1", Facet: string(entry.Interaction), Kind: overview.KindContract, Lifecycle: overview.Core,
				Text: "Never force-push shared release branches", EvidenceIDs: []string{"e-class-hot"},
				CoveredIDs: []string{"e-class-hot"},
			},
		},
	}
	mustWriteJSON(t, filepath.Join(dir, "overview-state.json"), ov)

	stFull, err := store.Load(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	ptBuilt := portrait.Build(stFull, portrait.BuildOptions{Now: time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC), Lang: "zh-Hans", DataThrough: day})
	mustWriteJSON(t, filepath.Join(dir, "portrait.json"), ptBuilt)

	for _, mode := range []string{"shadow", "active"} {
		preExits, err := tierColdExits(dir, mode)
		if err != nil {
			t.Fatalf("pre exits (%s): %v", mode, err)
		}
		s2, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		s2.SetColdKeep(tierColdKeep(dir))
		s2.Lock()
		if err := s2.Retier(day); err != nil {
			s2.Unlock()
			t.Fatal(err)
		}
		// Verify expected cold moves happened (MemberSummary cut + people boundary).
		for _, coldID := range []string{"e-leaf-cold", "pf-act-1", "pt-act-1", "pt-cls-1"} {
			if s2.S.Entries[coldID] != nil {
				s2.Unlock()
				t.Fatalf("mode %s: expected %s to move to cold tier", mode, coldID)
			}
		}
		s2.Unlock()

		postExits, err := tierColdExits(dir, mode)
		if err != nil {
			t.Fatalf("post exits (%s): %v", mode, err)
		}
		if len(preExits) != len(postExits) || len(postExits) < 12 {
			t.Fatalf("mode %s exit count pre=%d post=%d (want >=12 incl longtail_person_cards)", mode, len(preExits), len(postExits))
		}
		for k, want := range preExits {
			if got := postExits[k]; got != want {
				t.Fatalf("mode %s exit %s mismatch:\n got %s\nwant %s", mode, k, got, want)
			}
		}
		// Rehydrate back to single-file before testing next mode.
		s3, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		s3.Lock()
		if err := s3.Rehydrate(); err != nil {
			s3.Unlock()
			t.Fatal(err)
		}
		s3.Unlock()
	}
}

func TestWarmMemoryPoolAndLedgerConcurrencyRaceFree(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Lock()
	st.S.ActiveDays = []string{"2026-11-29", "2026-11-30"}
	st.S.Entries["e-1"] = &entry.Entry{
		ID: "e-1", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Stable,
		Text: "Run CI tests before merge", Origin: entry.Behavior, First: "2026-11-29", Last: "2026-11-30", Count: 2,
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/eng", Day: "2026-11-30", N: 1, Who: entry.WhoSelf, Quote: "run tests before merge"}},
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()

	mustWriteJSON(t, filepath.Join(dir, "ledger-state.json"), &ledger.State{
		Version: ledger.StateVersion,
		Rules: map[string]*ledger.LedgerRule{
			"lr-1": {ID: "lr-1", Kind: ledger.KindRule, Text: "Run CI tests before merge", Scope: "global", Status: ledger.StatusActive},
		},
	})

	cfg := curate.Defaults()
	cfg.ResidentBytes = 16384
	a := newApp()
	a.dataDir = dir
	a.asOfDay = "2026-11-30"
	a.c = &curate.Curator{St: st, Cfg: cfg, Loc: time.UTC, Live: &curate.Live{}}
	st.Lock()
	a.c.Publish()
	st.Unlock()
	defer a.Close()

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				switch (id + j) % 4 {
				case 0:
					_ = a.ensureLedger()
				case 1:
					_ = a.ledgerSnapshot()
				case 2:
					a.warmMemoryPoolAsync()
				case 3:
					_, _, _ = a.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 10, ResidentBytes: 4096})
					_, _, _ = a.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 10, ResidentBytes: 16384})
				}
			}
		}(i)
	}
	wg.Wait()
	memsrc.ClearPagePoolCache()
	if _, err := os.Stat(filepath.Join(dir, "state.json")); err != nil {
		t.Fatal(err)
	}
}
