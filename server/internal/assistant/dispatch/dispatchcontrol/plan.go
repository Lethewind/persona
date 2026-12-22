package dispatchcontrol

// PlanStarted is the only plan state whose saved tasks may dispatch.
const PlanStarted = "started"

// SavedPlanTask is the task row the started plan stored at the task's index.
type SavedPlanTask struct {
	todoID   string
	taskType string
}

// NewSavedPlanTask builds the saved-task projection from root plan rows.
func NewSavedPlanTask(todoID, taskType string) SavedPlanTask {
	return SavedPlanTask{todoID: todoID, taskType: taskType}
}

// TodoID is the saved to-do id.
func (t SavedPlanTask) TodoID() string { return t.todoID }

// TaskType is the saved task family.
func (t SavedPlanTask) TaskType() string { return t.taskType }

// PlanKind resolves the dispatch kind of one plan task from the saved plan
// row. Any mismatch, missing row or unknown family yields "unknown".
func PlanKind(state, planID, taskPlanID string, index int, taskID, taskType string, saved *SavedPlanTask) string {
	if saved == nil || state != PlanStarted || planID == "" || planID != taskPlanID || index < 0 {
		return "unknown"
	}
	if taskID == "" || saved.todoID != taskID || saved.taskType != taskType {
		return "unknown"
	}
	switch saved.taskType {
	case "architecture", "complex_plan", "plan", "research", "development", "frontend", "review", "visual", "diagnose":
		return saved.taskType
	}
	return "unknown"
}

// PlanKindOf resolves the kind from the saved task's scalar fields directly,
// for hosts that already hold the saved row's two strings.
func PlanKindOf(state, planID, taskPlanID string, index int, taskID, taskType, savedTodoID, savedTaskType string) string {
	saved := NewSavedPlanTask(savedTodoID, savedTaskType)
	return PlanKind(state, planID, taskPlanID, index, taskID, taskType, &saved)
}

// PlanLocked reports whether the start already carries an explicit placement,
// model, launcher, effort, channel, runtime, pool or role pipeline: such a
// snapshot cannot be reshaped by dispatch routes.
func PlanLocked(model, launcher, effort, channel, runtime, pool string, rolePipeline bool) bool {
	return model != "" || launcher != "" || effort != "" || channel != "" || runtime != "" || pool != "" || rolePipeline
}
