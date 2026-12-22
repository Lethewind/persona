package models

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type managedCacheTestHost struct {
	Host
	mu      sync.Mutex
	store   platform.Store
	devices []assistantwire.Device
	pools   map[string]GatewayQuotaPool
	groups  []LauncherGroup
}

func (h *managedCacheTestHost) Store() platform.Store {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.store
}

func (h *managedCacheTestHost) setStore(st platform.Store) {
	h.mu.Lock()
	h.store = st
	h.mu.Unlock()
}

func (h *managedCacheTestHost) DeviceList(context.Context) []assistantwire.Device { return h.devices }
func (h *managedCacheTestHost) WithoutRequestDeviceMemo(ctx context.Context) context.Context {
	return ctx
}
func (h *managedCacheTestHost) DeviceLayer() DeviceLayer { return nil }
func (h *managedCacheTestHost) GatewayPool(_ context.Context, launcher string) (GatewayQuotaPool, bool) {
	p, ok := h.pools[launcher]
	return p, ok
}
func (h *managedCacheTestHost) AdmissionLauncherGroups(context.Context) ([]LauncherGroup, bool) {
	return h.groups, len(h.groups) > 0
}
func (h *managedCacheTestHost) Logf(string, ...any) {}

type blockingManagedStore struct {
	*platformtest.MemStore
	mu               sync.Mutex
	reads            int
	onManaged        func(readNum int)
	onAfterManaged   func(readNum int)
	onAfterExecution func()
}

func (s *blockingManagedStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	var (
		n         int
		afterHook func(int)
	)
	if key == LaunchersManagedKey {
		s.mu.Lock()
		s.reads++
		n = s.reads
		hook := s.onManaged
		afterHook = s.onAfterManaged
		s.mu.Unlock()
		if hook != nil {
			hook(n)
		}
	}
	found, err := s.MemStore.Setting(ctx, key, out)
	if afterHook != nil {
		afterHook(n)
	}
	if key == executionSettingsKey && s.onAfterExecution != nil {
		s.onAfterExecution()
	}
	return found, err
}

func (s *blockingManagedStore) managedReads() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reads
}

func buildLargeManagedLaunchers(totalModels int) []StoredLauncher {
	const numLaunchers = 10
	perLauncher := totalModels / numLaunchers
	rem := totalModels % numLaunchers
	out := make([]StoredLauncher, 0, numLaunchers)
	for i := range numLaunchers {
		count := perLauncher
		if i < rem {
			count++
		}
		models := make([]proto.ProviderModel, count)
		for j := range count {
			models[j] = proto.ProviderModel{
				ID:            fmt.Sprintf("provider-%02d/model-series-variant-%04d", i, j),
				Name:          fmt.Sprintf("Provider %02d Model Series Variant %04d", i, j),
				ContextWindow: 200000,
				Efforts:       []string{"low", "medium", "high"},
			}
		}
		out = append(out, StoredLauncher{
			ManagedLauncher: proto.ManagedLauncher{
				Name:    fmt.Sprintf("gw-%02d", i),
				Kind:    "launcher",
				Agent:   "claude",
				BaseURL: fmt.Sprintf("https://gateway-%02d.example.com/v1", i),
				Model:   models[0].ID,
				Models:  models,
			},
			Share: "all",
		})
	}
	return out
}

func newLargeManagedFixture(tb testing.TB) (*Component, *managedCacheTestHost, *platformtest.MemStore, *settingReadCounter) {
	tb.Helper()
	mem := &platformtest.MemStore{}
	counter := &settingReadCounter{MemStore: mem, reads: map[string]int{}}
	launchers := buildLargeManagedLaunchers(4700)
	if err := mem.PutSetting(context.Background(), LaunchersManagedKey, launchers); err != nil {
		tb.Fatal(err)
	}
	raw, _ := json.Marshal(launchers)
	if len(raw) < 700_000 {
		tb.Fatalf("expected large payload, got %d bytes", len(raw))
	}
	host := &managedCacheTestHost{
		store:   counter,
		devices: []assistantwire.Device{{ID: "box-1", Name: "box-1", Online: true}},
	}
	return New(host), host, mem, counter
}

func TestManagedLaunchersCacheHundredReadsHitStoreOnce(t *testing.T) {
	c, _, _, counter := newLargeManagedFixture(t)
	ctx := context.Background()
	counter.take()

	for range 100 {
		list, known := c.StoredLaunchersKnown(ctx)
		if !known || len(list) != 10 {
			t.Fatalf("StoredLaunchersKnown = (len=%d, known=%v), want (10, true)", len(list), known)
		}
	}
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	sess := proto.Session{
		SessionID: "s-1",
		Launcher:  "gw-07",
		Model:     "provider-07/model-series-variant-0001",
		Status:    proto.StatusDone,
		UpdatedAt: now,
		LastText:  "ok",
	}
	cfg := assistantwire.TriageConfig{}
	for range 100 {
		c.ObserveSessionTurn(ctx, "box-1", sess, "", cfg, now)
	}
	// Unmanaged launcher also hits ZshrcLaunchersLastSeen negative cache without repeated DB scans.
	unmanaged := proto.Session{
		SessionID: "s-2",
		Launcher:  "claude",
		Model:     "claude-sonnet-4-6",
		Status:    proto.StatusDone,
		UpdatedAt: now,
		LastText:  "ok",
	}
	for range 100 {
		c.ObserveSessionTurn(ctx, "box-1", unmanaged, "", cfg, now)
	}

	reads := counter.take()
	if got := reads[LaunchersManagedKey]; got != 1 {
		t.Fatalf("managed reads = %d, want 1 (all reads: %v)", got, reads)
	}
	if got := reads[LaunchersZshrcKey]; got != 1 {
		t.Fatalf("zshrc miss reads = %d, want 1 (all reads: %v)", got, reads)
	}
}

func TestManagedLaunchersCacheRequestMemoFreshAndStable(t *testing.T) {
	t.Run("fresh validation reads the store", func(t *testing.T) {
		c, _, mem, _ := newLargeManagedFixture(t)
		ctx := context.Background()
		if got := c.StoredLaunchers(ctx); len(got) != 10 {
			t.Fatalf("warm snapshot length = %d, want 10", len(got))
		}
		updated := []StoredLauncher{{ManagedLauncher: proto.ManagedLauncher{Name: "fresh-v2"}}}
		if err := mem.PutSetting(ctx, LaunchersManagedKey, updated); err != nil {
			t.Fatal(err)
		}
		got, known := c.StoredLaunchersKnown(c.freshModelRead(ctx))
		if !known || len(got) != 1 || got[0].Name != "fresh-v2" {
			t.Fatalf("fresh validation snapshot length=%d first=%q known=%v, want the externally written v2", len(got), got[0].Name, known)
		}
	})

	t.Run("one request keeps one snapshot", func(t *testing.T) {
		c, _, _, _ := newLargeManagedFixture(t)
		ctx := context.Background()
		requestCtx := c.freshModelRead(ctx)
		before, known := c.StoredLaunchersKnown(requestCtx)
		if !known || len(before) != 10 {
			t.Fatalf("initial request snapshot = (%d, %v), want (10, true)", len(before), known)
		}
		updated := []StoredLauncher{{ManagedLauncher: proto.ManagedLauncher{Name: "next-request-v2"}}}
		if err := c.PutSetting(ctx, LaunchersManagedKey, updated); err != nil {
			t.Fatal(err)
		}
		got, known := c.StoredLaunchersKnown(requestCtx)
		if !known || len(got) != len(before) || got[0].Name != before[0].Name {
			t.Fatalf("request snapshot changed: before=(len=%d first=%q) after=(len=%d) known=%v", len(before), before[0].Name, len(got), known)
		}
		got, known = c.StoredLaunchersKnown(c.freshModelRead(ctx))
		if !known || len(got) != 1 || got[0].Name != "next-request-v2" {
			t.Fatalf("next request snapshot = (%+v, %v), want v2", got, known)
		}
	})

	t.Run("ordinary request reuses the process snapshot", func(t *testing.T) {
		c, _, _, counter := newLargeManagedFixture(t)
		ctx := context.Background()
		before := c.StoredLaunchers(ctx)
		counter.take()
		requestCtx := WithSettingsMemo(ctx)
		got := c.StoredLaunchers(requestCtx)
		if len(got) != len(before) || got[0].Name != before[0].Name {
			t.Fatalf("ordinary request did not reuse the warm snapshot")
		}
		if reads := counter.take()[LaunchersManagedKey]; reads != 0 {
			t.Fatalf("ordinary warm request read the store %d times, want 0", reads)
		}
		updated := []StoredLauncher{{ManagedLauncher: proto.ManagedLauncher{Name: "ordinary-next-v2"}}}
		if err := c.PutSetting(ctx, LaunchersManagedKey, updated); err != nil {
			t.Fatal(err)
		}
		got = c.StoredLaunchers(requestCtx)
		if len(got) != len(before) || got[0].Name != before[0].Name {
			t.Fatalf("ordinary request changed its snapshot after invalidation")
		}
		got = c.StoredLaunchers(WithSettingsMemo(ctx))
		if len(got) != 1 || got[0].Name != "ordinary-next-v2" {
			t.Fatalf("next ordinary request did not reload the invalidated snapshot")
		}
	})

	t.Run("request outlives the process TTL", func(t *testing.T) {
		c, _, mem, _ := newLargeManagedFixture(t)
		ctx := context.Background()
		now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
		c.models.managedCache.now = func() time.Time { return now }
		requestCtx := WithSettingsMemo(ctx)
		before := c.StoredLaunchers(requestCtx)
		updated := []StoredLauncher{{ManagedLauncher: proto.ManagedLauncher{Name: "after-request-ttl"}}}
		if err := mem.PutSetting(ctx, LaunchersManagedKey, updated); err != nil {
			t.Fatal(err)
		}
		now = now.Add(managedLaunchersCacheTTL + time.Second)
		got := c.StoredLaunchers(requestCtx)
		if len(got) != len(before) || got[0].Name != before[0].Name {
			t.Fatalf("request snapshot changed when the process TTL expired")
		}
		got = c.StoredLaunchers(WithSettingsMemo(ctx))
		if len(got) != 1 || got[0].Name != "after-request-ttl" {
			t.Fatalf("next request did not reload after the process TTL")
		}
	})

	t.Run("concurrent readers keep one request snapshot", func(t *testing.T) {
		c, _, _, _ := newLargeManagedFixture(t)
		ctx := context.Background()
		requestCtx := WithSettingsMemo(ctx)
		start := make(chan struct{})
		names := make(chan string, 8)
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				got, known := c.StoredLaunchersKnown(requestCtx)
				if !known || len(got) == 0 {
					t.Errorf("concurrent request read = (len=%d, known=%v)", len(got), known)
					names <- ""
					return
				}
				names <- got[0].Name
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if err := c.PutSetting(ctx, LaunchersManagedKey, []StoredLauncher{{
				ManagedLauncher: proto.ManagedLauncher{Name: "concurrent-writer-v2"},
			}}); err != nil {
				t.Errorf("concurrent write: %v", err)
			}
		}()
		close(start)
		wg.Wait()
		close(names)
		var first string
		for name := range names {
			if name == "" {
				t.Fatal("a concurrent request read failed")
			}
			if first == "" {
				first = name
			} else if name != first {
				t.Fatalf("one request returned two snapshots: %q and %q", first, name)
			}
		}
		if got := c.StoredLaunchers(WithSettingsMemo(ctx)); len(got) != 1 || got[0].Name != "concurrent-writer-v2" {
			t.Fatalf("next request did not observe the completed write")
		}
	})
}

func TestManagedLaunchersCacheImmediateInvalidationAndChannelFreshness(t *testing.T) {
	c, _, _, counter := newLargeManagedFixture(t)
	ctx := context.Background()
	counter.take()

	keyBefore := c.ChannelPaceKey(ctx, "box-1", "gw-00", "", "m1")
	if keyBefore.Channel != "endpoint:https://gateway-00.example.com" {
		t.Fatalf("before update key = %+v", keyBefore)
	}
	if reads := counter.take()[LaunchersManagedKey]; reads != 1 {
		t.Fatalf("cold read count = %d, want 1", reads)
	}

	// PutSetting on LaunchersManagedKey immediately invalidates the cache.
	updated := []StoredLauncher{{
		ManagedLauncher: proto.ManagedLauncher{
			Name:    "gw-00",
			Kind:    "launcher",
			Agent:   "claude",
			Channel: "relay-east",
			BaseURL: "https://gateway-new.example.com/v1",
			Model:   "m2",
		},
		Share: "all",
	}}
	if err := c.PutSetting(ctx, LaunchersManagedKey, updated); err != nil {
		t.Fatal(err)
	}
	keyAfter := c.ChannelPaceKey(ctx, "box-1", "gw-00", "", "m2")
	if keyAfter.Channel != "channel:relay-east" {
		t.Fatalf("after PutSetting key = %+v, want channel:relay-east", keyAfter)
	}
	if reads := counter.take()[LaunchersManagedKey]; reads != 1 {
		t.Fatalf("post-write reload count = %d, want 1", reads)
	}

	// Batch write via putModelProfileSettings also invalidates LaunchersManagedKey immediately.
	updated[0].Channel = ""
	updated[0].BaseURL = "https://gateway-profile.example.com/v1"
	if err := c.putModelProfileSettings(ctx, map[string]any{LaunchersManagedKey: updated}); err != nil {
		t.Fatal(err)
	}
	keyProfile := c.ChannelPaceKey(ctx, "box-1", "gw-00", "", "m2")
	if keyProfile.Channel != "endpoint:https://gateway-profile.example.com" {
		t.Fatalf("after putModelProfileSettings key = %+v", keyProfile)
	}
	if reads := counter.take()[LaunchersManagedKey]; reads != 1 {
		t.Fatalf("post-profile-write reload count = %d, want 1", reads)
	}

	// Channel catalog update immediately exposes new aliases without re-reading launchers.managed.
	c.execChannels.Set([]StoredChannel{{
		Name:    "east-ch",
		BaseURL: "https://east-ch.example.com",
		Endpoints: []proto.ChannelEndpoint{
			{Protocol: proto.ProtocolAnthropicMessages},
		},
		AliasNames: []ChannelAliasName{
			{Runtime: "claude", Name: "east-claude"},
		},
	}})
	list, known := c.StoredLaunchersKnown(ctx)
	if !known || !slices.ContainsFunc(list, func(l StoredLauncher) bool {
		return l.Name == "east-claude" && l.ChannelAlias == "east-ch"
	}) {
		t.Fatalf("after channel catalog update = (len=%d, known=%v, list=%+v)", len(list), known, list)
	}
	if key := c.ChannelPaceKey(ctx, "box-1", "east-claude", "", "m2"); key.Channel != "channel:east-ch" {
		t.Fatalf("ChannelPaceKey for new channel alias = %+v, want channel:east-ch", key)
	}
	if reads := counter.take()[LaunchersManagedKey]; reads != 0 {
		t.Fatalf("channel catalog refresh unexpectedly re-read launchers.managed %d times", reads)
	}
}

func TestManagedLaunchersCacheChannelUpdateDuringAssembly(t *testing.T) {
	ctx := context.Background()
	mem := &platformtest.MemStore{}
	bs := &blockingManagedStore{MemStore: mem}
	c := New(&managedCacheTestHost{store: bs})
	catalog := func(name, alias string) []StoredChannel {
		return []StoredChannel{{
			Name:       name,
			BaseURL:    "https://" + name + ".example.com",
			Endpoints:  []proto.ChannelEndpoint{{Protocol: proto.ProtocolAnthropicMessages}},
			AliasNames: []ChannelAliasName{{Runtime: "claude", Name: alias}},
		}}
	}
	if err := mem.PutSetting(ctx, ExecChannelsKey, catalog("relay-old", "old-claude")); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.channelCatalog(ctx); !ok {
		t.Fatal("failed to warm the old channel catalog")
	}

	// The first view reads the old catalog. Update it while runtime capabilities are read,
	// before the view records the channel generation for its assembled snapshot.
	bs.onAfterExecution = func() { c.execChannels.Set(catalog("relay-new", "new-claude")) }
	first, ok := c.managedLaunchersView(ctx)
	if !ok || !slices.ContainsFunc(first.list, func(l StoredLauncher) bool { return l.Name == "old-claude" }) {
		t.Fatalf("first view = (%+v, %v), want old-claude", first.list, ok)
	}
	second, ok := c.managedLaunchersView(ctx)
	if !ok || !slices.ContainsFunc(second.list, func(l StoredLauncher) bool { return l.Name == "new-claude" }) ||
		slices.ContainsFunc(second.list, func(l StoredLauncher) bool { return l.Name == "old-claude" }) {
		t.Fatalf("view after channel update = (%+v, %v), want only new-claude", second.list, ok)
	}
}

func TestManagedLaunchersCacheReadErrorNotCachedAndRecovers(t *testing.T) {
	c, _, mem, counter := newLargeManagedFixture(t)
	ctx := context.Background()
	counter.take()

	mem.FailKey(LaunchersManagedKey, errors.New("db unavailable"))
	if list, known := c.StoredLaunchersKnown(ctx); known || list != nil {
		t.Fatalf("failed read 1 = (%v, %v), want (nil, false)", list, known)
	}
	if list, known := c.StoredLaunchersKnown(ctx); known || list != nil {
		t.Fatalf("failed read 2 = (%v, %v), want (nil, false)", list, known)
	}
	if reads := counter.take()[LaunchersManagedKey]; reads != 2 {
		t.Fatalf("failed reads = %d, want 2 (errors must not be cached)", reads)
	}

	mem.FailKey(LaunchersManagedKey, nil)
	list, known := c.StoredLaunchersKnown(ctx)
	if !known || len(list) != 10 {
		t.Fatalf("recovered read = (len=%d, known=%v), want (10, true)", len(list), known)
	}
	for range 10 {
		list, known = c.StoredLaunchersKnown(ctx)
		if !known || len(list) != 10 {
			t.Fatalf("cached read = (len=%d, known=%v), want (10, true)", len(list), known)
		}
	}
	if reads := counter.take()[LaunchersManagedKey]; reads != 1 {
		t.Fatalf("reads after recovery = %d, want 1", reads)
	}

	// Zshrc negative cache also never caches DB read errors.
	mem.FailKey(LaunchersZshrcKey, errors.New("db unavailable"))
	c.ZshrcLaunchersLastSeen(ctx)
	c.ZshrcLaunchersLastSeen(ctx)
	if reads := counter.take()[LaunchersZshrcKey]; reads != 2 {
		t.Fatalf("failed zshrc reads = %d, want 2", reads)
	}
	mem.FailKey(LaunchersZshrcKey, nil)
	c.ZshrcLaunchersLastSeen(ctx)
	c.ZshrcLaunchersLastSeen(ctx)
	if reads := counter.take()[LaunchersZshrcKey]; reads != 1 {
		t.Fatalf("recovered empty zshrc reads = %d, want 1", reads)
	}
}

func TestZshrcLastSeenDoesNotCachePartialRead(t *testing.T) {
	c, _, mem, counter := newLargeManagedFixture(t)
	ctx := context.Background()
	if err := mem.PutSetting(ctx, launchersMetaKey, map[string]launcherMeta{
		"box-1": {SyncedAt: time.Now()},
	}); err != nil {
		t.Fatal(err)
	}
	counter.take()

	// Metadata alone must not turn a failed launcher-list read into a durable empty snapshot.
	mem.FailKey(LaunchersZshrcKey, errors.New("db unavailable"))
	c.ZshrcLaunchersLastSeen(ctx)
	c.ZshrcLaunchersLastSeen(ctx)
	if reads := counter.take()[LaunchersZshrcKey]; reads != 2 {
		t.Fatalf("partially failed zshrc reads = %d, want 2", reads)
	}
}

func TestManagedLaunchersCacheTTLExpiryStoreBindingAndSemantics(t *testing.T) {
	c, host, mem1, counter1 := newLargeManagedFixture(t)
	ctx := context.Background()

	var clockMu sync.Mutex
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	c.models.managedCache.now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	counter1.take()

	// 1. Warm cache and verify caller mutation does not alias the cached snapshot.
	got, known := c.StoredLaunchersKnown(ctx)
	if !known || len(got) != 10 {
		t.Fatalf("warm read = (len=%d, known=%v)", len(got), known)
	}
	got[0].Name = "mutated-name"
	got[0].BaseURL = "https://mutated.example.com"
	again, known := c.StoredLaunchersKnown(ctx)
	if !known || again[0].Name != "gw-00" || again[0].BaseURL != "https://gateway-00.example.com/v1" {
		t.Fatalf("caller mutation polluted cache: %+v", again[0])
	}
	if reads := counter1.take()[LaunchersManagedKey]; reads != 1 {
		t.Fatalf("warm reads = %d, want 1", reads)
	}

	// 2. ManagedSnapshotKey context override always wins without touching store or cache.
	override := []StoredLauncher{{ManagedLauncher: proto.ManagedLauncher{Name: "ctx-only", Channel: "ctx-ch"}}}
	ovCtx := WithManagedSnapshot(ctx, override)
	ovList, ovKnown := c.StoredLaunchersKnown(ovCtx)
	if !ovKnown || len(ovList) != 1 || ovList[0].Name != "ctx-only" {
		t.Fatalf("ManagedSnapshotKey override = (%+v, %v)", ovList, ovKnown)
	}
	if key := c.ChannelPaceKey(ovCtx, "box-1", "ctx-only", "", "m1"); key.Channel != "channel:ctx-ch" {
		t.Fatalf("ChannelPaceKey under ManagedSnapshotKey = %+v", key)
	}
	if reads := counter1.take()[LaunchersManagedKey]; reads != 0 {
		t.Fatalf("ManagedSnapshotKey hit store %d times", reads)
	}

	// 3. ReadStoredLaunchers always reads directly from DB even while cache is warm.
	direct, err := c.ReadStoredLaunchers(ctx)
	if err != nil || len(direct) != 10 {
		t.Fatalf("ReadStoredLaunchers = (len=%d, err=%v)", len(direct), err)
	}
	if reads := counter1.take()[LaunchersManagedKey]; reads != 1 {
		t.Fatalf("ReadStoredLaunchers reads = %d, want 1", reads)
	}

	// 4. Deterministic TTL expiry reloads external writes without sleeping.
	if err := mem1.PutSetting(ctx, LaunchersManagedKey, []StoredLauncher{{
		ManagedLauncher: proto.ManagedLauncher{Name: "after-ttl", BaseURL: "https://ttl.example.com"},
	}}); err != nil {
		t.Fatal(err)
	}
	clockMu.Lock()
	now = now.Add(managedLaunchersCacheTTL - time.Second)
	clockMu.Unlock()
	stillWarm, _ := c.StoredLaunchersKnown(ctx)
	if len(stillWarm) != 10 {
		t.Fatalf("before TTL expiry got len=%d, want cached 10", len(stillWarm))
	}
	clockMu.Lock()
	now = now.Add(2 * time.Second)
	clockMu.Unlock()
	expired, known := c.StoredLaunchersKnown(ctx)
	if !known || len(expired) != 1 || expired[0].Name != "after-ttl" {
		t.Fatalf("after TTL expiry = (%+v, %v), want after-ttl", expired, known)
	}
	if reads := counter1.take()[LaunchersManagedKey]; reads != 1 {
		t.Fatalf("after TTL reload reads = %d, want 1", reads)
	}

	// 5. Swapping platform.Store immediately isolates the cache to the new store.
	mem2 := &platformtest.MemStore{}
	if err := mem2.PutSetting(ctx, LaunchersManagedKey, []StoredLauncher{{
		ManagedLauncher: proto.ManagedLauncher{Name: "store-two", BaseURL: "https://two.example.com"},
	}}); err != nil {
		t.Fatal(err)
	}
	counter2 := &settingReadCounter{MemStore: mem2, reads: map[string]int{}}
	host.setStore(counter2)
	fromTwo, known := c.StoredLaunchersKnown(ctx)
	if !known || len(fromTwo) != 1 || fromTwo[0].Name != "store-two" {
		t.Fatalf("after store swap = (%+v, %v), want store-two", fromTwo, known)
	}
	if reads := counter2.take()[LaunchersManagedKey]; reads != 1 {
		t.Fatalf("new store reads = %d, want 1", reads)
	}
}

func TestManagedLaunchersCacheSingleflightAndInFlightInvalidation(t *testing.T) {
	ctx := context.Background()

	t.Run("coalesces concurrent cold readers into one store read", func(t *testing.T) {
		mem := &platformtest.MemStore{}
		if err := mem.PutSetting(ctx, LaunchersManagedKey, []StoredLauncher{{
			ManagedLauncher: proto.ManagedLauncher{Name: "gw-sf", BaseURL: "https://sf.example.com"},
		}}); err != nil {
			t.Fatal(err)
		}
		entered := make(chan struct{})
		release := make(chan struct{})
		bs := &blockingManagedStore{
			MemStore: mem,
			onManaged: func(n int) {
				if n == 1 {
					close(entered)
					<-release
				}
			},
		}
		host := &managedCacheTestHost{store: bs}
		c := New(host)

		const workers = 16
		var wg sync.WaitGroup
		wg.Add(workers)
		for i := range workers {
			go func(idx int) {
				defer wg.Done()
				if idx > 0 {
					<-entered
				}
				list, known := c.StoredLaunchersKnown(ctx)
				if !known || len(list) != 1 || list[0].Name != "gw-sf" {
					t.Errorf("worker %d = (%+v, %v), want gw-sf", idx, list, known)
				}
			}(i)
		}
		<-entered
		// Wait until at least one follower has observed the in-flight entry, then release.
		close(release)
		wg.Wait()

		if got := bs.managedReads(); got != 1 {
			t.Fatalf("singleflight managed reads = %d, want 1", got)
		}
	})

	t.Run("write during in-flight read never poisons cache with stale value", func(t *testing.T) {
		mem := &platformtest.MemStore{}
		if err := mem.PutSetting(ctx, LaunchersManagedKey, []StoredLauncher{{
			ManagedLauncher: proto.ManagedLauncher{Name: "v1", BaseURL: "https://v1.example.com"},
		}}); err != nil {
			t.Fatal(err)
		}
		firstReadV1 := make(chan struct{})
		releaseFirst := make(chan struct{})
		bs := &blockingManagedStore{
			MemStore: mem,
			onAfterManaged: func(n int) {
				if n == 1 {
					close(firstReadV1)
					<-releaseFirst
				}
			},
		}
		host := &managedCacheTestHost{store: bs}
		c := New(host)

		r1Done := make(chan []StoredLauncher, 1)
		go func() {
			list, _ := c.StoredLaunchersKnown(ctx)
			r1Done <- list
		}()

		<-firstReadV1
		// Reader 1 has already decoded v1 from the store; writer updates to v2 and invalidates before R1 finishes.
		if err := c.PutSetting(ctx, LaunchersManagedKey, []StoredLauncher{{
			ManagedLauncher: proto.ManagedLauncher{Name: "v2", BaseURL: "https://v2.example.com"},
		}}); err != nil {
			t.Fatal(err)
		}
		close(releaseFirst)
		r1List := <-r1Done
		if len(r1List) != 1 || r1List[0].Name != "v1" {
			t.Fatalf("expected reader 1 to return pre-write snapshot v1, got %+v", r1List)
		}

		// Next read must observe v2, never stale v1.
		got, known := c.StoredLaunchersKnown(ctx)
		if !known || len(got) != 1 || got[0].Name != "v2" {
			t.Fatalf("post-invalidation read = (%+v, %v), want v2", got, known)
		}
	})
}

func TestManagedLaunchersCacheConcurrentReadWriteRaceFree(t *testing.T) {
	c, _, _, _ := newLargeManagedFixture(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	cfg := assistantwire.TriageConfig{}

	var stop atomic.Bool
	var wg sync.WaitGroup

	for i := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			sess := proto.Session{
				SessionID: fmt.Sprintf("s-%d", id),
				Launcher:  "gw-00",
				Model:     "m-1",
				Status:    proto.StatusDone,
				UpdatedAt: now,
				LastText:  "ok",
			}
			for j := range 80 {
				if stop.Load() {
					return
				}
				list, _ := c.StoredLaunchersKnown(ctx)
				if len(list) > 0 {
					list[0].Name = "local-copy-mutation"
				}
				_ = c.ChannelPaceKey(ctx, "box-1", "gw-00", "", "m-1")
				c.ObserveSessionTurn(ctx, "box-1", sess, "", cfg, now.Add(time.Duration(j)*time.Millisecond))
			}
		}(i)
	}

	for i := range 2 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := range 20 {
				_ = c.PutSetting(ctx, LaunchersManagedKey, []StoredLauncher{{
					ManagedLauncher: proto.ManagedLauncher{
						Name:    "gw-00",
						Kind:    "launcher",
						Agent:   "claude",
						BaseURL: fmt.Sprintf("https://gw-%d-%d.example.com/v1", id, j),
						Model:   "m-1",
					},
					Share: "all",
				}})
				c.execChannels.Set(nil)
			}
		}(i)
	}

	wg.Wait()
	stop.Store(true)
}

func BenchmarkStoredLaunchersKnown(b *testing.B) {
	c, _, _, counter := newLargeManagedFixture(b)
	ctx := context.Background()
	counter.take()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		list, known := c.StoredLaunchersKnown(ctx)
		if !known || len(list) != 10 {
			b.Fatalf("unexpected result: known=%v len=%d", known, len(list))
		}
	}
	b.ReportMetric(float64(counter.take()[LaunchersManagedKey])/float64(b.N), "managed_reads/op")
}

func BenchmarkChannelPaceKey(b *testing.B) {
	c, _, _, counter := newLargeManagedFixture(b)
	ctx := context.Background()
	counter.take()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		key := c.ChannelPaceKey(ctx, "box-1", "gw-07", "", "provider-07/model-series-variant-0001")
		if key.Channel == "" {
			b.Fatal("empty channel key")
		}
	}
	b.ReportMetric(float64(counter.take()[LaunchersManagedKey])/float64(b.N), "managed_reads/op")
}

func BenchmarkObserveSessionTurnPace(b *testing.B) {
	c, _, _, counter := newLargeManagedFixture(b)
	ctx := context.Background()
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	sess := proto.Session{
		SessionID: "s-bench",
		Launcher:  "gw-07",
		Model:     "provider-07/model-series-variant-0001",
		Status:    proto.StatusDone,
		UpdatedAt: now,
		LastText:  "done",
	}
	cfg := assistantwire.TriageConfig{}
	counter.take()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		c.ObserveSessionTurn(ctx, "box-1", sess, "", cfg, now)
	}
	b.ReportMetric(float64(counter.take()[LaunchersManagedKey])/float64(b.N), "managed_reads/op")
}

type comparableValueStore struct {
	*platformtest.MemStore
	n int
}

type funcValueStore struct {
	*platformtest.MemStore
	on func()
}

type interfaceValueStore struct {
	*platformtest.MemStore
	over any
}

func TestStoreIsComparableUsesStaticTypes(t *testing.T) {
	if storeIsComparable(funcValueStore{on: func() {}}) {
		t.Fatal("value with a func field must not claim comparability")
	}
	if storeIsComparable(interfaceValueStore{over: 1}) {
		t.Fatal("value with an interface field must not claim comparability")
	}
	if storeIsComparable(platformtest.OverrideDB(nil, platformtest.WaitErrStore{})) {
		t.Fatal("DBOverride value with an interface field must not claim comparability")
	}
	if !storeIsComparable(comparableValueStore{}) {
		t.Fatal("comparable value store was not recognized")
	}
	if !storeIsComparable(&funcValueStore{on: func() {}}) || !storeIsComparable(&interfaceValueStore{over: 1}) {
		t.Fatal("pointer stores must stay comparable regardless of their pointee fields")
	}
}

func TestManagedLaunchersCacheStoreBindingByComparableKinds(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name       string
		store      func(*platformtest.MemStore) platform.Store
		wantCached bool
	}{
		{"comparable value", func(m *platformtest.MemStore) platform.Store { return comparableValueStore{MemStore: m} }, true},
		{"pointer", func(m *platformtest.MemStore) platform.Store { return &interfaceValueStore{MemStore: m, over: 1} }, true},
		{"func field value", func(m *platformtest.MemStore) platform.Store { return funcValueStore{MemStore: m, on: func() {}} }, false},
		{"interface field value", func(m *platformtest.MemStore) platform.Store { return interfaceValueStore{MemStore: m, over: 1} }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mem := &platformtest.MemStore{}
			v1 := []StoredLauncher{{ManagedLauncher: proto.ManagedLauncher{Name: "v1"}}}
			v2 := []StoredLauncher{{ManagedLauncher: proto.ManagedLauncher{Name: "v2"}}}
			if err := mem.PutSetting(ctx, LaunchersManagedKey, v1); err != nil {
				t.Fatal(err)
			}
			c := New(&managedCacheTestHost{store: tc.store(mem)})
			if got := c.StoredLaunchers(ctx); len(got) != 1 || got[0].Name != "v1" {
				t.Fatalf("initial read = %+v, want v1", got)
			}
			if err := mem.PutSetting(ctx, LaunchersManagedKey, v2); err != nil {
				t.Fatal(err)
			}
			got, known := c.StoredLaunchersKnown(ctx)
			want := "v1"
			if !tc.wantCached {
				want = "v2"
			}
			if !known || len(got) != 1 || got[0].Name != want {
				t.Fatalf("second read = (%+v, %v), want %s", got, known, want)
			}
		})
	}
}
