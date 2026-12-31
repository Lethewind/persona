package node

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexwrapper"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	mprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"

	"github.com/nwverse/persona/server/internal/node/workspace"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/quota"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

// How long a launcher list read from the login shell is fresh (#19132): a read sources the user's rc files, seconds on some
// machines (PERSONA_LAUNCHER_SCAN=1 lets an rc file skip what launchers do not need). An edited startup file (launcherRCFiles,
// checked every mprobe.DiscoveryRCCheck), a refresh or invalidateLauncherCache reads it again; a failure keeps it mprobe.DiscoveryRetry.
func discoveredAgyWrapperEnv(name string) (map[string]string, bool) {
	if name == "" {
		return nil, false
	}
	env, ok := mprobe.DefaultDiscovery.AgyEnv(name)
	if !ok || len(env) == 0 {
		return nil, false
	}
	return env, true
}

func hasDiscoveredAgyWrapperEnv(name string) bool {
	if name == "" {
		return false
	}
	env, ok := mprobe.DefaultDiscovery.AgyEnv(name)
	return ok && len(env) > 0
}

// setExtraPath puts the hub's machines[].extra_path directories at the front of PATH. A launcher may be found in them, or
// no longer: the login shell is asked again.
func (n *Node) setExtraPath(dirs []string) {
	if workspace.NodePath.SetExtra(n.home, dirs) {
		invalidateLauncherCache()
	}
}

// invalidateLauncherCache clears cached shell/PATH launcher discovery after local environment
// changes (such as node.configure updating extra_path) so the next launchers.list re-scans.
func invalidateLauncherCache() {
	mprobe.DefaultDiscovery.Invalidate()
	lastPathScan.Lock()
	lastPathScan.got = nil
	lastPathScan.Unlock()
}

// launcherScript lists the login shell's launchers in one go (sourcing ~/.zshrc takes a while): what the
// `_claude_launchers` helper prints when the rc file has one, a GS byte, then every alias as its name and its words
// as zsh itself splits and unquotes them (name US word US … RS), so quoting never has to be parsed here (bash prints
// `alias -p` after bashAliasMark instead, launchers_shell.go); then, each after a GS byte, where codex, traex, omp,
// pi, cursor-agent and agy are on the PATH, the names of the shell's functions and aliases (one a line: they come
// before a file on PATH of the same name), its PATH (for the wrapper scripts on it, pathlaunchers.go), and
// the Claude executable on that original PATH. All of it between launcherBegin and launcherEnd, so what
// the rc files print around it is never read as a section (launcherOutput).
const launcherScript = `printf '\001persona-launchers-begin\001'
__jl_path=$PATH
_claude_launchers 2>/dev/null || true
printf '\035'
if [ -n "$ZSH_VERSION" ]; then
  eval 'for __k __v in "${(@kv)aliases}"; do
    print -rn -- "$__k"$'\''\x1f'\''
    for __w in "${(@Q)${(z)__v}}"; do print -rn -- "$__w"$'\''\x1f'\''; done
    print -rn -- $'\''\x1e'\''
  done'
elif [ -n "$BASH_VERSION" ]; then
  printf '\002'
  alias -p
fi
printf '\035'
PATH="$PATH:$HOME/.local/bin:/opt/homebrew/bin:/usr/local/bin:$HOME/.harmonybrew/bin:$HOME/.harmonybrew/sbin"
if [ -n "$ZSH_VERSION" ]; then whence -p codex 2>/dev/null; elif [ -n "$BASH_VERSION" ]; then builtin type -P codex 2>/dev/null; else command -v codex 2>/dev/null; fi
printf '\035'
if [ -n "$ZSH_VERSION" ]; then whence -p traex 2>/dev/null; else command -v traex 2>/dev/null; fi
printf '\035'
if [ -n "$ZSH_VERSION" ]; then whence -p omp 2>/dev/null; else command -v omp 2>/dev/null; fi
printf '\035'
if [ -n "$ZSH_VERSION" ]; then whence -p pi 2>/dev/null; else command -v pi 2>/dev/null; fi
printf '\035'
if [ -n "$ZSH_VERSION" ]; then whence -p cursor-agent 2>/dev/null; else command -v cursor-agent 2>/dev/null; fi
printf '\035'
if [ -n "$ZSH_VERSION" ]; then whence -p agy 2>/dev/null; else command -v agy 2>/dev/null; fi
printf '\035'
if [ -n "$ZSH_VERSION" ]; then eval 'print -rl -- ${(k)functions} ${(k)aliases}'; elif [ -n "$BASH_VERSION" ]; then compgen -A function; compgen -a; fi
printf '\035'
printf '%s' "$__jl_path"
printf '\035'
PATH=$__jl_path
if [ -n "$ZSH_VERSION" ]; then builtin whence -p claude 2>/dev/null; else builtin type -P claude 2>/dev/null; fi
printf '\035'
if [ -n "$ZSH_VERSION" ]; then whence -f agy 2>/dev/null || true; elif [ -n "$BASH_VERSION" ]; then declare -f agy 2>/dev/null || true; fi
printf '\001persona-launchers-end\001'`

// launcherBegin and launcherEnd frame what launcherScript prints (launcherOutput).
const (
	launcherBegin = "\x01persona-launchers-begin\x01"
	launcherEnd   = "\x01persona-launchers-end\x01"
)

// launcherOutput returns the script's framed output and whether the frame completed. Ignore rc startup text and
// exit traps outside the markers (#6310). An interrupted script can leave a body without its end marker.
func launcherOutput(out string) (string, bool) {
	i := strings.LastIndex(out, launcherBegin)
	if i < 0 {
		return "", false
	}
	body, _, complete := strings.Cut(out[i+len(launcherBegin):], launcherEnd)
	return body, complete
}

// launcherFetchObserverKey carries a test-only signal after a request joins the shared scan.
type launcherFetchObserverKey struct{}

// launchers lists the launchers of this machine's login shell: the `_claude_launchers` helper's (claude wrapper
// functions), then every alias that runs claude (`alias dmcc="ANTHROPIC_BASE_URL=… claude …"`), by name. A name
// the helper lists is not repeated. With no configured launcher, plain claude is listed when installed.
// A forced refresh requires a discovery started after the request arrived, and reports a failed scan even when
// an older list exists.
func (n *Node) launchers(ctx context.Context, refresh ...bool) ([]proto.Launcher, error) {
	list, err := n.shellLaunchers(ctx, refresh...)
	return n.withAgyProfileLaunchers(list), err
}

func (n *Node) shellLaunchers(ctx context.Context, refresh ...bool) ([]proto.Launcher, error) {
	forced := len(refresh) > 0 && refresh[0]
	entered, _ := ctx.Value(launcherFetchObserverKey{}).(func())
	return mprobe.DefaultDiscovery.Refresh(ctx, forced, n.discoveryScan, launcherRCStamp, entered)
}

// discoveryScan is the shell/parser seam the discovery owner drives.
func (n *Node) discoveryScan(ctx context.Context) (mprobe.DiscoveryScan, error) {
	out, err := scanLaunchersFunc(ctx)
	if err != nil {
		return mprobe.DiscoveryScan{}, err
	}
	list, codex, settings, scripts, agyEnvs := mergeLaunchersWithAgyEnv(string(out))
	return mprobe.NewDiscoveryScan(list, settings, scripts).
		WithCodex(codex, codexAliasNames(string(out))).
		WithCodexPaths(discoveredCodexPaths(string(out))).
		WithAgy(discoveredAgyBin(string(out)), agyEnvs), nil
}

var scanLaunchersFunc = func(ctx context.Context) ([]byte, error) {
	return scanLaunchers(ctx, "PERSONA_LAUNCHER_SCAN=1")
}

func scanLaunchers(ctx context.Context, env ...string) ([]byte, error) {
	began := time.Now()
	script := launcherScript
	if runtime.GOOS == "windows" {
		script = hostproc.PowerShellLauncherScript
	}
	out, err := launcherShellOutput(ctx, script, env...)
	// A background child can hold stdout open after a complete scan. A partial frame can be just a banner.
	if _, complete := launcherOutput(string(out)); !complete {
		took := time.Since(began).Round(time.Millisecond)
		if err != nil {
			return nil, fmt.Errorf("list launchers: incomplete shell output after %v: %w", took, err)
		}
		return nil, fmt.Errorf("list launchers: the login shell exited before completing the list after %v", took)
	}
	return out, nil
}

func launcherShellOutput(ctx context.Context, script string, env ...string) ([]byte, error) {
	cmd := loginShell(ctx, script)
	cmd.Env = append(cmd.Environ(), env...)
	// A shell's children can hold stdout open after it dies. Bound the group and the pipe wait (#10952).
	return oneShot(cmd).Output()
}

// launcherRCFiles are the startup files the login shell reads itself (loginShellProgram: zsh -ic / -lic, or bash):
// zsh's in $ZDOTDIR (else home), bash's and the profile in home, and PowerShell 7's user profiles on Windows.
// A file they source is not followed.
func launcherRCFiles() []string {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	zdot := cmp.Or(os.Getenv("ZDOTDIR"), home)
	files := []string{
		filepath.Join(zdot, ".zshenv"), filepath.Join(zdot, ".zprofile"), filepath.Join(zdot, ".zshrc"),
		filepath.Join(zdot, ".zlogin"), filepath.Join(home, ".bash_profile"), filepath.Join(home, ".bash_login"),
		filepath.Join(home, ".profile"), filepath.Join(home, ".bashrc"),
	}
	if runtime.GOOS == "windows" {
		profileDir := filepath.Join(home, "Documents", "PowerShell")
		files = append(files, filepath.Join(profileDir, "Microsoft.PowerShell_profile.ps1"), filepath.Join(profileDir, "profile.ps1"))
	}
	return files
}

// launcherRCStamp says each startup file's size and time, through links ("-" for one that is not there); never "".
func launcherRCStamp() string {
	stamp := "rc:"
	for _, f := range launcherRCFiles() {
		stamp += fileStamp(f)
	}
	return stamp
}

// mergeLaunchers is launcherScript's output as the launcher list: the helper's, then the aliases it does not name,
// then the wrapper scripts on PATH no function or alias shadows (otherwise plain claude, when installed), then Codex's — plain
// codex when it is on the PATH (else the ChatGPT app's bundled one, bundledCodexCLI), and the aliases that run it (how each runs: codex) — then plain traex and plain omp when
// they are on the PATH, then pi, the Cursor CLI, the Antigravity CLI and its aliases (workagent.go).
// settings holds the Claude aliases' and scripts' own --settings by name (launcher_settings.go).
// The shell runs an alias even when the helper lists that name too.
// scripts: where each standalone PATH launcher is. The probe resolves helper names through the shell.
func mergeLaunchers(out string) (list []proto.Launcher, codex map[string][]string, settings, scripts map[string]string) {
	list, codex, settings, scripts, _ = mergeLaunchersWithAgyEnv(out)
	return list, codex, settings, scripts
}

func mergeLaunchersWithAgyEnv(out string) (list []proto.Launcher, codexWords map[string][]string, settings, scripts map[string]string, agyEnvs map[string]map[string]string) {
	body, _ := launcherOutput(out)
	helper, rest, _ := strings.Cut(body, "\x1d")
	aliases, rest, _ := strings.Cut(rest, "\x1d")
	if a, ok := strings.CutPrefix(aliases, bashAliasMark); ok {
		aliases = bashAliases(a)
	}
	codexPath, rest, _ := strings.Cut(rest, "\x1d")
	_, rest, _ = strings.Cut(rest, "\x1d") // the retired traex probe slot stays positional for the shell protocol
	ompPath, rest, _ := strings.Cut(rest, "\x1d")
	piPath, rest, _ := strings.Cut(rest, "\x1d")
	cursorPath, rest, _ := strings.Cut(rest, "\x1d")
	agyPath, rest, _ := strings.Cut(rest, "\x1d")
	shellNames, rest, _ := strings.Cut(rest, "\x1d")
	pathVar, rest, _ := strings.Cut(rest, "\x1d")
	claudePath, agyFuncDef, _ := strings.Cut(rest, "\x1d")
	list = parseLaunchers(helper)
	if list == nil {
		list = []proto.Launcher{} // an empty discovery is still a valid cache entry
	}
	helperRows := map[string]int{}
	for i, l := range list {
		helperRows[l.Name] = i
		list[i].ShellKind = proto.LauncherShellFunction // the helper names the rc file's claude wrapper functions
	}
	claudeAliases, settings := parseAliasLaunchers(aliases)
	for _, l := range claudeAliases {
		if i, listed := helperRows[l.Name]; listed {
			list[i].ConfigDir = l.ConfigDir
			list[i].ShellKind = proto.LauncherShellAlias // the shell runs the alias even when the helper names it
		} else {
			l.ShellKind = proto.LauncherShellAlias
			list = append(list, l)
		}
	}
	taken := map[string]bool{}
	for _, name := range strings.Fields(shellNames) {
		taken[name] = true
	}
	for _, rec := range strings.Split(aliases, "\x1e") {
		if name, _, ok := strings.Cut(rec, "\x1f"); ok {
			taken[name] = true
		}
	}
	pathList, pathSettings, scripts, agyEnvs := pathLaunchersWithAgyEnv(pathVar, taken)
	for _, l := range pathList {
		if i, listed := helperRows[l.Name]; listed {
			// Keep the helper's public identity for saved opt-ins. The PATH file can still supply its settings.
			list[i].ConfigDir = l.ConfigDir
			list[i].QuotaScope = l.QuotaScope
			delete(scripts, l.Name)
			delete(agyEnvs, l.Name)
			continue
		}
		l.Path = scriptShown(scripts[l.Name], userHome())
		list = append(list, l)
	}
	maps.Copy(settings, pathSettings)
	if strings.TrimSpace(claudePath) != "" && !slices.ContainsFunc(list, func(l proto.Launcher) bool { return l.Agent == "" || l.Agent == "claude" }) {
		list = append(list, proto.Launcher{Name: claude.AgentName, DisplayName: "Claude Code"})
	}
	codexWords = map[string][]string{}
	ls, words := parseCodexAliases(aliases)
	codexWord := ""
	_, helperCodex := helperRows[codex.AgentName]
	if strings.TrimSpace(codexPath) != "" {
		codexWord = codex.AgentName
	} else if !taken[codex.AgentName] && !helperCodex {
		codexWord = bundledCodexCLI() // the ChatGPT app's own, by its path: the shell would not find it
	}
	canonicalReadonlyUnsupported := false
	canonicalQuotaScope := ""
	if p := strings.TrimSpace(codexPath); filepath.IsAbs(p) {
		if w, ok := codexScriptWrapper(p); ok {
			canonicalReadonlyUnsupported = w.codexReadonlyUnsupported()
			if dir := w.env["CODEX_HOME"]; filepath.IsAbs(dir) {
				canonicalQuotaScope = usagequota.ProfileScopeForDir(codex.AgentName, filepath.Clean(dir), realPath)
			}
		} else if !codexdiscovery.IsCLIExecutable(p) {
			roConflict, hasRemote, _, unverified := codexScriptStaticAudit(p, userHome())
			canonicalReadonlyUnsupported = roConflict || hasRemote || unverified
		}
	}
	if codexWord != "" && words[codex.AgentName] == nil && !slices.ContainsFunc(list, func(l proto.Launcher) bool { return l.Name == "codex" }) {
		l := proto.Launcher{Name: codex.AgentName, Agent: codex.AgentName, Source: "zshrc", DisplayName: "Codex", PromptOptional: true, RunHere: true}
		if !taken[codex.AgentName] {
			l.ReadonlyUnsupported = canonicalReadonlyUnsupported
			l.QuotaScope = canonicalQuotaScope
		}
		list = append(list, l)
		codexWords[codex.AgentName] = []string{codexWord}
	}
	for _, l := range ls {
		if _, listed := helperRows[l.Name]; !listed {
			if (canonicalReadonlyUnsupported && codexwrapper.CodexArgvInvokesBareCodex(words[l.Name])) || codexwrapper.CodexArgvUsesUnsafeLookup(words[l.Name]) {
				l.ReadonlyUnsupported = true
			}
			list = append(list, l)
			codexWords[l.Name] = words[l.Name]
		}
	}
	for _, l := range pathList {
		if _, listed := helperRows[l.Name]; l.Agent == "codex" && !listed {
			codexWords[l.Name] = []string{scripts[l.Name]}
		}
	}
	if _, listed := helperRows["omp"]; strings.TrimSpace(ompPath) != "" && !listed && codexWords["omp"] == nil {
		list = append(list, proto.Launcher{Name: "omp", Agent: "omp", Source: "zshrc", DisplayName: "Oh My Pi"})
	}
	for _, bin := range []struct{ name, agent, displayName, path string }{
		{"pi", piAgent, "", piPath},
		{"cursor", cursorAgent, "Cursor", cursorPath},
		{"agy", agyAgent, "Antigravity CLI", agyPath},
	} {
		if _, listed := helperRows[bin.name]; strings.TrimSpace(bin.path) != "" && !listed && codexWords[bin.name] == nil {
			l := proto.Launcher{Name: bin.name, Agent: bin.agent, Source: "zshrc",
				DisplayName: bin.displayName, RuntimeFallback: bin.agent == agyAgent && !taken[bin.name], RunHere: bin.agent == agyAgent}
			if bin.agent == cursorAgent {
				l.PermissionModes = cursor.ECursorACPPermissionModes
			}
			list = append(list, l)
			if bin.agent == agyAgent && taken[bin.name] {
				if proxyEnv, ok := agy.ParseProxyOverride(aliases, agyFuncDef); ok {
					agyEnvs[agyAgent] = proxyEnv
				}
			}
		}
	}
	agyAliases, agyAliasEnvs := parseAgyAliases(aliases)
	for _, l := range agyAliases {
		if !slices.ContainsFunc(list, func(existing proto.Launcher) bool { return existing.Name == l.Name }) {
			list = append(list, l)
			if env, ok := agyAliasEnvs[l.Name]; ok && !taken[agy.AgentName] {
				agyEnvs[l.Name] = env
			}
		}
	}
	// The same agy, its conversations on remote agents, in a pane only (agyRemoteCLILauncher): listed last, so any
	// launcher of the user's own with that name (a function, an alias, a script) keeps it, and never a runtime fallback.
	// Only beside the built-in agy row, and only when agy is no function or alias of the user's (taken), whatever agent
	// it starts: an interactive pane would run `agy --remote-agent` through it.
	if !taken[agyAgent] &&
		slices.ContainsFunc(list, func(l proto.Launcher) bool { return l.Name == agyAgent && l.Agent == agyAgent && l.Source == "zshrc" }) &&
		codexWords[agyRemoteCLILauncher] == nil &&
		!slices.ContainsFunc(list, func(existing proto.Launcher) bool { return existing.Name == agyRemoteCLILauncher }) {
		list = append(list, proto.Launcher{Name: agyRemoteCLILauncher, Agent: agyAgent, Source: "zshrc",
			DisplayName: agyRemoteCLIDisplayName, RemoteAgent: true, RunHere: true})
	}
	return list, codexWords, settings, scripts, agyEnvs
}

func discoveredAgyBin(out string) string {
	body, _ := launcherOutput(out)
	parts := strings.SplitN(body, "\x1d", 9)
	if len(parts) < 8 {
		return ""
	}
	return strings.TrimSpace(parts[7])
}

func discoveredCodexPaths(out string) (bin, script, shellPath string) {
	body, _ := launcherOutput(out)
	bin, script = codexwrapper.DiscoveredCodexPaths(body, bashAliasMark, bashAliases, func(p string) bool {
		_, ok := codexScriptWrapper(p)
		return ok
	})
	return bin, script, codexwrapper.DiscoveredShellPath(body)
}

// codexAliasNames keeps the provenance mergeLaunchers' argv map alone cannot carry:
// a configured no-op alias and the plain PATH launcher both have the words ["codex"].
func codexAliasNames(out string) map[string]bool {
	body, _ := launcherOutput(out)
	_, rest, _ := strings.Cut(body, "\x1d")
	aliases, _, _ := strings.Cut(rest, "\x1d")
	if a, ok := strings.CutPrefix(aliases, bashAliasMark); ok {
		aliases = bashAliases(a)
	}
	_, words := parseCodexAliases(aliases)
	names := make(map[string]bool, len(words))
	for name := range words {
		names[name] = true
	}
	return names
}

// cachedLaunchers never waits for the login shell: it returns the last list (possibly stale, nil before the first one)
// and refreshes a missing or old one in the background, telling the hub (launchers.changed) when the list changed.
func (n *Node) cachedLaunchers() []proto.Launcher {
	list, _ := mprobe.DefaultDiscovery.CachedWithSettings(n.discoveryScan, launcherRCStamp, n.notifyLaunchersChanged)
	return n.withAgyProfileLaunchers(list)
}

// notifyLaunchersChanged tells the hub when a background discovery read
// changed the launcher list.
func (n *Node) notifyLaunchersChanged(old, list []proto.Launcher) {
	if n.peer != nil && !reflect.DeepEqual(old, list) { // whoever got the old list asks again
		_ = n.peer.Notify("launchers.changed", map[string]any{})
	}
}

// inferLauncher names the launcher of a claude Persona did not start (typed in a terminal), from its canonical
// --settings file path (when uniquely matched to a discovered wrapper launcher) or from the endpoint, model, and
// config directory the scan saw in its environment. It returns "" when the launcher is unknown or ambiguous.
func (n *Node) inferLauncher(id string) string {
	env, ok := n.claudeDirsOwner().SessionEnv(id)
	if !ok {
		return ""
	}
	cached, cachedSettings := mprobe.DefaultDiscovery.CachedWithSettings(n.discoveryScan, launcherRCStamp, n.notifyLaunchersChanged)
	if env.Settings != "" {
		if name := matchLauncherBySettings(cached, cachedSettings, env.Settings, n.home); name != "" {
			return name
		}
	}
	if name := matchLauncher(cached, env.BaseURL, env.Model); name != "" {
		return name
	}
	managed := n.managedInferLaunchers()
	if name := matchLauncher(managed, env.BaseURL, env.Model); name != "" {
		return name
	}
	if env.ConfigDir == "" {
		return ""
	}
	if env.BaseURL == "" {
		// A default-endpoint match must be unique across both launcher lists.
		return matchLauncher(slices.Concat(cached, managed), "", env.Model, env.ConfigDir)
	}
	if name := matchLauncher(cached, env.BaseURL, env.Model, env.ConfigDir); name != "" {
		return name
	}
	return matchLauncher(managed, env.BaseURL, env.Model, env.ConfigDir)
}

// profileLauncher names the launcher of a stopped Claude session nothing else names (Persona did not start it, or its
// record lost the launcher) from the profile directory its transcript lives in: the one Claude launcher on this
// computer, shell or managed, whose CLAUDE_CONFIG_DIR is that directory. Plain claude reads another profile, which may
// not be signed in and does not hold the transcript (#30251). "" when there is no transcript, it lives in Claude
// Code's default profile (which every launcher without a directory of its own shares), or no launcher or several
// name the directory.
func (n *Node) profileLauncher(id string) string {
	profile := claude.TranscriptProfile(n.claudeTranscript(id, true))
	if profile == "" || nodeassistant.SameScopePath(profile, filepath.Join(n.home, ".claude")) {
		return ""
	}
	return matchLauncherByConfigDir(slices.Concat(n.cachedLaunchers(), n.managedInferLaunchers()), profile)
}

// matchLauncherByConfigDir picks the one Claude launcher in list whose config directory is dir, whatever its endpoint
// and model. Returns "" when none or several do.
func matchLauncherByConfigDir(list []proto.Launcher, dir string) string {
	home := userHome()
	want := normalizeConfigDir(dir, home)
	matched := ""
	for _, l := range list {
		if l.Agent != "" && l.Agent != "claude" || l.ConfigDir == "" || normalizeConfigDir(l.ConfigDir, home) != want {
			continue
		}
		if matched != "" && matched != l.Name {
			return ""
		}
		matched = l.Name
	}
	return matched
}

// claudeLauncherNames lists the Claude Code launchers this computer offers besides plain claude, shell and managed,
// sorted, for a refusal that asks for the one a session ran on.
func (n *Node) claudeLauncherNames() []string {
	names := []string{}
	for _, l := range slices.Concat(n.cachedLaunchers(), n.managedInferLaunchers()) {
		if (l.Agent == "" || l.Agent == "claude") && l.Name != "claude" && !isDesktopLauncher(l.Name) {
			names = append(names, l.Name)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// managedInferLaunchers returns the cached Claude managed-launcher projection so a terminal session started manually
// with `personad launch <name>` can infer its managed launcher when the endpoint/model match is unambiguous.
func (n *Node) managedInferLaunchers() []proto.Launcher {
	if n == nil {
		return nil
	}
	return n.managed.Infer()
}

// normalizeConfigDir canonicalizes a config directory path for comparison, expanding ~ / $HOME and resolving
// symlinks when the directory exists on disk.
func normalizeConfigDir(dir, home string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return ""
	}
	dir = filepath.Clean(shellPath(dir, home))
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		return real
	}
	return dir
}

// canonicalSettingsPath canonicalizes a Claude --settings file path for comparison: trims whitespace, ignores inline
// JSON objects, expands leading ~ / $HOME, cleans the path, and resolves symlinks on a best-effort basis without
// reading file contents.
func canonicalSettingsPath(p, home string) string {
	p = strings.TrimSpace(p)
	if p == "" || strings.HasPrefix(p, "{") {
		return ""
	}
	if home == "" {
		home = userHome()
	}
	p = shellPath(p, home)
	if p == "" {
		return ""
	}
	p = filepath.Clean(p)
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	return p
}

// matchLauncherBySettings picks the unique discovered Claude launcher whose configured --settings path canonicalizes
// to the same path as procSettings. Returns "" when zero or multiple launchers match.
func matchLauncherBySettings(list []proto.Launcher, settings map[string]string, procSettings, home string) string {
	want := canonicalSettingsPath(procSettings, home)
	if want == "" || len(settings) == 0 {
		return ""
	}
	var matched string
	for _, l := range list {
		if l.Agent != "" && l.Agent != "claude" {
			continue
		}
		raw := settings[l.Name]
		if raw == "" {
			continue
		}
		if canonicalSettingsPath(raw, home) != want {
			continue
		}
		if matched != "" && matched != l.Name {
			return "" // ambiguous: multiple launchers share the same --settings profile
		}
		matched = l.Name
	}
	return matched
}

// matchLauncher picks the launcher that exports this base URL and model (and optional CLAUDE_CONFIG_DIR).
// Several launchers can share one endpoint (and a launcher whose model is chosen at run time shows a placeholder
// such as "(claude-choose)"), so: when baseURL is non-empty, the one launcher with both equal (an empty model is
// unknown, never evidence of a match); else the one launcher with that base URL; else, when baseURL matching is
// ambiguous, the one matching candidate with the same ConfigDir. When baseURL is empty, the one launcher with an
// empty base URL and the same ConfigDir. Never a guess between several.
func matchLauncher(list []proto.Launcher, baseURL, model string, configDir ...string) string {
	home := userHome()
	normCfgDir := ""
	if len(configDir) > 0 {
		normCfgDir = normalizeConfigDir(configDir[0], home)
	}
	if baseURL == "" {
		if normCfgDir == "" {
			return "" // the default endpoint with no config dir: nothing to tell launchers apart by
		}
		var byDir []string
		for _, l := range list {
			if l.BaseURL != "" || l.ConfigDir == "" {
				continue
			}
			if normalizeConfigDir(l.ConfigDir, home) == normCfgDir {
				byDir = append(byDir, l.Name)
			}
		}
		if len(byDir) == 1 {
			return byDir[0]
		}
		return ""
	}
	var byURL, byBoth, byURLAndDir, byBothAndDir []string
	for _, l := range list {
		if l.BaseURL != baseURL {
			continue
		}
		byURL = append(byURL, l.Name)
		dirMatch := normCfgDir != "" && l.ConfigDir != "" && normalizeConfigDir(l.ConfigDir, home) == normCfgDir
		if dirMatch {
			byURLAndDir = append(byURLAndDir, l.Name)
		}
		if model != "" && (l.Model == model || l.Model != "" && proto.TrimModelWindow(l.Model) == proto.TrimModelWindow(model)) {
			byBoth = append(byBoth, l.Name)
			if dirMatch {
				byBothAndDir = append(byBothAndDir, l.Name)
			}
		}
	}
	if len(byBoth) == 1 {
		return byBoth[0]
	}
	if len(byURL) == 1 {
		return byURL[0]
	}
	if len(byBothAndDir) == 1 {
		return byBothAndDir[0]
	}
	if len(byBoth) == 0 && len(byURLAndDir) == 1 {
		return byURLAndDir[0]
	}
	return ""
}

// parseAliasLaunchers keeps the alias records Claude owns: the common scan splits and validates the shell records,
// claude.ParseAlias reads what each alias says. Sorted by name: the shell keeps no order.
func parseAliasLaunchers(out string) (list []proto.Launcher, settings map[string]string) {
	settings = map[string]string{}
	for _, rec := range strings.Split(out, "\x1e") {
		words := strings.Split(rec, "\x1f")
		if len(words) < 2 {
			continue
		}
		name := words[0]
		if !shellcmd.NameRe.MatchString(name) || name == "claude" {
			continue
		}
		if l, set, ok := claude.ParseAlias(words[1:len(words)-1], userHome()); ok {
			l.Name = name
			list = append(list, l)
			if set != "" {
				settings[name] = set
			}
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	return list, settings
}

// parseCodexAliases keeps the alias records Codex owns; codex.ParseAlias reads each command. How each runs is its
// words for codex-start: the variables, then the command and its arguments. An alias that does more (`cd x && codex`)
// is left out.
func parseCodexAliases(out string) ([]proto.Launcher, map[string][]string) {
	var list []proto.Launcher
	words := map[string][]string{}
	for _, rec := range strings.Split(out, "\x1e") {
		w := strings.Split(rec, "\x1f")
		if len(w) < 2 || !shellcmd.NameRe.MatchString(w[0]) {
			continue
		}
		l, argv, home, ok := codex.ParseAlias(w[1:len(w)-1], userHome())
		if !ok {
			continue
		}
		l.Name = w[0]
		l.QuotaScope = usagequota.ProfileScopeForDir(codex.AgentName, home, realPath)
		l.ReadonlyUnsupported = codexReadonlyConflict(argv)
		list = append(list, l)
		words[w[0]] = argv
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	return list, words
}

// parseAgyAliases lists the aliases Antigravity owns; agy.ParseAlias reads each command and its channel environment.
func parseAgyAliases(out string) ([]proto.Launcher, map[string]map[string]string) {
	var list []proto.Launcher
	envs := map[string]map[string]string{}
	for _, rec := range strings.Split(out, "\x1e") {
		fields := strings.Split(rec, "\x1f")
		name := fields[0]
		if len(fields) < 2 || name == agyAgent || !shellcmd.NameRe.MatchString(name) {
			continue
		}
		l, env, ok := agy.ParseAlias(fields[1 : len(fields)-1])
		if !ok {
			continue
		}
		l.Name = name
		list = append(list, l)
		if env != nil {
			envs[name] = env
		}
	}
	slices.SortFunc(list, func(a, b proto.Launcher) int { return strings.Compare(a.Name, b.Name) })
	return list, envs
}

// parseLaunchers parses `_claude_launchers` output: name padded to 26, base URL padded to 40, then model.
func parseLaunchers(out string) []proto.Launcher {
	var list []proto.Launcher
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		line := sc.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}
		f := strings.Fields(line)
		if len(f) == 0 || !shellcmd.NameRe.MatchString(f[0]) {
			continue
		}
		l := proto.Launcher{Name: f[0]}
		rest := ""
		if len(line) > 26 {
			rest = line[26:]
		}
		if len(rest) > 40 {
			l.BaseURL = strings.TrimSpace(rest[:40])
			l.Model = strings.TrimSpace(rest[40:])
		} else {
			l.BaseURL = strings.TrimSpace(rest)
		}
		if l.BaseURL == "-" {
			l.BaseURL = ""
		}
		// Older shell helpers used display text for an unspecified model; it is not a model ID.
		if l.Model == "默认" { // i18n-ignore: legacy wire value, never displayed
			l.Model = ""
		}
		list = append(list, l)
	}
	return list
}

func (n *Node) launcherUsageWindows(ctx context.Context, params json.RawMessage) (any, error) {
	return n.quotaWindows().Snapshot(), nil
}

type launchersListParams struct {
	CacheOnly bool   `json:"cache_only"`
	Host      string `json:"host"`
	Refresh   bool   `json:"refresh"`
	Source    string `json:"source"`
}

func (n *Node) launchersList(ctx context.Context, params json.RawMessage) (any, error) {
	var p launchersListParams
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
	}
	if p.Source == proto.ExternalLauncherSource {
		return n.externalLauncherList(ctx, p.Refresh)
	}
	if p.Host != "" {
		// What a start in that host can run (the manager's New Agent and its starts, #8140): where it is an engine
		// runtime that runs only its own launchers, its providers and what starts elsewhere whatever the host.
		if h := n.exclusiveRuntime(withStartHost(ctx, p.Host)); h != nil {
			ls := n.withAgyProfileLaunchers(n.engineHostLaunchers(h))
			if withDesktop, added := n.withDesktopLauncher(ls); added {
				ls = withDesktop
			}
			if withApp, added := n.withCodexAppLauncher(ls); added {
				ls = withApp
			}
			return agentexec.LauncherListReply{Launchers: typedLaunchers(ls, n.driverRegistry), Host: p.Host, HostRuntime: true}, nil
		}
	}
	forced := p.Refresh
	cacheOnly := p.CacheOnly && !forced && p.Host == "" && p.Source == ""
	var ls []proto.Launcher
	var err error
	// An edited startup file clears at like an invalidation: that list is wrong, not just old.
	if cached, ok := mprobe.DefaultDiscovery.CachedForRequest(forced, cacheOnly, launcherRCStamp); ok {
		ls = cached
	}
	if ls == nil && !cacheOnly { // only a refresh, or no usable list yet, waits for the login shell
		ls, err = n.shellLaunchers(ctx, forced)
	} else if !cacheOnly { // an expired list is answered at once and read again in the background
		ls, _ = mprobe.DefaultDiscovery.CachedWithSettings(n.discoveryScan, launcherRCStamp, n.notifyLaunchersChanged)
	}
	// Ordinary pickers keep independently usable overlays when shell discovery fails, marking the reply partial.
	// Forced recovery reads retain the error: a partial catalog is not fresh evidence that an alias disappeared.
	shellListMissing := ls == nil
	ls = n.withAgyProfileLaunchers(ls)
	overlay := slices.ContainsFunc(ls, func(l proto.Launcher) bool { return l.Source == agyProfileSource })
	if bl := n.runtimes.launchers(); len(bl) > 0 {
		ls, overlay = n.withRuntimeQuotaScopes(n.runtimes.withShell(bl, ls)), true
	}
	if !cacheOnly { // Desktop executable discovery can run through the login shell.
		if withDesktop, added := n.withDesktopLauncher(ls); added {
			ls, overlay = withDesktop, true
		}
		if withApp, added := n.withCodexAppLauncher(ls); added {
			ls, overlay = withApp, true
		}
	}
	partial, err := agentexec.ResolveLauncherListOutcome(err, shellListMissing, forced, overlay)
	shell, rcFile := launcherShell()
	launchers := typedLaunchers(usagequota.LauncherQuotaScopes(cursor.WithAssistantCap(n.withManagedCodexReadonly(ls), n.cursorAssistantCapable()), realPath), n.driverRegistry)
	return agentexec.LauncherListReply{Launchers: launchers, Shell: shell, RCFile: rcFile, Host: p.Host, Partial: partial}, err
}

func (n *Node) launchersManaged(ctx context.Context, params json.RawMessage) (any, error) {
	var c struct {
		Launchers []proto.ManagedLauncher `json:"launchers"`
	}
	if err := json.Unmarshal(params, &c); err != nil {
		return nil, err
	}
	n.setManaged(c.Launchers)
	return map[string]any{"ok": true}, nil
}

func (n *Node) launchersCatalog(ctx context.Context, params json.RawMessage) (any, error) {
	var c struct {
		Launchers []proto.ManagedLauncher `json:"launchers"`
	}
	if err := json.Unmarshal(params, &c); err != nil {
		return nil, err
	}
	n.setCatalog(c.Launchers)
	return map[string]any{"ok": true}, nil
}

func (n *Node) launchersOwnService(ctx context.Context, params json.RawMessage) (any, error) {
	var a struct {
		Agent string `json:"agent"`
	}
	_ = json.Unmarshal(params, &a)
	return n.OwnService(ctx, a.Agent), nil
}

type launchersModelCheckParams struct {
	Configured   bool                      `json:"configured"`
	Host         string                    `json:"host"`
	Model        string                    `json:"model"`
	Name         string                    `json:"name"`
	Orchestrator *proto.OrchestratorConfig `json:"orchestrator"`
	Purpose      string                    `json:"purpose"`
	SessionID    string                    `json:"session_id"`
}

func (n *Node) launchersModelCheck(ctx context.Context, params json.RawMessage) (any, error) {
	var p launchersModelCheckParams
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
	}
	if err := n.runnableLauncher(ctx, p.Name, p.Configured); err != nil {
		return nil, err
	}
	probeCtx := withLauncherPurpose(withStartHost(ctx, p.Host), p.Purpose)
	roles := p.Orchestrator.Normalized()
	out := map[string]any{"agent": ""}
	if p.Model != "" || roles == nil {
		agent, err := n.launcherModelCheck(probeCtx, p.Name, p.Model)
		if err != nil {
			return nil, err
		}
		out["agent"] = agent
	}
	if roles != nil {
		checked, err := n.launcherOrchestratorCheck(probeCtx, p.Name, p.Model, p.SessionID, roles)
		if err != nil {
			return nil, err
		}
		out["orchestrator_checked"] = checked
	}
	return out, nil
}

func (n *Node) launchersZshrc(ctx context.Context, params json.RawMessage) (any, error) {
	return n.zshrcLaunchers()
}

type launchersShowParams struct {
	Name string `json:"name"`
}

func (n *Node) launchersShow(ctx context.Context, params json.RawMessage) (any, error) {
	var p launchersShowParams
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
	}
	def, err := n.launcherDefinition(ctx, p.Name)
	return map[string]any{"definition": def}, err
}

type launchersCheckParams struct {
	AssistantTurn bool   `json:"assistant_turn"`
	ConfigDir     string `json:"config_dir"`
	Conversation  string `json:"conversation"`
	Effort        string `json:"effort"`
	Host          string `json:"host"`
	Model         string `json:"model"`
	Name          string `json:"name"`
	Purpose       string `json:"purpose"`
	RefreshQuota  bool   `json:"refresh_quota"`
}

func (n *Node) launchersCheck(ctx context.Context, params json.RawMessage) (any, error) {
	var p launchersCheckParams
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
	}
	return n.launcherCheckWith(withLauncherPurpose(withStartHost(ctx, p.Host), p.Purpose), p.Name, launcherCheckOpts{model: p.Model,
		refreshQuota: p.RefreshQuota, assistantTurn: p.AssistantTurn, effort: p.Effort, conversation: p.Conversation, configDir: p.ConfigDir}), nil
}

type launcherClaudeAuthStatusParams struct {
	ConfigDir    string `json:"config_dir"`
	Conversation string `json:"conversation"`
	Name         string `json:"name"`
	Purpose      string `json:"purpose"`
}

func (n *Node) launcherClaudeAuthStatus(ctx context.Context, params json.RawMessage) (any, error) {
	var p launcherClaudeAuthStatusParams
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
	}
	return n.claudeAuthStatusWith(ctx, p.Name, claudeAuthOpts{purpose: p.Purpose, conversation: p.Conversation, configDir: p.ConfigDir})
}

type launchersRepairParams struct {
	Action string `json:"action"`
	Name   string `json:"name"`
}

func (n *Node) launchersRepair(ctx context.Context, params json.RawMessage) (any, error) {
	var p launchersRepairParams
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
	}
	if err := n.runnableLauncher(ctx, p.Name, false); err != nil {
		return nil, err
	}
	return n.launcherRepair(ctx, p.Name, p.Action)
}

type launchersProbeParams struct {
	Configured bool   `json:"configured"`
	Name       string `json:"name"`
}

func (n *Node) launchersProbe(ctx context.Context, params json.RawMessage) (any, error) {
	var p launchersProbeParams
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
	}
	if err := n.runnableLauncher(ctx, p.Name, p.Configured); err != nil {
		return nil, err
	}
	d, _ := n.launcherProbeCached(ctx, p.Name)
	return map[string]any{"detail": d}, nil
}

type launchersModelsParams struct {
	AgentType  string `json:"agent_type"`
	Configured bool   `json:"configured"`
	Host       string `json:"host"`
	Name       string `json:"name"`
	Purpose    string `json:"purpose"`
	Refresh    bool   `json:"refresh"`
}

func (n *Node) launchersModels(ctx context.Context, params json.RawMessage) (any, error) {
	var p launchersModelsParams
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
	}
	if proto.IsExternalLauncher(p.Name) {
		return n.externalLauncherModels(ctx, p.Name, p.Refresh)
	}
	if !p.Configured && p.AgentType == "" && !n.knownLauncher(ctx, p.Name) { // either: the hub vouches, from hub.json
		return nil, fmt.Errorf("unknown launcher %q", p.Name)
	}
	modelCtx := withLauncherPurpose(withStartHost(ctx, p.Host), p.Purpose) // in that host (#8140)
	res, err := n.launcherModels(modelCtx, p.Name, p.AgentType, p.Refresh)
	if err == nil && res.Agent == "codex" && n.terminalStartSpeedSupported(modelCtx, p.Name) {
		_, res.SupportsStartServiceTier = n.codexLauncher(modelCtx, p.Name)
	}
	return res, err
}

type launchersHttpParams struct {
	Configured bool           `json:"configured"`
	HTTP       *quota.Request `json:"http,omitempty"`
	Name       string         `json:"name"`
}

func (n *Node) launchersHttp(ctx context.Context, params json.RawMessage) (any, error) {
	var p launchersHttpParams
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
	}
	if err := n.runnableLauncher(ctx, p.Name, p.Configured); err != nil {
		return nil, err
	}
	return n.launcherHTTP(ctx, p.Name, p.HTTP)
}

func init() {
	nodeRequest("usage.windows", (*Node).launcherUsageWindows)
	nodeRequest("launchers.list", (*Node).launchersList)
	nodeRequest("launchers.managed", (*Node).launchersManaged)
	nodeRequest("launchers.catalog", (*Node).launchersCatalog)
	nodeRequest("launchers.own_service", (*Node).launchersOwnService)
	nodeRequest("launchers.model.check", (*Node).launchersModelCheck)
	nodeRequest("launchers.zshrc", (*Node).launchersZshrc)
	nodeRequest("launchers.show", (*Node).launchersShow)
	nodeRequest("launchers.check", (*Node).launchersCheck)
	nodeRequest("claude.auth_status", (*Node).launcherClaudeAuthStatus)
	nodeRequest("launchers.repair", (*Node).launchersRepair)
	nodeRequest("launchers.probe", (*Node).launchersProbe)
	nodeRequest("launchers.models", (*Node).launchersModels)
	nodeRequest("launchers.http", (*Node).launchersHttp)
}
