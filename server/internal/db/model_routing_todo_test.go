package db

import (
	"context"
	"testing"
	"time"
)

// TestModelRoutingsForTodoReturnsNewestBounded pins the detail-path indexed
// read: only the named todo's rows, newest first, capped at limit. It skips
// without PERSONA_TEST_DATABASE_URL (CI provides the throwaway database).
func TestModelRoutingsForTodoReturnsNewestBounded(t *testing.T) {
	d, ctx := open(t), context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	rows := []ModelRoutingRow{
		{At: now.Add(-3 * time.Minute), TodoID: "mr-todo-a", ProfileID: "p", Active: true, Tier: "dev", Model: "m1", Reason: "kept"},
		{At: now.Add(-2 * time.Minute), TodoID: "mr-todo-a", ProfileID: "p", Active: false, Tier: "dev", Model: "m2", Reason: "shadow"},
		{At: now.Add(-time.Minute), TodoID: "mr-todo-a", ProfileID: "p", Active: false, Tier: "core", Model: "m3", Reason: "shadow2"},
		{At: now.Add(-time.Minute), TodoID: "mr-todo-other", ProfileID: "p", Active: true, Tier: "dev", Model: "other"},
	}
	for _, r := range rows {
		if err := d.PutModelRouting(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	got, err := d.ModelRoutingsForTodo(ctx, "mr-todo-a", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("want 3 rows for todo, got %d", len(got))
	}
	if !got[0].At.After(got[2].At) && got[0].At.Before(got[1].At) {
		t.Fatalf("rows not newest-first: %+v", got)
	}
	if got[0].Model != "m3" || got[1].Model != "m2" {
		t.Fatalf("order wrong: %s then %s", got[0].Model, got[1].Model)
	}
	limited, err := d.ModelRoutingsForTodo(ctx, "mr-todo-a", 2)
	if err != nil || len(limited) != 2 {
		t.Fatalf("limit not applied: rows=%d err=%v", len(limited), err)
	}
	if limited[0].Model != "m3" || limited[1].Model != "m2" {
		t.Fatalf("limited order wrong: %+v", limited)
	}
	if empty, err := d.ModelRoutingsForTodo(ctx, "mr-todo-none", 20); err != nil || len(empty) != 0 {
		t.Fatalf("missing todo must return empty, got %+v err=%v", empty, err)
	}
	if nilRows, err := d.ModelRoutingsForTodo(ctx, "", 20); err != nil || nilRows != nil {
		t.Fatalf("empty todo must short-circuit, got %+v err=%v", nilRows, err)
	}
}
