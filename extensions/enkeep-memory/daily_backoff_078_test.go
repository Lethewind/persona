package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/convsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/history"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type toggleFailSource struct {
	kbsrc.Source
	mu       sync.Mutex
	failNext bool
	failErr  error
	recentN  atomic.Int32
}

func (s *toggleFailSource) Recent(ctx context.Context, since, until time.Time) ([]wire.KBEntry, error) {
	s.recentN.Add(1)
	s.mu.Lock()
	fail := s.failNext
	err := s.failErr
	s.mu.Unlock()
	if fail {
		return nil, err
	}
	return s.Source.Recent(ctx, since, until)
}

type appRefusalSource struct {
	kbsrc.Source
	mu        sync.Mutex
	extra     []wire.KBEntry
	extraMeta map[string]wire.KBDetail
	extraDay  map[string]wire.KBDayResult
	dayErrs   map[string]error
	onDay     func(chat, day string)
}

func (s *appRefusalSource) Recent(ctx context.Context, since, until time.Time) ([]wire.KBEntry, error) {
	base, err := s.Source.Recent(ctx, since, until)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := append([]wire.KBEntry(nil), base...)
	out = append(out, s.extra...)
	return out, nil
}

func (s *appRefusalSource) Get(ctx context.Context, kind, id string) (wire.KBDetail, error) {
	s.mu.Lock()
	d, ok := s.extraMeta[kind+"/"+id]
	s.mu.Unlock()
	if ok {
		return d, nil
	}
	return s.Source.Get(ctx, kind, id)
}

func (s *appRefusalSource) Day(ctx context.Context, chat, day string) (wire.KBDayResult, error) {
	s.mu.Lock()
	cb := s.onDay
	derr, hasErr := s.dayErrs[chat]
	dres, hasRes := s.extraDay[chat+"@"+day]
	s.mu.Unlock()
	if cb != nil {
		cb(chat, day)
	}
	if hasErr {
		return wire.KBDayResult{}, derr
	}
	if hasRes {
		return dres, nil
	}
	return s.Source.Day(ctx, chat, day)
}

func appSynthEntry(id, title string, updated time.Time) (wire.KBEntry, wire.KBDetail) {
	meta, _ := json.Marshal(map[string]any{
		"id":     id,
		"source": "persona",
		"kind":   "assistant",
		"name":   title,
		"mine":   true,
	})
	return wire.KBEntry{
		Kind:    "chats",
		ID:      id,
		Name:    title,
		Updated: updated,
		Source:  "persona",
		Extra:   "assistant",
	}, wire.KBDetail{
		Kind: "chats",
		ID:   id,
		Meta: meta,
	}
}

func TestDailyBackoffCurve078(t *testing.T) {
	want := []struct {
		failures int
		d        time.Duration
	}{
		{0, 0},
		{1, 5 * time.Minute},
		{2, 15 * time.Minute},
		{3, 30 * time.Minute},
		{4, 60 * time.Minute},
		{5, 120 * time.Minute},
		{6, 120 * time.Minute},
		{20, 120 * time.Minute},
	}
	for _, tc := range want {
		if got := dailyBackoffDuration(tc.failures); got != tc.d {
			t.Errorf("dailyBackoffDuration(%d) = %s, want %s", tc.failures, got, tc.d)
		}
	}
}

// TestDailyFailureBackoffAndNonStarvation078 verifies that consecutive scheduled daily failures back
// off along 5m -> 15m -> ..., keep history_lane and memory.entries unstarved while waiting, expose
// backoff and skip status via enkeep_rerun_status, reset on completion, and start fresh on the next day.
func TestDailyFailureBackoffAndNonStarvation078(t *testing.T) {
	a, st := toolApp(t)
	a.c.Live = &curate.Live{}

	var clockMu sync.Mutex
	// 2026-12-07 13:30 UTC (inside afternoon history window 13:00-17:00, after daily_at 03:30).
	now := time.Date(2026, 12, 7, 13, 30, 0, 0, time.UTC)
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	src := &toggleFailSource{
		Source:   a.c.Src,
		failNext: true,
		failErr:  errors.New("synthetic hub transport timeout"),
	}
	a.c.Src = src
	a.c.Now = getNow
	a.c.Cfg.DailyAt = "03:30"
	a.c.Cfg.WeeklyAt = ""
	a.c.Cfg.FastMinutes = 0
	a.c.Cfg.BackfillDays = 0
	a.c.Cfg.RerunRange = ""
	a.hubLoc = time.UTC

	// Seed one published entry so memory.entries can be verified during backoff.
	st.Lock()
	st.S.Entries["e-backoff-1"] = &entry.Entry{
		ID: "e-backoff-1", Facet: entry.Interaction, Grain: entry.Class,
		Text: "prefer a crisp crust and evenly risen loaves", Status: entry.Stable, Count: 3, Origin: entry.Behavior,
		First: "2026-12-01", Last: "2026-12-05", ActiveDays: []string{"2026-12-01", "2026-12-03", "2026-12-05"},
		Leverage: &entry.Leverage{Reach: entry.ReachCrossProject, Horizon: entry.HorizonLasting},
	}
	// Saved: a failed daily pass reads the state again from the disk.
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	a.c.Publish()
	st.Unlock()

	const day = "2026-12-06"

	// Failure #1 at t=0 -> backoff 5m.
	a.tick(t.Context())
	waitUntilIdle(t, a, 10*time.Second)
	if got := src.recentN.Load(); got != 1 {
		t.Fatalf("after 1st failure: Recent calls = %d, want 1", got)
	}
	next1, fails1, ok := a.dailyBackoffUntil(day)
	if !ok || fails1 != 1 || !next1.Equal(getNow().Add(5*time.Minute)) {
		t.Fatalf("after 1st failure: backoff=(%v, %d, %v), want next=%v fails=1", next1, fails1, ok, getNow().Add(5*time.Minute))
	}

	// Ticks at +1m and +4m MUST NOT restart daily.
	for _, step := range []time.Duration{time.Minute, 3 * time.Minute} {
		advance(step)
		a.tick(t.Context())
		if r := a.runningNow(); r != "" {
			t.Fatalf("daily restarted prematurely during 5m backoff: running=%q", r)
		}
		if got := src.recentN.Load(); got != 1 {
			t.Fatalf("Recent calls grew during backoff: %d, want 1", got)
		}
	}

	// While in backoff, memory.entries remains available and responsive.
	rawArgs, _ := json.Marshal(map[string]any{"contribution": "memory", "limit": 20})
	out, err := a.memory(t.Context(), "entries", rawArgs)
	if err != nil {
		t.Fatalf("memory.entries failed during daily backoff: %v", err)
	}
	res := out.(memsrc.Result)
	if len(res.Entries) == 0 || res.Entries[0].ID != "e-backoff-1" {
		t.Fatalf("unexpected memory.entries during backoff: %+v", res.Entries)
	}

	// While in backoff, history_lane is NOT starved: maybeRunHistory launches a round cleanly.
	hl := curate.DefaultHistoryLane()
	hl.Enabled = true
	hl.Mode = curate.HistoryModeShadow
	hl.Windows = []string{"13:00-17:00"}
	a.c.UpdateConfig(func(cf *curate.Config) {
		cf.HistoryLane = hl
	})
	histDone := make(chan struct{})
	var histOnce sync.Once
	a.histSeams = &historyRunSeams{
		Caller:       &wiringFakeCaller{},
		Now:          getNow,
		Sleep:        func(context.Context, time.Duration) error { return nil },
		MemorySample: func() int64 { return 64 },
		AfterRound: func(_ *history.ExecReport, rerr error) {
			if rerr != nil {
				t.Errorf("history round during daily backoff errored: %v", rerr)
			}
			histOnce.Do(func() { close(histDone) })
		},
	}
	a.histMu.Lock()
	a.histLastDiscover = time.Now()
	a.histMu.Unlock()
	a.maybeRunHistory(t.Context())
	select {
	case <-histDone:
	case <-time.After(10 * time.Second):
		t.Fatal("history_lane was starved while daily was in backoff")
	}

	// enkeep_rerun_status surfaces both daily failure backoff and read-refused skip counts.
	a.c.Live.SetReadRefused("fast", "2026-12-07", 2)
	statusText, err := call(t, a, "enkeep_rerun_status", map[string]any{})
	if err != nil {
		t.Fatalf("enkeep_rerun_status: %v", err)
	}
	for _, want := range []string{"Daily failure backoff: 2026-12-06 (failures=1", "Read-refused skips: fast 2026-12-07=2."} {
		if !strings.Contains(statusText, want) {
			t.Errorf("enkeep_rerun_status missing %q:\n%s", want, statusText)
		}
	}

	// Disable history lane for the remaining backoff progression assertions.
	hl.Enabled = false
	a.c.UpdateConfig(func(cf *curate.Config) {
		cf.HistoryLane = hl
	})

	// At +5m (total elapsed 5m): daily retries and fails (#2) -> backoff widens to 15m.
	advance(time.Minute)
	a.tick(t.Context())
	waitUntilIdle(t, a, 10*time.Second)
	if got := src.recentN.Load(); got != 2 {
		t.Fatalf("after 2nd failure: Recent calls = %d, want 2", got)
	}
	next2, fails2, ok := a.dailyBackoffUntil(day)
	if !ok || fails2 != 2 || !next2.Equal(getNow().Add(15*time.Minute)) {
		t.Fatalf("after 2nd failure: backoff=(%v, %d, %v), want next=%v fails=2", next2, fails2, ok, getNow().Add(15*time.Minute))
	}

	// At +14m after 2nd failure: still skipped.
	advance(14 * time.Minute)
	a.tick(t.Context())
	if got := src.recentN.Load(); got != 2 {
		t.Fatalf("daily restarted before 15m backoff elapsed: Recent calls=%d", got)
	}

	// Clear the fault; at +15m after 2nd failure: daily runs, succeeds, and clears backoff to zero.
	// A completed RunDaily invokes post-daily lookbacks (signals/cards/speakers) that make extra Recent calls.
	src.mu.Lock()
	src.failNext = false
	src.mu.Unlock()
	advance(time.Minute)
	a.tick(t.Context())
	waitUntilIdle(t, a, 10*time.Second)
	if got := src.recentN.Load(); got < 3 {
		t.Fatalf("after recovery run: Recent calls = %d, want >= 3", got)
	}
	if _, failsAfter, stillBackedOff := a.dailyBackoffUntil(day); stillBackedOff || failsAfter != 0 {
		t.Fatalf("successful daily must clear backoff: still=%v fails=%d", stillBackedOff, failsAfter)
	}
	if !a.ran("daily", day) {
		t.Fatalf("expected daily %s to be marked ran after recovery", day)
	}

	// Next calendar day starts fresh at failure #1 (5m), not carrying over prior failures.
	src.mu.Lock()
	src.failNext = true
	src.mu.Unlock()
	advance(24 * time.Hour)
	a.tick(t.Context())
	waitUntilIdle(t, a, 10*time.Second)
	nextDay := "2026-12-07"
	nextTryNewDay, failsNewDay, okNewDay := a.dailyBackoffUntil(nextDay)
	if !okNewDay || failsNewDay != 1 || !nextTryNewDay.Equal(getNow().Add(5*time.Minute)) {
		t.Fatalf("new day backoff = (%v, %d, %v), want fails=1 wait=5m", nextTryNewDay, failsNewDay, okNewDay)
	}
}

// TestAppScheduledDailyRefusalRetriesThenAccepts078 verifies read-refusal retry and skip handling end-to-end through app.tick():
// the first 2 scheduled daily attempts with a refused conversation fail and back off 5m and 15m;
// the 3rd attempt accepts the skip, completes the day, clears backoff, and reports the skipped-read notice
// in enkeep_rerun_status. A second subtest verifies mid-retry recovery reads all conversations with 0 skips.
func TestAppScheduledDailyRefusalRetriesThenAccepts078(t *testing.T) {
	const day = "2026-12-06"
	updated := time.Date(2026, 12, 6, 20, 30, 0, 0, time.UTC)

	setup := func(t *testing.T) (*app, *appRefusalSource, func() time.Time, func(time.Duration)) {
		t.Helper()
		a, _ := toolApp(t)
		a.c.Live = &curate.Live{}
		var clockMu sync.Mutex
		now := time.Date(2026, 12, 7, 3, 30, 0, 0, time.UTC)
		getNow := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}
		advance := func(d time.Duration) {
			clockMu.Lock()
			now = now.Add(d)
			clockMu.Unlock()
		}
		eRef, dRef := appSynthEntry("persona-app-seg-1", "Persona 对话 · 被拒分段", updated)
		eOk, dOk := appSynthEntry("persona-app-root-1", "Persona 对话 · 主对话", updated)
		src := &appRefusalSource{
			Source: a.c.Src,
			extra:  []wire.KBEntry{eRef, eOk},
			extraMeta: map[string]wire.KBDetail{
				"chats/persona-app-seg-1":  dRef,
				"chats/persona-app-root-1": dOk,
			},
			extraDay: map[string]wire.KBDayResult{
				"persona-app-root-1@" + day: {
					Day: day,
					Messages: []wire.KBDayMessage{
						{N: 1, Text: "20:00 我: 以后发版前一律先核对校验和。"},
						{N: 2, Text: "20:01 助手: 收到。"},
					},
				},
				"persona-app-seg-1@" + day: {
					Day: day,
					Messages: []wire.KBDayMessage{
						{N: 1, Text: "20:05 我: 以后烤面包一律先预热烤箱。"},
						{N: 2, Text: "20:06 助手: 明白。"},
					},
				},
			},
			dayErrs: map[string]error{
				"persona-app-seg-1": fmt.Errorf("%w (bad_request): %w", convsrc.ErrReadRefused, &ext.Error{Code: "bad_request", Message: "Open this message through its conversation."}),
			},
		}
		a.c.Src = src
		a.c.Now = getNow
		a.c.Cfg.DailyAt = "03:30"
		a.c.Cfg.WeeklyAt = ""
		a.c.Cfg.FastMinutes = 0
		a.c.Cfg.BackfillDays = 0
		a.c.Cfg.RerunRange = ""
		a.hubLoc = time.UTC
		return a, src, getNow, advance
	}

	t.Run("retries_5m_15m_then_accepts_on_third", func(t *testing.T) {
		a, _, getNow, advance := setup(t)

		// Attempt 1 (t=0): fails and backs off 5m.
		a.tick(t.Context())
		waitUntilIdle(t, a, 10*time.Second)
		if a.ran("daily", day) {
			t.Fatal("attempt 1 must retry instead of marking day ran")
		}
		if next, fails, ok := a.dailyBackoffUntil(day); !ok || fails != 1 || !next.Equal(getNow().Add(5*time.Minute)) {
			t.Fatalf("attempt 1 backoff = (%v, %d, %v), want fails=1 wait=5m", next, fails, ok)
		}

		// Attempt 2 (t+5m): fails and backs off 15m.
		advance(5 * time.Minute)
		a.tick(t.Context())
		waitUntilIdle(t, a, 10*time.Second)
		if a.ran("daily", day) {
			t.Fatal("attempt 2 must retry instead of marking day ran")
		}
		if next, fails, ok := a.dailyBackoffUntil(day); !ok || fails != 2 || !next.Equal(getNow().Add(15*time.Minute)) {
			t.Fatalf("attempt 2 backoff = (%v, %d, %v), want fails=2 wait=15m", next, fails, ok)
		}

		// Attempt 3 (t+20m): accepts skip, finishes day, clears backoff, and surfaces the skipped-read status.
		advance(15 * time.Minute)
		a.tick(t.Context())
		waitUntilIdle(t, a, 10*time.Second)
		if !a.ran("daily", day) {
			t.Fatal("attempt 3 should accept skip and mark day ran")
		}
		if _, fails, ok := a.dailyBackoffUntil(day); ok || fails != 0 {
			t.Fatalf("attempt 3 must clear backoff, got ok=%v fails=%d", ok, fails)
		}
		statusText, err := call(t, a, "enkeep_rerun_status", map[string]any{})
		if err != nil {
			t.Fatalf("enkeep_rerun_status: %v", err)
		}
		for _, want := range []string{"Read-refused skips: daily 2026-12-06=1", "不会自动补读", "enkeep_rerun"} {
			if !strings.Contains(statusText, want) {
				t.Errorf("enkeep_rerun_status missing %q:\n%s", want, statusText)
			}
		}
	})

	t.Run("clears_mid_retry_completes_on_second_without_skips", func(t *testing.T) {
		a, src, _, advance := setup(t)

		// Attempt 1 (t=0): fails and backs off 5m.
		a.tick(t.Context())
		waitUntilIdle(t, a, 10*time.Second)
		if a.ran("daily", day) {
			t.Fatal("attempt 1 must not complete when refused")
		}

		// Refusal clears before Attempt 2 (t+5m).
		src.mu.Lock()
		delete(src.dayErrs, "persona-app-seg-1")
		src.mu.Unlock()
		advance(5 * time.Minute)
		a.tick(t.Context())
		waitUntilIdle(t, a, 10*time.Second)
		if !a.ran("daily", day) {
			t.Fatal("attempt 2 should succeed once refusal clears")
		}
		if _, fails, ok := a.dailyBackoffUntil(day); ok || fails != 0 {
			t.Fatalf("attempt 2 must clear backoff, got ok=%v fails=%d", ok, fails)
		}
		if rr := a.c.Live.ReadRefused(); rr.DailySkipped != 0 {
			t.Fatalf("expected 0 daily skips after mid-retry recovery, got %+v", rr)
		}
	})
}

// TestDailyBackoffExclusionsResetAndWeeklyDeferral078 covers: ErrAway/ModelPause and
// pause_background exclusions from dailyBackoff, UpdateConfig clearing backoff on daily_at change
// or unpause, weekly staying deferred while yesterday's daily is in backoff, and manual rerun days
// not recording daily backoff or retry-after error text.
func TestDailyBackoffExclusionsResetAndWeeklyDeferral078(t *testing.T) {
	// Monday 2026-12-07 06:00 UTC -> both daily (03:30) and Monday weekly (05:30) are due.
	monday6am := time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC)
	const day = "2026-12-06"

	t.Run("err_away_does_not_record_daily_backoff", func(t *testing.T) {
		a, st := toolApp(t)
		a.c.Live = &curate.Live{}
		a.c.Now = func() time.Time { return monday6am }
		a.c.Cfg.DailyAt = "03:30"
		a.c.Cfg.WeeklyAt = ""
		a.c.Cfg.FastMinutes = 0
		a.c.Cfg.BackfillDays = 0
		a.c.Src = &toggleFailSource{
			Source:   a.c.Src,
			failNext: true,
			failErr:  fmt.Errorf("%w: assistant computer offline", convsrc.ErrAway),
		}

		a.tick(t.Context())
		waitUntilIdle(t, a, 10*time.Second)
		if _, fails, ok := a.dailyBackoffUntil(day); ok || fails != 0 {
			t.Fatalf("ErrAway must not enter dailyBackoff (uses ModelPause): ok=%v fails=%d", ok, fails)
		}
		st.Lock()
		mp := st.S.ModelPause
		st.Unlock()
		if mp == nil || mp.What != "assistant" {
			t.Fatalf("expected State.ModelPause with What=assistant, got %+v", mp)
		}
	})

	t.Run("pause_background_mid_run_does_not_record_daily_backoff", func(t *testing.T) {
		a, _ := toolApp(t)
		a.c.Live = &curate.Live{}
		a.c.Now = func() time.Time { return monday6am }
		a.c.Cfg.DailyAt = "03:30"
		a.c.Cfg.WeeklyAt = ""
		a.c.Cfg.FastMinutes = 0
		a.c.Cfg.BackfillDays = 0
		e1, d1 := appSynthEntry("persona-pause-1", "Persona 对话 · 暂停测试", time.Date(2026, 12, 6, 18, 0, 0, 0, time.UTC))
		a.c.Src = &appRefusalSource{
			Source:    a.c.Src,
			extra:     []wire.KBEntry{e1},
			extraMeta: map[string]wire.KBDetail{"chats/persona-pause-1": d1},
			extraDay: map[string]wire.KBDayResult{
				"persona-pause-1@" + day: {
					Day: day,
					Messages: []wire.KBDayMessage{
						{N: 1, Text: "18:00 我: 以后发版前一律先核对校验和。"},
						{N: 2, Text: "18:01 助手: 好的。"},
					},
				},
			},
			onDay: func(chat, _ string) {
				if chat == "persona-pause-1" {
					a.SetPauseBackground(true)
				}
			},
		}

		a.tick(t.Context())
		waitUntilIdle(t, a, 10*time.Second)
		if a.ran("daily", day) {
			t.Fatal("expected daily pass to pause at checkpoint before completion")
		}
		if _, fails, ok := a.dailyBackoffUntil(day); ok || fails != 0 {
			t.Fatalf("ErrBackgroundPaused must not enter dailyBackoff: ok=%v fails=%d", ok, fails)
		}
	})

	t.Run("update_config_daily_at_or_unpause_clears_backoff", func(t *testing.T) {
		a, _ := toolApp(t)
		a.c.Now = func() time.Time { return monday6am }
		a.c.Cfg.DailyAt = "03:30"

		a.mu.Lock()
		a.recordDailyFailureLocked(day, monday6am, false)
		a.mu.Unlock()
		if _, fails, ok := a.dailyBackoffUntil(day); !ok || fails != 1 {
			t.Fatalf("expected seeded backoff, got ok=%v fails=%d", ok, fails)
		}
		// Changing daily_at clears dailyBackoff.
		if err := a.UpdateConfig(json.RawMessage(`{"daily_at":"04:00","pause_background":false}`)); err != nil {
			t.Fatalf("UpdateConfig(daily_at): %v", err)
		}
		if _, fails, ok := a.dailyBackoffUntil(day); ok || fails != 0 {
			t.Fatalf("changing daily_at must clear dailyBackoff, got ok=%v fails=%d", ok, fails)
		}

		// Unpausing pause_background (true -> false) also clears dailyBackoff.
		a.SetPauseBackground(true)
		a.mu.Lock()
		a.recordDailyFailureLocked(day, monday6am, false)
		a.mu.Unlock()
		if err := a.UpdateConfig(json.RawMessage(`{"daily_at":"04:00","pause_background":false}`)); err != nil {
			t.Fatalf("UpdateConfig(unpause): %v", err)
		}
		if _, fails, ok := a.dailyBackoffUntil(day); ok || fails != 0 {
			t.Fatalf("unpausing pause_background must clear dailyBackoff, got ok=%v fails=%d", ok, fails)
		}
	})

	t.Run("weekly_does_not_start_while_daily_is_in_backoff", func(t *testing.T) {
		a, _ := toolApp(t)
		a.c.Live = &curate.Live{}
		var clockMu sync.Mutex
		now := monday6am
		getNow := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}
		a.c.Now = getNow
		a.c.Cfg.DailyAt = "03:30"
		a.c.Cfg.WeeklyAt = "05:30"
		a.c.Cfg.FastMinutes = 0
		a.c.Cfg.BackfillDays = 0
		a.c.Cfg.RerunRange = ""
		a.c.Src = &toggleFailSource{
			Source:   a.c.Src,
			failNext: true,
			failErr:  errors.New("synthetic hub timeout"),
		}

		// Failure #1 puts yesterday's daily into 5m backoff.
		a.tick(t.Context())
		waitUntilIdle(t, a, 10*time.Second)
		if _, fails, ok := a.dailyBackoffUntil(day); !ok || fails != 1 {
			t.Fatalf("expected daily backoff after failure, got ok=%v fails=%d", ok, fails)
		}

		// Subsequent ticks during backoff must stay idle and MUST NOT start Monday's weekly pass.
		clockMu.Lock()
		now = now.Add(time.Minute)
		clockMu.Unlock()
		a.tick(t.Context())
		if r := a.runningNow(); r != "" {
			t.Fatalf("weekly or another pass started while daily was in backoff: running=%q", r)
		}
		if a.ran("weekly", "2026-W49") {
			t.Fatal("weekly 2026-W49 must remain deferred while yesterday's daily is in backoff")
		}
	})

	t.Run("rerun_day_not_recorded_in_daily_backoff", func(t *testing.T) {
		a, _ := toolApp(t)
		a.c.Live = &curate.Live{}
		a.c.Now = func() time.Time { return monday6am }
		a.c.Src = &toggleFailSource{
			Source:   a.c.Src,
			failNext: true,
			failErr:  errors.New("synthetic rerun failure"),
		}
		const pastDay = "2026-12-01"
		if !a.start(t.Context(), "daily", pastDay) {
			t.Fatal("expected rerun start to succeed")
		}
		waitUntilIdle(t, a, 10*time.Second)
		if _, fails, ok := a.dailyBackoffUntil(pastDay); ok || fails != 0 {
			t.Fatalf("rerun day %s must not enter dailyBackoff, got ok=%v fails=%d", pastDay, ok, fails)
		}
		a.mu.Lock()
		lastErr := a.lastErr
		a.mu.Unlock()
		if strings.Contains(lastErr, "后重试") {
			t.Fatalf("rerun day lastErr must not promise retry-after backoff: %q", lastErr)
		}
	})
}
