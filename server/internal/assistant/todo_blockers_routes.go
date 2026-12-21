package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/task/gates"
	"github.com/nwverse/persona/server/internal/assistant/todo/topology"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

const maxTodoBlockerBody = 64 << 10

type addTodoBlockerRequest struct {
	Kind      string `json:"kind"`
	TargetRef string `json:"target_ref"`
}

type todoBlockerHTTPItem struct {
	assistantwire.TodoActiveBlocker
	// The mutation response has always included the initial zero attempt count.
	Attempts int `json:"attempts"`
}

type addTodoBlockerResponse struct {
	Blocker todoBlockerHTTPItem `json:"blocker"`
}

// todoBlockersRoutes registers manual blocker routes for to-dos and Core tasks.
func (s *Service) todoBlockersRoutes() {
	s.handleTodoAndTask("POST /api/v1/todos/{id}/blockers", assistantwire.RouteTaskAddGate, func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot modify todos"))
			return
		}
		ctx := r.Context()
		core := taskItemRequest(r)
		if !s.todosReadable(ctx, w) {
			return
		}
		todoID := strings.TrimSpace(r.PathValue("id"))
		todo, ok := s.todoNow(todoID)
		if !ok {
			writeTaskItemNotFound(w, r)
			return
		}
		if todo.DoneAt != nil || todo.Cancelled() {
			apierr.Write(w, http.StatusConflict, db.ErrTodoCompleted)
			return
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxTodoBlockerBody))
		var row *db.TodoBlockerRow
		var err error
		if core {
			var in assistantwire.TaskGateInput
			if err := dec.Decode(&in); err != nil {
				apierr.Write(w, http.StatusBadRequest, err)
				return
			}
			row, err = s.addTaskGate(ctx, todoID, in)
		} else {
			var in addTodoBlockerRequest
			if err := dec.Decode(&in); err != nil {
				apierr.Write(w, http.StatusBadRequest, err)
				return
			}
			row, err = s.AddTodoBlocker(ctx, todoID, strings.TrimSpace(in.Kind), in.TargetRef, "")
		}
		if err != nil {
			writeTopologyError(w, err)
			return
		}
		if row == nil {
			apierr.Write(w, http.StatusServiceUnavailable, errors.New("todo blockers store unavailable"))
			return
		}
		if core {
			apierr.WriteJSON(w, assistantwire.TaskGateReply{Gate: gates.Record(*row)})
			return
		}
		s.todosChanged(ctx)
		apierr.WriteJSON(w, addTodoBlockerResponse{
			Blocker: todoBlockerHTTPItem{
				TodoActiveBlocker: assistantwire.TodoActiveBlocker{
					ID:        assistantwire.TodoBlockerID(row.ID),
					Kind:      wireBlockerKind(row.Kind),
					TargetRef: row.TargetRef,
					State:     wireBlockerState(row.State),
				},
				Attempts: row.Attempts,
			},
		})
	})

	s.handleTodoAndTask("DELETE /api/v1/todos/{id}/blockers/{blockerId}", assistantwire.RouteTaskRemoveGate, s.finishTodoBlockerRoute(false))
	s.handleTodoAndTask("POST /api/v1/todos/{id}/blockers/{blockerId}/satisfy", assistantwire.RouteTaskSatisfyGate, s.finishTodoBlockerRoute(true))
	s.handleTask(assistantwire.RouteTaskListGates, s.getTaskGates)
}

func (s *Service) addTaskGate(ctx context.Context, id string, in assistantwire.TaskGateInput) (*db.TodoBlockerRow, error) {
	row, err := s.bindTodoBlocker(ctx, id, string(in.Kind), in.Target, string(in.Condition))
	if err == nil && row != nil {
		if t, ok := s.todoNow(id); ok {
			s.reconcileUndispatchedWait(ctx, t, time.Now())
		}
		s.todosChanged(ctx)
	}
	return row, err
}

func wireBlockerKind(kind string) assistantwire.TodoActiveBlockerKind {
	if kind == topology.PRMerged {
		return assistantwire.TodoActiveBlockerKindExternalPr
	}
	return assistantwire.TodoActiveBlockerKind(kind)
}

func wireBlockerState(state string) assistantwire.TodoBlockerState {
	if state == db.TodoBlockerStateSatisfied {
		return assistantwire.TodoBlockerStateResolved
	}
	return assistantwire.TodoBlockerState(state)
}

func (s *Service) finishTodoBlockerRoute(manual bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot modify todos"))
			return
		}
		ctx := r.Context()
		core := taskItemRequest(r)
		if !s.todosReadable(ctx, w) {
			return
		}
		id, blocker := strings.TrimSpace(r.PathValue("id")), strings.TrimSpace(r.PathValue("blockerId"))
		if core {
			blocker = strings.TrimSpace(r.PathValue("gid"))
		}
		if err := s.finishTodoBlocker(ctx, id, blocker, manual); err != nil {
			writeTopologyError(w, err)
			return
		}
		apierr.WriteJSON(w, assistantwire.TaskWriteOK{OK: true})
	}
}

func (s *Service) finishTodoBlocker(ctx context.Context, id, blocker string, manual bool) error {
	last, err := s.finishExplicitBlocker(ctx, id, blocker, manual)
	if err != nil || last == nil {
		return err
	}
	if manual {
		s.refreshTodoFreshness(ctx, last.TodoID)
	}
	s.todosChanged(ctx)
	if receipts, ok := s.todoBlockerDB().(todoBlockerReceiptStore); ok {
		if err := s.replayTodoBlockerWakes(ctx, receipts); err != nil {
			s.logf("todo %s: queue blocker wake: %v", id, err)
		}
	} else {
		s.emitTodoBlockerWake(ctx, todoBlockerWake{last: *last})
	}
	s.sweepAdmissionQueue(ctx)
	return nil
}

func (s *Service) getTaskGates(w http.ResponseWriter, r *http.Request) {
	id, ok := s.ownerTaskID(w, r)
	if !ok {
		return
	}
	gates, err := s.readTaskGates(r.Context(), id)
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
		return
	}
	apierr.WriteJSON(w, assistantwire.TaskGatesReply{Gates: gates})
}

func (s *Service) finishExplicitBlocker(ctx context.Context, todoID, blockerID string, manual bool) (*db.TodoBlockerRow, error) {
	var settled *db.TodoBlockerRow
	_, err := s.writeTodoTopology(ctx, nil, func(w *todoTopologyWrite) error {
		if _, ok := s.todoNow(todoID); !ok {
			return db.ErrTodoNotFound
		}
		if err := w.lockTodos(ctx, []string{todoID}); err != nil {
			return err
		}
		st := w.blockers()
		if st == nil {
			return errTodosUnavailable
		}
		rows, err := st.Blockers(ctx, todoID)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if row.ID != blockerID {
				continue
			}
			if manual && row.Kind != topology.ManualWait {
				return topologyBadRequestError{errors.New("only a manual wait can be confirmed directly")}
			}
			if row.State != db.TodoBlockerStateActive {
				return nil
			}
			if manual {
				if w.pg != nil {
					settled, err = w.pg.Observe(ctx, row, w.at, nil)
				} else {
					settled, err = s.observeBlocker(ctx, row, w.at, nil)
				}
				return err
			}
			settled, err = st.Remove(ctx, row, true)
			if err != nil || settled == nil || !row.LegacyAfter {
				return err
			}
			return w.projectAfter(ctx, row.TodoID)
		}
		return topology.ErrBlockerNotFound
	})
	return settled, err
}
