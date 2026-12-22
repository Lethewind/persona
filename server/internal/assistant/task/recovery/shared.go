package recovery

// Copies of the root's small helpers the restart recovery shares with the code that stays there, each naming its
// source.

// AgentSendParams are an agent_send's session.send parameters (tools.go).
func AgentSendParams(session, text string, dismissNotice bool) map[string]any {
	p := map[string]any{"session_id": session, "text": text}
	if dismissNotice {
		p["dismiss_notice"] = true
	}
	return p
}

// The routed feed item (tasks.go): its kind, whose ref is the to-do id, and its from when Persona wrote it to the
// task's agent, which the apps draw folded, as Persona's.
const (
	feedRouted          = "routed"
	routedFromAssistant = "assistant"
)
