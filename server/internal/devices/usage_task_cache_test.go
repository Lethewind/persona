package devices

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
)

func TestTaskOutcomesCacheHitAndSwitchOffBypassesCache(t *testing.T) {
	now := time.Now().UTC()
	ts := now.Truncate(time.Minute)
	st := &fakeTaskStore{
		enabled: true,
		buckets: []db.UsageBucketRow{taskBucket(ts, "m1", "seed", 100)},
		shards: []db.UsageSessionShardRow{{
			MachineID: "m1", Ts: ts, Model: "seed", Agent: "claude", SessionID: "s1",
			Input: 100, CacheRead: 100, Output: 10, Requests: 1,
		}},
		agents: []db.TodoAgentRow{{
			TodoID: "t1", MachineID: "m1", SessionID: "s1", LinkedAt: ts.Add(-time.Minute),
		}},
		todos: []db.TodoRow{{ID: "t1", Title: "cached task", CreatedAt: ts.Add(-time.Hour)}},
	}
	cs := &countingTaskStore{fakeTaskStore: st, calls: map[string]int{}}
	d := &Devices{opts: Options{Store: cs, Location: func() *time.Location { return time.UTC }}}
	mux := http.NewServeMux()
	d.usageTaskOutcomeRoutes(mux)

	for _, path := range []string{
		"/api/v1/usage/task-outcomes?days=7",
		"/api/v1/usage/coverage-gaps?days=7",
		"/api/v1/usage/task-outcomes/detail?days=7&todo_id=t1",
	} {
		// 1st call: cold load populates cache.
		rec1 := httptest.NewRecorder()
		mux.ServeHTTP(rec1, httptest.NewRequest("GET", path, nil))
		if rec1.Code != http.StatusOK {
			t.Fatalf("%s cold: status=%d want 200", path, rec1.Code)
		}
		readsAfterCold := cs.calls["UsageBucketsRange"]

		// 2nd call: warm cache hit must NOT re-query UsageBucketsRange.
		rec2 := httptest.NewRecorder()
		mux.ServeHTTP(rec2, httptest.NewRequest("GET", path, nil))
		if rec2.Code != http.StatusOK {
			t.Fatalf("%s warm: status=%d want 200", path, rec2.Code)
		}
		if cs.calls["UsageBucketsRange"] != readsAfterCold {
			t.Fatalf("%s warm call hit store: UsageBucketsRange=%d want %d", path, cs.calls["UsageBucketsRange"], readsAfterCold)
		}

		// Turn switch OFF while cache is still hot -> MUST return 404 immediately.
		st.enabled = false
		recOff := httptest.NewRecorder()
		mux.ServeHTTP(recOff, httptest.NewRequest("GET", path, nil))
		if recOff.Code != http.StatusNotFound {
			t.Fatalf("%s switch off while cache warm: status=%d want 404", path, recOff.Code)
		}
		st.enabled = true
	}
}

type blockingBucketStore struct {
	*fakeTaskStore
	started chan struct{}
	release chan struct{}
	loads   atomic.Int32
}

func (b *blockingBucketStore) UsageBucketsRange(ctx context.Context, from, to time.Time, m, mo, a, d []string) ([]db.UsageBucketRow, error) {
	if b.loads.Add(1) == 1 {
		close(b.started)
	}
	<-b.release
	return b.fakeTaskStore.UsageBucketsRange(ctx, from, to, m, mo, a, d)
}

func TestTaskOutcomesCacheSingleflight(t *testing.T) {
	now := time.Now().UTC()
	ts := now.Truncate(time.Minute)
	base := &fakeTaskStore{
		enabled: true,
		buckets: []db.UsageBucketRow{taskBucket(ts, "m1", "seed", 42)},
	}
	bs := &blockingBucketStore{
		fakeTaskStore: base,
		started:       make(chan struct{}),
		release:       make(chan struct{}),
	}
	d := &Devices{opts: Options{Store: bs, Location: func() *time.Location { return time.UTC }}}
	mux := http.NewServeMux()
	d.usageTaskOutcomeRoutes(mux)

	const callers = 6
	var wg sync.WaitGroup
	codes := make([]int, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/usage/task-outcomes?days=7", nil))
			codes[idx] = rec.Code
		}(i)
	}
	<-bs.started
	// Also test a waiter that cancels mid-flight: must not poison the shared load.
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancelDone := make(chan int, 1)
	go func() {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/api/v1/usage/task-outcomes?days=7", nil).WithContext(cancelCtx)
		mux.ServeHTTP(rec, req)
		cancelDone <- rec.Code
	}()
	cancel()
	<-cancelDone
	close(bs.release)
	wg.Wait()

	if got := bs.loads.Load(); got != 1 {
		t.Fatalf("singleflight triggered %d store loads, want 1", got)
	}
	for i, code := range codes {
		if code != http.StatusOK {
			t.Fatalf("caller %d got status %d, want 200", i, code)
		}
	}
}

func TestTaskOutcomesCacheTTLExpirationAndMaxEntries(t *testing.T) {
	cur := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	c := usageTaskCache{nowFn: func() time.Time { return cur }}

	calls := 0
	load := func(context.Context) (any, error) {
		calls++
		return calls, nil
	}
	v1, err := c.getOrLoad(context.Background(), "k1", load)
	if err != nil || v1.(int) != 1 {
		t.Fatalf("v1=%v err=%v", v1, err)
	}
	cur = cur.Add(29 * time.Second)
	v2, err := c.getOrLoad(context.Background(), "k1", load)
	if err != nil || v2.(int) != 1 {
		t.Fatalf("expected cache hit at 29s: v2=%v err=%v", v2, err)
	}
	cur = cur.Add(2 * time.Second) // 31s > 30s TTL
	v3, err := c.getOrLoad(context.Background(), "k1", load)
	if err != nil || v3.(int) != 2 {
		t.Fatalf("expected cache miss after 30s TTL: v3=%v err=%v", v3, err)
	}

	// Fill beyond usageTaskCacheMaxEntries and confirm bounded size.
	for i := 0; i < usageTaskCacheMaxEntries+20; i++ {
		cur = cur.Add(time.Millisecond)
		key := "cap-" + strconv.Itoa(i)
		if _, err := c.getOrLoad(context.Background(), key, load); err != nil {
			t.Fatal(err)
		}
	}
	c.mu.Lock()
	n := len(c.entries)
	c.mu.Unlock()
	if n > usageTaskCacheMaxEntries {
		t.Fatalf("cache size %d exceeds max %d", n, usageTaskCacheMaxEntries)
	}
}

func TestCoverageGapsSkipsTodoAgentsAndFacts(t *testing.T) {
	base := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	st := buildScaleFixture(20, 5, base)
	cs := &countingTaskStore{fakeTaskStore: st, calls: map[string]int{}}
	d := &Devices{opts: Options{Store: cs}}
	cov, err := d.buildCoverageGaps(context.Background(), usageTaskQuery{Days: 7}, base, base.Add(24*time.Hour), time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if len(cov.FieldMissingRates) == 0 {
		t.Fatal("expected field missing rates")
	}
	for _, forbidden := range []string{"ListAllTodoAgents", "ListTodos", "TodoSupervisionReviewsByIDs", "WorkEventsBetween", "FirstActiveDispatches"} {
		if cs.calls[forbidden] != 0 {
			t.Fatalf("buildCoverageGaps must not call %s (called %d times)", forbidden, cs.calls[forbidden])
		}
	}
}

type recordingSupervisionStore struct {
	*fakeTaskStore
	requestedIDs [][]string
}

func (r *recordingSupervisionStore) TodoSupervisionReviewsByIDs(ctx context.Context, ids []string) ([]db.TodoSupervisionRow, error) {
	cp := append([]string(nil), ids...)
	r.requestedIDs = append(r.requestedIDs, cp)
	return r.fakeTaskStore.TodoSupervisionReviewsByIDs(ctx, ids)
}

func TestTaskOutcomesNarrowsSupervisionToCandidatesAndDetailFallback(t *testing.T) {
	base := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	from, to := base.Add(-time.Hour), base.Add(time.Hour)
	acceptedReview, _ := json.Marshal([]map[string]any{{"at": base.Add(10 * time.Minute), "verdict": "accepted", "round": 1}})
	st := &fakeTaskStore{
		enabled: true,
		buckets: []db.UsageBucketRow{taskBucket(base, "m1", "seed", 100)},
		shards: []db.UsageSessionShardRow{{
			MachineID: "m1", Ts: base, Model: "seed", Agent: "claude", SessionID: "s1",
			Input: 100, CacheRead: 100, Output: 10, Requests: 1,
		}},
		agents: []db.TodoAgentRow{{
			TodoID: "todo-active", MachineID: "m1", SessionID: "s1", LinkedAt: base.Add(-time.Minute),
		}},
		todos: []db.TodoRow{
			{ID: "todo-active", Title: "active", CreatedAt: base.Add(-time.Hour)},
			{ID: "todo-unrelated", Title: "old historical", CreatedAt: base.Add(-48 * time.Hour)},
			{ID: "todo-zero-usage", Title: "zero usage detail", CreatedAt: base.Add(-2 * time.Hour)},
		},
		sup: []db.TodoSupervisionRow{
			{TodoID: "todo-active", State: "accepted", Reviews: acceptedReview},
			{TodoID: "todo-unrelated", State: "accepted", Reviews: acceptedReview},
			{TodoID: "todo-zero-usage", State: "accepted", Reviews: acceptedReview},
		},
	}
	rs := &recordingSupervisionStore{fakeTaskStore: st}
	d := &Devices{opts: Options{Store: rs}}

	ans, err := d.buildTaskOutcomes(context.Background(), usageTaskQuery{Days: 7}, from, to, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if len(rs.requestedIDs) != 1 || len(rs.requestedIDs[0]) != 1 || rs.requestedIDs[0][0] != "todo-active" {
		t.Fatalf("expected narrowed supervision query for [todo-active] only, got %v", rs.requestedIDs)
	}
	if len(ans.Tasks) != 1 || ans.Tasks[0].Outcome.AcceptanceState != "accepted" {
		t.Fatalf("unexpected tasks: %+v", ans.Tasks)
	}

	// Detail drill-down on a known zero-usage todo still loads its supervision row on demand.
	var detail devicewire.UsageTaskDetail
	detail, err = d.buildTaskDetail(context.Background(), "todo-zero-usage", usageTaskQuery{Days: 7}, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Task.Outcome.AcceptanceState != "accepted" {
		t.Fatalf("zero-usage detail acceptance=%q want accepted", detail.Task.Outcome.AcceptanceState)
	}
}
