package devices

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

const claudeDirsBackoffMin = stateWriteBackoffMin

// claudeDirsWriter coalesces claude.dirs events per Machine behind a dirty bit and retries
// failed Store reads/writes with bounded exponential backoff on db.Background.
// Lock-order invariant: w.mu and m.claudeDirsMu are NEVER nested.
type claudeDirsWriter struct {
	m          *Machine
	lifecycle  context.Context
	storeWait  time.Duration
	backoffMin time.Duration
	backoffMax time.Duration
	drainWait  time.Duration
	pause      func(ctx context.Context, attempt int, delay time.Duration)

	wake chan struct{}
	done chan struct{}

	mu      sync.Mutex
	dirty   bool
	version uint64
	pending []string
	flushed chan struct{}
	exited  bool
}

func newClaudeDirsWriter(m *Machine) *claudeDirsWriter {
	wait, lifecycle := m.storeWait, m.ctx
	if wait <= 0 {
		wait = nodeStoreWait
	}
	if lifecycle == nil {
		lifecycle = context.Background()
	}
	return &claudeDirsWriter{
		m: m, lifecycle: lifecycle, storeWait: wait,
		backoffMin: claudeDirsBackoffMin, backoffMax: stateWriteBackoffMax, drainWait: stateWriterDrainWait,
		wake: make(chan struct{}, 1), done: make(chan struct{}),
	}
}

func (w *claudeDirsWriter) enqueue(dirs []string) bool {
	w.mu.Lock()
	if w.exited {
		w.mu.Unlock()
		return false
	}
	added := false
	for _, d := range dirs {
		if d == "" {
			continue
		}
		added = true
		if !slices.Contains(w.pending, d) {
			w.pending = append(w.pending, d)
		}
	}
	if !added {
		w.mu.Unlock()
		return true
	}
	w.dirty = true
	w.version++
	w.mu.Unlock()
	select {
	case w.wake <- struct{}{}:
	default:
	}
	return true
}

func (w *claudeDirsWriter) progressLocked() {
	if w.flushed != nil {
		close(w.flushed)
	}
	w.flushed = make(chan struct{})
}

func (w *claudeDirsWriter) seal(onlyIfClean bool) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if onlyIfClean && w.dirty && len(w.pending) > 0 {
		return false
	}
	if onlyIfClean {
		w.dirty, w.pending = false, nil
	}
	w.exited = true
	w.progressLocked()
	return true
}

func (w *claudeDirsWriter) flushOnce(parent context.Context) error {
	w.mu.Lock()
	if !w.dirty || len(w.pending) == 0 {
		w.dirty, w.pending = false, nil
		w.mu.Unlock()
		return nil
	}
	snapVer, snapDirs := w.version, slices.Clone(w.pending)
	w.mu.Unlock()

	if parent == nil {
		parent = context.Background()
	}
	wait := w.storeWait
	if wait <= 0 {
		wait = nodeStoreWait
	}
	ctx, cancel := context.WithTimeout(db.Background(parent), wait)
	err := w.m.rememberClaudeDirsWithCtx(ctx, snapDirs)
	cancel()
	if err != nil {
		return err
	}

	w.mu.Lock()
	if w.version == snapVer {
		w.dirty, w.pending = false, nil
	}
	w.progressLocked()
	w.mu.Unlock()
	return nil
}

func (w *claudeDirsWriter) run() {
	defer func() {
		w.seal(false)
		close(w.done)
	}()
	failures := 0
	for {
		w.mu.Lock()
		clean := !w.dirty || len(w.pending) == 0
		w.mu.Unlock()
		if clean {
			select {
			case <-w.wake:
				continue
			case <-w.lifecycle.Done():
				w.drain()
				return
			}
		}
		if err := w.flushOnce(context.Background()); err == nil {
			failures = 0
		} else {
			delay := expBackoff(w.backoffMin, w.backoffMax, claudeDirsBackoffMin, stateWriteBackoffMax, failures)
			failures++
			if w.pause != nil {
				w.pause(w.lifecycle, failures, delay)
			} else {
				t := time.NewTimer(delay)
				select {
				case <-t.C:
				case <-w.lifecycle.Done():
					t.Stop()
					w.drain()
					return
				}
				t.Stop()
			}
		}
		if w.lifecycle.Err() != nil {
			w.drain()
			return
		}
	}
}

func (w *claudeDirsWriter) drain() {
	wait := w.drainWait
	if wait <= 0 {
		wait = stateWriterDrainWait
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	for {
		if w.seal(true) {
			return
		}
		if w.flushOnce(ctx) == nil {
			continue
		}
		delay := w.backoffMin
		if delay <= 0 {
			delay = claudeDirsBackoffMin
		}
		select {
		case <-ctx.Done():
			w.seal(false)
			return
		case <-time.After(delay):
		}
	}
}

func (w *claudeDirsWriter) waitClean(ctx context.Context) bool {
	w.mu.Lock()
	for {
		if !w.dirty || w.exited {
			clean := !w.dirty
			w.mu.Unlock()
			return clean
		}
		if w.flushed == nil {
			w.flushed = make(chan struct{})
		}
		ch := w.flushed
		w.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return false
		}
		w.mu.Lock()
	}
}

func (w *claudeDirsWriter) waitDone(timeout time.Duration) bool {
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case <-w.done:
		return true
	case <-t.C:
		return false
	}
}

func (m *Machine) ensureClaudeDirsWriter() *claudeDirsWriter {
	m.claudeDirsWriterOnce.Do(func() {
		w := newClaudeDirsWriter(m)
		m.claudeDirsWriterMu.Lock()
		m.claudeDirsWriter = w
		m.claudeDirsWriterMu.Unlock()
		m.d.workers.Add(1)
		go func() {
			defer m.d.workers.Done()
			w.run()
		}()
	})
	m.claudeDirsWriterMu.Lock()
	w := m.claudeDirsWriter
	m.claudeDirsWriterMu.Unlock()
	return w
}
