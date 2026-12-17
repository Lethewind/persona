package extwire

// Read-only Swarm Board routes follow the same extension scopes as session info and assistant conversation feeds.
func init() {
	addRouteScopes(map[string]string{
		"GET /api/v1/sessions/{mid}/{sid}/swarm":         ScopeAgentsRead,
		"GET /api/v1/assistant/conversations/{id}/swarm": ScopeAssistantAsk,
	})
}
