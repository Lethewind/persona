package assistant

import (
	"cmp"
	"context"
	"errors"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardroute"
	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/missingreply"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
	"path"
	"slices"
	"strings"
	"time"
)

const cardWakeTitleQuestionRunes = 120

// cardWake keeps the input the hub sent, keyed by its transcript delivery ID.
type cardWake struct {
	To       string   `json:"to"`
	Delivery string   `json:"delivery,omitempty"`
	Msg      relayMsg `json:"msg"`
	Done     bool     `json:"done,omitempty"`
}

// routedWake carries the manager's route proof to both ordinary and deferred sends.
type routedWake struct {
	To     string    `json:"to"`
	Card   string    `json:"card"`
	At     time.Time `json:"at"`
	Routed bool      `json:"routed,omitempty"`
}
type routedWakeKey struct{}

func (s *Service) checkRoutedWake(ctx context.Context, method string) error {
	w, ok := ctx.Value(routedWakeKey{}).(routedWake)
	if method != DeviceAssistantSend || !ok {
		return nil
	}
	msg := relayMsg{Card: w.Card, At: w.At, CardRouted: w.Routed}
	if _, pending := s.fleet.cards.Woken(msg.wake(w.To), time.Now()); !pending {
		return errStandalonePermissionStale
	}
	return nil
}
func (m relayMsg) watchesCardWake() bool {
	return m.Tool == askAnswerTool && m.Owner || m.standalonePermission()
}

// cardSourceOfKind is the source a card a supervision message carries is relayed under; other kinds are not.
var cardSourceOfKind = map[string]string{proto.IxQuestion: cardAgentQuestion, proto.IxPermission: cardAgentPermission, proto.IxPlan: cardAgentPlan}

// cardWakesForRelay also takes the exact cards included in a supervision
func (s *Service) cardWakesForRelay(to, delivery string, msg relayMsg) map[string]cardWake {
	if msg.watchesCardWake() {
		return map[string]cardWake{delivery: {To: to, Msg: msg}}
	}
	if msg.Tool != superviseTool {
		return nil
	}
	signals, _ := decodeDigestSignals(msg.Signals)
	wakes := make(map[string]cardWake)
	for _, signal := range signals {
		if signal.Kind != sigAsk {
			continue
		}
		for _, card := range signal.Cards {
			ix, held, ok := s.fleet.cards.HeldFor(card.ID, to, signal.Todo)
			src, carried := cardSourceOfKind[ix.Kind]
			if ok && carried {
				wakes[delivery+"-"+card.ID] = cardWake{Delivery: delivery, To: to, Msg: routedCardRelay(ix, src, held, prompts.RoutedCard{Supervisory: true})}
			}
		}
	}
	return wakes
}

// cardWakeOutbox is the card-wake record (relayState.CardWakes) saved with the relay queues.
func (s *Service) cardWakeOutbox() relay.Outbox[relayMsg, cardWake] {
	return relayOutbox(s, func(st *relayState) *map[string]cardWake { return &st.CardWakes })
}

func (s *Service) keepCardWakes(ctx context.Context, wakes map[string]cardWake) error {
	err := s.cardWakeOutbox().Register(ctx, func(entries map[string]cardWake) bool {
		changed := false
		for id, wake := range wakes {
			if _, exists := entries[id]; exists {
				continue
			}
			// The route can be released between the send's admission and wake registration.
			if !wake.Msg.Owner {
				if _, pending := s.fleet.cards.Woken(wake.Msg.wake(wake.To), time.Now()); !pending {
					wake = wake.retired()
				}
			}
			entries[id] = wake
			changed = true
		}
		return changed
	})
	if errors.Is(err, relay.ErrUnreadable) {
		return errors.New("the card wake could not be read")
	}
	return err
}

// retired preserves the identity until expiry so transport reconciliation cannot recreate a handled wake.
func (w cardWake) retired() cardWake {
	return cardWake{Done: true, To: w.To, Msg: relayMsg{At: w.Msg.At, Card: w.Msg.Card, CardRouted: w.Msg.CardRouted}}
}

// queuedRoutedWake recovers the route proof of a wake queued by an older manager.
func (s *Service) queuedRoutedWake(ctx context.Context, to string, params map[string]any) (*routedWake, error) {
	id, _ := params["once_id"].(string)
	if id == "" {
		return nil, nil
	}
	var out *routedWake
	ready := s.cardWakeOutbox().Read(ctx, func(_ map[string][]relayMsg, entries map[string]cardWake) {
		w := entries[id]
		if w.To != to || w.Msg.Card == "" || w.Msg.Owner {
			return
		}
		out = &routedWake{To: to, Card: w.Msg.Card, At: w.Msg.At, Routed: w.Msg.CardRouted}
	})
	if !ready {
		return nil, errors.New("the card wake could not be read")
	}
	return out, nil
}

// retireRoutedCardWakes completes only wakes for the route occurrence the reviewer just released.
func (s *Service) retireRoutedCardWakes(ctx context.Context, to, card string, route cardroute.Snapshot) {
	s.cardWakeOutbox().Settle(ctx, func(entries map[string]cardWake) bool {
		changed := false
		for id, wake := range entries {
			wantAt := cardpolicy.RoutedWakeAt(wake.Msg.CardRouted, route.RoutedAt(), route.Held())
			if cardpolicy.RoutedWakeRetires(wake.Done, wake.Msg.Owner, wake.To, wake.Msg.Card, wake.Msg.At, to, card, wantAt) {
				entries[id] = wake.retired()
				changed = true
			}
		}
		return changed
	})
}
func usableChatTitle(c proto.Session) string {
	t := strings.TrimSpace(transcript.Title(c.Title))
	if t == "" || t == "Claude Code" {
		return ""
	}
	if c.Cwd != "" && t == path.Base(c.Cwd) {
		return ""
	}
	return t
}
func (s *Service) cardWakeChatName(ctx context.Context, lang i18n.Lang, machine string, sess proto.Session, wake cardWake) string {
	if s.isMain(ctx, wake.To) {
		return i18n.T(lang, "assistant-pages.reserved_main_chat")
	}
	if wake.To == sess.SessionID {
		if t := usableChatTitle(sess); t != "" {
			return t
		}
	}
	if dec, ok := s.decoratedSession(machine, wake.To); ok {
		if t := usableChatTitle(dec); t != "" {
			return t
		}
	}
	if titles, ok := s.titles.Snapshot(); ok {
		if t := strings.TrimSpace(titles[wake.To].Title()); t != "" && t != "Claude Code" {
			return t
		}
	}
	if c, ok := s.session(ctx, machine, wake.To); ok {
		if t := usableChatTitle(c); t != "" {
			return t
		}
	}
	return i18n.T(lang, "assistant-ask_todo.followup_chat_unnamed")
}
func (s *Service) cardWakeFollowupCopy(ctx context.Context, lang i18n.Lang, machine string, sess proto.Session, wake cardWake, reason int) (title, details string) {
	question, answer := cardpolicy.WakeQA(wake.Msg.CardQuestion, wake.Msg.CardAnswer, wake.Msg.Text)
	if question != "" {
		title = i18n.T(lang, "assistant-ask_todo.followup_title_question", i18n.Args{"question": i18n.Verbatim(clip(oneLine(question), cardWakeTitleQuestionRunes))})
	} else {
		title = i18n.T(lang, "assistant-ask_todo.followup_title")
	}
	chat := s.cardWakeChatName(ctx, lang, machine, sess, wake)
	lines := []string{i18n.T(lang, "assistant-ask_todo.followup_chat", i18n.Args{"chat": i18n.Verbatim(chat)})}
	if question != "" {
		lines = append(lines, i18n.T(lang, "assistant-ask_todo.followup_question", i18n.Args{"question": i18n.Verbatim(question)}))
	}
	if answer != "" {
		lines = append(lines, i18n.T(lang, "assistant-ask_todo.followup_answer", i18n.Args{"answer": i18n.Verbatim(answer)}))
	}
	var reasonText string
	switch reason {
	case turnread.CardAnswerReadOnly:
		reasonText = i18n.T(lang, "assistant-ask_todo.followup_reason_read_only")
	case turnread.CardAnswerReplyError:
		reasonText = i18n.T(lang, "assistant-ask_todo.followup_reason_reply_error")
	default:
		reasonText = i18n.T(lang, "assistant-ask_todo.followup_reason_no_reply")
	}
	action := []string{reasonText, i18n.T(lang, "assistant-ask_todo.followup_details")}
	if link := sessionLink(s.webBase(ctx), machine, wake.To, true); link != "" {
		action = append(action, link)
	}
	return title, strings.Join(lines, "\n") + "\n\n" + strings.Join(action, "\n")
}
func (s *Service) recoverCardWakes(ctx context.Context, machine string, sess proto.Session) {
	failed := sess.TurnError != "" && sess.TurnErrorKind != proto.TurnErrorNoOutput
	if missingreply.Stopped(sess) || sess.Status == proto.StatusWorking || sess.Starting || todoruntime.BackgroundRunning(sess) ||
		len(sess.Queued) > 0 || failed && (sess.TurnErrorResumes || sess.Status == proto.StatusBlocked) {
		return
	}
	to := sess.SessionID
	if base, ok := s.backgroundForkBase(ctx, machine, to); ok {
		to = base
	}
	b := &s.relays
	// A fast retry can itself settle while the first reconciliation is
	b.cardWakeActions.acquire(to)
	defer b.cardWakeActions.release(to)
	wakes := map[string]cardWake{}
	ready := s.cardWakeOutbox().Read(ctx, func(queues map[string][]relayMsg, entries map[string]cardWake) {
		if len(entries) == 0 || len(queues[to]) > 0 || sess.SessionID != to && len(queues[sess.SessionID]) > 0 {
			return
		}
		for id, wake := range entries {
			if cardpolicy.WakeRecoverable(wake.Done, wake.To, to, wake.Msg.At, time.Now()) {
				wakes[id] = wake
			}
		}
	})
	if !ready || len(wakes) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, relayCheckWait)
	defer cancel()
	var page struct{ Items []proto.Item }
	if err := s.historySource(ctx, machine, DeviceSessionItems, map[string]any{
		"session_id": sess.SessionID, "turns": 3, "lazy_images": true}, &page); err != nil || len(page.Items) >= handoffTurnMost {
		return
	}
	turns, latest := cardpolicy.CardWakeTurns(page.Items)
	for id, wake := range wakes {
		delivery, msg := cmp.Or(wake.Delivery, id), wake.Msg
		turn, delivered := turns[delivery]
		if !delivered || failed && (delivery != latest || msg.Owner || msg.CardRouted || msg.Tool != cardAgentPermission) {
			continue
		}
		if len(turn) == 0 && !failed && sess.TurnErrorKind != proto.TurnErrorNoOutput {
			continue
		}
		if !failed && channel.Stopped(turn) != "" {
			s.finishCardWake(ctx, id, wake, nil)
			continue
		}
		unhandledReason := turnread.CardAnswerNoReply
		if msg.Owner {
			unhandledReason = turnread.ClassifyCardAnswerTurn(turn)
			if unhandledReason == turnread.CardAnswerHandled {
				s.finishCardWake(ctx, id, wake, nil)
				continue
			}
		}
		var todo string
		if !msg.Owner {
			var pending, release bool
			todo, pending, release = s.fleet.cards.AfterWake(msg.wake(to), failed, time.Now())
			if !pending || release {
				s.finishCardWake(ctx, id, wake, nil)
			}
			if !pending || failed {
				continue
			}
		}
		if !msg.CardRetried {
			retryID := id + "-retry"
			if msg.CardRouted {
				retryID = relayMsgID(to, msg) + "-retry"
			}
			retry := relayMsg{From: msg.From, FromTitle: msg.FromTitle, Tool: msg.Tool, At: msg.At, Owner: msg.Owner, Internal: msg.Internal, Card: msg.Card, CardQuestion: msg.CardQuestion, CardAnswer: msg.CardAnswer, OnceID: retryID, CardRetried: true, CardRouted: msg.CardRouted, Text: prompts.RenderCardWakeRetry(prompts.CardWakeRetry{
				Language: s.lang(ctx).Name(), Original: msg.Text, OwnerAnswer: msg.Owner, TodoID: todo})}
			if s.finishCardWake(ctx, id, wake, &retry) {
				s.logf("card wake %s in %s: retrying after a turn without action", id, short(to))
				s.drainAfter(machine, to, 0)
				s.publish(ctx)
			}
			continue
		}
		if s.escalateCardWakeWithContext(ctx, machine, sess, wake, unhandledReason) && s.finishCardWake(ctx, id, wake, nil) {
			s.logf("card wake %s in %s: escalated after the retry ended without action", id, short(to))
		}
	}
}

// finishCardWake makes the retry and retirement of the original input one save: the wake is retired and, when a retry
// is given and not already queued, it enters the same queue. Both are saved together and put back when the save fails.
func (s *Service) finishCardWake(ctx context.Context, id string, wake cardWake, retry *relayMsg) bool {
	now := time.Now().UTC()
	r := relay.NewReceiver(&s.relays.mu, relayReceiver{s: s, to: wake.To, now: now})
	record := s.cardWakeOutbox().Record()
	admitted, err := relay.EnqueueNoted(ctx, r, record, func(entries map[string]cardWake, queue []relayMsg) (map[string]cardWake, relayMsg, bool, bool) {
		if entries[id] != wake {
			return nil, relayMsg{}, false, false
		}
		next := entries
		var msg relayMsg
		enqueue := false
		if retry != nil {
			if _, started := entries[retry.OnceID]; !started && !slices.ContainsFunc(queue, func(m relayMsg) bool { return m.OnceID == retry.OnceID }) {
				msg = *retry
				enqueue = true
			}
		}
		next[id] = wake.retired()
		return next, msg, enqueue, true
	})
	return admitted && err == nil
}
func (s *Service) escalateCardWake(ctx context.Context, machine string, wake cardWake) bool {
	return s.escalateCardWakeWithContext(ctx, machine, proto.Session{}, wake, turnread.CardAnswerNoReply)
}
func (s *Service) escalateCardWakeWithContext(ctx context.Context, machine string, sess proto.Session, wake cardWake, reason int) bool {
	msg := wake.Msg
	if msg.Owner {
		// The original question is already answered. Surface a distinct review
		lang := s.lang(ctx)
		title, details := s.cardWakeFollowupCopy(ctx, lang, machine, sess, wake, reason)
		ix := proto.Interaction{
			ID: "ix_followup_" + msg.From, MachineID: machine, SessionID: wake.To, CreatedAt: msg.At, Kind: proto.IxQuestion, Questions: []proto.Question{{
				Question: title, Options: []proto.QuestionOption{{
					Label: i18n.T(lang, "assistant-ask_todo.followup_reviewed"), Description: details}}}}}
		if _, err := s.questionTodo(ctx, ix, details); err != nil {
			s.logf("card answer %s: could not record the unhandled follow-up: %v", msg.From, err)
			return false
		}
		s.askChanged(ctx)
		return true
	}
	end, m, onChain := s.fleet.cards.EndWakeUndecided(msg.wake(wake.To), askRemindMax, time.Now(), s.lang(ctx))
	ix := m.Ix
	switch end {
	case cardbook.WakeParked:
		s.workEvent(ix.MachineID, ix.SessionID, "ask_chain_parked", map[string]any{"id": ix.ID, "at": wake.To})
	case cardbook.WakeClimbed:
		if onChain { // up the custody chain, stopping at main; never the owner
			s.climbChainCards([]cardbook.RouteMove{m})
			return true
		}
		s.signalAsk(m.Todo, m.To, ix, m.Step)
		s.workEvent(ix.MachineID, ix.SessionID, "ask_internal_escalated", map[string]any{"id": ix.ID, "from": wake.To, "to": m.To})
	case cardbook.WakeReleased:
		s.tellApps(ix)
		s.workEvent(ix.MachineID, ix.SessionID, "ask_internal_escalated", map[string]any{"id": ix.ID, "from": wake.To, "to": "owner"})
	}
	return true
}
