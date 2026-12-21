package transcriptindex

import (
	"bytes"
	"context"
	"encoding/json"
	"sync"
	"time"
)

type flightEntry[V any] struct {
	done        chan struct{}
	cancel      context.CancelFunc
	waiters     int
	finished    bool
	invalidated bool
	res         V
	err         error
}

// FlightGroup coalesces concurrent identical read flights without caching completed responses across revisions.
// Each waiter observes its own context; the shared worker is cancelled only when every waiter cancels or when
// InvalidateCancel evicts matching keys. Invalidated flights never publish stale results to waiters.
type FlightGroup[K comparable, V any] struct {
	mu      sync.Mutex
	flights map[K]*flightEntry[V]
	active  map[*flightEntry[V]]K
}

// Waiters returns the current waiter count for key's active flight, or 0 if none is active.
func (g *FlightGroup[K, V]) Waiters(key K) int {
	if g == nil {
		return 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if f := g.flights[key]; f != nil {
		return f.waiters
	}
	return 0
}

// Invalidate drops matching keys from future coalescing without cancelling active workers.
func (g *FlightGroup[K, V]) Invalidate(match func(K) bool) {
	if g == nil {
		return
	}
	g.mu.Lock()
	for k := range g.flights {
		if match(k) {
			delete(g.flights, k)
		}
	}
	g.mu.Unlock()
}

// InvalidateCancel evicts matching keys (including workers previously detached by Invalidate), marks them invalidated
// so in-flight workers cannot publish stale results or errors, and cancels their shared flight contexts outside the mutex.
func (g *FlightGroup[K, V]) InvalidateCancel(match func(K) bool) {
	if g == nil {
		return
	}
	var cancels []context.CancelFunc
	g.mu.Lock()
	for f, k := range g.active {
		if match(k) {
			f.invalidated = true
			if g.flights[k] == f {
				delete(g.flights, k)
			}
			if !f.finished && f.cancel != nil {
				cancels = append(cancels, f.cancel)
			}
		}
	}
	g.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

// Do joins an active flight for key or launches one using fn. If timeout > 0 the shared flight context is bounded
// by timeout; otherwise it uses context.WithCancel(context.Background()). clone clones non-error results per waiter.
func (g *FlightGroup[K, V]) Do(ctx context.Context, key K, timeout time.Duration, clone func(V) V, fn func(context.Context) (V, error)) (V, error) {
	var zero V
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	g.mu.Lock()
	if g.flights == nil {
		g.flights = make(map[K]*flightEntry[V])
	}
	if g.active == nil {
		g.active = make(map[*flightEntry[V]]K)
	}
	f, joined := g.flights[key]
	if joined {
		f.waiters++
		g.mu.Unlock()
	} else {
		var flightCtx context.Context
		var flightCancel context.CancelFunc
		if timeout > 0 {
			flightCtx, flightCancel = context.WithTimeout(context.Background(), timeout)
		} else {
			flightCtx, flightCancel = context.WithCancel(context.Background())
		}
		f = &flightEntry[V]{
			done:    make(chan struct{}),
			cancel:  flightCancel,
			waiters: 1,
		}
		g.flights[key] = f
		g.active[f] = key
		g.mu.Unlock()

		go func() {
			var (
				res V
				err error
			)
			defer func() {
				g.mu.Lock()
				ctxErr := flightCtx.Err()
				f.finished = true
				if g.flights[key] == f {
					delete(g.flights, key)
				}
				delete(g.active, f)
				if f.invalidated || (err == nil && ctxErr != nil) {
					res, err = zero, context.Canceled
				}
				f.res = res
				f.err = err
				close(f.done)
				g.mu.Unlock()
				flightCancel()
			}()
			res, err = fn(flightCtx)
		}()
	}

	select {
	case <-f.done:
		if f.err != nil {
			return zero, f.err
		}
		if clone != nil {
			return clone(f.res), nil
		}
		return f.res, nil
	case <-ctx.Done():
		var cancelFlight context.CancelFunc
		g.mu.Lock()
		f.waiters--
		if f.waiters == 0 && !f.finished {
			if g.flights[key] == f {
				delete(g.flights, key)
			}
			cancelFlight = f.cancel
		}
		g.mu.Unlock()
		if cancelFlight != nil {
			cancelFlight()
		}
		return zero, ctx.Err()
	}
}

// NormalizeJSONParams canonicalizes a JSON payload for deterministic flight-key deduplication.
func NormalizeJSONParams(params json.RawMessage) (string, bool) {
	if len(params) == 0 || !json.Valid(params) {
		return "", false
	}
	dec := json.NewDecoder(bytes.NewReader(params))
	dec.UseNumber()
	var parsed any
	if err := dec.Decode(&parsed); err != nil {
		return "", false
	}
	canonical, err := json.Marshal(parsed)
	if err != nil {
		return "", false
	}
	return string(canonical), true
}
