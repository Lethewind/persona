//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"pgregory.net/rapid"
)

func assertEditCASRejectsStale(t testing.TB, s *Service, id string, staleRev int64) {
	t.Helper()
	title := "stale-overwrite"
	_, err := s.editTodo(t.Context(), id, db.TodoEdit{
		Title:           &title,
		ExpectedVersion: &staleRev,
	})
	var vc *db.TodoVersionConflictError
	if !errors.As(err, &vc) || vc.ExpectedVersion() != staleRev {
		t.Fatalf("expected TodoVersionConflictError(expected=%d), got %v", staleRev, err)
	}
}

func assertCancelCASRejectsStale(t testing.TB, s *Service, id string, staleRev int64) {
	t.Helper()
	_, err := s.cancelTodo(t.Context(), id, "stale-cancel", &staleRev)
	var vc *db.TodoVersionConflictError
	if !errors.As(err, &vc) || vc.ExpectedVersion() != staleRev {
		t.Fatalf("cancelTodo expected TodoVersionConflictError(expected=%d), got %v", staleRev, err)
	}
}

func TestTodoMutationStateRevisionStoreless(t *testing.T) {
	ctx := context.Background()

	t.Run("restoreTodo advances StateRevision and preserves UpdatedAt", func(t *testing.T) {
		e := newTodoEnv(t, nil)
		created := e.create("Restore revision task")
		before, ok := e.s.todoNow(created.ID)
		if !ok {
			t.Fatal("todo missing")
		}
		rev0 := before.StateRevision

		restored, err := e.s.restoreTodo(ctx, created.ID)
		if err != nil {
			t.Fatalf("restoreTodo: %v", err)
		}
		if restored.StateRevision != rev0+1 {
			t.Fatalf("restoreTodo StateRevision = %d, want %d", restored.StateRevision, rev0+1)
		}
		if !records.SameStoredTime(restored.UpdatedAt, before.UpdatedAt) {
			t.Fatalf("restoreTodo changed UpdatedAt: got %v, want %v", restored.UpdatedAt, before.UpdatedAt)
		}
		assertEditCASRejectsStale(t, e.s, created.ID, rev0)
		assertCancelCASRejectsStale(t, e.s, created.ID, rev0)
	})

	t.Run("retitleTodo advances StateRevision", func(t *testing.T) {
		e := newTodoEnv(t, nil)
		created := e.create("Initial title")
		rev0 := created.StateRevision

		retitled, ok, err := e.s.retitleTodo(ctx, created.ID, "Initial title", "Better title")
		if err != nil || !ok {
			t.Fatalf("retitleTodo: ok=%v err=%v", ok, err)
		}
		if retitled.StateRevision != rev0+1 {
			t.Fatalf("retitleTodo StateRevision = %d, want %d", retitled.StateRevision, rev0+1)
		}
		assertEditCASRejectsStale(t, e.s, created.ID, rev0)
		assertCancelCASRejectsStale(t, e.s, created.ID, rev0)
	})

	t.Run("putTodoExternalRun and clearTodoExternalRun advance StateRevision", func(t *testing.T) {
		e := newTodoEnv(t, nil)
		created := e.create("External run revision task")
		rev0 := created.StateRevision

		now := time.Now().UTC()
		run1 := assistantwire.TodoExternalRun{
			Source: "workflow", RunID: "run-1", Status: assistantwire.TodoExternalRunStatusRunning,
			Summary: "Step 1", UpdatedAt: now,
		}
		updated, changed, err := e.s.putTodoExternalRun(ctx, created.ID, run1, externalRunUpsert)
		if err != nil || !changed {
			t.Fatalf("putTodoExternalRun(running): changed=%v err=%v", changed, err)
		}
		if updated.StateRevision != rev0+1 {
			t.Fatalf("putTodoExternalRun StateRevision = %d, want %d", updated.StateRevision, rev0+1)
		}
		assertEditCASRejectsStale(t, e.s, created.ID, rev0)

		cleared, changed, err := e.s.clearTodoExternalRun(ctx, created.ID)
		if err != nil || !changed {
			t.Fatalf("clearTodoExternalRun: changed=%v err=%v", changed, err)
		}
		if cleared.StateRevision != rev0+2 {
			t.Fatalf("clearTodoExternalRun StateRevision = %d, want %d", cleared.StateRevision, rev0+2)
		}
		assertEditCASRejectsStale(t, e.s, created.ID, rev0+1)
		assertCancelCASRejectsStale(t, e.s, created.ID, rev0+1)
	})

	t.Run("storeless reviewDoneTodoLocked advances StateRevision by 1", func(t *testing.T) {
		e := newTodoEnv(t, nil)
		created := e.create("Direct reviewDoneTodoLocked task")
		rev0 := created.StateRevision

		e.s.todos.writing.Lock()
		row, after, err := e.s.reviewDoneTodoLocked(ctx, created.ID, &taskReviewClose{
			reason:   "All checks passed",
			accepted: true,
		}, nil, true)
		e.s.todos.writing.Unlock()
		if after != nil {
			after()
		}
		if err != nil || row == nil {
			t.Fatalf("reviewDoneTodoLocked: row=%v err=%v", row, err)
		}
		if row.StateRevision != rev0+1 {
			t.Fatalf("reviewDoneTodoLocked StateRevision = %d, want %d", row.StateRevision, rev0+1)
		}
		cur, ok := e.s.todoNow(created.ID)
		if !ok || cur.StateRevision != rev0+1 {
			t.Fatalf("in-memory StateRevision = %d, want %d (ok=%v)", cur.StateRevision, rev0+1, ok)
		}
		assertEditCASRejectsStale(t, e.s, created.ID, rev0)
		assertCancelCASRejectsStale(t, e.s, created.ID, rev0)
	})

	t.Run("storeless task_review accepted advances StateRevision and rejects stale CAS", func(t *testing.T) {
		s, f, todo := newSupervisedService(t)
		waitsForReview(t, s, f, todo.ID, "finished the task")
		before, ok := s.todoNow(todo.ID)
		if !ok {
			t.Fatal("todo missing")
		}
		rev0 := before.StateRevision

		reviewTask(t, s, todo.ID, map[string]any{
			"verdict": todobook.ReviewAccepted,
			"reason":  "All checks passed",
		})
		after, ok := s.todoNow(todo.ID)
		if !ok || after.DoneAt == nil {
			t.Fatalf("todo not closed after accepted review: %+v", after)
		}
		if after.StateRevision < rev0+1 {
			t.Fatalf("store-less task_review(accepted) StateRevision = %d, want >= %d", after.StateRevision, rev0+1)
		}
		assertEditCASRejectsStale(t, s, todo.ID, rev0)
		assertCancelCASRejectsStale(t, s, todo.ID, rev0)
	})
}

func TestTodoMutationStateRevisionRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ctx := context.Background()
		e := newTodoEnv(t, nil)
		created := e.create("Rapid root title")
		id := created.ID

		modelRev := created.StateRevision
		modelTitle := created.Title
		modelDone := false
		var extSeq int
		var hasExt bool
		now := time.Now().UTC()

		steps := rapid.IntRange(8, 28).Draw(rt, "steps")
		for step := range steps {
			op := rapid.IntRange(0, 7).Draw(rt, fmt.Sprintf("op_%d", step))
			// Always check that any stale revision < modelRev fails CAS.
			if modelRev > 0 {
				stale := rapid.Int64Range(0, modelRev-1).Draw(rt, fmt.Sprintf("stale_%d", step))
				badTitle := fmt.Sprintf("stale-%d", step)
				if _, err := e.s.editTodo(ctx, id, db.TodoEdit{Title: &badTitle, ExpectedVersion: &stale}); !errors.Is(err, db.ErrTodoVersionConflict) {
					rt.Fatalf("step %d: stale edit (expected=%d, current=%d) err = %v", step, stale, modelRev, err)
				}
			}

			switch op {
			case 0: // editTodo (matching ExpectedVersion)
				nextTitle := fmt.Sprintf("edited-%d", step)
				exp := modelRev
				got, err := e.s.editTodo(ctx, id, db.TodoEdit{Title: &nextTitle, ExpectedVersion: &exp})
				if err != nil {
					rt.Fatalf("step %d editTodo: %v", step, err)
				}
				modelRev++
				modelTitle = nextTitle
				if got.StateRevision != modelRev {
					rt.Fatalf("step %d editTodo rev=%d, want %d", step, got.StateRevision, modelRev)
				}
			case 1: // retitleTodo
				nextTitle := fmt.Sprintf("retitled-%d", step)
				got, ok, err := e.s.retitleTodo(ctx, id, modelTitle, nextTitle)
				if err != nil || !ok {
					rt.Fatalf("step %d retitleTodo(%q -> %q): ok=%v err=%v", step, modelTitle, nextTitle, ok, err)
				}
				modelRev++
				modelTitle = nextTitle
				if got.StateRevision != modelRev {
					rt.Fatalf("step %d retitleTodo rev=%d, want %d", step, got.StateRevision, modelRev)
				}
			case 2: // restoreTodo
				got, err := e.s.restoreTodo(ctx, id)
				if err != nil {
					rt.Fatalf("step %d restoreTodo: %v", step, err)
				}
				modelRev++
				if got.StateRevision != modelRev {
					rt.Fatalf("step %d restoreTodo rev=%d, want %d", step, got.StateRevision, modelRev)
				}
			case 3: // setTodoSomeday
				if modelDone {
					continue
				}
				until := now.Add(time.Duration(step+1) * time.Hour)
				got, err := e.s.setTodoSomeday(ctx, id, &until)
				if err != nil {
					rt.Fatalf("step %d setTodoSomeday: %v", step, err)
				}
				modelRev++
				if got.StateRevision != modelRev {
					rt.Fatalf("step %d setTodoSomeday rev=%d, want %d", step, got.StateRevision, modelRev)
				}
			case 4: // seeTodo
				got, err := e.s.seeTodo(ctx, id, step%2 == 0)
				if err != nil {
					rt.Fatalf("step %d seeTodo: %v", step, err)
				}
				modelRev++
				if got.StateRevision != modelRev {
					rt.Fatalf("step %d seeTodo rev=%d, want %d", step, got.StateRevision, modelRev)
				}
			case 5: // putTodoExternalRun / clearTodoExternalRun
				if modelDone {
					continue
				}
				if hasExt && rapid.Bool().Draw(rt, fmt.Sprintf("clear_ext_%d", step)) {
					got, changed, err := e.s.clearTodoExternalRun(ctx, id)
					if err != nil || !changed {
						rt.Fatalf("step %d clearTodoExternalRun: changed=%v err=%v", step, changed, err)
					}
					modelRev++
					hasExt = false
					if got.StateRevision != modelRev {
						rt.Fatalf("step %d clearTodoExternalRun rev=%d, want %d", step, got.StateRevision, modelRev)
					}
				} else {
					if !hasExt {
						extSeq++
					}
					run := assistantwire.TodoExternalRun{
						Source: "workflow", RunID: assistantwire.TodoExternalRunID(fmt.Sprintf("run-%d", extSeq)),
						Status: assistantwire.TodoExternalRunStatusRunning, Summary: fmt.Sprintf("s%d", step),
						UpdatedAt: now.Add(time.Duration(step+1) * time.Second),
					}
					got, changed, err := e.s.putTodoExternalRun(ctx, id, run, externalRunUpsert)
					if err != nil || !changed {
						rt.Fatalf("step %d putTodoExternalRun: changed=%v err=%v", step, changed, err)
					}
					modelRev++
					hasExt = true
					if got.StateRevision != modelRev {
						rt.Fatalf("step %d putTodoExternalRun rev=%d, want %d", step, got.StateRevision, modelRev)
					}
				}
			case 6: // reviewDoneTodoLocked (accepted or cancelled)
				if modelDone {
					done := false
					exp := modelRev
					got, err := e.s.editTodo(ctx, id, db.TodoEdit{Done: &done, ExpectedVersion: &exp})
					if err != nil {
						rt.Fatalf("step %d reopen: %v", step, err)
					}
					modelRev++
					modelDone = false
					if got.StateRevision != modelRev {
						rt.Fatalf("step %d reopen rev=%d, want %d", step, got.StateRevision, modelRev)
					}
					continue
				}
				accepted := rapid.Bool().Draw(rt, fmt.Sprintf("accepted_%d", step))
				e.s.todos.writing.Lock()
				row, after, err := e.s.reviewDoneTodoLocked(ctx, id, &taskReviewClose{
					reason:   fmt.Sprintf("review-%d", step),
					accepted: accepted,
				}, nil, true)
				e.s.todos.writing.Unlock()
				if after != nil {
					after()
				}
				if err != nil || row == nil {
					rt.Fatalf("step %d reviewDoneTodoLocked: row=%v err=%v", step, row, err)
				}
				modelRev++
				modelDone = true
				hasExt = row.ExternalRun != nil
				if row.StateRevision != modelRev {
					rt.Fatalf("step %d reviewDoneTodoLocked rev=%d, want %d", step, row.StateRevision, modelRev)
				}
			case 7: // check snapshot consistency
				cur, ok := e.s.todoNow(id)
				if !ok || cur.StateRevision != modelRev {
					rt.Fatalf("step %d snapshot rev=%d, want %d (ok=%v)", step, cur.StateRevision, modelRev, ok)
				}
			}
			// Verify JSON wire field carries the exact revision.
			cur, ok := e.s.todoNow(id)
			if !ok {
				rt.Fatalf("step %d todo disappeared", step)
			}
			raw, err := json.Marshal(cur)
			if err != nil {
				rt.Fatalf("marshal todo: %v", err)
			}
			var decoded struct {
				StateRevision int64 `json:"state_revision"`
			}
			if err := json.Unmarshal(raw, &decoded); err != nil {
				rt.Fatalf("unmarshal todo: %v", err)
			}
			if decoded.StateRevision != modelRev {
				rt.Fatalf("step %d marshaled state_revision=%d, want %d", step, decoded.StateRevision, modelRev)
			}
		}
	})
}
