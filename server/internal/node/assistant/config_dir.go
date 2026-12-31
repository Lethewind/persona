package assistant

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/node/machineops"
	mprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/proto"
)

// EntrypointReader reads the first entrypoint marker from a transcript reader.
type EntrypointReader func(r io.Reader, reach int64) string

// StartedOnAgentSDK reports whether the first entrypoint on the transcript at
// path is the Agent SDK's.
func StartedOnAgentSDK(path string, readEntrypoint EntrypointReader, reach int64) bool {
	if path == "" {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	return readEntrypoint(f, reach) == "sdk-ts"
}

// HoldsNewestCopy reports whether copy exists and is no older than newest: the
// same file reached through a symlink, or an equally recent copy.
func HoldsNewestCopy(copy, newest string) bool {
	c, err := os.Stat(copy)
	if err != nil {
		return false
	}
	m, err := os.Stat(newest)
	return err != nil || !m.ModTime().After(c.ModTime())
}

// SameAssistantProfile compares two profile names with the node's scope-aware
// path equality.
func SameAssistantProfile(a, b string) bool {
	if a == "default" || b == "default" {
		return a == b
	}
	return SameScopePath(a, b)
}

// CommandInProfile wraps cmd so it runs in Claude profile dir ("" for
// "default"), using the node's shell quote and environment helpers.
func CommandInProfile(cmd, dir string, q func(string) string) string {
	if runtime.GOOS == "windows" {
		if dir == "" {
			return hostproc.LocalUnset("CLAUDE_CONFIG_DIR", cmd)
		}
		return hostproc.LocalEnvironment("CLAUDE_CONFIG_DIR", dir, cmd)
	}
	if dir == "" {
		// "default": unset after the shell's rc files, not an empty value (claudeProcessEnv)
		return "unset CLAUDE_CONFIG_DIR; " + cmd
	}
	return "CLAUDE_CONFIG_DIR=" + q(dir) + " " + cmd
}

// ProfileHasOAuthLogin reports whether Claude profile dir holds OAuth sign-in
// state that must stay isolated to its owning launcher.
func ProfileHasOAuthLogin(profile string) bool {
	if profile == "" {
		return false
	}
	for _, name := range []string{".credentials.json", ".claude-custom-oauth.json"} {
		if profileFileExists(filepath.Join(profile, name)) {
			return true
		}
	}
	raw, err := os.ReadFile(filepath.Join(profile, ".claude.json"))
	if err != nil {
		return false
	}
	var cfg map[string]json.RawMessage
	if json.Unmarshal(raw, &cfg) != nil {
		return false
	}
	acct, ok := cfg["oauthAccount"]
	return ok && string(acct) != "null"
}

// ProviderEnv builds the provider environment for a managed launcher.
type ProviderEnv func(l proto.ManagedLauncher, model, effort string, mainConversation bool) map[string]string

// IsManagedAPIKeyClaude reports whether l is a managed Claude Messages gateway
// launcher whose credentials come exclusively from providerEnv without pinning
// a custom config/OAuth dir.
func IsManagedAPIKeyClaude(l proto.ManagedLauncher, providerEnv ProviderEnv) bool {
	if l.Local || l.AgentType() != "claude" || !l.MessagesBase() {
		return false
	}
	env := providerEnv(l, "", "", true)
	if env["ANTHROPIC_API_KEY"] == "" && env["ANTHROPIC_AUTH_TOKEN"] == "" {
		return false
	}
	if _, hasDir := env["CLAUDE_CONFIG_DIR"]; hasDir {
		return false
	}
	if strings.TrimSpace(env["CLAUDE_CODE_CUSTOM_OAUTH_URL"]) != "" {
		return false
	}
	return true
}

// Profiles resolves the Claude directory and environment for a single lookup.
// A nil scope leaves the choice to the launcher and conversation. An explicit
// "default" means Claude's unset directory, including its home-level login.
type Profiles struct {
	home, dir, bin, defaultDir string
	scope, start               *string
	managed                    *machineops.ManagedLaunchers
	probe                      func(context.Context, string) (mprobe.Probe, error)
}

func NewProfiles(home, dir, bin, defaultDir string, scope, start *string, managed *machineops.ManagedLaunchers, probe func(context.Context, string) (mprobe.Probe, error)) Profiles {
	return Profiles{home: home, dir: dir, bin: bin, defaultDir: defaultDir, scope: scope, start: start, managed: managed, probe: probe}
}

func (d Profiles) Root() string {
	root := d.dir
	if root == "" {
		root = identity.DataDir(d.home)
	}
	return filepath.Join(root, "profiles")
}

// UserDir is the profile used by plain Claude on this machine.
func (d Profiles) UserDir() string {
	if d.start != nil {
		if dir, ok := modelswitch.AbsConfigDir(*d.start, d.home); ok {
			return dir
		}
	}
	return d.defaultDir
}

// Private excludes the user's own directories even when reached through a link.
func (d Profiles) Private(profile string) bool {
	if profile == "" || d.home == "" {
		return false
	}
	root := d.Root()
	rel, err := filepath.Rel(ScopePath(root), ScopePath(profile))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return !SameScopePath(profile, filepath.Join(d.home, ".claude")) && !SameScopePath(profile, d.defaultDir) && !SameScopePath(profile, d.UserDir())
}

func profileFileExists(path string) bool { return runtimeextras.FileExists(path, nil) }

// SameScopePath compares paths after resolving existing ancestors.
func SameScopePath(a, b string) bool { return ScopePath(a) == ScopePath(b) }

// ScopePath resolves a path against the current filesystem.
func ScopePath(path string) string { return ScopePathIn(path, filepath.EvalSymlinks) }

// ScopePathIn resolves the existing parent of a possibly new profile. A list
// pass can reuse its own filesystem observations.
func ScopePathIn(p string, eval func(string) (string, error)) string {
	p = filepath.Clean(localpath.StripWinExtendedPath(p))
	if real, err := eval(p); err == nil {
		return localpath.StripWinExtendedPath(real)
	}
	parent := filepath.Dir(p)
	if parent == p {
		return p
	}
	return filepath.Join(ScopePathIn(parent, eval), filepath.Base(p))
}

func (d Profiles) ConfigDir(launcher, selected string) string {
	if d.scope != nil {
		return *d.scope
	}
	if selected == "" {
		selected = filepath.Join(d.Root(), launcher)
	}
	if selected == "default" {
		return ""
	}
	return proto.ExpandHome(selected, d.home)
}

func (d Profiles) ConfigPath(selected string) string {
	if selected == "default" {
		return filepath.Join(d.home, ".claude")
	}
	return proto.ExpandHome(selected, d.home)
}

func (d Profiles) ProcessEnv(base []string, dir string) []string {
	if d.scope != nil {
		dir = *d.scope
	}
	if dir == "" {
		// "default" is Claude's unset directory. Claude takes an empty CLAUDE_CONFIG_DIR as a directory of its own (a
		// resume then finds no conversation), so the variable is removed, not set empty.
		out := make([]string, 0, len(base))
		for _, entry := range base {
			if !strings.HasPrefix(entry, "CLAUDE_CONFIG_DIR=") {
				out = append(out, entry)
			}
		}
		return out
	}
	return identity.Environment(base, "CLAUDE_CONFIG_DIR="+dir)
}

// LauncherCommand overrides the shell's profile for an assistant start or a terminal resuming a pinned profile.
func (d Profiles) LauncherCommand(name, dir string, q func(string) string) string {
	if runtime.GOOS == "windows" {
		command := "& " + hostproc.PowerShellQuote(name)
		if _, managed := d.managed.Launcher(name); managed {
			command = "& " + hostproc.PowerShellQuote(d.bin) + " launch " + hostproc.PowerShellQuote(name)
		}
		return CommandInProfile(command, dir, hostproc.PowerShellQuote)
	}
	if proto.IsExternalLauncher(name) {
		return "false" // external starts bypass shell command construction entirely
	}
	cmd := name
	if _, managed := d.managed.Launcher(name); managed {
		cmd = q(d.bin) + " launch " + name
	}
	return CommandInProfile(cmd, dir, q)
}
