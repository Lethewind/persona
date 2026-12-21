package orcahost

import (
	"github.com/nwverse/persona/server/internal/agentexec/termhost/orcahost/orcaisotest"
	"testing"
)

func TestOrcaBridgeIdleProbeReadsNativeChildren(t *testing.T) {
	f := orcaisotest.NewChats(t).Fake
	b := NewBridge(&Runtime{MetaPath: f.MetaPath}, nil, startLocal{}, t.Logf)
	for _, tc := range []struct {
		state string
		idle  bool
	}{{"done", true}, {"working", false}, {"blocked", false}, {"unknown", false}} {
		f.SetWorktrees(map[string]any{"worktreeId": "repo::/w/app", "agents": []any{map[string]any{"paneKey": "structured-agent-session-" + orcaStartHubID + ":1", "state": tc.state, "mainAgent": map[string]any{"state": "done"}}}})
		out, err := b.request(t.Context(), "runtime.check_idle", []byte("{}"))
		reply, ok := out.(map[string]bool)
		if err != nil || !ok || reply["idle"] != tc.idle {
			t.Fatalf("state %s: reply=%v, err=%v", tc.state, out, err)
		}
	}
}
