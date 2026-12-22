// Package app owns the concurrent, TTL-bounded push-grading effective-config cache
// engine: single-flight merged loads, generation invalidation, caller cancellation,
// expiry and last-good-snapshot reuse after a failed reload. It depends only on the
// narrow ReadFunc port and the pure rules resolution; it never imports the hub root
// package or its Store, so the engine stays reusable and testable without a database.
//
// The clock is caller-injected at construction through NewWithClock;
// production wires it to the Pusher clock and tests pass a controlled clock.
// Every synchronization point is a channel or mutex, so the local -race tests
// need no fixed sleeps.
//
//persona:layer application
package app

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/hub/push/rules"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
)

// ReadFunc loads one consistent base/layer snapshot. The hub root adapts its
// Store-backed readPushGradingSnapshot to this narrow function; the engine never
// sees the whole Store.
type ReadFunc func(context.Context) (rules.Snapshot, error)

type load struct {
	done     chan struct{}
	cancel   context.CancelFunc
	gen      uint64
	waiters  int
	snapshot *rules.Snapshot
	err      error
}

// Cache keeps one consistent base/layer snapshot and resolves it independently for
// each manager through rules. A failed reload retains the last good snapshot until
// another TTL interval passes.
//
// Every field is unexported: the cache is an application state machine, not an
// exported record shape.
type Cache struct {
	mu       sync.Mutex
	now      func() time.Time
	ttl      time.Duration
	gen      uint64
	snapshot *rules.Snapshot
	expires  time.Time
	loading  *load
}

// New builds a cache with the given TTL and the wall clock. A non-positive TTL
// falls back to the caller's default (the hub root passes gradingConfigTTL).
func New(ttl time.Duration) *Cache {
	return NewWithClock(ttl, time.Now)
}

// NewWithClock builds a cache with the given TTL and time source. Tests inject a
// controlled clock at construction; a nil now falls back to the wall clock.
func NewWithClock(ttl time.Duration, now func() time.Time) *Cache {
	if ttl <= 0 {
		ttl = 15 * time.Second
	}
	if now == nil {
		now = time.Now
	}
	return &Cache{now: now, ttl: ttl}
}

// TTL reports the configured freshness interval.
func (c *Cache) TTL() time.Duration { return c.ttl }

// Load returns the current fresh snapshot, merging concurrent callers onto one
// in-flight read.
func (c *Cache) Load(ctx context.Context, read ReadFunc) (rules.Snapshot, error) {
	for {
		c.mu.Lock()
		if c.snapshot != nil && c.now().Before(c.expires) {
			snapshot := *c.snapshot
			c.mu.Unlock()
			return snapshot, nil
		}
		if err := ctx.Err(); err != nil {
			c.mu.Unlock()
			return rules.Snapshot{}, err
		}
		flight := c.loading
		if flight == nil {
			loadCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
			flight = &load{
				done:   make(chan struct{}),
				cancel: cancel,
				gen:    c.gen,
			}
			c.loading = flight
			go c.runLoad(flight, loadCtx, read)
		}
		flight.waiters++
		c.mu.Unlock()

		select {
		case <-ctx.Done():
			c.leaveLoad(flight)
			return rules.Snapshot{}, ctx.Err()
		case <-flight.done:
		}
		if flight.snapshot != nil {
			return *flight.snapshot, nil
		}
		if flight.err != nil {
			return rules.Snapshot{}, flight.err
		}
		// The flight was superseded by Invalidate or cancelled after all waiters left; retry.
	}
}

// Effective loads the snapshot and resolves the manager-specific effective config.
func (c *Cache) Effective(ctx context.Context, read ReadFunc, manager string) (pushburst.GradingEffective, error) {
	snapshot, err := c.Load(ctx, read)
	if err != nil {
		return pushburst.GradingEffective{}, err
	}
	return snapshot.ResolveForManager(manager), nil
}

func (c *Cache) runLoad(flight *load, ctx context.Context, read ReadFunc) {
	defer flight.cancel()
	var (
		snapshot rules.Snapshot
		err      error
		finished bool
	)
	defer func() {
		if !finished {
			c.mu.Lock()
			if c.loading == flight {
				c.loading = nil
			}
			if err != nil {
				flight.err = err
			} else {
				flight.err = errors.New("push grading load aborted")
			}
			close(flight.done)
			c.mu.Unlock()
		}
	}()

	snapshot, err = read(ctx)
	c.finishLoad(flight, ctx, snapshot, err)
	finished = true
}

func (c *Cache) finishLoad(flight *load, ctx context.Context, snapshot rules.Snapshot, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	active := c.loading == flight
	if active {
		c.loading = nil
	}
	if active && c.gen == flight.gen {
		nowFn := c.now
		if nowFn == nil {
			nowFn = time.Now
		}
		if err == nil {
			snap := snapshot
			c.snapshot = &snap
			c.expires = nowFn().Add(c.ttl)
			flight.snapshot = &snap
		} else if ctx.Err() == nil {
			if c.snapshot != nil {
				c.expires = nowFn().Add(c.ttl)
				snap := *c.snapshot
				flight.snapshot = &snap
			} else {
				c.expires = time.Time{}
				flight.err = err
			}
		}
	}
	close(flight.done)
}

func (c *Cache) leaveLoad(flight *load) {
	var cancel context.CancelFunc
	c.mu.Lock()
	if c.loading == flight {
		flight.waiters--
		if flight.waiters == 0 {
			c.loading = nil
			cancel = flight.cancel
		}
	}
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// Invalidate bumps the generation, drops the cached snapshot and cancels any
// in-flight load so a stale read can never publish after the invalidation.
func (c *Cache) Invalidate() {
	var cancel context.CancelFunc
	c.mu.Lock()
	c.gen++
	c.snapshot = nil
	c.expires = time.Time{}
	if c.loading != nil {
		cancel = c.loading.cancel
		c.loading = nil
	}
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}
