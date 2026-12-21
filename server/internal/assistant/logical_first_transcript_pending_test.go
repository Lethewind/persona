//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// After a switch, the first message is dispatched to the new segment before its runtime writes a transcript (Claude
// Code needs a few seconds). Reads in that window keep the earlier segments instead of refusing the whole conversation
// with missing_generation / not_found, which clients drew as a failed sync and lost the just-sent message.
func TestFirstTranscriptPendingSegmentReadsEarlierHistory(t *testing.T) {
	for _, mode := range []string{"not_found", "empty"} {
		t.Run(mode, func(t *testing.T) {
			rig := setupZeroTurnPlaceholderRig(t, 6, mode, false)
			ctx := t.Context()
			if err := rig.d.MarkConversationSegmentDispatched(ctx, "server", "side-chat", "seg-two"); err != nil {
				t.Fatal(err)
			}
			rig.liveFirstTurnSegment()
			c, err := rig.d.LogicalConversation(ctx, "server", "side-chat")
			if err != nil || c == nil {
				t.Fatalf("load logical conversation: %+v %v", c, err)
			}
			active, _ := c.Active()
			if rig.s.logicalHistory().IsZeroTurnPreparedSegment(ctx, c, active) {
				t.Fatal("a dispatched segment is no zero-turn placeholder; switch decisions must keep refusing it")
			}
			if !rig.s.logicalHistory().IsFirstTranscriptPendingSegment(ctx, c, active) {
				t.Fatalf("dispatched segment with no observed generation is pending its first transcript: %+v", active)
			}
			page, err := rig.s.logicalHistory().Page(ctx, rig.d, c, historyParams{Turns: 10, LazyImages: true})
			if err != nil {
				t.Fatalf("history read refused while the first transcript is pending: %v", err)
			}
			if len(page.Items) != 2 || page.Items[0].Text != "earlier question" || page.Items[1].Text != "earlier answer" || page.Partial {
				t.Fatalf("unexpected page: %+v", page)
			}
			after := 0
			fwd, err := rig.s.logicalHistory().Page(ctx, rig.d, c, historyParams{After: &after, LazyImages: true})
			if err != nil || len(fwd.Items) != 2 || intValue(fwd.ToSeq) != 6 {
				t.Fatalf("forward read: %+v err=%v", fwd, err)
			}
			raw, handled, err := rig.s.logicalCall(ctx, "server", DeviceSessionItems, json.RawMessage(`{"session_id":"side-chat"}`))
			if !handled || err != nil || !strings.Contains(string(raw), "earlier answer") {
				t.Fatalf("session.items through the logical root: %s handled=%v err=%v", raw, handled, err)
			}
			winReq, _ := json.Marshal(proto.ItemsWindowRequest{SessionID: "side-chat", FromSeq: 1, ThroughSeq: 6, History: c.History})
			winRaw, handled, err := rig.s.logicalCall(ctx, "server", proto.MethodSessionItemsWindow, winReq)
			if !handled || err != nil || !strings.Contains(string(winRaw), "earlier question") {
				t.Fatalf("items window: %s handled=%v err=%v", winRaw, handled, err)
			}
		})
	}
}

// Once the segment's source was observed, a missing transcript is a real loss, not a pending first turn: still refused.
func TestFirstTranscriptPendingNeedsNoObservedGeneration(t *testing.T) {
	rig := setupZeroTurnPlaceholderRig(t, 6, "not_found", false)
	ctx := t.Context()
	if err := rig.d.MarkConversationSegmentDispatched(ctx, "server", "side-chat", "seg-two"); err != nil {
		t.Fatal(err)
	}
	rig.liveFirstTurnSegment()
	if err := rig.d.ObserveConversationSource(ctx, "server", "prepared-zero-turn", "observed-generation"); err != nil {
		t.Fatal(err)
	}
	c, err := rig.d.LogicalConversation(ctx, "server", "side-chat")
	if err != nil || c == nil {
		t.Fatalf("load logical conversation: %+v %v", c, err)
	}
	active, _ := c.Active()
	if rig.s.logicalHistory().IsFirstTranscriptPendingSegment(ctx, c, active) {
		t.Fatalf("an observed generation is not a pending first transcript: %+v", active)
	}
	if _, err := rig.s.logicalHistory().Page(ctx, rig.d, c, historyParams{Turns: 10, LazyImages: true}); err == nil {
		t.Fatal("a vanished transcript of an observed segment must still be refused")
	}
}

// The dispatched segment's session is gone before it wrote a transcript: real history may be lost, still refused
// (TestMissingTranscriptWithRealHistoryRemainsProtected covers the other ways in).
func TestFirstTranscriptPendingNeedsALiveSession(t *testing.T) {
	rig := setupZeroTurnPlaceholderRig(t, 6, "not_found", false)
	ctx := t.Context()
	if err := rig.d.MarkConversationSegmentDispatched(ctx, "server", "side-chat", "seg-two"); err != nil {
		t.Fatal(err)
	}
	c, err := rig.d.LogicalConversation(ctx, "server", "side-chat")
	if err != nil || c == nil {
		t.Fatalf("load logical conversation: %+v %v", c, err)
	}
	active, _ := c.Active()
	if rig.s.logicalHistory().IsFirstTranscriptPendingSegment(ctx, c, active) {
		t.Fatalf("a segment whose session is not listed is no pending first transcript: %+v", active)
	}
	if _, err := rig.s.logicalHistory().Page(ctx, rig.d, c, historyParams{Turns: 10, LazyImages: true}); err == nil {
		t.Fatal("a dispatched segment whose session is gone must still be refused")
	}
}

// liveFirstTurnSegment lists the prepared segment's session on its computer: its runtime is up, writing no transcript yet.
func (r *zeroTurnPlaceholderRig) liveFirstTurnSegment() {
	r.mu.Lock()
	r.preparedZeroTurnAlive = true
	r.liveSessions = append(r.liveSessions, proto.Session{SessionID: "prepared-zero-turn", MachineID: "server",
		Cwd: "/home/u/.persona/assistant", Assistant: true, Agent: "codex", Launcher: "codex", Status: proto.StatusWorking})
	live := slices.Clone(r.liveSessions)
	r.mu.Unlock()
	r.physical.setSessions("server", live)
	r.s.logicalChanged()
}
