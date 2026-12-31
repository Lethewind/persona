package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/acceptfeedback"
	"github.com/nwverse/persona/server/internal/assistant/acceptlanding"
	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/larkhost"
)

var passWords = acceptlanding.PassPattern

func (s *Service) noteAlreadyHandled(c context.Context, m string, l i18n.Lang, id string, ids ...string) {
	t := i18n.T(l, "assistant-feishu_cards.already_handled")
	if acceptlanding.HandledOnce(acceptlanding.ReceiptKey(id, t, ids...)) {
		s.chat().Note(c, larkhost.Target{}, m, t)
	}
}

// conclusionQuestion handles discussion on a conclusion. A displayed option or bare confirmation continues through the reply path, as do answers in the owner's own words to a recurring check. Discussion goes to the supervisor and leaves the card, its deadline and the task's decisions untouched.
func (s *Service) conclusionQuestion(ctx context.Context, ev *botcard.MessageEvent, content *botcard.Content, features FeishuFeatures) bool {
	msg := ev.Message
	id, earlier := s.accept.CardTask(msg.ParentID, msg.RootID)
	if id == "" || earlier {
		return false
	}
	ask, _ := s.accept.Ask(id)
	text := strings.TrimSpace(content.Text)
	if !ask.Conclusion || text == "" {
		return false
	}
	todo, ok := s.todoNow(id)
	literal := unquoteOption(text)
	question := strings.ContainsAny(text, "?？") // i18n-ignore: question marks in the owner's reply, never shown
	if manualTerminalAnswer(&ask, text, todo.Agents) && (!question || literal == ask.Recommend || slices.ContainsFunc(ask.Options, func(o DecisionOption) bool { return o.Label == literal })) {
		return false // acceptReply refuses the option; a question must repeat the displayed label verbatim
	}
	if !question {
		if passWords.MatchString(text) && (!ask.IsDecision() || ask.Recommend != "") {
			return false
		}
		if ask.IsDecision() {
			if option := exactDecisionOption(text, ask.Options); option != "" {
				content.Text = option
				return false
			}
			if ask.Check != "" {
				return false
			}
		}
	}
	if !ok {
		return false
	}
	cfg := s.settings(ctx)
	target := botTarget{Kind: targetMain, TodoID: id}
	supervisor := cmp.Or(supervisorOf(todo), cfg.Main)
	if supervisor == cfg.Main {
		supervisor = s.ownSupervisor(cfg)
	}
	if supervisor != "" && supervisor != cfg.Main {
		supMachine := s.directionMachine(ctx, cfg, supervisor)
		if c, present := s.session(ctx, supMachine, supervisor); present && c.Assistant {
			target.Kind, target.MachineID, target.SessionID = targetPersona, cmp.Or(c.MachineID, supMachine), supervisor
		}
	}
	l := s.botLang(ctx)
	if err := botAllowed(l, features, target); err != nil {
		s.chat().Note(ctx, larkhost.Target{}, msg.MessageID, err.Error())
	} else if err := s.larkModule().Send(ctx, ev, *content, target); err != nil {
		s.logf("bots: conclusion question for task %s: %v", id, err)
		s.chat().Note(ctx, larkhost.Target{}, msg.MessageID, i18n.T(l, "assistant-feishu.not_sent", i18n.Args{"error": clip(oneLine(err.Error()), 200)}))
	}
	return true
}

// acceptReply answers a reply to a "Please verify" card or a conclusion's (true: it was one): "Pass" marks it verified (a decision: takes the option recommended), anything else is the user's change (a decision: their choice), written into the todo's decisions. A recurring check's answer goes to the supervisor. Other replies go to the task's Agent. When the reply also carried pictures or files, only the words go on and the note says so (#5107).
func (s *Service) acceptReply(ctx context.Context, messageID, text string, media bool, ids ...string) bool {
	// This is an explicit owner reply to a card, including OK/pass words and option text. Mark every branch once;
	// automatic deadline/default paths never call acceptReply (#24559).
	ctx = withOwnerDecisionAnswer(ctx)
	id, earlier := s.accept.CardTask(ids...)
	if id == "" {
		return false
	}
	l := s.botLang(ctx)
	text = strings.TrimSpace(text)
	if text == "" {
		if media {
			s.chat().Note(ctx, larkhost.Target{}, messageID, i18n.T(l, "assistant-reports.accept_media_dropped"))
		}
		return true
	}
	if earlier { // a card of a round before the one asking now: answered, it neither accepts nor changes this round
		if acceptlanding.IsNewQuestion(text) {
			return false // a new question in the old topic routes to the chat, not the dead card
		}
		s.noteAlreadyHandled(ctx, messageID, l, id, ids...)
		return true
	}
	t, ok := s.todoNow(id)
	ask, _ := s.accept.Ask(id)
	card := slices.IndexFunc(ids, func(mid string) bool { return mid != "" && slices.Contains(ask.Messages, mid) })
	if card < 0 {
		s.noteAlreadyHandled(ctx, messageID, l, id, ids...)
		return true
	}
	if ask.IsDecision() && !ask.AcceptedAt.IsZero() { // taken, or its review moved on: over
		s.noteAlreadyHandled(ctx, messageID, l, id, ids...)
		return true
	}
	if ask.IsDecision() && (!ask.RecheckAt.IsZero() || ok && ownerDecisionReturned(t.Supervision)) {
		s.noteAlreadyHandled(ctx, messageID, l, id, ids...)
		return true
	}
	if ask.IsFindingDrop() && ask.OutsideID == "" {
		s.chat().Note(ctx, larkhost.Target{}, messageID, i18n.Localize(errFindingDropOwnerRequired, l))
		return true
	}
	// "OK" to a decision with nothing recommended takes nothing: it is their answer, and goes on as one.
	if passWords.MatchString(text) && !(ask.IsDecision() && ask.Recommend == "") {
		// Approval on a pre-reopen card is answered but neither accepts nor reopens; a gone todo keeps old behavior.
		if ok {
			if a, asks := s.accept.Ask(id); asks && a.Stale(taskFacts(t)) { // CardTask read the asks
				s.noteAlreadyHandled(ctx, messageID, l, id, ids...)
				return true
			}
		}
		// Free-text pass words ("ok"/"好的"/thumbs-up) do not inspect a button's
		// outbound preview; fail closed and never mint a composite one-shot grant.
		if result, err := s.acceptTry(ownerPassContext(s, approvaldurable.WithoutCompositeOneShot(ctx), id, ids[card], ""), id, ids[card]); errors.Is(err, acceptance.ErrStore) {
			s.chat().Note(ctx, larkhost.Target{}, messageID, i18n.T(l, "http-status.unavailable"))
		} else if errors.Is(err, errAcceptDeliveryHost) || errors.Is(err, errAcceptDeliveryQuery) {
			s.chat().Note(ctx, larkhost.Target{}, messageID, i18n.Localize(err, l))
		} else if note := inDoubtNote(l, err); note != "" { // it may be with the agent already: look before saying it again
			s.chat().Note(ctx, larkhost.Target{}, messageID, note)
		} else if err != nil { // the recommendation did not reach the agent: nothing recorded, "OK" can be said again
			s.chat().Note(ctx, larkhost.Target{}, messageID, i18n.T(l, "assistant-reports.accept_not_taken", i18n.Args{"error": clip(oneLine(i18n.Localize(err, l)), 120)}))
		} else if result.undelivered != nil {
			why := decisionNotDeliveredReason(result.undelivered, l)
			s.chat().Note(ctx, larkhost.Target{}, messageID, i18n.T(l, "assistant-reports.accept_decided_not_sent", i18n.Args{"error": why}))
		} else if result.taken {
			s.chat().Note(ctx, larkhost.Target{}, messageID, acceptedNote(l, &ask))
		} else { // not this round that waits: answered as its button answers (the lark module's card_actions.go), not swallowed
			s.noteAlreadyHandled(ctx, messageID, l, id, ids...)
		}
		return true
	}
	if ask.IsDecision() && ask.Check != "" {
		if option := exactDecisionOption(text, ask.Options); option != "" {
			// Chat-text option replies do not inspect a card's outbound preview; fail closed.
			result, err := s.chooseOption(approvaldurable.WithoutCompositeOneShot(ctx), id, ask.AskedAt.UTC().Format(timeKeyLayout), option)
			switch {
			case errors.Is(err, acceptance.ErrStore):
				s.chat().Note(ctx, larkhost.Target{}, messageID, i18n.T(l, "http-status.unavailable"))
			case err != nil:
				s.chat().Note(ctx, larkhost.Target{}, messageID, i18n.T(l, "assistant-reports.accept_not_taken", i18n.Args{"error": clip(oneLine(i18n.Localize(err, l)), 120)}))
			case !result.taken:
				s.noteAlreadyHandled(ctx, messageID, l, id, ids...)
			default:
				if option != ask.Recommend {
					ask.Chosen, ask.OptionTaken = option, true
				}
				s.chat().Note(ctx, larkhost.Target{}, messageID, acceptlanding.MediaDropped(l, acceptedNote(l, &ask), media))
			}
			return true
		}
	}
	// The shared text path locks the task and records replies that need no Agent relay.
	if ask.IsDecision() && (ask.OutsideID != "" || ask.Check != "") {
		result, err := s.answerDecisionText(ctx, id, ask.AskedAt.UTC().Format(timeKeyLayout), text)
		switch {
		case errors.Is(err, acceptance.ErrStore):
			s.chat().Note(ctx, larkhost.Target{}, messageID, i18n.T(l, "http-status.unavailable"))
		case err != nil:
			s.chat().Note(ctx, larkhost.Target{}, messageID, i18n.T(l, "assistant-reports.accept_not_taken", i18n.Args{"error": clip(oneLine(i18n.Localize(err, l)), 120)}))
		case !result.taken:
			s.noteAlreadyHandled(ctx, messageID, l, id, ids...)
		case ask.OutsideID != "":
			s.chat().Note(ctx, larkhost.Target{}, messageID, i18n.T(l, "assistant-reports.outside_answered"))
		default:
			note := i18n.T(l, "assistant-reports.decision_chosen_for_supervisor", i18n.Args{"option": decisionText(text)})
			s.chat().Note(ctx, larkhost.Target{}, messageID, acceptlanding.MediaDropped(l, note, media))
		}
		return true
	}
	turn := s.accept.BeginTurn(id)
	t, ok = s.todoNow(id)
	if !ok {
		turn.End()
		s.chat().Note(ctx, larkhost.Target{}, messageID, i18n.T(l, "assistant-reports.accept_gone"))
		return true
	}
	current, present := s.accept.Ask(id)
	if !present || !current.AskedAt.Equal(ask.AskedAt) || current.Stale(taskFacts(t)) ||
		current.IsDecision() && (!current.AcceptedAt.IsZero() || current.Ended(taskFacts(t), "") || !current.RecheckAt.IsZero() || ownerDecisionReturned(t.Supervision)) {
		turn.End()
		s.noteAlreadyHandled(ctx, messageID, l, id, ids...)
		return true
	}
	if current.IsDecision() {
		err := s.checkDecisionID(ctx, id, current)
		if err == nil {
			err = s.requireUnrecordedDecision(ctx, id, current.AskedAt)
		}
		if err != nil {
			turn.End()
			s.chat().Note(ctx, larkhost.Target{}, messageID, i18n.Localize(err, l))
			return true
		}
	}
	if manualTerminalAnswer(&current, text, t.Agents) {
		turn.End()
		s.chat().Note(ctx, larkhost.Target{}, messageID, i18n.T(l, "assistant-reports.manual_terminal_resume"))
		return true
	}
	// Feedback starts its work round before delivery, which may wait for an offline Agent to resume. A user_check
	// task's collaboration pipeline is validated and reopened in the same step, then routes the feedback back to its
	// writable producing stage instead of the review session. The persisted round marker makes a failed reopen,
	// pipeline or feed write retryable in the same acceptance round without duplicating any of them.
	question, msg := i18n.T(l, "assistant-reports.accept_question"), i18n.T(l, "assistant-reports.accept_to_agent", i18n.Args{"feedback": text})
	switch {
	case ask.IsDecision():
		question = cmp.Or(ask.Reason, i18n.T(l, "assistant-reports.verdict_decide"))
		msg = i18n.T(l, "assistant-reports.verdict_decided_to_agent", i18n.Args{"question": cmp.Or(ask.Headline, ask.Reason), "decision": text})
	case ask.Conclusion:
		msg = i18n.T(l, "assistant-reports.verdict_to_agent", i18n.Args{"feedback": text})
	}
	feedback := current.PendingFeedback()
	if feedback != nil {
		text = feedback.Text
	}
	var reopenErr error
	rerouted := feedback != nil
	if t.StartError == "" {
		now := time.Now()
		if feedback == nil && t.Supervision.StateOf(t) == todobook.ReviewUserCheck {
			rerouted, reopenErr = s.preflightUserCheckFeedbackPipeline(ctx, t, text, now)
			if reopenErr == nil && rerouted {
				feedback, reopenErr = s.accept.BeginFeedback(ctx, id, current.AskedAt, acceptfeedback.Round{At: now.UTC(), Text: text, FeedText: msg, Relay: routedRelay, Answer: text})
			}
		}
		if reopenErr == nil && feedback != nil {
			rerouted = true
			_, reopenErr = s.resumeUserCheckFeedbackRound(ctx, t, t.Origin, *feedback)
		} else if reopenErr == nil {
			reopenErr = s.reopenTodo(ctx, id)
		}
	}
	if current.IsDecision() {
		defer turn.End()
	} else {
		turn.End()
	}
	if reopenErr != nil {
		s.logf("task %s: acceptance reopen: %v", id, reopenErr)
		s.chat().Note(ctx, larkhost.Target{}, messageID, acceptlanding.MediaDropped(l, i18n.T(l, "assistant-reports.accept_not_sent",
			i18n.Args{"error": clip(oneLine(reopenErr.Error()), 120)}), media))
		return true
	}
	row := db.TodoDecisionRow{TodoID: id, Question: question, Choice: decisionText(text), Source: db.DecisionManual, SourceMessage: "feishu-" + messageID}
	if ask.IsDecision() {
		s.accept.AnsweredElsewhere(ctx, id, ask.AskedAt)
	}
	note := i18n.T(l, "assistant-reports.accept_sent")
	if ask.IsDecision() && !rerouted {
		// Preserve the chat message as the source and the wrapped relay as the
		// only payload. Reuse the card's durable handoff before acknowledging it.
		result, _, err := s.takeRecordedDecisionAnswer(withOwnerDecisionAnswer(approvaldurable.WithoutCompositeOneShot(ctx)), id, t, &ask, row, msg, row.Choice)
		switch {
		case errors.Is(err, acceptance.ErrStore):
			note = i18n.T(l, "http-status.unavailable")
		case err != nil:
			note = i18n.T(l, "assistant-reports.accept_not_sent", i18n.Args{"error": decisionNotDeliveredReason(err, l)})
		case result.delivery == decisionAnswerPending:
			if cur, ok := s.accept.Ask(id); ok {
				note = acceptedNote(l, &cur)
			}
		case result.undelivered != nil:
			note = i18n.T(l, "assistant-reports.accept_decided_not_sent", i18n.Args{"error": decisionNotDeliveredReason(result.undelivered, l)})
		}
	} else {
		if st := s.todoDB(); st != nil {
			row.ID, row.CreatedAt = "dec_"+randomHex(8), decisionNow()
			if ok, err := s.insertDecision(ctx, st, row); err != nil {
				s.logf("task %s: acceptance decision: %v", id, err)
			} else if ok {
				s.decisionsChanged(ctx, id, row.CreatedAt)
			}
		}
		var err error
		if !rerouted {
			_, err = s.relayToTask(ctx, t.Origin, id, msg, text, nil)
		} else if ask.IsDecision() {
			err = s.userDecided(ctx, id, ask.AskedAt)
		}
		if err == nil {
			err = s.answeredInWords(ctx, id, ask.AskedAt)
		}
		if err != nil {
			s.logf("task %s: acceptance answer: %v", id, err)
			note = i18n.T(l, "assistant-reports.accept_not_sent", i18n.Args{"error": decisionNotDeliveredReason(err, l)})
		}
	}
	s.chat().Note(ctx, larkhost.Target{}, messageID, acceptlanding.MediaDropped(l, note, media))
	return true
}

// resumeUserCheckFeedbackRound recovers one persisted owner feedback round: reopen the task, apply the pipeline rework under the round's operation key (or recognize it already applied), then append its feed item once.
func (s *Service) resumeUserCheckFeedbackRound(ctx context.Context, t Todo, conversation string, round acceptfeedback.Round) (assistantwire.FeedItem, error) {
	key := acceptfeedback.Key(t.ID, round.AskedAt)
	rerouted, err := s.preflightUserCheckFeedbackPipelineRequest(ctx, t, round.Text, key, round.At)
	if err != nil {
		return assistantwire.FeedItem{}, err
	}
	if !rerouted {
		return assistantwire.FeedItem{}, errors.New("the collaboration pipeline changed while reopening the user_check task; the feedback was not sent")
	}
	if err := s.reopenTodo(ctx, t.ID); err != nil {
		return assistantwire.FeedItem{}, err
	}
	cur := t
	if latest, ok := s.todoNow(t.ID); ok {
		cur = latest
	}
	res, err := s.syncRolePipelineTaskReviewRequest(ctx, cur, todobook.ReviewRework, round.Text, nil, key, round.At)
	if err != nil {
		return assistantwire.FeedItem{}, err
	}
	if !res.Rerouted {
		return assistantwire.FeedItem{}, errors.New("the collaboration pipeline changed while reopening the user_check task; the feedback was not sent")
	}
	return s.appendUserCheckFeedbackFeedOnce(ctx, conversation, t.ID, round, key)
}

func (s *Service) appendUserCheckFeedbackFeedOnce(ctx context.Context, conversation, todoID string, round acceptfeedback.Round, key string) (assistantwire.FeedItem, error) {
	if conversation == "" {
		return assistantwire.FeedItem{}, nil
	}
	body := acceptfeedback.Body(round)
	raw, err := json.Marshal(body)
	if err != nil {
		return assistantwire.FeedItem{}, err
	}
	id := acceptfeedback.FeedID(key)
	it, fresh, err := s.appendFeedItem(ctx, id, true, conversation, feedRouted, todoID, body, round.At)
	if err != nil {
		return assistantwire.FeedItem{}, err
	}
	if fresh {
		return it, nil
	}
	if have, _ := s.feedItem(ctx, id); have != nil {
		return *have, nil
	}
	return assistantwire.FeedItem{ID: id, Conversation: conversation, At: round.At.UTC(), Kind: feedRouted, Ref: todoID, Body: raw}, nil
}

// answeredInWords ends the round asked at once the owner's words reached the task.
func (s *Service) answeredInWords(ctx context.Context, id string, askedAt time.Time) error {
	ended, decision, err := s.accept.AnsweredInWords(ctx, id, askedAt)
	if ended {
		s.askChanged(ctx) // answered: no longer held for a briefing
	}
	if decision {
		s.todoPushOver(id) // answered: its next push may ring
	}
	return err
}

// acceptResult is what came of one accept operation. The zero value means the round was not taken. undelivered is
// non-nil only for a decision that was recorded and handed to its supervisor because no Agent could receive it.
type acceptResult struct {
	taken             bool
	undelivered       error
	supervisorHandled bool
	delivery          string         // "pending" when the answer is durable but Agent delivery is not confirmed
	stillRunning      *taskCloseWork // the owner's Pass closed it while its Agent ran this (#25811)
}

func acceptSucceeded() acceptResult { return acceptResult{taken: true} }

// decisionNotDelivered finishes a recorded decision whose Agent could not take it. The supervisor gets one handoff per ask round; the hub does not resend it. The caller owns the decision row and the ask's answered marker.
func (s *Service) decisionNotDelivered(ctx context.Context, id string, askedAt time.Time, choice string, cause error) (acceptResult, error) {
	if err := s.userDecided(ctx, id, askedAt); err != nil {
		return acceptResult{}, err
	}
	if !s.handUndeliveredDecision(ctx, id, askedAt, choice, cause) {
		return acceptResult{}, acceptance.ErrStore
	}
	return acceptResult{taken: true, undelivered: cause}, nil
}

// handUndeliveredDecision tells task id's supervisor to pass on the owner's decision choice on round askedAt, which
// did not reach the Agent, or was not seen to (cause: why).
func (s *Service) handUndeliveredDecision(ctx context.Context, id string, askedAt time.Time, choice string, cause error, hasImages ...bool) bool {
	l := s.botLang(ctx)
	g := superviseSignal{Todo: id, Kind: sigIdle, Key: supervisequeue.DecisionHandoffKey(askedAt), Handoff: true,
		Detail: i18n.T(l, agentdelivery.HandoffText(cause), i18n.Args{"decision": clip(oneLine(choice), 200), "error": decisionNotDeliveredReason(cause, l)})}
	if len(hasImages) > 0 && hasImages[0] {
		g.DecisionImageAskKey = taskapp.DecisionReplyAskKey(askedAt)
	} else if a, _ := s.storedDecisionAnswer(ctx, id, askedAt.Format(timeKeyLayout)); a != nil && a.Answer != nil && a.Answer.ImageCount > 0 {
		g.DecisionImageAskKey = taskapp.DecisionReplyAskKey(askedAt)
	}
	return s.queueHandoff(ctx, g)
}

// queueHandoff reports that the supervisor was told of g, will be told of it, also after a restart, or is not to be.
func (s *Service) queueHandoff(ctx context.Context, g superviseSignal) bool {
	return s.handoffSuppressedOrTold(ctx, g) || s.signalReplacing(nil, g) ||
		s.store() != nil && s.supervisePendingDurably([]superviseSignal{g}) || s.handoffSuppressedOrTold(ctx, g)
}

// withdrawDecisionHandoff takes back an unconfirmed answer handed to the supervisor: its Agent has it after all. One
// the supervisor was told of already is followed by a word saying so. False: it could not be saved, try again later.
func (s *Service) withdrawDecisionHandoff(ctx context.Context, id string, askedAt time.Time, choice string) bool {
	g := superviseSignal{Todo: id, Kind: sigIdle, Key: supervisequeue.DecisionHandoffKey(askedAt), Handoff: true}
	if !s.handoffSuppressedOrTold(ctx, g) {
		return s.retractSuperviseSignal(g)
	}
	g.Key += "|arrived"
	g.Detail = i18n.T(s.botLang(ctx), "assistant-reports.decision_arrived_late", i18n.Args{"decision": clip(oneLine(choice), 200)})
	return s.queueHandoff(ctx, g)
}

func (s *Service) handoffSuppressedOrTold(ctx context.Context, g superviseSignal) bool {
	t, known := s.todoNow(g.Todo)
	if !s.supervisionAllowed(ctx, g) || known && s.reporterStopped(ctx, t.Origin) {
		return true
	}
	b := &s.supervise
	b.mu.Lock()
	told := b.sent[g.id()] == g.Key || b.taken[g.id()] == g.Key
	b.mu.Unlock()
	if told {
		return true
	}
	st := s.store()
	if st == nil {
		return false
	}
	var history map[string]superviseFingerprint
	key, hash := supervisequeue.HandoffFingerprint(g.Todo, g.Kind, g.Key)
	ok, err := st.Setting(ctx, superviseDedupKey, &history)
	return err == nil && ok && history[key].Key == "" && history[key].Hash == hash
}

// acceptTry marks task id verified; result.taken is false when already handled, never asked, or asked before the latest card-less ask (NoCard) can be accepted too, from the web app. card is the message pressed ("" from a reply, which CardTask already matched, from the web app, or when Feishu does not say): a card that is not this round's (an earlier round's, once the next one has its own) accepts nothing (#4853). A decision (a conclusion that needs the owner) is accepted by taking the option it recommends, which goes to the task's agent (takeRecommendation); one with nothing recommended, or no longer waiting, takes nothing. The error is a decision's whose recommendation did not reach the task's agent, or acceptance.ErrStore when the asks cannot be read or the acceptance cannot be saved: either way nothing was taken, the ask still waits, and the owner can try again.
func (s *Service) acceptTry(ctx context.Context, id, card string) (acceptResult, error) {
	return s.acceptTryAs(ctx, id, card, false)
}

// acceptTryAs is acceptTry; byDefault: nobody answered decision id by its deadline and the hub takes its recommendation (sweepTaskDeadlines), which only a reversible decision past its deadline allows.
func (s *Service) acceptTryAs(ctx context.Context, id, card string, byDefault bool) (acceptResult, error) {
	turn := s.accept.BeginTurn(id)
	defer turn.End()
	return s.acceptTryAsDismissalLocked(ctx, id, card, time.Time{}, byDefault)
}

// acceptTryAsDismissalLocked holds only this task's action lock across its send, not the book mutex.
func (s *Service) acceptTryAsDismissalLocked(ctx context.Context, id, card string, askedAt time.Time, byDefault bool) (acceptResult, error) {
	result, err := s.applyAcceptanceLocked(ctx, id, card, askedAt, byDefault)
	if errors.Is(err, db.ErrTodoDeliveryChanged) || errors.Is(err, db.ErrTodoRepositoryRevision) {
		if retryErr := s.requestAcceptanceRecheck(ctx, id); retryErr != nil {
			return acceptResult{}, fmt.Errorf("%w: request acceptance recheck: %v", acceptance.ErrStore, retryErr)
		}
	}
	return result, err
}
func (s *Service) applyAcceptanceLocked(ctx context.Context, id, card string, askedAt time.Time, byDefault bool) (acceptResult, error) {
	if !byDefault && !askedAt.IsZero() {
		if result, found, err := s.replayDecisionAnswer(ctx, id, askedAt.Format(timeKeyLayout), ""); found {
			return result, err
		}
	}
	t, _, loadErr := s.todo(ctx, id)
	if loadErr != nil {
		return acceptResult{}, fmt.Errorf("%w: %w", acceptance.ErrStore, loadErr)
	}
	if byDefault { // Hidden is not answered: no default is taken for a dismissed round
		if dismissed, err := s.dismissals.Dismissed(ctx, t.ID, currentDecisionReview(t)); err != nil || dismissed {
			return acceptResult{}, err
		}
	}
	// A finding can refer to another card from the same acceptance book.
	var findingErr error
	if t.Supervision != nil && (t.Supervision.State == todobook.ReviewUserCheck ||
		t.Supervision.State == todobook.ReviewAccepted && t.DoneAt != nil && !t.StageVerified) {
		findingErr = s.investigationCloseError(ctx, t)
	}
	a, ok, err := s.accept.Passable(ctx, id, askedAt, card, byDefault, taskFacts(t))
	if err != nil || !ok {
		return acceptResult{}, err
	}
	verifying := func() bool {
		return t.Supervision != nil && (t.Supervision.State == todobook.ReviewUserCheck || a.PassPending(taskFacts(t)))
	}
	ownerCheck := func() bool { return verifying() && !a.Conclusion } // the owner's Pass is what accepts the task
	deliverable := func() *TaskReview {                               // the delivery the Pass is for; nil: it cannot be passed as it is
		if r := todobook.OwnerDeliveryReview(t.Supervision); r != nil && !r.Cannot && a.Outcome != acceptance.OutcomeCannot && r.DeliveryRecheck == nil {
			return r
		}
		return nil
	}
	var delivery *reviewDelivery
	if ownerCheck() && t.DoneAt == nil {
		review := deliverable()
		if review == nil {
			return acceptResult{}, db.ErrTodoDeliveryChanged
		}
		if delivery, err = s.resolveOwnerPassDelivery(ctx, t, review.VerifiedDelivery); err != nil {
			return acceptResult{}, err
		}
		t, _ = s.todoNow(id)
		if a, ok, err = s.accept.Passable(ctx, id, a.AskedAt, card, byDefault, taskFacts(t)); err != nil || !ok {
			return acceptResult{}, err
		}
		if ownerCheck() && t.DoneAt == nil {
			if now := deliverable(); now == nil || !now.At.Equal(review.At) {
				return acceptResult{}, db.ErrTodoDeliveryChanged
			}
		}
	}
	if findingErr != nil && ownerCheck() {
		if !byDefault {
			s.notifySupervisorInvestigationReviewBlocked(ctx, t, findingErr)
		}
		return acceptResult{}, findingErr
	}
	if a.OutsideID != "" {
		return s.answerOutside(ctx, id, a.AskedAt.UTC().Format(timeKeyLayout), assistantwire.OutsideDecisionAnswer{Option: a.Recommend}, byDefault)
	}
	if a.IsDecision() {
		if err := s.checkDecisionID(ctx, id, a); err != nil {
			return acceptResult{}, err
		}
	}
	if manualTerminalRecommendation(&a, t.Agents) {
		return acceptResult{}, i18n.Err("assistant-reports.manual_terminal_resume")
	}
	if a.IsDecision() && a.IsFindingDrop() {
		if t.ID == "" {
			return acceptResult{}, db.ErrTodoNotFound
		}
		leadsTo := ""
		if option := slices.IndexFunc(a.Options, func(o DecisionOption) bool { return o.Label == a.Recommend }); option >= 0 {
			leadsTo = fullOptionLeadsTo(&a, option)
		}
		return s.settleFindingDrop(ctx, t, &a, a.Recommend, leadsTo, false)
	}
	if a.PassPending(taskFacts(t)) {
		// The accepted ask already records the owner's approval. Recovery may
		// finish its partial write without issuing a second confirmation.
		ctx = context.WithValue(ctx, ownerCloseKey{}, ownerCloseConfirmation{todo: t.ID, reopened: t.ReopenedAt, recovering: true})
	} else if verifying() && s.unconfirmedTaskClose(ctx, t) != nil {
		return acceptResult{}, errCloseNotConfirmed
	}
	completeDismissal := func() {}
	if !byDefault {
		if completeDismissal, err = s.dismissals.Answering(ctx, t.ID, currentDecisionReview(t)); err != nil {
			return acceptResult{}, err
		}
	}
	if a.IsDecision() {
		return s.takeDecision(ctx, id, t, a, byDefault, completeDismissal)
	}
	return s.passRound(ctx, id, t, a, ownerCheck(), delivery, completeDismissal)
}

// takeDecision sends the recommendation of decision a of task id (t, as last read) and ends it once that is on its way. The decision stays
// visible while it is sent, so that clients never fall back to legacy missing-options copy during a slow delivery.
func (s *Service) takeDecision(ctx context.Context, id string, t Todo, a acceptance.Ask, byDefault bool, completeDismissal func()) (acceptResult, error) {
	asked := a.AskedAt
	a, ok, err := s.accept.Take(ctx, id, asked, byDefault, taskFacts(t))
	if err != nil || !ok {
		return acceptResult{}, err
	}
	result, decisionID, err := s.takeRecommendation(ctx, id, a)
	if err != nil {
		// Not taken after all: the ask stays open for the owner to retry, without a default if it may be with the Agent.
		if byDefault || writeDelivered(err) != "none" && s.accept.AnsweredElsewhere(ctx, id, asked) {
			s.askChanged(ctx)
		}
		return acceptResult{}, err
	}
	// Ordinary decisions already have a saved answer receipt. A recurring
	// check needs its answer saved here before it can authorize a follow-up.
	idx := slices.IndexFunc(a.Options, func(o DecisionOption) bool { return o.Label == a.Recommend })
	var taken acceptance.Ask
	if a.Check != "" && !a.ByDefault && optionFollowUpMessage(&a, idx) != nil {
		taken, err = s.accept.EndAnswered(ctx, id, asked, "", "", "", nil)
		if err != nil {
			return acceptResult{}, err
		}
	} else {
		taken, ok = s.accept.Taken(ctx, id, asked, byDefault)
	}
	if ok {
		s.issueCompositeOneShot(ctx, t, &a, idx, decisionID)
		a = taken
	}
	s.askChanged(ctx)
	s.todoPushOver(id) // taken: its next push may ring
	completeDismissal()
	s.updateAskCards(ctx, id, a)
	return result, nil
}

// passRound accepts round a of task id, which is no decision and whose to-do t may be gone, and does what follows: for one the owner was to verify
// (ownerCheck) the task closes on delivery, or its round waits again.
func (s *Service) passRound(ctx context.Context, id string, t Todo, a acceptance.Ask, ownerCheck bool, delivery *reviewDelivery, completeDismissal func()) (acceptResult, error) {
	before := a.AcceptedAt // before: set when an interrupted Pass is followed through
	a, ok, err := s.accept.Pass(ctx, id, a.AskedAt, taskFacts(t))
	if err != nil || !ok {
		return acceptResult{}, err
	}
	s.askChanged(ctx) // it no longer waits
	if a.Conclusion {
		// Seen: the review already closed the task and told where it came from; "verified" is for deployed work.
		completeDismissal()
		s.updateAskCards(ctx, id, a)
		return acceptSucceeded(), nil
	}
	if ownerCheck {
		closed := false
		if t.DoneAt == nil {
			close := &taskReviewClose{reason: acceptedNote(s.botLang(ctx), &a), accepted: true,
				expected: reviewDeliveryGuard(delivery, db.TodoReviewGuard{OwnerPassAt: &a.AskedAt})}
			err := s.checkLocalDelivery(ctx, id, delivery)
			if err == nil {
				var row *db.TodoRow
				row, err = s.commitReviewedTodo(ctx, id, close, nil, true)
				closed = row != nil
			}
			if err != nil {
				s.logf("task %s: owner verification: commit reviewed todo: %v", id, err)
				s.accept.TakePassBack(ctx, id, a.AskedAt, before)
				s.askChanged(ctx)
				if isInvestigationGuardError(err) {
					if cur, ok := s.todoNow(id); ok {
						s.notifySupervisorInvestigationReviewBlocked(ctx, cur, err)
					}
					return acceptResult{}, err
				}
				return acceptResult{}, fmt.Errorf("%w: %w", acceptance.ErrStore, err)
			}
		} else if cur, ok := s.todoNow(id); ok {
			if err := s.investigationCloseError(ctx, cur); err != nil {
				if before.IsZero() {
					s.accept.TakePassBack(ctx, id, a.AskedAt, before)
					s.askChanged(ctx)
				}
				return acceptResult{}, err
			}
		}
		v, changed, err := s.updateSupervision(ctx, id, func(v *Supervision) bool {
			if v.State != todobook.ReviewUserCheck {
				return false
			}
			v.State = todobook.ReviewAccepted
			return true
		})
		if err != nil {
			s.logf("task %s: owner verification: %v", id, err)
			return acceptResult{}, fmt.Errorf("%w: %w", acceptance.ErrStore, err)
		}
		if cur, ok := s.todoNow(id); ok {
			if pipelineErr := s.syncOwnerPassPipeline(ctx, cur); pipelineErr != nil {
				s.logf("task %s: owner Pass collaboration pipeline: %v", id, pipelineErr)
				s.askChanged(ctx)
				return acceptResult{}, fmt.Errorf("%w: %w", acceptance.ErrStore, pipelineErr)
			}
		}
		if closed || changed {
			s.taskReviewed(ctx, v.Supervisor, id, todobook.ReviewAccepted, "", v)
			// The owner's Pass is the acceptance task_review(user_check) deferred: the terminal cleanup the owner
			// opted into at Start follows it, under the same checks as a direct acceptance (#16948).
			s.goFinishTaskTerminal(ctx, t)
		}
	}
	completeDismissal()
	if !ownerCheck || !t.StageVerified {
		s.taskVerified(ctx, id, a)
	}
	return acceptSucceeded(), nil
}

// syncOwnerPassPipeline completes an owner Pass's collaboration pipeline and returns any save failure, so the owner is never told the Pass succeeded before the pipeline accepted it. A retry of the same acceptance round reruns this idempotently.
func (s *Service) syncOwnerPassPipeline(ctx context.Context, t Todo) error {
	if !s.rolePipelineOn(ctx) {
		return nil
	}
	_, err := s.syncRolePipelineTaskReviewRequest(ctx, t, todobook.ReviewAccepted, "", nil, "", time.Now().UTC())
	return err
}

// taskVerified is what follows deployed task id's "Please verify" a passed (by the owner or its supervisor): the task is verified, its todo's chat thread and where the request came from hear it, and its cards say so.
func (s *Service) taskVerified(ctx context.Context, id string, a acceptance.Ask) {
	s.setTaskStageKind(ctx, id, "verify", "", "", true)
	s.postThreadEvent(ctx, id, "", "", larkhost.ThreadEvent{Kind: larkhost.ThreadTodoAccepted}) // and the todo's chat thread
	s.sourceReportSoon(id, sourceReportWait)                                                    // and where the request came from (todo_source.go)
	s.updateAskCards(ctx, id, a)
}

// redrawAskCards draws the cards of task id's round again as the round stands now.
func (s *Service) redrawAskCards(ctx context.Context, id string) {
	if a, ok := s.accept.Ask(id); ok {
		s.updateAskCards(ctx, id, a)
	}
}

// updateAskCards redraws every card of task id's ask a as it is now and reports any failed update.
func (s *Service) updateAskCards(ctx context.Context, id string, a acceptance.Ask) error {
	t, ok := s.todoNow(id)
	if !ok {
		return db.ErrTodoNotFound
	}
	var errs []error
	for _, mid := range a.Messages {
		if err := s.chat().UpdateCard(ctx, mid, s.acceptCard(ctx, t, a, false)); err != nil {
			s.logf("task %s: acceptance card: %v", id, err)
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
