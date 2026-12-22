//go:build !node_shard || node_launcher

package node

import (
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// A provider stored with a trailing /v1 before the hub dropped it on saving (#4886) still launches against
// <base>/v1/messages, as its Test connection did; Codex and agy bases are not ANTHROPIC_BASE_URL and keep theirs.
func TestManagedEnvDropsATrailingV1FromMessagesBases(t *testing.T) {
	for _, c := range []struct {
		l         proto.ManagedLauncher
		key, want string
	}{
		{proto.ManagedLauncher{Name: "a", BaseURL: "https://gw.example.com/v1", APIKey: "sk-test-1"}, "ANTHROPIC_BASE_URL", "https://gw.example.com"},
		{proto.ManagedLauncher{Name: "a", BaseURL: "https://gw.example.com/team/v1", Model: "m1"}, "ANTHROPIC_BASE_URL", "https://gw.example.com/team"},
		{proto.ManagedLauncher{Name: "a", Kind: "api", API: "messages", BaseURL: "https://gw.example.com/v1"}, "ANTHROPIC_BASE_URL", "https://gw.example.com"},
		{proto.ManagedLauncher{Name: "a", Agent: "omp", BaseURL: "https://gw.example.com/v1"}, "ANTHROPIC_BASE_URL", "https://gw.example.com"},
		{proto.ManagedLauncher{Name: "a", Agent: "codex", API: "messages", BaseURL: "https://api.example.com/v1"}, "OPENAI_BASE_URL", "https://api.example.com/v1"},
		{proto.ManagedLauncher{Name: "a", Agent: "agy", BaseURL: "https://gemini.example.com/v1"}, "GOOGLE_GEMINI_BASE_URL", "https://gemini.example.com/v1"},
	} {
		if got := envValue(managedEnv(c.l), c.key); got != c.want {
			t.Errorf("%+v: %s=%q, want %q", c.l, c.key, got, c.want)
		}
		if c.key == "ANTHROPIC_BASE_URL" {
			if got := managedSettingsEnv(c.l)[c.key]; got != c.want {
				t.Errorf("settings env %+v: %s=%q, want %q", c.l, c.key, got, c.want)
			}
			if got := providerEnv(c.l, "", "", true)[c.key]; got != c.want {
				t.Errorf("main conversation %+v: %s=%q, want %q", c.l, c.key, got, c.want)
			}
		}
	}
}

// `personad launch` drops from the shell what it always did for an old launcher (its proxy and timeout stay), and
// everything providerEnv may set for a provider.
// The pure envClearFor shell matrix moved to modelswitch as TestEnvClearForProviders; this keeps the node response.
func TestEnvClearFor(t *testing.T) {
	n := &Node{}
	n.setManaged([]proto.ManagedLauncher{{Name: "p", Kind: "api"}})
	if c, _ := n.launcherEnv("p")["clear"].([]string); !slices.Equal(c, providerEnvClear) {
		t.Errorf("launcher.env clear: %q", c)
	}
}

func TestSetManagedKeepsMessagesProviders(t *testing.T) {
	n := &Node{}
	n.setManaged([]proto.ManagedLauncher{
		{Name: "launcher"},
		{Name: "api-default", Kind: "api"},
		{Name: "api-messages", Kind: "api", API: "messages"},
		{Name: "api-responses", Kind: "api", API: "responses"},
	})
	for name, want := range map[string]bool{"launcher": true, "api-default": true, "api-messages": true, "api-responses": false} {
		if _, ok := n.managedLauncher(name); ok != want {
			t.Errorf("%s managed: %v, want %v", name, ok, want)
		}
	}
}

// A profile must change actual launcher defaults, not just purpose overrides: health probes start the managed
// launcher with no model override, while small and subagent calls use these aliases.
func TestEconomyLauncherDefaultsReachHealthAndSubagents(t *testing.T) {
	l := proto.ManagedLauncher{Name: "profile-launcher", Model: "available-supervisor", SmallModel: "long-context", SubagentModel: "mechanical-model", OpusModel: "available-supervisor", SonnetModel: "available-supervisor", FableModel: "available-supervisor", HaikuModel: "long-context"}
	n := &Node{bin: "/test/personad"}
	n.setManaged([]proto.ManagedLauncher{l})
	if cmd := n.launcherCommand(l.Name); !strings.Contains(cmd, "launch "+l.Name) {
		t.Fatalf("health would bypass managed configuration: %s", cmd)
	}
	got, ok := n.managedLauncher(l.Name)
	if !ok || got.Model != l.Model || got.SubagentModel != l.SubagentModel {
		t.Fatal("node did not receive profile defaults")
	}
}
