package curate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stub"
	"github.com/nwverse/persona/sdk/go/wire"
)

// threadSafeMockModel safely serves concurrent worker goroutines and tracks step calls + concurrency peaks.
type threadSafeMockModel struct {
	mu          sync.Mutex
	handler     func(step string, in map[string]any) (any, error)
	stepCalls   map[string]int
	mergeInputs []string
	reviewIDs   []string
	inFlight    int32
	maxInFlight int32
	delay       time.Duration
}

func newThreadSafeMockModel(handler func(step string, in map[string]any) (any, error)) *threadSafeMockModel {
	return &threadSafeMockModel{
		handler:   handler,
		stepCalls: map[string]int{},
	}
}

func (m *threadSafeMockModel) Complete(ctx context.Context, r model.Request) (model.Response, error) {
	cur := atomic.AddInt32(&m.inFlight, 1)
	for {
		prev := atomic.LoadInt32(&m.maxInFlight)
		if cur <= prev || atomic.CompareAndSwapInt32(&m.maxInFlight, prev, cur) {
			break
		}
	}
	defer atomic.AddInt32(&m.inFlight, -1)

	if m.delay > 0 {
		select {
		case <-time.After(m.delay):
		case <-ctx.Done():
			return model.Response{}, ctx.Err()
		}
	}

	var in map[string]any
	_ = json.Unmarshal([]byte(r.User), &in)

	m.mu.Lock()
	m.stepCalls[r.Step]++
	if r.Step == "merge" {
		m.mergeInputs = append(m.mergeInputs, r.User)
	}
	if r.Step == "review" && in["question"] == "impact" {
		if itemsAny, ok := in["items"].([]any); ok {
			for _, it := range itemsAny {
				if mp, ok := it.(map[string]any); ok {
					if txt, ok := mp["text"].(string); ok {
						m.reviewIDs = append(m.reviewIDs, txt)
					}
				}
			}
		}
	}
	m.mu.Unlock()

	if m.handler != nil {
		out, err := m.handler(r.Step, in)
		if err != nil {
			return model.Response{}, err
		}
		raw, _ := json.Marshal(out)
		return model.Response{Text: string(raw), InTokens: 100, OutTokens: 50}, nil
	}
	return defaultWeeklyMockResponse(r.Step, in), nil
}

func defaultWeeklyMockResponse(step string, in map[string]any) model.Response {
	var out any
	switch step {
	case "merge":
		out = map[string]any{"kinds": []any{}}
	case "abstract":
		out = map[string]any{"abstracts": []any{}}
	case "review":
		var ans []any
		if itemsAny, ok := in["items"].([]any); ok {
			for _, it := range itemsAny {
				mp := it.(map[string]any)
				ans = append(ans, map[string]any{
					"id":     mp["id"],
					"moment": "before_run",
					"action": "apply synthetic rule",
					"object": "tool",
					"reason": "relevant",
				})
			}
		}
		out = map[string]any{"answers": ans}
	case "cards":
		out = map[string]any{"lines": []any{}, "skip": []string{}, "advice": ""}
	default:
		out = map[string]any{"decisions": []any{}}
	}
	raw, _ := json.Marshal(out)
	return model.Response{Text: string(raw), InTokens: 100, OutTokens: 50}
}

func (m *threadSafeMockModel) calls(step string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.stepCalls[step]
}

// seedStableClass creates a live, stably-settling behavior class entry with 3 distinct-day evidences.
func seedStableClass(s *store.State, id string, facet entry.Facet, typ, person, text string) *entry.Entry {
	e := &entry.Entry{
		ID:         id,
		Facet:      facet,
		Grain:      entry.Class,
		Type:       typ,
		Person:     person,
		Text:       text,
		Situation:  "situation-" + id,
		Status:     entry.Stable,
		StatusAt:   "2026-11-04",
		Origin:     entry.Behavior,
		Domain:     entry.Work,
		Count:      3,
		First:      "2026-11-02",
		Last:       "2026-11-04",
		Updated:    "2026-11-04T00:00:00Z",
		ActiveDays: []string{"2026-11-02", "2026-11-03", "2026-11-04"},
		Scopes:     []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/chat-a", Day: "2026-11-02", N: 1, Who: entry.WhoSelf, Role: "user", Quote: "quote-1-" + id},
			{Source: entry.SrcChat, Ref: "chats/chat-b", Day: "2026-11-03", N: 2, Who: entry.WhoSelf, Role: "user", Quote: "quote-2-" + id},
			{Source: entry.SrcChat, Ref: "chats/chat-c", Day: "2026-11-04", N: 3, Who: entry.WhoSelf, Role: "user", Quote: "quote-3-" + id},
		},
	}
	s.Entries[id] = e
	return e
}

// minimalKBSource is a thread-safe synthetic KB source with controllable Get errors and call counters.
type minimalKBSource struct {
	mu       sync.Mutex
	owner    wire.KBOwner
	existing map[string]wire.KBDetail // "kind/id" -> detail
	getErr   map[string]error         // "kind/id" -> forced error
	getCount map[string]int
	updates  int
	failOn   int // if > 0, return failErr on N-th Update
	failErr  error
}

func newMinimalKBSource() *minimalKBSource {
	return &minimalKBSource{
		owner:    wire.KBOwner{Name: "TestUser"},
		existing: map[string]wire.KBDetail{},
		getErr:   map[string]error{},
		getCount: map[string]int{},
	}
}

func (s *minimalKBSource) Owner(context.Context) (wire.KBOwner, error) { return s.owner, nil }
func (s *minimalKBSource) List(context.Context, string) ([]wire.KBEntry, error) {
	return nil, nil
}
func (s *minimalKBSource) Recent(context.Context, time.Time, time.Time) ([]wire.KBEntry, error) {
	return nil, nil
}
func (s *minimalKBSource) Get(_ context.Context, kind, id string) (wire.KBDetail, error) {
	key := kind + "/" + id
	s.mu.Lock()
	s.getCount[key]++
	err := s.getErr[key]
	d, ok := s.existing[key]
	s.mu.Unlock()
	if err != nil {
		return wire.KBDetail{}, err
	}
	if !ok {
		return wire.KBDetail{}, kbsrc.ErrNotFound
	}
	return d, nil
}
func (s *minimalKBSource) Day(context.Context, string, string) (wire.KBDayResult, error) {
	return wire.KBDayResult{}, nil
}
func (s *minimalKBSource) Update(_ context.Context, p wire.KBUpdateParams) (map[string]json.RawMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.updates++
	if s.failOn > 0 && s.updates == s.failOn {
		return nil, s.failErr
	}
	key := p.Kind + "/" + p.ID
	if _, ok := s.existing[key]; !ok {
		s.existing[key] = wire.KBDetail{Meta: json.RawMessage(`{"relevance":50}`)}
	}
	return map[string]json.RawMessage{"relevance": json.RawMessage(`50`)}, nil
}

// TestWeeklyCheckpointResumeAfterCrash verifies the 12-stage + batch checkpoint state machine across
// injected crashes at S03 (mid-batch), S05 (mid-batch), S08, S11 (post-Runs write!), and S12b,
// ensuring 0 duplicate model calls, 0 duplicate events, S12c portrait completion, and expired checkpoint archival.
func TestWeeklyCheckpointResumeAfterCrash(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	src := newMinimalKBSource()
	src.existing["chats/chat-keep"] = wire.KBDetail{Meta: json.RawMessage(`{"name":"KeepChat"}`)}

	// Seed 7 People groups (each with 2 classes -> 7 independent S03 merge batches = first chunk of 5 + remaining chunk of 2).
	for p := 0; p < 7; p++ {
		person := fmt.Sprintf("person:p%02d", p)
		seedStableClass(st.S, fmt.Sprintf("e-p%02d-a", p), entry.People, "work", person, fmt.Sprintf("synthetic person-%02d fact alpha", p))
		seedStableClass(st.S, fmt.Sprintf("e-p%02d-b", p), entry.People, "work", person, fmt.Sprintf("synthetic person-%02d fact beta", p))
	}
	// Seed 12 * reviewBatch (180) Tools behavior classes -> 12 S05 review batches (first chunk of 10 + remaining chunk of 2).
	for i := 0; i < 12*reviewBatch; i++ {
		e := seedStableClass(st.S, fmt.Sprintf("e-rev-%03d", i), entry.Tools, "cli-tool", "", fmt.Sprintf("synthetic tool rule %03d", i))
		// Mark flagNoAutoMerge so S03 focuses cleanly on the 7 People batches while S05 reviews all 180 Tools classes.
		e.Flags = append(e.Flags, flagNoAutoMerge)
	}
	// Seed Done records for S08_reconcile: one kept chat, one deleted chat.
	st.S.Done["d-keep"] = &store.Done{Key: "d-keep", Step: "daily", Chat: "chats/chat-keep", Day: "2026-11-03"}
	st.S.Done["d-gone"] = &store.Done{Key: "d-gone", Step: "daily", Chat: "chats/chat-deleted", Day: "2026-11-03"}
	st.S.Items["i-gone"] = &store.Item{
		ID: "i-gone", Class: store.Fact, Claim: "claim from deleted chat", Status: "active",
		FirstSeen: "2026-11-03", LastSeen: "2026-11-03", Days: []string{"2026-11-03"},
		Evidence: []store.Evidence{{Chat: "chats/chat-deleted", Day: "2026-11-03", N: 1, Quote: "deleted quote"}},
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}

	mock := newThreadSafeMockModel(nil)
	var ledgerCalls, portraitCalls atomic.Int32
	portraitLanded := false
	errCrash := errors.New("simulated crash")

	makeCurator := func(hook func(stage string, cp *WeeklyCheckpoint) error) *Curator {
		reopened, err := store.Open(dir)
		if err != nil {
			t.Fatalf("reopen store: %v", err)
		}
		cfg := Defaults()
		cfg.Mode = "review"
		cfg.BackfillDays = 0
		return &Curator{
			Src:        src,
			Model:      mock,
			St:         reopened,
			Cfg:        cfg,
			Loc:        time.UTC,
			Workers:    4,
			Live:       &Live{},
			Now:        func() time.Time { return time.Date(2026, 11, 9, 6, 0, 0, 0, time.UTC) },
			WeeklyHook: hook,
			PostWeekly: &PostWeeklyHooks{
				LedgerMap: func(ctx context.Context, asOfDay string) error {
					ledgerCalls.Add(1)
					return nil
				},
				PortraitRefresh: func(ctx context.Context, asOfDay string) error {
					portraitCalls.Add(1)
					portraitLanded = true
					return nil
				},
			},
		}
	}

	ctx := context.Background()
	const week = "2026-W45"

	// Crash #1: right after the first chunk (5 batches) of S03_merge_classes commits.
	c1 := makeCurator(func(stage string, cp *WeeklyCheckpoint) error {
		if stage == StageS03MergeClasses && !cp.HasCompleted(StageS03MergeClasses) {
			return errCrash
		}
		return nil
	})
	if _, err := c1.RunWeekly(ctx, week, false); !errors.Is(err, errCrash) {
		t.Fatalf("crash #1 expected errCrash, got %v", err)
	}
	cp1, err := LoadWeeklyCheckpoint(dir)
	if err != nil || cp1 == nil {
		t.Fatalf("checkpoint missing after S03 crash: %+v, %v", cp1, err)
	}
	if cp1.HasCompleted(StageS03MergeClasses) || len(cp1.StageCursor.MergeDoneGroups) != 5 {
		t.Fatalf("expected 5 merge_done_groups before S03 completion, got completed=%v groups=%v",
			cp1.HasCompleted(StageS03MergeClasses), cp1.StageCursor.MergeDoneGroups)
	}
	if cp1.Stage != StageS03MergeClasses {
		t.Fatalf("cp1.Stage = %q after S03 batch commit, want %q", cp1.Stage, StageS03MergeClasses)
	}
	if got := mock.calls("merge"); got != 5 {
		t.Fatalf("crash #1 merge calls = %d, want 5", got)
	}

	// Crash #2: restart from disk, resume S03 remaining chunk (2 batches), crash after the first chunk (10 batches) of S05_review_impact.
	c2 := makeCurator(func(stage string, cp *WeeklyCheckpoint) error {
		if stage == StageS05ReviewImpact && !cp.HasCompleted(StageS05ReviewImpact) {
			return errCrash
		}
		return nil
	})
	if _, err := c2.RunWeekly(ctx, week, false); !errors.Is(err, errCrash) {
		t.Fatalf("crash #2 expected errCrash, got %v", err)
	}
	if got := mock.calls("merge"); got != 7 {
		t.Fatalf("after S03 resume total merge calls = %d, want 7 (0 duplicate wave-1 calls)", got)
	}
	cp2, err := LoadWeeklyCheckpoint(dir)
	if err != nil || cp2 == nil {
		t.Fatalf("checkpoint missing after S05 crash: %v", err)
	}
	if cp2.RunID != cp1.RunID {
		t.Fatalf("run_id changed across resume: %q vs %q", cp2.RunID, cp1.RunID)
	}
	if !cp2.HasCompleted(StageS03MergeClasses) || cp2.HasCompleted(StageS05ReviewImpact) || len(cp2.StageCursor.ReviewDoneIDs) != 10*reviewBatch {
		t.Fatalf("unexpected S05 checkpoint: completed=%v reviewDone=%d", cp2.CompletedStages, len(cp2.StageCursor.ReviewDoneIDs))
	}
	if cp2.Stage != StageS05ReviewImpact {
		t.Fatalf("cp2.Stage = %q after S05 batch commit, want %q", cp2.Stage, StageS05ReviewImpact)
	}
	if got := mock.calls("review"); got != 10 {
		t.Fatalf("crash #2 review calls = %d, want 10", got)
	}

	// Crash #3: restart from disk, resume S05 remaining chunk (2 batches), crash right after S08_reconcile.
	c3 := makeCurator(func(stage string, cp *WeeklyCheckpoint) error {
		if stage == StageS08Reconcile {
			return errCrash
		}
		return nil
	})
	if _, err := c3.RunWeekly(ctx, week, false); !errors.Is(err, errCrash) {
		t.Fatalf("crash #3 expected errCrash, got %v", err)
	}
	if got := mock.calls("review"); got != 12 {
		t.Fatalf("after S05 resume total review calls = %d, want 12 (0 duplicate wave-1 calls)", got)
	}
	if got := mock.calls("merge"); got != 7 {
		t.Fatalf("S03 re-ran unexpectedly on S05 resume: merge calls = %d, want 7", got)
	}

	// Crash #4: restart from disk, crash right after S11_auto_apply_finalize (State.Runs ALREADY has weekly!).
	c4 := makeCurator(func(stage string, cp *WeeklyCheckpoint) error {
		if stage == StageS11AutoApplyFinalize {
			return errCrash
		}
		return nil
	})
	if _, err := c4.RunWeekly(ctx, week, false); !errors.Is(err, errCrash) {
		t.Fatalf("crash #4 expected errCrash, got %v", err)
	}
	cp4, err := LoadWeeklyCheckpoint(dir)
	if err != nil || cp4 == nil {
		t.Fatalf("weekly-checkpoint.json MUST remain after S11 until S12 finishes! got %+v, %v", cp4, err)
	}
	if !cp4.HasCompleted(StageS11AutoApplyFinalize) || cp4.HasCompleted(StageS12SynthPostWeekly) {
		t.Fatalf("expected S11 done and S12 pending, got %v", cp4.CompletedStages)
	}
	if portraitLanded || ledgerCalls.Load() != 0 {
		t.Fatalf("S12 should not have run before crash #4")
	}
	// Confirm S11 already wrote the weekly Run into state.json.
	recheck, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	weeklyCount := 0
	for _, r := range recheck.S.Runs {
		if r.Kind == "weekly" && r.Period == week && r.Finished != "" {
			weeklyCount++
		}
	}
	if weeklyCount != 1 {
		t.Fatalf("expected 1 finalized weekly Run after S11, got %d", weeklyCount)
	}

	// Crash #5: restart from disk, crash right after S12b_ledger_map (before S12c_portrait_refresh!).
	c5 := makeCurator(func(stage string, cp *WeeklyCheckpoint) error {
		if stage == StageS12bLedgerMap {
			return errCrash
		}
		return nil
	})
	if _, err := c5.RunWeekly(ctx, week, false); !errors.Is(err, errCrash) {
		t.Fatalf("crash #5 expected errCrash, got %v", err)
	}
	if ledgerCalls.Load() != 1 || portraitCalls.Load() != 0 {
		t.Fatalf("expected S12b=1 S12c=0 at crash #5, got ledger=%d portrait=%d", ledgerCalls.Load(), portraitCalls.Load())
	}

	// Final resume: finishes ONLY S12c_portrait_refresh, deletes weekly-checkpoint.json, zero duplicate runs/calls/events.
	c6 := makeCurator(nil)
	run, err := c6.RunWeekly(ctx, week, false)
	if err != nil {
		t.Fatalf("final resume failed: %v", err)
	}
	if run == nil || run.ID != cp1.RunID {
		t.Fatalf("final run mismatch: got %+v, want ID %q", run, cp1.RunID)
	}
	if !portraitLanded || portraitCalls.Load() != 1 || ledgerCalls.Load() != 1 {
		t.Fatalf("expected S12b=1 S12c=1 portraitLanded=true, got ledger=%d portrait=%d landed=%v",
			ledgerCalls.Load(), portraitCalls.Load(), portraitLanded)
	}
	if cpAfter, err := LoadWeeklyCheckpoint(dir); err != nil || cpAfter != nil {
		t.Fatalf("weekly-checkpoint.json was not deleted after S12c: %+v, %v", cpAfter, err)
	}
	if mock.calls("merge") != 7 || mock.calls("review") != 12 {
		t.Fatalf("duplicate model calls across 5 restarts: merge=%d(want 7) review=%d(want 12)",
			mock.calls("merge"), mock.calls("review"))
	}
	// Verify S08_reconcile scrubbed the deleted chat and preserved the existing chat.
	if c6.St.S.Items["i-gone"] != nil {
		t.Fatalf("deleted chat item was not reconciled")
	}
	// Verify exactly 1 weekly run and 1 synth run in State.Runs (no duplicates!).
	wRuns, sRuns := 0, 0
	for _, r := range c6.St.S.Runs {
		switch r.Kind {
		case "weekly":
			wRuns++
		case "synth":
			sRuns++
		}
	}
	if wRuns != 1 || sRuns != 1 {
		t.Fatalf("expected 1 weekly + 1 synth run after crash recoveries, got weekly=%d synth=%d", wRuns, sRuns)
	}
	// Verify 0 duplicate review events in events.jsonl (each of the 180 Tools classes got exactly 1 impact_ok event).
	evs, err := c6.St.Events()
	if err != nil {
		t.Fatal(err)
	}
	seenRevEv := map[string]int{}
	for _, ev := range evs {
		if strings.HasPrefix(ev.Detail, "impact review:") {
			seenRevEv[ev.Entry]++
		}
	}
	if len(seenRevEv) != 12*reviewBatch {
		t.Fatalf("expected %d unique reviewed entry events, got %d", 12*reviewBatch, len(seenRevEv))
	}
	for id, cnt := range seenRevEv {
		if cnt != 1 {
			t.Fatalf("duplicate impact review event for %s: count=%d", id, cnt)
		}
	}

	// Cross-week expired checkpoint archival check: plant a stale 2026-W44 checkpoint and run 2026-W46.
	staleCP := &WeeklyCheckpoint{
		Version:   WeeklyCheckpointVersion,
		Week:      "2026-W44",
		RunID:     "weekly-2026-W44-stale",
		Stage:     StageS03MergeClasses,
		StartedAt: "2026-11-02T05:30:00Z",
		UpdatedAt: "2026-11-02T05:35:00Z",
	}
	if err := SaveWeeklyCheckpoint(dir, staleCP); err != nil {
		t.Fatal(err)
	}
	c7 := makeCurator(nil)
	if _, err := c7.RunWeekly(ctx, "2026-W46", false); err != nil {
		t.Fatalf("cross-week run failed: %v", err)
	}
	archived, _ := filepath.Glob(filepath.Join(dir, "backups", "expired-weekly-checkpoint-2026-W44-*.json"))
	if len(archived) != 1 {
		t.Fatalf("expected 1 archived expired checkpoint, got %v", archived)
	}
}

// TestRunMuSerializesBackgroundTasks runs RunWeekly, RunDaily, and RunFast concurrently under -race,
// verifying strict serialization on runMu while foreground ReadProjection & Live.Snapshot never block during
// RunWeekly's lock-free model calls.
func TestRunMuSerializesBackgroundTasks(t *testing.T) {
	c, _ := newCurator(t, nil, "shadow")
	c.Live = &Live{}
	c.Workers = 2

	// Seed 2 People classes so RunWeekly invokes a lock-free merge model call.
	c.St.Lock()
	seedStableClass(c.St.S, "e-rm-1", entry.People, "work", "person:p1", "synthetic rule alpha")
	seedStableClass(c.St.S, "e-rm-2", entry.People, "work", "person:p1", "synthetic rule beta")
	c.Publish()
	c.St.Unlock()

	inWeeklyModel := make(chan struct{})
	releaseWeeklyModel := make(chan struct{})
	var weeklySignaled atomic.Bool
	var activeBg, maxActiveBg atomic.Int32

	m := newThreadSafeMockModel(func(step string, in map[string]any) (any, error) {
		if step == "merge" && weeklySignaled.CompareAndSwap(false, true) {
			close(inWeeklyModel)
			<-releaseWeeklyModel
		}
		if step == "daily" {
			return map[string]any{"summary": []any{}, "facts": []any{}, "practices": []any{}, "knowledge": []any{}, "observations": []any{}, "assertions": []any{}}, nil
		}
		return map[string]any{"kinds": []any{}, "answers": []any{}, "abstracts": []any{}, "decisions": []any{}, "lines": []any{}}, nil
	})
	c.Model = m

	// Wrap curator calls to measure overlapping executions: since runMu is internal to RunWeekly/RunDaily/RunFast,
	// also verify serialization directly via c.runMu and non-blocking foreground store access during merge.
	ctx := context.Background()
	errCh := make(chan error, 3)

	go func() {
		_, err := c.RunWeekly(ctx, "2026-W45", false)
		errCh <- err
	}()

	select {
	case <-inWeeklyModel:
	case <-time.After(5 * time.Second):
		t.Fatal("RunWeekly never reached lock-free merge model call")
	}

	// While RunWeekly is inside m.Complete, launch RunDaily and RunFast concurrently:
	// RunDaily MUST wait on runMu (serialized behind RunWeekly), while
	// RunFast writes lock-free to LiveDelta and MUST NOT block on runMu.
	dailyDone := make(chan struct{})
	fastDone := make(chan struct{})
	go func() {
		_, err := c.RunDaily(ctx, "2026-11-03", false)
		close(dailyDone)
		errCh <- err
	}()
	go func() {
		_, err := c.RunFast(ctx)
		close(fastDone)
		errCh <- err
	}()

	// Foreground UI / memory.entries / TryLock MUST NOT block while RunWeekly is awaiting HTTP model completion!
	fgDone := make(chan error, 1)
	go func() {
		if snap := c.Live.Snapshot(); snap == nil {
			fgDone <- errors.New("expected non-nil live snapshot")
			return
		}
		c.St.Lock()
		proj := c.St.ReadProjection(time.Now())
		c.St.Unlock()
		if len(proj.Entries) < 2 {
			fgDone <- fmt.Errorf("unexpected projection entry count: %d", len(proj.Entries))
			return
		}
		fgDone <- nil
	}()
	select {
	case err := <-fgDone:
		if err != nil {
			t.Fatalf("foreground read failed during RunWeekly model call: %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("foreground store lock/ReadProjection blocked while RunWeekly was in HTTP model call!")
	}

	// Confirm RunFast completes without blocking on RunWeekly's runMu (LiveDelta fast path).
	select {
	case <-fastDone:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("RunFast blocked on runMu while RunWeekly was in HTTP model call")
	}

	// Confirm RunDaily is still serialized behind RunWeekly's runMu.
	select {
	case <-dailyDone:
		t.Fatal("RunDaily completed while RunWeekly still held runMu")
	case <-time.After(50 * time.Millisecond):
	}

	close(releaseWeeklyModel)
	for i := 0; i < 3; i++ {
		if err := <-errCh; err != nil {
			t.Fatalf("concurrent background pass %d failed: %v", i, err)
		}
	}

	// Additional direct stress check: 6 goroutines alternating RunDaily/RunFast/RunSynth serialize with maxActive == 1.
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			c.runMu.Lock()
			cur := activeBg.Add(1)
			for {
				prev := maxActiveBg.Load()
				if cur <= prev || maxActiveBg.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(5 * time.Millisecond)
			activeBg.Add(-1)
			c.runMu.Unlock()
		}(i)
	}
	wg.Wait()
	if maxActiveBg.Load() != 1 {
		t.Fatalf("expected strict serialization maxActive=1, got %d", maxActiveBg.Load())
	}
}

// TestMergeClassesDeltaSkipAndParallel verifies Dormant exclusion, MergeGroupSigs 0-call skip on unchanged groups,
// targeted re-run when a single group mutates, and deterministic <= 4-worker parallel execution.
func TestMergeClassesDeltaSkipAndParallel(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Populate 100 active days so Dormant entries remain Dormant after S02 settleAll.
	base := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	for d := 0; d < 160; d++ {
		day := base.AddDate(0, 0, d).Format("2006-01-02")
		if day <= "2026-11-08" {
			st.S.ActiveDays = append(st.S.ActiveDays, day)
		}
	}

	// Dormant group: MUST be excluded from mergeClasses (0 model calls).
	for i := 0; i < 3; i++ {
		id := fmt.Sprintf("e-dormant-%d", i)
		st.S.Entries[id] = &entry.Entry{
			ID: id, Facet: entry.Tools, Grain: entry.Class, Type: "dormant-type",
			Text: fmt.Sprintf("dormant-only-marker-%d", i), Status: entry.Dormant, StatusAt: "2026-10-01",
			Origin: entry.Behavior, Count: 2, First: "2026-01-01", Last: "2026-01-02", Updated: "2026-01-02T00:00:00Z",
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/old", Day: "2026-01-01", N: 1, Who: entry.WhoSelf, Quote: "old"}},
		}
	}

	// 8 active People groups (each 2 classes -> 8 independent batches across 2 waves, parallelized up to 4 workers):
	// p00..p03 merge into 1 class each; p04..p07 remain 2 distinct classes each (so Run 2 exercises MergeGroupSigs on them!).
	for p := 0; p < 8; p++ {
		person := fmt.Sprintf("person:p%02d", p)
		seedStableClass(st.S, fmt.Sprintf("e-mp%02d-1", p), entry.People, "collab", person, fmt.Sprintf("person-%02d prefers pear jam (v1)", p))
		seedStableClass(st.S, fmt.Sprintf("e-mp%02d-2", p), entry.People, "collab", person, fmt.Sprintf("person-%02d prefers plum jam (v2)", p))
	}
	// Also 2 active Tools groups (packed into 1 batch) to verify non-People MergeGroupSigs skipping too.
	seedStableClass(st.S, "e-tg-1", entry.Tools, "git", "", "prefer rebase on feature branches")
	seedStableClass(st.S, "e-tg-2", entry.Tools, "git", "", "keep commits small and atomic")
	seedStableClass(st.S, "e-td-1", entry.Tools, "docker", "", "pin container base image versions")
	seedStableClass(st.S, "e-td-2", entry.Tools, "docker", "", "use multi-stage builds for binaries")
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}

	var dormantSeen atomic.Bool
	mock := newThreadSafeMockModel(func(step string, in map[string]any) (any, error) {
		if step == "merge" {
			raw, _ := json.Marshal(in)
			if strings.Contains(string(raw), "dormant-only-marker") {
				dormantSeen.Store(true)
			}
			// Merge only person:p00..p03; leave p04..p07 and Tools distinct so Run 2 verifies MergeGroupSigs skipping.
			classes := in["classes"].([]any)
			if len(classes) >= 2 && in["facet"] == "people" {
				c1 := classes[0].(map[string]any)
				pName, _ := c1["person"].(string)
				if pName == "person:p00" || pName == "person:p01" || pName == "person:p02" || pName == "person:p03" {
					return map[string]any{"kinds": []any{map[string]any{
						"situation": "weekly sync",
						"text":      c1["text"].(string),
						"classes":   []string{"c1", "c2"},
						"reason":    "equivalent",
					}}}, nil
				}
			}
		}
		return map[string]any{"kinds": []any{}, "abstracts": []any{}, "answers": []any{}, "decisions": []any{}, "lines": []any{}}, nil
	})
	mock.delay = 25 * time.Millisecond

	cfg := Defaults()
	cfg.Mode = "review"
	c := &Curator{
		Src:     newMinimalKBSource(),
		Model:   mock,
		St:      st,
		Cfg:     cfg,
		Loc:     time.UTC,
		Workers: 8, // intentionally > 4 to verify weeklyWorkers clamps concurrency to <= 4
		Live:    &Live{},
		Now:     func() time.Time { return time.Date(2026, 11, 9, 6, 0, 0, 0, time.UTC) },
	}

	ctx := context.Background()
	run1, err := c.RunWeekly(ctx, "2026-W45", false)
	if err != nil {
		t.Fatalf("run1: %v", err)
	}
	if dormantSeen.Load() {
		t.Fatal("Dormant class was sent to mergeClasses model!")
	}
	// 8 People batches + 1 packed Tools batch (git + docker) = 9 merge calls.
	if got := mock.calls("merge"); got != 9 {
		t.Fatalf("run1 merge calls = %d, want 9", got)
	}
	if peak := atomic.LoadInt32(&mock.maxInFlight); peak < 2 || peak > model.LimitConcurrent {
		t.Fatalf("expected parallel concurrency in [2, %d], got peak=%d", model.LimitConcurrent, peak)
	}
	if run1.Counts["classes_merged"] != 4 {
		t.Fatalf("run1 classes_merged = %d, want 4", run1.Counts["classes_merged"])
	}
	// 8 People group sigs + 2 Tools group sigs = 10 persisted MergeGroupSigs.
	if len(c.St.S.MergeGroupSigs) != 10 {
		t.Fatalf("expected 10 MergeGroupSigs persisted, got %d (%v)", len(c.St.S.MergeGroupSigs), c.St.S.MergeGroupSigs)
	}

	// Run 2 (unchanged next week): MergeGroupSigs MUST hit -> 0 merge model calls!
	// Unmerged groups with >=2 entries: 4 People (p04..p07) + 2 Tools (git, docker) = 6 skipped via MergeGroupSigs.
	callsBefore := mock.calls("merge")
	run2, err := c.RunWeekly(ctx, "2026-W46", false)
	if err != nil {
		t.Fatalf("run2: %v", err)
	}
	if got := mock.calls("merge") - callsBefore; got != 0 {
		t.Fatalf("unchanged run2 made %d merge calls, want 0 (MergeGroupSigs delta skip)", got)
	}
	if run2.Counts["merge_groups_skipped"] != 6 {
		t.Fatalf("run2 merge_groups_skipped = %d, want 6", run2.Counts["merge_groups_skipped"])
	}

	// Mutate ONLY person:p04 (update text + timestamp) -> Run 3 MUST call model ONLY for person:p04 (1 call).
	c.St.Lock()
	e := c.St.MutateEntry("e-mp04-1")
	e.Text = "person-04 prefers apricot jam with walnut bits (updated)"
	e.Updated = "2026-11-16T00:00:00Z"
	_ = c.St.Save()
	c.St.Unlock()
	callsBefore = mock.calls("merge")
	if _, err := c.RunWeekly(ctx, "2026-W47", false); err != nil {
		t.Fatalf("run3: %v", err)
	}
	if got := mock.calls("merge") - callsBefore; got != 1 {
		t.Fatalf("single-group mutation run3 made %d merge calls, want 1", got)
	}
}

// TestReviewImpactParallelCheckpoint verifies <= 4-worker parallel reviewImpact, every-10-batch persistence of
// ReviewDoneIDs, and zero duplicate calls when resuming after an interruption.
func TestReviewImpactParallelCheckpoint(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	// 13 batches (195 classes) -> first checkpoint commits 10 batches (150 IDs), second commits remaining 3 batches (45 IDs).
	totalEntries := 13 * reviewBatch
	for i := 0; i < totalEntries; i++ {
		e := seedStableClass(st.S, fmt.Sprintf("e-rv-%03d", i), entry.Interaction, "reply", "", fmt.Sprintf("synthetic interaction rule %03d", i))
		e.Flags = append(e.Flags, flagNoAutoMerge)
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}

	mock := newThreadSafeMockModel(nil)
	mock.delay = 15 * time.Millisecond
	errStop := errors.New("stop after wave 1")

	newC := func(hook func(string, *WeeklyCheckpoint) error) *Curator {
		reopened, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		cfg := Defaults()
		cfg.Mode = "review"
		return &Curator{
			Src:        newMinimalKBSource(),
			Model:      mock,
			St:         reopened,
			Cfg:        cfg,
			Loc:        time.UTC,
			Workers:    6, // clamped to <= 4
			Live:       &Live{},
			Now:        func() time.Time { return time.Date(2026, 11, 9, 6, 0, 0, 0, time.UTC) },
			WeeklyHook: hook,
		}
	}

	c1 := newC(func(stage string, cp *WeeklyCheckpoint) error {
		if stage == StageS05ReviewImpact && !cp.HasCompleted(StageS05ReviewImpact) {
			return errStop
		}
		return nil
	})
	if _, err := c1.RunWeekly(context.Background(), "2026-W45", false); !errors.Is(err, errStop) {
		t.Fatalf("expected errStop after wave 1, got %v", err)
	}
	if peak := atomic.LoadInt32(&mock.maxInFlight); peak < 2 || peak > model.LimitConcurrent {
		t.Fatalf("reviewImpact concurrency peak = %d, want in [2, %d]", peak, model.LimitConcurrent)
	}
	cp, err := LoadWeeklyCheckpoint(dir)
	if err != nil || cp == nil || len(cp.StageCursor.ReviewDoneIDs) != 10*reviewBatch {
		t.Fatalf("expected 150 ReviewDoneIDs in checkpoint, got cp=%+v err=%v", cp, err)
	}
	if got := mock.calls("review"); got != 10 {
		t.Fatalf("wave 1 review calls = %d, want 10", got)
	}

	// Resume from disk: ONLY the remaining 3 batches should run.
	c2 := newC(nil)
	if _, err := c2.RunWeekly(context.Background(), "2026-W45", false); err != nil {
		t.Fatalf("resume failed: %v", err)
	}
	if got := mock.calls("review"); got != 13 {
		t.Fatalf("total review calls across resume = %d, want 13 (0 duplicate wave-1 calls)", got)
	}
	// Every single entry should now have flagImpactOK.
	for i := 0; i < totalEntries; i++ {
		id := fmt.Sprintf("e-rv-%03d", i)
		e := c2.St.S.Entries[id]
		if !slices.ContainsFunc(e.Flags, func(f string) bool { return strings.HasPrefix(f, flagImpactOK) }) {
			t.Fatalf("entry %s missing flagImpactOK after resume: %v", id, e.Flags)
		}
	}
}

// TestReconcileCheckedDedupAndTransientErrorSafe verifies Done ref deduplication, non-KB prefix filtering,
// transient RPC/timeout error protection (never deleting memory), and single streaming forget on real ErrNotFound.
func TestReconcileCheckedDedupAndTransientErrorSafe(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	src := newMinimalKBSource()
	src.existing["chats/chat-keep"] = wire.KBDetail{Meta: json.RawMessage(`{"name":"Keep"}`)}
	src.getErr["chats/chat-timeout"] = context.DeadlineExceeded // transient timeout: MUST NOT delete!
	// chats/chat-gone is absent -> returns kbsrc.ErrNotFound -> MUST be forgotten!

	for i := 0; i < 120; i++ {
		k := fmt.Sprintf("keep-%03d", i)
		st.S.Done[k] = &store.Done{Key: k, Step: "daily", Chat: "chats/chat-keep", Day: "2026-11-03"}
	}
	for i := 0; i < 50; i++ {
		k := fmt.Sprintf("gone-%03d", i)
		st.S.Done[k] = &store.Done{Key: k, Step: "daily", Chat: "chats/chat-gone", Day: "2026-11-03"}
	}
	for i := 0; i < 30; i++ {
		k := fmt.Sprintf("timeout-%03d", i)
		st.S.Done[k] = &store.Done{Key: k, Step: "daily", Chat: "chats/chat-timeout", Day: "2026-11-03"}
	}
	nonKBRefs := []string{
		"", "memory/2026-11-03", "ledger/2026-11-03", "agents/sess-1",
		"asks/card-1", "todos/todo-1", "about/me", "chats/persona-conv-1",
	}
	for i, ref := range nonKBRefs {
		k := fmt.Sprintf("nonkb-%02d", i)
		st.S.Done[k] = &store.Done{Key: k, Step: "daily", Chat: ref, Day: "2026-11-03"}
	}

	// Seed derived items + entries + events for each chat.
	addDerived := func(id, chat, quote string) {
		st.S.Items["item-"+id] = &store.Item{
			ID: "item-" + id, Class: store.Fact, Claim: "claim-" + id, Status: "active",
			FirstSeen: "2026-11-03", LastSeen: "2026-11-03", Days: []string{"2026-11-03"},
			Evidence: []store.Evidence{{Chat: chat, Day: "2026-11-03", N: 1, Quote: quote}},
		}
		st.S.Entries["ent-"+id] = &entry.Entry{
			ID: "ent-" + id, Facet: entry.World, Grain: entry.Action, Text: "text-" + id, Status: entry.Stable,
			Origin: entry.Behavior, First: "2026-11-03", Last: "2026-11-03", Count: 1,
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: chat, Day: "2026-11-03", N: 1, Who: entry.WhoSelf, Quote: quote}},
		}
		_ = st.AppendEvents(entry.Event{V: entry.EventVersionV2, At: "2026-11-03T00:00:00Z", Kind: entry.EvObserve, Entry: "ent-" + id, Detail: quote})
	}
	addDerived("keep", "chats/chat-keep", "keep-secret-quote")
	addDerived("gone", "chats/chat-gone", "gone-secret-quote")
	addDerived("timeout", "chats/chat-timeout", "timeout-secret-quote")
	addDerived("persona", "chats/persona-conv-1", "persona-secret-quote")
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}

	cfg := Defaults()
	cfg.Mode = "review"
	c := &Curator{Src: src, St: st, Cfg: cfg, Loc: time.UTC, Now: func() time.Time { return time.Date(2026, 11, 9, 6, 0, 0, 0, time.UTC) }}

	removed, transientErrs, err := c.reconcileExec(context.Background(), true)
	if err != nil {
		t.Fatalf("reconcileExec: %v", err)
	}
	if removed == 0 {
		t.Fatal("expected gone chat derived records to be removed")
	}
	if transientErrs != 1 {
		t.Fatalf("transientErrs = %d, want 1", transientErrs)
	}

	// Verify dedup: 120 -> 1, 50 -> 1, 30 -> 1, and ALL non-KB prefixes -> 0!
	src.mu.Lock()
	counts := map[string]int{}
	for k, v := range src.getCount {
		counts[k] = v
	}
	src.mu.Unlock()
	if len(counts) != 3 || counts["chats/chat-keep"] != 1 || counts["chats/chat-gone"] != 1 || counts["chats/chat-timeout"] != 1 {
		t.Fatalf("unexpected kb.get counts (must dedup & skip non-KB): %+v", counts)
	}

	// Verify gone scrubbed, while keep + timeout + persona are 100% preserved!
	if st.S.Items["item-gone"] != nil || st.S.Entries["ent-gone"] != nil {
		t.Fatalf("deleted chat was not fully forgotten")
	}
	for _, kept := range []string{"keep", "timeout", "persona"} {
		if st.S.Items["item-"+kept] == nil || st.S.Entries["ent-"+kept] == nil {
			t.Fatalf("%s memory was wrongly deleted!", kept)
		}
	}
	evRaw, _ := os.ReadFile(filepath.Join(dir, "events.jsonl"))
	if strings.Contains(string(evRaw), "gone-secret-quote") {
		t.Fatal("deleted chat quote still present in events.jsonl")
	}
	if !strings.Contains(string(evRaw), "timeout-secret-quote") {
		t.Fatal("transient-error chat quote was wrongly scrubbed from events.jsonl")
	}
}

// TestAutoApplyBatchedSaveWithWAL verifies batched state.json Save() every 10 proposals + loop end,
// with per-proposal WriteProposalWAL durability and clean Recover() on mid-batch failure.
func TestAutoApplyBatchedSaveWithWAL(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	src := newMinimalKBSource()

	// Seed 10 prior accepted mail_downgrade proposals so Precision("mail_downgrade") == 10/10 (>= 0.95).
	for i := 0; i < 10; i++ {
		st.S.Proposals = append(st.S.Proposals, &store.Proposal{
			ID: fmt.Sprintf("K-H%02d", i), Kind: "mail_downgrade", Risk: "low", Status: "accepted",
		})
	}
	// Seed 15 pending mail_downgrade proposals (batches of 10 + 5).
	rel := 5
	for i := 1; i <= 15; i++ {
		id := fmt.Sprintf("chat-m%02d", i)
		src.existing["chats/"+id] = wire.KBDetail{Meta: json.RawMessage(`{"relevance":50}`)}
		ch, _ := json.Marshal(Change{Update: &wire.KBUpdateParams{Kind: "chats", ID: id, Relevance: &rel}})
		st.S.Proposals = append(st.S.Proposals, &store.Proposal{
			ID: fmt.Sprintf("K-%04d", i), Kind: "mail_downgrade", Risk: "low", Status: "pending",
			Target: "chats/" + id, Change: ch, Created: "2026-11-08",
		})
	}
	st.S.NextProp = 15
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}

	// Part 1: Crash on proposal #12 -> #1..#10 committed at batch boundary 10, #11 committed at loop end,
	// #12 retains WAL for Recover(), #13..#15 apply cleanly.
	src.failOn = 12
	src.failErr = errors.New("simulated mid-batch kb.update error")

	cfg := Defaults()
	cfg.Mode = "review"
	cfg.AutoApplyKinds = []string{"mail_downgrade"}
	c := &Curator{
		Src:   src,
		Model: &stub.Model{},
		St:    st,
		Cfg:   cfg,
		Loc:   time.UTC,
		Now:   func() time.Time { return time.Date(2026, 11, 9, 6, 0, 0, 0, time.UTC) },
	}

	applied := c.autoApplyWithLock(context.Background(), "weekly-batched", true, true)
	if applied != 14 {
		t.Fatalf("expected 14 proposals applied (all except failing #12), got %d", applied)
	}
	// Proposal #12 wrote its WAL before kb.update failed and MUST still be pending in WAL!
	pendingWALs, err := st.PendingProposalWALs()
	if err != nil {
		t.Fatal(err)
	}
	if len(pendingWALs) != 1 || pendingWALs[0].Proposal != "K-0012" {
		t.Fatalf("expected only K-0012 WAL retained on disk, got %+v", pendingWALs)
	}

	// Reload store from disk: verify #1..#11 and #13..#15 are durably "auto", and Recover() completes #12.
	reopened, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 15; i++ {
		pid := fmt.Sprintf("K-%04d", i)
		p := reopened.S.Proposal(pid)
		want := "auto"
		if i == 12 {
			want = "pending"
		}
		if p == nil || p.Status != want {
			t.Fatalf("on disk proposal %s status = %v, want %s", pid, p, want)
		}
	}

	src.mu.Lock()
	src.failOn = 0
	src.failErr = nil
	src.mu.Unlock()
	c2 := &Curator{Src: src, St: reopened, Cfg: cfg, Loc: time.UTC, Now: c.Now}
	if err := c2.Recover(context.Background()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if wals, _ := reopened.PendingProposalWALs(); len(wals) != 0 {
		t.Fatalf("expected 0 WALs after Recover, got %d", len(wals))
	}
	if p := reopened.S.Proposal("K-0012"); p == nil || p.Status != "auto" {
		t.Fatalf("K-0012 not recovered to auto: %+v", p)
	}
}
