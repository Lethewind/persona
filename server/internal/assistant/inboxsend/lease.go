package inboxsend

import "sync"

// Lease is the per-item send coordination record owned by the Inbox. One Lease
// serializes every reply to the same item (phone and watch can press send at once; a
// timed-out request is retried), and remembers the last send so a repeat is not sent
// twice. The root keeps the registry (the book's sync.Map) and the IO/policy
// orchestration; this type owns the mutex and the in-memory send ledger state.
//
// Fields are unexported: the package exposes typed operations, so the new library
// adds no exported-field record to the domain ratchet.
type Lease struct {
	mu         sync.Mutex
	beforeLock func()

	clientID string
	// keptOpen: the last reply went out but the item stayed open, for what came in
	// while the reply was out.
	keptOpen bool
	// unsaved: the last reply filed the item but its row could not be written; a
	// repeat writes it again (#4627).
	unsaved bool
	// receipt names the last send bound to a suggestion version (Remember).
	receipt string
}

// NewLease builds a lease. beforeLock is an optional test synchronization point
// invoked by Acquire before waiting on the mutex; production passes nil.
func NewLease(beforeLock func()) *Lease {
	return &Lease{beforeLock: beforeLock}
}

// SetBeforeLock installs the optional test hook after construction (white-box
// tests that obtain the zero lease from the registry).
func (l *Lease) SetBeforeLock(hook func()) { l.beforeLock = hook }

// Acquire runs the optional hook and takes the per-item send mutex: the prepare phase
// of a send. The caller must Release when coordination ends.
func (l *Lease) Acquire() {
	if l.beforeLock != nil {
		l.beforeLock()
	}
	l.Lock()
}

// Lock takes the mutex without running the hook. White-box tests use it to pre-hold
// the lease and force a concurrent sender to wait.
func (l *Lease) Lock() { l.mu.Lock() }

// Unlock releases the mutex.
func (l *Lease) Unlock() { l.mu.Unlock() }

// Release is the completion half of Acquire (commit/cancel): it releases the mutex.
func (l *Lease) Release() { l.mu.Unlock() }

// ClientID is the id of the last recorded send.
func (l *Lease) ClientID() string { return l.clientID }

// SetClientID records the send id that went out.
func (l *Lease) SetClientID(id string) { l.clientID = id }

// KeptOpen reports whether the last send left the item open.
func (l *Lease) KeptOpen() bool { return l.keptOpen }

// SetKeptOpen records whether the last send kept the item open.
func (l *Lease) SetKeptOpen(kept bool) { l.keptOpen = kept }

// Unsaved reports whether the filed reply's row failed to persist.
func (l *Lease) Unsaved() bool { return l.unsaved }

// SetUnsaved records the persistence outcome of the filed reply.
func (l *Lease) SetUnsaved(unsaved bool) { l.unsaved = unsaved }

// Repeated applies the pure repeat predicate to this lease and the live item state.
func (l *Lease) Repeated(requestClientID string, itemReplied, itemOpen bool) bool {
	return IsRepeat(NewRepeatState(l.clientID, requestClientID,
		itemReplied, l.keptOpen, itemOpen))
}

// Remember keeps the name of a send that went out; Remembers reports whether it is the last one kept.
func (l *Lease) Remember(receipt string) { l.receipt = receipt }

// Remembers reports whether receipt is the last send Remember kept.
func (l *Lease) Remembers(receipt string) bool { return l.receipt == receipt }
