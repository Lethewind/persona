package views

import (
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

// The views' test hooks (#23800): what only the root's integration tests take of the views' state, which they seed
// and read through the Service. Each goes when the last test that uses it moves into the component.

// SetTimelineImportanceChat makes the timeline's importance judge ask m instead of its purpose's model (nil: the
// purpose's again; timeline_importance.go).
func (c *Component) SetTimelineImportanceChat(m timelineImportanceChatModel) {
	c.timelineImportanceChatFP = ""
	if m != nil {
		c.timelineImportanceChatFP = "override:" + randomHex(16)
	}
	c.timelineImportanceChat = m
}

// WaitTimelineImportance waits until the importance judge's jobs have finished.
func (c *Component) WaitTimelineImportance() { c.timelineImportanceWorkers.wg.Wait() }

// TimelineImportanceInCooldown: the importance judge holds (machine, session) back at now after a failed call.
func (c *Component) TimelineImportanceInCooldown(machine wireids.MachineID, session wireids.SessionID, now time.Time) bool {
	return c.timelineImportanceWorkers.inCooldown(machine, session, now)
}

// PageEventWaiting is whether ui's invalidation waits to be told, and when ui was last told (pages_events.go).
func (c *Component) PageEventWaiting(ui string) (waiting bool, last time.Time) {
	e := &c.pages.events
	e.mu.Lock()
	defer e.mu.Unlock()
	_, waiting = e.queue.pending[ui]
	return waiting, e.queue.last[ui]
}

// PageRefreshOf is page id's refresh while one runs (pages_watch_ui.go): its state, when its routine started, and
// whether its turn is watched.
func (c *Component) PageRefreshOf(id string) (state string, startAt time.Time, watching, ok bool) {
	rs := &c.pages.events.refresh
	rs.mu.Lock()
	defer rs.mu.Unlock()
	e := rs.active[id]
	if e == nil {
		return "", time.Time{}, false, false
	}
	return e.state, e.startAt, e.watching, true
}

// PagesPreempted counts the tap deliveries that would have interrupted a turn (pages_actions.go: it must stay 0).
func (c *Component) PagesPreempted() int64 { return c.pages.preempted.Load() }

// ViewActionWaits are the card actions' retry waits (view_actions.go): the tick, which the root's wake-up test
// lengthens so only a wake-up retries, and the give-up age, which its expiry tests date their actions past.
func ViewActionWaits() (tick, giveUp *time.Duration) { return &viewActionTick, &viewActionGiveUp }

// The bounds of the view errors one message tells (view_errors.go): how many replies, how many problems in all, and
// the runes of one problem. The root's TestContextViewErrorsAreBounded holds what the Service's Context tells to them;
// production code reads the component's own unexported names.
const (
	ViewErrorRepliesPerMessage = viewErrorReplies
	ViewErrorLinesPerMessage   = viewErrorLines
	ViewErrorRunesPerLine      = viewErrorRunes
)
