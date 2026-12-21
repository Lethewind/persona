package assistant

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// The legacy background supervisor (#4927, docs/assistant/unified-entry.md "Background supervisor"). Since #5732 the
type backgroundBook struct {
	mu     sync.Mutex
	rounds superviseRounds
	// startFlight shares one cold start among concurrent reviewers; lastStartFail bounds retries.
	startFlight   *backgroundStartCall
	lastStartFail time.Time
	// retired is the in-memory set of CONCRETELY retired/replaced background reviewer ids. The backstop
	// sweep may migrate only ids evidenced here (or an explicit oldBG), never every non-main rung. retiredMu guards
	// retired separately from mu because markBackgroundRetired is called from backgroundOutgrown while ensureBackground
	// already holds mu (a non-reentrant mu would self-deadlock).
	retiredMu sync.Mutex
	retired   map[string]struct{}
}

// markBackgroundRetired records id as a concretely retired/replaced background reviewer.
func (b *backgroundBook) markBackgroundRetired(id string) {
	if id == "" {
		return
	}
	b.retiredMu.Lock()
	if b.retired == nil {
		b.retired = map[string]struct{}{}
	}
	b.retired[id] = struct{}{}
	b.retiredMu.Unlock()
}

// backgroundRetiredIDs returns a snapshot of evidenced retired background ids.
func (b *backgroundBook) backgroundRetiredIDs() []string {
	b.retiredMu.Lock()
	out := make([]string, 0, len(b.retired))
	for id := range b.retired {
		out = append(out, id)
	}
	b.retiredMu.Unlock()
	slices.Sort(out)
	return out
}

// backgroundOutgrownIDs snapshots the explicit outgrown marks (rounds.outgrown): a reviewer that cannot start another
// clean round is concrete retirement evidence for the backstop sweep.
func (b *backgroundBook) backgroundOutgrownIDs() []string {
	r := &b.rounds
	r.mu.Lock()
	out := make([]string, 0, len(r.outgrown))
	for id := range r.outgrown {
		out = append(out, id)
	}
	r.mu.Unlock()
	slices.Sort(out)
	return out
}

// backgroundGrace is how long after its start a legacy background conversation counts as there without its machine
var backgroundGrace = 2 * time.Minute

// bgLostMigrateAttempts bounds resolve+migrate retries when ownership changes mid-migration; the last attempt forces Main.
const bgLostMigrateAttempts = 8
const handDispatchGenAttempts = 8

// backgroundOn reports whether the legacy background setting is enabled. New supervision stays with main regardless.
func (s *Service) backgroundOn(cfg Settings) bool {
	return !s.noBackground && (cfg.MainSupervisesOwnTasks == nil || !*cfg.MainSupervisesOwnTasks)
}

// mainSupervisesOwnTasks is the compatibility projection of assistant.main_supervises_own_tasks. Since #5732 main
func (s *Service) mainSupervisesOwnTasks(ctx context.Context) bool {
	return !s.backgroundOn(s.settings(ctx))
}

// ownSupervisor is the main conversation for task supervision (#5732). The background supervisor remains available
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
	if sup == self || s.legacyBackgroundNotice(ctx, self, t.ID) {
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
	r := &s.relays
	r.mu.Lock()
	defer r.mu.Unlock()
	return s.relayLocked(ctx) && legacyBackgroundGrant(r.st.LegacyBackground, self, todoID)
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
	r := &s.relays
	r.mu.Lock()
	defer r.mu.Unlock()
	if !s.relayLocked(context.Background()) {
		return
	}
	if r.st.LegacyBackground == nil {
		r.st.LegacyBackground = map[string]bool{}
	}
	for _, key := range keys {
		r.st.LegacyBackground[key] = true
	}
	s.saveRelayBestEffortLocked()
}

// followUpWords tells the caller who follows a newly handed-out task: the caller when it supervises the task itself
func (s *Service) followUpWords(ctx context.Context, self, supervisor string) string {
	if supervisor != "" && supervisor != self {
		return "the main conversation gets a supervision message (📋) when it needs review, and closes it with task_review"
	}
	return "you get a supervision message (📋) when it needs you, and close it with task_review"
}

// ensureBackground returns the already registered background conversation when it can still finish old work. Since
func (s *Service) ensureBackground(ctx context.Context) (id, gone string) {
	b := &s.background
	b.mu.Lock()
	defer b.mu.Unlock()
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
		pending[g.id()] = g
	} // older/equal never wins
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
	title := "" // the name of to, for a hand-over of the owner's words that moves there (relay_handover.go)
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
	if r.replacing == nil {
		r.replacing = map[string]int{}
	}
	var deferOcc goneCardOccurrence
	var cardIDs []string
	if relayReady {
		r.replacing[old]++
		for _, m := range r.st.Queue[old] {
			if m.Card != "" {
				cardIDs = append(cardIDs, m.Card)
			}
		}
		// Sample EVERY draining head, ordinary card=="" relays included: the same instance is deferred so the in-flight send is not double-migrated. Cards pin CreatedAt for occurrence matching.
		if r.draining[old] && len(r.st.Queue[old]) > 0 {
			head := r.st.Queue[old][0]
			deferOcc = goneCardOccurrence{sampled: true, card: head.Card, at: head.At, routed: head.CardRouted, createdAt: head.CardCreatedAt}
			if head.Card != "" && head.CardCreatedAt.IsZero() {
				s.fleet.mu.Lock() // r.mu -> fleet.mu, the order drainHeldRelays already uses
				if p := s.fleet.interactions[head.Card]; p != nil {
					deferOcc.createdAt = p.ix.CreatedAt
				}
				s.fleet.mu.Unlock()
			}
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
			if r.replacing[old] > 1 {
				r.replacing[old]--
			} else {
				delete(r.replacing, old)
			}
			r.mu.Unlock()
			if len(lost) > 0 {
				_ = s.forgetSupervision(ctx, lost, web)
			}
			return lost
		}
		// Repoint routes before publishing relays to `to`; the exact deferred occurrence is excluded, and a zero descriptor excludes nothing.
		s.syncGoneBackgroundCardRoutes(old, to, deferOcc)
		mainMachine := s.canonical(s.settings(ctx).mainRouteMachine())
		// Re-resolve current ownership off-lock (a card can gain a supervised task, or a transfer can move it lead1->Main,
		var dests map[string]goneDest
		extraDrain := map[string]string{} // re-resolved non-default destinations that received a relay
		// blockedClose maps card id to the blocked occurrence's CreatedAt: only that exact occurrence may be closed,
		// never a same-ID newer one.
		blockedClose := map[string]time.Time{} // Main-origin cards with no independent reviewer: close unanswered
		for attempt := 0; attempt < bgLostMigrateAttempts; attempt++ {
			gen := s.cardOwnershipGenNow()
			dests = s.goneCardDestinations(ctx, to, old, cardIDs)
			if goneDestResolvedHook != nil {
				goneDestResolvedHook()
			}
			h.mu.Lock() // before the relay lock (handoverBook): hand-overs change before the queue saves
			r.mu.Lock()
			s.fleet.mu.Lock()
			curGen := s.fleet.cardOwnershipGen.Load()
			s.fleet.mu.Unlock()
			if curGen != gen && attempt < bgLostMigrateAttempts-1 {
				r.mu.Unlock()
				h.mu.Unlock()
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
				if deferOcc.sampled && r.draining[old] {
					head := oldQ[0]
					deferHead = head.Card == deferOcc.card && head.At.Equal(deferOcc.at) && head.CardRouted == deferOcc.routed
				}
				var handovers []string
				var retained []relayMsg
				var ordinaryKept []relayMsg // cardsOnly backstop: ordinary non-card relays stay on the old rung
				for idx, msg := range oldQ {
					if deferHead && idx == 0 {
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
					}
					if to != "" {
						msg.OnceID = ""
						msg.TriedAt, msg.Looks, msg.LookAfter = time.Time{}, 0, time.Time{}
						moved++
					} else if msg.Handover == "" {
						retained = append(retained, msg)
					}
				}
				s.handoversMovedLocked(handovers, to, title)
				if to != "" {
					var keptOld []relayMsg // messages whose atomic route move failed: stay on the old queue (no split)
					for idx, msg := range oldQ {
						if deferHead && idx == 0 {
							continue
						}
						if msg.Tool == superviseTool && len(lost) > 0 {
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
							// Capture the exact occurrence this old relay belongs to under the fleet lock rather than
							// re-reading the current card (which may be a same-ID newer instance); only that occurrence
							// may be closed.
							if created, bound := s.goneBlockedOccurrenceCreatedAt(old, msg); bound {
								blockedClose[msg.Card] = created
							}
							continue // fail closed: never queue a card back to its own session
						}
						// Move the live route to the SAME rung as the queue entry in this locked step, for every card.
						// A false return means the generation moved or another owner relocated the route: do NOT append
						// the queue copy (that would split route and queue). Keep the message on the old head and let
						// the next pass retry against current ownership.
						if msg.Card != "" && !s.migrateCardRouteForMsgOwnedLocked(old, d.to, d.machine, d.todo, msg, curGen, to) {
							keptOld = append(keptOld, msg)
							continue
						}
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
						if hd := goneDestEffective(old, to, mainMachine, dests[deferOcc.card]); hd.blocked {
							if created, bound := s.goneBlockedOccurrenceCreatedAt(old, oldQ[0]); bound {
								blockedClose[deferOcc.card] = created
							}
						}
					} else if len(stay) > 0 {
						// Conservative no-loss retention: failed moves and (cardsOnly) ordinary relays stay old.
						r.st.Queue[old] = stay
						keepOld = true
					} else {
						delete(r.st.Queue, old)
						// Sync excluded the sampled occurrence; if it no longer defers, repoint here with the move. A re-resolved supervised target (lead1) replaces Main. No-op for a zero descriptor.
						headD := goneDestEffective(old, to, mainMachine, dests[deferOcc.card])
						if !headD.blocked {
							s.repointGoneOccurrenceRouteGen(old, headD.to, headD.machine, deferOcc, curGen)
						} else if deferOcc.card != "" {
							if created, bound := s.goneBlockedOccurrenceCreatedAt(old, oldQ[0]); bound {
								blockedClose[deferOcc.card] = created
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
			if keepOld && r.replacing[old] > 1 {
				r.replacing[old]--
			} else {
				delete(r.replacing, old)
			}
			r.mu.Unlock()
			h.mu.Unlock()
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
		if _, newer := b.pending[g.id()]; !newer {
			b.pending[g.id()] = g
		}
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
// caller verifies background.mu is not held across the potentially slow health check.
var ownershipReviewProbeHook func()

// backgroundReviewerAvailable reports whether configured background supervisor id is currently reachable and
func (s *Service) backgroundReviewerAvailable(ctx context.Context, cfg Settings, id string) bool {
	if ownershipReviewProbeHook != nil {
		ownershipReviewProbeHook()
	}
	if id == "" || id == cfg.Main || s.isArchived(id) {
		return false
	}
	if !s.backgroundOn(cfg) || slices.Contains(s.background.backgroundRetiredIDs(), id) {
		return false
	}
	home := s.canonical(cfg.MachineID)
	bgMachine := s.canonical(cmp.Or(cfg.BackgroundSupervisorMachineID, cfg.MachineID))
	if bgMachine == "" {
		return false
	}
	onHome := home == "" || bgMachine == home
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
	s.holdPushes(sctx, c.SessionID)
	now := time.Now().UTC()
	s.availStartedBy(c.MachineID, c.SessionID, proto.SourceSupervision, now) // its first round, as every later one (availability.go)
	if _, err := s.updateSettings(sctx, func(v *Settings) error {
		v.BackgroundSupervisor, v.BackgroundSupervisorMachineID, v.BackgroundSupervisorAt = c.SessionID, c.MachineID, &now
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
	id := s.ownSupervisor(cfg)
	if id == cfg.Main || cfg.BackgroundSupervisorAnnounced {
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
