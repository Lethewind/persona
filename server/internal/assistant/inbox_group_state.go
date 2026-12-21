package assistant

import (
	"cmp"
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext/history"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/supervisepure"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// applyGroupStates takes the source's state reports out of its batches. A report names an existing grouped event and
// carries only what the owner did in the source; all item content and rules in it are ignored. Normal batches are
// returned untouched for relateBatches.
//
// Reports repeat until the event takes new messages. A reply is therefore recorded once per Last position (RepliedOf,
// which outlives the chain's cap), and a read only while Read is false; group.append clears Read when new messages
// arrive. A read caused by Persona's own reply, or following a reply already recorded at that position, only sets Read.
// With the AI twin off, these changes are still recorded. With the twin off, an existing conversation gets no note or
// wake and is not moved to Looking.
func (s *Service) applyGroupStates(ctx context.Context, src assistantwire.InboxSource, things []connector.InboxThing) ([]connector.InboxThing, []*InboxItem) {
	rest, states := inboxreconcile.PartitionGroupStates(things, func(t connector.InboxThing) bool {
		return t.Group != nil && t.Group.Batch == "" && len(t.Group.New) == 0
	})
	if len(states) == 0 {
		return rest, nil
	}

	agentCfg := s.inboxConfig(ctx).Agent
	twinEnabled := agentCfg.Enabled
	loc := s.location(ctx)
	now := time.Now()
	b := &s.inbox
	b.mu.Lock()
	defer b.mu.Unlock()
	defer b.settleRound()
	var changed []*InboxItem
	fresh := map[*InboxItem]bool{}
	for _, t := range states {
		it := b.items[t.ID]
		if it == nil || !it.open() || it.Group == nil || it.Group.Connector != src.ID ||
			!sameConversation(it.Group.Thread, t.Thread) || !it.holdsLast(t.Last) {
			continue
		}
		replied := t.Done == connector.DoneReplied
		if !replied && !t.Read {
			continue
		}
		hasConversation := it.Agent != nil && it.Agent.SessionID != ""
		reuseSlot := inboxConversationRunning(it)
		own := ownSend(it, t.Last)
		if replied && own {
			continue // A confirmed reply Persona sent keeps the event waiting for the other side.
		}

		if replied {
			if groupStateHasSelfReply(it, it.Last) {
				continue
			}
			b.noteOwnerChatActive(it, t.At, now)
			b.roundWrite(it)
			b.noteSelfReplied(it, now)
			entry := &it.Chain[len(it.Chain)-1]
			entry.Via, entry.Link.Type, entry.Link.Position = it.Source, LinkSource, t.Last
			it.RepliedOf = it.Last
			action := inboxreconcile.DecideGroupRepliedAction(it.Suggestion != nil, replaceableReplyDraft(it, it.Suggestion),
				it.Suggestion != nil && it.Suggestion.Kind == SuggestConclusion && !it.Suggestion.Handback,
				legacySuggestion(it) != nil, it.Handling != nil && it.Handling.State == HandlingAgent)
			if action.ClearSuggestion() {
				if it.Suggestion != nil && it.Suggestion.OnDemand {
					rememberRejectedReplyDraft(it, it.Suggestion.Text)
				}
				it.Suggestion = nil
				clearDraft(it)
			} else if action.DisarmAutoStart() && it.Suggestion != nil && it.Suggestion.Kind == SuggestAgent && it.Suggestion.AutoStartAt != nil {
				it.Suggestion.AutoStartAt, it.Suggestion.AutoStartPaused = nil, ""
			}
			resetInboxFollowChecks(it)
			if hasConversation {
				if action.SynthesizeFollow() {
					follow := defaultInboxFollow(now)
					if it.Follow != nil {
						follow.Who, follow.Next = it.Follow.Who, it.Follow.Next
					}
					it.Follow = follow
				}
				if action.KeepAgent() {
					b.setHandling(it, HandlingAgent, "", now)
				} else if action.SetWaiting() {
					b.setHandling(it, HandlingWaiting, "", now)
				}
				if twinEnabled {
					b.queueInboxWake(it, inboxNote{Name: prompts.NoteSelfReplied, Text: inboxreconcile.GroupStateReplyStamp(t.At, now, loc)}, reuseSlot, now)
					fresh[it] = it.Agent.DeferredAt != nil
				}
			} else if action.ClearSuggestion() {
				it.done(now, connector.DoneReplied)
				b.closeHandling(it, "self_replied", now)
			}
		} else {
			if it.Read {
				continue
			}
			b.roundWrite(it)
			it.Read = true
			hasPendingWake := it.Agent != nil && (it.Agent.Wake || it.Agent.DeferredAt != nil || it.Agent.State == AgentQueued)
			legacyRunning := it.Handling == nil && it.Agent != nil && it.Agent.State == AgentRunning
			switch inboxreconcile.DecideGroupReadAction(own || groupStateHasSelfReply(it, it.Last), currentSuggestion(it) != nil,
				it.handlingActive() || reuseSlot || legacyRunning, hasConversation, twinEnabled, it.Follow != nil, hasPendingWake, it.Tier) {
			case inboxreconcile.GroupReadWake():
				b.queueInboxWake(it, inboxNote{Name: prompts.NoteSelfRead}, reuseSlot, now)
				fresh[it] = it.Agent.DeferredAt != nil
			case inboxreconcile.GroupReadFile():
				b.file(it, now, connector.DoneRead)
				b.closeHandling(it, "read", now)
			}
		}
		if !containsItem(changed, it) {
			changed = append(changed, it)
		}
	}
	b.admitFreshInboxWakes(agentCfg, now, fresh)
	return rest, changed
}

// groupStateHasSelfReply reports whether last already has the reply's idempotency marker.
func groupStateHasSelfReply(it *InboxItem, last string) bool {
	return inboxreconcile.GroupStateHasSelfReply(it.SettledOf, it.RepliedOf, last, it.Chain, positionAfter,
		func(e InboxChainEntry) bool {
			return e.Kind == ChainSelfReplied && e.Link != nil && e.Link.Position == last
		})
}

func inboxItemTargetKey(it *InboxItem) approvaldurable.TargetKey {
	if it == nil {
		return approvaldurable.TargetKey{}
	}
	var lf, ltk, lr, ct string
	var la int
	var lg, lt bool
	var tags []connector.Tag
	if it.Lark != nil {
		lf, la, lg, lt, ltk, lr = it.Lark.FeedID, it.Lark.AccountID, it.Lark.IsGroup, it.Lark.IsTopic, it.Lark.ThreadKind, it.Lark.ReplyTo
	}
	if it.Connector != nil {
		ct, tags = it.Connector.Thread, it.Connector.Tags
	}
	acct, kind, conn, target, thread, ok := inboxreconcile.ExtractInboxTargetScope(
		it.Mail != nil || it.Doc != nil || it.Moment != nil, it.Source, it.Kind,
		it.Lark != nil, lf, la, lg, lt, ltk, lr, it.Connector != nil, ct, tags, migratedConnectorID, messageTarget, larkChatFeed,
	)
	if !ok {
		return approvaldurable.TargetKey{}
	}
	return approvaldurable.NewTargetKey(acct, kind, conn, target, thread)
}

func inboxItemMessageIDs(it *InboxItem) []string {
	var lr string
	if it.Lark != nil {
		lr = it.Lark.ReplyTo
	}
	return inboxreconcile.ExtractInboxMessageIDs(it.Last, it.LastAlias, lr, it.Meta)
}

func inboxItemWaitingOnOwner(it *InboxItem) bool {
	return it != nil && it.open() && (it.Handling == nil || it.Handling.State == HandlingDone || it.Handling.State == HandlingFailed)
}

func (b *inboxBook) countOpenItemsMatchingPeersLocked(srcConn, srcAcct string, peers []approvaldurable.TargetKey) int {
	n := 0
	for _, it := range b.items {
		if it != nil && it.open() {
			if tk := inboxItemTargetKey(it).ChatOnly(); tk.Valid() && approvaldurable.MatchTargetKeyAgainstPeers(tk, srcConn, srcAcct, peers) {
				n++
			}
		}
	}
	return n
}

func (b *inboxBook) applySendFactSettlementLocked(it *InboxItem, dec supervisepure.SendSettlementDecision, now time.Time) {
	if !dec.ClearDraft() {
		return
	}
	if it.Suggestion != nil && it.Suggestion.OnDemand {
		rememberRejectedReplyDraft(it, it.Suggestion.Text)
	}
	it.Suggestion = nil
	clearDraft(it)
	resetInboxFollowChecks(it)
	if dec.AdvanceState() && it.Agent != nil && it.Agent.SessionID != "" {
		if dec.SynthesizeFollow() {
			follow := defaultInboxFollow(now)
			if it.Follow != nil {
				follow.Who, follow.Next = it.Follow.Who, it.Follow.Next
			}
			it.Follow = follow
		}
		b.setHandling(it, HandlingWaiting, "", now)
	}
}

const coordWakeFrom = "coord-send-wake-"

func (s *Service) snapshotPendingMessageSendCards() []approvaldurable.PendingCardMeta {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	if len(s.fleet.interactions) == 0 {
		return nil
	}
	cards := make([]approvaldurable.PendingCardMeta, 0, len(s.fleet.interactions))
	for _, p := range s.fleet.interactions {
		if p == nil || p.ix.ToolName != "message_send" || p.prepared == nil || p.prepared.Terminal || p.claimed {
			continue
		}
		if meta, ok := approvaldurable.PendingMessageSendMeta(p.ix, cmp.Or(p.prepared.Durable, p.prepared.Op.Durable), p.prepared.Waiting || p.prepared.Clarified); ok {
			cards = append(cards, meta)
		}
	}
	return cards
}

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
	noteLine := inboxreconcile.FormatInboxSendFactNote(ev.At(), ev.Identity(), ev.OriginKind(), loc)
	b := &s.inbox
	var writes []*inboxWrite
	b.mu.Lock()
	var matched []*InboxItem
	for _, it := range b.items {
		if it != nil && it.open() {
			if tk := inboxItemTargetKey(it).ChatOnly(); tk.Valid() && approvaldurable.MatchTargetKeyAgainstPeers(tk, ev.Connector(), ev.AccountScope(), peers) {
				matched = append(matched, it)
			}
		}
	}
	uniqueDM := ev.TargetKind() == connectorwire.TargetKindUserP2P && len(matched) == 1
	fv := supervisepure.NewSendFactView(ev.Delivered(), ev.Identity(), true, ev.TargetKind(), ev.SettledSeq(), ev.At(), ev.ReplyTo(), ev.InboxItemID(), ev.SuggestionVersion(), false)
	for _, it := range matched {
		g := currentSuggestion(it)
		if g == nil || (ownSend(it, "") && ev.InboxItemID() == it.ID) {
			continue
		}
		a := suggestionAttempt(it, g.Version)
		userEdited := g.ReplyInstruction != "" || it.ReplyInstruction != nil || (a != nil && a.Text != "" && a.Text != g.Text)
		dec := inboxreconcile.EvaluateSendFactSettlement(fv, it.ID, it.open(), inboxItemTargetKey(it).Kind(), true, g.Kind, g.Version, replaceableReplyDraft(it, g), userEdited, g.DraftSeq, g.DraftSeqKnown, g.At, it.Handling != nil && it.Handling.State == HandlingAgent, inboxItemWaitingOnOwner(it), it.UpdatedAt, it.ArrivedAt, it.Last, uniqueDM, inboxItemMessageIDs(it))
		if dec.ClearDraft() {
			w := beginWrite(it)
			b.applySendFactSettlementLocked(it, dec, now)
			b.settle(w)
			writes = append(writes, w)
		} else if dec.Annotate() && it.Suggestion != nil {
			if updated, changed := inboxreconcile.PrependSendFactNote(it.Suggestion.Note, noteLine, 600); changed {
				w := beginWrite(it)
				it.Suggestion.Note = updated
				b.settle(w)
				writes = append(writes, w)
			}
		}
	}
	b.mu.Unlock()
	if len(writes) > 0 {
		s.saveWrites(ctx, writes, "send fact settlement")
	}
	cards := s.snapshotPendingMessageSendCards()
	if len(cards) == 0 {
		return
	}
	refreshed := make(map[string]proto.Interaction, len(cards))
	evMachine, evSession := ev.LogicalConversation()
	actions := s.approvalDurable().ApplySendFactToPendingCards(ev, peers, s.logicalConversationKey(evMachine, evSession), cards, s.lang(ctx), loc, now, s.logicalConversationKey, history.FormatLiveSendCardNotice,
		func(id string, createdAt time.Time, applyNotice func()) bool {
			s.fleet.mu.Lock()
			defer s.fleet.mu.Unlock()
			p := s.fleet.interactions[id]
			if p == nil || p.claimed || p.prepared == nil || p.prepared.Terminal || !p.ix.CreatedAt.Equal(createdAt) {
				return false
			}
			applyNotice()
			refreshed[id] = p.displayInteraction()
			return true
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
