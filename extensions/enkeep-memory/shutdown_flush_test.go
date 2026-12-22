package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

type shutdownSynthKB struct {
	entries []wire.KBEntry
	details map[string]wire.KBDetail
	days    map[string]wire.KBDayResult
}

func (s *shutdownSynthKB) List(_ context.Context, kind string) ([]wire.KBEntry, error) {
	if kind == "chats" {
		return s.entries, nil
	}
	return nil, nil
}

func (s *shutdownSynthKB) Get(_ context.Context, kind, id string) (wire.KBDetail, error) {
	if d, ok := s.details[kind+"/"+id]; ok {
		return d, nil
	}
	return wire.KBDetail{}, kbsrc.ErrNotFound
}

func (s *shutdownSynthKB) Day(_ context.Context, chat, day string) (wire.KBDayResult, error) {
	if r, ok := s.days[chat+"@"+day]; ok {
		return r, nil
	}
	return wire.KBDayResult{Day: day}, nil
}

func (s *shutdownSynthKB) Recent(context.Context, time.Time, time.Time) ([]wire.KBEntry, error) {
	return s.entries, nil
}

func (s *shutdownSynthKB) Update(context.Context, wire.KBUpdateParams) (map[string]json.RawMessage, error) {
	return nil, nil
}

func (s *shutdownSynthKB) Owner(context.Context) (wire.KBOwner, error) {
	return wire.KBOwner{Name: "Harbor Keeper"}, nil
}

var harborBayTopics = []struct {
	place   string
	subject string
	detail  string
}{
	{"Amber Pier", "brass beacon lamp", "inspect glass shade"},
	{"Cobalt Jetty", "iron winch brake", "tighten anchor pin"},
	{"Cedar Slipway", "oak cradle beam", "replace timber wedge"},
	{"Granite Quay", "bronze mooring ring", "coil canvas line"},
	{"Silver Breakwater", "copper tide gauge", "clean brass float"},
}

func harborTopic(idx int) struct {
	place   string
	subject string
	detail  string
} {
	return harborBayTopics[(idx-1)%len(harborBayTopics)]
}

func buildShutdownSynthKB(t *testing.T, day string, count int) *shutdownSynthKB {
	t.Helper()
	dayBase, err := time.Parse("2006-01-02", day)
	if err != nil {
		t.Fatal(err)
	}
	dayBase = dayBase.Add(9 * time.Hour)
	kb := &shutdownSynthKB{
		entries: make([]wire.KBEntry, 0, count),
		details: make(map[string]wire.KBDetail, count),
		days:    make(map[string]wire.KBDayResult, count),
	}
	for i := 1; i <= count; i++ {
		topic := harborTopic(i)
		id := fmt.Sprintf("harbor-bay-%03d", i)
		name := fmt.Sprintf("%s %03d", topic.place, i)
		meta, err := json.Marshal(map[string]any{
			"id":     id,
			"source": "synth",
			"kind":   "dm",
			"name":   name,
			"mine":   true,
		})
		if err != nil {
			t.Fatal(err)
		}
		kb.entries = append(kb.entries, wire.KBEntry{
			Kind: "chats", ID: id, Name: name, Updated: dayBase, Source: "synth", Extra: "dm",
		})
		kb.details["chats/"+id] = wire.KBDetail{Kind: "chats", ID: id, Meta: meta}
		kb.days[id+"@"+day] = wire.KBDayResult{
			Day: day,
			Messages: []wire.KBDayMessage{
				{
					N: 1,
					Text: fmt.Sprintf("09:00 %s: Decided to %s for %s at bay %03d.",
						norm.Me, topic.detail, topic.subject, i),
				},
				{
					N:    2,
					Text: fmt.Sprintf("09:02 Dock Warden: Recorded %s bay %03d checklist.", topic.place, i),
				},
			},
		}
	}
	return kb
}

type shutdownSynthClock struct {
	mu  sync.Mutex
	cur time.Time
}

func (c *shutdownSynthClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cur
}

func (c *shutdownSynthClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.cur = c.cur.Add(d)
	c.mu.Unlock()
}

type shutdownSynthModel struct {
	clock          *shutdownSynthClock
	advancePerCall time.Duration
	onUnit         func(ctx context.Context, idx int) error
}

func (m *shutdownSynthModel) Complete(ctx context.Context, req model.Request) (model.Response, error) {
	if req.Step != "daily" {
		return model.Response{Text: `{}`, InTokens: 10, OutTokens: 5}, nil
	}
	var in schema.DailyInput
	if err := json.Unmarshal([]byte(req.User), &in); err != nil {
		return model.Response{}, err
	}
	rawIdx := strings.TrimPrefix(in.Chat, "chats/harbor-bay-")
	idx, _ := strconv.Atoi(rawIdx)
	if m.onUnit != nil {
		if err := m.onUnit(ctx, idx); err != nil {
			return model.Response{}, err
		}
	}
	if m.clock != nil && m.advancePerCall > 0 {
		m.clock.Advance(m.advancePerCall)
	}
	topic := harborTopic(idx)
	quote := fmt.Sprintf("Decided to %s for %s at bay %03d", topic.detail, topic.subject, idx)
	out := struct {
		Summary      []schema.Point       `json:"summary"`
		Facts        []schema.Item        `json:"facts"`
		Mentions     []schema.Mention     `json:"mentions"`
		Assertions   []schema.Assertion   `json:"assertions"`
		Observations []schema.Observation `json:"observations"`
	}{
		Summary: []schema.Point{{
			Text:     fmt.Sprintf("Maintenance check confirmed for %s bay %03d", topic.place, idx),
			Evidence: []schema.Evidence{{N: 1, Quote: quote}},
		}},
		Facts: []schema.Item{{
			Claim:        quote,
			About:        fmt.Sprintf("%s %03d", topic.place, idx),
			Kind:         "decision",
			Moment:       "task_start",
			Impact:       fmt.Sprintf("Prepare dockside checklist for %s equipment at bay %03d", topic.place, idx),
			ImpactObject: fmt.Sprintf("%s %03d", topic.place, idx),
			Domain:       "work",
			Confidence:   "high",
			Evidence:     []schema.Evidence{{N: 1, Quote: quote}},
		}},
		Mentions:     []schema.Mention{},
		Assertions:   []schema.Assertion{},
		Observations: []schema.Observation{},
	}
	b, err := json.Marshal(out)
	if err != nil {
		return model.Response{}, err
	}
	return model.Response{Text: string(b), InTokens: 100, OutTokens: 60}, nil
}

func newShutdownTestApp(t *testing.T, dir string, kb kbsrc.Source, mdl model.Model, clock *shutdownSynthClock) (*app, *store.Store) {
	t.Helper()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Now = clock.Now
	st.Lock()
	st.S.Installed = clock.Now().UTC().Format(time.RFC3339)
	st.S.Done["seed-harbor-done"] = &store.Done{
		Key: "seed-harbor-done", Step: "daily", Chat: "chats/harbor-seed", Day: "2026-11-28",
		At: clock.Now().UTC().Format(time.RFC3339), Raw: "seed-harbor-done.json",
		Prompt: schema.DailyPrompt, Ruleset: schema.Ruleset,
	}
	st.S.Items["i-harbor-seed"] = &store.Item{
		ID: "i-harbor-seed", Class: store.Fact, Claim: "Seed harbor bay item",
		Status: "candidate", FirstSeen: "2026-11-28", LastSeen: "2026-11-28",
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if _, err := st.CompactState("2026-11-30", false); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()

	cfg := curate.Defaults()
	cfg.Mode = "shadow"
	cfg.Language = "en"
	cfg.Graph = true
	cfg.Tiers = true
	cfg.AdmitAllBelowTokens = 0

	c := &curate.Curator{
		Src:     kb,
		Model:   mdl,
		St:      st,
		Cfg:     cfg,
		Loc:     time.UTC,
		Lang:    "en",
		Now:     clock.Now,
		Workers: 1,
	}
	a := newApp()
	a.c = c
	a.dataDir = dir
	return a, st
}

// countingDailyModel counts the digest calls it passes on.
type countingDailyModel struct {
	inner model.Model
	mu    sync.Mutex
	daily int
}

func (m *countingDailyModel) Complete(ctx context.Context, req model.Request) (model.Response, error) {
	resp, err := m.inner.Complete(ctx, req)
	if err == nil && req.Step == "daily" {
		m.mu.Lock()
		m.daily++
		m.mu.Unlock()
	}
	return resp, err
}

// TestDailyGracefulShutdownUnder2s stops the process (app.Close, as on SIGTERM) while a daily pass is inside Stage 2:
// the stop takes well under 2s, writes no state, counts no failure of the day (no backoff), and leaves a checkpoint
// the next process resumes from without asking the model again for the units already read.
func TestDailyGracefulShutdownUnder2s(t *testing.T) {
	const day = "2026-12-06"
	dir := t.TempDir()
	clock := &shutdownSynthClock{cur: time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC)}
	kb := buildShutdownSynthKB(t, day, 5)

	reachedUnit3 := make(chan struct{})
	var reachOnce sync.Once
	mdl := &shutdownSynthModel{
		clock:          clock,
		advancePerCall: 5 * time.Second,
		onUnit: func(ctx context.Context, idx int) error {
			if idx == 3 {
				reachOnce.Do(func() { close(reachedUnit3) })
				<-ctx.Done()
				return ctx.Err()
			}
			return nil
		},
	}

	a, st := newShutdownTestApp(t, dir, kb, mdl, clock)
	stateBefore := st.StateSaveCount()
	if !a.start(context.Background(), "daily", day) {
		t.Fatal("expected a.start to launch the daily pass")
	}
	safety := time.NewTimer(30 * time.Second)
	defer safety.Stop()
	select {
	case <-reachedUnit3:
	case <-safety.C:
		t.Fatal("timed out waiting for the daily pass to reach unit 3")
	}

	t0 := time.Now()
	a.Close()
	if took := time.Since(t0); took >= 2*time.Second {
		t.Fatalf("Close took %s, want under 2s", took)
	}
	a.Close() // idempotent
	if got := st.StateSaveCount() - stateBefore; got != 0 {
		t.Fatalf("state saves by the stopped pass = %d, want 0", got)
	}
	if _, failures, backed := a.dailyBackoffUntil(day); backed || failures != 0 {
		t.Fatalf("the stop was counted as a failure of the day: backoff=%t failures=%d", backed, failures)
	}
	if a.start(context.Background(), "daily", day) {
		t.Fatal("expected a.start to reject new passes after Close")
	}

	probe := curate.ReadDailyProbe(dir)
	if !probe.SafeToCutover || probe.EstimatedDrainMS != 0 || len(probe.Days) != 1 {
		t.Fatalf("probe after the stop = %+v", probe)
	}
	if d := probe.Days[0]; d.Day != day || d.RunningKind != "" || !d.GracefulStop || !d.Pending || d.Done != 2 || d.Stage != curate.DailyStageS2 {
		t.Fatalf("checkpoint after the stop = %+v", d)
	}
	if pending, committed := curate.PendingDailyCheckpoint(dir, day); !pending || committed {
		t.Fatalf("PendingDailyCheckpoint = %t/%t, want true/false", pending, committed)
	}

	re, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer re.Close()
	if re.S.ModelPause != nil {
		t.Fatalf("ModelPause persisted on a graceful stop: %+v", re.S.ModelPause)
	}
	if len(re.S.Digests) != 0 {
		t.Fatalf("persisted Digests = %d, want 0 (nothing is written before the commit)", len(re.S.Digests))
	}

	// The next process resumes the day: units 1..2 come back from their kept answers, only 3..5 are asked.
	re.Now = clock.Now
	counting := &countingDailyModel{inner: &shutdownSynthModel{clock: clock}}
	cfg := curate.Defaults()
	cfg.Mode = "shadow"
	cfg.Language = "en"
	cfg.Graph = true
	cfg.Tiers = true
	cfg.AdmitAllBelowTokens = 0
	c := &curate.Curator{Src: kb, Model: counting, St: re, Cfg: cfg, Loc: time.UTC, Lang: "en", Now: clock.Now, Workers: 1}
	run, err := c.RunDaily(context.Background(), day, false)
	if err != nil {
		t.Fatalf("resumed RunDaily: %v", err)
	}
	if got := run.Counts["digest_raw_reused"]; got != 2 {
		t.Fatalf("units reused from the stopped pass = %d, want 2 (counts %v)", got, run.Counts)
	}
	if counting.daily != 3 {
		t.Fatalf("digest calls on resume = %d, want 3", counting.daily)
	}
	if got := len(re.S.Digests); got != 5 {
		t.Fatalf("Digests after the resumed day = %d, want 5", got)
	}
	if p := curate.ReadDailyProbe(dir); len(p.Days) != 0 {
		t.Fatalf("checkpoint left after the resumed day: %+v", p)
	}
}

// TestAppCloseBoundedWaitWhenRunIgnoresCancel verifies that app.Close() honors its bounded
// shutdown grace window when an active model call ignores context cancellation, returning
// cleanly without panicking or closing the store underneath the live goroutine.
func TestAppCloseBoundedWaitWhenRunIgnoresCancel(t *testing.T) {
	const day = "2026-12-06"
	dir := t.TempDir()
	clock := &shutdownSynthClock{cur: time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC)}
	kb := buildShutdownSynthKB(t, day, 2)

	enteredModel := make(chan struct{})
	unblockModel := make(chan struct{})
	var enterOnce sync.Once
	mdl := &shutdownSynthModel{
		clock: clock,
		onUnit: func(_ context.Context, idx int) error {
			if idx == 1 {
				enterOnce.Do(func() { close(enteredModel) })
				<-unblockModel
				return context.Canceled
			}
			return nil
		},
	}

	a, st := newShutdownTestApp(t, dir, kb, mdl, clock)
	a.shutdownWait = 150 * time.Millisecond
	t.Cleanup(func() {
		select {
		case <-unblockModel:
		default:
			close(unblockModel)
		}
		a.runWG.Wait()
		_ = st.Close()
	})

	if !a.start(context.Background(), "daily", day) {
		t.Fatal("expected a.start to launch daily pass")
	}

	safety := time.NewTimer(30 * time.Second)
	defer safety.Stop()
	select {
	case <-enteredModel:
	case <-safety.C:
		t.Fatal("timed out waiting for daily pass to enter model call")
	}

	closed := make(chan struct{})
	go func() {
		a.Close()
		close(closed)
	}()

	closeDeadline := time.NewTimer(10 * time.Second)
	defer closeDeadline.Stop()
	select {
	case <-closed:
	case <-closeDeadline.C:
		t.Fatal("app.Close() did not return within bounded grace window")
	}

	// Release the stuck model call and ensure the goroutine unwinds cleanly without panicking
	// (confirming Close did not close st underneath it), and on-disk state stays consistent.
	close(unblockModel)
	unwindDone := make(chan struct{})
	go func() {
		a.runWG.Wait()
		close(unwindDone)
	}()
	unwindDeadline := time.NewTimer(30 * time.Second)
	defer unwindDeadline.Stop()
	select {
	case <-unwindDone:
	case <-unwindDeadline.C:
		t.Fatal("background run goroutine did not unwind after unblocking")
	}

	re, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer re.Close()
	if dc, derr := re.DoneCount(); derr != nil || dc != 1 { // seed only; done-index never leads state
		t.Fatalf("reopened DoneCount = %d (err=%v), want 1", dc, derr)
	}
}

// TestAppCloseTotalDeadlineBoundsStuckNonRunWorkers verifies that app.Close() enforces its
// shared total shutdown deadline across non-run background workers as well, returning promptly
// without closing the store underneath a live worker so callers can release signal masking and exit.
func TestAppCloseTotalDeadlineBoundsStuckNonRunWorkers(t *testing.T) {
	const day = "2026-12-06"
	dir := t.TempDir()
	clock := &shutdownSynthClock{cur: time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC)}
	kb := buildShutdownSynthKB(t, day, 1)
	mdl := &shutdownSynthModel{clock: clock}

	a, st := newShutdownTestApp(t, dir, kb, mdl, clock)
	a.shutdownWait = 150 * time.Millisecond

	workerEntered := make(chan struct{})
	unblockWorker := make(chan struct{})
	a.forgetWG.Add(1)
	go func() {
		defer a.forgetWG.Done()
		close(workerEntered)
		<-unblockWorker
	}()
	t.Cleanup(func() {
		select {
		case <-unblockWorker:
		default:
			close(unblockWorker)
		}
		a.forgetWG.Wait()
		_ = st.Close()
	})

	safety := time.NewTimer(30 * time.Second)
	defer safety.Stop()
	select {
	case <-workerEntered:
	case <-safety.C:
		t.Fatal("timed out waiting for synthetic background worker to start")
	}

	closed := make(chan struct{})
	go func() {
		a.Close()
		close(closed)
	}()

	closeDeadline := time.NewTimer(10 * time.Second)
	defer closeDeadline.Stop()
	select {
	case <-closed:
	case <-closeDeadline.C:
		t.Fatal("app.Close() did not return within total shutdown deadline when a background worker hung")
	}

	// Store must still be intact and usable while the stuck worker unwinds (Close skipped st.Close()).
	if dc, derr := st.DoneCount(); derr != nil || dc != 1 {
		t.Fatalf("store unexpectedly broken after bounded Close timeout: DoneCount=%d err=%v", dc, derr)
	}

	close(unblockWorker)
	workerDone := make(chan struct{})
	go func() {
		a.forgetWG.Wait()
		close(workerDone)
	}()
	unwindDeadline := time.NewTimer(30 * time.Second)
	defer unwindDeadline.Stop()
	select {
	case <-workerDone:
	case <-unwindDeadline.C:
		t.Fatal("background worker did not exit after unblocking")
	}
}
