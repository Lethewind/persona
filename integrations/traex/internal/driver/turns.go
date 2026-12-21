package driver

import (
	"context"
	"sync"
	"time"
)

// turnTracker correlates turn/completed notifications with interrupt calls so
// session.interrupt can resolve settled:true only after the turn really ends.
//
// A completion can race the StartTurn response that hands the driver the turn
// id: the app-server may emit turn/completed before the driver registers the
// id. complete therefore creates and closes the signal for an unknown id, and
// register reuses an already-finished signal. Closed signals are pruned after
// a grace period so a long-lived driver does not retain one channel per turn.
type turnTracker struct {
	mu      sync.Mutex
	signals map[string]*turnSignal
}

type turnSignal struct {
	done     chan struct{}
	once     sync.Once
	closedAt time.Time
}

func newTurnTracker() *turnTracker {
	return &turnTracker{signals: map[string]*turnSignal{}}
}

func newTurnSignal() *turnSignal {
	return &turnSignal{done: make(chan struct{})}
}

// register creates the completion signal for a turn. It is idempotent: a turn
// registered twice keeps the first signal, including one that already completed.
func (t *turnTracker) register(turnID string) {
	if turnID == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.signals[turnID]; !ok {
		t.signals[turnID] = newTurnSignal()
	}
	t.pruneLocked(time.Now())
}

// complete signals a turn's completion, creating the signal if the
// notification arrived before registration. Duplicate completions are safe.
func (t *turnTracker) complete(turnID string) {
	if turnID == "" {
		return
	}
	t.mu.Lock()
	sig, ok := t.signals[turnID]
	if !ok {
		sig = newTurnSignal()
		t.signals[turnID] = sig
	}
	t.mu.Unlock()
	sig.once.Do(func() {
		sig.closedAt = time.Now()
		close(sig.done)
	})
}

// wait blocks until the turn completes, the context ends, or the timeout
// elapses. It reports whether the turn completed. A turn with no signal is
// treated as already settled (nothing is running).
func (t *turnTracker) wait(ctx context.Context, turnID string) bool {
	if turnID == "" {
		return true
	}
	t.mu.Lock()
	sig, ok := t.signals[turnID]
	t.mu.Unlock()
	if !ok {
		return true
	}
	select {
	case <-sig.done:
		return true
	case <-ctx.Done():
		return false
	}
}

// pruneLocked removes signals closed longer than the grace period. It must be
// called with mu held.
func (t *turnTracker) pruneLocked(now time.Time) {
	const grace = 5 * time.Minute
	for id, sig := range t.signals {
		select {
		case <-sig.done:
			if now.Sub(sig.closedAt) > grace {
				delete(t.signals, id)
			}
		default:
		}
	}
}

func (t *turnTracker) quiet() bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, s := range t.signals {
		select {
		case <-s.done:
		default:
			return false
		}
	}
	return true
}
