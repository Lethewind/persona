package devices

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/db"
)

// reviewSummariesFor decodes the durable supervision ledger reviews for one
// todo. The ledger is the only place the reviewer's reason/note text is
// persisted; work events carry verdict/round/model but not the why-text.
func (b taskFactsBundle) reviewSummariesFor(todoID string) []taskReviewLite {
	s, ok := b.supervision[todoID]
	if !ok || len(s.Reviews) == 0 {
		return nil
	}
	var reviews []taskReviewLite
	_ = json.Unmarshal(s.Reviews, &reviews)
	return reviews
}

// eventSummaryFor resolves the safe ≤160-rune why-summary for one wire event.
// It returns "" when no unique, provable ledger review carries text, so callers
// never emit a placeholder or duplicate a ledger row.
func eventSummaryFor(wireKind string, e db.WorkEvent, reviews []taskReviewLite) string {
	switch wireKind {
	case "acceptance", "quality_rework", "decision":
		rv := matchReviewEvent(e, reviews)
		if rv == nil {
			return ""
		}
		return reviewSummaryFor(*rv)
	case "upgrade":
		// The escalation event's own reason is the fixed ladder source marker
		// ("rework_escalation"), not the reviewer's why-text. Anchor the
		// triggering rework review instead; fall back to a genuinely textual
		// event reason only when it is not the machine marker.
		if rv := matchUpgradeTrigger(e, reviews); rv != nil {
			if s := reviewSummaryFor(*rv); s != "" {
				return s
			}
		}
		if r, _ := e.Detail["reason"].(string); isMeaningfulEventReason(r) {
			return safeEventSummary(r)
		}
		return ""
	default:
		return ""
	}
}

// matchReviewEvent pairs a task_reviewed-derived event with its ledger review.
// The ledger append and the event emission happen back-to-back for the same
// review, so the closest same-verdict review inside eventSummarySkew is the
// match; a tie or a round contradiction makes the pairing ambiguous and the
// caller omits the summary rather than guessing.
func matchReviewEvent(e db.WorkEvent, reviews []taskReviewLite) *taskReviewLite {
	wantVerdict, _ := e.Detail["verdict"].(string)
	eventRound := detailInt(e.Detail, "round")
	var best *taskReviewLite
	bestDelta := eventSummarySkew + 1
	ambiguous := false
	for i := range reviews {
		rv := &reviews[i]
		if rv.At.IsZero() {
			continue
		}
		if wantVerdict != "" && rv.Verdict != wantVerdict {
			continue
		}
		// When both sides carry a positive round they must agree. Accepted
		// ledger rows leave Round at zero while the event carries the current
		// total, so a zero ledger round is not a contradiction.
		if eventRound > 0 && rv.Round > 0 && rv.Round != eventRound {
			continue
		}
		delta := e.At.Sub(rv.At)
		if delta < 0 {
			delta = -delta
		}
		if delta > eventSummarySkew {
			continue
		}
		if best == nil || delta < bestDelta {
			best, bestDelta, ambiguous = rv, delta, false
		} else if delta == bestDelta {
			ambiguous = true
		}
	}
	if ambiguous {
		return nil
	}
	return best
}

// matchUpgradeTrigger finds the rework review that triggered an escalation:
// the latest rework review at or before the event inside eventSummarySkew
// (the ladder continuation starts after the review but stays within the same
// handling window; an older review belongs to a prior cycle and must not be
// quoted), whose ledger round is not contradicted by the ladder round bound
// (the same falsifiable bound the hand-off counter uses).
func matchUpgradeTrigger(e db.WorkEvent, reviews []taskReviewLite) *taskReviewLite {
	ladderRound := detailInt(e.Detail, "round")
	var trigger *taskReviewLite
	for i := range reviews {
		rv := &reviews[i]
		if rv.Verdict != "rework" || rv.At.IsZero() || rv.At.After(e.At) {
			continue
		}
		if delta := e.At.Sub(rv.At); delta > eventSummarySkew {
			continue
		}
		if ladderRound > 0 && rv.Round > 0 && ladderRound > rv.Round {
			continue
		}
		if trigger == nil || rv.At.After(trigger.At) {
			trigger = rv
		}
	}
	return trigger
}

// isMeaningfulEventReason rejects the fixed machine reason the escalation
// writer stamps and other short source codes; a real prose reason passes.
func isMeaningfulEventReason(r string) bool {
	s := safeEventSummary(r)
	if s == "" {
		return false
	}
	switch s {
	case "rework_escalation", "rework", "escalation", "next", "retry", "stay":
		return false
	}
	return len([]rune(s)) >= 8
}
