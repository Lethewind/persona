package curate

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
)

type countingFuncModel struct {
	calls atomic.Int64
	fn    func(ctx context.Context, r model.Request) (model.Response, error)
}

func (m *countingFuncModel) Complete(ctx context.Context, r model.Request) (model.Response, error) {
	m.calls.Add(1)
	return m.fn(ctx, r)
}

func TestPrefetchWindowRefusalCallsModelExactlyOnce(t *testing.T) {
	const (
		day     = "2026-12-10"
		workers = 2
		windowK = 2
	)
	kb := buildMultiLineSynthKB(t, day, "orchard-prefetch-refuse", 4, 12)
	var refusedUnitCalls atomic.Int64
	var okUnitCalls atomic.Int64
	stubM := &countingFuncModel{
		fn: func(_ context.Context, r model.Request) (model.Response, error) {
			if r.Step != "daily" {
				return model.Response{Text: `{}`}, nil
			}
			var in struct {
				Chat string `json:"chat"`
			}
			_ = json.Unmarshal([]byte(r.User), &in)
			if in.Chat == "chats/orchard-prefetch-refuse-002" {
				refusedUnitCalls.Add(1)
				return model.Response{}, &model.RefusalError{Message: "stop_reason refusal", Models: []string{"synth-m"}}
			}
			okUnitCalls.Add(1)
			return model.Response{Text: `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`}, nil
		},
	}
	c := newSynthPrefetchCurator(t, kb, stubM, workers)
	var probe prefetchProbe
	t.Cleanup(setTestPrefetchOpts(c, prefetchOpts{windowSize: windowK, probe: &probe}))

	run, err := c.RunDaily(context.Background(), day, false)
	if err != nil {
		t.Fatalf("RunDaily: %v", err)
	}
	if got := refusedUnitCalls.Load(); got != 1 {
		t.Fatalf("refused unit model calls = %d, want exactly 1 (prefetch must not re-send ErrRefused)", got)
	}
	if got := okUnitCalls.Load(); got != 3 {
		t.Fatalf("normal units model calls = %d, want 3", got)
	}
	if run.Counts["daily_refused"] != 1 || run.Counts["daily_refused_skipped"] != 1 {
		t.Fatalf("daily refusal counts = %v, want daily_refused=1 daily_refused_skipped=1", run.Counts)
	}
	if run.Counts["digested"] != 3 {
		t.Fatalf("digested = %d, want 3 (other units must not be blocked)", run.Counts["digested"])
	}
}

func TestFastPathRefusalCallsOnceAndUnreadableStillSplits(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := &Curator{
		St:  st,
		Cfg: Defaults(),
		Now: func() time.Time { return time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC) },
	}
	u := &Unit{
		Ref:  "chats/synth-fast-unit",
		Day:  "2026-12-10",
		Meta: kbsrc.Meta{ID: "synth-fast-unit", Name: "Synthetic Fast Room", Kind: "group", Source: "lark"},
	}
	d := triage.Decision{Chat: u.Ref, Shown: map[int]bool{}}
	for n := 1; n <= 16; n++ {
		d.Shown[n] = true
	}

	// Refusal in fast-path batch: strictly 1 call, no halving.
	runRef := &store.Run{ID: "fast-ref", Counts: map[string]int{}}
	refCalls := 0
	if err := c.batch("daily", u, d, "", 0, runRef, func(triage.Decision, string) error {
		refCalls++
		return &model.RefusalError{Message: "stop_reason refusal", Models: []string{"synth-fast"}}
	}); err != nil {
		t.Fatalf("fast refusal batch: %v", err)
	}
	if refCalls != 1 {
		t.Fatalf("fast refusal calls = %d, want 1", refCalls)
	}
	if runRef.Counts["daily_refused_skipped"] != 1 || runRef.Counts["daily_refused_lines"] != 16 {
		t.Fatalf("fast refusal counts = %v, want skipped=1 lines=16", runRef.Counts)
	}

	// Unreadable output in fast-path batch: splits to recover clean lines.
	runUnr := &store.Run{ID: "fast-unr", Counts: map[string]int{}}
	unrCalls := 0
	var okParts []string
	if err := c.batch("daily", u, d, "", 0, runUnr, func(pd triage.Decision, part string) error {
		unrCalls++
		if pd.Shown[15] {
			return &model.UnreadableOutputError{Message: "cut off at max_tokens", Models: []string{"synth-fast"}}
		}
		okParts = append(okParts, part)
		return nil
	}); err != nil {
		t.Fatalf("fast unreadable batch: %v", err)
	}
	if unrCalls != 5 {
		t.Fatalf("fast unreadable calls = %d, want 5 (1-16, 1-8, 9-16, 9-12, 13-16)", unrCalls)
	}
	if !slices.Equal(okParts, []string{"1-8", "9-12"}) {
		t.Fatalf("fast unreadable recovered parts = %v, want [1-8 9-12]", okParts)
	}
}

func makeSynthActionEntries(st *store.State, facet entry.Facet, n int) []string {
	if st.Entries == nil {
		st.Entries = map[string]*entry.Entry{}
	}
	ids := make([]string, 0, n)
	for i := 1; i <= n; i++ {
		id := fmt.Sprintf("act-synth-%d", i)
		st.Entries[id] = &entry.Entry{
			ID:        id,
			Facet:     facet,
			Grain:     entry.Action,
			Type:      "habit",
			Text:      fmt.Sprintf("Check kiln moisture gauge before firing batch %d", i),
			Situation: fmt.Sprintf("Before firing batch %d", i),
			Choice:    "Check moisture gauge",
			Status:    entry.Candidate,
			First:     "2026-12-10",
			Last:      "2026-12-10",
			Updated:   "2026-12-10T00:00:00Z",
		}
		ids = append(ids, id)
	}
	return ids
}

func TestConsolidateRefusalNoSplitAndUnreadableStillSplits(t *testing.T) {
	for _, streaming := range []bool{false, true} {
		mode := "batch"
		if streaming {
			mode = "streaming"
		}
		t.Run(mode+"_refusal_calls_once_without_splitting", func(t *testing.T) {
			st, err := store.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			ids := makeSynthActionEntries(st.S, entry.Workflow, 4)
			m := &countingFuncModel{
				fn: func(context.Context, model.Request) (model.Response, error) {
					return model.Response{}, &model.RefusalError{Message: "stop_reason refusal", Models: []string{"synth-m"}}
				},
			}
			c := &Curator{
				St:  st,
				Cfg: Defaults(),
				Now: func() time.Time { return time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC) },
			}
			run := &store.Run{ID: "cons-ref-" + mode, Counts: map[string]int{}}
			j := &consJudge{c: c, m: m, day: "2026-12-10", run: run, lockStore: true}
			if streaming {
				err = j.judgeIDsStreaming(context.Background(), entry.Workflow, ids, nil, nil, false)
			} else {
				err = j.judgeIDs(context.Background(), entry.Workflow, ids, false)
			}
			if err != nil {
				t.Fatalf("judge failed: %v", err)
			}
			if got := m.calls.Load(); got != 1 {
				t.Fatalf("calls = %d, want 1 (refusal must not split)", got)
			}
			if run.Counts["consolidate_refused"] != 1 || run.Counts["consolidate_refused_skipped"] != 4 {
				t.Fatalf("counts = %v, want consolidate_refused=1 consolidate_refused_skipped=4", run.Counts)
			}
			for _, id := range ids {
				if !slices.Contains(st.S.Entries[id].Flags, flagStandalone) {
					t.Fatalf("entry %s not marked standalone after refusal skip: flags=%v", id, st.S.Entries[id].Flags)
				}
			}
		})

		t.Run(mode+"_unreadable_still_splits", func(t *testing.T) {
			st, err := store.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			ids := makeSynthActionEntries(st.S, entry.Workflow, 4)
			m := &countingFuncModel{
				fn: func(_ context.Context, r model.Request) (model.Response, error) {
					if strings.Contains(r.User, "batch 4") {
						return model.Response{}, &model.UnreadableOutputError{Message: "cut off", Models: []string{"synth-m"}}
					}
					return model.Response{Text: `{"decisions":[]}`}, nil
				},
			}
			c := &Curator{
				St:  st,
				Cfg: Defaults(),
				Now: func() time.Time { return time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC) },
			}
			run := &store.Run{ID: "cons-unr-" + mode, Counts: map[string]int{}}
			j := &consJudge{c: c, m: m, day: "2026-12-10", run: run, lockStore: true}
			if streaming {
				err = j.judgeIDsStreaming(context.Background(), entry.Workflow, ids, nil, nil, false)
			} else {
				err = j.judgeIDs(context.Background(), entry.Workflow, ids, false)
			}
			if err != nil {
				t.Fatalf("judge failed: %v", err)
			}
			if got := m.calls.Load(); got != 5 {
				t.Fatalf("calls = %d, want 5 ([1..4] -> [1..2] ok + [3..4] -> [3] ok + [4] pending)", got)
			}
			if run.Counts["consolidate_unreadable_pending"] != 1 || run.Counts["consolidate_refused"] != 0 {
				t.Fatalf("counts = %v, want unreadable_pending=1 refused=0", run.Counts)
			}
		})
	}
}

func TestCardsRefusalNoSplitAndUnreadableStillSplits(t *testing.T) {
	for _, unlocked := range []bool{false, true} {
		mode := "locked"
		if unlocked {
			mode = "unlocked"
		}
		t.Run(mode+"_refusal_calls_once_without_splitting", func(t *testing.T) {
			st, err := store.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			ids := makeSynthActionEntries(st.S, entry.People, 4)
			items := make([]*entry.Entry, 0, len(ids))
			for _, id := range ids {
				items = append(items, st.S.Entries[id])
			}
			m := &countingFuncModel{
				fn: func(context.Context, model.Request) (model.Response, error) {
					return model.Response{}, &model.RefusalError{Message: "stop_reason refusal", Models: []string{"synth-m"}}
				},
			}
			c := &Curator{
				St:  st,
				Cfg: Defaults(),
				Now: func() time.Time { return time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC) },
			}
			run := &store.Run{ID: "cards-ref-" + mode, Counts: map[string]int{}}
			if unlocked {
				err = c.cardCallUnlocked(context.Background(), m, "person:alex", []string{"Alex"}, ids, "2026-12-10", run, false)
			} else {
				err = c.cardCall(context.Background(), m, "person:alex", []string{"Alex"}, items, "2026-12-10", run, false)
			}
			if err != nil {
				t.Fatalf("cardCall failed: %v", err)
			}
			if got := m.calls.Load(); got != 1 {
				t.Fatalf("calls = %d, want 1 (refusal must not split)", got)
			}
			if run.Counts["cards_refused"] != 1 || run.Counts["cards_refused_skipped"] != 4 {
				t.Fatalf("counts = %v, want cards_refused=1 cards_refused_skipped=4", run.Counts)
			}
			for _, id := range ids {
				if !slices.Contains(st.S.Entries[id].Flags, flagStandalone) {
					t.Fatalf("entry %s not marked standalone after card refusal skip: flags=%v", id, st.S.Entries[id].Flags)
				}
			}
		})

		t.Run(mode+"_unreadable_still_splits", func(t *testing.T) {
			st, err := store.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			ids := makeSynthActionEntries(st.S, entry.People, 4)
			items := make([]*entry.Entry, 0, len(ids))
			for _, id := range ids {
				items = append(items, st.S.Entries[id])
			}
			m := &countingFuncModel{
				fn: func(_ context.Context, r model.Request) (model.Response, error) {
					if strings.Contains(r.User, "batch 4") {
						return model.Response{}, &model.UnreadableOutputError{Message: "cut off", Models: []string{"synth-m"}}
					}
					return model.Response{Text: `{"lines":[]}`}, nil
				},
			}
			c := &Curator{
				St:  st,
				Cfg: Defaults(),
				Now: func() time.Time { return time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC) },
			}
			run := &store.Run{ID: "cards-unr-" + mode, Counts: map[string]int{}}
			if unlocked {
				err = c.cardCallUnlocked(context.Background(), m, "person:alex", []string{"Alex"}, ids, "2026-12-10", run, false)
			} else {
				err = c.cardCall(context.Background(), m, "person:alex", []string{"Alex"}, items, "2026-12-10", run, false)
			}
			if err != nil {
				t.Fatalf("cardCall failed: %v", err)
			}
			if got := m.calls.Load(); got != 5 {
				t.Fatalf("calls = %d, want 5 ([1..4] -> [1..2] ok + [3..4] -> [3] ok + [4] pending)", got)
			}
			if run.Counts["cards_unreadable_pending"] != 1 || run.Counts["cards_refused"] != 0 {
				t.Fatalf("counts = %v, want unreadable_pending=1 refused=0", run.Counts)
			}
		})
	}
}
