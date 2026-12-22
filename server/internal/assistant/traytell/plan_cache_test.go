package traytell

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type cacheTestPlan struct {
	ID      string
	Created time.Time
	Value   string
}

func TestMapCachesHitsAndMissingIDsUntilInvalidated(t *testing.T) {
	owner := new(int)
	var reads atomic.Int64
	current := "first"
	loader := func(_ context.Context, ids []string) (map[string]*cacheTestPlan, error) {
		reads.Add(1)
		out := map[string]*cacheTestPlan{}
		for _, id := range ids {
			if id != "missing" {
				out[id] = &cacheTestPlan{ID: id, Value: current}
			}
		}
		return out, nil
	}
	for i := 0; i < 2; i++ {
		got, err := Map(t.Context(), owner, []string{"a", "missing"}, loader)
		if err != nil || got["a"].Value != "first" || got["missing"] != nil {
			t.Fatalf("cached read = %#v, %v", got, err)
		}
	}
	if reads.Load() != 1 {
		t.Fatalf("loads = %d, want 1", reads.Load())
	}
	current = "second"
	Invalidate()
	got, err := Map(t.Context(), owner, []string{"a", "missing"}, loader)
	if err != nil || got["a"].Value != "second" || reads.Load() != 2 {
		t.Fatalf("read after invalidation = %#v, loads %d, err %v", got, reads.Load(), err)
	}
}

func TestMapRetriesFailuresAndDeduplicatesIDs(t *testing.T) {
	owner := new(int)
	calls := 0
	loader := func(_ context.Context, ids []string) (map[string]*cacheTestPlan, error) {
		calls++
		if len(ids) != 1 {
			t.Fatalf("loader ids = %v, want one unique id", ids)
		}
		if calls == 1 {
			return nil, fmt.Errorf("temporary failure")
		}
		return map[string]*cacheTestPlan{"a": {ID: "a"}}, nil
	}
	if _, err := Map(t.Context(), owner, []string{"a", "a"}, loader); err == nil {
		t.Fatal("first failure was lost")
	}
	if _, err := Map(t.Context(), owner, []string{"a", "a"}, loader); err != nil || calls != 2 {
		t.Fatalf("retry calls = %d, err %v", calls, err)
	}
}

func TestMapConcurrentReadsAndInvalidation(t *testing.T) {
	owner := new(int)
	var value atomic.Int64
	value.Store(1)
	loader := func(_ context.Context, ids []string) (map[string]*cacheTestPlan, error) {
		out := map[string]*cacheTestPlan{}
		for _, id := range ids {
			out[id] = &cacheTestPlan{ID: id, Value: fmt.Sprint(value.Load())}
		}
		return out, nil
	}
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				if _, err := Map(context.Background(), owner, []string{"a", "b"}, loader); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	value.Store(2)
	Invalidate()
	got, err := Map(t.Context(), owner, []string{"a"}, loader)
	if err != nil || got["a"].Value != "2" {
		t.Fatalf("read after writers = %#v, %v", got, err)
	}
}

func TestMapDoesNotMixGenerationsDuringLoad(t *testing.T) {
	owner := new(int)
	current := "old"
	calls := 0
	loader := func(_ context.Context, ids []string) (map[string]*cacheTestPlan, error) {
		calls++
		if calls == 2 {
			current = "new"
			Invalidate()
		}
		out := map[string]*cacheTestPlan{}
		for _, id := range ids {
			out[id] = &cacheTestPlan{ID: id, Value: current}
		}
		return out, nil
	}
	if _, err := Map(t.Context(), owner, []string{"a"}, loader); err != nil {
		t.Fatal(err)
	}
	got, err := Map(t.Context(), owner, []string{"a", "b"}, loader)
	if err != nil || got["a"].Value != "new" || got["b"].Value != "new" || calls != 3 {
		t.Fatalf("mixed-generation read = %#v, calls %d, err %v", got, calls, err)
	}
}

func TestHistoryAdvancesWindowWithoutReloading(t *testing.T) {
	owner := new(int)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var reads atomic.Int64
	loader := func(_ context.Context, since time.Time) ([]*cacheTestPlan, error) {
		reads.Add(1)
		out := make([]*cacheTestPlan, 0, 6000)
		for i := 5999; i >= 0; i-- {
			created := base.Add(time.Duration(i) * time.Hour)
			if !created.Before(since) {
				out = append(out, &cacheTestPlan{ID: fmt.Sprintf("%04d", i), Created: created})
			}
		}
		return out, nil
	}
	created := func(p *cacheTestPlan) time.Time { return p.Created }
	id := func(p *cacheTestPlan) string { return p.ID }
	first, err := History(t.Context(), owner, base.Add(500*time.Hour), 5000, loader, created, id)
	if err != nil || len(first) != 5000 || first[0].ID != "1000" || first[len(first)-1].ID != "5999" {
		t.Fatalf("first history len=%d endpoints=%s/%s err=%v", len(first), first[0].ID, first[len(first)-1].ID, err)
	}
	later, err := History(t.Context(), owner, base.Add(1500*time.Hour), 5000, loader, created, id)
	if err != nil || len(later) != 4500 || later[0].ID != "1500" || reads.Load() != 1 {
		t.Fatalf("advanced history len=%d first=%s loads=%d err=%v", len(later), later[0].ID, reads.Load(), err)
	}
	if _, err := History(t.Context(), owner, base, 5000, loader, created, id); err != nil || reads.Load() != 2 {
		t.Fatalf("earlier cutoff loads=%d err=%v, want a fresh read", reads.Load(), err)
	}
}

func TestHistoryInvalidatesAndUsesRoundZeroBoundary(t *testing.T) {
	owner := new(int)
	now := time.Now()
	cutoff := now.Round(0)
	plan := &cacheTestPlan{ID: "boundary", Created: cutoff}
	reads := 0
	loader := func(context.Context, time.Time) ([]*cacheTestPlan, error) {
		reads++
		return []*cacheTestPlan{plan}, nil
	}
	created := func(p *cacheTestPlan) time.Time { return p.Created }
	id := func(p *cacheTestPlan) string { return p.ID }
	got, err := History(t.Context(), owner, cutoff, 10, loader, created, id)
	if err != nil || len(got) != 1 {
		t.Fatalf("boundary history = %v, %v", got, err)
	}
	Invalidate()
	if _, err := History(t.Context(), owner, cutoff, 10, loader, created, id); err != nil || reads != 2 {
		t.Fatalf("invalidated history reads=%d err=%v", reads, err)
	}
}

func benchmarkPlans(n int) map[string]*cacheTestPlan {
	out := make(map[string]*cacheTestPlan, n)
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("plan-%04d", i)
		out[id] = &cacheTestPlan{ID: id, Created: time.Unix(int64(i), 0), Value: "read-only projection"}
	}
	return out
}

func benchmarkIDs(n int) []string {
	ids := make([]string, n)
	for i := range ids {
		ids[i] = fmt.Sprintf("plan-%04d", i)
	}
	return ids
}

func BenchmarkMap5000Cached(b *testing.B) {
	owner, ids, plans := new(int), benchmarkIDs(5000), benchmarkPlans(5000)
	loader := func(context.Context, []string) (map[string]*cacheTestPlan, error) { return plans, nil }
	if _, err := Map(b.Context(), owner, ids, loader); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := Map(b.Context(), owner, ids, loader); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkMap5000Invalidated(b *testing.B) {
	owner, ids, plans := new(int), benchmarkIDs(5000), benchmarkPlans(5000)
	loader := func(context.Context, []string) (map[string]*cacheTestPlan, error) { return plans, nil }
	b.ReportAllocs()
	for b.Loop() {
		Invalidate()
		if _, err := Map(b.Context(), owner, ids, loader); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkHistory5000Cached(b *testing.B) {
	owner, since := new(int), time.Unix(0, 0)
	plans := make([]*cacheTestPlan, 0, 5000)
	for _, plan := range benchmarkPlans(5000) {
		plans = append(plans, plan)
	}
	loader := func(context.Context, time.Time) ([]*cacheTestPlan, error) { return plans, nil }
	created := func(p *cacheTestPlan) time.Time { return p.Created }
	id := func(p *cacheTestPlan) string { return p.ID }
	b.ReportAllocs()
	for b.Loop() {
		if _, err := History(b.Context(), owner, since, 5000, loader, created, id); err != nil {
			b.Fatal(err)
		}
	}
}

func TestEntriesExpireAfterMaxAgeWithoutInvalidate(t *testing.T) {
	clock := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	saved := now
	now = func() time.Time { return clock }
	t.Cleanup(func() { now = saved })
	Invalidate()
	owner := new(int)
	reads := 0
	loader := func(_ context.Context, ids []string) (map[string]*cacheTestPlan, error) {
		reads++
		return map[string]*cacheTestPlan{"a": {ID: "a", Value: fmt.Sprint(reads)}}, nil
	}
	read := func() string {
		got, err := Map(t.Context(), owner, []string{"a"}, loader)
		if err != nil {
			t.Fatal(err)
		}
		return got["a"].Value
	}
	if read() != "1" || read() != "1" {
		t.Fatalf("fresh entry was not reused, reads %d", reads)
	}
	clock = clock.Add(maxAge + time.Second)
	if got := read(); got != "2" {
		t.Fatalf("entry older than maxAge served %q, want a fresh read", got)
	}
}

func TestHistoryIgnoresEntryReadWithAnotherLimit(t *testing.T) {
	owner := new(int)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	reads := 0
	loader := func(context.Context, time.Time) ([]*cacheTestPlan, error) {
		reads++
		out := make([]*cacheTestPlan, 0, 10)
		for i := 0; i < 10; i++ {
			out = append(out, &cacheTestPlan{ID: fmt.Sprintf("%02d", i), Created: base.Add(time.Duration(i) * time.Hour)})
		}
		return out, nil
	}
	created := func(p *cacheTestPlan) time.Time { return p.Created }
	id := func(p *cacheTestPlan) string { return p.ID }
	Invalidate()
	small, err := History(t.Context(), owner, base, 3, loader, created, id)
	if err != nil || len(small) != 3 {
		t.Fatalf("small = %d, %v", len(small), err)
	}
	large, err := History(t.Context(), owner, base, 8, loader, created, id)
	if err != nil || len(large) != 8 || reads != 2 {
		t.Fatalf("large = %d rows after %d reads, err %v; a truncated entry must not answer a larger limit", len(large), reads, err)
	}
}
