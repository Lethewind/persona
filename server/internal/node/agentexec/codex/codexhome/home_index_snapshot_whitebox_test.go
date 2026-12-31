package codexhome

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestAbsentScanKeepsShortRetryAndResetsMisses preserves the absent-home
// backoff facts the node root used to inspect directly.
func TestAbsentScanKeepsShortRetryAndResetsMisses(t *testing.T) {
	index := NewHomeIndex(0, 0, 0)
	home := filepath.Join(t.TempDir(), "not-created-yet")
	scan := func(absent bool) func(*ScanRun, int) (time.Duration, bool, bool) {
		return func(*ScanRun, int) (time.Duration, bool, bool) {
			return time.Second, true, absent
		}
	}
	ok, absent, failure := index.Scan(home, time.Now().Add(time.Second), scan(true), nil)
	if !ok || !absent || failure.Reason() != CompletedReason(true) {
		t.Fatalf("first absent scan = (%v, %v, %q)", ok, absent, failure.Reason())
	}
	index.mu.Lock()
	if misses := index.homes[home].misses; misses != 1 {
		index.mu.Unlock()
		t.Fatalf("misses after absent scan = %d, want 1", misses)
	}
	ttl := time.Until(index.homes[home].fresh)
	index.mu.Unlock()
	if ttl <= 0 || ttl > 5*time.Second {
		t.Fatalf("missing home cached for %v, want short positive retry interval", ttl)
	}
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	index.Invalidate(home)
	if ok, absent, _ := index.Scan(home, time.Now().Add(time.Second), scan(false), nil); !ok || absent {
		t.Fatalf("created home did not become readable: (%v, %v)", ok, absent)
	}
	index.mu.Lock()
	misses := index.homes[home].misses
	index.mu.Unlock()
	if misses != 0 {
		t.Fatalf("misses after directory appeared = %d, want 0", misses)
	}
}

// TestSnapshotFailureDoesNotReplaceRun keeps the observed run identity while
// classifying an in-flight refresh failure.
func TestSnapshotFailureDoesNotReplaceRun(t *testing.T) {
	index := NewHomeIndex(0, 0, 0)
	home := "/codex-home"
	run := &ScanRun{started: time.Now(), done: make(chan struct{})}
	index.homes = map[string]*homeScan{home: {ok: true, run: run}}
	failure := index.RolloutSnapshotFailure(home, time.Now(), 1, run)
	if failure.Reason() != "" {
		t.Fatalf("fresh same-run refresh classified %q", failure.Reason())
	}
	if failure.ScanRun() != run {
		t.Fatal("snapshot failure replaced the in-flight run identity")
	}
}
