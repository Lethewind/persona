package history

import (
	"os"
	"testing"
	"time"
)

func TestDayFPCacheLatestAppendAndTornRepair(t *testing.T) {
	store := h2TestStore(t)
	now := time.Date(2026, 12, 5, 1, 0, 0, 0, time.UTC)

	// Pre-seed the month log with two records for one (chat, day) and one for another.
	log, err := store.DayFPLog("2025-06")
	if err != nil {
		t.Fatal(err)
	}
	first := FingerprintDay("c1", "2025-06-15", []string{"a"}, now)
	second := FingerprintDay("c1", "2025-06-15", []string{"a", "b"}, now)
	other := FingerprintDay("c2", "2025-06-15", []string{"x"}, now)
	for _, rec := range []DayFingerprint{first, other, second} {
		if err := log.AppendJSON(rec); err != nil {
			t.Fatal(err)
		}
	}
	// Simulate a crashed append leaving a partial final line.
	path := store.Path("dayfp", "2025-06.jsonl")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte(`{"chat":"c9","day":"2025-06-15","lines":`)); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	cache := NewDayFPCache(store)
	latest, ok, err := cache.Latest("c1", "2025-06-15")
	if err != nil || !ok {
		t.Fatalf("latest c1: ok=%v err=%v", ok, err)
	}
	if latest.Fingerprint != second.Fingerprint || latest.Lines != 2 {
		t.Fatalf("cache must fold to the last matching record: %+v", latest)
	}
	if _, ok, err := cache.Latest("c1", "2025-06-14"); err != nil || ok {
		t.Fatalf("missing day should be absent: ok=%v err=%v", ok, err)
	}
	if cache.RepairCount() != 1 {
		t.Fatalf("torn month log should be repaired once, got %d", cache.RepairCount())
	}
	// The repaired file must not contain the torn record and still stream the good rows.
	if n, err := log.Count(); err != nil || n != 3 {
		t.Fatalf("after repair log count = %d, err=%v; want 3 good records", n, err)
	}

	// An append through the cache is immediately visible to later Latest calls in the run.
	third := FingerprintDay("c1", "2025-06-15", []string{"a", "b", "c"}, now)
	if err := cache.Append(third); err != nil {
		t.Fatal(err)
	}
	got, ok, err := cache.Latest("c1", "2025-06-15")
	if err != nil || !ok || got.Fingerprint != third.Fingerprint {
		t.Fatalf("cache append must update the index: ok=%v err=%v got=%+v", ok, err, got)
	}
	// A second cache (new run) reloads the durable log including the cache append.
	cache2 := NewDayFPCache(store)
	got2, ok, err := cache2.Latest("c1", "2025-06-15")
	if err != nil || !ok || got2.Fingerprint != third.Fingerprint {
		t.Fatalf("new-run cache must reload appended record: ok=%v err=%v", ok, err)
	}
	if cache2.RepairCount() != 0 {
		t.Fatalf("clean month log needs no repair on second load, got %d", cache2.RepairCount())
	}
}

func TestNightBucketNegativeTimeNonNegative(t *testing.T) {
	// A time before the epoch must not produce a negative modulo/panic.
	old := time.Date(1969, 12, 31, 0, 0, 0, 0, time.UTC)
	b := NightBucket(old, 7)
	if b < 0 || b >= 7 {
		t.Fatalf("negative-time bucket = %d, want 0..6", b)
	}
}
