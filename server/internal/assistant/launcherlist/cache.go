// Package launcherlist caches each computer's launchers.list answer for the assistant (#22229, #22409): one read per
// machine and host at a time (singleflight), an answer reused for CacheTTL and served while it refreshes up to StaleMax,
// and a failed read remembered for FailureTTL so a view does not wait on a failing computer again. The assistant's root
// package implements its Host (docs/server/architecture.md "The assistant root package").
//
//persona:layer application
package launcherlist

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

var (
	// CacheTTL is how long an answer is fresh; it matches the node's shell cache and the quota's freshness.
	CacheTTL = time.Minute
	// StaleMax is how old an answer may be and still be served while a slow node refreshes (#22229).
	StaleMax = 10 * time.Minute
	// FailureTTL is how long a failed read answers for the machine without asking it again (#22229).
	FailureTTL = 30 * time.Second
)

type Key struct {
	machine string
	host    string
}

type entry struct {
	raw         json.RawMessage
	at          time.Time
	connectedAt time.Time
}

type failure struct {
	err         error
	at          time.Time
	connectedAt time.Time
}

type flight struct {
	id         uint64
	gen        uint64
	allGen     uint64
	ver        uint64
	connAt     time.Time
	background bool // a stale read started this fetch, so it can finish without waiters
	waiters    int
	abandoned  bool
	cancel     context.CancelFunc
}

type Cache struct {
	mu         sync.Mutex
	entries    map[Key]entry
	failures   map[Key]failure
	entryVer   map[Key]uint64
	nextSeq    map[Key]uint64
	storedSeq  map[Key]uint64
	refreshing map[Key]int
	gen        map[string]uint64
	allGen     uint64
	flights    map[Key]*flight
	nextFlight uint64
	group      singleflight.Group

	now           func() time.Time
	onFlightEnter func(Key) // test hook: called after a caller enters singleflight
}

// ReadOpts is how a read asks (ReadIn): host is the engine host ("" the machine's own list); refresh asks the node to
// rescan (refresh:true) and bypasses the cache, storing a success; bypassRead bypasses the cache without refresh:true
// (the zshrc snapshot refresh); retryFailed: a start's read, which a remembered failure does not answer (it asks the
// node, or joins the fetch in flight) while a stale answer still serves.
type ReadOpts struct {
	host        string
	refresh     bool
	bypassRead  bool
	retryFailed bool
}

// ReadIn is an ordinary read of the list in host ("": the machine's own list).
func ReadIn(host string) ReadOpts { return ReadOpts{host: host} }

// WithRefresh asks the node to rescan when on.
func (o ReadOpts) WithRefresh(on bool) ReadOpts { o.refresh = on; return o }

// WithBypass bypasses the cache without a rescan when on.
func (o ReadOpts) WithBypass(on bool) ReadOpts { o.bypassRead = on; return o }

// WithRetryFailed does not take a remembered failure as the answer when on (a start's read).
func (o ReadOpts) WithRetryFailed(on bool) ReadOpts { o.retryFailed = on; return o }

// Host is the engine host the read is for.
func (o ReadOpts) Host() string { return o.host }

// Refresh: the read asks the node to rescan.
func (o ReadOpts) Refresh() bool { return o.refresh }

// BypassRead: the read bypasses the cache without a rescan.
func (o ReadOpts) BypassRead() bool { return o.bypassRead }

// Host is what the cache needs from the rest of the assistant.
type Host interface {
	Canonical(machine string) string
	// ConnectedAt is when machine's node connected (zero when unknown): an answer from another connection is not served.
	ConnectedAt(machine string) time.Time
	// Fetch asks machine's node for its list (refresh: rescan); an empty answer is {}.
	Fetch(ctx context.Context, machine, host string, refresh bool) (json.RawMessage, error)
	// SyncTimeout is how long a list read waits for one machine (launcherSyncTimeout).
	SyncTimeout() time.Duration
}

func (c *Cache) nowTime() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// getLocked returns a usable answer and whether it is stale.
func (c *Cache) getLocked(key Key, connAt time.Time) (raw json.RawMessage, stale bool) {
	if CacheTTL <= 0 {
		return nil, false
	}
	entry, ok := c.entries[key]
	if !ok {
		return nil, false
	}
	age := c.nowTime().Sub(entry.at)
	if !entry.connectedAt.Equal(connAt) || age >= max(CacheTTL, StaleMax) {
		delete(c.entries, key)
		return nil, false
	}
	return entry.raw, age >= CacheTTL
}

func (c *Cache) failureLocked(key Key, connAt time.Time) error {
	failure, ok := c.failures[key]
	if !ok {
		return nil
	}
	if !failure.connectedAt.Equal(connAt) || c.nowTime().Sub(failure.at) >= FailureTTL {
		delete(c.failures, key)
		return nil
	}
	return failure.err
}

func (c *Cache) storeFailureLocked(key Key, connAt time.Time, err error) {
	if c.failures == nil {
		c.failures = map[Key]failure{}
	}
	c.failures[key] = failure{err: err, at: c.nowTime(), connectedAt: connAt}
}

func (c *Cache) allocSeqLocked(key Key) uint64 {
	if c.nextSeq == nil {
		c.nextSeq = map[Key]uint64{}
	}
	c.nextSeq[key]++
	return c.nextSeq[key]
}

func (c *Cache) storeLocked(key Key, raw json.RawMessage, connAt time.Time, seq uint64) {
	if CacheTTL <= 0 || !json.Valid(raw) {
		return
	}
	if seq <= c.storedSeq[key] {
		return
	}
	if c.entries == nil {
		c.entries = map[Key]entry{}
	}
	if c.entryVer == nil {
		c.entryVer = map[Key]uint64{}
	}
	if c.storedSeq == nil {
		c.storedSeq = map[Key]uint64{}
	}
	c.entries[key] = entry{
		raw:         raw,
		at:          c.nowTime(),
		connectedAt: connAt,
	}
	c.entryVer[key]++
	c.storedSeq[key] = seq
	delete(c.failures, key)
	delete(c.flights, key)
}

// Invalidate drops machine's answers and remembered failures (""; every machine's), and any fetch in flight
// stops counting.
func (c *Cache) Invalidate(machine string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if machine == "" {
		c.allGen++
		clear(c.entries)
		clear(c.failures)
		clear(c.flights)
		return
	}
	if c.gen == nil {
		c.gen = map[string]uint64{}
	}
	c.gen[machine]++
	for k := range c.entries {
		if k.machine == machine {
			delete(c.entries, k)
		}
	}
	for k := range c.failures {
		if k.machine == machine {
			delete(c.failures, k)
		}
	}
	for k := range c.flights {
		if k.machine == machine {
			delete(c.flights, k)
		}
	}
}

func unmarshal(raw json.RawMessage, out any) error {
	if out == nil || len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, out)
}

type budgetKey struct{}

// WithBudget bounds a launcher-list read by d, the time the computer has to answer. When that bound ends the
// wait, not a shorter deadline of the caller's own, and d is at least syncTimeout (the list's own read timeout), the computer did not answer
// in its time: the read is the computer's timeout and starts the failure window, whichever of the waiter's and the
// fetch's equal timers fires first (#22409).
func WithBudget(ctx context.Context, d, syncTimeout time.Duration) (context.Context, context.CancelFunc) {
	cctx, cancel := context.WithTimeout(ctx, d)
	budget, _ := cctx.Deadline()
	if parent, ok := ctx.Deadline(); d >= syncTimeout && (!ok || parent.After(budget)) {
		cctx = context.WithValue(cctx, budgetKey{}, budget)
	}
	return cctx, cancel
}

// budgetRanOut: ctx ended on its WithBudget bound, a deadline no caller shortened.
func budgetRanOut(ctx context.Context) bool {
	budget, ok := ctx.Value(budgetKey{}).(time.Time)
	deadline, has := ctx.Deadline()
	return ok && has && deadline.Equal(budget) && errors.Is(ctx.Err(), context.DeadlineExceeded)
}

func fetchTimeout(ctx context.Context, syncTimeout time.Duration) time.Duration {
	timeout := syncTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	if deadline, ok := ctx.Deadline(); ok {
		if rem := time.Until(deadline); rem > timeout {
			timeout = rem
		}
	}
	return timeout
}

// Read shares node reads by machine and host into out. Ordinary reads can serve a stale answer
// while a refresh runs or a recent failure delays retrying. Explicit refreshes and bypass reads ask the node directly.
func (c *Cache) Read(ctx context.Context, h Host, machine string, opts ReadOpts, out any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cacheMachine := h.Canonical(machine)
	if cacheMachine == "" {
		cacheMachine = machine
	}
	key := Key{machine: cacheMachine, host: opts.host}
	connAt := h.ConnectedAt(cacheMachine)
	c.mu.Lock()

	if opts.refresh || opts.bypassRead {
		gen, allGen := c.gen[cacheMachine], c.allGen
		seq := c.allocSeqLocked(key)
		if opts.refresh {
			if c.refreshing == nil {
				c.refreshing = map[Key]int{}
			}
			c.refreshing[key]++
		}
		c.mu.Unlock()
		if opts.refresh {
			defer func() {
				c.mu.Lock()
				c.refreshing[key]--
				if c.refreshing[key] <= 0 {
					delete(c.refreshing, key)
				}
				c.mu.Unlock()
			}()
		}
		raw, err := h.Fetch(ctx, machine, opts.host, opts.refresh)
		if err != nil {
			return err
		}
		if json.Valid(raw) {
			c.mu.Lock()
			if c.gen[cacheMachine] == gen && c.allGen == allGen &&
				h.ConnectedAt(cacheMachine).Equal(connAt) &&
				(opts.refresh || c.refreshing[key] == 0) {
				c.storeLocked(key, raw, connAt, seq)
			}
			c.mu.Unlock()
		}
		return unmarshal(raw, out)
	}

	raw, stale := c.getLocked(key, connAt)
	if raw != nil && !stale {
		c.mu.Unlock()
		return unmarshal(raw, out)
	}
	if err := c.failureLocked(key, connAt); err != nil && !opts.retryFailed {
		c.mu.Unlock()
		if stale {
			return unmarshal(raw, out)
		}
		return err
	}
	f := c.flights[key]
	if f != nil && !f.connAt.Equal(connAt) {
		delete(c.flights, key)
		f = nil
	}
	if stale && f != nil {
		c.mu.Unlock()
		return unmarshal(raw, out)
	}
	if f == nil {
		c.nextFlight++
		f = &flight{
			id:         c.nextFlight,
			gen:        c.gen[cacheMachine],
			allGen:     c.allGen,
			ver:        c.entryVer[key],
			connAt:     connAt,
			background: stale,
		}
		if c.flights == nil {
			c.flights = map[Key]*flight{}
		}
		c.flights[key] = f
	}
	if !stale {
		f.waiters++
	}
	sfKey := fmt.Sprintf("%s\x00%s\x00%d", key.machine, key.host, f.id)
	onEnter := c.onFlightEnter

	detachedBase := context.WithoutCancel(ctx)
	timeoutCtx := ctx
	if stale {
		timeoutCtx = detachedBase
	}
	timeout := fetchTimeout(timeoutCtx, h.SyncTimeout())
	ch := c.group.DoChan(sfKey, func() (any, error) {
		c.mu.Lock()
		if f.abandoned {
			if c.flights[key] == f {
				delete(c.flights, key)
			}
			c.mu.Unlock()
			return nil, context.Canceled
		}
		// Only recheck an entry from this connection. This flight may have lost its slot to a reconnect.
		entry, ok := c.entries[key]
		if ok && entry.connectedAt.Equal(f.connAt) && c.gen[cacheMachine] == f.gen && c.allGen == f.allGen {
			if raw, stale := c.getLocked(key, f.connAt); raw != nil && !stale {
				if c.flights[key] == f {
					delete(c.flights, key)
				}
				c.mu.Unlock()
				return raw, nil
			}
		}
		fetchCtx, cancel := context.WithTimeout(detachedBase, timeout)
		f.cancel = cancel
		seq := c.allocSeqLocked(key)
		c.mu.Unlock()
		defer cancel()

		raw, err := h.Fetch(fetchCtx, machine, opts.host, false)
		c.mu.Lock()
		if c.flights[key] == f {
			delete(c.flights, key)
		}
		if !f.abandoned &&
			c.gen[cacheMachine] == f.gen && c.allGen == f.allGen && c.entryVer[key] == f.ver &&
			c.refreshing[key] == 0 &&
			h.ConnectedAt(cacheMachine).Equal(f.connAt) {
			if err == nil {
				c.storeLocked(key, raw, f.connAt, seq)
			} else if !errors.Is(err, context.Canceled) {
				c.storeFailureLocked(key, f.connAt, err)
			}
		}
		c.mu.Unlock()
		return raw, err
	})
	c.mu.Unlock()
	if onEnter != nil {
		onEnter(key)
	}
	if stale {
		return unmarshal(raw, out)
	}

	select {
	case res := <-ch:
		c.mu.Lock()
		f.waiters--
		c.mu.Unlock()
		if res.Err != nil {
			if ctx.Err() != nil && errors.Is(res.Err, context.Canceled) {
				return ctx.Err()
			}
			return res.Err
		}
		raw, _ := res.Val.(json.RawMessage)
		return unmarshal(raw, out)
	case <-ctx.Done():
		c.mu.Lock()
		f.waiters--
		if f.waiters == 0 && !f.background {
			f.abandoned = true
			if f.cancel != nil {
				f.cancel()
			}
			if c.flights[key] == f {
				delete(c.flights, key)
			}
			// The computer did not answer in its time: the same timeout the fetch's own timer would have recorded.
			if budgetRanOut(ctx) &&
				c.gen[cacheMachine] == f.gen && c.allGen == f.allGen && c.entryVer[key] == f.ver &&
				c.refreshing[key] == 0 && h.ConnectedAt(cacheMachine).Equal(f.connAt) {
				c.storeFailureLocked(key, f.connAt, context.DeadlineExceeded)
			}
		}
		c.mu.Unlock()
		return ctx.Err()
	}
}

// KeyOf is the cache key of machine's list in host.
func KeyOf(machine, host string) Key { return Key{machine: machine, host: host} }

// UseClock makes now the cache's clock (tests).
func (c *Cache) UseClock(now func() time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = now
}

// OnFlightEnter calls f after a caller enters a fetch's singleflight (tests; nil: none).
func (c *Cache) OnFlightEnter(f func(Key)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.onFlightEnter = f
}

// Seed stores raw as key's answer, read at at from the connection that started at connectedAt (tests).
func (c *Cache) Seed(key Key, raw json.RawMessage, at, connectedAt time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[Key]entry{}
	}
	c.entries[key] = entry{raw: raw, at: at, connectedAt: connectedAt}
}

// Peek decodes a cached (including stale) entry for (machine, host) into out without fetching from the node.
func (c *Cache) Peek(machine, host string, connAt time.Time, out any) bool {
	c.mu.Lock()
	raw, _ := c.getLocked(Key{machine: machine, host: host}, connAt)
	c.mu.Unlock()
	return len(raw) > 0 && unmarshal(raw, out) == nil
}

// Len is how many answers the cache holds (tests).
func (c *Cache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}
