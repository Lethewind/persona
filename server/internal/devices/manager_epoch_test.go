package devices

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestDevicesPropagatesWriterEpochOnHandshakeAndCalls(t *testing.T) {
	var epoch atomic.Int64
	epoch.Store(7)

	d := newTestDevices(t)
	d.opts.WriterEpoch = epoch.Load

	var mu sync.Mutex
	var infoQuery nodeproto.NodeInfoQuery
	var infoFrameEpoch int64
	var sendFrameEpoch int64

	m := newMachine(d, MachineConfig{ID: "epoch-machine", Kind: "ssh"})
	m.dialNode = func(ctx context.Context) (net.Conn, error) {
		a, b := net.Pipe()
		peer := rpc.New("n", b)
		peer.AcceptEpoch = true
		peer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			switch method {
			case "node.info":
				var q nodeproto.NodeInfoQuery
				_ = json.Unmarshal(params, &q)
				mu.Lock()
				infoQuery = q
				infoFrameEpoch = rpc.CallerEpoch(ctx)
				mu.Unlock()
				return proto.NodeInfo{Version: "test"}, nil
			case "sessions.list":
				return map[string]any{"sessions": []proto.Session{}}, nil
			case "session.send":
				mu.Lock()
				sendFrameEpoch = rpc.CallerEpoch(ctx)
				mu.Unlock()
				return map[string]any{"ok": true}, nil
			}
			return map[string]any{"ok": true}, nil
		}
		go func() { _ = peer.Serve(ctx, b); _ = b.Close() }()
		return a, nil
	}
	d.addEntry(m)
	runMachine(t, m)
	eventually(t, 2*time.Second, "node ready", func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.online
	})

	mu.Lock()
	gotInfo := infoQuery
	gotInfoEpoch := infoFrameEpoch
	mu.Unlock()
	if gotInfo.ManagerEpoch != 7 || gotInfo.ManagerScope != "assistant" || gotInfoEpoch != 7 {
		t.Fatalf("node.info got epoch=%d scope=%q frameEpoch=%d, want 7/assistant/7", gotInfo.ManagerEpoch, gotInfo.ManagerScope, gotInfoEpoch)
	}

	// Live epoch swap (W5-1 Hook #7/#8): subsequent RPC carries updated epoch without reconnecting.
	epoch.Store(8)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if _, err := d.Call(ctx, devicewire.NodeCall{MachineID: m.cfg.ID, Method: "session.send", Params: json.RawMessage(`{"session_id":"s1"}`)}); err != nil {
		t.Fatalf("session.send err = %v", err)
	}
	mu.Lock()
	gotSendEpoch := sendFrameEpoch
	mu.Unlock()
	if gotSendEpoch != 8 {
		t.Fatalf("session.send frame epoch = %d, want 8", gotSendEpoch)
	}
}

func TestDevicesSideEffectGateAllowsReadsAndBlocksWrites(t *testing.T) {
	if isReadOnlyDeviceMethod("manager.handover") || isReadOnlyDeviceMethod("manager.handover.prepare") {
		t.Fatal("manager.handover must not be classified as read-only (W5-1 Hook #8)")
	}

	gate := rpc.NewSideEffectGate()
	gate.SetMode(rpc.GateModeEnforce)

	d := newTestDevices(t)
	d.opts.SideEffectGate = gate

	var sendHits atomic.Int32
	var listHits atomic.Int32
	var eventHits atomic.Int32

	m := newMachine(d, MachineConfig{ID: "gate-machine", Kind: "ssh"})
	m.dialNode = func(ctx context.Context) (net.Conn, error) {
		a, b := net.Pipe()
		peer := rpc.New("n", b)
		peer.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
			switch method {
			case "node.info":
				return proto.NodeInfo{Version: "test"}, nil
			case "sessions.list":
				listHits.Add(1)
				return map[string]any{"sessions": []proto.Session{}}, nil
			case "session.send":
				sendHits.Add(1)
				return map[string]any{"ok": true}, nil
			}
			return map[string]any{"ok": true}, nil
		}
		peer.OnEvent = func(string, json.RawMessage) {
			eventHits.Add(1)
		}
		go func() { _ = peer.Serve(ctx, b); _ = b.Close() }()
		return a, nil
	}
	d.addEntry(m)
	runMachine(t, m)
	eventually(t, 2*time.Second, "node ready", func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.online
	})

	// Fence the gate: reads must still succeed, writes and Notify must be blocked without touching node.
	gate.Fence("test_fenced")

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	beforeLists := listHits.Load()
	if _, err := d.Call(ctx, devicewire.NodeCall{MachineID: m.cfg.ID, Method: "sessions.list"}); err != nil {
		t.Fatalf("read-only sessions.list failed while gated: %v", err)
	}
	if listHits.Load() <= beforeLists {
		t.Fatal("read-only sessions.list did not reach node")
	}

	_, err := d.Call(ctx, devicewire.NodeCall{MachineID: m.cfg.ID, Method: "session.send", Params: json.RawMessage(`{"session_id":"s1"}`)})
	if err == nil {
		t.Fatal("session.send succeeded while SideEffectGate was fenced")
	}
	if sendHits.Load() != 0 {
		t.Fatalf("fenced session.send reached node %d times, want 0", sendHits.Load())
	}

	d.Notify(devicewire.NodeEvent{MachineID: m.cfg.ID, Event: "custom.note", Params: json.RawMessage(`{}`)})
	eventually(t, 2*time.Second, "async note gated", func() bool {
		return gate.Snapshot().BlockedTotal() >= 2
	})
	if eventHits.Load() != 0 {
		t.Fatalf("fenced Notify delivered %d events, want 0", eventHits.Load())
	}
}

func TestDevicesNotifyNeverBlocksCallerWhenGateFrozen(t *testing.T) {
	gate := rpc.NewSideEffectGateWithMode(rpc.GateModeObserve)
	gate.FreezeEnforced("handover_drain")

	d := newTestDevices(t)
	d.opts.SideEffectGate = gate

	eventCh := make(chan string, 1)
	m := newMachine(d, MachineConfig{ID: "freeze-note-machine", Kind: "ssh"})
	m.dialNode = func(ctx context.Context) (net.Conn, error) {
		a, b := net.Pipe()
		peer := rpc.New("n", b)
		peer.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
			switch method {
			case "node.info":
				return proto.NodeInfo{Version: "test"}, nil
			case "sessions.list":
				return map[string]any{"sessions": []proto.Session{}}, nil
			}
			return map[string]any{"ok": true}, nil
		}
		peer.OnEvent = func(ev string, _ json.RawMessage) {
			eventCh <- ev
		}
		go func() { _ = peer.Serve(ctx, b); _ = b.Close() }()
		return a, nil
	}
	d.addEntry(m)
	runMachine(t, m)
	eventually(t, 2*time.Second, "node ready", func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.online
	})

	// Devices.Notify runs on the bus Peer.Serve read loop and MUST return immediately even when FreezeEnforced is active.
	notifyDone := make(chan struct{})
	go func() {
		d.Notify(devicewire.NodeEvent{MachineID: m.cfg.ID, Event: "terminal.input", Params: json.RawMessage(`{"data":"a"}`)})
		close(notifyDone)
	}()
	select {
	case <-notifyDone:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("Devices.Notify blocked while SideEffectGate was FreezeEnforced")
	}

	// While frozen, the async writeNotes goroutine holds the event without delivering it.
	select {
	case ev := <-eventCh:
		t.Fatalf("event %q delivered while FreezeEnforced was active", ev)
	default:
	}

	// Opening the gate delivers the queued note cleanly.
	gate.Open()
	select {
	case ev := <-eventCh:
		if ev != "terminal.input" {
			t.Fatalf("delivered event = %q, want terminal.input", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for queued note after gate.Open()")
	}
}

func TestDevicesStaleManagerEpochNeverRetriesAndTriggersCallback(t *testing.T) {
	d := newTestDevices(t)
	var staleCallbacks atomic.Int32
	d.opts.OnStaleManagerEpoch = func() {
		staleCallbacks.Add(1)
	}

	var attempts atomic.Int32
	m := newMachine(d, MachineConfig{ID: "stale-machine", Kind: "ssh"})
	m.dialNode = func(ctx context.Context) (net.Conn, error) {
		a, b := net.Pipe()
		peer := rpc.New("n", b)
		peer.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
			switch method {
			case "node.info":
				return proto.NodeInfo{Version: "test"}, nil
			case "sessions.list":
				return map[string]any{"sessions": []proto.Session{}}, nil
			case "session.send":
				attempts.Add(1)
				return nil, &rpc.Error{Code: nodeproto.CodeStaleManagerEpoch, Message: "stale manager epoch"}
			}
			return map[string]any{"ok": true}, nil
		}
		go func() { _ = peer.Serve(ctx, b); _ = b.Close() }()
		return a, nil
	}
	d.addEntry(m)
	runMachine(t, m)
	eventually(t, 2*time.Second, "node ready", func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.online
	})

	// Even during a reload window where not-started errors retry, CodeStaleManagerEpoch must NEVER retry.
	m.mu.Lock()
	m.reloadUntil = time.Now().Add(5 * time.Second)
	m.mu.Unlock()

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	_, err := d.Call(ctx, devicewire.NodeCall{MachineID: m.cfg.ID, Method: "session.send", Params: json.RawMessage(`{"session_id":"s1"}`)})
	var coded *rpc.Error
	if !errors.As(err, &coded) || coded.Code != nodeproto.CodeStaleManagerEpoch {
		t.Fatalf("err = %v, want %s", err, nodeproto.CodeStaleManagerEpoch)
	}
	if attempts.Load() != 1 {
		t.Fatalf("attempts = %d, want 1 (must NEVER retry CodeStaleManagerEpoch)", attempts.Load())
	}
	if staleCallbacks.Load() != 1 {
		t.Fatalf("OnStaleManagerEpoch callbacks = %d, want 1", staleCallbacks.Load())
	}
}
