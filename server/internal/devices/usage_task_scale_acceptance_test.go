package devices

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// countingTaskStore wraps the fake and counts every Store read method. It lets
// the acceptance test prove a single request issues a bounded, task-count
// independent number of reads (each db method is one SQL statement).
type countingTaskStore struct {
	*fakeTaskStore
	calls map[string]int
}

func (c *countingTaskStore) count(name string) {
	if c.calls == nil {
		c.calls = map[string]int{}
	}
	c.calls[name]++
}

func (c *countingTaskStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	c.count("Setting")
	return c.fakeTaskStore.Setting(ctx, key, out)
}
func (c *countingTaskStore) UsageBucketsRange(ctx context.Context, f, t time.Time, m, mo, a, d []string) ([]db.UsageBucketRow, error) {
	c.count("UsageBucketsRange")
	return c.fakeTaskStore.UsageBucketsRange(ctx, f, t, m, mo, a, d)
}
func (c *countingTaskStore) UsageSessionShardsRange(ctx context.Context, f, t time.Time, m []string) ([]db.UsageSessionShardRow, error) {
	c.count("UsageSessionShardsRange")
	return c.fakeTaskStore.UsageSessionShardsRange(ctx, f, t, m)
}
func (c *countingTaskStore) ListAllTodoAgents(ctx context.Context) ([]db.TodoAgentRow, error) {
	c.count("ListAllTodoAgents")
	return c.fakeTaskStore.ListAllTodoAgents(ctx)
}
func (c *countingTaskStore) ListTodos(ctx context.Context) ([]db.TodoRow, error) {
	c.count("ListTodos")
	return c.fakeTaskStore.ListTodos(ctx)
}
func (c *countingTaskStore) TodoSupervisionReviewsByIDs(ctx context.Context, ids []string) ([]db.TodoSupervisionRow, error) {
	c.count("TodoSupervisionReviewsByIDs")
	return c.fakeTaskStore.TodoSupervisionReviewsByIDs(ctx, ids)
}
func (c *countingTaskStore) WorkEventsBetween(ctx context.Context, f, t time.Time, k []string) ([]db.WorkEvent, error) {
	c.count("WorkEventsBetween")
	return c.fakeTaskStore.WorkEventsBetween(ctx, f, t, k)
}
func (c *countingTaskStore) FirstActiveDispatches(ctx context.Context, ids []string) (map[string]time.Time, error) {
	c.count("FirstActiveDispatches")
	return c.fakeTaskStore.FirstActiveDispatches(ctx, ids)
}

// buildScaleFixture synthesizes an organization-scale, fully conserved dataset:
// nTasks tasks, each with minutesPerTask minute buckets and one session shard
// per bucket. Every shard equals its parent bucket exactly, so conservation
// holds and each task's shards are uniquely bound for the whole minute.
func buildScaleFixture(nTasks, minutesPerTask int, base time.Time) *fakeTaskStore {
	st := &fakeTaskStore{enabled: true}
	dayStart := base.Truncate(24 * time.Hour)
	for ti := 0; ti < nTasks; ti++ {
		todo := fmt.Sprintf("todo_scale_%05d", ti)
		sess := fmt.Sprintf("sess_scale_%05d", ti)
		// Each task works in its own directory: machine_usage's parent key
		// includes dir, so per-task minute buckets stay distinct even when many
		// tasks share machine/model/minute. This mirrors real task workspaces.
		dir := fmt.Sprintf("~/work/scale/task-%05d", ti)
		link := dayStart
		release := dayStart.Add(time.Duration(minutesPerTask+2) * time.Minute)
		// Review-proven delivery inside the window: DoneBy=review is the
		// acceptance write path (supervise_review stamps done_at at acceptedAt).
		st.todos = append(st.todos, db.TodoRow{ID: todo, Title: todo, CreatedAt: link, DoneAt: &release, DoneBy: db.DoneByReview})
		st.agents = append(st.agents, db.TodoAgentRow{
			TodoID: todo, MachineID: "m-scale", SessionID: sess, LinkedAt: link, ReleasedAt: &release,
		})
		for mi := 0; mi < minutesPerTask; mi++ {
			ts := dayStart.Add(time.Duration(mi) * time.Minute)
			in := int64(100 + ti%7)
			cr := int64(1000 + mi*10)
			cw := int64(20)
			out := int64(10)
			req := 1
			parent := db.UsageBucketRow{MachineID: "m-scale", Ts: ts, Step: 60, Model: "seed", Agent: "claude", Dir: dir,
				Input: in, CacheWrite: cw, CacheRead: cr, Output: out, Requests: req}
			st.buckets = append(st.buckets, parent)
			st.shards = append(st.shards, db.UsageSessionShardRow{
				MachineID: "m-scale", Ts: ts, Model: "seed", Agent: "claude", Dir: dir, SessionID: sess,
				Input: in, CacheWrite: cw, CacheRead: cr, Output: out, Requests: req,
			})
		}
	}
	return st
}

// TestUsageTaskScaleReconcilesEveryTokenType is the isolated team/org-scale
// acceptance: every token kind closes attributed+unattributed=source, and the
// missing-rate report is well-formed.
func TestUsageTaskScaleReconcilesEveryTokenType(t *testing.T) {
	for _, tc := range []struct {
		name        string
		tasks, mins int
	}{
		{"team_50", 50, 60},
		{"org_2000", 2000, 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
			st := buildScaleFixture(tc.tasks, tc.mins, base)
			d := newTaskTestDevices(st)
			from := base
			to := base.Add(24 * time.Hour)
			ans, err := d.buildTaskOutcomes(context.Background(), usageTaskQuery{Days: 7}, from, to, time.UTC)
			if err != nil {
				t.Fatal(err)
			}
			if !ans.Reconciliation.Reconciled {
				t.Fatalf("%s: reconciliation not closed: %+v", tc.name, ans.Reconciliation.ByTokenType)
			}
			for _, p := range ans.Reconciliation.ByTokenType {
				if p.Diff != 0 || p.SourceTotal != p.Attributed+p.Unattributed {
					t.Fatalf("%s %s not closed: %+v", tc.name, p.TokenType, p)
				}
				if p.Attributed == 0 {
					t.Fatalf("%s %s: expected deterministic attribution from conserved shards", tc.name, p.TokenType)
				}
			}
			if len(ans.Tasks) != tc.tasks {
				t.Fatalf("%s: tasks=%d want %d", tc.name, len(ans.Tasks), tc.tasks)
			}
			// Missing rates are produced by the coverage path and stay in [0,1].
			cov, err := d.buildCoverageGaps(context.Background(), usageTaskQuery{Days: 7}, from, to, time.UTC)
			if err != nil {
				t.Fatal(err)
			}
			if len(cov.FieldMissingRates) == 0 {
				t.Fatalf("%s: no missing rates", tc.name)
			}
			for _, r := range cov.FieldMissingRates {
				if r.Expected < r.Missing {
					t.Fatalf("%s missing exceeds expected: %+v", tc.name, r)
				}
				if r.Rate != nil && (*r.Rate < 0 || *r.Rate > 1) {
					t.Fatalf("%s bad rate %v", tc.name, *r.Rate)
				}
			}
			t.Logf("%s buckets=%d tasks=%d tasks_returned=%d reconciled=%v missing_fields=%d",
				tc.name, tc.tasks*tc.mins, tc.tasks, len(ans.Tasks), ans.Reconciliation.Reconciled,
				len(cov.FieldMissingRates))
		})
	}
}

// TestUsageTaskRequestReadCallBound is the SQL-count acceptance: one request
// performs a bounded constant number of Store reads regardless of task count
// (no per-task query / N+1). The bound includes the gate Setting read.
func TestUsageTaskRequestReadCallBound(t *testing.T) {
	// Setting + buckets + shards + agents + todos + supervision + events +
	// batched first-active-dispatches (+dir resolution worst case).
	const maxReads = 9
	for _, n := range []int{10, 2000} {
		st := buildScaleFixture(n, 10, time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC))
		cs := &countingTaskStore{fakeTaskStore: st, calls: map[string]int{}}
		d := &Devices{opts: Options{Store: cs}}
		from := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
		to := from.Add(24 * time.Hour)
		if _, err := d.buildTaskOutcomes(context.Background(), usageTaskQuery{Days: 7}, from, to, time.UTC); err != nil {
			t.Fatal(err)
		}
		total := 0
		for k, v := range cs.calls {
			if v > 1 {
				t.Errorf("task-count=%d %s called %d times (expected at most 1 batched read)", n, k, v)
			}
			total += v
		}
		if total > maxReads {
			t.Fatalf("task-count=%d total store reads=%d exceeds bound %d: %+v", n, total, maxReads, cs.calls)
		}
		t.Logf("task-count=%d list_total_reads=%d calls=%+v", n, total, cs.calls)
	}
}

// TestUsageTaskDetailAndCoverageReadBound pins the same constant-read bound for
// the detail and coverage endpoints.
func TestUsageTaskDetailAndCoverageReadBound(t *testing.T) {
	st := buildScaleFixture(50, 20, time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC))
	cs := &countingTaskStore{fakeTaskStore: st, calls: map[string]int{}}
	d := &Devices{opts: Options{Store: cs}}
	from := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)
	if _, err := d.buildTaskDetail(context.Background(), "todo_scale_00001", usageTaskQuery{Days: 7}, from, to); err != nil {
		t.Fatal(err)
	}
	detailReads := sumCalls(cs.calls)
	if detailReads > 9 {
		t.Fatalf("detail reads=%d > 9: %+v", detailReads, cs.calls)
	}
	cs.calls = map[string]int{}
	if _, err := d.buildCoverageGaps(context.Background(), usageTaskQuery{Days: 7}, from, to, time.UTC); err != nil {
		t.Fatal(err)
	}
	covReads := sumCalls(cs.calls)
	if covReads > 6 {
		t.Fatalf("coverage reads=%d > 6: %+v", covReads, cs.calls)
	}
	t.Logf("detail_reads=%d coverage_reads=%d coverage_calls=%+v", detailReads, covReads, cs.calls)
}

// TestUsageTaskThreeRouteLatency records end-to-end handler projection time
// for all three routes at org scale via httptest. It never touches Postgres.
func TestUsageTaskThreeRouteLatency(t *testing.T) {
	base := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	st := buildScaleFixture(2000, 10, base)
	st.enabled = true
	d := &Devices{opts: Options{Store: st}}
	mux := http.NewServeMux()
	d.usageTaskOutcomeRoutes(mux)
	cases := []struct{ name, target string }{
		{"list", "/api/v1/usage/task-outcomes?days=7"},
		{"detail", "/api/v1/usage/task-outcomes/detail?todo_id=todo_scale_01999&days=7"},
		{"coverage", "/api/v1/usage/coverage-gaps?days=7"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", tc.target, nil)
			rec := httptest.NewRecorder()
			start := time.Now()
			mux.ServeHTTP(rec, req)
			elapsed := time.Since(start)
			if rec.Code != http.StatusOK {
				body := rec.Body.String()
				if len(body) > 200 {
					body = body[:200]
				}
				t.Fatalf("%s status=%d body=%s", tc.name, rec.Code, body)
			}
			t.Logf("route=%s status=200 latency=%s bytes=%d", tc.name, elapsed, rec.Body.Len())
			if elapsed > 2*time.Second {
				t.Fatalf("%s latency %s above 2s guard", tc.name, elapsed)
			}
		})
	}
}

func sumCalls(m map[string]int) int {
	n := 0
	for _, v := range m {
		n += v
	}
	return n
}

// TestUsageTaskScaleTiming records the in-process projection time for team and
// org scale. It is a generous guard against accidental quadratic blowups, not a
// benchmark gate; the synthetic data is pure memory and never touches Postgres.
func TestUsageTaskScaleTiming(t *testing.T) {
	for _, tc := range []struct {
		name        string
		tasks, mins int
		limit       time.Duration
	}{
		{"team_50", 50, 60, 2 * time.Second},
		{"org_2000", 2000, 10, 3 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
			st := buildScaleFixture(tc.tasks, tc.mins, base)
			d := newTaskTestDevices(st)
			start := time.Now()
			if _, err := d.buildTaskOutcomes(context.Background(), usageTaskQuery{Days: 7}, base, base.Add(24*time.Hour), time.UTC); err != nil {
				t.Fatal(err)
			}
			elapsed := time.Since(start)
			t.Logf("%s records=%d projection=%s", tc.name, tc.tasks*tc.mins, elapsed)
			if elapsed > tc.limit {
				t.Fatalf("%s projection took %s, above guard %s", tc.name, elapsed, tc.limit)
			}
		})
	}
}
