//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func continuationEnv(t *testing.T, backend string) (*threadEnv, Store) {
	t.Helper()
	var store Store
	if backend == "database" {
		store = taskRecoveryDatabase(t)
	}
	return newThreadEnv(t, store), store
}

func TestContinuationStopsAndReleasesLiveAgent(t *testing.T) {
	for _, backend := range []string{"memory", "database"} {
		t.Run(backend, func(t *testing.T) {
			e, _ := continuationEnv(t, backend)
			ctx := context.Background()
			todo, err := e.s.createTaskTodo(ctx, "Ship the fix", "Keep this task's notes.", "m1", "", "")
			mustDo(t, err)
			e.must("PUT", "/api/v1/todos/"+todo.ID+"/agents/box/agent01", "")
			brief, err := e.s.ensureTaskBrief(ctx, todoNow(e.s, todo.ID))
			mustDo(t, err)
			e.f.beforeNodeCall(DeviceSessionStart, func(ctx context.Context, _ DeviceCall) error {
				if owner, ok := e.s.taskOf(ctx, "box", "agent01"); !ok || owner.ID != todo.ID {
					t.Errorf("predecessor lost its task before the replacement answered")
				}
				return nil
			})
			if _, err := e.s.toolTaskPlan(ctx, "m1", continuesArgs(todo.ID)); err != nil {
				t.Fatal(err)
			}
			old := newAgentOn(t, e, todo.ID)
			if old.ReleasedAt == nil || old.DismissedAt != nil {
				t.Fatalf("old agent was not released into history: %+v", old)
			}
			got := todoNow(e.s, todo.ID)
			if todoCount(e.s) != 1 || got.Title != todo.Title || got.Notes != todo.Notes {
				t.Fatalf("continuation split or replaced the original to-do: %+v", got)
			}
			if kept, ok := e.s.briefOfTodo(todo.ID); !ok || kept.ID != brief.ID {
				t.Fatalf("brief changed: %+v", kept)
			}
			e.f.mu.Lock()
			defer e.f.mu.Unlock()
			stopped, started := -1, -1
			for i, call := range e.f.calls {
				switch call.Method {
				case deviceSessionStop:
					var in struct {
						SessionID string `json:"session_id"`
						Retire    bool   `json:"retire"`
					}
					_ = json.Unmarshal(call.Params, &in)
					if in.SessionID == "agent01" && !in.Retire {
						stopped = i
					}
				case DeviceSessionStart:
					started = i
				}
			}
			if stopped < 0 || started <= stopped {
				t.Fatalf("replacement started before its predecessor stopped: stop=%d start=%d", stopped, started)
			}
		})
	}
}

func TestContinuationUnknownStartKeepsPredecessor(t *testing.T) {
	e := newThreadEnv(t, nil)
	ctx := t.Context()
	todo, err := e.s.createTaskTodo(ctx, "Continue work", "Check the previous result", "m1", "", "")
	mustDo(t, err)
	e.must("PUT", "/api/v1/todos/"+todo.ID+"/agents/box/agent01", "")
	e.f.setFailStart(context.DeadlineExceeded)
	_, err = e.s.toolTaskPlan(ctx, "m1", continuesArgs(todo.ID))
	mustDo(t, err)
	waitFor(t, "unconfirmed start", func() bool {
		h := e.s.latestTodoContextHandoff(ctx, todo.ID)
		return e.s.taskStarting.Load() == 0 && h != nil && h.DeliveryStatus == handoffDeliveryUnknown
	})
	if owner, ok := e.s.taskOf(ctx, "box", "agent01"); !ok || owner.ID != todo.ID || owner.StartError != "" {
		t.Fatalf("unknown start lost the predecessor or became retryable: %+v", todoNow(e.s, todo.ID).Agents)
	}
	if starts := e.f.started(); len(starts) != 1 {
		t.Fatalf("unknown start dispatched %d times", len(starts))
	}
	next := PlanTask{ReuseTodo: todo.ID, Continues: todo.ID}
	if _, err := e.s.takeTodoForTask(ctx, "next-plan", "m1", &next); err == nil {
		t.Fatal("another plan could dispatch before the previous start was confirmed")
	}
	assertOneStopFor(t, e.todoEnv, "agent01")
}

func TestContinuationDeferredActivation(t *testing.T) {
	for _, tc := range []struct {
		status  string
		sendErr error
	}{
		{handoffDeliveryAccepted, nil},
		{handoffDeliveryRejected, &rpc.Error{Code: "mcp_start_failed", Message: "activation rejected"}},
		{handoffDeliveryUnknown, &rpc.Error{Code: "peer_unconfirmed", Message: "answer lost", Data: json.RawMessage(`{"delivered":"unknown"}`)}},
	} {
		t.Run(tc.status, func(t *testing.T) {
			s, f := newQuietService(t)
			prepareDeferredAgy(f)
			f.setSessions("box", proto.Session{SessionID: "agent01", Agent: "agy", Launcher: "agy", Status: proto.StatusWorking, PermissionMode: "bypassPermissions"})
			todo, err := s.createTaskTodo(t.Context(), "Continue the investigation", "", "conv1", "", "")
			mustDo(t, err)
			mustDo(t, s.linkTodoAgentWithSourceAllowingDone(t.Context(), todo.ID, "box", "agent01", "previous", "/code/app", "agy", "", "manual", "", false))
			f.beforeNodeCall(DeviceSessionSend, func(context.Context, DeviceCall) error {
				if _, ok := findActiveLinkedAgent(todoNow(s, todo.ID), "box", "agent01"); !ok {
					t.Error("released the predecessor before the first prompt")
				}
				return tc.sendErr
			})
			planAgyLeaderWith(t, s, func(task map[string]any) {
				task["continues"], task["continues_why"] = todo.ID, "Continue the same work"
			})
			waitFor(t, "Companion activation", func() bool { return s.taskStarting.Load() == 0 })
			h := s.latestTodoContextHandoff(t.Context(), todo.ID)
			got := todoNow(s, todo.ID)
			if h == nil || string(h.DeliveryStatus) != tc.status || len(f.started()) != 1 || len(got.Agents) != 2 {
				t.Fatalf("handoff = %+v, agents = %+v, starts = %d", h, got.Agents, len(f.started()))
			}
			if got.Agents[0].active() != (tc.status != handoffDeliveryAccepted) ||
				got.Agents[1].active() != (tc.status != handoffDeliveryRejected) ||
				(got.StartError != "") != (tc.status == handoffDeliveryRejected) {
				t.Fatalf("activation %s: links = %+v, start error = %q", tc.status, got.Agents, got.StartError)
			}
			if tc.status == handoffDeliveryUnknown && len(agyCallSessions(f, deviceSessionStop)) != 1 {
				t.Fatal("stopped the replacement after an unknown activation")
			}
		})
	}
}

func TestContinuationKeepsAnAgentNowWorkingOnAnotherTodo(t *testing.T) {
	e := newThreadEnv(t, nil)
	agent := TodoAgent{MachineID: "box", SessionID: "agent01"}
	putTodo(e.s, Todo{ID: "todo_old", Title: "Original task", Origin: "m1", Agents: []TodoAgent{agent}})
	putTodo(e.s, Todo{ID: "todo_current", Title: "Current task", Origin: "m1", Agents: []TodoAgent{agent}})

	if _, err := e.s.toolTaskPlan(context.Background(), "m1", continuesArgs("todo_old")); err != nil {
		t.Fatal(err)
	}
	old := newAgentOn(t, e, "todo_old")
	if old.ReleasedAt == nil || old.DismissedAt != nil {
		t.Fatalf("the stale original link was not released into history: %+v", old)
	}
	if len(e.f.stopped) != 0 {
		t.Fatalf("continuing the original task stopped another task's Agent: %v", e.f.stopped)
	}
	current := todoNow(e.s, "todo_current")
	if len(current.Agents) != 1 || !current.Agents[0].active() {
		t.Fatalf("the other task lost its live Agent: %+v", current)
	}
	e.s.todos.mu.RLock()
	owner := e.s.todos.activeBySession[[2]string{agent.MachineID, agent.SessionID}]
	e.s.todos.mu.RUnlock()
	if owner != current.ID {
		t.Fatalf("the Agent's active owner changed to %q, want %q", owner, current.ID)
	}
	if todoCount(e.s) != 2 {
		t.Fatalf("continuation created an extra to-do: %d", todoCount(e.s))
	}
}

func TestContinuationReopensClosedTodo(t *testing.T) {
	for _, backend := range []string{"memory", "database"} {
		t.Run(backend, func(t *testing.T) {
			e, store := continuationEnv(t, backend)
			ctx := context.Background()
			todo, err := e.s.createTaskTodo(ctx, "Follow up the fix", "Original notes", "m1", "", "")
			mustDo(t, err)
			e.must("PUT", "/api/v1/todos/"+todo.ID+"/agents/box/agent01", "")
			e.stoppedAgent01()
			e.must("PATCH", "/api/v1/todos/"+todo.ID, `{"done":true}`)
			brief, err := e.s.ensureTaskBrief(ctx, todoNow(e.s, todo.ID))
			mustDo(t, err)
			if _, err := e.s.toolTaskPlan(ctx, "m1", continuesArgs(todo.ID)); err != nil {
				t.Fatal(err)
			}
			newAgentOn(t, e, todo.ID)
			got := todoNow(e.s, todo.ID)
			if got.DoneAt != nil || got.ReopenedAt == nil || todoCount(e.s) != 1 {
				t.Fatalf("closed to-do was not reopened in place: %+v; count=%d", got, todoCount(e.s))
			}
			if kept, ok := e.s.briefOfTodo(todo.ID); !ok || kept.ID != brief.ID {
				t.Fatalf("reopened task lost its brief: %+v", kept)
			}
			if store != nil {
				loaded := newThreadEnv(t, store)
				mustDo(t, loaded.s.ensureTodosLoaded(ctx))
				if got := todoNow(loaded.s, todo.ID); got.DoneAt != nil || got.ReopenedAt == nil {
					t.Fatalf("reopen did not persist: %+v", got)
				}
			}
		})
	}
}

func TestContinuationStopFailureDoesNotSplitOrReleaseTodo(t *testing.T) {
	e := newThreadEnv(t, nil)
	putTodo(e.s, Todo{ID: "todo_x", Title: "Ship the fix", Origin: "m1",
		Agents: []TodoAgent{{MachineID: "box", SessionID: "agent01"}}})
	e.f.retireErr = errors.New("stop refused")
	result, err := e.s.toolTaskPlan(context.Background(), "m1", continuesArgs("todo_x"))
	mustDo(t, err)
	if !strings.Contains(result, "stop refused") {
		t.Fatalf("stop failure was not reported: %q", result)
	}
	if todoCount(e.s) != 1 || len(e.f.starts) != 0 || todoNow(e.s, "todo_x").Agents[0].ReleasedAt != nil {
		t.Fatalf("failed takeover changed ownership or started a replacement: %q", result)
	}
	e.s.tasks.mu.Lock()
	defer e.s.tasks.mu.Unlock()
	if e.s.tasks.reusing["todo_x"] {
		t.Fatal("failed takeover retained its admission hold")
	}
}

func TestContinuationCannotTakeAnotherConversationsTask(t *testing.T) {
	e := newThreadEnv(t, nil)
	putTodo(e.s, Todo{ID: "todo_x", Title: "Other task", Origin: "c1x1x1",
		Agents: []TodoAgent{{MachineID: "box", SessionID: "agent01"}}})
	_, err := e.s.toolTaskPlan(context.Background(), "m1", continuesArgs("todo_x"))
	if err == nil || !strings.Contains(err.Error(), "not opened from this conversation") {
		t.Fatalf("unauthorized continuation was not refused: %v", err)
	}
	if todoCount(e.s) != 1 || len(e.f.starts) != 0 || len(e.f.stopped) != 0 {
		t.Fatal("unauthorized continuation touched the original task")
	}
}

func TestContinuationUnknownComputerDoesNotPermitReplacement(t *testing.T) {
	e := newThreadEnv(t, nil)
	putTodo(e.s, Todo{ID: "todo_x", Title: "Ship the fix", Origin: "m1",
		Agents: []TodoAgent{{MachineID: "unknown", SessionID: "agent01"}}})
	res, err := e.s.toolTaskPlan(context.Background(), "m1", continuesArgs("todo_x"))
	mustDo(t, err)
	// Continuing from machine "unknown" onto "box" is a cross-machine handoff, so task_plan waits for owner Start.
	planID := planIDRe.FindString(res)
	if planID == "" || !strings.Contains(res, "nothing has started") {
		t.Fatalf("expected cross-machine continuation card before Start, got: %q", res)
	}
	started, err := e.s.startPlan(ownerStart(context.Background()), planID, nil, false)
	mustDo(t, err)
	if len(started.Tasks) != 1 || !strings.Contains(started.Tasks[0].Error, "cannot confirm") || todoCount(e.s) != 1 || len(e.f.starts) != 0 {
		t.Fatalf("an unconfirmed predecessor permitted a replacement: %+v", started.Tasks)
	}
	if todoNow(e.s, "todo_x").Agents[0].ReleasedAt != nil {
		t.Fatal("unknown predecessor was released without confirmation")
	}
}

func startCodexPredecessor(t *testing.T, e *threadEnv, readonly bool) (PlanTask, *TaskPlan) {
	t.Helper()
	ctx := t.Context()
	e.f.launcherList = []proto.Launcher{{Name: "codex", Agent: "codex"}}
	e.f.ownModels = true
	first := readonlyTestTask("bypassPermissions")
	first.Launcher, first.Goal, first.ExpectMinutes = "codex", "Find and fix the failure", 10
	if !readonly {
		first.Readonly, first.Goal = false, "Implement a fix, then verify it"
	}
	_, err := e.s.toolTaskPlan(ctx, "m1", readonlyTaskArgs(t, first))
	mustDo(t, err)
	original := planOf(t, e.s, "m1")
	if !readonly && original.State == planOpen {
		original, err = e.s.startPlan(ctx, original.ID, nil, false)
		mustDo(t, err)
	}
	id := original.Tasks[0].TodoID
	waitFor(t, "original agent", func() bool { return len(todoNow(e.s, id).Agents) == 1 })
	old := todoNow(e.s, id).Agents[0]
	e.sessions("box", proto.Session{SessionID: old.SessionID, Agent: "codex", Status: proto.StatusWorking})
	return first, original
}

func TestReadonlyCodexContinuationBecomesWritableOnSameTodo(t *testing.T) {
	for _, closed := range []bool{false, true} {
		name := "open"
		if closed {
			name = "closed"
		}
		t.Run(name, func(t *testing.T) {
			e := newThreadEnv(t, nil)
			ctx := context.Background()
			first, original := startCodexPredecessor(t, e, true)
			id := original.Tasks[0].TodoID
			if closed {
				e.must("PATCH", "/api/v1/todos/"+id, `{"done":true}`)
			}
			brief, _ := e.s.briefOfTodo(id)
			next := first
			next.Readonly, next.Permission = false, ""
			next.Continues, next.ContinuesWhy = id, "Diagnosis is complete; implement the requested fix."
			next.Prompt = "Implement the fix and verify it by writing a temporary marker."
			if _, err := e.s.toolTaskPlan(ctx, "m1", readonlyTaskArgs(t, next)); err == nil || !strings.Contains(err.Error(), id) {
				t.Fatalf("the implicit writable continuation should be refused: %v", err)
			}
			next.Permission = "bypassPermissions"
			res, err := e.s.toolTaskPlan(ctx, "m1", readonlyTaskArgs(t, next))
			mustDo(t, err)
			if len(e.f.starts) != 1 || len(e.f.stopped) != 0 {
				t.Fatalf("planning changed running Agents: %s", res)
			}
			if (todoNow(e.s, id).DoneAt != nil) != closed {
				t.Fatal("planning reopened the to-do before Start")
			}
			plan, err := e.s.startPlan(ownerStart(ctx), planIDRe.FindString(res), nil, false)
			mustDo(t, err)
			waitFor(t, "writable replacement on original to-do", func() bool { return len(todoNow(e.s, id).Agents) == 2 })
			starts := e.f.started()
			if len(starts) != 2 || starts[0]["permission_mode"] != "plan" || starts[1]["permission_mode"] != "bypassPermissions" {
				t.Fatalf("Codex permission transition: %+v", starts)
			}
			prompt, _ := starts[1]["prompt"].(string)
			if strings.Contains(prompt, "本任务只读") || !strings.Contains(prompt, "This continuation is writable") {
				t.Fatalf("writable replacement kept an ambiguous read-only prompt: %q", prompt)
			}
			if kept, _ := e.s.briefOfTodo(id); kept.ID != brief.ID || plan.Tasks[0].Readonly || plan.Tasks[0].TodoID != id || todoCount(e.s) != 1 {
				t.Fatalf("writable replacement changed the to-do or brief: %+v, %+v", plan.Tasks[0], kept)
			}
			previous, err := e.s.loadPlan(ctx, original.ID)
			if err != nil || previous.Tasks[0].TodoID != "" {
				t.Fatalf("obsolete read-only binding remains: %+v (%v)", previous, err)
			}
			current := todoNow(e.s, id)
			if current.PlanID != original.ID {
				t.Fatalf("continuation rewrote the historical plan: %q, want %q", current.PlanID, original.ID)
			}
			replacement := current.Agents[1]
			if replacement.Source != "manual" {
				t.Fatalf("replacement is not the original assignment's Agent: %+v", replacement)
			}
			e.sessions("box", proto.Session{SessionID: replacement.SessionID, Agent: "codex", Launcher: "codex",
				Cwd: plan.Tasks[0].Cwd, Status: proto.StatusWorking})
			spawn := e.s.mcpCall(ctx, "box", replacement.SessionID, "task_spawn", json.RawMessage(spawnArgs), false)
			if spawn.IsError {
				t.Fatalf("the writable replacement could not spawn: %+v", spawn.Content)
			}
			starts = e.f.started()
			if len(starts) != 3 || starts[2]["permission_mode"] != "bypassPermissions" {
				t.Fatalf("continuation child did not inherit the current assignment: %+v", starts)
			}
			childPrompt, _ := starts[2]["prompt"].(string)
			if strings.Contains(childPrompt, "本任务只读") {
				t.Fatalf("writable continuation's child was constrained to read-only: %q", childPrompt)
			}
			from := "m1"
			for _, to := range []string{"m2", "m3"} {
				if moved := e.s.handOverMainTasks(ctx, from, to); moved != 1 {
					t.Fatalf("main handover %s -> %s moved %d tasks", from, to, moved)
				}
				from = to
			}
			if handed := todoNow(e.s, id); handed.Origin != "m3" || handed.Supervision.Supervisor != "m3" {
				t.Fatalf("the to-do did not follow the main handovers: %+v", handed)
			}
			spawn = e.s.mcpCall(ctx, "box", replacement.SessionID, "task_spawn", json.RawMessage(spawnArgs), false)
			if spawn.IsError {
				t.Fatalf("the replacement could not spawn after main handovers: %+v", spawn.Content)
			}
			starts = e.f.started()
			if len(starts) != 4 || starts[3]["permission_mode"] != "bypassPermissions" {
				t.Fatalf("handovers lost the current continuation assignment: %+v", starts)
			}
		})
	}
}

func TestContinuationAfterMainHandoverRetiresFormerConversationBinding(t *testing.T) {
	for _, backend := range []string{"memory", "database"} {
		t.Run(backend, func(t *testing.T) {
			e, _ := continuationEnv(t, backend)
			ctx := context.Background()
			first, original := startCodexPredecessor(t, e, false)
			id := original.Tasks[0].TodoID
			if moved := e.s.handOverMainTasks(ctx, "m1", "m2"); moved != 1 {
				t.Fatalf("main handover moved %d tasks", moved)
			}
			setSettings(t, e.s, func(v *Settings) { v.Main = "m2" })
			e.sessions("server", proto.Session{SessionID: "m2", Assistant: true})
			next := first
			next.Readonly, next.Permission = true, "plan"
			next.Continues, next.ContinuesWhy = id, "Continue the same work with read-only verification."
			next.Prompt = "Verify the fix without changing files."
			_, err := e.s.toolTaskPlan(ctx, "m2", readonlyTaskArgs(t, next))
			mustDo(t, err)
			plan := planOf(t, e.s, "m2")
			if plan.State == planOpen {
				plan, err = e.s.startPlan(ctx, plan.ID, nil, false)
				mustDo(t, err)
			}
			waitFor(t, "the read-only replacement after the handover", func() bool { return len(todoNow(e.s, id).Agents) == 2 })
			previous, err := e.s.loadPlan(ctx, original.ID)
			if err != nil || previous.Tasks[0].TodoID != "" {
				t.Fatalf("the former conversation's execution binding was not retired: %+v (%v)", previous, err)
			}
			current := todoNow(e.s, id)
			replacement := current.Agents[1]
			e.sessions("box", proto.Session{SessionID: replacement.SessionID, Agent: "codex", Launcher: "codex",
				Cwd: plan.Tasks[0].Cwd, Status: proto.StatusWorking})
			spawn := e.s.mcpCall(ctx, "box", replacement.SessionID, "task_spawn", json.RawMessage(spawnArgs), false)
			if spawn.IsError {
				t.Fatalf("the read-only continuation could not spawn: %+v", spawn.Content)
			}
			starts := e.f.started()
			if len(starts) != 3 || starts[2]["permission_mode"] != "plan" {
				t.Fatalf("the former conversation's writable assignment escaped into the child: %+v", starts)
			}
		})
	}
}

func TestContinuationFailedStartRetriesCurrentAssignment(t *testing.T) {
	for _, backend := range []string{"memory", "database"} {
		for _, entry := range []string{"http", "mcp"} {
			t.Run(backend+"/"+entry, func(t *testing.T) {
				e, store := continuationEnv(t, backend)
				ctx := context.Background()
				id, originalID, plan := failedWritableCodexContinuation(t, e)
				failed := todoNow(e.s, id)
				old := failed.Agents[0]
				if owner, ok := e.s.taskOf(ctx, old.MachineID, old.SessionID); !ok || owner.ID != id || !old.active() {
					t.Fatalf("rejected replacement left no owner: start error %q, predecessor %+v", failed.StartError, old)
				}
				if h := e.s.latestTodoContextHandoff(ctx, id); h == nil || h.DeliveryStatus != handoffDeliveryRejected {
					t.Fatalf("missing rejection: %+v", h)
				}
				if store != nil {
					loaded := newThreadEnv(t, store)
					if owner, ok := loaded.s.taskOf(ctx, old.MachineID, old.SessionID); !ok || owner.ID != id || owner.StartError == "" {
						t.Fatal("reloading the failed start lost the predecessor or failure reason")
					}
				}
				if entry == "http" {
					w := e.do(http.MethodPost, "/api/v1/todos/"+id+"/retry", "")
					if w.Code != http.StatusOK {
						t.Fatalf("continuation retry used the retired plan: %d %s", w.Code, w.Body.String())
					}
				} else {
					args, _ := json.Marshal(map[string]string{"todo_id": id, "reason": "Retry the failed continuation with its current assignment."})
					if _, err := e.s.runTool(ctx, "server", "m1", "task_retry", json.RawMessage(args)); err != nil {
						t.Fatalf("tool continuation retry used the retired plan: %v", err)
					}
				}
				waitFor(t, "the continuation retry to link", func() bool {
					starts := len(e.f.started())
					current := todoNow(e.s, id)
					return starts == 3 && current.DoneAt == nil && len(current.Agents) == 2 && e.s.taskStarting.Load() == 0
				})
				starts := e.f.started()
				if got := starts[2]["permission_mode"]; got != "bypassPermissions" {
					t.Fatalf("retry permission = %v, want the current writable assignment", got)
				}
				current := todoNow(e.s, id)
				if current.Agents[0].active() || !current.Agents[1].active() {
					t.Fatalf("retry did not transfer ownership: %+v", current.Agents)
				}
				if h := e.s.latestTodoContextHandoff(ctx, id); h == nil || h.DeliveryStatus != handoffDeliveryAccepted {
					t.Fatalf("missing acceptance after retry: %+v", h)
				}
				if current.PlanID != originalID || current.PlanID == plan.ID {
					t.Fatalf("retry rewrote the historical plan: %+v; current plan %s", current, plan.ID)
				}
			})
		}
	}
}

// failedWritableCodexContinuation starts P1, then fails P2's writable replacement on the same to-do. Its historical
// plan_id still names P1, whose execution binding was retired when P2 started.
func failedWritableCodexContinuation(t *testing.T, e *threadEnv) (string, string, *TaskPlan) {
	t.Helper()
	ctx := context.Background()
	first, original := startCodexPredecessor(t, e, true)
	id := original.Tasks[0].TodoID
	next := first
	next.Readonly, next.Permission = false, "bypassPermissions"
	next.Continues, next.ContinuesWhy = id, "Diagnosis is complete; implement the requested fix."
	next.Prompt = "Implement the fix and verify it by writing a temporary marker."
	res, err := e.s.toolTaskPlan(ctx, "m1", readonlyTaskArgs(t, next))
	mustDo(t, err)
	e.f.setFailStart(errors.New("replacement failed"))
	plan, err := e.s.startPlan(ownerStart(ctx), planIDRe.FindString(res), nil, false)
	mustDo(t, err)
	waitFor(t, "the continuation start failure", func() bool {
		current := todoNow(e.s, id)
		if current.DoneAt == nil || current.StartError == "" {
			return false
		}
		failed, err := e.s.loadPlan(ctx, plan.ID)
		// The failure becomes visible before the async start releases its takeover claim; a retry in that gap is a no-op.
		return e.s.taskStarting.Load() == 0 && err == nil && failed.Tasks[0].Error != ""
	})
	e.f.setFailStart(nil)
	if current := todoNow(e.s, id); current.PlanID != original.ID {
		t.Fatalf("fixture changed the historical plan: %+v", current)
	}
	return id, original.ID, plan
}

func TestContinuationRetryAdoptsConfirmedSession(t *testing.T) {
	e := newThreadEnv(t, nil)
	id, _, _ := failedWritableCodexContinuation(t, e)
	e.sessions("box", proto.Session{SessionID: "late", Agent: "codex", Status: proto.StatusWorking})
	e.f.answerNode(proto.MethodStartStatus, func(string, json.RawMessage) (any, error) {
		return proto.StartStatus{State: proto.StartStatusStarted, SessionID: "late"}, nil
	})
	before := len(e.f.started())
	_, err := e.s.retryTask(t.Context(), id)
	mustDo(t, err)
	todo := todoNow(e.s, id)
	if len(e.f.started()) != before || len(todo.Agents) != 2 || todo.Agents[0].active() || !todo.Agents[1].active() || todo.Agents[1].SessionID != "late" {
		t.Fatalf("expected a single adopted replacement: %+v", todo.Agents)
	}
	if h := e.s.latestTodoContextHandoff(t.Context(), id); h == nil || h.DeliveryStatus != handoffDeliveryAccepted || h.TargetSession.String() != "late" {
		t.Fatalf("adoption was not recorded: %+v", h)
	}
}

func TestContinuationTakeoverHoldPreventsConcurrentReplacement(t *testing.T) {
	e := newThreadEnv(t, nil)
	ctx := context.Background()
	putTodo(e.s, Todo{ID: "todo_x", Title: "Ship the fix", Origin: "m1",
		Agents: []TodoAgent{{MachineID: "box", SessionID: "agent01"}}})
	task := PlanTask{ReuseTodo: "todo_x", Continues: "todo_x"}
	if _, err := e.s.takeTodoForTask(ctx, "first-plan", "m1", &task); err != nil {
		t.Fatal(err)
	}
	defer e.s.releaseTakenTodo("todo_x")
	if _, err := e.s.takeTodoForTask(ctx, "second-plan", "m1", &task); err == nil || !strings.Contains(err.Error(), "another plan") {
		t.Fatalf("concurrent continuation was not refused: %v", err)
	}
	if len(e.f.stopped) != 1 || todoCount(e.s) != 1 {
		t.Fatalf("concurrent continuation stopped another Agent or created a to-do: stops=%v", e.f.stopped)
	}
}

func TestLegacyContinuationCardRebindsAtStart(t *testing.T) {
	e := newThreadEnv(t, nil)
	ctx := context.Background()
	putTodo(e.s, Todo{ID: "todo_x", Title: "Ship the fix", Origin: "m1",
		Agents: []TodoAgent{{MachineID: "box", SessionID: "agent01"}}})
	plan := &TaskPlan{ID: "legacy-plan", Conversation: "m1", State: planOpen,
		Tasks: []PlanTask{{Title: "Continue the fix", Prompt: "Verify the fix", Machine: "box", Cwd: "/code/app",
			Readonly: true, Continues: "todo_x", ContinuesWhy: "Follow-up verification"}}}
	mustDo(t, e.s.savePlan(ctx, plan))
	started, err := e.s.startPlan(ctx, plan.ID, nil, false)
	mustDo(t, err)
	newAgentOn(t, e, "todo_x")
	if started.Tasks[0].TodoID != "todo_x" || todoCount(e.s) != 1 {
		t.Fatalf("legacy card created a second to-do: %+v", started.Tasks[0])
	}
}

func TestGoldenTaskContinuation(t *testing.T) {
	for _, readonly := range []bool{true, false} {
		name := "task_continuation.writable"
		if readonly {
			name = "task_continuation.readonly"
		}
		golden(t, name, prompts.RenderTaskContinuation(prompts.TaskContinuation{TodoID: "todo_example", Readonly: readonly}))
	}
}
