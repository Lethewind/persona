package a2ahop

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inturn"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// inTurnNote is one in-turn entry: a child report, a held card, or a conversation relay (conv); each carries its
// delivery text, and the conv kind claims its durable relay queue entry by id when shown. The defined type is
// unexported but its fields are exported so the root package (which owns the shared book via the Note alias) can
// construct and inspect entries from its remaining card/owner-notice adapters.
type inTurnNote struct {
	Task    string
	Card    string
	Seq     int
	At      time.Time
	Text    string
	Relayed bool // a chain card whose relay is queued too (relayChainCard)
	Conv    *relayMsg
}

// a2aHoldInTurn keeps event i of task t, a child's report to assistant conversation to that cannot be delivered now,
// for that conversation's next tool call. A request (a message) is not a report and is never kept.
func (s *Engine) A2AHoldInTurn(ctx context.Context, t *a2aTask, i int, to, from a2aRef, sess proto.Session) {
	e := t.Events[i]
	if e.Kind == "message" || !sess.Assistant || e.Delivery != a2aQueued || to.Session == "" {
		return
	}
	body, err := s.BudgetA2AReceipt(ctx, t, &e, to, from)
	if err != nil {
		return
	}
	event := e
	event.Text = body
	s.a2aInTurn.Hold(to.Session, DeliveryID(t.ID, e.Seq), time.Now(), inTurnNote{Task: t.ID, Seq: e.Seq,
		Text: Prompt(t, &event, from, string(s.lang(ctx)), "")})
	s.SignalInTurn(ctx, to.Machine, to.Session)
}

// Ordinary messages stay in the durable queue. Verified quotes also
// need a book entry to suppress their separate owner notice.
func (s *Engine) HoldConversationInTurn(ctx context.Context, machine, to string, msg relayMsg) {
	if msg.Tool != "conversation_send" || to == "" || msg.ContentTaint.Active() || relaypriority.QueueTier(msg.Tool, msg.Priority) < 2 {
		return
	}
	if msg.Quote != nil {
		text := s.relayText(msg, s.quoteWords(ctx, msg.Quote))
		s.a2aInTurn.Hold(to, relaypriority.ConvInTurnKey(relayMsgID(to, msg)), msg.At, inTurnNote{At: msg.At, Text: text, Conv: &msg})
	}
	s.SignalInTurn(ctx, machine, to)
}

func (m relayMsg) readyInTurn(now time.Time) bool {
	return m.Tool == "conversation_send" && relaypriority.QueueTier(m.Tool, m.Priority) == 2 && m.Quote == nil && !m.ContentTaint.Active() && !m.Due.After(now) && m.TriedAt.IsZero() &&
		!m.DeliveryQueued && !m.NoWake && !m.DeferredWake && !m.Withdrawn && m.DoubtedAt.IsZero()
}

func (s *Engine) PendingInTurn(id string, except relaypriority.ConvInTurnReservation) bool {
	if s.a2aInTurn.HasMatching(id, nil) {
		return true
	}
	now := time.Now()
	_, waiting := s.queueFind(id, func(m relayMsg) bool {
		return m.readyInTurn(now) && !except.Includes(relayMsgID(id, m))
	})
	return waiting
}

func (s *Engine) SignalInTurn(ctx context.Context, machine, id string) {
	if _, ok := s.physicalDevices().(mcpWaitNotifier); !ok {
		return
	}
	target := id
	if c, err := s.logicalPickConversation(ctx, machine, id); err != nil {
		return
	} else if c != nil {
		a, _ := c.Active()
		machine, target = a.MachineID, a.SessionID
	}
	s.a2aInTurn.Signal(s.physicalDevices(), machine, target, func() bool { return s.PendingInTurn(id, nil) })
}

func (s *Engine) PullInTurn(ctx context.Context, machine string, q assistantwire.InTurnQuery) (assistantwire.InTurnReply, error) {
	id := q.SessionID.String()
	_, guest, err := s.guestOf(ctx, machine, id)
	if err != nil || guest || !s.assistantCaller(ctx, machine, id) || !s.listedAssistant(machine, id) || s.isShadowedAssistant(ctx, machine, id) {
		return assistantwire.InTurnReply{}, errors.New("unverified in-turn session")
	}
	return s.a2aInTurn.Pull(ctx, machine, q, func(budget int) (string, bool, func(bool)) {
		block, claim := s.ClaimInTurn(ctx, nil, id, true, budget, true)
		return block, s.PendingInTurn(id, claim.reserved), func(delivered bool) {
			keep, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			defer cancel()
			if delivered && len(claim.reserved) > 0 {
				s.DeliverInTurn(keep, id, s.takeQueued(id, false, false, func(m relayMsg) bool { return claim.reserved.Includes(relayMsgID(id, m)) }))
			}
			s.FinishWakeInTurn(keep, nil, claim, a2aDelivered, "hook delivery not acknowledged", !delivered)
			if !delivered && block != "" {
				s.SignalInTurn(keep, machine, id)
			}
		}
	})
}

func (s *Engine) A2AAttachInTurn(ctx context.Context, session string, res proto.ToolResult, machine ...string) proto.ToolResult {
	budget, ok := inturn.InlineBudget(res)
	if !ok {
		return res
	}
	if merged := s.InTurnBlock(ctx, session, true, budget); merged != "" {
		res.Content = append(res.Content, proto.Content{Type: "text", Text: merged})
		if len(machine) > 0 {
			s.SignalInTurn(ctx, machine[0], session)
		}
	}
	return res
}

// Tool results share a single claim. The hook keeps it through the socket
// acknowledgement. MCP can complete it synchronously.
func (s *Engine) InTurnBlock(ctx context.Context, session string, includeConv bool, maxBytes int) string {
	if !s.a2aInTurn.Begin(session) {
		return ""
	}
	defer s.a2aInTurn.End(session)
	block, _ := s.ClaimInTurn(ctx, nil, session, includeConv, maxBytes, false)
	return block
}

type wakeInTurnClaim struct {
	session         string
	reports, quotes []inTurnNote
	cards           []claimedWakeCard
	reserved        relaypriority.ConvInTurnReservation
}
type claimedWakeCard struct {
	inTurnNote
	prevSince, prevInTurn time.Time
	relays                []relayMsg
}

func (c wakeInTurnClaim) Empty() bool { return len(c.reports)+len(c.cards)+len(c.quotes) == 0 }

func (s *Engine) TakeInTurnForWake(ctx context.Context, st a2aStore, session string) (string, wakeInTurnClaim) {
	return s.ClaimInTurn(ctx, st, session, false, 0, true)
}

func (s *Engine) DeliverInTurn(ctx context.Context, id string, msgs []relayMsg) {
	if len(msgs) == 0 {
		return
	}
	for _, m := range msgs {
		s.relayDelivered(ctx, id, m)
	}
	s.publish(ctx)
}

// A wake has no inline ceiling and leaves conversation relays untouched.
// A hook uses the wake's reversible report and card transitions, and pins
// relay identities in place until its reply reaches the waiting process.
func (s *Engine) ClaimInTurn(ctx context.Context, st a2aStore, session string, includeConv bool, maxBytes int, deferCommit bool) (string, wakeInTurnClaim) {
	claim := wakeInTurnClaim{session: session}
	if session == "" {
		return "", claim
	}
	now := time.Now()
	var texts []string
	var notes []inTurnNote
	accept := func(n inTurnNote) bool {
		if n.Conv != nil && n.Conv.ContentTaint.Active() {
			return false
		}
		return includeConv || n.Conv == nil
	}
	if deferCommit && !includeConv {
		notes = s.a2aInTurn.TakeMatching(session, now, accept)
	} else {
		notes = s.a2aInTurn.TakeFitting(session, now, accept, func(n inTurnNote) string { return n.Text }, maxBytes)
	}
	if deferCommit && includeConv {
		claim.reserved = relaypriority.ConvInTurnReservation{}
	}
	for _, n := range notes {
		switch {
		case n.Conv != nil:
			once := relayMsgID(session, *n.Conv)
			taken := s.takeQueued(session, true, deferCommit, func(m relayMsg) bool {
				return m.Tool == "conversation_send" && m.TriedAt.IsZero() && relayMsgID(session, m) == once
			})
			if len(taken) == 0 {
				// Retain a failed claim only while the original is still waiting.
				if _, stillWaiting := s.queueFind(session, func(m relayMsg) bool {
					return m.TriedAt.IsZero() && relayMsgID(session, m) == once
				}); stillWaiting {
					s.a2aInTurn.Hold(session, relaypriority.ConvInTurnKey(once), n.At, n)
				}
				continue
			}
			if deferCommit {
				claim.reserved.Add(once)
				claim.quotes = append(claim.quotes, n)
			} else {
				s.DeliverInTurn(ctx, session, taken)
			}
		case n.Card != "":
			var dropped []relayMsg
			if n.Relayed {
				dropped = s.takeQueued(session, false, false, func(m relayMsg) bool { return m.CardRouted && m.Card == n.Card && m.At.Equal(n.At) })
				if len(dropped) == 0 {
					continue
				}
			}
			since, prev, ok := s.cardShownInTurnWithPrev(session, n.Card, n.At, deferCommit)
			if !ok {
				continue
			}
			if deferCommit {
				claim.cards = append(claim.cards, claimedWakeCard{n, since, prev, dropped})
			}
		default:
			if st == nil {
				st, _ = s.A2AStore()
			}
			if st == nil {
				continue
			}
			delivery := a2aDelivered
			if deferCommit {
				delivery = a2aSending
			}
			ok, err := s.ChangeInTurnReport(ctx, st, n, a2aQueued, delivery, "")
			if err != nil {
				s.logf("A2A %s: keep the report for its delivery: %v", DeliveryID(n.Task, n.Seq), err)
				s.a2aInTurn.Hold(session, DeliveryID(n.Task, n.Seq), now, n)
			}
			if !ok {
				continue
			}
			if deferCommit {
				claim.reports = append(claim.reports, n)
			}
		}
		texts = append(texts, n.Text)
	}
	if includeConv && s.queuedFor(session) > 0 {
		words := s.quoteWords(ctx, nil)
		prefix := inturn.NewPrefix(texts, maxBytes)
		taken := s.takeQueued(session, true, deferCommit, func(m relayMsg) bool {
			return !prefix.Blocked() && m.readyInTurn(now) && prefix.Add(s.relayText(m, words))
		})
		if len(taken) > 0 {
			texts = prefix.Texts()
			if deferCommit {
				for _, m := range taken {
					claim.reserved.Add(relayMsgID(session, m))
				}
			} else {
				s.DeliverInTurn(ctx, session, taken)
			}
		}
	}
	return inturn.Merge(texts), claim
}

func (s *Engine) FinishWakeInTurn(ctx context.Context, st a2aStore, claim wakeInTurnClaim, receipt, reason string, noDelivery bool) {
	id := claim.session
	if st == nil && len(claim.reports) > 0 {
		st, _ = s.A2AStore()
	}
	for _, n := range claim.reports {
		if st == nil {
			break
		}
		var err error
		if noDelivery {
			var restored bool
			restored, err = s.ChangeInTurnReport(ctx, st, n, a2aSending, a2aQueued, reason)
			if restored {
				s.a2aInTurn.Hold(id, DeliveryID(n.Task, n.Seq), time.Now(), n)
			}
		} else {
			if receipt != a2aUncertain {
				receipt = a2aDelivered
			}
			err = s.A2AReceipt(ctx, st, n.Task, n.Seq, receipt)
		}
		if err != nil {
			s.logf("A2A %s: settle in-turn report: %v", DeliveryID(n.Task, n.Seq), err)
		}
	}
	for _, c := range claim.cards {
		if !noDelivery {
			s.commitCardShownInTurnWake(id, c.Card, c.At)
		} else if s.undoCardShownInTurn(id, c.Card, c.At, c.prevSince, c.prevInTurn) {
			if s.restoreQueued(id, c.relays) {
				s.publish(ctx)
			}
			s.a2aInTurn.Hold(id, "card:"+c.Card, time.Now(), c.inTurnNote)
		}
	}
	if noDelivery {
		for _, n := range claim.quotes {
			s.a2aInTurn.Hold(id, relaypriority.ConvInTurnKey(relayMsgID(id, *n.Conv)), n.At, n)
		}
	}
}

// Compare and save against the same durable event as turn-end delivery.
// A failed send cannot revive a report superseded while it was in flight.
func (s *Engine) ChangeInTurnReport(ctx context.Context, st a2aStore, n inTurnNote, from, to, reason string) (bool, error) {
	for range 5 {
		t, err := DecodeA2A(st.A2AGet(ctx, n.Task))
		if err != nil || t == nil {
			return false, err
		}
		i := EventIndex(t, n.Seq)
		if i < 0 {
			return false, nil
		}
		e := &t.Events[i]
		if e.Kind == "message" || e.Delivery != from {
			return false, nil
		}
		e.Delivery, e.DeliveryReason = to, reason
		switch to {
		case a2aSending:
			e.Attempted = time.Now().UTC()
		case a2aQueued:
			e.Attempted = time.Time{}
			if a2aReportSuperseded(t, i) {
				e.Delivery, e.DeliveryReason = a2aDiscarded, ""
			}
		}
		if err = s.A2ASave(ctx, st, t); errors.Is(err, errA2AConflict) {
			continue
		} else if err != nil {
			return false, err
		}
		if to == a2aDelivered {
			s.A2ARecordDeliveredHop(ctx, t, *e)
			s.A2ASignal()
		}
		return e.Delivery == to, nil
	}
	return false, errA2AConflict
}

func a2aReportSuperseded(t *a2aTask, idx int) bool {
	return relaypriority.Superseded(t.Events, idx)
}
