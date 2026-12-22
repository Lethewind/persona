package db

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestJudgeSampleAllowlist(t *testing.T) {
	const private = "private-fixture"
	j := JudgeSample{Operation: private, Round: private, Effort: private, Latency: private, Result: private, Stage: private, State: private}
	b, err := json.Marshal(j.row(time.Now(), 1, 0))
	if err != nil || strings.Contains(string(b), private) {
		t.Fatalf("unsafe dimensions %s: %v", b, err)
	}
	var fields map[string]any
	if err = json.Unmarshal(b, &fields); err != nil || len(fields) != 10 {
		t.Fatalf("unexpected schema: %s", b)
	}
}

// The daily key deliberately merges all six operations. An outcome, even a
// failed one, must never create another call or change the token counters.
func TestJudgeHourlyConservesDailyUsage(t *testing.T) {
	d, ctx := open(t), t.Context()
	at := time.Date(2026, 1, 2, 0, 15, 0, 0, time.UTC)
	ops := []string{"done_auto", "done_manual", "link_auto", "link_manual", "dispatch_reuse", "acceptance"}
	var rows []ModelUsageDelta
	for i, op := range ops {
		row := ModelUsageDelta{At: at, Purpose: "inbox.judge", Route: "api", Provider: "provider-fixture", Model: "model-fixture", Calls: 1, InputTokens: 11, OutputTokens: 2, Judge: JudgeSample{Operation: op, Round: "first", Result: "ok", Effort: "low", Latency: "lt_1s"}}
		if i%2 == 0 {
			row.Failures = 1
			row.Judge.Result = "deadline"
		}
		rows = append(rows, row, row)
	}
	if err := d.AddModelUsage(ctx, rows); err != nil {
		t.Fatal(err)
	}
	call := ModelCall{Purpose: "inbox.judge", Route: "cli", Failed: true, Judge: JudgeSample{Operation: "done_auto", Round: "immediate", Result: "error_max_turns"}}
	if err := d.AddModelCallBatched(ctx, at.Add(time.Hour), call); err != nil {
		t.Fatal(err)
	}
	if err := d.AddModelCall(ctx, at.Add(-time.Hour), call); err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{"excluded", "retrying", "unjudged"} {
		if err := d.AddJudgeOutcome(ctx, at, JudgeSample{Operation: "done_auto", Stage: "call", State: state}); err != nil {
			t.Fatal(err)
		}
	}
	daily, err := d.ModelUsageByPurpose(ctx, at, 1)
	want := ModelUsage{Calls: 13, Failures: 7, InputTokens: 132, OutputTokens: 24}
	if err != nil || daily["inbox.judge"] != want {
		t.Fatalf("daily=%v err=%v", daily, err)
	}
	var n, hours int
	var calls, failures int64
	err = d.pool.QueryRow(ctx, `SELECT count(distinct operation),count(distinct bucket),sum(events),sum(failures)
 FROM inbox_judge_hourly WHERE state='counted' AND bucket >= $1`, utcDay(at)).Scan(&n, &hours, &calls, &failures)
	if err != nil || n != len(ops) || hours != 2 || calls != want.Calls || failures != want.Failures {
		t.Fatalf("operations=%d hours=%d calls=%d failures=%d: %v", n, hours, calls, failures, err)
	}
	if err := d.AddModelCall(ctx, at.AddDate(0, 0, 7), call); err != nil {
		t.Fatal(err)
	}
	var oldest time.Time
	if err := d.pool.QueryRow(ctx, `SELECT min(bucket) FROM inbox_judge_hourly`).Scan(&oldest); err != nil || !oldest.Equal(utcDay(at)) {
		t.Fatalf("oldest %v: %v", oldest, err)
	}
}
