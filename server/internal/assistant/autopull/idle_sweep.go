package autopull

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Loop serializes both sweeps. The extra checks never trigger replenishment.
func (b *Book) Loop(ctx context.Context, tick func(context.Context, bool)) {
	regular := time.NewTicker(b.Interval())
	defer regular.Stop()
	idle := time.NewTicker(IdleCheckInterval)
	defer idle.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-regular.C:
			tick(ctx, false)
		case <-idle.C:
			tick(ctx, true)
		}
	}
}

type UsageLedger interface {
	UsageSpans(context.Context, []time.Time, db.UsageBy) ([]db.UsageSpan, error)
}

// IdleSweep belongs to one BeginTick/EndTick interval. Keep only the highest
// priority reachable target, so the budget is one even on a large fleet.
type IdleSweep struct {
	book   *Book
	status assistantwire.SelfCheckIdleCapacity
	best   TodoPreview
	send   func() (delivered, suppressed bool)
	logf   func(string, ...any)
}

func (b *Book) BeginIdle(ctx context.Context, now time.Time, ledger UsageLedger, accounts func(context.Context) []proto.UsageAccount, logf func(string, ...any)) *IdleSweep {
	r := &IdleSweep{book: b, logf: logf}
	r.status.EvaluatedAt = now
	var requests, tokens int64
	ok := false
	if ledger != nil {
		spans, err := ledger.UsageSpans(ctx, []time.Time{now.Add(-IdleUsageWindow), now}, db.UsageSum)
		ok = err == nil
		for _, sp := range spans {
			requests += int64(sp.Requests)
			tokens += sp.Input + sp.CacheWrite + sp.CacheRead + sp.Output
		}
	}
	_, r.status.Reason = b.ObserveIdleUsage(now, accounts(ctx), ok, requests, tokens)
	return r
}

func (r *IdleSweep) NearZero() bool { return r.status.Reason == "near_zero" }

func (r *IdleSweep) Fleet(reachable map[string]assistantwire.Device, sessions map[string]map[string]proto.Session, ok, free map[string]bool) bool {
	r.status.FreeMachines = len(free)
	for id := range reachable {
		if !ok[id] {
			r.status.Reason = "sessions_unknown"
			return false
		}
	}
	for _, list := range sessions {
		for _, s := range list {
			if SessionInFlight(s) {
				r.status.Reason = "session_in_flight"
				return false
			}
		}
	}
	if len(free) == 0 {
		r.status.Reason = "no_compute_slot"
		return false
	}
	return true
}

func (r *IdleSweep) Count(candidates, ready int) {
	if r != nil {
		r.status.Candidates += candidates
		r.status.Ready += ready
	}
}

func (r *IdleSweep) Message(to string, tasks []TodoPreview) (string, string) {
	keys := make([]string, len(tasks))
	for i, t := range tasks {
		keys[i] = t.id + "@" + t.generation
	}
	return FormatIdleWakeText(tasks, r.status.FreeMachines), IdleOnceID(to, keys, r.status.EvaluatedAt)
}

func (r *IdleSweep) Offer(first TodoPreview, send func() (bool, bool)) {
	b := r.best
	if r.send == nil || autonomy.CompareBacklogPriority(true, first.ownerRequested, false, first.priority, first.created, first.id, b.ownerRequested, false, b.priority, b.created, b.id) < 0 {
		r.best, r.send = first, send
	}
}

func (r *IdleSweep) SweepIdleCapacity(ctx context.Context) int {
	now := r.status.EvaluatedAt
	if ctx.Err() != nil {
		r.status.Reason = "cancelled"
		return 0
	}
	if r.send == nil {
		r.status.Reason = "no_ready_task"
		if r.status.Ready > 0 {
			r.status.Reason = "no_recipient"
		}
		return 0
	}
	fire, why := r.book.IdleGate(now, r.status.Ready, r.status.FreeMachines > 0, r.NearZero())
	r.status.Reason = why
	if !fire {
		return 0
	}
	delivered, suppressed := r.send()
	switch {
	case suppressed:
		r.status.Reason = "relay_suppressed"
	case !delivered:
		r.status.Reason = "relay_failed"
	default:
		r.book.RecordIdleWake(now)
		return 1
	}
	return 0
}

func (b *Book) RecordIdleWake(now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.idle.LastWakeAt, b.idle.LastTargets = now, 1
	b.idleFirstEligible = time.Time{}
}

func (r *IdleSweep) Finish() {
	b := r.book
	s := r.status
	if s.Reason == "near_zero" {
		s.Reason = "inventory_unavailable"
	}
	b.mu.Lock()
	if r.send == nil {
		b.idleFirstEligible = time.Time{}
	}
	s.LastWakeAt, s.LastTargets = b.idle.LastWakeAt, b.idle.LastTargets
	b.idle = s
	b.mu.Unlock()
	r.logf("idle_capacity: reason=%s candidates=%d ready=%d free_machines=%d", s.Reason, s.Candidates, s.Ready, s.FreeMachines)
}

// Relay keeps quiet marks for uncertain deliveries until reconciliation.
// A suppression always ends the sweep without committing either cooldown.
func (r *IdleSweep) Relay(machine, id string, quiet bool, send func() (delivered, suppressed, inDoubt bool)) (bool, bool) {
	return r.book.Relay(machine, id, quiet, r.status.EvaluatedAt, send)
}

// Relay shares the delivery and quiet-turn contract across the two wake reasons.
func (b *Book) Relay(machine, id string, quiet bool, now time.Time, send func() (delivered, suppressed, inDoubt bool)) (bool, bool) {
	if quiet {
		b.MarkQuietTurn(machine, id, now)
	}
	delivered, suppressed, inDoubt := send()
	delivered = delivered && !inDoubt && !suppressed
	if quiet && (suppressed || !delivered && !inDoubt) {
		b.ClearQuietTurn(machine, id)
	}
	if delivered && !suppressed {
		b.RecordWake(id, now)
	}
	return delivered, suppressed
}
