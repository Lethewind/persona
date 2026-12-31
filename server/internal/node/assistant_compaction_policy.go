package node

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	mprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
	"github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// assistantCompaction is what a conversation's launcher declares about compaction (#3066). Persona sets no target of
// its own but one: the main conversation and each leader conversation on a managed launcher or a native Claude Code
// launcher (plain claude, shell functions/aliases, PATH wrapper scripts) are held to the window the manager sends with
// them (assistant.main_compact_window, #7314, #15318) unless the launcher declares a smaller one. With no launcher or
// manager limit, the agent uses its model's default window.
type assistantCompaction struct {
	cacheProxyBase         string
	cacheProxyNoProxyUpper string
	cacheProxyNoProxyLower string
	// window: the declared automatic compaction window (CLAUDE_CODE_AUTO_COMPACT_WINDOW, a managed launcher's
	// CompactWindow); capacity: the declared context window (CLAUDE_CODE_MAX_CONTEXT_TOKENS, MaxContext, the provider
	// model's ContextWindow, Codex's model_context_window). 0: not declared.
	window, capacity int
	// pin: Persona writes the managed launcher's compaction and context windows (CLAUDE_CODE_AUTO_COMPACT_WINDOW,
	// CLAUDE_CODE_MAX_CONTEXT_TOKENS, Codex model_auto_compact_token_limit). Only a managed launcher: its environment
	// is Persona's, and an assistant start leaves its compact window out of the launch (perStartEnv).
	pin bool
	// pinWindow: Persona writes CLAUDE_CODE_AUTO_COMPACT_WINDOW alone because capWindow applied
	// assistant.main_compact_window to an unmanaged Claude launcher. Any other launcher declaration (including
	// CLAUDE_CODE_MAX_CONTEXT_TOKENS and smaller declared windows) stays untouched.
	pinWindow   bool
	ownSettings string
	// profile: the conversation's Claude config directory as the policy resolves it, "" for none (assistantUserSetup).
	profile string
	// endpoint: the ANTHROPIC_BASE_URL a Claude start's requests go to, "" Anthropic's own API, as the layers below give
	// it (claudeEndpoint); endpointKnown: they could tell (a managed provider, a launcher the probe saw); ownToolSearch:
	// the launcher sets ENABLE_TOOL_SEARCH itself. toolSearchOff: the start writes ENABLE_TOOL_SEARCH=false into its
	// settings (toolSearchFor's forceOff, #10365).
	endpoint                     string
	endpointKnown, ownToolSearch bool
	toolSearchOff                bool
	// direct: a conversation under the direct prompt profile (direct_prompt.go) keeps Claude Code's bundled skills and
	// its own skills on.
	direct bool
	// probe holds the kept probe already read for an unmanaged Claude launcher so
	// cache-proxy setup can resolve its effective proxy environment without re-probing.
	probe *mprobe.Probe
	// origin and originKnown carry the start's attested origin so Inbox AI-twin starts disable auto-memory even before
	// session state is read.
	origin      string
	originKnown bool
}

// codexLimit is the model_auto_compact_token_limit a Codex start passes. The
// node-free value rule lives in sessionexec/assistant (W10-1d3).
func (c assistantCompaction) codexLimit() int {
	return c.value().CodexLimit()
}

// declared is the window the launcher holds the conversation to, 0 when it declares none.
func (c assistantCompaction) declared() int { return c.value().DeclaredWindow() }

// idle is Persona's idle /compact threshold before the agent reports its model's window.
func (c assistantCompaction) idle() int { return c.value().IdleThreshold() }

// value projects the richer root policy shell onto the node-free value rule.
func (c assistantCompaction) value() assistant.CompactPolicy {
	return assistant.CompactPolicy{Window: c.window, Capacity: c.capacity, Pin: c.pin, PinWindow: c.pinWindow}
}

func smallerCapacity(a, b int) int { return nodeassistant.SmallerCapacity(a, b) }

// nodeSettingsEnvReader stringifies a settings file's env object for the
// node-free policy core, keeping the typed map at the JSON boundary. Numeric
// env values keep the historical truncating coercion.
func nodeSettingsEnvReader(arg, cwd, home string) (map[string]string, error) {
	s, err := readLauncherSettings(arg, cwd, home)
	if err != nil {
		return nil, err
	}
	env, _ := s["env"].(map[string]any)
	out := map[string]string{}
	for k, v := range env {
		out[k] = nodeassistant.EnvValueString(v)
	}
	return out, nil
}

// assistantCompactionPolicy is what launcher declares about compaction for a conversation in cwd (settings: Persona's
// own settings file for the start), the same for the main conversation and every other (#3066), but for the window the
// manager sent with it (capWindow). Several declarations of one value: the smallest counts (the conservative reading
// where a profile, the environment and settings disagree).
func (n *Node) assistantCompactionPolicy(launcher, cwd, settings string, execution modelExecution) assistantCompaction {
	deps := &w12CompactionDeps{n: n}
	req := nodeassistant.NewCompactionRequest(
		execution.Origin, execution.OriginKnown, execution.ConfigDir,
		execution.Model, execution.MainCompactWindow)
	got := nodeassistant.CompactionPolicy(deps, launcher, cwd, settings, req)
	c := assistantCompaction{
		origin:        execution.Origin,
		originKnown:   execution.OriginKnown,
		window:        got.Window(),
		capacity:      got.Capacity(),
		pin:           got.Pin(),
		ownSettings:   got.OwnSettings(),
		profile:       got.Profile(),
		endpoint:      got.Endpoint(),
		endpointKnown: got.EndpointKnown(),
		ownToolSearch: got.OwnToolSearch(),
	}
	if got.ProbeAttached() && deps.probe != nil {
		c.probe = deps.probe
	}
	c.capWindow(execution, got.CapEligible())
	return c
}

// claudeEndpoint is where a claude a launcher starts sends its requests (an ANTHROPIC_BASE_URL, "" Anthropic's own
// API), and whether the launcher sets ENABLE_TOOL_SEARCH itself, read as Claude Code reads them.
func claudeEndpoint(p mprobe.Probe, own, configDir, cwd, home string) (endpoint string, ownToolSearch bool) {
	return nodeassistant.ClaudeEndpoint(w12ProbeEnv(p), own, configDir, cwd, home,
		toolSearchEnv, w12ClaudeStringEnv, claudeManagedEnvLayers)
}

// claudeEffectiveEnv reads key using the same precedence as claudeEndpoint. Returns "" when unset.
func claudeEffectiveEnv(p mprobe.Probe, own, configDir, cwd, home, key string) string {
	return nodeassistant.ClaudeEffectiveEnv(w12ProbeEnv(p), own, configDir, cwd, home,
		toolSearchEnv, key, w12ClaudeStringEnv, claudeManagedEnvLayers)
}

func claudeEnvLayers(p mprobe.Probe, own, configDir, cwd, home string) ([]map[string]string, map[string]string) {
	return nodeassistant.ClaudeEnvLayers(w12ProbeEnv(p), own, configDir, cwd, home,
		w12ClaudeStringEnv, claudeManagedEnvLayers)
}

// capWindow holds an eligible conversation (a managed launcher or an unmanaged native Claude launcher) to the window
// the manager sent with it (execution.MainCompactWindow: the main conversation's, #7314, and a leader conversation's,
// #15318). The launcher's smaller declaration still wins: its compaction window, or its context window when it
// declares only that. The context window stays as declared, and the idle threshold is 75% of the effective window. A
// manager window of 0 leaves the launcher's policy in effect.
func (c *assistantCompaction) capWindow(execution modelExecution, eligible bool) {
	declared := c.declared()
	window, pinWindow := assistant.CapWindow(declared, execution.MainCompactWindow, eligible)
	if pinWindow {
		c.window = window
		c.pinWindow = true
	}
}

// mainWindowOn is the window the manager sent with a conversation's start (window: the main conversation's or a leader
// conversation's) as that start on launcher carries it (modelExecution.MainCompactWindow): managed launchers and
// unmanaged native Claude launchers apply it (capWindow); anywhere else it is 0.
func (n *Node) mainWindowOn(launcher string, window int) int {
	return nodeassistant.MainWindowOn(&w12CompactionDeps{n: n}, launcher, window)
}

// env delegates the pinned-window variable rule to the node-free core.
func (c assistantCompaction) env() []string { return c.value().Env() }

func (n *Node) assistantCompactionSettings(id, cwd, settings string, c assistantCompaction) (string, error) {
	settingsArg := nodeassistant.NewCompactionSettings(
		c.ownSettings, c.env(), c.toolSearchOff,
		c.cacheProxyBase, c.cacheProxyNoProxyUpper, c.cacheProxyNoProxyLower,
		c.direct, c.profile, c.origin, c.originKnown)
	return nodeassistant.BuildCompactionSettings(&w12CompactionSettingsDeps{n: n}, id, cwd, settings, settingsArg)
}

// w12ProbeEnv projects the root mprobe.Probe fields the env-layer core reads.
func w12ProbeEnv(p mprobe.Probe) nodeassistant.ProbeEnv {
	return nodeassistant.NewProbeEnv(p.Args, p.Env, p.Shell, p.Unset)
}

// w12ClaudeStringEnv stringifies a settings file's env object with the
// historical fmt.Sprint coercion used by the endpoint layers.
func w12ClaudeStringEnv(arg, cwd, home string) (map[string]string, error) {
	s, err := readLauncherSettings(arg, cwd, home)
	if err != nil {
		return nil, err
	}
	env, _ := s["env"].(map[string]any)
	out := map[string]string{}
	for k, v := range env {
		out[k] = fmt.Sprint(v)
	}
	return out, nil
}

// ---- W12-2 adapters merged from assistant_w12_2_compaction_policy_forward.go ----

// Wave 12-2 root adapters for the compaction-policy extraction. The moved
// cores live in internal/node/assistant behind strongly typed ports; these
// adapters bridge them to the node's fields, methods and root-owned
// launcher-settings helpers. The root keeps the assistantCompaction shell and
// every method signature white-box tests call.

// w12CompactionDeps adapts Node state to nodeassistant.CompactionDeps.
type w12CompactionDeps struct {
	n     *Node
	probe *mprobe.Probe // the full kept probe from KeptProbe, retained for c.probe
}

func (d *w12CompactionDeps) Home() string { return d.n.home }

func (d *w12CompactionDeps) AssistantAgent(ctx context.Context, launcher string) (string, error) {
	return d.n.assistantAgent(ctx, launcher)
}

func (d *w12CompactionDeps) ClaudeConfigPath(dir string) string {
	return d.n.profiles().ConfigPath(dir)
}

func (d *w12CompactionDeps) ClaudeStartDir() (string, bool) {
	dir := d.n.claudeStartDir.Load()
	if dir == nil {
		return "", false
	}
	return *dir, true
}

func (d *w12CompactionDeps) ManagedLauncher(launcher string) (proto.ManagedLauncher, bool) {
	return d.n.managed.Launcher(launcher)
}

func (d *w12CompactionDeps) LauncherEnvVars(env string) [][2]string { return launcherEnvVars(env) }

func (d *w12CompactionDeps) ProviderEnv(l proto.ManagedLauncher, model, effort string, mainConversation bool) map[string]string {
	return providerEnv(l, model, effort, mainConversation)
}

func (d *w12CompactionDeps) SettingsArg(args []string) string { return settingsArg(args) }

func (d *w12CompactionDeps) ManagedBaseURL(l proto.ManagedLauncher) string { return managedBaseURL(l) }

func (d *w12CompactionDeps) KeptProbe(ctx context.Context, launcher string) (nodeassistant.ProbeEnv, bool) {
	p, err := d.n.keptProbe(ctx, launcher)
	if err != nil {
		return nodeassistant.ProbeEnv{}, false
	}
	probe := p
	d.probe = &probe
	return nodeassistant.NewProbeEnv(p.Args, p.Env, p.Shell, p.Unset), true
}

func (d *w12CompactionDeps) CodexHome() string { return d.n.codexHome() }

func (d *w12CompactionDeps) CompactionEnvReader() nodeassistant.SettingsEnvReader {
	return nodeSettingsEnvReader
}

func (d *w12CompactionDeps) StringEnvReader() nodeassistant.SettingsEnvReader {
	return w12ClaudeStringEnv
}

func (d *w12CompactionDeps) ManagedEnvLayers() nodeassistant.ManagedEnvLayers {
	return claudeManagedEnvLayers
}

// w12SettingsDoc implements nodeassistant.SettingsDoc over the root untyped
// settings map. The JSON map stays on the node side.
type w12SettingsDoc struct {
	n *Node
	s map[string]any
}

func (d *w12SettingsDoc) EnsureEnv() {
	env, _ := d.s["env"].(map[string]any)
	if env == nil {
		env = map[string]any{}
		d.s["env"] = env
	}
}

func (d *w12SettingsDoc) SetEnv(key, value string) {
	env, _ := d.s["env"].(map[string]any)
	if env == nil {
		env = map[string]any{}
		d.s["env"] = env
	}
	env[key] = value
}

func (d *w12SettingsDoc) EnvString(key string) (string, bool) {
	env, _ := d.s["env"].(map[string]any)
	v, ok := env[key]
	if !ok {
		return "", false
	}
	s, _ := settingsEnvString(v)
	return s, true
}

func (d *w12SettingsDoc) DisablePlugins(names []string) {
	plugins, _ := d.s["enabledPlugins"].(map[string]any)
	if plugins == nil {
		plugins = map[string]any{}
	}
	for _, name := range names {
		plugins[name] = false
	}
	d.s["enabledPlugins"] = plugins
}

func (d *w12SettingsDoc) SetSkillOverrides(names []string) {
	overrides, _ := d.s["skillOverrides"].(map[string]any)
	if overrides == nil {
		overrides = map[string]any{}
	}
	for _, name := range names {
		overrides[name] = "off"
	}
	d.s["skillOverrides"] = overrides
}

func (d *w12SettingsDoc) Delete(key string) { delete(d.s, key) }

func (d *w12SettingsDoc) SetString(key, value string) { d.s[key] = value }

func (d *w12SettingsDoc) UserSetup(cwd, profile string) {
	d.n.assistantUserSetup(d.s, cwd, profile)
}

func (d *w12SettingsDoc) Marshal() ([]byte, error) { return json.Marshal(d.s) }

// w12CompactionSettingsDeps adapts Node state to
// nodeassistant.CompactionSettingsDeps.
type w12CompactionSettingsDeps struct {
	n *Node
}

func (d *w12CompactionSettingsDeps) LoadSettings(arg, cwd string) (nodeassistant.SettingsDoc, error) {
	s := map[string]any{}
	if arg != "" {
		var err error
		s, err = readLauncherSettings(arg, cwd, d.n.home)
		if err != nil {
			if !os.IsNotExist(err) {
				return nil, err
			}
			s = map[string]any{}
		}
	}
	return &w12SettingsDoc{n: d.n, s: s}, nil
}

func (d *w12CompactionSettingsDeps) MergeOwnSettings(doc nodeassistant.SettingsDoc, ownSettings, cwd string) error {
	if ownSettings == "" {
		return nil
	}
	rootDoc, ok := doc.(*w12SettingsDoc)
	if !ok {
		return nil
	}
	theirs, err := readLauncherSettings(ownSettings, cwd, d.n.home)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if theirs != nil {
		mergedEnv := map[string]any{}
		if env, ok := theirs["env"].(map[string]any); ok {
			for k, v := range env {
				mergedEnv[k] = v
			}
		}
		if env, ok := rootDoc.s["env"].(map[string]any); ok {
			for k, v := range env {
				mergedEnv[k] = v
			}
		}
		rootDoc.s = mergeClaudeSettings(theirs, rootDoc.s)
		rootDoc.s["env"] = mergedEnv
	}
	return nil
}

func (d *w12CompactionSettingsDeps) Origin(id string) string { return d.n.assistantOrigin(id) }

func (d *w12CompactionSettingsDeps) Visitor(id string) bool { return d.n.sessionFlags().Visitor(id) }

func (d *w12CompactionSettingsDeps) LocalMemoryOff(cwd string) bool {
	return d.n.localMemoryOff(context.Background(), cwd)
}

func (d *w12CompactionSettingsDeps) ConversationMemoryDir(id, cwd string) string {
	return d.n.memoryOwner().ConversationDir(id, cwd)
}

func (d *w12CompactionSettingsDeps) InboxOrigin() string { return originInbox }

func (d *w12CompactionSettingsDeps) AddNoProxy(base string, lookup func(string) string) (string, string) {
	return addNoProxy(base, lookup)
}

func (d *w12CompactionSettingsDeps) Write(id string, b []byte) (string, error) {
	dir := d.n.dir
	if dir == "" {
		dir = filepath.Join(d.n.home, ".persona")
	}
	return writeSettings(dir, "assistant-compact-"+id+".json", b)
}
