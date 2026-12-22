package store

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func seedLazySplitSyntheticState(st *Store) {
	now := "2026-12-10T10:00:00Z"
	st.S.Entries["e-multi-1"] = &entry.Entry{
		ID:      "e-multi-1",
		Facet:   entry.Workflow,
		Grain:   entry.Action,
		Status:  entry.Stable,
		Text:    "Run static verification before opening a pull request",
		First:   "2025-11-01",
		Last:    "2026-12-09",
		Count:   3,
		Updated: now,
		Origin:  entry.Behavior,
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/eng-1", Day: "2025-11-01", N: 1, Who: entry.WhoSelf, Role: "user", Quote: "Always verify builds first"},
			{Source: entry.SrcChat, Ref: "chats/eng-2", Day: "2026-06-15", N: 4, Who: entry.WhoSelf, Role: "user", Quote: "Keep checks green before review"},
			{Source: entry.SrcChat, Ref: "chats/eng-3", Day: "2026-12-09", N: 9, Who: entry.WhoSelf, Role: "user", Quote: "Run lint and tests prior to merge"},
		},
	}
	cl, err := entry.LegacyClaims(st.S.Entries["e-multi-1"], entry.ClaimBirthChannel(st.S.Entries["e-multi-1"]))
	if err != nil {
		panic(err)
	}
	cl.SetSeen(st.S.Entries["e-multi-1"].Evidence)
	st.S.Entries["e-multi-1"].Claims = cl

	st.S.Entries["e-multi-2"] = &entry.Entry{
		ID:      "e-multi-2",
		Facet:   entry.Tools,
		Grain:   entry.Action,
		Status:  entry.Stable,
		Text:    "Prefer explicit timeouts on network clients",
		First:   "2026-12-01",
		Last:    "2026-12-08",
		Count:   2,
		Updated: now,
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/ops-1", Day: "2026-12-01", N: 2, Who: entry.WhoSelf, Role: "user", Quote: "Never leave HTTP clients without timeout"},
			{Source: entry.SrcChat, Ref: "chats/ops-2", Day: "2026-12-08", N: 5, Who: entry.WhoSelf, Role: "user", Quote: "Set explicit request deadlines"},
		},
	}

	st.S.Rejections = []Rejection{
		{Day: "2026-12-09", Key: "chats/eng-1@2026-12-09", Class: Fact, Code: "low_signal", Claim: "Synthetic rejected line"},
	}
	st.S.Proposals = []*Proposal{
		{ID: "P-0001", Kind: "graph_merge", Status: "pending", Title: "Merge synthetic project alias", Created: "2026-12-09"},
	}
	st.S.Digests["chats/eng-1@2026-12-09"] = &Digest{
		Key: "chats/eng-1@2026-12-09", Chat: "chats/eng-1", Day: "2026-12-09",
		Points: []Point{{Text: "Synthetic digest point"}},
	}
	st.S.Usage = []*Usage{{Day: "2026-12-09", Step: "daily", Calls: 4, In: 1200, Out: 300}}
	st.S.Funnel["2026-12-09"] = Funnel{Admitted: 4, Chats: map[string]int{"digest": 4}, Tokens: map[string]int{"daily": 1500}}
	st.S.Samples["2026-W50"] = []string{"I-0001"}
	st.S.Readings = []entry.Reading{{Code: "R1", Period: "2026-W50", Value: 0.92, Note: "Synthetic reading"}}
	st.S.SpeakerChecks = []entry.SpeakerCheck{{Source: "chats", Ref: "chats/eng-1", Day: "2026-12-09", N: 1, Name: "Alex", Quote: "Synthetic check line"}}
	st.S.DirtyRecordings["rec-synth-1"] = "kb.changed"
	st.S.Graph = &Graph{
		Nodes: map[string]*Node{
			"n-proj-1": {ID: "n-proj-1", Type: entry.ScopeProject, Name: "Beacon", Status: "active", Aliases: []Alias{{Name: "beacon-core"}}},
			"n-task-1": {ID: "n-task-1", Type: "task", Name: "Ship v2", Status: "active", Attrs: map[string]string{"project": "Beacon", "status": "open"}},
			"n-org-1":  {ID: "n-org-1", Type: "org", Name: "Northwind Lab", Status: "active"},
		},
		Assertions: map[string]*Assertion{
			"a-1": {ID: "a-1", S: "n-proj-1", P: "owned_by", O: "n-org-1", Status: "active"},
		},
	}
	st.S.Runs = []*Run{
		{ID: "daily-2026-12-09-1", Kind: "daily", Period: "2026-12-09", Started: now, Finished: now, Report: "# Synthetic Daily Report\nAll checks green.\n"},
	}
}

func TestSplitFourNewLedgers_MigrateVerifyRehydrateAndLegacyUpgrade(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Now = func() time.Time { return now }
	st.Lock()
	seedLazySplitSyntheticState(st)
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	beforeFP, err := ComputeSplitFingerprint(st.S, now, st.S.DirtyRecordings)
	if err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	rep, err := st.MigrateToSplit(SplitMigrateOptions{})
	st.Unlock()
	if err != nil {
		t.Fatalf("MigrateToSplit: %v", err)
	}
	if !rep.Migrated {
		t.Fatalf("expected Migrated=true")
	}

	// All 4 new historical ledger sidecars must exist on disk and appear in split-manifest.json.
	manRaw, err := os.ReadFile(filepath.Join(dir, SplitManifestName))
	if err != nil {
		t.Fatal(err)
	}
	var man SplitManifest
	if err := json.Unmarshal(manRaw, &man); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{LedgerRejectionsFile, LedgerProposalsFile, LedgerDigestsFile, LedgerTelemetryFile} {
		if _, err := os.Stat(splitPath(dir, rel)); err != nil {
			t.Fatalf("missing new sidecar %s: %v", rel, err)
		}
		if _, ok := man.Files[rel]; !ok {
			t.Fatalf("manifest missing entry for %s", rel)
		}
	}

	// Core state.json must not inline the 4 externalized historical ledger domains.
	coreRaw, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{`"rejections"`, `"proposals"`, `"digests"`, `"usage"`, `"funnel"`, `"samples"`, `"readings"`, `"speaker_checks"`} {
		if strings.Contains(string(coreRaw), forbidden) {
			t.Fatalf("split core state.json unexpectedly contains %s", forbidden)
		}
	}

	// Streaming verification must succeed and match the pre-split fingerprint.
	vfp, err := verifySplitStateStreaming(dir, filepath.Join(dir, "state.json"), now)
	if err != nil {
		t.Fatalf("verifySplitStateStreaming: %v", err)
	}
	if !reflect.DeepEqual(vfp, beforeFP) {
		t.Fatalf("verifySplitStateStreaming mismatch:\ngot =%+v\nwant=%+v", *vfp, *beforeFP)
	}

	// Rehydrate back to a single file and confirm zero loss across all 4 new ledger domains.
	if _, err := RehydrateSplit(dir, false); err != nil {
		t.Fatalf("RehydrateSplit: %v", err)
	}
	reopened, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	reopened.Now = func() time.Time { return now }
	afterFP, err := ComputeSplitFingerprint(reopened.S, now, reopened.S.DirtyRecordings)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(afterFP, beforeFP) {
		t.Fatalf("rehydrated fingerprint mismatch:\ngot =%+v\nwant=%+v", *afterFP, *beforeFP)
	}
	if len(reopened.S.Rejections) != 1 || len(reopened.S.Proposals) != 1 || len(reopened.S.Digests) != 1 ||
		len(reopened.S.Usage) != 1 || len(reopened.S.Funnel) != 1 || len(reopened.S.Samples) != 1 ||
		len(reopened.S.Readings) != 1 || len(reopened.S.SpeakerChecks) != 1 {
		t.Fatalf("rehydrated state lost historical ledger data")
	}
	if len(reopened.S.Runs) != 1 || !strings.Contains(reopened.S.Runs[0].Report, "Synthetic Daily Report") {
		t.Fatalf("rehydrated run report lost: %+v", reopened.S.Runs)
	}

	// Rehydrate to a genuine v3 split directory (min_reader_version=3) where entries and the 4 v4
	// ledgers live inline inside state.json, then verify seamless upgrade to SplitReaderVersion (v5)
	// and lossless state-rehydrate rollback.
	reopened.Lock()
	if _, err := reopened.MigrateToSplit(SplitMigrateOptions{}); err != nil {
		reopened.Unlock()
		t.Fatal(err)
	}
	reopened.Unlock()
	_ = reopened.Close()

	if _, err := RehydrateSplitWithOptions(dir, SplitRehydrateOptions{TargetVersion: SplitV3ReaderVersion}); err != nil {
		t.Fatalf("RehydrateSplitWithOptions v3: %v", err)
	}

	// verifySplitStateStreaming must accept the legacy v3 inline directory before upgrade.
	if _, err := verifySplitStateStreaming(dir, filepath.Join(dir, "state.json"), now); err != nil {
		t.Fatalf("verifySplitStateStreaming legacy v3 failed: %v", err)
	}

	// Open with LazyLedgers+LazyEvidence: legacy inline domains stay resident until Save externalizes them.
	upgraded, err := OpenWithOptions(dir, OpenOptions{LazyEvidence: true, LazyLedgers: true})
	if err != nil {
		t.Fatalf("OpenWithOptions legacy v3: %v", err)
	}
	if len(upgraded.S.Rejections) != 1 || len(upgraded.S.Proposals) != 1 || len(upgraded.S.Digests) != 1 || len(upgraded.S.Readings) != 1 {
		t.Fatalf("legacy v3 inline ledgers not preserved on lazy open")
	}
	upgraded.Lock()
	if err := upgraded.Save(); err != nil {
		upgraded.Unlock()
		t.Fatalf("Save after legacy v3 open: %v", err)
	}
	upgraded.Unlock()
	for _, rel := range []string{LedgerRejectionsFile, LedgerProposalsFile, LedgerDigestsFile, LedgerTelemetryFile} {
		if _, err := os.Stat(splitPath(dir, rel)); err != nil {
			t.Fatalf("expected Save to externalize %s: %v", rel, err)
		}
	}
	upgradedMan, err := ReadSplitManifest(dir)
	if err != nil || upgradedMan == nil {
		t.Fatalf("ReadSplitManifest after upgrade: %v", err)
	}
	if upgradedMan.MinReaderVersion != SplitReaderVersion || SplitReaderVersion <= SplitLegacyReaderVersion {
		t.Fatalf("manifest min_reader_version = %d, want %d (> legacy %d)",
			upgradedMan.MinReaderVersion, SplitReaderVersion, SplitLegacyReaderVersion)
	}
	var upgradedCore map[string]any
	if rawCore, err := os.ReadFile(filepath.Join(dir, "state.json")); err != nil || json.Unmarshal(rawCore, &upgradedCore) != nil {
		t.Fatalf("read upgraded state.json: %v", err)
	}
	if gotMRV := int(upgradedCore["min_reader_version"].(float64)); gotMRV != SplitReaderVersion {
		t.Fatalf("upgraded state.json min_reader_version = %d, want %d (blocks older v3 readers)", gotMRV, SplitReaderVersion)
	}
	if _, err := verifySplitStateStreaming(dir, filepath.Join(dir, "state.json"), now); err != nil {
		t.Fatalf("verifySplitStateStreaming after upgrade failed: %v", err)
	}

	// Complete v3 -> v4 -> state-rehydrate single-file rollback loop losslessly.
	rehydRep, err := RehydrateSplit(dir, false)
	if err != nil {
		t.Fatalf("RehydrateSplit after v4 upgrade: %v", err)
	}
	if rehydRep.MinReaderVersion > CurrentReaderVersion {
		t.Fatalf("rehydrated min_reader_version = %d, want <= %d", rehydRep.MinReaderVersion, CurrentReaderVersion)
	}
	postRehyd, err := Open(dir)
	if err != nil {
		t.Fatalf("Open after v4 RehydrateSplit: %v", err)
	}
	postRehydFP, err := ComputeSplitFingerprint(postRehyd.S, now, postRehyd.S.DirtyRecordings)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(postRehydFP, beforeFP) {
		t.Fatalf("v3->v4->rehydrate fingerprint mismatch:\ngot =%+v\nwant=%+v", *postRehydFP, *beforeFP)
	}
}

func TestLazyLedgersAndLazyEvidence_ZeroOverwriteAndRefcountAndRaceSafety(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Now = func() time.Time { return now }
	st.Lock()
	seedLazySplitSyntheticState(st)
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if _, err := st.MigrateToSplit(SplitMigrateOptions{}); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()

	// Capture sidecar hashes before lazy open.
	beforeHashes := map[string]string{}
	for _, rel := range []string{LedgerRejectionsFile, LedgerProposalsFile, LedgerDigestsFile, LedgerTelemetryFile, LedgerGraphFile} {
		b, err := os.ReadFile(splitPath(dir, rel))
		if err != nil {
			t.Fatal(err)
		}
		beforeHashes[rel] = splitSHA256Hex(b)
	}

	lazy, err := OpenWithOptions(dir, OpenOptions{
		LazyEvidence: true,
		LazyLedgers:  true,
		BuildGraphHotIndex: func(s *State) *GraphHotIndex {
			return &GraphHotIndex{
				ProjectNodes:      ExtractGraphProjectNodes(s.Graph),
				EntityDir:         ExtractGraphEntityDir(s.Graph),
				ProjectTaskCounts: ExtractGraphProjectTaskCounts(s.Graph),
				NodeCount:         len(s.Graph.Nodes),
				MergeCount:        len(s.Graph.Merges),
			}
		},
	})
	if err != nil {
		t.Fatalf("OpenWithOptions: %v", err)
	}

	// Verify unloaded ledgers stay empty in memory while GraphHotIndex & LatestFunnel & Runs headers remain available.
	for _, dom := range AllLazyLedgerDomains() {
		if lazy.LedgerLoaded(dom) {
			t.Fatalf("expected domain %s unloaded at lazy startup", dom)
		}
	}
	if lazy.S.Graph != nil {
		t.Fatalf("expected raw Graph released after building GraphHotIndex")
	}
	if gh := lazy.S.GraphHotIndex(); gh == nil || len(gh.ProjectNodes) != 1 || gh.ProjectNodes[0].Name != "Beacon" || gh.ProjectTaskCounts["beacon"].Active != 1 {
		t.Fatalf("GraphHotIndex missing expected projections: %+v", gh)
	}
	if day, toks := lazy.S.LatestFunnel(); day != "2026-12-09" || toks["daily"] != 1500 {
		t.Fatalf("LatestFunnel mismatch: day=%q toks=%v", day, toks)
	}
	if len(lazy.S.Runs) != 1 || lazy.S.Runs[0].Report != "" {
		t.Fatalf("expected header-only Runs in lazy mode: %+v", lazy.S.Runs)
	}
	if body := lazy.RunReport(lazy.S.Runs[0]); !strings.Contains(body, "Synthetic Daily Report") {
		t.Fatalf("RunReport on-demand load failed: %q", body)
	}

	// Verify M1 lazy evidence metadata resolves with zero disk lookups.
	e1 := lazy.S.Entries["e-multi-1"]
	if !lazy.S.IsEvidenceLazy(e1) || len(e1.Evidence) != 1 {
		t.Fatalf("expected e-multi-1 lazy with 1 representative row, got len=%d lazy=%v", len(e1.Evidence), lazy.S.IsEvidenceLazy(e1))
	}
	if cnt := lazy.S.EntryEvidenceCount(e1); cnt != 3 {
		t.Fatalf("EntryEvidenceCount = %d, want 3", cnt)
	}
	if days := lazy.S.EntryEvidenceDays(e1); days != 3 {
		t.Fatalf("EntryEvidenceDays = %d, want 3", days)
	}
	years := map[string]int{}
	lazy.S.EntryEvidenceYearCounts(e1, func(y string, n int) { years[y] = n })
	if years["2025"] != 1 || years["2026"] != 2 {
		t.Fatalf("EntryEvidenceYearCounts = %v, want 2025:1 2026:2", years)
	}
	if ok, reason := lazy.S.ClaimsReadable(e1, e1.Claims); !ok {
		t.Fatalf("ClaimsReadable failed on lazy entry: %s", reason)
	}
	if got := lazy.S.EvidenceDiskReads(); got != 0 {
		t.Fatalf("metadata queries triggered %d evidence disk lookups, want 0", got)
	}

	// Zero-overwrite invariant: Save while cold ledgers are unloaded and e-multi-1 is lazy must preserve
	// every cold sidecar byte-for-byte and keep e-multi-1's full 3 evidence rows intact on disk.
	lazy.Lock()
	e2 := lazy.MutateEntry("e-multi-2")
	e2.Text = "Prefer explicit deadlines on network clients"
	if err := lazy.Save(); err != nil {
		lazy.Unlock()
		t.Fatalf("lazy Save: %v", err)
	}
	lazy.Unlock()

	for rel, wantHash := range beforeHashes {
		b, err := os.ReadFile(splitPath(dir, rel))
		if err != nil {
			t.Fatal(err)
		}
		if got := splitSHA256Hex(b); got != wantHash {
			t.Fatalf("unloaded sidecar %s was overwritten on Save: got=%s want=%s", rel, got, wantHash)
		}
	}
	if _, err := verifySplitStateStreaming(dir, filepath.Join(dir, "state.json"), now); err != nil {
		t.Fatalf("verifySplitStateStreaming after lazy Save failed: %v", err)
	}

	// On-demand EntryEvidence returns all 3 rows and increments lookup counter.
	fullEv := lazy.S.EntryEvidence(lazy.S.Entries["e-multi-1"])
	if len(fullEv) != 3 {
		t.Fatalf("EntryEvidence returned %d rows, want 3", len(fullEv))
	}
	if lazy.S.EvidenceDiskReads() == 0 {
		t.Fatalf("expected EvidenceDiskReads > 0 after EntryEvidence lookup")
	}

	// Refcounted AcquireLedger / ReleaseLedger and concurrent lazy evidence reads + saves (-race).
	lazy.Lock()
	rel1, err := lazy.AcquireLedger(LedgerDomainProposals)
	if err != nil {
		lazy.Unlock()
		t.Fatal(err)
	}
	rel2, err := lazy.AcquireLedger(LedgerDomainProposals)
	if err != nil {
		lazy.Unlock()
		t.Fatal(err)
	}
	if lazy.LedgerRefs(LedgerDomainProposals) != 2 || len(lazy.S.Proposals) != 1 {
		lazy.Unlock()
		t.Fatalf("nested AcquireLedger failed: refs=%d len=%d", lazy.LedgerRefs(LedgerDomainProposals), len(lazy.S.Proposals))
	}
	rel1()
	if !lazy.LedgerLoaded(LedgerDomainProposals) || lazy.LedgerRefs(LedgerDomainProposals) != 1 {
		lazy.Unlock()
		t.Fatalf("first ReleaseLedger unloaded domain while refcount=1")
	}
	// Mutate proposals without calling MarkLedgerDirty: ReleaseLedger must detect dirty state and keep it until Save.
	lazy.S.Proposals = append(lazy.S.Proposals, &Proposal{ID: "P-0002", Kind: "graph_merge", Status: "pending", Title: "Second synthetic proposal"})
	rel2()
	if !lazy.LedgerLoaded(LedgerDomainProposals) {
		lazy.Unlock()
		t.Fatalf("ReleaseLedger dropped unsaved in-memory mutation")
	}
	if err := lazy.Save(); err != nil {
		lazy.Unlock()
		t.Fatal(err)
	}
	if lazy.LedgerLoaded(LedgerDomainProposals) {
		lazy.Unlock()
		t.Fatalf("expected refcount-0 Proposals unloaded after Save")
	}
	lazy.Unlock()

	// Concurrent lazy readers vs Save writer (-race).
	snap := lazy.ReadProjection(now)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				ev := snap.EntryEvidence(snap.Entries["e-multi-1"])
				if len(ev) != 3 {
					t.Errorf("concurrent EntryEvidence len=%d, want 3", len(ev))
				}
			}
		}()
	}
	for j := 0; j < 5; j++ {
		lazy.Lock()
		em := lazy.MutateEntry("e-multi-2")
		em.Count++
		_ = lazy.Save()
		lazy.Unlock()
	}
	wg.Wait()

	// Re-open eagerly and confirm P-0002 persisted and e-multi-1 still has all 3 rows.
	check, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(check.S.Proposals) != 2 {
		t.Fatalf("reopened Proposals = %d, want 2", len(check.S.Proposals))
	}
	if len(check.S.Entries["e-multi-1"].Evidence) != 3 {
		t.Fatalf("reopened e-multi-1 evidence = %d, want 3", len(check.S.Entries["e-multi-1"].Evidence))
	}
}

func TestSplitHardening_DirtyRecordingsAbortCancelAndUnsortedFallbackMark(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	// 1. Missing man.Files[LedgerDirtyRecordingsFile] must fail verifySplitStateStreaming symmetrically.
	dir1 := t.TempDir()
	st1, err := Open(dir1)
	if err != nil {
		t.Fatal(err)
	}
	st1.Now = func() time.Time { return now }
	st1.Lock()
	seedLazySplitSyntheticState(st1)
	if err := st1.Save(); err != nil {
		st1.Unlock()
		t.Fatal(err)
	}
	if _, err := st1.MigrateToSplit(SplitMigrateOptions{}); err != nil {
		st1.Unlock()
		t.Fatal(err)
	}
	st1.Unlock()

	manPath := filepath.Join(dir1, SplitManifestName)
	raw, err := os.ReadFile(manPath)
	if err != nil {
		t.Fatal(err)
	}
	var man SplitManifest
	if err := json.Unmarshal(raw, &man); err != nil {
		t.Fatal(err)
	}
	delete(man.Files, LedgerDirtyRecordingsFile)
	patched, _ := json.Marshal(man)
	if err := writeAtomic(manPath, patched); err != nil {
		t.Fatal(err)
	}
	if _, err := verifySplitStateStreaming(dir1, filepath.Join(dir1, "state.json"), now); err == nil || !strings.Contains(err.Error(), LedgerDirtyRecordingsFile) {
		t.Fatalf("expected missing %s error in verifySplitStateStreaming, got: %v", LedgerDirtyRecordingsFile, err)
	}

	// 2. Context cancellation during MigrateToSplit returns context.Canceled and abort() cleans uncommitted
	// split artifacts while preserving persistent dirty-recordings.json and kb-projects.json.
	dir2 := t.TempDir()
	st2, err := Open(dir2)
	if err != nil {
		t.Fatal(err)
	}
	st2.Now = func() time.Time { return now }
	st2.Lock()
	seedLazySplitSyntheticState(st2)
	if err := st2.Save(); err != nil {
		st2.Unlock()
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir2, LedgerDirName), 0o700); err != nil {
		st2.Unlock()
		t.Fatal(err)
	}
	if err := writeAtomic(splitPath(dir2, LedgerKBProjectsFile), []byte(`{"projects":[{"id":"p1","name":"Beacon"}]}`+"\n")); err != nil {
		st2.Unlock()
		t.Fatal(err)
	}
	if err := writeAtomic(splitPath(dir2, LedgerDirtyRecordingsFile), []byte(`{"rec-synth-1":"kb.changed"}`+"\n")); err != nil {
		st2.Unlock()
		t.Fatal(err)
	}
	if err := writeAtomic(splitPath(dir2, LedgerProposalsFile), []byte(`[]`)); err != nil {
		st2.Unlock()
		t.Fatal(err)
	}
	runReportsDir := filepath.Join(dir2, "archive", "run-reports")
	if err := os.MkdirAll(runReportsDir, 0o700); err != nil {
		st2.Unlock()
		t.Fatal(err)
	}
	validExistingReport := filepath.Join(runReportsDir, "preexisting-compacted-2026-12-01.md")
	if err := writeAtomic(validExistingReport, []byte("# Existing Compacted Report\n")); err != nil {
		st2.Unlock()
		t.Fatal(err)
	}
	orphanReportID := "orphan-uncommitted-2026-12-10"
	orphanReportPath := filepath.Join(runReportsDir, orphanReportID+".md")
	orphanTmpPath := filepath.Join(runReportsDir, ".tmp-orphan-report.md")
	// Cancel context right after sidecars are written so abort() runs cleanupUncommittedSplitArtifacts.
	ctx, cancel := context.WithCancel(context.Background())
	_, merr := st2.MigrateToSplit(SplitMigrateOptions{
		Context: ctx,
		AfterSidecarsHook: func() error {
			// Verify the uncommitted sidecar was written before cancel triggers abort().
			if _, err := os.Stat(splitPath(dir2, LedgerProposalsFile)); err != nil {
				return err
			}
			// Plant an orphan inline report (referenced by uncommitted runs-index.json but absent
			// from st2.S.Runs) and a temp report file to verify bidirectional cleanup on abort().
			if err := writeAtomic(orphanReportPath, []byte("# Orphan Report\n")); err != nil {
				return err
			}
			if err := writeAtomic(orphanTmpPath, []byte("# Temp Report\n")); err != nil {
				return err
			}
			idxRaw, err := os.ReadFile(splitPath(dir2, LedgerRunsIndexFile))
			if err != nil {
				return err
			}
			var rf runsIndexFile
			if err := json.Unmarshal(idxRaw, &rf); err != nil {
				return err
			}
			rf.Inline = append(rf.Inline, orphanReportID)
			patchedIdx, err := json.Marshal(&rf)
			if err != nil {
				return err
			}
			if err := writeAtomic(splitPath(dir2, LedgerRunsIndexFile), patchedIdx); err != nil {
				return err
			}
			cancel()
			return nil
		},
	})
	st2.Unlock()
	if merr == nil || !strings.Contains(merr.Error(), "context canceled") {
		t.Fatalf("expected context canceled from MigrateToSplit, got: %v", merr)
	}
	if _, err := os.Stat(splitPath(dir2, LedgerKBProjectsFile)); err != nil {
		t.Fatalf("abort deleted persistent %s: %v", LedgerKBProjectsFile, err)
	}
	if _, err := os.Stat(splitPath(dir2, LedgerDirtyRecordingsFile)); err != nil {
		t.Fatalf("abort deleted persistent %s: %v", LedgerDirtyRecordingsFile, err)
	}
	if _, err := os.Stat(validExistingReport); err != nil {
		t.Fatalf("abort deleted valid pre-existing run report %s: %v", validExistingReport, err)
	}
	if _, err := os.Stat(filepath.Join(runReportsDir, "daily-2026-12-09-1.md")); err != nil {
		t.Fatalf("abort deleted current state run report: %v", err)
	}
	if _, err := os.Stat(orphanReportPath); !os.IsNotExist(err) {
		t.Fatalf("abort left orphan inline run report behind: %v", err)
	}
	if _, err := os.Stat(orphanTmpPath); !os.IsNotExist(err) {
		t.Fatalf("abort left temp run report behind: %v", err)
	}
	for _, rel := range []string{LedgerProposalsFile, LedgerRejectionsFile, LedgerDigestsFile, LedgerTelemetryFile} {
		if _, err := os.Stat(splitPath(dir2, rel)); !os.IsNotExist(err) {
			t.Fatalf("abort left uncommitted %s behind: %v", rel, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir2, SplitManifestName)); !os.IsNotExist(err) {
		t.Fatalf("abort left uncommitted %s behind: %v", SplitManifestName, err)
	}

	// 3. Unsorted fallback verification must cross-check core splitMark.Seq and EvidenceRef against manifest.
	dir3 := t.TempDir()
	st3, err := Open(dir3)
	if err != nil {
		t.Fatal(err)
	}
	st3.Now = func() time.Time { return now }
	st3.Lock()
	seedLazySplitSyntheticState(st3)
	if err := st3.Save(); err != nil {
		st3.Unlock()
		t.Fatal(err)
	}
	if _, err := st3.MigrateToSplit(SplitMigrateOptions{}); err != nil {
		st3.Unlock()
		t.Fatal(err)
	}
	st3.Unlock()
	_ = st3.Close()
	// Rehydrate to v4 so state.json carries inline entries and exercises the unsorted-key fallback verifier.
	if _, err := RehydrateSplitWithOptions(dir3, SplitRehydrateOptions{TargetVersion: SplitV4ReaderVersion}); err != nil {
		t.Fatalf("RehydrateSplitWithOptions v4: %v", err)
	}

	coreRaw, err := os.ReadFile(filepath.Join(dir3, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	var coreObj map[string]any
	if err := json.Unmarshal(coreRaw, &coreObj); err != nil {
		t.Fatal(err)
	}
	markObj := coreObj[splitCoreMarkKey].(map[string]any)
	entriesMap := coreObj["entries"].(map[string]any)
	e1Raw, _ := json.Marshal(entriesMap["e-multi-1"])
	e2Raw, _ := json.Marshal(entriesMap["e-multi-2"])
	delete(coreObj, "entries")
	// Valid unsorted core must pass fallback verification.
	baseRaw, _ := json.Marshal(coreObj)
	unsortedCore := string(baseRaw[:len(baseRaw)-1]) + `,"entries":{"e-multi-2":` + string(e2Raw) + `,"e-multi-1":` + string(e1Raw) + `}}`
	if err := writeAtomic(filepath.Join(dir3, "state.json"), []byte(unsortedCore)); err != nil {
		t.Fatal(err)
	}
	if _, err := verifySplitStateStreaming(dir3, filepath.Join(dir3, "state.json"), now); err != nil {
		t.Fatalf("expected valid unsorted core to pass fallback verification, got: %v", err)
	}

	// Tampered splitMark.Seq must be rejected by unsorted fallback.
	markObj["seq"] = float64(999999)
	coreObj[splitCoreMarkKey] = markObj
	baseRaw, _ = json.Marshal(coreObj)
	unsortedCore = string(baseRaw[:len(baseRaw)-1]) + `,"entries":{"e-multi-2":` + string(e2Raw) + `,"e-multi-1":` + string(e1Raw) + `}}`
	if err := writeAtomic(filepath.Join(dir3, "state.json"), []byte(unsortedCore)); err != nil {
		t.Fatal(err)
	}
	if _, err := verifySplitStateStreaming(dir3, filepath.Join(dir3, "state.json"), now); err == nil || !strings.Contains(err.Error(), "seq") {
		t.Fatalf("expected unsorted fallback to reject mismatched splitMark.Seq, got: %v", err)
	}

	// Tampered splitMark evidence gen must be rejected by unsorted fallback.
	var man3 SplitManifest
	m3Raw, _ := os.ReadFile(filepath.Join(dir3, SplitManifestName))
	_ = json.Unmarshal(m3Raw, &man3)
	markObj["seq"] = float64(man3.Seq)
	markObj["evidence_gen"] = float64(man3.Evidence.Gen + 7)
	coreObj[splitCoreMarkKey] = markObj
	baseRaw, _ = json.Marshal(coreObj)
	unsortedCore = string(baseRaw[:len(baseRaw)-1]) + `,"entries":{"e-multi-2":` + string(e2Raw) + `,"e-multi-1":` + string(e1Raw) + `}}`
	if err := writeAtomic(filepath.Join(dir3, "state.json"), []byte(unsortedCore)); err != nil {
		t.Fatal(err)
	}
	if _, err := verifySplitStateStreaming(dir3, filepath.Join(dir3, "state.json"), now); err == nil || !strings.Contains(err.Error(), "core mark evidence") {
		t.Fatalf("expected unsorted fallback to reject mismatched evidence ref, got: %v", err)
	}
}

// TestLazyEvidence_NoPrematureDehydrateOnReleaseLedgerBeforeSave verifies that
// releasing an AcquireLedger lease before Save() never truncates unsaved evidence on
// modified or newly created entries.
func TestLazyEvidence_NoPrematureDehydrateOnReleaseLedgerBeforeSave(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Now = func() time.Time { return now }
	st.Lock()
	seedLazySplitSyntheticState(st)
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if _, err := st.MigrateToSplit(SplitMigrateOptions{}); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()

	lazy, err := OpenWithOptions(dir, OpenOptions{LazyEvidence: true, LazyLedgers: true})
	if err != nil {
		t.Fatal(err)
	}
	lazy.Now = func() time.Time { return now }
	lazy.Lock()
	// 1. Mutate existing entry (hydrates and appends a 4th synthetic row).
	e1 := lazy.MutateEntry("e-multi-1")
	e1.Evidence = append(e1.Evidence, entry.Evidence{
		Source: entry.SrcChat, Ref: "chats/eng-4", Day: "2026-12-10", N: 12,
		Who: entry.WhoSelf, Role: "user", Quote: "Synthetic fourth evidence line",
	})
	e1.Count = len(e1.Evidence)
	// 2. Insert a brand-new unsaved entry with 2 synthetic evidence rows.
	lazy.S.Entries["e-unsaved-new"] = &entry.Entry{
		ID: "e-unsaved-new", Facet: entry.Workflow, Grain: entry.Action, Status: entry.Stable,
		Text: "Synthetic new entry with two unsaved evidence rows", First: "2026-12-09", Last: "2026-12-10",
		Count: 2, Updated: now.Format(time.RFC3339),
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/new-1", Day: "2026-12-09", N: 1, Who: entry.WhoSelf, Role: "user", Quote: "Synthetic new row one"},
			{Source: entry.SrcChat, Ref: "chats/new-2", Day: "2026-12-10", N: 2, Who: entry.WhoSelf, Role: "user", Quote: "Synthetic new row two"},
		},
	}
	// 3. Acquire and release a ledger BEFORE calling Save() (mirrors page_actions / speaker check paths).
	rel, err := lazy.AcquireLedger(LedgerDomainTelemetry)
	if err != nil {
		lazy.Unlock()
		t.Fatalf("AcquireLedger(Telemetry): %v", err)
	}
	rel()

	// Unsaved evidence MUST remain fully hydrated before Save() commits it.
	if got := len(lazy.S.Entries["e-multi-1"].Evidence); got != 4 || lazy.S.IsEvidenceLazy(lazy.S.Entries["e-multi-1"]) {
		lazy.Unlock()
		t.Fatalf("ReleaseLedger prematurely dehydrated modified entry e-multi-1: len=%d lazy=%v", got, lazy.S.IsEvidenceLazy(lazy.S.Entries["e-multi-1"]))
	}
	if got := len(lazy.S.Entries["e-unsaved-new"].Evidence); got != 2 || lazy.S.IsEvidenceLazy(lazy.S.Entries["e-unsaved-new"]) {
		lazy.Unlock()
		t.Fatalf("ReleaseLedger prematurely dehydrated new entry e-unsaved-new: len=%d lazy=%v", got, lazy.S.IsEvidenceLazy(lazy.S.Entries["e-unsaved-new"]))
	}

	// 4. Now Save() commits both entries and dehydrates safely afterwards.
	if err := lazy.Save(); err != nil {
		lazy.Unlock()
		t.Fatalf("Save after ReleaseLedger: %v", err)
	}
	lazy.Unlock()

	if _, err := verifySplitStateStreaming(dir, filepath.Join(dir, "state.json"), now); err != nil {
		t.Fatalf("verifySplitStateStreaming failed: %v", err)
	}
	reopen, err := Open(dir)
	if err != nil {
		t.Fatalf("eager Open: %v", err)
	}
	if got := len(reopen.S.Entries["e-multi-1"].Evidence); got != 4 {
		t.Fatalf("e-multi-1 evidence rows after reopen = %d, want 4", got)
	}
	if got := len(reopen.S.Entries["e-unsaved-new"].Evidence); got != 2 {
		t.Fatalf("e-unsaved-new evidence rows after reopen = %d, want 2", got)
	}
}

// TestStreamingColdRetier_HydratesLazyEvidenceAndColdClaimsSummary verifies that
// streaming cold retiering hydrates lazy externalized evidence before demoting hot entries
// to cold segments so cold evidence rows and ColdClaims summaries remain lossless.
func TestStreamingColdRetier_HydratesLazyEvidenceAndColdClaimsSummary(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Now = func() time.Time { return now }
	st.Lock()
	leafEv := []entry.Evidence{
		{Source: entry.SrcChat, Ref: "chats/cold-1", Day: "2025-01-10", N: 1, Who: entry.WhoSelf, Role: "user", Quote: "Synthetic cold row one"},
		{Source: entry.SrcChat, Ref: "chats/cold-2", Day: "2025-02-15", N: 2, Who: entry.WhoSelf, Role: "user", Quote: "Synthetic cold row two"},
		{Source: entry.SrcChat, Ref: "chats/cold-3", Day: "2025-03-20", N: 3, Who: entry.WhoSelf, Role: "user", Quote: "Synthetic cold row three"},
	}
	leaf := &entry.Entry{
		ID: "e-cold-leaf", Facet: entry.Workflow, Grain: entry.Action, Status: entry.Dormant,
		Text: "Synthetic dormant leaf eligible for cold tier", First: "2025-01-10", Last: "2025-03-20",
		Count: 3, Updated: "2025-03-20T10:00:00Z", Origin: entry.Behavior, Evidence: leafEv,
	}
	cl, err := entry.LegacyClaims(leaf, entry.ClaimBirthChannel(leaf))
	if err != nil {
		st.Unlock()
		t.Fatalf("LegacyClaims: %v", err)
	}
	cl.SetSeen(leafEv)
	leaf.Claims = cl

	container := &entry.Entry{
		ID: "e-hot-container", Facet: entry.Workflow, Grain: entry.Class, Status: entry.Stable, Pinned: true,
		Text: "Synthetic hot container referencing cold leaf", First: "2025-01-10", Last: "2026-12-09",
		Count: 1, Updated: now.Format(time.RFC3339), Members: []string{"e-cold-leaf"},
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/hot-1", Day: "2026-12-09", N: 1, Who: entry.WhoSelf, Role: "user", Quote: "Synthetic container quote"},
		},
	}
	st.S.Entries[leaf.ID] = leaf
	st.S.Entries[container.ID] = container
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	// Seed initial cold tier (so RetierStreaming runs on the existing cold store), then keep leaf hot via Retier later.
	st.S.Entries["e-seed-cold"] = &entry.Entry{
		ID: "e-seed-cold", Facet: entry.World, Grain: entry.Action, Status: entry.Retired,
		Text: "Synthetic initial cold entry", First: "2024-01-01", Last: "2024-01-02",
		Count: 1, Updated: "2024-01-02T00:00:00Z",
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/init-cold", Day: "2024-01-01", N: 1, Who: entry.WhoSelf, Role: "user", Quote: "Init cold"}},
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	// Keep e-cold-leaf hot on initial Retier so it enters split storage in the hot tier first.
	st.SetColdKeep(func(*State) map[string]bool {
		return map[string]bool{"e-cold-leaf": true, "e-hot-container": true}
	})
	if err := st.Retier("2026-12-10"); err != nil {
		st.Unlock()
		t.Fatalf("initial Retier: %v", err)
	}
	if _, err := st.MigrateToSplit(SplitMigrateOptions{}); err != nil {
		st.Unlock()
		t.Fatalf("MigrateToSplit: %v", err)
	}
	st.Unlock()

	lazy, err := OpenWithOptions(dir, OpenOptions{LazyEvidence: true, LazyLedgers: true})
	if err != nil {
		t.Fatal(err)
	}
	lazy.Now = func() time.Time { return now }
	if !lazy.S.IsEvidenceLazy(lazy.S.Entries["e-cold-leaf"]) {
		t.Fatalf("expected e-cold-leaf to start lazy in hot tier")
	}

	// Demote e-cold-leaf to cold via streaming retier (keep only e-hot-container hot).
	lazy.Lock()
	lazy.SetColdKeep(func(*State) map[string]bool {
		return map[string]bool{"e-hot-container": true}
	})
	if err := lazy.RetierStreaming("2026-12-10"); err != nil {
		lazy.Unlock()
		t.Fatalf("RetierStreaming: %v", err)
	}
	if _, stillHot := lazy.S.Entries["e-cold-leaf"]; stillHot {
		lazy.Unlock()
		t.Fatalf("expected e-cold-leaf demoted out of hot map")
	}
	hotContainer := lazy.S.Entries["e-hot-container"]
	if hotContainer == nil || hotContainer.MemberSummary == nil || len(hotContainer.MemberSummary.ColdClaims) == 0 {
		lazy.Unlock()
		t.Fatalf("expected hot container ColdClaims populated after streaming retier: %+v", hotContainer)
	}
	coldMember := hotContainer.MemberSummary.ColdClaims[0]
	if coldMember.ID != "e-cold-leaf" || len(coldMember.Groups) == 0 || coldMember.Fallback != nil {
		lazy.Unlock()
		t.Fatalf("expected readable ColdClaims groups without fallback degradation, got %+v", coldMember)
	}
	coldLeaf, ok, err := lazy.LookupColdOnly("e-cold-leaf")
	lazy.Unlock()
	if err != nil || !ok || coldLeaf == nil {
		t.Fatalf("LookupColdOnly(e-cold-leaf) = (%v, %v, %v)", coldLeaf, ok, err)
	}
	if got := len(coldLeaf.Evidence); got != 3 {
		t.Fatalf("demoted cold entry evidence count = %d, want 3 (lazy rows lost!)", got)
	}
	if ok, why := coldLeaf.Claims.ReadableFor(coldLeaf.Evidence); !ok {
		t.Fatalf("demoted cold entry Claims not readable against demoted evidence: %s", why)
	}
}

// TestReloadFromDiskLocked_PreservesLazyModeAndLedgerSlots verifies that
// ReloadFromDiskLocked rejects outstanding ledger leases, inherits OpenOptions, restores
// lazy ledger slots/evLazy/GraphHotIndex/QuoteHint, and protects unloaded sidecars on Save.
func TestReloadFromDiskLocked_PreservesLazyModeAndLedgerSlots(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Now = func() time.Time { return now }
	st.Lock()
	seedLazySplitSyntheticState(st)
	if st.S.SeenSessions == nil {
		st.S.SeenSessions = map[string]*SeenSession{}
	}
	st.S.SeenSessions["node-a/sess-relay"] = &SeenSession{
		SessionClass:  "relay",
		ByPersona:     true,
		FirstMsgRelay: "persona_strong",
		Last:          "2026-12-10",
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

	buildHot := func(s *State) *GraphHotIndex {
		if s == nil || s.Graph == nil {
			return nil
		}
		return &GraphHotIndex{
			ProjectNodes:  ExtractGraphProjectNodes(s.Graph),
			GraphEntities: ExtractGraphHotEntities(s.Graph, nil),
			NodeCount:     len(s.Graph.Nodes),
		}
	}
	lazy, err := OpenWithOptions(dir, OpenOptions{
		LazyEvidence:       true,
		LazyLedgers:        true,
		BuildGraphHotIndex: buildHot,
	})
	if err != nil {
		t.Fatal(err)
	}
	lazy.Now = func() time.Time { return now }

	lazy.Lock()
	// Active ledger lease must block ReloadFromDiskLocked.
	relProp, err := lazy.AcquireLedger(LedgerDomainProposals)
	if err != nil {
		lazy.Unlock()
		t.Fatal(err)
	}
	if err := lazy.ReloadFromDiskLocked(); err == nil || !strings.Contains(err.Error(), "ledgers=") {
		relProp()
		lazy.Unlock()
		t.Fatalf("expected ReloadFromDiskLocked error with outstanding ledger lease, got: %v", err)
	}
	relProp()

	// Simulate an aborted daily txn that acquired & dirtied Proposals and mutated an entry.
	lazy.BeginTxn()
	relTxn, err := lazy.AcquireLedger(LedgerDomainProposals)
	if err != nil {
		lazy.Unlock()
		t.Fatal(err)
	}
	lazy.S.Proposals = append(lazy.S.Proposals, &Proposal{ID: "P-ABORTED", Kind: "graph_merge", Status: "pending"})
	lazy.MarkLedgerDirty(LedgerDomainProposals)
	lazy.MutateEntry("e-multi-1").Text = "Aborted temporary text"
	relTxn()
	lazy.AbortTxn()

	if err := lazy.ReloadFromDiskLocked(); err != nil {
		lazy.Unlock()
		t.Fatalf("ReloadFromDiskLocked after AbortTxn: %v", err)
	}
	if !lazy.LazyLedgersActive() {
		lazy.Unlock()
		t.Fatalf("LazyLedgersActive=false after ReloadFromDiskLocked")
	}
	if lazy.LedgerLoaded(LedgerDomainProposals) || len(lazy.S.Proposals) != 0 {
		lazy.Unlock()
		t.Fatalf("Proposals stayed loaded after ReloadFromDiskLocked: loaded=%v len=%d", lazy.LedgerLoaded(LedgerDomainProposals), len(lazy.S.Proposals))
	}
	if !lazy.S.HasLazyEvidence() || !lazy.S.IsEvidenceLazy(lazy.S.Entries["e-multi-1"]) {
		lazy.Unlock()
		t.Fatalf("LazyEvidence lost after ReloadFromDiskLocked")
	}
	if lazy.S.Graph != nil || lazy.S.GraphHotIndex() == nil || len(lazy.S.GraphHotIndex().GraphEntities) == 0 {
		lazy.Unlock()
		t.Fatalf("GraphHotIndex not rebuilt after ReloadFromDiskLocked: graph=%v hot=%+v", lazy.S.Graph, lazy.S.GraphHotIndex())
	}
	if qh := lazy.S.QuoteHint("agents/node-a/sess-relay"); !qh.ByPersona || qh.FirstMsgRelay != "persona_strong" || qh.SessionClass != "relay" {
		lazy.Unlock()
		t.Fatalf("QuoteHint broken after ReloadFromDiskLocked: %+v", qh)
	}
	// Saving right after ReloadFromDiskLocked must never clobber unloaded ledgers on disk.
	lazy.S.Cursors["post_reload_check"] = "ok"
	if err := lazy.Save(); err != nil {
		lazy.Unlock()
		t.Fatalf("Save after ReloadFromDiskLocked: %v", err)
	}
	lazy.Unlock()

	if _, err := verifySplitStateStreaming(dir, filepath.Join(dir, "state.json"), now); err != nil {
		t.Fatalf("verifySplitStateStreaming after reload+Save failed: %v", err)
	}
	reopen, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(reopen.S.Proposals) != 1 || reopen.S.Proposals[0].ID != "P-0001" {
		t.Fatalf("Proposals after reload+Save = %+v, want only original P-0001", reopen.S.Proposals)
	}
	if len(reopen.S.Entries["e-multi-1"].Evidence) != 3 {
		t.Fatalf("e-multi-1 evidence rows after reload+Save = %d, want 3", len(reopen.S.Entries["e-multi-1"].Evidence))
	}
}

// TestConcurrentLedgerLeasesDetachedSaveAndEviction_Race verifies that
// concurrent AcquireLedger/MarkLedgerDirty/ReleaseLedger, Save(), SaveReleasingLock(),
// ReadProjection(), and EntryEvidence() run race-free, never drop writes arriving during
// the unlocked SaveReleasingLock window, and unload committed zero-ref domains afterwards.
func TestConcurrentLedgerLeasesDetachedSaveAndEviction_Race(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Now = func() time.Time { return now }
	st.Lock()
	seedLazySplitSyntheticState(st)
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if _, err := st.MigrateToSplit(SplitMigrateOptions{}); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()

	lazy, err := OpenWithOptions(dir, OpenOptions{LazyEvidence: true, LazyLedgers: true})
	if err != nil {
		t.Fatal(err)
	}
	lazy.Now = func() time.Time { return now }
	// Warm up claimsMarkerWritten so SaveReleasingLock takes the unlocked detached-save path.
	lazy.Lock()
	if err := lazy.Save(); err != nil {
		lazy.Unlock()
		t.Fatal(err)
	}
	lazy.Unlock()

	// Part A: Deterministic unlocked-window write preservation during SaveReleasingLock.
	saveEntered := make(chan struct{})
	saveProceed := make(chan struct{})
	var hookOnce sync.Once
	lazy.SaveWriteHook = func() {
		hookOnce.Do(func() {
			close(saveEntered)
			<-saveProceed
		})
	}
	lazy.Lock()
	rel1, err := lazy.AcquireLedger(LedgerDomainProposals)
	if err != nil {
		lazy.Unlock()
		t.Fatal(err)
	}
	lazy.S.Proposals = append(lazy.S.Proposals, &Proposal{ID: "P-DETACHED-1", Kind: "graph_merge", Status: "pending"})
	lazy.MarkLedgerDirty(LedgerDomainProposals)
	rel1()

	errCh := make(chan error, 1)
	go func() {
		defer lazy.Unlock()
		errCh <- lazy.SaveReleasingLock()
	}()
	<-saveEntered
	// While SaveReleasingLock has released Store.mu, mutate Proposals with a newer write.
	lazy.Lock()
	rel2, err := lazy.AcquireLedger(LedgerDomainProposals)
	if err != nil {
		lazy.Unlock()
		close(saveProceed)
		t.Fatal(err)
	}
	lazy.S.Proposals = append(lazy.S.Proposals, &Proposal{ID: "P-DETACHED-2", Kind: "graph_merge", Status: "pending"})
	lazy.MarkLedgerDirty(LedgerDomainProposals)
	rel2()
	lazy.Unlock()
	close(saveProceed)
	if err := <-errCh; err != nil {
		t.Fatalf("SaveReleasingLock #1: %v", err)
	}

	// P-DETACHED-2 had dirtySeq > snap1's dirtySeq, so Proposals MUST stay loaded & dirty until saved!
	lazy.SaveWriteHook = nil
	lazy.Lock()
	if !lazy.LedgerLoaded(LedgerDomainProposals) || len(lazy.S.Proposals) != 3 {
		lazy.Unlock()
		t.Fatalf("unlocked-window mutation lost after SaveReleasingLock #1: loaded=%v len=%d",
			lazy.LedgerLoaded(LedgerDomainProposals), len(lazy.S.Proposals))
	}
	// Second SaveReleasingLock commits P-DETACHED-2 and MUST now unload zero-ref Proposals cleanly.
	if err := lazy.SaveReleasingLock(); err != nil {
		lazy.Unlock()
		t.Fatalf("SaveReleasingLock #2: %v", err)
	}
	if lazy.LedgerLoaded(LedgerDomainProposals) || len(lazy.S.Proposals) != 0 {
		lazy.Unlock()
		t.Fatalf("expected Proposals unloaded after SaveReleasingLock #2: loaded=%v len=%d",
			lazy.LedgerLoaded(LedgerDomainProposals), len(lazy.S.Proposals))
	}
	lazy.Unlock()

	// Part B: Multi-goroutine stress interleaving leases, saves, detached saves, and lazy readers.
	var readersWG, writersWG sync.WaitGroup
	stop := make(chan struct{})
	errOut := make(chan error, 16)

	for r := 0; r < 3; r++ {
		readersWG.Add(1)
		go func() {
			defer readersWG.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				lazy.Lock()
				proj := lazy.ReadProjection(now)
				lazy.Unlock()
				if e := proj.Entries["e-multi-1"]; e != nil {
					if ev := proj.EntryEvidence(e); len(ev) != 3 {
						errOut <- fmt.Errorf("concurrent EntryEvidence len=%d want 3", len(ev))
						return
					}
				}
			}
		}()
	}

	writersWG.Add(1)
	go func() {
		defer writersWG.Done()
		for i := 0; i < 6; i++ {
			lazy.Lock()
			rel, lerr := lazy.AcquireLedger(LedgerDomainRejections)
			if lerr != nil {
				lazy.Unlock()
				errOut <- lerr
				return
			}
			lazy.S.Rejections = append(lazy.S.Rejections, Rejection{
				Day: "2026-12-10", Key: fmt.Sprintf("chats/race-%d@2026-12-10", i),
				Class: Fact, Code: "noise", Claim: fmt.Sprintf("Synthetic race line %d", i),
			})
			lazy.MarkLedgerDirty(LedgerDomainRejections)
			rel()
			var serr error
			if i%2 == 0 {
				serr = lazy.SaveReleasingLock()
			} else {
				serr = lazy.Save()
			}
			lazy.Unlock()
			if serr != nil {
				errOut <- serr
				return
			}
		}
	}()

	writersWG.Add(1)
	go func() {
		defer writersWG.Done()
		for i := 0; i < 6; i++ {
			lazy.Lock()
			rel, lerr := lazy.AcquireLedger(LedgerDomainDigests, LedgerDomainTelemetry)
			if lerr != nil {
				lazy.Unlock()
				errOut <- lerr
				return
			}
			_ = len(lazy.S.Digests) + len(lazy.S.Usage)
			rel()
			lazy.Unlock()
			time.Sleep(2 * time.Millisecond)
		}
	}()

	writersWG.Wait()
	close(stop)
	readersWG.Wait()
	close(errOut)
	for e := range errOut {
		t.Fatalf("concurrent race stress failed: %v", e)
	}

	// Final save and full verification.
	lazy.Lock()
	if err := lazy.Save(); err != nil {
		lazy.Unlock()
		t.Fatal(err)
	}
	lazy.Unlock()
	if _, err := verifySplitStateStreaming(dir, filepath.Join(dir, "state.json"), now); err != nil {
		t.Fatalf("verifySplitStateStreaming after race stress: %v", err)
	}
	finalOpen, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(finalOpen.S.Proposals) != 3 {
		t.Fatalf("final Proposals = %d, want 3 (original + 2 detached writes)", len(finalOpen.S.Proposals))
	}
	if len(finalOpen.S.Rejections) != 7 {
		t.Fatalf("final Rejections = %d, want 7 (1 original + 6 concurrent writes)", len(finalOpen.S.Rejections))
	}
}

// TestDeferredDehydrationUnderLedgerLease_AndBackingArrayDetached verifies that saving while
// ledger leases are held defers evidence dehydration until leases drop to zero, preserves any
// post-save unsaved mutations made before ReleaseLedger, and detaches dehydrated 1-element
// evidence slices from the original multi-element backing array.
func TestDeferredDehydrationUnderLedgerLease_AndBackingArrayDetached(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Now = func() time.Time { return now }
	st.Lock()
	seedLazySplitSyntheticState(st)
	st.S.Entries["e-multi-2"] = &entry.Entry{
		ID:      "e-multi-2",
		Facet:   entry.Workflow,
		Grain:   entry.Action,
		Status:  entry.Stable,
		Text:    "Verify synthetic checklist before releasing artifacts",
		First:   "2026-10-01",
		Last:    "2026-12-09",
		Count:   2,
		Updated: "2026-12-10T10:00:00Z",
		Origin:  entry.Behavior,
		Evidence: []entry.Evidence{
			{Day: "2026-10-01", Ref: "chats/team-beta", Quote: "Synthetic quote alpha"},
			{Day: "2026-12-09", Ref: "chats/team-beta", Quote: "Synthetic quote beta"},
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

	lazy, err := OpenWithOptions(dir, OpenOptions{LazyEvidence: true, LazyLedgers: true})
	if err != nil {
		t.Fatal(err)
	}
	lazy.Now = func() time.Time { return now }

	lazy.Lock()
	rel, err := lazy.AcquireLedger(AllLazyLedgerDomains()...)
	if err != nil {
		lazy.Unlock()
		t.Fatal(err)
	}

	// Hydrate e-multi-1, record its full multi-element backing array range, append a row, and Save while leased.
	e1 := lazy.MutateEntry("e-multi-1")
	e1.Evidence = append(e1.Evidence, entry.Evidence{
		Day: "2026-12-10", Ref: "chats/team-alpha", Quote: "Synthetic post-hydration committed quote",
	})
	origPtr := uintptr(unsafe.Pointer(&e1.Evidence[0]))
	origEnd := origPtr + uintptr(cap(e1.Evidence))*unsafe.Sizeof(entry.Evidence{})

	if err := lazy.Save(); err != nil {
		rel()
		lazy.Unlock()
		t.Fatalf("Save under ledger lease: %v", err)
	}
	// While leases remain held, dehydration is deferred rather than skipped permanently.
	if lazy.S.IsEvidenceLazy(lazy.S.Entries["e-multi-1"]) {
		rel()
		lazy.Unlock()
		t.Fatalf("e-multi-1 should remain hydrated while ledger leases are still held")
	}

	// Mutate e-multi-2 and insert e-new-unsaved AFTER Save() and BEFORE ReleaseLedger().
	// Neither unsaved change may be dehydrated when rel() runs.
	e2 := lazy.MutateEntry("e-multi-2")
	e2.Evidence = append(e2.Evidence, entry.Evidence{
		Day: "2026-12-10", Ref: "chats/team-beta", Quote: "Synthetic unsaved post-save quote",
	})
	lazy.PutNewEntry(&entry.Entry{
		ID:      "e-new-unsaved",
		Facet:   entry.Workflow,
		Grain:   entry.Action,
		Status:  entry.Stable,
		Text:    "Synthetic unsaved entry added before lease release",
		First:   "2026-12-09",
		Last:    "2026-12-10",
		Count:   2,
		Updated: "2026-12-10T12:00:00Z",
		Origin:  entry.Behavior,
		Evidence: []entry.Evidence{
			{Day: "2026-12-09", Ref: "chats/team-gamma", Quote: "Synthetic new quote one"},
			{Day: "2026-12-10", Ref: "chats/team-gamma", Quote: "Synthetic new quote two"},
		},
	})

	// Releasing the last lease must dehydrate committed e-multi-1 into a detached 1-element slice
	// while keeping unsaved e-multi-2 and e-new-unsaved intact.
	rel()

	e1After := lazy.S.Entries["e-multi-1"]
	if !lazy.S.IsEvidenceLazy(e1After) {
		lazy.Unlock()
		t.Fatalf("committed e-multi-1 was not dehydrated after ReleaseLedger")
	}
	if len(e1After.Evidence) != 1 || cap(e1After.Evidence) != 1 {
		lazy.Unlock()
		t.Fatalf("dehydrated e-multi-1 len/cap = %d/%d, want 1/1", len(e1After.Evidence), cap(e1After.Evidence))
	}
	newPtr := uintptr(unsafe.Pointer(&e1After.Evidence[0]))
	if newPtr >= origPtr && newPtr < origEnd {
		lazy.Unlock()
		t.Fatalf("dehydrated e-multi-1 backing array still aliases original array (ptr=%#x inside [%#x,%#x))", newPtr, origPtr, origEnd)
	}

	e2After := lazy.S.Entries["e-multi-2"]
	if lazy.S.IsEvidenceLazy(e2After) || len(e2After.Evidence) != 3 {
		lazy.Unlock()
		t.Fatalf("unsaved e-multi-2 was prematurely dehydrated: lazy=%v len=%d", lazy.S.IsEvidenceLazy(e2After), len(e2After.Evidence))
	}
	eNewAfter := lazy.S.Entries["e-new-unsaved"]
	if lazy.S.IsEvidenceLazy(eNewAfter) || len(eNewAfter.Evidence) != 2 {
		lazy.Unlock()
		t.Fatalf("unsaved e-new-unsaved was prematurely dehydrated: lazy=%v len=%d", lazy.S.IsEvidenceLazy(eNewAfter), len(eNewAfter.Evidence))
	}

	// Final save commits the post-save mutations and dehydrates them cleanly.
	if err := lazy.Save(); err != nil {
		lazy.Unlock()
		t.Fatalf("final Save: %v", err)
	}
	if !lazy.S.IsEvidenceLazy(lazy.S.Entries["e-multi-2"]) || !lazy.S.IsEvidenceLazy(lazy.S.Entries["e-new-unsaved"]) {
		lazy.Unlock()
		t.Fatalf("expected committed entries to dehydrate after final Save")
	}
	if e := lazy.S.Entries["e-multi-2"]; len(e.Evidence) != 1 || cap(e.Evidence) != 1 {
		lazy.Unlock()
		t.Fatalf("e-multi-2 len/cap after final Save = %d/%d, want 1/1", len(e.Evidence), cap(e.Evidence))
	}
	lazy.Unlock()

	if _, err := verifySplitStateStreaming(dir, filepath.Join(dir, "state.json"), now); err != nil {
		t.Fatalf("verifySplitStateStreaming: %v", err)
	}
	reopen, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(reopen.S.Entries["e-multi-1"].Evidence) != 4 {
		t.Fatalf("reopened e-multi-1 evidence = %d, want 4", len(reopen.S.Entries["e-multi-1"].Evidence))
	}
	if len(reopen.S.Entries["e-multi-2"].Evidence) != 3 {
		t.Fatalf("reopened e-multi-2 evidence = %d, want 3", len(reopen.S.Entries["e-multi-2"].Evidence))
	}
	if len(reopen.S.Entries["e-new-unsaved"].Evidence) != 2 {
		t.Fatalf("reopened e-new-unsaved evidence = %d, want 2", len(reopen.S.Entries["e-new-unsaved"].Evidence))
	}
}

// TestLoadReadOnlyLedgers_ConcurrentSharedBaseNoRaceAndGraphInit verifies that LoadReadOnlyLedgers
// never mutates shared maps aliased from base (such as SeenSessions or Admitted) under concurrent
// readers, and initializes decoded Graph maps.
func TestLoadReadOnlyLedgers_ConcurrentSharedBaseNoRaceAndGraphInit(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Now = func() time.Time { return now }
	st.Lock()
	seedLazySplitSyntheticState(st)
	st.S.SeenSessions = map[string]*SeenSession{
		"disk-sess-1": {SessionClass: "agent", Last: "2026-12-10"},
	}
	st.S.Admitted["2026-12-10"] = []string{"disk-unit-1"}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if _, err := st.MigrateToSplit(SplitMigrateOptions{}); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()
	// Replace ledger/graph.json with an empty JSON object so json.Unmarshal produces nil maps
	// unless LoadReadOnlyLedgers invokes Graph.init().
	if err := writeAtomic(splitPath(dir, LedgerGraphFile), []byte("{}\n")); err != nil {
		t.Fatal(err)
	}

	base := &State{
		SeenSessions: map[string]*SeenSession{
			"base-sess-only": {SessionClass: "direct", Last: "2026-12-09"},
		},
		Admitted: map[string][]string{
			"2026-12-09": {"base-unit-only"},
		},
	}

	stop := make(chan struct{})
	var readers sync.WaitGroup
	for r := 0; r < 4; r++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-stop:
					return
				default:
					for k, v := range base.SeenSessions {
						_ = k
						_ = v.SessionClass
					}
					for k, v := range base.Admitted {
						_ = k
						_ = len(v)
					}
				}
			}
		}()
	}

	var workers sync.WaitGroup
	errCh := make(chan error, 8)
	for w := 0; w < 4; w++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for i := 0; i < 15; i++ {
				out, lerr := LoadReadOnlyLedgers(dir, base, LedgerDomainSeenSessions, LedgerDomainAdmitted, LedgerDomainGraph)
				if lerr != nil {
					errCh <- lerr
					return
				}
				if out.SeenSessions["disk-sess-1"] == nil {
					errCh <- fmt.Errorf("missing disk-sess-1 in loaded SeenSessions")
					return
				}
				if _, leaked := out.SeenSessions["base-sess-only"]; leaked {
					errCh <- fmt.Errorf("base-sess-only leaked into decoded SeenSessions")
					return
				}
				if len(out.Admitted["2026-12-10"]) != 1 {
					errCh <- fmt.Errorf("missing disk Admitted entry")
					return
				}
				if out.Graph == nil || out.Graph.Nodes == nil || out.Graph.Assertions == nil {
					errCh <- fmt.Errorf("decoded Graph was not initialized")
					return
				}
			}
		}()
	}

	workers.Wait()
	close(stop)
	readers.Wait()
	close(errCh)
	for e := range errCh {
		t.Fatal(e)
	}

	// Verify base maps remained strictly untouched.
	if len(base.SeenSessions) != 1 || base.SeenSessions["base-sess-only"] == nil {
		t.Fatalf("base.SeenSessions was mutated: %+v", base.SeenSessions)
	}
	if len(base.Admitted) != 1 || len(base.Admitted["2026-12-09"]) != 1 {
		t.Fatalf("base.Admitted was mutated: %+v", base.Admitted)
	}
}

// TestSplitVersionMismatch_CoreV4WithManifestV3Rejected verifies that a v4 state.json cannot be
// paired with a v3 split-manifest.json (on either Open or streaming verification).
func TestSplitVersionMismatch_CoreV4WithManifestV3Rejected(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Now = func() time.Time { return now }
	st.Lock()
	seedLazySplitSyntheticState(st)
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if _, err := st.MigrateToSplit(SplitMigrateOptions{}); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()

	// Downgrade only split-manifest.json to min_reader_version=3 while leaving state.json at 4.
	man, err := ReadSplitManifest(dir)
	if err != nil || man == nil {
		t.Fatalf("ReadSplitManifest: %v", err)
	}
	man.MinReaderVersion = SplitLegacyReaderVersion
	delete(man.Files, LedgerRejectionsFile)
	manBytes, err := json.MarshalIndent(man, "", "  ")
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	if err := writeAtomic(filepath.Join(dir, SplitManifestName), append(manBytes, '\n')); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	if _, err := Open(dir); err == nil || !strings.Contains(err.Error(), "requires manifest min_reader_version") {
		t.Fatalf("Open accepted core v4 + manifest v3 mismatch, err = %v", err)
	}
	if _, err := OpenWithOptions(dir, OpenOptions{LazyEvidence: true, LazyLedgers: true}); err == nil || !strings.Contains(err.Error(), "requires manifest min_reader_version") {
		t.Fatalf("OpenWithOptions accepted core v4 + manifest v3 mismatch, err = %v", err)
	}
	if _, err := verifySplitStateStreaming(dir, filepath.Join(dir, "state.json"), now); err == nil || !strings.Contains(err.Error(), "requires manifest min_reader_version") {
		t.Fatalf("verifySplitStateStreaming accepted core v4 + manifest v3 mismatch, err = %v", err)
	}
}
