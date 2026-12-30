package proto

import (
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// GoalInfo is a goal the agent keeps working toward until it holds (docs/integrations/agent-goal.md): Claude Code's /goal, whose
// Stop hook checks the condition each time the agent would stop, or a Codex thread goal.
type GoalInfo struct {
	Objective string `json:"objective"`
	// Status is one of the Goal* values: Claude Code's goals are active until met (complete); Codex has the others too.
	Status string `json:"status"`
	// Reason is Claude Code's latest check of the condition: why it holds, or what is still missing.
	Reason      string    `json:"reason,omitempty"`
	TokensUsed  int       `json:"tokens_used,omitempty"`
	TokenBudget int       `json:"token_budget,omitempty"` // Codex: the budget the goal may spend, 0 when there is none
	Seconds     int       `json:"seconds,omitempty"`      // time spent on it so far
	UpdatedAt   time.Time `json:"updated_at,omitzero"`
}

// PlanCurrentMaxRunes is the single-line rune cap for PlanInfo.Current and each PlanStep.Text.
const PlanCurrentMaxRunes = 120

// PlanItemsMax is the maximum number of lightweight checklist steps carried in PlanInfo.Items.
const PlanItemsMax = 12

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
	Done    int        `json:"done"`
	Total   int        `json:"total"`
	Current string     `json:"current,omitempty"`
	At      time.Time  `json:"at"`
	Items   []PlanStep `json:"items,omitempty"`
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

// ClipPlanLine trims s to its first non-newline line and clips it rune-safely to PlanCurrentMaxRunes runes
// (ending with "…" as the final rune when truncated).
func ClipPlanLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	if len(s) <= PlanCurrentMaxRunes || utf8.RuneCountInString(s) <= PlanCurrentMaxRunes {
		return s
	}
	r := []rune(s)
	return string(r[:PlanCurrentMaxRunes-1]) + "…"
}

// SanitizePlanSteps filters out entries with invalid statuses or empty single-line text, clips each text to
// PlanCurrentMaxRunes, and windows the list to at most PlanItemsMax entries centered around the active step.
func SanitizePlanSteps(items []PlanStep) []PlanStep {
	if len(items) == 0 {
		return nil
	}
	capHint := len(items)
	if capHint > 64 {
		capHint = 64
	}
	clean := make([]PlanStep, 0, capHint)
	for _, item := range items {
		if !item.Status.Valid() {
			continue
		}
		text := ClipPlanLine(item.Text)
		if text == "" {
			continue
		}
		clean = append(clean, PlanStep{Text: text, Status: item.Status})
	}
	if len(clean) == 0 {
		return nil
	}
	return windowPlanSteps(clean)
}

const planWindowLeadContext = 3

func windowPlanSteps(steps []PlanStep) []PlanStep {
	if len(steps) <= PlanItemsMax {
		return steps
	}
	anchor := -1
	for i, s := range steps {
		if s.Status == PlanStepInProgress {
			anchor = i
			break
		}
	}
	if anchor < 0 {
		for i, s := range steps {
			if s.Status == PlanStepPending || s.Status == PlanStepFailed {
				anchor = i
				break
			}
		}
	}
	if anchor < 0 {
		anchor = len(steps) - 1
	}
	start := anchor - planWindowLeadContext
	if start < 0 {
		start = 0
	}
	if maxStart := len(steps) - PlanItemsMax; start > maxStart {
		start = maxStart
	}
	out := make([]PlanStep, PlanItemsMax)
	copy(out, steps[start:start+PlanItemsMax])
	return out
}

// StartGoalMax is the longest goal a session.start carries (Claude Code 2.1.325 takes a /goal condition of at most 4000
// characters; the rest of the margin is for older versions).
const StartGoalMax = 2000

// CodeStartGoalUnsupported: a session.start's goal (a Claude Code /goal typed after the first message is in,
// docs/integrations/agent-goal.md "A goal set at the start") cannot be had there: a node too old for it, an agent
// other than Claude Code, a resume, or a host that cannot type and read a screen. Nothing started; the caller may
// start again without the goal.
const CodeStartGoalUnsupported = "start_goal_unsupported"

// A goal's statuses (Codex's thread_goals.status; Claude Code's goals are only active or complete).
const (
	GoalActive        = "active"
	GoalPaused        = "paused"
	GoalBlocked       = "blocked"
	GoalUsageLimited  = "usage_limited"
	GoalBudgetLimited = "budget_limited"
	GoalComplete      = "complete"
)

// LoopInfo describes a /loop: Claude re-runs Prompt on its own. Kind "wakeup" is a finite next wake
// (ScheduleWakeup or a one-shot CronCreate, which keeps Cron); kind "cron" is a recurring cron job.
type LoopInfo struct {
	Kind            string    `json:"kind"`
	Prompt          string    `json:"prompt,omitempty"`
	Reason          string    `json:"reason,omitempty"`
	IntervalSeconds int       `json:"interval_seconds,omitempty"`
	NextAt          time.Time `json:"next_at,omitzero"`
	Cron            string    `json:"cron,omitempty"`
	Ticks           int       `json:"ticks,omitempty"` // wakeups scheduled so far
}
