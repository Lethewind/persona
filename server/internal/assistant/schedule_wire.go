package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/briefingadapt"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/proto"
)

// The scheduler reaches the rest of the assistant through its Host (#23799). The root pairs data from sibling
// components, such as a workout report and the Health conversation for the day the workout started.

// schedule is the Service's schedule component (internal/assistant/schedule). A Service gets it at its first use, a
// Service a test builds as a literal too, with the empty books the Service's own fields had before the move (#23799).
func (s *Service) schedule() *schedule.Component {
	if c := s.backgroundComponents.schedule.Load(); c != nil {
		return c
	}
	c := schedule.NewWithFeatures(scheduleHost{s, s, s, s, s}, scheduleBriefing{s}, s.pageRoutine(), s.pushRoutine)
	c.SetParkWake(s.listParkWakeOns, s.applyParkWakeOn)
	c.SetFleetAutonomy(
		func(ctx context.Context, callerMachine, callerSession, targetMachine string) bool {
			_, historyOK := s.fleetStore().(resolvedInteractionInserter)
			return historyOK && s.trustedInternalCaller(ctx, callerMachine, callerSession) && s.confirmedFleetMachine(ctx, targetMachine)
		},
		func(ctx context.Context, machine, session, toolName, op, setting, summary string, before, after json.RawMessage, restoreTool string, restoreArgs json.RawMessage, save func(context.Context) error) error {
			return s.auditFleetAutonomy(ctx, machine, session, toolName, op, setting, summary, before, after, restoreTool, restoreArgs, proto.DecisionDirection, save)
		},
	)
	s.backgroundComponents.schedule.CompareAndSwap(nil, c)
	return s.backgroundComponents.schedule.Load()
}

// scheduleHost is the schedule component's Host: the Service it forwards to, held in a field (platform_host.go says
// why).
type scheduleHost struct {
	platform.Base
	platform.Routes
	platform.SessionLookup
	platform.Request
	s *Service
}

var _ schedule.Host = scheduleHost{}
var _ schedule.ConclusionRelayHost = scheduleHost{}
var _ schedule.LauncherFallbackHost = scheduleHost{}

func (h scheduleHost) ActiveExternalWatchWake(machine string, session string, now time.Time) (assistantwire.ExternalWatchID, bool) {
	mark, ok := h.s.activeExternalWatchWake(machine, session, now)
	return mark.watchID, ok
}

func (h scheduleHost) ArmFanoutWake(w schedule.DelayedWait, persisted bool) {
	h.s.armFanoutWake(w, persisted)
}

func (h scheduleHost) ArmReceiptRecheck(w schedule.DelayedWait, persisted bool) {
	h.s.armReceiptRecheck(w, persisted)
}

func (h scheduleHost) Ask(ctx context.Context, ix proto.Interaction) (proto.Resolution, error) {
	if r, ok := h.s.tryAutonomousRoutineCheck(ctx, ix); ok {
		return r, nil
	}
	return h.s.ask(ctx, ix)
}

func (h scheduleHost) ClearConversationOriginDevice(sid string) {
	h.s.clearConversationOriginDevice(sid)
}

func (h scheduleHost) ConfirmOutboundOrErr(ctx context.Context, machine string, self string, targetMachine string, targetSession string, tool string, text string, summary string, args json.RawMessage, nothing string) error {
	return h.s.confirmOutboundOrErr(ctx, machine, self, targetMachine, targetSession, tool, text, summary, args, nothing)
}

func (h scheduleHost) CrossSpaceDenied(ctx context.Context, callerSpace string, targetSpace string) bool {
	return h.s.crossSpaceDenied(ctx, callerSpace, targetSpace)
}

func (h scheduleHost) DefaultPermissionMode(ctx context.Context) string {
	return h.s.defaultPermissionMode(ctx)
}

func (h scheduleHost) DeviceWithErr(ctx context.Context, id string) (assistantwire.Device, bool, error) {
	return h.s.deviceWithErr(ctx, id)
}

func (h scheduleHost) DirectionClearInProgress(ctx context.Context, machine string, id string) bool {
	return h.s.logicalHistory().DirectionClearInProgress(ctx, machine, id)
}

func (h scheduleHost) DirectionTaskPrompt(ctx context.Context, t schedule.Task, due time.Time, now time.Time, loc *time.Location, manual bool, kb bool) string {
	return h.s.directionTaskPrompt(ctx, t, due, now, loc, manual, kb)
}

func (h scheduleHost) EnsureFanoutLoaded(ctx context.Context) { h.s.ensureFanoutLoaded(ctx) }

func (h scheduleHost) ExitRedact(ctx context.Context, text string, sid string, space string) bool {
	return h.s.exitRedact(ctx, text, sid, space)
}

func (h scheduleHost) FanoutSenderWindow(sender string, now time.Time) map[string]time.Time {
	return h.s.fanoutSenderWindow(sender, now)
}

func (h scheduleHost) GateRun(ctx context.Context, t schedule.Task) error { return h.s.gateRun(ctx, t) }

func (h scheduleHost) HandedOver(id string) bool { return h.s.handedOver(id) }

func (h scheduleHost) HumanSentFirst(session string, text string, line string) bool {
	return h.s.humanSentFirst(session, text, line)
}

func (h scheduleHost) HumanSentHas(session string, id string, text string, picture bool, line string) bool {
	return h.s.humanSentHas(session, id, text, picture, line)
}

func (h scheduleHost) IsGuest(ctx context.Context, machine string, session string) bool {
	return h.s.isGuest(ctx, machine, session)
}

func (h scheduleHost) IsInboxAgent(sessionID string) bool { return h.s.isInboxAgent(sessionID) }

func (h scheduleHost) IsInboxModelCall(ctx context.Context, machine string, session string, originHint string) bool {
	return h.s.isInboxModelCall(ctx, machine, session, originHint)
}

func (h scheduleHost) IsInternalScheduleCaller(ctx context.Context, machine string, session string) bool {
	return h.s.notifyGate().IsInternalScheduleCaller(ctx, machine, session)
}

func (h scheduleHost) IsStopping() bool { return h.s.isStopping() }

func (h scheduleHost) KeepNoticeLater(to string, src string, title string, text string) (int, bool) {
	return h.s.keepNoticeLater(to, src, title, text)
}

func (h scheduleHost) KeepWorkoutReceipt(ctx context.Context, t schedule.Task) error {
	return h.s.workouts().KeepReceipt(ctx, t)
}

func (h scheduleHost) KnownMain(ctx context.Context) (string, bool) { return h.s.knownMain(ctx) }

func (h scheduleHost) SchedulesPaused(ctx context.Context) bool {
	v, _ := h.s.settingsLastGood(ctx)
	return schedulesPausedOf(v)
}

func (h scheduleHost) LastTurnItems(ctx context.Context, machine string, sid string) ([]proto.Item, bool) {
	return h.s.lastTurnItems(ctx, machine, sid)
}

func (h scheduleHost) PageRoutineRunEvidence(ctx context.Context, task schedule.Task, run schedule.ScheduleRun) (string, db.AssistantPageWriter, time.Time, int64) {
	run.MachineID = h.s.canonical(run.MachineID)
	task.RunMachineID = h.s.canonical(task.RunMachineID)
	return h.s.schedule().PageRoutineRunEvidence(ctx, task, run)
}

func (h scheduleHost) PageRoutineRunStore() schedule.PageRoutineRunStore {
	store, _ := h.s.viewsComp().PageStore()
	return store
}

func (h scheduleHost) LoadWork(ctx context.Context) bool { return h.s.loadWork(ctx) }

func (h scheduleHost) MachineFallbackScheduleMachine(ctx context.Context, defMachine string, now time.Time) string {
	return h.s.machineFallbackScheduleMachine(ctx, defMachine, now)
}

func (h scheduleHost) ManagerCardsOf(machine string, id string) (int, bool) {
	return h.s.managerCardsOf(machine, id)
}

func (h scheduleHost) ManagerOriginDecision(ctx context.Context, machine string, session string, startOrigin string, newConversation bool) (string, bool) {
	return h.s.managerOriginDecision(ctx, machine, session, startOrigin, newConversation)
}

func (h scheduleHost) MissingAssistantMachine(ctx context.Context) error {
	return h.s.missingAssistantMachine(ctx)
}

func (h scheduleHost) OwnerFindingDropRequest(r *http.Request) bool {
	return ownerFindingDropRequest(r)
}

func (h scheduleHost) Models() *models.Component { return h.s.models() }

func (h scheduleHost) Muted(machineID string, sessionID string) bool {
	return h.s.muted(machineID, sessionID)
}

func (h scheduleHost) NodeCall(ctx context.Context, machine string, method string, params any, out any) error {
	return h.s.nodeCall(ctx, machine, method, params, out)
}

func (h scheduleHost) NodeLayer() bool { return h.s.nodeLayer() }

func (h scheduleHost) NoteAsked(session string) { h.s.noteAsked(session) }

func (h scheduleHost) NoteReportTurn(session string) { h.s.noteReportTurn(session) }

func (h scheduleHost) ObserveStoreWriteErr(err error) { h.s.observeStoreWriteErr(err) }

func (h scheduleHost) OwnQuestionOut(machine string, id string) bool {
	return h.s.ownQuestionOut(machine, id)
}

func (h scheduleHost) OwnerHold(now time.Time) func(schedule.Task, time.Time) time.Duration {
	present := h.s.ownersPresent(now)
	limits := h.s.relays.timings()
	return func(task schedule.Task, due time.Time) time.Duration { return limits.runHold(present, task, due, now) }
}

func (h scheduleHost) PrepareSpace(ctx context.Context, machine string, space string) (string, error) {
	return h.s.prepareSpace(ctx, machine, space)
}

func (h scheduleHost) PrepareWorkoutRun(ctx context.Context, t schedule.Task) (schedule.Task, schedule.WorkoutRouting, error) {
	t, day := h.s.workouts().PromptNow(ctx, t)
	return h.s.healthTell().RouteWorkout(ctx, t, day)
}

func (h scheduleHost) PublishSessions(machine string) { h.s.publishSessions(machine) }

func (h scheduleHost) QuietRow(c proto.Session) func(proto.Session) bool { return h.s.quietRow(c) }

func (h scheduleHost) QuietRowAt(rev int64, seen time.Time) func(proto.Session) bool {
	return h.s.quietRowAt(rev, seen)
}

func (h scheduleHost) RaiseScheduledTodo(ctx context.Context, task schedule.Task, run schedule.ScheduleRun, result schedule.ScheduleTodoAssessment) (schedule.ScheduleTodoProgress, bool) {
	return h.s.raiseScheduledTodo(ctx, task, run, result)
}

func (h scheduleHost) RedactedNotice(ctx context.Context, l i18n.Lang, space string) (string, string) {
	return h.s.redactedNotice(ctx, l, space)
}

func (h scheduleHost) RetargetFormerMainTask(ctx context.Context, t *schedule.Task, run *schedule.ScheduleRun) {
	h.s.retargetFormerMainTask(ctx, t, run)
}

func (h scheduleHost) RunRetry() time.Duration { return h.s.runRetry }

func (h scheduleHost) SpaceDisabled(space string) bool {
	return space == SpaceHealth && !h.s.healthOn()
}

func (h scheduleHost) ScheduleConclusionRelay(ctx context.Context) (string, *bool) {
	v, _ := h.s.settingsLastGood(ctx) // not settings: its hello would ask the nodes after every run
	return v.OrchestrationPolicy, v.ScheduleConclusionRelay
}
func (h scheduleHost) MainBackgroundToNotifications(ctx context.Context) bool {
	v, _ := h.s.settingsLastGood(ctx)
	return v.mainBackgroundToNotifications()
}

func (h scheduleHost) ConversationLink(ctx context.Context, machine, sid string) (string, string) {
	return h.s.openLink(ctx, machine, sid)
}

func (h scheduleHost) KeepConclusionLater(to, src, title, text, onceID string) (int, bool) {
	return h.s.keepRelayLater(to, relayMsg{From: src, FromTitle: title, Tool: src, Text: text, OnceID: onceID, At: time.Now().UTC()})
}

func (h scheduleHost) ScheduleLauncherFallback(ctx context.Context) (string, *bool) {
	v, _ := h.s.settingsLastGood(ctx) // not settings: its hello would ask the nodes on every failed run
	return v.OrchestrationPolicy, v.ScheduleLauncherFallback
}

func (h scheduleHost) FallbackLaunchers(ctx context.Context, tier, machine string) []assistantwire.ModelBinding {
	return h.s.schedule().FallbackLaunchers(ctx, tier, machine)
}

func (h scheduleHost) EscalateScheduleFailure(ctx context.Context, machine, session, title, text string) {
	a := inboxPostArgs{Title: title, Summary: text, Tier: TierAction, Reason: title}
	if _, err := h.s.postToInbox(ctx, machine, session, a, time.Now()); err != nil {
		h.s.logf("schedule escalation: Inbox row: %v", err)
	}
}

func (h scheduleHost) ScheduleFailureTarget(ctx context.Context, t schedule.Task) (string, bool) {
	return h.s.scheduleFailureTarget(ctx, t)
}

func (h scheduleHost) ScheduledTodoSnapshot(ctx context.Context, task schedule.Task, run schedule.ScheduleRun) (schedule.ScheduleTodoSnapshot, bool) {
	return h.s.scheduledTodoSnapshot(ctx, task, run)
}

func (h scheduleHost) ScheduledWake(id string, now time.Time) { h.s.scheduledWake(id, now) }

func (h scheduleHost) SelfSpace(ctx context.Context, self string) (string, bool) {
	return h.s.selfSpace(ctx, self)
}

func (h scheduleHost) SendModel(ctx context.Context, machine string, sid string, p map[string]any, lang i18n.Lang) error {
	return h.s.sendModel(ctx, machine, sid, p, lang)
}

func (h scheduleHost) SettingsMachineID(ctx context.Context) string {
	return h.s.settingsMachineID(ctx)
}

func (h scheduleHost) SignalScheduledTodoSaveFailed(task schedule.Task, run schedule.ScheduleRun, detail string) {
	h.s.signalScheduledTodoSaveFailed(task, run, detail)
}

func (h scheduleHost) SkillCatalogFor(ctx context.Context, machine string, sid string, params map[string]any) (assistantskills.Catalog, error) {
	return h.s.skillCatalogFor(ctx, machine, sid, params)
}

func (h scheduleHost) SkillOwner() string { return h.s.skillOwner() }

func (h scheduleHost) SnapshotOld() { h.s.snapshotOld() }

func (h scheduleHost) SpaceCwd(ctx context.Context, d Device, space string) string {
	return h.s.spaceCwd(ctx, d, space)
}

func (h scheduleHost) CheckSpaceTaskCwd(ctx context.Context, machine, space, cwd string) error {
	return h.s.checkSpaceTaskCwd(ctx, machine, space, cwd)
}

func (h scheduleHost) StartTaskConversation(ctx context.Context, t schedule.Task, text string, ex schedule.TaskExecution, newSessionID string) (proto.Session, error) {
	return h.s.startTaskConversation(ctx, t, text, ex, newSessionID)
}

// PageRoutineRunRecorded finalizes a pending startup grant after the initial durable run record exists.
func (h scheduleHost) PageRoutineRunRecorded(ctx context.Context, routine, runID, machine, session string) {
	h.s.pageRoutineRunRecorded(ctx, routine, runID, machine, session)
}

func (h scheduleHost) StoreInstalled() bool { return h.s.storeInstalled() }

func (h scheduleHost) TaskKnowledge(ctx context.Context) (string, bool) {
	if !h.s.kbReady(ctx) {
		return "", false
	}
	return h.s.knowledge.Dir(), true
}

func (h scheduleHost) TaskOwnOrigin(ctx context.Context, t schedule.Task) bool {
	return h.s.taskOwnOrigin(ctx, t)
}

func (h scheduleHost) TitleFixed(machine, id string, started time.Time, topic string) {
	h.s.titleFixed(machine, id, started, titleTask, topic)
}

func (h scheduleHost) TransientTriageOn(ctx context.Context) bool { return h.s.transientTriageOn(ctx) }

func (h scheduleHost) UserOpened(ctx context.Context, id string) bool { return h.s.userOpened(ctx, id) }

func (h scheduleHost) ValidateScheduleTodo(ctx context.Context, self string, id *string) error {
	return h.s.validateScheduleTodo(ctx, self, id)
}

func (h scheduleHost) ValidateTaskSelections(ctx context.Context, machine string, sid string, params map[string]any, promptSelections bool) error {
	return h.s.validateTaskSelections(ctx, machine, sid, params, promptSelections)
}

func (h scheduleHost) WaitKey(machine string, session string, c proto.Session) string {
	return h.s.waitKey(machine, session, c)
}

func (h scheduleHost) WaitPreparedCard(ctx context.Context, ix proto.Interaction, op approvalops.Operation) (approvalops.Outcome, error) {
	return h.s.waitPreparedCard(ctx, ix, op)
}

func (h scheduleHost) WorkEntry(k [2]string) (db.SessionWork, bool) { return h.s.workEntry(k) }

// The root's rules and shared constants the schedule asks for (schedule.map's c.host ident lines).
func (scheduleHost) AgentState(sess proto.Session, seenAt time.Time) string {
	return agentState(sess, seenAt)
}
func (scheduleHost) NewGuestSessionID() string { return newGuestSessionID() }
func (scheduleHost) NextFanoutSlot(actual map[string]time.Time, waits []schedule.DelayedWait, sender, excludeID string, beforeAt, now time.Time) time.Time {
	return nextFanoutSlot(actual, waits, sender, excludeID, beforeAt, now)
}
func (scheduleHost) SameTurn(c proto.Session, turnAt time.Time) bool { return sameTurn(c, turnAt) }
func (scheduleHost) SendUnknown(err error) bool                      { return sendUnknown(err) }
func (scheduleHost) StateWithBackground(host string, sess proto.Session) (string, bool) {
	return stateWithBackground(host, sess)
}
func (scheduleHost) WithTaskViewMemo(ctx context.Context) context.Context {
	return withTaskViewMemo(ctx)
}
func (scheduleHost) SettingCardWait() time.Duration { return settingCardWait }
func (scheduleHost) ErrNotReady() error             { return errNotReady }

// managerCardsOf is how many cards the fleet holds for machine's session id; only is false when one of them is not a
// managerOwnedQuestion.
func (s *Service) managerCardsOf(machine, id string) (n int, only bool) {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	for _, p := range s.fleet.interactions {
		if p.ix.MachineID != machine || p.ix.SessionID != id {
			continue
		}
		if !managerOwnedQuestion(p.ix) {
			return 0, false
		}
		n++
	}
	return n, true
}

// ownQuestionOut: a card the conversation raised through the manager's own tools (ask_user, a confirmation) is out.
// The snapshot puts it among the fleet's cards a moment later; one listed there already reads busy all the same.
func (s *Service) ownQuestionOut(machine, id string) bool {
	s.questions.mu.Lock()
	defer s.questions.mu.Unlock()
	for _, q := range s.questions.m {
		if q != nil && q.ix.SessionID == id && (q.ix.MachineID == "" || q.ix.MachineID == machine) {
			return true
		}
	}
	return false
}

// waitKey names the wait session is in: the cards it waits on (their ids), else when it entered the state it is in.
// A card answered and a new one raised is another wait.
func (s *Service) waitKey(machine, session string, c proto.Session) string {
	local := s.fleetOn() && machine != DeviceAll // as localFleetDeviceCall handles session.get
	if local && c.MachineID != "" {
		machine = c.MachineID // the returned row uses the canonical machine id
	}
	s.fleet.mu.Lock()
	var ids []string
	for id, p := range s.fleet.interactions {
		if p.ix.SessionID == session {
			ids = append(ids, id)
		}
	}
	mk, marked := s.fleet.stateMarks.Get(machine, session)
	s.fleet.mu.Unlock()
	if len(ids) > 0 {
		slices.Sort(ids)
		return session + "|" + strings.Join(ids, ",")
	}
	// A local read can see a new wait before it is published. Its provisional time (or a mark for a different
	// state) would name a second wait once publication gives this one its time. A hub read already has a wire time.
	if local && (!marked || mk.State() != c.State) {
		return ""
	}
	at := c.StateSince
	if marked && !mk.At().IsZero() {
		at = mk.At()
	}
	return session + "|" + c.State + "@" + at.UTC().Format(time.RFC3339Nano)
}

// quietTaskTurn: session is a quiet task's own conversation whose turn may go unpushed now
// (assistantwire.QuietTaskFinish): the channels' mirror leaves it out, as the hub's finished push does.
func (s *Service) quietTaskTurn(ctx context.Context, machine, session string) bool {
	if s.meetingTurnNow(machine, session) { // a meeting's batch started it: a side exchange, mirrored nowhere (meeting_turns.go)
		return true
	}
	if end, ok := ctx.Value(supervisionEndKey{}).(supervisionEnd); ok && !end.hold.At.IsZero() {
		sess, ok := s.session(ctx, machine, session)
		return ok && assistantwire.SupervisedFinish(sess, true) && s.endedSupervisionMatches(ctx, session, end)
	}
	sess, ok := s.session(ctx, machine, session)
	if !ok {
		return false
	}
	if s.schedule().QuietScheduledInput(ctx, machine, sess) {
		return true
	}
	if _, quiet := s.schedule().QuietRunTurn(ctx, machine, sess); quiet { // nothing to report (schedule_quiet.go)
		return true
	}
	return s.schedule().QuietTaskOwnFinish(ctx, sess)
}

// knownMain is the main conversation's id, and whether the settings could be read to say: a read that failed is not
// "no main conversation" (savedSettings' zero value is that).
func (s *Service) knownMain(ctx context.Context) (string, bool) {
	v, ok := s.savedSettings(ctx)
	if !ok {
		return "", false
	}
	return s.effective(ctx, v).Main, true
}

func taskStartParams(t schedule.Task, text string, ex schedule.TaskExecution) startParams {
	return startParams{modelSource: modelhttp.Source{Role: "routine", Todo: t.TodoID, Routine: t.ID}, Text: text, Source: schedule.TaskMessageSource(t), PermissionMode: t.PermissionMode,
		Purpose: "task." + t.ID, Space: t.Space, Origin: OriginTask, OriginRef: t.ID, MachineID: ex.MachineID, Cwd: ex.Cwd,
		TaskExecution: true, LegacyTaskExecution: ex.LegacyCompatible, PromptSelections: t.PromptSelections, Visitor: t.Visitor, DMVisitor: t.DMVisitor,
		TaskModel: &ModelBinding{Provider: models.LauncherProvider(ex.Launcher), Model: ex.Model, Effort: ex.Effort, PermissionMode: ex.PermissionMode}}
}

// grantScheduleKind adds t's kind (trustKey, now that admission fixed the folder that runs) to schedule id's grant.
// Only startPlan's owner Start reaches here. A schedule that is gone or in the health space gets nothing.
func (s *Service) grantScheduleKind(ctx context.Context, id string, t PlanTask) {
	if t.ScheduleBasis == "" {
		return
	}
	s.schedule().GrantScheduleBasisKind(ctx, id, t.ScheduleBasis, trustKey(t))
}

// scheduleGrantCover is what the grant of t, whose round task_plan is called in, lets start without the card: nil when
// t has no live grant or the round is not clean.
func (s *Service) scheduleGrantCover(ctx context.Context, t schedule.Task, machine, session string) func(PlanTask) bool {
	have, ok := s.schedule().ScheduleGrantKinds(ctx, t, machine, session)
	if !ok {
		return nil
	}
	homes := s.trustHomes(ctx)
	return func(p PlanTask) bool {
		return !p.Readonly && (trustCovers(have, homes, trustKey(p)) || trustCovers(have, homes, trustFolderKey(p)))
	}
}

// startTaskConversation starts task t's run in a new conversation with text, as ex says it runs; newSessionID, when
// set, is the id the conversation is asked to take (a clean round's).
func (s *Service) startTaskConversation(ctx context.Context, t schedule.Task, text string, ex schedule.TaskExecution, newSessionID string) (proto.Session, error) {
	sp := taskStartParams(t, text, ex)
	sp.NewSessionID = newSessionID
	if text == "" {
		sp.Text, sp.Source = "", nil // a native thread is created before its first prompt; no provenance block yet
	}
	sess, err := s.startConversation(ctx, sp)
	if err != nil {
		return sess, err
	}
	// A briefing can create its native thread before sending any input.
	if sess.Agent == "codex" {
		s.agentNaming().NameCodexTask(sess, t.Label(), t.Title != "", s.cachedSpaceBlocked(runSpace(sess)))
	}
	return s.seedTaskConversationPick(ctx, sess, t, ex), nil
}

// Seed a new task chat from what actually ran so the composer and manual replies agree.
// The task's scheduled rounds keep their explicit binding. Never overwrite an existing pick.
func (s *Service) seedTaskConversationPick(ctx context.Context, sess proto.Session, t schedule.Task, ex schedule.TaskExecution) proto.Session {
	if sess.SessionID == "" || sess.MachineID == "" || sess.Launcher == "" || ex.Launcher == "" {
		return sess
	}
	explicit, err := s.schedule().HasOwnModel(ctx, t)
	if err != nil {
		s.logf("task %s: read its model record before seeding the conversation pick: %v", t.ID, err)
		return sess
	}
	if !explicit {
		return sess
	}
	if _, ok, err := s.models().ReadModelPick(ctx, sess.MachineID, sess.SessionID); err != nil {
		s.logf("task %s: read the conversation pick before seeding: %v", t.ID, err)
		return sess
	} else if ok {
		return sess
	}
	// Use the session's settled values rather than ex's asked ones: FinishModel may normalize an effort variant or
	// drop a model the launcher does not carry, and KeepStartPick only persists a pick that matches what ran. It also
	// stamps sess.ModelPick for the immediate push.
	s.models().KeepStartPick(ctx, &sess, sess.Launcher, sess.Model, sess.Effort, "", "", true)
	if sess.ModelPick == nil {
		s.logf("task %s: its start settled off the asked %s/%s; no conversation pick seeded", t.ID, ex.Launcher, ex.Model)
	}
	return sess
}

// callDevice makes a device call: through the logical conversation layer, the local fleet or the hub. It retries only
// the transport's explicit pre-delivery compatibility refusals of a task execution's call, which the schedule waits out
// (WaitTaskExecution). Everything before this point (model preparation, origin decisions and conversation bookkeeping)
// happens once, with the same request bytes.
func (s *Service) callDevice(ctx context.Context, call DeviceCall) (json.RawMessage, error) {
	once := func() (res json.RawMessage, err error) {
		var finish func(json.RawMessage, error)
		if devicewire.IsSessionStart(call.Method) {
			finish = s.beginPlacementBind(ctx, call.Device, call.Params)
			defer func() { finish(res, err) }()
		}
		var ok bool
		res, ok, err = s.logicalCall(ctx, call.Device, call.Method, call.Params)
		if !ok {
			if err = s.checkRoutedWake(ctx, call.Method); err != nil {
				return nil, err
			}
			res, err = roundbind.DoSend(ctx, func(fctx context.Context) (json.RawMessage, error) {
				if out, handled, derr := s.localFleetDeviceCall(fctx, call); handled {
					return out, derr
				}
				return s.hub.DeviceCall(fctx, call)
			})
		}
		return res, err
	}
	if !devicewire.TaskExecutionWaitEnabled(ctx) || !schedule.TaskExecutionRequest(call) {
		return once()
	}
	return s.schedule().WaitTaskExecution(ctx, call, once)
}

// isStopping: the assistant is shutting down.
func (s *Service) isStopping() bool { return s.stopping.Load() }

// nodeLayer: the assistant reaches the machines through its device layer (s.devs), not only the hub's calls.
func (s *Service) nodeLayer() bool { return s.devs != nil }

// fanoutSenderWindow is when sender's fanout wakes went out lately, by target (sendFanout.SenderWindow).
func (s *Service) fanoutSenderWindow(sender string, now time.Time) map[string]time.Time {
	return s.sendFanout.SenderWindow(sender, now)
}

// settingsMachineID is the machine the settings name the assistant's.
func (s *Service) settingsMachineID(ctx context.Context) string { return s.settings(ctx).MachineID }

// defaultPermissionMode is the settings' permission mode for a new run.
func (s *Service) defaultPermissionMode(ctx context.Context) string {
	return s.settings(ctx).DefaultPermissionMode
}

// transientTriageOn: the triage retries a turn that failed for a transient reason.
func (s *Service) transientTriageOn(ctx context.Context) bool {
	return s.triageSwitches(ctx).transientOn()
}

// exitRedact: text, leaving the assistant from conversation sid in space, must not show on the lock screen.
func (s *Service) exitRedact(ctx context.Context, text, sid, space string) bool {
	return s.exitPolicy(ctx, text, sid, space).Redact
}

// humanSentHas and humanSentFirst: a person sent this line of session (humanSends.has, humanSends.hasFirst).
func (s *Service) humanSentHas(session, id, text string, picture bool, line string) bool {
	return s.humanSent.has(session, id, text, picture, line)
}

func (s *Service) humanSentFirst(session, text, line string) bool {
	return s.humanSent.hasFirst(session, text, line)
}

// keepNoticeLater keeps a scheduled run's notice, from the card source src under title, for conversation to.
func (s *Service) keepNoticeLater(to, src, title, text string) (int, bool) {
	return s.keepRelayLater(to, relayMsg{
		From:      src,
		FromTitle: title,
		Tool:      src,
		Text:      text,
		At:        time.Now().UTC(),
	})
}

// pushRoutine sends and records the scheduled task's notice with its run and space.
func (s *Service) pushRoutine(ctx context.Context, src string, n Notification, taskID, taskTitle, runID string,
	runStatus assistantwire.NotificationRunStatus, space string, spaceKnown bool) error {
	if n.RelatedKey == "" {
		n.RelatedKey = "schedule:" + taskID + ":" + src + ":" + runID
	}
	res, err := s.pushResult(withCard(ctx, src), n)
	if err == nil {
		s.recordNotification(ctx, notificationEntry{
			id:         n.ID,
			kind:       assistantwire.NotificationKindRoutinePush,
			source:     src,
			title:      n.Title,
			body:       n.Body,
			machineID:  n.DeviceID,
			sessionID:  n.SessionID,
			taskID:     taskID,
			taskTitle:  taskTitle,
			runID:      runID,
			runStatus:  runStatus,
			space:      space,
			spaceKnown: spaceKnown,
			held:       res.Held,
			heldReason: res.Reason,
		})
	}
	return err
}

// quietRow is the turn row c is at, as a test that a later row of its conversation is still at it (rowAt.holds).
func (s *Service) quietRow(c proto.Session) func(proto.Session) bool { return rowOf(c).holds }

// quietRowAt is the row a quiet run's revision and time name, its words not kept (quietRunBook.restore).
func (s *Service) quietRowAt(rev int64, seen time.Time) func(proto.Session) bool {
	return rowAt{rev: rev, seen: seen}.holds
}

type scheduleBriefing struct{ s *Service }

func (hook scheduleBriefing) Prepare(ctx context.Context, task *schedule.Task, at time.Time, skip func() bool) bool {
	return hook.s.prepareRoutineFacts(ctx, task, at, skip)
}

func (hook scheduleBriefing) InputsQuiet(ctx context.Context, task schedule.Task, at time.Time) bool {
	service := hook.s
	service.accept.mu.Lock()
	loaded := service.accept.loaded
	service.accept.mu.Unlock()
	if !loaded || !service.todosLoaded() || !service.inboxBookLoaded() || service.inboxHasBriefingUpdates(at.Add(-24*time.Hour)) {
		return false
	}
	if !briefingadapt.ExternalInputsAbsent(ctx, service.appCall) {
		return false
	}
	alerts, err := service.readSourceSyncFacts(ctx, at, service.botLang(ctx), true)
	if err != nil || len(alerts) != 0 {
		return false
	}
	if task.ID == "evening" && service.kbReady(ctx) {
		if _, err := service.knowledge.Get(ctx); err != nil {
			return false
		}
	}
	if task.RunSessionID != "" && service.schedule().SessionBusy(ctx, task.RunMachineID, task.RunSessionID) {
		return false
	}
	devices := service.devices(ctx)
	if len(devices) == 0 {
		return false
	}
	for _, device := range devices {
		if !hook.agentsQuiet(ctx, device.ID, at) {
			return false
		}
	}
	return ctx.Err() == nil
}

func (hook scheduleBriefing) agentsQuiet(ctx context.Context, machine string, at time.Time) bool {
	list, muted, err := hook.s.sessionsMuted(ctx, machine)
	if err != nil {
		return false
	}
	for _, session := range list {
		if session.Assistant || muted[session.SessionID] || session.HiddenByDirectory() || session.FoldedUnder() != "" || session.IsSubagent || session.IsCodexSubagent() {
			continue
		}
		session.State = session.FoldedState()
		if snapshotAgentGroup(session, at) != snapshotAgentOutside {
			return false
		}
	}
	return true
}

func (hook scheduleBriefing) Sent(run schedule.ScheduleRun, task schedule.Task) {
	if task.PreparedBriefing {
		hook.s.briefSent(run)
	}
	hook.s.writeAgedDecisionBrief(run, task)
	hook.s.writeRoutineContributionNotice(run, task)
}

func (hook scheduleBriefing) Reached(session string) { hook.s.briefReached(session) }

func (hook scheduleBriefing) NotStarted(ctx context.Context, task schedule.Task, run schedule.ScheduleRun, retry bool) {
	hook.s.briefNotStarted(ctx, task, run, retry)
}

func (hook scheduleBriefing) Fallback(ctx context.Context, run schedule.ScheduleRun, task schedule.Task, device Device) {
	hook.s.briefFallback(ctx, run, task, device)
}
