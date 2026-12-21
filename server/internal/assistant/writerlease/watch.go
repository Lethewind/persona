// Package writerlease keeps what the manager's service holds about losing its writer lease while it runs: the handler
// that stops the manager, the guard that calls it at most once, the flag that keeps reclaim checks from piling up
// when several state writes report the same fence rejection (assistant/writer_lease.go uses it), and the fence its
// outward sends run within (Held, Bind).
//
//persona:layer library
package writerlease

import (
	"context"
	"sync"
	"sync/atomic"
)

// Watch is one service's watch over its writer lease. The zero Watch has no handler and is ready to use.
type Watch struct {
	fence      atomic.Pointer[Fence]
	onLost     atomic.Pointer[func()]
	lostOnce   sync.Once
	reclaiming atomic.Bool
	handover   HandoverRegistry
}

// Handover returns the service's Class-C handover snapshot participant registry.
func (w *Watch) Handover() *HandoverRegistry { return &w.handover }

// SetOnLost sets the handler a confirmed lease loss calls; nil removes it.
func (w *Watch) SetOnLost(fn func()) {
	if fn == nil {
		w.onLost.Store(nil)
		return
	}
	w.onLost.Store(&fn)
}

// OnLost is the handler SetOnLost set, nil when there is none.
func (w *Watch) OnLost() func() {
	if fn := w.onLost.Load(); fn != nil {
		return *fn
	}
	return nil
}

// BeginReclaim says whether the caller may start a reclaim check: true only while none is running. A caller that got
// true calls EndReclaim when its check is over.
func (w *Watch) BeginReclaim() bool { return w.reclaiming.CompareAndSwap(false, true) }

// EndReclaim ends the reclaim check BeginReclaim admitted.
func (w *Watch) EndReclaim() { w.reclaiming.Store(false) }

// LostOnce runs fn the first time it is called for this Watch, never again.
func (w *Watch) LostOnce(fn func()) { w.lostOnce.Do(fn) }

// Fence is the renewal's word on whether the manager is still sure that it alone holds its writer lease
// (dbpools.WriterLeaseFence).
type Fence interface {
	// Context ends when the manager can no longer be sure of it.
	Context() context.Context
}

// SetFence sets the fence Held reads; nil removes it.
func (w *Watch) SetFence(f Fence) {
	if f == nil {
		w.fence.Store(nil)
		return
	}
	w.fence.Store(&f)
}

// Held is the context an outward send runs in: it ends when the manager can no longer be sure that it alone holds its
// writer lease, so a manager that is stopping or lost its lease sends nothing another one sends too. Without a fence
// (a manager without a writer lease) it never ends.
func (w *Watch) Held() context.Context {
	if f := w.fence.Load(); f != nil {
		return (*f).Context()
	}
	return context.Background()
}

// Bind is ctx that also ends, with the fence's cause, when the context Held gives now ends: a send that runs in it stops
// when the manager can no longer be sure of its lease, also one already under way, and one bound after that never
// starts. done ends the bound context and lets go of the fence; call it when the send is over.
func (w *Watch) Bind(ctx context.Context) (bound context.Context, done func()) {
	held := w.Held()
	bound, cancel := context.WithCancelCause(ctx)
	if err := context.Cause(held); err != nil {
		cancel(err)
		return bound, func() {}
	}
	stop := context.AfterFunc(held, func() { cancel(context.Cause(held)) })
	return bound, func() {
		stop()
		cancel(context.Canceled)
	}
}
