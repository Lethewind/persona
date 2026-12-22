package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/proto"
)

// A start that fails keeps the evidence: under a current policy with the boundary on, what is kept for a protected
// conversation is brought up to date rather than forgotten. A resident hand-over's kept boundary goes first over the
// one the new Node read from the record.
func TestWriteBoundaryStartsKeptEvidence(t *testing.T) {
	n, hub := runtimeNode(t)
	hub.mu.Lock()
	hub.answer = func(method string, _ json.RawMessage) (any, error, bool) {
		if method == "assistant.lark" {
			return proto.AssistantLark{WriteBoundary: proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce}}, nil, true
		}
		return nil, nil, false
	}
	hub.mu.Unlock()
	n.policy.Keep("conv", proto.AssistantWriteBoundary{Mode: proto.AssistantWriteConfirm})
	n.launchWritePolicy(context.Background(), "conv", modelExecution{IsMain: true}) // and then the start fails
	got, ok := n.policy.Launch("conv"), n.policy.HasLaunch("conv")
	if !ok || got.Mode != proto.AssistantWriteEnforce {
		t.Fatalf("after a start under the current policy, kept %+v (%v), want it brought up to date", got, ok)
	}

	after, _ := runtimeNode(t)
	raw, _ := json.Marshal(writeBoundaryStartsRecord{Conversations: map[string]writeBoundaryStart{
		"conv": {WriteBoundary: proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce, WritableRoots: []string{"/srv/notes"}}, StartedAt: time.Now()},
	}})
	if err := os.WriteFile(execpolicy.StartsPath(after.dir), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	after.loadWriteBoundaryStarts()
	loaded := after.policy.Launch("conv")
	if len(loaded.WritableRoots) != 0 {
		t.Fatalf("the record granted directories: %+v", loaded)
	}
	sandboxed := proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce, OSSandbox: true}
	k := newAssistantKeeper()
	k.mu.Lock()
	k.launches.Keep("conv", sandboxed)
	k.mu.Unlock()
	k.adopt(after)
	adopted := after.policy.Launch("conv")
	if !adopted.Equal(sandboxed) {
		t.Fatalf("after the hand-over kept %+v, want the connection's own %+v", adopted, sandboxed)
	}
}

// After the node starts afresh, a conversation it started protected is still known as such while the manager cannot
// answer: its replacement starts with the boundary it had, and lost-task recovery and a cold compaction start it as
// the main conversation. One not in the record starts as before.
func TestWriteBoundaryStartsAfterARestart(t *testing.T) {
	n, hub := runtimeNode(t)
	hub.mu.Lock()
	hub.answer = func(method string, _ json.RawMessage) (any, error, bool) {
		if method == "assistant.lark" || method == "assistant.model" {
			return nil, errors.New("the manager cannot answer now"), true
		}
		return nil, nil, false
	}
	hub.mu.Unlock()
	confined := proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce, OSSandbox: true}
	raw, _ := json.Marshal(writeBoundaryStartsRecord{Conversations: map[string]writeBoundaryStart{"conv": {WriteBoundary: confined, StartedAt: time.Now()}}})
	if err := os.WriteFile(execpolicy.StartsPath(n.dir), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	n.loadWriteBoundaryStarts() // a new Node
	for _, id := range []string{"conv", "other"} {
		n.state.put(id, sessionState{Origin: "", OriginKnown: true}) // the main mark lost, as after a reconnect
	}
	ctx := context.Background()
	main := modelExecution{IsMain: true}
	if got := n.launchWritePolicy(ctx, "conv", main); !got.Equal(confined) {
		t.Fatalf("the replacement starts with %+v, want %+v", got, confined)
	}
	if !n.startsAsMain("conv", false, modelExecution{}, false) {
		t.Fatal("a cold compaction does not start the protected conversation as the main one")
	}
	_, execution, err := n.recoveryExecution(ctx, "conv")
	if err != nil || !execution.IsMain {
		t.Fatalf("lost-task recovery starts it with main=%v (%v), want the main conversation", execution.IsMain, err)
	}
	_, execution, err = n.recoveryExecution(ctx, "other")
	if err != nil || execution.IsMain {
		t.Fatalf("a conversation not in the record recovers with main=%v (%v), want as before", execution.IsMain, err)
	}
	if got := n.launchWritePolicy(ctx, "other", main); !got.IsZero() {
		t.Fatalf("a conversation not in the record starts with %+v", got)
	}
}

type writeBoundaryStart struct {
	WriteBoundary proto.AssistantWriteBoundary `json:"write_boundary"`
	StartedAt     time.Time                    `json:"started_at"`
}

type writeBoundaryStartsRecord struct {
	Conversations map[string]writeBoundaryStart `json:"conversations"`
}
