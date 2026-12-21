package modelswitch_test

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

func modelIDs(models []proto.AgentModel) []string {
	var out []string
	for _, m := range models {
		out = append(out, m.ID)
	}
	return out
}

// The gateway's models go after the CLI's list, without those it has already (by id or as an alias resolves, with or
// without [1m]), so a list the CLI made from its cache of this gateway is not doubled.
func TestWithGatewayModelsAddsWhatIsMissing(t *testing.T) {
	cli := []proto.AgentModel{
		{ID: "default", Default: true},
		{ID: "opus", Resolved: "claude-opus-5-5[1m]"},
		{ID: "claude-opus-4-8", Description: "From gateway"},
	}
	gw := []proto.AgentModel{{ID: "claude-opus-5-5"}, {ID: "claude-opus-4-8"}, {ID: "anthropic-compat/glm-5.3"}, {ID: "anthropic-compat/glm-5.3"}}
	if got, want := modelIDs(modelswitch.WithGatewayModels(cli, gw)), []string{"default", "opus", "claude-opus-4-8", "anthropic-compat/glm-5.3"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if got := modelswitch.WithGatewayModels(cli, nil); len(got) != len(cli) {
		t.Fatalf("nothing from the gateway: %v", modelIDs(got))
	}
}

// Anthropic's own API is not a gateway: Claude Code asks it for no list, and neither does the node.
func TestGatewayModelsSkipsAnthropicsOwnAPI(t *testing.T) {
	for base, want := range map[string]bool{"https://api.anthropic.com": true, "https://API.Anthropic.com/v1": true,
		"https://gw.example.com": false, "https://anthropic.example.com": false} {
		if got := modelswitch.FirstPartyHost(base); got != want {
			t.Errorf("%s: %v", base, got)
		}
	}
}
