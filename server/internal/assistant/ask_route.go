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
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/assistant/decisionbrief"
	"github.com/nwverse/persona/server/internal/assistant/ownercard"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/shellread"
	"slices"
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

func (s *Service) askLadderMachines(ctx context.Context, ladder []string, fallback string) []string {
	cfg := s.settings(ctx)
	out := make([]string, len(ladder))
	for i, rung := range ladder {
		out[i] = s.canonical(cmp.Or(s.directionMachine(ctx, cfg, rung), fallback))
	}
	return out
}

type persistedEscalatedState = cardburst.EscalatedSnapshot

const escalatedAsksKey = "assistant.escalated_asks.v1"

func (s *Service) escalatedFingerprint(ix proto.Interaction) string {
	machine := ix.MachineID
	if s.devs != nil && machine != "" {
		machine = s.devs.Canonical(machine)
	}
	return cardburst.EscalatedFingerprint(machine, ix)
}
func (s *Service) ensureEscalatedLoaded(ctx context.Context) {
	if s.fleet.cards.EscalationsLoaded() {
		return
	}
	var stored persistedEscalatedState
	if st := s.store(); st != nil {
		if _, err := st.Setting(ctx, escalatedAsksKey, &stored); err != nil {
			s.logf("load escalated asks: %v", err)
			return
		}
	}
	s.fleet.cards.RestoreEscalations(stored, time.Now())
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
func (s *Service) escalatedCardOf(ctx context.Context, ix proto.Interaction) (cardbook.Escalation, bool) {
	s.ensureEscalatedLoaded(ctx)
	return s.fleet.cards.EscalationOf(ix.ID, s.escalatedFingerprint(ix), time.Now())
}

// escalatedByID: card id itself went to the owner as an escalation (a fingerprint match is a recreated card).
func (s *Service) escalatedByID(ctx context.Context, id string) bool {
	s.ensureEscalatedLoaded(ctx)
	_, ok := s.fleet.cards.EscalationOf(id, "", time.Now())
	return ok
}
func (s *Service) wasEscalated(ctx context.Context, ix proto.Interaction) bool {
	_, ok := s.escalatedCardOf(ctx, ix)
	return ok
}

// The owner's own cards by what they say (ownercard), and a node's shell card whose command only reads (shellread).
func userApproval(ix proto.Interaction) string                 { return ownercard.Approval(ix) }
func permissionClass(ix proto.Interaction) proto.DecisionClass { return ownercard.PermissionClass(ix) }
func readOnlyCommand(ix proto.Interaction) bool                { return shellread.PermissionCard(ix) }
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
	switch t.Supervision.StateOf(t) {
	case todobook.ReviewAccepted, todobook.ReviewCancelled:
		return false
	default:
		return true
	}
}

// routable: ix is a card a supervisor can decide on or pass up.
func routable(ix proto.Interaction) bool { return cardpolicy.Routable(ix, asksForInput(ix)) }

// supervisorConversation identifies supervising sessions. Their ordinary internal
func (s *Service) supervisorConversation(ctx context.Context, session string) bool {
	role := s.supervisionRoleOf(ctx, session)
	return session != "" && (role.IsMain() || role.IsLeader() || role.IsBackground())
}

// askLadder is where a card of machine/sid's goes first: the conversations supervising its task, nearest first, the
func (s *Service) askLadder(ctx context.Context, ix proto.Interaction) (ladder []string, todo, home string, ok bool) {
	sid := ix.SessionID
	cfg := s.settings(ctx)
	if cfg.Main == "" || sid == "" || ix.Private || !s.autoSupervisionOn(ctx) {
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
	switch t.Supervision.StateOf(t) {
	case todobook.ReviewAccepted, todobook.ReviewCancelled:
		return nil, "", "", false
	}
	if t.Supervision.StateOf(t) == todobook.ReviewNeedsUser && !t.Supervision.Assigned() {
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
		if s.ixPolicy(ctx, ix).ConfirmsOutbound() || s.todoPolicy(ctx, t).ConfirmsOutbound() {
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
		if space == "" && !seat.IsSpace() && t.Supervision.Assigned() {
			chain = chain[:min(1, len(chain))]
		}
		return chain, t.ID, homeFor(lead), true
	}
	own := s.ownSupervisor(cfg)
	return []string{own}, t.ID, homeFor(own), true
}

func ladderRoutable(ix proto.Interaction) bool {
	return cardpolicy.LadderRoutable(ix, asksForInput(ix))
}

// sideAskSupervisor reports whether lead is a side conversation that can supervise non-screen interaction cards
func (s *Service) sideAskSupervisor(ctx context.Context, cfg Settings, t Todo, lead string) bool {
	machine := s.directionMachine(ctx, cfg, lead)
	if machine == "" || !s.sideSupervisor(ctx, lead) || isFormerMain(cfg, lead) {
		return false
	}
	if _, reports := s.reporterOf(ctx, lead); reports || s.archive().Has(lead) {
		return false
	}
	inbox, known := s.origins().Inbox(ctx, machine, lead)
	if !known || inbox {
		return false
	}
	if _, guest, err := s.guestOf(ctx, machine, lead); err != nil || guest {
		return false
	}
	if d, _, loaded := s.directions().Snapshot(ctx, lead); loaded && d.Outside != nil {
		return false
	}
	if c, ok := s.session(ctx, machine, lead); ok {
		return c.Assistant && !c.IsDeleted() && !c.Archived && !runtimeSessionLacksSupervisionPolicy(c)
	}
	if !t.Supervision.Assigned() {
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
func ownerAuthLinkQuestion(ix proto.Interaction) bool { return cardpolicy.OwnerAuthLinkQuestion(ix) }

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
	if ix.ToolName == workCardTool {
		lookup, done := context.WithTimeout(context.Background(), 3*time.Second)
		escalated := s.escalatedByID(lookup, ix.ID)
		var fresh bool
		if !escalated && !routable(ix) {
			forget, fresh = s.claimDelegate(lookup, ix)
		}
		done()
		if escalated { // announced again after a restart: the owner's still, on the app only
			s.tellApps(ix)
			return true
		}
		if !routable(ix) && !fresh {
			s.repeatToOwner(ix)
			return true
		}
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
	if s.fleet.cards.RouteAsk(ix, todo, cardbook.NewLadder(home, machines, ladder), time.Now()) == cardbook.RouteStale {
		forget()
		return true
	}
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
		s.tellCardsRefused(context.Background(), s.conversationMachine(context.Background(), to, ""), to, proto.CodeAgyChannelRequired, []proto.Interaction{ix})
		go s.askTick(time.Now())
		return
	}
	held, machine, _ := s.fleet.cards.RungOf(ix.ID, to)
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
	return s.fleet.cards.HeldAsks(todo, to, time.Now()).Render(s.machineName, noticeAsk)
}

// routedSessions are the agents with a card on its way up: their needs_you is the card's entry already.
func (s *Service) routedSessions() map[[2]string]bool {
	return s.cardSessionKeys(s.fleet.cards.OnTheirWay())
}

// cardSessionKeys are the sessions that raised cards, also under their canonical computer: the watch has a task's
// agents there.
func (s *Service) cardSessionKeys(cards []proto.Interaction) map[[2]string]bool {
	out := map[[2]string]bool{}
	for _, ix := range cards {
		out[[2]string{ix.MachineID, ix.SessionID}] = true
		out[[2]string{s.canonical(ix.MachineID), ix.SessionID}] = true
	}
	return out
}

// escalatedUserSessions are the agents whose pending interaction was already escalated to the user
func (s *Service) escalatedUserSessions() map[[2]string]bool {
	return s.cardSessionKeys(s.fleet.cards.Escalated())
}

// askTick moves each card held past askHoldFor one rung up, to the next conversation. The time a card has spent with
func (s *Service) askTick(now time.Time) {
	s.supervise.askTickMu.Lock()
	defer s.supervise.askTickMu.Unlock()
	dead := s.relays.setup.Unreachable()
	holds := cardbook.NewHolds(askHoldFor, askBusyMax, askRemindMax)
	due := s.fleet.cards.AdvanceOverdue(now, holds, &s.fleet.list, dead.Has, s.lang(context.Background()), s.internalCard)
	if len(due.Check) > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		for _, c := range due.Check {
			if s.hardOwnerOnlyDirect(ctx, c.Ix) {
				s.stampHardOwnerClass(ctx, c.Ix)
				s.workEvent(c.Ix.MachineID, c.Ix.SessionID, "ask_owner_fallback", map[string]any{"id": c.Ix.ID, "todo": c.Todo, "kind": c.Ix.Kind})
				due.ToUser[c.Todo] = append(due.ToUser[c.Todo], c.Ix.ID)
			} else if m, remind := s.fleet.cards.KeepParked(c, holds); remind {
				due.Remind = append(due.Remind, m)
			}
		}
	}
	for _, m := range due.Up {
		reason := fmt.Sprintf("not handled in %v", askHoldFor)
		if m.NeedsUser {
			reason = "its supervisor needs the user"
		}
		s.logf("ask %s: %s, up to %s", m.Ix.ID, reason, m.To)
		s.signalAsk(m.Todo, m.To, m.Ix, m.Step)
	}
	for _, m := range due.Remind {
		s.quietRemind(m.Todo, m.To, m.Ix, m.Step)
	}
	s.climbChainCards(due.Chain)
	for todo, ids := range due.ToUser {
		s.logf("asks %v of task %s: no supervisor holds them, to the user", ids, todo)
		s.ringAsks(todo, ids, nil, escalation{})
	}
	if len(due.Exhausted) > 0 {
		// Rule work cards only the user can unblock escalate once supervisor reminders run out; ordinary parked cards stay parked.
		ruleToUser := map[string][]cardbook.OwnerCheck{}
		for _, c := range due.Exhausted {
			if cardpolicy.RuleUserWorkCardFor(c.Ix, s.canonical(c.Ix.MachineID), func(m, sid string) (string, proto.WorkState, bool) {
				e, ok := s.workEntry([2]string{m, sid})
				return e.InteractionID, e.Work, ok
			}) {
				ruleToUser[c.Todo] = append(ruleToUser[c.Todo], c)
			}
		}
		if len(ruleToUser) > 0 {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			s.ensureEscalatedLoaded(ctx)
			level := escalateLevel("", false)
			esc := escalation{level: level, held: level != assistantwire.LevelP0 && s.quietModeOn(ctx), wakeQuiet: true, at: now}
			cancel()
			for todo, checks := range ruleToUser {
				esc.exhausted = checks
				for _, ix := range s.ringAsks(todo, nil, nil, esc) {
					s.logf("ask %s of task %s: supervisor reminders ran out on rule work card, to the user", ix.ID, todo)
					s.workEvent(ix.MachineID, ix.SessionID, "ask_rule_escalated", map[string]any{"id": ix.ID, "todo": todo, "kind": ix.Kind})
				}
			}
		}
	}
	for todo, ids := range due.Unreachable {
		s.logf("asks %v of task %q: no conversation they could go to takes messages, to the user", ids, todo)
		s.ringAsks(todo, ids, nil, escalation{level: assistantwire.LevelP1}) // recorded as an escalation, as repeatToOwner does
	}
	for _, ix := range due.Rehand {
		if !s.handNonOwnerCard(ix) {
			s.tell(ix)
		}
	}
	for _, ix := range due.Shown {
		s.show(ix) // Restore the app controls without sending an alert to another surface.
		s.releaseUnreviewed(ix.ID)
	}
}

// ringAsks tells the user of task todo's cards ids, still pending and not told yet, as one: the apps get each card
func (s *Service) ringAsks(todo string, ids []string, d *proto.Delegate, esc escalation) []proto.Interaction {
	explicit := d != nil || esc.level != "" || esc.key != "" || esc.whyOwner != ""
	rec := cardbook.NewEscalation(todo, explicit, false, esc.level, esc.key, esc.whyOwner)
	var out cardbook.Released
	if len(esc.exhausted) > 0 {
		out = s.fleet.cards.ReleaseExhausted(esc.exhausted, rec, s.escalatedFingerprint, esc.at)
	} else {
		out = s.fleet.cards.ReleaseToUser(ids, d, rec, s.escalatedFingerprint, time.Now())
	}
	if len(out.Cards) > 0 {
		s.saveEscalatedAsks(context.Background(), out.Save)
	}
	s.tellRungAsks(out.Cards, d != nil, out.MaybeTold, esc)
	return out.Cards
}

// tellRungAsks publishes cards after their routes have been released.
func (s *Service) tellRungAsks(list []proto.Interaction, explicit bool, maybeTold map[string]bool, esc escalation) {
	pushed := false
	for _, ix := range list {
		if explicit {
			ix = s.suggestOnCard(ix) // a card a supervisor passed up may offer a standing rule (rule_suggest.go)
		}
		ix = s.tellApps(ix)
		if !explicit && (maybeTold[ix.ID] || !esc.wakeQuiet && s.quietSession(ix.MachineID, ix.SessionID)) {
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
	return s.fleet.cards.Untold(t.ID, func(ix proto.Interaction) bool {
		return ladderRoutable(ix) && (!terminalOnly || ix.Kind == proto.IxScreen)
	}, func(machine, session string) bool { return agents[[2]string{s.canonical(machine), session}] })
}

// ---- ask_escalate (prompts/mcp/agents) ----
type escalation struct {
	level, key, whyOwner string
	held, wakeQuiet      bool
	exhausted            []cardbook.OwnerCheck
	at                   time.Time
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
	policy := decisionbrief.ForEscalation(ctx) // Resolve discovery before taking the cards' lock.
	out, err := s.fleet.cards.HandToOwner(self, id, d, cardbook.NewEscalation("", true, false, esc.level, esc.key, esc.whyOwner), askRemindMax, time.Now(),
		func(ix proto.Interaction) error {
			return policy.CheckEscalation([]proto.Interaction{ix}, priorDecision, newContext, d.Recommend)
		},
		func(ix proto.Interaction) error {
			if err := s.saveStandaloneHandoff(ctx, ix); err != nil {
				return fmt.Errorf("could not save the card handoff: %w", err)
			}
			return nil
		})
	switch {
	case errors.Is(err, cardbook.ErrNotHeld):
		return "", fmt.Errorf("interaction %s is not a pending card held by you", id)
	case errors.Is(err, cardbook.ErrOfTask):
		return "", fmt.Errorf("interaction %s belongs to a task; escalate with todo_id %s", id, out.Todo)
	case errors.Is(err, cardbook.ErrDecideItself):
		return "", fmt.Errorf("interaction %s is a card of an agent your conversation answers for: decide it with interaction_answer, or give why_owner when only the owner can decide it", id)
	case err != nil:
		return "", err
	}
	if m := out.Climbed; m != nil { // a chain card climbs its custody chain; it stops at the main conversation
		s.retireRoutedCardWakes(ctx, self, id, out.Before)
		s.climbChainCards([]cardbook.RouteMove{*m})
		return cardpolicy.EscalationResult("The card went one level up its custody chain, to " + m.To + ".")
	}
	ix := out.Ix
	s.saveEscalatedAsks(context.Background(), out.Escalate)
	s.retireRoutedCardWakes(ctx, self, id, out.Before)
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

// Run after the claim and persistence succeed, outside the cards' lock, before waking the hook.
func (e *interactionExpectation) attribute() {
	if e != nil && e.beforeRelease != nil {
		e.beforeRelease()
		e.beforeRelease = nil
	}
}
func (s *Service) resolveAttributed(ctx context.Context, ix proto.Interaction, r proto.Resolution, remember, steer bool, handed cardbook.Handed) (bool, error) {
	// A standalone receipt can start a turn. Keep manager-only decisions local.
	if ix.ToolName == workCardTool && !workResolutionSends(ix, r) {
		r.ReceiptMessage, r.AttachReceipt = "", false
	}
	resolve := func(beforeRelease func()) error {
		expected := &interactionExpectation{occurrence: &ix, supervisorDecision: r.Allow != nil || r.Approve != nil, handed: handed, beforeRelease: beforeRelease}
		return s.resolveAnswerAt(context.Background(), ix.ID, r, remember, nil, nil, expected)
	}
	if steer && r.ReceiptMessage != "" {
		r.ReceiptMessage = cardreceipt.ForCard(ix, r.ReceiptMessage)
		r.AttachReceipt = ix.CanAttachReceipt
	}
	if !steer || r.ReceiptMessage == "" || r.AttachReceipt || ix.Kind == proto.IxPermission && r.Allow != nil && *r.Allow {
		err := resolve(nil)
		return err == nil && r.ReceiptMessage != "" && (!steer || r.AttachReceipt), err
	}
	return s.deliverAttribution(ctx, ix, r.ReceiptMessage, resolve)
}

// Allowed tool resolutions stay on the decision; question and plan receipts may need a separate notice.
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
	canonical := s.canonical(ix.MachineID)
	ro, prevMode := s.fleet.list.PlanState(ix.MachineID, canonical, ix.SessionID)
	var livePerm string
	for _, m := range []string{ix.MachineID, canonical} {
		if sess, ok := s.nodeSession(m, ix.SessionID); ok && m != "" {
			ro = ro || sess.ReadOnlyReason != ""
			livePerm = cmp.Or(livePerm, sess.PermissionMode)
		}
	}
	return cardanswer.ResolvePlanMode(ix.PlanThen, prevMode, livePerm, ro)
}

// answeredApproval records a supervisor decision; its result reports whether the attribution reached the runtime.
func (s *Service) answeredApproval(ctx context.Context, todo, self string, ix proto.Interaction, allow bool, handed cardbook.Handed, reason string) (bool, error) {
	actor := s.cardAnswerActor(ctx, ix, self)
	r := cardreceipt.ApprovalForMode(s.lang(ctx), ix.Kind == proto.IxPlan, actor, allow, s.planApprovalMode(ix), reason, autonomy.SanitizeSupervisorApprovalReason(reason))
	sent, err := s.resolveAttributed(ctx, ix, r, false, allow, handed)
	if err != nil {
		return false, err
	}
	s.workEvent(ix.MachineID, ix.SessionID, "ask_supervisor_answered", map[string]any{"by": self, "todo": todo, "card": ix.ID, "kind": ix.Kind, "allow": allow})
	// Routine permission grants are recorded in the work event audit trail, not todo_decisions.
	if ix.Kind == proto.IxPermission {
		return sent, nil
	}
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
	if err := s.resolveAnswerAt(context.Background(), ix.ID, r, false, nil, nil, &interactionExpectation{handed: s.handedTo(self)}); err != nil {
		return err
	}
	s.workEvent(ix.MachineID, ix.SessionID, "ask_supervisor_answered", map[string]any{"by": self, "todo": todo, "card": ix.ID, "kind": ix.Kind, "option": o.Key})
	// Only actual agent option questions on screen belong in todo_decisions; permission/trust/command dialogs do not.
	if !(ownercard.TerminalQuestion(ix) && ownercard.AgentQuestionForOwner(ix)) {
		return nil
	}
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
	card, ok, snap, changed := s.fleet.cards.SettleEscalation(ix.ID, fp, status == "resolved", time.Now())
	if changed {
		s.saveEscalatedAsks(ctx, snap)
	}
	todo := card.Todo()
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
