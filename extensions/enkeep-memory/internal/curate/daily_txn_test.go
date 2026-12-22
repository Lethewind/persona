package curate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/profile"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

// The daily pass's transaction: what a pass changes reaches the disk only through its commit, whoever writes while
// its lock is released, and a pass stopped before the commit leaves the disk as it found it.

// committedFiles hashes what the store keeps on disk: every file under dir but the checkpoints, the raw answers
// (content-addressed, written ahead by design) and a transaction's staged files.
func committedFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		if d.IsDir() {
			if rel == DailyCheckpointRoot || rel == "raw" {
				return filepath.SkipDir
			}
			return nil
		}
		switch filepath.Base(rel) {
		case "events.txn.jsonl", "items-v3.txn.json":
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		out[rel] = hex.EncodeToString(sum[:8])
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func changedFiles(before, after map[string]string) []string {
	var out []string
	for f, h := range after {
		if before[f] != h {
			out = append(out, f)
		}
	}
	for f := range before {
		if _, ok := after[f]; !ok {
			out = append(out, f+" (removed)")
		}
	}
	sort.Strings(out)
	return out
}

// interactiveModel answers like ckptStepModel and, on the first call of each of hitSteps, runs write first (from the
// calling goroutine, while the pass has the store's lock released).
type interactiveModel struct {
	*ckptStepModel
	hitSteps []string
	write    func(step string)
	mu       sync.Mutex
	hit      map[string]bool
}

func (m *interactiveModel) Complete(ctx context.Context, req model.Request) (model.Response, error) {
	m.mu.Lock()
	first := slices.Contains(m.hitSteps, req.Step) && !m.hit[req.Step]
	if first {
		m.hit[req.Step] = true
	}
	m.mu.Unlock()
	if first {
		m.write(req.Step)
	}
	return m.ckptStepModel.Complete(ctx, req)
}

// TestDailyTxn_InteractiveWritesWhileTheLockIsReleased writes the way the pages and tools do (a save, a publish, a
// rerun request, a dirty-recording save) while the pass waits on the model in Stage 3, 4a and 4c, with and without
// workers: nothing reaches state.json, events.jsonl, items-v3.json or the exits before the commit, the tools are told
// to come back after the pass, and the pass still commits once.
func TestDailyTxn_InteractiveWritesWhileTheLockIsReleased(t *testing.T) {
	for _, workers := range []int{1, 4} {
		t.Run(fmt.Sprintf("workers_%d", workers), func(t *testing.T) {
			dir := t.TempDir()
			var c *Curator
			var mu sync.Mutex
			var errs []string
			busy := 0
			mdl := &interactiveModel{ckptStepModel: newCkptStepModel(ckptClock()), hit: map[string]bool{},
				hitSteps: []string{"consolidate", "signals_correct", "export_rewrite"}}
			mdl.write = func(step string) {
				done := make(chan struct{})
				go func() {
					defer close(done)
					if !c.DailyInFlight() {
						mu.Lock()
						errs = append(errs, step+": no transaction in flight")
						mu.Unlock()
					}
					c.St.Lock()
					c.St.S.Cursors["interactive-"+step] = "x"
					if err := c.St.Save(); err != nil {
						mu.Lock()
						errs = append(errs, step+": save: "+err.Error())
						mu.Unlock()
					}
					_ = c.St.SaveDirtyRecordingsLocked(nil)
					c.Publish()
					c.St.Unlock()
					if _, err := c.QueueRerunWithin("2026-12-01", "2026-12-01", ckptDay, false, time.Second); errors.Is(err, ErrBusy) {
						mu.Lock()
						busy++
						mu.Unlock()
					}
				}()
				select {
				case <-done:
				case <-time.After(20 * time.Second):
					mu.Lock()
					errs = append(errs, step+": the interactive write waited for the pass")
					mu.Unlock()
				}
			}
			c = openCkptCurator(t, dir, mdl, ckptClock(), true)
			c.Workers = workers
			c.Live = &Live{}
			before := committedFiles(t, dir)
			saves := c.St.StateSaveCount()
			var atS4c map[string]string
			var savesAtS4c int64
			c.DailyStageHook = func(stage string) {
				if stage == DailyStageS4c {
					atS4c = committedFiles(t, dir)
					savesAtS4c = c.St.StateSaveCount() - saves
				}
			}
			if _, err := c.RunDaily(context.Background(), ckptDay, false); err != nil {
				t.Fatalf("RunDaily: %v", err)
			}
			if len(errs) > 0 {
				t.Fatalf("interactive writes: %v", errs)
			}
			if busy != 3 {
				t.Fatalf("rerun requests answered busy = %d, want 3 (one per stage)", busy)
			}
			if savesAtS4c != 0 {
				t.Fatalf("state.json written %d time(s) before the commit", savesAtS4c)
			}
			if ch := changedFiles(before, atS4c); len(ch) > 0 {
				t.Fatalf("files written before the commit: %v", ch)
			}
			if c.St.TxnFencedWrites() == 0 {
				t.Fatal("no write was fenced")
			}
			if c.DailyInFlight() {
				t.Fatal("the transaction is still in flight after the commit")
			}
			// What the interactive writers changed in memory rode with the commit.
			st, err := store.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			for _, step := range mdl.hitSteps {
				if st.S.Cursors["interactive-"+step] != "x" {
					t.Errorf("the %s-time change was not committed with the day", step)
				}
			}
		})
	}
}

// TestDailyTxn_StopBeforeCommitLeavesDiskAndResumesInProcess stops the pass in Stage 2, in Stage 4b's project
// reading and in Stage 4c's exit rewrite: the disk is left exactly as it was (no state.json, events, Items, Done,
// exits or signals ledger written), the pass returns within 2 seconds of the stop, the store is poisoned until read
// again, and a pass run again in the same process (a drain's resume) asks nothing twice and ends as an
// uninterrupted day.
func TestDailyTxn_StopBeforeCommitLeavesDiskAndResumesInProcess(t *testing.T) {
	refDir := t.TempDir()
	refModel := newCkptStepModel(ckptClock())
	ref := openCkptCurator(t, refDir, refModel, ckptClock(), true)
	if _, err := ref.RunDaily(context.Background(), ckptDay, false); err != nil {
		t.Fatalf("reference RunDaily: %v", err)
	}
	want := refModel.counts()
	wantPrint := ckptFingerprint(t, refDir)

	cases := []struct {
		name   string
		unitAt int
		steps  []string
		at     int
	}{
		{name: "stage2_unit3", unitAt: 3},
		{name: "stage4c_export1", steps: ckptExportSteps, at: 1},
	}
	for _, workers := range []int{1, 4} {
		for _, tc := range cases {
			t.Run(fmt.Sprintf("%s_workers_%d", tc.name, workers), func(t *testing.T) {
				dir := t.TempDir()
				mdl := newCkptStepModel(ckptClock())
				c := openCkptCurator(t, dir, mdl, ckptClock(), true)
				c.Workers = workers
				before := committedFiles(t, dir)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				var stopped time.Time
				if tc.steps != nil {
					mdl.cancelSteps, mdl.cancelAt = tc.steps, tc.at
					mdl.cancel = func() { stopped = time.Now(); cancel() }
				}
				c.DailyUnitHook = func(done int) {
					if done == tc.unitAt {
						stopped = time.Now()
						cancel()
					}
				}
				_, err := c.RunDaily(ctx, ckptDay, false)
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("stopped RunDaily err = %v, want context.Canceled", err)
				}
				if took := time.Since(stopped); took > 2*time.Second {
					t.Fatalf("the pass took %v to stop", took)
				}
				if ch := changedFiles(before, committedFiles(t, dir)); len(ch) > 0 {
					t.Fatalf("files written by the stopped pass: %v", ch)
				}
				if !c.St.TxnPoisoned() || !c.DailyInFlight() {
					t.Fatal("the store is not poisoned after the stop")
				}
				saves := c.St.StateSaveCount()
				c.St.Lock()
				_ = c.St.Save()
				c.St.Unlock()
				if c.St.StateSaveCount() != saves {
					t.Fatal("a save went through on the poisoned store")
				}

				// The drain is over and the process goes on: the state is read again and the day runs on.
				if err := c.RecoverStoppedDaily(); err != nil {
					t.Fatal(err)
				}
				if c.St.TxnPoisoned() || c.DailyInFlight() {
					t.Fatal("the store is still poisoned after it was read again")
				}
				first := mdl.counts()
				second := newCkptStepModel(ckptClock())
				c.Model = second
				if _, err := c.RunDaily(context.Background(), ckptDay, false); err != nil {
					t.Fatalf("resumed RunDaily: %v", err)
				}
				got2 := second.counts()
				for s, n := range want {
					// With workers, digests prefetched past the stop are not kept: only the steps after Stage 2 count.
					if workers > 1 && s == "daily" {
						continue
					}
					if first[s]+got2[s] != n {
						t.Errorf("step %s: %d + %d call(s), want %d", s, first[s], got2[s], n)
					}
				}
				if gotPrint := ckptFingerprint(t, dir); gotPrint != wantPrint {
					t.Fatalf("resumed day differs from the uninterrupted one:\n--- resumed\n%s\n--- uninterrupted\n%s", gotPrint, wantPrint)
				}
			})
		}
	}
}

// TestDailyTxn_ModelHeldKeepsCheckpointAndDone holds the model (model.ErrPaused) at Stage 4a's correction judge:
// the day is not committed (only the pause marker is saved, the Done index does not move), the checkpoint stays
// with a graceful stop, and once the hold lets go the day resumes in the same process with no signals call asked
// twice and a complete Done index.
func TestDailyTxn_ModelHeldKeepsCheckpointAndDone(t *testing.T) {
	refDir := t.TempDir()
	refModel := newCkptStepModel(ckptClock())
	ref := openCkptCurator(t, refDir, refModel, ckptClock(), true)
	if _, err := ref.RunDaily(context.Background(), ckptDay, false); err != nil {
		t.Fatalf("reference RunDaily: %v", err)
	}
	want := refModel.counts()
	wantPrint := ckptFingerprint(t, refDir)

	dir := t.TempDir()
	inner := newCkptStepModel(ckptClock())
	seen := 0
	var mu sync.Mutex
	held := modelFunc(func(ctx context.Context, r model.Request) (model.Response, error) {
		if r.Step == "signals_correct" {
			mu.Lock()
			seen++
			n := seen
			mu.Unlock()
			if n == 1 {
				// The correction judge is where a hold stops the day's signals (the grouping and the digs
				// note theirs and go on).
				return model.Response{}, fmt.Errorf("hub: %w", model.ErrPaused)
			}
		}
		return inner.Complete(ctx, r)
	})
	c := openCkptCurator(t, dir, held, ckptClock(), true)
	before := committedFiles(t, dir)
	_, err := c.RunDaily(context.Background(), ckptDay, false)
	if !errors.Is(err, ErrModelDown) {
		t.Fatalf("RunDaily err = %v, want the day paused", err)
	}
	after := committedFiles(t, dir)
	for _, f := range changedFiles(before, after) {
		if f != "state.json" {
			t.Errorf("%s written by the held pass", f)
		}
	}
	c.St.Lock()
	pause := c.St.S.ModelPause
	runs := len(dailyRuns(c.St.S))
	c.St.Unlock()
	if pause == nil || runs != 0 {
		t.Fatalf("after the hold: pause %+v, daily runs %d", pause, runs)
	}
	meta, err := readDailyMeta(DailyCheckpointDir(dir, ckptDay))
	if err != nil || !meta.GracefulStop || !meta.HasCompleted(DailyStageS3) || meta.HasCompleted(DailyStageS4a) {
		t.Fatalf("checkpoint after the hold: %+v %v", meta, err)
	}
	first := inner.counts()
	second := newCkptStepModel(ckptClock())
	c.Model = second
	if _, err := c.RunDaily(context.Background(), ckptDay, false); err != nil {
		t.Fatalf("RunDaily after the hold: %v", err)
	}
	got2 := second.counts()
	for s, n := range want {
		if first[s]+got2[s] != n {
			t.Errorf("step %s: %d + %d call(s), want %d", s, first[s], got2[s], n)
		}
	}
	if gotPrint := ckptFingerprint(t, dir); gotPrint != wantPrint {
		t.Fatalf("day after the hold differs from the uninterrupted one:\n--- after\n%s\n--- uninterrupted\n%s", gotPrint, wantPrint)
	}
}

// TestDailyTxn_ForcedRerunMarkersCommitWithTheDay stops a forced day in its stance pass: the caller's markers (the
// forced day taken off, the day's prompt key) were written by the commit itself, so the stance-only resume does not
// run the day again and nothing loops; the post-commit hook runs only when the pass was not stopped first.
func TestDailyTxn_ForcedRerunMarkersCommitWithTheDay(t *testing.T) {
	dir := t.TempDir()
	mdl := newCkptStepModel(ckptClock())
	c := openCkptCurator(t, dir, mdl, ckptClock(), true)
	c.St.Lock()
	c.St.S.ForceReruns = []string{ckptDay}
	if err := c.St.Save(); err != nil {
		c.St.Unlock()
		t.Fatal(err)
	}
	c.St.Unlock()
	committedHook := 0
	hooks := DailyCommitHooks{
		PreCommit: func(day string, run *store.Run) {
			c.St.S.Reruns = append(c.St.S.Reruns, day+"@test")
			c.St.S.ForceReruns = slices.DeleteFunc(c.St.S.ForceReruns, func(d string) bool { return d == day })
		},
		Committed: func(string) { committedHook++ },
	}
	ctx, cancel := context.WithCancel(WithDailyCommitHooks(context.Background(), hooks))
	defer cancel()
	mdl.cancelSteps, mdl.cancelAt, mdl.cancel = []string{"stance"}, 2, cancel
	if _, err := c.RunDaily(ctx, ckptDay, false); err != nil {
		t.Fatalf("RunDaily stopped in its stance pass: %v", err)
	}
	if committedHook != 1 {
		t.Fatalf("post-commit hook ran %d time(s), want 1", committedHook)
	}
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(st.S.ForceReruns, ckptDay) || !slices.Contains(st.S.Reruns, ckptDay+"@test") {
		t.Fatalf("committed markers: force %v reruns %v", st.S.ForceReruns, st.S.Reruns)
	}
	st.Close()
	if pending, committed := PendingDailyCheckpoint(dir, ckptDay); !pending || !committed {
		t.Fatalf("PendingDailyCheckpoint = %t/%t, want a committed day waiting for its stance pass", pending, committed)
	}
	run, err := c.RunDaily(context.Background(), ckptDay, false)
	if err != nil || run.Counts["daily_stance_resume"] != 1 {
		t.Fatalf("resume: %v %v", run, err)
	}
	if pending, _ := PendingDailyCheckpoint(dir, ckptDay); pending {
		t.Fatal("the day is still pending after its stance pass")
	}

	// Stopped right at the commit's end: the post-commit hook does not run.
	dir2 := t.TempDir()
	mdl2 := newCkptStepModel(ckptClock())
	c2 := openCkptCurator(t, dir2, mdl2, ckptClock(), true)
	committedHook = 0
	ctx2, cancel2 := context.WithCancel(WithDailyCommitHooks(context.Background(), DailyCommitHooks{Committed: func(string) { committedHook++ }}))
	defer cancel2()
	c2.DailyStageHook = func(stage string) {
		if stage == DailyStageS5 {
			cancel2()
		}
	}
	if _, err := c2.RunDaily(ctx2, ckptDay, false); err != nil {
		t.Fatalf("RunDaily stopped after its commit: %v", err)
	}
	if committedHook != 0 {
		t.Fatal("the post-commit hook ran for a pass being stopped")
	}
}

// TestDailyTxn_ForgetCleansCheckpoints forgets the day's source after a pass stopped before its commit (the
// checkpoint goes whole) and after one stopped in its stance pass (the source's stance units and the stance replies
// go, and the resumed stance pass asks nothing about it).
func TestDailyTxn_ForgetCleansCheckpoints(t *testing.T) {
	t.Run("before_commit", func(t *testing.T) {
		dir := t.TempDir()
		mdl := newCkptStepModel(ckptClock())
		c := openCkptCurator(t, dir, mdl, ckptClock(), true)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		c.DailyUnitHook = func(done int) {
			if done == 3 {
				cancel()
			}
		}
		if _, err := c.RunDaily(ctx, ckptDay, false); !errors.Is(err, context.Canceled) {
			t.Fatalf("stopped RunDaily: %v", err)
		}
		if err := c.RecoverStoppedDaily(); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(DailyCheckpointDir(dir, ckptDay)); err != nil {
			t.Fatalf("no checkpoint after the stop: %v", err)
		}
		if _, err := c.ForgetSources([]string{"meadow"}); err != nil {
			t.Fatalf("ForgetSources: %v", err)
		}
		if _, err := os.Stat(DailyCheckpointDir(dir, ckptDay)); !os.IsNotExist(err) {
			t.Fatalf("checkpoint of a forgotten source left: %v", err)
		}
	})
	t.Run("after_commit", func(t *testing.T) {
		dir := t.TempDir()
		mdl := newCkptStepModel(ckptClock())
		c := openCkptCurator(t, dir, mdl, ckptClock(), true)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		mdl.cancelSteps, mdl.cancelAt, mdl.cancel = []string{"stance"}, 2, cancel
		if _, err := c.RunDaily(ctx, ckptDay, false); err != nil {
			t.Fatalf("RunDaily stopped in its stance pass: %v", err)
		}
		cpDir := DailyCheckpointDir(dir, ckptDay)
		if _, err := c.ForgetSources([]string{"meadow"}); err != nil {
			t.Fatalf("ForgetSources: %v", err)
		}
		if hit, err := dirContainsAny(cpDir, [][]byte{[]byte("meadow-")}); err != nil || hit {
			t.Fatalf("checkpoint still names the forgotten source: %v %v", hit, err)
		}
		if _, err := os.Stat(filepath.Join(cpDir, dailyStage6File)); !os.IsNotExist(err) {
			t.Fatalf("stance replies of a forgotten source left: %v", err)
		}
		second := newCkptStepModel(ckptClock())
		c.Model = second
		run, err := c.RunDaily(context.Background(), ckptDay, false)
		if err != nil || run.Counts["daily_stance_resume"] != 1 {
			t.Fatalf("resume: %v %v", run, err)
		}
		if n := second.counts()["stance"]; n != 0 {
			t.Fatalf("the resumed stance pass asked %d time(s) about a forgotten source", n)
		}
	})
}

// TestDailyCheckpoint_SignalsSideStagedAndPromoted: every attempt starts the staged copy from the day's baseline,
// signals.json is untouched until the promotion, and the promotion keeps a word the page added meanwhile and runs
// once (a second call, as a resume after a crash would make, finds nothing staged).
func TestDailyCheckpoint_SignalsSideStagedAndPromoted(t *testing.T) {
	dataDir := t.TempDir()
	live := filepath.Join(dataDir, signalsSideFile)
	if err := os.WriteFile(live, []byte(`{"issues":{},"memory_seen":{},"days":{},"words":{"repeat":["again"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cp, err := openDailyCheckpoint(dataDir, ckptDay, false, ckptClock().Now, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	dir, ok := cp.stageSignalsSide(dataDir)
	if !ok {
		t.Fatal("no staged copy")
	}
	staged := filepath.Join(dir, signalsSideFile)
	if err := os.WriteFile(staged, []byte(`{"issues":{"a":{}},"memory_seen":{},"days":{"x":{}},"words":{"repeat":["again"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// A second attempt starts again from the baseline.
	if _, ok := cp.stageSignalsSide(dataDir); !ok {
		t.Fatal("no staged copy on the second attempt")
	}
	if b, _ := os.ReadFile(staged); strings.Contains(string(b), `"a"`) {
		t.Fatalf("the second attempt did not start from the baseline: %s", b)
	}
	if err := os.WriteFile(staged, []byte(`{"issues":{"a":{}},"memory_seen":{},"days":{"x":{}},"words":{"repeat":["again"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(live); strings.Contains(string(b), `"a"`) {
		t.Fatal("signals.json changed before the promotion")
	}
	// The page adds a word while the day runs.
	if err := os.WriteFile(live, []byte(`{"issues":{},"memory_seen":{},"days":{},"words":{"repeat":["again","once more"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cp.promoteSignalsSide(dataDir)
	b, err := os.ReadFile(live)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Issues map[string]json.RawMessage `json:"issues"`
		Words  map[string][]string        `json:"words"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if _, ok := got.Issues["a"]; !ok || !slices.Contains(got.Words["repeat"], "once more") || !slices.Contains(got.Words["repeat"], "again") {
		t.Fatalf("promoted side ledger = %s", b)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("staged copy left after the promotion: %v", err)
	}
	cp.promoteSignalsSide(dataDir)
	if b2, _ := os.ReadFile(live); string(b2) != string(b) {
		t.Fatal("a second promotion changed signals.json")
	}
}

// TestDailyCheckpoint_MiddleLineSkippedNotCut: an unreadable line in the middle of a checkpoint file is skipped and
// kept, the records after it are read, and only an unreadable last line is cut.
func TestDailyCheckpoint_MiddleLineSkippedNotCut(t *testing.T) {
	path := filepath.Join(t.TempDir(), dailyStage3File)
	good := func(i int) string {
		b, _ := json.Marshal(dailyCkptRecord{Kind: "reply", Key: fmt.Sprintf("k#%d", i), Text: "ok", Seq: int64(i)})
		return string(b) + "\n"
	}
	body := good(1) + "{not json}\n" + good(2) + good(3)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	n, rep, err := readDailyJSONLReport(path, func(dailyCkptRecord) {})
	if err != nil || n != 3 || rep.skipped != 1 || rep.cut != 0 {
		t.Fatalf("middle line: n=%d rep=%+v err=%v", n, rep, err)
	}
	if b, _ := os.ReadFile(path); string(b) != body {
		t.Fatal("a file with a bad middle line was rewritten")
	}
	if err := os.WriteFile(path, []byte(body+`{"kind":"rep`), 0o600); err != nil {
		t.Fatal(err)
	}
	n, rep, err = readDailyJSONLReport(path, func(dailyCkptRecord) {})
	if err != nil || n != 3 || rep.cut == 0 || rep.at != int64(len(body)) {
		t.Fatalf("torn tail: n=%d rep=%+v err=%v", n, rep, err)
	}
	if b, _ := os.ReadFile(path); string(b) != body {
		t.Fatal("the torn tail was not cut back to the last complete line")
	}
}

// TestDailyStatusProbe_DeadProcessIsNotRunning: a checkpoint whose pass was killed (Running left set) reads as
// stopped and safe once its process is gone.
func TestDailyStatusProbe_DeadProcessIsNotRunning(t *testing.T) {
	dataDir := t.TempDir()
	cp, err := openDailyCheckpoint(dataDir, ckptDay, false, ckptClock().Now, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	cp.mu.Lock()
	cp.meta.Running, cp.meta.Committing, cp.meta.PID = true, true, 1<<30
	cp.saveMetaLocked()
	cp.mu.Unlock()
	p := ReadDailyProbe(dataDir)
	if len(p.Days) != 1 || !p.Days[0].Stale || p.Days[0].RunningKind != "" || !p.SafeToCutover {
		t.Fatalf("probe of a killed pass = %+v", p)
	}
	cp.mu.Lock()
	cp.meta.PID = os.Getpid()
	cp.saveMetaLocked()
	cp.mu.Unlock()
	if p := ReadDailyProbe(dataDir); p.SafeToCutover || p.Days[0].RunningKind != "daily" {
		t.Fatalf("probe of a live pass inside its commit = %+v", p)
	}
}

// TestDailyTxn_SideFilesOnDiskBeforePublish: the commit writes the exits, the profile summary and the ledger before
// it publishes, so the first publish of the pass (and its hook) already finds the new day's files, and the pages'
// profile is the one on disk.
func TestDailyTxn_SideFilesOnDiskBeforePublish(t *testing.T) {
	dir := t.TempDir()
	c := openCkptCurator(t, dir, newCkptStepModel(ckptClock()), ckptClock(), true)
	c.Live = &Live{}
	side := []string{"profile-summary.json", "ledger-state.json", "exits.json", filepath.Join("assistant", "instructions.md")}
	var atPublish map[string]string
	c.OnPublish = func(*store.State) {
		if atPublish == nil {
			atPublish = committedFiles(t, dir)
		}
	}
	if _, err := c.RunDaily(context.Background(), ckptDay, false); err != nil {
		t.Fatalf("RunDaily: %v", err)
	}
	if atPublish == nil {
		t.Fatal("the commit did not publish")
	}
	final := committedFiles(t, dir)
	found := 0
	for _, f := range side {
		if final[f] == "" {
			continue
		}
		found++
		if atPublish[f] != final[f] {
			t.Errorf("%s at the commit's publish differs from the day's file", f)
		}
	}
	if found < 3 {
		t.Fatalf("the day wrote %d of the side files %v", found, side)
	}
	onDisk, err := profile.Load(dir)
	if err != nil || onDisk == nil {
		t.Fatalf("profile summary: %v", err)
	}
	snap := c.Live.Snapshot()
	got, _ := json.Marshal(snap.Profile)
	want, _ := json.Marshal(onDisk)
	if string(got) != string(want) {
		t.Fatal("the published profile is not the day's profile-summary.json")
	}
}

// TestDailyTxn_WritersRefusedWhileInFlight: while a daily pass's transaction is open, the writers that would change
// the state (and the hub) are told to come back after the pass.
func TestDailyTxn_WritersRefusedWhileInFlight(t *testing.T) {
	dir := t.TempDir()
	c := openCkptCurator(t, dir, newCkptStepModel(ckptClock()), ckptClock(), true)
	c.St.Lock()
	c.St.BeginTxn()
	c.St.Unlock()
	ctx := context.Background()
	checks := map[string]error{
		"Undo":                  c.Undo(ctx, "ap-placeholder"),
		"ResetAutoApplyBreaker": c.ResetAutoApplyBreaker("person_card"),
		"Recover":               c.Recover(ctx),
		"Judge":                 c.Judge("it-placeholder", "right"),
	}
	_, _, checks["UndoRun"] = c.UndoRun(ctx, "run-placeholder")
	_, checks["Own"] = c.Own("e-placeholder", "keep", "")
	_, checks["Decide"] = c.Decide(ctx, "p-placeholder", "accept", "")
	for name, err := range checks {
		if !errors.Is(err, ErrBusy) {
			t.Errorf("%s while a daily pass is in flight: %v, want ErrBusy", name, err)
		}
	}
	if c.TryStartBackfill(ckptDay) {
		t.Error("the backfill was planned on the fenced store")
	}
}

// ckptMemoriesHub is the checkpoint fixture's signals hub with hand-written memories that can change between two
// attempts.
type ckptMemoriesHub struct {
	*synthSignalsHub
	mems []hubapi.MemoryFile
}

func (h *ckptMemoriesHub) Memories(context.Context, bool) ([]hubapi.MemoryFile, error) {
	return slices.Clone(h.mems), nil
}

func newCkptMemoriesHub() *ckptMemoriesHub {
	return &ckptMemoriesHub{synthSignalsHub: ckptSignalsHub(), mems: []hubapi.MemoryFile{{Name: "garden-notes",
		Description: "Water the succulents weekly and check the soil before sowing (placeholder)",
		Created:     time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)}}}
}

// TestDailyTxn_HubMovesOnWhileStoppedNoCallAskedTwice stops a day in Stage 4c, then lets the hub move on before
// the resume: the day's sessions go on past midnight, a late message lands in the day, a memory is written, a new
// conversation and a new line of an existing one appear in the knowledge base. The resumed pass keeps what the first
// read had (the units and their lines, the gather's sessions, cards, memories and ledger), so no call is asked twice
// and the day ends as the uninterrupted one.
func TestDailyTxn_HubMovesOnWhileStoppedNoCallAskedTwice(t *testing.T) {
	refDir := t.TempDir()
	refModel := newCkptStepModel(ckptClock())
	ref := openCkptCurator(t, refDir, refModel, ckptClock(), true)
	ref.Hub = newCkptMemoriesHub()
	if _, err := ref.RunDaily(context.Background(), ckptDay, false); err != nil {
		t.Fatalf("reference RunDaily: %v", err)
	}
	want := refModel.counts()
	wantPrint := ckptFingerprint(t, refDir)

	for _, workers := range []int{1, 4} {
		t.Run(fmt.Sprintf("workers_%d", workers), func(t *testing.T) {
			dir := t.TempDir()
			mdl := newCkptStepModel(ckptClock())
			c := openCkptCurator(t, dir, mdl, ckptClock(), true)
			c.Workers = workers
			hub := newCkptMemoriesHub()
			c.Hub = hub
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			mdl.cancelSteps, mdl.cancelAt, mdl.cancel = ckptExportSteps, 1, cancel
			if _, err := c.RunDaily(ctx, ckptDay, false); !errors.Is(err, context.Canceled) {
				t.Fatalf("stopped RunDaily err = %v, want context.Canceled", err)
			}
			first := mdl.counts()

			// The hub moves on while the pass is stopped.
			next := time.Date(2026, 12, 7, 1, 0, 0, 0, time.UTC)
			hub.sessions[0].Updated = next
			hub.items["meadow-sess-a"] = append(hub.items["meadow-sess-a"], hubapi.Item{Seq: 3, At: next,
				Kind: hubapi.KindUser, Text: "That's wrong again, the proofing timer is off"})
			hub.items["meadow-sess-b"] = append(hub.items["meadow-sess-b"], hubapi.Item{Seq: 3,
				At: time.Date(2026, 12, 6, 15, 0, 0, 0, time.UTC), Kind: hubapi.KindUser,
				Text: "You forgot to check the soil again"})
			hub.mems = append(hub.mems, hubapi.MemoryFile{Name: "late-note",
				Description: "Keep the oak logs away from the brick hearth (placeholder)"})
			kb := c.Src.(*synthMeadowKB)
			key := "meadow-cove-001@" + ckptDay
			d := kb.days[key]
			d.Messages = append(slices.Clone(d.Messages), wire.KBDayMessage{N: len(d.Messages) + 1,
				Text: "23:50 " + norm.Me + ": Decided to restack the seed trays at station 001."})
			kb.days[key] = d
			lateID := "meadow-cove-late"
			meta, _ := json.Marshal(map[string]any{"id": lateID, "source": "synth", "kind": "dm", "name": "Late cove", "mine": true})
			kb.entries = append(kb.entries, wire.KBEntry{Kind: "chats", ID: lateID, Name: "Late cove",
				Updated: time.Date(2026, 12, 6, 22, 0, 0, 0, time.UTC), Source: "synth", Extra: "dm"})
			kb.details["chats/"+lateID] = wire.KBDetail{Kind: "chats", ID: lateID, Meta: meta}
			kb.days[lateID+"@"+ckptDay] = wire.KBDayResult{Day: ckptDay, Messages: []wire.KBDayMessage{{N: 1,
				Text: "22:00 " + norm.Me + ": Decided to move the late seedlings to the cold frame."}}}

			if err := c.RecoverStoppedDaily(); err != nil {
				t.Fatal(err)
			}
			second := newCkptStepModel(ckptClock())
			c.Model = second
			if _, err := c.RunDaily(context.Background(), ckptDay, false); err != nil {
				t.Fatalf("resumed RunDaily: %v", err)
			}
			got2 := second.counts()
			for s, n := range want {
				if first[s]+got2[s] != n {
					t.Errorf("step %s: %d + %d call(s), want %d", s, first[s], got2[s], n)
				}
			}
			if gotPrint := ckptFingerprint(t, dir); gotPrint != wantPrint {
				t.Fatalf("resumed day differs from the uninterrupted one:\n--- resumed\n%s\n--- uninterrupted\n%s", gotPrint, wantPrint)
			}
		})
	}
}

// TestDailyTxn_FailedCommitKeepsTheFenceUntilTheLockIsLetGo: when the commit cannot write state.json, the first
// writer to get the store's lock after the pass finds the transaction still fenced and poisoned (the store to be read
// again), never the pass's uncommitted state with the fence lifted.
func TestDailyTxn_FailedCommitKeepsTheFenceUntilTheLockIsLetGo(t *testing.T) {
	dir := t.TempDir()
	c := openCkptCurator(t, dir, newCkptStepModel(ckptClock()), ckptClock(), true)
	type seen struct{ inFlight, poisoned bool }
	got := make(chan seen, 1)
	statePath := filepath.Join(dir, "state.json")
	hooks := DailyCommitHooks{PreCommit: func(string, *store.Run) {
		// state.json becomes a directory with a file in it: the commit cannot write over it.
		if err := os.Remove(statePath); err != nil {
			t.Errorf("remove state.json: %v", err)
		}
		if err := os.MkdirAll(filepath.Join(statePath, "placeholder"), 0o700); err != nil {
			t.Errorf("block state.json: %v", err)
		}
		go func() {
			c.St.Lock() // waits until the pass lets the lock go
			got <- seen{inFlight: c.DailyInFlight(), poisoned: c.St.TxnPoisoned()}
			c.St.Unlock()
		}()
	}}
	if _, err := c.RunDaily(WithDailyCommitHooks(context.Background(), hooks), ckptDay, false); err == nil {
		t.Fatal("RunDaily reported a commit onto a state.json that cannot be written")
	}
	if s := <-got; !s.inFlight || !s.poisoned {
		t.Fatalf("first writer after the failed commit saw DailyInFlight=%t TxnPoisoned=%t, want both true", s.inFlight, s.poisoned)
	}
	if !c.DailyInFlight() || !c.St.TxnPoisoned() {
		t.Fatal("the failed commit left the store unfenced")
	}
}
