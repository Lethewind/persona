package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/todohandoff"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// A handoff keeps the exact context a continuation carries and the outcome of its launch.
const (
	handoffStrategyFreshFull          = "fresh_full_summary"
	handoffStrategyOriginalRerun      = "rerun_original_request"
	handoffStrategySameProfileRefresh = "same_profile_refresh"
	handoffGeneratorDeterministicV1   = "deterministic_v1"
	handoffGeneratorDeterministicV2   = "deterministic_v2"

	handoffDeliveryPending  = "pending"
	handoffDeliveryAccepted = "accepted"
	handoffDeliveryRejected = "rejected"
	handoffDeliveryUnknown  = "unknown"
)

type (
	TodoContextHandoff     = assistantwire.TodoContextHandoff
	HandoffSourceRange     = assistantwire.HandoffSourceRange
	HandoffGap             = assistantwire.HandoffGap
	todoHandoffRecordStore = todohandoff.Store
)

func (s *Service) todoHandoffDB() todoHandoffRecordStore {
	if st, ok := s.store().(todoHandoffRecordStore); ok {
		return st
	}
	return s.handoffs
}

func (s *Service) persistTodoContextHandoff(ctx context.Context, h TodoContextHandoff) (TodoContextHandoff, bool, error) {
	return todohandoff.NewRepository(s.todoHandoffDB()).Save(ctx, h)
}

func (s *Service) recordTodoHandoffDelivery(ctx context.Context, id, machine, session, agent, status, detail string) (TodoContextHandoff, error) {
	return todohandoff.NewRepository(s.todoHandoffDB()).RecordDelivery(ctx, id, machine, session, agent, status, detail, time.Now().UTC())
}

func (s *Service) getTodoContextHandoff(ctx context.Context, id string) (*TodoContextHandoff, error) {
	return todohandoff.NewRepository(s.todoHandoffDB()).Get(ctx, id)
}

func (s *Service) getTodoContextHandoffByOp(ctx context.Context, todoID, operationID string) (*TodoContextHandoff, error) {
	return todohandoff.NewRepository(s.todoHandoffDB()).GetByOperation(ctx, todoID, operationID)
}

func (s *Service) listTodoContextHandoffs(ctx context.Context, todoID string) ([]TodoContextHandoff, error) {
	return todohandoff.NewRepository(s.todoHandoffDB()).List(ctx, todoID)
}

func (s *Service) latestTodoContextHandoff(ctx context.Context, todoID string) *TodoContextHandoff {
	return todohandoff.NewRepository(s.todoHandoffDB()).Latest(ctx, todoID)
}

func nonNilSlice[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

type todoHandoffPostRequest struct {
	OperationID           string `json:"operation_id"`
	Machine               string `json:"machine"`
	Launcher              string `json:"launcher"`
	Tier                  string `json:"tier,omitempty"`
	Model                 string `json:"model,omitempty"`
	Effort                string `json:"effort,omitempty"`
	Speed                 string `json:"speed,omitempty"`
	Prompt                string `json:"prompt,omitempty"`
	Permission            string `json:"permission,omitempty"`
	Preview               bool   `json:"preview,omitempty"`
	Rerun                 bool   `json:"rerun,omitempty"`
	Regenerate            bool   `json:"regenerate,omitempty"`
	DeferOnMissingSources bool   `json:"defer_on_missing_sources,omitempty"`

	// Set only by the batch worker. An HTTP request for a single to-do cannot choose a different predecessor.
	expectedSource SessionRef
	dispatchCheck  func(context.Context) error
	qualityNext    bool
}

func (s *Service) todoHandoffRoutes() {
	// GET /api/v1/todos/{id}/handoffs: inspect all persisted context handoff artifacts for a to-do.
	// Full owner credentials only; extensions cannot read predecessor transcript/diff handoffs.
	s.handleTodoAndTask("GET /api/v1/todos/{id}/handoffs", assistantwire.RouteTaskListHandoffs, func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("full credentials required to inspect to-do handoffs"))
			return
		}
		id := r.PathValue("id")
		if !s.todosReadable(r.Context(), w) {
			return
		}
		if _, ok := s.todoNow(id); !ok {
			apierr.WriteCode(w, http.StatusNotFound, "todo_not_found", i18n.Err("assistant-todos.not_found"))
			return
		}
		list, err := s.listTodoContextHandoffs(r.Context(), id)
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"handoffs": list})
	})

	// POST /api/v1/todos/{id}/handoff: owner-approved continuation or fresh role rerun without a predecessor reply.
	s.handleTodoAndTask("POST /api/v1/todos/{id}/handoff", assistantwire.RouteTaskHandoff, func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("full credentials required to hand off a to-do"))
			return
		}
		var req todoHandoffPostRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 65536))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		res, status, code, err := s.executeOwnerTodoHandoff(ownerStart(r.Context()), r.PathValue("id"), req)
		if err != nil {
			if res != nil {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error":   err.Error(),
					"code":    code,
					"handoff": res,
				})
				return
			}
			if code != "" {
				apierr.WriteCode(w, status, code, err)
				return
			}
			apierr.Write(w, status, err)
			return
		}
		if status != 0 && status != http.StatusOK {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			payload := map[string]any{"handoff": res}
			if code != "" {
				payload["code"] = code
			}
			_ = json.NewEncoder(w).Encode(payload)
			return
		}
		apierr.WriteJSON(w, map[string]any{"handoff": res})
	})
}
