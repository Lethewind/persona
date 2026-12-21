package devices

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
)

// TestTaskOutcomesAcceptanceMatrix pins the supervisor's acceptance matrix in
// one synthetic, privacy-free fixture: parent/child family counting without
// double counting, cross-model rows, AGY missing-evidence gap, durable
// rework/retry/upgrade/handoff counters, and exact reconciliation. Magpie
// mirror dedup is pinned in usageattrib.TestDeduplicateMirrorAndHighestObservation.
func TestTaskOutcomesAcceptanceMatrix(t *testing.T) {
	base := time.Date(2026, 12, 16, 2, 0, 0, 0, time.UTC)
	from := base.Add(-time.Hour)
	to := base.Add(3 * time.Hour)
	link := base.Add(-30 * time.Minute)
	release := base.Add(90 * time.Minute)

	shard := func(minute time.Time, machine, session, agent, model, dir string, in, cr int64, req int) (db.UsageBucketRow, db.UsageSessionShardRow) {
		b := db.UsageBucketRow{MachineID: machine, Ts: minute, Step: 60, Model: model, Agent: agent, Dir: dir,
			Input: in, CacheRead: cr, Output: 10, Requests: req}
		s := db.UsageSessionShardRow{MachineID: machine, Ts: minute, Model: model, Agent: agent, Dir: dir, SessionID: session,
			Input: in, CacheRead: cr, Output: 10, Requests: req}
		return b, s
	}

	// Parent p1 and child c1 each own a distinct session; the child is a piece
	// of the parent. Both are deterministically attributed via whole-minute
	// shards, and family tokens must sum direct tokens without duplicating.
	pb, ps := shard(base, "m1", "sp", "claude", "model-parent", "~/work/p", 100, 0, 1)
	cb, cs := shard(base.Add(time.Minute), "m1", "sc", "claude", "model-child", "~/work/c", 50, 0, 1)
	// Cross-model task t2: two minutes, two reported models, same session.
	t2aB, t2aS := shard(base.Add(2*time.Minute), "m1", "st2", "codex", "model-a", "~/work/t2", 200, 10, 2)
	t2bB, t2bS := shard(base.Add(3*time.Minute), "m1", "st2", "codex", "model-b", "~/work/t2", 300, 20, 3)
	// AGY task t3: attributed session shard but native AGY has no served receipt.
	agyB, agyS := shard(base.Add(4*time.Minute), "m1", "sagy", "agy", "agy-reported", "~/work/agy", 40, 0, 1)
	// Missing-evidence remainder: a conserved shard with empty session identity
	// on a machine/time with exactly one active binding. Machine-time uniqueness
	// is never enough to attribute (no request/session identity), so it lands
	// in missing_evidence rather than on the task.
	unB := db.UsageBucketRow{MachineID: "m2", Ts: base.Add(5 * time.Minute), Step: 60, Model: "mystery", Agent: "claude", Dir: "~/work/x",
		Input: 70, Output: 5, Requests: 1}
	unS := db.UsageSessionShardRow{MachineID: "m2", Ts: base.Add(5 * time.Minute), Model: "mystery", Agent: "claude", Dir: "~/work/x",
		Input: 70, Output: 5, Requests: 1}

	st := &fakeTaskStore{
		enabled: true,
		buckets: []db.UsageBucketRow{pb, cb, t2aB, t2bB, agyB, unB},
		shards:  []db.UsageSessionShardRow{ps, cs, t2aS, t2bS, agyS, unS},
		agents: []db.TodoAgentRow{
			{TodoID: "p1", MachineID: "m1", SessionID: "sp", LinkedAt: link, ReleasedAt: &release},
			{TodoID: "c1", MachineID: "m1", SessionID: "sc", LinkedAt: link, ReleasedAt: &release},
			{TodoID: "t2", MachineID: "m1", SessionID: "st2", LinkedAt: link, ReleasedAt: &release},
			{TodoID: "t3", MachineID: "m1", SessionID: "sagy", LinkedAt: link, ReleasedAt: &release},
			// One binding on m2: the session-less shard has exactly one
			// machine-time candidate but still no request/session identity.
			{TodoID: "t4", MachineID: "m2", SessionID: "s2", LinkedAt: link, ReleasedAt: &release},
		},
		todos: []db.TodoRow{
			// p1/c1/t3 are owner manual closes (DoneBy=""): lifecycle done but
			// no delivery evidence -> open partition in this window.
			{ID: "p1", Title: "parent", CreatedAt: link, DoneAt: &release},
			{ID: "c1", Title: "child", PartOf: "p1", CreatedAt: link, DoneAt: &release},
			{ID: "t2", Title: "cross model", CreatedAt: link, DoneAt: &release, DoneBy: db.DoneByReview},
			{ID: "t3", Title: "agy", CreatedAt: link, DoneAt: &release},
		},
		sup: []db.TodoSupervisionRow{{
			TodoID: "t2", State: "accepted",
			// Rework verdict 03:00 triggers the hand-off; accepted 03:20 is the
			// first review inside the hand-off interval (escalation 03:05).
			Reviews: json.RawMessage(`[{"at":"2026-12-16T03:00:00Z","verdict":"rework","quality_defect":true,"round":2},{"at":"2026-12-16T03:20:00Z","verdict":"accepted"}]`),
		}},
		events: []db.WorkEvent{
			{At: base.Add(20 * time.Minute), Kind: "todo_reopened", Detail: map[string]any{"todo": "t2", "done_by": "review"}},
			{At: base.Add(65 * time.Minute), Kind: "rework_escalated", Detail: map[string]any{"todo": "t2", "round": 2, "action": "next", "to_model": "sol"}},
			// Real handoff_taken shape: no todo correlation (message delivery
			// latency), so it must never count as a quality hand-off for t2.
			{At: base.Add(70 * time.Minute), Kind: "handoff_taken", Detail: map[string]any{"kind": "return", "handed_at": "2026-12-16T03:10:00Z"}},
			{At: base.Add(80 * time.Minute), Kind: "task_reviewed", Detail: map[string]any{"todo": "t2", "verdict": "accepted"}},
		},
		// Authoritative dispatch evidence: t2's first active routing is the
		// link time 01:30, so dispatch→accepted(03:20) stays 6600s.
		firstDispatches: map[string]time.Time{"t2": link},
	}
	d := newTaskTestDevices(st)
	ans, err := d.buildTaskOutcomes(context.Background(), usageTaskQuery{Days: 7}, from, to, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]devicewire.UsageTask{}
	for _, tw := range ans.Tasks {
		byID[string(tw.TodoID)] = tw
	}
	for _, tw := range ans.OpenTasks {
		byID[string(tw.TodoID)] = tw
	}
	openID := map[string]bool{}
	for _, tw := range ans.OpenTasks {
		openID[string(tw.TodoID)] = true
	}
	deliveredID := map[string]bool{}
	for _, tw := range ans.Tasks {
		deliveredID[string(tw.TodoID)] = true
	}

	// Reconciliation closes for every token kind with zero diff.
	if !ans.Reconciliation.Reconciled {
		t.Fatalf("reconciliation not closed: %+v", ans.Reconciliation.ByTokenType)
	}
	for _, p := range ans.Reconciliation.ByTokenType {
		if p.Diff != 0 || p.SourceTotal != p.Attributed+p.Unattributed {
			t.Fatalf("token type %s not closed: %+v", p.TokenType, p)
		}
	}
	// The empty-session remainder lands in missing_evidence exactly once.
	var foundMissing bool
	for _, r := range ans.Reconciliation.UnattributedReasons {
		if r.Reason == "missing_evidence" && r.Requests == 1 && r.Tokens.Input == 70 {
			foundMissing = true
		}
	}
	if !foundMissing {
		t.Fatalf("expected one missing_evidence remainder (70 in), got %+v", ans.Reconciliation.UnattributedReasons)
	}

	parent, ok := byID["p1"]
	if !ok {
		t.Fatalf("parent p1 missing: tasks=%+v open=%+v", ans.Tasks, ans.OpenTasks)
	}
	child, ok := byID["c1"]
	if !ok {
		t.Fatalf("child c1 missing")
	}
	// Owner manual closes with consumption in the window are the open
	// partition under the contract's first-delivery grouping.
	if !openID["p1"] || !openID["c1"] || !openID["t3"] {
		t.Fatalf("manual-close/non-delivered tasks must be open: %+v", openID)
	}
	if !deliveredID["t2"] {
		t.Fatalf("review-delivered t2 must be in delivered partition")
	}
	// Direct tokens are never duplicated into family: parent 100, child 50,
	// parent family = 150 while child family = 50.
	if parent.Tokens.Input != 100 || child.Tokens.Input != 50 {
		t.Fatalf("direct tokens wrong: parent=%d child=%d", parent.Tokens.Input, child.Tokens.Input)
	}
	if parent.FamilyTokens.Input != 150 {
		t.Fatalf("parent family in=%d want 150 (no double count)", parent.FamilyTokens.Input)
	}
	if child.FamilyTokens.Input != 50 {
		t.Fatalf("child family in=%d want 50", child.FamilyTokens.Input)
	}
	if len(parent.ChildTodoIDs) != 1 || string(parent.ChildTodoIDs[0]) != "c1" {
		t.Fatalf("parent child ids=%+v", parent.ChildTodoIDs)
	}
	if child.ParentTodoID == nil || *child.ParentTodoID != "p1" {
		t.Fatalf("child parent=%v want p1", child.ParentTodoID)
	}

	// Cross-model: two model rows with distinct reported names, both served
	// null; outcome counters from ledger + events.
	t2 := byID["t2"]
	if len(t2.Models) != 2 {
		t.Fatalf("t2 model rows=%d want 2: %+v", len(t2.Models), t2.Models)
	}
	names := map[string]bool{}
	for _, m := range t2.Models {
		if m.ServedModel != nil || m.ServedEffort != nil || m.Evidence != "none" {
			t.Fatalf("cross-model row must have null served: %+v", m)
		}
		names[m.ReportedModel] = true
	}
	if !names["model-a"] || !names["model-b"] {
		t.Fatalf("cross-model reported names=%v", names)
	}
	o := t2.Outcome
	if o.QualityReworks == nil || *o.QualityReworks != 1 || o.FirstPass == nil || *o.FirstPass || o.AcceptanceCount == nil || *o.AcceptanceCount != 1 {
		t.Fatalf("t2 acceptance/rework wrong: %+v", o)
	}
	// Lifecycle reopen is not a proven same-route retry; the real
	// handoff_taken carries no todo and is not a quality hand-off. Exactly one
	// rework_escalated hand-off is matched to its first accepted re-review.
	if o.Retries != nil {
		t.Fatalf("unproven retry must be null, got %+v", o.Retries)
	}
	if o.Upgrades != 1 || o.Handoffs != 1 {
		t.Fatalf("quality hand-off counters wrong: upgrades=%d handoffs=%d", o.Upgrades, o.Handoffs)
	}
	if o.UpgradeConcluded != 1 || o.UpgradeFirstPassed != 1 || o.UpgradeUnresolved != 0 {
		t.Fatalf("per-hand-off resolution wrong: %+v", o)
	}

	// AGY: attributed tokens present, served fields null, coverage exposes the
	// native AGY known gap and 100% served_model missing rate over this fixture.
	agy := byID["t3"]
	if agy.Tokens.Input != 40 || len(agy.Models) != 1 || agy.Models[0].ServedModel != nil {
		t.Fatalf("agy task wrong: %+v", agy)
	}
	cov, err := d.buildCoverageGaps(context.Background(), usageTaskQuery{Days: 7}, from, to, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	var agyGap bool
	for _, g := range cov.Gaps {
		if g.Source == "native_agy" && g.Status == "known_missing" {
			agyGap = true
		}
	}
	if !agyGap {
		t.Fatalf("native AGY gap missing: %+v", cov.Gaps)
	}
	for _, r := range cov.FieldMissingRates {
		if r.Field == "served_model" && (r.Rate == nil || *r.Rate != 1) {
			t.Fatalf("served_model missing rate=%+v want 1", r)
		}
	}

	// DoneAt with DoneBy="" is an owner manual close, not a delivery:
	// p1/c1/t3 keep first_delivered_at and duration null despite DoneAt.
	for _, id := range []string{"p1", "c1", "t3"} {
		tw := byID[id]
		if tw.FirstDeliveredAt != nil || tw.DurationSeconds != nil {
			t.Fatalf("%s must not infer delivery/duration from manual done_at: %+v", id, tw)
		}
	}
	// t2: created 01:30 (link), rework verdict 03:00 (a return, not delivery),
	// accepted 03:20. First delivery and acceptance are the accepted review;
	// duration is dispatch→accepted = 6600s.
	if t2.FirstDeliveredAt == nil || *t2.FirstDeliveredAt != "2026-12-16T03:20:00Z" {
		t.Fatalf("t2 first_delivered_at=%v want 03:20Z", t2.FirstDeliveredAt)
	}
	if t2.DurationSeconds == nil || *t2.DurationSeconds != 6600 {
		t.Fatalf("t2 duration=%v want 6600", t2.DurationSeconds)
	}
	// Only t2 is window-delivered with a duration; the other three are excluded
	// from outcome denominators while their tokens stay in reconciliation.
	if ans.Rates.DurationSampleCount != 1 {
		t.Fatalf("duration sample count=%d want 1", ans.Rates.DurationSampleCount)
	}
	if ans.Rates.DurationP50Seconds == nil || *ans.Rates.DurationP50Seconds != 6600 ||
		ans.Rates.DurationP95Seconds == nil || *ans.Rates.DurationP95Seconds != 6600 {
		t.Fatalf("duration percentiles wrong: %+v", ans.Rates)
	}
	for _, tw := range ans.Tasks {
		if tw.ActiveDurationSec != nil {
			t.Fatalf("active duration must be null without wait-excluded evidence: %+v", tw.ActiveDurationSec)
		}
	}

	// task_id is the list-level equivalent of the detail route: only that task
	// is projected, while reconciliation stays the whole window universe.
	one, err := d.buildTaskOutcomes(context.Background(), usageTaskQuery{Days: 7, TaskID: "t2"}, from, to, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if len(one.Tasks) != 1 || string(one.Tasks[0].TodoID) != "t2" {
		t.Fatalf("task_id filter tasks=%+v", one.Tasks)
	}
	if !one.Reconciliation.Reconciled {
		t.Fatal("reconciliation must still cover the full source universe")
	}

	// Filtering the PARENT must keep the full family rollup: filtered p1 row
	// (open partition because it is a manual close), unfiltered p1 row and
	// detail p1 row are identical on family tokens.
	filteredParent, err := d.buildTaskOutcomes(context.Background(), usageTaskQuery{Days: 7, TaskID: "p1"}, from, to, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	var fp *devicewire.UsageTask
	if len(filteredParent.Tasks) == 1 {
		fp = &filteredParent.Tasks[0]
	} else if len(filteredParent.OpenTasks) == 1 {
		fp = &filteredParent.OpenTasks[0]
	}
	if fp == nil {
		t.Fatalf("filtered parent missing: tasks=%+v open=%+v", filteredParent.Tasks, filteredParent.OpenTasks)
	}
	if fp.FamilyTokens.Input != parent.FamilyTokens.Input || fp.FamilyTokens.CacheRead != parent.FamilyTokens.CacheRead {
		t.Fatalf("filtered parent family %+v != unfiltered %+v", fp.FamilyTokens, parent.FamilyTokens)
	}
	detailParent, err := d.buildTaskDetail(context.Background(), "p1", usageTaskQuery{Days: 7}, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if detailParent.Task.FamilyTokens.Input != parent.FamilyTokens.Input {
		t.Fatalf("detail parent family %+v != list %+v", detailParent.Task.FamilyTokens, parent.FamilyTokens)
	}
	if detailParent.Task.DurationSeconds != nil {
		t.Fatal("detail parent without review must keep duration null")
	}

	// Durable internal event kinds map to the contract vocabulary and the
	// internal correlation keys are stripped from detail.
	detailT2, err := d.buildTaskDetail(context.Background(), "t2", usageTaskQuery{Days: 7}, from, to)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	for _, ev := range detailT2.Events {
		kinds[ev.Kind] = true
		if _, leak := ev.Detail["todo"]; leak {
			t.Fatalf("internal todo key leaked in event detail: %+v", ev)
		}
	}
	// Reopen -> retry, rework escalation -> upgrade, accepted review ->
	// acceptance. The real todo-less handoff_taken is message delivery and must
	// not surface as a task handoff event.
	for _, want := range []string{"retry", "upgrade", "acceptance"} {
		if !kinds[want] {
			t.Fatalf("event kind %s missing from %+v", want, kinds)
		}
	}
	for _, ev := range detailT2.Events {
		if ev.Kind == "handoff" {
			t.Fatalf("todo-less message handoff must not become a task handoff event: %+v", ev)
		}
	}
}

// TestTaskOutcomesParentFilterFamilyConsistent is the named parent/child
// non-zero control the review requested. Two named tasks (parent/child) each
// carry distinct non-zero tokens; the parent filtered by task_id, the detail
// route and the unfiltered list must agree on family tokens, while direct
// tokens and the window reconciliation never double count.
func TestTaskOutcomesParentFilterFamilyConsistent(t *testing.T) {
	base := time.Date(2026, 12, 16, 4, 0, 0, 0, time.UTC)
	from := base.Add(-time.Hour)
	to := base.Add(2 * time.Hour)
	link := base.Add(-20 * time.Minute)
	release := base.Add(40 * time.Minute)

	mk := func(minute time.Time, session, model string, in, cr int64) (db.UsageBucketRow, db.UsageSessionShardRow) {
		b := db.UsageBucketRow{MachineID: "m1", Ts: minute, Step: 60, Model: model, Agent: "claude", Dir: "~/work/fam",
			Input: in, CacheRead: cr, CacheWrite: 5, Output: 7, Requests: 3}
		s := db.UsageSessionShardRow{MachineID: "m1", Ts: minute, Model: model, Agent: "claude", Dir: "~/work/fam", SessionID: session,
			Input: in, CacheRead: cr, CacheWrite: 5, Output: 7, Requests: 3}
		return b, s
	}
	pb, ps := mk(base, "sp", "parent-model", 111, 222)
	cb, cs := mk(base.Add(time.Minute), "sc", "child-model", 333, 444)
	st := &fakeTaskStore{
		enabled: true,
		buckets: []db.UsageBucketRow{pb, cb},
		shards:  []db.UsageSessionShardRow{ps, cs},
		agents: []db.TodoAgentRow{
			{TodoID: "fam-parent", MachineID: "m1", SessionID: "sp", LinkedAt: link, ReleasedAt: &release},
			{TodoID: "fam-child", MachineID: "m1", SessionID: "sc", LinkedAt: link, ReleasedAt: &release},
		},
		todos: []db.TodoRow{
			{ID: "fam-parent", Title: "named parent", CreatedAt: link},
			{ID: "fam-child", Title: "named child", PartOf: "fam-parent", CreatedAt: link},
		},
	}
	d := newTaskTestDevices(st)
	unfiltered, err := d.buildTaskOutcomes(context.Background(), usageTaskQuery{Days: 7}, from, to, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	findTask := func(id string) *devicewire.UsageTask {
		for i := range unfiltered.Tasks {
			if string(unfiltered.Tasks[i].TodoID) == id {
				return &unfiltered.Tasks[i]
			}
		}
		for i := range unfiltered.OpenTasks {
			if string(unfiltered.OpenTasks[i].TodoID) == id {
				return &unfiltered.OpenTasks[i]
			}
		}
		return nil
	}
	listParent := findTask("fam-parent")
	if listParent == nil {
		t.Fatalf("parent missing: tasks=%+v open=%+v", unfiltered.Tasks, unfiltered.OpenTasks)
	}
	wantFamily := devicewire.UsageTokens{Input: 444, CacheWrite: 10, CacheRead: 666, Output: 14, Requests: 6}
	if listParent.FamilyTokens != wantFamily {
		t.Fatalf("list parent family=%+v want %+v", listParent.FamilyTokens, wantFamily)
	}
	if listParent.Tokens.Input != 111 {
		t.Fatalf("parent direct=%d want 111", listParent.Tokens.Input)
	}

	filtered, err := d.buildTaskOutcomes(context.Background(), usageTaskQuery{Days: 7, TaskID: "fam-parent"}, from, to, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	var filteredParent *devicewire.UsageTask
	if len(filtered.Tasks) == 1 {
		filteredParent = &filtered.Tasks[0]
	} else if len(filtered.OpenTasks) == 1 {
		filteredParent = &filtered.OpenTasks[0]
	}
	if filteredParent == nil {
		t.Fatalf("filtered parent missing: tasks=%+v open=%+v", filtered.Tasks, filtered.OpenTasks)
	}
	if filteredParent.FamilyTokens != listParent.FamilyTokens {
		t.Fatalf("filtered family %+v != list %+v", filteredParent.FamilyTokens, listParent.FamilyTokens)
	}

	detail, err := d.buildTaskDetail(context.Background(), "fam-parent", usageTaskQuery{Days: 7}, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Task.FamilyTokens != listParent.FamilyTokens {
		t.Fatalf("detail family %+v != list %+v", detail.Task.FamilyTokens, listParent.FamilyTokens)
	}

	// Whole-window reconciliation counts every record exactly once: attributed
	// input 444 across the two shards, zero unattributed and zero diff.
	for _, p := range unfiltered.Reconciliation.ByTokenType {
		if p.Diff != 0 || p.SourceTotal != p.Attributed+p.Unattributed {
			t.Fatalf("reconcile %s not closed: %+v", p.TokenType, p)
		}
	}
	var inPartition devicewire.UsageTokenPartition
	for _, p := range unfiltered.Reconciliation.ByTokenType {
		if p.TokenType == "in" {
			inPartition = p
		}
	}
	if inPartition.SourceTotal != 444 || inPartition.Attributed != 444 {
		t.Fatalf("input partition=%+v want source=attr=444", inPartition)
	}
}
