package schedule

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/schedulebackoff"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	defaultScriptManagerID = "persona-assistant"
	scriptCallGrace        = 5 * time.Second
	defaultScriptCardWait  = 5 * time.Minute
)

var (
	errScriptApprovalRequired = i18n.Err("assistant-schedule.script_approval_required")
	errScriptManualDenied     = i18n.Err("assistant-schedule.script_manual_denied")
	errScriptNodeUnsupported  = i18n.Err("assistant-schedule.script_node_unsupported")
	errScriptOutputOverflow   = i18n.Err("assistant-schedule.script_output_overflow")
	errScriptUnknownOutcome   = i18n.Err("assistant-schedule.script_unknown_outcome")
	errScriptConsumerMissing  = errors.New("scheduled script consumer is not registered")
)

func checkScriptTask(t *Task) error {
	if t.Script == nil || !t.Script.Valid() {
		return errUnsupportedTaskMode
	}
	if strings.TrimSpace(t.Title) == "" {
		return i18n.Err("assistant-schedule.daily_title")
	}
	machine := string(t.Script.Program.MachineID)
	if t.ExecutionMachineID == "" {
		t.ExecutionMachineID = machine
	}
	if t.ExecutionMachineID != machine {
		return errScriptApprovalRequired
	}
	if t.Cwd == "" {
		t.Cwd = t.Script.Program.Directory
	}
	if t.Cwd != t.Script.Program.Directory {
		return errScriptApprovalRequired
	}
	// Native script tasks never carry Agent conversation, prompt, model, or run_if state.
	if t.Prompt != "" || t.PromptSelections || t.SessionID != "" || t.RunSessionID != "" ||
		t.RunMachineID != "" || t.RunLauncher != "" || t.Launcher != "" || t.Model != "" ||
		t.Effort != "" || t.Tier != "" || t.PermissionMode != "" || t.Facts || t.Report ||
		t.PageID != "" || t.RunIf != nil || t.WakeOn != nil || t.StartGrant != nil ||
		t.FreshEachRun || t.WorkoutID != "" || t.Delivery != nil || t.Inbox != InboxOff ||
		t.TodoID != "" {
		return errUnsupportedTaskMode
	}
	t.Script.Program.Args = slices.Clone(t.Script.Program.Args)
	return nil
}

func (c *Component) managerScopeID() string {
	return cmp.Or(strings.TrimSpace(c.scriptManagerID), defaultScriptManagerID)
}

func (c *Component) scriptCapableOn(machine string) bool {
	return machine != "" && c.scriptNodeCapable != nil && c.scriptNodeCapable(machine)
}

func (c *Component) lookupScriptConsumer(name string) (func(ctx context.Context, owner, taskID, runID string, payload json.RawMessage) (string, error), bool) {
	c.scriptConsumersMu.RLock()
	defer c.scriptConsumersMu.RUnlock()
	fn, ok := c.scriptConsumers[name]
	return fn, ok && fn != nil
}

// scriptCadenceDigest binds every schedule-cadence field that governs when and
// where a script runs while excluding volatile runtime timestamps (LastRun,
// interval At advances, LastStatus, backoff counters).
func scriptCadenceDigest(t Task) string {
	var onceAt time.Time
	if t.Repeat == RepeatOnce {
		onceAt = t.At.UTC()
	}
	raw, _ := json.Marshal(struct {
		Repeat         string    `json:"repeat"`
		Time           string    `json:"time,omitempty"`
		Weekdays       []int     `json:"weekdays,omitempty"`
		EveryMinutes   int       `json:"every_minutes,omitempty"`
		Cron           string    `json:"cron,omitempty"`
		At             time.Time `json:"at,omitzero"`
		Until          time.Time `json:"until,omitzero"`
		CatchUpMinutes int       `json:"catch_up_window_minutes,omitempty"`
		Space          string    `json:"space,omitempty"`
	}{
		Repeat:         t.Repeat,
		Time:           t.Time,
		Weekdays:       t.Weekdays,
		EveryMinutes:   t.EveryMinutes,
		Cron:           t.Cron,
		At:             onceAt,
		Until:          t.Until.UTC(),
		CatchUpMinutes: t.CatchUpMinutes,
		Space:          t.Space,
	})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (c *Component) scriptScopeFor(t Task) (scriptScope, bool) {
	if !t.scriptMode() || t.Script == nil || t.ID == "" {
		return scriptScope{}, false
	}
	if t.ExecutionMachineID == "" || t.ExecutionMachineID != string(t.Script.Program.MachineID) {
		return scriptScope{}, false
	}
	if t.Cwd != "" && t.Cwd != t.Script.Program.Directory {
		return scriptScope{}, false
	}
	spec := *t.Script
	spec.Program.Args = slices.Clone(spec.Program.Args)
	scope := scriptScope{
		Manager:     c.managerScopeID(),
		TaskID:      t.ID,
		Definition:  scriptCadenceDigest(t),
		Generation:  spec.Generation,
		Owner:       spec.Owner,
		Consumer:    spec.Consumer,
		AllowManual: spec.AllowManual,
		EventSource: spec.EventSource,
		Manifest:    spec.Manifest,
		Program:     spec.Program,
	}
	return scope, scope.valid()
}

// AuthorizeScriptTask validates a native Mode="script" task, presents an
// owner-only immutable content review card through Host.Ask, binds the owner's
// direct decision to the canonical scriptScope digest, and persists the task.
func (c *Component) AuthorizeScriptTask(ctx context.Context, callerMachine, callerSession string, draft Task) (Task, error) {
	if c.host == nil {
		return Task{}, errUnsupportedTaskMode
	}
	now := c.scheduleNow().UTC()
	draft.Mode = proto.TaskModeScript
	if draft.ID == "" {
		draft.ID = "task_" + randomHex(4)
		draft.CreatedAt = now
	}
	if draft.Script != nil {
		cloned := *draft.Script
		cloned.Program.Args = slices.Clone(draft.Script.Program.Args)
		// Callers can never supply or carry over an approval digest.
		cloned.Approval = nil
		draft.Script = &cloned
	}
	if err := CheckTask(&draft, now); err != nil {
		return Task{}, err
	}
	machine := draft.ExecutionMachineID
	if !c.scriptCapableOn(machine) {
		return Task{}, errScriptNodeUnsupported
	}
	if draft.Script.Program.Output == proto.ScriptJSON {
		if _, ok := c.lookupScriptConsumer(draft.Script.Consumer); !ok {
			return Task{}, errScriptConsumerMissing
		}
	}

	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return Task{}, err
	}
	var prev Task
	var prevExists bool
	var nextGen uint64 = 1
	if i := sc.IndexLocked(draft.ID); i >= 0 {
		prev = sc.Tasks[i]
		prevExists = true
		if prev.hasModuleOwner() {
			sc.Mu.Unlock()
			return Task{}, ErrOwnedTask
		}
		if !prev.scriptMode() {
			sc.Mu.Unlock()
			return Task{}, errUnsupportedTaskMode
		}
		if prev.Script != nil {
			nextGen = prev.Script.Generation + 1
		}
	}
	sc.Mu.Unlock()

	draft.Script.Generation = nextGen
	scope, ok := c.scriptScopeFor(draft)
	if !ok {
		return Task{}, errScriptApprovalRequired
	}
	cardID := "ix_" + randomHex(6)
	waitFor := c.host.SettingCardWait()
	if waitFor <= 0 {
		waitFor = defaultScriptCardWait
	}
	expiresAt := now.Add(waitFor)
	challenge, ok := prepareScriptReview(scope, cardID, expiresAt)
	if !ok {
		return Task{}, errScriptApprovalRequired
	}
	summary := i18n.T(c.host.Lang(ctx), "assistant-schedule.script_review_summary", i18n.Args{
		"title":     draft.LabelIn(c.host.Lang(ctx)),
		"machine":   machine,
		"directory": draft.Script.Program.Directory,
		"output":    draft.Script.Program.Output,
	})
	answer, err := c.host.Ask(ctx, proto.Interaction{
		ID:            cardID,
		MachineID:     callerMachine,
		SessionID:     callerSession,
		Kind:          proto.IxPermission,
		ToolName:      proto.ScheduledScriptApprovalTool,
		ToolInput:     challenge.review,
		SessionTitle:  "Persona",
		DecisionClass: proto.DecisionInPerson,
		OwnerProposal: true,
		Summary:       summary,
		CreatedAt:     now,
		ExpiresAt:     expiresAt,
	})
	if err != nil {
		return Task{}, err
	}
	decisionAt := c.scheduleNow().UTC()
	grant, ok := challenge.approve(cardID, answer, decisionAt)
	if !ok {
		return Task{}, errScriptApprovalRequired
	}
	draft.Script.Approval = &proto.ScheduledScriptApproval{
		Digest:     grant.hex(),
		CardID:     wireids.InteractionID(cardID),
		ApprovedAt: decisionAt,
	}

	sc, err = c.LockedSchedule(ctx)
	if err != nil {
		return Task{}, err
	}
	tasks := slices.Clone(sc.Tasks)
	i := sc.IndexLocked(draft.ID)
	if prevExists {
		if i < 0 || sc.Tasks[i].hasModuleOwner() || !sc.Tasks[i].scriptMode() {
			sc.Mu.Unlock()
			return Task{}, errTaskEditGone
		}
		var currentGen uint64
		if sc.Tasks[i].Script != nil {
			currentGen = sc.Tasks[i].Script.Generation
		}
		if currentGen+1 != nextGen {
			sc.Mu.Unlock()
			return Task{}, ErrScheduleCASConflict
		}
		Rearm(sc.Tasks[i], &draft, decisionAt)
		tasks[i] = draft
	} else {
		if i >= 0 {
			sc.Mu.Unlock()
			return Task{}, ErrScheduleCASConflict
		}
		Rearm(Task{}, &draft, decisionAt)
		tasks = append(tasks, draft)
	}
	if err := c.SaveLocked(sc, tasks); err != nil {
		sc.Mu.Unlock()
		return Task{}, err
	}
	sc.Mu.Unlock()
	c.BroadcastSchedule()
	return draft, nil
}

// runScriptTaskOnce executes a Mode="script" scheduled task strictly without
// touching models, quotas, knowledge base, briefings, or Agent sessions on
// either success or failure paths.
func (c *Component) runScriptTaskOnce(t Task, due, now time.Time, manual, retried bool, dispatch *scheduledDispatchTracker) taskAttemptResult {
	if c.host == nil || t.Script == nil {
		return taskAttemptResult{task: t, err: errUnsupportedTaskMode, handled: true}
	}
	baseCtx := c.host.RunCtx()
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	if dispatch != nil && dispatch.ctx != nil {
		baseCtx = dispatch.ctx
	}
	runAt := c.scheduleNow().UTC()
	if !now.IsZero() && runAt.Before(now.UTC()) {
		runAt = now.UTC()
	}
	run := ScheduleRun{
		ID:         "run_" + randomHex(12),
		Kind:       t.Kind(),
		RefID:      t.ID,
		Title:      t.Label(),
		Due:        due.UTC(),
		At:         runAt,
		Manual:     manual,
		Retried:    retried,
		Status:     RunOK,
		Of:         now.UTC(),
		SpaceAtRun: new(t.Space),
	}
	if !c.sched.Begin(t.ID) {
		return taskAttemptResult{task: t, err: c.SkipRun(run, ErrTaskBusy), handled: true}
	}
	defer c.sched.End(t.ID)

	if err := dispatch.check(baseCtx); err != nil {
		return taskAttemptResult{task: t, run: run, err: err, handled: true}
	}

	// Reload the authoritative persisted task before validating its immutable grant.
	cur := t
	if sc, err := c.LockedSchedule(baseCtx); err == nil {
		if i := sc.IndexLocked(t.ID); i >= 0 {
			cur = sc.Tasks[i]
		} else {
			sc.Mu.Unlock()
			return taskAttemptResult{task: t, run: run, err: errOccurrenceCancelled, handled: true}
		}
		sc.Mu.Unlock()
	} else {
		return c.settleScriptOutcome(cur, run, err, false, "")
	}

	if !cur.scriptMode() || cur.Script == nil {
		return c.settleScriptOutcome(cur, run, errUnsupportedTaskMode, false, "")
	}
	if err := checkScriptTask(&cur); err != nil {
		return c.settleScriptOutcome(cur, run, err, false, "")
	}
	machine := cur.ExecutionMachineID
	run.MachineID = machine

	if manual && !cur.Script.AllowManual {
		return c.settleScriptOutcome(cur, run, errScriptManualDenied, false, "")
	}
	if cur.Script.Approval == nil {
		return c.settleScriptOutcome(cur, run, errScriptApprovalRequired, false, "")
	}
	grant, ok := parseScriptGrant(cur.Script.Approval.Digest)
	if !ok {
		return c.settleScriptOutcome(cur, run, errScriptApprovalRequired, false, "")
	}
	scope, ok := c.scriptScopeFor(cur)
	if !ok {
		return c.settleScriptOutcome(cur, run, errScriptApprovalRequired, false, "")
	}

	// Refuse incompatible or offline nodes before any RPC is attempted.
	d, found, devErr := c.lookupDevice(baseCtx, machine)
	if devErr != nil {
		return c.settleScriptOutcome(cur, run, deviceInventoryErr(devErr), false, "")
	}
	if !found || !d.Online {
		return c.settleScriptOutcome(cur, run, i18n.Err("assistant-schedule.execution_offline"), false, "")
	}
	capable := c.scriptCapableOn(machine)
	if !capable {
		return c.settleScriptOutcome(cur, run, errScriptNodeUnsupported, false, "")
	}
	program, ok := grant.program(scope, machine, capable, manual)
	if !ok {
		return c.settleScriptOutcome(cur, run, errScriptApprovalRequired, false, "")
	}

	var consumer func(ctx context.Context, owner, taskID, runID string, payload json.RawMessage) (string, error)
	if program.Output == proto.ScriptJSON {
		consumer, ok = c.lookupScriptConsumer(cur.Script.Consumer)
		if !ok {
			return c.settleScriptOutcome(cur, run, errScriptConsumerMissing, false, "")
		}
	}

	if err := dispatch.check(baseCtx); err != nil {
		return taskAttemptResult{task: cur, run: run, err: err, handled: true}
	}

	callCtx, cancel := context.WithTimeout(baseCtx, time.Duration(program.TimeoutSeconds)*time.Second+scriptCallGrace)
	defer cancel()
	call := c.host.Call
	if c.host.NodeLayer() {
		call = c.host.NodeCall
	}
	var result proto.ScheduledScriptResult
	if err := call(callCtx, machine, proto.MethodScheduledScript, program, &result); err != nil {
		outErr, unknown := classifyScriptCallError(baseCtx, callCtx, err, c.host.SendUnknown)
		return c.settleScriptOutcome(cur, run, outErr, unknown, "")
	}

	if !result.Completed || result.ExitCode == nil {
		return c.settleScriptOutcome(cur, run, errScriptUnknownOutcome, true, "")
	}
	if result.Overflow || len(result.Stdout) > proto.ScriptOutputLimit {
		return c.settleScriptOutcome(cur, run, errScriptOutputOverflow, false, "")
	}
	if *result.ExitCode != 0 {
		return c.settleScriptOutcome(cur, run, fmt.Errorf("scheduled script exited with code %d", *result.ExitCode), false, "")
	}
	payload, err := scriptArtifact(program.Output, result)
	if err != nil {
		return c.settleScriptOutcome(cur, run, err, false, "")
	}

	var receipt string
	if program.Output == proto.ScriptJSON {
		receipt, err = consumer(baseCtx, cur.Script.Owner, cur.ID, run.ID, payload)
		if err != nil {
			return c.settleScriptOutcome(cur, run, err, false, "")
		}
	}
	return c.settleScriptOutcome(cur, run, nil, false, strings.TrimSpace(receipt))
}

func classifyScriptCallError(baseCtx, callCtx context.Context, err error, sendUnknown func(error) bool) (error, bool) {
	if errors.Is(err, rpc.ErrNotSent) || errors.Is(err, apierr.ErrOffline) {
		return err, false
	}
	if nodeOutdated(err) {
		return errScriptNodeUnsupported, false
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		switch re.Message {
		case "scheduled script completion unknown":
			return errScriptUnknownOutcome, true
		case context.DeadlineExceeded.Error():
			return context.DeadlineExceeded, false
		case context.Canceled.Error():
			return context.Canceled, false
		default:
			return err, false
		}
	}
	if baseCtx.Err() != nil {
		return baseCtx.Err(), true
	}
	if callCtx.Err() != nil || (sendUnknown != nil && sendUnknown(err)) {
		return errScriptUnknownOutcome, true
	}
	return err, true
}

func (c *Component) settleScriptOutcome(t Task, run ScheduleRun, err error, unknown bool, summary string) taskAttemptResult {
	completedAt := c.scheduleNow().UTC()
	if err == nil {
		run.Status = RunOK
		run.Phase = assistantwire.ScheduleSucceeded
		run.CompletedAt = completedAt
		run.Summary = summary
		run.Error = ""
		run.DeliveryUnknown = false
	} else {
		run.Status = RunFailed
		run.Error = err.Error()
		run.DeliveryUnknown = unknown
		if unknown {
			run.Phase = assistantwire.ScheduleUnconfirmed
		} else {
			run.Phase = assistantwire.ScheduleFailed
		}
	}
	c.recordDispatchRun(run)
	return taskAttemptResult{task: t, run: run, err: err, unknown: unknown, handled: true}
}

func (c *Component) recordDispatchRun(r ScheduleRun) {
	if r.ID == "" {
		r.ID = "run_" + randomHex(12)
	}
	sc, err := c.LockedSchedule(context.Background())
	if err != nil {
		c.host.Logf("schedule script run %s not recorded: %v", r.RefID, err)
		return
	}
	sc.Runs = append(sc.Runs, r)
	sc.Runs = trimRuns(sc.Runs, sc.Tasks)
	if i := sc.IndexLocked(r.RefID); i >= 0 && (r.Of.IsZero() || !sc.Tasks[i].LastRun.After(r.Of)) {
		task := &sc.Tasks[i]
		task.ended(r.Status, r.Error, r.Of)
		task.LastPhase = r.Phase
		if r.Status == RunOK {
			schedulebackoff.Reset(&task.DeterministicFails, &task.FailureBackoffUntil)
		}
	}
	if err := c.saveRunStateLocked(sc); err != nil {
		c.host.Logf("save schedule script run: %v", err)
	}
	sc.Mu.Unlock()
	c.host.SnapshotOld()
	c.BroadcastSchedule()
}
