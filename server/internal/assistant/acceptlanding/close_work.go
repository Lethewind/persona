package acceptlanding

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// SessionActiveWork classifies live loop, background, monitor, subagent, and
// scheduled-wake activity on a session for task-close protection.
func SessionActiveWork(c proto.Session, reportedWake time.Time, sameTurn bool, now time.Time) (items, kinds []string, wakeAt time.Time) {
	if c.Loop != nil && (c.Loop.Kind != "wakeup" || c.Loop.NextAt.After(now)) {
		items, kinds = append(items, "loop ("+c.Loop.Kind+")"), append(kinds, assistantwire.TodoStillRunningKindLoop)
	}
	background, monitor := false, false
	for bg := range c.BlockingBackground() {
		if bg.EndedAt != nil || bg.ExpiresAt != nil && !bg.ExpiresAt.After(now) {
			continue
		}
		if bg.Kind == "monitor" {
			monitor = true
		} else {
			background = true
		}
	}
	for _, sub := range c.Subagents {
		background = background || sub.Running
	}
	if background {
		items, kinds = append(items, "background work"), append(kinds, assistantwire.TodoStillRunningKindBackground)
	}
	if monitor {
		items, kinds = append(items, "monitor"), append(kinds, assistantwire.TodoStillRunningKindMonitor)
	}
	wakeAt = reportedWake
	if c.Work != nil && c.Work.WakeAt.After(now) {
		wakeAt = c.Work.WakeAt
	} else if !wakeAt.After(now) || !sameTurn {
		wakeAt = time.Time{}
	}
	if !wakeAt.IsZero() {
		items, kinds = append(items, "scheduled wake"), append(kinds, assistantwire.TodoStillRunningKindWake)
	}
	return items, kinds, wakeAt
}

// ShouldConfirmOwnerPass reports whether an owner card press or reply targets an
// open, non-stale verification round and should confirm closing active work.
func ShouldConfirmOwnerPass(done, userCheck, acceptedZero, stale bool, askAskedAt time.Time, askMsgID string, askMsgs []string, card, askedAt, timeLayout string) bool {
	if done || !userCheck || !acceptedZero || stale {
		return false
	}
	if askedAt != "" {
		at, err := time.Parse(timeLayout, askedAt)
		return err == nil && askAskedAt.Equal(at)
	}
	return card == "" || card == askMsgID || slices.Contains(askMsgs, card)
}
