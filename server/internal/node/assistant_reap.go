package node

import (
	"cmp"
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/compaction"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/assistant/tui"

	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
	"github.com/nwverse/persona/server/internal/node/compactbeforeinput"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/proto"
)

// assistantReleases returns the release policy of each managed conversation (the main conversation
// and a direction lead attested with is_leader) that has one, from the policy the manager last sent
// with its messages (kept on its record, so it outlives a node restart). An ordinary side
// conversation's record never applies one even if a caller supplied a policy. Read without n.mu
// held: the reaper takes n.mu and each process's lock afterwards.
func (n *Node) assistantReleases(ids []string) map[string]nodeassistant.ReleaseWindow {
	out := map[string]nodeassistant.ReleaseWindow{}
	for _, id := range ids {
		st, ok := n.state.Get(id)
		if !ok || (!st.IsMain() && !st.IsLeader()) || st.IdleCompaction() == nil {
			continue
		}
		if r := nodeassistant.ReleaseOf(st.IdleCompaction().Policy); r != (nodeassistant.ReleaseWindow{}) {
			out[id] = r
		}
	}
	return out
}

// assistantStopEffects is the root side of the assistant owner's stop/close port: record, input journal, starts,
// recoveries and authority. Each method keeps its own lock boundary, exactly where the flow held them before.
type assistantStopEffects struct{ n *Node }

func (e assistantStopEffects) StopAsked(id string, hubAt time.Time) error {
	at, _ := e.n.state.Stopped(id, proto.StopUser)
	at = cmp.Or(at, time.Now().UnixNano())
	if err := tuisubmit.StopInputsAtHub(tui.InputPath(e.n.dir, id), time.Unix(0, at), hubAt); err != nil {
		return err
	}
	// An explicit Stop wins over any queued same-model or fallback continuation: cancelled before the session lock, a
	// recovery send that has not started gives up at once instead of holding Stop behind it (#3495).
	e.n.cancelExternalStartups(id)
	e.n.cancelAssistantRecovery(id)
	return nil
}

func (e assistantStopEffects) RecoveryCancelled(id string) { e.n.cancelAssistantRecovery(id) }

func (e assistantStopEffects) InputsClosed(id string) error {
	if err := tui.StopInputs(e.n.dir, id); err != nil {
		return err
	}
	e.n.forgetCacheWarm(id)
	e.n.cancelAssistantRecovery(id)
	return nil
}

// at is the node that has conversation id's process now: a Stop that waited for the write lock while its connection ended
// finds the process on the next one, or between the two, and stops it there. Both steps look for it the same way
// (Seat.Holder), so what one does not find to interrupt the other does not end.
func (e assistantStopEffects) at(id string) *Node {
	if p := e.n.seat().Holder(id); p != nil {
		return ownerOf(p, e.n)
	}
	return e.n
}

func (e assistantStopEffects) Stopping(id string) *nodeassistant.Process {
	n := e.at(id)
	n.mu.Lock()
	defer n.mu.Unlock()
	p := n.seat().Holder(id)
	if p != nil && p.Codex() != nil {
		p.StopsTasks()
	}
	return p
}

func (e assistantStopEffects) LetGo(id string) *nodeassistant.Process {
	n := e.at(id)
	n.mu.Lock()
	defer n.mu.Unlock()
	p := n.seat().Holder(id)
	n.takeAssistantLocked(id)
	n.seat().Forget(p, false)
	return p
}

func (e assistantStopEffects) TurnStopped(p *nodeassistant.Process, failed bool) {
	e.n.commitAssistantTasks(p, nodeassistant.TurnInterrupted(failed))
	if failed {
		ownerOf(p, e.n).seat().Forget(p, false)
	}
}

func (e assistantStopEffects) TasksForgotten(id string) { e.n.clearTasks(id) }

// interruptAssistantTarget runs the owner's interrupt for an internal caller (urgent delivery, stop-loss). With no refs
// it interrupts the current process; stop-loss passes the generations its sweep grouped.
func (n *Node) interruptAssistantTarget(id string, refs ...nodeassistant.Ref) error {
	target, binding, err := n.resolveAssistant(context.Background(), id, n.assistantInput(time.Time{}))
	if err != nil {
		return err
	}
	_, err = target.InterruptRefs(context.Background(), binding, agentexec.InterruptRequest{}, refs)
	return err
}

// stopAssistant cancels recovery before replacing a process. Explicit user stops additionally hold the session send
// lock (session.interrupt and session.close); internal callers may already hold settings locks and must not take it.
func (n *Node) stopAssistant(id string) {
	n.forgetCacheWarm(id)
	n.cancelAssistantRecovery(id)
	n.stopAssistantProcess(id)
}

func (n *Node) stopAssistantProcess(id string) {
	if p := n.takeAssistant(id); p != nil {
		p.Stop()
	}
}

// stopAssistantOf stops p, which a message was bound to, if p still has its conversation: never what another start put
// there since, or what went on with the next connection.
func (n *Node) stopAssistantOf(p *nodeassistant.Process) {
	if p == nil {
		return
	}
	n.mu.Lock()
	mine := n.processes.Session(p.ID()) == p
	if mine {
		n.takeAssistantLocked(p.ID())
		n.seat().Forget(p, false)
		if p.Codex() != nil {
			p.InvalidateUpdateTasks()
		}
	}
	n.mu.Unlock()
	if mine {
		p.Stop()
	}
}

func (n *Node) stopAssistantProcessAndForgetTasks(id string) {
	n.mu.Lock()
	p := n.takeAssistantLocked(id)
	n.seat().Forget(p, false)
	n.mu.Unlock()
	if p != nil {
		p.ForgetTaskInventory()
		p.Stop()
	}
	n.clearTasks(id)
}

// takeAssistant removes id's process from this Node's and returns it (nil for none).
func (n *Node) takeAssistant(id string) *nodeassistant.Process {
	n.mu.Lock()
	defer n.mu.Unlock()
	p := n.takeAssistantLocked(id)
	n.seat().Forget(p, false)
	if p != nil && p.Codex() != nil {
		p.InvalidateUpdateTasks()
	}
	return p
}

// takeUnlessTurningLocked is takeAssistant for a process that is to go only while no turn runs in it (busy).
func (n *Node) takeUnlessTurningLocked(id string) (p *nodeassistant.Process, busy bool) {
	if p, busy = n.processes.TakeUnlessTurning(id); p != nil {
		p.KeepLaunch(&n.policy)
		n.seat().Forget(p, false)
		if p.Codex() != nil {
			p.InvalidateUpdateTasks()
		}
	}
	return p, busy
}

func (n *Node) takeAssistantLocked(id string) *nodeassistant.Process {
	p := n.processes.Session(id)
	p.KeepLaunch(&n.policy) // for its replacement while there is no policy to go by; before the table forgets it, since launch policy is read without n.mu
	return n.processes.Take(id)
}

// stopAtConnectionEnd ends the conversations ids, the warm spare, and any already-retired assistant process owned by
// a node without a resident keeper, whose process exits once its connection has (`node --stdio`), and returns when they
// have exited and their runners are done (stopAndWait). Each process leads its own group, so nothing else takes them down
// with the node: a node the manager killed left them running beside the processes the next node started for the same
// conversations, the old ones refused the assistant's tools by that node (mcpSession) and their background tasks reported
// lost while still running (#4259). What they were running is still remembered (commitAssistantTasks), so the next node tells each.
func (n *Node) stopAtConnectionEnd(ids []string, spare *nodeassistant.Process) {
	seen := map[*nodeassistant.Process]bool{}
	var procs []*nodeassistant.Process
	add := func(p *nodeassistant.Process) {
		if p == nil || seen[p] {
			return
		}
		seen[p] = true
		procs = append(procs, p)
	}
	for _, id := range ids {
		n.cancelAssistantRecovery(id)
		if p := n.takeAssistant(id); p != nil {
			p.StopForRestart(restartRecords{})
			add(p)
		}
	}
	add(spare)
	// Retired processes (timed-out startup attempts, interrupted turns, replaced spares) have left the process directory
	// and n.processes.Spare(), but stay among the live ones (nodeassistant.EachLive) until their group is swept and their runner is done with its files.
	nodeassistant.EachLive(func(p *nodeassistant.Process) bool {
		if ownerOf(p, nil) == n {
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
	ids, spare := n.assistantIDsLocked(), n.processes.TakeSpare()
	n.mu.Unlock()
	n.stopAtConnectionEnd(ids, spare)
}

// reaperStopWait bounds how long Serve waits for reapAssistants to stop the conversations as the connection ends:
// stopAndWait's own bounds, and a margin.
func reaperStopWait() time.Duration { return keeperStopGrace + keeperKillWait + time.Second }

// restartRecords notes in a conversation's record that its node process ended while it was at work, for the next one.
type restartRecords struct{}

func (restartRecords) Interrupted(p *nodeassistant.Process, id string) {
	n := ownerOf(p, nil)
	if n == nil {
		return
	}
	st, ok := n.state.Get(id)
	if !ok || st.StopCause() != proto.StopUnknown {
		return
	}
	at := max(time.Now().UnixNano(), st.StopCauseAt()+1)
	if err := nodeassistant.QueueRestart(n.dir, id, st.StartedAt(), st.StopCauseAt(), at); err != nil {
		n.logf("queue restart: %v", err)
	}
	n.state.StopForRestart(id, st.StartedAt(), st.StopCauseAt(), at)
}

// compactIdle sends /compact to an idle process before releasing it and reports it as session maintenance.
func (n *Node) compactIdle(p *nodeassistant.Process) {
	id := p.ID()
	if n.reload.Preparing() {
		return
	}
	// Not while a send, a restore or the user's compaction has this conversation (assistantLife), and only on the same
	// process, still idle: the next sweep tries again.
	unlock, ok := n.assistantExec().Life().TryTake(id)
	if !ok {
		return
	}
	defer unlock()
	subagent := n.subagentUnder(p)
	n.mu.Lock()
	same := n.processes.Session(id) == p && !n.recoversOrHooks(id)
	n.mu.Unlock()
	idle := p.AtRest() && !subagent
	state, _ := n.state.Get(id)
	if !same || !idle || state.SegmentRetired() {
		return
	}
	if p.CacheWarmTripped() {
		n.recycleTrippedCacheWarm(p)
		return
	}
	// The life lock is already held. Recheck activity before releasing without a compact.
	if !state.CompactProfile().Known() && !state.IsMain() && !state.IsLeader() && state.TaskID() == "" {
		n.reapIdleHeld(id, p, true)
		return
	}
	command := n.assistantCompactCommand(id)
	fresh, _ := n.state.Get(id)
	if fresh.CompactProfile() == compaction.Discussion() {
		if !n.captureCompactEvidence(context.Background(), id, fresh) {
			n.reapIdleHeld(id, p, true)
			return
		}
	} else if !fresh.CompactProfile().Known() && !fresh.IsMain() && !fresh.IsLeader() && fresh.TaskID() == "" {
		n.reapIdleHeld(id, p, true)
		return
	}
	n.forgetCacheWarm(id)
	if n.reload.Preparing() {
		return
	}
	n.mu.Lock()
	if n.processes.Session(id) != p || n.recoversOrHooks(id) {
		n.mu.Unlock()
		return
	}
	startedAt := time.Now().UTC()
	tokens, begun := p.BeginIdleCompaction(startedAt)
	n.mu.Unlock()
	if !begun {
		return
	}
	if state.IsMain() || state.IsLeader() {
		n.beginAutomaticCompact(id)
	}
	n.state.StartIdleCompaction(id, startedAt)
	n.notifySessions()
	if err := p.WriteCompact(command); err != nil {
		n.logger.Printf("assistant %s: compact: %v", id[:8], err)
		n.compactionEnded(id, "\u6ca1\u80fd\u5f00\u59cb\u538b\u7f29\uff1a"+err.Error())
		n.stopAssistant(id)
		return
	}
	n.logger.Printf("assistant %s: idle with %d tokens in context, compacting before letting it go", id[:8], tokens)
}

// recoversOrHooks: a recovery of id's turn or a hook of its CLI is under way.
func (n *Node) recoversOrHooks(id string) bool {
	return n.recoveries().Of(id) != nil || n.hookFlights.active(id)
}

// subagentUnder: a subagent works under p.
func (n *Node) subagentUnder(p *nodeassistant.Process) bool {
	return p.HostsSubagents() && n.hasRunningSubagent(p.ID())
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
			ids := n.assistantIDsLocked()
			spare := n.processes.TakeSpare()
			n.mu.Unlock()
			if n.handsOn != nil { // a resident node: the next connection takes them over (assistant_keep.go)
				if spare != nil {
					spare.Stop()
				}
				n.handOverAssistants()
				return
			}
			n.cacheWarmPool().Close()
			n.stopAtConnectionEnd(ids, spare)
			n.execution().Held().Wait()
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

// assistantIDsLocked lists the conversations with a process; n.mu is held.
func (n *Node) assistantIDsLocked() []string {
	ids := make([]string, 0, n.processes.Count())
	for id := range n.processes.Active() {
		ids = append(ids, id)
	}
	return ids
}

// sweepAssistants is one look of reapAssistants: it compacts the idle processes worth compacting before they go
// (Process.LookIdle) and lets the other idle ones go.
func (n *Node) sweepAssistants() {
	n.mu.Lock()
	ids := n.assistantIDsLocked()
	n.mu.Unlock()
	release := n.assistantReleases(ids)
	subagents := n.runningSubagentSet(ids)
	reloading := n.reload.Preparing()
	n.mu.Lock()
	now := time.Now()
	var stale *nodeassistant.Process
	if s := n.processes.TakeStaleSpare(now); s != nil {
		stale = s
	}
	idle := map[string]*nodeassistant.Process{}
	var compact []*nodeassistant.Process
	var timedOut []string
	for id, p := range n.processes.Active() {
		look := p.LookIdle(now, release[id], subagents[id], n.recoversOrHooks(id), !reloading && !n.releasesUncompacted(id))
		for range look.Expired() {
			timedOut = append(timedOut, id)
		}
		switch {
		case look.CompactFirst():
			compact = append(compact, p)
		case look.LetGo():
			idle[id] = p
		}
	}
	n.mu.Unlock()
	for _, id := range timedOut {
		n.compactionEnded(id, i18n.T("", "node-assistant-compact.timeout"))
	}
	n.sweepCompactions()
	for _, p := range compact {
		n.compactIdle(p)
	}
	for id, p := range idle {
		n.reapIdle(id, p)
	}
	if stale != nil {
		n.logger.Printf("assistant: worker exit reason=spare_expired idle_ms=%d", stale.IdleFor(now).Milliseconds())
		stale.Stop()
	}
}

// releasesUncompacted: the policy compacts only the main conversation's and the leads' processes before they go, and id
// is neither.
func (n *Node) releasesUncompacted(id string) bool {
	st, ok := n.state.Get(id)
	return ok && compactbeforeinput.ReleaseCompactionSuppressed(n.agyIdleCompactionPolicy().AssistantMainLeadsOnly, st.IsMain(), st.IsLeader(), st.TaskID() != "")
}

// reapIdle lets one idle process go if no operation holds assistantLife, p is still registered for id, and p has not
// become active again since sweepAssistants looked at it.
func (n *Node) reapIdle(id string, p *nodeassistant.Process) {
	unlock, ok := n.assistantExec().Life().TryTake(id)
	if !ok {
		return
	}
	defer unlock()
	n.reapIdleHeld(id, p, false)
}

// reapIdleHeld is reapIdle for a caller that holds assistantLife. skipped: p was up for a compaction it does not need.
func (n *Node) reapIdleHeld(id string, p *nodeassistant.Process, skipped bool) {
	now := time.Now()
	subagent := n.subagentUnder(p)
	n.mu.Lock()
	release := n.processes.ReleaseIdle(id, p, now, subagent, n.recoversOrHooks(id), skipped)
	if !release.LetGo() {
		n.mu.Unlock()
		return
	}
	n.takeAssistantLocked(id)
	n.seat().Forget(p, false)
	if p.Codex() != nil {
		p.InvalidateUpdateTasks()
	}
	n.mu.Unlock()
	if !release.Attributable() {
		n.cancelAssistantRecovery(id)
	}
	detail := ""
	if skipped {
		detail = "compacted_before_release"
	}
	// The exit reason and idle span are attribution only (#41268 PR 1); the stop decision above is unchanged.
	idle := release.Idle().Milliseconds()
	runtimeextras.RecordWorkerExit(id, runtimeextras.WorkerExitIdle, now, idle, detail)
	n.logger.Printf("assistant %s: worker exit reason=%s idle_ms=%d detail=%s", id[:8], runtimeextras.WorkerExitIdle, idle, detail)
	p.Stop()         // idle release preserves the independent cache snapshot
	n.clearTasks(id) // let go on purpose: nothing to tell it after a restart
}
