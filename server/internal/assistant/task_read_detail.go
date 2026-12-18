package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/startfailure"
	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type taskDetails struct {
	Task      taskDetailRow                  `json:"task"`
	Criteria  []BriefCriterion               `json:"criteria"`
	Rounds    []assistantwire.TodoRound      `json:"rounds"`
	Results   []assistantwire.TodoResult     `json:"results,omitempty"`
	Recap     *assistantwire.TodoRecap       `json:"recap,omitempty"`
	Decisions []db.TodoDecisionRow           `json:"decisions"`
	Links     []assistantwire.TaskLinkRecord `json:"links,omitempty"`
	Gates     []assistantwire.TaskGateRecord `json:"gates,omitempty"`
	Blocks    []assistantwire.TaskDependent  `json:"blocks,omitempty"` // open tasks waiting for this one (#26743)
	Handoffs  []TodoContextHandoff           `json:"handoffs,omitempty"`
}

type taskDetailRow struct {
	assistantwire.TaskSummary
	Notes           string                           `json:"notes"`
	Origin          string                           `json:"origin,omitempty"`
	PlanID          string                           `json:"plan_id,omitempty"`
	DoneBy          string                           `json:"done_by,omitempty"`
	DoneReason      string                           `json:"done_reason,omitempty"`
	CancelledReason string                           `json:"cancelled_reason,omitempty"`
	ReopenedAt      *time.Time                       `json:"reopened_at,omitempty"`
	SeenAt          *time.Time                       `json:"seen_at,omitempty"`
	StartError      string                           `json:"start_error,omitempty"`
	StartFailure    *startfailure.Failure            `json:"start_failure,omitempty"`
	RetryWith       []string                         `json:"retry_with,omitempty"`
	Quiet           bool                             `json:"quiet"` // always present: strict detail decoders require the key, even when false
	Agents          []TodoAgent                      `json:"agents"`
	Images          []TodoImage                      `json:"images,omitempty"`
	Brief           *TaskBrief                       `json:"brief,omitempty"`
	Supervision     *Supervision                     `json:"supervision,omitempty"`
	Ask             *todoAsk                         `json:"ask,omitempty"`
	DecisionReview  *decisionReview                  `json:"decision_review,omitempty"`
	DecisionLater   *assistantwire.TodoDecisionLater `json:"decision_later,omitempty"`
	Delivery        *TodoDelivery                    `json:"delivery,omitempty"`
	Check           *TodoCheck                       `json:"check,omitempty"`
	ResultReport    *taskResultReport                `json:"result_report,omitempty"`
	Stage           string                           `json:"stage,omitempty"`
	StageKind       string                           `json:"stage_kind,omitempty"`
	RuntimePhase    assistantwire.TaskPhase          `json:"runtime_phase,omitempty"`
	WaitState       *assistantwire.TaskWaitState     `json:"wait_state,omitempty"`
	ExternalRun     *assistantwire.TaskExternalRun   `json:"external_run,omitempty"`
}

// taskStartFailureOf is t's start failure for the task page (startfailure) and the launchers suggested instead, or nil.
func (s *Service) taskStartFailureOf(ctx context.Context, t Todo) (*startfailure.Failure, []string) {
	if t.StartError == "" {
		return nil, nil
	}
	var pt PlanTask
	if p, i, err := s.currentPlanAssignment(ctx, t); err == nil && p != nil && i >= 0 && i < len(p.Tasks) {
		pt = p.Tasks[i]
	}
	f, with := startfailure.Of(t.StartError, pt.ErrorCode, pt.ErrorArgs, s.machineName(pt.Machine), pt.RetryWith, t.failedStart(), t.Origin != "")
	return f.SignedInAgain(ctx, s.models(), pt.Machine, t.DoneAt), with // Retry once signed in there again (#24471)
}

func writeTaskNotFound(w http.ResponseWriter) {
	apierr.WriteCode(w, http.StatusNotFound, assistantwire.CodeTaskNotFound, i18n.Err("assistant-task_reads.not_found"))
}

func (s *Service) extensionTaskAllowed(w http.ResponseWriter, r *http.Request, task Todo, sessions []proto.Session) bool {
	if r.Header.Get(RoleHeader) != roleExtension {
		return true
	}
	v, decided, err := s.extensionTodoVerdict(r.Context(), task.ID, &task, sessionsReadMap(sessions))
	return !writeTaskSubjectRefusal(w, v, decided, err, assistantwire.CodeTaskNotFound, i18n.Err("assistant-task_reads.not_found"))
}

func (s *Service) readTaskDetail(w http.ResponseWriter, r *http.Request) {
	ctx, id := r.Context(), r.PathValue("id")
	ext := r.Header.Get(RoleHeader) == roleExtension
	t, sessions, found, err := s.viewedTodoRuns(ctx, id, ext, false)
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
		return
	}
	if !found {
		writeTaskNotFound(w)
		return
	}
	if !s.extensionTaskAllowed(w, r, t.Todo, sessions) {
		return
	}
	raw, err := json.Marshal(t)
	if err != nil {
		apierr.Write(w, http.StatusInternalServerError, err)
		return
	}
	history, decisions, err := s.readTodoHistory(ctx, raw, sessions, ext)
	if err != nil {
		s.logf("task %s: history: %v", id, err)
		apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
		return
	}
	result := taskDetails{
		Task: taskDetailOf(t, ext), Rounds: nonNilSlice(history.Rounds), Results: history.Results, Recap: history.Recap,
		Decisions: nonNilSlice(decisions), Criteria: taskCriteria(t.Todo),
	}
	if !ext {
		// why its Agent did not start, by code, and what Retry can do (#24265): the task page's card
		result.Task.StartFailure, result.Task.RetryWith = s.taskStartFailureOf(ctx, t.Todo)
	}
	if fullRole(r) {
		if err := s.readTaskRecords(ctx, id, &result); err != nil {
			s.logf("task %s: attached records: %v", id, err)
			apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
			return
		}
	} else if !ext {
		if latest := s.latestTodoContextHandoff(ctx, id); latest != nil {
			result.Handoffs = []TodoContextHandoff{*latest}
		}
	}
	apierr.WriteJSON(w, result)
}

func taskCriteria(t Todo) []BriefCriterion {
	switch {
	case t.Brief != nil:
		return nonNilSlice(briefCriteriaFrom(t, *t.Brief))
	case t.Supervision != nil:
		return nonNilSlice(briefCriteriaFrom(t, TaskBrief{Criteria: t.Supervision.DoneWhen}))
	default:
		return []BriefCriterion{}
	}
}

func taskDetailOf(t listedTodo, ext bool) taskDetailRow {
	row := taskDetailRow{
		TaskSummary: *t.taskSummary, Notes: t.Notes, Origin: t.Origin, PlanID: t.PlanID,
		DoneBy: t.DoneBy, DoneReason: t.DoneReason, CancelledReason: t.CancelledReason,
		ReopenedAt: t.ReopenedAt, SeenAt: t.SeenAt, StartError: t.StartError, Quiet: t.Quiet,
		Agents: nonNilSlice(t.Agents), Brief: t.Brief, Supervision: t.Supervision,
		Stage: t.Stage, StageKind: t.StageKind, RuntimePhase: t.Phase, WaitState: t.WaitState,
		Ask: t.Ask, DecisionReview: t.DecisionReview, Delivery: t.Delivery, Check: t.Check, ResultReport: t.ResultReport, ExternalRun: taskview.ExternalRun(t.ExternalRun),
	}
	// The detail neighborhood resolves direction with the sibling-aware pass; override the summary's pass with it.
	row.EffectiveDirectionID, row.EffectiveDirectionName = wireids.ConversationID(t.EffectiveDirectionID), t.EffectiveDirectionName
	if !ext {
		row.DecisionLater = t.DecisionLater
		row.Images = slices.Clone(t.Images)
		for i := range row.Images {
			row.Images[i].URL = "/api/v1/tasks/" + url.PathEscape(t.ID) + "/images/" + url.PathEscape(row.Images[i].ID) +
				"?" + url.Values{assistantwire.ManagerQuery: {row.Manager.String()}}.Encode()
		}
	}
	return row
}

func (s *Service) readTaskRecords(ctx context.Context, id string, out *taskDetails) error {
	links, err := s.listTaskLinks(ctx, id)
	if err != nil {
		return err
	}
	out.Links = links
	gates, err := s.readTaskGates(ctx, id)
	if err != nil {
		return err
	}
	out.Gates, out.Blocks = gates, s.readTaskBlocks(ctx, id)
	if s.todoHandoffDB() != nil {
		out.Handoffs, err = s.listTodoContextHandoffs(ctx, id)
	}
	return err
}

func (s *Service) readTaskGates(ctx context.Context, id string) ([]assistantwire.TaskGateRecord, error) {
	rows, err := s.listTodoBlockers(ctx, id)
	if err != nil {
		return nil, err
	}
	gates := make([]assistantwire.TaskGateRecord, 0, len(rows))
	for _, row := range rows {
		gates = append(gates, taskGateRecord(row))
	}
	return taskview.NameGateTargets(gates, s.resolveBlockerTodos(ctx, taskview.TodoDoneTargets(len(rows), func(i int) (string, string, string, string) {
		return rows[i].TodoID, rows[i].Kind, rows[i].TargetRef, rows[i].State
	}))), nil
}

// readTaskBlocks is the open tasks waiting for task id to be done, for its page's Blocks (#26743).
func (s *Service) readTaskBlocks(ctx context.Context, id string) []assistantwire.TaskDependent {
	st := s.todoBlockerDB()
	if st == nil {
		return nil
	}
	rows, err := st.ListActiveTodoBlockersByTarget(ctx, id)
	if err != nil {
		s.logf("task %s: what waits for it: %v", id, err)
	}
	return taskview.Dependents(len(rows), func(i int) (string, string) { return rows[i].TodoID, rows[i].Kind }, func(id string) (string, bool) {
		t, ok := s.todoNow(id)
		return t.Title, ok && t.DoneAt == nil
	})
}

func taskGateRecord(g db.TodoBlockerRow) assistantwire.TaskGateRecord {
	gate := assistantwire.TaskGateRecord{
		ID: assistantwire.TodoBlockerID(g.ID), Kind: assistantwire.TaskGateKind(g.Kind), Target: g.TargetRef,
		Condition: assistantwire.TaskGateCondition(g.ConditionJSON), State: assistantwire.TaskGateState(g.State), EdgeEpoch: g.EdgeEpoch,
		CreatedAt: g.CreatedAt, UpdatedAt: g.UpdatedAt,
	}
	if g.ResolvedAt != nil {
		gate.ResolvedAt = *g.ResolvedAt
	}
	return gate
}
