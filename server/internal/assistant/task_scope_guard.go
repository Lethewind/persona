package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/settings"
)

// A scope or estimate change must not push a finished, card-less review further out of sight (#12648). A supervised
// task judged finished waits in pending_review for its supervisor; when no card stands for the owner — no needs_user
// conclusion, no user_check ask, no pending worker interaction — extending the estimate or the scope with task_scope
// would hide the stalled review (the estimate_due snooze). The change is refused until the supervisor gives a review.
//
// Narrow deadlock-break exemption: when a pending_review investigation task has stale findings or unresolved findings
// waiting on findingActionMet/done_when alignment, task_scope may update ONLY done_when (acceptance criteria) so the
// supervisor can record finding dispositions and close the review. Any attempt to mutate expect_minutes/estimate_due
// or any other field (title, work_mode, completion_mode, inbox_item) on this exemption path is hard-refused, preserving
// #12648 completely.
//
// It only fires once the review has sat past the same settle window the watch's card-less backstop uses
// (decisionSettle): inside it a card may still be on its way. A parked task is out of scope (its owner-action
// admission and legacy reconciliation live in parked.go), as is needs_user, whose own backstop is undecidableSignal.

type taskScopeGuardRequest struct {
	hasDoneWhen        bool
	doneWhenChanged    bool
	changesEstimate    bool
	changesOtherFields bool
}

// The hub cannot tell an owner wait from a review the supervisor is merely late on: both look like a finished task in
// pending_review with no owner card. So the refusal states only what is known (a finished review has waited past the
// window with no card) and names the whole review vocabulary, instead of implying the owner was asked anything:
// accepted/rework/cancelled when no owner input is needed, needs_user or accepted+user_check when the owner truly must
// act (#12648 review).
func (s *Service) cardlessOwnerWaitGuard(ctx context.Context, t Todo, req taskScopeGuardRequest) (bool, error) {
	v := t.Supervision
	if v == nil || t.DoneAt != nil || v.state(t) != reviewPending {
		return false, nil
	}
	since := v.UpdatedAt
	if v.PendingSince != nil {
		since = *v.PendingSince
	}
	waited := time.Now().UTC().Sub(since)
	if waited < decisionSettle {
		return false, nil
	}
	if a, ok := s.askCopy(t.ID); ok && !acceptAskStale(&a, t) && a.AcceptedAt.IsZero() {
		return false, nil // an open ask already gives the owner something to answer
	}
	for _, c := range s.taskAgents(ctx, t) {
		if c.State == "needs_you" || c.PendingInteractions > 0 {
			return false, nil // a real pending card stands for the owner
		}
		if c.State == "working" || c.Starting {
			return false, nil // the work goes on; this is not a settled review wait (matches cardlessWorkersStopped)
		}
	}
	if s.hasInvestigationFindingScopeBlocker(ctx, t, v) {
		if req.changesEstimate {
			return false, fmt.Errorf("task %s has been waiting for review for %d minutes since its work finished: "+
				"expect_minutes / estimate_due cannot be changed on the pending-review investigation-findings exemption. "+
				"Only done_when criteria may be updated to resolve stale or pending findings; give task_review instead of extending the estimate",
				t.ID, int(waited.Minutes()))
		}
		if req.changesOtherFields || !req.hasDoneWhen {
			return false, fmt.Errorf("task %s has been waiting for review for %d minutes since its work finished: "+
				"only done_when criteria may be updated while stale or pending investigation findings block closure (no title, contract, inbox_item, or estimate changes). "+
				"Pass done_when alone to align acceptance criteria, or give task_review first",
				t.ID, int(waited.Minutes()))
		}
		if !req.doneWhenChanged {
			return false, fmt.Errorf("task %s has been waiting for review for %d minutes since its work finished: "+
				"done_when is unchanged. Only a real done_when criteria update is allowed to resolve stale or pending investigation findings; otherwise give task_review first",
				t.ID, int(waited.Minutes()))
		}
		return true, nil
	}
	return false, fmt.Errorf("task %s has been waiting for review for %d minutes since its work finished, and the owner has no card to answer. "+
		"Give task_review first: accepted, rework or cancelled if no owner input is needed; "+
		"needs_user with why_owner, reason, recommend, options and cost_of_waiting, or accepted with user_check: true, "+
		"if the owner really must decide or check. A chat-only request never reaches Needs you. Call task_scope again after the review",
		t.ID, int(waited.Minutes()))
}

// hasInvestigationFindingScopeBlocker reports whether open supervised task t has a reported investigation
// whose stale state or undisposed/unmet findings block closure until done_when is aligned and reviewed.
func (s *Service) hasInvestigationFindingScopeBlocker(ctx context.Context, t Todo, v *Supervision) bool {
	if v == nil || v.Investigation == nil || v.Investigation.Version == 0 {
		return false
	}
	r := v.Investigation
	if r.Stale || !r.current(t, v) {
		return true
	}
	for _, f := range r.Items {
		if findingActionMet(v, f.Next) {
			continue
		}
		d := f.Disposition
		if d.Done != "" && (s.findingDoneCovered(t, v, f.Next) || d.DoneScoped) {
			continue
		}
		if len(d.followUpIDs()) > 0 && s.investigationActionCovered(ctx, t, f, true) {
			continue
		}
		if d.NeedsUser != "" && s.investigationDecisionMatches(ctx, t, f, true) {
			continue
		}
		if d.Drop != "" && s.investigationDropRecorded(ctx, t.ID, f) {
			continue
		}
		return true
	}
	return false
}

// criteriaSetDiffers reports whether after adds or drops any criterion relative to before (matching applyScope).
func criteriaSetDiffers(before, after []string) bool {
	for _, x := range after {
		if !slices.Contains(before, x) {
			return true
		}
	}
	for _, x := range before {
		if !slices.Contains(after, x) {
			return true
		}
	}
	return false
}
func jsonHasKey(raw json.RawMessage, key string) bool {
	return settings.HasPatchKey(raw, key)
}
