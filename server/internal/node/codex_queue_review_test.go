//go:build !node_shard || node_codex

package node

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
)

// queuedEntryFixture is one app-server queue entry as the fake Codex wire sends it.
func queuedEntryFixture(id, text string) map[string]any {
	return map[string]any{"id": id, "input": []map[string]any{{"type": "text", "text": text}}}
}

// The Send-now page/turn/planning scenarios moved verbatim to
// agentexec/codex/codexdesktop/queue_review_whitebox_test.go with the same
// Test* names (#33387, W10-1a3). This file keeps the node dispatch/owner
// routing case that needs a live Node and the shared wire fixture.

func TestCodexSendNowWithoutAppServerOwnerIsUnsupported(t *testing.T) {
	// A pane Codex with no registered codex registry/owner must be refused honestly by the
	// sendQueuedNow codex branch rather than falling into the Claude key path.
	n := &Node{
		hosts:  host.NewRegistry(&bareHost{kind: host.Orca}),
		agents: map[string]host.Agent{"cx1": {Agent: "codex", PaneID: "orca:t9:l1"}},
	}
	err := n.sendQueuedNow(context.Background(), "cx1")
	if err == nil || rpcCode(err) != "send_now_unsupported" {
		t.Fatalf("expected send_now_unsupported, got %v", err)
	}
	// It must be the Codex reconcile refusal (no app-server route), not the legacy
	// "only Claude Code and Antigravity" pane-key refusal: proves the codex dispatch exists.
	if !strings.Contains(err.Error(), "app-server route") {
		t.Fatalf("expected the Codex app-server refusal, got %v", err)
	}

	// Unknown agents stay on the original hard refusal.
	n2 := &Node{agents: map[string]host.Agent{"x1": {Agent: "some-other-cli"}}}
	if err := n2.sendQueuedNow(context.Background(), "x1"); err == nil || rpcCode(err) != "send_now_unsupported" {
		t.Fatalf("unknown agent must stay unsupported, got %v", err)
	}
}
