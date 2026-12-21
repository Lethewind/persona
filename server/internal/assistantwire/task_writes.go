package assistantwire

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	// CapabilityTaskWriteRoutes distinguishes Managers that serve the command routes from read-only peers.
	CapabilityTaskWriteRoutes = "tasks_write_routes_v1"
	// CapabilityTaskDecisionLater identifies Managers that serve deferral and receipt-based restore through Core Tasks.
	CapabilityTaskDecisionLater = "tasks_decision_later_v1"
	// CapabilityTaskWriteAckV2 identifies Managers whose committed TaskWritten receipt carries the additive v2 task
	// scalars due_at, priority, project and cancelled_at (#34745, W2-S2). The fields are optional and absent from
	// older Managers; clients treat them as best-effort without the bit.
	CapabilityTaskWriteAckV2 = "tasks_write_ack_v2"

	RouteTaskCreate              = "POST /api/v1/tasks"
	RouteTaskEdit                = "PATCH /api/v1/tasks/{id}"
	RouteTaskDelete              = "DELETE /api/v1/tasks/{id}"
	RouteTaskAccept              = "POST /api/v1/tasks/{id}/accept"
	RouteTaskDoneCheck           = "POST /api/v1/tasks/{id}/done-check"
	RouteTaskRetry               = "POST /api/v1/tasks/{id}/retry"
	RouteTaskStartAnswer         = "POST /api/v1/tasks/{id}/start/answer"
	RouteTaskDecisionDismiss     = "POST /api/v1/tasks/{id}/decision-dismiss"
	RouteTaskDecisionUndoDismiss = "POST /api/v1/tasks/{id}/decision-undo-dismiss"
	RouteTaskDecisionLater       = "PUT /api/v1/tasks/{id}/decision-later"
	RouteTaskUndoDecisionLater   = "DELETE /api/v1/tasks/{id}/decision-later"
	RouteTaskAnswerAsk           = "POST /api/v1/tasks/{id}/asks/{ask}/answer"
	RouteTaskListDecisions       = "GET /api/v1/tasks/{id}/decisions"
	RouteTaskRecordDecision      = "POST /api/v1/tasks/{id}/decisions"
	RouteTaskEditDecision        = "PATCH /api/v1/tasks/{id}/decisions/{did}"
	RouteTaskSeen                = "PUT /api/v1/tasks/{id}/seen"
	RouteTaskUnsee               = "DELETE /api/v1/tasks/{id}/seen"
	RouteTaskQuiet               = "PUT /api/v1/tasks/{id}/quiet"

	RouteTaskBindAgent        = "PUT /api/v1/tasks/{id}/agents/{mid}/{sid}"
	RouteTaskUnbindAgent      = "DELETE /api/v1/tasks/{id}/agents/{mid}/{sid}"
	RouteTaskListHandoffs     = "GET /api/v1/tasks/{id}/handoffs"
	RouteTaskHandoff          = "POST /api/v1/tasks/{id}/handoffs"
	RouteTaskListGates        = "GET /api/v1/tasks/{id}/gates"
	RouteTaskAddGate          = "POST /api/v1/tasks/{id}/gates"
	RouteTaskSatisfyGate      = "POST /api/v1/tasks/{id}/gates/{gid}/satisfy"
	RouteTaskRemoveGate       = "DELETE /api/v1/tasks/{id}/gates/{gid}"
	RouteTaskListLinks        = "GET /api/v1/tasks/{id}/links"
	RouteTaskUpdateLink       = "PUT /api/v1/tasks/{id}/links"
	RouteTaskPatchLink        = "PATCH /api/v1/tasks/{id}/links"
	RouteTaskAddLink          = "POST /api/v1/tasks/{id}/links"
	RouteTaskRemoveLink       = "DELETE /api/v1/tasks/{id}/links"
	RouteTaskPutExternalRun   = "PUT /api/v1/tasks/{id}/external-run"
	RouteTaskClearExternalRun = "DELETE /api/v1/tasks/{id}/external-run"
)

// TaskWriteRoutes are the commands and their companion record reads, coordinated by one Manager.
var TaskWriteRoutes = []string{
	RouteTaskCreate, RouteTaskEdit, RouteTaskDelete, RouteTaskAccept, RouteTaskDoneCheck,
	RouteTaskRetry, RouteTaskStartAnswer, RouteTaskDecisionDismiss, RouteTaskDecisionUndoDismiss, RouteTaskAnswerAsk,
	RouteTaskDecisionLater, RouteTaskUndoDecisionLater,
	RouteTaskListDecisions, RouteTaskRecordDecision, RouteTaskEditDecision, RouteTaskSeen, RouteTaskUnsee, RouteTaskQuiet,
	RouteTaskBindAgent, RouteTaskUnbindAgent, RouteTaskListHandoffs, RouteTaskHandoff,
	RouteTaskListGates, RouteTaskAddGate, RouteTaskSatisfyGate, RouteTaskRemoveGate,
	RouteTaskListLinks, RouteTaskUpdateLink, RouteTaskPatchLink, RouteTaskAddLink, RouteTaskRemoveLink, RouteTaskPutExternalRun, RouteTaskClearExternalRun,
}

func init() {
	TaskWriteRoutes = append(TaskWriteRoutes, TaskInboxRoutes...)
	// Domain files may extend TaskWriteRoutes from their own init and already have appended those patterns to
	// Routes (task_wave0_routes.go, task_wave0_s2_routes.go); dedupe so no pattern is registered twice with the
	// hub's ServeMux.
	Routes = appendRoutesUnique(Routes, TaskWriteRoutes...)
}

// appendRoutesUnique appends routes not already present, preserving order. Route tables feed the hub's ServeMux,
// where registering one pattern twice panics, so roster and domain inits that overlap go through it.
func appendRoutesUnique(dst []string, routes ...string) []string {
	for _, route := range routes {
		exists := false
		for _, existing := range dst {
			if existing == route {
				exists = true
				break
			}
		}
		if !exists {
			dst = append(dst, route)
		}
	}
	return dst
}

// IsTaskItemRoute reports whether the task ID comes from the matched pattern.
func IsTaskItemRoute(pattern string) bool {
	_, path, _ := strings.Cut(pattern, " ")
	return strings.HasPrefix(path, "/api/v1/tasks/{id}")
}

// TaskWritten is generated from schema/wire/task-core.schema.json (task_core_gen.go); the shared schema is the single
// source of its field set and closed priority vocabulary for every platform. TaskWriteReply below stays hand-written
// because its `still_running` member references the todo-view contract.

type TaskWriteReply struct {
	Task TaskWritten `json:"task"`
	// What the task's Agent still runs when the owner closed it from an app (#25811); absent for nothing.
	StillRunning *TodoStillRunning `json:"still_running,omitempty"`
}

type TaskWriteOK struct {
	OK bool `json:"ok"`
}

// TaskGateCondition carries the stored prerequisite condition.
type TaskGateCondition json.RawMessage

func (v TaskGateCondition) MarshalJSON() ([]byte, error) { return json.RawMessage(v).MarshalJSON() }
func (v *TaskGateCondition) UnmarshalJSON(raw []byte) error {
	return (*json.RawMessage)(v).UnmarshalJSON(raw)
}

type TaskGateInput struct {
	Kind      TaskGateKind      `json:"kind"`
	Target    string            `json:"target"`
	Condition TaskGateCondition `json:"condition,omitempty"`
}

type TaskGateState string

const (
	TaskGateActive    TaskGateState = "active"
	TaskGateSatisfied TaskGateState = "satisfied"
	TaskGateCancelled TaskGateState = "cancelled"
)

type TaskGateRecord struct {
	ID         TodoBlockerID     `json:"id"`
	Kind       TaskGateKind      `json:"kind"`
	Target     string            `json:"target"`
	Condition  TaskGateCondition `json:"condition,omitempty"`
	State      TaskGateState     `json:"state"`
	EdgeEpoch  int64             `json:"edge_epoch"`
	CreatedAt  time.Time         `json:"created_at"`
	UpdatedAt  time.Time         `json:"updated_at"`
	ResolvedAt time.Time         `json:"resolved_at,omitzero"`
	// For a todo_done gate whose task the reader can see: that task's title and whether it is open, done or cancelled,
	// so a client says Blocked by <title> and links it, never the raw id (#26743).
	TargetTitle  string                  `json:"target_title,omitempty"`
	TargetStatus TodoBlockerTargetStatus `json:"target_status,omitempty"`
}

// TaskDependent is an open task waiting for another one to be done: the task detail's blocks (#26743).
type TaskDependent struct {
	ID    TaskID    `json:"id"`
	Title TaskTitle `json:"title"`
}

type TaskGateReply struct {
	Gate TaskGateRecord `json:"gate"`
}

type TaskGatesReply struct {
	Gates []TaskGateRecord `json:"gates"`
}

// TaskLinkMetadata belongs to the provider of a link kind.
type TaskLinkMetadata json.RawMessage

func (v TaskLinkMetadata) MarshalJSON() ([]byte, error) { return json.RawMessage(v).MarshalJSON() }
func (v *TaskLinkMetadata) UnmarshalJSON(raw []byte) error {
	return (*json.RawMessage)(v).UnmarshalJSON(raw)
}

type TaskLinkRecord struct {
	ID              TaskLinkID            `json:"id"`
	Kind            TaskLinkKind          `json:"kind"` // Open to providers and modules.
	ExternalRef     string                `json:"external_ref"`
	SourceExtension string                `json:"source_extension,omitempty"`
	Role            TaskLinkRole          `json:"role"`
	DeliveryState   TaskLinkDeliveryState `json:"delivery_state,omitempty"`
	Label           string                `json:"label,omitempty"`
	URL             string                `json:"url,omitempty"`
	Meta            TaskLinkMetadata      `json:"meta,omitempty"`
	InboxItemIDs    []ExternalInboxItemID `json:"inbox_item_ids,omitempty"` // Origins of a grouped code link.
	CreatedAt       time.Time             `json:"created_at"`
	UpdatedAt       time.Time             `json:"updated_at"`
}

type TaskLinkInput struct {
	ID            TaskLinkID            `json:"id,omitempty"`
	Kind          TaskLinkKind          `json:"kind,omitempty"`
	ExternalRef   string                `json:"external_ref,omitempty"`
	Role          TaskLinkRole          `json:"role,omitempty"`
	DeliveryState TaskLinkDeliveryState `json:"delivery_state,omitempty"`
	Label         string                `json:"label,omitempty"`
	URL           string                `json:"url,omitempty"`
	Meta          TaskLinkMetadata      `json:"meta,omitempty"`
}

type TaskLinkReply struct {
	Link TaskLinkRecord `json:"link"`
}

type TaskLinksReply struct {
	Links []TaskLinkRecord `json:"links"`
}

type TaskExternalRunReply struct {
	Task    TaskWritten `json:"task"`
	Changed bool        `json:"changed"`
}

// NewTodoStillRunning is what a reply says the task's Agent still runs as the owner closes it (#25811): kinds are the
// TodoStillRunningKind values comma-joined, in TodoStillRunningKinds' order; nil when there are none.
func NewTodoStillRunning(machine, session, agent, kinds string, wakeAt time.Time) *TodoStillRunning {
	if kinds == "" {
		return nil
	}
	return &TodoStillRunning{MachineID: wireids.MachineID(machine), SessionID: wireids.SessionID(session), Agent: agent, Kinds: strings.Split(kinds, ","), WakeAt: wakeAt.UTC()}
}
