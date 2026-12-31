package assistant

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/lifecycleapi"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// The owner's restore and Someday (#10226, docs/assistant/todos.md "Restores and Someday"), kept on the to-do so every
// device agrees, as seen is (todo_seen.go). Restore brings a to-do back from Inactive: restored_at is activity for its
// status only. Someday puts an open to-do off until someday_until (db.SomedayNoDate: no date); reopening or retrying it,
// starting a plan that takes it over, handing it to an Agent or resuming its Agent takes it out again (db.TodoEdit.Apply,
// db.RetryTodo, db.TakeTodoRun, db.LinkTodoAgentHandedOver, takeUpResumed). Neither mark is an edit: updated_at stays, as it does for seen.
// The refusals carry stable codes, so a client tells them from a route an older hub lacks (404 not_found there too).

// markTodo writes one of the owner's marks on todo id: with the store through write, else on the memory row through
// edit. Taken under todoBook.writing for all marks, and the apps are told. db.ErrTodoNotFound when it is not there.
func (s *Service) markTodo(ctx context.Context, id string, write func(todoStore) (*db.TodoRow, error), edit func(*db.TodoRow) error) (Todo, error) {
	if err := s.todos.warm(ctx, id); err != nil {
		return Todo{}, err
	}
	s.todos.writing.Lock()
	cur, ok := s.todoNow(id)
	if !ok {
		s.todos.writing.Unlock()
		return Todo{}, db.ErrTodoNotFound
	}
	var row *db.TodoRow
	if st := s.todoDB(); st != nil {
		var err error
		if row, err = write(st); err != nil {
			s.todos.writing.Unlock()
			return Todo{}, err
		}
	} else {
		r := todoRowOf(cur)
		if err := edit(&r); err != nil {
			s.todos.writing.Unlock()
			return Todo{}, err
		}
		row = &r
	}
	out, _, applied := s.setTodoRow(id, *row, nil)
	s.todos.writing.Unlock()
	if !applied {
		return Todo{}, db.ErrTodoNotFound // deleted meanwhile
	}
	s.todosChanged(ctx) // the other devices read the list again: it moves there too
	return out, nil
}

// restoreTodo records that the owner brought todo id back from Inactive now.
func (s *Service) restoreTodo(ctx context.Context, id string) (Todo, error) {
	return s.restoreTodoIn(ctx, nil, id)
}

// restoreTodoIn is restoreTodo written through personal when the caller knows the to-do is one; nil otherwise.
func (s *Service) restoreTodoIn(ctx context.Context, personal db.PersonalTodoStore, id string) (Todo, error) {
	now := time.Now().UTC()
	return s.markTodo(ctx, id,
		func(st todoStore) (*db.TodoRow, error) {
			if personal != nil {
				return personal.RestorePersonalTodo(ctx, id, now)
			}
			return st.RestoreTodo(ctx, id, now)
		},
		func(r *db.TodoRow) error { r.RestoredAt = &now; r.StateRevision++; return nil })
}

// setTodoSomeday puts todo id off to Someday until until, or with nil takes it out; db.ErrTodoCompleted when until is
// not nil and the to-do is closed. A failed start counts as open here: it waits on the owner to retry or close it.
func (s *Service) setTodoSomeday(ctx context.Context, id string, until *time.Time) (Todo, error) {
	return s.setTodoSomedayIn(ctx, nil, id, until)
}

// setTodoSomedayIn is setTodoSomeday written through personal when the caller knows the to-do is one; nil otherwise.
func (s *Service) setTodoSomedayIn(ctx context.Context, personal db.PersonalTodoStore, id string, until *time.Time) (Todo, error) {
	return s.markTodo(ctx, id,
		func(st todoStore) (*db.TodoRow, error) {
			if personal != nil {
				return s.todos.marks.Note(personal.SetPersonalTodoSomeday(ctx, id, until))
			}
			return s.todos.marks.Note(st.SetTodoSomeday(ctx, id, until))
		},
		func(r *db.TodoRow) error {
			if until != nil && r.DoneAt != nil && r.StartError == "" {
				return db.ErrTodoCompleted
			}
			r.SomedayUntil = until
			r.OwnerPriorityOverride = r.OwnerPriorityOverride || (until != nil && r.OwnerRequested)
			return s.todos.marks.Edited(r)
		})
}

// takeUpResumed takes the to-do a stopped Agent was resumed on out of Someday, once the Agent has its message (#39777):
// the link was made before the owner could say no, and linking again would date the work from after its start. The mark
// stays when it was put on since the send was asked for, or the to-do was closed or lost that Agent meanwhile.
func (s *Service) takeUpResumed(ctx context.Context, on resumeTodoUndo, unchanged func() bool) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), taskFailTimeout)
	defer cancel()
	still := func() bool { // asked under todoBook.writing, as every mark is written under it
		t, ok := s.todos.activeTodo([2]string{on.machineID, on.sessionID})
		return ok && t.ID == on.todoID && t.SomedayUntil != nil && unchanged()
	}
	if _, err := s.markTodo(ctx, on.todoID, func(st todoStore) (*db.TodoRow, error) {
		return s.todos.marks.TakeOut(ctx, st, on.todoID, still)
	}, func(r *db.TodoRow) error {
		if still() {
			r.SomedayUntil = nil
			r.StateRevision++
		}
		return nil
	}); err != nil && !errors.Is(err, taskapp.ErrStaysPutOff) {
		s.logf("resume todo %s: out of Someday: %v", on.todoID, err)
	}
}

// markAllowed: the marks are for full credentials only, as seen is, once the to-dos are read; false when it answered.
func (s *Service) markAllowed(w http.ResponseWriter, r *http.Request) bool {
	return lifecycleapi.MarkAllowed(w, r, s.ensureTodosLoaded, errTodosUnavailable)
}

func (s *Service) todoMarkRoutes() {
	taskMark := func(mutate func(context.Context, string) (Todo, error)) http.HandlerFunc {
		return lifecycleapi.ServeTaskMark(s.markAllowed,
			func(id string) bool {
				current, ok := s.todoNow(id)
				return ok && taskapp.ClassifyTodo(todoRowOf(current), false, workspaceHasTaskWork(current, false)).HasTask()
			},
			func(ctx context.Context, id string) (assistantwire.TaskWritten, error) {
				t, err := mutate(ctx, id)
				if err != nil {
					return assistantwire.TaskWritten{}, err
				}
				return s.taskWritten(t), nil
			})
	}
	s.handleTask(assistantwire.RouteTaskRestored, taskMark(s.restoreTodo))
	s.handleTask(assistantwire.RouteTaskClearSomeday, taskMark(func(ctx context.Context, id string) (Todo, error) {
		return s.setTodoSomeday(ctx, id, nil)
	}))
	told := func(t Todo, err error) (any, error) { return t.Told(s.runCtx(), s.taskRunLinks), err }
	s.handle("PUT /api/v1/todos/{id}/restored", lifecycleapi.ServeMarkRestored(s.markAllowed, func(ctx context.Context, id string) (any, error) { return told(s.restoreTodo(ctx, id)) }))
	set := func(ctx context.Context, id string, until *time.Time) (any, error) {
		return told(s.setTodoSomeday(ctx, id, until))
	}
	s.handle("PUT /api/v1/todos/{id}/someday", lifecycleapi.ServeMarkSomeday(s.markAllowed, false, set))
	s.handle("DELETE /api/v1/todos/{id}/someday", lifecycleapi.ServeMarkSomeday(s.markAllowed, true, set))
}
