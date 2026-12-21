package autonomy

import (
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/settings"
)

// Effective defaults: what a setting the owner never set means under the autonomous orchestration tier. They are read
// on every use and never written into the saved settings, so a value the owner set always wins, and switching back to
// guided or model_led restores the old default at once. Under guided and model_led each function returns exactly the
// default the caller passes in (or the setting's long-standing default), so those tiers do not change.
const (
	// AutonomousMaxReworkRounds is assistant.max_rework_rounds when unset (guided: the caller's default, 2).
	AutonomousMaxReworkRounds = 5
	// AutonomousRelayMaxHops is how far a cross-conversation relay may go from the owner's message (guided: 3). The
	// back-and-forth cap and per-pair, per-sender and once-per-message limits stay as they are.
	AutonomousRelayMaxHops = 5
	// AutonomousSnapshotBudget is the characters of context snapshot one message may carry (guided: 6000).
	AutonomousSnapshotBudget = 9000

	prEventsRouteToAgentKey = "assistant.pr_events_route_to_agent"

	// The stall policy and waiting kind under which a scheduled check's stall stays with the supervisor (the values of
	// schedule.StallPolicyKeepWaiting and db.WaitingKindExternal).
	stallPolicyKeepWaiting = "keep_waiting"
	waitingKindExternal    = "external"
)

// autonomousOn are the boolean settings that are off by default and on by default under autonomous. The three
// prompt-slimming switches are not here: autonomous turns them on whatever is saved (PromptSlimSetting).
var autonomousOn = map[string]bool{
	prEventsRouteToAgentKey: true,
}

func autonomous(policy string) bool { return settings.IsAutonomousOrchestration(policy) }

// BoolSetting is the effective value of the off-by-default boolean setting key: the saved value when the owner set
// one, else on under autonomous for assistant.pr_events_route_to_agent, else off.
func BoolSetting(policy, key string, saved *bool) bool {
	if saved != nil {
		return *saved
	}
	return autonomous(policy) && autonomousOn[key]
}

// PromptSlimSetting is the effective value of one of the off-by-default prompt-slimming switches
// (assistant.prompt_runtime_slim, assistant.prompt_context_dedup, assistant.prompt_worker_slim): on when the owner
// turned it on, and always on under autonomous, which turns them on together with it. The saved value is never
// rewritten by a tier change, so under guided each switch is exactly what is saved.
func PromptSlimSetting(policy string, saved *bool) bool {
	return (saved != nil && *saved) || autonomous(policy)
}

// ScheduleConclusionRelaySetting is the effective value of assistant.schedule_conclusion_relay (#30415), off by default:
// on when the owner turned it on, and always on under autonomous, in PromptSlimSetting's form.
func ScheduleConclusionRelaySetting(policy string, saved *bool) bool {
	return PromptSlimSetting(policy, saved)
}

// ScheduleLauncherFallbackSetting is the effective value of assistant.schedule_launcher_fallback (#30414), off by
// default: on when the owner turned it on, and always on under autonomous, in PromptSlimSetting's form.
func ScheduleLauncherFallbackSetting(policy string, saved *bool) bool {
	return PromptSlimSetting(policy, saved)
}

// PromptDirectSetting is the effective value of assistant.prompt_direct, the direct prompt profile of the main
// conversation: only under autonomous, and there on unless the owner stored false (the saved value wins, as for the
// autonomous defaults above). Under guided it is off whatever is stored, so guided stays byte for byte the standard
// profile.
func PromptDirectSetting(policy string, saved *bool) bool {
	return autonomous(policy) && (saved == nil || *saved)
}

// PromptDirectStatus is what persona_settings' get says about assistant.prompt_direct, in PromptSlimStatus' form, e.g.
// "false (effective: false, source: orchestration_policy=guided, stored: true)".
func PromptDirectStatus(policy string, saved *bool) string {
	stored, source := "unset", "orchestration_policy="+settings.OrchestrationAutonomous
	if saved != nil {
		stored = strconv.FormatBool(*saved)
	}
	switch {
	case !autonomous(policy):
		source = "orchestration_policy=" + settings.OrchestrationGuided
	case saved != nil:
		source = "setting"
	}
	on := strconv.FormatBool(PromptDirectSetting(policy, saved))
	return on + " (effective: " + on + ", source: " + source + ", stored: " + stored + ")"
}

// PromptSlimStatus is what persona_settings' get says about a prompt-slimming switch: the effective value first (as
// before), then the effective value, where it comes from and what is saved, e.g.
// "true (effective: true, source: orchestration_policy=autonomous, stored: false)".
func PromptSlimStatus(policy string, saved *bool) string {
	stored, source := "unset", "default"
	if saved != nil {
		stored, source = strconv.FormatBool(*saved), "setting"
	}
	if autonomous(policy) {
		source = "orchestration_policy=" + settings.OrchestrationAutonomous
		if saved != nil && *saved {
			source = "setting+" + source
		}
	}
	on := strconv.FormatBool(PromptSlimSetting(policy, saved))
	return on + " (effective: " + on + ", source: " + source + ", stored: " + stored + ")"
}

// ReworkRounds is assistant.max_rework_rounds before the caller's range check: the saved value when set, else
// AutonomousMaxReworkRounds under autonomous, else 0, which the caller reads as its own default.
func ReworkRounds(policy string, saved *int) int {
	switch {
	case saved != nil:
		return *saved
	case autonomous(policy):
		return AutonomousMaxReworkRounds
	}
	return 0
}

// RelayMaxHops is the relay hop limit: AutonomousRelayMaxHops under autonomous, else base.
func RelayMaxHops(policy string, base int) int {
	if autonomous(policy) {
		return max(base, AutonomousRelayMaxHops)
	}
	return base
}

// SnapshotBudget is the context snapshot budget: AutonomousSnapshotBudget under autonomous, else base.
func SnapshotBudget(policy string, base int) int {
	if autonomous(policy) {
		return max(base, AutonomousSnapshotBudget)
	}
	return base
}

// LimitFallbacksAuto reports whether assistant.limit_fallbacks takes its autonomous default, the machine's other
// launchers (the shared fallback.LimitFallbackOrder rule in models/fallback): only under autonomous, only while the
// owner has neither named launchers nor turned the setting off by saving an empty list (off).
func LimitFallbacksAuto(policy string, off bool, saved []string) bool {
	if off || !autonomous(policy) {
		return false
	}
	for _, name := range saved {
		if strings.TrimSpace(name) != "" {
			return false
		}
	}
	return true
}

// LimitFallbacksOn reports whether a conversation a usage limit stopped may go on with another launcher: the owner
// named some in assistant.limit_fallbacks, or LimitFallbacksAuto.
func LimitFallbacksOn(policy string, off bool, saved []string) bool {
	return LimitFallbacksAuto(policy, off, saved) || slices.ContainsFunc(saved, func(n string) bool { return strings.TrimSpace(n) != "" })
}

// StallStaysWithSupervisor reports whether a scheduled check's long no-progress streak stays with the supervisor
// instead of asking the owner: under autonomous, for a keep_waiting schedule whose to-do waits on something external
// (no owner decision or action is pending). The supervisor is still signalled and decides; a to-do waiting on the
// owner, or with no keep_waiting policy, asks the owner as before.
func StallStaysWithSupervisor(policy, stallPolicy, waiting string) bool {
	return autonomous(policy) && stallPolicy == stallPolicyKeepWaiting && waiting == waitingKindExternal
}
