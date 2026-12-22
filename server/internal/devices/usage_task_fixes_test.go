package devices

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/usageattrib"
)

// TestWireEventKindReviewVerdictMapping pins the high-priority mislabel fix:
// only accepted/rework map to acceptance/quality_rework; every other review
// verdict is a decision, never a quality rework.
func TestWireEventKindReviewVerdictMapping(t *testing.T) {
	cases := map[string]string{
		"accepted":   "acceptance",
		"rework":     "quality_rework",
		"parked":     "decision",
		"needs_user": "decision",
		"cancelled":  "decision",
		"":           "decision",
	}
	for verdict, want := range cases {
		got, ok := wireEventKind("task_reviewed", map[string]any{"verdict": verdict})
		if !ok || got != want {
			t.Fatalf("verdict=%q kind=%q ok=%v want %q", verdict, got, ok, want)
		}
	}
}

// TestEventsForTaskDecisionVerdictCarriesSummary proves parked/needs_user
// events are wire kind "decision" and still receive the ledger reason summary.
func TestEventsForTaskDecisionVerdictCarriesSummary(t *testing.T) {
	base := time.Date(2026, 12, 20, 13, 27, 0, 0, time.UTC)
	reviews := `[{"at":"2026-12-20T13:27:18.553Z","verdict":"parked","reason":"等待 CI 终态，先挂起"}]`
	b := taskFactsBundle{
		supervision: map[string]db.TodoSupervisionRow{
			"t1": {TodoID: "t1", Reviews: []byte(reviews)},
		},
		eventsByTodo: map[string][]db.WorkEvent{
			"t1": {{At: base.Add(18 * time.Second), Kind: "task_reviewed",
				Detail: map[string]any{"todo": "t1", "verdict": "parked", "round": 0}}},
		},
	}
	events := eventsForTask("t1", b)
	if len(events) != 1 {
		t.Fatalf("want 1 event, got %d", len(events))
	}
	if events[0].Kind != "decision" {
		t.Fatalf("parked review must be decision, got %q", events[0].Kind)
	}
	if events[0].Detail["summary"] != "等待 CI 终态，先挂起" {
		t.Fatalf("decision summary missing/wrong: %+v", events[0].Detail)
	}
}

// TestTaskWireProjectFromTodoRow pins the project backfill: the durable todo
// Project slug fills ProjectName; an empty project stays empty (never invented).
func TestTaskWireProjectFromTodoRow(t *testing.T) {
	d := newTaskTestDevices(&fakeTaskStore{})
	agg := &taskUsageAgg{models: map[modelKey]*modelAgg{}}
	b := taskFactsBundle{todos: map[string]db.TodoRow{
		"t1": {ID: "t1", Project: "persona"},
		"t2": {ID: "t2", Project: ""},
	}}
	if tw := d.taskWireFromFacts(usageattrib.TaskFacts{TodoID: "t1"}, agg, b); tw.ProjectName != "persona" {
		t.Fatalf("ProjectName=%q want persona", tw.ProjectName)
	}
	if tw := d.taskWireFromFacts(usageattrib.TaskFacts{TodoID: "t2"}, agg, b); tw.ProjectName != "" {
		t.Fatalf("empty Project must stay empty, got %q", tw.ProjectName)
	}
}

// TestAttemptsCarryRequestsMachineNameAndReportedModel pins the attempt fixes:
// requests come from accumulated token counts, the configured machine name is
// filled, and the dominant reported model is exposed while served stays null.
func TestAttemptsCarryRequestsMachineNameAndReportedModel(t *testing.T) {
	st := &fakeTaskStore{}
	d := newTaskTestDevices(st)
	d.byID = map[string]*Machine{"m1": {cfg: MachineConfig{ID: "m1", Name: "build-box"}}}
	start := time.Date(2026, 12, 20, 7, 33, 0, 0, time.UTC)
	bindings := []usageattrib.Binding{{TodoID: "t1", AttemptOrdinal: 0, MachineID: "m1", Start: start}}
	results := []usageattrib.Result{
		{Reason: usageattrib.ReasonAttributed, TodoID: "t1", Attempt: 0,
			Record: usageattrib.Record{Model: "model-a", Tokens: usageattrib.Tokens{In: 10, Out: 5, Requests: 40}}},
		{Reason: usageattrib.ReasonAttributed, TodoID: "t1", Attempt: 0,
			Record: usageattrib.Record{Model: "model-b", Tokens: usageattrib.Tokens{In: 2, Out: 1, Requests: 3}}},
	}
	got := d.attemptsFromBindings("t1", bindings, results)
	if len(got) != 1 {
		t.Fatalf("want 1 attempt, got %d", len(got))
	}
	a := got[0]
	if a.Requests != 43 {
		t.Fatalf("requests=%d want 43", a.Requests)
	}
	if a.Machine.ID != "m1" || a.Machine.Name != "build-box" {
		t.Fatalf("machine ref wrong: %+v", a.Machine)
	}
	if a.ReportedModel != "model-a" {
		t.Fatalf("reported_model=%q want model-a", a.ReportedModel)
	}
	if a.Served.Model != nil || a.Served.Evidence != "none" || a.Requested.Model != nil {
		t.Fatalf("served/requested must stay null/none: %+v %+v", a.Served, a.Requested)
	}
}
