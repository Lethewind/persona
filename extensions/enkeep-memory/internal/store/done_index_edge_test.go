package store

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// writeReworkDoneFixture writes n synthetic Done lines to <dir>/done-index.jsonl and
// returns the keys in order.
func writeReworkDoneFixture(t *testing.T, dir, prefix string, n int) []string {
	t.Helper()
	path := filepath.Join(dir, "done-index.jsonl")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	bw := bufio.NewWriterSize(f, 1<<20)
	enc := json.NewEncoder(bw)
	enc.SetEscapeHTML(false)
	keys := make([]string, n)
	for i := 0; i < n; i++ {
		k := fmt.Sprintf("%s-%06d", prefix, i)
		keys[i] = k
		if err := enc.Encode(&Done{
			Key: k, Step: "daily", Chat: "chats/" + prefix, Day: "2026-11-20",
			At: "2026-12-05T01:00:00Z", Raw: "raw/" + k, Prompt: "daily/7", Ruleset: "rules/4",
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := bw.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return keys
}

func reworkReadHotKeys(t *testing.T, path string) []string {
	t.Helper()
	var keys []string
	err := streamPlainJSONL(path, func(line []byte) error {
		var d Done
		if err := json.Unmarshal(line, &d); err != nil {
			return err
		}
		keys = append(keys, d.Key)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

func reworkArchiveHasKey(t *testing.T, path, key string) bool {
	t.Helper()
	found := false
	err := streamGzipJSONL(path, func(line []byte) error {
		var d Done
		if json.Unmarshal(line, &d) == nil && d.Key == key {
			found = true
			return ErrStopStream
		}
		return nil
	})
	if err != nil && !errors.Is(err, ErrStopStream) {
		t.Fatal(err)
	}
	return found
}

// TestCompactStateClearsDoneOverlayAndDirty verifies that while an outer
// AcquireDone is held (doneRefs > 0), PutDone + CompactState + Save must not re-materialize
// the whole hot partition into st.Done, must clear doneDirty so Save/release cannot
// re-append duplicate lines, and archived keys must not be written back to the hot file.
func TestCompactStateClearsDoneOverlayAndDirty(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	st.Now = func() time.Time { return time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC) }

	st.Lock()
	defer st.Unlock()

	// Baseline inline Done (no done-index yet): recent hot, mid hot (Shown stripped), old archived.
	st.S.Done["d-recent"] = &Done{Key: "d-recent", Step: "daily", Chat: "chats/c1", Day: "2026-11-25", Shown: []int{1, 2, 3}}
	st.S.Done["d-mid"] = &Done{Key: "d-mid", Step: "daily", Chat: "chats/c1", Day: "2026-10-15", Shown: []int{4, 5}}
	st.S.Done["d-old"] = &Done{Key: "d-old", Step: "daily", Chat: "chats/c1", Day: "2026-07-10", Shown: []int{7}}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}

	rep, err := st.CompactState("2026-11-30", false)
	if err != nil {
		t.Fatal(err)
	}
	if rep.DoneArchived != 1 || rep.DoneShownStripped != 2 {
		t.Fatalf("first compact counts: archived=%d stripped=%d", rep.DoneArchived, rep.DoneShownStripped)
	}
	if len(st.S.Done) != 0 {
		t.Fatalf("after first compact S.Done len=%d, want 0", len(st.S.Done))
	}

	// Outer acquisition stays held across the second compaction.
	relOuter, err := st.AcquireDone()
	if err != nil {
		t.Fatal(err)
	}
	st.PutDone(&Done{Key: "d-new", Step: "daily", Chat: "chats/c2", Day: "2026-11-28", Shown: []int{1}})
	st.PutDone(&Done{Key: "d-hist", Step: "daily", Chat: "chats/c2", Day: "2025-01-15"})
	if len(st.doneDirty) != 2 {
		t.Fatalf("doneDirty len=%d, want 2", len(st.doneDirty))
	}

	if _, err := st.CompactState("2026-11-30", false); err != nil {
		t.Fatal(err)
	}
	// Core assertions while the outer acquisition is still held.
	if len(st.S.Done) != 0 {
		t.Fatalf("CompactState re-materialized st.Done with %d entries", len(st.S.Done))
	}
	if len(st.doneDirty) != 0 {
		t.Fatalf("doneDirty not cleared after CompactState: %d keys", len(st.doneDirty))
	}

	hotKeys := reworkReadHotKeys(t, filepath.Join(dir, "done-index.jsonl"))
	counts := map[string]int{}
	for _, k := range hotKeys {
		counts[k]++
	}
	for k, c := range counts {
		if c != 1 {
			t.Fatalf("hot key %q appears %d times in done-index.jsonl (duplicate append)", k, c)
		}
	}
	if counts["d-new"] != 1 {
		t.Fatalf("d-new missing from hot file: %v", hotKeys)
	}
	if counts["d-recent"] != 1 || counts["d-mid"] != 1 {
		t.Fatalf("baseline hot keys missing/duplicated: %v", hotKeys)
	}
	if counts["d-hist"] != 0 || counts["d-old"] != 0 {
		t.Fatalf("archived keys leaked into hot file: %v", hotKeys)
	}
	if !reworkArchiveHasKey(t, filepath.Join(dir, "archive", "done-2026-07.jsonl.gz"), "d-old") {
		t.Fatal("d-old missing from archive/done-2026-07.jsonl.gz")
	}
	if !reworkArchiveHasKey(t, filepath.Join(dir, "archive", "done-2025-01.jsonl.gz"), "d-hist") {
		t.Fatal("d-hist missing from archive/done-2025-01.jsonl.gz")
	}

	// Releasing the outer acquisition must not append the cleared dirty set.
	relOuter()
	post := map[string]int{}
	for _, k := range reworkReadHotKeys(t, filepath.Join(dir, "done-index.jsonl")) {
		post[k]++
	}
	for k, c := range post {
		if c != 1 {
			t.Fatalf("after outer release hot key %q count=%d, want 1", k, c)
		}
	}

	// Re-open and verify the effective unique set through the public query API.
	re, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer re.Close()
	for _, k := range []string{"d-recent", "d-mid", "d-new", "d-old", "d-hist"} {
		d, ok, gerr := re.DoneGet(k)
		if gerr != nil || !ok || d == nil {
			t.Fatalf("reopened DoneGet(%s) ok=%v err=%v", k, ok, gerr)
		}
	}
	n, err := re.DoneCount()
	if err != nil {
		t.Fatal(err)
	}
	if n != 5 {
		t.Fatalf("DoneCount after reopen = %d, want 5 unique keys", n)
	}
}

// TestDoneCountUnionAndArchiveDedup verifies that DoneCount is the union of overlay,
// hot spans and archive keys; archive keys duplicated across monthly segments count and
// yield once; hot keys take precedence over archive copies.
func TestDoneCountUnionAndArchiveDedup(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "archive"), 0o700); err != nil {
		t.Fatal(err)
	}
	// Hot file: hot-1, hot-2, and dup-arch (which also exists in an archive segment).
	hotPath := filepath.Join(dir, "done-index.jsonl")
	hf, err := os.Create(hotPath)
	if err != nil {
		t.Fatal(err)
	}
	henc := json.NewEncoder(hf)
	henc.SetEscapeHTML(false)
	for _, k := range []string{"hot-1", "hot-2", "dup-arch"} {
		if err := henc.Encode(&Done{Key: k, Step: "daily", Chat: "chats/hot", Day: "2026-11-20"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := hf.Close(); err != nil {
		t.Fatal(err)
	}
	seg1 := filepath.Join(dir, "archive", "done-2025-01.jsonl.gz")
	seg2 := filepath.Join(dir, "archive", "done-2025-02.jsonl.gz")
	if err := appendGzipJSONL(seg1, 2, func(i int) any {
		if i == 0 {
			return &Done{Key: "arch-only-1", Chat: "chats/a", Day: "2025-01-01"}
		}
		return &Done{Key: "arch-dup", Chat: "chats/a", Day: "2025-01-02"}
	}); err != nil {
		t.Fatal(err)
	}
	if err := appendGzipJSONL(seg2, 3, func(i int) any {
		switch i {
		case 0:
			return &Done{Key: "arch-dup", Chat: "chats/a", Day: "2025-02-02"}
		case 1:
			return &Done{Key: "arch-only-2", Chat: "chats/a", Day: "2025-02-03"}
		default:
			return &Done{Key: "dup-arch", Chat: "chats/hot", Day: "2025-02-04"}
		}
	}); err != nil {
		t.Fatal(err)
	}

	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	// Overlay-only key not present on disk yet.
	st.PutDone(&Done{Key: "ov-1", Step: "daily", Chat: "chats/ov", Day: "2026-11-28"})

	n, err := st.DoneCount()
	if err != nil {
		t.Fatal(err)
	}
	// hot: hot-1, hot-2, dup-arch (3); archive-only unique: arch-only-1, arch-dup,
	// arch-only-2 (3; arch-dup duplicated across segments counts once; dup-arch is hot);
	// overlay: ov-1 (1) => 7.
	if n != 7 {
		t.Fatalf("DoneCount = %d, want 7 (overlay+hot+deduped archive union)", n)
	}

	seen := map[string]int{}
	archDupDay := ""
	if err := st.RangeDone(func(d *Done) error {
		seen[d.Key]++
		if d.Key == "arch-dup" {
			archDupDay = d.Day
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	want := []string{"hot-1", "hot-2", "dup-arch", "arch-only-1", "arch-dup", "arch-only-2", "ov-1"}
	if len(seen) != len(want) {
		t.Fatalf("RangeDone yielded %d distinct keys %v, want %d", len(seen), seen, len(want))
	}
	for _, k := range want {
		if seen[k] != 1 {
			t.Errorf("key %q yielded %d times, want exactly 1", k, seen[k])
		}
	}
	// Latest segment (done-2025-02) must win for the cross-segment duplicate key.
	if archDupDay != "2025-02-02" {
		t.Fatalf("arch-dup resolved Day=%q, want newest-segment record 2025-02-02", archDupDay)
	}
}

// TestDoneIndexConcurrentRace verifies that concurrent DoneGet/DoneCount/RangeDone
// readers against a PutDone+flush writer must not race on the index/overlay maps. Run
// with -race in CI and on the Linux gate.
func TestDoneIndexConcurrentRace(t *testing.T) {
	dir := t.TempDir()
	keys := writeReworkDoneFixture(t, dir, "racebase", 2000)
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.ensureDoneIndex(); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	stop := make(chan struct{})
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func(seed int64) {
			defer wg.Done()
			rng := rand.New(rand.NewSource(seed))
			for {
				select {
				case <-stop:
					return
				default:
				}
				k := keys[rng.Intn(len(keys))]
				if _, ok, gerr := st.DoneGet(k); gerr != nil || !ok {
					t.Errorf("concurrent DoneGet(%s) ok=%v err=%v", k, ok, gerr)
					return
				}
				if _, cerr := st.DoneCount(); cerr != nil {
					t.Errorf("concurrent DoneCount: %v", cerr)
					return
				}
				if rerr := st.RangeDone(func(*Done) error { return nil }); rerr != nil {
					t.Errorf("concurrent RangeDone: %v", rerr)
					return
				}
			}
		}(int64(r + 1))
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			st.PutDone(&Done{
				Key: fmt.Sprintf("race-new-%04d", i), Step: "daily", Chat: "chats/racewriter",
				Day: "2026-11-28", Raw: "raw/x",
			})
			if ferr := st.flushDoneOverlayLocked(); ferr != nil {
				t.Errorf("concurrent flush: %v", ferr)
				return
			}
		}
		close(stop)
	}()
	wg.Wait()

	for i := 0; i < 200; i++ {
		k := fmt.Sprintf("race-new-%04d", i)
		ok, gerr := st.DoneHas(k)
		if gerr != nil || !ok {
			t.Fatalf("writer key %s visible=%v err=%v", k, ok, gerr)
		}
	}
}

// TestRangeDoneCallbackCanPutAndSave verifies re-entrant RangeDone callbacks: mutating the
// overlay and calling Save (which flushes and updates the index) from inside a RangeDone
// callback is safe because the scan iterates a snapshot.
func TestRangeDoneCallbackCanPutAndSave(t *testing.T) {
	dir := t.TempDir()
	writeReworkDoneFixture(t, dir, "cb", 50)
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	ran := false
	err = st.RangeDone(func(d *Done) error {
		if ran {
			return nil
		}
		ran = true
		st.PutDone(&Done{Key: "cb-mutated", Step: "daily", Chat: "chats/cb", Day: "2026-11-28"})
		return st.Save()
	})
	if err != nil {
		t.Fatalf("RangeDone callback PutDone+Save failed: %v", err)
	}
	if !ran {
		t.Fatal("RangeDone callback never ran")
	}
	ok, gerr := st.DoneHas("cb-mutated")
	if gerr != nil || !ok {
		t.Fatalf("callback-added key visible=%v err=%v", ok, gerr)
	}
	// The flushed hot file must contain the callback key exactly once.
	var found int
	for _, k := range reworkReadHotKeys(t, filepath.Join(dir, "done-index.jsonl")) {
		if k == "cb-mutated" {
			found++
		}
	}
	if found != 1 {
		t.Fatalf("cb-mutated hot lines = %d, want 1", found)
	}
}
