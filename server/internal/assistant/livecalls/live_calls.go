package livecalls

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/reqbody"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistant/urgentcall"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The calls going on now on the owner's devices (#21320, docs/assistant/voice.md "Calls going on now"): which device
// a call is on, the conversation it talks in and since when, so another device shows it ("On a call on iPhone") and
// asks before calling too, and can end it. Kept in memory: a restarted manager starts empty, and the voice
// extension's next report (at most 20 s later) brings each voice call back.
//
//   - A voice call is the voice extension's to report with the hub's own token (PUT …/live-calls/{id} when it starts
//     and every 20 s, DELETE when it ends), or with its extension token holding agents.control when its
//     manager runs as a service of its own; one not reported for liveVoiceStale is over. An urgent call answered on a
//     phone is a voice call.
//   - A review meeting's call (#19127) is spoken on the device, with no voice socket: its answered report registers
//     it and its end removes it, or liveReviewMost after it was answered at the latest.
//   - The apps are told the list changed (live_calls) only when it does, never on a heartbeat: the hub's event log
//     keeps a bounded number of messages. Ending a call from another device marks it ending and names it in the
//     message, so the voice extension or the device on it hangs up.

const (
	liveVoiceStale   = 60 * time.Second // a voice call not reported for this long is over (it reports every 20 s)
	liveReviewMost   = (urgentcall.ReviewCallMaxSeconds + 60) * time.Second
	liveCallsMost    = 32 // calls kept at once
	liveDescribeWait = 3 * time.Second
)

// liveCallIDPattern is a call id as a reporter may name one.
var liveCallIDPattern = lazyre.New(`^[A-Za-z0-9_-]{1,64}$`)

type liveCall struct {
	call  assistantwire.LiveCall
	until time.Time // over then, unless reported again (a voice call)
}

// Calls is the registry; its zero value is empty. The root's Service keeps one (its calls), which New is handed.
type Calls struct {
	mu       sync.Mutex
	calls    map[assistantwire.LiveCallID]*liveCall
	sweep    *time.Timer // fires at the earliest until
	sweepGen uint64      // monotonic token fencing stale sweep callbacks
	d3Admit  func() bool // optional D3 handover admission predicate for new live calls
}

// SetD3Admit installs an optional admission check consulted before admitting a new live call
// (heartbeat refreshes for already-active calls remain allowed).
func (l *Calls) SetD3Admit(fn func() bool) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.d3Admit = fn
	l.mu.Unlock()
}

// list is the calls going on at now, the oldest first, and whether any was over (taken out).
func (l *Calls) list(now time.Time) ([]assistantwire.LiveCall, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	dropped := l.dropOverLocked(now)
	out := make([]assistantwire.LiveCall, 0, len(l.calls))
	for _, c := range l.calls {
		out = append(out, c.call)
	}
	slices.SortFunc(out, func(a, b assistantwire.LiveCall) int {
		if c := a.StartedAt.Compare(b.StartedAt); c != 0 {
			return c
		}
		return strings.Compare(string(a.ID), string(b.ID))
	})
	return out, dropped
}

func (l *Calls) dropOverLocked(now time.Time) bool {
	dropped := false
	for id, c := range l.calls {
		if !now.Before(c.until) {
			delete(l.calls, id)
			dropped = true
		}
	}
	return dropped
}

// known says whether id is going on at now, and whether it is being ended.
func (l *Calls) known(id assistantwire.LiveCallID, now time.Time) (known, ending bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	c, ok := l.calls[id]
	if !ok || !now.Before(c.until) {
		return false, false
	}
	return true, c.call.Ending
}

// put registers c, or refreshes it: until is when it is over unless put again. changed: the apps' list changed (a
// new call, or the conversation it talks in); ending: another device asked to end it; full: there was no room.
func (l *Calls) put(c assistantwire.LiveCall, until, now time.Time) (changed, ending, full bool) {
	changed, ending, full, _ = l.putChecked(c, until, now)
	return changed, ending, full
}

func (l *Calls) putChecked(c assistantwire.LiveCall, until, now time.Time) (changed, ending, full, d3Closed bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	changed = l.dropOverLocked(now)
	if l.calls == nil {
		l.calls = map[assistantwire.LiveCallID]*liveCall{}
	}
	if was, ok := l.calls[c.ID]; ok {
		if was.call.MachineID != c.MachineID || was.call.SessionID != c.SessionID {
			was.call.MachineID, was.call.SessionID, changed = c.MachineID, c.SessionID, true
		}
		was.until = until
		return changed, was.call.Ending, false, false
	}
	if l.d3Admit != nil && !l.d3Admit() {
		return changed, false, false, true
	}
	if len(l.calls) >= liveCallsMost {
		return changed, false, true, false
	}
	c.Ending = false
	l.calls[c.ID] = &liveCall{call: c, until: until}
	return true, false, false, false
}

// remove takes id out; false when it was not there.
func (l *Calls) remove(id assistantwire.LiveCallID) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, ok := l.calls[id]
	delete(l.calls, id)
	return ok
}

// end marks id as being ended; false when it is not going on at now.
func (l *Calls) end(id assistantwire.LiveCallID, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	c, ok := l.calls[id]
	if !ok || !now.Before(c.until) {
		return false
	}
	c.call.Ending = true
	return true
}

// ActiveCount returns the number of live voice or review calls active at now.
func (l *Calls) ActiveCount(now time.Time) int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.dropOverLocked(now)
	return len(l.calls)
}

// nextOver is the earliest until; zero with no call.
func (l *Calls) nextOver() time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.nextOverLocked()
}

func (l *Calls) nextOverLocked() time.Time {
	var at time.Time
	for _, c := range l.calls {
		if at.IsZero() || c.until.Before(at) {
			at = c.until
		}
	}
	return at
}

// liveCallsChanged tells the apps the list changed; end names the calls another device asked to end.
func (c *Component) liveCallsChanged(ctx context.Context, end ...assistantwire.LiveCallID) {
	c.host.BroadcastLiveCalls(ctx, end...)
	c.armLiveSweep()
}

// armLiveSweep has the registry looked at when its earliest call is over, so the apps hear of a call that stopped
// being reported without anyone reading the list.
func (c *Component) armLiveSweep() {
	c.calls.mu.Lock()
	defer c.calls.mu.Unlock()
	c.armLiveSweepLocked()
}

func (c *Component) armLiveSweepLocked() {
	if c.calls.sweep != nil {
		c.calls.sweep.Stop()
		c.calls.sweep = nil
	}
	c.calls.sweepGen++
	at := c.calls.nextOverLocked()
	if at.IsZero() {
		return
	}
	gen := c.calls.sweepGen
	c.calls.sweep = time.AfterFunc(time.Until(at)+time.Second, func() {
		if _, dropped := c.calls.list(time.Now()); dropped {
			c.liveCallsChanged(context.Background())
			return
		}
		c.calls.mu.Lock()
		defer c.calls.mu.Unlock()
		if c.calls.sweepGen != gen {
			return
		}
		c.armLiveSweepLocked()
	})
}

// describeDevice is the owner's device by credential id, as the hub names it; its id alone when the hub cannot say
// (an older hub, a credential that is gone).
func (c *Component) describeDevice(ctx context.Context, id wireids.DeviceID) assistantwire.OwnerDevice {
	ctx, cancel := context.WithTimeout(ctx, liveDescribeWait)
	defer cancel()
	var out assistantwire.DevicesDescribed
	if err := c.host.AppCall(ctx, assistantwire.AppDevices, assistantwire.DevicesDescribeMethod, assistantwire.DevicesDescribe{Ids: []wireids.DeviceID{id}}, &out); err == nil {
		for _, d := range out.Devices {
			if d.ID == id {
				return d
			}
		}
	}
	return assistantwire.OwnerDevice{ID: id}
}

// ReviewCallLive registers or removes review meeting call uc after the device it is on (that credential) reported
// state (#19127): answered puts it, an end takes it out.
func (c *Component) ReviewCallLive(ctx context.Context, uc db.UrgentCall, state string, device wireids.DeviceID, now time.Time) {
	id := assistantwire.LiveCallID(uc.ID)
	switch state {
	case urgentcall.CallAnswered:
		if device == "" {
			return // the hub's own token: no device to show it on
		}
		if known, _ := c.calls.known(id, now); known {
			return
		}
		call := assistantwire.LiveCall{ID: id, Kind: assistantwire.LiveCallKindReview, Device: c.describeDevice(ctx, device),
			MachineID: wireids.MachineID(uc.MachineID), SessionID: wireids.SessionID(uc.Conversation), StartedAt: now}
		if uc.AnsweredAt != nil {
			call.StartedAt = *uc.AnsweredAt
		}
		if changed, _, _ := c.calls.put(call, call.StartedAt.Add(liveReviewMost), now); changed {
			c.liveCallsChanged(ctx)
		}
	case urgentcall.CallEnded, urgentcall.CallDeclined, urgentcall.CallMissed:
		if c.calls.remove(id) {
			c.liveCallsChanged(ctx)
		}
	}
}

// ---- the routes ----

// Routes serves the calls' routes: the list, a reporter's report and end, and another device's end.
func (c *Component) Routes() {
	c.host.Handle("GET /api/v1/assistant/live-calls", c.getLiveCalls)
	c.host.Handle("PUT /api/v1/assistant/live-calls/{id}", c.putLiveCall)
	c.host.Handle("DELETE /api/v1/assistant/live-calls/{id}", c.deleteLiveCall)
	c.host.Handle("POST /api/v1/assistant/live-calls/{id}/end", c.postLiveCallEnd)
}

func liveErr(w http.ResponseWriter, status int, code string) {
	apierr.WriteCode(w, status, "live_call_"+code, i18n.Err("assistant-live_calls."+code))
}

// errOtherManager: an extension's live-call report names a machine or session that is not its manager's
// (docs/assistant/managers.md "Ownership"); answered 403 other_manager.
var errOtherManager = errors.New("this extension's manager does not own it")

// extensionReporter: r comes with an extension's token (not the hub's own token or a device's).
func extensionReporter(r *http.Request) bool {
	return r.Header.Get(assistantwire.RoleHeader) == roleExtension && r.Header.Get(assistantwire.ExtensionHeader) != ""
}

// callReporter: r comes with the hub's own token (the built-in voice extension on the hub's manager), or with an
// extension's token that holds agents.control (extwire.RouteScopes; the hub relays an extension's request
// here only for the routes its granted scopes open), as the built-in voice extension does when its manager runs as a
// service of its own. No device reports a call.
func callReporter(r *http.Request) bool {
	if r.Header.Get(extwire.HeaderDevice) != "" {
		return false
	}
	return requestrole.Full(r) || extensionReporter(r)
}

// ownSignedInDevice: r came from one of the owner's own signed-in apps (a full device credential, not a pairing one,
// the master token or an extension).
func ownSignedInDevice(r *http.Request) bool {
	role := r.Header.Get(assistantwire.RoleHeader)
	return role == roleFull && r.Header.Get(extwire.HeaderDevice) != "" && r.Header.Get(extwire.HeaderPaired) != "1"
}

// getLiveCalls lists the calls; here marks those on the device asking (its credential), so it shows the others.
func (c *Component) getLiveCalls(w http.ResponseWriter, r *http.Request) {
	calls, dropped := c.calls.list(time.Now())
	if dropped {
		c.liveCallsChanged(r.Context())
	}
	if asker := wireids.DeviceID(r.Header.Get(extwire.HeaderDevice)); asker != "" {
		for i := range calls {
			calls[i].Here = calls[i].Device.ID == asker
		}
	}
	apierr.WriteJSON(w, assistantwire.LiveCalls{Calls: calls})
}

func (c *Component) putLiveCall(w http.ResponseWriter, r *http.Request) {
	if !callReporter(r) {
		liveErr(w, http.StatusForbidden, "reporter")
		return
	}
	id := r.PathValue("id")
	var body assistantwire.LiveCallReport
	if err := reqbody.Decode(w, r, &body, 4<<10); err != nil {
		reqbody.WriteErr(w, err, err)
		return
	}
	now := time.Now()
	if !liveCallIDPattern.MatchString(id) || body.DeviceID == "" || body.MachineID == "" || body.SessionID == "" || body.StartedAt.IsZero() {
		liveErr(w, http.StatusBadRequest, "invalid")
		return
	}
	if extensionReporter(r) {
		if _, ok := c.host.Device(r.Context(), string(body.MachineID)); !ok {
			apierr.WriteCode(w, http.StatusForbidden, "other_manager", errOtherManager)
			return
		}
		if _, ok := c.host.Session(r.Context(), string(body.MachineID), string(body.SessionID)); !ok {
			apierr.WriteCode(w, http.StatusForbidden, "other_manager", errOtherManager)
			return
		}
	}
	call := assistantwire.LiveCall{ID: assistantwire.LiveCallID(id), Kind: assistantwire.LiveCallKindVoice, Device: assistantwire.OwnerDevice{ID: body.DeviceID},
		MachineID: body.MachineID, SessionID: body.SessionID, StartedAt: body.StartedAt}
	if body.StartedAt.After(now) {
		call.StartedAt = now
	}
	if known, _ := c.calls.known(call.ID, now); !known {
		call.Device = c.describeDevice(r.Context(), body.DeviceID) // once, when it starts: the heartbeat asks nothing
	}
	changed, ending, full, d3Closed := c.calls.putChecked(call, now.Add(liveVoiceStale), now)
	if changed {
		c.liveCallsChanged(r.Context())
	}
	if d3Closed {
		w.Header().Set("Retry-After", "5")
		http.Error(w, "manager handover in progress", http.StatusServiceUnavailable)
		return
	}
	if full {
		liveErr(w, http.StatusServiceUnavailable, "full")
		return
	}
	apierr.WriteJSON(w, assistantwire.LiveCallReported{Ending: ending})
}

func (c *Component) deleteLiveCall(w http.ResponseWriter, r *http.Request) {
	if !callReporter(r) {
		liveErr(w, http.StatusForbidden, "reporter")
		return
	}
	if c.calls.remove(assistantwire.LiveCallID(r.PathValue("id"))) {
		c.liveCallsChanged(r.Context())
	}
	w.WriteHeader(http.StatusNoContent)
}

// postLiveCallEnd asks the device a call is on to hang up: from one of the owner's own signed-in devices only.
func (c *Component) postLiveCallEnd(w http.ResponseWriter, r *http.Request) {
	if !ownSignedInDevice(r) {
		liveErr(w, http.StatusForbidden, "not_yours")
		return
	}
	id := assistantwire.LiveCallID(r.PathValue("id"))
	if !c.calls.end(id, time.Now()) {
		liveErr(w, http.StatusNotFound, "not_found")
		return
	}
	c.liveCallsChanged(r.Context(), id)
	w.WriteHeader(http.StatusNoContent)
}
