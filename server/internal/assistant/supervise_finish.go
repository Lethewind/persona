package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/supervisepure"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

const supervisionFinishNoopMessage = "This turn is not an active supervision wake-up; no finish disposition is needed. End normally."

var (
	errSupervisionFinishExpired   = errors.New("the supervision hold for this turn expired or was cleared, so a silent finish cannot hide it. End normally without calling supervision_finish")
	errSupervisionFinishInactive  = errors.New("no active supervision hold matches this exact turn, so a finish disposition cannot be recorded. End normally; if this is a supervision retry, start a new supervision wake-up instead")
	errSupervisionFinishUncertain = errors.New("the current turn could not be verified against its supervision hold, so the finish was refused. Retry when the conversation history is readable; do not use it on an ordinary user turn")
)

func supervisionFinishNoopReceipt() (string, error) {
	body, err := json.Marshal(map[string]any{
		"ok": true, "noop": true, "message": supervisionFinishNoopMessage,
	})
	return string(body), err
}

// supervisionFinishRefusal separates "there is no supervision wake-up here" from a real conflict with an existing
// one. The no-op receipt deliberately has no visibility field: transcript folding accepts only a successful
// visibility="silent" receipt, so a stale or misdirected call can never hide the turn.
func supervisionFinishRefusal(initial supervisionHold, now time.Time, activeCount int, hasPending, needCheck, readOK bool) (bool, error) {
	if !initial.At.IsZero() && !initial.active(now) {
		return false, errSupervisionFinishExpired
	}
	if initial.At.IsZero() && activeCount == 0 && !hasPending && !needCheck {
		// This is an ordinary turn with no supervision wake-up to finish. The harmless receipt has no visibility
		// field, so transcript folding can never treat it as a successful silent supervision disposition.
		return true, nil
	}
	if needCheck && !readOK {
		return false, errSupervisionFinishUncertain
	}
	return false, errSupervisionFinishInactive
}

// promoteSupervision is monotone within a wake-up: a later silent finish cannot hide a user action.
func (s *Service) promoteSupervision(self string) error {
	ctx := context.Background()
	key := s.supervisionHoldKey(ctx, self)
	b := &s.supervise
	b.mu.Lock()
	if err := s.loadSupervisionHoldsLocked(ctx); err != nil {
		b.mu.Unlock()
		return err
	}
	now := time.Now()
	// Whenever any active pending hold exists (even if another in-flight dispatch has
	// installed an active lease concurrently), check the transcript's currently running
	// relay ID outside the lock so promotion targets the executing turn and never
	// misattributes promotion to an unrelated in-flight or future queued card.
	var pendingMachine string
	for _, p := range b.pendingHolds[key] {
		if p.hold.active(now) && p.hold.Machine != "" {
			pendingMachine = p.hold.Machine
			break
		}
	}
	if pendingMachine != "" {
		b.mu.Unlock()
		matchedRelayID, readOK := s.currentSupervisionRelayID(ctx, pendingMachine, self)
		if !readOK {
			matchedRelayID = ""
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		if err := s.loadSupervisionHoldsLocked(ctx); err != nil {
			return err
		}
		return s.promoteSupervisionLockedForRelay(ctx, key, matchedRelayID)
	}
	defer b.mu.Unlock()
	return s.promoteSupervisionLocked(ctx, key)
}

func (s *Service) promoteSupervisionLocked(ctx context.Context, key string) error {
	return s.promoteSupervisionLockedForRelay(ctx, key, "")
}

func (s *Service) promoteSupervisionLockedForRelay(ctx context.Context, key, matchedRelayID string) error {
	b := &s.supervise
	now := time.Now()
	s.ensureActiveHoldsHydratedLocked(key, now)
	// First: if the currently running transcript relay matches an active pending hold,
	// promote that exact pending hold (and any co-active lease for the same RelayID)
	// without falsely promoting unrelated in-flight active leases.
	if matchedRelayID != "" {
		if byRelay := b.pendingHolds[key]; len(byRelay) > 0 {
			if pending, ok := byRelay[matchedRelayID]; ok && pending.hold.active(now) {
				pending.hold.Visible = true
				byRelay[matchedRelayID] = pending
				synced := false
				for at, entry := range b.activeHolds[key] {
					if entry.active(now) && entry.RelayID == matchedRelayID && !entry.Visible {
						entry.Visible = true
						b.activeHolds[key][at] = entry
						synced = true
					}
				}
				if synced {
					s.syncActiveHoldLocked(key, now)
				}
				if err := s.saveSupervisionHoldsLocked(ctx); err != nil {
					return err
				}
				return s.markStalledHandledLocked(ctx, pending.hold.Stalled, now)
			}
		}
	}
	if hold := b.holds[key]; hold.active(now) {
		matchedActive := false
		if matchedRelayID != "" {
			for at, entry := range b.activeHolds[key] {
				if entry.active(now) && entry.RelayID == matchedRelayID {
					matchedActive = true
					if !entry.Visible {
						entry.Visible = true
						b.activeHolds[key][at] = entry
					}
				}
			}
		}
		if matchedActive {
			s.syncActiveHoldLocked(key, now)
		} else {
			for at, entry := range b.activeHolds[key] {
				if entry.active(now) && !entry.Visible {
					entry.Visible = true
					b.activeHolds[key][at] = entry
				}
			}
			s.syncActiveHoldLocked(key, now)
			// Fail-visible when transcript relay identity could not be resolved (e.g.
			// DeviceSessionItems error/timeout) while pending holds coexist: also promote
			// all unexpired pending holds so a running queued turn never loses promotion.
			if matchedRelayID == "" {
				for relayID, pending := range b.pendingHolds[key] {
					if pending.hold.active(now) {
						pending.hold.Visible = true
						b.pendingHolds[key][relayID] = pending
					}
				}
			}
		}
		if err := s.saveSupervisionHoldsLocked(ctx); err != nil {
			return err
		}
		return s.markStalledHandledLocked(ctx, b.holds[key].Stalled, now)
	}
	if byRelay := b.pendingHolds[key]; len(byRelay) > 0 {
		for relayID, pending := range byRelay {
			if !pending.hold.active(now) {
				continue
			}
			// Promote in-doubt non-queued holds, the confirmed running relay, or
			// (fail-visible) all unexpired pending holds when relay lookup failed/empty.
			if !pending.queued || matchedRelayID == "" || relayID == matchedRelayID {
				pending.hold.Visible = true
				byRelay[relayID] = pending
			}
		}
	}
	return s.saveSupervisionHoldsLocked(ctx)
}

// A missed transcript check or queued delivery can precede the turn actually starting.
// Remove ONLY this lease from activeHolds (preserving any other concurrent active leases
// without resurrecting already-deferred leases) and record it in pendingHolds[key][relayID]
// so the finishing tool can verify this exact relay ID in the transcript before restoring it.
func (s *Service) deferSupervisionHoldLease(id string, lease supervisionHoldLease, queued bool) {
	if lease.at.IsZero() {
		return
	}
	key := s.supervisionHoldKey(context.Background(), id)
	b := &s.supervise
	b.mu.Lock()
	now := time.Now()
	s.ensureActiveHoldsHydratedLocked(key, now)
	leases := b.activeHolds[key]
	entry, existed := leases[lease.at]
	// Only defer a lease that is still live in activeHolds. If clearSupervisionHold or
	// another completion path already removed lease.at while dispatch was in flight, never
	// resurrect a ghost pending hold from a stale lease snapshot.
	if !existed {
		b.mu.Unlock()
		return
	}
	delete(leases, lease.at)
	if entry.active(now) {
		if entry.Machine == "" {
			entry.Machine = lease.machine
		}
		if entry.RelayID == "" {
			entry.RelayID = lease.relayID
		}
		if entry.RelayID != "" {
			if b.pendingHolds == nil {
				b.pendingHolds = make(map[string]map[string]pendingSupervisionHold)
			}
			if b.pendingHolds[key] == nil {
				b.pendingHolds[key] = make(map[string]pendingSupervisionHold)
			}
			if existing, ok := b.pendingHolds[key][entry.RelayID]; ok {
				entry.Visible = entry.Visible || existing.hold.Visible
				entry.PushReleased = entry.PushReleased || existing.hold.PushReleased
			}
			b.pendingHolds[key][entry.RelayID] = pendingSupervisionHold{hold: entry, queued: queued}
		}
	}
	s.syncActiveHoldLocked(key, now)
	ctx := context.Background()
	_ = s.saveSupervisionHoldsLocked(ctx) // the hold sweep retries a failed write
	b.mu.Unlock()
	s.publish(ctx)
}

// currentSupervisionRelayID inspects the live last turn of conversation id on machine.
// It returns the current turn's supervision relay ID (empty when the current turn is not
// a supervision relay, e.g. owner input or interrupted) and readOK=false when the transcript
// could not be read reliably (RPC error or partial page).
func (s *Service) currentSupervisionRelayID(ctx context.Context, machine, id string) (relayID string, readOK bool) {
	if machine == "" || id == "" {
		return "", false
	}
	ctx, cancel := context.WithTimeout(withLiveHistoryRead(ctx), relayCheckWait)
	defer cancel()
	var page struct {
		Items   []proto.Item
		Partial bool
	}
	if err := s.call(ctx, machine, DeviceSessionItems, map[string]any{"session_id": id, "turns": 1, "lazy_images": true, "strict_read": true}, &page); err != nil || page.Partial {
		return "", false
	}
	for i := len(page.Items) - 1; i >= 0; i-- {
		it := page.Items[i]
		if it.Wake || it.Kind == proto.KindNotice && it.Text == userStoppedNotice {
			return "", true
		}
		opening := transcript.SupervisionRoundOpeningInput(page.Items, i)
		if len(opening) == 0 {
			continue
		}
		// A send queued by the RPC has no transcript item yet. An item with
		// Queued set was already absorbed mid-turn and may be the owner's words.
		if relayID, ok := transcript.SupervisionRoundRelayID(opening); ok {
			return relayID, true
		}
		return "", true
	}
	return "", true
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
	key := s.supervisionHoldKey(ctx, self)
	b := &s.supervise
	b.mu.Lock()
	if err := s.loadSupervisionHoldsLocked(ctx); err != nil {
		b.mu.Unlock()
		return "", err
	}
	now := time.Now()
	s.ensureActiveHoldsHydratedLocked(key, now)
	initialHold := b.holds[key]
	var (
		activeCount     int
		anyPushReleased bool
		lookupMachine   string
		hasPending      bool
		endedUncertain  supervisionHold
	)
	for _, entry := range b.activeHolds[key] {
		if !entry.active(now) {
			continue
		}
		activeCount++
		if entry.PushReleased {
			anyPushReleased = true
		}
		if lookupMachine == "" && entry.Machine != "" {
			lookupMachine = entry.Machine
		}
	}
	for _, p := range b.pendingHolds[key] {
		if !p.hold.active(now) {
			continue
		}
		hasPending = true
		if p.hold.PushReleased {
			anyPushReleased = true
		}
		if lookupMachine == "" && p.hold.Machine != "" {
			lookupMachine = p.hold.Machine
		}
	}
	endedUncertain = b.endedUncertainHolds[key]
	// Only a single unreleased active lease with no pending holds may skip live transcript
	// verification. Whenever any lease is PushReleased, multiple active leases coexist, or
	// any pending hold exists, verify the live turn's relay ID and fail closed on uncertainty.
	needCheck := anyPushReleased || hasPending || activeCount > 1
	var matchedRelayID string
	readOK := false
	if needCheck {
		b.mu.Unlock()
		matchedRelayID, readOK = s.currentSupervisionRelayID(ctx, lookupMachine, self)
		b.mu.Lock()
		if err := s.loadSupervisionHoldsLocked(ctx); err != nil {
			b.mu.Unlock()
			return "", err
		}
	}
	recheckNow := time.Now()
	s.ensureActiveHoldsHydratedLocked(key, recheckNow)
	var hold supervisionHold
	if !needCheck {
		hold = b.holds[key]
	} else if readOK && matchedRelayID != "" {
		curAgg := b.holds[key]
		// If a released active hold was concurrently ended or replaced during the unlocked
		// transcript read, fail closed rather than validating against stale state.
		replacedDuringRead := activeCount > 0 && anyPushReleased && (!curAgg.active(recheckNow) || curAgg.At != initialHold.At)
		if !replacedDuringRead {
			matchedActive := false
			var matchedHold supervisionHold
			for _, entry := range b.activeHolds[key] {
				if entry.active(recheckNow) && entry.RelayID == matchedRelayID {
					if !matchedActive {
						matchedHold = entry
						matchedActive = true
					} else if entry.Visible {
						matchedHold.Visible = true
					}
				}
			}
			pendingEntry, matchedPending := b.pendingHolds[key][matchedRelayID]
			if matchedPending && !pendingEntry.hold.active(recheckNow) {
				matchedPending = false
			}
			switch {
			case matchedActive:
				if matchedPending && pendingEntry.hold.Visible {
					matchedHold.Visible = true
				}
				hold = matchedHold
			case matchedPending:
				if curAgg.active(recheckNow) {
					// Another active hold coexists: never overwrite or delete curAgg.
					// If curAgg was newly installed during an unlocked pending-only read,
					// fail closed for the stale pending turn.
					if activeCount > 0 {
						hold = pendingEntry.hold
					}
				} else {
					if b.activeHolds == nil {
						b.activeHolds = make(map[string]map[time.Time]supervisionHold)
					}
					if b.activeHolds[key] == nil {
						b.activeHolds[key] = make(map[time.Time]supervisionHold)
					}
					prevHold, hadPrevHold := b.holds[key]
					prevDirty := b.holdsDirty
					b.activeHolds[key][pendingEntry.hold.At] = pendingEntry.hold
					s.syncActiveHoldLocked(key, recheckNow)
					if err := s.saveSupervisionHoldsLocked(ctx); err != nil {
						delete(b.activeHolds[key], pendingEntry.hold.At)
						if len(b.activeHolds[key]) == 0 {
							delete(b.activeHolds, key)
						}
						if hadPrevHold {
							b.holds[key] = prevHold
						} else {
							delete(b.holds, key)
						}
						b.holdsDirty = prevDirty
						b.mu.Unlock()
						return "", err
					}
					delete(b.pendingHolds[key], matchedRelayID)
					if len(b.pendingHolds[key]) == 0 {
						delete(b.pendingHolds, key)
					}
					defer s.publish(ctx)
					hold = b.holds[key]
				}
			}
		}
	}
	if !hold.active(time.Now()) || a.Visibility == "silent" && hold.Visible {
		if endedUncertain.active(now) {
			b.mu.Unlock()
			return "", errSupervisionFinishInactive
		}
		if a.Visibility == "silent" && hold.active(recheckNow) && hold.Visible {
			b.mu.Unlock()
			return supervisepure.PromotedSilentFinishReceipt(a.Summary)
		}
		noop, reason := supervisionFinishRefusal(initialHold, now, activeCount, hasPending, needCheck, readOK)
		b.mu.Unlock()
		if noop {
			return supervisionFinishNoopReceipt()
		}
		return "", reason
	}
	level := "triage"
	if a.Visibility == "user" {
		level = "user"
		if err := s.promoteSupervisionLockedForRelay(ctx, key, matchedRelayID); err != nil {
			b.mu.Unlock()
			return "", err
		}
	} else if err := s.markStalledHandledLocked(ctx, hold.Stalled, time.Now()); err != nil {
		b.mu.Unlock()
		return "", err
	}
	b.mu.Unlock()
	return supervisepure.FinishReceipt(a.Visibility, a.Summary, level)
}
