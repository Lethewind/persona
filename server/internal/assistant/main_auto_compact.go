package assistant

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/autocompact"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/maincompact"
	"github.com/nwverse/persona/server/internal/assistant/matter/truth"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Automatic idle compaction for the main conversation and the direction leads (#14686): the policy, the
// transcript-load evaluation and the per-session book live in internal/assistant/maincompact, and
// internal/assistant/autocompact runs it. This file reads the settings for it (the policy, each conversation's role,
// the conversations to track on a machine), answers its Host, and holds what other files call.

// autoCompact is automatic compaction over the Service's book. The component holds no state of its own, so it is made
// at each call.
func (s *Service) autoCompact() *autocompact.Component {
	return autocompact.New(&autoCompactHost{s}, &s.mainAutoCompact)
}

// autoCompactHost is autocompact's Host, the Service in a field.
type autoCompactHost struct{ s *Service }

var _ autocompact.Host = (*autoCompactHost)(nil)

func (h *autoCompactHost) Call(ctx context.Context, device, method string, params, out any) error {
	return h.s.call(ctx, device, method, params, out)
}
func (h *autoCompactHost) Logf(format string, args ...any) { h.s.logf(format, args...) }

// Settings reads the settings once: the policy, and compactRole on them for a conversation.
func (h *autoCompactHost) Settings(ctx context.Context) autocompact.View {
	cfg := h.s.settings(ctx)
	return autocompact.NewView(mainAutoCompactPolicyOf(cfg), func(machine, sid string) string {
		return h.s.compactRole(ctx, cfg, machine, sid)
	})
}

func (h *autoCompactHost) ReadSession(ctx context.Context, machine, sid string) (proto.Session, bool) {
	return h.s.readMainSession(ctx, machine, sid)
}
func (h *autoCompactHost) BackgroundRunning(sess proto.Session) bool { return backgroundRunning(sess) }
func (h *autoCompactHost) HasNonPreemptibleQueuedRelay(id string) bool {
	return h.s.hasNonPreemptibleQueuedRelay(id)
}
func (h *autoCompactHost) QueuedFor(id string) int { return h.s.queuedFor(id) }
func (h *autoCompactHost) MeetingTurnNow(machine, session string) bool {
	return h.s.meetingTurnNow(machine, session)
}
func (h *autoCompactHost) PendingQuestions() []proto.Interaction    { return h.s.pendingQuestions() }
func (h *autoCompactHost) FleetOn() bool                            { return h.s.fleetOn() }
func (h *autoCompactHost) PendingInteractions() []proto.Interaction { return h.s.pendingInteractions() }
func (h *autoCompactHost) SettleDelay(ctx context.Context) time.Duration {
	return h.s.settleDelay(ctx)
}
func (h *autoCompactHost) SchedulePendingSupervision() { h.s.schedulePendingSupervision() }

// The names service.go, start.go and the root's tests call (the component's NoteInput, NoteTurnEnded, Schedule and
// TurnSettled).

func (s *Service) noteMainAutoCompactInput(machine, sid string) {
	s.autoCompact().NoteInput(machine, sid)
}
func (s *Service) noteMainAutoCompactTurnEnded(ctx context.Context, machine, sid string) {
	s.autoCompact().NoteTurnEnded(ctx, machine, sid)
}
func (s *Service) scheduleMainAutoCompact(ctx context.Context, settled func(context.Context, string, string), machine, sid string) {
	s.autoCompact().Schedule(ctx, settled, machine, sid)
}
func (s *Service) mainAutoCompactTurnSettled(ctx context.Context, machine, sid string) {
	s.autoCompact().TurnSettled(ctx, machine, sid)
}

func mainAutoCompactPolicyOf(cfg Settings) maincompact.Policy {
	return maincompact.NewPolicy(idleAutoCompactOf(cfg), mainAutoCompactTurnEndOf(cfg), mainAutoCompactTokensOf(cfg), mainCompactWindowOf(cfg))
}

// isMainSession reports whether (machine, sid) is the currently configured main conversation.
func isMainSession(cfg Settings, machine, sid string) bool {
	return sid != "" && cfg.Main == sid && machine != "" && cfg.mainRouteMachine() == machine
}

// Only registered public space conversations on their own machine share the policy.
func (s *Service) compactSpaces(ctx context.Context, machine, sid string) []string {
	rows, ok := s.spaceCatalog(ctx)
	if !ok {
		return nil
	}
	return autocompact.Spaces(rows, sid, func(m string) bool { return s.sameMachine(machine, m) }, func(slug string) bool {
		e, ok := s.spaceTrack(ctx, slug)
		return ok && !e.Config.SpacePrivacy
	}, func(slug string) bool {
		return s.trackPolicy(ctx, slug).DenyMainRead
	})
}

func (s *Service) compactRole(ctx context.Context, cfg Settings, machine, sid string) string {
	if sid == "" || machine == "" {
		return ""
	}
	if isMainSession(cfg, machine, sid) {
		return "main"
	}
	leader := slices.Contains(cfg.Leaders, sid)
	if leader && s.directionMachine(ctx, cfg, sid) == machine {
		return "leader"
	}
	if sid != cfg.Main && !leader && len(s.compactSpaces(ctx, machine, sid)) != 0 {
		return "space"
	}
	return ""
}

func (s *Service) mainAutoCompactSessions(ctx context.Context, machine string, list []proto.Session) {
	cfg := s.settings(ctx)
	if machine == "" {
		return
	}
	leaders := cfg.Leaders
	sids := slices.DeleteFunc(s.compactSpaces(ctx, machine, ""), func(id string) bool { return id == cfg.Main || slices.Contains(leaders, id) })
	if isMainSession(cfg, machine, cfg.Main) {
		sids = append(sids, cfg.Main)
	}
	for _, id := range leaders {
		if id != "" && id != cfg.Main && s.directionMachine(ctx, cfg, id) == machine {
			sids = append(sids, id)
		}
	}
	s.autoCompact().ObserveSessions(ctx, machine, sids, list)
}

func (s *Service) mainAutoCompactInFlight(machine, sid string) bool {
	return s.mainAutoCompact.InFlight(maincompact.NewRef(machine, sid))
}

func isMainAutoCompactPreemptibleRelay(msg relayMsg, queued bool) bool {
	meta := maincompact.NewRelayMeta(
		msg.Owner, msg.Withdrawn, msg.Interject, msg.Continuation,
		!msg.TriedAt.IsZero(), !msg.DoubtedAt.IsZero(),
		msg.standalonePermission(), msg.watchesCardWake(), msg.source() != nil, msg.Tool,
	)
	return maincompact.PreemptibleRelay(meta, queued, superviseTool, noticeTool, askAnswerTool)
}

// maybeCompactMainBeforeRelay checks whether an unattended wake to the main conversation should wait behind
// automatic compaction when assistant.main_auto_compact_turn_end is enabled. It returns the fallback retry delay,
// whether the caller should hold delivery while compaction runs, and whether compaction is tracked in-flight on
// the manager (so a fast completion racing queue unlock can trigger an immediate re-drain).
func (s *Service) maybeCompactMainBeforeRelay(ctx context.Context, machine, sid string, msg relayMsg, queued bool) (time.Duration, bool, bool) {
	if machine == "" || sid == "" || !isMainAutoCompactPreemptibleRelay(msg, queued) {
		return 0, false, false
	}
	return s.autoCompact().BeforeRelay(ctx, machine, sid)
}

func (s *Service) readMainSession(ctx context.Context, machine, sid string) (proto.Session, bool) {
	if sess, ok := s.decoratedSession(machine, sid); ok {
		return sess, true
	}
	return s.session(ctx, machine, sid)
}

func validMainAutoCompactTokens(n int) bool { return maincompact.ValidTokens(n) }

func mainAutoCompactTokensOf(v Settings) int { return maincompact.TokensOf(v.MainAutoCompactTokens) }

func (s *Service) mainAutoCompactTokens(ctx context.Context) int {
	return mainAutoCompactTokensOf(s.settings(ctx))
}

func mainAutoCompactTurnEndOf(v Settings) bool {
	return v.MainAutoCompactTurnEnd != nil && *v.MainAutoCompactTurnEnd
}

func (s *Service) mainAutoCompactTurnEnd(ctx context.Context) bool {
	return mainAutoCompactTurnEndOf(s.settings(ctx))
}

func (h *autoCompactHost) AuditWaits(ctx context.Context, machine, sid, summary string) {
	s := h.s
	cfg := s.settings(ctx)
	role := s.compactRole(ctx, cfg, machine, sid)
	if !autoSupervisionOf(cfg) || (role != "main" && role != "leader") || s.ensureTodosLoaded(ctx) != nil {
		return
	}
	todos, hidden := s.recoveryTodos(ctx, sid, cfg.Main == sid, Todo{}, false)
	if hidden == nil {
		return
	}
	waits := truth.Read(ctx, waitHost{s, todos, machine, sid, nil, hidden, nil})
	autocompact.Correct(ctx, s.store(), waits, machine, sid, summary, string(s.lang(ctx)), func(key, text string) error {
		_, err := s.queueRelayDurable(sid, relayMsg{OnceID: key, From: "compact_audit", FromTitle: "Persona", Tool: "compact_audit", Text: text, At: time.Now().UTC()})
		return err
	})
}

func (h *autoCompactHost) AuditConversation(ctx context.Context, machine, sid string) (*db.LogicalConversation, error) {
	st, ok := h.s.store().(logicalhistory.LogicalConversationStore)
	if !ok {
		return nil, db.ErrConversationDeleted
	}
	return h.s.physicalLogicalConversation(ctx, st, machine, sid)
}
func (h *autoCompactHost) AuditRead(ctx context.Context, machine, method string, params, out any) error {
	return h.s.physicalHistoryCall(withLiveHistoryRead(ctx), machine, method, params, out)
}
