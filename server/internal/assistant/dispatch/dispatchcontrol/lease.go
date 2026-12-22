package dispatchcontrol

import (
	"context"
	"sync"
)

// Lease serializes one task's safe points. The zero lease owns no session.
// The durable operation ID is also passed to the existing continuation store
// so a lost reply cannot create a second handoff after a process restart.
type Lease struct {
	mu                           sync.Mutex
	owner, version, requirements string
	pending                      string
	used                         map[string]bool
}

func NewLease(owner, revision, requirements string) *Lease {
	return &Lease{owner: owner, version: revision, requirements: requirements, used: make(map[string]bool)}
}

func (l *Lease) Current(owner, revision, requirements string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.pending == "" && owner != "" && l.owner == owner && l.version == revision && l.requirements == requirements
}

// Advance invalidates a proposal when a new user requirement arrives. A
// previously submitted operation remains fenced until reconciliation.
func (l *Lease) Advance(revision, requirements string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.version, l.requirements = revision, requirements
}

// Execute fences before I/O. A failed/uncertain transfer deliberately does
// not restore write rights. Recovery requires an authoritative ownership read.
func (l *Lease) Execute(ctx context.Context, s Snapshot, b []byte, g Gate, run func(context.Context, Proposal, string) (string, error)) (Proposal, error) {
	return Apply(ctx, s, b, g, func(ctx context.Context, s Snapshot, p Proposal, g Gate, key string) error {
		l.mu.Lock()
		if run == nil || l.owner == "" || l.owner != g.Lease || l.version != s.Revision || l.requirements != s.Requirements || l.pending != "" || l.used[key] || ctx.Err() != nil {
			l.mu.Unlock()
			return ErrRejected
		}
		l.pending = key
		l.used[key] = true
		l.mu.Unlock()
		next, err := run(ctx, p, key)
		l.mu.Lock()
		defer l.mu.Unlock()
		if err != nil {
			return err
		}
		if next == "" || l.version != s.Revision || l.requirements != s.Requirements || p.Action == "handoff" && next == l.owner || p.Action != "handoff" && next != l.owner {
			return ErrRejected
		}
		l.owner = next
		l.pending = ""
		return nil
	})
}
