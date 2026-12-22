package assistant

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentwait"
	"github.com/nwverse/persona/server/internal/proto"
)

var agentSendOfflineGrace = 2 * time.Minute
var agentSendWaitTTL = 6 * time.Hour

type agentSendReplyWakeMode = agentwait.ReplyWakeMode
type agentSendWakeTarget = agentwait.ReplyWakeTarget

type agentSendWaitKey struct {
	Supervisor string
	TodoID     string
	ReplyWake  agentSendReplyWakeMode
}

type agentSendWaitTracker struct {
	mu      sync.Mutex
	batches map[agentSendWaitKey]*agentSendWaitBatch
	handled agentwait.HandledBook
}

type agentSendWaitBatch struct {
	targets    map[SessionRef]*agentSendWaitTarget
	lastSentAt time.Time
	epoch      uint64
	replyWake  agentwait.ReplyWakeWindow
	// Keep the settled targets while the wake can still be retracted and expanded by another send.
	wakeKey string
}

type agentSendWaitTarget struct {
	sentAt            time.Time
	inputID           string
	baselineRev       int64
	baselineUpdatedAt time.Time
	label             string
	sawWorking        bool
	settled           bool
	settledAt         time.Time
	outcome           string
	wakeKey           string
}

// agentWaitPoll is how often the inline wait of agent_send, agent_start and task_plan (agentwait.Wait) reads the
// agent; tests shorten it. agentWaitResult is the wait's outcome under the name agent_send_wake_test.go uses.
var agentWaitPoll = agentwait.PollInterval

type agentWaitResult = agentwait.Result

func (s *Service) waitAgentReply(ctx context.Context, receipt, inputID string, wait time.Duration, target agentwait.Target) string {
	text, _ := agentwait.Wait(ctx, s, receipt, inputID, wait, agentWaitPoll, target, questionSummary)
	return text
}
func (s *Service) trackAgentSendReplyWait(ctx context.Context, self, machine string, pre proto.Session, sentAt time.Time, inputIDs ...string) {
	s.trackAgentSendReplyWaitWithPolicy(ctx, self, machine, pre, sentAt, agentwait.NewReplyWakePolicy(agentwait.ReplyWakeImmediate), inputIDs...)
}
func (s *Service) restoredAgentSendBatch(key agentSendWaitKey) *agentSendWaitBatch {
	s.restoreSupervisePending(context.Background())
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	g, ok := b.pending[(superviseSignal{Todo: key.TodoID, Kind: sigAgentSendReplies, To: key.Supervisor, AgentSendReplyWake: key.ReplyWake}).id()]
	if !ok {
		return nil
	}
	batch := &agentSendWaitBatch{targets: map[SessionRef]*agentSendWaitTarget{}, lastSentAt: g.At, wakeKey: g.Key,
		replyWake: agentwait.RestoreReplyWakeWindow(agentwait.NewReplyWakePolicy(key.ReplyWake, g.AgentSendReplyWakeInterval), g.NotBefore)}
	for _, target := range g.AgentSendTargets {
		batch.targets[SessionRef{MachineID: target.MachineID(), SessionID: target.SessionID()}] = &agentSendWaitTarget{
			sentAt: target.SentAt(), label: target.Label(), settled: true, settledAt: target.SettledAt(), outcome: target.Outcome(), wakeKey: g.Key,
		}
	}
	return batch
}
func (s *Service) trackAgentSendReplyWaitWithPolicy(ctx context.Context, self, machine string, pre proto.Session, sentAt time.Time, policy agentwait.ReplyWakePolicy, inputIDs ...string) {
	inputID := ""
	if len(inputIDs) > 0 {
		inputID = inputIDs[0]
	}
	key := agentSendWaitKey{Supervisor: self, ReplyWake: policy.Mode()}
	if t, ok := s.taskOf(ctx, machine, pre.SessionID); ok {
		owner := t.Origin
		if t.Supervision != nil {
			owner = s.effectiveSupervisor(ctx, s.settings(ctx), t)
		}
		if owner == self {
			key.TodoID = t.ID
		}
	}
	ref := SessionRef{MachineID: machine, SessionID: pre.SessionID}
	var restored *agentSendWaitBatch
	if key.ReplyWake != agentwait.ReplyWakeImmediate {
		restored = s.restoredAgentSendBatch(key)
	}
	w := &s.tasks.agentSendWaits
	var retracts, wakes []superviseSignal
	w.mu.Lock()
	w.prune(sentAt)
	if w.batches == nil {
		w.batches = make(map[agentSendWaitKey]*agentSendWaitBatch)
	}
	batch := w.batches[key]
	if batch == nil {
		if restored != nil {
			batch = restored
		} else {
			batch = &agentSendWaitBatch{targets: make(map[SessionRef]*agentSendWaitTarget), replyWake: agentwait.NewReplyWakeWindow(policy)}
		}
		w.batches[key] = batch
	}
	if target := batch.targets[ref]; target != nil && agentwait.ReplySendIsOlder(sentAt, target.sentAt) {
		w.mu.Unlock()
		return // an older concurrent send finished its call after the newer send registered
	}
	batch.replyWake.SetPolicy(policy)
	for otherKey, otherBatch := range w.batches {
		if otherKey == key || otherKey.Supervisor != key.Supervisor || otherKey.TodoID != key.TodoID || otherBatch.targets[ref] == nil || agentwait.ReplySendIsOlder(sentAt, otherBatch.targets[ref].sentAt) {
			continue
		}
		w.removeBatchTargetLocked(otherKey, otherBatch, ref, sentAt, &retracts, &wakes)
	}
	oldWakeKey := batch.wakeKey
	keepPending := key.ReplyWake != agentwait.ReplyWakeImmediate && oldWakeKey != ""
	if !keepPending {
		if oldWakeKey != "" {
			w.handled.MarkRetracted((superviseSignal{Todo: key.TodoID, Kind: sigAgentSendReplies, To: key.Supervisor, Key: oldWakeKey, AgentSendReplyWake: key.ReplyWake}).id(), oldWakeKey, sentAt)
		}
		batch.epoch, batch.wakeKey = w.handled.NextEpoch(), ""
	}
	if sentAt.After(batch.lastSentAt) {
		batch.lastSentAt = sentAt
	}
	batch.targets[ref] = &agentSendWaitTarget{
		sentAt: sentAt, inputID: inputID, baselineRev: pre.Rev, baselineUpdatedAt: pre.UpdatedAt, label: agentLabel(pre),
	}
	w.mu.Unlock()
	if !keepPending {
		s.retractSuperviseSignal(superviseSignal{Todo: key.TodoID, Kind: sigAgentSendReplies, To: key.Supervisor, Key: oldWakeKey, AgentSendReplyWake: key.ReplyWake})
	}
	for _, g := range retracts {
		s.retractSuperviseSignal(g)
	}
	for _, g := range wakes {
		s.signal(g)
	}
}
func (t *agentSendWaitTarget) settle(outcome string, now time.Time) {
	t.settled, t.outcome, t.settledAt = true, outcome, now
}
func (b *agentSendWaitBatch) completedSignal(key agentSendWaitKey, nextEpoch func() uint64) (superviseSignal, agentwait.ReplyWakeDecision, bool) {
	if len(b.targets) == 0 {
		return superviseSignal{}, agentwait.ReplyWakeDecision{}, false
	}
	targets := make([]agentSendWakeTarget, 0, len(b.targets))
	newSettled := false
	for ref, target := range b.targets {
		if !target.settled {
			continue
		}
		newSettled = newSettled || b.wakeKey == "" || target.wakeKey != b.wakeKey
		targets = append(targets, agentwait.NewReplyWakeTarget(ref.MachineID, ref.SessionID, target.label, target.outcome, target.sentAt, target.settledAt))
	}
	if len(targets) == 0 {
		return superviseSignal{}, agentwait.ReplyWakeDecision{}, false
	}
	detail, incomplete, at, sorted := agentwait.FormatReplyWakeTargets(targets)
	urgent := incomplete || b.wakeKey != "" && b.replyWake.Deadline().IsZero()
	decision := b.replyWake.Decide(at, urgent)
	if !b.replyWake.Admit(b.wakeKey, len(b.targets), len(targets), newSettled, incomplete) {
		if key.ReplyWake == agentwait.ReplyWakeNone && newSettled && len(targets) > 0 {
			return superviseSignal{}, decision, false
		}
		return superviseSignal{}, agentwait.ReplyWakeDecision{}, false
	}
	if key.ReplyWake == agentwait.ReplyWakeDeferred && b.wakeKey != "" {
		b.epoch = nextEpoch()
	}
	b.wakeKey = fmt.Sprintf("%d@%d", b.lastSentAt.UnixNano(), b.epoch)
	for _, target := range b.targets {
		if target.settled {
			target.wakeKey = b.wakeKey
		}
	}
	return superviseSignal{
		Todo: key.TodoID, To: key.Supervisor, Kind: sigAgentSendReplies, At: at,
		Key: b.wakeKey, Detail: detail, AgentSendIncomplete: incomplete, AgentSendTargets: sorted,
		AgentSendReplyWake: key.ReplyWake, AgentSendReplyWakeInterval: b.replyWake.Policy().Interval(),
		NotBefore: decision.NotBefore(), agentSendTracked: true,
	}, decision, true
}
func (s *Service) mergeAgentSendReplyPoliciesLocked(cur, next superviseSignal) superviseSignal {
	if cur.Kind != sigAgentSendReplies || next.Kind != sigAgentSendReplies {
		return next
	}
	merged, other := next, cur
	targets := agentwait.MergeReplyWakeTargets(cur.AgentSendTargets, next.AgentSendTargets)
	merged.AgentSendTargets = targets
	merged.Detail, merged.AgentSendIncomplete, merged.At, _ = agentwait.FormatReplyWakeTargets(targets)
	merged.NotBefore, merged.AgentSendReplyWakeInterval = agentwait.MergeReplyWakeTiming(cur.NotBefore, cur.AgentSendReplyWakeInterval, next.NotBefore, next.AgentSendReplyWakeInterval)
	w := &s.tasks.agentSendWaits
	w.mu.Lock()
	defer w.mu.Unlock()
	if otherBatch := w.batches[agentSendWaitKey{Supervisor: other.To, TodoID: other.Todo, ReplyWake: other.AgentSendReplyWake}]; agentwait.ShouldRetireMergedReplyWake(other.AgentSendReplyWake, merged.AgentSendReplyWake, other.Key, merged.Key) && otherBatch != nil {
		maps.DeleteFunc(otherBatch.targets, func(_ SessionRef, target *agentSendWaitTarget) bool { return target.settled })
		if len(otherBatch.targets) == 0 {
			delete(w.batches, agentSendWaitKey{Supervisor: other.To, TodoID: other.Todo, ReplyWake: other.AgentSendReplyWake})
		}
		w.handled.MarkRetracted(other.id(), other.Key, time.Now())
	}
	return merged
}

func (s *Service) noteAgentSendReplyObserved(machine string, sess proto.Session, now time.Time) {
	ref := SessionRef{MachineID: machine, SessionID: sess.SessionID}
	w := &s.tasks.agentSendWaits
	var wakes []superviseSignal
	w.mu.Lock()
	w.prune(now)
	for key, batch := range w.batches {
		target := batch.targets[ref]
		if target == nil || target.settled || now.Before(target.sentAt) {
			continue
		}
		outcome := agentwait.ReplyTurnOutcomeFunc(latestTurnError)(sess)
		if agentwait.NeedsYou(&sess) {
			outcome = "needs_you"
		}
		target.settle(outcome, now)
		g, decision, ok := batch.completedSignal(key, w.handled.NextEpoch)
		agentwait.LogReplyWakeDecision(s.logf, key.Supervisor, key.TodoID, decision)
		if ok {
			wakes = append(wakes, g)
		}
	}
	w.mu.Unlock()
	for _, g := range wakes {
		s.signal(g)
	}
}
func (t *agentSendWaitTarget) reconcile(sess *proto.Session, now time.Time) bool {
	if outcome, ok := agentwait.ReconcileTarget(t.sentAt, t.baselineUpdatedAt, t.baselineRev, &t.sawWorking, sess, now, agentSendOfflineGrace, agentwait.ReplyTurnOutcomeFunc(latestTurnError)); ok {
		t.settle(outcome, now)
	}
	return t.settled
}
func (s *Service) reconcileAgentSendReplyWaits(machine string, list []proto.Session, now time.Time) {
	w := &s.tasks.agentSendWaits
	var wakes []superviseSignal
	var traces []string
	var listed map[string]*proto.Session
	w.mu.Lock()
	w.prune(now)
	for key, batch := range w.batches {
		settled := false
		for ref, target := range batch.targets {
			if ref.MachineID != machine || target.settled || now.Before(target.sentAt) {
				continue
			}
			if listed == nil {
				listed = make(map[string]*proto.Session, len(list))
				for i := range list {
					if !list[i].IsDeleted() {
						listed[list[i].SessionID] = &list[i]
					}
				}
			}
			if target.reconcile(listed[ref.SessionID], now) {
				settled = true
			}
		}
		if settled {
			g, decision, ok := batch.completedSignal(key, w.handled.NextEpoch)
			if trace := decision.Trace(key.Supervisor, key.TodoID); trace != "" {
				traces = append(traces, trace)
			}
			if ok {
				wakes = append(wakes, g)
			}
		}
	}
	w.mu.Unlock()
	agentwait.LogReplyWakeTraces(s.logf, traces)
	for _, g := range wakes {
		s.signal(g)
	}
}

// sweepAgentSendReplyWaits reuses cached rows: the node sends no new event for an unchanged inventory, even after
// an offline target has passed its grace period or a fast turn has ended before its send registered.
func (s *Service) sweepAgentSendReplyWaits(now time.Time) {
	if s.devs == nil {
		return
	}
	w := &s.tasks.agentSendWaits
	w.mu.Lock()
	machines := map[string]bool{}
	for _, batch := range w.batches {
		for ref, target := range batch.targets {
			if !target.settled {
				machines[ref.MachineID] = true
			}
		}
	}
	w.mu.Unlock()
	for machine := range machines {
		if !s.devs.ConnectedAt(machine).IsZero() {
			if list, ok := s.devs.Sessions(machine); ok {
				s.reconcileAgentSendReplyWaits(machine, list, now)
			}
		}
	}
}
func (w *agentSendWaitTracker) prune(now time.Time) {
	for key, batch := range w.batches {
		if due := batch.replyWake.Deadline(); now.Sub(batch.lastSentAt) >= agentSendWaitTTL && (due.IsZero() || now.Sub(due) >= agentSendWaitTTL) {
			delete(w.batches, key)
		}
	}
	w.handled.Prune(now, agentSendWaitTTL)
}
func (s *Service) pruneExpiredAgentSendWaits(now time.Time) {
	w := &s.tasks.agentSendWaits
	w.mu.Lock()
	w.prune(now)
	w.mu.Unlock()
}

// removeBatchTargetLocked removes ref from batch, recording any retraction and emitting a narrowed
// wake if remaining targets in the batch are already settled. w.mu is held.
func (w *agentSendWaitTracker) removeBatchTargetLocked(key agentSendWaitKey, batch *agentSendWaitBatch, ref SessionRef, at time.Time, retracts *[]superviseSignal, wakes *[]superviseSignal) {
	delete(batch.targets, ref)
	oldWakeKey := batch.wakeKey
	if oldWakeKey != "" {
		old := superviseSignal{Todo: key.TodoID, Kind: sigAgentSendReplies, To: key.Supervisor, Key: oldWakeKey, AgentSendReplyWake: key.ReplyWake}
		w.handled.MarkRetracted(old.id(), old.Key, at)
		*retracts = append(*retracts, old)
	}
	if len(batch.targets) == 0 {
		delete(w.batches, key)
		if oldWakeKey == "" {
			*retracts = append(*retracts, superviseSignal{Todo: key.TodoID, Kind: sigAgentSendReplies, To: key.Supervisor, AgentSendReplyWake: key.ReplyWake})
		}
		return
	}
	batch.epoch, batch.wakeKey = w.handled.NextEpoch(), ""
	if g, _, ok := batch.completedSignal(key, w.handled.NextEpoch); ok {
		*wakes = append(*wakes, g)
	}
}

// noteAgentSendReplyRead consumes settled or already-completed waits for ref when the sending
// conversation reads it back with agent_read, while leaving mid-turn peeks waiting.
func (s *Service) noteAgentSendReplyRead(self, machine string, sess proto.Session, items []proto.Item, readAt time.Time) {
	if self == "" || machine == "" || sess.SessionID == "" {
		return
	}
	ref := SessionRef{MachineID: machine, SessionID: sess.SessionID}
	w := &s.tasks.agentSendWaits
	var retracts, wakes []superviseSignal
	observed := false
	unsettledInBatch := false
	w.mu.Lock()
	w.prune(readAt)
	for key, batch := range w.batches {
		if key.Supervisor != self {
			continue
		}
		target := batch.targets[ref]
		if target == nil {
			continue
		}
		if !agentwait.ObservedReply(target.settled, target.sentAt, target.baselineUpdatedAt, target.baselineRev, target.inputID, &target.sawWorking, sess, items, readAt, agentSendOfflineGrace) {
			unsettledInBatch = true
			continue
		}
		observed = true
		w.removeBatchTargetLocked(key, batch, ref, readAt, &retracts, &wakes)
	}
	if observed || !unsettledInBatch {
		w.handled.RecordHandled(self, ref.MachineID, ref.SessionID, readAt)
	}
	w.mu.Unlock()
	for _, g := range retracts {
		s.retractSuperviseSignal(g)
	}
	for _, g := range wakes {
		s.signal(g)
	}
	s.consumePendingAgentSendReplyTarget(self, ref, readAt, false)
}

// dismissAgentSendReplyTarget retires any tracked wait or pending wake for (self, ref) after an
// explicit handling action (non-tracked agent_send, agent_interrupt, agent_archive).
func (s *Service) dismissAgentSendReplyTarget(self string, ref SessionRef, at time.Time) {
	if self == "" || ref.MachineID == "" || ref.SessionID == "" {
		return
	}
	w := &s.tasks.agentSendWaits
	var retracts, wakes []superviseSignal
	w.mu.Lock()
	w.prune(at)
	w.handled.RecordHandled(self, ref.MachineID, ref.SessionID, at)
	for key, batch := range w.batches {
		if key.Supervisor != self || batch.targets[ref] == nil {
			continue
		}
		w.removeBatchTargetLocked(key, batch, ref, at, &retracts, &wakes)
	}
	w.mu.Unlock()
	for _, g := range retracts {
		s.retractSuperviseSignal(g)
	}
	for _, g := range wakes {
		s.signal(g)
	}
	s.consumePendingAgentSendReplyTarget(self, ref, at, false)
}

// dismissAgentSendReplyWaitsForTodo retires reply waits and pending sigAgentSendReplies wakes for
// todoID. When self is empty (closed/deleted to-do), every supervisor's waits on todoID are retired.
func (s *Service) dismissAgentSendReplyWaitsForTodo(self, todoID string, at time.Time, agents ...TodoAgent) {
	if todoID == "" {
		return
	}
	w := &s.tasks.agentSendWaits
	var retracts, wakes []superviseSignal
	w.mu.Lock()
	w.prune(at)
	w.handled.RecordTodoHandled(self, todoID, at)
	for key, batch := range w.batches {
		if key.TodoID == todoID && (self == "" || key.Supervisor == self) {
			if batch.wakeKey != "" {
				old := superviseSignal{Todo: key.TodoID, Kind: sigAgentSendReplies, To: key.Supervisor, Key: batch.wakeKey, AgentSendReplyWake: key.ReplyWake}
				w.handled.MarkRetracted(old.id(), old.Key, at)
				retracts = append(retracts, old)
			} else {
				retracts = append(retracts, superviseSignal{Todo: key.TodoID, Kind: sigAgentSendReplies, To: key.Supervisor, AgentSendReplyWake: key.ReplyWake})
			}
			delete(w.batches, key)
			continue
		}
		if self != "" && key.Supervisor == self && key.TodoID == "" && len(agents) > 0 {
			for _, a := range agents {
				if a.ReleasedAt != nil || a.DismissedAt != nil {
					continue
				}
				ref := SessionRef{MachineID: a.MachineID, SessionID: a.SessionID}
				if target := batch.targets[ref]; target != nil && target.settled {
					w.handled.RecordHandled(self, ref.MachineID, ref.SessionID, at)
					w.removeBatchTargetLocked(key, batch, ref, at, &retracts, &wakes)
					if w.batches[key] == nil {
						break
					}
				}
			}
		}
	}
	w.mu.Unlock()
	for _, g := range retracts {
		s.retractSuperviseSignal(g)
	}
	for _, g := range wakes {
		s.signal(g)
	}
	s.retractPendingAgentSendRepliesForTodo(self, todoID, at)
}

// markAgentSendReplyTodoDone records a to-do close under only the leaf agentSendWaits mutex so
// setTodoRow callers that still hold relays.mu (e.g. commitExpiredQuestionAnswer) cannot deadlock.
// todoRowSet flushes the durable SupervisePending retraction after releasing outer locks.
func (s *Service) markAgentSendReplyTodoDone(todoID string, at time.Time) {
	if todoID == "" {
		return
	}
	w := &s.tasks.agentSendWaits
	w.mu.Lock()
	w.prune(at)
	w.handled.RecordTodoHandled("", todoID, at)
	for key, batch := range w.batches {
		if key.TodoID != todoID {
			continue
		}
		if batch.wakeKey != "" {
			w.handled.MarkRetracted((superviseSignal{Todo: key.TodoID, Kind: sigAgentSendReplies, To: key.Supervisor, Key: batch.wakeKey, AgentSendReplyWake: key.ReplyWake}).id(), batch.wakeKey, at)
		}
		delete(w.batches, key)
	}
	w.handled.MarkPendingRetractTodo(todoID, at)
	w.mu.Unlock()
}
func (s *Service) flushPendingAgentSendReplyTodoRetractions() {
	w := &s.tasks.agentSendWaits
	w.mu.Lock()
	pending := w.handled.TakePendingRetractTodos()
	w.mu.Unlock()
	for todoID, at := range pending {
		s.retractPendingAgentSendRepliesForTodo("", todoID, at)
	}
}

// noteAgentSendInteractionAnswered retracts a pending needs_you wake for (self, machine, sessionID)
// and resets an active tracked target to wait for the post-answer reply.
func (s *Service) noteAgentSendInteractionAnswered(self, machine, sessionID string, sess proto.Session, at time.Time) {
	if self == "" || machine == "" || sessionID == "" {
		return
	}
	ref := SessionRef{MachineID: machine, SessionID: sessionID}
	w := &s.tasks.agentSendWaits
	var retracts []superviseSignal
	activeInBatch := false
	w.mu.Lock()
	w.prune(at)
	for key, batch := range w.batches {
		if key.Supervisor != self {
			continue
		}
		target := batch.targets[ref]
		if target == nil {
			continue
		}
		if target.settled && target.outcome == "needs_you" {
			activeInBatch = true
			if batch.wakeKey != "" {
				old := superviseSignal{Todo: key.TodoID, Kind: sigAgentSendReplies, To: key.Supervisor, Key: batch.wakeKey, AgentSendReplyWake: key.ReplyWake}
				w.handled.MarkRetracted(old.id(), old.Key, at)
				retracts = append(retracts, old)
			} else {
				retracts = append(retracts, superviseSignal{Todo: key.TodoID, Kind: sigAgentSendReplies, To: key.Supervisor, AgentSendReplyWake: key.ReplyWake})
			}
			target.settled, target.outcome, target.settledAt = false, "", time.Time{}
			target.sawWorking = false
			target.sentAt, target.inputID = at, ""
			target.baselineRev, target.baselineUpdatedAt = sess.Rev, sess.UpdatedAt
			batch.epoch, batch.wakeKey = w.handled.NextEpoch(), ""
			if at.After(batch.lastSentAt) {
				batch.lastSentAt = at
			}
		} else if !target.settled {
			activeInBatch = true
		}
	}
	if !activeInBatch {
		w.handled.RecordHandled(self, ref.MachineID, ref.SessionID, at)
	}
	w.mu.Unlock()
	for _, g := range retracts {
		s.retractSuperviseSignal(g)
	}
	if !activeInBatch {
		s.consumePendingAgentSendReplyTarget(self, ref, at, true)
	}
}
func narrowAgentSendSignal(g superviseSignal, ref SessionRef, at time.Time, onlyNeedsYou bool, nextEpoch func() uint64) (superviseSignal, bool, bool) {
	if len(g.AgentSendTargets) > 0 {
		detail, incomplete, latestAt, sorted, removed, drop := agentwait.NarrowReplyWakeTargets(g.AgentSendTargets, ref.MachineID, ref.SessionID, at, onlyNeedsYou)
		if !removed || drop {
			return superviseSignal{}, removed, drop
		}
		narrowed := g
		narrowed.Key = fmt.Sprintf("%s~%d", g.Key, nextEpoch())
		narrowed.Detail = detail
		narrowed.AgentSendIncomplete = incomplete
		narrowed.AgentSendTargets = sorted
		narrowed.PendingPredecessors = nil
		if !latestAt.IsZero() {
			narrowed.At = latestAt
		}
		return narrowed, true, false
	}
	if !g.At.IsZero() && g.At.After(at) {
		return superviseSignal{}, false, false
	}
	detail, incomplete, changed, drop := agentwait.NarrowDetail(g.Detail, ref.MachineID, ref.SessionID, onlyNeedsYou)
	if !changed || drop {
		return superviseSignal{}, changed, drop
	}
	narrowed := g
	narrowed.Key, narrowed.Detail, narrowed.AgentSendIncomplete, narrowed.PendingPredecessors = fmt.Sprintf("%s~%d", g.Key, nextEpoch()), detail, incomplete, nil
	return narrowed, true, false
}
func clearEmptyBatchBucketLocked(b *superviseBook, to string) {
	if to == "" {
		return
	}
	for _, other := range b.pending {
		if other.batchTo == to {
			return
		}
	}
	delete(b.batch, to)
}

// consumePendingAgentSendReplyTarget narrows or retracts restored pending/durable sigAgentSendReplies
// entries for self when ref is read or handled after a restart (when w.batches has no live batch).
func (s *Service) consumePendingAgentSendReplyTarget(self string, ref SessionRef, at time.Time, onlyNeedsYou bool) {
	b := &s.supervise
	w := &s.tasks.agentSendWaits
	b.mu.Lock()
	defer b.mu.Unlock()
	b.init()

	liveOwned := func(g superviseSignal) bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		batch := w.batches[agentSendWaitKey{Supervisor: g.To, TodoID: g.Todo, ReplyWake: g.AgentSendReplyWake}]
		return batch != nil && batch.wakeKey != "" && batch.wakeKey == g.Key && batch.targets[ref] != nil
	}
	markAndNext := func(old superviseSignal) func() uint64 {
		return func() uint64 {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.handled.MarkRetracted(old.id(), old.Key, at)
			return w.handled.NextEpoch()
		}
	}
	markRetracted := func(old superviseSignal) {
		w.mu.Lock()
		w.handled.MarkRetracted(old.id(), old.Key, at)
		w.mu.Unlock()
	}

	type narrowedEntry struct {
		oldKey string
		rep    superviseSignal
	}
	narrowedByID := map[string]narrowedEntry{}
	deletedByID := map[string]superviseSignal{}
	for id, cur := range b.pending {
		if cur.Kind != sigAgentSendReplies || cur.To != self || liveOwned(cur) {
			continue
		}
		narrowed, changed, drop := narrowAgentSendSignal(cur, ref, at, onlyNeedsYou, markAndNext(cur))
		if !changed {
			continue
		}
		markRetracted(cur)
		b.forgetToldLocked(cur)
		if drop {
			delete(b.pending, id)
			clearEmptyBatchBucketLocked(b, cur.batchTo)
			deletedByID[id] = cur
		} else {
			b.pending[id] = narrowed
			narrowedByID[id] = narrowedEntry{oldKey: cur.Key, rep: narrowed}
		}
	}

	r := &s.relays
	r.mu.Lock()
	if s.relayLocked(context.Background()) && len(r.st.SupervisePending) > 0 {
		previous := maps.Clone(r.st.SupervisePending)
		next := maps.Clone(previous)
		dirty := false
		for id, cur := range next {
			if cur.Kind != sigAgentSendReplies || cur.To != self || liveOwned(cur) {
				continue
			}
			if entry, ok := narrowedByID[id]; ok && cur.Key == entry.oldKey {
				next[id] = entry.rep
				dirty = true
				continue
			}
			if del, ok := deletedByID[id]; ok && cur.Key == del.Key {
				delete(next, id)
				dirty = true
				continue
			}
			narrowed, changed, drop := narrowAgentSendSignal(cur, ref, at, onlyNeedsYou, markAndNext(cur))
			if !changed {
				continue
			}
			markRetracted(cur)
			b.forgetToldLocked(cur)
			if drop {
				delete(next, id)
			} else {
				next[id] = narrowed
			}
			dirty = true
		}
		if dirty {
			if len(next) == 0 {
				next = nil
			}
			r.st.SupervisePending = next
			if err := s.saveRelayLocked(); err != nil {
				r.st.SupervisePending = previous
				s.logf("supervise: could not update pending agent_send_replies after read: %v", err)
			}
		}
	}
	r.mu.Unlock()
}
func (s *Service) retractPendingAgentSendRepliesForTodo(self, todoID string, at time.Time) {
	prefix := todoID + "|" + sigAgentSendReplies + "@"
	matches := func(id string, g superviseSignal) bool {
		if g.Kind != sigAgentSendReplies || g.Todo != todoID || !strings.HasPrefix(id, prefix) {
			return false
		}
		return self == "" || g.To == self
	}
	b := &s.supervise
	w := &s.tasks.agentSendWaits
	b.mu.Lock()
	defer b.mu.Unlock()
	b.init()
	var retracted []superviseSignal
	for id, cur := range b.pending {
		if !matches(id, cur) {
			continue
		}
		delete(b.pending, id)
		clearEmptyBatchBucketLocked(b, cur.batchTo)
		b.forgetToldLocked(cur)
		retracted = append(retracted, cur)
	}
	r := &s.relays
	r.mu.Lock()
	if s.relayLocked(context.Background()) && len(r.st.SupervisePending) > 0 {
		previous := maps.Clone(r.st.SupervisePending)
		next := maps.Clone(previous)
		dirty := false
		for id, cur := range next {
			if !matches(id, cur) {
				continue
			}
			delete(next, id)
			b.forgetToldLocked(cur)
			retracted = append(retracted, cur)
			dirty = true
		}
		if dirty {
			if len(next) == 0 {
				next = nil
			}
			r.st.SupervisePending = next
			if err := s.saveRelayLocked(); err != nil {
				r.st.SupervisePending = previous
				s.logf("supervise: could not retract pending agent_send_replies for %s: %v", todoID, err)
			}
		}
	}
	r.mu.Unlock()
	if len(retracted) > 0 {
		w.mu.Lock()
		for _, g := range retracted {
			w.handled.MarkRetracted(g.id(), g.Key, at)
		}
		w.mu.Unlock()
	}
}

// agentSendReplyStillValid revalidates a sigAgentSendReplies signal before rendering or retrying a
// tried queued relay. Untried restored wakes can narrow to only remaining unread targets; tried
// queued relays keep their exact text while unread targets remain and drop once all are handled.
func (s *Service) agentSendReplyStillValid(g superviseSignal, triedQueued bool) (superviseSignal, bool) {
	if g.Kind != sigAgentSendReplies {
		return g, true
	}
	w := &s.tasks.agentSendWaits
	w.mu.Lock()
	defer w.mu.Unlock()
	if !triedQueued {
		if w.handled.IsRetracted(g.id(), g.Key) {
			return superviseSignal{}, false
		}
		if batch := w.batches[agentSendWaitKey{Supervisor: g.To, TodoID: g.Todo, ReplyWake: g.AgentSendReplyWake}]; batch != nil {
			if batch.wakeKey != "" && batch.wakeKey == g.Key {
				return g, true
			}
			return superviseSignal{}, false
		}
		if g.agentSendTracked {
			return superviseSignal{}, false
		}
	}
	if w.handled.IsTodoHandled(g.To, g.Todo, g.At) {
		return superviseSignal{}, false
	}
	if len(g.AgentSendTargets) > 0 {
		unread := w.handled.UnreadTargets(g.To, g.At, g.AgentSendTargets)
		if len(unread) == 0 {
			return superviseSignal{}, false
		}
		if !triedQueued && len(unread) < len(g.AgentSendTargets) {
			detail, incomplete, latestAt, sorted := agentwait.FormatReplyWakeTargets(unread)
			g.Detail = detail
			g.AgentSendIncomplete = incomplete
			g.AgentSendTargets = sorted
			if !latestAt.IsZero() {
				g.At = latestAt
			}
		}
		return g, true
	}
	if refs := agentwait.ParseDetailRefs(g.Detail); len(refs) > 0 && w.handled.AllRefsHandled(g.To, g.At, refs) {
		return superviseSignal{}, false
	}
	return g, true
}
func (w *agentSendWaitTracker) retireDeferredAgentSendBatchLocked(key agentSendWaitKey, batch *agentSendWaitBatch, g superviseSignal) []superviseSignal {
	for _, dt := range g.AgentSendTargets {
		ref := SessionRef{MachineID: dt.MachineID(), SessionID: dt.SessionID()}
		if cur := batch.targets[ref]; cur != nil && cur.settled && (dt.SentAt().IsZero() || !cur.sentAt.After(dt.SentAt())) {
			delete(batch.targets, ref)
		}
	}
	batch.replyWake.Reset()
	if len(batch.targets) == 0 {
		delete(w.batches, key)
		return nil
	}
	batch.epoch, batch.wakeKey = w.handled.NextEpoch(), ""
	if next, _, ok := batch.completedSignal(key, w.handled.NextEpoch); ok {
		return []superviseSignal{next}
	}
	return nil
}
func (s *Service) retireAgentSendReplyWakes(list []superviseSignal) {
	w := &s.tasks.agentSendWaits
	now := time.Now()
	var wakes []superviseSignal
	for _, g := range list {
		if g.Kind != sigAgentSendReplies {
			continue
		}
		key := agentSendWaitKey{Supervisor: g.To, TodoID: g.Todo, ReplyWake: g.AgentSendReplyWake}
		w.mu.Lock()
		w.handled.MarkRetracted(g.id(), g.Key, now)
		if batch := w.batches[key]; batch != nil && batch.wakeKey == g.Key {
			if key.ReplyWake == agentwait.ReplyWakeDeferred {
				wakes = append(wakes, w.retireDeferredAgentSendBatchLocked(key, batch, g)...)
			} else {
				delete(w.batches, key)
			}
		}
		w.mu.Unlock()
	}
	for _, g := range wakes {
		s.signal(g)
	}
}

// retireDeliveredAgentSendReplyWakes retires delivered targets even when a concurrent follow-up
// agent_send expanded the batch while tryDirectRelay was in flight.
func (s *Service) retireDeliveredAgentSendReplyWakes(list []superviseSignal) {
	w := &s.tasks.agentSendWaits
	now := time.Now()
	var retracts, wakes []superviseSignal
	w.mu.Lock()
	for _, g := range list {
		if g.Kind != sigAgentSendReplies {
			continue
		}
		w.handled.MarkRetracted(g.id(), g.Key, now)
		key := agentSendWaitKey{Supervisor: g.To, TodoID: g.Todo, ReplyWake: g.AgentSendReplyWake}
		batch := w.batches[key]
		if batch == nil {
			continue
		}
		if batch.wakeKey == g.Key {
			if key.ReplyWake == agentwait.ReplyWakeDeferred {
				wakes = append(wakes, w.retireDeferredAgentSendBatchLocked(key, batch, g)...)
			} else {
				delete(w.batches, key)
			}
			continue
		}
		removed := false
		for _, dt := range g.AgentSendTargets {
			ref := SessionRef{MachineID: dt.MachineID(), SessionID: dt.SessionID()}
			if cur := batch.targets[ref]; cur != nil && cur.settled && (dt.SentAt().IsZero() || !cur.sentAt.After(dt.SentAt())) {
				delete(batch.targets, ref)
				removed = true
			}
		}
		if !removed {
			continue
		}
		oldWakeKey := batch.wakeKey
		if oldWakeKey != "" {
			old := superviseSignal{Todo: key.TodoID, Kind: sigAgentSendReplies, To: key.Supervisor, Key: oldWakeKey, AgentSendReplyWake: key.ReplyWake}
			w.handled.MarkRetracted(old.id(), old.Key, now)
			retracts = append(retracts, old)
		}
		if len(batch.targets) == 0 {
			delete(w.batches, key)
			continue
		}
		batch.epoch, batch.wakeKey = w.handled.NextEpoch(), ""
		if next, _, ok := batch.completedSignal(key, w.handled.NextEpoch); ok {
			wakes = append(wakes, next)
		}
	}
	w.mu.Unlock()
	for _, g := range retracts {
		s.retractSuperviseSignal(g)
	}
	for _, g := range wakes {
		s.signal(g)
	}
}
func (s *Service) retargetAgentSendWaits(oldSupervisor, newSupervisor string, todoIDs map[string]bool) {
	if oldSupervisor == "" || newSupervisor == "" || oldSupervisor == newSupervisor || len(todoIDs) == 0 {
		return
	}
	w := &s.tasks.agentSendWaits
	w.mu.Lock()
	defer w.mu.Unlock()
	for todoID := range todoIDs {
		for oldKey, batch := range w.batches {
			if oldKey.Supervisor != oldSupervisor || oldKey.TodoID != todoID {
				continue
			}
			newKey := oldKey
			newKey.Supervisor = newSupervisor
			delete(w.batches, oldKey)
			if existing := w.batches[newKey]; existing != nil {
				if existing.targets == nil {
					existing.targets = map[SessionRef]*agentSendWaitTarget{}
				}
				for ref, target := range batch.targets {
					if _, has := existing.targets[ref]; !has {
						existing.targets[ref] = target
					}
				}
			} else {
				w.batches[newKey] = batch
			}
		}
		w.handled.RetargetTodo(oldSupervisor, newSupervisor, todoID)
	}
}
