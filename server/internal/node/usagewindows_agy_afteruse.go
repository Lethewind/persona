package node

import (
	"context"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/agy/usagedir"
	"github.com/nwverse/persona/server/internal/agentexec/usagequota/orchestrator"
	"github.com/nwverse/persona/server/internal/proto"
)

// After-use reads of a managed Antigravity profile's quota. The queue/throttle
// state machine lives in agentexec/usagequota/orchestrator.AfterUseQueue; the
// root keeps the *Node probe binding, the shared agyProbes scheduling map and
// the runtime session tracking. The historical constants and thin methods are
// preserved as white-box call sites.

// agyUsageAfterUseGap is the least time between two reads of one account when the second is an after-use read.
const agyUsageAfterUseGap = orchestrator.AgyAfterUseGap

var (
	// agyUsageAfterUseDelay is how long after a use its read runs: the quota service has caught up by then, and uses
	// close together share the read.
	agyUsageAfterUseDelay = orchestrator.AgyAfterUseDelay
	// agyAfterUseProbe reads one profile account; tests replace it.
	agyAfterUseProbe = (*Node).probeAgyProfileUsage
)

// agyWorkingSession is a profile session this node saw working, on the runtime that lists it.
type agyWorkingSession struct {
	host     *runtimeConn
	launcher string
}

// afterUseDue reports whether an after-use read may run at now given the account's last probe.
func (p agyUsageProbe) afterUseDue(now time.Time) bool {
	return orchestrator.AfterUseDue(p.next, p.failed, now)
}

// afterUseQueue lazily builds the orchestrator queue owned by the root state. The runner goroutine starts before the
// first profile-use note or hub disable can arrive, so one-time publication keeps the pointer initialization
// race-free; the queue's own mutex protects its contents afterwards.
func (st *usageWindowsState) afterUseQueue() *orchestrator.AfterUseQueue {
	st.afterUseOnce.Do(func() {
		st.afterUse = orchestrator.NewAfterUseQueue()
	})
	return st.afterUse
}

// wakeAgyAfterUse is the channel that tells runAgyAfterUse its queue changed.
func (st *usageWindowsState) wakeAgyAfterUse() <-chan struct{} {
	return st.afterUseQueue().Wake()
}

// takeAgyAfterUse removes and returns the queued launcher whose read is due at now; otherwise how long until the next
// one is due, and ok false when nothing is queued.
func (st *usageWindowsState) takeAgyAfterUse(now time.Time) (launcher string, wait time.Duration, ok bool) {
	return st.afterUseQueue().TakeDue(now)
}

// noteAgyProfileUse queues an after-use read of launcher's account when launcher is a managed profile.
func (n *Node) noteAgyProfileUse(launcher string) {
	id, ok := strings.CutPrefix(launcher, agyProfilePrefix)
	if !ok || !validAgyProfileID(id) {
		return
	}
	st := &n.usageWin
	st.mu.Lock()
	off := st.off
	st.mu.Unlock()
	if off {
		return
	}
	st.afterUseQueue().QueueUse(launcher, agyUsageNow())
}

// noteAgyProfileTurns queues an after-use read for every profile session in h's list that this node saw working and
// that no longer is, or is gone from the list.
func (n *Node) noteAgyProfileTurns(h *runtimeConn, list []proto.Session) {
	if h == nil || h.agent() != agyAgent {
		return
	}
	var ended []string
	st := &n.usageWin
	st.mu.Lock()
	listed := make(map[string]bool, len(list))
	for i := range list {
		row := &list[i]
		if row.SessionID == "" {
			continue
		}
		listed[row.SessionID] = true
		if proto.ActiveAgySession(row) && strings.HasPrefix(row.Launcher, agyProfilePrefix) {
			if st.agyWorking == nil {
				st.agyWorking = map[string]agyWorkingSession{}
			}
			st.agyWorking[row.SessionID] = agyWorkingSession{host: h, launcher: row.Launcher}
			continue
		}
		if was, ok := st.agyWorking[row.SessionID]; ok && was.host == h {
			delete(st.agyWorking, row.SessionID)
			ended = append(ended, was.launcher)
		}
	}
	for id, was := range st.agyWorking {
		if was.host == h && !listed[id] || was.host != h && runtimeConnClosed(was.host) {
			delete(st.agyWorking, id)
			ended = append(ended, was.launcher)
		}
	}
	st.mu.Unlock()
	for _, launcher := range ended {
		n.noteAgyProfileUse(launcher)
	}
}

// runAgyAfterUse runs the queued after-use reads as they fall due, until ctx ends.
func (n *Node) runAgyAfterUse(ctx context.Context) {
	st := &n.usageWin
	wake := st.afterUseQueue().Wake()
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for ctx.Err() == nil {
		launcher, wait, ok := st.takeAgyAfterUse(agyUsageNow())
		if launcher != "" {
			n.readAgyProfileAfterUse(ctx, launcher)
			continue
		}
		if !ok {
			wait = time.Hour
		}
		timer.Reset(wait)
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-timer.C:
		}
	}
}

// readAgyProfileAfterUse reads launcher's account once, when afterUseDue allows it, and records the result as a polling
// round would: a reading replaces the account's sample and schedules its next read; a failure starts its error backoff
// and keeps the last sample.
func (n *Node) readAgyProfileAfterUse(ctx context.Context, launcher string) {
	id, ok := strings.CutPrefix(launcher, agyProfilePrefix)
	if !ok || !validAgyProfileID(id) {
		return
	}
	st := &n.usageWin
	st.round.Lock() // never alongside a polling round or another after-use read
	defer st.round.Unlock()
	started := agyUsageNow()
	st.mu.Lock()
	if st.off || st.cancel != nil || ctx.Err() != nil || !st.agyProbes[launcher].afterUseDue(started) {
		st.mu.Unlock()
		return
	}
	st.mu.Unlock()

	target := agyUsageLauncher{name: launcher, profileID: id}
	if n.dir != "" {
		target.usageRoot = filepath.Join(n.dir, usagedir.Folder)
	}
	probeCtx, cancel := context.WithTimeout(ctx, agyUsageProbeTimeout)
	account := agyAfterUseProbe(n, probeCtx, target)
	timedOut := probeCtx.Err() != nil
	cancel()

	st.mu.Lock()
	if st.off || ctx.Err() != nil {
		st.mu.Unlock()
		return
	}
	if st.agyProbes == nil {
		st.agyProbes = map[string]agyUsageProbe{}
	}
	read := !timedOut && len(account.Windows) > 0
	if read {
		st.agyProbes[launcher] = agyUsageProbe{next: started.Add(agyUsageMinInterval)}
		source := target.sourceKey()
		account.SourceKey, account.Launchers = source, []string{launcher}
		now := time.Now()
		st.setAccounts(mergeUsage(st.accounts, map[string]proto.UsageNodeAccount{source: account}, now), now)
	} else {
		st.agyProbes[launcher] = agyUsageProbe{next: started.Add(agyUsageErrorBackoff), failed: true}
	}
	st.mu.Unlock()
	if read {
		n.persistUsageWindows()
	}
}
