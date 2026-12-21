package assistant

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// An ask_user nobody answers becomes a to-do (#1617, docs/assistant/todos.md "Questions nobody answered"). When a card of
// the assistant's ask_user expires unanswered (only then: not a dismiss, not "replied in the chat", not the conversation
// stopping), the assistant opens a to-do for it: the question its title, the options and when and where it was asked its
// notes, no Agent and no origin: it is no task of the asking conversation (an origin is what makes a to-do one, for the
// hub and the apps alike, #1852, #1909); that conversation is in its record. It waits for the owner's call in the to-do
// list, the live snapshot and the next briefing's "Can wait" rows (later.go). The first decision the owner records on it (the apps' decision
// form, or a reply in the topic it is bound to) goes back to the asking conversation as a new message, and the to-do
// closes; closing it (or deleting it) without one tells the conversation, once, that the question was dropped.
//
// Its id is made from the card's (askTodoID), so the same card never makes two, across a restart or two assistants on
// one store. What the message needs (who asked, when, what) and whether it was told are kept in the assistant's settings
// (askTodosKey), not on the to-do: no new column.

const (
	askAnswerTool  = "ask_answer"
	askTitleRunes  = 200
	askSnapshotMax = 8
	askTodosKey    = askround.Key
)

type askTodo = askround.AskTodo
type askTodoBook = askround.AskTodoBook

func askTodoID(ix proto.Interaction) string { return askround.ID(ix) }
func isAskTodo(id string) bool              { return askround.IsAskTodo(id) }

// askExpiredResolution: r, the end of ask_user ix, is its card expiring unanswered (askround.ExpiredResolution owns it).
func (s *Service) askExpiredResolution(ix proto.Interaction, r proto.Resolution) bool {
	return askround.ExpiredResolution(ix, r, s.fleetOn(), time.Now())
}

// ownQuestionExpired: the assistant's question ix ended unanswered because its card expired (askround.QuestionExpired
// owns it; its history is read here).
func (s *Service) ownQuestionExpired(ix proto.Interaction) bool {
	if ix.ToolName != "ask_user" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), historyTimeout)
	defer cancel()
	return askround.QuestionExpired(ix, s.interactionOutcome(ctx, ix.ID), time.Now())
}

// askExpired opens the to-do ask_user ix becomes now that its card expired (or finds the one it became already).
func (s *Service) askExpired(ctx context.Context, ix proto.Interaction) (Todo, error) {
	s.autopull.ObserveCard(ix, "expired", proto.Resolution{})
	return s.questionTodo(ctx, ix, prompts.AskTodoNotes(s.lang(ctx), s.location(ctx), ix))
}

func (s *Service) questionTodo(ctx context.Context, ix proto.Interaction, notes string) (Todo, error) {
	b := &s.askTodos
	b.LockCreation()
	defer b.UnlockCreation()
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return Todo{}, err
	}
	id := askTodoID(ix)
	questions := askround.Questions(ix)
	var deadline *askround.Deadline
	if d, ok := askDeadlineOf(ix); ok {
		deadline = &d
	}
	rec := askround.TodoRecord(ix, questions, questionOwnerSource(ix), deadline)
	if err := s.keepAskTodo(ctx, rec); err != nil {
		return Todo{}, fmt.Errorf("keep its record: %w", err) // a to-do whose answer could go nowhere after a restart is not made
	}
	if t, ok := s.todoNow(id); ok {
		return t, nil
	}
	title := clip(oneLine(questions[0]), askTitleRunes)
	t, err := s.insertTodo(ctx, db.TodoRow{ID: id, Title: title, Notes: notes, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
		LifecycleProtected: rec.Protected || rec.ProtectedBy(ix)}) // no origin: it is no task
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" { // another assistant on the store made it a moment ago
		return Todo{ID: id, Title: title}, nil
	}
	if err != nil {
		return Todo{}, err
	}
	if s.briefingOn() {
		if _, queued, _ := s.laterQueue(ctx, id, ix.MachineID, ix.SessionID, prompts.QuestionLine(ix), time.Now()); !queued {
			s.logf("ask_user %s: to-do %s is not in the briefing's queue (it is full or can't be written)", ix.ID, id)
		}
	}
	s.logf("ask_user %s: now to-do %s", ix.ID, id)
	return t, nil
}

// ---- the records ----

// loadAskTodosLocked reads the records once (askround.LoadAskTodos); s.askTodos's lock is held. A failed read leaves
// them unloaded, and the next call tries again.
func (s *Service) loadAskTodosLocked(ctx context.Context) bool {
	return askround.LoadAskTodos(ctx, s, &s.askTodos)
}

// saveAskTodosLocked writes the records (askround.SaveAskTodos); s.askTodos's lock is held.
func (s *Service) saveAskTodosLocked(ctx context.Context) error {
	return askround.SaveAskTodos(ctx, s, &s.askTodos)
}

// keepAskTodo records rec unless its to-do has a record already.
func (s *Service) keepAskTodo(ctx context.Context, rec askTodo) error {
	return askround.KeepAskTodoRecord(ctx, s, &s.askTodos, rec)
}

// askTodoOf is the record of to-do id when it came from a question.
func (s *Service) askTodoOf(ctx context.Context, id string) (askTodo, bool) {
	return askround.FindAskTodoRecord(ctx, s, &s.askTodos, id)
}

// claimAskTodo claims the telling of to-do id's question (answered: the owner's call, else that it was dropped), written
// before it is told; false when it is no such to-do, it was answered (or an answer is being sent), or, for a drop, that
// was told already.
func (s *Service) claimAskTodo(ctx context.Context, id string, answered bool) (askTodo, bool) {
	a, claimed, _ := s.claimAskTodoChecked(ctx, id, answered, false)
	return a, claimed
}

// An inline answer must distinguish an unwritten claim (retry) from a question already answered or dropped.
// The manual decision and topic paths allow an answer after the owner explicitly reopens a dropped to-do.
func (s *Service) claimAskTodoChecked(ctx context.Context, id string, answered, inline bool) (askTodo, bool, error) {
	if !isAskTodo(id) {
		return askTodo{}, false, nil
	}
	// snapshotStale: the turn the answer starts must not read "still waiting for the user's call".
	prev, claimed, err := askround.Claim(ctx, s, &s.askTodos, id, answered, inline, s.readClaimRun, s.snapshotStale, s.directionTreeSoon)
	if errors.Is(err, askround.ErrUnreadable) {
		return askTodo{}, false, errAcceptStore
	}
	return prev, claimed, err
}

// readClaimRun is the run identity a claim takes: the to-do's own, nil when an interleaving terminal action removed
// the row (the drop that wins the inline-answer race is issued as DELETE /todos/{id} in the review test): the claim
// guards then say "not claimed", so the route answers 409 already-handled rather than 503 (#24072).
func (s *Service) readClaimRun(ctx context.Context, id string, answered bool) (*db.TodoRun, error) {
	if !answered {
		return nil, nil
	}
	run, err := s.readTodoRun(ctx, id)
	if errors.Is(err, db.ErrTodoNotFound) {
		return nil, nil
	}
	return run, err
}

// settleAskClaim ends an answer's claim on to-do id: sent (it was answered), or given back (it could not go anywhere).
func (s *Service) settleAskClaim(ctx context.Context, id string, sent bool) {
	askround.Settle(ctx, s, &s.askTodos, id, sent, s.directionTreeSoon)
}

// ---- telling the conversation ----

// askChoice is one call of the owner's as the message gives it.
type askChoice = prompts.AskTodoChoice

// askTarget is where a's message goes: the conversation that asked, else (its node says it is gone) the main
// conversation of now. A node that can't be reached is no answer: the message waits in that conversation's queue.
func (s *Service) askTarget(ctx context.Context, a askTodo) (machine, to string, err error) {
	var res struct {
		OK bool `json:"ok"`
	}
	if err := s.call(ctx, string(a.MachineID), DeviceSessionGet, map[string]any{"session_id": string(a.SessionID)}, &res); err != nil || res.OK {
		return string(a.MachineID), string(a.SessionID), nil
	}
	if here := s.settings(ctx); here.Main != "" && here.MachineID != "" {
		return here.MachineID, here.Main, nil
	}
	return "", "", fmt.Errorf("conversation %s is gone and there is no main conversation", short(string(a.SessionID)))
}

// relayToAsker puts text into the conversation a came from: now, or queued behind its turn (the queue
// conversation_send uses, kept across a restart), under the queue's label from. owner: text is the answer the owner
// just gave on that card, which their presence in the conversation does not hold (relayMsg.Owner).
func (s *Service) relayToAsker(ctx context.Context, a askTodo, from, text string, owner bool) error {
	return s.relayToAskerMsg(ctx, a, relayMsg{From: string(a.TodoID), FromTitle: from, Tool: askAnswerTool, Text: text, At: time.Now().UTC(), Owner: owner})
}

// tellAsker is relayToAsker under the to-do's own label.
func (s *Service) tellAsker(ctx context.Context, a askTodo, title, text string) error {
	return s.relayToAsker(ctx, a, "待办「"+title+"」", text, false) // i18n-ignore: a label of the relay queue, as a task notice's
}

func (s *Service) relayToAskerMsg(ctx context.Context, a askTodo, msg relayMsg) error {
	machine, to, err := s.askTarget(ctx, a)
	if err != nil {
		return err
	}
	c, ok := s.session(ctx, machine, to)
	if !ok || c.Status == proto.StatusWorking || c.Starting || s.relayWaits(to, msg) {
		if s.queueRelay(to, msg) == 0 {
			return errors.New("the relay queue can't be read")
		}
		s.publish(ctx) // shown waiting above the composer
		if ok {
			if c.Status != proto.StatusWorking && !c.Starting {
				s.drainRelays(machine, []proto.Session{c})
			} else {
				s.drainIfIdle(ctx, machine, to)
			}
		}
		return nil
	}
	if err := s.tryDirectRelay(ctx, machine, to, &msg); err != nil {
		if s.refusedDirect(ctx, machine, to, msg, err) {
			return nil // refused for good: it went to the main conversation (relayRefused)
		}
		if s.queueRelay(to, msg) == 0 {
			return fmt.Errorf("%v, and the relay queue can't be read", err)
		}
		s.logf("ask_user %s: %v; queued", a.TodoID, err)
		s.publish(ctx)
		s.scheduleQueuedRetry(machine, to, err)
	}
	return nil
}

// askTodoDecided: decision row was just written by hand on its to-do (the apps' form). When the to-do came from a
// question, is open and was not answered yet, the call is claimed now; it goes to the conversation that asked, and the
// to-do closes in the background. One its asker closed with nothing told yet still hears it (#18759).
func (s *Service) askTodoDecided(ctx context.Context, row db.TodoDecisionRow) {
	t, ok := s.todoNow(row.TodoID)
	if a, asked := s.askTodoOf(ctx, row.TodoID); !ok || t.DoneAt != nil && !(asked && !a.AskerClosedAt.IsZero() && a.AnsweredAt.IsZero() && a.DroppedAt.IsZero()) {
		return
	}
	s.relayAskDecision(ctx, row, t.Title)
}

// relayAskDecision claims to-do row.TodoID's question for the owner's decision row and sends it to the asking
// conversation; nothing when the question is claimed or over.
func (s *Service) relayAskDecision(ctx context.Context, row db.TodoDecisionRow, title string) {
	run, ok := askround.ObserveRun(row.TodoID, func() (*db.TodoRun, error) { return s.readTodoRun(ctx, row.TodoID) }, s.logf)
	if !ok {
		return
	}
	a, ok := s.claimAskTodo(ctx, row.TodoID, true)
	if !ok {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		choice := askChoice{Question: row.Question, Choice: row.Choice, Reason: row.Reason}
		if err := s.returnAskTodoAnswer(ctx, a, title, []askChoice{choice}, run); err != nil {
			s.logf("ask_user to-do %s: the decision goes nowhere: %v", row.TodoID, err)
			s.settleAskClaim(ctx, row.TodoID, false)
		}
	}()
}

// returnAskTodoAnswer is the manual decision form's background delivery. Inline choices instead commit their entire
// answer, completion and relay together (commitExpiredQuestionAnswer), before starting delivery.
func (s *Service) returnAskTodoAnswer(ctx context.Context, a askTodo, title string, choices []askChoice, runs ...*db.TodoRun) error {
	if err := s.tellAsker(ctx, a, title, askround.AnswerTo(a, s.location(ctx), choices, false, false, false)); err != nil {
		return err
	}
	return askround.FinishAnswer(
		func() { s.recordLateAnswer(a, choices, "", "") },
		func() error { return s.closeAskTodo(ctx, string(a.TodoID), runs...) },
		func() { s.settleAskClaim(ctx, string(a.TodoID), true) },
	)
}

// askTodoTopicAnswer is the message a reply in the topic of to-do t hands its conversation when t came from a question
// not answered yet: the claim is made (ok) and the caller sends it, then settles the claim (settleAskClaim) and, sent,
// closes the to-do.
func (s *Service) askTodoTopicAnswer(ctx context.Context, t Todo, text string) (string, bool) {
	if t.DoneAt != nil {
		return "", false
	}
	a, ok := s.claimAskTodo(ctx, t.ID, true)
	if !ok {
		return "", false
	}
	return askround.AnswerTo(a, s.location(ctx), []askChoice{{Choice: text}}, true, false, false), true
}

// askTodoClosed: to-do id was closed or deleted by the owner. When it came from a question not answered, the conversation
// that asked is told, once, that it was dropped; not when that conversation closed it itself (its claim, askerClosed).
func (s *Service) askTodoClosed(ctx context.Context, id, title string) {
	if askround.MarkClosedIfMatch(ctx, id) {
		return // the asking conversation's own close: nothing to tell it (askround.CloseMark records it)
	}
	a, ok := s.claimAskTodo(ctx, id, false)
	if !ok {
		return
	}
	go func() { // the send may wait on the node: the request that closed it does not
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		if err := s.tellAsker(ctx, a, title, askround.AnswerTo(a, s.location(ctx), nil, false, true, false)); err != nil {
			s.logf("ask_user to-do %s: closing it goes nowhere: %v", id, err)
		}
	}()
}

// ownerDone is the normal owner edit path's close, as askround.OwnerDone reads it: store/validation failures go back
// to the confirm retries.
func (s *Service) ownerDone(ctx context.Context, id, reason string, run *db.TodoRun) error {
	return askround.OwnerDone(func() error { return s.ensureTodosLoaded(ctx) },
		func(e db.TodoEdit) error { _, err := s.editTodo(ctx, id, e); return err }, reason, run)
}

// ownerDoneTodo closes through the normal owner edit path and returns store/validation failures to confirm retries.
func (s *Service) ownerDoneTodo(ctx context.Context, id, reason string) error {
	return s.ownerDone(ctx, id, reason, nil)
}

// closeAskTodo closes to-do id once its question's answer went to the conversation, as the owner's PATCH done would.
func (s *Service) closeAskTodo(ctx context.Context, id string, runs ...*db.TodoRun) error {
	a, _ := s.askTodoOf(ctx, id)
	run := askround.FirstRun(runs, a.ClaimedRun)
	return askround.Close(id, run, askround.RunAware(s.store()), func(run *db.TodoRun) error { return s.ownerDone(ctx, id, "", run) }, s.logf)
}

// userWroteSince: the owner wrote in conversation machine/session (or answered a card there) after at, as the session
// engagement record keeps it (last_user_msg_at, persisted, so it holds across a restart).
func (s *Service) userWroteSince(ctx context.Context, machine, session string, at time.Time) bool {
	if machine == "" || session == "" || at.IsZero() {
		return false
	}
	s.loadEngagement(ctx)
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	return s.fleet.engagement[[2]string{machine, session}].LastUserMsgAt.After(at)
}

// snapshotAsked are the open to-dos that came from questions, for the live snapshot, the oldest first.
func (s *Service) snapshotAsked(ctx context.Context) []prompts.SnapshotAsked {
	b := &s.askTodos
	b.Lock()
	if !s.loadAskTodosLocked(ctx) {
		b.Unlock()
		return nil
	}
	list := slices.Clone(b.List())
	b.Unlock()
	return askround.SnapshotLines(list, s.location(ctx), time.Now(), askSnapshotMax,
		func(id string) bool { t, ok := s.todoNow(id); return ok && t.DoneAt == nil },
		func(a askTodo) bool {
			return s.userWroteSince(ctx, string(a.MachineID), string(a.SessionID), a.AskedAt)
		})
}

// askerCloseHost is the asking conversation's own close's Host (#18759): the Service's book, to-do and relay calls,
// named once so askround.FinishAskerClose runs the sequence outside the root package.
type askerCloseHost struct{ s *Service }

func (h askerCloseHost) LookupAskTodo(ctx context.Context, id string) (askround.AskTodo, bool, error) {
	a, ok, err := askround.FindAskTodoRecordChecked(ctx, h.s, &h.s.askTodos, id)
	if errors.Is(err, askround.ErrUnreadable) {
		return askround.AskTodo{}, false, errAcceptStore
	}
	return a, ok, err
}
func (h askerCloseHost) ClaimAnswer(ctx context.Context, id string) (bool, error) {
	_, claimed, err := h.s.claimAskTodoChecked(ctx, id, true, false)
	return claimed, err
}
func (h askerCloseHost) MarkAskerClosed(ctx context.Context, id string) {
	askround.MarkAskerClosed(ctx, h.s, &h.s.askTodos, id, h.s.directionTreeSoon)
}
func (h askerCloseHost) ReleaseClaim(ctx context.Context, id string) {
	askround.Settle(ctx, h.s, &h.s.askTodos, id, false, h.s.directionTreeSoon)
}
func (h askerCloseHost) RelayDecision(ctx context.Context, row db.TodoDecisionRow, title string) {
	h.s.relayAskDecision(ctx, row, title)
}
func (h askerCloseHost) NotifyDropped(ctx context.Context, id, title string) {
	h.s.askTodoClosed(ctx, id, title)
}
func (h askerCloseHost) Logf(format string, args ...any) { h.s.logf(format, args...) }
func (h askerCloseHost) TodoClosedOrMissing(id string) bool {
	cur, ok := h.s.todoNow(id)
	return !ok || cur.DoneAt != nil
}
func (h askerCloseHost) Decisions(ctx context.Context, id string) ([]db.TodoDecisionRow, error) {
	st := h.s.todoDB()
	if st == nil {
		return nil, nil
	}
	return st.ListTodoDecisions(ctx, id, false)
}
