package hooks

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
)

var (
	// ReplayNotifyTimeout bounds one replayed notification.
	ReplayNotifyTimeout = 5 * time.Second
	// ReplayRetryAfter are the waits before a connection tries again what the manager did not take: the session state
	// (reloadState, node.go) and the notifications its replay kept (RetryNotifications). The last one repeats.
	ReplayRetryAfter = []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute}
	// ReplayGoneGrace: after a notification timed out, how long the replay looks whether the connection went with it
	// (then no try is counted).
	ReplayGoneGrace = 250 * time.Millisecond
)

// replaySpool hands the manager what standby took, in order, then opens the gate for new hooks (replayed).
//
// It waits for the session state first (takesReport needs it: an empty state takes every session for one Persona does
// not report for, and a notification's pane for no session). When the first try of the state fails, the replay is held
// until a later try brings it (reloadState), and the gate opens at once: new hooks never wait for the hold. A replay
// that runs after new hooks went ahead of it leaves what they moved on alone (ReplayAhead).
//
// An entry goes from the file once it was sent (spoolRemovals: in one rewrite every SpoolRemoveEvery entries and at the
// end); a hook event that could not be sent stops the replay (the connection is gone), and the rest stays for the next
// one. A notification the manager refused, did not answer, or could not take now stays too; retry says whether one is
// left for RetryNotifications on this connection. One the manager got twice (the node stopped between sending it and
// taking it out) it drops by spool_id.
func (n *Replay) Run(ctx context.Context, sp *Spool, replayed chan struct{}, stateReady, stateMissed <-chan struct{}) (retry bool) {
	var once sync.Once
	openGate := func() { once.Do(func() { close(replayed) }) }
	defer openGate()
	defer n.ahead.finish() // before the gate opens: hooks after it are not ahead
	// Control-plane sync barrier: wait until authoritative stop-loss directives have synced (or legacy N-1 fallback
	// fired) even when stateMissed closes first, so cancelled offline backlog never executes before syncing.
	if n.controlReady != nil {
		select {
		case <-n.controlReady:
		case <-ctx.Done():
			return false
		}
	}
	if len(sp.Load()) == 0 {
		return false
	}
	select {
	case <-stateReady:
	case <-stateMissed:
		n.logf("spool: the session state did not come from the manager; %d kept until it does", len(sp.Load()))
		openGate()
		select {
		case <-stateReady:
		case <-ctx.Done():
			return false
		}
	case <-ctx.Done():
		return false
	}
	sp.replayMu.Lock() // the last connection's replay may still be on its last entry
	defer sp.replayMu.Unlock()
	sent, stale, ahead, blocked := 0, 0, 0, 0
	later := false // a notification timed out, or the hub is away: the others wait for the retries, not the gate
	defer func() {
		if sent+stale+ahead+blocked > 0 {
			n.logf("spool: replayed %d taken while the manager was away (%d too old, %d behind new hooks, %d stop-loss blocked: dropped)", sent, stale, ahead, blocked)
		}
	}()
	done := spoolRemovals{sp: sp, logf: n.logf}
	defer done.flush() // on every return, before replayMu is let go: the next replay never sees what this one handed over
	seen := make(map[string]bool)
	for _, e := range sp.Load() {
		if seen[e.ID] {
			continue
		}
		seen[e.ID] = true
		if ctx.Err() != nil {
			return false
		}
		switch {
		case time.Since(e.At) > SpoolMaxAge:
			stale++
		case n.allowEntry != nil && !n.allowEntry(e.Kind, e.Request):
			blocked++
		case e.Kind == "hook" && n.ahead.Behind(e):
			n.replayQuestion(e) // stale news is dropped, but a resumed hook still needs its exact question state
			ahead++             // its session had a new hook since: older news than what the manager heard
		case e.Kind == "hook":
			if err := n.ReplayHook(e); err != nil {
				return false // a hook.event write fails only when the connection is gone: all kept for the next one
			}
			sent++
		case e.Kind == "notify":
			if later {
				retry = true // kept, untried, for the retries
				continue
			}
			switch r := n.ReplayNotify(ctx, sp, e); r {
			case NotifyGone:
				return false // it and the rest stay for the next connection, no try counted
			case notifySent:
				sent++
			default:
				// Kept (the rest goes on, so the hook events after it keep their order), or dropped.
				retry = retry || r != notifyDropped
				later = later || r == notifyTimedOut || r == notifyHubAway
				continue
			}
		}
		done.add(e.ID)
	}
	return retry
}

// ReplayAhead is what live hooks did on a connection before its replay was done: hooks go first when the replay is
// held for the session state. The replay then drops the kept events of a
// session that had a new hook (the manager heard newer news of it), and binds no pane a new hook bound to the session
// it had before.
type ReplayAhead struct {
	mu       sync.Mutex
	done     bool
	sessions map[string]bool
	panes    map[string]bool
}

// note records a live hook that passed the replay gate, unless the replay is done. A resumed hook is not news: it
// asks again for an event reported already, or kept by standby (which told it to retry), whose kept copy the replay
// still has to hand over. A report-only hook binds no pane, so its pane is not taken.
func (a *ReplayAhead) Note(req nodeclient.Request) {
	var in hookwire.Input
	if req.Resume || json.Unmarshal(req.Input, &in) != nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.done {
		return
	}
	if nodeclient.ValidSessionID(string(in.SessionID)) {
		if a.sessions == nil {
			a.sessions = map[string]bool{}
		}
		a.sessions[string(in.SessionID)] = true
	}
	if req.Pane != "" && !req.ReportOnly {
		if a.panes == nil {
			a.panes = map[string]bool{}
		}
		a.panes[req.Pane] = true
	}
}

// behind: a kept hook event of a session that had a live hook since.
func (a *ReplayAhead) Behind(e spoolEntry) bool {
	var in hookwire.Input
	if json.Unmarshal(e.Request.Input, &in) != nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sessions[string(in.SessionID)]
}

// paneTaken: a live hook bound pane since.
func (a *ReplayAhead) PaneTaken(pane string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.panes[pane]
}

func (a *ReplayAhead) finish() {
	a.mu.Lock()
	a.done, a.sessions, a.panes = true, nil, nil
	a.mu.Unlock()
}

// What became of one replayed notification.
const (
	notifySent     = iota // handed over: it leaves the spool
	NotifyGone            // the connection is gone: kept, no try counted
	notifyBusy            // the manager still has an earlier try (nodeproto.ErrSpoolBusy): kept, no try counted
	notifyHubAway         // the manager cannot reach the hub now (nodeproto.ErrHubAway): kept, no try counted
	notifyRefused         // refused: kept, a try counted
	notifyTimedOut        // not answered in ReplayNotifyTimeout: kept, a try counted
	notifyDropped         // refused for good, or once too often: gone from the spool
)

// ReplayNotify hands the manager one kept notification. It counts a failed try (sp.failed) when it was refused or not
// answered, and drops one that can never be sent; it does not remove a sent one.
func (n *Replay) ReplayNotify(ctx context.Context, sp *Spool, e spoolEntry) int {
	cctx, cancel := context.WithTimeout(ctx, ReplayNotifyTimeout)
	req := e.Request
	req.Pane = n.ownPane(req.Pane) // kept as the client sent it (serveSock translates live ones)
	rep, err := n.notifyCall(cctx, req, e.ID)
	timedOut := cctx.Err() != nil && ctx.Err() == nil
	cancel()
	if err == nil && rep.Error != "" { // refused before the manager was asked (empty, not JSON): never sendable
		n.logf("spool: notification %s dropped: %s", e.ID, rep.Error)
		if rerr := sp.remove(e.ID); rerr != nil {
			n.logf("spool: %v", rerr)
		}
		return notifyDropped
	}
	var refused *rpc.Error
	var r int
	switch {
	case err == nil:
		return notifySent
	case errors.Is(err, rpc.ErrClosed):
		return NotifyGone
	case errors.As(err, &refused) && refused.Code == nodeproto.ErrSpoolBusy:
		return notifyBusy
	case errors.As(err, &refused) && refused.Code == nodeproto.ErrHubAway:
		return notifyHubAway
	case errors.As(err, &refused):
		r = notifyRefused
	case timedOut && !n.peerGone(ctx):
		r = notifyTimedOut
	default:
		return NotifyGone // the connection went (maybe right at the deadline)
	}
	drop, ferr := sp.failed(e.ID)
	n.logf("spool: notification %s not handed over (%v); dropped: %v %v", e.ID, err, drop, ferr)
	if drop {
		return notifyDropped
	}
	return r
}

// peerGone says whether the connection ended, waiting ReplayGoneGrace for a close that came with a timeout.
func (n *Replay) peerGone(ctx context.Context) bool {
	t := time.NewTimer(ReplayGoneGrace)
	defer t.Stop()
	select {
	case <-n.disconnected:
		return true
	case <-ctx.Done():
		return true
	case <-t.C:
		return false
	}
}

// RetryWait is the wait before try i+2 of something this connection tries again (ReplayRetryAfter).
func RetryWait(i int) time.Duration { return ReplayRetryAfter[min(i, len(ReplayRetryAfter)-1)] }

// SleepContext waits d, false when ctx ends first.
func SleepContext(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// RetryNotifications tries again, on this connection, the notifications its replay kept: after each wait of
// ReplayRetryAfter (the last one repeating), until none is left or the connection ends. Refusals count, so one goes
// after SpoolTriesMost of them; "not now" answers (the manager still sending it, or away from the hub) do not, and
// only the age limit (SpoolMaxAge, from when standby took it) bounds those. New hooks do not wait for this: the gate
// opened with the replay.
func (n *Replay) RetryNotifications(ctx context.Context, sp *Spool) {
	for i := 0; ; i++ {
		if !SleepContext(ctx, RetryWait(i)) || !n.RetryNotificationsOnce(ctx, sp) {
			return
		}
	}
}

// RetryNotificationsOnce is one round of RetryNotifications; it says whether one is left to try again.
func (n *Replay) RetryNotificationsOnce(ctx context.Context, sp *Spool) (again bool) {
	sp.replayMu.Lock()
	defer sp.replayMu.Unlock()
	done := spoolRemovals{sp: sp, logf: n.logf}
	defer done.flush()
	seen := make(map[string]bool)
	for _, e := range sp.Load() {
		if seen[e.ID] {
			continue
		}
		seen[e.ID] = true
		if e.Kind != "notify" {
			continue // a hook entry left by a connection that dropped: the next connection's replay has it
		}
		if ctx.Err() != nil {
			return false
		}
		if time.Since(e.At) > SpoolMaxAge {
			n.logf("spool: notification %s too old, dropped unsent", e.ID)
			done.add(e.ID)
			continue
		}
		if n.allowEntry != nil && !n.allowEntry(e.Kind, e.Request) {
			n.logf("spool: notification %s blocked by stop-loss, dropped unsent", e.ID)
			done.add(e.ID)
			continue
		}
		switch n.ReplayNotify(ctx, sp, e) {
		case NotifyGone:
			return false
		case notifySent:
			n.logf("spool: notification %s handed over on a retry", e.ID)
			done.add(e.ID)
		case notifyBusy, notifyRefused:
			again = true
		case notifyTimedOut, notifyHubAway:
			return true // the manager cannot take any now: the rest waits for the next round, untried
		}
	}
	return again
}

// replayQuestion restores the lifecycle of a managed AskUserQuestion without creating a card. It also runs for an
// event whose stale hook.event is dropped: that filtering is only about news, never about a live hook's pairing (#2382).
func (n *Replay) replayQuestion(e spoolEntry) {
	var in hookwire.Input
	if json.Unmarshal(e.Request.Input, &in) != nil || e.Request.ReportOnly || in.ToolName != "AskUserQuestion" {
		return
	}
	switch in.HookEventName {
	case "PreToolUse":
		n.questions.Before(in, e.At)
	case "PermissionRequest":
		n.questions.Pair(in, e.Request.Attempt, false, e.At)
	case "PostToolUse":
		n.questions.Complete(in, e.At)
	}
}

// ReplayHook is what handleHook does with an event before it asks the phone (bookkeeping and the report), for a hook
// that standby answered: no card, it is long over or asks again by itself.
func (n *Replay) ReplayHook(e spoolEntry) error {
	req := e.Request
	req.Pane = n.ownPane(req.Pane)
	var in hookwire.Input
	if json.Unmarshal(req.Input, &in) != nil {
		return nil
	}
	stopSig, ok := n.observe(req, in, e.At)
	if !ok {
		return nil
	}
	n.replayQuestion(e)
	p := hookEventParams(in, stopSig, req.ReportOnly)
	p.SpoolID, p.SpooledAt = e.ID, e.At
	return n.send(p)
}

// Replay has no authority to ask for, issue or consume an execution grant.
// It can restore question pairing and publish observations and notifications.
type Replay struct {
	ahead        *ReplayAhead
	questions    *Questions
	ownPane      func(string) string
	observe      func(nodeclient.Request, hookwire.Input, time.Time) (string, bool)
	send         func(event) error
	notifyCall   func(context.Context, nodeclient.Request, string) (nodeclient.NotifyReply, error)
	disconnected <-chan struct{}
	controlReady <-chan struct{}
	allowEntry   func(kind string, req nodeclient.Request) bool
	logf         func(string, ...any)
}

// WithControlBarrier configures an optional control-plane readiness channel and per-entry predicate
// evaluated before replaying spooled entries or opening the live-hook gate.
func (n *Replay) WithControlBarrier(controlReady <-chan struct{}, allowEntry func(kind string, req nodeclient.Request) bool) *Replay {
	if n == nil {
		return nil
	}
	n.controlReady = controlReady
	n.allowEntry = allowEntry
	return n
}

func NewReplay(peer *rpc.Peer, ahead *ReplayAhead, questions *Questions, ownPane func(string) string, observe func(nodeclient.Request, hookwire.Input, time.Time) (string, bool), notify func(context.Context, nodeclient.Request, string) (nodeclient.NotifyReply, error), logf func(string, ...any)) *Replay {
	return &Replay{ahead: ahead, questions: questions, ownPane: ownPane, observe: observe, notifyCall: notify, logf: logf,
		send: func(p event) error { return peer.Notify("hook.event", p) }, disconnected: peer.Done()}
}
