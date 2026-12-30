package codextakeover

import (
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Book keeps the plans users were shown before they confirm a takeover, each
// good for one attempt, and the sessions whose thread cannot be resumed. It
// owns both with its lock; the zero value is ready. P is what the node needs to
// check that nothing changed since.
type Book[P any] struct {
	mu     sync.Mutex
	plans  map[string]ticket[P]
	failed map[string]bool
}

type ticket[P any] struct {
	id      string
	expires time.Time
	plan    P
}

// Issue keeps plan under token for session id until expires. An older plan of
// the session, and every one that ran out by now, goes.
func (b *Book[P]) Issue(token, id string, plan P, now, expires time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.plans == nil {
		b.plans = map[string]ticket[P]{}
	}
	for t, old := range b.plans {
		if now.After(old.expires) || old.id == id {
			delete(b.plans, t)
		}
	}
	b.plans[token] = ticket[P]{id: id, expires: expires, plan: plan}
}

// Consume takes the plan of token: one confirmation authorizes one attempt,
// whatever comes of it. ok is false for an unknown or used token, one of
// another session and one that ran out.
func (b *Book[P]) Consume(token, id string, now time.Time) (plan P, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	t, ok := b.plans[token]
	delete(b.plans, token)
	if !ok || t.id != id || now.After(t.expires) {
		return plan, false
	}
	return t.plan, true
}

// Fail remembers that session id's thread cannot be resumed (EncryptedFailure).
func (b *Book[P]) Fail(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.failed == nil {
		b.failed = map[string]bool{}
	}
	b.failed[id] = true
}

// Failed reports whether session id's thread was found not to resume.
func (b *Book[P]) Failed(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.failed[id]
}

// Uncovered is the refusal key of a takeover the user's confirmation does not
// cover, "" when it may go on: a plan that only continues elsewhere, an app or
// a running terminal the user did not agree to stop.
func Uncovered(plan proto.CodexTakeover, confirm bool) string {
	switch {
	case !plan.CanResume && plan.Reason == "app_running":
		return "app_running"
	case !plan.CanResume:
		return "continue_only"
	case plan.AppOwned && !confirm:
		return "app_confirmation_required"
	case plan.Running && !confirm:
		return "confirmation_required"
	}
	return ""
}
