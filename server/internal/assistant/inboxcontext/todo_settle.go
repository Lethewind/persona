package inboxcontext

import "strings"

const (
	// TriggerReplied settles exclusive inbox-spawned prep to-dos after the user replies.
	TriggerReplied = "replied"
	// TriggerArchived settles exclusive inbox-spawned prep to-dos after the user explicitly archives/completes the item.
	TriggerArchived = "archived"

	// MaxSpawnedTodoIDs bounds the number of spawned prep to-do IDs recorded on one Inbox item.
	MaxSpawnedTodoIDs = 16
)

// AppendSpawnedTodoID appends todoID to existing without duplicates, capping to the most
// recent MaxSpawnedTodoIDs entries.
func AppendSpawnedTodoID(existing []string, todoID string) []string {
	id := strings.TrimSpace(todoID)
	if id == "" {
		return existing
	}
	for _, cur := range existing {
		if cur == id {
			return existing
		}
	}
	out := append(existing, id)
	if len(out) > MaxSpawnedTodoIDs {
		out = append([]string(nil), out[len(out)-MaxSpawnedTodoIDs:]...)
	}
	return out
}

// SettleReasonKey returns the i18n message key describing why an inbox-spawned prep to-do
// was automatically settled.
func SettleReasonKey(trigger string) string {
	switch trigger {
	case TriggerReplied:
		return "assistant-todos.inbox_settled_replied"
	case TriggerArchived:
		return "assistant-todos.inbox_settled_archived"
	default:
		return ""
	}
}

// SettleCandidate holds the conservative guard inputs evaluated before automatically
// closing a to-do spawned by an Inbox item's processing conversation.
type SettleCandidate struct {
	todoID                string
	itemID                string
	trigger               string
	open                  bool
	fromInboxOrigin       bool
	recordedOnItem        bool
	standalone            bool
	hasActiveAgent        bool
	hasUnmergedPR         bool
	sharedByOtherOpenItem bool
}

// NewSettleCandidate constructs a SettleCandidate with explicit guard facts.
func NewSettleCandidate(
	todoID, itemID, trigger string,
	open, fromInboxOrigin, recordedOnItem, standalone, hasActiveAgent, hasUnmergedPR, sharedByOtherOpenItem bool,
) SettleCandidate {
	return SettleCandidate{
		todoID:                strings.TrimSpace(todoID),
		itemID:                strings.TrimSpace(itemID),
		trigger:               strings.TrimSpace(trigger),
		open:                  open,
		fromInboxOrigin:       fromInboxOrigin,
		recordedOnItem:        recordedOnItem,
		standalone:            standalone,
		hasActiveAgent:        hasActiveAgent,
		hasUnmergedPR:         hasUnmergedPR,
		sharedByOtherOpenItem: sharedByOtherOpenItem,
	}
}

// SettleDecision is the conservative auto-settlement verdict for a SettleCandidate.
type SettleDecision struct {
	settle bool
	reason string
}

// Settle reports whether all conservative safety guards passed.
func (d SettleDecision) Settle() bool { return d.settle }

// Reason returns the stable diagnostic code explaining the decision.
func (d SettleDecision) Reason() string { return d.reason }

// EvaluateSettle enforces all conservative guards before auto-closing an inbox-spawned
// prep to-do. It errs on the side of keeping a to-do open whenever any guard fails.
func EvaluateSettle(c SettleCandidate) SettleDecision {
	if c.todoID == "" || c.itemID == "" || SettleReasonKey(c.trigger) == "" {
		return SettleDecision{settle: false, reason: "invalid_trigger"}
	}
	if !c.open {
		return SettleDecision{settle: false, reason: "not_open"}
	}
	if !c.fromInboxOrigin {
		return SettleDecision{settle: false, reason: "not_inbox_origin"}
	}
	if !c.recordedOnItem {
		return SettleDecision{settle: false, reason: "not_recorded_for_item"}
	}
	if !c.standalone {
		return SettleDecision{settle: false, reason: "non_standalone_task"}
	}
	if c.hasActiveAgent {
		return SettleDecision{settle: false, reason: "active_agent"}
	}
	if c.hasUnmergedPR {
		return SettleDecision{settle: false, reason: "unmerged_pr"}
	}
	if c.sharedByOtherOpenItem {
		return SettleDecision{settle: false, reason: "shared_with_other_inbox_item"}
	}
	return SettleDecision{settle: true, reason: "ok"}
}

// PRStateInput represents one observed PR URL and state string on a to-do.
type PRStateInput struct {
	url   string
	state string
}

// NewPRStateInput constructs a PRStateInput from a PR URL and state string.
func NewPRStateInput(rawURL, state string) PRStateInput {
	return PRStateInput{url: strings.TrimSpace(rawURL), state: strings.TrimSpace(state)}
}

// HasUnmergedPR reports conservatively whether any delivery or observed PR on a to-do
// is not confirmed merged or closed. normalize maps raw PR URLs to canonical keys.
func HasUnmergedPR(
	waitsForOwner bool,
	delivery, merged, legacyPRs []string,
	observed []PRStateInput,
	normalize func(string) string,
) bool {
	if waitsForOwner {
		return true
	}
	mergedSet := make(map[string]bool, len(merged))
	for _, u := range merged {
		if k := normalize(u); k != "" {
			mergedSet[k] = true
		}
	}
	for _, u := range delivery {
		if !mergedSet[normalize(u)] {
			return true
		}
	}
	observedDone := make(map[string]bool, len(observed))
	for _, st := range observed {
		if st.url == "" {
			continue
		}
		done := strings.EqualFold(st.state, "merged") || strings.EqualFold(st.state, "closed")
		if !done {
			return true
		}
		if k := normalize(st.url); k != "" {
			observedDone[k] = true
		}
	}
	for _, raw := range legacyPRs {
		u := strings.TrimSpace(raw)
		if u == "" {
			continue
		}
		k := normalize(u)
		if !mergedSet[k] && !observedDone[k] {
			return true
		}
	}
	return false
}
