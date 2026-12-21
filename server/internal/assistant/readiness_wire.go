package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/readiness"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The readiness's side of the root package (internal/assistant/readiness): the component on first use, its Host, the
// main conversation as its machine lists it, which reads the fleet's machines, inventory and upstream marks, and the
// root's names for what profile.go's warm-up and spawned.go call.

// readiness is the main conversation's readiness (internal/assistant/readiness). A Service gets it at its first use,
// a Service a test builds as a literal too.
func (s *Service) readiness() *readiness.Component {
	if c := s.readinessComponent.Load(); c != nil {
		return c
	}
	s.readinessComponent.CompareAndSwap(nil, readiness.New(readinessHost{s, s, s}))
	return s.readinessComponent.Load()
}

// readinessWaitWarm is how long the warm-up waits for the node's self-check (profile.go).
var readinessWaitWarm = readiness.WaitWarm

// readinessQuick is the readiness without a probe within about within, or the last one kept (profile.go's warm-up).
func (s *Service) readinessQuick(ctx context.Context, within time.Duration) *readiness.Readiness {
	return s.readiness().Quick(ctx, within)
}

// rememberMainReadinessSuccess keeps a completed main-chat turn as the model step's evidence (spawned.go).
func (s *Service) rememberMainReadinessSuccess(ctx context.Context, machine string, sess proto.Session) {
	s.readiness().RememberMainSuccess(ctx, machine, sess)
}

// readinessMain is the main conversation as its machine lists it (decorated: its turn error read off its last words).
func (s *Service) readinessMain(ctx context.Context, machine, main string) (proto.Session, bool) {
	if main == "" {
		return proto.Session{}, false
	}
	var list []proto.Session
	if s.fleetOn() {
		if m, ok := s.fleetMachine(machine); ok {
			if sess, found := s.nodeSession(m.ID, main); found && m.isAssistant(sess) {
				// Readiness needs one headless conversation, not a decorated
				// and serialized copy of every coding session on the machine.
				list = s.decorateInventory(m.ID, []proto.Session{sess}, false)
			}
		}
	}
	if list == nil {
		list, _ = s.sessions(ctx, machine)
	}
	for _, sess := range list {
		if sess.SessionID == main {
			if text, kind := turnError(sess); text != "" && sess.TurnError == "" {
				sess.TurnError, sess.TurnErrorKind = text, kind
			}
			sess.TurnErrorCode = sessionTurnErrorCode(sess)
			putUpstreamTurn(&sess, s.upstreamMarks(machine))
			return sess, true
		}
	}
	return proto.Session{}, false
}

// readinessHost is the readiness's Host: the Service it forwards to, held in a field (platform_host.go says why).
type readinessHost struct {
	platform.Base
	platform.Routes
	s *Service
}

var _ readiness.Host = readinessHost{}

func (h readinessHost) HistoryTimeout() time.Duration { return historyTimeout }

func (h readinessHost) LatestTurnError(sess proto.Session) (text, kind string) {
	return latestTurnError(sess)
}

func (h readinessHost) MainChat(ctx context.Context) (machine, conversation string, replaced bool) {
	v := h.s.settings(ctx)
	return v.MachineID, v.Main, len(v.Former) > 0
}

func (h readinessHost) MainLauncherNow(ctx context.Context) string { return h.s.mainLauncherNow(ctx) }

func (h readinessHost) MainSession(ctx context.Context, machine, conversation string) (proto.Session, bool) {
	return h.s.readinessMain(ctx, machine, conversation)
}

func (h readinessHost) Models() *models.Component { return h.s.models() }

func (h readinessHost) NodeAnnounced(machine, capability string) bool {
	nodes, ok := h.s.logicalHistory().PhysicalDevices().(nodeAnnouncer)
	return ok && nodes.NodeAnnounced(machine, capability)
}

func (h readinessHost) PendingAssistantMachine(ctx context.Context) (Device, bool) {
	return h.s.pendingAssistantMachine(ctx)
}

func (h readinessHost) SendModel(ctx context.Context, machine, sid string, p map[string]any, lang i18n.Lang) error {
	return h.s.sendModel(ctx, machine, sid, p, lang)
}

func (h readinessHost) SessionTurnErrorCode(sess proto.Session) string {
	return sessionTurnErrorCode(sess)
}

func (h readinessHost) TurnErrorCode(text string) string { return turnErrorCode(text) }
