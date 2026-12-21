// Package schedule is the assistant's scheduler (docs/assistant/assistant.md "Scheduled tasks"): the tasks, routines
// and follow-ups and their runs, the delayed waits that outlive a restart, a task's execution, delivery, grant and
// consent, quiet runs, streaks and failure notices, the run_if checks, the wake-ons and the linked to-do's assessment.
// It moved out of the root package as one component (#23799): it reaches the rest of the assistant only through its
// Host and feature collaborators, and the root reaches it only through its exported methods.
//
//persona:layer application
package schedule

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/routinecheck"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistant/spaceprofile"
	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is what the schedule takes from the rest of the assistant: the platform's base, and what it asks of the other
// parts, each the root Service's member or helper it names (docs/server/architecture.md "The assistant root
// package"). The root's schedule_wire.go implements it.
type Host interface {
	platform.Base
	platform.Routes
	platform.SessionLookup
	platform.Request

	// ActiveExternalWatchWake is the watch of Service.activeExternalWatchWake's mark (1 uses).
	ActiveExternalWatchWake(machine string, session string, now time.Time) (assistantwire.ExternalWatchID, bool)
	// ArmFanoutWake is Service.armFanoutWake (1 uses).
	ArmFanoutWake(w DelayedWait, persisted bool)
	// ArmReceiptRecheck is Service.armReceiptRecheck (1 uses).
	ArmReceiptRecheck(w DelayedWait, persisted bool)
	// Ask is Service.ask (1 uses).
	Ask(ctx context.Context, ix proto.Interaction) (proto.Resolution, error)
	// ClearConversationOriginDevice is Service.clearConversationOriginDevice (2 uses).
	ClearConversationOriginDevice(sid string)
	// ConfirmOutboundOrErr is Service.confirmOutboundOrErr (2 uses).
	ConfirmOutboundOrErr(ctx context.Context, machine string, self string, targetMachine string, targetSession string, tool string, text string, summary string, args json.RawMessage, nothing string) error
	// CrossSpaceDenied is Service.crossSpaceDenied (6 uses).
	CrossSpaceDenied(ctx context.Context, callerSpace string, targetSpace string) bool
	// DefaultPermissionMode is Service.defaultPermissionMode (2 uses).
	DefaultPermissionMode(ctx context.Context) string
	// DirectionClearInProgress is Service.directionClearInProgress (1 uses).
	DirectionClearInProgress(ctx context.Context, machine string, id string) bool
	// DirectionTaskPrompt is Service.directionTaskPrompt (1 uses).
	DirectionTaskPrompt(ctx context.Context, t Task, due time.Time, now time.Time, loc *time.Location, manual bool, kb bool) string
	// EnsureFanoutLoaded is Service.ensureFanoutLoaded (1 uses).
	EnsureFanoutLoaded(ctx context.Context)
	// ExitRedact is Service.exitRedact (4 uses).
	ExitRedact(ctx context.Context, text string, sid string, space string) bool
	// FanoutSenderWindow is Service.fanoutSenderWindow (2 uses).
	FanoutSenderWindow(sender string, now time.Time) map[string]time.Time
	// GateRun is Service.gateRun (1 uses).
	GateRun(ctx context.Context, t Task) error
	// HandedOver is Service.handedOver (1 uses).
	HandedOver(id string) bool
	// HumanSentFirst is Service.humanSentFirst (1 uses).
	HumanSentFirst(session string, text string, line string) bool
	// HumanSentHas is Service.humanSentHas (2 uses).
	HumanSentHas(session string, id string, text string, picture bool, line string) bool
	// IsGuest is Service.isGuest (2 uses).
	IsGuest(ctx context.Context, machine string, session string) bool
	// IsInboxAgent is Service.isInboxAgent (1 uses).
	IsInboxAgent(sessionID string) bool
	// IsInboxModelCall is Service.isInboxModelCall (1 uses).
	IsInboxModelCall(ctx context.Context, machine string, session string, originHint string) bool
	// IsInternalScheduleCaller is the notify gate's IsInternalScheduleCaller (notifygate.Component) (2 uses).
	IsInternalScheduleCaller(ctx context.Context, machine string, session string) bool
	// IsStopping is Service.isStopping (7 uses).
	IsStopping() bool
	// KeepNoticeLater is Service.keepNoticeLater (2 uses).
	KeepNoticeLater(to string, src string, title string, text string) (int, bool)
	// KeepWorkoutReceipt must succeed before deletion or pruning can remove the upload's deduplication key.
	KeepWorkoutReceipt(ctx context.Context, t Task) error
	// KnownMain is Service.knownMain (4 uses).
	KnownMain(ctx context.Context) (string, bool)
	// LastTurnItems is Service.lastTurnItems (4 uses).
	LastTurnItems(ctx context.Context, machine string, sid string) ([]proto.Item, bool)
	// LoadWork is Service.loadWork (1 uses).
	LoadWork(ctx context.Context) bool
	// MachineFallbackScheduleMachine is Service.machineFallbackScheduleMachine (1 uses).
	MachineFallbackScheduleMachine(ctx context.Context, defMachine string, now time.Time) string
	// ManagerCardsOf is Service.managerCardsOf (1 uses).
	ManagerCardsOf(machine string, id string) (int, bool)
	// ManagerOriginDecision is Service.managerOriginDecision (1 uses).
	ManagerOriginDecision(ctx context.Context, machine string, session string, startOrigin string, newConversation bool) (string, bool)
	// MissingAssistantMachine is Service.missingAssistantMachine (1 uses).
	MissingAssistantMachine(ctx context.Context) error
	// OwnerFindingDropRequest is ownerFindingDropRequest (2 uses).
	OwnerFindingDropRequest(r *http.Request) bool
	// Models is the models component itself, Service.models (60 uses of 30 of its methods): a task's model record,
	// launchers and tiers, and the models' lock (LockModels, UnlockModels) the schedule holds around a task's model
	// edit, as it did before the move. With Knowledge, it is the one place a component reaches a sibling component.
	Models() *models.Component
	// Muted is Service.muted (2 uses).
	Muted(machineID string, sessionID string) bool
	// NodeCall is Service.nodeCall (1 uses).
	NodeCall(ctx context.Context, machine string, method string, params any, out any) error
	// NodeLayer is Service.nodeLayer (1 uses).
	NodeLayer() bool
	// NoteAsked is Service.noteAsked (1 uses).
	NoteAsked(session string)
	// NoteReportTurn is Service.noteReportTurn (1 uses).
	NoteReportTurn(session string)
	// ObserveStoreWriteErr is Service.observeStoreWriteErr (12 uses).
	ObserveStoreWriteErr(err error)
	// OwnQuestionOut is Service.ownQuestionOut (1 uses).
	OwnQuestionOut(machine string, id string) bool
	OwnerHold(now time.Time) func(Task, time.Time) time.Duration
	// PrepareSpace is Service.prepareSpace (3 uses).
	PrepareSpace(ctx context.Context, machine string, space string) (string, error)
	// PrepareWorkoutRun assembles the report and selects the training chat for its local start day.
	// Without a fresh report it returns the original task and an empty day.
	PrepareWorkoutRun(ctx context.Context, t Task) (Task, WorkoutRouting, error)
	// PublishSessions is Service.publishSessions (1 uses).
	PublishSessions(machine string)
	// QuietRow is Service.quietRow (1 uses).
	QuietRow(c proto.Session) func(proto.Session) bool
	// QuietRowAt is Service.quietRowAt (1 uses).
	QuietRowAt(rev int64, seen time.Time) func(proto.Session) bool
	// RaiseScheduledTodo is Service.raiseScheduledTodo (1 uses).
	RaiseScheduledTodo(ctx context.Context, task Task, run ScheduleRun, result ScheduleTodoAssessment) (ScheduleTodoProgress, bool)
	// RedactedNotice is Service.redactedNotice (4 uses).
	RedactedNotice(ctx context.Context, l i18n.Lang, space string) (string, string)
	// RetargetFormerMainTask is Service.retargetFormerMainTask (1 uses).
	RetargetFormerMainTask(ctx context.Context, t *Task, run *ScheduleRun)
	// RunRetry is Service.runRetry (4 uses).
	RunRetry() time.Duration
	// ScheduleFailureTarget is Service.scheduleFailureTarget (2 uses).
	ScheduleFailureTarget(ctx context.Context, t Task) (string, bool)
	// ScheduledTodoSnapshot is Service.scheduledTodoSnapshot (2 uses).
	ScheduledTodoSnapshot(ctx context.Context, task Task, run ScheduleRun) (ScheduleTodoSnapshot, bool)
	// ScheduledWake is Service.scheduledWake (2 uses).
	ScheduledWake(id string, now time.Time)
	// SelfSpace is Service.selfSpace (2 uses).
	SelfSpace(ctx context.Context, self string) (string, bool)
	// SendModel is Service.sendModel (1 uses).
	SendModel(ctx context.Context, machine string, sid string, p map[string]any, lang i18n.Lang) error
	// SettingsMachineID is Service.settingsMachineID (6 uses).
	SettingsMachineID(ctx context.Context) string
	// SignalScheduledTodoSaveFailed is Service.signalScheduledTodoSaveFailed (1 uses).
	SignalScheduledTodoSaveFailed(task Task, run ScheduleRun, detail string)
	// SkillCatalogFor is Service.skillCatalogFor (1 uses).
	SkillCatalogFor(ctx context.Context, machine string, sid string, params map[string]any) (assistantskills.Catalog, error)
	// SkillOwner is Service.skillOwner (1 uses).
	SkillOwner() string
	// SnapshotOld is Service.snapshotOld (5 uses).
	SnapshotOld()
	// SpaceCwd is Service.spaceCwd (4 uses).
	SpaceCwd(ctx context.Context, d assistantwire.Device, space string) string
	// CheckSpaceTaskCwd validates a Space task's optional target directory on machine (1 uses).
	CheckSpaceTaskCwd(ctx context.Context, machine string, space string, cwd string) error
	// StartTaskConversation is Service.startTaskConversation (1 uses).
	StartTaskConversation(ctx context.Context, t Task, text string, ex TaskExecution, newSessionID string) (proto.Session, error)
	// StoreInstalled is Service.storeInstalled (1 uses).
	StoreInstalled() bool
	TaskKnowledge(ctx context.Context) (dir string, enabled bool)
	// TaskOwnOrigin is Service.taskOwnOrigin (1 uses).
	TaskOwnOrigin(ctx context.Context, t Task) bool
	// TitleFixed names a new scheduled conversation after its task.
	TitleFixed(machine, id string, started time.Time, topic string)
	// TransientTriageOn is Service.transientTriageOn (1 uses).
	TransientTriageOn(ctx context.Context) bool
	// UserOpened is Service.userOpened (1 uses).
	UserOpened(ctx context.Context, id string) bool
	// ValidateScheduleTodo is Service.validateScheduleTodo (2 uses).
	ValidateScheduleTodo(ctx context.Context, self string, id *string) error
	// ValidateTaskSelections is Service.validateTaskSelections (2 uses).
	ValidateTaskSelections(ctx context.Context, machine string, sid string, params map[string]any, promptSelections bool) error
	// WaitKey is Service.waitKey (1 uses).
	WaitKey(machine string, session string, c proto.Session) string
	// WaitPreparedCard is Service.waitPreparedCard (1 uses).
	WaitPreparedCard(ctx context.Context, ix proto.Interaction, op approval.Operation) (approval.Outcome, error)
	// WorkEntry is Service.workEntry (2 uses).
	WorkEntry(k [2]string) (db.SessionWork, bool)
	// The root's rules and shared constants the schedule asks for (schedule.map's c.host ident lines).
	// AgentState is the state a session row shows (fleet.go).
	AgentState(sess proto.Session, seenAt time.Time) string
	// ListScopeIncludes: scope lists raw (conversations.go).
	ListScopeIncludes(scope spaceprofile.ListScope, raw string) bool
	// NewGuestSessionID is a new conversation id the assistant picks itself (guest.go).
	NewGuestSessionID() string
	// NextFanoutSlot is the next time sender may wake a conversation (conversation_fanout.go).
	NextFanoutSlot(actual map[string]time.Time, waits []DelayedWait, sender, excludeID string, beforeAt, now time.Time) time.Time
	// SameTurn: c is still at the turn that began at turnAt (agents_work.go).
	SameTurn(c proto.Session, turnAt time.Time) bool
	// SendUnknown: err leaves unknown whether a send went out (tools.go).
	SendUnknown(err error) bool
	// StateWithBackground: sess's state with its background work (fleet.go).
	StateWithBackground(host string, sess proto.Session) (string, bool)
	// WithTaskViewMemo is ctx with a memo of the task views (devices_list_cache.go).
	WithTaskViewMemo(ctx context.Context) context.Context
	// SettingCardWait is how long a settings card waits for the owner (settings_tool.go).
	SettingCardWait() time.Duration
	// ErrNotReady is why a run whose inputs were not ready was skipped (schedule_ready.go).
	ErrNotReady() error
}

type PageRoutines interface {
	WritablePage(ctx context.Context, machine, session, id string, create bool) (RoutinePage, error)
	Refresh(ctx context.Context, id string)
	StatusChanged(id string)
	CleanOrphans(ctx context.Context)
	Unbound(ctx context.Context, routineID string)
	IsSession(ctx context.Context, session string) bool
	PrepareRun(ctx context.Context, task Task) (string, error)
}

type RoutinePush func(ctx context.Context, source string, notice assistantwire.Notification, taskID, title, runID string, status assistantwire.NotificationRunStatus, space string, spaceKnown bool) error

// Component is the assistant's scheduler, with the state that was the Service's.
type Component struct {
	host        Host
	briefing    Briefing
	pages       PageRoutines
	pushRoutine RoutinePush

	sched                    Schedule   // schedule.go
	delayedMu                sync.Mutex // delayed_waits.go: one local writer to the durable wait backlog
	delayedRecoveryMu        sync.Mutex // one restore pass; tracks entries already armed by this incarnation
	delayedReceiptsRecovered bool       // initial receipt-claim requeue has completed for this incarnation
	delayedRestored          map[string]bool
	delayedRestoredDone      atomic.Bool // true once restoreDelayedWaits succeeded for this incarnation
	routineChecks            routinecheck.ApprovalBook
	wakeOns                  wakeOnBook   // schedule_wake_on.go: the chats follow-ups wait on for a reply
	quietRuns                QuietRunBook // scheduled runs with nothing to report (schedule_quiet.go)
	// conclusions are the runs whose conclusion the main conversation got (schedule_conclusion_relay.go).
	conclusions scheduledrun.ConclusionBook
	// escalated are the runs whose failure went to the main conversation and the Inbox (schedule_launcher_fallback.go).
	escalated fallbackBook
	// retryNow is the clock a due retry checks the task's time against (retryStillDue; nil: time.Now, tests set it).
	retryNow func() time.Time
	// failureNoticeNow is the clock failure-notice settlement and backoff read (schedule_failure_notices.go; nil:
	// time.Now, tests set it).
	failureNoticeNow func() time.Time
	// turnPoll is how often a run's watcher reads its turn (0: TurnPollInterval; tests shorten it).
	turnPoll time.Duration
	// These durations override scheduled watch timing in tests.
	watchStep  time.Duration
	watchCap   time.Duration
	watchQuiet time.Duration

	// Busy-defer edge machinery (schedule_busy_defer.go): busyWaiters holds the early-wake channels of durable
	// busy-deferred dispatches keyed by machine NUL conversation; busyHeld tracks the RunDue pre-dispatch holds for
	// the same keys; busyHoldSince records when each one-off hold started for its budget. All are in-memory only;
	// the durable authority is assistant.delayed_waits.
	busyMu        sync.Mutex
	busyWaiters   map[[2]string]map[*busyWake]struct{}
	busyHeld      map[[2]string]map[string]struct{}
	busyHoldSince map[string]time.Time
	// busyRetryDelay and busyBudget override the pure scheduledrun policies in tests; nil uses the production ladder.
	busyRetryDelay func(attempt int) time.Duration
	busyBudget     func(repeat string, everyMinutes int) time.Duration
	// transientRetry holds optional policy overrides for bounded exponential-backoff retries on transient 401/429/5xx.
	transientRetry *transientRetryConfig
	// transientRand overrides the jitter RNG for transient retry backoff in tests; nil uses math/rand/v2.Int64N.
	transientRand func(int64) int64

	// fleetAutonomyAllowed and fleetAutonomyAudit are wired by schedule_wire.go without widening Host.
	fleetAutonomyAllowed func(ctx context.Context, callerMachine, callerSession, targetMachine string) bool
	fleetAutonomyAudit   func(ctx context.Context, machine, session, toolName, op, setting, summary string, before, after json.RawMessage, restoreTool string, restoreArgs json.RawMessage, save func(context.Context) error) error
}

// SetFleetAutonomy wires the fail-closed confirmed-fleet caller check and write-ahead audit recorder.
func (c *Component) SetFleetAutonomy(
	allowed func(ctx context.Context, callerMachine, callerSession, targetMachine string) bool,
	audit func(ctx context.Context, machine, session, toolName, op, setting, summary string, before, after json.RawMessage, restoreTool string, restoreArgs json.RawMessage, save func(context.Context) error) error,
) {
	c.fleetAutonomyAllowed = allowed
	c.fleetAutonomyAudit = audit
}

// New is the schedule component on h, its books empty as the Service's were.
func New(h Host) *Component { return &Component{host: h} }

func NewWithFeatures(host Host, briefing Briefing, pages PageRoutines, push RoutinePush) *Component {
	return &Component{host: host, briefing: briefing, pages: pages, pushRoutine: push}
}

// logf, lang, location and store are the Host's base under the names they had as the Service's methods, which
// schedule_todo.go still reads them by, so that git sees the file moved from the root's (#23799).
func (c *Component) logf(format string, args ...any)             { c.host.Logf(format, args...) }
func (c *Component) lang(ctx context.Context) i18n.Lang          { return c.host.Lang(ctx) }
func (c *Component) location(ctx context.Context) *time.Location { return c.host.Location(ctx) }
func (c *Component) store() platform.Store                       { return c.host.Store() }
