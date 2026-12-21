package codexhome

import (
	"testing"
	"time"

	"pgregory.net/rapid"
)

// TestRapidScanCompletionTransitions models the bounded home-index scan cache
// transition against an independent oracle: only a clean OK scan with a
// positive freshness window is cached fresh; absent increments misses; any
// failure or zero window clears both freshness and the miss streak.
func TestRapidScanCompletionTransitions(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		now := time.Unix(1_700_000_000, 0)
		ok := rapid.Bool().Draw(t, "ok")
		absent := rapid.Bool().Draw(t, "absent")
		freshFor := time.Duration(rapid.IntRange(-1, 1000).Draw(t, "freshFor")) * time.Millisecond
		prevMisses := rapid.IntRange(0, 9).Draw(t, "prevMisses")

		got := ApplyScanResult(ok, absent, freshFor, prevMisses, now)

		cached := ok && freshFor > 0
		if got.Cached != cached {
			t.Fatalf("Cached=%v want %v (ok=%v freshFor=%v)", got.Cached, cached, ok, freshFor)
		}
		if !cached {
			if !got.FreshUntil.IsZero() || got.Misses != 0 {
				t.Fatalf("failed scan must clear freshness/misses, got %+v", got)
			}
			return
		}
		if !got.FreshUntil.Equal(now.Add(freshFor)) {
			t.Fatalf("FreshUntil=%v want %v", got.FreshUntil, now.Add(freshFor))
		}
		wantMisses := 0
		if absent {
			wantMisses = prevMisses + 1
		}
		if got.Misses != wantMisses {
			t.Fatalf("Misses=%d want %d", got.Misses, wantMisses)
		}
	})
}

// TestRapidScanFreshDeadline pins the freshness predicate's strict-before
// boundary: a deadline equal to now is already stale.
func TestRapidScanFreshDeadline(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		now := time.Unix(1_700_000_000, 0)
		delta := time.Duration(rapid.IntRange(-5, 5).Draw(t, "delta")) * time.Second
		deadline := now.Add(delta)
		want := delta > 0
		if got := ScanFresh(deadline, now); got != want {
			t.Fatalf("ScanFresh(%v,%v)=%v want %v", deadline, now, got, want)
		}
		if ScanFresh(time.Time{}, now) {
			t.Fatal("zero deadline must never be fresh")
		}
	})
}

// TestRapidMergeRolloutPathOracle checks the path-merge rule against an
// independent mtime/name oracle over generated stat facts.
func TestRapidMergeRolloutPathOracle(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		oldPath := rapid.SampledFrom([]string{
			"/home/u/.codex/sessions/a.jsonl",
			"/home/u/.codex/sessions/a.jsonl.zst",
			"/tmp/old.jsonl",
		}).Draw(t, "oldPath")
		newPath := rapid.SampledFrom([]string{
			"/home/u/.codex/sessions/a.jsonl",
			"/home/u/.codex/sessions/a.jsonl.zst",
			"/tmp/new.jsonl",
			"",
		}).Draw(t, "newPath")

		oldStat := PathStat{
			OK:      rapid.Bool().Draw(t, "oldOK"),
			Missing: false,
			ModTime: int64(rapid.IntRange(0, 1000).Draw(t, "oldMtime")),
		}
		newStat := PathStat{
			OK:      rapid.Bool().Draw(t, "newOK"),
			Missing: rapid.Bool().Draw(t, "newMissing"),
			ModTime: int64(rapid.IntRange(0, 1000).Draw(t, "newMtime")),
		}
		if newStat.Missing {
			newStat.OK = false
		}

		got := MergeRolloutPath(oldPath, newPath, oldStat, newStat)

		want := oracleMerge(oldPath, newPath, oldStat, newStat)
		if got != want {
			t.Fatalf("Merge=%q want %q (oldStat=%+v newStat=%+v)", got, want, oldStat, newStat)
		}
	})
}

// oracleMerge is the independent model of MergeRolloutPath (non-Windows
// semantics; the rapid inputs use distinct cleaned paths).
func oracleMerge(oldPath, newPath string, oldStat, newStat PathStat) string {
	if newPath == "" {
		return oldPath
	}
	if oldPath == "" || oldPath == newPath {
		return newPath
	}
	if oldStat.OK {
		if newStat.Missing {
			return oldPath
		}
		if newStat.OK {
			if oldStat.ModTime > newStat.ModTime || oldStat.ModTime == newStat.ModTime && oldPath > newPath {
				return oldPath
			}
		}
	}
	return newPath
}
