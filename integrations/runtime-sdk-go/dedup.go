package runtimesdk

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"
)

const (
	defaultSendDedupTTL  = 10 * time.Minute
	defaultSendDedupMax  = 500
	defaultEventDedupTTL = 5 * time.Minute
	defaultEventDedupMax = 1024
)

type sendDedupEntry struct {
	key          string
	at           time.Time
	done         chan struct{}
	res          SendResult
	err          error
	unknown      bool
	retryWaiters bool
	settled      bool
}

// sendDedup deduplicates inbound session.send / session.send_unseen calls by
// client_msg_id with the same semantics as integrations/runtime-sdk/lib/runtime.js:
// in-flight and completed results are shared within TTL; ordinary failures are
// evicted immediately so retries proceed; failures with data.delivered=="unknown"
// stay cached until superseded by session.send_unseen.
type sendDedup struct {
	mu      sync.Mutex
	ttl     time.Duration
	max     int
	now     func() time.Time
	entries map[string]*sendDedupEntry
	order   []string
}

func newSendDedup(ttl time.Duration, max int, now func() time.Time) *sendDedup {
	if ttl <= 0 {
		ttl = defaultSendDedupTTL
	}
	if max <= 0 {
		max = defaultSendDedupMax
	}
	if now == nil {
		now = time.Now
	}
	return &sendDedup{
		ttl:     ttl,
		max:     max,
		now:     now,
		entries: make(map[string]*sendDedupEntry),
	}
}

func (d *sendDedup) do(
	ctx context.Context,
	clientMsgID string,
	unseen bool,
	fn func(context.Context) (SendResult, error),
) (SendResult, error) {
	if clientMsgID == "" {
		return fn(ctx)
	}

	var entry *sendDedupEntry
	for {
		d.mu.Lock()
		if existing, ok := d.entries[clientMsgID]; ok {
			canSupersede := existing.settled && unseen && existing.unknown
			expired := existing.settled && d.now().Sub(existing.at) > d.ttl
			if canSupersede || expired {
				d.deleteLocked(clientMsgID)
			} else {
				done := existing.done
				d.mu.Unlock()
				select {
				case <-done:
					if existing.retryWaiters {
						if err := ctx.Err(); err != nil {
							return SendResult{}, err
						}
						continue
					}
					return existing.res, existing.err
				case <-ctx.Done():
					return SendResult{}, ctx.Err()
				}
			}
		}

		entry = &sendDedupEntry{
			key:  clientMsgID,
			at:   d.now(),
			done: make(chan struct{}),
		}
		d.entries[clientMsgID] = entry
		d.order = append(d.order, clientMsgID)
		d.trimLocked(clientMsgID)
		d.mu.Unlock()
		break
	}

	var (
		res     SendResult
		err     error
		settled bool
	)
	defer func() {
		if settled {
			return
		}
		d.mu.Lock()
		entry.err = errors.New("runtimesdk: send handler panicked")
		entry.retryWaiters = true
		entry.settled = true
		if d.entries[clientMsgID] == entry {
			d.deleteLocked(clientMsgID)
		}
		close(entry.done)
		d.mu.Unlock()
	}()

	res, err = fn(ctx)
	unknown := isDeliveredUnknown(err)
	leaderCanceled := err != nil && !unknown && ctx.Err() != nil && (errors.Is(err, ctx.Err()) || errors.Is(err, ErrCancelled))

	d.mu.Lock()
	entry.res = res
	entry.err = err
	entry.unknown = unknown
	entry.retryWaiters = leaderCanceled
	entry.settled = true
	settled = true
	if err != nil && !unknown && d.entries[clientMsgID] == entry {
		d.deleteLocked(clientMsgID)
	}
	d.trimLocked(clientMsgID)
	close(entry.done)
	d.mu.Unlock()

	return res, err
}

func (d *sendDedup) trimLocked(keep string) {
	if len(d.entries) <= d.max {
		return
	}
	for i := 0; i < len(d.order) && len(d.entries) > d.max; {
		k := d.order[i]
		e, ok := d.entries[k]
		if !ok {
			d.order = append(d.order[:i], d.order[i+1:]...)
			continue
		}
		if k == keep || !e.settled {
			i++
			continue
		}
		delete(d.entries, k)
		d.order = append(d.order[:i], d.order[i+1:]...)
	}
}

func (d *sendDedup) deleteLocked(key string) {
	delete(d.entries, key)
	for i, k := range d.order {
		if k == key {
			d.order = append(d.order[:i], d.order[i+1:]...)
			break
		}
	}
}

func isDeliveredUnknown(err error) bool {
	if err == nil {
		return false
	}
	var re *RPCError
	if !errors.As(err, &re) || len(re.Data) == 0 {
		return false
	}
	var data SendErrorData
	if json.Unmarshal(re.Data, &data) != nil {
		return false
	}
	return data.Delivered == "unknown"
}

type eventDedupEntry struct {
	key     string
	at      time.Time
	done    chan struct{}
	settled bool
}

// eventDedup provides bounded TTL-based single-flight deduplication for
// outbound runtime events.
type eventDedup struct {
	mu      sync.Mutex
	ttl     time.Duration
	max     int
	now     func() time.Time
	entries map[string]*eventDedupEntry
	order   []string
}

func newEventDedup(ttl time.Duration, max int, now func() time.Time) *eventDedup {
	if ttl <= 0 {
		ttl = defaultEventDedupTTL
	}
	if max <= 0 {
		max = defaultEventDedupMax
	}
	if now == nil {
		now = time.Now
	}
	return &eventDedup{
		ttl:     ttl,
		max:     max,
		now:     now,
		entries: make(map[string]*eventDedupEntry),
	}
}

// do runs send once for key within the TTL window, coalescing concurrent
// callers for the same key while an earlier send is in flight. If the in-flight
// send fails or panics, the entry is evicted so waiting callers can retry.
func (d *eventDedup) do(key string, send func() error) (bool, error) {
	if key == "" {
		if err := send(); err != nil {
			return false, err
		}
		return true, nil
	}

	var entry *eventDedupEntry
	for {
		d.mu.Lock()
		if existing, ok := d.entries[key]; ok {
			if !existing.settled {
				done := existing.done
				d.mu.Unlock()
				<-done
				continue
			}
			if d.now().Sub(existing.at) <= d.ttl {
				d.mu.Unlock()
				return false, nil
			}
			d.deleteLocked(key)
		}
		entry = &eventDedupEntry{
			key:  key,
			done: make(chan struct{}),
		}
		d.entries[key] = entry
		d.order = append(d.order, key)
		d.trimLocked(key)
		d.mu.Unlock()
		break
	}

	var settled bool
	defer func() {
		if settled {
			return
		}
		d.mu.Lock()
		entry.settled = true
		if d.entries[key] == entry {
			d.deleteLocked(key)
		}
		close(entry.done)
		d.mu.Unlock()
	}()

	err := send()

	d.mu.Lock()
	entry.settled = true
	settled = true
	if err != nil {
		if d.entries[key] == entry {
			d.deleteLocked(key)
		}
		close(entry.done)
		d.mu.Unlock()
		return false, err
	}
	entry.at = d.now()
	d.trimLocked(key)
	close(entry.done)
	d.mu.Unlock()
	return true, nil
}

// seen reports whether key was recorded within the TTL window.
func (d *eventDedup) seen(key string) bool {
	if key == "" {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	entry, ok := d.entries[key]
	if !ok || !entry.settled {
		return false
	}
	if d.now().Sub(entry.at) > d.ttl {
		// Remove the queue node too: a key reused after repeated TTL expiries
		// must not leave stale copies in order that grow without bound.
		d.deleteLocked(key)
		return false
	}
	return true
}

// deleteLocked removes the entry and its position in the FIFO order queue.
// Caller must hold d.mu.
func (d *eventDedup) deleteLocked(key string) {
	delete(d.entries, key)
	for i, k := range d.order {
		if k == key {
			d.order = append(d.order[:i], d.order[i+1:]...)
			return
		}
	}
}

func (d *eventDedup) trimLocked(keep string) {
	if len(d.entries) <= d.max {
		return
	}
	for i := 0; i < len(d.order) && len(d.entries) > d.max; {
		k := d.order[i]
		e, ok := d.entries[k]
		if !ok {
			d.order = append(d.order[:i], d.order[i+1:]...)
			continue
		}
		if k == keep || !e.settled {
			i++
			continue
		}
		delete(d.entries, k)
		d.order = append(d.order[:i], d.order[i+1:]...)
	}
}

// mark records key at the current time, evicting the oldest settled entry when full.
func (d *eventDedup) mark(key string) {
	if key == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.now()
	if existing, exists := d.entries[key]; exists && existing.settled {
		existing.at = now
		return
	} else if !exists {
		d.order = append(d.order, key)
	}
	d.entries[key] = &eventDedupEntry{
		key:     key,
		at:      now,
		settled: true,
	}
	d.trimLocked(key)
}

func (d *eventDedup) reset() {
	d.mu.Lock()
	defer d.mu.Unlock()
	clear(d.entries)
	d.order = nil
}
