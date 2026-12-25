package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/cardburst"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/cardreceipt"
	"github.com/nwverse/persona/server/internal/assistant/cardreport"
	"github.com/nwverse/persona/server/internal/assistant/decisionbrief"
	"github.com/nwverse/persona/server/internal/assistant/ownercard"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/shellread"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Asks go to the supervisor first (docs/assistant/unified-entry.md "Asks go to the supervisor first"). A supervised
var askHoldFor = 5 * time.Minute

// askBusyMax bounds that pause: a turn still running this long after the card came is stuck, so the hold runs again.
var askBusyMax = time.Hour

// askRemindMax bounds how often a card parked with its task's supervisor (past its last rung) reminds that supervisor,
var askRemindMax = 3

// askRoute is where a pending card is on its way to the user: the conversations it goes through, nearest first (its
type askRoute struct {
	todo     string
	machine  string   // where its initial rung is (fallback when machines is empty)
	machines []string // per-rung canonical computer, parallel to ladder
	ladder   []string
	step     int
	routedAt time.Time // when this route began
	since    time.Time
	held     time.Time // when it reached this rung: askBusyMax counts from here
	// maybeTold: a question card restored after a restart. Whether the user was told of it is not kept, so should it
	maybeTold        bool
	delivered        bool      // this rung has actually received the card, rather than merely queued its signal
	deliveryFailedAt time.Time // current rung's relay could not be queued; equal to held, so a new rung clears it
	inTurn           time.Time // held when this rung was shown the card in its turn (cardShownInTurn): heldAsks leaves it out
	wakeInFlight     bool      // true while an A2A assistant wake carrying this card in-turn is in flight
	standaloneUntil  time.Time // when a permission with no open to-do becomes answerable in the app
	// A card that runs past its last rung goes back to its task's supervisor (reminded) and stays there (parked) until
	reminded, parked bool
	reminders        int
	// onChain: the card climbs the custody chain of the agent that raised it (card_route.go routeOnChain): ladder is
	onChain bool
	work    string
	tasks   []string // onChain: per rung, the A2A task an agent rung is asked on ("" for a conversation)
}

// shownInTurn says the rung the card waits at was shown it in its turn (cardShownInTurn).
func (r *askRoute) shownInTurn() bool { return !r.inTurn.IsZero() && r.inTurn.Equal(r.held) }
func (r *askRoute) at() string {
	if r == nil || r.step >= len(r.ladder) {
		return ""
	}
	return r.ladder[r.step]
}
func (r *askRoute) machineAt() string {
	if r == nil {
		return ""
	}
	if r.step >= 0 && r.step < len(r.machines) && r.machines[r.step] != "" {
		return r.machines[r.step]
	}
	return r.machine
}
func (s *Service) askLadderMachines(ctx context.Context, ladder []string, fallback string) []string {
	cfg := s.settings(ctx)
	out := make([]string, len(ladder))
	for i, rung := range ladder {
		m := s.directionMachine(ctx, cfg, rung)
		if m == "" {
			m = fallback
		}
		out[i] = s.canonical(m)
	}
	return out
}

// escalationBook keeps which cards the user got through an escalation, so their answers become the task's decisions
type escalationBook struct {
	loaded       bool
	escalated    map[string]escalatedCard // by interaction id
	fingerprints map[string]time.Time     // by canonical machine|session|kind|hash for recreated dialogs
}
type escalatedCard struct {
	todo     string
	at       time.Time
	explicit bool
	level    string
	key      string
	whyOwner string
	inApp    bool
}
type persistedEscalatedState = cardburst.EscalatedSnapshot

// escalatedKeep bounds how long an escalated card is remembered unanswered (it expired, was cancelled or its node went).
const (
	escalatedKeep    = 48 * time.Hour
	escalatedFPKeep  = 2 * time.Hour
	escalatedAsksKey = "assistant.escalated_asks.v1"
)

func (s *Service) escalatedFingerprint(ix proto.Interaction) string {
	machine := ix.MachineID
	if s.devs != nil && machine != "" {
		machine = s.devs.Canonical(machine)
	}
	return cardburst.EscalatedFingerprint(machine, ix)
}
func (s *Service) ensureEscalatedLoaded(ctx context.Context) {
	s.fleet.mu.Lock()
	if s.askUp.loaded {
		s.fleet.mu.Unlock()
		return
	}
	s.fleet.mu.Unlock()
	var stored persistedEscalatedState
	if st := s.store(); st != nil {
		if _, err := st.Setting(ctx, escalatedAsksKey, &stored); err != nil {
			s.logf("load escalated asks: %v", err)
			return
		}
	}
	now := time.Now()
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	if s.askUp.loaded {
		return
	}
	if s.askUp.escalated == nil {
		s.askUp.escalated = map[string]escalatedCard{}
	}
	if s.askUp.fingerprints == nil {
		s.askUp.fingerprints = map[string]time.Time{}
	}
	cardburst.RestoreEscalated(stored, now, escalatedKeep, escalatedFPKeep,
		func(id string) bool { _, ok := s.askUp.escalated[id]; return ok },
		func(id, todo string, at time.Time, explicit bool, level, key, whyOwner string, inApp bool) {
			s.askUp.escalated[id] = escalatedCard{todo: todo, at: at, explicit: explicit, level: level, key: key, whyOwner: whyOwner, inApp: inApp}
		},
		func(fp string) bool { _, ok := s.askUp.fingerprints[fp]; return ok },
		func(fp string, at time.Time) { s.askUp.fingerprints[fp] = at },
	)
	s.askUp.loaded = true
}
func (s *Service) snapshotEscalatedLocked(now time.Time) persistedEscalatedState {
	return cardburst.PruneAndSnapshotEscalated(now, escalatedKeep, escalatedFPKeep, len(s.askUp.escalated), len(s.askUp.fingerprints),
		func(keep func(string, string, time.Time, bool, string, string, string, bool) bool) {
			for id, c := range s.askUp.escalated {
				if !keep(id, c.todo, c.at, c.explicit, c.level, c.key, c.whyOwner, c.inApp) {
					delete(s.askUp.escalated, id)
				}
			}
		},
		func(keep func(string, time.Time) bool) {
			for fp, at := range s.askUp.fingerprints {
				if !keep(fp, at) {
					delete(s.askUp.fingerprints, fp)
				}
			}
		},
	)
}
func (s *Service) saveEscalatedAsks(ctx context.Context, snap persistedEscalatedState) {
	st := s.store()
	if st == nil {
		return
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := st.PutSetting(writeCtx, escalatedAsksKey, snap); err != nil {
		s.logf("save escalated asks: %v", err)
	}
}
func (s *Service) escalatedCardOf(ctx context.Context, ix proto.Interaction) (escalatedCard, bool) {
	s.ensureEscalatedLoaded(ctx)
	fp := s.escalatedFingerprint(ix)
	now := time.Now()
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	if c, ok := s.askUp.escalated[ix.ID]; ok && now.Sub(c.at) <= escalatedKeep {
		return c, true
	}
	if fp != "" {
		if at, ok := s.askUp.fingerprints[fp]; ok && now.Sub(at) <= escalatedFPKeep {
			return escalatedCard{at: at, explicit: true}, true
		}
	}
	return escalatedCard{}, false
}

// escalatedByID: card id itself went to the owner as an escalation (a fingerprint match is a recreated card).
func (s *Service) escalatedByID(ctx context.Context, id string) bool {
	s.ensureEscalatedLoaded(ctx)
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	c, ok := s.askUp.escalated[id]
	return ok && time.Since(c.at) <= escalatedKeep
}
func (s *Service) wasEscalated(ctx context.Context, ix proto.Interaction) bool {
	_, ok := s.escalatedCardOf(ctx, ix)
	return ok
}

// The owner's own cards by what they say (ownercard), and a node's shell card whose command only reads (shellread).
func userApproval(ix proto.Interaction) string                 { return ownercard.Approval(ix) }
func permissionClass(ix proto.Interaction) proto.DecisionClass { return ownercard.PermissionClass(ix) }
func readOnlyCommand(ix proto.Interaction) bool                { return shellread.PermissionCard(ix) }
func userScreen(ix proto.Interaction) string                   { return ownercard.Screen(ix) }
func supervisedScreen(ix proto.Interaction) bool               { return ownercard.SupervisedScreen(ix) }
func safeScreenDialog(ix proto.Interaction) bool               { return ownercard.SafeScreenDialog(ix) }

// screenTrustedStartup reports hub-verified startup trust for ix: the session already runs with
// bypassPermissions enabled or inside a directory covered by tasks.trust.
func (s *Service) screenTrustedStartup(ctx context.Context, ix proto.Interaction, live *proto.Session) bool {
	if ix.Kind != proto.IxScreen || ix.MachineID == "" || ix.SessionID == "" {
		return false
	}
	machine := s.canonical(ix.MachineID)
	var sess proto.Session
	hasSess := false
	if live != nil {
		sess, hasSess = *live, true
	} else if c, ok := s.nodeSession(machine, ix.SessionID); ok {
		sess, hasSess = c, true
	} else if c, ok := s.session(ctx, machine, ix.SessionID); ok {
		sess, hasSess = c, true
	}
	if hasSess && sess.PermissionMode == proto.ModeBypass {
		return true
	}
	cwd := strings.TrimSpace(ix.Cwd)
	if cwd == "" && hasSess {
		cwd = strings.TrimSpace(sess.Cwd)
	}
	if cwd == "" {
		return false
	}
	covered := s.trustCover(ctx)
	return ownercard.StartupFolderTrusted(hasSess, sess.PermissionMode, func(readonly bool) bool {
		return covered(trustFolderKey(PlanTask{Machine: machine, Cwd: cwd, Readonly: readonly}))
	})
}

func (s *Service) userScreenFor(ctx context.Context, ix proto.Interaction) string {
	return ownercard.ScreenForTrusted(ix, s.screenTrustedStartup(ctx, ix, nil))
}

func (s *Service) screenDecisionClassFor(ctx context.Context, sess proto.Session, ix proto.Interaction) proto.DecisionClass {
	return ownercard.ScreenClassForTrusted(ix, s.screenTrustedStartup(ctx, ix, &sess))
}

// dedicatedTaskWorkspaceCard resolves the Persona to-do owning the dedicated
func (s *Service) dedicatedTaskWorkspaceCard(ctx context.Context, ix proto.Interaction) (Todo, bool) {
	if ix.MachineID == "" || ix.SessionID == "" {
		return Todo{}, false
	}
	cwd := strings.TrimSpace(ix.Cwd)
	if cwd == "" {
		if c, ok := s.session(ctx, s.canonical(ix.MachineID), ix.SessionID); ok {
			cwd = strings.TrimSpace(c.Cwd)
		}
	}
	if cwd == "" {
		return Todo{}, false
	}
	return s.dedicatedTaskWorkspaceTodo(ctx, ix.MachineID, cwd)
}

// cardTask uses the worker's recorded task for a native child. The existing dedicated-workspace fallback still
func (s *Service) cardTask(ctx context.Context, ix proto.Interaction) (Todo, bool) {
	machine := s.canonical(ix.MachineID)
	if t, ok := s.taskOf(ctx, machine, ix.SessionID); ok {
		return t, true
	}
	if dispatch := s.cardDispatch(ctx, ix); dispatch != "" && dispatch != ix.SessionID {
		if t, ok := s.taskOf(ctx, machine, dispatch); ok {
			return t, true
		}
	}
	return s.dedicatedTaskWorkspaceCard(ctx, ix)
}

// ownerTurnQuestion is an Agent question the owner answers on the spot. They started this turn, and no open Persona
func (s *Service) ownerTurnQuestion(ctx context.Context, ix proto.Interaction) bool {
	if !ownercard.AgentQuestionForOwner(ix) || s.taskSupervisesTurn(ctx, ix) {
		return false
	}
	in := s.permissionTurnInput(ctx, ix)
	return in.err == nil && in.owner
}

// taskSupervisesTurn: an open Persona task is over the conversation that raised ix, or owns the workspace it runs in.
func (s *Service) taskSupervisesTurn(ctx context.Context, ix proto.Interaction) bool {
	if s.openTaskSupervises(ctx, ix) {
		return true
	}
	_, ok := s.dedicatedTaskWorkspaceCard(ctx, ix)
	return ok
}

// asksInOwnerTurn: an ask_user from session is asked in a turn the owner started (cardpolicy.OwnerStartedTurn) in a
// conversation of their own: not a guest's, a visitor's, the Inbox's or an extension's, nor one that was dispatched, a
// task supervises or an external event woke. Whatever cannot be read is not the owner's.
func (s *Service) asksInOwnerTurn(ctx context.Context, machine, session string) bool {
	ctx, cancel := context.WithTimeout(ctx, askOwnerLookup)
	defer cancel()
	ix, r := proto.Interaction{MachineID: machine, SessionID: session}, s.callerRestrictions(ctx, s.canonical(machine), session)
	if notOwner, known := s.notOwnerSession(ctx, machine, session); session == "" || notOwner || !known || r.guest || r.waking || r.failed ||
		s.cardDispatch(ctx, ix) != "" || s.taskSupervisesTurn(ctx, ix) {
		return false
	}
	items, read := s.lastTurnItems(withLiveHistoryRead(ctx), s.canonical(machine), session)
	return read && cardpolicy.OwnerStartedTurn(items, func(id string) bool { return s.turnResumeComponent().ResumedForOwner(ctx, session, id) })
}

// claimOwnerTurnQuestion stamps the ledger source and reports whether announce should hand ix to the owner.
func (s *Service) claimOwnerTurnQuestion(ix proto.Interaction) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if !s.ownerTurnQuestion(ctx, ix) {
		return false
	}
	s.cardAsks.Store(ix.ID, cardOwnerTurnQuestion)
	return true
}

// openTaskSupervises reports whether an open Persona task supervises machine/session. A failure to load the tasks
func (s *Service) openTaskSupervises(ctx context.Context, ix proto.Interaction) bool {
	if ix.MachineID == "" || ix.SessionID == "" {
		return false
	}
	if s.ensureTodosLoaded(ctx) != nil {
		return true
	}
	t, found := s.todoOfSession(ctx, s.canonical(ix.MachineID), cmp.Or(s.cardDispatch(ctx, ix), ix.SessionID))
	if !found || t.Supervision == nil {
		return false
	}
	switch t.Supervision.state(t) {
	case reviewAccepted, reviewCancelled:
		return false
	default:
		return true
	}
}

// routable: ix is a card a supervisor can decide on or pass up. Unparsed
func routable(ix proto.Interaction) bool {
	return cardpolicy.Routable(ix, asksForInput(ix))
}

// supervisorConversation identifies supervising sessions. Their ordinary internal
func (s *Service) supervisorConversation(ctx context.Context, session string) bool {
	role := s.supervisionRoleOf(ctx, session)
	return session != "" && (role.IsMain() || role.IsLeader() || role.IsBackground())
}

// askLadder is where a card of machine/sid's goes first: the conversations supervising its task, nearest first, the
func (s *Service) askLadder(ctx context.Context, ix proto.Interaction) (ladder []string, todo, home string, ok bool) {
	sid := ix.SessionID
	cfg := s.settings(ctx)
	if cfg.Main == "" || sid == "" || ix.Private {
		return nil, "", "", false
	}
	if s.hardOwnerOnlyDirect(ctx, ix) {
		return nil, "", "", false // hard owner-only cards go straight to the owner
	}
	// The asker is never a rung of its own card: a card that would wait on its own conversation (it supervises its
	defer func() {
		if ok {
			ladder = slices.DeleteFunc(ladder, func(rung string) bool { return rung == "" || rung == sid })
			ok = len(ladder) > 0
		}
	}()
	if s.supervisorConversation(ctx, sid) {
		if !routable(ix) || !s.internalCard(ix) || s.ownerStartedSupervisorPermission(ctx, ix) {
			return nil, "", "", false
		}
		to, home := s.internalReviewer(ctx, ix)
		if to == "" || home == "" || to == sid {
			return nil, "", "", false
		}
		return []string{to}, "", home, true
	}
	if s.ownerKeepsAgentCard(ctx, ix) {
		return nil, "", "", false // the owner answers their Agents' cards themselves (ask_owner.go)
	}
	ownerCard := s.ownersOwnCard(ctx, ix)
	if ownerCard {
		if dispatch := s.cardDispatch(ctx, ix); dispatch != "" && dispatch != sid {
			return nil, "", "", false
		}
	}
	t, found := s.cardTask(ctx, ix)
	if !found || t.Supervision == nil {
		return nil, "", "", false
	}
	switch t.Supervision.state(t) {
	case reviewAccepted, reviewCancelled:
		return nil, "", "", false
	}
	if t.Supervision.state(t) == reviewNeedsUser && !t.Supervision.assigned() {
		return nil, "", "", false
	}
	homeFor := func(id string) string { return s.canonical(s.directionMachine(ctx, cfg, id)) }
	lead := s.effectiveSupervisor(ctx, cfg, t)
	// An actual lead may deny or escalate an owner decision, never approve it.
	seat, leader := s.activeSupervisor(ctx, lead)
	if ix.Kind != proto.IxScreen && !leader && (ownerCard || userApproval(ix) != "") {
		return nil, "", "", false
	}
	if s.agentSupervised(t) {
		if ix.Kind != proto.IxScreen {
			return nil, "", "", false
		}
		lead, _ = s.supervisorAboveTask(ctx, t)
	}
	if ix.Kind == proto.IxScreen {
		if s.ixPolicy(ctx, ix).ConfirmOutbound || s.todoPolicy(ctx, t).ConfirmOutbound {
			return nil, "", "", false
		}
		if lead == "" || lead == cfg.Main {
			lead = s.ownSupervisor(cfg)
		}
		// Side conversations supervise their own work too. Resolve the same
		to := s.digestTarget(ctx, cfg, superviseSignal{Todo: t.ID, Kind: sigAsk, To: lead})
		return []string{to}, t.ID, homeFor(to), to != ""
	}
	if leader || s.sideAskSupervisor(ctx, cfg, t, lead) {
		// A main-space assignment keeps its designated reviewer. Space cards climb the full chain.
		space := seat.Space
		if space == "" {
			space, _ = s.conversationSpace(ctx, lead)
		}
		chain := s.supervisors(ctx).SupervisionChainAbove(ctx, lead, space)
		if space == "" && !seat.IsSpace() && t.Supervision.assigned() {
			chain = chain[:min(1, len(chain))]
		}
		return chain, t.ID, homeFor(lead), true
	}
	own := s.ownSupervisor(cfg)
	return []string{own}, t.ID, homeFor(own), true
}

// ladderRoutable is routable for a supervised task's ladder (routeAsk, restoreRoute, waitingCards). A work card that
// only states what its agent waits for goes up too: its supervisor can act on it, and the ladder holds and reminds,
// where handNonOwnerCard would hold it until it expires. A custody chain keeps routable.
func ladderRoutable(ix proto.Interaction) bool {
	return routable(ix) || ix.Kind == proto.IxQuestion && ix.ToolName == workCardTool && len(ix.Questions) > 0
}

// sideAskSupervisor reports whether lead is a side conversation that can supervise non-screen interaction cards
func (s *Service) sideAskSupervisor(ctx context.Context, cfg Settings, t Todo, lead string) bool {
	machine := s.directionMachine(ctx, cfg, lead)
	if machine == "" || !s.sideSupervisor(ctx, lead) || isFormerMain(cfg, lead) {
		return false
	}
	if _, reports := s.reporterOf(ctx, lead); reports || s.isArchived(lead) {
		return false
	}
	inbox, known := s.inboxOrigin(ctx, machine, lead)
	if !known || inbox {
		return false
	}
	if _, guest, err := s.guestOf(ctx, machine, lead); err != nil || guest {
		return false
	}
	if d, _, loaded := s.directionSnapshot(ctx, lead); loaded && d.Outside != nil {
		return false
	}
	if c, ok := s.session(ctx, machine, lead); ok {
		return c.Assistant && !c.IsDeleted() && !c.Archived && !runtimeSessionLacksSupervisionPolicy(c)
	}
	if !t.Supervision.assigned() {
		return false
	}
	if d, ok := s.device(ctx, machine); !ok || !d.Online || !d.Reachable {
		return true
	}
	list, err := s.sessions(ctx, machine)
	if err != nil {
		return true
	}
	for _, c := range list {
		if c.SessionID == lead {
			return c.Assistant && !c.IsDeleted() && !c.Archived && !runtimeSessionLacksSupervisionPolicy(c)
		}
	}
	if _, deleted, err := s.deletedConversation(ctx, machine, lead); err == nil && deleted {
		return false
	}
	return !taskapp.SideRuntimeInventoryReady(lead, "", list)
}

// ownerAuthLinkQuestion reports whether ix asks the owner to open an external login / OAuth / SSO authorization URL.
func ownerAuthLinkQuestion(ix proto.Interaction) bool {
	return cardpolicy.OwnerAuthLinkQuestion(ix)
}

// routeAsk sends new card ix to its supervisor instead of the user (announce); false when it is not one to route.
func (s *Service) routeAsk(ix proto.Interaction) bool {
	if !ix.Private {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		direct := s.hardOwnerOnlyDirect(ctx, ix)
		if direct {
			s.tellDirectOwner(ctx, ix)
			cancel()
			return true
		}
		cancel()
	}
	if s.activeInternalCard(ix) {
		return s.handNonOwnerCard(ix)
	}
	if !ladderRoutable(ix) {
		return false
	}
	forget := func() {}
	if !routable(ix) { // the same statement again after its supervisor had it: the owner's, not another wake (claimDelegate)
		lookup, done := context.WithTimeout(context.Background(), 3*time.Second)
		if s.escalatedByID(lookup, ix.ID) { // announced again after a restart: the owner's still, on the app only
			done()
			s.tellApps(ix)
			return true
		}
		f, fresh := s.claimDelegate(lookup, ix)
		done()
		if !fresh {
			s.repeatToOwner(ix)
			return true
		}
		forget = f
	}
	s.supervise.routingMu.Lock()
	defer s.supervise.routingMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if s.wasEscalated(ctx, ix) {
		forget()
		return false
	}
	ladder, todo, home, ok := s.askLadder(ctx, ix)
	if !ok {
		forget()
		return false
	}
	machines := s.askLadderMachines(ctx, ladder, home)
	s.fleet.mu.Lock()
	p := s.fleet.interactions[ix.ID]
	if p == nil || p.claimed || p.told || !p.ix.CreatedAt.Equal(ix.CreatedAt) {
		s.fleet.mu.Unlock()
		forget()
		return true
	}
	now := time.Now()
	p.route = &askRoute{todo: todo, machine: home, machines: machines, ladder: ladder, routedAt: now, since: now, held: now}
	p.ix.Delegating = true
	s.fleet.mu.Unlock()
	shown := ix
	shown.Delegating = true
	s.show(shown)
	s.workEvent(ix.MachineID, ix.SessionID, "ask_routed", map[string]any{"to": ladder[0], "kind": ix.Kind, "todo": todo, "id": ix.ID})
	if !routable(ix) {
		s.rememberDelegated(ix) // a restart keeps the statement as the supervisor's, so its repeat still goes to the owner
	}
	if v, suppressed := s.cardBurstTracker().ShouldSuppressNotification(ix.ID); suppressed {
		s.noteCardBurstCoalesced(ix, v, "supervisor_route")
	} else {
		s.signalAsk(todo, ladder[0], ix, 0)
	}
	return true
}

// repeatToOwner gives the owner a statement work card its session raised again after its supervisor had it. It is
// recorded as an escalation is (ringAsks), so the needs-you watch, the supervision signals and a restart leave it there.
func (s *Service) repeatToOwner(ix proto.Interaction) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	s.ensureEscalatedLoaded(ctx) // ringAsks saves the whole record
	t, _ := s.cardTask(ctx, ix)
	s.workEvent(ix.MachineID, ix.SessionID, "ask_repeat_to_owner", map[string]any{"id": ix.ID, "todo": t.ID})
	s.ringAsks(t.ID, []string{ix.ID}, nil, escalation{level: assistantwire.LevelP1})
}

// signalAsk tells conversation to that task todo's card ix (step: the rung it reached) waits for it: in its turn at its
func (s *Service) signalAsk(todo, to string, ix proto.Interaction, step int) {
	if s.relays.setup.Unreachable().Has(to) { // as relayChainCard (#38697)
		go s.askTick(time.Now())
		return
	}
	var machine string
	held := time.Time{}
	s.fleet.mu.Lock()
	if p := s.fleet.interactions[ix.ID]; p != nil && p.route != nil && p.route.at() == to {
		held, machine = p.route.held, p.route.machineAt()
	}
	s.fleet.mu.Unlock()
	if !held.IsZero() {
		ctx := context.Background()
		text := routedCardRelay(ix, s.inputCardSource(ix, false), held, prompts.RoutedCard{Language: string(s.lang(ctx)), Supervisory: true}).Text
		s.a2aInTurn.Hold(to, "card:"+ix.ID, time.Now(), inTurnNote{Card: ix.ID, At: held, Text: text})
		s.signalInTurn(ctx, machine, to)
	}
	if s.askAlreadyQueued(todo, to) {
		return
	}
	s.signal(superviseSignal{Todo: todo, Kind: sigAsk, To: to, Machine: ix.MachineID, Session: ix.SessionID, Key: fmt.Sprintf("%s@%d", ix.ID, step)})
}

// quietRemind is the timeout of card ix of task todo past its last rung: instead of ringing the user, supervisor to
func (s *Service) quietRemind(todo, to string, ix proto.Interaction, nth int) {
	s.logf("ask %s of task %s: not handled in time; not pushed to the user, %s reminded (%d/%d)", ix.ID, todo, to, nth, askRemindMax)
	s.workEvent(ix.MachineID, ix.SessionID, "ask_quiet_reminded", map[string]any{"to": to, "kind": ix.Kind, "todo": todo, "id": ix.ID, "nth": nth})
	key := ix.ID + "@remind"
	if nth > 1 {
		key += strconv.Itoa(nth)
	}
	s.signal(superviseSignal{Todo: todo, Kind: sigAsk, To: to, Machine: ix.MachineID, Session: ix.SessionID, Key: key})
}

// heldAsks are the cards of task todo waiting with conversation to, oldest first, as a supervision entry lists them.
func (s *Service) heldAsks(todo, to string) []prompts.SuperviseAsk {
	var list supervisequeue.HeldAsks
	s.fleet.mu.Lock()
	now := time.Now()
	for _, p := range s.fleet.interactions {
		if r := p.route; r != nil && r.todo == todo && r.at() == to && !r.shownInTurn() {
			pending := !p.claimed && !p.told && p.answerDelivery.IsOpen()
			list.Add(p.ix, r.step, r.reminded, pending, now)
		}
	}
	s.fleet.mu.Unlock()
	return list.Render(s.machineName, noticeAsk)
}

// hasInFlightWakeAsk reports whether task todo has a pending card at rung to currently carried by an in-flight A2A
func (s *Service) hasInFlightWakeAsk(todo, to string) bool {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	for _, p := range s.fleet.interactions {
		if r := p.route; r != nil && !p.claimed && !p.told && r.todo == todo && r.at() == to && r.wakeInFlight {
			return true
		}
	}
	return false
}

// routedSessions are the agents with a card on its way up: their needs_you is the card's entry already.
func (s *Service) routedSessions() map[[2]string]bool {
	out := map[[2]string]bool{}
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	for _, p := range s.fleet.interactions {
		if p.route != nil && !p.claimed {
			out[[2]string{p.ix.MachineID, p.ix.SessionID}] = true
			if s.devs != nil { // the watch has the task's agents under their canonical machine
				out[[2]string{s.devs.Canonical(p.ix.MachineID), p.ix.SessionID}] = true
			}
		}
	}
	return out
}

// escalatedUserSessions are the agents whose pending interaction was already escalated to the user
func (s *Service) escalatedUserSessions() map[[2]string]bool {
	out := map[[2]string]bool{}
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	for _, p := range s.fleet.interactions {
		_, wasEsc := s.askUp.escalated[p.ix.ID]
		if p.claimed || !p.told && !wasEsc { // one restored after a restart is not told again, and still the owner's
			continue
		}
		if p.ix.Delegate != nil || wasEsc {
			out[[2]string{p.ix.MachineID, p.ix.SessionID}] = true
			if s.devs != nil {
				out[[2]string{s.devs.Canonical(p.ix.MachineID), p.ix.SessionID}] = true
			}
		}
	}
	return out
}

// routedTo: pending card id is on its way up and with conversation self now, or with one below it (the main
func (s *Service) routedTo(id, self string, main bool) (string, bool) {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	p := s.fleet.interactions[id]
	if p == nil || p.route == nil || p.claimed || self == p.ix.SessionID || p.route.step >= len(p.route.ladder) {
		return "", false
	}
	if r := p.route; r.onChain {
		// Custody decides who answers: the conversation that dispatched the agent, the lead of its space and main (the
		if main || slices.Contains(r.ladder, self) {
			return cmp.Or(r.todo, r.work), true
		}
		return "", false
	}
	if !main && !slices.Contains(p.route.ladder[p.route.step:], self) {
		return "", false
	}
	return p.route.todo, true
}

// askTick moves each card held past askHoldFor one rung up, to the next conversation. The time a card has spent with
func (s *Service) askTick(now time.Time) {
	s.supervise.askTickMu.Lock()
	defer s.supervise.askTickMu.Unlock()
	type up struct {
		todo, to string
		ix       proto.Interaction
		step     int
		reason   string
	}
	var ups, reminds []up
	var chained []chainUp
	var standalone, rehand []proto.Interaction
	type ownerCandidate struct {
		id, todo string
		ix       proto.Interaction
		parked   bool
	}
	var ownerCandidates []ownerCandidate
	toUser, toOwner := map[string][]string{}, map[string][]string{}
	dead, why := s.relays.setup.Unreachable(), i18n.T(s.lang(context.Background()), "assistant-supervisors.unreachable")
	s.fleet.mu.Lock()
	for id, p := range s.fleet.interactions {
		r := p.route
		if r == nil || p.claimed {
			continue
		}
		// A rung whose conversation takes no message is passed at once; with none left to go to, the owner decides (#38697).
		if dead.Has(r.at()) && !cardpolicy.RungLeft(r.step, len(r.ladder), r.onChain, r.parked, func(i int) bool { return dead.Has(r.ladder[i]) }) {
			p.ix.Delegate = cardpolicy.WithOwnerReason(p.ix.Delegate, why)
			if !cardpolicy.InternalQuestion(p.ix) {
				toOwner[cmp.Or(r.todo, r.work)] = append(toOwner[cmp.Or(r.todo, r.work)], id) // a chain card's task, as routedTo has it
				continue
			}
			r.standaloneUntil = now // nobody can review it: its hold ends here, below, without a push
		}
		if !r.standaloneUntil.IsZero() {
			if !now.Before(r.standaloneUntil) && now.Before(p.ix.ExpiresAt) {
				p.route = nil
				p.ix.Delegating = false
				standalone = append(standalone, p.ix)
			}
			continue
		}
		if len(r.ladder) == 0 {
			if p.ix.Kind == proto.IxScreen {
				// Terminal questions stay with their supervisor until explicit escalation; never hand to user.
				continue
			}
			if s.internalCard(p.ix) {
				p.route = nil
				p.ix.Delegating = false
				rehand = append(rehand, p.ix)
			} else {
				toUser[r.todo] = append(toUser[r.todo], id)
			}
			continue
		}
		ownerOnly := p.ix.Kind == proto.IxPermission || p.ix.Kind == proto.IxPlan
		release := ownerOnly && !r.parked && r.step+1 < len(r.ladder) && r.needsYouLocked(s)
		if !release {
			// cardpolicy pauses a busy rung's hold, and moves an idle, failed or nearly expired undelivered chain
			shown := r.onChain && r.delivered || !r.onChain && r.shownInTurn()
			action := cardpolicy.AskCardHold(now, r.held, r.since, p.ix.ExpiresAt, r.onChain, shown, r.busyLocked(s), r.deliveryFailedAt.Equal(r.held), dead.Has(r.at()), askHoldFor, askBusyMax)
			if action != cardpolicy.HoldMove {
				if action == cardpolicy.HoldPause {
					r.since = now
				}
				continue
			}
		}
		if r.onChain {
			// A chain card climbs one conversation; at the main conversation it waits there. Never the user.
			from := r.at()
			if to, machine, step := s.climbChainCardLocked(r, now); to != "" {
				chained = append(chained, chainUp{ix: p.ix, from: from, to: to, machine: machine, step: step, held: r.held})
			}
			continue
		}
		if !r.parked && r.step+1 < len(r.ladder) {
			r.step++
			r.since, r.held, r.delivered, r.wakeInFlight = now, now, false, false
			reason := fmt.Sprintf("not handled in %v", askHoldFor)
			if release {
				reason = "its supervisor needs the user"
			}
			ups = append(ups, up{r.todo, r.at(), p.ix, r.step, reason})
			continue
		}
		if !p.ix.Private && cardpolicy.MayBeHardOwnerOnly(p.ix) {
			r.since, r.held, r.delivered, r.wakeInFlight = now, now, false, false
			ownerCandidates = append(ownerCandidates, ownerCandidate{id: id, todo: r.todo, ix: p.ix, parked: r.parked})
			continue
		}
		if r.parked {
			r.since, r.held = now, now
			if r.reminders < askRemindMax {
				r.reminders++
				reminds = append(reminds, up{r.todo, r.at(), p.ix, r.reminders, ""})
			}
			continue
		}
		// Past its last rung: back to the task's supervisor, not the user, and kept there.
		r.step, r.reminded, r.parked, r.reminders = 0, true, true, 1
		r.since, r.held, r.delivered, r.wakeInFlight = now, now, false, false
		reminds = append(reminds, up{r.todo, r.ladder[0], p.ix, 1, ""})
	}
	s.fleet.mu.Unlock()
	if len(ownerCandidates) > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		for _, c := range ownerCandidates {
			if s.hardOwnerOnlyDirect(ctx, c.ix) {
				s.stampHardOwnerClass(ctx, c.ix)
				s.workEvent(c.ix.MachineID, c.ix.SessionID, "ask_owner_fallback", map[string]any{"id": c.id, "todo": c.todo, "kind": c.ix.Kind})
				toUser[c.todo] = append(toUser[c.todo], c.id)
				continue
			}
			s.fleet.mu.Lock()
			if p := s.fleet.interactions[c.id]; p != nil && !p.claimed && p.route != nil && len(p.route.ladder) > 0 {
				r := p.route
				if c.parked {
					if r.reminders < askRemindMax {
						r.reminders++
						reminds = append(reminds, up{r.todo, r.at(), p.ix, r.reminders, ""})
					}
				} else {
					r.step, r.reminded, r.parked, r.reminders = 0, true, true, 1
					reminds = append(reminds, up{r.todo, r.ladder[0], p.ix, 1, ""})
				}
			}
			s.fleet.mu.Unlock()
		}
	}
	for _, u := range ups {
		s.logf("ask %s: %s, up to %s", u.ix.ID, u.reason, u.to)
		s.signalAsk(u.todo, u.to, u.ix, u.step)
	}
	for _, u := range reminds {
		s.quietRemind(u.todo, u.to, u.ix, u.step)
	}
	s.climbChainCards(chained)
	for todo, ids := range toUser {
		s.logf("asks %v of task %s: no supervisor holds them, to the user", ids, todo)
		s.ringAsks(todo, ids, nil, escalation{})
	}
	for todo, ids := range toOwner {
		s.logf("asks %v of task %q: no conversation they could go to takes messages, to the user", ids, todo)
		s.ringAsks(todo, ids, nil, escalation{level: assistantwire.LevelP1}) // recorded as an escalation, as repeatToOwner does
	}
	for _, ix := range rehand {
		if !s.handNonOwnerCard(ix) {
			s.tell(ix)
		}
	}
	for _, ix := range standalone {
		s.show(ix) // Restore the app controls without sending an alert to another surface.
		s.releaseUnreviewed(ix.ID)
	}
}

// needsYouLocked: the published state says the conversation holding the card needs the user itself, so it cannot
func (r *askRoute) needsYouLocked(s *Service) bool {
	to := r.at()
	machine := r.machineAt()
	if to == "" || machine == "" {
		return false
	}
	mk, ok := s.fleet.stateMarks.Get(machine, to)
	return ok && mk.State() == proto.StateNeedsYou
}

// busyLocked: the conversation the card waits with is on a turn now, as the state the apps show it says: it is working
func (r *askRoute) busyLocked(s *Service) bool {
	to := r.at()
	machine := r.machineAt()
	if to == "" || machine == "" {
		return false
	}
	mk, ok := s.fleet.stateMarks.Get(machine, to)
	return ok && mk.State() == proto.StateWorking
}

// ringAsks tells the user of task todo's cards ids, still pending and not told yet, as one: the apps get each card
func (s *Service) ringAsks(todo string, ids []string, d *proto.Delegate, esc escalation) []proto.Interaction {
	var list []proto.Interaction
	maybeTold := map[string]bool{}
	s.fleet.mu.Lock()
	for _, id := range ids {
		p := s.fleet.interactions[id]
		if p == nil || p.claimed || p.told {
			continue
		}
		if p.route != nil && p.route.maybeTold {
			maybeTold[id] = true
		}
		p.route = nil
		p.ix.Delegating = false
		if esc.level != "" {
			p.ix.PushLevel = esc.level
		}
		if d != nil {
			c := *d
			p.ix.Delegate = &c
		}
		list = append(list, p.ix)
	}
	var persistSnap *persistedEscalatedState
	if len(list) > 0 {
		if s.askUp.escalated == nil {
			s.askUp.escalated = map[string]escalatedCard{}
		}
		if s.askUp.fingerprints == nil {
			s.askUp.fingerprints = map[string]time.Time{}
		}
		now := time.Now()
		explicit := d != nil || esc.level != "" || esc.key != "" || esc.whyOwner != ""
		for _, ix := range list {
			s.askUp.escalated[ix.ID] = escalatedCard{todo: todo, at: now, explicit: explicit, level: esc.level, key: esc.key, whyOwner: esc.whyOwner}
			if fp := s.escalatedFingerprint(ix); fp != "" {
				s.askUp.fingerprints[fp] = now
			}
		}
		snap := s.snapshotEscalatedLocked(now)
		persistSnap = &snap
	}
	s.fleet.mu.Unlock()
	if persistSnap != nil {
		s.saveEscalatedAsks(context.Background(), *persistSnap)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].CreatedAt.Before(list[j].CreatedAt) })
	s.tellRungAsks(list, d != nil, maybeTold, esc)
	return list
}

// tellRungAsks publishes cards after their routes have been released under fleet.mu.
func (s *Service) tellRungAsks(list []proto.Interaction, explicit bool, maybeTold map[string]bool, esc escalation) {
	pushed := false
	for _, ix := range list {
		if explicit {
			ix = s.suggestOnCard(ix) // a card a supervisor passed up may offer a standing rule (rule_suggest.go)
		}
		ix = s.tellApps(ix)
		if !explicit && (maybeTold[ix.ID] || s.quietSession(ix.MachineID, ix.SessionID)) {
			continue // a question that may have rung before, or a quiet task's: the apps, no second push
		}
		switch {
		case esc.held:
			s.recordConfirmationNotification(ix)
			s.heldAnnounced(ix.ID) // no Feishu card or channel message, now or when the channels catch up
			if !pushed {
				s.notifyInteractionAt(ix, s.machineName(ix.MachineID), false, esc.level, esc.key, esc.whyOwner)
			}
		case esc.level != "":
			s.recordConfirmationNotification(ix)
			if !pushed && !s.muted(ix.MachineID, ix.SessionID) {
				s.notifyInteractionAt(ix, s.machineName(ix.MachineID), s.fleetLive().LinkCovers(ix), esc.level, esc.key, esc.whyOwner)
				go s.threadAgentAsks(ix)
			}
			s.InteractionAnnounced(context.Background(), InteractionAnnounced{Interaction: ix})
		default:
			s.tellUser(ix, !pushed)
		}
		pushed = true
	}
}

// waitingCards are the pending cards of task t's agents the user has not been told of: held by a supervisor, or put
func (s *Service) waitingCards(t Todo, terminalOnly bool) []string {
	agents := map[[2]string]bool{}
	for _, a := range t.Agents {
		if a.ReleasedAt == nil && a.DismissedAt == nil {
			agents[[2]string{a.MachineID, a.SessionID}] = true
		}
	}
	var ids []string
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	for id, p := range s.fleet.interactions {
		if terminalOnly && p.ix.Kind != proto.IxScreen || p.ix.Kind == proto.IxScreen && p.route == nil {
			continue
		}
		if p.claimed || p.told || !ladderRoutable(p.ix) || p.route == nil && p.ix.Delegating {
			continue // the user's already, or the assistant deciding on it for them (fleet_delegate.go): it tells the user itself
		}
		mid := p.ix.MachineID
		if s.devs != nil {
			mid = s.devs.Canonical(mid)
		}
		if p.route != nil && p.route.todo == t.ID || agents[[2]string{mid, p.ix.SessionID}] {
			ids = append(ids, id)
		}
	}
	return ids
}

// ---- ask_escalate (prompts/mcp/agents) ----
type escalation struct {
	level, key, whyOwner string
	held                 bool
}

func escalateLevel(why string, p0 bool) string { return cardburst.EscalateLevel(why, p0) }

// askEscalateArgs is what ask_escalate is called with, checked and trimmed (parseAskEscalateArgs).
type askEscalateArgs struct {
	// RawTodoID is todo_id as the model wrote it: the unknown-task error names it so, with its spaces.
	RawTodoID                 string
	TodoID, InteractionID     string
	Reason, Recommend         string
	PriorDecision, NewContext string
	Links                     []visualLink
	WhyOwner                  string
	P0                        bool
}

// parseAskEscalateArgs checks exactly one of todo_id and interaction_id, a known why_owner and a reason; the judgment evaluation reads calls with it too.
func parseAskEscalateArgs(args json.RawMessage) (askEscalateArgs, error) {
	var a struct {
		Link          string       `json:"link"`
		Links         []visualLink `json:"links"`
		TodoID        string       `json:"todo_id"`
		InteractionID string       `json:"interaction_id"`
		Reason        string       `json:"reason"`
		Recommend     string       `json:"recommend"`
		PriorDecision string       `json:"prior_decision"`
		NewContext    string       `json:"new_context"`
		WhyOwner      string       `json:"why_owner"`
		P0            bool         `json:"p0"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return askEscalateArgs{}, fmt.Errorf("arguments: %w", err)
	}
	todoID, interactionID := strings.TrimSpace(a.TodoID), strings.TrimSpace(a.InteractionID)
	if (todoID == "") == (interactionID == "") {
		return askEscalateArgs{}, errors.New("provide exactly one of todo_id and interaction_id")
	}
	a.WhyOwner = strings.TrimSpace(a.WhyOwner)
	if a.WhyOwner != "" && !slices.Contains(whyOwners, a.WhyOwner) {
		return askEscalateArgs{}, fmt.Errorf("why_owner is one of %s", strings.Join(whyOwners, ", "))
	}
	const escalateReasonMaxRunes = 600
	reason, recommend := clip(cleanDecisionText(a.Reason), escalateReasonMaxRunes), clip(oneLine(a.Recommend), 120)
	priorDecision := clip(cleanDecisionText(a.PriorDecision), 1000)
	newContext := clip(cleanDecisionText(a.NewContext), 1000)
	if reason == "" {
		return askEscalateArgs{}, errors.New("reason is required: in a sentence, what the user is to decide")
	}
	links, linkErr := cardreport.HTTPOnly(a.Link, a.Links)
	if linkErr != nil {
		return askEscalateArgs{}, linkErr
	}
	return askEscalateArgs{
		RawTodoID: a.TodoID, TodoID: todoID, InteractionID: interactionID, Reason: reason, Recommend: recommend, PriorDecision: priorDecision, NewContext: newContext, Links: links, WhyOwner: a.WhyOwner, P0: a.P0}, nil
}

// toolAskEscalate hands the user a task's waiting cards or one taskless card held by the caller.
func (s *Service) toolAskEscalate(ctx context.Context, self string, args json.RawMessage) (string, error) {
	p, err := parseAskEscalateArgs(args)
	if err != nil {
		return "", err
	}
	todoID, interactionID, reason, recommend := p.TodoID, p.InteractionID, p.Reason, p.Recommend
	d := proto.Delegate{Reason: reason, Recommend: recommend, Links: p.Links, WhyNow: decisionbrief.ContextText(s.lang(ctx), p.PriorDecision, p.NewContext)}
	esc := escalation{level: escalateLevel(p.WhyOwner, p.P0), whyOwner: p.WhyOwner}
	esc.held = esc.level != assistantwire.LevelP0 && s.quietModeOn(ctx)
	if _, card := s.pendingIx(todoID); card || interactionID != "" { // a card's id passed as todo_id escalates that card
		return s.escalateStandaloneAsk(ctx, self, interactionID+todoID, d, esc, p.PriorDecision, p.NewContext) // parseAskEscalateArgs keeps one of the two
	}
	if s.ensureTodosLoaded(ctx) != nil {
		return "", errTodosUnavailable
	}
	t, ok := s.todoNow(todoID)
	if !ok || t.DoneAt != nil || t.Supervision == nil {
		return "", fmt.Errorf("no open supervised task %s", p.RawTodoID)
	}
	terminalOnly := false
	main := s.isMain(ctx, self)
	if !main && t.Supervision.Supervisor != self && !s.backgroundSupervises(ctx, self, t) {
		above, _ := s.supervisorAboveTask(ctx, t)
		if above == "" || above != self {
			return "", fmt.Errorf("task %s is not yours to supervise: its supervisor or the main conversation escalates its cards", t.ID)
		}
		terminalOnly = true // The conversation above a worker's leader can escalate only its routed terminal question.
	}
	ids := s.waitingCards(t, terminalOnly)
	if len(ids) == 0 {
		return "", fmt.Errorf("task %s has no card waiting that the user has not been told of", t.ID)
	}
	if !main && !terminalOnly && p.WhyOwner == "" && s.conversationSpaces(ctx, []string{self})[self].space != "" {
		return s.climbTaskAsks(ctx, t.ID, self, ids, d) // M4: a space's conversation hands them up its chain, not to the owner
	}
	targets := make([]proto.Interaction, 0, len(ids))
	for _, id := range ids {
		if ix, ok := s.pendingIx(id); ok {
			targets = append(targets, ix)
		}
	}
	if err := decisionbrief.ForEscalation(ctx).CheckEscalation(targets, p.PriorDecision, p.NewContext, recommend); err != nil {
		return "", err
	}
	rung := s.ringAsks(t.ID, ids, &d, esc)
	if len(rung) == 0 {
		return "", fmt.Errorf("task %s has no card waiting any more", t.ID)
	}
	if esc.held {
		s.logf("ask_escalate of task %s by %s: low-distraction mode, why_owner %q: %d card(s) to the Needs you list, not pushed", t.ID, self, p.WhyOwner, len(rung))
	}
	// ringAsks already handed these cards to the owner. Keep the audit record
	// without scheduling a second conversation to handle the same question.
	for _, ix := range rung {
		s.recordAskEscalation(ix, self, t.ID, recommend, esc)
	}
	if err := s.promoteSupervision(self); err != nil {
		s.logf("ask_escalate: promote supervision hold for %s failed: %v; releasing hold fail-open", short(self), err)
		if relErr := s.releasePushes(ctx, self); relErr != nil {
			s.logf("ask_escalate: fail-open release hold for %s also failed: %v", short(self), relErr)
		}
	}
	if esc.held {
		return fmt.Sprintf("Low-distraction mode is on and this is not the user's alone (why_owner %q, no p0): %d card(s) of task %s "+"went to their Needs you list and briefing without a push, with your reason and recommendation. Their answers go to the "+
			"agents and are kept as the task's decisions; don't ask them the same again. These cards cannot be escalated again: "+"next time, when the user must act on it themselves now, escalate with p0 or the right why_owner from the start.", p.WhyOwner, len(rung), t.ID), nil
	}
	return fmt.Sprintf("The user is asked now: %d card(s) of task %s went to them as one, with your reason and "+"recommendation. Their answers go to the agents and are kept as the task's decisions; don't ask them the same again.", len(rung), t.ID), nil
}
func (s *Service) escalateStandaloneAsk(ctx context.Context, self, id string, d proto.Delegate, esc escalation, priorDecision, newContext string) (string, error) {
	policy := decisionbrief.ForEscalation(ctx) // Resolve discovery before taking the fleet lock.
	s.fleet.mu.Lock()
	p := s.fleet.interactions[id]
	if self == "" || p == nil || p.claimed || p.told || !p.answerDelivery.IsOpen() || p.route == nil || !time.Now().Before(p.ix.ExpiresAt) || p.ix.SessionID == self || p.route.at() != self {
		s.fleet.mu.Unlock()
		return "", fmt.Errorf("interaction %s is not a pending card held by you", id)
	}
	if todo := p.route.todo; todo != "" {
		s.fleet.mu.Unlock()
		return "", fmt.Errorf("interaction %s belongs to a task; escalate with todo_id %s", id, todo)
	}
	if text, handled, err := s.escalateChainAskLocked(ctx, p, self, esc); handled {
		return text, err // a chain card climbs its custody chain; it stops at the main conversation (card_route.go)
	}
	if err := policy.CheckEscalation([]proto.Interaction{p.ix}, priorDecision, newContext, d.Recommend); err != nil {
		s.fleet.mu.Unlock()
		return "", err
	}
	route := *p.route
	ix := p.ix
	ix.Delegating, ix.Delegate, ix.PushLevel = false, &d, esc.level
	if ix.Resumable {
		// Save before releasing authority. Restoration must see the same handoff.
		if err := s.saveStandaloneHandoff(ctx, ix); err != nil {
			s.fleet.mu.Unlock()
			return "", fmt.Errorf("could not save the card handoff: %w", err)
		}
	}
	p.route, p.told, p.handedToOwner = nil, true, true
	p.ix.Delegating, p.ix.Delegate, p.ix.PushLevel = ix.Delegating, ix.Delegate, ix.PushLevel
	if s.askUp.escalated == nil {
		s.askUp.escalated = map[string]escalatedCard{}
	}
	now := time.Now()
	s.askUp.escalated[ix.ID] = escalatedCard{at: now, explicit: true, level: esc.level, key: esc.key, whyOwner: esc.whyOwner}
	snap := s.snapshotEscalatedLocked(now)
	s.fleet.mu.Unlock()
	s.saveEscalatedAsks(context.Background(), snap)
	s.retireRoutedCardWakes(ctx, self, id, route)
	s.tellRungAsks([]proto.Interaction{ix}, true, nil, esc)
	s.recordAskEscalation(ix, self, "", d.Recommend, esc)
	if err := s.promoteSupervision(self); err != nil {
		s.logf("ask_escalate: promote supervision hold for %s failed: %v; releasing hold fail-open", short(self), err)
		if relErr := s.releasePushes(ctx, self); relErr != nil {
			s.logf("ask_escalate: fail-open release hold for %s also failed: %v", short(self), relErr)
		}
	}
	if esc.held {
		return "The card is in the user's Needs you list and briefing without a push, with your reason and recommendation.", nil
	}
	return "The user is asked now, with your reason and recommendation.", nil
}

type standaloneHandoffStore interface {
	SaveInteractionHandoff(context.Context, proto.Interaction) error
}

func (s *Service) saveStandaloneHandoff(ctx context.Context, ix proto.Interaction) error {
	st, ok := s.store().(standaloneHandoffStore)
	if !ok {
		return errNoTable
	}
	ctx, cancel := context.WithTimeout(ctx, historyTimeout)
	defer cancel()
	return st.SaveInteractionHandoff(ctx, ix)
}
func (s *Service) recordAskEscalation(ix proto.Interaction, self, todo, recommend string, esc escalation) {
	// Card, kind and recommend are what a suggested rule counts the owner's answer against (rule_suggest.go).
	s.workEvent(ix.MachineID, ix.SessionID, "ask_escalated", map[string]any{"by": self, "todo": todo, "card": ix.ID, "kind": ix.Kind, "recommend": recommend, "why_owner": esc.whyOwner, "level": esc.level, "held": esc.held})
}

// ---- the answers, as the task's decisions ----
func (s *Service) askAnswered(ctx context.Context, todo, self string, ix proto.Interaction, answers map[string]string, reason string) {
	st := s.todoDB()
	if st == nil || todo == "" {
		return
	}
	at := decisionNow()
	insertCtx := s.cardThreadCtx(ctx, todo, ix)
	wrote := false
	for i, q := range ix.Questions {
		c := decisionText(answers[q.Question])
		if c == "" {
			continue
		}
		ok, err := s.insertDecision(insertCtx, st, db.TodoDecisionRow{ID: "dec_" + randomHex(8), TodoID: todo, Question: decisionText(q.Question), Choice: c, Reason: decisionText(reason), Source: db.DecisionAgent, SourceSession: self, SourceMessage: ix.ID, CreatedAt: at.Add(time.Duration(i) * time.Microsecond)})
		if err != nil {
			s.logf("decisions: todo %s, card %s: %v", todo, ix.ID, err)
			return
		}
		wrote = wrote || ok
	}
	if wrote {
		s.decisionsChanged(ctx, todo, at)
	}
}

// Run after the claim and persistence succeed, outside fleet.mu, before waking the hook.
func (e *interactionExpectation) attribute() {
	if e != nil && e.beforeRelease != nil {
		e.beforeRelease()
		e.beforeRelease = nil
	}
}
func (s *Service) resolveAttributed(ctx context.Context, ix proto.Interaction, r proto.Resolution, remember, steer bool) (bool, error) {
	// A standalone receipt is itself a turn. Keep manager-only decisions local.
	if ix.ToolName == workCardTool && !workResolutionSends(ix, r) {
		r.ReceiptMessage, r.AttachReceipt = "", false
	}
	resolve := func(beforeRelease func()) error {
		expected := &interactionExpectation{occurrence: &ix, supervisorDecision: r.Allow != nil || r.Approve != nil, beforeRelease: beforeRelease}
		return s.resolveAnswerAt(context.Background(), ix.ID, r, remember, nil, nil, expected)
	}
	if steer && r.ReceiptMessage != "" {
		r.ReceiptMessage = cardreceipt.ForCard(ix, r.ReceiptMessage)
		r.AttachReceipt = ix.CanAttachReceipt
	}
	if !steer || r.ReceiptMessage == "" || r.AttachReceipt {
		err := resolve(nil)
		return err == nil && r.ReceiptMessage != "", err
	}
	return s.deliverAttribution(ctx, ix, r.ReceiptMessage, resolve)
}

// A hook can take the first attempt before release. Local actions and confirmed
func (s *Service) deliverAttribution(ctx context.Context, ix proto.Interaction, msg string, resolve func(func()) error) (bool, error) {
	sent, err := cardreceipt.Deliver(ctx, ix, msg, resolve, s.call, writeDelivered)
	if !sent && err == nil {
		s.logf("card %s: attribution delivery unconfirmed", ix.ID)
	}
	return sent, err
}

func (s *Service) planApprovalMode(ix proto.Interaction) string {
	if ix.Kind != proto.IxPlan {
		return proto.ModeDefault
	}
	s.fleet.mu.Lock()
	ro, prevMode := s.sessionPlanStateLocked(ix.MachineID, ix.SessionID)
	s.fleet.mu.Unlock()
	var livePerm string
	for _, m := range []string{ix.MachineID, s.canonical(ix.MachineID)} {
		if sess, ok := s.nodeSession(m, ix.SessionID); ok && m != "" {
			ro = ro || sess.ReadOnlyReason != ""
			livePerm = cmp.Or(livePerm, sess.PermissionMode)
		}
	}
	return cardanswer.ResolvePlanMode(ix.PlanThen, prevMode, livePerm, ro)
}
func (s *Service) sessionPlanStateLocked(machine, sid string) (bool, string) {
	for _, m := range []string{machine, s.canonical(machine)} {
		if cur := s.fleet.prev[m][sid]; m != "" && sid != "" && (cur.ReadOnly || cur.LastNonPlanMode != "") {
			return cur.ReadOnly, cur.LastNonPlanMode
		}
	}
	return false, ""
}

// answeredApproval records a supervisor decision; its result reports whether the attribution reached the runtime.
func (s *Service) answeredApproval(ctx context.Context, todo, self string, ix proto.Interaction, allow bool, reason string) (bool, error) {
	actor := s.cardAnswerActor(ctx, ix, self)
	r := cardreceipt.ApprovalForMode(s.lang(ctx), ix.Kind == proto.IxPlan, actor, allow, s.planApprovalMode(ix), reason, autonomy.SanitizeSupervisorApprovalReason(reason))
	sent, err := s.resolveAttributed(ctx, ix, r, false, allow)
	if err != nil {
		return false, err
	}
	s.workEvent(ix.MachineID, ix.SessionID, "ask_supervisor_answered", map[string]any{"by": self, "todo": todo, "card": ix.ID, "kind": ix.Kind, "allow": allow})
	st := s.todoDB()
	if st == nil || todo == "" {
		return sent, nil
	}
	l := s.lang(ctx)
	q, c := decisionText(cardanswer.Question(l, ix)), decisionText(resolutionText(l, ix, r))
	if q == "" || c == "" {
		return sent, nil
	}
	at := decisionNow()
	insertCtx := s.cardThreadCtx(ctx, todo, ix)
	wrote, err := s.insertDecision(insertCtx, st, db.TodoDecisionRow{ID: "dec_" + randomHex(8), TodoID: todo, Question: q, Choice: c, Reason: decisionText(reason), Source: db.DecisionAgent, SourceSession: self, SourceMessage: ix.ID, CreatedAt: at})
	if err != nil {
		s.logf("decisions: todo %s, card %s: %v", todo, ix.ID, err)
		return sent, nil
	}
	if wrote {
		s.decisionsChanged(ctx, todo, at)
	}
	return sent, nil
}

// answeredScreen picks option o of terminal dialog ix of task todo for its supervisor, conversation self, as
func (s *Service) answeredScreen(ctx context.Context, todo, self string, ix proto.Interaction, o screen.Option, reason string) error {
	r := proto.Resolution{Option: o.Key, AnsweredBy: proto.AnsweredByAssistant, Reason: reason}
	if err := s.resolveRemembered(ix.ID, r, false); err != nil {
		return err
	}
	s.workEvent(ix.MachineID, ix.SessionID, "ask_supervisor_answered", map[string]any{"by": self, "todo": todo, "card": ix.ID, "kind": ix.Kind, "option": o.Key})
	st := s.todoDB()
	if st == nil || todo == "" {
		return nil
	}
	l := s.lang(ctx)
	q, c := decisionText(cardanswer.ScreenQuestion(l, ix)), decisionText(o.Label)
	if q == "" || c == "" {
		return nil
	}
	at := decisionNow()
	insertCtx := s.cardThreadCtx(ctx, todo, ix)
	wrote, err := s.insertDecision(insertCtx, st, db.TodoDecisionRow{ID: "dec_" + randomHex(8), TodoID: todo, Question: q, Choice: c, Reason: decisionText(reason), Source: db.DecisionAgent, SourceSession: self, SourceMessage: ix.ID, CreatedAt: at})
	if err != nil {
		s.logf("decisions: todo %s, card %s: %v", todo, ix.ID, err)
		return nil
	}
	if wrote {
		s.decisionsChanged(ctx, todo, at)
	}
	return nil
}

// escalatedResolved keeps the user's answer to an approval or plan they got through an escalation as the task's
func (s *Service) escalatedResolved(ctx context.Context, ix proto.Interaction, r proto.Resolution, status string) {
	if status == "failed" {
		return // a Codex card the node could not answer is open again: its next answer counts
	}
	fp := s.escalatedFingerprint(ix)
	var persistSnap *persistedEscalatedState
	s.fleet.mu.Lock()
	card, ok := s.askUp.escalated[ix.ID]
	changed := ok
	delete(s.askUp.escalated, ix.ID)
	if status == "resolved" && fp != "" {
		if _, hasFP := s.askUp.fingerprints[fp]; hasFP {
			delete(s.askUp.fingerprints, fp)
			changed = true
		}
	}
	if changed {
		snap := s.snapshotEscalatedLocked(time.Now())
		persistSnap = &snap
	}
	s.fleet.mu.Unlock()
	if persistSnap != nil {
		s.saveEscalatedAsks(ctx, *persistSnap)
	}
	todo := card.todo
	st := s.todoDB()
	if !ok || todo == "" || st == nil || status != "resolved" || r.Dismiss || ix.Kind == proto.IxQuestion {
		return
	}
	if r.AnsweredBy != "" || r.Late {
		return // answered for the user (the assistant, a supervisor, the terminal, a default), not the user's own decision
	}
	l := s.lang(ctx)
	q, c := decisionText(cardanswer.Question(l, ix)), decisionText(resolutionText(l, ix, r))
	if q == "" || c == "" {
		return
	}
	at := decisionNow()
	insertCtx := s.cardThreadCtx(ctx, todo, ix)
	wrote, err := s.insertDecision(insertCtx, st, db.TodoDecisionRow{ID: "dec_" + randomHex(8), TodoID: todo, Question: q, Choice: c, Source: db.DecisionCard, SourceMachine: ix.MachineID, SourceSession: ix.SessionID, SourceMessage: ix.ID, CreatedAt: at})
	if err != nil {
		s.logf("decisions: todo %s, card %s: %v", todo, ix.ID, err)
		return
	}
	if wrote {
		s.decisionsChanged(ctx, todo, at)
	}
}
