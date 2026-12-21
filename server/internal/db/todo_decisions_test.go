package db

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestCommitTodoDecisionAnswer(t *testing.T) {
	d, ctx := open(t), t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond)
	const id = "todo_round"
	if err := d.CreateTodo(ctx, TodoRow{ID: id, Title: id, CreatedAt: at, UpdatedAt: at}); err != nil {
		t.Fatal(err)
	}
	key := decisionAskPrefix + at.Format(time.RFC3339Nano)
	row := TodoDecisionRow{ID: "first", TodoID: id, AskID: key, Question: longCardQuestion(), Choice: "A", Source: DecisionCard, SourceMessage: key, CreatedAt: at}
	receipt := map[string]string{"choice": "A", "answer": "A", "relay_text": "Selected A", "delivery": "pending"}
	answer := map[string]any{"asked_at": at, "accepted_at": at, "chosen": "A", "answer_receipt": receipt}
	if _, ok, err := d.CommitTodoDecisionAnswer(ctx, row, answer); ok || !errors.Is(err, ErrTodoStateConflict) {
		t.Fatalf("missing card: %v, %v", ok, err)
	}
	asks := map[string]any{id: map[string]any{"asked_at": at.Add(time.Second)}, "other": map[string]any{"chosen": "keep"}}
	if err := d.PutAcceptanceSettings(ctx, asks, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := d.CommitTodoDecisionAnswer(ctx, row, answer); ok || !errors.Is(err, ErrTodoStateConflict) {
		t.Fatalf("stale round: %v, %v", ok, err)
	}
	if rows, err := d.ListTodoDecisions(ctx, id, true); err != nil || len(rows) != 0 {
		t.Fatalf("partial decision after refused card update: %+v, %v", rows, err)
	}
	asks[id] = map[string]any{"asked_at": at}
	if err := d.PutAcceptanceSettings(ctx, asks, nil); err != nil {
		t.Fatal(err)
	}
	for _, other := range []string{"B", ""} {
		receipt["answer"], receipt["relay_text"] = other, "Selected B"
		if _, ok, err := d.CommitTodoDecisionAnswer(ctx, row, answer); ok || !errors.Is(err, ErrTodoStateConflict) {
			t.Fatalf("inconsistent payload: %v, %v", ok, err)
		}
	}
	receipt["answer"], receipt["relay_text"] = "A", "Selected A"
	if _, ok, err := d.CommitTodoDecisionAnswer(ctx, row, answer); !ok || err != nil {
		t.Fatalf("commit: %v, %v", ok, err)
	}
	if rows, err := d.ListTodoDecisions(ctx, id, true); err != nil || len(rows) != 1 || rows[0].Question != row.Question {
		t.Fatalf("expected the complete card question, got %d rows, err=%v", len(rows), err)
	}
	row.ID = "retry"
	if _, ok, err := d.CommitTodoDecisionAnswer(ctx, row, answer); ok || !errors.Is(err, ErrTodoStateConflict) {
		t.Fatalf("overwrote an answered round: %v, %v", ok, err)
	}
	var saved map[string]struct{ Chosen string }
	if _, err := d.Setting(ctx, "assistant.acceptance", &saved); err != nil || saved[id].Chosen != "A" || saved["other"].Chosen != "keep" {
		t.Fatalf("saved cards: %+v, %v", saved, err)
	}
}

func TestTodoDecisions(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	base := time.Date(2026, 11, 4, 10, 0, 0, 0, time.UTC)
	for _, id := range []string{"todo_a", "todo_b"} {
		if err := d.CreateTodo(ctx, TodoRow{ID: id, Title: id, CreatedAt: base, UpdatedAt: base}); err != nil {
			t.Fatal(err)
		}
	}
	add := func(r TodoDecisionRow) bool {
		t.Helper()
		ok, err := d.InsertTodoDecision(ctx, r)
		if err != nil {
			t.Fatalf("insert %s: %v", r.ID, err)
		}
		return ok
	}
	add(TodoDecisionRow{ID: "d1", TodoID: "todo_a", Question: "用哪个库？", Choice: "pgx", Reason: "已经在用", Source: DecisionManual, CreatedAt: base.Add(time.Minute)})
	add(TodoDecisionRow{ID: "d2", TodoID: "todo_a", Question: "迁移号", Choice: "0311", Source: DecisionCard,
		SourceMachine: "box", SourceSession: "s1", SourceMessage: "ix1", CreatedAt: base.Add(2 * time.Minute)})
	// The same card's answer again is not a second decision.
	if add(TodoDecisionRow{ID: "d2b", TodoID: "todo_a", Question: "迁移号", Choice: "0311", Source: DecisionCard,
		SourceMachine: "box", SourceSession: "s1", SourceMessage: "ix1", CreatedAt: base.Add(3 * time.Minute)}) {
		t.Fatal("a card's answer was written twice")
	}
	// Manual decisions with the same question are separate decisions.
	add(TodoDecisionRow{ID: "d3", TodoID: "todo_a", Question: "用哪个库？", Choice: "database/sql", Reason: "少一个依赖",
		Source: DecisionManual, SupersedesID: "d1", CreatedAt: base.Add(4 * time.Minute)})

	live, err := d.ListTodoDecisions(ctx, "todo_a", false)
	if err != nil {
		t.Fatal(err)
	}
	if ids(live) != "d2,d3" {
		t.Fatalf("in effect = %s, want d2,d3", ids(live))
	}
	if live[1].SupersedesID != "d1" || live[0].SourceMessage != "ix1" || live[0].SourceMachine != "box" {
		t.Fatalf("rows = %+v", live)
	}
	all, err := d.ListTodoDecisions(ctx, "todo_a", true)
	if err != nil {
		t.Fatal(err)
	}
	if ids(all) != "d1,d2,d3" || all[0].SupersededBy != "d3" || all[2].SupersededBy != "" {
		t.Fatalf("all = %+v", all)
	}
	if got, _ := d.GetTodo(ctx, "todo_a"); !got.UpdatedAt.Equal(base.Add(4 * time.Minute)) {
		t.Fatalf("todo updated_at = %v", got.UpdatedAt)
	}

	// Only an earlier decision of the same todo can be superseded.
	add(TodoDecisionRow{ID: "e1", TodoID: "todo_b", Question: "q", Choice: "c", Source: DecisionManual, CreatedAt: base.Add(time.Minute)})
	for name, r := range map[string]TodoDecisionRow{
		"other todo's": {ID: "x1", TodoID: "todo_a", Question: "q", Choice: "c", SupersedesID: "e1", CreatedAt: base.Add(time.Hour)},
		"missing":      {ID: "x2", TodoID: "todo_a", Question: "q", Choice: "c", SupersedesID: "nope", CreatedAt: base.Add(time.Hour)},
		"later":        {ID: "x3", TodoID: "todo_a", Question: "q", Choice: "c", SupersedesID: "d3", CreatedAt: base},
	} {
		if _, err := d.InsertTodoDecision(ctx, r); !errors.Is(err, ErrDecisionSupersede) {
			t.Fatalf("%s: err = %v, want ErrDecisionSupersede", name, err)
		}
	}
	if _, err := d.InsertTodoDecision(ctx, TodoDecisionRow{ID: "x4", TodoID: "gone", Question: "q", Choice: "c", CreatedAt: base}); !errors.Is(err, ErrTodoNotFound) {
		t.Fatalf("missing todo: err = %v", err)
	}

	// Marking afterwards: d2 superseded by d3 too; then d3 no longer supersedes anything and d1 is back in effect.
	if _, err := d.SetTodoDecisionSupersedes(ctx, "todo_a", "d2", "d3", base.Add(time.Hour)); !errors.Is(err, ErrDecisionSupersede) {
		t.Fatalf("superseding a later one: err = %v", err)
	}
	if _, err := d.SetTodoDecisionSupersedes(ctx, "todo_a", "d2", "d2", base.Add(time.Hour)); !errors.Is(err, ErrDecisionSupersede) {
		t.Fatalf("superseding itself: err = %v", err)
	}
	if _, err := d.SetTodoDecisionSupersedes(ctx, "todo_b", "d2", "", base.Add(time.Hour)); !errors.Is(err, ErrDecisionNotFound) {
		t.Fatalf("another todo's decision: err = %v", err)
	}
	got, err := d.SetTodoDecisionSupersedes(ctx, "todo_a", "d3", "d2", base.Add(time.Hour))
	if err != nil || got.SupersedesID != "d2" {
		t.Fatalf("set = %+v, %v", got, err)
	}
	live, _ = d.ListTodoDecisions(ctx, "todo_a", false)
	if ids(live) != "d1,d3" {
		t.Fatalf("after re-marking, in effect = %s, want d1,d3", ids(live))
	}
	if _, err := d.SetTodoDecisionSupersedes(ctx, "todo_a", "d3", "", base.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	live, _ = d.ListTodoDecisions(ctx, "todo_a", false)
	if ids(live) != "d1,d2,d3" {
		t.Fatalf("after clearing, in effect = %s", ids(live))
	}

	// Deleting the todo takes its decisions.
	if err := d.DeleteTodo(ctx, "todo_a"); err != nil {
		t.Fatal(err)
	}
	if left, _ := d.ListTodoDecisions(ctx, "todo_a", true); len(left) != 0 {
		t.Fatalf("left after delete: %+v", left)
	}
}

func ids(rows []TodoDecisionRow) string {
	s := ""
	for i, r := range rows {
		if i > 0 {
			s += ","
		}
		s += r.ID
	}
	return s
}

// TodoDecisionsSince is every todo's decisions in effect written inside the window, oldest first.
func TestTodoDecisionsSince(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	base := time.Date(2026, 11, 4, 10, 0, 0, 0, time.UTC)
	for _, id := range []string{"todo_a", "todo_b"} {
		if err := d.CreateTodo(ctx, TodoRow{ID: id, Title: id, CreatedAt: base, UpdatedAt: base}); err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range []TodoDecisionRow{
		{ID: "old", TodoID: "todo_a", Question: "Merge the PR now?", Choice: "Yes", Source: DecisionCard, SourceMessage: "ix0", CreatedAt: base.Add(-time.Minute)},
		{ID: "d1", TodoID: "todo_a", Question: "What next?", Choice: "Wait", Source: DecisionManual, CreatedAt: base},
		{ID: "d2", TodoID: "todo_b", Question: "Merge the PR now?", Choice: "Yes", Source: DecisionCard,
			SourceMachine: "box", SourceSession: "s1", SourceMessage: "ix1", CreatedAt: base.Add(time.Minute)},
		{ID: "d3", TodoID: "todo_a", Question: "What next?", Choice: "Merge", Source: DecisionManual, SupersedesID: "d1", CreatedAt: base.Add(2 * time.Minute)},
		{ID: "d4", TodoID: "todo_b", Question: "Push?", Choice: "Yes", Source: DecisionAgent, CreatedAt: base.Add(3 * time.Minute)},
	} {
		if ok, err := d.InsertTodoDecision(ctx, r); err != nil || !ok {
			t.Fatalf("insert %s: %v %v", r.ID, ok, err)
		}
	}
	rows, err := d.TodoDecisionsSince(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	// Not the one from before the window, nor the one a later decision replaced; both todos', in the order written.
	if ids(rows) != "d2,d3,d4" {
		t.Fatalf("since = %s, want d2,d3,d4", ids(rows))
	}
	if r := rows[0]; r.TodoID != "todo_b" || r.Source != DecisionCard || r.SourceMessage != "ix1" || r.SourceMachine != "box" ||
		r.Choice != "Yes" || !r.CreatedAt.Equal(base.Add(time.Minute)) || rows[1].SupersedesID != "d1" {
		t.Fatalf("rows = %+v", rows)
	}
	if rows, err := d.TodoDecisionsSince(ctx, base.Add(time.Hour)); err != nil || len(rows) != 0 {
		t.Fatalf("after the last: %+v, %v", rows, err)
	}
}

// Vary the CJK characters so compression cannot hide an oversized B-tree key.
func longCardQuestion() string {
	chars := make([]rune, 2048)
	for i := range chars {
		chars[i] = '\u4e00' + rune(i)
	}
	return "Which sample should we keep? " + string(chars)
}

func TestInsertTodoDecisionLongCardQuestions(t *testing.T) {
	d, ctx := open(t), t.Context()
	at := time.Now().UTC()
	const id = "long_card"
	if err := d.CreateTodo(ctx, TodoRow{ID: id, Title: "Choose", CreatedAt: at, UpdatedAt: at}); err != nil {
		t.Fatal(err)
	}
	first := TodoDecisionRow{ID: "first", TodoID: id, Question: longCardQuestion(), Choice: "A",
		Source: DecisionCard, SourceMessage: "card:first", CreatedAt: at}
	if ok, err := d.InsertTodoDecision(ctx, first); err != nil || !ok {
		t.Fatalf("insert: %v, %v", ok, err)
	}
	retry := first
	retry.ID = "retry"
	if ok, err := d.InsertTodoDecision(ctx, retry); err != nil || ok {
		t.Fatalf("duplicate: %v, %v", ok, err)
	}
	second := first
	second.ID, second.Source, second.Question = "second", DecisionManual, first.Question+" Why?"
	_, inserted, err := d.CommitTodoAnswer(ctx, id, []TodoDecisionRow{second}, nil, at)
	if err != nil || len(inserted) != 1 {
		t.Fatalf("second question: inserted %d, err=%v", len(inserted), err)
	}
	retry = second
	retry.ID = "another_retry"
	if _, inserted, err := d.CommitTodoAnswer(ctx, id, []TodoDecisionRow{retry}, nil, at); err != nil || len(inserted) != 0 {
		t.Fatalf("duplicate answer: inserted %d, err=%v", len(inserted), err)
	}
	rows, err := d.ListTodoDecisions(ctx, id, true)
	if err != nil || len(rows) != 2 {
		t.Fatalf("expected two questions, got %d, err=%v", len(rows), err)
	}
	want := map[string]string{first.ID: first.Question, second.ID: second.Question}
	for _, row := range rows {
		if row.SourceMessage != first.SourceMessage || row.Question != want[row.ID] {
			t.Fatalf("unexpected card or question for %s", row.ID)
		}
	}
}

func TestInsertTodoDecisionConcurrentLongCardRetry(t *testing.T) {
	d, ctx := open(t), t.Context()
	at := time.Now().UTC()
	const id = "concurrent_card"
	if err := d.CreateTodo(ctx, TodoRow{ID: id, Title: "Choose", CreatedAt: at, UpdatedAt: at}); err != nil {
		t.Fatal(err)
	}
	card := TodoDecisionRow{ID: "card", TodoID: id, Question: longCardQuestion(), Choice: "A",
		Source: DecisionCard, SourceMessage: "same:message", CreatedAt: at}
	manual := card
	manual.ID, manual.Source = "manual", DecisionManual
	type result struct {
		inserted bool
		err      error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	go func() {
		<-start
		ok, err := d.InsertTodoDecision(ctx, card)
		results <- result{ok, err}
	}()
	go func() {
		<-start
		_, rows, err := d.CommitTodoAnswer(ctx, id, []TodoDecisionRow{manual}, nil, at)
		results <- result{len(rows) == 1, err}
	}()
	close(start)
	a, b := <-results, <-results
	if a.err != nil || b.err != nil || a.inserted == b.inserted {
		t.Fatalf("expected one writer to insert: %+v, %+v", a, b)
	}
	rows, err := d.ListTodoDecisions(ctx, id, true)
	if err != nil || len(rows) != 1 || rows[0].Question != card.Question || rows[0].SourceMessage != card.SourceMessage {
		t.Fatalf("expected one complete decision, got %d rows, err=%v", len(rows), err)
	}
}
