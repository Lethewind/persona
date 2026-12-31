package assistant

import (
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
	"github.com/nwverse/persona/server/internal/proto"
)

// CodexWindowsTTL is how long a launcher's declared model windows are cached:
// a recovery chain asks once per model tried, and failed reads are cached just
// as long so a Codex without `debug models` is not re-invoked on every step.
const CodexWindowsTTL = 10 * time.Minute

var defaultCodexWindowCatalog = W122NewWindowCatalog()

// FallbackFit interprets the request size against the original model's window.
// Only Codex has a separate catalog. A failed lookup uses the transcript's
// window and stays cached just like a successful one.
func (a *Attempt) FallbackFit(home string, list proto.LauncherModels, tokens, recorded int, load func() ([]byte, error)) (assistantrecovery.Fit, error) {
	var windows map[string]int
	var err error
	if list.Agent == "codex" {
		windows, err = defaultCodexWindowCatalog.Windows(home+"\x00"+a.launcher, time.Now(), CodexWindowsTTL, load)
	}
	current, configured := a.Failed()
	need, prefer := FallbackFitValues(list, windows, tokens, recorded, configured, current)
	return assistantrecovery.NewFit(need, prefer, windows), err
}

// FallbackFitValues computes the conversation's required context window (need)
// and preferred fallback window (prefer) from the launcher model list, catalog
// windows, last request token count, transcript-recorded window, configured
// model, and failed current model.
func FallbackFitValues(list proto.LauncherModels, windows map[string]int, tokens, recorded int, configured, current string) (need, prefer int) {
	return W122WindowFitValues(windows, tokens, recorded, configured,
		assistantrecovery.ResolvedDefault(list, configured), current)
}

// CodexDebugModelsScript formats the shell script that runs a launcher's Codex
// CLI as `codex debug models` (a managed launcher appends the subcommand to its
// `personad launch` command words).
func CodexDebugModelsScript(script string, managed bool) string {
	if managed {
		script += " debug models"
	}
	return codexstart.CodexShell(script, "debug models")
}
