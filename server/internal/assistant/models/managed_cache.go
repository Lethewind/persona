package models

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// managedLaunchersCacheTTL bounds how long a parsed launchers.managed snapshot stays warm in memory.
// Local writes invalidate immediately; the short TTL bounds staleness from external writers while
// eliminating repeated full-document reads and JSON unmarshaling on hot paths.
const managedLaunchersCacheTTL = 5 * time.Second

type managedLaunchersSnapshot struct {
	list      []StoredLauncher
	endpoints []string // parallel to list: NormalGatewayEndpoint(l.BaseURL) for non-Anthropic URLs
	byName    map[string]int
	hasDup    bool
	channels  []StoredChannel
	hasChans  bool
}

type managedLaunchersView struct {
	list      []StoredLauncher
	endpoints []string
	byName    map[string]int // nil when unindexed (e.g. ManagedSnapshotKey ctx override)
	hasDup    bool
	channels  []StoredChannel
	hasChans  bool
}

func buildManagedLaunchersSnapshot(list []StoredLauncher, channels []StoredChannel) *managedLaunchersSnapshot {
	snap := &managedLaunchersSnapshot{
		list:     list,
		channels: channels,
		hasChans: true,
	}
	if len(list) > 0 {
		byName := make(map[string]int, len(list))
		endpoints := make([]string, len(list))
		for i, l := range list {
			if u := strings.TrimSpace(l.BaseURL); u != "" && !proto.AnthropicAPI(u) {
				endpoints[i] = NormalGatewayEndpoint(u)
			}
			if _, exists := byName[l.Name]; exists {
				snap.hasDup = true
				continue
			}
			byName[l.Name] = i
		}
		snap.byName = byName
		snap.endpoints = endpoints
	}
	return snap
}

func (s *managedLaunchersSnapshot) view() managedLaunchersView {
	if s == nil {
		return managedLaunchersView{}
	}
	return managedLaunchersView{
		list:      s.list,
		endpoints: s.endpoints,
		byName:    s.byName,
		hasDup:    s.hasDup,
		channels:  s.channels,
		hasChans:  s.hasChans,
	}
}

func (v managedLaunchersView) findChannel(name string) string {
	if v.byName != nil && !v.hasDup {
		if i, ok := v.byName[name]; ok {
			return strings.TrimSpace(v.list[i].Channel)
		}
		return ""
	}
	for _, l := range v.list {
		if l.Name == name {
			if ch := strings.TrimSpace(l.Channel); ch != "" {
				return ch
			}
		}
	}
	return ""
}

func (v managedLaunchersView) findBaseURL(name string) (baseURL, endpoint string) {
	if v.byName != nil && !v.hasDup {
		if i, ok := v.byName[name]; ok {
			u := strings.TrimSpace(v.list[i].BaseURL)
			if u != "" && i < len(v.endpoints) {
				return u, v.endpoints[i]
			}
			return u, ""
		}
		return "", ""
	}
	for _, l := range v.list {
		if l.Name == name {
			if u := strings.TrimSpace(l.BaseURL); u != "" {
				return u, ""
			}
			break
		}
	}
	return "", ""
}

func storedLauncherAgent(l StoredLauncher) string {
	if l.Agent != "" {
		return l.Agent
	}
	if l.Kind != "api" && (l.ChannelAlias != "" || strings.TrimSpace(l.BaseURL) != "") {
		return l.AgentType()
	}
	return ""
}

func (v managedLaunchersView) findAgent(name string) string {
	if v.byName != nil && !v.hasDup {
		if i, ok := v.byName[name]; ok {
			return storedLauncherAgent(v.list[i])
		}
		return ""
	}
	for _, l := range v.list {
		if l.Name == name {
			if agent := storedLauncherAgent(l); agent != "" {
				return agent
			}
		}
	}
	return ""
}

type managedLaunchersFlight struct {
	done chan struct{}
	list []StoredLauncher
	err  error
}

type managedLaunchersCache struct {
	mu              sync.Mutex
	now             func() time.Time
	gen             uint64
	store           platform.Store
	storeComparable bool
	ownedLoaded     bool
	ownedAt         time.Time
	owned           []StoredLauncher
	snap            *managedLaunchersSnapshot
	snapChanGen     uint64
	flight          *managedLaunchersFlight
	flightStore     platform.Store
	flightComp      bool
	flightGen       uint64
}

func storeIsComparable(st platform.Store) bool {
	if st == nil {
		return false
	}
	return comparableStoreType(reflect.TypeOf(st))
}

// comparableStoreType reports whether comparing two values of t is safe without a panic. A pointer compares safely
// whatever it points to; every other struct or array field must be statically comparable and contain no interface,
// func, map or slice, because an interface field may hold an uncomparable value at run time (for example DBOverride).
func comparableStoreType(t reflect.Type) bool {
	if t == nil || !t.Comparable() {
		return false
	}
	switch t.Kind() {
	case reflect.Pointer:
		return true
	case reflect.Interface, reflect.Func, reflect.Map, reflect.Slice:
		return false
	case reflect.Array:
		return comparableStoreType(t.Elem())
	case reflect.Struct:
		for i := 0; i < t.NumField(); i++ {
			ft := t.Field(i).Type
			if ft.Kind() == reflect.Pointer {
				continue
			}
			if !comparableStoreType(ft) {
				return false
			}
		}
		return true
	default:
		return true
	}
}

// storeComparable compares stores whose dynamic types storeIsComparable accepted, or one of them with another type
// (interface comparison of different dynamic types is always safe).
func storeComparable(a, b platform.Store) bool { return a == b }

func (mc *managedLaunchersCache) nowLocked() time.Time {
	if mc.now != nil {
		return mc.now()
	}
	return time.Now()
}

func (mc *managedLaunchersCache) storeMatchesLocked(st platform.Store) bool {
	return mc.storeComparable && storeComparable(mc.store, st)
}

func (mc *managedLaunchersCache) freshLocked(now time.Time) bool {
	age := now.Sub(mc.ownedAt)
	return age >= 0 && age < managedLaunchersCacheTTL
}

func (mc *managedLaunchersCache) invalidate() {
	mc.mu.Lock()
	mc.gen++
	mc.ownedLoaded = false
	mc.ownedAt = time.Time{}
	mc.owned = nil
	mc.snap = nil
	mc.flight = nil
	mc.flightStore = nil
	mc.flightComp = false
	mc.mu.Unlock()
}

func (mc *managedLaunchersCache) loadOwned(ctx context.Context, st platform.Store) ([]StoredLauncher, uint64, bool) {
	retried := false
	for {
		mc.mu.Lock()
		now := mc.nowLocked()
		if mc.ownedLoaded && mc.storeMatchesLocked(st) && mc.freshLocked(now) {
			owned, gen := mc.owned, mc.gen
			mc.mu.Unlock()
			return owned, gen, true
		}
		if mc.flight != nil && mc.flightComp && storeComparable(mc.flightStore, st) && mc.flightGen == mc.gen {
			flight := mc.flight
			startGen := mc.flightGen
			mc.mu.Unlock()
			select {
			case <-flight.done:
				if flight.err != nil {
					if !retried && ctx.Err() == nil && (errors.Is(flight.err, context.Canceled) || errors.Is(flight.err, context.DeadlineExceeded)) {
						retried = true
						continue
					}
					return nil, 0, false
				}
				return flight.list, startGen, true
			case <-ctx.Done():
				return nil, 0, false
			}
		}

		comp := storeIsComparable(st)
		startGen := mc.gen
		flight := &managedLaunchersFlight{done: make(chan struct{})}
		if comp {
			mc.flight = flight
			mc.flightStore = st
			mc.flightComp = true
			mc.flightGen = startGen
		}
		mc.mu.Unlock()

		var list []StoredLauncher
		_, err := st.Setting(ctx, LaunchersManagedKey, &list)
		flight.list, flight.err = list, err

		mc.mu.Lock()
		if mc.flight == flight {
			mc.flight = nil
			mc.flightStore = nil
			mc.flightComp = false
		}
		if err == nil && comp && mc.gen == startGen {
			mc.store = st
			mc.storeComparable = true
			mc.owned = list
			mc.ownedLoaded = true
			mc.ownedAt = mc.nowLocked()
			mc.snap = nil
		}
		mc.mu.Unlock()
		close(flight.done)

		if err != nil {
			return nil, 0, false
		}
		return list, startGen, true
	}
}

func (c *Component) managedLaunchersView(ctx context.Context) (managedLaunchersView, bool) {
	if list, ok := ctx.Value(ManagedSnapshotKey{}).([]StoredLauncher); ok {
		return managedLaunchersView{list: list}, true
	}
	if c.host == nil {
		return managedLaunchersView{}, true
	}
	st := c.host.Store()
	if st == nil {
		return managedLaunchersView{}, true
	}
	if memo, ok := ctx.Value(SettingsMemoKey{}).(*settingsMemo); ok {
		return c.requestManagedLaunchersView(ctx, memo, st)
	}
	return c.processManagedLaunchersView(ctx, st)
}

func (c *Component) processManagedLaunchersView(ctx context.Context, st platform.Store) (managedLaunchersView, bool) {
	chanGen, chanFresh := c.execChannels.freshGen()
	mc := &c.models.managedCache
	mc.mu.Lock()
	now := mc.nowLocked()
	if mc.snap != nil && mc.storeMatchesLocked(st) && mc.freshLocked(now) && chanFresh && mc.snapChanGen == chanGen {
		snap := mc.snap
		mc.mu.Unlock()
		return snap.view(), true
	}
	mc.mu.Unlock()

	owned, startGen, ok := mc.loadOwned(ctx, st)
	if !ok {
		return managedLaunchersView{}, false
	}
	catalog, ok := c.channelCatalog(ctx)
	if !ok {
		return managedLaunchersView{list: owned}, false
	}
	caps := c.RuntimeCaps(ctx)
	merged := WithChannelAliases(owned, catalog, caps)
	snap := buildManagedLaunchersSnapshot(merged, catalog)
	afterChanGen, afterChanFresh := c.execChannels.freshGen()

	// A channel update during assembly must not let an older snapshot claim the newer generation.
	if afterChanFresh && chanGen == afterChanGen {
		mc.mu.Lock()
		if mc.gen == startGen && mc.ownedLoaded && mc.storeMatchesLocked(st) {
			mc.snap = snap
			mc.snapChanGen = afterChanGen
		}
		mc.mu.Unlock()
	}
	return snap.view(), true
}

// requestManagedLaunchersView fixes one parsed snapshot into each request. Ordinary requests may take the process
// cache; a freshModelRead deliberately reads the store first. Neither changes its snapshot after later writes or TTL expiry.
func (c *Component) requestManagedLaunchersView(ctx context.Context, memo *settingsMemo, st platform.Store) (managedLaunchersView, bool) {
	memo.mu.Lock()
	snap := memo.managed
	memo.mu.Unlock()
	if snap != nil {
		return snap.view(), true
	}

	var assembled *managedLaunchersSnapshot
	if ctx.Value(freshManagedReadKey{}) == true {
		var list []StoredLauncher
		if _, err := MemoSetting(ctx, st, LaunchersManagedKey, &list); err != nil {
			return managedLaunchersView{}, false
		}
		catalog, ok := c.channelCatalog(ctx)
		if !ok {
			return managedLaunchersView{list: list}, false
		}
		merged := WithChannelAliases(list, catalog, c.RuntimeCaps(ctx))
		assembled = buildManagedLaunchersSnapshot(merged, catalog)
	} else {
		view, known := c.processManagedLaunchersView(ctx, st)
		if !known {
			return view, false
		}
		assembled = buildManagedLaunchersSnapshot(view.list, view.channels)
	}

	memo.mu.Lock()
	if memo.managed == nil {
		memo.managed = assembled
	}
	snap = memo.managed
	memo.mu.Unlock()
	return snap.view(), true
}

func (c *Component) invalidateManagedLaunchersCache() {
	c.models.managedCache.invalidate()
}

// withFreshManagedSnapshot binds one direct store read to a mutation's validation. A write must not accept a
// connection that another writer changed or removed after the process cache was warmed.
func (c *Component) withFreshManagedSnapshot(ctx context.Context) (context.Context, error) {
	c.invalidateManagedLaunchersCache()
	stored, err := c.ReadStoredLaunchers(ctx)
	if err != nil {
		return ctx, err
	}
	return WithManagedSnapshot(ctx, stored), nil
}

func (c *Component) invalidateZshrcCache() {
	st := &c.models
	st.ZshrcMu.Lock()
	st.zshrcGen++
	st.Zshrc = nil
	st.ZshrcSync = nil
	st.zshrcMissAt = time.Time{}
	st.zshrcMissStore = nil
	st.zshrcMissComparable = false
	st.ZshrcMu.Unlock()
}

func (c *Component) onSettingWritten(key string) {
	switch key {
	case LaunchersManagedKey:
		c.invalidateManagedLaunchersCache()
	case ExecChannelsKey:
		c.execChannels.invalidate()
		c.invalidateManagedLaunchersCache()
	case LaunchersZshrcKey, launchersMetaKey:
		c.invalidateZshrcCache()
	}
}

func (c *Component) onSettingsWritten(values map[string]any) {
	for key := range values {
		c.onSettingWritten(key)
	}
}

type zshrcLookupCache struct {
	loaded bool
	seen   []ZshrcLaunchers
}

func (c *Component) zshrcLauncherFor(ctx context.Context, cache *zshrcLookupCache, machine, launcher string) (proto.Launcher, bool) {
	if snapshot, ok := inheritanceSnapshotFrom(ctx); ok {
		return launcherInSnapshot(snapshot.launchers, machine, launcher)
	}
	if cache != nil && cache.loaded {
		return launcherInSnapshot(cache.seen, machine, launcher)
	}
	if c.host == nil {
		return proto.Launcher{}, false
	}
	store := c.host.Store()
	st := &c.models
	st.ZshrcMu.Lock()
	if st.Zshrc != nil {
		l, ok := launcherNamed(st.Zshrc[machine], launcher)
		st.ZshrcMu.Unlock()
		if !ok {
			return proto.Launcher{}, false
		}
		if slices.ContainsFunc(c.host.DeviceList(ctx), func(d assistantwire.Device) bool { return d.ID == machine }) {
			return l, true
		}
		return proto.Launcher{}, false
	}
	age := time.Since(st.zshrcMissAt)
	missHit := store == nil || (!st.zshrcMissAt.IsZero() && age >= 0 && age < managedLaunchersCacheTTL &&
		st.zshrcMissComparable && st.zshrcMissStore == store)
	st.ZshrcMu.Unlock()
	if missHit {
		if cache != nil {
			cache.loaded = true
			cache.seen = nil
		}
		return proto.Launcher{}, false
	}
	lastSeen, _ := c.ZshrcLaunchersLastSeen(ctx)
	if cache != nil {
		cache.loaded = true
		cache.seen = lastSeen
	}
	return launcherInSnapshot(lastSeen, machine, launcher)
}
