package assistant

import (
	"context"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/keptwatch"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// relayFailure classifies a failed relay send (#11393).
type relayFailure = int

const (
	relayFailedInDoubt = supervisequeue.FailureInDoubt
	relayFailedNotNow  = supervisequeue.FailureNotNow
	relayFailedBusy    = supervisequeue.FailureBusy
	relayFailedSetup   = supervisequeue.FailureSetup
	relayFailedGone    = supervisequeue.FailureGone
	relayFailedRefused = supervisequeue.FailureRefused
)

var (
	relayBusyCodes         = supervisequeue.RelayBusyCodes
	relayAdapterSetupCodes = supervisequeue.RelayAdapterSetupCodes
	relaySetupCodes        = supervisequeue.RelaySetupCodes
)

func relayFailureOf(err error) relayFailure {
	code, coded := relayErrCode(err)
	return relayFailure(supervisequeue.ClassifyRelayFailure(err, code, coded, logicalSwitchingReason, CodeMachineOffline, CodeNodeClosed))
}

func sendNotTaken(err error) bool {
	// A handover rolls its hold back before the relay returns to the queue.
	// It needs the same pre-write evidence, including on older nodes.
	err = supervisequeue.WithWriterRefusal(err)
	code, _ := relayErrCode(err)
	return supervisequeue.SendNotTaken(err, int(relayFailureOf(err)), code, CodeMachineOffline)
}

var relayErrCode = supervisequeue.ErrorCode

// roleChangeBusy is the node's specific refusal to replace a still-working process after its task-follow-up role
// changed. Other busy codes (compaction, an adapter, a hand-over) keep their ordinary retry behavior.
func roleChangeBusy(err error) bool { return supervisequeue.IsConversationBusy(err) }

// refusedForGood: the relay send failed with err, and the conversation will never take the message.
func refusedForGood(err error) bool {
	return err != nil && relayFailureOf(err) == relayFailedRefused
}
func relayPermanentRPCError(err error) (string, bool) { return supervisequeue.PermanentRPCError(err) }

// approvalResultFrom starts the From of an approval result's relay message (approval_journal.go), which is otherwise a
const approvalResultFrom = "approval-result-"

// relayRefused handles a permanent refusal. A retained review receipt travels
// with the queued message until the task ledger can store it.
func (s *Service) relayRefused(machine, to string, head *relayMsg, err error) (stays bool, then func(context.Context)) {
	msg := *head
	code, _ := relayErrCode(err)
	ctx := context.Background()
	what := "it leaves the queue; the owner is told"
	defer func() { s.logf("relay %s to %s: refused for good (%s): %s", msg.Tool, short(to), code, what) }()
	push := func(ctx context.Context) { s.reportRelayRefused(ctx, machine, to, msg.Tool, code) }
	switch {
	case msg.standalonePermission():
		s.workEvent(machine, to, "ask_internal_delivery_failed", map[string]any{"id": msg.Card, "to": to, "code": code})
		what = "the card can return to the app when its hold ends"
		return false, nil
	case msg.Tool == superviseTool:
		what = "delivery stopped; the owner is told"
		outcome := assistantwire.TaskResultRetryable
		if !supervisequeue.ReviewRefusalRetryable(code, !msg.TriedAt.IsZero(), !msg.DoubtedAt.IsZero(), msg.DeliveryQueued, sendNotTaken(err)) {
			outcome = assistantwire.TaskResultUnconfirmed
		}
		if code == proto.CodeOrchestratorOverrideUnsupported {
			// Commit the receipt before retiring the outbox item.
			if !s.saveReviewRefusal(ctx, to, msg, outcome) {
				what = "the task receipt is pending"
				head.ReviewRefusal = outcome
				if head.TriedAt.IsZero() {
					head.TriedAt = msg.At // keep the attempted payload out of digest replacement
				}
				return true, nil
			}
			return false, push
		}
		return false, func(ctx context.Context) {
			s.markRelayTaskResultOutcome(ctx, msg, outcome)
			push(ctx)
		}
	case msg.Tool == askAnswerTool && supervisequeue.TerminalInputRefusal(err, code) && s.settings(ctx).Main == to:
		return false, push
	case msg.Tool == askAnswerTool && strings.HasPrefix(msg.From, approvalResultFrom):
		// It waits for the conversation the approval came from: it has no fallback (deliverApprovalResults). A
		if supervisionRefusalCode(code) {
			return false, push
		}
		what = "an approval result stays queued"
		return true, nil
	case msg.Tool == askAnswerTool:
		// The owner's answer to a card goes to the main conversation, as when the conversation that asked is gone
		here := s.settings(ctx)
		if here.Main == "" || here.Main == to {
			what = "a card answer stays queued"
			return true, nil
		}
		if !s.moveRelay(here.Main, msg) {
			what = "a card answer stays queued: the main conversation's queue could not be saved"
			return true, nil
		}
		what = "a card answer moved to the main conversation"
		return false, func(ctx context.Context) {
			s.publish(ctx)
			if c, ok := s.session(ctx, here.MachineID, here.Main); ok && c.Status != proto.StatusWorking && !c.Starting {
				s.drainRelays(here.MachineID, []proto.Session{c})
			}
		}
	case msg.Tool == "conversation_send" || msg.Tool == "conversation_new":
		what = "its sender is told"
		s.handoverEnded(msg.Handover, code) // a hand-over of the owner's words it carried (relay_handover.go)
		return false, func(ctx context.Context) { s.tellRelayRefused(ctx, machine, to, msg, code) }
	case msg.Tool == noticeTool && strings.HasPrefix(msg.From, coordWakeFrom):
		what = "it leaves the queue; silent coordination wake does not push"
		return false, nil
	case msg.Tool == assistantwire.DaemonAlertTool:
		what = "it leaves the queue; local daemon alert does not push"
		return false, nil
	case msg.Tool == noticeTool && (msg.State == "needs" || msg.State == "failed"):
		what = "the push it stood for goes out"
		return false, func(ctx context.Context) { s.quietNoticeRefused(ctx, msg) }
	case msg.Tool == pushDeliveryFailedTool:
		what = "it leaves the queue; push delivery failure already recorded"
		return false, nil
	case msg.Tool == chatReplyTool:
		// The chat's later batches wait the gap as after one that went in, and the owner is pushed once for this
		if !s.chatReplyRefused(to, msg) {
			what = "it leaves the queue; the owner was told of an earlier chat reply"
			return false, nil
		}
	}
	// Persona's own notices: a quiet task's other notices, a task's end, a spawned conversation's notice, a chat's
	return false, push
}

// moveRelay queues msg, which another conversation refused, for conversation to instead, once: a copy already
func (s *Service) moveRelay(to string, msg relayMsg) bool {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(context.Background()) {
		return false
	}
	msg.clearAttemptState() // no try of it went to to
	id := relayMsgID(to, msg)
	q := b.st.Queue[to]
	if slices.ContainsFunc(q, func(m relayMsg) bool { return relayMsgID(to, m) == id }) {
		return true
	}
	msg.QueuedAt, msg.Depth = time.Now().UTC(), len(q)+1
	b.st.Queue[to] = supervisequeue.InsertQueued(q, msg, b.draining[to] || len(q) > 0 && isRelayHeadPinned(q[0]), relayQueueTier)
	if s.saveRelayLocked() != nil {
		b.st.Queue[to] = q
		if len(q) == 0 {
			delete(b.st.Queue, to)
		}
		return false
	}
	go s.releaseHeldAsks(to) // as queueRelay: a turn to holds with its own question lets go of it for the answer
	return true
}

// reportRelayRefused pushes the owner that conversation to refused a message of kind tool for good (code): it was not
func (s *Service) reportRelayRefused(ctx context.Context, machine, to, tool, code string) {
	s.relays.mu.Lock()
	due := s.relays.setup.RefusalNoticeDue(to, code) // a conversation that refuses every message is pushed once (#36759)
	s.relays.mu.Unlock()
	if !due {
		s.logf("relay to %s: refused for good again (%s); the owner was already told", short(to), code)
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	lang := s.lang(ctx)
	args := i18n.Args{}
	if supervisionRefusalCode(code) {
		args = s.supervisionLauncherArgs(ctx, machine, lang)
	}
	s.push(withCard(ctx, cardRelayRefusal), Notification{DeviceID: machine, SessionID: to, Title: i18n.T(lang, "assistant-conversations.relay_delivery_failed"), Body: i18n.T(lang, relayRefusedBody(tool, code), args)})
}

// reportRelaySetupHeld notifies the owner once per (conversation, code) that queued messages are held until the
// setup is fixed, or that one may not have gone in (supervisequeue.InputUnconfirmed).
func (s *Service) reportRelaySetupHeld(ctx context.Context, machine, to, code string, err error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	lang, launcher := s.lang(ctx), supervisequeue.ExtractMissingLauncher(err, code)
	c, listed := s.session(ctx, machine, to)
	if listed && launcher == "" {
		launcher = strings.TrimSpace(c.Launcher)
	}
	name := supervisequeue.OwnerConversationName(lang, to, s.settings(ctx).Main, short(to), c, listed)
	if launcher == "" {
		if pick, ok := s.models().ModelPickOf(ctx, machine, to); ok {
			launcher = strings.TrimSpace(pick.Launcher)
		}
	}
	s.push(withCard(ctx, cardRelayRefusal), supervisequeue.SetupHeldNotice(lang, machine, to, name, code, launcher))
}

// supervisionUnconfirmedTarget is who hears that a supervision send could not be confirmed. It reuses
func (s *Service) supervisionUnconfirmedTarget(ctx context.Context, machine, to string) string {
	target, _ := s.nonOwnerCardTarget(ctx, machine, to)
	return target
}

// Repeated unconfirmed notices for the same receiver fold in Later (#33163).
func (s *Service) reportSupervisionUnconfirmed(ctx context.Context, machine, to string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	target := s.supervisionUnconfirmedTarget(ctx, machine, to)
	if target == "" {
		s.logf("relay to %s: supervision send unconfirmed; no conversation is configured to take the notice", short(to))
		return
	}
	title, text := keptwatch.SupervisionUnconfirmedNoticeText(s.lang(ctx), 1)
	if _, ok := s.keepRelayLater(target, relayMsg{
		From: to, FromTitle: title, Tool: cardRelayRefusal, OnceID: keptwatch.SupervisionUnconfirmedOnceID(to),
		Text: text, At: time.Now().UTC(), FoldCount: 1,
	}); !ok {
		s.logf("relay to %s: supervision send unconfirmed; the notice for %s could not be kept", short(to), short(target))
		return
	}
	s.publish(ctx)
}
func relayRefusedBody(tool, code string) string {
	return supervisequeue.RefusedBodyKey(tool, superviseTool, code, supervisionRefusalCode(code))
}

// relayRefusedTool marks the line that tells a conversation its message was refused for good (relayMsg.Tool);
const relayRefusedTool = "relay_refused"

// tellRelayRefused gives msg's sender one line saying its message to conversation to was not delivered and will not
func (s *Service) tellRelayRefused(ctx context.Context, machine, to string, msg relayMsg, code string) {
	if msg.From == "" || msg.From == to {
		return
	}
	name := short(to)
	if c, ok := s.session(ctx, machine, to); ok {
		name = conversationName(c, s.settings(ctx).Main)
	}
	text := prompts.RenderRelayRefused(prompts.RelayRefused{Language: answerLanguage(s.hello(ctx).Locale), Tool: msg.Tool, ID: to, Title: name, Code: code, Excerpt: clip(oneLine(msg.Text), 120)})
	s.relayOrQueue(ctx, msg.From, relayMsg{From: to, FromTitle: "对话「" + name + "」", Tool: relayRefusedTool, Text: text, // i18n-ignore: the queue's label, as the task notices'
		At: time.Now().UTC()})
}

// quietNoticeRefused: the conversation refused quiet task msg.From's notice for good, so the push the notice stood
func (s *Service) quietNoticeRefused(ctx context.Context, msg relayMsg) {
	t, ok := s.todoNow(msg.From)
	if !ok {
		return
	}
	switch msg.State {
	case "needs":
		ix, ok := s.pendingUnroutedIx(msg.Card)
		if msg.Card == "" {
			ix, ok = s.newestUnroutedTaskCard(t)
		}
		if !ok {
			return
		}
		if ix.Kind == proto.IxPermission && s.handNonOwnerCard(ix) {
			return
		}
		if !s.muted(ix.MachineID, ix.SessionID) {
			if esc, wasEsc := s.escalatedCardOf(ctx, ix); wasEsc {
				if esc.inApp {
					return
				}
				if esc.explicit {
					s.notifyInteractionWithEscalation(s.withTask(ix), s.machineName(ix.MachineID), s.fleetLive().LinkCovers(ix), true, esc.level, esc.key, esc.whyOwner)
					return
				}
			}
			s.notifyInteraction(s.withTask(ix), s.machineName(ix.MachineID), s.fleetLive().LinkCovers(ix))
		}
	case "failed":
		machine, reason := "", ""
		for _, a := range t.Agents {
			if a.StartError != "" {
				machine, reason = a.MachineID, a.StartError
			}
		}
		s.notifyTaskFailed(ctx, t, machine, reason)
	}
}

// pendingUnroutedIx returns a still-pending card that is neither claimed nor held by a supervisor route.
func (s *Service) pendingUnroutedIx(id string) (proto.Interaction, bool) {
	if id == "" {
		return proto.Interaction{}, false
	}
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	p := s.fleet.interactions[id]
	if p == nil || p.claimed || p.route != nil || p.ix.Delegating {
		return proto.Interaction{}, false
	}
	return p.ix, true
}

// newestUnroutedTaskCard is the newest pending card of task t's agents not held by a supervisor route.
func (s *Service) newestUnroutedTaskCard(t Todo) (proto.Interaction, bool) {
	want := map[string]map[string]bool{}
	for _, a := range t.Agents {
		if a.ReleasedAt != nil {
			continue
		}
		if want[a.MachineID] == nil {
			want[a.MachineID] = map[string]bool{}
		}
		want[a.MachineID][a.SessionID] = true
	}
	var newest proto.Interaction
	found := false
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	for _, p := range s.fleet.interactions {
		if p == nil || p.claimed || p.route != nil || p.ix.Delegating {
			continue
		}
		if !want[p.ix.MachineID][p.ix.SessionID] {
			continue
		}
		if !found || p.ix.CreatedAt.After(newest.CreatedAt) {
			newest, found = p.ix, true
		}
	}
	return newest, found
}

// refusedDirect: a direct try of msg into conversation to failed with err. A refusal for good is handled by msg's kind
func (s *Service) refusedDirect(ctx context.Context, machine, to string, msg relayMsg, err error) bool {
	return s.refusedDirectRelay(ctx, machine, to, &msg, err)
}

func (s *Service) refusedDirectRelay(ctx context.Context, machine, to string, msg *relayMsg, err error) bool {
	if !refusedForGood(err) {
		return false
	}
	stays, then := s.relayRefused(machine, to, msg, err)
	if then != nil {
		then(ctx)
	}
	return !stays
}
