package assistant

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/undelivered"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The kept owner messages' side of the root package (internal/assistant/undelivered): the component on first use, the
// lock its book shares with the supervisor's settle book, its Host, and the names decision_supervisor_reply.go
// (#19908's lane) still reads the book by.

// undeliveredSide is the Service's field for the owner's messages that could not go in: the component, and the lock
// its book is kept under. The lock is the root's because the supervisor's settle book (decision_supervisor_reply.go)
// holds it over its look at a kept message, so a choice waiting on the message is claimed in the same step as the
// message's drop.
type undeliveredSide struct {
	mu        sync.Mutex
	component atomic.Pointer[undelivered.Component]
}

// keptMessages is the Service's kept owner messages (internal/assistant/undelivered). A Service gets them at their
// first use, a Service a test builds as a literal too.
func (s *Service) keptMessages() *undelivered.Component {
	if c := s.undelivered.component.Load(); c != nil {
		return c
	}
	s.undelivered.component.CompareAndSwap(nil, undelivered.New(undeliveredHost{s, s, s}, &s.undelivered.mu))
	return s.undelivered.component.Load()
}

// What decision_supervisor_reply.go reads of the kept messages, under their names from before the move. It holds
// s.undelivered.mu around the reads.
type keptMessage = undelivered.KeptMessage

const undeliveredGiveUp = undelivered.GiveUp

func (s *Service) undeliveredLocked(ctx context.Context) bool {
	return s.keptMessages().LoadLocked(ctx)
}

func (s *Service) keptLocked(sid, mid string) *keptMessage {
	return s.keptMessages().KeptLocked(sid, mid)
}

// undeliveredHost is the kept messages' Host: the Service it forwards to, held in a field (platform_host.go says why).
type undeliveredHost struct {
	platform.Base
	platform.Routes
	s *Service
}

var _ undelivered.Host = undeliveredHost{}

func (h undeliveredHost) AppLang(ctx context.Context, lang string) i18n.Lang {
	return h.s.appLang(ctx, lang)
}

// ClaimSupervisorSettleLocked claims the choice (claimKeptSupervisorSettleLocked) and hands back its settlement
// (settleKeptSupervisorChoice), which does nothing when no choice was claimed.
func (h undeliveredHost) ClaimSupervisorSettleLocked(k keptMessage) func(context.Context) {
	p, ok := h.s.claimKeptSupervisorSettleLocked(k)
	return func(ctx context.Context) { h.s.settleKeptSupervisorChoice(ctx, k, p, ok) }
}

func (h undeliveredHost) Computers() Devices { return h.s.devs }

func (h undeliveredHost) ConversationAvailable(ctx context.Context, machine string, id string) error {
	return h.s.conversationAvailable(ctx, machine, id)
}

func (h undeliveredHost) DrainQueued(machine string, id string) {
	if h.s.queuedFor(id) > 0 {
		go h.s.drainConversations(machine, []string{id})
	}
}

func (h undeliveredHost) ForgetOwnerRelayLater(ctx context.Context, sid string, clientMsgID string) {
	h.s.forgetOwnerRelayLater(ctx, sid, clientMsgID)
}

func (h undeliveredHost) Hub() Hub { return h.s.hub }

func (h undeliveredHost) LogicalOwnerAction(w http.ResponseWriter, r *http.Request, sid string, mid string, retry bool) bool {
	return h.s.logicalHistory().LogicalOwnerAction(w, r, sid, mid, retry)
}

func (h undeliveredHost) LogicalSwitchUnderWay(ctx context.Context, machine string, id string) bool {
	return h.s.logicalSwitchUnderWay(ctx, machine, id)
}

func (h undeliveredHost) MarkSupervisorSettleKept(r SessionRef, clientMsgID string, keepBy time.Time) {
	h.s.markSupervisorSettleKept(r, clientMsgID, keepBy)
}

func (h undeliveredHost) MessageParams(ctx context.Context, p SendParams, owner bool) (map[string]any, error) {
	return h.s.messageParams(ctx, p, owner)
}

func (h undeliveredHost) ReapSupervisorSettles(now time.Time) { h.s.reapSupervisorSettles(now) }

func (h undeliveredHost) RelayLaterOwnerOutcome(ctx context.Context, sid string, clientMsgID string, delivered bool) {
	h.s.relayLaterOwnerOutcome(ctx, sid, clientMsgID, delivered)
}

func (h undeliveredHost) VoidHumanSend(session string, id string) {
	h.s.humanSent.voidSend(session, id)
}

func (h undeliveredHost) WithOwnerRelayLater(ctx context.Context, machine string, sid string, clientMsgID string, p map[string]any, allowNewCarry bool) (func(bool), error) {
	return h.s.withOwnerRelayLater(ctx, machine, sid, clientMsgID, p, allowNewCarry)
}
