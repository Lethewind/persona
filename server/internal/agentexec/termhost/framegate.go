package termhost

import (
	"encoding/base64"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/host"
)

// FrameGate merges frames while a write is in flight or within one pacing interval of the last write. Diffs
// are VT bytes applied in order. A whole frame replaces whatever waited before it. After a quiet spell the
// first frame goes straight to the writer.
//
// The host reader can run ahead of a write. Waiting diffs larger than a screen prompt a redraw when supported.
// If the backlog keeps growing, the reader waits for room so the gate can retain the ordered bytes on any host.
//
// The gate is the flow-control core of the terminal stream; the node supplies the writer and the optional
// whole-frame refresh callback. It owns its pacing, backpressure queue and timer generation, and never calls
// back into the node.
type FrameGate struct {
	mu         sync.Mutex
	idle       *sync.Cond
	space      chan struct{} // waiters at the backlog limit, released when space opens or the gate closes
	stop       <-chan struct{}
	send       func(host.Frame)
	refresh    func() // optional: ask the host for a whole frame of the screen as it is now
	minGap     time.Duration
	pressure   time.Duration
	last       time.Time
	busy       bool // a send is being written
	closed     bool // stream ended: reject further puts, arm no timers
	pending    *queuedFrame
	timer      *time.Timer
	timerGen   uint64
	whole      int  // bytes of the last whole frame: what a screen costs on the wire
	asked      bool // refresh asked, no whole frame since
	refreshing bool // the host call requesting a whole frame is still in flight
}

// NewFrameGate builds a gate that stops accepting and waiting when stop is closed and delivers merged frames
// through send.
func NewFrameGate(stop <-chan struct{}, send func(host.Frame)) *FrameGate {
	return &FrameGate{stop: stop, send: send}
}

func (g *FrameGate) gap() time.Duration {
	return max(g.baseGap(), g.pressure)
}

func (g *FrameGate) baseGap() time.Duration {
	if g.minGap == 0 {
		return devicewire.TerminalPace("").Gap()
	}
	return g.minGap
}

// MaxPacingGap is the largest pacing interval the pressure decay ever holds.
const MaxPacingGap = 60 * time.Millisecond

// GateBudget: waiting diffs past this (or past a whole screen, when that is larger) ask for a whole frame instead.
const GateBudget = 16 << 10

// ReplayLimit is the base64 bytes of diffs after a whole frame before a fresh observe (a new whole frame).
const ReplayLimit = 256 << 10

// Put accepts one host frame, merging it into the waiting frame or delivering it immediately when the gate is
// quiet. It blocks while the backlog is full until room opens or the gate's stop channel closes.
func (g *FrameGate) Put(f host.Frame) {
	g.mu.Lock()
	// Keep at most this budget plus one input chunk queued, even if a redraw is unavailable or delayed.
	for !g.closed && !f.Full && g.pending != nil && g.pending.size() >= max(g.whole, ReplayLimit) {
		if g.space == nil {
			g.space = make(chan struct{})
		}
		space := g.space
		g.mu.Unlock()
		select {
		case <-space:
		case <-g.stop:
			return
		}
		g.mu.Lock()
	}
	defer g.mu.Unlock()
	if g.closed {
		return
	}
	if f.Full {
		g.whole, g.asked = len(f.Data), false
	}
	if g.pending == nil && !g.busy && time.Since(g.last) >= g.gap() {
		if time.Since(g.last) >= MaxPacingGap {
			g.pressure = 0
		}
		g.start(queuedFrame{Frame: f})
		return
	}
	if g.pending == nil || f.Full {
		g.pending = &queuedFrame{Frame: f}
		g.signalSpaceLocked()
	} else {
		g.pending.merge(f)
	}
	g.refreshPendingLocked()
	if !g.busy {
		g.armLocked(g.gap() - time.Since(g.last))
	}
}

func (g *FrameGate) refreshPendingLocked() {
	if g.refresh == nil || g.asked || g.pending == nil {
		return
	}
	waiting := g.pending.size()
	if g.pending.Full {
		waiting -= g.whole
	}
	if waiting > max(g.whole, GateBudget) {
		g.requestRefreshLocked(g.refresh)
	}
}

// RequestRefresh asks the host for a whole frame once a refresh is not already in flight. It is safe to call
// without holding the gate lock.
func (g *FrameGate) RequestRefresh(refresh func()) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.requestRefreshLocked(refresh)
}

// SetRefresh installs the optional whole-frame refresh callback and immediately considers a pending backlog.
func (g *FrameGate) SetRefresh(refresh func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refresh = refresh
	g.refreshPendingLocked()
}

// requestRefreshLocked keeps redraw requests ordered before the final resize that gives the pane back.
func (g *FrameGate) requestRefreshLocked(refresh func()) bool {
	if g.closed || g.refreshing {
		return false
	}
	g.asked, g.refreshing = true, true
	go func() {
		refresh()
		g.mu.Lock()
		defer g.mu.Unlock()
		g.refreshing = false
		if g.idle != nil {
			g.idle.Broadcast()
		}
	}()
	return true
}

// SetGap changes the pace of this stream, including a frame already waiting for its turn.
func (g *FrameGate) SetGap(gap time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed || g.minGap == gap {
		return
	}
	g.minGap = gap
	if g.timer != nil {
		g.stopTimerLocked()
		g.armLocked(g.gap() - time.Since(g.last))
	}
}

// armLocked schedules one rate-limit timer if none is armed and the gate is still open. Called with g.mu held.
func (g *FrameGate) armLocked(wait time.Duration) {
	if g.timer != nil || g.closed {
		return
	}
	g.timerGen++
	gen := g.timerGen
	g.timer = time.AfterFunc(wait, func() { g.onTimer(gen) })
}

// stopTimerLocked cancels any armed timer and invalidates callbacks from earlier generations. Called with g.mu held.
func (g *FrameGate) stopTimerLocked() {
	g.timerGen++
	if g.timer != nil {
		g.timer.Stop()
		g.timer = nil
	}
}

func (g *FrameGate) onTimer(gen uint64) {
	g.mu.Lock()
	if g.closed || g.timerGen != gen {
		g.mu.Unlock()
		return
	}
	g.timer = nil
	if g.busy || g.pending == nil {
		g.mu.Unlock()
		return
	}
	f := g.takePendingLocked()
	g.mu.Unlock()
	g.deliver(f, false)
}

// start sends f on a goroutine of its own and keeps sending what waited meanwhile. Called with g.mu held.
func (g *FrameGate) start(f queuedFrame) {
	g.busy, g.last = true, time.Now()
	go g.deliver(f, false)
}

// deliver sends f and drains queued frames. When drain is true (or the gate is closed), it sends all buffered
// frames immediately without arming a rate-limit timer.
func (g *FrameGate) deliver(f queuedFrame, drain bool) {
	for {
		frame := f.output()
		started := time.Now()
		g.send(frame)
		elapsed := time.Since(started)
		g.mu.Lock()
		// Give a contended writer time to catch up. Quicker writes decay the estimate back to the profile target.
		g.pressure = g.pressure * 3 / 4
		if g.pending != nil && elapsed >= g.baseGap()/2 {
			g.pressure = max(g.pressure, 2*min(elapsed, MaxPacingGap/2))
		}
		if g.pending == nil {
			g.done()
			return
		}
		if !drain && !g.closed {
			if wait := g.gap() - time.Since(g.last); wait > 0 {
				g.armLocked(wait)
				g.done()
				return
			}
		}
		f = g.takePendingLocked()
		g.mu.Unlock()
	}
}

func (g *FrameGate) takePendingLocked() queuedFrame {
	f := *g.pending
	g.pending, g.busy, g.last = nil, true, time.Now()
	g.signalSpaceLocked()
	return f
}

func (g *FrameGate) signalSpaceLocked() {
	if g.space != nil {
		close(g.space)
		g.space = nil
	}
}

// done ends a run of sends. Called with g.mu held; releases it.
func (g *FrameGate) done() {
	g.busy = false
	if g.idle != nil {
		g.idle.Broadcast()
	}
	g.mu.Unlock()
}

// Closed reports whether the gate has been closed (test/observability).
func (g *FrameGate) Closed() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.closed
}

// Flush sends what is held now, waiting for any send under way without leaving a timer armed.
func (g *FrameGate) Flush() {
	g.drain(false, true)
}

// Close ends the gate: further puts are ignored, any timer is stopped, and writes and redraw requests finish
// before close returns.
func (g *FrameGate) Close() {
	g.drain(true, true)
}

// Discard ends the gate without sending buffered frames, waiting for any write or redraw already in progress.
func (g *FrameGate) Discard() {
	g.drain(true, false)
}

func (g *FrameGate) drain(closeGate, sendPending bool) {
	g.mu.Lock()
	if closeGate {
		g.closed = true
		g.signalSpaceLocked()
		if !sendPending {
			g.pending = nil
		}
	}
	g.stopTimerLocked()
	if g.idle == nil {
		g.idle = sync.NewCond(&g.mu)
	}
	for g.busy || (closeGate && g.refreshing) {
		g.idle.Wait()
	}
	g.stopTimerLocked()
	if !sendPending || g.pending == nil {
		g.mu.Unlock()
		return
	}
	f := g.takePendingLocked()
	g.mu.Unlock()
	g.deliver(f, true)
}

// queuedFrame keeps host bytes intact across UTF-8 and escape sequence boundaries. It decodes only on a
// merge and encodes only when the combined frame leaves the queue.
type queuedFrame struct {
	host.Frame
	decoded []byte
}

func (f *queuedFrame) size() int {
	return len(f.Data) + base64.StdEncoding.EncodedLen(len(f.decoded))
}

func (f *queuedFrame) merge(next host.Frame) {
	f.Width, f.Height = next.Width, next.Height
	if f.decoded == nil {
		decoded, err := base64.StdEncoding.DecodeString(f.Data)
		if err != nil {
			f.Data += next.Data // preserve the host's bytes even when it emits invalid base64
			return
		}
		f.decoded, f.Data = decoded, ""
	}
	decoded, err := base64.StdEncoding.AppendDecode(f.decoded, []byte(next.Data))
	if err != nil {
		f.Data, f.decoded = base64.StdEncoding.EncodeToString(f.decoded)+next.Data, nil
		return
	}
	f.decoded = decoded
}

func (f queuedFrame) output() host.Frame {
	if f.decoded != nil {
		f.Data = base64.StdEncoding.EncodeToString(f.decoded)
	}
	return f.Frame
}
