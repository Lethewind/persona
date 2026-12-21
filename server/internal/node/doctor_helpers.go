package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/machineops/doctor"
	"github.com/nwverse/persona/server/internal/proto"
)

// The node root keeps the historical unexported spelling of a few diagnostic
// constants and pure helpers for its retained white-box tests and neighboring
// files. The implementations live in machineops/doctor.

const doctorDialTimeout = doctor.DoctorDialTimeout

func shorten(s string, n int) string { return doctor.Shorten(s, n) }

func shellFirstWord(cmd string) string { return doctor.ShellFirstWord(cmd) }

func configCommands(b []byte) []string { return doctor.ConfigCommands(b) }

func checkNodeSocketIn(ctx context.Context, path string, lang i18n.Lang) DoctorCheck {
	return doctor.CheckNodeSocketIn(ctx, path, lang)
}

func checkRuntimeSocketIn(ctx context.Context, path string, lang i18n.Lang) DoctorCheck {
	return doctor.CheckRuntimeSocketIn(ctx, path, lang)
}

// checkGenerated is the white-box entry point retained for node tests.
func checkGenerated(opts DoctorOptions) []DoctorCheck {
	ensureDoctorPorts(&opts)
	return doctor.CheckGenerated(opts)
}

// checkCommandPaths is the legacy default-language entry point.
func checkCommandPaths(dir string) DoctorCheck {
	return doctor.CheckCommandPathsIn(dir, i18n.Default)
}

// checkAgentSandbox is the legacy default-language entry point with the root
// machine ports.
func checkAgentSandbox(dir string) DoctorCheck {
	return doctor.CheckAgentSandbox(dir, i18n.Default, agentSandboxOn, agentSandboxProbe, sandboxStatusPort)
}

// legacyAgyLaunchAgentCheck is the stable check name retained for node tests.
const legacyAgyLaunchAgentCheck = doctor.LegacyAgyLaunchAgentCheck

func checkLegacyAgyLaunchAgents(opts DoctorOptions) (DoctorCheck, bool) {
	return doctor.CheckLegacyAgyLaunchAgents(opts)
}

func fixLegacyAgyLaunchAgents(ctx context.Context, opts DoctorOptions, items []string) bool {
	return doctor.FixLegacyAgyLaunchAgents(ctx, opts, items)
}

// checkGlobalPermissionHooks is the default-language white-box entry point.
func checkGlobalPermissionHooks(configDir, dataDir string) DoctorCheck {
	return doctor.CheckGlobalPermissionHooksIn(configDir, dataDir, i18n.Default, extensionHookOwner)
}

func checkGlobalPermissionHooksIn(configDir, dataDir string, lang i18n.Lang) DoctorCheck {
	return doctor.CheckGlobalPermissionHooksIn(configDir, dataDir, lang, extensionHookOwner)
}

func checkAgentSandboxIn(dir string, lang i18n.Lang) DoctorCheck {
	return doctor.CheckAgentSandbox(dir, lang, agentSandboxOn, agentSandboxProbe, sandboxStatusPort)
}

// sandboxStatusPort adapts the root's richer persisted record to the doctor shape.
func sandboxStatusPort(dir string) map[string]doctor.SandboxStatus {
	root := readAgentSandboxStatus(dir)
	out := make(map[string]doctor.SandboxStatus, len(root))
	for k, v := range root {
		out[k] = doctor.SandboxStatus{At: v.At, AgentStatus: v.AgentStatus}
	}
	return out
}

func agentSandboxLimitsIn(goos string, lang i18n.Lang) string {
	return doctor.SandboxLimitsIn(goos, lang)
}
func agentSandboxWord(lang i18n.Lang, state string) string { return doctor.SandboxWord(lang, state) }

func checkOrcaIn(ctx context.Context, orca func(context.Context) proto.Engine, lang i18n.Lang) (DoctorCheck, bool) {
	return doctor.CheckOrcaIn(ctx, orca, lang)
}

// checkClaudeVersion is the default-language entry point.
func checkClaudeVersion(ctx context.Context, ask func(context.Context) (string, bool)) DoctorCheck {
	return doctor.CheckClaudeVersionIn(ctx, ask, i18n.Default)
}

func checkClaudeVersionIn(ctx context.Context, ask func(context.Context) (string, bool), lang i18n.Lang) DoctorCheck {
	return doctor.CheckClaudeVersionIn(ctx, ask, lang)
}

func checkHerdr(ctx context.Context, path string) DoctorCheck {
	return doctor.CheckHerdrIn(ctx, path, i18n.Default)
}

func checkHerdrIn(ctx context.Context, path string, lang i18n.Lang) DoctorCheck {
	return doctor.CheckHerdrIn(ctx, path, lang)
}

func checkNodeSocket(ctx context.Context, path string) DoctorCheck {
	return doctor.CheckNodeSocketIn(ctx, path, i18n.Default)
}

func checkRuntimeSocket(ctx context.Context, path string) DoctorCheck {
	return doctor.CheckRuntimeSocketIn(ctx, path, i18n.Default)
}

func checkCommandPathsIn(dir string, lang i18n.Lang) DoctorCheck {
	return doctor.CheckCommandPathsIn(dir, lang)
}
