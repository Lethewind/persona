package devices

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
)

// TestTaskOutcomesWindowDeliveryPartitionCounterexamples pins the window
// grouping rule (plan §5 / usage-contract §3): tasks are grouped by their
// durable FIRST delivery time inside [from,to); window consumption is counted
// regardless. Four named counterexamples must stay individually reconcilable:
//
//	A manual close with consumption but no delivery provenance -> open, no time.
//	B delivered then quality-reworked and reopened (done_at cleared) -> delivered
//	  by the accepted review; enters outcome denominators as a first-pass + rework.
//	C delivered OUTSIDE the window but consumed inside -> open partition, its
//	  in-window tokens still close in reconciliation/cost request counts.
//	D a non-delivery verdict (rework only, never accepted) -> open, excluded from
//	  acceptance denominators.
func TestTaskOutcomesWindowDeliveryPartitionCounterexamples(t *testing.T) {
	base := time.Date(2026, 12, 16, 8, 0, 0, 0, time.UTC)
	from := base
	to := base.Add(2 * time.Hour)
	link := base.Add(-30 * time.Minute)

	type spec struct {
		id, session string
		minute      time.Time
		in          int64
		req         int
		todo        db.TodoRow
		sup         *db.TodoSupervisionRow
	}
	accepted := func(at time.Time) json.RawMessage {
		return json.RawMessage(`[{"at":"` + at.Format(time.RFC3339) + `","verdict":"accepted"}]`)
	}
	rework := func(at time.Time) json.RawMessage {
		return json.RawMessage(`[{"at":"` + at.Format(time.RFC3339) + `","verdict":"rework","quality_defect":true}]`)
	}
	specs := []spec{
		{
			id: "a_manual_close", session: "sa", minute: base.Add(5 * time.Minute), in: 100, req: 1,
			// Owner manual close: DoneBy="" is not delivery evidence.
			todo: db.TodoRow{ID: "a_manual_close", Title: "manual", CreatedAt: link, DoneAt: ptrTime(base.Add(10 * time.Minute))},
		},
		{
			id: "b_delivered_reworked", session: "sb", minute: base.Add(15 * time.Minute), in: 200, req: 2,
			// Accepted in window, then a quality rework; reopen cleared done_at.
			todo: db.TodoRow{ID: "b_delivered_reworked", Title: "reworked", CreatedAt: link},
			sup: &db.TodoSupervisionRow{TodoID: "b_delivered_reworked", State: "rework",
				Reviews: json.RawMessage(`[{"at":"` + base.Add(20*time.Minute).Format(time.RFC3339) + `","verdict":"accepted"},{"at":"` + base.Add(40*time.Minute).Format(time.RFC3339) + `","verdict":"rework","quality_defect":true}]`)},
		},
		{
			id: "c_delivered_outside", session: "sc", minute: base.Add(25 * time.Minute), in: 300, req: 3,
			// Delivery/acceptance happens after the window; window consumption stays.
			todo: db.TodoRow{ID: "c_delivered_outside", Title: "outside delivery", CreatedAt: link,
				DoneAt: ptrTime(base.Add(3 * time.Hour)), DoneBy: db.DoneByReview},
			sup: &db.TodoSupervisionRow{TodoID: "c_delivered_outside", State: "accepted",
				Reviews: accepted(base.Add(3 * time.Hour))},
		},
		{
			id: "d_rework_verdict_only", session: "sd", minute: base.Add(30 * time.Minute), in: 400, req: 4,
			// A rework verdict is a return, never a delivery.
			todo: db.TodoRow{ID: "d_rework_verdict_only", Title: "rework only", CreatedAt: link},
			sup: &db.TodoSupervisionRow{TodoID: "d_rework_verdict_only", State: "rework",
				Reviews: rework(base.Add(35 * time.Minute))},
		},
	}

	st := &fakeTaskStore{enabled: true}
	for _, s := range specs {
		b := db.UsageBucketRow{MachineID: "m1", Ts: s.minute, Step: 60, Model: "m", Agent: "claude", Dir: "~/work/" + s.id,
			Input: s.in, Output: 10, Requests: s.req}
		sh := db.UsageSessionShardRow{MachineID: "m1", Ts: s.minute, Model: "m", Agent: "claude", Dir: "~/work/" + s.id,
			SessionID: s.session, Input: s.in, Output: 10, Requests: s.req}
		st.buckets = append(st.buckets, b)
		st.shards = append(st.shards, sh)
		release := s.minute.Add(time.Hour)
		st.agents = append(st.agents, db.TodoAgentRow{TodoID: s.id, MachineID: "m1", SessionID: s.session, LinkedAt: link, ReleasedAt: &release})
		st.todos = append(st.todos, s.todo)
		if s.sup != nil {
			st.sup = append(st.sup, *s.sup)
		}
	}
	// Proven first dispatch for B and C at the link time; A/D have no routing
	// evidence, so their duration must stay null even though done_at exists.
	st.firstDispatches = map[string]time.Time{
		"b_delivered_reworked": link,
		"c_delivered_outside":  link,
	}
	d := newTaskTestDevices(st)
	ans, err := d.buildTaskOutcomes(context.Background(), usageTaskQuery{Days: 7}, from, to, time.UTC)
	if err != nil {
		t.Fatal(err)
	}

	partition := map[string]string{}
	rows := map[string]devicewire.UsageTask{}
	for _, tw := range ans.Tasks {
		partition[string(tw.TodoID)] = "delivered"
		rows[string(tw.TodoID)] = tw
	}
	for _, tw := range ans.OpenTasks {
		partition[string(tw.TodoID)] = "open"
		rows[string(tw.TodoID)] = tw
	}
	wantPartition := map[string]string{
		"a_manual_close":        "open",
		"b_delivered_reworked":  "delivered",
		"c_delivered_outside":   "open",
		"d_rework_verdict_only": "open",
	}
	for id, want := range wantPartition {
		if got := partition[id]; got != want {
			t.Fatalf("%s partition=%q want %q (tasks=%d open=%d)", id, got, want, len(ans.Tasks), len(ans.OpenTasks))
		}
	}

	// Time evidence per counterexample.
	if rows["a_manual_close"].FirstDeliveredAt != nil {
		t.Fatal("manual close must not be a delivery time")
	}
	if rows["b_delivered_reworked"].FirstDeliveredAt == nil || *rows["b_delivered_reworked"].FirstDeliveredAt != "2026-12-16T08:20:00Z" {
		t.Fatalf("b delivery=%v want 08:20Z", rows["b_delivered_reworked"].FirstDeliveredAt)
	}
	if rows["c_delivered_outside"].FirstDeliveredAt == nil || *rows["c_delivered_outside"].FirstDeliveredAt != "2026-12-16T11:00:00Z" {
		t.Fatalf("c keeps the real outside-window delivery time: %v", rows["c_delivered_outside"].FirstDeliveredAt)
	}
	if rows["d_rework_verdict_only"].FirstDeliveredAt != nil {
		t.Fatal("a rework-only verdict must not be a delivery time")
	}

	// Outcome denominators: only B is window-delivered and has a first
	// acceptance conclusion (first pass true; one quality rework).
	if ans.Rates.FirstPassRate.Denominator != 1 || ans.Rates.FirstPassRate.Numerator != 1 {
		t.Fatalf("first pass %+v want 1/1", ans.Rates.FirstPassRate)
	}
	if ans.Rates.ReworkRate.Denominator != 1 || ans.Rates.ReworkRate.Numerator != 1 {
		t.Fatalf("rework %+v want 1/1", ans.Rates.ReworkRate)
	}
	if ans.Rates.DurationSampleCount != 1 {
		t.Fatalf("duration sample=%d want 1 (only B)", ans.Rates.DurationSampleCount)
	}

	// Reconciliation and cost-request accounting cover ALL window consumption,
	// including the open/outside-delivery tasks: input 100+200+300+400=1000,
	// requests 1+2+3+4=10, zero diff.
	for _, p := range ans.Reconciliation.ByTokenType {
		if p.Diff != 0 || p.SourceTotal != p.Attributed+p.Unattributed {
			t.Fatalf("partition %s not closed: %+v", p.TokenType, p)
		}
	}
	var inP devicewire.UsageTokenPartition
	for _, p := range ans.Reconciliation.ByTokenType {
		if p.TokenType == "in" {
			inP = p
		}
	}
	if inP.SourceTotal != 1000 || inP.Attributed != 1000 {
		t.Fatalf("input %+v want source=attr=1000", inP)
	}
	var totalReq int
	var costMissing int
	for id, tw := range rows {
		totalReq += tw.Requests
		costMissing += tw.MissingFields.Cost
		if tw.EstimatedCost != nil {
			t.Fatalf("%s must stay cost-null", id)
		}
	}
	if totalReq != 10 {
		t.Fatalf("sum task requests=%d want 10", totalReq)
	}
	if costMissing != 10 {
		t.Fatalf("missing cost request count=%d want 10 (every request lacks price evidence)", costMissing)
	}
	if ans.Totals.AttributedTokens.Requests != 10 {
		t.Fatalf("totals requests=%d want 10", ans.Totals.AttributedTokens.Requests)
	}
}
