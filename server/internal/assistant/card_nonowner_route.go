package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"slices"
	"strings"
	"sync"
	"time"
)

// nonOwnerCardTarget resolves who handles a non-six-class card: the task's supervisor, else Main (or the background reviewer for a Main-raised card); standalone means no open to-do.
func (s *Service) nonOwnerCardTarget(ctx context.Context, machine, sessionID string) (target string, standalone bool) {
	to, standalone, _ := s.resolveCardTarget(ctx, machine, sessionID)
	return to, standalone
}

// cardTodo resolves the session's owning to-do once; loaded=false means the store could not be read (Unknown).
func (s *Service) cardTodo(ctx context.Context, machine, sessionID string) (t Todo, found, loaded bool) {
	t, found, loaded, _ = s.cardTodoCwd(ctx, machine, sessionID, "")
	return t, found, loaded
}

// errCardSessionCwdUnknown marks an uncertain session-presence read so callers fail ownership Unknown.
var errCardSessionCwdUnknown = errors.New("card session cwd state unknown")

// cardTodoCwd is the single ownership parse; cwd reuses ix.Cwd for the dedicated-workspace lookup. A real
func (s *Service) cardTodoCwd(ctx context.Context, machine, sessionID, cwd string) (t Todo, found, loaded bool, queryErr error) {
	if machine == "" || sessionID == "" || s.ensureTodosLoaded(ctx) != nil {
		return Todo{}, false, false, nil
	}
	canon := s.canonical(machine)
	t, found = s.todoOfSession(ctx, canon, sessionID)
	if found {
		return t, true, true, nil
	}
	workCwd := strings.TrimSpace(cwd)
	if workCwd == "" {
		// An uncertain session read must not become "no workspace => standalone" and offload to a reviewer.
		c, presence, sessErr := s.sessionState(ctx, canon, sessionID)
		if presence == sessionPresenceUnknown {
			if sessErr == nil {
				sessErr = errCardSessionCwdUnknown
			}
			return Todo{}, false, true, sessErr
		}
		workCwd = strings.TrimSpace(c.Cwd)
	}
	if workCwd == "" {
		return Todo{}, false, true, nil
	}
	t, found, queryErr = s.dedicatedTaskWorkspaceTodoScan(ctx, machine, workCwd, nil)
	return t, found, true, queryErr
}

func ownershipOf(t Todo, found, loaded bool) cardpolicy.InboxOwnership {
	state := ""
	if t.Supervision != nil {
		state = t.Supervision.state(t)
	}
	return cardpolicy.OwnershipFromState(loaded, found, t.Supervision != nil, state)
}

func (s *Service) cardOwnershipForCard(ctx context.Context, ix proto.Interaction) cardpolicy.InboxOwnership {
	t, found, loaded, queryErr := s.cardTodoCwd(ctx, ix.MachineID, ix.SessionID, ix.Cwd)
	if !loaded || queryErr != nil {
		return cardpolicy.OwnershipUnknown
	}
	return ownershipOf(t, found, loaded)
}

// cardRouteDecision is the single card-aware parse behind reviewer selection and the standalone hold; a read error
type cardRouteDecision struct {
	target     string
	standalone bool
	ownership  cardpolicy.InboxOwnership
	todo       Todo
	found      bool
	queryErr   error
}

func (s *Service) cardRouteDecisionFor(ctx context.Context, ix proto.Interaction) cardRouteDecision {
	return s.cardRouteDecisionCwd(ctx, ix.MachineID, ix.SessionID, ix.Cwd)
}
func (s *Service) cardRouteDecisionCwd(ctx context.Context, machine, sessionID, cwd string) cardRouteDecision {
	cfg := s.settings(ctx)
	d := cardRouteDecision{target: cfg.Main}
	t, found, loaded, queryErr := s.cardTodoCwd(ctx, machine, sessionID, cwd)
	d.todo, d.found, d.queryErr = t, found, queryErr
	if !loaded || queryErr != nil {
		d.ownership = cardpolicy.OwnershipUnknown
		return d
	}
	d.ownership, d.standalone = ownershipOf(t, found, loaded), !found
	if found && t.Supervision != nil {
		switch t.Supervision.state(t) {
		case reviewAccepted, reviewCancelled:
		default:
			if s.agentSupervised(t) {
				if above, _ := s.supervisorAboveTask(ctx, t); above != "" && above != sessionID {
					d.target = above
					return d
				}
			} else if sup := s.effectiveSupervisor(ctx, cfg, t); sup != "" && sup != sessionID {
				d.target = sup
				return d
			}
		}
	}
	if cfg.Main != "" && sessionID == cfg.Main && cfg.BackgroundSupervisor != "" && cfg.BackgroundSupervisor != cfg.Main && s.backgroundReviewerAvailable(ctx, cfg, cfg.BackgroundSupervisor) {
		d.target = cfg.BackgroundSupervisor
	}
	return d
}

func (s *Service) resolveCardTarget(ctx context.Context, machine, sessionID string) (string, bool, cardpolicy.InboxOwnership) {
	d := s.cardRouteDecisionCwd(ctx, machine, sessionID, "")
	return d.target, d.standalone, d.ownership
}

// replacingLocked reports a held reservation; caller holds b.mu. Both concrete retirement refs and transient
// drain holds block selection/pruning.
func (b *relayBook) replacingLocked(id string) bool {
	return b.replacing[id] > 0 || b.drainHolds[id] > 0
}

// acquireRef takes one ref from b.replacing (concrete retirement) or b.drainHolds (transient reserve), returning a
// once-guarded release that decrements/deletes at zero. Lazy init keeps a nil-map book safe.
func (b *relayBook) acquireRef(transient bool, id string) func() {
	b.mu.Lock()
	m := b.replacing
	if transient {
		m = b.drainHolds
	}
	if m == nil {
		m = map[string]int{}
		if transient {
			b.drainHolds = m
		} else {
			b.replacing = m
		}
	}
	m[id]++
	b.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			if m[id] > 1 {
				m[id]--
			} else {
				delete(m, id)
			}
		})
	}
}

// reserveDrain is the refcount acquire used by the gone-reviewer fallback. It is a TRANSIENT hold: it blocks drain
// selection/prune but is never read as concrete retirement evidence by reconcileStaleBackgroundRungs.
func (b *relayBook) reserveDrain(to string) func() { return b.acquireRef(true, to) }

// fallbackGoneCardReviewer takes a confirmed standalone Inbox card over to Main when its durable reviewer vanished,
func (s *Service) fallbackGoneCardReviewer(ctx context.Context, machine, goneID string, msg relayMsg) bool {
	if msg.Card == "" || goneID == "" {
		return false
	}
	cfg := s.settings(ctx)
	main := cfg.Main
	if main == "" || main == goneID {
		return false
	}
	ix, ok := s.pendingIx(msg.Card)
	if !ok || ix.SessionID == main {
		return false
	}
	if s.cardOwnershipForCard(ctx, ix) != cardpolicy.OwnershipStandalone {
		return false
	}
	inbox, known := s.inboxOrigin(ctx, ix.MachineID, ix.SessionID)
	if !known || !inbox {
		return false
	}
	now := goneReviewerNow()
	s.fleet.mu.Lock()
	p := s.fleet.interactions[msg.Card]
	bound := msg.pendingCardWakeAt(p, goneID, now) && p != nil && p.ix.CreatedAt.Equal(ix.CreatedAt)
	machineOK := p != nil && s.canonical(p.route.machineAt()) == s.canonical(machine)
	s.fleet.mu.Unlock()
	if !bound || !machineOK {
		return false
	}
	releaseMainDrain := s.relays.reserveDrain(main) // hold Main until the occurrence-bound switch commits
	// Durable enqueue first; a persistence failure leaves the route intact and closes the card unanswered.
	retry := msg
	retry.clearAttemptState()
	if _, err := s.queueRelayDurable(main, retry); err != nil {
		releaseMainDrain()
		s.workEvent(ix.MachineID, ix.SessionID, "ask_reviewer_gone_fallback_failed", map[string]any{"id": ix.ID, "to": main})
		// Bind the dismiss to this exact occurrence so a same-ID newer card is not dismissed.
		_ = s.resolveRememberedOccurrence(ix, proto.Resolution{Dismiss: true, Reason: "internal_reviewer_unavailable"})
		return false
	}
	if goneFallbackAfterEnqueue != nil {
		goneFallbackAfterEnqueue()
	}
	mainMachine := s.canonical(cfg.mainRouteMachine())
	s.fleet.mu.Lock()
	now = goneReviewerNow() // re-read the clock immediately before the second check
	p = s.fleet.interactions[msg.Card]
	// Re-verify occurrence, CURRENT expiry, reviewer rung and machine; the wake check binds routedAt/held.
	if p == nil || p.route == nil || p.claimed || p.told || !p.ix.CreatedAt.Equal(ix.CreatedAt) || !now.Before(p.ix.ExpiresAt) || p.route.at() != goneID || !msg.pendingCardWakeAt(p, goneID, now) || s.canonical(p.route.machineAt()) != s.canonical(machine) {
		s.fleet.mu.Unlock()
		s.rollbackQueuedRelay(main, retry) // switch failed: remove the not-yet-exposed replacement
		releaseMainDrain()
		return false
	}
	rout := p.route
	rout.ladder = []string{main}
	// Reset per-rung machines too: a stale machines[0] naming the gone reviewer would keep waking it.
	rout.machines = []string{mainMachine}
	rout.step = 0
	rout.machine = mainMachine
	rout.delivered, rout.wakeInFlight = false, false
	s.fleet.mu.Unlock()
	releaseMainDrain()
	s.workEvent(ix.MachineID, ix.SessionID, "ask_reviewer_gone_fallback_main", map[string]any{"id": ix.ID, "from": goneID, "to": main})
	return true
}

// goneReviewerNow is the clock fallback uses; tests advance it to make the post-enqueue expiry recheck deterministic.
var goneReviewerNow = func() time.Time { return time.Now().UTC() }

// goneFallbackOutcome classifies a terminal-path fallback attempt. committed means the replacement is durably queued;
// retryable means a transient failure (durable write) that must keep the old head for another pass; terminal means a
// definitive resolution (no independent reviewer / card gone) after which retiring the head is safe.
type goneFallbackOutcome struct {
	dst, machine string
	committed    bool
	retryable    bool
	terminal     bool
}

// fallbackGoneCardReviewerCurrent is the drain terminal-path recovery for a CARD relay whose reviewer rung is gone or
func (s *Service) fallbackGoneCardReviewerCurrent(ctx context.Context, machine, goneID string, msg relayMsg) (string, string, bool) {
	o := s.fallbackGoneCardReviewerCurrentOutcome(ctx, machine, goneID, msg)
	return o.dst, o.machine, o.committed
}

// fallbackGoneCardReviewerCurrentOutcome is the richer form the drain uses to decide whether the old head leaves.
func (s *Service) fallbackGoneCardReviewerCurrentOutcome(ctx context.Context, machine, goneID string, msg relayMsg) goneFallbackOutcome {
	if msg.Card == "" || goneID == "" {
		return goneFallbackOutcome{}
	}
	cfg := s.settings(ctx)
	main := cfg.Main
	if main == "" {
		return goneFallbackOutcome{}
	}
	ix, exists := s.pendingIx(msg.Card)
	if !exists { // the card already answered/resolved: nothing to recover
		return goneFallbackOutcome{terminal: true}
	}
	// Sample the ownership generation BEFORE resolving ownership: cardRouteDecisionFor can run autoLinkTodos,
	// which bumps the generation. Sampling afterwards would make the pre-commit compare tautological and commit
	// a stale decision against the new ownership.
	gen := s.cardOwnershipGenNow()
	decision := s.cardRouteDecisionFor(ctx, ix)
	if goneCurrentDecisionHook != nil {
		goneCurrentDecisionHook()
	}
	dst, dstMachine := main, s.canonical(cfg.mainRouteMachine())
	var todoID string
	if decision.ownership == cardpolicy.OwnershipSupervised && decision.target != "" && decision.target != ix.SessionID && decision.target != goneID {
		dst = decision.target
		todoID = openReviewID(decision.todo, decision.found)
		dstMachine = s.canonical(s.conversationMachine(ctx, dst, ""))
		if dstMachine == "" {
			dstMachine = s.canonical(cfg.MachineID)
		}
	}
	if dst == goneID { // the only supervisor still naming the retired rung: conservative Main
		dst, dstMachine = main, s.canonical(cfg.mainRouteMachine())
	}
	// Never fall back to the card's own session: prefer the independent BackgroundSupervisor; with none, the locked
	// occurrence check closes the card unanswered and retires the head rather than self-approve. The close is deferred
	// until the failed wake is proven to bind the live occurrence (a same-ID newer card must not be dismissed).
	if dst == ix.SessionID {
		if bg, bgMachine, ok := s.independentBackgroundDest(ctx, cfg, ix, goneID); ok {
			dst, dstMachine = bg, bgMachine
		}
	}
	if dst == "" || dst == goneID {
		return goneFallbackOutcome{}
	}
	release := s.relays.reserveDrain(dst) // block prune/selection until the atomic switch commits
	defer release()
	retry := msg
	retry.clearAttemptState()
	b := &s.relays
	b.mu.Lock()
	relayUnlocked := false
	defer func() {
		if !relayUnlocked {
			b.mu.Unlock()
		}
	}()
	if !s.relayLocked(ctx) {
		return goneFallbackOutcome{retryable: true}
	}
	now := goneReviewerNow()
	s.fleet.mu.Lock()
	p := s.fleet.interactions[msg.Card]
	if p == nil || p.claimed || p.route == nil || !p.ix.CreatedAt.Equal(ix.CreatedAt) {
		s.fleet.mu.Unlock()
		return goneFallbackOutcome{}
	}
	cur := p.route.at()
	wantMachine := s.canonical(machine)
	if cur == goneID && s.canonical(p.route.machineAt()) != wantMachine {
		s.fleet.mu.Unlock()
		return goneFallbackOutcome{retryable: true}
	}
	if s.fleet.cardOwnershipGen.Load() != gen { // every terminal branch rechecks ownership under fleet.mu
		s.fleet.mu.Unlock()
		return goneFallbackOutcome{retryable: true}
	}
	// Capture the exact route instance and its full value before mutating so a failed durable write can restore the
	// complete structure (todo, machine, ladder, timestamps, flags) without touching a same-ID newer occurrence.
	routePtr, routeCreatedAt, savedRoute := p.route, p.ix.CreatedAt, *p.route
	target, targetMachine := dst, dstMachine
	if cur != "" && cur != goneID {
		// A concurrent transfer/migration already moved the rung: the live route is current ownership.
		target, targetMachine = cur, p.route.machineAt()
		if targetMachine == "" {
			targetMachine = s.canonical(cfg.mainRouteMachine())
		}
	}
	if target == goneID || target == ix.SessionID {
		selfClose := target == ix.SessionID
		if selfClose && (msg.CardCreatedAt.IsZero() || !p.ix.CreatedAt.Equal(msg.CardCreatedAt) || !msg.pendingCardWakeAt(p, cur, now)) {
			// A zero/unbound identity or stale wake retires only the old head; never dismiss a replacement card.
			s.fleet.mu.Unlock()
			return goneFallbackOutcome{}
		}
		s.fleet.mu.Unlock()
		if selfClose {
			// Close off the relay lock: resolution takes fleet/store locks and must not nest under r.mu.
			b.mu.Unlock()
			relayUnlocked = true
			_ = s.resolveRememberedOccurrence(ix, proto.Resolution{Dismiss: true, Reason: "internal_reviewer_unavailable"})
			return goneFallbackOutcome{terminal: true}
		}
		return goneFallbackOutcome{}
	}
	movedRoute := false
	switch {
	case cur == goneID:
		if s.fleet.cardOwnershipGen.Load() != gen {
			// Ownership moved during resolution: keep the old head and retry against the new generation rather than
			// dropping the wake.
			s.fleet.mu.Unlock()
			return goneFallbackOutcome{retryable: true}
		}
		if !msg.pendingCardWakeAt(p, goneID, now) {
			s.fleet.mu.Unlock()
			return goneFallbackOutcome{}
		}
		moveRouteRung(p.route, target, targetMachine)
		if todoID != "" {
			p.route.todo = todoID // bind the current task so a later transfer revokes this reviewer
		}
		movedRoute = true
	case cur == "":
		moveRouteRung(p.route, target, targetMachine)
		if todoID != "" {
			p.route.todo = todoID
		}
		movedRoute = true
	}
	s.fleet.mu.Unlock()
	id := relayMsgID(target, retry)
	if slices.ContainsFunc(b.st.Queue[target], func(m relayMsg) bool { return relayMsgID(target, m) == id }) {
		return goneFallbackOutcome{dst: target, machine: targetMachine, committed: true} // the migration already placed the copy
	}
	prev, had := b.st.Queue[target], len(b.st.Queue[target]) > 0
	b.st.Queue[target] = append(prev, retry)
	if err := s.saveRelayLocked(); err != nil {
		if had {
			b.st.Queue[target] = prev
		} else {
			delete(b.st.Queue, target)
		}
		if movedRoute { // durable write failed: restore the full route only if this exact instance still holds our rung
			s.fleet.mu.Lock()
			if pp := s.fleet.interactions[msg.Card]; pp != nil && pp.route == routePtr && pp.ix.CreatedAt.Equal(routeCreatedAt) && pp.route.at() == target {
				*pp.route = savedRoute
			}
			s.fleet.mu.Unlock()
		}
		// The replacement was NOT durably committed: report retryable so the drain keeps the old head.
		return goneFallbackOutcome{dst: target, machine: targetMachine, retryable: true}
	}
	s.workEvent(ix.MachineID, ix.SessionID, "ask_reviewer_gone_fallback_current", map[string]any{"id": ix.ID, "from": goneID, "to": target})
	return goneFallbackOutcome{dst: target, machine: targetMachine, committed: true}
}

// goneFallbackAfterEnqueue and goneSyncRoutesHook are test barriers in the enqueue->switch / sync windows.
var goneFallbackAfterEnqueue func()
var goneSyncRoutesHook func()

// goneDestResolvedHook is a test barrier after off-lock destination resolution and before the migration commit lock.
var goneDestResolvedHook func()

// goneCurrentDecisionHook is a test barrier right after the terminal fallback's ownership parse, so a test can move
// the ownership generation during resolution and prove the pre-sampled generation invalidates the commit.
var goneCurrentDecisionHook func()

// goneAnnounceAfterRoute is a test barrier after the route rung is assigned and fleet unlocked, before durable enqueue.
var goneAnnounceAfterRoute func()

// rollbackQueuedRelay removes a durably enqueued replacement whose route switch did not commit.
func (s *Service) rollbackQueuedRelay(to string, msg relayMsg) {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	q := b.st.Queue[to]
	id := relayMsgID(to, msg)
	kept := q[:0]
	for _, m := range q {
		if relayMsgID(to, m) != id {
			kept = append(kept, m)
		}
	}
	b.st.Queue[to] = kept
	if len(kept) == 0 {
		delete(b.st.Queue, to)
	}
	_ = s.saveRelayLocked()
}

// goneCardOccurrence pins the deferred instance (card ids recur across occurrences; At+CreatedAt identify it; routed picks held vs routedAt).
type goneCardOccurrence struct {
	sampled   bool
	card      string
	at        time.Time
	routed    bool
	createdAt time.Time
}

// matches reports whether p is still this same occurrence bound to the old rung.
func (o goneCardOccurrence) matches(p *pending) bool {
	if o.card == "" || p == nil || p.route == nil || !p.ix.CreatedAt.Equal(o.createdAt) {
		return false
	}
	if o.routed {
		return p.route.held.Equal(o.at)
	}
	return p.route.routedAt.Equal(o.at)
}

// moveRouteRung puts a route on one new rung; routedAt/held stay so the migrated relay's At still binds.
func moveRouteRung(r *askRoute, to, machine string) {
	r.ladder = []string{to}
	r.machines = []string{machine}
	r.step = 0
	r.machine = machine
	r.delivered, r.wakeInFlight = false, false
}

// bumpCardOwnershipGen advances the monotonic ownership generation under fleet.mu. Lock order is routingMu -> fleet.mu.
func (s *Service) bumpCardOwnershipGen() {
	s.fleet.mu.Lock()
	s.fleet.cardOwnershipGen.Add(1)
	s.fleet.mu.Unlock()
}

// cardOwnershipGenNow reads the ownership generation.
func (s *Service) cardOwnershipGenNow() uint64 { return s.fleet.cardOwnershipGen.Load() }

// repointGoneOccurrenceRoute repoints the sampled occurrence when it no longer defers and sync excluded it; caller may hold r.mu.
func (s *Service) repointGoneOccurrenceRoute(old, dst, dstMachine string, o goneCardOccurrence) bool {
	return s.repointGoneOccurrenceRouteChecked(old, dst, dstMachine, o, 0, false)
}

// repointGoneOccurrenceRouteGen additionally rejects the repoint when ownership generation moved after resolution.
func (s *Service) repointGoneOccurrenceRouteGen(old, dst, dstMachine string, o goneCardOccurrence, gen uint64) bool {
	return s.repointGoneOccurrenceRouteChecked(old, dst, dstMachine, o, gen, true)
}
func (s *Service) repointGoneOccurrenceRouteChecked(old, dst, dstMachine string, o goneCardOccurrence, gen uint64, checkGen bool) bool {
	if o.card == "" || old == "" || dst == "" || old == dst {
		return false
	}
	main := s.settings(context.Background()).Main
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	if checkGen && s.fleet.cardOwnershipGen.Load() != gen {
		return false
	}
	p := s.fleet.interactions[o.card]
	if p == nil || p.claimed || p.route == nil || p.ix.SessionID == main || p.route.at() != old || !o.matches(p) {
		return false
	}
	if dst == p.ix.SessionID {
		return false // never repoint a card back to its own session
	}
	moveRouteRung(p.route, dst, dstMachine)
	return true
}
func (s *Service) goneBlockedOccurrenceCreatedAt(old string, msg relayMsg) (time.Time, bool) {
	if msg.Card == "" || old == "" || msg.CardCreatedAt.IsZero() {
		return time.Time{}, false
	}
	wantCreated := msg.CardCreatedAt.UTC()
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	p := s.fleet.interactions[msg.Card]
	if p == nil || p.route == nil || p.route.at() != old || !p.ix.CreatedAt.UTC().Equal(wantCreated) {
		return time.Time{}, false
	}
	o := goneCardOccurrence{card: msg.Card, at: msg.At, routed: msg.CardRouted, createdAt: wantCreated}
	if !o.matches(p) {
		return time.Time{}, false
	}
	return wantCreated, true
}

// migrateCardRouteForMsgLocked moves one migrated card relay's live route old->dst for its exact occurrence. Caller holds
func (s *Service) migrateCardRouteForMsgLocked(old, dst, machine string, msg relayMsg, gen uint64) bool {
	return s.migrateCardRouteForMsgOwnedLocked(old, dst, machine, "", msg, gen, "")
}

// migrateCardRouteForMsgOwnedLocked additionally binds the route to todoID (the current owning task for the new rung)
// and refuses a destination equal to the card's own session so a Main-origin card can never self-approve. interim is the
// early-sync fallback rung the route may already sit on after a gen-retry (the migration's `to`); any OTHER current rung
// (e.g. an askTick escalation) is a concurrent owner move and must not be clobbered.
func (s *Service) migrateCardRouteForMsgOwnedLocked(old, dst, machine, todoID string, msg relayMsg, gen uint64, interim string) bool {
	if msg.Card == "" || old == "" || dst == "" || old == dst {
		return true
	}
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	if s.fleet.cardOwnershipGen.Load() != gen {
		return false
	}
	p := s.fleet.interactions[msg.Card]
	if p == nil || p.claimed || p.route == nil {
		return true // no live route to move; the durable queue entry still delivers
	}
	if dst == p.ix.SessionID {
		return false // never make the card's own session its reviewer
	}
	if p.route.at() == dst {
		if todoID != "" {
			p.route.todo = todoID
		}
		return true // an earlier sync/repoint already placed it at the resolved destination
	}
	o := goneCardOccurrence{card: msg.Card, at: msg.At, routed: msg.CardRouted, createdAt: cmp.Or(msg.CardCreatedAt, p.ix.CreatedAt)}
	if !o.matches(p) {
		return false
	}
	cur := p.route.at()
	if cur != old && cur != interim {
		return false // a concurrent tick/owner advanced the rung elsewhere; retry against current ownership
	}
	// The generation guard above proves no ownership change raced this resolution. When cur==interim the route is on
	// the early-sync fallback rung after a gen-retry re-resolved a different owner; move it to the SAME dst as the queue
	// copy so route and queue converge.
	moveRouteRung(p.route, dst, machine)
	if todoID != "" {
		p.route.todo = todoID
	}
	return true
}

// goneDestEffective normalizes a resolved destination: an empty or retired-old result falls back to Main so a migration
// never leaves a relay without a rung. blocked marks a card whose only resolved reviewer is its own session; it must
// not be re-routed to itself and the caller fails closed instead.
func goneDestEffective(old, main, mainMachine string, d goneDest) goneDest {
	if d.blocked {
		return d
	}
	dst, machine := d.to, d.machine
	if dst == "" || dst == old {
		dst, machine = main, mainMachine
	}
	if machine == "" {
		machine = mainMachine
	}
	return goneDest{to: dst, machine: machine, todo: d.todo, createdAt: d.createdAt, blocked: d.blocked}
}

// goneDest is a migrated relay's re-resolved destination rung and canonical machine. todo is the current owning task
// for that rung; blocked means no independent reviewer exists and the card must not self-approve. createdAt pins the
// exact card occurrence the decision applies to so a same-ID newer occurrence is never closed.
type goneDest struct {
	to, machine, todo string
	createdAt         time.Time
	blocked           bool
}

// independentBackgroundDest resolves the configured BackgroundSupervisor as the independent reviewer for a Main-raised
// card, returning its canonical machine. It is the fail-closed alternative to routing a card back to its own session.
// exclude names a reviewer that just failed with session_not_found: it must not be reselected even inside the grace
// window.
func (s *Service) independentBackgroundDest(ctx context.Context, cfg Settings, ix proto.Interaction, exclude ...string) (string, string, bool) {
	bg := cfg.BackgroundSupervisor
	if bg == "" || bg == cfg.Main || bg == ix.SessionID || !s.backgroundReviewerAvailable(ctx, cfg, bg) {
		return "", "", false
	}
	for _, ex := range exclude {
		if bg == ex {
			return "", "", false
		}
	}
	machine := s.canonical(cmp.Or(cfg.BackgroundSupervisorMachineID, cfg.MachineID))
	if machine == "" {
		machine = s.canonical(cfg.MachineID)
	}
	return bg, machine, true
}

// goneCardDestinations re-resolves card ids against CURRENT ownership off-lock before migration: a card that gained a supervised task follows its new supervisor; standalone/unknown keep fallback.
func (s *Service) goneCardDestinations(ctx context.Context, fallback, exclude string, cards []string) map[string]goneDest {
	out := map[string]goneDest{}
	if fallback == "" {
		return out
	}
	mainMachine := s.canonical(s.settings(ctx).mainRouteMachine())
	cfg := s.settings(ctx)
	for _, cardID := range cards {
		if _, ok := out[cardID]; ok {
			continue
		}
		dst, machine := fallback, mainMachine
		var todo string
		var createdAt time.Time
		if ix, ok := s.pendingIx(cardID); ok {
			createdAt = ix.CreatedAt
			d := s.cardRouteDecisionFor(ctx, ix)
			todo = openReviewID(d.todo, d.found)
			if d.ownership == cardpolicy.OwnershipSupervised && d.target != "" && d.target != ix.SessionID && d.target != fallback {
				dst = d.target
				machine = s.canonical(s.conversationMachine(ctx, dst, ""))
				if machine == "" {
					machine = s.canonical(cfg.MachineID)
				}
			}
			// Never migrate a card back to its own session: a Main-raised card resolved to Main must go to
			// the independent BackgroundSupervisor; with none, mark blocked so the caller closes it unanswered.
			if dst == ix.SessionID {
				if bg, bgMachine, ok := s.independentBackgroundDest(ctx, cfg, ix, exclude); ok {
					dst, machine, todo = bg, bgMachine, ""
				} else {
					out[cardID] = goneDest{blocked: true, todo: todo, createdAt: createdAt}
					continue
				}
			}
		}
		out[cardID] = goneDest{to: dst, machine: machine, todo: todo, createdAt: createdAt}
	}
	return out
}

// relocateQueuedRelay moves exactly msg (by relayMsgID) from from's queue to to's after a late repoint; false if a concurrent migration already moved it (no duplicate append) or the durable save failed (in-memory mutation rolled back).
func (s *Service) relocateQueuedRelay(from, to string, msg relayMsg) bool {
	if from == "" || to == "" || from == to {
		return false
	}
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	id := relayMsgID(from, msg)
	q := b.st.Queue[from]
	idx := slices.IndexFunc(q, func(m relayMsg) bool { return relayMsgID(from, m) == id })
	if idx < 0 {
		return false
	}
	moved := q[idx]
	b.st.Queue[from] = append(q[:idx], q[idx+1:]...)
	if len(b.st.Queue[from]) == 0 {
		delete(b.st.Queue, from)
	}
	toID := relayMsgID(to, moved)
	appended := false
	if !slices.ContainsFunc(b.st.Queue[to], func(m relayMsg) bool { return relayMsgID(to, m) == toID }) {
		b.st.Queue[to] = append(b.st.Queue[to], moved)
		appended = true
	}
	if err := s.saveRelayLocked(); err != nil {
		// Durable write failed: undo both in-memory moves so the caller keeps the wake on the live rung.
		if appended {
			tq := b.st.Queue[to]
			if ti := slices.IndexFunc(tq, func(m relayMsg) bool { return relayMsgID(to, m) == toID }); ti >= 0 {
				b.st.Queue[to] = append(tq[:ti], tq[ti+1:]...)
				if len(b.st.Queue[to]) == 0 {
					delete(b.st.Queue, to)
				}
			}
		}
		sq := b.st.Queue[from]
		restored := append(sq, relayMsg{})
		copy(restored[idx+1:], restored[idx:])
		restored[idx] = moved
		b.st.Queue[from] = restored
		return false
	}
	return true
}

// syncGoneBackgroundCardRoutes repoints routes naming gone old to to (usually Main) with migration; only standalone Inbox cards move; except is the exact deferred occurrence.
func (s *Service) syncGoneBackgroundCardRoutes(old, to string, except ...goneCardOccurrence) int {
	if old == "" || to == "" || old == to {
		return 0
	}
	if goneSyncRoutesHook != nil {
		goneSyncRoutesHook()
	}
	ctx := context.Background()
	cfg := s.settings(ctx)
	mainMachine := s.canonical(cfg.mainRouteMachine())
	type candidate struct {
		id        string
		createdAt time.Time
	}
	var candidates []candidate
	s.fleet.mu.Lock()
	for id, p := range s.fleet.interactions {
		if len(except) == 1 && except[0].card == id && except[0].matches(p) {
			continue // the exact deferred instance is owned by its drain / the migration step
		}
		if p == nil || p.claimed || p.route == nil || p.route.at() != old || p.ix.SessionID == cfg.Main {
			continue
		}
		candidates = append(candidates, candidate{id: id, createdAt: p.ix.CreatedAt})
	}
	s.fleet.mu.Unlock()
	moved := 0
	for _, c := range candidates {
		ix, ok := s.pendingIx(c.id)
		if !ok || ix.SessionID == cfg.Main {
			continue
		}
		if s.cardOwnershipForCard(ctx, ix) != cardpolicy.OwnershipStandalone {
			continue
		}
		inbox, known := s.inboxOrigin(ctx, ix.MachineID, ix.SessionID)
		if !known || !inbox {
			continue
		}
		s.fleet.mu.Lock()
		p := s.fleet.interactions[c.id]
		if p == nil || p.claimed || p.route == nil || p.route.at() != old || !p.ix.CreatedAt.Equal(c.createdAt) {
			s.fleet.mu.Unlock()
			continue
		}
		moveRouteRung(p.route, to, mainMachine)
		s.fleet.mu.Unlock()
		moved++
	}
	if moved > 0 {
		s.logf("supervise: repointed %d pending card route(s) from gone background %s to %s", moved, short(old), short(to))
	}
	return moved
}

func scheduleTodoOpen(t Todo) bool {
	v := t.Supervision
	return taskOpen(t) && (v == nil || v.State != reviewAccepted && v.State != reviewCancelled)
}

// scheduleFailureTarget resolves who handles a failed scheduled run instead of pushing it to the owner.
func (s *Service) scheduleFailureTarget(ctx context.Context, t schedule.Task) (string, bool) {
	cfg := s.settings(ctx)
	if t.TodoID != "" {
		if td, ok := s.todoNow(t.TodoID); ok && scheduleTodoOpen(td) && supervisorOf(td) != "" {
			return supervisorOf(td), true // match the radar row's linked-to-do owner exactly
		}
	}
	if t.SessionID != "" {
		if machine := cmp.Or(t.MachineID, cfg.MachineID); machine != "" {
			if td, ok := s.todoOfSession(ctx, s.canonical(machine), t.SessionID); ok && td.Supervision != nil && scheduleTodoOpen(td) {
				if sup := s.effectiveSupervisor(ctx, cfg, td); sup != "" {
					return sup, true
				}
			}
		}
		if t.SessionID == cfg.Main || s.supervisionRoleOf(ctx, t.SessionID).IsLeader() {
			return t.SessionID, true
		}
	}
	return cfg.Main, cfg.Main != ""
}

// handNonOwnerCard gives an internal decision an accountable reviewer and durable delivery; the pending interaction
func (s *Service) handNonOwnerCard(ix proto.Interaction) bool {
	// Preserve the private ("Just me") permission's App-only boundary: not supervisor-readable nor another surface's alert.
	if ix.Private && !secretOrForm(ix) && ix.Kind == proto.IxPermission && s.inputCardSource(ix, false) == cardAgentPermission {
		return s.showPrivateCard(ix)
	}
	// A private internal ask_user cannot go to a supervisor or fall through as an untagged category-0 owner push.
	if ix.Private && ix.ToolName == "ask_user" && questionOwnerSource(ix) == "" && !ix.DecisionClass.Valid() {
		s.workEvent(ix.MachineID, ix.SessionID, "ask_internal_unavailable", map[string]any{"id": ix.ID, "source": cardAskUser, "reason": "private_turn"})
		_ = s.resolveRemembered(ix.ID, proto.Resolution{Dismiss: true, Reason: "internal_private_unavailable"}, false)
		return true
	}
	if s.ownerKeepsAgentCard(context.Background(), ix) {
		return false // the owner answers their Agents' cards themselves (ask_owner.go); private cards kept their boundary above
	}
	if ownerAuthLinkQuestion(ix) || hubCardSource(ix) == cardDeviceControl {
		return false // external login links go to the owner; device_control is routed exclusively by routeDeviceControlCard
	}
	if !s.internalCard(ix) {
		return false
	}
	src := s.inputCardSource(ix, false)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cfg := s.settings(ctx)
	unattended, turnErr := s.unattendedAssistantPermission(ctx, ix)
	if turnErr != nil && !s.supervisorConversation(ctx, ix.SessionID) {
		s.workEvent(ix.MachineID, ix.SessionID, "ask_internal_unavailable", map[string]any{"id": ix.ID, "source": src, "reason": "turn_unavailable"})
		_ = s.resolveRemembered(ix.ID, proto.Resolution{Dismiss: true, Reason: "internal_turn_unavailable"}, false)
		return true
	}
	// Keep the explicit bot write-approval route; supervising read-only approvals use the same accountable internal route.
	if src == cardAgentPermission && !s.supervisorConversation(ctx, ix.SessionID) && !unattended && ix.Kind == proto.IxPermission && s.nonMainAssistantPermission(ctx, ix) && s.larkModule().AskWanted(ctx, ix) {
		s.showInteractiveOwnerPermission(ix)
		return true
	}
	// Interactive side-chat approvals stay immediately owner-answerable (#17771) without a reviewer or phone push, also a
	// conversation this manager started that no computer lists yet, whatever its folder (#20844)
	if src == cardAgentPermission && ix.Kind == proto.IxPermission && !s.supervisorConversation(ctx, ix.SessionID) && !unattended {
		if c, err := s.assistantConversation(ctx, ix.SessionID); err == nil && c.Assistant || err != nil && s.startedAssistantOn(ctx, ix.MachineID, ix.SessionID) {
			s.showInteractiveOwnerPermission(ix)
			return true
		}
	}
	// The owner started the supervising turn: its approval is theirs at once in-app without a push (#18719, #20947).
	if s.supervisorConversation(ctx, ix.SessionID) && s.ownerStartedSupervisorPermission(ctx, ix) {
		s.showInteractiveOwnerPermission(ix)
		return true
	}
	if s.wasEscalated(ctx, ix) {
		return false
	}
	var to, home string
	var now time.Time
	var shown proto.Interaction
	for attempt := 0; attempt < handDispatchGenAttempts; attempt++ {
		gen := s.cardOwnershipGenNow()
		route := s.cardRouteDecisionFor(ctx, ix)
		resolvedTo, resolvedHome := s.internalReviewerFor(ctx, ix, route)
		if resolvedTo == "" || resolvedHome == "" || resolvedTo == ix.SessionID {
			if managerOwnedQuestion(ix) {
				return false
			}
			return s.closeUnavailableInternalReviewer(ix, src, resolvedTo, resolvedHome)
		}
		standalone := route.standalone
		todo := ""
		if !s.supervisorConversation(ctx, ix.SessionID) {
			todo = openReviewID(route.todo, route.found)
		}
		s.fleet.mu.Lock()
		p := s.fleet.interactions[ix.ID]
		if p == nil || p.claimed || p.told || !p.ix.CreatedAt.Equal(ix.CreatedAt) {
			s.fleet.mu.Unlock()
			return true // a stale internal announcement must never fall through to an owner push
		}
		if p.route != nil {
			s.fleet.mu.Unlock()
			return true
		}
		if s.fleet.cardOwnershipGen.Load() != gen {
			s.fleet.mu.Unlock()
			continue // ownership moved during resolution: recompute the reviewer and task binding
		}
		now = time.Now()
		until := ix.ExpiresAt // a question takes the hold below too: askTick never releases a hold ending with the card
		ownPermission := s.supervisorConversation(ctx, ix.SessionID) && src == cardAgentPermission && ix.Kind == proto.IxPermission
		if ownPermission || ix.Kind == proto.IxQuestion || src == cardConfirmOutbound || standalone && src == cardAgentPermission && !s.supervisorConversation(ctx, ix.SessionID) && !unattended {
			remaining := ix.ExpiresAt.Sub(now)
			if remaining <= 2*superviseTick {
				p.ix.Delegating = false
				shown = p.ix
				s.fleet.mu.Unlock()
				s.show(shown)
				return true
			}
			until = now.Add(min(askHoldFor, remaining/2))
		}
		p.route = &askRoute{todo: todo, machine: resolvedHome, ladder: []string{resolvedTo}, routedAt: now, since: now, held: now, standaloneUntil: until}
		p.ix.Delegating = true
		shown = p.ix
		to, home = resolvedTo, resolvedHome
		s.fleet.mu.Unlock()
		break
	}
	if to == "" { // every attempt raced an ownership move; reconcile later
		return true
	}
	s.show(shown)
	if v, suppressed := s.cardBurstTracker().ShouldSuppressNotification(ix.ID); suppressed {
		s.noteCardBurstCoalesced(ix, v, "nonowner_route")
		return true
	}
	data := prompts.RoutedCard{Language: string(s.lang(ctx))}
	if src == cardConfirmOutbound {
		data.Target = s.outboundCardTarget(ctx, ix, cfg.Main)
	}
	msg := routedCardRelay(ix, src, now, data)
	if goneAnnounceAfterRoute != nil {
		goneAnnounceAfterRoute()
	}
	// One r.mu acquisition checks the live rung, appends to it and persists once: no enqueue->relocate gap for the sweep.
	if cur, curMachine, ok := s.enqueueCardRelayLive(to, home, msg); ok {
		s.drainAfter(curMachine, cur, 0)
		s.publish(ctx)
	} else {
		s.workEvent(ix.MachineID, ix.SessionID, "ask_internal_delivery_failed", map[string]any{"id": ix.ID, "to": to, "reason": "queue_not_durable"})
		_ = s.resolveRemembered(ix.ID, proto.Resolution{Dismiss: true, Reason: "internal_queue_unavailable"}, false)
	}
	s.workEvent(ix.MachineID, ix.SessionID, "ask_routed_nonowner", map[string]any{"to": to, "source": src, "kind": ix.Kind, "id": ix.ID})
	return true
}

// closeUnavailableInternalReviewer fails closed when no reviewer exists or the only candidate is the card's own
func (s *Service) closeUnavailableInternalReviewer(ix proto.Interaction, src, to, home string) bool {
	reason := ""
	switch {
	case to != "" && to == ix.SessionID:
		reason = "reviewer_self"
	case to == "" || home == "":
		reason = "reviewer_unavailable"
	default:
		return false
	}
	if src == cardAgentQuestion && ix.ToolName != "ask_user" {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if !s.internalAgentReviewExpected(ctx, ix) {
			return false
		}
		return s.holdUnroutedInternalAgentCard(ix, reason)
	}
	s.workEvent(ix.MachineID, ix.SessionID, "ask_internal_unavailable", map[string]any{"id": ix.ID, "source": src, "reason": reason})
	_ = s.resolveRemembered(ix.ID, proto.Resolution{Dismiss: true, Reason: "internal_reviewer_unavailable"}, false)
	return true
}

// internalAgentReviewExpected reports an Assistant install or open supervised task; pre-Assistant/manual machines keep owner fallback.
func (s *Service) internalAgentReviewExpected(ctx context.Context, ix proto.Interaction) bool {
	cfg := s.settings(ctx)
	if cfg.Main != "" || cfg.BackgroundSupervisor != "" || len(s.supervisors(ctx).ActiveIDs(ctx)) > 0 {
		return true
	}
	return s.openTaskSupervises(ctx, ix)
}

// managerOwnedQuestion identifies manager work/review/tool-loop question cards that keep the owner lifecycle without a reviewer.
func managerOwnedQuestion(ix proto.Interaction) bool {
	return cardpolicy.ManagerOwnedQuestion(string(ix.Kind), ix.ToolName)
}

// unroutedInternalAgentCard reports a non-six-class Agent card that must not fall back to an owner push when its route is unavailable.
func (s *Service) unroutedInternalAgentCard(ix proto.Interaction) bool {
	if managerOwnedQuestion(ix) || ownerAuthLinkQuestion(ix) {
		return false // an external sign-in link is the owner's to open, so it goes to the owner (ask_route.go)
	}
	source := s.inputCardSource(ix, false)
	switch source {
	case cardAgentPermission, cardAgentQuestion, cardDeviceControl:
		return s.internalCard(ix)
	case cardAgentPlan:
		return !secretOrForm(ix) && !ix.Private && !ix.OutwardWrite && !ix.DecisionClass.Valid() && !ix.OwnerProposal && ix.ApprovalBatchID == "" && userApproval(ix) == ""
	default:
		return false
	}
}

// showInteractiveOwnerPermission shows an owner-present interactive Assistant permission with Allow/Deny immediately
func (s *Service) showInteractiveOwnerPermission(ix proto.Interaction) {
	s.fleet.mu.Lock()
	p := s.fleet.interactions[ix.ID]
	if p == nil || p.claimed || p.told || !p.ix.CreatedAt.Equal(ix.CreatedAt) {
		s.fleet.mu.Unlock()
		return
	}
	p.route, p.ix.Delegating = nil, false
	shown := p.ix
	s.fleet.mu.Unlock()
	shown = s.tellApps(shown)
	if s.directoryHiddenSession(shown.MachineID, shown.SessionID) {
		return
	}
	if s.quietSession(shown.MachineID, shown.SessionID) {
		go s.InteractionRaised(context.Background(), InteractionRaised{Interaction: shown})
		return
	}
	s.tellUser(shown, false)
}

// outboundCardTarget reads the bound address and open to-do metadata for an internal review.
func (s *Service) outboundCardTarget(ctx context.Context, ix proto.Interaction, main string) prompts.OutboundCardTarget {
	var address struct {
		Machine   string `json:"machine"`
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(ix.ToolInput, &address); err != nil || address.Machine == "" || address.SessionID == "" {
		return prompts.OutboundCardTarget{}
	}
	target := prompts.OutboundCardTarget{Machine: address.Machine, SessionID: address.SessionID}
	todo, open := s.openTodoOfAgent(s.canonical(address.Machine), address.SessionID)
	if !open {
		return target
	}
	if space, known := s.selfSpace(ctx, todo.Origin); !known || s.trackPolicy(ctx, space).ConfirmOutbound {
		return target
	}
	supervisor := supervisorOf(todo)
	target.TodoID = todo.ID
	target.CallerOwnsOrSupervises = ix.SessionID != "" && (todo.Origin == ix.SessionID || supervisor == ix.SessionID)
	target.MainOwnsOrSupervises = main != "" && (todo.Origin == main || supervisor == main)
	return target
}
func routedCardRelay(ix proto.Interaction, src string, now time.Time, data prompts.RoutedCard) relayMsg {
	msg := relayMsg{From: src, FromTitle: cmp.Or(ix.SessionTitle, ix.ToolName, src), Tool: src, At: now.UTC(), Internal: true, Card: ix.ID, CardCreatedAt: ix.CreatedAt.UTC(), CardRouted: data.Supervisory}
	data.Source, data.Kind, data.Tool = src, ix.Kind, ix.ToolName
	data.InteractionID, data.Machine, data.SessionID = ix.ID, ix.MachineID, ix.SessionID
	data.ConfirmOutbound = src == cardConfirmOutbound
	if !data.ConfirmOutbound {
		data.Ask = clip(oneLine(noticeAsk(ix)), 300)
	}
	data.Answer = !data.Supervisory && msg.standalonePermission()
	data.Approval = ix.Kind == proto.IxPermission || ix.Kind == proto.IxPlan
	msg.Text = prompts.RenderRoutedCard(data)
	return msg
}

var errStandalonePermissionStale = errors.New("the main conversation no longer holds this permission")

func (msg relayMsg) standalonePermission() bool {
	return msg.Card != "" && cardpolicy.StandalonePermissionTool(msg.Tool)
}

// liveRouteRung returns the card's current route rung and canonical machine under the fleet lock.
func (s *Service) liveRouteRung(cardID string) (string, string) {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	p := s.fleet.interactions[cardID]
	if p == nil || p.route == nil {
		return "", ""
	}
	return p.route.at(), p.route.machineAt()
}

// enqueueCardRelayLive enqueues a freshly routed card relay and reconciles it to the route's CURRENT rung in one r.mu
func (s *Service) enqueueCardRelayLive(to, homeMachine string, msg relayMsg) (rung, machine string, ok bool) {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(context.Background()) {
		return "", "", false
	}
	s.fleet.mu.Lock()
	p := s.fleet.interactions[msg.Card]
	liveRung, liveMachine := "", ""
	if p != nil && p.route != nil {
		liveRung, liveMachine = p.route.at(), p.route.machineAt()
	}
	s.fleet.mu.Unlock()
	target := cmp.Or(liveRung, to)
	machine = cmp.Or(liveMachine, s.canonical(homeMachine))
	msg.QueuedAt, msg.Depth = time.Now().UTC(), len(b.st.Queue[target])+1
	prev, had := b.st.Queue[target], len(b.st.Queue[target]) > 0
	b.st.Queue[target] = append(prev, msg)
	if err := s.saveRelayLocked(); err != nil {
		if had {
			b.st.Queue[target] = prev
		} else {
			delete(b.st.Queue, target)
		}
		return target, machine, false
	}
	go s.releaseHeldAsks(target)
	return target, machine, true
}

// pendingStandalonePermission binds a relay to the same card and route that queued it.
func (s *Service) pendingStandalonePermission(to string, msg relayMsg, now time.Time) (proto.Interaction, bool) {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	p := s.fleet.interactions[msg.Card]
	if !msg.pendingCardWakeAt(p, to, now) {
		return proto.Interaction{}, false
	}
	return p.ix, true
}

// standaloneWakeLiveRung reports the card's current route rung when this exact relay occurrence is still bound to it.
func (s *Service) standaloneWakeLiveRung(msg relayMsg, now time.Time) (string, string, bool) {
	if msg.Card == "" {
		return "", "", false
	}
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	p := s.fleet.interactions[msg.Card]
	if p == nil || p.route == nil {
		return "", "", false
	}
	cur, machine := p.route.at(), p.route.machineAt()
	return cur, machine, msg.pendingCardWakeAt(p, cur, now)
}

// pendingCardWakeAt checks the original occurrence and the current reviewer
func (msg relayMsg) pendingCardWakeAt(p *pending, to string, now time.Time) bool {
	if p == nil || p.claimed || p.told || p.route == nil || p.route.at() != to || !now.Before(p.ix.ExpiresAt) ||
		(!msg.CardCreatedAt.IsZero() && !p.ix.CreatedAt.Equal(msg.CardCreatedAt)) {
		return false
	}
	if msg.CardRouted {
		return p.route.held.Equal(msg.At)
	}
	return p.route.routedAt.Equal(msg.At) && now.Before(p.route.standaloneUntil)
}
