package claude

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/claudeplugin"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/proto"
)

// This file holds the pure decision, path and parsing cores extracted from the
// node root package's plugin, onboarding, sign-in, policy, PowerShell and
// environment drivers. The node package keeps the effectful drivers, the
// override seams and the process/cache state; each core here takes the typed
// inputs it needs and returns the decision without touching Node state.

// tempRealPath resolves symlinks through the longest existing ancestor, matching
// the node package's realPath helper (a nil codexListPass falls back to
// filepath.EvalSymlinks).
func tempRealPath(p string) string {
	return localpath.ResolveExisting(p, filepath.EvalSymlinks)
}

// IsTempClaudeDir excludes disposable profiles, including symlinks into
// temporary roots.
func IsTempClaudeDir(dir string) bool {
	for _, path := range []string{dir, tempRealPath(dir)} {
		path = strings.ToLower(strings.ReplaceAll(filepath.Clean(path), "\\", "/"))
		for _, root := range []string{os.TempDir(), "/tmp", "/private/tmp", "/var/tmp", "/var/folders", "/private/var/folders"} {
			root = strings.ToLower(strings.ReplaceAll(filepath.Clean(tempRealPath(root)), "\\", "/"))
			if path == root || strings.HasPrefix(path, strings.TrimSuffix(root, "/")+"/") {
				return true
			}
		}
		for _, part := range strings.FieldsFunc(path, func(r rune) bool {
			return r == '/' || r == '-' || r == '_' || r == '.'
		}) {
			if part == "tmp" || part == "temp" {
				return true
			}
		}
	}
	return false
}

// PluginDirs manages user profiles only, deduplicated by real path. The node
// supplies the temporary-directory predicate so its test-overridable seam keeps
// working (tests may replace the node var before calling the wrapper).
func PluginDirs(home, data, env string, isTemp func(string) bool, extra ...string) []string {
	var dirs []string
	for _, dir := range append([]string{filepath.Join(home, ".claude"), env}, extra...) {
		if dir = strings.TrimSpace(dir); dir == "" {
			continue
		}
		dir = proto.ExpandHome(dir, home)
		rel, err := filepath.Rel(tempRealPath(data), tempRealPath(dir))
		if (err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)) || isTemp(dir) {
			continue
		}
		if !slices.ContainsFunc(dirs, func(other string) bool { return claudeplugin.SameDir(other, dir) }) {
			dirs = append(dirs, filepath.Clean(dir))
		}
	}
	return dirs
}

// ConfigDirInUse returns the plugin manager's InUse predicate: a Claude Code
// process of this user runs with dir as its config directory. scan reports the
// scanned processes keyed by id with each one's CLAUDE_CONFIG_DIR value (""
// when the process set none, in which case <home>/.claude is used); it is
// invoked on every predicate call so a freshly seen process counts. answers
// reports whether the resident node would answer that process's session; when
// non-nil and it returns true the process does not count. Only a process seen
// counts, so a scan that could not read every process holds nothing back. The
// directory comparison follows the node sameDir rule (stat/same-file with a
// cleaned-path fast path), not the plugin manager's symlink-string comparison.
func ConfigDirInUse(home string, scan func() map[int]string, answers func(pid int) bool) func(dir string) bool {
	return func(dir string) bool {
		for pid, processDir := range scan() {
			used := filepath.Join(home, ".claude")
			if processDir != "" {
				used = proto.ExpandHome(processDir, home)
			}
			if localpath.SameDir(used, dir) && (answers == nil || !answers(pid)) {
				return true
			}
		}
		return false
	}
}

// DesktopCLIsIn are the Claude Code CLIs the desktop app keeps for its Code
// sessions under the given app-data directories, newest first:
// <app data>/claude-code/<version>/<build>/claude.exe on Windows; on macOS
// either inside <app data>/claude-code/<version>/<build>/claude.app/Contents/
// MacOS/claude or directly under the build/version directory.
func DesktopCLIsIn(goos string, dirs []string) []string {
	name := "claude"
	if goos == "windows" {
		name = "claude.exe"
	}
	var out []string
	for _, dir := range dirs {
		patterns := []string{
			filepath.Join(dir, "claude-code", "*", "*", name),
			filepath.Join(dir, "claude-code", "*", name),
		}
		if goos == "darwin" {
			patterns = append([]string{
				filepath.Join(dir, "claude-code", "*", "*", "claude.app", "Contents", "MacOS", name),
				filepath.Join(dir, "claude-code", "*", "claude.app", "Contents", "MacOS", name),
			}, patterns...)
		}
		for _, pattern := range patterns {
			m, _ := filepath.Glob(pattern)
			out = append(out, m...)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return claudeplugin.Newer(DesktopCLIVersion(out[i]), DesktopCLIVersion(out[j]))
	})
	return out
}

// DesktopCLIVersion is the version directory a desktop CLI sits in.
func DesktopCLIVersion(path string) string {
	for dir := filepath.Dir(path); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if filepath.Base(filepath.Dir(dir)) == "claude-code" {
			return filepath.Base(dir)
		}
	}
	return ""
}

// FindClaudeCLI is the newest Claude Code CLI on this computer: the one on PATH
// (or where the node finds it, via resolveExe) or the desktop app's own copy.
// The node supplies the executable resolver and the user home so its PATH
// lookup seam stays in the node.
func FindClaudeCLI(ctx context.Context, resolveExe func() (string, error), home string) (claudeplugin.Claude, bool) {
	var cands []string
	if exe, err := resolveExe(); err == nil {
		cands = append(cands, exe)
	}
	if desktop := DesktopCLIsIn(runtime.GOOS, desktop.DataDirs(runtime.GOOS, home)); len(desktop) > 0 {
		cands = append(cands, desktop[0]) // the newest the app keeps; older ones are left for it to clean up
	}
	run := claudeplugin.ExecRunner(os.TempDir())
	var best claudeplugin.Claude
	for _, exe := range cands {
		v := claudeplugin.Version(ctx, run, exe, filepath.Join(home, ".claude"))
		if v == "" {
			continue
		}
		if best.Exe == "" || claudeplugin.Newer(v, best.Version) {
			best = claudeplugin.Claude{Exe: exe, Version: v}
		}
	}
	return best, best.Exe != ""
}

// ModernClaudeConfig reports whether path is a global config that carries
// hasCompletedOnboarding.
func ModernClaudeConfig(path string) bool {
	base := filepath.Base(path)
	return base == ".claude.json" || base == ".claude-custom-oauth.json"
}

// OnboardingVerdict reads one global config file. A missing file means claude
// has never run there: the first-run screens are certain. Any other read
// failure, or malformed JSON, is unknown rather than a verdict.
func OnboardingVerdict(path string) (ready, known bool) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return false, true
	}
	if err != nil {
		return true, false
	}
	var cfg struct {
		HasCompletedOnboarding bool `json:"hasCompletedOnboarding"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return true, false
	}
	return cfg.HasCompletedOnboarding, true
}

// OnboardingReady aggregates the default config verdict with the other profiles
// the node knows. A legacy config path is unknown (the caller runs the real
// probe); a finished alternate profile makes the default's unfinished flag
// non-blocking. The node supplies the absolute config directories.
func OnboardingReady(path string, configDirs []string) (ready, known bool) {
	if !ModernClaudeConfig(path) {
		// The legacy .config.json belongs to old Claude Code builds with another onboarding flow; only the modern
		// .claude.json (and the custom-OAuth variant) carries hasCompletedOnboarding.
		return true, false
	}
	ready, known = OnboardingVerdict(path)
	if !known || ready {
		return ready, known
	}
	// This config has not finished setup, but a launcher can pin another CLAUDE_CONFIG_DIR (claudedirs.go): when any
	// profile the node knows has finished its, do not block on the default config's verdict — that launcher may be
	// fully ready while the default profile is fresh.
	name := filepath.Base(path)
	for _, dir := range configDirs {
		if !filepath.IsAbs(dir) {
			continue // a node without a home reports a relative placeholder; it is not a real profile
		}
		if r, k := OnboardingVerdict(filepath.Join(dir, name)); k && r {
			return true, false
		}
	}
	return false, true
}

// OnboardingBlockHint names an unfinished first-run setup when the verdict says
// so, else "". It turns the interactive start's generic readiness timeout into an
// error that says what to do.
func OnboardingBlockHint(ready, known bool) string {
	if known && !ready {
		return "this machine's Claude Code has not completed its first-run setup (hasCompletedOnboarding is unset): " +
			"run claude once in a terminal on that machine and finish its theme and sign-in screens"
	}
	return ""
}

// LastShellLine returns the trimmed last line of a login-shell command's output.
// The shell may print prompt or wrapper noise after the variable, so the node
// driver keeps only the final line.
func LastShellLine(output string) string {
	lines := strings.Split(strings.TrimSpace(output), "\n")
	if len(lines) == 0 {
		return ""
	}
	return strings.TrimSpace(lines[len(lines)-1])
}

// GuessedLauncherSignInMessage is the sign-in refusal of a resume on launcher,
// plain claude taken because nothing said which launcher the session ran on;
// names are this computer's other Claude Code launchers.
func GuessedLauncherSignInMessage(launcher string, names []string) string {
	here := "this computer lists no other Claude Code launchers"
	if len(names) > 0 {
		here = "launchers here: " + strings.Join(names, ", ")
	}
	return fmt.Sprintf(
		"Persona has no record of the launcher this session ran on, so it tried plain `%s`, which is not signed in on this computer. Nothing was started. Resume the session in a terminal on this computer with the launcher it ran on (%s); if it did run on plain `%s`, run `claude auth login` there first.",
		launcher, here, launcher,
	)
}

// NotSignedInMessage is the refusal for a launcher/profile whose authoritative
// auth status is not-logged-in and whose launcher was not guessed.
func NotSignedInMessage(launcher string) string {
	return fmt.Sprintf(
		"Claude Code for launcher %q is not signed in on this computer; run `claude auth login` in a terminal using that launcher/profile, then start the agent again. Nothing was started.",
		launcher,
	)
}

// PolicyPaths are the native policy layers whose presence changes what a
// bounded local integration can establish. The node supplies its managed
// settings path lists and the Windows ProgramFiles value so the home/platform
// inputs stay explicit.
func PolicyPaths(profile string, managedSettings, managedSettingsDirs []string, programFiles string) []string {
	policies := append([]string{filepath.Join(profile, "remote-settings.json"),
		"/etc/claude-code/managed-settings.json", "/etc/claude-code/managed-settings.d"}, managedSettings...)
	policies = append(policies, managedSettingsDirs...)
	if programFiles != "" {
		policies = append(policies, filepath.Join(programFiles, "ClaudeCode", "managed-settings.json"),
			filepath.Join(programFiles, "ClaudeCode", "managed-settings.d"))
	}
	return policies
}

// ManagedEnvLayers are the managed settings documents whose env Claude Code
// applies over every other settings layer, --settings included, highest first:
// of each managed-settings.json, the *.json drop-ins of its managed-settings.d
// (merged after it in alphabetical order, so the last wins a key; hidden files
// skipped), then the file itself. MDM profiles and remote-settings.json are not
// read. The caller supplies the managed-settings.json files (the node keeps the
// overridable seam).
func ManagedEnvLayers(files []string) []string {
	var out []string
	for _, file := range files {
		var dropIns []string
		if ents, err := os.ReadDir(filepath.Join(filepath.Dir(file), "managed-settings.d")); err == nil {
			for _, e := range ents {
				if name := e.Name(); !e.IsDir() && strings.HasSuffix(name, ".json") && !strings.HasPrefix(name, ".") {
					dropIns = append(dropIns, filepath.Join(filepath.Dir(file), "managed-settings.d", name))
				}
			}
		}
		slices.Sort(dropIns)
		slices.Reverse(dropIns)
		out = append(append(out, dropIns...), file)
	}
	return out
}

// PowerShellToolEnv is the settings env key that forces the PowerShell tool.
const PowerShellToolEnv = "CLAUDE_CODE_USE_POWERSHELL_TOOL"

// ResolvePowerShellPath resolves the PATH value the PowerShell policy writes.
// An explicit settings PATH (already validated as a string by the node adapter)
// wins over the process PATH; the PowerShell executable directory is prepended
// unless it is already the first PATH entry (compared case-insensitively).
func ResolvePowerShellPath(settingsPath, processPath, pwsh string, hasSettingsPath bool) string {
	path := processPath
	if hasSettingsPath {
		path = settingsPath
	}
	prefix := filepath.Dir(pwsh)
	if !strings.EqualFold(strings.Split(path, string(os.PathListSeparator))[0], prefix) {
		path = prefix + string(os.PathListSeparator) + path
	}
	return path
}

// RewriteSettingsArgs strips every explicit --settings/--settings=value pair
// before the prompt separator and appends the resolved settings path, preserving
// the prompt separator and everything after it. A bare --settings with no value
// before the separator is an error, matching the node driver's exact message.
func RewriteSettingsArgs(argv []string, settingsPath string) ([]string, error) {
	out := make([]string, 0, len(argv)+2)
	boundary := len(argv)
	for i, arg := range argv {
		if arg == "--" {
			boundary = i
			break
		}
	}
	for i := 0; i < boundary; i++ {
		if argv[i] == "--settings" {
			if i+1 >= boundary {
				return nil, fmt.Errorf("Claude --settings requires a value before the prompt separator")
			}
			i++
			continue
		}
		if !strings.HasPrefix(argv[i], "--settings=") {
			out = append(out, argv[i])
		}
	}
	out = append(out, "--settings", settingsPath)
	return append(out, argv[boundary:]...), nil
}

// PersonaSessionEnvNames returns the canonical PERSONA_SESSION_ID environment
// name plus its compatibility alias when the two differ.
func PersonaSessionEnvNames() []string {
	canonical, legacy := compat.EnvNames("PERSONA_SESSION_ID")
	if legacy == "" || legacy == canonical {
		return []string{canonical}
	}
	return []string{canonical, legacy}
}

// ObservedClaudeEnvKeys builds the allow-list the pane scanner keeps: the
// engine/tmux pane keys the node supplies, then the Claude/Codex/Persona
// identity and session keys, then the Persona session aliases.
func ObservedClaudeEnvKeys(paneKeys, sessionNames []string) []string {
	return append(append(append([]string(nil), paneKeys...),
		"CLAUDE_CODE_MAX_CONTEXT_TOKENS", "CLAUDE_CODE_AUTO_COMPACT_WINDOW", "ANTIGRAVITY_CONVERSATION_ID",
		"CLAUDECODE", "CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_CHILD_SESSION", "CODEX_THREAD_ID", "PERSONA_AGENT_INTRODUCED"),
		sessionNames...)
}

// envSep reports whether c is a NUL or whitespace separator in a NAME=VALUE
// listing.
func envSep(c byte) bool { return c == 0 || c == ' ' || (c >= '\t' && c <= '\r') }

// PickedEnv scans NUL- or whitespace-separated NAME=VALUE listings in one
// zero-regex pass and keeps only the allowed keys, first non-empty value wins.
func PickedEnv(listing string, keys []string) map[string]string {
	allowed := make(map[string]bool, len(keys))
	for _, k := range keys {
		allowed[k] = true
	}
	out := map[string]string{}
	for i, n := 0, len(listing); i < n; {
		for i < n && envSep(listing[i]) {
			i++
		}
		start := i
		for i < n && !envSep(listing[i]) {
			i++
		}
		if eq := strings.IndexByte(listing[start:i], '='); eq > 0 && start+eq+1 < i {
			if k := listing[start : start+eq]; allowed[k] && out[k] == "" {
				out[k] = listing[start+eq+1 : i]
			}
		}
	}
	return out
}

// RuntimeEnvSessionID returns the Persona session ID carried in a process
// environment, preferring the canonical PERSONA_SESSION_ID over its
// compatibility alias. The node supplies the ordered names.
func RuntimeEnvSessionID(env map[string]string, names []string) string {
	for _, name := range names {
		if id := env[name]; id != "" {
			return id
		}
	}
	return ""
}

// AgentEnvMarker is one environment signal that attributes a process to an
// agent. Fields are unexported; construct via NewAgentEnvMarker.
type AgentEnvMarker struct {
	key    string
	own    string
	truthy bool
}

// NewAgentEnvMarker builds an AgentEnvMarker.
func NewAgentEnvMarker(key, own string, truthy bool) AgentEnvMarker {
	return AgentEnvMarker{key: key, own: own, truthy: truthy}
}

// Key is the environment variable name.
func (m AgentEnvMarker) Key() string { return m.key }

// Own is the agent the variable's value names ("" when it is a presence flag).
func (m AgentEnvMarker) Own() string { return m.own }

// Truthy reports whether the marker is a boolean presence flag rather than an
// identity value.
func (m AgentEnvMarker) Truthy() bool { return m.truthy }

// DefaultAgentEnvMarkers is the ordered marker table the node used to keep:
// truthy presence flags first, then identity comparisons.
var DefaultAgentEnvMarkers = []AgentEnvMarker{
	NewAgentEnvMarker("PERSONA_AGENT_INTRODUCED", "", true),
	NewAgentEnvMarker("CLAUDE_CODE_CHILD_SESSION", "", true),
	NewAgentEnvMarker("CLAUDECODE", "claude", true),
	NewAgentEnvMarker("CLAUDE_CODE_SESSION_ID", "claude", false),
	NewAgentEnvMarker("CODEX_THREAD_ID", "codex", false),
	NewAgentEnvMarker("ANTIGRAVITY_CONVERSATION_ID", "agy", false),
}

// AgentIntroducedByEnv reports whether an environment carries a marker that
// attributes the process to an agent other than agent/ownID. The node supplies
// the marker table so the ordering and the node's own seam stay explicit.
func AgentIntroducedByEnv(env map[string]string, agent, ownID string, markers []AgentEnvMarker) bool {
	for _, m := range markers {
		if v := strings.TrimSpace(env[m.Key()]); v != "" {
			if m.Truthy() {
				if lv := strings.ToLower(v); m.Own() != agent && lv != "0" && lv != "false" && lv != "no" {
					return true
				}
			} else if m.Own() != agent || v != ownID {
				return true
			}
		}
	}
	return false
}

// AttachImages appends the saved pictures' paths to text in the tag the apps
// show as thumbnails.
func AttachImages(text string, paths []string) string {
	if len(paths) == 0 {
		return text
	}
	return strings.TrimSpace(text) + "\n\n<attached_images>\n" + strings.Join(paths, "\n") + "\n</attached_images>"
}
