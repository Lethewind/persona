package assist

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/i18n"
)

// AgentStartMaxAttempts bounds starts whose result was unknown: the first try plus two retries.
const AgentStartMaxAttempts = 3

// agentStartBackoff is the wait before the second and third starts, indexed by attempts already made minus one. The
// waits are covered by the hub's inbox rounds, which start queued agents on every round.
var agentStartBackoff = []time.Duration{time.Minute, 5 * time.Minute}

// NextAgentStart is when a start that answered without a conversation is tried again, or why it is not. A definite
// refusal fails at once; one whose result is unknown is tried again until its attempts are used up. The caller supplies
// its own no-machine/no-device/launcher refusals so this package does not depend on the root's device errors or models.
func NextAgentStart(lang i18n.Lang, err error, attempts int, now time.Time, launcherIncompatible, noMachine, noDevice error) (retryAt *time.Time, reason string) {
	retryAt, key := inboxreconcile.StartFailureDecision(err, attempts, AgentStartMaxAttempts,
		agentStartBackoff, now, true, launcherIncompatible, noMachine, noDevice)
	if retryAt == nil {
		reason = i18n.T(lang, key)
	}
	return retryAt, reason
}
