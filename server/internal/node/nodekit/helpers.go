package nodekit

import (
	"context"
	"errors"
	"os/exec"
	"runtime"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

// OK converts err into the standard node {"ok": true} map reply.
func OK(err error) (any, error) {
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

// CodexUnavailableSessionInfo builds the session.info map for a Codex app-server session without a local transcript.
func CodexUnavailableSessionInfo(id, thread, model, effort string, stopCause proto.StopCause) map[string]any {
	return map[string]any{
		"session_id": id, "source_kind": "codex_app_server", "source_thread_id": thread,
		"transcript_path": "", "cwd": "", "model": model, "launcher": "", "git_branch": "",
		"version": "", "permission_mode": "", "effort": effort, "context_tokens": 0,
		"output_tokens": 0, "compactions": 0, "turns": 0, "history_unavailable": true,
		"stop_cause": stopCause,
	}
}

// SessionInfoMap builds the standard session.info map reply from resolved transcript and session metadata.
func SessionInfoMap(
	id, path, cwd, model, launcher, gitBranch, version, mode, effort string,
	contextTokens, outputTokens, compactions, turns int,
	startedAt, lastActivity time.Time,
	stopCause proto.StopCause,
	taskID, workspaceID, workspaceLabel string,
) map[string]any {
	return map[string]any{
		"session_id": id, "transcript_path": path, "cwd": cwd, "model": model, "launcher": launcher,
		"git_branch": gitBranch, "version": version, "permission_mode": mode, "effort": effort,
		"context_tokens": contextTokens, "output_tokens": outputTokens, "compactions": compactions,
		"turns": turns, "started_at": startedAt, "last_activity": lastActivity,
		"stop_cause": stopCause,
		"task_id":    taskID, "task_workspace_id": workspaceID, "workspace_label": workspaceLabel,
	}
}

// ClaudeProbe runs the local Claude version command with a bounded 10s timeout.
func ClaudeProbe(ctx context.Context, run func(context.Context) ([]byte, error), parse func([]byte, error, bool) (string, bool)) (string, bool) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := run(ctx)
	return parse(out, err, ctx.Err() != nil)
}

// ManagedUser returns the launcher name a node RPC method runs or probes that may need managed provider secrets.
func ManagedUser(method, launcher, name string) string {
	switch method {
	case "session.start", devicewire.MethodStartWorkSession, "assistant.send", "assistant.warm", "session.send", proto.MethodSessionSendUnseen:
		return launcher
	case "session.start.options", "launchers.check", "claude.auth_status", "launchers.models", "launchers.http", "launchers.probe", "launchers.model.check":
		return name
	}
	return ""
}

// NonNilItems guarantees a non-nil JSON slice for wire replies.
func NonNilItems(items []proto.Item) []proto.Item {
	if items == nil {
		return []proto.Item{}
	}
	return items
}

// InteractiveShell selects the local launcher shell across platforms.
func InteractiveShell(windowsFn func() (string, error), loginFn func() string) (string, error) {
	if runtime.GOOS == "windows" {
		return windowsFn()
	}
	if sh := loginFn(); sh != "" {
		return sh, nil
	}
	return "", errors.New("no supported login shell is available")
}

// LoginShellCmd builds an exec.Cmd running script in the platform login shell.
func LoginShellCmd(ctx context.Context, script string, windowsFn func() (string, error), psScript func(string) string, loginFn func() string, flagFn func(string) string) *exec.Cmd {
	if runtime.GOOS == "windows" {
		shell, err := windowsFn()
		cmd := exec.CommandContext(ctx, shell, "-NoLogo", "-NonInteractive", "-Command", psScript(script))
		if err != nil {
			cmd.Err = err
		}
		return cmd
	}
	shell := loginFn()
	cmd := exec.CommandContext(ctx, shell, flagFn(shell), script)
	cmd.Stdin = nil
	return cmd
}
