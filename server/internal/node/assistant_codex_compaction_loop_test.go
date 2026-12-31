//go:build !node_shard || node_assistant

package node

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

// loopTurn starts a turn on a fake app-server's process running model, as the recorded loop did (#10278).
func loopTurn(t *testing.T, model string) (*Node, *nodeassistant.Process, *nodeassistant.CodexConn, *fakeAppServer) {
	t.Helper()
	n := codexTestNode(t)
	p, c, f := newFakeCodexOn(t, n, t.TempDir(), agentexec.CodexLink{Thread: testThread}, func(v *procNow) { v.ID = testThread; v.Model = modelExecution{Model: model} })
	n.processes.Register(testThread, "", p)
	t.Cleanup(func() {
		if n.recoveries().Of(testThread) != nil {
			t.Error("a stopped compaction loop entered model recovery")
		}
	})
	codexEvent(t, c, "turn/started", map[string]any{"threadId": testThread, "turn": map[string]any{"id": "turn-1"}})
	return n, p, c, f
}

func codexEvent(t *testing.T, c *nodeassistant.CodexConn, method string, params map[string]any) {
	t.Helper()
	b, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	var owner *Node // the connection's own
	owner.codexNotified(c, method, b)
}

// compactThenRequest is one step of the turn: Codex compacts (the item, then its usage reset), then the next request
// reports how much it sent.
func compactThenRequest(t *testing.T, c *nodeassistant.CodexConn, input int64) {
	t.Helper()
	codexEvent(t, c, "item/completed", map[string]any{"threadId": testThread, "item": map[string]any{"type": "contextCompaction", "id": "cc"}})
	codexEvent(t, c, "thread/compacted", map[string]any{"threadId": testThread, "turnId": "turn-1"})
	for _, in := range []int64{0, input} {
		codexEvent(t, c, "thread/tokenUsage/updated", map[string]any{"threadId": testThread, "turnId": "turn-1",
			"tokenUsage": map[string]any{"last": map[string]any{"inputTokens": in}, "modelContextWindow": 124518}})
	}
}

func waitInterrupt(t *testing.T, f *fakeAppServer) {
	t.Helper()
	waitFor(t, "the loop's turn/interrupt", func() bool { return len(f.sent("turn/interrupt")) > 0 })
}

// The loop on a model the recovery switched to: the switch is dropped, so the next message goes to the configured
// model instead of the same fallback (applyModelRecoveryReturn would keep it there).
func TestCodexCompactionLoopLeavesTheFallback(t *testing.T) {
	n, _, c, f := loopTurn(t, "small-131k")
	recordtest.Put(n.state, testThread, recordtest.Row{Launcher: "cx_test", IsMain: true}) // a conversation the recovery keeps
	n.recordRecoverySwitch(testThread, "cx_test", "big-1m", "", "small-131k", proto.ModelRecoveryReasonRateLimit, nil, []string{"big-1m", "small-131k"})
	if !assistantrecovery.Switched(n.modelRecovery(testThread)) {
		t.Fatal("no switch recorded")
	}
	compactThenRequest(t, c, 173247)
	compactThenRequest(t, c, 170533)
	waitInterrupt(t, f)
	codexEvent(t, c, "turn/completed", map[string]any{"threadId": testThread, "turn": map[string]any{"id": "turn-1", "status": "interrupted"}})
	if r := n.modelRecovery(testThread); assistantrecovery.Switched(r) {
		t.Fatalf("the looping fallback is kept: %+v", r)
	}
}
