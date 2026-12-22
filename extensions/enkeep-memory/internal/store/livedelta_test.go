package store

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestLiveDeltaFilePermsSingleLineAndIdempotentDedup(t *testing.T) {
	dir := t.TempDir()
	ld, repaired, err := OpenLiveDelta(dir)
	if err != nil || repaired {
		t.Fatalf("OpenLiveDelta: repaired=%v err=%v", repaired, err)
	}

	ev1 := LiveDeltaEvent{
		Kind:            LiveDeltaMarkWrong,
		At:              "2026-12-02T10:00:00Z",
		Day:             "2026-12-02",
		TargetIDs:       []string{"i-synth-01"},
		EvidenceIDs:     []string{"i-synth-01"},
		TextFingerprint: "Always run synthetic checks with newlines\nstripped safely",
		MarkedBy:        "assistant",
		Reason:          "synthetic test reason\nline two",
	}
	a1, inserted, err := ld.Append(ev1)
	if err != nil || !inserted || a1.EventID == "" || a1.Seq != 1 {
		t.Fatalf("first append: ev=%+v inserted=%v err=%v", a1, inserted, err)
	}
	// Duplicate EventID must be an idempotent no-op.
	_, insertedDup, err := ld.Append(a1)
	if err != nil || insertedDup {
		t.Fatalf("duplicate append should be skipped: inserted=%v err=%v", insertedDup, err)
	}

	ev2 := LiveDeltaEvent{
		Kind:     LiveDeltaFastSeen,
		At:       "2026-12-02T10:01:00Z",
		Day:      "2026-12-02",
		RunID:    "fast-2026-12-02-1",
		FastSeen: map[string]int{"chats/persona-alpha@2026-12-02": 4},
	}
	a2, inserted2, err := ld.Append(ev2)
	if err != nil || !inserted2 || a2.Seq != 2 {
		t.Fatalf("second append: ev=%+v inserted=%v err=%v", a2, inserted2, err)
	}

	path := filepath.Join(dir, LiveDeltaFile)
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat live-delta.jsonl: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("live-delta.jsonl perm = %04o, want 0600", perm)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read live-delta.jsonl: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected exactly 2 single-line JSON records, got %d: %q", len(lines), string(raw))
	}

	// TruncateThrough(1) must drop seq 1 while preserving seq 2 atomically with 0600 perms.
	rem, err := ld.TruncateThrough(1)
	if err != nil || rem != 1 {
		t.Fatalf("TruncateThrough(1): rem=%d err=%v", rem, err)
	}
	fi2, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat after partial truncate: %v", err)
	}
	if perm := fi2.Mode().Perm(); perm != 0o600 {
		t.Fatalf("perm after partial truncate = %04o, want 0600", perm)
	}
	pending, maxSeq := ld.PendingUpTo()
	if len(pending) != 1 || pending[0].EventID != a2.EventID || maxSeq != 2 {
		t.Fatalf("unexpected pending after partial truncate: %+v maxSeq=%d", pending, maxSeq)
	}

	// TruncateThrough(2) removes the remaining 1 event and removes/empties the file cleanly.
	removed2, err := ld.TruncateThrough(2)
	if err != nil || removed2 != 1 {
		t.Fatalf("TruncateThrough(2): removed=%d err=%v", removed2, err)
	}
	if rawAfter, err := os.ReadFile(path); err == nil && len(rawAfter) != 0 {
		t.Fatalf("expected removed or 0-byte file after full truncate, got %d bytes", len(rawAfter))
	} else if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read after full truncate: %v", err)
	}
}

func TestLiveDeltaTornTailAutoRepair(t *testing.T) {
	dir := t.TempDir()
	ld, repaired0, err := OpenLiveDelta(dir)
	if err != nil || repaired0 {
		t.Fatalf("OpenLiveDelta: repaired=%v err=%v", repaired0, err)
	}
	a1, _, err := ld.Append(LiveDeltaEvent{
		Kind:      LiveDeltaMarkWrong,
		At:        "2026-12-02T10:00:00Z",
		Day:       "2026-12-02",
		TargetIDs: []string{"i-valid-01"},
		MarkedBy:  "assistant",
		Reason:    "valid record before crash",
	})
	if err != nil {
		t.Fatalf("Append: %v", err)
	}

	path := filepath.Join(dir, LiveDeltaFile)
	validBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	// Simulate process crash mid-append leaving a torn half-JSON tail with no trailing newline.
	corrupt := append(bytes.Clone(validBytes), []byte(`{"event_id":"torn-tail","kind":"fast_observe","entry":{"id":"i-half`)...)
	if err := os.WriteFile(path, corrupt, 0o600); err != nil {
		t.Fatalf("WriteFile torn tail: %v", err)
	}

	reopened, repaired, err := OpenLiveDelta(dir)
	if err != nil || !repaired {
		t.Fatalf("OpenLiveDelta repair: repaired=%v err=%v", repaired, err)
	}
	pending, maxSeq := reopened.PendingUpTo()
	if len(pending) != 1 || pending[0].EventID != a1.EventID || maxSeq != 1 {
		t.Fatalf("repaired pending = %+v maxSeq=%d, want 1 event (%s)", pending, maxSeq, a1.EventID)
	}
	repairedBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile repaired: %v", err)
	}
	if !bytes.Equal(repairedBytes, validBytes) {
		t.Fatalf("repaired file mismatch:\ngot:  %q\nwant: %q", string(repairedBytes), string(validBytes))
	}
	fi, _ := os.Stat(path)
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("repaired perm = %04o, want 0600", fi.Mode().Perm())
	}
}

func TestLiveDeltaOverlayPointerStabilityAndMarkRestoreOrdering(t *testing.T) {
	dir := t.TempDir()
	ld, _, err := OpenLiveDelta(dir)
	if err != nil {
		t.Fatalf("OpenLiveDelta: %v", err)
	}
	base := &State{
		Version: Version,
		Entries: map[string]*entry.Entry{
			"i-rule-1": {
				ID:        "i-rule-1",
				Facet:     entry.Interaction,
				Grain:     entry.Action,
				Text:      "Always verify build output before merging",
				Status:    entry.Stable,
				LedgerRef: "lr-rule-1",
				Count:     2,
				Last:      "2026-12-01",
			},
		},
	}

	// Mark wrong -> entry suppressed immediately in overlay, base remains untouched.
	if _, _, err := ld.Append(LiveDeltaEvent{
		Kind:            LiveDeltaMarkWrong,
		At:              "2026-12-02T11:00:00Z",
		Day:             "2026-12-02",
		TargetIDs:       []string{"i-rule-1"},
		LedgerRef:       "lr-rule-1",
		EvidenceIDs:     []string{"i-rule-1"},
		TextFingerprint: "Always verify build output before merging",
		MarkedBy:        "assistant",
		Reason:          "false positive",
	}); err != nil {
		t.Fatalf("append mark_wrong: %v", err)
	}

	ov1, added1, restored1 := ld.OverlayState(base)
	ov2, _, _ := ld.OverlayState(base)
	if ov1 != ov2 {
		t.Fatalf("OverlayState did not return pointer-stable cached state for unchanged (base, gen)")
	}
	// Passing already-overlaid state must return itself without double-applying.
	ov3, _, _ := ld.OverlayState(ov1)
	if ov3 != ov1 {
		t.Fatalf("OverlayState(ov1) did not short-circuit on cached overlay state")
	}
	if !base.Entries["i-rule-1"].Live() {
		t.Fatalf("OverlayState mutated immutable base entry")
	}
	if ov1.Entries["i-rule-1"].Live() {
		t.Fatalf("overlay entry should be suppressed after mark_wrong")
	}
	if len(added1) != 1 || len(restored1) != 0 {
		t.Fatalf("tombstones after mark_wrong: added=%d restored=%d", len(added1), len(restored1))
	}

	// FastObserve targeting a tombstoned entry MUST NOT resurrect it in overlay.
	if _, _, err := ld.Append(LiveDeltaEvent{
		Kind:    LiveDeltaFastObserve,
		At:      "2026-12-02T11:01:00Z",
		Day:     "2026-12-02",
		FastHot: true,
		Entry: &entry.Entry{
			ID:     "i-rule-1",
			Facet:  entry.Interaction,
			Grain:  entry.Action,
			Type:   "correction",
			Text:   "Always verify build output before merging",
			Status: entry.Candidate,
			Count:  1,
		},
	}); err != nil {
		t.Fatalf("append fast_observe: %v", err)
	}
	ovBlocked, _, _ := ld.OverlayState(base)
	if ovBlocked.Entries["i-rule-1"].Live() {
		t.Fatalf("fast_observe resurrected a tombstoned entry in overlay")
	}

	// Symmetric restore clears active tombstone and restores entry visibility.
	if _, _, err := ld.Append(LiveDeltaEvent{
		Kind:            LiveDeltaRestore,
		At:              "2026-12-02T11:02:00Z",
		Day:             "2026-12-02",
		TargetIDs:       []string{"i-rule-1"},
		LedgerRef:       "lr-rule-1",
		EvidenceIDs:     []string{"i-rule-1"},
		TextFingerprint: "Always verify build output before merging",
		MarkedBy:        "user",
	}); err != nil {
		t.Fatalf("append restore: %v", err)
	}
	ovRestored, added2, restored2 := ld.OverlayState(base)
	if !ovRestored.Entries["i-rule-1"].Live() {
		t.Fatalf("restore did not re-enable entry in overlay")
	}
	if len(added2) != 0 || len(restored2) != 1 {
		t.Fatalf("tombstones after restore: added=%d restored=%d", len(added2), len(restored2))
	}
	// Primary tombstone from ledger/portrait must be canceled out by restored2 via MergeLineageTombstones.
	primaryTS := []entry.LineageTombstone{{LedgerRef: "lr-rule-1", EvidenceIDs: []string{"i-rule-1"}}}
	merged := MergeLineageTombstones(primaryTS, added2, restored2)
	if len(merged) != 0 {
		t.Fatalf("MergeLineageTombstones did not clear restored primary tombstone: %+v", merged)
	}
}

func TestFastCuePrecisionTelemetry7DayRollingWindow(t *testing.T) {
	// Cold start (0 hits): expanded cues stay enabled.
	cold := EvaluateFastCuePrecision(nil, "2026-12-02")
	if cold.ExpandedDisabled || cold.CueHits != 0 || cold.HasSamples {
		t.Fatalf("cold start should not disable expanded cues: %+v", cold)
	}

	// Build 7-day window (2026-11-26 .. 2026-12-02) with 10 hits, 2 kept = 20% < 30% -> disabled.
	var stats map[string]*FastCueDayStats
	stats = RecordFastCueDayStats(stats, "2026-11-25", 50, 50, 10, 10) // outside 7-day window!
	stats = RecordFastCueDayStats(stats, "2026-11-26", 5, 1, 3, 0)
	stats = RecordFastCueDayStats(stats, "2026-12-02", 5, 1, 2, 0)

	repLow := EvaluateFastCuePrecision(stats, "2026-12-02")
	if repLow.CueHits != 10 || repLow.ObsKept != 2 || !repLow.ExpandedDisabled || !repLow.HasSamples {
		t.Fatalf("expected 2/10 (20%%) -> ExpandedDisabled=true, got %+v", repLow)
	}

	// Add 1 more kept obs on 2026-12-02 -> 3/10 = 30.0% >= 30% -> re-enabled!
	stats = RecordFastCueDayStats(stats, "2026-12-02", 0, 1, 0, 1)
	repBoundary := EvaluateFastCuePrecision(stats, "2026-12-02")
	if repBoundary.CueHits != 10 || repBoundary.ObsKept != 3 || repBoundary.ExpandedDisabled {
		t.Fatalf("expected 3/10 (30%%) -> ExpandedDisabled=false, got %+v", repBoundary)
	}

	// Drop below 30% again on 2026-12-02 (3/11 = 27.27%) -> disabled, then roll forward 7 days so it ages out -> recovers.
	stats = RecordFastCueDayStats(stats, "2026-12-02", 1, 0, 1, 0)
	if !EvaluateFastCuePrecision(stats, "2026-12-02").ExpandedDisabled {
		t.Fatalf("expected 3/11 (27.3%%) to disable expanded cues")
	}
	repRolled := EvaluateFastCuePrecision(stats, "2026-12-09")
	if repRolled.CueHits != 0 || repRolled.ExpandedDisabled {
		t.Fatalf("expected noisy days to roll out by 2026-12-09 and recover: %+v", repRolled)
	}
}
