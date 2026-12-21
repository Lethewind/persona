package db

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

func TestTodoDetailsByID(t *testing.T) {
	d, ctx := open(t), t.Context()
	old := time.Now().UTC().Truncate(time.Microsecond).Add(-8 * 24 * time.Hour)
	ids := make([]string, 257)
	for i := range ids {
		id := fmt.Sprintf("closed-%d", i)
		ids[i] = id
		if err := d.CreateTodo(ctx, TodoRow{ID: id, Title: "Check", Notes: "notes " + id, DoneAt: &old, CreatedAt: old, UpdatedAt: old}); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.PutTodoSupervision(ctx, TodoSupervisionRow{TodoID: ids[0], Supervisor: "owner", DoneWhen: []string{"ready"}, Reviews: json.RawMessage(`[{"verdict":"accepted"}]`), UpdatedAt: old}); err != nil {
		t.Fatal(err)
	}
	before := d.pool.primary.p.Stat().AcquireCount()
	rows, err := d.TodoDetailsByID(ctx, append(ids, "absent"))
	if err != nil || len(rows) != len(ids) {
		t.Fatalf("batch: %v, %d rows", err, len(rows))
	}
	if calls := d.pool.primary.p.Stat().AcquireCount() - before; calls != 1 {
		t.Fatalf("expected one batch, got %d pool acquisitions", calls)
	}
	for _, row := range rows {
		if row.Notes != "notes "+row.ID {
			t.Fatal(row.ID)
		}
		if row.ID != ids[0] {
			if len(row.Ledger) != 0 {
				t.Fatal("unexpected ledger", string(row.Ledger))
			}
			continue
		}
		var ledger TodoSupervisionRow
		if err := json.Unmarshal(row.Ledger, &ledger); err != nil || ledger.TodoID != row.ID || len(ledger.DoneWhen) != 1 || len(ledger.Reviews) == 0 || !ledger.UpdatedAt.Equal(old) {
			t.Fatalf("ledger: %v, %s", err, row.Ledger)
		}
	}
	if rows, err := d.TodoDetailsByID(ctx, nil); err != nil || len(rows) != 0 {
		t.Fatal("empty batch", err)
	}
}
