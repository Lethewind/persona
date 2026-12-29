package assistant

import (
	"context"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"slices"
	"time"
)

// Classify before taking the book lock. An urgent group can bypass
// batching, while exact floors and writes still in flight remain binding.
func (s *Service) gateDigestBatchesForPolicy(ctx context.Context, order []string, groups map[string][]superviseSignal, now time.Time, p supervisionDigestPolicy, cooldown time.Duration) []string {
	if !p.Enabled && p.Batch <= 0 && cooldown <= 0 {
		return order
	}
	var out []string
	b := &s.supervise
	for _, to := range order {
		list := groups[to]
		urgent := slices.ContainsFunc(list, superviseSignal.immediate)
		if p.Enabled {
			urgent, list = s.supervisionDigestMustWake(ctx, list)
		}
		b.mu.Lock()
		b.init()
		gap := cooldown
		if p.Enabled {
			gap = p.TodoInterval
		}
		list = supervisequeue.GateReceiver(to, list, b.pending, b.sent, b.batch, now, b.told[to], p.Batch, gap, p.Enabled, urgent,
			signalIdentity,
			func(g superviseSignal) (time.Time, time.Time, time.Time) {
				until := g.batchUntil
				if g.batchTo != to {
					until = time.Time{}
				}
				return g.At, until, b.todoTold[supervisionTodoToldKey(to, g.Todo)]
			},
			func(g superviseSignal) (bool, time.Time) {
				return g.batchTo == to && g.retrySave.IsZero() && !signalNotBeforePending(g, now), g.batchUntil
			},
			func(cur, g superviseSignal, recipient string, until time.Time) superviseSignal {
				if p.Enabled && g.digestUrgency != "" {
					cur.digestUrgency = g.digestUrgency
				}
				cur.batchTo, cur.batchUntil = recipient, until
				return cur
			}, mergeSignals)
		if len(list) > 0 {
			groups[to] = list
			out = append(out, to)
		} else {
			delete(groups, to)
		}
		b.mu.Unlock()
	}
	return out
}

func supervisionTodoToldKey(to, todo string) string { return to + "\x00" + todo }

func (s *Service) noteDigestRoutineTodos(to string, signals []superviseSignal, now time.Time, policy supervisionDigestPolicy) {
	if !policy.Enabled || policy.TodoInterval <= 0 {
		return
	}
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	b.todoTold = supervisequeue.MarkRoutine(b.todoTold, signals, now, func(g superviseSignal) string {
		if g.Todo == "" || g.digestAtOnce() {
			return ""
		}
		return supervisionTodoToldKey(to, g.Todo)
	})
}
