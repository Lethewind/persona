package claude

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// LivePort is the node surface PumpLive needs: resolving the watched pane, the
// pane-less plugin compaction report, one bounded screen read and the wire push.
// The node adapter keeps every test-overridable knob (cadence, read timeout,
// line count) node-owned and passes the current values through its methods.
type LivePort interface {
	// LivePane returns the working Claude pane for id, or "" when there is none.
	LivePane(id string) string
	// PluginCompactionLive returns the pane-less compaction frame, if any.
	PluginCompactionLive(id string, now time.Time) *proto.SessionLive
	// ReadLive reads and parses one status frame from pane. ok is false when
	// the read failed (the last frame is retained); a nil live with ok true means
	// the screen showed no status line.
	ReadLive(ctx context.Context, pane string) (live *proto.SessionLive, ok bool)
	// PushLive sends one frame to the watch's clients. A nil frame is the
	// terminal "no live line" signal.
	PushLive(id string, live *proto.SessionLive)
}

// LiveTracker is one watch's status-line ordering state. Its mutex serializes
// merge+record+push so a terminal null can never overtake a late emit: the push
// callback runs while the lock is held, matching the node's historical lock
// profile (which also called the peer notify under the same lock).
type LiveTracker struct {
	reading atomic.Bool
	mu      sync.Mutex
	last    *proto.SessionLive
	ended   bool
}

// Reading reports whether a read goroutine is in flight.
func (t *LiveTracker) Reading() bool { return t.reading.Load() }

// SetReading sets the in-flight flag.
func (t *LiveTracker) SetReading(v bool) { t.reading.Store(v) }

// HasLast reports whether a frame has been emitted and not yet cleared.
func (t *LiveTracker) HasLast() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.last != nil
}

// Emit merges l against the last emitted frame and the ended gate, records the
// winner and invokes push for it WHILE HOLDING the ordering lock. MergeLive's
// ok is false only when nothing should be sent (ended or unchanged); ok true
// with a nil frame is the terminal "line went away" null and must be pushed.
func (t *LiveTracker) Emit(l *proto.SessionLive, push func(*proto.SessionLive)) {
	t.mu.Lock()
	defer t.mu.Unlock()
	emit, ok := MergeLive(t.last, l, t.ended)
	if !ok {
		return
	}
	t.last = emit
	if push != nil {
		push(emit)
	}
}

// End marks the watch ended, clears the last frame and pushes the terminal null
// while holding the ordering lock, so no later emit can precede or overtake it.
// It reports whether a terminal push was needed.
func (t *LiveTracker) End(push func(*proto.SessionLive)) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.ended = true
	if t.last == nil {
		return false
	}
	t.last = nil
	if push != nil {
		push(nil)
	}
	return true
}

// PumpLive runs one status-line tick for a watch, preserving the node's exact
// branching: skip while a read is in flight; with no pane, prefer the plugin
// compaction frame, otherwise stop unless a frame was already shown (in which
// case a nil read is still launched); with a pane, launch exactly one bounded
// read goroutine. The caller supplies id and the port adapter.
func PumpLive(ctx context.Context, id string, tracker *LiveTracker, port LivePort) {
	if tracker.Reading() {
		return
	}
	pane := port.LivePane(id)
	push := func(l *proto.SessionLive) { port.PushLive(id, l) }
	if pane == "" {
		if live := port.PluginCompactionLive(id, time.Now()); live != nil {
			tracker.Emit(live, push)
			return
		}
		if !tracker.HasLast() {
			return
		}
	}
	tracker.SetReading(true)
	go func() {
		defer tracker.SetReading(false)
		var live *proto.SessionLive
		if pane != "" {
			var ok bool
			if live, ok = port.ReadLive(ctx, pane); !ok {
				return
			}
		}
		tracker.Emit(live, push)
	}()
}
