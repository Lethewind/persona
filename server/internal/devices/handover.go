package devices

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

const handoverBroadcastNodeTimeout = time.Second

// DrainQueues flushes every machine's asynchronous event queue, node-state writer, and
// claude-dirs writer up to ctx's deadline. Returns true only when all three queues on every
// machine drained cleanly within ctx.
func (d *Devices) DrainQueues(ctx context.Context) bool {
	if d == nil {
		return true
	}
	if ctx == nil {
		ctx = context.Background()
	}
	d.mu.Lock()
	machines := slices.Clone(d.entries)
	d.mu.Unlock()
	if len(machines) == 0 {
		return true
	}
	var ok atomic.Bool
	ok.Store(true)
	var wg sync.WaitGroup
	for _, m := range machines {
		if m == nil {
			continue
		}
		wg.Add(1)
		go func(m *Machine) {
			defer wg.Done()
			if !m.drainHandoverQueues(ctx) {
				ok.Store(false)
			}
		}(m)
	}
	wg.Wait()
	return ok.Load()
}

func (m *Machine) drainHandoverQueues(ctx context.Context) bool {
	m.eventQueueMu.Lock()
	eq := m.eventQueue
	m.eventQueueMu.Unlock()
	if eq != nil && !eq.flush(ctx) {
		return false
	}
	m.stateWriterMu.Lock()
	sw := m.stateWriter
	m.stateWriterMu.Unlock()
	if sw != nil && !sw.flushed(ctx) {
		return false
	}
	m.claudeDirsWriterMu.Lock()
	cw := m.claudeDirsWriter
	m.claudeDirsWriterMu.Unlock()
	if cw != nil && !cw.waitClean(ctx) {
		return false
	}
	return true
}

// BroadcastHandover sends manager.handover directly to every connected node peer, bypassing
// SideEffectGate (control-plane handover notices run after FreezeEnforced is engaged) and
// stamping msg.Epoch as the RPC caller epoch header. Returns the number of nodes notified.
func (d *Devices) BroadcastHandover(ctx context.Context, msg assistantwire.ManagerHandover) int {
	if d == nil || !msg.Phase.Valid() {
		return 0
	}
	if ctx == nil {
		ctx = context.Background()
	}
	d.mu.Lock()
	machines := slices.Clone(d.entries)
	d.mu.Unlock()
	if len(machines) == 0 {
		return 0
	}
	var notified atomic.Int64
	var wg sync.WaitGroup
	for _, m := range machines {
		if m == nil {
			continue
		}
		m.mu.Lock()
		peer := m.peer
		m.mu.Unlock()
		if peer == nil {
			continue
		}
		wg.Add(1)
		go func(p *rpc.Peer) {
			defer wg.Done()
			nctx, cancel := context.WithTimeout(ctx, handoverBroadcastNodeTimeout)
			defer cancel()
			if msg.Epoch > 0 {
				nctx = rpc.WithEpoch(nctx, msg.Epoch)
			}
			if err := p.NotifyContext(nctx, assistantwire.EventManagerHandover, msg); err == nil {
				notified.Add(1)
			}
		}(peer)
	}
	wg.Wait()
	return int(notified.Load())
}
