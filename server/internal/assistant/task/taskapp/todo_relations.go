package taskapp

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// PrerequisiteSummary uses only the completion reason retained on both full and header-only rows.
func PrerequisiteSummary(reason string, closed bool, doneReason string) string {
	if reason != prompts.ParentCloseoutOutcomeDone || !closed {
		return ""
	}
	return textfmt.Cut(textfmt.OneLine(doneReason), 240)
}

// AfterOutcomes combines evaluated delivery evidence with the current state of each prerequisite.
func AfterOutcomes(ids []string, satisfied []prompts.SupervisePrerequisite, lookup func(string) prompts.SupervisePrerequisite) []prompts.SupervisePrerequisite {
	byID := make(map[string]prompts.SupervisePrerequisite, len(satisfied))
	for _, prerequisite := range satisfied {
		byID[prerequisite.ID] = prerequisite
	}
	out := make([]prompts.SupervisePrerequisite, 0, len(ids))
	for _, id := range ids {
		prerequisite, ok := byID[id]
		if !ok {
			prerequisite = lookup(id)
		}
		out = append(out, prerequisite)
	}
	return out
}

// AfterAttentionKey identifies an all-settled round that requires a supervisor decision.
// Successful prerequisites share the existing readiness key regardless of how they completed.
func AfterAttentionKey(outcomes []prompts.SupervisePrerequisite) string {
	var failures []string
	for _, prerequisite := range outcomes {
		if prerequisite.Reason == "" {
			return ""
		}
		if prerequisite.NeedsAttention() {
			failures = append(failures, prerequisite.ID+":"+prerequisite.Reason)
		}
	}
	if len(failures) == 0 {
		return ""
	}
	slices.Sort(failures)
	return "@attention:" + strings.Join(failures, ",")
}

// SnapshotChildren rolls up real part_of children, including closed rows outside the snapshot window.
type SnapshotChildren struct {
	done, total, cancelled, startFailed int
	state                               string
}

// Count adds a real child to the completion tally.
func (c SnapshotChildren) Count(outcome string) SnapshotChildren {
	c.total++
	switch outcome {
	case prompts.ParentCloseoutOutcomeDone:
		c.done++
	case prompts.ParentCloseoutOutcomeCancelled:
		c.cancelled++
	case prompts.ParentCloseoutOutcomeStartFailed:
		c.startFailed++
	}
	return c
}

// RollState keeps the highest-priority state of open children.
func (c SnapshotChildren) RollState(state string) SnapshotChildren {
	switch {
	case state == "working" || state == "awaiting_review" || state == "unread":
		c.state = "working"
	case c.state == "" && (state == "waiting" || state == "parked" || state == "usage_limit" || strings.HasPrefix(state, "pr_")):
		c.state = "waiting"
	}
	return c
}

// ParentState reflects active children for a parent that would otherwise read as not started.
func (c SnapshotChildren) ParentState(state string) string {
	if state == "not_started" && c.state != "" {
		return c.state
	}
	return state
}

// SetSnapshotProgress attaches a completion tally to the parent.
func (c SnapshotChildren) SetSnapshotProgress(task *prompts.SnapshotTask) {
	task.ChildrenDone, task.ChildrenTotal = c.done, c.total
	task.ChildrenCancelled, task.ChildrenStartFailed = c.cancelled, c.startFailed
}

// SnapshotAfter summarizes prerequisites without treating failures as permission to dispatch.
func SnapshotAfter(outcomes []prompts.SupervisePrerequisite, ready bool) *prompts.SnapshotAfter {
	after := &prompts.SnapshotAfter{Ready: ready}
	for _, prerequisite := range outcomes {
		switch prerequisite.Reason {
		case prompts.ParentCloseoutOutcomeCancelled:
			after.Cancelled++
		case prompts.ParentCloseoutOutcomeStartFailed:
			after.StartFailed++
		}
	}
	return after
}
