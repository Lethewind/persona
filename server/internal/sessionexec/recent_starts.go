package sessionexec

import (
	"context"
	"sync"
	"time"
)

// RecentStarts keeps the start attempts that can still produce a live session.
// A failed attempt can withdraw its own mark, never a later start's.
type RecentStarts struct {
	mu sync.Mutex
	at map[string]*time.Time
}

// Begin records a start and returns the withdrawal for this attempt.
func (b *RecentStarts) Begin(id string, now time.Time, keep time.Duration) func() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.at == nil {
		b.at = map[string]*time.Time{}
	}
	for k, at := range b.at {
		if now.Sub(*at) >= keep {
			delete(b.at, k)
		}
	}
	b.at[id] = &now
	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.at[id] == &now {
			delete(b.at, id)
		}
	}
}

// Seen ends the hold when the running Agent has been observed.
func (b *RecentStarts) Seen(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.at, id)
}

// Within reports an attempt inside the start window unless a later recorded stop supersedes it.
func (b *RecentStarts) Within(id string, now time.Time, window time.Duration, stoppedAt int64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	at, ok := b.at[id]
	return ok && at.UnixNano() >= stoppedAt && now.Sub(*at) < window
}

// ObserveIdle rejects input arriving during a read, even if it finishes before
// the read returns. Do not take a recovery or write lease for a probe. That
// would delay a real start or suppress the node's running observation.
func (d *Directory) ObserveIdle(ctx context.Context, id string, observe func(context.Context) bool) bool {
	gen := d.Generation()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer d.input.WatchArrival(id, cancel)()
	idle := func() bool {
		return d.recovery.tailOf(id) == nil && d.writes.tailOf(id) == nil && d.input.Idle(id, 0) && ctx.Err() == nil
	}
	return idle() && observe(ctx) && idle() && gen == d.Generation()
}
