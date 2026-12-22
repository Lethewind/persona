package export

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

const exportConcurrencyEntries = 60 * 12

type exportConcurrencyModel struct {
	current      atomic.Int32
	max          atomic.Int32
	calls        atomic.Int64
	rewriteCalls atomic.Int64

	pauseBatch int
	firstNine  chan struct{}
	pauseMu    sync.Mutex
	finished   map[int]bool
	closed     bool
}

func newExportConcurrencyModel() *exportConcurrencyModel {
	return &exportConcurrencyModel{pauseBatch: -1, finished: map[int]bool{}}
}

func (m *exportConcurrencyModel) Complete(ctx context.Context, req model.Request) (model.Response, error) {
	cur := m.current.Add(1)
	for {
		old := m.max.Load()
		if cur <= old || m.max.CompareAndSwap(old, cur) {
			break
		}
	}
	defer m.current.Add(-1)
	m.calls.Add(1)
	delay := time.Millisecond
	if req.Step == "export_rewrite" {
		m.rewriteCalls.Add(1)
		var probe struct {
			Items []struct {
				Text string `json:"text"`
			} `json:"items"`
		}
		if json.Unmarshal([]byte(req.User), &probe) == nil && len(probe.Items) > 0 {
			batch := exportEntryNumber(probe.Items[0].Text) / 12
			delay = time.Duration(1+batch%5) * time.Millisecond // complete out of order across workers
		}
	}
	if !sleepExportCall(ctx, delay) {
		return model.Response{}, ctx.Err()
	}
	switch req.Step {
	case "export_rewrite":
		var in struct {
			Items []struct {
				I    int    `json:"i"`
				Text string `json:"text"`
			} `json:"items"`
		}
		if err := json.Unmarshal([]byte(req.User), &in); err != nil || len(in.Items) == 0 {
			return model.Response{}, fmt.Errorf("bad rewrite request")
		}
		n := exportEntryNumber(in.Items[0].Text)
		batch := n / 12
		if batch == m.pauseBatch && m.firstNine != nil {
			select {
			case <-m.firstNine:
			case <-ctx.Done():
				return model.Response{}, ctx.Err()
			}
			if !sleepExportCall(ctx, 20*time.Millisecond) {
				return model.Response{}, ctx.Err()
			}
			return model.Response{}, model.ErrPaused
		}
		items := make([]map[string]any, 0, len(in.Items))
		for _, it := range in.Items {
			nn := exportEntryNumber(it.Text)
			text := exportLine(nn)
			changes := "A concrete moment calls for this wording."
			if nn%17 == 0 {
				changes = "" // explicit withheld answer
			}
			if nn%19 == 0 || nn%23 == 0 {
				text = "[TODO] placeholder" // rejected; the 23rd entries also have an invalid fallback text
			}
			items = append(items, map[string]any{
				"i":       it.I,
				"text":    text,
				"changes": changes,
			})
		}
		b, _ := json.Marshal(map[string]any{"items": items})
		return model.Response{Text: string(b)}, nil
	case "export_emptiness":
		var in struct {
			Items []struct {
				I    int    `json:"i"`
				Line string `json:"line"`
			} `json:"items"`
		}
		if err := json.Unmarshal([]byte(req.User), &in); err == nil && len(in.Items) > 0 && m.firstNine != nil {
			batch := exportEntryNumber(in.Items[0].Line) / 12
			m.markEmptinessDone(batch)
		}
		return model.Response{Text: `{"items":[]}`}, nil
	default:
		return model.Response{Text: `{"items":[]}`}, nil
	}
}

func (m *exportConcurrencyModel) markEmptinessDone(batch int) {
	if batch < 0 || batch >= 9 {
		return
	}
	m.pauseMu.Lock()
	defer m.pauseMu.Unlock()
	m.finished[batch] = true
	if m.closed {
		return
	}
	for i := 0; i < 9; i++ {
		if !m.finished[i] {
			return
		}
	}
	m.closed = true
	close(m.firstNine)
}

func sleepExportCall(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func exportEntryNumber(text string) int {
	fields := strings.Fields(text)
	for i, f := range fields {
		if f == "Synthetic" && i+1 < len(fields) && fields[i+1] == "preference" && i+2 < len(fields) {
			n, _ := strconv.Atoi(strings.Trim(fields[i+2], "."))
			return n
		}
	}
	return 0
}

func exportLine(n int) string {
	return fmt.Sprintf("Synthetic preference %04d stays concise in shared project updates.", n)
}

func exportWants(count int) ([]*entry.Entry, []want) {
	entries := make([]*entry.Entry, count)
	wants := make([]want, count)
	for i := 0; i < count; i++ {
		text := fmt.Sprintf("Synthetic preference %04d for concise project updates.", i)
		if i%23 == 0 {
			text = "[TODO] " + text // both the rewrite and the fallback fail the output check
		}
		e := &entry.Entry{ID: fmt.Sprintf("entry-%04d", i), Facet: entry.Workflow, Grain: entry.Action,
			Text: text, Status: entry.Stable}
		entries[i] = e
		wants[i] = want{e: e, mode: ModePlain, exit: "D"}
	}
	return entries, wants
}

func newExportTestCompiler(mdl model.Model, entries []*entry.Entry, workers int, onBatch func(int, []ExportBatchResult) error) *compiler {
	st := &store.State{Entries: map[string]*entry.Entry{}}
	for _, e := range entries {
		st.Entries[e.ID] = e
	}
	clock := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	return &compiler{
		o:  Options{Model: mdl, Lang: "en", Now: func() time.Time { return clock }, Workers: workers, OnBatchDone: onBatch},
		st: st, rep: &Report{Files: map[string]FileReport{}, Sections: map[string]int{}, SecLines: map[string]int{}},
		fw: fixed("en"),
	}
}

func TestExportTexts_ConcurrentParityAndErrPaused(t *testing.T) {
	type runResult struct {
		out      map[string]string
		rep      Report
		exports  map[string]*entry.ExportText
		batches  map[int][]ExportBatchResult
		held     error
		maxWorld int
	}
	run := func(workers int, mdl *exportConcurrencyModel, onBatch func(int, []ExportBatchResult) error) runResult {
		t.Helper()
		entries, wants := exportWants(exportConcurrencyEntries)
		c := newExportTestCompiler(mdl, entries, workers, onBatch)
		out := c.texts(context.Background(), wants)
		exports := map[string]*entry.ExportText{}
		for _, e := range entries {
			if e.Export != nil {
				cp := *e.Export
				exports[e.ID] = &cp
			}
		}
		return runResult{out: out, rep: *c.rep, exports: exports, held: c.held, maxWorld: int(mdl.max.Load())}
	}

	serialModel := newExportConcurrencyModel()
	serialBatches := map[int][]ExportBatchResult{}
	serial := run(1, serialModel, func(idx int, results []ExportBatchResult) error {
		serialBatches[idx] = results
		return nil
	})
	if serial.held != nil {
		t.Fatalf("one-worker rewrite held: %v", serial.held)
	}
	concurrentModel := newExportConcurrencyModel()
	concurrentBatches := map[int][]ExportBatchResult{}
	concurrent := run(3, concurrentModel, func(idx int, results []ExportBatchResult) error {
		concurrentBatches[idx] = results
		return nil
	})
	if concurrent.held != nil {
		t.Fatalf("three-worker rewrite held: %v", concurrent.held)
	}
	if !reflect.DeepEqual(serial.out, concurrent.out) {
		t.Fatal("output maps differ between one and three workers")
	}
	if serial.rep.Rewritten != concurrent.rep.Rewritten ||
		!reflect.DeepEqual(serial.rep.Dropped, concurrent.rep.Dropped) ||
		!reflect.DeepEqual(serial.rep.Rejected, concurrent.rep.Rejected) {
		t.Fatalf("reports differ: serial rewritten=%d dropped=%v rejected=%v; concurrent rewritten=%d dropped=%v rejected=%v",
			serial.rep.Rewritten, serial.rep.Dropped, serial.rep.Rejected,
			concurrent.rep.Rewritten, concurrent.rep.Dropped, concurrent.rep.Rejected)
	}
	if !reflect.DeepEqual(serial.exports, concurrent.exports) {
		t.Fatal("entry export values differ between one and three workers")
	}
	if !reflect.DeepEqual(serialBatches, concurrentBatches) {
		t.Fatal("batch checkpoint results differ between one and three workers")
	}
	if len(concurrentBatches) != 60 {
		t.Fatalf("checkpoint batches = %d, want 60", len(concurrentBatches))
	}
	if len(serial.rep.Dropped) == 0 || len(serial.rep.Rejected) == 0 {
		t.Fatalf("negative fixtures did not exercise drops/rejections: dropped=%d rejected=%d",
			len(serial.rep.Dropped), len(serial.rep.Rejected))
	}
	if concurrent.maxWorld < 2 {
		t.Fatalf("three-worker run reached only %d concurrent model calls", concurrent.maxWorld)
	}

	clampModel := newExportConcurrencyModel()
	clamped := run(8, clampModel, nil)
	if clamped.held != nil {
		t.Fatalf("clamped run held: %v", clamped.held)
	}
	if got := int(clampModel.max.Load()); got < 2 || got > 4 {
		t.Fatalf("Workers=8 peak = %d, want 2..4 after clamping", got)
	}

	cancelModel := newExportConcurrencyModel()
	cancelEntries, cancelWants := exportWants(exportConcurrencyEntries)
	cancelCompiler := newExportTestCompiler(cancelModel, cancelEntries, 3, nil)
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	cancelCompiler.texts(cancelCtx, cancelWants)
	if !errors.Is(cancelCompiler.held, context.Canceled) {
		t.Fatalf("canceled held = %v, want context.Canceled", cancelCompiler.held)
	}
	if got := cancelModel.calls.Load(); got != 0 {
		t.Fatalf("canceled run made %d model calls, want 0", got)
	}

	// A pause in batch ten must stop the prefix there: batches one through nine are applied and checkpointed, and
	// no later batch mutates an entry even if its model call finished before cancellation.
	pauseModel := newExportConcurrencyModel()
	pauseModel.pauseBatch = 9
	pauseModel.firstNine = make(chan struct{})
	checkpointPath := filepath.Join(t.TempDir(), "stage4c-export.jsonl")
	var applied []int
	pauseResult := run(3, pauseModel, func(idx int, results []ExportBatchResult) error {
		applied = append(applied, idx)
		f, err := os.OpenFile(checkpointPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		b, err := json.Marshal(map[string]any{"kind": "export_batch", "batch": idx, "items": results})
		if err != nil {
			return err
		}
		_, err = f.Write(append(b, '\n'))
		return err
	})
	if !errors.Is(pauseResult.held, model.ErrPaused) {
		t.Fatalf("held error = %v, want model.ErrPaused", pauseResult.held)
	}
	if calls := pauseModel.rewriteCalls.Load(); calls >= 30 {
		t.Fatalf("pause at batch ten still started %d rewrite batches, want immediate cancellation", calls)
	}
	if !reflect.DeepEqual(applied, []int{0, 1, 2, 3, 4, 5, 6, 7, 8}) {
		t.Fatalf("applied batches = %v, want 0..8", applied)
	}
	for i := 0; i < 9*12; i++ {
		// Withheld and empty-fallback drops intentionally carry no Export text.
		if i%17 == 0 || i%23 == 0 {
			continue
		}
		id := fmt.Sprintf("entry-%04d", i)
		if pauseResult.exports[id] == nil {
			t.Fatalf("%s has no applied export after pause", id)
		}
	}
	for i := 9 * 12; i < exportConcurrencyEntries; i++ {
		id := fmt.Sprintf("entry-%04d", i)
		if pauseResult.exports[id] != nil {
			t.Fatalf("%s from an unapplied batch was mutated", id)
		}
	}
	raw, err := os.ReadFile(checkpointPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 9 {
		t.Fatalf("checkpoint lines = %d, want 9", len(lines))
	}
	for i, line := range lines {
		var rec struct {
			Batch int `json:"batch"`
			Items int `json:"items"`
		}
		var full struct {
			Batch int `json:"batch"`
			Items []struct {
				EntryID string `json:"entry_id"`
			} `json:"items"`
		}
		if err := json.Unmarshal([]byte(line), &full); err != nil {
			t.Fatalf("checkpoint line %d: %v", i, err)
		}
		rec.Batch = full.Batch
		rec.Items = len(full.Items)
		if rec.Batch != i || rec.Items != 12 {
			t.Fatalf("checkpoint line %d = batch %d items %d", i, rec.Batch, rec.Items)
		}
	}
}
