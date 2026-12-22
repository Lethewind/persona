package dispatchcontrol

// Conversation class names for dispatch policy rules. These mirror the root
// policy vocabulary.
const (
	ClassMain                 = "main"
	ClassLeader               = "leader"
	ClassBackgroundSupervisor = "background_supervisor"
	ClassScheduled            = "scheduled"
	ClassOther                = "other"
)

// ClassInput are the root-owned classification facts.
type ClassInput struct {
	sessionID          string
	mainID             string
	isLeader           bool
	isBackground       bool
	isTaskConversation bool
	// originTask already applies the origin book's machine match.
	originTask bool
}

// NewClassInput gathers the host classification facts.
func NewClassInput(sessionID, mainID string, isLeader, isBackground, isTaskConversation, originTask bool) ClassInput {
	return ClassInput{
		sessionID:          sessionID,
		mainID:             mainID,
		isLeader:           isLeader,
		isBackground:       isBackground,
		isTaskConversation: isTaskConversation,
		originTask:         originTask,
	}
}

// ConversationClass resolves the dispatch class most specific first. A task's
// own conversation keeps its class even when schedule/task reads fail, so the
// origin book facts are supplied by the host.
func ConversationClass(in ClassInput) string {
	if in.sessionID == "" {
		return ClassOther
	}
	if in.mainID != "" && in.mainID == in.sessionID {
		return ClassMain
	}
	if in.isLeader {
		return ClassLeader
	}
	if in.isBackground {
		return ClassBackgroundSupervisor
	}
	if in.isTaskConversation || in.originTask {
		return ClassScheduled
	}
	return ClassOther
}
