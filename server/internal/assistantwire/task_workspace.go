package assistantwire

// TaskWorkspacePath is the module's manager-local route prefix.
const TaskWorkspacePath = "/api/v1/modules/task-workspace"

// TaskWorkspaceModule is the built-in module id that owns TaskWorkspacePath.
const TaskWorkspaceModule = "task-workspace"

func init() {
	Routes = append(Routes,
		"GET "+TaskWorkspacePath+"/board",
		"GET "+TaskWorkspacePath+"/history",
		"GET "+TaskWorkspacePath+"/health",
		"GET "+TaskWorkspacePath+"/capabilities",
		"GET "+TaskWorkspacePath+"/directions",
		"GET "+TaskWorkspacePath+"/directions/{id}",
		"POST "+TaskWorkspacePath+"/directions",
		"PUT "+TaskWorkspacePath+"/directions/{id}/name",
		"PUT "+TaskWorkspacePath+"/directions/{id}/notes",
		"POST "+TaskWorkspacePath+"/directions/{id}/end",
		"GET "+TaskWorkspacePath+"/workspace-profiles",
		"PUT "+TaskWorkspacePath+"/workspace-profiles",
		"GET "+TaskWorkspacePath+"/attention-prefs",
		"PUT "+TaskWorkspacePath+"/attention-prefs",
		"GET "+TaskWorkspacePath+"/hierarchy/{task_id}",
		"PUT "+TaskWorkspacePath+"/hierarchy/{task_id}",
		"DELETE "+TaskWorkspacePath+"/hierarchy/{task_id}",
		"POST "+TaskWorkspacePath+"/tasks/{id}/split",
		"POST "+TaskWorkspacePath+"/tasks/{id}/merge",
		"GET "+TaskWorkspacePath+"/write-conflicts",
		"GET "+TaskWorkspacePath+"/mergetrain",
		"GET "+TaskWorkspacePath+"/decisions/groups",
		"POST "+TaskWorkspacePath+"/decisions/batch",
		"POST "+TaskWorkspacePath+"/reorganize",
		"POST "+TaskWorkspacePath+"/retitle",
		"GET "+TaskWorkspacePath+"/tasks/{id}/trace",
		"POST "+TaskWorkspacePath+"/progress", // the Progress button (docs/assistant/owner-utterances.md "Progress")
		// The triage of a past window and the owner's corrections, for the command line (owner-utterances.md "Sorting a past window").
		"POST "+TaskWorkspacePath+"/triage/window",
		"GET "+TaskWorkspacePath+"/triage/window",
		"POST "+TaskWorkspacePath+"/triage/corrections",
		"GET "+TaskWorkspacePath+"/okr/directions/{id}",
	)
}

type WorkspaceHierarchyLink struct {
	TaskID TaskID `json:"task_id"`
	PartOf TaskID `json:"part_of"`
}

// WorkspaceHierarchy is the parent and immediate children of a task.
type WorkspaceHierarchy struct {
	WorkspaceHierarchyLink
	Children   []TaskID      `json:"children"`
	Parent     *TaskSummary  `json:"parent,omitempty"`
	ChildItems []TaskSummary `json:"child_items,omitempty"`
}

type WorkspaceSplitPriority string

const (
	WorkspaceSplitPriorityHigh   WorkspaceSplitPriority = "high"
	WorkspaceSplitPriorityNormal WorkspaceSplitPriority = "normal"
	WorkspaceSplitPriorityLow    WorkspaceSplitPriority = "low"
)

type WorkspaceSplitChild struct {
	Title          TaskTitle              `json:"title"`
	Notes          string                 `json:"notes,omitempty"`
	Priority       WorkspaceSplitPriority `json:"priority,omitempty"`
	AfterIndices   []int                  `json:"after_indices,omitempty"`
	After          []TaskID               `json:"after,omitempty"`
	MoveBlockerIDs []TodoBlockerID        `json:"move_blocker_ids,omitempty"`
	CopyRepoLinks  bool                   `json:"copy_repo_links,omitempty"`
}

type WorkspaceSplitRequest struct {
	Children []WorkspaceSplitChild `json:"children"`
}

type WorkspaceSplitChildResult struct {
	ID    TaskID    `json:"id"`
	Title TaskTitle `json:"title"`
	After []TaskID  `json:"after,omitempty"`
}

type WorkspaceSplitResult struct {
	SourceID      TaskID                      `json:"source_id"`
	Children      []WorkspaceSplitChildResult `json:"children"`
	MovedBlockers int                         `json:"moved_blockers"`
}

type WorkspaceMergeRequest struct {
	SourceID             TaskID `json:"source_id"`
	ForceWithActiveAgent bool   `json:"force_with_active_agent,omitempty"`
}

type WorkspaceMergeResult struct {
	TargetID            TaskID   `json:"target_id"`
	SourceID            TaskID   `json:"source_id"`
	ReparentedChildren  []TaskID `json:"reparented_children"`
	TransferredBlockers int      `json:"transferred_blockers"`
	TransferredLinks    int      `json:"transferred_links"`
}

type WorkspaceConflictLayer string

const (
	WorkspaceConflictStatic  WorkspaceConflictLayer = "static"
	WorkspaceConflictRuntime WorkspaceConflictLayer = "runtime"
	WorkspaceConflictBoth    WorkspaceConflictLayer = "both"
)

type WorkspaceConflictAction string

const (
	WorkspaceConflictSerialize      WorkspaceConflictAction = "serialize"
	WorkspaceConflictWarnOverridden WorkspaceConflictAction = "warn_overridden"
)

type WorkspaceWriteConflict struct {
	TaskA          TaskID                  `json:"task_a"`
	TaskB          TaskID                  `json:"task_b"`
	RepoKey        string                  `json:"repo_key"`
	Layer          WorkspaceConflictLayer  `json:"layer"`
	Action         WorkspaceConflictAction `json:"action"`
	StaticOverlaps []string                `json:"static_overlaps,omitempty"`
	RuntimeFiles   []string                `json:"runtime_files,omitempty"`
}

type WorkspaceWriteConflicts struct {
	Conflicts []WorkspaceWriteConflict `json:"conflicts"`
}
