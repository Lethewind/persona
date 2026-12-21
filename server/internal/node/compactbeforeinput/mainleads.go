package compactbeforeinput

// MainLeadsOnly reports whether the opt-in assistant.idle_auto_compact_main_leads_only policy keeps the proactive
// idle backstop for one-off Assistant conversations. The switch limits idle compaction to the manager-attested
// main conversation and direction leads: an ordinary Assistant chat (assistant == true but not a main/lead
// session) skips the long-idle token backstop and goes through its normal idle release. Task Agents
// (assistant == false) never reach this decision, so their own agy_idle_auto_compact_* thresholds are unchanged.
//
// The warm/window trigger used before input and between turns is a separate path and is not governed by this
// decision (#24940); the caller keeps that trigger available regardless of the result.
func MainLeadsOnlyIdleBackstop(mainLeadsOnly, assistant, mainLead bool) bool {
	return mainLeadsOnly && assistant && !mainLead
}

// ReleaseCompactionSuppressed reports whether a Claude-style managed assistant process must skip its
// compact-before-idle-release step. With the switch on, only the manager-attested main conversation and direction
// leads (IsMain/IsLeader) keep that release compaction; a Task Agent (a persisted task id) keeps its existing
// behaviour; every other ordinary side conversation is released directly. With the switch off it is never suppressed.
func ReleaseCompactionSuppressed(mainLeadsOnly, isMain, isLeader, hasTask bool) bool {
	return mainLeadsOnly && !isMain && !isLeader && !hasTask
}

// IdleThreshold resolves the context threshold for the compact-before-release decision: the process's window-derived
// threshold first, then the node's 75%-of-window default, with a saved release token count taking precedence.
func IdleThreshold(windowThreshold, releaseTokens, defaultThreshold int) int {
	threshold := windowThreshold
	if threshold == 0 {
		threshold = defaultThreshold
	}
	if releaseTokens > 0 {
		threshold = releaseTokens
	}
	return threshold
}

// IdleCompactEligible is the pure agent/process gate for compacting a Claude process before idle release. The
// supervision round never qualifies (its next round starts from the first turn); a running or already-compacted
// process does not either.
func IdleCompactEligible(agent string, round, compacting, compacted bool, contextTokens, threshold int) bool {
	return agent == "claude" && !round && !compacting && !compacted && contextTokens >= threshold
}
