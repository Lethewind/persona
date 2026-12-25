package nodekit

import (
	"context"
	"sync"
	"time"
)

// backgroundStopWait bounds how long the end of a connection waits for its background work.
const backgroundStopWait = 5 * time.Second

// PollAt calls done at each offset from now until it returns true or ctx ends.
func PollAt(ctx context.Context, offsets []time.Duration, done func() bool) {
	start := time.Now()
	for _, at := range offsets {
		timer := time.NewTimer(time.Until(start.Add(at)))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		if done() {
			return
		}
	}
}

// Background tracks goroutines that end with the connection that started them.
// The zero value is ready; before Open, work runs under context.Background.
type Background struct {
	mu  sync.Mutex
	ctx context.Context
	wg  sync.WaitGroup
}

// Open binds later work to ctx and returns the wait for it, to call after ctx is canceled.
func (b *Background) Open(ctx context.Context) (wait func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ctx = ctx
	return b.wait
}

// Go runs f unless the bound context has ended. f must return when its context does.
func (b *Background) Go(f func(context.Context)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	ctx := b.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return
	}
	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		f(ctx)
	}()
}

func (b *Background) wait() {
	// A Go that saw the context live has added to wg by the time the lock is free.
	b.mu.Lock()
	b.mu.Unlock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		b.wg.Wait()
	}()
	select {
	case <-done:
	case <-time.After(backgroundStopWait):
	}
}
