//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// sessionGetsFor counts the session.get calls the node was asked for conversation to.
func sessionGetsFor(f *fakeHub, to string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c.Method != DeviceSessionGet {
			continue
		}
		var a struct {
			SessionID string `json:"session_id"`
		}
		if json.Unmarshal(c.Params, &a) == nil && a.SessionID == to {
			n++
		}
	}
	return n
}

// digestSessionGets delivers a one-signal digest to an idle conv1 and counts the session.get calls it made, failing
// unless the digest went straight in.
func digestSessionGets(t *testing.T, s *Service, f *fakeHub, sig superviseSignal) int {
	t.Helper()
	ctx := context.Background()
	s.updateSupervisePending(func(pending map[string]superviseSignal) { pending[sig.id()] = sig })
	before, sent := sessionGetsFor(f, "conv1"), len(f.noticesTo("conv1"))
	failSupervisionIf(t, !s.deliverDigest(ctx, s.settings(ctx), "conv1", []superviseSignal{sig}, "", time.Now(), time.Time{}), "the %s digest was not delivered", sig.Kind)
	if n := f.noticesTo("conv1"); len(n) != sent+1 {
		t.Fatalf("want the %s digest sent directly, got %q", sig.Kind, n)
	}
	return sessionGetsFor(f, "conv1") - before
}

// A digest with no signal that needs delivery-time revalidation goes straight to the direct send, which looks the
// conversation up itself. The up-front lookup for #16637's partition only matters when a PR, draft, decision-reply
// or unhandled-inbox signal rides along, so an ordinary digest makes one session.get fewer than a direct-sent
// revalidation digest (here a decision reply) that goes in the same way.
func TestOrdinaryDigestSkipsThePartitionSessionLookup(t *testing.T) {
	s, f, todo := decisionAgentReplyService(t)
	t.Cleanup(func() { stopRelayTimer(s, "conv1") })
	ctx := context.Background()
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	replySig := pendingDecisionReply(t, s, todo)
	done, err := s.createTodo(ctx, "Completed task", "ship it", "conv1", "")
	requireSupervisionOK(t, err)
	s.superviseTodo(ctx, done.ID, "conv1", []string{"Merged"}, 0)
	doneSig := superviseSignal{Todo: done.ID, Kind: sigReport, Report: upReportDone, Key: "done", Detail: "Task done", At: time.Now().UTC()}

	withPartition := digestSessionGets(t, s, f, replySig)
	ordinary := digestSessionGets(t, s, f, doneSig)
	if ordinary != withPartition-1 {
		t.Errorf("an ordinary digest asked the node for conv1 %d times, a direct revalidation digest %d: want exactly one fewer",
			ordinary, withPartition)
	}
}

// The partition and the send decide on the same relay: right after the owner speaks, before the session list shows
// the round working, the conversation still lists as idle but the owner-turn gate holds relays, so the send would
// queue a digest rather than interrupt. The partition must see that hold too, or a PR-conflict signal rides into the
// send, queueDigest refuses the whole digest, and the completed-task report next to it goes back to pending with it
// until the turn ends. (Before #27788 the same held for the owner-presence window after the round.)
func TestMixedDigestPartitionsWhileTheOwnerIsStillPresent(t *testing.T) {
	ownerTurnTimes(t, time.Hour, time.Hour)
	s, f, prTask := newPRConflictTask(t, &memStore{})
	stopHolds(t, s)
	t.Cleanup(func() { stopRelayTimer(s, "conv1") })
	ctx := context.Background()
	session := func(status string) proto.Session {
		return proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: status}
	}
	f.setSessions("server", session(proto.StatusIdle))
	if err := s.applyPRStatus(ctx, prTask, TodoPRStatus{
		URL: prTask.PRURL, State: "open", HeadOID: "head-present", Conflicts: true, CheckedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	prSig, ok := pendingPRConflict(s, prTask.ID)
	failSupervisionIf(t, !ok, "missing pending PR conflict signal")
	done, err := s.createTodo(ctx, "Completed task", "ship it", "conv1", "")
	requireSupervisionOK(t, err)
	s.superviseTodo(ctx, done.ID, "conv1", []string{"Merged"}, 0)
	doneSig := superviseSignal{Todo: done.ID, Kind: sigReport, Report: upReportDone, Key: "done", Detail: "Task done", At: time.Now().UTC()}
	s.updateSupervisePending(func(pending map[string]superviseSignal) { pending[doneSig.id()] = doneSig })

	// The owner speaks: the turn gate holds relays while the node still lists the conversation idle.
	s.UserSpoke(ctx, SessionRef{MachineID: "server", SessionID: "conv1"})
	s.relays.mu.Lock()
	turn, gated := s.relays.ownerTurns["conv1"]
	s.relays.mu.Unlock()
	failSupervisionIf(t, !gated || turn.working, "want the owner-turn gate armed before the round is seen working, got gated=%v working=%v", gated, turn.working)

	failSupervisionIf(t, !s.deliverDigest(ctx, s.settings(ctx), "conv1", []superviseSignal{prSig, doneSig}, "", time.Now(), time.Time{}), "the mixed digest was turned away instead of queueing its completed-task report")
	q := queuedRelays(s, "conv1")
	failSupervisionIf(t, len(q) != 1 || !strings.Contains(q[0].Text, "Completed task") || strings.Contains(q[0].Text, prTask.Title), "want the completed-task report queued alone, got %+v", q)
	requireSupervisionEqual(t, f.sentTo("conv1"), 0, "the digest interrupted the owner: sent=%d")
	if _, still := pendingPRConflict(s, prTask.ID); !still {
		t.Fatal("the PR conflict signal left pending instead of waiting for revalidation")
	}
	if _, pending := storedSupervisePending(t, s)[doneSig.id()]; pending {
		t.Fatal("the queued completed-task report stayed in SupervisePending")
	}
}
