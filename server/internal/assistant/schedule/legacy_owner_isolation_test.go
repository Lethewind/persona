package schedule

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// legacyOwnerTask builds the persisted shape of a retired OKR collection
// task. emptyKey models old rows whose owner object lacks the key field;
// withScript adds an approved script spec, which must not change isolation.
func legacyOwnerTask(id, key string, withScript bool) Task {
	t := Task{
		ID:           id,
		Title:        "OKR collection",
		Repeat:       RepeatInterval,
		EveryMinutes: 60,
		Enabled:      true,
		At:           time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC),
		Owner: &taskOwner{
			Module:     "task-workspace",
			Slot:       "okr-collection",
			Key:        key,
			Direction:  "dir-1",
			Generation: 1,
		},
	}
	if withScript {
		t.Mode = proto.TaskModeScript
		t.Script = &proto.ScheduledScriptSpec{
			Owner:    key,
			Consumer: "task-workspace/okr-collection",
			Approval: &proto.ScheduledScriptApproval{Digest: "deadbeef", ApprovedAt: time.Now()},
		}
	}
	return t
}

// TestLegacyOwnerMarkerPresenceIsTheOnlyRule pins the predicate: a non-null
// top-level owner object isolates even without key/module/title/id prefix;
// a JSON null or missing owner does not, and Script.Owner is unrelated.
func TestLegacyOwnerMarkerPresenceIsTheOnlyRule(t *testing.T) {
	if (Task{}).hasModuleOwner() {
		t.Fatal("missing owner must not isolate")
	}
	var nullOwner *taskOwner
	if (Task{Owner: nullOwner}).hasModuleOwner() {
		t.Fatal("JSON null owner must not isolate")
	}
	emptyObject := Task{Owner: &taskOwner{}}
	if !emptyObject.hasModuleOwner() {
		t.Fatal("present owner object (even empty) must isolate")
	}
	if !legacyOwnerTask("ot_x", "b/k", false).hasModuleOwner() {
		t.Fatal("keyed owner must isolate")
	}
	// Script.Owner is a string approval identity, not the top-level marker.
	scriptOnly := Task{Mode: proto.TaskModeScript, Script: &proto.ScheduledScriptSpec{Owner: "b/k"}}
	if scriptOnly.hasModuleOwner() {
		t.Fatal("Script.Owner must not be treated as the top-level owner")
	}
}

// TestLegacyOwnerTasksNeverExecuteOrAdvance covers due selection, next-time
// calculation, manual/delete/skip entries, dispatch recovery and retries.
func TestLegacyOwnerTasksNeverExecuteOrAdvance(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 31, 10, 30, 0, 0, time.UTC)
	c, _, _ := newBusyScheduleHarness(t, "unused")

	for _, tc := range []struct {
		name string
		task Task
	}{
		{"keyed owner", legacyOwnerTask("ot_keyed", "b/k", false)},
		{"empty key owner", legacyOwnerTask("ot_empty", "", false)},
		{"owner with approved script", legacyOwnerTask("ot_script", "b/k", true)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := tc.task
			setTasks(c, tc.task)
			sc := c.LoadSchedule(ctx)

			sc.Mu.Lock()
			batch := sc.planDue(now, time.UTC, catchUpPlannerChecks(false))
			next := sc.nextDue(ctx, now, time.UTC, func(_ context.Context, _ Task, n time.Time, _ time.Time) time.Time { return n })
			sc.Mu.Unlock()

			if len(batch.due) != 0 || len(batch.skipped) != 0 || len(batch.ownerSkips) != 0 {
				t.Fatalf("owner task selected: due=%d skipped=%d ownerSkips=%d",
					len(batch.due), len(batch.skipped), len(batch.ownerSkips))
			}
			if !next.IsZero() {
				t.Fatalf("nextDue returned %v for an isolated task", next)
			}
			kept, ok := taskByID(c, tc.task.ID)
			if !ok || !kept.At.Equal(before.At) || kept.Enabled != before.Enabled || kept.LastRun.IsZero() == false {
				t.Fatalf("owner task mutated by planning: %+v (before %+v)", kept, before)
			}
			if kept.Owner == nil || kept.Owner.Key != before.Owner.Key || kept.Owner.Module != before.Owner.Module ||
				kept.Owner.Direction != before.Owner.Direction || kept.Owner.Generation != before.Owner.Generation {
				t.Fatalf("owner marker altered: %+v", kept.Owner)
			}

			result := c.runTaskOnce(tc.task, now, now, false, false, 0, nil)
			if !result.handled || result.err != nil || result.run.ID != "" {
				t.Fatalf("execution not frozen: handled=%v err=%v run=%+v", result.handled, result.err, result.run)
			}

			if _, err := c.RunTaskNow(ctx, tc.task.ID, now); !errors.Is(err, errTaskNotFound) {
				t.Fatalf("manual run = %v, want not found", err)
			}
			if deleted, err := c.DeleteTask(ctx, tc.task.ID); err != nil || deleted {
				t.Fatalf("generic delete: deleted=%v err=%v", deleted, err)
			}
			if _, err := c.ChangeNextSkip(ctx, tc.task.ID, now, "token", false); !errors.Is(err, errSkipNextGone) {
				t.Fatalf("skip-next = %v, want gone", err)
			}
			if !c.sched.retryDisabled(tc.task.ID) {
				t.Fatal("retry wait not disabled for owner task")
			}
			if err := c.sched.waitRetry(ctx, tc.task.ID, time.Hour, nil); !errors.Is(err, errOccurrenceCancelled) {
				t.Fatalf("waitRetry for owner task = %v, want cancelled", err)
			}
			failed := ScheduleRun{ID: "run_old", RefID: tc.task.ID, At: now.Add(-time.Hour), Status: RunFailed}
			if _, ok := c.RetryStillDue(ctx, tc.task.ID, failed); ok {
				t.Fatal("owner task retry still considered due")
			}

			wait := NewScheduledDispatchWait(tc.task, now, now, now)
			decision, err := c.scheduledDispatchDecision(ctx, wait, now)
			if err != nil || decision.run || decision.skip {
				t.Fatalf("recovery decision must drop without run/skip: %+v err=%v", decision, err)
			}
		})
	}
}

// TestLegacyOwnerTasksHiddenEverywhere covers views, PeekSchedule (loaded and
// cold-store branches), the snapshot, missed runs and /assistant/runs.
func TestLegacyOwnerTasksHiddenEverywhere(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 31, 10, 30, 0, 0, time.UTC)
	owner := legacyOwnerTask("ot_hidden", "b/k", false)
	ownerRun := ScheduleRun{ID: "run_owner", RefID: owner.ID, At: now.Add(-time.Hour), Status: RunFailed, Title: "OKR collection"}
	ordinary := Task{ID: "routine", Title: "Daily standup", Prompt: "hi", Repeat: RepeatDaily, Time: "09:00", Enabled: true}
	ordinaryRun := ScheduleRun{ID: "run_ok", RefID: ordinary.ID, At: now.Add(-time.Hour), Status: RunFailed, Title: "Daily standup"}

	f := newFakeHubST().withMachine()
	c := newTestServiceSK(t, f)
	setTasks(c, owner, ordinary)
	sc := c.LoadSchedule(ctx)
	sc.Mu.Lock()
	sc.Runs = []ScheduleRun{ownerRun, ordinaryRun}
	sc.Mu.Unlock()

	if views := c.TaskViews(ctx); len(views) != 1 || views[0].ID != ordinary.ID {
		t.Fatalf("TaskViews = %+v", views)
	}
	if list := c.TasksView(ctx, nil); len(list) != 1 || list[0].ID != ordinary.ID {
		t.Fatalf("TasksView = %+v", list)
	}
	tasks, runs, _, err := c.PeekSchedule(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 || tasks[0].ID != ordinary.ID {
		t.Fatalf("PeekSchedule tasks = %+v", tasks)
	}
	for _, r := range runs {
		if r.RefID == owner.ID {
			t.Fatalf("PeekSchedule leaked owner run: %+v", r)
		}
	}
	sc.Mu.Lock()
	missed := sc.MissedRuns(now.Add(-2 * time.Hour))
	sc.Mu.Unlock()
	if len(missed) != 1 || missed[0].RefID != ordinary.ID {
		t.Fatalf("MissedRuns = %+v", missed)
	}

	snap := prompts.Snapshot{Now: now}
	c.FillSnapshot(ctx, "", &snap)
	if snap.FollowupsTotal != 0 || snap.MissedTotal != 0 || len(snap.Missed) != 0 {
		t.Fatalf("snapshot leaked owner follow-up/miss: %+v", snap)
	}

	for _, path := range []string{
		"/api/v1/assistant/tasks",
		"/api/v1/assistant/routines",
		"/api/v1/assistant/followups",
	} {
		rec := request(c, http.MethodGet, path, "")
		body := rec.Body.String()
		if rec.Code != 200 || strings.Contains(body, owner.ID) || strings.Contains(body, "OKR collection") {
			t.Fatalf("%s exposed owner task: code=%d body=%s", path, rec.Code, body)
		}
	}

	rec := request(c, http.MethodGet, "/api/v1/assistant/runs?ref="+owner.ID, "")
	var byRef struct {
		Runs []ScheduleRun `json:"runs"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &byRef); err != nil {
		t.Fatalf("ref runs: %v body=%s", err, rec.Body.String())
	}
	if len(byRef.Runs) != 0 {
		t.Fatalf("runs?ref=owner = %+v", byRef.Runs)
	}
	rec = request(c, http.MethodGet, "/api/v1/assistant/runs", "")
	var all struct {
		Runs []ScheduleRun `json:"runs"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &all); err != nil {
		t.Fatal(err)
	}
	if len(all.Runs) != 1 || all.Runs[0].RefID != ordinary.ID {
		t.Fatalf("full runs list = %+v", all.Runs)
	}

	// Cold-store PeekSchedule branch: persist then drop the in-memory load.
	cold, _, _ := newBusyScheduleHarness(t, "unused")
	if err := cold.SaveLocked(&cold.sched, []Task{owner, ordinary}); err != nil {
		t.Fatal(err)
	}
	sc2 := &cold.sched
	sc2.Mu.Lock()
	sc2.Loaded = false
	sc2.Mu.Unlock()
	coldTasks, _, _, err := cold.PeekSchedule(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(coldTasks) != 1 || coldTasks[0].ID != ordinary.ID {
		t.Fatalf("cold PeekSchedule tasks = %+v", coldTasks)
	}
}

// TestLegacyOwnerTaskSurvivesRoutineWriteBackAndRestart verifies an ordinary
// routine-list PUT that omits the owner task writes the whole list back with
// the owner object untouched, and a reload from the store keeps it.
func TestLegacyOwnerTaskSurvivesRoutineWriteBackAndRestart(t *testing.T) {
	ctx := t.Context()
	owner := legacyOwnerTask("ot_keep", "b/k", false)
	ordinary := Task{ID: "morning", Title: "Morning", Prompt: "old", Repeat: RepeatDaily, Time: "09:00", Enabled: true}

	f := newFakeHubST().withMachine()
	c := newTestServiceSK(t, f)
	setTasks(c, owner, ordinary)

	rec := request(c, http.MethodPut, "/api/v1/assistant/routines",
		`{"routines":[{"id":"morning","title":"Morning","prompt":"new","time":"08:30","enabled":true}]}`)
	if rec.Code != 200 {
		t.Fatalf("routine write-back: %d %s", rec.Code, rec.Body.String())
	}
	kept, ok := taskByID(c, owner.ID)
	if !ok || kept.Title != owner.Title || !kept.At.Equal(owner.At) || kept.Owner == nil ||
		kept.Owner.Key != owner.Owner.Key || kept.Owner.Slot != owner.Owner.Slot ||
		kept.Owner.Direction != owner.Owner.Direction {
		t.Fatalf("owner task not preserved by routine write-back: %+v", kept)
	}
	edited, ok := taskByID(c, ordinary.ID)
	if !ok || edited.Prompt != "new" || edited.Time != "08:30" {
		t.Fatalf("ordinary routine edit not applied: %+v", edited)
	}

	// Restart: drop the in-memory list and load it from the settings store.
	sc := c.LoadSchedule(ctx)
	sc.Mu.Lock()
	sc.Loaded = false
	sc.Tasks = nil
	sc.Mu.Unlock()
	reloaded := c.LoadSchedule(ctx)
	if len(reloaded.Tasks) != 2 {
		t.Fatalf("restart must not drop owner tasks, got %d", len(reloaded.Tasks))
	}
	var found *Task
	for i := range reloaded.Tasks {
		if reloaded.Tasks[i].ID == owner.ID {
			found = &reloaded.Tasks[i]
		}
	}
	if found == nil || found.Owner == nil || found.Owner.Key != owner.Owner.Key ||
		found.Owner.Module != owner.Owner.Module || found.At != owner.At {
		t.Fatalf("owner marker lost after restart: %+v", found)
	}
}

// TestScriptReauthorizationRejectsOwnerTask covers the existing-task check
// and the post-approval reload/commit recheck.
func TestScriptReauthorizationRejectsOwnerTask(t *testing.T) {
	ctx := t.Context()
	c, h, dir := newScriptScheduleHarness(t, "node-1")

	owner := legacyOwnerTask("script-owner", "b/k", true)
	setTasks(c, owner)
	draft := sampleScriptTask(dir, proto.ScriptExitOnly, true, "true")
	draft.ID = owner.ID
	if _, err := c.AuthorizeScriptTask(ctx, "node-1", "owner-chat", draft); !errors.Is(err, ErrOwnedTask) {
		t.Fatalf("reauth existing owner = %v, want ErrOwnedTask", err)
	}
	if len(h.asked) != 0 {
		t.Fatalf("owner task must not reach the approval card, got %d asks", len(h.asked))
	}

	// A task that becomes owner while the approval card is open fails the
	// pre-commit reload and is never overwritten.
	race := sampleScriptTask(dir, proto.ScriptExitOnly, true, "true")
	race.ID = "script-race"
	setTasks(c, race)
	h.askFn = func(context.Context, proto.Interaction) (proto.Resolution, error) {
		sc := c.LoadSchedule(ctx)
		sc.Mu.Lock()
		if i := sc.IndexLocked(race.ID); i >= 0 {
			sc.Tasks[i].Owner = &taskOwner{Module: "task-workspace", Slot: "okr-collection", Key: "b/k"}
		}
		sc.Mu.Unlock()
		yes := true
		return proto.Resolution{Allow: &yes}, nil
	}
	if _, err := c.AuthorizeScriptTask(ctx, "node-1", "owner-chat", race); !errors.Is(err, errTaskEditGone) {
		t.Fatalf("commit recheck = %v, want errTaskEditGone", err)
	}
	after, ok := taskByID(c, race.ID)
	if !ok || after.Owner == nil || after.Script == nil || after.Script.Approval != nil {
		t.Fatalf("owner task was overwritten by reauthorization: %+v", after)
	}
}

// TestOrdinaryTasksStillScheduledShownAndRunnable is the positive control:
// non-module agent and approved script tasks keep due selection, display and
// execution.
func TestOrdinaryTasksStillScheduledShownAndRunnable(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 31, 10, 30, 0, 0, time.UTC)
	c, _, _ := newBusyScheduleHarness(t, "unused")
	ordinary := Task{ID: "ordinary", Title: "Check", Prompt: "check", Repeat: RepeatInterval,
		EveryMinutes: 30, Enabled: true, At: now.Add(-time.Minute), MachineID: "mac", SessionID: "s1"}
	setTasks(c, ordinary)
	sc := c.LoadSchedule(ctx)
	sc.Mu.Lock()
	batch := sc.planDue(now, time.UTC, catchUpPlannerChecks(false))
	sc.Mu.Unlock()
	if len(batch.due) != 1 || batch.due[0].t.ID != ordinary.ID {
		t.Fatalf("ordinary task not selected: %+v", batch.due)
	}
	if views := c.TaskViews(ctx); len(views) != 1 || views[0].ID != ordinary.ID {
		t.Fatalf("ordinary task missing from views: %+v", views)
	}

	// Approved ordinary script task still reaches the node executor.
	scriptC, h, dir := newScriptScheduleHarness(t, "node-1")
	script := sampleScriptTask(dir, proto.ScriptExitOnly, true, "true")
	script.ID = "ordinary-script"
	if _, err := scriptC.AuthorizeScriptTask(ctx, "node-1", "owner-chat", script); err != nil {
		t.Fatal(err)
	}
	if _, err := scriptC.RunTaskNow(ctx, script.ID, now); err != nil {
		t.Fatalf("ordinary script run: %v", err)
	}
	if h.rpcCalls.Load() != 1 {
		t.Fatalf("ordinary script execution reached node %d times, want 1", h.rpcCalls.Load())
	}
}
