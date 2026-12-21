//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetlive"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func newLogicalRouteMemStore(ft *fleetTest, conv db.LogicalConversation) *logicalRouteMemStore {
	return &logicalRouteMemStore{
		fleetMem: ft.st,
		logical:  newLogicalHistoryMemStore(conv),
		routes:   map[string]*logicalRouteRecord{},
	}
}

func logicalAssistantFixture(t *testing.T) (*fleetTest, *logicalRouteMemStore) {
	t.Helper()
	ft := newFleetTest(t)
	var seg1, seg2 logwire.Segment
	seg1.ID, seg1.Ordinal, seg1.MachineID, seg1.SessionID, seg1.Engine, seg1.SourceHistory, seg1.State =
		"seg-1", 1, "mac", "side-chat", "claude", "h1", "retired"
	seg2.ID, seg2.Ordinal, seg2.MachineID, seg2.SessionID, seg2.Engine, seg2.SourceHistory, seg2.State =
		"seg-2", 2, "mac", "agy-active-1", "agy", "h2", "active"
	conv := db.LogicalConversation{
		MachineID: "mac",
		SessionID: "side-chat",
		Epoch:     2,
		History:   "logical-h",
		Segments:  []logwire.Segment{seg1, seg2},
	}
	st := newLogicalRouteMemStore(ft, conv)
	ft.d.add("mac", "Mac")
	ft.s.setStore(func() Store { return st })
	ft.s.devs = logicalTestDevices(ft.d, ft.s)
	ft.d.setSessions("mac", []proto.Session{{
		MachineID: "mac",
		SessionID: "agy-active-1",
		Assistant: true,
		Agent:     "agy",
		Cwd:       "/home/u/.persona/assistant",
		Status:    proto.StatusWorking,
	}})
	ft.s.setSessions("mac", func() []proto.Session {
		list, _ := ft.s.devs.Sessions("mac")
		return list
	}())
	return ft, st
}

func personaCardsCount(s *Service) int {
	var round fleetlive.FleetRound
	agents, ixs, told := s.fleetLive().FleetInputs()
	_, view := round.LinkAndCounts(i18n.Default, agents, ixs, told, nil, opt.None[assistantwire.TodoCounts]())
	if view.Counts.PersonaCards == nil {
		return 0
	}
	return view.Counts.PersonaCards.N
}

func TestLogicalDetachedApprovalKeepsRoutePendingUntilResolved(t *testing.T) {
	ft, st := logicalAssistantFixture(t)
	ctx := t.Context()

	cardID := "agy-0123456789abcdef"
	created := time.Now().UTC().Truncate(time.Microsecond)
	ix := proto.Interaction{
		ID:           cardID,
		SessionID:    "agy-active-1",
		Kind:         proto.IxPermission,
		ToolName:     "Bash",
		ToolInput:    json.RawMessage(`{"command":"echo test"}`),
		Summary:      "echo test",
		Cwd:          "/home/u/.persona/assistant",
		ExecutionCwd: "/home/u/.persona/assistant",
		OutwardWrite: true,
		Detachable:   true,
		Resumable:    true,
		CreatedAt:    created,
		ExpiresAt:    created.Add(30 * time.Minute),
	}
	raw, err := json.Marshal(map[string]any{"interaction": ix})
	if err != nil {
		t.Fatal(err)
	}

	type createResult struct {
		out     any
		handled bool
		err     error
	}
	done := make(chan createResult, 1)
	go func() {
		out, handled, err := ft.s.NodeRequest(ctx, "mac", "interaction.create", raw)
		done <- createResult{out: out, handled: handled, err: err}
	}()

	waitPendingOrFail := func(n int) []proto.Interaction {
		t.Helper()
		deadline := time.NewTimer(5 * time.Second)
		defer deadline.Stop()
		tick := time.NewTicker(5 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case res := <-done:
				t.Fatalf("interaction.create returned early before becoming pending: handled=%v err=%v out=%#v", res.handled, res.err, res.out)
			default:
			}
			if got := ft.s.pendingInteractions(); len(got) == n {
				return got
			}
			select {
			case res := <-done:
				t.Fatalf("interaction.create returned early before becoming pending: handled=%v err=%v out=%#v", res.handled, res.err, res.out)
			case <-deadline.C:
				t.Fatalf("pending = %d, want %d", len(ft.s.pendingInteractions()), n)
			case <-tick.C:
			}
		}
	}
	waitPendingOrFail(1)

	// Detach the card into approvalWaitingWindow (24h), as happens on owner message
	// or when approvalInitialWait elapses.
	ft.s.detachPendingApprovalsOnOwnerMessage("mac", "side-chat")

	select {
	case res := <-done:
		if res.err != nil || !res.handled {
			t.Fatalf("detached interaction.create: handled=%v err=%v", res.handled, res.err)
		}
		got, ok := res.out.(proto.Resolution)
		if !ok || !got.Pending || got.ApprovalID != cardID {
			t.Fatalf("detached interaction.create result = %#v, want Pending=true ApprovalID=%s", res.out, cardID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("detached interaction.create did not release")
	}

	rec, err := st.InteractionRecord(ctx, cardID)
	if err != nil || rec == nil || rec.Status != "pending" {
		t.Fatalf("interactions row after detach = %+v, err=%v; want pending", rec, err)
	}
	if pending, ok := st.routePending(cardID); !ok || !pending {
		t.Fatalf("conversation_interaction_routes.pending after detach = %v (exists=%v), want true while interactions.status=%q", pending, ok, rec.Status)
	}
	if got := personaCardsCount(ft.s); got != 1 {
		t.Fatalf("counts.persona_cards while detached approval is pending = %d, want 1", got)
	}

	// Simulate an ACP companion polling replay while the detached card waits.
	replayOut, replayHandled, replayErr := ft.s.NodeRequest(ctx, "mac", "interaction.create", raw)
	if replayErr != nil || !replayHandled {
		t.Fatalf("polling replay interaction.create: handled=%v err=%v", replayHandled, replayErr)
	}
	if got, ok := replayOut.(proto.Resolution); !ok || !got.Pending || got.ApprovalID != cardID {
		t.Fatalf("polling replay result = %#v, want Pending=true ApprovalID=%s", replayOut, cardID)
	}
	if pending, ok := st.routePending(cardID); !ok || !pending {
		t.Fatalf("conversation_interaction_routes.pending after polling replay = %v (exists=%v), want true", pending, ok)
	}

	// Resolving the pending card must mark both interactions and the route non-pending.
	allow := true
	if err := ft.s.resolve(cardID, proto.Resolution{Allow: &allow}); err != nil {
		t.Fatalf("resolve detached card: %v", err)
	}
	rec, err = st.InteractionRecord(ctx, cardID)
	if err != nil || rec == nil || rec.Status != "resolved" {
		t.Fatalf("interactions row after resolve = %+v, err=%v; want resolved", rec, err)
	}
	if pending, ok := st.routePending(cardID); !ok || pending {
		t.Fatalf("conversation_interaction_routes.pending after resolve = %v (exists=%v), want false", pending, ok)
	}
	if got := personaCardsCount(ft.s); got != 0 {
		t.Fatalf("counts.persona_cards after resolve = %d, want 0", got)
	}
}

func TestLogicalResumableDisconnectKeepsRoutePendingUntilSettled(t *testing.T) {
	ft, st := logicalAssistantFixture(t)
	ctx := t.Context()

	cardID := "agy-fedcba9876543210"
	created := time.Now().UTC().Truncate(time.Microsecond)
	ix := proto.Interaction{
		ID:           cardID,
		SessionID:    "agy-active-1",
		Kind:         proto.IxPermission,
		ToolName:     "Edit",
		Summary:      "edit file",
		Cwd:          "/home/u/.persona/assistant",
		OutwardWrite: true,
		Resumable:    true,
		CreatedAt:    created,
		ExpiresAt:    created.Add(30 * time.Minute),
	}
	raw, err := json.Marshal(map[string]any{"interaction": ix})
	if err != nil {
		t.Fatal(err)
	}

	callCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		_, _, err := ft.s.NodeRequest(callCtx, "mac", "interaction.create", raw)
		done <- err
	}()

	waitErr := func(ch <-chan error, n int) {
		t.Helper()
		deadline := time.NewTimer(5 * time.Second)
		defer deadline.Stop()
		tick := time.NewTicker(5 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case err := <-ch:
				t.Fatalf("interaction.create returned early before becoming pending: err=%v", err)
			default:
			}
			if len(ft.s.pendingInteractions()) == n {
				return
			}
			select {
			case err := <-ch:
				t.Fatalf("interaction.create returned early before becoming pending: err=%v", err)
			case <-deadline.C:
				t.Fatalf("pending = %d, want %d", len(ft.s.pendingInteractions()), n)
			case <-tick.C:
			}
		}
	}
	waitErr(done, 1)
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("resumable disconnect err = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("resumable disconnect did not return")
	}

	rec, err := st.InteractionRecord(ctx, cardID)
	if err != nil || rec == nil || rec.Status != "pending" {
		t.Fatalf("interactions row while orphaned = %+v, err=%v; want pending", rec, err)
	}
	if pending, ok := st.routePending(cardID); !ok || !pending {
		t.Fatalf("conversation_interaction_routes.pending while orphaned = %v (exists=%v), want true", pending, ok)
	}

	allow := true
	if err := ft.s.resolve(cardID, proto.Resolution{Allow: &allow}); err != nil {
		t.Fatalf("resolve orphaned card: %v", err)
	}
	if pending, ok := st.routePending(cardID); !ok || pending {
		t.Fatalf("conversation_interaction_routes.pending after resolve = %v (exists=%v), want false", pending, ok)
	}
}

func TestLogicalRejectedOrDuplicateCreatePreservesExistingPendingRoute(t *testing.T) {
	ft, st := logicalAssistantFixture(t)
	ctx := t.Context()

	cardID := "agy-1122334455667788"
	created := time.Now().UTC().Truncate(time.Microsecond)
	original := proto.Interaction{
		ID:           cardID,
		SessionID:    "agy-active-1",
		Kind:         proto.IxPermission,
		ToolName:     "Edit",
		Summary:      "original edit",
		Cwd:          "/home/u/.persona/assistant",
		OutwardWrite: true,
		Resumable:    true,
		CreatedAt:    created,
		ExpiresAt:    created.Add(30 * time.Minute),
	}
	origRaw, _ := json.Marshal(map[string]any{"interaction": original})
	callCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	origDone := make(chan error, 1)
	go func() {
		_, _, err := ft.s.NodeRequest(callCtx, "mac", "interaction.create", origRaw)
		origDone <- err
	}()

	waitOrig := func(ch <-chan error, n int) {
		t.Helper()
		deadline := time.NewTimer(5 * time.Second)
		defer deadline.Stop()
		tick := time.NewTicker(5 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case err := <-ch:
				t.Fatalf("original interaction.create returned early: err=%v", err)
			default:
			}
			if len(ft.s.pendingInteractions()) == n {
				return
			}
			select {
			case err := <-ch:
				t.Fatalf("original interaction.create returned early: err=%v", err)
			case <-deadline.C:
				t.Fatalf("pending = %d, want %d", len(ft.s.pendingInteractions()), n)
			case <-tick.C:
			}
		}
	}
	waitOrig(origDone, 1)

	// 1. A retired-segment request with the same ID fails in logicalProjectNodeRequest
	//    and must not clear the active segment's pending route.
	retired := original
	retired.SessionID = "side-chat"
	retiredRaw, _ := json.Marshal(map[string]any{"interaction": retired})
	if _, _, err := ft.s.NodeRequest(ctx, "mac", "interaction.create", retiredRaw); err == nil {
		t.Fatal("retired segment interaction.create unexpectedly succeeded")
	}
	if pending, ok := st.routePending(cardID); !ok || !pending {
		t.Fatalf("retired-segment refusal cleared active route: pending=%v exists=%v", pending, ok)
	}

	// 2. A reused-ID request from the active segment with a new timestamp is rejected
	//    with errInteractionIDReused and must not clear the original card's pending route.
	dup := original
	dup.CreatedAt = created.Add(time.Second)
	dupRaw, _ := json.Marshal(map[string]any{"interaction": dup})
	if _, _, err := ft.s.NodeRequest(ctx, "mac", "interaction.create", dupRaw); !errors.Is(err, errInteractionIDReused) {
		t.Fatalf("reused-ID interaction.create err = %v, want errInteractionIDReused", err)
	}
	if pending, ok := st.routePending(cardID); !ok || !pending {
		t.Fatalf("reused-ID rejection cleared live pending route: pending=%v exists=%v", pending, ok)
	}

	allow := true
	if err := ft.s.resolve(cardID, proto.Resolution{Allow: &allow}); err != nil {
		t.Fatalf("resolve original card: %v", err)
	}
	select {
	case err := <-origDone:
		if err != nil {
			t.Fatalf("original interaction.create err = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("original interaction.create did not finish after resolve")
	}
	if pending, ok := st.routePending(cardID); !ok || pending {
		t.Fatalf("route pending after original resolved = %v (exists=%v), want false", pending, ok)
	}
}

func TestLogicalUnpublishedCreateFinishesRoute(t *testing.T) {
	ft, st := logicalAssistantFixture(t)
	ctx := t.Context()

	// Pre-seed an Always allow rule so interaction.create returns immediately without
	// leaving a pending card in s.fleet.interactions.
	if err := st.AllowAlways(ctx, "side-chat", "", []string{"tool:Edit"}); err != nil {
		t.Fatal(err)
	}
	cardID := "agy-aabbccddeeff0011"
	created := time.Now().UTC().Truncate(time.Microsecond)
	ix := proto.Interaction{
		ID:         cardID,
		SessionID:  "agy-active-1",
		Kind:       proto.IxPermission,
		ToolName:   "Edit",
		AlwaysKeys: []string{"tool:Edit"},
		Summary:    "edit file",
		Cwd:        "/home/u/.persona",
		CreatedAt:  created,
		ExpiresAt:  created.Add(30 * time.Minute),
	}
	raw, _ := json.Marshal(map[string]any{"interaction": ix})
	out, handled, err := ft.s.NodeRequest(ctx, "mac", "interaction.create", raw)
	if err != nil || !handled {
		t.Fatalf("auto-allowed interaction.create: handled=%v err=%v", handled, err)
	}
	if got, ok := out.(proto.Resolution); !ok || got.Allow == nil || !*got.Allow {
		t.Fatalf("auto-allowed result = %#v, want Allow=true", out)
	}
	if pending, ok := st.routePending(cardID); !ok || pending {
		t.Fatalf("auto-allowed route pending = %v (exists=%v), want false", pending, ok)
	}
}

func TestRestoreStoredInteractionsFinishesCancelledLogicalRoutes(t *testing.T) {
	ft, st := logicalAssistantFixture(t)
	ctx := t.Context()

	stale := proto.Interaction{
		ID:        "agy-9988776655443322",
		MachineID: "mac",
		SessionID: "side-chat",
		Kind:      proto.IxPermission,
		CreatedAt: time.Now().Add(-time.Hour).UTC(),
	}
	if err := st.ReserveConversationInteraction(ctx, stale, "mac", "side-chat", "mac", "agy-active-1", 2); err != nil {
		t.Fatal(err)
	}
	st.staleEnded = []proto.Interaction{stale}

	ft.s.restoreStoredInteractions(ctx, st)

	if pending, ok := st.routePending(stale.ID); !ok || pending {
		t.Fatalf("stale cancelled route pending = %v (exists=%v), want false", pending, ok)
	}
}
