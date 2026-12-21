package assistantwire

// A separate start route prevents older managers from silently ignoring
// permission confirmations and starting the entire batch after a downgrade.
const (
	CapabilityPlanPermissionPreview = "permissions.task-plan-preview"
	RoutePlanPermissionPreview      = "POST /api/v1/task-plans/{id}/permission-preview"
	RoutePlanPermissionStart        = "POST /api/v1/task-plans/{id}/permission-start"
)

func init() {
	Routes = append(Routes, RoutePlanPermissionPreview, RoutePlanPermissionStart)
}

// TaskPlanEventType identifies a task plan broadcast.
type TaskPlanEventType string

const TaskPlanChanged TaskPlanEventType = "task_plan"

// TaskPlanEvent carries the manager's plan projection over the existing socket event.
type TaskPlanEvent[Plan any] struct {
	Type TaskPlanEventType `json:"type"`
	Plan Plan              `json:"plan"`
}
