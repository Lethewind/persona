package todolist

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type atomicVersionStore struct {
	ver atomic.Int64
}

func (s *atomicVersionStore) TodoListSourceVersion(context.Context) (string, error) {
	return strconv.FormatInt(s.ver.Load(), 10), nil
}

// TestSourceServeWithPeekWarm304DoesNotBlockOnConcurrentBuild verifies that ServeWithPeek serves
// warm conditional 304 responses immediately on a read lock while another key is blocked inside build,
// and immediately invalidates when TodoListSourceVersion advances.
func TestSourceServeWithPeekWarm304DoesNotBlockOnConcurrentBuild(t *testing.T) {
	st := &atomicVersionStore{}
	st.ver.Store(1)
	src := NewSource(st, false, time.Now, func() Version { return NewVersion(1, 1, 1, "") })
	var fc FlightCache[string]

	serve := func(w http.ResponseWriter, r *http.Request, key string, build func(http.ResponseWriter, context.Context)) {
		peek := func() *Reply { return fc.Peek(key) }
		begin := func(ctx context.Context) (*Reply, func(*Reply)) { return fc.Begin(ctx, key) }
		src.ServeWithPeek(w, r, "full", true, fc.Stats(), func(string, ...any) {}, peek, begin, build)
	}

	// 1. Warm key "warm" and grab its ETag.
	warmRec := httptest.NewRecorder()
	serve(warmRec, httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil), "warm", func(w http.ResponseWriter, _ context.Context) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"todos":["warm"]}`))
	})
	if warmRec.Code != http.StatusOK {
		t.Fatalf("warm status = %d, want 200", warmRec.Code)
	}
	etag := warmRec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("missing ETag on warm response")
	}

	// 2. Start a slow/blocked build on a different key "slow".
	entered := make(chan struct{})
	release := make(chan struct{})
	slowDone := make(chan int, 1)
	go func() {
		rec := httptest.NewRecorder()
		serve(rec, httptest.NewRequest(http.MethodGet, "/api/v1/todos?closed_limit=50", nil), "slow", func(w http.ResponseWriter, _ context.Context) {
			close(entered)
			<-release
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"todos":["slow"]}`))
		})
		slowDone <- rec.Code
	}()
	<-entered

	// 3. Concurrent 304 checks on "warm" must succeed immediately without waiting for "slow".
	const readers = 8
	var wg sync.WaitGroup
	var builds atomic.Int32
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range readers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				req := httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil)
				req.Header.Set("If-None-Match", etag)
				rec := httptest.NewRecorder()
				serve(rec, req, "warm", func(w http.ResponseWriter, _ context.Context) {
					builds.Add(1)
					w.WriteHeader(http.StatusOK)
				})
				if rec.Code != http.StatusNotModified {
					t.Errorf("warm 304 status = %d, want 304", rec.Code)
				}
			}()
		}
		wg.Wait()
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("warm 304 blocked behind concurrent build on another key")
	}
	if builds.Load() != 0 {
		t.Fatalf("warm 304 invoked build %d times, want 0", builds.Load())
	}

	close(release)
	if code := <-slowDone; code != http.StatusOK {
		t.Fatalf("slow build status = %d, want 200", code)
	}

	// 4. Bumping TodoListSourceVersion must immediately invalidate the peek fast path and rebuild 200.
	st.ver.Store(2)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil)
	req.Header.Set("If-None-Match", etag)
	rec := httptest.NewRecorder()
	serve(rec, req, "warm", func(w http.ResponseWriter, _ context.Context) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"todos":["v2"]}`))
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("post-version-bump status = %d, want 200", rec.Code)
	}
}
