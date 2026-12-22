package voice

import (
	"context"
	"net/url"
	"slices"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona-extensions/extensions/voice/internal/assistantwire"
	"github.com/nwverse/persona-extensions/extensions/voice/internal/i18n"
	"github.com/nwverse/persona-extensions/extensions/voice/internal/wireids"
)

// The calls going on now (#21320, docs/assistant/voice.md "Calls going on now"): the assistant manager keeps which of
// the owner's devices is on a call, so another one shows it and can end it. This extension reports each of its calls
// bound to a conversation (not dictation, and not one with no device to show it on: the hub's own token) when it
// starts, every liveBeat while it lasts and when it ends; the manager forgets one not reported for a minute. Ending it
// from another device comes as the live_calls message naming it (hublink.go), or as ending in a report's answer when
// that message was missed: the call ends with ended_elsewhere.

// liveBeat is how often a call is reported while it lasts (the manager forgets one after 60 s without).
var liveBeat = 20 * time.Second

// liveCallsPath is the manager's registry.
const liveCallsPath = "/api/v1/assistant/live-calls/"

// liveCall is a conversation's place in the registry.
type liveCall struct {
	id               string    // its id there: random, so a restarted extension never reuses one
	device           string    // the credential the call came in on
	machine, session string    // the conversation it is bound to, as its start said (target, once bound, wins)
	started          time.Time // when the call opened
	ended            atomic.Bool
	warned           atomic.Bool // a failed report was logged (once, until one works)
}

// liveOf is the call's place among the calls going on now (nil: not one to report).
func (c *conversation) liveOf() *liveCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.live
}

// liveRef is the conversation the call talks in now.
func (c *conversation) liveRef() (machine, session string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.target != nil && c.target.MachineID != "" && c.target.SessionID != "" {
		return c.target.MachineID, c.target.SessionID
	}
	return c.live.machine, c.live.session
}

// reportLive keeps the manager told of this call until its context ends, then says it ended. It returns at once when
// the call is not one to report.
func (c *conversation) reportLive() {
	l := c.liveOf()
	if l == nil {
		return
	}
	t := time.NewTicker(liveBeat)
	defer t.Stop()
	for {
		c.putLive()
		select {
		case <-t.C:
		case <-c.ctx.Done():
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := c.pl.hub.call(ctx, "DELETE", liveCallsPath+url.PathEscape(l.id), nil, nil); err != nil {
				c.logf("live call: could not say it ended: %s", failure(err))
			}
			return
		}
	}
}

// putLive reports the call once; its answer says whether another device asked to end it.
func (c *conversation) putLive() {
	l := c.liveOf()
	machine, session := c.liveRef()
	var out assistantwire.LiveCallReported
	err := c.pl.hub.call(c.ctx, "PUT", liveCallsPath+url.PathEscape(l.id), assistantwire.LiveCallReport{DeviceID: wireids.DeviceID(l.device),
		MachineID: wireids.MachineID(machine), SessionID: wireids.SessionID(session), StartedAt: l.started}, &out)
	switch {
	case err != nil && c.ctx.Err() == nil:
		if !l.warned.Swap(true) {
			c.logf("live call: report failed (other devices won't show this call): %s", failure(err))
		}
	case err == nil:
		l.warned.Store(false)
		if out.Ending {
			c.endedElsewhere()
		}
	}
}

// endedElsewhere ends the call because another of the owner's devices asked to (ended: once).
func (c *conversation) endedElsewhere() {
	if l := c.liveOf(); l == nil || l.ended.Swap(true) {
		return
	}
	c.logf("ended from another device")
	c.failCode(codeEndedElsewhere, i18n.T(c.language(), "voice-session.ended_elsewhere"), true)
}

// endLiveCalls ends the open calls named ids (the live_calls message's end); it never waits on a call.
func (pl *Plugin) endLiveCalls(ids []string) {
	pl.open.Range(func(k, _ any) bool {
		c := k.(*conversation)
		if l := c.liveOf(); l != nil && slices.Contains(ids, l.id) {
			go c.endedElsewhere()
		}
		return true
	})
}
