package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// nonOwnerCardTarget resolves who handles a non-six-class card instead of pushing it to the owner:
// the task's supervisor when the session belongs to an open supervised to-do, otherwise the main
// conversation (or the background supervisor when the main conversation itself raised the card).
// An empty target means no conversation is configured. Standalone means the source session has no open to-do.
func (s *Service) nonOwnerCardTarget(ctx context.Context, machine, sessionID string) (target string, standalone bool) {
	cfg := s.settings(ctx)
	if machine != "" && sessionID != "" && s.ensureTodosLoaded(ctx) == nil {
		canon := s.canonical(machine)
		t, found := s.todoOfSession(ctx, canon, sessionID)
		if !found {
			if c, ok := s.session(ctx, canon, sessionID); ok {
				t, found = s.dedicatedTaskWorkspaceTodo(ctx, machine, c.Cwd)
			}
		}
		standalone = !found
		if found && t.Supervision != nil {
			switch t.Supervision.state(t) {
			case reviewAccepted, reviewCancelled:
			default:
				if s.agentSupervised(t) {
					if above, _ := s.supervisorAboveTask(ctx, t); above != "" && above != sessionID {
						return above, false
					}
				} else if sup := s.effectiveSupervisor(ctx, cfg, t); sup != "" && sup != sessionID {
					return sup, false
				}
			}
		}
	}
	if cfg.Main != "" && sessionID == cfg.Main && cfg.BackgroundSupervisor != "" && cfg.BackgroundSupervisor != cfg.Main {
		return cfg.BackgroundSupervisor, false
	}
	return cfg.Main, standalone
}

// scheduleFailureTarget resolves who handles a failed scheduled run instead of pushing it to the
// owner: the supervisor of the task's originating session (if any), the originating leader/main
// conversation itself, or the main conversation. Returns ("", false) when none is configured.
func (s *Service) scheduleFailureTarget(ctx context.Context, t Task) (string, bool) {
	cfg := s.settings(ctx)
	if t.SessionID != "" {
		machine := cmp.Or(t.MachineID, cfg.MachineID)
		if machine != "" {
			canon := machine
			if s.devs != nil {
				canon = s.devs.Canonical(machine)
			}
			if td, ok := s.todoOfSession(ctx, canon, t.SessionID); ok && td.Supervision != nil {
				switch td.Supervision.state(td) {
				case reviewAccepted, reviewCancelled:
				default:
					if sup := s.effectiveSupervisor(ctx, cfg, td); sup != "" {
						return sup, true
					}
				}
			}
		}
		if t.SessionID == cfg.Main || slices.Contains(cfg.Leaders, t.SessionID) {
			return t.SessionID, true
		}
	}
	if cfg.Main != "" {
		return cfg.Main, true
	}
	return "", false
}

// handNonOwnerCard gives an internal decision an accountable reviewer and active,
// durable delivery. The pending interaction owns its answer and expiry; stale
// relays cannot authorize another occurrence. Owner-only cards stay out of it.
func (s *Service) handNonOwnerCard(ix proto.Interaction) bool {
	// Preserve the private ("Just me") permission's App-only boundary across every session:
	// it is neither supervisor-readable nor an alert on another surface.
	if ix.Private && !secretOrForm(ix) && ix.Kind == proto.IxPermission && s.inputCardSource(ix, false) == cardAgentPermission {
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
	// A private ("Just me") internal ask_user cannot be sent to a supervisor and must never fall through
	// to an owner push as an untagged category-0 ask_user.
	if ix.Private && ix.ToolName == "ask_user" && questionOwnerSource(ix) == "" && !ix.DecisionClass.Valid() {
		s.workEvent(ix.MachineID, ix.SessionID, "ask_internal_unavailable", map[string]any{"id": ix.ID, "source": cardAskUser, "reason": "private_turn"})
		_ = s.resolveRemembered(ix.ID, proto.Resolution{Dismiss: true, Reason: "internal_private_unavailable"}, false)
		return true
	}
	if s.ownerKeepsAgentCard(context.Background(), ix) {
		return false // the owner answers their Agents' cards themselves (ask_owner.go); private cards kept their boundary above
	}
	if ownerAuthLinkQuestion(ix) {
		return false // external login / OAuth / SSO authorization links go straight to the owner; private cards kept their boundary above
	}
	if !s.internalCard(ix) {
		return false
	}
	src := s.inputCardSource(ix, false)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cfg := s.settings(ctx)
	unattended, turnErr := s.unattendedAssistantPermission(ctx, ix)
	if turnErr != nil && !cfg.supervisorConversation(ix.SessionID) {
		s.workEvent(ix.MachineID, ix.SessionID, "ask_internal_unavailable", map[string]any{"id": ix.ID, "source": src, "reason": "turn_unavailable"})
		_ = s.resolveRemembered(ix.ID, proto.Resolution{Dismiss: true, Reason: "internal_turn_unavailable"}, false)
		return true
	}
	// Keep the explicit bot write-approval route; supervising read-only approvals
	// use the same accountable internal route as every other internal source.
	if src == cardAgentPermission && !cfg.supervisorConversation(ix.SessionID) && !unattended && ix.Kind == proto.IxPermission && s.nonMainAssistantPermission(ctx, ix) && s.larkModule().AskWanted(ctx, ix) {
		s.showInteractiveOwnerPermission(ix)
		return true
	}
	// Keep interactive side-chat approvals immediately answerable by the owner (#17771),
	// without delegating to a reviewer and without pushing the owner's phone as category 0 (#20947).
	// Unattended Assistant runs instead use the same reviewer authority as activeInternalCard.
	if src == cardAgentPermission && ix.Kind == proto.IxPermission && !cfg.supervisorConversation(ix.SessionID) && !unattended {
		if c, err := s.assistantConversation(ctx, ix.SessionID); err == nil && c.Assistant {
			s.showInteractiveOwnerPermission(ix)
			return true
		}
	}
	// The owner started the supervising conversation's turn: its ordinary approval is theirs at once
	// in the app without a phone push (#18719, #20947).
	if cfg.supervisorConversation(ix.SessionID) && s.ownerStartedSupervisorPermission(ctx, ix) {
		s.showInteractiveOwnerPermission(ix)
		return true
	}
	if s.wasEscalated(ctx, ix) {
		return false
	}
	to, home := s.internalReviewer(ctx, ix)
	if to == "" || home == "" || to == ix.SessionID {
		// Legacy node questions outside the five manager-owned sources keep
		// their manual-session fallback when Assistant has not been configured.
		if src == cardAgentQuestion && ix.ToolName != "ask_user" && (to == "" || to != ix.SessionID) {
			return false
		}
		s.workEvent(ix.MachineID, ix.SessionID, "ask_internal_unavailable", map[string]any{"id": ix.ID, "source": src})
		_ = s.resolveRemembered(ix.ID, proto.Resolution{Dismiss: true, Reason: "internal_reviewer_unavailable"}, false)
		return true
	}
	_, standalone := s.nonOwnerCardTarget(ctx, ix.MachineID, ix.SessionID)
	todo := ""
	if !cfg.supervisorConversation(ix.SessionID) {
		t, found := s.taskOf(ctx, s.canonical(ix.MachineID), ix.SessionID)
		if !found {
			t, found = s.dedicatedTaskWorkspaceCard(ctx, ix)
		}
		if found && t.Supervision != nil {
			if state := t.Supervision.state(t); state != reviewAccepted && state != reviewCancelled {
				todo = t.ID
			}
		}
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
	now := time.Now()
	until := ix.ExpiresAt
	// A supervising conversation's own permission has no to-do its reviewer could escalate it to: like a standalone
	// Agent's, it becomes answerable in the app once its reviewer has let the hold pass, never parked until it
	// expires (#18719).
	ownPermission := cfg.supervisorConversation(ix.SessionID) && src == cardAgentPermission && ix.Kind == proto.IxPermission
	if ownPermission || src == cardConfirmOutbound ||
		standalone && src == cardAgentPermission && !cfg.supervisorConversation(ix.SessionID) && !unattended {
		remaining := ix.ExpiresAt.Sub(now)
		if remaining <= 2*superviseTick {
			p.ix.Delegating = false
			shown := p.ix
			s.fleet.mu.Unlock()
			s.show(shown)
			return true
		}
		until = now.Add(min(askHoldFor, remaining/2))
	}
	p.route = &askRoute{
		todo:            todo,
		machine:         home,
		ladder:          []string{to},
		routedAt:        now,
		since:           now,
		held:            now,
		standaloneUntil: until,
	}
	p.ix.Delegating = true
	shown := p.ix
	s.fleet.mu.Unlock()
	s.show(shown)

	data := prompts.RoutedCard{Language: string(s.lang(ctx))}
	if src == cardConfirmOutbound {
		data.Target = s.outboundCardTarget(ctx, ix, cfg.Main)
	}
	msg := routedCardRelay(ix, src, now, data)
	if _, err := s.queueRelayDurable(to, msg); err == nil {
		s.drainAfter(home, to, 0)
		s.publish(ctx)
	} else {
		s.workEvent(ix.MachineID, ix.SessionID, "ask_internal_delivery_failed", map[string]any{"id": ix.ID, "to": to, "reason": "queue_not_durable"})
		_ = s.resolveRemembered(ix.ID, proto.Resolution{Dismiss: true, Reason: "internal_queue_unavailable"}, false)
	}
	s.workEvent(ix.MachineID, ix.SessionID, "ask_routed_nonowner", map[string]any{
		"to":     to,
		"source": src,
		"kind":   ix.Kind,
		"id":     ix.ID,
	})
	return true
}

// showInteractiveOwnerPermission puts an owner-present interactive Assistant conversation's ordinary
// tool permission on the apps with Allow/Deny immediately (and announces it to channels such as direct
// bot chat), without delegating it to a reviewer and without pushing the owner's phone as category 0
// (#20947). Genuine six-class permissions never enter handNonOwnerCard and keep their classified push.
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
	msg := relayMsg{
		From:       src,
		FromTitle:  cmp.Or(ix.SessionTitle, ix.ToolName, src),
		Tool:       src,
		At:         now.UTC(),
		Internal:   true,
		Card:       ix.ID,
		CardRouted: data.Supervisory,
	}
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
	return msg.Card != "" && (msg.Tool == cardAgentPermission || msg.Tool == cardAgentQuestion || msg.Tool == cardExtensionApproval || msg.Tool == cardToolPermission || msg.Tool == cardAskUser || msg.Tool == cardConfirmOutbound)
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

// pendingCardWakeAt checks the original occurrence and the current reviewer
// while holding fleet.mu. Moving a card to another rung invalidates old wakes.
func (msg relayMsg) pendingCardWakeAt(p *pending, to string, now time.Time) bool {
	if p == nil || p.claimed || p.told || p.route == nil || p.route.at() != to || !now.Before(p.ix.ExpiresAt) {
		return false
	}
	if msg.CardRouted {
		return p.route.held.Equal(msg.At)
	}
	return p.route.routedAt.Equal(msg.At) && now.Before(p.route.standaloneUntil)
}
