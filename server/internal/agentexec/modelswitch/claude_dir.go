package modelswitch

import (
	"path/filepath"
	"strings"
)

// ClaudeDirInput is everything ResolveClaudeConfigDir needs from the node
// kernel. The root gathers these through its probes, shell and start-dir state.
//
// LoginShell and Probe are lazy callbacks: the root must not run the login shell
// or the launcher probe until the decision actually reaches their branch, so
// session-scope, managed-with-env and plain-claude-with-start-dir launchers pay
// neither subprocess. A nil callback means that source could not be told.
type claudeDirInput struct {
	SessionScopeDir string
	SessionScopeOK  bool

	Home string

	Managed          bool
	ManagedConfigDir string
	ManagedConfigSet bool

	IsPlainClaude  bool
	ClaudeStartDir string

	LoginShell func() (string, bool)
	Probe      func() (ProbeView, bool)
}

// ClaudeDirInput is the exported alias of claudeDirInput.
type ClaudeDirInput = claudeDirInput

// ResolveClaudeConfigDir is the pure decision for the config directory a
// terminal launcher's Claude runs with. It preserves the node precedence:
// session scope, managed env, login shell, plain-claude start dir, probe env,
// unset marker, probe shell, then ~/.claude. The LoginShell and Probe callbacks
// fire only on the branches that need them.
func ResolveClaudeConfigDir(in ClaudeDirInput) (string, bool) {
	if in.SessionScopeOK {
		return in.SessionScopeDir, true
	}
	shell := func() (string, bool) {
		if in.LoginShell == nil {
			return "", false
		}
		d, ok := in.LoginShell()
		if !ok {
			return "", false
		}
		d = strings.TrimSpace(d)
		if d != "" {
			return AbsConfigDir(d, in.Home)
		}
		return filepath.Join(in.Home, ".claude"), true
	}
	if in.Managed {
		if in.ManagedConfigSet {
			return AbsConfigDir(in.ManagedConfigDir, in.Home)
		}
		return shell()
	}
	if in.IsPlainClaude {
		if in.ClaudeStartDir != "" {
			return AbsConfigDir(in.ClaudeStartDir, in.Home)
		}
		return shell()
	}
	if in.Probe == nil {
		return "", false
	}
	p, ok := in.Probe()
	if !ok {
		return "", false
	}
	if d, set := p.Env["CLAUDE_CONFIG_DIR"]; set {
		return AbsConfigDir(d, in.Home)
	}
	for _, k := range p.Unset {
		if k == "CLAUDE_CONFIG_DIR" {
			return filepath.Join(in.Home, ".claude"), true
		}
	}
	if d := p.Shell["CLAUDE_CONFIG_DIR"]; d != "" {
		return AbsConfigDir(d, in.Home)
	}
	return filepath.Join(in.Home, ".claude"), true
}
