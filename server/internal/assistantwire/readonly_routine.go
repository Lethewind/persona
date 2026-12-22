package assistantwire

// CodexReadonlyRoutineEnv selects a narrower catalog on the node's own stdio
// server. It is a restriction, never evidence of the caller's identity.
const CodexReadonlyRoutineEnv = "PERSONA_CODEX_READONLY_ROUTINE"

// CodexReadonlyRoutineTools are direct calls only. In particular, approving
// the fold dispatcher would approve arbitrary tools hidden in its arguments.
func CodexReadonlyRoutineTools() []string {
	return []string{
		"persona_tools_search", "kb_list", "kb_search", "kb_get",
		"schedule_state_set", "schedule_run_quiet", "inbox_post", "kb_update",
	}
}
