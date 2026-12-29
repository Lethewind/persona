package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/supervisepure"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// promoteSupervision is monotone within a wake-up: a later silent finish cannot hide a user action.
func (s *Service) promoteSupervision(self string) error {
	ctx := context.Background()
	key, b := s.supervisionHoldKey(ctx, self), &s.supervise
	b.mu.Lock()
	if err := s.loadSupervisionHoldsLocked(ctx); err != nil {
		b.retirements.Unlock(&b.mu)
		return err
	}
	now := time.Now()
	// A parked input may be running while another send is in flight. Check outside the lock.
	var matchedRelayID string
	for _, p := range b.pendingHolds[key] {
		if p.hold.active(now) && p.hold.Machine != "" {
			b.retirements.Unlock(&b.mu)
			matchedRelayID, _ = s.currentSupervisionRelayID(ctx, p.hold.Machine, self)
			b.mu.Lock()
			break
		}
	}
	defer b.retirements.Unlock(&b.mu)
	return s.promoteSupervisionLockedForRelay(ctx, key, matchedRelayID)
}

func (s *Service) promoteSupervisionLockedForRelay(ctx context.Context, key, matchedRelayID string) error {
	b := &s.supervise
	now := time.Now()
	active, pending := b.activeHolds[key], b.pendingHolds[key]
	target := pending[matchedRelayID].hold
	exactPending := matchedRelayID != "" && target.active(now)
	held := b.holds[key].active(now)
	// A known executing relay owns the promotion. On a failed read, fail visible.
	exact := exactPending
	for _, h := range active {
		if matchedRelayID != "" && h.RelayID == matchedRelayID && h.active(now) {
			exact = true
			break
		}
	}
	for id, p := range pending {
		if p.hold.active(now) && (id == matchedRelayID || matchedRelayID == "" || !held && !exactPending && !p.queued) {
			b.holdsDirty = true
			p.hold.Visible = true
			pending[id] = p
		}
	}
	if !held && !exactPending {
		return s.saveSupervisionHoldsLocked(ctx)
	}
	for stamp, h := range active {
		if h.active(now) && (!exact || h.RelayID == matchedRelayID) {
			h.Visible = true
			active[stamp] = h
		}
	}
	s.syncActiveHoldLocked(key, now)
	if err := s.saveSupervisionHoldsLocked(ctx); err != nil {
		return err
	}
	if !exactPending {
		target = b.holds[key]
	}
	return s.markStalledHandledLocked(ctx, target.Stalled, now)
}

// Park only the installed attempt so the finishing tool can verify the executing relay.
func (s *Service) deferSupervisionHoldLease(id string, lease supervisionHoldLease, queued bool) {
	if lease.at.IsZero() {
		return
	}
	key, b := s.supervisionHoldKey(context.Background(), id), &s.supervise
	b.mu.Lock()
	now := time.Now()
	leases := b.activeHolds[key]
	entry, existed := leases[lease.at]
	// A concurrent completion may already have consumed this lease.
	if !existed || entry.RelayID != lease.relayID {
		b.retirements.Unlock(&b.mu)
		return
	}
	delete(leases, lease.at)
	if entry.active(now) && entry.RelayID != "" {
		b.park(key, entry, queued)
	}
	s.syncActiveHoldLocked(key, now)
	ctx := context.Background()
	_ = s.saveSupervisionHoldsLocked(ctx) // the hold sweep retries a failed write
	b.retirements.Unlock(&b.mu)
	s.publish(ctx)
}

// currentSupervisionRelayID inspects the live last turn of conversation id on machine.
// It returns the current turn's supervision relay ID (empty when the current turn is not
// a supervision relay, e.g. owner input or interrupted) and readOK=false when the transcript
// could not be read reliably (RPC error or partial page).
func (s *Service) currentSupervisionRelayID(ctx context.Context, machine, id string) (relayID string, readOK bool) {
	relayID, kind := s.supervisionInput(ctx, machine, id, nil, time.Time{})
	return relayID, kind != supervisepure.UnknownInput && kind != supervisepure.StartupInput
}

func (s *Service) supervisionInput(ctx context.Context, machine, id string, closed *proto.Session, observed time.Time) (string, int) {
	if machine == "" || id == "" {
		return "", supervisepure.UnknownInput
	}
	ctx, cancel := context.WithTimeout(withLiveHistoryRead(ctx), relayCheckWait)
	defer cancel()
	return supervisepure.SupervisionInput(closed, observed, func(turns, before int) ([]proto.Item, bool) {
		params := map[string]any{"session_id": id, "lazy_images": true, "strict_read": true}
		if before > 0 {
			params["before_seq"], params["limit"] = before, 200
		} else {
			params["turns"] = turns
		}
		var page historyPage
		err := s.call(ctx, machine, DeviceSessionItems, params, &page)
		return page.Items, err == nil && !page.Partial && !page.Fallback
	})
}

// supervisionTurnIsCurrent checks the actual input, which can change without a session-list edge.
func (s *Service) supervisionTurnIsCurrent(ctx context.Context, id string, hold supervisionHold) bool {
	if hold.RelayID == "" || hold.Machine == "" {
		return false
	}
	relayID, ok := s.currentSupervisionRelayID(ctx, hold.Machine, id)
	return ok && relayID == hold.RelayID
}

// quietInternalAcceptedReview uses only the current plan binding and supervision
// ledger. Unknown provenance fails open as user-visible; titles never participate.
func (s *Service) quietInternalAcceptedReview(ctx context.Context, todoID string, userCheck bool) bool {
	if userCheck {
		return false
	}
	t, ok := s.todoNow(todoID)
	if !ok || t.Supervision == nil {
		return false
	}
	plan, index, err := s.currentPlanAssignment(ctx, t)
	if err != nil || plan == nil || index < 0 || index >= len(plan.Tasks) {
		return false
	}
	task := plan.Tasks[index]
	if task.UserRequested || task.OwnerDelivery || t.Audience == db.AudienceHuman {
		return false
	}
	if task.Parent != "" || t.Supervision.Round > 0 {
		return true
	}
	review := t.Supervision.AutoReview
	return review != nil && review.Round == t.Supervision.Round && (review.State == autoClean || review.State == autoBlocking)
}

// toolSupervisionFinish records the caller's disposition in its persisted MCP result.
// The transcript remains intact; clients fold the entire triage turn, not just its input.
func (s *Service) toolSupervisionFinish(ctx context.Context, self string, args json.RawMessage) (string, error) {
	var a struct {
		Visibility string `json:"visibility"`
		Summary    string `json:"summary"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", err
	}
	a.Summary = strings.TrimSpace(a.Summary)
	if (a.Visibility != "silent" && a.Visibility != "user") || a.Summary == "" || utf8.RuneCountInString(a.Summary) > 1000 {
		return "", errors.New("visibility must be silent or user, with a summary of 1–1000 characters")
	}
	key, b := s.supervisionHoldKey(ctx, self), &s.supervise
	b.mu.Lock()
	if err := s.loadSupervisionHoldsLocked(ctx); err != nil {
		b.retirements.Unlock(&b.mu)
		return "", err
	}
	now := time.Now()
	initialHold := b.holds[key]
	activeCount := 0
	var lookupMachine string
	var anyPushReleased, hasPending bool
	for _, h := range b.activeHolds[key] {
		if h.active(now) {
			activeCount++
			anyPushReleased = anyPushReleased || h.PushReleased
			lookupMachine = cmp.Or(lookupMachine, h.Machine)
		}
	}
	for _, p := range b.pendingHolds[key] {
		if p.hold.active(now) {
			hasPending = true
			anyPushReleased = anyPushReleased || p.hold.PushReleased
			lookupMachine = cmp.Or(lookupMachine, p.hold.Machine)
		}
	}
	endedUncertain := b.endedUncertainHolds[key]
	// Only a single unreleased active lease with no pending holds may skip live transcript
	// verification. Whenever any lease is PushReleased, multiple active leases coexist, or
	// any pending hold exists, verify the live turn's relay ID and fail closed on uncertainty.
	needCheck := anyPushReleased || hasPending || activeCount > 1
	var matchedRelayID string
	readOK := false
	if needCheck {
		b.retirements.Unlock(&b.mu)
		matchedRelayID, readOK = s.currentSupervisionRelayID(ctx, lookupMachine, self)
		b.mu.Lock()
		if err := s.loadSupervisionHoldsLocked(ctx); err != nil {
			b.retirements.Unlock(&b.mu)
			return "", err
		}
	}
	recheckNow := time.Now()
	var hold supervisionHold
	if !needCheck {
		hold = b.holds[key]
	} else if readOK && matchedRelayID != "" {
		curAgg := b.holds[key]
		// If a released active hold was concurrently ended or replaced during the unlocked
		// transcript read, fail closed rather than validating against stale state.
		replacedDuringRead := activeCount > 0 && anyPushReleased && (!curAgg.active(recheckNow) || curAgg.At != initialHold.At)
		if !replacedDuringRead {
			for _, h := range b.activeHolds[key] {
				if h.RelayID == matchedRelayID && h.active(recheckNow) {
					h.Visible = h.Visible || hold.Visible
					hold = h
				}
			}
			p := b.pendingHolds[key][matchedRelayID].hold
			if p.active(recheckNow) {
				switch {
				case !hold.At.IsZero():
					hold.Visible = hold.Visible || p.Visible
				case !curAgg.active(recheckNow):
					if err := s.installHoldLocked(ctx, key, p, recheckNow); err != nil {
						b.retirements.Unlock(&b.mu)
						return "", err
					}
					defer s.publish(ctx)
					hold = b.holds[key]
				case activeCount > 0:
					hold = p // A new active lease during a pending-only read invalidates the read.
				}
			}
		}
	}
	if !hold.active(time.Now()) || a.Visibility == "silent" && hold.Visible {
		if endedUncertain.active(now) {
			b.retirements.Unlock(&b.mu)
			return "", supervisepure.ErrFinishInactive
		}
		if a.Visibility == "silent" && hold.active(recheckNow) && hold.Visible {
			b.retirements.Unlock(&b.mu)
			return supervisepure.PromotedSilentFinishReceipt(a.Summary)
		}
		b.retirements.Unlock(&b.mu)
		return supervisepure.FinishRefusal(!initialHold.At.IsZero(), initialHold.active(now), hasPending || activeCount > 0, needCheck, readOK)
	}
	level := "triage"
	if a.Visibility == "user" {
		level = "user"
		if err := s.promoteSupervisionLockedForRelay(ctx, key, matchedRelayID); err != nil {
			b.retirements.Unlock(&b.mu)
			return "", err
		}
	} else if err := s.markStalledHandledLocked(ctx, hold.Stalled, time.Now()); err != nil {
		b.retirements.Unlock(&b.mu)
		return "", err
	}
	b.retirements.Unlock(&b.mu)
	return supervisepure.FinishReceipt(a.Visibility, a.Summary, level)
}
