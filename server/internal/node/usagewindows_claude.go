package node

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	// Embed IANA time zones so /usage reset lines parse on platforms without a system zone database.
	_ "time/tzdata"

	"golang.org/x/sync/errgroup"

	"github.com/nwverse/persona/server/internal/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/proto"
)

// Claude Code subscription usage via the local CLI (#12412, docs/server/usage-windows.md).
//
// Persona never reads Claude's OAuth tokens or calls /api/oauth/usage directly. Instead, in a bounded background poll
// (mirroring usagewindows_codex.go), the node invokes the computer's built-in `claude` launcher through the user's
// login shell (so shell functions, aliases, and PATH wrappers match what the user runs) without sending a model
// request:
//
//   1. Preferred: stream-json control protocol (`initialize`, then `get_usage` with `skip_behaviors: true`), which
//      returns structured JSON (`rate_limits_available`, `subscription_type`, `five_hour`, `seven_day`, `model_scoped`,
//      `limits[]`) with RFC 3339 timestamps.
//   2. Fallback: `claude -p /usage --output-format json --verbose` when the CLI rejects `get_usage` as unsupported or
//      reports `rate_limits_available: true` with no windows (for example `rate_limits: null` in a fresh process),
//      reading `usage_report.rate_limits` first and falling back to `/usage`'s printed text.
//
// Each probe's claude signs in the way one started in that directory does: the settings it passes carry that
// directory's own sign-in vocabulary (`guestSettingsKeys` of its `settings.json`: the `env` a launcher keeps its
// gateway, proxy and certificates in, its login keys and model), because `--setting-sources ""` leaves them out
// (#25907). A directory that keeps its routing there otherwise answered no windows and fell back to the default
// credential store while a live session of that launcher used the same directory.
//
// Each config directory is probed at most once per claudeUsageMinInterval, and after the first poll only when Claude
// Code was active in that directory or a previously observed window has reset. A directory that answered no windows is
// re-read only at the usagequota.ClaudeIdleBackoff interval even while it is active: activity there cannot make a probe that cannot sign
// in succeed, and a round costs one process per directory. A fresh status-line file (`usage/claude*.json`) still wins
// over a CLI reading for the same account.

const (
	claudeUsagePollParallel = 4
	claudeUsagePollTimeout  = 45 * time.Second // each CLI invocation, covering slow login shells and launcher wrappers
	claudeUsageExitGrace    = 5 * time.Second  // for the control probe's claude to exit on end of input (about 0.5 s)
	claudeUsageMinInterval  = 5 * time.Minute  // minimum interval between probes for one config dir
	claudeUsagePrefix       = "claude-cli:"
	claudeUsageBeginMarker  = "__PERSONA_CLAUDE_USAGE_BEGIN__"
	claudeUsageEndMarker    = "__PERSONA_CLAUDE_USAGE_END__"
)

var (
	// claudeUsageCommand builds the subprocess that runs the built-in `claude` launcher for one probe; swapped in tests.
	claudeUsageCommand = defaultClaudeUsageCommand

	// claudeUsageNow provides the current time; swapped in tests.
	claudeUsageNow = time.Now

	errClaudeControlUnsupported = errors.New("claude control get_usage unsupported")
)

type claudeUsageProbe struct {
	at              time.Time
	hasWindows      bool
	nextReset       time.Time
	noPrintFallback bool
}

// usageWindowClaudeDirs lists existing Claude Code config directories to poll, deduplicated by real path.
func (n *Node) usageWindowClaudeDirs() []string {
	resolve := n.claudeDirResolver()
	seen := map[string]bool{}
	var out []string
	for _, dir := range n.claudeConfigDirs() {
		if dir == "" {
			continue
		}
		// Starting Claude elsewhere would create an unused config directory or stall on an unreadable mount.
		if real, err := resolve(dir); err == nil && !seen[real] {
			seen[real] = true
			out = append(out, dir)
		}
	}
	return out
}

// collectClaudeCLIUsage polls each eligible Claude config directory outside the usageWin lock and returns updated
// probe timestamps alongside any collected accounts written into found.
func (n *Node) collectClaudeCLIUsage(ctx context.Context, dirs []string, prevProbes map[string]claudeUsageProbe, found map[string]proto.UsageNodeAccount) map[string]claudeUsageProbe {
	if len(dirs) == 0 || ctx.Err() != nil {
		return nil
	}
	now := claudeUsageNow().UTC()
	singleDirStatusFresh := len(dirs) == 1 && hasFreshClaudeStatusFile(found, now)

	type target struct {
		dir             string
		real            string
		noPrintFallback bool
	}
	var targets []target
	for _, dir := range dirs {
		real := realPath(dir)
		prev, seen := prevProbes[real]
		active := seen && n.claudeDirActiveSince(dir, real, prev.at)
		if !shouldProbeClaudeDir(now, prev, seen, active, singleDirStatusFresh) {
			continue
		}
		targets = append(targets, target{dir: dir, real: real, noPrintFallback: prev.noPrintFallback})
	}
	if len(targets) == 0 {
		return nil
	}
	defaultUserDir := realPath(filepath.Join(n.home, ".claude"))
	inheritedConfigDir := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR"))
	inheritedIsDefault := inheritedConfigDir != "" && realPath(proto.ExpandHome(inheritedConfigDir, n.home)) == defaultUserDir

	type probeResult struct {
		real    string
		account proto.UsageNodeAccount
		probe   claudeUsageProbe
		ran     bool
	}
	results := make([]probeResult, len(targets))
	var reads errgroup.Group
	reads.SetLimit(claudeUsagePollParallel)
	for i, t := range targets {
		if ctx.Err() != nil {
			break
		}
		reads.Go(func() error {
			configDir := ""
			if t.real != defaultUserDir || inheritedIsDefault {
				configDir = t.dir
			}
			env := claudeUsageEnv(configDir)
			// The directory's own settings, not the env's: a default ~/.claude probed with CLAUDE_CONFIG_DIR unset is
			// still read from its own settings.json.
			settings := claudeUsageSettings(t.dir, n.home)
			acct, ok, modelTurn := readClaudeCLIUsage(ctx, configDir, env, settings, !t.noPrintFallback)
			if ctx.Err() != nil {
				return nil // canceled by disable/shutdown; do not record a probe timestamp
			}
			// When it finished: the probe's own claude writes in the directory (its sessions/<pid>.json, removed again as
			// it exits), and taken as activity since a start time that made every directory look active at the next
			// round, so each was probed every claudeUsageMinInterval for good (#19447).
			finishedAt := claudeUsageNow().UTC()
			res := probeResult{
				real: t.real,
				ran:  true,
				probe: claudeUsageProbe{
					at:              finishedAt,
					hasWindows:      ok && len(acct.Windows) > 0,
					nextReset:       earliestWindowReset(acct.Windows),
					noPrintFallback: t.noPrintFallback || modelTurn,
				},
			}
			if ok && len(acct.Windows) > 0 {
				local := readClaudeLocalPlan(claudeGlobalConfigPath(n.home, configDir))
				applyClaudeLocalPlan(&acct, local)
				source := claudeUsagePrefix + codexUsageKey(t.real)
				res.account = proto.UsageNodeAccount{UsageAccount: acct, AccountKey: local.accountKey, SourceKey: source}
			}
			results[i] = res
			return nil
		})
	}
	_ = reads.Wait()

	updates := map[string]claudeUsageProbe{}
	for _, res := range results {
		if !res.ran {
			continue
		}
		updates[res.real] = res.probe
		if len(res.account.Windows) > 0 {
			found[res.account.SourceKey] = res.account
		}
	}
	return updates
}

func shouldProbeClaudeDir(now time.Time, prev claudeUsageProbe, seen, active, singleDirStatusFresh bool) bool {
	return usagequota.ShouldProbeClaudeDir(now, prev.at, prev.hasWindows, prev.nextReset, seen, active, singleDirStatusFresh)
}

func hasFreshClaudeStatusFile(found map[string]proto.UsageNodeAccount, now time.Time) bool {
	return usagequota.HasFreshClaudeStatusFile(found, now)
}

func earliestWindowReset(wins []proto.UsageWindow) time.Time {
	return usagequota.EarliestReset(wins)
}

var claudeActiveRealPath = realPath

// claudeDirActiveSince reports whether Claude Code is currently running in real or modified its local activity files
// (history.jsonl, sessions/, projects/) after since.
func (n *Node) claudeDirActiveSince(dir, real string, since time.Time) bool {
	if d := n.cdirs; d != nil {
		d.mu.Lock()
		var pidDirs []string
		for _, pidDir := range d.byPID {
			if pidDir != "" {
				pidDirs = append(pidDirs, pidDir)
			}
		}
		d.mu.Unlock()
		for _, pidDir := range pidDirs {
			if claudeActiveRealPath(proto.ExpandHome(pidDir, n.home)) == real {
				return true
			}
		}
	}
	if _, ok := n.dirReadable(dir, time.Now().Add(n.dirProbes.ListBudget())); !ok {
		return false
	}
	if st, err := os.Stat(filepath.Join(dir, "history.jsonl")); err == nil && st.ModTime().After(since) {
		return true
	}
	for _, sub := range []string{"sessions", "projects"} {
		p := filepath.Join(dir, sub)
		if st, err := os.Stat(p); err == nil && st.ModTime().After(since) {
			return true
		}
		entries, err := os.ReadDir(p)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if info, err := e.Info(); err == nil && info.ModTime().After(since) {
				return true
			}
		}
	}
	return false
}

// claudeUsageEnv builds the subprocess environment for probing configDir ("" means the default ~/.claude directory).
//
// On macOS, Claude Code derives the Keychain service name from CLAUDE_CONFIG_DIR whenever that variable is set, so
// explicitly setting CLAUDE_CONFIG_DIR=~/.claude misses the default Keychain login. Keep CLAUDE_CONFIG_DIR unset for
// the default ~/.claude directory unless the node's own inherited CLAUDE_CONFIG_DIR points at that same directory.
func claudeUsageEnv(configDir string) []string {
	env := withoutEnv(desktopSeedEnv(os.Environ()), []string{
		"CLAUDECODE",
		"CLAUDE_CODE_ENTRYPOINT",
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC",
		"CLAUDE_CONFIG_DIR",
	})
	if configDir != "" {
		env = append(env, "CLAUDE_CONFIG_DIR="+configDir)
	}
	return env
}

// claudeUsageSettings is the --settings JSON the probe's claude gets for the config directory dir: hooks off, since a
// background poll runs none, plus the sign-in vocabulary of that directory's own settings.json (guestSettingsKeys: its
// env, login keys and model, env merged by name). `--setting-sources ""` keeps the rest of that file out and always
// leaves flag settings in, so what a launcher keeps its routing in reaches this claude without its hooks, plugins,
// permissions or status line reaching the poll (#25907, #3862, docs/lessons/agents.md). A missing or malformed file
// changes nothing beyond hooks off, the way Claude Code starts without it too. The caller writes the result 0600 and
// never into argv: that env can hold a launcher's token.
func claudeUsageSettings(dir, home string) []byte {
	s := map[string]any{"disableAllHooks": true}
	if dir != "" {
		if own, err := readLauncherSettings(filepath.Join(dir, "settings.json"), dir, home); err == nil {
			keepGuestSettings(s, own)
		}
	}
	b, err := json.Marshal(s)
	if err != nil { // only a value json cannot render: hooks off alone then
		return []byte(`{"disableAllHooks":true}`)
	}
	return b
}

// claudeUsageShellScript builds the interactive login-shell command that runs the built-in `claude` launcher (matching
// shell functions, aliases, and PATH wrappers) with explicit CLAUDE_CONFIG_DIR handling and output framing markers.
func claudeUsageShellScript(configDir string, withEndMarker bool) string {
	var b strings.Builder
	b.WriteString("builtin printf '\\n" + claudeUsageBeginMarker + "\\n'; ")
	if configDir == "" {
		b.WriteString("unset CLAUDE_CONFIG_DIR; ")
	} else {
		b.WriteString("export CLAUDE_CONFIG_DIR=" + scriptPath(configDir) + "; ")
	}
	b.WriteString(`claude "$@"`)
	if withEndMarker {
		b.WriteString("; __persona_rc=$?; builtin printf '\\n" + claudeUsageEndMarker + "\\n'; exit $__persona_rc")
	}
	return b.String()
}

func defaultClaudeUsageCommand(ctx context.Context, configDir string, env []string, args []string, withEndMarker bool) (*exec.Cmd, error) {
	shell, err := interactiveShell()
	if err != nil {
		return nil, err
	}
	script := claudeUsageShellScript(configDir, withEndMarker)
	cmd := exec.CommandContext(ctx, shell, append([]string{"-ic", script, "persona"}, args...)...)
	if runtime.GOOS == "windows" {
		command := commandInProfile("& 'claude'", configDir, powerShellQuote) + localShellArgs(args)
		if withEndMarker {
			command += "; $personaUsageExit = $LASTEXITCODE; [Console]::Out.WriteLine(" + powerShellQuote("\n"+claudeUsageEndMarker+"\n") + "); $global:LASTEXITCODE = $personaUsageExit"
		}
		cmd = loginShell(ctx, command)
	}
	cmd.Env = env
	return cmd, nil
}

// readClaudeCLIUsage reads Claude Code's subscription windows from the structured stream-json `get_usage` control
// request, falling back to `claude -p /usage --output-format json --verbose` when the CLI rejects `get_usage` as
// unsupported or reports `rate_limits_available: true` with no windows (for example `rate_limits: null` in a fresh
// process). Each subprocess step gets its own claudeUsagePollTimeout derived from ctx so slow wrappers can complete
// both steps while disable/shutdown cancels immediately. settings is claudeUsageSettings of that directory.
func readClaudeCLIUsage(ctx context.Context, configDir string, env []string, settings []byte, allowPrintFallback bool) (proto.UsageAccount, bool, bool) {
	ctrlCtx, cancelCtrl := context.WithTimeout(ctx, claudeUsagePollTimeout)
	acct, available, err := readClaudeControlUsage(ctrlCtx, configDir, env, settings)
	cancelCtrl()
	fallbackPlan := acct.Plan
	if err == nil {
		if !available {
			return proto.UsageAccount{}, false, false
		}
		if len(acct.Windows) > 0 {
			return acct, true, false
		}
		if !allowPrintFallback || ctx.Err() != nil {
			return proto.UsageAccount{}, false, false
		}
	} else if !allowPrintFallback || !errors.Is(err, errClaudeControlUnsupported) || ctx.Err() != nil {
		return proto.UsageAccount{}, false, false
	}
	printCtx, cancelPrint := context.WithTimeout(ctx, claudeUsagePollTimeout)
	defer cancelPrint()
	printAcct, ok, modelTurn := readClaudePrintUsage(printCtx, configDir, env, settings)
	if ok && printAcct.Plan == "" && fallbackPlan != "" {
		printAcct.Plan = fallbackPlan
		printAcct.Name = claudeAccountName(fallbackPlan)
	}
	return printAcct, ok, modelTurn
}

func readClaudeControlUsage(ctx context.Context, configDir string, env []string, settings []byte) (proto.UsageAccount, bool, error) {
	tmp, err := os.MkdirTemp("", "persona-claude-usage-")
	if err != nil {
		return proto.UsageAccount{}, false, err
	}
	defer os.RemoveAll(tmp)
	settingsPath, err := writeTempFile(tmp, "settings.json", string(settings))
	if err != nil {
		return proto.UsageAccount{}, false, err
	}

	cmd, err := claudeUsageCommand(ctx, configDir, env, []string{
		"-p",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--verbose",
		"--tools", "",
		"--strict-mcp-config",
		"--setting-sources", "",
		"--settings", settingsPath,
		"--no-session-persistence",
	}, false)
	if err != nil {
		return proto.UsageAccount{}, false, err
	}
	cmd.Dir = tmp
	killGroupOnCancel(cmd)
	msysCmdLine(cmd)
	in, err := cmd.StdinPipe()
	if err != nil {
		return proto.UsageAccount{}, false, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return proto.UsageAccount{}, false, err
	}
	stopGroup := cmd.Cancel
	cmd.Cancel = sync.OnceValue(func() error {
		_ = in.Close()
		_ = out.Close()
		if err := stopGroup(); err != nil && cmd.Process != nil {
			return cmd.Process.Kill()
		}
		return nil
	})
	if err := cmd.Start(); err != nil {
		return proto.UsageAccount{}, false, err
	}
	defer func() {
		// The end of its input ends Claude Code, which then removes its sessions/<pid>.json and key file. Killed at once,
		// it left both behind, a pair per probe in each config directory every few minutes (#19447): the group is killed
		// only when it has not closed its output within claudeUsageExitGrace, or at once when ctx ends.
		_ = in.Close()
		closed := make(chan struct{})
		go func() { _, _ = io.Copy(io.Discard, out); close(closed) }()
		select {
		case <-closed:
		case <-time.After(claudeUsageExitGrace):
		case <-ctx.Done():
		}
		_ = cmd.Cancel()
		_ = cmd.Wait()
	}()

	reader := bufio.NewReaderSize(out, 1<<20)
	initSub, err := sendClaudeControl(in, reader, "1", map[string]any{"subtype": "initialize"})
	if err != nil {
		if ctx.Err() != nil {
			return proto.UsageAccount{}, false, ctx.Err()
		}
		return proto.UsageAccount{}, false, err
	}
	var initInfo struct {
		Account *struct {
			SubscriptionType string `json:"subscriptionType"`
		} `json:"account"`
	}
	_ = json.Unmarshal(initSub, &initInfo)
	initPlan := ""
	if initInfo.Account != nil {
		initPlan = initInfo.Account.SubscriptionType
	}

	usageRaw, err := sendClaudeControl(in, reader, "2", map[string]any{"subtype": "get_usage", "skip_behaviors": true})
	if err != nil {
		if ctx.Err() != nil {
			return proto.UsageAccount{}, false, ctx.Err()
		}
		return proto.UsageAccount{Plan: normalizeClaudePlan(initPlan)}, false, err
	}
	acct, available, ok := parseClaudeGetUsage(usageRaw, initPlan, claudeUsageNow().UTC())
	if !ok {
		return proto.UsageAccount{}, false, errors.New("unexpected claude get_usage response")
	}
	return acct, available, nil
}

func sendClaudeControl(in io.Writer, reader *bufio.Reader, reqID string, req map[string]any) (json.RawMessage, error) {
	payload, err := json.Marshal(map[string]any{
		"type":       "control_request",
		"request_id": reqID,
		"request":    req,
	})
	if err != nil {
		return nil, err
	}
	if _, err := in.Write(append(payload, '\n')); err != nil {
		return nil, err
	}
	for {
		line, readErr := reader.ReadBytes('\n')
		line = bytes.TrimSpace(line)
		if len(line) > 0 && line[0] == '{' {
			var env struct {
				Type     string `json:"type"`
				Response struct {
					Subtype   string          `json:"subtype"`
					RequestID string          `json:"request_id"`
					Response  json.RawMessage `json:"response"`
					Error     string          `json:"error"`
				} `json:"response"`
			}
			if json.Unmarshal(line, &env) == nil && env.Type == "control_response" && env.Response.RequestID == reqID {
				if env.Response.Subtype != "success" {
					msg := strings.ToLower(env.Response.Error)
					if strings.Contains(msg, "unsupported") || strings.Contains(msg, "unknown") || strings.Contains(msg, "not supported") {
						return nil, fmt.Errorf("%w: %s", errClaudeControlUnsupported, env.Response.Error)
					}
					return nil, errors.New(env.Response.Error)
				}
				return env.Response.Response, nil
			}
		}
		if readErr != nil {
			return nil, readErr
		}
	}
}

func parseClaudeGetUsage(data []byte, fallbackPlan string, now time.Time) (acct proto.UsageAccount, available, ok bool) {
	return usagequota.ParseClaudeGetUsage(data, fallbackPlan, now)
}

var (
	// claudeLocalPlanMaxBytes caps .claude.json reads (swapped in tests to exercise oversized files).
	claudeLocalPlanMaxBytes int64 = 32 << 20 // .claude.json also stores per-project state and caches

	claudeLocalPlanCacheMu sync.Mutex
	claudeLocalPlanCache   = map[string]claudeLocalPlanEntry{}
)

// claudeLocalPlan is the non-secret subscription tier and hashed account key read from Claude Code's local global
// config (.claude.json).
type claudeLocalPlan struct {
	plan            string
	fromDisplayName bool
	accountKey      string
}

type claudeLocalPlanEntry struct {
	info os.FileInfo
	plan claudeLocalPlan
}

// claudeGlobalConfigPath returns the path to Claude Code's non-secret global config (.claude.json) for configDir
// ("" means the default ~/.claude profile, whose global config lives at ~/.claude.json).
func claudeGlobalConfigPath(home, configDir string) string {
	return usagequota.ClaudeGlobalConfigPath(home, configDir)
}

// claudeConfigPathForDir resolves the .claude.json path for a discovered Claude config directory dir when enriching
// a single unnamed status-line drop. For non-default directories it always returns <dir>/.claude.json. For the
// default ~/.claude directory, Claude Code uses ~/.claude.json when CLAUDE_CONFIG_DIR is unset and
// ~/.claude/.claude.json when CLAUDE_CONFIG_DIR=~/.claude is set explicitly (fork_resume_test.go):
//   - If plain Claude on this node is explicitly pinned to CLAUDE_CONFIG_DIR=~/.claude (via session scope, inherited
//     CLAUDE_CONFIG_DIR, or claude_start_dir), return ~/.claude/.claude.json.
//   - Otherwise, if both ~/.claude.json and ~/.claude/.claude.json exist (or another explicit default-path profile is
//     recorded via launchers/sessions/cdirs alongside ~/.claude.json), two distinct profiles share ~/.claude so an
//     unnamed drop is ambiguous: return "" instead of guessing.
//   - If only ~/.claude/.claude.json exists, return ~/.claude/.claude.json; otherwise return ~/.claude.json.
func (n *Node) claudeConfigPathForDir(dir string) string {
	if dir == "" {
		return ""
	}
	defaultUserDir := realPath(filepath.Join(n.home, ".claude"))
	if realPath(dir) != defaultUserDir {
		return claudeGlobalConfigPath(n.home, dir)
	}
	defaultFile := claudeGlobalConfigPath(n.home, "")
	explicitFile := claudeGlobalConfigPath(n.home, dir)
	if n.explicitPlainClaudeDefaultDir(defaultUserDir) {
		return explicitFile
	}
	hasDefault := isRegularFile(defaultFile)
	hasExplicit := isRegularFile(explicitFile)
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
		n.state.mu.Lock()
		for _, s := range n.state.Sessions {
			if matchesDefault(s.ConfigDir) {
				n.state.mu.Unlock()
				return true
			}
		}
		n.state.mu.Unlock()
	}
	if d := n.cdirs; d != nil {
		d.mu.Lock()
		for _, dir := range d.explicit {
			if matchesDefault(dir) {
				d.mu.Unlock()
				return true
			}
		}
		for _, dir := range d.byPID {
			if matchesDefault(dir) {
				d.mu.Unlock()
				return true
			}
		}
		d.mu.Unlock()
	}
	n.managed.mu.Lock()
	for id, l := range n.managed.byID {
		if l.Withheld {
			if pulled, ok := n.managed.full[id]; ok && pulled.Rev == l.Rev {
				l = pulled
			}
		}
		for _, kv := range launcherEnvVars(l.Env) {
			if kv[0] == "CLAUDE_CONFIG_DIR" && matchesDefault(kv[1]) {
				n.managed.mu.Unlock()
				return true
			}
		}
	}
	n.managed.mu.Unlock()
	return false
}

// readClaudeLocalPlan reads non-secret subscription tier and opaque account UUID metadata from Claude Code's local
// .claude.json oauthAccount block without reading any credentials, tokens, or emails. The raw account UUID is hashed
// immediately into an opaque SHA-256 AccountKey. Missing, unreadable, oversized, or malformed files degrade silently.
func readClaudeLocalPlan(path string) claudeLocalPlan {
	if path == "" {
		return claudeLocalPlan{}
	}
	maxBytes := claudeLocalPlanMaxBytes
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() <= 0 || st.Size() > maxBytes {
		return claudeLocalPlan{}
	}
	claudeLocalPlanCacheMu.Lock()
	if cached, ok := claudeLocalPlanCache[path]; ok &&
		os.SameFile(cached.info, st) &&
		cached.info.Size() == st.Size() &&
		cached.info.ModTime().Equal(st.ModTime()) {
		claudeLocalPlanCacheMu.Unlock()
		return cached.plan
	}
	claudeLocalPlanCacheMu.Unlock()

	f, err := os.Open(path)
	if err != nil {
		return claudeLocalPlan{}
	}
	data, readErr := io.ReadAll(io.LimitReader(f, maxBytes+1))
	_ = f.Close()
	if readErr != nil || int64(len(data)) > maxBytes {
		return claudeLocalPlan{}
	}
	plan := parseClaudeLocalPlan(data)

	claudeLocalPlanCacheMu.Lock()
	if len(claudeLocalPlanCache) > 64 {
		clear(claudeLocalPlanCache)
	}
	claudeLocalPlanCache[path] = claudeLocalPlanEntry{info: st, plan: plan}
	claudeLocalPlanCacheMu.Unlock()
	return plan
}

// parseClaudeLocalPlan extracts the non-secret subscription tier and opaque hashed account key from .claude.json bytes.
func parseClaudeLocalPlan(data []byte) claudeLocalPlan {
	p := usagequota.ParseClaudeLocalPlan(data)
	return claudeLocalPlan{plan: p.Plan, fromDisplayName: p.FromDisplayName, accountKey: p.AccountKey}
}

// applyClaudeLocalPlan fills or refines a Claude UsageAccount's Plan and Name from non-secret local config metadata.
// An explicit planDisplayName (e.g. "Ultra") or a more specific tier within the same family (e.g. "max 20x" over "max")
// updates the account's plan and display name, without downgrading an already more specific same-family tier.
func applyClaudeLocalPlan(acct *proto.UsageAccount, local claudeLocalPlan) {
	usagequota.ApplyClaudeLocalPlan(acct, local.plan, local.fromDisplayName, local.accountKey)
}

func normalizeClaudePlan(raw string) string {
	return usagequota.NormalizeClaudePlan(raw)
}

func claudeAccountName(plan string) string {
	return usagequota.ClaudeAccountName(plan)
}

func readClaudePrintUsage(ctx context.Context, configDir string, env []string, settings []byte) (proto.UsageAccount, bool, bool) {
	tmp, err := os.MkdirTemp("", "persona-claude-usage-")
	if err != nil {
		return proto.UsageAccount{}, false, false
	}
	defer os.RemoveAll(tmp)
	settingsPath, err := writeTempFile(tmp, "settings.json", string(settings))
	if err != nil {
		return proto.UsageAccount{}, false, false
	}

	cmd, err := claudeUsageCommand(ctx, configDir, env, []string{
		"-p", "/usage",
		"--output-format", "json",
		"--verbose",
		"--tools", "",
		"--strict-mcp-config",
		"--setting-sources", "",
		"--settings", settingsPath,
		"--no-session-persistence",
	}, true)
	if err != nil {
		return proto.UsageAccount{}, false, false
	}
	cmd.Dir = tmp
	cmd.Stdin = nil
	killGroupOnCancel(cmd)
	msysCmdLine(cmd)
	out, _ := cmd.Output()
	if ctx.Err() != nil {
		return proto.UsageAccount{}, false, false
	}
	out = extractClaudeUsageOutput(out)
	if len(out) == 0 {
		return proto.UsageAccount{}, false, false
	}
	return parseClaudePrintUsage(out, claudeUsageNow().UTC())
}

// extractClaudeUsageOutput strips interactive login-shell rc banners and exit lines outside our framing markers.
func extractClaudeUsageOutput(data []byte) []byte {
	return usagequota.ExtractClaudeUsageOutput(data)
}

// parseClaudePrintUsage reads the output of `claude -p /usage --output-format json --verbose`: structured
// `usage_report.rate_limits` first, then the `result` text, and finally plain stdout if not JSON.
// If the output indicates a billed model turn ran (an assistant `message` or nonzero API cost/duration), it rejects
// the response and reports modelTurn=true so the caller stops using the `-p /usage` fallback for that directory.
func parseClaudePrintUsage(data []byte, now time.Time) (acct proto.UsageAccount, ok bool, modelTurn bool) {
	return usagequota.ParseClaudePrintUsage(data, now)
}
