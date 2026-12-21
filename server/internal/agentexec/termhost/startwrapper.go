package termhost

import "strings"

// startWrapperMarkers are stable argv fragments that identify Persona's own agent launch chain. The typed line sources
// agent-start-*.sh; agentCommand encodes the environment as __PERSONA_*_START_* words and invokes persona-codex-start;
// the node binary runs `personad codex-start <start.json>`. A real launcher that exited back to herdr's interactive
// shell has none of these.
var startWrapperMarkers = []string{
	"persona-codex-start",
	"__PERSONA_CODEX_START_",
	"__PERSONA_CLAUDE_START_",
	"agent-start-",
	" codex-start ",
}

// OwnStartWrapperArgv reports whether a foreground argv is Persona's own agent
// start wrapper rather than an interactive shell the agent exited back to.
func OwnStartWrapperArgv(argv []string) bool {
	if len(argv) == 0 {
		return false
	}
	joined := strings.Join(argv, " ")
	for _, marker := range startWrapperMarkers {
		if strings.Contains(joined, marker) {
			return true
		}
	}
	return false
}
