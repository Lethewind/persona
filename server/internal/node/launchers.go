package node

import (
	"bufio"
	"cmp"
	"context"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/cursor"
	"golang.org/x/sync/singleflight"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

// How long a launcher list read from the login shell is fresh (#19132): a read sources the user's rc files, seconds on some
// machines (PERSONA_LAUNCHER_SCAN=1 lets an rc file skip what launchers do not need). An edited startup file (launcherRCFiles,
// checked every launcherRCCheck), a refresh or invalidateLauncherCache reads it again; a failure keeps it launcherRetry.
const (
	launcherListTTL = 10 * time.Minute
	launcherRCCheck = time.Minute
	launcherRetry   = time.Minute
)

var launcherCache struct {
	sync.Mutex
	at          time.Time
	failed      bool      // at is when a read failed and the last list was kept (lastLaunchers): fresh launcherRetry
	rc          string    // launcherRCStamp when the list read at rcAt was read
	rcAt        time.Time // the read rc belongs to: compared only while at is still that read's
	rcChecked   time.Time // when rc was last compared with the files
	list        []proto.Launcher
	generation  uint64             // incremented whenever a discovery publishes a new list
	lookups     uint64             // incremented by a changed list, a re-read of a wrong one and a refresh: agentExecutable's misses stand while it does
	invalidated uint64             // incremented when local PATH/config changes invalidate cached discovery
	fetch       singleflight.Group // concurrent asks share the login shell's result, including failure
	fetching    bool               // a background refresh (cachedLaunchers) is running
	// codex: how each Codex launcher runs (codex_start.go), its words as the shell would run them.
	codex map[string][]string
	// codexAliases distinguishes configured aliases from the plain PATH/bundled launchers, even when their argv matches.
	codexAliases map[string]bool
	// settings: the --settings a Claude alias or wrapper script supplies (launcher_settings.go).
	settings map[string]string
	// scripts: where each wrapper script on PATH is (pathlaunchers.go).
	scripts map[string]string
	// agyEnvs: static literal env overrides of discovered Antigravity wrappers eligible for isolated ACP channels.
	agyEnvs map[string]map[string]string
	// agyBin: resolved canonical agy executable path from login-shell PATH discovery.
	agyBin string
}

func discoveredAgyWrapperEnv(name string) (map[string]string, bool) {
	if name == "" {
		return nil, false
	}
	launcherCache.Lock()
	env, ok := launcherCache.agyEnvs[name]
	if ok {
		env = mapsClone(env)
	}
	launcherCache.Unlock()
	if !ok || len(env) == 0 {
		return nil, false
	}
	return env, true
}

func hasDiscoveredAgyWrapperEnv(name string) bool {
	if name == "" {
		return false
	}
	launcherCache.Lock()
	env, ok := launcherCache.agyEnvs[name]
	launcherCache.Unlock()
	return ok && len(env) > 0
}

// invalidateLauncherCache clears cached shell/PATH launcher discovery after local environment
// changes (such as node.configure updating extra_path) so the next launchers.list re-scans.
func invalidateLauncherCache() {
	launcherCache.Lock()
	launcherCache.at = time.Time{}
	launcherCache.failed = false
	launcherCache.invalidated++
	launcherCache.Unlock()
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
PATH="$PATH:$HOME/.local/bin:/opt/homebrew/bin:/usr/local/bin"
if [ -n "$ZSH_VERSION" ]; then whence -p codex 2>/dev/null; else command -v codex 2>/dev/null; fi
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
// A forced refresh requires a discovery newer than the one visible when the request arrived, and reports
// a failed scan even when an older list exists.
func (n *Node) launchers(ctx context.Context, refresh ...bool) ([]proto.Launcher, error) {
	list, err := n.shellLaunchers(ctx, refresh...)
	return n.withAgyProfileLaunchers(list), err
}

func (n *Node) shellLaunchers(ctx context.Context, refresh ...bool) ([]proto.Launcher, error) {
	forced := len(refresh) > 0 && refresh[0]
	launcherCache.Lock()
	observed := launcherCache.generation
	cached := launcherCache.list
	fresh := launcherListFreshLocked(time.Now())
	launcherCache.Unlock()
	if !forced && fresh && cached != nil {
		return cached, nil
	}

	type discovery struct {
		list        []proto.Launcher
		generation  uint64
		invalidated uint64
		published   bool
	}
	read := func() (any, error) {
		// A scan may have completed between the initial cache read and entry into the group.
		launcherCache.Lock()
		inv := launcherCache.invalidated
		current := discovery{list: launcherCache.list, generation: launcherCache.generation, invalidated: inv, published: true}
		fresh := launcherListFreshLocked(time.Now())
		wrong := launcherCache.at.IsZero() // invalidated or made wrong by an rc edit: the login shell may now find more
		launcherCache.Unlock()
		if current.list != nil && fresh && (current.generation != observed || !forced) {
			return current, nil
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// Only a scan that has started outlives its caller. It can still populate the cache for a later ask.
		scanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
		defer cancel()
		rc := launcherRCStamp() // before the read: an edit during it reads again
		out, err := scanLaunchersFunc(scanCtx)
		if err != nil {
			return nil, err
		}
		list, codex, settings, scripts, agyEnvs := mergeLaunchersWithAgyEnv(string(out))
		aliases := codexAliasNames(string(out))
		launcherCache.Lock()
		published := launcherCache.invalidated == inv
		if published {
			if wrong || !reflect.DeepEqual(launcherCache.list, list) { // an unchanged background read keeps the misses
				launcherCache.lookups++
			}
			launcherCache.at, launcherCache.list, launcherCache.codex, launcherCache.settings = time.Now(), list, codex, settings
			launcherCache.failed, launcherCache.rc = false, rc
			launcherCache.rcAt, launcherCache.rcChecked = launcherCache.at, launcherCache.at
			launcherCache.codexAliases = aliases
			launcherCache.scripts = scripts
			launcherCache.agyEnvs = agyEnvs
			launcherCache.agyBin = discoveredAgyBin(string(out))
			launcherCache.generation++
		}
		current = discovery{list: list, generation: launcherCache.generation, invalidated: inv, published: published}
		launcherCache.Unlock()
		return current, nil
	}
	entered, _ := ctx.Value(launcherFetchObserverKey{}).(func())
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		result := launcherCache.fetch.DoChan("shell", read)
		if entered != nil {
			entered()
			entered = nil
		}
		shared := <-result
		if err := shared.Err; err != nil {
			if canceled := ctx.Err(); canceled != nil {
				return nil, canceled
			}
			if err == context.Canceled || err == context.DeadlineExceeded {
				// The group's leader was canceled before starting a scan. A live caller can still start one.
				continue
			}
			if forced {
				return nil, err
			}
			return lastLaunchers(err)
		}
		got := shared.Val.(discovery)
		// An invalidation that raced with the shared scan makes pre-invalidation output stale, and an ordinary cache hit
		// shared through the group cannot satisfy a forced request for newer data: both read again.
		launcherCache.Lock()
		accept := got.published && got.invalidated == launcherCache.invalidated && (!forced || got.generation != observed)
		if accept && forced { // a refresh looks again for what the login shell missed, also through another's read
			launcherCache.lookups++
		}
		launcherCache.Unlock()
		if accept {
			return got.list, nil
		}
	}
}

var scanLaunchersFunc = func(ctx context.Context) ([]byte, error) {
	return scanLaunchers(ctx, "PERSONA_LAUNCHER_SCAN=1")
}

func scanLaunchers(ctx context.Context, env ...string) ([]byte, error) {
	began := time.Now()
	script := launcherScript
	if runtime.GOOS == "windows" {
		script = powerShellLauncherScript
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
	killGroupOnCancel(cmd)
	return cmd.Output()
}

// lastLaunchers answers a failed read of the login shell (launchers): the last list, kept for launcherRetry so the
// next try is not on every ask while a slow shell stays slow; the error only when there has been no list yet.
func lastLaunchers(failed error) ([]proto.Launcher, error) {
	launcherCache.Lock()
	defer launcherCache.Unlock()
	if launcherCache.list == nil {
		return nil, failed
	}
	log.Printf("node: %v; keeping the last %d launchers", failed, len(launcherCache.list))
	launcherCache.at, launcherCache.failed = time.Now(), true
	return launcherCache.list, nil
}

// launcherListFreshLocked: the cached list may be answered at now without reading the login shell (launcherListTTL,
// launcherRetry after a failed read), and none of the shell's startup files changed since it was read (compared every
// launcherRCCheck at most, before the TTL: a changed one clears at, so even an expired list waits for the read). Called with
// launcherCache held.
func launcherListFreshLocked(now time.Time) bool {
	if !launcherCache.failed && launcherCache.rcAt.Equal(launcherCache.at) && now.Sub(launcherCache.rcChecked) >= launcherRCCheck {
		launcherCache.rcChecked = now
		if launcherRCStamp() != launcherCache.rc {
			launcherCache.at = time.Time{}
			return false
		}
	}
	ttl := launcherListTTL
	if launcherCache.failed {
		ttl = launcherRetry
	}
	return now.Sub(launcherCache.at) < ttl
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

func mergeLaunchersWithAgyEnv(out string) (list []proto.Launcher, codex map[string][]string, settings, scripts map[string]string, agyEnvs map[string]map[string]string) {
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
	if strings.TrimSpace(claudePath) != "" && !slices.ContainsFunc(list, func(l proto.Launcher) bool { return l.Agent != agyAgent }) {
		list = append(list, proto.Launcher{Name: "claude", DisplayName: "Claude Code"})
	}
	codex = map[string][]string{}
	ls, words := parseCodexAliases(aliases)
	codexWord := ""
	_, helperCodex := helperRows["codex"]
	if strings.TrimSpace(codexPath) != "" {
		codexWord = "codex"
	} else if !taken["codex"] && !helperCodex {
		codexWord = bundledCodexCLI() // the ChatGPT app's own, by its path: the shell would not find it
	}
	if codexWord != "" && words["codex"] == nil && !slices.ContainsFunc(list, func(l proto.Launcher) bool { return l.Name == "codex" }) {
		list = append(list, proto.Launcher{Name: "codex", Agent: "codex", Source: "zshrc", DisplayName: "Codex", PromptOptional: true, RunHere: true})
		codex["codex"] = []string{codexWord}
	}
	for _, l := range ls {
		if _, listed := helperRows[l.Name]; !listed {
			list = append(list, l)
			codex[l.Name] = words[l.Name]
		}
	}
	for _, l := range pathList {
		if _, listed := helperRows[l.Name]; l.Agent == "codex" && !listed {
			codex[l.Name] = []string{scripts[l.Name]}
		}
	}
	if _, listed := helperRows["omp"]; strings.TrimSpace(ompPath) != "" && !listed && codex["omp"] == nil {
		list = append(list, proto.Launcher{Name: "omp", Agent: "omp", Source: "zshrc", DisplayName: "Oh My Pi"})
	}
	for _, bin := range []struct{ name, agent, displayName, path string }{
		{"pi", piAgent, "", piPath},
		{"cursor", cursorAgent, "Cursor", cursorPath},
		{"agy", agyAgent, "Antigravity CLI", agyPath},
	} {
		if _, listed := helperRows[bin.name]; strings.TrimSpace(bin.path) != "" && !listed && codex[bin.name] == nil {
			l := proto.Launcher{Name: bin.name, Agent: bin.agent, Source: "zshrc",
				DisplayName: bin.displayName, RuntimeFallback: bin.agent == agyAgent && !taken[bin.name], RunHere: bin.agent == agyAgent}
			if bin.agent == cursorAgent {
				l.PermissionModes = cursor.ECursorACPPermissionModes
			}
			list = append(list, l)
			if bin.agent == agyAgent && taken[bin.name] {
				if proxyEnv, ok := parseAgyProxyShellOverride(aliases, agyFuncDef); ok {
					agyEnvs[agyAgent] = proxyEnv
				}
			}
		}
	}
	agyAliases, agyAliasEnvs := parseAgyAliases(aliases)
	for _, l := range agyAliases {
		if !slices.ContainsFunc(list, func(existing proto.Launcher) bool { return existing.Name == l.Name }) {
			list = append(list, l)
			if env, ok := agyAliasEnvs[l.Name]; ok && !taken[agyAgent] {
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
		codex[agyRemoteCLILauncher] == nil &&
		!slices.ContainsFunc(list, func(existing proto.Launcher) bool { return existing.Name == agyRemoteCLILauncher }) {
		list = append(list, proto.Launcher{Name: agyRemoteCLILauncher, Agent: agyAgent, Source: "zshrc",
			DisplayName: agyRemoteCLIDisplayName, RemoteAgent: true, RunHere: true})
	}
	return list, codex, settings, scripts, agyEnvs
}

func discoveredAgyBin(out string) string {
	body, _ := launcherOutput(out)
	parts := strings.SplitN(body, "\x1d", 9)
	if len(parts) < 8 {
		return ""
	}
	return strings.TrimSpace(parts[7])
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
	list, _ := n.cachedLaunchersWithSettings()
	return n.withAgyProfileLaunchers(list)
}

func (n *Node) cachedLaunchersWithSettings() ([]proto.Launcher, map[string]string) {
	launcherCache.Lock()
	defer launcherCache.Unlock()
	if (launcherCache.list == nil || !launcherListFreshLocked(time.Now())) && !launcherCache.fetching {
		launcherCache.fetching = true
		old := launcherCache.list
		go func() {
			list, err := n.shellLaunchers(context.Background())
			if err == nil && n.peer != nil && !reflect.DeepEqual(old, list) { // whoever got the old list asks again
				_ = n.peer.Notify("launchers.changed", map[string]any{})
			}
			launcherCache.Lock()
			launcherCache.fetching = false
			launcherCache.Unlock()
		}()
	}
	return launcherCache.list, maps.Clone(launcherCache.settings)
}

// inferLauncher names the launcher of a claude Persona did not start (typed in a terminal), from its canonical
// --settings file path (when uniquely matched to a discovered wrapper launcher) or from the endpoint, model, and
// config directory the scan saw in its environment. It returns "" when the launcher is unknown or ambiguous.
func (n *Node) inferLauncher(id string) string {
	env, ok := n.sessionEnv(id)
	if !ok {
		return ""
	}
	cached, cachedSettings := n.cachedLaunchersWithSettings()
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
	profile := claudeTranscriptProfile(n.claudeTranscript(id, true))
	if profile == "" || sameScopePath(profile, filepath.Join(n.home, ".claude")) {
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
	n.managed.mu.Lock()
	if n.managed.infer == nil && len(n.managed.byID) > 0 {
		n.managed.infer = buildManagedInferLaunchers(n.managed.byID)
	}
	out := n.managed.infer
	n.managed.mu.Unlock()
	return out
}

func buildManagedInferLaunchers(byID map[string]proto.ManagedLauncher) []proto.Launcher {
	if len(byID) == 0 {
		return nil
	}
	home := userHome()
	out := make([]proto.Launcher, 0, len(byID))
	for _, l := range byID {
		if a := l.AgentType(); a != "" && a != "claude" {
			continue
		}
		pm, _ := providerModel(l, l.Model)
		out = append(out, proto.Launcher{
			Name:      l.Name,
			BaseURL:   managedBaseURL(l),
			Model:     sdkModel(l, l.Model, pm),
			ConfigDir: literalConfigDir(providerEnv(l, "", "", false)["CLAUDE_CONFIG_DIR"], home),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// literalConfigDir resolves a literal CLAUDE_CONFIG_DIR value from a launcher definition (expanding a leading
// $HOME, ${HOME} or ~ against home). Returns "" when the value still depends on shell expansion (other
// variables or command substitution).
func literalConfigDir(v, home string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	rest := v
	for _, h := range []string{"${HOME}", "$HOME"} {
		if v == h || strings.HasPrefix(v, h+"/") {
			rest = v[len(h):]
			break
		}
	}
	if strings.ContainsAny(rest, "$`") {
		return ""
	}
	p := shellPath(v, home)
	if p == "" {
		return ""
	}
	return filepath.Clean(p)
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

// parseAliasLaunchers reads launcherScript's alias records and keeps the aliases that start claude: after the
// variables set in front of it (`A=1 B=2 claude …`), through env / command / exec / noglob, by path or not, with
// `export A=1;` before it in the same alias. Their gateway and model come from ANTHROPIC_BASE_URL and ANTHROPIC_MODEL
// (or --model). Codex's are parseCodexAliases'. Sorted by name: the shell keeps no order. settings: the ones that
// bring their own --settings, by name (launcher_settings.go).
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
		if l, s, ok := aliasLauncher(words[1 : len(words)-1]); ok {
			l.Name = name
			list = append(list, l)
			if s != "" {
				settings[name] = s
			}
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	return list, settings
}

// parseCodexAliases keeps the aliases that run Codex: `export` statements and one codex command (through env /
// command / exec / noglob, with variables set in front). How each runs is its words for codex-start: the variables,
// then the command and its arguments. Its model is -m / --model or -c model=…; an alias that does more (`cd x && codex`)
// is left out.
func parseCodexAliases(out string) ([]proto.Launcher, map[string][]string) {
	var list []proto.Launcher
	words := map[string][]string{}
	for _, rec := range strings.Split(out, "\x1e") {
		w := strings.Split(rec, "\x1f")
		if len(w) < 2 || !shellcmd.NameRe.MatchString(w[0]) {
			continue
		}
		argv, model, ok := codexAliasArgv(w[1 : len(w)-1])
		if !ok {
			continue
		}
		scope := quotaProfileScope("codex", literalConfigDir(envValue(argv, "CODEX_HOME"), userHome()))
		list = append(list, proto.Launcher{Name: w[0], Model: model, Agent: "codex", Source: "zshrc", PromptOptional: true, RunHere: true,
			QuotaScope: scope, ReadonlyUnsupported: codexReadonlyConflict(argv)})
		words[w[0]] = argv
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	return list, words
}

// parseAgyAliases lists aliases that expand to an interactive agy command, optionally preceded by exports.
func parseAgyAliases(out string) ([]proto.Launcher, map[string]map[string]string) {
	var list []proto.Launcher
	envs := map[string]map[string]string{}
	for _, rec := range strings.Split(out, "\x1e") {
		fields := strings.Split(rec, "\x1f")
		name := fields[0]
		if len(fields) < 2 || name == agyAgent || !shellcmd.NameRe.MatchString(name) {
			continue
		}
		args, env, envUnknown, ok := agyAliasArgs(fields[1 : len(fields)-1])
		if ok {
			w := wrapper{agent: agyAgent, env: env, args: args, envUnknown: envUnknown}
			list = append(list, proto.Launcher{Name: name, Agent: agyAgent, Model: w.model(), Source: "zshrc",
				RunHere: true, RemoteAgent: slices.Contains(args, agyRemoteAgentFlag)})
			if chEnv, ok := agyWrapperChannelEnv(w); ok {
				envs[name] = chEnv
			}
		}
	}
	slices.SortFunc(list, func(a, b proto.Launcher) int { return strings.Compare(a.Name, b.Name) })
	return list, envs
}

// agyAliasArgs accepts exports followed by a single agy command so arguments appended to the alias reach agy.
func agyAliasArgs(words []string) ([]string, map[string]string, bool, bool) {
	env := map[string]string{}
	envUnknown := false
	for len(words) > 0 && words[0] == "export" {
		end := slices.Index(words, ";")
		if end < 2 || slices.ContainsFunc(words[1:end], func(w string) bool {
			return !shellcmd.AssignRe.MatchString(w) && !shellcmd.NameRe.MatchString(w)
		}) {
			return nil, nil, false, false
		}
		for _, w := range words[1:end] {
			if k, v, ok := strings.Cut(w, "="); ok {
				env[k] = v
			} else {
				envUnknown = true
			}
		}
		words = words[end+1:]
	}
	if slices.ContainsFunc(words, func(w string) bool {
		return slices.Contains([]string{";", "&&", "||", "|", "|&", "&"}, w)
	}) {
		return nil, nil, false, false
	}
	words = normalizeWrapperEnv(words)
	i, reset := shellcmd.CommandEnvironment(words, env)
	if i < 0 || filepath.Base(words[i]) != agyAgent || !fixedAgyArgs(words[i+1:], false) {
		return nil, nil, false, false
	}
	return words[i+1:], env, envUnknown || reset || envOptions(words[:i]), true
}

// codexAliasArgv reads an alias's words as one codex command; ok false when it is anything else.
func codexAliasArgv(words []string) (argv []string, model string, ok bool) {
	var exported []string
	found := false
	for len(words) > 0 {
		end := len(words)
		for i, w := range words {
			if w == ";" || w == "&&" || w == "||" || w == "|" || w == "&" {
				end = i
				break
			}
		}
		cmd := words[:end]
		if end < len(words) {
			words = words[end+1:]
		} else {
			words = nil
		}
		if len(cmd) == 0 {
			continue
		}
		if cmd[0] == "export" {
			for _, w := range cmd[1:] {
				if shellcmd.AssignRe.MatchString(w) {
					exported = append(exported, w)
				}
			}
			continue
		}
		if found {
			return nil, "", false // more than one command
		}
		env := map[string]string{}
		i := shellcmd.CommandIndex(cmd, env)
		if i < 0 || filepath.Base(cmd[i]) != "codex" {
			return nil, "", false
		}
		found = true
		argv = append([]string(nil), exported...)
		for _, w := range cmd[:i] {
			if shellcmd.AssignRe.MatchString(w) {
				argv = append(argv, w)
			}
		}
		argv = append(argv, cmd[i:]...)
		for j := i + 1; j < len(cmd); j++ {
			switch {
			case (cmd[j] == "-m" || cmd[j] == "--model") && j+1 < len(cmd):
				model = cmd[j+1]
			case strings.HasPrefix(cmd[j], "--model="):
				model = strings.TrimPrefix(cmd[j], "--model=")
			case (cmd[j] == "-c" || cmd[j] == "--config") && j+1 < len(cmd) && strings.HasPrefix(cmd[j+1], "model="):
				model = strings.Trim(strings.TrimPrefix(cmd[j+1], "model="), `"'`)
			}
		}
	}
	return argv, model, found
}

// aliasLauncher finds the claude command in an alias's words and what it is started with; settings is its own
// --settings (the last one, as Claude Code takes it), "" for none: launcher_settings.go.
func aliasLauncher(words []string) (l proto.Launcher, settings string, ok bool) {
	exported := map[string]string{}
	for len(words) > 0 {
		end := len(words)
		for i, w := range words {
			if w == ";" || w == "&&" || w == "||" || w == "|" || w == "&" {
				end = i
				break
			}
		}
		cmd := words[:end]
		if end < len(words) {
			words = words[end+1:]
		} else {
			words = nil
		}
		if len(cmd) > 0 && cmd[0] == "export" {
			for _, w := range cmd[1:] {
				if k, v, ok := strings.Cut(w, "="); ok && shellcmd.AssignRe.MatchString(w) {
					exported[k] = v
				}
			}
			continue
		}
		env := map[string]string{}
		for k, v := range exported {
			env[k] = v
		}
		i := shellcmd.CommandIndex(cmd, env)
		if i < 0 {
			continue
		}
		if filepath.Base(cmd[i]) != "claude" {
			continue
		}
		l = proto.Launcher{
			BaseURL:   env["ANTHROPIC_BASE_URL"],
			Model:     env["ANTHROPIC_MODEL"],
			ConfigDir: literalConfigDir(env["CLAUDE_CONFIG_DIR"], userHome()),
			Source:    "zshrc",
		}
		for j := i + 1; j < len(cmd); j++ {
			if cmd[j] == "--model" && j+1 < len(cmd) && l.Model == "" {
				l.Model = cmd[j+1]
			} else if m, ok := strings.CutPrefix(cmd[j], "--model="); ok && l.Model == "" {
				l.Model = m
			}
			if cmd[j] == "--settings" && j+1 < len(cmd) {
				settings = cmd[j+1]
			} else if s, ok := strings.CutPrefix(cmd[j], "--settings="); ok {
				settings = s
			}
		}
		return l, settings, true
	}
	return proto.Launcher{}, "", false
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
