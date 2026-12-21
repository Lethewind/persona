package devices

import (
	"context"
	"sync"

	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	defaultMaxConcurrentResyncs    = 4
	defaultMaxConcurrentStateLoads = 4
)

// resyncGate bounds concurrent fleet resync handshakes or DB state.load reads.
// Devices uses two independent gates (resyncGate -> Node RPC -> stateLoadGate -> db.Background)
// so sessions.list <-> state.load cannot deadlock.
type resyncGate struct {
	once sync.Once
	sem  chan struct{}
	cap  int
}

func (g *resyncGate) acquire(ctx context.Context, peer *rpc.Peer, limit int) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var peerDone <-chan struct{}
	if peer != nil {
		peerDone = peer.Done()
		select {
		case <-peerDone:
			return nil, rpc.ErrClosed
		default:
		}
	}
	g.once.Do(func() {
		if g.cap > 0 {
			limit = g.cap
		}
		if limit <= 0 {
			limit = defaultMaxConcurrentResyncs
		}
		g.sem = make(chan struct{}, limit)
	})
	select {
	case g.sem <- struct{}{}:
		var once sync.Once
		return func() { once.Do(func() { <-g.sem }) }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-peerDone:
		return nil, rpc.ErrClosed
	}
}

func (d *Devices) acquireResync(ctx context.Context, peer *rpc.Peer) (func(), error) {
	if d == nil {
		return func() {}, nil
	}
	return d.resyncGate.acquire(ctx, peer, defaultMaxConcurrentResyncs)
}

func (d *Devices) acquireStateLoad(ctx context.Context, peer *rpc.Peer) (func(), error) {
	if d == nil {
		return func() {}, nil
	}
	return d.stateLoadGate.acquire(ctx, peer, defaultMaxConcurrentStateLoads)
}
