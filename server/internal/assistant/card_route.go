package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/capability/capabilityadapt"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/cardreceipt"
	"github.com/nwverse/persona/server/internal/assistant/custody"
	"github.com/nwverse/persona/server/internal/assistant/custody/custodyadapt"
	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistant/supervisepure"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/devicecontrol"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/readonlycmd"
)

// An Agent's card is settled in three steps (unified dispatch and supervision, section 3.3.2):
//
//  1. The session level allows or refuses requests before a card exists (capabilityDecide).
//     A standing authorization answers next.
//  2. The owner's six decision classes and owner proposals go to the owner (ownersOwnCard). An asker may still close
//     or stop an agent within its custody.
//  3. Other dispatched cards climb the custody chain from the launching agent through the dispatching conversation
//     and space supervisor to main. Each can answer with interaction_answer while it holds the relay. An inherited
//     route requires a Node that can apply the supervisor's answer.
//
// "Agents' cards to me" sends step 3 to the owner. Supervised to-dos try their own ladder first (routeAsk).

// capabilityDecide settles permission and plan requests before routing any unresolved cards. It sets *unconfirmed when
// the card goes to a person only because its computer did not prove a read-only command.
func (s *Service) capabilityDecide(ctx context.Context, ix proto.Interaction, unconfirmed *bool) (proto.Resolution, bool, error) {
	if ix.Kind != proto.IxPermission && ix.Kind != proto.IxPlan {
		return proto.Resolution{}, false, nil
	}
	level, err := s.sessionLevel(ctx, ix)
	if err != nil || level == "" {
		return proto.Resolution{}, false, err
	}
	tool, persona := compat.PersonaMCPTool(ix.ToolName)
	if !persona {
		tool = ix.ToolName
	}
	// A report with no supervisor to read it is not the level's to settle (report_to_supervisor says nobody gets it).
	if persona && tool == "report_to_supervisor" && !s.reportHasSupervisor(ctx, ix) {
		return proto.Resolution{}, false, nil
	}
	sess, ok := s.nodeSession(s.canonical(ix.MachineID), ix.SessionID)
	loop, write, read := dispatchcap.NativeClaims(ix)
	bound := ok && !persona && sess.Cwd != "" && sess.Cwd == ix.Cwd
	safe := false
	if ix.Kind == proto.IxPermission && !persona && tool == "Bash" {
		var ask bool // an inspection its computer did not prove goes to a person at every level, never a denial
		if safe, ask, *unconfirmed = dispatchcap.BashInspection(ix, bound && loop, read); ask || s.isInboxOrigin(ctx, ix.MachineID, ix.SessionID, false) {
			return proto.Resolution{}, false, nil
		}
	}
	verified := bound && write && sess.PermissionMode != proto.ModePlan && !s.isInboxOrigin(ctx, ix.MachineID, ix.SessionID, false) && readonlycmd.WorkspaceShape(tool, ix.ToolInput, ix.Cwd)
	delegated := false
	if persona && ix.Kind == proto.IxPermission && !ix.OutwardWrite && ix.GatedCommand == nil && (ix.MCPServerName == "" || compat.IsMCPServer(ix.MCPServerName)) {
		if _, err := s.toolVisibilityRefusal(ctx, ix.MachineID, ix.SessionID, tool, false); err == nil {
			_, delegated = readAccess(s).ForCall(ctx, s.canonical(ix.MachineID), ix.SessionID, tool, false)
		}
	}
	rule := capabilityadapt.ScopedRule(level, ix.Kind, tool, persona, safe, verified, delegated)
	var r proto.Resolution
	switch {
	case rule.Verdict == "allow":
		allow := true
		r = proto.Resolution{Allow: &allow}
	case rule.Verdict == "deny" && ix.Kind == proto.IxPlan:
		r = cardreceipt.PolicyDenyResolution(s.lang(ctx), cardreceipt.KindPlan, cardreceipt.ReadonlyPolicyText(s.lang(ctx), rule.Reason))
	case rule.Verdict == "deny":
		r = cardreceipt.PolicyDenyResolution(s.lang(ctx), cardreceipt.KindPermission, cardreceipt.ReadonlyPolicyText(s.lang(ctx), rule.Reason))
	default:
		return proto.Resolution{}, false, nil
	}
	s.workEvent(ix.MachineID, ix.SessionID, "capability_decided", map[string]any{
		"kind": ix.Kind, "tool": tool, "level": level, "verdict": rule.Verdict, "reason": rule.Reason,
	})
	return r, true, nil
}

func (s *Service) sessionLevel(ctx context.Context, ix proto.Interaction) (string, error) {
	level, err := s.directSessionLevel(ctx, ix)
	if err != nil || level != "" {
		return level, err
	}
	if dispatch, _ := s.dispatchForCard(ctx, ix); dispatch != "" && dispatch != ix.SessionID {
		ix.SessionID = dispatch
		// Inherit a parent's read-only restriction. Its other modes cannot grant the child a capability.
		level, err := s.directSessionLevel(ctx, ix)
		if err != nil || level == capabilityadapt.Level(true, "").Level {
			return level, err
		}
	}
	return "", nil
}

func (s *Service) directSessionLevel(ctx context.Context, ix proto.Interaction) (string, error) {
	if readonly, err := s.isReadonlyTaskSession(ctx, ix.MachineID, ix.SessionID); err != nil {
		return "", err
	} else if readonly {
		return capabilityadapt.Level(true, "").Level, nil
	}
	machine := s.canonical(ix.MachineID)
	if !s.dispatchedAgent(ctx, machine, ix.SessionID) {
		return "", nil
	}
	sess, ok := s.nodeSession(machine, ix.SessionID)
	if !ok || s.listedAssistant(machine, ix.SessionID) {
		return "", nil
	}
	lvl := func(capability, legacyMode string) string {
		return capabilityadapt.ResolvedLevel(capability, legacyMode).Level
	}
	if st := s.custodyStore(); st != nil {
		if row, err := st.Custody(ctx, machine, ix.SessionID); err == nil && row != nil && dispatchcap.CustodyRowPromotesReadonly(row.Origin, row.ResolvedLaunch, lvl) {
			return capabilityadapt.Level(true, "").Level, nil
		}
	}
	if link, ok := s.lookupSubagentLink(ctx, machine, ix.SessionID); ok && dispatchcap.LinkPromotesReadonly(link.Origin, link.ResolvedLaunch, lvl) {
		return capabilityadapt.Level(true, "").Level, nil
	}
	return capabilityadapt.Level(false, sess.PermissionMode).Level, nil
}

func (s *Service) cardAnswerActor(ctx context.Context, ix proto.Interaction, self string) string {
	machine := s.canonical(ix.MachineID)
	chain, ok := s.custodyChain(ctx, machine, cmp.Or(s.cardDispatch(ctx, ix), ix.SessionID))
	var kinds, sessions []string
	if ok {
		for _, lvl := range custodyadapt.Levels(chain) {
			kinds = append(kinds, lvl.Kind)
			sessions = append(sessions, lvl.Session)
		}
	}
	return cardreceipt.ActorForCard(self, ok, kinds, sessions)
}

// dispatchedAgent says whether a party (a conversation or another agent) started the agent machine/session, so a
// custody record names it; an agent the owner started by hand has none.
func (s *Service) dispatchedAgent(ctx context.Context, machine, session string) bool {
	if session == "" || s.supervisorConversation(ctx, session) {
		return false
	}
	return len(s.custodyRows(ctx, s.canonical(machine), session)) > 0
}

// cardDispatch finds a card's dispatch. Codex children can inherit the route of their nearest dispatched ancestor.
func (s *Service) cardDispatch(ctx context.Context, ix proto.Interaction) string {
	dispatch, ownerOnly := s.dispatchForCard(ctx, ix)
	if ownerOnly {
		return ""
	}
	return dispatch
}

// dispatchForCard reports the recorded dispatch and whether the Node requires an owner answer.
func (s *Service) dispatchForCard(ctx context.Context, ix proto.Interaction) (dispatch string, ownerOnly bool) {
	machine, session := s.canonical(ix.MachineID), ix.SessionID
	if session == "" || s.supervisorConversation(ctx, session) {
		return "", false
	}
	parent := s.nativeCodexParent(ctx, ix)
	// Shared requests use codex- IDs, while confirmPlan uses a stable ix_ ID.
	unverifiedObserver := parent == "" && ix.Agent == "codex" && (strings.HasPrefix(ix.ID, "codex-") ||
		ix.Kind == proto.IxPlan && ix.ToolName == "ExitPlanMode" && strings.HasPrefix(ix.ID, "ix_"))
	if unverifiedObserver && ix.Kind == proto.IxPermission {
		return "", true // Even a direct dispatch cannot deliver a supervisor decision without a native parent.
	}
	if s.dispatchedAgent(ctx, machine, session) {
		return session, false
	}
	dispatch = cardpolicy.CodexDispatchAncestor(session, parent, custodyDepth, func(id string) (proto.Session, bool) {
		return s.nodeSession(machine, id)
	}, func(id string) bool {
		return s.ensureTodosLoaded(ctx) == nil && s.dispatchedAgent(ctx, machine, id)
	})
	if !unverifiedObserver || dispatch != "" {
		return dispatch, unverifiedObserver
	}
	row, listed := s.nodeSession(machine, session)
	return "", listed && row.Agent == "codex" && row.IsSubagent && !row.IsDeleted() && row.ParentMachineID() == "" &&
		(row.SourceKind == "codex_app_server" || row.SourceKind == "codex_history")
}

type nativeCodexCardKey struct{}

// nativeCodexCard binds the parent and supervisor decision to one node request, outside the public Resolution.
type nativeCodexCard struct {
	parent     string
	supervised atomic.Bool
}

func (s *Service) nativeCodexParent(ctx context.Context, ix proto.Interaction) string {
	if card, _ := ctx.Value(nativeCodexCardKey{}).(*nativeCodexCard); card != nil {
		return card.parent
	}
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	if p := s.fleet.interactions[ix.ID]; p != nil && p.nativeCodex != nil && p.ix.SessionID == ix.SessionID &&
		p.ix.MachineID == ix.MachineID && p.ix.CreatedAt.Equal(ix.CreatedAt) {
		return p.nativeCodex.parent
	}
	return ""
}

// routeCard announces a card after checking fixed routes and standing authorizations.
func (s *Service) routeCard(ix proto.Interaction) {
	// The owner answers this in Orca. Do not delegate it, route it to a supervisor, or fold a quiet task's
	// copy into the main conversation: an answer from there cannot be written back.
	if orcaOwnerItemCard(ix) {
		if s.directoryHiddenSession(ix.MachineID, ix.SessionID) {
			s.tellApps(ix)
			return
		}
		s.tellUser(s.tellApps(ix), true)
		return
	}
	// A watch command's approval goes to its internal reviewer before anything else could answer it (park_watch_route.go).
	if s.routeParkWatchCard(ix) {
		return
	}
	// Standing authorizations answer after the level (step 1, capabilityDecide) and before anyone is asked, as for
	// any session: hiding a folder changes what is shown, not what the user already approved.
	if s.approveStandingInteraction(ix) {
		return
	}
	if s.directoryHiddenSession(ix.MachineID, ix.SessionID) {
		s.tellApps(ix) // Retain the card for explicit inspection without routing it into Assistant context.
		return
	}
	// Keep the owner's interactive questions on their own route and ledger source.
	if s.claimOwnerTurnQuestion(ix) {
		s.tell(ix)
		return
	}
	if s.routeDispatchedCard(ix) || s.routeDeviceControlCard(ix, false) {
		return
	}
	// A card of a conversation itself, or of an Agent no party started: outside the scope (Settings.AgentCardSupervision)
	// it goes to the owner with its ledger source stamped; "off" also skips agents.delegate.
	ownerKeeps := !ix.Private && s.ownerKeepsAgentCard(context.Background(), ix)
	if ownerKeeps && s.agentCardsToOwner(context.Background()) {
		s.stampOwnerAgentCard(ix)
		s.tell(ix)
		return
	}
	if !ownerKeeps && s.routeAsk(ix) {
		return
	}
	if forget := s.delegable(ix); forget != nil {
		s.delegate(ix, forget)
		return
	}
	if ownerKeeps {
		s.stampOwnerAgentCard(ix)
		s.tell(ix)
		return
	}
	if s.handNonOwnerCard(ix) {
		return
	}
	if !s.wasEscalated(context.Background(), ix) && s.holdUnroutedInternalAgentCard(ix, "route_unavailable") {
		return
	}
	s.tell(ix)
}

// chainCard says whether card ix of a dispatched agent climbs its custody chain rather than going to the owner: not
// private, not a hub card, not the owner's own, and the owner's switch "Agents' cards to me" is off.
func (s *Service) chainCard(ctx context.Context, ix proto.Interaction) bool {
	return !ix.Private && ix.SessionID != "" && hubCardSource(ix) == "" && !s.agentCardsToOwner(ctx) &&
		s.cardDispatch(ctx, ix) != "" && !s.ownersOwnCard(ctx, ix)
}

// restoreOnChain routes a card restored after a restart onto its custody chain (restoreRoute), as routeDispatchedCard
// does for a new one, unless its supervised to-do's ladder takes it.
func (s *Service) restoreOnChain(ctx context.Context, ix proto.Interaction) bool {
	if hubCardSource(ix) == cardDeviceControl {
		return s.routeDeviceControlCard(ix, true)
	}
	if !s.chainCard(ctx, ix) {
		return false
	}
	if _, _, _, ladder := s.askLadder(ctx, ix); ladder || s.openTaskSupervises(ctx, ix) {
		return false
	}
	return s.routeOnChain(ix)
}

// routeDispatchedCard routes dispatched cards through the task ladder or custody chain, with owner decisions first.
// Private, hub, and independent Agent cards keep their own routes.
func (s *Service) routeDispatchedCard(ix proto.Interaction) bool {
	if ix.Private || ix.SessionID == "" || hubCardSource(ix) != "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), askOwnerLookup)
	defer cancel()
	dispatch, ownerOnly := s.dispatchForCard(ctx, ix)
	if ownerOnly || dispatch != "" && s.agentCardsToOwner(ctx) {
		if !s.ownersOwnCard(ctx, ix) {
			s.stampOwnerAgentCard(ix)
		}
		s.tell(ix)
		return true
	}
	if dispatch == "" {
		return !s.agentCardsToOwner(ctx) && !s.ownersOwnCard(ctx, ix) && suppressCancelledTaskCard(ctx, s, ix, ix.SessionID)
	}
	if dispatch != ix.SessionID && s.ownersOwnCard(ctx, ix) {
		s.tell(ix)
		return true
	}
	// A supervised to-do's ladder delivers what it takes, the owner's own cards included: its supervisor sees them in
	// its task's context and may refuse one, but only the owner allows it (ask_escalate, #3589).
	if s.routeAsk(ix) {
		return true
	}
	// An open supervised to-do whose ladder declined the card (the task waits for the owner, its supervisor is away)
	// keeps the routes it had: the to-do's state, not the chain, says who sees it.
	if s.openTaskSupervises(ctx, ix) {
		return false
	}
	if s.ownersOwnCard(ctx, ix) {
		s.tell(ix) // step 2: only the owner answers it, and no level of the chain may answer it for them
		return true
	}
	if suppressCancelledTaskCard(ctx, s, ix, dispatch) {
		return true
	}
	return s.routeOnChain(ix)
}

func suppressCancelledTaskCard(ctx context.Context, s *Service, ix proto.Interaction, dispatch string) bool {
	if s.ensureTodosLoaded(ctx) != nil {
		return false
	}
	machine := s.canonical(ix.MachineID)
	hasOpen, cancelledID, cancelledAt, latestClosed := false, "", time.Time{}, time.Time{}
	s.todos.mu.RLock()
	for _, td := range s.todos.todos {
		if td == nil || !slices.ContainsFunc(td.Agents, func(a TodoAgent) bool {
			return a.ReleasedAt == nil && a.DismissedAt == nil && s.canonical(a.MachineID) == machine && (a.SessionID == dispatch || a.SessionID == ix.SessionID)
		}) {
			continue
		}
		if td.DoneAt == nil && !td.Cancelled() {
			hasOpen = true
			break
		}
		if td.DoneAt != nil && td.DoneAt.After(latestClosed) {
			latestClosed, cancelledID, cancelledAt = *td.DoneAt, "", time.Time{}
			if td.Cancelled() {
				cancelledID, cancelledAt = td.ID, *td.DoneAt
			}
		}
	}
	s.todos.mu.RUnlock()
	var lastMsg time.Time
	s.fleet.mu.Lock()
	for _, k := range [][2]string{{machine, ix.SessionID}, {ix.MachineID, ix.SessionID}, {machine, dispatch}, {ix.MachineID, dispatch}} {
		if t := s.fleet.engagement[k].LastUserMsgAt; t.After(lastMsg) {
			lastMsg = t
		}
	}
	s.fleet.mu.Unlock()
	protected := s.isMain(ctx, ix.SessionID) || s.supervisorConversation(ctx, ix.SessionID) || s.supervisorConversation(ctx, dispatch)
	if !supervisepure.RecentCancelledTaskCardEligible(cancelledID, cancelledAt, lastMsg, time.Now().UTC(), hasOpen, protected, ix.Kind, ix.Private) {
		return false
	}
	if res, ok := supervisepure.CancelledTaskCardResolution(ix.Kind, supervisepure.CancelledTaskReason(cancelledID, "")); ok {
		_ = s.resolveRemembered(ix.ID, res, false)
		return true
	}
	return false
}

func (s *Service) showPrivateCard(ix proto.Interaction) bool {
	s.fleet.mu.Lock()
	p := s.fleet.interactions[ix.ID]
	if p == nil || p.claimed || !p.ix.CreatedAt.Equal(ix.CreatedAt) {
		s.fleet.mu.Unlock()
		return true
	}
	p.route, p.ix.Delegating = nil, false
	shown := p.ix
	s.fleet.mu.Unlock()
	s.show(shown)
	return true
}

func (s *Service) routeDeviceControlCard(ix proto.Interaction, restore bool) bool {
	if hubCardSource(ix) != cardDeviceControl {
		return false
	}
	if ix.Private {
		return !restore && s.showPrivateCard(ix)
	}
	ctx, cancel := context.WithTimeout(context.Background(), askOwnerLookup)
	defer cancel()
	if s.ownersOwnCard(ctx, ix) || s.wasEscalated(ctx, ix) {
		if restore {
			return false
		}
		s.tell(ix)
		return true
	}
	if s.interactiveOwnerDeviceControl(ctx, ix) {
		if restore {
			return false
		}
		s.showInteractiveOwnerPermission(ix)
		return true
	}
	ladder, machines, tasks, home, work, chain, via := s.deviceControlLadder(ctx, ix)
	if len(ladder) > 0 {
		return s.attachChainRoute(ctx, ix, ladder, machines, tasks, home, work, chain, via)
	}
	return s.holdUnroutedInternalAgentCard(ix, "reviewer_unavailable")
}

func (s *Service) deviceControlLadder(ctx context.Context, ix proto.Interaction) (ladder, machines, tasks []string, home, work string, chain opt.Option[custody.Chain], via string) {
	cfg := s.settings(ctx)
	home = s.canonical(cfg.MachineID)
	machine := s.canonical(ix.MachineID)
	if ix.SessionID != "" {
		if c, ok := s.custodyChain(ctx, machine, ix.SessionID); ok {
			if l, m, t := s.chainLadder(ctx, c, machine, ix.SessionID, home); len(l) > 0 {
				td, found := s.taskOf(ctx, machine, ix.SessionID)
				return l, m, t, home, openReviewID(td, found), opt.Some(c), ""
			}
		}
		if ix.SessionID != cfg.Main {
			if c, ok := s.custodyConversationChain(ctx, ix.SessionID); ok {
				if l, m, t := s.chainLadder(ctx, c, "", ix.SessionID, home); len(l) > 0 {
					return l, m, t, home, "", opt.Some(c), ""
				}
			}
		}
		if ix.SessionID == cfg.Main && cfg.Main != "" {
			if to, toMachine := s.internalReviewer(ctx, ix); to != "" && to != ix.SessionID && toMachine != "" {
				return []string{to}, []string{toMachine}, []string{""}, toMachine, "", opt.None[custody.Chain](), "reviewer:" + to
			}
			return nil, nil, nil, "", "", opt.None[custody.Chain](), ""
		}
	}
	if cfg.Main != "" {
		rungs := []string{cfg.Main}
		return rungs, s.askLadderMachines(ctx, rungs, home), []string{""}, home, "", opt.None[custody.Chain](), "main:" + cfg.Main
	}
	return nil, nil, nil, "", "", opt.None[custody.Chain](), ""
}

// openReviewID is t's id while its supervision review is open (neither accepted nor cancelled), else empty.
func openReviewID(t Todo, found bool) string {
	if found && t.Supervision != nil {
		if state := t.Supervision.state(t); state != reviewAccepted && state != reviewCancelled {
			return t.ID
		}
	}
	return ""
}

func (s *Service) chainLadder(ctx context.Context, chain custody.Chain, machine, asker, home string) (ladder, machines, tasks []string) {
	// An agent between the asker and its conversation is a rung of its own, asked on the A2A task by which it started
	// the agent below it (chainCardToAgent); one with no such task cannot be asked and is passed over.
	var agents []string
	below := a2aRef{machine, asker}
	for _, r := range custodyadapt.Rungs(chain, machine, asker) {
		task := ""
		if r.Machine != "" { // an agent's rung
			if task, below = s.chainA2ATask(ctx, below, a2aRef{r.Machine, r.Session}), (a2aRef{r.Machine, r.Session}); task == "" {
				continue
			}
		}
		ladder, tasks, agents = append(ladder, r.Session), append(tasks, task), append(agents, r.Machine)
	}
	if len(ladder) == 0 {
		return nil, nil, nil
	}
	machines = s.askLadderMachines(ctx, ladder, home)
	for i, m := range agents {
		machines[i] = cmp.Or(m, machines[i])
	}
	return ladder, machines, tasks
}

// ownersOwnCard is step 2: card ix is one only the owner decides. The six kinds and an owner proposal as the routes
// already tell them (a form or a secret, a write in the owner's name, a typed decision class, an owner proposal or
// batch, an approval userApproval reserves, an Orca owner item, an outside login link, an ask_user the asker marked as
// the owner's, a terminal dialog that is the user's). Stopping or closing an agent within the asker's own custody is
// not one: the asker answers for that agent (releaseWithinCustody).
func (s *Service) ownersOwnCard(ctx context.Context, ix proto.Interaction) bool {
	if s.releaseWithinCustody(ctx, ix) {
		return false
	}
	if secretOrForm(ix) || ix.OutwardWrite || ix.DecisionClass.Valid() || ix.OwnerProposal || ix.ApprovalBatchID != "" ||
		orcaOwnerItemCard(ix) || ownerAuthLinkQuestion(ix) {
		return true
	}
	switch ix.Kind {
	case proto.IxQuestion:
		return ix.ToolName == "ask_user" && questionOwnerSource(ix) != ""
	case proto.IxPermission:
		return devicecontrol.OwnerRefusalRequired(ix, userApproval(ix)) != ""
	case proto.IxScreen:
		return s.userScreenFor(ctx, ix) != ""
	}
	return false
}

// chainDeclines is M1: self, a rung of the custody chain of the agent that raised card ix (or main), may deny or
// withdraw it though it is the owner's own; only the owner allows one. Recorded as that rung's (ask_supervisor_answered).
func (s *Service) chainDeclines(ctx context.Context, ix proto.Interaction, self string) bool {
	return s.ownersOwnCard(ctx, ix) && s.custodyCovers(ctx, "", self, s.canonical(ix.MachineID), ix.SessionID)
}

// custodyReleaseTools are the tools that stop or close an agent: within the caller's own custody they are the
// caller's to use (section 3.3.4), not an irreversible step the owner must allow.
var custodyReleaseTools = []string{"agent_archive", "agent_interrupt"}

// releaseWithinCustody says whether permission ix stops or closes an agent the asking agent answers for (it started
// it, directly or through agents it started).
func (s *Service) releaseWithinCustody(ctx context.Context, ix proto.Interaction) bool {
	if ix.Kind != proto.IxPermission || !slices.Contains(custodyReleaseTools, compat.MCPToolIdentity(ix.ToolName)) {
		return false
	}
	var target struct {
		Machine   string `json:"machine"`
		SessionID string `json:"session_id"`
	}
	if json.Unmarshal(ix.ToolInput, &target) != nil || target.SessionID == "" || target.SessionID == ix.SessionID {
		return false
	}
	machine := target.Machine
	if machine == "" {
		machine = ix.MachineID
	}
	return s.custodyCovers(ctx, s.canonical(ix.MachineID), ix.SessionID, s.canonical(machine), target.SessionID)
}

// routeOnChain is step 3: card ix climbs the custody chain of the agent that raised it, from its first conversation.
// False when ix is not a card a conversation can decide (routable) or no chain names the agent.
func (s *Service) routeOnChain(ix proto.Interaction) bool {
	if !routable(ix) {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if s.wasEscalated(ctx, ix) {
		return false
	}
	machine := s.canonical(ix.MachineID)
	dispatch := cmp.Or(s.cardDispatch(ctx, ix), ix.SessionID)
	chain, ok := s.custodyChain(ctx, machine, dispatch)
	if !ok {
		return false
	}
	home := s.canonical(s.settings(ctx).MachineID)
	ladder, machines, tasks := s.chainLadder(ctx, chain, machine, dispatch, home)
	if len(ladder) == 0 {
		return false
	}
	t, found := s.taskOf(ctx, machine, dispatch)
	return s.attachChainRoute(ctx, ix, ladder, machines, tasks, home, openReviewID(t, found), opt.Some(chain), "")
}

// attachChainRoute puts card ix on ladder; chain (a custody chain's route) or via (any other) is for its log line only.
func (s *Service) attachChainRoute(ctx context.Context, ix proto.Interaction, ladder, machines, tasks []string, home, work string, chain opt.Option[custody.Chain], via string) bool {
	s.fleet.mu.Lock()
	p := s.fleet.interactions[ix.ID]
	if p == nil || p.claimed || p.told || !p.ix.CreatedAt.Equal(ix.CreatedAt) {
		s.fleet.mu.Unlock()
		return true // a stale announcement never falls through to the owner
	}
	if p.route != nil {
		s.fleet.mu.Unlock()
		return true
	}
	now := time.Now()
	p.route = &askRoute{machine: home, machines: machines, ladder: ladder, routedAt: now, since: now, held: now,
		onChain: true, work: work, tasks: tasks}
	p.ix.Delegating = true
	shown := p.ix
	s.fleet.mu.Unlock()
	s.show(shown)
	s.workEvent(ix.MachineID, ix.SessionID, "ask_routed_chain", map[string]any{
		"to": ladder[0], "kind": ix.Kind, "id": ix.ID, "chain": strings.Join(ladder, " > "),
	})
	chain.Match(func(c custody.Chain) { s.logf("card %s on its custody chain: %s", ix.ID, custodyadapt.Log(c)) },
		func() { s.logf("card %s on its custody chain: %s", ix.ID, via) })
	if v, suppressed := s.cardBurstTracker().ShouldSuppressNotification(ix.ID); suppressed {
		s.noteCardBurstCoalesced(ix, v, "chain_route")
		return true
	}
	s.relayChainCard(ctx, ix, ladder[0], machines[0], now)
	return true
}

// relayChainCard hands card ix to conversation to on computer machine as a relay tied to the rung it reached at held,
// so a relay left from an earlier rung cannot answer it. A relay that cannot be queued durably marks this rung failed:
// its hold runs even while the rung looks busy and then hands the card up.
func (s *Service) relayChainCard(ctx context.Context, ix proto.Interaction, to, machine string, held time.Time) {
	task := ""
	s.fleet.mu.Lock()
	if p := s.fleet.interactions[ix.ID]; p != nil && p.route != nil && p.route.held.Equal(held) && p.route.step < len(p.route.tasks) {
		task = p.route.tasks[p.route.step]
	}
	s.fleet.mu.Unlock()
	if task != "" {
		s.chainCardToAgent(ctx, ix, task, to, held)
		return
	}
	src := s.inputCardSource(ix, false)
	// The rung answers the card itself, so the relay carries the answer instructions (not Supervisory) and is tied
	// to the rung it reached (CardRouted, at held), so a turn without action escalates it (escalateChainCardWake).
	msg := routedCardRelay(ix, src, held, prompts.RoutedCard{Language: string(s.lang(ctx))})
	msg.CardRouted = true
	if _, err := s.queueRelayDurable(to, msg); err != nil {
		s.chainCardRelayFailed(ix.ID, held)
		s.workEvent(ix.MachineID, ix.SessionID, "ask_chain_delivery_failed", map[string]any{"id": ix.ID, "to": to, "reason": "queue_not_durable"})
		return
	}
	// A rung on a turn sees it in its next tool call (a2aAttachInTurn), rather than once the turn ends.
	s.a2aInTurn.Hold(to, "card:"+ix.ID, time.Now(), inTurnNote{Card: ix.ID, At: msg.At, Text: msg.Text, Relayed: true})
	s.signalInTurn(ctx, machine, to)
	s.drainAfter(machine, to, 0)
	s.publish(ctx)
}

// chainA2ATask is the open A2A task by which agent above started agent below (a2a_send with a cwd); "" when none.
func (s *Service) chainA2ATask(ctx context.Context, below, above a2aRef) string {
	st, err := s.a2aStore()
	if err != nil {
		return ""
	}
	rows, _ := st.A2ALaunchesForTargets(ctx, below.Machine, []string{below.Session})
	for _, r := range rows {
		if r.SourceSession == above.Session && s.canonical(r.SourceMachine) == above.Machine && !relaypriority.A2ATerminal(r.State) {
			return r.ID
		}
	}
	return ""
}

// chainCardToAgent hands card ix to agent rung to as its A2A task's input_required (the design's section 3.3.2): the
// agent answers it by replying on that task (answerChainCardOnA2A), and its rung's hold starts now.
func (s *Service) chainCardToAgent(ctx context.Context, ix proto.Interaction, task, to string, held time.Time) {
	text := routedCardRelay(ix, s.inputCardSource(ix, false), held, prompts.RoutedCard{Language: string(s.lang(ctx)), A2A: true}).Text
	st, err := s.a2aStore()
	for range 5 {
		var t *a2aTask
		if err != nil {
			break
		}
		if t, err = decodeA2A(st.A2AGet(ctx, task)); err == nil && t == nil {
			err = errA2ANotFound
		}
		if err != nil {
			break
		}
		if changed, e := a2aAppendOnce(t, a2aEvent{ID: "card-" + ix.ID, Kind: "status", State: a2aInput, Text: text, Delivery: a2aQueued}); e != nil || !changed {
			err = e
			break
		}
		if err = s.a2aSave(ctx, st, t); !errors.Is(err, errA2AConflict) {
			break
		}
	}
	if err != nil {
		s.chainCardRelayFailed(ix.ID, held)
		s.workEvent(ix.MachineID, ix.SessionID, "ask_chain_delivery_failed", map[string]any{"id": ix.ID, "to": to, "reason": err.Error()})
		return
	}
	s.a2aSignal()
	s.chainCardDelivered(to, ix.ID, held)
}

// answerChainCardOnA2A is agent c's reply (a2a_send on task id, text) to a card handed to it on that task
// (chainCardToAgent): an approval's first word is allow or deny, then the reason; a one-question card's text is its
// answer. It is answered as by interaction_answer, by a rung of the card's chain. False when the reply is not to such a
// card, which then goes to the agent as any reply.
func (s *Service) answerChainCardOnA2A(ctx context.Context, st a2aStore, cfg assistantwire.A2AConfig, c a2aCaller, id, msgID, text string) (any, bool, error) {
	t, err := s.a2aGet(ctx, st, cfg, c, id)
	if err != nil || t.Source() != c.Ref || t.State != a2aInput || len(t.Events) == 0 {
		return nil, false, nil
	}
	card, ok := strings.CutPrefix(t.Events[len(t.Events)-1].ID, "card-")
	ix, pending := s.pendingIx(card)
	if !ok || !pending {
		return nil, false, nil
	}
	word, reason, _ := strings.Cut(strings.TrimSpace(text), " ")
	allow := strings.EqualFold(word, "allow")
	var out string
	switch {
	case (ix.Kind == proto.IxPermission || ix.Kind == proto.IxPlan) && (allow || strings.EqualFold(word, "deny")):
		out, err = s.answerApprovalCard(ctx, c.Ref.Session, ix, &allow, reason)
	case ix.Kind == proto.IxQuestion && len(ix.Questions) == 1:
		raw, _ := json.Marshal(map[string]any{"machine": ix.MachineID, "session_id": ix.SessionID, "interaction_id": ix.ID,
			"answers": map[string]string{ix.Questions[0].Question: strings.TrimSpace(text)}})
		out, err = s.toolInteractionAnswer(ctx, c.Ref.Session, raw)
	default:
		err = fmt.Errorf("%w: card %s waits for your decision: reply with allow or deny, then the reason", errA2AInvalid, ix.ID)
	}
	if err != nil {
		return nil, true, err
	}
	_, _ = s.a2aMutate(ctx, st, cfg, c, id, func(t *a2aTask) (bool, error) {
		return a2aAppendOnce(t, a2aEvent{ID: msgID, Kind: "status", State: a2aWorking})
	})
	return map[string]any{"task_id": id, "card": ix.ID, "answered": out}, true, nil
}

// chainCardRelayFailed marks rung held's relay failed; the marker equals held, so moving rung clears it.
func (s *Service) chainCardRelayFailed(id string, held time.Time) {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	if p := s.fleet.interactions[id]; p != nil && p.route != nil && p.route.held.Equal(held) {
		p.route.deliveryFailedAt = held
	}
}

// chainCardDelivered marks chain card id, relayed at at, as shown to conversation to: its rung's hold starts now.
func (s *Service) chainCardDelivered(to, id string, at time.Time) {
	now := time.Now()
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	if p := s.fleet.interactions[id]; (relayMsg{Card: id, At: at, CardRouted: true}).pendingCardWakeAt(p, to, now) {
		p.route.delivered, p.route.since = true, now
	}
}

func (s *Service) cardShownInTurnWithPrev(to, id string, at time.Time, forWake bool) (prevSince, prevInTurn time.Time, ok bool) {
	now := time.Now()
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	p := s.fleet.interactions[id]
	if p == nil || p.claimed || p.told || p.route == nil || p.route.at() != to || !p.route.held.Equal(at) || p.route.delivered ||
		!now.Before(p.ix.ExpiresAt) {
		return time.Time{}, time.Time{}, false
	}
	prevSince, prevInTurn = p.route.since, p.route.inTurn
	p.route.delivered, p.route.since, p.route.inTurn, p.route.wakeInFlight = true, now, at, forWake
	return prevSince, prevInTurn, true
}

// commitCardShownInTurnWake clears the in-flight wake marker once the wake carrying card id has finished without
// rolling back, allowing any deferred sigAsk digest to retire cleanly as moot.
func (s *Service) commitCardShownInTurnWake(to, id string, at time.Time) {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	if p := s.fleet.interactions[id]; p != nil && p.route != nil && p.route.at() == to && p.route.held.Equal(at) {
		p.route.wakeInFlight = false
	}
}

// undoCardShownInTurn rolls back cardShownInTurnWithPrev when an assistant wake that merged card id failed without
// delivery, provided the card is still pending, unexpired, and waiting at the same rung.
func (s *Service) undoCardShownInTurn(to, id string, at, prevSince, prevInTurn time.Time) bool {
	now := time.Now()
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	p := s.fleet.interactions[id]
	if p != nil && p.route != nil && p.route.at() == to && p.route.held.Equal(at) {
		p.route.wakeInFlight = false
	}
	if p == nil || p.claimed || p.told || p.route == nil || p.route.at() != to || !p.route.held.Equal(at) ||
		!p.route.delivered || !p.route.inTurn.Equal(at) || !now.Before(p.ix.ExpiresAt) {
		return false
	}
	p.route.delivered, p.route.since, p.route.inTurn = false, prevSince, prevInTurn
	return true
}

// climbChainCardLocked moves chain card p one rung up, as a timeout, an explicit hand-up or a rung's turns without
// action do. At the main conversation it stays: it waits there, reminded at most askRemindMax times, and is never handed
// to the owner. It returns the rung to deliver to now ("" when nothing is delivered), its computer and its step.
// s.fleet.mu is held.
func (s *Service) climbChainCardLocked(r *askRoute, now time.Time) (to, machine string, step int) {
	r.since, r.held, r.delivered, r.wakeInFlight = now, now, false, false
	if r.step+1 < len(r.ladder) {
		r.step++
		return r.at(), r.machineAt(), r.step
	}
	r.step, r.parked = len(r.ladder)-1, true
	if r.reminders >= askRemindMax {
		return "", "", r.step
	}
	r.reminders++
	r.reminded = true
	return r.at(), r.machineAt(), r.step
}

// chainUp is a chain card that moved to (or was reminded at) conversation to on computer machine, at rung step, held
// there from held.
type chainUp struct {
	ix                proto.Interaction
	from, to, machine string
	step              int
	held              time.Time
}

// climbChainCards delivers chain cards that moved or were reminded (askTick, escalateChainCardWake, ask_escalate).
func (s *Service) climbChainCards(ups []chainUp) {
	if len(ups) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for _, u := range ups {
		s.logf("ask %s: up its custody chain from %s to %s (rung %d)", u.ix.ID, short(u.from), short(u.to), u.step)
		s.workEvent(u.ix.MachineID, u.ix.SessionID, "ask_chain_escalated", map[string]any{"id": u.ix.ID, "from": u.from, "to": u.to, "step": u.step})
		s.relayChainCard(ctx, u.ix, u.to, u.machine, u.held)
	}
}

// escalateChainCardWake is a chain card's wake that ended without action (card_wake.go): the card climbs a rung, and
// at the main conversation it stays (reminded a bounded number of times). Never the owner. s.fleet.mu is held and
// released here.
func (s *Service) escalateChainCardWakeLocked(p *pending, from string, now time.Time) {
	r := p.route
	to, machine, step := s.climbChainCardLocked(r, now)
	up := chainUp{ix: p.ix, from: from, to: to, machine: machine, step: step, held: r.held}
	s.fleet.mu.Unlock()
	if to == "" {
		s.workEvent(up.ix.MachineID, up.ix.SessionID, "ask_chain_parked", map[string]any{"id": up.ix.ID, "at": from})
		return
	}
	s.climbChainCards([]chainUp{up})
}

// escalateChainAskLocked is ask_escalate on a chain card by the conversation self holding it: below the main
// conversation the card goes one conversation up the chain; at the main conversation only a card the owner must
// decide (why_owner) goes to the owner, which the caller does. It returns the result text and true when it handled the
// call. s.fleet.mu is held; it is released when handled.
func (s *Service) escalateChainAskLocked(ctx context.Context, p *pending, self string, esc escalation) (string, bool, error) {
	r := p.route
	if !r.onChain {
		return "", false, nil
	}
	if r.step+1 >= len(r.ladder) {
		if esc.whyOwner != "" {
			return "", false, nil
		}
		s.fleet.mu.Unlock()
		return "", true, fmt.Errorf("interaction %s is a card of an agent your conversation answers for: decide it with interaction_answer, or give why_owner when only the owner can decide it", p.ix.ID)
	}
	before := *r
	now := time.Now()
	to, machine, step := s.climbChainCardLocked(r, now)
	up := chainUp{ix: p.ix, from: self, to: to, machine: machine, step: step, held: r.held}
	s.fleet.mu.Unlock()
	s.retireRoutedCardWakes(ctx, self, p.ix.ID, before)
	s.climbChainCards([]chainUp{up})
	text, err := cardpolicy.EscalationResult("The card went one level up its custody chain, to " + to + ".")
	return text, true, err
}

// climbTaskAsks is ask_escalate without why_owner by self, a space's conversation supervising task todo (M4): its
// cards ids it holds go one rung up its chain, to its space's supervisor, and from there to main, never to the owner.
// A chain card is relayed as any rung of its chain is (relayChainCard), a to-do's card signalled (signalAsk).
func (s *Service) climbTaskAsks(ctx context.Context, todo, self string, ids []string, d proto.Delegate) (string, error) {
	cfg := s.settings(ctx)
	chain := s.supervisionChainAbove(ctx, self)
	if len(chain) < 2 {
		return "", errDirectionUnavailable
	}
	up := chain[1:]
	upMachines, now := s.askLadderMachines(ctx, up, cfg.MachineID), time.Now()
	type climbed struct {
		ix      proto.Interaction
		step    int
		onChain bool
	}
	var ups []climbed
	s.fleet.mu.Lock()
	for _, id := range ids {
		p := s.fleet.interactions[id]
		if p == nil || p.route == nil || p.claimed || p.told || p.route.at() != self {
			continue
		}
		r := p.route
		ms := slices.Clone(r.machines)
		for len(ms) <= r.step {
			ms = append(ms, r.machine)
		}
		r.ladder, r.machines = append(slices.Clone(r.ladder[:r.step+1]), up...), append(ms[:r.step+1], upMachines...)
		r.tasks = r.tasks[:min(len(r.tasks), r.step+1)]
		r.step++
		r.since, r.held, r.delivered, r.parked = now, now, false, false
		ups = append(ups, climbed{p.ix, r.step, r.onChain})
	}
	s.fleet.mu.Unlock()
	if len(ups) == 0 {
		return "", fmt.Errorf("task %s has no card waiting with you", todo)
	}
	for _, u := range ups {
		s.workEvent(u.ix.MachineID, u.ix.SessionID, "ask_escalated_up", map[string]any{"id": u.ix.ID, "from": self, "to": up[0], "todo": todo, "reason": d.Reason})
		if u.onChain {
			s.relayChainCard(ctx, u.ix, up[0], upMachines[0], now)
		} else {
			s.signalAsk(todo, up[0], u.ix, u.step)
		}
	}
	return cardpolicy.EscalationResult(fmt.Sprintf("%d card(s) of task %s went one level up, to %s, with your reason; the owner is not asked. "+
		"Tell the main conversation how it ends with conversation_send when that matters.", len(ups), todo, up[0]))
}

// reportHasSupervisor says whether the to-do of the agent that raised ix has a supervisor its report reaches.
func (s *Service) reportHasSupervisor(ctx context.Context, ix proto.Interaction) bool {
	todo, ok := s.taskOf(ctx, ix.MachineID, ix.SessionID)
	return ok && todo.Supervision != nil && todo.Supervision.Supervisor != ""
}
