// SearchBook owns the single active sessions.search cancellation slot.
//
//persona:layer library
package transcriptindex

import (
	"sync"
)

// SearchBook is the node-local single-flight search registry. Its zero value is ready to use.
type SearchBook[S comparable] struct {
	mu     sync.Mutex
	active S
}

// Begin installs slot as active and returns the previous slot.
func (b *SearchBook[S]) Begin(slot S) S {
	b.mu.Lock()
	defer b.mu.Unlock()
	previous := b.active
	b.active = slot
	return previous
}

// End removes slot only while it is still active.
func (b *SearchBook[S]) End(slot S) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.active == slot {
		var zero S
		b.active = zero
	}
}

// Active returns the active search slot.
func (b *SearchBook[S]) Active() S {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.active
}
