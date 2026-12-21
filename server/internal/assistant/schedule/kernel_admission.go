package schedule

import (
	"context"
	"errors"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/db"
)

var errDispatchSuperseded = errors.New("scheduled dispatch claim superseded")

type admissionStore interface {
	SettingWithRevision(context.Context, string, any) (int64, bool, error)
	CompareSettingsRevisions(context.Context, map[string]int64, map[string]any) (map[string]int64, bool, error)
}

func writerEpoch(store scheduledrun.Store) int64 {
	if bound, ok := store.(interface{ WriterLease() *db.ManagerWriterLease }); ok {
		if lease := bound.WriterLease(); lease != nil {
			return lease.Epoch
		}
	}
	return 0
}

func (sc *Schedule) verifyDispatch(ctx context.Context, store scheduledrun.Store, dispatch *scheduledDispatchTracker) error {
	if sc.writerEpoch != writerEpoch(store) {
		return db.ErrWriterLeaseLost
	}
	cas, ok := store.(admissionStore)
	if !ok {
		return ctx.Err()
	}
	expected := map[string]int64{TasksKey: sc.tasksRev}
	if dispatch.waitID != "" {
		var doc DelayedWaitDoc
		revision, _, err := cas.SettingWithRevision(ctx, DelayedWaitsKey, &doc)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(doc.Waits, func(wait DelayedWait) bool {
			return wait.ID == dispatch.waitID && wait.Claim == dispatch.token && !wait.Unknown && wait.Dispatch != nil && wait.Dispatch.RunID == ""
		}) {
			return errDispatchSuperseded
		}
		expected[DelayedWaitsKey] = revision
	}
	_, valid, err := cas.CompareSettingsRevisions(ctx, expected, nil)
	if err != nil {
		return err
	}
	if sc.writerEpoch != writerEpoch(store) {
		return db.ErrWriterLeaseLost
	}
	if !valid {
		sc.Loaded = false
		return ErrScheduleCASConflict
	}
	return ctx.Err()
}

func (sc *Schedule) commitDue(ctx context.Context, store admissionStore, batch dueBatch, pending []DelayedWait) error {
	var doc DelayedWaitDoc
	revision, _, err := store.SettingWithRevision(ctx, DelayedWaitsKey, &doc)
	if err != nil {
		return err
	}
	doc.Revision++
	doc.Waits = append(doc.Waits, pending...)
	dropEditedTaskGrants(sc.Tasks, batch.tasks)
	expected := map[string]int64{TasksKey: sc.tasksRev, DelayedWaitsKey: revision}
	values := map[string]any{TasksKey: batch.tasks, DelayedWaitsKey: doc}
	var runs []ScheduleRun
	if len(batch.ownerSkips) != 0 {
		runs = trimRuns(append(slices.Clone(sc.Runs), batch.ownerSkips...), batch.tasks)
		expected[RunsKey], values[RunsKey] = sc.runsRev, runs
	}
	revs, saved, err := store.CompareSettingsRevisions(ctx, expected, values)
	if err != nil {
		return err
	}
	if !saved {
		sc.Loaded = false
		return ErrScheduleCASConflict
	}
	sc.tasksRev = revs[TasksKey]
	sc.acceptTasks(batch.tasks)
	if runs != nil {
		sc.Runs, sc.persistedRuns, sc.persistedRunsLoaded, sc.runsRev = runs, cloneRuns(runs), true, revs[RunsKey]
	}
	return nil
}
