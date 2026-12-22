package hubapi

import (
	"time"
)

// BackgroundTaskID identifies a background command, subagent, Monitor or workflow task on the wire (e.g. "b85polnoj").
type BackgroundTaskID string

// String returns the task ID as it is on the wire.
func (id BackgroundTaskID) String() string { return string(id) }

// BackgroundTaskKind classifies a BackgroundTask on the wire (docs/protocol/protocol.md).
// A value this side does not know keeps its raw string on JSON round-trip and is not Valid.
type BackgroundTaskKind string

const (
	BackgroundTaskKindShell    BackgroundTaskKind = "shell"
	BackgroundTaskKindAgent    BackgroundTaskKind = "agent"
	BackgroundTaskKindMonitor  BackgroundTaskKind = "monitor"
	BackgroundTaskKindWorkflow BackgroundTaskKind = "workflow"
)

// Valid reports whether k is one of BackgroundTaskKinds.
func (k BackgroundTaskKind) Valid() bool {
	switch k {
	case BackgroundTaskKindShell, BackgroundTaskKindAgent, BackgroundTaskKindMonitor, BackgroundTaskKindWorkflow:
		return true
	default:
		return false
	}
}

// BackgroundTaskStatus is the terminal outcome of a retained entry in Session.BackgroundEnded()
// (docs/protocol/protocol.md). Running entries leave Status empty; a value this side does not know
// keeps its raw string on JSON round-trip and is not Valid.
type BackgroundTaskStatus string

const (
	BackgroundTaskStatusCompleted BackgroundTaskStatus = "completed"
	BackgroundTaskStatusFailed    BackgroundTaskStatus = "failed"
	BackgroundTaskStatusStopped   BackgroundTaskStatus = "stopped"
	BackgroundTaskStatusKilled    BackgroundTaskStatus = "killed"
	BackgroundTaskStatusEnded     BackgroundTaskStatus = "ended"
)

// Valid reports whether s is one of BackgroundTaskStatuses.
func (s BackgroundTaskStatus) Valid() bool {
	switch s {
	case BackgroundTaskStatusCompleted, BackgroundTaskStatusFailed, BackgroundTaskStatusStopped,
		BackgroundTaskStatusKilled, BackgroundTaskStatusEnded:
		return true
	default:
		return false
	}
}

// BackgroundTask is a Bash command, subagent, Monitor or workflow Claude runs in the background (run_in_background).
type BackgroundTask struct {
	ID          BackgroundTaskID   `json:"id"`   // task id from the tool result (e.g. "b85polnoj")
	Kind        BackgroundTaskKind `json:"kind"` // "shell" | "agent" | "monitor" | "workflow"
	Description string             `json:"description,omitempty"`
	StartedAt   time.Time          `json:"started_at"`
	// ExpiresAt: when a Monitor stops by itself ("expires in 30m"); zero when it does not say.
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	// Status / EndedAt / ExitCode are set on retained entries in Session.BackgroundEnded(), never on running ones.
	Status BackgroundTaskStatus `json:"status,omitempty"`
}

// Subagent is an agent the session launched (the Agent tool), with its own transcript.
type Subagent struct {
	ID          string    `json:"id"`         // agent id (agent-<id>.jsonl)
	SessionID   string    `json:"session_id"` // "<parent>@<id>": readable like any session
	Type        string    `json:"type,omitempty"`
	Description string    `json:"description,omitempty"`
	ToolUseID   string    `json:"tool_use_id,omitempty"`
	Running     bool      `json:"running"`
	Background  bool      `json:"background,omitempty"`
	StartedAt   time.Time `json:"started_at,omitempty"`
	// UpdatedAt is when it last wrote a message or a tool result (its file's mtime only before it wrote one): it moves
	// when there is something new to show, not with every line the file gets (#5602).
	UpdatedAt time.Time `json:"updated_at,omitempty"`
	LastText  string    `json:"last_text,omitempty"`
	// Model is the model it ran on, its latest reply's in its own transcript (never <synthetic>), not the one its
	// Agent call asked for (#5030).
	Model string `json:"model,omitempty"`
}
