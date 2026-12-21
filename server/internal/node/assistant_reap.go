package node

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compaction"
	"github.com/nwverse/persona/server/internal/node/compactbeforeinput"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionexec/assistant"
)

// assistantIdleTimeout: how long an idle process is kept, unless the main conversation's release policy says otherwise
// (assistantRelease).
const assistantIdleTimeout = 20 * time.Minute

// assistantRelease is when the main conversation's idle process is let go and the context it is compacted at first,
// from the manager's idle compaction policy (assistant.idle_release_minutes, a saved assistant.idle_auto_compact_tokens,
// #12008). Zero values keep assistantIdleTimeout and the window's threshold (compactIdleAt).
type assistantRelease struct {
	after     time.Duration
	compactAt int
}

// releaseOf reads a policy's release fields via the node-free assistant core; one out of range stays zero.
func releaseOf(c assistantwire.IdleCompaction) assistantRelease {
	after, compactAt := assistant.ReleaseWindow(c)
	return assistantRelease{after: after, compactAt: compactAt}
}

// assistantReleases returns the release policy of each managed conversation (the main conversation
// and a direction lead attested with is_leader) that has one, from the policy the manager last sent
// with its messages (kept on its record, so it outlives a node restart). An ordinary side
// conversation's record never applies one even if a caller supplied a policy. Read without n.mu
// held: the reaper takes n.mu and each process's lock afterwards.
func (n *Node) assistantReleases(ids []string) map[string]assistantRelease {
	out := map[string]assistantRelease{}
	for _, id := range ids {
		st, ok := n.state.get(id)
		if !ok || (!st.IsMain && !st.IsLeader) || st.IdleCompaction == nil {
			continue
		}
		if r := releaseOf(st.IdleCompaction.Policy); r != (assistantRelease{}) {
			out[id] = r
		}
	}
	return out
}

// A process with background tasks or monitors running is kept: they are its children, and their notifications are
// what wakes the conversation up again. Past this long without a turn it is let go anyway (a forgotten `tail -f`).
const assistantTaskMaxIdle = 12 * time.Hour

// assistantInterrupt stops the current turn. claude -p has no interrupt over stdin, so the process is killed;
// the next message resumes the conversation from its transcript. Codex has turn/interrupt: the process stays.
func (n *Node) assistantInterrupt(id string) error {
	n.state.stopped(id, proto.StopUser)
	// An explicit Stop wins over any queued same-model or fallback continuation: cancelled before the session lock, a
	// recovery send that has not started gives up at once instead of holding Stop behind it (#3495).
	n.cancelExternalStartups(id)
	n.cancelAssistantRecovery(id)
	if n.stopAwaited(id) { // a message waits for the round's turn, holding the lock: it goes in now (assistant_round.go)
		n.rememberTasks(id, nil)
		return nil
	}
	defer n.execution().Writes().Take(id)()
	n.cancelAssistantRecovery(id)
	if n.runtimeAssistant(id) {
		return n.assistantInterruptRuntime(context.Background(), id)
	}
	n.mu.Lock()
	p := n.processes.Session(id)
	codexStop := p != nil && p.cx != nil
	if codexStop {
		p.taskStopPending.Store(true)
	}
	n.mu.Unlock()
	if codexStop {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		p.cx.finishInterrupt(p.cx.interrupt(ctx))
		return nil
	}
	n.stopAssistantProcessAndForgetTasks(id)
	return nil
}

func (c *codexConn) finishInterrupt(err error) {
	p := c.p
	c.updateTaskInventory(func(n *Node, current, kept bool) bool {
		p.taskStopPending.Store(false)
		if !current && !kept && (n.processes.Session(p.id) != nil || n.recoveryClosed) {
			return false
		}
		p.turnInterrupted = true
		p.forgetTaskInventoryLocked()
		if err != nil {
			if kept {
				keepLaunch(&n.keeper().launches, p) // for its replacement
				n.keeper().sessions.Delete(p.id)
			} else if current {
				n.takeAssistantLocked(p.id)
			}
		}
		if _, known := n.state.get(p.id); n.keeper() != nil && (kept || !known) {
			n.keeper().rememberTaskStopLocked(p)
		}
		return !kept || err != nil
	})
	if err != nil {
		p.ownerOr(c.n).retireAuthority(true, p, false) // inventory locks released; identity-gated forget (#33387)
		p.stop()
	}
}

// stopAssistant cancels recovery before replacing a process. Explicit user stops additionally hold the session send
// lock (assistantInterrupt and session.close); internal callers may already hold settings locks and must not take it.
func (n *Node) stopAssistant(id string) {
	n.forgetCacheWarm(id)
	n.cancelAssistantRecovery(id)
	n.stopAssistantProcess(id)
}

func (n *Node) stopAssistantProcess(id string) {
	if p := n.takeAssistant(id); p != nil {
		p.stop()
	}
}

func (n *Node) stopAssistantProcessAndForgetTasks(id string) {
	n.mu.Lock()
	p := n.takeAssistantLocked(id)
	n.retireAuthority(true, p, false)
	n.mu.Unlock()
	if p != nil {
		p.forgetTaskInventory()
		p.stop()
	}
	n.rememberTasks(id, nil)
}

// takeAssistant removes id's process from this Node's and returns it (nil for none).
func (n *Node) takeAssistant(id string) *assistantProc {
	n.mu.Lock()
	defer n.mu.Unlock()
	p := n.takeAssistantLocked(id)
	n.retireAuthority(true, p, false)
	if p != nil && p.cx != nil {
		p.invalidateUpdateTasks()
	}
	return p
}

func (n *Node) takeAssistantLocked(id string) *assistantProc {
	p := n.processes.Session(id)
	if p != nil && p.runner != nil {
		p.runner.beginRetire()
	}
	keepLaunch(&n.policy, p) // for its replacement while there is no policy to go by
	var key string
	if p != nil && p.cx != nil {
		key = p.cx.key
	}
	n.processes.Forget(id, key, p)
	return p
}

func (n *Node) retireAuthority(ok bool, p *assistantProc, keepRecovery bool) { // keepRecovery only for a same-id restart replacement retaining its chain (#33387 P1); callers must not hold p.mu (n->k->p)
	if k := n.keeper(); ok && p != nil && k != nil {
		k.forget(p, keepRecovery)
	}
}

// stopAtConnectionEnd ends the conversations ids, the warm spare, and any already-retired assistant process owned by
// a node without a resident keeper, whose process exits once its connection has (`node --stdio`), and returns when
// they have exited (stopAndWait). Each process leads its own group, so nothing else takes them down with the node: a
// node the manager killed left them running beside the processes the next node started for the same conversations, the
// old ones refused the assistant's tools by that node (mcpSession) and their background tasks reported lost while
// still running (#4259). What they were running is still remembered (rememberTasks), so the next node tells each
// conversation.
func (n *Node) stopAtConnectionEnd(ids []string, spare *assistantProc) {
	seen := map[*assistantProc]bool{}
	var procs []*assistantProc
	add := func(p *assistantProc) {
		if p == nil || seen[p] {
			return
		}
		seen[p] = true
		procs = append(procs, p)
	}
	for _, id := range ids {
		n.cancelAssistantRecovery(id)
		add(n.takeAssistant(id))
	}
	add(spare)
	// Retired processes (timed-out startup attempts, interrupted turns, replaced spares) have already been removed
	// from the process directory / n.spare, but remain in liveAssistants until their process group has exited and been swept.
	liveAssistants.Range(func(k, _ any) bool {
		if p := k.(*assistantProc); p.owner.Load() == n {
			add(p)
		}
		return true
	})
	if left := stopAndWait(procs); left > 0 {
		n.logger.Printf("assistant: %d conversations still running after SIGKILL as the connection ended", left)
	}
}

// stopAllAssistants stops every conversation, warm spare, and retired assistant process owned by n, waiting until all
// have exited.
func (n *Node) stopAllAssistants() {
	n.mu.Lock()
	ids := make([]string, 0, n.processes.Count())
	for id := range n.processes.Active() {
		ids = append(ids, id)
	}
	spare := n.spare
	n.spare = nil
	n.mu.Unlock()
	n.stopAtConnectionEnd(ids, spare)
}

// reaperStopWait bounds how long Serve waits for reapAssistants to stop the conversations as the connection ends:
// stopAndWait's own bounds, and a margin.
func reaperStopWait() time.Duration { return keeperStopGrace + keeperKillWait + time.Second }

// inShellInit: this process was launched through an interactive shell (zsh -ic / bash -ic) that has not finished
// sourcing its rc files yet (no assistantShellReady line and no assistant JSON output). Interactive shells ignore
// SIGTERM, so sending SIGTERM to the group kills the current rc-file child and lets the shell continue into launching
// claude after stop() was called; there is no claude process yet to shut down gracefully.
func (p *assistantProc) inShellInit() bool {
	if p.agent != "claude" || p.ready == nil || p.tui || proto.IsExternalLauncher(p.launcher) {
		return false
	}
	if p.hasStarted() {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.shellReadyAt.IsZero()
}

func (p *assistantProc) stop() {
	if p.stopped.Swap(true) {
		return
	}
	if p.runner != nil {
		// As for a direct child below: an interactive shell still reading its rc files ignores SIGTERM, and its
		// dying rc-file child would let it go on to launch claude after this stop.
		if p.inShellInit() {
			_ = p.runner.signal(true)
			return
		}
		_ = p.runner.signal(false)
		go func() {
			timer := time.NewTimer(5 * time.Second)
			defer timer.Stop()
			select {
			case <-p.exited:
			case <-timer.C:
				_ = p.runner.signal(true)
			}
		}()
		return
	}
	if p.stdin != nil {
		_ = p.stdin.Close()
	}
	if p.cmd == nil || p.cmd.Process == nil {
		return
	}
	if p.exited != nil && !p.alive() {
		return
	}
	if p.inShellInit() {
		_ = osproc.StopGroup(p.cmd.Process.Pid, true)
		return
	}
	_ = osproc.StopGroup(p.cmd.Process.Pid, false)
	if p.exited != nil {
		go func() {
			t := time.NewTimer(5 * time.Second)
			defer t.Stop()
			select {
			case <-p.exited:
			case <-t.C:
				_ = osproc.StopGroup(p.cmd.Process.Pid, true)
			}
		}()
	}
}

func (p *assistantProc) waitExitDone() {
	if p == nil {
		return
	}
	if p.exitDone != nil {
		<-p.exitDone
		return
	}
	if p.exited != nil {
		<-p.exited
	}
}

// reapable: idle long enough to end, or no longer running; p.mu is held. Background tasks and monitors are children of the process
// (killed with it) and wake it when they report, so a process waiting on them stays (2026-10-30: a 23-minute
// background command was killed at minute 20 and the conversation never heard back).
func (p *assistantProc) reapable(now time.Time) bool {
	return p.reapableWith(now, false)
}

func (p *assistantProc) reapableWith(now time.Time, subagentActive bool) bool {
	if !p.attributable() {
		return true // exited but still in the table (its exit found another owner): nothing there to keep, busy or not
	}
	if p.compacting {
		return now.Sub(p.lastActive) > 10*time.Minute // a compaction that never reported back
	}
	if p.busy || p.manual || len(p.controls) > 0 || slices.ContainsFunc(p.written, func(w assistantInput) bool {
		return w.queued || p.lifecycle && now.Sub(w.at) <= assistantInputKeep
	}) {
		return false
	}
	if p.cx != nil {
		p.cx.mu.Lock()
		cxBusy := p.cx.turnID != "" || len(p.cx.asks) > 0
		p.cx.mu.Unlock()
		if cxBusy {
			return false
		}
	}
	if len(p.tasks) > 0 || subagentActive {
		return now.Sub(p.lastActive) > assistantTaskMaxIdle
	}
	idle := assistantIdleTimeout
	if p.release.after > 0 {
		idle = p.release.after
	}
	return now.Sub(p.lastActive) > idle
}

// idleCompactable: about to be let go with a context worth compacting first; p.mu is held. Threshold/role rules live
// in compactbeforeinput and are unit-tested there; the release token threshold replaces the window default.
func (p *assistantProc) idleCompactable() bool {
	threshold := compactbeforeinput.IdleThreshold(p.compactIdleAt, p.release.compactAt, assistantIdleCompact)
	return compactbeforeinput.IdleCompactEligible(p.agent, p.round, p.compacting, p.compacted, p.context, threshold)
}

func (n *Node) idleReleaseCompactionSuppressed(id string) bool {
	st, ok := n.state.get(id)
	return ok && compactbeforeinput.ReleaseCompactionSuppressed(
		n.agyIdleCompactionPolicy().AssistantMainLeadsOnly, st.IsMain, st.IsLeader, st.TaskID != "")
}

// compactIdle sends /compact to an idle process before releasing it and reports it as session maintenance.
func (n *Node) compactIdle(p *assistantProc) {
	if n.reload.Preparing() {
		return
	}
	// Not while a send, a restore or the user's compaction has this conversation (assistantLife), and only on the same
	// process, still idle: the next sweep tries again.
	unlock, ok := n.assistantExec().Life().TryTake(p.id)
	if !ok {
		return
	}
	defer unlock()
	subagentActive := p.agent == "claude" && n.hasRunningSubagent(p.id)
	n.mu.Lock()
	same := n.processes.Session(p.id) == p && n.recoveryReg().Lookup(p.id) == nil && !n.hookFlights.active(p.id)
	n.mu.Unlock()
	p.mu.Lock()
	idle := !p.workingLocked() && !subagentActive && len(p.controls) == 0
	p.mu.Unlock()
	state, _ := n.state.get(p.id)
	if !same || !idle || state.SegmentRetired {
		return
	}
	if p.cacheWarmTripped() {
		n.recycleTrippedCacheWarm(p)
		return
	}
	// The life lock is already held. Recheck activity before releasing without a compact.
	if !state.CompactProfile.Known() && !state.IsMain && !state.IsLeader && state.TaskID == "" {
		n.reapIdleHeld(p.id, p, true)
		return
	}
	command := n.assistantCompactCommand(p.id)
	fresh, _ := n.state.get(p.id)
	if fresh.CompactProfile == compaction.Discussion() {
		if fresh.CompactInstructions == "" || !n.captureCompactEvidence(context.Background(), p.id, fresh) {
			n.reapIdleHeld(p.id, p, true)
			return
		}
	} else if !fresh.CompactProfile.Known() && !fresh.IsMain && !fresh.IsLeader && fresh.TaskID == "" {
		n.reapIdleHeld(p.id, p, true)
		return
	}
	n.forgetCacheWarm(p.id)
	line, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": command}})
	if n.reload.Preparing() {
		return
	}
	n.mu.Lock()
	if n.processes.Session(p.id) != p || n.recoveryReg().Lookup(p.id) != nil || n.hookFlights.active(p.id) {
		n.mu.Unlock()
		return
	}
	p.mu.Lock()
	if !p.alive() || p.workingLocked() || len(p.controls) > 0 {
		p.mu.Unlock()
		n.mu.Unlock()
		return
	}
	tokens := p.context
	startedAt := time.Now().UTC()
	p.compacting, p.compacted = true, true
	p.releaseCompaction = true
	p.compactionStartedAt = startedAt
	p.compactLang, p.compactCanceled = "", false
	p.lastActive = startedAt
	p.mu.Unlock()
	n.mu.Unlock()
	managed := state.IsMain || state.IsLeader
	if managed {
		n.beginAutomaticCompact(p.id)
	}
	n.state.update(p.id, func(st *sessionState) bool {
		st.Compaction = &proto.Compaction{State: proto.CompactionRunning, StartedAt: startedAt}
		if (st.IsMain || st.IsLeader) && st.IdleCompaction != nil && !st.IdleCompaction.Attempted {
			a := *st.IdleCompaction
			a.recordAttempt(startedAt)
			st.IdleCompaction = &a
		}
		return true
	})
	n.notifySessions()
	if err := p.write(line); err != nil {
		n.logger.Printf("assistant %s: compact: %v", p.id[:8], err)
		n.compactionEnded(p.id, "没能开始压缩："+err.Error())
		n.stopAssistant(p.id)
		return
	}
	n.logger.Printf("assistant %s: idle with %d tokens in context, compacting before letting it go", p.id[:8], tokens)
}

// reapAssistants ends processes idle for a while; their conversations resume on the next message. When ctx ends (the
// connection did) a resident node hands its conversations over; any other node stops them and returns once they have
// exited (stopAtConnectionEnd).
func (n *Node) reapAssistants(ctx context.Context) {
	prune := time.NewTicker(time.Hour)
	defer prune.Stop()
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			n.mu.Lock()
			ids := make([]string, 0, n.processes.Count())
			for id := range n.processes.Active() {
				ids = append(ids, id)
			}
			spare := n.spare
			n.spare = nil
			n.mu.Unlock()
			if n.keeper() != nil { // a resident node: the next connection takes them over (assistant_keep.go)
				if spare != nil {
					spare.stop()
				}
				n.handOverAssistants()
				return
			}
			n.cacheWarmPool().close()
			n.stopAtConnectionEnd(ids, spare)
			return
		case now := <-prune.C:
			compaction.Prune(ctx, n.dir, now)
			continue
		case <-t.C:
		}
		n.sweepAssistants()
		n.sweepAgyIdleCompactions(ctx, n.agyNow())
		n.sweepCacheWarm(ctx, time.Now())
	}
}

// sweepAssistants is one look of reapAssistants: it compacts the idle processes worth compacting before they go
// (idleCompactable) and lets the other idle ones go (reapable).
func (n *Node) sweepAssistants() {
	n.mu.Lock()
	ids := make([]string, 0, n.processes.Count())
	for id := range n.processes.Active() {
		ids = append(ids, id)
	}
	n.mu.Unlock()
	release := n.assistantReleases(ids)
	subagentBusy := n.runningSubagentSet(ids)
	reloading := n.reload.Preparing()
	n.mu.Lock()
	var stale *assistantProc
	if n.spare != nil && time.Since(n.spare.born) > assistantSpareMaxAge {
		stale, n.spare = n.spare, nil
	}
	now := time.Now()
	type idleCandidate struct {
		id string
		p  *assistantProc
	}
	var idle []idleCandidate
	var compact []*assistantProc
	var timedOut []string
	for id, p := range n.processes.Active() {
		hookActive := n.hookFlights.active(id)
		recovering := n.recoveryReg().Lookup(id) != nil
		p.mu.Lock()
		p.release = release[id]
		if p.manual && now.Sub(p.lastActive) > assistantCompactTimeout {
			p.manual, p.compacting = false, false
			timedOut = append(timedOut, id)
		}
		attributable := p.attributable()
		subActive := p.agent == "claude" && subagentBusy[id]
		if p.reapableWith(now, subActive) && (!attributable || (!recovering && !hookActive)) {
			if p.releaseCompaction {
				p.releaseCompaction = false
				timedOut = append(timedOut, id)
			}
			if !reloading && attributable && len(p.tasks) == 0 && !subActive && p.idleCompactable() &&
				!n.idleReleaseCompactionSuppressed(id) {
				compact = append(compact, p)
			} else {
				idle = append(idle, idleCandidate{id: id, p: p})
			}
		}
		p.mu.Unlock()
	}
	n.mu.Unlock()
	for _, id := range timedOut {
		n.compactionEnded(id, "压缩超过 10 分钟没有结果")
	}
	n.sweepCompactions()
	for _, p := range compact {
		n.compactIdle(p)
	}
	for _, item := range idle {
		n.reapIdleProcess(item.id, item.p)
	}
	if stale != nil {
		stale.stop()
	}
}

// reapIdleProcess releases one reapable process if no operation holds assistantLife, p is still registered for id,
// and p has not become active again since sweepAssistants inspected it.
func (n *Node) reapIdleProcess(id string, p *assistantProc) {
	unlock, ok := n.assistantExec().Life().TryTake(id)
	if !ok {
		return
	}
	defer unlock()
	n.reapIdleHeld(id, p, false)
}

func (n *Node) reapIdleHeld(id string, p *assistantProc, skipped bool) {
	now := time.Now()
	subActive := p.agent == "claude" && n.hasRunningSubagent(id)
	n.mu.Lock()
	if n.processes.Session(id) != p {
		n.mu.Unlock()
		return
	}
	hookActive := n.hookFlights.active(id)
	recovering := n.recoveryReg().Lookup(id) != nil
	p.mu.Lock()
	attributable := p.attributable()
	reap := p.reapableWith(now, subActive) && (!attributable || (!recovering && !hookActive))
	if reap && skipped {
		p.compacted = true
	}
	p.mu.Unlock()
	if !reap {
		n.mu.Unlock()
		return
	}
	n.takeAssistantLocked(id)
	n.retireAuthority(true, p, false)
	if p.cx != nil {
		p.invalidateUpdateTasks()
	}
	n.mu.Unlock()
	if !attributable {
		n.cancelAssistantRecovery(id)
	}
	p.stop()                 // idle release preserves the independent cache snapshot
	n.rememberTasks(id, nil) // let go on purpose: nothing to tell it after a restart
}
