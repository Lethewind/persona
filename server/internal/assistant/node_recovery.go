package assistant

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/noderecovery"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/proto"
)

// Node recovery sweep (#14781): when a node reconnects after an extended outage
// or after a host reboot (reported BootTime later than its last online time),
// run a recovery sweep in order:
//
//  0. Freeze first: pause running old Agents and background commands on the
//     returning node before deciding, so two sides cannot redo work or push at
//     the same time. An Agent whose turn was already over, kept Working only by
//     its background work, is still at work: it is neither woken nor reported.
//  1. Check whether the work was covered elsewhere (moved to another node,
//     already delivered, or accepted/cancelled). If covered, release the old
//     Agent, drop its leftover waits/gates, and record "taken over by X" in
//     supervision. If both sides made diverging progress (e.g. both pushed
//     commits), hand the conflict to the supervisor without picking a side.
//  2. Only if not covered and not conflicted, check whether the Agent and its
//     in-flight step can continue: wake resumable Agents (including cross-node
//     waiters) with what was lost, or emit orphaned/recovered signals with the
//     outage length and affected step.
//  3. Deliver all supervision results into the supervision digest, never as a
//     push to the owner.

var (
	// nodeRecoveryOfflineAfter is the minimum outage duration before a reconnect
	// triggers a recovery sweep (aligned with orphanOfflineAfter; tests shorten it).
	nodeRecoveryOfflineAfter = 10 * time.Minute
)

const nodeRecoveryKeyPrefix = "node-recovery:"

type nodeRecoveryBook struct {
	mu           sync.Mutex
	ledger       noderecovery.Ledger
	nodeInfoHook func(machine string) (name, hostname string, bootTime int64, connectedAt time.Time, ok bool)
}

type nodeRecoveryEvent struct {
	machine     string
	machineName string
	hostname    string
	outageStart time.Time
	outage      time.Duration
	rebooted    bool
	connectedAt time.Time
	bootTime    int64
}

// nodeRecoveryResult summarizes one sweep for logging and unit tests.
type nodeRecoveryResult struct {
	Triggered  bool
	Rebooted   bool
	Outage     time.Duration
	Checked    int
	Frozen     int
	AtWork     int // its freeze found the turn over and only background work running (noderecovery.StillAtWork)
	Released   int
	Conflicts  int
	Woken      int
	WakeQueued int // wakes the node may have taken but did not confirm (sendUnknown): not sent again
	Signalled  int
	WokenTodos []string
}

func recoverySettingStore(s *Service) (noderecovery.LoadSettingFunc, noderecovery.SaveSettingFunc) {
	st := s.store()
	if st == nil {
		return nil, nil
	}
	return st.Setting, st.PutSetting
}

// noteNodeOnline refreshes lastOnline for an already-tracked node without heap
// allocations on the hot SessionsChanged path, checkpointing periodically via noderecovery.Ledger.
func (s *Service) noteNodeOnline(machine string, now time.Time) {
	id := s.canonical(machine)
	if flush := s.nodeRecovery.ledger.NoteOnline(id, now); flush != nil {
		_, save := recoverySettingStore(s)
		go flush(context.Background(), save, s.logf)
	}
}

func (s *Service) noteNodeOffline(machine string, now time.Time) {
	if s.writerLease.InPlannedHandover() {
		return
	}
	id := s.canonical(machine)
	if id == "" {
		return
	}
	load, save := recoverySettingStore(s)
	ctx := context.Background()
	s.nodeRecovery.ledger.Hydrate(ctx, s.canonical, load, s.logf)
	s.nodeRecovery.ledger.NoteOffline(ctx, id, now, save, s.logf)
}

// nodeOfflineSince reports when machine was first marked offline in the current outage.
func (s *Service) nodeOfflineSince(machine string) (time.Time, bool) {
	return s.nodeRecovery.ledger.OfflineSince(s.canonical(machine))
}

// NodeConnected follows configuration and the initial session list attempt.
// After a reboot or a long outage it also sweeps affected tasks.
func (s *Service) NodeConnected(ctx context.Context, machine string) {
	if machine != "" {
		s.models().InvalidateLauncherListCache(machine)
		s.models().HealthMachineConnected(ctx, machine)
		s.startNodeReachable(ctx, machine)
		s.checkSpaceDocs(ctx, machine)
		go s.reconcileCodexGoalsForMachine(ctx, machine)
		go s.schedule().ReconcileMachineRuns(ctx, machine)
		if at := s.models().DeviceConnectedAt(machine); !at.IsZero() && s.todosLoaded() {
			// Use the initial session event if it arrived; reconnect also wakes the sender when it did not.
			s.inOrder(func() { s.syncTodoTokens(machine, at, nil) })
		}
	}
	s.nodeConnectedAt(ctx, machine, time.Now())
}

func (s *Service) nodeConnectedAt(ctx context.Context, machine string, now time.Time) nodeRecoveryResult {
	id := s.canonical(machine)
	if id == "" {
		return nodeRecoveryResult{}
	}
	var (
		connectedAt time.Time
		bootTime    int64
		machineName = id
		hostname    string
	)
	b := &s.nodeRecovery
	b.mu.Lock()
	hook := b.nodeInfoHook
	b.mu.Unlock()
	if hook != nil {
		if n, h, bt, ca, ok := hook(id); ok {
			if n != "" {
				machineName = n
			}
			hostname = h
			bootTime = bt
			connectedAt = ca
		}
	} else if s.devs != nil {
		connectedAt = s.devs.ConnectedAt(id)
		if m, _, _ := s.devs.MachineResources(id); m != nil {
			if m.Name != "" {
				machineName = m.Name
			}
			hostname = m.Hostname
			if m.System != nil {
				bootTime = m.System.BootTime
			}
		}
	}
	if machineName == id {
		if d, ok := s.device(ctx, id); ok && d.Name != "" {
			machineName = d.Name
		}
	}
	if connectedAt.IsZero() {
		connectedAt = now
	}
	s.observeMachineFreshness(ctx, id, connectedAt)
	load, save := recoverySettingStore(s)
	b.ledger.Hydrate(ctx, s.canonical, load, s.logf)
	outage, rebooted, shouldSweep, prevOnline := b.ledger.RecordConnect(ctx, id, now, connectedAt, bootTime, nodeRecoveryOfflineAfter, save, s.logf)

	// Wake logicalSweep promptly so any retired segments with ClosePending on the
	// returning node are closed right away, preventing split-brain after failover.
	s.historyWake()

	if !shouldSweep {
		return nodeRecoveryResult{Rebooted: rebooted, Outage: outage}
	}
	ev := nodeRecoveryEvent{
		machine:     id,
		machineName: machineName,
		hostname:    hostname,
		outageStart: prevOnline,
		outage:      outage,
		rebooted:    rebooted,
		connectedAt: connectedAt,
		bootTime:    bootTime,
	}
	res, completed := s.runNodeRecoverySweep(ctx, ev, now)
	if completed {
		b.ledger.MarkSwept(ctx, id, connectedAt, bootTime, now, save, s.logf)
	}
	return res
}

type recoveryTarget struct {
	agent    TodoAgent
	session  proto.Session
	listed   bool
	isWaiter bool
	step     string
}

type recoveryTaskPlan struct {
	todo        Todo
	active      []TodoAgent
	byKey       map[[2]string]proto.Session
	onNode      []recoveryTarget
	waiters     []recoveryTarget
	otherActive []TodoAgent
}

type recoveryCoverageKind int

const (
	recoveryNotCovered recoveryCoverageKind = iota
	recoveryCovered
	recoveryConflict
)

type recoveryCoverage struct {
	kind   recoveryCoverageKind
	by     string
	detail string
}

func (s *Service) runNodeRecoverySweep(ctx context.Context, ev nodeRecoveryEvent, now time.Time) (nodeRecoveryResult, bool) {
	res := nodeRecoveryResult{
		Triggered: true,
		Rebooted:  ev.rebooted,
		Outage:    ev.outage,
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		s.logf("node recovery sweep %s: ensureTodosLoaded failed: %v", ev.machine, err)
		return res, false
	}
	// Include both open supervised tasks and tasks closed during the outage that
	// still have an unreleased Agent on the returning node.
	tasks := s.todosWhere(ctx, "*", func(t *Todo) bool {
		if t.Supervision == nil || len(t.Agents) == 0 {
			return false
		}
		if t.DoneAt != nil {
			for _, a := range t.Agents {
				if a.ReleasedAt == nil && a.DismissedAt == nil && s.canonical(a.MachineID) == ev.machine {
					return true
				}
			}
			return false
		}
		switch t.Supervision.state(*t) {
		case reviewClosing, reviewTimedOut, reviewUserCheck, reviewPending:
			return false
		}
		return true
	})
	if len(tasks) == 0 {
		return res, true
	}

	lists := machineSessions{}
	tokens := nodeMatchTokens(ev.machine, ev.machineName, ev.hostname)
	outageMin := max(1, int((ev.outage+30*time.Second)/time.Minute))
	if ev.outage <= 0 {
		outageMin = 0
	}

	var plans []recoveryTaskPlan
	for _, t := range tasks {
		active := activeTodoAgents(t)
		if len(active) == 0 {
			continue
		}
		allAgents := s.taskAgentsIn(ctx, t, lists)
		byKey := make(map[[2]string]proto.Session, len(allAgents))
		for _, c := range allAgents {
			byKey[[2]string{s.canonical(c.MachineID), c.SessionID}] = c
		}
		var plan recoveryTaskPlan
		plan.todo = t
		plan.active = active
		plan.byKey = byKey
		for _, a := range active {
			am := s.canonical(a.MachineID)
			c, listed := byKey[[2]string{am, a.SessionID}]
			if am == ev.machine {
				plan.onNode = append(plan.onNode, recoveryTarget{
					agent:    a,
					session:  c,
					listed:   listed,
					isWaiter: false,
					step:     affectedStepSummary(t, c, ev.machineName, false),
				})
				continue
			}
			plan.otherActive = append(plan.otherActive, a)
			if t.DoneAt == nil && listed {
				if waitStep, ok := waitingOnNodeStep(c, tokens); ok {
					plan.waiters = append(plan.waiters, recoveryTarget{
						agent:    a,
						session:  c,
						listed:   true,
						isWaiter: true,
						step:     waitStep,
					})
				}
			}
		}
		if len(plan.onNode) == 0 && len(plan.waiters) == 0 {
			continue
		}
		plans = append(plans, plan)
	}
	if len(plans) == 0 {
		return res, true
	}

	// Step 0: Freeze first — pause running old Agents and background commands on
	// the returning node before deciding whether work was covered elsewhere.
	frozen := map[[2]string]bool{}
	freezeErrs := map[[2]string]error{}
	atWork := map[[2]string]bool{} // not frozen, not failed: still at work, so neither woken nor reported in Step 2
	for _, plan := range plans {
		for _, item := range plan.onNode {
			k := [2]string{item.agent.MachineID, item.agent.SessionID}
			if frozen[k] || atWork[k] || !item.listed || !sessionNeedsFreeze(item.session) {
				continue
			}
			fctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			err := s.call(fctx, item.agent.MachineID, "session.interrupt", map[string]any{"session_id": item.agent.SessionID}, nil)
			cancel()
			if err == nil {
				frozen[k] = true
				res.Frozen++
			} else if noderecovery.StillAtWork(err) {
				atWork[k] = true
				res.AtWork++
				s.logf("node recovery sweep %s: %s/%s: turn over, background work still running: left at work", ev.machine, item.agent.MachineID, item.agent.SessionID)
			} else {
				freezeErrs[k] = err
				s.logf("node recovery sweep %s: freeze %s/%s failed: %v", ev.machine, item.agent.MachineID, item.agent.SessionID, err)
			}
		}
	}

	baseKey := fmt.Sprintf("%s%s@%s", nodeRecoveryKeyPrefix, ev.machine, ev.connectedAt.UTC().Format(time.RFC3339))
	if ev.bootTime > 0 {
		baseKey += fmt.Sprintf("#%d", ev.bootTime)
	}

	for _, plan := range plans {
		res.Checked++
		t := plan.todo

		// Step 1: Check whether the work was covered elsewhere or diverged in conflict.
		if len(plan.onNode) > 0 {
			cov := classifyRecoveryCoverage(plan, ev)
			switch cov.kind {
			case recoveryCovered:
				released := s.releaseCoveredNodeAgents(ctx, t, plan.onNode)
				res.Released += released
				if t.DoneAt == nil {
					detail := fmt.Sprintf("%s; taken over by %s; old Agent released and leftover waits/gates withdrawn",
						recoveryEventHeader(ev, outageMin), cov.by)
					s.signal(superviseSignal{
						Todo:    t.ID,
						Kind:    sigRecovered,
						Key:     baseKey + ":covered",
						Machine: plan.onNode[0].agent.MachineID,
						Session: plan.onNode[0].agent.SessionID,
						Minutes: outageMin,
						Detail:  detail,
					})
					res.Signalled++
				} else {
					s.logf("node recovery sweep %s: task %s already closed (%s), released %d old agent(s)",
						ev.machine, t.ID, cov.by, released)
				}
				continue

			case recoveryConflict:
				res.Conflicts++
				detail := fmt.Sprintf("%s; diverging progress conflict (old Agent kept frozen, supervisor decision required): %s",
					recoveryEventHeader(ev, outageMin), cov.detail)
				s.signal(superviseSignal{
					Todo:    t.ID,
					Kind:    sigRecovered,
					Key:     baseKey + ":conflict",
					Machine: plan.onNode[0].agent.MachineID,
					Session: plan.onNode[0].agent.SessionID,
					Minutes: outageMin,
					Detail:  detail,
				})
				res.Signalled++
				continue
			}
		}

		// Step 2: Not covered and not conflicted — check whether each affected
		// Agent can continue; unfreeze and wake resumable ones, signal otherwise.
		affected := make([]recoveryTarget, 0, len(plan.onNode)+len(plan.waiters))
		affected = append(affected, plan.onNode...)
		affected = append(affected, plan.waiters...)

		var (
			wokenAny       bool
			unresumableRef TodoAgent
			allGone        = true
			report         = noderecovery.NewReport(ev.rebooted)
			orphanReason   = orphanClosed
		)
		for _, a := range plan.active {
			am := s.canonical(a.MachineID)
			c, listed := plan.byKey[[2]string{am, a.SessionID}]
			if listed && !archiveread.SessionClosed(c) && c.Status != proto.StatusOffline && c.Status != proto.StatusInterrupted {
				allGone = false
			}
		}
		for _, item := range affected {
			k := [2]string{item.agent.MachineID, item.agent.SessionID}
			if atWork[k] {
				continue // it starts its next turn by itself once its background work ends
			}
			freezeErr := freezeErrs[k]
			if item.listed && sessionResumableAfterOutage(item.session) && freezeErr == nil {
				wakeText := formatRecoveryWakeMessage(ev, outageMin, item.step, item.isWaiter)
				sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
				err := s.call(sctx, item.agent.MachineID, DeviceSessionSend, sendParams(item.agent.SessionID, wakeText, false), nil)
				cancel()
				if err == nil {
					wokenAny = true
					res.Woken++
					continue
				}
				if sendUnknown(err) { // queued, not failed: never sent twice (noderecovery.Report.Queued)
					wokenAny = true
					res.WakeQueued++
					report.Queued(item.step)
					continue
				}
				unresumableRef = item.agent
				report.WakeFailed(item.step, err)
				continue
			}
			unresumableRef = item.agent
			report.NotWoken(item.step, unresumableReason(item.listed, item.session, ev.rebooted), freezeErr, item.listed, item.session)
			if item.listed && item.session.TurnError != "" && !proto.SilentTurnKind(item.session.TurnErrorKind) {
				orphanReason = orphanError
			}
		}
		if wokenAny {
			res.WokenTodos = append(res.WokenTodos, t.ID)
		}
		if !report.NeedsSignal() {
			if len(report.QueuedNotes()) > 0 {
				s.logf("node recovery sweep %s: task %s: %s", ev.machine, t.ID, strings.Join(report.QueuedNotes(), "; "))
			}
			continue
		}
		detail, rebootCut := report.Detail(recoveryEventHeader(ev, outageMin))
		kind := sigRecovered
		if allGone && !rebootCut {
			kind = sigOrphaned
		}
		sig := superviseSignal{
			Todo:    t.ID,
			Kind:    kind,
			Key:     baseKey,
			Machine: cmp.Or(unresumableRef.MachineID, ev.machine),
			Session: unresumableRef.SessionID,
			Minutes: outageMin,
			Detail:  detail,
		}
		if kind == sigOrphaned {
			sig.Orphan = orphanReason
		}
		s.signal(sig)
		res.Signalled++
	}
	s.logf("node recovery sweep %s (rebooted=%v, outage=%s): checked=%d frozen=%d at_work=%d released=%d conflicts=%d woken=%d wake_queued=%d signalled=%d",
		ev.machine, ev.rebooted, ev.outage.Round(time.Second), res.Checked, res.Frozen, res.AtWork, res.Released, res.Conflicts, res.Woken, res.WakeQueued, res.Signalled)
	return res, true
}

func sessionNeedsFreeze(c proto.Session) bool {
	return taskapp.SessionNeedsFreeze(c, archiveread.SessionClosed(c))
}

func classifyRecoveryCoverage(plan recoveryTaskPlan, ev nodeRecoveryEvent) recoveryCoverage {
	t := plan.todo
	prState, prURL := "", t.PRURL
	if t.PRStatus != nil {
		prState, prURL = t.PRStatus.State, cmp.Or(t.PRStatus.URL, t.PRURL)
	}
	kind, by, detail := taskapp.ClassifyRecoveryCoverage(
		t.DoneAt != nil, t.Cancelled(), t.DoneReason, prState, prURL, ev.outageStart,
		len(plan.otherActive), func(i int) (string, string, string, time.Time, bool, bool, proto.Session) {
			o := plan.otherActive[i]
			isWaiter := slices.ContainsFunc(plan.waiters, func(w recoveryTarget) bool {
				return w.agent.MachineID == o.MachineID && w.agent.SessionID == o.SessionID
			})
			sess, listed := plan.byKey[[2]string{o.MachineID, o.SessionID}]
			if !listed {
				for k, s := range plan.byKey {
					if k[1] == o.SessionID {
						sess, listed = s, true
						break
					}
				}
			}
			return o.MachineID, o.SessionID, o.Title, o.LinkedAt, isWaiter, listed, sess
		},
		len(plan.onNode), func(i int) (string, string, string, time.Time, bool, proto.Session) {
			it := plan.onNode[i]
			return it.agent.MachineID, it.agent.SessionID, it.step, it.agent.LinkedAt, it.listed, it.session
		},
	)
	return recoveryCoverage{kind: recoveryCoverageKind(kind), by: by, detail: detail}
}

// releaseCoveredNodeAgents releases old Agents on the returning node whose work
// has already been covered elsewhere, stops live ones, and withdraws their
// leftover background waits and pending approval gates.
func (s *Service) releaseCoveredNodeAgents(ctx context.Context, t Todo, items []recoveryTarget) int {
	agents := make([]TodoAgent, 0, len(items))
	workKeys := make([][2]string, 0, len(items))
	for _, item := range items {
		agents = append(agents, item.agent)
		workKeys = append(workKeys, [2]string{item.agent.MachineID, item.agent.SessionID})
		if item.listed && !archiveread.SessionClosed(item.session) && item.session.Status != proto.StatusOffline {
			sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			_ = s.call(sctx, item.agent.MachineID, deviceSessionStop, map[string]any{"session_id": item.agent.SessionID}, nil)
			cancel()
		}
		s.cancelSessionInteractions(item.agent.MachineID, item.agent.SessionID)
	}
	s.retireTodoWork(false, workKeys...)
	if err := s.releaseStoppedAgents(ctx, t.ID, agents); err != nil {
		s.logf("node recovery: release covered agents on task %s: %v", t.ID, err)
		return 0
	}
	return len(agents)
}

func activeTodoAgents(t Todo) []TodoAgent {
	var out []TodoAgent
	for _, a := range t.Agents {
		if a.ReleasedAt == nil && a.DismissedAt == nil {
			out = append(out, a)
		}
	}
	return out
}

func sessionResumableAfterOutage(c proto.Session) bool {
	return taskapp.SessionResumableAfterOutage(c, archiveread.SessionClosed(c), upstreamInvalidArgument(c))
}

func unresumableReason(listed bool, c proto.Session, rebooted bool) string {
	return taskapp.UnresumableReason(listed, archiveread.SessionClosed(c), rebooted, c)
}

func nodeMatchTokens(machineID, machineName, hostname string) []string {
	return taskapp.NodeMatchTokens(machineID, machineName, hostname)
}

func waitingOnNodeStep(c proto.Session, tokens []string) (string, bool) {
	return taskapp.WaitingOnNodeStep(c, tokens)
}

func affectedStepSummary(t Todo, c proto.Session, machineName string, isWaiter bool) string {
	return taskapp.AffectedStepSummary(t.Stage, c, machineName, isWaiter)
}

func recoveryEventHeader(ev nodeRecoveryEvent, outageMin int) string {
	return taskapp.RecoveryEventHeader(ev.machineName, ev.rebooted, outageMin)
}

func formatRecoveryWakeMessage(ev nodeRecoveryEvent, outageMin int, step string, isWaiter bool) string {
	return taskapp.FormatRecoveryWakeMessage(ev.machineName, ev.rebooted, outageMin, step, isWaiter)
}
