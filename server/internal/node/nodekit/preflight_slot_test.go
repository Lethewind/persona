package nodekit

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestPreflightSlotStorePendingAndClear(t *testing.T) {
	var slot PreflightSlot
	if got := slot.Pending(); got != nil {
		t.Fatalf("zero slot Pending = %v, want nil", got)
	}
	failure := slot.Store("upd-1", errors.New("boom"))
	if failure.ID != "upd-1" || failure.Error != "boom" {
		t.Fatalf("Store = %+v, want upd-1/boom", failure)
	}
	if got := slot.Pending(); got != failure {
		t.Fatalf("Pending = %p, want retained %p", got, failure)
	}
	slot.Clear()
	if got := slot.Pending(); got != nil {
		t.Fatalf("after Clear Pending = %v, want nil", got)
	}
}

// TestPreflightSlotSendDeliversAndClears uses a synchronous Send: it clears the slot before
// returning, so no polling is needed to observe the acknowledged delivery.
func TestPreflightSlotSendDeliversAndClears(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()

	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	peer, manager := rpc.New("node", a), rpc.New("manager", b)
	received := make(chan proto.NodeUpdatePreflightFailure, 1)
	manager.OnEvent = func(event string, raw json.RawMessage) {
		if event != nodeproto.EventUpdatePreflightFailed {
			return
		}
		var failure proto.NodeUpdatePreflightFailure
		if json.Unmarshal(raw, &failure) == nil {
			received <- failure
		}
	}
	go func() { _ = manager.Serve(ctx, b) }()

	var slot PreflightSlot
	failure := slot.Store("upd-ok", errors.New("not acknowledged"))
	slot.Send(ctx, peer, failure)

	want := proto.NodeUpdatePreflightFailure{ID: "upd-ok", Error: "not acknowledged"}
	select {
	case got := <-received:
		if got != want {
			t.Fatalf("delivered = %+v, want %+v", got, want)
		}
	case <-ctx.Done():
		t.Fatal("manager did not receive the failure")
	}
	if got := slot.Pending(); got != nil {
		t.Fatalf("slot = %+v after acknowledged send, want cleared", got)
	}
}

// TestPreflightSlotReplaysToNextPeer covers the reconnect path: the first peer is gone when the
// failure is stored, and the next registering peer receives it.
func TestPreflightSlotReplaysToNextPeer(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()

	var slot PreflightSlot
	slot.Store("upd-replay", errors.New("handover was not acknowledged"))

	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	peer, manager := rpc.New("node", a), rpc.New("manager", b)
	received := make(chan proto.NodeUpdatePreflightFailure, 1)
	manager.OnEvent = func(event string, raw json.RawMessage) {
		if event == nodeproto.EventUpdatePreflightFailed {
			var got proto.NodeUpdatePreflightFailure
			if json.Unmarshal(raw, &got) == nil {
				received <- got
			}
		}
	}
	go func() { _ = manager.Serve(ctx, b) }()

	// The registration hook replays the retained pointer asynchronously.
	slot.Replay(context.Background(), peer)

	select {
	case got := <-received:
		want := proto.NodeUpdatePreflightFailure{ID: "upd-replay", Error: "handover was not acknowledged"}
		if got != want {
			t.Fatalf("replayed = %+v, want %+v", got, want)
		}
	case <-ctx.Done():
		t.Fatal("reconnected peer did not receive the retained failure")
	}
}

func TestPreflightSlotFailedSendKeepsFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()

	a, b := net.Pipe()
	peer, _ := rpc.New("node", a), rpc.New("manager", b)
	_ = b.Close()
	_ = a.Close()

	var slot PreflightSlot
	failure := slot.Store("upd-stuck", errors.New("closed"))
	slot.Send(ctx, peer, failure)
	if got := slot.Pending(); got != failure {
		t.Fatalf("slot = %v after failed send, want the same retained failure", got)
	}
}

func TestPreflightSlotSendDoesNotClearNewerFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()

	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	peer, manager := rpc.New("node", a), rpc.New("manager", b)
	go func() { _ = manager.Serve(ctx, b) }()

	var slot PreflightSlot
	stale := slot.Store("upd-old", errors.New("old"))
	current := slot.Store("upd-new", errors.New("new"))
	slot.Send(ctx, peer, stale)
	if got := slot.Pending(); got != current {
		t.Fatalf("Pending = %v, want the newer %v", got, current)
	}
}
