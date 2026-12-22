package routes

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func TestResultHandlerKeepsBothOwnerRoutes(t *testing.T) {
	const legacy = "POST /api/v1/todos/{id}/send-result"
	for _, route := range []struct {
		name    string
		pattern string
		path    string
	}{
		{"todo", legacy, "/api/v1/todos/task-1/send-result"},
		{"task", assistantwire.RouteTaskSendResult, "/api/v1/tasks/task-1/send-result"},
	} {
		t.Run(route.name, func(t *testing.T) {
			for _, tc := range []struct {
				name, role, body    string
				state               assistantwire.TaskResultState
				stopped             bool
				releaseErr, loadErr error
				status, calls       int
			}{
				{name: "answer only", role: "watch", status: http.StatusForbidden},
				{name: "invalid result", body: `{"result_id":""}`, status: http.StatusBadRequest},
				{name: "stopped service", stopped: true, status: http.StatusServiceUnavailable},
				{name: "unavailable store", loadErr: errUnavailable, status: http.StatusServiceUnavailable},
				{name: "no task", releaseErr: db.ErrTodoNotFound, status: http.StatusNotFound, calls: 1},
				{name: "stale result", releaseErr: taskapp.ErrTaskResultChanged, status: http.StatusConflict, calls: 1},
				{name: "unavailable receipt", releaseErr: errUnavailable, status: http.StatusServiceUnavailable, calls: 1},
				{name: "sending", state: assistantwire.TaskResultSending, status: http.StatusAccepted, calls: 1},
				{name: "already sent", state: assistantwire.TaskResultDelivered, status: http.StatusOK, calls: 1},
			} {
				t.Run(tc.name, func(t *testing.T) {
					h := newHost(t)
					h.loadErr = tc.loadErr
					c := New(h, assistantwire.AssistantID)
					calls := 0
					track := func(ctx context.Context, id string) (context.Context, func(), bool) {
						if id != "task-1" {
							t.Errorf("track called with %q", id)
						}
						return ctx, func() {}, !tc.stopped
					}
					handler := c.ResultHandler(track, func(_ context.Context, id string, result assistantwire.TaskResultID) (*assistantwire.TaskResultReport, error) {
						calls++
						if id != "task-1" || result != "result-1" {
							t.Errorf("release called with %q, %q", id, result)
						}
						return &assistantwire.TaskResultReport{ID: result, State: tc.state}, tc.releaseErr
					})
					c.HandleWave0S1(legacy, handler)
					body := tc.body
					if body == "" {
						body = `{"result_id":"result-1"}`
					}
					w := serve(t, h, route.pattern, route.path, tc.role, body)
					if w.Code != tc.status || calls != tc.calls {
						t.Fatalf("got HTTP %d and %d release calls (%s), want HTTP %d and %d calls", w.Code, calls, w.Body, tc.status, tc.calls)
					}
					if tc.state != "" {
						var report assistantwire.TaskResultReport
						if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil || report.ID != "result-1" || report.State != tc.state {
							t.Fatalf("invalid result response %s (%v)", w.Body, err)
						}
					}
				})
			}
		})
	}
}
