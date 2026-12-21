package devices

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/usageattrib"
)

// usageAdviceLimit bounds the routing rows read for one detail view. The query
// is todo_id-indexed and already newest-first; the cap keeps the pairing cheap.
const usageAdviceLimit = 20

// usageAdvicePairSkew bounds a non-exact "nearby" active pairing. System
// trials copy the active row's timestamp exactly, so exact-instant is the
// normal path; the nearest fallback only absorbs legacy/clock skew and must
// not reach a different dispatch minutes or hours apart.
const usageAdvicePairSkew = 15 * time.Minute

// loadDispatchAdvice reads one todo's real model_routing rows (detail path
// only, single indexed query) and pairs inactive shadow/trial candidates with
// the active dispatch that actually ran. It never invents a suggestion: a
// shadow row without a findable active counterpart is still returned as a
// suggestion, but ActualModel/Matched stay absent. Any read failure degrades to
// an empty advice slice so the rest of the detail answer stays available.
func (d *Devices) loadDispatchAdvice(ctx context.Context, st usageTaskStore, todoID string) []devicewire.UsageDispatchAdvice {
	if todoID == "" {
		return nil
	}
	rows, err := st.ModelRoutingsForTodo(ctx, todoID, usageAdviceLimit)
	if err != nil {
		if d.logf != nil {
			d.logf("[usage] task advice routing read for %s failed: %v", todoID, err)
		}
		return nil
	}
	return buildDispatchAdvice(rows)
}

// buildDispatchAdvice is the pure pairing/projection over routing rows. Rows
// are expected newest-first as the DB query returns them. The only mode this
// source can prove today is "shadow" for inactive candidates; the "live" and
// "active" vocabulary values are reserved for routing rows that carry a proven
// policy mode / execution role, and are never inferred from a boolean alone.
func buildDispatchAdvice(rows []db.ModelRoutingRow) []devicewire.UsageDispatchAdvice {
	var actives, shadows []db.ModelRoutingRow
	for _, r := range rows {
		if r.Active {
			actives = append(actives, r)
		} else {
			shadows = append(shadows, r)
		}
	}
	if len(shadows) == 0 {
		// An executed-only history has no shadow recommendation to show; do
		// not manufacture advice from ordinary active dispatches.
		return nil
	}
	out := make([]devicewire.UsageDispatchAdvice, 0, len(shadows))
	for _, sh := range shadows {
		adv := devicewire.UsageDispatchAdvice{
			At:             usageattrib.RFC3339(sh.At),
			Mode:           "shadow",
			Tier:           sh.Tier,
			SuggestedModel: sh.Model,
			Reason:         safeEventSummary(sh.Reason),
		}
		if active, exact := matchActiveRouting(sh, actives); active != nil {
			adv.ActualModel = active.Model
			// Matched is defined only for a same-instant pairing (the trial
			// write copies the active row's timestamp). A nearby-only match is
			// a correlation hint, not a same-moment equality claim.
			if exact && sh.Model != "" && active.Model != "" {
				matched := sh.Model == active.Model
				adv.Matched = &matched
			}
		}
		out = append(out, adv)
	}
	return out
}

// matchActiveRouting finds the executed dispatch paired with one shadow
// candidate. Level 1 is an exact same-instant row (the profile-trial writer
// stamps trials with the active row's At). Level 2 is the nearest active row
// sharing the dispatch correlation identity (session, or plan+task index);
// when the shadow row carries no identity it falls back to the nearest active
// row of the same todo (the query already scopes todo_id). The boolean reports
// whether the match was the exact-instant kind.
func matchActiveRouting(sh db.ModelRoutingRow, actives []db.ModelRoutingRow) (*db.ModelRoutingRow, bool) {
	for i := range actives {
		if actives[i].At.Equal(sh.At) {
			return &actives[i], true
		}
	}
	var best *db.ModelRoutingRow
	var bestDelta time.Duration
	for i := range actives {
		a := &actives[i]
		if !routingCorrelates(sh, *a) {
			continue
		}
		delta := a.At.Sub(sh.At)
		if delta < 0 {
			delta = -delta
		}
		if delta > usageAdvicePairSkew {
			continue
		}
		if best == nil || delta < bestDelta {
			best, bestDelta = a, delta
		}
	}
	return best, false
}

// routingCorrelates reports whether an active row can be the same dispatch
// moment as a shadow row using durable identity columns. When the shadow row
// has a session id the session must match; otherwise a non-empty plan+task
// index must match. Rows without any identity are accepted by the caller's
// todo-scoped nearest fallback.
func routingCorrelates(sh, a db.ModelRoutingRow) bool {
	if sh.SessionID != "" || a.SessionID != "" {
		return sh.SessionID != "" && sh.SessionID == a.SessionID
	}
	if sh.PlanID != "" || a.PlanID != "" {
		return sh.PlanID != "" && sh.PlanID == a.PlanID && sh.TaskIndex == a.TaskIndex
	}
	return true
}
