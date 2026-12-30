package assistant

import (
	"cmp"
	"context"
	"errors"
	"github.com/nwverse/persona/server/internal/assistant/limitwait"
	"github.com/nwverse/persona/server/internal/assistant/models"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistant/logicalrow"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/task/quiet"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistant/task/turns"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// ---- the turns a task's completion was handled for (#5718) ----
//
// Completion handling (the receipt, the judgment, the supervision message: tasks_follow.go, done.go,
// supervise_events.go) used to start only where a session list said working and a later one done or idle. A node
// whose inventory never says working for a runtime (idle, done or unknown through the whole turn), a manager that was
// down or disconnected while the turn ended, and a list that arrives out of order all left a finished turn with
// nothing, or handled it twice.
//
// Here completion is reconciled by session and turn instead. The runtime closes a turn in its transcript (turnEndOf),
// and that end names the turn. The ledger below, kept in the database, says for each open task which turn of which
// session was taken up, the judgment written for it and whether its supervision signal was told:
//
//   - the receipt of (task, machine, session, turn) has one feed id (receiptID): written once, whoever writes it;
//   - a turn taken up again (the same end told twice, a stale working row before it, a manager started again) gets
//     no second judgment: the one on the ledger is put back, or made now when there is none yet (turnAgain);
//   - its signal is told once: the ledger keeps what was told, and a manager started again tells what was not;
//   - the supervision sweep reads the transcript of a supervised task whose agents look stopped and whose rows moved
//     since it last looked, and takes up a closed turn the ledger does not have (watchTurn, recoverTurn), through the
//     end's own handler (settleTurn, tasks_follow.go): nothing of the task is changed for an end that handler refuses
//     or puts off, and a look that cannot finish is tried again ever later, or not at all where looking cannot help.
//
// A turn the runtime did not close in its transcript (an older runtime, a transcript that cannot be read) has no
// name: it is handled as before, from the working → stopped edge alone, and the sweep does not take it up. When its
// end record shows later (the node can say stopped before the runtime wrote it), the turn the ledger has is
// recognised as that one and gets its name (sameUnnamed): it is not a new turn.

var (
	// turnRecoverMost is how many transcripts the supervision sweep reads at one time looking for a turn that ended
	// unheard: the rest wait for the next tick.
	turnRecoverMost = 4
	// turnJudgeTries is how often the sweep has a turn judged whose judgment did not land; when the last one does not
	// land either, the turn is told unjudged.
	turnJudgeTries = 3
	// receiptRetryAfter is how long after a look that could not ask the task's agents again the turn end is looked at
	// once more (taskTurnSettled).
	receiptRetryAfter = 30 * time.Second
	// turnRetryBase and turnRetryMost space the sweep's looks at a row that stays as it is while a look at it could not
	// finish (the node did not answer the read, the judgment did not land): the next tick, then turnRetryBase doubled
	// each time, turnRetryMost at most. A row that moved is looked at on the next tick whatever came before.
	turnRetryBase = time.Minute
	turnRetryMost = 10 * time.Minute
)

func turnEndOf(items []proto.Item) (turns.TurnClose, bool) {
	key, at := transcript.LastTurnEnd(items)
	return turns.TurnClose{Key: key, At: at}, key != ""
}

func turnEndForSession(row proto.Session, items []proto.Item) (turns.TurnClose, bool) {
	key, at := transcript.LastTurnEndForSession(row, items)
	return turns.TurnClose{Key: key, At: at}, key != ""
}

// newTurnLedger is the turn ledger kept in store, with this service's gates, quiet book, connections and to-dos.
func (s *Service) newTurnLedger(store func() roundbind.RoundStore) *turns.Ledger {
	return turns.New(store, &s.tasks.judging, &s.tasks.recover, &s.tasks.quiet, s.publishSessions, s.logf,
		func(machine string) time.Time {
			if s.devs == nil {
				return time.Time{}
			}
			return s.devs.ConnectedAt(machine)
		},
		func(id string) int { t, _ := s.todos.resident(id); return len(t.Agents) }, s.canonical)
}

// replayTurnSignal queues only the still-current, untold ledger signal. Recovery can wait on Inbox I/O while
// another turn is taken or judged: replay must never use signal's normal path to replace that newer ledger entry.
func (s *Service) replayTurnSignal(todo string, expected turns.TaskTurn) {
	s.tasks.turns.Replay(todo, expected,
		func(id, kind, key string) bool { return s.outageHoldCoversTurn(id, kind, key) },
		func(sig turns.TurnSignal, resultID, to string, unlinked []turns.UnlinkedPane) {
			g := superviseSignal{Todo: todo, Kind: sig.Kind, Key: sig.Key, Machine: sig.Machine, Session: sig.Session, Recipient: sig.Recipient, Detail: sig.Detail, Handoff: sig.Handoff,
				JudgeDown: sig.JudgeDown, Unfinished: sig.Unfinished, TaskResultID: resultID, To: to}
			if len(unlinked) > 0 {
				g.Unlinked = unlinked
			}
			s.queueSignal(g)
		})
}

// pruneTurns takes the turns of todos closed or gone off the ledger (the sweep, each tick; a write only when there is
// one to take off): the ledger holds one turn for each open task that had one, no more. A closed task that is opened
// again starts from what ends after that (recoverTurn), and a turn's receipt keeps its one id in the feed.
func (s *Service) pruneTurns(ctx context.Context) {
	// The verdicts and Stops kept past their time (task/quiet); the apps are told the rows that lose one.
	for m := range s.tasks.quiet.Prune(time.Now(), cmp.Or(s.tasks.timings.QuietMarkKeep, quiet.QuietMarkKeep), "", nil) {
		s.tasks.judging.Go(ctx, "", func(context.Context) { s.publishSessions(m) }) // drained with judging
	}
	if s.todosLoaded() { // the starts of the rounds of tasks no longer open (markRound)
		s.tasks.rounds.Keep(ctx, s.tasks.judging.Gated(s.store()), func(id string) bool { t, ok := s.todoNow(id); return ok && t.DoneAt == nil })
	}
	ids, hasRowCache := s.tasks.turns.PruneCandidates(ctx)
	if ids == nil && !hasRowCache {
		return
	}
	var gone []string
	var activeRefs map[[2]string]bool
	asked := time.Now() // a close after this is of the task opened again: it stays
	s.todos.mu.RLock()
	if s.todos.loaded {
		for _, id := range ids {
			if t := s.todos.todos[id]; t == nil || t.DoneAt != nil {
				gone = append(gone, id)
			}
		}
		if hasRowCache {
			activeRefs = map[[2]string]bool{}
			for _, t := range s.todos.todos {
				if t == nil || t.DoneAt != nil {
					continue
				}
				for _, a := range t.Agents {
					if a.Active() {
						activeRefs[[2]string{a.MachineID, a.SessionID}] = true
					}
				}
			}
		}
	}
	s.todos.mu.RUnlock()
	if len(gone) == 0 && activeRefs == nil {
		return
	}
	s.tasks.turns.PruneClosed(ctx, asked, gone, activeRefs)
}

// turnStartHeard: a start of task id's work was heard that no receipt closed yet (heard), and whether a look is
// handling an end of it right now (settling). Both are read under the task lock, under which settleTurn sets the
// reservation and the mark together: there is no moment at which this sees the one without the other. The ledger
// is not asked (turns.Ledger's lock order).
func (s *Service) turnStartHeard(id string) (heard, settling bool) {
	s.tasks.mu.Lock()
	defer s.tasks.mu.Unlock()
	work, started := s.tasks.working[id]
	receipt, receipted := s.tasks.receipted[id]
	return started && !(receipted && !receipt.Before(work)), s.tasks.judging.Has(id)
}

// markClosed marks task id's round as closed at *closed once its caller returns (zero: none closed; markRound).
func markClosed(ctx context.Context, s *Service, id string, closed *time.Time) {
	if !closed.IsZero() {
		s.markRound(ctx, id, *closed)
	}
}

// turnSignalKind: a signal that says how a turn ended, kept on its turn.
func turnSignalKind(g superviseSignal) bool {
	return !g.supervisorFollowUp() && !g.externalPRReview() && (g.Kind == supervisequeue.SigReview || g.Kind == sigIdle || g.Kind == supervisequeue.SigUnjudged || g.Kind == sigInterrupted)
}

// turnsOutdated settles receipts for dropped signals without recording TurnHandled: undealt turn stops are taken back,
// while signals already covered by a directive or handled sibling (Ledger.SignalNotice) and other kinds are marked told.
func (s *Service) turnsOutdated(ctx context.Context, moot []superviseSignal) {
	var told, back []superviseSignal
	for _, g := range moot {
		if isTurnScopedIdle(g) && !g.Handoff && g.Rewound.IsZero() {
			_, dealt := s.tasks.turns.SignalNotice(ctx, turnSaid(g), g.queuedCopy)
			if !dealt {
				back = append(back, g)
				continue
			}
		}
		told = append(told, g)
	}
	s.tasks.turns.SettleReceipts(ctx, turnReceipts(told), turnReceipts(back))
}

// turnAgain: task t's stretch of work since since ended with turn e, which was taken up before. It gets no second
// receipt, notice or report. A judgment it never got (the manager stopped between the receipt and the judgment) is
// made now. One it has is put back, without asking the model again, when a start was heard since (a stale working row
// that came after the turn's end): that start took the check off the todo and the review wait off the ledger, and no
// turn followed it. What the supervisor decided since the judgment stands. unstored: the ledger could not say that what
// follows is owed once more, so nothing was done: the end is looked at again.
func (s *Service) turnAgain(ctx context.Context, t Todo, e turns.TaskTurn, last proto.Session, text string, replyAt, since time.Time, worked bool) (unstored bool) {
	current, ok := s.todoNow(t.ID)
	if !ok || s.tasks.judging.Stopped() { // stopped for good: the next service takes it up
		return
	}
	progKind, progAt, _ := supervisionTimes(current.Supervision)
	if e.State != turns.Done {
		if progKind == upReportDone && progAt.After(e.At) && autoDoneSkip(current, since, worked) == "" {
			s.autoFinishTaskMode(ctx, current, since, worked, true, nil)
		} else if e.State != turns.Interrupted {
			clearSupervisionResumed(ctx, s, current.ID, since, nil)
		}
		return
	}
	if e.DeferredAction() != nil {
		s.resumeDeferredTaskAction(ctx, current, e)
		return
	}
	j := e.Judged
	if j == nil {
		judge := func(failures int) { s.autoFinishTaskMode(ctx, current, since, worked, failures == 0, nil) }
		// A judgment of this task is being made already: not a second one alongside it, and no wait on it here. It may
		// land for this turn; or not (its stretch moved on, the judge failed or ran out of time), and then the turn is
		// judged once it has ended, so it is never left unjudged (#13711).
		if s.tasks.judgments.After(t.ID, func() {
			cur, ok, _ := s.tasks.turns.Lookup(context.Background(), t.ID)
			if ok && (cur.Machine != e.Machine || cur.Session != e.Session || cur.Key != e.Key || cur.Judged != nil) {
				return // it landed (the turn has its one judgment), or another turn since (its own end judges it)
			}
			s.logf("task %s: the judgment being made did not land for turn %s: judged now", t.ID, clip(e.Key, 40))
			judge(cur.JudgeFailures)
		}) {
			s.logf("task %s: its agent's turn %s is being judged: judged after that if it does not land", t.ID, clip(e.Key, 40))
			return
		}
		judge(e.JudgeFailures)
		return
	}
	runCurrent := s.judgmentRunCurrent(ctx, t.ID, j.Run)
	if roundbind.ShouldRejudgeTurn(j.At, j.Skip, runCurrent, progKind, progAt) && autoDoneSkip(current, since, worked) == "" {
		s.tasks.turns.DiscardJudgment(ctx, t.ID, e.Work, false)
		s.autoFinishTaskMode(ctx, current, since, worked, true, nil)
		return
	}
	if !worked || !since.After(j.At) || j.Skip != "" || !runCurrent {
		return // no start since: the todo and the ledger are as the judgment left them
	}
	s.logf("task %s: its agent's turn %s was handled already: its judgment stands", t.ID, clip(e.Key, 40))
	s.advanceTaskReplyAt(ctx, current, last.MachineID, last.SessionID, text, replyAt) // its stage, as its reply left it
	if current, ok = s.todoNow(t.ID); !ok {
		return
	}
	c, err := j.RebuildCheck(), j.Cause()
	if v := current.Supervision; v != nil && slices.ContainsFunc(v.Reviews, func(r TaskReview) bool { return r.At.After(j.At) }) {
		// reviewed since: only the check goes back, the ledger is the supervisor's
		if err == nil {
			s.keepTaskCheck(ctx, current, since, c)
		}
		clearSupervisionResumed(ctx, s, current.ID, since, j.Run)
		return
	}
	return s.tasks.turns.Reapply(t.ID, func() bool {
		return s.applyTaskDone(ctx, current, since, worked, c, err)
	})
}

func (s *Service) judgmentRunCurrent(ctx context.Context, id string, expected *db.TodoRun) bool {
	if expected == nil {
		return true // A judgment saved before run tracking is still identified by its turn and work time.
	}
	current, err := s.readTodoRun(ctx, id)
	if err != nil {
		s.logf("task %s: read the judged run: %v", id, err)
		return false
	}
	return current != nil && *current == *expected
}

// roundLink is t's roundbind.RoundLink: its round opened at the latest of roundOpens and the round its last judgment
// closed (roundClosed; a ledger that cannot be read: now, so no end counts), or at a session's link, and starts on it
// where roundbind.RoundBases says (markRound).
func (s *Service) roundLink(ctx context.Context, t Todo) roundbind.RoundLink {
	closed, base := s.tasks.rounds.Of(ctx, s.store(), t.ID)
	judged, ok := s.tasks.turns.RoundClosed(ctx, t.ID, time.Time{})
	if !ok {
		judged = time.Now()
	}
	return roundbind.NewRoundLink(append(todobook.RoundOpens(t), &closed, &judged), func(c proto.Session) (bool, time.Time, bool) {
		for _, a := range t.Agents {
			if a.Active() && a.MachineID == c.MachineID && proto.SessionNamesID(c, a.SessionID) {
				return true, a.LinkedAt, a.Source == sourceSpawned
			}
		}
		return false, time.Time{}, false
	}, base)
}

// markRound is the one way where task id's round starts is recorded (roundbind.RoundBases.Mark): after a link of it is
// written (RoundBases.Linked), its round opens (a review, a wait, a reopening) or is closed by a judgment the ledger
// stored at closed (zero: none), and for a held child. Once stopped for good it reads and writes nothing: the starts
// are written whole, through the gate of task supervision's writes, on a context the stop ends (no node read after it).
func (s *Service) markRound(ctx context.Context, id string, closed time.Time) {
	ctx, leave, ok := s.tasks.judging.Track(ctx, "")
	if !ok {
		return
	}
	defer leave()
	s.tasks.rounds.Mark(ctx, s.tasks.judging.Gated(s.store()), id, closed, func() (time.Time, map[[2]string]time.Time, bool) {
		t, ok := s.todoNow(id) // read by Mark once no other Mark of it is going: the task as it is then
		judged, read := s.tasks.turns.RoundClosed(ctx, id, time.Time{})
		if !ok || !read || t.DoneAt != nil {
			return time.Time{}, nil, false
		}
		linked := map[[2]string]time.Time{}
		for _, a := range t.Agents {
			if a.Active() {
				linked[[2]string{a.MachineID, a.SessionID}] = a.LinkedAt
			}
		}
		return roundbind.RoundOpened(append(todobook.RoundOpens(t), &judged)), linked, true
	}, s.machineFresh, func(c proto.Session) (string, bool) {
		items, ok := s.lastTurnItems(ctx, c.MachineID, c.SessionID)
		return roundbind.RoundEnd(items), ok
	})
}

// proveStoppedAgents is proveStoppedRound's rows.
func (s *Service) proveStoppedAgents(ctx context.Context, t Todo, listed []proto.Session) []proto.Session {
	rows, _ := s.proveStoppedRound(ctx, t, listed)
	return rows
}

// proveStoppedRound settles the rows of task t its proofs prove (RoundProofs.SettledRows): those cached, and those of
// any other node-proven stopped, history-only, or archived row verified against its transcript (a native turn end on
// the current reachable connection, kept on record; an aborted read-only stopped child settles as non-representative
// once another link stands for the round). The proofs it settles them by come with them, for the one whose turn stands
// for the round (RoundProofs.Rank): a proof on record a reconnection drops later changes neither.
func (s *Service) proveStoppedRound(ctx context.Context, t Todo, listed []proto.Session) ([]proto.Session, roundbind.RoundProofs) {
	now := s.taskActivityNow()
	return roundbind.ProveStoppedRound(listed, s.tasks.turns.RoundProofs(t.ID, listed, s.roundLink(ctx, t), s.machineFresh), s.machineFresh, s.tasks.turns.ProofEpoch,
		func(c proto.Session, conn time.Time, gen uint64) bool {
			return s.tasks.turns.OpenCached(c, conn, gen, now)
		},
		s.roundPeerItems(ctx, t.ID),
		func(c proto.Session, conn time.Time, gen uint64) {
			s.tasks.turns.NoteOpen(c, conn, gen, s.taskActivityNow)
		}, s.tasks.turns.NoteProof,
		func() roundbind.RoundLink { s.markRound(ctx, t.ID, time.Time{}); return s.roundLink(ctx, t) },
		func(all []proto.Session, c proto.Session) bool { return s.taskAgentSettledIn(t, all, c) })
}

// watchTurn recovers unheard turns and pending judgments. Once the agents rest, it checks changed
// rows (once after restart), including peers of an interrupted representative. An unchanged revision
// allows replay from the ledger alone. Failed reads and judgments back off (taskapp.TurnRetryBackoff).
// Disconnected agents and usage-limit waits defer recovery. Recorded recipients are checked independently
// of a working peer or a failed read. Reads are serial per task and bounded by turnRecoverMost across tasks.
func (s *Service) watchTurn(ctx context.Context, t Todo, agents []proto.Session) {
	rawAgents, agentAt := agents, todoAgentAt(t)
	gone := taskapp.SupersededAgentsWith(len(t.Agents), agentAt, rawAgents, s.machineFresh, nil)
	agents = todobook.CurrentTaskAgents(rawAgents, gone)
	// A deferred, already-receipted turn can outlive its inventory row.
	// This is only a read address: recoverTurn must still verify the same closed turn.
	pending, missing := s.missingPendingTurnAgent(ctx, t, agents)
	if missing {
		agents = append(slices.Clone(agents), pending)
	}
	now, actNow := time.Now(), s.taskActivityNow()
	link := s.roundLink(ctx, t)
	proofs := s.tasks.turns.RoundProofs(t.ID, agents, link, s.machineFresh)
	// An unsupervised task has no resumed time or first-round flag; the watch still runs for it.
	var resumedAt *time.Time
	firstRound := false
	if sup := t.Supervision; sup != nil {
		resumedAt = sup.ResumedAt
		firstRound = !taskapp.ShouldMarkSupervisionResumed(sup.State, len(sup.Reviews), sup.Waits != nil)
	}
	r := turns.NewRound(t.ID, t.Supervision != nil, resumedAt, firstRound, s.born)
	var pendingPtr *proto.Session
	if missing {
		pendingPtr = &pending
	}
	w := s.tasks.turns.BeginWatch(ctx, r, len(t.Agents), agentAt, rawAgents, agents, gone, pendingPtr, proofs, now, actNow, turnRecoverMost,
		s.machineFresh,
		func(all []proto.Session, c proto.Session) bool { return s.taskAgentSettledIn(t, all, c) },
		func(probe []proto.Session, gone map[[2]string]bool) bool {
			return s.taskAgentsSettledCurrent(t, probe, gone)
		},
		func(c proto.Session) bool { return limitwait.LimitTakenUp(c, now) })
	if !w.Loaded() {
		return
	}
	if !flushWatchTurnSignals(ctx, s, t, w.StartUnknown(), w.Tell()) || !w.Admitted() {
		if w.Admitted() {
			s.tasks.turns.FinishWatch(t.ID)
		}
		return // one works, waits, is not listed, or the flush failed: its end comes later
	}
	agents, probe, candidates, gone := w.Agents(), w.Probe(), w.Candidates(), w.Gone()
	e, known, fallback := w.Turn(), w.Known(), w.Fallback()
	go func() {
		defer s.tasks.turns.FinishWatch(t.ID)
		recoveryCtx, releaseCtx := s.tasks.judging.Ctx(context.WithoutCancel(ctx)) // ended by the stop (stopTasks): no write after it
		defer releaseCtx()
		if known && e.JudgmentRetryDue(now) && s.taskAgentsSettledCurrent(t, probe, gone) {
			if i := slices.IndexFunc(probe, func(row proto.Session) bool { return e.Machine == row.MachineID && e.Session == row.SessionID }); i >= 0 {
				s.retryFailedTaskJudgment(recoveryCtx, t, e, probe[i])
			}
		}
		for i := 0; i < len(candidates); i++ {
			row := candidates[i]
			_, conn := s.tasks.turns.ProofEpoch(row.MachineID)
			current, currentKnown, skip := s.tasks.turns.CheckCandidate(t.ID, row, conn, s.taskActivityNow)
			if skip || !s.machineFresh(row.MachineID) {
				continue
			}
			looked := s.recoverTurn(recoveryCtx, t, row, agents...)
			if fallback && i == 0 && currentKnown && current.State == turns.Done && !current.Settled() && (current.Machine != row.MachineID || current.Session != row.SessionID) && (current.Owed() || s.tasks.turns.RoundProofs(t.ID, agents, s.roundLink(recoveryCtx, t), s.machineFresh).Aborted(row)) {
				// An aborted child stands for nothing: the agent whose turn the ledger has unjudged, or still owing, is looked at instead.
				if j := slices.IndexFunc(agents, func(c proto.Session) bool { return current.Machine == c.MachineID && current.Session == c.SessionID }); j >= 0 {
					candidates = append(candidates, agents[j])
				}
			}
			s.tasks.turns.FinishCandidate(t.ID, row, conn, looked, turnRetryBase, turnRetryMost)
		}
		s.recoverUnjudgedResumed(recoveryCtx, t, agents, gone, false, true) // a round with no resumed mark is left as it is
	}()
}

func flushWatchTurnSignals(ctx context.Context, s *Service, t Todo, startUnknown bool, tell *turns.TaskTurn) bool {
	if startUnknown {
		return s.retractStartUnknown(ctx, t.ID)
	}
	if tell != nil && t.Supervision.StateOf(t) == todobook.ReviewParked {
		s.turnsOutdated(ctx, []superviseSignal{{Todo: t.ID, Kind: tell.Signal.Kind, Key: tell.Signal.Key, Machine: tell.Signal.Machine, Session: tell.Signal.Session}})
	} else if tell != nil {
		s.replayTurnSignal(t.ID, *tell)
	}
	return true
}

func emitNativeInterruptedForTarget(ctx context.Context, s *Service, t Todo, target proto.Session, items []proto.Item) {
	name := target.MachineID
	if m, ok := s.device(ctx, name); ok {
		name = m.Name
	}
	s.emitNativeInterruptedTurn(ctx, t, target, name, items, true)
}

// roundPeerItems reads the last turn of an agent of task todo beside the one a round's end is settled for, but not
// of an idle one whose next read the sweep put off (recordTurnRetryLocked) and which is not due yet, as the sweep
// itself asks before it reads that agent again (candidateSkipLocked): it is left alone until then (#42817).
func (s *Service) roundPeerItems(ctx context.Context, todo string) func(proto.Session) ([]proto.Item, bool) {
	return func(c proto.Session) ([]proto.Item, bool) {
		if !taskapp.ProvenStoppedRow(c) && s.tasks.turns.PeerDeferred(todo, c) {
			return nil, false
		}
		return s.lastTurnItems(ctx, c.MachineID, c.SessionID)
	}
}

// recoverUnjudgedResumed re-runs settleTurn once per unjudged supervision.resumed_at round when every linked agent is
// reachable and settled or proven stopped, while respecting settleTurn outcomes, JudgeFailures backoff, deferredAction
// holds, and durable dedup across restarts. It never bypasses settleTurn to call autoFinishTask on open/interrupted turns.
// putBack: a judgment from before a start that opened no turn is put back (turnAgain) if the manager that heard it ended.
func (s *Service) recoverUnjudgedResumed(ctx context.Context, t Todo, curRaw []proto.Session, gone map[[2]string]bool, forAccept, putBack bool) {
	cur, ok := s.todoNow(t.ID)
	if !ok || cur.DoneAt != nil || cur.Cancelled() || cur.Supervision == nil || s.tasks.judging.Stopped() ||
		cur.Supervision.AutoReview != nil && cur.Supervision.AutoReview.State == todobook.AutoRunning || s.tasks.starts.TaskStartOnWay(cur.ID) {
		return
	}
	// No review-state gate: a watch wake can enter pending_review while retaining resumed_at; downstream checks stay fail-closed.
	r := turns.NewRound(cur.ID, true, cur.Supervision.ResumedAt,
		!taskapp.ShouldMarkSupervisionResumed(cur.Supervision.State, len(cur.Supervision.Reviews), cur.Supervision.Waits != nil),
		s.born)
	resumedAt, pre, preWork := s.tasks.turns.ResumedPrecheck(ctx, r, forAccept)
	if pre == roundbind.ResumedPrecheckClearAlreadyJudged {
		clearSupervisionResumed(ctx, s, cur.ID, preWork, nil)
	}
	if pre != roundbind.ResumedPrecheckProceed || slices.ContainsFunc(curRaw, func(c proto.Session) bool { return !s.machineFresh(c.MachineID) }) {
		return
	}
	agents, proofs := s.proveStoppedRound(ctx, cur, curRaw)
	now := time.Now()
	target, ok := proofs.RecoverySession(agents)
	if !ok || !s.taskAgentsSettledCurrent(cur, agents, gone) || slices.ContainsFunc(agents, func(c proto.Session) bool { return sessionBlocksResumed(ctx, s, c, now) }) {
		return
	}
	gen, conn := s.tasks.turns.ProofEpoch(target.MachineID)
	if !s.tasks.turns.ResumedProbeDue(cur.ID, resumedAt, target, conn, gen, forAccept) {
		return
	}
	items, read := s.lastTurnItems(ctx, target.MachineID, target.SessionID)
	if s.tasks.judging.Stopped() {
		return // stopped for good while the transcript was read: the next service recovers the round (stopTasks)
	} else if !read {
		s.tasks.turns.Retry(cur.ID, target, conn, turnRetryBase, turnRetryMost)
		return
	}
	end, closed := turnEndForSession(target, items)
	checkCovers, checkAt := checkCoversTodo(cur, &resumedAt)
	e, known, _ := s.tasks.turns.Lookup(ctx, cur.ID)
	progKind, progAt, _ := supervisionTimes(cur.Supervision)
	checkWork, matches, checkCovered := maxTime(maxTime(taskWorkingSince(s, cur.ID), resumedAt), checkAt), known && e.Of(target, end), checkCovers && (!closed || !end.At.After(checkAt)) && s.taskWorkCurrent(cur.ID, checkAt)
	if forAccept && (len(agents) > 1 && (matches || checkCovered) && roundbind.RecoveredPeersBlockClear(agents, target, resumedAt, checkCovers, checkAt, s.roundLink(ctx, cur), func(peer proto.Session) ([]proto.Item, bool, string, time.Time, bool, bool, bool) {
		return readResumedTurn(ctx, s, peer)
	}) || matches && !checkCovered && s.resumedRoundStop(ctx, cur, resumedAt).Refuses()) {
		return
	}
	settleSID := roundbind.LinkedSessionID(target, len(cur.Agents), todoActiveAgentAt(cur))
	markLooked := func() {
		s.tasks.turns.SaveResumed(cur.ID, resumedAt, target, conn, gen)
	}
	unstored := false // the round's judgment is not put back yet: looked at again, later each time
	markRec := func() {
		if !unstored {
			s.tasks.turns.MarkRecovered(ctx, cur.ID, resumedAt)
		}
	}
	resumeOrSeen := func(todo Todo, turn turns.TaskTurn) {
		roundbind.ResumeOrSupersede(roundbind.TurnPredatesRound(end.At, todobook.RoundOpens(todo, turn.Work)...), func() bool {
			return s.tasks.turns.SeeTurn(ctx, todo.ID, target, end, &turn)
		}, markLooked, func() { s.resumeTurn(ctx, todo, turn) })
	}
	if proofs.HandleCoveredPeer(target, end.Key, closed, closed && taskapp.TurnEndInterrupted(items), forAccept, func() { s.tasks.turns.NoteProof(target, conn, gen, true, roundbind.RoundEnd(items)) }, markLooked, markRec) {
		return
	}
	// An abort that the round's start already read closed the round before (#43445). A settlement would tell that
	// abort again, also in place of a peer's within the round: EarlierTurnYields swaps only a clean end for it. One the
	// ledger took up may still owe its telling and goes on below; one it only keeps as seen (Before) owes nothing.
	staleAbort := false
	if closed && taskapp.TurnEndInterrupted(items) && (!matches || e.State == turns.Before) {
		_, start := closedTurnBasis(ctx, s, cur, target, end)
		staleAbort = turns.SkipRecoveredEnd(true, start)
	}
	// The resumed recovery keeps the original peer-priority, acceptance cleanup, matched-notice and settlement
	// dispatch below; no early return here. Only recoverTurn skips a non-matching candidate.
	if peer, yields := roundbind.EarlierEndYields(agents, &proofs, target, roundbind.RoundEnd(items), closed && matches && e.At.Before(resumedAt), s.tasks.turns.ProofEpoch, s.tasks.turns.NoteProof, s.roundPeerItems(ctx, t.ID)); closed && yields {
		// A turn from before the round does not end it beside an agent interrupted within it (#42817): the settlement
		// takes that interruption up and tells it, once, and the round stays open.
		if (known && e.State == turns.Interrupted && e.Machine == peer.MachineID && proto.SessionNamesID(peer, e.Session)) || staleAbort || s.settleTurn(ctx, target.MachineID, settleSID, cur.ID) != settleLater {
			markLooked()
		} else {
			s.tasks.turns.Retry(cur.ID, target, conn, turnRetryBase, turnRetryMost)
		}
		return
	}
	roundbind.DispatchRecoveredTurn(forAccept, closed, taskapp.TaskTurnAwaitingAnswer(items), closed && taskapp.TurnEndInterrupted(items), taskapp.ProvenStoppedRow(target) || staleAbort,
		matches, matches && e.State == turns.Interrupted, matches && e.Silent == "" && !e.Receipt && e.Signal == nil, checkCovered, items,
		func() { finishStoppedResumedAccept(ctx, s, cur, resumedAt, checkWork, progKind, progAt, checkCovers) }, markLooked, markRec,
		func() { emitNativeInterruptedForTarget(ctx, s, cur, target, items) }, func() { _ = s.settleTurn(ctx, target.MachineID, settleSID, cur.ID) },
		func() {
			workAt, jSkip, runCur := maxTime(e.Work, resumedAt), "", false
			if e.Judged != nil {
				jSkip, runCur = e.Judged.Skip, s.judgmentRunCurrent(ctx, cur.ID, e.Judged.Run)
			}
			roundbind.HandleMatchedRecoveredTurn(e.State == turns.Done, e.State == turns.Interrupted, e.DeferredAction() != nil, e.JudgeFailures > 0, e.Judged != nil, e.JudgedAt(), jSkip, runCur, e.At, progKind, progAt, autoDoneSkip(cur, workAt, true) == "",
				markLooked, markRec, func() {
					if heard, settling := s.turnStartHeard(cur.ID); e.Judged != nil && !forAccept {
						unstored = settling || heard && !taskWorkAt(s, cur.ID).Before(resumedAt) // this manager puts it back at the turn's end (settleTurn)
					}
					if e.Judged != nil && putBack && !unstored {
						workAt = maxTime(workAt, taskWorkAt(s, cur.ID))
						if e.Judged.Work.Before(resumedAt) { // else it is back already
							_, answer := turnread.Exchange(items)
							answer = s.taskAnswer(ctx, target.MachineID, target.SessionID, items, answer)
							unstored = s.turnAgain(ctx, cur, e, target, answer, cmp.Or(turnread.ReplyItem(items).TS, target.SaidAt()), workAt, true)
						}
					}
					if unstored {
						s.tasks.turns.Retry(cur.ID, target, conn, turnRetryBase, turnRetryMost)
						return
					}
					clearSupervisionResumed(ctx, s, cur.ID, workAt, nil)
				}, func() { s.autoFinishTaskMode(ctx, cur, workAt, true, true, nil) },
				func() { s.tasks.turns.DiscardJudgment(ctx, cur.ID, e.Work, false); e.Judged = nil }, func() { resumeOrSeen(cur, e) })
		},
		func() int {
			if res := s.settleTurn(ctx, target.MachineID, settleSID, cur.ID); res != settleLater || !forAccept || len(activeUnsupersededAgents(cur, todobook.SupersededAgents(cur, curRaw))) <= len(agents) {
				return int(res)
			}
			_, _ = s.tasks.turns.Take(ctx, cur.ID, cur.ReopenedAt, target, items, end, true, maxTime(checkWork, end.At), turns.Done, "", "",
				func(e turns.TurnClose, st string) { s.projectReviewTurn(ctx, cur, target, e, st) })
			return roundbind.RecoveredSettleTaken
		}, func() { clearSupervisionResumed(ctx, s, cur.ID, maxTime(resumedAt, checkAt), nil) },
		func() { s.tasks.turns.Retry(cur.ID, target, conn, turnRetryBase, turnRetryMost) },
		func() {
			after, _ := s.todoNow(cur.ID)
			e, known, _ := s.tasks.turns.Lookup(ctx, cur.ID)
			roundbind.HandleRecoveredSettleTaken(sameResumedTodo(s, cur.ID, resumedAt), known && e.Of(target, end) && e.State == turns.Done && e.Judged == nil && e.JudgeFailures == 0 && e.DeferredAction() == nil && !s.tasks.judging.Has(cur.ID), forAccept,
				func() { resumeOrSeen(after, e) }, func() { finishStoppedResumedAccept(ctx, s, after, resumedAt, checkWork, progKind, progAt, checkCovers) })
		})
}
func sameResumedTodo(s *Service, id string, resumedAt time.Time) bool {
	c, ok := s.todoNow(id)
	return ok && c.DoneAt == nil && c.Supervision != nil && c.Supervision.ResumedAt != nil && c.Supervision.ResumedAt.Equal(resumedAt)
}
func finishStoppedResumedAccept(ctx context.Context, s *Service, cur Todo, resumedAt, checkWork time.Time, progKind string, progAt time.Time, checkCovers bool) {
	roundbind.FinishStoppedResumed(resumedAt, progKind, progAt, autoDoneSkip(cur, checkWork, true) == "", checkCovers, func() bool { return s.tasks.judging.Has(cur.ID) }, func() bool { return sameResumedTodo(s, cur.ID, resumedAt) }, func() bool {
		e, ok, _ := s.tasks.turns.Lookup(ctx, cur.ID)
		_, unconf := s.tasks.turns.Unconfirmed(ctx, cur.ID)
		return !unconf && (!ok || e.JudgeFailures == 0 && e.DeferredAction() == nil) && s.taskWorkCurrent(cur.ID, checkWork)
	}, func() { s.autoFinishTaskMode(ctx, cur, checkWork, true, true, nil) }, func() { clearSupervisionResumed(ctx, s, cur.ID, checkWork, nil) })
}
func checkCoversTodo(t Todo, resumedAt *time.Time) (bool, time.Time) {
	if t.Check == nil {
		return false, time.Time{}
	}
	if resumedAt == nil && t.Supervision != nil {
		resumedAt = t.Supervision.ResumedAt
	}
	// Allow zero d.At (legacy delivery rows without a merge timestamp) so a pre-merge not_done cannot deadlock accept.
	return roundbind.CheckCoversAt(resumedAt, true, t.Check.Verdict, t.Check.At, t.Check.WorkSince, t.Delivery != nil && t.Delivery.State == stages.DeliveryMerged && (t.Delivery.At.IsZero() || t.Check.At.Before(t.Delivery.At)))
}
func deferUnconfirmedListStart(ctx context.Context, s *Service, t Todo, mid, sid string, row turns.StartRow, shouldCheck bool) bool {
	deferAt, cur, ok := time.Now(), Todo{}, false
	return roundbind.DeferUnconfirmedListStart(row.FromList, t.Supervision != nil, func() bool { h, _ := s.turnStartHeard(t.ID); return h }, func() (bool, bool, bool, bool, string, string, time.Time) {
		e, known, _ := s.tasks.turns.Lookup(ctx, t.ID)
		_, progAt, lastRev := supervisionTimes(t.Supervision)
		return known, e.Machine == mid && e.Session == sid, e.State != turns.Before && e.Judged != nil,
			roundbind.PromptSentAfterSettled(s.lastProgressAt(s.canonical(mid), sid), e.At, e.JudgedAt(), lastRev, progAt), e.Key, e.State, e.At
	}, shouldCheck, row.At, deferAt, func(k string) { s.tasks.turns.RecordUnconfirmed(ctx, t.ID, k) }, &s.tasks.recover, &s.tasks.judging, ctx,
		func(pctx context.Context) ([]proto.Item, bool) { return s.lastTurnItems(pctx, mid, sid) }, func(fn func()) { roundbind.RunLocked(&s.tasks.completionMu, fn) },
		func(pctx context.Context) (bool, bool, bool, string, string, time.Time) {
			cur, ok = s.taskOf(pctx, mid, sid)
			_, still := s.tasks.turns.Unconfirmed(pctx, t.ID)
			e, known, _ := s.tasks.turns.Lookup(pctx, t.ID)
			return ok && cur.ID == t.ID && still, known, e.Machine == mid && e.Session == sid, e.Key, e.State, e.At
		}, func(pctx context.Context, tailKey string) { s.tasks.turns.RecordUnconfirmed(pctx, t.ID, tailKey) },
		func() (bool, bool, string, time.Time) {
			heard, _ := s.turnStartHeard(t.ID)
			_, endedAt, _, hasTimer := s.tasks.settle.Lookup(SessionRef{MachineID: s.canonical(mid), SessionID: sid})
			k, at, _ := supervisionTimes(cur.Supervision)
			return heard || s.tasks.turns.StartBeforeTaken(t.ID, mid, sid, row), hasTimer && !endedAt.Before(deferAt), k, at
		}, func() { s.tasks.settle.CancelBefore(SessionRef{MachineID: s.canonical(mid), SessionID: sid}, deferAt) }, func(pctx context.Context) { s.clearDoneProgress(pctx, cur.ID) }, func(pctx context.Context) {
			s.taskWorks(codereview.WithTurnStartSource(pctx, mid, sid), cur, row.NativeLoop || row.GoalTurn, false, time.Time{})
		})
}
func sessionBlocksResumed(ctx context.Context, s *Service, c proto.Session, now time.Time) bool {
	return taskapp.SessionBlocksResumedRecovery(c, logicalrow.HasPendingInput(&c) || s.queuedFor(c.SessionID) > 0, limitwait.LimitTakenUp(c, now), models.TransientRateLimited(c), s.endHeld(ctx, c.MachineID, c.SessionID))
}
func readUnconfirmedTurn(ctx context.Context, s *Service, id string, c proto.Session) (string, bool, bool, bool, bool, bool, bool, []proto.Item) {
	_, items, err := fetchLastTurns(ctx, s, c.MachineID, c.SessionID, 1)
	if err != nil {
		return "", false, false, false, false, false, sessionNotFound(err), nil
	}
	end, closed := turnEndForSession(c, items)
	e, known, _ := s.tasks.turns.Lookup(ctx, id)
	return end.Key, closed, taskapp.TaskTurnAwaitingAnswer(items), known && e.State != turns.Before && (e.Of(c, end) || e.SameUnnamed(c, items, end)), taskapp.TurnEndInterrupted(items) && taskapp.IsLateNativeAbortAfterTurnEnd(items), true, false, items
}
func todoActiveAgentAt(t Todo) func(int) (string, string, bool) {
	return func(i int) (string, string, bool) {
		return t.Agents[i].MachineID, t.Agents[i].SessionID, t.Agents[i].Active()
	}
}
func confirmUnconfirmedIdle(ctx context.Context, s *Service, tp *Todo, suppressedKey string, allowReconcile bool) bool {
	t := *tp
	raw, reached := s.taskAgentsReached(ctx, t)
	gone, now := todobook.SupersededAgents(t, raw), time.Now()
	active, listed := activeUnsupersededAgents(t, gone), s.proveStoppedAgents(ctx, t, todobook.CurrentTaskAgents(raw, gone))
	unlisted := roundbind.UnlistedIndices(len(active), func(i int) (string, string) { return active[i].MachineID, active[i].SessionID }, listed)
	return roundbind.ConfirmUnconfirmedIdleTracked(suppressedKey, reached, len(active), s.tasks.judging.Has(t.ID), &s.tasks.recover, &s.tasks.judging, ctx,
		listed, func(c proto.Session) bool { return sessionBlocksResumed(ctx, s, c, now) },
		func(c proto.Session) (string, bool, bool, bool, bool, bool, bool, []proto.Item) {
			return readUnconfirmedTurn(ctx, s, t.ID, c)
		},
		func(gctx context.Context, c proto.Session) {
			_ = s.settleTurn(gctx, c.MachineID, roundbind.LinkedSessionID(c, len(t.Agents), todoActiveAgentAt(t)), t.ID)
		},
		func() (bool, func(context.Context)) {
			var chosen func(context.Context)
			return roundbind.PickUnlistedResumed(len(unlisted), s.tasks.judging.Stopped, func(i int) (bool, bool, bool, time.Time, bool, bool, []proto.Item, bool, bool, bool, bool, func()) {
				return inspectUnlistedAgent(ctx, s, t, active[unlisted[i]], func(row proto.Session, items []proto.Item, end turns.TurnClose, e turns.TaskTurn, match bool) {
					chosen = func(gctx context.Context) {
						judgeUnlistedTurn(gctx, s, t, row, items, end, e, match, taskWorkingSince(s, t.ID), true)
					}
				})
			}, &chosen)
		}, func(c proto.Session) {
			roundbind.PromoteUnconfirmedLinkedStart(allowReconcile, s.tasks.judging.Stopped(), &s.tasks.completionMu, suppressedKey, c, s.canonical,
				func() (Todo, bool) { cur, ok := s.todoNow(t.ID); return cur, ok && cur.DoneAt == nil }, func(cur Todo) int { return len(cur.Agents) }, todoActiveAgentAt,
				func() (string, bool) { return s.tasks.turns.Unconfirmed(ctx, t.ID) },
				func(cur Todo, mid, sid string) {
					s.taskWorks(codereview.WithTurnStartSource(ctx, mid, sid), cur, false, false, time.Time{})
				}, tp)
		}, func() { s.tasks.turns.ClearUnconfirmed(ctx, t.ID, "") })
}
func resumedSendAndTimerState(s *Service, t Todo) (extra []time.Time, timer bool) {
	extra = s.tasks.replyWaits.PendingTimes(t.ID)
	roundbind.RunLocked(&s.tasks.mu, func() {
		for _, a := range activeUnsupersededAgents(t, nil) {
			canon := s.canonical(a.MachineID)
			_, _, _, has := s.tasks.settle.Lookup(SessionRef{MachineID: canon, SessionID: a.SessionID})
			timer = timer || has
			if o := s.tasks.sendsOut[[2]string{canon, a.SessionID}]; o != nil {
				for _, n := range o.notes {
					extra = append(extra, n.at)
				}
			}
		}
	})
	return
}
func readResumedTurn(ctx context.Context, s *Service, c proto.Session) ([]proto.Item, bool, string, time.Time, bool, bool, bool) {
	items, ok := s.lastTurnItems(ctx, c.MachineID, c.SessionID)
	if !ok {
		return nil, false, "", time.Time{}, false, false, false
	}
	end, closed := turnEndForSession(c, items)
	return items, true, end.Key, end.At, closed, taskapp.TaskTurnAwaitingAnswer(items), closed && taskapp.TurnEndInterrupted(items)
}
func resumedNoNewWork(ctx context.Context, s *Service, t Todo) (func() bool, bool) {
	if cur, ok := s.todoNow(t.ID); ok {
		t = cur
	}
	if t.Supervision == nil || t.DoneAt != nil || t.Cancelled() || t.Supervision.ResumedAt == nil {
		return nil, true
	}
	at, active, mark := *t.Supervision.ResumedAt, activeUnsupersededAgents(t, nil), s.archiveMark()
	e, known, _ := s.tasks.turns.Lookup(ctx, t.ID)
	_, unconf := s.tasks.turns.Unconfirmed(ctx, t.ID)
	heard, settling := s.turnStartHeard(t.ID)
	extra, hasTimer := resumedSendAndTimerState(s, t)
	_, _, lastRev := supervisionTimes(t.Supervision)
	roundClosedAt, _ := s.tasks.turns.RoundClosed(ctx, t.ID, time.Time{})
	checkCovers, checkAt := checkCoversTodo(t, &at)
	return roundbind.ReviewNoNewWork(ctx, at, t.ReopenedAt, roundClosedAt, len(t.Supervision.Reviews), func(i int) (time.Time, bool, bool) {
		r, recBy := t.Supervision.Reviews[i], ""
		if r.Evidence != nil {
			recBy = r.Evidence.RecordedBy
		}
		return r.At, roundbind.IsSupervisorReviewBoundary(r.By, r.Verdict, r.WhyOwner, r.WaitingOn, r.OutwardPreviousState, r.Note, recBy, r.Automatic != nil, r.AgentWait != nil, r.Handoff != nil), r.Verdict == todobook.ReviewRework
	}, t.Supervision.FollowedUpAt, lastRev, extra, checkCovers && s.taskWorkCurrent(t.ID, checkAt), checkAt,
		s.taskStartInFlight(t.ID) || settling || heard || hasTimer || unconf || t.Supervision.AutoReview != nil && t.Supervision.AutoReview.State == todobook.AutoRunning,
		known, e.State == turns.Before, e.State == turns.Done, e.Judged != nil && e.Judged.Err == "" && e.Judged.Skip == "" && e.JudgeFailures == 0 && e.DeferredAction() == nil,
		e.Machine, e.Session, e.Key, e.Work, e.At, e.JudgedAt(), e.JudgeFailures, e.DeferredAction() != nil,
		len(active), func(i int) (string, string, time.Time) {
			return active[i].MachineID, active[i].SessionID, active[i].LinkedAt
		},
		s.sessionsMutedWithCompleteness, s.readNodeSession, s.machineFresh, s.tasks.turns.ProofEpoch, s.queuedFor,
		func(c proto.Session) bool {
			return limitwait.LimitTakenUp(c, time.Now()) || models.TransientRateLimited(c) || s.endHeld(ctx, c.MachineID, c.SessionID)
		},
		func(c proto.Session) bool {
			return limitwait.LimitTakenUp(c, time.Now()) || models.TransientRateLimited(c)
		},
		func(all []proto.Session, c proto.Session) bool { return s.taskAgentSettledIn(t, all, c) },
		func(c proto.Session) ([]proto.Item, bool, string, time.Time, bool, bool, bool, bool) {
			items, ok, key, endAt, closed, awaiting, interrupted := readResumedTurn(ctx, s, c)
			return items, ok, key, endAt, closed, awaiting, interrupted, ok && e.SameUnnamed(c, items, turns.TurnClose{Key: key, At: endAt})
		}, s.lastTurnItems, func(read func(context.Context, string, string) ([]proto.Item, bool)) bool {
			return resumedRoundStopRead(ctx, s, t, at, read).Refuses()
		}, s.roundLink(ctx, t), func() bool { return resumedReviewStillCurrent(s, t.ID, at, active, mark, true) })
}
func reconcileStoppedResumedForAccept(ctx context.Context, s *Service, t Todo, readOnlyFallback bool) Todo {
	s.tasks.turns.RunStoppedRecovery(t.ID, func() {
		if readOnlyFallback {
			if raw, ok := s.taskAgentsReached(ctx, t); ok {
				s.recoverUnjudgedResumed(ctx, t, todobook.CurrentTaskAgents(raw, todobook.SupersededAgents(t, raw)), todobook.SupersededAgents(t, raw), false, false)
			}
			return
		}
		resumedAt := *t.Supervision.ResumedAt
		progKind, progAt, lastRev := supervisionTimes(t.Supervision)
		extra, timer := resumedSendAndTimerState(s, t)
		e, known, _ := s.tasks.turns.Lookup(ctx, t.ID)
		heard, settling := s.turnStartHeard(t.ID)
		checkCovers, checkAt := checkCoversTodo(t, &resumedAt)
		var listed []proto.Session
		var active []TodoAgent
		var unlisted []int
		var gone map[[2]string]bool
		checkWork := maxTime(maxTime(taskWorkingSince(s, t.ID), resumedAt), checkAt)
		roundbind.ReconcileStoppedResumed(resumedAt, progKind, progAt, known, e.State == turns.Done, e.State == turns.Interrupted, e.At, heard, settling, timer,
			slices.ContainsFunc(t.Agents, func(a TodoAgent) bool { return a.Active() && s.queuedFor(a.SessionID) > 0 }), s.tasks.starts.TaskStartOnWay(t.ID), checkCovers, checkAt, t.Supervision.FollowedUpAt, lastRev, extra,
			func() (bool, bool, bool) {
				raw, ok := s.taskAgentsReached(ctx, t)
				gone = todobook.SupersededAgents(t, raw)
				listed, active = todobook.CurrentTaskAgents(raw, gone), activeUnsupersededAgents(t, gone)
				unlisted = roundbind.UnlistedIndices(len(active), func(i int) (string, string) { return active[i].MachineID, active[i].SessionID }, listed)
				return len(active) > 0, ok, len(unlisted) > 0
			}, func() {
				if !s.resumedRoundStop(ctx, t, resumedAt).Refuses() {
					finishStoppedResumedAccept(ctx, s, t, resumedAt, checkWork, progKind, progAt, checkCovers)
				}
			}, func() {
				roundbind.ReconcileResumedWithUnlisted(len(listed) > 0, len(unlisted), checkCovers, checkAt, s.taskWorkCurrent(t.ID, checkAt), s.tasks.judging.Stopped, func(i int) (bool, bool, bool, time.Time, bool, bool, []proto.Item, bool, bool, bool, bool, func()) {
					return inspectUnlistedAgent(ctx, s, t, active[unlisted[i]], func(row proto.Session, items []proto.Item, end turns.TurnClose, e turns.TaskTurn, match bool) {
						judgeUnlistedTurn(ctx, s, t, row, items, end, e, match, checkWork, false)
					})
				}, func() bool {
					agents, _ := s.proveStoppedRound(ctx, t, listed)
					now := time.Now()
					return roundbind.AllListedSessionsSettled(agents, func(c proto.Session) bool {
						return s.machineFresh(c.MachineID) && !sessionBlocksResumed(ctx, s, c, now) && s.taskAgentSettledIn(t, agents, c)
					}, func(c proto.Session) ([]proto.Item, bool) { return s.lastTurnItems(ctx, c.MachineID, c.SessionID) }, taskapp.TaskTurnAwaitingAnswer)
				}, func() {
					s.recoverUnjudgedResumed(ctx, t, listed, roundbind.MarkAllGone(gone, len(unlisted), func(i int) [2]string { return [2]string{active[unlisted[i]].MachineID, active[unlisted[i]].SessionID} }), true, false)
				},
					func() { finishStoppedResumedAccept(ctx, s, t, resumedAt, checkWork, progKind, progAt, checkCovers) })
			})
	})
	cur, _ := s.todoNow(t.ID)
	return cur
}
func inspectUnlistedAgent(ctx context.Context, s *Service, t Todo, a TodoAgent, onJudge func(proto.Session, []proto.Item, turns.TurnClose, turns.TaskTurn, bool)) (bool, bool, bool, time.Time, bool, bool, []proto.Item, bool, bool, bool, bool, func()) {
	row := roundbind.UnlistedRow(a.MachineID, a.SessionID, a.Agent)
	_, items, err := fetchLastTurns(ctx, s, row.MachineID, row.SessionID, 1)
	if err != nil {
		return false, sessionNotFound(err), false, time.Time{}, false, false, nil, false, false, false, false, nil
	}
	end, closed := turnEndForSession(row, items)
	e, known, _ := s.tasks.turns.Lookup(ctx, t.ID)
	match := closed && known && e.Of(row, end)
	blocked := match && (e.JudgeFailures > 0 || e.DeferredAction() != nil || e.Judged != nil && !s.judgmentRunCurrent(ctx, t.ID, e.Judged.Run))
	return true, false, closed, end.At, taskapp.TaskTurnAwaitingAnswer(items), closed && taskapp.TurnEndInterrupted(items), items, match, match && e.State == turns.Done, match && e.Judged != nil, blocked, func() { onJudge(row, items, end, e, match) }
}
func judgeUnlistedTurn(ctx context.Context, s *Service, t Todo, row proto.Session, items []proto.Item, end turns.TurnClose, e turns.TaskTurn, match bool, workAt time.Time, clearUnconf bool) {
	roundbind.JudgeUnlisted(match, clearUnconf, func() {
		e, _ = s.tasks.turns.Take(ctx, t.ID, t.ReopenedAt, row, items, end, true, maxTime(workAt, end.At), turns.Done, "", "",
			func(e turns.TurnClose, st string) { s.projectReviewTurn(ctx, t, row, e, st) })
	}, func() { s.resumeTurn(ctx, t, e) }, func() bool {
		now, ok, _ := s.tasks.turns.Lookup(ctx, t.ID)
		return ok && now.Key == e.Key && now.Judged != nil
	}, func() { s.tasks.turns.ClearUnconfirmed(ctx, t.ID, "") })
}
func (s *Service) restoreUnlistedPendingAgents(ctx context.Context, t Todo, cur []proto.Session, gone map[[2]string]bool) []proto.Session {
	e, ok, _ := s.tasks.turns.Lookup(ctx, t.ID)
	if !ok || e.State != turns.Done || e.Key == "" || e.Judged != nil && !e.Owed() && (e.DeferredAction() == nil || e.Settled()) || autoDoneSkip(t, e.Work, true, e) != "" {
		return cur
	}
	checkCovers, checkAt := checkCoversTodo(t, nil)
	active := activeUnsupersededAgents(t, gone)
	return roundbind.RestoreUnlistedPending(cur, len(active), func(i int) (string, string, string, time.Time, bool) {
		return active[i].MachineID, active[i].SessionID, active[i].Agent, active[i].LinkedAt, s.queuedFor(active[i].SessionID) > 0
	}, e.Machine, e.Session, e.At, e.Seen, e.Rev, checkCovers, checkAt, func(m, sid string) ([]proto.Item, bool) { return s.lastTurnItems(ctx, m, sid) }, func(c proto.Session, items []proto.Item) bool {
		end, closed := turnEndOf(items)
		return closed && !taskapp.TaskTurnAwaitingAnswer(items) && !transcript.HasOpenTurn(items) && e.Of(c, end)
	}, func(c proto.Session, items []proto.Item) (bool, time.Time, bool, bool) {
		end, closed := turnEndForSession(c, items)
		return closed, end.At, taskapp.TaskTurnAwaitingAnswer(items), closed && taskapp.TurnEndInterrupted(items)
	})
}

// tellJudged does what follows task t's judgment (superviseJudged), which a judgment on the ledger was saved as owing.
// followed false: some of it could not be saved, and is still owed.
// followJudgment does what follows the judgment kept for task t's turn e, which was not done when it was saved: the
// manager that wrote it stopped in between, or the task's state could not be saved. The judge is not asked again.
// Whatever overtook the judgment meanwhile only ends what is owed (judgmentOvertaken). looked false: whether the
// task's agents are at rest is not known now, or it did not work out this time either.
func (s *Service) followJudgment(ctx context.Context, t Todo, e turns.TaskTurn) (looked bool) {
	current, overtaken, err := s.judgmentOvertaken(ctx, t.ID, e)
	if err == nil && !overtaken {
		// The nodes are asked outside the completion lock, which then keeps a new start out until the signal is registered.
		if !s.taskCompletionCurrent(ctx, current, e.JudgedWork()) {
			return false
		}
		s.tasks.completionMu.Lock()
		defer s.tasks.completionMu.Unlock()
		current, overtaken, err = s.judgmentOvertaken(ctx, t.ID, e)
	}
	if err != nil || s.tasks.judging.Stopped() {
		return false // stopped for good while the nodes were asked: the next service goes on with it
	}
	if !overtaken {
		check, judged := e.Judged.RebuildCheck(), e.Judged.Cause()
		if !s.tasks.turns.Follow(t.ID, func() bool { return s.superviseJudged(ctx, current, e.JudgedWork(), check, judged) }) {
			return false
		}
	}
	return s.tasks.turns.JudgmentFollowed(ctx, t.ID, e.Judged.At)
}

// judgmentOvertaken: nothing follows any more from the judgment of task id's turn e (roundbind.VerdictOvertaken).
func (s *Service) judgmentOvertaken(ctx context.Context, id string, e turns.TaskTurn) (t Todo, overtaken bool, err error) {
	t, _ = s.todoNow(id)
	now, _, read := s.tasks.turns.Lookup(ctx, id)
	if !read || now.Owed() && now.Judged.At.Equal(e.Judged.At) && !now.JudgedWork().Equal(e.JudgedWork()) {
		return t, false, errors.New("the turn ledger cannot be read, or moved on (turnAgain)")
	}
	run := e.Judged.Run
	if run != nil { // one saved before run tracking is still identified by its turn and work time
		run, err = s.readTodoRun(ctx, id)
	}
	newer := []time.Time{}
	if c := t.Check; c != nil && !(c.Verdict == e.Judged.Check.Verdict && c.WorkSince.Equal(e.JudgedWork())) { // not this very judgment, put back (turnAgain)
		newer = append(newer, c.At)
	}
	if t.Supervision != nil {
		for _, r := range t.Supervision.Reviews {
			newer = append(newer, r.At)
		}
	}
	return t, roundbind.VerdictOvertaken(e.Judged.At, t.Supervision != nil && autoDoneSkip(t, e.JudgedWork(), true, e) == "", s.taskWorkCurrent(id, e.JudgedWork()),
		now.Owed() && now.Judged.At.Equal(e.Judged.At), e.Judged.Run, run, newer...), err
}

// judgmentFollowed keeps on the ledger that what follows todo's judgment is done: the one made at at (zero: the one there).
func (s *Service) missingPendingTurnAgent(ctx context.Context, t Todo, agents []proto.Session) (proto.Session, bool) {
	e, ok, _ := s.tasks.turns.Lookup(ctx, t.ID)
	eligible := ok && e.State == turns.Done && e.Key != "" && (e.Judged == nil || e.Owed() || e.DeferredAction() != nil && !e.Settled()) && autoDoneSkip(t, e.Work, true, e) == ""
	return roundbind.MissingPendingTurnAgent(eligible, e.Machine, e.Session, e.Rev, e.At, e.Seen, agents, len(t.Agents), todoAgentAt(t))
}

// recoverTurn reads the transcript of supervised task t's selected agent and takes up a closed turn the ledger does not
// have, through settleTurn: the end's own checks first, then the start nobody heard, then the receipt, the judgment
// and the signal. A turn the ledger has but that is not judged yet is judged (resumeTurn); one it has with no name
// gets its name (sameUnnamed). looked: the row needs no second look while it stays as it is; false has the sweep try
// again, later each time (the node did not answer, the task's agents did not all stop, the judgment did not land).
func (s *Service) recoverTurn(ctx context.Context, t Todo, last proto.Session, agents ...proto.Session) (looked bool) {
	gen, conn := s.tasks.turns.ProofEpoch(last.MachineID)
	items, read := s.lastTurnItems(ctx, last.MachineID, last.SessionID)
	if !read || s.tasks.judging.Stopped() { // stopped for good while it was read: the next service looks
		return false
	}
	end, closed := turnEndForSession(last, items)
	interrupted := closed && taskapp.TurnEndInterrupted(items)
	if interrupted {
		_, settling := s.turnStartHeard(t.ID)
		if done, ok := s.tasks.turns.RoundProofs(t.ID, agents, s.roundLink(ctx, t), s.machineFresh).HandleRecoveredInterruption(last, end.Key, settling, s.tasks.turns.InboxRecipient(ctx, t.ID, last.MachineID, last.SessionID), func() { s.tasks.turns.NoteProof(last, conn, gen, true, roundbind.RoundEnd(items)) }, func() bool { return s.settleTurn(ctx, last.MachineID, last.SessionID, t.ID) != settleLater }); done {
			return ok
		}
	}
	var resumedAt *time.Time
	if t.Supervision != nil {
		resumedAt = t.Supervision.ResumedAt
	}
	e, known, unconf, since, settling := s.tasks.turns.InspectEnd(ctx, t.ID, resumedAt, last, items, end, closed, interrupted, conn, gen)
	if !closed || interrupted && taskapp.ProvenStoppedRow(last) {
		if !interrupted && known && e.State == turns.Done && !e.Settled() && e.Key == "" &&
			(e.JudgeFailures > 0 || last.Status == proto.StatusDone || last.Status == proto.StatusIdle) &&
			e.Machine == last.MachineID && e.Session == last.SessionID && (e.SameRow(last) || e.Owed() && last.Rev == 0 && e.Rev == 0 && last.UpdatedAt.Equal(e.Seen)) {
			// This unnamed turn's receipt already proved that its agents stopped. Its unfinished judgment is resumed here
			// even when an older runtime never writes a native end; taskCompletionCurrent still rejects any newer work.
			return s.resumeTurn(ctx, t, e)
		}
		return !unconf // open, interrupted stopped row, or nothing to go by: looked at again when its row moves (or after backoff if unconfirmed)
	}
	current, ok := s.todoNow(t.ID)
	if !ok || current.DoneAt != nil {
		return true
	}
	if s.tasks.turns.InboxRecipient(ctx, t.ID, last.MachineID, last.SessionID) {
		if current.AgentAborted(last.MachineID, last.SessionID) || s.meetingHooks().TurnNow(last.MachineID, last.SessionID) {
			return true
		}
		if s.endHeld(ctx, last.MachineID, last.SessionID) {
			return false
		}
	}
	if known && e.Of(last, end) {
		s.taskInboxTurnEnded(ctx, current, last, items, turnread.Silent(items))
		if e.State == turns.Interrupted && e.Silent == "" && !e.Receipt && e.Signal == nil && interrupted {
			emitNativeInterruptedForTarget(ctx, s, current, last, items)
			return true
		}
		if e.Settled() {
			return true
		}
		if e.State == turns.Done && e.Judged == nil && current.Supervision != nil && roundbind.TurnPredatesRound(end.At, todobook.RoundOpens(current, e.Work)...) {
			return s.tasks.turns.SeeTurn(ctx, t.ID, last, end, &e)
		}
		// A bookkeeping entry can change the revision after the turn ends. Once its native end
		// identifies the same turn, replay its outstanding signal even if the revision keeps moving.
		s.replayTurnSignal(t.ID, e)
		return s.resumeTurn(ctx, current, e)
	}
	if current.Supervision == nil {
		if _, reporting := s.reporterOf(ctx, current.Origin); !reporting {
			return true // non-reporting unsupervised tasks retry only a turn already pending on the ledger
		}
	}
	if settling {
		return false // its end is being handled right now (settleTurn): looked at again
	}
	// Ends before the ledger or the round (roundOpens: reopening, park review, owner wait), or a closed earlier round,
	// are seen and skipped; a relink keeps the persisted start, so a new native end it did not know still counts.
	var linkedAt time.Time
	for _, a := range current.Agents {
		if a.MachineID == last.MachineID && a.SessionID == last.SessionID && a.LinkedAt.After(linkedAt) {
			linkedAt = a.LinkedAt
		}
	}
	if roundbind.TurnPredatesRound(end.At, append(todobook.RoundOpens(current), &since)...) {
		return s.tasks.turns.SeeTurn(ctx, t.ID, last, end, nil)
	}
	closedEarlier, rs := closedTurnBasis(ctx, s, current, last, end)
	if closedEarlier || ((linkedAt.IsZero() || current.AgentAborted(last.MachineID, last.SessionID) ||
		interrupted || !rs.Counts() || roundbind.RoundEnd(items) != end.Key) &&
		roundbind.TurnPredatesRound(end.At, &linkedAt)) {
		return s.tasks.turns.SeeTurn(ctx, t.ID, last, end, nil)
	}
	// An interrupted end whose key is the round start read (RoundStart.Earlier) belongs to the already closed round even
	// when ClosedEarlier does not short-circuit it: skip without Before or a receipt; the sweep keeps the round open.
	if interrupted && turns.SkipRecoveredEnd(interrupted, rs) {
		return true
	}
	settled := s.settleTurn(ctx, last.MachineID, last.SessionID, t.ID)
	switch settled {
	case settleRefused:
		// Its end is refused as the task stands (cancelled, its agent let go, a meeting's turn), and nothing was
		// changed for it. Kept as seen: not read again, and not taken up when the task changes later.
		return s.tasks.turns.SeeTurn(ctx, t.ID, last, end, nil)
	case settleHeld:
		return true // nothing until its transcript is written to again: its row moves then
	}
	now, ok, _ := s.tasks.turns.Lookup(ctx, t.ID)
	if !ok || !now.Of(last, end) {
		// A recipient may settle its event while a peer still works, without closing the task's stretch.
		return settled == settleTaken && s.taskInboxTurnEnded(ctx, current, last, items, turnread.Silent(items))
	}
	return now.State != turns.Done || now.Judged != nil && !now.Owed() && now.DeferredAction() == nil // resume pending actions even when the verdict landed
}

// resumeTurn finishes what a manager before this one, or a look that failed, left of task t's turn e: its judgment.
// The sweep replays its untold signal after matching the revision or the native end. Failed judgment calls use their
// own durable bounded retry budget. When the last of turnJudgeTries judgments whose result did not land is lost too,
// the turn is told unjudged at once, so that the supervisor hears of the stop in any case.
// looked: nothing more to try now (a telling the ledger does not store is looked at again).
func (s *Service) resumeTurn(ctx context.Context, t Todo, e turns.TaskTurn) (looked bool) {
	if e.DeferredAction() != nil {
		return s.resumeDeferredTaskAction(ctx, t, e)
	}
	if e.Owed() {
		return s.followJudgment(ctx, t, e)
	}
	if e.State != turns.Done || e.Judged != nil {
		return true // judged: only the telling is left
	}
	serviceRetry := e.JudgeFailures > 0
	judging, tries := s.tasks.turns.ResumeAttempt(t.ID, serviceRetry)
	if judging {
		return false // this manager is at it
	}
	// stretch is the stretch of work the turn closes, as the manager has it now. A start heard since the receipt, while
	// the transcript just read ends with this very turn and the agents are stopped, opened no turn (a list that arrived
	// late, a start told twice): the stretch it opened is closed by this turn too, and the judgment is made for it.
	stretch := func() time.Time {
		s.tasks.mu.Lock()
		work, started := s.tasks.working[t.ID]
		if !started {
			work = e.Work // the stretch the receipt closed, as the manager before knew it
			s.tasks.working[t.ID] = work
		}
		s.tasks.mu.Unlock()
		if work.After(e.Work) {
			s.tasks.turns.AdvanceWork(ctx, t.ID, e, work)
		}
		return work
	}
	if serviceRetry {
		s.autoFinishTaskMode(ctx, t, stretch(), true, false, nil)
		now, ok, _ := s.tasks.turns.Lookup(ctx, t.ID)
		return ok && now.Judged != nil && (now.DeferredAction() == nil || now.Signal != nil) // a failed judgment call is retried by the sweep, later each time
	}
	if tries <= turnJudgeTries {
		s.autoFinishTaskMode(ctx, t, stretch(), true, true, nil)
		if now, ok, _ := s.tasks.turns.Lookup(ctx, t.ID); ok && now.Judged != nil {
			return now.DeferredAction() == nil || now.Signal != nil
		}
		if tries < turnJudgeTries {
			return false // asked again, later each time (watchTurn)
		}
	}
	if s.tasks.judging.Stopped() {
		return false // stopped for good: the judgment was not made, which is no failed one (stopTasks)
	}
	s.logf("task %s: the judgment of its agent's turn did not land %d times: told unjudged", t.ID, turnJudgeTries)
	return !s.applyTaskDone(ctx, t, stretch(), true, turns.TaskDoneCheck{}, errors.New("the judgment did not land")) // for the stretch as it is now
}

// closedTurnBasis reads when a judgment last closed the round and the same round link the recovery uses for end, and
// reports whether the turn is older than that close under the original ClosedEarlier semantics. Without a valid
// round-close read it returns a zero RoundStart so a caller cannot mistake an unreadable base for an earlier end.
func closedTurnBasis(ctx context.Context, s *Service, t Todo, last proto.Session, end turns.TurnClose) (bool, roundbind.RoundStart) {
	if end.Key == "" || t.Supervision == nil {
		return false, roundbind.RoundStart{}
	}
	closed, ok := s.tasks.turns.RoundClosed(ctx, t.ID, time.Time{})
	_, rs := s.roundLink(ctx, t)(last, end.Key)
	if !ok {
		return false, roundbind.RoundStart{} // no valid close read: never treat an unreadable base as earlier
	}
	return roundbind.ClosedEarlier(closed, t.Supervision.ResumedAt != nil, todobook.RoundOpens(t), rs), rs
}

func (s *Service) taskStartMissed(ctx context.Context, id string, nativeLoop bool, items []proto.Item, source proto.Session) bool {
	_, _, ok := startMissedTurn(ctx, s, id, nativeLoop, items, source, time.Time{})
	return ok
}

func startMissedTurn(ctx context.Context, s *Service, id string, nativeLoop bool, items []proto.Item, source proto.Session, reserved time.Time) (time.Time, Todo, bool) {
	end, closed := turnEndForSession(source, items)
	s.tasks.completionMu.Lock()
	defer s.tasks.completionMu.Unlock()
	t, ok := s.todoNow(id)
	recoveredEndAt := time.Time{}
	var resumedAt *time.Time
	if t.Supervision != nil {
		resumedAt = t.Supervision.ResumedAt
	}
	if !ok || t.DoneAt != nil {
		return time.Time{}, Todo{}, false
	}
	if closed && roundbind.MissedTurnPredatesRound(end.At, resumedAt, todobook.RoundOpens(t)...) {
		return time.Time{}, Todo{}, false
	}
	if closed {
		earlier, _ := closedTurnBasis(ctx, s, t, source, end)
		if earlier {
			return time.Time{}, Todo{}, false
		}
	}
	keepWait, moot := t.WaitReportedInTurn(items), false
	if b := t.CurrentRuntimeBlock(); b != nil && b.Closeout { // only closeout parks carry Automatic (park_closeout.go)
		keepWait, moot = roundbind.CloseoutStop(
			b.Agent.MachineID == source.MachineID && b.Agent.SessionID == source.SessionID,
			b.Since, b.Rev, source.UpdatedAt, source.Rev, sameTurn(source, b.Since),
			t.Supervision.StateOf(t), lastAutomatic(t.Supervision) != nil,
		)
	}
	if closed && !moot && t.AutomaticReviewFollowsTurn(end.At) {
		recoveredEndAt = end.At
	}
	s.taskWorks(codereview.WithTurnStartSource(ctx, source.MachineID, source.SessionID), t, nativeLoop, keepWait, recoveredEndAt, reserved)
	t, _ = s.todoNow(id)
	return taskWorkAt(s, id), t, true
}
