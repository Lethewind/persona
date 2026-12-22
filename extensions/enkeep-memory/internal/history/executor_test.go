package history

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// Synthetic executor tests. No real names, hosts or data.
// The KBReader double is the package's shared fakeKB (fake_kb_test.go).

type fakeCaller struct {
	calls        atomic.Int32
	inFlight     atomic.Int32
	maxInFlight  atomic.Int32
	mu           sync.Mutex
	answer       string
	err          error
	block        chan struct{}
	failIfCalled bool
	reqs         []ContractRequest
}

func (c *fakeCaller) CallContract(ctx context.Context, req ContractRequest) (string, error) {
	if c.failIfCalled {
		c.calls.Add(1)
		return "", errors.New("model must not be called during archive replay")
	}
	c.calls.Add(1)
	cur := c.inFlight.Add(1)
	for {
		max := c.maxInFlight.Load()
		if cur <= max || c.maxInFlight.CompareAndSwap(max, cur) {
			break
		}
	}
	defer c.inFlight.Add(-1)
	c.mu.Lock()
	c.reqs = append(c.reqs, req)
	c.mu.Unlock()
	if c.block != nil {
		select {
		case <-c.block:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	if c.err != nil {
		return "", c.err
	}
	return c.answer, nil
}

type memorySink struct {
	mu      sync.Mutex
	commits []*UnitProjection
	modes   []RunMode

	stageBytesPerCommit int64
	pendingBytes        int64
	flushCalls          int
	flushErr            error
}

func (s *memorySink) CommitHistoryUnit(_ context.Context, p *UnitProjection, mode RunMode) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.commits = append(s.commits, p)
	s.modes = append(s.modes, mode)
	s.pendingBytes += s.stageBytesPerCommit
	return nil
}

func (s *memorySink) PendingHistoryBytes() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pendingBytes
}

func (s *memorySink) NeedsHistoryPublish() bool { return false }

func (s *memorySink) FlushHistory() (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.flushCalls++
	if s.flushErr != nil {
		return false, s.flushErr
	}
	s.pendingBytes = 0
	return true, nil
}

func (s *memorySink) snapshot() []*UnitProjection {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*UnitProjection, len(s.commits))
	copy(out, s.commits)
	return out
}

const synthEduAnswer = `{
  "summary": [],
  "observations": [
    {
      "facet": "persona",
      "type": "edu.highest",
      "text": "My highest education is a degree in Synthetic Studies from a synthetic university, graduated in 1904.",
      "domain": "life",
      "kind": "state",
      "vt": {"f": "1904", "p": "year", "b": "event"},
      "ctx": "real",
      "chg": false,
      "unc": false,
      "impact": {"moment": "kb_lookup", "action": "answer education history with coordinates", "object": "education"},
      "evidence": [{"n": 1, "quote": "I have a degree in Synthetic Studies and graduated in 1904.", "speaker": "Me"}]
    }
  ]
}`

func setupExecutorStore(t *testing.T, n int) (*Store, *fakeKB, *TypedQueue, []QueueItem) {
	t.Helper()
	hs, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open history store: %v", err)
	}
	kb := newFakeKB()
	q := hs.TypedQueue()
	items := make([]QueueItem, 0, n)
	for i := 0; i < n; i++ {
		day := fmt.Sprintf("%04d-%02d-01", 2010+i, (i%12)+1)
		chat := fmt.Sprintf("synth-chat-%d", i+1)
		fp := fmt.Sprintf("fp-%d", i+1)
		kb.addDay(chat, day, []string{"09:00 Me: synthetic milestone line about work and study."}, "")
		it := QueueItem{Chat: chat, Day: day, Fingerprint: fp, Era: EraHistory, Batch: "unit-test"}
		if _, err := q.EnqueueIfNew(it); err != nil {
			t.Fatalf("enqueue %s: %v", chat, err)
		}
		items = append(items, it)
	}
	return hs, kb, q, items
}

func fixedClock() func() time.Time {
	fixed := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	return func() time.Time { return fixed }
}

// TestRunExecutePilotEndToEnd drives the full pilot pipeline with a fake model:
// queue consumption, contract call, monthly archive, era stamping, shared
// settlement (stable empty fill with history mark), done marker, sink commit
// and queue Ack.
func TestRunExecutePilotEndToEnd(t *testing.T) {
	hs, kb, q, items := setupExecutorStore(t, 2)
	kb.addDay(items[0].Chat, items[0].Day, []string{"09:00 Me: I have a degree in Synthetic Studies and graduated in 1904."}, "")
	kb.addDay(items[1].Chat, items[1].Day, []string{"10:00 Me: I joined a synthetic craft guild after graduation in 1905."}, "")

	caller := &fakeCaller{answer: synthEduAnswer}
	sink := &memorySink{}
	cfg := DefaultExecConfig()
	cfg.Mode = ModePilot
	cfg.Now = fixedClock()
	cfg.Model = caller
	cfg.Sink = sink
	cfg.MaxUnitsPerRun = 10
	cfg.MemorySample = func() int64 { return 100 }

	rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
	if err != nil {
		t.Fatalf("RunExecute: %v", err)
	}
	if rep.ModelCalls != 2 {
		t.Errorf("model calls = %d, want 2", rep.ModelCalls)
	}
	if rep.Processed != 2 || rep.Acked != 2 {
		t.Errorf("processed=%d acked=%d, want 2/2 (report=%+v)", rep.Processed, rep.Acked, rep)
	}
	if rep.Yielded {
		t.Errorf("unexpected yield: %s", rep.YieldReason)
	}
	if caller.calls.Load() != 2 {
		t.Errorf("caller invocations = %d", caller.calls.Load())
	}
	// The production adapter must pass the exact daily extraction prompt and schema.
	caller.mu.Lock()
	if len(caller.reqs) != 2 || caller.reqs[0].System == "" || string(caller.reqs[0].Schema) == "" {
		t.Fatalf("contract requests missing prompt/schema: %+v", caller.reqs)
	}
	if caller.reqs[0].Step != "daily" {
		t.Errorf("contract step = %q, want daily", caller.reqs[0].Step)
	}
	caller.mu.Unlock()

	commits := sink.snapshot()
	if len(commits) != 2 {
		t.Fatalf("sink commits = %d, want 2", len(commits))
	}
	for i, p := range commits {
		if len(p.Entries) != 1 {
			t.Fatalf("commit %d entries = %d", i, len(p.Entries))
		}
		e := p.Entries[0]
		if len(e.Evidence) != 1 || e.Evidence[0].Era != entry.EraHistory {
			t.Fatalf("entry %s evidence not era-stamped: %+v", e.ID, e.Evidence)
		}
		if e.Kind != entry.KindState || e.Vt == nil || e.Vt.F != "1904" {
			t.Fatalf("envelope not projected: kind=%q vt=%+v", e.Kind, e.Vt)
		}
		if len(p.SlotResults) != 1 || p.SlotResults[0].Slot != "self|edu.highest" {
			t.Fatalf("slot results = %+v", p.SlotResults)
		}
		d := p.SlotResults[0].Decision
		if len(d.Current) != 1 {
			t.Fatalf("stable empty slot current = %+v", d.Current)
		}
		cv := d.Current[0]
		if cv.Era != entry.EraHistory || !cv.Confirmed {
			t.Errorf("history stable fill not marked/confirmed: %+v", cv)
		}
	}

	arch, err := hs.RawArchive()
	if err != nil {
		t.Fatal(err)
	}
	months, err := arch.Months()
	if err != nil {
		t.Fatal(err)
	}
	if len(months) != 2 {
		t.Errorf("archive months = %v, want two months", months)
	}
	if n, _ := hs.ExtractDone().Count(); n != 2 {
		t.Errorf("extract-done keys = %d, want 2", n)
	}
	if pc, _ := q.PendingCount(); pc != 0 {
		t.Errorf("queue pending after pilot = %d, want 0", pc)
	}
}

// TestRunExecuteReusesArchiveZeroModel verifies the zero-model replay loop:
// after a pilot run, re-queuing the same units and running again replays the
// archived answers (no model calls), reproduces the same deterministic entry
// ids and commits again.
func TestRunExecuteReusesArchiveZeroModel(t *testing.T) {
	hs, kb, q, items := setupExecutorStore(t, 2)
	caller := &fakeCaller{answer: synthEduAnswer}
	sink1 := &memorySink{}
	cfg := DefaultExecConfig()
	cfg.Mode = ModePilot
	cfg.Now = fixedClock()
	cfg.Model = caller
	cfg.Sink = sink1
	cfg.MaxUnitsPerRun = 10
	cfg.MemorySample = func() int64 { return 100 }
	if _, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg}); err != nil {
		t.Fatalf("first run: %v", err)
	}
	firstIDs := map[string]bool{}
	for _, p := range sink1.snapshot() {
		firstIDs[p.Entries[0].ID] = true
	}

	// Re-enqueue the same identities (as a later discovery/apply cycle would).
	for _, it := range items {
		if _, err := q.EnqueueIfNew(it); err != nil {
			t.Fatalf("re-enqueue: %v", err)
		}
	}
	replayCaller := &fakeCaller{failIfCalled: true}
	sink2 := &memorySink{}
	cfg2 := cfg
	cfg2.Model = replayCaller
	cfg2.Sink = sink2
	rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg2})
	if err != nil {
		t.Fatalf("replay run: %v", err)
	}
	if rep.ModelCalls != 0 || rep.Replayed != 2 {
		t.Fatalf("replay report model=%d replayed=%d, want 0/2", rep.ModelCalls, rep.Replayed)
	}
	if replayCaller.calls.Load() != 0 {
		t.Fatalf("replay invoked the model %d times", replayCaller.calls.Load())
	}
	commits := sink2.snapshot()
	if len(commits) != 2 {
		t.Fatalf("replay commits = %d", len(commits))
	}
	for _, p := range commits {
		if !firstIDs[p.Entries[0].ID] {
			t.Errorf("replay produced new entry id %s (determinism broken)", p.Entries[0].ID)
		}
	}
	if pc, _ := q.PendingCount(); pc != 0 {
		t.Errorf("queue pending after replay = %d", pc)
	}
}

// TestRunExecuteMemoryYieldBeforeRun verifies the >240 MiB pre-run yield.
func TestRunExecuteMemoryYieldBeforeRun(t *testing.T) {
	hs, kb, q, _ := setupExecutorStore(t, 2)
	caller := &fakeCaller{answer: `{"observations":[]}`}
	sink := &memorySink{}
	cfg := DefaultExecConfig()
	cfg.Mode = ModePilot
	cfg.Model = caller
	cfg.Sink = sink
	cfg.MemorySample = func() int64 { return 250 }
	rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Yielded || rep.YieldReason != "memory_pressure" {
		t.Fatalf("expected memory yield, got yielded=%v reason=%q", rep.Yielded, rep.YieldReason)
	}
	if rep.ModelCalls != 0 || caller.calls.Load() != 0 {
		t.Fatal("yielded run must not call the model")
	}
	if pc, _ := q.PendingCount(); pc != 2 {
		t.Fatalf("yielded run must leave items pending, got %d", pc)
	}
}

// TestRunExecuteDailyYieldSignalPerUnit verifies the seamless daily-lane
// yield: the pre-run check passes, the first unit completes, the per-unit
// signal stops the round and the remaining items stay pending.
func TestRunExecuteDailyYieldSignalPerUnit(t *testing.T) {
	hs, kb, q, _ := setupExecutorStore(t, 3)
	var yc atomic.Int32
	cfg := DefaultExecConfig()
	cfg.Mode = ModePilot
	cfg.MaxConcurrency = 1
	cfg.MaxUnitsPerRun = 10
	cfg.Model = &fakeCaller{answer: `{"observations":[]}`}
	cfg.Sink = &memorySink{}
	cfg.MemorySample = func() int64 { return 100 }
	cfg.YieldCheck = func(context.Context) (bool, string) {
		if yc.Add(1) >= 3 {
			return true, "daily_run_active"
		}
		return false, ""
	}
	rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Yielded {
		t.Fatal("expected the daily yield signal to stop the round")
	}
	if rep.Acked != 1 {
		t.Errorf("acked = %d, want exactly 1 before the yield", rep.Acked)
	}
	if pc, _ := q.PendingCount(); pc != 2 {
		t.Errorf("pending = %d, want 2 (yielded/unstarted items remain)", pc)
	}
}

// TestRunExecuteWindowDefer verifies the low-peak window gate.
func TestRunExecuteWindowDefer(t *testing.T) {
	hs, kb, q, _ := setupExecutorStore(t, 2)
	caller := &fakeCaller{answer: `{"observations":[]}`}
	cfg := DefaultExecConfig()
	cfg.Model = caller
	cfg.MemorySample = func() int64 { return 100 }
	cfg.InWindow = func(time.Time) bool { return false }
	rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.DeferredWindow || rep.Planned != 0 {
		t.Fatalf("expected window defer, report=%+v", rep)
	}
	if caller.calls.Load() != 0 {
		t.Fatal("deferred run must not call the model")
	}
	if pc, _ := q.PendingCount(); pc != 2 {
		t.Fatalf("deferred run must leave queue intact, pending=%d", pc)
	}
}

// TestRunExecuteConcurrencyCap drives six units through a blocking fake model
// and asserts the lane never has more than MaxConcurrency (2) in flight.
func TestRunExecuteConcurrencyCap(t *testing.T) {
	hs, kb, q, _ := setupExecutorStore(t, 6)
	block := make(chan struct{})
	caller := &fakeCaller{answer: `{"observations":[]}`, block: block}
	cfg := DefaultExecConfig()
	cfg.Mode = ModeShadow
	cfg.MaxConcurrency = 2
	cfg.MaxRPM = 8
	cfg.Model = caller
	cfg.MemorySample = func() int64 { return 100 }

	done := make(chan *ExecReport, 1)
	errCh := make(chan error, 1)
	go func() {
		rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
		if err != nil {
			errCh <- err
			return
		}
		done <- rep
	}()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if caller.maxInFlight.Load() >= 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := caller.maxInFlight.Load(); got != 2 {
		close(block)
		t.Fatalf("peak in-flight model calls = %d, want exactly 2", got)
	}
	close(block)
	select {
	case rep := <-done:
		if rep.ModelCalls != 6 {
			t.Fatalf("model calls = %d, want 6", rep.ModelCalls)
		}
		if rep.Shadow != 6 {
			t.Fatalf("shadow outcomes = %d, want 6", rep.Shadow)
		}
	case err := <-errCh:
		t.Fatalf("RunExecute: %v", err)
	case <-time.After(30 * time.Second):
		t.Fatal("executor run hung")
	}
}

// TestRunExecuteSkipsNonHistoryQueueItems verifies the executor only consumes
// queue items stamped era=history.
func TestRunExecuteSkipsNonHistoryQueueItems(t *testing.T) {
	hs, kb, q, _ := setupExecutorStore(t, 1)
	if _, err := q.EnqueueIfNew(QueueItem{Chat: "synth-current", Day: "2026-11-01", Fingerprint: "fp-cur", Era: EraCurrent}); err != nil {
		t.Fatal(err)
	}
	caller := &fakeCaller{answer: `{"observations":[]}`}
	cfg := DefaultExecConfig()
	cfg.Model = caller
	cfg.MemorySample = func() int64 { return 100 }
	rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	if rep.BaselineHistoryItems != 1 || rep.Planned != 1 {
		t.Fatalf("history baseline/planned = %d/%d, want 1/1", rep.BaselineHistoryItems, rep.Planned)
	}
	// The current-era item must remain pending alongside the processed history one.
	pending, _ := q.Pending()
	chats := map[string]bool{}
	for _, it := range pending {
		chats[it.Chat] = true
	}
	if !chats["synth-current"] {
		t.Fatalf("current-era item must not be consumed: %+v", pending)
	}

	// With a horizon configured, the next round clears the stale current-era backlog and
	// emits a count-only log line without the synthetic chat id.
	cfg2 := cfg
	cfg2.Horizon = "2026-01-01"
	var logs strings.Builder
	cfg2.Logf = func(format string, args ...any) {
		fmt.Fprintf(&logs, format+"\n", args...)
	}
	rep2, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg2})
	if err != nil {
		t.Fatal(err)
	}
	if rep2.CurrentEraSkipped != 1 {
		t.Fatalf("current-era skipped = %d, want 1", rep2.CurrentEraSkipped)
	}
	if !strings.Contains(logs.String(), "skipped 1 pending current-era item(s)") {
		t.Fatalf("missing count-only cleanup log: %q", logs.String())
	}
	if strings.Contains(logs.String(), "synth-current") {
		t.Fatalf("cleanup log leaked the chat id: %q", logs.String())
	}
	pending, _ = q.Pending()
	for _, it := range pending {
		if it.Era == EraCurrent {
			t.Fatalf("current-era item survived cleanup: %+v", it)
		}
	}
}

func TestHistoryCheckpointDueTriggers(t *testing.T) {
	base := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	if !historyCheckpointDue(base, base, 1, true) {
		t.Fatal("force must trigger")
	}
	if historyCheckpointDue(base.Add(time.Minute), base, 1, false) {
		t.Fatal("one minute must not trigger below the byte cap")
	}
	if !historyCheckpointDue(base.Add(HistoryCheckpointInterval), base, 1, false) {
		t.Fatal("five minutes must trigger")
	}
	if !historyCheckpointDue(base.Add(time.Minute), base, HistoryMaxPendingCommitBytes, false) {
		t.Fatal("pending-byte cap must trigger")
	}
}

func TestRunExecuteCheckpointSaveCountIndependentOfUnits(t *testing.T) {
	for _, n := range []int{1, 3, 10} {
		t.Run(fmt.Sprintf("units_%d", n), func(t *testing.T) {
			hs, kb, q, _ := setupExecutorStore(t, n)
			sink := &memorySink{stageBytesPerCommit: 1024}
			cfg := DefaultExecConfig()
			cfg.Mode = ModePilot
			cfg.Now = fixedClock()
			cfg.Model = &fakeCaller{answer: synthEduAnswer}
			cfg.Sink = sink
			cfg.MaxUnitsPerRun = n
			cfg.MaxConcurrency = 1
			cfg.MaxRPM = 1000 // keep the fixed test clock below the limiter window
			cfg.MemorySample = func() int64 { return 100 }
			rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
			if err != nil {
				t.Fatalf("RunExecute: %v", err)
			}
			if rep.ModelCalls != n || rep.Acked != n {
				t.Fatalf("model/acked = %d/%d, want %d/%d", rep.ModelCalls, rep.Acked, n, n)
			}
			if rep.CheckpointSaves != 1 {
				t.Fatalf("checkpoint saves = %d, want 1 for %d units", rep.CheckpointSaves, n)
			}
			sink.mu.Lock()
			calls := sink.flushCalls
			sink.mu.Unlock()
			if calls != 1 {
				t.Fatalf("flush calls = %d, want 1", calls)
			}
			if pending, _ := q.PendingCount(); pending != 0 {
				t.Fatalf("pending = %d, want 0", pending)
			}
		})
	}
}

func TestRunExecuteCheckpointSaveFailureDoesNotAckAndRetryReplaysWithoutModel(t *testing.T) {
	hs, kb, q, _ := setupExecutorStore(t, 2)
	sink := &memorySink{stageBytesPerCommit: 1024, flushErr: errors.New("synthetic disk full")}
	cfg := DefaultExecConfig()
	cfg.Mode = ModePilot
	cfg.Now = fixedClock()
	cfg.Model = &fakeCaller{answer: synthEduAnswer}
	cfg.Sink = sink
	cfg.MaxUnitsPerRun = 10
	cfg.MaxConcurrency = 1
	cfg.MemorySample = func() int64 { return 100 }

	rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
	if err != nil {
		t.Fatalf("first RunExecute: %v", err)
	}
	if rep.CheckpointFlushFailures == 0 || rep.Acked != 0 {
		t.Fatalf("failures/acked = %d/%d, want >0/0", rep.CheckpointFlushFailures, rep.Acked)
	}
	if pending, _ := q.PendingCount(); pending != 2 {
		t.Fatalf("pending after failed save = %d, want 2", pending)
	}
	sink.mu.Lock()
	retained := sink.pendingBytes
	sink.mu.Unlock()
	if retained != 2048 {
		t.Fatalf("retained pending bytes = %d, want 2048", retained)
	}

	// A later round retries the save. Both units already have done markers and archived
	// answers, so recovery must use zero model calls even though they were never acked.
	sink.mu.Lock()
	sink.flushErr = nil
	sink.mu.Unlock()
	replayCaller := &fakeCaller{failIfCalled: true}
	cfg2 := cfg
	cfg2.Model = replayCaller
	rep2, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg2})
	if err != nil {
		t.Fatalf("second RunExecute: %v", err)
	}
	if rep2.ModelCalls != 0 || replayCaller.calls.Load() != 0 {
		t.Fatalf("recovery called the model: report=%d caller=%d", rep2.ModelCalls, replayCaller.calls.Load())
	}
	if rep2.Acked != 2 {
		t.Fatalf("acked after retry = %d, want 2", rep2.Acked)
	}
	if pending, _ := q.PendingCount(); pending != 0 {
		t.Fatalf("pending after retry = %d, want 0", pending)
	}
}

func TestRunExecuteCheckpointFailureAtCapStopsTakingNewUnits(t *testing.T) {
	hs, kb, q, _ := setupExecutorStore(t, 4)
	sink := &memorySink{stageBytesPerCommit: HistoryMaxPendingCommitBytes, flushErr: errors.New("synthetic save failure")}
	caller := &fakeCaller{answer: synthEduAnswer}
	cfg := DefaultExecConfig()
	cfg.Mode = ModePilot
	cfg.Now = fixedClock()
	cfg.Model = caller
	cfg.Sink = sink
	cfg.MaxUnitsPerRun = 4
	cfg.MaxConcurrency = 1
	cfg.MemorySample = func() int64 { return 100 }
	rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
	if err != nil {
		t.Fatalf("RunExecute: %v", err)
	}
	if caller.calls.Load() != 1 || rep.ModelCalls != 1 {
		t.Fatalf("model calls = %d/%d, want 1 before the cap stop", caller.calls.Load(), rep.ModelCalls)
	}
	if !rep.Yielded || rep.YieldReason != historyCheckpointStopReason {
		t.Fatalf("yield = %v/%q, want %s", rep.Yielded, rep.YieldReason, historyCheckpointStopReason)
	}
	if pending, _ := q.PendingCount(); pending != 4 {
		t.Fatalf("pending = %d, want all 4 unacked", pending)
	}
}

func TestRunExecuteReplayPreservesOriginalPromptVersion(t *testing.T) {
	for _, tc := range []struct {
		name   string
		prompt string
		want   string
	}{
		{name: "old_prompt", prompt: "daily/19", want: "daily/19@"},
		{name: "unknown_prompt", prompt: "", want: "rules/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hs, kb, q, items := setupExecutorStore(t, 1)
			it := items[0]
			month := it.Day[:7]
			archiveKey := ArchiveKeyFor(it.Chat, it.Day, it.Fingerprint)
			arch, err := hs.RawArchive()
			if err != nil {
				t.Fatal(err)
			}
			if err := arch.Append(month, RawEntry{
				Key: archiveKey, Chat: it.Chat, Day: it.Day, At: "2026-12-05T02:00:00Z",
				Step: "daily", Prompt: tc.prompt, Text: synthEduAnswer,
			}); err != nil {
				t.Fatal(err)
			}
			if err := hs.ExtractDone().Append(ExtractDoneRecord{
				Key: QueueKey(it.Chat, it.Day, it.Fingerprint), Chat: it.Chat, Day: it.Day,
				Fingerprint: it.Fingerprint, Mode: string(ModePilot), Prompt: tc.prompt,
				At: "2026-12-05T02:00:00Z", Month: month, ArchiveKey: archiveKey,
			}); err != nil {
				t.Fatal(err)
			}
			sink := &memorySink{}
			caller := &fakeCaller{failIfCalled: true}
			cfg := DefaultExecConfig()
			cfg.Mode = ModePilot
			cfg.Now = fixedClock()
			cfg.Model = caller
			cfg.Sink = sink
			cfg.MaxUnitsPerRun = 1
			cfg.MemorySample = func() int64 { return 100 }
			rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
			if err != nil {
				t.Fatalf("RunExecute: %v", err)
			}
			if rep.ModelCalls != 0 || rep.Replayed != 1 || rep.DoneMarked != 0 || rep.Acked != 1 {
				t.Fatalf("unexpected replay report: %+v", rep)
			}
			if doneCount, _ := hs.ExtractDone().Count(); doneCount != 1 {
				t.Fatalf("replay appended another extraction marker: count=%d", doneCount)
			}
			commits := sink.snapshot()
			if len(commits) != 1 || len(commits[0].Entries) != 1 {
				t.Fatalf("committed projections/entries = %d/%d, want 1/1", len(commits), len(commits[0].Entries))
			}
			origin := commits[0].Entries[0].OriginVersion
			if !strings.HasPrefix(origin, tc.want) {
				t.Fatalf("OriginVersion = %q, want prefix %q", origin, tc.want)
			}
			if tc.prompt == "" && strings.Contains(origin, "daily/") {
				t.Fatalf("unknown legacy prompt must not be replaced by the current version: %q", origin)
			}
		})
	}
}

// TestRunExecutePilotReplaySkipsEarlyTruncatedRow verifies that the daemon
// pilot zero-model replay (loadArchivedAnswer) shares last-valid-for-key
// semantics with ReplayArchiveMonth: when an earlier truncated record precedes
// a later valid retry under the same archive key, pilot replay succeeds with
// zero model calls and produces the exact same Entry ID as CLI replay.
func TestRunExecutePilotReplaySkipsEarlyTruncatedRow(t *testing.T) {
	hs, kb, q, items := setupExecutorStore(t, 1)
	it := items[0]
	month := it.Day[:7]
	ak := ArchiveKeyFor(it.Chat, it.Day, it.Fingerprint)

	arch, err := hs.RawArchive()
	if err != nil {
		t.Fatal(err)
	}
	// Earlier truncated record followed by a later valid retry under the same key.
	if err := arch.Append(month, RawEntry{
		Key: ak, Chat: it.Chat, Day: it.Day, At: "2001-01-01T00:00:00Z",
		Step: "daily", Prompt: "daily/21",
		Text: `{"observations":[{"facet":"persona","type":"edu.highest","text":"truncated`,
	}); err != nil {
		t.Fatal(err)
	}
	if err := arch.Append(month, RawEntry{
		Key: ak, Chat: it.Chat, Day: it.Day, At: "2001-01-01T00:01:00Z",
		Step: "daily", Prompt: "daily/21",
		Text: synthEduAnswer,
	}); err != nil {
		t.Fatal(err)
	}
	if err := hs.ExtractDone().Append(ExtractDoneRecord{
		Key: QueueKey(it.Chat, it.Day, it.Fingerprint), Chat: it.Chat, Day: it.Day,
		Fingerprint: it.Fingerprint, Batch: it.Batch, Mode: string(ModeShadow),
		Prompt: "daily/21", At: "2001-01-01T00:01:00Z", Month: month, ArchiveKey: ak,
		AnswerBytes: len(synthEduAnswer), Observations: 1, Entries: 1, ModelCalls: 1,
	}); err != nil {
		t.Fatal(err)
	}

	caller := &fakeCaller{failIfCalled: true}
	sink := &memorySink{}
	cfg := DefaultExecConfig()
	cfg.Mode = ModePilot
	cfg.Model = caller
	cfg.Sink = sink
	cfg.Now = fixedClock()
	cfg.MaxRPM = 60
	cfg.MemorySample = func() int64 { return 100 }
	rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
	if err != nil {
		t.Fatalf("RunExecute pilot replay failed: %v", err)
	}
	if caller.calls.Load() != 0 || rep.ModelCalls != 0 {
		t.Fatalf("pilot replay must make 0 model calls, got calls=%d rep=%d", caller.calls.Load(), rep.ModelCalls)
	}
	if rep.Replayed != 1 || rep.Acked != 1 || len(rep.Errors) != 0 {
		t.Fatalf("unexpected pilot replay report: %+v", rep)
	}
	commits := sink.snapshot()
	if len(commits) != 1 || len(commits[0].Entries) != 1 {
		t.Fatalf("expected 1 committed entry, got %+v", commits)
	}
	execID := commits[0].Entries[0].ID

	cliRep, err := ReplayArchiveMonth(context.Background(), hs, month, ReplayOptions{AsOf: "2026-12-05"})
	if err != nil {
		t.Fatalf("ReplayArchiveMonth: %v", err)
	}
	if len(cliRep.ProjectionsOut) != 1 || len(cliRep.ProjectionsOut[0].Entries) != 1 {
		t.Fatalf("unexpected CLI replay projections: %+v", cliRep.ProjectionsOut)
	}
	if cliID := cliRep.ProjectionsOut[0].Entries[0].ID; cliID != execID {
		t.Fatalf("daemon pilot replay Entry ID %s != CLI ReplayArchiveMonth Entry ID %s", execID, cliID)
	}
}

type countingPopulation struct {
	mu      sync.Mutex
	calls   int
	entries []*entry.Entry
}

func (c *countingPopulation) SlotPopulation(_ context.Context) ([]*entry.Entry, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	return append([]*entry.Entry(nil), c.entries...), nil
}

// TestRunExecuteBuildsPopulationIndexOncePerRound verifies that RunExecute
// loads and indexes SlotPopulation once per round and incrementally appends
// committed entries so subsequent units in the same round see prior commits
// without re-scanning the entire store per unit.
func TestRunExecuteBuildsPopulationIndexOncePerRound(t *testing.T) {
	hs, kb, q, _ := setupExecutorStore(t, 3)
	pop := &countingPopulation{
		entries: []*entry.Entry{{
			ID: "live-name", Facet: entry.Persona, Kind: entry.KindState,
			Subject: "self", Predicate: "identity.name", Target: "Theta Fixturely",
			Status:   entry.Stable,
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/live", Day: "2025-01-01", N: 1, Who: entry.WhoSelf, Role: "user"}},
		}},
	}
	caller := &fakeCaller{answer: synthEduAnswer}
	sink := &memorySink{}
	cfg := DefaultExecConfig()
	cfg.Mode = ModePilot
	cfg.Model = caller
	cfg.Sink = sink
	cfg.Population = pop
	cfg.MaxConcurrency = 1
	cfg.MaxRPM = 60
	cfg.Now = fixedClock()
	cfg.MemorySample = func() int64 { return 100 }
	rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg})
	if err != nil {
		t.Fatalf("RunExecute: %v", err)
	}
	if rep.Processed != 3 || rep.Acked != 3 {
		t.Fatalf("processed=%d acked=%d, want 3/3 (rep=%+v)", rep.Processed, rep.Acked, rep)
	}
	if pop.calls != 1 {
		t.Fatalf("SlotPopulation called %d times for 3 units, want 1", pop.calls)
	}
	// Each subsequent unit in the same round sees previously committed entries on
	// the same slot (self|edu.highest): unit 1 sees 1 record, unit 2 sees 2, unit 3 sees 3.
	commits := sink.snapshot()
	if len(commits) != 3 {
		t.Fatalf("expected 3 commits, got %d", len(commits))
	}
	for i, p := range commits {
		if len(p.SlotResults) != 1 || p.SlotResults[0].Slot != "self|edu.highest" {
			t.Fatalf("commit %d unexpected slot results: %+v", i, p.SlotResults)
		}
		if got := len(p.SlotResults[0].Records); got != i+1 {
			t.Fatalf("commit %d settled %d records on self|edu.highest, want %d (incremental append)", i, got, i+1)
		}
	}
}

func addSourceFilterItem(t *testing.T, hs *Store, kb *fakeKB, chat, source string) QueueItem {
	t.Helper()
	day := "2025-06-15"
	it := QueueItem{
		Chat: chat, Day: day, Fingerprint: "fp-" + chat, Era: EraHistory,
		Source: source, Batch: "source-filter-test",
		EnqueuedAt: "2026-12-01T00:00:00Z", Kind: QueueKindEnqueued,
	}
	if _, err := hs.TypedQueue().EnqueueIfNew(it); err != nil {
		t.Fatalf("enqueue %s: %v", chat, err)
	}
	kb.addDay(chat, day, []string{"09:00 Me: synthetic source-filter line."}, "")
	return it
}

// TestRunExecuteSourceFilterAllModes proves the source allow-list is applied
// before planning, KB reads, extraction, commits and queue terminal events in
// shadow, pilot and active modes. Rejected items remain pending untouched.
func TestRunExecuteSourceFilterAllModes(t *testing.T) {
	for _, mode := range []RunMode{ModeShadow, ModePilot, ModeActive} {
		t.Run(string(mode), func(t *testing.T) {
			hs, err := Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			kb := newFakeKB()
			allowed := addSourceFilterItem(t, hs, kb, "synth-source-a", "src-a")
			rejectedB := addSourceFilterItem(t, hs, kb, "synth-source-b", "src-b")
			rejectedC := addSourceFilterItem(t, hs, kb, "synth-source-c", "src-c")

			caller := &fakeCaller{answer: synthEduAnswer}
			sink := &memorySink{}
			cfg := DefaultExecConfig()
			cfg.Mode = mode
			cfg.Sources = []string{" SRC-A "}
			cfg.PilotMonths = []string{"2025-06"}
			cfg.Now = fixedClock()
			cfg.Model = caller
			cfg.Sink = sink
			cfg.MaxUnitsPerRun = 10
			cfg.MemoryYieldMiB = 300
			cfg.MemorySample = func() int64 { return 100 }

			rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Config: cfg})
			if err != nil {
				t.Fatalf("RunExecute: %v", err)
			}
			if rep.BaselineHistoryItems != 3 || rep.ExcludedBySource != 2 {
				t.Fatalf("baseline/excluded = %d/%d, want 3/2", rep.BaselineHistoryItems, rep.ExcludedBySource)
			}
			if rep.ModelCalls != 1 || caller.calls.Load() != 1 {
				t.Fatalf("model calls report/caller = %d/%d, want 1/1", rep.ModelCalls, caller.calls.Load())
			}
			wantCommits := 1
			wantProcessed := 1
			wantShadow := 0
			if mode == ModeShadow {
				wantCommits = 0
				wantProcessed = 0
				wantShadow = 1
			}
			if len(sink.snapshot()) != wantCommits || rep.Committed != wantCommits {
				t.Fatalf("commits = %d, report committed = %d, want %d", len(sink.snapshot()), rep.Committed, wantCommits)
			}
			if rep.Processed != wantProcessed || rep.Shadow != wantShadow || rep.Acked != wantCommits {
				t.Fatalf("processed/shadow/acked = %d/%d/%d, want %d/%d/%d",
					rep.Processed, rep.Shadow, rep.Acked, wantProcessed, wantShadow, wantCommits)
			}
			if len(rep.Outcomes) != 1 || rep.Outcomes[0].Key != QueueKey(allowed.Chat, allowed.Day, allowed.Fingerprint) {
				t.Fatalf("only the allowed item may have an outcome: %+v", rep.Outcomes)
			}

			kb.mu.Lock()
			dayCalls := append([]string(nil), kb.dayCalls...)
			kb.mu.Unlock()
			if len(dayCalls) == 0 {
				t.Fatal("expected the allowed item to be read")
			}
			for _, call := range dayCalls {
				if !strings.HasPrefix(call, allowed.Chat+"/") {
					t.Fatalf("rejected source was read from KB: %s (all calls=%v)", call, dayCalls)
				}
			}

			pending, err := hs.TypedQueue().Pending()
			if err != nil {
				t.Fatal(err)
			}
			pendingKeys := map[string]bool{}
			for _, it := range pending {
				pendingKeys[QueueKey(it.Chat, it.Day, it.Fingerprint)] = true
			}
			for _, rejected := range []QueueItem{rejectedB, rejectedC} {
				key := QueueKey(rejected.Chat, rejected.Day, rejected.Fingerprint)
				if !pendingKeys[key] {
					t.Fatalf("rejected item %s left pending", rejected.Chat)
				}
			}
			allowedPending := pendingKeys[QueueKey(allowed.Chat, allowed.Day, allowed.Fingerprint)]
			if allowedPending != (mode == ModeShadow) {
				t.Fatalf("allowed item pending=%v, want %v in %s", allowedPending, mode == ModeShadow, mode)
			}
			counts, err := hs.TypedQueue().EventCounts()
			if err != nil {
				t.Fatal(err)
			}
			if counts.AckedEvents != wantCommits || counts.SkippedEvents != 0 {
				t.Fatalf("queue terminal events acked/skipped = %d/%d, want %d/0",
					counts.AckedEvents, counts.SkippedEvents, wantCommits)
			}
			doneKeys, err := hs.ExtractDone().Keys()
			if err != nil {
				t.Fatal(err)
			}
			if len(doneKeys) != 1 || doneKeys[0] != QueueKey(allowed.Chat, allowed.Day, allowed.Fingerprint) {
				t.Fatalf("done markers = %v, want only the allowed item", doneKeys)
			}

			raw, err := os.ReadFile(hs.Path(LastRoundFileName))
			if err != nil {
				t.Fatalf("read last-round: %v", err)
			}
			var fields map[string]any
			if err := json.Unmarshal(raw, &fields); err != nil {
				t.Fatalf("decode last-round: %v", err)
			}
			if len(fields) != 14 {
				t.Fatalf("last-round field count = %d, want exactly 14: %s", len(fields), raw)
			}
			var summary LastRoundSummary
			if err := json.Unmarshal(raw, &summary); err != nil {
				t.Fatal(err)
			}
			if summary.Mode != string(mode) || summary.EffectiveMemoryYieldMiB != 300 ||
				summary.ExcludedBySource != 2 || summary.Processed != wantProcessed ||
				summary.ModelCalls != 1 || summary.Committed != wantCommits || summary.ErrorCount != 0 {
				t.Fatalf("last-round summary wrong: %+v", summary)
			}
			if summary.StartedAt == "" || summary.FinishedAt == "" {
				t.Fatalf("last-round timestamps missing: %+v", summary)
			}
			for _, forbidden := range []string{allowed.Chat, rejectedB.Chat, rejectedC.Chat, hs.Root(), "synthetic source-filter line"} {
				if strings.Contains(string(raw), forbidden) {
					t.Fatalf("last-round leaked %q: %s", forbidden, raw)
				}
			}
			fi, err := os.Stat(hs.Path(LastRoundFileName))
			if err != nil {
				t.Fatal(err)
			}
			if fi.Mode().Perm() != 0o600 {
				t.Fatalf("last-round mode = %o, want 600", fi.Mode().Perm())
			}
			entries, err := os.ReadDir(hs.Root())
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				if strings.HasPrefix(entry.Name(), ".tmp-") {
					t.Fatalf("atomic writer left temporary file %s", entry.Name())
				}
			}
		})
	}
}

// TestRunExecuteSourcesAllowAllAndEmptySource covers the backwards-compatible
// nil/empty/wildcard forms and the explicit empty-source boundary.
func TestRunExecuteSourcesAllowAllAndEmptySource(t *testing.T) {
	cases := []struct {
		name         string
		sources      []string
		wantExcluded int
		wantCalls    int32
	}{
		{name: "nil", sources: nil, wantCalls: 1},
		{name: "empty", sources: []string{}, wantCalls: 1},
		{name: "wildcard", sources: []string{"*"}, wantCalls: 1},
		{name: "restricted-rejects-empty-source", sources: []string{"src-a"}, wantExcluded: 1, wantCalls: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hs, err := Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			kb := newFakeKB()
			it := addSourceFilterItem(t, hs, kb, "synth-empty-source", "")
			caller := &fakeCaller{answer: synthEduAnswer}
			cfg := DefaultExecConfig()
			cfg.Mode = ModeShadow
			cfg.Sources = tc.sources
			cfg.Now = fixedClock()
			cfg.Model = caller
			cfg.MaxUnitsPerRun = 10
			cfg.MemorySample = func() int64 { return 100 }
			rep, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Config: cfg})
			if err != nil {
				t.Fatal(err)
			}
			if rep.ExcludedBySource != tc.wantExcluded || rep.ModelCalls != int(tc.wantCalls) || caller.calls.Load() != tc.wantCalls {
				t.Fatalf("excluded/model calls = %d/%d (caller %d), want %d/%d",
					rep.ExcludedBySource, rep.ModelCalls, caller.calls.Load(), tc.wantExcluded, tc.wantCalls)
			}
			pending, err := hs.TypedQueue().Pending()
			if err != nil {
				t.Fatal(err)
			}
			key := QueueKey(it.Chat, it.Day, it.Fingerprint)
			found := false
			for _, pendingItem := range pending {
				if QueueKey(pendingItem.Chat, pendingItem.Day, pendingItem.Fingerprint) == key {
					found = true
				}
			}
			if !found {
				t.Fatal("queue item must remain pending")
			}
		})
	}
	if SourceAllowed([]string{""}, "") {
		t.Fatal("a blank pattern must not admit an empty source under a restrictive list")
	}
	if !SourceAllowed([]string{" * "}, "") {
		t.Fatal("wildcard must admit an empty source")
	}
}
