package sessionops_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// A companion address agy-<conversation> sent over a terminal route is rewritten to the pane row,
// but the original alias stays the echo key: session.echo_status finds the receipt under the alias.
func TestSendAgyRoutedCompanionEchoStatusByAlias(t *testing.T) {
	n, h, _ := agyTerminal(t, proto.StatusIdle)
	path := writeAgyTranscript(t, os.Getenv("HOME"), agyConvID)
	confirmAgyPrompt(h, t, path, "alias echo")

	params := map[string]any{"session_id": "agy-" + agyConvID, "text": "alias echo", "client_msg_id": "m-echo-route-1"}
	for k, v := range agyRoute() {
		params[k] = v
	}
	read(t, n.call(send, params), delivered)

	echo := func() string {
		got := n.call(proto.MethodSessionEchoStatus, map[string]any{
			"session_id":    "agy-" + agyConvID,
			"client_msg_id": "m-echo-route-1",
		})
		var out struct {
			State string `json:"state"`
		}
		if got.result == "" || json.Unmarshal([]byte(got.result), &out) != nil {
			return ""
		}
		return out.State
	}
	n.until("the echo is found under the companion alias", func() bool {
		return echo() == string(proto.EchoSeen)
	})
	if state := echo(); state != string(proto.EchoSeen) {
		t.Fatalf("echo state by alias = %q, want seen", state)
	}
}

// After the pane moves to another conversation, the old companion alias with the same terminal lease
// is refused with delivered:none and nothing is typed. The conversation identity guard itself is
// covered at the owner boundary by TestAgyPaneSendRefusesAnotherConversationsEcho; this pins the
// end-to-end route behavior.
func TestSendAgyRoutedOldAliasRefusedAfterConversationSwitch(t *testing.T) {
	n, h, _ := agyTerminal(t, proto.StatusIdle)
	writeAgyTranscript(t, os.Getenv("HOME"), agyConvID)
	writeAgyTranscript(t, os.Getenv("HOME"), agyOtherConvID)

	h.configureAgy(agyOtherConvID, proto.StatusIdle, "")
	n.untilRow("the pane names the new conversation", agyRow, func(row proto.Session) bool {
		return proto.SessionNamesID(row, "agy-"+agyOtherConvID)
	})

	params := map[string]any{"session_id": "agy-" + agyConvID, "text": "stale alias", "client_msg_id": "m-stale-1"}
	for k, v := range agyRoute() {
		params[k] = v
	}
	got := n.call(send, params)
	if got.code != proto.CodeStaleRoute && got.code != "route_unavailable" {
		t.Fatalf("switched conversation: code=%q data=%q result=%q", got.code, got.data, got.result)
	}
	if !strings.Contains(got.data, `"delivered":"none"`) {
		t.Fatalf("refusal must report delivered none: %+v", got)
	}
	if prompts := h.typedMethods("agent.prompt"); len(prompts) != 0 {
		t.Fatalf("the pane got %v after the conversation switch", prompts)
	}
}

// A queued first send is replayed as queued on a retry with the same client_msg_id; the prompt is typed once.
func TestSendAgyQueuedRetryReplaysQueued(t *testing.T) {
	n, h, _ := agyTerminal(t, proto.StatusWorking)
	screen := "Working on it...\nkeep going... (alt+m to send immediately)\n"
	h.setScreen(screen, screen)

	params := map[string]any{"session_id": agyRow, "text": "keep going", "client_msg_id": "m-queued-retry"}
	read(t, n.call(send, params), queued)
	read(t, n.call(send, params), queued)
	if got := h.typedMethods("agent.prompt"); len(got) != 1 {
		t.Fatalf("agent.prompt called %d times, want 1: %v", len(got), got)
	}
}
