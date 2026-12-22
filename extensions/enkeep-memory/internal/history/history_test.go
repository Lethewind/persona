package history

import (
	"compress/gzip"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestStoreLayoutAndLogs(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(s.Root()); err != nil || !fi.IsDir() {
		t.Fatalf("history root not created: %v", err)
	}
	if got := s.Path("queue.jsonl"); got != filepath.Join(dir, "history", "queue.jsonl") {
		t.Fatalf("Path = %q", got)
	}

	// Dirty log: durable append + ordered stream + count.
	dl := s.DirtyLog()
	for i, id := range []string{"chat-a", "chat-b", "chat-a"} {
		if err := dl.AppendJSON(map[string]any{"id": id, "seq": i}); err != nil {
			t.Fatal(err)
		}
	}
	var ids []string
	if err := dl.Stream(func(line []byte) error {
		var rec struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(line, &rec); err != nil {
			return err
		}
		ids = append(ids, rec.ID)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(ids) != 3 || ids[0] != "chat-a" || ids[2] != "chat-a" {
		t.Fatalf("dirty log order/content: %v", ids)
	}
	if n, _ := dl.Count(); n != 3 {
		t.Fatalf("Count = %d, want 3", n)
	}

	// Queue primitive with typed-agnostic raw records.
	q := s.QueueLog()
	if err := q.Enqueue(map[string]any{"chat": "c1", "day": "2025-06-15", "fp": "abc"}); err != nil {
		t.Fatal(err)
	}
	if err := q.Enqueue(map[string]any{"chat": "c2", "day": "2025-06-16", "fp": "def"}); err != nil {
		t.Fatal(err)
	}
	var qn int
	if err := q.Range(func(raw json.RawMessage) error {
		var rec map[string]any
		if err := json.Unmarshal(raw, &rec); err != nil {
			return err
		}
		qn++
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if qn != 2 {
		t.Fatalf("queue range saw %d, want 2", qn)
	}
	if n, _ := q.Len(); n != 2 {
		t.Fatalf("queue Len = %d, want 2", n)
	}

	// Day fingerprint monthly log uses the same primitive under dayfp/.
	fp, err := s.DayFPLog("2025-06")
	if err != nil {
		t.Fatal(err)
	}
	if err := fp.AppendJSON(map[string]any{"chat": "c1", "day": "2025-06-15", "lines": 12}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DayFPLog("2025/06"); err != ErrBadMonth {
		t.Fatalf("bad month should be ErrBadMonth, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.Root(), "dayfp", "2025-06.jsonl")); err != nil {
		t.Fatalf("dayfp file missing: %v", err)
	}
}

func TestAppendOnlyLogMissingAndTornTail(t *testing.T) {
	dir := t.TempDir()
	l := NewAppendOnlyLog(filepath.Join(dir, "nested", "log.jsonl"))
	// Missing file streams as empty.
	if err := l.Stream(func([]byte) error { t.Fatal("no lines expected"); return nil }); err != nil {
		t.Fatal(err)
	}
	if repaired, err := l.RepairTornTail(); err != nil || repaired {
		t.Fatalf("repair missing log: repaired=%v err=%v", repaired, err)
	}
	if err := l.AppendJSON(map[string]string{"k": "v1"}); err != nil {
		t.Fatal(err)
	}
	// Simulate a crashed append: a partial line without newline.
	f, err := os.OpenFile(l.Path(), os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"k":"v2","partial":`); err != nil {
		t.Fatal(err)
	}
	_ = f.Sync()
	_ = f.Close()
	repaired, err := l.RepairTornTail()
	if err != nil || !repaired {
		t.Fatalf("torn tail repair: repaired=%v err=%v", repaired, err)
	}
	var keys []string
	if err := l.Stream(func(line []byte) error {
		var rec map[string]string
		if err := json.Unmarshal(line, &rec); err != nil {
			return err
		}
		keys = append(keys, rec["k"])
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 || keys[0] != "v1" {
		t.Fatalf("after repair keys = %v, want [v1]", keys)
	}
	// Repair is idempotent on a clean file.
	if repaired, _ := l.RepairTornTail(); repaired {
		t.Fatal("second repair should be a no-op")
	}
}

func TestWatermarkStoreAtomicRoundTripAndConcurrentUpdate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "watermark.json")
	w := NewWatermarkStore(path)
	m, err := w.Load()
	if err != nil || len(m) != 0 {
		t.Fatalf("empty load: m=%v err=%v", m, err)
	}
	if err := w.Save(map[string]ChatWatermark{
		"chat-a": {Messages: 42, LastAt: "2025-06-15T10:00:00Z", CheckedAt: "2026-12-05T01:00:00Z"},
	}); err != nil {
		t.Fatal(err)
	}
	got, ok, err := w.Get("chat-a")
	if err != nil || !ok || got.Messages != 42 {
		t.Fatalf("Get chat-a: %+v ok=%v err=%v", got, ok, err)
	}
	// Update modifies and then deletes on zero value.
	if err := w.Update("chat-a", func(cur ChatWatermark) ChatWatermark {
		cur.Messages = 43
		return cur
	}); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := w.Get("chat-a"); got.Messages != 43 {
		t.Fatalf("update lost: %+v", got)
	}
	if err := w.Update("chat-a", func(ChatWatermark) ChatWatermark { return ChatWatermark{} }); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := w.Get("chat-a"); ok {
		t.Fatal("zero-value update should delete the watermark")
	}

	// Concurrent increments on one chat are serialized by the store mutex + atomic rewrite.
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = w.Update("chat-n", func(cur ChatWatermark) ChatWatermark {
				cur.Messages++
				return cur
			})
		}()
	}
	wg.Wait()
	got, ok, err = w.Get("chat-n")
	if err != nil || !ok || got.Messages != 20 {
		t.Fatalf("concurrent increments: %+v ok=%v err=%v", got, ok, err)
	}
	// The file is valid JSON after all atomic rewrites.
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]ChatWatermark
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatalf("watermark file not valid JSON: %v", err)
	}
}

func TestMonthlyRawArchiveAppendMembersAndStream(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.RawArchive()
	if err != nil {
		t.Fatal(err)
	}
	entries := []RawEntry{
		{Key: "k1", Chat: "chats/c1", Day: "2025-06-15", At: "2026-12-05T01:10:00Z", Step: "daily", Text: "synthetic english answer one"},
		{Key: "k2", Chat: "chats/c1", Day: "2025-06-16", At: "2026-12-05T01:11:00Z", Step: "daily", Text: "synthetic english answer two"},
		{Key: "k3", Chat: "chats/c2", Day: "2024-01-02", At: "2026-12-05T01:12:00Z", Step: "daily", Text: "older archive entry"},
	}
	// Two appends to the same month create two gzip members; one to another month.
	if err := a.Append("2025-06", entries[0]); err != nil {
		t.Fatal(err)
	}
	if err := a.Append("2025-06", entries[1]); err != nil {
		t.Fatal(err)
	}
	if err := a.Append("2024-01", entries[2]); err != nil {
		t.Fatal(err)
	}
	if err := a.Append("bad", RawEntry{}); err != ErrBadMonth {
		t.Fatalf("bad month err=%v want ErrBadMonth", err)
	}
	months, err := a.Months()
	if err != nil || len(months) != 2 || months[0] != "2024-01" || months[1] != "2025-06" {
		t.Fatalf("months = %v err=%v", months, err)
	}
	if n, _ := a.CountMonth("2025-06"); n != 2 {
		t.Fatalf("2025-06 count = %d, want 2 (multi-member read)", n)
	}
	var got []string
	if err := a.StreamMonth("2025-06", func(e RawEntry) error {
		got = append(got, e.Key+":"+e.Text)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != "k1:synthetic english answer one" || got[1] != "k2:synthetic english answer two" {
		t.Fatalf("streamed entries: %v", got)
	}
	// The archive file must be a valid gzip stream (first member header) and standard
	// gzip readers see both concatenated members.
	p := filepath.Join(a.Dir(), "2025-06.jsonl.gz")
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatalf("not a gzip file: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	// Missing month streams empty.
	if err := a.StreamMonth("2030-01", func(RawEntry) error { t.Fatal("unexpected entry"); return nil }); err != nil {
		t.Fatal(err)
	}
}

func TestDigestKeyLogAppendHasAndCount(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	l, err := s.DigestKeys()
	if err != nil {
		t.Fatal(err)
	}
	recs := []DigestKeyRecord{
		{Key: "digest-aaa", Chat: "chats/c1", Day: "2025-06-15", StoredAt: "2026-12-05T01:20:00Z", Bytes: 1234},
		{Key: "digest-bbb", Chat: "chats/c1", Day: "2025-06-16", StoredAt: "2026-12-05T01:21:00Z", Bytes: 2345},
		{Key: "digest-ccc", Chat: "chats/c2", Day: "2024-01-02", Month: "2024-01", StoredAt: "2026-12-05T01:22:00Z"},
	}
	for _, r := range recs {
		if err := l.Append(r); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Append(DigestKeyRecord{Key: "x", Day: "not-a-day"}); err != ErrBadMonth {
		t.Fatalf("derived bad month: %v", err)
	}
	months, err := l.Months()
	if err != nil || len(months) != 2 {
		t.Fatalf("months = %v err=%v", months, err)
	}
	for _, key := range []string{"digest-aaa", "digest-bbb", "digest-ccc"} {
		ok, err := l.HasKey(key)
		if err != nil || !ok {
			t.Fatalf("HasKey(%s) = %v err=%v", key, ok, err)
		}
	}
	ok, err := l.HasKey("digest-missing")
	if err != nil || ok {
		t.Fatalf("missing key: ok=%v err=%v", ok, err)
	}
	if n, err := l.Count(); err != nil || n != 3 {
		t.Fatalf("Count = %d err=%v, want 3", n, err)
	}
	// The 2025-06 log carries the derived month and both records in order.
	var keys []string
	if err := l.StreamMonth("2025-06", func(r DigestKeyRecord) error {
		if r.Month != "2025-06" {
			t.Errorf("record month not normalized: %q", r.Month)
		}
		keys = append(keys, r.Key)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(keys) != 2 || keys[0] != "digest-aaa" || keys[1] != "digest-bbb" {
		t.Fatalf("2025-06 keys: %v", keys)
	}
}
