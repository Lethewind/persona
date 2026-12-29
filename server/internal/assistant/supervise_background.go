package assistant

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// backgroundGrace is how long after its start a legacy background conversation counts as there without its machine
var backgroundGrace = 2 * time.Minute

// bgLostMigrateAttempts bounds resolve+migrate retries when ownership changes mid-migration; the last attempt forces Main.
const bgLostMigrateAttempts = 8
const handDispatchGenAttempts = 8

// backgroundOn preserves the legacy availability policy for internal cards and previously addressed notices.
func (s *Service) backgroundOn(cfg Settings) bool {
	return !s.noBackground && (cfg.MainSupervisesOwnTasks == nil || !*cfg.MainSupervisesOwnTasks)
}

// Unlike the legacy card fallback, ordinary follow-up requires an explicit opt-in.
func (s *Service) independentSupervision(cfg Settings) bool {
	return s.backgroundOn(cfg) && cfg.MainSupervisesOwnTasks != nil && cfg.IndependentSupervisionSince != nil && !cfg.IndependentSupervisionSince.IsZero()
}

func (v *Settings) selectMainSupervision(on bool, now time.Time) {
	v.IndependentSupervisionSince = settings.IndependentSince(v.MainSupervisesOwnTasks, v.IndependentSupervisionSince, on, now)
	v.MainSupervisesOwnTasks = &on
}

func (s *Service) mainSupervisesOwnTasks(ctx context.Context) bool {
	return !s.independentSupervision(s.settings(ctx))
}

// Independent follow-up keeps the ledger on Main. Failed starts have a terminal
// timestamp even though the supervisor still needs to inspect them.
func (s *Service) independentFollowup(cfg Settings, g superviseSignal) bool {
	if !s.independentSupervision(cfg) || cfg.Main == "" || g.Todo == "" || g.P0 || g.decisionHandback() ||
		g.Breaker != nil || g.TaskResultID != "" || g.BgJob != nil || g.OriginOnly ||
		!supervisequeue.IndependentNotice(g.Kind, g.To, g.Recipient, cfg.Main, cfg.BackgroundSupervisor) {
		return false
	}
	t, ok := s.todoNow(g.Todo)
	if !ok || t.Cancelled() || t.Origin != cfg.Main || t.Supervision == nil || t.Supervision.Supervisor != cfg.Main ||
		t.Supervision.assigned() || t.isConcern() || t.DirectionID != "" || !t.CreatedAt.After(*cfg.IndependentSupervisionSince) {
		return false
	}
	if t.failedStart() {
		return g.Kind == sigFailed || g.Kind == sigStuck
	}
	return t.DoneAt == nil && (t.PlanID != "" || len(t.Agents) != 0) && (g.Kind != sigFailed || g.Remedying)
}

// Prepare outside the delivery locks. A shared cold start can migrate the old reviewer's
// queue and needs dedupMu itself. Recheck the task and the recipient again at dispatch.
func (s *Service) prepareIndependentReviewer(ctx context.Context) string {
	cfg := s.settings(ctx)
	if !s.independentSupervision(cfg) || cfg.Main == "" || cfg.MachineID == "" || supervisionModeOf(cfg) == supervisionModeOff {
		return ""
	}
	b := &s.supervise
	b.mu.Lock()
	pending := slices.Collect(maps.Values(b.pending))
	b.mu.Unlock()
	now := time.Now()
	for _, g := range pending {
		if signalNotBeforePending(g, now) || !supervisionSignalAllowed(supervisionModeOf(cfg), g) || !s.independentFollowup(cfg, g) {
			continue
		}
		// A slow launch can complete in the shared flight while the durable signal waits.
		probe, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		id, machine, ok := s.resolveBackgroundReviewer(probe, cfg.Main)
		if ok && id != cfg.Main && s.sameMachine(machine, cfg.MachineID) {
			return id
		}
		break
	}
	return ""
}

// Main retains ownership and the decision ladder even when it delegates routine review.
func (s *Service) ownSupervisor(cfg Settings) string {
	return cfg.Main
}

// isBackground: conversation id is the one kept as the background supervisor, on or off. It stays listed, is neither
func (s *Service) isBackground(ctx context.Context, id string) bool {
	if id == "" {
		return false
	}
	cfg := s.settings(ctx)
	return id != cfg.Main && cfg.BackgroundSupervisor == id
}

// backgroundSupervises: self is the legacy background supervisor and has durable evidence for task t. A pre-upgrade
func (s *Service) backgroundSupervises(ctx context.Context, self string, t Todo) bool {
	self = s.supervisionHoldKey(ctx, self) // an attested round fork uses its base's legacy evidence, never its own grant
	if t.Origin == "" || t.Supervision == nil || !s.isBackground(ctx, self) || s.isLeaderRef(t.Supervision.Supervisor) {
		return false
	}
	sup := t.Supervision.Supervisor
	if sup == self {
		return true
	}
	// A later transfer supersedes the grant from an earlier delivery.
	if t.Supervision.assigned() {
		return false
	}
	if s.legacyBackgroundNotice(ctx, self, t.ID) {
		return true
	}
	// A leader conversation on a runtime without supervision_policy cannot be told anything (digestTarget): its tasks are this route's to review.
	return s.supervisionRoleOf(ctx, sup).IsLeader() && s.runtimeWithoutSupervisionPolicy(ctx, s.directionMachine(ctx, s.settings(ctx), sup), sup)
}

// legacyBackgroundKey is safe as a Postgres JSON object key: session and todo IDs cannot contain '|'. The former NUL
func legacyBackgroundKey(conversation, todoID string) string { return conversation + "|" + todoID }
func legacyBackgroundGrant(grants map[string]bool, conversation, todoID string) bool {
	return grants[legacyBackgroundKey(conversation, todoID)] || grants[conversation+"\x00"+todoID]
}

// legacyBackgroundNotice reports whether a real old notice reached this background conversation. The in-memory grant
func (s *Service) legacyBackgroundNotice(ctx context.Context, self, todoID string) bool {
	self = s.supervisionHoldKey(ctx, self)
	b := &s.supervise
	// deliverDigest publishes the grant after a visible send or queue admission, before sendDigest releases dedupMu.
	b.dedupMu.Lock()
	defer b.dedupMu.Unlock()
	b.mu.Lock()
	granted := legacyBackgroundGrant(b.legacyBackground, self, todoID)
	b.mu.Unlock()
	if granted {
		return true
	}
	s.legacyBackgroundTold().Read(ctx, func(_ map[string][]relayMsg, told map[string]bool) {
		granted = legacyBackgroundGrant(told, self, todoID)
	})
	return granted
}

// legacyBackgroundTold is the record of the old background notices, saved with the queue that holds them.
func (s *Service) legacyBackgroundTold(candidate ...*relayState) relay.Outbox[relayMsg, bool] {
	return relayOutbox(s, func(st *relayState) *map[string]bool { return &st.LegacyBackground }, candidate...)
}

// noMainOriginFallback identifies only the new delivery fallback that must not become closeout evidence. conversation
func (s *Service) noMainOriginFallback(cfg Settings, conversation string, g superviseSignal) bool {
	if cfg.Main != "" || conversation != cfg.BackgroundSupervisor || g.Todo == "" {
		return false
	}
	t, ok := s.todoNow(g.Todo)
	return ok && t.Origin == conversation
}

// restoredLegacyBackgroundNotice says whether a structured queue entry is itself evidence of an old background route.
func (s *Service) restoredLegacyBackgroundNotice(cfg Settings, conversation string, g superviseSignal) bool {
	return g.Kind != sigAgentSendReplies && g.Todo != "" && !g.OriginOnly && g.To == conversation && !s.noMainOriginFallback(cfg, conversation, g)
}

// rememberLegacyBackground records the tasks whose old notices were delivered or queued for this background
func (s *Service) rememberLegacyBackground(conversation string, list []superviseSignal) {
	keys := make([]string, 0, len(list))
	b := &s.supervise
	b.mu.Lock()
	b.init()
	for _, g := range list {
		if g.Todo != "" {
			key := legacyBackgroundKey(conversation, g.Todo)
			b.legacyBackground[key] = true
			keys = append(keys, key)
		}
	}
	b.mu.Unlock()
	if len(keys) == 0 {
		return
	}
	s.legacyBackgroundTold().Settle(context.Background(), func(told map[string]bool) bool {
		for _, key := range keys {
			told[key] = true
		}
		return true
	})
}

// followUpWords tells the caller who follows a newly handed-out task: the caller when it supervises the task itself
func (s *Service) followUpWords(ctx context.Context, self, supervisor, task string) string {
	if s.independentFollowup(s.settings(ctx), superviseSignal{Todo: task, Kind: sigReview}) {
		return "the background supervisor reviews this task and Main receives escalations"
	}
	if supervisor != "" && supervisor != self {
		return "the main conversation gets a supervision message (📋) when it needs review, and closes it with task_review"
	}
	return "you get a supervision message (📋) when it needs you, and close it with task_review"
}

// ensureBackground confirms the selected reviewer can start another round.
func (s *Service) ensureBackground(ctx context.Context) (id, gone string) {
	return s.background.CheckReviewer(func() (id, gone string) {
		cfg := s.settings(ctx)
		if !s.backgroundOn(cfg) || cfg.Main == "" || cfg.MachineID == "" {
			return "", ""
		}
		id = cfg.BackgroundSupervisor
		if id == "" || id == cfg.Main {
			return "", ""
		}
		if cfg.BackgroundSupervisorMachineID == cfg.MachineID && s.backgroundThere(ctx, cfg, id) {
			if why := s.backgroundOutgrown(ctx, cfg, id); why != "" {
				s.logf("supervise: the legacy background supervisor %s cannot start another clean round (%s); its unread work moves to main", short(id), why)
				return "", id
			}
			return id, ""
		}
		return "", id
	})
}

// backgroundLost takes queued work for gone/unstartable legacy background supervisor old back: known signals are
func (s *Service) backgroundLost(ctx context.Context, old, to, web string) []superviseSignal {
	return s.backgroundLostWithOpts(ctx, old, to, web, backgroundLostOpts{})
}

// backgroundLostCardsOnly is the evidence-only backstop form: CARD relays migrate, ordinary non-card relays (e.g.
// conversation_send) stay on the old queue for the base semantics instead of being swept. Its caller always
// re-pends the lost signals, so the durable outbox write is ordered before the queue clear.
func (s *Service) backgroundLostCardsOnly(ctx context.Context, old, to, web string) []superviseSignal {
	return s.backgroundLostWithOpts(ctx, old, to, web, backgroundLostOpts{cardsOnly: true, requeue: true})
}

type backgroundLostOpts struct { // requeue writes the durable outbox before clearing; allow filters that write
	cardsOnly bool
	requeue   bool
	allow     func(superviseSignal) bool
}

func mergePendingSignalNewer(pending map[string]superviseSignal, g superviseSignal) {
	if cur, ok := pending[g.id()]; !ok || g.At.After(cur.At) {
		pending[g.id()] = g.over(cur)
	} else { // older/equal never wins
		pending[g.id()] = cur.over(g)
	}
}
func (s *Service) backgroundLostWithOpts(ctx context.Context, old, to, web string, opts backgroundLostOpts) []superviseSignal {
	if old == "" || old == to {
		return nil
	}
	b := &s.supervise
	b.mu.Lock()
	lost := b.queued[old]
	b.setQueuedLocked(old, nil)
	for i := range lost {
		if lost[i].To == old && lost[i].Kind != sigAgentSendReplies {
			// The sent key is recipient-specific for sigAsk (id() embeds To): delete the mark under the ORIGINAL
			// recipient before clearing To, or the old key survives and rejects the retry.
			if b.sent[lost[i].id()] == lost[i].Key {
				delete(b.sent, lost[i].id())
			}
			lost[i].To = "" // regather for main; never route unread work back to the retired conversation
		}
	}
	b.mu.Unlock()
	moved := 0
	title := "" // the name of to, for a hand-over of the owner's words that moves there (relayfold/handover.go)
	if to != "" {
		title = short(to)
		if cfg := s.settings(ctx); cfg.MachineID != "" {
			if c, ok := s.session(ctx, cfg.MachineID, to); ok {
				title = conversationName(c, cfg.Main)
			}
		}
	}
	h := &s.handovers
	r := &s.relays
	// The refcount hold blocks new-drain selection and held-relay prune; lazy init covers a failed relay read. The drain owns the head.
	r.mu.Lock()
	relayReady := s.relayLocked(ctx)
	// The head being sent: its card, and the stay it is bound to. The zero stay is no card's.
	var deferHeadMsg relayMsg
	var deferCard string
	var deferStay cardbook.Stay
	deferred := false
	var cardIDs []string
	if relayReady {
		r.replacingRefs().AddLocked(old)
		for _, m := range r.st.Queue[old] {
			if m.Tool == superviseTool && m.Signals != "" && isRelayHeadPinned(m) {
				signals, _ := decodeDigestSignals(m.Signals)
				lost = supervisequeue.Excluding(lost, signals, signalIdentity)
			}
			if m.Card != "" {
				cardIDs = append(cardIDs, m.Card)
			}
		}
		// Sample EVERY draining head, ordinary card=="" relays included: the same instance is deferred so the in-flight send is not double-migrated. Cards pin CreatedAt for occurrence matching.
		if r.sending.Sending(old) && len(r.st.Queue[old]) > 0 {
			head := r.st.Queue[old][0]
			if head.Card != "" && head.CardCreatedAt.IsZero() {
				// the relay lock, then the cards': the order drainHeldRelays already uses
				if v, ok := s.fleet.cards.View(head.Card); ok {
					head.CardCreatedAt = v.Ix().CreatedAt
				}
			}
			deferred, deferHeadMsg, deferCard, deferStay = true, head, head.Card, head.stay()
		}
	}
	r.mu.Unlock()
	if relayReady {
		persistLost := lost // write allowed signals before clearing; failure keeps the old queue
		if opts.allow != nil {
			persistLost = slices.DeleteFunc(slices.Clone(lost), func(g superviseSignal) bool { return !opts.allow(g) })
		}
		if opts.requeue && len(persistLost) > 0 && !s.updateSupervisePending(func(pending map[string]superviseSignal) {
			for _, g := range persistLost {
				mergePendingSignalNewer(pending, g)
			}
		}) {
			r.mu.Lock()
			r.replacingRefs().ReleaseLocked(old)
			r.mu.Unlock()
			if len(lost) > 0 {
				_ = s.forgetSupervision(ctx, lost, web)
			}
			return lost
		}
		// Repoint routes before publishing relays to `to`; the exact deferred occurrence is excluded, and a zero descriptor excludes nothing.
		s.syncGoneBackgroundCardRoutes(old, to, deferStay)
		mainMachine := s.canonical(s.settings(ctx).mainRouteMachine())
		// Re-resolve current ownership off-lock (a card can gain a supervised task, or a transfer can move it lead1->Main,
		var dests map[string]goneDest
		extraDrain := map[string]string{} // re-resolved non-default destinations that received a relay
		// blockedClose maps card id to the blocked occurrence's CreatedAt: only that exact occurrence may be closed,
		// never a same-ID newer one.
		blockedClose := map[string]time.Time{} // Main-origin cards with no independent reviewer: close unanswered
		for attempt := 0; attempt < bgLostMigrateAttempts; attempt++ {
			gen := s.fleet.cards.Ownership()
			dests = s.goneCardDestinations(ctx, to, old, cardIDs)
			if goneDestResolvedHook != nil {
				goneDestResolvedHook()
			}
			h.Mu.Lock() // before the relay lock (handoverBook): hand-overs change before the queue saves
			r.mu.Lock()
			curGen := s.fleet.cards.Ownership()
			if curGen != gen && attempt < bgLostMigrateAttempts-1 {
				r.mu.Unlock()
				h.Mu.Unlock()
				continue
			}
			if curGen != gen { // bounded retries exhausted: never trust the stale resolution, force Main
				dests = map[string]goneDest{}
				for _, c := range cardIDs {
					d := goneDest{to: to, machine: mainMachine}
					if ix, ok := s.pendingIx(c); ok && ix.SessionID == to {
						d = goneDest{blocked: true}
					}
					dests[c] = d
				}
			}
			keepOld := to == "" // no destination: ordinary relays wait for later reconciliation (#5732)
			// Defer only the SAME instance still owned by the drain: a retryable end clears draining and requeues with same At, or a newer occurrence changes At/CreatedAt; migrate/repoint instead.
			deferHead := false
			if len(r.st.Queue[old]) > 0 {
				oldQ := r.st.Queue[old]
				if deferred && r.sending.Sending(old) {
					head := oldQ[0]
					deferHead = head.Card == deferCard && head.At.Equal(deferHeadMsg.At) && head.CardRouted == deferHeadMsg.CardRouted
				}
				var handovers []string
				var retained []relayMsg
				var ordinaryKept []relayMsg // cardsOnly backstop: ordinary non-card relays stay on the old rung
				for idx, msg := range oldQ {
					if deferHead && idx == 0 {
						continue
					}
					if msg.Tool == superviseTool && msg.Signals != "" && isRelayHeadPinned(msg) {
						ordinaryKept = append(ordinaryKept, msg)
						retained = append(retained, msg)
						continue
					}
					if msg.Tool == superviseTool && len(lost) > 0 {
						if to == "" {
							retained = append(retained, msg)
						}
						continue // told again from its signals when a destination exists
					}
					if opts.cardsOnly && msg.Card == "" && msg.Tool != superviseTool {
						// Evidence-only sweep must not move ordinary conversation_send / side-chat relays.
						ordinaryKept = append(ordinaryKept, msg)
						continue
					}
					if msg.Handover != "" {
						handovers = append(handovers, msg.Handover)
					} else if to == "" {
						retained = append(retained, msg)
					}
				}
				s.handovers.MovedLocked(handovers, to, title)
				if to != "" {
					var keptOld []relayMsg // messages whose atomic route move failed: stay on the old queue (no split)
					for idx, msg := range oldQ {
						if deferHead && idx == 0 {
							continue
						}
						if msg.Tool == superviseTool && (len(lost) > 0 || msg.Signals != "" && isRelayHeadPinned(msg)) {
							continue
						}
						if opts.cardsOnly && msg.Card == "" && msg.Tool != superviseTool {
							continue // ordinary relay retained on the old queue by the first pass
						}
						d := goneDest{to: to, machine: mainMachine}
						if dd, ok := dests[msg.Card]; ok {
							d = dd
						}
						d = goneDestEffective(old, to, mainMachine, d) // never append to the retired old queue
						if d.blocked {
							// Capture the exact occurrence this old relay belongs to under the cards' lock rather than
							// re-reading the current card (which may be a same-ID newer instance); only that occurrence
							// may be closed.
							if s.fleet.cards.StaysWith(old, msg.stay()) {
								blockedClose[msg.Card] = msg.CardCreatedAt.UTC()
							}
							continue // fail closed: never queue a card back to its own session
						}
						// Move the live route to the SAME rung as the queue entry in this locked step, for every card.
						// A false return means the generation moved or another owner relocated the route: do NOT append
						// the queue copy (that would split route and queue). Keep the message on the old head and let
						// the next pass retry against current ownership.
						if msg.Card != "" && !s.fleet.cards.FollowMessage(old, msg.stay(), cardbook.NewReviewer(d.to, d.machine, d.todo), curGen, to) {
							keptOld = append(keptOld, msg)
							continue
						}
						if !msg.RetryStopped && !msg.Withdrawn { // Only live sends start a new attempt at the new destination.
							msg.OnceID = ""
							msg.clearAttemptState()
						}
						moved++
						r.st.Queue[d.to] = append(r.st.Queue[d.to], msg)
						if d.to != to {
							extraDrain[d.to] = d.machine
						}
					}
					stay := make([]relayMsg, 0, len(ordinaryKept)+len(keptOld))
					stay = append(stay, ordinaryKept...)
					stay = append(stay, keptOld...)
					if deferHead {
						r.st.Queue[old] = append([]relayMsg{oldQ[0]}, stay...) // active drain retires or fallback-replaces it
						if hd := goneDestEffective(old, to, mainMachine, dests[deferCard]); hd.blocked {
							if s.fleet.cards.StaysWith(old, oldQ[0].stay()) {
								blockedClose[deferCard] = oldQ[0].CardCreatedAt.UTC()
							}
						}
					} else if len(stay) > 0 {
						// Conservative no-loss retention: failed moves and (cardsOnly) ordinary relays stay old.
						r.st.Queue[old] = stay
						keepOld = true
					} else {
						delete(r.st.Queue, old)
						// Sync excluded the sampled occurrence; if it no longer defers, repoint here with the move. A re-resolved supervised target (lead1) replaces Main. No-op for a zero descriptor.
						headD := goneDestEffective(old, to, mainMachine, dests[deferCard])
						if !headD.blocked {
							s.fleet.cards.Repoint(old, deferStay, cardbook.NewReviewer(headD.to, headD.machine, ""), s.settings(ctx).Main, curGen)
						} else if deferCard != "" {
							if s.fleet.cards.StaysWith(old, oldQ[0].stay()) {
								blockedClose[deferCard] = oldQ[0].CardCreatedAt.UTC()
							}
						}
					}
				} else {
					keepOld = len(retained) > 0 || deferHead
					if keepOld {
						if deferHead {
							r.st.Queue[old] = append([]relayMsg{oldQ[0]}, retained...)
						} else {
							r.st.Queue[old] = retained
						}
					} else {
						delete(r.st.Queue, old)
					}
				}
				s.saveRelayBestEffortLocked()
			}
			// Work moved => delete the whole key (retirement+migration); source stays => drop only this ref, keeping a retirement count.
			if keepOld {
				r.replacingRefs().ReleaseLocked(old)
			} else {
				r.replacingRefs().ClearLocked(old)
			}
			r.mu.Unlock()
			h.Mu.Unlock()
			// A card whose only independent reviewer is its own session is fail-closed: close it unanswered rather than
			// self-approve. Done off the relay/handover locks. Pin the close to the blocked occurrence: a same-ID
			// newer occurrence must survive.
			for cardID, createdAt := range blockedClose {
				ix, ok := s.pendingIx(cardID)
				if !ok {
					continue
				}
				if createdAt.IsZero() || !ix.CreatedAt.Equal(createdAt) {
					continue // zero identity or a same-ID newer occurrence: never close the current card
				}
				_ = s.resolveRememberedOccurrence(ix, proto.Resolution{Dismiss: true, Reason: "internal_reviewer_unavailable"})
			}
			if moved > 0 {
				s.logf("supervise: %d message(s) queued for the background supervisor %s, which is gone, wait for %s now", moved, short(old), short(to))
				if cfg := s.settings(ctx); cfg.MachineID != "" {
					if c, ok := s.session(ctx, cfg.MachineID, to); ok {
						s.drainRelays(cfg.MachineID, []proto.Session{c})
					}
					for dst, machine := range extraDrain {
						if c, ok := s.session(ctx, machine, dst); ok {
							s.drainRelays(machine, []proto.Session{c})
						}
					}
				}
				s.publish(ctx)
			}
			break
		}
	}
	if len(lost) > 0 {
		s.logf("supervise: %d signal(s) queued for the background supervisor %s, which is gone, are told again", len(lost), short(old))
		s.forgetSupervision(ctx, lost, web)
	}
	return lost
}

// backgroundStranded, from the watch loop: a message still queued for a legacy background supervisor that is gone would
func (s *Service) backgroundStranded(ctx context.Context) {
	cfg := s.settings(ctx)
	// Backstop for a replaced background id the start hook did not migrate (restart with a new cfg): reconcile any
	s.reconcileStaleBackgroundRungs(ctx, cfg)
	id := cfg.BackgroundSupervisor
	if id == "" || id == cfg.Main {
		return
	}
	b := &s.supervise
	b.mu.Lock()
	waiting := len(b.queued[id]) > 0
	b.mu.Unlock()
	if !waiting && s.queuedFor(id) == 0 || cfg.BackgroundSupervisorMachineID == cfg.MachineID && s.backgroundThere(ctx, cfg, id) {
		return
	}
	b.dedupMu.Lock()
	defer b.dedupMu.Unlock()
	mode := s.supervisionMode(ctx)
	allowed := func(g superviseSignal) bool { return supervisionSignalAllowed(mode, g) }
	lost := s.backgroundLostWithOpts(ctx, id, cfg.Main, s.webBase(ctx), backgroundLostOpts{requeue: true, allow: allowed})
	lost = slices.DeleteFunc(lost, func(g superviseSignal) bool { return !allowed(g) })
	if len(lost) == 0 {
		return
	}
	s.requeueBackgroundLostSignals(lost)
}

// requeueBackgroundLostSignals restores signals returned by backgroundLost into the pending outbox and re-arms the
// digest, clearing stale sent records so a replaced/retired background's queued supervise signals are told again
// instead of dropped. Caller holds supervise.dedupMu (the same boundary backgroundStranded uses).
func (s *Service) requeueBackgroundLostSignals(lost []superviseSignal) {
	if len(lost) == 0 {
		return
	}
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	b.init()
	for _, g := range lost {
		if b.sent[g.id()] == g.Key {
			delete(b.sent, g.id())
		}
		if cur, newer := b.pending[g.id()]; newer {
			g = cur.over(g)
		}
		b.pending[g.id()] = g
	}
	// The closure reads b.pending under b.mu; retryDigestLocked also mutates b.timer under this same lock. This is the
	// exact boundary backgroundStranded used (b.mu held across the durable outbox update and timer re-arm).
	s.updateSupervisePending(func(pending map[string]superviseSignal) {
		for _, g := range lost {
			if cur, ok := b.pending[g.id()]; ok {
				mergePendingSignalNewer(pending, cur) // never overwrite a fresher durable same-key wake
			}
		}
	})
	s.retryDigestLocked(s.superviseTimings().urgent)
}

// backgroundThere: background supervisor id is still a conversation of the assistant's machine. One started within
func (s *Service) backgroundThere(ctx context.Context, cfg Settings, id string) bool {
	if s.backgroundFresh(cfg, id) {
		return true
	}
	var res struct {
		Session proto.Session `json:"session"`
		OK      bool          `json:"ok"`
	}
	if err := s.call(ctx, cfg.MachineID, DeviceSessionGet, map[string]any{"session_id": id}, &res); err != nil {
		return true
	}
	if res.OK {
		return res.Session.Assistant && !runtimeSessionLacksSupervisionPolicy(res.Session) && !s.backgroundSignedOut(cfg, res.Session)
	}
	if d, ok := s.device(ctx, cfg.MachineID); !ok || !d.Online || !d.Reachable {
		return true
	}
	list, err := s.sessions(ctx, cfg.MachineID)
	if err != nil {
		return true
	}
	listed := false // the node listed since this manager started: an assistant conversation is in its list
	for _, c := range list {
		if c.SessionID == id {
			return c.Assistant && !runtimeSessionLacksSupervisionPolicy(c) && !s.backgroundSignedOut(cfg, c)
		}
		listed = listed || c.Assistant
	}
	return !listed
}
func (s *Service) isPlaceholderBackground(machine string, c proto.Session) bool {
	if c.LogicalPlaceholder || (c.Status == proto.StatusOffline && s.logicalHistory().IsLogicalOfflineRow(c)) {
		return true
	}
	if ns, ok := s.nodeSession(machine, c.SessionID); ok && ns.LogicalPlaceholder {
		return true
	}
	return false
}
func (s *Service) backgroundSessionEligible(cfg Settings, c proto.Session) bool {
	return c.Assistant && !c.IsDeleted() && !c.Archived && !c.LogicalPlaceholder && c.ReadOnlyReason == "" && !runtimeSessionLacksSupervisionPolicy(c) && !s.backgroundSignedOut(cfg, c)
}

// ownershipReviewProbeHook is a test barrier at the start of the reviewer reachability probe; it blocks while the
// caller verifies the background book is not locked across the potentially slow health check.
var ownershipReviewProbeHook func()

// backgroundReviewerAvailable reports whether configured background supervisor id is currently reachable and
func (s *Service) backgroundReviewerAvailable(ctx context.Context, cfg Settings, id string) bool {
	if ownershipReviewProbeHook != nil {
		ownershipReviewProbeHook()
	}
	if id == "" || id == cfg.Main || s.archive().Has(id) {
		return false
	}
	if !s.backgroundOn(cfg) || slices.Contains(s.background.RetiredIDs(), id) {
		return false
	}
	home := s.canonical(cfg.MachineID)
	bgMachine := s.canonical(cmp.Or(cfg.BackgroundSupervisorMachineID, cfg.MachineID))
	if bgMachine == "" {
		return false
	}
	onHome := home == "" || bgMachine == home
	if !onHome && s.independentSupervision(cfg) {
		return false
	}
	if s.backgroundFresh(cfg, id) && onHome {
		return true
	}
	if d, ok := s.device(ctx, bgMachine); ok {
		if !d.Online || !d.Reachable {
			return false
		}
	} else if !onHome {
		return false
	}
	var res struct {
		Session proto.Session `json:"session"`
		OK      bool          `json:"ok"`
	}
	if err := s.call(ctx, bgMachine, DeviceSessionGet, map[string]any{"session_id": id}, &res); err != nil {
		if errors.Is(err, ErrNoDevice) || !onHome {
			return false
		}
		return true
	}
	if res.OK && !s.isPlaceholderBackground(bgMachine, res.Session) {
		return s.backgroundSessionEligible(cfg, res.Session)
	}
	list, err := s.sessions(ctx, bgMachine)
	if err != nil {
		return onHome
	}
	listed := false // the node listed since this manager started: a real assistant conversation is in its list
	for _, c := range list {
		if c.SessionID == id {
			if s.isPlaceholderBackground(bgMachine, c) {
				continue
			}
			return s.backgroundSessionEligible(cfg, c)
		}
		listed = listed || (c.Assistant && !s.isPlaceholderBackground(bgMachine, c))
	}
	return onHome && !listed
}

// backgroundSignedOut: background supervisor c, started before this manager, ended its last turn "Not logged in". It was
func (s *Service) backgroundSignedOut(cfg Settings, c proto.Session) bool {
	at := cfg.BackgroundSupervisorAt
	return signedOut(c) && c.SessionID == cfg.BackgroundSupervisor && at != nil && at.Before(s.born)
}

// backgroundFresh: conversation id is the background supervisor, started within backgroundGrace.
func (s *Service) backgroundFresh(cfg Settings, id string) bool {
	at := cfg.BackgroundSupervisorAt
	return id != "" && id == cfg.BackgroundSupervisor && at != nil && time.Since(*at) < backgroundGrace
}

// startBackground starts an explicitly requested background supervisor on the assistant's machine with what it is for
func (s *Service) startBackground(ctx context.Context) (string, error) {
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 100*time.Second)
	defer cancel()
	sctx = context.WithValue(sctx, supervisionStartup{}, supervisionrole.RoleBackground())
	c, err := s.startConversation(sctx, startParams{Text: prompts.RenderSupervisorStart(prompts.SupervisorStart{Owner: s.owner(ctx)}), Purpose: models.PurposeSupervise, Origin: OriginTask, Source: &proto.MessageSource{Kind: proto.SourceSupervision}})
	if err != nil {
		return "", err
	}
	s.holdPushesForLease(sctx, c.SessionID, supervisionHold{Machine: c.MachineID, receipt: supervisequeue.Legacy(c.SessionID)})
	now := time.Now().UTC()
	s.availStartedBy(c.MachineID, c.SessionID, proto.SourceSupervision, now) // its first round, as every later one (availability.go)
	if _, err := s.updateSettings(sctx, func(v *Settings) error {
		v.BackgroundSupervisor, v.BackgroundSupervisorMachineID, v.BackgroundSupervisorAt = c.SessionID, c.MachineID, &now
		v.BackgroundSupervisorAnnounced = false
		return nil
	}); err != nil {
		return "", err
	}
	s.titleSet(c.MachineID, c.SessionID, i18n.T(s.lang(ctx), "assistant-conversations.background_supervisor"), titleByAssistant)
	s.logf("supervise: started the background supervisor %s on %s", short(c.SessionID), c.MachineID)
	s.settingsChanged(sctx)
	return c.SessionID, nil
}

// backgroundNeeded: one of the signals list explicitly targets the configured legacy background, unread legacy work
func (s *Service) backgroundNeeded(ctx context.Context, cfg Settings, list []superviseSignal) bool {
	const probe = "\x00background"
	legacy := cfg.BackgroundSupervisor
	if legacy != "" && legacy != cfg.Main {
		b := &s.supervise
		b.mu.Lock()
		waiting := len(b.queued[legacy]) > 0
		b.mu.Unlock()
		if waiting || s.queuedFor(legacy) > 0 {
			return true
		}
	}
	cfg.BackgroundSupervisor, cfg.BackgroundSupervisorMachineID = probe, cfg.MachineID
	for _, g := range list {
		if g.Kind == sigAgentSendReplies {
			continue
		}
		if legacy != "" && legacy != cfg.Main && g.To == legacy {
			return true
		}
		if _, handled, _ := s.leaderRoute(g); !handled && s.digestTarget(ctx, cfg, g) == probe {
			return true
		}
	}
	return false
}

// backgroundAnnounceReceipt names the announcement among assistant.context's receipts (ContextResult.Receipts): the
const backgroundAnnounceReceipt = "background_supervisor"

// announceBackground: the main conversation is told that the background supervisor follows up its tasks (a default
func (s *Service) announceBackground(ctx context.Context) string {
	cfg := s.settings(ctx)
	id := cfg.BackgroundSupervisor
	if !s.independentSupervision(cfg) || id == cfg.Main || cfg.BackgroundSupervisorAnnounced {
		return ""
	}
	return id
}

// announcedBackground takes the announcement's receipt out of ack, what the node confirms of a message delivered to
func (s *Service) announcedBackground(ctx context.Context, conversation string, ack []assistantwire.ViewErrorReceipt) []assistantwire.ViewErrorReceipt {
	rest := ack[:0:0]
	for _, r := range ack {
		if r.ItemID != backgroundAnnounceReceipt {
			rest = append(rest, r)
			continue
		}
		cfg := s.settings(ctx)
		if conversation != cfg.Main || r.Digest == "" || r.Digest != cfg.BackgroundSupervisor || cfg.BackgroundSupervisorAnnounced {
			continue
		}
		if _, err := s.updateSettings(ctx, func(v *Settings) error { v.BackgroundSupervisorAnnounced = true; return nil }); err != nil {
			s.logf("supervise: note the background supervisor's announcement: %v; it is said again", err)
		}
	}
	return rest
}

// reserveBackgroundRetirement takes the background rung's retirement hold through the relay package. The binder owns
// the relay lock and state; the background use case only learns whether the hold was taken.
func (s *Service) reserveBackgroundRetirement(ctx context.Context, id string) bool {
	return relay.ReserveRetirement(ctx, &s.relays.mu, relayQueues{s}, s.relays.replacingRefs(), id)
}

// clearBackgroundRetirement releases the background rung's retirement hold.
func (s *Service) clearBackgroundRetirement(id string) {
	s.relays.replacingRefs().Clear(id)
}
