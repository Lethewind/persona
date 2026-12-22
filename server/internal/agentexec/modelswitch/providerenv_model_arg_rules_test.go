package modelswitch

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// TestProviderModelArgResolution is the pure providerModelArg half of the root gateway test: behind a gateway a tier
// alias resolves to the provider's model, while a concrete ID, plain Claude, an Anthropic-API provider and another
// agent keep theirs. The Node claudeModelArg and gatewayModelArgs guards stay in the node root.
func TestProviderModelArgResolution(t *testing.T) {
	t.Parallel()
	const gw = "https://gw.example.com"
	withTiers := proto.ManagedLauncher{Name: "gw", BaseURL: gw, Model: "route/claude-opus-5-5", HaikuModel: "small", OpusModel: "opus"}
	none := proto.ManagedLauncher{Name: "none", BaseURL: gw, Model: "opus"}
	marked := proto.ManagedLauncher{Name: "marked", BaseURL: gw, Model: "m1", OpusModel: "route/claude-opus-4-6",
		Models: []proto.ProviderModel{{ID: "route/claude-opus-4-6", ContextWindow: 1000000}}}
	anthropic := proto.ManagedLauncher{Name: "a", Kind: "api", APIKey: "sk-test-k"}
	codex := proto.ManagedLauncher{Name: "cx", Agent: "codex", BaseURL: gw}
	for _, tc := range []struct {
		l           proto.ManagedLauncher
		model, want string
	}{
		{withTiers, "opus", "route/claude-opus-5-5"},
		{withTiers, "opus[1m]", "route/claude-opus-5-5[1m]"}, // the 1M window asked for stays (Claude Code's own resolution)
		{withTiers, "opusplan[1m]", "route/claude-opus-5-5[1m]"},
		{marked, "opus[1m]", "route/claude-opus-4-6[1m]"}, // a tier already marked by its declared window: once
		{marked, "opus", "route/claude-opus-4-6[1m]"},
		{withTiers, "best", "route/claude-opus-5-5"},
		{withTiers, "opusplan", "route/claude-opus-5-5"},
		{withTiers, "haiku", "small"},
		{withTiers, "Sonnet", "route/claude-opus-5-5"},
		{withTiers, "default", ""},
		{withTiers, "inherit", ""},
		{withTiers, "small", "small"},
		{withTiers, "", ""},
		{none, "opus", ""},
		{none, "fable", ""},
		{anthropic, "opus", "opus"},
		{codex, "opus", "opus"},
	} {
		if got := providerModelArg(tc.l, tc.model); got != tc.want {
			t.Errorf("%s: providerModelArg(%q) = %q, want %q", tc.l.Name, tc.model, got, tc.want)
		}
	}
}
