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
	fence           atomic.Pointer[Fence]
	onLost          atomic.Pointer[func()]
	lostOnce        sync.Once
	reclaiming      atomic.Bool
	handover        HandoverRegistry
	plannedHandover atomic.Bool
	renewPaused     atomic.Pointer[atomic.Bool]
	d3Mu            sync.Mutex
	d3Closed        bool
	d3Active        int
}

// Handover returns the service's Class-C handover snapshot participant registry.
func (w *Watch) Handover() *HandoverRegistry { return &w.handover }

// SetPlannedHandover marks whether this manager is in a planned hot-handover transition so
// transient node disconnects during the switch do not trip machine_fallbacks.
func (w *Watch) SetPlannedHandover(on bool) {
	if w != nil {
		w.plannedHandover.Store(on)
	}
}

// InPlannedHandover reports whether a planned manager hot-handover transition is active.
func (w *Watch) InPlannedHandover() bool {
	return w != nil && w.plannedHandover.Load()
}

// EnterAudioStream admits a new D3 real-time audio stream (voice/dictation/meeting audio)
// unless hot-handover freeze has closed admission. Call the returned release func when the stream ends.
func (w *Watch) EnterAudioStream() (release func(), ok bool) {
	if w == nil {
		return func() {}, true
	}
	w.d3Mu.Lock()
	if w.d3Closed {
		w.d3Mu.Unlock()
		return nil, false
	}
	w.d3Active++
	w.d3Mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			w.d3Mu.Lock()
			if w.d3Active > 0 {
				w.d3Active--
			}
			w.d3Mu.Unlock()
		})
	}, true
}

// CloseD3Admission stops admitting new real-time audio streams prior to hot-handover freeze.
func (w *Watch) CloseD3Admission() {
	if w == nil {
		return
	}
	w.d3Mu.Lock()
	w.d3Closed = true
	w.d3Mu.Unlock()
}

// ReopenD3Admission resumes admitting real-time audio streams after an aborted or rolled-back handover.
func (w *Watch) ReopenD3Admission() {
	if w == nil {
		return
	}
	w.d3Mu.Lock()
	w.d3Closed = false
	w.d3Mu.Unlock()
}

// SetRenewPaused binds the writer-lease session's renewPaused atomic flag so write-error reclaim checks
// skip during a paused hot-handover transition.
func (w *Watch) SetRenewPaused(p *atomic.Bool) {
	if w != nil {
		w.renewPaused.Store(p)
	}
}

// RenewPaused returns the bound renewPaused atomic flag (nil when unbound).
func (w *Watch) RenewPaused() *atomic.Bool {
	if w == nil {
		return nil
	}
	return w.renewPaused.Load()
}

// D3Closed reports whether D3 real-time audio stream admission is currently closed for handover.
func (w *Watch) D3Closed() bool {
	if w == nil {
		return false
	}
	w.d3Mu.Lock()
	closed := w.d3Closed
	w.d3Mu.Unlock()
	return closed
}

// ActiveAudioStreams returns the number of currently tracked D3 audio streams.
func (w *Watch) ActiveAudioStreams() int {
	if w == nil {
		return 0
	}
	w.d3Mu.Lock()
	n := w.d3Active
	w.d3Mu.Unlock()
	return n
}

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
