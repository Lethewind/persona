package schedule

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/quotaroute"
	"github.com/nwverse/persona/server/internal/assistant/safetyrefusal"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

type taskAttemptResult struct {
	sess               proto.Session
	task               Task
	run                ScheduleRun
	err                error
	unknown            bool
	prepareFactsOnFail bool
	handled            bool
}

func (c *Component) finishFailure(result taskAttemptResult) (proto.Session, error) {
	if result.prepareFactsOnFail {
		factsCtx, cancelFacts := context.WithTimeout(db.Background(context.Background()), routineFactsTimeout)
		c.prepareRoutineFacts(factsCtx, &result.task, result.run.At, nil)
		cancelFacts()
	}
	ctx, cancel := context.WithTimeout(db.Background(context.Background()), 30*time.Second)
	defer cancel()
	return c.failTaskRun(ctx, result.task, result.run, result.err, result.unknown)
}

func (c *Component) runTaskOnce(t Task, due, now time.Time, manual, retried bool, transientAttempt int, dispatch *scheduledDispatchTracker) taskAttemptResult {
	// A retired module slot task is frozen before any mode branch: no execution,
	// no skip record, no failure alert, and no owned-slot consumer call.
	if t.hasModuleOwner() {
		return taskAttemptResult{task: t, handled: true}
	}
	if t.owned() {
		return c.runOwnedSlotOnce(t, due, now, manual, retried, dispatch)
	}
	if t.scriptMode() {
		return c.runScriptTaskOnce(t, due, now, manual, retried, dispatch)
	}
	if !t.agentMode() {
		return taskAttemptResult{task: t, err: errUnsupportedTaskMode, handled: true}
	}
	policy := taskExecutionPolicyOf(c.host.Hello(context.Background()))
	ctx := devicewire.WithTaskExecutionWait(devicewire.WithTaskExecutionEvidence(dispatch.ctx))
	workload := quotaroute.WorkloadBackgroundRoutine
	if manual {
		workload = quotaroute.WorkloadInteractiveMain
	}
	ctx = models.WithGuardrailWorkload(ctx, workload)
	if !manual {
		ctx = safetyrefusal.Automatic(ctx)
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute+policy.wait)
	defer cancel()
	loc := c.host.Location(ctx)
	knowledgeDir, kb := c.host.TaskKnowledge(ctx)
	run := ScheduleRun{Kind: t.Kind(), RefID: t.ID, Title: t.Label(), Due: due.UTC(), At: time.Now().UTC(), Manual: manual, Status: RunOK,
		Retried: retried, Of: now.UTC(), transientAttempt: transientAttempt, SpaceAtRun: new(t.Space)}
	if t.Repeat == RepeatOnce {
		run.TodoID = t.TodoID
	}
	if !c.sched.Begin(t.ID) { // the same task is being sent right now ("Run now" as it came due)
		if t.TodoID != "" && t.Repeat != RepeatOnce {
			run.TodoProgress = &ScheduleTodoAssessment{TodoID: t.TodoID, State: "pending"}
		}
		return taskAttemptResult{err: c.SkipRun(run, ErrTaskBusy), handled: true}
	}
	defer c.sched.End(t.ID)
	dispatched := t
	fallback, fallbackFrom := t.fallback, t.fallbackFrom
	t, model, err := c.taskRunSnapshot(ctx, t, fallback)
	defer model.abandonProbe()
	// Capture dispatch-time NoticeOrigin before launcher fallback clears t.SessionID so a main-targeted task
	// keeps its fail-open veto even when the fallback executes in a fresh conversation.
	run.NoticeOrigin = failureNoticeOrigin{MachineID: t.MachineID, SessionID: t.SessionID}
	run.NoticeOriginSet = true
	if fallback != nil {
		// A launcher fallback rerun goes into a new conversation for this round, with no grant: the task's own
		// conversation, launcher and grant stay for its next runs (schedule_launcher_fallback.go).
		t.SessionID, t.RunMachineID, t.RunSessionID, t.RunLauncher, t.RunGrantBasis = "", "", "", "", ""
		run.fallbackFrom = fallbackFrom
	}
	run.Push = freezePushMode(t.Push)
	run.Briefing = t.Facts || t.Report
	run.Kind, run.Title, run.SpaceAtRun = t.Kind(), t.Label(), new(t.Space)
	if t.TodoID != "" && t.Repeat != RepeatOnce {
		run.TodoProgress = &ScheduleTodoAssessment{TodoID: t.TodoID, State: "pending"}
	}
	if err != nil {
		// Task/model admission precedes normal fact preparation; its failure still needs this run's fixed facts.
		return taskAttemptResult{task: t, run: run, err: err, prepareFactsOnFail: true}
	}
	if block := c.taskGuardrailBlock(ctx, t, model, manual); block != nil {
		if t.Repeat == RepeatOnce && !manual {
			if holdErr := c.holdGuardrailOneOff(ctx, dispatched, block.GuardrailRetryAt()); holdErr == nil {
				return taskAttemptResult{task: t, run: run, handled: true}
			} else {
				c.host.Logf("task %s: hold a guardrail-blocked one-off: %v", t.ID, holdErr)
			}
		}
		c.skipGuardrailRun(run, block.QuotaNote)
		return taskAttemptResult{task: t, run: run, handled: true}
	}
	briefingSnapshot := t
	if t.PageID != "" {
		t.SessionID = ""
		t.Push = PushAsked
		t.Inbox = InboxOff
		t.Report = false
		t.Facts = false
		t.TodoID = ""
		header, skipErr := c.pages.PrepareRun(ctx, t)
		if skipErr != nil {
			run.ConditionSkipped = true
			return taskAttemptResult{err: c.SkipRun(run, skipErr), handled: true}
		}
		t.PageHeader = header
	}
	// A retry continues a run that was already admitted. A one-off follow-up must never be condition-skipped.
	hasRunIf := !manual && !retried && t.Repeat != RepeatOnce && t.RunIf != nil
	if hasRunIf {
		if dispatch.definition != "" {
			if err := dispatch.check(ctx); err != nil {
				return taskAttemptResult{task: t, run: run, err: err, handled: true}
			}
		}
		checkTask := t
		if checkTask.startsFresh() || (checkTask.SessionID != "" && !checkTask.PushesOnlyAsked() && c.quietConversation(ctx, checkTask.SessionID)) {
			checkTask.SessionID = ""
		}
		message, skip := c.checkRoutine(ctx, checkTask)
		if skip {
			run.Status, run.Error, run.ConditionSkipped = RunSkipped, message, true
			c.RecordRun(run)
			return taskAttemptResult{handled: true}
		}
		run.RunIfError = message
		// Refresh the paired task/model snapshot after run_if passes so model-config updates
		// (e.g. PATCH /api/v1/model-config/purposes/task.<id>) made by the pre-check apply to this run.
		model.abandonProbe()
		refreshed, refreshedModel, err := c.taskRunSnapshot(ctx, t, nil)
		if err != nil {
			if refreshed.Space != t.Space { // the old label and the new admission error have different scopes
				run.SpaceAtRun = nil
			}
			return taskAttemptResult{task: t, run: run, err: err, prepareFactsOnFail: true}
		}
		pageHeader := t.PageHeader
		t, model = refreshed, refreshedModel
		if block := c.taskGuardrailBlock(ctx, t, model, manual); block != nil {
			run.Kind, run.Title, run.SpaceAtRun = t.Kind(), t.Label(), new(t.Space)
			c.skipGuardrailRun(run, block.QuotaNote)
			return taskAttemptResult{task: t, run: run, handled: true}
		}
		run.NoticeOrigin = failureNoticeOrigin{MachineID: t.MachineID, SessionID: t.SessionID}
		run.NoticeOriginSet = true
		run.Push = freezePushMode(t.Push)
		run.Briefing = t.Facts || t.Report
		run.Kind, run.Title, run.SpaceAtRun = t.Kind(), t.Label(), new(t.Space)
		if t.PageID != "" {
			t.SessionID = ""
			t.Push = PushAsked
			t.Inbox = InboxOff
			t.Report = false
			t.Facts = false
			t.TodoID = ""
			t.PageHeader = pageHeader
		}
	}
	legacyExecution := policy.legacyFallback && t.SessionID == "" && t.Space == "" && t.StartGrant == nil &&
		t.ExecutionMachineID == "" && t.Cwd == "" && model.override == (assistantwire.ModelBinding{}) && !model.hasDefaultOverride()
	fresh := t.startsFresh()
	if fresh {
		// Override the destination only for this dispatch. Keeping the origin on the saved task
		// lets the user restore same-chat runs without losing where the follow-up came from.
		t.SessionID = ""
	} else if t.SessionID != "" && !t.PushesOnlyAsked() && c.quietConversation(ctx, t.SessionID) {
		// Another task's quiet conversation (its finished turns go unpushed): this one wants its runs pushed, so it
		// runs in its own instead (#2396).
		c.host.Logf("task %s: %s is a quiet task's conversation; running in its own", t.ID, textfmt.Short(t.SessionID))
		t.SessionID = ""
	}
	if !manual && t.Repeat != RepeatOnce { // a one-off is never held back: skipped it would be lost (schedule_ready.go)
		if err := c.gateRun(ctx, t); err != nil { // not set up yet: skipped, nothing pushed (ready_gate.go)
			c.host.Logf("task %s: the main conversation is not ready; skipped", t.ID)
			return taskAttemptResult{err: c.SkipRun(run, err), handled: true}
		}
	}
	factsCtx, cancelFacts := context.WithTimeout(ctx, routineFactsTimeout)
	var skipQuiet func() bool
	if !hasRunIf {
		skipQuiet = c.quietBriefingPreflight(factsCtx, t, run, loc)
	}
	if dispatch.briefingAt.IsZero() {
		dispatch.briefingAt = time.Now()
	}
	skipped := c.prepareRoutineFacts(factsCtx, &t, dispatch.briefingAt, skipQuiet)
	if factsCtx.Err() != nil && ctx.Err() == nil {
		c.host.Logf("task %s: routine facts exceeded budget (%s): %v", t.ID, routineFactsTimeout, factsCtx.Err())
	}
	cancelFacts()
	if skipped {
		return taskAttemptResult{handled: true}
	}
	if t.TodoID != "" && t.Repeat != RepeatOnce {
		before, _ := c.scheduledTodoSnapshot(ctx, t, run)
		t.TodoBefore = &before
	}
	draftHandedOff := false
	startRun := func(m *assistantwire.Device) {
		draftHandedOff = true
		taskRunCompatibilityEvidence(ctx, &run)
		c.startScheduledRunTracked(run, t, m, dispatch)
	}
	if t.Repeat != RepeatOnce {
		// Refresh the note under the schedule lock after acquiring the send slot.
		if sc, err := c.LockedSchedule(ctx); err == nil {
			if i := sc.IndexLocked(t.ID); i >= 0 {
				t.StateNote = sc.Tasks[i].StateNote
			}
			sc.Mu.Unlock()
		}
	}
	if kb {
		t.kbDir = knowledgeDir // the hint names where the knowledge base is, not the default
	}
	t.WakeText = c.TaskWakeText(ctx, t) // what answered in the chat it waited on (schedule_wake_on.go)
	if taskSpaceDisabled(c.host, t) {
		return taskAttemptResult{task: t, run: run, err: errTaskSpaceDisabled}
	}
	t, workout, err := c.host.PrepareWorkoutRun(ctx, t)
	defer workout.Release()
	// Allocate before delivery so even identical consecutive prompts can be distinguished.
	run.ID = "run_" + randomHex(12)
	t.promptRunID = run.ID
	if err != nil {
		return taskAttemptResult{task: t, run: run, err: err}
	}
	if t.Repeat != RepeatOnce {
		t.StateRunKey = c.OpenTaskStateDraftFor(t.ID, run.ID)
		defer func() {
			if !draftHandedOff {
				c.takeTaskStateDraft(t.StateRunKey)
			}
		}()
	}
	isolateScheduledConversation(&t, c.mayBeMainNow(ctx))
	c.host.RetargetFormerMainTask(ctx, &t, &run)
	// Told it may end as nothing to report only where that can hold: not a briefing or a dashboard routine, and not in
	// the main conversation (nor one that may be it). Its own or a new conversation never is; the tool checks again.
	t.QuietOK = t.mayEndQuiet() && (t.SessionID == "" || !c.MayBeMain(ctx, t.SessionID))
	// A schedule the owner let start some kinds by itself runs each round in a new conversation of its own whose
	// context leaves out the live snapshot (schedule_grant.go cleanRound): only such a round may use the grant. Not a
	// retry: it goes on in the round's conversation, which has its earlier work, and its plans ask.
	clean := t.SessionID == "" && !retried && t.GrantEligible() && t.LiveGrant(t.RunGrantBasis) != nil
	if fallback != nil && !workout.UsesOngoingChat() {
		t.SessionID = ""
	}
	if fallback == nil && t.HealthWorkoutReport() && t.SessionID != "" && (t.Tier != "" || model.override != (assistantwire.ModelBinding{}) || model.hasDefaultOverride()) &&
		!c.workoutSessionMatchesBinding(ctx, t.MachineID, t.SessionID, model.effective) {
		run.ConversationReason = "execution_changed"
		t.SessionID = ""
	}
	if t.SessionID != "" {
		sourceCwd, sourceOK := c.taskSourceCwd(ctx, t, workout.UsesOngoingChat())
		if workout.UsesOngoingChat() && !sourceOK {
			return taskAttemptResult{task: t, run: run, err: apierr.ErrOffline}
		}
		m, known, lookupErr := c.lookupDevice(ctx, t.MachineID)
		if lookupErr != nil && !workout.UsesOngoingChat() {
			return taskAttemptResult{task: t, run: run, err: deviceInventoryErr(lookupErr)}
		}
		if workout.UsesOngoingChat() && !known {
			m.ID = t.MachineID // a logical chat can outlive the computer where it started
		}
		if sourceOK && (workout.UsesOngoingChat() || known && m.Online) {
			// A follow-up the assistant scheduled for itself is a turn of that conversation: it keeps the
			// conversation's launcher like a message from the phone does. On the task's category launcher (Agents
			// then) it moved the main conversation onto another one (plain claude, not logged in there) for good (#1518).
			params, err := c.taskSourceParams(ctx, t, c.directionTaskPrompt(ctx, t, due, now, loc, manual, kb), sourceCwd, c.host.Lang(ctx))
			if err == nil {
				params["once_id"] = scheduledDispatchOnceID(dispatch, t, due, now)
				if err := c.host.ValidateTaskSelections(ctx, t.MachineID, t.SessionID, params, t.PromptSelections); err != nil {
					return taskAttemptResult{task: t, run: run, err: err}
				}
			}
			unsent := err != nil // model preparation has not sent the task's message
			if err == nil {
				// A runtime may accept a follow-up as steering for the owner's turn.
				// A spent in-memory hold admits a durable wait, not permission to steer.
				// Recheck after preparation, including retries restored after a restart.
				if !manual && t.Repeat == RepeatOnce && dispatch.busyDeferrable {
					if row, ok := c.host.Session(ctx, m.ID, t.SessionID); ok && sessionWorking(row) {
						if err := dispatch.check(ctx); err != nil {
							return taskAttemptResult{err: err, handled: true}
						}
						dispatch.markBusy(ErrTaskBusy, m.ID, t.SessionID)
						return taskAttemptResult{err: errScheduledBusyDeferred, handled: true}
					}
				}
				c.noteRunRound(m.ID, t.SessionID, t.ID, t.RunGrantBasis, run.ID, time.Now(), briefingSnapshot) // before sending, so the turn may plan at once
				c.host.ClearConversationOriginDevice(t.SessionID)
				dispatch.baseline = c.scheduledRunBaseline(ctx, t.MachineID, t.SessionID)
				if err = dispatch.check(ctx); err != nil {
					c.EndRound(m.ID, t.SessionID, t.ID)
					return taskAttemptResult{err: err, handled: true}
				}
				if err = c.host.Call(ctx, m.ID, assistantwire.DeviceAssistantSend, params, nil); err != nil {
					c.EndRound(m.ID, t.SessionID, t.ID)
				}
				// Offline/no-device and capability-gate errors are pre-dispatch; gone is a resume-only preflight refusal.
				// A lost RPC answer or closed link says nothing about whether the turn already started.
				unsent = TaskSourceDefinitelyUnsent(err, t.SessionID)
				if !manual && dispatch.defers(err) {
					// Confirmed undelivered busy/retirement refusal (including a legacy node's bare sentinel):
					// release the durable dispatch claim and defer with backoff instead of failing the follow-up.
					dispatch.markBusy(err, m.ID, t.SessionID)
					return taskAttemptResult{err: errScheduledBusyDeferred, handled: true}
				}
			}
			if err == nil {
				run.MachineID, run.SessionID = t.MachineID, t.SessionID
				run.Conversation = "source"
				run.Execution = c.sourceTaskExecution(ctx, t, params)
				c.host.ScheduledWake(t.SessionID, time.Now()) // a new chain of messages between conversations (#10099)
				c.host.Logf("task %s ran %s after its time", t.ID, lateness(due, time.Now()))
				startRun(&m)
				return taskAttemptResult{sess: proto.Session{MachineID: t.MachineID, SessionID: t.SessionID}, handled: true}
			}
			mayReplace := unsent
			if workout.UsesOngoingChat() {
				mayReplace = ongoingWorkoutUnavailable(err, t.SessionID)
			}
			if !mayReplace {
				return taskAttemptResult{task: t, run: run, err: err, unknown: !unsent && sourceSendUnknown(err)}
			}
			c.host.Logf("task %s into %s refused before delivery: %v; using its own conversation", t.ID, t.SessionID, err)
		}
		run.ConversationReason = "source_unavailable"
	}
	machine := c.TaskMachine(ctx, t)
	binding := model.effective
	if t.SessionID == "" && t.Tier == "" && model.override == (assistantwire.ModelBinding{}) && !model.hasDefaultRouteOverride() {
		// Recover only an inherited default at dispatch, never an explicit task model or a source conversation.
		resolved, err := c.recoverUnlistedTaskDefault(ctx, machine, binding)
		if err != nil {
			return taskAttemptResult{task: t, run: run, err: err}
		}
		if resolved != binding {
			// A substitute is temporary and must not use the grant or legacy compatibility of the usual route.
			clean, legacyExecution, t.RunGrantBasis = false, false, ""
		}
		binding = resolved
	}
	if machine != "" && machine == c.host.SettingsMachineID(ctx) && t.SessionID == "" && t.Tier == "" && model.override == (assistantwire.ModelBinding{}) && !model.hasDefaultRouteOverride() {
		// Recover only an inherited launcher at dispatch, not when reading settings or continuing a source chat.
		resolved, err := c.recoverTaskLauncher(ctx, machine, binding)
		if err != nil {
			return taskAttemptResult{task: t, run: run, err: err}
		}
		if resolved.Provider != binding.Provider {
			// A substitute is temporary and must not use the grant or legacy compatibility of the usual route.
			clean, legacyExecution, t.RunGrantBasis = false, false, ""
		}
		binding = resolved
	}
	ex, err := c.taskExecutionOn(ctx, t, machine, true, binding)
	run.Execution = &ex
	if err != nil {
		return taskAttemptResult{task: t, run: run, err: err}
	}
	c.host.Logf("task %s resolved execution: retried=%t launcher=%q model=%q effort=%q task_model=%t task_effort=%t", t.ID, retried,
		ex.Launcher, ex.Model, ex.Effort, model.override.Model != "", model.override.Effort != "")
	here, launcher := ex.MachineID, ex.Launcher
	t.SpaceTargetWorkdir = ex.SpaceTargetWorkdir
	ex.LegacyCompatible = legacyExecution && !proto.IsExternalLauncher(launcher)
	t.PermissionMode = ex.PermissionMode
	run.Conversation = "new"
	// Prepare once per run so the canonical node directory is part of compatibility. Space tasks always start in
	// the Space directory, including when they also carry a separate target work folder.
	if t.Space != "" || t.Cwd == "" {
		ex.Cwd, err = c.host.PrepareSpace(ctx, here, t.Space)
		if err != nil {
			return taskAttemptResult{task: t, run: run, err: err}
		}
		ex.Cwd = c.resolvedTaskCwd(ctx, here, ex.Cwd)
	}
	run.Execution = &ex
	canNameSession := c.host.Models().LauncherAgent(ctx, here, launcher) == "claude"
	if clean && !canNameSession {
		clean = false // only Claude Code starts a conversation under the id the hub picks: another keeps its own
	}
	if t.RunSessionID != "" {
		m, ok := c.host.Device(ctx, t.RunMachineID)
		switch {
		case c.taskConversationChanged(t, ex, model.override, &run):
		case t.RunLauncher != launcher:
			run.ConversationReason = "execution_changed"
			c.host.Logf("task %s: launcher %s → %s, its conversation %s can't go on; starting a new one", t.ID, t.RunLauncher, launcher, textfmt.Short(t.RunSessionID))
		case (t.PushesOnlyAsked() || t.Repeat != RepeatOnce) && c.MayBeMain(ctx, t.RunSessionID):
			c.host.Logf("task %s: its conversation %s is (or may be) the main one, which is never quiet; starting a new one", t.ID, textfmt.Short(t.RunSessionID))
		case t.RunMachineID != here || !ok:
			run.ConversationReason = "execution_changed"
			c.host.Logf("task %s: the assistant moved off %s, its conversation %s stays there; starting a new one", t.ID, t.RunMachineID, textfmt.Short(t.RunSessionID))
		case t.Repeat != RepeatOnce && c.SessionBusy(ctx, m.ID, t.RunSessionID):
			sess, err := c.skipOwnSessionBusy(ctx, t, run, m, manual)
			return taskAttemptResult{sess: sess, err: err, handled: true}
		case fresh || clean:
			// Keep the prior session for busy detection, then start a new one below.
		case c.replaceStalledConversation(ctx, t, run):
			run.ToolRecovery.Replaced = true
		default:
			resumed := ex
			// Older snapshots without provenance may have started with explicit choices.
			resumed.LegacyCompatible = ex.LegacyCompatible && (t.RunExecution == nil || t.RunExecution.LegacyCompatible) &&
				c.host.TaskOwnOrigin(ctx, t) && !c.MayBeMain(ctx, t.RunSessionID)
			params := TaskResumeParamsFor(t, TaskPrompt(t, due, now, loc, manual, kb, true), resumed, c.followupCompact(ctx, t.RunMachineID, t.RunSessionID))
			params["once_id"] = scheduledDispatchOnceID(dispatch, t, due, now)
			err := c.host.Models().FinishModel(ctx, "task."+t.ID, params, scheduledrun.ResumeBinding(ctx, c.host.Models(), t.RunMachineID, t.RunSessionID, ex.Launcher, assistantwire.ModelBinding{Provider: models.LauncherProvider(ex.Launcher), Model: ex.Model, Effort: ex.Effort}, model.override))
			preparationFailed := err != nil // no task text has been sent while building the model parameters
			if err == nil {
				c.noteRunRound(m.ID, t.RunSessionID, t.ID, t.RunGrantBasis, run.ID, time.Now(), briefingSnapshot)
				run.QuestionChecks = c.attachQuestionChecks(ctx, t, params)
				dispatch.baseline = c.scheduledRunBaseline(ctx, t.RunMachineID, t.RunSessionID)
				if err = c.resumeOwn(ctx, m.ID, t.RunSessionID, params, t.PromptSelections, dispatch); err != nil {
					c.EndRound(m.ID, t.RunSessionID, t.ID)
				}
			}
			if err == nil {
				run.MachineID, run.SessionID = t.RunMachineID, t.RunSessionID
				model.releaseProbe = nil // the node accepted the turn
				run.Conversation = "resumed"
				run.Execution = &resumed
				c.host.ScheduledWake(t.RunSessionID, time.Now()) // a new chain of messages between conversations (#10099)
				c.host.Logf("task %s ran %s after its time (its conversation %s)", t.ID, lateness(due, time.Now()), textfmt.Short(t.RunSessionID))
				startRun(&m)
				return taskAttemptResult{sess: proto.Session{MachineID: t.RunMachineID, SessionID: t.RunSessionID}, handled: true}
			}
			if !manual && dispatch.defers(err) {
				// TOCTOU between the SessionBusy cache check and the resume: the runner was retiring or the slot
				// collided. Defer durably like the source branch instead of reporting RunFailed.
				dispatch.markBusy(err, m.ID, t.RunSessionID)
				return taskAttemptResult{err: errScheduledBusyDeferred, handled: true}
			}
			if !taskConversationUnavailable(err, t.RunSessionID) {
				unknown := !preparationFailed && c.host.SendUnknown(err)
				if unknown {
					run.OriginMachineID, run.OriginSessionID = t.RunMachineID, t.RunSessionID
				}
				return taskAttemptResult{task: t, run: run, err: err, unknown: unknown}
			}
			run.ConversationReason = "conversation_gone"
			run.QuestionChecks = checkBatch{}
			c.host.Logf("task %s into its conversation %s: %v; starting a new one", t.ID, textfmt.Short(t.RunSessionID), err)
		}
	}
	text := TaskPrompt(t, due, now, loc, manual, kb, false)
	// A newly created conversation has no pre-send transcript. Its first terminal item therefore differs from this
	// empty baseline even when the turn fails before startConversation returns.
	dispatch.baseline = scheduledrun.NewConversationBaseline()
	if err := dispatch.check(ctx); err != nil {
		return taskAttemptResult{err: err, handled: true}
	}
	sess, unknown, err := c.startScheduledConversation(ctx, t, briefingSnapshot, text, ex, clean, canNameSession, dispatch)
	if err != nil {
		c.host.Logf("task %s: %v", t.ID, err)
		return taskAttemptResult{task: t, run: run, err: err, unknown: unknown}
	}
	model.releaseProbe = nil // the node accepted the turn
	run.MachineID, run.SessionID = sess.MachineID, sess.SessionID
	c.host.Logf("task %s ran %s after its time (new conversation %s, kept for the next runs)", t.ID, lateness(due, time.Now()), textfmt.Short(sess.SessionID))
	if fallback == nil {
		c.AdoptConversation(t.ID, t.Visitor, sess.MachineID, sess.SessionID, sess.Launcher, ex)
	}
	workout.Keep(assistantwire.SessionRef{MachineID: sess.MachineID, SessionID: sess.SessionID}, run.ConversationReason == "source_unavailable")
	c.host.TitleFixed(sess.MachineID, sess.SessionID, time.Now(), t.Label()) // "MMDD | scheduled | task name", the same for every run in it
	var m *assistantwire.Device
	if d, ok := c.host.Device(ctx, sess.MachineID); ok {
		m = &d
	}
	startRun(m)
	return taskAttemptResult{sess: sess, handled: true}
}
