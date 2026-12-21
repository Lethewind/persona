package runtimeextras

import (
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestGenZeroToolViewsAndTTFTCrossOwnerIsolation(t *testing.T) {
	sid := "plain-runtime-session-1"
	makeView := func(title string) []wire.View {
		return []wire.View{{
			Title: title,
			Sections: []wire.Section{{
				Key:   title + "-sec",
				Items: []wire.Component{{Type: wire.ComponentText, Text: title}},
			}},
		}}
	}
	viewA := makeView("Owner A")
	viewB := makeView("Owner B")

	// 1. Astra P1-16-08: Generation-zero bare session keys track (ownerSerial, ownerGen),
	// purge on owner A disconnect, reject stale owner A writes, and reset on replacement owner B.
	var tv ToolViewTracker
	resA := &proto.ToolResult{ToolViews: viewA}
	tv.StripResultOwned(sid, 1, 0, "amap_route", resA, func() bool { return true })
	if len(resA.ToolViews) != 0 {
		t.Fatal("StripResultOwned did not strip ToolViews")
	}
	if !tv.HasSessionExact(sid) {
		t.Fatal("expected owner A view recorded")
	}

	// Owner A disconnects (PurgeConn(1, MaxUint64)) -> bare gen-0 key owned by serial 1 MUST be purged!
	tv.PurgeConn(1, ^uint64(0))
	if tv.HasSessionExact(sid) {
		t.Fatal("PurgeConn did not purge bare gen-0 ToolViews owned by disconnected serial 1")
	}

	// Delayed result from owner A (serial 1, gen 0) rejected even if allow returns true (minGen fence) and when allow returns false!
	delayedA := &proto.ToolResult{ToolViews: viewA}
	tv.StripResultOwned(sid, 1, 0, "amap_route", delayedA, func() bool { return true })
	if len(delayedA.ToolViews) != 0 || tv.HasSessionExact(sid) {
		t.Fatal("stale serial 1 gen-0 ToolViews was not stripped/rejected after PurgeConn")
	}

	// Replacement owner B (serial 2, gen 0) records cleanly; then owner C (serial 3, gen 0) replaces B without inheriting B's views!
	resB := &proto.ToolResult{ToolViews: viewB}
	tv.StripResultOwned(sid, 2, 0, "amap_route", resB, func() bool { return true })
	resC := &proto.ToolResult{ToolViews: makeView("Owner C")}
	tv.StripResultOwned(sid, 3, 0, "amap_route", resC, func() bool { return true })
	items := []proto.Item{
		{ID: "u1", Kind: proto.KindToolUse, ToolName: "amap_route", ToolUseID: "tu-1"},
		{ID: "r1", Kind: proto.KindToolResult, ToolUseID: "tu-1"},
	}
	if !tv.AttachWithUsesLazyIf(sid, items, true, nil, nil) {
		t.Fatal("expected owner C view attached")
	}
	if len(items[1].ToolViews) != 1 || items[1].ToolViews[0].Title != "Owner C" {
		t.Fatalf("owner C inherited wrong ToolViews: %+v, want Owner C only", items[1].ToolViews)
	}

	// 2. TurnTTFTTracker bare gen-0 key purges on owner disconnect and resets on owner replacement.
	var ttft TurnTTFTTracker
	t0 := time.Now().Add(-50 * time.Millisecond)
	ttft.ArmOwned(sid, 1, 0, t0, "p-a")
	if _, ok := ttft.FirstToken(sid, time.Now(), "p-a"); !ok || !ttft.Has(sid) {
		t.Fatal("expected ttft first-token recorded for owner A")
	}
	ttft.PurgeConn(1, ^uint64(0))
	if ttft.Has(sid) {
		t.Fatal("PurgeConn did not purge bare gen-0 TTFT owned by disconnected serial 1")
	}
	ttft.ArmOwned(sid, 1, 0, t0, "p-a-late")
	if _, ok := ttft.FirstToken(sid, time.Now(), "p-a-late"); ok || ttft.Has(sid) {
		t.Fatal("stale serial 1 gen-0 TTFT armed after PurgeConn")
	}
	ttft.ArmOwned(sid, 2, 0, t0, "p-b")
	if _, ok := ttft.FirstToken(sid, time.Now(), "p-b"); !ok || !ttft.Has(sid) {
		t.Fatal("owner B gen-0 TTFT did not record")
	}

	// 3. Astra P1-17-08: Concurrently connected owner B (serial 20) MUST NOT read, attach, or consume
	// owner A's (serial 10) gen-0 ToolViews or TTFT even when A stays connected and B hasn't written yet!
	var tvConc ToolViewTracker
	resOwnerA := &proto.ToolResult{ToolViews: viewA}
	tvConc.StripResultOwned(sid, 10, 0, "amap_route", resOwnerA, func() bool { return true })
	// Owner A binds its own item r-shared.
	itemsA := []proto.Item{
		{ID: "u-a", Kind: proto.KindToolUse, ToolName: "amap_route", ToolUseID: "tu-shared"},
		{ID: "r-shared", Kind: proto.KindToolResult, ToolUseID: "tu-shared"},
	}
	if !tvConc.AttachWithUsesLazyOwnedIf(sid, 10, 0, itemsA, true, nil, nil) || len(itemsA[1].ToolViews) != 1 {
		t.Fatalf("owner A failed to attach own gen-0 ToolViews: %+v", itemsA[1].ToolViews)
	}
	// Owner B (serial 20, gen 0) reads matching item ID r-shared while A is still connected -> MUST receive 0 ToolViews!
	itemsB := []proto.Item{{ID: "r-shared", Kind: proto.KindToolResult, ToolUseID: "tu-shared"}}
	if tvConc.AttachWithUsesLazyOwnedIf(sid, 20, 0, itemsB, false, nil, nil) || len(itemsB[0].ToolViews) != 0 {
		t.Fatalf("P1-17-08: owner B inherited owner A's bound gen-0 ToolViews: %+v", itemsB[0].ToolViews)
	}
	// Owner A records another pending view; owner B pushes matching tool_result without writing first -> MUST receive 0!
	resOwnerA2 := &proto.ToolResult{ToolViews: viewA}
	tvConc.StripResultOwned(sid, 10, 0, "amap_route", resOwnerA2, func() bool { return true })
	itemsB2 := []proto.Item{{ID: "r-b", Kind: proto.KindToolResult, ToolName: "amap_route", ToolUseID: "tu-b"}}
	if tvConc.AttachWithUsesLazyOwnedIf(sid, 20, 0, itemsB2, true, nil, nil) || len(itemsB2[0].ToolViews) != 0 {
		t.Fatalf("P1-17-08: owner B stole owner A's pending gen-0 ToolViews: %+v", itemsB2[0].ToolViews)
	}
	// Owner A can still read its own bound ToolView!
	itemsACheck := []proto.Item{{ID: "r-shared", Kind: proto.KindToolResult, ToolUseID: "tu-shared"}}
	if !tvConc.AttachWithUsesLazyOwnedIf(sid, 10, 0, itemsACheck, false, nil, nil) || len(itemsACheck[0].ToolViews) != 1 {
		t.Fatalf("owner A lost its own gen-0 ToolViews after B read: %+v", itemsACheck[0].ToolViews)
	}

	// TurnTTFTTracker concurrent owner isolation: A arms, B's FirstTokenOwned & AnnotateOwnedIf must not consume/read A!
	var ttftConc TurnTTFTTracker
	ttftConc.ArmOwned(sid, 10, 0, t0, "p-a")
	if _, ok := ttftConc.FirstTokenOwned(sid, 20, 0, time.Now(), "p-a"); ok {
		t.Fatal("P1-17-08: owner B consumed owner A's armed gen-0 TTFT")
	}
	if _, ok := ttftConc.FirstTokenOwned(sid, 10, 0, time.Now(), "p-a"); !ok {
		t.Fatal("owner A failed to record FirstTokenOwned after B's rejected attempt")
	}
	ttftItemsB := []proto.Item{{ID: "asst-1", Role: "assistant", Kind: proto.KindText}}
	if ttftConc.AnnotateOwnedIf(sid, 20, 0, ttftItemsB, true, nil) || ttftItemsB[0].TTFTMS != nil {
		t.Fatalf("P1-17-08: owner B inherited owner A's gen-0 TTFT: %+v", ttftItemsB[0].TTFTMS)
	}
	ttftItemsA := []proto.Item{{ID: "asst-1", Role: "assistant", Kind: proto.KindText}}
	if !ttftConc.AnnotateOwnedIf(sid, 10, 0, ttftItemsA, true, nil) || ttftItemsA[0].TTFTMS == nil {
		t.Fatal("owner A failed to annotate its own gen-0 TTFT")
	}
}
