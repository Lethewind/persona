package hubapi

import (
	"slices"
	"time"
)

// GoalInfo is a goal the agent keeps working toward until it holds (docs/integrations/agent-goal.md): Claude Code's /goal, whose
// Stop hook checks the condition each time the agent would stop, or a Codex thread goal.
type GoalInfo struct {
	Objective string `json:"objective"`
	// Status is one of the Goal* values: Claude Code's goals are active until met (complete); Codex has the others too.
	Status string `json:"status"`
	// Reason is Claude Code's latest check of the condition: why it holds, or what is still missing.
	Reason    string    `json:"reason,omitempty"`
	Seconds   int       `json:"seconds,omitempty"` // time spent on it so far
	UpdatedAt time.Time `json:"updated_at,omitempty"`
}

// PlanStepStatus is the closed set of statuses for one step in PlanInfo.Items.
type PlanStepStatus string

const (
	PlanStepPending    PlanStepStatus = "pending"
	PlanStepInProgress PlanStepStatus = "in_progress"
	PlanStepDone       PlanStepStatus = "done"
	PlanStepSkipped    PlanStepStatus = "skipped"
	PlanStepFailed     PlanStepStatus = "failed"
)

// Valid reports whether s is a defined PlanStepStatus value.
func (s PlanStepStatus) Valid() bool {
	switch s {
	case PlanStepPending, PlanStepInProgress, PlanStepDone, PlanStepSkipped, PlanStepFailed:
		return true
	default:
		return false
	}
}

func (s PlanStepStatus) String() string { return string(s) }

// PlanStep is one lightweight checklist entry in PlanInfo.Items.
type PlanStep struct {
	Text   string         `json:"text"`
	Status PlanStepStatus `json:"status"`
}

// PlanInfo is an agent's latest task list, counted (docs/integrations/agent-goal.md "Plan"): Done of Total items completed,
// Current, the item in progress (its activeForm, else its subject) on one line, "" when none is, and Items, an optional
// bounded snapshot (at most PlanItemsMax entries) of the checklist steps. At is when Done, Total, Current, or Items last changed.
type PlanInfo struct {
	Done  int        `json:"done"`
	Total int        `json:"total"`
	At    time.Time  `json:"at"`
	Items []PlanStep `json:"items,omitempty"`
}

// Clone returns a deep copy of p (including its Items slice), or nil when p is nil.
func (p *PlanInfo) Clone() *PlanInfo {
	if p == nil {
		return nil
	}
	cp := *p
	if len(p.Items) > 0 {
		cp.Items = slices.Clone(p.Items)
	} else {
		cp.Items = nil
	}
	return &cp
}
