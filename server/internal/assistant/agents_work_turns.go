package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/assistant/turnrecovery"
	"github.com/nwverse/persona/server/internal/closeout"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// ---- turns ----

// retireTodoWork withdraws the manager's pending follow-ups for the agents of a todo that just ended (completed or a
// failed start): the scheduled wake — one postponed while the machine was offline included — and the open work card
// are cleared, so neither can wake the finished agent nor let a card answer back into the finished turn. The turn's
// own work state is kept, as workStartedObserved keeps it: with no wake and no card the tick never acts on the entry,
// and triage never redoes a turn it already triaged.
func (s *Service) retireTodoWork(settle bool, keys ...[2]string) {
	now := time.Now().UTC()
	for _, k := range keys {
		s.work.mu.Lock()
		s.work.init()
		if s.work.triaging[k] {
			s.work.generation[k]++ // a late transcript result must not register another wake
		}
		e, ok := s.work.entries[k]
		if !ok {
			e = &db.SessionWork{MachineID: k[0], SessionID: k[1]}
			s.work.entries[k] = e
		}
		if e.InteractionID != "" {
			delete(s.work.cards, e.InteractionID)
		}
		e.WakeAt, e.Work.WakeAt, e.Work.CI, e.InteractionID, e.Work.InteractionID = nil, time.Time{}, nil, "", ""
		e.Work.RetiredAt, e.Work.RetiredTurnAt = now, time.Time{}
		e.UpdatedAt = now
		saved := *e
		s.work.mu.Unlock()
		s.saveWork(saved)
		s.publishSoon()
		s.bindRetiredTurn(k, now, settle)
	}
}

// retireDetachedRetry takes down a model retry or a legacy retry decision. The caller holds the todo write lock,
// so the last open link cannot be replaced between the ownership check and retirement.
func (s *Service) retireDetachedRetry(k [2]string, now time.Time) (*db.SessionWork, string) {
	s.work.mu.Lock()
	defer s.work.mu.Unlock()
	s.work.init()
	retired := db.SessionWork{MachineID: k[0], SessionID: k[1]}
	var hiddenCard string
	if current := s.work.entries[k]; current != nil {
		retired = *current
		switch {
		case current.Work.On == proto.WaitTransient,
			current.Work.On == proto.WaitUser && current.Retries > 0 && current.Work.ResetsAt.IsZero():
			if _, out := s.work.cards[current.InteractionID]; !out {
				hiddenCard = current.InteractionID // the snapshot ends visible cards; end a still-hidden card in its history
			}
			delete(s.work.cards, current.InteractionID)
			delete(s.work.gone, current.InteractionID)
			retired.Work = proto.WorkState{TurnAt: current.TurnAt}
			retired.WakeAt, retired.InteractionID, retired.Retries = nil, "", 0
			retired.RateLimitRetries, retired.RateLimitLauncher = 0, ""
		case current.WakeAt != nil || current.InteractionID != "" || !current.Work.RetiredAt.IsZero():
			return nil, ""
		}
	}
	if s.work.triaging[k] {
		s.work.generation[k]++
	}
	retired.Work.RetiredAt, retired.Work.RetiredTurnAt = now, time.Time{}
	retired.UpdatedAt = now
	saved := retired
	s.work.entries[k] = &saved
	return &retired, hiddenCard
}

// bindRetiredTurn attaches the node's own stopped-turn timestamp to a durable
// retirement. If it cannot be read, the marker stays until a new TurnStarted.
// settle also writes the close-only SettledTurnAt that later stop/exit recoveries must not rewrite.
func (s *Service) bindRetiredTurn(k [2]string, retiredAt time.Time, settle bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c, ok := s.session(ctx, k[0], k[1])
	if !ok || c.Status != proto.StatusDone && c.Status != proto.StatusIdle || c.UpdatedAt.IsZero() {
		return
	}
	turn := c.UpdatedAt.UTC()
	s.work.mu.Lock()
	current := s.work.entries[k]
	if current == nil || current.Work.RetiredAt.IsZero() || !current.Work.RetiredAt.Equal(retiredAt) {
		s.work.mu.Unlock()
		return
	}
	current.Work.RetiredTurnAt = turn
	if settle {
		current.SettledTurnAt = turn
	}
	current.UpdatedAt = time.Now().UTC()
	saved := *current
	s.work.mu.Unlock()
	s.saveWork(saved)
}

// workStartedObserved: a session began working (again). Whatever the manager was going to do for its last turn is
// off; a card for it is withdrawn. How long the turn waited is recorded.
//
// A first or reconnected working list observes a running turn; it does not
// prove that the turn started while this manager was connected.
func (s *Service) workStartedObserved(ctx context.Context, machine, sid string, now time.Time, newTurn bool) {
	k := [2]string{machine, sid}
	if newTurn {
		s.clearToolLoop(k, loopTurnChanged)
	}
	s.work.mu.Lock()
	s.work.init()
	s.work.started[k] = now
	delete(s.work.viewed, k)
	s.work.generation[k]++
	e, ok := s.work.entries[k]
	if !ok || e.Work.Phase == proto.WorkWorking && e.Work.RetiredAt.IsZero() || !e.Work.RetiredAt.IsZero() && !newTurn {
		s.work.mu.Unlock()
		return
	}
	e.Work.RetiredAt, e.Work.RetiredTurnAt = time.Time{}, time.Time{} // a confirmed new turn can work again
	by := "user"
	if now.Sub(s.work.sent[k]) < workSentWindow {
		by = "hub"
	}
	if by == "user" {
		delete(s.work.approved, k) // the user took over: their earlier yes is not for what comes next
	}
	card := e.InteractionID
	prev := *e
	would, managed := s.work.would[k], now.Sub(s.work.told[k]) < workSentWindow
	delete(s.work.would, k)
	if card != "" {
		delete(s.work.cards, card)
	}
	changed := e.WakeAt != nil || card != ""
	clearWorkWake(e)
	e.InteractionID, e.Work.InteractionID = "", ""
	e.UpdatedAt = now.UTC()
	saved := *e
	s.work.mu.Unlock()
	if card != "" {
		s.workEvent(machine, sid, "withdrawn", map[string]any{"by": by})
	}
	if prev.Work.Phase != "" {
		detail := map[string]any{"after": now.Sub(prev.TurnAt).Seconds(), "phase": string(prev.Work.Phase), "on": prev.Work.On, "by": by}
		if by == "user" && !managed && would != "" && s.startedByHand(ctx, machine, sid) {
			detail["hand"] = would
		}
		s.workEvent(machine, sid, "resumed", detail)
	}
	s.saveWork(saved)
	if changed {
		s.publishSoon()
	}
}

// workSentWindow is how long after the manager sent a session something a turn it starts is the manager's doing.
const workSentWindow = 2 * time.Minute

// The triage actions a resumed event's `hand` names (workWould): the switch that alone would have gone on with the stop.
const (
	handDecide       = "decide"
	handAutoContinue = "auto_continue"
	handWake         = "wake"
)

// workTold notes that this manager sent machine's session sid a message now.
func (s *Service) workTold(machine, sid string) {
	s.work.mu.Lock()
	s.work.init()
	s.work.told[[2]string{machine, sid}] = time.Now()
	s.work.mu.Unlock()
}

// workWould notes, for the session's stop the triage just acted on, the action that was left undone only because its
// switch is off ("" clears it): what a resumed event's `hand` says when the session then goes on without Persona.
func (s *Service) workWould(k [2]string, action string) {
	s.work.mu.Lock()
	s.work.init()
	if action == "" {
		delete(s.work.would, k)
	} else {
		s.work.would[k] = action
	}
	s.work.mu.Unlock()
}

// startedByHand: nothing says the turn machine's session sid just started was the agent's own doing (a background
// task reporting back, a /loop). With no message of this manager's before it (workStartedObserved), that leaves a
// message from outside Persona: the owner's, in an app or typed into the agent's terminal. A session that cannot be
// read is not counted.
func (s *Service) startedByHand(ctx context.Context, machine, sid string) bool {
	sess, ok := s.nodeSession(machine, sid) // as the node listed it; asked only when this manager holds no list
	if !ok {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		sess, ok = s.session(ctx, machine, sid)
	}
	return ok && !sess.WokeByTask && sess.Loop == nil
}

// workSeen: the user looked at a session. The first look after a turn ended is how long it waited for them.
func (s *Service) workSeen(machine, sid string, at time.Time) {
	k := [2]string{machine, sid}
	s.work.mu.Lock()
	s.work.init()
	previousSeen := s.work.seen[k]
	if at.After(previousSeen) {
		s.work.seen[k] = at
	}
	started := s.work.started[k]
	currentView := started.IsZero() || !at.Before(started)
	if currentView {
		s.work.viewed[k] = true
		if s.work.triaging[k] {
			s.work.generation[k]++
		}
	}
	e, ok := s.work.entries[k]
	if !ok || e.Work.Phase == "" {
		s.work.mu.Unlock()
		return
	}
	first := previousSeen.Before(e.TurnAt) && !at.Before(e.TurnAt)
	phase, on, turn := string(e.Work.Phase), e.Work.On, e.TurnAt
	var cancelled *db.SessionWork
	if currentView && e.Work.CI != nil && e.WakeAt != nil {
		e.Work.CI, e.Work.WakeAt, e.WakeAt = nil, time.Time{}, nil
		e.UpdatedAt = time.Now().UTC()
		saved := *e
		cancelled = &saved
	}
	s.work.mu.Unlock()
	if cancelled != nil {
		s.saveWork(*cancelled)
		s.publishSoon()
	}
	if first {
		s.workEvent(machine, sid, "seen", map[string]any{"after": at.Sub(turn).Seconds(), "phase": phase, "on": on})
	}
}

// workTurnEnded: a session on machine stopped. Once it stays stopped a moment, its turn is triaged; agents waiting
// for this one are woken.
func (s *Service) workTurnEnded(ctx context.Context, machine, sid string) {
	if !s.workActive(ctx) || !s.loadWork(ctx) {
		return
	}
	s.wakeWaitersOn(machine, sid)
	// On a timer: a goroutine asleep through the window would hold a stack per pending turn end (#2472).
	s.afterTurnCompletion(settleOf(s.triageCfg(ctx)), func() { s.workTurnSettled(ctx, machine, sid) })
}

// workTurnSettled checks the turn after the settle window.
func (s *Service) workTurnSettled(ctx context.Context, machine, sid string) {
	v := s.newWorkView(ctx)
	c, ok := v.session(machine, sid)
	if !ok || c.Status == proto.StatusWorking {
		return
	}
	s.triageTurn(ctx, v, machine, c)
}

// triageTurn works out where c stands after its turn and acts on it. Once per turn.
func (s *Service) triageTurn(ctx context.Context, v *workView, machine string, c proto.Session) {
	quotaWait := s.protectedQuotaWait(ctx, machine, c)
	invalidArgumentGoesOn := s.invalidArgumentRecovers(ctx, c)
	if c.HiddenByDirectory() || c.Status == proto.StatusOffline || c.Status == proto.StatusWorking || c.Starting {
		return
	}
	if s.isReviewer(machine, c.SessionID) {
		return // a review's reviewer: its turn is the review's (supervise_autoreview.go), never the user's to decide
	}
	if s.meetingTurnNow(machine, c.SessionID) {
		return // a meeting's batch started it: a side exchange, no work state (meeting_turns.go)
	}
	k := [2]string{machine, c.SessionID}
	s.work.mu.Lock()
	s.work.init()
	prev, had := s.work.entries[k]
	if c.Assistant && !quotaWait && (!had || prev.Work.On != proto.WaitTransient) && !turnErrorTransient(c) && !invalidArgumentGoesOn {
		s.work.mu.Unlock()
		return
	}
	if had && workRetiredForTurn(prev.Work, c.UpdatedAt) {
		s.work.mu.Unlock()
		return // this turn was retired, or the retired turn's identity is unknown
	}
	if s.work.triaging[k] {
		s.work.mu.Unlock()
		return
	}
	tried := triedTurn{turn: c.UpdatedAt, at: time.Now()}
	if was, ok := s.work.tried[k]; ok && sameTurn(c, was.turn) {
		tried.read = was.read // the turn as an attempt before read it: not read again (triageRead)
	}
	s.work.tried[k] = tried
	if had && sameTurn(c, prev.TurnAt) && (prev.Work.Phase != "" || prev.Work.By != "") &&
		!turnrecovery.PrematureDoneForLateTransient(c, &prev.Work, turnErrorTransient(c)) {
		retired, recovered := retiredRetry(c, *prev)
		s.work.mu.Unlock()
		if recovered {
			s.putWork(ctx, retired)
		}
		return
	}
	s.work.triaging[k] = true
	generation := s.work.generation[k]
	var last db.SessionWork
	if had {
		last = *prev
	}
	s.work.mu.Unlock()
	defer func() {
		s.work.mu.Lock()
		delete(s.work.triaging, k)
		delete(s.work.generation, k)
		// A turn with its work state is not tried again: what was read of it goes (kept for the retries, triageRead).
		if e, ok := s.work.entries[k]; ok && sameTurn(c, e.TurnAt) && s.work.tried[k].read != nil {
			t := s.work.tried[k]
			t.read = nil
			s.work.tried[k] = t
		}
		s.work.mu.Unlock()
	}()

	start := time.Now()
	if s.supervisedWorkerLauncherFailure(ctx, c) && !turnErrorTransient(c) {
		return // supervision owns launcher recovery; no model-error question is opened for the user
	}
	var same bool // the model says it still waits on the step the user approved
	w, by, skip := triageRules(c, s.location(ctx), s.lang(ctx))
	if invalidArgumentGoesOn && w != nil && w.On == proto.WaitUser {
		w = &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitTransient, Line: workT(s.lang(ctx), "upstream_invalid_argument_retrying"),
			Wait: clip(oneLine(c.TurnError), 200)}
	}
	if skip {
		return // the agent asks itself (or its terminal does): the list shows that
	}
	if (c.Assistant || !s.workOn(ctx)) && (w == nil || w.On != proto.WaitTransient && !(quotaWait && w.On == proto.WaitExternal)) {
		// A turn that ended outside mechanical recovery breaks the run of transient failures.
		if had && last.Retries > 0 {
			if retired, recovered := retiredRetry(c, last); recovered {
				last = retired
			} else {
				last.Retries, last.RateLimitRetries, last.RateLimitLauncher = 0, 0, ""
			}
			s.putWork(ctx, last)
		}
		return
	}
	personWait := false // its closeout says it stopped on a person, background work or not
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return
	}
	task, _ := s.openTodoOfAgent(machine, c.SessionID)
	runtimeWork := false
	if task.hasTaskRuntime() && (w == nil || backgroundRule(c) && task.WaitState != nil) {
		w, by, runtimeWork = taskRuntimeWork(task, s.lang(ctx)), "rule", true
		personWait = w.Phase == proto.WorkBlocked
	} else if w != nil && backgroundRule(c) {
		// A closeout that names a person takes precedence over background work and /loop (#14899). Read it with
		// triage enabled. triageTurnModel reuses the read so the task can settle on the reported wait.
		_, reply := s.triageRead(ctx, machine, c)
		if reply == "" {
			reply = turnread.ReplyText(c.LastText, false) // as triageTurnModel reads it
		}
		if co, _, ok := closeout.Parse(reply); ok && closeoutWaitsOnPerson(co) {
			w, by, personWait = nil, "", true
		}
	}
	if w == nil {
		mctx, cancel := context.WithTimeout(ctx, 90*time.Second)
		defer cancel()
		var err error
		w, same, err = s.triageTurnModel(mctx, v, machine, c)
		if err != nil {
			s.logf("triage %s/%s: %v", machine, short(c.SessionID), err)
			s.workEvent(machine, c.SessionID, "failed", map[string]any{"error": clip(err.Error(), 200)})
			return
		}
		by = workByModel
		if w.By != "" {
			by = w.By // decided from the agent's closeout, without the model
		}
	}
	s.applyApproval(k, w, same)
	w.TurnAt, w.At, w.By = c.UpdatedAt, time.Now().UTC(), by
	e := db.SessionWork{MachineID: machine, SessionID: c.SessionID, TurnAt: c.UpdatedAt, Work: *w}
	carryCounts(&e, last, c)
	if now, ok := s.session(ctx, machine, c.SessionID); ok && !sameTurn(now, e.TurnAt) {
		return // it went on while the model read it: the next end decides
	}
	closed, err := s.completedTodo(ctx, machine, c.SessionID)
	if err != nil {
		s.logf("triage %s/%s: cannot read todos: %v", machine, short(c.SessionID), err)
		s.workEvent(machine, c.SessionID, "failed", map[string]any{"error": "todo state unavailable"})
		return // leave the turn retryable when its task state is unknown
	}
	var tryBackup bool
	if !closed && !runtimeWork {
		tryBackup = s.actOn(ctx, v, machine, c, &e)
	}
	if runtimeWork {
		s.workWould(k, "")
	}
	// Validate the stored conclusion even when no action was possible, e.g.
	// when the only source for a Codex App thread was read-only history.
	clearUnsupportedUserWait(&e.Work, s.lang(ctx))
	// The turn after a status question is its answer (agents_closeout_ask.go): never asked again, whatever it says.
	answersAsk := had && last.Work.CloseoutAsk == closeoutAskSent && !sameTurn(c, last.TurnAt)
	switch {
	case answersAsk && continues(e.Work):
		// Cut off before it answered: the turn that goes on from here is the answer.
		e.Work.CloseoutAsk, answersAsk = closeoutAskSent, false
	case !answersAsk && !closed && !task.hasTaskRuntime():
		s.planCloseoutAsk(ctx, machine, c, &e)
	}
	if runtimeWork && !closed && c.ReadOnlyReason == "" && s.triageSwitches(ctx).Wake && e.Wakes < maxWakes(s.triageCfg(ctx)) {
		now := time.Now()
		startRuntimeCIWatch(task, &e, now, now.Add(turnrecovery.WakeAfter(0, e.Wakes)).UTC())
	}
	if e.WakeAt != nil && e.Work.On == proto.WaitExternal && e.Work.ResetsAt.IsZero() {
		if !task.hasTaskRuntime() && ciWaitIntent(&e.Work) {
			ask, reply, _ := turnread.LastOf(ctx, s, machine, c.SessionID)
			startCIWatch(c, &e, time.Now(), ask, reply)
		}
		if e.Work.CI != nil {
			closed, proof, err := s.ciClosedTodo(ctx, machine, c.SessionID, "", last.Work, c.UpdatedAt)
			if err != nil {
				s.logf("triage %s/%s: cannot read todos: %v", machine, short(c.SessionID), err)
				s.workEvent(machine, c.SessionID, "failed", map[string]any{"error": "todo state unavailable"})
				return // do not mark this turn triaged; backfill retries after backoff
			}
			if closed {
				e.WakeAt, e.Work.WakeAt, e.Work.CI = nil, time.Time{}, nil
			} else {
				e.Work.CI.TodoProof = proof
			}
		}
		latest, ok := s.session(ctx, machine, c.SessionID)
		if !ok || latest.Status == proto.StatusWorking || !sameTurn(latest, e.TurnAt) {
			return // activity during the transcript read invalidated this turn
		}
		if latest.Status != proto.StatusDone || latest.PendingInteractions > 0 || len(latest.Queued) > 0 {
			e.WakeAt, e.Work.WakeAt, e.Work.CI = nil, time.Time{}, nil
		}
		if !s.putTriageWork(e, generation) {
			return
		}
	} else if tryBackup || stoppedOnTransientRateLimit(c, e.Work) {
		if !s.putTriageWork(e, generation) {
			return
		}
		if tryBackup {
			s.tryGatewayFallback(ctx, machine, c)
		}
		s.settleRateLimitStop(ctx, c, e)
	} else {
		s.putWork(ctx, e)
	}
	if personWait && backgroundRunning(c) {
		// Its turn end was put off for the background work (taskAgentSettled): settle it now that its state says why
		// it stopped, so its task gets its receipt, judgment and supervision signal.
		s.tasks.turns.judging.Go(context.WithoutCancel(ctx), "", func(ctx context.Context) { s.taskTurnSettled(ctx, machine, c.SessionID) })
	}
	if e.Work.Phase == proto.WorkDone {
		s.work.mu.Lock()
		var items []proto.Item
		if t, ok := s.work.tried[k]; ok && sameTurn(c, t.turn) && t.read != nil {
			items = t.read.items
		}
		s.work.mu.Unlock()
		s.goRecordWorkerDone(ctx, e, items)
	}
	s.logf("triage %s/%s: %s%s (%s %.1fs): %s", machine, short(c.SessionID), e.Work.Phase, orEmpty("/", e.Work.On), by,
		time.Since(start).Seconds(), e.Work.Line)
	s.workEvent(machine, c.SessionID, "triaged", map[string]any{"phase": string(e.Work.Phase), "on": e.Work.On, "by": by,
		"line": e.Work.Line, "ms": time.Since(start).Milliseconds()})
	if answersAsk {
		s.workEvent(machine, c.SessionID, closeoutAskOutcome(e.Work), map[string]any{"phase": string(e.Work.Phase)})
	}
}

// unsupportedUserWait: the triage model said the turn waits on the user, with no sign-in link to hand on. A reply's
// prose is no structured ask (workByModel), so it is no wait on the user either: the turn stays unfinished.
func unsupportedUserWait(w *proto.WorkState) bool {
	return w.Phase == proto.WorkBlocked && w.On == proto.WaitUser && w.By == workByModel && w.Link == nil
}

func clearUnsupportedUserWait(w *proto.WorkState, lang i18n.Lang) {
	if unsupportedUserWait(w) {
		*w = proto.WorkState{TurnAt: w.TurnAt, At: w.At, By: w.By, Artifacts: w.Artifacts, Closeout: w.Closeout}
		unfinished(w, lang)
	}
}

func carryCounts(e *db.SessionWork, last db.SessionWork, c proto.Session) {
	e.Retries, e.Wakes, e.RateLimitRetries, e.RateLimitLauncher = turnrecovery.CarryCounts(
		e.Work, last.Work, c.TurnErrorAfterWork, upstreamInvalidArgument(c), runtimeStepDesync(c), transientRateLimited(c),
		c.Launcher, last.RateLimitLauncher, last.Retries, last.Wakes, last.RateLimitRetries)
}

// applyApproval: a turn still waiting on the step the user already said yes to (same: the model says so, and the
// words agree) is a wait the manager ends: no second card for it. A turn that is no such wait ends the approval, so
// what is left in s.work.approved always held for the latest triaged turn.
func (s *Service) applyApproval(k [2]string, w *proto.WorkState, same bool) {
	s.work.mu.Lock()
	defer s.work.mu.Unlock()
	a, ok := s.work.approved[k]
	if !ok {
		return
	}
	if !same || !a.covers(w) || len(w.Questions) > 1 { // a second question is the user's all the same
		delete(s.work.approved, k)
		return
	}
	if w.On == proto.WaitUser && risky(w.Then) {
		w.On, w.Questions = proto.WaitExternal, nil // only the approved step made it the user's
	}
}

func orEmpty(sep, s string) string {
	if s == "" {
		return ""
	}
	return sep + s
}

// triageRules settles what needs no model. skip: the agent waits for the user on its own card or dialog.
// What it says is in l (the user's language).
func triageRules(c proto.Session, loc *time.Location, l i18n.Lang) (w *proto.WorkState, by string, skip bool) {
	if c.PendingInteractions > 0 || c.Status == proto.StatusBlocked {
		return nil, "", true
	}
	if e := c.TurnError; e != "" || transientRateLimited(c) {
		if proto.UnrecoverableTurnErrorCode(e) != "" || c.TurnErrorKind == proto.TurnErrorUnrecoverable {
			return &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser,
				Line: workT(l, "conversation_invalid")}, "rule", false
		}
		if proto.SilentTurnKind(c.TurnErrorKind) || turnrecovery.CleanWorkerProcessExit(c) {
			// The hub's word on a task Agent's turn with no output (silent_turns.go) or a local worker
			// process exiting cleanly (0/SIGTERM/SIGKILL, #21106): not a model-service failure that should
			// pile Needs-You cards on the user.
			return nil, "", true
		}
		if sessionTurnErrorCode(c) == proto.TurnErrorModelFallbackUnavailable {
			return &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser,
				Line: i18n.T(l, "assistant-readiness.model_fallback_unavailable_title"),
				Questions: []proto.Question{{Question: i18n.T(l, "assistant-readiness.model_fallback_unavailable_detail"), Header: workT(l, "header_model"),
					Options: []proto.QuestionOption{{Label: answerLabel(l, answerSkip)}}}}}, "rule", false
		}
		if c.TurnErrorKind == proto.TurnErrorUsageLimit {
			return limitWork(c, time.Now(), loc, l), "rule", false
		}
		if turnErrorTransient(c) {
			line := workT(l, "transient_retrying")
			if transientRateLimited(c) {
				line = workT(l, "rate_limit_retrying")
			} else if capacityUnavailableTurn(c) {
				line = workT(l, "capacity_queued")
			} else if c.TurnErrorCode == proto.TurnErrorUpstreamUnavailable {
				line = clip(oneLine(workT(l, "upstream_unavailable_retrying", i18n.Args{"error": e})), 120)
			} else if runtimeStepDesync(c) {
				line = workT(l, "runtime_step_desync_retrying")
			}
			return &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitTransient, Line: line,
				Wait: clip(oneLine(e), 200)}, "rule", false
		}
		if upstreamInvalidArgument(c) {
			w := turnrecovery.InvalidArgumentStoppedWork(l, e, answerLabel(l, answerHandled), answerLabel(l, answerSkip), time.Time{}, time.Time{})
			return &w, "rule", false
		}
		return &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser, Line: clip(oneLine(workT(l, "model_error", i18n.Args{"error": e})), 60),
			Questions: []proto.Question{{Question: workT(l, "model_error_ask", i18n.Args{"error": clip(oneLine(e), 300)}), Header: workT(l, "header_model"),
				Options: []proto.QuestionOption{{Label: answerLabel(l, answerHandled)}, {Label: answerLabel(l, answerSkip)}}}}}, "rule", false
	}
	if n := runningInBackground(c); n > 0 {
		return &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, Line: workT(l, "background_running", i18n.Args{"n": n})},
			"rule", false
	}
	if c.Loop != nil {
		line := workT(l, "loop_running")
		if !c.Loop.NextAt.IsZero() {
			line = workT(l, "loop_running_next", i18n.Args{"time": c.Loop.NextAt.In(loc).Format("15:04")})
		}
		return &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, Line: line}, "rule", false
	}
	return nil, "", false
}

// limitWork is where c stands after a subscription's usage limit ended its turn (docs/assistant/agent-work.md "Usage
// limits"): with its reset known, an external wait for it (ResetsAt), the CLI going on by itself then or the manager
// continuing it (actOn); without, the user's, as other errors they must see to are.
func limitWork(c proto.Session, now time.Time, loc *time.Location, l i18n.Lang) *proto.WorkState {
	e := c.TurnError
	reset, ok := usageLimitReset(c)
	if !ok && c.TurnErrorResumes {
		// Its CLI goes on by itself after the reset, whenever that is: nothing to ask, and nothing may be typed into it.
		return &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, Line: workT(l, "limit_resumes_later")}
	}
	if !ok {
		return &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser, Line: clip(oneLine(workT(l, "limit_line", i18n.Args{"error": e})), 60),
			Questions: []proto.Question{{Question: workT(l, "limit_ask", i18n.Args{"error": clip(oneLine(e), 300)}), Header: workT(l, "header_limit"),
				Options: []proto.QuestionOption{{Label: answerLabel(l, answerRetry)}, {Label: answerLabel(l, answerSkip)}}}}}
	}
	// No Wait: the error is the session's (TurnError), and an external wait without one is one that ends by itself, as
	// the apps list it (their hubWaits): the CLI goes on, or the manager continues it (wake_at).
	return &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, ResetsAt: reset,
		Line: turnrecovery.LimitLine(l, reset, c.TurnErrorResumes, now, loc)}
}

// backgroundRule: triageRules' state for c, when it gave one, is its background work's or its /loop's: no turn error
// came before those (triageRules).
func backgroundRule(c proto.Session) bool {
	return c.TurnError == "" && (runningInBackground(c) > 0 || c.Loop != nil)
}

func runningInBackground(c proto.Session) int {
	n := c.BlockingBackgroundCount()
	for _, a := range c.Subagents {
		if a.Running {
			n++
		}
	}
	return n
}

// capacityUnavailableTurn reports whether c ended on a transient upstream model-capacity shortage
// (such as Antigravity HTTP 503 "No capacity available"), distinct from rate limits and hard errors.
func capacityUnavailableTurn(c proto.Session) bool {
	return models.IsCapacityUnavailableSession(c, c.TurnError)
}

var riskyWords = cardpolicy.RiskyWords()

func risky(texts ...string) bool     { return cardpolicy.Risky(texts...) }
func riskyWordsIn(t string) []string { return cardpolicy.RiskyWordsIn(t) }
