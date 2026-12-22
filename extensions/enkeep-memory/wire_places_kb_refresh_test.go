package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/convsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestWirePlacesKBBackoffScheduleAndTimeouts(t *testing.T) {
	if wirePlacesKBRefreshTimeout != 90*time.Second {
		t.Fatalf("wirePlacesKBRefreshTimeout = %s, want 90s", wirePlacesKBRefreshTimeout)
	}
	if wirePlacesRefreshTimeout != 30*time.Second {
		t.Fatalf("wirePlacesRefreshTimeout = %s, want 30s", wirePlacesRefreshTimeout)
	}
	if wirePlacesKBDebounce != 2*time.Second {
		t.Fatalf("wirePlacesKBDebounce = %s, want 2s", wirePlacesKBDebounce)
	}
	if wirePlacesKBDebounceMaxWait != 10*time.Second {
		t.Fatalf("wirePlacesKBDebounceMaxWait = %s, want 10s", wirePlacesKBDebounceMaxWait)
	}
	want := []time.Duration{15 * time.Second, 30 * time.Second, 60 * time.Second, 5 * time.Minute, 5 * time.Minute}
	for i, w := range want {
		if got := wirePlacesKBBackoff(i+1, 0, 0); got != w {
			t.Fatalf("wirePlacesKBBackoff(%d) = %s, want %s", i+1, got, w)
		}
	}
}

func TestWirePlacesKBRefresh_TimeoutBudgetDebounceBackoffAndCloseWake(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	a := newApp()
	a.pubDebounce = -1
	a.setHubCapabilities([]string{wire.HubCapabilityMemoryApplicability, wire.HubCapabilityMemoryApplicabilityReincluded})
	t.Cleanup(a.Close)

	var logMu sync.Mutex
	var logs []string
	cfg := curate.Defaults()
	cfg.WireApplicability = true
	a.c = &curate.Curator{
		St:   st,
		Cfg:  cfg,
		Loc:  time.UTC,
		Live: &curate.Live{},
		Lang: "en",
		Logf: func(f string, args ...any) {
			logMu.Lock()
			logs = append(logs, fmt.Sprintf(f, args...))
			logMu.Unlock()
		},
	}
	a.c.OnPublish = a.onPublish

	st.Lock()
	a.openWirePlaces(st.Dir, st.S)
	a.c.Publish()
	st.Unlock()
	a.DrainPublish()

	// Verify KB and conversation refreshes receive independent deadline budgets.
	var kbRemaining, convRemaining time.Duration
	var fetchCalls atomic.Int32
	a.wirePlaces.mu.Lock()
	a.wirePlaces.lastRefresh = time.Now().UTC()
	a.wirePlaces.kbDebounce = 60 * time.Millisecond
	a.wirePlaces.kbBackoffBase = 5 * time.Second
	a.wirePlaces.kbBackoffMax = 30 * time.Second
	a.wirePlaces.kbTimeout = 120 * time.Millisecond
	a.wirePlaces.convTimeout = 40 * time.Millisecond
	a.wirePlaces.fetchProjects = func(ctx context.Context) ([]entry.KBProject, error) {
		n := fetchCalls.Add(1)
		if dl, ok := ctx.Deadline(); ok {
			kbRemaining = time.Until(dl)
		}
		if n == 1 {
			return []entry.KBProject{{ID: "proj-alpha", Name: "Alpha"}}, nil
		}
		if n == 2 {
			return []entry.KBProject{{ID: "proj-alpha", Name: "Alpha"}, {ID: "proj-beta", Name: "Beta"}}, nil
		}
		// Third call blocks until its KB timeout expires.
		<-ctx.Done()
		return nil, ctx.Err()
	}
	a.wirePlaces.fetchConvs = func(ctx context.Context) ([]convsrc.ConversationPlace, error) {
		if dl, ok := ctx.Deadline(); ok {
			convRemaining = time.Until(dl)
		}
		return nil, nil
	}
	a.wirePlaces.mu.Unlock()

	// Call 1 (leading edge): runs immediately.
	payload, _ := json.Marshal(wire.KBChangedEvent{Kind: "projects", ID: "proj-alpha", What: "dirs"})
	if _, err := a.event(context.Background(), "kb.changed", payload); err != nil {
		t.Fatal(err)
	}
	a.drainWirePlaces()
	if fetchCalls.Load() != 1 {
		t.Fatalf("after first kb.changed fetchCalls = %d, want 1", fetchCalls.Load())
	}
	if kbRemaining < 60*time.Millisecond {
		t.Fatalf("KB context did not receive independent kbTimeout budget: remaining=%s", kbRemaining)
	}

	// Conversation refresh uses its own convTimeout budget.
	a.scheduleWirePlacesRefresh("test-convs", false)
	a.drainWirePlaces()
	if convRemaining <= 0 || convRemaining > 60*time.Millisecond {
		t.Fatalf("conversation context did not receive independent convTimeout budget: remaining=%s", convRemaining)
	}

	// Burst of 5 kb.changed events within the 60ms debounce window coalesces into a single Call 2.
	for i := 0; i < 5; i++ {
		if _, err := a.event(context.Background(), "kb.changed", payload); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	a.drainWirePlaces()
	if got := fetchCalls.Load(); got != 2 {
		t.Fatalf("burst debounce fetchCalls = %d, want 2 (coalesced into 1 follow-up)", got)
	}

	// Wait past debounce window, then trigger Call 3 which times out and must log wire_places timeout + backoff.
	time.Sleep(80 * time.Millisecond)
	if _, err := a.event(context.Background(), "kb.changed", payload); err != nil {
		t.Fatal(err)
	}
	a.drainWirePlaces()
	if got := fetchCalls.Load(); got != 3 {
		t.Fatalf("timeout test fetchCalls = %d, want 3", got)
	}

	logMu.Lock()
	joined := strings.Join(logs, "\n")
	logMu.Unlock()
	if !strings.Contains(joined, "wire_places: KB project refresh timed out after") || !strings.Contains(joined, "next retry backoff 5s") {
		t.Fatalf("expected explicit wire_places timeout+backoff log, got:\n%s", joined)
	}
	if strings.Contains(joined, "exits:") {
		t.Fatalf("wire_places timeout must not log under exits: prefix:\n%s", joined)
	}

	// Schedule another kb.changed during the 5s backoff window, then Close() must wake and exit promptly (< 500ms).
	if _, err := a.event(context.Background(), "kb.changed", payload); err != nil {
		t.Fatal(err)
	}
	closeStart := time.Now()
	a.Close()
	if elapsed := time.Since(closeStart); elapsed > 500*time.Millisecond {
		t.Fatalf("Close() waited on KB backoff timer: elapsed=%s", elapsed)
	}
}

func TestWirePlacesKBDebounceMaxWaitPreventsStarvation(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	a := newApp()
	a.pubDebounce = -1
	a.setHubCapabilities([]string{wire.HubCapabilityMemoryApplicability, wire.HubCapabilityMemoryApplicabilityReincluded})
	t.Cleanup(a.Close)

	cfg := curate.Defaults()
	cfg.WireApplicability = true
	a.c = &curate.Curator{St: st, Cfg: cfg, Loc: time.UTC, Live: &curate.Live{}, Lang: "en"}
	a.c.OnPublish = a.onPublish
	st.Lock()
	a.openWirePlaces(st.Dir, st.S)
	a.c.Publish()
	st.Unlock()
	a.DrainPublish()

	var calls atomic.Int32
	a.wirePlaces.mu.Lock()
	a.wirePlaces.lastRefresh = time.Now().UTC()
	a.wirePlaces.kbDebounce = 80 * time.Millisecond
	a.wirePlaces.kbDebounceMaxWait = 140 * time.Millisecond
	a.wirePlaces.fetchProjects = func(context.Context) ([]entry.KBProject, error) {
		calls.Add(1)
		return []entry.KBProject{{ID: "proj-alpha", Name: "Alpha"}}, nil
	}
	a.wirePlaces.mu.Unlock()

	payload, _ := json.Marshal(wire.KBChangedEvent{Kind: "projects", ID: "proj-alpha", What: "dirs"})
	// Leading edge call 1.
	if _, err := a.event(context.Background(), "kb.changed", payload); err != nil {
		t.Fatal(err)
	}
	a.drainWirePlaces()
	if calls.Load() != 1 {
		t.Fatalf("leading edge calls = %d, want 1", calls.Load())
	}

	// Send continuous events every 30ms (< 80ms debounce) for 240ms (> 140ms maxWait):
	// maxWait must force at least one follow-up refresh without starving.
	for i := 0; i < 8; i++ {
		if _, err := a.event(context.Background(), "kb.changed", payload); err != nil {
			t.Fatal(err)
		}
		time.Sleep(30 * time.Millisecond)
	}
	a.drainWirePlaces()
	if got := calls.Load(); got < 2 {
		t.Fatalf("continuous burst starved KB refresh past maxWait: calls=%d, want >= 2", got)
	}
}
