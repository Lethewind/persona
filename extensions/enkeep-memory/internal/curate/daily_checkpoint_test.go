package curate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// The daily checkpoint tests run a whole synthetic day (English placeholder chats, one signals session, a set of
// stable entries for the exits, stance in shadow mode) and stop it at every checkpointed stage.

const ckptDay = "2026-12-06"

// ckptUnits chats make 14 workflow actions: two consolidation batches of at most 12.
const ckptUnits = 14

var ckptSignalSteps = []string{"signals_correct", "signals_issues", "signals_dig"}
var ckptExportSteps = []string{"export_rewrite", "export_emptiness"}

// ckptStepModel answers every step of a daily pass with a valid, deterministic reply and counts the calls it
// answered per step. When cancelSteps is set, the cancelAt-th call among those steps cancels the pass instead.
type ckptStepModel struct {
	daily *synthMeadowModel

	mu          sync.Mutex
	calls       map[string]int
	cancelSteps []string
	cancelAt    int
	seen        int
	cancel      context.CancelFunc
}

func newCkptStepModel(clock *synthClock) *ckptStepModel {
	return &ckptStepModel{daily: &synthMeadowModel{clock: clock}, calls: map[string]int{}}
}

func (m *ckptStepModel) Complete(ctx context.Context, req model.Request) (model.Response, error) {
	if err := ctx.Err(); err != nil {
		return model.Response{}, err
	}
	m.mu.Lock()
	if m.cancel != nil && slices.Contains(m.cancelSteps, req.Step) {
		m.seen++
		if m.seen == m.cancelAt {
			cancel := m.cancel
			m.mu.Unlock()
			cancel()
			return model.Response{}, context.Canceled
		}
	}
	m.mu.Unlock()
	var resp model.Response
	if req.Step == "daily" {
		var err error
		if resp, err = m.daily.Complete(ctx, req); err != nil {
			return resp, err
		}
	} else {
		resp = model.Response{Text: ckptReply(req), Model: "gemini-2.5-flash", InTokens: 20, OutTokens: 10}
	}
	m.mu.Lock()
	m.calls[req.Step]++
	m.mu.Unlock()
	return resp, nil
}

func (m *ckptStepModel) counts() map[string]int {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]int, len(m.calls))
	for k, v := range m.calls {
		out[k] = v
	}
	return out
}

func ckptReply(req model.Request) string {
	switch req.Step {
	case "triage":
		return `{"admit":"include","category":"work_action","importance":"normal","relevance":50,"reason":"synthetic placeholder","evidence":[]}`
	case "consolidate":
		var in struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		}
		_ = json.Unmarshal([]byte(req.User), &in)
		ds := make([]map[string]string, 0, len(in.Items))
		for _, it := range in.Items {
			ds = append(ds, map[string]string{"item": it.ID, "action": "standalone", "reason": "synthetic"})
		}
		b, _ := json.Marshal(map[string]any{"decisions": ds})
		return string(b)
	case "signals_correct":
		var in struct {
			Messages []struct {
				I int `json:"i"`
			} `json:"messages"`
		}
		_ = json.Unmarshal([]byte(req.User), &in)
		vs := make([]map[string]any, 0, len(in.Messages))
		for _, msg := range in.Messages {
			vs = append(vs, map[string]any{"i": msg.I, "correction": true, "target": "", "sensitive": "",
				"issue_key": fmt.Sprintf("meadow-issue-%d", msg.I), "issue_text": fmt.Sprintf("placeholder requirement %d", msg.I)})
		}
		b, _ := json.Marshal(map[string]any{"verdicts": vs})
		return string(b)
	case "signals_issues":
		return `{"groups":[]}`
	case "signals_dig":
		return `{"decisions":[]}`
	case "export_rewrite":
		var in struct {
			Items []struct {
				I    int    `json:"i"`
				Text string `json:"text"`
			} `json:"items"`
		}
		_ = json.Unmarshal([]byte(req.User), &in)
		out := make([]map[string]any, 0, len(in.Items))
		for _, it := range in.Items {
			out = append(out, map[string]any{"i": it.I, "text": it.Text})
		}
		b, _ := json.Marshal(map[string]any{"items": out})
		return string(b)
	case "export_emptiness":
		return `{"verdicts":[]}`
	case "profile_synth":
		return `{"summary":"Synthetic owner keeps a tidy workshop."}`
	case "stance":
		return `{"candidates":[]}`
	default:
		return `{}`
	}
}

func ckptSignalsHub() *synthSignalsHub {
	base := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	h := &synthSignalsHub{items: map[string][]hubapi.Item{}}
	for i, s := range []struct {
		id   string
		asks []string
	}{
		{"meadow-sess-a", []string{"That's wrong, don't water the succulents every day", "I told you to check the soil before sowing"}},
		{"meadow-sess-b", []string{"Stop stacking the oak logs against the brick hearth", "You forgot the dough proofing timer again"}},
	} {
		at := base.Add(time.Duration(i) * 2 * time.Hour)
		h.sessions = append(h.sessions, hubapi.Session{Machine: "meadow-host", ID: s.id, Title: "placeholder " + s.id,
			Started: at, Updated: at.Add(time.Hour)})
		for j, ask := range s.asks {
			h.items[s.id] = append(h.items[s.id], hubapi.Item{Seq: j + 1, At: at.Add(time.Duration(j+1) * time.Minute), Kind: hubapi.KindUser, Text: ask})
		}
	}
	return h
}

// ckptStableEntries are enough stable interaction entries for two exit rewrite batches.
func ckptStableEntries() []*entry.Entry {
	var out []*entry.Entry
	for i := 1; i <= 14; i++ {
		topic := meadowTopic(i)
		out = append(out, &entry.Entry{
			ID:     fmt.Sprintf("i-90000000%02d", i),
			Facet:  entry.Interaction,
			Grain:  entry.Action,
			Text:   fmt.Sprintf("Before servicing the %s, remind the crew to %s (placeholder %02d)", topic.subject, topic.detail, i),
			Status: entry.Stable,
			Origin: entry.Behavior,
			Count:  3,
			Kinds:  []string{"S1", "S3"},
			Last:   "2026-12-01",
		})
	}
	return out
}

// openCkptCurator opens dir as the synthetic day's curator; seed prepares a fresh directory first.
func openCkptCurator(t *testing.T, dir string, mdl model.Model, clock *synthClock, seed bool) *Curator {
	t.Helper()
	c := openTieredMeadowCurator(t, dir, buildSynthMeadowKB(t, ckptDay, ckptUnits), mdl, clock, 1, seed)
	c.Hub = ckptSignalsHub()
	c.Cfg.StanceLayer = StanceLayerShadow
	c.Cfg.ModelPrimary = []string{"gemini-2.5-flash"}
	c.stancesSnap.memSampler = func() int64 { return 100 }
	// The stance gate counts calls per minute of the (frozen) test clock: stay under its limit.
	c.stancesSnap.maxUnitsOverride = 4
	if seed {
		c.St.Lock()
		for _, e := range ckptStableEntries() {
			c.St.S.Entries[e.ID] = e
		}
		err := c.St.Save()
		c.St.Unlock()
		if err != nil {
			t.Fatal(err)
		}
	}
	return c
}

func ckptClock() *synthClock {
	return &synthClock{cur: time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC)}
}

func sumSteps(calls map[string]int, steps []string) int {
	n := 0
	for _, s := range steps {
		n += calls[s]
	}
	return n
}

// ckptFingerprint is what a finished day leaves on disk, for comparing an interrupted-and-resumed day with an
// uninterrupted one.
func ckptFingerprint(t *testing.T, dir string) string {
	t.Helper()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var lines []string
	for id, e := range st.S.Entries {
		exp := ""
		if e.Export != nil {
			exp = e.Export.Text + "|" + e.Export.Basis
		}
		lines = append(lines, fmt.Sprintf("%s|%s|%s|%s|%s|%d|%s|%s", id, e.Facet, e.Text, e.Status, e.Parent, e.Count, strings.Join(e.Flags, ","), exp))
	}
	sort.Strings(lines)
	dc, err := st.DoneCount()
	if err != nil {
		t.Fatal(err)
	}
	lines = append(lines, fmt.Sprintf("digests=%d corrections=%d digs=%d rejections=%d done=%d",
		len(st.S.Digests), len(st.S.Corrections), len(st.S.Digs), len(st.S.Rejections), dc))
	return strings.Join(lines, "\n")
}

// TestDailyCheckpoint_ResumeEveryStage_ZeroDuplicateModelCalls stops a day at the end of Stage 1, after Stage 2's
// third unit, at Stage 3's second consolidation batch, at Stage 4a's second signals call, at Stage 4c's second exit
// call, right after the Stage 5 commit and at Stage 6's second stance unit; a fresh process then resumes the same day.
// Across the stopped and the resumed pass every step is asked exactly as often as in an uninterrupted pass (nothing
// answered is asked again, nothing is skipped), and the day leaves the same state on disk.
func TestDailyCheckpoint_ResumeEveryStage_ZeroDuplicateModelCalls(t *testing.T) {
	refDir := t.TempDir()
	refModel := newCkptStepModel(ckptClock())
	ref := openCkptCurator(t, refDir, refModel, ckptClock(), true)
	if _, err := ref.RunDaily(context.Background(), ckptDay, false); err != nil {
		t.Fatalf("reference RunDaily: %v", err)
	}
	want := refModel.counts()
	if want["daily"] < 3 || want["consolidate"] < 2 || sumSteps(want, ckptSignalSteps) < 2 || sumSteps(want, ckptExportSteps) < 2 || want["stance"] < 2 {
		t.Fatalf("the synthetic day must reach every stage at least twice; calls per step = %v", want)
	}
	if _, err := os.Stat(DailyCheckpointDir(refDir, ckptDay)); !os.IsNotExist(err) {
		t.Fatalf("checkpoint left after the uninterrupted day: %v", err)
	}
	wantPrint := ckptFingerprint(t, refDir)

	cases := []struct {
		name      string
		hookStage string
		unitAt    int
		steps     []string
		at        int
		committed bool
	}{
		{name: "stage1_end", hookStage: DailyStageS1},
		{name: "stage2_unit3", unitAt: 3},
		{name: "stage3_batch2", steps: []string{"consolidate"}, at: 2},
		{name: "stage4a_signals2", steps: ckptSignalSteps, at: 2},
		{name: "stage4c_export2", steps: ckptExportSteps, at: 2},
		{name: "stage5_committed", hookStage: DailyStageS5, committed: true},
		{name: "stage6_stance2", steps: []string{"stance"}, at: 2, committed: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			first := newCkptStepModel(ckptClock())
			c1 := openCkptCurator(t, dir, first, ckptClock(), true)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.steps != nil {
				first.cancelSteps, first.cancelAt, first.cancel = tc.steps, tc.at, cancel
			}
			c1.DailyStageHook = func(stage string) {
				if stage == tc.hookStage {
					cancel()
				}
			}
			c1.DailyUnitHook = func(done int) {
				if done == tc.unitAt {
					cancel()
				}
			}
			savesBefore := c1.St.StateSaveCount()
			_, err := c1.RunDaily(ctx, ckptDay, false)
			if tc.committed {
				if err != nil {
					t.Fatalf("stopped RunDaily after the commit: %v", err)
				}
			} else if !errors.Is(err, context.Canceled) {
				t.Fatalf("stopped RunDaily err = %v, want context.Canceled", err)
			}
			if !tc.committed {
				if got := c1.St.StateSaveCount() - savesBefore; got != 0 {
					t.Fatalf("state.json written %d time(s) before the commit", got)
				}
			}
			meta, err := readDailyMeta(DailyCheckpointDir(dir, ckptDay))
			if err != nil {
				t.Fatalf("checkpoint meta after the stop: %v", err)
			}
			if !meta.GracefulStop || meta.Running || meta.HasCompleted(DailyStageS6) || meta.HasCompleted(DailyStageS5) != tc.committed {
				t.Fatalf("checkpoint meta after the stop = %+v", meta)
			}
			if pending, committed := PendingDailyCheckpoint(dir, ckptDay); !pending || committed != tc.committed {
				t.Fatalf("PendingDailyCheckpoint = %t/%t, want true/%t", pending, committed, tc.committed)
			}

			// A fresh process resumes the day.
			second := newCkptStepModel(ckptClock())
			c2 := openCkptCurator(t, dir, second, ckptClock(), false)
			run, err := c2.RunDaily(context.Background(), ckptDay, false)
			if err != nil {
				t.Fatalf("resumed RunDaily: %v", err)
			}
			if tc.committed && run.Counts["daily_stance_resume"] != 1 {
				t.Fatalf("resumed pass after the commit ran more than the stance pass: %v", run.Counts)
			}
			got1, got2 := first.counts(), second.counts()
			steps := map[string]bool{}
			for _, m := range []map[string]int{want, got1, got2} {
				for s := range m {
					steps[s] = true
				}
			}
			for s := range steps {
				if got1[s]+got2[s] != want[s] {
					t.Errorf("step %s: %d call(s) before the stop + %d after = %d, want %d (uninterrupted)", s, got1[s], got2[s], got1[s]+got2[s], want[s])
				}
			}
			if _, err := os.Stat(DailyCheckpointDir(dir, ckptDay)); !os.IsNotExist(err) {
				t.Fatalf("checkpoint left after the resumed day: %v", err)
			}
			if gotPrint := ckptFingerprint(t, dir); gotPrint != wantPrint {
				t.Fatalf("resumed day differs from the uninterrupted one:\n--- resumed\n%s\n--- uninterrupted\n%s", gotPrint, wantPrint)
			}
		})
	}
}

// TestDailyCheckpoint_NoStateRewriteDuringStage234 checks that from the start of the pass to the end of Stage 4c
// state.json is never written (only the day's checkpoint grows), with and without prefetch workers, and that the
// commit is the pass's state write.
func TestDailyCheckpoint_NoStateRewriteDuringStage234(t *testing.T) {
	for _, workers := range []int{1, 4} {
		t.Run(fmt.Sprintf("workers_%d", workers), func(t *testing.T) {
			dir := t.TempDir()
			mdl := newCkptStepModel(ckptClock())
			c := openCkptCurator(t, dir, mdl, ckptClock(), true)
			c.Workers = workers
			before := c.St.StateSaveCount()
			cpDir := DailyCheckpointDir(dir, ckptDay)
			seen := map[string]int64{}
			var files []string
			c.DailyStageHook = func(stage string) {
				seen[stage] = c.St.StateSaveCount() - before
				if stage == DailyStageS4c {
					ents, _ := os.ReadDir(cpDir)
					for _, e := range ents {
						files = append(files, e.Name())
					}
				}
			}
			units := 0
			c.DailyUnitHook = func(done int) {
				units = done
				if got := c.St.StateSaveCount() - before; got != 0 {
					t.Errorf("state.json written %d time(s) after Stage 2 unit %d", got, done)
				}
			}
			if _, err := c.RunDaily(context.Background(), ckptDay, false); err != nil {
				t.Fatalf("RunDaily: %v", err)
			}
			if units != ckptUnits {
				t.Fatalf("units finished = %d, want %d", units, ckptUnits)
			}
			for _, stage := range []string{DailyStageS1, DailyStageS2, DailyStageS3, DailyStageS4c} {
				n, ok := seen[stage]
				if !ok {
					t.Fatalf("stage %s never completed (seen %v)", stage, seen)
				}
				if n != 0 {
					t.Errorf("state.json written %d time(s) by the end of %s", n, stage)
				}
			}
			if got := seen[DailyStageS5]; got < 1 {
				t.Errorf("state.json writes by the end of the commit = %d, want at least 1", got)
			}
			for _, f := range []string{dailyMetaFile, dailyStage1File, dailyStage2File, dailyStage3File, dailyStage4aGather, dailyStage4aFile, dailyStage4cFile} {
				if !slices.Contains(files, f) {
					t.Errorf("checkpoint at the end of Stage 4c lacks %s (has %v)", f, files)
				}
			}
			if _, err := os.Stat(cpDir); !os.IsNotExist(err) {
				t.Fatalf("checkpoint left after the day: %v", err)
			}
		})
	}
}

// TestDailyCheckpoint_TornTailRecovery cuts the last line of the Stage 2, 3 and 4c files short (as a crash in the
// middle of an append leaves them): reopening keeps every complete record, answers their requests from the
// checkpoint, cuts the torn line off the file, and appends after it cleanly.
func TestDailyCheckpoint_TornTailRecovery(t *testing.T) {
	dir := t.TempDir()
	now := func() time.Time { return time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC) }
	cp, err := openDailyCheckpoint(dir, ckptDay, false, now, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	req := func(step string, i int) model.Request {
		return model.Request{Step: step, System: "placeholder system", User: fmt.Sprintf(`{"batch":%d}`, i), MaxTokens: 100}
	}
	stages := []struct {
		stage, step, file string
	}{
		{DailyStageS2, "rewrite", dailyStage2File},
		{DailyStageS3, "consolidate", dailyStage3File},
		{DailyStageS4c, "export_rewrite", dailyStage4cFile},
	}
	var keys []string
	for _, s := range stages {
		cp.begin(s.stage)
		for i := 1; i <= 3; i++ {
			k := cp.replyKey(req(s.step, i))
			cp.recordReply(k, s.step, model.Response{Text: fmt.Sprintf(`{"reply":"%s-%d"}`, s.step, i), Model: "placeholder-model"})
			keys = append(keys, k)
		}
		if s.stage == DailyStageS2 {
			cp.unitDone("chats/meadow-cove-001", nil)
		}
	}
	cp.stop(true, "context canceled")
	sizes := map[string]int64{}
	for _, s := range stages {
		path := filepath.Join(cp.dir, s.file)
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		sizes[s.file] = fi.Size()
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(`{"seq":99,"kind":"reply","key":"torn-` + s.step + `","text":"half a rep`); err != nil {
			t.Fatal(err)
		}
		_ = f.Close()
	}

	re, err := openDailyCheckpoint(dir, ckptDay, false, now, t.Logf)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if !re.resumed || re.meta.Resumes != 1 {
		t.Fatalf("reopened checkpoint resumed=%t resumes=%d, want a resume", re.resumed, re.meta.Resumes)
	}
	for _, k := range keys {
		if _, ok := re.lookup(k); !ok {
			t.Errorf("complete record %s lost", k)
		}
	}
	for _, s := range stages {
		if _, ok := re.lookup("torn-" + s.step); ok {
			t.Errorf("torn record of %s kept", s.file)
		}
		path := filepath.Join(re.dir, s.file)
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if int64(len(b)) != sizes[s.file] || !bytes.HasSuffix(b, []byte("\n")) {
			t.Errorf("%s: %d bytes after repair, want %d ending in a newline", s.file, len(b), sizes[s.file])
		}
	}
	// The same requests, asked again in a resumed pass, are answered from the checkpoint.
	for _, s := range stages {
		re.begin(s.stage)
		mdl := re.model(modelFunc(func(context.Context, model.Request) (model.Response, error) {
			return model.Response{}, errors.New("the model must not be called for a recorded request")
		}))
		for i := 1; i <= 3; i++ {
			resp, err := mdl.Complete(context.Background(), req(s.step, i))
			if err != nil || resp.Text != fmt.Sprintf(`{"reply":"%s-%d"}`, s.step, i) {
				t.Fatalf("%s request %d: %q %v", s.step, i, resp.Text, err)
			}
		}
	}
	// A new record goes after the last complete one, and the file reads back whole.
	re.begin(DailyStageS3)
	k := re.replyKey(req("consolidate", 4))
	re.recordReply(k, "consolidate", model.Response{Text: `{"reply":"consolidate-4"}`})
	n, repaired, err := readDailyJSONL(filepath.Join(re.dir, dailyStage3File), func(dailyCkptRecord) {})
	if err != nil || repaired || n != 4 { // 3 replies + 1 new reply
		t.Fatalf("stage 3 file after the repair and one more append: %d records, repaired=%t, err=%v", n, repaired, err)
	}

	// A checkpoint written for another prompt version is not resumed: its replies answer other requests.
	m, err := readDailyMeta(re.dir)
	if err != nil {
		t.Fatal(err)
	}
	m.PromptVer = "daily/older"
	if err := store.WriteJSONAtomic(filepath.Join(re.dir, dailyMetaFile), m); err != nil {
		t.Fatal(err)
	}
	fresh, err := openDailyCheckpoint(dir, ckptDay, false, now, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.resumed || len(fresh.replies) != 0 || fresh.meta.PromptVer != schema.DailyPrompt {
		t.Fatalf("checkpoint of another prompt was resumed: resumed=%t replies=%d prompt=%s", fresh.resumed, len(fresh.replies), fresh.meta.PromptVer)
	}
	if _, err := os.Stat(filepath.Join(fresh.dir, dailyStage3File)); !os.IsNotExist(err) {
		t.Fatalf("stage file of the stale checkpoint kept: %v", err)
	}
}

type modelFunc func(context.Context, model.Request) (model.Response, error)

func (f modelFunc) Complete(ctx context.Context, r model.Request) (model.Response, error) {
	return f(ctx, r)
}

// TestDailyStatusProbe_SafeToCutover reads the cutover probe at every stage of a running pass, inside its commit,
// after a graceful stop and after the day completed.
func TestDailyStatusProbe_SafeToCutover(t *testing.T) {
	dir := t.TempDir()
	mdl := newCkptStepModel(ckptClock())
	c := openCkptCurator(t, dir, mdl, ckptClock(), true)

	if p := ReadDailyProbe(dir); !p.SafeToCutover || len(p.Days) != 0 || p.EstimatedDrainMS != 0 {
		t.Fatalf("probe before any pass = %+v", p)
	}
	probes := map[string]DailyProbe{}
	c.DailyStageHook = func(stage string) { probes[stage] = ReadDailyProbe(dir) }
	var inCommit *DailyProbe
	c.St.BeforeStateWriteHook = func() error {
		if inCommit == nil {
			p := ReadDailyProbe(dir)
			inCommit = &p
		}
		return nil
	}
	if _, err := c.RunDaily(context.Background(), ckptDay, false); err != nil {
		t.Fatalf("RunDaily: %v", err)
	}
	c.St.BeforeStateWriteHook = nil
	for _, stage := range []string{DailyStageS1, DailyStageS2, DailyStageS3, DailyStageS4c} {
		p, ok := probes[stage]
		if !ok {
			t.Fatalf("no probe at %s", stage)
		}
		if !p.SafeToCutover || len(p.Days) != 1 {
			t.Fatalf("probe at %s = %+v", stage, p)
		}
		d := p.Days[0]
		if d.Day != ckptDay || d.RunningKind != "daily" || !d.Pending || d.Committing || !d.SafeToCutover ||
			!slices.Contains(d.CompletedStages, stage) || d.EstimatedDrainMS <= 0 || d.EstimatedDrainMS > 2000 || d.CheckpointBytes <= 0 {
			t.Fatalf("probe at %s = %+v", stage, d)
		}
	}
	if d := probes[DailyStageS2].Days[0]; d.Done != ckptUnits || d.Total != ckptUnits {
		t.Fatalf("units in the probe at the end of Stage 2 = %d/%d, want %d", d.Done, d.Total, ckptUnits)
	}
	if inCommit == nil || inCommit.SafeToCutover || len(inCommit.Days) != 1 || !inCommit.Days[0].Committing || inCommit.Days[0].Stage != DailyStageS5 {
		t.Fatalf("probe inside the commit = %+v, want not safe while state.json is written", inCommit)
	}
	if after := probes[DailyStageS5]; !after.SafeToCutover || after.Days[0].Committing || !slices.Contains(after.Days[0].CompletedStages, DailyStageS5) {
		t.Fatalf("probe after the commit = %+v", after)
	}
	if p := ReadDailyProbe(dir); !p.SafeToCutover || len(p.Days) != 0 {
		t.Fatalf("probe after the day = %+v", p)
	}

	// A pass stopped mid-way leaves a pending, idle, safe checkpoint.
	dir2 := t.TempDir()
	c2 := openCkptCurator(t, dir2, newCkptStepModel(ckptClock()), ckptClock(), true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c2.DailyUnitHook = func(done int) {
		if done == 2 {
			cancel()
		}
	}
	if _, err := c2.RunDaily(ctx, ckptDay, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("stopped RunDaily err = %v", err)
	}
	p := ReadDailyProbe(dir2)
	if !p.SafeToCutover || p.EstimatedDrainMS != 0 || len(p.Days) != 1 {
		t.Fatalf("probe after a graceful stop = %+v", p)
	}
	if d := p.Days[0]; d.RunningKind != "" || !d.Pending || !d.GracefulStop || d.Stage != DailyStageS2 || d.Done != 2 {
		t.Fatalf("day in the probe after a graceful stop = %+v", d)
	}
}

// The stance-v2 shadow pass runs after the stance stage and outside the checkpoint: a day stopped before its commit
// makes no stance-v2 call, and its resumed pass makes as many as the uninterrupted day.
func TestDailyCheckpointStanceV2RunsOnceOnTheResumedPass(t *testing.T) {
	open := func(dir string, m *ckptStepModel, seed bool) *Curator {
		c := openCkptCurator(t, dir, m, ckptClock(), seed)
		c.Cfg.StanceV2Mode = StanceV2Shadow
		c.stanceV2Hook.memSampler = func() int64 { return 100 }
		c.stanceV2Hook.maxUnitsOverride = 2
		return c
	}
	t.Setenv(StanceV2Env, "")
	refModel := newCkptStepModel(ckptClock())
	if _, err := open(t.TempDir(), refModel, true).RunDaily(context.Background(), ckptDay, false); err != nil {
		t.Fatalf("reference RunDaily: %v", err)
	}
	want := refModel.counts()["stance_v2"]
	if want == 0 {
		t.Fatalf("the uninterrupted day made no stance-v2 call: %v", refModel.counts())
	}
	dir := t.TempDir()
	first := newCkptStepModel(ckptClock())
	c1 := open(dir, first, true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first.cancelSteps, first.cancelAt, first.cancel = []string{"consolidate"}, 2, cancel
	if _, err := c1.RunDaily(ctx, ckptDay, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("stopped RunDaily err = %v, want context.Canceled", err)
	}
	if n := first.counts()["stance_v2"]; n != 0 {
		t.Fatalf("the stopped pass made %d stance-v2 call(s) before its commit", n)
	}
	second := newCkptStepModel(ckptClock())
	if _, err := open(dir, second, false).RunDaily(context.Background(), ckptDay, false); err != nil {
		t.Fatalf("resumed RunDaily: %v", err)
	}
	if got := second.counts()["stance_v2"]; got != want {
		t.Fatalf("resumed pass made %d stance-v2 call(s), want %d (uninterrupted)", got, want)
	}
}
