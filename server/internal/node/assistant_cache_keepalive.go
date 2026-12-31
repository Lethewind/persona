package node

import (
	"cmp"
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/cachewarm"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/proto"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	mprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
)

func (n *Node) cacheWarmPool() *nodeassistant.WarmPool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.assistantState.cacheWarm == nil {
		n.assistantState.cacheWarm = nodeassistant.NewWarmPool()
	}
	return n.assistantState.cacheWarm
}
func (n *Node) cacheWarmLauncherStamp(launcher string) string {
	shell, _ := shellStamp(n.home, launcher)
	return n.executionFingerprint(launcher, modelExecution{}) + shell
}

func (n *Node) forgetCacheWarm(id string) {
	if id != "" {
		n.cacheWarmPool().Forget(id)
	}
}
func (n *Node) inputCacheWarm(id string) {
	if id != "" {
		n.cacheWarmPool().Input(id)
	}
}

// recycleTrippedCacheWarm runs under assistantLife. The result reader starts it separately so an in-flight send
// can finish waiting for controls or compaction without waiting on the reader.
func (n *Node) recycleTrippedCacheWarm(p *nodeassistant.Process) bool {
	id, subagent := p.ID(), n.subagentUnder(p)
	n.mu.Lock()
	if n.processes.Session(id) != p {
		n.mu.Unlock()
		return true
	}
	now, failure, kind := p.RecyclesNow(subagent)
	n.mu.Unlock()
	if !now {
		return false
	}
	if failure != "" {
		// Preserve a result without a transcript entry before an immediate send can register the replacement.
		n.rememberAssistantExitError(id, failure, kind, p)
	}
	return stopAndWait([]*nodeassistant.Process{p}) == 0
}

func (n *Node) recycleSendCacheWarm(ctx context.Context, p, recoveryProc *nodeassistant.Process, recoveryRevision uint64) error {
	if p == recoveryProc {
		if !n.detachAssistantForRestart(p, &recoveryRevision, true) {
			return errAssistantRecoveryTasks
		}
		if stopAndWait([]*nodeassistant.Process{p}) == 0 {
			return nil
		}
	} else if n.recycleTrippedCacheWarm(p) {
		return nil
	}
	return cacheWarmBusy(ctx)
}

func cacheWarmBusy(ctx context.Context) error {
	return refusal("busy", i18n.T(i18n.From(ctx), "assistant-conversation_segments.busy"), nil)
}

func (n *Node) startCacheWarm(id, launcher string, c assistantCompaction, e modelExecution, excluded bool) *cachewarm.Proxy {
	p, _, _ := n.startCacheWarmWith(id, launcher, "", "", "", c, e, excluded)
	return p
}

func (n *Node) startCacheWarmWith(id, launcher, cwd, settings, configPath string, c assistantCompaction, e modelExecution, excluded bool) (*cachewarm.Proxy, string, string) {
	resources, route, stamp, ok := n.cacheWarmResources(id, launcher, cwd, settings, configPath, c, e, excluded)
	if !ok {
		return nil, "", ""
	}
	breaker := n.cacheWarmPool().Breaker()
	var adapter cachewarm.ProviderAdapter = cachewarm.AnthropicAdapter{}
	if n.agyWarmRuntime(launcher) != nil {
		adapter = cachewarm.CloudCodeAdapter{}
	}
	p, err := cachewarm.NewWithProxy(id, resources.CacheUpstream, nodeassistant.CacheWarmProxyFunc(resources.ProxyEnv), n.logf, adapter)
	if err != nil {
		return nil, "", ""
	}
	p.SetTripHandler(func() {
		if breaker.Trip(route, stamp) {
			n.logf("cache_proxy launcher=%s circuit=tripped cooldown=%s", launcher, nodeassistant.CacheWarmCooldown)
		}
	})
	upper, lower := addNoProxy(nodeassistant.CacheProxyLoopbackNoProxy, func(k string) string { return resources.ProxyEnv[k] })
	return p, upper, lower
}

// cacheWarmResources gives local and hosted starts identical scope, breaker checks, and precedence.
func (n *Node) cacheWarmResources(id, launcher, cwd, settings, configPath string, c assistantCompaction, e modelExecution, excluded bool) (runnerproto.Resources, nodeassistant.WarmRoute, string, bool) {
	var none nodeassistant.WarmRoute
	if h := n.agyWarmRuntime(launcher); h != nil {
		return n.agyCacheWarmResources(h, launcher, c, e, excluded)
	}
	if e.CacheKeepalive == nil || !e.CacheKeepalive.Valid() {
		return runnerproto.Resources{}, none, "", false
	}
	b := n.cacheWarmPool()
	b.SetEnabled(e.CacheKeepalive.Enabled)
	if !e.CacheKeepalive.Enabled || excluded || e.Strict || proto.IsExternalLauncher(launcher) || !c.endpointKnown {
		return runnerproto.Resources{}, none, "", false
	}
	// A disconnected managed runtime can fall back to an unknown shell probe in assistantAgent. Its catalog identity
	// still rules it out for Claude replay. A local launcher's program keeps its own cache: Persona puts nothing
	// between it and its gateway.
	if managed, ok := n.managed.Launcher(launcher); ok && (managed.AgentType() != "claude" || managed.Local) {
		return runnerproto.Resources{}, none, "", false
	}
	route := nodeassistant.NewWarmRoute(launcher, cmp.Or(c.endpoint, "https://"+proto.AnthropicAPIHost))
	stamp := n.cacheWarmLauncherStamp(launcher)
	if b.Breaker().Bypassed(route, stamp) {
		n.logf("cache_proxy launcher=%s circuit=bypassed (starting without cache warming)", launcher)
		return runnerproto.Resources{}, none, "", false
	}
	agent, err := n.assistantAgent(context.Background(), launcher)
	if err != nil || agent != "claude" {
		return runnerproto.Resources{}, none, "", false
	}
	return runnerproto.Resources{CachePolicy: e.CacheKeepalive, CacheUpstream: route.Upstream(),
		ProxyEnv: n.claudeEffectiveProxyEnv(launcher, cwd, settings, configPath, c)}, route, stamp, true
}

// claudeEffectiveProxyEnv resolves the effective proxy environment (both spellings of
// HTTP_PROXY, HTTPS_PROXY, ALL_PROXY and NO_PROXY) for a Claude assistant start,
// mirroring Claude Code's precedence (administrator policy > Persona settings >
// launcher/project/user settings > effective process environment) and managed-launcher
// dead-proxy stripping.
func (n *Node) claudeEffectiveProxyEnv(launcher, cwd, settings, configPath string, c assistantCompaction) map[string]string {
	return nodeassistant.ClaudeEffectiveProxyEnv(w122Deps{n: n}, launcher, cwd, settings, configPath, w122CompactionView(c))
}

func (n *Node) managedSettingsProxyLayer(l proto.ManagedLauncher, profileDir, endpoint string) map[string]string {
	env := managedSettingsEnv(l)
	if ours := env["NO_PROXY"]; mergesNoProxy(l) && ours != "" {
		user := n.userNoProxy(l, profileDir)
		for _, k := range []string{"NO_PROXY", "no_proxy"} {
			if theirs := user[k]; theirs != "" {
				env[k] = mergeNoProxy(ours, theirs)
			} else {
				delete(env, k)
			}
		}
	}
	anyEnv := make(map[string]any, len(env))
	for k, v := range env {
		anyEnv[k] = v
	}
	for _, k := range n.deadSettingsProxies(anyEnv, cmp.Or(endpoint, l.BaseURL), profileDir) {
		env[k] = ""
	}
	return env
}

func readSettingsEnvMap(arg, cwd, home string) map[string]string {
	if arg == "" {
		return nil
	}
	s, err := readLauncherSettings(arg, cwd, home)
	if err != nil {
		return nil
	}
	env, _ := s["env"].(map[string]any)
	if len(env) == 0 {
		return nil
	}
	out := make(map[string]string, len(env))
	for k, v := range env {
		if str, ok := settingsEnvString(v); ok {
			out[k] = str
		}
	}
	return out
}

func envListToMap(list []string) map[string]string {
	return nodeassistant.EnvListToMap(list)
}

// applyCacheProxyNoProxy keeps loopback addresses out of HTTP_PROXY/ALL_PROXY
// when `personad launch` starts a managed Claude assistant whose generated
// settings point ANTHROPIC_BASE_URL at the local cache-warm proxy. It also
// preserves shell-only NO_PROXY entries for launchers that follow the shell's
// proxy instead of pinning their own bypass list.
func applyCacheProxyNoProxy(argv, env, clear []string, noProxyMerge map[string]string, nodeDir string, lookup func(string) string) ([]string, []string, error) {
	return nodeassistant.ApplyCacheProxyNoProxy(w122CacheSettingsPort{}, argv, env, clear, noProxyMerge, nodeDir, lookup)
}

// Refresh checks are bounded, once per entry at a time. The reaper itself never
// waits on a model service. A missing role/policy or changed execution discards it.
func (n *Node) sweepCacheWarm(ctx context.Context, now time.Time) {
	for _, c := range n.cacheWarmPool().Checks() {
		go func() {
			defer c.Done()
			n.checkCacheWarm(ctx, c, now)
		}()
	}
}

func (n *Node) checkCacheWarm(ctx context.Context, c nodeassistant.WarmCheck, now time.Time) {
	check, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	id := c.ID()
	launcher, current, known := n.assistantModelDecision(check, id)
	h, _, _ := n.runtimes.belongs(id)
	st, _ := n.state.Get(id)
	if !known || n.sessionFlags().Visitor(id) || n.sessionFlags().Router(id) ||
		!nodeassistant.ResolveWarmOpening(&current.Execution, st, h != nil, h != nil && h.supervisionPolicy(), n.openingReferences) ||
		!c.Serves(launcher, n.executionFingerprint(c.Launcher(), modelExecution{}), current.Execution) {
		c.Forget()
		return
	}
	idle := !runtimeSessionID(id)
	if h != nil {
		status := n.runtimeStatus(h, id)
		idle = (status == proto.StatusIdle || status == proto.StatusDone) && n.runtimes.activeCompaction(id) == nil
	}
	if p := n.localSessionProc(id); p != nil {
		subagent := p.Alive() && n.subagentUnder(p)
		idle = !p.Working() && !subagent
	}
	c.Tick(ctx, now, current.CacheKeepalive, idle)
}

// ---- W12-2 adapters merged from assistant_w12_2_keepalive_forward.go ----

// w122CacheSettingsPort adapts the package-level launcher-settings helpers
// used by applyCacheProxyNoProxy.
type w122CacheSettingsPort struct{}

func (w122CacheSettingsPort) SettingsArgIndex(argv []string) (string, int) {
	return mprobe.SettingsArgIndex(argv)
}

func (w122CacheSettingsPort) ReadSettings(arg string) (nodeassistant.CacheSettingsDoc, error) {
	settings, err := readLauncherSettings(arg, "", "")
	if err != nil {
		return nil, err
	}
	// Round-trip through JSON so the subpackage edits a typed RawMessage
	// document without naming the root any-map type. The original mutation
	// path also marshals the same decoded map, so values are equivalent.
	b, err := json.Marshal(settings)
	if err != nil {
		return nil, err
	}
	return nodeassistant.ParseCacheSettings(b)
}

func (w122CacheSettingsPort) WriteModelSettings(dir, kind string, out []byte) (string, error) {
	return writeModelSettings(dir, kind, out)
}

func (w122CacheSettingsPort) AddNoProxy(ours string, lookup func(string) string) (string, string) {
	return addNoProxy(ours, lookup)
}

func (w122CacheSettingsPort) MergeNoProxy(a, b string) string {
	return mergeNoProxy(a, b)
}

// w122Deps gives the resolution of a start's proxy environment the node's launchers and settings files.
type w122Deps struct{ n *Node }

// ---- proxy environment ----

func (d w122Deps) Home() string { return d.n.home }

func (d w122Deps) ManagedLauncher(name string) (proto.ManagedLauncher, bool) {
	return d.n.managed.Launcher(name)
}

func (d w122Deps) ProviderEnv(l proto.ManagedLauncher, a, b string, c bool) map[string]string {
	return providerEnv(l, a, b, c)
}

func (d w122Deps) DefaultClaudeDir() string { return d.n.claudeDirsOwner().DefaultDir() }

func (d w122Deps) KeptProbe(ctx context.Context, launcher string) (nodeassistant.ProbeView, error) {
	p, err := d.n.keptProbe(ctx, launcher)
	if err != nil {
		return nodeassistant.ProbeView{}, err
	}
	return nodeassistant.NewProbeView(p.Env, p.Shell, p.Unset), nil
}

func (d w122Deps) ManagedEnv(l proto.ManagedLauncher) []string { return managedEnv(l) }

func (d w122Deps) EnvClearFor(l proto.ManagedLauncher) []string { return envClearFor(l) }

func (d w122Deps) MergesNoProxy(l proto.ManagedLauncher) bool { return mergesNoProxy(l) }

func (d w122Deps) UserNoProxy(l proto.ManagedLauncher, profileDir string) map[string]string {
	return d.n.userNoProxy(l, profileDir)
}

func (d w122Deps) WithInheritedNoProxy(own []string, lookup func(string) string) []string {
	return withInheritedNoProxy(own, lookup)
}

func (d w122Deps) EnvList(m map[string]string) []string { return envList(m) }

func (d w122Deps) WithoutEnv(list, clear []string) []string { return withoutEnv(list, clear) }

func (d w122Deps) ReadSettingsEnvMap(arg, cwd, home string) map[string]string {
	return readSettingsEnvMap(arg, cwd, home)
}

func (d w122Deps) ManagedSettingsProxyLayer(l proto.ManagedLauncher, profileDir, endpoint string) map[string]string {
	return d.n.managedSettingsProxyLayer(l, profileDir, endpoint)
}

func (d w122Deps) ClaudeManagedEnvLayers() []string { return claudeManagedEnvLayers() }

func (d w122Deps) ClaudeEnvLayers(probe nodeassistant.ProbeView, ownSettings, profileDir, cwd, home string) ([]map[string]string, map[string]string) {
	p := mprobe.Probe{Env: probe.Env(), Shell: probe.Shell(), Unset: probe.Unset()}
	return claudeEnvLayers(p, ownSettings, profileDir, cwd, home)
}

func (d w122Deps) ProxyEnvKeys() []string { return nodeassistant.ProxyEnvKeys() }

// w122CompactionView projects the root compaction onto the subpackage DTO.
func w122CompactionView(c assistantCompaction) nodeassistant.Compaction {
	var probe *nodeassistant.ProbeView
	if c.probe != nil {
		pv := nodeassistant.NewProbeView(c.probe.Env, c.probe.Shell, c.probe.Unset)
		probe = &pv
	}
	return nodeassistant.NewCompaction(c.profile, c.endpoint, c.endpointKnown, c.ownSettings, probe)
}
