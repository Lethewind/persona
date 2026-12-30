package sessioncache

import (
	"context"
	"testing"
	"testing/synctest"
)

func TestBacklogWorkersReplaceAndJoin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var w BacklogWorkers
		key := [2]string{"machine", "session"}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		release := make(chan struct{})
		first, second := make(chan struct{}), make(chan struct{})
		watch := func() {}
		w.Start(ctx, key, watch, func(sub context.Context) {
			<-sub.Done()
			close(first)
			<-release
		})
		synctest.Wait()
		w.Start(ctx, key, watch, func(sub context.Context) {
			<-sub.Done()
			close(second)
		})
		synctest.Wait()
		<-first
		close(release)
		synctest.Wait()
		select {
		case <-second:
			t.Fatal("old delivery canceled its replacement")
		default:
		}
		w.Cancel(key)
		w.Wait()
		<-second

		pending := make(chan struct{})
		w.Start(ctx, key, watch, func(sub context.Context) {
			<-sub.Done()
			<-pending
		})
		synctest.Wait()
		cancel()
		done := make(chan struct{})
		go func() { w.Wait(); close(done) }()
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("socket returned before delivery stopped")
		default:
		}
		close(pending)
		<-done
	})
}

func TestBacklogWorkersCancelWhileWatching(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var w BacklogWorkers
		key := [2]string{"machine", "session"}
		ready := make(chan struct{})
		w.Start(t.Context(), key, func() { <-ready }, func(context.Context) { t.Error("fetched an unsubscribed page") })
		synctest.Wait()
		w.Cancel(key)
		w.Wait()
		close(ready)
	})
}

func TestBacklogStopsCanceledPageAndChunks(t *testing.T) {
	var c Cache
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c.RunBacklog(ctx, NewKey("m", "s"), NewSession(true, false, false, 1), "s", 1, false, false, false, 5, BacklogRetryPolicy{}, NewBacklogCallbacks(
		func(context.Context, map[string]any, *Page) error { cancel(); return context.Canceled },
		func(Page, bool, bool) bool { t.Error("delivered canceled page"); return false },
		func(int, error) { t.Error("sent an error after unsubscribe") },
	))
	if ctx.Err() == nil {
		t.Fatal("missing fetch")
	}
	chunks, stop := context.WithCancel(t.Context())
	defer stop()
	count := 0
	QueueBacklog(chunks, [][]byte{{1}, {2}}, func([]byte) bool {
		count++
		stop()
		return true
	})
	if count != 1 {
		t.Fatalf("queued %d chunks", count)
	}
}
