package assistant

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/proto"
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
	receipt      *supervisequeue.Receipt
	generation   uint64
	commit       *supervisequeue.Result[bool]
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

// The relay ID survives retries. The timestamp distinguishes installations.
type supervisionHoldLease struct {
	at      time.Time
	relayID string
}

// supervisionEnd carries a turn's hold to the push and channel decisions after the active hold has been cleared.
type supervisionEnd struct {
	waiting     *supervisequeue.Result[supervisionEnd]
	caller      SessionRef
	key         string
	hold        supervisionHold
	interrupted bool
	retained    bool // the turn still had background work when it stopped
}

type supervisionEndKey struct{}

func (h supervisionHold) active(now time.Time) bool {
	return !h.At.IsZero() && now.Sub(h.At) <= superviseHoldMax
}

// Drop supervise.mu for cold reads. Only the first successful reader installs its snapshot.
func (s *Service) loadSupervisionHoldsLocked(ctx context.Context) error {
	b := &s.supervise
	if b.holdsLoaded {
		return nil
	}
	b.mu.Unlock()
	var doc supervisequeue.LeaseDocument[supervisionHold]
	var base, machine, home, main string
	hasHolds, err := doc.Read(ctx, s.store(), supervisionHoldsKey)
	if hasHolds {
		base, machine, home, main = s.cachedBackgroundSettings(ctx)
	}
	b.mu.Lock()
	if err != nil || b.holdsLoaded {
		return s.tasks.turns.judging.LogErr(err, s.logf, "supervise: load push holds: %v")
	}
	b.activeHolds = make(map[string]map[time.Time]supervisionHold)
	b.pendingHolds = make(map[string]map[string]pendingSupervisionHold)
	b.holds = doc.Restore(func(h supervisionHold) string { return h.RelayID }, func(id string, h supervisionHold, receipt *supervisequeue.Receipt, pending, queued bool) {
		h.receipt = receipt
		if pending {
			b.park(id, h, queued)
			return
		}
		if b.activeHolds[id] == nil {
			b.activeHolds[id] = make(map[time.Time]supervisionHold)
		}
		b.activeHolds[id][h.At] = h
	})
	doc.Committed(&b.retirements)
	doc.Compact(func(id string) {
		s.syncActiveHoldLocked(id, time.Now())
		b.holdsDirty = true
	})
	for id, h := range b.holds {
		if len(b.activeHolds[id]) == 0 {
			if id == base && id != main && (h.Machine != "" || h.RelayID == "") {
				h.Machine = cmp.Or(h.Machine, machine, home)
				h.receipt = supervisequeue.Legacy(id)
				b.holdsDirty = true
			}
			b.activeHolds[id] = map[time.Time]supervisionHold{h.At: h}
		}
	}
	b.holdsLoaded = true
	return nil
}

func (b *superviseBook) park(id string, h supervisionHold, queued bool) {
	if b.pendingHolds[id] == nil {
		b.pendingHolds[id] = make(map[string]pendingSupervisionHold)
	}
	b.pendingHolds[id][h.RelayID] = pendingSupervisionHold{h, queued}
	b.holdsDirty = true
}

func (b *superviseBook) leases() supervisequeue.LeaseIndex[supervisionHold, pendingSupervisionHold] {
	return supervisequeue.Index(b.activeHolds, b.pendingHolds,
		func(h supervisionHold) (time.Time, string) { return h.At, h.RelayID },
		func(p pendingSupervisionHold) (supervisionHold, bool) { return p.hold, p.queued }, supervisionHold.active)
}

// saveSupervisionHoldsLocked serializes each whole-document write with the in-memory transition.
// A failed write remains dirty so the next change or supervision sweep can retry it.
func (s *Service) saveSupervisionHoldsLocked(ctx context.Context, stage ...supervisionEnd) error {
	b := &s.supervise
	if !b.holdsDirty && len(stage) == 0 {
		return nil
	}
	doc := supervisequeue.NewLeaseDocument(b.holds)
	b.leases().Each(func(h supervisionHold, pending, queued bool) { doc.Record(h, h.receipt, h.RelayID, pending, queued) })
	doc.Track(&b.retirements)
	for _, end := range stage {
		doc.Stage(end.hold.receipt, end.hold.RelayID, end.retained)
	}
	if err := s.tasks.turns.judging.LogErr(s.tasks.turns.judging.DetachPut(ctx, 5*time.Second, s.store(), supervisionHoldsKey, doc), s.logf, "supervise: save push holds: %v"); err != nil {
		return err
	}
	doc.Committed(&b.retirements)
	b.holdsDirty = false
	return nil
}

// expireSupervisionHolds drops orphaned entries on startup and during the supervision sweep.
func (s *Service) expireSupervisionHolds(ctx context.Context, now time.Time) bool {
	b := &s.supervise
	b.mu.Lock()
	loaded := b.holdsLoaded
	if s.loadSupervisionHoldsLocked(ctx) != nil {
		b.retirements.Unlock(&b.mu)
		return false
	}
	changed, dirty := b.leases().Expire(b.holds, now, s.syncActiveHoldLocked)
	changed = changed || !loaded && len(b.holds) > 0
	b.holdsDirty = b.holdsDirty || dirty
	maps.DeleteFunc(b.endedUncertainHolds, func(_ string, h supervisionHold) bool { return !h.active(now) })
	_ = s.saveSupervisionHoldsLocked(ctx)
	outstanding := b.retirements.Outstanding()
	b.retirements.Unlock(&b.mu)
	ctx, cancel := context.WithTimeout(ctx, relayCheckWait)
	defer cancel()
	for _, pair := range outstanding {
		if present, known := s.supervisionHead(ctx, pair[0], pair[1], supervisionHold{}); known && !present {
			s.forgetSupervisionHead(pair[0], pair[1])
		}
	}
	s.snapshotEnd(now).leases.Recover(func(base, id string, h supervisionHold) (bool, bool) {
		return s.supervisionHead(ctx, base, id, h)
	}, func(base, machine, receiver string, h supervisionHold) {
		relay, _ := s.supervisionInput(ctx, machine, receiver, &proto.Session{}, now)
		if relay != "" && relay == h.RelayID && s.bindSupervisionReceiver(ctx, base, supervisionHoldLease{h.At, h.RelayID}, receiver, true) {
			h.receipt.Confirm(receiver)
			s.takeSupervisionHold(ctx, supervisionEnd{key: base, hold: h}, now)
		}
	})
	return changed
}

func (s *Service) forgetSupervisionHead(base, id string) {
	b := &s.supervise
	b.mu.Lock()
	if b.retirements.Forget(base, id) {
		b.holdsDirty = true
		_ = s.saveSupervisionHoldsLocked(context.Background())
	}
	b.retirements.Unlock(&b.mu)
}

// The queue read owns only the relay lock. A failed read leaves recovery pending.
func (s *Service) supervisionHead(ctx context.Context, base, id string, h supervisionHold) (present, known bool) {
	known = s.superviseOutbox().Restore(ctx, func(q map[string][]relayMsg, _ map[string]superviseSignal) bool {
		i := slices.IndexFunc(q[base], func(m relayMsg) bool { return relayMsgID(base, m) == id })
		present = i >= 0
		return present && supervisequeue.RestoreAcceptance(h.receipt, h.At, (*relayMessage)(&q[base][i]), s.relays.clock(), relayDeliveryQueuedMaxWait)
	})
	return
}

// stallRefsOf extracts the stalled and no_progress signal stretches carried by a supervision relay message.
func stallRefsOf(msg relayMsg) []supervisionStallRef {
	signals, _ := decodeDigestSignals(msg.Signals)
	var out []supervisionStallRef
	for _, g := range signals {
		if (g.Kind == sigStalled || g.Kind == sigNoProgress) && g.Todo != "" && g.Session != "" && g.Key != "" {
			out = append(out, supervisionStallRef{g.Todo, g.Kind, g.Key, g.Machine, g.Session})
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
	if b.stallsHandled != nil {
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
	b.stallsHandled = handled
	return nil
}

func (s *Service) saveStallsHandledLocked(ctx context.Context) error {
	return s.tasks.turns.judging.LogErr(s.tasks.turns.judging.DetachPut(ctx, 5*time.Second, s.store(), supervisionStallsHandledKey, s.supervise.stallsHandled), s.logf, "supervise: save handled stalls: %v")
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
	if err := s.saveStallsHandledLocked(ctx); err != nil {
		b.stallsHandled = previous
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
	defer b.retirements.Unlock(&b.mu)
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
	before := len(b.stallsHandled)
	maps.DeleteFunc(b.stallsHandled, func(k string, _ handledStall) bool {
		todoID, _, _ := strings.Cut(k, "|")
		return !openIDs[todoID]
	})
	if len(b.stallsHandled) != before {
		_ = s.saveStallsHandledLocked(ctx)
	}
}

// holdPushes records a supervision wake before dispatch so that even its first tool call can see the hold.
func (s *Service) holdPushes(ctx context.Context, id string) error {
	_, err := s.holdPushesForLease(ctx, id, supervisionHold{})
	return err
}

// syncActiveHoldLocked recomputes b.holds[id] from the live leases in b.activeHolds[id].
// Returns true when b.holds[id] changed.
func (s *Service) syncActiveHoldLocked(id string, now time.Time) bool {
	b := &s.supervise
	leases := b.activeHolds[id]
	maps.DeleteFunc(leases, func(_ time.Time, h supervisionHold) bool { return !h.active(now) })
	if len(leases) > 0 {
		b.holds[id] = mergeSupervisionHolds(leases)
	} else {
		delete(b.activeHolds, id)
		if _, existed := b.holds[id]; !existed {
			return false
		}
		delete(b.holds, id)
	}
	b.holdsDirty = true
	return true
}

func mergeSupervisionHolds(leases map[time.Time]supervisionHold) supervisionHold {
	agg := supervisionHold{PushReleased: len(leases) > 0}
	seen := map[string]bool{}
	for _, h := range leases {
		agg.Visible = agg.Visible || h.Visible
		agg.PushReleased = agg.PushReleased && h.PushReleased
		if h.At.After(agg.At) {
			agg.At = h.At
			agg.Machine, agg.RelayID = cmp.Or(h.Machine, agg.Machine), cmp.Or(h.RelayID, agg.RelayID)
		} else {
			agg.Machine, agg.RelayID = cmp.Or(agg.Machine, h.Machine), cmp.Or(agg.RelayID, h.RelayID)
		}
		for _, ref := range h.Stalled {
			k := stalledHandledMapKey(ref.Todo, ref.Kind, ref.Session) + "|" + ref.Key
			if !seen[k] {
				seen[k] = true
				agg.Stalled = append(agg.Stalled, ref)
			}
		}
	}
	return agg
}

// Install a distinct timestamp even when the clock stalls or a queued lease is newer.
func (s *Service) holdPushesForLease(ctx context.Context, id string, hold supervisionHold) (supervisionHoldLease, error) {
	b := &s.supervise
	b.mu.Lock()
	if err := s.loadSupervisionHoldsLocked(ctx); err != nil {
		b.mu.Unlock()
		return supervisionHoldLease{}, err
	}
	now := b.leases().NextStamp(id, b.holds[id], time.Now().UTC())
	hold.At = now
	if err := s.installHoldLocked(ctx, id, hold, now); err != nil {
		b.retirements.Unlock(&b.mu)
		return supervisionHoldLease{}, err
	}
	b.retirements.Unlock(&b.mu)
	s.publish(ctx)
	return supervisionHoldLease{at: now, relayID: hold.RelayID}, nil
}

// Installation and promotion from the pending queue share one rollback boundary.
// Copy this conversation's leases so a failed write restores the exact set, including retry decisions.
func (s *Service) installHoldLocked(ctx context.Context, id string, hold supervisionHold, now time.Time) error {
	b := &s.supervise
	previous, existed := b.holds[id]
	dirty := b.holdsDirty
	err := b.leases().Replace(id, hold, now, func(next *supervisionHold, old supervisionHold) {
		next.Visible = next.Visible || old.Visible
		next.PushReleased = next.PushReleased || old.PushReleased
	}, func() error {
		s.syncActiveHoldLocked(id, now)
		return s.saveSupervisionHoldsLocked(ctx)
	})
	if err != nil {
		b.holdsDirty = dirty
		if existed {
			b.holds[id] = previous
		} else {
			delete(b.holds, id)
		}
		return err
	}
	delete(b.endedUncertainHolds, id)
	return nil
}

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
	leases := b.activeHolds[key]
	entry, existed := leases[lease.at]
	// A user action during the RPC already made this lease visible.
	if !existed || entry.RelayID != lease.relayID || entry.Visible {
		b.retirements.Unlock(&b.mu)
		return nil
	}
	delete(leases, lease.at)
	s.syncActiveHoldLocked(key, now)
	err := s.saveSupervisionHoldsLocked(ctx)
	b.retirements.Unlock(&b.mu)
	s.publish(ctx)
	return err
}

func (s *Service) bindSupervisionReceiver(ctx context.Context, to string, lease supervisionHoldLease, receiver string, confirmed bool) bool {
	var tracked bool
	if confirmed {
		var known bool
		tracked, known = s.supervisionHead(ctx, to, lease.relayID, supervisionHold{})
		if !known {
			return false
		}
	}
	b := &s.supervise
	b.mu.Lock()
	defer b.retirements.Unlock(&b.mu)
	h := b.leases().Lookup(to, lease.relayID)
	if h.receipt == nil || !h.At.Equal(lease.at) {
		return false
	}
	return h.receipt.BindAndSave(receiver, confirmed, func() error {
		b.holdsDirty = true
		if tracked {
			b.retirements.Remember(to, lease.relayID)
		}
		err := s.saveSupervisionHoldsLocked(ctx)
		if tracked && err != nil {
			b.retirements.Forget(to, lease.relayID)
		}
		return err
	})
}

// dropPendingSupervisionHold removes a single relay's deferred hold when that relay retires without landing.
func (s *Service) dropPendingSupervisionHold(ctx context.Context, id string, lease supervisionHoldLease) {
	b := &s.supervise
	b.mu.Lock()
	// A restart can interrupt dispatch before the attempt moves to pending.
	if h := b.activeHolds[id][lease.at]; h.receipt != nil && h.RelayID == lease.relayID {
		if _, _, confirmed := h.receipt.Route(); !confirmed {
			delete(b.activeHolds[id], lease.at)
			s.syncActiveHoldLocked(id, time.Now())
			defer s.publish(ctx)
		}
	}
	p, ok := b.pendingHolds[id][lease.relayID]
	if ok && p.hold.At.Equal(lease.at) {
		delete(b.pendingHolds[id], lease.relayID)
		if len(b.pendingHolds[id]) == 0 {
			delete(b.pendingHolds, id)
		}
		b.holdsDirty = true
	}
	_ = s.saveSupervisionHoldsLocked(ctx)
	b.retirements.Unlock(&b.mu)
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
	changed, dirty := b.leases().Release(key, now, func(h *supervisionHold) bool {
		already := h.PushReleased
		h.PushReleased = true
		return !already
	}, func(h supervisionHold, queued bool) pendingSupervisionHold { return pendingSupervisionHold{h, queued} })
	if changed {
		s.syncActiveHoldLocked(key, now)
	}
	b.holdsDirty = b.holdsDirty || dirty
	err := s.saveSupervisionHoldsLocked(ctx)
	b.retirements.Unlock(&b.mu)
	if changed {
		s.publishSoon() // never waits on pubMu.build: a send must not wait behind another publish (#42478)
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

// A zero cutoff discards all links. Event paths also carry the exact observed receiver.
func (s *Service) clearSupervisionHold(ctx context.Context, id string, at time.Time) (supervisionHold, error) {
	return s.takeSupervisionHold(ctx, supervisionEnd{key: id}, at)
}

// Compare individual leases under supervise.mu, including for the delayed push decision.
// The conversation aggregate can include both a finished round and a send awaiting its reply.
func (s *Service) takeSupervisionHold(ctx context.Context, end supervisionEnd, at time.Time) (supervisionHold, error) {
	b, id := &s.supervise, end.key
	b.mu.Lock()
	if err := s.loadSupervisionHoldsLocked(ctx); err != nil {
		b.mu.Unlock()
		return supervisionHold{}, err
	}
	now := time.Now()
	exact := end.hold.receipt != nil
	matches := func(h supervisionHold) bool {
		if at.IsZero() {
			return !exact
		}
		if exact {
			return !h.At.After(at) && h.At.Equal(end.hold.At) && h.RelayID == end.hold.RelayID && h.receipt == end.hold.receipt && h.receipt.Owns(end.hold.generation)
		}
		return !h.At.After(at) && (end.caller.SessionID == "" || h.receipt == nil)
	}
	wake := exact && (end.retained || end.hold.generation != 0)
	if wake && matches(b.leases().Lookup(id, end.hold.RelayID)) {
		// Journal the successor against the old installation. A crash during
		// compaction replays the decision from the same settings row.
		if err := s.saveSupervisionHoldsLocked(ctx, end); err != nil {
			b.holdsDirty = true
		}
	}
	if b.endedUncertainHolds == nil {
		b.endedUncertainHolds = make(map[string]supervisionHold)
	}
	taken, dirty := b.leases().Take(id, at, exact, end.retained, matches, b.endedUncertainHolds)
	b.holdsDirty = b.holdsDirty || dirty
	hold := mergeSupervisionHolds(taken)
	if !hold.At.IsZero() {
		hold.receipt = end.hold.receipt
	}
	if end.retained && hold.receipt != nil {
		hold.generation = hold.receipt.HoldForWake()
		b.holdsDirty = true
	}
	changed := !end.retained && (len(taken) > 0 || at.IsZero()) && s.syncActiveHoldLocked(id, now)
	err := s.saveSupervisionHoldsLocked(ctx)
	if err != nil && exact {
		err = s.saveSupervisionHoldsLocked(ctx)
		if err != nil {
			commit := new(supervisequeue.Result[bool])
			hold.commit = commit
			b.retirements.AfterCommit(func() { commit.Complete(true) })
		}
	}
	b.retirements.Unlock(&b.mu)
	if changed && err == nil {
		s.publish(ctx)
	}
	if !hold.active(now) {
		hold = supervisionHold{}
	}
	return hold, err
}

type endObservationKey struct{}
type endObservation struct {
	at      time.Time
	machine string
	leases  supervisequeue.Observations[supervisionHold]
}

// Snapshot even the absence of a round before dispatch, recipient readiness or reconnect I/O.
func (s *Service) observeEnd(ctx context.Context, machine string, at time.Time) context.Context {
	if ctx.Value(endObservationKey{}) != nil || ctx.Value(supervisionEndKey{}) != nil {
		return ctx
	}
	obs := s.snapshotEnd(at)
	obs.machine = machine
	return context.WithValue(ctx, endObservationKey{}, obs)
}

func (s *Service) snapshotEnd(at time.Time) endObservation {
	obs := endObservation{at: at}
	b := &s.supervise
	b.mu.Lock()
	b.leases().Each(func(h supervisionHold, _, _ bool) {
		if h.active(at) && !h.At.After(at) {
			obs.leases.Include(h, h.receipt, h.Machine, h.RelayID, h.At)
		}
	})
	b.mu.Unlock()
	return obs
}

// Match a live, closed input against the leases that existed at the edge.
// Reads happen outside both locks. A delayed task recheck has no such leases.
func (s *Service) endSupervisionTurn(ctx context.Context, id string, at time.Time, continuing bool) supervisionEnd {
	obs, observed := ctx.Value(endObservationKey{}).(endObservation)
	key := s.supervisionHoldKey(ctx, id)
	if !observed {
		obs = s.snapshotEnd(at)
		obs.machine = s.directionMachineNow(ctx, key)
	}
	end := supervisionEnd{key: key, caller: SessionRef{MachineID: obs.machine, SessionID: id}, retained: continuing}
	take := func(base string, h supervisionHold, generation uint64, interrupted bool) supervisionEnd {
		h.generation = generation
		end.key, end.hold, end.interrupted = base, h, interrupted
		end.retained = continuing && !interrupted
		var err error
		end.hold, err = s.takeSupervisionHold(ctx, end, obs.at)
		if err != nil && end.hold.commit == nil {
			return supervisionEnd{}
		}
		end.retained = end.retained && !end.hold.At.IsZero()
		if interrupted && end.hold.receipt != nil {
			end.resolved(func(done supervisionEnd) {
				s.backgroundRoundTurnEnded(context.WithValue(ctx, supervisionEndKey{}, done), id, obs.at)
			})
			end.hold = supervisionHold{commit: end.hold.commit}
		}
		return end
	}
	read := func(machine string) (string, int) {
		return s.supervisionInput(context.WithoutCancel(ctx), machine, id, &proto.Session{}, obs.at)
	}
	discard := func(base string, h supervisionHold, generation uint64) {
		h.generation = generation
		s.takeSupervisionHold(ctx, supervisionEnd{key: base, hold: h}, obs.at)
	}
	reconnect := func(base string, h supervisionHold) {
		present, known := s.supervisionHead(ctx, base, h.RelayID, h)
		if s.bindSupervisionReceiver(ctx, base, supervisionHoldLease{h.At, h.RelayID}, id, known && !present) {
			s.registerBackgroundRoundFork(ctx, h.Machine, id, base)
			if !known {
				return
			}
			if present {
				s.drainIfIdle(ctx, h.Machine, base)
			} else {
				h.receipt.Confirm(id)
			}
		}
	}
	done, wait := supervisequeue.ResolveEnd(obs.leases, obs.machine, id, key, s.sameMachine, read, take, discard, reconnect, obs.at.Add(-backgroundGrace), continuing)
	if wait == nil && done.key == "" && key == id && !s.isBackground(ctx, key) {
		return take(key, supervisionHold{}, 0, false)
	}
	done.waiting = wait
	return done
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
