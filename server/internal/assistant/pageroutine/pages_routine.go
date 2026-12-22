package pageroutine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistant/sessionauth"
	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// A page's bound routine follows the page (#13020, docs/assistant/dashboards.md "The routine: schedule_routine.page_id"):
// removing the page turns its routine off, restoring the page turns it on again, and deleting the page for good
// (Delete now, the purge of Recently removed) deletes the routine with it. The owner's actions and the upkeep call these
// after the page's own change is stored; the routine side is kept here.

const (
	// pageRoutineRunWindow is how long after a routine run starts its conversation may call page get/patch under its data grant.
	pageRoutineRunWindow = 2 * time.Hour
	// pageRoutinePendingStartLifetime bounds the bridge between a returned start and its durable run record.
	pageRoutinePendingStartLifetime = sessionauth.PageRoutinePendingStartLifetime
)

func (c *Component) logAuthorization(operation string, routine, page, machine, session string, err error) {
	outcome, reason := "denied", "unauthorized"
	var auth *sessionauth.PageRoutineAuthorization
	if errors.As(err, &auth) {
		outcome, reason = auth.Outcome(), auth.Reason()
	}
	// IDs and enums only: never tool arguments, page/readings content, credentials, or raw store/network errors.
	c.host.Logf("page routine authorization operation=%s outcome=%s reason=%s routine_id=%s page_id=%s machine_id=%s session_id=%s",
		operation, outcome, reason, routine, page, machine, session)
}

// Begin records the bridge between a hub-created page-routine start and its first durable run record.
func (c *Component) Begin(ctx context.Context, machine, routine, originRef, requestedSession string) string {
	if routine == "" || originRef != routine {
		return ""
	}
	tasks, runs, _, err := c.host.Schedule().PeekSchedule(ctx)
	if err != nil {
		return ""
	}
	var t schedule.Task
	ok := false
	for _, cand := range tasks {
		if cand.ID == routine {
			t, ok = cand, true
			break
		}
	}
	if !ok || t.PageID == "" {
		return ""
	}
	machine = c.host.CanonicalMachine(machine)
	now := time.Now().UTC()
	startedAt := now
	_, _, _, latestDurableAt, hasDurable := schedule.LatestPageRoutineRun(runs, false, t, c.host.SameMachine)
	if !t.LastRun.IsZero() && !t.LastRun.After(now) && now.Sub(t.LastRun) < pageRoutinePendingStartLifetime &&
		(!hasDurable || latestDurableAt.Before(t.LastRun)) {
		startedAt = t.LastRun
	}
	if hasDurable && startedAt.Equal(latestDurableAt) {
		startedAt = latestDurableAt.Add(time.Nanosecond)
	}
	runID := schedule.TaskMessageSource(t).ScheduleRunID
	id := c.host.PageRoutineRuntime().Starts().Begin(machine, t.ID, t.PageID, runID, requestedSession, startedAt, now)
	c.host.PageRoutineRuntime().AccessChanged(ctx)
	return id
}

// Bind attaches the runtime-returned session to its pending start.
func (c *Component) Bind(ctx context.Context, id, machine, session string) error {
	if id == "" {
		return nil
	}
	if session == "" {
		return errors.New("the node returned an empty session for a page routine start")
	}
	machine = c.host.CanonicalMachine(machine)
	changed, err := c.host.PageRoutineRuntime().Starts().Bind(id, machine, session)
	if err != nil {
		return err
	}
	if changed {
		c.host.PageRoutineRuntime().DiscoveryChanged()
	}
	return nil
}

// Finish removes an abandoned start; a successful start remains until its durable run record finalizes it.
func (c *Component) Finish(ctx context.Context, id string, startErr error) {
	if id == "" || startErr == nil {
		return
	}
	if c.host.PageRoutineRuntime().Starts().Finish(id) {
		c.host.PageRoutineRuntime().AccessChanged(ctx)
	}
}

// StartingVisitor says, of conversation session on machine that the hub started for a routine's run (Begin) and that is
// still pending, whether the routine is not the owner's (schedule.Task.Visitor; one gone since is not the owner's
// either), for what the run asks before its start notes it. starting is false for any other conversation.
func (c *Component) StartingVisitor(ctx context.Context, machine, session string) (visitor, starting bool) {
	pending, starting := c.pendingBound(machine, session)
	if !starting {
		return false, false
	}
	t, ok := c.host.Schedule().PeekTask(ctx, pending.Routine())
	return !ok || t.Visitor, true
}

func (c *Component) pendingBound(machine, session string) (*sessionauth.PageRoutineStart, bool) {
	machine = c.host.CanonicalMachine(machine)
	return c.host.PageRoutineRuntime().Starts().Bound(machine, session, time.Now().UTC())
}

// recoverPending rebuilds startup identity from the durable dispatch after a manager restart.
func (c *Component) recoverPending(ctx context.Context, machine, session string) (*sessionauth.PageRoutineStart, bool, error) {
	doc, err := c.host.Schedule().ReadDelayedWaits(ctx)
	if errors.Is(err, scheduledrun.ErrStore) {
		// A service with no settings store keeps no durable dispatch to recover a start from: nothing is recovered
		// (the in-memory starts still resolve below), which is not a failed read.
		return nil, false, nil
	}
	if err != nil {
		return nil, false, sessionauth.PageRoutineUnavailable("identity_read", errors.New("page routine startup identity is unavailable"))
	}
	machine = c.host.CanonicalMachine(machine)
	var recovered *sessionauth.PageRoutineStart
	for _, wait := range doc.Waits {
		d := wait.Dispatch
		if d == nil || d.RunSessionID != session || d.RunMachineID == "" || !c.host.SameMachine(d.RunMachineID, machine) {
			continue
		}
		t, ok := c.host.Schedule().PeekTask(ctx, d.TaskID)
		if !ok || t.PageID == "" {
			continue
		}
		startedAt := d.RunAt
		if startedAt.IsZero() {
			startedAt = d.StartedAt
		}
		if startedAt.IsZero() {
			startedAt = wait.At
		}
		runID := d.PromptRunID
		if runID == "" {
			runID = d.RunID
		}
		candidate := sessionauth.NewPageRoutineStart("recovered-"+wait.ID, machine, t.ID, t.PageID, runID, "", session,
			startedAt.UTC(), startedAt.UTC(), 0)
		if recovered != nil {
			if recovered.Routine() != candidate.Routine() || recovered.RunID() != candidate.RunID() || recovered.StartedAt().Equal(candidate.StartedAt()) {
				return nil, false, sessionauth.PageRoutineUnavailable("ambiguous_start", errors.New("page routine startup identity is unavailable"))
			}
			if candidate.StartedAt().After(recovered.StartedAt()) {
				recovered = candidate
			}
			continue
		}
		recovered = candidate
	}
	if recovered == nil || time.Now().UTC().Sub(recovered.StartedAt()) > pageRoutinePendingStartLifetime {
		return nil, false, nil
	}
	if err := c.host.PageRoutineRuntime().Starts().Recover(recovered); err != nil {
		return nil, false, sessionauth.PageRoutineUnavailable("ambiguous_start", errors.New("page routine startup identity is unavailable"))
	}
	return recovered, true, nil
}

// resolvePending binds an as-yet unknown fresh session. New-node attestation names the routine; the old-node
// fallback requires exactly one in-flight manager start. Missing or ambiguous evidence never grants ordinary page access.
func (c *Component) resolvePending(ctx context.Context, machine, session string) (*sessionauth.PageRoutineStart, bool, error) {
	machine = c.host.CanonicalMachine(machine)
	attested := sessionauth.PageRoutineAttestationOf(ctx)
	if recovered, ok, err := c.recoverPending(ctx, machine, session); err != nil {
		return nil, false, err
	} else if ok {
		if attested.Known() && attested.Routine() != recovered.Routine() {
			return nil, false, sessionauth.PageRoutineUnavailable("attestation_mismatch", errors.New("page routine startup identity is unavailable"))
		}
		return recovered, true, nil
	}
	pending, found, expired, ambiguous := c.host.PageRoutineRuntime().Starts().Resolve(
		machine, session, attested.Routine(), attested.Known(), c.host.PageRoutineRuntime().StartingCount(machine), time.Now().UTC())
	if found || expired {
		c.host.PageRoutineRuntime().DiscoveryChanged()
	}
	if ambiguous {
		return nil, false, sessionauth.PageRoutineUnavailable("ambiguous_start", errors.New("page routine startup identity is unavailable"))
	}
	return pending, found, nil
}

func (c *Component) newestPending(routine string) *sessionauth.PageRoutineStart {
	return c.host.PageRoutineRuntime().Starts().Newest(routine, time.Now().UTC())
}

func (c *Component) finalizePending(id string) {
	if id != "" && c.host.PageRoutineRuntime().Starts().Finish(id) {
		c.host.PageRoutineRuntime().DiscoveryChanged()
	}
}

// RunRecorded finalizes the pending bridge immediately after the initial durable run record exists.
func (c *Component) RunRecorded(ctx context.Context, routine, runID, machine, session string) {
	t, ok := c.host.Schedule().PeekTask(ctx, routine)
	if !ok || t.PageID == "" {
		return
	}
	machine = c.host.CanonicalMachine(machine)
	finalized := c.host.PageRoutineRuntime().Starts().FinalizeRun(routine, runID, machine, session)
	if finalized {
		c.host.PageRoutineRuntime().DiscoveryChanged()
	} else {
		c.host.PageRoutineRuntime().AccessChanged(ctx)
	}
}

// Removed: page id went to Recently removed; its routine routineID ("" when none) stops.
func (c *Component) Removed(ctx context.Context, id, routineID string) {
	if id == "" && routineID == "" {
		return
	}
	c.host.PageRoutineRuntime().AccessChanged(ctx)
	sc, err := c.host.Schedule().LockedSchedule(ctx)
	if err != nil {
		c.host.Logf("assistant pages: stop routine %s for removed page %s: %v", routineID, id, err)
		return
	}
	now := time.Now()
	tasks := slices.Clone(sc.Tasks)
	changed := false
	for i := range tasks {
		t := &tasks[i]
		if (routineID != "" && t.ID == routineID) || (id != "" && t.PageID == id) {
			if t.Enabled {
				old := *t
				t.Enabled = false
				schedule.DisabledTransition(old, t, now)
				changed = true
			}
		}
	}
	if changed {
		if err := c.host.Schedule().SaveLocked(sc, tasks); err != nil {
			c.host.Logf("assistant pages: save stopped routine %s for page %s: %v", routineID, id, err)
			changed = false
		}
	}
	sc.Mu.Unlock()
	if changed {
		c.host.Schedule().BroadcastSchedule()
	}
}

// Restored: page id came back from Recently removed; its routine routineID ("" when none) runs again.
func (c *Component) Restored(ctx context.Context, id, routineID string) {
	c.enablePageRoutine(ctx, id, routineID, time.Now())
	if id != "" || routineID != "" {
		c.host.PageRoutineRuntime().AccessChanged(ctx)
	}
}

// Arm enables and arms a page's bound routine (used on Keep and on Restore).
func (c *Component) Arm(ctx context.Context, id, routineID string, now time.Time) {
	c.enablePageRoutine(ctx, id, routineID, now)
	if id != "" || routineID != "" {
		c.host.PageRoutineRuntime().AccessChanged(ctx)
	}
}

func (c *Component) enablePageRoutine(ctx context.Context, id, routineID string, now time.Time) {
	if id == "" && routineID == "" {
		return
	}
	sc, err := c.host.Schedule().LockedSchedule(ctx)
	if err != nil {
		c.host.Logf("assistant pages: arm routine %s for page %s: %v", routineID, id, err)
		return
	}
	tasks := slices.Clone(sc.Tasks)
	changed := false
	for i := range tasks {
		t := &tasks[i]
		if (routineID != "" && t.ID == routineID) || (id != "" && t.PageID == id) {
			if !t.Enabled {
				old := *t
				t.Enabled = true
				if t.Repeat == schedule.RepeatInterval && !t.At.After(now) {
					t.At = now.Add(time.Duration(t.EveryMinutes) * time.Minute).UTC()
				}
				schedule.Rearm(old, t, now)
				changed = true
			}
		}
	}
	if changed {
		if err := c.host.Schedule().SaveLocked(sc, tasks); err != nil {
			c.host.Logf("assistant pages: save armed routine %s for page %s: %v", routineID, id, err)
			changed = false
		}
	}
	sc.Mu.Unlock()
	if changed {
		c.host.Schedule().BroadcastSchedule()
	}
}

// Deleted: page id ("" when only the routine is known, as after a purge) is gone for good; its routine
// routineID ("" when none) goes too.
func (c *Component) Deleted(ctx context.Context, id, routineID string) {
	var ids []string
	if routineID != "" {
		ids = append(ids, routineID)
	}
	if id != "" {
		if sc, err := c.host.Schedule().LockedSchedule(ctx); err == nil {
			for _, t := range sc.Tasks {
				if t.PageID == id && !slices.Contains(ids, t.ID) {
					ids = append(ids, t.ID)
				}
			}
			sc.Mu.Unlock()
		}
	}
	for _, rid := range ids {
		if _, err := c.host.Schedule().DeleteTask(ctx, rid); err != nil {
			c.host.Logf("assistant pages: delete routine %s for page %s: %v", rid, id, err)
		}
	}
	if len(ids) > 0 {
		c.host.PageRoutineRuntime().AccessChanged(ctx)
	}
}

// Unbound clears a page's routine binding and data grant after routineID is deleted from Scheduled tasks.
func (c *Component) Unbound(ctx context.Context, routineID string) {
	if routineID == "" || !c.host.Views().PagesManager() {
		return
	}
	st, ok := c.host.Views().PageStore()
	if !ok {
		return
	}
	p, err := st.UnbindAssistantPageByRoutine(ctx, routineID, time.Now())
	if err != nil {
		c.host.Logf("assistant pages: unbind routine %s: %v", routineID, err)
		return
	}
	if p == nil {
		return
	}
	c.host.PageRoutineRuntime().AccessChanged(ctx)
	c.host.Views().PageRoutineUnbound(p.ID, routineID, p.RoutineEpoch)
	if p.Status == db.AssistantPageDraft {
		if full, err := st.AssistantPage(ctx, p.ID); err == nil {
			c.host.Views().RedrawPageOffer(ctx, full, nil)
		}
		return
	}
	c.host.Views().PageChanged(p.ID, views.PageContent)
}

// CleanOrphans removes any page-bound routine whose dashboard page no longer exists. Called at hub start-up.
func (c *Component) CleanOrphans(ctx context.Context) {
	if !c.host.Views().PagesManager() {
		return
	}
	st, ok := c.host.Views().PageStore()
	if !ok {
		return
	}
	sc, err := c.host.Schedule().LockedSchedule(ctx)
	if err != nil {
		return
	}
	type bound struct{ taskID, pageID string }
	var list []bound
	for _, t := range sc.Tasks {
		if t.PageID != "" {
			list = append(list, bound{taskID: t.ID, pageID: t.PageID})
		}
	}
	sc.Mu.Unlock()
	for _, b := range list {
		_, err := st.AssistantPage(ctx, b.pageID)
		if errors.Is(err, db.ErrAssistantPageNotFound) {
			if _, derr := c.host.Schedule().DeleteTask(ctx, b.taskID); derr != nil {
				c.host.Logf("assistant pages: delete orphan routine %s (missing page %s): %v", b.taskID, b.pageID, derr)
			}
		} else if err != nil {
			c.host.Logf("assistant pages: check orphan routine %s page %s: %v", b.taskID, b.pageID, err)
		}
	}
}

// Times is routine id's last and next run as the page shows them (TaskView) and, when its last run failed,
// when that showed (Task.LastShown; zero otherwise); false when the schedule has no such task.
func (c *Component) Times(ctx context.Context, id string) (lastRun, nextRun, failedAt time.Time, ok bool) {
	t, ok := c.host.Schedule().TaskView(ctx, id)
	if !ok {
		return time.Time{}, time.Time{}, time.Time{}, false
	}
	if t.LastStatus == schedule.RunFailed && !t.LastPhase.Unresolved() {
		failedAt = t.LastShown()
	}
	return t.LastRun, t.NextRun, failedAt, true
}

// BusyRun is task id's running conversation when err is the schedule's RunTaskNow refusing because it runs already
// (schedule.ErrTaskBusy); false for any other err, or while the task names no conversation of its own.
func (c *Component) BusyRun(ctx context.Context, id string, err error) (proto.Session, bool) {
	if !errors.Is(err, schedule.ErrTaskBusy) {
		return proto.Session{}, false
	}
	t, ok := c.host.Schedule().TaskView(ctx, id)
	if !ok || t.RunSessionID == "" {
		return proto.Session{}, false
	}
	machine := t.RunMachineID
	if machine == "" {
		machine = t.MachineID
	}
	return proto.Session{MachineID: machine, SessionID: t.RunSessionID}, true
}

// ---- routine conversation identification and data-only grant ----

// pageRoutineCaller is the verified active run of a routine bound to a kept dashboard page.
type pageRoutineCaller struct {
	machine string
	session string
	runID   string
	page    *db.AssistantPageRow
}

// originTaskRefChecked returns the task id recorded in origins when session was started as a scheduled task's own
// conversation. An unreadable origin book is unknown evidence, not an absent record.
func (c *Component) originTaskRefChecked(ctx context.Context, machine, session string) (ref string, isTask bool, err error) {
	if session == "" {
		return "", false, nil
	}
	origin, recorded, ref, found, err := c.host.SessionOrigin(ctx, machine, session)
	if err != nil {
		return "", false, sessionauth.PageRoutineUnavailable("identity_read", errors.New("page routine identity is unavailable"))
	}
	if !found || origin != conversationhistory.OriginTask {
		return "", false, nil
	}
	if recorded != "" && machine != "" && !c.host.SameMachine(recorded, machine) {
		return "", false, nil
	}
	return ref, true, nil
}

// OriginTaskRef is the compatibility query used by non-authorizing callers. Authorization paths use the checked form.
func (c *Component) OriginTaskRef(ctx context.Context, machine, session string) (ref string, isTask bool) {
	ref, isTask, _ = c.originTaskRefChecked(ctx, machine, session)
	return ref, isTask
}

// OriginTaskRefChecked is OriginTaskRef with identity-read failures preserved for authorization callers.
func (c *Component) OriginTaskRefChecked(ctx context.Context, machine, session string) (ref string, isTask bool, err error) {
	return c.originTaskRefChecked(ctx, machine, session)
}

// RoutineConversation: session on machine is a scheduled task's own conversation (Task.RunSessionID, non-source
// ScheduleRun, or OriginTask), or the schedule cannot be read.
func (c *Component) RoutineConversation(ctx context.Context, machine, session string) (bool, error) {
	sc, err := c.host.Schedule().LockedSchedule(ctx)
	if err != nil {
		return false, err
	}
	for _, t := range sc.Tasks {
		if t.RunSessionID == session && (t.RunMachineID == "" || c.host.SameMachine(t.RunMachineID, machine)) {
			sc.Mu.Unlock()
			return true, nil
		}
		if t.SessionID == "" && t.LastSessionID == session && (t.RunMachineID == "" || c.host.SameMachine(t.RunMachineID, machine)) {
			sc.Mu.Unlock()
			return true, nil
		}
	}
	for i := len(sc.Runs) - 1; i >= 0; i-- {
		r := sc.Runs[i]
		if r.Conversation != "source" && r.SessionID == session && (r.MachineID == "" || c.host.SameMachine(r.MachineID, machine)) {
			sc.Mu.Unlock()
			return true, nil
		}
	}
	sc.Mu.Unlock()
	if _, isTask, err := c.originTaskRefChecked(ctx, machine, session); err != nil {
		return false, err
	} else if isTask {
		return true, nil
	}
	return false, nil
}

// pageRoutineTaskFor identifies the page-bound routine whose own conversation is (machine, session), if any.
func (c *Component) pageRoutineTaskFor(ctx context.Context, machine, session string) (schedule.Task, bool, error) {
	if session == "" {
		return schedule.Task{}, false, nil
	}
	tasks, runs, _, err := c.host.Schedule().PeekSchedule(ctx)
	if err != nil {
		return schedule.Task{}, false, sessionauth.PageRoutineUnavailable("identity_read", errors.New("page routine identity is unavailable"))
	}
	byID := make(map[string]schedule.Task)
	for _, t := range tasks {
		if t.PageID != "" {
			byID[t.ID] = t
		}
	}
	pendingTask := func(pending *sessionauth.PageRoutineStart) (schedule.Task, bool, error) {
		t, found := byID[pending.Routine()]
		if !found || t.PageID != pending.Page() {
			return schedule.Task{}, false, sessionauth.PageRoutineAuthorizationError("routine_unbound", errors.New("no_grant: this routine is no longer bound to its page"))
		}
		return t, true, nil
	}
	if pending, bound := c.pendingBound(machine, session); bound {
		if attested := sessionauth.PageRoutineAttestationOf(ctx); attested.Known() && attested.Routine() != pending.Routine() {
			return schedule.Task{}, false, sessionauth.PageRoutineUnavailable("attestation_mismatch", errors.New("page routine startup identity is unavailable"))
		}
		return pendingTask(pending)
	}
	for _, t := range tasks {
		if t.PageID == "" {
			continue
		}
		if t.RunSessionID == session && (t.RunMachineID == "" || machine == "" || c.host.SameMachine(t.RunMachineID, machine)) {
			return t, true, nil
		}
		if t.SessionID == "" && t.LastSessionID == session && (t.RunMachineID == "" || machine == "" || c.host.SameMachine(t.RunMachineID, machine)) {
			return t, true, nil
		}
	}
	for i := len(runs) - 1; i >= 0; i-- {
		r := runs[i]
		if r.Conversation == "source" || r.SessionID != session {
			continue
		}
		if r.MachineID != "" && machine != "" && !c.host.SameMachine(r.MachineID, machine) {
			continue
		}
		if t, ok := byID[r.RefID]; ok {
			return t, true, nil
		}
	}
	origin, _, ref, recorded, err := c.host.SessionOrigin(ctx, machine, session)
	if err != nil {
		return schedule.Task{}, false, sessionauth.PageRoutineUnavailable("identity_read", errors.New("page routine identity is unavailable"))
	}
	if recorded {
		if origin == conversationhistory.OriginTask && ref != "" {
			if t, found := byID[ref]; found {
				return t, true, nil
			}
		}
		// A recorded ordinary or non-page-task conversation must never borrow a pending page start on the same machine.
		return schedule.Task{}, false, nil
	}
	pending, found, err := c.resolvePending(ctx, machine, session)
	if err != nil {
		return schedule.Task{}, false, err
	}
	if found {
		return pendingTask(pending)
	}
	return schedule.Task{}, false, nil
}

// Of is pageRoutineTaskFor for the page tool: the id of the page-bound routine whose own conversation is
// (machine, session), and its page's id.
func (c *Component) Of(ctx context.Context, machine, session string) (id, pageID string, ok bool, err error) {
	t, ok, err := c.pageRoutineTaskFor(ctx, machine, session)
	if err != nil {
		c.logAuthorization("identify", t.ID, t.PageID, machine, session, err)
	}
	return t.ID, t.PageID, ok, err
}

// Grant is pageRoutineCallerOf for the page tool: the page the run may read and patch, its conversation
// (machine canonical), and the exact run identity the writer must carry into acceptance evidence.
func (c *Component) Grant(ctx context.Context, machine, session, id, routinePage, action, pageID string, listing bool) (*db.AssistantPageRow, string, string, string, error) {
	rc, err := c.pageRoutineCallerOf(ctx, machine, session, id, routinePage, action, pageID, listing)
	return rc.page, rc.machine, rc.session, rc.runID, err
}

// IsConversation reports whether (machine, session) belongs to a page-bound routine's own conversation. Every caller
// uses it to withhold something from a routine's run (tools it lists, calls it refuses, consent), so a conversation
// whose page routine identity cannot be read is withheld it too (#34674).
func (c *Component) IsConversation(ctx context.Context, machine, session string) bool {
	_, ok, err := c.pageRoutineTaskFor(ctx, machine, session)
	return err != nil || ok
}

// IsSession reports whether session (on any machine) belongs to a page-bound routine's own conversation.
func (c *Component) IsSession(ctx context.Context, session string) bool {
	return c.IsConversation(ctx, "", session)
}

// latestPageRoutineRun retains the component's narrow test seam while the schedule package owns run identity evidence.
func (c *Component) latestPageRoutineRun(runs []schedule.ScheduleRun, sending bool, t schedule.Task) (machine, session string, startedAt time.Time, ok bool) {
	machine, session, _, startedAt, ok = schedule.LatestPageRoutineRun(runs, sending, t, c.host.SameMachine)
	return machine, session, startedAt, ok
}

// pageRoutineCallerOf re-checks the data-only grant of a run of routine id, bound to page routinePage, from the hub's
// own records (never an argument): Dashboards on, built-in manager, not a refused conversation class, action in {get, patch} for its own
// page (when !listing), caller is the conversation of the routine's latest started run within 2 hours of start, the
// page's routine_id equals the routine, the page is kept and not paused, and the data grant row exists.
func (c *Component) pageRoutineCallerOf(ctx context.Context, machine, session, id, routinePage, action, pageID string, listing bool) (result pageRoutineCaller, resultErr error) {
	operation := action
	if listing {
		operation = "list"
	}
	defer func() {
		if resultErr != nil {
			c.logAuthorization(operation, id, routinePage, machine, session, resultErr)
		}
	}()
	deny := func(reason string, err error) (pageRoutineCaller, error) {
		return pageRoutineCaller{}, sessionauth.PageRoutineAuthorizationError(reason, err)
	}
	unavailable := func(reason string, err error) (pageRoutineCaller, error) {
		return pageRoutineCaller{}, sessionauth.PageRoutineUnavailable(reason, err)
	}
	if !c.host.Views().PagesManager() {
		return deny("manager", views.RefusePage("dashboards are the built-in assistant's; conversations of this manager do not use them."))
	}
	st, ok := c.host.Views().PageStore()
	if !ok {
		return unavailable("page_store", views.RefusePage("dashboards need the assistant's database, which this process does not have."))
	}
	if !c.host.Views().DashboardsOn(ctx) {
		return deny("dashboards_off", views.RefusePage("Dashboards are off. Only the owner turns them on, in Settings › Assistant."))
	}
	if machine == "" || session == "" {
		return deny("no_conversation", views.RefusePage("only a routine's assistant conversation may refresh a dashboard."))
	}
	if _, guest, err := c.host.GuestOf(ctx, machine, session); err != nil {
		return unavailable("identity_read", errors.New("page routine caller identity is unavailable"))
	} else if guest {
		return deny("guest", views.RefusePage("a meeting guest does not write dashboards."))
	}
	if c.host.OutwardReader(ctx, machine, session) {
		return deny("outward_reader", views.RefusePage("a conversation that writes to other people does not write dashboards."))
	}
	if c.host.BackgroundSupervisor(ctx, session) {
		return deny("background_supervisor", views.RefusePage("the background supervisor does not write dashboards."))
	}
	pending, hasPending := c.pendingBound(machine, session)
	if hasPending && (pending.Routine() != id || pending.Page() != routinePage) {
		return unavailable("attestation_mismatch", errors.New("page routine startup identity is unavailable"))
	}
	if !listing {
		if !hasPending {
			if sess, ok := c.host.Session(ctx, machine, session); !ok || !sess.Assistant {
				return deny("not_assistant", views.RefusePage("only an assistant conversation may refresh a dashboard."))
			}
		}
		if action != "get" && action != "patch" {
			return deny("action_forbidden", fmt.Errorf("forbidden: a dashboard routine may only call page get and page patch on its own page (%s)", routinePage))
		}
		if !views.PageIDPattern.MatchString(pageID) {
			return deny("invalid_page_id", errors.New("id: the pg_ id of this routine's page is required"))
		}
		if pageID != routinePage {
			return deny("wrong_page", fmt.Errorf("forbidden: this routine may only access its own page (%s), not %s", routinePage, pageID))
		}
	}

	tasks, runs, sending, err := c.host.Schedule().PeekSchedule(ctx)
	if err != nil {
		return unavailable("identity_read", errors.New("page routine identity is unavailable"))
	}
	var cur schedule.Task
	found := false
	for _, t := range tasks {
		if t.ID == id {
			cur = t
			found = true
			break
		}
	}
	if !found || cur.PageID != routinePage {
		return deny("routine_unbound", errors.New("no_grant: this routine is no longer bound to this page"))
	}
	runMachine, runSession, runID, startedAt, hasRun := schedule.LatestPageRoutineRun(runs, sending[cur.ID] && !hasPending, cur, c.host.SameMachine)
	now := time.Now()
	durableCurrent := hasRun && runSession == session && (runMachine == "" || c.host.SameMachine(runMachine, machine)) &&
		!startedAt.IsZero() && now.Sub(startedAt) <= pageRoutineRunWindow
	newestPending := c.newestPending(id)
	if hasPending && hasRun && !startedAt.IsZero() &&
		((!startedAt.Before(pending.StartedAt()) && pending.RunID() != "" && runID != "" && pending.RunID() != runID) ||
			(startedAt.After(pending.StartedAt()) && !durableCurrent)) {
		return deny("not_current_run", errors.New("not_current_run: only the routine's latest run within 2 hours of starting may update this page"))
	}
	if hasPending && newestPending != nil && newestPending.ID() == pending.ID() && durableCurrent && !startedAt.Before(pending.StartedAt()) &&
		(pending.RunID() == "" || runID == pending.RunID()) {
		// The initial RecordRun now proves the same machine/session/start. Durable records alone answer from here on.
		c.finalizePending(pending.ID())
		hasPending, newestPending = false, nil
	}
	if hasPending {
		if newestPending == nil || newestPending.ID() != pending.ID() || now.Sub(pending.StartedAt()) > pageRoutineRunWindow {
			return deny("not_current_run", errors.New("not_current_run: only the routine's latest run within 2 hours of starting may update this page"))
		}
	} else if newestPending != nil {
		return deny("not_current_run", errors.New("not_current_run: only the routine's latest run within 2 hours of starting may update this page"))
	} else if !durableCurrent {
		return deny("not_current_run", errors.New("not_current_run: only the routine's latest run within 2 hours of starting may update this page"))
	}

	p, err := st.AssistantPage(ctx, cur.PageID)
	if err != nil {
		return unavailable("page_read", views.PageWriteError(err))
	}
	if p.RoutineID != cur.ID {
		return deny("no_grant", errors.New("no_grant: this routine is not bound to this page"))
	}
	switch {
	case p.Status == db.AssistantPageDraft:
		return deny("not_kept", views.PageWriteError(db.ErrAssistantPageNotKept))
	case p.Status == db.AssistantPageRemoved:
		return deny("removed", views.PageWriteError(db.ErrAssistantPageRemoved))
	case p.Paused:
		return deny("paused", views.PageWriteError(db.ErrAssistantPagePaused))
	}
	granted, err := st.HasAssistantPageDataGrant(ctx, p.ID, db.AssistantPageGrantRoutine, cur.ID)
	if err != nil {
		return unavailable("grant_read", errors.New("page routine data grant is unavailable"))
	}
	if !granted {
		return deny("no_grant", errors.New("no_grant: this routine does not have a data grant for this page"))
	}
	writerRunID := runID
	if hasPending {
		writerRunID = pending.RunID()
	}
	return pageRoutineCaller{
		machine: c.host.CanonicalMachine(machine),
		session: session,
		runID:   writerRunID,
		page:    p,
	}, nil
}

// ---- routine run preparation and skip checks ----

// PrepareRun checks whether a page-bound routine may run right now and renders its run header.
// When the page is a draft, paused, removed, missing, unbound, or lacks a grant, skipErr is non-nil and the run is
// skipped in history without pushing.
func (c *Component) PrepareRun(ctx context.Context, t schedule.Task) (header string, skipErr error) {
	if !c.host.Views().PagesManager() {
		return "", i18n.Err("assistant-page-routine.skip_unavailable")
	}
	st, ok := c.host.Views().PageStore()
	if !ok {
		return "", i18n.Err("assistant-page-routine.skip_unavailable")
	}
	p, err := st.AssistantPage(ctx, t.PageID)
	if errors.Is(err, db.ErrAssistantPageNotFound) {
		return "", i18n.Err("assistant-page-routine.skip_missing")
	}
	if err != nil {
		return "", i18n.Err("assistant-page-routine.skip_unavailable")
	}
	if p.RoutineID != t.ID {
		return "", i18n.Err("assistant-page-routine.skip_unbound")
	}
	switch {
	case p.Status == db.AssistantPageDraft:
		return "", i18n.Err("assistant-page-routine.skip_draft")
	case p.Status == db.AssistantPageRemoved:
		return "", i18n.Err("assistant-page-routine.skip_removed")
	case p.Paused:
		return "", i18n.Err("assistant-page-routine.skip_paused")
	}
	data := prompts.PageRoutineRun{PageID: p.ID}
	// A page kept before its components had keys gets them before the run reads them; its empty Keep grant names them
	// only while the page still shows the view the owner kept (views.FillPageKeys, db.FillAssistantPageKeys).
	if err := c.host.Views().FillKeys(ctx, st, p.ID); err != nil {
		return "", i18n.Err("assistant-page-routine.skip_unavailable")
	}
	err = st.WithAssistantPageSlots(ctx, p.ID, t.ID, func(_ context.Context, page *db.AssistantPageRow, raw json.RawMessage) error {
		slots, err := views.EffectivePageSlots(page, raw)
		if err != nil {
			return err
		}
		data.Title = page.Title
		if len(slots.Items) > 0 {
			data.ItemTypes = string(views.PageJSON(slots.Items))
		}
		if slots.Reading {
			watch, err := wire.ParsePageWatch(page.Watch)
			if err != nil {
				return err
			}
			data.Question = watch.Question
			data.Display = string(watch.Display)
			data.Unit = watch.Unit
			data.Columns = watch.Columns
		}
		return nil
	})
	if errors.Is(err, db.ErrPageSlotDenied) {
		return "", i18n.Err("assistant-page-routine.skip_no_grant")
	}
	if err != nil {
		return "", i18n.Err("assistant-page-routine.skip_unavailable")
	}
	return prompts.RenderPageRoutineRun(data), nil
}

// ---- watch draft preview card helpers ----

// Rule is routine id's rule in the owner's words for a watch draft's preview (pageWatchScheduleText); "" or
// an id the schedule does not have is no routine.
func (c *Component) Rule(ctx context.Context, id string, l i18n.Lang) string {
	var task *schedule.Task
	if id != "" {
		if t, ok := c.host.Schedule().PeekTask(ctx, id); ok {
			task = &t
		}
	}
	return views.PageWatchScheduleText(task, l)
}
