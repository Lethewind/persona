package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"pgregory.net/rapid"
)

type planHistory struct {
	rows []TaskPlanRow
	err  error
}

func (h planHistory) TaskPlans(context.Context, string) ([]TaskPlanRow, error) {
	return h.rows, h.err
}

func TestConversationPlanFallback(t *testing.T) {
	ctx := t.Context()
	history := planHistory{rows: []TaskPlanRow{{State: "started"}, {State: "open"}, {State: "dismissed"}}}
	if found, err := HasOpenTaskPlan(ctx, history, "sample"); !found || err != nil {
		t.Fatalf("pending decision = %v, %v", found, err)
	}
	open, err := OpenTaskPlansForConversation(ctx, history, "sample")
	if err != nil || len(open) != 1 || open[0].State != "open" {
		t.Fatalf("open = %v, %v", open, err)
	}
	started, err := StartedQueuedTaskPlans(ctx, history, "sample")
	if err != nil || len(started) != 1 || started[0].State != "started" {
		t.Fatalf("started = %v, %v", started, err)
	}
	history.err = errors.New("history unavailable")
	if found, err := HasOpenTaskPlan(ctx, history, "sample"); found || !errors.Is(err, history.err) {
		t.Fatalf("relay must be able to fail closed: %v, %v", found, err)
	}
}

func TestHasOpenTaskPlanProjection(t *testing.T) {
	if strings.Contains(strings.ToLower(hasOpenTaskPlanSQL), "tasks") {
		t.Fatal("the existence check must never access the tasks column")
	}
}

func TestConversationPlanReads(t *testing.T) {
	d, ctx := open(t), t.Context()
	const conversation = "sample"
	// Shadow the table with a relation that cannot supply a task payload.
	var projected bool
	if err := d.pool.QueryRow(ctx, `WITH task_plans(conversation, state) AS (VALUES ('sample', 'open')) `+hasOpenTaskPlanSQL, conversation).Scan(&projected); err != nil || !projected {
		t.Fatalf("existence check needs only conversation and state: %v, %v", projected, err)
	}
	if found, err := HasOpenTaskPlan(ctx, d, conversation); err != nil || found {
		t.Fatalf("empty history = %v, %v", found, err)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	insert := func(id, conv, state, tasks string, legacy bool) {
		t.Helper()
		at = at.Add(time.Second)
		if err := d.CreateTaskPlan(ctx, TaskPlanRow{ID: id, Conversation: conv, State: state, Tasks: json.RawMessage(tasks), CreatedAt: at, UpdatedAt: at}); err != nil {
			t.Fatal(err)
		}
		if legacy {
			if _, err := d.pool.Exec(ctx, "UPDATE task_plans SET has_queue = NULL WHERE id = $1", id); err != nil {
				t.Fatal(err)
			}
		}
	}
	const mixed = `[{"queue":null},{"queue":{}},{}]`
	insert("other", "another", "open", mixed, false)
	insert("outside", "another", "started", mixed, false)
	insert("dismissed", conversation, "dismissed", mixed, false)
	insert("legacy", conversation, "started", mixed, true)
	insert("unknown", conversation, "started", `[{"queue":null}]`, true)
	insert("queued", conversation, "started", mixed, false)
	insert("unqueued", conversation, "started", `[{}]`, false)
	if found, err := HasOpenTaskPlan(ctx, d, conversation); err != nil || found {
		t.Fatalf("unrelated open plan = %v, %v", found, err)
	}
	insert("empty", conversation, "open", "[]", false)
	if found, err := HasOpenTaskPlan(ctx, d, conversation); err != nil || !found {
		t.Fatalf("an empty open plan still blocks the relay: %v, %v", found, err)
	}
	insert("pending", conversation, "open", mixed, false)
	for i := range 100 {
		insert(fmt.Sprintf("history-%d", i), conversation, "dismissed", `[{"text":"`+strings.Repeat("x", 8192)+`"}]`, false)
	}
	all, err := d.TaskPlans(ctx, conversation)
	if err != nil {
		t.Fatal(err)
	}
	openRows, err := OpenTaskPlansForConversation(ctx, d, conversation)
	if err != nil {
		t.Fatal(err)
	}
	queued, err := StartedQueuedTaskPlans(ctx, d, conversation)
	if err != nil {
		t.Fatal(err)
	}
	wantOpen := slices.DeleteFunc(slices.Clone(all), func(r TaskPlanRow) bool { return r.State != "open" })
	wantQueued := slices.DeleteFunc(slices.Clone(all), func(r TaskPlanRow) bool { return r.ID != "legacy" && r.ID != "queued" })
	if len(openRows) != 2 || !reflect.DeepEqual(openRows, wantOpen) || len(queued) != 2 || !reflect.DeepEqual(queued, wantQueued) {
		t.Fatalf("selection or ordering changed: open %v, queued %v", openRows, queued)
	}
	payload := func(rows []TaskPlanRow) int {
		total := 0
		for _, row := range rows {
			total += len(row.Tasks)
		}
		return total
	}
	t.Logf("task JSON bytes per conversation read: history=%d open=%d queued=%d", payload(all), payload(openRows), payload(queued))
}

// A long conversation with a single queued plan should only need the existing
// partial index, even when every plan has the same state.
func TestConversationPlanQueueIndex(t *testing.T) {
	d, ctx := open(t), t.Context()
	if _, err := d.pool.Exec(ctx, `INSERT INTO task_plans (id, conversation, tasks, state, has_queue)
		SELECT 'sample-' || n, 'sample', CASE WHEN n = 1 THEN '[{"queue":{}}]'::jsonb ELSE '[{}]'::jsonb END,
			'started', n = 1 FROM generate_series(1, 4096) n`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, "ANALYZE task_plans"); err != nil {
		t.Fatal(err)
	}
	rows, err := d.pool.Query(ctx, "EXPLAIN "+startedQueuedTaskPlansSQL, "sample")
	if err != nil {
		t.Fatal(err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	plan := strings.Join(lines, "\n")
	if !strings.Contains(plan, "task_plans_has_queue") {
		t.Fatalf("missing partial queue index:\n%s", plan)
	}
	t.Log(plan)
}

// Whatever a conversation's history, the bounded read is its whole history filtered: the plans started or dismissed and
// last changed at since or later, in the same order, from Postgres and from a store without the bounded read.
func TestRecentlyDecidedTaskPlansMatchHistory(t *testing.T) {
	d, ctx := open(t), t.Context()
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	run := 0
	rapid.Check(t, func(rt *rapid.T) {
		run++
		conversation := fmt.Sprintf("recent-%d", run)
		for i := range rapid.IntRange(0, 8).Draw(rt, "plans") {
			conv := conversation
			if rapid.Bool().Draw(rt, "elsewhere") {
				conv += "-other"
			}
			if err := d.CreateTaskPlan(ctx, TaskPlanRow{ID: fmt.Sprintf("%s-%d", conversation, i), Conversation: conv,
				State: rapid.SampledFrom([]string{"open", "started", "dismissed"}).Draw(rt, "state"), Tasks: json.RawMessage(`[{}]`),
				CreatedAt: base.Add(time.Duration(i) * time.Second),
				UpdatedAt: base.Add(time.Duration(rapid.IntRange(0, 6).Draw(rt, "changed")) * time.Minute)}); err != nil {
				rt.Fatal(err)
			}
		}
		since := base.Add(time.Duration(rapid.IntRange(0, 7).Draw(rt, "since")) * time.Minute)
		all, err := d.TaskPlans(ctx, conversation)
		if err != nil {
			rt.Fatal(err)
		}
		var want []TaskPlanRow
		for _, r := range all {
			if r.State != "open" && !r.UpdatedAt.Before(since) {
				want = append(want, r)
			}
		}
		for name, st := range map[string]conversationPlans{"postgres": d, "fallback": planHistory{rows: all}} {
			got, err := RecentlyDecidedTaskPlans(ctx, st, conversation, since)
			if err != nil || len(got) != len(want) || len(want) > 0 && !reflect.DeepEqual(got, want) {
				rt.Fatalf("%s: got %v, %v; want %v", name, got, err, want)
			}
		}
	})
	down := planHistory{err: errors.New("history unavailable")}
	if _, err := RecentlyDecidedTaskPlans(ctx, down, "sample", base); !errors.Is(err, down.err) {
		t.Fatalf("a failed read must not look like an empty history: %v", err)
	}
}

// BenchmarkConversationTaskPlans reads a conversation with 260 plans of 8 KB, two of them decided within the window:
// all of them, as every message's live snapshot did, and only the two it shows.
func BenchmarkConversationTaskPlans(b *testing.B) {
	d, now := open(b), time.Now().UTC()
	tasks := json.RawMessage(`[{"prompt":"` + strings.Repeat("p", 8<<10) + `"}]`)
	for i := range 260 {
		row := TaskPlanRow{ID: fmt.Sprintf("plan_%03d", i), Conversation: "main1", State: "started", Tasks: tasks, CreatedAt: now.Add(time.Duration(i-260) * time.Hour)}
		if row.UpdatedAt = row.CreatedAt; i >= 258 {
			row.UpdatedAt = now
		}
		if err := d.CreateTaskPlan(b.Context(), row); err != nil {
			b.Fatal(err)
		}
	}
	for name, since := range map[string][]time.Time{"all": nil, "recent": {now.Add(-15 * time.Minute)}} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if rows, err := ConversationTaskPlans(b.Context(), d, "main1", since...); err != nil || len(rows) != 2+258*(1-len(since)) {
					b.Fatal(len(rows), err)
				}
			}
		})
	}
}
