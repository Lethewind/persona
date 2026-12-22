package codexgoal

import (
	"sync"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// sent is the last goal-sync direction recorded for one session generation.
type sent struct {
	generation string
	waiting    bool
	failed     bool
}

// DedupeBook keeps the in-memory per-session comparison that suppresses repeated goal syncs for
// the same wait generation. Like WakeFenceBook it is deliberately process-local: a manager restart
// does one authoritative node reconciliation. The zero book is ready to use.
type DedupeBook struct {
	mu       sync.Mutex
	sessions map[assistantwire.SessionRef]sent
}

// ShouldSend decides whether a sync for the direction/generation may be sent. A failed generation
// is not retried by unrelated task updates; a reconnect is not permission to retry the same
// unresolved state. A fresh direction records itself as pending until the result lands.
func (b *DedupeBook) ShouldSend(ref assistantwire.SessionRef, waiting bool, generation string, reconnect bool) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	last, ok := b.sessions[ref]
	if ok && last.failed && last.waiting == waiting && last.generation == generation {
		return false
	}
	if ok && !reconnect && last.generation == generation && last.waiting == waiting {
		return false
	}
	if b.sessions == nil {
		b.sessions = map[assistantwire.SessionRef]sent{}
	}
	b.sessions[ref] = sent{generation: generation, waiting: waiting}
	return true
}

// Record stores the outcome of a sync call.
func (b *DedupeBook) Record(ref assistantwire.SessionRef, generation string, waiting, failed bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.sessions == nil {
		b.sessions = map[assistantwire.SessionRef]sent{}
	}
	b.sessions[ref] = sent{generation: generation, waiting: waiting, failed: failed}
}

// MarkSucceeded records a confirmed resume as the non-waiting comparison after the node replied.
func (b *DedupeBook) MarkSucceeded(ref assistantwire.SessionRef, generation string) {
	b.Record(ref, generation, false, false)
}
