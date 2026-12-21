package schedule

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// The schedule's half of the settings compare-and-swap (shared.go copies the helpers it shares with the relay's half,
// which the root's state_cas.go keeps; mergeJSONObject and settingBatchRevisionCAS, which only the schedule uses, are
// here): the tasks, the run history and the failure notices are saved by row revision, and a conflict re-reads the
// row and replays only what this writer changed.

var ErrScheduleCASConflict = errors.New("schedule update kept conflicting")

// settingBatchRevisionCAS extends settingRevisionCAS with atomic multi-key revision-checked writes.
type settingBatchRevisionCAS interface {
	settingRevisionCAS
	CompareSettingsRevisions(ctx context.Context, expected map[string]int64, values map[string]any) (map[string]int64, bool, error)
}

func (c *Component) verifyDispatchLocked(ctx context.Context, dispatch *scheduledDispatchTracker) error {
	c.delayedMu.Lock()
	defer c.delayedMu.Unlock()
	return c.sched.verifyDispatch(ctx, c.store(), dispatch)
}

func (c *Component) admitDueLocked(ctx context.Context, sc *Schedule, batch dueBatch, now time.Time) ([]DelayedWait, error) {
	store := c.store()
	if sc.writerEpoch != writerEpoch(store) {
		return nil, db.ErrWriterLeaseLost
	}
	if len(batch.due) == 0 || store == nil {
		return nil, c.SaveScheduleLocked(sc, batch.tasks, batch.ownerSkips)
	}
	ready := c.scheduleNow().UTC()
	pending := make([]DelayedWait, len(batch.due))
	for index, item := range batch.due {
		pending[index] = NewScheduledDispatchWait(item.t, item.due, now, ready)
		pending[index].Dispatch.RunManual = item.manual
	}
	if cas, ok := store.(admissionStore); ok {
		writeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		c.delayedMu.Lock()
		err := sc.commitDue(writeCtx, cas, batch, pending)
		c.delayedMu.Unlock()
		if err != nil {
			c.host.ObserveStoreWriteErr(err)
		}
		return pending, err
	}
	if err := c.PersistScheduledDispatches(ctx, pending); err != nil {
		return nil, err
	}
	if err := c.SaveScheduleLocked(sc, batch.tasks, batch.ownerSkips); err != nil {
		if cleanupErr := c.cancelUnclaimedScheduledDispatches(context.Background(), pending); cleanupErr != nil {
			c.logf("clean up uncommitted scheduled dispatches: %v", cleanupErr)
		}
		return nil, err
	}
	return pending, nil
}

func cloneSlice[T any](in []T) []T {
	if in == nil {
		return []T{}
	}
	if out := cloneViaJSON(in); out != nil {
		return out
	}
	return []T{}
}

func cloneTasks(in []Task) []Task              { return cloneSlice(in) }
func cloneRuns(in []ScheduleRun) []ScheduleRun { return cloneSlice(in) }
func cloneFailureNoticeBook(in failureNoticeBook) failureNoticeBook {
	out := cloneViaJSON(in)
	out.init()
	return out
}

// mergeTasksDelta replays the diff (base -> target) onto fresh without clobbering unrelated tasks
// added, edited, or deleted by another writer.
func mergeTasksDelta(base, target, fresh []Task) []Task {
	baseByID := make(map[string]Task, len(base))
	for _, t := range base {
		baseByID[t.ID] = t
	}
	targetByID := make(map[string]Task, len(target))
	for _, t := range target {
		targetByID[t.ID] = t
	}
	deleted := map[string]bool{}
	for id := range baseByID {
		if _, ok := targetByID[id]; !ok {
			deleted[id] = true
		}
	}
	out := make([]Task, 0, len(fresh)+len(target))
	seen := make(map[string]bool, len(fresh)+len(target))
	for _, ft := range fresh {
		if deleted[ft.ID] {
			continue
		}
		seen[ft.ID] = true
		bt, hadBase := baseByID[ft.ID]
		tt, hasTarget := targetByID[ft.ID]
		switch {
		case hasTarget && hadBase && !settingJSONEqual(bt, tt):
			if settingJSONEqual(bt, ft) {
				out = append(out, tt)
			} else {
				merged := scheduledrun.MergeJSONObject(bt, tt, ft)
				// Never regress LastRun/status markers backwards if another writer already recorded a newer run.
				if ft.LastRun.After(merged.LastRun) || ft.StatusRun.Equal(merged.StatusRun) && phaseOvertaken(bt.LastPhase, tt.LastPhase, ft.LastPhase) {
					merged.LastRun, merged.StatusRun, merged.LastStatus, merged.LastPhase, merged.LastError = ft.LastRun, ft.StatusRun, ft.LastStatus, ft.LastPhase, ft.LastError
					if ft.LastSessionID != "" {
						merged.LastSessionID = ft.LastSessionID
					}
				}
				out = append(out, merged)
			}
		case hasTarget && !hadBase:
			out = append(out, tt)
		default:
			out = append(out, ft)
		}
	}
	for _, tt := range target {
		if _, hadBase := baseByID[tt.ID]; !hadBase && !seen[tt.ID] {
			out = append(out, tt)
			seen[tt.ID] = true
		}
	}
	return out
}

// isSettledSuccessRun reports whether r is a confirmed non-quiet successful run eligible for a detached summary.
func isSettledSuccessRun(r ScheduleRun) bool {
	return r.Status == RunOK && !r.Quiet && (r.Phase == assistantwire.ScheduleSucceeded ||
		(r.Phase == "" && !r.ConditionSkipped && !r.OwnerSkipped && !r.Ended && !r.DeliveryUnknown))
}

func isSummaryOnlyDelta(br, tr ScheduleRun) bool {
	if !isSettledSuccessRun(br) || !isSettledSuccessRun(tr) || strings.TrimSpace(br.Summary) != "" || strings.TrimSpace(tr.Summary) == "" {
		return false
	}
	b, t := br, tr
	b.Summary, t.Summary, b.CompletedAt, t.CompletedAt = "", "", time.Time{}, time.Time{}
	return settingJSONEqual(b, t)
}

func maxRunCompletedAt(runs []ScheduleRun) time.Time {
	var best time.Time
	for _, r := range runs {
		if r.CompletedAt.After(best) {
			best = r.CompletedAt
		}
	}
	return best
}

func mergeRunsDelta(base, target, fresh []ScheduleRun, tasks []Task) []ScheduleRun {
	baseByID := make(map[string]ScheduleRun, len(base))
	for _, r := range base {
		baseByID[r.ID] = r
	}
	targetByID := make(map[string]ScheduleRun, len(target))
	for _, r := range target {
		targetByID[r.ID] = r
	}
	freshMax := maxRunCompletedAt(fresh)
	out := make([]ScheduleRun, 0, len(fresh)+len(target))
	seen := make(map[string]bool, len(fresh)+len(target))
	for _, fr := range fresh {
		seen[fr.ID] = true
		br, hadBase := baseByID[fr.ID]
		tr, hasTarget := targetByID[fr.ID]
		// Merge same-ID unresolved fresh rows even when absent from base (ambiguous initial commit ack loss, R9-08).
		if hasTarget && !hadBase && fr.Phase.Unresolved() && !tr.Phase.Unresolved() {
			br, hadBase = fr, true
		}
		if hasTarget && hadBase && !settingJSONEqual(br, tr) {
			if phaseOvertaken(br.Phase, tr.Phase, fr.Phase) {
				out = append(out, fr)
				continue
			}
			firstSummary := strings.TrimSpace(br.Summary) == "" && strings.TrimSpace(tr.Summary) != "" && strings.TrimSpace(fr.Summary) == ""
			if settingJSONEqual(br, fr) {
				tt := tr
				if (br.CompletedAt.IsZero() || firstSummary) && !tt.CompletedAt.IsZero() {
					tt.CompletedAt = scheduledrun.NextMonotonicTime(tt.CompletedAt, freshMax)
					freshMax = tt.CompletedAt
				}
				out = append(out, tt)
				continue
			}
			if isSummaryOnlyDelta(br, tr) && (!isSettledSuccessRun(fr) || strings.TrimSpace(fr.Summary) != "") {
				out = append(out, fr)
				continue
			}
			merged := scheduledrun.MergeJSONObject(br, tr, fr)
			if firstSummary && !tr.CompletedAt.IsZero() {
				merged.CompletedAt = scheduledrun.NextMonotonicTime(tr.CompletedAt, freshMax)
				freshMax = merged.CompletedAt
			} else if br.CompletedAt.IsZero() && !fr.CompletedAt.IsZero() {
				merged.CompletedAt = fr.CompletedAt
			} else if br.CompletedAt.IsZero() && !merged.CompletedAt.IsZero() {
				merged.CompletedAt = scheduledrun.NextMonotonicTime(merged.CompletedAt, freshMax)
				freshMax = merged.CompletedAt
			}
			if strings.TrimSpace(br.Summary) == "" && strings.TrimSpace(fr.Summary) != "" {
				merged.Summary = fr.Summary
			}
			if fr.Quiet {
				merged.Quiet, merged.QuietRev, merged.QuietAt = true, fr.QuietRev, fr.QuietAt
				if strings.TrimSpace(fr.Summary) != "" {
					merged.Summary = fr.Summary
				}
			}
			merged.ConclusionRelayed = merged.ConclusionRelayed || fr.ConclusionRelayed || tr.ConclusionRelayed
			out = append(out, merged)
			continue
		}
		out = append(out, fr)
	}
	for _, tr := range target {
		if seen[tr.ID] {
			continue
		}
		br, hadBase := baseByID[tr.ID]
		// Preserve both newly added runs and evicted unresolved runs committing their first terminal settlement (B09).
		if !hadBase || (!settingJSONEqual(br, tr) && br.Phase.Unresolved() && !tr.Phase.Unresolved()) {
			tt := tr
			if (!hadBase || br.CompletedAt.IsZero()) && !tt.CompletedAt.IsZero() {
				tt.CompletedAt = scheduledrun.NextMonotonicTime(tt.CompletedAt, freshMax)
				freshMax = tt.CompletedAt
			}
			out = append(out, tt)
			seen[tr.ID] = true
		}
	}
	return trimRuns(out, tasks)
}

func mergeFailureNoticeBookDelta(base, target, fresh failureNoticeBook) failureNoticeBook {
	out := failureNoticeBook{
		Sequences: mergeMapDelta(base.Sequences, target.Sequences, fresh.Sequences),
		Outcomes:  mergeMapDelta(base.Outcomes, target.Outcomes, fresh.Outcomes),
		Settled:   mergeMapDelta(base.Settled, target.Settled, fresh.Settled),
	}
	out.init()
	return out
}

// saveRunsLocked persists sc.Runs using row-revision CAS with conflict re-read and replay when supported.
// Caller must hold sc.Mu.
func (c *Component) saveRunsLocked(ctx context.Context, sc *Schedule) error {
	return c.saveRunsCandidateLocked(ctx, sc, sc.Runs, true)
}

func preserveTransientRunFields(dst, src []ScheduleRun) {
	byID := make(map[string]ScheduleRun, len(src))
	for _, r := range src {
		byID[r.ID] = r
	}
	for i := range dst {
		if prev, ok := byID[dst[i].ID]; ok {
			dst[i].backoffCode, dst[i].emptyAnswer, dst[i].transientAttempt, dst[i].transientRetrying, dst[i].fallbackFrom, dst[i].NoticeOrigin, dst[i].NoticeOriginSet =
				prev.backoffCode, prev.emptyAnswer, prev.transientAttempt, prev.transientRetrying, prev.fallbackFrom, prev.NoticeOrigin, prev.NoticeOriginSet
		}
	}
}

var (
	errRunNotPersisted = errors.New("schedule run not found in persisted history")
	errNoOpRunPatch    = errors.New("schedule run patch already satisfied")
)

func (c *Component) saveSingleRunPatchLocked(ctx context.Context, sc *Schedule, match func(ScheduleRun) bool, patch func(*ScheduleRun)) error {
	return c.saveSingleRunPatchWithRunsLocked(ctx, sc, match, func(r *ScheduleRun, _ []ScheduleRun) { patch(r) })
}

func (c *Component) saveSingleRunUpsertLocked(ctx context.Context, sc *Schedule, fallback ScheduleRun, match func(ScheduleRun) bool, patch func(*ScheduleRun)) error {
	return c.saveSingleRunPatchOrUpsertLocked(ctx, sc, &fallback, match, func(r *ScheduleRun, _ []ScheduleRun) { patch(r) })
}

func (c *Component) saveSingleRunPatchWithRunsLocked(ctx context.Context, sc *Schedule, match func(ScheduleRun) bool, patch func(*ScheduleRun, []ScheduleRun)) error {
	return c.saveSingleRunPatchOrUpsertLocked(ctx, sc, nil, match, patch)
}

func (c *Component) saveSingleRunPatchOrUpsertLocked(ctx context.Context, sc *Schedule, fallback *ScheduleRun, match func(ScheduleRun) bool, patch func(*ScheduleRun, []ScheduleRun)) error {
	if c.host.Store() == nil {
		return nil
	}
	applyTo := func(base []ScheduleRun) ([]ScheduleRun, bool) {
		next := cloneRuns(base)
		if idx := slices.IndexFunc(next, match); idx >= 0 {
			patch(&next[idx], next)
			return next, true
		}
		if fallback == nil {
			return nil, false
		}
		next = append(next, *fallback)
		patch(&next[len(next)-1], next)
		return trimRuns(next, sc.Tasks), true
	}
	src := sc.persistedRuns
	if !sc.persistedRunsLoaded && len(src) == 0 {
		src = sc.Runs
	}
	candidate, ok := applyTo(src)
	if !ok {
		return errRunNotPersisted
	}
	replay := func(fresh []ScheduleRun) ([]ScheduleRun, error) {
		next, found := applyTo(fresh)
		if !found {
			return nil, errRunNotPersisted
		}
		if settingJSONEqual(fresh, next) {
			return nil, errNoOpRunPatch
		}
		return next, nil
	}
	if err := c.saveRunsCandidateReplayLocked(ctx, sc, candidate, false, replay); err != nil {
		return err
	}
	if _, isCAS := c.host.Store().(settingRevisionCAS); !isCAS {
		if i := slices.IndexFunc(sc.Runs, match); i >= 0 {
			patch(&sc.Runs[i], sc.Runs)
		}
	}
	return nil
}

// saveRunsCandidateLocked persists an explicit runs snapshot via CAS. When syncLive is false, sc.persistedRuns
// and sc.runsRev advance and sc.Runs rebases onto the committed snapshot without flushing uncommitted mutations.
func (c *Component) saveRunsCandidateLocked(ctx context.Context, sc *Schedule, target []ScheduleRun, syncLive bool) error {
	return c.saveRunsCandidateReplayLocked(ctx, sc, target, syncLive, nil)
}

func (c *Component) saveRunsCandidateReplayLocked(ctx context.Context, sc *Schedule, target []ScheduleRun, syncLive bool, replay func([]ScheduleRun) ([]ScheduleRun, error)) error {
	st := c.host.Store()
	if st == nil {
		return nil
	}
	cas, ok := st.(settingRevisionCAS)
	if !ok {
		err := st.PutSetting(ctx, RunsKey, target)
		c.host.ObserveStoreWriteErr(err)
		if err == nil {
			sc.persistedRuns, sc.persistedRunsLoaded = cloneRuns(target), true
		}
		return err
	}
	base := sc.persistedRuns
	cloned := cloneRuns(target)
	cur := cloned
	rev := sc.runsRev
	for range maxSettingCASAttempts {
		newRev, saved, err := cas.CompareSettingRevision(ctx, RunsKey, rev, cur)
		if err != nil {
			c.host.ObserveStoreWriteErr(err)
			return err
		}
		if saved {
			sc.runsRev = newRev
			sc.persistedRuns, sc.persistedRunsLoaded = cloneRuns(cur), true
			if syncLive {
				sc.Runs = cur
			} else {
				rebased := mergeRunsDelta(base, sc.Runs, cur, sc.Tasks)
				preserveTransientRunFields(rebased, sc.Runs)
				sc.Runs = rebased
			}
			return nil
		}
		var fresh []ScheduleRun
		freshRev, _, err := cas.SettingWithRevision(ctx, RunsKey, &fresh)
		if err != nil {
			return err
		}
		if replay != nil {
			cur, err = replay(fresh)
			if errors.Is(err, errNoOpRunPatch) || errors.Is(err, errRunNotPersisted) {
				sc.runsRev = freshRev
				sc.persistedRuns, sc.persistedRunsLoaded = cloneRuns(fresh), true
				if syncLive {
					sc.Runs = fresh
				} else {
					rebased := mergeRunsDelta(base, sc.Runs, fresh, sc.Tasks)
					preserveTransientRunFields(rebased, sc.Runs)
					sc.Runs = rebased
				}
				if errors.Is(err, errNoOpRunPatch) {
					return nil
				}
				return err
			}
			if err != nil {
				return err
			}
		} else {
			cur = mergeRunsDelta(base, cloned, fresh, sc.Tasks)
		}
		rev = freshRev
	}
	return ErrScheduleCASConflict
}

func wrapScheduleSaveErr(err error) error {
	if errors.Is(err, db.ErrWriterLeaseLost) {
		return errors.Join(ErrScheduleSave, err)
	}
	return ErrScheduleSave
}

// saveTasksAndRunsCASLocked persists tasks (and optionally addedRuns atomically) via row-revision CAS,
// re-reading and replaying the diff on revision conflict. Caller must hold sc.mu.
func (c *Component) saveTasksAndRunsCASLocked(ctx context.Context, sc *Schedule, cas settingRevisionCAS, tasks []Task, addedRuns []ScheduleRun, includeRuns bool) error {
	baseTasks := sc.persistedTasks
	targetTasks := cloneTasks(tasks)
	curTasks := targetTasks
	if includeRuns {
		batch, ok := cas.(settingBatchRevisionCAS)
		if !ok {
			return ErrScheduleSave
		}
		baseRuns := sc.persistedRuns
		targetRuns := trimRuns(append(slices.Clone(sc.Runs), addedRuns...), curTasks)
		curRuns := cloneRuns(targetRuns)
		tasksRev, runsRev := sc.tasksRev, sc.runsRev
		for range maxSettingCASAttempts {
			revs, saved, err := batch.CompareSettingsRevisions(ctx,
				map[string]int64{TasksKey: tasksRev, RunsKey: runsRev},
				map[string]any{TasksKey: curTasks, RunsKey: curRuns})
			if err != nil {
				c.host.ObserveStoreWriteErr(err)
				c.host.Logf("save tasks and intentional skips: %v", err)
				return wrapScheduleSaveErr(err)
			}
			if saved {
				sc.tasksRev = revs[TasksKey]
				sc.runsRev = revs[RunsKey]
				sc.acceptTasks(curTasks)
				sc.Runs = curRuns
				sc.persistedRuns, sc.persistedRunsLoaded = cloneRuns(curRuns), true
				return nil
			}
			var freshTasks []Task
			freshTasksRev, _, err := cas.SettingWithRevision(ctx, TasksKey, &freshTasks)
			if err != nil {
				c.host.Logf("reload tasks after conflict: %v", err)
				return ErrScheduleSave
			}
			var freshRuns []ScheduleRun
			freshRunsRev, _, err := cas.SettingWithRevision(ctx, RunsKey, &freshRuns)
			if err != nil {
				c.host.Logf("reload schedule runs after conflict: %v", err)
				return ErrScheduleSave
			}
			curTasks = mergeTasksDelta(baseTasks, targetTasks, freshTasks)
			curRuns = mergeRunsDelta(baseRuns, targetRuns, freshRuns, curTasks)
			tasksRev = freshTasksRev
			runsRev = freshRunsRev
		}
		return ErrScheduleSave
	}

	tasksRev := sc.tasksRev
	for range maxSettingCASAttempts {
		newRev, saved, err := cas.CompareSettingRevision(ctx, TasksKey, tasksRev, curTasks)
		if err != nil {
			c.host.ObserveStoreWriteErr(err)
			c.host.Logf("save tasks: %v", err)
			return wrapScheduleSaveErr(err)
		}
		if saved {
			sc.tasksRev = newRev
			sc.acceptTasks(curTasks)
			return nil
		}
		var freshTasks []Task
		freshRev, _, err := cas.SettingWithRevision(ctx, TasksKey, &freshTasks)
		if err != nil {
			c.host.Logf("reload tasks after conflict: %v", err)
			return ErrScheduleSave
		}
		curTasks = mergeTasksDelta(baseTasks, targetTasks, freshTasks)
		tasksRev = freshRev
	}
	return ErrScheduleSave
}
