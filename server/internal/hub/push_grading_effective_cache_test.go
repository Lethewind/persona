//go:build !hub_shard || hub_push

package hub

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// gradingCacheStore counts snapshot reads while using the real settings JSON
// decode in readPushGradingSnapshot. Concurrency/cancellation behavior of the
// cache engine itself lives in hub/push/app/cache_test.go.
type gradingCacheStore struct {
	settingsStore
	callsMu sync.Mutex
	calls   int
}

func newGradingCacheStore() *gradingCacheStore {
	return &gradingCacheStore{settingsStore: settingsStore{vals: map[string][]byte{}}}
}

func (s *gradingCacheStore) Settings(ctx context.Context, keys []string) (map[string]json.RawMessage, error) {
	s.callsMu.Lock()
	s.calls++
	s.callsMu.Unlock()
	return s.settingsStore.Settings(ctx, keys)
}

func (s *gradingCacheStore) callCount() int {
	s.callsMu.Lock()
	defer s.callsMu.Unlock()
	return s.calls
}

func prepareGradingCacheStore(t *testing.T, store *gradingCacheStore) {
	t.Helper()
	ctx := context.Background()
	base := parseGradingTestConfig(t, `{"version":1,"enabled":true,"actions":{"P1":"push"}}`, false)
	if err := writePushGradingBase(ctx, store, base); err != nil {
		t.Fatal(err)
	}
	layer := pushGradingLayer{
		Source:    "extension:one",
		Manager:   "manager-a",
		UpdatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		Config:    parseGradingTestConfig(t, `{"version":1,"actions":{"P2":"push"}}`, true),
	}
	if _, err := writePushGradingLayer(ctx, store, layer); err != nil {
		t.Fatal(err)
	}
}

// The root keeps the Store-backed decode and manager adaptation: one snapshot
// read yields the owning manager's layer and the default resolution elsewhere.
func TestPushGradingEffectiveCacheStoreDecodePerManager(t *testing.T) {
	ctx := context.Background()
	store := newGradingCacheStore()
	prepareGradingCacheStore(t, store)
	cache := newPushGradingEffectiveCache(time.Minute, nil)

	for _, tc := range []struct {
		name     string
		manager  string
		wantP2   string
		wantP2By string
	}{
		{name: "owning manager", manager: "manager-a", wantP2: "push", wantP2By: "extension:one"},
		{name: "another manager", manager: "manager-b", wantP2: "silence", wantP2By: "default"},
		{name: "default manager", manager: "", wantP2: "silence", wantP2By: "default"},
		{name: "assistant manager", manager: assistantwire.AssistantID, wantP2: "silence", wantP2By: "default"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := cache.effective(ctx, store, tc.manager)
			if err != nil {
				t.Fatal(err)
			}
			if !got.Enabled || got.Actions.P1 != "push" || got.Actions.P2 != tc.wantP2 || got.By["actions.P2"] != tc.wantP2By {
				t.Fatalf("effective = %+v, want P2=%q by=%q", got, tc.wantP2, tc.wantP2By)
			}
		})
	}
	if calls := store.callCount(); calls != 1 {
		t.Fatalf("Settings calls = %d, want one cached load", calls)
	}
}

// Pusher assembly: a successful owner-switch write goes through the app Switch
// and invalidates the same effective-config cache the Pusher reads through.
func TestPushGradingSetInvalidatesEffectiveCacheThroughPusher(t *testing.T) {
	ctx := context.Background()
	store := newGradingCacheStore()
	prepareGradingCacheStore(t, store)
	p := &Pusher{store: store, now: time.Now, storeTimeout: time.Second, logf: func(string, ...any) {}}
	h := &Hub{push: p}
	p.quiesce = &h.quiesce

	if _, supported, err := p.loadPushGradingSnapshotCached(ctx); err != nil || !supported {
		t.Fatalf("warm snapshot: supported=%v err=%v", supported, err)
	}
	if calls := store.callCount(); calls != 1 {
		t.Fatalf("warm Settings calls = %d, want 1", calls)
	}
	if err := p.setPushGrading(ctx, false); err != nil {
		t.Fatal(err)
	}
	if enabled, explicit := p.pushGradingState(); enabled || !explicit {
		t.Fatalf("switch after Set = (%v, %v), want (false, true)", enabled, explicit)
	}
	if _, supported, err := p.loadPushGradingSnapshotCached(ctx); err != nil || !supported {
		t.Fatalf("reloaded snapshot: supported=%v err=%v", supported, err)
	}
	if calls := store.callCount(); calls != 2 {
		t.Fatalf("Settings calls after switch write = %d, want a forced reload (2)", calls)
	}
}
