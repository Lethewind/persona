//go:build !windows && (!node_shard || node_session)

package node

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// An external adapter conversation runs in the stdio session host under its adapter's runtime, which hands it over
// with the target it was started on; the target goes when the conversation ends.
func TestExternalAdapterRunsInTheSessionHost(t *testing.T) {
	// The fixture gives the node a short data dir under /tmp, where the runner's gate socket
	// (run/runners/<id>.gate) fits a unix socket address; a long t.TempDir() name does not (#23124).
	f, launcher, execution, _ := externalAssistantFixture(t)
	id := execution.External.SessionID
	cwd := t.TempDir()
	if _, err := f.n.assistantSend(context.Background(), id, cwd, launcher, "hello", nil, "default", "", execution); err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	p := f.proc(id)
	if p == nil || p.runner == nil {
		t.Fatal("the external adapter conversation is not runner-hosted")
	}
	if p.runner.runtime != externalRuntime(execution.External.AdapterID) {
		t.Fatalf("runner runtime %q, want %q", p.runner.runtime, externalRuntime(execution.External.AdapterID))
	}
	if _, ok := runnerRuntimeOf(p.runner.runtime).(externalRunner); !ok {
		t.Fatalf("runtime %q is not handed over as an external adapter", p.runner.runtime)
	}
	v, ok := externalTargets.Load(id)
	if !ok {
		t.Fatal("no target recorded for the hand over")
	}
	want := externalAdapterTarget{protocol: proto.ExternalAdapterProtocol, adapter: execution.External.AdapterID,
		target: execution.External.TargetID, revision: execution.External.Revision}
	if got := v.(externalAdapterTarget); got != want {
		t.Fatalf("target %+v, want %+v", got, want)
	}
	f.n.stopAssistant(id)
	select {
	case <-p.exited:
	case <-time.After(5 * time.Second):
		t.Fatal("the external adapter did not stop")
	}
	waitFor(t, "the target dropped with the conversation", func() bool {
		_, ok := externalTargets.Load(id)
		return !ok
	})
}
