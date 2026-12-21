//go:build !node_shard || node_runtime

package node

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// A send's exec is the spec the turn runs: the runtime gets its wire model, never the canonical one, and the fingerprint
// stays what the model and effort make it.
func TestSendExecCarriesTheSpecAndItsWireModel(t *testing.T) {
	n := &Node{}
	base := modelExecution{Model: "gemini-4-neon-xhigh"}
	if got := base.withExec(nil); got.Exec != nil || got.Model != "gemini-4-neon-xhigh" {
		t.Fatalf("no exec = %+v", got)
	}
	exec := &proto.ExecTurn{Spec: proto.ExecutionSpec{Runtime: "claude", Channel: "ag", Model: "gemini-4-neon", Effort: "xhigh"},
		WireModel: "gemini-4-neon-xhigh"}
	got := modelExecution{Model: "gemini-4-neon"}.withExec(exec)
	if got.Exec == nil || got.Exec.Spec.Model != "gemini-4-neon" || got.Model != "gemini-4-neon-xhigh" {
		t.Fatalf("with exec = %+v", got)
	}
	if n.executionFingerprint("ag", got) != n.executionFingerprint("ag", base) {
		t.Fatal("exec changed the execution fingerprint")
	}
}
