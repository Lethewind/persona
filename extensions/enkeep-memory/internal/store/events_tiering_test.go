package store

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestReadLineBounded(t *testing.T) {
	// 256 KiB single line exceeds bufio.Scanner's 64 KiB cap but must read cleanly.
	big := strings.Repeat("a", 256*1024)
	input := "short-1\n" + big + "\nlast-no-newline"
	br := bufio.NewReaderSize(strings.NewReader(input), 16*1024)

	l1, err := ReadLineBounded(br, 512*1024)
	if err != nil || string(l1) != "short-1\n" {
		t.Fatalf("line1: %q err=%v", l1, err)
	}
	l2, err := ReadLineBounded(br, 512*1024)
	if err != nil || string(l2) != big+"\n" {
		t.Fatalf("line2 len=%d err=%v", len(l2), err)
	}
	l3, err := ReadLineBounded(br, 512*1024)
	if err != nil || string(l3) != "last-no-newline" {
		t.Fatalf("line3: %q err=%v", l3, err)
	}
	if _, err := ReadLineBounded(br, 512*1024); !errors.Is(err, io.EOF) {
		t.Fatalf("expected EOF, got %v", err)
	}

	// Oversized line must return ErrEventLineTooLong cleanly.
	over := strings.Repeat("x", 2048) + "\nnext\n"
	br2 := bufio.NewReaderSize(strings.NewReader(over), 256)
	if _, err := ReadLineBounded(br2, 1024); !errors.Is(err, ErrEventLineTooLong) {
		t.Fatalf("expected ErrEventLineTooLong, got %v", err)
	}
}

func TestEventBatchRotationRecoveryAndPrune(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.SetEventRotateBytes(4096)

	st.Lock()
	st.BeginEventBatch()
	st.BeginEventBatch() // nested refcount
	// Emit 600 events in 2026-10 (triggers chunk flush at 512 + size rotation at 4 KiB).
	for i := 0; i < 600; i++ {
		if err := st.AppendEvents(entry.Event{
			V:      entry.EventVersionV2,
			At:     fmt.Sprintf("2026-10-%02dT00:%02d:%02dZ", (i%28)+1, (i/60)%60, i%60),
			Kind:   entry.EvStatus,
			Entry:  fmt.Sprintf("j-%04d", i),
			From:   "candidate",
			To:     "stable",
			Detail: "batch-test-payload-padding-0123456789",
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.EndEventBatch(); err != nil {
		t.Fatal(err)
	}
	if err := st.EndEventBatch(); err != nil {
		t.Fatal(err)
	}
	// Cross-month rollover into 2026-11.
	if err := st.AppendEvents(entry.Event{
		V:     entry.EventVersionV2,
		At:    "2026-11-02T00:00:00Z",
		Kind:  entry.EvStatus,
		Entry: "j-nov-1",
		From:  "candidate",
		To:    "stable",
	}); err != nil {
		t.Fatal(err)
	}
	st.Unlock()

	segs, err := st.EventArchiveSegments()
	if err != nil {
		t.Fatal(err)
	}
	if len(segs) < 2 {
		t.Fatalf("expected >= 2 rotated archive segments, got %d (%v)", len(segs), segs)
	}
	// Verify every segment has a valid .meta.json sidecar with SHA256Raw and v2 schema version.
	for _, seg := range segs {
		raw, err := os.ReadFile(archiveMetaPath(seg))
		if err != nil {
			t.Fatalf("missing meta sidecar for %s: %v", seg, err)
		}
		var meta EventArchiveMeta
		if err := json.Unmarshal(raw, &meta); err != nil {
			t.Fatal(err)
		}
		if meta.Lines == 0 || meta.SHA256Raw == "" || meta.GzBytes == 0 || len(meta.SchemaVersions) == 0 || meta.SchemaVersions[0] != 2 {
			t.Fatalf("unexpected meta for %s: %+v", seg, meta)
		}
	}

	// StreamEvents must yield all 601 events oldest-first across archives + active file.
	count := 0
	var lastID string
	if err := st.StreamEvents(func(ev *entry.Event) error {
		count++
		lastID = ev.Entry
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if count != 601 || lastID != "j-nov-1" {
		t.Fatalf("StreamEvents count=%d last=%q, want 601 / j-nov-1", count, lastID)
	}
	limited, err := st.EventsLimit(10)
	if err != nil || len(limited) != 10 {
		t.Fatalf("EventsLimit(10) len=%d err=%v", len(limited), err)
	}

	// Test RecoverRotatingEvents recovers an interrupted .rotating-*.jsonl file.
	rotFile := filepath.Join(dir, "events-archive", ".rotating-12345.jsonl")
	recLine := `{"v":2,"at":"2026-10-31T23:59:59Z","kind":"status","entry":"j-recovered","from":"candidate","to":"stable"}` + "\n"
	if err := os.WriteFile(rotFile, []byte(recLine), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := st.RecoverRotatingEvents(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(rotFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rotating file still exists after recovery: %v", err)
	}
	allCount := 0
	_ = st.StreamEvents(func(ev *entry.Event) error { allCount++; return nil })
	if allCount != 602 {
		t.Fatalf("expected 602 events after recovery, got %d", allCount)
	}

	// Test PruneEventArchives drops segments older than 12 months from latest archive month.
	oldTmp := filepath.Join(dir, "old-2024.jsonl")
	if err := os.WriteFile(oldTmp, []byte(`{"v":2,"at":"2024-01-10T00:00:00Z","kind":"status","entry":"j-old","to":"dormant"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldSeg, _, err := WriteEventArchiveFromFile(filepath.Join(dir, "events-archive"), oldTmp)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PruneEventArchives(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(oldSeg); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected 2024 archive segment %s to be pruned", oldSeg)
	}
}

func TestRewriteEventsActiveAndArchiveSegments(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Lock()
	// Month 1 (untouched segment).
	_ = st.AppendEvents(entry.Event{V: 2, At: "2026-09-10T00:00:00Z", Kind: entry.EvObserve, Entry: "e-keep-sep", Detail: "keep"})
	if err := st.RotateEvents(); err != nil {
		t.Fatal(err)
	}
	// Month 2 (hit segment: one kept, one dropped).
	_ = st.AppendEvents(
		entry.Event{V: 2, At: "2026-10-10T00:00:00Z", Kind: entry.EvObserve, Entry: "e-keep-oct", Detail: "keep"},
		entry.Event{V: 2, At: "2026-10-11T00:00:00Z", Kind: entry.EvObserve, Entry: "e-drop-oct", Detail: "drop"},
	)
	if err := st.RotateEvents(); err != nil {
		t.Fatal(err)
	}
	// Active month (hit active: one kept, one mutated, one dropped).
	_ = st.AppendEvents(
		entry.Event{V: 2, At: "2026-11-10T00:00:00Z", Kind: entry.EvObserve, Entry: "e-keep-nov", Detail: "keep"},
		entry.Event{V: 2, At: "2026-11-11T00:00:00Z", Kind: entry.EvObserve, Entry: "e-edit-nov", Detail: "before"},
		entry.Event{V: 2, At: "2026-11-12T00:00:00Z", Kind: entry.EvObserve, Entry: "e-drop-nov", Detail: "drop"},
	)

	segs, err := st.EventArchiveSegments()
	if err != nil || len(segs) != 2 {
		t.Fatalf("segments=%v err=%v", segs, err)
	}
	untouchedSeg := segs[0]
	hitSeg := segs[1]
	origUntouchedBytes, err := os.ReadFile(untouchedSeg)
	if err != nil {
		t.Fatal(err)
	}
	fixedTime := time.Unix(1700000000, 0)
	if err := os.Chtimes(untouchedSeg, fixedTime, fixedTime); err != nil {
		t.Fatal(err)
	}

	err = st.RewriteEvents(func(ev *entry.Event) bool {
		if strings.HasPrefix(ev.Entry, "e-drop-") {
			return false
		}
		if ev.Entry == "e-edit-nov" {
			ev.Detail = "after"
		}
		return true
	})
	st.Unlock()
	if err != nil {
		t.Fatal(err)
	}

	// Untouched segment must keep identical bytes and mtime (zero rewrite).
	afterUntouchedBytes, err := os.ReadFile(untouchedSeg)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(origUntouchedBytes, afterUntouchedBytes) {
		t.Fatal("untouched archive segment bytes changed")
	}
	if fi, err := os.Stat(untouchedSeg); err != nil || !fi.ModTime().Equal(fixedTime) {
		t.Fatalf("untouched archive segment mtime changed: %v (err=%v)", fi.ModTime(), err)
	}
	// Hit segment meta must reflect 1 remaining line.
	metaRaw, err := os.ReadFile(archiveMetaPath(hitSeg))
	if err != nil {
		t.Fatal(err)
	}
	var meta EventArchiveMeta
	if err := json.Unmarshal(metaRaw, &meta); err != nil || meta.Lines != 1 {
		t.Fatalf("hit segment meta=%+v err=%v", meta, err)
	}

	evs, err := st.Events()
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 4 {
		t.Fatalf("expected 4 remaining events, got %d: %+v", len(evs), evs)
	}
	if evs[3].Entry != "e-edit-nov" || evs[3].Detail != "after" {
		t.Fatalf("mutated event mismatch: %+v", evs[3])
	}
}

func TestStreamingRewriteMemoryBound(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Generate a ~24 MiB synthetic events.jsonl directly via streaming writer.
	evPath := filepath.Join(dir, "events.jsonl")
	f, err := os.OpenFile(evPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	bw := bufio.NewWriterSize(f, 64*1024)
	pad := strings.Repeat("synthetic-streaming-payload-", 40) // ~1.1 KiB per line
	const totalLines = 22000
	for i := 0; i < totalLines; i++ {
		id := fmt.Sprintf("e-%05d", i)
		if i%5000 == 0 {
			id = fmt.Sprintf("drop-%05d", i)
		}
		_, _ = fmt.Fprintf(bw, `{"v":2,"at":"2026-11-15T00:00:00Z","kind":"status","entry":"%s","to":"stable","detail":"%s"}`+"\n", id, pad)
	}
	if err := bw.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(evPath)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() < 20<<20 {
		t.Fatalf("expected >= 20 MiB test file, got %d bytes", fi.Size())
	}

	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)

	st.Lock()
	err = st.RewriteEvents(func(ev *entry.Event) bool {
		return !strings.HasPrefix(ev.Entry, "drop-")
	})
	st.Unlock()
	if err != nil {
		t.Fatal(err)
	}

	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)

	var retained int64
	if after.HeapAlloc > before.HeapAlloc {
		retained = int64(after.HeapAlloc - before.HeapAlloc)
	}
	if retained > 8<<20 {
		t.Fatalf("streaming RewriteEvents retained %d bytes on a %d-byte log (exceeds 8 MiB ceiling)", retained, fi.Size())
	}
	kept := 0
	if err := st.StreamEvents(func(ev *entry.Event) error {
		if strings.HasPrefix(ev.Entry, "drop-") {
			return fmt.Errorf("dropped event survived: %s", ev.Entry)
		}
		kept++
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	wantKept := totalLines - ((totalLines-1)/5000 + 1)
	if kept != wantKept {
		t.Fatalf("kept=%d, want %d", kept, wantKept)
	}
}

func TestStreamingOpenSaveCleanupAndInterning(t *testing.T) {
	dir := t.TempDir()
	// Plant orphan temp files in root and subdirs.
	for _, rel := range []string{
		".tmp-leftover-1",
		".state-tmp-leftover-2",
		".events-tmp-leftover-3",
		filepath.Join("events-archive", ".events-tmp-leftover-4"),
		filepath.Join("archive", ".tmp-leftover-5"),
	} {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("orphan"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{
		".tmp-leftover-1",
		".state-tmp-leftover-2",
		".events-tmp-leftover-3",
		filepath.Join("events-archive", ".events-tmp-leftover-4"),
		filepath.Join("archive", ".tmp-leftover-5"),
	} {
		if _, err := os.Stat(filepath.Join(dir, rel)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("orphan temp %s was not cleaned by Open()", rel)
		}
	}

	st.Lock()
	st.S.Entries["e-1"] = &entry.Entry{
		ID: "e-1", Facet: entry.Judgement, Grain: entry.Action, Status: entry.Stable,
		Origin: entry.Behavior, OriginVersion: "0.5.1", Domain: "engineering",
		Text:     "a < b & c > d",
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/team-alpha", Day: "2026-11-15", Speaker: "user", Who: "self", Quote: "q1"}},
		Flags:    []string{"fast_hot"},
	}
	st.S.Entries["e-2"] = &entry.Entry{
		ID: "e-2", Facet: entry.Judgement, Grain: entry.Action, Status: entry.Stable,
		Origin: entry.Behavior, OriginVersion: "0.5.1", Domain: "engineering",
		Text:     "second entry",
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/team-alpha", Day: "2026-11-15", Speaker: "user", Who: "self", Quote: "q2"}},
		Flags:    []string{"fast_hot"},
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	st.Unlock()

	raw, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `\u003c`) {
		t.Fatalf("streaming Save escaped HTML unexpectedly")
	}

	reopened, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	e1 := reopened.S.Entries["e-1"]
	e2 := reopened.S.Entries["e-2"]
	if e1 == nil || e2 == nil || e1.Text != "a < b & c > d" {
		t.Fatalf("unexpected reopened entries: %+v %+v", e1, e2)
	}
	// Verify unique.Make string interning shares identical backing memory across entries.
	if unsafe.StringData(e1.Evidence[0].Ref) != unsafe.StringData(e2.Evidence[0].Ref) {
		t.Fatal("expected Evidence.Ref strings to share interned backing pointer after Open()")
	}
	if unsafe.StringData(e1.Domain) != unsafe.StringData(e2.Domain) {
		t.Fatal("expected Domain strings to share interned backing pointer after Open()")
	}
}

func TestCompactStateTieringTransparencyAndScrub(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	fixedNow := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	st.Now = func() time.Time { return fixedNow }

	st.Lock()
	st.S.ActiveDays = []string{"2026-07-10", "2026-10-15", "2026-11-30"}
	// Entries: live, old retired (cold), old merged (cold), referenced retired (must stay hot), deleted (must stay hot), wrong (must stay hot).
	st.S.Entries["e-live"] = &entry.Entry{
		ID: "e-live", Facet: entry.Judgement, Grain: entry.Class, Status: entry.Stable,
		Text: "live rule", Members: []string{"e-ref-retired"}, Last: "2026-11-29", Updated: "2026-11-29T00:00:00Z",
	}
	st.S.Entries["e-ref-retired"] = &entry.Entry{
		ID: "e-ref-retired", Facet: entry.Judgement, Grain: entry.Action, Status: entry.Retired,
		Text: "referenced retired", Last: "2026-09-01", Updated: "2026-09-01T00:00:00Z",
	}
	st.S.Entries["e-cold-retired"] = &entry.Entry{
		ID: "e-cold-retired", Facet: entry.Judgement, Grain: entry.Action, Status: entry.Retired, Origin: entry.Behavior,
		Text: "old retired lark", Last: "2026-09-01", Updated: "2026-09-01T00:00:00Z",
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/lark-old", Day: "2026-09-01", Quote: "lark cold quote"}},
	}
	st.S.Entries["e-cold-merged"] = &entry.Entry{
		ID: "e-cold-merged", Facet: entry.Judgement, Grain: entry.Class, Status: entry.Retired,
		MergedInto: "e-live", Text: "old merged class", Last: "2026-09-05", Updated: "2026-09-05T00:00:00Z",
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/wechat-keep", Day: "2026-09-05", Quote: "kept cold quote"}},
	}
	st.S.Entries["e-deleted"] = &entry.Entry{
		ID: "e-deleted", Facet: entry.Judgement, Grain: entry.Action, Status: entry.Retired, Deleted: true,
		Text: "deleted stays hot", Last: "2026-08-01", Updated: "2026-08-01T00:00:00Z",
	}
	st.S.Entries["e-wrong"] = &entry.Entry{
		ID: "e-wrong", Facet: entry.Judgement, Grain: entry.Action, Status: entry.Retired,
		Text: "wrong stays hot", Last: "2026-08-01", Updated: "2026-08-01T00:00:00Z",
		Verdicts: []entry.Verdict{{Mark: "wrong", At: "2026-08-02T00:00:00Z"}},
	}

	// Done: recent <=30d (keep Shown), mid 31-90d (strip Shown), old >90d (archive).
	st.S.Done["d-recent"] = &Done{Key: "d-recent", Step: "daily", Chat: "chats/wechat-1", Day: "2026-11-25", Shown: []int{1, 2, 3}}
	st.S.Done["d-mid"] = &Done{Key: "d-mid", Step: "daily", Chat: "chats/lark-mid", Day: "2026-10-15", Shown: []int{4, 5, 6}}
	st.S.Done["d-old"] = &Done{Key: "d-old", Step: "daily", Chat: "chats/lark-old", Day: "2026-07-10", Shown: []int{7, 8}}

	// Digests: hot <=14d, cold >14d.
	st.S.Digests["dg-hot"] = &Digest{Key: "dg-hot", Chat: "chats/wechat-1", Day: "2026-11-20"}
	st.S.Digests["dg-cold"] = &Digest{Key: "dg-cold", Chat: "chats/lark-old", Day: "2026-09-10"}

	// Rejections: hot <=14d, cold >14d.
	st.S.Rejections = []Rejection{
		{Key: "d-recent", Day: "2026-11-25", Claim: "recent rejection"},
		{Key: "d-old", Day: "2026-10-01", Claim: "old lark rejection"},
	}

	// Digs: keep all non-skip + <=30d skip; archive >30d skip.
	st.S.Digs = []entry.Dig{
		{Day: "2026-08-01", Ref: "chats/wechat-1", Decision: "dig"},
		{Day: "2026-11-20", Ref: "chats/wechat-1", Decision: "skip"},
		{Day: "2026-09-01", Ref: "chats/lark-old", Decision: "skip"},
	}

	// Runs: 35 runs -> latest 30 inline, oldest 5 archived to archive/run-reports/<id>.md.
	for i := 1; i <= 35; i++ {
		repBody := fmt.Sprintf("report body %d", i)
		if i == 1 {
			repBody = "lark-secret-line\nkept-line-run-1"
		}
		st.S.Runs = append(st.S.Runs, &Run{
			ID:     fmt.Sprintf("daily-%02d", i),
			Kind:   "daily",
			Period: "2026-10-01",
			Report: repBody,
		})
	}

	// Proposals: pending old (keep), decided recent <=7d (keep), decided old >7d (archive).
	st.S.Proposals = []*Proposal{
		{ID: "K-1", Status: "pending", Created: "2026-08-01T00:00:00Z"},
		{ID: "K-2", Status: "accepted", Decided: "2026-11-26T00:00:00Z"},
		{ID: "K-3", Status: "rejected", Decided: "2026-09-01T00:00:00Z", Target: "chats/lark-old"},
	}

	// Inactive item > 60d (archive) and active item (moved to items-v3.json sidecar).
	st.S.Items["it-cold"] = &Item{ID: "it-cold", Status: "merged", LastSeen: "2026-08-01"}
	st.S.Items["it-live"] = &Item{ID: "it-live", Status: "stable", LastSeen: "2026-08-01"}

	// LegacyMemory.
	st.S.LegacyMemory = json.RawMessage(`{"entries":{"old":{"id":"old"}}}`)

	if err := st.Save(); err != nil {
		t.Fatal(err)
	}

	// Dry run must leave files untouched.
	dryRep, err := st.CompactState("2026-11-30", true)
	if err != nil {
		t.Fatal(err)
	}
	if dryRep.ColdEntriesArchived != 2 || dryRep.DoneArchived != 1 || dryRep.DoneShownStripped != 2 ||
		dryRep.DigestsArchived != 1 || dryRep.RejectionsArchived != 1 || dryRep.DigsArchived != 1 ||
		dryRep.RunReportsArchived != 5 || dryRep.ProposalsArchived != 1 || dryRep.ItemsArchived != 1 ||
		dryRep.ItemsMoved != 1 || !dryRep.LegacyMemoryArchived {
		t.Fatalf("unexpected dry report: %+v", dryRep)
	}
	if st.HasDoneIndex() {
		t.Fatal("dry run should not create done-index.jsonl")
	}
	if st.HasItemsSidecar() {
		t.Fatal("dry run should not create items-v3.json")
	}

	// Real compaction.
	rep, err := st.CompactState("2026-11-30", false)
	if err != nil {
		t.Fatal(err)
	}
	if rep.LiveEntriesBefore != 1 || rep.LiveEntriesAfter != 1 || rep.ColdEntriesArchived != 2 || rep.ItemsMoved != 1 {
		t.Fatalf("unexpected compact report: %+v", rep)
	}
	// Second compaction must be idempotent (0 newly archived records).
	rep2, err := st.CompactState("2026-11-30", false)
	if err != nil {
		t.Fatal(err)
	}
	if rep2.ColdEntriesArchived != 0 || rep2.DoneArchived != 0 || rep2.DigestsArchived != 0 || rep2.RunReportsArchived != 0 || rep2.ItemsMoved != 0 {
		t.Fatalf("second CompactState was not idempotent: %+v", rep2)
	}
	st.Unlock()

	// Re-open compacted state and verify full transparency.
	re, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	re.Now = func() time.Time { return fixedNow }
	if !re.HasDoneIndex() {
		t.Fatal("expected HasDoneIndex() == true")
	}
	if !re.HasItemsSidecar() {
		t.Fatal("expected HasItemsSidecar() == true")
	}
	if len(re.S.Done) != 0 {
		t.Fatalf("expected tiered state.json to omit Done, got %d", len(re.S.Done))
	}
	if len(re.S.Items) != 0 {
		t.Fatalf("expected tiered state.json to omit Items, got %d", len(re.S.Items))
	}
	if re.S.Entries["e-live"] == nil || re.S.Entries["e-ref-retired"] == nil || re.S.Entries["e-deleted"] == nil || re.S.Entries["e-wrong"] == nil {
		t.Fatal("hot entries missing after compaction")
	}
	if re.S.Entries["e-cold-retired"] != nil || re.S.Entries["e-cold-merged"] != nil {
		t.Fatal("cold retired/merged entries were not archived out of state.json")
	}
	if len(re.S.Runs) != 35 || re.S.Runs[0].Report != "" || re.S.Runs[34].Report == "" {
		t.Fatalf("runs tiering mismatch: len=%d r0=%q r34=%q", len(re.S.Runs), re.S.Runs[0].Report, re.S.Runs[34].Report)
	}
	if got := re.RunReport(re.S.Runs[0]); got != "lark-secret-line\nkept-line-run-1" {
		t.Fatalf("RunReport on archived run failed: %q", got)
	}

	// AcquireDone and AcquireItems transparently load sidecars and release heap on cleanup.
	re.Lock()
	relItems, err := re.AcquireItems()
	if err != nil {
		t.Fatal(err)
	}
	if len(re.S.Items) != 1 || re.S.Items["it-live"] == nil {
		t.Fatalf("AcquireItems loaded %+v, want it-live", re.S.Items)
	}
	relItems()
	if len(re.S.Items) != 0 {
		t.Fatalf("releaseItems did not free s.S.Items from heap: len=%d", len(re.S.Items))
	}
	if got, ok, err := re.LookupItem("it-live"); err != nil || !ok || got == nil || got.ID != "it-live" {
		t.Fatalf("LookupItem failed on sidecar: got=%+v ok=%v err=%v", got, ok, err)
	}
	rel, err := re.AcquireDone()
	if err != nil {
		t.Fatal(err)
	}
	// AcquireDone builds the byte-offset index without bulk-loading records
	// into S.Done; the effective set is queried through DoneGet/DoneCount.
	if n, cerr := re.DoneCount(); cerr != nil || n != 3 {
		t.Fatalf("DoneCount = %d (err=%v), want 3 effective records", n, cerr)
	}
	for _, tc := range []struct {
		key       string
		wantShown int
	}{
		{"d-recent", 3}, // hot, within 30d: Shown kept
		{"d-mid", 0},    // hot, 31-90d: Shown stripped at compaction
		{"d-old", 0},    // archived monthly gz: Shown stripped at compaction
	} {
		d, ok, gerr := re.DoneGet(tc.key)
		if gerr != nil || !ok || d == nil {
			t.Fatalf("DoneGet(%s) ok=%v err=%v", tc.key, ok, gerr)
		}
		if len(d.Shown) != tc.wantShown {
			t.Fatalf("Shown retention mismatch for %s: %v, want %d", tc.key, d.Shown, tc.wantShown)
		}
	}
	if len(re.S.Done) != 0 {
		t.Fatalf("indexed AcquireDone must not bulk-load Done into S.Done: len=%d", len(re.S.Done))
	}
	// RestoreColdEntry restores cold merged entry on demand.
	restored, err := re.RestoreColdEntry("e-cold-merged")
	if err != nil || restored == nil || re.S.Entries["e-cold-merged"] == nil {
		t.Fatalf("RestoreColdEntry failed: %v %v", restored, err)
	}
	rel()
	if len(re.S.Done) != 0 {
		t.Fatalf("releaseDone did not free s.S.Done from heap: len=%d", len(re.S.Done))
	}

	// StreamArchivedDigests and StreamArchivedRejections return archived history.
	var archDigests, archRejs int
	_ = re.StreamArchivedDigests(func(_ string, _ *Digest) error { archDigests++; return nil })
	_ = re.StreamArchivedRejections(func(r Rejection) error { archRejs++; return nil })
	if archDigests != 1 || archRejs != 1 {
		t.Fatalf("archived streams: digests=%d rejections=%d", archDigests, archRejs)
	}

	// ScrubColdArchives erases lark records across all cold files.
	fromLark := func(ref string) bool {
		_, id, _ := strings.Cut(ref, "/")
		return strings.HasPrefix(id, "lark-")
	}
	rem, _, err := re.ScrubColdArchives(fromLark, map[string]bool{"d-old": true, "d-mid": true}, []string{"lark-secret-line"}, nil)
	re.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if rem == 0 {
		t.Fatal("expected ScrubColdArchives to remove lark records")
	}
	if strings.Contains(re.RunReport(re.S.Runs[0]), "lark-secret-line") {
		t.Fatal("archived run report kept forgotten line")
	}
	if _, ok, _ := re.LoadColdEntry("e-cold-retired"); ok {
		t.Fatal("cold lark entry survived ScrubColdArchives")
	}

	// FileContainsBytes across 64 KiB boundary + EditBackupsIfContains mtime preservation.
	bigPath := filepath.Join(dir, "state.json.bak-20261101T000000Z")
	prefix := bytes.Repeat([]byte("a"), 64*1024-3)
	payload := append(prefix, []byte("needle-across-boundary-end")...)
	if err := os.WriteFile(bigPath, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	hit, err := FileContainsBytes(bigPath, []byte("needle-across-boundary"))
	if err != nil || !hit {
		t.Fatalf("FileContainsBytes across 64KiB boundary failed: hit=%v err=%v", hit, err)
	}
	fixedMtime := time.Unix(1700000000, 0)
	_ = os.Chtimes(bigPath, fixedMtime, fixedMtime)
	re.Lock()
	called := 0
	if err := re.EditBackupsIfContains([]byte("absent-needle"), func(raw []byte) ([]byte, error) {
		called++
		return raw, nil
	}); err != nil {
		t.Fatal(err)
	}
	re.Unlock()
	if called != 0 {
		t.Fatalf("EditBackupsIfContains invoked edit callback %d times for absent needle", called)
	}
	if fi, err := os.Stat(bigPath); err != nil || !fi.ModTime().Equal(fixedMtime) {
		t.Fatalf("skipped backup mtime changed: %v", fi.ModTime())
	}
}
