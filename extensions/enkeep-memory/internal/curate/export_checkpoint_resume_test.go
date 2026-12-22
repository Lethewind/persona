package curate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/export"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

type resumeExportModel struct {
	mu      sync.Mutex
	batches map[int]int
	stopAt  int
	cancel  context.CancelFunc
}

func (m *resumeExportModel) Complete(ctx context.Context, r model.Request) (model.Response, error) {
	if r.Step == "export_emptiness" {
		var in struct {
			Items []struct {
				Line string `json:"line"`
			} `json:"items"`
		}
		if json.Unmarshal([]byte(r.User), &in) == nil && len(in.Items) > 0 {
			batch := resumeEntryNumber(in.Items[0].Line) / 12
			m.mu.Lock()
			m.batches[batch]++
			m.mu.Unlock()
		}
		return model.Response{Text: `{"items":[]}`}, nil
	}
	var in struct {
		Items []struct {
			I    int    `json:"i"`
			Text string `json:"text"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(r.User), &in); err != nil || len(in.Items) == 0 {
		return model.Response{}, fmt.Errorf("bad export request")
	}
	n := resumeEntryNumber(in.Items[0].Text)
	batch := n / 12
	m.mu.Lock()
	m.batches[batch]++
	m.mu.Unlock()
	if batch == m.stopAt {
		if m.cancel != nil {
			m.cancel()
			return model.Response{}, context.Canceled
		}
		return model.Response{}, model.ErrPaused
	}
	items := make([]map[string]any, 0, len(in.Items))
	for _, it := range in.Items {
		nn := resumeEntryNumber(it.Text)
		items = append(items, map[string]any{"i": it.I,
			"text":    fmt.Sprintf("Synthetic preference %04d remains clear in project work.", nn),
			"changes": "A concrete moment applies this preference."})
	}
	b, _ := json.Marshal(map[string]any{"items": items})
	return model.Response{Text: string(b)}, nil
}

func (m *resumeExportModel) calls(batch int) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.batches[batch]
}

func resumeEntryNumber(text string) int {
	var n int
	_, _ = fmt.Sscanf(text, "Synthetic preference %d", &n)
	return n
}

func newResumeExportStore(t *testing.T, count int) *store.Store {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	st.Lock()
	st.S.Switches = map[string]entry.SwitchSetting{entry.K5ToolsSkill: {Value: "on"}}
	for i := 0; i < count; i++ {
		id := fmt.Sprintf("entry-resume-%04d", i)
		st.S.Entries[id] = &entry.Entry{ID: id, Facet: entry.Tools, Grain: entry.Action, Status: entry.Stable,
			Text: fmt.Sprintf("Synthetic preference %04d for repeatable project work.", i), Last: "2026-12-19"}
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()
	return st
}

func runResumeExportCompile(t *testing.T, ctx context.Context, st *store.Store, m model.Model) (*export.Report, error) {
	t.Helper()
	now := func() time.Time { return time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC) }
	st.Lock()
	defer st.Unlock()
	return export.Compile(ctx, st.S, export.Options{
		Dir: st.Dir, Model: m, Lang: "en", Now: now, Workers: 1,
		MutateEntry: st.MutateEntry, Logf: func(string, ...any) {},
	})
}

func TestDailyCheckpointExportResumeZeroDuplicateCalls(t *testing.T) {
	for _, mode := range []string{"paused", "canceled"} {
		t.Run(mode, func(t *testing.T) {
			const day = "2026-12-19"
			now := func() time.Time { return time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC) }
			st := newResumeExportStore(t, 120)
			cp1, err := openDailyCheckpoint(st.Dir, day, false, now, t.Logf)
			if err != nil {
				t.Fatal(err)
			}
			cp1.begin(DailyStageS4c)
			inner1 := &resumeExportModel{batches: map[int]int{}, stopAt: 9}
			ctx1, cancel1 := context.WithCancel(context.Background())
			defer cancel1()
			if mode == "canceled" {
				inner1.cancel = cancel1
			}
			_, err = runResumeExportCompile(t, ctx1, st, cp1.model(inner1))
			if mode == "paused" && !errors.Is(err, model.ErrPaused) {
				t.Fatalf("first compile error = %v, want ErrPaused", err)
			}
			if mode == "canceled" && !errors.Is(err, context.Canceled) {
				t.Fatalf("first compile error = %v, want context.Canceled", err)
			}
			cp1.stop(true, "test interruption")

			st2, err := store.Open(st.Dir)
			if err != nil {
				t.Fatal(err)
			}
			cp2, err := openDailyCheckpoint(st2.Dir, day, false, now, t.Logf)
			if err != nil {
				t.Fatal(err)
			}
			cp2.begin(DailyStageS4c)
			inner2 := &resumeExportModel{batches: map[int]int{}, stopAt: -1}
			rep, err := runResumeExportCompile(t, context.Background(), st2, cp2.model(inner2))
			if err != nil {
				t.Fatalf("resume compile: %v", err)
			}
			if rep.Rewritten != 120 {
				t.Fatalf("resume rewritten = %d, want 120", rep.Rewritten)
			}
			for batch := 0; batch < 9; batch++ {
				if got := inner2.calls(batch); got != 0 {
					t.Fatalf("checkpoint replayed batch %d with %d duplicate model calls", batch, got)
				}
			}
			if got := inner2.calls(9); got == 0 {
				t.Fatal("unfinished batch was not asked again after resume")
			}
			for id, e := range st2.S.Entries {
				if e.Export == nil || e.Export.Text == "" {
					t.Fatalf("%s has no export after resume", id)
				}
			}
		})
	}
}
