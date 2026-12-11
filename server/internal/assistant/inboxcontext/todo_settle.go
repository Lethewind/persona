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

// TodoIsStandalone reports whether a to-do has no plan, parent, dependency, personal, inbox, wait, or merge linkage.
func TodoIsStandalone(planID, partOf string, afterLen int, kind, itemType, inboxItem string, hasResponsible bool, waitingKind, waitingOn, splitFrom, mergedInto string) bool {
	return planID == "" && partOf == "" && afterLen == 0 && kind == "" &&
		itemType != "personal" && inboxItem == "" && !hasResponsible &&
		waitingKind == "" && waitingOn == "" && splitFrom == "" && mergedInto == ""
}

// CollectSettleScope aggregates open sibling Inbox item IDs, referenced to-do IDs, and linked Agent session IDs
// so conservative auto-settlement never touches shared to-dos or sessions.
func CollectSettleScope[K comparable, I any](
	items map[K]I,
	itemID string,
	inspect func(I) (id string, open bool, todoIDs, sessions []string),
) (openItems, sharedTodos, sharedSessions map[string]bool) {
	openItems, sharedTodos, sharedSessions = map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, other := range items {
		id, open, todos, sessions := inspect(other)
		if id == "" || id == itemID || !open {
			continue
		}
		openItems[id] = true
		for _, tid := range todos {
			if tid != "" {
				sharedTodos[tid] = true
			}
		}
		for _, sid := range sessions {
			if sid != "" {
				sharedSessions[sid] = true
			}
		}
	}
	return openItems, sharedTodos, sharedSessions
}

// AppendOriginFallbackTodos merges open to-dos originated by procSession whose agents match chainSessions.
func AppendOriginFallbackTodos[T any](
	candidates []string,
	todos []T,
	procSession string,
	chainSessions map[string]bool,
	inspect func(T) (id string, open bool, origin string, agentSessions []string),
) []string {
	if procSession == "" || len(chainSessions) == 0 {
		return candidates
	}
	for _, t := range todos {
		id, open, origin, sessions := inspect(t)
		if !open || origin != procSession {
			continue
		}
		for _, sid := range sessions {
			if chainSessions[sid] {
				candidates = AppendSpawnedTodoID(candidates, id)
				break
			}
		}
	}
	return candidates
}

// HasActiveAgentSession reports whether any non-released agent entry is queued, running, or in unknown state.
func HasActiveAgentSession[A any](agents []A, skip func(A) bool, active func(A) bool) bool {
	for _, a := range agents {
		if !skip(a) && active(a) {
			return true
		}
	}
	return false
}

// CollectPRStateInputs gathers primary and secondary PR observations into PRStateInput records.
func CollectPRStateInputs[P any](hasPrimary bool, primaryURL, primaryState string, others []P, extract func(P) (string, string)) []PRStateInput {
	observed := make([]PRStateInput, 0, 1+len(others))
	if hasPrimary {
		observed = append(observed, NewPRStateInput(primaryURL, primaryState))
	}
	for _, pr := range others {
		u, st := extract(pr)
		observed = append(observed, NewPRStateInput(u, st))
	}
	return observed
}

// BuildRichTaskInputs converts non-cancelled raw to-dos into TaskInput records for rich Inbox context.
func BuildRichTaskInputs[T any](raw []T, cancelled func(T) bool, convert func(T) TaskInput) []TaskInput {
	tasks := make([]TaskInput, 0, len(raw))
	for _, t := range raw {
		if !cancelled(t) {
			tasks = append(tasks, convert(t))
		}
	}
	return tasks
}

// RunSpawnedTodoSettle evaluates every candidate to-do conservatively and settles those passing all guards.
func RunSpawnedTodoSettle[T any](
	candidates []string,
	itemID, trigger string,
	openItems, sharedTodos, sharedSessions map[string]bool,
	loadTodo func(todoID string) (T, bool),
	inspectTodo func(T) (isOpen, fromOrigin, standalone, activeAgent, unmergedPR bool, agentSessions []string, inboxItem string),
	linkedItemsOf func(todoID, inboxItem string) ([]string, error),
	settleOne func(todoID string),
) {
	for _, todoID := range candidates {
		t, ok := loadTodo(todoID)
		if !ok {
			continue
		}
		isOpen, fromOrigin, standalone, activeAgent, unmergedPR, agentSessions, inboxItem := inspectTodo(t)
		shared := sharedTodos[todoID]
		if !shared {
			for _, sid := range agentSessions {
				if sharedSessions[sid] {
					shared = true
					break
				}
			}
		}
		if !shared {
			linkedItems, err := linkedItemsOf(todoID, inboxItem)
			if err != nil {
				shared = true
			} else {
				for _, otherID := range linkedItems {
					if otherID != itemID && openItems[otherID] {
						shared = true
						break
					}
				}
			}
		}
		if EvaluateSettle(NewSettleCandidate(todoID, itemID, trigger, isOpen, fromOrigin, true, standalone, activeAgent, unmergedPR, shared)).Settle() {
			settleOne(todoID)
		}
	}
}

// MapStrings projects items to a string slice using fn.
func MapStrings[T any](items []T, fn func(T) string) []string {
	out := make([]string, len(items))
	for i, item := range items {
		out[i] = fn(item)
	}
	return out
}

// NonEmptyStringSet projects items with fn and keeps every non-empty string in a set.
func NonEmptyStringSet[T any](items []T, fn func(T) string) map[string]bool {
	out := make(map[string]bool, len(items))
	for _, item := range items {
		if v := fn(item); v != "" {
			out[v] = true
		}
	}
	return out
}
