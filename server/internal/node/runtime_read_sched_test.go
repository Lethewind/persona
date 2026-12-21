//go:build !node_shard || node_runtime

package node

import (
	"context"
	"encoding/json"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/rpc"
)

func TestNodeRuntimeBackfillSerializedYieldsToForegroundAndPropagatesCancel(t *testing.T) {
	n, _ := testNode(t)
	n.runtimes = newRuntimeRegistry()
	nodeConn, rtConn := net.Pipe()
	t.Cleanup(func() {
		_ = nodeConn.Close()
		_ = rtConn.Close()
	})

	var bgActive atomic.Int32
	var bgPeak atomic.Int32
	bg1Entered := make(chan struct{})
	bg1Release := make(chan struct{})
	fgEntered := make(chan struct{})
	fgRelease := make(chan struct{})
	watchEntered := make(chan struct{})
	cancelEntered := make(chan struct{})
	cancelledObserved := make(chan struct{}, 1)
	var bg2Entered atomic.Bool
	var bg1Once, fgOnce, watchOnce, cancelOnce sync.Once

	rtPeer := rpc.New("d", rtConn)
	rtPeer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		switch method {
		case "session.watch":
			watchOnce.Do(func() { close(watchEntered) })
			return map[string]any{"ok": true}, nil
		case "session.items":
			var p struct {
				SessionID string `json:"session_id"`
				Turns     int    `json:"turns"`
			}
			_ = json.Unmarshal(params, &p)
			if p.Turns > 0 {
				fgOnce.Do(func() { close(fgEntered) })
				<-fgRelease
				return map[string]any{"items": []any{}, "history": "h1", "to_seq": 10}, nil
			}
			if p.SessionID == "agy-cancel" {
				cancelOnce.Do(func() { close(cancelEntered) })
				<-ctx.Done()
				select {
				case cancelledObserved <- struct{}{}:
				default:
				}
				return nil, ctx.Err()
			}
			cur := bgActive.Add(1)
			for {
				prev := bgPeak.Load()
				if cur <= prev || bgPeak.CompareAndSwap(prev, cur) {
					break
				}
			}
			defer bgActive.Add(-1)
			switch p.SessionID {
			case "agy-bg-1":
				bg1Once.Do(func() { close(bg1Entered) })
				<-bg1Release
			case "agy-bg-2":
				bg2Entered.Store(true)
			}
			return map[string]any{"items": []any{}, "history": "h1", "from_seq": 0, "to_seq": 500, "more_after": true}, nil
		}
		return map[string]any{"ok": true}, nil
	}

	nodePeer := rpc.New("r", nodeConn)
	nodePeer.Cancels = map[string]bool{
		"session.start": true,
		"session.items": true,
		"session.item":  true,
		"session.image": true,
	}

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = rtPeer.Serve(ctx, rtConn) }()
	go func() { _ = nodePeer.Serve(ctx, nodeConn) }()

	h := &runtimeConn{peer: nodePeer}
	h.hello.Runtime = "agy"
	h.hello.Name = "Antigravity"
	h.hello.Agent = "agy"

	callItems := func(callCtx context.Context, raw string) error {
		var p runtimeCallParams
		_ = json.Unmarshal([]byte(raw), &p)
		_, err := n.callRuntimeSessionItems(callCtx, h, "Antigravity", p, json.RawMessage(raw))
		return err
	}

	// Start bg1 backfill.
	bg1Err := make(chan error, 1)
	go func() {
		bg1Err <- callItems(ctx, `{"session_id":"agy-bg-1","after_seq":0,"limit":500,"lazy_images":true}`)
	}()
	<-bg1Entered

	// Start bg2 backfill on same runtime: must wait behind bg1.
	bg2Err := make(chan error, 1)
	go func() {
		bg2Err <- callItems(ctx, `{"session_id":"agy-bg-2","after_seq":0,"limit":500,"lazy_images":true}`)
	}()

	// Foreground turns=15 and session.watch must bypass backfill serialization immediately.
	fgErr := make(chan error, 1)
	go func() {
		fgErr <- callItems(ctx, `{"session_id":"agy-fg","turns":15,"fold_work":true,"lazy_images":true}`)
	}()
	select {
	case <-fgEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("foreground turns=15 was blocked by background backfill")
	}

	watchDone := make(chan error, 1)
	go func() {
		_, err, handled := n.runtimeHandle(ctx, h, "session.watch", json.RawMessage(`{"session_id":"agy-fg","since_seq":0}`))
		if !handled {
			t.Error("session.watch not handled")
		}
		watchDone <- err
	}()
	select {
	case <-watchEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("session.watch was blocked by background backfill")
	}
	if err := <-watchDone; err != nil {
		t.Fatalf("session.watch error: %v", err)
	}

	// Release bg1 while foreground turns=15 is still active: bg2 must still wait for foreground.
	close(bg1Release)
	if err := <-bg1Err; err != nil {
		t.Fatalf("bg1 failed: %v", err)
	}
	if bg2Entered.Load() {
		t.Fatal("bg2 entered runtime while foreground turns=15 was active")
	}

	// Finish foreground; bg2 must immediately run and finish.
	close(fgRelease)
	if err := <-fgErr; err != nil {
		t.Fatalf("fg failed: %v", err)
	}
	select {
	case err := <-bg2Err:
		if err != nil {
			t.Fatalf("bg2 failed: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("bg2 did not unblock after foreground ended")
	}
	if peak := bgPeak.Load(); peak != 1 {
		t.Fatalf("runtime backfill peak concurrency = %d, want 1", peak)
	}

	// Verify rpc.cancel propagation for in-flight session.items when all waiters cancel.
	cancelCallCtx, cancelCall := context.WithCancel(ctx)
	cancelErr := make(chan error, 1)
	go func() {
		cancelErr <- callItems(cancelCallCtx, `{"session_id":"agy-cancel","after_seq":0,"limit":500,"lazy_images":true}`)
	}()
	select {
	case <-cancelEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("agy-cancel did not reach runtime peer")
	}
	cancelCall()
	select {
	case err := <-cancelErr:
		if err == nil {
			t.Fatal("expected cancelled session.items error")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cancelled session.items did not return")
	}
	select {
	case <-cancelledObserved:
	case <-time.After(3 * time.Second):
		t.Fatal("runtime peer did not receive rpc.cancel for cancelled session.items")
	}
}

func TestNodeRuntimeItemAndImageEnterForegroundGate(t *testing.T) {
	n, _ := testNode(t)
	n.runtimes = newRuntimeRegistry()
	nodeConn, rtConn := net.Pipe()
	t.Cleanup(func() {
		_ = nodeConn.Close()
		_ = rtConn.Close()
	})

	itemEntered := make(chan struct{})
	itemRelease := make(chan struct{})
	imageEntered := make(chan struct{})
	imageRelease := make(chan struct{})
	var bgEntered atomic.Bool
	var itemOnce, imageOnce sync.Once

	rtPeer := rpc.New("d", rtConn)
	rtPeer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		switch method {
		case "session.item":
			itemOnce.Do(func() { close(itemEntered) })
			<-itemRelease
			return map[string]any{"id": "1#0", "seq": 1, "role": "assistant", "kind": "text", "text": "ok"}, nil
		case "session.image":
			imageOnce.Do(func() { close(imageEntered) })
			<-imageRelease
			return map[string]any{"mime": "image/png", "data": ""}, nil
		case "session.items":
			bgEntered.Store(true)
			return map[string]any{"items": []any{}, "history": "h1", "from_seq": 0, "to_seq": 10}, nil
		}
		return map[string]any{"ok": true}, nil
	}

	nodePeer := rpc.New("r", nodeConn)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = rtPeer.Serve(ctx, rtConn) }()
	go func() { _ = nodePeer.Serve(ctx, nodeConn) }()

	h := &runtimeConn{peer: nodePeer}
	h.hello.Runtime = "agy"
	h.hello.Name = "Antigravity"
	h.hello.Agent = "agy"

	// Hold a foreground session.item in flight.
	itemDone := make(chan error, 1)
	go func() {
		_, err, handled := n.runtimeHandle(ctx, h, "session.item", json.RawMessage(`{"session_id":"agy-fg","item_id":"1#0"}`))
		if !handled {
			t.Error("session.item not handled")
		}
		itemDone <- err
	}()
	select {
	case <-itemEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("session.item did not reach runtime peer")
	}

	// Hold a foreground session.image in flight as well.
	imageDone := make(chan error, 1)
	go func() {
		_, err, handled := n.runtimeHandle(ctx, h, "session.image", json.RawMessage(`{"session_id":"agy-fg","item_id":"1#media0"}`))
		if !handled {
			t.Error("session.image not handled")
		}
		imageDone <- err
	}()
	select {
	case <-imageEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("session.image did not reach runtime peer")
	}

	// Start a bulk backfill: must yield while session.item or session.image is active.
	bgDone := make(chan error, 1)
	go func() {
		raw := `{"session_id":"agy-bg","after_seq":0,"limit":500,"lazy_images":true}`
		var p runtimeCallParams
		_ = json.Unmarshal([]byte(raw), &p)
		_, err := n.callRuntimeSessionItems(ctx, h, "Antigravity", p, json.RawMessage(raw))
		bgDone <- err
	}()

	// Release session.item while session.image is still active: backfill must still wait.
	close(itemRelease)
	if err := <-itemDone; err != nil {
		t.Fatalf("session.item failed: %v", err)
	}
	if bgEntered.Load() {
		t.Fatal("backfill entered runtime while foreground session.image was still active")
	}

	// Release session.image: backfill must now proceed and complete.
	close(imageRelease)
	if err := <-imageDone; err != nil {
		t.Fatalf("session.image failed: %v", err)
	}
	select {
	case err := <-bgDone:
		if err != nil {
			t.Fatalf("backfill failed: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("backfill did not unblock after session.item and session.image finished")
	}
}
