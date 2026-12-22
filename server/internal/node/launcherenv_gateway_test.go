//go:build !node_shard || node_launcher

package node

import (
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// --model on a managed provider behind a gateway (#10365): a tier alias is the model the provider's environment gives
// that tier, or none (its default model) when it gives none; a model ID, plain claude, an Anthropic-API provider and
// another agent keep theirs. The launch's last guard does the same to what reaches `personad launch`.
// TestProviderModelArg keeps the Node-side claudeModelArg and gatewayModelArgs guards; the pure providerModelArg
// table moved to modelswitch as TestProviderModelArgResolution.
func TestProviderModelArg(t *testing.T) {
	const gw = "https://gw.example.com"
	withTiers := proto.ManagedLauncher{Name: "gw", BaseURL: gw, Model: "route/claude-opus-5-5", HaikuModel: "small", OpusModel: "opus"}
	none := proto.ManagedLauncher{Name: "none", BaseURL: gw, Model: "opus"}
	anthropic := proto.ManagedLauncher{Name: "a", Kind: "api", APIKey: "sk-test-k"}
	n := managedNode(withTiers)
	if got := n.claudeModelArg("gw", "opus"); got != "route/claude-opus-5-5" {
		t.Errorf("claudeModelArg(gw, opus) = %q", got)
	}
	if got := n.claudeModelArg("claude", "opus"); got != "opus" {
		t.Errorf("plain claude: %q", got)
	}

	warned := []string{}
	warn := func(m string) { warned = append(warned, m) }
	env := managedEnv(withTiers)
	if got := gatewayModelArgs([]string{"-p", "--model", "haiku", "--model=opus", "--", "--model", "opus"}, env, warn); !slices.Equal(got,
		[]string{"-p", "--model", "small", "--model=route/claude-opus-5-5", "--", "--model", "opus"}) || len(warned) != 0 {
		t.Errorf("mapped: %q, warned %q", got, warned)
	}
	if got := gatewayModelArgs([]string{"--model", "opus[1m]", "--model=opusplan[1m]"}, env, warn); !slices.Equal(got,
		[]string{"--model", "route/claude-opus-5-5[1m]", "--model=route/claude-opus-5-5[1m]"}) || len(warned) != 0 {
		t.Errorf("[1m] mapped: %q, warned %q", got, warned)
	}
	if got := gatewayModelArgs([]string{"--resume", "x", "--model", "opus", "-p"}, managedEnv(none), warn); !slices.Equal(got,
		[]string{"--resume", "x", "-p"}) || len(warned) != 1 || !strings.Contains(warned[0], "opus") {
		t.Errorf("dropped: %q, warned %q", got, warned)
	}
	if args := []string{"--model", "opus"}; !slices.Equal(gatewayModelArgs(args, managedEnv(anthropic), warn), args) ||
		!slices.Equal(gatewayModelArgs(args, nil, warn), args) {
		t.Error("Anthropic's own API, or an older node's answer without a Base URL, keeps the alias")
	}
}
