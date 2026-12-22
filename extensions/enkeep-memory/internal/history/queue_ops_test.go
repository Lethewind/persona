package history

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func testTypedQueue(t *testing.T) (*TypedQueue, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	return NewTypedQueue(s.QueueLog()), s.Path("queue.jsonl")
}

func qItem(chat, day, fp, batch string) QueueItem {
	return QueueItem{Chat: chat, Day: day, Fingerprint: fp, Era: EraHistory, Source: "synthetic", Batch: batch}
}

func TestTypedQueueDedupScheduleAckSkipCompact(t *testing.T) {
	q, path := testTypedQueue(t)

	i1 := qItem("c1", "2025-06-15", "fp-1", "b1")
	added, err := q.EnqueueIfNew(i1)
	if err != nil || !added {
		t.Fatalf("enqueue i1: added=%v err=%v", added, err)
	}
	// Identical (chat, day, fp) pending -> suppressed.
	added, err = q.EnqueueIfNew(i1)
	if err != nil || added {
		t.Fatalf("duplicate must be suppressed: added=%v err=%v", added, err)
	}
	// Same chat/day but a new fingerprint -> distinct item.
	i2 := qItem("c1", "2025-06-15", "fp-2", "b1")
	if added, err := q.EnqueueIfNew(i2); err != nil || !added {
		t.Fatalf("new fp enqueue: added=%v err=%v", added, err)
	}
	i3 := qItem("c2", "2025-06-14", "fp-3", "b1")
	if added, err := q.EnqueueIfNew(i3); err != nil || !added {
		t.Fatalf("c2 enqueue: added=%v err=%v", added, err)
	}

	pending, err := q.Pending()
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 3 {
		t.Fatalf("pending = %d, want 3", len(pending))
	}
	if pending[0].Kind != QueueKindEnqueued || pending[0].EnqueuedAt == "" {
		t.Fatalf("envelope defaults not applied: %+v", pending[0])
	}

	// Newest-day-first stable scheduling.
	batch, err := q.DequeueBatch(2)
	if err != nil {
		t.Fatal(err)
	}
	if len(batch) != 2 || batch[0].Fingerprint != "fp-1" || batch[1].Fingerprint != "fp-2" {
		t.Fatalf("DequeueBatch(2) order = %+v", batch)
	}
	all, err := q.DequeueBatch(0)
	if err != nil {
		t.Fatal(err)
	}
	if all[0].Day != "2025-06-15" || all[2].Day != "2025-06-14" {
		t.Fatalf("full dequeue order wrong: %+v", all)
	}

	// Ack i1 removes exactly that key.
	if err := q.Ack(i1); err != nil {
		t.Fatal(err)
	}
	if n, _ := q.PendingCount(); n != 2 {
		t.Fatalf("after ack pending = %d, want 2", n)
	}
	// Skip i3 with a reason.
	if err := q.Skip(i3, "outside lane scope"); err != nil {
		t.Fatal(err)
	}
	if n, _ := q.PendingCount(); n != 1 {
		t.Fatalf("after skip pending = %d, want 1", n)
	}
	remaining, _ := q.Pending()
	if remaining[0].Fingerprint != "fp-2" {
		t.Fatalf("remaining = %+v", remaining)
	}

	// Compaction rewrites the log to one enqueue line per pending key.
	kept, err := q.Compact()
	if err != nil {
		t.Fatal(err)
	}
	if kept != 1 {
		t.Fatalf("compact kept = %d, want 1", kept)
	}
	if lines, err := os.ReadFile(path); err != nil {
		t.Fatal(err)
	} else if countLines(string(lines)) != 1 {
		t.Fatalf("compacted queue must have 1 line, got %d", countLines(string(lines)))
	}
	if n, _ := q.PendingCount(); n != 1 {
		t.Fatalf("pending after compact = %d, want 1", n)
	}

	// An acked key can be enqueued again (terminal event closed the cycle).
	if added, err := q.EnqueueIfNew(i1); err != nil || !added {
		t.Fatalf("re-enqueue after ack: added=%v err=%v", added, err)
	}
	if n, _ := q.PendingCount(); n != 2 {
		t.Fatalf("pending after re-enqueue = %d, want 2", n)
	}
}

func TestTypedQueueEnqueueSuperseding(t *testing.T) {
	q, path := testTypedQueue(t)
	old := qItem("c1", "2025-06-15", "fp-old", "b1")
	newFP := qItem("c1", "2025-06-15", "fp-new", "b1")
	otherDay := qItem("c1", "2025-06-14", "fp-day", "b1")
	if added, err := q.EnqueueIfNew(old); err != nil || !added {
		t.Fatalf("enqueue old: added=%v err=%v", added, err)
	}
	if added, err := q.EnqueueIfNew(otherDay); err != nil || !added {
		t.Fatalf("enqueue other day: added=%v err=%v", added, err)
	}

	// A newer fingerprint for the same (chat, day) supersedes the old pending item.
	added, superseded, err := q.EnqueueSuperseding(newFP)
	if err != nil || !added || superseded != 1 {
		t.Fatalf("supersede enqueue: added=%v superseded=%d err=%v", added, superseded, err)
	}
	pending, err := q.Pending()
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 2 {
		t.Fatalf("pending = %d, want 2 (new fp for 06-15 + 06-14)", len(pending))
	}
	byDayFP := map[string]string{}
	for _, it := range pending {
		byDayFP[it.Day] = it.Fingerprint
	}
	if byDayFP["2025-06-15"] != "fp-new" {
		t.Fatalf("06-15 must keep only the newest fingerprint: %+v", byDayFP)
	}
	if byDayFP["2025-06-14"] != "fp-day" {
		t.Fatalf("other day must be untouched: %+v", byDayFP)
	}
	// The log must contain a durable superseded skip event for the old fingerprint.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"reason":"superseded"`) || !strings.Contains(string(raw), "fp-old") {
		t.Fatalf("superseded skip event for fp-old missing from queue log:\n%s", raw)
	}
	// Re-enqueueing the exact same new fingerprint is a no-op (no extra supersede).
	added, superseded, err = q.EnqueueSuperseding(newFP)
	if err != nil || added || superseded != 0 {
		t.Fatalf("identical fp must dedup: added=%v superseded=%d err=%v", added, superseded, err)
	}
	if n, _ := q.PendingCount(); n != 2 {
		t.Fatalf("pending count after dedup = %d, want 2", n)
	}
	// Compaction leaves exactly the two latest pending enqueue records.
	kept, err := q.Compact()
	if err != nil {
		t.Fatal(err)
	}
	if kept != 2 {
		t.Fatalf("compact kept=%d, want 2", kept)
	}
}

func TestTypedQueueRepairTornTail(t *testing.T) {
	q, path := testTypedQueue(t)
	if _, err := q.EnqueueIfNew(qItem("c1", "2025-06-15", "fp-1", "b")); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte(`{"chat":"c2","day":"2025-06-1`)); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	repaired, err := q.RepairTornTail()
	if err != nil || !repaired {
		t.Fatalf("repair = %v,%v", repaired, err)
	}
	pending, err := q.Pending()
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].Chat != "c1" {
		t.Fatalf("after repair pending = %+v", pending)
	}
}

func TestTypedQueueConcurrentRace(t *testing.T) {
	q, _ := testTypedQueue(t)
	const goroutines = 8
	const perG = 40
	var enqueued, acked int64
	var wg sync.WaitGroup

	// Writers: unique (chat, day, fp) keys, a deterministic subset acked, plus readers.
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < perG; i++ {
				item := qItem("chat-"+strconv.Itoa(g), "2025-06-15", "fp-"+strconv.Itoa(i), "race-batch")
				added, err := q.EnqueueIfNew(item)
				if err != nil {
					t.Errorf("enqueue: %v", err)
					return
				}
				if !added {
					t.Errorf("unique item must be enqueued")
					return
				}
				atomic.AddInt64(&enqueued, 1)
				if i%3 == 0 {
					if err := q.Ack(item); err != nil {
						t.Errorf("ack: %v", err)
						return
					}
					atomic.AddInt64(&acked, 1)
				}
				if _, err := q.Pending(); err != nil {
					t.Errorf("pending: %v", err)
					return
				}
				if _, err := q.DequeueBatch(5); err != nil {
					t.Errorf("dequeue: %v", err)
					return
				}
			}
		}(g)
	}
	// A compactor racing the writers exercises the mutex + atomic rewrite path.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 10; i++ {
			if _, err := q.Compact(); err != nil {
				t.Errorf("compact: %v", err)
				return
			}
		}
	}()
	// Pure readers that never mutate.
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				if _, err := q.Pending(); err != nil {
					t.Errorf("reader pending: %v", err)
					return
				}
				if _, err := q.DequeueBatch(3); err != nil {
					t.Errorf("reader dequeue: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()

	// After all goroutines join, one final compaction must preserve exactly the set of
	// unique enqueued keys minus the acked keys (compaction never changes the pending set).
	kept, err := q.Compact()
	if err != nil {
		t.Fatal(err)
	}
	wantPending := int(enqueued - acked)
	if kept != wantPending {
		t.Fatalf("final compact kept=%d, want %d (enqueued=%d acked=%d)", kept, wantPending, enqueued, acked)
	}
	n, err := q.PendingCount()
	if err != nil {
		t.Fatal(err)
	}
	if n != wantPending {
		t.Fatalf("PendingCount=%d want %d", n, wantPending)
	}
}

func countLines(s string) int {
	n := 0
	for _, r := range s {
		if r == '\n' {
			n++
		}
	}
	return n
}

func TestSkipPendingEraKeepsReasonAndCompactionPreservesHistory(t *testing.T) {
	q, _ := testTypedQueue(t)
	hist := qItem("bakery-hist", "2025-06-15", "fp-hist", "b1")
	current := qItem("bakery-current", "2026-03-02", "fp-current", "b1")
	current.Era = EraCurrent
	if added, err := q.EnqueueIfNew(hist); err != nil || !added {
		t.Fatalf("enqueue history: added=%v err=%v", added, err)
	}
	if added, err := q.EnqueueIfNew(current); err != nil || !added {
		t.Fatalf("enqueue current: added=%v err=%v", added, err)
	}
	skipped, err := q.SkipPendingEra(EraCurrent, SkipReasonCurrentEra)
	if err != nil || skipped != 1 {
		t.Fatalf("SkipPendingEra = %d, %v; want 1", skipped, err)
	}
	pending, err := q.Pending()
	if err != nil || len(pending) != 1 || QueueKey(pending[0].Chat, pending[0].Day, pending[0].Fingerprint) != QueueKey(hist.Chat, hist.Day, hist.Fingerprint) {
		t.Fatalf("pending after current cleanup = %+v, err=%v", pending, err)
	}

	foundReason := false
	if err := q.Queue().Range(func(raw json.RawMessage) error {
		var it QueueItem
		if err := json.Unmarshal(raw, &it); err != nil {
			return err
		}
		if it.Chat == current.Chat && it.Kind == QueueKindSkipped && it.Reason == SkipReasonCurrentEra {
			foundReason = true
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !foundReason {
		t.Fatal("distinct current-era skip reason was not retained in the event log")
	}

	// Generate enough terminal history to cross the automatic compaction threshold while
	// keeping the historical item pending. Append the synthetic records in one write so
	// the test does not pay over a thousand fsyncs.
	old := qItem("bakery-old", "2025-05-01", "fp-old", "b0")
	var bulk bytes.Buffer
	for i := 0; i < queueCompactBaselineLines+16; i++ {
		ev := old
		ev.Kind = QueueKindSkipped
		ev.Reason = "synthetic_terminal"
		b, merr := json.Marshal(ev)
		if merr != nil {
			t.Fatal(merr)
		}
		bulk.Write(b)
		bulk.WriteByte('\n')
	}
	f, err := os.OpenFile(q.Queue().Log().Path(), os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(bulk.Bytes()); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	compacted, kept, err := q.CompactIfNeeded()
	if err != nil || !compacted || kept != 1 {
		t.Fatalf("CompactIfNeeded = compacted=%v kept=%d err=%v; want true/1", compacted, kept, err)
	}
	if n, _ := q.Queue().Len(); n != 1 {
		t.Fatalf("queue lines after compaction = %d, want 1", n)
	}
	if n, _ := q.PendingCount(); n != 1 {
		t.Fatalf("pending after compaction = %d, want 1", n)
	}

	// The compacted bytes use the original JSON envelope and kind, so an older binary can
	// still replay them.
	type legacyRecord struct {
		Chat        string `json:"chat"`
		Day         string `json:"day"`
		Fingerprint string `json:"fingerprint"`
		Era         string `json:"era"`
		Kind        string `json:"kind"`
	}
	if err := q.Queue().Range(func(raw json.RawMessage) error {
		var rec legacyRecord
		if err := json.Unmarshal(raw, &rec); err != nil {
			return err
		}
		if rec.Chat != hist.Chat || rec.Day != hist.Day || rec.Fingerprint != hist.Fingerprint || rec.Kind != QueueKindEnqueued {
			t.Fatalf("compacted record is not legacy-readable: %+v", rec)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestQueueCompactionCrashWindowsKeepPending(t *testing.T) {
	q, path := testTypedQueue(t)
	items := []QueueItem{
		qItem("bakery-a", "2025-06-15", "fp-a", "b1"),
		qItem("bakery-b", "2025-06-16", "fp-b", "b1"),
		qItem("bakery-c", "2025-06-17", "fp-c", "b1"),
	}
	for _, it := range items {
		if _, err := q.EnqueueIfNew(it); err != nil {
			t.Fatal(err)
		}
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// A crash while writing the temporary file leaves a partial temp file and the original
	// queue untouched. Readers ignore temp files and still see every pending item.
	tmp := filepath.Join(filepath.Dir(path), ".tmp-jsonl-crash-simulation")
	if err := os.WriteFile(tmp, []byte(`{"chat":"partial"`), 0o600); err != nil {
		t.Fatal(err)
	}
	reopened := NewTypedQueue(NewQueue(path))
	pending, err := reopened.Pending()
	if err != nil || len(pending) != len(items) {
		t.Fatalf("pending with stale temp = %d, err=%v; want %d", len(pending), err, len(items))
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("reading with a stale temp file changed the original queue")
	}

	// A crash after the atomic rename leaves the complete compacted file: all pending
	// records are present and no terminal event is required for recovery.
	kept, err := reopened.Compact()
	if err != nil || kept != len(items) {
		t.Fatalf("Compact = %d, %v; want %d", kept, err, len(items))
	}
	pending, err = reopened.Pending()
	if err != nil || len(pending) != len(items) {
		t.Fatalf("pending after rename = %d, err=%v; want %d", len(pending), err, len(items))
	}
}

// Ensure the queue path lives under the history root as designed.
func TestTypedQueuePathUnderHistoryDir(t *testing.T) {
	q, path := testTypedQueue(t)
	if filepath.Base(path) != "queue.jsonl" {
		t.Fatalf("queue path = %q", path)
	}
	if filepath.Base(filepath.Dir(path)) != "history" {
		t.Fatalf("queue must live under history/: %q", path)
	}
	_ = q
}
