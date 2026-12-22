package curate

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	recallpkg "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/recall"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// v07PR4MockModel is a strictly thread-safe deterministic mock model (0 network/API calls)
// supporting controlled pause gates to test concurrency while Daily or Weekly holds runMu.
type v07PR4MockModel struct {
	mu           sync.Mutex
	calls        map[string]int
	dailyEntered chan struct{}
	dailyOnce    sync.Once
	releaseDaily chan struct{}
	dailyHandler func(req model.Request) (model.Response, error)
}

func (m *v07PR4MockModel) Complete(ctx context.Context, r model.Request) (model.Response, error) {
	m.mu.Lock()
	if m.calls == nil {
		m.calls = map[string]int{}
	}
	m.calls[r.Step]++
	handler := m.dailyHandler
	entered := m.dailyEntered
	release := m.releaseDaily
	m.mu.Unlock()

	if r.Step == "daily" {
		if entered != nil {
			m.dailyOnce.Do(func() { close(entered) })
		}
		if release != nil {
			select {
			case <-release:
			case <-ctx.Done():
				return model.Response{}, ctx.Err()
			}
		}
		if handler != nil {
			return handler(r)
		}
	}
	switch r.Step {
	case "triage":
		return model.Response{Text: `{"admit":"include","category":"work","reason":"synthetic"}`}, nil
	case "daily":
		return model.Response{Text: `{"observations":[],"facts":[],"practices":[],"knowledge":[],"relations":[]}`}, nil
	case "consolidate":
		return model.Response{Text: `{"decisions":[]}`}, nil
	case "abstract":
		return model.Response{Text: `{"abstracts":[]}`}, nil
	case "review":
		return model.Response{Text: `{"answers":[]}`}, nil
	case "merge":
		return model.Response{Text: `{"kinds":[]}`}, nil
	case "rewrite":
		return model.Response{Text: `{"items":[]}`}, nil
	case "cards":
		return model.Response{Text: `{"lines":[],"skip":[],"advice":""}`}, nil
	default:
		return model.Response{Text: `{}`}, nil
	}
}

func (m *v07PR4MockModel) CallCount(step string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls[step]
}

type v07PR4ChatSpec struct {
	ID    string
	Name  string
	Day   string
	Lines []string
}

func makeV07PR4Fixture(t *testing.T, chats ...v07PR4ChatSpec) (*kbsrc.Fixture, string) {
	t.Helper()
	dir := t.TempDir()
	writeFile := func(p, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(filepath.Join(dir, "owner.json"), `{"name":"Psi Synthex","aliases":["Psi"]}`)
	for _, ch := range chats {
		meta := map[string]any{
			"source": "persona",
			"kind":   "assistant",
			"name":   ch.Name,
			"id":     ch.ID,
			"people": []string{"Psi Synthex", "Assistant"},
		}
		mb, _ := json.Marshal(meta)
		writeFile(filepath.Join(dir, "chats", ch.ID, "meta.json"), string(mb))
		var sb strings.Builder
		sb.WriteString("# " + ch.Day + "\n\n")
		for _, l := range ch.Lines {
			sb.WriteString(l + "\n")
		}
		writeFile(filepath.Join(dir, "chats", ch.ID, "messages", ch.Day+".md"), sb.String())
	}
	fx, err := kbsrc.LoadFixture(dir)
	if err != nil {
		t.Fatalf("LoadFixture: %v", err)
	}
	return fx, dir
}

// Test 1: Daily holds runMu while concurrent mark_wrong executes via LiveDelta:
//   - Local exits suppress the target in < 1s without waiting for Daily;
//   - Daily attempts to re-observe the same entry during digestion -> Observe skips it;
//   - Daily finishes with strict Drain -> Save -> Publish -> Truncate -> 0 resurrection in primary state & ledger;
//   - Symmetric restore via LiveDelta re-enables immediately and persists cleanly on replay.
func TestV07ConcurrentMarkWrongWhileDailyHoldsRunMu(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	day := "2026-12-02"
	now := time.Date(2026, 12, 2, 14, 0, 0, 0, time.UTC)
	ruleText := "Always stack apple crates on pallets in every cellar"

	targetID := EntryID(entry.Interaction, entry.Action, ruleText, "")
	st.S.ActiveDays = []string{"2026-12-01", day}
	st.S.Entries[targetID] = &entry.Entry{
		ID:     targetID,
		Facet:  entry.Interaction,
		Grain:  entry.Action,
		Type:   "correction",
		Text:   ruleText,
		Status: entry.Stable,
		Origin: entry.Behavior,
		Count:  2,
		First:  "2026-12-01",
		Last:   "2026-12-01",
		Evidence: []entry.Evidence{{
			Source:    entry.SrcAssistant,
			Ref:       "chats/persona-main",
			Day:       "2026-12-01",
			N:         1,
			Who:       entry.WhoSelf,
			Authority: entry.AuthDirectSelfCorrection,
			Quote:     "Please stack apple crates on pallets",
		}},
	}
	if err := st.Save(); err != nil {
		t.Fatalf("initial save: %v", err)
	}

	src, _ := makeV07PR4Fixture(t, v07PR4ChatSpec{
		ID:   "persona-main",
		Name: "Alpha Assistant",
		Day:  day,
		Lines: []string{
			"- 10:00 " + norm.Me + ": Please stack apple crates on pallets in the cellar",
			"- 10:01 Assistant: Noted.",
		},
	})
	mock := &v07PR4MockModel{
		dailyEntered: make(chan struct{}),
		releaseDaily: make(chan struct{}),
		dailyHandler: func(_ model.Request) (model.Response, error) {
			// Daily tries to re-observe the exact same entry while running!
			out := map[string]any{
				"observations": []map[string]any{{
					"facet":      "interaction",
					"type":       "rule",
					"text":       ruleText,
					"situation":  "When stocking the cellar",
					"choice":     ruleText,
					"domain":     "work",
					"confidence": "high",
					"impact":     map[string]any{"moment": "every_turn", "action": "lift each apple crate onto a pallet before stacking"},
					"evidence":   []map[string]any{{"n": 3, "quote": "Please stack apple crates on pallets in the cellar"}},
				}},
			}
			b, _ := json.Marshal(out)
			return model.Response{Text: string(b)}, nil
		},
	}

	cfg := Defaults()
	cfg.Language = "en"
	cfg.AdmitAllBelowTokens = 100000
	cfg.BackfillDays = 0
	c := &Curator{
		Src:   src,
		Model: mock,
		St:    st,
		Cfg:   cfg,
		Loc:   time.UTC,
		Now:   func() time.Time { return now },
		Live:  &Live{},
	}
	st.Lock()
	c.Publish()
	st.Unlock()

	// Start RunDaily in background; wait until it holds runMu + St.Lock() inside the model call.
	dailyDone := make(chan error, 1)
	go func() {
		_, rerr := c.RunDaily(context.Background(), day, false)
		dailyDone <- rerr
	}()
	select {
	case <-mock.dailyEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("RunDaily did not reach model call in time")
	}

	// While Daily holds runMu, call MarkWrongLiveDelta and verify <1s local exit suppression!
	t0 := time.Now()
	ev, err := c.MarkWrongLiveDelta([]string{targetID}, "assistant", "synthetic misread rule")
	if err != nil {
		close(mock.releaseDaily)
		t.Fatalf("MarkWrongLiveDelta: %v", err)
	}
	if ev.EventID == "" {
		close(mock.releaseDaily)
		t.Fatalf("expected non-empty EventID")
	}
	eff, addedTS, _ := c.EffectiveState(c.Live.Snapshot().State)
	if eff.Entries[targetID].Live() {
		close(mock.releaseDaily)
		t.Fatalf("EffectiveState did not suppress %s immediately", targetID)
	}
	cands, _ := memsrc.CompileResidentWithOptions(eff, memsrc.LineageTombstoneExtras(addedTS), memsrc.ResidentBytes, memsrc.CompileOptions{AsOfDay: day})
	for _, cand := range cands {
		if cand.ID == targetID || strings.Contains(cand.Text, ruleText) {
			close(mock.releaseDaily)
			t.Fatalf("memsrc.CompileResident still emitted marked-wrong entry: %+v", cand)
		}
	}
	res := recallpkg.Search(eff, recallpkg.Query{Text: "apple crates", Today: day, Limit: 10})
	for _, h := range res.Hits {
		if h.ID == targetID {
			close(mock.releaseDaily)
			t.Fatalf("recall.Search still returned marked-wrong entry: %+v", h)
		}
	}
	if elapsed := time.Since(t0); elapsed >= time.Second {
		close(mock.releaseDaily)
		t.Fatalf("mark_wrong suppression took %v, want < 1s", elapsed)
	}

	// Release Daily and let it finish (trying to re-observe ruleText, then draining & truncating LiveDelta).
	close(mock.releaseDaily)
	select {
	case rerr := <-dailyDone:
		if rerr != nil {
			t.Fatalf("RunDaily failed: %v", rerr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RunDaily timed out after release")
	}

	// Verify 0 resurrection in primary state, live snapshot, and truncated live-delta.jsonl.
	st.Lock()
	eAfter := st.S.Entries[targetID]
	appliedAt := st.S.AppliedLiveDelta[ev.EventID]
	st.Unlock()
	if eAfter == nil || eAfter.Live() {
		t.Fatalf("marked-wrong entry resurrected after Daily drain: %+v", eAfter)
	}
	if eAfter.Count != 2 {
		t.Fatalf("marked-wrong entry count incremented during Daily: got %d, want 2", eAfter.Count)
	}
	if appliedAt == "" {
		t.Fatalf("AppliedLiveDelta missing drained event_id %s", ev.EventID)
	}
	if raw, err := os.ReadFile(filepath.Join(dir, store.LiveDeltaFile)); err == nil && len(raw) != 0 {
		t.Fatalf("live-delta.jsonl not truncated after Daily Publish: %d bytes remain", len(raw))
	}

	// Verify symmetric restore via LiveDelta re-enables immediately and persists on ReplayLiveDelta.
	restEv, err := c.RestoreLiveDelta([]string{targetID}, "user", "restored by owner")
	if err != nil {
		t.Fatalf("RestoreLiveDelta: %v", err)
	}
	effRestored, _, _ := c.EffectiveState(c.Live.Snapshot().State)
	if !effRestored.Entries[targetID].Live() {
		t.Fatalf("RestoreLiveDelta did not restore entry immediately in overlay")
	}
	if _, err := c.ReplayLiveDelta(context.Background()); err != nil {
		t.Fatalf("ReplayLiveDelta after restore: %v", err)
	}
	st.Lock()
	restoredPrimary := st.S.Entries[targetID].Live()
	restoredApplied := st.S.AppliedLiveDelta[restEv.EventID]
	st.Unlock()
	if !restoredPrimary || restoredApplied == "" {
		t.Fatalf("RestoreLiveDelta did not persist to primary state: live=%v applied=%q", restoredPrimary, restoredApplied)
	}
}

// Test 2: Concurrent Fast-Path while Daily and Weekly hold runMu:
//   - RunFast completes without waiting for Daily/Weekly;
//   - Fast correction is immediately visible via overlay (Band 0 [热] + recall);
//   - After Daily/Weekly commits & drains LiveDelta (even when Daily digests the same line),
//     entry Count == 1, 0 duplicate evidence lines, and live-delta.jsonl is truncated.
func TestV07ConcurrentFastWithDailyAndWeekly(t *testing.T) {
	t.Run("fast_concurrent_with_daily_immediate_visibility_and_zero_double_count", func(t *testing.T) {
		dir := t.TempDir()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}
		day := "2026-12-02"
		now := time.Date(2026, 12, 2, 15, 0, 0, 0, time.UTC)
		corrText := "Always check every seed tray for mould before sowing the next batch"

		src, _ := makeV07PR4Fixture(t, v07PR4ChatSpec{
			ID:   "persona-main",
			Name: "Alpha Assistant",
			Day:  day,
			Lines: []string{
				"- 10:00 Assistant: Should I sow the next batch now?",
				"- 10:01 " + norm.Me + ": Mouldy trays again? Always check every seed tray for mould before sowing the next batch.",
			},
		})

		// Daily blocks on its first model call; Fast runs concurrently using the same mock (without blocking!).
		var mu sync.Mutex
		dailyEntered := make(chan struct{})
		releaseDaily := make(chan struct{})
		dailyBlockedOnce := false
		mock := &v07PR4MockModel{
			dailyHandler: func(r model.Request) (model.Response, error) {
				// Distinguish Daily vs Fast by checking whether the caller is the blocked Daily pass:
				// Fast runs on the exact same day; release Fast immediately while holding Daily on the first call.
				mu.Lock()
				blockThis := !dailyBlockedOnce
				if blockThis {
					dailyBlockedOnce = true
					close(dailyEntered)
				}
				mu.Unlock()
				if blockThis {
					<-releaseDaily
				}
				out := map[string]any{
					"observations": []map[string]any{{
						"facet":      "interaction",
						"type":       "correction",
						"text":       corrText,
						"situation":  "Before sowing the next seed batch",
						"choice":     corrText,
						"domain":     "work",
						"durable":    true,
						"authority":  "direct_self_correction",
						"confidence": "high",
						"impact":     map[string]any{"moment": "every_turn", "action": "inspect each seed tray for mould ahead of the next sowing"},
						"evidence":   []map[string]any{{"n": 4, "quote": "always check every seed tray for mould before sowing the next batch"}},
					}},
				}
				b, _ := json.Marshal(out)
				return model.Response{Text: string(b)}, nil
			},
		}

		cfg := Defaults()
		cfg.Language = "en"
		cfg.AdmitAllBelowTokens = 100000
		cfg.BackfillDays = 0
		c := &Curator{
			Src:   src,
			Model: mock,
			St:    st,
			Cfg:   cfg,
			Loc:   time.UTC,
			Now:   func() time.Time { return now },
			Live:  &Live{},
		}
		st.Lock()
		c.Publish()
		st.Unlock()

		// Launch Daily and wait until it holds runMu + St.Lock().
		dailyDone := make(chan error, 1)
		go func() {
			_, rerr := c.RunDaily(context.Background(), day, false)
			dailyDone <- rerr
		}()
		select {
		case <-dailyEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("RunDaily did not enter model call")
		}

		// Launch Fast-Path concurrently while Daily holds runMu!
		fastStart := time.Now()
		n, ferr := c.RunFast(context.Background())
		if ferr != nil || n != 1 {
			close(releaseDaily)
			t.Fatalf("RunFast while Daily held runMu: n=%d err=%v", n, ferr)
		}
		if elapsed := time.Since(fastStart); elapsed >= time.Second {
			close(releaseDaily)
			t.Fatalf("RunFast blocked for %v while Daily held runMu", elapsed)
		}

		// Immediately visible via LiveDelta overlay (both Band 0 [热] and local recall) BEFORE Daily finishes!
		eff, _, _ := c.EffectiveState(c.Live.Snapshot().State)
		wantID := EntryID(entry.Interaction, entry.Action, corrText, "")
		eOverlay := eff.Entries[wantID]
		if eOverlay == nil || !eOverlay.Live() {
			close(releaseDaily)
			t.Fatalf("Fast correction not immediately visible in overlay: %+v", eff.Entries)
		}
		if entry.FastHotDay(eOverlay) != day {
			close(releaseDaily)
			t.Fatalf("Fast direct self-correction did not receive active fast_hot tag: flags=%v", eOverlay.Flags)
		}
		cands, _ := memsrc.CompileResidentWithOptions(eff, nil, memsrc.ResidentBytes, memsrc.CompileOptions{AsOfDay: day})
		foundBand0 := false
		for _, cand := range cands {
			if cand.ID == wantID && cand.Bucket == memsrc.BucketHot {
				foundBand0 = true
			}
		}
		if !foundBand0 {
			close(releaseDaily)
			t.Fatalf("Fast correction not immediately visible in Band 0 ([热]): cands=%+v", cands)
		}
		res := recallpkg.Search(eff, recallpkg.Query{Text: "seed tray", Today: day, Limit: 5})
		if len(res.Hits) == 0 || res.Hits[0].ID != wantID {
			close(releaseDaily)
			t.Fatalf("Fast correction not immediately visible in local recall: %+v", res.Hits)
		}

		// Release Daily (which also digests line 2 and drains LiveDelta at commit).
		close(releaseDaily)
		if rerr := <-dailyDone; rerr != nil {
			t.Fatalf("RunDaily: %v", rerr)
		}

		// Verify 0 duplicate count and 0 duplicate evidence lines after Daily drains LiveDelta!
		st.Lock()
		eFinal := st.S.Entries[wantID]
		st.Unlock()
		if eFinal == nil || eFinal.Count != 1 {
			t.Fatalf("expected Count==1 (0 double-counting), got %+v", eFinal)
		}
		if len(eFinal.Evidence) != 1 {
			t.Fatalf("expected 1 deduplicated evidence line, got %d: %+v", len(eFinal.Evidence), eFinal.Evidence)
		}
		if raw, err := os.ReadFile(filepath.Join(dir, store.LiveDeltaFile)); err == nil && len(raw) != 0 {
			t.Fatalf("live-delta.jsonl not truncated after Daily: %d bytes", len(raw))
		}
	})

	t.Run("fast_concurrent_with_weekly_immediate_visibility_and_drain", func(t *testing.T) {
		dir := t.TempDir()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}
		day := "2026-12-02"
		now := time.Date(2026, 12, 2, 16, 0, 0, 0, time.UTC)
		corrText := "Always dry the jam jars fully before labelling them"

		src, _ := makeV07PR4Fixture(t, v07PR4ChatSpec{
			ID:   "persona-weekly",
			Name: "Beta Assistant",
			Day:  day,
			Lines: []string{
				"- 11:00 " + norm.Me + ": Wet labels again? Always dry the jam jars fully before labelling them.",
			},
		})
		mock := &v07PR4MockModel{
			dailyHandler: func(_ model.Request) (model.Response, error) {
				out := map[string]any{
					"observations": []map[string]any{{
						"facet":      "interaction",
						"type":       "correction",
						"text":       corrText,
						"situation":  "When labelling jam jars",
						"choice":     corrText,
						"domain":     "work",
						"durable":    true,
						"authority":  "direct_self_correction",
						"confidence": "high",
						"impact":     map[string]any{"moment": "every_turn", "action": "wipe each jam jar dry before sticking on its label"},
						"evidence":   []map[string]any{{"n": 3, "quote": "always dry the jam jars fully before labelling them"}},
					}},
				}
				b, _ := json.Marshal(out)
				return model.Response{Text: string(b)}, nil
			},
		}

		weeklyEntered := make(chan struct{})
		releaseWeekly := make(chan struct{})
		var weeklyOnce sync.Once

		cfg := Defaults()
		cfg.Language = "en"
		cfg.BackfillDays = 0
		c := &Curator{
			Src:   src,
			Model: mock,
			St:    st,
			Cfg:   cfg,
			Loc:   time.UTC,
			Now:   func() time.Time { return now },
			Live:  &Live{},
			WeeklyHook: func(stage string, _ *WeeklyCheckpoint) error {
				if stage == StageS01ItemsAge {
					weeklyOnce.Do(func() { close(weeklyEntered) })
					<-releaseWeekly
				}
				return nil
			},
		}
		st.Lock()
		c.Publish()
		st.Unlock()

		weeklyDone := make(chan error, 1)
		go func() {
			_, werr := c.RunWeekly(context.Background(), "2026-W48", false)
			weeklyDone <- werr
		}()
		select {
		case <-weeklyEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("RunWeekly did not reach S01 hook")
		}

		// RunFast completes immediately while RunWeekly holds runMu!
		n, ferr := c.RunFast(context.Background())
		if ferr != nil || n != 1 {
			close(releaseWeekly)
			t.Fatalf("RunFast during RunWeekly: n=%d err=%v", n, ferr)
		}
		wantID := EntryID(entry.Interaction, entry.Action, corrText, "")
		eff, _, _ := c.EffectiveState(c.Live.Snapshot().State)
		if eff.Entries[wantID] == nil {
			close(releaseWeekly)
			t.Fatalf("Fast correction not immediately visible while Weekly runs")
		}

		close(releaseWeekly)
		if werr := <-weeklyDone; werr != nil {
			t.Fatalf("RunWeekly: %v", werr)
		}

		st.Lock()
		eFinal := st.S.Entries[wantID]
		st.Unlock()
		if eFinal == nil || eFinal.Count != 1 {
			t.Fatalf("expected Count==1 after Weekly drain, got %+v", eFinal)
		}
		if raw, err := os.ReadFile(filepath.Join(dir, store.LiveDeltaFile)); err == nil && len(raw) != 0 {
			t.Fatalf("live-delta.jsonl not truncated after Weekly: %d bytes", len(raw))
		}
	})
}

// Test 3: Crash-replay idempotency:
// Simulate process crash strictly AFTER drain + primary state Save() + Publish(), and BEFORE LiveDelta truncation,
// plus a torn trailing line appended on disk. Restart fresh Store + Curator and replay:
//   - State and all counts (Entries, Count, Evidence, Verdicts, FastCueTelemetry, FastSeen) are 100% identical;
//   - 0 duplicate counts;
//   - 0 resurrection of marked-wrong entries;
//   - live-delta.jsonl is cleanly truncated on replay.
func TestV07CrashBeforeTruncateReplayIdempotency(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	day := "2026-12-02"
	now := time.Date(2026, 12, 2, 17, 0, 0, 0, time.UTC)

	wrongID := EntryID(entry.Interaction, entry.Action, "Wrong rule that must never resurrect", "")
	st.S.Entries[wrongID] = &entry.Entry{
		ID:     wrongID,
		Facet:  entry.Interaction,
		Grain:  entry.Action,
		Text:   "Wrong rule that must never resurrect",
		Status: entry.Stable,
		Count:  2,
		First:  "2026-12-01",
		Last:   "2026-12-01",
	}
	if err := st.Save(); err != nil {
		t.Fatalf("seed save: %v", err)
	}

	fastText := "Always verify checksums after file transfer"
	fastID := EntryID(entry.Interaction, entry.Action, fastText, "")
	fastEntry := &entry.Entry{
		ID:     fastID,
		Facet:  entry.Interaction,
		Grain:  entry.Action,
		Type:   "correction",
		Text:   fastText,
		Status: entry.Candidate,
		Origin: entry.Behavior,
		Count:  1,
		First:  day,
		Last:   day,
		Evidence: []entry.Evidence{{
			Source:    entry.SrcAssistant,
			Ref:       "chats/persona-crash",
			Day:       day,
			N:         3,
			Who:       entry.WhoSelf,
			Authority: entry.AuthDirectSelfCorrection,
			Quote:     "Stop skipping checksum checks",
		}},
	}

	simCrashErr := errors.New("simulated crash after Save+Publish before Truncate")
	c1 := &Curator{
		St:   st,
		Cfg:  Defaults(),
		Loc:  time.UTC,
		Now:  func() time.Time { return now },
		Live: &Live{},
		LiveDeltaBeforeTruncateHook: func(drainSeq uint64) error {
			return simCrashErr
		},
	}

	// Append mixed LiveDelta events: mark_wrong + fast_observe + fast_seen + fast_cue_stat.
	if _, err := c1.MarkWrongLiveDelta([]string{wrongID}, "assistant", "not a user rule"); err != nil {
		t.Fatalf("MarkWrongLiveDelta: %v", err)
	}
	if _, _, err := st.LiveDelta().AppendBatch([]store.LiveDeltaEvent{
		{
			Kind:    store.LiveDeltaFastObserve,
			At:      now.UTC().Format(time.RFC3339),
			Day:     day,
			RunID:   "fast-crash-1",
			Entry:   fastEntry,
			FastHot: true,
		},
		{
			Kind:     store.LiveDeltaFastSeen,
			At:       now.UTC().Format(time.RFC3339),
			Day:      day,
			RunID:    "fast-crash-1",
			FastSeen: map[string]int{"chats/persona-crash@" + day: 3, "@reads@" + day: 1},
		},
		{
			Kind:            store.LiveDeltaFastCueStat,
			At:              now.UTC().Format(time.RFC3339),
			Day:             day,
			RunID:           "fast-crash-1",
			CueDay:          day,
			CueHits:         2,
			ObsKept:         1,
			ExpandedCueHits: 1,
			ExpandedObsKept: 0,
		},
	}); err != nil {
		t.Fatalf("AppendBatch: %v", err)
	}

	// Drain -> Save -> Publish succeeds, then simulated crash aborts BEFORE TruncateThrough!
	if _, err := c1.ReplayLiveDelta(context.Background()); !errors.Is(err, simCrashErr) {
		t.Fatalf("expected simulated crash error, got: %v", err)
	}

	// Confirm live-delta.jsonl is STILL non-empty on disk while state.json ALREADY persisted all changes.
	ldPath := filepath.Join(dir, store.LiveDeltaFile)
	rawBeforeRestart, err := os.ReadFile(ldPath)
	if err != nil || len(rawBeforeRestart) == 0 {
		t.Fatalf("expected un-truncated live-delta.jsonl before restart, len=%d err=%v", len(rawBeforeRestart), err)
	}
	// Also append a torn half-line to simulate simultaneous incomplete write on crash.
	if err := os.WriteFile(ldPath, append(rawBeforeRestart, []byte(`{"event_id":"partial-crash-line`)...), 0o600); err != nil {
		t.Fatalf("append torn tail: %v", err)
	}

	// Snapshot pre-restart state counts.
	st.Lock()
	wantEntries := len(st.S.Entries)
	wantFastCount := st.S.Entries[fastID].Count
	wantFastEvLen := len(st.S.Entries[fastID].Evidence)
	wantWrongVerdicts := len(st.S.Entries[wrongID].Verdicts)
	wantCueHits := st.S.FastCueTelemetry[day].CueHits
	wantObsKept := st.S.FastCueTelemetry[day].ObsKept
	wantFastSeen := st.S.FastSeen["chats/persona-crash@"+day]
	st.Unlock()

	if wantFastCount != 1 || wantCueHits != 2 || wantObsKept != 1 {
		t.Fatalf("unexpected pre-restart primary state: count=%d hits=%d kept=%d", wantFastCount, wantCueHits, wantObsKept)
	}

	// Simulate process restart: open fresh Store (repairs torn tail) + fresh Curator (no crash hook), replay!
	st2, err := store.Open(dir)
	if err != nil {
		t.Fatalf("restart store.Open: %v", err)
	}
	c2 := &Curator{
		St:   st2,
		Cfg:  Defaults(),
		Loc:  time.UTC,
		Now:  func() time.Time { return now.Add(time.Minute) },
		Live: &Live{},
	}
	appliedOnRestart, err := c2.ReplayLiveDelta(context.Background())
	if err != nil {
		t.Fatalf("restart ReplayLiveDelta: %v", err)
	}
	if appliedOnRestart != 0 {
		t.Fatalf("already-applied events must not re-apply on restart: applied=%d, want 0", appliedOnRestart)
	}

	// Verify 100% identical state & counts, 0 duplicate counts, 0 resurrections, and file truncated.
	st2.Lock()
	gotEntries := len(st2.S.Entries)
	gotFast := st2.S.Entries[fastID]
	gotWrong := st2.S.Entries[wrongID]
	gotCue := st2.S.FastCueTelemetry[day]
	gotFastSeen := st2.S.FastSeen["chats/persona-crash@"+day]
	st2.Unlock()

	if gotEntries != wantEntries {
		t.Fatalf("entry count changed on replay: got %d, want %d", gotEntries, wantEntries)
	}
	if gotFast == nil || gotFast.Count != wantFastCount || len(gotFast.Evidence) != wantFastEvLen {
		t.Fatalf("fast entry duplicated on replay: %+v (want count=%d evLen=%d)", gotFast, wantFastCount, wantFastEvLen)
	}
	if gotWrong == nil || gotWrong.Live() || len(gotWrong.Verdicts) != wantWrongVerdicts {
		t.Fatalf("wrong entry resurrected or duplicated verdict on replay: %+v", gotWrong)
	}
	if gotCue == nil || gotCue.CueHits != wantCueHits || gotCue.ObsKept != wantObsKept {
		t.Fatalf("FastCueTelemetry double-counted on replay: %+v (want hits=%d kept=%d)", gotCue, wantCueHits, wantObsKept)
	}
	if gotFastSeen != wantFastSeen {
		t.Fatalf("FastSeen changed on replay: got %d, want %d", gotFastSeen, wantFastSeen)
	}
	if rawAfter, err := os.ReadFile(ldPath); (err == nil && len(rawAfter) != 0) || (err != nil && !os.IsNotExist(err)) {
		t.Fatalf("live-delta.jsonl not truncated after idempotent replay: len=%d err=%v", len(rawAfter), err)
	}
}

// Test 4: Band 0 secondary gate + 7-day rolling fast_cue_hits -> obs_kept < 30% auto-retraction.
func TestV07Band0SecondaryGateAndFastCuePrecisionBreaker(t *testing.T) {
	t.Run("band0_secondary_gate_and_4_slot_protection", func(t *testing.T) {
		day := "2026-12-02"
		mkEntry := func(id, typ, text string, auth entry.SpeakerAuthority, memClass entry.MemoryClass, flags ...string) *entry.Entry {
			e := &entry.Entry{
				ID:             id,
				Facet:          entry.Interaction,
				Grain:          entry.Action,
				Type:           typ,
				Text:           text,
				Status:         entry.Candidate,
				Origin:         entry.Behavior,
				MemoryClassV06: memClass,
				Flags:          slices.Clone(flags),
				Count:          1,
				First:          day,
				Last:           day,
				Evidence: []entry.Evidence{{
					Source:    entry.SrcAssistant,
					Ref:       "chats/persona-gate",
					Day:       day,
					N:         1,
					Who:       entry.WhoSelf,
					Authority: auth,
					Quote:     text,
				}},
			}
			entry.SetFastHot(e, day)
			return e
		}

		// 4 excluded items carrying fast_hot MUST NOT pass Band 0 secondary gate or occupy any of the 4 hot slots.
		exOneOff := mkEntry("i-ex-oneoff", "correction", "Skip linting just this once for this quick draft", entry.AuthDirectSelfCorrection, "", "one_off")
		exEphemeral := mkEntry("i-ex-eph", "correction", "Temporary test flag for today only", entry.AuthDirectSelfCorrection, entry.ClassEphemeral)
		exAdhoc := mkEntry("i-ex-adhoc", "correction", "Run adhoc command right now", entry.AuthDirectSelfCorrection, "", "adhoc_shell")
		exGrant := mkEntry("i-ex-grant", "correction", "Grant temporary permission for this session", entry.AuthDirectSelfCorrection, "", "grant_or_relax")
		exPlain := mkEntry("i-ex-plain", "preference", "Prefer pear jam over plum jam", entry.AuthDirectSelfStatement, "")

		for _, ex := range []*entry.Entry{exOneOff, exEphemeral, exAdhoc, exGrant, exPlain} {
			if entry.PassesBand0SecondaryGate(ex) {
				t.Errorf("entry %s should fail Band 0 secondary gate (reason=%q)", ex.ID, entry.Band0ExclusionReason(ex))
			}
		}

		// 4 valid Band 0 entries (self-correction, type=correction, durable=true) MUST fill all 4 hot slots cleanly.
		ok1 := mkEntry("i-ok-1", "rule", "Always verify checksums before finalizing release bundles", entry.AuthDirectSelfCorrection, "")
		ok2 := mkEntry("i-ok-2", "correction", "Never omit schema checks on configuration updates", entry.AuthDirectSelfStatement, "")
		ok3 := mkEntry("i-ok-3", "rule", "Keep pantry jam shelves structured by fruit and jar size", entry.AuthDirectSelfStatement, "", "durable")
		ok4 := mkEntry("i-ok-4", "correction", "Always confirm exit codes after remote operations", entry.AuthDirectSelfCorrection, "", "durable")

		for _, ok := range []*entry.Entry{ok1, ok2, ok3, ok4} {
			if !entry.PassesBand0SecondaryGate(ok) {
				t.Errorf("entry %s should pass Band 0 secondary gate (reason=%q)", ok.ID, entry.Band0ExclusionReason(ok))
			}
		}

		st := &store.State{
			Version:    store.Version,
			ActiveDays: []string{day},
			Entries: map[string]*entry.Entry{
				exOneOff.ID:    exOneOff,
				exEphemeral.ID: exEphemeral,
				exAdhoc.ID:     exAdhoc,
				exGrant.ID:     exGrant,
				exPlain.ID:     exPlain,
				ok1.ID:         ok1,
				ok2.ID:         ok2,
				ok3.ID:         ok3,
				ok4.ID:         ok4,
			},
		}

		cands, _ := memsrc.CompileResidentWithOptions(st, nil, memsrc.BudgetTierMax, memsrc.CompileOptions{AsOfDay: day})
		var hotIDs []string
		for _, c := range cands {
			if c.Bucket == memsrc.BucketHot {
				hotIDs = append(hotIDs, c.ID)
			}
		}
		if len(hotIDs) != 4 {
			t.Fatalf("expected all 4 Band 0 slots filled exclusively by valid entries, got %d: %v", len(hotIDs), hotIDs)
		}
		for _, want := range []string{ok1.ID, ok2.ID, ok3.ID, ok4.ID} {
			if !slices.Contains(hotIDs, want) {
				t.Errorf("valid Band 0 entry %s was displaced; hotIDs=%v", want, hotIDs)
			}
		}
		for _, bad := range []string{exOneOff.ID, exEphemeral.ID, exAdhoc.ID, exGrant.ID, exPlain.ID} {
			if slices.Contains(hotIDs, bad) {
				t.Errorf("excluded entry %s leaked into Band 0 hot slots: %v", bad, hotIDs)
			}
		}

		// Also verify ledger proposed hot-slot path enforces Band 0 secondary gate (excludes one_off-only backing entry).
		ls := ledger.NewState()
		ls.Rules["lr-bad-hot"] = &ledger.LedgerRule{
			ID:             "lr-bad-hot",
			Kind:           ledger.KindRule,
			Scope:          "global",
			Text:           "Skip linting just this once for this quick draft",
			Status:         ledger.StatusProposed,
			Origin:         ledger.OriginExtracted,
			EvidenceIDs:    []string{exOneOff.ID},
			EvidenceCount:  1,
			DistinctDays:   []string{day},
			FirstSeen:      day,
			LastEvidenceAt: day,
		}
		ls.Rules["lr-good-hot"] = &ledger.LedgerRule{
			ID:             "lr-good-hot",
			Kind:           ledger.KindRule,
			Scope:          "global",
			Text:           "Always confirm exit codes after remote operations",
			Status:         ledger.StatusProposed,
			Origin:         ledger.OriginExtracted,
			EvidenceIDs:    []string{ok4.ID},
			EvidenceCount:  1,
			DistinctDays:   []string{day},
			FirstSeen:      day,
			LastEvidenceAt: day,
		}
		pol := ledger.DefaultPolicy()
		pol.StandingAutoPromoteMode = "active"
		exported := ls.ExportResidentWithPolicy(st, day, pol)
		hasGoodHot, hasBadHot := false, false
		for _, item := range exported {
			if item.ID == "lr-good-hot" && item.HotSlotEligible {
				hasGoodHot = true
			}
			if item.ID == "lr-bad-hot" && item.HotSlotEligible {
				hasBadHot = true
			}
		}
		if !hasGoodHot || hasBadHot {
			t.Fatalf("ledger Band 0 gate mismatch: hasGoodHot=%v hasBadHot=%v items=%+v", hasGoodHot, hasBadHot, exported)
		}
	})

	t.Run("fast_cue_precision_below_30pct_auto_retracts_expanded_cues", func(t *testing.T) {
		dir := t.TempDir()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}
		day := "2026-12-02"
		now := time.Date(2026, 12, 2, 18, 0, 0, 0, time.UTC)

		// Seed 7-day rolling telemetry below 30% (2 kept / 10 hits = 20%).
		st.S.FastCueTelemetry = store.RecordFastCueDayStats(nil, "2026-11-29", 6, 1, 4, 0)
		st.S.FastCueTelemetry = store.RecordFastCueDayStats(st.S.FastCueTelemetry, "2026-12-01", 4, 1, 3, 0)

		src, fxDir := makeV07PR4Fixture(t,
			v07PR4ChatSpec{
				ID:   "persona-expanded",
				Name: "Expanded Cue Chat",
				Day:  day,
				Lines: []string{
					"- 09:00 " + norm.Me + ": Please always stack the jam jars two deep instead.",
				},
			},
			v07PR4ChatSpec{
				ID:   "persona-base",
				Name: "Base Cue Chat",
				Day:  day,
				Lines: []string{
					"- 09:05 " + norm.Me + ": Cracked jars again? Check every jar rim before filling.",
				},
			},
		)

		mock := &v07PR4MockModel{
			dailyHandler: func(r model.Request) (model.Response, error) {
				quote := "Check every jar rim before filling."
				txt := "Check every jar rim directly before filling"
				if strings.Contains(r.User, "two deep") {
					quote = "Please always stack the jam jars two deep instead."
					txt = "Stack the jam jars two deep on the pantry shelf"
				}
				out := map[string]any{
					"observations": []map[string]any{{
						"facet":      "interaction",
						"type":       "correction",
						"text":       txt,
						"situation":  "When filling jars in the pantry",
						"choice":     txt,
						"domain":     "work",
						"durable":    true,
						"authority":  "direct_self_correction",
						"confidence": "high",
						"impact":     map[string]any{"moment": "every_turn", "action": "inspect each jar rim and shelve the filled jars neatly"},
						"evidence":   []map[string]any{{"n": 3, "quote": quote}},
					}},
				}
				b, _ := json.Marshal(out)
				return model.Response{Text: string(b)}, nil
			},
		}

		cfgPrec := Defaults()
		cfgPrec.Language = "en"
		c := &Curator{
			Src:   src,
			Model: mock,
			St:    st,
			Cfg:   cfgPrec,
			Loc:   time.UTC,
			Now:   func() time.Time { return now },
			Live:  &Live{},
		}
		st.Lock()
		c.Publish()
		st.Unlock()

		rep := c.FastCuePrecisionReport(day)
		if !rep.ExpandedDisabled {
			t.Fatalf("expected ExpandedDisabled=true for 2/10 (20%%), got %+v", rep)
		}

		// RunFast should skip persona-expanded (expanded cues auto-disabled) and digest ONLY persona-base!
		n, err := c.RunFast(context.Background())
		if err != nil {
			t.Fatalf("RunFast: %v", err)
		}
		if n != 1 || mock.CallCount("daily") != 1 {
			t.Fatalf("expected exactly 1 base-cue digest (expanded cue retracted), got n=%d calls=%d", n, mock.CallCount("daily"))
		}
		st.Lock()
		todayStat := st.S.FastCueTelemetry[day]
		st.Unlock()
		if todayStat == nil || todayStat.CueHits != 1 || todayStat.ObsKept != 1 || todayStat.ExpandedCueHits != 0 {
			t.Fatalf("unexpected today telemetry: %+v", todayStat)
		}

		// Advance clock 8 days so noisy days roll out of the 7-day window -> expanded cues auto-recover!
		futureDay := "2026-12-10"
		futureNow := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
		c.Now = func() time.Time { return futureNow }
		if err := os.WriteFile(filepath.Join(fxDir, "chats", "persona-expanded", "messages", futureDay+".md"),
			[]byte("# "+futureDay+"\n\n- 09:30 "+norm.Me+": Please always stack the jam jars two deep instead.\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(fxDir, "chats", "persona-base", "messages", futureDay+".md"),
			[]byte("# "+futureDay+"\n\n- 09:35 "+norm.Me+": Good morning.\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		fxFuture, err := kbsrc.LoadFixture(fxDir)
		if err != nil {
			t.Fatal(err)
		}
		c.Src = fxFuture

		if repFuture := c.FastCuePrecisionReport(futureDay); repFuture.ExpandedDisabled {
			t.Fatalf("expected expanded cues to recover after 7-day window rollover: %+v", repFuture)
		}
		n2, err := c.RunFast(context.Background())
		if err != nil {
			t.Fatalf("RunFast after recovery: %v", err)
		}
		if n2 != 1 {
			t.Fatalf("expected recovered expanded cue to trigger RunFast (n=1), got %d", n2)
		}
		st.Lock()
		futureStat := st.S.FastCueTelemetry[futureDay]
		st.Unlock()
		if futureStat == nil || futureStat.ExpandedCueHits != 1 || futureStat.ExpandedObsKept != 1 {
			t.Fatalf("expected expanded cue hit+kept recorded on recovery day: %+v", futureStat)
		}
	})
}
