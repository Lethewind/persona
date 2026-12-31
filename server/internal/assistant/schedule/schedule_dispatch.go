package schedule

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/safetyrefusal"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// ScheduledRunDispatch is the durable dispatch/watch identity for an initial scheduled run or an automatic retry.
// Postgres commits the wait and task cursor together. Recovery also reads older, separately written pairs:
//   - unclaimed (Claim == ""): definitely not dispatched yet; recovery either dispatches it or records a visible skip.
//   - claimed without RunID (Claim != "", RunID == ""): delivery is uncertain unless assistant.runs already holds the
//     occurrence; otherwise recovery marks the run failed with delivery_unknown and never sends again.
//   - watching (RunID != ""): already delivered and recorded; recovery rebuilds watchScheduledRun for the remaining
//     watch budget without resending.
//
// A delayed retry keeps scheduledLimitRetry as its pre-dispatch authority and attaches this record under its claim
// immediately before runTask; RunID then has the same watching meaning as it does for an initial run.
type ScheduledRunDispatch struct {
	TaskID          string    `json:"task_id"`
	Definition      string    `json:"definition,omitempty"`
	Kind            string    `json:"kind"`
	Repeat          string    `json:"repeat"`
	Title           string    `json:"title,omitempty"`
	Due             time.Time `json:"due"`
	StartedAt       time.Time `json:"started_at"`
	MachineID       string    `json:"machine_id,omitempty"`
	SessionID       string    `json:"session_id,omitempty"`
	Space           string    `json:"space,omitempty"`
	Push            string    `json:"push,omitempty"`
	DispatchPush    string    `json:"dispatch_push,omitempty"`
	NoticeOriginSet bool      `json:"notice_origin_set,omitempty"`
	Facts           bool      `json:"facts,omitempty"`
	Report          bool      `json:"report,omitempty"`
	PageID          string    `json:"page_id,omitempty"`

	RunManual       bool       `json:"run_manual,omitempty"`
	RunBriefing     bool       `json:"run_briefing,omitempty"`
	RunID           string     `json:"run_id,omitempty"`
	RunAt           time.Time  `json:"run_at,omitzero"`
	RunOf           time.Time  `json:"run_of,omitzero"`
	RunMachineID    string     `json:"run_machine_id,omitempty"`
	RunMachineName  string     `json:"run_machine_name,omitempty"`
	RunSessionID    string     `json:"run_session_id,omitempty"`
	RunConversation string     `json:"run_conversation,omitempty"`
	PromptRunID     string     `json:"prompt_run_id,omitempty"`
	QuietOK         bool       `json:"quiet_ok,omitempty"`
	StateRunKey     string     `json:"state_run_key,omitempty"`
	QuestionChecks  checkBatch `json:"question_checks,omitzero"`
	StateRevision   uint64     `json:"state_revision,omitempty"`
	// BaselineTurnErrorHash fingerprints the session error captured before the scheduled prompt was sent. A pointer
	// preserves captured-empty versus an older dispatch without evidence; the error text itself is never persisted.
	BaselineTurnErrorHash *string `json:"baseline_turn_error_hash,omitempty"`

	// BusySince is when the current busy-defer window started (the first confirmed busy refusal of this occurrence);
	// BusyAttempts counts the busy re-probes. Both are additive optional JSON fields: older managers ignore them and
	// there is no DB migration (the dispatch document lives in the settings CAS store).
	BusySince    time.Time `json:"busy_since,omitzero"`
	BusyAttempts int       `json:"busy_attempts,omitempty"`
}

func (d *ScheduledRunDispatch) SetWatching(run ScheduleRun, machineName, promptRunID string, quietOK bool, stateRunKey string, stateRevision uint64) {
	d.RunID = run.ID
	d.QuestionChecks = run.QuestionChecks
	d.RunManual = run.Manual
	if run.Push != "" {
		d.DispatchPush = run.Push
		if run.Push == PushAsked {
			d.Push = PushAsked
		} else {
			d.Push = PushEvery
		}
	}
	d.RunBriefing = run.Briefing
	if run.NoticeOriginSet {
		d.MachineID = run.NoticeOrigin.MachineID
		d.SessionID = run.NoticeOrigin.SessionID
		d.NoticeOriginSet = true
	}
	d.RunAt = run.At.UTC()
	d.RunOf = run.Of.UTC()
	d.RunMachineID = run.MachineID
	d.RunMachineName = machineName
	d.RunSessionID = run.SessionID
	d.RunConversation = run.Conversation
	d.PromptRunID = promptRunID
	d.QuietOK = quietOK
	d.StateRunKey = stateRunKey
	d.StateRevision = stateRevision
}

// ScheduledRunWatch carries in-memory tracking options for an active or rebuilt watchScheduledRun goroutine.
type ScheduledRunWatch struct {
	waitID   string
	token    string
	rebuilt  bool
	Timeout  time.Duration `json:"-"`
	deadline time.Time
	baseline scheduledrun.Baseline
}

// scheduledDispatchTracker links an in-flight runTaskTracked call to its claimed delayed_waits entry.
type scheduledDispatchTracker struct {
	ctx                context.Context
	occurrence         time.Time
	definition         string
	calendarOccurrence bool
	briefingAt         time.Time
	failed             *ScheduleRun
	authorize          func(context.Context) error
	blocked            error
	waitID             string
	token              string
	watching           bool
	baseline           scheduledrun.Baseline
	// onceID is the deterministic node idempotency key for this occurrence, derived from the persisted dispatch's
	// due/startedAt so busy retries and a manager restart redeliver under the same key. Empty for direct RunTask
	// calls, which derive the key from their due/now arguments.
	onceID string
	// busyDeferrable marks the DelayedScheduledDispatch path (dispatchClaimedScheduledRun); the usage-limit retry
	// tracker has its own recovery and must not take the busy-defer branch.
	busyDeferrable bool
	// busyDeferred is set for a confirmed unsent occurrence. The remaining fields
	// carry the busy reason and its target for the durable release and retry.
	busyDeferred bool
	busyErr      error
	busyMachine  string
	busySession  string
	// manualRequestID is the module's durable admission identity for an
	// on-demand owned run; it rides the occurrence to the slot consumer.
	manualRequestID string
	// eventKey is the module's durable admission identity for an event-triggered
	// owned run; it rides the occurrence to the slot consumer. eventName is the
	// granted source the scheduler verified under the task lock.
	eventKey  string
	eventName string
	// runID overrides the random run id so a retried manual request keeps one
	// stable occurrence identity and one artifact id.
	runID string
}

// scheduledDispatchPlan is the outcome of validating an unclaimed pending dispatch against live schedule state.
// Zero value drops the wait without dispatching or recording a skip.
type scheduledDispatchPlan struct {
	run        bool
	skip       bool
	skipReason string
	skipEnded  bool
	task       Task
}

func NewScheduledDispatchWait(t Task, due, startedAt, readyAt time.Time) DelayedWait {
	return newOccurrenceWait(t, due, startedAt, readyAt, false)
}

func newOccurrenceWait(t Task, due, startedAt, readyAt time.Time, manual bool) DelayedWait {
	identity := startedAt
	if t.isBriefing() && !due.IsZero() {
		identity = due
	}
	return DelayedWait{
		ID:   scheduledrun.DispatchWaitID(occurrenceKey(t.ID, manual, t.isBriefing()), due, identity),
		Kind: DelayedScheduledDispatch,
		At:   readyAt.UTC(),
		Dispatch: &ScheduledRunDispatch{
			TaskID:       t.ID,
			Definition:   dispatchDefinition(t),
			RunManual:    manual,
			Kind:         t.Kind(),
			Repeat:       t.Repeat,
			Title:        t.Label(),
			Due:          due.UTC(),
			StartedAt:    startedAt.UTC(),
			MachineID:    t.MachineID,
			SessionID:    t.SessionID,
			Space:        t.Space,
			Push:         t.Push,
			DispatchPush: freezePushMode(t.Push),
			Facts:        t.Facts,
			Report:       t.Report,
			PageID:       t.PageID,
		},
	}
}

func (s *Component) scheduleNow() time.Time {
	if s.sched.now != nil {
		return s.sched.now()
	}
	return time.Now()
}

func findScheduledOccurrenceRun(runs []ScheduleRun, d *ScheduledRunDispatch) (ScheduleRun, bool) {
	if d == nil {
		return ScheduleRun{}, false
	}
	for i := len(runs) - 1; i >= 0; i-- {
		r := runs[i]
		if (d.Facts || d.Report) && d.PageID == "" && !d.Due.IsZero() && r.RefID == d.TaskID && r.Due.Equal(d.Due) {
			return r, true
		}
		if d.RunManual {
			if r.Manual && !r.Retried && r.RefID == d.TaskID && !d.Due.IsZero() && r.Due.Equal(d.Due) {
				return r, true
			}
			continue
		}
		if scheduledrun.InitialRunMatches(d.TaskID, d.Due, d.StartedAt, r.RefID, r.Due, r.At, r.Manual, r.Retried) {
			return r, true
		}
	}
	return ScheduleRun{}, false
}

// scheduledDispatchDecision determines whether an unclaimed pending dispatch should run, record a visible skip, or be
// dropped. Uncommitted entries (where assistant.tasks never saved StartedAt) are always dropped so runDue handles them.
func (s *Component) scheduledDispatchDecision(ctx context.Context, w DelayedWait, now time.Time) (scheduledDispatchPlan, error) {
	d := w.Dispatch
	if d == nil {
		return scheduledDispatchPlan{}, nil
	}
	loc := s.location(ctx)
	sc, err := s.LockedSchedule(ctx)
	if err != nil {
		return scheduledDispatchPlan{}, err
	}
	var cur Task
	i := sc.IndexLocked(d.TaskID)
	found := i >= 0
	if found {
		cur = sc.Tasks[i]
	}
	_, recorded := findScheduledOccurrenceRun(sc.Runs, d)
	sc.Mu.Unlock()

	if !found || recorded || cur.hasModuleOwner() || !cur.supportedMode() {
		// A frozen module task's pending dispatch is dropped without a run or skip record.
		return scheduledDispatchPlan{}, nil
	}
	if !cur.occurrenceStart(!d.RunManual && cur.Calendar()).Equal(d.StartedAt) {
		// Before StartedAt: crash happened before assistant.tasks persisted started(now), so runDue still owns it.
		// After StartedAt: a newer run already started since this occurrence.
		return scheduledDispatchPlan{}, nil
	}
	if cur.Repeat == RepeatOnce {
		if cur.Enabled {
			// Every re-armed one-off belongs to runDue, including one already due during recovery.
			return scheduledDispatchPlan{}, nil
		}
		if !d.matchesDefinition(cur) {
			return scheduledDispatchPlan{}, nil
		}
		return scheduledDispatchPlan{run: true, task: cur}, nil
	}
	if !cur.Enabled {
		return scheduledDispatchPlan{}, nil
	}
	// Terminal schedule boundaries settle as a visible skip even when the definition was edited meanwhile; the
	// definition guard below only gates executing a stale occurrence, never recording its end.
	if !cur.Until.IsZero() && !now.Before(cur.Until) {
		return scheduledDispatchPlan{skip: true, skipReason: i18n.T(s.lang(ctx), "assistant-schedule.until"), skipEnded: true, task: cur}, nil
	}
	switch cur.Repeat {
	case RepeatDaily, RepeatCron:
		if !cur.withinCatchUp(d.Due, now) {
			return scheduledDispatchPlan{skip: true, skipReason: i18n.T(s.lang(ctx), "assistant-schedule.missed"), task: cur}, nil
		}
		if next := cur.Next(d.StartedAt, loc); !next.IsZero() && !next.After(now) {
			return scheduledDispatchPlan{skip: true, skipReason: i18n.T(s.lang(ctx), "assistant-schedule.missed"), task: cur}, nil
		}
	case RepeatInterval:
		if !cur.At.IsZero() && !cur.At.After(now) {
			return scheduledDispatchPlan{skip: true, skipReason: i18n.T(s.lang(ctx), "assistant-schedule.missed"), task: cur}, nil
		}
	}
	if !d.matchesDefinition(cur) {
		return scheduledDispatchPlan{}, nil
	}
	return scheduledDispatchPlan{run: true, task: cur}, nil
}

// restoreUnclaimedScheduledDispatch handles an unclaimed pending dispatch during startup recovery before scheduleLoop
// runs runDue. Drops and skips settle synchronously so scheduleLoop sees the final state immediately; dispatches run
// asynchronously because assistant.tasks already holds StartedAt and will not double-fire them.
func (s *Component) restoreUnclaimedScheduledDispatch(ctx context.Context, w DelayedWait) bool {
	if w.Dispatch == nil {
		return true
	}
	now := s.scheduleNow()
	if w.At.After(now) {
		go s.runScheduledDispatch(ctx, w, true)
		return true
	}
	plan, err := s.scheduledDispatchDecision(ctx, w, now)
	if err != nil {
		s.logf("restore pending scheduled dispatch %s: %v", w.ID, err)
		return false
	}
	if plan.run {
		s.sched.startInflight()
		go func() {
			defer s.sched.endInflight()
			s.runScheduledDispatch(ctx, w, true)
		}()
		return true
	}
	token := randomHex(16)
	claimed, ok, err := s.claimScheduledWait(ctx, w.ID, token, now)
	if err != nil {
		s.logf("claim pending scheduled dispatch %s: %v", w.ID, err)
		return false
	}
	if !ok {
		return true
	}
	plan, err = s.scheduledDispatchDecision(ctx, claimed, s.scheduleNow())
	if err != nil {
		_, _ = s.releaseDelayedWait(context.Background(), claimed.ID, token, DelayedWaitRetryAt())
		s.logf("revalidate pending scheduled dispatch %s: %v", claimed.ID, err)
		return false
	}
	switch {
	case plan.run:
		s.sched.startInflight()
		go func() {
			defer s.sched.endInflight()
			s.dispatchClaimedScheduledRun(ctx, plan.task, claimed, token, true)
		}()
		return true
	case plan.skip:
		if err := s.recordScheduledDispatchSkip(ctx, plan.task, claimed, plan.skipReason, plan.skipEnded); err != nil {
			_, _ = s.releaseDelayedWait(context.Background(), claimed.ID, token, DelayedWaitRetryAt())
			s.logf("record skipped scheduled dispatch %s: %v", claimed.ID, err)
			return false
		}
		if err := s.CompleteDelayedWait(context.Background(), claimed.ID, token); err != nil {
			s.logf("finish skipped scheduled dispatch %s: %v", claimed.ID, err)
			return false
		}
		return true
	default:
		if err := s.CompleteDelayedWait(context.Background(), claimed.ID, token); err != nil {
			s.logf("drop pending scheduled dispatch %s: %v", claimed.ID, err)
			return false
		}
		return true
	}
}

// runScheduledDispatch claims and dispatches one pending scheduled run, preserving at-most-once semantics.
func (s *Component) runScheduledDispatch(ctx context.Context, w DelayedWait, restored bool) {
	if w.Dispatch == nil || restored && !s.waitForRetry(ctx, w.Dispatch.TaskID, w, true, nil) {
		return
	}
	s.claimScheduledDispatch(ctx, w, restored, !restored)
}

func (s *Component) claimScheduledDispatch(ctx context.Context, w DelayedWait, restored, wakeEarly bool) (proto.Session, error) {
	if ctx.Err() != nil || s.host.IsStopping() {
		return proto.Session{}, context.Canceled
	}
	token := randomHex(16)
	now := s.scheduleNow()
	if wakeEarly && w.At.After(now) {
		now = w.At
	}
	if !s.currentWriter() {
		return proto.Session{}, db.ErrWriterLeaseLost
	}
	claimed, ok, err := s.claimDelayedWait(ctx, w.ID, token, now, w.samePendingDispatch)
	if err != nil {
		s.rearmScheduledWait(ctx, w, true, err)
		return proto.Session{}, err
	}
	if !ok {
		return proto.Session{}, ErrTaskBusy
	}
	if restored {
		now = s.scheduleNow() // claiming can itself cross the catch-up boundary
		if now.Sub(claimed.At) >= dispatchGrace {
			s.logf("schedule_dispatch outcome=late_claim wait=%s due=%s delay=%s", claimed.ID, claimed.Dispatch.Due.UTC().Format(time.RFC3339Nano), now.Sub(claimed.At))
		}
	} else {
		now = claimed.Dispatch.StartedAt
	}
	plan, err := s.scheduledDispatchDecision(ctx, claimed, now)
	if err != nil {
		s.rearmScheduledWait(ctx, claimed, true, err)
		return proto.Session{}, err
	}
	if plan.run && restored && !w.Dispatch.RunManual && s.refusalStops(ctx, plan.task) {
		s.rearmScheduledWait(ctx, claimed, true, safetyrefusal.ErrWaits)
		return proto.Session{}, safetyrefusal.ErrWaits
	}
	if plan.run {
		return s.dispatchClaimedScheduledRun(ctx, plan.task, claimed, token, restored)
	}
	if plan.skip {
		if err := s.recordScheduledDispatchSkip(ctx, plan.task, claimed, plan.skipReason, plan.skipEnded); err != nil {
			s.rearmScheduledWait(ctx, claimed, true, err)
			return proto.Session{}, err
		}
	}
	if err := s.CompleteDelayedWait(context.Background(), claimed.ID, token); err != nil {
		s.logf("finish scheduled dispatch %s: %v", claimed.ID, err)
	}
	return proto.Session{}, ErrTaskBusy
}

func (s *Component) dispatchClaimedScheduledRun(ctx context.Context, cur Task, w DelayedWait, token string, restored bool) (proto.Session, error) {
	d := w.Dispatch
	runNow := d.StartedAt
	if restored {
		if now := s.scheduleNow().UTC(); now.After(runNow) {
			runNow = now
		}
	}
	tracker := &scheduledDispatchTracker{
		ctx:                ctx,
		occurrence:         d.StartedAt,
		definition:         d.Definition,
		calendarOccurrence: !d.RunManual && cur.Calendar(),
		waitID:             w.ID,
		token:              token,
		busyDeferrable:     !d.RunManual || cur.isBriefing(),
		onceID:             scheduledrun.DispatchOnceID(occurrenceKey(d.TaskID, d.RunManual, cur.isBriefing()), d.Due, d.StartedAt),
	}
	session, err := s.runTaskTracked(cur, d.Due, runNow, d.RunManual, false, tracker)
	if s.retainBlockedWait(ctx, w, tracker.blocked) {
		return session, err
	}
	if tracker.busyDeferred && errors.Is(tracker.busyErr, safetyrefusal.ErrWaits) {
		s.rearmScheduledWait(ctx, w, true, tracker.busyErr) // another message took the one turn: no busy budget runs out
		return session, err
	}
	if tracker.busyDeferred {
		// The claim is released back to pending with busy backoff (or the occurrence is settled at budget); the
		// wait must NOT be completed here.
		s.deferBusyScheduledDispatch(context.Background(), cur, w, token, tracker.busyErr, tracker.busyMachine, tracker.busySession)
		return session, err
	}
	if !tracker.watching {
		if err := s.CompleteDelayedWait(context.Background(), w.ID, token); err != nil {
			s.logf("finish scheduled dispatch %s: %v", w.ID, err)
		}
	}
	return session, err
}

func (s *Component) recordScheduledDispatchSkip(ctx context.Context, cur Task, w DelayedWait, reason string, ended bool) error {
	d := w.Dispatch
	at := s.scheduleNow().UTC()
	if at.Before(d.StartedAt) {
		at = d.StartedAt
	}
	due := d.Due
	if ended && !cur.Until.IsZero() {
		due = cur.Until.UTC()
	}
	run := ScheduleRun{
		ID:         "run_" + w.ID,
		Kind:       cur.Kind(),
		RefID:      cur.ID,
		Title:      cur.Label(),
		SpaceAtRun: new(cur.Space),
		Due:        due,
		Manual:     d.RunManual,
		At:         at,
		Status:     RunSkipped,
		Error:      reason,
		Ended:      ended,
		Of:         d.StartedAt,
	}
	_, err := s.recordRecoveredDispatchRun(ctx, run, ended)
	return err
}

// recordRecoveredDispatchRun persists a recovered skip or delivery_unknown outcome idempotently by run.ID, returning
// an error if either assistant.tasks or assistant.runs could not be persisted so recovery retries cleanly.
func (s *Component) recordRecoveredDispatchRun(ctx context.Context, r ScheduleRun, disableTask bool) (bool, error) {
	sc, err := s.LockedSchedule(ctx)
	if err != nil {
		return false, err
	}
	i := slices.IndexFunc(sc.Runs, func(x ScheduleRun) bool { return x.ID == r.ID })
	wasOK := false
	if i < 0 {
		sc.Runs = append(sc.Runs, r)
		sc.Runs = trimRuns(sc.Runs, sc.Tasks)
		i = len(sc.Runs) - 1
	} else {
		wasOK = sc.Runs[i].Status == RunOK && Counted(sc.Runs[i])
		sc.Runs[i].Status, sc.Runs[i].Error = r.Status, r.Error
		sc.Runs[i].Phase = r.Phase
		sc.Runs[i].OriginMachineID, sc.Runs[i].OriginSessionID = r.OriginMachineID, r.OriginSessionID
		if r.DeliveryUnknown {
			sc.Runs[i].DeliveryUnknown = true
		}
		if r.Ended {
			sc.Runs[i].Ended = true
		}
	}
	if j := sc.IndexLocked(r.RefID); j >= 0 && (r.Of.IsZero() || !sc.Tasks[j].LastRun.After(r.Of)) {
		if disableTask {
			sc.Tasks[j].Enabled = false
			sc.Tasks[j].DisabledAt = r.At.UTC()
		}
		sc.Tasks[j].ended(r.Status, r.Error, r.Of)
		sc.Tasks[j].LastPhase = recordedPhase(r, r.Status)
	}
	streakTask, streakN, streak := StreakToldLocked(sc, i, wasOK)
	streakRun := sc.Runs[i]
	saveErr := s.SaveLocked(sc, sc.Tasks)
	if s.store() != nil {
		pctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := s.saveRunsLocked(pctx, sc); err != nil {
			s.logf("save schedule runs: %v", err)
			if saveErr == nil {
				saveErr = err
			}
		}
		cancel()
	}
	sc.Mu.Unlock()
	s.host.SnapshotOld()
	s.BroadcastSchedule()
	if saveErr != nil {
		return false, saveErr
	}
	return streak && s.PushStreak(streakTask, streakN, streakRun), nil
}

// recoverClaimedScheduledDispatch handles a dispatch that was claimed by an earlier manager before a restart. If
// assistant.runs already holds the occurrence, it either rebuilds the watcher (active ok run) or clears the wait
// (already terminal). Otherwise delivery is uncertain: it fences the claim, records delivery_unknown, notifies, and
// never sends again.
func (s *Component) recoverClaimedScheduledDispatch(ctx context.Context, w DelayedWait) bool {
	d := w.Dispatch
	if d == nil {
		return true
	}
	sc, err := s.LockedSchedule(ctx)
	if err != nil {
		s.logf("recover claimed scheduled dispatch %s: %v", w.ID, err)
		return false
	}
	existing, foundRun := findScheduledOccurrenceRun(sc.Runs, d)
	sc.Mu.Unlock()

	if foundRun {
		if existing.Status == RunOK && existing.MachineID != "" && existing.SessionID != "" {
			existing.Of = d.StartedAt
			machineName := ""
			if m, ok := s.host.Device(ctx, existing.MachineID); ok {
				machineName = m.Name
			}
			updated, upgraded, err := s.upgradeClaimedScheduledDispatchToWatching(ctx, w.ID, w.Claim, existing, machineName)
			if err != nil {
				s.logf("upgrade scheduled dispatch %s to watching: %v", w.ID, err)
				return false
			}
			if !upgraded {
				return true
			}
			return s.recoverScheduledDispatchWatch(ctx, updated)
		}
		if err := s.CompleteDelayedWait(context.Background(), w.ID, w.Claim); err != nil {
			s.logf("clear already-recorded scheduled dispatch %s: %v", w.ID, err)
			return false
		}
		return true
	}

	found, err := s.markScheduledDispatchUnknown(ctx, w.ID, w.Claim)
	if err != nil {
		s.logf("fence unknown scheduled dispatch %s: %v", w.ID, err)
		return false
	}
	if !found {
		return true
	}
	return s.recoverUnknownScheduledDispatch(ctx, w)
}

func (s *Component) recoverUnknownScheduledDispatch(ctx context.Context, w DelayedWait) bool {
	d := w.Dispatch
	if d == nil {
		return true
	}
	task := Task{
		ID:        d.TaskID,
		Title:     d.Title,
		Repeat:    d.Repeat,
		MachineID: d.MachineID,
		SessionID: d.SessionID,
		Space:     d.Space,
		Push:      d.Push,
		Facts:     d.Facts,
		Report:    d.Report,
		PageID:    d.PageID,
	}
	if sc, err := s.LockedSchedule(ctx); err == nil {
		if i := sc.IndexLocked(d.TaskID); i >= 0 {
			task = sc.Tasks[i]
		}
		sc.Mu.Unlock()
	}
	body := i18n.T(s.lang(ctx), "assistant-schedule.dispatch_unknown")
	at := s.scheduleNow().UTC()
	if at.Before(d.StartedAt) {
		at = d.StartedAt
	}
	run := ScheduleRun{
		ID:              "run_" + w.ID,
		Kind:            d.Kind,
		RefID:           d.TaskID,
		Title:           task.Label(),
		Due:             d.Due,
		Manual:          d.RunManual,
		At:              at,
		Status:          RunFailed,
		Error:           body,
		DeliveryUnknown: true,
		Phase:           assistantwire.ScheduleUnconfirmed,
		OriginMachineID: d.MachineID,
		OriginSessionID: d.SessionID,
		Of:              d.StartedAt,
	}
	streak, err := s.recordRecoveredDispatchRun(ctx, run, false)
	if err != nil {
		s.logf("record unknown scheduled dispatch %s: %v", w.ID, err)
		return false
	}
	if task.PageID != "" {
		s.pages.StatusChanged(task.PageID)
	} else if !streak {
		s.NotifyScheduleFailed(ctx, task, run, nil, body)
	}
	if err := s.finishUnknownScheduledDispatch(context.Background(), w.ID, w.Claim); err != nil {
		s.logf("finish unknown scheduled dispatch %s: %v", w.ID, err)
		return false
	}
	return true
}

// recoverScheduledDispatchWatch rebuilds watchScheduledRun for a delivered scheduled run whose watcher was interrupted
// by a manager restart, or cleans up the watch record if the run already finished or expired.
func (s *Component) recoverScheduledDispatchWatch(ctx context.Context, w DelayedWait) bool {
	d := w.Dispatch
	if d == nil || d.RunID == "" {
		return true
	}
	sc, err := s.LockedSchedule(ctx)
	if err != nil {
		s.logf("recover scheduled watcher %s: %v", w.ID, err)
		return false
	}
	var run ScheduleRun
	runFound := false
	if idx := slices.IndexFunc(sc.Runs, func(r ScheduleRun) bool { return r.ID == d.RunID }); idx >= 0 {
		run = sc.Runs[idx]
		runFound = true
	}
	task := Task{
		ID:        d.TaskID,
		Title:     d.Title,
		Repeat:    d.Repeat,
		MachineID: d.MachineID,
		SessionID: d.SessionID,
		Space:     d.Space,
		Push:      d.Push,
		Facts:     d.Facts,
		Report:    d.Report,
		PageID:    d.PageID,
	}
	if idx := sc.IndexLocked(d.TaskID); idx >= 0 {
		task = sc.Tasks[idx]
	}
	sc.Mu.Unlock()

	if runFound && (run.Status != RunOK || run.Phase != "" && run.Phase != assistantwire.ScheduleAccepted && run.Phase != assistantwire.ScheduleRunning) {
		// A terminal run may have saved its assessment before the progress escalation was committed.
		if run.Status == RunOK && run.Phase == assistantwire.ScheduleSucceeded && task.TodoID != "" &&
			task.Repeat != RepeatOnce && task.TodoProgress != nil && !task.TodoProgress.Escalated {
			s.FinishScheduledTodo(ctx, task, run)
		}
		finishWatch := func() {
			if err := s.completeScheduledDispatchWatch(context.Background(), w.ID, w.Claim, d.RunID); err != nil {
				s.logf("clear completed scheduled watcher %s: %v", w.ID, err)
			}
		}
		// If a crash happened after settlement committed a terminal phase but before conclusion delivery
		// finished and the watch cleared, attempt delivery synchronously and re-arm async retry on failure
		// without blocking delayedRestoredDone for unrelated due schedules (R9-11).
		run.Manual = run.Manual || d.RunManual
		run.NoticeOrigin = failureNoticeOrigin{MachineID: d.MachineID, SessionID: d.SessionID}
		run.NoticeOriginSet = true
		if run.Status == RunOK && run.Phase == assistantwire.ScheduleSucceeded && !run.Quiet &&
			!run.ConclusionRelayed && strings.TrimSpace(run.Summary) == "" && task.PageID == "" && run.SessionID != "" {
			if run.Push == "" {
				run.Push = d.DispatchPush
			}
			run.Briefing = run.Briefing || d.RunBriefing || d.Facts || d.Report
			task.StateRunKey = d.StateRunKey
			sess, _ := s.host.Session(ctx, run.MachineID, run.SessionID)
			if !s.relayConclusionVerified(ctx, task, run, run.MachineID, sess, "", nil, true, true) {
				go s.retryIncompleteWatch(context.Background(), task, run, run.MachineID, sess, false, quietRunCall{}, nil, false, false, finishWatch)
				return true
			}
		} else if run.Status == RunFailed && run.Phase == assistantwire.ScheduleFailed && !run.ConclusionRelayed && task.PageID == "" && run.Error != "" {
			sess, _ := s.host.Session(ctx, run.MachineID, run.SessionID)
			if !s.relayConclusionVerified(ctx, task, run, run.MachineID, sess, run.Error, nil, true, false) {
				go s.retryIncompleteFailureRelay(context.Background(), task, run, run.MachineID, sess, run.Error, finishWatch)
				return true
			}
		}
		if err := s.completeScheduledDispatchWatch(context.Background(), w.ID, w.Claim, d.RunID); err != nil {
			s.logf("clear completed scheduled watcher %s: %v", w.ID, err)
			return false
		}
		return true
	}
	if !runFound {
		run = ScheduleRun{
			ID:           d.RunID,
			Manual:       d.RunManual,
			Phase:        assistantwire.ScheduleAccepted,
			Kind:         d.Kind,
			RefID:        d.TaskID,
			Title:        task.Label(),
			Due:          d.Due,
			At:           d.RunAt,
			Status:       RunOK,
			MachineID:    d.RunMachineID,
			SessionID:    d.RunSessionID,
			Conversation: d.RunConversation,
			Of:           d.RunOf,
		}
	} else {
		if !d.RunOf.IsZero() {
			run.Of = d.RunOf
		}
		if run.Phase == "" {
			run.Phase = assistantwire.ScheduleAccepted
		}
	}
	if w.scheduledRetry() != nil {
		run.Retried = true
	}
	if run.QuestionChecks == (checkBatch{}) {
		run.QuestionChecks = d.QuestionChecks
	}
	run.Manual = run.Manual || d.RunManual
	if run.Push == "" {
		if d.DispatchPush != "" {
			run.Push = d.DispatchPush
		} else if d.Push == PushAsked {
			run.Push = PushAsked
		}
	}
	run.Briefing = run.Briefing || d.RunBriefing || d.Facts || d.Report
	run.NoticeOrigin = failureNoticeOrigin{MachineID: d.MachineID, SessionID: d.SessionID}
	run.NoticeOriginSet = true
	task.promptRunID = d.PromptRunID
	task.QuietOK = d.QuietOK

	dev := assistantwire.Device{ID: run.MachineID, Name: d.RunMachineName}
	if m, ok := s.host.Device(ctx, run.MachineID); ok {
		dev = m
	}
	now := s.scheduleNow()
	run.At = cmp.Or(run.At, d.RunAt, d.StartedAt, w.At)
	// The dispatch record names the state this run may replace. A record rebuilt here, or written before the claim
	// existed, takes it from there, so the run can still save its state once this watch is gone (#42882).
	if d.StateRunKey != "" && task.Repeat != RepeatOnce && !run.StateClaim.Bound {
		run.StateClaim = runStateClaim{Bound: true, Base: d.StateRevision}
		s.bindRunStateClaim(run.ID, run.StateClaim)
	}
	capAt := s.runWatchCapAt(run.At, now)
	if !now.Before(capAt) || run.MachineID == "" || run.SessionID == "" {
		if err := s.recordScheduledWatchUnknown(ctx, task, run, &dev); err != nil {
			s.logf("record expired scheduled watcher %s: %v", w.ID, err)
			return false
		}
		s.ReconcileRun(ctx, run.MachineID, run.SessionID)
		if err := s.completeScheduledDispatchWatch(context.Background(), w.ID, w.Claim, run.ID); err != nil {
			s.logf("clear expired scheduled watcher %s: %v", w.ID, err)
			return false
		}
		return true
	}
	openedAt := cmp.Or(run.At, now)
	// Allow time to sample progress even if the manager restarts just before the first deadline.
	remaining := max(openedAt.Add(RunWatchTimeout).Sub(now), cmp.Or(s.watchStep, runWatchStep))
	deadline := earlierWatchDeadline(now.Add(remaining), capAt)
	// Restore the in-memory live round with an empty grant basis so schedule_run_quiet and owner-subscribed
	// notify_user recognize the surviving turn across a restart while task_plan still asks for approval.
	s.noteRunRound(run.MachineID, run.SessionID, task.ID, "", run.ID, openedAt)
	// Keep the run key as prompt/terminal identity even when an externally advanced revision makes its old draft
	// ineligible. ToolScheduleStateSet finds no draft and refuses the run by its claim's revision; FinishTaskState
	// recognizes the advanced revision.
	task.StateRunKey = d.StateRunKey
	if d.StateRunKey != "" && task.Repeat != RepeatOnce && task.StateNote.Rev() == d.StateRevision {
		s.restoreTaskStateDraft(d.StateRunKey, task.ID, run.ID, capAt)
	}
	go s.WatchScheduledRun(run, task, dev, ScheduledRunWatch{
		waitID:   w.ID,
		token:    w.Claim,
		rebuilt:  true,
		deadline: deadline,
		baseline: scheduledrun.NewRebuiltBaseline(d.BaselineTurnErrorHash),
	})
	return true
}
