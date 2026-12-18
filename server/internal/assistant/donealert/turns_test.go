package donealert

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// The finished push's decision (fleet_push.go's turnTracker, moved here): the pure TurnTracker matrix.
func TestTurnTracker(t *testing.T) {
	t0 := time.Date(2026, 10, 29, 10, 0, 0, 0, time.UTC)
	at := func(sec int) time.Time { return t0.Add(time.Duration(sec) * time.Second) }
	done := proto.Session{Status: proto.StatusDone}
	hold := time.Hour

	t.Run("finished and left alone: push with the turn's length", func(t *testing.T) {
		tr := NewTurns()
		tr.Working("k", at(0))
		gen := tr.Ended("k", at(90), false)
		v, took := tr.Settle("k", gen, done, false, false, false, at(150), hold)
		if v != FinishPush || took != 90*time.Second {
			t.Fatalf("%v %v", v, took)
		}
		// Settled: a second check for the same end does nothing.
		if v, _ := tr.Settle("k", gen, done, false, false, false, at(151), hold); v != FinishStale {
			t.Fatalf("again: %v", v)
		}
	})

	t.Run("seen in herdr (idle) or in the app: no push", func(t *testing.T) {
		tr := NewTurns()
		tr.Working("k", at(0))
		gen := tr.Ended("k", at(90), false)
		if v, _ := tr.Settle("k", gen, proto.Session{Status: proto.StatusIdle}, false, false, false, at(150), hold); v != FinishDrop {
			t.Fatalf("idle: %v", v)
		}
		tr.Working("k", at(200))
		gen = tr.Ended("k", at(300), false)
		if v, _ := tr.Settle("k", gen, done, true, false, false, at(360), hold); v != FinishDrop {
			t.Fatalf("seen: %v", v)
		}
	})

	t.Run("resumed within the delay: same turn, counted from its first start", func(t *testing.T) {
		tr := NewTurns()
		tr.Working("k", at(0))
		first := tr.Ended("k", at(20), false)
		tr.Working("k", at(30)) // status flickers between tool calls
		if v, _ := tr.Settle("k", first, done, false, false, false, at(80), hold); v != FinishStale {
			t.Fatalf("first end: %v", v)
		}
		gen := tr.Ended("k", at(100), false)
		v, took := tr.Settle("k", gen, done, false, false, false, at(160), hold)
		if v != FinishPush || took != 100*time.Second {
			t.Fatalf("%v %v", v, took)
		}
	})

	t.Run("still working at check time: wait for the next end", func(t *testing.T) {
		tr := NewTurns()
		tr.Working("k", at(0))
		gen := tr.Ended("k", at(10), false)
		if v, _ := tr.Settle("k", gen, proto.Session{Status: proto.StatusWorking}, false, false, false, at(70), hold); v != FinishStale {
			t.Fatalf("%v", v)
		}
	})

	t.Run("background work: hold, then one push when the woken turn ends", func(t *testing.T) {
		tr := NewTurns()
		tr.Working("k", at(0))
		gen := tr.Ended("k", at(30), false)
		busy := proto.Session{Status: proto.StatusDone, Background: []proto.BackgroundTask{{ID: "b1", Kind: "shell"}}}
		if v, _ := tr.Settle("k", gen, busy, false, false, false, at(90), hold); v != FinishHold {
			t.Fatalf("hold: %v", v)
		}
		// The task reports back: Claude works on the report, then finishes.
		tr.Working("k", at(600))
		gen = tr.Ended("k", at(620), false)
		v, took := tr.Settle("k", gen, proto.Session{Status: proto.StatusDone, WokeByTask: true}, false, false, false, at(680), hold)
		if v != FinishPush || took != 620*time.Second {
			t.Fatalf("after background: %v %v", v, took)
		}
	})

	t.Run("background that reports back within the delay: the woken turn's end is the push (#4187)", func(t *testing.T) {
		tr := NewTurns()
		tr.Working("k", at(0))
		first := tr.Ended("k", at(30), true) // stops with a background command running
		// It reports back at once: the agent works on the report and finishes before the first check.
		tr.Working("k", at(40))
		gen := tr.Ended("k", at(50), false)
		if v, _ := tr.Settle("k", first, done, false, false, false, at(90), hold); v != FinishStale {
			t.Fatalf("first end: %v", v)
		}
		v, took := tr.Settle("k", gen, proto.Session{Status: proto.StatusDone, WokeByTask: true}, false, false, false, at(110), hold)
		if v != FinishPush || took != 50*time.Second {
			t.Fatalf("woken turn: %v %v", v, took)
		}
	})

	t.Run("running subagent counts as background", func(t *testing.T) {
		tr := NewTurns()
		tr.Working("k", at(0))
		gen := tr.Ended("k", at(30), false)
		s := proto.Session{Status: proto.StatusDone, Subagents: []proto.Subagent{{ID: "a", Running: true}}}
		if v, _ := tr.Settle("k", gen, s, false, false, false, at(90), hold); v != FinishHold {
			t.Fatalf("%v", v)
		}
	})

	t.Run("a running workflow counts as background (#2935)", func(t *testing.T) {
		tr := NewTurns()
		tr.Working("k", at(0))
		gen := tr.Ended("k", at(30), false)
		s := proto.Session{Status: proto.StatusDone, Workflows: []proto.Workflow{{TaskID: "w1", Status: proto.WorkflowRunning, Running: true}}}
		if v, _ := tr.Settle("k", gen, s, false, false, false, at(90), hold); v != FinishHold {
			t.Fatalf("%v", v)
		}
		// The workflow's notification wakes it; that turn's end is the push.
		tr.Working("k", at(900))
		gen = tr.Ended("k", at(960), false)
		s = proto.Session{Status: proto.StatusDone, WokeByTask: true, Workflows: []proto.Workflow{{TaskID: "w1", Status: proto.WorkflowCompleted}}}
		if v, _ := tr.Settle("k", gen, s, false, false, false, at(1020), hold); v != FinishPush {
			t.Fatalf("after the workflow: %v", v)
		}
	})

	t.Run("background that never finishes is given up", func(t *testing.T) {
		tr := NewTurns()
		tr.Working("k", at(0))
		gen := tr.Ended("k", at(30), false)
		busy := proto.Session{Status: proto.StatusDone, Background: []proto.BackgroundTask{{ID: "b1"}}}
		if v, _ := tr.Settle("k", gen, busy, false, false, false, at(30).Add(2*hold), hold); v != FinishDrop {
			t.Fatalf("%v", v)
		}
	})

	t.Run("a turn woken by a task on its own: no push", func(t *testing.T) {
		tr := NewTurns()
		tr.Working("k", at(0))
		gen := tr.Ended("k", at(120), false)
		if v, _ := tr.Settle("k", gen, proto.Session{Status: proto.StatusDone, WokeByTask: true}, false, false, false, at(180), hold); v != FinishDrop {
			t.Fatalf("%v", v)
		}
	})

	t.Run("muted, or the assistant already pushed: no push", func(t *testing.T) {
		tr := NewTurns()
		tr.Working("k", at(0))
		gen := tr.Ended("k", at(120), false)
		if v, _ := tr.Settle("k", gen, done, false, true, false, at(180), hold); v != FinishDrop {
			t.Fatalf("muted: %v", v)
		}
		tr.Working("k", at(200))
		gen = tr.Ended("k", at(400), false)
		if v, _ := tr.Settle("k", gen, done, false, false, true, at(460), hold); v != FinishDrop {
			t.Fatalf("assistant: %v", v)
		}
	})

	t.Run("sessions are independent", func(t *testing.T) {
		tr := NewTurns()
		tr.Working("a", at(0))
		tr.Working("b", at(50))
		ga := tr.Ended("a", at(100), false)
		tr.Ended("b", at(100), false)
		if v, took := tr.Settle("a", ga, done, false, false, false, at(160), hold); v != FinishPush || took != 100*time.Second {
			t.Fatalf("%v %v", v, took)
		}
	})
}
