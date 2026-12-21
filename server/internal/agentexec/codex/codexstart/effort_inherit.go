package codexstart

import (
	"bytes"
	"context"
	"github.com/nwverse/persona/server/internal/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/shellcmd"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// EffortPorts are the node-owned boundaries the inherited-effort check needs:
// the codex home/config path, the top-level TOML read, the project-config
// walk and the pane shell resolution of the unshadowed CLI.
type EffortPorts = effortPorts

type effortPorts struct {
	// ConfigPath returns this node's Codex config.toml path.
	ConfigPath func() string
	// ConfigEffort reads the top-level model_reasoning_effort from config.toml.
	ConfigEffort func(text string) (string, bool)
	// NoProjectEffort reports whether dir's project configs name no effort/profile.
	NoProjectEffort func(dir string) bool
	// CodexHome returns the node's Codex home.
	CodexHome func() string
	// ResolveCLI resolves the native executable and home under the same rc
	// files as codex-start. It returns empty values when uncertain.
	ResolveCLI func(ctx context.Context, words, pane, assignments []string, cwd string) (exe, home string)
	// SameDir reports whether two paths name the same directory.
	SameDir func(a, b string) bool
}

// EffortInherited reports whether the Codex that argv starts in cwd already
// runs at effort without the flag. True only when sure:
//   - argv runs codex itself (not a managed launcher), changes no home/shell
//     settings and would join the shared app-server;
//   - the resolved CLI is the real Codex CLI in this node's home;
//   - the node home config sets the effort at top level with no profile/markers;
//   - no project config for cwd (or its resolved path) names an effort/profile.
func EffortInherited(ctx context.Context, argv, pane []string, cwd, effort string, p EffortPorts) bool {
	words := argv
	for len(words) > 0 && shellcmd.AssignRe.MatchString(words[0]) {
		key, _, _ := strings.Cut(words[0], "=")
		switch key {
		case "CODEX_HOME", "HOME", "ZDOTDIR", "SHELL", "PATH", "PWD":
			// These can change which config, executable or shell startup files the pane reads.
			return false
		}
		words = words[1:]
	}
	if len(words) == 0 || filepath.Base(words[0]) != "codex" || OnRemote(words) || OwnProcess(words) != "" {
		return false
	}
	b, err := os.ReadFile(p.ConfigPath())
	if err != nil || codexdiscovery.ProfileKey.Match(b) || bytes.Contains(b, []byte("project_root_markers")) {
		return false
	}
	if v, ok := p.ConfigEffort(string(b)); !ok || v != effort {
		return false
	}
	dirs := []string{cwd}
	if resolved, err := filepath.EvalSymlinks(cwd); err == nil && resolved != cwd {
		dirs = append(dirs, resolved) // Codex walks up from the shell-resolved directory
	}
	for _, dir := range dirs {
		if !p.NoProjectEffort(dir) {
			return false
		}
	}
	if runtime.GOOS == "windows" {
		return true
	}
	exe, home := p.ResolveCLI(ctx, words, pane, argv[:len(argv)-len(words)], cwd)
	return exe != "" && p.SameDir(home, p.CodexHome())
}

// CLIResolvePorts are the process boundaries the unshadowed-CLI resolution
// needs. The node binds the real exec/lookpath and its platform wrappers.
type CLIResolvePorts = cliResolvePorts

type cliResolvePorts struct {
	LookPath       func(string) (string, error)
	StartProgram   func(path string, hasPrompt bool, env []string) (string, []string, error)
	IsCLI          func(path string) bool
	ShellProgram   func() string
	ShellFlag      func(shell string) string
	Command        func(ctx context.Context, name string, arg ...string) *exec.Cmd
	KillGroup      func(cmd *exec.Cmd)
	CodexHome      func() string
	Marker         string
	ResolveTimeout time.Duration
}

// ResolveCLI resolves the native executable, home and config override under the
// same rc files as codex-start. Opaque wrappers can change provider, home or
// permissions before invoking the CLI.
func ResolveCLI(ctx context.Context, words, pane, assignments []string, cwd string, p CLIResolvePorts) (string, string, string) {
	exe := words[0]
	home := firstNonEmpty(os.Getenv("CODEX_HOME"), p.CodexHome())
	configDir := os.Getenv("CODEX_CONFIG_DIR")
	if runtime.GOOS == "windows" {
		path, err := p.LookPath(exe)
		if err != nil {
			return "", "", ""
		}
		path, _, err = p.StartProgram(path, true, nil)
		if err != nil || !strings.EqualFold(filepath.Ext(path), ".exe") {
			return "", "", ""
		}
		return path, home, configDir
	}
	if exe == "codex" {
		timeout := p.ResolveTimeout
		if timeout == 0 {
			timeout = 2 * time.Second
		}
		rctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		shell := p.ShellProgram()
		cmd := p.Command(rctx, shell, p.ShellFlag(shell), `
if [ -n "${ZSH_VERSION-}" ]; then
  (( $+functions[codex] )) && exit 0
  p=$(whence -p codex) || exit 0
elif [ -n "${BASH_VERSION-}" ]; then
  builtin declare -F codex >/dev/null && exit 0
  p=$(type -P codex) || exit 0
else
  exit 0
fi
printf '\001persona-codex-unshadowed\001%s\001%s\001%s\001' "$p" "${CODEX_HOME:-$HOME/.codex}" "${CODEX_CONFIG_DIR-}"
`)
		cmd.Dir = cwd
		cmd.Env = append(append(cmd.Environ(), pane...), assignments...)
		cmd.Env = append(cmd.Env, p.Marker)
		p.KillGroup(cmd)
		out, err := cmd.Output()
		_, found, ok := bytes.Cut(out, []byte("\x01persona-codex-unshadowed\x01"))
		if err != nil || !ok {
			return "", "", ""
		}
		path, rest, ok := bytes.Cut(found, []byte("\x01"))
		if !ok {
			return "", "", ""
		}
		homeBytes, rest, ok := bytes.Cut(rest, []byte("\x01"))
		if !ok {
			return "", "", ""
		}
		configBytes, _, ok := bytes.Cut(rest, []byte("\x01"))
		if !ok {
			return "", "", ""
		}
		exe, home, configDir = string(path), string(homeBytes), string(configBytes)
	}
	if !filepath.IsAbs(exe) {
		exe = filepath.Join(cwd, exe)
	}
	if !p.IsCLI(exe) {
		return "", "", ""
	}
	return exe, home, configDir
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
