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

// TestTaskOutcomesSortsByNetNewConsumption pins the first-step default order:
// net-new (input + cache write + output, excluding cache read) desc, then the
// four-dimension total desc, then TodoID asc. Cache read must not move a task
// above a genuinely larger net-new task.
func TestTaskOutcomesSortsByNetNewConsumption(t *testing.T) {
	base := time.Date(2026, 12, 16, 4, 0, 0, 0, time.UTC)
	from, to := base.Add(-time.Hour), base.Add(2*time.Hour)
	link := base.Add(-20 * time.Minute)
	release := base.Add(time.Hour)

	mk := func(id, session string, minute time.Time, in, cw, cr, out int64) (db.UsageBucketRow, db.UsageSessionShardRow, db.TodoAgentRow, db.TodoRow) {
		b := db.UsageBucketRow{MachineID: "m1", Ts: minute, Step: 60, Model: "m", Agent: "claude", Dir: "~/w",
			Input: in, CacheWrite: cw, CacheRead: cr, Output: out, Requests: 1}
		s := db.UsageSessionShardRow{MachineID: "m1", Ts: minute, Model: "m", Agent: "claude", Dir: "~/w", SessionID: session,
			Input: in, CacheWrite: cw, CacheRead: cr, Output: out, Requests: 1}
		a := db.TodoAgentRow{TodoID: id, MachineID: "m1", SessionID: session, LinkedAt: link, ReleasedAt: &release}
		td := db.TodoRow{ID: id, Title: id, CreatedAt: link}
		return b, s, a, td
	}

	// a: high cache read but modest net-new; b: lower cache read but larger
	// net-new. Under the old four-dimension order a would win; under the new
	// net-new order b must come first. Rows use distinct minutes so each
	// minute bucket attributes to exactly one session.
	ba, sa, aa, ta := mk("ta", "sa", base, 10, 0, 1000, 10)                  // net 20, total 1020
	bb, sb, ab, tb := mk("tb", "sb", base.Add(time.Minute), 400, 0, 50, 100) // net 500, total 550
	// c ties b on net-new (500) but has the larger four-dimension total, so c
	// precedes b; d ties both net and total with b but sorts by TodoID.
	bc, sc, ac, tc := mk("tc", "sc", base.Add(2*time.Minute), 400, 0, 500, 100) // net 500, total 1000
	bd, sd, ad, td := mk("td", "sd", base.Add(3*time.Minute), 400, 0, 50, 100)  // net 500, total 550

	st := &fakeTaskStore{
		enabled: true,
		buckets: []db.UsageBucketRow{ba, bb, bc, bd},
		shards:  []db.UsageSessionShardRow{sa, sb, sc, sd},
		agents:  []db.TodoAgentRow{aa, ab, ac, ad},
		todos:   []db.TodoRow{ta, tb, tc, td},
	}
	d := newTaskTestDevices(st)
	out, err := d.buildTaskOutcomes(context.Background(), usageTaskQuery{Days: 7}, from, to, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	all := append(append([]devicewire.UsageTask{}, out.Tasks...), out.OpenTasks...)
	if len(all) != 4 {
		t.Fatalf("want 4 tasks, got %d", len(all))
	}
	got := []string{string(all[0].TodoID), string(all[1].TodoID), string(all[2].TodoID), string(all[3].TodoID)}
	want := []string{"tc", "tb", "td", "ta"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("order=%v want %v (net-new desc, total desc, id asc)", got, want)
	}
	// Reconciliation must still conserve after the sort change.
	if !out.Reconciliation.Reconciled || out.Reconciliation.ByTokenType == nil {
		t.Fatalf("reconciliation broken after sort: %+v", out.Reconciliation)
	}
}

// TestSafeEventSummaryTruncatesAndStripsControl proves the shared safety
// helper removes control characters and cuts on runes at 160.
func TestSafeEventSummaryTruncatesAndStripsControl(t *testing.T) {
	if got := safeEventSummary("  hello\nworld\tthere  "); got != "hello world there" {
		t.Fatalf("whitespace not normalized: %q", got)
	}
	if got := safeEventSummary("a\x00b"); got != "ab" {
		t.Fatalf("control char not removed: %q", got)
	}
	cjk := strings.Repeat("返", 200)
	got := safeEventSummary(cjk)
	if n := len([]rune(got)); n != maxEventSummaryRunes {
		t.Fatalf("rune truncation=%d want %d", n, maxEventSummaryRunes)
	}
	if safeEventSummary("   \n\t ") != "" {
		t.Fatal("blank input must collapse to empty")
	}
}

// TestEventsForTaskAddsSafeReviewAndUpgradeSummary pins the summary enrichment:
// review events inherit the ledger reason/note (reason preferred), escalation
// events inherit the triggering rework summary and expose model/round fields,
// and a ledger-less event with only the machine reason gets no summary.
func TestEventsForTaskAddsSafeReviewAndUpgradeSummary(t *testing.T) {
	base := time.Date(2026, 12, 16, 3, 0, 0, 0, time.UTC)
	reviews := json.RawMessage(`[
		{"at":"2026-12-16T03:00:00Z","verdict":"rework","round":2,"rework_kind":"repeated_error","reason":"  重复出现同一类错误，需要换更强模型  "},
		{"at":"2026-12-16T03:20:00Z","verdict":"accepted","round":0,"note":"最终结果符合验收标准，链路完整"}
	]`)
	b := taskFactsBundle{
		supervision: map[string]db.TodoSupervisionRow{
			"t1": {TodoID: "t1", State: "accepted", Reviews: reviews},
		},
		eventsByTodo: map[string][]db.WorkEvent{
			"t1": {
				{At: base.Add(0), Kind: "task_reviewed", Detail: map[string]any{"todo": "t1", "verdict": "rework", "round": 2, "rework_kind": "repeated_error"}},
				{At: base.Add(20 * time.Minute), Kind: "task_reviewed", Detail: map[string]any{"todo": "t1", "verdict": "accepted"}},
				{At: base.Add(5 * time.Minute), Kind: "rework_escalated", Detail: map[string]any{
					"todo": "t1", "round": 2, "from_model": "seed", "to_model": "sol", "reason": "rework_escalation",
				}},
			},
		},
	}
	events := eventsForTask("t1", b)
	byKind := map[string]map[string]any{}
	for _, ev := range events {
		byKind[ev.Kind] = ev.Detail
	}
	rw := byKind["quality_rework"]
	if rw == nil || rw["summary"] != "重复出现同一类错误，需要换更强模型" {
		t.Fatalf("rework summary missing/wrong: %+v", rw)
	}
	if rw["rework_kind"] != "repeated_error" {
		t.Fatalf("rework_kind not preserved: %+v", rw)
	}
	acc := byKind["acceptance"]
	if acc == nil || acc["summary"] != "最终结果符合验收标准，链路完整" {
		t.Fatalf("acceptance note summary missing/wrong: %+v", acc)
	}
	up := byKind["upgrade"]
	if up == nil {
		t.Fatal("upgrade event missing")
	}
	if up["summary"] != "重复出现同一类错误，需要换更强模型" {
		t.Fatalf("upgrade should inherit trigger rework summary: %+v", up)
	}
	if up["from_model"] != "seed" || up["to_model"] != "sol" || detailInt(up, "round") != 2 {
		t.Fatalf("upgrade model/round fields wrong: %+v", up)
	}
}

// TestEventsForTaskOmitsSummaryWithoutLedger proves no invented summary and no
// duplicate empty detail rows for events whose only text is the machine marker.
func TestEventsForTaskOmitsSummaryWithoutLedger(t *testing.T) {
	b := taskFactsBundle{
		eventsByTodo: map[string][]db.WorkEvent{
			"t9": {{At: time.Now().UTC(), Kind: "rework_escalated", Detail: map[string]any{
				"todo": "t9", "round": 1, "reason": "rework_escalation", "to_model": "sol",
			}}},
		},
	}
	events := eventsForTask("t9", b)
	if len(events) != 1 {
		t.Fatalf("want one event, got %d", len(events))
	}
	if _, ok := events[0].Detail["summary"]; ok {
		t.Fatalf("machine reason must not become summary: %+v", events[0].Detail)
	}
}

// TestBuildDispatchAdvicePairsShadowWithActual pins the real pairing logic:
// same-instant shadow/active rows produce matched=true/false from model
// equality; an unmatched shadow still surfaces with actual model and no
// Matched claim; active-only history yields no advice.
func TestBuildDispatchAdvicePairsShadowWithActual(t *testing.T) {
	at := time.Date(2026, 12, 16, 5, 0, 0, 0, time.UTC)
	rows := []db.ModelRoutingRow{
		// newest first order as the DB returns
		{ID: 3, At: at.Add(2 * time.Minute), TodoID: "t1", Active: false, Tier: "dev", Model: "shadow-model", Reason: "candidate scoring"},
		{ID: 2, At: at.Add(2 * time.Minute), TodoID: "t1", Active: true, Tier: "dev", Model: "actual-model", Reason: "kept"},
		{ID: 1, At: at, TodoID: "t1", Active: false, Tier: "core", Model: "same-model", Reason: "score"},
	}
	adv := buildDispatchAdvice(rows)
	if len(adv) != 2 {
		t.Fatalf("want 2 shadow advices, got %d: %+v", len(adv), adv)
	}
	// Newest shadow first: same-instant pair id3/id2 -> matched=false.
	if adv[0].SuggestedModel != "shadow-model" || adv[0].ActualModel != "actual-model" {
		t.Fatalf("pair fields wrong: %+v", adv[0])
	}
	if adv[0].Matched == nil || *adv[0].Matched {
		t.Fatalf("want matched=false, got %+v", adv[0].Matched)
	}
	if adv[0].Mode != "shadow" || adv[0].Tier != "dev" || adv[0].Reason != "candidate scoring" {
		t.Fatalf("mode/tier/reason wrong: %+v", adv[0])
	}
	// Second shadow has no same-instant active row; nearest same-todo fallback
	// pairs it to id2 but the exact flag is false so Matched stays nil.
	if adv[1].SuggestedModel != "same-model" || adv[1].ActualModel != "actual-model" {
		t.Fatalf("nearest pair wrong: %+v", adv[1])
	}
	if adv[1].Matched != nil {
		t.Fatalf("nearby-only match must not assert Matched: %+v", adv[1].Matched)
	}

	if got := buildDispatchAdvice([]db.ModelRoutingRow{{Active: true, Model: "only"}}); got != nil {
		t.Fatalf("active-only history must yield no advice, got %+v", got)
	}
}

// TestBuildDispatchAdviceIgnoresFarActivePairing pins the proximity bound: a
// shadow row whose nearest active row is far outside the pairing window must
// stay a suggestion without ActualModel/Matched rather than borrowing a
// different dispatch's model.
func TestBuildDispatchAdviceIgnoresFarActivePairing(t *testing.T) {
	at := time.Date(2026, 12, 16, 5, 0, 0, 0, time.UTC)
	rows := []db.ModelRoutingRow{
		{ID: 2, At: at.Add(2 * time.Hour), TodoID: "t1", Active: true, Tier: "dev", Model: "later-actual"},
		{ID: 1, At: at, TodoID: "t1", Active: false, Tier: "dev", Model: "shadow-model"},
	}
	adv := buildDispatchAdvice(rows)
	if len(adv) != 1 {
		t.Fatalf("want one advice, got %d", len(adv))
	}
	if adv[0].ActualModel != "" || adv[0].Matched != nil {
		t.Fatalf("far active row must not pair: %+v", adv[0])
	}
}

// TestBuildTaskDetailAdviceEndToEnd proves the detail route loads routing rows
// per single todo and emits advice, and that a store failure degrades to an
// empty advice slice instead of failing the detail answer.
func TestBuildTaskDetailAdviceEndToEnd(t *testing.T) {
	base := time.Date(2026, 12, 16, 4, 0, 0, 0, time.UTC)
	from, to := base.Add(-time.Hour), base.Add(2*time.Hour)
	link := base.Add(-20 * time.Minute)
	st := &fakeTaskStore{
		enabled: true,
		todos:   []db.TodoRow{{ID: "t1", Title: "advice task", CreatedAt: link}},
		routings: []db.ModelRoutingRow{
			{ID: 2, At: base.Add(time.Minute), TodoID: "t1", Active: true, Tier: "dev", Model: "actual"},
			{ID: 1, At: base.Add(time.Minute), TodoID: "t1", Active: false, Tier: "dev", Model: "suggested", Reason: "  建议换更强模型  "},
		},
	}
	d := newTaskTestDevices(st)
	detail, err := d.buildTaskDetail(context.Background(), "t1", usageTaskQuery{Days: 7}, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if st.routingCalls != 1 {
		t.Fatalf("detail must issue exactly one routing read, got %d", st.routingCalls)
	}
	if len(detail.Advice) != 1 || detail.Advice[0].SuggestedModel != "suggested" {
		t.Fatalf("advice missing/wrong: %+v", detail.Advice)
	}
	if detail.Advice[0].Reason != "建议换更强模型" || detail.Advice[0].Matched == nil || *detail.Advice[0].Matched {
		t.Fatalf("advice reason/matched wrong: %+v", detail.Advice[0])
	}

	// Read failure: detail still returns and advice is omitted.
	st.routingErr = context.DeadlineExceeded
	detail2, err := d.buildTaskDetail(context.Background(), "t1", usageTaskQuery{Days: 7}, from, to)
	if err != nil {
		t.Fatalf("routing read failure must not fail detail: %v", err)
	}
	if len(detail2.Advice) != 0 {
		t.Fatalf("failed routing read must degrade to empty advice: %+v", detail2.Advice)
	}
}

// TestBuildTaskDetailAdviceEmptyWithoutRecords pins the no-record omission
// contract: a task with no routing rows serializes advice as omitted (nil).
func TestBuildTaskDetailAdviceEmptyWithoutRecords(t *testing.T) {
	base := time.Date(2026, 12, 16, 4, 0, 0, 0, time.UTC)
	st := &fakeTaskStore{enabled: true, todos: []db.TodoRow{{ID: "t0", CreatedAt: base}}}
	d := newTaskTestDevices(st)
	detail, err := d.buildTaskDetail(context.Background(), "t0", usageTaskQuery{Days: 7}, base.Add(-time.Hour), base.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if detail.Advice != nil {
		t.Fatalf("no routing records must omit advice, got %+v", detail.Advice)
	}
}
