package assistant

import (
	"cmp"
	"context"
	"errors"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/devicecontrol"
	"github.com/nwverse/persona/server/internal/proto"
	"slices"
	"time"
)

func questionOwnerSource(ix proto.Interaction) string {
	return cardpolicy.QuestionOwnerSource(ix)
}

// internalCard admits only decisions within the supervisor's authority. A source
func (s *Service) internalCard(ix proto.Interaction) bool {
	if secretOrForm(ix) || ix.Private || ix.OutwardWrite || ix.DecisionClass.Valid() || ix.OwnerProposal || ix.ApprovalBatchID != "" || ix.Reversible != nil && !*ix.Reversible {
		return false
	}
	src := s.inputCardSource(ix, false)
	if ix.ToolName == "ask_user" {
		return questionOwnerSource(ix) == ""
	}
	if src == cardExtensionApproval {
		// The source label alone does not prove authority: an unknown extension
		return proto.InternalMaintenanceApproval(ix)
	}
	if src == cardDeviceControl {
		return devicecontrol.EligibleForSupervisor(ix) && devicecontrol.OwnerRefusalRequired(ix, userApproval(ix)) == ""
	}
	if src == cardConfirmOutbound {
		// Only the owned-Agent path opts in, after the track boundary was checked.
		return ix.ToolName == "agent_send"
	}
	if ix.Kind == proto.IxScreen && (!supervisedScreen(ix) || s.userScreenFor(context.Background(), ix) != "") {
		return false
	}
	if ix.Kind == proto.IxPermission && userApproval(ix) != "" {
		return false
	}
	return src == cardAgentPermission || src == cardAgentQuestion || src == cardToolPermission && proto.InternalMaintenanceApproval(ix)
}

// activeInternalCard needs the manager-owned reviewer entry rather than the
func (s *Service) activeInternalCard(ix proto.Interaction) bool {
	if !s.internalCard(ix) {
		return false
	}
	src := s.inputCardSource(ix, false)
	if ix.ToolName == "ask_user" || src == cardConfirmOutbound || src == cardExtensionApproval {
		return true
	}
	if src == cardDeviceControl {
		return !s.interactiveOwnerDeviceControl(context.Background(), ix)
	}
	if s.supervisorConversation(context.Background(), ix.SessionID) {
		return !s.ownerStartedSupervisorPermission(context.Background(), ix)
	}
	unattended, _ := s.unattendedAssistantPermission(context.Background(), ix)
	return unattended
}

// unattendedAssistantPermission uses origin only to select conversations to inspect.
func (s *Service) unattendedAssistantPermission(ctx context.Context, ix proto.Interaction) (bool, error) {
	src := s.inputCardSource(ix, false)
	if ix.Kind != proto.IxPermission || (src != cardAgentPermission && src != cardDeviceControl) || !s.unattendedAssistantConversation(ctx, ix.MachineID, ix.SessionID) {
		return false, nil
	}
	in := s.permissionTurnInput(ctx, ix)
	if in.err != nil {
		return true, in.err
	}
	return !in.owner, nil
}

// turnInput is who started the turn a permission was raised in, read from that conversation's latest turn: the
type turnInput struct {
	owner bool
	err   error
}

// permissionTurnInput reads who started the latest turn of the conversation that raised ix. The first owner message
func (s *Service) permissionTurnInput(ctx context.Context, ix proto.Interaction) turnInput {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	items, read := s.lastTurnItems(withLiveHistoryRead(ctx), s.canonical(ix.MachineID), ix.SessionID)
	if !read || len(items) == 0 {
		return turnInput{err: errors.New("unattended permission turn unavailable")}
	}
	owner, background, err := cardpolicy.ScanPermissionTurnItems(items)
	if err == nil && !owner && !background {
		err = errors.New("unattended permission has no current input")
	}
	return turnInput{owner: owner, err: err}
}

// ownerStartedSupervisorPermission: a supervising conversation (main, background supervisor, leader) asks for a tool
func (s *Service) ownerStartedSupervisorPermission(ctx context.Context, ix proto.Interaction) bool {
	src := s.inputCardSource(ix, false)
	if ix.Kind != proto.IxPermission || (src != cardAgentPermission && src != cardDeviceControl) || !s.supervisorConversation(ctx, ix.SessionID) {
		return false
	}
	in := s.permissionTurnInput(ctx, ix)
	return in.err == nil && in.owner
}

// interactiveOwnerDeviceControl reports whether a non-six-class device_control permission card was raised in an
func (s *Service) interactiveOwnerDeviceControl(ctx context.Context, ix proto.Interaction) bool {
	if ix.Kind != proto.IxPermission || ix.SessionID == "" {
		return false
	}
	if s.supervisorConversation(ctx, ix.SessionID) {
		return s.ownerStartedSupervisorPermission(ctx, ix)
	}
	machine := s.canonical(ix.MachineID)
	if _, ok := s.custodyChain(ctx, machine, ix.SessionID); ok {
		return false
	}
	if _, ok := s.custodyConversationChain(ctx, ix.SessionID); ok {
		return false
	}
	if unattended, err := s.unattendedAssistantPermission(ctx, ix); err != nil || unattended {
		return false
	}
	c, err := s.assistantConversation(ctx, ix.SessionID)
	if err != nil || !c.Assistant {
		return false
	}
	in := s.permissionTurnInput(ctx, ix)
	return in.err == nil && in.owner
}

// unattendedAssistantConversation distinguishes hub-started work from the owner's
func (s *Service) unattendedAssistantConversation(ctx context.Context, machine, sid string) bool {
	if machine == "" || sid == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	machine = s.canonical(machine)
	cfg := s.settings(ctx)
	if sc, err := s.schedule().LockedSchedule(ctx); err == nil {
		found := slices.ContainsFunc(sc.Tasks, func(task schedule.Task) bool {
			return cardpolicy.ScheduleTaskMatchesSession(task.RunSessionID, s.canonical(task.RunMachineID), task.SessionID, s.canonical(cmp.Or(task.MachineID, cfg.MachineID)), sid, machine)
		})
		sc.Mu.Unlock()
		if found {
			return true
		}
	}
	o, _ := s.origins().Of(ctx, sid)
	return o.OnMachine(machine, func(machine, noted string) bool { return s.canonical(noted) == machine }) && cardpolicy.UnattendedOriginKind(o.Kind())
}

// internalReviewer never sends an approval back to the conversation that raised
func (s *Service) internalReviewer(ctx context.Context, ix proto.Interaction) (string, string) {
	return s.internalReviewerFor(ctx, ix, s.cardRouteDecisionFor(ctx, ix))
}

// internalReviewerFor picks the reviewer from one resolved card decision so reviewer/ownership/task share one parse.
func (s *Service) internalReviewerFor(ctx context.Context, ix proto.Interaction, d cardRouteDecision) (string, string) {
	cfg := s.settings(ctx)
	home := s.canonical(cfg.MachineID)
	machineOf := func(id string) string {
		if id == cfg.Main {
			return s.canonical(cfg.mainRouteMachine())
		}
		if id == cfg.BackgroundSupervisor {
			return s.canonical(cmp.Or(cfg.BackgroundSupervisorMachineID, cfg.MachineID))
		}
		return s.canonical(s.conversationMachine(ctx, id, ""))
	}
	if s.supervisorConversation(ctx, ix.SessionID) && ix.SessionID != cfg.Main {
		return cfg.Main, machineOf(cfg.Main) // a source task cannot send a supervisor's own approval downwards
	}
	if ix.SessionID == cfg.Main && cfg.Main != "" {
		id, machine, ok := s.resolveBackgroundReviewer(ctx, ix.SessionID)
		if ok {
			return id, machine
		}
		// Main's own cards fail closed without an independent reviewer: returning Main would self-approve.
		return "", machine
	}
	// A standalone unattended conversationhistory.OriginInbox card offloads to the independent background reviewer; unknown ownership or
	if cardpolicy.OffloadInboxToBackground(s.inboxRouteFacts(ctx, ix, d.ownership)) {
		if id, machine, ok := s.resolveBackgroundReviewer(ctx, ix.SessionID); ok {
			return id, machine
		}
	}
	if d.target != "" && d.target != ix.SessionID {
		return d.target, machineOf(d.target)
	}
	return "", home
}

// inboxRouteFacts gathers the live origin and turn proofs for the pure offload decision.
func (s *Service) inboxRouteFacts(ctx context.Context, ix proto.Interaction, ownership cardpolicy.InboxOwnership) cardpolicy.InboxRouteFacts {
	inbox, known := s.origins().Inbox(ctx, ix.MachineID, ix.SessionID)
	permission, turnKnown, unattended := false, false, false
	if ix.Kind == proto.IxPermission {
		permission = true
		u, err := s.unattendedAssistantPermission(ctx, ix)
		turnKnown = err == nil
		unattended = err == nil && u
	}
	return cardpolicy.NewInboxRouteFacts(inbox, known, permission, turnKnown, unattended, ownership)
}

// backgroundStartCooldown bounds cold starts after failure so a card burst does not start one per card; a var for tests.
var backgroundStartCooldown = 10 * time.Second

// Internal cards and ordinary supervision share the same health probe, start and replacement.
func (s *Service) resolveBackgroundReviewer(ctx context.Context, sourceID string) (string, string, bool) {
	snapshot := func() (string, func() bool) {
		cfg := s.settings(ctx)
		id := cfg.BackgroundSupervisor
		return id, func() bool { return id != "" && id != sourceID && s.backgroundReviewerAvailable(ctx, cfg, id) }
	}
	start := func(old string) (string, error) {
		id, err := s.startBackground(context.Background())
		if err != nil {
			s.logf("supervise: background reviewer start failed, keeping pending work: %v", err)
		} else if old != "" && old != id && old != s.settings(context.Background()).Main {
			s.migrateReplacedBackground(context.Background(), old)
		}
		return id, err
	}
	id, err := s.background.ResolveReviewer(ctx, backgroundStartCooldown, snapshot, start)
	cfg := s.settings(context.Background())
	if !cardpolicy.BackgroundStartSucceeded(err, id, sourceID) || cfg.BackgroundSupervisor != id {
		return "", s.canonical(cfg.MachineID), false
	}
	return id, s.canonical(cmp.Or(cfg.BackgroundSupervisorMachineID, cfg.MachineID)), true
}

// migrateReplacedBackground moves every card/queue still bound to a reviewer that a replacement just retired to Main,
func (s *Service) migrateReplacedBackground(ctx context.Context, oldBG string) {
	if oldBG == "" {
		return
	}
	// Concrete retirement evidence for the evidence-only backstop sweep.
	s.background.MarkRetired(oldBG)
	b := &s.supervise
	b.dedupMu.Lock()
	defer b.dedupMu.Unlock()
	main := s.settings(ctx).Main
	lost := s.backgroundLostWithOpts(ctx, oldBG, main, s.webBase(ctx), backgroundLostOpts{requeue: true})
	// The replacement path must not drop the old reviewer's queued supervise signals.
	s.requeueBackgroundLostSignals(lost)
}

// reconcileStaleBackgroundRungs is the backgroundStranded backstop for a reviewer id replaced without the start hook
func (s *Service) reconcileStaleBackgroundRungs(ctx context.Context, cfg Settings) {
	if cfg.Main == "" {
		return
	}
	cur := cfg.BackgroundSupervisor
	// Act ONLY on concretely evidenced retired/replaced ids: the in-memory set populated by a replacement
	// or an outgrown reservation. The old broad scan of every non-main/non-current rung crushed research->lead->main
	// chains and swept ordinary conversation_send messages.
	stale := map[string]bool{}
	add := func(id string) {
		if id == "" || id == cfg.Main || id == cur {
			return
		}
		stale[id] = true
	}
	for _, id := range s.background.RetiredIDs() {
		add(id)
	}
	// An explicit outgrown mark (background.Book.Outgrown) is retirement evidence too.
	for _, id := range s.background.OutgrownIDs() {
		add(id)
	}
	// The outgrown retirement reservation (relayBook.replacing[id] > 0) is concrete evidence too.
	for _, id := range s.relays.replacingRefs().Keys() {
		add(id)
	}
	for old := range stale {
		if s.supervisionRoleOf(ctx, old).IsLeader() {
			continue
		}
		if _, isSeat := s.activeSupervisor(ctx, old); isSeat {
			continue
		}
		s.supervise.dedupMu.Lock()
		// Backstop migrates CARD relays only; ordinary conversation_send stays with its base semantics.
		lost := s.backgroundLostCardsOnly(ctx, old, cfg.Main, s.webBase(ctx))
		s.requeueBackgroundLostSignals(lost)
		s.supervise.dedupMu.Unlock()
	}
}
func validInternalAnswer(ix proto.Interaction, r proto.Resolution) bool {
	return cardpolicy.ValidInternalAnswer(ix, r, time.Now())
}
