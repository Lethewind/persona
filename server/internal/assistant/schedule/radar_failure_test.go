package schedule

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestUnresolvedFailures502ReplayAndRecovery(t *testing.T) {
	base := time.Date(2030, 1, 2, 4, 0, 0, 0, time.UTC)
	task := Task{ID: "routine_review", TodoID: "todo_review", Title: "Review the migration", Enabled: true,
		SessionID: "conv_leader", MachineID: "machine-a"}
	failed := ScheduleRun{ID: "run_failed", RefID: task.ID, TodoID: task.TodoID, Title: task.Title,
		At: base, Status: RunFailed, Error: "upstream returned 502 Bad Gateway"}
	failed2 := failed
	failed2.ID = "run_failed_2"
	failed2.At = base.Add(time.Hour)
	runs := []ScheduleRun{failed, failed2}

	got := UnresolvedFailures([]Task{task}, runs, base.Add(-time.Hour))
	if len(got) != 1 {
		t.Fatalf("failures=%+v", got)
	}
	f := got[0]
	if f.Title != task.Title || f.Owner != "conv_leader" || f.TodoID != "todo_review" ||
		f.Reason != "upstream_502" || f.Count != 2 || !f.At.Equal(failed2.At) {
		t.Fatalf("failure=%+v", f)
	}

	success := ScheduleRun{ID: "run_ok", RefID: task.ID, TodoID: task.TodoID, At: base.Add(2 * time.Hour),
		Status: RunOK, Phase: assistantwire.ScheduleSucceeded}
	if got := UnresolvedFailures([]Task{task}, append(runs, success), base.Add(-time.Hour)); len(got) != 0 {
		t.Fatalf("later success must clear: %+v", got)
	}
}

func TestUnresolvedFailuresExcludesRetryInProgressAndIntentionalDisable(t *testing.T) {
	base := time.Date(2030, 1, 2, 4, 0, 0, 0, time.UTC)
	task := Task{ID: "routine_review", Title: "Review", Enabled: true, SessionID: "conv_leader"}
	failed := ScheduleRun{ID: "run_failed", RefID: task.ID, At: base, Status: RunFailed, Error: "502"}
	running := ScheduleRun{ID: "run_retry", RefID: task.ID, At: base.Add(time.Minute), Status: RunFailed,
		Phase: assistantwire.ScheduleRunning}
	if got := UnresolvedFailures([]Task{task}, []ScheduleRun{failed, running}, base.Add(-time.Hour)); len(got) != 0 {
		t.Fatalf("active retry must suppress: %+v", got)
	}
	disabled := task
	disabled.Enabled = false
	disabled.DisabledAt = base.Add(time.Minute)
	if got := UnresolvedFailures([]Task{disabled}, []ScheduleRun{failed}, base.Add(-time.Hour)); len(got) != 0 {
		t.Fatalf("intentional disable must suppress: %+v", got)
	}
	manual := failed
	manual.Manual = true
	if got := UnresolvedFailures([]Task{task}, []ScheduleRun{manual}, base.Add(-time.Hour)); len(got) != 0 {
		t.Fatalf("manual run is owned by the supervisor: %+v", got)
	}
}

func TestUnresolvedFailuresSkipsSkippedOccurrencesAndDeletedTasks(t *testing.T) {
	base := time.Date(2030, 1, 2, 10, 0, 0, 0, time.UTC)
	task := Task{ID: "routine", Title: "Review", Enabled: true}
	skipped := ScheduleRun{ID: "run_skipped", RefID: task.ID, At: base, Status: RunSkipped}
	deleted := ScheduleRun{ID: "run_deleted", RefID: "deleted_routine", At: base, Status: RunFailed, Error: "502"}
	if got := UnresolvedFailures([]Task{task}, []ScheduleRun{skipped, deleted}, base.Add(-time.Hour)); len(got) != 0 {
		t.Fatalf("skipped/deleted runs stayed on the radar: %+v", got)
	}
}

func TestNextRunOwnedDoesNotHideUnresolvedFailure(t *testing.T) {
	base := time.Date(2030, 1, 2, 10, 0, 0, 0, time.UTC)
	task := Task{ID: "routine", TodoID: "todo_review", Enabled: true, Repeat: RepeatOnce, At: base.Add(time.Hour)}
	failed := ScheduleRun{ID: "run_failed", RefID: task.ID, TodoID: task.TodoID, At: base, Status: RunFailed, Error: "502"}
	if NextRunOwned(task, []ScheduleRun{failed}, base, time.UTC) {
		t.Fatal("an unresolved failed occurrence must not be hidden by the next scheduled run")
	}
	success := ScheduleRun{ID: "run_ok", RefID: task.ID, TodoID: task.TodoID, At: base.Add(time.Minute), Status: RunOK}
	if !NextRunOwned(task, []ScheduleRun{failed, success}, base, time.UTC) {
		t.Fatal("a later success restores scheduler ownership")
	}
}

func TestFailureReasonDoesNotCopyRawUpstreamText(t *testing.T) {
	if got := FailureReason("upstream returned 502 Bad Gateway for a private endpoint"); got != "upstream_502" {
		t.Fatal(got)
	}
	if got := FailureReason("launcher exploded with private detail"); got != "execution_failed" {
		t.Fatal(got)
	}
}

func TestLaterSuccessWithoutTodoClearsFailureForSameRoutine(t *testing.T) {
	base := time.Date(2030, 1, 2, 10, 0, 0, 0, time.UTC)
	task := Task{ID: "routine_unbound", Title: "Unbound follow-up", Enabled: true}
	failed := ScheduleRun{ID: "run_failed", RefID: task.ID, At: base, Status: RunFailed, Error: "503"}
	success := ScheduleRun{ID: "run_ok", RefID: task.ID, At: base.Add(time.Hour), Status: RunOK,
		Phase: assistantwire.ScheduleSucceeded}
	if got := UnresolvedFailures([]Task{task}, []ScheduleRun{failed, success}, base.Add(-time.Hour)); len(got) != 0 {
		t.Fatalf("later same-routine success must clear an unlinked failure: %+v", got)
	}
}

func TestFailureAggregationTracksLatestTodoBinding(t *testing.T) {
	base := time.Date(2030, 1, 2, 10, 0, 0, 0, time.UTC)
	task := Task{ID: "routine_rebound", Enabled: true}
	first := ScheduleRun{ID: "run_failed_a", RefID: task.ID, TodoID: "todo_a", At: base, Status: RunFailed}
	second := ScheduleRun{ID: "run_failed_b", RefID: task.ID, TodoID: "todo_b", At: base.Add(time.Hour), Status: RunFailed}
	got := UnresolvedFailures([]Task{task}, []ScheduleRun{first, second}, base.Add(-time.Hour))
	if len(got) != 1 || string(got[0].TodoID) != "todo_b" {
		t.Fatalf("latest binding was not retained: %+v", got)
	}
	second.TodoID = ""
	got = UnresolvedFailures([]Task{task}, []ScheduleRun{first, second}, base.Add(-time.Hour))
	if len(got) != 1 || got[0].TodoID != "" {
		t.Fatalf("unbound latest failure retained stale todo: %+v", got)
	}
}

func TestLaterSuccessSameTimestampUsesHistoryOrder(t *testing.T) {
	base := time.Date(2030, 1, 2, 10, 0, 0, 0, time.UTC)
	task := Task{ID: "routine_order", Enabled: true}
	failed := ScheduleRun{ID: "run_failed", RefID: task.ID, At: base, Status: RunFailed}
	ok := ScheduleRun{ID: "run_ok", RefID: task.ID, At: base, Status: RunOK, Phase: assistantwire.ScheduleSucceeded}
	if got := UnresolvedFailures([]Task{task}, []ScheduleRun{ok, failed}, base.Add(-time.Hour)); len(got) != 1 {
		t.Fatalf("earlier success cleared a later equal-time failure: %+v", got)
	}
	if got := UnresolvedFailures([]Task{task}, []ScheduleRun{failed, ok}, base.Add(-time.Hour)); len(got) != 0 {
		t.Fatalf("later equal-time success did not clear failure: %+v", got)
	}
}

func TestExplicitFailureAckIsAuditableAndOnlyClearsEarlierRuns(t *testing.T) {
	base := time.Date(2030, 1, 2, 10, 0, 0, 0, time.UTC)
	task := Task{ID: "routine_ack", Title: "Acked routine", Enabled: true,
		RadarFailureAck: &RadarAck{At: base.Add(time.Minute), By: "conv_supervisor", AlertAt: base}}
	failed := ScheduleRun{ID: "run_failed", RefID: task.ID, At: base, Status: RunFailed, Error: "502"}
	if got := UnresolvedFailures([]Task{task}, []ScheduleRun{failed}, base.Add(-time.Hour)); len(got) != 0 {
		t.Fatalf("acknowledged failure stayed on radar: %+v", got)
	}
	later := failed
	later.ID = "run_failed_later"
	later.At = base.Add(2 * time.Minute)
	got := UnresolvedFailures([]Task{task}, []ScheduleRun{failed, later}, base.Add(-time.Hour))
	if len(got) != 1 || !got[0].At.Equal(later.At) {
		t.Fatalf("a later occurrence must alert again: %+v", got)
	}
	if task.RadarFailureAck.By != "conv_supervisor" || task.RadarFailureAck.AlertAt.IsZero() {
		t.Fatalf("ack audit evidence missing: %+v", task.RadarFailureAck)
	}
}
