package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/tododir"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

// Turning Inbox rows into to-dos by hand (#6480, docs/assistant/inbox.md "Add to to-dos"). The machine cannot read a
// colleague's deadline out of a message, so the user picks the due time (the client works it out in its own time zone and
// sends due_at, or due_date for a whole day, or neither); a to-do is made at once, titled like the row and pointing back
// at it (todos.inbox_item), and the row counts as handled: done_by=todo, "Added to your to-dos" on its chain, linked to
// the to-do. Undo deletes the to-do and brings the row back.

// doneByTodo is done_by for a row turned into a to-do.
const doneByTodo = "todo"

const inboxTodoTitleMax = 200 // characters of a to-do's title taken from a row

type inboxTodoTarget struct {
	ID      string `json:"id"`
	Version string `json:"version,omitempty"`
	// Title is what the user made of the row's title (the detail page's capsule lets them edit it); empty takes the row's.
	Title string `json:"title,omitempty"`
}

// inboxTodoMade is one to-do made from a row. Item is an object, {"id": …}: the iPhone app decodes it so (#7215), and
// an app installed before #8310 fails the whole answer on a bare string id.
type inboxTodoMade struct {
	Item inboxTodoRow `json:"item"`
	Todo Todo         `json:"todo"`
}

type inboxTodoRow struct {
	ID string `json:"id"`
}

type inboxTodoReply struct {
	inboxBulkResult
	Todos []inboxTodoMade `json:"todos"`
	// Undo is the request body of POST /api/v1/inbox/todo/undo.
	Undo *inboxTodoUndo `json:"undo,omitempty"`
}

type inboxTodoUndo struct {
	Items []inboxTodoUndoItem `json:"items"`
}

type inboxTodoUndoItem struct {
	ID   string `json:"id"`
	Todo string `json:"todo_id"`
}

func todoFromItem(it *record.InboxItem, title string) (string, string) {
	openURL := ""
	if it.Connector != nil && it.Connector.OwnerPromise != nil {
		openURL = it.Connector.OpenURL
	}
	return inboxreconcile.TodoFromItem(title, it.Title, it.Summary, it.Preview, openURL, inboxTodoTitleMax)
}

// addInboxTodos makes a to-do of each open target (one each, sharing plan) and files the rows. A row that cannot be filed
// (gone, filed already, new messages since the list) gets no to-do: the to-do made for it is deleted again.
func (s *Service) addInboxTodos(ctx context.Context, targets []inboxTodoTarget, plan db.TodoEdit, fields db.PersonalTodoFieldsEdit, now time.Time) (inboxTodoReply, error) {
	made := map[string]Todo{}
	created := map[string]Todo{}
	var bulk []inboxBulkTarget
	seen := map[string]bool{}
	todoOf := map[string]string{}
	for _, t := range targets {
		if seen[t.ID] {
			continue
		}
		seen[t.ID] = true
		it, ok := s.inbox.ItemCopy(t.ID)
		var title, notes string
		var promise *connectorwire.OwnerPromise
		var message string
		if ok && it.Open() {
			title, notes = todoFromItem(&it, t.Title)
			if it.Connector != nil {
				promise, message = it.Connector.OwnerPromise, it.Last
			}
		}
		if title == "" {
			bulk = append(bulk, inboxBulkTarget{ID: t.ID, Version: t.Version}) // reported as missing / unchanged by the filing
			continue
		}
		td, newTodo, err := s.createTodoForInbox(ctx, it.Source, t.ID, title, notes, plan, fields, promise, message)
		if err != nil {
			s.rollbackTodos(ctx, created)
			return inboxTodoReply{}, err
		}
		made[t.ID] = td
		if newTodo && promise == nil {
			created[t.ID] = td
		}
		todoOf[t.ID] = td.ID
		bulk = append(bulk, inboxBulkTarget{ID: t.ID, Version: t.Version})
	}
	res := s.setInboxBulkTodos(ctx, bulkTodo, bulk, nil, time.Time{}, now, todoOf)
	out := inboxTodoReply{inboxBulkResult: res, Todos: []inboxTodoMade{}}
	var undo []inboxTodoUndoItem
	for _, it := range res.Changed {
		if td, ok := made[it.ID]; ok {
			out.Todos = append(out.Todos, inboxTodoMade{Item: inboxTodoRow{ID: it.ID}, Todo: td})
			undo = append(undo, inboxTodoUndoItem{ID: it.ID, Todo: td.ID})
			delete(created, it.ID)
		}
	}
	if len(undo) > 0 {
		out.Undo = &inboxTodoUndo{Items: undo}
	}
	s.rollbackTodos(ctx, created)
	return out, nil
}

func (s *Service) rollbackTodos(ctx context.Context, made map[string]Todo) {
	for _, td := range made {
		if err := s.deleteTodoIn(context.WithoutCancel(ctx), s.personalStore(), td.ID, nil); err != nil {
			s.logf("inbox: to-do %s made for a row not kept, not deleted: %v", td.ID, err)
		}
	}
}

// undoInboxTodos deletes the to-dos made from rows and brings the rows back. A to-do that is gone already is not an
// error; one that belongs to another row is left alone.
func (s *Service) undoInboxTodos(ctx context.Context, items []inboxTodoUndoItem, now time.Time) inboxBulkResult {
	var back []inboxBulkTarget
	failed := map[string]bool{}
	for _, u := range items {
		if td, ok := s.todoNow(u.Todo); ok && td.InboxItem == u.ID {
			if err := s.deleteTodo(ctx, u.Todo); err != nil && !errors.Is(err, db.ErrTodoNotFound) {
				s.logf("inbox: to-do %s not deleted by Undo: %v", u.Todo, err)
				failed[u.ID] = true
			}
		}
		if !failed[u.ID] {
			back = append(back, inboxBulkTarget{ID: u.ID})
		}
	}
	res := s.setInboxBulk(ctx, bulkReopen, back, nil, time.Time{}, now)
	res.Failed = inboxreconcile.MergeSortedFailed(res.Failed, failed)
	return res
}

func (s *Service) inboxTodoRoutes() {
	// A batch shares a due time and optional section.
	s.handle("POST /api/v1/inbox/todo", func(w http.ResponseWriter, r *http.Request) {
		if !s.inboxUp(w, r) {
			return
		}
		if !todoWriter(r) {
			apierr.Write(w, http.StatusForbidden, i18n.ErrEnglish("inbox-errors.todo_read_only"))
			return
		}
		if !s.todosReadable(r.Context(), w) {
			return
		}
		var in struct {
			Items   []inboxTodoTarget `json:"items"`
			Section *string           `json:"section,omitempty"`
			todoPlanIn
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		switch {
		case len(in.Items) == 0:
			apierr.Write(w, http.StatusBadRequest, i18n.ErrEnglish("inbox-errors.todo_targets"))
			return
		case len(in.Items) > inboxBulkMax:
			apierr.Write(w, http.StatusRequestEntityTooLarge, errBulkTooMany)
			return
		}
		var plan db.TodoEdit
		in.Priority = nil
		if err := tododir.EditPlanInput(in.todoPlanIn, &plan); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		fields, err := inboxTodoFields(in.Section)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		inboxcontext.ServeBulk(inboxVisGate(s), w, r, false, in.Items,
			func(t inboxTodoTarget) string { return t.ID },
			func(ctx context.Context, kept []inboxTodoTarget) (inboxTodoReply, error) {
				return s.addInboxTodos(ctx, kept, plan, fields, time.Now())
			}, func(out *inboxTodoReply, hidden []string, ord map[string]int) {
				appendMissingSkips(&out.Skipped, hidden, ord)
			})
	})
	s.handle("POST /api/v1/inbox/todo/undo", func(w http.ResponseWriter, r *http.Request) {
		if !s.inboxUp(w, r) {
			return
		}
		if !todoWriter(r) {
			apierr.Write(w, http.StatusForbidden, i18n.ErrEnglish("inbox-errors.todo_read_only"))
			return
		}
		if !s.todosReadable(r.Context(), w) {
			return
		}
		var in inboxTodoUndo
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil || len(in.Items) == 0 {
			apierr.Write(w, http.StatusBadRequest, i18n.ErrEnglish("inbox-errors.todo_targets"))
			return
		}
		if len(in.Items) > inboxBulkMax {
			apierr.Write(w, http.StatusRequestEntityTooLarge, errBulkTooMany)
			return
		}
		inboxcontext.ServeBulk(inboxVisGate(s), w, r, false, in.Items,
			func(t inboxTodoUndoItem) string { return t.ID },
			func(ctx context.Context, kept []inboxTodoUndoItem) (inboxBulkResult, error) {
				return s.undoInboxTodos(ctx, kept, time.Now()), nil
			}, func(out *inboxBulkResult, hidden []string, ord map[string]int) {
				appendMissingSkips(&out.Skipped, hidden, ord)
			})
	})
}

// confirmTodo adds the confirmed to-do suggestion (title text, due as the user left it) and files the row as turned into
// it, as the manual way does: one tap, nothing more to ask.
func (s *Service) confirmTodo(ctx context.Context, r ledger.Ref, text, due string, fields db.PersonalTodoFieldsEdit, sourceNote *string) (record.InboxItem, error) {
	title := clipRunesTo(strings.TrimSpace(text), inboxTodoTitleMax)
	if err := inboxreconcile.CheckSuggestedDue(due); err != nil || title == "" {
		return record.InboxItem{}, errTodoSuggestion
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return record.InboxItem{}, errTodosUnavailable
	}
	now := s.inbox.CopyOf(r)
	var notes string
	if sourceNote != nil {
		notes = *sourceNote
	} else {
		_, notes = todoFromItem(&now, "")
	}
	var promise *connectorwire.OwnerPromise
	message := now.Last
	if now.Connector != nil {
		promise = now.Connector.OwnerPromise
	}
	td, newTodo, err := s.createTodoForInbox(ctx, now.Source, r.ID(), title, notes, inboxreconcile.PlanOfDue(due), fields, promise, message)
	if err != nil {
		return record.InboxItem{}, err
	}
	res := s.setInboxBulkTodos(ctx, bulkTodo, []inboxBulkTarget{{ID: r.ID()}}, nil, time.Time{}, time.Now(), map[string]string{r.ID(): td.ID})
	if len(res.Changed) == 0 {
		if newTodo && promise == nil {
			s.rollbackTodos(ctx, map[string]Todo{r.ID(): td})
		}
		return record.InboxItem{}, ledger.ErrNotPersisted
	}
	return res.Changed[0], nil
}

// A promise's stable task id makes a repeated tap or a restart after task
// creation retry the filing without creating a second to-do.
func (s *Service) createTodoForInbox(ctx context.Context, source, inboxID, title, notes string, plan db.TodoEdit,
	fields db.PersonalTodoFieldsEdit, promise *connectorwire.OwnerPromise, message string) (Todo, bool, error) {
	row := newPlannedTodo(title, notes, plan)
	row.InboxItem, row.ItemType = inboxID, db.ItemTypePersonal
	s.todos.writing.Lock()
	if promise != nil {
		digest := sha256.Sum256([]byte("owner-promise-todo\n" + inboxID))
		row.ID = fmt.Sprintf("todo_%x", digest[:8])
		if existing, ok := s.todoNow(row.ID); ok && existing.InboxItem == inboxID {
			s.todos.writing.Unlock()
			return existing, false, nil
		}
		requestItems, _ := s.inbox.sources.PromiseRequestItems(source, promise)
		if s.ownerPromiseCovered(requestItems, promise, message, inboxID) {
			s.todos.writing.Unlock()
			return Todo{}, false, i18n.Err("assistant-owner_promise.covered")
		}
	}
	td, err := s.putPersonalTodo(ctx, s.personalStore(), row, &fields)
	s.todos.writing.Unlock()
	if err == nil {
		s.categoryAfterTodoWrite(ctx, td.ID)
		s.todosChangedImmediate(ctx)
	}
	return td, err == nil, err
}

var (
	errTodoSuggestion   = i18n.ErrEnglish("inbox-errors.todo_suggestion")
	errInboxTodoSection = i18n.ErrEnglish("inbox-errors.todo_section_invalid")
)

func inboxTodoFields(section *string) (db.PersonalTodoFieldsEdit, error) {
	fields, err := taskapp.PersonalTodoDetailsEdit(modapi.PersonalTodoPlan{Section: section})
	if err != nil {
		return fields, errInboxTodoSection
	}
	return fields, nil
}
