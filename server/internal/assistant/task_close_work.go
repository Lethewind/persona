package assistant

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

type taskCloseWork struct {
	session, title, items, quote string
	machine, sessionID, kinds    string // for the owner's notice (#25811); kinds comma-joined so the struct compares
	wakeAt                       time.Time
}

// stillRunning is what the reply to the owner's close says the Agent still runs (#25811); nil for none.
func (w *taskCloseWork) stillRunning() *assistantwire.TodoStillRunning {
	if w == nil {
		return nil
	}
	return assistantwire.NewTodoStillRunning(w.machine, w.sessionID, w.title, w.kinds, w.wakeAt)
}

// taskCloseWorkSnapshot reads only live node inventory and the manager's work snapshot.
// It is also called at the close transaction's commit boundary.
func (s *Service) taskCloseWorkSnapshot(t Todo, now time.Time) *taskCloseWork {
	if t.DoneAt != nil || s.devs == nil {
		return nil
	}
	for _, a := range t.Agents {
		if a.ReleasedAt != nil || a.DismissedAt != nil || a.SessionID == "" {
			continue
		}
		m, known := s.logicalHistory().DeviceSummaryNoDB(a.MachineID)
		if !known || !m.Online {
			continue
		}
		c, ok := s.logicalHistory().NodeSessionNoDB(a.MachineID, a.SessionID)
		if !ok || c.Status == proto.StatusOffline || c.State == proto.StateOffline || c.Archived {
			continue
		}
		r := &s.fleet.rep
		r.mu.RLock()
		reported := r.work[[2]string{a.MachineID, a.SessionID}]
		r.mu.RUnlock()
		var items, kinds []string
		if c.Loop != nil && (c.Loop.Kind != "wakeup" || c.Loop.NextAt.After(now)) {
			items, kinds = append(items, "loop ("+c.Loop.Kind+")"), append(kinds, assistantwire.TodoStillRunningKindLoop)
		}
		background, monitor := false, false
		for bg := range c.BlockingBackground() {
			if bg.EndedAt != nil || bg.ExpiresAt != nil && !bg.ExpiresAt.After(now) {
				continue
			}
			if bg.Kind == "monitor" {
				monitor = true
			} else {
				background = true
			}
		}
		for _, sub := range c.Subagents {
			background = background || sub.Running
		}
		if background {
			items, kinds = append(items, "background work"), append(kinds, assistantwire.TodoStillRunningKindBackground)
		}
		if monitor {
			items, kinds = append(items, "monitor"), append(kinds, assistantwire.TodoStillRunningKindMonitor)
		}
		wakeAt := reported.WakeAt
		if c.Work != nil && c.Work.WakeAt.After(now) {
			wakeAt = c.Work.WakeAt
		} else if !wakeAt.After(now) || !sameTurn(c, reported.TurnAt) {
			wakeAt = time.Time{}
		}
		if !wakeAt.IsZero() {
			items, kinds = append(items, "scheduled wake"), append(kinds, assistantwire.TodoStillRunningKindWake)
		}
		if len(items) != 0 {
			b := &s.taskActivity
			b.mu.Lock()
			quote := b.ownerExcerpt[runtimeListID(a.MachineID, a.SessionID)]
			b.mu.Unlock()
			return &taskCloseWork{session: runtimeListID(a.MachineID, a.SessionID), title: fleetview.AgentTitle(sessionTitle(&c), 80), items: strings.Join(items, ", "), quote: quote,
				machine: a.MachineID, sessionID: a.SessionID, kinds: strings.Join(kinds, ","), wakeAt: wakeAt}
		}
	}
	return nil
}

// Only owner-message events supply excerpts. The transcript's user role can also
// represent a dispatch, a supervisor message or a scheduled injection.
func (s *Service) rememberTaskCloseExcerpt(ref SessionRef, text string) {
	if text = strings.TrimSpace(text); text == "" || s.activeTodoOf(ref.MachineID, ref.SessionID) == "" {
		return
	}
	b := &s.taskActivity
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ownerExcerpt == nil || len(b.ownerExcerpt) >= 512 {
		b.ownerExcerpt = make(map[string]string)
	}
	b.ownerExcerpt[runtimeListID(ref.MachineID, ref.SessionID)] = textfmt.Cut(text, 200)
}

type taskCloseToolRefusal struct {
	cause   error
	message string
}

func (e taskCloseToolRefusal) Error() string { return e.message }
func (e taskCloseToolRefusal) Unwrap() error { return e.cause }

// taskCloseGuidance is the recovery path available to one caller. Unknown values use the
// complete path, which never offers the accepted-only user_check route.
type taskCloseGuidance struct{ variant uint8 }

var (
	taskCloseGuideComplete = taskCloseGuidance{variant: 1}
	taskCloseGuideAccepted = taskCloseGuidance{variant: 2}
	taskCloseGuideLeader   = taskCloseGuidance{variant: 3}
)

func taskCloseReviewGuidance(verdict string) taskCloseGuidance {
	if verdict == reviewAccepted {
		return taskCloseGuideAccepted
	}
	return taskCloseGuideComplete
}

func (s *Service) taskCloseToolError(ctx context.Context, err error, guidance taskCloseGuidance) error {
	var hold *taskCloseHoldError
	if !errors.As(err, &hold) || hold.work == nil {
		return err
	}
	l := s.lang(ctx)
	message := i18n.T(l, "assistant-todos.close_active_refused", i18n.Args{
		"id": hold.todo, "agent": hold.work.title, "activity": hold.work.items,
	})
	if hold.work.quote != "" {
		message += "\n" + i18n.T(l, "assistant-todos.latest_owner_message", i18n.Args{"message": hold.work.quote})
	}
	switch guidance {
	case taskCloseGuideAccepted:
		message += "\n" + i18n.T(l, "assistant-todos.close_active_choices_accepted")
	case taskCloseGuideLeader:
		message += "\n" + i18n.T(l, "assistant-todos.close_active_choices_leader")
	default:
		message += "\n" + i18n.T(l, "assistant-todos.close_active_choices")
	}
	return taskCloseToolRefusal{cause: err, message: message}
}

var errCloseNotConfirmed = i18n.Err("assistant-todos.close_not_confirmed")

type ownerCloseConfirmation struct {
	todo       string
	reopened   *time.Time
	work       taskCloseWork
	recovering bool
	pressed    bool // the owner pressed Done or Pass in an app: the confirmation, whatever then runs (#25811)
}

type ownerCloseKey struct{}

func (s *Service) unconfirmedTaskClose(ctx context.Context, t Todo) *taskCloseWork {
	work := s.taskCloseWorkSnapshot(t, time.Now())
	if work == nil {
		return nil
	}
	c, ok := ctx.Value(ownerCloseKey{}).(ownerCloseConfirmation)
	if ok && c.todo == t.ID && (c.work == *work || c.recovering || c.pressed) &&
		(c.reopened == nil && t.ReopenedAt == nil ||
			c.reopened != nil && t.ReopenedAt != nil && c.reopened.Equal(*t.ReopenedAt)) {
		return nil
	}
	return work
}

// acceptTryFromApp takes an owner Pass pressed in an app (#25811): the press is the confirmation, so a task whose Agent
// still runs something closes at once, and the result says what still runs for the app to say.
func (s *Service) acceptTryFromApp(ctx context.Context, id, askedAt string) (acceptResult, error) {
	var work *taskCloseWork
	t, ok := s.todoNow(id)
	if ok && t.DoneAt == nil && userCheckAsked(t) {
		a, found := s.askCopy(id)
		at, err := time.Parse(timeKeyLayout, askedAt)
		if err == nil && found && a.AskedAt.Equal(at) && a.AcceptedAt.IsZero() && !acceptAskStale(&a, t) {
			work, ctx = s.taskCloseWorkSnapshot(t, time.Now()), ownerPressedClose(ctx, t)
		}
	}
	result, err := s.acceptReviewRound(ctx, id, askedAt)
	result.stillRunning = work // read only on a taken Pass
	return result, err
}

// ownerPressedClose is the proof that the owner pressed Done or Pass on task t in an app (#25811, replacing a permission
// card in the main chat and a 45 s wait): it closes t's current round whatever its Agent runs; private to this request.
func ownerPressedClose(ctx context.Context, t Todo) context.Context {
	return context.WithValue(ctx, ownerCloseKey{}, ownerCloseConfirmation{todo: t.ID, reopened: t.ReopenedAt, pressed: true})
}

// Close declines live alongside the turn ledger so a restart cannot erase them
// while the same Agent round still awaits review.
func (s *Service) recordTodoCloseDecline(ctx context.Context, id string, at time.Time) error {
	b := &s.tasks.turns
	b.mu.Lock()
	defer b.mu.Unlock()
	if at.IsZero() && !b.loaded && s.store() == nil {
		return nil
	}
	if !s.turnsReadLocked(ctx) {
		return errors.New("task turn ledger unavailable")
	}
	prev := b.doc.CloseDeclines[id]
	if at.IsZero() {
		if prev.IsZero() {
			return nil
		}
		delete(b.doc.CloseDeclines, id)
	} else {
		if b.doc.CloseDeclines == nil {
			b.doc.CloseDeclines = make(map[string]time.Time)
		}
		b.doc.CloseDeclines[id] = at
	}
	if err := s.saveTurnsLocked(ctx); err != nil {
		// A failed write is never permission to accept a recently declined close.
		if at.IsZero() {
			b.doc.CloseDeclines[id] = prev
		}
		return err
	}
	return nil
}

func (s *Service) todoCloseDeclineError(ctx context.Context, t Todo) error {
	if t.DoneAt != nil {
		return nil
	}
	b := &s.tasks.turns
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.turnsReadLocked(ctx) {
		return errors.New("the task turn ledger could not be read; retry before accepting the task")
	}
	if !b.doc.CloseDeclines[t.ID].IsZero() {
		return errors.New("the user declined closing this task. Keep it open until its Agent takes another turn, or use needs_user to ask the owner")
	}
	return nil
}
