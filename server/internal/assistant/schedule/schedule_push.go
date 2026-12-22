package schedule

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A scheduled task's "Push when done" (#2396, docs/assistant/assistant.md "Push after running"): each run is a turn in a conversation, and the
// hub pushes every finished turn (hub/machine.go notifyFinished). Right for a morning briefing, wrong for a task that watches
// something ("push me when there is new mail"): every run pushed "task name · no new mail". A task's push is then
//
//   - pushEvery (""): every run's answer is pushed, as before;
//   - pushAsked: only what the run pushes itself (notify_user); a run with nothing new is not pushed at all.
//
// Such a task runs in its own conversation unless it goes on in one it came from (SessionID), and never in the main
// one (isolateScheduledConversation). In its own conversation, that conversation's finished turns are not pushed when they
// end normally: the hub's finished push (quietTaskFinish in fleet_push.go, by the tasks of the last snapshot) and the
// channels' mirror (quietTaskTurn) leave them out. A turn the user starts in that conversation is not pushed either:
// the price of judging by the conversation, not by the turn — which, across queued messages, background turns and
// compactions, the node can not tell for sure (three rounds of review on #2396). In a conversation it came from (a
// leader's patrol, #3673), the turn's own items decide (quietScheduledInput): the input's persisted MessageSource.Push,
// and nothing of the user's absorbed after it. Errors, cut-offs and a stuck turn are told as ever, and so is notify_user.
const (
	PushEvery         = ""
	PushAsked         = assistantwire.PushAsked
	DispatchPushEvery = scheduledrun.DispatchPushEvery
)

func freezePushMode(push string) string { return scheduledrun.FreezePushMode(push) }

// PushesOnlyAsked: the task's runs push only what they ask for (notify_user).
func (t Task) PushesOnlyAsked() bool { return t.Push == PushAsked }

func defaultNewTaskPush(repeat string) string {
	if repeat != RepeatOnce {
		return PushAsked
	}
	return PushEvery
}

func checkPush(p string) error         { return scheduledrun.CheckPush(p) }
func pushArg(a string) (string, error) { return scheduledrun.PushArg(a) }

func pushText(t Task) string {
	return scheduledrun.PushText(t.PageID, t.PushesOnlyAsked(), t.SessionID)
}

func pushIn(raw map[string]json.RawMessage) (string, bool, error) { return scheduledrun.PushIn(raw) }

// isolateScheduledConversation keeps quiet runs and recurring runs out of the main chat.
// A quiet run needs its own delivery policy, and a recurring run keeps its own history.
// Group-wide posts need a dedicated execution conversation even for a one-off. Otherwise
// unrelated turns in the scheduling conversation could be broadcast to the group.
// A specific topic keeps its existing source conversation unless it could be main (#25018).
func isolateScheduledConversation(t *Task, mayBeMain func(string) bool) {
	group := IsFeishuDelivery(t.Delivery)
	topLevel := group && t.Delivery.ThreadID == ""
	if topLevel || t.SessionID != "" && (t.PushesOnlyAsked() || t.Repeat != RepeatOnce || group) && mayBeMain(t.SessionID) {
		t.SessionID = ""
	}
}

// quietConversation: session is the own conversation of a task that pushes only what its runs send. Another task
// does not run into it (runTask, toolScheduleFollowup): its turns would go unpushed there.
func (c *Component) quietConversation(ctx context.Context, session string) bool {
	if session == "" {
		return false
	}
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return false // nothing known
	}
	defer sc.Mu.Unlock()
	for _, t := range sc.Tasks {
		if t.PushesOnlyAsked() && t.RunSessionID == session {
			return true
		}
	}
	return false
}

// QuietTaskOwnFinish: sess is the own conversation of a push: "asked" task whose turn ended normally
// on a failure-reporting agent, and not the main conversation. Used by both mirror gating (quietTaskTurn)
// and completion push gating (notifyFinishedNow) so live schedule state stays consistent even before a
// snapshot refresh.
func (c *Component) QuietTaskOwnFinish(ctx context.Context, sess proto.Session) bool {
	if !c.quietConversation(ctx, sess.SessionID) {
		return false
	}
	main, known := c.host.KnownMain(ctx)
	if !known {
		return false // which conversation is the main one is not known: mirrored/pushed as ever
	}
	return assistantwire.QuietTaskFinish(sess, main)
}

// QuietScheduledInput: sess's turn that just ended normally was started by an asked scheduled input and carries
// nothing of the user's (quietTurnItems). The mode lives in the native transcript, so manager or node restarts need no
// in-memory conversation hold. Only conversations an asked task posts into are read.
func (c *Component) QuietScheduledInput(ctx context.Context, machine string, sess proto.Session) bool {
	if !sess.Assistant || !c.askedTaskPostsInto(ctx, sess.SessionID) {
		return false
	}
	main, known := c.host.KnownMain(ctx)
	if !known || !assistantwire.QuietTaskFinish(sess, main) {
		return false
	}
	items, read := c.host.LastTurnItems(ctx, machine, sess.SessionID)
	if !read || !quietTurnItems(items) {
		return false // an old or unavailable node cannot prove this answer belongs to a quiet input
	}
	// A completion callback may run after another turn started: the items read must be of the session the caller
	// judges. Compared by revision, not by LastText, which the node collapses and cuts to a snippet.
	current, ok := c.host.Session(ctx, machine, sess.SessionID)
	return ok && current.Status == sess.Status && current.Rev == sess.Rev && current.UpdatedAt.Equal(sess.UpdatedAt)
}

// askedTaskPostsInto: an asked task runs in session, as the conversation it came from, its own one, or its last run's.
func (c *Component) askedTaskPostsInto(ctx context.Context, session string) bool {
	if session == "" {
		return false
	}
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return false
	}
	defer sc.Mu.Unlock()
	for _, t := range sc.Tasks {
		if t.PushesOnlyAsked() && (t.SessionID == session || t.RunSessionID == session || t.LastSessionID == session) {
			return true
		}
	}
	return false
}

func quietTurnItems(items []proto.Item) bool {
	return scheduledrun.QuietTurnItems(items, TurnDurationKind, LaunchedIn)
}

// TurnDurationKind is the item kind of a turn's end as the transcript readers write it.
const TurnDurationKind = "turn_duration"

func askedScheduledSource(source *proto.MessageSource) bool {
	return scheduledrun.AskedScheduledSource(source)
}

// LaunchedIn reports whether note's background task was launched by a call among items.
func LaunchedIn(items []proto.Item, note *proto.TaskNote) bool {
	return scheduledrun.LaunchedIn(items, note)
}

// MayBeMain: session is the main conversation, or the settings could not be read to tell. A quiet task does not go on
// in such a conversation: the main one is never quiet.
func (c *Component) MayBeMain(ctx context.Context, session string) bool {
	return c.mayBeMainNow(ctx)(session)
}

// mayBeMainNow is mayBeMain with the settings read once, for a caller about to hold the schedule's lock.
func (c *Component) mayBeMainNow(ctx context.Context) func(string) bool {
	main, known := c.host.KnownMain(ctx)
	return func(session string) bool { return !known || session == main }
}
