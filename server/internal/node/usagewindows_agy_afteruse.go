package node

import (
	"context"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/agy/usagedir"
	"github.com/nwverse/persona/server/internal/proto"
)

// After-use reads of a managed Antigravity profile's quota. The agy runtime reads its own account's quota when a turn
// ends, but skips profile channels, so a profile account that has just worked keeps the reading of the last polling
// round (usageWindowsEvery, and its own agyUsageMinInterval) while the manager ranks a cross-account pool by it. The node
// therefore reads that one account again shortly after it was used:
//
//   - a profile session's turn that this node saw end (working, then not), or a model request on a profile, queues the
//     profile's launcher; a launcher already queued stays queued once, so uses close together share one read;
//   - the read runs agyUsageAfterUseDelay later, alone: one at a time and never during a polling round;
//   - it is skipped while usage windows are off, during the account's error backoff, and when the account was read less
//     than agyUsageAfterUseGap ago. Its result sets the account's next scheduled read the way a polling round's does, so
//     a busy account is read at most once per agyUsageAfterUseGap and an idle one exactly as before.

// agyUsageAfterUseGap is the least time between two reads of one account when the second is an after-use read.
const agyUsageAfterUseGap = 2 * time.Minute

var (
	// agyUsageAfterUseDelay is how long after a use its read runs: the quota service has caught up by then, and uses
	// close together share the read.
	agyUsageAfterUseDelay = time.Minute
	// agyAfterUseProbe reads one profile account; tests replace it.
	agyAfterUseProbe = (*Node).probeAgyProfileUsage
)

// agyWorkingSession is a profile session this node saw working, on the runtime that lists it.
type agyWorkingSession struct {
	host     *runtimeConn
	launcher string
}

// afterUseDue reports whether an after-use read may run at now given the account's last probe: never during its error
// backoff, and never sooner than agyUsageAfterUseGap after its last successful read (which set next to that read's
// start plus agyUsageMinInterval).
func (p agyUsageProbe) afterUseDue(now time.Time) bool {
	if p.next.IsZero() {
		return true
	}
	if p.failed {
		return !now.Before(p.next)
	}
	return !now.Before(p.next.Add(agyUsageAfterUseGap - agyUsageMinInterval))
}

// wakeAgyAfterUse is the channel that tells runAgyAfterUse its queue changed. st.mu is held.
func (st *usageWindowsState) wakeAgyAfterUse() chan struct{} {
	if st.agyAfterUseWake == nil {
		st.agyAfterUseWake = make(chan struct{}, 1)
	}
	return st.agyAfterUseWake
}

// takeAgyAfterUse removes and returns the queued launcher whose read is due at now; otherwise how long until the next
// one is due, and ok false when nothing is queued.
func (st *usageWindowsState) takeAgyAfterUse(now time.Time) (launcher string, wait time.Duration, ok bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	var first time.Time
	for name, due := range st.agyAfterUse {
		if launcher == "" || due.Before(first) || due.Equal(first) && name < launcher {
			launcher, first = name, due
		}
	}
	if launcher == "" {
		return "", 0, false
	}
	if wait = first.Sub(now); wait > 0 {
		return "", wait, true
	}
	delete(st.agyAfterUse, launcher)
	return launcher, 0, true
}

// noteAgyProfileUse queues an after-use read of launcher's account when launcher is a managed profile.
func (n *Node) noteAgyProfileUse(launcher string) {
	id, ok := strings.CutPrefix(launcher, agyProfilePrefix)
	if !ok || !validAgyProfileID(id) {
		return
	}
	st := &n.usageWin
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.off {
		return
	}
	if _, queued := st.agyAfterUse[launcher]; queued {
		return
	}
	if st.agyAfterUse == nil {
		st.agyAfterUse = map[string]time.Time{}
	}
	st.agyAfterUse[launcher] = agyUsageNow().Add(agyUsageAfterUseDelay)
	select {
	case st.wakeAgyAfterUse() <- struct{}{}:
	default:
	}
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
	st.mu.Lock()
	wake := st.wakeAgyAfterUse()
	st.mu.Unlock()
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
