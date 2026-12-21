package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
)

// personalTodoPort exposes checklist operations on the shared to-do book.
type personalTodoPort struct{ s *Service }

type personalTodoCreator interface {
	CreatePersonalTodo(ctx context.Context, row db.TodoRow, edit db.PersonalTodoFieldsEdit) error
}

type personalTodoStore interface {
	personalTodoCreator
	PersonalTodoDetails(ctx context.Context, ids []string) (map[string]db.PersonalTodoFields, error)
	PersonalTodoTaskIDs(ctx context.Context, ids []string) (map[string][]string, error)
	PersonalTodoHandoffReceipt(ctx context.Context, id, op string) (*db.PersonalTodoHandoff, error)
	ReservePersonalTodoHandoff(ctx context.Context, id, op string, to db.PersonalTodoHandoff) (*db.PersonalTodoHandoff, error)
	RecordPersonalTodoHandoff(ctx context.Context, id, op string, at time.Time, limit int) (bool, error)
	Transaction(context.Context, func(pgx.Tx) error) error
}

var _ modapi.PersonalTodoPort = personalTodoPort{}
var _ personalTodoStore = (*db.DB)(nil)

func (p personalTodoPort) load(ctx context.Context) error {
	if err := p.s.ensureTodosLoaded(ctx); err != nil {
		return fmt.Errorf("%w: %w", modapi.ErrPersonalTodoUnavailable, err)
	}
	return nil
}

func (p personalTodoPort) List(ctx context.Context) ([]modapi.PersonalTodo, error) {
	if err := p.load(ctx); err != nil {
		return nil, err
	}
	rows, err := p.s.todos.read(ctx, nil, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", modapi.ErrPersonalTodoUnavailable, err)
	}
	items, err := p.project(ctx, rows)
	if err != nil {
		return nil, err
	}
	if err := p.addLinkedTasks(ctx, items); err != nil {
		if modapi.PersonalTodoExtensionScope(ctx) {
			return nil, fmt.Errorf("%w: %w", modapi.ErrPersonalTodoUnavailable, err)
		}
		return nil, err
	}
	if modapi.PersonalTodoExtensionScope(ctx) {
		vs, storeErr := p.s.todoVerdictsRead(ctx, modapi.PersonalTodoVerdictIDs(items), nil, nil)
		blocked := modapi.PersonalTodoHandoffBlocked(ctx, items, p.s.unshownConversations)
		return modapi.FilterExtensionList(items, personalTodoVisibilities(vs), storeErr, blocked)
	}
	return items, nil
}

// personalTodoVisibilities is the explicit closed-set switch at the assistant boundary (#34745 P3).
func personalTodoVisibilities(vs map[string]todoVerdict) map[string]modapi.PersonalTodoVisibility {
	out := make(map[string]modapi.PersonalTodoVisibility, len(vs))
	for id, v := range vs {
		switch v {
		case todoShown:
			out[id] = modapi.PersonalTodoShown
		case todoHidden:
			out[id] = modapi.PersonalTodoHidden
		default:
			out[id] = modapi.PersonalTodoUntold
		}
	}
	return out
}

func (p personalTodoPort) Get(ctx context.Context, id modapi.PersonalTodoID) (modapi.PersonalTodo, error) {
	item, err := p.getItem(ctx, id)
	if err != nil {
		return modapi.PersonalTodo{}, err
	}
	items := []modapi.PersonalTodo{item}
	err = p.addLinkedTasks(ctx, items)
	return items[0], err
}

func (p personalTodoPort) getItem(ctx context.Context, id modapi.PersonalTodoID) (modapi.PersonalTodo, error) {
	t, ok, err := p.s.todo(ctx, string(id))
	if err != nil {
		return modapi.PersonalTodo{}, fmt.Errorf("%w: %w", modapi.ErrPersonalTodoUnavailable, err)
	}
	if !ok {
		return modapi.PersonalTodo{}, modapi.ErrPersonalTodoNotFound
	}
	return p.projectOne(ctx, t)
}

func (p personalTodoPort) project(ctx context.Context, rows []Todo) ([]modapi.PersonalTodo, error) {
	out := make([]modapi.PersonalTodo, 0, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	ids := make([]string, len(rows))
	for i, t := range rows {
		ids[i] = t.ID
	}
	st := p.s.store()
	var details map[string]db.PersonalTodoFields
	if store, ok := st.(personalTodoStore); ok {
		var err error
		details, err = store.PersonalTodoDetails(ctx, ids)
		if err != nil {
			return nil, err
		}
	}
	work, err := taskapp.PersonalTodoExecution(ctx, st, ids)
	if err != nil {
		return nil, err
	}
	for _, t := range rows {
		execution := work[t.ID] || workspaceHasTaskWork(t, false)
		if !execution {
			_, execution = p.s.briefOfTodo(t.ID)
		}
		fields, captured := details[t.ID]
		class := taskapp.ClassifyTodo(todoRowOf(t), captured, execution)
		if !class.HasPersonal() {
			continue
		}
		item, err := class.Project(personalTodoItem(t), fields)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

func personalTodoMember(t Todo, task, captured bool) bool {
	return taskapp.ClassifyTodo(todoRowOf(t), captured, task).HasPersonal()
}

// addLinkedTasks projects just the linked tasks in one pass through the Core Task read model.
func (p personalTodoPort) addLinkedTasks(ctx context.Context, items []modapi.PersonalTodo) error {
	store, ok := p.s.store().(personalTodoStore)
	if !ok || len(items) == 0 {
		return nil
	}
	ids := modapi.PersonalTodoIDs(items)
	links, err := store.PersonalTodoTaskIDs(ctx, ids)
	if err != nil || len(links) == 0 {
		return err
	}
	taskIDs := modapi.PersonalTodoLinkedTaskIDSet(links)
	cfg, _ := p.s.settingsLastGood(ctx)
	rows, err := p.s.collectTodoReadRows(ctx, false, false, taskIDs, zoneOf(cfg.Timezone))
	if err != nil {
		return err
	}
	tasks := p.s.projectTodoReads(ctx, rows, p.s.todoViewNow(), nil, cfg, false, false)
	if tasks.err != nil {
		return tasks.err
	}
	byID := make(map[string]modapi.PersonalTodoLinkedTask, len(tasks.tasks))
	for _, row := range tasks.tasks {
		task := row.summary
		byID[string(task.ID)] = modapi.PersonalTodoLinkedTask{ID: task.ID, Title: task.Title, Phase: task.Phase}
	}
	for i, id := range ids {
		for _, linked := range links[id] {
			if task, ok := byID[linked]; ok {
				items[i].LinkedTasks = append(items[i].LinkedTasks, task)
			}
		}
	}
	return nil
}

func (p personalTodoPort) projectOne(ctx context.Context, t Todo) (modapi.PersonalTodo, error) {
	items, err := p.project(ctx, []Todo{t})
	if err != nil {
		return modapi.PersonalTodo{}, err
	}
	if len(items) == 0 {
		return modapi.PersonalTodo{}, modapi.ErrPersonalTodoNotFound
	}
	return items[0], nil
}

func personalTodoItem(t Todo) modapi.PersonalTodo {
	return modapi.PersonalTodo{ID: modapi.PersonalTodoID(t.ID), Title: t.Title, Notes: t.Notes, CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt, DoneAt: modapi.PersonalTodoTimeOf(t.DoneAt), DueAt: modapi.PersonalTodoTimeOf(t.DueAt), DueDate: t.DueDate, RemindAt: modapi.PersonalTodoTimeOf(t.RemindAt),
		RemindedAt: modapi.PersonalTodoTimeOf(t.RemindedAt), Priority: t.Priority, SomedayUntil: modapi.PersonalTodoTimeOf(t.SomedayUntil), RestoredAt: modapi.PersonalTodoTimeOf(t.RestoredAt)}
}

func personalTodoPlan(plan modapi.PersonalTodoPlan, e *db.TodoEdit) error {
	in := todoPlanIn{DueAt: plan.DueAt.RawJSON(), DueDate: plan.DueDate.RawJSON(), RemindAt: plan.RemindAt.RawJSON(), Priority: plan.Priority}
	if err := in.edit(e); err != nil {
		return fmt.Errorf("%w: %w", modapi.ErrPersonalTodoInvalid, err)
	}
	return nil
}

func personalTodoDetailsEdit(plan modapi.PersonalTodoPlan) (edit db.PersonalTodoFieldsEdit, err error) {
	if plan.Section != nil {
		section := strings.TrimSpace(*plan.Section)
		if utf8.RuneCountInString(section) > 64 || strings.ContainsRune(section, 0) {
			return edit, modapi.ErrPersonalTodoInvalid
		}
		edit.Section = &section
	}
	edit.MaterialReceipts, err = taskapp.PersonalTodoMaterialsEdit(plan.MaterialReceipts)
	if err != nil {
		return edit, err
	}
	if plan.Checklist == nil {
		return edit, nil
	}
	if len(plan.Checklist) > 50 {
		return edit, modapi.ErrPersonalTodoInvalid
	}
	steps := make([]modapi.PersonalTodoStep, 0, len(plan.Checklist))
	ids := make(map[string]bool, len(plan.Checklist))
	for _, step := range plan.Checklist {
		id, title := strings.TrimSpace(string(step.ID)), strings.TrimSpace(step.Title)
		if id == "" || title == "" || ids[id] || strings.ContainsRune(id, 0) || strings.ContainsRune(title, 0) {
			return edit, modapi.ErrPersonalTodoInvalid
		}
		ids[id] = true
		steps = append(steps, modapi.PersonalTodoStep{ID: modapi.PersonalTodoStepID(id), Title: title, Done: step.Done})
	}
	edit.Checklist, err = json.Marshal(steps)
	return edit, err
}

func (p personalTodoPort) Create(ctx context.Context, title, notes string, plan modapi.PersonalTodoPlan) (modapi.PersonalTodo, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return modapi.PersonalTodo{}, modapi.ErrPersonalTodoInvalid
	}
	var edit db.TodoEdit
	if err := personalTodoPlan(plan, &edit); err != nil {
		return modapi.PersonalTodo{}, err
	}
	fields, err := personalTodoDetailsEdit(plan)
	if err != nil {
		return modapi.PersonalTodo{}, err
	}
	if err := p.load(ctx); err != nil {
		return modapi.PersonalTodo{}, err
	}
	store, ok := p.s.store().(personalTodoStore)
	if !ok {
		return modapi.PersonalTodo{}, modapi.ErrPersonalTodoUnavailable
	}
	t, err := p.s.putPersonalTodo(ctx, store, newPlannedTodo(title, notes, edit), fields)
	if err != nil {
		return modapi.PersonalTodo{}, err
	}
	p.s.categoryAfterTodoWrite(ctx, t.ID)
	p.s.todosChanged(ctx)
	return p.Get(ctx, modapi.PersonalTodoID(t.ID))
}

func (s *Service) putPersonalTodo(ctx context.Context, store personalTodoCreator, row db.TodoRow, fields db.PersonalTodoFieldsEdit) (Todo, error) {
	s.setCreatedDirection(ctx, &row)
	if err := store.CreatePersonalTodo(ctx, row, fields); err != nil {
		return Todo{}, err
	}
	s.todos.mu.Lock()
	defer s.todos.mu.Unlock()
	return s.addTodoRowLocked(row), nil
}

func (p personalTodoPort) Edit(ctx context.Context, id modapi.PersonalTodoID, in modapi.PersonalTodoEdit) (modapi.PersonalTodo, error) {
	edit := db.TodoEdit{Notes: in.Notes, Done: in.Done.DoneFlag()}
	if in.Title != nil {
		title := strings.TrimSpace(*in.Title)
		if title == "" {
			return modapi.PersonalTodo{}, modapi.ErrPersonalTodoInvalid
		}
		edit.Title = &title
	}
	if err := personalTodoPlan(in.PersonalTodoPlan, &edit); err != nil {
		return modapi.PersonalTodo{}, err
	}
	fields, err := personalTodoDetailsEdit(in.PersonalTodoPlan)
	if err != nil {
		return modapi.PersonalTodo{}, err
	}
	hasDetails := fields.Section != nil || fields.Checklist != nil || fields.MaterialReceipts != nil
	if err := p.load(ctx); err != nil {
		return modapi.PersonalTodo{}, err
	}
	check := func(t Todo) error {
		item, err := p.projectOne(ctx, t)
		if err != nil {
			return err
		}
		if item.ScheduleOnly && (edit.Title != nil || edit.Notes != nil || edit.Done != nil || hasDetails) {
			return modapi.ErrPersonalTodoConflict
		}
		return nil
	}
	if hasDetails {
		if _, ok := p.s.store().(personalTodoStore); !ok {
			return modapi.PersonalTodo{}, modapi.ErrPersonalTodoUnavailable
		}
		edit.PersonalFields = &fields
	}
	if _, err := p.s.editTodoChecked(ctx, string(id), edit, false, nil, check); err != nil {
		return modapi.PersonalTodo{}, personalTodoError(err)
	}
	return p.Get(ctx, id)
}

func (p personalTodoPort) Delete(ctx context.Context, id modapi.PersonalTodoID) error {
	if err := p.load(ctx); err != nil {
		return err
	}
	err := p.s.deleteTodoChecked(ctx, string(id), func(t Todo) error {
		item, err := p.projectOne(ctx, t)
		if err == nil && item.ScheduleOnly {
			return modapi.ErrPersonalTodoConflict
		}
		return err
	})
	return personalTodoError(err)
}

func (p personalTodoPort) Someday(ctx context.Context, id modapi.PersonalTodoID, until modapi.PersonalTodoTime) (modapi.PersonalTodo, error) {
	at := db.SomedayNoDate
	if !until.IsZero() {
		at = until.Time().UTC()
		if !at.After(time.Now()) || at.After(db.SomedayNoDate) {
			return modapi.PersonalTodo{}, modapi.ErrPersonalTodoInvalid
		}
	}
	return p.setSomeday(ctx, id, &at)
}

func (p personalTodoPort) ClearSomeday(ctx context.Context, id modapi.PersonalTodoID) (modapi.PersonalTodo, error) {
	return p.setSomeday(ctx, id, nil)
}

func (p personalTodoPort) setSomeday(ctx context.Context, id modapi.PersonalTodoID, until *time.Time) (modapi.PersonalTodo, error) {
	if _, err := p.getItem(ctx, id); err != nil {
		return modapi.PersonalTodo{}, err
	}
	if _, err := p.s.setTodoSomeday(ctx, string(id), until); err != nil {
		return modapi.PersonalTodo{}, personalTodoError(err)
	}
	return p.Get(ctx, id)
}

func (p personalTodoPort) Restore(ctx context.Context, id modapi.PersonalTodoID) (modapi.PersonalTodo, error) {
	if _, err := p.getItem(ctx, id); err != nil {
		return modapi.PersonalTodo{}, err
	}
	if _, err := p.s.restoreTodo(ctx, string(id)); err != nil {
		return modapi.PersonalTodo{}, personalTodoError(err)
	}
	return p.Get(ctx, id)
}

func (p personalTodoPort) ImportReminders(ctx context.Context, items []modapi.ImportedReminder) (modapi.ReminderImportResult, error) {
	if len(items) > importBatchMax {
		return modapi.ReminderImportResult{}, modapi.ErrPersonalTodoInvalid
	}
	if err := p.load(ctx); err != nil {
		return modapi.ReminderImportResult{}, err
	}
	imports := make([]importedReminder, len(items))
	for i, item := range items {
		imports[i] = importedReminder{ExternalID: string(item.ExternalID), Title: item.Title, Notes: item.Notes, DueAt: item.DueAt.RawJSON(), DueDate: item.DueDate.RawJSON()}
	}
	out, err := p.s.importReminders(ctx, imports)
	if _, ok := errors.AsType[*badImport](err); ok {
		err = fmt.Errorf("%w: %w", modapi.ErrPersonalTodoInvalid, err)
	}
	return modapi.ReminderImportResult(out), err
}

func (p personalTodoPort) Location(ctx context.Context) *time.Location { return p.s.location(ctx) }

func personalTodoError(err error) error {
	switch {
	case errors.Is(err, db.ErrTodoNotFound):
		return modapi.ErrPersonalTodoNotFound
	case errors.Is(err, db.ErrTodoCompleted), errors.Is(err, errOutsideDecisionPending):
		return fmt.Errorf("%w: %w", modapi.ErrPersonalTodoConflict, err)
	default:
		return err
	}
}
