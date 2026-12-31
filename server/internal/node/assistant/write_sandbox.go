package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/writeboundary"
)

func (n Writes) writeSandboxPrefix(cfg proto.AssistantWriteBoundary, cwd string, engineRoots []string) ([]string, error) {
	if cfg.IsZero() || !cfg.OSSandbox {
		return nil, nil
	}
	if n.policy.Snapshot().Invalid() {
		return nil, errors.New("main conversation write policy is unavailable")
	}
	return writeboundary.BuildSandboxPrefix(n.bin, n.home, filepath.Join(cwd, ".persona-runtime-tmp"), n.Roots(cfg, cwd), engineRoots)
}

func (n Writes) AgyReadonlySandbox(ch *panebind.ChannelSpec, dirs func() []string) ([]string, error) {
	if n.policy == nil {
		return nil, errors.New("read-only sandbox requires node context")
	}
	var env map[string]string
	if ch != nil {
		env = ch.Env
	}
	return writeboundary.AgyReadonlySandboxPrefix(n.bin, n.dir, n.home, dirs(), writeboundary.AgyChannelExtraDirs(env))
}

const ClaudeWriteMatcher = "^(Edit|Write|MultiEdit|NotebookEdit|edit_file|write_file|PowerShell)$"

// ClaudeHook adds a mandatory pre-tool hook after the launcher's own hooks.
// Settings which could disable that hook make the launch fail closed.
func (n Writes) ClaudeHook(settings map[string]any, merge func(map[string]any, map[string]any) map[string]any) ([]byte, error) {
	if settings["disableAllHooks"] == true || settings["allowManagedHooksOnly"] == true {
		return nil, errors.New("main conversation settings prevent the write boundary hook from running")
	}
	command := "PERSONA_HOME=" + osproc.ShellQuote(n.dir) + " " + osproc.ShellQuote(n.bin) + " hook"
	entry := map[string]any{"matcher": ClaudeWriteMatcher, "hooks": []any{secgate.ClaudeNodeHook(runtime.GOOS, n.bin, n.dir, command, nodeclient.HomeFlag, 86400)}}

	return json.MarshalIndent(merge(settings, map[string]any{"hooks": map[string]any{"PreToolUse": []any{entry}}}), "", "  ")
}

func (n Writes) ConfineClaude(cfg proto.AssistantWriteBoundary, cwd string, cmd *exec.Cmd, defaultDir string) (*exec.Cmd, error) {
	if !cfg.OSSandbox {
		return cmd, nil
	}
	prefix, err := n.writeSandboxPrefix(cfg, cwd, writeboundary.ClaudeSandboxRoots(cmp.Or(codexstart.EnvValue(cmd.Env, "CLAUDE_CONFIG_DIR"), defaultDir), localext.MemoryKey(cwd)))
	if err != nil {
		return nil, err
	}
	return writeboundary.WrapSandboxCmd(prefix, cmd), nil
}

func (n Writes) ConfineCodex(config proto.AssistantWriteBoundary, cwd string, cmd *exec.Cmd, defaultHome string) (*exec.Cmd, error) {
	if !config.OSSandbox {
		return cmd, nil
	}
	home := cmp.Or(codexstart.EnvValue(cmd.Env, "CODEX_HOME"), defaultHome)
	if home != "" {
		cmd.Env = append(modelswitch.WithoutEnv(cmd.Env, []string{"CODEX_SQLITE_HOME"}), "CODEX_SQLITE_HOME="+filepath.Join(home, "sqlite"))
	}
	prefix, err := n.writeSandboxPrefix(config, cwd, writeboundary.CodexSandboxRoots(home))
	if err != nil {
		return nil, err
	}
	return writeboundary.WrapSandboxCmd(prefix, cmd), nil
}

func (n Writes) CodexRoots(ctx context.Context, isMain bool, cwd string, launched proto.AssistantWriteBoundary) ([]string, error) {
	if !isMain {
		return nil, nil
	}
	snapshot := n.snapshot(ctx)
	cfg, _, known := snapshot.Boundary()
	fromLaunch := !known && launched.OSSandbox && !cfg.OSSandbox // not verified: the sandbox it was started with stays
	if fromLaunch {
		cfg = launched
	}
	if cfg.IsZero() || !cfg.OSSandbox {
		return nil, nil
	}
	if !fromLaunch && snapshot.Invalid() {
		return nil, errors.New("main conversation write policy is unavailable")
	}
	return writeboundary.ValidateCodexBoundaryRoots(n.home, cwd, n.Roots(cfg, cwd), func(name string) error {
		return Refusal("codex_writable_symlink", i18n.T(i18n.From(ctx), "rpc-errors.codex_writable_symlink", i18n.Args{"name": name}), "")
	})
}
