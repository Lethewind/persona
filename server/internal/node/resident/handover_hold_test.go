package resident

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestHandoverHoldRejectsStaleEpochFailClosedEvenInObserveMode(t *testing.T) {
	// W4-2a Hook #8: manager.handover must NEVER be in readOnlyManagerEpochMethods.
	if IsReadOnlyManagerEpochMethod(assistantwire.MethodManagerHandover) {
		t.Fatal("manager.handover must NOT be whitelisted as read-only")
	}

	fence := NewManagerEpochFence("")
	fence.SetMode(ManagerEpochModeObserve) // even in observe mode, manager.handover fails closed!
	fence.Observe(DefaultManagerScope, 10)

	hold := NewHandoverHold()
	hold.SetForceEnabled(true)
	defer hold.Close()

	var conn ConnEpoch
	ar, bw := io.Pipe()
	br, aw := io.Pipe()
	t.Cleanup(func() {
		_ = ar.Close()
		_ = aw.Close()
		_ = br.Close()
		_ = bw.Close()
	})
	mgrPeer := rpc.New("m", aw)
	nodePeer := rpc.New("n", bw)
	nodePeer.AcceptEpoch = true
	nodePeer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		if method == assistantwire.MethodManagerHandover {
			return hold.HandleMethod(ctx, fence, &conn, nodePeer, params)
		}
		return map[string]any{"ok": true}, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go func() { _ = mgrPeer.Serve(ctx, ar) }()
	go func() { _ = nodePeer.Serve(ctx, br) }()

	// Stale epoch 9 (< 10) must be rejected fail-closed with CodeStaleManagerEpoch.
	var reply assistantwire.ManagerHandoverReply
	err := mgrPeer.Call(rpc.WithEpoch(t.Context(), 9), assistantwire.MethodManagerHandover, assistantwire.ManagerHandover{
		Phase:             assistantwire.HandoverPhaseBegin,
		Epoch:             9,
		ExpectedNextEpoch: 10,
		HoldMS:            5000,
	}, &reply)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != nodeproto.CodeStaleManagerEpoch {
		t.Fatalf("stale manager.handover err = %v, want %s", err, nodeproto.CodeStaleManagerEpoch)
	}
	if hold.IsHolding(DefaultManagerScope) {
		t.Fatal("stale begin must not enter hold")
	}
	if got := hold.Stats(DefaultManagerScope).StaleRejected(); got != 1 {
		t.Fatalf("StaleRejected = %d, want 1", got)
	}

	// Current epoch 10 succeeds and enters planned handover hold.
	if err := mgrPeer.Call(rpc.WithEpoch(t.Context(), 10), assistantwire.MethodManagerHandover, assistantwire.ManagerHandover{
		Phase:             assistantwire.HandoverPhaseBegin,
		Epoch:             10,
		ExpectedNextEpoch: 11,
		HoldMS:            5000,
	}, &reply); err != nil {
		t.Fatalf("current epoch begin err = %v", err)
	}
	if !reply.OK || !reply.Held || !hold.IsHolding(DefaultManagerScope) || !hold.IsPlannedDisconnect(DefaultManagerScope) {
		t.Fatalf("expected active planned hold after epoch 10 begin: reply=%+v stats=%+v", reply, hold.Stats(DefaultManagerScope))
	}
}

func TestHandoverHoldBuffersOutboundEventsAndReplaysFIFO(t *testing.T) {
	fence := NewManagerEpochFence("")
	hold := NewHandoverHold()
	hold.SetForceEnabled(true)
	hold.SetLimits(5*time.Second, 3, 4<<20)
	defer hold.Close()

	var conn ConnEpoch
	ar, bw := io.Pipe()
	br, aw := io.Pipe()
	t.Cleanup(func() {
		_ = ar.Close()
		_ = aw.Close()
		_ = br.Close()
		_ = bw.Close()
	})
	mgrPeer := rpc.New("m", aw)
	nodePeer := rpc.New("n", bw)
	nodePeer.AcceptEpoch = true
	nodePeer.BufferNotify = hold.BufferNotifyFunc(&conn)

	type recEvent struct {
		name string
		seq  int
	}
	var mu sync.Mutex
	var received []recEvent
	recvCh := make(chan recEvent, 16)
	mgrPeer.OnEvent = func(event string, params json.RawMessage) {
		var p struct {
			Seq int `json:"seq"`
		}
		_ = json.Unmarshal(params, &p)
		ev := recEvent{name: event, seq: p.Seq}
		mu.Lock()
		received = append(received, ev)
		mu.Unlock()
		recvCh <- ev
	}
	nodePeer.OnEventContext = func(ctx context.Context, event string, params json.RawMessage) {
		hold.HandleEvent(ctx, fence, &conn, nodePeer, event, params)
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go func() { _ = mgrPeer.Serve(ctx, ar) }()
	go func() { _ = nodePeer.Serve(ctx, br) }()

	// Begin hold at epoch 4 -> expected next 5.
	beginMsg := assistantwire.ManagerHandover{
		Phase:             assistantwire.HandoverPhaseBegin,
		Epoch:             4,
		ExpectedNextEpoch: 5,
		HoldMS:            5000,
	}
	if _, _, err := hold.Handle(rpc.WithEpoch(t.Context(), 4), fence, &conn, beginMsg); err != nil {
		t.Fatalf("Handle begin: %v", err)
	}

	// Emit 4 outbound events while holding (maxEvents=3 -> oldest seq=1 evicted, seq 2,3,4 buffered).
	for seq := 1; seq <= 4; seq++ {
		if err := nodePeer.Notify("session.delta", map[string]any{"seq": seq}); err != nil {
			t.Fatalf("Notify seq=%d: %v", seq, err)
		}
	}
	st := hold.Stats(DefaultManagerScope)
	if st.Buffered() != 3 || st.DroppedTotal() != 1 {
		t.Fatalf("buffer stats = (buffered=%d dropped=%d), want (3, 1)", st.Buffered(), st.DroppedTotal())
	}
	select {
	case ev := <-recvCh:
		t.Fatalf("received event %+v while hold was active", ev)
	default:
	}

	// WaitHold blocks while holding and unblocks on Confirm.
	waitDone := make(chan error, 1)
	go func() { waitDone <- hold.WaitConn(t.Context(), &conn) }()

	// Manager confirms at epoch 5 -> hold clears and seq 2, 3, 4 flush in strict FIFO order.
	confirmRaw, _ := json.Marshal(assistantwire.ManagerHandover{Phase: assistantwire.HandoverPhaseConfirmed, Epoch: 5})
	if err := mgrPeer.NotifyContext(rpc.WithEpoch(t.Context(), 5), assistantwire.EventManagerHandover, json.RawMessage(confirmRaw)); err != nil {
		t.Fatalf("Notify confirmed: %v", err)
	}
	if err := <-waitDone; err != nil {
		t.Fatalf("WaitConn after confirm err = %v", err)
	}
	wantSeqs := []int{2, 3, 4}
	for i, want := range wantSeqs {
		select {
		case got := <-recvCh:
			if got.name != "session.delta" || got.seq != want {
				t.Fatalf("replayed[%d] = %+v, want seq=%d", i, got, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for replayed event %d", i)
		}
	}
	if hold.IsHolding(DefaultManagerScope) || hold.IsPlannedDisconnect(DefaultManagerScope) {
		t.Fatal("hold and planned disconnect should be cleared after confirm")
	}
}

func TestHandoverHoldTTLExpiryAndHandshakeFlushAndFlagOff(t *testing.T) {
	// 1. Flag off -> strict no-op.
	t.Setenv(assistantwire.EnvHotHandover, "off")
	off := NewHandoverHold()
	defer off.Close()
	var conn ConnEpoch
	rep, flush, err := off.Handle(t.Context(), nil, &conn, assistantwire.ManagerHandover{
		Phase: assistantwire.HandoverPhaseBegin, Epoch: 1, ExpectedNextEpoch: 2, HoldMS: 5000,
	})
	if err != nil || rep.OK || rep.Held || len(flush) != 0 || off.IsHolding(DefaultManagerScope) {
		t.Fatalf("flag-off Handle = (%+v, flush=%d, err=%v), want no-op", rep, len(flush), err)
	}

	// 2. TTL expiry clears hold, planned disconnect, and buffered events without leaks.
	hold := NewHandoverHold()
	hold.SetForceEnabled(true)
	hold.SetLimits(25*time.Millisecond, 16, 4<<20)
	defer hold.Close()
	if _, _, err := hold.Handle(t.Context(), nil, &conn, assistantwire.ManagerHandover{
		Phase: assistantwire.HandoverPhaseBegin, Epoch: 2, ExpectedNextEpoch: 3, HoldMS: 25,
	}); err != nil {
		t.Fatalf("begin: %v", err)
	}
	if !hold.BufferEvent(DefaultManagerScope, "metrics", []byte(`{"cpu":1}`)) {
		t.Fatal("expected BufferEvent=true while holding")
	}
	if err := hold.WaitHold(t.Context(), DefaultManagerScope); err != nil {
		t.Fatalf("WaitHold after TTL expiry = %v, want nil", err)
	}
	st := hold.Stats(DefaultManagerScope)
	if st.Holding() || st.PlannedDisconnect() || st.TimeoutTotal() != 1 || st.DroppedTotal() != 1 {
		t.Fatalf("unexpected TTL expiry stats: %+v", st)
	}

	// 3. Reconnect ObserveHandshake at expectedNext flushes buffered events onto new peer.
	hold2 := NewHandoverHold()
	hold2.SetForceEnabled(true)
	defer hold2.Close()
	if _, _, err := hold2.Handle(t.Context(), nil, &conn, assistantwire.ManagerHandover{
		Phase: assistantwire.HandoverPhaseBegin, Epoch: 7, ExpectedNextEpoch: 8, HoldMS: 5000,
	}); err != nil {
		t.Fatalf("begin 7: %v", err)
	}
	hold2.BufferEvent(DefaultManagerScope, "state.put", []byte(`{"id":"s1"}`))

	ar, bw := io.Pipe()
	br, aw := io.Pipe()
	t.Cleanup(func() { _ = ar.Close(); _ = aw.Close(); _ = br.Close(); _ = bw.Close() })
	newMgr := rpc.New("m2", aw)
	newNode := rpc.New("n2", bw)
	gotEv := make(chan string, 1)
	newMgr.OnEvent = func(event string, _ json.RawMessage) { gotEv <- event }
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go func() { _ = newMgr.Serve(ctx, ar) }()
	go func() { _ = newNode.Serve(ctx, br) }()

	hold2.ObserveHandshake(t.Context(), &conn, newNode, 8, 8, false)
	select {
	case ev := <-gotEv:
		if ev != "state.put" {
			t.Fatalf("flushed event = %q, want state.put", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for handshake flush")
	}
	hold2.WaitFlush()
	if hold2.IsHolding(DefaultManagerScope) {
		t.Fatal("expected hold cleared after ObserveHandshake(8)")
	}
}

func TestHandoverHoldP08AndP19Regressions(t *testing.T) {
	fence := NewManagerEpochFence("")
	fence.Observe(DefaultManagerScope, 10)
	hold := NewHandoverHold()
	hold.SetForceEnabled(true)
	defer hold.Close()

	var conn ConnEpoch
	// 1. P1-9: epoch=0 on manager.handover MUST be rejected fail-closed with CodeStaleManagerEpoch.
	_, _, err := hold.Handle(t.Context(), fence, &conn, assistantwire.ManagerHandover{
		Phase: assistantwire.HandoverPhaseBegin, Epoch: 0, ExpectedNextEpoch: 11, HoldMS: 5000,
	})
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != nodeproto.CodeStaleManagerEpoch {
		t.Fatalf("epoch=0 manager.handover err = %v, want %s", err, nodeproto.CodeStaleManagerEpoch)
	}

	// Open hold at epoch 10 -> expectedNext 11 and buffer 3 events.
	if _, _, err := hold.Handle(rpc.WithEpoch(t.Context(), 10), fence, &conn, assistantwire.ManagerHandover{
		Phase: assistantwire.HandoverPhaseBegin, Epoch: 10, ExpectedNextEpoch: 11, HoldMS: 5000,
	}); err != nil {
		t.Fatalf("begin 10: %v", err)
	}
	for seq := 1; seq <= 3; seq++ {
		hold.BufferEvent(DefaultManagerScope, "session.delta", []byte(`{"seq":`+string(rune('0'+seq))+`}`))
	}

	// 2. P0-8: Probation handshake (probation=true) at epoch 11 MUST NOT release hold or flush events!
	ar, bw := io.Pipe()
	br, aw := io.Pipe()
	t.Cleanup(func() { _ = ar.Close(); _ = aw.Close(); _ = br.Close(); _ = bw.Close() })
	mgrPeer := rpc.New("m-prob", aw)
	nodePeer := rpc.New("n-prob", bw)
	nodePeer.AcceptEpoch = true
	nodePeer.TrackReplies = true
	gotEv := make(chan string, 8)
	mgrPeer.OnEvent = func(event string, params json.RawMessage) {
		gotEv <- event + ":" + string(params)
	}
	nodePeer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		if method == "node.info" {
			var q nodeproto.NodeInfoQuery
			_ = json.Unmarshal(params, &q)
			hold.ObserveHandshake(ctx, &conn, nodePeer, q.ManagerEpoch, rpc.CallerEpoch(ctx), q.Probation)
			return map[string]any{"ok": true}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go func() { _ = mgrPeer.Serve(ctx, ar) }()
	go func() { _ = nodePeer.Serve(ctx, br) }()

	if err := mgrPeer.Call(rpc.WithEpoch(t.Context(), 11), "node.info", nodeproto.NodeInfoQuery{
		ManagerEpoch: 11, ManagerScope: DefaultManagerScope, Probation: true,
	}, nil); err != nil {
		t.Fatalf("probation node.info err = %v", err)
	}
	if !hold.IsHolding(DefaultManagerScope) || hold.Stats(DefaultManagerScope).Buffered() != 3 {
		t.Fatalf("probation node.info prematurely released hold: holding=%v buffered=%d",
			hold.IsHolding(DefaultManagerScope), hold.Stats(DefaultManagerScope).Buffered())
	}
	select {
	case ev := <-gotEv:
		t.Fatalf("received flushed event %q during probation handshake", ev)
	default:
	}

	// 3. P1-9: CallAfterConnHold returns ctx error and skips call when canceled while holding.
	cctx, ccancel := context.WithCancel(t.Context())
	ccancel()
	called := false
	if err := hold.CallAfterConnHold(cctx, &conn, func() error { called = true; return nil }); !errors.Is(err, context.Canceled) || called {
		t.Fatalf("CallAfterConnHold canceled = (%v, called=%v), want (context.Canceled, false)", err, called)
	}

	// 4. P0-8: Non-probation node.info releases hold and flushes all 3 events asynchronously in FIFO order AFTER reply!
	if err := mgrPeer.Call(rpc.WithEpoch(t.Context(), 11), "node.info", nodeproto.NodeInfoQuery{
		ManagerEpoch: 11, ManagerScope: DefaultManagerScope, Probation: false,
	}, nil); err != nil {
		t.Fatalf("confirmed node.info err = %v", err)
	}
	for seq := 1; seq <= 3; seq++ {
		want := `session.delta:{"seq":` + string(rune('0'+seq)) + `}`
		select {
		case got := <-gotEv:
			if got != want {
				t.Fatalf("flushed[%d] = %q, want %q", seq, got, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for async flushed event %d", seq)
		}
	}
	hold.WaitFlush()
	if hold.IsHolding(DefaultManagerScope) {
		t.Fatal("hold still active after non-probation node.info")
	}
}
