//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchcontrol"
	"github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchcontrol/plancheck"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func reconnectPlan(t *testing.T, s *Service) *TaskPlan {
	t.Helper()
	now := time.Now()
	p := &TaskPlan{ID: "plan_reconnect", Conversation: "conv1", State: planStarted, CreatedAt: now, UpdatedAt: now}
	p.Tasks = []PlanTask{pendingRecoveryTask(t, s, p.ID)}
	if err := s.savePlan(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	return p
}

func reconnectDevice(s *Service, h *fakeHub, up bool) {
	h.mu.Lock()
	h.devices = []Device{{ID: "box", Name: "Office computer", Online: up, Reachable: up, StartIdempotency: true}}
	h.mu.Unlock()
	s.invalidateDevicesList()
}

func TestPlannedStartReconnectWaitsAndDispatchesOnce(t *testing.T) {
	for _, action := range []string{"reconnect", "cancel", "manual_retry"} {
		t.Run(action, func(t *testing.T) {
			ctx := t.Context()
			s, h := newTaskService(t)
			reconnectDevice(s, h, false)
			p := reconnectPlan(t, s)
			task := p.Tasks[0]
			s.startPlanTask(p.ID, p.Conversation, 0, task, false)
			todo := todoNow(s, task.TodoID)
			q := loadedQueue(t, s, p.ID)
			if todo.DoneAt != nil || todo.StartError != "" || q == nil || q.Key != reconnectStartQueue || q.Claimed {
				t.Fatalf("offline task not waiting: todo=%+v queue=%+v", todo, q)
			}
			view := s.todoProjectionOf(ctx, []listedTodo{{Todo: todo}}, time.Now())
			if view.err != nil || view.views[0].Section != assistantwire.TodoListSectionWaiting ||
				view.waits[0] == nil || view.waits[0].Reason != q.Reason {
				t.Fatalf("waiting projection: %+v", view)
			}
			if action == "cancel" {
				env := &todoEnv{t: t, s: s, f: h}
				env.must("PATCH", "/api/v1/todos/"+todo.ID, `{"done":true}`)
				if err := s.reopenTodo(ctx, todo.ID); err != nil {
					t.Fatal(err)
				}
			}
			reconnectDevice(s, h, true)
			s.NodeConnected(ctx, "another-computer")
			if got := len(taskStartMachines(h)); got != 0 {
				t.Fatalf("the wrong machine started %d agents", got)
			}
			if action == "manual_retry" {
				if _, err := s.retryTask(ctx, todo.ID); err != nil {
					t.Fatal(err)
				}
			}
			var callbacks sync.WaitGroup
			for range 6 {
				callbacks.Go(func() { s.NodeConnected(ctx, "box") })
			}
			callbacks.Wait()
			s.sweepAdmissionQueue(ctx)
			queueSettle(t, s)
			want := 1
			if action == "cancel" {
				want = 0
			}
			if got := len(taskStartMachines(h)); got != want {
				t.Fatalf("target starts = %d; want %d", got, want)
			}
			if got := todoNow(s, todo.ID); len(got.Agents) != want || got.StartError != "" {
				t.Fatalf("unexpected task result: %+v", got)
			}
		})
	}
}

func TestPlannedStartReconnectKeepsKeyAcrossManagerRestart(t *testing.T) {
	ctx := t.Context()
	database := taskRecoveryDatabase(t)
	old, h := newTaskServiceOn(t, database)
	reconnectDevice(old, h, true)
	p := reconnectPlan(t, old)
	task := p.Tasks[0]
	setSettings(t, old, func(v *Settings) { on := true; v.UsageTaskOutcomes = &on })
	task.dispatchActionKey = dispatchcontrol.Digest("original proposal")
	var launchedKey proto.StartIdempotencyKey
	h.mu.Lock()
	h.nodes = map[string]nodeAnswer{DeviceSessionStart: func(_ string, raw json.RawMessage) (any, error) {
		launchedKey = proto.KeyOfStart(raw)
		// The node started the Agent, but the reply did not make it back.
		return nil, rpc.ErrDropped
	}}
	h.mu.Unlock()
	old.startPlanTask(p.ID, p.Conversation, 0, task, false)
	if launchedKey == "" || loadedQueue(t, old, p.ID) == nil {
		t.Fatal("a dropped keyed request did not enter the durable wait")
	}
	// Crash while retrying: the claim was committed but its reply was lost.
	if err := old.patchPlanTask(ctx, p.ID, 0, func(pt *PlanTask) {
		q := *pt.Queue
		q.Claimed = true
		pt.Queue = &q
	}); err != nil {
		t.Fatal(err)
	}
	// Preserve the stored opt-in on restart. newTaskServiceOn replaces the profile.
	freshHub := newFakeHub()
	freshHub.settings, freshHub.sessions["box"] = nil, nil
	restarted := newServiceOn(t, freshHub, database)
	reconnectDevice(restarted, freshHub, true)
	var replays int
	freshHub.mu.Lock()
	freshHub.nodes = map[string]nodeAnswer{DeviceSessionStart: func(_ string, raw json.RawMessage) (any, error) {
		replays++
		if got := proto.KeyOfStart(raw); got != launchedKey {
			t.Errorf("the restarted manager sent key %q, want %q", got, launchedKey)
		}
		return map[string]any{"session": proto.Session{SessionID: "already-launched", Cwd: task.Cwd}}, nil
	}}
	freshHub.mu.Unlock()
	if err := restarted.recoverTaskStarts(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	restarted.NodeConnected(ctx, "box")
	queueSettle(t, restarted)
	restarted.NodeConnected(ctx, "box")
	queueSettle(t, restarted)
	got := todoNow(restarted, task.TodoID)
	if replays != 1 || len(got.Agents) != 1 || got.Agents[0].SessionID != "already-launched" || got.DoneAt != nil {
		t.Fatalf("replays=%d todo=%+v", replays, got)
	}
	plancheck.Recovered(t, database, task.dispatchActionKey)
}

func TestPlannedStartReconnectLeavesPermanentFailureAlone(t *testing.T) {
	ctx := context.Background()
	s, h := newTaskService(t)
	reconnectDevice(s, h, true)
	p := reconnectPlan(t, s)
	h.failStart = &rpc.Error{Code: "permission_denied", Message: "The directory is not allowed.",
		Data: json.RawMessage(`{"idempotency_recorded":true}`)}
	s.startPlanTask(p.ID, p.Conversation, 0, p.Tasks[0], false)
	s.NodeConnected(ctx, "box")
	s.sweepAdmissionQueue(ctx)
	queueSettle(t, s)
	todo := todoNow(s, p.Tasks[0].TodoID)
	if todo.DoneAt == nil || todo.StartError == "" || loadedQueue(t, s, p.ID) != nil || len(taskStartMachines(h)) != 1 {
		t.Fatalf("permanent refusal became a reconnect wait: %+v", todo)
	}
	h.mu.Lock()
	h.failStart = nil
	before := h.starts[0]["idempotency_key"]
	h.mu.Unlock()
	if _, err := s.retryTask(ctx, todo.ID); err != nil {
		t.Fatal(err)
	}
	queueSettle(t, s)
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.starts) != 2 || before == nil || h.starts[1]["idempotency_key"] == before {
		t.Fatalf("Retry after a confirmed refusal did not start with a fresh key")
	}
}

func TestPlannedStartRetryAfterKeyExpiry(t *testing.T) {
	for _, tc := range []struct {
		name       string
		state      proto.StartStatusState
		retrySafe  bool
		visible    bool
		gone       bool
		statusErr  error
		wantStart  bool
		wantAttach bool
	}{
		{name: "never dispatched", state: proto.StartStatusUnknown, retrySafe: true, wantStart: true},
		{name: "previous Agent is gone", state: proto.StartStatusStarted, gone: true, wantStart: true},
		{name: "previous Agent is still live", state: proto.StartStatusStarted, visible: true, wantAttach: true},
		{name: "previous Agent is unlisted", state: proto.StartStatusStarted},
		{name: "previous start is pending", state: proto.StartStatusPending},
		{name: "node provided no absence evidence", state: proto.StartStatusUnknown},
		{name: "previous receipt was pruned", statusErr: &rpc.Error{Code: proto.CodeStartOutcomeUnknown}},
		{name: "computer could not answer", statusErr: rpc.ErrDropped},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			var store Store
			if tc.wantAttach {
				store = taskRecoveryDatabase(t)
			}
			s, h := newTaskServiceOn(t, store)
			reconnectDevice(s, h, false)
			p := reconnectPlan(t, s)
			task := p.Tasks[0]
			since := time.Now().Add(-proto.StartIdempotencyKeep - time.Hour)
			oldKey := proto.NewStartIdempotencyKey(since)
			if err := s.patchPlanTask(ctx, p.ID, 0, func(pt *PlanTask) {
				pt.startAttempt = &taskStartAttempt{Key: oldKey, Machine: "box", Since: since}
				pt.StartOpID = string(oldKey)
				pt.Queue = &TaskQueue{Key: reconnectStartQueue, ReconnectMachine: "box", QueuedAt: since, NextAt: since.Add(proto.StartIdempotencyKeep)}
			}); err != nil {
				t.Fatal(err)
			}
			s.sweepAdmissionQueue(ctx)
			if todo := todoNow(s, task.TodoID); !todo.failedStart() {
				t.Fatalf("the wait didn't expire: %+v", todo)
			}
			reconnectDevice(s, h, true)
			s.NodeConnected(ctx, "box")
			queueSettle(t, s)
			if got := len(taskStartMachines(h)); got != 0 {
				t.Fatalf("an expired wait started %d Agents automatically", got)
			}

			h.mu.Lock()
			h.nodes = map[string]nodeAnswer{proto.MethodStartStatus: func(_ string, raw json.RawMessage) (any, error) {
				var params proto.StartStatusParams
				if err := json.Unmarshal(raw, &params); err != nil {
					return nil, err
				}
				if params.IdempotencyKey != oldKey {
					return proto.StartStatus{State: proto.StartStatusUnknown}, nil
				}
				status := proto.StartStatus{State: tc.state, RetrySafe: tc.retrySafe}
				if tc.state == proto.StartStatusStarted {
					status.SessionID = "previous-agent"
				}
				return status, tc.statusErr
			}}
			if tc.visible {
				h.sessions["box"] = []proto.Session{{SessionID: "previous-agent", Cwd: task.Cwd, Agent: "claude", Status: proto.StatusIdle}}
			}
			if tc.gone {
				h.nodes["session.info"] = func(string, json.RawMessage) (any, error) {
					return nil, &rpc.Error{Code: codeSessionNotFound, Data: json.RawMessage(`{"confirmed_missing":true}`)}
				}
			}
			h.mu.Unlock()

			if _, err := s.retryTask(ctx, task.TodoID); (err == nil) != (tc.wantStart || tc.wantAttach) {
				t.Fatalf("retry error = %v, want success = %t", err, tc.wantStart || tc.wantAttach)
			}
			queueSettle(t, s)
			todo := todoNow(s, task.TodoID)
			if tc.wantAttach {
				if len(todo.Agents) != 1 || todo.Agents[0].SessionID != "previous-agent" || todo.DoneAt != nil {
					t.Fatalf("retry did not adopt the previous Agent: %+v", todo)
				}
			} else if !tc.wantStart {
				saved, err := s.loadPlan(ctx, p.ID)
				if err != nil {
					t.Fatal(err)
				}
				attempt := saved.Tasks[0].startAttempt
				if !todo.failedStart() || attempt == nil || attempt.Key != oldKey {
					t.Fatalf("an unconfirmed Agent's task changed: todo=%+v attempt=%+v", todo, attempt)
				}
			}
			h.mu.Lock()
			defer h.mu.Unlock()
			if tc.wantStart {
				if len(h.starts) != 1 {
					t.Fatalf("starts = %d, want one", len(h.starts))
				}
				raw, err := json.Marshal(h.starts[0])
				if err != nil {
					t.Fatal(err)
				}
				if key := proto.KeyOfStart(json.RawMessage(raw)); key == "" || key == oldKey || todo.DoneAt != nil || len(todo.Agents) != 1 {
					t.Fatalf("retry did not launch one Agent with a fresh key: key=%q op_id=%v", key, h.starts[0]["op_id"])
				}
			} else if len(h.starts) != 0 {
				t.Fatalf("retry dispatched %d unexpected starts", len(h.starts))
			}
		})
	}
}
