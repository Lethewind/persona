package httpauth

import (
	"iter"
	"maps"
	"net/http"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// answerReads and answerWrites are all an answer-only device may do: what the watch app does and has done, no more. A
// GET is not harmless for being a GET (one reads any file of a computer, one runs a launcher), so none gets through for
// its method. Something new the watch needs goes here.
var (
	answerReads = lazyre.New(`^/api/v1/(machines|sessions|sessions/archived|interactions|inbox|saved-agent-searches|workspace-board|workspace-board/activity(?:/[1-9][0-9]*)?|workspaces|sessions/[^/]+/[^/]+/items|` +
		`assistant/health/intake|extensions/-/(widgets|shortcuts)|personas/nwverse/pet/[A-Za-z0-9_-][A-Za-z0-9._-]*\.(json|png))$`)
	// The watch draws extensions' widgets on its faces and runs their shortcuts (docs/extensions/extensions.md "System-level placements").
	// It also fetches the built-in Milk Frog's art for its row and face, and only that: pet/ of the nwverse package
	// (docs/apple/persona.md "The Milk Frog on the watch"), not another package or an uploaded look.
	// The watch can also tell Health (#14714), only on this exact POST path.
	answerWrites = lazyre.New(`^/api/v1/(interactions/[^/]+/(resolve|choose)|sessions/[^/]+/[^/]+/(messages|seen|interrupt)|` +
		`assistant/health/intake|assistant/health/tell|inbox/[^/]+/(done|reply|draft|suggestion)|extensions/[^/]+/-/(widget|shortcut)/[^/]+)$`)
	answerPuts = lazyre.New(`^/api/v1/devices/[^/]+/widgets$`)
)

func AnswerAllowed(method, path string) bool {
	if method == http.MethodGet || method == http.MethodHead {
		return answerReads.MatchString(path)
	}
	return method == http.MethodPost && answerWrites.MatchString(path) || method == http.MethodPut && answerPuts.MatchString(path)
}

func DeviceScope(pattern string) string {
	switch pattern {
	case assistantwire.A2ARPC, assistantwire.A2ACard:
		return assistantwire.ScopeA2A
	case "GET /api/v1/interactions/history", "POST /api/v1/interactions/{id}/reanswer":
		// Stored answers have no pending card to prove their visibility or kind here.
		return ""
	case "GET /api/v1/agents/triage":
		// An extension's agents.read reads the triage's switches (extwire/agents_scopes.go, #17851); a scoped device
		// follows chats and has no use for the owner's settings.
		return ""
	case "GET /api/v1/ws",
		"GET /api/v1/machines/{mid}/launchers",
		"GET /api/v1/machines/{mid}/launchers/{name}/models":
		return extwire.ScopeAgentsRead
	}
	return extwire.RouteScopes[pattern]
}

const (
	ReadOnlyScopeHealth = "health"
	ReadOnlyScopeUsage  = "usage"
)

// readOnlyRoutes is the default-deny exact Go 1.22 ServeMux pattern allowlist for roleReadOnly
// (GET / HEAD only, with GET /api/v1/ws restricted to GET).
var readOnlyRoutes = map[string]string{
	// A. Shell bootstrap
	"GET /api/v1/machines":   "",
	"GET /api/v1/managers":   "",
	"GET /api/v1/endpoints":  "",
	"GET /api/v1/navigation": "",
	"GET /api/v1/mutes":      "",
	"GET /api/v1/pins":       "",
	"GET /api/v1/fleet":      "",
	"GET /api/v1/ws":         "",

	// B. Core views — assistant
	"GET /api/v1/assistant":                         "",
	"GET /api/v1/assistant/capabilities":            "", // The legacy guest probe only.
	"GET /api/v1/assistant/availability":            "",
	"GET /api/v1/assistant/attention":               "",
	"GET /api/v1/assistant/conversations/{id}/feed": "",
	assistantwire.RouteConversationSwarm:            "",
	"GET /api/v1/assistant/directions/tree":         "",
	"GET /api/v1/assistant/directions/{id}":         "",
	assistantwire.RouteHandoffLatency:               "",
	"GET /api/v1/assistant/leaders":                 "",
	"GET /api/v1/assistant/north-star":              "",
	"GET /api/v1/assistant/tracks":                  "",
	"GET /api/v1/assistant/track-kinds":             "",

	// B. Core views — todos
	"GET /api/v1/todos":                "",
	"GET /api/v1/todos/{id}":           "",
	"GET /api/v1/todos/revision":       "",
	"GET /api/v1/todos/{id}/decisions": "",
	"GET /api/v1/todos/{id}/timeline":  "",

	assistantwire.RouteTaskList:          "",
	assistantwire.RouteTaskDetail:        "",
	assistantwire.RouteTaskRevision:      "",
	assistantwire.RouteTaskTimeline:      "",
	assistantwire.RouteTaskListDecisions: "",

	// B. Core views — inbox
	"GET /api/v1/inbox":         "",
	"GET /api/v1/inbox/folders": "",
	"GET /api/v1/inbox/{id}":    "",

	// B. Core views — sessions
	"GET /api/v1/sessions":                                       "",
	"GET /api/v1/sessions/{mid}/{sid}/info":                      "",
	"GET /api/v1/sessions/{mid}/{sid}/swarm":                     "",
	"GET /api/v1/sessions/{mid}/{sid}/items":                     "",
	"GET /api/v1/sessions/{mid}/{sid}/items/{iid}/full":          "",
	"GET /api/v1/sessions/{mid}/{sid}/items/{iid}/image":         "",
	"GET /api/v1/sessions/{mid}/{sid}/items/{iid}/visualization": "",

	// B. Core views — agents
	"GET /api/v1/agents": "",
	"GET /api/v1/agents/accounts/{source}/{accountId}/avatar": "",
	"GET /api/v1/agents/display-settings":                     "",
	"GET /api/v1/agents/sessions":                             "",
	"GET /api/v1/agents/sessions/{id}":                        "",
	"GET /api/v1/agents/sessions/{id}/avatar":                 "",
	"GET /api/v1/agents/sessions/{id}/messages":               "",
	"GET /api/v1/agents/triage":                               "",

	// B. Core views — interactions
	"GET /api/v1/interactions": "",

	// C. Opt-in health scope
	"GET /api/v1/assistant/health/intake":         ReadOnlyScopeHealth,
	"GET /api/v1/assistant/health/intake/changes": ReadOnlyScopeHealth,
	"GET /api/v1/assistant/health/items":          ReadOnlyScopeHealth,

	// C. Opt-in usage scope
	"GET /api/v1/usage":                  ReadOnlyScopeUsage,
	"GET /api/v1/usage/days":             ReadOnlyScopeUsage,
	"GET /api/v1/usage/hours":            ReadOnlyScopeUsage,
	"GET /api/v1/usage/windows":          ReadOnlyScopeUsage,
	"GET /api/v1/launchers/{name}/quota": ReadOnlyScopeUsage,
}

func ReadOnlyRoutes() iter.Seq2[string, string] {
	return maps.All(readOnlyRoutes)
}

func ReadOnlyAccess(mux *http.ServeMux, request *http.Request, scopes []string) (allowed bool, missing string) {
	if mux == nil {
		return false, ""
	}
	_, pattern := mux.Handler(request)
	if pattern == "GET /api/v1/ws" && request.Method != http.MethodGet {
		return false, ""
	}
	scope, listed := readOnlyRoutes[pattern]
	if !listed {
		return false, ""
	}
	if scope != "" && !slices.Contains(scopes, scope) {
		return false, scope
	}
	return true, ""
}
