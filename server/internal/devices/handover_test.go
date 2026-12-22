package devices

import (
	"context"
	"encoding/json"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestDevicesDrainQueuesAndBroadcastHandoverUnderFrozenGate(t *testing.T) {
	gate := rpc.NewSideEffectGate()
	d := New(Options{SideEffectGate: gate})

	// Set up a real connected peer pair for machine "m1" with AcceptEpoch=true on node side.
	ar, bw := io.Pipe()
	br, aw := io.Pipe()
	t.Cleanup(func() {
		_ = ar.Close()
		_ = aw.Close()
		_ = br.Close()
		_ = bw.Close()
	})
	mgrPeer := rpc.New("h", aw)
	nodePeer := rpc.New("n", bw)
	nodePeer.AcceptEpoch = true

	type gotHandover struct {
		epoch int64
		msg   assistantwire.ManagerHandover
	}
	recv := make(chan gotHandover, 1)
	nodePeer.OnEventContext = func(ctx context.Context, event string, params json.RawMessage) {
		if event != assistantwire.EventManagerHandover {
			return
		}
		var msg assistantwire.ManagerHandover
		if json.Unmarshal(params, &msg) == nil {
			recv <- gotHandover{epoch: rpc.CallerEpoch(ctx), msg: msg}
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go func() { _ = mgrPeer.Serve(ctx, ar) }()
	go func() { _ = nodePeer.Serve(ctx, br) }()

	m := &Machine{
		d:   d,
		cfg: MachineConfig{ID: "m1"},
		ctx: ctx,
	}
	m.peer = mgrPeer

	// Attach all three async writers (eventQueue, stateWriter, claudeDirsWriter) gated on channels.
	eventGate := make(chan struct{})
	var eventDone atomic.Bool
	m.eventQueue = newMachineEventQueue(m, func(_ *rpc.Peer, _ string, _ json.RawMessage) {
		<-eventGate
		eventDone.Store(true)
	})
	d.workers.Add(1)
	go func() {
		defer d.workers.Done()
		m.eventQueue.run()
	}()
	m.eventQueue.enqueue(mgrPeer, "sessions.changed", json.RawMessage(`{}`))

	stateGate := make(chan struct{})
	var stateDone atomic.Bool
	m.stateWriter = newNodeStateWriter(m, func(_ context.Context, _, _ string, _ db.NodeSession) error {
		<-stateGate
		stateDone.Store(true)
		return nil
	})
	d.workers.Add(1)
	go func() {
		defer d.workers.Done()
		m.stateWriter.run()
	}()
	m.stateWriter.enqueue("sess-1", db.NodeSession{Cwd: "/tmp"})

	d.mu.Lock()
	d.entries = []*Machine{m}
	d.mu.Unlock()

	// 1. DrainQueues respects deadline when blocked, then succeeds once writers unblock.
	shortCtx, shortCancel := context.WithTimeout(t.Context(), 15*time.Millisecond)
	if d.DrainQueues(shortCtx) {
		shortCancel()
		t.Fatal("DrainQueues succeeded while writers were blocked")
	}
	shortCancel()

	close(eventGate)
	close(stateGate)
	drainCtx, drainCancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer drainCancel()
	if !d.DrainQueues(drainCtx) {
		t.Fatal("DrainQueues returned false after writers unblocked")
	}
	if !eventDone.Load() || !stateDone.Load() {
		t.Fatalf("expected both eventQueue and stateWriter completed: event=%v state=%v", eventDone.Load(), stateDone.Load())
	}

	// 2. Engage SideEffectGate.FreezeEnforced("handover"): BroadcastHandover must STILL deliver to nodes!
	gate.FreezeEnforced("handover")
	sent := d.BroadcastHandover(t.Context(), assistantwire.ManagerHandover{
		Phase:             assistantwire.HandoverPhaseBegin,
		Epoch:             42,
		ExpectedNextEpoch: 43,
		HoldMS:            15000,
	})
	if sent != 1 {
		t.Fatalf("BroadcastHandover sent = %d, want 1", sent)
	}
	select {
	case got := <-recv:
		if got.epoch != 42 || !got.msg.Phase.IsBegin() || got.msg.ExpectedNextEpoch != 43 || got.msg.HoldMS != 15000 {
			t.Fatalf("node received unexpected handover: %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for node to receive manager.handover")
	}

	cancel()
	d.workers.Wait()
}
