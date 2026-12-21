package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistant/reqbody"
	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/tododir"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

type taskToolTarget struct {
	ID assistantwire.TaskID `json:"id"`
}

func (s *Service) toolKernelTask(ctx context.Context, machine, self, name string, args json.RawMessage) (string, error) {
	switch name {
	case "task_list":
		return s.toolTaskList(ctx, args)
	case "task_get":
		return taskview.TaskGet(args, func(one json.RawMessage) (string, error) { return s.toolTaskGet(ctx, self, one) }) // ids (#36519)
	case "task_create":
		return s.toolTaskCreate(ctx, machine, self, args)
	case "task_update":
		return s.toolTaskUpdate(ctx, machine, self, args)
	case "task_complete", "task_reopen":
		return s.toolTodo(ctx, machine, self, name, args)
	case "task_delete":
		return s.toolTodo(ctx, machine, self, "todo_delete", args)
	case "task_gates":
		return s.toolTaskGates(ctx, machine, self, args)
	case "task_links":
		return s.toolTaskLinks(ctx, machine, self, args)
	case "task_decisions":
		return s.toolTaskDecisions(ctx, machine, self, args)
	case "task_external_run":
		return s.toolTaskExternalRun(ctx, machine, self, args)
	default:
		return "", fmt.Errorf("unknown tool %s", name)
	}
}

func (s *Service) toolTaskList(ctx context.Context, args json.RawMessage) (string, error) {
	var in struct {
		Filter assistantwire.TaskListFilter  `json:"filter"`
		Query  string                        `json:"query"`
		Limit  *int                          `json:"limit"`
		Cursor *assistantwire.TaskPageCursor `json:"cursor"`
	}
	if err := reqbody.DecodeTaskListArgs(args, &in, "filter, query, limit, cursor"); err != nil {
		return "", err
	}
	filter := in.Filter
	switch filter {
	case "":
		filter = assistantwire.TaskListFilterActive
	case "all":
		filter = assistantwire.TaskListFilterAll
	}
	q := url.Values{"filter": {string(filter)}, "q": {in.Query}}
	if in.Limit != nil {
		q.Set("limit", strconv.Itoa(*in.Limit))
	}
	if in.Cursor != nil {
		q.Set("cursor", in.Cursor.String())
	}
	page, err := assistantwire.ReadTaskPage(q)
	if err != nil {
		return "", reqbody.TaskListPageError(assistantwire.TaskPageErrorCode(err), err)
	}

	cfg, _ := s.settingsLastGood(ctx)
	rows, _, err := s.readTaskListProjection(ctx, cfg)
	if err != nil {
		return "", err
	}

	result := assistantwire.TaskList{Tasks: make([]assistantwire.TaskSummary, 0, len(rows))}
	for _, row := range rows {
		summary := *row.taskSummary
		taskview.Count(&result.Counts, summary.Phase)
		if page.Shows(summary.Phase, row.Title, row.Notes) {
			result.Tasks = append(result.Tasks, summary)
		}
	}
	result.Tasks, result.NextCursor = page.Slice(result.Tasks, false)
	return taskview.ReplyJSON(result, nil)
}

func (s *Service) toolTaskGet(ctx context.Context, self string, args json.RawMessage) (string, error) {
	var in struct {
		taskToolTarget
		View string `json:"view"`
	}
	if err := reqbody.DecodeTaskArgsWithAlias(args, &in, "id", "todo_id", "id*, view"); err != nil {
		return "", err
	}
	t, _, found, err := s.viewedTodoRuns(ctx, strings.TrimSpace(in.ID.String()), false, false)
	if err != nil {
		return "", err
	}
	if !found {
		return "", db.ErrTodoNotFound
	}
	outward := isOutwardReader(ctx)
	detail := taskDetailOf(t, outward)
	var links []assistantwire.TaskLinkRecord
	if !outward {
		links, err = s.listTaskLinks(ctx, t.ID)
		if err != nil {
			return "", err
		}
		detail.StartFailure, detail.RetryWith = s.taskStartFailureOf(ctx, t.Todo)
	}
	return taskview.TaskGetReply(in.View, struct {
		Task     taskDetailRow                  `json:"task"`
		Criteria []BriefCriterion               `json:"criteria"`
		Links    []assistantwire.TaskLinkRecord `json:"links,omitempty"`
		Review   json.RawMessage                `json:"review,omitempty"`
	}{detail, taskCriteria(t.Todo), links, s.taskReviewState(ctx, self, t.Todo, outward)})
}

// taskReviewState is task_get's review hint for open supervised task t, asked from conversation self (#36515).
func (s *Service) taskReviewState(ctx context.Context, self string, t Todo, outward bool) json.RawMessage {
	if v := t.Supervision; v != nil && t.DoneAt == nil && !outward {
		return taskview.ReviewStateOf(v.Supervisor, s.canReviewLedger(ctx, self, t, v), s.staleAcceptRefusalAtWork(t.ID, reviewAccepted, true, true, v.ResumedAt) != nil)
	}
	return nil
}

func (s *Service) toolTaskCreate(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	var in struct {
		Title     string  `json:"title"`
		Notes     string  `json:"notes"`
		WaitingOn *string `json:"waiting_on"`
	}
	if err := reqbody.DecodeTaskArgs(args, &in, "title*, notes, waiting_on"); err != nil {
		return "", err
	}
	title := strings.TrimSpace(in.Title)
	wait, err := tododir.ExternalWait(in.WaitingOn)
	if err != nil || title == "" {
		return "", cmp.Or(err, errors.New("title is required"))
	}
	if ok, outcome, err := s.confirmOutbound(ctx, machine, self, "task_create", title+"\n"+in.Notes, title, args); err != nil || !ok {
		return todoNotAllowed(outcome, err)
	}
	row := s.newTaskTodoRow(ctx, "todo_"+randomHex(8), title, in.Notes, self, "", "", "", "", "")
	row.ItemType, row.OwnerRequested = db.ItemTypeTask, s.verifiedOwnerRequestTurn(ctx, machine, self)
	wait.Apply(&row, row.CreatedAt)
	task, err := s.insertTodo(ctx, row)
	if err != nil {
		return "", err
	}
	task = s.reconcileUndispatchedWait(ctx, task, task.UpdatedAt)
	return tododir.TaskReply(assistantwire.TaskWriteReply{Task: s.taskWritten(task)}, s.savedStatus(ctx, task.ID))
}

func (s *Service) toolTaskUpdate(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	var in struct {
		taskToolTarget
		Title     *string `json:"title"`
		Notes     *string `json:"notes"`
		Quiet     *bool   `json:"quiet"`
		WaitingOn *string `json:"waiting_on"`
	}
	if err := reqbody.DecodeTaskArgsWithAlias(args, &in, "id", "todo_id", "id*, title, notes, quiet, waiting_on"); err != nil {
		return "", err
	}
	edit, err := tododir.ExternalWait(in.WaitingOn)
	if err != nil || in.Title == nil && in.Notes == nil && in.Quiet == nil && in.WaitingOn == nil {
		return "", cmp.Or(err, errors.New("provide title, notes, quiet or waiting_on to update"))
	}
	if in.Title != nil {
		title := strings.TrimSpace(*in.Title)
		if title == "" {
			return "", errors.New("title cannot be empty")
		}
		in.Title = &title
	}
	task, err := s.taskToolTodo(ctx, in.ID)
	if err != nil {
		return "", err
	}
	if ok, outcome, err := s.confirmOutbound(ctx, machine, self, "task_update", string(args), task.Title, args); err != nil || !ok {
		return todoNotAllowed(outcome, err)
	}
	if edit.WaitingKind != nil && *edit.WaitingKind == db.WaitingKindExternal && len(task.Agents) == 0 && task.Origin == "" && task.ConversationID == "" {
		edit.ConversationID = &self
	}
	edit.Title, edit.Notes, edit.Quiet = in.Title, in.Notes, in.Quiet
	task, err = s.editTodo(ctx, task.ID, edit)
	if err != nil {
		return "", err
	}
	task = s.reconcileUndispatchedWait(ctx, task, task.UpdatedAt)
	return tododir.TaskReply(assistantwire.TaskWriteReply{Task: s.taskWritten(task)}, s.savedStatus(ctx, task.ID))
}

// savedStatus is the owner-visible Tasks-row status ("Waiting · the deploy") the write reply reports directly.
// Readback failure returns tododir.StatusUnavailable (one bounded read allowed), never an empty "not saved".
func (s *Service) savedStatus(ctx context.Context, id string) string {
	if t, _, found, err := s.viewedTodoRuns(ctx, id, false, false); err == nil && found && t.taskSummary != nil {
		return inboxview.FormatTaskReceiptStatus(i18n.En, *t.taskSummary)
	}
	return tododir.StatusUnavailable
}

func (s *Service) taskToolTodo(ctx context.Context, id assistantwire.TaskID) (Todo, error) {
	task, found, err := s.todo(ctx, strings.TrimSpace(id.String()))
	if err == nil && !found {
		err = db.ErrTodoNotFound
	}
	return task, err
}
