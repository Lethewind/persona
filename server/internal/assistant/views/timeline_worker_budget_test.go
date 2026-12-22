package views

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestTimelineWorkerBudget(t *testing.T) {
	if timelineImportanceCallTimeout != time.Minute || timelineImportanceMaxRetries != 2 || timelineImportanceJobTimeout != 4*time.Minute {
		t.Fatal("unexpected timeline budgets")
	}
	synctest.Test(t, func(t *testing.T) {
		c, h, s := timelineProbe(t, 9)
		job := timelineImportanceJob{machine: "m", session: "s", backfill: true}
		start := time.Now()
		entered := make(chan struct{})
		s.write = func(ctx context.Context) error {
			if s.writes != 1 {
				return nil
			}
			close(entered)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(13 * time.Minute):
				return errors.New("watchdog")
			}
		}
		c.enqueueTimelineImportanceJob(job)
		<-entered
		c.enqueueTimelineImportanceJob(job)
		c.WaitTimelineImportance()
		elapsed := time.Since(start)
		b := &c.timelineImportanceWorkers
		t.Logf("worker elapsed=%v calls=%d attempts=%d committed=%d slots=%d", elapsed, h.calls, s.writes, s.rows, len(b.sem))
		if elapsed != timelineImportanceJobTimeout || h.calls != 3 || s.writes != 3 || s.rows != 9 || len(b.sem) != 0 || b.isRunning(job.machine, job.session) {
			t.Fatal("blocked write outlived worker budget or pending job was lost")
		}
	})
}

func TestTimelineWorkerStopDuringWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, h, s := timelineProbe(t, 9)
		life, stop := context.WithCancel(context.Background())
		defer stop()
		h.life = life
		entered := make(chan struct{})
		s.write = func(ctx context.Context) error {
			close(entered)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(3 * time.Minute):
				return errors.New("write did not see shutdown")
			}
		}
		job := timelineImportanceJob{machine: "m", session: "s", backfill: true}
		start := time.Now()
		c.enqueueTimelineImportanceJob(job)
		<-entered
		stop()
		c.WaitTimelineImportance()
		b := &c.timelineImportanceWorkers
		if time.Since(start) != 0 || h.calls != 1 || s.writes != 1 || s.rows != 0 || len(b.sem) != 0 || b.isRunning(job.machine, job.session) {
			t.Fatalf("shutdown elapsed=%v calls=%d writes=%d rows=%d slots=%d", time.Since(start), h.calls, s.writes, s.rows, len(b.sem))
		}
	})
}

func TestTimelineProbeLateCallSuccess(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, h, s := timelineProbe(t, 1)
		h.hook = func(ctx context.Context) error {
			<-ctx.Done()
			return nil
		}
		start := time.Now()
		c.executeTimelineImportanceJob(context.Background(), timelineImportanceJob{machine: "m", session: "s"})
		t.Logf("expired replies elapsed=%v calls=%d writes=%d rows=%d", time.Since(start), h.calls, s.writes, s.rows)
		if h.calls != 3 || time.Since(start) != 3*time.Minute || s.writes != 0 || s.rows != 0 {
			t.Fatalf("expired replies elapsed=%v calls=%d writes=%d", time.Since(start), h.calls, s.writes)
		}
	})
}

func TestTimelineProbePruneBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, h, s := timelineProbe(t, 1)
		s.prune = func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		}
		start := time.Now()
		c.executeTimelineImportanceJob(context.Background(), timelineImportanceJob{machine: "m", session: "s"})
		if time.Since(start) != 10*time.Second || h.calls != 1 || s.rows != 1 {
			t.Fatalf("prune elapsed=%v calls=%d rows=%d", time.Since(start), h.calls, s.rows)
		}
	})
}
