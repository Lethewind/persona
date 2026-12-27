package taskapp

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/prompts"
)

func TestPrerequisiteSummary(t *testing.T) {
	limit := strings.Repeat("é", 240)
	for _, tc := range []struct {
		reason     string
		closed     bool
		text, want string
	}{
		{"done", true, "", ""},
		{"done", true, " \t\n ", ""},
		{"done", true, "  Checked\r\n two\titems. ", "Checked two items."},
		{"done", true, limit, limit},
		{"done", true, limit + "more", limit},
		{"done", false, "reopened", ""},
		{"pr_merged", false, "pending", ""},
		{"user_check", false, "pending", ""},
		{"cancelled", true, "cancelled", ""},
		{"start_failed", true, "failed", ""},
	} {
		if got := PrerequisiteSummary(tc.reason, tc.closed, tc.text); got != tc.want {
			t.Errorf("%s (closed=%t): got %q, want %q", tc.reason, tc.closed, got, tc.want)
		}
	}
}

func TestPrerequisiteSummaryFromFullAndColdRows(t *testing.T) {
	ctx := t.Context()
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip(dbtest.Env + " not set")
	}
	store, err := db.Open(ctx, dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	done := time.Now().UTC().Add(-30 * 24 * time.Hour)
	row := db.TodoRow{ID: "pre", Title: "Check", Notes: "Full notes", DoneAt: &done,
		DoneBy: db.DoneByReview, DoneReason: "Checks passed", CreatedAt: done, UpdatedAt: done}
	if err := store.CreateTodo(ctx, row); err != nil {
		t.Fatal(err)
	}
	defer store.DeleteTodo(ctx, row.ID)
	for _, headerOnly := range []bool{false, true} {
		rows, err := store.ListTodos(db.WithTodoSelection(ctx, []string{row.ID}, headerOnly))
		if err != nil || len(rows) != 1 {
			t.Fatalf("headerOnly=%t: got %d rows, err=%v", headerOnly, len(rows), err)
		}
		got := PrerequisiteSummary("done", rows[0].DoneAt != nil, rows[0].DoneReason)
		if got != row.DoneReason || (rows[0].Notes == "") != headerOnly {
			t.Errorf("headerOnly=%t: summary=%q, notes=%q", headerOnly, got, rows[0].Notes)
		}
	}
}

func TestAfterAttentionAndSnapshot(t *testing.T) {
	ids := []string{"merged", "pending", "failed", "cancelled"}
	states := map[string]string{"failed": "start_failed", "cancelled": "cancelled"}
	satisfied := []prompts.SupervisePrerequisite{{ID: "merged", Reason: "pr_merged"}}
	outcomes := func() []prompts.SupervisePrerequisite {
		return AfterOutcomes(ids, satisfied, func(id string) prompts.SupervisePrerequisite {
			return prompts.SupervisePrerequisite{ID: id, Reason: states[id]}
		})
	}
	if got := AfterAttentionKey(outcomes()); got != "" {
		t.Fatalf("open prerequisite produced an attention key %q", got)
	}
	states["pending"] = "done"
	if got := AfterAttentionKey(outcomes()); got != "@attention:cancelled:cancelled,failed:start_failed" {
		t.Fatalf("attention key = %q", got)
	}
	after := SnapshotAfter(outcomes(), false)
	if after.Ready || after.Cancelled != 1 || after.StartFailed != 1 {
		t.Fatalf("unexpected blocked summary: %+v", after)
	}
	entries := []prompts.SuperviseEntry{{Kind: "todo_ready", TodoReady: &prompts.SuperviseTodoReady{
		Satisfied: outcomes(), NeedsAttention: true,
	}}}
	for _, want := range []string{"failed to start", "cancelled", "decide whether to proceed"} {
		if got := prompts.RenderWorkerSupervise(entries); !strings.Contains(got, want) {
			t.Errorf("worker message does not contain %q:\n%s", want, got)
		}
	}
}

func TestSnapshotChildrenAndAfterRendering(t *testing.T) {
	children := SnapshotChildren{}.Count("done").Count("done").Count("cancelled").Count("start_failed").Count("").RollState("waiting").RollState("working")
	if children.ParentState("not_started") != "working" {
		t.Fatalf("unexpected child rollup: %+v", children)
	}
	parent := prompts.SnapshotTask{ID: "parent"}
	children.SetSnapshotProgress(&parent)
	got := prompts.RenderSnapshot(prompts.Snapshot{Tasks: []prompts.SnapshotTask{
		parent,
		{ID: "ready", After: SnapshotAfter(nil, true)},
		{ID: "blocked", After: SnapshotAfter([]prompts.SupervisePrerequisite{{Reason: "cancelled"}, {Reason: "start_failed"}}, false)},
		{ID: "pending", After: SnapshotAfter(nil, false)},
	}})
	for _, want := range []string{"子项 2/5 已完成，1 项已取消，1 项启动失败", "前置已就绪，待执行或收口", "前置阻塞，待处置（1 项已取消）（1 项启动失败）", "等待前置就绪"} {
		if !strings.Contains(got, want) {
			t.Errorf("snapshot does not contain %q:\n%s", want, got)
		}
	}
}
