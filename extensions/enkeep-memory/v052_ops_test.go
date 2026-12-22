package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type opsMockModel struct {
	mu         sync.Mutex
	mergeCalls int
	onMerge    func(callNum int)
}

func (m *opsMockModel) Complete(_ context.Context, r model.Request) (model.Response, error) {
	if r.Step == "merge" {
		m.mu.Lock()
		m.mergeCalls++
		n := m.mergeCalls
		cb := m.onMerge
		m.mu.Unlock()
		if cb != nil {
			cb(n)
		}
		return model.Response{Text: `{"kinds":[]}`}, nil
	}
	switch r.Step {
	case "abstract":
		return model.Response{Text: `{"abstracts":[]}`}, nil
	case "review":
		return model.Response{Text: `{"answers":[]}`}, nil
	case "cards":
		return model.Response{Text: `{"lines":[],"skip":[],"advice":""}`}, nil
	default:
		return model.Response{Text: `{"decisions":[]}`}, nil
	}
}

func waitUntilIdle(t *testing.T, a *app, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if a.runningNow() == "" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for app run to finish (still running: %q)", a.runningNow())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestPauseBackgroundAndEmptySchedule covers:
//  1. daily_at="" / weekly_at="" disabling automatic scheduling;
//  2. pause_background=true skipping all automatic background tasks in tick() while memory.entries,
//     enkeep-memory-health UI (wire.CheckView clean), enkeep_rerun_status, and enkeep_resettle_preview stay 100% available;
//  3. hot-toggling pause_background=true mid-RunWeekly checkpointing & pausing gracefully at a safe batch boundary
//     and resuming cleanly once unpaused;
//  4. S11->S12 crash boundary: tick() resumes S12a/S12b/S12c even when State.Runs already contains a weekly record.
func TestPauseBackgroundAndEmptySchedule(t *testing.T) {
	// Monday 2026-11-09 06:00 UTC -> both daily (03:30) and weekly (Monday 05:30, lastWeek=2026-W45) are due.
	monday6am := time.Date(2026, 11, 9, 6, 0, 0, 0, time.UTC)

	t.Run("empty_daily_at_and_weekly_at_skip_auto_schedule", func(t *testing.T) {
		a, _ := toolApp(t)
		a.c.Now = func() time.Time { return monday6am }
		a.c.Cfg.DailyAt = ""
		a.c.Cfg.WeeklyAt = ""
		a.c.Cfg.FastMinutes = 0
		a.c.Cfg.BackfillDays = 0

		a.tick(t.Context())
		if r := a.runningNow(); r != "" {
			t.Fatalf("empty daily_at/weekly_at should not start any pass, got %q", r)
		}
	})

	t.Run("pause_background_skips_auto_tasks_and_keeps_online_reads_ui_tools_available", func(t *testing.T) {
		a, st := toolApp(t)
		a.c.Now = func() time.Time { return monday6am }
		a.c.Cfg.DailyAt = "03:30"
		a.c.Cfg.WeeklyAt = "05:30"
		a.c.Cfg.FastMinutes = 1
		a.c.Cfg.BackfillDays = 7
		a.c.Cfg.RerunRange = "2026-11-01..2026-11-02"
		a.c.Cfg.PauseBackground = true
		a.SetPauseBackground(true)
		a.c.Live = &curate.Live{}

		st.Lock()
		st.S.Entries["e-online-1"] = &entry.Entry{
			ID: "e-online-1", Facet: entry.Interaction, Grain: entry.Class,
			Text: "keep the shed key on the hook", Status: entry.Stable, Count: 3, Origin: entry.Behavior,
			First: "2026-11-02", Last: "2026-11-04", ActiveDays: []string{"2026-11-02", "2026-11-03", "2026-11-04"},
			Leverage: &entry.Leverage{Reach: entry.ReachCrossProject, Horizon: entry.HorizonLasting},
		}
		a.c.Publish()
		st.Unlock()

		// tick() must skip backfill, daily, weekly, overview, fast, and rerun_range.
		a.tick(t.Context())
		if r := a.runningNow(); r != "" {
			t.Fatalf("pause_background=true started background task %q", r)
		}

		// memory.entries MUST remain 100% available.
		rawArgs, _ := json.Marshal(map[string]any{"contribution": "memory", "limit": 50})
		out, err := a.memory(t.Context(), "entries", rawArgs)
		if err != nil {
			t.Fatalf("memory.entries failed while paused: %v", err)
		}
		res := out.(memsrc.Result)
		if len(res.Entries) == 0 || res.Entries[0].ID != "e-online-1" {
			t.Fatalf("unexpected memory.entries result while paused: %+v", res.Entries)
		}

		// enkeep-memory-health UI MUST pass CheckView, display pause banner & runtime health, and not say "整理中".
		v, err := a.health(t.Context(), &ext.UIRequest{})
		if err != nil {
			t.Fatalf("health UI failed while paused: %v", err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("health UI failed wire.CheckView: %v", err)
		}
		vb, _ := json.Marshal(v)
		page := string(vb)
		for _, want := range []string{"后台定时调度已暂停", "运行内存与存储健康", "VmRSS", "热态 state.json", "活跃 events.jsonl"} {
			if !strings.Contains(page, want) {
				t.Errorf("health page missing %q while paused: %s", want, page)
			}
		}
		if strings.Contains(page, "整理中") {
			t.Errorf("paused idle health page should not contain '整理中': %s", page)
		}

		// enkeep_rerun_status, enkeep_resettle_preview, and enkeep_overview_run MUST remain 100% available.
		status, err := call(t, a, "enkeep_rerun_status", map[string]any{})
		if err != nil {
			t.Fatalf("enkeep_rerun_status failed while paused: %v", err)
		}
		for _, want := range []string{"Background schedule: paused", "Runtime health:"} {
			if !strings.Contains(status, want) {
				t.Errorf("enkeep_rerun_status missing %q: %s", want, status)
			}
		}
		preview, err := call(t, a, "enkeep_resettle_preview", map[string]any{})
		if err != nil || !strings.Contains(preview, "Dry run as of") {
			t.Fatalf("enkeep_resettle_preview failed while paused: %q %v", preview, err)
		}
		a.openOverview(st.Dir)
		ovOut, err := call(t, a, "enkeep_overview_run", map[string]any{"kind": "audit"})
		if err != nil || !strings.Contains(ovOut, "Started") {
			t.Fatalf("enkeep_overview_run failed while paused: %q %v", ovOut, err)
		}
		waitUntilIdle(t, a, 5*time.Second)
	})

	t.Run("hot_toggle_pause_mid_weekly_checkpoints_and_resumes_cleanly", func(t *testing.T) {
		a, st := toolApp(t)
		a.c.Now = func() time.Time { return monday6am }
		a.c.Cfg.DailyAt = "" // isolate weekly
		a.c.Cfg.WeeklyAt = "05:30"
		a.c.Cfg.FastMinutes = 0
		a.c.Workers = 1 // deterministic batch order for hot-toggle trigger
		a.c.Live = &curate.Live{}

		// Seed 7 People groups (7 batches -> first 5, then remaining 2).
		st.Lock()
		for p := 0; p < 7; p++ {
			person := fmt.Sprintf("person:hp%02d", p)
			for j := 0; j < 2; j++ {
				id := fmt.Sprintf("e-hp%02d-%d", p, j)
				st.S.Entries[id] = &entry.Entry{
					ID: id, Facet: entry.People, Grain: entry.Class, Type: "collab", Person: person,
					Text: fmt.Sprintf("hot-pause synthetic note %02d-%d", p, j), Status: entry.Stable, StatusAt: "2026-11-04",
					Origin: entry.Behavior, Count: 3, First: "2026-11-02", Last: "2026-11-04", Updated: "2026-11-04T00:00:00Z",
					ActiveDays: []string{"2026-11-02", "2026-11-03", "2026-11-04"},
					Evidence: []entry.Evidence{
						{Source: entry.SrcChat, Ref: "chats/c1", Day: "2026-11-02", N: 1, Who: entry.WhoSelf, Quote: "q1"},
						{Source: entry.SrcChat, Ref: "chats/c2", Day: "2026-11-03", N: 2, Who: entry.WhoSelf, Quote: "q2"},
						{Source: entry.SrcChat, Ref: "chats/c3", Day: "2026-11-04", N: 3, Who: entry.WhoSelf, Quote: "q3"},
					},
				}
			}
		}
		_ = st.Save()
		a.c.Publish()
		st.Unlock()

		var portraitRan atomic.Int32
		a.c.PostWeekly = &curate.PostWeeklyHooks{
			LedgerMap: func(ctx context.Context, asOfDay string) error { return nil },
			PortraitRefresh: func(ctx context.Context, asOfDay string) error {
				portraitRan.Add(1)
				return nil
			},
		}
		var toggled atomic.Bool
		mm := &opsMockModel{
			onMerge: func(callNum int) {
				// Hot-toggle pause_background=true during the first chunk (batch #2); the first 5 batches commit, then it pauses.
				if callNum == 2 && toggled.CompareAndSwap(false, true) {
					_ = a.UpdateConfig(json.RawMessage(`{"daily_at":"","weekly_at":"05:30","pause_background":true}`))
				}
			},
		}
		a.c.Model = mm

		// Trigger via tick() -> starts weekly 2026-W45.
		a.tick(t.Context())
		waitUntilIdle(t, a, 10*time.Second)

		// Must have paused cleanly with NO error banner and retained checkpoint at S03 with 5 done groups.
		a.mu.Lock()
		lastErr := a.lastErr
		a.mu.Unlock()
		if lastErr != "" {
			t.Fatalf("graceful pause set lastErr = %q, want empty", lastErr)
		}
		cp, err := curate.LoadWeeklyCheckpoint(st.Dir)
		if err != nil || cp == nil || !cp.Paused || len(cp.StageCursor.MergeDoneGroups) != 5 {
			t.Fatalf("expected paused checkpoint with 5 MergeDoneGroups, got cp=%+v err=%v", cp, err)
		}
		if portraitRan.Load() != 0 {
			t.Fatalf("S12 should not have run while paused")
		}

		// Health UI and enkeep_rerun_status should display the retained checkpoint.
		status, err := call(t, a, "enkeep_rerun_status", map[string]any{})
		if err != nil || !strings.Contains(status, "Weekly checkpoint: 2026-W45") || !strings.Contains(status, "paused=true") {
			t.Fatalf("enkeep_rerun_status missing checkpoint details: %q %v", status, err)
		}

		// Hot-unpause via UpdateConfig and call tick() -> resumes ONLY remaining 2 merge batches + completes S12!
		if err := a.UpdateConfig(json.RawMessage(`{"daily_at":"","weekly_at":"05:30","pause_background":false}`)); err != nil {
			t.Fatal(err)
		}
		a.tick(t.Context())
		waitUntilIdle(t, a, 10*time.Second)

		mm.mu.Lock()
		totalMergeCalls := mm.mergeCalls
		mm.mu.Unlock()
		if totalMergeCalls != 7 {
			t.Fatalf("total merge calls across pause+resume = %d, want 7 (0 duplicate wave-1 calls)", totalMergeCalls)
		}
		if portraitRan.Load() != 1 {
			t.Fatalf("portrait refresh count = %d, want 1", portraitRan.Load())
		}
		if cpAfter, _ := curate.LoadWeeklyCheckpoint(st.Dir); cpAfter != nil {
			t.Fatalf("checkpoint not removed after resumed completion: %+v", cpAfter)
		}
	})

	t.Run("tick_resumes_s12_even_when_s11_already_recorded_weekly_run", func(t *testing.T) {
		a, st := toolApp(t)
		a.c.Now = func() time.Time { return monday6am }
		a.c.Cfg.DailyAt = ""
		a.c.Cfg.WeeklyAt = "05:30"
		a.c.Cfg.FastMinutes = 0
		a.c.Live = &curate.Live{}
		a.c.Model = &opsMockModel{}

		// Simulate crash right after S11 wrote weekly 2026-W45 to State.Runs, before S12c completed!
		st.Lock()
		st.S.Runs = append(st.S.Runs, &store.Run{
			ID: "weekly-2026-W45-resumetest", Kind: "weekly", Period: "2026-W45",
			Started: "2026-11-09T05:30:00Z", Finished: "2026-11-09T05:40:00Z", Counts: map[string]int{},
		})
		_ = st.Save()
		a.c.Publish()
		st.Unlock()

		cp := &curate.WeeklyCheckpoint{
			Version:   curate.WeeklyCheckpointVersion,
			Week:      "2026-W45",
			RunID:     "weekly-2026-W45-resumetest",
			StartedAt: "2026-11-09T05:30:00Z",
			UpdatedAt: "2026-11-09T05:40:00Z",
			Stage:     curate.StageS11AutoApplyFinalize,
			CompletedStages: []string{
				curate.StageS01ItemsAge, curate.StageS02Consolidate, curate.StageS03MergeClasses,
				curate.StageS04LiftAbstracts, curate.StageS05ReviewImpact, curate.StageS06ItemsConsolidate,
				curate.StageS07GraphAge, curate.StageS08Reconcile, curate.StageS09HealthPropose,
				curate.StageS10WeeklyPeople, curate.StageS11AutoApplyFinalize,
			},
			Counts: map[string]int{},
		}
		if err := curate.SaveWeeklyCheckpoint(st.Dir, cp); err != nil {
			t.Fatal(err)
		}

		var ledgerRan, portraitRan atomic.Int32
		a.c.PostWeekly = &curate.PostWeeklyHooks{
			LedgerMap:       func(ctx context.Context, asOfDay string) error { ledgerRan.Add(1); return nil },
			PortraitRefresh: func(ctx context.Context, asOfDay string) error { portraitRan.Add(1); return nil },
		}

		// tick() MUST notice weekly-checkpoint.json and resume S12 instead of skipping because a.ran() is true!
		a.tick(t.Context())
		waitUntilIdle(t, a, 10*time.Second)

		if ledgerRan.Load() != 1 || portraitRan.Load() != 1 {
			t.Fatalf("expected S12b=1 S12c=1 after S11->S12 resume, got ledger=%d portrait=%d", ledgerRan.Load(), portraitRan.Load())
		}
		if cpAfter, _ := curate.LoadWeeklyCheckpoint(st.Dir); cpAfter != nil {
			t.Fatalf("checkpoint not removed after S12 completion: %+v", cpAfter)
		}
		weeklyRuns := 0
		st.Lock()
		for _, r := range st.S.Runs {
			if r.Kind == "weekly" && r.Period == "2026-W45" {
				weeklyRuns++
			}
		}
		st.Unlock()
		if weeklyRuns != 1 {
			t.Fatalf("expected 1 weekly run (no duplicate), got %d", weeklyRuns)
		}
	})
}

// TestKbForgottenDebounce verifies that a burst of N kb.forgotten notifications within the debounce window
// coalesces into a single ForgetSources pass scrubbing all targeted sources while leaving other sources intact.
func TestKbForgottenDebounce(t *testing.T) {
	a, st := toolApp(t)
	a.c.Live = &curate.Live{}
	a.forgetDebounce = 80 * time.Millisecond

	st.Lock()
	for i := 1; i <= 5; i++ {
		ref := fmt.Sprintf("chats/src%d-dm", i)
		id := fmt.Sprintf("e-burst-%d", i)
		st.S.Entries[id] = &entry.Entry{
			ID: id, Facet: entry.World, Grain: entry.Action, Text: fmt.Sprintf("burst text %d", i),
			Status: entry.Stable, Origin: entry.Behavior, First: "2026-11-03", Last: "2026-11-03", Count: 1,
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: ref, Day: "2026-11-03", N: 1, Who: entry.WhoSelf, Quote: fmt.Sprintf("burst-quote-%d", i)}},
		}
		_ = st.AppendEvents(entry.Event{V: entry.EventVersionV2, At: "2026-11-03T00:00:00Z", Kind: entry.EvObserve, Entry: id, Detail: fmt.Sprintf("burst-quote-%d", i)})
	}
	st.S.Entries["e-keep"] = &entry.Entry{
		ID: "e-keep", Facet: entry.World, Grain: entry.Action, Text: "kept text",
		Status: entry.Stable, Origin: entry.Behavior, First: "2026-11-03", Last: "2026-11-03", Count: 1,
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/keep-1", Day: "2026-11-03", N: 1, Who: entry.WhoSelf, Quote: "kept-quote"}},
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	a.c.Publish()
	st.Unlock()

	type batchRec struct {
		sources []string
		removed int
		err     error
	}
	batches := make(chan batchRec, 4)
	a.onForgetBatch = func(sources []string, removed int, err error) {
		batches <- batchRec{sources: sources, removed: removed, err: err}
	}

	// Fire 10 rapid kb.forgotten events (5 distinct connector sources, each sent twice) within ~20ms.
	for round := 0; round < 2; round++ {
		for i := 1; i <= 5; i++ {
			payload, _ := json.Marshal(wire.KBForgottenEvent{Source: fmt.Sprintf("src%d", i)})
			if _, err := a.event(t.Context(), "kb.forgotten", payload); err != nil {
				t.Fatalf("event kb.forgotten: %v", err)
			}
			time.Sleep(2 * time.Millisecond)
		}
	}

	select {
	case b := <-batches:
		if b.err != nil {
			t.Fatalf("batch forget error: %v", b.err)
		}
		if len(b.sources) != 5 {
			t.Fatalf("expected 1 coalesced batch of 5 unique sources, got %v", b.sources)
		}
		if b.removed < 5 {
			t.Fatalf("expected >= 5 removed records, got %d", b.removed)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("debounced kb.forgotten batch did not flush")
	}

	// Confirm NO second batch fires for the already-coalesced burst.
	select {
	case extra := <-batches:
		t.Fatalf("expected only 1 coalesced batch, got extra batch: %+v", extra)
	case <-time.After(150 * time.Millisecond):
	}
	a.forgetWG.Wait()

	st.Lock()
	defer st.Unlock()
	for i := 1; i <= 5; i++ {
		if st.S.Entries[fmt.Sprintf("e-burst-%d", i)] != nil {
			t.Fatalf("e-burst-%d was not forgotten", i)
		}
	}
	if st.S.Entries["e-keep"] == nil {
		t.Fatal("e-keep was wrongly forgotten")
	}
}

func TestPublishAsyncDecoupledCoalescing(t *testing.T) {
	a := v4App(t)
	a.openOverview(a.c.St.Dir)
	a.pubDebounce = 25 * time.Millisecond

	var active, maxActive, runs atomic.Int32
	var lastSeenEntries atomic.Int32
	a.onPublishRefreshHook = func(st *store.State) {
		cur := active.Add(1)
		for {
			prev := maxActive.Load()
			if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
				break
			}
		}
		// Simulate heavy overview/portrait disk work: MUST run lock-free outside c.St.Lock().
		time.Sleep(40 * time.Millisecond)
		lastSeenEntries.Store(int32(len(st.Entries)))
		runs.Add(1)
		active.Add(-1)
	}

	// Fire a burst of 20 Publish() calls while holding c.St.Lock(); every Publish() must stay fast (<25ms).
	const burst = 20
	var maxPublishDur time.Duration
	for i := 1; i <= burst; i++ {
		a.c.St.Lock()
		id := fmt.Sprintf("e-pub-%02d", i)
		a.c.St.S.Entries[id] = &entry.Entry{
			ID: id, Facet: entry.World, Grain: entry.Class, Status: entry.Stable,
			Text: fmt.Sprintf("synthetic publish fact %d", i), Last: "2026-11-30", Count: 1,
		}
		t0 := time.Now()
		a.c.Publish()
		dur := time.Since(t0)
		a.c.St.Unlock()
		if dur > maxPublishDur {
			maxPublishDur = dur
		}
		time.Sleep(1 * time.Millisecond)
	}
	if maxPublishDur > 25*time.Millisecond {
		t.Fatalf("Publish() blocked under lock: max=%v (want <= 25ms)", maxPublishDur)
	}

	a.DrainPublish()
	if got := maxActive.Load(); got != 1 {
		t.Fatalf("async onPublish ran concurrently: maxActive=%d, want 1", got)
	}
	if got := runs.Load(); got < 1 || got >= burst {
		t.Fatalf("expected coalesced singleflight refreshes (1..%d), got %d", burst-1, got)
	}
	if got := lastSeenEntries.Load(); got != burst {
		t.Fatalf("worker missed latest snapshot: lastSeenEntries=%d, want %d", got, burst)
	}
	// Close must be idempotent and shut down cleanly without goroutine leaks.
	a.Close()
	a.Close()
}

func TestIdleReclaimSingleShotAndCancel(t *testing.T) {
	t.Run("cooldown_arms_single_shot_idle_timer_without_repeating", func(t *testing.T) {
		a := v4App(t)
		a.openOverview(a.c.St.Dir)
		a.pubDebounce = 5 * time.Millisecond
		a.idleReclaimDelay = 40 * time.Millisecond

		var mu sync.Mutex
		var phases []string
		idleDone := make(chan struct{}, 4)
		a.idleReclaimFn = func(phase string) bool {
			mu.Lock()
			phases = append(phases, phase)
			mu.Unlock()
			if phase == "publish_refresh" {
				// Simulate active 30s cooldown skipping immediate reclaim so the one-shot idle timer arms.
				return false
			}
			idleDone <- struct{}{}
			return true
		}

		a.c.St.Lock()
		a.c.Publish()
		a.c.St.Unlock()
		a.DrainPublish()

		select {
		case <-idleDone:
		case <-time.After(2 * time.Second):
			t.Fatal("one-shot idle reclaim timer did not fire")
		}
		// Wait >3x delay to verify the idle timer never spins or repeats.
		time.Sleep(150 * time.Millisecond)
		a.Close()

		mu.Lock()
		defer mu.Unlock()
		if len(phases) != 2 || phases[0] != "publish_refresh" || phases[1] != "idle" {
			t.Fatalf("unexpected reclaim phases: %v, want [publish_refresh idle]", phases)
		}
	})

	t.Run("immediate_reclaim_does_not_arm_redundant_timer_and_close_cancels", func(t *testing.T) {
		a := v4App(t)
		a.openOverview(a.c.St.Dir)
		a.pubDebounce = 5 * time.Millisecond
		a.idleReclaimDelay = 30 * time.Millisecond

		var calls atomic.Int32
		a.idleReclaimFn = func(phase string) bool {
			calls.Add(1)
			return true
		}

		a.c.St.Lock()
		a.c.Publish()
		a.c.St.Unlock()
		a.DrainPublish()

		time.Sleep(100 * time.Millisecond)
		a.Close()
		if got := calls.Load(); got != 1 {
			t.Fatalf("expected exactly 1 immediate reclaim with no idle timer repeat, got %d", got)
		}
	})

	t.Run("close_cancels_pending_idle_timer_cleanly", func(t *testing.T) {
		a := v4App(t)
		a.openOverview(a.c.St.Dir)
		a.pubDebounce = 5 * time.Millisecond
		a.idleReclaimDelay = 5 * time.Second

		var idleFired atomic.Int32
		a.idleReclaimFn = func(phase string) bool {
			if phase == "idle" {
				idleFired.Add(1)
			}
			return false
		}

		a.c.St.Lock()
		a.c.Publish()
		a.c.St.Unlock()
		a.DrainPublish()
		// Close must cancel the 5s pending idle timer immediately without blocking or firing.
		t0 := time.Now()
		a.Close()
		if dur := time.Since(t0); dur > time.Second {
			t.Fatalf("Close blocked waiting on idle timer: %v", dur)
		}
		if idleFired.Load() != 0 {
			t.Fatal("cancelled idle timer unexpectedly fired")
		}
	})
}
