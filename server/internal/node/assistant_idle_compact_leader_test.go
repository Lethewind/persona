//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// A direction lead the manager attests with is_leader and the idle compaction policy goes through
// the same unattended-delivery compaction gate as main (#15318 delivered the window but the node
// state machine still required IsMain). The role is persisted by the send itself: the early
// handle-level note runs before persistence, so the in-assistantSend note must establish the
// record after IsLeader is written.
func TestIdleCompactionLeaderBeforeUnattendedDelivery(t *testing.T) {
	n, p, sink := idleCompactFixture(t)
	// An ongoing lead already has the manager-attested role and an aged idle clock from earlier
	// deliveries (a brand-new lead cannot satisfy the idle gap on its first message, as with main).
	p.model.IsMain = false
	p.model.IsLeader = true
	// The role change moves IsMain in the fingerprint; recompute so the send reuses the fixture
	// process instead of restarting it onto a sink the test does not drive.
	p.fingerprint = n.executionFingerprint(p.launcher, p.model)
	n.state.update(p.id, func(st *sessionState) bool {
		st.IsMain, st.IsLeader = false, true
		a := *st.IdleCompaction
		a.Policy, a.Tokens, a.Since = idleCompactPolicy, p.context, time.Now().Add(-time.Hour)
		st.IdleCompaction = &a
		return true
	})

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	call := func() error {
		params, _ := json.Marshal(map[string]any{
			"session_id": p.id, "text": "supervision digest", "is_leader": true,
			"idle_compaction": idleCompactPolicy,
			"message_source":  &proto.MessageSource{Kind: proto.SourceSupervision},
		})
		_, err := n.handle(ctx, "assistant.send", params)
		return err
	}
	done := make(chan error, 1)
	go func() { done <- call() }()
	select {
	case <-sink.compact:
	case <-time.After(3 * time.Second):
		t.Fatal("attested leader delivery did not start /compact")
	}
	idleCompactStream(n, p, `{"type":"system","subtype":"compact_boundary","compact_metadata":{"post_tokens":90000}}`)
	idleCompactStream(n, p, `{"type":"result","subtype":"success"}`)
	idleCompactAwait(t, done)
	if got := sink.String(); !strings.Contains(got, `"/compact"`) || !strings.Contains(got, "supervision digest") {
		t.Fatalf("leader expected one compaction then delivery: %s", got)
	}
}

// A request that carries an idle_compaction policy but no manager attestation must not open the
// leader gate: the role is manager-authoritative (Inbox and ordinary side chats stay out).
func TestIdleCompactionPolicyAloneDoesNotAdmitSideChat(t *testing.T) {
	n, p, sink := idleCompactFixture(t)
	n.state.update(p.id, func(st *sessionState) bool { st.IsMain, st.IsLeader = false, false; return true })
	// Direct gate call with a policy but no leader attestation, mirroring the ctx value node.go builds.
	ctx := context.WithValue(t.Context(), idleCompactionInputKey{}, idleCompactionInput{
		At: time.Now(), Policy: &idleCompactPolicy, Source: &proto.MessageSource{Kind: proto.SourceSupervision},
	})
	if err := n.idleCompactBeforeInput(ctx, p); err != nil {
		t.Fatal(err)
	}
	if got := sink.String(); strings.Contains(got, `"/compact"`) {
		t.Fatalf("a policy without is_leader must not compact a side chat: %s", got)
	}
}

// A leader start through the RPC carries main_compact_window into the process environment just
// like main (the manager sends it with is_leader), and the role flag itself is absent from the
// execution fingerprint so a role change never restarts the process.
func TestLeaderCompactWindowRPC(t *testing.T) {
	f := cliTest(t)
	f.fakeLaunch(t)
	f.n.setManaged([]proto.ManagedLauncher{{Name: "gw", Model: "big", Models: []proto.ProviderModel{{ID: "big", ContextWindow: 1_000_000}}}})
	raw, err := nodeCall(t, f.n, "assistant.send", map[string]any{
		"launcher": "gw", "cwd": t.TempDir(), "text": "lead hello",
		"is_leader": true, "main_compact_window": 400_000, "model_fingerprint": "fp",
	})
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		SessionID string `json:"session_id"`
	}
	_ = json.Unmarshal(raw, &out)
	p := f.proc(out.SessionID)
	if envValue(p.cmd.Env, "CLAUDE_CODE_AUTO_COMPACT_WINDOW") != "400000" || p.compactIdleAt != 300_000 {
		t.Fatalf("leader start env/idle: env=%v idle=%d", p.cmd.Env, p.compactIdleAt)
	}
	st, _ := f.n.state.get(out.SessionID)
	if st.IsMain || !st.IsLeader || st.MainCompactWindow != 400_000 {
		t.Fatalf("leader record: %+v", st)
	}
	if a, b := f.n.executionFingerprint("gw", modelExecution{IsLeader: true, MainCompactWindow: 400_000}),
		f.n.executionFingerprint("gw", modelExecution{MainCompactWindow: 400_000}); a != b {
		t.Fatalf("IsLeader changed the fingerprint: %s vs %s", a, b)
	}
}
