package steerrest

import (
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/agentexec/agy/turnfsm"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestAgyStop_AdapterGate_Rapid is property #7: the Node adapter that feeds
// stopAgyBackground's row into the turnfsm StopGate must preserve the
// fail-closed safety boundary across random session projections. It is the
// node-adapter half of the #32423 fix: a background-held Working row with no
// active foreground driver is the single new allow cell.
func TestAgyStop_AdapterGate_Rapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		statuses := []string{
			proto.StatusIdle, proto.StatusWorking, proto.StatusBlocked,
			proto.StatusDone, proto.StatusOffline,
		}
		// Draw the real Node-registry evidence: the companion's raw Background
		// task list (the Hub-side projection flags are absent on these rows).
		taskN := rapid.IntRange(0, 2).Draw(rt, "background-task-n")
		background := make([]proto.BackgroundTask, 0, taskN)
		for i := 0; i < taskN; i++ {
			background = append(background, proto.BackgroundTask{
				ID:     proto.BackgroundTaskID("task-" + string(rune('a'+i))),
				Kind:   proto.BackgroundTaskKindShell,
				Daemon: rapid.Bool().Draw(rt, "task-daemon"),
			})
		}
		row := proto.Session{
			Status:              statuses[rapid.IntRange(0, len(statuses)-1).Draw(rt, "status")],
			BackgroundWorking:   rapid.Bool().Draw(rt, "bg-working"),
			BackgroundWaiting:   rapid.Bool().Draw(rt, "bg-waiting"),
			Background:          background,
			PendingInteractions: rapid.IntRange(0, 2).Draw(rt, "pending"),
		}
		turnActive := rapid.Bool().Draw(rt, "turn-active")

		d := decideAgyStop(row, turnActive)
		k := turnfsm.DecideStopBackground(agyStopEvidence(row, turnActive))
		if d != k {
			rt.Fatalf("adapter decision %+v != kernel %+v for row=%+v turnActive=%v", d, k, row, turnActive)
		}

		// Independent oracle for the raw blocking-task evidence (Daemon tasks
		// are excluded by proto.Session.BlockingBackground).
		rawBlocking := false
		for _, task := range row.Background {
			if !task.Daemon {
				rawBlocking = true
				break
			}
		}
		held := row.BackgroundWorking || row.BackgroundWaiting || rawBlocking
		approval := row.PendingInteractions > 0
		// Independent safety oracle.
		wantAllow := true
		switch {
		case approval || row.Status == proto.StatusBlocked:
			wantAllow = false
		case row.Status == proto.StatusWorking:
			wantAllow = held && !turnActive
		}
		if d.Allowed() != wantAllow {
			rt.Fatalf("adapter Allow=%v want %v (reason=%q) row=%+v turnActive=%v",
				d.Allowed(), wantAllow, d.Reason(), row, turnActive)
		}

		// Hard guarantees for the stop path.
		if approval || row.Status == proto.StatusBlocked {
			if d.Allowed() {
				rt.Fatalf("approval/blocked session must never be stopped: %+v", row)
			}
		}
		if row.Status == proto.StatusWorking && turnActive && d.Allowed() {
			rt.Fatalf("active foreground turn must never be stopped: %+v", row)
		}
		// The #32423 allow cell is exactly background-held + no active driver,
		// including a raw registry row that only carries Background tasks.
		if row.Status == proto.StatusWorking && held && !turnActive && !approval {
			if !d.Allowed() {
				rt.Fatalf("background-held Working without active step must allow stop_background: %+v", row)
			}
		}
	})

	// Deterministic anchor matching the real node regression shape: a Working
	// row carrying only the BackgroundWaiting projection.
	if !AgyStopAllow(proto.Session{Status: proto.StatusWorking, BackgroundWaiting: true}, false) {
		t.Fatal("BackgroundWaiting Working row must be allowed")
	}
	// A raw unprojected registry row with a live blocking Background task is
	// the production reachable allow cell (#35971 P2).
	if !AgyStopAllow(proto.Session{
		Status:     proto.StatusWorking,
		Background: []proto.BackgroundTask{{ID: "task-1", Kind: proto.BackgroundTaskKindShell}},
	}, false) {
		t.Fatal("raw Working row with a live Background task must be allowed")
	}
	// The pre-existing pinned shape: Working with no held evidence at all stays
	// fail-closed.
	if AgyStopAllow(proto.Session{Status: proto.StatusWorking}, false) {
		t.Fatal("unprojected Working row must remain fail-closed")
	}
}
