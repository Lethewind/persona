package main

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func seedV3AppForSplitMigration(t *testing.T) (*app, *store.Store) {
	t.Helper()
	a, st := newH2TestApp(t, true, nil)
	a.c.Live = &curate.Live{}
	a.c.OnPublish = a.onPublish
	st.Lock()
	for i := 1; i <= 8; i++ {
		st.PutNewEntry(&entry.Entry{
			ID:     "mig-entry-" + string(rune('a'+i-1)),
			Facet:  entry.Workflow,
			Grain:  entry.Action,
			Text:   "synthetic migration habit",
			Status: entry.Stable,
			Origin: entry.Behavior,
			First:  "2026-11-01",
			Last:   "2026-11-10",
			Count:  2,
			Evidence: []entry.Evidence{{
				Source: entry.SrcChat,
				Ref:    "chats/synth-mig",
				Day:    "2026-11-10",
				N:      i,
				Who:    entry.WhoSelf,
				Quote:  "synthetic migration quote",
			}},
		})
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatalf("Save v3 seed: %v", err)
	}
	st.Unlock()
	return a, st
}

// TestStateSplitMigrationDrainsPublishBeforeMemguardConverge verifies P3:
// startStateSplitMigration waits for the prior generation runPublishWorker to exit
// after a.c.Publish() and before defer convergeMemguardAfterStartup(), without holding st.Lock().
func TestStateSplitMigrationDrainsPublishBeforeMemguardConverge(t *testing.T) {
	t.Setenv("ENKEEP_STATE_SPLIT", "force")
	a, st := seedV3AppForSplitMigration(t)

	hookEntered := make(chan struct{})
	hookRelease := make(chan struct{})
	var hookCalls atomic.Int32
	var hookFinished atomic.Bool

	a.onPublishRefreshHook = func(_ *store.State) {
		if hookCalls.Add(1) == 1 {
			close(hookEntered)
			<-hookRelease
			hookFinished.Store(true)
		}
	}

	a.startStateSplitMigration(context.Background(), st, st.Dir)

	select {
	case <-hookEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for migration Publish refresh worker to start")
	}

	// While runPublishWorker is blocked inside hook, st.Lock() must NOT be held by startStateSplitMigration.
	lockOK := make(chan struct{})
	go func() {
		st.Lock()
		st.Unlock()
		close(lockOK)
	}()
	select {
	case <-lockOK:
	case <-time.After(2 * time.Second):
		t.Fatal("st.Lock() blocked while startStateSplitMigration was waiting in drainPublishContext")
	}

	// Migration worker must still be waiting until the publish worker exits.
	waitDone := make(chan struct{})
	go func() {
		a.splitMigWG.Wait()
		close(waitDone)
	}()
	select {
	case <-waitDone:
		t.Fatal("startStateSplitMigration exited before runPublishWorker finished")
	case <-time.After(60 * time.Millisecond):
	}

	close(hookRelease)
	select {
	case <-waitDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for startStateSplitMigration to finish after releasing publish hook")
	}
	if !hookFinished.Load() {
		t.Fatal("expected publish refresh worker to finish before startStateSplitMigration returned")
	}
}

// TestStateSplitMigrationDrainCanceledByCloseNoDeadlock verifies P3 under -race:
// cancelling migCtx / calling Close() while a slow runPublishWorker is in flight cleanly
// unblocks drainPublishContext without deadlock or data race.
func TestStateSplitMigrationDrainCanceledByCloseNoDeadlock(t *testing.T) {
	t.Setenv("ENKEEP_STATE_SPLIT", "force")
	a, st := seedV3AppForSplitMigration(t)

	hookEntered := make(chan struct{})
	hookRelease := make(chan struct{})
	var once sync.Once

	a.onPublishRefreshHook = func(_ *store.State) {
		once.Do(func() {
			close(hookEntered)
			<-hookRelease
		})
	}

	migCtx, cancelMig := context.WithCancel(context.Background())
	a.startStateSplitMigration(migCtx, st, st.Dir)

	select {
	case <-hookEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for publish refresh hook")
	}

	// Cancel migration context while publish worker is still blocked: startStateSplitMigration must return promptly.
	cancelMig()
	migDone := make(chan struct{})
	go func() {
		a.splitMigWG.Wait()
		close(migDone)
	}()
	select {
	case <-migDone:
	case <-time.After(3 * time.Second):
		close(hookRelease)
		t.Fatal("startStateSplitMigration deadlocked when migCtx canceled during drainPublishContext")
	}

	// Now unblock the publish worker and exercise DrainPublish / Close concurrently under -race.
	close(hookRelease)
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = a.drainPublishContext(context.Background())
		}()
	}
	wg.Wait()
	a.Close()
}
