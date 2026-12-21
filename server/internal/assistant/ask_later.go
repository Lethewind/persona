package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/decisionbrief"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
	"slices"
	"strings"
	"time"
)

// ask_user without holding the turn (#4928, docs/assistant/assistant.md "Asking without holding the turn"). With
const askLaterKey = askround.AskLaterKey
const askLaterMax = askround.AskLaterMax

type askLater = askround.AskLater

// askLaterStart puts ix up without waiting for its answer: its record first (a card whose answer could reach nobody
func (s *Service) askLaterStart(ctx context.Context, ix proto.Interaction) (string, error) {
	// Decision rights live in ToolInput; publication and restart use the same source classifier.
	ix.Resumable = true // it outlives a manager restart and its node's connection: no call waits on it
	ix = s.ownCard(ctx, ix)
	s.loadAskLater(ctx) // the ones a manager before this one left go back first: this read must not stand in for theirs
	b := &s.askLaters
	b.Lock()
	if !s.loadAskLaterLocked(ctx) {
		b.Unlock()
		return "", errors.New("the question could not be kept, so it was not asked; ask again, or without wait false")
	}
	full, err := askround.Add(ctx, s, b, askround.AskLater{Interaction: ix})
	if full {
		n := len(b.List())
		b.Unlock()
		return "", fmt.Errorf("not asked: %d questions asked with wait false still wait for the user (at most %d)", n, askround.AskLaterMax)
	}
	if err != nil {
		b.Unlock()
		return "", fmt.Errorf("the question could not be kept (%v), so it was not asked; ask again, or without wait false", err)
	}
	b.Unlock()
	s.questions.mu.Lock()
	if s.questions.m == nil {
		s.questions.m = map[string]*question{}
	}
	s.questions.m[ix.ID] = &question{ix: ix, later: true}
	s.questions.mu.Unlock()
	s.publish(context.WithoutCancel(ctx))
	s.logf("ask_user %s: asked without waiting (%s)", ix.ID, short(ix.SessionID))
	return prompts.RenderQuestionAskedLater(prompts.QuestionAskedLater{ID: ix.ID, Until: ix.ExpiresAt.In(s.location(ctx)).Format("01-02 15:04")}), nil
}

// loadAskLater puts the questions asked without waiting that the last manager left back among the questions out, once
func (s *Service) loadAskLater(ctx context.Context) {
	b := &s.askLaters
	b.Lock()
	defer b.Unlock()
	if b.Restored() || !s.loadAskLaterLocked(ctx) {
		return
	}
	b.MarkRestored()
	s.questions.mu.Lock()
	defer s.questions.mu.Unlock()
	for _, a := range b.List() {
		if s.questions.m == nil {
			s.questions.m = map[string]*question{}
		}
		if s.questions.m[a.Interaction.ID] == nil {
			s.questions.cards.Restore(a.Interaction.ID, decisionbrief.AskIntent(a.Interaction))
			s.questions.m[a.Interaction.ID] = &question{ix: a.Interaction, later: true}
		}
	}
}

// loadAskLaterLocked reads the records once (askround.Load); s.askLaters's lock is held.
func (s *Service) loadAskLaterLocked(ctx context.Context) bool {
	return askround.Load(ctx, s, &s.askLaters)
}

// saveAskLaterLocked writes the records (askround.Save); s.askLaters's lock is held.
func (s *Service) saveAskLaterLocked(ctx context.Context) error {
	return askround.Save(ctx, s, &s.askLaters)
}

// askLaterSpoke notes that the owner wrote in session while its questions asked without waiting were up (UserSpoke).
func (s *Service) askLaterSpoke(ctx context.Context, session string) {
	if session == "" {
		return
	}
	b := &s.askLaters
	b.Lock()
	defer b.Unlock()
	if !s.loadAskLaterLocked(ctx) {
		return
	}
	if !askround.Spoke(b, session, time.Now().UTC()) {
		return
	}
	if err := s.saveAskLaterLocked(context.WithoutCancel(ctx)); err != nil {
		s.logf("ask_user without waiting: keep that the user wrote in %s: %v", short(session), err) // kept in memory
	}
}

// askLaterSpokeOf: the owner wrote in the asking conversation while the question asked without waiting on card id
func (s *Service) askLaterSpokeOf(id string) bool {
	b := &s.askLaters
	b.Lock()
	defer b.Unlock()
	return askround.SpokeOf(b, id)
}

// askLaterEnded takes r, the end of q's card (a question asked without waiting), and tells the conversation that
func (s *Service) askLaterEnded(ctx context.Context, q *question, r proto.Resolution) error {
	ix := q.ix
	s.questions.mu.Lock()
	if q.telling || s.questions.m[ix.ID] != q {
		s.questions.mu.Unlock()
		return nil // being told, or told already
	}
	q.telling = true
	s.questions.mu.Unlock()
	told := false
	defer func() {
		s.questions.mu.Lock()
		q.telling = false
		if told {
			status := endStatus(r)
			if s.askLaterExpired(ix, r) {
				status = "expired"
				s.autopull.ObserveCard(ix, status, r)
			}
			s.questions.recordTerminalLocked(ix, status, "")
			delete(s.questions.m, ix.ID)
		}
		s.questions.mu.Unlock()
		if told {
			s.publish(context.WithoutCancel(ctx))
		}
	}()
	ctx = context.WithoutCancel(ctx)
	if err := s.recordParkWatchPermission(ctx, ix, r); err != nil {
		return err
	}
	text, ok := s.askLaterMessage(ctx, ix, r)
	if !ok {
		return errors.New("the question's record can't be read or written")
	}
	a := askTodo{TodoID: wireids.TodoID(ix.ID), MachineID: wireids.MachineID(ix.MachineID), SessionID: wireids.SessionID(ix.SessionID)}
	title := "提问「" + clip(oneLine(questionLine(ix)), 40) + "」" // i18n-ignore: a label of the relay queue, as a task notice's
	// The owner's answer goes in though they are talking in the conversation (relayMsg.Owner); a card that closed or
	answered := len(r.Answers) > 0 && r.Outcome() == proto.OutcomeAnswered
	msg := relayMsg{From: ix.ID, FromTitle: title, Tool: askAnswerTool, Text: text, At: time.Now().UTC(), Owner: answered}
	if answered {
		msg.CardQuestion, msg.CardAnswer = cardpolicy.AskAnswerSummary(ix, r)
	}
	if err := s.relayToAskerMsg(ctx, a, msg); err != nil {
		if time.Since(ix.ExpiresAt) < askround.AskLaterKeep {
			return err
		}
		s.logf("ask_user %s: how it ended goes nowhere (%v) and its card's time is long up: dropped", ix.ID, err)
	}
	told = true
	b := &s.askLaters
	b.Lock()
	_, _ = askround.Forget(ctx, s, b, ix.ID) // a later manager finds the card ended and tells it again if this write failed
	b.Unlock()
	return nil
}

// askLaterMessage is the message for r, the end of ix's card: the one kept when the card ended before, else made now
func (s *Service) askLaterMessage(ctx context.Context, ix proto.Interaction, r proto.Resolution) (string, bool) {
	b := &s.askLaters
	find := func() int {
		return slices.IndexFunc(b.List(), func(a askround.AskLater) bool { return a.Interaction.ID == ix.ID })
	}
	b.Lock()
	if !s.loadAskLaterLocked(ctx) {
		b.Unlock()
		return "", false
	}
	if i := find(); i >= 0 && b.List()[i].Message != "" {
		defer b.Unlock()
		return b.List()[i].Message, true
	}
	b.Unlock()
	text := s.renderAskLater(ctx, ix, r)
	b.Lock()
	defer b.Unlock()
	i := find()
	if i < 0 { // a manager without its record (no store): told from memory
		return text, true
	}
	b.List()[i].Message, b.List()[i].EndedAt = text, time.Now().UTC()
	if err := s.saveAskLaterLocked(ctx); err != nil {
		s.logf("ask_user %s: keep how it ended: %v", ix.ID, err)
		b.List()[i].Message, b.List()[i].EndedAt = "", time.Time{}
		return "", false
	}
	return text, true
}

// renderAskLater writes the message for r, the end of ix's card.
func (s *Service) renderAskLater(ctx context.Context, ix proto.Interaction, r proto.Resolution) string {
	m := prompts.AskLater{Internal: questionOwnerSource(ix) == "", When: ix.CreatedAt.In(s.location(ctx)).Format("01-02 15:04")}
	if ix.ToolName == "park_watch" && ix.Kind == proto.IxPermission {
		m.Questions = []string{ix.Summary}
		switch {
		case r.UserAllowed() || r.UserDenied():
			m.Internal = false // the owner decided it, whoever saw it first
			m.Answers = []prompts.AskTodoChoice{{Question: ix.Summary, Choice: r.Outcome()}}
		case r.AnsweredBy == proto.AnsweredByAssistant && r.Allow != nil && !r.Late && !r.Dismiss && !r.Cancel:
			// The internal reviewer's own decision (park_watch_route.go), never the owner's.
			choice := proto.OutcomeDeclined
			if *r.Allow {
				choice = proto.OutcomeAllowed
			}
			if why := clip(oneLine(cmp.Or(r.Message, r.Reason)), 200); why != "" {
				choice += " — " + why
			}
			m.Internal = true
			m.Answers = []prompts.AskTodoChoice{{Question: ix.Summary, Choice: choice}}
		}
		return prompts.RenderAskLater(m)
	}
	for _, q := range ix.Questions {
		m.Questions = append(m.Questions, contextText(q.Question))
	}
	switch {
	case r.Cancel:
	case !r.Dismiss && !r.Late && len(r.Answers) > 0:
		m.Internal = r.Outcome() != proto.OutcomeAnswered
		for _, q := range ix.Questions {
			if ans, ok := r.Answers[q.Question]; ok {
				m.Answers = append(m.Answers, prompts.AskTodoChoice{Question: contextText(q.Question), Choice: contextText(ans)})
			}
		}
		m.Missing = len(m.Answers) < len(ix.Questions)
	case s.askLaterExpired(ix, r) && questionOwnerSource(ix) == "":
		// An internal timeout cannot manufacture an owner decision or take a default.
	case s.askLaterExpired(ix, r) && s.askLaterSpokeOf(ix.ID):
		// The owner wrote in the conversation while the card was up, which may have been their answer (a waiting
		m.Spoke = true
		s.logf("ask_user %s: ran out unanswered after the user wrote in the conversation: no to-do", ix.ID)
	case s.askLaterExpired(ix, r):
		t, err := s.askExpired(ctx, ix)
		if err != nil {
			s.logf("ask_user %s: expired, and no to-do could be made: %v", ix.ID, err)
			break // told as closed unanswered
		}
		d, _ := askDeadlineOf(ix)
		m.Expired = strings.TrimSpace(s.askExpiredResult(ctx, ix, t, d))
	}
	return prompts.RenderAskLater(m)
}

// askLaterExpired: r, the end of ix (asked without waiting), is its card expiring unanswered. As a waiting question's
func (s *Service) askLaterExpired(ix proto.Interaction, r proto.Resolution) bool {
	if s.askExpiredResolution(ix, r) {
		return true
	}
	return r.Dismiss && r.Reason == "" && r.AnsweredBy == "" && len(r.Answers) == 0 && !time.Now().Before(ix.ExpiresAt)
}
