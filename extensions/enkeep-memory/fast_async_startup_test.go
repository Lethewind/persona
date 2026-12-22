package main

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestStartupRunFastAsync_DoesNotBlockDaily(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 20, 4, 0, 0, 0, time.UTC)
	cfg := curate.Defaults()
	cfg.BackfillDays = 0
	cfg.FastMinutes = 10
	cfg.DailyAt = "03:30"
	cfg.WeeklyAt = ""

	a := newApp()
	a.c = &curate.Curator{St: st, Cfg: cfg, Loc: time.UTC, Now: func() time.Time { return now }, Live: &curate.Live{}}
	a.fastStartupDelay = 150 * time.Millisecond
	a.fastRunTimeout = 5 * time.Second

	dailyStarted := make(chan time.Time, 1)
	a.startPassForTest = func(_ context.Context, kind, _ string) bool {
		if kind == "daily" {
			dailyStarted <- time.Now()
		}
		return true
	}
	fastStarted := make(chan time.Time, 1)
	fastReturned := make(chan struct{})
	a.fastRun = func(ctx context.Context) error {
		fastStarted <- time.Now()
		<-ctx.Done()
		close(fastReturned)
		return ctx.Err()
	}

	t0 := time.Now()
	a.tick(context.Background())
	select {
	case at := <-dailyStarted:
		if at.Sub(t0) >= 500*time.Millisecond {
			t.Fatalf("daily start took %s, want under 500ms", at.Sub(t0))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("first tick did not start daily")
	}

	select {
	case startedAt := <-fastStarted:
		if startedAt.Sub(t0) < a.fastStartupDelay-40*time.Millisecond {
			t.Fatalf("fast started after %s, want the startup yield of %s", startedAt.Sub(t0), a.fastStartupDelay)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("delayed fast path did not start")
	}

	closeDone := make(chan struct{})
	go func() {
		a.Close()
		close(closeDone)
	}()
	select {
	case <-closeDone:
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not finish within the graceful-stop budget")
	}
	select {
	case <-fastReturned:
	default:
		t.Fatal("fast goroutine had not returned when Close finished")
	}
	waited := make(chan struct{})
	go func() {
		a.fastWG.Wait()
		close(waited)
	}()
	select {
	case <-waited:
	case <-time.After(100 * time.Millisecond):
		t.Fatal("fastWG still busy after Close")
	}
}

func newFastLifecycleApp(t *testing.T) *app {
	t.Helper()
	a := newApp()
	a.c = &curate.Curator{}
	a.fastRunTimeout = 5 * time.Second
	t.Cleanup(a.Close)
	return a
}

func waitFastWG(t *testing.T, a *app) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		a.fastWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("fastWG did not finish")
	}
}

func TestStartupFastSingleFlightTimeoutAndDrain(t *testing.T) {
	t.Run("singleflight", func(t *testing.T) {
		a := newFastLifecycleApp(t)
		started := make(chan struct{}, 2)
		a.fastRun = func(ctx context.Context) error {
			started <- struct{}{}
			<-ctx.Done()
			return ctx.Err()
		}
		a.scheduleFast(context.Background(), 0)
		a.scheduleFast(context.Background(), 0)
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("fast did not start")
		}
		select {
		case <-started:
			t.Fatal("second fast run started despite single-flight guard")
		case <-time.After(100 * time.Millisecond):
		}
		a.Close()
		waitFastWG(t, a)
	})

	t.Run("timeout", func(t *testing.T) {
		a := newFastLifecycleApp(t)
		a.fastRunTimeout = 50 * time.Millisecond
		a.fastRun = func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		}
		t0 := time.Now()
		a.scheduleFast(context.Background(), 0)
		waitFastWG(t, a)
		if elapsed := time.Since(t0); elapsed > 2*time.Second {
			t.Fatalf("timeout run took %s", elapsed)
		}
		a.mu.Lock()
		running := a.fastRunning
		a.mu.Unlock()
		if running {
			t.Fatal("fastRunning stayed true after timeout")
		}
	})

	t.Run("drain", func(t *testing.T) {
		a := newFastLifecycleApp(t)
		started := make(chan struct{})
		a.fastRun = func(ctx context.Context) error {
			close(started)
			<-ctx.Done()
			return ctx.Err()
		}
		a.scheduleFast(context.Background(), 0)
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("fast did not start")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		drained, err := a.DrainBackground(ctx)
		if err != nil || !drained {
			t.Fatalf("DrainBackground = %v, %v", drained, err)
		}
		waitFastWG(t, a)
	})
}

type fastCancelBlockingModel struct {
	inner   model.Model
	started chan struct{}
	once    sync.Once
}

func (m *fastCancelBlockingModel) Complete(ctx context.Context, r model.Request) (model.Response, error) {
	if r.Step == "daily" {
		m.once.Do(func() { close(m.started) })
		<-ctx.Done()
		return model.Response{}, ctx.Err()
	}
	return m.inner.Complete(ctx, r)
}

func TestRunFastCancelDoesNotAdvanceCursorOrSave(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	day := "2026-12-04"
	now := time.Date(2026, 12, 4, 4, 15, 0, 0, time.UTC)
	src := makeV07PR4AppFixture(t, "persona-fast-cancel", "Routine Chat", day,
		"- 04:00 "+norm.Me+": I already told you to water the synthetic ferns at dusk.",
	)
	inner := &v07PR4AppMockModel{}
	mdl := &fastCancelBlockingModel{inner: inner, started: make(chan struct{})}
	cfg := curate.Defaults()
	cfg.BackfillDays = 0
	cfg.DailyAt = ""
	cfg.WeeklyAt = ""
	a := newApp()
	a.c = &curate.Curator{Src: src, Model: mdl, St: st, Cfg: cfg, Loc: time.UTC,
		Now: func() time.Time { return now }, Live: &curate.Live{}}
	t.Cleanup(a.Close)

	beforeSaves := st.StateSaveCount()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := a.c.RunFast(ctx)
		done <- err
	}()
	select {
	case <-mdl.started:
	case <-time.After(10 * time.Second):
		cancel()
		t.Fatal("RunFast did not reach the digest call")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("RunFast error = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RunFast did not stop after cancellation")
	}
	if got := st.StateSaveCount(); got != beforeSaves {
		t.Fatalf("state saves after canceled RunFast = %d, want 0", got-beforeSaves)
	}
	seen, _ := st.FastSeenOverlay()
	for key := range seen {
		if strings.Contains(key, "persona-fast-cancel") {
			t.Fatalf("canceled unit cursor advanced: %q=%d", key, seen[key])
		}
	}
}
