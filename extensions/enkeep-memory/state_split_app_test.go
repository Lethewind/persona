package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/history"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// seedSplitApp saves a few synthetic entries, moves the store to the split layout and publishes, so memory.entries
// has a page to serve.
func seedSplitApp(t *testing.T, a *app, st *store.Store) {
	t.Helper()
	a.c.Live = &curate.Live{}
	a.c.OnPublish = a.onPublish
	st.Lock()
	for i := 1; i <= 6; i++ {
		st.PutNewEntry(&entry.Entry{
			ID:    fmt.Sprintf("entry-%03d", i),
			Facet: entry.Workflow,
			Grain: entry.Action,
			Text:  fmt.Sprintf("synthetic habit %d for proj-001", i),
			Evidence: []entry.Evidence{
				{Source: "S1", Ref: "chat/chat-alpha", Day: "2026-11-01", N: i, Role: "user", Quote: "sample line one"},
				{Source: "S1", Ref: "chat/chat-alpha", Day: "2026-11-02", N: i, Role: "user", Quote: "sample line two"},
			},
		})
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	// The tests run on the split layout: its sidecar writes are the paths under test.
	if rep, err := st.MigrateToSplit(store.SplitMigrateOptions{}); err != nil || !rep.Migrated {
		st.Unlock()
		t.Fatalf("migrate to the split layout: %+v, %v", rep, err)
	}
	a.c.Publish()
	st.Unlock()
	// Let the background publish refresh finish: it invalidates the memory caches once, after which the tests
	// measure what their own events change.
	a.DrainPublish()
}

func memoryPageJSON(t *testing.T, a *app) string {
	t.Helper()
	res, _, err := a.memoryPageCtx(t.Context(), memsrc.Params{Contribution: memorySourceID, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestDirtyRecordingAndHistoryDirty_ZeroStateRewriteAndZeroCacheInvalidation(t *testing.T) {
	a, st := newH2TestApp(t, true, nil)
	seedSplitApp(t, a, st)
	page := memoryPageJSON(t, a)
	gen := a.memCacheGeneration()
	snap := a.c.Live.Snapshot()
	saves := st.StateSaveCount()

	var wg sync.WaitGroup
	for i := range 100 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ev := wire.KBChangedEvent{Kind: "recordings", ID: fmt.Sprintf("rec-%03d", i), What: "minutes_updated"}
			if i%2 == 1 {
				ev = wire.KBChangedEvent{Kind: "chats", ID: fmt.Sprintf("chat-%03d", i), What: "messages"}
			}
			if _, err := a.event(context.Background(), "kb.changed", h2EventRaw(t, ev)); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	a.dirtyWG.Wait()

	if got := st.StateSaveCount(); got != saves {
		t.Fatalf("kb.changed rewrote state.json %d times, want 0", got-saves)
	}
	if got := a.memCacheGeneration(); got != gen {
		t.Fatalf("memory cache generation %d -> %d: kb.changed invalidated memory.entries", gen, got)
	}
	if a.c.Live.Snapshot() != snap {
		t.Fatal("kb.changed published a new snapshot")
	}
	if got := memoryPageJSON(t, a); got != page {
		t.Fatal("memory.entries changed after kb.changed")
	}

	var want []string
	for i := 0; i < 100; i += 2 {
		want = append(want, fmt.Sprintf("rec-%03d", i))
	}
	side := st.DirtyRecordingsSidecar()
	var got []string
	for id, reason := range side {
		if reason != "kb.changed:minutes_updated" {
			t.Fatalf("%s reason = %q", id, reason)
		}
		got = append(got, id)
	}
	sort.Strings(got)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("dirty recordings sidecar = %v, want %v", got, want)
	}
	reloaded, err := readState(filepath.Join(st.Dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range want {
		if reloaded.DirtyRecordings[id] != "kb.changed:minutes_updated" {
			t.Fatalf("%s not durable for the next daily pass: %+v", id, reloaded.DirtyRecordings)
		}
	}
	hs, err := history.Open(st.Dir)
	if err != nil {
		t.Fatal(err)
	}
	merged, err := hs.DirtySet().Merged()
	if err != nil {
		t.Fatal(err)
	}
	if len(merged) != 50 {
		t.Fatalf("history dirty hints = %d, want 50", len(merged))
	}
}

func TestSaveOutsideStoreLock_ConcurrentMemoryEntriesP99(t *testing.T) {
	a, st := toolApp(t)
	seedSplitApp(t, a, st)
	memoryPageJSON(t, a) // warm the page cache

	const delay = 500 * time.Millisecond
	started := make(chan struct{})
	var once sync.Once
	st.SaveWriteHook = func() {
		once.Do(func() { close(started) })
		time.Sleep(delay)
	}
	sink := &historyStateSink{a: a}
	if err := sink.CommitHistoryUnit(context.Background(), synthHistoryProjection(), history.ModePilot); err != nil {
		t.Fatal(err)
	}
	saves := st.StateSaveCount()
	type result struct {
		saved bool
		err   error
		took  time.Duration
	}
	done := make(chan result, 1)
	go func() {
		t0 := time.Now()
		saved, err := sink.FlushHistory()
		done <- result{saved, err, time.Since(t0)}
	}()
	var r result
	received := false
	defer func() {
		// Wait for the flush even when the test stops early, so nothing reads the hook while it is cleared.
		if !received {
			r = <-done
		}
		st.SaveWriteHook = nil
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the checkpoint save never started writing")
	}

	// While the snapshot is written the store lock is free: kb.changed and actions take it at once.
	if !st.TryLock() {
		t.Fatal("store lock held while the checkpoint is written")
	}
	st.Unlock()

	var lat []time.Duration
	deadline := time.Now().Add(delay * 3 / 4)
	for time.Now().Before(deadline) {
		t0 := time.Now()
		if _, _, err := a.memoryPageCtx(t.Context(), memsrc.Params{Contribution: memorySourceID, Limit: 50}); err != nil {
			t.Fatal(err)
		}
		lat = append(lat, time.Since(t0))
	}
	r = <-done
	received = true
	if r.err != nil || !r.saved {
		t.Fatalf("checkpoint flush = saved %v, err %v", r.saved, r.err)
	}
	if r.took < delay {
		t.Fatalf("checkpoint flush took %v, less than the injected write delay", r.took)
	}
	if st.StateSaveCount() <= saves {
		t.Fatal("the checkpoint was not saved")
	}
	if len(lat) < 5 {
		t.Fatalf("only %d memory.entries reads during the save", len(lat))
	}
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	p99 := lat[(len(lat)*99)/100]
	if p99 >= 50*time.Millisecond {
		t.Fatalf("memory.entries P99 during a save = %v, want < 50ms", p99)
	}
	reloaded, err := readState(filepath.Join(st.Dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Entries["h3-synthetic-checkpoint"] == nil {
		t.Fatal("the detached checkpoint save lost the history entry")
	}
}

// TestApplyReruns_ConcurrentWithReleasedLockSaves checks that concurrent applyReruns calls, whose saves release the
// store lock while writing, never trim a request another call has not applied: every queued day reaches the state.
func TestApplyReruns_ConcurrentWithReleasedLockSaves(t *testing.T) {
	a, st := toolApp(t)
	seedSplitApp(t, a, st)
	st.SaveWriteHook = func() { time.Sleep(2 * time.Millisecond) }

	const n = 20
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			day := fmt.Sprintf("2026-01-%02d", i+1)
			a.rerunsMu.Lock()
			q := append(a.readReruns(), queuedRerun{From: day, To: day, Today: "2026-02-01", At: "2026-02-01T00:00:00Z"})
			b, err := json.Marshal(q)
			if err == nil {
				err = os.WriteFile(a.rerunsPath(), b, 0o600)
			}
			a.rerunsMu.Unlock()
			if err != nil {
				t.Error(err)
				return
			}
			a.applyReruns()
		}(i)
	}
	wg.Wait()
	st.SaveWriteHook = nil // every applyReruns has returned: no save is in flight

	if _, err := os.Stat(a.rerunsPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s still holds requests after every applyReruns returned (stat err %v)", rerunsFile, err)
	}
	st.Lock()
	queued := slices.Clone(st.S.RerunQueue)
	st.Unlock()
	for i := range n {
		if day := fmt.Sprintf("2026-01-%02d", i+1); !slices.Contains(queued, day) {
			t.Fatalf("rerun request for %s was lost: queue %v", day, queued)
		}
	}
	reloaded, err := readState(filepath.Join(st.Dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.RerunQueue) != len(queued) {
		t.Fatalf("saved rerun queue has %d days, in memory %d", len(reloaded.RerunQueue), len(queued))
	}
}

func seedSingleFileStartupDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Lock()
	for i := 1; i <= 8; i++ {
		st.PutNewEntry(&entry.Entry{
			ID:     fmt.Sprintf("entry-%03d", i),
			Facet:  entry.Workflow,
			Grain:  entry.Action,
			Status: entry.Stable,
			Text:   fmt.Sprintf("synthetic startup habit %d for proj-001", i),
			Evidence: []entry.Evidence{
				{Source: "S1", Ref: "chat/chat-alpha", Day: "2026-11-01", N: i, Role: "user", Quote: "sample quote one"},
				{Source: "S1", Ref: "chat/chat-alpha", Day: "2026-11-02", N: i, Role: "user", Quote: "sample quote two"},
			},
		})
	}
	st.S.DirtyRecordings = map[string]string{"rec-001": "kb.changed:minutes_updated"}
	st.S.Runs = []*store.Run{
		{ID: "run-001", Kind: "daily", Period: "2026-11-02", Started: "2026-11-02T01:00:00Z", Finished: "2026-11-02T01:03:00Z", Report: "# Daily\nsynthetic report\n"},
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		st.Close()
		t.Fatal(err)
	}
	st.Unlock()
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	return dir
}

func testSplitInitParams(dir string) *ext.Init {
	return &ext.Init{
		InitializeParams: wire.InitializeParams{
			Protocol:  ext.Protocol,
			Hub:       wire.HubInfo{Role: wire.HubRoleMember, Locale: "en", Timezone: "UTC"},
			Extension: &wire.ExtensionInfo{ID: "enkeep-memory", DataDir: dir},
			Config:    json.RawMessage(`{"pause_background":true,"resident_bytes":4096}`),
		},
	}
}

func TestInit_AsyncStateSplitMigration_ReadyBeforeMigrateAndDeferredConverge(t *testing.T) {
	t.Setenv("ENKEEP_STATE_SPLIT", "force")
	dir := seedSingleFileStartupDir(t)

	a := newApp()
	a.source = &kbsrc.Fixture{}

	var orderMu sync.Mutex
	var events []string
	record := func(ev string) {
		orderMu.Lock()
		events = append(events, ev)
		orderMu.Unlock()
	}

	var convergeCalls atomic.Int32
	a.convergeAfterStartupFn = func() {
		convergeCalls.Add(1)
		record("converge")
	}

	migEntered := make(chan struct{})
	releaseMig := make(chan struct{})
	a.stateSplitMigrateOpts = func() store.SplitMigrateOptions {
		return store.SplitMigrateOptions{
			AfterSidecarsHook: func() error {
				record("migration_entered")
				close(migEntered)
				<-releaseMig
				record("migration_released")
				return nil
			},
		}
	}

	initDone := make(chan error, 1)
	go func() {
		_, err := a.init(context.Background(), testSplitInitParams(dir), nil)
		record("init_returned")
		initDone <- err
	}()

	// init() must return immediately even while background migration is blocked inside AfterSidecarsHook.
	select {
	case err := <-initDone:
		if err != nil {
			t.Fatalf("a.init: %v", err)
		}
	case <-time.After(5 * time.Second):
		close(releaseMig)
		t.Fatal("a.init blocked on split migration")
	}
	t.Cleanup(a.Stop)

	select {
	case <-migEntered:
	case <-time.After(5 * time.Second):
		close(releaseMig)
		t.Fatal("background split migration did not start")
	}

	if got := convergeCalls.Load(); got != 0 {
		close(releaseMig)
		t.Fatalf("ConvergeAfterStartup called %d times before migration completed, want 0", got)
	}

	// Read-only memory.entries RPC must remain lock-free and never deadlock while migration holds st.Lock().
	if _, _, err := a.memoryPageCtx(t.Context(), memsrc.Params{Contribution: memorySourceID, Limit: 50}); err != nil {
		close(releaseMig)
		t.Fatalf("read-only memory.entries during async split migration failed: %v", err)
	}

	close(releaseMig)
	a.waitStateSplitMigration()

	if !a.c.St.SplitActive() {
		t.Fatal("store is not split after async migration finished")
	}
	if got := convergeCalls.Load(); got != 1 {
		t.Fatalf("ConvergeAfterStartup called %d times after migration finished, want 1", got)
	}

	orderMu.Lock()
	gotEvents := slices.Clone(events)
	orderMu.Unlock()
	relIdx := slices.Index(gotEvents, "migration_released")
	convIdx := slices.Index(gotEvents, "converge")
	if relIdx < 0 || convIdx < 0 || convIdx <= relIdx {
		t.Fatalf("expected converge strictly after migration_released, got events=%v", gotEvents)
	}
}

func TestInit_AsyncStateSplitMigration_ConvergesOnFailureFallback(t *testing.T) {
	t.Setenv("ENKEEP_STATE_SPLIT", "force")
	dir := seedSingleFileStartupDir(t)

	a := newApp()
	a.source = &kbsrc.Fixture{}
	var convergeCalls atomic.Int32
	a.convergeAfterStartupFn = func() {
		convergeCalls.Add(1)
	}
	a.stateSplitMigrateOpts = func() store.SplitMigrateOptions {
		return store.SplitMigrateOptions{
			AfterSidecarsHook: func() error {
				return errors.New("synthetic migration failure")
			},
		}
	}

	if _, err := a.init(context.Background(), testSplitInitParams(dir), nil); err != nil {
		t.Fatalf("a.init: %v", err)
	}
	t.Cleanup(a.Stop)
	a.waitStateSplitMigration()

	if a.c.St.SplitActive() {
		t.Fatal("failed migration left store split")
	}
	if got := convergeCalls.Load(); got != 1 {
		t.Fatalf("ConvergeAfterStartup called %d times after migration fallback, want 1", got)
	}
}

func TestInit_AsyncStateSplitMigration_StopCancelsWithoutRace(t *testing.T) {
	t.Setenv("ENKEEP_STATE_SPLIT", "force")
	dir := seedSingleFileStartupDir(t)
	stateBefore, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}

	a := newApp()
	a.source = &kbsrc.Fixture{}
	var convergeCalls atomic.Int32
	a.convergeAfterStartupFn = func() {
		convergeCalls.Add(1)
	}
	migEntered := make(chan struct{})
	releaseHook := make(chan struct{})
	a.stateSplitMigrateOpts = func() store.SplitMigrateOptions {
		return store.SplitMigrateOptions{
			AfterSidecarsHook: func() error {
				close(migEntered)
				<-releaseHook
				return nil
			},
		}
	}

	if _, err := a.init(context.Background(), testSplitInitParams(dir), nil); err != nil {
		t.Fatalf("a.init: %v", err)
	}
	select {
	case <-migEntered:
	case <-time.After(5 * time.Second):
		close(releaseHook)
		a.Stop()
		t.Fatal("background split migration did not enter")
	}

	// Start Stop() while migration is in flight; once Close() has cancelled the migration context,
	// release the hook and verify clean abort, zero race, intact state.json, and ConvergeAfterStartup.
	stopDone := make(chan struct{})
	go func() {
		a.Stop()
		close(stopDone)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		a.splitMigMu.Lock()
		closed := a.splitMigClosed
		a.splitMigMu.Unlock()
		if closed {
			break
		}
		time.Sleep(time.Millisecond)
	}
	close(releaseHook)

	select {
	case <-stopDone:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop() timed out waiting for cancelled split migration")
	}
	if a.c.St.SplitActive() {
		t.Fatal("cancelled migration left store split")
	}
	stateAfter, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(stateBefore, stateAfter) {
		t.Fatal("cancelled migration modified state.json")
	}
	for _, f := range []string{".split-pending-state.json", store.SplitManifestName} {
		if _, serr := os.Stat(filepath.Join(dir, f)); serr == nil {
			t.Fatalf("cancelled migration left %s behind", f)
		}
	}
	if got := convergeCalls.Load(); got != 1 {
		t.Fatalf("ConvergeAfterStartup called %d times on Stop(), want 1", got)
	}
}

func TestInit_NoMigrationNeeded_ConvergesSynchronously(t *testing.T) {
	for _, tc := range []struct {
		name     string
		envMode  string
		readOnly bool
	}{
		{name: "disabled_by_env", envMode: "off"},
		{name: "below_threshold", envMode: ""},
		{name: "readonly", envMode: "force", readOnly: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ENKEEP_STATE_SPLIT", tc.envMode)
			dir := seedSingleFileStartupDir(t)
			a := newApp()
			a.readOnly = tc.readOnly
			a.source = &kbsrc.Fixture{}
			var convergeCalls atomic.Int32
			a.convergeAfterStartupFn = func() {
				convergeCalls.Add(1)
			}
			if _, err := a.init(context.Background(), testSplitInitParams(dir), nil); err != nil {
				t.Fatalf("a.init: %v", err)
			}
			t.Cleanup(a.Stop)
			if got := convergeCalls.Load(); got != 1 {
				t.Fatalf("ConvergeAfterStartup = %d right after init (%s), want 1", got, tc.name)
			}
			if a.c.St.SplitActive() {
				t.Fatalf("store unexpectedly migrated for case %s", tc.name)
			}
		})
	}

	t.Run("already_split", func(t *testing.T) {
		t.Setenv("ENKEEP_STATE_SPLIT", "force")
		dir := seedSingleFileStartupDir(t)
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		st.Lock()
		if _, err := st.MigrateToSplit(store.SplitMigrateOptions{}); err != nil {
			st.Unlock()
			st.Close()
			t.Fatal(err)
		}
		st.Unlock()
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}

		a := newApp()
		a.source = &kbsrc.Fixture{}
		var convergeCalls atomic.Int32
		a.convergeAfterStartupFn = func() {
			convergeCalls.Add(1)
		}
		if _, err := a.init(context.Background(), testSplitInitParams(dir), nil); err != nil {
			t.Fatalf("a.init: %v", err)
		}
		t.Cleanup(a.Stop)
		if got := convergeCalls.Load(); got != 1 {
			t.Fatalf("ConvergeAfterStartup = %d right after init (already_split), want 1", got)
		}
		if !a.c.St.SplitActive() {
			t.Fatal("already-split store did not open as split")
		}
	})
}

func TestInit_AsyncStateSplitMigration_CrashLeftoversIdempotent(t *testing.T) {
	t.Setenv("ENKEEP_STATE_SPLIT", "force")
	dir := seedSingleFileStartupDir(t)

	stateRaw, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	// Seed interrupted-migration leftovers from a prior crash before swap.
	if err := os.WriteFile(filepath.Join(dir, ".split-pending-state.json"), []byte(`{"partial":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, store.SplitManifestName), []byte(`{"schema_version":3}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, store.EvidenceDirName), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, store.EvidenceDirName, "hot-evidence-gen-2.jsonl"), []byte("stale\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, store.LedgerDirName), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, store.LedgerDirName, "orphan.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	matchBak := filepath.Join(dir, "state.json.bak-pre-split-20261102T010000Z")
	staleBak := filepath.Join(dir, "state.json.bak-pre-split-20261101T010000Z")
	if err := os.WriteFile(matchBak, stateRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staleBak, []byte(`{"old":true}`), 0o600); err != nil {
		t.Fatal(err)
	}

	a := newApp()
	a.source = &kbsrc.Fixture{}
	var convergeCalls atomic.Int32
	a.convergeAfterStartupFn = func() { convergeCalls.Add(1) }

	if _, err := a.init(context.Background(), testSplitInitParams(dir), nil); err != nil {
		t.Fatalf("a.init: %v", err)
	}
	t.Cleanup(a.Stop)
	a.waitStateSplitMigration()

	if !a.c.St.SplitActive() {
		t.Fatal("store did not migrate cleanly after crash leftovers")
	}
	if got := convergeCalls.Load(); got != 1 {
		t.Fatalf("ConvergeAfterStartup = %d, want 1", got)
	}
	baks, err := filepath.Glob(filepath.Join(dir, "state.json.bak-pre-split-*"))
	if err != nil || len(baks) != 1 || baks[0] != matchBak {
		t.Fatalf("pre-split backups = %v, want single reused %s", baks, matchBak)
	}
	if _, err := os.Stat(filepath.Join(dir, store.EvidenceDirName, "hot-evidence-gen-2.jsonl")); err == nil {
		t.Fatal("stale evidence generation was not cleaned")
	}
	if _, err := os.Stat(filepath.Join(dir, store.LedgerDirName, "orphan.json")); err == nil {
		t.Fatal("orphan ledger file was not cleaned")
	}
}
