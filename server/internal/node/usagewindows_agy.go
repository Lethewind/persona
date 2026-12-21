package node

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/nwverse/persona/server/internal/agentexec/agy"
	"github.com/nwverse/persona/server/internal/agentexec/agy/profile"
	"github.com/nwverse/persona/server/internal/agentexec/agy/quota"
	"github.com/nwverse/persona/server/internal/agentexec/agy/usagedir"
	"github.com/nwverse/persona/server/internal/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	agyStatusTimeout     = 1500 * time.Millisecond
	agyStatusCacheTTL    = 5 * time.Minute
	agyUsageMinInterval  = 5 * time.Minute
	agyUsageErrorBackoff = 30 * time.Minute
	agyUsageProbeTimeout = 25 * time.Second
	// agyUsageCLITimeout bounds `agy usage --json` (about 4 s on agy 1.5.24) inside agyUsageProbeTimeout.
	agyUsageCLITimeout     = 15 * time.Second
	agyUsageCLIOutputLimit = 1 << 20
	// agyUsageCLIRetry is how long a wrapper whose agy lacks `usage` is read through ACP alone before trying again, so
	// an upgrade is noticed within a day. A launcher whose usage-only read gave no quota while its source read did is
	// read on its source for as long.
	agyUsageCLIRetry = 24 * time.Hour
	// agyWrapperIdentityTTL is how long a wrapper's account from GetUserStatus labels its `usage --json` readings.
	agyWrapperIdentityTTL = 6 * time.Hour
	// agyWrapperIdentityRetry is how long a failed account read waits before the next ACP start.
	agyWrapperIdentityRetry = agyUsageErrorBackoff
	agyUsageParallel        = 3
	agyUsagePrefix          = "agy-launcher:"
)

var (
	agyLocalUserStatus = probeLocalAgyUserStatus
	agyUsageProbeFunc  = probeAgyWrapperUsage
	agyUsageCLIProbe   = probeAgyWrapperUsageCLI
	agyUsageACPProbe   = probeAgyWrapperUsageACP
	agyWrapperGeminiOf = readAgyWrapperGemini
	agyUsageNow        = time.Now
)

type agyUsageProbe struct {
	next   time.Time
	failed bool
}

type agyUsageLauncher struct {
	name       string
	path       string
	profileID  string
	profileEnv map[string]string
	// usageRoot is the folder of usage-only directories (usagedir.Folder in the node's data directory), "" for none.
	usageRoot string
	// gemini is the ~/.gemini this launcher's agy uses when it is known: a profile's, or the one a wrapper's agy
	// process was seen with in its last ACP probe. "" reads the quota where the launcher's agy would anyway.
	gemini string
}

func (l agyUsageLauncher) sourceKey() string {
	if l.profileID != "" {
		return agyProfileScope(l.profileID)
	}
	return proto.AgyLauncherUsageSource(l.name)
}

func agyWrapperStateKey(launcher agyUsageLauncher) string {
	return launcher.name + "\x00" + launcher.path
}

// isAgyWrapperLauncher: a per-account agy wrapper the usage poller asks through `<launcher> usage --json` or
// `<launcher> acp`. A remote-agent
// launcher is none: `agy acp` takes no --remote-agent, and the built-in remote row is no command of its own.
func isAgyWrapperLauncher(l proto.Launcher) bool {
	return l.Agent == agyAgent && l.Name != "" && l.Name != agyAgent && !l.RemoteAgent && (l.Source == "path" || l.Source == "zshrc")
}

// agyUsageLaunchers uses the existing launcher discovery. A cached list without wrappers needs no background shell scan.
func (n *Node) agyUsageLaunchers(ctx context.Context) []proto.Launcher {
	launcherCache.Lock()
	cached := launcherCache.list
	launcherCache.Unlock()
	if cached == nil {
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		list, _ := n.launchers(ctx)
		return list
	}
	for _, l := range cached {
		if isAgyWrapperLauncher(l) {
			return n.cachedLaunchers()
		}
	}
	return n.withAgyProfileLaunchers(nil)
}

// collectAgyWrapperUsage polls due wrappers outside the usage lock. Empty or failed reads back off, invalidate cached
// wrapper identity, and retain the last sample. Manual refreshes bypass interval/backoff throttling and re-verify
// wrapper identities via ACP GetUserStatus. Scheduled rounds that observe distinct Antigravity AccountKeys sharing
// identical non-empty timed window ResetsAt values (to the second) run at most one bounded ACP recheck pass.
func (n *Node) collectAgyWrapperUsage(
	ctx context.Context,
	previous map[string]agyUsageProbe,
	existing map[string]proto.UsageNodeAccount,
	found map[string]proto.UsageNodeAccount,
	mode usageRefreshMode,
) map[string]agyUsageProbe {
	if ctx.Err() != nil {
		return nil
	}
	launchers := n.agyUsageLaunchers(ctx)
	if len(launchers) == 0 || ctx.Err() != nil {
		return nil
	}
	launcherCache.Lock()
	scripts := maps.Clone(launcherCache.scripts)
	launcherCache.Unlock()

	force := mode == usageRefreshManual
	now := agyUsageNow()
	usageRoot := ""
	if n.dir != "" {
		usageRoot = filepath.Join(n.dir, usagedir.Folder)
		usagedir.Sweep(usageRoot, now)
	}
	allWrappers := make(map[string]agyUsageLauncher)
	var due []agyUsageLauncher
	for _, l := range launchers {
		if !isAgyWrapperLauncher(l) && l.Source != agyProfileSource {
			continue
		}
		target := agyUsageLauncher{name: l.Name, usageRoot: usageRoot}
		if l.Source == agyProfileSource {
			target.profileID = string(l.ProfileID)
		} else if l.Source == "path" {
			target.path = scripts[l.Name]
		}
		sourceKey := target.sourceKey()
		if _, seen := allWrappers[sourceKey]; seen {
			continue
		}
		allWrappers[sourceKey] = target
		if !force && now.Before(previous[l.Name].next) {
			continue
		}
		due = append(due, target)
	}
	if len(due) == 0 || ctx.Err() != nil {
		return nil
	}

	updates := make(map[string]agyUsageProbe)
	failedSources := make(map[string]bool)
	var mu sync.Mutex
	probeTargets := func(targets []agyUsageLauncher, forceIdentity bool) {
		var probes errgroup.Group
		probes.SetLimit(agyUsageParallel)
		for _, target := range targets {
			if ctx.Err() != nil {
				break
			}
			target := target
			probes.Go(func() error {
				if ctx.Err() != nil {
					return nil
				}
				if forceIdentity || previous[target.name].failed {
					agyWrapperState.invalidateIdentity(agyWrapperStateKey(target))
				}
				started := agyUsageNow()
				probeCtx, cancel := context.WithTimeout(ctx, agyUsageProbeTimeout)
				defer cancel()
				var account proto.UsageNodeAccount
				if target.profileID != "" {
					account = n.probeAgyProfileUsage(probeCtx, target)
				} else {
					account = agyUsageProbeFunc(probeCtx, target)
				}
				if ctx.Err() != nil {
					return nil
				}
				mu.Lock()
				defer mu.Unlock()
				sourceKey := target.sourceKey()
				if probeCtx.Err() != nil || len(account.Windows) == 0 {
					agyWrapperState.invalidateIdentity(agyWrapperStateKey(target))
					updates[target.name] = agyUsageProbe{next: started.Add(agyUsageErrorBackoff), failed: true}
					failedSources[sourceKey] = true
					delete(found, sourceKey)
					return nil
				}
				updates[target.name] = agyUsageProbe{next: started.Add(agyUsageMinInterval)}
				delete(failedSources, sourceKey)
				account.SourceKey = sourceKey
				account.Launchers = []string{target.name}
				found[sourceKey] = account
				return nil
			})
		}
		_ = probes.Wait()
	}

	probeTargets(due, force)
	if ctx.Err() != nil {
		return nil
	}
	if !force {
		if colliding := collidingAgyWrapperTargets(existing, found, allWrappers, failedSources, agyUsageNow()); len(colliding) > 0 {
			probeTargets(colliding, true)
			if ctx.Err() != nil {
				return nil
			}
		}
	}
	return updates
}

func (n *Node) probeAgyProfileUsage(ctx context.Context, launcher agyUsageLauncher) proto.UsageNodeAccount {
	ctx, done := n.trackAgyProfileCall(ctx, launcher.profileID)
	defer done()
	var empty proto.UsageNodeAccount
	env, err := enabledAgyProfileEnv(n.home, launcher.profileID)
	if err != nil {
		return empty
	}
	launcher.path, launcher.profileEnv, launcher.gemini = n.builtinAgyExecutable(), env, filepath.Join(env["HOME"], ".gemini")
	if launcher.path == "" {
		return empty
	}
	before, email, signedIn, err := profile.ReadSignInAccount(n.home, launcher.profileID)
	if err != nil || !signedIn {
		return empty
	}
	account, result := agyUsageCLIProbe(ctx, launcher)
	if after, _, _, err := profile.ReadSignInAccount(n.home, launcher.profileID); !result.read || err != nil || before != after {
		return empty
	}
	account.AccountKey, account.AccountLabel = profile.UsageAccount(before, email)
	return account
}

func (n *Node) filterAgyProfileUsage(view map[string]proto.UsageNodeAccount) {
	var eligible map[string]bool
	for source := range view {
		if !strings.HasPrefix(source, agyProfileSource+":") {
			continue
		}
		if eligible == nil {
			eligible = make(map[string]bool)
			for _, profile := range n.withAgyProfileLaunchers(nil) {
				eligible[profile.QuotaScope] = true
			}
		}
		if !eligible[source] {
			delete(view, source)
		}
	}
}

// agyTimedResetSignature canonicalizes the non-empty, non-expired timed windows (exact to the second) of an
// Antigravity sample. Open/full windows without a ResetsAt timestamp are excluded so two idle full accounts never
// look like a cross-account collision.
func agyTimedResetSignature(windows []proto.UsageWindow, now time.Time) (string, bool) {
	return usagequota.AgyTimedResetSignature(windows, now)
}

// collidingAgyWrapperTargets finds wrapper launchers participating in a same-host Antigravity timed-reset collision
// where at least two distinct non-empty AccountKeys share the exact same timed window ResetsAt signature and at least
// one colliding sample was collected in this round.
func collidingAgyWrapperTargets(
	existing, found map[string]proto.UsageNodeAccount,
	wrappers map[string]agyUsageLauncher,
	failedSources map[string]bool,
	now time.Time,
) []agyUsageLauncher {
	names := make(map[string]string, len(wrappers))
	for source, l := range wrappers {
		names[source] = l.name
	}
	colliding := usagequota.CollidingAgyWrapperTargets(existing, found, names, failedSources, now)
	out := make([]agyUsageLauncher, 0, len(colliding))
	for _, source := range colliding {
		if l, ok := wrappers[source]; ok {
			out = append(out, l)
		}
	}
	return out
}

func isAgyUsageProvider(provider string) bool {
	return usagequota.IsAgyUsageProvider(provider)
}

func replaceSingleAgyRuntimeUsage(accounts map[string]proto.UsageNodeAccount, base string, sampledAt time.Time) bool {
	return usagequota.ReplaceSingleAgyRuntimeUsage(accounts, base, sampledAt)
}

func replaceBuiltinAgyRuntimeUsage(accounts map[string]proto.UsageNodeAccount, targetSource string, sampledAt time.Time) bool {
	return usagequota.ReplaceBuiltinAgyRuntimeUsage(accounts, targetSource, sampledAt)
}

func hasBuiltinAgyNamedOrKeyedEntry(accounts map[string]proto.UsageNodeAccount) bool {
	return usagequota.HasBuiltinAgyNamedOrKeyedEntry(accounts)
}

func invalidateAgyIdentityCache() {
	agyIdentityCache.mu.Lock()
	agyIdentityCache.checked = false
	agyIdentityCache.at = time.Time{}
	agyIdentityCache.value = agyUserIdentity{}
	agyIdentityCache.mu.Unlock()
}

func (n *Node) backfillAgyWrapperLaunchers(view map[string]proto.UsageNodeAccount) {
	need := false
	for source, account := range view {
		if strings.HasPrefix(source, agyUsagePrefix) && len(account.Launchers) == 0 {
			need = true
			break
		}
	}
	if !need {
		return
	}
	bySource := make(map[string]string)
	for _, l := range n.cachedLaunchers() {
		if !isAgyWrapperLauncher(l) {
			continue
		}
		source := proto.AgyLauncherUsageSource(l.Name)
		if _, exists := bySource[source]; !exists {
			bySource[source] = l.Name
		}
	}
	for source, account := range view {
		if strings.HasPrefix(source, agyUsagePrefix) && len(account.Launchers) == 0 {
			if name := bySource[source]; name != "" {
				account.Launchers = []string{name}
				view[source] = account
			}
		}
	}
}

func agyUsageEmail(name string) string {
	return usagequota.AgyUsageEmail(name)
}

// probeAgyWrapperUsage reads one wrapper's quota. agy 1.5.22 and later answer `<wrapper> usage --json` without a
// model request or a language server, so that is the usual read. The subcommand reports no account, while
// dedupeAgyUsage needs the account key to merge a wrapper with the companion or with another wrapper on the same
// sign-in. The account therefore comes from the ACP worker's GetUserStatus, cached per wrapper for
// agyWrapperIdentityTTL: a wrapper whose identity is unknown or due is read through ACP as before, which yields its
// quota and its account in one start, and the rounds in between use the subcommand with the cached account. The account
// is never read from agy's credential files; only the token's end time is (usagedir.TokenDue), to read on the
// source when agy is about to renew it. A wrapper is a per-account launcher, so a sign-in change inside it is
// rare; the cost of the TTL is that such a change keeps the old name and key for at most that long. An agy that does
// not know the subcommand is remembered for agyUsageCLIRetry and read through ACP alone, so an old agy runs one
// process per round, not two.
func probeAgyWrapperUsage(ctx context.Context, launcher agyUsageLauncher) proto.UsageNodeAccount {
	key := agyWrapperStateKey(launcher)
	id, idFresh := agyWrapperState.identity(key, agyUsageNow())
	if launcher.gemini == "" {
		launcher.gemini = agyWrapperState.dirs.Gemini(key)
	}
	cli := agyWrapperState.cliSupported(key, agyUsageNow())
	if cli && idFresh {
		account, result := agyUsageCLIProbe(ctx, launcher)
		switch result {
		case agyUsageCLIRead:
			if len(account.Windows) == 0 {
				agyWrapperState.invalidateIdentity(key)
				return account
			}
			return withAgyWrapperIdentity(account, id)
		case agyUsageCLIUnsupported:
			agyWrapperState.markCLIUnsupported(key, agyUsageNow())
		}
		if ctx.Err() != nil {
			agyWrapperState.invalidateIdentity(key)
			return proto.UsageNodeAccount{}
		}
		cli = false // Tried this round: fall back to the ACP worker.
	}
	account, id, ok := agyUsageACPProbe(ctx, launcher)
	if ctx.Err() != nil {
		agyWrapperState.invalidateIdentity(key)
		return proto.UsageNodeAccount{}
	}
	if len(account.Windows) > 0 {
		agyWrapperState.storeIdentity(key, id, ok, agyUsageNow())
		return account
	}
	if !cli {
		agyWrapperState.invalidateIdentity(key)
		return account
	}
	cliAccount, result := agyUsageCLIProbe(ctx, launcher)
	if ctx.Err() != nil {
		agyWrapperState.invalidateIdentity(key)
		return proto.UsageNodeAccount{}
	}
	switch result {
	case agyUsageCLIRead:
		if len(cliAccount.Windows) > 0 {
			// The ACP worker gave no quota while the subcommand succeeded. Wait agyWrapperIdentityRetry before
			// another ACP start so an agy whose ACP worker keeps failing still reports quota meanwhile.
			agyWrapperState.storeIdentity(key, agyUserIdentity{}, false, agyUsageNow())
			return cliAccount
		}
	case agyUsageCLIUnsupported:
		agyWrapperState.markCLIUnsupported(key, agyUsageNow())
	}
	agyWrapperState.invalidateIdentity(key)
	return account
}

func withAgyWrapperIdentity(account proto.UsageNodeAccount, id agyUserIdentity) proto.UsageNodeAccount {
	return usagequota.ApplyAgyWrapperIdentity(account, id.name, id.plan, id.accountKey)
}

// agyUsageCLIResult is what one `usage` probe settled, as the facts it learned rather than a numbered state. Neither
// fact: a timeout, a failed read or an unusable answer, and ACP is tried this round.
type agyUsageCLIResult struct {
	read        bool // a usage answer; its windows may be empty
	unsupported bool // an agy before 1.5.22: no `usage` subcommand
}

var (
	agyUsageCLIFailed      = agyUsageCLIResult{}
	agyUsageCLIRead        = agyUsageCLIResult{read: true}
	agyUsageCLIUnsupported = agyUsageCLIResult{unsupported: true}
)

type agyWrapperIdentityEntry struct {
	value agyUserIdentity
	ok    bool
	at    time.Time
}

// agyWrapperState is what the wrapper probes remember between rounds, keyed by launcher name and path. It lives as
// long as the node and holds one entry per discovered wrapper.
var agyWrapperState = &agyWrapperMemory{}

type agyWrapperMemory struct {
	mu                  sync.Mutex
	ids                 map[string]agyWrapperIdentityEntry
	cliUnsupportedUntil map[string]time.Time
	dirs                usagedir.Memory // a wrapper's ~/.gemini goes with its identity
}

// identity returns the cached account and whether it is still fresh. A failed read is fresh for
// agyWrapperIdentityRetry, with no account, so the subcommand reports the quota anonymously meanwhile.
func (m *agyWrapperMemory) identity(key string, now time.Time) (agyUserIdentity, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, seen := m.ids[key]
	if !seen {
		return agyUserIdentity{}, false
	}
	ttl := agyWrapperIdentityTTL
	if !e.ok {
		ttl = agyWrapperIdentityRetry
	}
	return e.value, usagequota.Fresh(e.at, now, ttl)
}

func (m *agyWrapperMemory) storeIdentity(key string, id agyUserIdentity, ok bool, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ids == nil {
		m.ids = map[string]agyWrapperIdentityEntry{}
	}
	if !ok {
		id = agyUserIdentity{}
	}
	m.ids[key] = agyWrapperIdentityEntry{value: id, ok: ok, at: now}
}

func (m *agyWrapperMemory) invalidateIdentity(key string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.ids, key)
	m.dirs.Learn(key, "")
}

func (m *agyWrapperMemory) cliSupported(key string, now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return !now.Before(m.cliUnsupportedUntil[key])
}

func (m *agyWrapperMemory) markCLIUnsupported(key string, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cliUnsupportedUntil == nil {
		m.cliUnsupportedUntil = map[string]time.Time{}
	}
	m.cliUnsupportedUntil[key] = now.Add(agyUsageCLIRetry)
}

func (m *agyWrapperMemory) reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ids, m.cliUnsupportedUntil = nil, nil
	m.dirs.Reset()
}

// probeAgyWrapperUsageCLI runs `<wrapper> usage --json` in a private directory with the same environment as the ACP
// worker, in a session of its own whose whole group is killed on timeout or cancel; where the launcher's ~/.gemini is
// known, on its usage-only directory first (usagedir.Read).
func probeAgyWrapperUsageCLI(ctx context.Context, launcher agyUsageLauncher) (account proto.UsageNodeAccount, result agyUsageCLIResult) {
	key, source := agyWrapperStateKey(launcher), ""
	if agyWrapperState.dirs.UsageOnly(key, agyUsageNow()) {
		source = launcher.gemini
	}
	if usagedir.Read(launcher.usageRoot, source, agyUsageNow(), func(gemini string) (bool, bool) {
		started := time.Now()
		account, result = runAgyUsageCLI(ctx, launcher, gemini)
		return result == agyUsageCLIRead && len(account.Windows) > 0, ctx.Err() != nil || time.Since(started) >= agyUsageCLITimeout
	}) {
		agyWrapperState.dirs.SourceOnly(key, agyUsageNow().Add(agyUsageCLIRetry))
	}
	return account, result
}

// readAgyWrapperGemini is the ~/.gemini the agy processes below pid (a wrapper's ACP probe) use
// (usagedir.GeminiBelow); "" where it can't be told (Windows has no environment reader).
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

// runAgyUsageCLI runs one `usage --json` read, with --gemini_dir gemini before the subcommand when gemini is set.
func runAgyUsageCLI(ctx context.Context, launcher agyUsageLauncher, gemini string) (proto.UsageNodeAccount, agyUsageCLIResult) {
	var empty proto.UsageNodeAccount
	dir, err := os.MkdirTemp("", "persona-usage-agy-")
	if err != nil {
		return empty, agyUsageCLIFailed
	}
	defer os.RemoveAll(dir)
	dir, err = filepath.Abs(dir)
	if err != nil {
		return empty, agyUsageCLIFailed
	}
	ctx, cancel := context.WithTimeout(ctx, agyUsageCLITimeout)
	defer cancel()
	args, shellArgs := []string{"usage", "--json"}, "usage --json"
	if gemini != "" {
		args = append([]string{"--gemini_dir", gemini}, args...)
		shellArgs = "--gemini_dir " + scriptPath(gemini) + " " + shellArgs
	}
	cmd := agyWrapperCommand(ctx, launcher, dir, args, shellArgs)
	killGroupOnCancel(cmd)
	msysCmdLine(cmd)
	stdout := &cappedBuffer{max: agyUsageCLIOutputLimit}
	stderr := &cappedBuffer{max: 64 << 10}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	runErr := cmd.Run()
	if ctx.Err() != nil {
		return empty, agyUsageCLIFailed
	}
	var exit *exec.ExitError
	if runErr != nil && !errors.As(runErr, &exit) {
		return empty, agyUsageCLIFailed
	}
	if runErr == nil && stdout.dropped > 0 {
		return empty, agyUsageCLIFailed
	}
	sampledAt := agyUsageNow().UTC()
	windows, result := parseAgyUsageCLI(stdout.buf, stderr.buf, runErr == nil, sampledAt)
	if result != agyUsageCLIRead {
		return empty, result
	}
	return proto.UsageNodeAccount{UsageAccount: proto.UsageAccount{
		Provider: agyAgent, Name: "Antigravity", SampledAt: sampledAt, Windows: windows,
	}}, agyUsageCLIRead
}

// parseAgyUsageCLI reads `agy usage --json` and maps the wire core's tri-state outcome onto the
// node's test-facing result sentinels.
func parseAgyUsageCLI(stdout, stderr []byte, exited bool, now time.Time) ([]proto.UsageWindow, agyUsageCLIResult) {
	windows, status := quota.ParseCLIUsage(stdout, stderr, exited, now)
	switch status {
	case quota.CLIStatusRead:
		return windows, agyUsageCLIRead
	case quota.CLIStatusUnsupported:
		return nil, agyUsageCLIUnsupported
	default:
		return nil, agyUsageCLIFailed
	}
}

// probeAgyWrapperUsageACP starts a private ACP worker, reads its quota and signed-in identity, then stops its process
// group. ok reports whether GetUserStatus answered with an account.
func probeAgyWrapperUsageACP(ctx context.Context, launcher agyUsageLauncher) (proto.UsageNodeAccount, agyUserIdentity, bool) {
	var empty proto.UsageNodeAccount
	var none agyUserIdentity
	// The legacy companion lookup scans persona-agy-*; keep these per-launcher logs out of that lookup.
	dir, err := os.MkdirTemp("", "persona-usage-agy-")
	if err != nil {
		return empty, none, false
	}
	defer os.RemoveAll(dir)
	dir, err = filepath.Abs(dir)
	if err != nil {
		return empty, none, false
	}
	logPath := filepath.Join(dir, "native.log")
	if err := os.WriteFile(logPath, nil, 0o600); err != nil {
		return empty, none, false
	}
	csrfToken, err := quota.NewCSRFToken()
	if err != nil {
		return empty, none, false
	}
	cmd := agyUsageCommand(ctx, launcher, logPath, dir)
	cmd.Env = quota.WithServerTokenEnv(cmd.Environ(), csrfToken)
	killGroupOnCancel(cmd)
	msysCmdLine(cmd)
	in, err := cmd.StdinPipe()
	if err != nil {
		return empty, none, false
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		_ = in.Close()
		return empty, none, false
	}
	stopGroup := cmd.Cancel
	cmd.Cancel = sync.OnceValue(func() error {
		// Closing our pipe ends also unblocks reads if a descendant kept stdout open.
		_ = in.Close()
		_ = out.Close()
		if err := stopGroup(); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	})
	if err := cmd.Start(); err != nil {
		_ = in.Close()
		_ = out.Close()
		return empty, none, false
	}
	defer func() {
		_ = cmd.Cancel()
		_ = cmd.Wait()
	}()

	lines := bufio.NewScanner(out)
	lines.Buffer(make([]byte, 64<<10), 8<<20)
	requests := json.NewEncoder(in)
	if !agyUsageACPCall(requests, lines, 1, "initialize", map[string]any{
		"protocolVersion":    1,
		"clientCapabilities": map[string]any{},
		"clientInfo":         map[string]string{"name": "persona", "version": "0.1.0"},
	}) || !agyUsageACPCall(requests, lines, 2, "session/list", map[string]any{}) {
		return empty, none, false
	}
	port := waitAgyUsagePort(ctx, logPath)
	if port == 0 {
		return empty, none, false
	}
	gemini := ""
	if launcher.profileEnv == nil {
		gemini = agyWrapperGeminiOf(ctx, cmd.Process.Pid)
	}
	client := quota.NativeHTTPClient()
	quotaRaw, err := quota.ReadNativeJSON(ctx, client, port, csrfToken, "RetrieveUserQuotaSummary", `{"request":{"forceRefresh":false}}`, 1<<20)
	if err != nil {
		return empty, none, false
	}
	sampledAt := agyUsageNow().UTC()
	windows := parseAgyQuotaWindows(quotaRaw, sampledAt)
	if len(windows) == 0 {
		return empty, none, false
	}
	id, ok := queryAgyUserStatusPort(ctx, client, port, csrfToken)
	if ctx.Err() != nil {
		return empty, none, false
	}
	if launcher.profileEnv == nil {
		agyWrapperState.dirs.Learn(agyWrapperStateKey(launcher), gemini)
	}
	return proto.UsageNodeAccount{
		UsageAccount: proto.UsageAccount{
			Provider: agyAgent, Name: cmp.Or(id.plan, "Antigravity"), Plan: id.plan, AccountLabel: id.name,
			SampledAt: sampledAt, Windows: windows,
		},
		AccountKey: id.accountKey,
	}, id, ok
}

// agyUsageCommand runs the launcher's ACP worker in dir.
func agyUsageCommand(ctx context.Context, launcher agyUsageLauncher, logPath, dir string) *exec.Cmd {
	return agyWrapperCommand(ctx, launcher, dir, []string{"acp", "--log-file", logPath}, "acp --log-file "+scriptPath(logPath))
}

// agyWrapperCommand runs the launcher with args in dir: directly when it is a script on PATH, else through the login
// shell with shellArgs, the same words quoted for it. Dir is set before the environment is read, so a changed
// environment still carries PWD=dir.
func agyWrapperCommand(ctx context.Context, launcher agyUsageLauncher, dir string, args []string, shellArgs string) *exec.Cmd {
	if launcher.profileEnv != nil {
		cmd := exec.CommandContext(ctx, launcher.path, args...)
		cmd.Dir = dir
		cmd.Env = agyProfileProcessEnv(cmd.Environ(), launcher.profileEnv)
		return cmd
	}
	var cmd *exec.Cmd
	if launcher.path != "" && runtime.GOOS != "windows" {
		cmd = exec.CommandContext(ctx, launcher.path, args...)
	} else {
		command := shellQuote(launcher.name)
		if launcher.path != "" {
			command = scriptPath(launcher.path)
		}
		if runtime.GOOS == "windows" {
			name := launcher.name
			if launcher.path != "" {
				name = launcher.path
			}
			cmd = loginShell(ctx, "& "+powerShellQuote(name)+localShellArgs(args))
		} else {
			cmd = loginShell(ctx, command+" "+shellArgs)
		}
	}
	cmd.Dir = dir
	const configDir = "ANTIGRAVITY_CLI_CONFIG_DIR"
	dataDir := os.Getenv(configDir)
	if dataDir != "" && !filepath.IsAbs(dataDir) {
		if abs, err := filepath.Abs(dataDir); err == nil {
			dataDir = abs
			cmd.Env = append(cmd.Environ(), configDir+"="+abs)
		}
	}
	if dataDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return cmd
		}
		dataDir = filepath.Join(home, ".gemini", "antigravity-cli")
	}
	if env := cmd.Environ(); agy.KeepsFileSignIn(env, dataDir) {
		cmd.Env = append(env, agy.FileSignInEnv+"=1")
	}
	return cmd
}

// agyUsageACPCall waits for the matching ACP reply, skipping shell startup output and unrelated notifications.
func agyUsageACPCall(out *json.Encoder, lines *bufio.Scanner, id int, method string, params map[string]any) bool {
	if err := out.Encode(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		return false
	}
	for lines.Scan() {
		var reply struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if json.Unmarshal(lines.Bytes(), &reply) == nil && reply.ID == id && (reply.Result != nil || reply.Error != nil) {
			return reply.Result != nil && reply.Error == nil
		}
	}
	return false
}

// waitAgyUsagePort allows the native log to be flushed after session/list has replied.
func waitAgyUsagePort(ctx context.Context, path string) int {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for ctx.Err() == nil {
		if f, err := os.Open(path); err == nil {
			raw, err := io.ReadAll(io.LimitReader(f, 1<<20))
			_ = f.Close()
			if err == nil {
				if port := agyNativeHTTPPort(raw); port != 0 {
					return port
				}
			}
		}
		select {
		case <-ctx.Done():
			return 0
		case <-tick.C:
		}
	}
	return 0
}

// parseAgyQuotaWindows reads the quota envelope from RetrieveUserQuotaSummary via the agy/quota wire core.
func parseAgyQuotaWindows(payload []byte, now time.Time) []proto.UsageWindow {
	return quota.ParseQuotaWindows(payload, now)
}

type agyUserIdentity struct {
	name       string
	plan       string
	accountKey string
}

var agyIdentityCache struct {
	mu      sync.Mutex
	at      time.Time
	checked bool
	value   agyUserIdentity
}

// enrichLegacyAgyUsage fills a legacy companion's missing account identity from its email or local user status.
// It returns true when local user status supplied the key or display name for a generic sample.
func enrichLegacyAgyUsage(a *proto.UsageAccount, accountKey *string, now time.Time) bool {
	if !isAgyUsageProvider(a.Provider) || *accountKey != "" {
		return false
	}
	if email := agyUsageEmail(agyUsageLabel(*a)); email != "" {
		*accountKey = agyAccountKey(email)
		return false
	}
	if agyUsageLabel(*a) != "" {
		return false
	}
	id, ok := cachedAgyUserStatus(now)
	if !ok {
		return false
	}
	if id.name != "" {
		a.Name = id.name
	}
	if a.Plan == "" && id.plan != "" {
		a.Plan = id.plan
	}
	*accountKey = id.accountKey
	return id.accountKey != "" || id.name != ""
}

func cachedAgyUserStatus(now time.Time) (agyUserIdentity, bool) {
	agyIdentityCache.mu.Lock()
	if agyIdentityCache.checked && usagequota.Fresh(agyIdentityCache.at, now, agyStatusCacheTTL) {
		val := agyIdentityCache.value
		agyIdentityCache.mu.Unlock()
		return val, val.name != "" || val.accountKey != ""
	}
	agyIdentityCache.mu.Unlock()

	val, ok := agyLocalUserStatus()
	agyIdentityCache.mu.Lock()
	agyIdentityCache.at = now
	agyIdentityCache.checked = true
	if ok {
		agyIdentityCache.value = val
	} else {
		agyIdentityCache.value = agyUserIdentity{}
	}
	agyIdentityCache.mu.Unlock()
	return val, ok
}

func probeLocalAgyUserStatus() (agyUserIdentity, bool) {
	logs, _ := filepath.Glob(filepath.Join(os.TempDir(), "persona-agy-*", "native.log"))
	if len(logs) == 0 {
		return agyUserIdentity{}, false
	}
	client := quota.NativeHTTPClient()
	for i := len(logs) - 1; i >= 0; i-- {
		raw, err := os.ReadFile(logs[i])
		if err != nil {
			continue
		}
		port := agyNativeHTTPPort(raw)
		if port == 0 {
			continue
		}
		csrfToken := ""
		if pid := quota.LaunchDirChildPID(filepath.Dir(logs[i])); pid > 0 {
			csrfToken = agyServerToken(context.Background(), pid)
		}
		if id, ok := queryAgyUserStatusPort(context.Background(), client, port, csrfToken); ok {
			return id, true
		}
	}
	return agyUserIdentity{}, false
}

func agyNativeHTTPPort(log []byte) int {
	return quota.HTTPPort(log)
}

func queryAgyUserStatusPort(ctx context.Context, client *http.Client, port int, csrfToken string) (agyUserIdentity, bool) {
	ctx, cancel := context.WithTimeout(ctx, agyStatusTimeout)
	defer cancel()
	payload, err := quota.ReadNativeJSON(ctx, client, port, csrfToken, "GetUserStatus", `{"metadata":{}}`, 64<<10)
	if err != nil {
		return agyUserIdentity{}, false
	}
	return parseAgyUserStatusJSON(payload)
}

func parseAgyUserStatusJSON(payload []byte) (agyUserIdentity, bool) {
	us, ok := quota.ParseUserStatusJSON(payload)
	if !ok {
		return agyUserIdentity{}, false
	}
	return agyUserIdentity{
		name: us.Name, plan: us.Plan, accountKey: usagequota.AgyAccountKey(us.Email),
	}, true
}

func agyAccountKey(cleanEmail string) string {
	return usagequota.AgyAccountKey(cleanEmail)
}

func cleanAgyText(s string, maxBytes int) string {
	return usagequota.CleanText(s, maxBytes)
}

func agyUsageLabel(a proto.UsageAccount) string {
	return usagequota.AgyUsageLabel(a)
}
