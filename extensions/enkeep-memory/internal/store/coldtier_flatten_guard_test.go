package store

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func seedSyntheticColdCorpus(t *testing.T, st *Store, count int) map[string]string {
	t.Helper()
	st.S.ActiveDays = []string{"2026-11-01", "2026-12-10"}
	want := make(map[string]string, count)
	for i := 1; i <= count; i++ {
		id := fmt.Sprintf("syn-cold-%03d", i)
		txt := fmt.Sprintf("synthetic observation number %d", i)
		status := entry.Dormant
		if i%5 == 0 {
			status = entry.Stable
		}
		st.PutNewEntry(&entry.Entry{
			ID:     id,
			Facet:  entry.Workflow,
			Grain:  entry.Action,
			Text:   txt,
			Status: status,
			Origin: entry.Behavior,
			First:  "2026-10-01",
			Last:   "2026-10-15",
			Count:  1,
			Evidence: []entry.Evidence{{
				Source: entry.SrcChat,
				Ref:    "chats/synth-room",
				Day:    "2026-10-15",
				Who:    entry.WhoSelf,
				Quote:  "quote " + txt,
			}},
		})
		want[id] = txt
	}
	return want
}

// TestColdFlattenedRecoveredOnSaveWithoutLoss verifies that when a process exits after Save()
// while the cold tier was loaded (leaving state.json with MinReaderVersion==0 alongside an
// existing cold/manifest.json), reopening flags ColdFlattened() and the next coldRefs==0 Save()
// or RetierIfNeededLocked() cleanly restores the tiered cold boundary with zero entry loss.
func TestColdFlattenedRecoveredOnSaveWithoutLoss(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "force")
	dir := t.TempDir()

	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	want := seedSyntheticColdCorpus(t, st, 25)
	if err := st.Save(); err != nil {
		t.Fatalf("Save seed: %v", err)
	}
	if err := st.Retier("2026-12-10"); err != nil {
		t.Fatalf("Retier initial: %v", err)
	}
	if st.ColdLoaded() {
		t.Fatal("expected cold tier unloaded after initial Retier")
	}

	// Simulate an interrupted pass that loaded cold and saved flattened state.json without re-tiering.
	rel, err := st.AcquireCold()
	if err != nil {
		t.Fatalf("AcquireCold: %v", err)
	}
	if err := st.Save(); err != nil {
		t.Fatalf("Save flattened: %v", err)
	}
	// Close without calling rel() to mimic crash/interruption leaving MinReaderVersion==0 on disk.
	_ = rel
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reopened.Close()

	if !reopened.ColdFlattened() {
		t.Fatal("expected ColdFlattened() == true after reopening flattened state alongside cold manifest")
	}
	if !reopened.NeedsColdRetier() {
		t.Fatal("expected NeedsColdRetier() == true when ColdFlattened() and coldRefs == 0")
	}

	// Safe Save() boundary with coldRefs == 0 must re-tier automatically and clear ColdFlattened.
	if err := reopened.Save(); err != nil {
		t.Fatalf("Save recover: %v", err)
	}
	if reopened.ColdFlattened() {
		t.Fatal("expected ColdFlattened() == false after Save recovery")
	}
	if reopened.ColdLoaded() {
		t.Fatal("expected ColdLoaded() == false after Save recovery")
	}
	if reopened.S.MinReaderVersion == 0 {
		t.Fatal("expected MinReaderVersion > 0 after Save recovery")
	}

	// Verify 100% zero entry loss across hot + cold.
	rel2, err := reopened.AcquireCold()
	if err != nil {
		t.Fatalf("AcquireCold verify: %v", err)
	}
	defer rel2()
	for id, txt := range want {
		e := reopened.S.Entries[id]
		if e == nil || e.Text != txt {
			t.Fatalf("entry %s missing or altered after flatten recovery: got %+v", id, e)
		}
	}
}

// TestColdAutoRetierWhenEntriesExceedThreshold verifies that when hot entries exceed
// ColdTierMinEntries with coldRefs == 0 and no prior cold tier, Save() automatically tiers
// eligible cold entries and preserves 100% of entries.
func TestColdAutoRetierWhenEntriesExceedThreshold(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "")
	defer SetColdTierMinEntriesForTest(20)()

	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	want := seedSyntheticColdCorpus(t, st, 25)
	if err := st.Save(); err != nil {
		t.Fatalf("Save auto-retier: %v", err)
	}
	if st.ColdLoaded() {
		t.Fatal("expected Save() to auto-retier once len(Entries) >= ColdTierMinEntries")
	}
	if !st.S.HasColdStore() {
		t.Fatal("expected active cold store after auto-retier")
	}

	rel, err := st.AcquireCold()
	if err != nil {
		t.Fatalf("AcquireCold verify: %v", err)
	}
	defer rel()
	for id, txt := range want {
		e := st.S.Entries[id]
		if e == nil || e.Text != txt {
			t.Fatalf("entry %s missing or altered after auto-retier: got %+v", id, e)
		}
	}
}

// TestCompactStateWithColdUnloadedPreservesDigestBodiesAndArchivesRetiredColdEntries verifies that
// when CompactState runs with ColdLoaded() == false under LazyLedgers+LazyEvidence+SlimServeEntries,
// archived >14d cold digests keep their full Points/Items bodies, retired cold entries are archived to
// archive/entries-cold.jsonl, compacted lazy ledgers persist to disk, and ColdLoaded() returns to false.
func TestCompactStateWithColdUnloadedPreservesDigestBodiesAndArchivesRetiredColdEntries(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "force")
	dir := t.TempDir()

	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open seed: %v", err)
	}
	st.S.ActiveDays = []string{"2026-10-01", "2026-12-10"}
	st.S.Digests["chats/room-old@2026-10-01"] = &Digest{
		Chat: "chats/room-old",
		Day:  "2026-10-01",
		Key:  "dk-old",
		Points: []Point{{
			Text: "synthetic old point body",
			Evidence: []Evidence{{
				Chat:    "chats/room-old",
				Day:     "2026-10-01",
				N:       1,
				Speaker: "person:synth-a",
				Quote:   "synthetic old quote",
			}},
		}},
		Items: []string{"item-old-1"},
	}
	st.S.Digests["chats/room-new@2026-12-09"] = &Digest{
		Chat:   "chats/room-new",
		Day:    "2026-12-09",
		Key:    "dk-new",
		Points: []Point{{Text: "synthetic recent point"}},
		Items:  []string{"item-new-1"},
	}
	st.S.Rejections = append(st.S.Rejections, Rejection{
		Key: "rej-old", Class: "fact", Code: "bad", Claim: "old rejected", Day: "2026-10-01",
	})
	st.S.Proposals = append(st.S.Proposals, &Proposal{
		ID: "K-0001", Kind: "pin_fact", Status: "rejected", Created: "2026-10-01", Decided: "2026-10-02", Key: "pk-old",
	})
	st.PutNewEntry(&entry.Entry{
		ID:      "syn-retired-cold",
		Facet:   entry.Workflow,
		Grain:   entry.Action,
		Text:    "retired cold observation",
		Status:  entry.Dormant,
		Origin:  entry.Behavior,
		First:   "2026-08-01",
		Last:    "2026-08-10",
		ValidTo: "2026-08-15",
		Count:   1,
	})
	st.PutNewEntry(&entry.Entry{
		ID:     "syn-live-hot",
		Facet:  entry.Workflow,
		Grain:  entry.Action,
		Text:   "active hot observation",
		Status: entry.Stable,
		Origin: entry.Behavior,
		First:  "2026-12-01",
		Last:   "2026-12-10",
		Count:  3,
	})
	st.MarkLedgerDirty(LedgerDomainDigests, LedgerDomainRejections, LedgerDomainProposals)
	if err := st.Save(); err != nil {
		t.Fatalf("Save seed: %v", err)
	}
	if _, err := st.MigrateToSplit(SplitMigrateOptions{}); err != nil {
		t.Fatalf("MigrateToSplit: %v", err)
	}
	if err := st.Retier("2026-12-10"); err != nil {
		t.Fatalf("Retier seed: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close seed: %v", err)
	}

	lazySt, err := OpenWithOptions(dir, OpenOptions{
		LazyEvidence:      true,
		LazyLedgers:       true,
		LazyMemberSummary: true,
		SlimServeEntries:  true,
	})
	if err != nil {
		t.Fatalf("OpenWithOptions: %v", err)
	}
	if lazySt.ColdLoaded() {
		lazySt.Close()
		t.Fatal("expected ColdLoaded() == false before CompactState")
	}

	rep, err := lazySt.CompactState("2026-12-10", false)
	if err != nil {
		lazySt.Close()
		t.Fatalf("CompactState: %v", err)
	}
	if rep.DigestsArchived != 1 {
		lazySt.Close()
		t.Fatalf("DigestsArchived = %d, want 1", rep.DigestsArchived)
	}
	if rep.ColdEntriesArchived != 1 {
		lazySt.Close()
		t.Fatalf("ColdEntriesArchived = %d, want 1", rep.ColdEntriesArchived)
	}
	if lazySt.ColdLoaded() {
		lazySt.Close()
		t.Fatal("expected ColdLoaded() == false after CompactState")
	}
	if err := lazySt.Close(); err != nil {
		t.Fatalf("Close lazySt: %v", err)
	}

	// Verify archive/digests-2026-10.jsonl.gz retained full Points and Items (not empty shells).
	f, err := os.Open(filepath.Join(dir, "archive", "digests-2026-10.jsonl.gz"))
	if err != nil {
		t.Fatalf("open archived digests: %v", err)
	}
	gz, err := gzip.NewReader(f)
	if err != nil {
		f.Close()
		t.Fatalf("gzip reader: %v", err)
	}
	sc := bufio.NewScanner(gz)
	foundDigest := false
	for sc.Scan() {
		var rec ArchivedDigest
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			t.Fatalf("unmarshal archived digest: %v", err)
		}
		if rec.Key == "chats/room-old@2026-10-01" {
			foundDigest = true
			if rec.Digest == nil || len(rec.Digest.Points) != 1 || rec.Digest.Points[0].Text != "synthetic old point body" || len(rec.Digest.Items) != 1 {
				t.Fatalf("archived cold digest lost body: %+v", rec.Digest)
			}
		}
	}
	gz.Close()
	f.Close()
	if !foundDigest {
		t.Fatal("expected archived digest chats/room-old@2026-10-01 in archive/digests-2026-10.jsonl.gz")
	}

	// Verify archive/entries-cold.jsonl contains the retired cold entry.
	rawCold, err := os.ReadFile(filepath.Join(dir, "archive", "entries-cold.jsonl"))
	if err != nil {
		t.Fatalf("read entries-cold.jsonl: %v", err)
	}
	foundRetired := false
	for _, line := range bytes.Split(bytes.TrimSpace(rawCold), []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var ce entry.Entry
		if err := json.Unmarshal(line, &ce); err != nil {
			t.Fatalf("unmarshal archived cold entry: %v", err)
		}
		if ce.ID == "syn-retired-cold" {
			foundRetired = true
		}
	}
	if !foundRetired {
		t.Fatalf("expected syn-retired-cold in archive/entries-cold.jsonl, got %q", string(rawCold))
	}

	// Reopen and verify compacted ledgers persisted to disk (old digest/rejection/proposal gone).
	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen verify: %v", err)
	}
	defer reopened.Close()
	if reopened.S.Digests["chats/room-old@2026-10-01"] != nil {
		t.Fatal("archived digest still present in persisted digests ledger")
	}
	if reopened.S.Digests["chats/room-new@2026-12-09"] == nil {
		t.Fatal("recent digest missing after CompactState")
	}
	if len(reopened.S.Rejections) != 0 {
		t.Fatalf("archived rejection still present in persisted ledger: %+v", reopened.S.Rejections)
	}
	if len(reopened.S.Proposals) != 0 {
		t.Fatalf("archived proposal still present in persisted ledger: %+v", reopened.S.Proposals)
	}
}

// TestRetierWithLazyGraphFallbackUsesGraphHotIndexPersonMerges verifies that when LazyLedgers=true
// leaves st.Graph == nil, RetierIfNeededLocked falls back to st.GraphHotIndex().PersonMerges so
// people card MemberSummary matches full-Graph mode.
func TestRetierWithLazyGraphFallbackUsesGraphHotIndexPersonMerges(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "force")
	dir := t.TempDir()

	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open seed: %v", err)
	}
	st.S.ActiveDays = []string{"2026-10-01", "2026-12-10"}
	st.S.Graph = &Graph{
		Nodes: map[string]*Node{
			"n-p-1": {
				ID:     "n-p-1",
				Type:   "person",
				Name:   "Synthetic Dual",
				Refs:   []string{"people/p-primary", "people/p-alias"},
				Status: "active",
			},
		},
		Assertions: map[string]*Assertion{},
	}
	// Cold member authored by the merged alias person (reported=false direct self-statement by p-alias).
	st.PutNewEntry(&entry.Entry{
		ID:     "e-member-alias-cold",
		Facet:  entry.People,
		Grain:  entry.Action,
		Person: "person:p-alias",
		Part:   entry.PartFact,
		Text:   "handles release builds",
		Status: entry.Dormant,
		Origin: entry.Behavior,
		First:  "2026-10-01",
		Last:   "2026-10-05",
		Count:  1,
		Evidence: []entry.Evidence{{
			Source:   entry.SrcChat,
			Ref:      "chats/team",
			Day:      "2026-10-05",
			Who:      "person:p-alias",
			Quote:    "I handle release builds",
			Reported: false,
		}},
	})
	// Hot card class line owned by p-primary referencing the cold alias member.
	st.PutNewEntry(&entry.Entry{
		ID:      "e-card-primary",
		Facet:   entry.People,
		Grain:   entry.Class,
		Person:  "person:p-primary",
		Part:    entry.PartFact,
		Text:    "handles release builds",
		Status:  entry.Stable,
		Origin:  entry.Behavior,
		First:   "2026-10-01",
		Last:    "2026-12-10",
		Count:   2,
		Members: []string{"e-member-alias-cold"},
	})
	st.MarkLedgerDirty(LedgerDomainGraph)
	if err := st.Save(); err != nil {
		t.Fatalf("Save seed: %v", err)
	}
	if _, err := st.MigrateToSplit(SplitMigrateOptions{}); err != nil {
		t.Fatalf("MigrateToSplit: %v", err)
	}
	if err := st.Retier("2026-12-10"); err != nil {
		t.Fatalf("Retier full-graph control: %v", err)
	}
	ctrlMS := st.S.MemberSummaryOf(st.S.Entries["e-card-primary"])
	if ctrlMS == nil || ctrlMS.People == nil {
		st.Close()
		t.Fatalf("control MemberSummary missing People summary: %+v", ctrlMS)
	}
	if ctrlMS.People.AllReported {
		st.Close()
		t.Fatalf("control MemberSummary expected AllReported=false via graph person merge, got true")
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close seed: %v", err)
	}

	// Reopen in LazyLedgers=true mode with BuildGraphHotIndex so st.S.Graph == nil while GraphHotIndex carries PersonMerges.
	lazySt, err := OpenWithOptions(dir, OpenOptions{
		LazyEvidence:      true,
		LazyLedgers:       true,
		LazyMemberSummary: true,
		SlimServeEntries:  true,
		BuildGraphHotIndex: func(s *State) *GraphHotIndex {
			return &GraphHotIndex{PersonMerges: graphPersonMerges(s)}
		},
	})
	if err != nil {
		t.Fatalf("OpenWithOptions: %v", err)
	}
	defer lazySt.Close()

	if lazySt.S.Graph != nil {
		t.Fatal("expected lazySt.S.Graph == nil under LazyLedgers=true")
	}
	if got := graphPersonMerges(lazySt.S); len(got) != 1 {
		t.Fatalf("graphPersonMerges fallback len = %d, want 1 (%+v)", len(got), got)
	}

	// Simulate flattened state and run RetierIfNeededLocked with st.Graph == nil.
	if err := lazySt.loadColdLocked(); err != nil {
		t.Fatalf("loadColdLocked: %v", err)
	}
	lazySt.coldFlattened = true
	if retiered, err := lazySt.RetierIfNeededLocked(); err != nil || !retiered {
		t.Fatalf("RetierIfNeededLocked = (%v, %v), want (true, nil)", retiered, err)
	}
	gotMS := lazySt.S.MemberSummaryOf(lazySt.S.Entries["e-card-primary"])
	if gotMS == nil || gotMS.People == nil {
		t.Fatalf("lazy retier MemberSummary missing People summary: %+v", gotMS)
	}
	if gotMS.People.AllReported != ctrlMS.People.AllReported {
		t.Fatalf("lazy retier MemberSummary.People.AllReported = %v, want %v (lost graph person merge)", gotMS.People.AllReported, ctrlMS.People.AllReported)
	}
}
