package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/agentprompt"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/cardreport"
	"github.com/nwverse/persona/server/internal/assistant/convwork/convworkapply"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/assistant/lifecycle"
	"github.com/nwverse/persona/server/internal/assistant/managedworkspace"
	"github.com/nwverse/persona/server/internal/assistant/managerhost"
	placementrank "github.com/nwverse/persona/server/internal/assistant/placement"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	"github.com/nwverse/persona/server/internal/assistant/startfailure"
	"github.com/nwverse/persona/server/internal/assistant/task/lifecycleapi"
	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistant/todo/duegroups"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistant/todo/projecttodo"
	"github.com/nwverse/persona/server/internal/assistant/todo/topology"
	"github.com/nwverse/persona/server/internal/assistant/tododir"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistant/todopush"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/larkhost"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

var (
	cleanPromptTitle = prompts.CleanPromptTitle
	questionLine     = prompts.QuestionLine
	spaceKey         = db.TodoSpaceKey
	sessionSpaceKey  = db.SessionSpaceKey
	todoErr          = func(w http.ResponseWriter, err error) {
		apierr.WriteNotFoundOrConflict(w, err, db.ErrTodoNotFound, db.ErrTodoCompleted)
	}
)

// The todos (docs/assistant/todos.md): something to do, handed to one or more agents; a task the assistant hands out is a todo
// whose origin is the conversation (tasks.go). They are the assistant's: it keeps them (the hub's Postgres tables
// todos, todo_spaces, todo_agents, todo_decisions, as they were) and answers the apps' /api/v1/todos… routes, which the
// hub relays. The hub shows what the assistant reports of them (TodoReport, in the snapshot: the todo each agent works
// for, the quiet agents). What follows from the machines' session lists — agents joining the todo of their workspace or
// of the agent that spawned them, the herdr marks, the agents' titles — is todo_sessions.go's, on sessions.changed.

type TodoSpace struct {
	MachineID string    `json:"machine_id"`
	Space     string    `json:"space"`
	LinkedAt  time.Time `json:"linked_at"`
}

type TodoAgent struct {
	MachineID   string     `json:"machine_id"`
	SessionID   string     `json:"session_id"`
	LinkedAt    time.Time  `json:"linked_at"`
	ReleasedAt  *time.Time `json:"released_at,omitempty"`
	Title       string     `json:"title"`
	Cwd         string     `json:"cwd"`
	Agent       string     `json:"agent"`
	StartError  string     `json:"start_error,omitempty"`
	Source      string     `json:"source"`
	Via         string     `json:"via,omitempty"`
	DismissedAt *time.Time `json:"dismissed_at,omitempty"`

	// A resume check begun before this binding was observed running, resumable or closed cannot supply a terminal.
	resumeInvalidatedAt time.Time
}

// TodoResponsible is an external responsible party on a to-do (#12712).
type TodoResponsible = db.TodoResponsible

type Todo struct {
	assistantwire.TodoCategoryAssignment // legacy To-dos read metadata, filled in only for the owner
	criterionObservations                []assistantwire.CriterionArtifact

	// GoalReview is read-only. Null clears an earlier goal projection when scope gains formal criteria.
	GoalReview *assistantwire.TodoGoalReview `json:"goal_review"`

	ID        string     `json:"id"`
	Title     string     `json:"title"`
	Notes     string     `json:"notes"`
	DoneAt    *time.Time `json:"done_at"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
	// Origin: the assistant conversation that opened it as a task; PlanID: the plan it came from (#930,
	// docs/assistant/unified-entry.md). Empty for a todo made by hand.
	Origin string `json:"origin,omitempty"`
	PlanID string `json:"plan_id,omitempty"`
	// StartError: a task whose agent did not start ends done with why (#1077); reopening clears it.
	StartError string `json:"start_error,omitempty"`
	// DoneBy is "auto" for the hub's completion judgment, "review" for supervisor acceptance, or "cancelled" for
	// cancellation, with DoneReason; ReopenedAt: when it was last reopened after it was done.
	DoneBy     string     `json:"done_by,omitempty"`
	DoneReason string     `json:"done_reason,omitempty"`
	ReopenedAt *time.Time `json:"reopened_at,omitempty"`
	// CancelledAt: when the task was cancelled; CancelledReason: why it was cancelled (#2272).
	CancelledAt     *time.Time  `json:"cancelled_at,omitempty"`
	CancelledReason string      `json:"cancelled_reason,omitempty"`
	directCancel    bool        // raw DoneBy was db.DoneByCancelled before wire DoneBy rewrite
	Spaces          []TodoSpace `json:"spaces"`
	Agents          []TodoAgent `json:"agents"`
	// Quiet: a task from the main conversation while assistant.main_tasks_quiet was on (#1731,
	// docs/assistant/unified-entry.md "Quiet tasks"): no pushes, Live Activity or task badges for its agents; the main
	// conversation is told instead (quiet.go). Set when it is made, never changed.
	Quiet bool `json:"quiet"`
	// Supervision: the task's ledger when the main conversation handed it out and follows it up (#3124,
	// supervise.go); nil for any other todo. Clients that do not know it show the todo as ever.
	Supervision *Supervision `json:"supervision,omitempty"`
	// RolePipeline is the compact stage state while the collaboration_roles Labs switch is on; nil while it is off,
	// for a to-do with no pipeline, and on hubs before it.
	RolePipeline *assistantwire.RolePipelineSummary `json:"role_pipeline,omitempty"`
	// Phase and WaitState come from the task stage ledger. They are present in
	// either to-do mode once the task uses structured runtime reports.
	Phase               assistantwire.TaskPhase      `json:"phase,omitempty"`
	WaitState           *assistantwire.TaskWaitState `json:"wait_state,omitempty"`
	runtimeAt           time.Time
	runtimeObservedWait bool
	runtimeBlock        *taskRuntimeBlock
	// Stage is how far its work got (plan, develop, review, merge, deploy, verify; "" not known) and PRURL the PR it
	// named, read off its agents' replies (reports.go, #2768); the apps draw the stage bar from them.
	Stage    string        `json:"stage,omitempty"`
	PRURL    string        `json:"pr_url,omitempty"`
	PRStatus *TodoPRStatus `json:"pr_status,omitempty"`
	// OtherPRs: the observed facts of its earlier PRs (PRs), newest first (#7935); the apps show each open one.
	OtherPRs      []TodoPRStatus `json:"other_prs,omitempty"`
	StageKind     string         `json:"stage_kind,omitempty"` // code or general; absent on older hubs
	StageDone     bool           `json:"stage_done,omitempty"` // closed, nothing left to deploy: Done ends the strip (stageDone, set by formatTodo, #11590)
	stageVerified bool           // explicit acceptance, kept with the stage setting
	planPending   bool           // a live plan-approval card; never persisted as progress
	// PRs are the earlier PRs its agents named before PRURL, newest last (reports.go todoStage.PRs): the Inbox links
	// a comment on any of them to the task (inbox_task_links.go, #6507). Not sent to the apps.
	PRs []string `json:"-"`
	// Delivery: how far its finished work went out, and while short of live where it is held and who can unhold it
	// (delivery.go, #3306); nil until judged.
	Delivery *TodoDelivery `json:"delivery,omitempty"`
	// Check: the hub's latest automatic completion judgment of its work, while still current (task_check.go, #3180); nil
	// until judged, and again once it is reopened or one of its agents starts a new turn. Clients that do not know it
	// show the todo as ever.
	Check *TodoCheck `json:"check,omitempty"`
	// ResultReport is an optional read projection for one completed turn waiting to be reported.
	ResultReport *taskResultReport `json:"result_report,omitempty"`
	// Thread: the chat thread the todo is bound to (#5279, todo_thread.go); nil while it has none.
	Thread *TodoThread `json:"thread,omitempty"`
	// Source: where the todo was asked for when that is another chat (#6146, todo_source.go): the outcome is told
	// there once; nil for any other todo.
	Source *TodoSource `json:"source,omitempty"`
	// Responsible: an external responsible party that is not a Persona-started agent (#12712, todo_responsible.go):
	// a long-running session or a person; nil while none is set.
	Responsible *TodoResponsible `json:"responsible,omitempty"`
	// Audience: optional routing hint distinguishing human-facing deliverables ("human") from autonomous engineering
	// tasks ("autonomous"); omitted when unset (#14619).
	Audience string `json:"audience,omitempty"`
	// DirectionID: optional organizational direction membership, decoupled from runtime supervision.supervisor and
	// origin; omitted when unset (#14660).
	DirectionID     string `json:"direction_id,omitempty"`
	directionStored bool
	// ConversationID: optional originating conversation linked to this to-do (1:N, supporting cross-direction rooms),
	// decoupled from origin, direction_id, supervision, and todo_agents; omitted when unset (#21058).
	ConversationID string `json:"conversation_id,omitempty"`
	// WaitingKind and WaitingOn: optional structured waiting-on state on the to-do, distinct from interaction-card
	// execution_wait_actor and automated dependency blockers; omitted when unset (#21058).
	WaitingKind string `json:"waiting_kind,omitempty"`
	WaitingOn   string `json:"waiting_on,omitempty"`
	SplitFrom   string `json:"split_from,omitempty"`
	MergedInto  string `json:"merged_into,omitempty"`
	// CoveredBy names the open task already carrying this task's remaining work (#31238); set through
	// task_review when the covered_by_task setting is on. It does not close or merge this task.
	CoveredBy string `json:"covered_by,omitempty"`
	// ItemType: stored explicit 2-type classification ("personal" or "task"), or "" when unset (#15758).
	// The list projection emits the classification on listedTodo.
	ItemType string `json:"-"`
	// When it is due (DueAt a moment, DueDate a day "2006-01-02" in the user's time zone; at most one), when the phone
	// is reminded of it and whether it was, and its priority ("" normal, high, low): #1683, todo_plan.go. Clients that do
	// not know them show the todo as ever.
	DueAt                 *time.Time `json:"due_at,omitempty"`
	DueDate               string     `json:"due_date,omitempty"`
	RemindAt              *time.Time `json:"remind_at,omitempty"`
	RemindedAt            *time.Time `json:"reminded_at,omitempty"`
	Priority              string     `json:"priority,omitempty"`
	OwnerRequested        bool       `json:"owner_requested,omitempty"`
	OwnerPriorityOverride bool       `json:"owner_priority_override,omitempty"`
	// Project: the slug of the knowledge-base project it belongs to (#2581, todo_project.go); the apps group open
	// todos by it. Clients that do not know it show the todo as ever.
	Project string `json:"project,omitempty"`
	// Kind: "concern" for something the owner raised in the main conversation (#3561, concerns.go), which closes only
	// once its outcome was reported to them; left out for a to-do or a task. Set when it is made, never changed.
	Kind string `json:"kind,omitempty"`
	// SeenAt: when the owner last looked at it in Just finished, by Got it or by opening it (#5707, todo_seen.go); a to-do
	// seen since it got there is filed under Done (todo_triage.go). Absent when never seen.
	SeenAt *time.Time `json:"seen_at,omitempty"`
	// AutoSeenUndone: internal undo guard set when the owner explicitly calls DELETE /api/v1/todos/{id}/seen (#14639).
	// Never emitted on the wire.
	AutoSeenUndone bool `json:"-"`
	// RestoredAt: when the owner last brought it back from Inactive; SomedayUntil: when a to-do the owner put off to
	// Someday comes back, the year 9999 for no date (#10226, todo_marks.go). Absent when never restored, and while not
	// put off. Clients that do not know them show the to-do as ever.
	RestoredAt   *time.Time `json:"restored_at,omitempty"`
	SomedayUntil *time.Time `json:"someday_until,omitempty"`
	// InboxItem is the Inbox row it was made from (#6480); the to-do's page opens that row. Empty for any other to-do.
	InboxItem string `json:"inbox_item,omitempty"`
	// PartOf: the to-do whose request this one is a piece of; After: the pieces of that request it waits for
	// (todo_pieces.go, docs/assistant/todos.md "Requests in pieces"). Both empty for a to-do that is no piece. Clients
	// that do not know them show the to-do as ever.
	PartOf               string   `json:"part_of,omitempty"`
	After                []string `json:"after,omitempty"`
	RequireAcceptedAfter bool     `json:"require_accepted_after,omitempty"`
	// Brief: what was asked when the work was handed out, with its log, and Lineage: the to-dos that carried the work
	// (#3822, task_brief.go). Filled in where the apps read the to-dos (withBrief); absent for a to-do with no brief.
	Brief   *TaskBrief    `json:"brief,omitempty"`
	Lineage []LineageStep `json:"lineage,omitempty"`
	// Images are metadata and private media URLs only. The storeless service keeps their bytes separately; a database
	// reload reconstructs the same metadata without reading those bytes in the to-do list.
	Images []TodoImage `json:"images,omitempty"`
	// StateRevision is the monotonic server-owned revision advanced on every committed edit or lifecycle transition (#39867).
	StateRevision int64 `json:"state_revision,omitempty"`
	// ExternalRun is the opt-in generic workflow-run binding (#16160); nil unless one is linked. It is additive to
	// older clients, and no row without one changes shape.
	ExternalRun                 *assistantwire.TodoExternalRun `json:"external_run,omitempty"`
	assistantwire.TodoLifecycle                                // shared overviewdigest.LifecycleRows projection; promotes lifecycle_state/review_at/expires_at/last_reviewed_at
	imageData                   map[string][]byte
	mergeTrain                  map[string]mergeTrainTiming
}

// todoStore is what the todos keep in the database (internal/db). A Store without it (the unit tests' memStore) keeps
// them in memory only, as with no store at all.
type todoStore interface {
	ListTodos(ctx context.Context) ([]db.TodoRow, error)
	ListAllTodoSpaces(ctx context.Context) ([]db.TodoSpaceRow, error)
	ListAllTodoAgents(ctx context.Context) ([]db.TodoAgentRow, error)
	CreateTodo(ctx context.Context, t db.TodoRow) error
	UpdateTodo(ctx context.Context, id string, title *string, notes *string, done *bool, updatedAt time.Time) (*db.TodoRow, error)
	EditTodo(ctx context.Context, id string, e db.TodoEdit, updatedAt time.Time) (*db.TodoRow, error)
	SeeTodo(ctx context.Context, id string, at *time.Time) (*db.TodoRow, error)
	AutoSeeTodo(ctx context.Context, id string, doneAt time.Time, reopenedAt *time.Time, at time.Time) (*db.TodoRow, bool, error)
	RestoreTodo(ctx context.Context, id string, at time.Time) (*db.TodoRow, error)
	SetTodoSomeday(ctx context.Context, id string, until *time.Time) (*db.TodoRow, error)
	ClaimTodoReminder(ctx context.Context, id string, remindAt, now time.Time) (bool, error)
	RetitleTodo(ctx context.Context, id, from, to string, at time.Time) (*db.TodoRow, bool, error)
	FailTodo(ctx context.Context, id, startError string, at time.Time, runs ...*db.TodoRun) (*db.TodoRow, error)
	AutoDoneTodo(ctx context.Context, id, reason string, at, workSince time.Time, guard func() error, runs ...*db.TodoRun) (*db.TodoRow, bool, error)
	RetryTodo(ctx context.Context, id string, at time.Time, failureAt ...time.Time) (*db.TodoRow, *db.TodoRun, error)
	DeleteTodo(ctx context.Context, id string) error
	LinkTodoSpace(ctx context.Context, todoID, machineID, space string, linkedAt time.Time, keep db.KeptLinks) (string, error)
	UnlinkTodoSpace(ctx context.Context, todoID, machineID, space string, keep db.KeptLinks) error
	RenameTodoSpace(ctx context.Context, machineID, oldSpace, newSpace string, keep db.KeptLinks) (bool, error)
	LinkTodoAgentWithSource(ctx context.Context, todoID, machineID, sessionID, title, cwd, agent, startError, source, via string, linkedAt time.Time, runs ...*db.TodoRun) ([]string, error)
	LinkTodoAgentOfDoneTask(ctx context.Context, todoID, machineID, sessionID, title, cwd, agent, startError, source, via string, linkedAt time.Time, runs ...*db.TodoRun) ([]string, error)
	AutoLinkUnlinkedTodoAgent(ctx context.Context, todoID, machineID, sessionID, title, cwd, agent, startError, source, via string, linkedAt time.Time, run *db.TodoRun) (bool, []string, error)
	UnlinkTodoAgent(ctx context.Context, todoID, machineID, sessionID string) error
	UpdateTodoAgentSnapshot(ctx context.Context, machineID, sessionID, title, startError string) error
	ListTodoDecisions(ctx context.Context, todoID string, all bool) ([]db.TodoDecisionRow, error)
	InsertTodoDecision(ctx context.Context, r db.TodoDecisionRow) (bool, error)
	CommitTodoAnswer(ctx context.Context, id string, decisions []db.TodoDecisionRow, settings map[string]any, at time.Time) (*db.TodoRow, []db.TodoDecisionRow, error)
	SetTodoDecisionSupersedes(ctx context.Context, todoID, id, supersedesID string, at time.Time) (*db.TodoDecisionRow, error)
	ReportConcern(ctx context.Context, r db.TodoDecisionRow, reason string) (*db.TodoRow, bool, error)
	ListTodoThreads(ctx context.Context) (map[string]db.TodoThread, error)
	SetTodoThread(ctx context.Context, todoID string, th db.TodoThread, at time.Time) error
	ClearTodoThread(ctx context.Context, todoID string, at time.Time) (bool, error)
	SetTodoExternalRun(ctx context.Context, id string, run assistantwire.TodoExternalRun, at time.Time) (*db.TodoRow, error)
	CompareAndSetTodoExternalRun(ctx context.Context, id string, run db.TodoExternalRunReview, at time.Time, wake *db.TodoExternalRunFollowUp) (*db.TodoRow, error)
	GetTodo(ctx context.Context, id string) (*db.TodoRow, error)
	ClearTodoExternalRun(ctx context.Context, id string, at time.Time) (*db.TodoRow, error)
	ListTodoSources(ctx context.Context) (map[string]db.TodoSource, error)
	SetTodoSource(ctx context.Context, todoID string, src db.TodoSource) error
	StopTodoSourceReport(ctx context.Context, todoID string, at time.Time) (bool, error)
	PlanTodoSourceReport(ctx context.Context, todoID, text string, due time.Time, fullReply bool, doneAt *time.Time) (bool, error)
	ClaimTodoSourceReport(ctx context.Context, todoID string, now time.Time, maxAttempts int) (int, string, bool, bool, error)
	ReleaseTodoSourceReport(ctx context.Context, todoID string) error
	ClearTodoSourcePlan(ctx context.Context, todoID string) (bool, error)
}

// The database keeps them: a Store that is it but lacked one of these would keep them in memory only.
var _ todoStore = (*db.DB)(nil)

// todoDB is the store the todos are in; nil: they live in memory only.
func (s *Service) todoDB() todoStore {
	st, _ := s.store().(todoStore)
	return st
}

// todoBook is the todos as the assistant has them: loaded from the store once, then kept as it writes them.
type todoBook struct {
	history *records.TodoHistory[Supervision]
	mu      sync.RWMutex
	// writing is held across a todo's store write and putting the row it returns into memory (PATCH, reopening,
	// linking and unlinking an agent by hand, closing it on a judgment or a review, a failed start, a retitle), so
	// memory takes the rows in the order the store committed them: two devices writing the same todo at once
	// otherwise leave memory with whichever finished last, not the newer row. Every writer that puts a stored row
	// into memory takes it. Workspace ownership writes and deletion also take it through publication; fanout
	// rechecks ownership under it after session lookup. A write of part_of or after checks the request graph again
	// under it before storing (todo_pieces.go). Automatic links take it for memory changes and again for background persistence, so a
	// removed workspace cannot gain a late stored agent. Agent snapshots do not take it. Taken before supervise.writeMu and mu, never
	// while either is held; node calls and change notifications run after it is released.
	writing          sync.Mutex
	loaded           bool
	gen              atomic.Uint64
	workCache        convworkapply.Cache
	indexCache       fleetinventory.TodoIndexCache
	cutoffs          fleetstate.CutoffIndex[Todo] // supersededCutoffs, between changes
	marks            taskapp.SomedayMarks         // when each Someday mark was last written (todo_marks.go)
	todos            map[string]*Todo
	childrenByTodo   todoMembership
	closedByRelation todoMembership
	byWorkIdentity   todoMembership
	deleted          fleetinventory.DeletedTodos
	activeBySession  map[[2]string]string        // (machine_id, session_id) -> the open todo it works for
	refusedResumes   map[resumeAttempt]time.Time // pending manual-resume decisions, scoped to this binding
	snapshotSyncing  map[[2]string]bool          // (machine_id, session_id) whose title is being written
	spacesByKey      map[string]string           // "<machine_id>/<space>" -> todo_id
	botmux           map[string]botmuxSeen       // by machine: its botmux sessions' chats and dispatches (todo_sessions.go)

	tokensMu sync.Mutex
	tokens   map[string]*tokenSync // by machine (todo_sessions.go)
	linked   map[[2]string]string  // the links the marks were last synced for: todo id and title, by agent

	titling   sync.WaitGroup // the model naming tasks' todos (todo_titles.go)
	taskFiles taskFileBook   // files handed over by each task (task_files.go)

	// reporting are the todos whose report back to their source is waiting for the outcome (todo_source.go).
	reportMu  sync.Mutex
	reporting map[string]time.Time
	// reportWaits are the longest answer waits found for todos still waiting (todo_source_answer.go).
	reportWaits         map[string]time.Duration
	confirmedPlacements placementrank.ConfirmedCache
	runMu               sync.Mutex // one report step at a time (sourceReportNow)

	// importing is held across a batch of imported reminders, and imports are their links when there is no store
	// (todo_imports.go).
	importing sync.Mutex
	imports   map[[2]string]db.TodoImport

	// remindWake wakes remindLoop when the todos change (todo_plan.go).
	remindOnce  sync.Once
	remindWake  chan struct{}
	reclaimWake managedworkspace.ReclaimWake

	// readyWakes persists idempotent todo_ready wake markers per open dependent to-do (todo_after_ready.go).
	readyWakeMu      sync.Mutex
	readyWakes       map[string]todoReadyWakeMarker
	readyWakesLoaded bool

	// prMergeWakes persists idempotent (todo_id, pr_url, merged) wake markers for unparked open tasks (pr_merge_wake.go).
	prMergeWakeMu      sync.Mutex
	prMergeWakes       map[string]prMergeWakeMarker
	prMergeWakesLoaded bool

	// parentCloseoutWakes persists idempotent parent_closeout wake markers per open parent to-do (todo_parent_closeout.go).
	parentCloseoutMu          sync.Mutex
	parentCloseoutWakes       map[string]parentCloseoutWakeMarker
	parentCloseoutWakesLoaded bool

	// coveredByWakes persists idempotent covered_by_done look-back markers keyed by the full episode key (#31238).
	coveredByMu          sync.Mutex
	coveredByWakes       map[string]coveredByWakeMarker
	coveredByWakesLoaded bool
}

// touched and unlockMutated name the to-dos whose agents or lifecycle changed, or none when any may have (b.mu held).
func (b *todoBook) touched(ids ...string)       { b.cutoffs.Touch(ids...); b.gen.Add(1) }
func (b *todoBook) unlockMutated(ids ...string) { b.touched(ids...); b.mu.Unlock() }
func (b *todoBook) bumpGen() {
	if b.gen.Load() != 0 {
		b.gen.Add(1)
	}
}

// ensureTodosLoaded reads the todos from the store the first time; an error says why they can't be read.
func (s *Service) ensureTodosLoaded(ctx context.Context) error {
	loaded, err := s.loadTodoInventory(ctx)
	if loaded {
		s.backfillPlanSupervisors(ctx)
		s.backfillPromotedDirectionTodos(ctx)
		s.restoreSupervisePending(ctx)
		s.migrateOwnerWaits(ctx) // waits earlier versions pushed straight to the owner go to the supervisor
		// The links as read are the ones the marks go by from now on: one that goes away later syncs its machine
		// again (syncLinkedTodoTokens), even before any of the links changed.
		s.syncLinkedTodoTokens()
		s.sweepSourceReports()
	}
	return err
}

// todosReadable is ensureTodosLoaded for a route: false once it answered that the to-dos cannot be read.
func (s *Service) todosReadable(ctx context.Context, w http.ResponseWriter) bool {
	err := s.ensureTodosLoaded(ctx)
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
	}
	return err == nil
}

// loadTodoInventory reads durable state without publishing session lists.
func (s *Service) loadTodoInventory(ctx context.Context) (bool, error) {
	b := &s.todos
	b.mu.RLock()
	loaded := b.loaded
	b.mu.RUnlock()
	if loaded {
		return false, nil
	}
	b.mu.Lock()
	if b.loaded {
		b.mu.Unlock()
		return false, nil
	}
	err := s.loadTodosLocked(ctx)
	ok := b.loaded
	b.mu.Unlock()
	if ok {
		s.reconcileDeploymentPolicy(ctx)
		s.armRecoveredTodoChanged()
		s.rearmRolePipelineTimeouts(ctx)
		go projecttodo.Recover(context.WithoutCancel(ctx), projectTodoHost{s}) // after the load, never under todos.mu
	}
	return ok, err
}

func (s *Service) loadTodosLocked(ctx context.Context) error {
	b := &s.todos
	if b.snapshotSyncing == nil {
		b.snapshotSyncing = make(map[[2]string]bool)
	}
	st := s.todoDB()
	if st == nil {
		if b.todos == nil {
			b.todos = make(map[string]*Todo)
			b.activeBySession = make(map[[2]string]string)
			b.spacesByKey = make(map[string]string)
		}
		b.loaded = true
		b.touched()
		s.todoMarksBaseline(b.todos)
		return nil
	}

	tlist, err := st.ListTodos(ctx)
	if err != nil {
		return err
	}
	if err := b.deleted.Load(ctx, st); err != nil {
		return err
	}
	slist, err := st.ListAllTodoSpaces(ctx)
	if err != nil {
		return err
	}
	alist, err := st.ListAllTodoAgents(ctx)
	if err != nil {
		return err
	}

	tmap := make(map[string]*Todo, len(tlist))
	active := make(map[[2]string]string)
	spaces := make(map[string]string)

	for _, tr := range tlist {
		tmap[tr.ID] = todoFromRow(tr)
	}

	for _, sr := range slist {
		if t, ok := tmap[sr.TodoID]; ok {
			t.Spaces = append(t.Spaces, TodoSpace{
				MachineID: sr.MachineID,
				Space:     sr.Space,
				LinkedAt:  sr.LinkedAt,
			})
			spaces[spaceKey(sr.MachineID, sr.Space)] = sr.TodoID
		}
	}

	for _, ar := range alist {
		t, ok := tmap[ar.TodoID]
		if !ok {
			continue
		}
		t.Agents = append(t.Agents, TodoAgent{
			MachineID:   ar.MachineID,
			SessionID:   ar.SessionID,
			LinkedAt:    ar.LinkedAt,
			ReleasedAt:  ar.ReleasedAt,
			Title:       ar.Title,
			Cwd:         ar.Cwd,
			Agent:       ar.Agent,
			StartError:  ar.StartError,
			Source:      ar.Source,
			Via:         ar.Via,
			DismissedAt: ar.DismissedAt,
		})
		if ar.ReleasedAt == nil && ar.DismissedAt == nil && t.DoneAt == nil {
			active[[2]string{ar.MachineID, ar.SessionID}] = t.ID
		}
	}
	for _, t := range tmap {
		if !t.followUpStartFailed() {
			continue
		}
		for _, a := range t.Agents {
			if a.ReleasedAt == nil && a.DismissedAt == nil && a.StartError == "" {
				active[[2]string{a.MachineID, a.SessionID}] = t.ID
			}
		}
	}

	if sst, ok := st.(roundbind.SupervisionStore); ok {
		rows, err := sst.ListTodoSupervision(ctx)
		if err != nil {
			return err
		}
		for _, r := range rows {
			if t, ok := tmap[r.TodoID]; ok {
				t.Supervision = supervisionFromRow(r)
				t.resetReopenedUserCheck(time.Time{})
			}
		}
	}
	if err := s.loadTaskBriefs(ctx); err != nil {
		return err
	}
	threads, err := st.ListTodoThreads(ctx)
	if err != nil {
		return err
	}
	for id, th := range threads {
		if t, ok := tmap[id]; ok {
			t.Thread = &th
		}
	}
	sources, err := st.ListTodoSources(ctx)
	if err != nil {
		return err
	}
	for id, src := range sources {
		if t, ok := tmap[id]; ok {
			t.Source = &src
		}
	}
	for id, st := range s.todoStages(ctx) {
		if t, ok := tmap[id]; ok {
			t.Stage, t.PRURL, t.PRs, t.StageKind, t.Delivery, t.stageVerified, t.Check = st.Stage, st.PR, st.PRs, st.Kind, st.Delivery, st.Verified, st.Check
			t.PRStatus, t.OtherPRs = st.PRStatus, st.otherPRFacts()
			st.applyRuntime(t)
		}
	}

	needsObservations := false
	for _, task := range tmap {
		if len(registeredDeliverables(*task)) > 0 {
			needsObservations = true
			break
		}
	}
	if needsObservations {
		observations, observationErr := s.criterionObservationRows(ctx)
		if observationErr != nil {
			return observationErr
		}
		for id, rows := range observations {
			if task := tmap[id]; task != nil {
				task.criterionObservations = rows
			}
		}
	}
	b.history = records.NewTodoHistory(st, decodeSupervision)
	b.todos = tmap
	b.childrenByTodo, b.closedByRelation, b.byWorkIdentity = nil, nil, nil
	keepFollowUps := map[string]bool{}
	for _, todo := range tmap {
		if !todo.closedForGood() && todo.Supervision != nil && todo.Supervision.Investigation != nil {
			for _, f := range todo.Supervision.Investigation.Items {
				for _, id := range f.Disposition.followUpIDs() {
					keepFollowUps[id] = true
				}
			}
		}
	}
	for _, todo := range tmap {
		if !keepFollowUps[todo.ID] && todo.closedForGood() && b.history.Index(todo.ID, *todo.DoneAt) {
			b.history.SetHandoff(todo.ID, todo.Supervision.handoffOnly())
			todo.Notes, todo.Supervision = "", todo.Supervision.header()
		}
		b.indexTodoLocked(todo, true)
	}
	b.activeBySession = active
	b.spacesByKey = spaces
	b.loaded = true
	b.touched()
	s.todoMarksBaseline(b.todos)
	return nil
}

// openTodoProjects are the project slugs the unfinished todos are filed under, read first when nothing read them
// yet; an error says why they can't be read. The knowledge base asks for them through its Host
// (knowledge_wire.go) to keep a project alive while a to-do is still in it.
func (s *Service) openTodoProjects(ctx context.Context) ([]string, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return nil, err
	}
	var filed []string
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	for _, t := range s.todos.todos {
		if t.DoneAt == nil && t.Project != "" {
			filed = append(filed, t.Project)
		}
	}
	return filed, nil
}

// todosLoaded: the todos were read (the session-list work waits for that rather than reading them on every list).
func (s *Service) todosLoaded() bool {
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	return s.todos.loaded
}

// todosChanged tells the apps to read the todos again ({"type":"todos"}), once the rest of the write is in
// (todosPushSoon).
func (s *Service) todosChanged(ctx context.Context) {
	s.todos.bumpGen()
	s.syncCodexGoalsSoon(ctx)
	if s.originWorkChanged() {
		// New unlinked todos, supervision waits and start failures change TodoReport.Origins; publish them so the
		// hub refreshes the origin conversation even when no agent link changed.
		s.publish(context.WithoutCancel(ctx))
	}
	s.bumpTodoOverlapVersion()
	s.todoRevisionChanged() // seen/restored/Someday come through here too, without moving updated_at
	s.todoChangedSoon()
	s.fleet.told.Changed(toldHost{s})
	s.remindSoon()        // a reminder set, moved or done (todo_plan.go)
	s.boardChanged()      // a to-do closed, reopened or gone leaves "Please verify"
	s.interruptsSoon()    // an interrupted receipt of it may read cancelled, rerouted or done now (interruptions.go)
	s.directionTreeSoon() // its direction's tasks and counts (direction_tree.go)
}

// todosChangedImmediate is todosChanged for a created/deleted to-do: its frame skips the settle and precedes plan/feed.
func (s *Service) todosChangedImmediate(ctx context.Context) {
	s.todosChanged(ctx)
	s.todosPushNow()
}

// todosSettle is how long a {"type":"todos"} waits for the rest of its write. One step of a task writes its to-do from
// several places a few milliseconds apart (the to-do, its report, its check, its supervision, its leader), and every
// event makes every app read the whole list again (#5995): they go out as one.
const todosSettle = 100 * time.Millisecond

// todosPush is the {"type":"todos"} scheduler; its timing and generation live in todopush.
type todosPush = todopush.Scheduler

func (s *Service) todosPushSoon() { s.tpush.Schedule(todosSettle, false, s.sendTodos) }

// todosPushNow sends without the settle delay, taking over a delayed notification already armed.
func (s *Service) todosPushNow() { s.tpush.Schedule(0, true, s.sendTodos) }

func (s *Service) sendTodos() {
	s.todoViewPushed() // every app reads the list again from here (todo_view_push.go)
	s.todosCountSoon() // and the counts view's to-dos follow, read by the manager if no app does (counts_view.go)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s.broadcastEvent(ctx, assistantwire.ChangedEvent{Type: assistantwire.TodosChanged})
}

// linksChanged: which todo an agent works for changed (or a todo's title, or whether it is done): the hub is told
// (the snapshot's TodoReport: it pushes the session lists that look different now) and the herdr marks follow.
func (s *Service) linksChanged(ctx context.Context) {
	s.mcpChanges.Notify()
	s.taskPlanApproval()
	s.publish(context.WithoutCancel(ctx))
	s.syncLinkedTodoTokens()
}

// quietTask: a task opened now from conversation origin is quiet (#1731): it comes from the main conversation while
// the user wants those told only there (its own settings: the main conversation, main_tasks_quiet), or from a
// reporting conversation (#3192, reporters.go). The one place this is decided.
func (s *Service) quietTask(ctx context.Context, origin string) bool {
	if origin == "" {
		return false
	}
	if _, ok := s.reporterOf(ctx, origin); ok {
		return true
	}
	return s.settings(ctx).Main == origin && s.mainTasksQuiet(ctx)
}

// removeTodo deletes todo id from the store and from memory (its agents' and spaces' links with it) and tells the
// apps; db.ErrTodoNotFound when it is not there. The DELETE route and the code that must take back a todo it just
// made (a topic that turned out to be taken, the lark module's thread_open.go) both go through it.
func (s *Service) removeTodo(ctx context.Context, id string) error {
	return s.removeTodoCheckedOpts(ctx, id, nil, true)
}

func (s *Service) removeTodoRollback(ctx context.Context, id string) error {
	return s.removeTodoCheckedOpts(ctx, id, nil, false)
}

func (s *Service) removeTodoChecked(ctx context.Context, id string, check func(Todo) error) error {
	return s.removeTodoCheckedOpts(ctx, id, check, true)
}

func (s *Service) removeTodoCheckedOpts(ctx context.Context, id string, check func(Todo) error, recordReplenishDelete bool) error {
	if err := s.todos.warm(ctx, id); err != nil {
		return err
	}
	var staleChecked []TodoAgent
	var staleGone bool
	if pre, ok := s.todoNow(id); ok {
		staleChecked, staleGone = s.probeConfirmedStaleWorkers(ctx, pre)
	}
	s.todos.writing.Lock()
	var archivedParents []string
	var archivedChild Todo
	var lockedSupervise bool
	unlockDelete := func() {
		if lockedSupervise {
			s.supervise.writeMu.Unlock()
		}
		s.todos.writing.Unlock()
	}
	if current, ok := s.todoNow(id); ok {
		if check != nil {
			if err := check(current); err != nil {
				unlockDelete()
				return err
			}
		}
		if current.Cancelled() && len(s.investigationReceivedFindings(current.ID)) > 0 {
			s.supervise.writeMu.Lock()
			lockedSupervise = true
		}
		err := s.receivedFindingsTransitionError(ctx, current, nil, current.Cancelled())
		if err == nil {
			err = s.investigationParentDeleteError(ctx, current)
		}
		if err == nil && current.Supervision != nil && current.Supervision.Investigation != nil && current.Supervision.Investigation.Version != 0 {
			err = s.investigationTransitionErrorWithProbe(ctx, current, current.Supervision, nil, staleChecked, staleGone)
		}
		if err == nil && lockedSupervise {
			archivedChild = current
			archivedParents, err = setDeletedFollowUpAbandonmentsLocked(ctx, s, current, true)
			if err != nil {
				_, _ = setDeletedFollowUpAbandonmentsLocked(context.WithoutCancel(ctx), s, current, false, archivedParents...)
			}
		}
		if err != nil {
			unlockDelete()
			return err
		}
	}
	if st := s.todoDB(); st != nil {
		if err := st.DeleteTodo(ctx, id); err != nil {
			if len(archivedParents) > 0 {
				_, _ = setDeletedFollowUpAbandonmentsLocked(context.WithoutCancel(ctx), s, archivedChild, false, archivedParents...)
			}
			unlockDelete()
			return err
		}
	}
	s.todos.mu.Lock()
	goneSnap := evictDeletedTodoLocked(s, id)
	s.todos.mu.Unlock()
	if lockedSupervise {
		s.supervise.writeMu.Unlock()
	}
	// Remove the row before dropping its pipeline so an in-flight projection cannot refill the cache.
	s.deleteRolePipeline(ctx, id)
	s.todos.writing.Unlock()
	afterDeletedTodo(ctx, s, goneSnap, id, recordReplenishDelete)
	return nil
}

func evictDeletedTodoLocked(s *Service, id string) *Todo {
	cur, ok := s.todos.todos[id]
	if !ok {
		return nil
	}
	s.todos.deleted.Deleted(id, cur.RequireAcceptedAfter)
	for _, a := range cur.Agents {
		if a.ReleasedAt == nil && a.DismissedAt == nil {
			delete(s.todos.activeBySession, [2]string{a.MachineID, a.SessionID})
		}
	}
	for _, sp := range cur.Spaces {
		delete(s.todos.spacesByKey, sp.MachineID+"/"+sp.Space)
	}
	snap := copyTodoLocked(cur)
	s.todoGone(cur)
	s.todos.indexTodoLocked(cur, false)
	s.todos.history.Promote(id)
	delete(s.todos.todos, id)
	return &snap
}

func afterDeletedTodo(ctx context.Context, s *Service, goneSnap *Todo, id string, recordReplenishDelete bool) {
	if goneSnap != nil {
		s.todoGonePersist(goneSnap)
		s.forgetLocalTodoCategory(id)
		if recordReplenishDelete {
			s.recordAutopullReplenishTodoDeleted(ctx, *goneSnap, s.autopullNow())
		}
	}
	s.autonomyEngine().RetireTodo(s.store(), id)
	s.dismissAgentSendReplyWaitsForTodo("", id, time.Now())
	s.linksChanged(ctx)
	s.todosChangedImmediate(ctx)
}

// createTodo makes a todo (origin and planID set when a plan from an assistant conversation opens it as a task) and
// tells the apps.
func (s *Service) createTodo(ctx context.Context, title, notes, origin, planID string) (Todo, error) {
	return s.newTodo(ctx, title, notes, origin, planID, s.quietTask(ctx, origin))
}

// createTaskTodo is createTodo for a plan's task, in the knowledge-base project the task names (a slug; "" for none).
func (s *Service) createTaskTodo(ctx context.Context, title, notes, origin, planID, project string) (Todo, error) {
	return s.createTaskTodoAs(ctx, "todo_"+randomHex(8), title, notes, origin, planID, project, "", "", "")
}

func (s *Service) createTaskTodoAs(ctx context.Context, id, title, notes, origin, planID, project, inboxItem, audience, directionID string) (Todo, error) {
	return s.insertTodo(ctx, s.newTaskTodoRow(ctx, id, title, notes, origin, planID, project, inboxItem, audience, directionID))
}

func (s *Service) newTaskTodoRow(ctx context.Context, id, title, notes, origin, planID, project, inboxItem, audience, directionID string) db.TodoRow {
	now := time.Now().UTC()
	return db.TodoRow{ID: id, Title: title, Notes: notes, CreatedAt: now, UpdatedAt: now,
		Origin: origin, PlanID: planID, Quiet: s.quietTask(ctx, origin), Project: project, InboxItem: inboxItem, Audience: audience, DirectionID: strings.TrimSpace(directionID)}
}

// newTodo is createTodo, quiet or not as given (a launcher repair's has no conversation and is quiet,
// launcher_repair.go).
func (s *Service) newTodo(ctx context.Context, title, notes, origin, planID string, quiet bool) (Todo, error) {
	return s.newTodoAs(ctx, "todo_"+randomHex(8), title, notes, origin, planID, quiet)
}

// newTodoAs is newTodo with the id given (a question's to-do has its card's, ask_todo.go).
func (s *Service) newTodoAs(ctx context.Context, id, title, notes, origin, planID string, quiet bool) (Todo, error) {
	now := time.Now().UTC()
	return s.insertTodo(ctx, db.TodoRow{ID: id, Title: title, Notes: notes, CreatedAt: now, UpdatedAt: now, Origin: origin, PlanID: planID,
		Quiet: quiet})
}

// insertTodo stores todo row, puts it in memory and tells the apps.
func (s *Service) insertTodo(ctx context.Context, row db.TodoRow, bindings ...*repository.CreateBindings) (Todo, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return Todo{}, err
	}
	row = lifecycle.CreationDefaults(ctx, s.store(), row, row.LifecycleProtected)
	var out Todo
	var err error
	if row.PartOf != "" || len(row.After) > 0 {
		if row.Responsible != nil && row.Responsible.Kind == db.ResponsibleSession && row.Responsible.SessionID != "" {
			if err := s.waitIdleCloseFence(ctx, row.Responsible.MachineID, row.Responsible.SessionID); err != nil {
				return Todo{}, err
			}
		}
		out, err = s.insertPiece(ctx, row, bindings...)
	} else if row.Responsible != nil && row.Responsible.Kind == db.ResponsibleSession && row.Responsible.SessionID != "" {
		if err := s.lockTodoWritingWithIdleFence(ctx, row.Responsible.MachineID, row.Responsible.SessionID); err != nil {
			return Todo{}, err
		}
		out, err = s.putNewTodo(ctx, row, bindings...)
		s.todos.writing.Unlock()
	} else {
		out, err = s.putNewTodo(ctx, row, bindings...)
	}
	if err != nil {
		return Todo{}, err
	}
	s.categoryAfterTodoWrite(ctx, out.ID)
	s.todosChangedImmediate(ctx)
	return out, nil
}

// insertPiece is putNewTodo for a piece of a request: its links checked again and the row stored with todoBook.writing
// held, as editTodo writes them (todo_pieces.go).
func (s *Service) insertPiece(ctx context.Context, row db.TodoRow, bindings ...*repository.CreateBindings) (Todo, error) {
	if f := s.pieceWriteHook; f != nil {
		f(row.ID)
	}
	if row.Responsible != nil && row.Responsible.Kind == db.ResponsibleSession && row.Responsible.SessionID != "" {
		if err := s.lockTodoWritingWithIdleFence(ctx, row.Responsible.MachineID, row.Responsible.SessionID); err != nil {
			return Todo{}, err
		}
	} else {
		s.todos.writing.Lock()
	}
	defer s.todos.writing.Unlock()
	e, err := s.recheckPieces("", db.TodoEdit{PartOf: &row.PartOf, After: &row.After})
	if err != nil {
		return Todo{}, err
	}
	row.PartOf, row.After = *e.PartOf, *e.After
	var binding *repository.CreateBindings
	if len(bindings) > 0 {
		binding = bindings[0]
	}
	s.setCreatedDirection(ctx, &row)
	if store, ok := s.store().(topology.Store); ok {
		err := topology.TransactGraph(ctx, store, time.Now(), func(w topology.Write) error {
			if _, err := w.Lock(ctx, append([]string{row.PartOf}, row.After...)); err != nil {
				return err
			}
			if err := w.Create(ctx, row, binding); err != nil {
				return err
			}
			return bindLegacyAfter(ctx, w, row.ID, row.After)
		})
		if err != nil {
			return Todo{}, err
		}
		s.todos.mu.Lock()
		out := s.addTodoRowLocked(ctx, row)
		s.todos.mu.Unlock()
		return out, nil
	}
	if edges, ok := s.store().(topology.Edges); ok {
		if err := bindLegacyAfter(ctx, edges, row.ID, row.After); err != nil {
			return Todo{}, err
		}
	}
	return s.putNewTodo(ctx, row, bindings...)
}

// putNewTodo is insertTodo's store write and memory, without telling anyone.
func (s *Service) putNewTodo(ctx context.Context, row db.TodoRow, bindings ...*repository.CreateBindings) (Todo, error) {
	if err := db.ValidateTodoAudience(row.Audience); err != nil {
		return Todo{}, err
	}
	if err := db.ValidateTodoItemType(row.ItemType); err != nil {
		return Todo{}, err
	}
	row = lifecycle.CreationDefaults(ctx, s.store(), row, row.LifecycleProtected) // shared insert chokepoint; no-op when review_at already set
	s.setCreatedDirection(ctx, &row)
	if len(bindings) > 0 && bindings[0] != nil {
		st, ok := s.store().(todoRepositoryStore)
		if !ok {
			return Todo{}, repository.Problem("store_unavailable")
		}
		if err := st.CreateTodoWithRepositories(ctx, row, *bindings[0]); err != nil {
			return Todo{}, err
		}
	} else if st := s.todoDB(); st != nil {
		if err := st.CreateTodo(ctx, row); err != nil {
			return Todo{}, err
		}
	}
	s.todos.mu.Lock()
	out := s.addTodoRowLocked(ctx, row)
	s.todos.mu.Unlock()
	return out, nil
}

func todoFromRow(tr db.TodoRow) *Todo {
	images, imageData := todoImageMetadata(tr.ID, tr.Images)
	t := &Todo{
		ID:          tr.ID,
		Title:       tr.Title,
		Notes:       tr.Notes,
		DoneAt:      tr.DoneAt,
		CreatedAt:   tr.CreatedAt,
		UpdatedAt:   tr.UpdatedAt,
		Origin:      tr.Origin,
		PlanID:      tr.PlanID,
		StartError:  tr.StartError,
		DoneBy:      tr.DoneBy,
		DoneReason:  tr.DoneReason,
		ReopenedAt:  tr.ReopenedAt,
		Spaces:      make([]TodoSpace, 0),
		Agents:      make([]TodoAgent, 0),
		Images:      images,
		imageData:   imageData,
		ExternalRun: cloneExternalRun(tr.ExternalRun),
	}
	t.setPlan(tr)
	return t
}

// addTodoRowLocked puts a newly committed row into the book with todos.mu held.
func (s *Service) addTodoRowLocked(ctx context.Context, row db.TodoRow) Todo {
	id := row.ID
	taskview.Judge(ctx, id, true) // the reply to its creator says which it is
	t := todoFromRow(row)
	s.todos.history.Promote(id)
	s.todos.todos[id] = t
	s.todos.indexTodoLocked(t, true)
	return formatOwnedTodo(copyTodoLocked(t))
}

func copyTodoLocked(t *Todo) Todo {
	out := *t
	out.WaitState = ownCopy(t.WaitState)
	if t.Phase.Valid() {
		switch {
		case t.DoneAt != nil:
			out.Phase, out.WaitState = assistantwire.TaskPhaseDone, nil
		case t.ReopenedAt != nil && t.runtimeAt.Before(*t.ReopenedAt):
			out.Phase, out.WaitState = assistantwire.TaskPhaseWorking, nil
		}
	}
	if t.planPending && t.DoneAt == nil && !t.stageVerified && stageIndex(t.Stage) <= stageIndex("develop") {
		out.Stage = "plan" // approval is current, not a rollback of the stored forward-only stage
	}
	out.DoneAt = ownCopy(t.DoneAt)
	out.ReopenedAt = ownCopy(t.ReopenedAt)
	out.CancelledAt = ownCopy(t.CancelledAt)
	out.RestoredAt = ownCopy(t.RestoredAt)
	out.SomedayUntil = ownCopy(t.SomedayUntil)
	out.Spaces = make([]TodoSpace, len(t.Spaces))
	copy(out.Spaces, t.Spaces)
	out.After = slices.Clone(t.After)
	out.Images = slices.Clone(t.Images)
	out.Agents = make([]TodoAgent, len(t.Agents))
	for i, a := range t.Agents {
		out.Agents[i] = a
		out.Agents[i].ReleasedAt = ownCopy(a.ReleasedAt)
		out.Agents[i].DismissedAt = ownCopy(a.DismissedAt)
	}
	out.criterionObservations = slices.Clone(t.criterionObservations)
	out.Supervision = t.Supervision.clone() // callers may edit their copy; never the book's ledger (#36374)
	if t.RolePipeline != nil {
		summary := *t.RolePipeline
		summary.Stages = slices.Clone(t.RolePipeline.Stages)
		summary.LastSwap = ownCopy(t.RolePipeline.LastSwap)
		out.RolePipeline = &summary
	}
	out.Thread = ownCopy(t.Thread)
	out.Source = ownCopy(t.Source)
	out.ExternalRun = cloneExternalRun(t.ExternalRun)
	out.Responsible = todolist.CloneResponsible(t.Responsible)
	return out
}

// formatTodo is a todo as the apps get it: no dismissed agents, the active ones first (newest link first), then those
// that worked for it (latest released first).
func formatTodo(t Todo) Todo {
	return formatTodoWithSupervision(t, t.Supervision.view())
}

// formatOwnedTodo formats a snapshot from copyTodoLocked, taking ownership of its supervision ledger.
func formatOwnedTodo(t Todo) Todo {
	return formatTodoWithSupervision(t, t.Supervision)
}

func formatTodoWithSupervision(t Todo, supervision *Supervision) Todo {
	out := t
	out.Delivery = currentDelivery(t)
	out.StageDone = stageDone(t) // before the wire's done_by hides a cancellation
	if out.Source != nil && out.Source.ReportFullReply {
		source := *out.Source
		source.ReportText = "" // the delivery payload is not part of the to-do list
		out.Source = &source
	}
	// Existing clients use review for cancellation labels and reasons. Keep that wire value; Cancelled covers both the
	// stored marker and legacy review rows whose supervision verdict records the cancellation (#5732).
	if out.Cancelled() {
		// Cancellation is stored as a closed row. Derive its independent outcome at the API boundary so every client,
		// including one without a supervision ledger, can keep it out of Completed (#5732).
		out.directCancel = projection.DirectCancelOverride(out.DoneBy, out.DoneReason)
		if out.CancelledAt == nil {
			out.CancelledAt = out.DoneAt
		}
		if out.CancelledReason == "" {
			out.CancelledReason = out.DoneReason
			if !out.directCancel && out.Supervision != nil {
				for i := len(out.Supervision.Reviews) - 1; i >= 0; i-- {
					if r := out.Supervision.Reviews[i]; r.Verdict == reviewCancelled && r.Note != "" && projection.ReviewCancelApplies(r.At, out.ReopenedAt) {
						out.CancelledReason = r.Note
						break
					}
				}
			}
		}
		out.DoneBy, out.StartError = db.DoneByReview, "" // a cancelled failed start reads as #5322 leaves one (#24264)
	}
	if out.Spaces == nil {
		out.Spaces = []TodoSpace{}
	}
	// Dismissed rows are not returned by the API (#762)
	out.Agents = todolist.OrderAgents(t.Agents, func(a TodoAgent) bool { return a.DismissedAt != nil },
		func(a TodoAgent) time.Time { return a.LinkedAt }, func(a TodoAgent) *time.Time { return a.ReleasedAt })
	out.Supervision = supervision
	if out.Supervision != nil && out.Supervision.State == reviewNeedsUser && triageReviewState(out) != reviewNeedsUser {
		out.Supervision.State = "" // its old review stays in history; only a fresh review may ask the owner again
	}
	projectCriterionReviews(&out)
	return out
}

// ---- reading them ----

// todo is todo id; an error when the todos can't be read.
func (s *Service) todo(ctx context.Context, id string) (Todo, bool, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return Todo{}, false, err
	}
	b := &s.todos
	b.mu.RLock()
	t := b.todos[id]
	if t == nil {
		b.mu.RUnlock()
		return Todo{}, false, nil
	}
	if !b.history.Cold(id) {
		out := copyTodoLocked(t)
		b.mu.RUnlock()
		return out, true, nil
	}
	b.mu.RUnlock()
	rows, err := b.read(ctx, map[string]bool{id: true}, nil)
	if err != nil {
		return Todo{}, false, err
	}
	if len(rows) == 0 {
		// A list may omit corrupt history. A writer must not invent a replacement.
		return Todo{}, false, errors.New("cannot load historical to-do " + id)
	}
	return rows[0], true, nil
}

// warm restores details before a writer can replace a historical ledger.
func (b *todoBook) warm(ctx context.Context, id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.history.WarmLocked(ctx, &b.mu, id, func(notes string, v *Supervision, restoreNotes bool) bool {
		if t := b.todos[id]; t != nil {
			if v == nil && t.Supervision != nil {
				return false
			}
			if restoreNotes {
				t.Notes = notes
			}
			if v != nil && t.Supervision != nil {
				v = ownCopy(v)
				v.Progress = t.Supervision.Progress
			}
			t.Supervision = v
		}
		return true
	})
}

// projectBookRows snapshots selected rows after one unlocked history read.
// Both the selection and projection run under the book read lock.
func projectBookRows[R any](ctx context.Context, b *todoBook, ids map[string]bool, keep func(*Todo) bool, project func(Todo) R, tx ...records.TodoReader) ([]R, error) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	history := b.history
	batch, err := history.BatchLocked(ctx, &b.mu, ids, func(id string) bool {
		return b.todos[id] != nil && (keep == nil || keep(b.todos[id]))
	}, tx...)
	if err != nil {
		return nil, err
	}
	headerOnly := records.HeaderOnly(ctx)
	return records.SelectLocked(b.todos, ids, keep, func(t *Todo) (R, bool) {
		row := *t
		if headerOnly && history.Cold(t.ID) {
			row.After, row.Spaces, row.Agents = slices.Clone(row.After), slices.Clone(row.Spaces), slices.Clone(row.Agents)
			if row.Supervision != nil {
				sv := *row.Supervision
				row.Supervision = &sv
			}
			return project(row), true
		}
		if !history.Detail(t.ID, batch, &row.Notes, &row.Supervision) {
			var zero R
			return zero, false
		}
		out := copyTodoLocked(&row)
		if row.Supervision != t.Supervision && t.Supervision != nil {
			out.Supervision.Progress = t.Supervision.Progress.view()
		}
		return project(out), true
	}), nil
}

func (b *todoBook) read(ctx context.Context, ids map[string]bool, keep func(*Todo) bool, tx ...records.TodoReader) ([]Todo, error) {
	return projectBookRows(ctx, b, ids, keep, func(t Todo) Todo { return t }, tx...)
}

// todoNow is the in-memory projection for state and linkage checks. Use todo for full details.
func (s *Service) todoNow(id string) (Todo, bool) {
	if s == nil {
		return Todo{}, false
	}
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	t, ok := s.todos.todos[id]
	if !ok {
		return Todo{}, false
	}
	return copyTodoLocked(t), true
}

// todosOf are the todos opened from conversation ("*": from any) as tasks; none when they can't be read. A question's
// to-do (ask_todo.go) is no task: it has its own line in the snapshot and its own row in the briefing. It has no origin;
// the skip still keeps one out that carries an old origin, from a database 0453_ask_todo_no_origin.sql hasn't reached.
func (s *Service) todosOf(ctx context.Context, conversation string) []Todo {
	return s.todosWhere(ctx, conversation, nil)
}

// todosWhere is todosOf with only the to-dos keep says yes to (nil: all) copied: a pass that looks at a few of them
// (the open ones) does not copy every finished one first (#5995). keep reads the to-do under the to-dos' lock and must
// not change it.
func (s *Service) todosWhere(ctx context.Context, conversation string, keep func(*Todo) bool) []Todo {
	if s.ensureTodosLoaded(ctx) != nil {
		return nil
	}
	list, _ := s.todos.read(ctx, nil, func(t *Todo) bool {
		return !isAskTodo(t.ID) && (conversation == "*" && taskapp.WildcardTracked(t.Origin, t.Supervision != nil) || conversation != "*" && t.Origin == conversation) && (keep == nil || keep(t))
	})
	return list
}

func trackedTodoHeaders(b *todoBook, keep func(*Todo) bool) []Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return records.SelectLocked(b.todos, nil, func(t *Todo) bool {
		return !isAskTodo(t.ID) && taskapp.WildcardTracked(t.Origin, t.Supervision != nil) && (keep == nil || keep(t))
	}, func(t *Todo) (Todo, bool) { return copyTodoLocked(t), true })
}

// todoView is todo id as the apps get it.
func (s *Service) todoView(ctx context.Context, id string) (json.RawMessage, error) {
	t, ok, err := s.todo(ctx, id)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, db.ErrTodoNotFound
	}
	return json.Marshal(s.withBrief(formatOwnedTodo(t)))
}

// taskOf is the task (a todo opened from an assistant conversation, still open) the agent mid/sid works for.
// Cancelled reports whether the task is cancelled (by review, cancellation marker, or interaction). A legacy cancellation
// is the compatible review marker plus its supervision verdict (#5732), or a failed start its supervisor cancelled after
// it failed, from before #5322 closed one at the review (projection.CancelledFailedStart, #24264).
func (t Todo) Cancelled() bool {
	v := t.Supervision
	if t.CancelledAt != nil || t.DoneBy == db.DoneByCancelled || v == nil || v.state(t) != reviewCancelled {
		return t.CancelledAt != nil || t.DoneBy == db.DoneByCancelled
	}
	last := v.Reviews[max(len(v.Reviews), 1)-1:] // the ledger's last review; none when it has none
	return t.DoneBy == db.DoneByReview || len(last) == 1 &&
		projection.CancelledFailedStart(t.StartError, t.DoneBy, t.DoneAt, last[0].Verdict, last[0].At)
}

// failedStart: its agent did not start, and it still waits on the owner. Such a to-do is stored done with its
// start_error (#1077, failTodo), but nothing was done: the To-dos SOP keeps it open (todo-status-sop.md rule 1), a
// retry or a plan's todo_id reopens it, and the assistant's snapshot counts it open while the app does. A cancelled one
// is closed for good.
func (t Todo) failedStart() bool {
	return t.DoneAt != nil && t.StartError != "" && !t.Cancelled()
}

func (t Todo) hasPriorAgentRound() bool {
	return taskapp.HasPriorAgentRound(len(t.Agents), func(i int) (string, bool, bool) {
		return t.Agents[i].SessionID, t.Agents[i].DismissedAt != nil, t.Agents[i].StartError != ""
	})
}
func (t Todo) hasPriorNonReviewWorker() bool {
	return taskapp.HasPriorNonReviewWorker(len(t.Agents), func(i int) (string, bool, bool, bool) {
		return t.Agents[i].SessionID, t.Agents[i].DismissedAt != nil, t.Agents[i].StartError != "", t.Agents[i].Source == sourceReview
	})
}
func (t Todo) followUpStartFailed() bool { return t.failedStart() && t.hasPriorAgentRound() }

// closedForGood: done (by hand, by the hub's judge or a review) or cancelled, and not a failed start that still waits
// on the owner. Only such a to-do is refused as "already done" where a failed start is taken up again.
func (t Todo) closedForGood() bool {
	return t.DoneAt != nil && !t.failedStart()
}

// AgentAborted reports whether the agent (machineID, sessionID) was let go, replaced or reassigned.
func (t Todo) AgentAborted(machineID, sessionID string) bool {
	for _, a := range t.Agents {
		if a.MachineID == machineID && a.SessionID == sessionID {
			return a.ReleasedAt != nil || a.DismissedAt != nil
		}
	}
	return false
}

func (s *Service) taskOf(ctx context.Context, mid, sid string) (Todo, bool) {
	if s.ensureTodosLoaded(ctx) != nil {
		return Todo{}, false
	}
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	id, ok := s.todos.activeBySession[[2]string{mid, sid}]
	if !ok {
		return Todo{}, false
	}
	t := s.todos.todos[id]
	if t == nil || t.Origin == "" || t.DoneAt != nil && !t.followUpStartFailed() {
		return Todo{}, false
	}
	return copyTodoLocked(t), true
}

// completedTodo reports whether mid/sid still belongs to a completed todo and no open one, or to an open task whose
// timeout holds automatic follow-ups. Unlike closedTaskOf, manual todos and user completions count too: a new turn
// alone does not authorize automatic follow-ups.
func (s *Service) completedTodo(ctx context.Context, mid, sid string) (bool, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return false, err
	}
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	if id, open := s.todos.activeBySession[[2]string{mid, sid}]; open {
		t := s.todos.todos[id]
		return t != nil && (t.Supervision.state(*t) == reviewTimedOut || t.Supervision.state(*t) == reviewClosing), nil
	}
	for _, t := range s.todos.todos {
		if t.DoneAt == nil {
			continue
		}
		for _, a := range t.Agents {
			if a.MachineID == mid && a.SessionID == sid && a.ReleasedAt == nil && a.DismissedAt == nil {
				return true, nil
			}
		}
	}
	return false, nil
}

// closedTaskOf is the task the hub closed (judged done, or accepted by its supervisor) the agent mid/sid still belongs
// to: linked, neither released nor dismissed, and working for no open todo since; the one closed last when there are
// several (#5892). Cancelled tasks and ones the user closed stay theirs to reopen, even when an agent starts work.
func (s *Service) closedTaskOf(ctx context.Context, mid, sid string) (Todo, bool) {
	if s.ensureTodosLoaded(ctx) != nil {
		return Todo{}, false
	}
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	if _, open := s.todos.activeBySession[[2]string{mid, sid}]; open {
		return Todo{}, false
	}
	var found *Todo
	for _, t := range s.todos.todos {
		if !hubClosedTask(t) || found != nil && !t.DoneAt.After(*found.DoneAt) {
			continue
		}
		for _, a := range t.Agents {
			if a.MachineID == mid && a.SessionID == sid && a.ReleasedAt == nil && a.DismissedAt == nil {
				found = t
				break
			}
		}
	}
	if found == nil {
		return Todo{}, false
	}
	return copyTodoLocked(found), true
}

// hubClosedTask: t is a task the hub closed, judged done or accepted by a review, and not cancelled: more work for it
// may open it again (closedTaskOf, routeToTaskAs). Older cancellations used done_by=review; the ledger keeps their
// verdict. Cancelled tasks and ones the user closed stay theirs to reopen.
func hubClosedTask(t *Todo) bool {
	return t.Origin != "" && t.DoneAt != nil && t.StartError == "" && (t.DoneBy == db.DoneByAuto || t.DoneBy == db.DoneByReview) &&
		t.Supervision.state(*t) != reviewCancelled
}

// ---- HTTP ----

var errTodosUnavailable = errors.New("todos service unavailable")

func ownerReadCloseCtx(ctx context.Context, r *http.Request) context.Context {
	return lifecycleapi.OwnerReadCloseCtx(ctx, r)
}

func (s *Service) todoRoutes() {
	s.parkWatchRoutes()
	s.criterionEvidenceRefreshRoutes()
	s.todoCategoryRoutes()
	s.todoImageRoutes()
	s.handleTodoAndTask("GET /api/v1/todos/{id}/reports/{report}", assistantwire.RouteTaskReport, cardreport.Handler(func() cardreport.Store {
		st, _ := s.store().(cardreport.Store)
		return st
	}))
	s.todoRepositoryRoutes()
	s.workspaceNamingRoutes()
	s.taskWorkspaceRoutes()
	s.taskReviewDismissalRoutes()
	s.taskDecisionLaterRoutes()
	s.todoDecisionRoutes()
	s.outsideDecisionRoutes()
	s.handleTodoAndTask(assistantwire.RouteSourceTodo, assistantwire.RouteTaskFromSource, lifecycle.SourceTodoHandler(func() lifecycle.SettingsReader { return s.store() }, s.publishSourceTodo))
	s.todoThreadRoutes()
	s.todoSeenRoutes()
	s.todoMarkRoutes()
	s.todoRetitleRoute()
	s.todoReorganizeRoute()
	s.todoDecisionsBatchRoute()
	s.todoAcceptVerificationsRoute()
	s.todoBlockersRoutes()
	projecttodo.Routes(projectTodoHost{s}, s.handle)      // the integration's routes (assistant/todo/projecttodo)
	projecttodo.AdminRoutes(projectTodoHost{s}, s.handle) // the owner's admin commands
	s.todoMergeTrainRoutes()
	s.todoTopologyOpsRoutes()
	s.todoImportRoutes()
	s.todoViewRoutes()
	s.todoHandoffRoutes()
	s.todoAskRoutes()
	s.todoTimelineRoutes()
	s.todoCausalTraceRoutes()
	s.todoExternalRunRoute()
	s.taskResultRoutes()
	// GET /api/v1/todos: list all todos (newest created_at first), agents sorted (active first, then released); a todo
	// waiting for the owner carries its ask (todo_ask.go), an open one nobody works on why (tasks_orphan.go); each its
	// view, and the list its counts (todo_view_routes.go); to an extension's token without the to-dos it is not shown,
	// marked partial when one it cannot be told about yet is left out, 503 when the store cannot tell (todo_scope.go).
	// Without parameters the answer is complete. ?closed_limit= bounds the closed rows for clients that opt in
	// (todo_pagination.go). With ?limit or ?cursor it answers one page of the whole list and how to read the next.
	s.handle("GET /api/v1/todos", func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		limit, after, paged, err := todolist.ListPageQuery(query)
		if err != nil {
			code := "invalid_todo_limit"
			if errors.Is(err, errTodoPageCursor) {
				code = "invalid_todo_cursor"
			}
			apierr.WriteCode(w, http.StatusBadRequest, code, err)
			return
		}
		closedLimit, boundedClosed := 0, false
		if !paged {
			closedLimit, boundedClosed, err = todolist.ClosedLimitQuery(query)
			if err != nil {
				apierr.WriteCode(w, http.StatusBadRequest, "invalid_todo_closed_limit", err)
				return
			}
		}
		hot, err := todolist.ParseQuery(query.Get("closed_window"), paged || boundedClosed)
		if err != nil {
			apierr.WriteCode(w, http.StatusBadRequest, "invalid_closed_window", err)
			return
		}
		filterConvID := strings.TrimSpace(query.Get("conversation_id"))
		filterRelatedConvID := strings.TrimSpace(query.Get("related_conversation_id"))
		filterWaitingKind, err := tododir.WaitingKind(query.Get("waiting_kind"))
		if err != nil {
			apierr.WriteCode(w, http.StatusBadRequest, "invalid_todo_waiting_kind", err)
			return
		}
		fields, err := todolist.ParseFields(query, todoFieldsFull, todoFieldsList, todoFieldsNotes)
		if err != nil {
			apierr.WriteCode(w, http.StatusBadRequest, assistantwire.CodeInvalidTodoFields, err)
			return
		}
		filtered := filterConvID != "" || filterRelatedConvID != "" || filterWaitingKind != ""
		key := todoListQuery{
			closedLimit:         closedLimit,
			limit:               limit,
			paged:               paged,
			fields:              fields,
			conversation:        filterConvID,
			relatedConversation: filterRelatedConvID,
			waitingKind:         filterWaitingKind,
		}
		if after != nil {
			key.after = *after
		}
		if hot {
			key.closedWindow = todolist.Cutoff(s.todoViewNow()).Unix()
		}
		s.serveCachedTodoList(w, r, key, func(w http.ResponseWriter, ctx context.Context) {
			revision := s.trevision.listRevision()
			w.Header().Set(assistantwire.TodoWriteSeqHeader, strconv.FormatUint(revision.rows, 10))
			isExtension := r.Header.Get(RoleHeader) == roleExtension
			snapshot, err := s.readTodoList(ownerReadCloseCtx(ctx, r), true)
			if err != nil {
				apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
				return
			}
			list, p, cfg := snapshot.rows, snapshot.projection, snapshot.settings
			var counts assistantwire.TodoCounts
			if !paged {
				counts = p.counts()
			}
			partial := false
			if isExtension {
				if list, partial, err = s.extensionRows(ctx, list, p); err != nil {
					apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
					return
				}
			}
			var sharedBlockers []assistantwire.TodoSharedBlocker
			var board *assistantwire.TodoBoardProjection
			var metadata assistantwire.TodoReadMetadata
			var countRevision string
			var prefs todoRevisionPrefs
			var directions map[string]string
			if !isExtension {
				metadata = todoReadMetadataOf(cfg)
				sharedBlockers = p.sharedBlockers()
				prefs = todoRevisionPrefsOf(cfg)
				if prefs.V2 || !paged {
					directions = s.todoDirectionLabels(ctx, cfg)
					observeTodoListInput(ctx, directions, func(ctx context.Context) map[string]string { return s.todoDirectionLabels(ctx, cfg) })
				}
				if prefs.V2 {
					populateTodoParentTitles(list)
					s.observeTodoDirectionAliases(ctx, list)
					s.populateTodoEffectiveDirections(list, directions)
					if !paged {
						// The board is the same complete projection as Counts. The closed_limit option bounds the rows a list
						// client has to parse; it does not silently create a second, smaller set of board totals.
						board = s.todoBoardOf(ctx, list, p, directions, todoBoardOptions{foldChildren: prefs.FoldChildren, listCounts: &counts})
						board.Due = duegroups.Board(p.facts, func(i int) bool { section, _ := classifyBoardSection(list[i]); return isBoardOpenSection(section) }, s.todoViewNow(), zoneOf(cfg.Timezone))
						if p.taskListErr == nil && revision.rows == s.trevision.writes.Load() {
							countRevision = s.todoCountRevision(revision.rows, cfg, board.Counts)
						}
					}
				}
			}
			if filtered {
				var related map[string]bool
				if filterRelatedConvID != "" {
					related = todolist.RelatedConversationIDs(list, filterRelatedConvID, taskConversationFields)
				}
				matched := make([]listedTodo, 0, len(list))
				for _, row := range list {
					if filterConvID != "" && row.ConversationID != filterConvID {
						continue
					}
					if filterRelatedConvID != "" && !related[row.ID] {
						continue
					}
					if filterWaitingKind != "" && row.WaitingKind != filterWaitingKind {
						continue
					}
					matched = append(matched, row)
				}
				list = matched
			}
			var closedNext string
			var closedHasMore bool
			if boundedClosed {
				list, closedNext, closedHasMore = boundedTodoList(list, closedLimit)
			}
			if key.closedWindow != 0 {
				var boundary listedTodo
				list, boundary, closedHasMore = todolist.Select(list, time.Unix(key.closedWindow, 0).UTC(), func(row listedTodo) todolist.Meta { return hotTodoMeta(&row.Todo) })
				if closedHasMore {
					closedNext = todolist.ContinueAfter(boundary.CreatedAt, boundary.ID)
				}
			}
			categoriesRead := !fullRole(r) || s.decorateTodoCategories(ctx, list)
			if !categoriesRead {
				rejectTodoListCache(ctx)
			}
			if paged {
				writeTodoPage(w, list, p, sharedBlockers, limit, after, fields)
				return
			}
			if !isExtension && !filtered && categoriesRead && p.taskListErr == nil {
				s.tagTodoRevision(w, revision, p, prefs, directions)
				if w.Header().Get(assistantwire.TodoRevisionHeader) == "" {
					rejectTodoListCache(ctx)
				}
			}
			response := todosList{
				TodoReadMetadata: metadata,
				TodoBoardRead: assistantwire.TodoBoardRead{
					CountRevision: countRevision, SharedBlockers: sharedBlockers, Board: board,
				},
				TodoClosedWindow: assistantwire.TodoClosedWindow{ClosedNextCursor: closedNext, ClosedHasMore: closedHasMore},
				Todos:            list,
				Counts:           counts,
				TodoWriteSeq:     revision.rows,
				Partial:          partial,
			}
			switch fields {
			case todoFieldsList:
				rows := make([]todoListRow, len(list))
				for i := range list {
					rows[i] = list[i].listRow()
				}
				apierr.WriteJSON(w, projectedTodosList{todosList: response, Todos: rows})
			case todoFieldsNotes:
				rows := make([]todoNotesRow, len(list))
				for i := range list {
					rows[i] = list[i].notesRow()
				}
				apierr.WriteJSON(w, notesTodosList{todosList: response, Todos: rows})
			default:
				apierr.WriteJSON(w, response)
			}
		})
	})
	s.handle("GET /api/v1/todos/revision", s.todoRevisionRead)

	// POST /api/v1/todos: create todo {title, notes, due_at | due_date, remind_at, priority, project, kind}; kind concern
	// records one of the owner's concerns (concerns.go): it closes only once its outcome is reported (…/decisions
	// {source: "reported"}).
	s.handleTodoAndTask("POST /api/v1/todos", assistantwire.RouteTaskCreate, lifecycleapi.ServeCreate(todoWriter, s.todosReadable, func(ctx context.Context, w http.ResponseWriter, r *http.Request, core bool) error {
		var in struct {
			Title                 assistantwire.TaskTitle `json:"title"`
			Notes                 string                  `json:"notes"`
			Images                []todoImageInputJSON    `json:"images"`
			Project               *string                 `json:"project"`
			Kind                  string                  `json:"kind"`
			RequireAcceptedAfter  *bool                   `json:"require_accepted_after"`
			OwnerRequested        *bool                   `json:"owner_requested"`
			OwnerPriorityOverride *bool                   `json:"owner_priority_override"`
			RepositoryBindings    json.RawMessage         `json:"repository_bindings"`
			Responsible           json.RawMessage         `json:"responsible"`
			todoPlanIn
		}
		if err := decodeLargeBody(w, r, &in, proto.MessageBodyLimit); err != nil {
			writeBodyErr(w, err, err)
			return nil
		}
		images, imageStatus, err := parseTodoImages(in.Images)
		if err != nil {
			apierr.Write(w, imageStatus, err)
			return nil
		}
		title, kind, plan, ownerReq, ok := lifecycleapi.ParseCreatePlan(w, core, fullRole(r), string(in.Title), in.Kind,
			in.Responsible, in.RequireAcceptedAfter, in.OwnerRequested, in.OwnerPriorityOverride, in.todoPlanIn, errRequestGateRoot)
		if !ok {
			return nil
		}
		if err := s.setTodoProject(ctx, in.Project, &plan); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return nil
		}
		bindings, err := parseCreateBindings(in.RepositoryBindings)
		if err == nil {
			err = s.resolveCreateBindings(ctx, bindings) // before the store, outside todos.writing
		}
		if err != nil {
			taskRepositoriesError(w, err)
			return nil
		}
		var resTodo Todo
		if kind == db.KindConcern {
			resTodo, err = s.createConcernWithImages(ctx, title, strings.TrimSpace(in.Notes), plan, ownerReq, images, bindings)
		} else {
			resTodo, err = s.createPlainTodoWithImages(ctx, title, in.Notes, plan, ownerReq, images, bindings)
		}
		if bindings != nil && err != nil {
			taskRepositoriesError(w, err)
			return nil
		}
		if err != nil {
			return err
		}
		if core {
			s.writeTaskReply(w, resTodo)
			return nil
		}
		if fullRole(r) {
			s.decorateTodoCategory(ctx, &resTodo)
		}
		apierr.WriteJSON(w, map[string]any{"todo": resTodo})
		return nil
	}, errConcernNoStore))

	// PATCH /api/v1/todos/{id}: update title, notes, done, due_at | due_date, remind_at, priority, project ("" clears it),
	// part_of ("" clears it), after ([] clears it), and responsible (null clears it), checked as todo_pieces.go and
	// todo_responsible.go say
	s.handleTodoAndTask("PATCH /api/v1/todos/{id}", assistantwire.RouteTaskEdit, lifecycleapi.ServePatch(
		todoWriter, s.todosReadable,
		func(id string) (bool, string, string, bool) {
			cur, ok := s.todoNow(id)
			return cur.OwnerRequested, cur.WaitingKind, cur.WaitingOn, ok
		},
		func(ctx context.Context, w http.ResponseWriter, r *http.Request, id string, e db.TodoEdit, inProject *string, inPartOf, inAfter json.RawMessage, ownerCancelID string, closeWarnings *[]assistantwire.TodoCloseBlocker) (bool, error) {
			cur, ok := s.todoNow(id)
			if !ok {
				return false, db.ErrTodoNotFound
			}
			if err := s.setTodoProject(ctx, inProject, &e); err != nil {
				apierr.Write(w, http.StatusBadRequest, err)
				return true, nil
			}
			ext := r.Header.Get(RoleHeader) == roleExtension
			pieces, err := pieceArgs(inPartOf, inAfter)
			if err == nil && pieces.set() && cur.isConcern() {
				err = errors.New("a concern is no piece of a request")
			}
			var links db.TodoEdit
			if err == nil {
				if ext {
					var handled bool
					links, err, handled = s.checkPiecesForExtension(ctx, w, id, pieces)
					if handled {
						return true, nil
					}
				} else {
					links, err = s.checkPieces(id, pieces)
				}
			}
			if err != nil {
				apierr.Write(w, http.StatusBadRequest, err)
				return true, nil
			}
			e.PartOf, e.After = links.PartOf, links.After
			var stillRunning *taskCloseWork
			if e.Done != nil && *e.Done {
				ctx = context.WithValue(ctx, stillRunningRecorderKey{}, func(work *taskCloseWork) { stillRunning = work })
				if fullRole(r) && !ext {
					ctx = lifecycleapi.WithOwnerOutsideWithdraw(ownerPressedClose(ctx, cur))
				}
			}
			var observation *todoWriteObservation
			if !ext && !taskItemRequest(r) {
				newParent := ""
				if e.PartOf != nil {
					newParent = *e.PartOf
				}
				observation = s.observeTodoWrite(ctx, id, newParent, e.Done != nil)
			}
			var resTodo Todo
			if ownerCancelID != "" {
				resTodo, err = recoverOwnerCancelTodo(ctx, s, id, "", e.ExpectedVersion, ownerCancelID, false, true)
			} else {
				resTodo, err = s.editTodo(ctx, id, e)
			}
			if err != nil {
				return false, err
			}
			if ext {
				if taskItemRequest(r) {
					if !s.extensionTaskAllowed(w, r, resTodo, nil) {
						return true, nil
					}
				} else if !s.extensionTodoAllowed(ctx, w, id, &resTodo, nil) {
					return true, nil
				}
			}
			if taskItemRequest(r) {
				apierr.WriteJSON(w, assistantwire.TaskWriteReply{Task: s.taskWritten(resTodo), StillRunning: stillRunning.stillRunning(), CloseWarnings: *closeWarnings})
				return true, nil
			}
			if fullRole(r) {
				s.decorateTodoCategory(ctx, &resTodo)
			}
			reply := s.todoWriteReply(ownerReadCloseCtx(ctx, r), id, observation, &resTodo)
			reply.StillRunning, reply.CloseWarnings = stillRunning.stillRunning(), *closeWarnings
			apierr.WriteJSON(w, reply)
			return true, nil
		},
		isOutsideStoreError,
		func(err error) bool {
			return errors.Is(err, errOutsideDecisionPending) || isInvestigationGuardError(err)
		},
		func(err error) bool { var hold *taskCloseHoldError; return errors.As(err, &hold) },
		func(err error) bool { var pe *pieceError; return errors.As(err, &pe) },
		func(ctx context.Context, r *http.Request, id string, done *bool, err error) {
			if done != nil && *done && r.Header.Get(RoleHeader) != roleExtension && fullRole(r) {
				if latest, ok := s.todoNow(id); ok {
					s.notifySupervisorInvestigationReviewBlocked(ctx, latest, err)
				}
			}
		},
		func(ctx context.Context, w http.ResponseWriter, r *http.Request, id string, inPartOf, inAfter json.RawMessage) (error, bool) {
			if r.Header.Get(RoleHeader) != roleExtension {
				return nil, false
			}
			pieces, _ := pieceArgs(inPartOf, inAfter)
			_, sanitized, handled := s.checkPiecesForExtension(ctx, w, id, pieces)
			return sanitized, handled
		},
	))

	s.handleTodoAndTask(assistantwire.RouteTodoCancel, assistantwire.RouteTaskCancel, lifecycleapi.ServeCancel(todoCancelHost{s}))

	// DELETE /api/v1/todos/{id}: delete todo
	s.handleTodoAndTask("DELETE /api/v1/todos/{id}", assistantwire.RouteTaskDelete, lifecycleapi.ServeDelete(
		s.todosReadable,
		func(ctx context.Context, w http.ResponseWriter, r *http.Request, id string) error {
			if _, ok := s.todoNow(id); !ok {
				return db.ErrTodoNotFound
			}
			var obs *todoWriteObservation
			if !taskItemRequest(r) {
				obs = s.observeTodoWrite(ctx, id, "", true)
			}
			if decisionID := lifecycleapi.OwnerCancelDecision(ctx); decisionID != "" {
				if _, err := recoverOwnerCancelTodo(ctx, s, id, "", lifecycleapi.OwnerCancelExpectedVersion(ctx), decisionID, true, false); err != nil {
					return err
				}
			} else {
				if err := s.withdrawOutsideForOwnerBacking(ctx, id); err != nil {
					return err
				}
				if err := s.deleteTodo(ctx, id); err != nil {
					return err
				}
			}
			if taskItemRequest(r) {
				apierr.WriteJSON(w, assistantwire.TaskWriteOK{OK: true})
				return nil
			}
			apierr.WriteJSON(w, s.todoWriteReply(ctx, id, obs, nil))
			return nil
		},
		isOutsideStoreError,
		func(err error) bool {
			return errors.Is(err, errOutsideDecisionPending) || isInvestigationGuardError(err)
		},
		func(ctx context.Context, id string, err error) {
			if latest, ok := s.todoNow(id); ok {
				s.notifySupervisorInvestigationReviewBlocked(ctx, latest, err)
			}
		},
	))

	s.handleTodoAndTask("PUT /api/v1/todos/{id}/spaces/{mid}/{space...}", assistantwire.RouteTaskPutSpace, lifecycleapi.ServeLinkSpace(
		todoWriter, s.todosReadable,
		func(id string) (bool, bool) { t, ok := s.todoNow(id); return t.DoneAt != nil, ok },
		s.spaceTakeRefused, s.linkTodoSpace, todoErr,
	))
	s.handleTodoAndTask("DELETE /api/v1/todos/{id}/spaces/{mid}/{space...}", assistantwire.RouteTaskDeleteSpace, lifecycleapi.ServeUnlinkSpace(
		todoWriter, s.todosReadable,
		func(id string) bool { _, ok := s.todoNow(id); return ok },
		s.unlinkTodoSpace, todoErr,
	))

	// PUT /api/v1/todos/{id}/agents/{mid}/{sid}: link existing agent
	s.handleTodoAndTask("PUT /api/v1/todos/{id}/agents/{mid}/{sid}", assistantwire.RouteTaskBindAgent, lifecycleapi.ServeBindAgent(
		todoWriter, s.todosReadable,
		func(id string) (bool, bool) { t, ok := s.todoNow(id); return t.DoneAt != nil, ok },
		func(w http.ResponseWriter, r *http.Request, todoID, mid, sid string) {

			var title, cwd, agent, startErr string
			c, found, getErr := s.sessionNow(r.Context(), mid, sid)
			if found {
				title, cwd, agent, startErr = c.Title, c.Cwd, c.Agent, c.StartError
			}
			// A run its computer does not list answers by the computer. On one that is on, the owner's token gets 409
			// agent_not_listed, to be tried again, only when the live node confirms the session missing
			// (probeUnlistedSession): an id the computer never lists (a guessed one: a T3 Code thread started over MCP is
			// not "t3code-" and its UUID, docs/integrations/engines.md) would otherwise be a link no state ever reaches, its
			// task "working" for good (#27110), while the hub's cached read also misses a session during a reconnect or a
			// slow list push, so a miss the node does not confirm (unknown) links as before (#27139). It also links one on
			// a computer that is off or gone, where nothing can tell.
			// An extension's token takes no run it cannot be shown (todo_scope.go): one in a hidden space or one off a
			// to-do it is not shown answers 404, and an unlisted one, whose space cannot be told, answers by the computer
			// whatever it stands (#12216): 404 machine_not_found for a computer that is not one of the hub's, 503
			// machine_offline for one that is off now.
			extension := r.Header.Get(RoleHeader) == roleExtension
			if !found {
				switch s.takeComputer(r.Context(), mid, getErr) {
				case standingComputerRemoved:
					if extension {
						apierr.WriteCode(w, http.StatusNotFound, "machine_not_found", i18n.Err("assistant-todos.machine_not_found"))
						return
					}
				case standingComputerOffline:
					if extension {
						w.Header().Set("Retry-After", strconv.Itoa(todoTakeOfflineRetrySeconds))
						apierr.WriteCode(w, http.StatusServiceUnavailable, "machine_offline", i18n.Err("assistant-todos.machine_offline"))
						return
					}
				default:
					if extension || s.probeUnlistedSession(r.Context(), mid, sid, false) == sessionPresenceMissing {
						w.Header().Set("Retry-After", strconv.Itoa(todoTakeRetrySeconds))
						apierr.WriteCode(w, http.StatusConflict, "agent_not_listed", i18n.Err("assistant-todos.agent_not_listed"))
						return
					}
				}
			}
			if extension {
				if s.todoTakeRefused(r.Context(), mid, c) {
					apierr.Write(w, http.StatusNotFound, errors.New("agent not found"))
					return
				}
			}
			if err := s.linkTodoAgentMembership(r.Context(), todoID, mid, sid, title, cwd, agent, startErr, "manual", "", todoAgentLinkMode{handedOver: func(t Todo) bool {
				return !slices.ContainsFunc(t.Agents, func(a TodoAgent) bool { return a.active() && a.MachineID == mid && a.SessionID == sid })
			}}); err != nil { // linked again, it is only refreshed
				todoErr(w, err)
				return
			}
			s.superviseLinkedTodo(r.Context(), todoID) // the user's own todo gets a supervisor (agent_tasks.go)
			apierr.WriteJSON(w, map[string]any{"ok": true})
		}))

	// DELETE /api/v1/todos/{id}/agents/{mid}/{sid}: unlink agent (soft unlink: dismissed_at + released_at #762)
	s.handleTodoAndTask("DELETE /api/v1/todos/{id}/agents/{mid}/{sid}", assistantwire.RouteTaskUnbindAgent, lifecycleapi.ServeUnbindAgent(
		todoWriter, s.todosReadable,
		func(todoID, mid, sid string) (bool, bool) {
			target, ok := s.todoNow(todoID)
			return ok, slices.ContainsFunc(target.Agents, func(a TodoAgent) bool { return a.MachineID == mid && a.SessionID == sid })
		},
		s.loadWork,
		func(w http.ResponseWriter, r *http.Request, todoID, mid, sid string) {

			key := [2]string{mid, sid}
			s.todos.writing.Lock()
			if st := s.todoDB(); st != nil {
				if err := st.UnlinkTodoAgent(r.Context(), todoID, mid, sid); err != nil {
					s.todos.writing.Unlock()
					todoErr(w, err)
					return
				}
			}

			now := time.Now().UTC()
			var unlinkedCwd string
			var detached bool
			s.todos.mu.Lock()
			if target, ok := s.todos.todos[todoID]; ok {
				for i := range target.Agents {
					if target.Agents[i].MachineID == mid && target.Agents[i].SessionID == sid {
						detached = target.Agents[i].DismissedAt == nil
						unlinkedCwd = target.Agents[i].Cwd
						target.Agents[i].ReleasedAt = &now
						target.Agents[i].DismissedAt = &now
						break
					}
				}
				target.UpdatedAt = now
			}
			if s.todos.activeBySession[key] == todoID {
				delete(s.todos.activeBySession, key)
			}
			_, stillAttached := s.todos.activeBySession[key]
			s.todos.unlockMutated(todoID)
			var retired *db.SessionWork
			var hiddenCard string
			if detached && !stillAttached {
				retired, hiddenCard = s.retireDetachedRetry(key, now)
			}
			s.todos.writing.Unlock()

			if retired != nil {
				s.saveWork(*retired)
				if hiddenCard != "" {
					s.recordEnd(hiddenCard, "cancelled", nil)
				}
				s.bindRetiredTurn(key, now, false)
			}
			s.linksChanged(r.Context())
			s.todosChanged(r.Context())
			if unlinkedCwd != "" {
				s.drainWorkspaceQueue(r.Context(), mid, unlinkedCwd)
			}
			apierr.WriteJSON(w, map[string]any{"ok": true})
		}))
}

// ---- writing them ----

// linkTodoSpace links a space to todoID and attaches all current online agents in that space.
func (s *Service) linkTodoSpace(ctx context.Context, todoID, mid, space string) (int, error) {
	s.todos.writing.Lock()
	now := time.Now().UTC()
	spKey := spaceKey(mid, space)

	var oldTodoID string
	// The links in an assistant space of the to-do it takes the space from stay (spaceLinksOf), in the same write: memory
	// is the store's while todoBook.writing is held.
	s.todos.mu.RLock()
	holder := s.todos.spacesByKey[spKey]
	s.todos.mu.RUnlock()
	var keep db.KeptLinks
	if holder != "" && holder != todoID {
		keep = s.spaceLinksOf(holder, mid, spKey, now)
	}
	if st := s.todoDB(); st != nil {
		var err error
		oldTodoID, err = st.LinkTodoSpace(ctx, todoID, mid, space, now, keep)
		if err != nil {
			s.todos.writing.Unlock()
			return 0, err
		}
	} else {
		s.todos.mu.RLock()
		t, ok := s.todos.todos[todoID]
		if ok {
			if oldID, has := s.todos.spacesByKey[spKey]; has && oldID != todoID {
				oldTodoID = oldID
			}
		}
		done := ok && t.DoneAt != nil
		s.todos.mu.RUnlock()
		if !ok {
			s.todos.writing.Unlock()
			return 0, db.ErrTodoNotFound
		}
		if done {
			s.todos.writing.Unlock()
			return 0, db.ErrTodoCompleted
		}
	}

	s.todos.mu.Lock()
	// Clean up from old todo if space belonged to another todo
	if oldTodoID != "" && oldTodoID != todoID {
		if oldTodoID == holder {
			s.keepLinksLocked(oldTodoID, mid, spKey, keep)
		}
		if oldT, ok := s.todos.todos[oldTodoID]; ok {
			s.todos.dropSpaceLocked(oldT, mid, space, now)
		}
	}

	// Add or update in target todo
	if target := s.todos.todos[todoID]; target != nil {
		spFound := false
		for i := range target.Spaces {
			if target.Spaces[i].MachineID == mid && target.Spaces[i].Space == space {
				target.Spaces[i].LinkedAt = now
				spFound = true
				break
			}
		}
		if !spFound {
			target.Spaces = append(target.Spaces, TodoSpace{MachineID: mid, Space: space, LinkedAt: now})
		}
		s.todos.spacesByKey[spKey] = todoID
		target.UpdatedAt = now
	}
	s.todos.unlockMutated(todoID)
	s.todos.writing.Unlock()

	// Link all online agents currently in this space
	linkedCount := 0
	list, _ := s.sessions(ctx, mid)
	for _, c := range list {
		if sessionSpaceKey(mid, c) != spKey || c.Status == proto.StatusOffline {
			continue
		}
		if linked, err := s.linkTodoSpaceAgent(ctx, todoID, mid, spKey, now, c); err == nil && linked {
			linkedCount++
		}
	}
	if linkedCount > 0 {
		s.markRound(ctx, todoID, time.Time{})
	}

	s.linksChanged(ctx)
	s.todosChanged(ctx)
	return linkedCount, nil
}

// applyTodoRow puts a todo's row as it now is in the store into memory and lets everything that follows from done
// happen as for the user's PATCH: its agents' links count again or no longer do (sessions lose or regain the todo,
// the nodes' persona_todo tokens follow), and the apps refetch. guard, when given, is checked under the lock first
// (false: nothing changes); false also when the todo is gone.
func (s *Service) applyTodoRow(ctx context.Context, id string, row db.TodoRow, guard func(*Todo) bool) (Todo, bool) {
	out, doneKeys, ok := s.setTodoRow(id, row, guard)
	if ok {
		s.todoRowSet(ctx, doneKeys)
	}
	return out, ok
}

// setTodoRow is applyTodoRow's change to memory, without telling anyone: the todo as it is now and the agents done
// releases (their pending work is retired); not ok when the guard refused or the todo is gone. A writer holding
// todoBook.writing calls it before letting go, and todoRowSet after.
func (s *Service) setTodoRow(id string, row db.TodoRow, guard func(*Todo) bool) (Todo, [][2]string, bool) {
	s.todos.mu.Lock()
	out, keys, after, ok := s.setTodoRowLocked(id, row, guard)
	s.todos.mu.Unlock()
	if after != nil {
		after()
	}
	return out, keys, ok
}

// setTodoRowLocked applies one committed row and returns effects to run outside todos.mu.
// Topology writes apply a batch under that lock so readers see the entire new graph at once.
func (s *Service) setTodoRowLocked(id string, row db.TodoRow, guard func(*Todo) bool) (Todo, [][2]string, func(), bool) {
	t, ok := s.todos.todos[id]
	if !ok || guard != nil && !guard(t) || t.Kind == db.KindConcern && t.DoneAt == nil && row.DoneAt != nil && row.DoneBy != db.DoneByReported {
		// A concern closes only by its report (concerns.go): no other writer's row closes it in memory either.
		return Todo{}, nil, nil, false
	}
	s.todos.indexTodoLocked(t, false)
	s.todos.history.RowWritten(id, t.Supervision != nil)
	t.Title = row.Title
	t.Notes = row.Notes
	becameDone := t.DoneAt == nil && row.DoneAt != nil
	cancelled := row.DoneBy == db.DoneByCancelled && t.DoneBy != db.DoneByCancelled
	becameTerminal := becameDone || (t.DoneAt != nil && t.StartError != "" && !t.Cancelled() && row.DoneAt != nil && (row.StartError == "" || row.DoneBy == db.DoneByCancelled))
	if becameDone {
		// A stopped Agent can keep the same binding when its task is closed and later reopened.
		now := time.Now()
		for i := range t.Agents {
			if t.Agents[i].active() {
				t.Agents[i].resumeInvalidatedAt = now
			}
		}
		s.todos.pruneResumeChecksLocked(now)
	}
	reopened := t.DoneAt != nil && row.DoneAt == nil
	var reopenedEvent map[string]any
	if reopened {
		reopenedEvent = reopenedDetail(t, row) // before t changes: who had closed it, and when
	}
	t.DoneAt = row.DoneAt
	t.StartError = row.StartError
	t.DoneBy, t.DoneReason, t.ReopenedAt = row.DoneBy, row.DoneReason, row.ReopenedAt
	t.ExternalRun = cloneExternalRun(row.ExternalRun)
	t.resetReopenedUserCheck(row.UpdatedAt)
	if reopened {
		t.Check = nil // the work it judged is over (task_check.go)
	}
	t.setPlan(row)
	s.todos.indexTodoLocked(t, true)
	t.UpdatedAt = row.UpdatedAt
	var doneKeys [][2]string
	for _, a := range t.Agents {
		if a.ReleasedAt == nil && a.DismissedAt == nil {
			key := [2]string{a.MachineID, a.SessionID}
			if owner := s.todos.activeBySession[key]; owner != "" && owner != t.ID {
				continue // editing a task with a stale link cannot take the session back from its current owner
			}
			if t.DoneAt != nil {
				if becameDone && s.todos.activeBySession[key] == t.ID {
					doneKeys = append(doneKeys, key) // its pending wake and work card are withdrawn with the todo
				}
				delete(s.todos.activeBySession, key)
			} else {
				s.todos.activeBySession[key] = t.ID
			}
		}
	}
	out := formatOwnedTodo(copyTodoLocked(t))
	closing := larkhost.ThreadClosing(becameDone, t.StartError, t.DoneReason)
	if !reopened && !cancelled && !becameTerminal && closing == nil {
		return out, doneKeys, nil, true
	}
	return out, doneKeys, func() {
		if becameDone {
			s.markAgentSendReplyTodoDone(id, time.Now())
		}
		if becameDone || cancelled {
			s.autonomyEngine().RetireTodo(s.store(), id)
		}
		if becameTerminal {
			s.notifyInboxTaskTerminal(todoTerminalEvent(out))
		}
		if reopened {
			// its new round starts where its links are now
			s.tasks.turns.judging.Go(s.runCtx(), "", func(ctx context.Context) { s.markRound(ctx, id, time.Time{}) })
			s.dropSourcePlan(id) // what was planned to be told may not be what it comes to now (todo_source.go)
			s.dropReopenedCheck(id)
			s.workEvent("", "", todoReopenedEvent, reopenedEvent) // a wrong "done" in the work stats (agents_work_wrong_done.go)
		}
		if closing != nil {
			s.postThreadEvent(nil, id, "", "", *closing) // after the lock: it looks the todo up again
			s.sourceReportSoon(id, sourceReportWait)
		}
	}, true
}

// todoRowSet tells everyone what setTodoRow changed: the hub and the herdr marks, the apps, and the done agents'
// pending work withdrawn.
func (s *Service) todoRowSet(ctx context.Context, doneKeys [][2]string) {
	s.flushPendingAgentSendReplyTodoRetractions()
	s.linksChanged(ctx)
	s.todosChanged(ctx)
	if len(doneKeys) > 0 {
		s.retireTodoWork(true, doneKeys...)
	}
}

// unlinkTodoSpace unlinks a space from todoID and physically deletes source=space agents linked via this space.
func (s *Service) unlinkTodoSpace(ctx context.Context, todoID, mid, space string) error {
	s.todos.writing.Lock()
	spKey := spaceKey(mid, space)

	s.todos.mu.RLock()
	t, ok := s.todos.todos[todoID]
	spFound := false
	if ok {
		for _, sp := range t.Spaces {
			if sp.MachineID == mid && sp.Space == space {
				spFound = true
				break
			}
		}
	}
	s.todos.mu.RUnlock()
	if !spFound {
		s.todos.writing.Unlock()
		return db.ErrTodoNotFound
	}
	now := time.Now().UTC()
	keep := s.spaceLinksOf(todoID, mid, spKey, now) // they stay, in the same write

	if st := s.todoDB(); st != nil {
		if err := st.UnlinkTodoSpace(ctx, todoID, mid, space, keep); err != nil {
			s.todos.writing.Unlock()
			return err
		}
	}

	s.todos.mu.Lock()
	s.keepLinksLocked(todoID, mid, spKey, keep)
	if cur, ok := s.todos.todos[todoID]; ok {
		s.todos.dropSpaceLocked(cur, mid, space, now)
		delete(s.todos.spacesByKey, spKey)
	}
	s.todos.unlockMutated(todoID)
	s.todos.writing.Unlock()

	s.linksChanged(ctx)
	s.todosChanged(ctx)
	return nil
}

// TodoSpaceRenamed: a workspace has another name (todos.space_renamed), given in Persona or at its computer:
// todo_spaces and the agents' via follow; when the new name is already linked to another todo, the old link is void
// (#873). The hub tells every rename it sees, and one made in Persona twice: without a link to it nothing changes.
func (s *Service) TodoSpaceRenamed(ctx context.Context, r TodoSpaceRenamed) {
	if r.Old == "" || r.New == "" || r.Old == r.New {
		return
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		s.logf("rename space: todos not loaded: %v", err)
		return
	}
	s.todos.writing.Lock()
	oldKey := spaceKey(r.MachineID, r.Old)
	s.todos.mu.RLock()
	_, voided := s.todos.spacesByKey[spaceKey(r.MachineID, r.New)]
	holder := s.todos.spacesByKey[oldKey]
	s.todos.mu.RUnlock()
	if holder == "" {
		s.todos.writing.Unlock()
		return
	}
	// The holder's links in an assistant space stay when the rename voids the space, in the same write (the store
	// decides whether it does).
	keep := s.spaceLinksOf(holder, r.MachineID, oldKey, time.Now().UTC())
	if st := s.todoDB(); st != nil {
		var err error
		if voided, err = st.RenameTodoSpace(ctx, r.MachineID, r.Old, r.New, keep); err != nil {
			s.todos.writing.Unlock()
			s.logf("rename space: migrate todo spaces in db from %s/%s to %s failed: %v", r.MachineID, r.Old, r.New, err)
			return
		}
	}
	if voided {
		s.logf("rename space: target space %s/%s already linked to another todo; voiding old link for %s", r.MachineID, r.New, r.Old)
		s.todos.mu.Lock()
		s.keepLinksLocked(holder, r.MachineID, oldKey, keep)
		s.todos.unlockMutated(holder)
		s.voidTodoSpaceInMemory(r.MachineID, r.Old)
	} else {
		s.renameTodoSpaceInMemory(r.MachineID, r.Old, r.New)
	}
	s.todos.writing.Unlock()
	if voided {
		s.linksChanged(ctx)
	}
	s.todosChanged(ctx)
}

// renameTodoSpaceInMemory carries todo_spaces and agent via over when space is renamed.
func (s *Service) renameTodoSpaceInMemory(machineID, oldSpace, newSpace string) {
	oldKey := spaceKey(machineID, oldSpace)
	newKey := spaceKey(machineID, newSpace)
	now := time.Now().UTC()

	s.todos.mu.Lock()
	defer s.todos.mu.Unlock()

	if tid, ok := s.todos.spacesByKey[oldKey]; ok {
		delete(s.todos.spacesByKey, oldKey)
		s.todos.spacesByKey[newKey] = tid
		if t, ok := s.todos.todos[tid]; ok {
			for i := range t.Spaces {
				if t.Spaces[i].MachineID == machineID && t.Spaces[i].Space == oldSpace {
					t.Spaces[i].Space = newSpace
					break
				}
			}
			for i := range t.Agents {
				if t.Agents[i].Source == "space" && t.Agents[i].Via == oldKey {
					t.Agents[i].Via = newKey
				}
			}
			t.UpdatedAt = now
		}
	}
}

// dropSpaceLocked takes a space off t with the agent links it brought, whose sessions then work for t no more (b.mu held).
func (b *todoBook) dropSpaceLocked(t *Todo, machineID, space string, now time.Time) {
	var keptSpaces []TodoSpace
	for _, sp := range t.Spaces {
		if !(sp.MachineID == machineID && sp.Space == space) {
			keptSpaces = append(keptSpaces, sp)
		}
	}
	var keptAgents []TodoAgent
	for _, a := range t.Agents {
		if a.Source != "space" || a.Via != spaceKey(machineID, space) {
			keptAgents = append(keptAgents, a)
		} else if key := [2]string{a.MachineID, a.SessionID}; b.activeBySession[key] == t.ID {
			delete(b.activeBySession, key)
		}
	}
	t.Spaces, t.Agents, t.UpdatedAt = keptSpaces, keptAgents, now
	b.touched(t.ID)
}

// voidTodoSpaceInMemory cleans up a space link and its space-derived agents from memory when voided due to unique conflict (#873).
func (s *Service) voidTodoSpaceInMemory(machineID, oldSpace string) {
	oldKey := spaceKey(machineID, oldSpace)
	now := time.Now().UTC()

	s.todos.mu.Lock()
	defer s.todos.mu.Unlock()

	if tid, ok := s.todos.spacesByKey[oldKey]; ok {
		delete(s.todos.spacesByKey, oldKey)
		if t, ok := s.todos.todos[tid]; ok {
			s.todos.dropSpaceLocked(t, machineID, oldSpace, now)
		}
	}
}

// linkTodoAgent links or reactivates an agent that goes on with todoID's work (a successor, a checkpoint fork). Handing a
// to-do over takes it out of Someday as well: todoAgentLinkMode.handedOver.
func (s *Service) linkTodoAgent(ctx context.Context, todoID, mid, sid, title, cwd, agent string, runs ...*db.TodoRun) error {
	return s.linkTodoAgentWithSourceAllowingDone(ctx, todoID, mid, sid, title, cwd, agent, "", "manual", "", false, runs...)
}

// linkTodoAgentOfDoneTask links the agent of a task that started while the user finished it, to that done todo: the
// task keeps the agent (and shows it) instead of the start reading as failed, and the close loop (tasks_close.go)
// retires it. Unlike linkTodoAgent, a finished todo is not refused.
// newLinkedTodo files a quiet to-do with no conversation, title and notes, and links agent session sid on machine to
// it (a launcher repair's): its id, "" when it could not be filed.
func (s *Service) newLinkedTodo(ctx context.Context, title, notes, machine, sid, cwd, agent string) (string, error) {
	todo, err := s.newTodo(ctx, title, notes, "", "", true)
	if err == nil {
		err = s.linkTodoAgentMembership(ctx, todo.ID, machine, sid, title, cwd, agent, "", "manual", "", todoAgentLinkMode{started: true})
	}
	return todo.ID, err
}

func (s *Service) linkTodoAgentOfDoneTask(ctx context.Context, todoID, mid, sid, title, cwd, agent string, runs ...*db.TodoRun) error {
	return s.linkTodoAgentWithSourceAllowingDone(ctx, todoID, mid, sid, title, cwd, agent, "", "manual", "", true, runs...)
}

// linkTodoAgentWithSource links an agent with a specific source ("manual", "space", "spawned") and via.
func (s *Service) linkTodoAgentWithSource(ctx context.Context, todoID, mid, sid, title, cwd, agent, startError, source, via string) error {
	return s.linkTodoAgentWithSourceAllowingDone(ctx, todoID, mid, sid, title, cwd, agent, startError, source, via, false)
}

// linkTodoAgentWithSourceAllowingDone links the agent, refusing a todo that is done (db.ErrTodoCompleted) unless
// allowDone: agents of done tasks stay linked (tasks_close.go retires them), new ones are not attached by hand.
func (s *Service) linkTodoAgentWithSourceAllowingDone(ctx context.Context, todoID, mid, sid, title, cwd, agent, startError, source, via string, allowDone bool, runs ...*db.TodoRun) error {
	return s.linkTodoAgentMembership(ctx, todoID, mid, sid, title, cwd, agent, startError, source, via, todoAgentLinkMode{allowDone: allowDone}, runs...)
}

type todoAgentLinkMode struct {
	replacement   *taskapp.Replacement
	allowDone     bool
	recovered     *proto.Session // A recovered Agent must still be unlinked when the link commits.
	started       bool           // The session was started for this link: it has no turn before it (RoundBases.Linked).
	still         func() bool    // A decision made before the write lock must still hold under it (errTodoLinksChanged).
	planID        string
	beforeWrite   func() error
	storeLink     func(time.Time) ([]string, error)
	linkedAt      *time.Time      // Returns the committed link time for cleanup after an asynchronous start.
	handedOver    func(Todo) bool // Somebody hands it to this Agent, asked under the write lock while it is put off: it leaves Someday (#39661).
	fixedLinkedAt time.Time       // Replay of a previously claimed collaboration seat uses its stored link identity.
}

var errTodoLinksChanged = errors.New("the to-do's Agents changed since this was decided")

func (s *Service) linkTodoAgentMembership(ctx context.Context, todoID, mid, sid, title, cwd, agent, startError, source, via string, mode todoAgentLinkMode, runs ...*db.TodoRun) error {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return err
	}
	var lock func() error
	if !mode.allowDone {
		lock = func() error { return s.lockTodoWritingWithIdleFence(ctx, mid, sid) }
	}
	var err error
	if lerr := s.withTodoWritePlanLock(mode.planID, lock, func() {
		if mode.still != nil && !mode.still() {
			err = errTodoLinksChanged
			return
		}
		if mode.beforeWrite != nil {
			if err = mode.beforeWrite(); err != nil {
				return
			}
		}
		err = s.writeTodoAgentMembership(ctx, todoID, mid, sid, title, cwd, agent, startError, source, via, mode, runs...)
	}); lerr != nil {
		return lerr
	}
	if err != nil {
		return err
	}
	// Linking an agent session to a task can change which to-do owns its cards/supervisor. Advance the ownership
	// generation so an in-flight card migration re-resolves instead of committing a stale route.
	s.bumpCardOwnershipGen()
	s.linksChanged(ctx)
	s.todosChanged(ctx)
	// A plan-created pipeline waits for its Agent: this is where its current stage's prompt goes out.
	if startError == "" {
		s.dispatchRolePipelineForTodo(ctx, todoID)
	}
	s.noteTodoCustody(ctx, todoID, mid, sid, source)
	s.markRound(ctx, todoID, time.Time{})
	if !mode.allowDone && startError == "" {
		if todo, ok := s.todoNow(todoID); ok {
			s.reconcileOpenPlansForTodo(ctx, todo)
			s.scheduleOpenPlanSuspectedRefresh(todo.Origin)
		}
	}
	return mode.replacement.Finish(ctx, s.drainWorkspaceQueue)
}

// linkTodoSpaceAgent retires fanout when a newer move/unlink published while the
// session lookup was in flight. Check and write share the ownership write boundary.
func (s *Service) linkTodoSpaceAgent(ctx context.Context, todoID, mid, key string, linkedAt time.Time, c proto.Session) (bool, error) {
	if err := s.lockTodoWritingWithIdleFence(ctx, mid, c.SessionID); err != nil {
		return false, err
	}
	s.todos.mu.RLock()
	current := false
	if target := s.todos.todos[todoID]; target != nil && s.todos.spacesByKey[key] == todoID {
		for _, sp := range target.Spaces {
			if spaceKey(sp.MachineID, sp.Space) == key && sp.LinkedAt.Equal(linkedAt) {
				current = true
				break
			}
		}
	}
	alreadyLinked := s.todos.activeBySession[[2]string{mid, c.SessionID}] == todoID
	s.todos.mu.RUnlock()
	if !current || alreadyLinked {
		s.todos.writing.Unlock()
		return false, nil
	}
	err := s.writeTodoAgentLink(ctx, todoID, mid, c.SessionID, c.Title, c.Cwd, c.Agent, c.StartError, "space", key, false)
	s.todos.writing.Unlock()
	return err == nil, err
}

// writeTodoAgentLink writes and publishes a membership with todoBook.writing held.
// Callers release it before notifying the hub or contacting nodes.
func (s *Service) writeTodoAgentLink(ctx context.Context, todoID, mid, sid, title, cwd, agent, startError, source, via string, allowDone bool, runs ...*db.TodoRun) error {
	return s.writeTodoAgentMembership(ctx, todoID, mid, sid, title, cwd, agent, startError, source, via, todoAgentLinkMode{allowDone: allowDone}, runs...)
}

func (s *Service) writeTodoAgentMembership(ctx context.Context, todoID, mid, sid, title, cwd, agent, startError, source, via string, mode todoAgentLinkMode, runs ...*db.TodoRun) error {
	bound, isolated, err := s.taskConversationOf(ctx, mid, sid)
	if err != nil {
		return err
	}
	if isolated && bound.ID != todoID {
		return i18n.Err("assistant-task_conversation.different_binding")
	}
	if isolated && bound.ID == taskapp.ConversationID(proto.Session{MachineID: mid, SessionID: sid}) {
		via = taskapp.ConversationVia
	}
	now := time.Now().UTC()
	linkedAt := cmp.Or(mode.fixedLinkedAt, managerhost.EffectiveLinkTime(ctx, now))
	before, _ := s.todoNow(todoID)
	leavesSomeday := mode.handedOver != nil && before.SomedayUntil != nil && mode.handedOver(before)
	if mode.recovered != nil {
		linked, ok := s.knownTodoSessionIDs(ctx, mid)
		if !ok || startfailure.SessionBelongsToOtherTodo(*mode.recovered, todoID, linked) {
			return i18n.Err("assistant-tasks.start_outcome_unknown")
		}
	}
	// A link keeps a directory in a space (identity.InSpace): a run's directory follows its shell's cd, and where it
	// worked tells the to-do's history as the space's for good (todosHidden, #10941).
	if cwd != "" && !identity.InSpace(cwd) {
		s.todos.mu.RLock()
		if t := s.todos.todos[todoID]; t != nil {
			for _, a := range t.Agents {
				if a.MachineID == mid && a.SessionID == sid && identity.InSpace(a.Cwd) {
					cwd = a.Cwd
				}
			}
		}
		s.todos.mu.RUnlock()
	}

	if st := s.todoDB(); mode.storeLink != nil || st != nil {
		if mode.storeLink != nil {
			if _, err := mode.storeLink(linkedAt); err != nil {
				return err
			}
		} else if mode.recovered != nil {
			var run *db.TodoRun
			if len(runs) > 0 {
				run = runs[0]
			}
			inserted, _, err := st.AutoLinkUnlinkedTodoAgent(ctx, todoID, mid, sid, title, cwd, agent, startError, source, via, linkedAt, run)
			if err != nil {
				return err
			}
			if !inserted {
				return i18n.Err("assistant-tasks.start_outcome_unknown")
			}
		} else {
			link := st.LinkTodoAgentWithSource
			if mode.allowDone {
				link = st.LinkTodoAgentOfDoneTask
			} else if leavesSomeday {
				link = taskapp.HandedOverLink(st)
			}
			if _, err := link(ctx, todoID, mid, sid, title, cwd, agent, startError, source, via, linkedAt, runs...); err != nil {
				return err
			}
		}
	} else {
		t, ok := s.todoNow(todoID)
		if !ok {
			return db.ErrTodoNotFound
		}
		if t.DoneAt != nil && !mode.allowDone {
			return db.ErrTodoCompleted
		}
		if mode.recovered != nil && slices.ContainsFunc(t.Agents, func(a TodoAgent) bool {
			return a.MachineID == mid && sessionNamesID(*mode.recovered, a.SessionID)
		}) {
			return i18n.Err("assistant-tasks.start_outcome_unknown")
		}
	}

	// The replacement link has committed. Use its timestamp so the close loop can identify superseded sessions.
	if r := mode.replacement; r != nil {
		r.Release(ctx, s.todoDB(), todoID, activeAgentLinks(before.Agents), mid, sid, linkedAt)
	}
	s.todos.mu.Lock()
	// mark active rows in all other todos (including completed) as released
	for oid, other := range s.todos.todos {
		if oid != todoID {
			for i := range other.Agents {
				if other.Agents[i].MachineID == mid && other.Agents[i].SessionID == sid && other.Agents[i].ReleasedAt == nil {
					other.Agents[i].ReleasedAt = &linkedAt
					other.UpdatedAt = now
					s.todos.cutoffs.Touch(oid)
				}
			}
		}
	}

	if target, ok := s.todos.todos[todoID]; ok {
		if r := mode.replacement; r != nil {
			s.todos.releaseAgentsLocked(target, r.Released(), linkedAt)
		}
		found, was := false, time.Time{}
		for i := range target.Agents {
			if target.Agents[i].MachineID == mid && target.Agents[i].SessionID == sid {
				if target.Agents[i].active() && target.DoneAt == nil {
					was = target.Agents[i].LinkedAt // it stays linked: its round starts where it did
				}
				target.Agents[i].ReleasedAt = nil
				target.Agents[i].DismissedAt = nil
				target.Agents[i].Source = source
				target.Agents[i].Via = via
				target.Agents[i].LinkedAt = linkedAt
				if title != "" {
					target.Agents[i].Title = title
				}
				if cwd != "" {
					target.Agents[i].Cwd = cwd
				}
				if agent != "" {
					target.Agents[i].Agent = agent
				}
				if startError != "" {
					target.Agents[i].StartError = startError
				}
				found = true
				break
			}
		}
		if !found {
			target.Agents = append(target.Agents, TodoAgent{MachineID: mid, SessionID: sid, LinkedAt: linkedAt, Title: title, Cwd: cwd,
				Agent: agent, StartError: startError, Source: source, Via: via})
		}
		s.tasks.turns.rounds.Linked(todoID, proto.Session{MachineID: mid, SessionID: sid}, linkedAt, was, len(runs) > 0 || mode.started) // the link's time: Mark takes no later write as its own (#38902)
		if source == "assistant_start" || source == sourceSpawned || source == sourceReview || source == "dispatched" {
			s.recordAgentIntroduced(mid, sid)
		}
		target.UpdatedAt = now
		if leavesSomeday {
			target.SomedayUntil = nil
		}
		if target.Supervision != nil && target.Supervision.Progress != nil && target.Supervision.Progress.Kind == upReportDone &&
			(target.Supervision.Progress.machine != mid || target.Supervision.Progress.session != sid) {
			v := target.Supervision.clone()
			v.Progress = nil
			target.Supervision = v
		}
		if target.DoneAt == nil { // as loadTodosLocked has it: only an open todo's agents work for it
			s.todos.activeBySession[[2]string{mid, sid}] = todoID
		}
		if mode.linkedAt != nil {
			*mode.linkedAt = linkedAt
		}
	}
	s.todos.unlockMutated(todoID)

	return nil
}

// failTodo records a launch failure and retires the failed attempt’s work.
func (s *Service) failTodo(ctx context.Context, id, reason string, runs ...*db.TodoRun) error {
	_, err := s.failTodoIf(ctx, id, reason, nil, runs...)
	return err
}

// failTodoIf checks keep under the same write lock as completion and agent linking. Startup recovery must not
// turn a task the user just completed, or one whose agent was just linked, into a failed start.
func (s *Service) failTodoIf(ctx context.Context, id, reason string, keep func(Todo) bool, runs ...*db.TodoRun) (bool, error) {
	return s.failTodoWithPlan(ctx, "", id, reason, keep, nil, runs...)
}

func (s *Service) failTodoWithPlan(ctx context.Context, planID, id, reason string, keep func(Todo) bool, storeFail func(time.Time) (*db.TodoRow, error), runs ...*db.TodoRun) (bool, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return false, err
	}
	var before, after Todo
	var failKeys [][2]string
	var closing *larkhost.ThreadEvent
	var becameFailed, priorRound, committed bool
	var err error
	_ = s.withTodoWritePlanLock(planID, nil, func() {
		if t, ok := s.todoNow(id); ok && t.isConcern() {
			return // an agent of a concern not starting does not close it (concerns.go)
		}
		if keep != nil {
			if t, ok := s.todoNow(id); !ok || !keep(t) {
				return
			}
		}
		now := time.Now().UTC()
		if storeFail == nil {
			if st := s.todoDB(); st != nil {
				storeFail = func(at time.Time) (*db.TodoRow, error) { return st.FailTodo(ctx, id, reason, at, runs...) }
			}
		}
		var row db.TodoRow
		if storeFail != nil {
			saved, ferr := storeFail(now)
			if ferr != nil {
				err = ferr
				return
			}
			row = *saved
		} else if cur, ok := s.todoNow(id); ok && cur.closedForGood() {
			err = db.ErrTodoCompleted
			return
		} else {
			row = todoRowOf(cur)
			row.ProjectStartFailure(reason, now)
		}
		s.todos.mu.Lock()
		defer s.todos.mu.Unlock()
		t := s.todos.todos[id]
		if t == nil {
			err = db.ErrTodoNotFound
			return
		}
		before = copyTodoLocked(t)
		priorRound = before.hasPriorAgentRound()
		becameFailed = t.DoneAt == nil && row.StartError != "" && !priorRound
		if !priorRound {
			closing = larkhost.ThreadClosing(t.DoneAt == nil, reason, "")
		}
		s.todos.indexTodoLocked(t, false)
		t.DoneAt, t.StartError, t.UpdatedAt, t.StateRevision = row.DoneAt, row.StartError, row.UpdatedAt, row.StateRevision
		s.todos.indexTodoLocked(t, true)
		after = formatOwnedTodo(copyTodoLocked(t))
		for _, a := range t.Agents {
			if priorRound && a.StartError == "" {
				continue
			}
			key := [2]string{a.MachineID, a.SessionID}
			if s.todos.activeBySession[key] == id {
				failKeys = append(failKeys, key) // its pending wake and work card are withdrawn with the todo
				delete(s.todos.activeBySession, key)
			}
		}
		committed = true
	})
	if err != nil || !committed {
		return false, err
	}
	if becameFailed && after.ItemType != db.ItemTypePersonal && !after.isConcern() && !isAskTodo(id) {
		s.notifyInboxTaskTerminal(todoTerminalEvent(after))
	}
	if closing != nil {
		s.postThreadEvent(ctx, id, "", "", *closing)
		s.sourceReportSoon(id, threadPostSettle) // no outcome is coming for a start that failed
	}
	if len(failKeys) > 0 {
		s.retireTodoWork(false, failKeys...)
	}
	s.linksChanged(ctx)
	s.todosChanged(ctx)
	if !priorRound {
		s.syncRolePipelineLifecycle(ctx, after, rolepipeline.TaskReviewStartFailed, after.UpdatedAt)
		s.onTodoWorkspaceReleased(ctx, before, false)
	}
	if becameFailed {
		s.evaluateTodoAfterDependents(ctx, id)
		s.evaluateParentCloseoutForChild(ctx, id)
	}
	return true, nil
}

// autoDoneTodo marks an open todo done by the assistant, fencing completion against a later reopen.
func (s *Service) autoDoneTodo(ctx context.Context, id, reason string, work time.Time, runs ...*db.TodoRun) (bool, error) {
	return s.autoDoneTodoWithGuard(ctx, id, reason, work, nil, runs...)
}
func (s *Service) autoDoneTodoWithGuard(ctx context.Context, id, reason string, work time.Time, protectionGuard db.TodoProtectionGuard, runs ...*db.TodoRun) (bool, error) {
	if err := s.outboundCompletionError(ctx, id); err != nil {
		return false, err
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return false, err
	}
	if t, ok := s.todoNow(id); ok && t.isConcern() {
		return false, nil
	}
	s.loadSeen(ctx)
	_ = s.loadTaskActivity(ctx)
	var staleChecked []TodoAgent
	var staleGone bool
	if pre, ok := s.todoNow(id); ok && pre.DoneAt == nil {
		staleChecked, staleGone = s.probeConfirmedStaleWorkers(ctx, pre)
	}
	s.todos.writing.Lock() // no other store write lands between the store's close and memory's
	unlocked := false
	unlock := func() {
		if !unlocked {
			unlocked = true
			s.todos.writing.Unlock()
		}
	}
	defer unlock()
	s.logicalHistory().RefreshLogicalIndex()
	if t, ok := s.todoNow(id); ok && t.DoneAt == nil {
		if err := s.investigationCloseErrorWithProbe(ctx, t, staleChecked, staleGone); err != nil {
			return false, err
		}
	}
	guard := func() error {
		if t, ok := s.todoNow(id); ok {
			now := s.taskActivityNow()
			if err := s.taskCloseSnapshotError(t, now); err != nil {
				return err
			}
			if blocked, why := lifecycleapi.EvaluateAutoClose(s.todoCloseBlockers(t, nil, now)); blocked {
				return &taskCloseHoldError{todo: t.ID, why: why}
			}
		}
		return nil
	}
	if err := guard(); err != nil {
		return false, err
	}
	if protectionGuard != nil {
		if err := protectionGuard(ctx, nil, db.TodoRow{ID: id}); err != nil {
			return false, err
		}
	}
	now := time.Now().UTC()
	var row db.TodoRow
	st := s.todoDB()
	if st != nil {
		r, ok, err := db.AutoDoneTodoWithProtection(ctx, st, id, reason, now, work, guard, protectionGuard, runs...)
		if errors.Is(err, db.ErrTodoNotFound) {
			return false, nil
		}
		if err != nil || !ok {
			return false, err
		}
		row = *r
	} else {
		t, ok := s.todoNow(id)
		if !ok {
			return false, nil
		}
		row = db.TodoRow{ID: t.ID, Title: t.Title, Notes: t.Notes, CreatedAt: t.CreatedAt, Origin: t.Origin, PlanID: t.PlanID,
			ReopenedAt: t.ReopenedAt}
		row.DoneAt, row.DoneBy, row.DoneReason, row.UpdatedAt = &now, db.DoneByAuto, reason, now
		t.keepPlan(&row)
		row.StateRevision++
	}
	var before Todo
	var activityErr error
	completed, doneKeys, ok := s.setTodoRow(id, row, func(t *Todo) bool {
		if st == nil {
			if activityErr = s.taskCloseSnapshotError(*t, s.taskActivityNow()); activityErr != nil {
				return false
			}
		}
		// With a store its conditional write decides and writing stays held; memory accepts the stored row after an in-memory bump.
		if st == nil && (t.UpdatedAt.After(row.UpdatedAt) || t.DoneAt != nil || t.ReopenedAt != nil && !t.ReopenedAt.Before(work)) {
			return false
		}
		before = copyTodoLocked(t) // its agents as they worked on it, before done releases them
		return true
	})
	unlock() // the notifications run without writing, as for the other writers
	if activityErr != nil {
		return false, activityErr
	}
	if !ok {
		return false, nil
	}
	s.todoRowSet(ctx, doneKeys)
	s.syncRolePipelineLifecycle(ctx, completed, rolepipeline.TaskReviewCompleted, now)
	if row.DoneAt != nil {
		s.goRecordTaskOutcome(before, *row.DoneAt) // what the task came to (todo_outcome.go, #2820)
		s.onTodoWorkspaceReleased(ctx, before, true)
		s.evaluateTodoAfterDependents(ctx, id)
		s.evaluateParentCloseoutForChild(ctx, id)
	}
	return ok, nil
}

// reopenTodo reopens done todo id as the user's PATCH {done: false} does (reopened_at set: the stretch of work before
// does not close it again). Feedback also restarts an open personal-verification task and invalidates its old Pass.
func (s *Service) reopenTodo(ctx context.Context, id string) error {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return err
	}
	cur, ok := s.todoNow(id)
	if !ok {
		return db.ErrTodoNotFound
	}
	userCheck := cur.Supervision != nil && cur.Supervision.State == reviewUserCheck
	if cur.DoneAt == nil && !userCheck {
		return nil
	}
	open := false
	edit := db.TodoEdit{Done: &open}
	if userCheck {
		anchors := []time.Time{cur.Supervision.UpdatedAt}
		if userCheckAsked(cur) {
			anchors = append(anchors, cur.Supervision.Reviews[len(cur.Supervision.Reviews)-1].At)
		}
		if ask, ok := s.askCopy(id); ok {
			anchors = append(anchors, ask.AskedAt)
		}
		restart := taskapp.RestartWorkTime(time.Now().UTC(), anchors...)
		edit.RestartWorkAt = &restart
	}
	_, err := s.editTodo(ctx, id, edit)
	return err
}

// reopenFailedTodo reopens a task whose agent did not start, for its start again (retryTask): its error cleared, the
// same todo; not ok when another start or assistant reopened the failure failureAt names first (the todo as it is then).
func (s *Service) reopenFailedTodo(ctx context.Context, id string, failureAt ...time.Time) (Todo, *db.TodoRun, bool, error) {
	cur, ok, err := s.todo(ctx, id)
	if err != nil {
		return Todo{}, nil, false, err
	}
	if !ok {
		return Todo{}, nil, false, db.ErrTodoNotFound
	}
	if err := s.lockTodoWritingForSessions(ctx, todoProtectedSessions(cur, nil)); err != nil {
		return Todo{}, nil, false, err
	}
	now := time.Now().UTC()
	row := db.TodoRow{ID: cur.ID, Title: cur.Title, Notes: cur.Notes, CreatedAt: cur.CreatedAt, UpdatedAt: now,
		Origin: cur.Origin, PlanID: cur.PlanID, ReopenedAt: &now}
	cur.keepPlan(&row)
	row.SomedayUntil = nil // retried: out of Someday, its older wait over, as db.RetryTodo does on the store
	row.EndExternalWait()
	row.SeenAt, row.AutoSeenUndone = nil, false
	var run *db.TodoRun
	r := &row // without a store, as with one (RetryTodo): not when the failure the caller read is gone already (#22159)
	if st := s.todoDB(); st != nil {
		r, run, err = st.RetryTodo(ctx, id, now, failureAt...)
	} else if mem, _ := s.todoNow(id); len(failureAt) > 0 && (mem.DoneAt == nil || !mem.DoneAt.Equal(failureAt[0])) {
		r = nil
	} else {
		row.StateRevision = mem.StateRevision + 1
	}
	if r == nil || err != nil {
		s.todos.writing.Unlock()
		cur, _ := s.todoNow(id)
		return formatTodo(cur), nil, false, err
	}
	row = *r
	out, doneKeys, applied := s.setTodoRow(id, row, nil)
	s.todos.writing.Unlock()
	if applied {
		s.todoRowSet(ctx, doneKeys)
		s.syncRolePipelineLifecycle(ctx, out, rolepipeline.TaskReviewReopened, now)
	}
	s.resetTodoReadyWake(ctx, id)
	s.resetParentCloseoutWake(ctx, id)
	s.clearDriftCheck(id)
	s.resolveCard(taskFailedCardID(id)) // started again: the failure's push is over
	return out, run, true, nil
}

// ---- what the hub asks about them ----

// TodoHandoff: an agent is handed work for todo h.TodoID (assistant.todo_handoff, POST /api/v1/sessions or
// …/messages with todo_id): the todo as it is, whether the hand-off may go (no such todo: 404, a done one: 409, the
// words the hub answers with), and the text with the todo's and its actual continuation ancestors' decisions in
// effect before it (#1618) and, for a new agent, its project's background before those (#2820); a blank text stays as it is.
func (s *Service) TodoHandoff(ctx context.Context, h TodoHandoff) (TodoHandoffResult, error) {
	t, ok, err := s.todo(ctx, h.TodoID)
	if err != nil {
		return TodoHandoffResult{}, err
	}
	if !ok {
		return TodoHandoffResult{Text: h.Text, Status: http.StatusNotFound, Error: "todo not found"}, nil
	}
	text := h.Text
	if strings.TrimSpace(text) != "" {
		var context []string
		if h.New {
			lead := ""
			if t.Supervision != nil {
				lead = t.Supervision.Supervisor
			}
			if background := s.projectBackgroundForTodo(ctx, h.MachineID, h.Cwd, lead, t, text); background != "" {
				context = append(context, background)
			}
		}
		if decisions := s.todoHandoffDecisionsContext(ctx, h.TodoID); decisions != "" {
			context = append(context, decisions)
		}
		text = agentprompt.WithContext(h.Agent, text, strings.Join(context, "\n\n"))
	}
	res := TodoHandoffResult{Found: true, Title: t.Title, DoneAt: t.DoneAt, Text: text}
	if t.DoneAt == nil && len(t.Images) > 0 {
		images, err := s.todoImageContents(ctx, t)
		if err != nil {
			return TodoHandoffResult{}, err
		}
		res.Images = todoProtoImages(images)
	}
	if t.DoneAt != nil {
		res.Status, res.Error = http.StatusConflict, "todo is already completed"
	}
	return res, nil
}

// TodoLink: the agent handed work for a todo works for it from now on (assistant.todo_link); the todo's title.
// Without a title the link's comes from the prompt the agent was started with.
func (s *Service) TodoLink(ctx context.Context, p TodoLinkParams) (TodoLinkResult, error) {
	larkxComponent(s).OwnerLinked(p) // an app's start for it answered: under the id it names (larkxdm/visitor_starts.go)
	title := p.Title
	if title == "" {
		title = cleanPromptTitle(p.Prompt)
	}
	if err := s.linkTodoAgentMembership(ctx, p.TodoID, p.MachineID, p.SessionID, title, p.Cwd, p.Agent, "", "manual", "", todoAgentLinkMode{started: p.Started, handedOver: func(Todo) bool { return true }}); err != nil {
		return TodoLinkResult{}, err
	}
	s.superviseLinkedTodo(ctx, p.TodoID) // the user's own todo gets a supervisor (agent_tasks.go)
	res := TodoLinkResult{Title: title}
	if t, ok, err := s.todo(ctx, p.TodoID); err == nil && ok {
		res.Title = t.Title
	}
	return res, nil
}

type todoCancelHost struct{ s *Service }

func (h todoCancelHost) TodosReadable(ctx context.Context, w http.ResponseWriter) bool {
	return h.s.todosReadable(ctx, w)
}

func (h todoCancelHost) CancelAndReply(ctx context.Context, w http.ResponseWriter, r *http.Request, id, reason string, expectedVersion *int64) error {
	var obs *todoWriteObservation
	if !taskItemRequest(r) {
		obs = h.s.observeTodoWrite(ctx, id, "", true)
	}
	var out Todo
	var err error
	if decisionID := lifecycleapi.OwnerCancelDecision(ctx); decisionID != "" {
		out, err = recoverOwnerCancelTodo(ctx, h.s, id, reason, expectedVersion, decisionID, false, false)
	} else {
		out, err = h.s.cancelTodo(ctx, id, reason, expectedVersion)
	}
	if err != nil {
		if isOutsideStoreError(err) {
			apierr.WriteCode(w, http.StatusServiceUnavailable, "store_unavailable", err)
			return nil
		}
		return err
	}
	if taskItemRequest(r) {
		apierr.WriteJSON(w, assistantwire.TaskWriteReply{Task: h.s.taskWritten(out)})
		return nil
	}
	h.s.decorateTodoCategory(ctx, &out)
	apierr.WriteJSON(w, h.s.todoWriteReply(ctx, id, obs, &out))
	return nil
}

// projectTodoHost is projecttodo.Host on s (assistant/todo/projecttodo).
type projectTodoHost struct{ s *Service }

func (h projectTodoHost) Store() any                       { return h.s.store() }
func (h projectTodoHost) ManagerID() string                { return h.s.id }
func (h projectTodoHost) Writer() sync.Locker              { return &h.s.todos.writing }
func (h projectTodoHost) TodosChanged(ctx context.Context) { h.s.todosChanged(ctx) }
func (h projectTodoHost) Logf(format string, args ...any)  { h.s.logf(format, args...) }
func (h projectTodoHost) AddRow(ctx context.Context, r db.TodoRow) {
	h.s.todos.mu.Lock()
	h.s.addTodoRowLocked(ctx, r)
	h.s.todos.mu.Unlock()
}
func (h projectTodoHost) Row(id string) (db.TodoRow, bool) {
	t, ok := h.s.todoNow(id)
	return todoRowOf(t), ok
}
func (h projectTodoHost) Rows(ctx context.Context, ids []string) (map[string]db.TodoRow, error) {
	sel := make(map[string]bool, len(ids))
	for _, id := range ids {
		sel[id] = true
	}
	out := make(map[string]db.TodoRow, len(ids))
	rows, err := h.s.todos.read(ctx, sel, nil) // cold history: notes from the database (todo_history.go)
	for _, t := range rows {
		out[t.ID] = todoRowOf(t)
	}
	return out, err
}
func (h projectTodoHost) Shown(ctx context.Context, ids []string) (map[string]bool, bool, error) {
	v, err := h.s.todoVerdictsRead(ctx, ids, nil, nil)
	shown, untold := projecttodo.Verdicts(v, todoShown, todoUntold)
	return shown, untold, err
}
func (h projectTodoHost) CompletionBlocked(ctx context.Context, id string) error {
	t, ok := h.s.todoNow(id)
	switch {
	case !ok:
		return db.ErrTodoNotFound
	case t.isConcern() || t.Supervision != nil || len(t.Agents) > 0 || len(t.Spaces) > 0 || t.PlanID != "" || t.StartError != "":
		return errProjectTodoNotPlain // the mainline's close path has work here the integration does not do
	case h.s.outsideBackingPending(id):
		return errOutsideDecisionPending
	}
	if err := h.s.investigationCloseErrorWithProbe(ctx, t, nil, false); err != nil {
		return err
	}
	if blocked, why := lifecycleapi.EvaluateAutoClose(h.s.todoCloseBlockers(t, nil, h.s.taskActivityNow())); blocked {
		return &taskCloseHoldError{todo: id, why: why}
	}
	return h.s.taskCloseSnapshotError(t, h.s.taskActivityNow())
}

var errProjectTodoNotPlain = errors.New("project todo: only a plain to-do is completed by the integration")

// SetRow is editTodoChecked's memory step; after is its after-write effects (todo_plan.go after setTodoRow), run once
// the writer is released, reporting a follow-up fulfilled only when it is observed done.
func (h projectTodoHost) SetRow(id string, r db.TodoRow) (func(context.Context) map[string]string, bool) {
	before, _ := h.s.todoNow(id)
	out, keys, ok := h.s.setTodoRow(id, r, nil)
	return func(ctx context.Context) map[string]string {
		marks := map[string]string{"todo_row_set": "fulfilled", "category_refresh": "fulfilled"}
		h.s.todoRowSet(ctx, keys)
		if before.Title != out.Title || before.Project != out.Project {
			h.s.categoryAfterTodoWrite(ctx, id)
			marks["category_refresh"] = "manual" // it only logs a failure: never taken as done
		}
		if before.DoneAt == nil && r.DoneAt != nil {
			h.s.syncRolePipelineTaskReview(ctx, out, rolepipeline.TaskReviewClosed, "", time.Now().UTC())
			h.s.goRecordTaskOutcome(before, *r.DoneAt) // asynchronous: only started, left manual
			if h.s.hub != nil && h.s.hub.Tell(assistantwire.EventFleetResolved, assistantwire.FleetResolved{ID: assistantwire.FleetResolvedID(assistantwire.TodoAskCardID(id))}) == nil {
				marks["push_over"] = "fulfilled"
			}
			h.s.clearDriftCheck(id)
			h.s.clearPlaceholderState(ctx, id, true)
			h.s.askTodoClosed(context.WithoutCancel(ctx), id, r.Title)
			h.s.onTodoWorkspaceReleased(ctx, before, r.StartError == "" && r.DoneBy != db.DoneByCancelled)
			h.s.evaluateTodoAfterDependents(ctx, id)
			h.s.evaluateParentCloseoutForChild(ctx, id)
		}
		return marks
	}, ok
}
