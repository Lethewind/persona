package cache

import (
	"context"
	"sync"
	"time"
)

const Debounce = 200 * time.Millisecond

// Work owns the background jobs of one extension run.
type Work struct {
	mu     sync.Mutex
	ctx    context.Context
	cancel context.CancelFunc
	closed bool
	wg     sync.WaitGroup
}

func (w *Work) Init(parent context.Context) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return false
	}
	w.ctx, w.cancel = context.WithCancel(parent)
	return true
}

func (w *Work) Start(run func(context.Context)) bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || w.ctx == nil || w.ctx.Err() != nil {
		return false
	}
	w.wg.Go(func() { run(w.ctx) })
	return true
}

func (w *Work) Close() {
	w.mu.Lock()
	w.closed = true
	if w.cancel != nil {
		w.cancel()
	}
	w.mu.Unlock()
	w.wg.Wait()
}

// Batch collects a burst of requests into one job and serializes its runs.
// A queued disk write can flush on cancellation. Network and UI jobs honor ctx.
type Batch struct {
	mu      sync.Mutex
	running bool
	pending bool
}

func (b *Batch) Schedule(w *Work, run func(context.Context)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pending = true
	if !b.running {
		b.running = w.Start(func(ctx context.Context) {
			for {
				timer := time.NewTimer(Debounce)
				select {
				case <-timer.C:
				case <-ctx.Done():
					timer.Stop()
				}

				b.mu.Lock()
				b.pending = false
				b.mu.Unlock()
				run(ctx)

				b.mu.Lock()
				if !b.pending {
					b.running = false
					b.mu.Unlock()
					return
				}
				b.mu.Unlock()
			}
		})
	}
}
