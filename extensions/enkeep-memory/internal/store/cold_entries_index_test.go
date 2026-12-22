package store

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func stripColdEntriesIndexForTest(t *testing.T, dir string) {
	t.Helper()
	manPath := filepath.Join(dir, ColdDirName, ColdManifestName)
	raw, err := os.ReadFile(manPath)
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var man ColdManifest
	if err := json.Unmarshal(raw, &man); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	kept := make([]ColdSegment, 0, len(man.Segments))
	for _, seg := range man.Segments {
		if seg.Kind == coldKindEntriesIndex {
			_ = os.Remove(filepath.Join(dir, ColdDirName, seg.File))
			continue
		}
		kept = append(kept, seg)
	}
	man.Segments = kept
	nb, err := json.MarshalIndent(&man, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manPath, append(nb, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestColdEntriesSparseIndex_BlocksPointLookupAndFallback(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "on")
	const asOf = "2026-12-15"
	const coldCount = 260 // spans 5 sparse blocks (64 entries/block)

	coldEntries := make([]*entry.Entry, 0, coldCount)
	wantByID := make(map[string]*entry.Entry, coldCount)
	for i := 0; i < coldCount; i++ {
		id := fmt.Sprintf("synth-sparse-%04d", i)
		e := &entry.Entry{
			ID:     id,
			Facet:  entry.Workflow,
			Kind:   entry.KindRule,
			Grain:  entry.Action,
			Status: entry.Dormant,
			Origin: entry.Behavior,
			Text:   fmt.Sprintf("Synthetic archive procedure %04d", i),
			First:  "2026-07-01",
			Last:   "2026-07-05",
			Count:  1,
		}
		if i%3 == 0 {
			e.Evidence = []entry.Evidence{{
				Source: entry.SrcChat,
				Ref:    fmt.Sprintf("chats/synth-sparse-%04d", i),
				Day:    "2026-07-05",
				N:      i + 1,
				Who:    entry.WhoSelf,
				Role:   "user",
				Quote:  fmt.Sprintf("Synthetic quote %04d", i),
			}}
		}
		coldEntries = append(coldEntries, e)
		wantByID[id] = e
	}
	st := makeColdBatchFixture(t, coldEntries, []*entry.Entry{{
		ID: "synth-sparse-hot", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
		Status: entry.Stable, Origin: entry.Behavior, Text: "Synthetic hot anchor",
		First: "2026-12-01", Last: asOf, Count: 3,
	}})

	if !st.S.HasColdEntriesIndex() {
		t.Fatal("expected Retier to persist a valid entries_index segment")
	}

	var scans atomic.Int64
	st.S.ColdScanHook = func() { scans.Add(1) }

	batch := st.S.NewColdEntryBatchLookup()
	if batch == nil {
		t.Fatal("expected non-nil ColdEntryBatchLookup")
	}
	defer batch.Close()

	// Probe across block boundaries: first, middle, last, and absent keys before/between/after.
	probeIDs := []string{
		"synth-sparse-0000",
		"synth-sparse-0063",
		"synth-sparse-0064",
		"synth-sparse-0127",
		"synth-sparse-0128",
		"synth-sparse-0259",
	}
	for _, id := range probeIDs {
		got := batch.Lookup(id)
		if got == nil {
			t.Fatalf("sparse lookup(%q) = nil, want entry", id)
		}
		want := wantByID[id]
		if got.ID != want.ID || got.Text != want.Text || !reflect.DeepEqual(got.Evidence, want.Evidence) {
			t.Fatalf("sparse lookup(%q) mismatch:\ngot:  %+v\nwant: %+v", id, got, want)
		}
	}

	// Verify sparse directory stayed compact (only ceil(260/64)=5 block keys, never 260 entries in map).
	batch.mu.Lock()
	if !batch.useSparse || len(batch.idxBlocks) != 5 || batch.offsets != nil {
		t.Fatalf("unexpected sparse index state: useSparse=%v blocks=%d offsets=%d", batch.useSparse, len(batch.idxBlocks), len(batch.offsets))
	}
	batch.mu.Unlock()

	for _, miss := range []string{"000-before-first", "synth-sparse-0063a", "synth-sparse-9999"} {
		if got := batch.Lookup(miss); got != nil {
			t.Fatalf("sparse lookup(%q) = %+v, want nil", miss, got)
		}
	}
	if scans.Load() != 0 {
		t.Fatalf("sparse point lookups triggered %d ColdScanHook calls, want 0", scans.Load())
	}

	// Single-entry ColdEntryByID must also use sparse index with 0 full scans.
	if got := st.S.ColdEntryByID("synth-sparse-0192"); got == nil || got.ID != "synth-sparse-0192" {
		t.Fatalf("ColdEntryByID sparse lookup failed: %+v", got)
	}
	if scans.Load() != 0 {
		t.Fatalf("ColdEntryByID with entries_index triggered %d ColdScanHook calls, want 0", scans.Load())
	}

	// Verify entries without evidence never even open the evidence file handle.
	batchNoEv := st.S.NewColdEntryBatchLookup()
	defer batchNoEv.Close()
	if got := batchNoEv.Lookup("synth-sparse-0001"); got == nil || len(got.Evidence) != 0 {
		t.Fatalf("expected non-evidence cold entry, got %+v", got)
	}
	batchNoEv.mu.Lock()
	evOpened := batchNoEv.evFile != nil
	batchNoEv.mu.Unlock()
	if evOpened {
		t.Fatal("evidence segment file was opened even though looked-up entry had no evidence")
	}

	// Corrupt entries_index must gracefully fall back to buildIndexLocked without failing lookups.
	cs := st.S.coldStore.(*segColdStore)
	idxPath := cs.path(cs.man.segment(coldKindEntriesIndex))
	if err := os.WriteFile(idxPath, []byte("BAD!"), 0o600); err != nil {
		t.Fatal(err)
	}
	if st.S.HasColdEntriesIndex() {
		t.Fatal("expected corrupted entries_index to fail HasColdEntriesIndex")
	}
	batchFallback := st.S.NewColdEntryBatchLookup()
	defer batchFallback.Close()
	if got := batchFallback.Lookup("synth-sparse-0128"); got == nil || got.ID != "synth-sparse-0128" {
		t.Fatalf("fallback lookup after corrupt index failed: %+v", got)
	}
	if scans.Load() != 1 {
		t.Fatalf("expected exactly 1 fallback ColdScanHook after corrupt index, got %d", scans.Load())
	}
}

func TestBackfillColdClaims_BuildsMissingColdEntriesIndexIdempotently(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "on")
	const asOf = "2026-12-14"
	const oldDay = "2026-08-05"

	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Lock()
	st.S.ActiveDays = []string{oldDay, asOf}
	c1 := makeSynthColdClaimEntry(t, "synth-idx-bf-cold-1", entry.Dormant, oldDay, "project-maple", "Cold leaf one", true)
	c2 := makeSynthColdClaimEntry(t, "synth-idx-bf-cold-2", entry.Dormant, oldDay, "project-birch", "Cold leaf two", false)
	p1 := &entry.Entry{
		ID: "synth-idx-bf-parent", Facet: entry.Workflow, Grain: entry.Class, Status: entry.Stable,
		Text: "Synthetic parent container", Members: []string{c1.ID}, First: oldDay, Last: asOf, Count: 2,
	}
	for _, e := range []*entry.Entry{c1, c2, p1} {
		st.S.Entries[e.ID] = e
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if err := st.Retier(asOf); err != nil {
		t.Fatal(err)
	}
	st.Unlock()
	_ = st.Close()

	// Strip entries_index from manifest to simulate a pre-upgrade cold generation.
	stripColdEntriesIndexForTest(t, dir)

	// 1. Dry-run reports missing index without touching disk.
	manPath := filepath.Join(dir, ColdDirName, ColdManifestName)
	manBefore, err := os.ReadFile(manPath)
	if err != nil {
		t.Fatal(err)
	}
	roSt, err := LoadHotReadOnly(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	dryRep := BackfillColdClaimsState(roSt, BackfillColdClaimsOptions{DryRun: true})
	if !dryRep.HasColdStore || dryRep.HasColdEntriesIndex || !dryRep.ColdEntriesIndexNeeded || dryRep.ColdEntriesIndexBuilt {
		t.Fatalf("unexpected dry-run index report: %+v", dryRep)
	}
	manAfterDry, _ := os.ReadFile(manPath)
	if string(manAfterDry) != string(manBefore) {
		t.Fatal("dry-run modified cold/manifest.json")
	}

	// 2. Apply atomically builds missing entries_index segment and updates manifest.
	s2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	s2.Lock()
	applyRep, err := s2.BackfillColdClaims(BackfillColdClaimsOptions{})
	s2.Unlock()
	if err != nil {
		t.Fatalf("BackfillColdClaims apply: %v", err)
	}
	if !applyRep.HasColdEntriesIndex || !applyRep.ColdEntriesIndexNeeded || !applyRep.ColdEntriesIndexBuilt {
		t.Fatalf("expected apply to build missing entries_index, got %+v", applyRep)
	}
	_ = s2.Close()

	manAfterApply, err := os.ReadFile(manPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(manAfterApply) == string(manBefore) {
		t.Fatal("expected manifest.json to include new entries_index segment")
	}

	// 3. Reopen and re-run: strictly idempotent (0 builds, 0 writes, 0 cold scans).
	s3, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s3.Close() }()
	var scans atomic.Int64
	s3.S.ColdScanHook = func() { scans.Add(1) }

	s3.Lock()
	rerunRep, err := s3.BackfillColdClaims(BackfillColdClaimsOptions{})
	s3.Unlock()
	if err != nil {
		t.Fatalf("BackfillColdClaims rerun: %v", err)
	}
	if !rerunRep.HasColdEntriesIndex || rerunRep.ColdEntriesIndexNeeded || rerunRep.ColdEntriesIndexBuilt || rerunRep.StateWritten || rerunRep.ContainersUpdated != 0 {
		t.Fatalf("expected 0-change idempotent re-run, got %+v", rerunRep)
	}
	manAfterRerun, _ := os.ReadFile(manPath)
	if string(manAfterRerun) != string(manAfterApply) {
		t.Fatal("idempotent re-run modified cold/manifest.json")
	}

	// Point lookup on the newly backfilled cold index must perform 0 full scans.
	batch := s3.S.NewColdEntryBatchLookup()
	defer batch.Close()
	if got := batch.Lookup(c2.ID); got == nil || got.ID != c2.ID {
		t.Fatalf("lookup after index backfill failed: %+v", got)
	}
	if scans.Load() != 0 {
		t.Fatalf("expected 0 ColdScanHook calls after index backfill, got %d", scans.Load())
	}
}

func TestColdEntriesSparseIndex_CorruptOverflowAndRecordCountFallback(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "on")
	const asOf = "2026-12-15"

	coldEntries := make([]*entry.Entry, 0, 8)
	for i := 0; i < 8; i++ {
		id := fmt.Sprintf("synth-corrupt-%03d", i)
		coldEntries = append(coldEntries, &entry.Entry{
			ID:     id,
			Facet:  entry.Workflow,
			Kind:   entry.KindRule,
			Grain:  entry.Action,
			Status: entry.Dormant,
			Origin: entry.Behavior,
			Text:   fmt.Sprintf("Synthetic corrupt fallback rule %03d", i),
			First:  "2026-07-01",
			Last:   "2026-07-05",
			Count:  1,
		})
	}
	st := makeColdBatchFixture(t, coldEntries, []*entry.Entry{{
		ID: "synth-corrupt-hot", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
		Status: entry.Stable, Origin: entry.Behavior, Text: "Synthetic hot anchor",
		First: "2026-12-01", Last: asOf, Count: 2,
	}})

	cs := st.S.coldStore.(*segColdStore)
	seg := cs.man.segment(coldKindEntriesIndex)
	if seg == nil {
		t.Fatal("expected entries_index segment in manifest")
	}
	idxPath := cs.path(seg)
	origBytes, err := os.ReadFile(idxPath)
	if err != nil {
		t.Fatal(err)
	}
	dirOff := int64(binary.LittleEndian.Uint64(origBytes[len(origBytes)-coldEntriesIndexFooterSize : len(origBytes)-coldEntriesIndexFooterSize+8]))

	var scans atomic.Int64
	st.S.ColdScanHook = func() { scans.Add(1) }

	// Case 1: Valid header/footer, but directory block offset overflows int64 when added to bLen.
	overflowBytes := append([]byte(nil), origBytes...)
	binary.LittleEndian.PutUint64(overflowBytes[dirOff:dirOff+8], uint64(math.MaxInt64-10))
	binary.LittleEndian.PutUint32(overflowBytes[dirOff+8:dirOff+12], 100)
	if err := os.WriteFile(idxPath, overflowBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := cs.openSparseEntriesIndex(); err == nil {
		t.Fatal("expected openSparseEntriesIndex to reject int64-overflowing block range")
	}
	batch1 := st.S.NewColdEntryBatchLookup()
	if got := batch1.Lookup("synth-corrupt-003"); got == nil || got.ID != "synth-corrupt-003" {
		batch1.Close()
		t.Fatalf("batch fallback lookup after bOff overflow failed: %+v", got)
	}
	batch1.Close()
	if got := scans.Load(); got != 1 {
		t.Fatalf("batch fallback ColdScanHook = %d, want 1", got)
	}
	// ColdEntryByID must also fall back cleanly AND record the scan via ColdScanHook
	// even though header/footer magic remained intact.
	if got := st.S.ColdEntryByID("synth-corrupt-005"); got == nil || got.ID != "synth-corrupt-005" {
		t.Fatalf("ColdEntryByID fallback lookup after directory corruption failed: %+v", got)
	}
	if got := scans.Load(); got != 2 {
		t.Fatalf("ColdEntryByID fallback ColdScanHook total = %d, want 2", got)
	}

	// Case 2: blockCount > 0 with recordCount == 0 in header.
	zeroRecBytes := append([]byte(nil), origBytes...)
	binary.LittleEndian.PutUint32(zeroRecBytes[8:12], 0)
	if err := os.WriteFile(idxPath, zeroRecBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if st.S.HasColdEntriesIndex() {
		t.Fatal("expected HasColdEntriesIndex=false when blockCount>0 and recordCount==0")
	}
	if _, _, err := cs.openSparseEntriesIndex(); err == nil {
		t.Fatal("expected openSparseEntriesIndex to reject blockCount>0 with recordCount==0")
	}
	scans.Store(0)
	batch2 := st.S.NewColdEntryBatchLookup()
	if got := batch2.Lookup("synth-corrupt-001"); got == nil || got.ID != "synth-corrupt-001" {
		batch2.Close()
		t.Fatalf("batch fallback lookup after zero recordCount failed: %+v", got)
	}
	batch2.Close()
	if got := scans.Load(); got != 1 {
		t.Fatalf("zero recordCount fallback ColdScanHook = %d, want 1", got)
	}

	// Case 3: blockCount == 0 and dirLen == 0, but recordCount != 0 (32-byte empty shell).
	origSegBytes := seg.Bytes
	t.Cleanup(func() { seg.Bytes = origSegBytes })

	emptyBadRec := make([]byte, coldEntriesIndexHeaderSize+coldEntriesIndexFooterSize)
	copy(emptyBadRec[0:4], coldEntriesIndexMagic)
	binary.LittleEndian.PutUint16(emptyBadRec[4:6], coldEntriesIndexVersion)
	binary.LittleEndian.PutUint16(emptyBadRec[6:8], coldEntriesIndexBlockTarget)
	binary.LittleEndian.PutUint32(emptyBadRec[8:12], 5) // inconsistent non-zero recordCount
	binary.LittleEndian.PutUint32(emptyBadRec[12:16], 0)
	binary.LittleEndian.PutUint64(emptyBadRec[16:24], uint64(coldEntriesIndexHeaderSize))
	binary.LittleEndian.PutUint32(emptyBadRec[24:28], 0)
	copy(emptyBadRec[28:32], coldEntriesIndexMagic)
	seg.Bytes = int64(len(emptyBadRec))
	if err := os.WriteFile(idxPath, emptyBadRec, 0o600); err != nil {
		t.Fatal(err)
	}
	if st.S.HasColdEntriesIndex() {
		t.Fatal("expected HasColdEntriesIndex=false for blockCount==0 with recordCount!=0")
	}
	if _, _, err := cs.openSparseEntriesIndex(); err == nil {
		t.Fatal("expected openSparseEntriesIndex to reject blockCount==0 with recordCount!=0")
	}

	// Case 4: blockCount == 0, dirLen == 0, recordCount == 0, but dirOff != coldEntriesIndexHeaderSize.
	emptyBadOff := make([]byte, coldEntriesIndexHeaderSize+16+coldEntriesIndexFooterSize)
	copy(emptyBadOff[0:4], coldEntriesIndexMagic)
	binary.LittleEndian.PutUint16(emptyBadOff[4:6], coldEntriesIndexVersion)
	binary.LittleEndian.PutUint16(emptyBadOff[6:8], coldEntriesIndexBlockTarget)
	binary.LittleEndian.PutUint32(emptyBadOff[8:12], 0)
	binary.LittleEndian.PutUint32(emptyBadOff[12:16], 0)
	binary.LittleEndian.PutUint64(emptyBadOff[32:40], uint64(coldEntriesIndexHeaderSize+16))
	binary.LittleEndian.PutUint32(emptyBadOff[40:44], 0)
	copy(emptyBadOff[44:48], coldEntriesIndexMagic)
	seg.Bytes = int64(len(emptyBadOff))
	if err := os.WriteFile(idxPath, emptyBadOff, 0o600); err != nil {
		t.Fatal(err)
	}
	if st.S.HasColdEntriesIndex() {
		t.Fatal("expected HasColdEntriesIndex=false for blockCount==0 with dirOff!=headerSize")
	}
	if _, _, err := cs.openSparseEntriesIndex(); err == nil {
		t.Fatal("expected openSparseEntriesIndex to reject blockCount==0 with dirOff!=headerSize")
	}

	// Case 5: writeColdEntriesIndex skips oversized entry/evidence lengths (> coldSegMaxLine).
	var buf bytes.Buffer
	if err := writeColdEntriesIndex(&buf, []coldEntriesIndexRecord{
		{id: "synth-too-big-entry", entryOff: 0, entryLen: coldSegMaxLine + 1},
		{id: "synth-too-big-ev", entryOff: 0, entryLen: 32, evOff: 0, evLen: coldSegMaxLine + 1},
		{id: "synth-valid-rec", entryOff: 0, entryLen: 64, evOff: 0, evLen: 16},
	}); err != nil {
		t.Fatalf("writeColdEntriesIndex failed: %v", err)
	}
	if gotCount := binary.LittleEndian.Uint32(buf.Bytes()[8:12]); gotCount != 1 {
		t.Fatalf("writeColdEntriesIndex recordCount = %d, want 1 (oversized lengths skipped)", gotCount)
	}

	// Case 6: corrupt blockCount > recordCount or blockCount*(dirHdr+1) > dirLen
	// must be rejected before allocating the blocks slice.
	seg.Bytes = origSegBytes
	hugeBlockBytes := append([]byte(nil), origBytes...)
	binary.LittleEndian.PutUint32(hugeBlockBytes[12:16], 0x7fffffff)
	if err := os.WriteFile(idxPath, hugeBlockBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if st.S.HasColdEntriesIndex() {
		t.Fatal("expected HasColdEntriesIndex=false for oversized blockCount")
	}
	if _, _, err := cs.openSparseEntriesIndex(); err == nil {
		t.Fatal("expected openSparseEntriesIndex to reject oversized blockCount")
	}
	// Also reject blockCount <= recordCount when blockCount*(dirHdr+1) > dirLen.
	overDirBytes := append([]byte(nil), origBytes...)
	dirLen := binary.LittleEndian.Uint32(overDirBytes[len(overDirBytes)-8 : len(overDirBytes)-4])
	badBlocks := dirLen/(coldEntriesIndexDirHdrSize+1) + 2
	binary.LittleEndian.PutUint32(overDirBytes[8:12], badBlocks+10)
	binary.LittleEndian.PutUint32(overDirBytes[12:16], badBlocks)
	if err := os.WriteFile(idxPath, overDirBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if st.S.HasColdEntriesIndex() {
		t.Fatal("expected HasColdEntriesIndex=false when blockCount*(dirHdr+1) > dirLen")
	}
	if _, _, err := cs.openSparseEntriesIndex(); err == nil {
		t.Fatal("expected openSparseEntriesIndex to reject blockCount*(dirHdr+1) > dirLen")
	}
}
