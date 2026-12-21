package node

import (
	"context"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/claude"
)

// A headless `claude -p` probe answers with first-run setup unfinished, but an interactive start stops on those
// screens; the health check reads hasCompletedOnboarding first and fails with the cause.

// claudeOnboardingNotReadyMsg is the check's error when the first-run setup is unfinished: it says what is wrong and
// what the person must do, since the probe command itself would still pass.
const claudeOnboardingNotReadyMsg = "Claude Code 还没完成首次引导（hasCompletedOnboarding 未置为 true）：请在这台机器的终端里运行一次 claude，" +
	"过完主题选择和登录等引导页面；在那之前探针能回答，但交互启动会卡在引导页"

// onboardingShellEnvTimeout bounds the login-shell question asked only when the default config file is absent.
const onboardingShellEnvTimeout = 5 * time.Second

// claudeOnboardingReady reports whether first-run setup is finished; known=false means the state cannot be judged and
// the caller runs the real probe instead of failing on a guess.
func (n *Node) claudeOnboardingReady(ctx context.Context) (ready, known bool) {
	path := n.claudeOnboardingConfig(ctx)
	return claude.OnboardingReady(path, n.claudeConfigDirs())
}

// claudeOnboardingConfig locates the global config as the running claude sees it; when the default file is absent the
// login shell is asked for a CLAUDE_CONFIG_DIR the daemon's environment may lack.
func (n *Node) claudeOnboardingConfig(ctx context.Context) string {
	path := claudeGlobalConfig(os.Environ())
	if _, err := os.Stat(path); err == nil {
		return path
	}
	if dir := shellClaudeConfigDir(ctx); dir != "" {
		// envValue reads the first match, so drop an empty CLAUDE_CONFIG_DIR the process already carries before
		// appending the shell's value.
		env := append(withoutEnv(os.Environ(), []string{"CLAUDE_CONFIG_DIR"}), "CLAUDE_CONFIG_DIR="+dir)
		return claudeGlobalConfig(env)
	}
	return path
}

// shellClaudeConfigDir reads CLAUDE_CONFIG_DIR from the interactive login shell. It is a variable so tests stay
// shell-free.
var shellClaudeConfigDir = func(ctx context.Context) string {
	pctx, cancel := context.WithTimeout(ctx, onboardingShellEnvTimeout)
	defer cancel()
	out, err := loginShell(pctx, localEnvironmentRead("CLAUDE_CONFIG_DIR", "")).Output()
	if err != nil {
		return ""
	}
	return claude.LastShellLine(string(out))
}

// onboardingBlockHint turns the interactive start's generic readiness timeout into the unfinished-setup error.
func (n *Node) onboardingBlockHint(ctx context.Context) string {
	ready, known := n.claudeOnboardingReady(ctx)
	return claude.OnboardingBlockHint(ready, known)
}
