package channelpace

import (
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// BindingKey identifies one per-topic delivery queue: the channel, its thread
// topic and the binding generation that owns the queue.
type BindingKey struct {
	channel    string
	topic      assistantwire.ChannelTopicID
	generation uint64
}

// NewBindingKey builds a queue key.
func NewBindingKey(channel string, topic assistantwire.ChannelTopicID, generation uint64) BindingKey {
	return BindingKey{channel: channel, topic: topic, generation: generation}
}

// Channel is the channel id.
func (k BindingKey) Channel() string { return k.channel }

// Topic is the thread/topic id.
func (k BindingKey) Topic() assistantwire.ChannelTopicID { return k.topic }

// Generation is the binding generation the key was reserved under.
func (k BindingKey) Generation() uint64 { return k.generation }

// Reservation is one position in a topic's FIFO chain. Prev is the tail channel
// the reservation waits on before delivering; Done is closed when the
// reservation releases, waking the next waiter.
type Reservation struct {
	key  BindingKey
	prev chan struct{}
	done chan struct{}
}

// Key is the queue key the reservation joined.
func (r Reservation) Key() BindingKey { return r.key }

// Prev is the predecessor's completion signal, or nil for the head.
func (r Reservation) Prev() <-chan struct{} { return r.prev }

// Done is this reservation's completion signal.
func (r Reservation) Done() <-chan struct{} { return r.done }

// BindingQueue owns in-memory per-topic queue tails and per-channel binding
// generations. Callers serialize access with the channels book lock. The zero
// value is ready for use.
type BindingQueue struct {
	generations map[string]uint64
	pending     map[BindingKey]chan struct{}
}

// Generation reports the current binding generation for a channel.
func (q *BindingQueue) Generation(id string) uint64 { return q.generations[id] }

// Invalidate bumps a channel's generation so reservations taken under the old
// generation stop being current.
func (q *BindingQueue) Invalidate(id string) {
	if q.generations == nil {
		q.generations = make(map[string]uint64)
	}
	q.generations[id]++
}

// Queued reports whether key currently has a delivery ahead of a new reservation.
func (q *BindingQueue) Queued(key BindingKey) bool { return q.pending[key] != nil }

// Tail returns the current last reservation's completion signal for key, or nil
// when no reservation is queued. Callers hold the same book lock as Reserve and Release.
func (q *BindingQueue) Tail(key BindingKey) <-chan struct{} { return q.pending[key] }

// PendingCount reports how many queue keys currently hold a reservation.
func (q *BindingQueue) PendingCount() int { return len(q.pending) }

// Reserve joins key's FIFO chain, linking the new reservation behind the
// current tail.
func (q *BindingQueue) Reserve(key BindingKey) Reservation {
	if q.pending == nil {
		q.pending = make(map[BindingKey]chan struct{})
	}
	r := Reservation{key: key, prev: q.pending[key], done: make(chan struct{})}
	q.pending[key] = r.done
	return r
}

// Rollback removes a reservation that never committed, restoring the prior
// tail. Runs under the book lock before a later reservation can join.
func (q *BindingQueue) Rollback(r Reservation) {
	if r.prev == nil {
		delete(q.pending, r.key)
	} else {
		q.pending[r.key] = r.prev
	}
}

// Release completes a reservation: detach it only when it is still the tail,
// then close Done so the next waiter proceeds.
func (q *BindingQueue) Release(r Reservation) {
	if q.pending[r.key] == r.done {
		delete(q.pending, r.key)
	}
	close(r.done)
}
