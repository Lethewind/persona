package relay

import (
	"context"
	"maps"
	"slices"
	"sync"
)

// Outbox is what one feature still has to say, R by the feature's own keys, with every queue its messages wait in. An
// entry leaves the record in the save that puts it into a queue, and comes back in the save that takes it out, so a stop
// at any point may say it twice and never loses it.
//
// The feature decides which entries still hold, how two become one and what may be taken back. An operation never lets it
// change a message that is being sent, or one that may have arrived.
type Outbox[M, R any] struct {
	mu     sync.Locker
	queues Queues[M]
	record Record[R]
}

// NewOutbox is the outbox of the feature that keeps record, in the state mu locks.
func NewOutbox[M, R any](mu sync.Locker, queues Queues[M], record Record[R]) Outbox[M, R] {
	return Outbox[M, R]{mu: mu, queues: queues, record: record}
}

// Record lends the feature's saved record to an operation that needs it directly (EnqueueNoted).
func (o Outbox[M, R]) Record() Record[R] { return o.record }

// Queues is every receiver's queue in the saved relay state. A receiver with nothing waiting has none.
type Queues[M any] interface {
	// Load reads the state unless it is in memory, and reports whether it is now.
	Load(ctx context.Context) bool
	All() map[string][]M
	SetAll(queues map[string][]M)
	// Sending reports whether the first message of to's queue is being sent; Held also whether the queue is being moved
	// to another receiver.
	Sending(to string) bool
	Held(to string) bool
	// Unsure reports whether nobody knows if msg arrived, or it stays only until that is known. Tried also counts a
	// message whose send began and has no such mark yet.
	Unsure(msg M) bool
	Tried(msg M) bool
	Save() error
	// SaveWithin is Save for a caller that may give up: then nothing is written.
	SaveWithin(ctx context.Context) error
	// SaveSoon saves the state, and tries again later when that fails.
	SaveSoon()
	// Left hears that messages left to's queue unsent: what is remembered of their tries goes, and of to's when it is empty.
	Left(to string, gone ...M)
}

// locked runs do under the lock once the state is in memory.
func (o Outbox[M, R]) locked(ctx context.Context, do func() error) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.queues.Load(ctx) {
		return ErrUnreadable
	}
	return do()
}

// install has queues and entries in memory.
func (o Outbox[M, R]) install(queues map[string][]M, entries map[string]R) {
	if len(entries) == 0 {
		entries = nil
	}
	o.queues.SetAll(queues)
	o.record.SetEntries(entries)
}

// exchange has queues and entries saved together by save. When that fails both are as before.
func (o Outbox[M, R]) exchange(queues map[string][]M, entries map[string]R, save func() error) error {
	queuesBefore, entriesBefore := o.queues.All(), o.record.Entries()
	o.install(queues, entries)
	err := save()
	if err != nil {
		o.queues.SetAll(queuesBefore)
		o.record.SetEntries(entriesBefore)
	}
	return err
}

// entries is a copy of the record to change.
func (o Outbox[M, R]) entries() map[string]R {
	if entries := maps.Clone(o.record.Entries()); entries != nil {
		return entries
	}
	return map[string]R{}
}

// Read shows look the queues and the entries, and reports whether they could be read. look changes and keeps nothing.
func (o Outbox[M, R]) Read(ctx context.Context, look func(queues map[string][]M, entries map[string]R)) bool {
	return o.locked(ctx, func() error { look(o.queues.All(), o.record.Entries()); return nil }) == nil
}

// Register saves what change makes of the entries, which reports whether it changed any. When the save fails they are as
// before: what was to be registered is not, and what was to be taken off is still there and may be said again.
func (o Outbox[M, R]) Register(ctx context.Context, change func(entries map[string]R) bool) error {
	return o.locked(ctx, func() error { return o.register(change, o.queues.Save) })
}

// Commit publishes the winning rows while the relay lock still protects
// the revision. A failed save keeps both in-memory books retryable.
func (o Outbox[M, R]) Commit(ctx context.Context, change func(map[string]R), publish func(map[string]R)) error {
	return o.locked(ctx, func() error {
		entries := o.entries()
		change(entries)
		if err := o.exchange(o.queues.All(), entries, o.queues.Save); err != nil {
			return err
		}
		if publish != nil {
			publish(o.record.Entries())
		}
		return nil
	})
}

// Settlement queries can always retry from the saved ledger. Avoid
// spending the writer lease waiting for an unrelated queue save.
func (o Outbox[M, R]) within(ctx context.Context, apply func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if mu, ok := o.mu.(interface{ TryLock() bool }); ok {
		if !mu.TryLock() {
			return ErrUnreadable
		}
		defer o.mu.Unlock()
		if !o.queues.Load(ctx) {
			return ErrUnreadable
		}
		return apply()
	}
	return o.locked(ctx, apply)
}

func (o Outbox[M, R]) ReadWithin(ctx context.Context, look func(map[string][]M, map[string]R)) bool {
	return o.within(ctx, func() error {
		look(o.queues.All(), o.record.Entries())
		return nil
	}) == nil
}

// RegisterWithin keeps both the write and its rollback inside the caller's lease.
func (o Outbox[M, R]) RegisterWithin(ctx context.Context, change func(map[string]R) bool) error {
	return o.within(ctx, func() error {
		return o.register(change, func() error {
			if err := ctx.Err(); err != nil {
				return err
			}
			return o.queues.SaveWithin(ctx)
		})
	})
}

func (o Outbox[M, R]) register(change func(map[string]R) bool, save func() error) error {
	entries := o.entries()
	if !change(entries) {
		return nil
	}
	return o.exchange(o.queues.All(), entries, save)
}

// Settle is Register for what need not be said any more, or was said: the change holds in this process also when the save
// fails, and is saved later.
func (o Outbox[M, R]) Settle(ctx context.Context, change func(entries map[string]R) bool) {
	o.Restore(ctx, func(_ map[string][]M, entries map[string]R) bool { return change(entries) })
}

// Restore puts the entries in order after a restart: settle takes off those a queue already holds, and reports whether it
// changed any. It returns false when the state cannot be read. The change holds as with Settle.
func (o Outbox[M, R]) Restore(ctx context.Context, settle func(queues map[string][]M, entries map[string]R) bool) bool {
	return o.locked(ctx, func() error {
		entries := o.entries()
		changed := settle(o.queues.All(), entries)
		o.install(o.queues.All(), entries)
		if changed {
			o.queues.SaveSoon()
		}
		return nil
	}) == nil
}

// Taking is what a feature takes out of the queues.
type Taking[M, R any] interface {
	// Take is what stays of msg, which waits for to and has not been sent; false: it leaves the queue.
	Take(to string, msg M) (left M, stays bool)
	// Enter changes the entries once the queues were gone through, and reports whether it did.
	Enter(entries map[string]R) bool
}

// Withdrawal is a Taking that also reaches the messages which stay whatever it decides.
type Withdrawal[M, R any] interface {
	Taking[M, R]
	// Strike marks msg, which is being sent or may have arrived, so that it is not sent again, with what is still to be
	// said if it did not arrive; false: it stays as it is.
	Strike(to string, msg M) (struck M, changed bool)
}

// sweep goes through the queue of each receiver in to with w, and returns the queues with what stays, the receivers left
// with none, and whether anything changed. fixed messages stay, and strike marks them.
func (o Outbox[M, R]) sweep(to []string, w Taking[M, R], fixed func(to string, at int, msg M) bool, strike func(to string, msg M) (M, bool)) (queues map[string][]M, emptied []string, changed bool) {
	queues = maps.Clone(o.queues.All())
	for _, id := range to {
		var stay []M
		for i, msg := range queues[id] {
			if fixed(id, i, msg) {
				struck, marked := strike(id, msg)
				stay, changed = append(stay, struck), changed || marked
			} else if left, stays := w.Take(id, msg); stays {
				stay = append(stay, left)
			} else {
				changed = true
			}
		}
		if len(stay) == 0 {
			emptied = append(emptied, id)
		}
		Put(&queues, id, stay)
	}
	return queues, emptied, changed
}

// withdraw is sweep for messages and entries that are taken back: it installs what is left without saving it.
func (o Outbox[M, R]) withdraw(to []string, w Withdrawal[M, R]) (changed bool) {
	queues, _, changed := o.sweep(to, w, func(to string, at int, msg M) bool {
		return at == 0 && o.queues.Sending(to) || o.queues.Unsure(msg)
	}, w.Strike)
	entries := o.entries()
	changed = w.Enter(entries) || changed
	o.install(queues, entries)
	return changed
}

// Withdraw takes back what w says from to's queue, and changes the entries with it, in one save. What is taken back stays
// so in this process when the save fails, and is saved later.
func (o Outbox[M, R]) Withdraw(ctx context.Context, to string, w Withdrawal[M, R]) {
	_ = o.locked(ctx, func() error {
		if o.withdraw([]string{to}, w) {
			o.queues.SaveSoon()
		}
		return nil
	})
}

// WithdrawAll is Withdraw from every queue, for a caller that comes back until it is saved: owed, which the lock guards,
// says that an earlier one is not.
func (o Outbox[M, R]) WithdrawAll(ctx context.Context, w Withdrawal[M, R], owed *bool, revoke ...func() bool) {
	_ = o.locked(ctx, func() error {
		changed := o.withdraw(slices.Collect(maps.Keys(o.queues.All())), w)
		for _, retire := range revoke {
			changed = retire() || changed
		}
		if changed || *owed {
			*owed = o.queues.Save() != nil
		}
		return nil
	})
}

// Reassign takes what w says out of every queue, and puts it back among the entries for whom it is meant now, in one
// save. A message that was tried stays as it is. It returns the entries as saved; when the save fails nothing changed.
func (o Outbox[M, R]) Reassign(ctx context.Context, w Taking[M, R]) (saved map[string]R, err error) {
	err = o.locked(ctx, func() error {
		queues, emptied, _ := o.sweep(slices.Collect(maps.Keys(o.queues.All())), w, func(_ string, _ int, msg M) bool { return o.queues.Tried(msg) },
			func(_ string, msg M) (M, bool) { return msg, false })
		entries := o.entries()
		w.Enter(entries)
		if err := o.exchange(queues, entries, func() error { return o.queues.SaveWithin(ctx) }); err != nil {
			return err
		}
		for _, to := range emptied {
			o.queues.Left(to)
		}
		saved = maps.Clone(o.record.Entries())
		return nil
	})
	return saved, err
}

// WithRecord stages an additional record in the same save as an outbox
// change. The stage sees the final revision, including filtered moves.
// On failure exchange restores the original queue and primary record.
func WithRecord[M, R, T any](o Outbox[M, R], record Record[T], stage func(map[string]T)) Outbox[M, R] {
	o.queues = notedQueues[M, T]{queueOps: o.queues, record: record, stage: stage}
	return o
}

type queueOps[M any] = Queues[M]

type notedQueues[M, T any] struct {
	queueOps[M]
	record Record[T]
	stage  func(map[string]T)
}

func (q notedQueues[M, T]) saveWithRecord(save func() error) error {
	before := q.record.Entries()
	next := maps.Clone(before)
	if next == nil {
		next = map[string]T{}
	}
	q.stage(next)
	q.record.SetEntries(next)
	err := save()
	if err != nil {
		q.record.SetEntries(before)
	}
	return err
}

func (q notedQueues[M, T]) Save() error {
	return q.saveWithRecord(q.queueOps.Save)
}

func (q notedQueues[M, T]) SaveWithin(ctx context.Context) error {
	return q.saveWithRecord(func() error { return q.queueOps.SaveWithin(ctx) })
}
