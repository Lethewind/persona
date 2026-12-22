package modelswitch

import "github.com/nwverse/persona/server/internal/proto"

// The node root serializes providerEnv for a Claude launcher in two places: managedEnv returns envList(providerEnv)
// for the process, and managedSettingsEnv returns unpinnedOutput(pinnedEnv(providerEnv)) for settings JSON. The moved
// rule suites use these two test-side projections so their assertions about the launch list and the settings map keep
// their original shape without importing the node root. They apply only to Claude launchers; Codex and agy have their
// own node-side environment assembly and their tests stay there.
func claudeEnvList(l proto.ManagedLauncher) []string {
	return envList(providerEnv(l, "", "", false))
}

func claudeSettingsEnv(l proto.ManagedLauncher) map[string]string {
	return unpinnedOutput(pinnedEnv(providerEnv(l, "", "", false)))
}
