package main

// History lane app wiring tests (0.7.5): the mounted lane model bundle owns a private
// model.Limiter (never model.Shared), RunHistoryExecute maps the config onto the
// engine and ports, the default-disabled app is a zero-op, shadow rounds write
// only archive/done markers, and pilot rounds commit era=history entries that the
// purge CLI core then removes. All data is synthetic.

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/history"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memguard"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
)

const wiringSynthAnswer = `{
  "summary": [],
  "observations": [
    {
      "facet": "interaction",
      "type": "rule",
      "text": "Synthetic wiring rule: water the seed trays only from the blue can.",
      "kind": "rule",
      "ctx": "real",
      "chg": false,
      "unc": false,
      "evidence": [{"n": 1, "quote": "Water the seed trays only from the blue can.", "speaker": "Me"}]
    }
  ]
}`

type wiringFakeCaller struct {
	calls atomic.Int32
	mu    sync.Mutex
	reqs  []history.ContractRequest
}

func (c *wiringFakeCaller) CallContract(_ context.Context, req history.ContractRequest) (string, error) {
	c.calls.Add(1)
	c.mu.Lock()
	c.reqs = append(c.reqs, req)
	c.mu.Unlock()
	return wiringSynthAnswer, nil
}

func (c *wiringFakeCaller) requests() []history.ContractRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]history.ContractRequest(nil), c.reqs...)
}

type wiringRecordingSink struct {
	mu      sync.Mutex
	commits []*history.UnitProjection
	modes   []history.RunMode
}

func (s *wiringRecordingSink) CommitHistoryUnit(_ context.Context, p *history.UnitProjection, mode history.RunMode) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.commits = append(s.commits, p)
	s.modes = append(s.modes, mode)
	return nil
}

func (s *wiringRecordingSink) PendingHistoryBytes() int64 { return 0 }

func (s *wiringRecordingSink) NeedsHistoryPublish() bool { return false }

func (s *wiringRecordingSink) FlushHistory() (bool, error) { return false, nil }

func (s *wiringRecordingSink) snapshot() ([]*history.UnitProjection, []history.RunMode) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*history.UnitProjection(nil), s.commits...), append([]history.RunMode(nil), s.modes...)
}

// TestHistoryLaneBundlePrivateLimiter verifies the mount layer constructs a fresh
// independent Limiter with the configured caps, reuses the bundle while the
// signature is unchanged, and rebuilds on config change; it never aliases
// model.Shared().
func TestHistoryLaneBundlePrivateLimiter(t *testing.T) {
	a := newApp()
	hl := curate.DefaultHistoryLane()
	hl.Enabled = true
	hl.Mode = curate.HistoryModeShadow
	hl.Model = "synth-lane-model"
	hl.Effort = "low"
	hl.MaxTokens = 16384
	hl.MaxConcurrency = 4
	hl.MaxRPM = 12

	caller1 := a.historyLaneCaller(hl)
	b1 := a.histBundle
	if b1 == nil || b1.lim == nil {
		t.Fatal("bundle/limiter not constructed")
	}
	if b1.lim == model.Shared() {
		t.Fatal("lane limiter must not be the process-wide shared limiter")
	}
	if b1.lim.Concurrent != 4 || b1.lim.PerMinute != 12 {
		t.Fatalf("lane limiter caps = %d/%d, want 4/12", b1.lim.Concurrent, b1.lim.PerMinute)
	}
	mc, ok := caller1.(*history.ModelContractCaller)
	if !ok {
		t.Fatalf("caller type = %T, want *history.ModelContractCaller", caller1)
	}
	if mc.LaneModel != "synth-lane-model" || mc.Effort != "low" || mc.MaxTokens != 16384 {
		t.Fatalf("caller not configured from lane config: %+v", mc)
	}
	if caller2 := a.historyLaneCaller(hl); caller2 != caller1 {
		t.Error("unchanged config must reuse the mounted caller/bundle")
	}

	hl2 := hl
	hl2.MaxConcurrency = 8
	hl2.MaxRPM = 60
	caller3 := a.historyLaneCaller(hl2)
	if caller3 == caller1 {
		t.Error("changed limit signature must rebuild the bundle")
	}
	if a.histBundle.lim.Concurrent != 8 || a.histBundle.lim.PerMinute != 60 {
		t.Fatalf("rebuilt limiter caps = %d/%d, want 8/60", a.histBundle.lim.Concurrent, a.histBundle.lim.PerMinute)
	}
	if a.histBundle.lim == model.Shared() {
		t.Fatal("rebuilt lane limiter must not be shared")
	}
}

// TestRunHistoryExecuteDefaultOffIsZeroOp proves the default install path does
// not open the sidecar or run the engine.
func TestRunHistoryExecuteDefaultOffIsZeroOp(t *testing.T) {
	a, st := toolApp(t)
	rep, err := a.RunHistoryExecute(t.Context())
	if err != nil {
		t.Fatalf("RunHistoryExecute default-off: %v", err)
	}
	if rep == nil || rep.Mode != string(history.ModeShadow) {
		t.Fatalf("default-off report = %+v", rep)
	}
	if _, err := os.Stat(filepath.Join(st.Dir, history.DirName)); !os.IsNotExist(err) {
		t.Fatalf("disabled lane must create no history directory, err=%v", err)
	}
}

// newQueuedH2App builds a synthetic history lane fixture app (its KB fixture supplies the
// day content for the queued chat) and enqueues exactly one history unit directly,
// so the wiring tests exercise RunHistoryExecute without a discovery round.
func newQueuedH2App(t *testing.T, mode string) (*app, *store.Store) {
	t.Helper()
	a, st := newH2TestApp(t, true, nil)
	hs, err := history.Open(st.Dir)
	if err != nil {
		t.Fatal(err)
	}
	item := history.QueueItem{
		Chat: "h2-open-dm", Day: "2025-06-15", Fingerprint: "fp-wiring-1",
		Era: history.EraHistory, Source: "synth-im", Batch: "wiring-test",
		EnqueuedAt: "2026-12-01T00:00:00Z", Kind: history.QueueKindEnqueued,
	}
	if _, err := hs.TypedQueue().EnqueueIfNew(item); err != nil {
		t.Fatalf("enqueue wiring item: %v", err)
	}
	a.c.UpdateConfig(func(cf *curate.Config) {
		cf.HistoryLane.Mode = mode
	})
	return a, st
}

func wiringSeams(fake *wiringFakeCaller, sink history.HistorySink, pinned time.Time) *historyRunSeams {
	return &historyRunSeams{
		Caller:       fake,
		Sink:         sink,
		Now:          func() time.Time { return pinned },
		MemorySample: func() int64 { return 12 },
	}
}

// TestRunHistoryExecuteShadowWiring verifies the production assembly end to end in
// shadow mode: the fake lane caller is used, one unit is extracted/archived/done
// marked, but the sink is never called and the queue is not Acked.
func TestRunHistoryExecuteShadowWiring(t *testing.T) {
	a, st := newQueuedH2App(t, curate.HistoryModeShadow)
	fake := &wiringFakeCaller{}
	sink := &wiringRecordingSink{}
	pinned := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	a.histSeams = wiringSeams(fake, sink, pinned)

	rep, err := a.RunHistoryExecute(t.Context())
	if err != nil {
		t.Fatalf("RunHistoryExecute shadow: %v", err)
	}
	if rep.Shadow != 1 || rep.ModelCalls != 1 || rep.Archived != 1 || rep.DoneMarked != 1 {
		t.Fatalf("shadow report counts wrong: %+v", rep)
	}
	if rep.Acked != 0 || rep.Processed != 0 {
		t.Fatalf("shadow must not Ack/process-commit: acked=%d processed=%d", rep.Acked, rep.Processed)
	}
	if fake.calls.Load() != 1 {
		t.Fatalf("lane caller calls = %d, want 1", fake.calls.Load())
	}
	reqs := fake.requests()
	if len(reqs) != 1 || reqs[0].Step != "daily" {
		t.Fatalf("contract requests = %+v", reqs)
	}
	if commits, modes := sink.snapshot(); len(commits) != 0 || len(modes) != 0 {
		t.Fatalf("shadow must not invoke the sink, got %d commits", len(commits))
	}
	// The queue item stays pending (shadow never Acks).
	hs, err := history.Open(st.Dir)
	if err != nil {
		t.Fatal(err)
	}
	counts, err := hs.TypedQueue().EventCounts()
	if err != nil {
		t.Fatal(err)
	}
	if counts.Pending != 1 || counts.AckedEvents != 0 {
		t.Fatalf("queue after shadow = %+v, want 1 pending / 0 acked", counts)
	}
	// Raw archive and done marker are durable.
	arch, err := hs.RawArchive()
	if err != nil {
		t.Fatal(err)
	}
	if n, err := arch.CountMonth("2025-06"); err != nil || n != 1 {
		t.Fatalf("raw archive 2025-06 count=%d err=%v, want 1", n, err)
	}
	if doneN, err := hs.ExtractDone().Count(); err != nil || doneN != 1 {
		t.Fatalf("extract-done count=%d err=%v, want 1", doneN, err)
	}
	// No history entries reached state.json in shadow.
	for id := range st.S.Entries {
		if len(id) >= 3 && id[:3] == "h3-" {
			t.Fatalf("shadow must not write h3 entries to state: %s", id)
		}
	}
}

// TestRunHistoryExecutePilotCommitAndPurgeIntegration runs pilot with the REAL
// store sink, then exercises the CLI purge run function against the same data
// directory: the era=history entry is committed and Acked, and the purge removes
// exactly it while preserving the raw archive and done marker.
func TestRunHistoryExecutePilotCommitAndPurgeIntegration(t *testing.T) {
	a, st := newQueuedH2App(t, curate.HistoryModePilot)
	// Scope the pilot to the queued unit's month (fail-closed pilot scoping rule).
	a.c.UpdateConfig(func(cf *curate.Config) {
		cf.HistoryLane.PilotMonths = []string{"2025-06"}
	})
	fake := &wiringFakeCaller{}
	pinned := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	// No sink override: the production historyStateSink persists through the store.
	a.histSeams = wiringSeams(fake, nil, pinned)

	rep, err := a.RunHistoryExecute(t.Context())
	if err != nil {
		t.Fatalf("RunHistoryExecute pilot: %v", err)
	}
	if rep.Processed != 1 || rep.Acked != 1 || rep.EntriesProduced < 1 {
		t.Fatalf("pilot report wrong: processed=%d acked=%d entries=%d shadow=%d errors=%v",
			rep.Processed, rep.Acked, rep.EntriesProduced, rep.Shadow, rep.Errors)
	}
	var h3ID string
	for id, e := range st.S.Entries {
		if e != nil && len(e.Evidence) > 0 && e.Evidence[0].Era == entry.EraHistory {
			h3ID = id
		}
	}
	if h3ID == "" {
		t.Fatal("pilot sink did not persist an era=history entry")
	}

	// The CLI status surface (no -config => shipped dark defaults) sees the
	// durable queue/archive/done counts produced by the pilot round.
	status, err := runHistoryStatus(st.Dir, "")
	if err != nil {
		t.Fatalf("history-status: %v", err)
	}
	if status.Config.ConfigSource != "shipped_defaults" || status.Config.Enabled ||
		status.Config.Mode != curate.HistoryModeShadow {
		t.Fatalf("default status config summary = %+v", status.Config)
	}
	if status.Queue.Pending != 0 || status.Queue.AckedEvents != 1 {
		t.Fatalf("status queue = %+v, want 0 pending / 1 acked", status.Queue)
	}
	if status.ExtractDone != 1 || status.RawArchive.TotalEntries != 1 {
		t.Fatalf("status done=%d raw=%d, want 1/1", status.ExtractDone, status.RawArchive.TotalEntries)
	}

	// Dry-run purge classifies but does not persist.
	dry, err := runHistoryPurge(st.Dir, true)
	if err != nil {
		t.Fatalf("purge dry-run: %v", err)
	}
	if dry.Report == nil || dry.Report.PurgedEntries != 1 {
		t.Fatalf("dry purge report = %+v, want 1 purged", dry.Report)
	}
	if _, ok := st.S.Entries[h3ID]; !ok {
		t.Fatal("dry-run purge must not remove the entry from the app store map")
	}

	// Apply purge through the same run function the CLI uses.
	pr, err := runHistoryPurge(st.Dir, false)
	if err != nil {
		t.Fatalf("purge apply: %v", err)
	}
	if pr.Report == nil || pr.Report.PurgedEntries != 1 {
		t.Fatalf("purge report = %+v, want 1 purged", pr.Report)
	}
	if len(pr.Report.PreservedRawMonths) != 1 || pr.Report.PreservedDoneKeys != 1 {
		t.Fatalf("purge preserved artifacts wrong: months=%v done=%d",
			pr.Report.PreservedRawMonths, pr.Report.PreservedDoneKeys)
	}
	// Reload state from disk: the h3 entry is gone; the purge persisted.
	reloaded, err := readState(filepath.Join(st.Dir, "state.json"))
	if err != nil {
		t.Fatalf("reload state: %v", err)
	}
	if _, ok := reloaded.Entries[h3ID]; ok {
		t.Fatal("purged h3 entry still present in state.json")
	}

	// Zero-model replay of the preserved month still works after purge.
	rr, err := runHistoryReplay(st.Dir, "2025-06", "", false)
	if err != nil {
		t.Fatalf("history-replay after purge: %v", err)
	}
	if rr.Report == nil || rr.Report.RawEntries != 1 || rr.Report.Projections != 1 || rr.Report.ModelCalls != 0 {
		t.Fatalf("replay report = %+v", rr.Report)
	}
}

// TestMaybeRunHistoryDisabledAndEnabledHook covers the scheduler entry point:
// default-off returns without launching; an enabled in-window app launches one
// round and the AfterRound seam observes completion.
func TestMaybeRunHistoryDisabledAndEnabledHook(t *testing.T) {
	off, offSt := toolApp(t)
	off.maybeRunHistory(t.Context())
	off.histMu.Lock()
	running := off.histRunning
	off.histMu.Unlock()
	if running {
		t.Fatal("disabled lane must not start a round")
	}
	if _, err := os.Stat(filepath.Join(offSt.Dir, history.DirName)); !os.IsNotExist(err) {
		t.Fatalf("disabled hook created history dir: %v", err)
	}

	a, _ := newQueuedH2App(t, curate.HistoryModeShadow)
	fake := &wiringFakeCaller{}
	done := make(chan struct{})
	var once sync.Once
	pinned := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	seams := wiringSeams(fake, nil, pinned)
	seams.AfterRound = func(rep *history.ExecReport, err error) {
		if err != nil {
			t.Errorf("scheduled round error: %v", err)
		}
		if rep != nil && rep.Shadow != 1 {
			t.Errorf("scheduled round shadow = %d, report=%+v", rep.Shadow, rep)
		}
		once.Do(func() { close(done) })
	}
	a.histSeams = seams
	// Prime the discovery throttle so the scheduled round executes only the one
	// directly enqueued unit instead of running a fresh discovery reconciliation.
	a.histMu.Lock()
	a.histLastDiscover = time.Now()
	a.histMu.Unlock()
	a.maybeRunHistory(t.Context())
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("scheduled history round did not finish in time")
	}
	a.histMu.Lock()
	running = a.histRunning
	a.histMu.Unlock()
	if running {
		t.Fatal("histRunning guard must clear after the round")
	}
	if fake.calls.Load() != 1 {
		t.Fatalf("scheduled round caller calls = %d, want 1", fake.calls.Load())
	}
}

// TestHistoryLaneRouteIndependentForDedicatedModel verifies that a
// dedicated lane model must get a fresh Route (independent candidate chain and
// independent legacy-until state) even when the online Curator has no main
// route; an empty lane model inherits the main route.
func TestHistoryLaneRouteIndependentForDedicatedModel(t *testing.T) {
	main := &model.Route{Primary: []string{"main-sonnet"}, Short: "main-haiku"}
	hl := curate.DefaultHistoryLane()
	hl.Model = "vendor/synth-lane-model"

	rt := historyLaneRoute(hl, main)
	if rt == main {
		t.Fatal("dedicated lane model must build an independent Route, not reuse the main route")
	}
	if len(rt.Primary) != 1 || rt.Primary[0] != "vendor/synth-lane-model" {
		t.Fatalf("lane route Primary = %v, want [vendor/synth-lane-model]", rt.Primary)
	}
	// A nil main route must still yield a usable lane route.
	rtNilMain := historyLaneRoute(hl, nil)
	if rtNilMain == nil || len(rtNilMain.Primary) != 1 || rtNilMain.Primary[0] != "vendor/synth-lane-model" {
		t.Fatalf("lane route with nil main = %+v", rtNilMain)
	}
	// No lane model: inherit the main route unchanged.
	inherit := curate.DefaultHistoryLane()
	if got := historyLaneRoute(inherit, main); got != main {
		t.Error("empty history_lane.model must inherit the main route")
	}

	// Full bundle assembly with a stub Hub transport stores the independent
	// route on the lane Hub and the private limiter on the same Hub.
	a := newApp()
	a.hub = &ext.Hub{}
	a.c = &curate.Curator{Extension: "enkeep-memory"}
	caller := a.historyLaneCaller(hl)
	mc, ok := caller.(*history.ModelContractCaller)
	if !ok {
		t.Fatalf("caller type %T", caller)
	}
	laneHub, ok := mc.Model.(model.Hub)
	if !ok {
		t.Fatalf("lane model transport = %T, want model.Hub", mc.Model)
	}
	if laneHub.Route == nil || laneHub.Route != rt && laneHub.Route.Primary[0] != "vendor/synth-lane-model" {
		t.Fatalf("lane Hub route not configured: %+v", laneHub.Route)
	}
	if laneHub.Route == a.route {
		t.Fatal("lane Hub must not share the (nil) main route instance")
	}
	if laneHub.Limit != a.histBundle.lim || laneHub.Limit == model.Shared() {
		t.Fatal("lane Hub must use the bundle's private limiter")
	}
}

// TestRunHistoryExecutePilotEmptyScopeRefused verifies the runtime scope guard: an
// enabled pilot with neither pilot_months nor pilot_chats must fail rather than
// admit and commit the whole backlog.
func TestRunHistoryExecutePilotEmptyScopeRefused(t *testing.T) {
	a, _ := newQueuedH2App(t, curate.HistoryModePilot)
	_, err := a.RunHistoryExecute(t.Context())
	if err == nil {
		t.Fatal("empty-scope pilot must be refused at run time")
	}
	if !strings.Contains(err.Error(), "pilot") {
		t.Fatalf("error %q should mention pilot scope", err.Error())
	}
}

// writePilotScopeFixture builds a small synthetic KB fixture with days in two
// scoped months (2024-03, 2025-09) and one out-of-scope month (2025-06).
func writePilotScopeFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	mkChat := func(chat string, days map[string]string) {
		dir := filepath.Join(root, "chats", chat)
		if err := os.MkdirAll(filepath.Join(dir, "messages"), 0o700); err != nil {
			t.Fatal(err)
		}
		meta := `{"source":"synth-im","kind":"dm","name":"Synthetic ` + chat + `","messages":` +
			strconv.Itoa(len(days)) + `,"last_at":"2026-01-01T00:00:00Z"}`
		if err := os.WriteFile(filepath.Join(dir, "meta.json"), []byte(meta), 0o600); err != nil {
			t.Fatal(err)
		}
		for day, content := range days {
			if err := os.WriteFile(filepath.Join(dir, "messages", day+".md"), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	mkChat("ps-chat-a", map[string]string{
		"2024-03-10": "- 09:00 Me: synthetic scoped month one line\n",
		"2025-09-12": "- 09:00 Me: synthetic scoped month two line\n",
	})
	mkChat("ps-chat-b", map[string]string{
		"2025-06-15": "- 09:00 Me: synthetic out-of-scope month line\n",
	})
	return root
}

// TestRunHistoryExecutePilotScopeFiltersMonths verifies the pilot month
// allow-list is wired end to end: only the two scoped units are extracted,
// committed and Acked; the out-of-scope month stays pending and untouched.
func TestRunHistoryExecutePilotScopeFiltersMonths(t *testing.T) {
	fx, err := kbsrc.LoadFixture(writePilotScopeFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := curate.Defaults()
	cfg.HistoryLane.Enabled = true
	cfg.HistoryLane.Mode = curate.HistoryModePilot
	cfg.HistoryLane.PilotMonths = []string{"2024-03", "2025-09"}
	cfg.HistoryLane.HistoryHorizon = "2026-03-01"
	cfg.HistoryLane.MaxBytesPerNight = 0
	cfg.HistoryLane.MaxDaysPerNight = 0
	pinned := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	a := newApp()
	a.c = &curate.Curator{Src: fx, St: st, Cfg: cfg, Loc: time.UTC, Now: func() time.Time { return pinned }}
	t.Cleanup(a.Close)

	hs, err := history.Open(st.Dir)
	if err != nil {
		t.Fatal(err)
	}
	items := []history.QueueItem{
		{Chat: "ps-chat-a", Day: "2024-03-10", Fingerprint: "fp-ps-1", Era: history.EraHistory, Source: "synth-im", Batch: "ps-test", EnqueuedAt: "2026-12-01T00:00:00Z", Kind: history.QueueKindEnqueued},
		{Chat: "ps-chat-a", Day: "2025-09-12", Fingerprint: "fp-ps-2", Era: history.EraHistory, Source: "synth-im", Batch: "ps-test", EnqueuedAt: "2026-12-01T00:01:00Z", Kind: history.QueueKindEnqueued},
		{Chat: "ps-chat-b", Day: "2025-06-15", Fingerprint: "fp-ps-3", Era: history.EraHistory, Source: "synth-im", Batch: "ps-test", EnqueuedAt: "2026-12-01T00:02:00Z", Kind: history.QueueKindEnqueued},
	}
	for _, it := range items {
		if _, err := hs.TypedQueue().EnqueueIfNew(it); err != nil {
			t.Fatal(err)
		}
	}

	fake := &wiringFakeCaller{}
	sink := &wiringRecordingSink{}
	a.histSeams = &historyRunSeams{
		Caller:       fake,
		Sink:         sink,
		Now:          func() time.Time { return pinned },
		MemorySample: func() int64 { return 12 },
	}
	rep, err := a.RunHistoryExecute(t.Context())
	if err != nil {
		t.Fatalf("scoped pilot execute: %v", err)
	}
	if rep.Planned != 2 || rep.Processed != 2 || rep.Acked != 2 || fake.calls.Load() != 2 {
		t.Fatalf("scoped pilot counts wrong: planned=%d processed=%d acked=%d calls=%d report=%+v",
			rep.Planned, rep.Processed, rep.Acked, fake.calls.Load(), rep)
	}
	commits, modes := sink.snapshot()
	if len(commits) != 2 {
		t.Fatalf("sink commits = %d, want 2", len(commits))
	}
	for _, m := range modes {
		if m != history.ModePilot {
			t.Fatalf("commit mode = %s, want pilot", m)
		}
	}
	counts, err := hs.TypedQueue().EventCounts()
	if err != nil {
		t.Fatal(err)
	}
	if counts.Pending != 1 || counts.AckedEvents != 2 {
		t.Fatalf("queue counts = %+v, want pending=1 acked=2", counts)
	}
	pending, err := hs.TypedQueue().Pending()
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].Fingerprint != "fp-ps-3" {
		t.Fatalf("the out-of-scope month item must remain pending, got %+v", pending)
	}
}

// TestRunHistoryExecuteMemoryYieldMiBPassthrough verifies the configured
// history_lane.memory_yield_mib reaches the engine guard (both explicit values
// and adaptive 0 derived from the runtime memory limit).
func TestRunHistoryExecuteMemoryYieldMiBPassthrough(t *testing.T) {
	t.Setenv(memguard.EnvMemoryLimitMiB, "320")
	pinned := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)

	// threshold=200, fixed sample=210: with the value wired through, the run
	// must pre-yield on memory_pressure; the old hardcoded 240 would pass 210.
	a, _ := newQueuedH2App(t, curate.HistoryModeShadow)
	a.c.UpdateConfig(func(cf *curate.Config) {
		cf.HistoryLane.MemoryYieldMiB = 200
	})
	a.histSeams = &historyRunSeams{
		Caller:       &wiringFakeCaller{},
		Sink:         &wiringRecordingSink{},
		Now:          func() time.Time { return pinned },
		MemorySample: func() int64 { return 210 },
	}
	rep, err := a.RunHistoryExecute(t.Context())
	if err != nil {
		t.Fatalf("custom low threshold run: %v", err)
	}
	if !rep.Yielded || rep.YieldReason != "memory_pressure" {
		t.Fatalf("threshold=200 sample=210 must pre-yield memory_pressure: %+v", rep)
	}
	if rep.MemoryPeakMiB != 210 || rep.ModelCalls != 0 {
		t.Fatalf("yield report wrong: peak=%d model_calls=%d rep=%+v", rep.MemoryPeakMiB, rep.ModelCalls, rep)
	}

	// threshold=400, fixed sample=300: below the custom line, so the shadow
	// round processes the one queued synthetic unit through the fake caller.
	a2, _ := newQueuedH2App(t, curate.HistoryModeShadow)
	fake := &wiringFakeCaller{}
	a2.c.UpdateConfig(func(cf *curate.Config) {
		cf.HistoryLane.MemoryYieldMiB = 400
	})
	a2.histSeams = &historyRunSeams{
		Caller:       fake,
		Sink:         &wiringRecordingSink{},
		Now:          func() time.Time { return pinned },
		MemorySample: func() int64 { return 300 },
	}
	rep2, err := a2.RunHistoryExecute(t.Context())
	if err != nil {
		t.Fatalf("custom high threshold run: %v", err)
	}
	if rep2.Yielded {
		t.Fatalf("threshold=400 sample=300 must not yield: %+v", rep2)
	}
	if rep2.ModelCalls != 1 || rep2.Shadow != 1 {
		t.Fatalf("expected one shadow unit processed, model_calls=%d shadow=%d rep=%+v",
			rep2.ModelCalls, rep2.Shadow, rep2)
	}
	if fake.calls.Load() != 1 {
		t.Fatalf("fake caller calls = %d, want 1", fake.calls.Load())
	}

	// threshold=0 (adaptive under 320 MiB soft limit -> 312 MiB): sample=280
	// proceeds without starving (unlike legacy hardcoded 240 MiB), while
	// sample=320 pre-yields on memory_pressure.
	a3, _ := newQueuedH2App(t, curate.HistoryModeShadow)
	fake3 := &wiringFakeCaller{}
	a3.c.UpdateConfig(func(cf *curate.Config) {
		cf.HistoryLane.MemoryYieldMiB = 0
	})
	a3.histSeams = &historyRunSeams{
		Caller:       fake3,
		Sink:         &wiringRecordingSink{},
		Now:          func() time.Time { return pinned },
		MemorySample: func() int64 { return 280 },
	}
	rep3, err := a3.RunHistoryExecute(t.Context())
	if err != nil {
		t.Fatalf("adaptive pass run: %v", err)
	}
	if rep3.Yielded || fake3.calls.Load() != 1 {
		t.Fatalf("adaptive threshold (312 MiB) should allow sample=280: yielded=%v calls=%d rep=%+v",
			rep3.Yielded, fake3.calls.Load(), rep3)
	}

	a4, _ := newQueuedH2App(t, curate.HistoryModeShadow)
	a4.c.UpdateConfig(func(cf *curate.Config) {
		cf.HistoryLane.MemoryYieldMiB = 0
	})
	a4.histSeams = &historyRunSeams{
		Caller:       &wiringFakeCaller{},
		Sink:         &wiringRecordingSink{},
		Now:          func() time.Time { return pinned },
		MemorySample: func() int64 { return 320 },
	}
	rep4, err := a4.RunHistoryExecute(t.Context())
	if err != nil {
		t.Fatalf("adaptive yield run: %v", err)
	}
	if !rep4.Yielded || rep4.YieldReason != "memory_pressure" || rep4.ModelCalls != 0 {
		t.Fatalf("adaptive threshold (312 MiB) must yield at sample=320: %+v", rep4)
	}
}

// TestHistoryLaneConfigSignatureIncludesMemoryYield proves memory_yield_mib is
// part of the lane config signature so a hot change rebuilds the mounted
// bundle and the value is observable in the signature/log.
func TestHistoryLaneConfigSignatureIncludesMemoryYield(t *testing.T) {
	hl := curate.DefaultHistoryLane()
	if hl.MemoryYieldMiB != 0 {
		t.Fatalf("default memory_yield_mib = %d, want 0 (adaptive)", hl.MemoryYieldMiB)
	}
	sig := historyLaneConfigSignature(hl)
	if !strings.Contains(sig, "mem_yield=0") {
		t.Fatalf("signature %q must contain mem_yield=0", sig)
	}
	hl2 := hl
	hl2.MemoryYieldMiB = 300
	if historyLaneConfigSignature(hl2) == sig {
		t.Fatal("changing memory_yield_mib must change the lane config signature")
	}
}

// TestRunHistoryRoundLogsDiscoverSummaryWithoutChatIDs verifies that scheduled discovery
// inside runHistoryRound logs a single-line per-source summary without leaking chat IDs
// or message text.
func TestRunHistoryRoundLogsDiscoverSummaryWithoutChatIDs(t *testing.T) {
	root := t.TempDir()
	mkChat := func(id, source, day, line string) {
		dir := filepath.Join(root, "chats", id)
		if err := os.MkdirAll(filepath.Join(dir, "messages"), 0o700); err != nil {
			t.Fatal(err)
		}
		meta := `{"source":"` + source + `","kind":"dm","name":"Synthetic ` + id + `","messages":1,"last_at":"` + day + `T09:00:00Z"}`
		if err := os.WriteFile(filepath.Join(dir, "meta.json"), []byte(meta), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "messages", day+".md"), []byte("- 09:00 Keeper: "+line+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mkChat("bakery-secret-thread-99", "bakery", "2025-05-10", "Apricot jam jars cooled on the shelf")
	mkChat("orchard-secret-thread-88", "orchard", "2025-05-11", "Plum baskets stacked by the gate")

	fx, err := kbsrc.LoadFixture(root)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := curate.Defaults()
	cfg.HistoryLane.Enabled = true
	cfg.HistoryLane.Mode = curate.HistoryModeShadow
	cfg.HistoryLane.HistoryHorizon = "2026-03-01"
	cfg.HistoryLane.Windows = []string{"00:00-23:59"}
	pinned := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)

	a := newApp()
	a.c = &curate.Curator{Src: fx, St: st, Cfg: cfg, Loc: time.UTC, Now: func() time.Time { return pinned }}
	t.Cleanup(a.Close)

	fake := &wiringFakeCaller{}
	done := make(chan struct{})
	a.histSeams = &historyRunSeams{
		Caller:       fake,
		Sink:         &wiringRecordingSink{},
		Now:          func() time.Time { return pinned },
		MemorySample: func() int64 { return 12 },
		AfterRound: func(_ *history.ExecReport, _ error) {
			close(done)
		},
	}

	var logBuf bytes.Buffer
	prevOut := log.Writer()
	log.SetOutput(&logBuf)
	restored := false
	restoreLog := func() {
		if !restored {
			log.SetOutput(prevOut)
			restored = true
		}
	}
	t.Cleanup(restoreLog)

	a.histMu.Lock()
	a.histRunning = true
	a.histMu.Unlock()
	a.runHistoryRound(t.Context(), "2026-12-05")
	<-done
	restoreLog()

	var discoverLines []string
	for _, line := range strings.Split(logBuf.String(), "\n") {
		if strings.Contains(line, "enkeep-memory history: discover done ") {
			discoverLines = append(discoverLines, line)
		}
	}
	if len(discoverLines) != 1 {
		t.Fatalf("expected exactly 1 discovery summary log line, got %d; full log:\n%s", len(discoverLines), logBuf.String())
	}
	line := discoverLines[0]
	wantSub := "by_source=[bakery:checked=1/enq=1/trunc=0,orchard:checked=1/enq=1/trunc=0]"
	if !strings.Contains(line, wantSub) {
		t.Fatalf("discovery summary line = %q, missing %q", line, wantSub)
	}
	for _, forbidden := range []string{"bakery-secret-thread-99", "orchard-secret-thread-88", "Apricot jam", "Plum baskets"} {
		if strings.Contains(line, forbidden) {
			t.Fatalf("discovery summary line leaked %q: %q", forbidden, line)
		}
	}
}

func synthHistoryProjection() *history.UnitProjection {
	return &history.UnitProjection{Entries: []*entry.Entry{{
		ID:     "h3-synthetic-checkpoint",
		Facet:  entry.World,
		Text:   "A synthetic checkpoint observation.",
		Origin: entry.Behavior,
		Evidence: []entry.Evidence{{
			Ref: "chats/synthetic",
			Day: "2025-06-15",
			Era: entry.EraHistory,
		}},
	}}}
}

func TestHistoryStateSinkBatchesSaveAndReplayIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	st1, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	a1 := &app{c: &curate.Curator{St: st1}}
	publishes := 0
	sink1 := &historyStateSink{a: a1, publish: func() { publishes++ }}
	p := synthHistoryProjection()
	if err := sink1.CommitHistoryUnit(context.Background(), p, history.ModePilot); err != nil {
		t.Fatal(err)
	}
	if err := sink1.CommitHistoryUnit(context.Background(), p, history.ModePilot); err != nil {
		t.Fatal(err)
	}
	if publishes != 0 {
		t.Fatalf("publish calls before checkpoint = %d, want 0", publishes)
	}
	if got := st1.StateSaveCount(); got != 0 {
		t.Fatalf("state saves after two units = %d, want 0", got)
	}
	if sink1.PendingHistoryBytes() <= 0 {
		t.Fatal("pending byte accounting did not record the staged entry")
	}

	// Another lane saves first. The history flush must observe that generation and avoid
	// a second full write.
	st1.Lock()
	if err := st1.Save(); err != nil {
		st1.Unlock()
		t.Fatal(err)
	}
	st1.Unlock()
	gen := st1.StateSaveCount()
	saved, err := sink1.FlushHistory()
	if err != nil || saved {
		t.Fatalf("FlushHistory after external save = saved=%v err=%v, want false/nil", saved, err)
	}
	if got := st1.StateSaveCount(); got != gen {
		t.Fatalf("history flush added a save: count %d -> %d", gen, got)
	}
	if publishes != 1 {
		t.Fatalf("publish calls after one checkpoint = %d, want 1", publishes)
	}
	_ = st1.Close()

	// Simulate an unacked unit replayed after a process restart: the saved entry is loaded
	// and the same deterministic projection is applied again. It replaces rather than
	// appends, so neither entries nor evidence rows duplicate.
	st2, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	if len(st2.S.Entries) != 1 {
		t.Fatalf("reopened entries = %d, want 1", len(st2.S.Entries))
	}
	a2 := &app{c: &curate.Curator{St: st2}}
	sink2 := &historyStateSink{a: a2}
	if err := sink2.CommitHistoryUnit(context.Background(), p, history.ModePilot); err != nil {
		t.Fatal(err)
	}
	e := st2.S.Entries["h3-synthetic-checkpoint"]
	if e == nil || len(e.Evidence) != 1 {
		t.Fatalf("replayed entry = %+v, want exactly one evidence row", e)
	}
	if len(st2.S.Entries) != 1 {
		t.Fatalf("replay duplicated entries: %d", len(st2.S.Entries))
	}
	if _, err := sink2.FlushHistory(); err != nil {
		t.Fatal(err)
	}
}

func TestHistoryStateSinkPublishSurvivesExternalSaveAndEmptyCommit(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	a := &app{c: &curate.Curator{St: st}}
	publishes := 0
	sink := &historyStateSink{a: a, publish: func() { publishes++ }}
	if err := sink.CommitHistoryUnit(context.Background(), synthHistoryProjection(), history.ModePilot); err != nil {
		t.Fatal(err)
	}

	// Another lane saves without publishing. The next history unit has no entries.
	st.Lock()
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()
	if err := sink.CommitHistoryUnit(context.Background(), &history.UnitProjection{}, history.ModePilot); err != nil {
		t.Fatal(err)
	}
	if sink.PendingHistoryBytes() != 0 || !sink.NeedsHistoryPublish() {
		t.Fatalf("bytes/publish-needed = %d/%v, want 0/true", sink.PendingHistoryBytes(), sink.NeedsHistoryPublish())
	}
	if _, err := sink.FlushHistory(); err != nil {
		t.Fatal(err)
	}
	if publishes != 1 || sink.NeedsHistoryPublish() {
		t.Fatalf("publishes/needed after flush = %d/%v, want 1/false", publishes, sink.NeedsHistoryPublish())
	}
}

func TestAppCloseDrainsHistoryRoundCheckpoint(t *testing.T) {
	a, st := newQueuedH2App(t, curate.HistoryModeActive)
	pinned := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	fake := &wiringFakeCaller{}
	roundDone := make(chan struct{})
	var roundOnce sync.Once
	seams := wiringSeams(fake, nil, pinned)
	seams.AfterRound = func(_ *history.ExecReport, err error) {
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("scheduled round error: %v", err)
		}
		roundOnce.Do(func() { close(roundDone) })
	}
	a.histSeams = seams
	a.shutdownWait = 15 * time.Second
	a.shutdownRunWait = 10 * time.Second

	flushStarted := make(chan struct{})
	releaseFlush := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseFlush) }) }
	defer release()
	var flushCalls atomic.Int32
	sink := &historyStateSink{a: a}
	sink.beforeFlush = func() {
		if flushCalls.Add(1) == 1 {
			close(flushStarted)
			<-releaseFlush
		}
	}
	a.histMu.Lock()
	a.histSink = sink
	a.histLastDiscover = time.Now()
	a.histMu.Unlock()

	runCtx, cancelRun := context.WithCancel(context.Background())
	defer cancelRun()
	a.mu.Lock()
	a.runCancel = cancelRun
	a.mu.Unlock()

	a.maybeRunHistory(runCtx)
	select {
	case <-flushStarted:
	case <-time.After(20 * time.Second):
		t.Fatal("history round did not reach its final checkpoint")
	}

	closeDone := make(chan struct{})
	go func() {
		a.Close()
		close(closeDone)
	}()
	closedFlag := false
	deadline := time.Now().Add(5 * time.Second)
	for !closedFlag && time.Now().Before(deadline) {
		a.histMu.Lock()
		closedFlag = a.histClosed
		a.histMu.Unlock()
		if !closedFlag {
			time.Sleep(5 * time.Millisecond)
		}
	}
	if !closedFlag {
		release()
		<-closeDone
		t.Fatal("Close did not mark history shutdown closed")
	}

	earlyClose := false
	select {
	case <-closeDone:
		earlyClose = true
	case <-time.After(150 * time.Millisecond):
	}
	if earlyClose {
		release()
		a.histWG.Wait()
		<-closeDone
		t.Fatal("app.Close returned before the history round finished its checkpoint")
	}
	release()
	select {
	case <-closeDone:
	case <-time.After(20 * time.Second):
		t.Fatal("app.Close did not finish after releasing the history checkpoint")
	}
	select {
	case <-roundDone:
	default:
		t.Fatal("history round had not completed when Close returned")
	}
	if st.StateSaveCount() == 0 {
		t.Fatal("history checkpoint was not saved during shutdown drain")
	}

	hs, err := history.Open(st.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if pending, perr := hs.TypedQueue().PendingCount(); perr != nil || pending != 0 {
		t.Fatalf("pending after shutdown drain = %d, err=%v; want 0", pending, perr)
	}
	reopened, err := store.Open(st.Dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	historyEntries := 0
	for _, e := range reopened.S.Entries {
		if strings.HasPrefix(e.ID, "h3-") {
			historyEntries++
		}
	}
	if historyEntries == 0 {
		t.Fatal("reopened state has no persisted history entries")
	}
}

func TestHistoryStateSinkSaveFailureRetainsPendingAndRetries(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	a := &app{c: &curate.Curator{St: st}}
	sink := &historyStateSink{a: a}
	if err := sink.CommitHistoryUnit(context.Background(), synthHistoryProjection(), history.ModePilot); err != nil {
		t.Fatal(err)
	}
	// A directory at the state.json path makes the atomic rename fail deterministically.
	blocked := filepath.Join(dir, "state.json")
	if err := os.Mkdir(blocked, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := sink.FlushHistory(); err == nil {
		t.Fatal("expected the synthetic checkpoint write failure")
	}
	if sink.PendingHistoryBytes() <= 0 {
		t.Fatal("failed save discarded staged byte accounting")
	}
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	saved, err := sink.FlushHistory()
	if err != nil || !saved {
		t.Fatalf("retry flush = saved=%v err=%v, want true/nil", saved, err)
	}
	if sink.PendingHistoryBytes() != 0 {
		t.Fatalf("pending bytes after successful retry = %d, want 0", sink.PendingHistoryBytes())
	}
	if st.StateSaveCount() == 0 {
		t.Fatal("successful retry did not increment the state save count")
	}
}

// TestRunHistoryExecutePassesSourcesToExecutor verifies the production wiring
// copies history_lane.sources into ExecConfig: a queued backlog from other
// sources is neither read for planning nor extracted/committed/acked.
func TestRunHistoryExecutePassesSourcesToExecutor(t *testing.T) {
	a, st := newQueuedH2App(t, curate.HistoryModePilot)
	a.c.UpdateConfig(func(cf *curate.Config) {
		cf.HistoryLane.PilotMonths = []string{"2025-06"}
		cf.HistoryLane.Sources = []string{" SYNTH-IM "}
	})
	hs, err := history.Open(st.Dir)
	if err != nil {
		t.Fatal(err)
	}
	q := hs.TypedQueue()
	for _, item := range []history.QueueItem{
		{
			Chat: "h2-other-source", Day: "2025-06-16", Fingerprint: "fp-wiring-other",
			Era: history.EraHistory, Source: "other-source", Batch: "wiring-test",
			EnqueuedAt: "2026-12-01T00:02:00Z", Kind: history.QueueKindEnqueued,
		},
		{
			Chat: "h2-empty-source", Day: "2025-06-17", Fingerprint: "fp-wiring-empty",
			Era: history.EraHistory, Source: "", Batch: "wiring-test",
			EnqueuedAt: "2026-12-01T00:03:00Z", Kind: history.QueueKindEnqueued,
		},
	} {
		if _, err := q.EnqueueIfNew(item); err != nil {
			t.Fatalf("enqueue %s: %v", item.Chat, err)
		}
	}

	fake := &wiringFakeCaller{}
	sink := &wiringRecordingSink{}
	pinned := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	a.histSeams = wiringSeams(fake, sink, pinned)
	rep, err := a.RunHistoryExecute(t.Context())
	if err != nil {
		t.Fatalf("RunHistoryExecute: %v", err)
	}
	if rep.BaselineHistoryItems != 3 || rep.ExcludedBySource != 2 {
		t.Fatalf("baseline/excluded = %d/%d, want 3/2", rep.BaselineHistoryItems, rep.ExcludedBySource)
	}
	if rep.ModelCalls != 1 || fake.calls.Load() != 1 || rep.Committed != 1 || rep.Acked != 1 {
		t.Fatalf("allowed unit not processed once: report=%+v caller=%d", rep, fake.calls.Load())
	}
	if commits, _ := sink.snapshot(); len(commits) != 1 {
		t.Fatalf("sink commits = %d, want only the allowed unit", len(commits))
	}
	pending, err := q.Pending()
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 2 {
		t.Fatalf("pending = %d, want the two source-excluded items", len(pending))
	}
	for _, item := range pending {
		if item.Chat == "h2-open-dm" {
			t.Fatal("allowed item was not acknowledged")
		}
		if item.Source != "other-source" && item.Source != "" {
			t.Fatalf("unexpected pending item source %q", item.Source)
		}
	}
	counts, err := q.EventCounts()
	if err != nil {
		t.Fatal(err)
	}
	if counts.AckedEvents != 1 || counts.SkippedEvents != 0 {
		t.Fatalf("queue terminal events acked/skipped = %d/%d, want 1/0", counts.AckedEvents, counts.SkippedEvents)
	}
	last, err := history.ReadLastRound(st.Dir)
	if err != nil {
		t.Fatalf("read last-round: %v", err)
	}
	if last.ExcludedBySource != 2 || last.Committed != 1 || last.ModelCalls != 1 {
		t.Fatalf("last-round summary = %+v", last)
	}
}
