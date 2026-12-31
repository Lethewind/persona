package schedule

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/spaceprofile/spaceprofileadapt"
	kitoutcome "github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// FillSnapshot adds scheduled items in the conversation's default list scope. Read the warm schedule at render time:
// another space may now own a task that was in scope when the shared live snapshot was collected. Do not wait on a
// cold load or a schedule write on the message path, and do not fall back to previously visible rows.
func (c *Component) FillSnapshot(ctx context.Context, space string, out *prompts.Snapshot) {
	c.fillSnapshot(ctx, space, "", false, nil, out)
}

// FillSnapshotForContext keeps the main view complete and limits another enabled viewer to its own runs. An unknown
// space gains schedule access only for a recognized supervisor; other main-space facts stay separately gated.
func (c *Component) FillSnapshotForContext(ctx context.Context, space, viewer string, full, enabled bool, owner TodoOwner, out *prompts.Snapshot) {
	if !enabled {
		return
	}
	c.fillSnapshot(ctx, space, viewer, !full, owner, out)
}

// TodoOwner returns a resident linked task's origin, supervisor and explicit scope without a store read.
type TodoOwner func(id string) (origin, supervisor, direction string)

func (c *Component) fillSnapshot(ctx context.Context, space, viewer string, filterMisses bool, owner TodoOwner, out *prompts.Snapshot) {
	sc := &c.sched
	if !sc.Mu.TryLock() {
		return
	}
	defer sc.Mu.Unlock()
	if !sc.Loaded {
		return
	}
	scope, failure := kitoutcome.Unpack(spaceprofileadapt.ResolveListScope(space, "", false, ""))
	if failure != nil {
		return
	}
	visible := make(map[string]string, len(sc.Tasks))
	ownerIDs := moduleOwnerTaskIDs(sc.Tasks)
	for _, t := range sc.Tasks {
		if t.hasModuleOwner() {
			continue
		}
		if c.scheduleSpaceVisible(ctx, space, scope, t.Space) {
			visible[t.ID] = t.Space
		}
	}
	var runs []ScheduleRun
	for _, r := range sc.Runs {
		if _, hidden := ownerIDs[r.RefID]; hidden {
			continue
		}
		if taskSpace, ok := visible[r.RefID]; ok && r.SpaceAtRun != nil && *r.SpaceAtRun == taskSpace {
			runs = append(runs, r)
		}
	}
	now := out.Now
	loc := now.Location()
	for _, t := range sc.Tasks {
		if _, ok := visible[t.ID]; !ok || !t.Enabled {
			continue
		}
		if t.Calendar() {
			out.RoutinesTotal++
			if len(out.Routines) < 8 {
				out.Routines = append(out.Routines, snapshotRoutine(t, loc, runs))
			}
			continue
		}
		if filterMisses && !taskVisibleToViewer(t, viewer, owner) {
			continue
		}
		f := prompts.SnapshotFollowup{At: t.At.In(loc), Label: textfmt.Clip(textfmt.OneLine(t.Label()), 30)}
		if t.Repeat == RepeatInterval {
			f.Every = EveryText(t.EveryMinutes)
		}
		out.Followups = append(out.Followups, f)
	}
	slices.SortStableFunc(out.Followups, func(a, b prompts.SnapshotFollowup) int { return a.At.Compare(b.At) })
	out.FollowupsTotal = len(out.Followups)
	out.Followups = out.Followups[:min(out.FollowupsTotal, 8)]

	// Match the Today card's overnight window. Only a success visible in this scope can clear a missed run.
	since := time.Date(now.Year(), now.Month(), now.Day()-1, 18, 0, 0, 0, loc)
	misses := missedRuns(runs, since, ownerIDs)
	slices.SortStableFunc(misses, func(a, b ScheduleRun) int { return b.At.Compare(a.At) })
	for _, r := range misses {
		task := sc.Tasks[sc.IndexLocked(r.RefID)]
		if filterMisses && !missVisibleToViewer(task, r, viewer, owner) {
			continue
		}
		out.MissedTotal++
		if len(out.Missed) == 6 {
			continue
		}
		out.Missed = append(out.Missed, prompts.SnapshotMiss{At: r.At.In(loc), Label: textfmt.Clip(r.Title, 30),
			Why: textfmt.Clip(textfmt.OneLine(r.Error), 60), Skipped: r.Status == RunSkipped})
	}
}

func taskVisibleToViewer(task Task, viewer string, owner TodoOwner) bool {
	if viewer == "" {
		return false
	}
	if task.SessionID == viewer {
		return true
	}
	return todoOwnedByViewer(task.TodoID, viewer, owner)
}

func missVisibleToViewer(task Task, run ScheduleRun, viewer string, owner TodoOwner) bool {
	if viewer == "" {
		return false
	}
	if run.OriginSessionID == viewer || task.SessionID == viewer {
		return true
	}
	todoID := strings.TrimSpace(run.TodoID)
	if todoID == "" && run.TodoProgress != nil {
		todoID = strings.TrimSpace(run.TodoProgress.TodoID)
	}
	if todoID == "" {
		todoID = strings.TrimSpace(task.TodoID)
	}
	return todoOwnedByViewer(todoID, viewer, owner)
}

func todoOwnedByViewer(todoID, viewer string, owner TodoOwner) bool {
	todoID = strings.TrimSpace(todoID)
	if todoID == "" || owner == nil {
		return false
	}
	origin, supervisor, direction := owner(todoID)
	if machine, session, ok := strings.Cut(supervisor, "/"); ok && machine != "" && session != "" {
		supervisor = session
	}
	return origin == viewer || supervisor == viewer || direction == viewer
}

func snapshotRoutine(t Task, loc *time.Location, runs []ScheduleRun) prompts.SnapshotRoutine {
	row := prompts.SnapshotRoutine{Label: textfmt.Clip(t.Label(), 30), Rule: RuleText(t, loc)}
	// LastError on the task can still describe a run from before a space move. Show the outcome's own run only
	// when its recorded space matches; do not substitute the error on the task or an older run.
	if at := t.LastShown(); !at.IsZero() {
		for _, r := range slices.Backward(runs) {
			if r.RefID == t.ID && cmp.Or(r.Of, r.At).Equal(at) && r.Status == t.LastStatus {
				row.LastAt, row.LastStatus = at.In(loc), r.Status
				if r.Status == RunFailed || r.Status == RunSkipped {
					row.LastWhy = textfmt.Clip(textfmt.OneLine(r.Error), 60)
				}
				break
			}
		}
	}
	return row
}
