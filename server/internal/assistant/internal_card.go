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

func askUserDecisionClass(whyOwner, ownerAction string) proto.DecisionClass {
	return cardpolicy.AskUserDecisionClass(whyOwner, ownerAction)
}
func questionOwnerSource(ix proto.Interaction) string {
	return cardpolicy.QuestionOwnerSource(ix)
}

// internalCard admits only decisions within the supervisor's authority. A source
func (s *Service) internalCard(ix proto.Interaction) bool {
	if secretOrForm(ix) || ix.Private || ix.OutwardWrite || ix.DecisionClass.Valid() || ix.OwnerProposal || ix.ApprovalBatchID != "" {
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
	// Always read live turn items from the runtime: an active first turn (for example an Antigravity session whose
	items, read := s.lastTurnItems(withLiveHistoryRead(ctx), s.canonical(ix.MachineID), ix.SessionID)
	if !read || len(items) == 0 {
		return turnInput{err: errors.New("unattended permission turn unavailable")}
	}
	owner, background, err := cardpolicy.ScanPermissionTurnItems(items)
	if err != nil {
		return turnInput{err: err}
	}
	if owner {
		return turnInput{owner: true}
	}
	if !background {
		return turnInput{err: errors.New("unattended permission has no current input")}
	}
	return turnInput{}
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
	b := &s.origins
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.originsLocked(ctx) {
		return false
	}
	o := b.m[sid]
	if o == nil || o.MachineID != "" && s.canonical(o.MachineID) != machine {
		return false
	}
	return cardpolicy.UnattendedOriginKind(o.Origin)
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
	// A standalone unattended OriginInbox card offloads to the independent background reviewer; unknown ownership or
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
	inbox, known := s.inboxOrigin(ctx, ix.MachineID, ix.SessionID)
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

type backgroundStartCall struct {
	done chan struct{}
	id   string
	err  error
}

// resolveBackgroundReviewer reuses a healthy configured reviewer or starts a replacement; concurrent starts share one flight.
func (s *Service) resolveBackgroundReviewer(ctx context.Context, sourceID string) (id, machine string, ok bool) {
	s.background.mu.Lock()
	cfg := s.settings(ctx)
	home := s.canonical(cfg.MachineID)
	oldBG := cfg.BackgroundSupervisor // a replaced reviewer's id: its cards/queues must migrate
	s.background.mu.Unlock()
	probeID := cfg.BackgroundSupervisor
	available := probeID != "" && probeID != sourceID && s.backgroundReviewerAvailable(ctx, cfg, probeID)
	if err := ctx.Err(); err != nil { // cancellation during the probe wins even if it succeeded
		return "", home, false
	}
	s.background.mu.Lock()
	live := s.settings(ctx)
	if live.BackgroundSupervisor != "" && live.BackgroundSupervisor != sourceID && live.BackgroundSupervisor != oldBG {
		s.background.mu.Unlock()
		healthy := s.backgroundReviewerAvailable(ctx, live, live.BackgroundSupervisor)
		if healthy && ctx.Err() == nil {
			return live.BackgroundSupervisor, s.canonical(cmp.Or(live.BackgroundSupervisorMachineID, live.MachineID)), true
		}
		s.background.mu.Lock()
	}
	if err := ctx.Err(); err != nil {
		s.background.mu.Unlock()
		return "", home, false
	}
	if available && (live.BackgroundSupervisor == probeID || live.BackgroundSupervisor == "" || live.BackgroundSupervisor == sourceID) {
		s.background.mu.Unlock()
		return probeID, s.canonical(cmp.Or(cfg.BackgroundSupervisorMachineID, cfg.MachineID)), true
	}
	if !s.background.lastStartFail.IsZero() && time.Since(s.background.lastStartFail) < backgroundStartCooldown {
		s.background.mu.Unlock()
		return "", home, false
	}
	if flight := s.background.startFlight; flight != nil {
		s.background.mu.Unlock()
		select {
		case <-flight.done:
		case <-ctx.Done():
			return "", home, false
		}
		return s.backgroundReviewerResult(flight, sourceID, home)
	}
	flight := &backgroundStartCall{done: make(chan struct{})}
	s.background.startFlight = flight
	s.background.mu.Unlock()
	// Start off the caller ctx but with a detached bounded timeout: a cancelling caller stops waiting, not the shared attempt.
	go func() {
		started, err := s.startBackground(context.Background())
		s.background.mu.Lock()
		flight.id, flight.err = started, err
		s.background.startFlight = nil
		if err != nil {
			s.background.lastStartFail = time.Now()
		}
		s.background.mu.Unlock()
		// A replacement retires oldBG: migrate its pending cards/queues to Main before waiters observe the new reviewer.
		if err == nil && oldBG != "" && oldBG != started && oldBG != cfg.Main {
			s.migrateReplacedBackground(context.Background(), oldBG)
		}
		close(flight.done)
	}()
	select {
	case <-flight.done:
	case <-ctx.Done():
		return "", home, false
	}
	return s.backgroundReviewerResult(flight, sourceID, home)
}

// backgroundReviewerResult maps a shared start flight to the result, re-reading the machine after success.
func (s *Service) backgroundReviewerResult(flight *backgroundStartCall, sourceID, home string) (string, string, bool) {
	if !cardpolicy.BackgroundStartSucceeded(flight.err, flight.id, sourceID) {
		return "", home, false
	}
	cfg := s.settings(context.Background())
	return flight.id, s.canonical(cmp.Or(cfg.BackgroundSupervisorMachineID, cfg.MachineID)), true
}

// migrateReplacedBackground moves every card/queue still bound to a reviewer that a replacement just retired to Main,
func (s *Service) migrateReplacedBackground(ctx context.Context, oldBG string) {
	if oldBG == "" {
		return
	}
	// Concrete retirement evidence for the evidence-only backstop sweep.
	s.background.markBackgroundRetired(oldBG)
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
	for _, id := range s.background.backgroundRetiredIDs() {
		add(id)
	}
	// An explicit outgrown mark (rounds.outgrown) is retirement evidence too.
	for _, id := range s.background.backgroundOutgrownIDs() {
		add(id)
	}
	// The outgrown retirement reservation (relayBook.replacing[id] > 0) is concrete evidence too.
	r := &s.relays
	r.mu.Lock()
	for id, n := range r.replacing {
		if n > 0 {
			add(id)
		}
	}
	r.mu.Unlock()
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
