package assistant

import (
	"cmp"
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext/history"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/proto"
)

// applyGroupStates applies the source's state reports. Normal batches are returned untouched for relateBatches.
func (s *Service) applyGroupStates(ctx context.Context, src assistantwire.InboxSource, things []connector.InboxThing) ([]connector.InboxThing, []ledger.Ref) {
	rest, reports := source.Reports(things)
	if len(reports) == 0 {
		return rest, nil
	}
	return rest, s.inbox.sources.Reported(src.ID, reports, s.inboxConfig(ctx).Agent, s.location(ctx))
}

const coordWakeFrom = "coord-send-wake-"

func (s *Service) logicalConversationKey(machine, session string) string {
	if session == "" {
		return ""
	}
	if _, index, err := s.logicalHistory().LogicalIndex(); err == nil && index != nil {
		if c, lErr := s.physicalLogicalIndex(index, machine, session); lErr == nil && c != nil {
			return c.MachineID + "/" + c.SessionID
		}
	}
	return cmp.Or(s.canonical(machine), machine) + "/" + session
}

func (s *Service) sendSilentOriginWake(ctx context.Context, machine, session, cardID, notice string, private bool) {
	msg := relayMsg{From: coordWakeFrom + cardID, FromTitle: "Outbound update", Tool: noticeTool, Text: cardpolicy.OriginSendWakeText(cardID, notice), At: time.Now().UTC(), Private: private}
	if c, ok := s.session(ctx, machine, session); !ok || (c.Status != proto.StatusWorking && !c.Starting) {
		if err := s.tryDirectRelay(ctx, machine, session, &msg); err == nil || refusedForGood(err) {
			return
		}
	}
	s.queueRelay(session, msg)
}

func (s *Service) handleSettledSendFact(ev approvaldurable.SendFactEvent) {
	if !ev.Delivered() {
		return
	}
	ctx, cancel := context.WithTimeout(s.runCtx(), 5*time.Second)
	defer cancel()
	peers := s.approvalDurable().ExpandPeersForSendFact(ctx, ev)
	if len(peers) == 0 {
		return
	}
	now, loc := time.Now().UTC(), s.location(ctx)
	s.inbox.SettleSentMessage(ctx, record.NewSentMessage(ev, peers, inboxreconcile.FormatInboxSendFactNote(ev.At(), ev.Identity(), ev.OriginKind(), loc), s.inbox.TargetKey), now)
	cards := approvaldurable.PendingSends(&s.fleet.cards)
	if len(cards) == 0 {
		return
	}
	refreshed := make(map[string]proto.Interaction, len(cards))
	evMachine, evSession := ev.LogicalConversation()
	actions := s.approvalDurable().ApplySendFactToPendingCards(ev, peers, s.logicalConversationKey(evMachine, evSession), cards, s.lang(ctx), loc, now, s.logicalConversationKey, history.FormatLiveSendCardNotice,
		func(id string, createdAt time.Time, applyNotice func()) bool {
			ix, ok := s.fleet.cards.NoteOnApproval(id, createdAt, applyNotice)
			if ok {
				refreshed[id] = ix
			}
			return ok
		})
	for _, act := range actions {
		if ix, ok := refreshed[act.InteractionID()]; ok {
			s.show(ix)
		}
		if act.ShouldWake() {
			s.sendSilentOriginWake(ctx, act.MachineID(), act.SessionID(), act.InteractionID(), act.Notice(), act.Private())
		}
	}
}
