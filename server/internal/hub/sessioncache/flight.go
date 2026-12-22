package sessioncache

import (
	"context"
	"sync"
)

// readFlights are the remote reads out for pages the cache does not hold (Read), by fence ticket and query.
type readFlights struct {
	mu sync.Mutex
	m  map[flightKey]*flight
}

type flightKey struct {
	ticket Ticket
	query  Query
}

// flight is one remote read: its answer once done is closed, and how many requests still wait for it.
type flight struct {
	done    chan struct{}
	page    Page
	err     error
	waiters int
	cancel  context.CancelFunc
}

// Read answers q for key when the cache does not: it mints the read fence before the remote read, so a clear, rewind,
// delete or structural switch landing meanwhile keeps the late answer out of the cache and the offline fallback from
// serving the cleared tail; it falls back to the cached tail when the computer cannot be reached and stores what it
// read. A page the cache can hold, asked for again under the same fence while its read is out, waits for that read
// instead of reading again: a chat opening asked for the same page several times at once, and each was a round trip
// to the computer. Each request gets its own copy of the items; the read stops when every request waiting for it has
// gone, and one asked for after that reads anew. Strict, user-input, before-clear and fold-range reads read alone.
func (c *Cache) Read(ctx context.Context, key Key, session Session, q Query, read func(context.Context) (Page, error)) (Page, error) {
	ticket := c.BeginRead(key)
	if c == nil || !q.cacheable() {
		return c.readOnce(ctx, key, session, q, ticket, read)
	}
	if err := ctx.Err(); err != nil {
		return Page{}, err
	}
	k := flightKey{ticket: ticket, query: q}
	c.reads.mu.Lock()
	f := c.reads.m[k]
	if f == nil {
		// Detach both cancellation and the first waiter's deadline: each waiter watches its own
		// ctx.Done() and cancels the flight once no waiter remains, so a shorter-lived caller
		// timing out cannot abort longer-lived co-waiters.
		readCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		f = &flight{done: make(chan struct{}), cancel: cancel}
		if c.reads.m == nil {
			c.reads.m = map[flightKey]*flight{}
		}
		c.reads.m[k] = f
		go func() {
			f.page, f.err = c.readOnce(readCtx, key, session, q, ticket, read)
			c.reads.forget(k, f)
			cancel()
			close(f.done)
		}()
	}
	f.waiters++
	c.reads.mu.Unlock()
	select {
	case <-f.done:
		p := f.page
		p.items = cloneItems(p.items)
		return p, f.err
	case <-ctx.Done():
		c.reads.mu.Lock()
		f.waiters--
		if f.waiters == 0 {
			if c.reads.m[k] == f {
				delete(c.reads.m, k)
			}
			f.cancel()
		}
		c.reads.mu.Unlock()
		return Page{}, ctx.Err()
	}
}

func (r *readFlights) forget(k flightKey, f *flight) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.m[k] == f {
		delete(r.m, k)
	}
}

func (c *Cache) readOnce(ctx context.Context, key Key, session Session, q Query, ticket Ticket, read func(context.Context) (Page, error)) (Page, error) {
	p, err := read(ctx)
	if err != nil {
		if NodeUnavailable(err) {
			if stale, ok := c.StaleRead(key, session, q, ticket); ok {
				return stale, nil
			}
		}
		return Page{}, err
	}
	c.StoreRead(key, ticket, session, q, p)
	return p, nil
}
