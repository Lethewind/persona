package store

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// doneScaleN is the synthetic Done population used by the memory scale test
// (150k Done records, the scale at which the old full-table AcquireDone
// path exceeded the 320 MiB soft limit and the 240 MiB HWM budget).
const doneScaleN = 150000

// writeScaleDoneIndex writes n synthetic English Done records in the runtime JSONL
// shape to <tempdir>/done-index.jsonl and returns the directory and the keys in order.
// The content is fully synthetic.
func writeScaleDoneIndex(t *testing.T, n int) (string, []string) {
	t.Helper()
	dir := t.TempDir()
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
		// Odd multiplier keeps the 20-hex keys unique under uint64 wraparound.
		key := fmt.Sprintf("%020x", uint64(i)*0x9e3779b97f4a7c15)
		keys[i] = key
		day := fmt.Sprintf("2025-%02d-%02d", 1+(i%12), 1+(i%28))
		d := &Done{
			Key:     key,
			Step:    "daily",
			Chat:    fmt.Sprintf("chats/source-%04d/chat-%05d", i%12, i%2000),
			Day:     day,
			At:      "2026-12-05T01:00:00Z",
			Raw:     "raw/" + key,
			Prompt:  "daily/7",
			Ruleset: "rules/4",
			Tier:    "small",
		}
		if i%3 == 0 {
			d.Shown = []int{1, 2, 3}
		}
		if err := enc.Encode(d); err != nil {
			t.Fatal(err)
		}
	}
	if err := bw.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return dir, keys
}

// memSnapshot returns live heap alloc/inuse after a GC.
func memSnapshot() (alloc, inuse uint64) {
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return ms.HeapAlloc, ms.HeapInuse
}

// procRSSBytes reads VmRSS/VmHWM from /proc/self/status (Linux CI runner); zeros elsewhere.
func procRSSBytes() (rss, hwm uint64) {
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0, 0
	}
	for _, line := range strings.Split(string(b), "\n") {
		var kb uint64
		if _, err := fmt.Sscanf(line, "VmRSS:\t%d kB", &kb); err == nil {
			rss = kb * 1024
		}
		if _, err := fmt.Sscanf(line, "VmHWM:\t%d kB", &kb); err == nil {
			hwm = kb * 1024
		}
	}
	return rss, hwm
}

func mb(b uint64) float64 { return float64(b) / (1024 * 1024) }

// loadDoneFullMapLegacy is the legacy full-load AcquireDone hot-file loader: every JSONL record is
// decoded into a map[string]*Done and kept live. It exists only as the comparison
// baseline for the scale probe.
func loadDoneFullMapLegacy(path string) (map[string]*Done, error) {
	loaded := map[string]*Done{}
	err := streamPlainJSONL(path, func(line []byte) error {
		var d Done
		if err := json.Unmarshal(line, &d); err != nil {
			return err
		}
		if d.Key != "" {
			loaded[d.Key] = &d
		}
		return nil
	})
	return loaded, err
}

// TestDoneIndex150kScale is the always-on scale correctness + bounded-heap test for the
// Done byte-offset index. The strict memory thresholds apply to the non-race build; under -race
// the detector inflates allocations and the gate runs the non-race limit probes separately.
func TestDoneIndex150kScale(t *testing.T) {
	dir, keys := writeScaleDoneIndex(t, doneScaleN)
	st := &Store{Dir: dir, S: &State{Done: map[string]*Done{}}}

	beforeAlloc, beforeInuse := memSnapshot()
	idx, err := st.ensureDoneIndex()
	if err != nil {
		t.Fatal(err)
	}
	if len(idx.spans) != doneScaleN {
		t.Fatalf("index spans = %d, want %d", len(idx.spans), doneScaleN)
	}
	afterIndexAlloc, afterIndexInuse := memSnapshot()

	// Spot-check point reads across the whole key range (deterministic strides plus the
	// first/last keys), verifying the offset spans decode the right records.
	checks := []int{0, 1, 2, doneScaleN / 2, doneScaleN - 2, doneScaleN - 1}
	for _, i := range checks {
		d, ok, gerr := st.DoneGet(keys[i])
		if gerr != nil || !ok || d == nil {
			t.Fatalf("DoneGet(%d) ok=%v err=%v", i, ok, gerr)
		}
		if d.Key != keys[i] {
			t.Fatalf("DoneGet(%d) key=%q want %q", i, d.Key, keys[i])
		}
		if want := fmt.Sprintf("chats/source-%04d/chat-%05d", i%12, i%2000); d.Chat != want {
			t.Fatalf("DoneGet(%d) chat=%q want %q", i, d.Chat, want)
		}
		if i%3 == 0 && len(d.Shown) != 3 {
			t.Fatalf("DoneGet(%d) Shown=%v want 3", i, d.Shown)
		}
	}
	if n, cerr := st.DoneCount(); cerr != nil || n != doneScaleN {
		t.Fatalf("DoneCount = %d err=%v", n, cerr)
	}
	_, afterLookupsInuse := memSnapshot()
	rss, hwm := procRSSBytes()
	t.Logf("150k Done index: heap_alloc %.1f->%.1f MiB (delta %.1f), heap_inuse index %.1f / after lookups %.1f MiB, RSS %.1f HWM %.1f MiB",
		mb(beforeAlloc), mb(afterIndexAlloc), mb(afterIndexAlloc-beforeAlloc),
		mb(afterIndexInuse), mb(afterLookupsInuse), mb(rss), mb(hwm))

	if !raceEnabled {
		// The index itself (key->span map) must stay well under a 96 MiB heap-inuse
		// delta at 150k records — versus the full record map which decodes and retains
		// every Done struct. The process-wide 240 MiB HWM budget is checked by the
		// isolated DONE_SCALE_MODE probe (one phase per process).
		if delta := afterIndexInuse - beforeInuse; delta > 96<<20 {
			t.Fatalf("offset index heap-inuse delta = %.1f MiB, want < 96 MiB", mb(delta))
		}
	}
}

// TestDoneIndex150kMemoryProbe runs one memory mode in a dedicated process so RSS HWM is
// not contaminated by the other phase. Select with DONE_SCALE_MODE=old|new:
//
//	DONE_SCALE_MODE=old go test -run '^TestDoneIndex150kMemoryProbe$' -v ./internal/store/
//	DONE_SCALE_MODE=new go test -run '^TestDoneIndex150kMemoryProbe$' -v ./internal/store/
//
// It prints a machine-readable DONE_SCALE_RESULT line for scale verification.
func TestDoneIndex150kMemoryProbe(t *testing.T) {
	mode := os.Getenv("DONE_SCALE_MODE")
	if mode == "" {
		t.Skip("set DONE_SCALE_MODE=old|new to run the isolated memory probe")
	}
	if mode != "old" && mode != "new" {
		t.Fatalf("DONE_SCALE_MODE must be old or new, got %q", mode)
	}
	dir, keys := writeScaleDoneIndex(t, doneScaleN)
	path := filepath.Join(dir, "done-index.jsonl")

	beforeAlloc, _ := memSnapshot()
	var rss, hwm uint64
	var extra string

	if mode == "old" {
		loaded, err := loadDoneFullMapLegacy(path)
		if err != nil {
			t.Fatal(err)
		}
		if len(loaded) != doneScaleN {
			t.Fatalf("legacy map entries = %d", len(loaded))
		}
		runtime.GC()
		afterAlloc, afterInuse := memSnapshot()
		rss, hwm = procRSSBytes()
		extra = fmt.Sprintf("map_entries=%d", len(loaded))
		// Keep the full map alive until the stats are printed.
		_ = loaded[keys[0]]
		fmt.Printf("DONE_SCALE_RESULT mode=old n=%d heap_alloc_before_mib=%.2f heap_alloc_after_mib=%.2f heap_alloc_delta_mib=%.2f heap_inuse_after_mib=%.2f rss_mib=%.2f hwm_mib=%.2f %s\n",
			doneScaleN, mb(beforeAlloc), mb(afterAlloc), mb(afterAlloc-beforeAlloc), mb(afterInuse), mb(rss), mb(hwm), extra)
		return
	}

	st := &Store{Dir: dir, S: &State{Done: map[string]*Done{}}}
	idx, err := st.ensureDoneIndex()
	if err != nil {
		t.Fatal(err)
	}
	if len(idx.spans) != doneScaleN {
		t.Fatalf("index spans = %d", len(idx.spans))
	}
	// Exercise every key through the production point-query path.
	for i, key := range keys {
		d, ok, gerr := st.DoneGet(key)
		if gerr != nil || !ok || d == nil || d.Key != key {
			t.Fatalf("new probe lookup %d failed: ok=%v err=%v", i, ok, gerr)
		}
	}
	runtime.GC()
	afterAlloc, afterInuse := memSnapshot()
	rss, hwm = procRSSBytes()
	extra = fmt.Sprintf("index_spans=%d lookups=%d", len(idx.spans), len(keys))
	fmt.Printf("DONE_SCALE_RESULT mode=new n=%d heap_alloc_before_mib=%.2f heap_alloc_after_mib=%.2f heap_alloc_delta_mib=%.2f heap_inuse_after_mib=%.2f rss_mib=%.2f hwm_mib=%.2f %s\n",
		doneScaleN, mb(beforeAlloc), mb(afterAlloc), mb(afterAlloc-beforeAlloc), mb(afterInuse), mb(rss), mb(hwm), extra)
}
