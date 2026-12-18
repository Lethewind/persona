package donealert

import (
	"sync"
	"time"

	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/proto"
)

// Turns follows each session's turns between status snapshots: when the turn started, which end is the latest
// (gen), and whether it is held for background work.
type Turns struct {
	mu    sync.Mutex
	turns map[string]*turn
}

type turn struct {
	start      time.Time
	endedAt    time.Time
	gen        int
	background bool // ended once with background work still running; the next end decides
	// sawBackground: background work was seen running during the turn (HoldIfBackground)
	sawBackground bool
}

func NewTurns() *Turns { return &Turns{turns: map[string]*turn{}} }

// Working: the session is working (again). A turn that ended moments ago and resumes is the same turn, so its start
// is kept; any pending end is cancelled.
func (t *Turns) Working(key string, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	tr := t.turns[key]
	if tr == nil {
		tr = &turn{start: now}
		t.turns[key] = tr
	}
	tr.gen++
}

// StartOf: when the session's current (or last held) turn started; zero when not tracked.
func (t *Turns) StartOf(key string) time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	if tr := t.turns[key]; tr != nil {
		return tr.start
	}
	return time.Time{}
}

// Ended: working → done / idle; background is whether background work still runs as it stops. Returns the generation
// the delayed check must still see. A turn that stops on background work is held work from here on, not only once the
// delayed check sees it still running: work that reports back within the delay wakes the agent, the check of this end
// is stale by then, and the woken turn's end is the one push (#4187).
func (t *Turns) Ended(key string, now time.Time, background bool) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	tr := t.turns[key]
	if tr == nil { // the manager came up mid-turn: count from now
		tr = &turn{start: now}
		t.turns[key] = tr
	}
	tr.gen++
	tr.endedAt = now
	if background {
		tr.background = true
	}
	return tr.gen
}

// SawBackground: the session's turn has background work running (as a working session's list shows it).
func (t *Turns) SawBackground(key string, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	tr := t.turns[key]
	if tr == nil { // the manager came up mid-turn: count from now
		tr = &turn{start: now}
		t.turns[key] = tr
	}
	tr.sawBackground = true
}

// HoldIfBackground: the session's turn stopped and a report woke it unseen (stop and wake in one list): held as
// Ended would have, when the turn had background work running.
func (t *Turns) HoldIfBackground(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if tr := t.turns[key]; tr != nil && tr.sawBackground {
		tr.background = true
	}
}

// Drop forgets the session's turn that ended as gen, when nothing happened since, and says when it started (ok): a
// turn told elsewhere is over all the same, and left tracked its start would be the next turn's (#4133).
func (t *Turns) Drop(key string, gen int) (start time.Time, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	tr := t.turns[key]
	if tr == nil || tr.gen != gen {
		return time.Time{}, false
	}
	delete(t.turns, key)
	return tr.start, true
}

// EndedAt is when the session's followed turn ended; false when none is followed or it has not ended.
func (t *Turns) EndedAt(key string) (time.Time, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if tr := t.turns[key]; tr != nil && !tr.endedAt.IsZero() {
		return tr.endedAt, true
	}
	return time.Time{}, false
}

// Verdict is what the delayed check decided.
type Verdict = int

const (
	FinishStale Verdict = iota // something happened since; a later check decides
	FinishDrop                 // no push for this turn
	FinishHold                 // background work still running: wait for the turn its reports start
	FinishPush                 // push, to the devices whose prefs take a turn this long
)

// Settle runs after the delay. sess is the session now, seen whether the user has looked at it since it finished
// (in herdr or in the app). Everything that makes a push pointless is checked here, at the last moment.
func (t *Turns) Settle(key string, gen int, sess proto.Session, seen, muted, assistantPushed bool, now time.Time, hold time.Duration) (Verdict, time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	tr := t.turns[key]
	if tr == nil || tr.gen != gen {
		return FinishStale, 0
	}
	if sess.Status == proto.StatusWorking {
		return FinishStale, 0
	}
	took := tr.endedAt.Sub(tr.start)
	if CompletionChild(sess) || sess.Status != proto.StatusDone || sess.Archived || muted || assistantPushed {
		delete(t.turns, key)
		return FinishDrop, took
	}
	// Reading an interim reply says nothing about whether the user sees the final result.
	if todoruntime.BackgroundRunning(sess) {
		if now.Sub(tr.start) > hold {
			delete(t.turns, key)
			return FinishDrop, took
		}
		tr.background = true
		return FinishHold, took
	}
	// A turn started by a background task's report: on its own the user did not ask for anything; as the end of
	// held work it is exactly the "all done" they want.
	if seen || (sess.WokeByTask && !tr.background) {
		delete(t.turns, key)
		return FinishDrop, took
	}
	delete(t.turns, key)
	return FinishPush, took
}

// Completion policy uses source ancestry, never a title, workspace or task category.
// Claude's native subagents are carried in Subagents; independent child sessions
// from a runtime can carry the same explicit ancestry as Codex.
func CompletionChild(sess proto.Session) bool {
	return sess.IsSubagent || sess.ParentSessionID != "" || sess.ParentThreadID != "" ||
		(sess.RootSessionID != "" && sess.RootSessionID != sess.SessionID)
}
