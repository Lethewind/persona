package claude

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// TestRapidBgPaneGraceWindow checks the claude-in-pane grace state machine:
// for an unchanged process start token, the within-grace verdict is exactly
// "now minus first sight is less than grace", regardless of how often the
// entry is observed. The forget window is kept far larger than the generated
// timeline so pruning cannot interfere with this invariant.
func TestRapidBgPaneGraceWindow(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		grace := time.Duration(rapid.Int64Range(1, 500).Draw(t, "graceMS")) * time.Millisecond
		forget := grace*20 + time.Minute
		m := map[int]PaneGraceSeen{}
		base := time.Unix(1_700_000_000, 0)
		const pid = 42
		const start = "proc-start-token"

		if !ObservePaneGrace(m, pid, start, base, grace, forget) {
			t.Fatal("the first sight of a process must count as inside grace")
		}
		if m[pid].First() != base {
			t.Fatalf("first sight recorded as %v, want %v", m[pid].First(), base)
		}

		elapsedMS := int64(0)
		stepMax := int64(grace/time.Millisecond)*2 + 5
		for i := 0; i < rapid.IntRange(1, 24).Draw(t, "steps"); i++ {
			elapsedMS += rapid.Int64Range(0, stepMax).Draw(t, "stepMS")
			now := base.Add(time.Duration(elapsedMS) * time.Millisecond)
			got := ObservePaneGrace(m, pid, start, now, grace, forget)
			want := time.Duration(elapsedMS)*time.Millisecond < grace
			if got != want {
				t.Fatalf("step %d elapsed=%s grace=%s: verdict %v, want %v",
					i, time.Duration(elapsedMS)*time.Millisecond, grace, got, want)
			}
			if m[pid].First() != base {
				t.Fatal("a repeated sight with the same start token must not restart the grace clock")
			}
		}
	})
}

// TestRapidBgPaneGraceStartChangeRestarts checks that a reused pid with a new
// start token restarts the clock even when the old entry was past grace.
func TestRapidBgPaneGraceStartChangeRestarts(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		grace := time.Duration(rapid.Int64Range(10, 200).Draw(t, "graceMS")) * time.Millisecond
		m := map[int]PaneGraceSeen{}
		base := time.Unix(1_700_000_000, 0)
		const pid = 7

		ObservePaneGrace(m, pid, "start-a", base, grace, time.Hour)
		late := base.Add(grace + time.Second)
		if ObservePaneGrace(m, pid, "start-a", late, grace, time.Hour) {
			t.Fatal("an unchanged process past grace must report outside grace")
		}
		// The pid now belongs to another process: a new start token restarts.
		restart := late.Add(time.Millisecond)
		if !ObservePaneGrace(m, pid, "start-b", restart, grace, time.Hour) {
			t.Fatal("a changed start token must restart the grace window")
		}
		if m[pid].Start() != "start-b" || m[pid].First() != restart {
			t.Fatalf("reused pid entry = %+v, want start-b/first=%v", m[pid], restart)
		}
	})
}

// TestRapidBgPaneGracePrunesStale checks that an entry not observed for longer
// than forget is dropped, so the next sight is a fresh first sight.
func TestRapidBgPaneGracePrunesStale(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		forget := time.Duration(rapid.Int64Range(1, 100).Draw(t, "forgetMS")) * time.Millisecond
		grace := forget / 2
		m := map[int]PaneGraceSeen{}
		base := time.Unix(1_700_000_000, 0)
		const pid = 99

		ObservePaneGrace(m, pid, "s", base, grace, forget)
		stale := base.Add(forget + time.Millisecond)
		// Touch a different pid at the stale time so pruning runs; the target
		// entry's last sight is base, older than forget.
		ObservePaneGrace(m, 100, "other", stale, grace, forget)
		if _, ok := m[pid]; ok {
			t.Fatal("an entry older than forget must be pruned")
		}
		if !ObservePaneGrace(m, pid, "s", stale, grace, forget) {
			t.Fatal("the first sight after pruning must be inside grace")
		}
	})
}

// TestRapidBgStatusMapping pins the raw status -> product status decision used
// by the projection and delivery blocked checks.
func TestRapidBgStatusMapping(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		cases := map[string]string{
			"busy":    proto.StatusWorking,
			"idle":    proto.StatusIdle,
			"shell":   proto.StatusIdle,
			"waiting": proto.StatusBlocked,
		}
		for raw, want := range cases {
			got, ok := mapStatus(raw)
			if !ok || got != want {
				t.Fatalf("mapStatus(%q) = (%q,%v), want (%q,true)", raw, got, ok, want)
			}
		}
		// Any unknown raw status is unmapped so the caller applies StatusUnknown.
		raw := rapid.StringMatching(`[a-z]{1,8}`).Draw(t, "raw")
		if _, ok := mapStatus(raw); ok {
			if _, known := cases[raw]; !known {
				t.Fatalf("unexpected mapping for unknown status %q", raw)
			}
		}
	})
}
