package ext

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestMergeOwnerLedgerDedupAndOrder(t *testing.T) {
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	done := now.Add(-time.Hour)
	tasks := []TaskSummary{
		{ID: "task_1", Title: "Core", Manager: "m", UpdatedAt: now},
		{ID: "shared_1", Title: "Task title", UpdatedAt: now},
		{ID: "sch_1", Title: "Scheduled", UpdatedAt: now},
		{ID: "todo_ask_3", Title: "Ask", AskPending: true, UpdatedAt: now},
		{ID: "ask:4", Title: "Ask id prefix", UpdatedAt: now},
		{ID: "  ", Title: "blank id skipped"},
	}
	personal := []PersonalTodo{
		{ID: "personal_1", Title: "Milk", Section: "today", Notes: "Oat", UpdatedAt: now},
		{ID: "shared_1", Section: "week", Notes: "shared notes", Priority: "high", DoneAt: &done},
		{ID: "sch_1", ScheduleOnly: true},
		{ID: "  ", Title: "blank skipped"},
	}
	rows := MergeOwnerLedger(tasks, personal)

	wantIDs := []string{"task_1", "shared_1", "sch_1", "todo_ask_3", "ask:4", "personal_1"}
	if len(rows) != len(wantIDs) {
		t.Fatalf("len=%d want %d: %+v", len(rows), len(wantIDs), rows)
	}
	for i, want := range wantIDs {
		if rows[i].ID != want {
			t.Errorf("order[%d]=%q want %q", i, rows[i].ID, want)
		}
	}
	byID := map[string]OwnerLedgerRow{}
	for _, row := range rows {
		byID[row.ID] = row
	}
	shared := byID["shared_1"]
	if shared.Title != "Task title" {
		t.Errorf("task title must win, got %q", shared.Title)
	}
	if shared.Notes != "shared notes" || shared.Section != "week" || shared.Priority != "high" {
		t.Errorf("personal checklist fields must fill overlap: %+v", shared)
	}
	if shared.DoneAt == nil || !shared.DoneAt.Equal(done) {
		t.Errorf("personal done time must fill missing task lifecycle: %+v", shared.DoneAt)
	}
	sch := byID["sch_1"]
	if !sch.ScheduleOnly {
		t.Error("schedule_only flag must be OR-merged")
	}
	if !byID["todo_ask_3"].AskPending || !byID["ask:4"].AskPending {
		t.Error("ask rows must be pending from flag or ID convention")
	}
	if byID["personal_1"].Section != "today" || byID["personal_1"].Notes != "Oat" {
		t.Errorf("personal-only row mapped wrong: %+v", byID["personal_1"])
	}
}

func TestMergeOwnerLedgerTaskLifecycleWins(t *testing.T) {
	doneTask := time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)
	donePersonal := doneTask.Add(2 * time.Hour)
	cancelled := doneTask.Add(-time.Hour)
	rows := MergeOwnerLedger(
		[]TaskSummary{{
			ID: "t1", Title: "T", DoneAt: doneTask, CancelledAt: cancelled,
			EffectiveDirectionID: "d1", EffectiveDirectionName: "Dir",
		}},
		[]PersonalTodo{{ID: "t1", DoneAt: &donePersonal}},
	)
	if len(rows) != 1 {
		t.Fatalf("want one row, got %d", len(rows))
	}
	row := rows[0]
	if row.DoneAt == nil || !row.DoneAt.Equal(doneTask) {
		t.Errorf("task done_at must win over personal: %v", row.DoneAt)
	}
	if row.CancelledAt == nil || !row.CancelledAt.Equal(cancelled) {
		t.Errorf("cancelled_at missing: %v", row.CancelledAt)
	}
	if row.DirectionID != "d1" || row.DirectionName != "Dir" {
		t.Errorf("direction must come from task: %+v", row)
	}
}

func TestIsAskOwnerID(t *testing.T) {
	for id, want := range map[string]bool{
		"todo_ask_1": true,
		"ask:abc":    true,
		"todo_1":     false,
		"task_1":     false,
		"":           false,
	} {
		if got := isAskOwnerID(id); got != want {
			t.Errorf("isAskOwnerID(%q)=%v want %v", id, got, want)
		}
	}
}

func TestOpenOwnerTodosExcludesCancelledRows(t *testing.T) {
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	rows := []OwnerLedgerRow{
		{ID: "open_1", Title: "Open task"},
		{ID: "cancelled_only", Title: "Cancelled task", CancelledAt: &now},
		{ID: "done_only", Title: "Done task", DoneAt: &now},
		{ID: "ask_cancelled", Title: "Cancelled ask", AskPending: true, CancelledAt: &now},
		{ID: "ask_open", Title: "Open ask", AskPending: true},
		{ID: "blank_title", Title: "   "},
	}
	got := OpenOwnerTodos(rows)
	if len(got) != 2 {
		t.Fatalf("len=%d want 2: %+v", len(got), got)
	}
	if got[0].ID != "open_1" || got[0].Ask != nil {
		t.Fatalf("got[0]=%+v, want open_1 without Ask", got[0])
	}
	if got[1].ID != "ask_open" || got[1].Ask == nil {
		t.Fatalf("got[1]=%+v, want ask_open with Ask", got[1])
	}
}

func TestMergeOwnerLedgerDeduplicatesRepeatedTaskIDs(t *testing.T) {
	t1 := time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Minute)
	tasks := []TaskSummary{
		{ID: "shared", Title: "Older title", UpdatedAt: t1},
		{ID: "mid", Title: "Middle", UpdatedAt: t1},
		{ID: "shared", Title: "Fresher title", UpdatedAt: t2},
		{ID: "stale_repeat", Title: "Newest", UpdatedAt: t2},
		{ID: "stale_repeat", Title: "Stale", UpdatedAt: t1},
	}
	personal := []PersonalTodo{
		{ID: "shared", Section: "today", Notes: "personal note"},
	}
	rows := MergeOwnerLedger(tasks, personal)
	wantIDs := []string{"shared", "mid", "stale_repeat"}
	if len(rows) != len(wantIDs) {
		t.Fatalf("len=%d want %d: %+v", len(rows), len(wantIDs), rows)
	}
	for i, want := range wantIDs {
		if rows[i].ID != want {
			t.Fatalf("order[%d]=%q want %q", i, rows[i].ID, want)
		}
	}
	if rows[0].Title != "Fresher title" || rows[0].Section != "today" || rows[0].Notes != "personal note" {
		t.Fatalf("shared row not deduplicated/merged cleanly: %+v", rows[0])
	}
	if rows[2].Title != "Newest" {
		t.Fatalf("stale duplicate regressed fresher task snapshot: %+v", rows[2])
	}
}

func TestReadOwnerLedgerRejectsRepeatedCursor(t *testing.T) {
	t.Run("immediate_repeat", func(t *testing.T) {
		calls := 0
		_, err := ReadOwnerLedger(context.Background(), OwnerLedgerSource{
			Tasks: func(_ context.Context, o ListTasksOptions) (TaskListResult, error) {
				calls++
				if calls > 5 {
					return TaskListResult{}, errors.New("test safety cap exceeded")
				}
				return TaskListResult{
					Tasks:             []TaskSummary{{ID: "t1", Title: "One"}},
					NextCursor:        "cur_loop",
					OwnerRowsIncluded: true,
				}, nil
			},
			Personal: func(context.Context) (PersonalTodoListResult, error) {
				t.Error("personal must not be called after repeated cursor")
				return PersonalTodoListResult{}, nil
			},
		}, OwnerLedgerOptions{})
		if err == nil || calls > 2 {
			t.Fatalf("want repeated-cursor error within 2 calls, got calls=%d err=%v", calls, err)
		}
	})

	t.Run("multi_page_cycle", func(t *testing.T) {
		calls := 0
		_, err := ReadOwnerLedger(context.Background(), OwnerLedgerSource{
			Tasks: func(_ context.Context, o ListTasksOptions) (TaskListResult, error) {
				calls++
				if calls > 5 {
					return TaskListResult{}, errors.New("test safety cap exceeded")
				}
				switch o.Cursor {
				case "":
					return TaskListResult{Tasks: []TaskSummary{{ID: "t1", Title: "One"}}, NextCursor: "c1", OwnerRowsIncluded: true}, nil
				case "c1":
					return TaskListResult{Tasks: []TaskSummary{{ID: "t2", Title: "Two"}}, NextCursor: "c2", OwnerRowsIncluded: true}, nil
				default:
					return TaskListResult{Tasks: []TaskSummary{{ID: "t3", Title: "Three"}}, NextCursor: "c1", OwnerRowsIncluded: true}, nil
				}
			},
		}, OwnerLedgerOptions{})
		if err == nil || calls > 3 {
			t.Fatalf("want cursor-cycle error within 3 calls, got calls=%d err=%v", calls, err)
		}
	})
}

func TestReadOwnerLedgerShortCircuitsOnUnhonoredPage(t *testing.T) {
	taskCalls := 0
	legacyCalls := 0
	res, err := ReadOwnerLedger(context.Background(), OwnerLedgerSource{
		Tasks: func(_ context.Context, o ListTasksOptions) (TaskListResult, error) {
			taskCalls++
			if taskCalls > 3 {
				return TaskListResult{}, errors.New("too many unhonored pages")
			}
			return TaskListResult{
				Tasks:             []TaskSummary{{ID: "old", Title: "Old"}},
				NextCursor:        "page2",
				OwnerRowsIncluded: false,
			}, nil
		},
		Personal: func(context.Context) (PersonalTodoListResult, error) {
			t.Error("personal must not be called on unhonored fallback")
			return PersonalTodoListResult{}, nil
		},
		Todos: func(_ context.Context, _ ListTodosOptions) (TodoListResult, error) {
			legacyCalls++
			return TodoListResult{Todos: []Todo{{ID: "leg1", Title: "Legacy"}}}, nil
		},
	}, OwnerLedgerOptions{LegacyFallback: true})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if taskCalls != 1 || legacyCalls != 1 {
		t.Fatalf("got taskCalls=%d legacyCalls=%d, want 1 and 1", taskCalls, legacyCalls)
	}
	if res.Dual || len(res.Rows) != 1 || res.Rows[0].ID != "leg1" {
		t.Fatalf("unexpected fallback result: %+v", res)
	}
}
