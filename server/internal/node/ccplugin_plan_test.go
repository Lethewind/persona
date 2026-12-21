//go:build !windows && (!node_shard || node_claude)

package node

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCCPluginDesktopExitPlanMode(t *testing.T) {
	for _, tc := range []struct{ name, entrypoint, then, answer, want string }{
		{"desktop default", "claude-desktop", "", "", "auto"},
		{"desktop third party", "claude-desktop-3p", "", "", "auto"},
		{"desktop bypass answer", "claude-desktop", "", proto.ModeBypass, "auto"},
		{"desktop saved bypass", "claude-desktop", proto.ModeBypass, "acceptEdits", "auto"},
		{"desktop accept edits", "claude-desktop", "", "acceptEdits", "acceptEdits"},
		{"desktop saved default", "claude-desktop", "default", "auto", "default"},
		{"terminal default", "cli", "", "", proto.ModeBypass},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, _ := testNode(t)
			n.state.put(sidA, sessionState{PlanThen: tc.then})
			h := withFakeHub(t, n)
			h.mu.Lock()
			h.answer = func(ix proto.Interaction) proto.Resolution {
				if ix.Kind != proto.IxPlan || ix.Plan != "Step 1" || ix.PlanThen != tc.then {
					t.Errorf("plan interaction: %+v", ix)
				}
				return proto.Resolution{Approve: proto.Bool(true), Mode: tc.answer}
			}
			h.mu.Unlock()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			decision, retry := n.askCCPluginPermission(ctx, claudeProc{Entrypoint: tc.entrypoint},
				hookInput{SessionID: sidA, ToolName: "ExitPlanMode", ToolInput: hookwire.Payload(`{"plan":"Step 1"}`)},
				proto.Interaction{ID: "ix_plan_test", SessionID: sidA, Agent: "claude",
					CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(3 * time.Second)})
			if retry || decision["behavior"] != "allow" {
				t.Fatalf("plan decision: %v, retry=%v", decision, retry)
			}
			perms, ok := decision["updatedPermissions"].([]any)
			if !ok || len(perms) != 1 {
				t.Fatalf("plan permissions: %v", decision)
			}
			perm, _ := perms[0].(map[string]any)
			if perm["type"] != "setMode" || perm["mode"] != tc.want || perm["destination"] != "session" {
				t.Fatalf("plan permission: %v, want %q", perm, tc.want)
			}
		})
	}
}
