package schedule

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// ---- a scheduled run that has nothing to report (docs/assistant/assistant.md "Nothing to report (#20495)") ----
//
// A task often says when it is worth telling the user ("tell me only if CI fails"). Most of its runs find nothing, yet
// each still pushed its answer ("push": "every") or, with "push": "asked", left its conversation unread and read "Ran"
// in the history like a run that did report. The run is the one that knows the condition was not met, so it says so:
// it calls schedule_run_quiet with a one-line summary, inside its own round. When that turn ends normally, Persona
// sends no finished push and no channel mirror (quietTaskTurn), the conversation does not turn unread for it
// (applyQuietRunUnread), and the run stays in the history as quiet with the summary (ScheduleRun.Quiet).
//
// It never hides what the user needs: the turn must belong to the run's own round (quietRoundSlice: automated
// non-user messages such as conversation_send or supervision merged into the turn are tolerated, while human user
// messages and images are never hidden), end normally on an agent that reports its failures
// (assistantwire.QuietTaskFinish: no error, cut-off or stop), not wait for the user (a card, a question, a reply it
// asks for), and not also call notify_user, ask_user or inbox_post. The main conversation, a briefing and a dashboard
// routine are never quiet. Anything Persona cannot read or verify is told as ever.

const ScheduleRunQuietTool = "schedule_run_quiet"

// QuietSummaryMax is the longest summary a quiet run keeps in its history.
const QuietSummaryMax = 300

// errNotQuietRound: the tool was called outside a scheduled run's own round.
var errNotQuietRound = errors.New("schedule_run_quiet only ends a scheduled run's own turn, and this turn is not one " +
	"(a message from the user or another conversation, or a run something else came into): answer as usual")

// quietRunCall is a scheduled run's call of schedule_run_quiet: its task, the round it was made in and its summary.
type quietRunCall struct {
	Task    string `json:"-"`
	label   string
	Summary string `json:"-"`
	round   time.Time
}

// QuietRunBook holds the calls made in rounds under way, by conversation, and the conversations whose latest turn was
// a quiet run's, at that turn (the root's rowAt, as a test of a later row), by conversation. Assistant conversation ids are unique, so the conversation
// alone keys them (as quietTaskConversation). mu is a leaf: nothing else is locked, and no I/O done, while it is held.
// The calls are in memory only (a manager restart loses the turn's round too, and the turn is told as ever); the
// marks are rebuilt from the run history when the schedule loads (restoreQuietRuns).
type QuietRunBook struct {
	mu    sync.Mutex
	calls map[string]quietRunCall
	marks map[string]func(proto.Session) bool
}

// noteCall records call in session, dropping calls older than a round lasts.
func (b *QuietRunBook) noteCall(session string, call quietRunCall, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.calls == nil {
		b.calls = map[string]quietRunCall{}
	}
	for k, c := range b.calls {
		if now.Sub(c.round) > RoundTTL {
			delete(b.calls, k)
		}
	}
	b.calls[session] = call
}

// call is the latest call noted in session.
func (b *QuietRunBook) call(session string) (quietRunCall, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c, ok := b.calls[session]
	return c, ok
}

// mark notes that session's latest turn, at row (a test that a later row is still at it), was a quiet run's.
func (b *QuietRunBook) mark(session string, row func(proto.Session) bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.marks == nil {
		b.marks = map[string]func(proto.Session) bool{}
	}
	b.marks[session] = row
}

// Restore rebuilds the marks from the run history (oldest first): the latest run of each conversation decides, so a
// run that was not quiet ends the mark of one that was. rowAt is the row a run's revision and time name (quietRowAt).
func (b *QuietRunBook) Restore(runs []ScheduleRun, rowAt func(rev int64, seen time.Time) func(proto.Session) bool) {
	marks := map[string]func(proto.Session) bool{}
	for _, r := range runs {
		if r.SessionID == "" {
			continue
		}
		if !r.Quiet || r.QuietRev == 0 && r.QuietAt.IsZero() {
			delete(marks, r.SessionID)
			continue
		}
		marks[r.SessionID] = rowAt(r.QuietRev, r.QuietAt) // no words kept: textKnown false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.marks = marks
}

// Holds: row's conversation is still at the quiet run's turn it was marked at.
func (b *QuietRunBook) Holds(row proto.Session) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	m, ok := b.marks[row.SessionID]
	return ok && m(row)
}

// QuietRunHolds: row's conversation is still at the quiet run's turn it was marked at (the fleet's decoration).
func (c *Component) QuietRunHolds(row proto.Session) bool { return c.quietRuns.Holds(row) }

// any: some conversation is marked (the decoration's fast path).
func (b *QuietRunBook) any() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.marks) > 0
}

// ToolScheduleRunQuiet is schedule_run_quiet: the scheduled run whose turn this is ends with nothing to report.
func (c *Component) ToolScheduleRunQuiet(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	var a struct {
		Summary string `json:"summary"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", err
	}
	a.Summary = textfmt.OneLine(strings.TrimSpace(a.Summary))
	if a.Summary == "" || utf8.RuneCountInString(a.Summary) > QuietSummaryMax {
		return "", errors.New("summary: one line saying what this run checked and found, 1-300 characters")
	}
	t, r, ok := c.scheduledQuietRoundOf(ctx, machine, self)
	if !ok {
		return "", errNotQuietRound
	}
	if !t.mayEndQuiet() {
		return "", errors.New("a briefing or a dashboard routine always reports: answer as usual")
	}
	if c.MayBeMain(ctx, self) {
		return "", errors.New("a run in the main conversation is never quiet: answer briefly instead")
	}
	c.quietRuns.noteCall(self, quietRunCall{Task: t.ID, label: t.Label(), Summary: a.Summary, round: r.at}, time.Now())
	out, err := json.Marshal(map[string]any{"quiet": true, "summary": a.Summary})
	return string(out), err
}

// scheduledQuietRoundOf checks whether session on machine is currently in a live scheduled round that may end quietly.
// Unlike scheduledRoundOf (which stays strict for StartGrant), automated non-user messages merged into the turn do not
// strip the run of its quiet identity, while human user input, images, non-run turns and expired rounds are still refused.
func (c *Component) scheduledQuietRoundOf(ctx context.Context, machine, session string) (Task, schedRound, bool) {
	r, ok := c.LiveRound(machine, session, time.Now())
	if !ok {
		return Task{}, schedRound{}, false
	}
	t, ok := c.ScheduledTask(ctx, r.Task)
	if !ok {
		return Task{}, schedRound{}, false
	}
	items, read := c.taskStateItems(ctx, machine, session)
	if !read {
		return Task{}, schedRound{}, false
	}
	if _, _, ok := quietRoundSlice(items, r.at, t.Label()); !ok {
		return Task{}, schedRound{}, false
	}
	return t, r, true
}

func quietRoundSlice(items []proto.Item, at time.Time, label string) ([]proto.Item, int, bool) {
	return scheduledrun.QuietRoundSlice(items, at, roundEarly, label, scheduledPrompt)
}

// mayEndQuiet: a run of t may end as nothing to report. A briefing (facts, report) always reports, and a dashboard
// routine never pushes anyway.
func (t Task) mayEndQuiet() bool { return !t.Facts && !t.Report && t.PageID == "" }

// QuietRunTurn: sess's turn that just ended is a scheduled run's that called schedule_run_quiet and ended normally
// with nothing for the user (see the top of this file); the call it made. Only conversations a call was noted in are
// read, and a session that changed during the read is not judged.
func (c *Component) QuietRunTurn(ctx context.Context, machine string, sess proto.Session) (quietRunCall, bool) {
	call, ok := c.quietRuns.call(sess.SessionID)
	if !ok || !sess.Assistant || !quietRunSession(sess) {
		return quietRunCall{}, false
	}
	main, known := c.host.KnownMain(ctx)
	if !known || !assistantwire.QuietTaskFinish(sess, main) {
		return quietRunCall{}, false
	}
	items, read := c.taskStateItems(ctx, machine, sess.SessionID)
	if !read {
		return quietRunCall{}, false
	}
	if !quietRunItems(items, call) {
		return quietRunCall{}, false
	}
	current, ok := c.host.Session(ctx, machine, sess.SessionID)
	if !ok || current.Status != sess.Status || current.Rev != sess.Rev || !current.UpdatedAt.Equal(sess.UpdatedAt) {
		return quietRunCall{}, false
	}
	return call, true
}

func quietRunSession(sess proto.Session) bool { return scheduledrun.QuietRunSession(sess) }

func quietRunItems(items []proto.Item, call quietRunCall) bool {
	return scheduledrun.QuietRunItems(items, call.round, roundEarly, call.label, ScheduleRunQuietTool, scheduledPrompt)
}

func personaTool(use proto.Item) string { return scheduledrun.PersonaTool(use) }

// RecordQuietRun marks run, whose turn ended as sess, as quiet with call's summary in the history, and keeps sess's
// conversation from reading unread at that turn.
func (c *Component) RecordQuietRun(run ScheduleRun, call quietRunCall, machine string, sess proto.Session) {
	sc, err := c.LockedSchedule(context.Background())
	if err != nil {
		return
	}
	i := slices.IndexFunc(sc.Runs, func(x ScheduleRun) bool { return x.ID == run.ID })
	if i < 0 || sc.Runs[i].Status != RunOK {
		sc.Mu.Unlock()
		return
	}
	needSave := !sc.Runs[i].Quiet || sc.Runs[i].Summary != call.Summary || sc.Runs[i].QuietRev != sess.Rev || !sc.Runs[i].QuietAt.Equal(sess.UpdatedAt.UTC())
	sc.Runs[i].Quiet, sc.Runs[i].Summary = true, call.Summary
	sc.Runs[i].QuietRev, sc.Runs[i].QuietAt = sess.Rev, sess.UpdatedAt.UTC()
	if needSave && c.host.Store() != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := c.saveSingleRunPatchLocked(ctx, sc, func(x ScheduleRun) bool { return x.ID == run.ID }, func(x *ScheduleRun) {
			x.Quiet, x.Summary, x.QuietRev, x.QuietAt = true, call.Summary, sess.Rev, sess.UpdatedAt.UTC()
		}); err != nil {
			c.host.Logf("save schedule runs: %v", err)
		}
		cancel()
	}
	c.quietRuns.mark(sess.SessionID, c.host.QuietRow(sess))
	sc.Mu.Unlock()
	c.host.Logf("task %s run %s: nothing to report: %s", run.RefID, run.ID, call.Summary)
	c.BroadcastSchedule()
	c.host.PublishSessions(machine) // the row reads the mark (applyQuietRunUnread)
}

// ApplyQuietRunUnread keeps a conversation whose latest turn was a quiet run's out of Unread, while it is still at
// that turn. Needs you, a waiting card, a question or an error are left as they are.
func (c *Component) ApplyQuietRunUnread(list []proto.Session) {
	if len(list) == 0 || !c.quietRuns.any() {
		return
	}
	for i := range list {
		row := &list[i]
		if !row.Assistant || row.State != proto.StateUnread || !quietRunSession(*row) {
			continue
		}
		if c.quietRuns.Holds(*row) {
			row.State = proto.StateIdle
		}
	}
}
