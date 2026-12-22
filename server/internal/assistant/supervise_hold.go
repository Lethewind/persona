package assistant

import (
	"context"
	"maps"
	"strings"
	"time"
)

const (
	supervisionHoldsKey         = "assistant.supervision_holds"
	supervisionStallsHandledKey = "assistant.supervision_stalls_handled"
)

// supervisionStallRef identifies one stalled or no_progress stretch delivered in a supervision round.
type supervisionStallRef struct {
	Todo    string `json:"todo"`
	Kind    string `json:"kind"`
	Key     string `json:"key"`
	Machine string `json:"machine,omitempty"`
	Session string `json:"session,omitempty"`
}

type handledStall struct {
	Key string    `json:"key"`
	At  time.Time `json:"at"`
}

type supervisionHold struct {
	At           time.Time             `json:"at"`
	Machine      string                `json:"machine,omitempty"`
	RelayID      string                `json:"relay_id,omitempty"`
	PushReleased bool                  `json:"push_released,omitempty"` // the next input may already have started
	Visible      bool                  `json:"visible,omitempty"`
	Stalled      []supervisionStallRef `json:"stalled,omitempty"`
}

type pendingSupervisionHold struct {
	hold   supervisionHold
	queued bool
}

// supervisionHoldLease identifies one hold installation in activeHolds for exact
// per-attempt rollback or deferral without clobbering concurrent turns' holds.
type supervisionHoldLease struct {
	at      time.Time
	machine string
	relayID string
	stalled []supervisionStallRef
}

// supervisionEnd carries a turn's hold to the push and channel decisions after the active hold has been cleared.
type supervisionEnd struct {
	key      string
	hold     supervisionHold
	retained bool // the turn still had background work when it stopped
}

type supervisionEndKey struct{}

func (h supervisionHold) active(now time.Time) bool {
	return !h.At.IsZero() && now.Sub(h.At) <= superviseHoldMax
}

// loadSupervisionHoldsLocked reads the manager's hold document before its first use. supervise.mu is held.
func (s *Service) loadSupervisionHoldsLocked(ctx context.Context) error {
	b := &s.supervise
	if b.holdsLoaded {
		return nil
	}
	var holds map[string]supervisionHold
	if st := s.store(); st != nil {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, err := st.Setting(cctx, supervisionHoldsKey, &holds); err != nil {
			s.logf("supervise: load push holds: %v", err)
			return err
		}
	}
	if holds == nil {
		holds = make(map[string]supervisionHold)
	}
	b.holds, b.holdsLoaded = holds, true
	return nil
}

// saveSupervisionHoldsLocked serializes each whole-document write with the in-memory transition.
// A failed write remains dirty so the next change or supervision sweep can retry it.
func (s *Service) saveSupervisionHoldsLocked(ctx context.Context) error {
	b := &s.supervise
	if !b.holdsDirty {
		return nil
	}
	if err := s.tasks.turns.judging.LogErr(s.tasks.turns.judging.DetachPut(ctx, 5*time.Second, s.store(), supervisionHoldsKey, b.holds), s.logf, "supervise: save push holds: %v"); err != nil {
		return err
	}
	b.holdsDirty = false
	return nil
}

// expireSupervisionHolds drops orphaned entries on startup and during the supervision sweep.
func (s *Service) expireSupervisionHolds(ctx context.Context, now time.Time) bool {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	loaded := b.holdsLoaded
	if s.loadSupervisionHoldsLocked(ctx) != nil {
		return false
	}
	changed := !loaded && len(b.holds) > 0
	for id, leases := range b.activeHolds {
		for at, h := range leases {
			if !h.active(now) {
				delete(leases, at)
			}
		}
		if len(leases) == 0 {
			delete(b.activeHolds, id)
		}
	}
	for id, h := range b.holds {
		if len(b.activeHolds[id]) > 0 {
			if s.syncActiveHoldLocked(id, now) {
				changed = true
			}
			continue
		}
		if !h.active(now) {
			delete(b.holds, id)
			b.holdsDirty = true
			changed = true
		}
	}
	for id, byRelay := range b.pendingHolds {
		for relayID, pending := range byRelay {
			if !pending.hold.active(now) {
				delete(byRelay, relayID)
			}
		}
		if len(byRelay) == 0 {
			delete(b.pendingHolds, id)
		}
	}
	for id, hold := range b.endedUncertainHolds {
		if !hold.active(now) {
			delete(b.endedUncertainHolds, id)
		}
	}
	_ = s.saveSupervisionHoldsLocked(ctx)
	return changed
}

// stallRefsOf extracts the stalled and no_progress signal stretches carried by a supervision relay message.
func stallRefsOf(msg relayMsg) []supervisionStallRef {
	signals, ok := decodeDigestSignals(msg.Signals)
	if !ok || len(signals) == 0 {
		return nil
	}
	var out []supervisionStallRef
	for _, g := range signals {
		if (g.Kind == sigStalled || g.Kind == sigNoProgress) && g.Todo != "" && g.Session != "" && g.Key != "" {
			out = append(out, supervisionStallRef{
				Todo:    g.Todo,
				Kind:    g.Kind,
				Key:     g.Key,
				Machine: g.Machine,
				Session: g.Session,
			})
		}
	}
	return out
}

func stalledHandledMapKey(todoID, kind, session string) string {
	return todoID + "|" + kind + "|" + session
}

// loadStallsHandledLocked reads handled stall stretches before first use. supervise.mu is held.
func (s *Service) loadStallsHandledLocked(ctx context.Context) error {
	b := &s.supervise
	if b.stallsHandledLoaded {
		return nil
	}
	var handled map[string]handledStall
	if st := s.store(); st != nil {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, err := st.Setting(cctx, supervisionStallsHandledKey, &handled); err != nil {
			s.logf("supervise: load handled stalls: %v", err)
			return err
		}
	}
	if handled == nil {
		handled = make(map[string]handledStall)
	}
	b.stallsHandled, b.stallsHandledLoaded = handled, true
	return nil
}

func (s *Service) saveStallsHandledLocked(ctx context.Context) error {
	b := &s.supervise
	if !b.stallsHandledDirty {
		return nil
	}
	if err := s.tasks.turns.judging.LogErr(s.tasks.turns.judging.DetachPut(ctx, 5*time.Second, s.store(), supervisionStallsHandledKey, b.stallsHandled), s.logf, "supervise: save handled stalls: %v"); err != nil {
		return err
	}
	b.stallsHandledDirty = false
	return nil
}

// markStalledHandledLocked durably records that the supervisor handled these stalled/no_progress stretches.
// supervise.mu is held.
func (s *Service) markStalledHandledLocked(ctx context.Context, refs []supervisionStallRef, now time.Time) error {
	if len(refs) == 0 {
		return nil
	}
	if err := s.loadStallsHandledLocked(ctx); err != nil {
		return err
	}
	b := &s.supervise
	previous := maps.Clone(b.stallsHandled)
	changed := false
	at := now.UTC()
	for _, ref := range refs {
		if ref.Todo == "" || ref.Kind == "" || ref.Session == "" || ref.Key == "" {
			continue
		}
		k := stalledHandledMapKey(ref.Todo, ref.Kind, ref.Session)
		if cur, ok := b.stallsHandled[k]; ok && cur.Key == ref.Key {
			continue
		}
		b.stallsHandled[k] = handledStall{Key: ref.Key, At: at}
		changed = true
	}
	if !changed {
		return nil
	}
	b.stallsHandledDirty = true
	if err := s.saveStallsHandledLocked(ctx); err != nil {
		b.stallsHandled = previous
		b.stallsHandledDirty = false
		return err
	}
	return nil
}

// stalledHandled reports whether the supervisor already handled this exact stalled or no_progress stretch.
// The second return is false when persisted handling state could not be read; callers stopping an Agent fail safe.
func (s *Service) stalledHandled(ctx context.Context, todoID, kind, session, key string) (handled, known bool) {
	if todoID == "" || kind == "" || session == "" || key == "" {
		return false, true
	}
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := s.loadStallsHandledLocked(ctx); err != nil {
		return false, false
	}
	entry, ok := b.stallsHandled[stalledHandledMapKey(todoID, kind, session)]
	return ok && entry.Key == key, true
}

// pruneHandledStalls drops handled stall markers for closed or deleted todos.
func (s *Service) pruneHandledStalls(ctx context.Context, openIDs map[string]bool) {
	if openIDs == nil {
		return
	}
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	if s.loadStallsHandledLocked(ctx) != nil || len(b.stallsHandled) == 0 {
		return
	}
	changed := false
	for k := range b.stallsHandled {
		todoID, _, _ := strings.Cut(k, "|")
		if !openIDs[todoID] {
			delete(b.stallsHandled, k)
			changed = true
		}
	}
	if changed {
		b.stallsHandledDirty = true
		_ = s.saveStallsHandledLocked(ctx)
	}
}

// holdPushes records a supervision wake before dispatch so that even its first tool call can see the hold.
func (s *Service) holdPushes(ctx context.Context, id string) error {
	_, err := s.holdPushesFor(ctx, id, supervisionHold{})
	return err
}

// holdPushesFor records the supervision delivery and the stalled stretches that it covers.
func (s *Service) holdPushesFor(ctx context.Context, id string, hold supervisionHold) (time.Time, error) {
	lease, err := s.holdPushesForLease(ctx, id, hold)
	return lease.at, err
}

// ensureActiveHoldsHydratedLocked seeds activeHolds[id] from a persisted b.holds[id]
// (e.g. loaded after a manager restart) so restarted holds participate in lease tracking.
func (s *Service) ensureActiveHoldsHydratedLocked(id string, now time.Time) {
	b := &s.supervise
	if len(b.activeHolds[id]) > 0 {
		return
	}
	if h, ok := b.holds[id]; ok && h.active(now) {
		if b.activeHolds == nil {
			b.activeHolds = make(map[string]map[time.Time]supervisionHold)
		}
		b.activeHolds[id] = map[time.Time]supervisionHold{h.At: h}
	}
}

// syncActiveHoldLocked recomputes b.holds[id] from the live leases in b.activeHolds[id].
// Returns true when b.holds[id] changed.
func (s *Service) syncActiveHoldLocked(id string, now time.Time) bool {
	b := &s.supervise
	leases := b.activeHolds[id]
	for at, h := range leases {
		if !h.active(now) {
			delete(leases, at)
		}
	}
	if len(leases) == 0 {
		delete(b.activeHolds, id)
		if _, existed := b.holds[id]; existed {
			delete(b.holds, id)
			b.holdsDirty = true
			return true
		}
		return false
	}
	var agg supervisionHold
	allPushReleased := true
	seenStalled := map[string]bool{}
	for _, h := range leases {
		if !h.PushReleased {
			allPushReleased = false
		}
		if h.At.After(agg.At) {
			agg.At = h.At
			if h.Machine != "" {
				agg.Machine = h.Machine
			}
			if h.RelayID != "" {
				agg.RelayID = h.RelayID
			}
		} else {
			if agg.Machine == "" && h.Machine != "" {
				agg.Machine = h.Machine
			}
			if agg.RelayID == "" && h.RelayID != "" {
				agg.RelayID = h.RelayID
			}
		}
		if h.Visible {
			agg.Visible = true
		}
		for _, ref := range h.Stalled {
			k := ref.Todo + "|" + ref.Kind + "|" + ref.Session + "|" + ref.Key
			if !seenStalled[k] {
				seenStalled[k] = true
				agg.Stalled = append(agg.Stalled, ref)
			}
		}
	}
	agg.PushReleased = allPushReleased
	b.holds[id] = agg
	b.holdsDirty = true
	return true
}

// holdPushesForLease installs an independent supervision lease in activeHolds[id] and updates
// the synthesized b.holds[id]. Existing active leases (including any Visible=true promotion)
// and unrelated queued pendingHolds on id are preserved intact.
func (s *Service) holdPushesForLease(ctx context.Context, id string, hold supervisionHold) (supervisionHoldLease, error) {
	b := &s.supervise
	b.mu.Lock()
	if err := s.loadSupervisionHoldsLocked(ctx); err != nil {
		b.mu.Unlock()
		return supervisionHoldLease{}, err
	}
	now := time.Now().UTC()
	s.ensureActiveHoldsHydratedLocked(id, now)
	previous, existed := b.holds[id]
	prevDirty := b.holdsDirty
	at := now
	if existed && !at.After(previous.At) {
		at = previous.At.Add(time.Nanosecond)
	}
	for existingAt := range b.activeHolds[id] {
		if !at.After(existingAt) {
			at = existingAt.Add(time.Nanosecond)
		}
	}
	hold.At = at
	// A retry keeps the delivery ID even if a node already took the first send.
	// Keep decisions made during that delivery while replacing its attempt timestamp.
	var replaced map[time.Time]supervisionHold
	if hold.RelayID != "" {
		for priorAt, prior := range b.activeHolds[id] {
			if prior.RelayID == hold.RelayID && prior.active(hold.At) {
				hold.PushReleased = hold.PushReleased || prior.PushReleased
				hold.Visible = hold.Visible || prior.Visible
				if replaced == nil {
					replaced = make(map[time.Time]supervisionHold)
				}
				replaced[priorAt] = prior
				delete(b.activeHolds[id], priorAt)
			}
		}
		if pending, ok := b.pendingHolds[id][hold.RelayID]; ok && pending.hold.active(hold.At) {
			hold.PushReleased = hold.PushReleased || pending.hold.PushReleased
			hold.Visible = hold.Visible || pending.hold.Visible
		}
	}
	if b.activeHolds == nil {
		b.activeHolds = make(map[string]map[time.Time]supervisionHold)
	}
	if b.activeHolds[id] == nil {
		b.activeHolds[id] = make(map[time.Time]supervisionHold)
	}
	b.activeHolds[id][at] = hold
	delete(b.endedUncertainHolds, id)
	s.syncActiveHoldLocked(id, at)
	if err := s.saveSupervisionHoldsLocked(ctx); err != nil {
		delete(b.activeHolds[id], at)
		for priorAt, prior := range replaced {
			b.activeHolds[id][priorAt] = prior
		}
		if len(b.activeHolds[id]) == 0 {
			delete(b.activeHolds, id)
		}
		if existed {
			b.holds[id] = previous
		} else {
			delete(b.holds, id)
		}
		b.holdsDirty = prevDirty
		b.mu.Unlock()
		return supervisionHoldLease{}, err
	}
	delete(b.sideLinks, id)
	if byRelay := b.pendingHolds[id]; len(byRelay) > 0 && hold.RelayID != "" {
		delete(byRelay, hold.RelayID)
		if len(byRelay) == 0 {
			delete(b.pendingHolds, id)
		}
	}
	b.mu.Unlock()
	s.publish(ctx)
	return supervisionHoldLease{at: at, machine: hold.Machine, relayID: hold.RelayID, stalled: hold.Stalled}, nil
}

// rollbackSupervisionHold removes only this single failed hold lease by lease.at without
// disturbing any other active leases or reviving already-deferred leases. If this lease was
// promoted to Visible=true before the RPC failure returned, the promoted hold is preserved.
func (s *Service) rollbackSupervisionHold(ctx context.Context, id string, lease supervisionHoldLease) error {
	if lease.at.IsZero() {
		return nil
	}
	key := s.supervisionHoldKey(ctx, id)
	b := &s.supervise
	b.mu.Lock()
	if err := s.loadSupervisionHoldsLocked(ctx); err != nil {
		b.mu.Unlock()
		return err
	}
	now := time.Now()
	s.ensureActiveHoldsHydratedLocked(key, now)
	leases := b.activeHolds[key]
	entry, existed := leases[lease.at]
	if !existed {
		b.mu.Unlock()
		return nil
	}
	// Never erase a hold that was already promoted (e.g. ask_escalate / notify_user ran
	// while the send RPC was in flight) — promotion is monotone within a wake-up.
	if entry.Visible {
		b.mu.Unlock()
		return nil
	}
	delete(leases, lease.at)
	s.syncActiveHoldLocked(key, now)
	err := s.saveSupervisionHoldsLocked(ctx)
	b.mu.Unlock()
	s.publish(ctx)
	return err
}

// dropPendingSupervisionHold removes a single relay's deferred hold when that relay retires without landing.
func (s *Service) dropPendingSupervisionHold(ctx context.Context, id, relayID string) {
	if relayID == "" {
		return
	}
	key := s.supervisionHoldKey(ctx, id)
	b := &s.supervise
	b.mu.Lock()
	if byRelay := b.pendingHolds[key]; byRelay != nil {
		delete(byRelay, relayID)
		if len(byRelay) == 0 {
			delete(b.pendingHolds, key)
		}
	}
	b.mu.Unlock()
}

// releasePushes runs before a competing input reaches the node. Give up the
// conversation-wide push hold while keeping each exact relay eligible to finish.
func (s *Service) releasePushes(ctx context.Context, id string) error {
	key := s.supervisionHoldKey(ctx, id)
	b := &s.supervise
	b.mu.Lock()
	if err := s.loadSupervisionHoldsLocked(ctx); err != nil {
		b.mu.Unlock()
		return err
	}
	now := time.Now()
	s.ensureActiveHoldsHydratedLocked(key, now)
	changed := false
	if leases := b.activeHolds[key]; len(leases) > 0 {
		for at, hold := range leases {
			if hold.RelayID != "" && hold.active(now) {
				if !hold.PushReleased {
					hold.PushReleased = true
					leases[at] = hold
					changed = true
				}
			} else {
				delete(leases, at) // older holds have no exact delivery identity
				changed = true
			}
		}
		if changed {
			s.syncActiveHoldLocked(key, now)
		}
	}
	if byRelay := b.pendingHolds[key]; len(byRelay) > 0 {
		for relayID, pending := range byRelay {
			if pending.hold.active(now) {
				if !pending.hold.PushReleased {
					pending.hold.PushReleased = true
					byRelay[relayID] = pending
				}
			} else {
				delete(byRelay, relayID)
			}
		}
		if len(byRelay) == 0 {
			delete(b.pendingHolds, key)
		}
	}
	delete(b.sideLinks, key)
	err := s.saveSupervisionHoldsLocked(ctx)
	b.mu.Unlock()
	if changed {
		s.publish(ctx)
	}
	return err
}

// noteOrdinaryTurnStarted drops the short-lived ended-turn guard once a newer turn actually starts.
func (s *Service) noteOrdinaryTurnStarted(ctx context.Context, id string) {
	key := s.supervisionHoldKey(ctx, id)
	b := &s.supervise
	b.mu.Lock()
	delete(b.endedUncertainHolds, key)
	b.mu.Unlock()
}

func (s *Service) discardSupervisionHold(ctx context.Context, id string) error {
	_, err := s.clearSupervisionHold(ctx, s.supervisionHoldKey(ctx, id), time.Time{})
	return err
}

// clearSupervisionHold takes the ended turn's hold, leaving any hold installed after its end.
// A zero end time discards the whole hold, including any side-supervision links.
func (s *Service) clearSupervisionHold(ctx context.Context, id string, endedAt time.Time) (supervisionHold, error) {
	b := &s.supervise
	b.mu.Lock()
	if err := s.loadSupervisionHoldsLocked(ctx); err != nil {
		b.mu.Unlock()
		return supervisionHold{}, err
	}
	now := time.Now()
	s.ensureActiveHoldsHydratedLocked(id, now)
	h, held := b.holds[id]
	var endedUncertain supervisionHold
	if byRelay := b.pendingHolds[id]; len(byRelay) > 0 {
		if endedAt.IsZero() {
			delete(b.pendingHolds, id)
		} else {
			for relayID, pending := range byRelay {
				// A queued relay belongs to a future turn: ending an earlier unrelated turn must not erase it.
				if !pending.queued && !pending.hold.At.After(endedAt) {
					if pending.hold.At.After(endedUncertain.At) {
						endedUncertain = pending.hold
					}
					delete(byRelay, relayID)
				}
			}
			if len(byRelay) == 0 {
				delete(b.pendingHolds, id)
			}
		}
	}
	if endedAt.IsZero() {
		delete(b.endedUncertainHolds, id)
	} else if !endedUncertain.At.IsZero() {
		if b.endedUncertainHolds == nil {
			b.endedUncertainHolds = make(map[string]supervisionHold)
		}
		b.endedUncertainHolds[id] = endedUncertain
	}
	changed := false
	if endedAt.IsZero() {
		delete(b.sideLinks, id)
		delete(b.activeHolds, id)
		if held {
			delete(b.holds, id)
			b.holdsDirty = true
			changed = true
		}
	} else {
		var cleared supervisionHold
		allPushReleased := true
		if leases := b.activeHolds[id]; len(leases) > 0 {
			for at, entry := range leases {
				if !at.After(endedAt) {
					if !entry.PushReleased {
						allPushReleased = false
					}
					if at.After(cleared.At) {
						cleared.At = at
						if entry.Machine != "" {
							cleared.Machine = entry.Machine
						}
						if entry.RelayID != "" {
							cleared.RelayID = entry.RelayID
						}
					} else {
						if cleared.Machine == "" && entry.Machine != "" {
							cleared.Machine = entry.Machine
						}
						if cleared.RelayID == "" && entry.RelayID != "" {
							cleared.RelayID = entry.RelayID
						}
					}
					if entry.Visible {
						cleared.Visible = true
					}
					cleared.Stalled = append(cleared.Stalled, entry.Stalled...)
					delete(leases, at)
					changed = true
				}
			}
			if changed {
				cleared.PushReleased = allPushReleased
				s.syncActiveHoldLocked(id, now)
			}
		}
		if changed {
			h = cleared
		} else {
			h = supervisionHold{}
		}
	}
	err := s.saveSupervisionHoldsLocked(ctx)
	b.mu.Unlock()
	if changed {
		s.publish(ctx)
	}
	if !h.active(time.Now()) {
		h = supervisionHold{}
	}
	return h, err
}

func (s *Service) endSupervisionTurn(ctx context.Context, id string, at time.Time, continuing bool) supervisionEnd {
	key := s.supervisionHoldKey(ctx, id)
	if !continuing {
		hold, _ := s.clearSupervisionHold(ctx, key, at)
		return supervisionEnd{key: key, hold: hold}
	}
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	if hold := b.holds[key]; hold.active(at) && !hold.At.After(at) {
		return supervisionEnd{key: key, hold: hold, retained: true}
	}
	return supervisionEnd{}
}

// endedSupervisionMatches verifies a released hold against the completion's
// transcript. The node can run the queued input without reporting a stop in between.
func (s *Service) endedSupervisionMatches(ctx context.Context, id string, end supervisionEnd) bool {
	return !end.hold.At.IsZero() && (!end.hold.PushReleased || s.supervisionTurnIsCurrent(ctx, id, end.hold))
}

// supervising reports whether the current supervision round holds the conversation's pushes.
func (s *Service) supervising(id string) bool {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	hold := b.holds[id]
	return !hold.PushReleased && hold.active(time.Now())
}

func (s *Service) heldConversations() []string {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	out := make([]string, 0, len(b.holds))
	for id, hold := range b.holds {
		if !hold.PushReleased && hold.active(now) {
			out = append(out, id)
		}
	}
	return out
}
