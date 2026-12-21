package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/agentexec/claude"
	"github.com/nwverse/persona/server/internal/proto"
)

// claudeStartAuthOf asks whether a start's launcher/profile is signed in; tests replace it because the probe depends
// on the machine's installed and signed-in Claude Code (#23212).
var claudeStartAuthOf = (*Node).claudeAuthStatusWith

// claudeStartSignInRefusal enforces the pre-start signed-in gate for terminal Claude launches. Only an authoritative
// not-logged-in answer refuses; probe errors, old CLI versions, unreadable output and timeouts fail open so an auth
// probe problem cannot block a start the terminal readiness path can still handle. It runs before a tab is opened.
func (n *Node) claudeStartSignInRefusal(
	ctx context.Context,
	launcher string,
	execution modelExecution,
) error {
	opts := claudeAuthOpts{}
	if execution.ConfigDir != "" {
		opts.configDir = execution.ConfigDir
	}
	status, err := claudeStartAuthOf(n, ctx, launcher, opts)
	if err != nil || status.State != proto.ClaudeNotLoggedIn {
		return nil
	}

	message := claude.NotSignedInMessage(launcher)
	data := map[string]any{"launcher": launcher, "retryable": false}
	if execution.ConfigDir != "" {
		data["config_dir"] = execution.ConfigDir
	}
	if execution.launcherGuessed {
		// Plain claude was only a guess (resumeLauncher): name the other launchers that could be right (#30251).
		names := n.claudeLauncherNames()
		message = guessedLauncherSignInMessage(launcher, names)
		data["launcher_guessed"], data["launchers"] = true, names
	}
	return refusal(proto.CodeClaudeNotLoggedIn, message, data)
}

var guessedLauncherSignInMessage = claude.GuessedLauncherSignInMessage
