package devices

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
)

// TestTaskOutcomesHandoffRoundMatching pins the round/interval hand-off
// accounting the supervisor review requires. Real sources:
//   - rework_escalated events carry todo/round and are emitted only after a
//     successful continuation (one event per executed quality hand-off);
//   - accepted ledger reviews carry no Round, so pairing is by task + ordered
//     ledger reviews inside the hand-off's exclusive interval, not nearest time;
//   - handoff_taken is message delivery and has no todo, so it never counts.
func TestTaskOutcomesHandoffRoundMatching(t *testing.T) {
	base := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	from := base.Add(-time.Hour)
	to := base.Add(6 * time.Hour)
	link := base.Add(-30 * time.Minute)

	// Real write order per hand-off: triggering rework verdict is persisted
	// first; the ladder continuation succeeds and only then the
	// rework_escalated event is emitted.
	//  h1 trigger rework round1 @10:05 -> escalation @10:10 round1; the
	//     hand-off's first re-verification is rework @10:20 (fails), a later
	//     accepted @10:40 does not flip the first-pass result;
	//  h2 trigger rework round3 @11:55 -> escalation @12:00 round3 (the
	//     intervening excluded/non-ladder round2 is absent here); first
	//     re-verification accepted @12:20 (passes);
	//  h3 trigger rework round4 @13:55 -> escalation @14:00 round4 with no
	//     review before the 16:00 window end -> unresolved.
	reviews := `[
		{"at":"2026-12-16T10:05:00Z","verdict":"rework","quality_defect":true,"round":1},
		{"at":"2026-12-16T10:20:00Z","verdict":"rework","quality_defect":true,"round":2},
		{"at":"2026-12-16T10:40:00Z","verdict":"accepted"},
		{"at":"2026-12-16T11:55:00Z","verdict":"rework","quality_defect":true,"round":3},
		{"at":"2026-12-16T12:20:00Z","verdict":"accepted"},
		{"at":"2026-12-16T13:55:00Z","verdict":"rework","quality_defect":true,"round":4}
	]`
	st := &fakeTaskStore{
		enabled: true,
		buckets: []db.UsageBucketRow{{MachineID: "m1", Ts: base, Step: 60, Model: "m", Agent: "claude", Dir: "~/work/h",
			Input: 100, Output: 10, Requests: 1}},
		shards: []db.UsageSessionShardRow{{MachineID: "m1", Ts: base, Model: "m", Agent: "claude", Dir: "~/work/h", SessionID: "s1",
			Input: 100, Output: 10, Requests: 1}},
		agents: []db.TodoAgentRow{{TodoID: "h1", MachineID: "m1", SessionID: "s1", LinkedAt: link}},
		todos:  []db.TodoRow{{ID: "h1", CreatedAt: link, DoneAt: ptrTime(base.Add(3 * time.Hour)), DoneBy: db.DoneByReview}},
		sup:    []db.TodoSupervisionRow{{TodoID: "h1", State: "accepted", Reviews: json.RawMessage(reviews)}},
		events: []db.WorkEvent{
			{At: base.Add(10 * time.Minute), Kind: "rework_escalated", Detail: map[string]any{"todo": "h1", "round": 1, "action": "next"}},
			{At: base.Add(120 * time.Minute), Kind: "rework_escalated", Detail: map[string]any{"todo": "h1", "round": 3, "action": "next"}},
			{At: base.Add(240 * time.Minute), Kind: "rework_escalated", Detail: map[string]any{"todo": "h1", "round": 4, "action": "next"}},
			// Real message-delivery event shape: no todo correlation.
			{At: base.Add(15 * time.Minute), Kind: "handoff_taken", Detail: map[string]any{"kind": "return", "handed_at": "2026-12-16T10:15:00Z"}},
		},
		firstDispatches: map[string]time.Time{"h1": link},
	}
	d := newTaskTestDevices(st)
	ans, err := d.buildTaskOutcomes(context.Background(), usageTaskQuery{Days: 7}, from, to, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	var tw *devicewire.UsageTask
	for i := range ans.Tasks {
		if string(ans.Tasks[i].TodoID) == "h1" {
			tw = &ans.Tasks[i]
		}
	}
	if tw == nil {
		for i := range ans.OpenTasks {
			if string(ans.OpenTasks[i].TodoID) == "h1" {
				tw = &ans.OpenTasks[i]
			}
		}
	}
	if tw == nil {
		t.Fatalf("h1 missing: %+v %+v", ans.Tasks, ans.OpenTasks)
	}
	o := tw.Outcome
	if o.Upgrades != 3 || o.Handoffs != 3 {
		t.Fatalf("three quality hand-offs expected, got %+v", o)
	}
	if o.UpgradeConcluded != 2 {
		t.Fatalf("concluded=%d want 2 (third unresolved)", o.UpgradeConcluded)
	}
	if o.UpgradeFirstPassed != 1 {
		t.Fatalf("first-pass hand-offs=%d want 1 (h1 first re-review failed; h2 passed)", o.UpgradeFirstPassed)
	}
	if o.UpgradeUnresolved != 1 {
		t.Fatalf("unresolved=%d want 1", o.UpgradeUnresolved)
	}
	// Window-level resolution rate is 1/2, not 2/3 and not task-level boolean.
	if ans.Rates.UpgradeResolutionRate.Denominator != 2 || ans.Rates.UpgradeResolutionRate.Numerator != 1 {
		t.Fatalf("resolution rate %+v want 1/2", ans.Rates.UpgradeResolutionRate)
	}
}

// TestTaskOutcomesHandoffAmbiguousPairingUnknown covers the conflict case: two
// escalations at the same instant (duplicate emit) bracket the same first
// review, so the pairing is not unique. Both hand-offs stay out of the
// resolution denominator rather than being resolved by nearest-time guesses.
func TestTaskOutcomesHandoffAmbiguousPairingUnknown(t *testing.T) {
	base := time.Date(2026, 12, 16, 11, 0, 0, 0, time.UTC)
	from := base.Add(-time.Hour)
	to := base.Add(3 * time.Hour)
	link := base.Add(-30 * time.Minute)
	reviews := `[{"at":"2026-12-16T11:30:00Z","verdict":"accepted"}]`
	st := &fakeTaskStore{
		enabled: true,
		buckets: []db.UsageBucketRow{{MachineID: "m1", Ts: base, Step: 60, Model: "m", Agent: "claude", Dir: "~/work/a", Input: 1, Output: 1, Requests: 1}},
		shards:  []db.UsageSessionShardRow{{MachineID: "m1", Ts: base, Model: "m", Agent: "claude", Dir: "~/work/a", SessionID: "s1", Input: 1, Output: 1, Requests: 1}},
		agents:  []db.TodoAgentRow{{TodoID: "amb", MachineID: "m1", SessionID: "s1", LinkedAt: link}},
		todos:   []db.TodoRow{{ID: "amb", CreatedAt: link, DoneAt: ptrTime(base.Add(time.Hour)), DoneBy: db.DoneByReview}},
		sup:     []db.TodoSupervisionRow{{TodoID: "amb", State: "accepted", Reviews: json.RawMessage(reviews)}},
		events: []db.WorkEvent{
			{At: base.Add(5 * time.Minute), Kind: "rework_escalated", Detail: map[string]any{"todo": "amb", "round": 2, "action": "next"}},
			{At: base.Add(5 * time.Minute), Kind: "rework_escalated", Detail: map[string]any{"todo": "amb", "round": 2, "action": "next"}},
		},
		firstDispatches: map[string]time.Time{"amb": link},
	}
	d := newTaskTestDevices(st)
	ans, err := d.buildTaskOutcomes(context.Background(), usageTaskQuery{Days: 7}, from, to, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	for _, tw := range append(ans.Tasks, ans.OpenTasks...) {
		if string(tw.TodoID) != "amb" {
			continue
		}
		o := tw.Outcome
		if o.Upgrades != 2 {
			t.Fatalf("total hand-offs=%d want 2", o.Upgrades)
		}
		if o.UpgradeConcluded != 0 || o.UpgradeFirstPassed != 0 {
			t.Fatalf("ambiguous pairing must be unknown: %+v", o)
		}
		if o.UpgradeUnresolved != 2 {
			t.Fatalf("both should count as unresolved/ambiguous: %+v", o)
		}
	}
}

// TestTaskOutcomesHandoffRoundAnchorAndBounds pins round-anchored pairing and
// the evidence-range rule (review supervisor round 5):
//   - an escalation must match the triggering rework review's persisted round;
//   - opposite verdicts at the same timestamp are ambiguous, not time-ordered;
//   - a re-verification outside the query window must not be borrowed.
func TestTaskOutcomesHandoffRoundAnchorAndBounds(t *testing.T) {
	// Window 10:00-11:00.
	from := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	to := time.Date(2026, 12, 16, 11, 0, 0, 0, time.UTC)
	link := time.Date(2026, 12, 16, 9, 30, 0, 0, time.UTC)
	minute := time.Date(2026, 12, 16, 10, 5, 0, 0, time.UTC)

	mkStore := func(reviews string, events []db.WorkEvent) *fakeTaskStore {
		return &fakeTaskStore{
			enabled: true,
			buckets: []db.UsageBucketRow{{MachineID: "m1", Ts: minute, Step: 60, Model: "m", Agent: "claude", Dir: "~/work/r",
				Input: 10, Output: 5, Requests: 1}},
			shards: []db.UsageSessionShardRow{{MachineID: "m1", Ts: minute, Model: "m", Agent: "claude", Dir: "~/work/r", SessionID: "s1",
				Input: 10, Output: 5, Requests: 1}},
			agents:          []db.TodoAgentRow{{TodoID: "r1", MachineID: "m1", SessionID: "s1", LinkedAt: link}},
			todos:           []db.TodoRow{{ID: "r1", CreatedAt: link}},
			sup:             []db.TodoSupervisionRow{{TodoID: "r1", State: "rework", Reviews: json.RawMessage(reviews)}},
			events:          events,
			firstDispatches: map[string]time.Time{"r1": link},
		}
	}
	run := func(st *fakeTaskStore) devicewire.UsageTaskOutcome {
		d := newTaskTestDevices(st)
		ans, err := d.buildTaskOutcomes(context.Background(), usageTaskQuery{Days: 7}, from, to, time.UTC)
		if err != nil {
			t.Fatal(err)
		}
		for _, tw := range append(ans.Tasks, ans.OpenTasks...) {
			if string(tw.TodoID) == "r1" {
				return tw.Outcome
			}
		}
		t.Fatal("r1 missing")
		return devicewire.UsageTaskOutcome{}
	}

	// A) Wrong/missing round trigger: escalation claims round 9 but the ledger
	//    only has round 1 rework. The trigger cannot be verified -> unknown.
	st := mkStore(
		`[{"at":"2026-12-16T10:01:00Z","verdict":"rework","quality_defect":true,"round":1}]`,
		[]db.WorkEvent{{At: time.Date(2026, 12, 16, 10, 10, 0, 0, time.UTC), Kind: "rework_escalated",
			Detail: map[string]any{"todo": "r1", "round": 9, "action": "next"}}})
	o := run(st)
	if o.Upgrades != 1 || o.UpgradeConcluded != 0 {
		t.Fatalf("wrong-round trigger must be unknown: %+v", o)
	}

	// B) Matching round anchor, but accepted + rework share one timestamp:
	//    the first re-verification is not uniquely ordered -> ambiguous.
	st = mkStore(
		`[{"at":"2026-12-16T10:01:00Z","verdict":"rework","quality_defect":true,"round":2},
		  {"at":"2026-12-16T10:20:00Z","verdict":"rework","quality_defect":true,"round":3},
		  {"at":"2026-12-16T10:20:00Z","verdict":"accepted"}]`,
		[]db.WorkEvent{{At: time.Date(2026, 12, 16, 10, 10, 0, 0, time.UTC), Kind: "rework_escalated",
			Detail: map[string]any{"todo": "r1", "round": 2, "action": "next"}}})
	o = run(st)
	if o.UpgradeConcluded != 0 || o.UpgradeUnresolved != 1 {
		t.Fatalf("same-timestamp opposite verdicts must be ambiguous/unresolved: %+v", o)
	}

	// C) Correct round anchor and a pass, but the only accepted review is
	//    after the window end (11:05). The window must not borrow it.
	st = mkStore(
		`[{"at":"2026-12-16T10:01:00Z","verdict":"rework","quality_defect":true,"round":2},
		  {"at":"2026-12-16T11:05:00Z","verdict":"accepted"}]`,
		[]db.WorkEvent{{At: time.Date(2026, 12, 16, 10, 10, 0, 0, time.UTC), Kind: "rework_escalated",
			Detail: map[string]any{"todo": "r1", "round": 2, "action": "next"}}})
	o = run(st)
	if o.UpgradeConcluded != 0 || o.UpgradeUnresolved != 1 {
		t.Fatalf("out-of-window re-verification must not be borrowed: %+v", o)
	}

	// D) Correct anchor + in-window first re-verification accepted -> pass.
	st = mkStore(
		`[{"at":"2026-12-16T10:01:00Z","verdict":"rework","quality_defect":true,"round":2},
		  {"at":"2026-12-16T10:20:00Z","verdict":"accepted"}]`,
		[]db.WorkEvent{{At: time.Date(2026, 12, 16, 10, 10, 0, 0, time.UTC), Kind: "rework_escalated",
			Detail: map[string]any{"todo": "r1", "round": 2, "action": "next"}}})
	o = run(st)
	if o.UpgradeConcluded != 1 || o.UpgradeFirstPassed != 1 {
		t.Fatalf("round-anchored in-window pass expected: %+v", o)
	}
}

// TestTaskOutcomesHandoffCrossWindowCycleReset covers the round-6 boundary:
// the cycle start must use the FULL ledger (including pre-window accepted
// reviews) and the todo.reopened_at provenance, not only window-filtered
// reviews/events.
func TestTaskOutcomesHandoffCrossWindowCycleReset(t *testing.T) {
	from := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	to := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	link := time.Date(2026, 12, 16, 8, 0, 0, 0, time.UTC)
	minute := time.Date(2026, 12, 16, 10, 5, 0, 0, time.UTC)

	mk := func(reviews string, todo db.TodoRow, events []db.WorkEvent) *fakeTaskStore {
		return &fakeTaskStore{
			enabled: true,
			buckets: []db.UsageBucketRow{{MachineID: "m1", Ts: minute, Step: 60, Model: "m", Agent: "claude", Dir: "~/work/c",
				Input: 10, Output: 5, Requests: 1}},
			shards: []db.UsageSessionShardRow{{MachineID: "m1", Ts: minute, Model: "m", Agent: "claude", Dir: "~/work/c", SessionID: "s1",
				Input: 10, Output: 5, Requests: 1}},
			agents:          []db.TodoAgentRow{{TodoID: "c1", MachineID: "m1", SessionID: "s1", LinkedAt: link}},
			todos:           []db.TodoRow{todo},
			sup:             []db.TodoSupervisionRow{{TodoID: "c1", State: "accepted", Reviews: json.RawMessage(reviews)}},
			events:          events,
			firstDispatches: map[string]time.Time{"c1": link},
		}
	}
	run := func(st *fakeTaskStore) devicewire.UsageTaskOutcome {
		d := newTaskTestDevices(st)
		ans, err := d.buildTaskOutcomes(context.Background(), usageTaskQuery{Days: 7}, from, to, time.UTC)
		if err != nil {
			t.Fatal(err)
		}
		for _, tw := range append(ans.Tasks, ans.OpenTasks...) {
			if string(tw.TodoID) == "c1" {
				return tw.Outcome
			}
		}
		t.Fatal("c1 missing")
		return devicewire.UsageTaskOutcome{}
	}

	esc := func(at time.Time, round int) db.WorkEvent {
		return db.WorkEvent{At: at, Kind: "rework_escalated", Detail: map[string]any{"todo": "c1", "round": round, "action": "next"}}
	}

	// A) Pre-window rework then pre-window ACCEPTED closes that cycle; the
	//    in-window escalation has no in-cycle triggering rework, so the later
	//    in-window accepted must NOT count as this hand-off's success.
	st := mk(
		`[{"at":"2026-12-16T09:00:00Z","verdict":"rework","quality_defect":true,"round":1},
		  {"at":"2026-12-16T09:30:00Z","verdict":"accepted"},
		  {"at":"2026-12-16T10:40:00Z","verdict":"accepted"}]`,
		db.TodoRow{ID: "c1", CreatedAt: link},
		[]db.WorkEvent{esc(time.Date(2026, 12, 16, 10, 10, 0, 0, time.UTC), 1)})
	o := run(st)
	if o.UpgradeConcluded != 0 || o.UpgradeFirstPassed != 0 {
		t.Fatalf("escalation after a pre-window accepted cycle must be unknown, got %+v", o)
	}

	// B) Pre-window rework, then a pre-window REOPEN recorded on todos; the
	//    old rework belongs to the closed cycle. Reopen event is outside the
	//    event read window, but TodoRow.ReopenedAt is durable.
	reopened := time.Date(2026, 12, 16, 9, 45, 0, 0, time.UTC)
	st = mk(
		`[{"at":"2026-12-16T09:00:00Z","verdict":"rework","quality_defect":true,"round":1}]`,
		db.TodoRow{ID: "c1", CreatedAt: link, ReopenedAt: &reopened},
		[]db.WorkEvent{esc(time.Date(2026, 12, 16, 10, 10, 0, 0, time.UTC), 1)})
	o = run(st)
	if o.UpgradeConcluded != 0 || o.UpgradeFirstPassed != 0 {
		t.Fatalf("reopen before escalation must invalidate the old trigger, got %+v", o)
	}

	// C) Normal provable cross-window pairing survives: pre-window rework
	//    with NO accepted/reopen reset, in-window escalation, in-window pass.
	st = mk(
		`[{"at":"2026-12-16T09:00:00Z","verdict":"rework","quality_defect":true,"round":1},
		  {"at":"2026-12-16T10:40:00Z","verdict":"accepted"}]`,
		db.TodoRow{ID: "c1", CreatedAt: link},
		[]db.WorkEvent{esc(time.Date(2026, 12, 16, 10, 10, 0, 0, time.UTC), 1)})
	o = run(st)
	if o.UpgradeConcluded != 1 || o.UpgradeFirstPassed != 1 {
		t.Fatalf("provable cross-window trigger+pass must conclude, got %+v", o)
	}
}

// TestTaskOutcomesHandoffTriggerSameTimestampConflictUnknown covers opposite
// verdicts sharing the trigger timestamp: the causal trigger is unordered, so
// the hand-off is ambiguous even when a later accepted review exists.
func TestTaskOutcomesHandoffTriggerSameTimestampConflictUnknown(t *testing.T) {
	from := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	to := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	link := time.Date(2026, 12, 16, 9, 30, 0, 0, time.UTC)
	minute := time.Date(2026, 12, 16, 10, 5, 0, 0, time.UTC)
	st := &fakeTaskStore{
		enabled: true,
		buckets: []db.UsageBucketRow{{MachineID: "m1", Ts: minute, Step: 60, Model: "m", Agent: "claude", Dir: "~/work/t",
			Input: 1, Output: 1, Requests: 1}},
		shards: []db.UsageSessionShardRow{{MachineID: "m1", Ts: minute, Model: "m", Agent: "claude", Dir: "~/work/t", SessionID: "s1",
			Input: 1, Output: 1, Requests: 1}},
		agents: []db.TodoAgentRow{{TodoID: "t1", MachineID: "m1", SessionID: "s1", LinkedAt: link}},
		todos:  []db.TodoRow{{ID: "t1", CreatedAt: link}},
		sup: []db.TodoSupervisionRow{{TodoID: "t1", State: "accepted", Reviews: json.RawMessage(
			`[{"at":"2026-12-16T10:10:00Z","verdict":"rework","quality_defect":true,"round":1},
			  {"at":"2026-12-16T10:10:00Z","verdict":"accepted"},
			  {"at":"2026-12-16T10:40:00Z","verdict":"accepted"}]`)}},
		events: []db.WorkEvent{{At: time.Date(2026, 12, 16, 10, 15, 0, 0, time.UTC), Kind: "rework_escalated",
			Detail: map[string]any{"todo": "t1", "round": 1, "action": "next"}}},
		firstDispatches: map[string]time.Time{"t1": link},
	}
	d := newTaskTestDevices(st)
	ans, err := d.buildTaskOutcomes(context.Background(), usageTaskQuery{Days: 7}, from, to, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	for _, tw := range append(ans.Tasks, ans.OpenTasks...) {
		if string(tw.TodoID) != "t1" {
			continue
		}
		o := tw.Outcome
		if o.UpgradeConcluded != 0 || o.UpgradeFirstPassed != 0 {
			t.Fatalf("same-timestamp trigger conflict must be unknown: %+v", o)
		}
	}
}

// TestTaskOutcomesEmptySupervisionRowKeepsCountsZeroButFirstPassNull asserts a
// present supervision row with an empty review list is a measured zero for
// counters while first_pass stays unknown (null), not false.
func TestTaskOutcomesEmptySupervisionRowKeepsCountsZeroButFirstPassNull(t *testing.T) {
	base := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	from := base.Add(-time.Hour)
	to := base.Add(2 * time.Hour)
	link := base.Add(-30 * time.Minute)
	st := &fakeTaskStore{
		enabled: true,
		buckets: []db.UsageBucketRow{{MachineID: "m1", Ts: base, Step: 60, Model: "m", Agent: "claude", Dir: "~/work/e",
			Input: 1, Output: 1, Requests: 1}},
		shards: []db.UsageSessionShardRow{{MachineID: "m1", Ts: base, Model: "m", Agent: "claude", Dir: "~/work/e", SessionID: "s1",
			Input: 1, Output: 1, Requests: 1}},
		agents: []db.TodoAgentRow{{TodoID: "e1", MachineID: "m1", SessionID: "s1", LinkedAt: link}},
		todos:  []db.TodoRow{{ID: "e1", CreatedAt: link}},
		// Row exists but Reviews is empty (zero verdicts).
		sup:             []db.TodoSupervisionRow{{TodoID: "e1", State: "active", Reviews: json.RawMessage(`[]`)}},
		firstDispatches: map[string]time.Time{"e1": link},
	}
	d := newTaskTestDevices(st)
	ans, err := d.buildTaskOutcomes(context.Background(), usageTaskQuery{Days: 7}, from, to, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	var o devicewire.UsageTaskOutcome
	for _, tw := range append(ans.Tasks, ans.OpenTasks...) {
		if string(tw.TodoID) == "e1" {
			o = tw.Outcome
		}
	}
	if o.FirstPass != nil {
		t.Fatalf("empty ledger must leave first_pass null, got %v", *o.FirstPass)
	}
	if o.QualityReworks == nil || *o.QualityReworks != 0 {
		t.Fatalf("quality_reworks must be measured 0, got %v", o.QualityReworks)
	}
	if o.AcceptanceCount == nil || *o.AcceptanceCount != 0 {
		t.Fatalf("acceptance_count must be measured 0, got %v", o.AcceptanceCount)
	}
	raw, _ := json.Marshal(ans)
	s := string(raw)
	if !strings.Contains(s, `"first_pass":null`) || !strings.Contains(s, `"quality_reworks":0`) || !strings.Contains(s, `"acceptance_count":0`) {
		t.Fatalf("empty ledger JSON shape wrong: %s", s)
	}
}

// TestTaskOutcomesCrossWindowFirstDispatch guards the boundary the review
// found: a first dispatch before the window must remain the duration start;
// loading routes with at>=from would wrongly use the in-window second dispatch
// and shorten duration when the window shrinks.
func TestTaskOutcomesCrossWindowFirstDispatch(t *testing.T) {
	firstDispatch := time.Date(2026, 12, 15, 20, 0, 0, 0, time.UTC)
	secondDispatch := time.Date(2026, 12, 16, 8, 0, 0, 0, time.UTC)
	delivered := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	from := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	minute := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)

	st := &fakeTaskStore{
		enabled: true,
		buckets: []db.UsageBucketRow{{MachineID: "m1", Ts: minute, Step: 60, Model: "m", Agent: "claude", Dir: "~/work/cw",
			Input: 10, Output: 5, Requests: 1}},
		shards: []db.UsageSessionShardRow{{MachineID: "m1", Ts: minute, Model: "m", Agent: "claude", Dir: "~/work/cw", SessionID: "s1",
			Input: 10, Output: 5, Requests: 1}},
		agents: []db.TodoAgentRow{{TodoID: "cw", MachineID: "m1", SessionID: "s1", LinkedAt: firstDispatch}},
		todos:  []db.TodoRow{{ID: "cw", CreatedAt: firstDispatch, DoneAt: &delivered, DoneBy: db.DoneByReview}},
		sup: []db.TodoSupervisionRow{{TodoID: "cw", State: "accepted",
			Reviews: json.RawMessage(`[{"at":"2026-12-16T10:00:00Z","verdict":"accepted"}]`)}},
		firstDispatches: map[string]time.Time{"cw": firstDispatch},
	}
	d := newTaskTestDevices(st)
	ans, err := d.buildTaskOutcomes(context.Background(), usageTaskQuery{Days: 7}, from, to, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	var tw *devicewire.UsageTask
	for i := range ans.Tasks {
		if string(ans.Tasks[i].TodoID) == "cw" {
			tw = &ans.Tasks[i]
		}
	}
	if tw == nil {
		t.Fatalf("cw missing: %+v", ans.OpenTasks)
	}
	// True duration first dispatch→delivery = 14h = 50400s, not
	// second-dispatch→delivery 2h = 7200s.
	if tw.DurationSeconds == nil || *tw.DurationSeconds != 50400 {
		t.Fatalf("cross-window duration=%v want 50400 (first dispatch, not %s)", tw.DurationSeconds, secondDispatch)
	}
	if tw.DispatchedAt != "2026-12-15T20:00:00Z" {
		t.Fatalf("dispatched_at=%q want first dispatch", tw.DispatchedAt)
	}
}
