package db

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nwverse/persona/server/internal/bgjobwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestSupervisedJobsEpochAndUniqueSource(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	now := time.Now().UTC()
	lease, err := d.AcquireManagerWriterLease(ctx, "writer", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	d.SetWriterLease(lease)
	j := bgjobwire.Job{ID: "first", SupervisorID: "alpha", Enabled: true, ProbeKind: "builtin", ProbeTarget: "kb_history", ProbeSpec: bgjobwire.ProbeSpec{Source: "demo"}, DedupKey: "builtin|kb_history||demo|", PollIntervalSec: 60, StepTimeoutSec: 900, MaxRestSec: 86400, EscalateAfterSec: 1800, NextPollAt: now, CreatedAt: now, UpdatedAt: now, ObservedState: "unknown", AlertState: "healthy"}
	if err = d.SaveSupervisedJob(ctx, j); err != nil {
		t.Fatal(err)
	}
	if jobs, err := d.SupervisorJobs(ctx, "beta"); err != nil || len(jobs) != 0 {
		t.Fatal("cross-supervisor inventory", jobs, err)
	}
	if jobs, err := d.SupervisorJobs(ctx, "alpha"); err != nil || len(jobs) != 1 || jobs[0].ID != j.ID {
		t.Fatal("lost job", jobs, err)
	}
	other := j
	other.ID, other.SupervisorID = "second", "beta"
	if err = d.SaveSupervisedJob(ctx, other); err == nil {
		t.Fatal("duplicate source across supervisors")
	}
	jobs, err := d.DueSupervisedJobs(ctx, now.Add(time.Second), "demo")
	if err != nil || len(jobs) != 1 || jobs[0].Revision != 1 {
		t.Fatalf("%+v %v", jobs, err)
	}
	j = jobs[0]
	j.ObservedState = "completed"
	j.CompletedNotifiedAt = &now
	if err = d.SaveSupervisedJob(ctx, j); err != nil {
		t.Fatal(err)
	}
	if err = d.SaveSupervisedJob(ctx, j); !errors.Is(err, ErrJobChanged) {
		t.Fatal(err)
	}
	if err = d.SaveSupervisedJob(ctx, other); err != nil {
		t.Fatal(err)
	}
	ext := other
	ext.ID, ext.ProbeKind, ext.ProbeTarget, ext.ProbeSpec, ext.DedupKey = "ext", "extension_rpc", "demo", bgjobwire.ProbeSpec{JobKey: "one"}, "extension_rpc|demo|one||"
	ext.NextPollAt = now.Add(time.Hour)
	if err = d.SaveSupervisedJob(ctx, ext); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"other", "demo"} {
		if err = d.WakeSupervisedJobs(ctx, bgjobwire.JobHint{ExtensionID: wireids.ExtensionID(id), JobKey: "one"}); err != nil {
			t.Fatal(err)
		}
		got, err := d.SupervisedJob(ctx, ext.ID)
		if err != nil || got.ObservedState != "unknown" || got.NextPollAt.After(time.Now().Add(time.Minute)) != (id == "other") {
			t.Fatal(got, err)
		}
	}
	if _, err = connectTestDB(t).TakeoverManagerWriterLease(ctx, "next", time.Minute); err != nil {
		t.Fatal(err)
	}
	if err = d.SaveSupervisedJob(ctx, other); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatal(err)
	}
}

func openSupervisedJobsDB(t *testing.T) *DB {
	t.Helper()
	if os.Getenv("PERSONA_TEST_DATABASE_URL") == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	d := open(t)
	ctx := t.Context()
	lease, err := d.AcquireManagerWriterLease(ctx, "supervised-jobs-test", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	d.SetWriterLease(lease)
	return d
}

func historyJobForTest(id, source, dedup string, now time.Time) bgjobwire.Job {
	return bgjobwire.Job{
		ID: bgjobwire.JobID(id), SupervisorID: "supervisor", Title: "Synthetic history source",
		ProbeKind: "builtin", ProbeTarget: "kb_history", ProbeSpec: bgjobwire.ProbeSpec{Source: source},
		PollIntervalSec: 60, StepTimeoutSec: 900, MaxRestSec: 86400, EscalateAfterSec: 1800,
		RequireCursorMove: true, Enabled: true, DedupKey: dedup, ObservedState: bgjobwire.StateUnknown,
		AlertState: "healthy", NextPollAt: now, CreatedAt: now, UpdatedAt: now,
	}
}

func TestSupervisedJobManagementAndStoppedAtRoundTrip(t *testing.T) {
	d := openSupervisedJobsDB(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	stoppedAt := now.Add(-5 * time.Minute)
	j := historyJobForTest("managed-stop", "source-a", "builtin|kb_history||source-a|", now)
	j.StoppedAt = &stoppedAt
	j.ManagementMode = "managed"
	j.ConfigRevision = "synthetic-revision-7"
	j.ReconcileSuspended = true
	j.OwnerBinding = "explicit-supervisor"
	if err := d.SaveSupervisedJob(ctx, j); err != nil {
		t.Fatal(err)
	}
	got, err := d.SupervisedJob(ctx, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.StoppedAt == nil || !got.StoppedAt.Equal(stoppedAt) {
		t.Fatalf("stopped_at = %v, want %v", got.StoppedAt, stoppedAt)
	}
	if got.ManagementMode != "managed" || got.ConfigRevision != "synthetic-revision-7" ||
		!got.ReconcileSuspended || got.OwnerBinding != "explicit-supervisor" {
		t.Fatalf("management metadata did not round-trip: %+v", got)
	}

	got.ObservedState = bgjobwire.StateRunning
	got.StoppedAt = nil
	got.ReconcileSuspended = false
	got.OwnerBinding = ""
	if err := d.SaveSupervisedJob(ctx, got); err != nil {
		t.Fatal(err)
	}
	updated, err := d.SupervisedJob(ctx, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.StoppedAt != nil || updated.ReconcileSuspended || updated.OwnerBinding != "" {
		t.Fatalf("recovery/update did not persist: %+v", updated)
	}
	if updated.Revision != 2 {
		t.Fatalf("revision = %d, want 2", updated.Revision)
	}
}

func TestHistorySupervisedJobsIncludesDisabledAndCompletedAndUniqueActiveIdentity(t *testing.T) {
	d := openSupervisedJobsDB(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	dedup := "builtin|kb_history||source-b|"
	active := historyJobForTest("active", "source-b", dedup, now)
	active.ObservedState = bgjobwire.StateFailed
	disabled := historyJobForTest("disabled", "source-b", dedup, now)
	disabled.Enabled = false
	disabled.ObservedState = bgjobwire.StatePaused
	completed := historyJobForTest("completed", "source-b", dedup, now)
	completed.ObservedState = bgjobwire.StateCompleted
	for _, j := range []bgjobwire.Job{active, disabled, completed} {
		if err := d.SaveSupervisedJob(ctx, j); err != nil {
			t.Fatalf("save %s: %v", j.ID, err)
		}
	}
	jobs, err := d.HistorySupervisedJobs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 3 {
		t.Fatalf("history inventory returned %d rows, want active+disabled+completed: %+v", len(jobs), jobs)
	}

	duplicate := historyJobForTest("duplicate-active", "source-b", dedup, now)
	duplicate.ObservedState = bgjobwire.StateFailed
	err = d.SaveSupervisedJob(ctx, duplicate)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		t.Fatalf("second enabled incomplete identity should hit the partial unique index: %v", err)
	}
}

func TestSupervisedJobLatestReasonRoundTripAndMatterHealth(t *testing.T) {
	d := openSupervisedJobsDB(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	j := historyJobForTest("latest-reason", "source-latest", "builtin|kb_history||source-latest|", now)
	j.AlertState = "stalled"
	j.ReasonCode = "stalled"
	j.LatestReasonCode = "extension_unavailable"
	if err := d.SaveSupervisedJob(ctx, j); err != nil {
		t.Fatal(err)
	}
	got, err := d.SupervisedJob(ctx, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.LatestReasonCode != "extension_unavailable" || got.ReasonCode != "stalled" {
		t.Fatalf("initial reasons did not round-trip: episode=%q latest=%q", got.ReasonCode, got.LatestReasonCode)
	}
	got.LatestReasonCode = "driver_self_stop:asked"
	if err := d.SaveSupervisedJob(ctx, got); err != nil {
		t.Fatal(err)
	}
	updated, err := d.SupervisedJob(ctx, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.LatestReasonCode != "driver_self_stop:asked" || updated.ReasonCode != "stalled" {
		t.Fatalf("updated reasons: episode=%q latest=%q", updated.ReasonCode, updated.LatestReasonCode)
	}
	health, err := d.MatterHealth(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range health {
		if row.Kind == "job" && row.ID == string(j.ID) {
			if row.Reason != updated.LatestReasonCode {
				t.Fatalf("MatterHealth reason=%q, want latest diagnostic %q", row.Reason, updated.LatestReasonCode)
			}
			return
		}
	}
	t.Fatalf("job %q missing from MatterHealth: %+v", j.ID, health)
}

func TestSupervisedJobsQueryFiltersOwnerAndDueSource(t *testing.T) {
	d := openSupervisedJobsDB(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	j := historyJobForTest("owner-query", "source-c", "builtin|kb_history||source-c|", now)
	j.SupervisorID = "owner-a"
	if err := d.SaveSupervisedJob(ctx, j); err != nil {
		t.Fatal(err)
	}
	if rows, err := d.SupervisorJobs(ctx, "owner-a"); err != nil || len(rows) != 1 {
		t.Fatalf("owner query: rows=%+v err=%v", rows, err)
	}
	if rows, err := d.SupervisorJobs(ctx, "owner-b"); err != nil || len(rows) != 0 {
		t.Fatalf("cross-owner query: rows=%+v err=%v", rows, err)
	}
	due, err := d.DueSupervisedJobs(ctx, now.Add(time.Second), "source-c")
	if err != nil || len(due) != 1 || due[0].ID != j.ID {
		t.Fatalf("source due query: rows=%+v err=%v", due, err)
	}
}
