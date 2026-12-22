//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func staleTimePtr(at time.Time) *time.Time { return &at }

func staleTestCandidate(t Todo, now time.Time) (string, int, bool) {
	return staleTodoCandidate(t, now, defaultStaleTodoAfter)
}

func TestStaleTodoEarlyCandidateAndGenericDueSemantics(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	due := now.Add(48 * time.Hour)
	for _, tc := range []struct {
		name             string
		age, threshold   time.Duration
		dueAt            *time.Time
		dueDate, waiting string
		want             bool
	}{
		{"seven hours no due", 7 * time.Hour, 24 * time.Hour, nil, "", "", true},
		{"seven hours due moment", 7 * time.Hour, 24 * time.Hour, &due, "", "", false},
		{"seven hours trimmed due date", 7 * time.Hour, 24 * time.Hour, nil, " 2026-12-19 ", "", false},
		{"seven hours waiting", 7 * time.Hour, 24 * time.Hour, nil, "", db.WaitingKindExternal, false},
		{"30h due keeps 24h generic", 30 * time.Hour, 24 * time.Hour, &due, "", "", true},
		{"80h due keeps briefing", 80 * time.Hour, 72 * time.Hour, nil, "2026-12-19", "", true},
		{"180h due keeps owner ladder", 180 * time.Hour, 168 * time.Hour, &due, "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at := now.Add(-tc.age)
			task := Todo{ID: "todo_due_semantics", CreatedAt: at, UpdatedAt: at, DueAt: tc.dueAt, DueDate: tc.dueDate, WaitingKind: tc.waiting}
			_, _, got := staleTodoCandidate(task, now, tc.threshold)
			failSupervisionIf(t, got != tc.want, "candidate = %v, want %v", got, tc.want)
		})
	}
}

func TestStaleTodoAfterSetting(t *testing.T) {
	if got := staleTodoAfterOf(Settings{}); got != 24*time.Hour {
		t.Fatalf("default threshold = %s, want 24h", got)
	}
	short := 1
	if got := staleTodoAfterOf(Settings{StaleTodoAfterMinutes: &short}); got != time.Minute {
		t.Fatalf("configured threshold = %s, want 1m", got)
	}
	for _, invalid := range []int{0, -1, 10081} {
		n := invalid
		if got := staleTodoAfterOf(Settings{StaleTodoAfterMinutes: &n}); got != 24*time.Hour {
			t.Fatalf("invalid threshold %d = %s, want 24h fallback", invalid, got)
		}
	}
}

func TestStaleTodoCandidateNeverStartedAndSuppressedWaits(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	old := now.Add(-48 * time.Hour)
	base := Todo{ID: "todo_stale", Title: "Never started", CreatedAt: old, UpdatedAt: old}

	if key, minutes, ok := staleTestCandidate(base, now); !ok || key == "" || minutes < 48*60 {
		t.Fatalf("never-started old to-do = %q, %d, %v; want one stale candidate", key, minutes, ok)
	}
	fresh := base
	fresh.CreatedAt, fresh.UpdatedAt = now.Add(-time.Hour), now.Add(-time.Hour)
	if _, _, ok := staleTestCandidate(fresh, now); ok {
		t.Fatal("a fresh to-do must not be stale")
	}

	cases := map[string]func(*Todo){
		"active agent": func(v *Todo) {
			v.Agents = []TodoAgent{{LinkedAt: old}}
		},
		"parked review": func(v *Todo) {
			v.Supervision = &Supervision{State: reviewParked, UpdatedAt: old, Reviews: []TaskReview{{At: old, Verdict: reviewParked}}}
		},
		"needs_user review with stale running projection": func(v *Todo) {
			// Deliberately no execution_state field is consulted: this models the persisted disagreement where the
			// board still says running but the latest review asks the owner and no Agent link remains.
			v.Supervision = &Supervision{State: "", UpdatedAt: old, Reviews: []TaskReview{{At: old, Verdict: reviewNeedsUser}}}
		},
		"pending review": func(v *Todo) {
			v.Supervision = &Supervision{State: reviewPending, UpdatedAt: old}
		},
		"structured external wait":    func(v *Todo) { v.WaitingKind = db.WaitingKindExternal },
		"structured owner decision":   func(v *Todo) { v.WaitingKind = db.WaitingKindOwnerDecision },
		"future reminder":             func(v *Todo) { v.RemindAt = staleTimePtr(now.Add(24 * time.Hour)) },
		"external responsible person": func(v *Todo) { v.Responsible = &TodoResponsible{Kind: db.ResponsiblePerson, Name: "owner"} },
		"someday":                     func(v *Todo) { v.SomedayUntil = staleTimePtr(now.Add(7 * 24 * time.Hour)) },
		"explicit personal note":      func(v *Todo) { v.ItemType = db.ItemTypePersonal },
		"runtime wait":                func(v *Todo) { v.WaitState = &assistantwire.TaskWaitState{} },
		"after prerequisite graph":    func(v *Todo) { v.After = []string{"todo_dependency"} },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			candidate := base
			mutate(&candidate)
			if _, _, ok := staleTestCandidate(candidate, now); ok {
				t.Fatalf("%s must suppress stale supervision", name)
			}
		})
	}

	released := base
	released.Agents = []TodoAgent{{LinkedAt: old.Add(-time.Hour), ReleasedAt: staleTimePtr(old)}}
	if _, _, ok := staleTestCandidate(released, now); !ok {
		t.Fatal("released Agents are not a current next step")
	}
	reminded := base
	reminded.RemindAt, reminded.RemindedAt = staleTimePtr(old), staleTimePtr(old.Add(time.Hour))
	if _, _, ok := staleTestCandidate(reminded, now); !ok {
		t.Fatal("a reminder already pushed long ago is not a future check")
	}
	pastUnclaimed := base
	pastUnclaimed.RemindAt = staleTimePtr(now.Add(-time.Hour))
	if _, _, ok := staleTestCandidate(pastUnclaimed, now); !ok {
		t.Fatal("an overdue reminder timestamp is not a future next check")
	}
}

func TestStaleTodoDoesNotTrustRunningExecutionProjectionOverLatestNeedsUser(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	old := now.Add(-96 * time.Hour)
	// execution_state=running is deliberately not represented on assistant.Todo: the scanner must not infer activity
	// from it. The durable latest review and absence of current Agent links are authoritative.
	task := Todo{ID: "todo_stale_running_projection", CreatedAt: old, UpdatedAt: old}
	task.Supervision = &Supervision{State: "", UpdatedAt: old, Reviews: []TaskReview{{At: old, Verdict: reviewNeedsUser}}}
	if _, _, ok := staleTestCandidate(task, now); ok {
		t.Fatal("latest needs_user review was ignored because execution_state may still say running")
	}
	task.Supervision.State = reviewRework
	task.Supervision.Reviews = []TaskReview{{At: old, Verdict: reviewRework}}
	if _, _, ok := staleTestCandidate(task, now); !ok {
		t.Fatal("rework with no Agent or next step should remain stale despite a historically running projection")
	}
}

func TestStaleTodoBaselineIgnoresLifecycleClockAndResetsOnRealChange(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	old := now.Add(-72 * time.Hour)
	task := Todo{ID: "todo_old", CreatedAt: old, UpdatedAt: old}
	// Lifecycle review_at/last_reviewed_at/review_count are not projected onto assistant.Todo at all; the DB renewal
	// query also leaves todos.updated_at untouched. Neither can renew this baseline.
	key, _, ok := staleTestCandidate(task, now)
	if !ok {
		t.Fatal("lifecycle review_at renewal must not make an unchanged to-do fresh")
	}

	reopened := task
	reopened.ReopenedAt = staleTimePtr(now.Add(-time.Hour))
	if got := staleTodoBaseline(reopened); !got.Equal(*reopened.ReopenedAt) {
		t.Fatalf("baseline after reopen = %s, want %s", got, *reopened.ReopenedAt)
	}
	if _, _, ok := staleTestCandidate(reopened, now); ok {
		t.Fatal("reopen starts a new stagnation phase")
	}

	restored := task
	restored.RestoredAt = staleTimePtr(now.Add(-time.Hour))
	if _, _, ok := staleTestCandidate(restored, now); ok {
		t.Fatal("restore starts a new phase")
	}
	followed := task
	followed.Supervision = &Supervision{UpdatedAt: old, FollowedUpAt: staleTimePtr(now.Add(-time.Hour))}
	if _, _, ok := staleTestCandidate(followed, now); ok {
		t.Fatal("a real supervisor follow-up starts a new phase")
	}

	edited := task
	edited.UpdatedAt = now.Add(-25 * time.Hour)
	nextKey, _, ok := staleTestCandidate(edited, now)
	if !ok || nextKey == key {
		t.Fatalf("real edit phase key = %q, old %q, ok=%v; want a new key", nextKey, key, ok)
	}
}

func queuedStaleSignal(t *testing.T, s *Service, id string) superviseSignal {
	t.Helper()
	s.supervise.mu.Lock()
	defer s.supervise.mu.Unlock()
	g, ok := s.supervise.pending[id+"|"+sigStaleTodo]
	if !ok {
		t.Fatalf("no queued stale signal for %s: %+v", id, s.supervise.pending)
	}
	return g
}

func TestStaleTodoAfterSettingProfilePut(t *testing.T) {
	s := newTestService(t, newFakeHub().withMachine())
	put := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/assistant", strings.NewReader(body)))
		return rec
	}
	for _, body := range []string{`{"stale_todo_after_minutes":0}`, `{"stale_todo_after_minutes":10081}`, `{"stale_todo_after_minutes":1.5}`} {
		if rec := put(body); rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid PUT %s: %d %s", body, rec.Code, rec.Body.String())
		}
	}
	if rec := put(`{"stale_todo_after_minutes":1,"stale_todo_unstarted_after_minutes":90}`); rec.Code != http.StatusOK {
		t.Fatalf("valid PUT: %d %s", rec.Code, rec.Body.String())
	}
	if got := staleTodoAfterOf(s.settings(context.Background())); got != time.Minute {
		t.Fatalf("persisted threshold = %s, want 1m", got)
	}
	if got := s.settings(context.Background()).StaleTodoUnstartedAfterMinutes; got == nil || *got != 90 {
		t.Fatalf("early threshold was not persisted: %v", got)
	}
	get := httptest.NewRecorder()
	s.ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/api/v1/assistant", nil))
	var profile map[string]any
	if get.Code != http.StatusOK || json.Unmarshal(get.Body.Bytes(), &profile) != nil {
		t.Fatalf("GET profile: %d %s", get.Code, get.Body.String())
	}
	if profile["stale_todo_unstarted_after_minutes"] != float64(90) {
		t.Fatalf("GET early threshold = %v, want 90", profile["stale_todo_unstarted_after_minutes"])
	}
}

func TestStaleTodoSettingSwitchAndLadderValidation(t *testing.T) {
	s := newTestService(t, newFakeHub().withMachine())
	put := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/assistant", strings.NewReader(body)))
		return rec
	}
	for _, body := range []string{
		`{"stale_todo_after_minutes":0}`,
		`{"stale_todo_brief_after_minutes":10081}`,
		`{"stale_todo_owner_after_minutes":1.5}`,
	} {
		if rec := put(body); rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid PUT %s: %d %s", body, rec.Code, rec.Body.String())
		}
	}
	if rec := put(`{"stale_todo_after_minutes":1440,"stale_todo_brief_after_minutes":4320,"stale_todo_owner_after_minutes":10080}`); rec.Code != http.StatusOK {
		t.Fatalf("default ladder PUT: %d %s", rec.Code, rec.Body.String())
	}
	for _, body := range []string{
		`{"stale_todo_brief_after_minutes":1000}`,
		`{"stale_todo_owner_after_minutes":4000}`,
		`{"stale_todo_after_minutes":5000}`,
	} {
		if rec := put(body); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "ordered") {
			t.Fatalf("unordered PUT %s: %d %s", body, rec.Code, rec.Body.String())
		}
	}
	if rec := put(`{"stale_todo_enabled":false,"stale_todo_after_minutes":2,"stale_todo_brief_after_minutes":3,"stale_todo_owner_after_minutes":4}`); rec.Code != http.StatusOK {
		t.Fatalf("valid custom ladder PUT: %d %s", rec.Code, rec.Body.String())
	}
	cfg := s.settings(context.Background())
	if staleTodoEnabled(cfg) {
		t.Fatal("explicit false did not disable stale todo")
	}
	got := staleTodoThresholdsOf(cfg)
	if got.Supervisor != 2*time.Minute || got.Brief != 3*time.Minute || got.Owner != 4*time.Minute {
		t.Fatalf("custom ladder = %+v", got)
	}
}

func TestStaleTodoDisabledSkipsSweepAndQueuedDelivery(t *testing.T) {
	ctx := context.Background()
	s, _ := newQuietServiceOn(t, &memStore{})
	now := time.Now().UTC()
	old := now.Add(-30 * time.Hour)
	task := Todo{ID: "todo_stale_disabled", Title: "Disabled", CreatedAt: old, UpdatedAt: old}
	installStaleTestTodo(s, task)
	off := false
	setSettings(t, s, func(v *Settings) { v.StaleTodoEnabled = &off })
	s.sweepStaleTodos(ctx, now)
	if _, ok := s.supervise.pending[task.ID+"|"+sigStaleTodo]; ok {
		t.Fatal("disabled stale sweep queued a signal")
	}

	on := true
	setSettings(t, s, func(v *Settings) { v.StaleTodoEnabled = &on })
	s.supervise.staleTodoMu.Lock()
	s.supervise.lastStaleSweep = time.Time{}
	s.supervise.staleTodoMu.Unlock()
	s.sweepStaleTodos(ctx, now)
	g := queuedStaleSignal(t, s, task.ID)
	setSettings(t, s, func(v *Settings) { v.StaleTodoEnabled = &off })
	if current, err := s.staleTodoSignalCurrent(ctx, g, now); err != nil || current {
		t.Fatalf("disabled queued signal remained current: %v, %v", current, err)
	}
	if _, ok := s.digestEntry(ctx, g, testWeb); ok {
		t.Fatal("disabled stale signal produced a digest entry")
	}
}

func TestStaleEarlySweepRoutesToDirectionAndDueChangeClearsSignal(t *testing.T) {
	ctx := context.Background()
	s, f := newQuietServiceOn(t, &memStore{})
	now, at := time.Now().UTC(), time.Now().UTC().Add(-7*time.Hour)
	task := Todo{ID: "todo_early_no_due", Title: "Early no due", CreatedAt: at, UpdatedAt: at, DirectionID: "dir1", Origin: "conv1"}
	installStaleTestTodo(s, task)
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "dir1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	s.sweepStaleTodos(ctx, now)
	g := queuedStaleSignal(t, s, task.ID)
	failSupervisionIf(t, g.To != "dir1", "early signal routed to %q, want dir1", g.To)
	entry, ok, retry := s.staleTodoDigestEntry(ctx, g, testWeb)
	failSupervisionIf(t, !ok || retry || !strings.Contains(entry.Detail, "direction=dir1") || !strings.Contains(entry.Detail, "supervisor=dir1"), "ownership detail: ok=%v retry=%v entry=%+v", ok, retry, entry)
	task.DueAt = staleTimePtr(now.Add(24 * time.Hour))
	installStaleTestTodo(s, task)
	current, err := s.staleTodoSignalCurrent(ctx, g, now)
	failSupervisionIf(t, err != nil || current, "due addition did not clear signal: current=%v err=%v", current, err)
}

func TestStaleTodoConfiguredThresholdCanBeShortened(t *testing.T) {
	ctx := context.Background()
	s, _ := newQuietServiceOn(t, &memStore{})
	one := 1
	setSettings(t, s, func(v *Settings) { v.StaleTodoAfterMinutes = &one })
	now := time.Now().UTC()
	task := Todo{ID: "todo_short_threshold", Title: "Short threshold", CreatedAt: now.Add(-2 * time.Minute), UpdatedAt: now.Add(-2 * time.Minute)}
	installStaleTestTodo(s, task)
	s.sweepStaleTodos(ctx, now)
	if g := queuedStaleSignal(t, s, task.ID); g.Minutes < 2 {
		t.Fatalf("stale signal minutes = %d, want at least 2", g.Minutes)
	}
}

func TestStaleScheduledFollowupSuppression(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	loc := time.UTC
	tests := []struct {
		name string
		task schedule.Task
		want bool
	}{
		{name: "unbound", task: schedule.Task{Enabled: true, Repeat: schedule.RepeatOnce, At: now.Add(time.Hour)}},
		{name: "disabled", task: schedule.Task{TodoID: "todo_x", Enabled: false, Repeat: schedule.RepeatOnce, At: now.Add(time.Hour)}},
		{name: "completed once", task: schedule.Task{TodoID: "todo_x", Enabled: false, Repeat: schedule.RepeatOnce, LastRun: now.Add(-time.Hour)}},
		{name: "future once", task: schedule.Task{TodoID: "todo_x", Enabled: true, Repeat: schedule.RepeatOnce, At: now.Add(time.Hour)}, want: true},
		{name: "overdue enabled still owned by scheduler", task: schedule.Task{TodoID: "todo_x", Enabled: true, Repeat: schedule.RepeatOnce, At: now.Add(-time.Hour)}, want: true},
		{name: "daily", task: schedule.Task{TodoID: "todo_x", Enabled: true, Repeat: schedule.RepeatDaily, Time: "10:00"}, want: true},
		{name: "until passed", task: schedule.Task{TodoID: "todo_x", Enabled: true, Repeat: schedule.RepeatInterval, At: now.Add(time.Hour), Until: now.Add(-time.Hour)}},
		{name: "next at until", task: schedule.Task{TodoID: "todo_x", Enabled: true, Repeat: schedule.RepeatInterval, At: now.Add(time.Hour), Until: now.Add(time.Hour)}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.task.NextRunActive(now, loc, true); got != tc.want {
				t.Fatalf("NextRunActive = %v, want %v", got, tc.want)
			}
		})
	}

	ctx := context.Background()
	st := &memStore{}
	if err := st.PutSetting(ctx, schedule.TasksKey, []schedule.Task{{ID: "followup_linked", TodoID: "todo_stale_schedule", Enabled: true, Repeat: schedule.RepeatOnce, At: now.Add(time.Hour)}}); err != nil {
		t.Fatal(err)
	}
	s, _ := newQuietServiceOn(t, st)
	old := now.Add(-30 * time.Hour)
	installStaleTestTodo(s, Todo{ID: "todo_stale_schedule", Title: "Linked follow-up", CreatedAt: old, UpdatedAt: old})
	s.sweepStaleTodos(ctx, now)
	if _, ok := s.supervise.pending["todo_stale_schedule|"+sigStaleTodo]; ok {
		t.Fatal("to-do with a linked scheduled follow-up was reported stale")
	}

	tasks, _, _, err := s.schedule().PeekSchedule(ctx)
	if err != nil || len(tasks) != 1 {
		t.Fatalf("peek schedule: %d, %v", len(tasks), err)
	}
	tasks[0].Enabled = false
	if err := st.PutSetting(ctx, schedule.TasksKey, tasks); err != nil {
		t.Fatal(err)
	}
	// A loaded component owns its in-memory state; seed the disabled task through it rather than assuming the store
	// write mutates the snapshot returned by PeekSchedule.
	if sc, err := s.schedule().LockedSchedule(ctx); err == nil {
		sc.Tasks[0].Enabled = false
		sc.Mu.Unlock()
	}
	s.supervise.staleTodoMu.Lock()
	s.supervise.lastStaleSweep = time.Time{}
	s.supervise.staleTodoMu.Unlock()
	s.sweepStaleTodos(ctx, now.Add(6*time.Minute))
	queuedStaleSignal(t, s, "todo_stale_schedule")
}

func TestStaleTodoOwnerEscalationAtConfiguredThreshold(t *testing.T) {
	ctx := context.Background()
	st := &memStore{}
	s, f := newQuietServiceOn(t, st)
	now := time.Now().UTC()
	supervisor := "conv1"
	one, two := 1, 2
	setSettings(t, s, func(v *Settings) {
		v.Main = supervisor
		v.StaleTodoAfterMinutes = &one
		v.StaleTodoBriefAfterMinutes = &one
		v.StaleTodoOwnerAfterMinutes = &two
	})
	old := now.Add(-3 * time.Minute)
	task := Todo{ID: "todo_stale_owner", Title: "Owner escalation", Origin: supervisor, CreatedAt: old, UpdatedAt: old}
	installStaleTestTodo(s, task)
	s.sweepStaleTodos(ctx, now)
	current, _ := s.todoNow(task.ID)
	if current.DoneAt != nil || current.Cancelled() || len(current.Agents) != 0 {
		t.Fatalf("stale escalation dispatched or closed the to-do: %+v", current)
	}
	var seen map[string]string
	if _, err := st.Setting(ctx, staleOwnerEscalationsKey, &seen); err != nil || seen[task.ID] == "" {
		t.Fatalf("owner escalation receipt missing: %v, %+v", err, seen)
	}
	if pushes := f.pushed(); len(s.notifs.items) != 1 || len(pushes) != 1 || pushes[0].Asked || pushes[0].RelatedKey != "stale-todo:"+task.ID {
		t.Fatalf("wanted one routine push and one record, got %+v, %+v", pushes, s.notifs.items)
	}

	// A repeated scan must not repeat the notice.
	before := len(s.notifs.items)
	s.sweepStaleTodos(ctx, now.Add(6*time.Minute))
	var again map[string]string
	_, _ = st.Setting(ctx, staleOwnerEscalationsKey, &again)
	if again[task.ID] != seen[task.ID] {
		t.Fatalf("repeat scan changed owner phase: %q -> %q", seen[task.ID], again[task.ID])
	}
	if after := len(s.notifs.items); after != before {
		t.Fatalf("repeat scan added notifications: %d -> %d", before, after)
	}

	// The receipt is durable: a replacement Service must not notify the same phase again.
	restarted, _ := newQuietServiceOn(t, st)
	installStaleTestTodo(restarted, task)
	restarted.sweepStaleTodos(ctx, now.Add(12*time.Minute))
	if len(restarted.notifs.items) != 0 {
		t.Fatalf("replacement Service repeated an acknowledged owner phase: %d", len(restarted.notifs.items))
	}

	// Switching the feature off suppresses an old item even past the owner threshold.
	off := false
	setSettings(t, restarted, func(v *Settings) { v.StaleTodoEnabled = &off })
	restarted.supervise.staleTodoMu.Lock()
	restarted.supervise.lastStaleSweep = time.Time{}
	restarted.supervise.staleTodoMu.Unlock()
	restarted.sweepStaleTodos(ctx, now.Add(18*time.Minute))
	if len(restarted.notifs.items) != 0 {
		t.Fatal("disabled owner escalation sent a notification")
	}
}

func TestStaleTodoPersonaSettingsValidationAndLadder(t *testing.T) {
	ctx := context.Background()
	s, _ := newQuietServiceOn(t, &memStore{})
	byKey := map[string]staleTodoSettingSpec{}
	for _, spec := range staleTodoSettingSpecs {
		byKey[spec.key] = spec
	}
	change, err := s.setStaleTodoSetting(ctx, byKey["assistant.stale_todo_enabled"], json.RawMessage(`null`))
	if err == nil || change != nil {
		t.Fatalf("null bool accepted: %+v, %v", change, err)
	}
	change, err = s.setStaleTodoSetting(ctx, byKey["assistant.stale_todo_brief_after_minutes"], json.RawMessage(`1000`))
	if err != nil || change == nil || change.apply == nil {
		t.Fatalf("valid setter preparation failed: %+v, %v", change, err)
	}
	if _, err := change.apply(ctx); err == nil || !strings.Contains(err.Error(), "ordered") {
		t.Fatalf("persona_settings apply bypassed ladder: %v", err)
	}
	if got := s.settings(ctx).StaleTodoBriefAfterMinutes; got != nil {
		t.Fatalf("rejected ladder changed stored setting to %v", *got)
	}
	change, err = s.setStaleTodoSetting(ctx, byKey["assistant.stale_todo_brief_after_minutes"], json.RawMessage(`5000`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := change.apply(ctx); err != nil {
		t.Fatalf("ordered persona setting failed: %v", err)
	}
}

func TestStaleTodoDedupSurvivesDigestWindowAndChangesWithPhase(t *testing.T) {
	ctx := context.Background()
	s, _ := newQuietServiceOn(t, &memStore{})
	on := true
	window := 5
	setSettings(t, s, func(v *Settings) {
		v.SupervisionDigestEnabled = &on
		v.SupervisionDedupWindowMinutes = &window
	})
	now := time.Now().UTC()
	entry := prompts.SuperviseEntry{ID: "todo_stale", Kind: sigStaleTodo}
	first := superviseSignal{Todo: "todo_stale", Kind: sigStaleTodo, Key: "phase-a"}
	out, kept, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{entry}, []superviseSignal{first}, now)
	if err != nil || len(out) != 1 {
		t.Fatalf("first stale reservation = %d, %v", len(out), err)
	}
	s.supervise.dedupMu.Lock()
	s.ackSupervisionDedupLocked(ctx, kept)
	s.supervise.dedupMu.Unlock()
	out, _, _, err = s.reserveSupervision(ctx, []prompts.SuperviseEntry{entry}, []superviseSignal{first}, now.Add(time.Hour))
	if err != nil || len(out) != 0 {
		t.Fatalf("same stagnation phase repeated after digest window: %d, %v", len(out), err)
	}
	next := first
	next.Key = "phase-b"
	out, _, _, err = s.reserveSupervision(ctx, []prompts.SuperviseEntry{entry}, []superviseSignal{next}, now.Add(2*time.Hour))
	if err != nil || len(out) != 1 {
		t.Fatalf("new phase was suppressed by old key: %d, %v", len(out), err)
	}
}

func TestStaleTodoSweepDedupRestartAndNewPhase(t *testing.T) {
	ctx := context.Background()
	st := &memStore{}
	now := time.Now().UTC()
	old := now.Add(-48 * time.Hour)
	task := Todo{ID: "todo_never_started", Title: "Never started", CreatedAt: old, UpdatedAt: old}
	s, _ := newQuietServiceOn(t, st)
	installStaleTestTodo(s, task)

	s.sweepStaleTodos(ctx, now)
	first := queuedStaleSignal(t, s, task.ID)
	s.supervise.staleTodoMu.Lock()
	s.supervise.lastStaleSweep = time.Time{}
	s.supervise.staleTodoMu.Unlock()
	s.sweepStaleTodos(ctx, now.Add(time.Minute))
	if again := queuedStaleSignal(t, s, task.ID); again.Key != first.Key {
		t.Fatalf("repeat scan changed key %q -> %q", first.Key, again.Key)
	}

	entry := prompts.SuperviseEntry{ID: task.ID, Kind: sigStaleTodo}
	out, kept, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{entry}, []superviseSignal{first}, now)
	if err != nil || len(out) != 1 || len(kept) != 1 {
		t.Fatalf("reserve stale = %d/%d, %v", len(out), len(kept), err)
	}
	s.supervise.dedupMu.Lock()
	s.ackSupervisionDedupLocked(ctx, kept)
	s.supervise.dedupMu.Unlock()

	// A replacement manager shares the durable settings and must not repeat an acknowledged phase, even after the
	// ordinary 30-minute dedup window. Production also fences concurrent writers with the manager writer lease.
	restarted, _ := newQuietServiceOn(t, st)
	installStaleTestTodo(restarted, task)
	restarted.sweepStaleTodos(ctx, now.Add(2*time.Hour))
	rescanned := queuedStaleSignal(t, restarted, task.ID)
	if rescanned.Key != first.Key {
		t.Fatalf("restart changed stagnation key %q -> %q", first.Key, rescanned.Key)
	}
	out, _, _, err = restarted.reserveSupervision(ctx, []prompts.SuperviseEntry{entry}, []superviseSignal{rescanned}, now.Add(2*time.Hour))
	if err != nil || len(out) != 0 {
		t.Fatalf("restart repeated acknowledged stale phase: %d, %v", len(out), err)
	}

	// A current owner decision makes an already queued wake moot.
	s.todos.mu.Lock()
	current := s.todos.todos[task.ID]
	current.Supervision = &Supervision{State: reviewNeedsUser, UpdatedAt: now, Reviews: []TaskReview{{At: now, Verdict: reviewNeedsUser}}}
	s.todos.mu.Unlock()
	if _, ok := s.digestEntry(ctx, first, testWeb); ok {
		t.Fatal("stale signal survived a newer needs_user review")
	}

	// The wait ends with a real edit at changedAt. Once that new phase crosses the threshold, one new key is allowed.
	changedAt := now.Add(time.Hour)
	s.todos.mu.Lock()
	current.WaitingKind = db.WaitingKindExternal
	current.Supervision = nil
	current.UpdatedAt = changedAt
	s.todos.mu.Unlock()
	s.sweepStaleTodos(ctx, changedAt.Add(25*time.Hour))
	s.supervise.mu.Lock()
	delete(s.supervise.pending, first.id())
	s.supervise.mu.Unlock()
	s.sweepStaleTodos(ctx, changedAt.Add(25*time.Hour+6*time.Minute))
	if _, ok := s.supervise.pending[first.id()]; ok {
		t.Fatal("structured wait must suppress stale sweep")
	}

	s.todos.mu.Lock()
	current.WaitingKind = ""
	s.todos.mu.Unlock()
	later := changedAt.Add(26 * time.Hour)
	s.sweepStaleTodos(ctx, later)
	second := queuedStaleSignal(t, s, task.ID)
	if second.Key == first.Key {
		t.Fatal("real state change did not start a new stagnation key")
	}
}

func TestStaleTodoPostgresDigestAndDedup(t *testing.T) {
	ctx := context.Background()
	database := todoTestDB(t)
	s, f := newQuietServiceOn(t, database)
	one := 1
	setSettings(t, s, func(v *Settings) {
		v.Main = "conv1"
		v.StaleTodoAfterMinutes = &one
	})
	now := time.Now().UTC()
	old := now.Add(-3 * time.Minute)
	const id = "todo_stale_e2e_live"
	if err := database.CreateTodo(ctx, db.TodoRow{ID: id, Title: "STALE-E2E 隔离验收测试待办",
		Notes: "temporary isolated acceptance row", Origin: "conv1", CreatedAt: old, UpdatedAt: old}); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateTodo(ctx, db.TodoRow{ID: "todo_stale_e2e_fresh", Title: "STALE-E2E 新待办",
		Origin: "conv1", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	reloadTodos(t, s)
	s.sweepStaleTodos(ctx, now)
	g := queuedStaleSignal(t, s, id)
	if _, _, ok := staleTodoCandidate(todoNow(s, "todo_stale_e2e_fresh"), now, time.Minute); ok {
		t.Fatal("fresh test to-do must not be stale")
	}
	dispatchSupervisionNow(t, s, g)
	var reminder string
	for _, text := range f.noticesTo("conv1") {
		if strings.Contains(text, id) || strings.Contains(text, "STALE-E2E") {
			reminder = text
		}
	}
	if reminder == "" || !strings.Contains(reminder, "stale_todo") || !strings.Contains(reminder, "分钟没有记录到待办更新") || strings.Contains(reminder, "至少 24 小时") {
		t.Fatalf("wrong stale reminder for a one-minute threshold: %s", reminder)
	}
	t.Logf("POSTGRES_REMINDER_TEXT:\n%s", reminder)
	before := len(f.noticesTo("conv1"))
	s.supervise.staleTodoMu.Lock()
	s.supervise.lastStaleSweep = time.Time{}
	s.supervise.staleTodoMu.Unlock()
	s.sweepStaleTodos(ctx, now.Add(6*time.Minute))
	s.sendDigest(ctx)
	if got := len(f.noticesTo("conv1")); got != before {
		t.Fatalf("repeat scan sent another reminder: notices %d -> %d", before, got)
	}
	var dedup map[string]superviseFingerprint
	if _, err := database.Setting(ctx, superviseDedupKey, &dedup); err != nil {
		t.Fatal(err)
	}
	found := false
	for key, fp := range dedup {
		if strings.Contains(key, id) && fp.Stale && fp.Todo == id {
			found = true
			t.Logf("E2E_DEDUP key=%s at=%s phase=%s", key, fp.At.Format(time.RFC3339), fp.Key)
		}
	}
	if !found {
		t.Fatalf("durable stale fingerprint missing for %s: %#v", id, dedup)
	}

	// A new Service loads the same Postgres settings, as a manager replacement would. The old stagnation phase must
	// stay acknowledged rather than being delivered again after the in-memory queue and throttle are gone.
	restarted, rf := newQuietServiceOn(t, database)
	setSettings(t, restarted, func(v *Settings) {
		v.Main = "conv1"
		v.StaleTodoAfterMinutes = &one
	})
	reloadTodos(t, restarted)
	restarted.sweepStaleTodos(ctx, time.Now().UTC().Add(7*time.Minute))
	restarted.sendDigest(ctx)
	for _, text := range rf.noticesTo("conv1") {
		if strings.Contains(text, "stale_todo") && strings.Contains(text, id) {
			t.Fatalf("replacement Service repeated an acknowledged stale phase: %s", text)
		}
	}
}

func TestStaleTodoPostgresTriage(t *testing.T) {
	ctx, database := t.Context(), todoTestDB(t)
	s, f := newQuietServiceOn(t, database)
	stopSupervisionTimers(s)
	setSettings(t, s, func(v *Settings) { v.Main, v.SupervisionTriage = "conv1", new(true) })
	old := time.Now().Add(-30 * time.Hour)
	task := Todo{ID: "todo_stale_triage", Title: "Check shipment", Origin: "conv1", CreatedAt: old, UpdatedAt: old}
	installStaleTestTodo(s, task)
	s.sweepStaleTodos(ctx, time.Now())
	g := queuedStaleSignal(t, s, task.ID)
	dispatchSupervisionNow(t, s, g)
	dispatchSupervisionNow(t, s, g)
	rows, err := database.DeferredSupervision(ctx, old, time.Now().Add(time.Second))
	if err != nil || len(rows) != 1 || rows[0].TodoID != task.ID || rows[0].Signal != sigStaleTodo || rows[0].Decision != supervisionDefer {
		t.Fatalf("expected one saved deferral after retry: %+v, %v", rows, err)
	}
	if got := f.noticesTo("conv1"); len(got) != 0 {
		t.Fatalf("deferred stale check woke main: %v", got)
	}

	// A saved wake for another to-do must yield to a newly scheduled reminder.
	task.ID = "todo_triage_recheck"
	installStaleTestTodo(s, task)
	key, _, _ := staleTodoCandidate(task, time.Now(), defaultStaleTodoAfter)
	g = superviseSignal{Todo: task.ID, Kind: sigStaleTodo, Key: key}
	row := db.SupervisionTriageRow{ID: supervisionTriageID(g), TodoID: task.ID, Signal: g.Kind, SignalKey: g.Key,
		Recipient: "conv1", Decision: supervisionWake, Reason: "Time sensitive", At: time.Now()}
	if _, err := database.SaveSupervisionTriage(ctx, []db.SupervisionTriageRow{row}); err != nil {
		t.Fatal(err)
	}
	entry := prompts.SuperviseEntry{ID: task.ID, Kind: g.Kind}
	check := func(want int) {
		t.Helper()
		out, kept := s.screenModelSupervision(ctx, "conv1", []prompts.SuperviseEntry{entry}, []superviseSignal{g}, time.Now(), time.Time{})
		if len(out) != want || len(kept) != want {
			t.Fatalf("got %d entries and %d signals, want %d of each", len(out), len(kept), want)
		}
	}
	check(1)
	next := time.Now().Add(time.Hour)
	task.RemindAt = &next
	installStaleTestTodo(s, task)
	check(0)
}
