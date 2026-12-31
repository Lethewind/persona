//go:build !node_shard || node_assistant

package node

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

// A process that ended and is still registered cannot be made from outside: nothing says its turn is over.
func TestSegmentTurnOfAnEndedProcessStillHeld(t *testing.T) {
	n := codexTestNode(t)
	recordtest.Put(n.state, testThread, recordtest.Row{Launcher: "claude"})
	proc := testProc(agentexec.ProcessStart{ID: testThread, Agent: "claude"})
	proc.WaitedFor()
	n.mu.Lock()
	n.processes.Register(testThread, "", proc)
	n.mu.Unlock()
	data, err := nodeCall(t, n, "assistant.segment.turn", map[string]any{"session_id": testThread})
	var got struct{ Status, Reason string }
	if err != nil || json.Unmarshal(data, &got) != nil || got.Status != proto.StatusUnknown || got.Reason != "segment_turn_unverified" {
		t.Fatalf("got %s, %v; want unknown and unverified", data, err)
	}
}
