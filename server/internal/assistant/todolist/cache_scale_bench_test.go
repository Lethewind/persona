package todolist

import (
	"context"
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

type slowVersionStore struct {
	version string
	rounds  int
	calls   atomic.Int64
	sink    atomic.Uint64
}

func (s *slowVersionStore) TodoListSourceVersion(context.Context) (string, error) {
	s.calls.Add(1)
	if s.rounds > 0 {
		s.sink.Add(spinHashWork(s.rounds))
	}
	return s.version, nil
}

func spinHashWork(rounds int) uint64 {
	var buf [32]byte
	for i := range rounds {
		buf[0] = byte(i)
		buf = sha256.Sum256(buf[:])
	}
	return uint64(buf[0])
}

// BenchmarkProjectionConcurrentReadHit measures concurrent warm cache hits under a realistic
// source-version check latency. Popping the kept entry before running validation forces sibling
// readers to miss the cache and execute redundant builds.
func BenchmarkProjectionConcurrentReadHit(b *testing.B) {
	store := &slowVersionStore{version: "100", rounds: 200}
	src := NewSource(store, false, time.Now, func() Version { return NewVersion(10, 2, 5, "") })
	var cache Projection[string]
	var builds atomic.Int64
	build := func(ctx context.Context) (string, error) {
		builds.Add(1)
		store.sink.Add(spinHashWork(500))
		return "projected-snapshot", nil
	}
	if _, err := cache.Read(context.Background(), src, "open", build); err != nil {
		b.Fatal(err)
	}
	builds.Store(0)
	store.calls.Store(0)

	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			got, err := cache.Read(context.Background(), src, "open", build)
			if err != nil || got != "projected-snapshot" {
				b.Fatalf("Read = (%q, %v)", got, err)
			}
		}
	})
	b.StopTimer()
	b.ReportMetric(float64(builds.Load())/float64(b.N), "builds/op")
	b.ReportMetric(float64(store.calls.Load())/float64(b.N), "ver_reads/op")
}

// BenchmarkSourceServeConcurrentWarm304 measures concurrent conditional 304 reads against
// FlightCache. Holding the per-key exclusive flight slot across validation serializes readers.
func BenchmarkSourceServeConcurrentWarm304(b *testing.B) {
	store := &slowVersionStore{version: "100", rounds: 200}
	src := NewSource(store, false, time.Now, func() Version { return NewVersion(10, 2, 5, "") })
	var fc FlightCache[string]
	var builds atomic.Int64
	build := func(w http.ResponseWriter, _ context.Context) {
		builds.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"todos":[],"counts":{}}`))
	}
	warmW := httptest.NewRecorder()
	warmR := httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil)
	peek := func() *Reply { return fc.Peek("default") }
	begin := func(ctx context.Context) (*Reply, func(*Reply)) { return fc.Begin(ctx, "default") }
	src.ServeWithPeek(warmW, warmR, "full", true, fc.Stats(), func(string, ...any) {}, peek, begin, build)
	etag := warmW.Header().Get("ETag")
	if warmW.Code != http.StatusOK || etag == "" {
		b.Fatalf("warm = (%d, %q)", warmW.Code, etag)
	}
	builds.Store(0)
	store.calls.Store(0)

	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil)
			req.Header.Set("If-None-Match", etag)
			w := httptest.NewRecorder()
			src.ServeWithPeek(w, req, "full", true, fc.Stats(), func(string, ...any) {}, peek, begin, build)
			if w.Code != http.StatusNotModified {
				b.Fatalf("status = %d, want 304", w.Code)
			}
		}
	})
	b.StopTimer()
	b.ReportMetric(float64(builds.Load())/float64(b.N), "builds/op")
	b.ReportMetric(float64(store.calls.Load())/float64(b.N), "ver_reads/op")
}
