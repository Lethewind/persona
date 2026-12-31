package records

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

type coldCacheStub struct {
	WindowStore
	mu           sync.Mutex
	seq          string
	coldVer      string
	coldTitles   map[string]string
	historyCalls atomic.Int32
	coldVerCalls atomic.Int32
}

func (s *coldCacheStub) TodoListSourceVersion(context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.seq, nil
}

func (s *coldCacheStub) ColdHeaderVersion(context.Context, []string) (string, error) {
	s.coldVerCalls.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.coldVer, nil
}

func (s *coldCacheStub) TodoGroup(_ context.Context, id string) ([]string, error) {
	return []string{id}, nil
}

func (s *coldCacheStub) TodoHistoryPage(_ context.Context, after string, resident []string, limit int) ([]string, error) {
	s.historyCalls.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()
	excl := make(map[string]struct{}, len(resident))
	for _, id := range resident {
		excl[id] = struct{}{}
	}
	ids := make([]string, 0, len(s.coldTitles))
	for id := range s.coldTitles {
		if _, skip := excl[id]; !skip {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	var out []string
	for _, id := range ids {
		if id > after {
			out = append(out, id)
			if len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func (s *coldCacheStub) VisitColdTodos(_ context.Context, _ time.Time, ids []string, emit func(string, int64, time.Time, time.Time, bool)) error {
	for _, id := range ids {
		emit(id, 1, time.Time{}, time.Time{}, true)
	}
	return nil
}

func TestWindowColdHeaderCacheHitRevalidateAndInvalidate(t *testing.T) {
	ctx := WithHeaderOnly(t.Context())
	st := &coldCacheStub{
		seq:     "seq-1",
		coldVer: "cold-v1",
		coldTitles: map[string]string{
			"cold_1": "Archived task 1",
			"cold_2": "Archived task 2",
		},
	}
	var mu sync.RWMutex
	var gen atomic.Uint64
	hot := map[string]*string{}
	var w Window[string]
	w.Bind(st, &mu, &gen, hot, func(loadCtx context.Context, ids []string, _ bool) (map[string]*string, error) {
		st.mu.Lock()
		defer st.mu.Unlock()
		prefix := "full:"
		if db.TerminalHeaders(loadCtx) {
			prefix = "term:"
		}
		out := make(map[string]*string, len(ids))
		for _, id := range ids {
			v := prefix + st.coldTitles[id]
			out[id] = &v
		}
		return out, nil
	}, func(batch map[string]*string) bool {
		for id, v := range batch {
			hot[id] = v
		}
		return true
	})

	// 1. First read populates the cold-header cache.
	rows, err := w.Missing(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || *rows["cold_1"] != "full:Archived task 1" {
		t.Fatalf("first read = %+v", rows)
	}
	if got := st.historyCalls.Load(); got != 1 {
		t.Fatalf("historyCalls after cold miss = %d, want 1", got)
	}

	// 2. Unchanged coldVer revalidates directly from cache with 0 history scans.
	coldVerBefore := st.coldVerCalls.Load()
	rows, err = w.Missing(ctx, nil)
	if err != nil || len(rows) != 2 {
		t.Fatalf("second read = %+v, %v", rows, err)
	}
	if st.historyCalls.Load() != 1 {
		t.Fatalf("unchanged coldVer should not rescan cold history: history=%d", st.historyCalls.Load())
	}
	if st.coldVerCalls.Load() != coldVerBefore+1 {
		t.Fatalf("expected 1 ColdHeaderVersion probe on hit, got %d", st.coldVerCalls.Load()-coldVerBefore)
	}

	// 3. Open-todo edit bumps seq while coldVer stays identical -> revalidates without rescanning history.
	coldVerBefore = st.coldVerCalls.Load()
	st.mu.Lock()
	st.seq = "seq-2"
	st.mu.Unlock()
	rows, err = w.Missing(ctx, nil)
	if err != nil || len(rows) != 2 {
		t.Fatalf("revalidated read = %+v, %v", rows, err)
	}
	if st.historyCalls.Load() != 1 {
		t.Fatalf("open-todo seq bump should not rescan cold history, historyCalls = %d", st.historyCalls.Load())
	}
	if st.coldVerCalls.Load() != coldVerBefore+1 {
		t.Fatalf("expected 1 ColdHeaderVersion probe, got %d", st.coldVerCalls.Load()-coldVerBefore)
	}

	// 4. Cross-connection write to a cold-header input omitted from todo_list_seq triggers (e.g.
	//    assistant.todo_stages, todo_agents, todo_spaces, todo_images): seq is UNCHANGED while
	//    coldVer changes -> MUST invalidate and rescan immediately instead of serving stale headers.
	st.mu.Lock()
	st.coldVer = "cold-v2-untracked-seq"
	st.coldTitles["cold_1"] = "Stage-updated archived task 1"
	st.mu.Unlock()
	rows, err = w.Missing(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if *rows["cold_1"] != "full:Stage-updated archived task 1" {
		t.Fatalf("stale cold row when coldVer changed with unchanged seq: got %q", *rows["cold_1"])
	}
	if st.historyCalls.Load() != 2 {
		t.Fatalf("expected rescan when coldVer changed with unchanged seq, historyCalls = %d", st.historyCalls.Load())
	}

	// 5. Cold row edit changes both seq and coldVer -> invalidates and rescans fresh title!
	st.mu.Lock()
	st.seq = "seq-3"
	st.coldVer = "cold-v3"
	st.coldTitles["cold_1"] = "Renamed archived task 1"
	st.mu.Unlock()
	rows, err = w.Missing(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if *rows["cold_1"] != "full:Renamed archived task 1" {
		t.Fatalf("stale cold row after edit: got %q", *rows["cold_1"])
	}
	if st.historyCalls.Load() != 3 {
		t.Fatalf("expected rescan after coldVer change, historyCalls = %d", st.historyCalls.Load())
	}

	// 5. db.WithTerminalHeaders uses its own cache slot so terminal vs full projections never alias.
	termCtx := db.WithTerminalHeaders(ctx)
	termRows, err := w.Missing(termCtx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if *termRows["cold_1"] != "term:Renamed archived task 1" {
		t.Fatalf("terminal slot returned %q, want term prefix", *termRows["cold_1"])
	}
	// Full slot still returns full prefix without rescanning.
	historyBefore := st.historyCalls.Load()
	fullRows, err := w.Missing(ctx, nil)
	if err != nil || *fullRows["cold_1"] != "full:Renamed archived task 1" {
		t.Fatalf("full slot polluted: %v, %v", fullRows, err)
	}
	if st.historyCalls.Load() != historyBefore {
		t.Fatalf("full slot unexpectedly rescanned")
	}

	// 6. Ensure promoting a cold row into resident invalidates the cold cache.
	if err := w.Ensure(ctx, "cold_1"); err != nil {
		t.Fatal(err)
	}
	afterPromote, err := w.Missing(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, stillCold := afterPromote["cold_1"]; stillCold {
		t.Fatal("promoted resident row cold_1 must not remain in cold cache")
	}
	if len(afterPromote) != 1 || afterPromote["cold_2"] == nil {
		t.Fatalf("after Ensure(cold_1), missing = %+v, want only cold_2", afterPromote)
	}
}
