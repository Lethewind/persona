package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func seedV5ShardingSyntheticState(st *Store) {
	st.S.Installed = "2026-01-15T00:00:00Z"
	st.S.ActiveDays = []string{"2026-12-01", "2026-12-05", "2026-12-10"}
	st.S.Exits = &entry.Exits{
		Projects: entry.SealKBProjects([]entry.KBProject{
			{ID: "proj-orchard", Name: "Orchard", Aliases: []string{"orch", "orchard-app"}, Dirs: []string{"/workspace/orchard"}},
			{ID: "proj-harbor", Name: "Harbor", Aliases: []string{"harbor-cli"}, Dirs: []string{"/workspace/harbor"}},
		}),
	}
	st.S.Entries = map[string]*entry.Entry{
		"ent-alpha": {
			ID:                 "ent-alpha",
			Facet:              entry.Workflow,
			Grain:              entry.Class,
			Status:             entry.Stable,
			Text:               "Prefer small reviewable patches in Orchard",
			First:              "2026-12-01",
			Last:               "2026-12-10",
			Updated:            "2026-12-10T09:00:00Z",
			Count:              4,
			Sessions:           2,
			ActiveDays:         []string{"2026-12-01", "2026-12-05", "2026-12-10"},
			Kinds:              []string{entry.SrcChat, entry.SrcAgent},
			ObservedUserWeeks:  []string{"2026-W49"},
			ObservedSceneTypes: []string{"assistant_chat", "agent_workflow"},
			Impact:             entry.Impact{Moment: "before_patch", Action: "Split large diffs into focused commits", Object: "Orchard"},
			Pitfall:            "Bundling unrelated refactors hides regressions",
			Fix:                "Keep mechanical renames in their own commit",
			Qual:               "mostly during release weeks",
			Origin:             entry.Seed,
			Seed: &entry.SeedInfo{
				Source:    "import-archive",
				ID:        "seed-001",
				Kind:      "rule",
				Category:  "workflow",
				Confirmed: "2026-12-01",
				Hard:      true,
				Text:      "Original verbose seed text preserved for write paths",
			},
			Leverage: &entry.Leverage{
				Principle: "Focused changes lower review latency",
				Reach:     "cross_project",
				Horizon:   "long",
				Dimension: "work_method",
				Hint:      "Synthetic leverage hint kept on disk",
			},
			Export: &entry.ExportText{
				Text:  "Keep Orchard patches small and focused.",
				Basis: "basis-alpha-v1",
				At:    "2026-12-10T08:30:00Z",
			},
			Members: []string{"ent-cold-member-1"},
			MemberSummary: &entry.MemberSummary{
				Resolved:          1,
				ColdClaimsVersion: entry.ColdClaimsSummaryVersion,
				ColdClaims: []entry.ColdClaimMember{
					{
						ID:    "ent-cold-member-1",
						RefID: "ent-cold-member-1",
					},
				},
				DeadMembers:     []string{"ent-dead-001"},
				GrandLineageIDs: []string{"ent-grand-001"},
				Overview: &entry.MemberOverviewSummary{
					Projects:         []entry.MemberDayTag{{Name: "Orchard", MinDay: "2026-12-01"}},
					People:           []entry.MemberDayTag{{Name: "person:alex", MinDay: "2026-12-02"}},
					CorrDays:         []string{"2026-12-05"},
					CueDays:          []string{"2026-12-05"},
					CorrRefs:         []string{"chat/room-1@2026-12-05"},
					HasUserConfirmed: true,
				},
				People: &entry.MemberPeopleSummary{
					Lines:            2,
					Reported:         1,
					ReportedBy:       []string{"Alex"},
					FallbackSpeakers: []string{"Alex"},
				},
				Ledger: &entry.MemberLedgerSummary{
					Hydrate: &entry.MemberLedgerHydrate{
						Days:       []string{"2026-12-01"},
						Weeks:      []string{"2026-W49"},
						Scenes:     []string{"chat"},
						Workspaces: []string{"/workspace/orchard"},
					},
				},
				PortraitQuotes: []entry.MemberPortraitQuote{
					{Quote: "Keep commits small.", Ref: "chat/room-1", Day: "2026-12-01", Source: "S1", Tier: 1, Depth: 1},
				},
			},
			Evidence: []entry.Evidence{
				{Source: "S1", Ref: "chat/room-1", Day: "2026-12-01", N: 1, Role: "user", Who: entry.WhoSelf, Quote: "Keep Orchard commits small and easy to review."},
				{Source: "S2", Ref: "agents/host-a/sess-1", Day: "2026-12-10", N: 2, Role: "user", Who: entry.WhoSelf, Quote: "Split the refactor from the bug fix."},
			},
		},
		"ent-beta": {
			ID:                 "ent-beta",
			Facet:              entry.Tools,
			Grain:              entry.Action,
			Status:             entry.Stable,
			Text:               "Run static analysis before opening a pull request",
			First:              "2026-12-02",
			Last:               "2026-12-09",
			Updated:            "2026-12-09T11:00:00Z",
			Count:              3,
			ActiveDays:         []string{"2026-12-02", "2026-12-09"},
			ObservedUserWeeks:  []string{"2026-W49"},
			ObservedSceneTypes: []string{"agent_workflow"},
			Impact:             entry.Impact{Moment: "before_pr", Action: "Run vet and race tests first", Object: "Harbor"},
			Pitfall:            "Skipping race detector misses goroutine leaks",
			Fix:                "Execute -race pass before review",
			Evidence: []entry.Evidence{
				{Source: "S2", Ref: "agents/host-a/sess-2", Day: "2026-12-02", N: 1, Role: "user", Who: entry.WhoSelf, Quote: "Always run the race detector before review."},
			},
		},
		"ent-gamma": {
			ID:      "ent-gamma",
			Facet:   entry.Persona,
			Grain:   entry.Action,
			Status:  entry.Candidate,
			Text:    "Prefer concise status updates",
			First:   "2026-12-03",
			Last:    "2026-12-03",
			Updated: "2026-12-03T10:00:00Z",
			Count:   1,
			Evidence: []entry.Evidence{
				{Source: "S1", Ref: "chat/room-2", Day: "2026-12-03", N: 1, Role: "user", Who: entry.WhoSelf, Quote: "Keep status updates short."},
			},
		},
	}
	st.S.Corrections = []entry.Correction{
		{ID: "corr-001", Entry: "ent-alpha", Quote: "keep commits focused", Day: "2026-12-05", At: "2026-12-05T10:00:00Z", Source: "S1", Ref: "chat/room-1"},
	}
	st.S.Rejections = []Rejection{
		{Key: "rej-001", Class: Fact, Code: "duplicate", Day: "2026-12-10", Claim: "Synthetic rejected line"},
	}
	st.S.Runs = []*Run{
		{ID: "daily-2026-12-10", Kind: "daily", Period: "2026-12-10", Started: "2026-12-10T01:00:00Z", Finished: "2026-12-10T01:02:00Z", Report: "# Daily\nSynthetic report body\n"},
	}
	st.S.Digests["chat/room-1@2026-12-10"] = &Digest{
		Key: "chat/room-1@2026-12-10", Chat: "chat/room-1", Day: "2026-12-10",
		Points: []Point{{Text: "Synthetic digest point"}},
	}
	st.S.Proposals = []*Proposal{
		{ID: "prop-001", Kind: "graph_merge", Target: "projects/orchard.md", Status: "pending", Title: "Synthetic proposal", Created: "2026-12-10"},
	}
	st.S.Usage = []*Usage{{Day: "2026-12-10", Step: "daily", In: 100, Out: 50, Calls: 1}}
	st.S.Funnel["2026-12-10"] = Funnel{Admitted: 2, Chats: map[string]int{"digest": 2}, Tokens: map[string]int{"daily": 150}}
	st.S.Samples["2026-W50"] = []string{"I-0001"}
	st.S.Readings = []entry.Reading{{Code: "R1", Period: "2026-W50", Value: 0.9, Note: "Synthetic reading"}}
	st.S.SpeakerChecks = []entry.SpeakerCheck{{Source: "chat", Ref: "chat/room-1", Day: "2026-12-10", N: 1, Name: "Alex", Quote: "Synthetic speaker check"}}
	st.S.Contacts = map[string]*entry.Contact{
		"person:alex": {Person: "person:alex", Name: "Alex", Last: "2026-12-10"},
	}
}

func mustSplitFP(t *testing.T, st *State, now time.Time) *SplitFingerprint {
	t.Helper()
	fp, err := ComputeSplitFingerprint(st, now, nil)
	if err != nil {
		t.Fatalf("ComputeSplitFingerprint: %v", err)
	}
	return fp
}

func TestV5EntrySharding_IncrementalAppendCompactAndTornTail(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Now = func() time.Time { return now }
	st.Lock()
	seedV5ShardingSyntheticState(st)
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	baseline := mustSplitFP(t, st.S, now)
	rep, err := st.MigrateToSplit(SplitMigrateOptions{})
	st.Unlock()
	if err != nil {
		t.Fatalf("MigrateToSplit: %v", err)
	}
	if !rep.Migrated || rep.Fingerprint == nil || baseline.Diff(rep.Fingerprint) != "" {
		t.Fatalf("migration mismatch: rep=%+v diff=%s", rep, baseline.Diff(rep.Fingerprint))
	}

	// Verify v5 state.json omits inline entries and records min_reader_version=5.
	top := splitTopLevel(t, dir)
	if got := string(top["min_reader_version"]); got != "5" {
		t.Fatalf("state.json min_reader_version = %s, want 5", got)
	}
	if _, hasEntries := top["entries"]; hasEntries {
		t.Fatalf("v5 state.json unexpectedly contains inline entries")
	}

	man, err := ReadSplitManifest(dir)
	if err != nil || man == nil {
		t.Fatalf("ReadSplitManifest: %v", err)
	}
	if man.MinReaderVersion != SplitReaderVersion || man.HotEntries.Gen != 1 || man.MemberSummaries.Gen != 1 {
		t.Fatalf("unexpected v5 manifest refs: %+v", man)
	}
	hotPath1 := hotEntriesGenPath(dir, 1)
	msPath1 := memberSummaryGenPath(dir, 1)
	for _, p := range []string{hotPath1, hotEntriesIdxPath(dir, 1), msPath1, memberSummaryIdxPath(dir, 1)} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("expected v5 artifact %s: %v", p, err)
		}
	}

	// Verify EKIX direct point lookup on both sidecars.
	if got, ok, err := st.S.hotSidecar.lookup("ent-alpha"); err != nil || !ok || got == nil || got.Impact.Action != "Split large diffs into focused commits" {
		t.Fatalf("hotSidecar.lookup(ent-alpha) failed: got=%+v ok=%v err=%v", got, ok, err)
	}
	if got, ok, err := st.S.hotSidecar.lookup("ent-missing"); err != nil || ok || got != nil {
		t.Fatalf("hotSidecar.lookup(ent-missing) = (%+v, %v, %v), want nil/false/nil", got, ok, err)
	}
	if got, ok, err := st.S.msSidecar.lookup("ent-alpha"); err != nil || !ok || got == nil || got.Overview == nil || len(got.ColdClaims) != 1 {
		t.Fatalf("msSidecar.lookup(ent-alpha) failed: got=%+v ok=%v err=%v", got, ok, err)
	}

	// Incremental Save: modify 1 entry, add 1 entry, delete 1 entry -> append-only on gen 1.
	sizeBefore := man.HotEntries.Bytes
	st.Lock()
	mut := st.MutateEntry("ent-beta")
	mut.Text = "Run static analysis and race tests before review"
	st.PutNewEntry(&entry.Entry{
		ID:      "ent-delta",
		Facet:   entry.Tools,
		Grain:   entry.Action,
		Status:  entry.Stable,
		Text:    "Verify formatting before push",
		First:   "2026-12-10",
		Last:    "2026-12-10",
		Updated: "2026-12-10T12:05:00Z",
		Count:   1,
	})
	delete(st.S.Entries, "ent-gamma")
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatalf("incremental Save: %v", err)
	}
	st.Unlock()

	man2, err := ReadSplitManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	if man2.HotEntries.Gen != 1 || man2.HotEntries.Bytes <= sizeBefore {
		t.Fatalf("expected append-only gen 1 growth: before=%d after=%+v", sizeBefore, man2.HotEntries)
	}
	if got, ok, err := st.S.hotSidecar.lookup("ent-gamma"); err != nil || ok || got != nil {
		t.Fatalf("deleted entry still returned by hotSidecar.lookup: got=%+v ok=%v err=%v", got, ok, err)
	}
	if got, ok, err := st.S.hotSidecar.lookup("ent-delta"); err != nil || !ok || got == nil || got.Text != "Verify formatting before push" {
		t.Fatalf("added entry not found via hotSidecar.lookup: got=%+v ok=%v err=%v", got, ok, err)
	}

	// Force compaction across multiple saves until gen advances to 2 and stale gen 1 is removed.
	prevMinGarbage := entryCompactMinGarbage
	entryCompactMinGarbage = 4
	defer func() { entryCompactMinGarbage = prevMinGarbage }()
	for i := 0; i < 8; i++ {
		st.Lock()
		m := st.MutateEntry("ent-beta")
		m.Text = "Run static analysis iteration " + string(rune('a'+i))
		m.Pitfall = strings.Repeat("pitfall-padding-", 16)
		if err := st.Save(); err != nil {
			st.Unlock()
			t.Fatalf("compaction loop save %d: %v", i, err)
		}
		st.Unlock()
	}
	manComp, err := ReadSplitManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	if manComp.HotEntries.Gen < 2 {
		t.Fatalf("expected hot-entries compaction to advance generation >=2, got gen=%d", manComp.HotEntries.Gen)
	}
	if _, err := os.Stat(hotPath1); !os.IsNotExist(err) {
		t.Fatalf("stale hot-entries gen-1 was not removed after compaction")
	}
	if _, err := os.Stat(hotEntriesIdxPath(dir, 1)); !os.IsNotExist(err) {
		t.Fatalf("stale hot-entries gen-1 .idx was not removed after compaction")
	}
	fpExpected := mustSplitFP(t, st.S, now)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	// Append torn trailing bytes to both hot-entries and member-summary JSONL beyond committedBytes.
	for _, p := range []string{
		hotEntriesGenPath(dir, manComp.HotEntries.Gen),
		memberSummaryGenPath(dir, manComp.MemberSummaries.Gen),
	} {
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(`{"id":"torn-partial","entry":{"id":"broken`); err != nil {
			f.Close()
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}

	// Reopening (both full non-lazy and lazy serve mode) must ignore the torn tail beyond committedBytes.
	fullRe, err := Open(dir)
	if err != nil {
		t.Fatalf("Open full with torn tail: %v", err)
	}
	if d := fpExpected.Diff(mustSplitFP(t, fullRe.S, now)); d != "" {
		_ = fullRe.Close()
		t.Fatalf("full fingerprint after torn-tail recovery differs: %s", d)
	}
	_ = fullRe.Close()

	re, err := OpenWithOptions(dir, OpenOptions{
		LazyEvidence:      true,
		LazyLedgers:       true,
		LazyMemberSummary: true,
		SlimServeEntries:  true,
	})
	if err != nil {
		t.Fatalf("OpenWithOptions with torn tail: %v", err)
	}
	defer re.Close()
	if got := len(re.S.Entries); got != fpExpected.Entries {
		t.Fatalf("lazy entries after torn-tail recovery = %d, want %d", got, fpExpected.Entries)
	}
	// A subsequent Save heals the torn tail via compaction.
	re.Lock()
	m := re.MutateEntry("ent-delta")
	m.Count++
	if err := re.Save(); err != nil {
		re.Unlock()
		t.Fatalf("Save after torn-tail recovery: %v", err)
	}
	re.Unlock()
	if _, err := verifySplitStateStreaming(dir, filepath.Join(dir, "state.json"), now); err != nil {
		t.Fatalf("verifySplitStateStreaming after torn-tail heal: %v", err)
	}
}

func TestV5EntrySharding_VersionMismatchAndFutureRejection(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	makeV5Dir := func(t *testing.T) string {
		t.Helper()
		dir := t.TempDir()
		st, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		st.Now = func() time.Time { return now }
		st.Lock()
		seedV5ShardingSyntheticState(st)
		if err := st.Save(); err != nil {
			st.Unlock()
			t.Fatal(err)
		}
		if _, err := st.MigrateToSplit(SplitMigrateOptions{}); err != nil {
			st.Unlock()
			t.Fatal(err)
		}
		st.Unlock()
		_ = st.Close()
		return dir
	}

	pairs := []struct {
		name    string
		coreVer int
		manVer  int
		baseVer int // 3, 4, or 5
	}{
		{"core3_man4", 3, 4, 3},
		{"core3_man5", 3, 5, 3},
		{"core4_man3", 4, 3, 4},
		{"core4_man5", 4, 5, 4},
		{"core5_man3", 5, 3, 5},
		{"core5_man4", 5, 4, 5},
		{"future_v6", SplitReaderVersion + 1, SplitReaderVersion + 1, 5},
	}

	for _, tc := range pairs {
		t.Run(tc.name, func(t *testing.T) {
			dir := makeV5Dir(t)
			if tc.baseVer != 5 {
				if _, err := RehydrateSplitWithOptions(dir, SplitRehydrateOptions{TargetVersion: tc.baseVer}); err != nil {
					t.Fatalf("rehydrate base v%d: %v", tc.baseVer, err)
				}
			}
			// Patch state.json min_reader_version.
			rawCore, err := os.ReadFile(filepath.Join(dir, "state.json"))
			if err != nil {
				t.Fatal(err)
			}
			var coreObj map[string]any
			if err := json.Unmarshal(rawCore, &coreObj); err != nil {
				t.Fatal(err)
			}
			coreObj["min_reader_version"] = float64(tc.coreVer)
			patchedCore, _ := json.Marshal(coreObj)
			if err := writeAtomic(filepath.Join(dir, "state.json"), patchedCore); err != nil {
				t.Fatal(err)
			}
			// Patch split-manifest.json min_reader_version.
			rawMan, err := os.ReadFile(filepath.Join(dir, SplitManifestName))
			if err != nil {
				t.Fatal(err)
			}
			var manObj map[string]any
			if err := json.Unmarshal(rawMan, &manObj); err != nil {
				t.Fatal(err)
			}
			manObj["min_reader_version"] = float64(tc.manVer)
			patchedMan, _ := json.Marshal(manObj)
			if err := writeAtomic(filepath.Join(dir, SplitManifestName), patchedMan); err != nil {
				t.Fatal(err)
			}

			if _, err := OpenWithOptions(dir, OpenOptions{LazyEvidence: true, LazyLedgers: true}); err == nil {
				t.Fatalf("OpenWithOptions unexpectedly succeeded for %s", tc.name)
			}
			if _, err := verifySplitStateStreaming(dir, filepath.Join(dir, "state.json"), now); err == nil {
				t.Fatalf("verifySplitStateStreaming unexpectedly succeeded for %s", tc.name)
			}
		})
	}

	// A v5 core that illegally embeds inline "entries" must be rejected.
	t.Run("v5_inline_entries_rejected", func(t *testing.T) {
		dir := makeV5Dir(t)
		rawCore, err := os.ReadFile(filepath.Join(dir, "state.json"))
		if err != nil {
			t.Fatal(err)
		}
		var coreObj map[string]any
		if err := json.Unmarshal(rawCore, &coreObj); err != nil {
			t.Fatal(err)
		}
		coreObj["entries"] = map[string]any{"ent-rogue": map[string]any{"id": "ent-rogue", "text": "rogue"}}
		patchedCore, _ := json.Marshal(coreObj)
		if err := writeAtomic(filepath.Join(dir, "state.json"), patchedCore); err != nil {
			t.Fatal(err)
		}
		if _, err := OpenWithOptions(dir, OpenOptions{}); err == nil {
			t.Fatalf("OpenWithOptions unexpectedly accepted v5 core with inline entries")
		}
		if _, err := verifySplitStateStreaming(dir, filepath.Join(dir, "state.json"), now); err == nil {
			t.Fatalf("verifySplitStateStreaming unexpectedly accepted v5 core with inline entries")
		}
	})
}

func TestV5EntrySharding_UpgradeFromV3V4AndAbortCleanup(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	for _, startVer := range []int{SplitV3ReaderVersion, SplitV4ReaderVersion} {
		t.Run("upgrade_from_v"+string(rune('0'+startVer)), func(t *testing.T) {
			dir := t.TempDir()
			st, err := Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			st.Now = func() time.Time { return now }
			st.Lock()
			seedV5ShardingSyntheticState(st)
			if err := st.Save(); err != nil {
				st.Unlock()
				t.Fatal(err)
			}
			baseline := mustSplitFP(t, st.S, now)
			if _, err := st.MigrateToSplit(SplitMigrateOptions{}); err != nil {
				st.Unlock()
				t.Fatal(err)
			}
			st.Unlock()
			_ = st.Close()

			// Downgrade to startVer (v3 or v4).
			if _, err := RehydrateSplitWithOptions(dir, SplitRehydrateOptions{TargetVersion: startVer}); err != nil {
				t.Fatalf("rehydrate to v%d: %v", startVer, err)
			}

			// Open in serve mode and verify SplitNeedsUpgrade is true.
			re, err := OpenWithOptions(dir, OpenOptions{
				LazyEvidence:      true,
				LazyLedgers:       true,
				LazyMemberSummary: true,
				SlimServeEntries:  true,
			})
			if err != nil {
				t.Fatalf("OpenWithOptions v%d: %v", startVer, err)
			}
			re.Now = func() time.Time { return now }
			if got := re.SplitReaderVersionOnDisk(); got != startVer {
				t.Fatalf("SplitReaderVersionOnDisk = %d, want %d", got, startVer)
			}
			if !re.SplitNeedsUpgrade() {
				t.Fatalf("SplitNeedsUpgrade = false for v%d, want true", startVer)
			}

			// Simulate cancellation mid-upgrade via BeforeSwapHook.
			cancelErr := errors.New("synthetic cancel before swap")
			re.Lock()
			_, err = re.MigrateToSplit(SplitMigrateOptions{
				BeforeSwapHook: func() error { return cancelErr },
			})
			re.Unlock()
			if !errors.Is(err, cancelErr) {
				t.Fatalf("expected cancelErr, got %v", err)
			}
			// Pending artifacts must be cleaned up and live v3/v4 must remain intact.
			for _, p := range []string{
				filepath.Join(dir, splitPendingStateName),
				filepath.Join(dir, splitPendingManifestName),
				filepath.Join(dir, EntriesDirName),
			} {
				if _, err := os.Stat(p); !os.IsNotExist(err) {
					t.Fatalf("uncommitted upgrade artifact %s was not cleaned up", p)
				}
			}
			if got := re.SplitReaderVersionOnDisk(); got != startVer {
				t.Fatalf("aborted upgrade altered version to %d, want %d", got, startVer)
			}
			if _, err := verifySplitStateStreaming(dir, filepath.Join(dir, "state.json"), now); err != nil {
				t.Fatalf("live v%d corrupted after aborted upgrade: %v", startVer, err)
			}

			// Pre-cancelled context must also abort cleanly before writing.
			cctx, cancel := context.WithCancel(context.Background())
			cancel()
			re.Lock()
			_, err = re.MigrateToSplit(SplitMigrateOptions{Context: cctx})
			re.Unlock()
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("expected context.Canceled, got %v", err)
			}

			// Now complete the upgrade v3/v4 -> v5 cleanly.
			re.Lock()
			rep, err := re.MigrateToSplit(SplitMigrateOptions{})
			re.Unlock()
			if err != nil {
				t.Fatalf("upgrade v%d -> v5 failed: %v", startVer, err)
			}
			if !rep.Migrated || baseline.Diff(rep.Fingerprint) != "" {
				t.Fatalf("upgrade v%d -> v5 fingerprint diff: %s", startVer, baseline.Diff(rep.Fingerprint))
			}
			if got := re.SplitReaderVersionOnDisk(); got != SplitReaderVersion {
				t.Fatalf("SplitReaderVersionOnDisk after upgrade = %d, want %d", got, SplitReaderVersion)
			}
			if re.SplitNeedsUpgrade() {
				t.Fatalf("SplitNeedsUpgrade still true after v5 upgrade")
			}
			// After v5 upgrade in serve mode, lazy MemberSummary and cold-field dehydration must be active.
			re.Lock()
			alpha := re.S.Entries["ent-alpha"]
			re.Unlock()
			if alpha == nil || alpha.MemberSummary != nil || alpha.ActiveDays != nil || alpha.Impact.Action != "" {
				t.Fatalf("expected serve-mode dehydration after v%d->v5 upgrade: ms=%v days=%v action=%q",
					startVer, alpha.MemberSummary != nil, alpha.ActiveDays, alpha.Impact.Action)
			}
			_ = re.Close()
		})
	}
}

func TestV5EntrySharding_RehydrateRoundTripTargets234(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Now = func() time.Time { return now }
	st.Lock()
	seedV5ShardingSyntheticState(st)
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	baseline := mustSplitFP(t, st.S, now)
	if _, err := st.MigrateToSplit(SplitMigrateOptions{}); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()
	_ = st.Close()

	// Invalid target versions must fail without modifying disk.
	for _, bad := range []int{1, 5, 99} {
		if _, err := RehydrateSplitWithOptions(dir, SplitRehydrateOptions{TargetVersion: bad}); err == nil {
			t.Fatalf("expected error for invalid target version %d", bad)
		}
	}

	// Dry-run for targets 2, 3, 4 must not alter layout.
	for _, target := range []int{CurrentReaderVersion, SplitV3ReaderVersion, SplitV4ReaderVersion} {
		rep, err := RehydrateSplitWithOptions(dir, SplitRehydrateOptions{DryRun: true, TargetVersion: target})
		if err != nil || !rep.DryRun || !rep.Split || rep.Rehydrated {
			t.Fatalf("dry-run target=%d unexpected: rep=%+v err=%v", target, rep, err)
		}
	}
	if man, err := ReadSplitManifest(dir); err != nil || man == nil || man.MinReaderVersion != SplitReaderVersion {
		t.Fatalf("dry-run altered manifest: %+v err=%v", man, err)
	}

	// Round-trip v5 -> v4 -> v5.
	rep4, err := RehydrateSplitWithOptions(dir, SplitRehydrateOptions{TargetVersion: SplitV4ReaderVersion})
	if err != nil || !rep4.Rehydrated || rep4.MinReaderVersion != SplitV4ReaderVersion || baseline.Diff(rep4.After) != "" {
		t.Fatalf("rehydrate to v4 failed: rep=%+v err=%v diff=%s", rep4, err, baseline.Diff(rep4.After))
	}
	if _, err := os.Stat(filepath.Join(dir, EntriesDirName)); !os.IsNotExist(err) {
		t.Fatalf("entries/ directory still exists after v4 rehydrate")
	}
	if _, err := verifySplitStateStreaming(dir, filepath.Join(dir, "state.json"), now); err != nil {
		t.Fatalf("verify v4 rehydrate: %v", err)
	}
	re4, err := Open(dir)
	if err != nil {
		t.Fatalf("Open v4: %v", err)
	}
	re4.Now = func() time.Time { return now }
	if d := baseline.Diff(mustSplitFP(t, re4.S, now)); d != "" {
		t.Fatalf("v4 fingerprint diff: %s", d)
	}
	re4.Lock()
	if _, err := re4.MigrateToSplit(SplitMigrateOptions{}); err != nil {
		re4.Unlock()
		t.Fatalf("re-upgrade v4->v5: %v", err)
	}
	re4.Unlock()
	_ = re4.Close()

	// Round-trip v5 -> v3 -> v5.
	rep3, err := RehydrateSplitWithOptions(dir, SplitRehydrateOptions{TargetVersion: SplitV3ReaderVersion})
	if err != nil || !rep3.Rehydrated || rep3.MinReaderVersion != SplitV3ReaderVersion || baseline.Diff(rep3.After) != "" {
		t.Fatalf("rehydrate to v3 failed: rep=%+v err=%v diff=%s", rep3, err, baseline.Diff(rep3.After))
	}
	for _, rel := range []string{LedgerRejectionsFile, LedgerProposalsFile, LedgerDigestsFile, LedgerTelemetryFile} {
		if _, err := os.Stat(splitPath(dir, rel)); !os.IsNotExist(err) {
			t.Fatalf("v4 ledger %s still present after v3 rehydrate", rel)
		}
	}
	if _, err := verifySplitStateStreaming(dir, filepath.Join(dir, "state.json"), now); err != nil {
		t.Fatalf("verify v3 rehydrate: %v", err)
	}
	re3, err := Open(dir)
	if err != nil {
		t.Fatalf("Open v3: %v", err)
	}
	re3.Now = func() time.Time { return now }
	if d := baseline.Diff(mustSplitFP(t, re3.S, now)); d != "" {
		t.Fatalf("v3 fingerprint diff: %s", d)
	}
	re3.Lock()
	if _, err := re3.MigrateToSplit(SplitMigrateOptions{}); err != nil {
		re3.Unlock()
		t.Fatalf("re-upgrade v3->v5: %v", err)
	}
	re3.Unlock()
	_ = re3.Close()

	// Round-trip v5 -> v2 (single state.json) and verify deep field fidelity on every entry.
	rep2, err := RehydrateSplitWithOptions(dir, SplitRehydrateOptions{TargetVersion: CurrentReaderVersion})
	if err != nil || !rep2.Rehydrated || baseline.Diff(rep2.After) != "" {
		t.Fatalf("rehydrate to v2 failed: rep=%+v err=%v diff=%s", rep2, err, baseline.Diff(rep2.After))
	}
	for _, p := range []string{SplitManifestName, LedgerDirName, EvidenceDirName, EntriesDirName} {
		if _, err := os.Stat(filepath.Join(dir, p)); !os.IsNotExist(err) {
			t.Fatalf("split artifact %s still present after v2 rehydrate", p)
		}
	}
	re2, err := Open(dir)
	if err != nil {
		t.Fatalf("Open v2: %v", err)
	}
	defer re2.Close()
	if re2.SplitActive() {
		t.Fatalf("rehydrated v2 store still reports SplitActive")
	}
	if d := baseline.Diff(mustSplitFP(t, re2.S, now)); d != "" {
		t.Fatalf("v2 fingerprint diff: %s", d)
	}
	a := re2.S.Entries["ent-alpha"]
	if a == nil || a.MemberSummary == nil || a.MemberSummary.Overview == nil || len(a.MemberSummary.ColdClaims) != 1 ||
		len(a.ActiveDays) != 3 || len(a.ObservedUserWeeks) != 1 || len(a.ObservedSceneTypes) != 2 ||
		a.Impact.Action != "Split large diffs into focused commits" ||
		a.Pitfall != "Bundling unrelated refactors hides regressions" ||
		a.Fix != "Keep mechanical renames in their own commit" ||
		a.Qual != "mostly during release weeks" ||
		a.Seed == nil || a.Seed.Text != "Original verbose seed text preserved for write paths" ||
		a.Leverage == nil || a.Leverage.Hint != "Synthetic leverage hint kept on disk" ||
		a.Export == nil || a.Export.Basis != "basis-alpha-v1" || a.Export.At != "2026-12-10T08:30:00Z" ||
		len(a.Evidence) != 2 {
		t.Fatalf("v2 rehydrated ent-alpha lost fields: %+v", a)
	}
}

func TestV5ServeLazy_MemberSummaryAndColdFieldsZeroOverwrite(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Now = func() time.Time { return now }
	st.Lock()
	seedV5ShardingSyntheticState(st)
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if _, err := st.MigrateToSplit(SplitMigrateOptions{}); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()
	_ = st.Close()

	// Open in serve mode with LazyMemberSummary and SlimServeEntries enabled.
	serve, err := OpenWithOptions(dir, OpenOptions{
		LazyEvidence:      true,
		LazyLedgers:       true,
		LazyMemberSummary: true,
		SlimServeEntries:  true,
	})
	if err != nil {
		t.Fatalf("OpenWithOptions serve: %v", err)
	}
	serve.Now = func() time.Time { return now }

	alpha := serve.S.Entries["ent-alpha"]
	if alpha == nil {
		t.Fatal("ent-alpha missing")
	}
	// Verify lazy MemberSummary and slim cold fields are stripped in resident memory while keeping hot/required fields.
	if alpha.MemberSummary != nil {
		t.Fatalf("expected resident MemberSummary == nil under LazyMemberSummary")
	}
	if alpha.ActiveDays != nil || alpha.ObservedUserWeeks != nil || alpha.ObservedSceneTypes != nil || alpha.Impact.Action != "" ||
		alpha.Pitfall != "" || alpha.Fix != "" || alpha.Qual != "" ||
		alpha.Seed.Text != "" || alpha.Leverage.Hint != "" || alpha.Export.At != "" {
		t.Fatalf("expected serve-slimmed cold fields stripped in serve mode: %+v", alpha)
	}
	if alpha.Export.Basis != "basis-alpha-v1" || alpha.Seed.Source != "import-archive" || !alpha.Seed.Hard ||
		alpha.Leverage.Dimension != "work_method" || alpha.Impact.Moment != "before_patch" {
		t.Fatalf("required hot fields unexpectedly cleared: %+v", alpha)
	}

	// Verify O(1) metadata accessors and EKIX point lookup accessors (without transient cache).
	if ver, n := serve.S.EntryColdClaimsMeta(alpha); ver != entry.ColdClaimsSummaryVersion || n != 1 {
		t.Fatalf("EntryColdClaimsMeta = (%d,%d), want (%d,1)", ver, n, entry.ColdClaimsSummaryVersion)
	}
	if !serve.S.EntryColdClaimsReady(alpha) {
		t.Fatalf("EntryColdClaimsReady = false, want true")
	}
	if got := serve.S.EntryActiveDaysCount(alpha); got != 3 {
		t.Fatalf("EntryActiveDaysCount = %d, want 3", got)
	}
	if days := serve.S.EntryActiveDays(alpha); !slices.Equal(days, []string{"2026-12-01", "2026-12-05", "2026-12-10"}) {
		t.Fatalf("EntryActiveDays = %v", days)
	}
	if weeks, scenes := serve.S.EntryObservedProvenance(alpha); !slices.Equal(weeks, []string{"2026-W49"}) || !slices.Equal(scenes, []string{"assistant_chat", "agent_workflow"}) {
		t.Fatalf("EntryObservedProvenance = (%v, %v)", weeks, scenes)
	}
	if act := serve.S.EntryImpactAction(alpha); act != "Split large diffs into focused commits" {
		t.Fatalf("EntryImpactAction = %q", act)
	}
	if pit, fix := serve.S.EntryPitfallFix(alpha); pit != "Bundling unrelated refactors hides regressions" || fix != "Keep mechanical renames in their own commit" {
		t.Fatalf("EntryPitfallFix = (%q, %q)", pit, fix)
	}
	if hint := serve.S.EntryLeverageHint(alpha); hint != "Synthetic leverage hint kept on disk" {
		t.Fatalf("EntryLeverageHint = %q", hint)
	}
	if ms := serve.S.MemberSummaryOf(alpha); ms == nil || ms.Overview == nil || len(ms.ColdClaims) != 1 || ms.People == nil || ms.People.Lines != 2 {
		t.Fatalf("MemberSummaryOf via EKIX failed: %+v", ms)
	}
	view := serve.S.HydrateEntryView(alpha)
	if view == alpha || view.Seed.Text != "Original verbose seed text preserved for write paths" || view.MemberSummary == nil {
		t.Fatalf("HydrateEntryView failed or mutated live pointer")
	}
	if alpha.MemberSummary != nil || alpha.ActiveDays != nil {
		t.Fatalf("read accessors unexpectedly mutated resident alpha")
	}

	// Verify AcquireServeTransient batch cache populates lightweight projections and releases cleanly.
	release := serve.S.AcquireServeTransient()
	if ms := serve.S.MemberSummaryOf(alpha); ms == nil || ms.Overview == nil {
		release()
		t.Fatalf("MemberSummaryOf under transient cache failed")
	}
	if act := serve.S.EntryImpactAction(alpha); act != "Split large diffs into focused commits" {
		release()
		t.Fatalf("EntryImpactAction under transient cache = %q", act)
	}
	if hint := serve.S.EntryLeverageHint(alpha); hint != "Synthetic leverage hint kept on disk" {
		release()
		t.Fatalf("EntryLeverageHint under transient cache = %q", hint)
	}
	release()
	serve.S.transient.mu.Lock()
	refsAfter := serve.S.transient.refs
	msNil := serve.S.transient.ms == nil
	hotNil := serve.S.transient.cold == nil
	serve.S.transient.mu.Unlock()
	if refsAfter != 0 || !msNil || !hotNil {
		t.Fatalf("transient cache not released after pool build: refs=%d msNil=%v hotNil=%v", refsAfter, msNil, hotNil)
	}

	// Mutate UNRELATED entry ent-beta and trigger compaction WITHOUT hydrating ent-alpha.
	prevMinGarbage := entryCompactMinGarbage
	entryCompactMinGarbage = 4
	defer func() { entryCompactMinGarbage = prevMinGarbage }()
	for i := 0; i < 10; i++ {
		serve.Lock()
		b := serve.MutateEntry("ent-beta")
		b.Text = "Updated beta without touching alpha " + string(rune('0'+i))
		if err := serve.Save(); err != nil {
			serve.Unlock()
			t.Fatalf("Save %d: %v", i, err)
		}
		serve.Unlock()
	}

	// Verify MutateEntry on ent-alpha hydrates completely, preserves cold fields, and re-dehydrates on Save.
	serve.Lock()
	mutA := serve.MutateEntry("ent-alpha")
	if mutA.MemberSummary == nil || len(mutA.ActiveDays) != 3 || mutA.Seed.Text != "Original verbose seed text preserved for write paths" {
		serve.Unlock()
		t.Fatalf("MutateEntry did not hydrate full entry: %+v", mutA)
	}
	mutA.Text = "Prefer focused reviewable patches in Orchard"
	if err := serve.Save(); err != nil {
		serve.Unlock()
		t.Fatalf("Save after MutateEntry(ent-alpha): %v", err)
	}
	afterSaveAlpha := serve.S.Entries["ent-alpha"]
	serve.Unlock()
	if afterSaveAlpha.MemberSummary != nil || afterSaveAlpha.ActiveDays != nil || afterSaveAlpha.Impact.Action != "" {
		t.Fatalf("ent-alpha was not re-dehydrated after Save commit")
	}
	_ = serve.Close()

	// Reopen in full non-lazy mode and confirm zero overwrite on ent-alpha's MemberSummary and cold fields.
	full, err := Open(dir)
	if err != nil {
		t.Fatalf("Open full: %v", err)
	}
	defer full.Close()
	fa := full.S.Entries["ent-alpha"]
	if fa == nil || fa.Text != "Prefer focused reviewable patches in Orchard" ||
		fa.MemberSummary == nil || fa.MemberSummary.Overview == nil || len(fa.MemberSummary.ColdClaims) != 1 ||
		len(fa.ActiveDays) != 3 || len(fa.ObservedUserWeeks) != 1 || len(fa.ObservedSceneTypes) != 2 ||
		fa.Impact.Action != "Split large diffs into focused commits" ||
		fa.Pitfall != "Bundling unrelated refactors hides regressions" ||
		fa.Fix != "Keep mechanical renames in their own commit" ||
		fa.Qual != "mostly during release weeks" ||
		fa.Seed == nil || fa.Seed.Text != "Original verbose seed text preserved for write paths" ||
		fa.Leverage == nil || fa.Leverage.Hint != "Synthetic leverage hint kept on disk" ||
		fa.Export == nil || fa.Export.Basis != "basis-alpha-v1" || fa.Export.At != "2026-12-10T08:30:00Z" ||
		len(fa.Evidence) != 2 {
		t.Fatalf("zero-overwrite check failed on reopened ent-alpha: %+v", fa)
	}
}

func TestV5ServeLazy_SharedImmutableKBProjects(t *testing.T) {
	in := make([]entry.KBProject, 2, 10)
	in[0] = entry.KBProject{ID: "p1", Name: "Orchard", Aliases: make([]string, 1, 8), Dirs: make([]string, 1, 8)}
	in[0].Aliases[0] = "orch"
	in[0].Dirs[0] = "/workspace/orchard"
	in[1] = entry.KBProject{ID: "p2", Name: "Harbor"}

	sealed := entry.SealKBProjects(in)
	if cap(sealed) != len(sealed) || cap(sealed[0].Aliases) != len(sealed[0].Aliases) || cap(sealed[0].Dirs) != len(sealed[0].Dirs) {
		t.Fatalf("SealKBProjects did not clip capacities: outer=%d/%d aliases=%d/%d dirs=%d/%d",
			len(sealed), cap(sealed), len(sealed[0].Aliases), cap(sealed[0].Aliases), len(sealed[0].Dirs), cap(sealed[0].Dirs))
	}
	// Mutating original input must not affect sealed copy.
	in[0].Name = "Mutated"
	in[0].Aliases[0] = "mutated"
	if sealed[0].Name != "Orchard" || sealed[0].Aliases[0] != "orch" {
		t.Fatalf("SealKBProjects aliased caller slice")
	}

	// ReadProjection must share the exact sealed backing array zero-copy.
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	st.Lock()
	seedV5ShardingSyntheticState(st)
	proj := st.ReadProjection(time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC))
	st.Unlock()
	if proj.Exits == nil || len(proj.Exits.Projects) != 2 {
		t.Fatalf("ReadProjection missing Projects")
	}
	if unsafe.SliceData(proj.Exits.Projects) != unsafe.SliceData(st.S.Exits.Projects) {
		t.Fatalf("ReadProjection deep-copied sealed KBProjects instead of zero-copy sharing")
	}
}

func TestV5ServeLazy_ConcurrentReadsSavesCompactionRace(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Now = func() time.Time { return now }
	st.Lock()
	seedV5ShardingSyntheticState(st)
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if _, err := st.MigrateToSplit(SplitMigrateOptions{}); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()
	_ = st.Close()

	serve, err := OpenWithOptions(dir, OpenOptions{
		LazyEvidence:      true,
		LazyLedgers:       true,
		LazyMemberSummary: true,
		SlimServeEntries:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer serve.Close()
	serve.Now = func() time.Time { return now }

	var snapMu sync.RWMutex
	serve.Lock()
	curSnap := serve.ReadProjection(now)
	serve.Unlock()
	getSnap := func() *State {
		snapMu.RLock()
		s := curSnap
		snapMu.RUnlock()
		return s
	}

	prevMinGarbage := entryCompactMinGarbage
	entryCompactMinGarbage = 4
	defer func() { entryCompactMinGarbage = prevMinGarbage }()

	stop := make(chan struct{})
	var wg sync.WaitGroup

	// 4 concurrent readers exercising transient batch cache + EKIX point lookups + accessors.
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				s := getSnap()
				var rel func()
				if i%3 == 0 {
					rel = s.AcquireServeTransient()
				}
				if a := s.Entries["ent-alpha"]; a != nil {
					_ = s.MemberSummaryOf(a)
					_, _ = s.EntryColdClaimsMeta(a)
					_ = s.EntryActiveDaysCount(a)
					_ = s.EntryActiveDays(a)
					_, _ = s.EntryObservedProvenance(a)
					_ = s.EntryImpactAction(a)
					_, _ = s.EntryPitfallFix(a)
					_ = s.HydrateEntryView(a)
					_ = s.EntryEvidence(a)
				}
				if rel != nil {
					rel()
				}
			}
		}(r)
	}

	// Writer goroutine performing MutateEntry + Save + SaveReleasingLock + ledger leases + ReadProjection.
	for iter := 0; iter < 15; iter++ {
		serve.Lock()
		if iter%5 == 0 {
			rel, lerr := serve.AcquireAllLedgers()
			if lerr != nil {
				serve.Unlock()
				close(stop)
				wg.Wait()
				t.Fatalf("AcquireAllLedgers iter %d: %v", iter, lerr)
			}
			if herr := serve.HydrateAllEntriesLocked(); herr != nil {
				rel()
				serve.Unlock()
				close(stop)
				wg.Wait()
				t.Fatalf("HydrateAllEntriesLocked iter %d: %v", iter, herr)
			}
			b := serve.MutateEntry("ent-beta")
			b.Text = "Concurrent batch mutation " + string(rune('A'+iter))
			if err := serve.Save(); err != nil {
				rel()
				serve.Unlock()
				close(stop)
				wg.Wait()
				t.Fatalf("Save iter %d: %v", iter, err)
			}
			rel()
		} else {
			b := serve.MutateEntry("ent-beta")
			b.Text = "Concurrent detached mutation " + string(rune('a'+iter))
			b.Pitfall = strings.Repeat("race-pad-", 8)
			if err := serve.SaveReleasingLock(); err != nil {
				serve.Unlock()
				close(stop)
				wg.Wait()
				t.Fatalf("SaveReleasingLock iter %d: %v", iter, err)
			}
		}
		next := serve.ReadProjection(now)
		serve.Unlock()

		snapMu.Lock()
		curSnap = next
		snapMu.Unlock()
	}

	close(stop)
	wg.Wait()

	if _, err := verifySplitStateStreaming(dir, filepath.Join(dir, "state.json"), now); err != nil {
		t.Fatalf("verifySplitStateStreaming after concurrent stress: %v", err)
	}
}

func snapshotDirSHA256(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, werr error) error {
		if werr != nil || d.IsDir() {
			return werr
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		out[filepath.ToSlash(rel)] = hex.EncodeToString(sum[:])
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", dir, err)
	}
	return out
}

func TestV5EntrySharding_PrevManifestCrashRecoveryAndUpgradeIsolation(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	t.Run("v4_to_v5_crash_between_manifest_and_state", func(t *testing.T) {
		dir := t.TempDir()
		st, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		st.Now = func() time.Time { return now }
		st.Lock()
		seedV5ShardingSyntheticState(st)
		if err := st.Save(); err != nil {
			st.Unlock()
			t.Fatal(err)
		}
		if _, err := st.MigrateToSplit(SplitMigrateOptions{}); err != nil {
			st.Unlock()
			t.Fatal(err)
		}
		st.Unlock()
		_ = st.Close()

		// Capture v5 manifest bytes before downgrading to v4.
		v5ManBytes, err := os.ReadFile(filepath.Join(dir, SplitManifestName))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := RehydrateSplitWithOptions(dir, SplitRehydrateOptions{TargetVersion: SplitV4ReaderVersion}); err != nil {
			t.Fatal(err)
		}
		v4ManBytes, err := os.ReadFile(filepath.Join(dir, SplitManifestName))
		if err != nil {
			t.Fatal(err)
		}

		// Simulate crash after swapping split-manifest.json to v5 (with authentic .split-prev-manifest.json)
		// before state.json (still v4) was swapped.
		if err := writeAtomic(filepath.Join(dir, splitPrevManifestName), v4ManBytes); err != nil {
			t.Fatal(err)
		}
		if err := writeAtomic(filepath.Join(dir, SplitManifestName), v5ManBytes); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, EntriesDirName), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, splitPendingStateName), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}

		recovered, err := Open(dir)
		if err != nil {
			t.Fatalf("Open should auto-recover v4 manifest via .split-prev-manifest.json: %v", err)
		}
		if recovered.SplitReaderVersionOnDisk() != SplitV4ReaderVersion {
			recovered.Close()
			t.Fatalf("expected rolled-back v4, got v%d", recovered.SplitReaderVersionOnDisk())
		}
		recovered.Close()
		if _, err := os.Stat(filepath.Join(dir, splitPrevManifestName)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected .split-prev-manifest.json removed after recovery")
		}
		if _, err := os.Stat(filepath.Join(dir, EntriesDirName)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected uncommitted entries/ removed after v4 rollback")
		}
		if _, err := verifySplitStateStreaming(dir, filepath.Join(dir, "state.json"), now); err != nil {
			t.Fatalf("verifySplitStateStreaming after v4 crash rollback: %v", err)
		}

		// Without .split-prev-manifest.json, a core/manifest version mismatch must STILL be rejected.
		if err := writeAtomic(filepath.Join(dir, SplitManifestName), v5ManBytes); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(dir); err == nil {
			t.Fatalf("expected unauthenticated v4/v5 core/manifest mismatch to be rejected")
		}
	})

	t.Run("v5_to_v4_rehydrate_crash_between_manifest_and_state", func(t *testing.T) {
		dir := t.TempDir()
		st, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		st.Now = func() time.Time { return now }
		st.Lock()
		seedV5ShardingSyntheticState(st)
		if err := st.Save(); err != nil {
			st.Unlock()
			t.Fatal(err)
		}
		if _, err := st.MigrateToSplit(SplitMigrateOptions{}); err != nil {
			st.Unlock()
			t.Fatal(err)
		}
		st.Unlock()
		_ = st.Close()

		v5ManBytes, err := os.ReadFile(filepath.Join(dir, SplitManifestName))
		if err != nil {
			t.Fatal(err)
		}
		var v4Man SplitManifest
		if err := json.Unmarshal(v5ManBytes, &v4Man); err != nil {
			t.Fatal(err)
		}
		v4Man.MinReaderVersion = SplitV4ReaderVersion
		v4Man.HotEntries = SplitEntriesRef{}
		v4Man.MemberSummaries = SplitEntriesRef{}
		v4ManBytes, _ := json.MarshalIndent(&v4Man, "", "  ")

		// Simulate crash during rehydrate -target-version 4 right after swapping split-manifest.json.
		if err := writeAtomic(filepath.Join(dir, splitPrevManifestName), v5ManBytes); err != nil {
			t.Fatal(err)
		}
		if err := writeAtomic(filepath.Join(dir, SplitManifestName), v4ManBytes); err != nil {
			t.Fatal(err)
		}

		recovered, err := Open(dir)
		if err != nil {
			t.Fatalf("Open should auto-recover v5 manifest via .split-prev-manifest.json: %v", err)
		}
		if recovered.SplitReaderVersionOnDisk() != SplitReaderVersion {
			recovered.Close()
			t.Fatalf("expected rolled-back v5, got v%d", recovered.SplitReaderVersionOnDisk())
		}
		if recovered.S.Entries["ent-alpha"] == nil || recovered.S.Entries["ent-alpha"].MemberSummary == nil {
			recovered.Close()
			t.Fatalf("expected v5 entries/ preserved intact after rollback")
		}
		recovered.Close()
		if _, err := verifySplitStateStreaming(dir, filepath.Join(dir, "state.json"), now); err != nil {
			t.Fatalf("verifySplitStateStreaming after v5 crash rollback: %v", err)
		}
	})

	t.Run("v4_dirty_memory_upgrade_abort_preserves_every_v4_file_sha256", func(t *testing.T) {
		dir := t.TempDir()
		st, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		st.Now = func() time.Time { return now }
		st.Lock()
		seedV5ShardingSyntheticState(st)
		if err := st.Save(); err != nil {
			st.Unlock()
			t.Fatal(err)
		}
		if _, err := st.MigrateToSplit(SplitMigrateOptions{}); err != nil {
			st.Unlock()
			t.Fatal(err)
		}
		st.Unlock()
		_ = st.Close()
		if _, err := RehydrateSplitWithOptions(dir, SplitRehydrateOptions{TargetVersion: SplitV4ReaderVersion}); err != nil {
			t.Fatal(err)
		}
		beforeHashes := snapshotDirSHA256(t, dir)

		// Open v4 in lazy mode, introduce dirty in-memory changes across entries/evidence/ledger/dirty-recordings,
		// and abort MigrateToSplit at BeforeSwapHook.
		v4, err := OpenWithOptions(dir, OpenOptions{LazyEvidence: true, LazyLedgers: true})
		if err != nil {
			t.Fatal(err)
		}
		v4.Now = func() time.Time { return now }
		v4.Lock()
		mut := v4.MutateEntry("ent-alpha")
		for i := 0; i < 6; i++ {
			mut.Evidence = append(mut.Evidence, entry.Evidence{
				Ref: "chat/room-dirty", Day: "2026-12-10", Source: entry.SrcChat, Who: entry.WhoSelf, Quote: "dirty upgrade abort quote",
			})
		}
		if v4.S.SeenSessions == nil {
			v4.S.SeenSessions = map[string]*SeenSession{}
		}
		v4.S.SeenSessions["chat/dirty-uncommitted"] = &SeenSession{Title: "dirty", Updated: now}
		if v4.S.DirtyRecordings == nil {
			v4.S.DirtyRecordings = map[string]string{}
		}
		v4.S.DirtyRecordings["rec-dirty-abort"] = "2026-12-10"

		abortErr := errors.New("injected before-swap abort")
		_, err = v4.MigrateToSplit(SplitMigrateOptions{
			BeforeSwapHook: func() error { return abortErr },
		})
		v4.Unlock()
		if !errors.Is(err, abortErr) {
			v4.Close()
			t.Fatalf("expected BeforeSwapHook abort error, got %v", err)
		}
		// Unloaded lazy domains that were temporarily loaded for upgrade must be unloaded on failure.
		if v4.LedgerLoaded(LedgerDomainGraph) {
			v4.Close()
			t.Fatalf("expected temporarily loaded lazy Graph domain to be unloaded after upgrade abort")
		}
		v4.Close()

		afterHashes := snapshotDirSHA256(t, dir)
		if len(beforeHashes) != len(afterHashes) {
			t.Fatalf("aborted upgrade left/removed files: before=%d after=%d", len(beforeHashes), len(afterHashes))
		}
		for rel, want := range beforeHashes {
			if got := afterHashes[rel]; got != want {
				t.Fatalf("aborted upgrade modified pre-upgrade file %s: got=%s want=%s", rel, got, want)
			}
		}
		if _, err := verifySplitStateStreaming(dir, filepath.Join(dir, "state.json"), now); err != nil {
			t.Fatalf("original v4 verifySplitStateStreaming failed after upgrade abort: %v", err)
		}
	})
}

func TestV5EntrySharding_PartialSaveManifestFailureSelfHealsOnNextSave(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Now = func() time.Time { return now }
	st.Lock()
	seedV5ShardingSyntheticState(st)
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if _, err := st.MigrateToSplit(SplitMigrateOptions{}); err != nil {
		st.Unlock()
		t.Fatal(err)
	}

	// Save #1: mutate entry so hot/ms sidecars append and advance in memory, then fail right before writeManifest.
	injected := errors.New("injected manifest write failure")
	st.BeforeManifestWriteHook = func() error { return injected }
	a := st.MutateEntry("ent-alpha")
	a.Text = "Updated text with partial save manifest failure"
	if err := st.Save(); !errors.Is(err, injected) {
		st.Unlock()
		t.Fatalf("expected injected manifest write failure, got %v", err)
	}

	// Save #2: clear hook and save WITHOUT any further entry mutation; manifestStale must force manifest rewrite.
	st.BeforeManifestWriteHook = nil
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatalf("second Save after partial failure failed: %v", err)
	}
	st.Unlock()
	_ = st.Close()

	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("Open after self-healed Save failed: %v", err)
	}
	defer reopened.Close()
	if reopened.S.Entries["ent-alpha"].Text != "Updated text with partial save manifest failure" {
		t.Fatalf("reopened entry text mismatch: %q", reopened.S.Entries["ent-alpha"].Text)
	}
	if _, err := verifySplitStateStreaming(dir, filepath.Join(dir, "state.json"), now); err != nil {
		t.Fatalf("verifySplitStateStreaming after self-healed Save: %v", err)
	}
}

func TestV5ServeLazy_HydrateFailureFailClosedAndEnsureLazyRetries(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Now = func() time.Time { return now }
	st.Lock()
	seedV5ShardingSyntheticState(st)
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if _, err := st.MigrateToSplit(SplitMigrateOptions{}); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()
	_ = st.Close()

	serve, err := OpenWithOptions(dir, OpenOptions{
		LazyEvidence:      true,
		LazyLedgers:       true,
		LazyMemberSummary: true,
		SlimServeEntries:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	serve.Now = func() time.Time { return now }

	// Temporarily hide both sidecars to simulate transient open failure (works regardless of UID).
	hotPath := HotEntriesGenPath(dir, 1)
	msPath := memberSummaryGenPath(dir, 1)
	if err := os.Rename(hotPath, hotPath+".hidden"); err != nil {
		serve.Close()
		t.Fatal(err)
	}
	if err := os.Rename(msPath, msPath+".hidden"); err != nil {
		_ = os.Rename(hotPath+".hidden", hotPath)
		serve.Close()
		t.Fatal(err)
	}

	// MutateEntry + Save must fail closed and must NOT delete msLazy/coldLazy keys.
	serve.Lock()
	mut := serve.MutateEntry("ent-alpha")
	mut.Text = "Must not overwrite cold fields when hydration fails"
	saveErr := serve.Save()
	_, stillMSLazy := serve.S.msLazy["ent-alpha"]
	_, stillColdLazy := serve.S.coldLazy["ent-alpha"]
	serve.Unlock()
	if saveErr == nil {
		_ = os.Rename(hotPath+".hidden", hotPath)
		_ = os.Rename(msPath+".hidden", msPath)
		serve.Close()
		t.Fatalf("expected Save() to fail closed after hydration failure")
	}
	if !stillMSLazy || !stillColdLazy {
		_ = os.Rename(hotPath+".hidden", hotPath)
		_ = os.Rename(msPath+".hidden", msPath)
		serve.Close()
		t.Fatalf("HydrateEntryFullLocked deleted lazy keys on read error: msLazy=%v coldLazy=%v", stillMSLazy, stillColdLazy)
	}

	// Restore sidecars: ensureLazyRLocked must NOT stay stuck on the transient error.
	if err := os.Rename(hotPath+".hidden", hotPath); err != nil {
		serve.Close()
		t.Fatal(err)
	}
	if err := os.Rename(msPath+".hidden", msPath); err != nil {
		serve.Close()
		t.Fatal(err)
	}
	if ms := serve.S.MemberSummaryOf(serve.S.Entries["ent-alpha"]); ms == nil || ms.Overview == nil {
		serve.Close()
		t.Fatalf("ensureLazyRLocked remained stuck on transient error for MemberSummaryOf")
	}
	if act := serve.S.EntryImpactAction(serve.S.Entries["ent-alpha"]); act != "Split large diffs into focused commits" {
		serve.Close()
		t.Fatalf("ensureLazyRLocked remained stuck on transient error for EntryImpactAction: got %q", act)
	}
	serve.Lock()
	if err := serve.ReloadFromDiskLocked(); err != nil {
		serve.Unlock()
		serve.Close()
		t.Fatalf("ReloadFromDiskLocked: %v", err)
	}
	serve.Unlock()
	serve.Close()

	// Reopen full store and verify on-disk cold fields and MemberSummary are 100% untouched.
	full, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer full.Close()
	fa := full.S.Entries["ent-alpha"]
	if fa == nil || fa.MemberSummary == nil || len(fa.ActiveDays) != 3 ||
		fa.Impact.Action != "Split large diffs into focused commits" ||
		fa.Seed == nil || fa.Seed.Text != "Original verbose seed text preserved for write paths" {
		t.Fatalf("on-disk entry corrupted after failed hydration: %+v", fa)
	}
}

func TestV5EntrySharding_DirectCompactSinglePassEncodeCount(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	st.Now = func() time.Time { return now }
	st.Lock()
	seedV5ShardingSyntheticState(st)
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if _, err := st.MigrateToSplit(SplitMigrateOptions{}); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	// Initial v2 -> v5 migration (gen == 0) must stream-encode exactly 1x per entry (no diffCtx + compactCtx 2x).
	wantEntries := len(st.S.Entries)
	if st.split.hot.lastEncoded != wantEntries {
		st.Unlock()
		t.Fatalf("initial migration hot.lastEncoded = %d, want %d (single pass)", st.split.hot.lastEncoded, wantEntries)
	}
	if st.split.ms.lastEncoded != 1 {
		st.Unlock()
		t.Fatalf("initial migration ms.lastEncoded = %d, want 1 (single pass)", st.split.ms.lastEncoded)
	}

	// Forced compaction (e.g. after scrub) must also encode 1x via compactDirectCtx.
	st.evidenceScrubSeq.Add(1)
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if st.split.hot.lastEncoded != wantEntries {
		st.Unlock()
		t.Fatalf("forced compact hot.lastEncoded = %d, want %d (single pass)", st.split.hot.lastEncoded, wantEntries)
	}
	if st.split.ms.lastEncoded != 1 {
		st.Unlock()
		t.Fatalf("forced compact ms.lastEncoded = %d, want 1 (single pass)", st.split.ms.lastEncoded)
	}
	st.Unlock()
}

func TestV5ServeLazy_LiveDeltaRestoreOverlayHydratesNonLiveEntry(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Now = func() time.Time { return now }
	st.Lock()
	seedV5ShardingSyntheticState(st)
	st.S.Entries["ent-deleted-container"] = &entry.Entry{
		ID:                 "ent-deleted-container",
		Facet:              entry.Judgement,
		Grain:              entry.Class,
		Status:             entry.Stable,
		Deleted:            true,
		Text:               "Keep Orchard releases small",
		Situation:          "When planning weekly Orchard releases",
		Choice:             "Ship small focused batches",
		Rejected:           "Bundling unrelated changes",
		Why:                "Small batches isolate regressions quickly",
		Exception:          "Emergency security hotfixes",
		First:              "2026-12-01",
		Last:               "2026-12-10",
		Count:              3,
		ActiveDays:         []string{"2026-12-01", "2026-12-05", "2026-12-10"},
		ObservedUserWeeks:  []string{"2026-W49"},
		ObservedSceneTypes: []string{"assistant_chat"},
		Verdicts:           []entry.Verdict{{Mark: "wrong", By: "user", At: "2026-12-09T10:00:00Z", Note: "temporary hide"}},
		MemberSummary: &entry.MemberSummary{
			Overview: &entry.MemberOverviewSummary{HasUserConfirmed: true, CorrDays: []string{"2026-12-01"}},
		},
		Evidence: []entry.Evidence{
			{Ref: "chat/room-1", Day: "2026-12-01", Source: entry.SrcChat, Who: entry.WhoSelf, Quote: "keep releases small"},
			{Ref: "chat/room-2", Day: "2026-12-10", Source: entry.SrcChat, Who: entry.WhoSelf, Quote: "ship focused batches"},
		},
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if _, err := st.MigrateToSplit(SplitMigrateOptions{}); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()
	_ = st.Close()

	serve, err := OpenWithOptions(dir, OpenOptions{
		LazyEvidence:      true,
		LazyLedgers:       true,
		LazyMemberSummary: true,
		SlimServeEntries:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer serve.Close()
	baseEntry := serve.S.Entries["ent-deleted-container"]
	if baseEntry == nil || baseEntry.Situation != "" || baseEntry.Choice != "" || baseEntry.MemberSummary != nil || baseEntry.ActiveDays != nil {
		t.Fatalf("expected non-live entry slimmed in serve mode: %+v", baseEntry)
	}

	snap := &LiveDeltaSnapshot{
		Events: []LiveDeltaEvent{{
			Seq:       1,
			Kind:      LiveDeltaRestore,
			At:        "2026-12-10T15:00:00Z",
			TargetIDs: []string{"ent-deleted-container"},
			MarkedBy:  "user",
		}},
	}
	overlay, _, _ := ApplyLiveDeltaOverlay(serve.S, snap)
	restored := overlay.Entries["ent-deleted-container"]
	if restored == nil || !restored.Live() || restored.Deleted {
		t.Fatalf("expected restored entry active in overlay: %+v", restored)
	}
	if restored.Situation != "When planning weekly Orchard releases" ||
		restored.Choice != "Ship small focused batches" ||
		restored.Rejected != "Bundling unrelated changes" ||
		restored.Why != "Small batches isolate regressions quickly" ||
		restored.Exception != "Emergency security hotfixes" {
		t.Fatalf("LiveDeltaRestore overlay lost stripped non-live fields: %+v", restored)
	}
	if ms := overlay.MemberSummaryOf(restored); ms == nil || ms.Overview == nil || !ms.Overview.HasUserConfirmed || len(ms.Overview.CorrDays) != 1 {
		t.Fatalf("LiveDeltaRestore overlay lost MemberSummary: %+v", ms)
	}
	if days := overlay.EntryActiveDays(restored); len(days) != 3 {
		t.Fatalf("LiveDeltaRestore overlay lost ActiveDays: %v", days)
	}
	// Base resident entry must remain untouched.
	if baseEntry.Situation != "" || baseEntry.MemberSummary != nil {
		t.Fatalf("ApplyLiveDeltaOverlay mutated base resident entry")
	}
}

func TestV5ServeLazy_SecretTombstoneScansSlimmedFields(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Now = func() time.Time { return now }
	st.Lock()
	seedV5ShardingSyntheticState(st)
	synthToken := "aB9kLm2Pq7Rs4Tu8" + "Vw1Xy3Za6Bc0De5F" + "g9Hi2Jk4Mn7Op1Qr" + "6St8Uv2Wx5Yz0Ab3" + "Cd7Ef9Gh1Ij4Kl6M" + "n8OpQr"
	st.S.Entries["ent-deleted-secret"] = &entry.Entry{
		ID:      "ent-deleted-secret",
		Facet:   entry.Tools,
		Grain:   entry.Action,
		Status:  entry.Candidate,
		Deleted: true,
		Text:    "Synthetic deleted tool entry",
		Why:     "https://example.invalid/hooks/v2/" + synthToken,
		First:   "2026-12-01",
		Last:    "2026-12-01",
		Count:   1,
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if _, err := st.MigrateToSplit(SplitMigrateOptions{}); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()
	_ = st.Close()

	serve, err := OpenWithOptions(dir, OpenOptions{
		LazyEvidence:      true,
		LazyLedgers:       true,
		LazyMemberSummary: true,
		SlimServeEntries:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer serve.Close()
	if serve.S.Entries["ent-deleted-secret"].Why != "" {
		t.Fatalf("expected deleted entry Why stripped in serve mode")
	}
	rep, err := serve.RedactExistingSecrets(now, true)
	if err != nil {
		t.Fatalf("RedactExistingSecrets: %v", err)
	}
	if rep.EntryPayloadHits < 1 {
		t.Fatalf("expected RedactExistingSecrets to detect secret in serve-slimmed Why field, got hits=%d", rep.EntryPayloadHits)
	}
}

func copyDirTreeForTest(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return os.MkdirAll(dst, 0o700)
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, raw, 0o600)
	})
	if err != nil {
		t.Fatalf("copyDirTreeForTest %s -> %s: %v", src, dst, err)
	}
}

func TestV5EntrySharding_SteadyStateSaveCrashBetweenManifestAndStateRecovers(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	makeV5Dir := func(t *testing.T) string {
		t.Helper()
		dir := t.TempDir()
		st, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		st.Now = func() time.Time { return now }
		st.Lock()
		seedV5ShardingSyntheticState(st)
		if err := st.Save(); err != nil {
			st.Unlock()
			t.Fatal(err)
		}
		if _, err := st.MigrateToSplit(SplitMigrateOptions{}); err != nil {
			st.Unlock()
			t.Fatal(err)
		}
		st.Unlock()
		_ = st.Close()
		return dir
	}

	t.Run("incremental_save_error_and_crash_recovery", func(t *testing.T) {
		dir := makeV5Dir(t)
		st, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		st.Now = func() time.Time { return now.Add(time.Minute) }
		manBefore, err := ReadSplitManifest(dir)
		if err != nil || manBefore == nil {
			st.Close()
			t.Fatalf("ReadSplitManifest before: %v", err)
		}

		// Snapshot the exact post-manifest / pre-state.json crash state AND return an error to
		// exercise both in-process rollback (SaveReleasingLock) and crash-recovery on reopen.
		crashDir := t.TempDir()
		injected := errors.New("injected state.json write failure after manifest")
		st.AfterManifestWriteHook = func() error {
			copyDirTreeForTest(t, dir, crashDir)
			return injected
		}
		st.Lock()
		st.MutateEntry("ent-alpha").Text = "Uncommitted steady-state append update"
		err = st.SaveReleasingLock()
		st.Unlock()
		if !errors.Is(err, injected) {
			st.Close()
			t.Fatalf("expected injected state write error, got %v", err)
		}

		// In-process rollback must restore split-manifest.json and remove .split-prev-manifest.json.
		if _, statErr := os.Stat(filepath.Join(dir, splitPrevManifestName)); !errors.Is(statErr, os.ErrNotExist) {
			st.Close()
			t.Fatalf("expected .split-prev-manifest.json removed after in-process rollback, got %v", statErr)
		}
		manRolledBack, err := ReadSplitManifest(dir)
		if err != nil || manRolledBack == nil {
			st.Close()
			t.Fatalf("ReadSplitManifest after rollback: %v", err)
		}
		if manRolledBack.HotEntries != manBefore.HotEntries || manRolledBack.Seq != manBefore.Seq {
			st.Close()
			t.Fatalf("in-process rollback did not restore manifest: got %+v want %+v", manRolledBack, manBefore)
		}
		if _, err := verifySplitStateStreaming(dir, filepath.Join(dir, "state.json"), now); err != nil {
			st.Close()
			t.Fatalf("verifySplitStateStreaming after in-process rollback: %v", err)
		}

		// Subsequent Save without hook must self-heal and commit the mutation.
		st.AfterManifestWriteHook = nil
		st.Lock()
		if err := st.Save(); err != nil {
			st.Unlock()
			st.Close()
			t.Fatalf("follow-up Save after rollback failed: %v", err)
		}
		st.Unlock()
		st.Close()

		// Verify the captured crashDir actually had manifest ahead of state.json + .split-prev-manifest.json.
		if _, statErr := os.Stat(filepath.Join(crashDir, splitPrevManifestName)); statErr != nil {
			t.Fatalf("expected .split-prev-manifest.json in crashDir: %v", statErr)
		}
		crashMan, err := ReadSplitManifest(crashDir)
		if err != nil || crashMan == nil || crashMan.HotEntries.Bytes <= manBefore.HotEntries.Bytes {
			t.Fatalf("expected crashDir manifest advanced beyond before (%d): %+v err=%v", manBefore.HotEntries.Bytes, crashMan, err)
		}

		// Copy crashDir BEFORE recovery to verify unauthenticated mismatch without .split-prev-manifest.json is rejected.
		tamperedDir := t.TempDir()
		copyDirTreeForTest(t, crashDir, tamperedDir)
		if err := os.Remove(filepath.Join(tamperedDir, splitPrevManifestName)); err != nil {
			t.Fatal(err)
		}
		if bad, oerr := Open(tamperedDir); oerr == nil {
			bad.Close()
			t.Fatalf("expected Open to reject unauthenticated mark/manifest mismatch without .split-prev-manifest.json")
		}

		// Reopening crashDir must auto-recover via .split-prev-manifest.json without touching entries/.
		recovered, err := Open(crashDir)
		if err != nil {
			t.Fatalf("Open(crashDir) should auto-recover steady-state incremental crash: %v", err)
		}
		if recovered.S.Entries["ent-alpha"] == nil || recovered.S.Entries["ent-alpha"].Text == "Uncommitted steady-state append update" {
			recovered.Close()
			t.Fatalf("expected committed pre-crash entry text after recovery, got %+v", recovered.S.Entries["ent-alpha"])
		}
		recovered.Close()
		if _, statErr := os.Stat(filepath.Join(crashDir, splitPrevManifestName)); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("expected .split-prev-manifest.json consumed on recovery, got %v", statErr)
		}
		if _, err := verifySplitStateStreaming(crashDir, filepath.Join(crashDir, "state.json"), now); err != nil {
			t.Fatalf("verifySplitStateStreaming after incremental crash recovery: %v", err)
		}
	})

	t.Run("compaction_save_crash_recovers", func(t *testing.T) {
		dir := makeV5Dir(t)
		st, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		st.Now = func() time.Time { return now.Add(2 * time.Minute) }
		manBefore, err := ReadSplitManifest(dir)
		if err != nil || manBefore == nil || manBefore.HotEntries.Gen != 1 {
			st.Close()
			t.Fatalf("expected initial gen=1 manifest, got %+v err=%v", manBefore, err)
		}

		crashDir := t.TempDir()
		injected := errors.New("injected state.json write failure after compaction manifest")
		st.AfterManifestWriteHook = func() error {
			copyDirTreeForTest(t, dir, crashDir)
			return injected
		}
		st.Lock()
		st.evidenceScrubSeq.Add(1) // force full compaction to gen 2
		err = st.Save()
		st.Unlock()
		st.Close()
		if !errors.Is(err, injected) {
			t.Fatalf("expected injected compaction state error, got %v", err)
		}

		crashMan, err := ReadSplitManifest(crashDir)
		if err != nil || crashMan == nil || crashMan.HotEntries.Gen < 2 {
			t.Fatalf("expected crashDir compaction manifest gen >= 2, got %+v err=%v", crashMan, err)
		}
		recovered, err := Open(crashDir)
		if err != nil {
			t.Fatalf("Open(crashDir) should auto-recover steady-state compaction crash: %v", err)
		}
		if recovered.S.Entries["ent-alpha"] == nil || recovered.S.Entries["ent-alpha"].MemberSummary == nil {
			recovered.Close()
			t.Fatalf("expected v5 entries preserved intact after compaction crash recovery")
		}
		recovered.Close()
		manAfter, err := ReadSplitManifest(crashDir)
		if err != nil || manAfter == nil || manAfter.HotEntries.Gen != manBefore.HotEntries.Gen {
			t.Fatalf("expected manifest gen rolled back to %d, got %+v err=%v", manBefore.HotEntries.Gen, manAfter, err)
		}
		if _, err := verifySplitStateStreaming(crashDir, filepath.Join(crashDir, "state.json"), now); err != nil {
			t.Fatalf("verifySplitStateStreaming after compaction crash recovery: %v", err)
		}
	})
}

func TestV5EntrySharding_UpgradeCrashAfterLedgerSwapBeforeManifestSwapRecovers(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Now = func() time.Time { return now }
	st.Lock()
	seedV5ShardingSyntheticState(st)
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if _, err := st.MigrateToSplit(SplitMigrateOptions{}); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()
	_ = st.Close()

	// Produce a genuine v4 store on disk.
	if _, err := RehydrateSplitWithOptions(dir, SplitRehydrateOptions{TargetVersion: SplitV4ReaderVersion}); err != nil {
		t.Fatalf("RehydrateSplitWithOptions(v4): %v", err)
	}
	runsPath := splitPath(dir, LedgerRunsIndexFile)
	origRuns, err := os.ReadFile(runsPath)
	if err != nil {
		t.Fatalf("read v4 runs.jsonl: %v", err)
	}
	origRunsSHA := splitSHA256Hex(origRuns)
	origManBytes, err := os.ReadFile(filepath.Join(dir, SplitManifestName))
	if err != nil {
		t.Fatalf("read v4 manifest: %v", err)
	}

	// Simulate crash AFTER backupSplitPrevManifest + backupSplitPrevFiles + overwriting ledger/runs.jsonl,
	// and BEFORE os.Rename(pendingMan, split-manifest.json) (so curMan still equals prevMan).
	if err := writeAtomic(filepath.Join(dir, splitPrevManifestName), origManBytes); err != nil {
		t.Fatal(err)
	}
	prevRunsBackup := filepath.Join(dir, splitPrevFilesDirName, filepath.FromSlash(LedgerRunsIndexFile))
	if err := os.MkdirAll(filepath.Dir(prevRunsBackup), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(prevRunsBackup, origRuns); err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(runsPath, append(slices.Clone(origRuns), []byte("{\"id\":\"run-uncommitted\"}\n")...)); err != nil {
		t.Fatal(err)
	}
	leftoverPending := splitPath(dir, LedgerProposalsFile) + ".split-upgrade-pending"
	if err := writeAtomic(leftoverPending, []byte("{\"id\":\"staged\"}\n")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, EntriesDirName), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(HotEntriesGenPath(dir, 1), []byte("{\"id\":\"ent-uncommitted\"}\n")); err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(filepath.Join(dir, splitPendingStateName), []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(filepath.Join(dir, splitPendingManifestName), []byte("{}")); err != nil {
		t.Fatal(err)
	}

	recovered, err := Open(dir)
	if err != nil {
		t.Fatalf("Open should roll back pre-manifest ledger swap crash: %v", err)
	}
	if recovered.SplitReaderVersionOnDisk() != SplitV4ReaderVersion {
		recovered.Close()
		t.Fatalf("expected rolled-back v4, got v%d", recovered.SplitReaderVersionOnDisk())
	}
	recovered.Close()

	afterRuns, err := os.ReadFile(runsPath)
	if err != nil {
		t.Fatal(err)
	}
	if splitSHA256Hex(afterRuns) != origRunsSHA {
		t.Fatalf("ledger/runs.jsonl not restored byte-for-byte: got %s want %s", splitSHA256Hex(afterRuns), origRunsSHA)
	}
	for _, gone := range []string{
		filepath.Join(dir, EntriesDirName),
		filepath.Join(dir, splitPrevManifestName),
		filepath.Join(dir, splitPrevFilesDirName),
		leftoverPending,
		filepath.Join(dir, splitPendingStateName),
		filepath.Join(dir, splitPendingManifestName),
	} {
		if _, statErr := os.Stat(gone); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("expected %s cleaned up on recovery, got %v", gone, statErr)
		}
	}
	if _, err := verifySplitStateStreaming(dir, filepath.Join(dir, "state.json"), now); err != nil {
		t.Fatalf("verifySplitStateStreaming after pre-manifest crash rollback: %v", err)
	}
}

func TestV5EntrySharding_FirstCrossVersionSaveRollbackAndServeRebind(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Now = func() time.Time { return now }
	st.Lock()
	seedV5ShardingSyntheticState(st)
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if _, err := st.MigrateToSplit(SplitMigrateOptions{}); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()
	_ = st.Close()

	if _, err := RehydrateSplitWithOptions(dir, SplitRehydrateOptions{TargetVersion: SplitV4ReaderVersion}); err != nil {
		t.Fatalf("RehydrateSplitWithOptions(v4): %v", err)
	}
	beforeSHA := snapshotDirSHA256(t, dir)

	// Reopen v4 in serve-lazy mode.
	serve, err := OpenWithOptions(dir, OpenOptions{
		LazyEvidence:      true,
		LazyLedgers:       true,
		LazyMemberSummary: true,
		SlimServeEntries:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer serve.Close()
	serve.Now = func() time.Time { return now.Add(5 * time.Minute) }
	if serve.S.hotSidecar != nil || serve.S.msSidecar != nil {
		t.Fatalf("expected nil v5 sidecars on v4 open")
	}

	// Dirty both an eager ledger (Runs), a lazy ledger (Rejections), and an entry before the first cross-version Save().
	serve.Lock()
	releaseRej, err := serve.AcquireLedger(LedgerDomainRejections)
	if err != nil {
		serve.Unlock()
		t.Fatalf("AcquireLedger(Rejections): %v", err)
	}
	serve.S.Rejections = append(serve.S.Rejections, Rejection{
		Key:   "rej-cross-version",
		Class: "workflow",
		Code:  "synthetic",
		Claim: "Synthetic rejection row",
		Day:   "2026-12-10",
	})
	serve.MarkLedgerDirty(LedgerDomainRejections)
	releaseRej()
	serve.S.Runs = append(serve.S.Runs, &Run{
		ID:      "run-cross-version-test",
		Kind:    "daily",
		Period:  "2026-12-10",
		Started: "2026-12-10T12:05:00Z",
		Counts:  map[string]int{"entries": 2},
		Report:  "Synthetic cross-version run report",
	})
	serve.MutateEntry("ent-alpha").Text = "Prefer focused commits across Orchard repositories"

	// (a) Fail before manifest write: every pre-existing v4 ledger/* and split-manifest.json stays untouched.
	injectedMan := errors.New("injected cross-version manifest error")
	serve.BeforeManifestWriteHook = func() error { return injectedMan }
	err = serve.Save()
	if !errors.Is(err, injectedMan) {
		serve.Unlock()
		t.Fatalf("expected injected BeforeManifestWriteHook error, got %v", err)
	}
	afterFail1 := snapshotDirSHA256(t, dir)
	for rel, want := range beforeSHA {
		if strings.HasPrefix(rel, LedgerDirName+"/") || rel == SplitManifestName {
			if got := afterFail1[rel]; got != want {
				serve.Unlock()
				t.Fatalf("cross-version BeforeManifestWriteHook failure modified %s: got %s want %s", rel, got, want)
			}
		}
	}
	if _, statErr := os.Stat(filepath.Join(dir, EntriesDirName)); !errors.Is(statErr, os.ErrNotExist) {
		serve.Unlock()
		t.Fatalf("expected entries/ removed on cross-version manifest error, got %v", statErr)
	}
	if _, err := verifySplitStateStreaming(dir, filepath.Join(dir, "state.json"), now); err != nil {
		serve.Unlock()
		t.Fatalf("verifySplitStateStreaming after BeforeManifestWriteHook failure: %v", err)
	}

	// (a2) Fail after manifest swap / before state.json commit: rollback restores v4 ledger/* + manifest + removes entries/.
	serve.BeforeManifestWriteHook = nil
	injectedState := errors.New("injected cross-version state.json error")
	serve.AfterManifestWriteHook = func() error { return injectedState }
	err = serve.Save()
	if !errors.Is(err, injectedState) {
		serve.Unlock()
		t.Fatalf("expected injected AfterManifestWriteHook error, got %v", err)
	}
	afterFail2 := snapshotDirSHA256(t, dir)
	for rel, want := range beforeSHA {
		if strings.HasPrefix(rel, LedgerDirName+"/") || rel == SplitManifestName {
			if got := afterFail2[rel]; got != want {
				serve.Unlock()
				t.Fatalf("cross-version AfterManifestWriteHook failure left %s modified: got %s want %s", rel, got, want)
			}
		}
	}
	if _, statErr := os.Stat(filepath.Join(dir, EntriesDirName)); !errors.Is(statErr, os.ErrNotExist) {
		serve.Unlock()
		t.Fatalf("expected entries/ removed on cross-version state.json error, got %v", statErr)
	}
	if _, err := verifySplitStateStreaming(dir, filepath.Join(dir, "state.json"), now); err != nil {
		serve.Unlock()
		t.Fatalf("verifySplitStateStreaming after AfterManifestWriteHook failure: %v", err)
	}

	// (b) Clear hooks and commit cross-version Save(): s.S.hotSidecar & s.S.msSidecar must rebind immediately
	// and serve-mode dehydration must take effect without reopening.
	serve.AfterManifestWriteHook = nil
	if err := serve.Save(); err != nil {
		serve.Unlock()
		t.Fatalf("cross-version Save() failed: %v", err)
	}
	if serve.S.hotSidecar == nil || serve.S.msSidecar == nil {
		serve.Unlock()
		t.Fatalf("expected s.S.hotSidecar and s.S.msSidecar bound immediately after cross-version Save()")
	}
	if serve.SplitReaderVersionOnDisk() != SplitReaderVersion {
		serve.Unlock()
		t.Fatalf("expected v5 on disk after cross-version Save(), got v%d", serve.SplitReaderVersionOnDisk())
	}
	ea := serve.S.Entries["ent-alpha"]
	if ea == nil || ea.MemberSummary != nil || ea.ActiveDays != nil || ea.Impact.Action != "" {
		serve.Unlock()
		t.Fatalf("expected serve-mode dehydration immediately after cross-version Save(), got %+v", ea)
	}
	if ms := serve.S.MemberSummaryOf(ea); ms == nil || ms.Overview == nil || !ms.Overview.HasUserConfirmed {
		serve.Unlock()
		t.Fatalf("expected lazy MemberSummaryOf to resolve immediately after cross-version Save(), got %+v", ms)
	}
	if act := serve.S.EntryImpactAction(ea); act != "Split large diffs into focused commits" {
		serve.Unlock()
		t.Fatalf("expected lazy EntryImpactAction to resolve immediately, got %q", act)
	}
	serve.Unlock()

	if _, err := verifySplitStateStreaming(dir, filepath.Join(dir, "state.json"), now.Add(5*time.Minute)); err != nil {
		t.Fatalf("verifySplitStateStreaming after cross-version Save(): %v", err)
	}
}

func TestV5EntrySharding_UpgradeBeforeSwapConcurrentDirtyRecordingPreserved(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Now = func() time.Time { return now }
	st.Lock()
	seedV5ShardingSyntheticState(st)
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if _, err := st.MigrateToSplit(SplitMigrateOptions{}); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()
	_ = st.Close()

	if _, err := RehydrateSplitWithOptions(dir, SplitRehydrateOptions{TargetVersion: SplitV4ReaderVersion}); err != nil {
		t.Fatalf("RehydrateSplitWithOptions(v4): %v", err)
	}

	up, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	up.Now = func() time.Time { return now.Add(time.Minute) }
	up.Lock()
	if up.S.DirtyRecordings == nil {
		up.S.DirtyRecordings = map[string]string{}
	}
	// Mutate DirtyRecordings in memory so LedgerDirtyRecordingsFile is staged in upgradeStaged.
	up.S.DirtyRecordings["rec-existing"] = "2026-12-09"
	_, err = up.MigrateToSplit(SplitMigrateOptions{
		BeforeSwapHook: func() error {
			return up.MarkRecordingsDirtyDurable(map[string]string{"rec-concurrent": "2026-12-10"})
		},
	})
	up.Unlock()
	_ = up.Close()
	if err != nil {
		t.Fatalf("MigrateToSplit with concurrent MarkRecordingsDirtyDurable: %v", err)
	}

	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("Open after upgrade: %v", err)
	}
	defer reopened.Close()
	if got := reopened.S.DirtyRecordings["rec-concurrent"]; got != "2026-12-10" {
		t.Fatalf("concurrent dirty recording lost on reopen: got %q, full=%v", got, reopened.S.DirtyRecordings)
	}
	if got := reopened.S.DirtyRecordings["rec-existing"]; got != "2026-12-09" {
		t.Fatalf("existing dirty recording lost on reopen: got %q, full=%v", got, reopened.S.DirtyRecordings)
	}
	rawDirty, err := os.ReadFile(splitPath(dir, LedgerDirtyRecordingsFile))
	if err != nil {
		t.Fatalf("read ledger/dirty-recordings.json: %v", err)
	}
	var diskDirty map[string]string
	if err := json.Unmarshal(rawDirty, &diskDirty); err != nil {
		t.Fatalf("unmarshal ledger/dirty-recordings.json: %v", err)
	}
	if diskDirty["rec-concurrent"] != "2026-12-10" || diskDirty["rec-existing"] != "2026-12-09" {
		t.Fatalf("ledger/dirty-recordings.json missing concurrent/existing marks: %v", diskDirty)
	}
	if _, err := verifySplitStateStreaming(dir, filepath.Join(dir, "state.json"), now.Add(time.Minute)); err != nil {
		t.Fatalf("verifySplitStateStreaming after concurrent dirty-recording upgrade: %v", err)
	}
}

func TestV5EvidenceSidecar_EnsureLazyRetriesAfterTransientOpenFailure(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Now = func() time.Time { return now }
	st.Lock()
	seedV5ShardingSyntheticState(st)
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if _, err := st.MigrateToSplit(SplitMigrateOptions{}); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	// Append one extra evidence row so evidence sidecar has a non-empty tail (size > sortedBytes).
	ea := st.MutateEntry("ent-alpha")
	ea.Evidence = append(ea.Evidence, entry.Evidence{
		Ref: "chat/room-9", Day: "2026-12-10", Source: entry.SrcChat, Who: entry.WhoSelf, Quote: "keep review batches small",
	})
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()
	_ = st.Close()

	serve, err := OpenWithOptions(dir, OpenOptions{LazyEvidence: true})
	if err != nil {
		t.Fatal(err)
	}
	defer serve.Close()
	evPath := evidenceGenPath(dir, serve.S.evSidecar.gen)
	if err := os.Rename(evPath, evPath+".hidden"); err != nil {
		t.Fatal(err)
	}
	if err := serve.S.evSidecar.ensureLazy(); err == nil {
		t.Fatalf("expected ensureLazy error while evidence sidecar is missing")
	}
	if err := os.Rename(evPath+".hidden", evPath); err != nil {
		t.Fatal(err)
	}
	if err := serve.S.evSidecar.ensureLazy(); err != nil {
		t.Fatalf("ensureLazy remained stuck after transient open failure: %v", err)
	}
	if evs := serve.S.EntryEvidence(serve.S.Entries["ent-alpha"]); len(evs) < 2 {
		t.Fatalf("expected lazy evidence to resolve after recovery, got %d rows", len(evs))
	}
}

func TestV5EntrySharding_OutOfBandManifestUpdatePreservesVersionAndCommittedSidecars(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	makeV5Dir := func(t *testing.T) string {
		t.Helper()
		dir := t.TempDir()
		st, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		st.Now = func() time.Time { return now }
		st.Lock()
		seedV5ShardingSyntheticState(st)
		if err := st.Save(); err != nil {
			st.Unlock()
			t.Fatal(err)
		}
		if _, err := st.MigrateToSplit(SplitMigrateOptions{}); err != nil {
			st.Unlock()
			t.Fatal(err)
		}
		st.Unlock()
		_ = st.Close()
		return dir
	}

	t.Run("v4_pre_upgrade_kb_and_epochs_stay_v4_and_migrate_cleanly", func(t *testing.T) {
		dir := makeV5Dir(t)
		if _, err := RehydrateSplitWithOptions(dir, SplitRehydrateOptions{TargetVersion: SplitV4ReaderVersion}); err != nil {
			t.Fatalf("RehydrateSplitWithOptions(v4): %v", err)
		}

		st, err := Open(dir)
		if err != nil {
			t.Fatalf("Open v4: %v", err)
		}
		st.Now = func() time.Time { return now.Add(time.Minute) }

		// Out-of-band KB projects cache refresh before upgrade must keep manifest at v4.
		changed, err := st.UpdateKBProjectsFile(nil, &KBProjectsCache{
			FullReconciledAt: "2026-12-10T12:01:00Z",
			Entries: []KBProjectCacheEntry{
				{ID: "proj-orchard", Name: "Orchard", FetchedAt: "2026-12-10T12:01:00Z"},
			},
		})
		if err != nil || !changed {
			st.Close()
			t.Fatalf("UpdateKBProjectsFile on v4: changed=%v err=%v", changed, err)
		}
		manAfterKB, err := ReadSplitManifest(dir)
		if err != nil || manAfterKB == nil || manAfterKB.MinReaderVersion != SplitV4ReaderVersion || manAfterKB.HotEntries.Gen != 0 || manAfterKB.MemberSummaries.Gen != 0 {
			st.Close()
			t.Fatalf("UpdateKBProjectsFile mutated v4 manifest version/refs: %+v err=%v", manAfterKB, err)
		}
		if _, err := verifySplitStateStreaming(dir, filepath.Join(dir, "state.json"), now); err != nil {
			st.Close()
			t.Fatalf("verifySplitStateStreaming after v4 UpdateKBProjectsFile: %v", err)
		}

		// Out-of-band SaveEpochsOnly before upgrade must also keep manifest at v4.
		st.Lock()
		st.S.ForgetEpoch++
		saved, err := st.SaveEpochsOnly()
		st.Unlock()
		if err != nil || !saved {
			st.Close()
			t.Fatalf("SaveEpochsOnly on v4: saved=%v err=%v", saved, err)
		}
		manAfterEpochs, err := ReadSplitManifest(dir)
		if err != nil || manAfterEpochs == nil || manAfterEpochs.MinReaderVersion != SplitV4ReaderVersion || manAfterEpochs.HotEntries.Gen != 0 || manAfterEpochs.MemberSummaries.Gen != 0 {
			st.Close()
			t.Fatalf("SaveEpochsOnly mutated v4 manifest version/refs: %+v err=%v", manAfterEpochs, err)
		}
		_ = st.Close()

		// Reopen must succeed at v4 and MigrateToSplit must still upgrade v4 -> v5 cleanly.
		reopened, err := Open(dir)
		if err != nil {
			t.Fatalf("Open after v4 out-of-band updates failed (bricked): %v", err)
		}
		defer reopened.Close()
		if reopened.SplitReaderVersionOnDisk() != SplitV4ReaderVersion {
			t.Fatalf("expected v4 on disk after reopen, got v%d", reopened.SplitReaderVersionOnDisk())
		}
		if reopened.S.ForgetEpoch != 1 {
			t.Fatalf("expected ForgetEpoch=1 preserved, got %d", reopened.S.ForgetEpoch)
		}
		reopened.Now = func() time.Time { return now.Add(2 * time.Minute) }
		reopened.Lock()
		rep, err := reopened.MigrateToSplit(SplitMigrateOptions{})
		reopened.Unlock()
		if err != nil {
			t.Fatalf("MigrateToSplit v4 -> v5 after out-of-band updates: %v", err)
		}
		if rep.AlreadySplit {
			t.Fatalf("expected v4 store to upgrade rather than report AlreadySplit=true")
		}
		if reopened.SplitReaderVersionOnDisk() != SplitReaderVersion {
			t.Fatalf("expected v5 after MigrateToSplit, got v%d", reopened.SplitReaderVersionOnDisk())
		}
		if _, err := verifySplitStateStreaming(dir, filepath.Join(dir, "state.json"), now.Add(2*time.Minute)); err != nil {
			t.Fatalf("verifySplitStateStreaming after v4 -> v5 migration: %v", err)
		}
	})

	for _, mode := range []string{"append_rollback", "compact_rollback"} {
		t.Run("v5_after_"+mode+"_out_of_band_does_not_leak_uncommitted_sidecars", func(t *testing.T) {
			dir := makeV5Dir(t)
			st, err := Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			st.Now = func() time.Time { return now.Add(time.Minute) }
			manBefore, err := ReadSplitManifest(dir)
			if err != nil || manBefore == nil {
				st.Close()
				t.Fatalf("ReadSplitManifest before: %v", err)
			}

			injected := errors.New("injected save failure")
			st.Lock()
			if mode == "append_rollback" {
				st.AfterManifestWriteHook = func() error { return injected }
				st.MutateEntry("ent-alpha").Text = "Uncommitted append text"
			} else {
				st.BeforeManifestWriteHook = func() error { return injected }
				st.evidenceScrubSeq.Add(1)
				st.MutateEntry("ent-alpha").Text = "Uncommitted compact text"
			}
			err = st.Save()
			st.Unlock()
			if !errors.Is(err, injected) {
				st.Close()
				t.Fatalf("expected injected error, got %v", err)
			}
			st.AfterManifestWriteHook = nil
			st.BeforeManifestWriteHook = nil

			// Out-of-band KB projects cache refresh must NOT flush uncommitted rt.hot/rt.ms/rt.ev.
			changed, err := st.UpdateKBProjectsFile(nil, &KBProjectsCache{
				FullReconciledAt: "2026-12-10T12:02:00Z",
				Entries: []KBProjectCacheEntry{
					{ID: "proj-orchard", Name: "Orchard", FetchedAt: "2026-12-10T12:02:00Z"},
				},
			})
			if err != nil || !changed {
				st.Close()
				t.Fatalf("UpdateKBProjectsFile after %s: changed=%v err=%v", mode, changed, err)
			}
			manAfterKB, err := ReadSplitManifest(dir)
			if err != nil || manAfterKB == nil {
				st.Close()
				t.Fatalf("ReadSplitManifest after KB update: %v", err)
			}
			if manAfterKB.HotEntries != manBefore.HotEntries ||
				manAfterKB.MemberSummaries != manBefore.MemberSummaries ||
				manAfterKB.Evidence != manBefore.Evidence {
				st.Close()
				t.Fatalf("UpdateKBProjectsFile leaked uncommitted sidecar refs after %s:\n got=%+v\nwant=%+v", mode, manAfterKB, manBefore)
			}
			if _, err := verifySplitStateStreaming(dir, filepath.Join(dir, "state.json"), now); err != nil {
				st.Close()
				t.Fatalf("verifySplitStateStreaming after %s + UpdateKBProjectsFile: %v", mode, err)
			}

			// Out-of-band SaveEpochsOnly must also keep committed HotEntries/MemberSummaries/Evidence untouched.
			st.Lock()
			st.S.ForgetEpoch++
			saved, err := st.SaveEpochsOnly()
			st.Unlock()
			if err != nil || !saved {
				st.Close()
				t.Fatalf("SaveEpochsOnly after %s: saved=%v err=%v", mode, saved, err)
			}
			manAfterEpochs, err := ReadSplitManifest(dir)
			if err != nil || manAfterEpochs == nil {
				st.Close()
				t.Fatalf("ReadSplitManifest after SaveEpochsOnly: %v", err)
			}
			if manAfterEpochs.HotEntries != manBefore.HotEntries ||
				manAfterEpochs.MemberSummaries != manBefore.MemberSummaries ||
				manAfterEpochs.Evidence != manBefore.Evidence {
				st.Close()
				t.Fatalf("SaveEpochsOnly leaked uncommitted sidecar refs after %s:\n got=%+v\nwant=%+v", mode, manAfterEpochs, manBefore)
			}
			_ = st.Close()

			// Reopen directly without any follow-up recovery Save: must not brick!
			reopened, err := Open(dir)
			if err != nil {
				t.Fatalf("Open after %s + out-of-band updates failed (bricked): %v", mode, err)
			}
			defer reopened.Close()
			if reopened.S.ForgetEpoch != 1 {
				t.Fatalf("expected ForgetEpoch=1 preserved, got %d", reopened.S.ForgetEpoch)
			}
			if reopened.S.Entries["ent-alpha"] == nil || strings.HasPrefix(reopened.S.Entries["ent-alpha"].Text, "Uncommitted") {
				t.Fatalf("expected committed pre-failure entry text, got %+v", reopened.S.Entries["ent-alpha"])
			}
			reopened.Lock()
			if err := reopened.Save(); err != nil {
				reopened.Unlock()
				t.Fatalf("follow-up Save after reopen: %v", err)
			}
			reopened.Unlock()
			if _, err := verifySplitStateStreaming(dir, filepath.Join(dir, "state.json"), now); err != nil {
				t.Fatalf("verifySplitStateStreaming after reopen + Save: %v", err)
			}
		})
	}
}

func TestV5EntrySharding_DetachedSaveWithConcurrentSaveEpochsOnlyMonotonicSeq(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Now = func() time.Time { return now }
	st.Lock()
	seedV5ShardingSyntheticState(st)
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if _, err := st.MigrateToSplit(SplitMigrateOptions{}); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()

	manBefore, err := ReadSplitManifest(dir)
	if err != nil || manBefore == nil {
		st.Close()
		t.Fatalf("ReadSplitManifest before: %v", err)
	}

	// Prepare a detached ledger-only snapshot (Runs mutated, entries/evidence untouched).
	st.Now = func() time.Time { return now.Add(time.Minute) }
	st.Lock()
	st.S.Runs = append(st.S.Runs, &Run{
		ID:      "run-detached-seq",
		Kind:    "daily",
		Period:  "2026-12-10",
		Started: "2026-12-10T12:01:00Z",
		Counts:  map[string]int{"entries": 2},
		Report:  "Synthetic detached run report",
	})
	p1, err := st.PrepareDetachedSave()
	st.Unlock()
	if err != nil || p1 == nil {
		st.Close()
		t.Fatalf("PrepareDetachedSave: p1=%v err=%v", p1, err)
	}

	// Concurrent SaveEpochsOnly advances manifest Seq ahead of p1.seq before p1.Write() runs.
	st.Lock()
	st.S.ForgetEpoch++
	saved, err := st.SaveEpochsOnly()
	st.Unlock()
	if err != nil || !saved {
		st.Close()
		t.Fatalf("SaveEpochsOnly: saved=%v err=%v", saved, err)
	}
	prevManBytes, err := os.ReadFile(filepath.Join(dir, SplitManifestName))
	if err != nil {
		st.Close()
		t.Fatal(err)
	}
	manAfterEpochs, err := ReadSplitManifest(dir)
	if err != nil || manAfterEpochs == nil || manAfterEpochs.Seq <= manBefore.Seq {
		st.Close()
		t.Fatalf("expected SaveEpochsOnly to advance manifest Seq beyond %d: %+v err=%v", manBefore.Seq, manAfterEpochs, err)
	}

	// p1.Write() must advance manifest Seq strictly past manAfterEpochs.Seq (no Seq regression).
	if err := p1.Write(); err != nil {
		st.Close()
		t.Fatalf("p1.Write(): %v", err)
	}
	st.Lock()
	st.FinishDetachedSaveLocked(p1)
	st.Unlock()
	_ = st.Close()

	manCommitted, err := ReadSplitManifest(dir)
	if err != nil || manCommitted == nil {
		t.Fatalf("ReadSplitManifest committed: %v", err)
	}
	if manCommitted.Seq <= manAfterEpochs.Seq {
		t.Fatalf("manifest Seq regressed or stalled: committed=%d afterEpochs=%d", manCommitted.Seq, manAfterEpochs.Seq)
	}

	// Simulate crash right after state.json replaced and before os.Remove(.split-prev-manifest.json).
	crashDir := t.TempDir()
	copyDirTreeForTest(t, dir, crashDir)
	if err := writeAtomic(filepath.Join(crashDir, splitPrevManifestName), prevManBytes); err != nil {
		t.Fatal(err)
	}

	recovered, err := Open(crashDir)
	if err != nil {
		t.Fatalf("Open(crashDir): %v", err)
	}
	foundRun := false
	for _, r := range recovered.S.Runs {
		if r != nil && r.ID == "run-detached-seq" {
			foundRun = true
			break
		}
	}
	recovered.Close()
	if !foundRun {
		t.Fatalf("expected committed run-detached-seq preserved after recovery")
	}
	if _, statErr := os.Stat(filepath.Join(crashDir, splitPrevManifestName)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected .split-prev-manifest.json cleaned up on committed recovery, got %v", statErr)
	}
	manRecovered, err := ReadSplitManifest(crashDir)
	if err != nil || manRecovered == nil || manRecovered.Seq != manCommitted.Seq {
		t.Fatalf("recoverPrevSplitManifest erroneously rolled back committed manifest: got=%+v want Seq=%d", manRecovered, manCommitted.Seq)
	}
	if _, err := verifySplitStateStreaming(crashDir, filepath.Join(crashDir, "state.json"), now.Add(time.Minute)); err != nil {
		t.Fatalf("verifySplitStateStreaming after committed crash recovery: %v", err)
	}
}

func TestV5EntrySharding_FirstCrossVersionSaveRollbackPreservesConcurrentDirtyRecording(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Now = func() time.Time { return now }
	st.Lock()
	seedV5ShardingSyntheticState(st)
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if _, err := st.MigrateToSplit(SplitMigrateOptions{}); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()
	_ = st.Close()

	if _, err := RehydrateSplitWithOptions(dir, SplitRehydrateOptions{TargetVersion: SplitV4ReaderVersion}); err != nil {
		t.Fatalf("RehydrateSplitWithOptions(v4): %v", err)
	}

	v4, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	v4.Now = func() time.Time { return now.Add(time.Minute) }
	injected := errors.New("injected state.json write failure after concurrent dirty mark")
	v4.Lock()
	if v4.S.DirtyRecordings == nil {
		v4.S.DirtyRecordings = map[string]string{}
	}
	// Mutate DirtyRecordings so LedgerDirtyRecordingsFile is staged and backed up in .split-prev-files.
	v4.S.DirtyRecordings["rec-initial"] = "2026-12-09"
	v4.AfterManifestWriteHook = func() error {
		// Simulate kb.changed arriving after swapStagedDirtyRecordings succeeded and before state.json fails.
		if merr := v4.MarkRecordingsDirtyDurable(map[string]string{"rec-late": "2026-12-10"}); merr != nil {
			return merr
		}
		return injected
	}
	err = v4.Save()
	v4.Unlock()
	_ = v4.Close()
	if !errors.Is(err, injected) {
		t.Fatalf("expected injected state write error, got %v", err)
	}

	// Reopen must roll back cleanly to v4 and keep rec-late intact in both S.DirtyRecordings and disk sidecar.
	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("Open after cross-version rollback with concurrent dirty mark: %v", err)
	}
	defer reopened.Close()
	if reopened.SplitReaderVersionOnDisk() != SplitV4ReaderVersion {
		t.Fatalf("expected rolled-back v4 on disk, got v%d", reopened.SplitReaderVersionOnDisk())
	}
	if got := reopened.S.DirtyRecordings["rec-late"]; got != "2026-12-10" {
		t.Fatalf("concurrent dirty recording rec-late erased by rollback: got %q, full=%v", got, reopened.S.DirtyRecordings)
	}
	rawDirty, err := os.ReadFile(splitPath(dir, LedgerDirtyRecordingsFile))
	if err != nil {
		t.Fatalf("read ledger/dirty-recordings.json: %v", err)
	}
	var diskDirty map[string]string
	if err := json.Unmarshal(rawDirty, &diskDirty); err != nil {
		t.Fatalf("unmarshal ledger/dirty-recordings.json: %v", err)
	}
	if diskDirty["rec-late"] != "2026-12-10" {
		t.Fatalf("ledger/dirty-recordings.json missing rec-late after rollback: %v", diskDirty)
	}
	for _, gone := range []string{
		filepath.Join(dir, EntriesDirName),
		filepath.Join(dir, splitPrevManifestName),
		filepath.Join(dir, splitPrevFilesDirName),
	} {
		if _, statErr := os.Stat(gone); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("expected %s cleaned up after rollback, got %v", gone, statErr)
		}
	}
	if _, err := verifySplitStateStreamingWith(dir, filepath.Join(dir, "state.json"), now, splitVerifyOptions{allowDirtyAdvance: true}); err != nil {
		t.Fatalf("verifySplitStateStreamingWith(allowDirtyAdvance) after rollback: %v", err)
	}
}
