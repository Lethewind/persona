package codexgoal

import (
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/codexwake"
)

type taskWait struct {
	waiting    bool
	generation string
}

func sessionWait(tasks ...taskWait) (bool, string) {
	var w SessionWaits
	for _, task := range tasks {
		w.Add(task.waiting, task.generation)
	}
	return w.Wait()
}

// One Codex session can carry several open tasks. Its goal is paused only when every one of them waits: a single
// working or just-woken task keeps it active, and so does a session whose tasks are all done (#33849).
func TestSessionWaitsPauseOnlyWhenEveryLinkedTaskWaits(t *testing.T) {
	a, b, working := taskWait{true, "park:a"}, taskWait{true, "wait:b"}, taskWait{}
	for _, tc := range []struct {
		name       string
		tasks      []taskWait
		waiting    bool
		generation string
	}{
		{"no open task", nil, false, ""},
		{"one working task", []taskWait{working}, false, ""},
		{"one waiting task keeps its own generation", []taskWait{a}, true, "park:a"},
		{"one waiting, one working", []taskWait{a, working}, false, ""},
		{"one working, one waiting", []taskWait{working, a}, false, ""},
		{"all waiting", []taskWait{a, b}, true, "park:a+wait:b"},
		{"all waiting, whichever task triggered the sync", []taskWait{b, a}, true, "park:a+wait:b"},
		{"two tasks in the same wait", []taskWait{a, a}, true, "park:a"},
		{"a wait with no identity is not a wait", []taskWait{a, {waiting: true}}, false, ""},
	} {
		if waiting, generation := sessionWait(tc.tasks...); waiting != tc.waiting || generation != tc.generation {
			t.Errorf("%s: Wait() = %v, %q; want %v, %q", tc.name, waiting, generation, tc.waiting, tc.generation)
		}
	}
	// A new wait of either task is a new session generation, so it is paused once more and never deduped away.
	_, before := sessionWait(a, b)
	if _, after := sessionWait(taskWait{true, "park:a2"}, b); after == before {
		t.Fatalf("a task's new wait kept the session generation %q", after)
	}
}

func TestWakeAttemptError(t *testing.T) {
	transport := errors.New("node offline")
	failed := func(reason string, goal assistantwire.GoalSyncStatus) assistantwire.GoalSyncReply {
		return assistantwire.GoalSyncReply{Action: assistantwire.GoalSyncFailed, Error: assistantwire.GoalSyncError(reason), Goal: goal}
	}
	for _, tc := range []struct {
		name      string
		reply     assistantwire.GoalSyncReply
		callErr   error
		wakeCheck bool
		held      bool
		err       string
	}{
		{"resumed", assistantwire.GoalSyncReply{Action: assistantwire.GoalSyncResumed}, nil, false, false, ""},
		{"owner pause left alone is not a failure", assistantwire.GoalSyncReply{Action: assistantwire.GoalSyncUnchanged, Goal: assistantwire.GoalSyncStatusPaused}, nil, true, false, ""},
		{"a wait's wake is held by every failure", failed("dialog open", ""), nil, true, true, "dialog open"},
		{"a wait's wake is held by a lost call", assistantwire.GoalSyncReply{}, transport, true, true, "node offline"},
		{"live read found it paused and could not resume", failed("resume was not confirmed", assistantwire.GoalSyncStatusPaused), nil, false, true, "resume was not confirmed"},
		{"live read itself failed", failed("thread unavailable", ""), nil, false, false, "thread unavailable"},
		{"live read could not reach the node", assistantwire.GoalSyncReply{}, transport, false, false, "node offline"},
		{"a failure with no reason", failed("  ", assistantwire.GoalSyncStatusPaused), nil, false, true, ErrResumeFailed.Error()},
	} {
		held, err := WakeAttemptError(tc.reply, tc.callErr, tc.wakeCheck)
		if got := errText(err); held != tc.held || got != tc.err {
			t.Errorf("%s: held=%v err=%q; want held=%v err=%q", tc.name, held, got, tc.held, tc.err)
		}
	}
}

// A failure of a terminal class is final for the wake's recovery, coded by the node or, from an older node, in its own
// words; a dialog, a lost call or an uncoded reason is not (#35534). Either way the error keeps the node's reason.
func TestWakeAttemptErrorMarksATerminalFailureFinal(t *testing.T) {
	coded := func(code assistantwire.GoalSyncErrorCode, reason string) assistantwire.GoalSyncReply {
		return assistantwire.GoalSyncReply{Action: assistantwire.GoalSyncFailed, Code: code, Error: assistantwire.GoalSyncError(reason)}
	}
	for _, tc := range []struct {
		name    string
		reply   assistantwire.GoalSyncReply
		callErr error
		final   bool
		err     string
	}{
		{"the terminal ended", coded(assistantwire.GoalSyncErrorTerminalFinished, "ended"), nil, true, "ended"},
		{"the thread is gone", coded(assistantwire.GoalSyncErrorThreadMissing, "gone"), nil, true, "gone"},
		{"the goal is gone", coded(assistantwire.GoalSyncErrorNoGoal, "no goal"), nil, true, "no goal"},
		{"an older node's words", coded("", "terminal finished"), nil, true, "terminal finished"},
		{"a dialog", coded("", "dialog open"), nil, false, "dialog open"},
		{"a lost call", assistantwire.GoalSyncReply{}, errors.New("node offline"), false, "node offline"},
	} {
		held, err := WakeAttemptError(tc.reply, tc.callErr, true)
		if !held || errors.Is(err, codexwake.ErrFinal) != tc.final || errText(err) != tc.err {
			t.Errorf("%s: held=%v final=%v err=%q; want held, final=%v, err=%q", tc.name, held, errors.Is(err, codexwake.ErrFinal), errText(err), tc.final, tc.err)
		}
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func TestGoalAfterWakeAndPausedAfterWake(t *testing.T) {
	if got := GoalAfterWake(true, ""); got != assistantwire.GoalSyncStatusActive {
		t.Fatalf("a confirmed resume reads %q, want active even from a node that reports no status", got)
	}
	if got := GoalAfterWake(false, assistantwire.GoalSyncStatusPaused); got != assistantwire.GoalSyncStatusPaused {
		t.Fatalf("an untouched goal reads %q", got)
	}
	for _, tc := range []struct {
		live   assistantwire.GoalSyncStatus
		cached bool
		want   bool
	}{
		{assistantwire.GoalSyncStatusPaused, false, true}, // the cache lagged the owner's pause
		{assistantwire.GoalSyncStatusActive, true, false}, // the cache lagged the resume
		{"", true, true}, // an older node: the entry snapshot stands in
		{"", false, false},
		{assistantwire.GoalSyncStatusUnknown, true, false}, // a newer node's status is not a pause
	} {
		if got := PausedAfterWake(tc.live, tc.cached); got != tc.want {
			t.Errorf("PausedAfterWake(%q, %v) = %v, want %v", tc.live, tc.cached, got, tc.want)
		}
	}
}
