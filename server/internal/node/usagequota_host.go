package node

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/quota"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/usagedir"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota/orchestrator"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	mprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
	"github.com/nwverse/persona/server/internal/node/netdiag"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// quotaWindows binds the other owners' results and process effects through the
// frozen Sources/Ports seams, then hands them to the owner holder. The holder
// owns single initialization, path binding and all quota-window state; the
// root never reads or writes the owner's fields directly.
func (n *Node) quotaWindows() *orchestrator.Windows {
	return n.usageWindows.Get(n.quotaSources(), n.quotaPorts(), n.home, n.dir, writeNodePluginFile, n.quotaLogf)
}

func (n *Node) quotaLogf(format string, args ...any) {
	if n.logger != nil {
		n.logger.Printf(format, args...)
	}
}

func (n *Node) quotaSources() orchestrator.Sources {
	sources := orchestrator.NewSources(
		n.usageCodexHomesReadable, // codexHomes
		n.beginUsageCodexScan,     // beginCodexScan
		nil,                       // codexHomeReadable (homes are filtered by codexHomes)
		n.usageClaudeDirs,         // claudeDirs
		n.usageClaudeProcessDirs,  // claudeProcessDirs
		n.claudeConfigPathForDir,  // claudeConfigPath
		n.claudeStreamLocalPlan,   // claudeStreamPlan
		n.usageAgyLaunchers,       // usageLaunchers
		n.cachedLaunchers,         // cachedLaunchers
		func() []proto.Launcher { return n.withAgyProfileLaunchers(nil) }, // profileLaunchers
		n.runtimeLaunchers, // runtimeLaunchers
		func() *agentexec.Registry { return n.driverRegistry }, // driverRegistry
		n.cursorActiveSince, // cursorActiveSince
		n.usageDirReadable,  // dirReadable
		func(id string) (map[string]string, error) { return enabledAgyProfileEnv(n.home, id) }, // profileEnv
		n.builtinAgyExecutable, // builtinAgyPath
		n.trackAgyProfileCall,  // trackProfileCall
		func(token any) bool {
			h, ok := token.(*runtimeConn)
			return ok && runtimeConnClosed(h)
		}, // hostClosed
		probeLocalAgyUserStatus,                                 // localAgyStatus
		func() []string { return desktopSeedEnv(os.Environ()) }, // seedEnv
		realPath, // realPath
	)
	return sources
}

func (n *Node) claudeProbeSettings(dir string) []byte {
	s := map[string]any{"disableAllHooks": true}
	if dir != "" {
		if own, err := readLauncherSettings(filepath.Join(dir, "settings.json"), dir, n.home); err == nil {
			nodekit.KeepGuestSettings(s, own, sessionassistant.GuestSettingsKeys)
		}
	}
	b, err := json.Marshal(s)
	if err != nil {
		return []byte(`{"disableAllHooks":true}`)
	}
	return b
}

func (n *Node) quotaPorts() orchestrator.Ports {
	ports := orchestrator.NewPorts(
		interactiveShell,               // interactiveShell
		loginShell,                     // loginShell
		scriptPath,                     // scriptPath
		nodeassistant.CommandInProfile, // commandInProfile
		powerShellQuote,                // powerShellQuote
		localShellArgs,                 // localShellArgs
		writeTempFile,                  // writeTempFile
		killGroupOnCancel,              // killGroupOnCancel
		msysCmdLine,                    // msysCmdLine
		n.claudeProbeSettings,          // claudeSettings
		func(ctx context.Context, dir string, env []string, args []string, end bool) (*exec.Cmd, error) {
			if claudeUsageCommand != nil {
				return claudeUsageCommand(ctx, dir, env, args, end)
			}
			return nil, nil
		}, // claudeCommand
		codexUsageProxyEnv,     // codexProxyEnv
		n.startCodexAppSession, // startCodexApp
		readAgyWrapperGemini,   // agyWrapperGemini
	)
	return ports
}

func (n *Node) usageDirReadable(dir string) bool {
	_, ok := n.dirReadable(dir, time.Now().Add(n.dirProbes.ListBudget()))
	return ok
}

func (n *Node) cursorActiveSince(since time.Time) bool {
	if n.runtimes == nil {
		return false
	}
	return slices.ContainsFunc(n.runtimes.appendSessions(nil), func(s proto.Session) bool {
		return strings.EqualFold(s.Agent, "cursor") && (s.Status == proto.StatusWorking || s.UpdatedAt.After(since))
	})
}

func (n *Node) runtimeLaunchers() []proto.Launcher {
	if n.runtimes == nil {
		return nil
	}
	return n.runtimes.launchers()
}

// readableUsageCodexHomes filters unreachable homes with the index budget.
func (n *Node) readableUsageCodexHomes(homes []string) []string {
	if n.codices == nil || len(homes) == 0 {
		return homes
	}
	deadline := time.Now().Add(n.codexHomeListBudget())
	out := make([]string, 0, len(homes))
	for _, home := range homes {
		if n.codexHomeReadable(home, deadline) {
			out = append(out, home)
		}
	}
	return out
}

// usageCodexHomesReadable returns the known default and registered Codex homes after filtering.
func (n *Node) usageCodexHomesReadable() []string {
	return n.readableUsageCodexHomes(n.usageCodexHomes())
}

// usageCodexHomes are the default and registered Codex homes.
func (n *Node) usageCodexHomes() []string {
	homes := []string{n.codexHome()}
	if r := n.codices; r != nil {
		r.mu.Lock()
		for _, h := range r.config.Homes {
			if h != "" && !usagequota.ContainsString(homes, h) {
				homes = append(homes, h)
			}
		}
		r.mu.Unlock()
	}
	return homes
}

type usageCodexScan struct {
	facts *rolloutRound
}

func (n *Node) beginUsageCodexScan() orchestrator.CodexScan {
	pass := newListRound()
	pass.rollouts.readHomesOf(n)
	return &usageCodexScan{facts: pass.rollouts}
}

func (s *usageCodexScan) Rollouts(home string) []orchestrator.CodexRolloutFile {
	list, _ := rolloutsIn(home, s.facts)
	out := make([]orchestrator.CodexRolloutFile, 0, len(list))
	for _, r := range list {
		out = append(out, orchestrator.NewCodexRolloutFile(r.path, r.mtime))
	}
	return out
}

// usageClaudeDirs lists existing Claude Code config directories to poll,
// deduplicated by real path.
func (n *Node) usageClaudeDirs() []string {
	resolve := n.claudeDirsOwner().DirResolver()
	seen := map[string]bool{}
	var out []string
	for _, dir := range n.claudeDirsOwner().ConfigDirs() {
		if dir == "" {
			continue
		}
		if real, err := resolve(dir); err == nil && !seen[real] {
			seen[real] = true
			out = append(out, dir)
		}
	}
	return out
}

func (n *Node) usageClaudeProcessDirs() []string {
	return n.claudeDirsOwner().PIDDirs()
}

// claudeConfigPathForDir resolves the .claude.json path for a discovered Claude config directory when enriching a
// single unnamed status-line drop.
func (n *Node) claudeConfigPathForDir(dir string) string {
	if dir == "" {
		return ""
	}
	defaultUserDir := realPath(filepath.Join(n.home, ".claude"))
	if realPath(dir) != defaultUserDir {
		return usagequota.ClaudeGlobalConfigPath(n.home, dir)
	}
	defaultFile := usagequota.ClaudeGlobalConfigPath(n.home, "")
	explicitFile := usagequota.ClaudeGlobalConfigPath(n.home, dir)
	if n.explicitPlainClaudeDefaultDir(defaultUserDir) {
		return explicitFile
	}
	hasDefault := codexdiscovery.IsRegularFile(defaultFile)
	hasExplicit := codexdiscovery.IsRegularFile(explicitFile)
	if hasExplicit {
		if hasDefault {
			return ""
		}
		return explicitFile
	}
	if n.hasExplicitClaudeDefaultProfile(defaultUserDir) {
		if hasDefault {
			return ""
		}
		return explicitFile
	}
	return defaultFile
}

func (n *Node) explicitPlainClaudeDefaultDir(defaultUserDir string) bool {
	matchesDefault := func(raw string) bool {
		raw = strings.TrimSpace(raw)
		if raw == "" || raw == "default" {
			return false
		}
		return realPath(proto.ExpandHome(raw, n.home)) == defaultUserDir
	}
	if n.sessionScope != nil && matchesDefault(n.sessionScope.claude) {
		return true
	}
	if matchesDefault(os.Getenv("CLAUDE_CONFIG_DIR")) {
		return true
	}
	if d := n.claudeStartDir.Load(); d != nil && matchesDefault(*d) {
		return true
	}
	return false
}

func (n *Node) hasExplicitClaudeDefaultProfile(defaultUserDir string) bool {
	matchesDefault := func(raw string) bool {
		raw = strings.TrimSpace(raw)
		if raw == "" || raw == "default" {
			return false
		}
		return realPath(proto.ExpandHome(raw, n.home)) == defaultUserDir
	}
	if n.state != nil {
		for _, dir := range n.state.ConfigDirs() {
			if matchesDefault(dir) {
				return true
			}
		}
	}
	explicit, pids := n.claudeDirsOwner().DefaultProfileDirs()
	for _, dir := range append(append([]string(nil), explicit...), pids...) {
		if matchesDefault(dir) {
			return true
		}
	}
	for _, l := range n.managed.Entries() {
		for _, kv := range launcherEnvVars(l.Env) {
			if kv[0] == "CLAUDE_CONFIG_DIR" && matchesDefault(kv[1]) {
				return true
			}
		}
	}
	return false
}

func (n *Node) claudeStreamLocalPlan(launcher, configDir string) orchestrator.ClaudeLocalPlan {
	if n.sessionScope != nil {
		return orchestrator.ReadClaudeLocalPlan(usagequota.ClaudeGlobalConfigPath(n.home, n.sessionScope.claude))
	}
	if configDir == "default" {
		return orchestrator.ReadClaudeLocalPlan(usagequota.ClaudeGlobalConfigPath(n.home, ""))
	}
	if configDir != "" {
		expanded := proto.ExpandHome(configDir, n.home)
		if !filepath.IsAbs(expanded) {
			return orchestrator.ClaudeLocalPlan{}
		}
		return orchestrator.ReadClaudeLocalPlan(usagequota.ClaudeGlobalConfigPath(n.home, expanded))
	}
	if launcher == "" {
		return orchestrator.ClaudeLocalPlan{}
	}
	profileDir := n.profiles().ConfigDir(launcher, "")
	if !filepath.IsAbs(profileDir) {
		return orchestrator.ClaudeLocalPlan{}
	}
	return orchestrator.ReadClaudeLocalPlan(usagequota.ClaudeGlobalConfigPath(n.home, profileDir))
}

// usageAgyLaunchers uses the existing launcher discovery. A cached list without wrappers needs no background shell scan.
func (n *Node) usageAgyLaunchers(ctx context.Context) ([]proto.Launcher, map[string]string) {
	_, _, _, cached, scripts, _ := mprobe.DefaultDiscovery.AgySnapshot() // the list and the scripts of one scan
	if cached == nil {
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		list, _ := n.launchers(ctx)
		_, _, _, _, scripts, _ = mprobe.DefaultDiscovery.AgySnapshot()
		return list, scripts
	}
	for _, l := range cached {
		if usagequota.IsAgyWrapperLauncher(l) {
			return n.cachedLaunchers(), scripts
		}
	}
	return n.withAgyProfileLaunchers(nil), scripts
}

// probeLocalAgyUserStatus is the root process/HTTP binding for the built-in
// Antigravity identity backfill; the quota owner keeps the decision.
func probeLocalAgyUserStatus(ctx context.Context, origin orchestrator.AgyOrigin) (usagequota.AgyIdentity, bool) {
	procs, err := agyListProcs(ctx)
	if err != nil || procs[origin.Worker()].cmd != agyAgent || !procUnder(procs, origin.Worker(), origin.Companion()) {
		return usagequota.AgyIdentity{}, false
	}
	for pid, process := range procs {
		if pid != origin.Worker() && process.cmd == agyAgent && procUnder(procs, pid, origin.Companion()) {
			return usagequota.AgyIdentity{}, false
		}
	}
	token := agyServerToken(ctx, origin.Worker())
	client := quota.NativeHTTPClient()
	for _, l := range agyListeners(ctx, origin.Worker()) {
		if ctx.Err() != nil {
			break
		}
		if l.pid != origin.Worker() || l.addr != "127.0.0.1" {
			continue
		}
		if us, ok := quota.QueryUserStatusPort(ctx, client, l.port, token); ok {
			return usagequota.AgyIdentity{
				Name: us.Name, Plan: us.Plan, AccountKey: usagequota.AgyAccountKey(us.Email),
			}, true
		}
	}
	return usagequota.AgyIdentity{}, false
}

// readAgyWrapperGemini is the ~/.gemini the agy processes below pid use (usagedir.GeminiBelow); "" where it cannot be told.
func readAgyWrapperGemini(ctx context.Context, pid int) string {
	procs, err := listProcs(ctx)
	if err != nil {
		return ""
	}
	parents, names := map[int]int{}, map[int]string{}
	for p, info := range procs {
		parents[p], names[p] = info.ppid, info.cmd
	}
	args := func(p int) []byte {
		raw, _ := os.ReadFile(filepath.Join("/proc", strconv.Itoa(p), "cmdline")) // macOS: procEnvBytes starts with it
		return raw
	}
	return usagedir.GeminiBelow(pid, parents, names, args, procEnvBytes, agyRootsMaxProcs)
}

func codexUsageProxyEnv(ctx context.Context) []string {
	if netdiag.HasExplicitProxyEnv(os.Environ()) {
		return nil
	}
	return withShellProxyEnv(ctx, withSystemProxyEnv(ctx, nil))
}

type codexAppSessionAdapter struct {
	app *codexStdio
}

func (a codexAppSessionAdapter) Call(ctx context.Context, method string, params any, out any) error {
	if a.app == nil {
		return errors.New("codex app session unavailable")
	}
	return a.app.call(ctx, method, params, out)
}

func (a codexAppSessionAdapter) Close() error {
	a.app.close()
	return nil
}

func (n *Node) startCodexAppSession(ctx context.Context, cli, home, tempDir string, env []string) (orchestrator.CodexAppSession, error) {
	app, err := startCodexStdioWithEnv(ctx, cli, home, tempDir, env)
	if err != nil {
		return nil, err
	}
	return codexAppSessionAdapter{app: app}, nil
}

// WithUsageWindowClock replaces the clock used by one refresh's scans and stored sample time.
func WithUsageWindowClock(now func() time.Time) NodeOption {
	return func(n *Node) {
		n.usageWindows.SetClock(now)
	}
}

// WithCodexUsageCLI sets the lookup before Codex app-server reads. Nil disables probes.
func WithCodexUsageCLI(lookup func() (string, error)) NodeOption {
	return func(n *Node) { n.quotaWindows().SetCodexCLI(lookup) }
}

func init() { nodeRPC("usage.windows.refresh", (*Node).usageWindowsRefresh) }

func (n *Node) usageWindowsRefresh(ctx context.Context, _ struct{}) (proto.UsageSnapshot, error) {
	snapshot, err := n.quotaWindows().ManualRefresh(ctx)
	return snapshot, err
}

func (n *Node) usageRuntimeReport(h *runtimeConn) orchestrator.RuntimeReport {
	h.mu.Lock()
	defer h.mu.Unlock()
	return orchestrator.NewRuntimeReport(h.hello.Runtime, h.daemon != "", h.builtinAgy, h.localAgy, h.pid, maps.Clone(h.agyACPPIDs))
}

// SystemCodexUsageCLI prefers the machine's Codex CLI and falls back to the Desktop bundle.
func SystemCodexUsageCLI() (string, error) {
	if cli, err := agentExecutable("codex"); err == nil {
		return cli, nil
	}
	return codexAppCLI()
}

// claudeUsageCommand is a test seam overriding the Claude usage probe
// subprocess; production leaves it nil and uses the login-shell builder.
var claudeUsageCommand orchestrator.ClaudeUsageCommand
