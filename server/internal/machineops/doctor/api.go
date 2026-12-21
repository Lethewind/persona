package doctor

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/claudeplugin"
	"github.com/nwverse/persona/server/internal/extension/sandbox"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// DoctorDialTimeout bounds every local socket probe the doctor makes.
const DoctorDialTimeout = 3 * time.Second

// Exported thin entry points for the node-root delegate shell and its retained
// white-box tests. They are the same pure rules Run uses; the root injects its
// machine ports for the checks that need the node kernel.

// Shorten cuts s to at most n runes, with … when it cut.
func Shorten(s string, n int) string { return shorten(s, n) }

// ShellFirstWord is the first program word of a shell command line.
func ShellFirstWord(cmd string) string { return shellFirstWord(cmd) }

// ConfigCommands returns the programs a settings/hooks JSON config runs.
func ConfigCommands(b []byte) []string { return configCommands(b) }

// CheckNodeSocketIn renders the node.sock check in lang.
func CheckNodeSocketIn(ctx context.Context, path string, lang i18n.Lang) Check {
	return checkNodeSocketIn(ctx, path, lang)
}

// CheckRuntimeSocketIn renders the runtime.sock check in lang.
func CheckRuntimeSocketIn(ctx context.Context, path string, lang i18n.Lang) Check {
	return checkRuntimeSocketIn(ctx, path, lang)
}

// CheckClaudeVersionIn renders the claude-version check.
func CheckClaudeVersionIn(ctx context.Context, ask func(context.Context) (string, bool), lang i18n.Lang) Check {
	return checkClaudeVersionIn(ctx, ask, lang)
}

// CheckHerdrIn renders the herdr socket check.
func CheckHerdrIn(ctx context.Context, path string, lang i18n.Lang) Check {
	return checkHerdrIn(ctx, path, lang)
}

// CheckOrcaIn renders the orca check; ok is false when this machine has no Orca.
func CheckOrcaIn(ctx context.Context, orca func(context.Context) proto.Engine, lang i18n.Lang) (Check, bool) {
	return checkOrcaIn(ctx, orca, lang)
}

// CheckCommandPathsIn renders the command-paths check.
func CheckCommandPathsIn(dir string, lang i18n.Lang) Check {
	return checkCommandPathsIn(dir, lang)
}

// CheckCommandPaths is the default-language entry point.
func CheckCommandPaths(dir string) Check { return checkCommandPathsIn(dir, i18n.Default) }

// CheckGenerated renders the generated-file group checks.
func CheckGenerated(opts Options) []Check { return checkGenerated(opts) }

// CheckGlobalPermissionHooksIn renders the global permission-hooks check.
func CheckGlobalPermissionHooksIn(configDir, dataDir string, lang i18n.Lang, owner func(string, string) string) Check {
	return checkGlobalPermissionHooksIn(configDir, dataDir, lang, owner)
}

// CheckAgentSandbox renders the agent-sandbox check with explicit machine ports.
func CheckAgentSandbox(dir string, lang i18n.Lang, onOf func(string) (bool, string), probe func() sandbox.Support, readStatus func(string) map[string]SandboxStatus) Check {
	return checkAgentSandbox(dir, lang, onOf, probe, readStatus)
}

// CheckLegacyAgyLaunchAgents renders the legacy Antigravity LaunchAgent check.
func CheckLegacyAgyLaunchAgents(opts Options) (Check, bool) {
	return checkLegacyAgyLaunchAgents(opts)
}

// FixLegacyAgyLaunchAgents disables the listed legacy plists.
func FixLegacyAgyLaunchAgents(ctx context.Context, opts Options, items []string) bool {
	return fixLegacyAgyLaunchAgents(ctx, opts, items)
}

// CodexHooksFileIssues validates one Codex home's hooks.json.
func CodexHooksFileIssues(home string, lang i18n.Lang, installed *bool) []string {
	return codexHooksFileIssues(home, lang, installed)
}

// CheckClaudePlugin runs the plugin status/fix classification.
func CheckClaudePlugin(ctx context.Context, lang i18n.Lang, fix bool, do func(context.Context, claudeplugin.Op) (proto.ClaudePlugin, error)) (Check, bool, bool) {
	return CheckClaudePluginImpl(ctx, lang, fix, do)
}

// PackageName is the name in an extension package manifest.
func PackageName(dir string) string { return packageName(dir) }

// HasPackageDigest reports whether dir carries a valid .persona-digest record.
func HasPackageDigest(dir string) bool { return hasPackageDigest(dir) }
