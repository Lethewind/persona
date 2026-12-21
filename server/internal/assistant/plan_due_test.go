//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue/integration"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// An open supervised task past its deadline wakes its supervisor at once (before the hour the other stuck causes
// wait), then the main conversation when nobody acted within stuckEscalateAfter. A deadline moved into the future
// ends the stretch; passing that one starts a new one.
func TestStuckWatchWakesForAnOverdueTaskThenEscalates(t *testing.T) {
	deadlineFixture(t).CheckCycle(t, stuckEscalateAfter)
}

// Parked, with the owner, at the owner's check and closed tasks past their deadline wake nobody.
func TestStuckWatchLeavesExemptOverdueTasksAlone(t *testing.T) {
	integration.CheckDeadlineHolds(t, deadlineFixture)
}

func TestDeadlineEditsAndWorkerProgress(t *testing.T) {
	t.Run("edits", func(t *testing.T) { deadlineFixture(t).CheckEdits(t) })
	t.Run("worker", func(t *testing.T) { deadlineFixture(t).CheckWorker(t) })
}

func deadlineFixture(t *testing.T) integration.Deadline {
	s, f := newQuietService(t)
	stopSupervisionTimers(s)
	ctx := t.Context()
	id := mustCreateTodo(t, ctx, s, "sample overdue task", "do the sample work").ID
	mustDo(t, s.superviseTodo(ctx, id, "conv1", []string{"the sample is done"}, 0))
	assignSupervisor(t, s, id, "conv_lead")
	return integration.Deadline{
		Edit: func(at *time.Time) {
			updated, err := s.editTodo(ctx, id, db.TodoEdit{SetDue: true, DueAt: at})
			mustDo(t, err)
			if at != nil && !updated.overdue(*at, time.UTC) {
				t.Fatal("due instant excluded")
			}
		},
		Watch: func(now time.Time) []integration.Wake {
			var out []integration.Wake
			for _, g := range s.stuckWatch(ctx, now, nil) {
				out = append(out, integration.Wake{Kind: g.Kind, Key: g.Key, Detail: g.Detail, To: s.digestTo(ctx, s.settings(ctx), g),
					Holds: func() bool { return s.stuckSignalHolds(ctx, g) }})
			}
			return out
		},
		Follow: func(at time.Time) {
			_, _, err := s.updateSupervision(ctx, id, func(v *Supervision) bool {
				v.FollowedUpAt = &at
				return true
			})
			mustDo(t, err)
		},
		State: func(state string, now time.Time) {
			if state == "working" || state == "progress" || state == "stopped" {
				status := proto.StateWorking
				if state == "stopped" {
					status = proto.StateIdle
				}
				f.setSessions("box", proto.Session{MachineID: "box", SessionID: "sample", State: status, UpdatedAt: now})
				if state == "stopped" {
					return
				}
			}
			switch state {
			case "card":
				s.ownerWaits.mu.Lock()
				s.ownerWaits.initLocked()
				s.ownerWaits.cards["card"] = ownerActionWait{TodoID: id}
				s.ownerWaits.mu.Unlock()
			case "decision":
				s.accept.mu.Lock()
				s.accept.asks[id] = &acceptAsk{Conclusion: true, Outcome: outcomeDecide, AskedAt: now}
				s.accept.mu.Unlock()
			default:
				s.todos.mu.Lock()
				defer s.todos.mu.Unlock()
				task := s.todos.todos[id]
				v := task.Supervision.clone()
				task.Supervision = v
				switch state {
				case "parked":
					v.State = reviewParked
					v.Reviews = append(v.Reviews, TaskReview{At: now, Verdict: reviewParked, Until: now.Add(5 * time.Hour), WaitingOn: parkSomeoneElse, Parks: 1})
				case "closed":
					task.DoneAt = &now
				case "cancelled":
					task.CancelledAt = &now
				case "wait":
					task.WaitState = &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitUser}
				case "working":
					task.Agents = []TodoAgent{{MachineID: "box", SessionID: "sample", LinkedAt: now.Add(-time.Minute)}}
				case "progress":
					v.Progress = &TaskProgress{At: now}
				default:
					v.State = state
				}
			}
		},
	}
}

// planOne plans one task from conv1 with the given overrides and returns the receipt and the to-do it started on.
func planOne(t *testing.T, s *Service, over map[string]any) (string, Todo) {
	t.Helper()
	known := map[string]bool{}
	for _, todo := range s.todosOf(context.Background(), "conv1") {
		known[todo.ID] = true
	}
	raw, err := json.Marshal(briefTask(over))
	if err != nil {
		t.Fatal(err)
	}
	out, err := s.toolTaskPlan(context.Background(), "conv1", raw)
	if err != nil {
		t.Fatal(err)
	}
	var found Todo
	waitFor(t, "the task's to-do", func() bool {
		for _, todo := range s.todosOf(context.Background(), "conv1") {
			if !known[todo.ID] || over["todo_id"] == todo.ID {
				if todo.Supervision != nil {
					found = todo
					return true
				}
			}
		}
		return false
	})
	return out, found
}

func TestTaskPlanGivesEverySupervisedTaskADeadline(t *testing.T) {
	s, _ := newQuietService(t)
	ctx := context.Background()

	integration.CheckPlanDeadlines(t, autoDueMin, func(over map[string]any) integration.PlanReceipt {
		text, todo := planOne(t, s, over)
		return integration.PlanReceipt{Text: text, ID: todo.ID, DueAt: todo.DueAt}
	}, func(kept time.Time) string {
		held := mustCreateTodo(t, ctx, s, "sample held to-do", "the sample work")
		setTodoDue(t, s, held.ID, kept)
		return held.ID
	})

	// A due already past is refused.
	raw, _ := json.Marshal(briefTask(map[string]any{"title": "sample past deadline", "due": "2020-01-01T00:00:00Z"}))
	if _, err := s.toolTaskPlan(ctx, "conv1", raw); err == nil || !strings.Contains(err.Error(), "already past") {
		t.Fatalf("a past due: err = %v", err)
	}
}
