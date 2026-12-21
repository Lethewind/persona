package assistant

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/radar"
	"github.com/nwverse/persona/server/internal/db"
)

// defaultStaleTodoAfter is the first supervisor-review threshold for an open to-do with no Agent, structured wait,
// owner decision, future reminder or other known next check.
const defaultStaleTodoAfter = 24 * time.Hour

// Later levels are the owner-facing morning/evening briefing and the direct owner escalation. The first 24h signal
// is for the supervisor; only longer-lived lack of a next step is shown to the owner.
const (
	defaultStaleTodoBriefAfter = 72 * time.Hour
	defaultStaleTodoOwnerAfter = 7 * 24 * time.Hour
)

type staleTodoThresholds struct {
	Supervisor time.Duration
	Brief      time.Duration
	Owner      time.Duration
}

func staleTodoEnabled(v Settings) bool { return radar.Enabled(v.StaleTodoEnabled) }

// staleTodoThresholdsOf resolves and validates the complete ladder. Invalid persisted combinations fall back to the
// defaults rather than producing nonsensical ordering; PUT validation prevents new invalid combinations.
func staleTodoThresholdsOf(v Settings) staleTodoThresholds {
	cfg := rawStaleTodoThresholds(v)
	if !validStaleTodoLadder(cfg) {
		return rawStaleTodoThresholds(Settings{})
	}
	return cfg
}

func rawStaleTodoThresholds(v Settings) staleTodoThresholds {
	s, b, o := radar.RawLadder(v.StaleTodoAfterMinutes, v.StaleTodoBriefAfterMinutes,
		v.StaleTodoOwnerAfterMinutes, defaultStaleTodoAfter, defaultStaleTodoBriefAfter, defaultStaleTodoOwnerAfter)
	return staleTodoThresholds{Supervisor: s, Brief: b, Owner: o}
}

func validStaleTodoAfterMinutes(n int) bool { return radar.ValidMinutes(n) }

func validStaleTodoLadder(cfg staleTodoThresholds) bool {
	return radar.ValidLadder(cfg.Supervisor, cfg.Brief, cfg.Owner)
}

// staleTodoAfterOf returns the configured supervisor threshold.
func staleTodoAfterOf(v Settings) time.Duration { return staleTodoThresholdsOf(v).Supervisor }

// staleTodoSweepEvery bounds the global inventory and prerequisite reads. Delivery dedup is independent of this
// in-process throttle and remains in the durable supervision fingerprint history.
const staleTodoSweepEvery = 5 * time.Minute

// staleTodoBaseline returns the newest timestamp that can represent a recorded change to the to-do or its supervision.
// It deliberately excludes review_at, expires_at, last_reviewed_at and review_count: those are the item-lifecycle
// observation clock, renewed even for ordinary unchanged work, and are not a business next step or real progress.
// SeenAt is also excluded. UpdatedAt is used conservatively as the newest ordinary to-do update; it can be refreshed
// by bookkeeping such as workspace/origin/direction writes, so this first version may postpone a stale alert after a
// non-progress edit. A dedicated real-progress ledger (last_real_progress_at) is the follow-up that can remove those
// false negatives without a migration here.
func staleTodoBaseline(t Todo) time.Time {
	at := t.CreatedAt
	for _, candidate := range []*time.Time{t.ReopenedAt, t.RestoredAt} {
		if candidate != nil && candidate.After(at) {
			at = *candidate
		}
	}
	if t.UpdatedAt.After(at) {
		at = t.UpdatedAt
	}
	for _, a := range t.Agents {
		if a.LinkedAt.After(at) {
			at = a.LinkedAt
		}
		if a.ReleasedAt != nil && a.ReleasedAt.After(at) {
			at = *a.ReleasedAt
		}
		if a.DismissedAt != nil && a.DismissedAt.After(at) {
			at = *a.DismissedAt
		}
	}
	if v := t.Supervision; v != nil {
		if v.UpdatedAt.After(at) {
			at = v.UpdatedAt
		}
		if v.FollowedUpAt != nil && v.FollowedUpAt.After(at) {
			at = *v.FollowedUpAt
		}
		if r := triageLatestReview(v); r != nil {
			for _, responseAt := range []time.Time{r.At, r.OwnerResponseAt, r.RecheckAt, r.RestateAt} {
				if responseAt.After(at) {
					at = responseAt
				}
			}
		}
	}
	return at
}

// staleTodoUnplannedReason applies the deterministic exclusions that do not require extra stores. now distinguishes
// a future/unclaimed reminder from one already pushed; open owner asks and queues are checked by the caller.
func staleTodoUnplannedReason(t Todo, now time.Time) string {
	if t.DoneAt != nil || t.Cancelled() || t.closedForGood() {
		return radar.StaleSkipClosed
	}
	if isAskTodo(t.ID) || t.isConcern() {
		if isAskTodo(t.ID) {
			return radar.StaleSkipAsk
		}
		return radar.StaleSkipConcern
	}
	if t.ItemType == db.ItemTypePersonal {
		return radar.StaleSkipPersonal
	}
	if t.SomedayUntil != nil {
		// Any recorded someday placement leaves the active stale queue. The existing lifecycle/restore path brings
		// an elapsed dated someday back when it is due; this scanner must not race that transition.
		return radar.StaleSkipSomeday
	}
	if todoHasActiveAgent(t) {
		return radar.StaleSkipAgent
	}
	// Use the effective review state and the latest verdict, not execution_state. A stale projection can still say
	// running after task_review raised needs_user; the review/waits ledgers are authoritative for this decision.
	if v := t.Supervision; v != nil {
		switch v.state(t) {
		case reviewPending, reviewParked, reviewNeedsUser, reviewUserCheck, reviewTimedOut, reviewClosing:
			// These states have an existing reviewer/owner/park/timeout path. reviewRework and ordinary "" mean the
			// work should continue; with no Agent or next check they are exactly the stale case.
			return radar.StaleSkipReview
		}
		if r := triageLatestReview(v); r != nil && r.Verdict == reviewNeedsUser && !ownerDecisionReturned(v) {
			return radar.StaleSkipReview
		}
		if v.Waits != nil {
			return radar.StaleSkipReview
		}
	}
	if t.WaitingKind != "" {
		// All three structured kinds are treated as a wait. owner_decision/owner_action and external have their own
		// reminder/review paths; an empty WaitingOn is invalid for new writes but legacy rows still suppress safely.
		return radar.StaleSkipWaitingKind
	}
	if len(t.After) > 0 {
		// The request-prerequisite graph and todo_ready wake own these to-dos in the first version, both while a
		// prerequisite is unresolved and after it becomes satisfied. Taking over from an old ready wake is a later
		// escalation; this avoids duplicate supervision for the same dependency transition.
		return radar.StaleSkipPrerequisite
	}
	if t.planPending {
		return radar.StaleSkipReview // a live plan-approval card is a concrete next action
	}
	if t.StartError != "" {
		return radar.StaleSkipReview // the failed-start/remedy path already owns this to-do
	}
	if t.RemindAt != nil && t.RemindAt.After(now) {
		// Only a future reminder is a next check. A past reminder, whether claimed or not, is not future work; if the
		// reminder loop failed or the reminder was already pushed, stale supervision may still review the to-do.
		return radar.StaleSkipReminder
	}
	if t.Responsible != nil {
		return radar.StaleSkipResponsible
	}
	if t.WaitState != nil {
		// A reported runtime wait (user/external/dependency/date) is a structured next-step claim. This first version
		// suppresses on its presence rather than proving that its target has a live subscription/wake; validating
		// wake credibility is follow-up work. Natural-language "wait for X" in Notes is deliberately not parsed and
		// remains reportable. The existing runtime-block supervision handles stalled rechecks.
		return radar.StaleSkipRuntimeWait
	}
	return ""
}

// staleTodoCandidate is the pure age decision after all I/O-backed exclusions (open decisions/cards, dependencies,
// queues) have been checked.
func staleTodoCandidate(t Todo, now time.Time, threshold time.Duration, early ...time.Duration) (key string, minutes int, ok bool) {
	earlyThreshold := radar.DefaultUnstartedAfter
	if len(early) > 0 {
		earlyThreshold = early[0]
	}
	if reason := staleTodoUnplannedReason(t, now); reason != "" {
		return radar.OpenWaitReview(now, radar.OpenWaitAnchor(t.CreatedAt, t.ReopenedAt, t.RestoredAt), t.WaitingKind, t.WaitingOn, reason, t.DueAt != nil || t.DueDate != "" || t.RemindAt != nil || t.WaitState != nil || t.Responsible != nil)
	}
	baseline := staleTodoBaseline(t)
	if baseline.IsZero() {
		return "", 0, false
	}
	age := now.Sub(baseline)
	if age < threshold {
		// Below the established ladder, only the narrower no-due early rule may
		// lower the bar. At/above the generic threshold, due dates deliberately
		// do not change 24h/72h/7d stale, briefing or owner-escalation semantics.
		if _, ok := radar.EarlyMinutes(now, baseline, t.DueAt, t.DueDate, "", earlyThreshold); !ok {
			return "", 0, false
		}
	}
	// The key names one stagnation phase by its last real change. A new edit, review, link or restoration changes the
	// key; the same old key across scans, restarts and managers is acknowledged once by supervision_dedup.
	return radar.PhaseKey(baseline), int(now.Sub(baseline).Minutes()), true
}

// staleTodoOlderThan keeps the briefing's generic-threshold semantics: passing the same value as both bars prevents
// the early no-due rule from lowering it.
func staleTodoOlderThan(t Todo, now time.Time, threshold time.Duration) bool {
	_, _, ok := staleTodoCandidate(t, now, threshold, threshold)
	return ok
}
