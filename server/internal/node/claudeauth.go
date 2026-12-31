package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// claude.auth_status (docs/assistant/onboarding.md 4.3): whether Claude Code is signed in, as the launcher runs it, without a
// model request. The JSON parsing, key-source filtering, version comparison and profile-context decision live in
// node/agentexec/claude/runflow_w9b.go; this file keeps the launcher/exec/timeout drivers and the Node profile resolution.

// claudeAuthTimeout bounds one status run (an interactive zsh, then Claude Code reading its credentials, which may
// refresh a token). The test temporarily shrinks it.
var claudeAuthTimeout = 20 * time.Second

// claudeAuthOpts is what claude.auth_status asks for besides the launcher: with assistant context (purpose "assistant",
// conversation, or config_dir), the node checks the Claude profile that conversation or a new assistant conversation
// runs in, rather than the machine's default login (#14424).
type claudeAuthOpts struct {
	purpose      string
	conversation string
	configDir    string
}

func (o claudeAuthOpts) hasAssistantProfile() bool {
	return claude.HasAssistantProfile(o.purpose, o.conversation, o.configDir)
}

// claudeAuthStatus answers claude.auth_status for launcher name ("" is plain claude). Anything it cannot read is
// unknown with a reason, never an error: the readiness takes unknown as "not known", not as a problem.
func (n *Node) claudeAuthStatus(ctx context.Context, name string) (proto.ClaudeAuthStatus, error) {
	return n.claudeAuthStatusWith(ctx, name, claudeAuthOpts{})
}

// claudeAuthStatusWith answers claude.auth_status for launcher name with optional assistant profile selection.
// Without assistant options it checks launcherCommand(name) (the machine's default login or claude_start_dir);
// with them it checks the exact profile resolved for that assistant conversation or a new assistant conversation.
func (n *Node) claudeAuthStatusWith(ctx context.Context, name string, o claudeAuthOpts) (proto.ClaudeAuthStatus, error) {
	if name == "" {
		name = "claude"
	}
	if !o.hasAssistantProfile() {
		return n.claudeAuthStatusCommand(ctx, name, n.launcherCommand(name), false)
	}
	version, early, err := n.claudeAuthPreflight(ctx, name)
	if err != nil {
		return proto.ClaudeAuthStatus{}, err
	}
	if early != nil {
		return *early, nil
	}
	selected, itself, err := n.authProfile(ctx, name, o.conversation, o.configDir)
	if err != nil {
		return proto.ClaudeAuthStatus{}, err
	}
	dir := n.profiles().ConfigDir(name, selected)
	command := n.profiles().LauncherCommand(name, dir, scriptPath)
	if itself {
		command = nodeassistant.CommandInProfile("command claude", dir, scriptPath)
	}
	return n.claudeAuthStatusRun(ctx, name, command, version, true, n.profiles().ConfigPath(selected))
}

// claudeAuthStatusProfile checks the exact profile a new conversation selected, not the machine's default login.
func (n *Node) claudeAuthStatusProfile(ctx context.Context, name, selected string) (proto.ClaudeAuthStatus, error) {
	if name == "" {
		name = "claude"
	}
	return n.claudeAuthStatusCommand(ctx, name, n.profiles().LauncherCommand(name, n.profiles().ConfigDir(name, selected), scriptPath), true, n.profiles().ConfigPath(selected))
}

func (n *Node) claudeAuthPreflight(ctx context.Context, name string) (string, *proto.ClaudeAuthStatus, error) {
	if err := n.runnableLauncher(ctx, name, false); err != nil {
		return "", nil, err // a word that is no launcher here would run as a command
	}
	unknown := func(reason string) *proto.ClaudeAuthStatus {
		return &proto.ClaudeAuthStatus{State: proto.ClaudeAuthUnknown, Reason: reason}
	}
	if m, managed := n.managed.Launcher(name); managed {
		if m.AgentType() != "claude" {
			return "", unknown(proto.ClaudeAuthNotClaude), nil
		}
	} else if name != "claude" {
		if n.runtimes.launcherRuntime(name) != nil {
			return "", unknown(proto.ClaudeAuthNotClaude), nil
		}
		if d, _ := n.launcherProbeCached(ctx, name); d.Agent != "" && d.Agent != "claude" {
			return "", unknown(proto.ClaudeAuthNotClaude), nil // Codex, a compatible CLI: they have no `claude auth`
		}
	}
	// The login shell's claude, as the self-check reads it (cached). An older known CLI is not asked because it
	// would reject `claude auth`.
	version := n.claudeV.get(ctx)
	if version != "" && !claude.AuthVersionAtLeast(version, claude.AuthMinVersion) {
		st := unknown(proto.ClaudeAuthOld)
		st.Version = version
		return "", st, nil
	}
	return version, nil, nil
}

func (n *Node) claudeAuthStatusCommand(ctx context.Context, name, command string, assistant bool, configPath ...string) (proto.ClaudeAuthStatus, error) {
	if name == "" {
		name = "claude"
	}
	version, early, err := n.claudeAuthPreflight(ctx, name)
	if err != nil {
		return proto.ClaudeAuthStatus{}, err
	}
	if early != nil {
		return *early, nil
	}
	return n.claudeAuthStatusRun(ctx, name, command, version, assistant, configPath...)
}

func (n *Node) claudeAuthStatusRun(ctx context.Context, name, command, version string, assistant bool, configPath ...string) (proto.ClaudeAuthStatus, error) {
	dir, err := os.MkdirTemp("", "persona-auth-")
	if err != nil {
		return proto.ClaudeAuthStatus{}, err
	}
	defer os.RemoveAll(dir)
	ours := filepath.Join(dir, "auth-settings.json")
	if err := os.WriteFile(ours, []byte(`{"disableAllHooks":true}`), 0o600); err != nil {
		return proto.ClaudeAuthStatus{}, err
	}
	// --settings goes before the subcommand: a launcher appends its own arguments after "$@" no more than before it,
	// and `claude auth status` itself takes no --settings.
	cctx, cancel := context.WithTimeout(ctx, claudeAuthTimeout)
	defer cancel()
	line := claude.AuthStatusCommandLine(command, scriptSettingsFlag(n.claudeSettings(ctx, name, ours, dir, configPath...)), runtime.GOOS == "windows")
	cmd := loginShell(cctx, localDirectoryCommand(dir, line))
	if assistant {
		// Match assistant starts and assistant-turn checks: `personad launch` preserves the resolved
		// CLAUDE_CONFIG_DIR only when PERSONA_ASSISTANT=1 (launchEnvFor).
		cmd.Env = identity.Environment(os.Environ(), "PERSONA_ASSISTANT=1")
	}
	out, _ := oneShot(cmd).CombinedOutput() // not signed in exits 1, with the same JSON
	if cctx.Err() != nil {
		return claude.AuthTimeoutStatus(version), nil
	}
	st, ok := parseClaudeAuthStatus(string(out))
	if !ok {
		st = proto.ClaudeAuthStatus{State: proto.ClaudeAuthUnknown, Reason: proto.ClaudeAuthUnreadable}
	}
	st.Version = version
	return st, nil
}

// assistantNewProfileAuth refuses a new automatically selected private profile only when Claude Code explicitly says
// it is signed out. Explicit or launcher-owned profiles, managed providers and resumes keep their existing behavior.
// Unknown status (old Claude Code, an unreadable answer or a timeout) fails open; the turn retains its own error handling.
func (n *Node) assistantNewProfileAuth(ctx context.Context, launcher, asked, selected string) error {
	if asked != "" || n.sessionScope != nil {
		return nil
	}
	if _, managed := n.managed.Launcher(launcher); managed {
		return nil
	}
	own, err := n.profiles().Launcher(ctx, launcher)
	if err != nil {
		return err
	}
	if own != "" ||
		!nodeassistant.SameAssistantProfile(selected, n.profiles().ConfigDir(launcher, "")) {
		return nil
	}
	st, err := n.claudeAuthStatusProfile(ctx, launcher, selected)
	if err != nil || st.State != proto.ClaudeNotLoggedIn {
		return nil
	}
	dir := n.profiles().ConfigDir(launcher, selected)
	message := claude.ProfileNotSignedInMessage(shellQuote(dir), launcher)
	data, _ := json.Marshal(map[string]any{"delivered": "none", "retryable": false, "launcher": launcher})
	return &rpc.Error{Code: proto.TurnErrorNotLoggedIn, Message: message, Data: data}
}

// parseClaudeAuthStatus is the node symbol white-box tests call; the parser core lives in the sink.
func parseClaudeAuthStatus(out string) (proto.ClaudeAuthStatus, bool) {
	return claude.ParseAuthStatus(out)
}
