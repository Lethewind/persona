package workspace

import "github.com/nwverse/persona/server/internal/assistantwire"

// ClassifyViewSection maps a stated section or projected TodoSummary to its board section and sub-order.
// It returns ok=false when neither stateSection nor v is set so the caller can fall back to raw fields.
func ClassifyViewSection(stateSection string, v *assistantwire.TodoSummary, cancelled, reviewPending bool) (assistantwire.TodoBoardSectionKey, int, bool) {
	if stateSection != "" {
		if stateSection == "can_wait" && v != nil && v.Section == assistantwire.TodoListSectionNeedsYou && v.CanWait {
			return assistantwire.TodoBoardSectionKeyNeedsYou, 0, true
		}
		if stateSection == string(assistantwire.TodoListSectionWorking) {
			return assistantwire.TodoBoardSectionKeyInProgress, 0, true
		}
		return assistantwire.TodoBoardSectionKey(stateSection), 0, true
	}
	if v == nil {
		return "", 0, false
	}
	switch {
	case v.Reason == assistantwire.TodoReasonCanceled || ViewIsClosed(*v) && cancelled:
		return assistantwire.TodoBoardSectionKeyCancelled, 0, true
	case v.Section == assistantwire.TodoListSectionCanWait:
		return assistantwire.TodoBoardSectionKeyCanWait, 0, true
	case v.Section == assistantwire.TodoListSectionNeedsYou || v.Phase == assistantwire.TodoPhaseNeedsYou:
		return assistantwire.TodoBoardSectionKeyNeedsYou, 0, true
	case ViewIsClosed(*v):
		if v.Section == assistantwire.TodoListSectionJustFinished {
			return assistantwire.TodoBoardSectionKeyDone, 0, true
		}
		return assistantwire.TodoBoardSectionKeyDone, 1, true
	case v.Section == assistantwire.TodoListSectionSomeday || v.Phase == assistantwire.TodoPhaseSomeday:
		return assistantwire.TodoBoardSectionKeySomeday, 0, true
	case reviewPending:
		return assistantwire.TodoBoardSectionKeyPendingReview, 0, true
	case v.Section == assistantwire.TodoListSectionJustFinished:
		return assistantwire.TodoBoardSectionKeyPendingReview, 1, true
	case v.Section == assistantwire.TodoListSectionWorking || v.Phase == assistantwire.TodoPhaseWorking:
		return assistantwire.TodoBoardSectionKeyInProgress, 0, true
	case v.Section == assistantwire.TodoListSectionWaiting || v.Phase == assistantwire.TodoPhaseWaiting:
		return assistantwire.TodoBoardSectionKeyWaiting, 0, true
	default:
		return assistantwire.TodoBoardSectionKeyTodo, 0, true
	}
}

// ClassifyFallbackSection classifies a to-do without a precomputed TodoSummary from its raw status flags.
func ClassifyFallbackSection(cancelled, closedForGood, someday, needsUser, reviewPending, waiting, activeAgent bool) (assistantwire.TodoBoardSectionKey, int) {
	switch {
	case cancelled:
		return assistantwire.TodoBoardSectionKeyCancelled, 0
	case closedForGood:
		return assistantwire.TodoBoardSectionKeyDone, 1
	case someday:
		return assistantwire.TodoBoardSectionKeySomeday, 0
	case needsUser:
		return assistantwire.TodoBoardSectionKeyNeedsYou, 0
	case reviewPending:
		return assistantwire.TodoBoardSectionKeyPendingReview, 0
	case waiting:
		return assistantwire.TodoBoardSectionKeyWaiting, 0
	case activeAgent:
		return assistantwire.TodoBoardSectionKeyInProgress, 0
	default:
		return assistantwire.TodoBoardSectionKeyTodo, 0
	}
}
