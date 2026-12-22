package modelswitch

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// TestEnvClearForProviders is the pure shell-clearing half of the root TestEnvClearFor: an old launcher keeps its
// proxy and timeout, a provider keeps the shell proxy unless it has its own, and a provider proxy clears both cases.
// The node launcher.env response check stays in the root.
func TestEnvClearForProviders(t *testing.T) {
	t.Parallel()
	shell := []string{"ANTHROPIC_API_KEY=x", "CLAUDE_CODE_USE_BEDROCK=1", "CLAUDE_CODE_OAUTH_TOKEN=x", "HTTPS_PROXY=p",
		"API_TIMEOUT_MS=1", "PATH=/bin"}
	if got := withoutEnv(shell, envClearFor(proto.ManagedLauncher{Name: "old"})); !slices.Equal(got,
		[]string{"HTTPS_PROXY=p", "API_TIMEOUT_MS=1", "PATH=/bin"}) {
		t.Errorf("old launcher: %q", got)
	}
	if got := withoutEnv(shell, envClearFor(proto.ManagedLauncher{Name: "p", Kind: "api"})); !slices.Equal(got, []string{"HTTPS_PROXY=p", "PATH=/bin"}) {
		t.Errorf("provider: %q", got)
	}
	if got := withoutEnv(append(shell, "https_proxy=q"), envClearFor(proto.ManagedLauncher{Name: "p", Kind: "api", Proxy: "http://127.0.0.1:1"})); !slices.Equal(got, []string{"PATH=/bin"}) {
		t.Errorf("provider with a proxy: %q", got)
	}
}

// TestProviderEnvEconomyLauncherDefaults keeps the profile-default env projection; the node health-command and
// registry assertions stay with TestEconomyLauncherDefaultsReachHealthAndSubagents.
func TestProviderEnvEconomyLauncherDefaults(t *testing.T) {
	t.Parallel()
	l := proto.ManagedLauncher{Name: "profile-launcher", Model: "available-supervisor", SmallModel: "long-context", SubagentModel: "mechanical-model", OpusModel: "available-supervisor", SonnetModel: "available-supervisor", FableModel: "available-supervisor", HaikuModel: "long-context"}
	env := providerEnv(l, "", "", false)
	for key, want := range map[string]string{
		"ANTHROPIC_MODEL": "available-supervisor", "ANTHROPIC_DEFAULT_OPUS_MODEL": "available-supervisor", "ANTHROPIC_DEFAULT_SONNET_MODEL": "available-supervisor", "ANTHROPIC_DEFAULT_FABLE_MODEL": "available-supervisor", "ANTHROPIC_DEFAULT_HAIKU_MODEL": "long-context", "ANTHROPIC_SMALL_FAST_MODEL": "long-context", "CLAUDE_CODE_SUBAGENT_MODEL": "mechanical-model",
	} {
		if got := env[key]; got != want {
			t.Fatalf("%s=%q want %q", key, got, want)
		}
	}
}
