package assistant

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/todo/topology"
	"github.com/nwverse/persona/server/internal/db"
)

type todoTopologyWrite struct {
	s       *Service
	pg      *topology.Write
	at      time.Time
	created []db.TodoRow
	edited  []db.TodoRow
	ledgers map[string]*Supervision
}

// writeTodoTopology keeps the graph still from validation through commit and cache publication. It gives
// readers the whole batch under todos.mu and releases the writers before running any notification effects.
func (s *Service) writeTodoTopology(ctx context.Context, prepare func() error, write func(*todoTopologyWrite) error) ([]Todo, error) {
	var updated []Todo
	var categoryChanges []string
	var retired [][2]string
	var after []func()
	err := func() error {
		s.todos.writing.Lock()
		defer s.todos.writing.Unlock()
		s.supervise.writeMu.Lock()
		defer s.supervise.writeMu.Unlock()
		if prepare != nil {
			if err := prepare(); err != nil {
				return err
			}
		}
		w := &todoTopologyWrite{s: s, at: time.Now().UTC()}
		if s.todoDB() != nil {
			st, ok := s.store().(topology.Store)
			if !ok {
				return errors.New("to-do store does not support topology transactions")
			}
			if err := topology.TransactGraph(ctx, st, w.at, func(tx topology.Write) error {
				w.pg = &tx
				return write(w)
			}); err != nil {
				return err
			}
		} else if err := write(w); err != nil {
			return err
		}

		s.todos.mu.Lock()
		defer s.todos.mu.Unlock()
		for _, row := range w.created {
			updated = append(updated, s.addTodoRowLocked(row))
			categoryChanges = append(categoryChanges, row.ID)
		}
		for _, row := range w.edited {
			current := s.todos.todos[row.ID]
			categoryChanged := current != nil && (current.Title != row.Title || current.Project != row.Project)
			if ledger := w.ledgers[row.ID]; ledger != nil {
				t := s.todos.todos[row.ID]
				ledger.Progress = t.Supervision.Progress
				t.Supervision = ledger
			}
			out, keys, effect, ok := s.setTodoRowLocked(row.ID, row, nil)
			if ok {
				updated = append(updated, out)
				retired = append(retired, keys...)
				if categoryChanged {
					categoryChanges = append(categoryChanges, row.ID)
				}
			}
			if effect != nil {
				after = append(after, effect)
			}
		}
		return nil
	}()
	if err != nil {
		return nil, err
	}
	for _, effect := range after {
		effect()
	}
	for _, id := range categoryChanges {
		s.categoryAfterTodoWrite(ctx, id)
	}
	if len(after) > 0 || len(retired) > 0 {
		s.todoRowSet(ctx, retired)
	} else if len(updated) > 0 {
		s.todosChanged(ctx)
	}
	return updated, nil
}

func (w *todoTopologyWrite) lockTodos(ctx context.Context, ids []string) error {
	if w.pg == nil {
		return nil
	}
	selected := make(map[string]bool, len(ids))
	for _, id := range cleanIDs(ids) {
		selected[id] = true
	}
	todos, err := w.s.todos.read(ctx, selected, nil, w.pg)
	if err != nil {
		return err
	}
	if len(todos) != len(selected) {
		return db.ErrTodoNotFound
	}
	rows := make([]db.TodoRow, len(todos))
	for i, t := range todos {
		rows[i] = todoRowOf(t)
	}
	return w.pg.LockExpected(ctx, rows)
}

func (w *todoTopologyWrite) create(ctx context.Context, row db.TodoRow, bindings *repository.CreateBindings) error {
	if w.pg != nil {
		if err := w.pg.Create(ctx, row, bindings); err != nil {
			return err
		}
	} else if bindings != nil {
		st, ok := w.s.store().(todoRepositoryStore)
		if !ok {
			return repository.Problem("store_unavailable")
		}
		if err := st.CreateTodoWithRepositories(ctx, row, *bindings); err != nil {
			return err
		}
	}
	w.created = append(w.created, row)
	return nil
}

func (w *todoTopologyWrite) blockers() topology.Edges {
	if w.pg != nil {
		return *w.pg
	}
	edges, _ := w.s.store().(topology.Edges)
	return edges
}

func (w *todoTopologyWrite) listBlockers(ctx context.Context, id string) ([]db.TodoBlockerRow, error) {
	if edges := w.blockers(); edges != nil {
		return edges.Blockers(ctx, id)
	}
	return nil, nil
}

func (s *Service) listTodoBlockers(ctx context.Context, id string) ([]db.TodoBlockerRow, error) {
	if st := s.todoBlockerDB(); st != nil {
		return st.ListTodoBlockersByTodo(ctx, id)
	}
	return nil, nil
}

func (w *todoTopologyWrite) RelationBlockers() topology.Edges { return w.blockers() }

func (w *todoTopologyWrite) CreateRelationTodo(ctx context.Context, row db.TodoRow, links []repository.LinkInput) error {
	if err := w.create(ctx, row, nil); err != nil {
		return err
	}
	_, err := w.applyRepoLinks(ctx, row.ID, links)
	return err
}

func (w *todoTopologyWrite) EditRelationTodo(ctx context.Context, row db.TodoRow, edit db.TodoEdit) error {
	if w.pg != nil {
		saved, err := w.pg.Edit(ctx, row.ID, edit)
		if err != nil {
			return err
		}
		row = *saved
	} else {
		edit.Apply(&row, w.at)
	}
	w.edited = append(w.edited, row)
	return nil
}

func (w *todoTopologyWrite) CloseRelationSource(ctx context.Context, source, target string) error {
	var row db.TodoRow
	if w.pg != nil {
		closed, err := w.pg.CloseMerged(ctx, source, target)
		if err != nil {
			return err
		}
		row = *closed
	} else {
		cur, _ := w.s.todoNow(source)
		row = todoRowOf(cur)
		row.ProjectMerged(target, w.at)
	}
	w.edited = append(w.edited, row)
	return nil
}

func (w *todoTopologyWrite) ProjectRelationAfter(ctx context.Context, id string) error {
	return w.projectAfter(ctx, id)
}

func (w *todoTopologyWrite) projectAfter(ctx context.Context, id string) error {
	var row db.TodoRow
	if w.pg != nil {
		saved, err := w.pg.ProjectAfter(ctx, id)
		if err != nil {
			return err
		}
		row = *saved
	} else {
		current, _ := w.s.todoNow(id)
		row = todoRowOf(current)
		for _, pending := range w.created {
			if pending.ID == id {
				row = pending
				break
			}
		}
		edges, err := w.blockers().Blockers(ctx, id)
		if err != nil {
			return err
		}
		var after []string
		for _, edge := range edges {
			if edge.LegacyAfter && edge.State != db.TodoBlockerStateCancelled {
				after = append(after, edge.TargetRef)
			}
		}
		row.After = after
	}
	for i := range w.created {
		if w.created[i].ID == id {
			w.created[i] = row
			return nil
		}
	}
	for i := range w.edited {
		if w.edited[i].ID == id {
			w.edited[i] = row
			return nil
		}
	}
	w.edited = append(w.edited, row)
	return nil
}

func (w *todoTopologyWrite) createBoundTodo(ctx context.Context, row db.TodoRow, repositories *repository.CreateBindings, blockers todoBlockerBindings) error {
	if row.PartOf != "" || len(row.After) > 0 {
		links, err := w.s.recheckPieces("", db.TodoEdit{PartOf: &row.PartOf, After: &row.After})
		if err != nil {
			return err
		}
		row.PartOf, row.After = *links.PartOf, *links.After
		ids := append([]string{row.PartOf}, row.After...)
		if err := w.lockTodos(ctx, ids); err != nil {
			return err
		}
	}
	w.s.setCreatedDirection(ctx, &row)
	if err := w.create(ctx, row, repositories); err != nil {
		return err
	}
	return blockers.write(ctx, w.blockers(), row.ID, &row.After, w.at)
}

func (s *Service) insertTaskTodo(ctx context.Context, row db.TodoRow, repositories *repository.CreateBindings, blockers todoBlockerBindings) (Todo, error) {
	if !blockers.needed(row.After) {
		return s.insertTodo(ctx, row, repositories)
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return Todo{}, err
	}
	if f := s.pieceWriteHook; f != nil && row.PartOf != "" {
		f(row.ID)
	}
	updated, err := s.writeTodoTopology(ctx, nil, func(w *todoTopologyWrite) error {
		return w.createBoundTodo(ctx, row, repositories, blockers)
	})
	if err != nil {
		return Todo{}, err
	}
	return updated[0], nil
}

func (s *Service) insertToolTodo(ctx context.Context, row db.TodoRow, plan db.TodoEdit, bindings *repository.CreateBindings, blockers todoBlockerBindings) (Todo, bool, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return Todo{}, false, err
	}
	if _, transactional := s.store().(topology.Store); !transactional && s.todoDB() != nil && !blockers.needed(row.After) {
		// A single ordinary write still works with a store that has no multi-row transaction.
		todo, err := s.insertTodo(ctx, row, bindings)
		return todo, false, err
	}
	if f := s.pieceWriteHook; f != nil && row.PartOf != "" {
		f(row.ID)
	}
	var duplicate Todo
	updated, err := s.writeTodoTopology(ctx, nil, func(w *todoTopologyWrite) error {
		if t, ok := s.openTodoLike(row.Title, row.Kind, plan); ok {
			duplicate = t
			if err := w.lockTodos(ctx, []string{t.ID}); err != nil {
				return err
			}
			return checkTodoCreateRetry(ctx, w.listBlockers, t, row, bindings, blockers)
		}
		return w.createBoundTodo(ctx, row, bindings, blockers)
	})
	if err != nil {
		return Todo{}, false, err
	}
	if duplicate.ID != "" {
		return duplicate, true, nil
	}
	return updated[0], false, nil
}

func checkTodoCreateRetry(ctx context.Context, list func(context.Context, string) ([]db.TodoBlockerRow, error), t Todo, requested db.TodoRow, bindings *repository.CreateBindings, blockers todoBlockerBindings) error {
	return topology.CheckCreateRetry(ctx, list, todoRowOf(t), requested, bindings, blockers)
}
