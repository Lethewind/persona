//go:build !node_shard || node_launcher

package node

import (
	"maps"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// unreportedProviders: providers whose models report none of #8778's new fields, with what providerEnv and
// envClearFor gave them before #8798 (golden, from origin/main at c1bd826ff). The last one's own env sets the reply
// limit between two other variables (#8816: its place in the clear list is the env's).
func unreportedProviders() []struct {
	l     proto.ManagedLauncher
	model string
	main  bool
} {
	const gw = "https://gw.example.com"
	models := []proto.ProviderModel{
		{ID: "big", ContextWindow: 1000000, Efforts: []string{"low", "high"}, DefaultEffort: "high"},
		{ID: "small", ContextWindow: 128000, DefaultEffort: "low"},
		{ID: "std", ContextWindow: 200000},
	}
	return []struct {
		l     proto.ManagedLauncher
		model string
		main  bool
	}{
		{proto.ManagedLauncher{Name: "p", Kind: "api", BaseURL: gw, APIKey: "sk-test-k", Model: "big", Models: models}, "", false},
		{proto.ManagedLauncher{Name: "p", Kind: "api", BaseURL: gw, APIKey: "sk-test-k", Model: "big", Models: models}, "small", true},
		{proto.ManagedLauncher{Name: "p", BaseURL: gw, APIKey: "sk-test-k", Auth: "bearer", Model: "std", Models: models,
			OpusModel: "small", SubagentModel: "std", SmallModel: "small", CustomModel: "c1", Effort: "high",
			Env: "FOO=1\nCLAUDE_CODE_EFFORT_LEVEL=max", TimeoutMS: 60000, Proxy: "http://proxy.example.com:8080"}, "", false},
		{proto.ManagedLauncher{Name: "p", BaseURL: gw, Model: "claude-opus-5-5", Models: []proto.ProviderModel{{ID: "claude-opus-5-5"}}}, "", true},
		{proto.ManagedLauncher{Name: "p", Kind: "api", BaseURL: gw, APIKey: "sk-test-k", Model: "other", NoProxy: "localhost"}, "", false},
		{proto.ManagedLauncher{Name: "p", Kind: "api", BaseURL: gw, APIKey: "sk-test-k", Model: "big",
			Models: []proto.ProviderModel{{ID: "big", ContextWindow: 1000000}, {ID: "small", ContextWindow: 128000}},
			Env:    "FOO=1\nCLAUDE_CODE_MAX_OUTPUT_TOKENS=64000\nBAR=2"}, "", false},
	}
}

func managedNode(l proto.ManagedLauncher) *Node {
	n := &Node{}
	n.setManaged([]proto.ManagedLauncher{l})
	return n
}

// The rule suite moved to modelswitch keeps the golden env/clear assertions for the same providers; this keeps the
// node-side launcher.env projection: none of them reports a model without effort levels, so no list is sent.
func TestLauncherEnvUnreportedProvidersNoEffort(t *testing.T) {
	for i, f := range unreportedProviders() {
		if got, _ := managedNode(f.l).launcherEnv(f.l.Name)["no_effort"].([]string); got != nil {
			t.Errorf("%d: launcher.env no_effort %q", i, got)
		}
	}
}

func TestLauncherEnvClearIncludesReportedOutputLimit(t *testing.T) {
	reported := proto.ManagedLauncher{Name: "p", Kind: "api", BaseURL: "https://gw.example.com", Model: "r",
		Models: []proto.ProviderModel{{ID: "r", ContextWindow: 1000000, MaxOutputTokens: 100000}}}
	if c, _ := managedNode(reported).launcherEnv("p")["clear"].([]string); !slices.Contains(c, maxOutputEnv) {
		t.Errorf("launcher.env clear: %q", c)
	}
}

// launcher.env names the models; argv then carries no --effort for them. The pure effort table lives in modelswitch.
func TestLauncherEnvEffortAndLaunchArgv(t *testing.T) {
	l := proto.ManagedLauncher{Name: "p", Kind: "api", BaseURL: "https://gw.example.com", Model: "flat", Effort: "high",
		Models: []proto.ProviderModel{{ID: "flat", NoEffort: true}, {ID: "deep", Efforts: []string{"low", "high"}}}}
	out := managedNode(l).launcherEnv("p")
	ids, _ := out["no_effort"].([]string)
	if out["effort"] != "high" || !slices.Equal(ids, []string{"flat"}) {
		t.Fatalf("launcher.env: effort %v, no_effort %v", out["effort"], out["no_effort"])
	}
	launchEnv, _ := out["env"].([]string)
	for _, c := range []struct {
		args []string
		want bool
	}{{nil, false}, {[]string{"--model", "deep"}, true}} {
		argv := launchArgv("claude", c.args, nil, launchEffort("high", ids, sessionModel(c.args, nil, launchEnv)), "flat", nil, "")
		if got := slices.Contains(argv, "--effort"); got != c.want {
			t.Errorf("argv %q: --effort %v, want %v", argv, got, c.want)
		}
	}
	// A provider with no such model sends no list, as before.
	l.Models[0].NoEffort = false
	if _, sent := managedNode(l).launcherEnv("p")["no_effort"]; sent {
		t.Error("no_effort sent for a provider without such models")
	}
}

// The start-model output table and its pure sessionOutput rule live in modelswitch; this keeps the launcher.env
// response fields and the two cases where the response withholds the limits entirely.
func TestLauncherEnvSessionOutputLimits(t *testing.T) {
	l := proto.ManagedLauncher{Name: "p", Kind: "api", BaseURL: "https://gw.example.com", Model: "wide",
		Models: []proto.ProviderModel{{ID: "wide", ContextWindow: 2000000, MaxOutputTokens: 128000},
			{ID: "mid", ContextWindow: 1000000, MaxOutputTokens: 40000}, {ID: "short", ContextWindow: 1000000, MaxOutputTokens: 16000},
			{ID: "plain", ContextWindow: 1000000}, {ID: "narrow", ContextWindow: 128000, MaxOutputTokens: 64000}}, OpusModel: "mid"}
	out := managedNode(l).launcherEnv("p")
	env, _ := out["env"].([]string)
	clear, _ := out["clear"].([]string)
	limits, _ := out["max_output_tokens"].(map[string]int)
	if envValue(env, maxOutputEnv) != "40000" || envValue(env, outputMarkEnv) != "40000" || !slices.Contains(clear, maxOutputEnv) ||
		!maps.Equal(limits, map[string]int{"wide": 128000, "mid": 40000, "short": 16000, "narrow": 16000}) {
		t.Fatalf("launcher.env: %q / %q / %v", env, clear, limits)
	}
	own := l
	own.Env = "CLAUDE_CODE_MAX_OUTPUT_TOKENS=50000"
	if _, sent := managedNode(own).launcherEnv("p")["max_output_tokens"]; sent {
		t.Error("limits sent though the provider's env sets the value")
	}
	codex := l
	codex.Agent = "codex"
	codex.Kind = ""
	if _, sent := managedNode(codex).launcherEnv("p")["max_output_tokens"]; sent {
		t.Error("limits sent for a Codex provider")
	}
}
