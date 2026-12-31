package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCompactionDeclaredPolicyAndIdleCompactable(t *testing.T) {
	for _, tt := range []struct {
		name  string
		p     sessionassistant.CompactPolicy
		env   []string
		idle  int
		codex int
	}{
		{"nothing declared", sessionassistant.CompactPolicy{}, nil, 150_000, 0},
		{"managed, nothing declared", sessionassistant.CompactPolicy{Pin: true}, nil, 150_000, 0},
		{"shell launcher's own values are not written", sessionassistant.CompactPolicy{Window: 200_000, Capacity: 1_000_000}, nil, 150_000, 0},
		{"managed 200K", sessionassistant.CompactPolicy{Window: 200_000, Capacity: 200_000, Pin: true},
			[]string{"CLAUDE_CODE_AUTO_COMPACT_WINDOW=200000", "CLAUDE_CODE_MAX_CONTEXT_TOKENS=200000"}, 150_000, 200_000},
		{"managed 1M model", sessionassistant.CompactPolicy{Window: 1_000_000, Capacity: 1_000_000, Pin: true},
			[]string{"CLAUDE_CODE_AUTO_COMPACT_WINDOW=1000000", "CLAUDE_CODE_MAX_CONTEXT_TOKENS=1000000"}, 750_000, 1_000_000},
		{"managed capacity only", sessionassistant.CompactPolicy{Capacity: 128_000, Pin: true},
			[]string{"CLAUDE_CODE_MAX_CONTEXT_TOKENS=128000"}, 96_000, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.p.Env(); strings.Join(got, " ") != strings.Join(tt.env, " ") {
				t.Fatalf("env %q, want %q", got, tt.env)
			}
			if got := tt.p.IdleThreshold(); got != tt.idle {
				t.Fatalf("idle %d, want %d", got, tt.idle)
			}
			if got := tt.p.CodexLimit(); got != tt.codex {
				t.Fatalf("codex limit %d, want %d", got, tt.codex)
			}
			proc := newProcess(agentexec.ProcessStart{Agent: "claude", CompactIdleAt: tt.p.IdleThreshold()})
			proc.context = tt.p.IdleThreshold() - 1
			if idleCompactable(proc) {
				t.Fatal("compacts below idle threshold")
			}
			proc.context++
			if !idleCompactable(proc) {
				t.Fatal("does not compact at idle threshold")
			}
		})
	}
}

func TestProviderCapacityAndManagedCompactionPolicy(t *testing.T) {
	base := proto.ManagedLauncher{
		Name:          "gateway",
		Model:         "big",
		Models:        []proto.ProviderModel{{ID: "big", ContextWindow: 1_000_000}, {ID: "small", ContextWindow: 128_000}},
		CompactWindow: 200_000,
	}
	for _, tt := range []struct {
		name, model, env string
		max, want        int
	}{
		{"real capacity not compact policy", "big", "", 0, 1_000_000},
		{"selected small model", "small", "", 0, 128_000},
		{"explicit max", "big", "", 200_000, 200_000},
		{"model beats inflated max", "small", "", 1_000_000, 128_000},
		{"env max", "big", "CLAUDE_CODE_MAX_CONTEXT_TOKENS=128000", 0, 128_000},
		{"auto env does not mean capacity", "big", "CLAUDE_CODE_AUTO_COMPACT_WINDOW=150000", 0, 1_000_000},
	} {
		t.Run(tt.name, func(t *testing.T) {
			l := base
			l.MaxContext, l.Env = tt.max, tt.env
			if got := ProviderCapacity(l, tt.model); got != tt.want {
				t.Fatalf("capacity %d, want %d", got, tt.want)
			}
			deps := &fakeCompactionDeps{
				home:    t.TempDir(),
				managed: map[string]proto.ManagedLauncher{l.Name: l},
				agent:   "claude",
			}
			res := CompactionPolicy(deps, l.Name, t.TempDir(), "", NewCompactionRequest("", false, "", tt.model, 0))
			if !res.Pin() || res.Capacity() != tt.want {
				t.Fatalf("policy pin=%v capacity=%d, want true and %d", res.Pin(), res.Capacity(), tt.want)
			}
			pol := sessionassistant.CompactPolicy{Window: res.Window(), Capacity: res.Capacity(), Pin: res.Pin()}
			if !slices.Contains(pol.Env(), "CLAUDE_CODE_MAX_CONTEXT_TOKENS="+strconv.Itoa(tt.want)) {
				t.Fatalf("start env %q, want MAX_CONTEXT_TOKENS %d", pol.Env(), tt.want)
			}
			// Window must never exceed capacity.
			if res.Window() > 0 && res.Window() > res.Capacity() {
				t.Fatalf("window %d exceeded capacity %d", res.Window(), res.Capacity())
			}
		})
	}
}

func TestReportedWindowAndFollowWindow(t *testing.T) {
	for _, tt := range []struct {
		name     string
		declared int
		turns    []struct {
			model string
			usage map[string]sessionassistant.ModelUsage
		}
		want int
	}{
		{
			"1M model", 0,
			[]struct {
				model string
				usage map[string]sessionassistant.ModelUsage
			}{{"claude-opus-5-5", map[string]sessionassistant.ModelUsage{"claude-opus-5-5": {Input: 2, CacheRead: 170_000, ContextWindow: 1_000_000}}}},
			750_000,
		},
		{
			"200K model", 0,
			[]struct {
				model string
				usage map[string]sessionassistant.ModelUsage
			}{{"small-model", map[string]sessionassistant.ModelUsage{"small-model": {Input: 2, CacheRead: 170_000, ContextWindow: 200_000}}}},
			150_000,
		},
		{
			"the conversation's model, not a helper's", 0,
			[]struct {
				model string
				usage map[string]sessionassistant.ModelUsage
			}{{"claude-opus-5-5", map[string]sessionassistant.ModelUsage{
				"claude-opus-5-5":  {Input: 2, CacheRead: 170_000, ContextWindow: 1_000_000},
				"claude-haiku-4-5": {Input: 900_000, ContextWindow: 200_000},
			}}},
			750_000,
		},
		{
			"gateway renames the model: the one that read most", 0,
			[]struct {
				model string
				usage map[string]sessionassistant.ModelUsage
			}{{"gw/opus", map[string]sessionassistant.ModelUsage{
				"claude-opus-5-5":  {Input: 2, CacheRead: 170_000, ContextWindow: 1_000_000},
				"claude-haiku-4-5": {Input: 3_000, ContextWindow: 200_000},
			}}},
			750_000,
		},
		{
			"no window reported: the default stands", 0,
			[]struct {
				model string
				usage map[string]sessionassistant.ModelUsage
			}{{"x", map[string]sessionassistant.ModelUsage{"x": {Input: 2}}}, {"x", nil}},
			150_000,
		},
		{
			"declared window below the model's", 200_000,
			[]struct {
				model string
				usage map[string]sessionassistant.ModelUsage
			}{{"claude-opus-5-5", map[string]sessionassistant.ModelUsage{"claude-opus-5-5": {Input: 2, ContextWindow: 1_000_000}}}},
			150_000,
		},
		{
			"model below the declared window", 1_000_000,
			[]struct {
				model string
				usage map[string]sessionassistant.ModelUsage
			}{{"small-model", map[string]sessionassistant.ModelUsage{"small-model": {Input: 2, ContextWindow: 200_000}}}},
			150_000,
		},
		{
			"a later turn's window", 0,
			[]struct {
				model string
				usage map[string]sessionassistant.ModelUsage
			}{
				{"m", map[string]sessionassistant.ModelUsage{"m": {Input: 2, ContextWindow: 200_000}}},
				{"m", map[string]sessionassistant.ModelUsage{"m": {Input: 2, ContextWindow: 1_000_000}}},
			},
			750_000,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pol := sessionassistant.CompactPolicy{Window: tt.declared}
			idleAt := pol.IdleThreshold()
			declared := pol.DeclaredWindow()
			for _, turn := range tt.turns {
				reported := ReportedWindow(turn.usage, turn.model)
				if next, changed := FollowWindow(declared, idleAt, reported); changed {
					idleAt = next
				}
			}
			if idleAt != tt.want {
				t.Fatalf("idle threshold %d, want %d", idleAt, tt.want)
			}
		})
	}
}

func TestCapWindowAndMainWindowOn(t *testing.T) {
	// CapWindow keeps smaller declared window and ignores 0 or ineligible starts.
	if w, pin := sessionassistant.CapWindow(120_000, 200_000, true); pin || w != 120_000 {
		t.Fatalf("smaller declared window overwritten: w=%d pin=%v", w, pin)
	}
	if w, pin := sessionassistant.CapWindow(500_000, 200_000, true); !pin || w != 200_000 {
		t.Fatalf("eligible larger declared window not capped: w=%d pin=%v", w, pin)
	}
	if w, pin := sessionassistant.CapWindow(0, 200_000, false); pin || w != 0 {
		t.Fatalf("ineligible launcher capped: w=%d pin=%v", w, pin)
	}
	if w, pin := sessionassistant.CapWindow(0, 0, true); pin || w != 0 {
		t.Fatalf("zero manager window capped: w=%d pin=%v", w, pin)
	}

	// MainWindowOn applies to managed launchers and unmanaged native Claude, never external or Codex launchers.
	deps := &fakeCompactionDeps{
		home:    t.TempDir(),
		managed: map[string]proto.ManagedLauncher{"gw": {Name: "gw"}},
		agent:   "claude",
	}
	if got := MainWindowOn(deps, "gw", 200_000); got != 200_000 {
		t.Fatalf("managed MainWindowOn = %d, want 200000", got)
	}
	if got := MainWindowOn(deps, "claude", 200_000); got != 200_000 {
		t.Fatalf("unmanaged claude MainWindowOn = %d, want 200000", got)
	}
	if got := MainWindowOn(deps, proto.ExternalLauncherPrefix+strings.Repeat("a", 32), 200_000); got != 0 {
		t.Fatalf("external MainWindowOn = %d, want 0", got)
	}
	for _, agent := range []string{"codex", "traex"} {
		deps.agent = agent
		if got := MainWindowOn(deps, agent, 200_000); got != 0 {
			t.Fatalf("unmanaged %s MainWindowOn = %d, want 0", agent, got)
		}
	}
	deps.agentErr = errors.New("probe failed")
	if got := MainWindowOn(deps, "unknown", 200_000); got != 0 {
		t.Fatalf("errored probe MainWindowOn = %d, want 0", got)
	}
}

// The threshold of a window the manager holds the conversation to does not rise with a model that has more, and falls
// with one that has less. Without one it is the model's, or the launcher's own when that is smaller.
func TestIdleThresholdFollowsTheModel(t *testing.T) {
	for _, tt := range []struct {
		name            string
		declared, limit int
		at, at1M, at200 int
	}{
		{"nothing declared, held", 0, 400_000, 300_000, 300_000, 150_000},
		{"1M declared, held", 1_000_000, 400_000, 300_000, 300_000, 150_000},
		{"200K declared, held", 200_000, 400_000, 150_000, 150_000, 150_000},
		{"nothing declared", 0, 0, 150_000, 750_000, 150_000},
		{"1M declared", 1_000_000, 0, 750_000, 750_000, 150_000},
	} {
		window, pinned := sessionassistant.CapWindow(tt.declared, tt.limit, true)
		p := sessionassistant.CompactPolicy{Window: window, PinWindow: pinned}
		after := func(reported int) int {
			if next, changed := FollowWindow(p.DeclaredWindow(), p.IdleThreshold(), reported); changed {
				return next
			}
			return p.IdleThreshold()
		}
		if got := [3]int{p.IdleThreshold(), after(1_000_000), after(200_000)}; got != [3]int{tt.at, tt.at1M, tt.at200} {
			t.Errorf("%s: %v, want %v", tt.name, got, [3]int{tt.at, tt.at1M, tt.at200})
		}
	}
}

func TestClaudeEnvLayersAndEndpoint(t *testing.T) {
	if got := EnvValueString(float64(200_000.9)); got != "200000" {
		t.Fatalf("EnvValueString(float64) = %q, want 200000", got)
	}
	if got := EnvValueString(float64(-5)); got != "0" {
		t.Fatalf("EnvValueString(negative float64) = %q, want 0", got)
	}

	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	cwd := filepath.Join(dir, "proj")
	profile := filepath.Join(home, ".claude")
	writeJSON := func(p string, env map[string]string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(map[string]any{"env": env})
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ownFile := filepath.Join(dir, "own.json")
	writeJSON(ownFile, map[string]string{"ANTHROPIC_BASE_URL": "https://own.example"})
	writeJSON(filepath.Join(profile, "settings.json"), map[string]string{"ANTHROPIC_BASE_URL": "https://user.example", "ENABLE_TOOL_SEARCH": "true"})
	reader := func(arg, _, _ string) (map[string]string, error) {
		b, err := os.ReadFile(arg)
		if err != nil {
			return nil, err
		}
		var doc struct {
			Env map[string]string `json:"env"`
		}
		if err := json.Unmarshal(b, &doc); err != nil {
			return nil, err
		}
		return doc.Env, nil
	}
	p := NewProbeEnv(nil, map[string]string{"ANTHROPIC_BASE_URL": "https://probe.example"}, map[string]string{"FALLBACK_KEY": "shell-val", "DROPPED": "no"}, []string{"DROPPED"})
	ep, ownTS := ClaudeEndpoint(p, ownFile, profile, cwd, home, "ENABLE_TOOL_SEARCH", reader, func() []string { return nil })
	if ep != "https://own.example" || !ownTS {
		t.Fatalf("ClaudeEndpoint = (%q, %v), want (https://own.example, true)", ep, ownTS)
	}
	if got := ClaudeEffectiveEnv(p, ownFile, profile, cwd, home, "ENABLE_TOOL_SEARCH", "FALLBACK_KEY", reader, func() []string { return nil }); got != "shell-val" {
		t.Fatalf("ClaudeEffectiveEnv(FALLBACK_KEY) = %q, want shell-val", got)
	}
	if got := ClaudeEffectiveEnv(p, ownFile, profile, cwd, home, "ENABLE_TOOL_SEARCH", "DROPPED", reader, func() []string { return nil }); got != "" {
		t.Fatalf("unset key leaked from shell: %q", got)
	}
}

type fakeSettingsDoc struct {
	data map[string]any
}

func (d *fakeSettingsDoc) EnsureEnv() {
	if _, ok := d.data["env"].(map[string]any); !ok {
		d.data["env"] = map[string]any{}
	}
}
func (d *fakeSettingsDoc) SetEnv(k, v string) {
	d.EnsureEnv()
	d.data["env"].(map[string]any)[k] = v
}
func (d *fakeSettingsDoc) EnvString(k string) (string, bool) {
	env, _ := d.data["env"].(map[string]any)
	v, ok := env[k]
	if !ok {
		return "", false
	}
	s, _ := v.(string)
	return s, true
}
func (d *fakeSettingsDoc) DisablePlugins(names []string) {
	m := map[string]any{}
	for _, n := range names {
		m[n] = false
	}
	d.data["enabledPlugins"] = m
}
func (d *fakeSettingsDoc) SetSkillOverrides(names []string) {
	m := map[string]any{}
	for _, n := range names {
		m[n] = "off"
	}
	d.data["skillOverrides"] = m
}
func (d *fakeSettingsDoc) Delete(k string)          { delete(d.data, k) }
func (d *fakeSettingsDoc) SetString(k, v string)    { d.data[k] = v }
func (d *fakeSettingsDoc) UserSetup(string, string) {}
func (d *fakeSettingsDoc) Marshal() ([]byte, error) {
	return json.Marshal(d.data)
}

type fakeCompactionSettingsDeps struct {
	origin       string
	visitor      bool
	memoryOffDir string
	memDir       string
	writtenData  []byte
}

func (d *fakeCompactionSettingsDeps) LoadSettings(string, string) (SettingsDoc, error) {
	return &fakeSettingsDoc{data: map[string]any{"env": map[string]any{"KEEP": "yes"}}}, nil
}
func (d *fakeCompactionSettingsDeps) MergeOwnSettings(SettingsDoc, string, string) error { return nil }
func (d *fakeCompactionSettingsDeps) Origin(string) string                               { return d.origin }
func (d *fakeCompactionSettingsDeps) Visitor(string) bool                                { return d.visitor }
func (d *fakeCompactionSettingsDeps) LocalMemoryOff(cwd string) bool {
	return cwd == d.memoryOffDir
}
func (d *fakeCompactionSettingsDeps) ConversationMemoryDir(string, string) string { return d.memDir }
func (d *fakeCompactionSettingsDeps) InboxOrigin() string                         { return "inbox" }
func (d *fakeCompactionSettingsDeps) AddNoProxy(base string, lookup func(string) string) (string, string) {
	return base, base
}
func (d *fakeCompactionSettingsDeps) Write(id string, b []byte) (string, error) {
	d.writtenData = b
	return "/tmp/" + id + ".json", nil
}

func TestBuildCompactionSettings(t *testing.T) {
	deps := &fakeCompactionSettingsDeps{memDir: "/mem/conv", memoryOffDir: "/cwd-private"}
	cs := NewCompactionSettings("", []string{"CLAUDE_CODE_AUTO_COMPACT_WINDOW=400000"}, true, "http://127.0.0.1:43210/x", "127.0.0.1,localhost", "127.0.0.1,localhost", false, "/prof", "", false)
	if _, err := BuildCompactionSettings(deps, "s1", "/cwd", "", cs); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(deps.writtenData, &got); err != nil {
		t.Fatal(err)
	}
	env := got["env"].(map[string]any)
	if env["CLAUDE_CODE_AUTO_COMPACT_WINDOW"] != "400000" || env["ENABLE_TOOL_SEARCH"] != "false" || env["ANTHROPIC_BASE_URL"] != "http://127.0.0.1:43210/x" || env[PromptCaching1hEnv] != "1" || env["CLAUDE_CODE_DISABLE_BUNDLED_SKILLS"] != "1" {
		t.Fatalf("unexpected settings env: %v", env)
	}
	if got["autoMemoryDirectory"] != "/mem/conv" {
		t.Fatalf("autoMemoryDirectory = %v, want /mem/conv", got["autoMemoryDirectory"])
	}
	if _, set := env["CLAUDE_CODE_DISABLE_AUTO_MEMORY"]; set {
		t.Fatal("local memory disabled for neighboring directory /cwd")
	}

	// Inbox origin disables auto-memory and deletes autoMemoryDirectory.
	inboxCS := NewCompactionSettings("", nil, false, "", "", "", true, "/prof", "inbox", true)
	if _, err := BuildCompactionSettings(deps, "s2", "/cwd", "", inboxCS); err != nil {
		t.Fatal(err)
	}
	got = nil
	if err := json.Unmarshal(deps.writtenData, &got); err != nil {
		t.Fatal(err)
	}
	env = got["env"].(map[string]any)
	if env["CLAUDE_CODE_DISABLE_AUTO_MEMORY"] != "1" || got["autoMemoryDirectory"] != nil {
		t.Fatalf("inbox auto-memory not disabled: %v", got)
	}

	if _, set := env["CLAUDE_CODE_DISABLE_BUNDLED_SKILLS"]; set {
		t.Fatal("direct profile disabled bundled skills")
	}

	// Only the configured directory disables local memory for ordinary conversations.
	if _, err := BuildCompactionSettings(deps, "s3", "/cwd-private", "", cs); err != nil {
		t.Fatal(err)
	}
	got = nil
	if err := json.Unmarshal(deps.writtenData, &got); err != nil {
		t.Fatal(err)
	}
	if got["env"].(map[string]any)["CLAUDE_CODE_DISABLE_AUTO_MEMORY"] != "1" || got["autoMemoryDirectory"] != nil {
		t.Fatalf("local memory off left auto-memory on: %v", got)
	}
}

type fakeCompactionDeps struct {
	home     string
	managed  map[string]proto.ManagedLauncher
	agent    string
	agentErr error
}

func (d *fakeCompactionDeps) Home() string { return d.home }
func (d *fakeCompactionDeps) AssistantAgent(context.Context, string) (string, error) {
	return d.agent, d.agentErr
}
func (d *fakeCompactionDeps) ClaudeConfigPath(dir string) string { return dir }
func (d *fakeCompactionDeps) ClaudeStartDir() (string, bool)     { return "", false }
func (d *fakeCompactionDeps) ManagedLauncher(name string) (proto.ManagedLauncher, bool) {
	l, ok := d.managed[name]
	return l, ok
}
func (d *fakeCompactionDeps) LauncherEnvVars(env string) [][2]string {
	var out [][2]string
	for _, line := range strings.Split(env, "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			out = append(out, [2]string{k, v})
		}
	}
	return out
}
func (d *fakeCompactionDeps) ProviderEnv(l proto.ManagedLauncher, _, _ string, _ bool) map[string]string {
	out := map[string]string{}
	if l.CompactWindow > 0 {
		out["CLAUDE_CODE_AUTO_COMPACT_WINDOW"] = strconv.Itoa(l.CompactWindow)
	}
	for _, kv := range d.LauncherEnvVars(l.Env) {
		out[kv[0]] = kv[1]
	}
	return out
}
func (d *fakeCompactionDeps) SettingsArg([]string) string                   { return "" }
func (d *fakeCompactionDeps) ManagedBaseURL(l proto.ManagedLauncher) string { return l.BaseURL }
func (d *fakeCompactionDeps) KeptProbe(context.Context, string) (ProbeEnv, bool) {
	return ProbeEnv{}, false
}
func (d *fakeCompactionDeps) CodexHome() string { return filepath.Join(d.home, ".codex") }
func (d *fakeCompactionDeps) CompactionEnvReader() SettingsEnvReader {
	return func(string, string, string) (map[string]string, error) { return nil, os.ErrNotExist }
}
func (d *fakeCompactionDeps) StringEnvReader() SettingsEnvReader {
	return func(string, string, string) (map[string]string, error) { return nil, os.ErrNotExist }
}
func (d *fakeCompactionDeps) ManagedEnvLayers() ManagedEnvLayers {
	return func() []string { return nil }
}
