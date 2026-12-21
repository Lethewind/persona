package extwire

// The Agents' scopes an extension's token may call with agents.read (#17851), beyond the routes in extwire/scopes.go:
// the triage's switches, which say whether the hub triages a stopped turn and goes on by itself after a transient
// error or a usage limit (booleans and a number of minutes, nothing of a conversation). An extension that tells the
// user about an Agent's turn needs them to say "it will go on by itself" rather than "it stopped". Changing them (the
// PUT) stays with full credentials, as the push switches' PUTs do beside their GETs under notify.
// GET /api/v1/ws opens to the same scope a scoped device holds for it (httpauth.DeviceScope); an extension's socket is
// projected to its own manager's visible conversations and events (hub/extterminal/extsocket), never the owner's stream.
func init() {
	addRouteScopes(map[string]string{
		"GET /api/v1/agents/accounts/{source}/{accountId}/avatar": ScopeAgentsRead,
		"GET /api/v1/agents/triage":                               ScopeAgentsRead,
		"GET /api/v1/ws":                                          ScopeAgentsRead,
	})
}
