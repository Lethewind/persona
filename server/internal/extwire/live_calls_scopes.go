package extwire

// The routes of a voice call going on now that an extension's token may call: reporting and ending its own call, bound
// to a conversation (session) on a computer (docs/assistant/voice.md "Calls going on now"). They need agents.control,
// which lets the voice extension act on that session and which the built-in voice extension's all-scope token and the
// official voice package both hold; listing the calls and ending one from another device stay with full credentials.
func init() {
	addRouteScopes(map[string]string{
		"PUT /api/v1/assistant/live-calls/{id}":    ScopeAgentsControl,
		"DELETE /api/v1/assistant/live-calls/{id}": ScopeAgentsControl,
	})
}
