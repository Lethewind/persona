package rolepipeline

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/reqbody"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

const rolePipelineBodyMost = 64 << 10

// RouteHost is the manager side of the collaboration pipeline routes. The root package implements these narrow
// operations with its Service; the route bodies stay in this component.
type RouteHost interface {
	HandleTodoAndTask(todoRoute, taskRoute string, fn http.HandlerFunc)
	Handle(pattern string, fn http.HandlerFunc)
	FullRole(r *http.Request) bool
	Enabled(ctx context.Context) bool
	Load(ctx context.Context, todoID string) (*assistantwire.RolePipeline, error)
	EnsureTodosLoaded(ctx context.Context) error
	TodoOpen(ctx context.Context, todoID string) bool
	CreateDocument(ctx context.Context, todoID string, in assistantwire.RolePipelineStartRequest, now time.Time) (*assistantwire.RolePipeline, error)
	BeginPersonal(ctx context.Context, todoID string, p *assistantwire.RolePipeline, device string) (*assistantwire.RolePipeline, error)
	Dispatch(ctx context.Context, todoID string, p *assistantwire.RolePipeline) error
	MarkReview(ctx context.Context, todoID string, p *assistantwire.RolePipeline, now time.Time) error
	Save(ctx context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error)
	ReleaseSeats(ctx context.Context, todoID string, seats []assistantwire.RolePipelineVerifySeat)
	ApplyReceipt(ctx context.Context, todoID string, in assistantwire.RolePipelineReceipt, expected int64, now time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error)
	HotSwap(ctx context.Context, todoID string, in assistantwire.RolePipelineHotSwapRequest, now time.Time) (*assistantwire.RolePipeline, error)
	CollaborationRoles(ctx context.Context) []assistantwire.CollaborationRole
	PersonalAgents(ctx context.Context) []assistantwire.RolePersonalAgent
	CurrentMachine(todoID string) string
}

// RegisterRoutes installs the collaboration pipeline HTTP routes on the manager.
func RegisterRoutes(s RouteHost, sanitizeDevice func(string) string) {
	s.HandleTodoAndTask(assistantwire.RouteTodoRolePipelineDispatch, assistantwire.RouteTaskRolePipelineDispatch, func(w http.ResponseWriter, r *http.Request) {
		device := DispatchDevice(r, sanitizeDevice)
		if device == "" {
			apierr.Write(w, http.StatusForbidden, requestrole.ErrAnswerOnly)
			return
		}
		ctx := r.Context()
		if !s.Enabled(ctx) {
			WriteHTTPError(w, ErrOff)
			return
		}
		var in struct {
			Revision int64 `json:"expected_revision"`
		}
		if err := decodeRoleBody(w, r, &in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if err := s.EnsureTodosLoaded(ctx); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		id := r.PathValue("id")
		p, err := s.Load(ctx, id)
		if err != nil {
			WriteHTTPError(w, err)
			return
		}
		if !s.TodoOpen(ctx, id) || !PersonalStage(p) || p.Revision != in.Revision || p.PersonalTurn == nil || p.PersonalTurn.ID != "" {
			WriteHTTPError(w, ErrConflict)
			return
		}
		saved, err := s.BeginPersonal(ctx, id, p, device)
		if err != nil {
			WriteHTTPError(w, err)
			return
		}
		apierr.WriteJSON(w, assistantwire.RolePipelineResponse{Pipeline: saved})
	})
	s.HandleTodoAndTask(assistantwire.RouteTodoRolePipeline, assistantwire.RouteTaskRolePipeline, func(w http.ResponseWriter, r *http.Request) {
		if !s.FullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot read a pipeline"))
			return
		}
		if !s.Enabled(r.Context()) {
			apierr.WriteCode(w, http.StatusConflict, "collaboration_roles_off", ErrOff)
			return
		}
		p, err := s.Load(r.Context(), r.PathValue("id"))
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		if p == nil {
			apierr.WriteCode(w, http.StatusNotFound, "pipeline_not_found", ErrNotFound)
			return
		}
		apierr.WriteJSON(w, assistantwire.RolePipelineResponse{Pipeline: p})
	})
	s.HandleTodoAndTask(assistantwire.RouteTodoRolePipelineStart, assistantwire.RouteTaskRolePipelineStart, func(w http.ResponseWriter, r *http.Request) {
		if !s.FullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot change a pipeline"))
			return
		}
		ctx := r.Context()
		if !s.Enabled(ctx) {
			apierr.WriteCode(w, http.StatusConflict, "collaboration_roles_off", ErrOff)
			return
		}
		var in assistantwire.RolePipelineStartRequest
		if err := decodeRoleBody(w, r, &in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if err := s.EnsureTodosLoaded(ctx); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		id := r.PathValue("id")
		if !s.TodoOpen(ctx, id) {
			apierr.WriteCode(w, http.StatusConflict, "todo_not_open", errors.New("the to-do is not open"))
			return
		}
		p, err := s.CreateDocument(ctx, id, in, time.Now())
		if err == nil {
			if PersonalStage(p) {
				p, err = s.BeginPersonal(ctx, id, p, DispatchDevice(r, sanitizeDevice))
			} else {
				err = s.Dispatch(ctx, id, p)
			}
		}
		if err != nil {
			WriteHTTPError(w, err)
			return
		}
		apierr.WriteJSON(w, assistantwire.RolePipelineResponse{Pipeline: p})
	})
	s.HandleTodoAndTask(assistantwire.RouteTodoRolePipelineReceipt, assistantwire.RouteTaskRolePipelineReceipt, func(w http.ResponseWriter, r *http.Request) {
		if !s.FullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot change a pipeline"))
			return
		}
		ctx := r.Context()
		if !s.Enabled(ctx) {
			apierr.WriteCode(w, http.StatusConflict, "collaboration_roles_off", ErrOff)
			return
		}
		var in assistantwire.RolePipelineReceiptRequest
		if err := decodeRoleBody(w, r, &in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		id := r.PathValue("id")
		saved, decision, err := s.ApplyReceipt(ctx, id, in.Receipt, in.ExpectedRevision, time.Now())
		// Only a matching, already committed receipt may retry the ledger write. Keep revision conflicts intact.
		if errors.Is(err, ErrInvalid) && matchesFinalReport(saved, in.Receipt) {
			decision = assistantwire.RolePipelineDecision{Accepted: true, WaitReview: true, State: saved.State, NextStage: saved.Current}
			err = nil
		}
		if err != nil {
			WriteHTTPError(w, err)
			return
		}
		if decision.WaitReview {
			if err := s.MarkReview(ctx, id, saved, time.Now()); err != nil {
				WriteHTTPError(w, fmt.Errorf("receipt recorded, but review could not be started: %w", err))
				return
			}
		}
		if decision.Rework || (decision.Accepted && !decision.Waiting && decision.State == assistantwire.RolePipelineRunning) {
			if err := s.Dispatch(ctx, id, saved); err != nil {
				WriteHTTPError(w, fmt.Errorf("receipt recorded, but the next stage could not be dispatched: %w", err))
				return
			}
		}
		apierr.WriteJSON(w, assistantwire.RolePipelineResponse{Pipeline: saved, Decision: &decision})
	})
	s.HandleTodoAndTask(assistantwire.RouteTodoRolePipelineHotSwap, assistantwire.RouteTaskRolePipelineHotSwap, func(w http.ResponseWriter, r *http.Request) {
		if !s.FullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot change a pipeline"))
			return
		}
		ctx := r.Context()
		if !s.Enabled(ctx) {
			apierr.WriteCode(w, http.StatusConflict, "collaboration_roles_off", ErrOff)
			return
		}
		var in assistantwire.RolePipelineHotSwapRequest
		if err := decodeRoleBody(w, r, &in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		p, err := s.HotSwap(ctx, r.PathValue("id"), in, time.Now())
		if err != nil {
			WriteHTTPError(w, err)
			return
		}
		apierr.WriteJSON(w, assistantwire.RolePipelineResponse{Pipeline: p})
	})
	s.HandleTodoAndTask(assistantwire.RouteTodoRolePipelineCancel, assistantwire.RouteTaskRolePipelineCancel, func(w http.ResponseWriter, r *http.Request) {
		if !s.FullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot change a pipeline"))
			return
		}
		ctx := r.Context()
		if !s.Enabled(ctx) {
			apierr.WriteCode(w, http.StatusConflict, "collaboration_roles_off", ErrOff)
			return
		}
		id := r.PathValue("id")
		p, err := s.Load(ctx, id)
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		if p == nil {
			apierr.WriteCode(w, http.StatusNotFound, "pipeline_not_found", ErrNotFound)
			return
		}
		if p.State == assistantwire.RolePipelinePendingReview || p.State == assistantwire.RolePipelineCompleted || p.State == assistantwire.RolePipelineCancelled {
			apierr.WriteCode(w, http.StatusConflict, "pipeline_not_running", errors.New("the pipeline is not running"))
			return
		}
		p.State = assistantwire.RolePipelineCancelled
		p.PersonalTurn = nil
		saved, err := s.Save(ctx, p, p.Revision, time.Now())
		if err != nil {
			WriteHTTPError(w, err)
			return
		}
		if p.Current >= 0 && p.Current < len(saved.Stages) {
			s.ReleaseSeats(ctx, id, saved.Stages[p.Current].VerifySeats)
		}
		apierr.WriteJSON(w, assistantwire.RolePipelineResponse{Pipeline: saved})
	})
	s.Handle(assistantwire.RouteTodoRolePipelineRoleCatalog, func(w http.ResponseWriter, r *http.Request) {
		if !s.FullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot read the role catalog"))
			return
		}
		ctx := r.Context()
		out := assistantwire.CollaborationRolesResponse{Roles: s.CollaborationRoles(ctx)}
		if r.URL.Query().Get("personal_agents") == "1" && DispatchDevice(r, sanitizeDevice) != "" && s.Enabled(ctx) {
			out.PersonalAgents = s.PersonalAgents(ctx)
		}
		apierr.WriteJSON(w, out)
	})
	s.Handle(assistantwire.RouteTodoRolePipelineRoleConfig, func(w http.ResponseWriter, r *http.Request) {
		if !s.FullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot change the role catalog"))
			return
		}
		var in assistantwire.CollaborationRolesConfigRequest
		if err := decodeRoleBody(w, r, &in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		apierr.WriteJSON(w, assistantwire.CollaborationRolesResponse{Roles: s.CollaborationRoles(r.Context())})
	})
}

func decodeRoleBody(w http.ResponseWriter, r *http.Request, v any) error {
	return reqbody.Decode(w, r, v, rolePipelineBodyMost)
}
