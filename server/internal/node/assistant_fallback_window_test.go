//go:build !node_shard || node_assistant

package node

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// recordedFallbackList is a Codex launcher's list in the order of a recorded failure (#10277). The pure window-selection
// cases that use it moved to internal/node/assistantrecovery/select_model_test.go; the Node-level fit and recovery
// tests here still need the fixture.
func recordedFallbackList() (proto.LauncherModels, map[string]int) {
	list := proto.LauncherModels{Agent: "codex", Models: []proto.AgentModel{
		{ID: "native-default", Default: true},
		{ID: "earlier-1m"},
		{ID: "earlier-272k"},
		{ID: "big-1m"},
		{ID: "small-131k"},
		{ID: "small-131k-fast"},
		{ID: "wide-2m"},
		{ID: "wide-2m-reasoning"},
	}}
	windows := map[string]int{
		"native-default": 1000000, "earlier-1m": 1000000, "earlier-272k": 272000, "big-1m": 1000000,
		"small-131k": 124518, "small-131k-fast": 124518, "wide-2m": 2000000, "wide-2m-reasoning": 2000000,
	}
	return list, windows
}

func TestAssistantFallbackFitReadsTheConversationAndTheCatalog(t *testing.T) {
	list, windows := recordedFallbackList()
	wins, ctxOf := assistantRecoveryWindows, assistantRecoveryContext
	t.Cleanup(func() { assistantRecoveryWindows, assistantRecoveryContext = wins, ctxOf })
	assistantRecoveryWindows = func(context.Context, *Node, string, proto.LauncherModels) map[string]int { return windows }
	assistantRecoveryContext = func(*Node, string) (int, int) { return 193884, 1000000 }
	n := assistantNode(t)
	for _, c := range []struct {
		configured, current string
		prefer              int
	}{
		{"earlier-272k", "big-1m", 272000},   // the configured model's window, not the failed fallback's
		{"", "small-131k", 1000000},          // the launcher default it stands for
		{"custom-id", "big-1m", 1000000},     // a model the catalog does not know: the one that failed
		{"custom-id", "custom-too", 1000000}, // neither known: the window the transcript recorded
	} {
		fit := n.assistantFallbackFit(context.Background(), "id", "codex", list, c.configured, c.current)
		if fit.need != 242355 || fit.prefer != c.prefer {
			t.Errorf("%s/%s: need %d prefer %d, want 242355 and %d", c.configured, c.current, fit.need, fit.prefer, c.prefer)
		}
	}
}

// The recorded failure end to end: the chain goes to a model that holds the conversation.
func TestAssistantRecoveryChoosesAFallbackThatHoldsTheConversation(t *testing.T) {
	list, windows := recordedFallbackList()
	models, send, wins, ctxOf := assistantRecoveryModels, assistantRecoverySend, assistantRecoveryWindows, assistantRecoveryContext
	t.Cleanup(func() {
		assistantRecoveryModels, assistantRecoverySend, assistantRecoveryWindows, assistantRecoveryContext = models, send, wins, ctxOf
	})
	assistantRecoveryModels = func(context.Context, *Node, string) (proto.LauncherModels, error) { return list, nil }
	assistantRecoveryWindows = func(context.Context, *Node, string, proto.LauncherModels) map[string]int { return windows }
	assistantRecoveryContext = func(*Node, string) (int, int) { return 193884, 1000000 }
	selected := ""
	assistantRecoverySend = func(_ context.Context, _ *Node, _ *assistantProc, _, _ string, execution modelExecution) error {
		selected = execution.Model
		return nil
	}
	n := assistantNode(t)
	const id = "11111111-2222-3333-4444-555555555555"
	p := &assistantProc{id: id, agent: "codex"}
	n.processes.Register(id, "", p)
	r := &assistantTurnRecovery{retried: map[string]bool{"big-1m": true}, used: map[string]bool{"big-1m": true}, running: true,
		from: modelExecution{Model: "big-1m"}}
	n.recoveryReg().Replace(map[string]*assistantTurnRecovery{id: r})
	n.runAssistantRecovery(p, r, "codex", "", modelExecution{Model: "big-1m"}, "big-1m", false)
	if selected != "wide-2m" {
		t.Fatalf("selected %q, want wide-2m", selected)
	}
}

// The launcher's codex runs `debug models` as it runs app-server: a shell launcher through the wrapper that keeps a
// user's codex() function, a managed one through personad launch with the subcommand after its words.
func TestCodexDebugModelsScript(t *testing.T) {
	n, _ := testNode(t)
	if sh := n.codexDebugModelsScript("codex"); !strings.Contains(sh, `codex "$@" debug models "${__persona_args[@]}"`) ||
		!strings.HasSuffix(sh, "\ncodex") {
		t.Errorf("shell launcher: %s", sh)
	}
	n.setManaged([]proto.ManagedLauncher{{Name: "gw", Agent: "codex", BaseURL: "http://127.0.0.1:9/v1", APIKey: "k"}})
	if sh := n.codexDebugModelsScript("gw"); !strings.HasSuffix(sh, " launch gw debug models") {
		t.Errorf("managed launcher: %s", sh)
	}
}
