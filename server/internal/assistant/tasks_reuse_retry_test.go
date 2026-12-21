//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type countingPlanHistoryStore struct {
	Store        *repositorystore.Store
	reads        atomic.Int64
	bindingReads atomic.Int64
}

func (c *countingPlanHistoryStore) TaskPlansMadeSince(ctx context.Context, since time.Time) ([]db.TaskPlanRow, error) {
	c.reads.Add(1)
	return c.Store.TaskPlansMadeSince(ctx, since)
}

func (c *countingPlanHistoryStore) TaskPlansMadeSinceWindow(ctx context.Context, since time.Time, limit int) ([]db.TaskPlanRow, error) {
	c.reads.Add(1)
	return c.Store.TaskPlansMadeSinceWindow(ctx, since, limit)
}

func (c *countingPlanHistoryStore) StartedTaskPlansForTodo(ctx context.Context, todoID string) ([]db.TaskPlanRow, error) {
	c.bindingReads.Add(1)
	return c.Store.StartedTaskPlansForTodo(ctx, todoID)
}

func TestCurrentPlanAssignmentReadsOnlyMatchingPlans(t *testing.T) {
	store := &countingPlanHistoryStore{Store: repositorystore.New(taskRecoveryDatabase(t))}
	service := withKnowledge(&Service{})
	service.setStore(func() Store { return overrideRepos(store.Store, store) })
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond)
	for _, plan := range []TaskPlan{
		{ID: "binding", Conversation: "previous-owner", State: planStarted, Tasks: []PlanTask{
			{Title: "Unbound"}, {TodoID: "reused", Title: "Exact binding", Prompt: "Check the example"},
			{TodoID: "ambiguous"}, {TodoID: "duplicate"}, {TodoID: "duplicate"},
		}},
		{ID: "other", Conversation: "different-owner", State: planStarted, Tasks: []PlanTask{
			{TodoID: "reused-sibling", ReuseTodo: "missing"}, {TodoID: "ambiguous"},
		}},
		{ID: "dismissed", State: planDismissed, Tasks: []PlanTask{{TodoID: "reused"}, {TodoID: "missing"}}},
		{ID: "open", State: planOpen, Tasks: []PlanTask{{TodoID: "reused"}, {TodoID: "missing"}}},
	} {
		plan.CreatedAt, plan.UpdatedAt = at, at
		if err := service.savePlan(ctx, &plan); err != nil {
			t.Fatal(err)
		}
	}
	wantPlan, err := service.loadPlan(ctx, "binding")
	if err != nil {
		t.Fatal(err)
	}
	for _, fixture := range []struct {
		name         string
		todo         Todo
		wantBinding  bool
		bindingReads int64
	}{
		{"no plan ID", Todo{ID: "reused", Origin: "current-owner"}, true, 1},
		{"previous owner", Todo{ID: "reused", PlanID: "binding", Origin: "current-owner"}, true, 1},
		{"direct match", Todo{ID: "reused", PlanID: "binding", Origin: "previous-owner"}, true, 0},
		{"missing plan", Todo{ID: "reused", PlanID: "removed"}, true, 1},
		{"not bound", Todo{ID: "missing"}, false, 1},
		{"ambiguous in different plans", Todo{ID: "ambiguous"}, false, 1},
		{"ambiguous within a plan", Todo{ID: "duplicate"}, false, 1},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			historyBefore, bindingsBefore := store.reads.Load(), store.bindingReads.Load()
			plan, index, err := service.currentPlanAssignment(ctx, fixture.todo)
			if fixture.wantBinding {
				if err != nil || index != 1 || !reflect.DeepEqual(plan, wantPlan) {
					t.Fatalf("assignment = %+v at %d (%v); want plan %s at 1", plan, index, err, wantPlan.ID)
				}
			} else if !errors.Is(err, errTaskNotInPlan) || plan != nil || index != 0 {
				t.Fatalf("assignment = %+v at %d (%v); want no assignment", plan, index, err)
			}
			if count := store.reads.Load() - historyBefore; count != 0 {
				t.Errorf("full plan history reads: got %d, want 0", count)
			}
			if count := store.bindingReads.Load() - bindingsBefore; count != fixture.bindingReads {
				t.Errorf("exact plan binding reads: got %d, want %d", count, fixture.bindingReads)
			}
		})
	}
}

func TestSharedPlanHistoryChecksExactBindings(t *testing.T) {
	binding := db.TaskPlanRow{ID: "binding", Conversation: "previous-owner", State: planStarted,
		Tasks: marshalPlanTasks([]PlanTask{{Title: "Unbound"}, {TodoID: "reused"}, {TodoID: "ambiguous"}})}
	store := &planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{"binding": binding, "other": {ID: "other", State: planStarted, Tasks: marshalPlanTasks([]PlanTask{{TodoID: "ambiguous"}})}}}
	service := withKnowledge(&Service{})
	service.setStore(func() Store { return store })
	todo := Todo{ID: "reused", Origin: "current-owner", CreatedAt: time.Now().Add(-31 * 24 * time.Hour)}
	plan, index, err := service.currentPlanAssignmentIn(t.Context(), todo, func(context.Context) ([]*TaskPlan, error) { return nil, nil })
	if want := planFromRow(binding); err != nil || index != 1 || !reflect.DeepEqual(plan, want) {
		t.Fatalf("cold assignment = %+v at %d (%v); want exact binding at 1", plan, index, err)
	}
	plans := make([]*TaskPlan, planHistoryLimit)
	for i := range plans {
		plans[i] = new(TaskPlan)
	}
	plans[0] = planFromRow(binding)
	todo = Todo{ID: "ambiguous", Origin: "current-owner", CreatedAt: time.Now()}
	plan, _, err = service.currentPlanAssignmentIn(t.Context(), todo, func(context.Context) ([]*TaskPlan, error) { return plans, nil })
	if !errors.Is(err, errTaskNotInPlan) || plan != nil {
		t.Fatalf("truncated assignment error = %v; want the exact duplicate check", err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	recent := db.TaskPlanRow{ID: "recent", Conversation: "previous-owner", State: planStarted, CreatedAt: now.Add(-31 * 24 * time.Hour),
		UpdatedAt: now, Tasks: marshalPlanTasks([]PlanTask{{TodoID: "recent"}})}
	store.plans["recent"] = recent
	todo = Todo{ID: "recent", PlanID: "recent", Origin: "current-owner", CreatedAt: now}
	plan, index, err = service.currentPlanAssignmentIn(t.Context(), todo, service.planHistoryOnce())
	if err != nil || index != 0 || plan == nil || plan.ID != "recent" {
		t.Fatalf("recent assignment at %d (%v); want the recently active old plan", index, err)
	}
}

// Plan-less direction pieces use the plan task's exact to-do binding for retries and remedies.

func recoveryStore(t *testing.T, backend string) Store {
	if backend == "database" {
		return taskRecoveryDatabase(t)
	}
	return nil
}

func failedDirectionTodoStart(t *testing.T, e *threadEnv, failure error) (Todo, *TaskPlan) {
	t.Helper()
	ctx := context.Background()
	setSettings(t, e.s, func(v *Settings) { v.Leaders = []string{"c1x1x1"} })
	if _, err := runJSON(t, e.s, "c1x1x1", "todo_create", map[string]any{"title": "Tablet layout"}); err != nil {
		t.Fatal(err)
	}
	piece := mustTodo(t, e.s, "Tablet layout")
	if piece.PlanID != "" || piece.Origin != "c1x1x1" {
		t.Fatalf("not a piece of the leader's direction: %+v", piece)
	}
	e.f.setFailStart(failure)
	if _, err := e.s.toolTaskPlan(ctx, "c1x1x1", reuseArgs(true, piece.ID)); err != nil {
		t.Fatal(err)
	}
	plan := planOf(t, e.s, "c1x1x1")
	waitFor(t, "the failed start's bookkeeping", func() bool {
		p, err := e.s.loadPlan(ctx, plan.ID)
		return err == nil && p.Tasks[0].TodoID == piece.ID && p.Tasks[0].Error != "" && e.s.taskStarting.Load() == 0
	})
	e.f.setFailStart(nil)
	if cur := todoNow(e.s, piece.ID); cur.PlanID != "" {
		t.Fatalf("the fixture gave the to-do a plan id: %+v", cur)
	}
	return todoNow(e.s, piece.ID), plan
}

func TestDirectionTodoFailedStartRetriesCurrentAssignment(t *testing.T) {
	shortTaskStartAdopt(t)
	for _, backend := range []string{"memory", "database"} {
		for _, entry := range []string{"http", "mcp"} {
			t.Run(backend+"/"+entry, func(t *testing.T) {
				e := newThreadEnv(t, recoveryStore(t, backend))
				ctx := context.Background()
				piece, plan := failedDirectionTodoStart(t, e, context.DeadlineExceeded)
				if piece.DoneAt == nil || piece.StartError == "" {
					t.Fatalf("the start did not fail: %+v", piece)
				}
				if _, p, i, err := e.s.remedyOf(ctx, piece.ID); err != nil || p.ID != plan.ID || i != 0 {
					t.Errorf("remedyOf: %+v, %d, %v; want task 0 of plan %s", p, i, err, plan.ID)
				}
				if entry == "http" {
					if w := e.do(http.MethodPost, "/api/v1/todos/"+piece.ID+"/retry", ""); w.Code != http.StatusOK {
						t.Fatalf("HTTP retry: %d %s", w.Code, w.Body.String())
					}
				} else {
					args, _ := json.Marshal(map[string]string{"todo_id": piece.ID, "reason": "The computer did not answer; start it again."})
					if _, err := e.s.runTool(ctx, "server", "m1", "task_retry", json.RawMessage(args)); err != nil {
						t.Fatalf("task_retry: %v", err)
					}
				}
				t.Cleanup(func() {
					if !t.Failed() {
						return
					}
					cur := todoNow(e.s, piece.ID)
					p, err := e.s.loadPlan(ctx, plan.ID)
					var task PlanTask
					if err == nil && len(p.Tasks) > 0 {
						task = p.Tasks[0]
					}
					t.Logf("at the end: %d starts; to-do done=%v agents=%d start error %q; plan task error %q (%v); starting %d",
						len(e.f.started()), cur.DoneAt != nil, len(cur.Agents), cur.StartError, task.Error, err, e.s.taskStarting.Load())
				})
				waitFor(t, "the retried agent on the same to-do", func() bool {
					cur := todoNow(e.s, piece.ID)
					return len(e.f.started()) == 2 && cur.DoneAt == nil && len(cur.Agents) == 1
				})
				starts := e.f.started()
				if starts[1]["cwd"] != starts[0]["cwd"] || starts[1]["permission_mode"] != starts[0]["permission_mode"] {
					t.Fatalf("the retry did not start the plan's task as it was: %+v", starts)
				}
				if cur := todoNow(e.s, piece.ID); cur.PlanID != "" || cur.ReopenedAt == nil || cur.StartError != "" || todoCount(e.s) != 1 {
					t.Fatalf("the to-do after the retry: %+v; %d to-dos", cur, todoCount(e.s))
				}
				if entry == "mcp" {
					waitFor(t, "the retry recorded on the plan's task", func() bool {
						p, err := e.s.loadPlan(ctx, plan.ID)
						return err == nil && p.Tasks[0].Start != nil && p.Tasks[0].Start.State == remedyStarted && p.Tasks[0].Start.Attempt == 1
					})
				}
				if w := e.do(http.MethodPost, "/api/v1/todos/"+piece.ID+"/retry", ""); w.Code != http.StatusOK {
					t.Fatalf("HTTP retry of an open to-do: %d %s", w.Code, w.Body.String())
				}
				if len(e.f.started()) != 2 {
					t.Fatalf("retrying an open to-do started another agent: %d starts", len(e.f.started()))
				}
			})
		}
	}
}

func TestDirectionTodoWithoutAssignmentStaysNotRetryable(t *testing.T) {
	shortTaskStartAdopt(t)
	for _, backend := range []string{"memory", "database"} {
		t.Run(backend, func(t *testing.T) {
			e := newThreadEnv(t, recoveryStore(t, backend))
			ctx := context.Background()
			retryTool := func(id string) error {
				args, _ := json.Marshal(map[string]string{"todo_id": id, "reason": "Start it again."})
				_, err := e.s.runTool(ctx, "server", "m1", "task_retry", json.RawMessage(args))
				return err
			}
			piece, plan := failedDirectionTodoStart(t, e, context.DeadlineExceeded)
			if err := e.s.patchPlanTask(ctx, plan.ID, 0, func(task *PlanTask) { task.TodoID = "" }); err != nil {
				t.Fatal(err)
			}
			if err := retryTool(piece.ID); !errors.Is(err, errTaskNotInPlan) {
				t.Fatalf("task_retry with no binding: %v", err)
			}
			if w := e.do(http.MethodPost, "/api/v1/todos/"+piece.ID+"/retry", ""); w.Code != http.StatusConflict {
				t.Fatalf("HTTP retry with no binding: %d %s", w.Code, w.Body.String())
			}
			if cur := todoNow(e.s, piece.ID); cur.DoneAt == nil || cur.StartError == "" {
				t.Fatalf("a refused retry reopened the to-do: %+v", cur)
			}
			if _, err := e.s.retryTask(ctx, piece.ID); !errors.Is(err, errTaskNotInPlan) {
				t.Fatalf("retryTask with no binding: %v", err)
			}

			if _, err := runJSON(t, e.s, "m1", "todo_create", map[string]any{"title": "Buy milk"}); err != nil {
				t.Fatal(err)
			}
			own := mustTodo(t, e.s, "Buy milk")
			bound := &TaskPlan{ID: "plan_bound", Conversation: "m1", State: planStarted, CreatedAt: time.Now(), UpdatedAt: time.Now(),
				Tasks: []PlanTask{{Title: own.Title, Prompt: own.Title, Machine: "box", Cwd: "/code/app", TodoID: own.ID}}}
			if err := e.s.savePlan(ctx, bound); err != nil {
				t.Fatal(err)
			}
			if err := e.s.failTodo(ctx, own.ID, "the computer did not answer"); err != nil {
				t.Fatal(err)
			}
			if err := retryTool(own.ID); !errors.Is(err, errTaskNotRetryable) {
				t.Fatalf("task_retry of a to-do nobody opened: %v", err)
			}
			if w := e.do(http.MethodPost, "/api/v1/todos/"+own.ID+"/retry", ""); w.Code != http.StatusConflict {
				t.Fatalf("HTTP retry of a to-do nobody opened: %d %s", w.Code, w.Body.String())
			}
			if n := len(e.f.started()); n != 1 {
				t.Fatalf("a refused retry reached the node: %d starts", n)
			}
			if _, err := e.s.retryTask(ctx, own.ID); !errors.Is(err, errTaskNotRetryable) {
				t.Fatalf("retryTask for a to-do nobody opened: %v", err)
			}
		})
	}
}

func TestDirectionTodoAmbiguousAssignmentStaysNotRetryable(t *testing.T) {
	shortTaskStartAdopt(t)
	for _, backend := range []string{"memory", "database"} {
		t.Run(backend, func(t *testing.T) {
			e := newThreadEnv(t, recoveryStore(t, backend))
			ctx := context.Background()
			piece, _ := failedDirectionTodoStart(t, e, context.DeadlineExceeded)
			second := &TaskPlan{ID: "plan_second", Conversation: piece.Origin, State: planStarted,
				CreatedAt: time.Now(), UpdatedAt: time.Now(),
				Tasks: []PlanTask{{Title: "second binding", Prompt: "again", Machine: "m1", Cwd: "/code", TodoID: piece.ID}}}
			if err := e.s.savePlan(ctx, second); err != nil {
				t.Fatal(err)
			}
			if _, _, _, err := e.s.remedyOf(ctx, piece.ID); !errors.Is(err, errTaskNotInPlan) {
				t.Fatalf("ambiguous direction-todo assignment did not fail remedy closed: %v", err)
			}
			args, _ := json.Marshal(map[string]string{"todo_id": piece.ID, "reason": "Start it again."})
			if _, err := e.s.runTool(ctx, "server", "m1", "task_retry", json.RawMessage(args)); !errors.Is(err, errTaskNotInPlan) {
				t.Fatalf("ambiguous direction-todo assignment was retried: %v", err)
			}
			if w := e.do(http.MethodPost, "/api/v1/todos/"+piece.ID+"/retry", ""); w.Code != http.StatusConflict {
				t.Fatalf("HTTP retry of an ambiguous assignment: %d %s", w.Code, w.Body.String())
			}
			if n := len(e.f.started()); n != 1 {
				t.Fatalf("an ambiguous retry reached the node: %d starts", n)
			}
		})
	}
}

func TestDirectionTodoRemedyExpiresWithItsTab(t *testing.T) {
	for _, backend := range []string{"memory", "database"} {
		t.Run(backend, func(t *testing.T) {
			e := newThreadEnv(t, recoveryStore(t, backend))
			ctx := context.Background()
			piece, plan := failedDirectionTodoStart(t, e, keptRefusal(proto.CodeShellWaiting))
			if piece.DoneAt != nil {
				t.Fatalf("failed at once, not remedied: %+v", piece)
			}
			if _, p, i, err := e.s.remedyOf(ctx, piece.ID); err != nil || p.ID != plan.ID || p.Tasks[i].Start == nil || p.Tasks[i].Start.State != remedying {
				t.Errorf("remedyOf: %+v, %d, %v; want the remedy on plan %s", p, i, err, plan.ID)
			}
			if err := e.s.patchPlanTask(ctx, plan.ID, 0, func(task *PlanTask) { task.Start.Until = time.Now().Add(-time.Second) }); err != nil {
				t.Fatal(err)
			}
			e.s.remedyWatch(ctx, todoNow(e.s, piece.ID), time.Now(), e.s.planHistoryOnce())
			if cur := todoNow(e.s, piece.ID); cur.DoneAt == nil || cur.StartError == "" {
				t.Fatalf("the remedy outlived its tab: %+v", cur)
			}
			if p, err := e.s.loadPlan(ctx, plan.ID); err != nil || p.Tasks[0].Start == nil || p.Tasks[0].Start.State != remedyFailed || p.Tasks[0].Start.By != "hub" {
				t.Fatalf("the plan's task after its tab: %+v, %v", p, err)
			}
		})
	}
}

// The supervisor's sweep reads the plans' execution history once for its whole pass, not once per task: the history
// holds every plan ever started, and a to-do with no plan id of its own is found only there.
func TestRemedyWatchSharesTheSweepsPlanHistoryRead(t *testing.T) {
	for _, backend := range []string{"memory", "database"} {
		t.Run(backend, func(t *testing.T) {
			base := recoveryStore(t, backend)
			s, f := newQuietServiceOn(t, base)
			s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
			ctx := context.Background()
			setSettings(t, s, func(v *Settings) { v.Leaders = []string{"lead1"} })
			f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
				proto.Session{SessionID: "lead1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
			var plans []*TaskPlan
			for _, title := range []string{"Tablet layout", "Phone layout"} {
				if _, err := runJSON(t, s, "lead1", "todo_create", map[string]any{"title": title}); err != nil {
					t.Fatal(err)
				}
				piece := mustTodo(t, s, title)
				f.setFailStart(keptRefusal(proto.CodeShellWaiting))
				if _, err := s.toolTaskPlan(ctx, "lead1", reuseArgs(true, piece.ID)); err != nil {
					t.Fatal(err)
				}
				all, err := s.conversationPlans(ctx, "lead1")
				if err != nil {
					t.Fatal(err)
				}
				i := slices.IndexFunc(all, func(p *TaskPlan) bool { return p.Tasks[0].ReuseTodo == piece.ID })
				if i < 0 {
					t.Fatalf("no plan for %s among %+v", piece.ID, all)
				}
				plan := all[i]
				waitFor(t, "the kept-tab remedy of "+title, func() bool {
					p, err := s.loadPlan(ctx, plan.ID)
					return err == nil && p.Tasks[0].Start != nil && p.Tasks[0].Start.State == remedying
				})
				if err := s.patchPlanTask(ctx, plan.ID, 0, func(task *PlanTask) { task.Start.Until = time.Now().Add(-time.Second) }); err != nil {
					t.Fatal(err)
				}
				plans = append(plans, plan)
				f.setFailStart(nil)
			}
			var counting *countingPlanHistoryStore
			if base != nil {
				counting = &countingPlanHistoryStore{Store: s.store().(*repositorystore.Store)}
				s.setStore(func() Store { return overrideRepos(counting.Store, counting) })
			}
			s.superviseWatch(ctx, time.Now())
			for _, plan := range plans {
				p, err := s.loadPlan(ctx, plan.ID)
				if err != nil {
					t.Fatal(err)
				}
				if r := p.Tasks[0].Start; r == nil || r.State != remedyFailed || r.By != "hub" {
					t.Fatalf("the remedy did not end on the sweep: %+v", r)
				}
			}
			if counting != nil && counting.reads.Load() != 1 {
				t.Fatalf("plan execution history reads: %d, want one shared read", counting.reads.Load())
			}
		})
	}
}

func TestSuperviseTickSharesPlanHistoryRead(t *testing.T) {
	ctx := t.Context()
	timings := superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
	s, _ := newQuietServiceTimed(t, taskRecoveryDatabase(t), timings)
	task := pendingRecoveryTask(t, s, "")
	if err := s.superviseTodo(ctx, task.TodoID, "conv1", nil, 0); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if err := s.savePlan(ctx, &TaskPlan{
		ID: "plan_stuck", Conversation: "conv1", State: planStarted,
		CreatedAt: started, UpdatedAt: started, Tasks: []PlanTask{task},
	}); err != nil {
		t.Fatal(err)
	}
	counting := &countingPlanHistoryStore{Store: s.store().(*repositorystore.Store)}
	s.setStore(func() Store { return overrideRepos(counting.Store, counting) })

	s.superviseWatch(ctx, started.Add(2*stuckAfter))

	s.readStuckLedger(ctx, func(ledger *stuckLedger) {
		if ledger.Incidents[task.TodoID] == nil {
			t.Error("the supervised to-do with an indirect plan binding was not detected as stuck")
		}
	})
	if reads := counting.reads.Load(); reads != 1 {
		t.Fatalf("plan execution history reads per supervision tick: got %d, want 1", reads)
	}
}

func TestSuperviseTickSeesPlanUpdatedByExpiredRemedy(t *testing.T) {
	ctx := t.Context()
	timings := superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
	s, _ := newQuietServiceTimed(t, taskRecoveryDatabase(t), timings)
	updated := time.Now().Add(-2 * stuckAfter)
	expiring := pendingRecoveryTask(t, s, "")
	expiring.Start = &StartRemedy{State: remedying, Until: updated, Reason: "The tab expired."}
	siblingTodo, err := s.insertTodo(ctx, db.TodoRow{
		ID: "todo_plan_sibling", Title: "Verify the second change", Origin: "conv1", CreatedAt: updated, UpdatedAt: updated,
	})
	if err != nil {
		t.Fatal(err)
	}
	sibling := PlanTask{Title: siblingTodo.Title, TodoID: siblingTodo.ID, Machine: "box", Cwd: "/code/app"}
	for _, task := range []PlanTask{expiring, sibling} {
		if err := s.superviseTodo(ctx, task.TodoID, "conv1", nil, 0); err != nil {
			t.Fatal(err)
		}
	}
	plan := &TaskPlan{ID: "plan_siblings", Conversation: "conv1", State: planStarted,
		CreatedAt: updated, UpdatedAt: updated, Tasks: []PlanTask{expiring, sibling}}
	if err := s.savePlan(ctx, plan); err != nil {
		t.Fatal(err)
	}
	counting := &countingPlanHistoryStore{Store: s.store().(*repositorystore.Store)}
	s.setStore(func() Store { return overrideRepos(counting.Store, counting) })

	s.superviseWatch(ctx, time.Now().Add(stuckAfter/2))

	if todo := todoNow(s, expiring.TodoID); !todo.failedStart() {
		t.Fatalf("the expired remedy did not fail its start: %+v", todo)
	}
	if reads := counting.reads.Load(); reads != 1 {
		t.Errorf("plan history reads: got %d, want one for the tick and no full read for the write", reads)
	}
	s.readStuckLedger(ctx, func(ledger *stuckLedger) {
		if incident := ledger.Incidents[sibling.TodoID]; incident != nil {
			t.Errorf("the sibling was reported stuck using the old plan timestamp: %+v", incident)
		}
	})
}
