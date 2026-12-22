package plancheck

import (
	"context"
	"errors"
	"testing"
	"time"

	dc "github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchcontrol"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// PendingTransfer races independent handoff operations against one durable source.
func PendingTransfer(t *testing.T, d *db.DB, todo, revision string) {
	ctx := t.Context()
	run, err := d.ReadTodoRun(ctx, todo)
	if err != nil {
		t.Fatal(err)
	}
	requirements, err := d.DispatchRequirements(ctx, todo)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.ReserveDispatch(ctx, todo, "transfer-a", "box", "agent01", revision, "outdated", run); !errors.Is(err, db.ErrTodoRunChanged) {
		t.Fatalf("stale requirements: %v", err)
	}
	type result struct {
		ctx context.Context
		id  string
		err error
	}
	results := make(chan result, 2)
	for _, id := range []string{"transfer-a", "transfer-b"} {
		_, _, err := d.CreateTodoContextHandoff(ctx, db.TodoContextHandoffRow{ID: id, OperationID: id, TodoID: todo, SourceMachine: "box", SourceSession: "agent01", BriefRevision: revision})
		if err != nil {
			t.Fatal(err)
		}
	}
	stale := run
	stale.RunEpoch++
	if _, err := d.ReserveDispatch(ctx, todo, "transfer-a", "box", "agent01", revision, requirements, stale); !errors.Is(err, db.ErrTodoRunChanged) {
		t.Fatalf("stale epoch: %v", err)
	}
	for _, id := range []string{"transfer-a", "transfer-b"} {
		go func() {
			c, err := d.ReserveDispatch(ctx, todo, id, "box", "agent01", revision, requirements, run)
			results <- result{c, id, err}
		}()
	}
	a, b := <-results, <-results
	if a.err != nil {
		a, b = b, a
	}
	if a.err != nil || !errors.Is(b.err, db.ErrTodoRunChanged) {
		t.Fatalf("competing claims: %v %v", a.err, b.err)
	}
	report := func(sid string) error {
		return d.AppendFeed(db.WithDispatchWriter(ctx, todo, "box", sid), db.FeedRow{ID: "report-" + sid, Kind: "report", Ref: todo, Conversation: "m1", At: time.Now()})
	}
	if err := report("agent01"); !errors.Is(err, db.ErrTodoRunChanged) {
		t.Fatalf("source wrote while pending: %v", err)
	}
	writer := db.WithDispatchWriter(ctx, todo, "box", "agent01")
	if err := d.PutDispatchWriterSetting(writer, db.TodoStagesKey, map[string]any{}); !errors.Is(err, db.ErrTodoRunChanged) {
		t.Fatalf("stale stage: %v", err)
	}
	if err := d.PutTodoSupervision(writer, db.TodoSupervisionRow{TodoID: todo}); !errors.Is(err, db.ErrTodoRunChanged) {
		t.Fatalf("stale supervision: %v", err)
	}
	if _, err := d.PutTaskBriefState(writer, "ignored", nil, time.Now()); !errors.Is(err, db.ErrTodoRunChanged) {
		t.Fatalf("stale brief: %v", err)
	}
	if err := d.ReleaseTodoAgent(ctx, todo, "box", "agent01", time.Now()); err != nil {
		t.Fatal(err)
	}
	link := func(c context.Context, sid string) error {
		_, err := d.LinkTodoAgentWithSource(c, todo, "box", sid, "", "", "codex", "", "assistant", "", time.Now(), &run)
		return err
	}
	if err := link(ctx, "stranger"); !errors.Is(err, db.ErrTodoRunChanged) {
		t.Fatalf("unfenced link: %v", err)
	}
	if err := link(a.ctx, "next"); err != nil {
		t.Fatal(err)
	}
	settle := func(c context.Context, sid, status string) error {
		_, err := d.UpdateTodoContextHandoffDelivery(c, a.id, "box", sid, "codex", status, "", time.Now())
		return err
	}
	if err := settle(a.ctx, "next", "unknown"); err != nil {
		t.Fatal(err)
	}
	if err := report("next"); !errors.Is(err, db.ErrTodoRunChanged) {
		t.Fatalf("unconfirmed write: %v", err)
	}
	if err := settle(a.ctx, "other", "accepted"); !errors.Is(err, db.ErrTodoRunChanged) {
		t.Fatalf("wrong target: %v", err)
	}
	if err := d.RecoverDispatch(ctx, todo, a.id, "box", "next"); err != nil {
		t.Fatal(err)
	}
	if err := settle(a.ctx, "next", "accepted"); err != nil {
		t.Fatal(err)
	}
	if err := settle(a.ctx, "next", "unknown"); !errors.Is(err, db.ErrTodoRunChanged) {
		t.Fatalf("late reversal: %v", err)
	}
	if err := report("next"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.InsertTodoDecision(ctx, db.TodoDecisionRow{ID: "extra", TodoID: todo, Source: db.DecisionCard, Question: "new choice", Choice: "changed", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := report("next"); !errors.Is(err, db.ErrTodoRunChanged) {
		t.Fatalf("late report after decision: %v", err)
	}
}

// exchangeDB supplies synthetic host receipts only inside the isolated fixture.
type exchangeDB struct{ *db.DB }

func Exchanges(d *db.DB) *exchangeDB { return &exchangeDB{d} }

func (d *exchangeDB) DispatchExchange(_ context.Context, todo, attempt, key, machine, session string) (string, dc.Receipt, string, time.Time, bool) {
	if todo == "" || key == "" || attempt == "" || machine != "box" || session == "" {
		return "", dc.Receipt{}, "", time.Time{}, false
	}
	request := "synthetic-" + key
	got := dc.Receipt{Request: request, Model: "gpt-5", Effort: "high"}
	if session == "agent01" {
		got.Request = "wrong-response"
	}
	return request, got, "header", time.Now(), true
}

func RetryExchange(t *testing.T, database *db.DB, todo string, send func(context.Context) error, replace func(context.Context) error) {
	t.Helper()
	ctx := t.Context()
	first, _, err := dc.Quality(ctx, nil, todo, "", 1, func(int) (string, string, int, time.Time, []assistantwire.ReviewCheck) {
		return "rework", "quality_defect", 1, time.Unix(1, 0), []assistantwire.ReviewCheck{{Criterion: "test", Evidence: "one"}}
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []context.Context{ctx, dc.RetryContext(first, database, todo, "stay", nil), dc.RetryContext(first, database, todo, "retry", nil), dc.RetryContext(first, database, todo, "retry", nil)} {
		if err := send(c); err != nil {
			t.Fatal(err)
		}
	}
	if err := replace(secondQuality(t, database, todo, nil)); err != nil {
		t.Fatal(err)
	}
	rows := bindings(t, database)
	if len(rows) != 2 {
		t.Fatalf("got %d bindings", len(rows))
	}
	a, b := rows[0].Detail, rows[1].Detail
	if a["action_kind"] != "quality_retry" || a["requested_model"] != nil || a["served_model"] != nil || a["served_effort"] != nil || a["match"] != "unknown" {
		t.Fatal("wrong-request receipt attributed to retry")
	}
	if b["action_kind"] != "quality_next" || b["served_model"] != "gpt-5" || b["served_effort"] != "high" || b["match"] != "matched" || b["attempt_id"] == a["attempt_id"] || b["action_key"] == a["action_key"] {
		t.Fatal("missing independent replacement receipt")
	}
	for _, row := range rows {
		key := row.Detail["action_key"].(string)
		if row.Detail["request_id"] != "r_"+dc.Digest("synthetic-"+key) {
			t.Fatal("expected only request digest")
		}
	}
}

// DropConfirmation simulates the manager disappearing after the real link
// transaction committed and before the delivery status could be saved.
type interruptedDB struct{ *db.DB }

func DropConfirmation(d *db.DB) *interruptedDB { return &interruptedDB{d} }

func (d *interruptedDB) UpdateTodoContextHandoffDelivery(context.Context, string, string, string, string, string, string, time.Time) (*db.TodoContextHandoffRow, error) {
	return nil, context.DeadlineExceeded
}
