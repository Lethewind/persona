package sessioncache

import (
	"context"
	"sync"
)

// BacklogWorkers belongs to one socket. Its reader starts and cancels subscriptions,
// then cancels the socket context before waiting for the last delivery to exit.
type BacklogWorkers struct {
	mu      sync.Mutex
	current map[[2]string]*backlogJob
	workers sync.WaitGroup
}

type backlogJob struct {
	cancel context.CancelFunc
}

// Start supersedes any earlier catch-up on the same machine and session.
func (w *BacklogWorkers) Start(socket context.Context, key [2]string, watch func(), deliver func(context.Context)) {
	ctx, cancel := context.WithCancel(socket)
	job := &backlogJob{cancel: cancel}
	w.mu.Lock()
	if w.current == nil {
		w.current = make(map[[2]string]*backlogJob)
	}
	previous := w.current[key]
	w.current[key] = job
	w.mu.Unlock()
	if previous != nil {
		previous.cancel()
	}

	// The node orders watch and unwatch on the socket context. Keep its lock
	// until the reply or timeout even when the reader cancels just this backlog.
	ready := make(chan struct{})
	go func() {
		defer close(ready)
		watch()
	}()
	w.workers.Go(func() {
		defer cancel()
		defer func() {
			w.mu.Lock()
			if w.current[key] == job {
				delete(w.current, key)
			}
			w.mu.Unlock()
		}()
		select {
		case <-ctx.Done():
		case <-ready:
			if ctx.Err() == nil {
				deliver(ctx)
			}
		}
	})
}

// Cancel interrupts a pending watch wait or an in-flight page fetch.
func (w *BacklogWorkers) Cancel(key [2]string) {
	w.mu.Lock()
	job := w.current[key]
	delete(w.current, key)
	w.mu.Unlock()
	if job != nil {
		job.cancel()
	}
}

// Wait joins deliveries after the socket reader has stopped.
func (w *BacklogWorkers) Wait() { w.workers.Wait() }

// QueueBacklog checks cancellation again after acquiring the conversation lock
// and between chunks of the same page.
func QueueBacklog(ctx context.Context, frames [][]byte, queue func([]byte) bool) {
	for _, frame := range frames {
		if ctx.Err() != nil || !queue(frame) {
			return
		}
	}
}
