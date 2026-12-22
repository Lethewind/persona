package models

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/devicelist"
	"github.com/nwverse/persona/server/internal/assistant/launcherlist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// ---- the nodes ----

// NodeConnectCalls is the new-connection configuration callback (devices.Options.NodeCalls): the node's own settings
// (node.configure: Antigravity idle compaction and the sessions with cards waiting, agyNodeConfigureCall; the BotMux
// Owner Union ID, BotmuxOwnerNodeCall; whether it lists its Cursor CLI history, CursorHistoryNodeCall), then its providers (managedNodeCalls). A read that fails holds back only its
// own call. A computer waiting to be confirmed gets nothing.
func (c *Component) NodeConnectCalls(ctx context.Context, machine string) []devicewire.NodeCall {
	providers := c.ManagedNodeCalls(ctx, machine)
	if len(providers) == 0 && c.host.MachinePending(ctx, machine) {
		return nil
	}
	var calls []devicewire.NodeCall
	if cfgCall, ok := c.host.AgyNodeConfigureCall(ctx, machine); ok {
		calls = append(calls, cfgCall)
	}
	if ownerCall, ok := c.host.BotmuxOwnerNodeCall(ctx, machine); ok {
		calls = append(calls, ownerCall)
	}
	if cursorCall, ok := c.CursorHistoryNodeCall(ctx, machine); ok {
		calls = append(calls, cursorCall)
	}
	if cursorModeCall, ok := c.CursorDefaultPermissionModeNodeCall(ctx, machine); ok {
		calls = append(calls, cursorModeCall)
	}
	return append(calls, providers...)
}

// ManagedNodeCalls is a new connection's provider configuration (nodeConnectCalls): the providers in the machine's
// scope (launchers.catalog), or for a node from before the catalog the same with their secrets (launchers.managed). A
// failed read sends nothing.
func (s *Component) ManagedNodeCalls(ctx context.Context, machine string) []devicewire.NodeCall {
	s.InvalidateLauncherListCache(machine)
	if s.host.MachinePending(ctx, machine) {
		return nil
	}
	s.models.Mu.Lock()
	stored, err := s.ReadStoredLaunchers(ctx)
	var keys []MachineKey
	if err == nil {
		keys, err = s.ReadMachineKeys(ctx)
	}
	s.models.Mu.Unlock()
	if err != nil {
		s.host.Logf("launchers: prepare node configuration: %v", err)
		return nil
	}
	if _, err := s.NodeLaunchers(stored); err != nil {
		s.host.Logf("launchers: prepare node configuration: %v", err)
		return nil
	}
	catalog, legacy, err := s.NodeLaunchersFor(ctx, stored, keys, machine)
	if err != nil {
		s.host.Logf("launchers: prepare node configuration: %v", err)
		return nil
	}
	c, err := json.Marshal(map[string]any{"launchers": catalog})
	if err != nil {
		return nil
	}
	l, err := json.Marshal(map[string]any{"launchers": legacy})
	if err != nil {
		return nil
	}
	return []devicewire.NodeCall{{MachineID: machine, Method: DeviceLaunchersCatalog, Params: c,
		Fallback: &devicewire.NodeCall{MachineID: machine, Method: assistantwire.DeviceLaunchersManaged, Params: l}}}
}

// ManagedForNodes: the providers with their secrets as every node from before the catalog would get them (no scope
// applied), the check that every secret opens.
func (c *Component) ManagedForNodes(ctx context.Context) ([]proto.ManagedLauncher, error) {
	c.models.Mu.Lock()
	defer c.models.Mu.Unlock()
	stored, err := c.ReadStoredLaunchers(ctx)
	if err != nil {
		return nil, err
	}
	for i, l := range stored {
		stored[i], err = resolveLauncherFamilyAliases(l)
		if err != nil {
			return nil, err
		}
	}
	return c.NodeLaunchers(stored)
}

// NodeLaunchers opens every provider a node can run (only Messages direct API connections besides launchers): one that
// does not open holds every publication back (storeManagedLaunchers), as before scopes.
func (c *Component) NodeLaunchers(stored []StoredLauncher) ([]proto.ManagedLauncher, error) {
	out := []proto.ManagedLauncher{}
	for _, l := range stored {
		if l.Kind == proto.KindFallback || (l.Kind == "api" && !MessagesAPI(l.API)) {
			continue
		}
		m, err := c.OpenStoredLauncher(l)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}

func (c *Component) OpenStoredLauncher(l StoredLauncher) (proto.ManagedLauncher, error) {
	m := l.ManagedLauncher
	m.BaseURL = m.LaunchBaseURL() // a node from before it normalized one stored with a trailing /v1 itself (#4886)
	var err error
	if m.APIKey, err = c.OpenKey(l.KeySealed); err != nil {
		return m, i18n.Err("assistant-models.err_key_decrypt")
	}
	if _, ok := extension.ReferenceOf(m.APIKey); ok {
		m.APIKey = "" // a reference: only openFor resolves it, for the computer that pulls it (launcher_secrets.go)
	}
	if m.Headers, err = c.OpenKey(l.HeadersSealed); err != nil {
		return m, i18n.Err("assistant-models.err_key_decrypt")
	}
	if m.Env, err = c.OpenKey(l.EnvSealed); err != nil {
		return m, i18n.Err("assistant-models.err_key_decrypt")
	}
	m.HasHeaders, m.HasEnv = m.Headers != "", m.Env != ""
	return m, nil
}

// PushManaged tells the online nodes (one machine when machine is not "") the providers in their scope; a node's
// new connection gets them right after it is configured (main.go's devices NodeCalls). Only this manager's own
// machines: the hub's devices.list has no other (docs/assistant/managers.md), and a new connection the hub says is another
// manager's gets no NodeCalls (internal/devices hubConnected). A computer waiting to be confirmed gets none
// (machine_trust.go; the hub does not list it either).
func (c *Component) PushManaged(ctx context.Context, machine string) {
	c.models.Mu.Lock()
	defer c.models.Mu.Unlock()
	stored, err := c.ReadStoredLaunchers(ctx)
	if err != nil {
		c.host.Logf("launchers: read managed launchers: %v", err)
		return
	}
	keys, err := c.ReadMachineKeys(ctx)
	if err != nil {
		c.host.Logf("launchers: read the computers' keys: %v", err)
		return
	}
	if _, err := c.NodeLaunchers(stored); err != nil {
		c.host.Logf("launchers: prepare managed launchers: %v", err)
		return
	}
	c.pushNodeLaunchers(ctx, machine, stored, keys)
}

// pushNodeLaunchers publishes a confirmed snapshot while the caller holds models.mu.
func (c *Component) pushNodeLaunchers(ctx context.Context, machine string, stored []StoredLauncher, keys []MachineKey) {
	c.InvalidateLauncherListCache(machine)
	for _, d := range c.host.DeviceList(ctx) {
		if !d.Online || (machine != "" && d.ID != machine) || c.host.MachinePending(ctx, d.ID) {
			continue
		}
		c.giveNodeLaunchers(ctx, d.ID, stored, keys)
	}
}

// ZshrcLaunchers is one machine's rc-file launchers, and how they came in (Sync.State "" before any ask).
type ZshrcLaunchers struct {
	MachineID string
	Launchers []proto.Launcher
	Sync      LauncherSync
	// ClaudeVersion: Claude Code's version there, as the hub knows it ("" when it has none or never said).
	ClaudeVersion string
}

// launcherSyncMetadata is the last persisted answer's shell, rc file and time, before a new answer's state is known.
func launcherSyncMetadata(d assistantwire.Device, m launcherMeta) LauncherSync {
	state := LauncherSync{Machine: d.ID, Name: d.Name, Shell: m.Shell, RCFile: cmp.Or(m.RCFile, defaultRCFile)}
	if at := m.SyncedAt; !at.IsZero() {
		state.SyncedAt = &at
	}
	return state
}

func zshrcLauncherSnapshot(devices []assistantwire.Device, seen map[string][]proto.Launcher, states map[string]LauncherSync) []ZshrcLaunchers {
	out := make([]ZshrcLaunchers, 0, len(devices))
	for _, d := range devices {
		out = append(out, ZshrcLaunchers{MachineID: d.ID, Launchers: seen[d.ID], Sync: states[d.ID], ClaudeVersion: d.ClaudeVersion})
	}
	return out
}

// ZshrcLaunchersLastSeen answers the persisted snapshot without asking a node, and whether one existed. Sync's state
// stays empty until a refresh has one, while its persisted shell, rc file and time still describe the last answer.
func (c *Component) ZshrcLaunchersLastSeen(ctx context.Context, preloaded ...assistantwire.Device) ([]ZshrcLaunchers, bool) {
	if snapshot, ok := inheritanceSnapshotFrom(ctx); ok {
		return snapshot.launchers, snapshot.known
	}
	store := c.host.Store()
	st := &c.models
	st.ZshrcMu.Lock()
	startGen := st.zshrcGen
	seen, states := st.Zshrc, st.ZshrcSync
	missAge := time.Since(st.zshrcMissAt)
	missHit := seen == nil && store != nil && !st.zshrcMissAt.IsZero() && missAge >= 0 && missAge < managedLaunchersCacheTTL &&
		st.zshrcMissComparable && st.zshrcMissStore == store
	st.ZshrcMu.Unlock()
	cached := seen != nil
	fleetTurn := ctx.Value(fleetTurnInventoryKey{}) == true
	devices := preloaded
	if len(devices) == 0 {
		if seen == nil && !missHit && !fleetTurn {
			// Restoring offline labels needs the hub's latest connection state.
			ctx, _ = devicelist.LiveContext(ctx)
		}
		devices = c.host.DeviceList(ctx)
	}
	if seen == nil && fleetTurn {
		// Pacing needs launcher definitions. Leave the cold sync labels for a live settings read.
		if store := c.host.Store(); store != nil {
			cached, _ = MemoSetting(ctx, store, LaunchersZshrcKey, &seen)
		}
		return zshrcLauncherSnapshot(devices, seen, nil), cached
	}
	if seen == nil && !missHit {
		seen = map[string][]proto.Launcher{}
		meta := map[string]launcherMeta{}
		var errSeen, errMeta error
		if store != nil {
			var found, foundMeta bool
			found, errSeen = store.Setting(ctx, LaunchersZshrcKey, &seen)
			foundMeta, errMeta = store.Setting(ctx, launchersMetaKey, &meta)
			cached = found || foundMeta
		}
		states = map[string]LauncherSync{}
		for _, d := range devices {
			m, hasMeta := meta[d.ID]
			if !hasMeta && d.Online {
				continue
			}
			state := LauncherSync{Machine: d.ID, Name: d.Name}
			if hasMeta {
				state = launcherSyncMetadata(d, m)
			}
			if !d.Online {
				state.State = "offline"
			}
			states[d.ID] = state
		}
		st.ZshrcMu.Lock()
		if st.Zshrc != nil {
			seen, states = st.Zshrc, st.ZshrcSync
			cached = true
		} else if cached && errSeen == nil && errMeta == nil && st.zshrcGen == startGen {
			st.Zshrc, st.ZshrcSync = seen, states
			st.zshrcMissAt, st.zshrcMissStore, st.zshrcMissComparable = time.Time{}, nil, false
		} else if !cached && st.zshrcGen == startGen && store != nil && errSeen == nil && errMeta == nil && storeIsComparable(store) {
			st.zshrcMissAt = time.Now()
			st.zshrcMissStore = store
			st.zshrcMissComparable = true
		}
		st.ZshrcMu.Unlock()
	}
	return zshrcLauncherSnapshot(devices, seen, states), cached
}

// RefreshZshrcLaunchers runs one bounded refresh behind the request; its result is visible to a later read.
func (c *Component) RefreshZshrcLaunchers(ctx context.Context, only ...string) {
	c.refreshZshrcLaunchers(ctx, false, only...)
}

// RefreshLaunchersAfterReconnect refreshes a warm snapshot even if the nodes stayed connected (#31796).
// The first read of a cold snapshot already asks the nodes.
func (c *Component) RefreshLaunchersAfterReconnect(ctx context.Context) {
	st := &c.models
	st.ZshrcMu.Lock()
	warm := st.Zshrc != nil
	st.ZshrcMu.Unlock()
	if warm {
		c.refreshZshrcLaunchers(ctx, true)
	}
}

func (c *Component) refreshZshrcLaunchers(ctx context.Context, queueIfBusy bool, only ...string) {
	st := &c.models
	st.ZshrcMu.Lock()
	defer st.ZshrcMu.Unlock()
	if st.ZshrcRefreshing {
		st.ZshrcRefreshAgain = st.ZshrcRefreshAgain || queueIfBusy
		return
	}
	c.startLauncherRefreshLocked(ctx, LauncherSyncTimeout+5*time.Second, func(ctx context.Context) {
		c.ZshrcLaunchers(ctx, true, only...)
	})
}

// startLauncherRefreshLocked shares one background refresh slot between launcher lists and model.run recovery.
func (c *Component) startLauncherRefreshLocked(ctx context.Context, timeout time.Duration, refresh func(context.Context)) {
	st := &c.models
	st.ZshrcRefreshing = true
	go func() {
		live, _ := devicelist.LiveContext(ctx)
		ctx, cancel := context.WithTimeout(context.WithoutCancel(c.host.WithoutRequestDeviceMemo(live)), timeout)
		defer cancel()
		defer func() {
			st.ZshrcMu.Lock()
			again := st.ZshrcRefreshAgain
			st.ZshrcRefreshing, st.ZshrcRefreshAgain = false, false
			st.ZshrcMu.Unlock()
			if again {
				c.refreshZshrcLaunchers(ctx, true)
			}
		}()
		refresh(ctx)
	}()
}

// ZshrcLaunchers is every machine's rc-file launchers (~/.zshrc, ~/.bashrc) in the machines' order: as last seen (an
// offline one's from the last time, kept in settings launchers.zshrc), or asked of the online nodes again first
// (refresh, or nothing seen since the assistant started). Each machine gets
// launcherSyncTimeout, and its Sync says whether its list came in now.
func (c *Component) ZshrcLaunchers(ctx context.Context, refresh bool, only ...string) []ZshrcLaunchers {
	if snapshot, ok := inheritanceSnapshotFrom(ctx); ok {
		return snapshot.launchers
	}
	st := &c.models
	st.ZshrcMu.Lock()
	seen, states := st.Zshrc, st.ZshrcSync
	st.ZshrcMu.Unlock()
	devices := c.host.DeviceList(ctx)
	if len(devices) == 0 {
		// The hub may be between connections. An empty inventory must not warm the launcher cache (#31796).
		return zshrcLauncherSnapshot(devices, seen, states)
	}
	selected := func(d assistantwire.Device) bool { return len(only) == 0 || only[0] == "" || d.ID == only[0] }
	if seen == nil || refresh {
		if slices.ContainsFunc(devices, func(d assistantwire.Device) bool { return selected(d) && d.ExternalInventory }) {
			live, cached := devicelist.LiveContext(ctx)
			externalDevices := devices
			if cached {
				externalDevices = c.host.DeviceList(live)
			}
			// All external workers share this refresh's live inventory and may outlive its caller.
			externalCtx := c.host.WithRequestDevices(c.host.WithoutRequestDeviceMemo(live), externalDevices...)
			for _, d := range externalDevices {
				if selected(d) && d.ExternalInventory {
					c.refreshExternalDirectory(externalCtx, d, false) // never queue behind a slow login shell
				}
			}
		}
		synced := map[string]LauncherListing{}
		updates := map[string]LauncherSync{}
		var mu sync.Mutex
		var wg sync.WaitGroup
		for _, d := range devices {
			if !selected(d) {
				continue
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				res, err := c.ListLaunchersWith(ctx, d, launcherlist.ReadIn("").WithBypass(refresh))
				mu.Lock()
				defer mu.Unlock()
				state := LauncherSync{Machine: d.ID, Name: d.Name, State: "ok"}
				if err != nil {
					state.State, state.Error = launcherSyncState(ctx, err)
				} else {
					synced[d.ID] = res
				}
				updates[d.ID] = state
			}()
		}
		wg.Wait()
		st.zshrcWrite.Lock()
		st.ZshrcMu.Lock()
		seen, states = maps.Clone(st.Zshrc), maps.Clone(st.ZshrcSync)
		st.ZshrcMu.Unlock()
		store := c.host.Store()
		meta := map[string]launcherMeta{}
		loaded := true
		if store != nil {
			if seen == nil {
				_, err := store.Setting(ctx, LaunchersZshrcKey, &seen)
				loaded = err == nil
			}
			_, _ = store.Setting(ctx, launchersMetaKey, &meta)
		}
		if seen == nil {
			// The snapshot can be empty when the store has none and no nodes answer.
			seen = map[string][]proto.Launcher{}
		}
		if states == nil {
			states = map[string]LauncherSync{}
		}
		for _, d := range devices {
			state, asked := updates[d.ID]
			if !asked {
				continue
			}
			if res, ok := synced[d.ID]; ok {
				seen[d.ID] = mergeLauncherSource(seen[d.ID], res.Launchers, false)
				meta[d.ID] = launcherMeta{Shell: res.Shell, RCFile: res.RCFile, SyncedAt: time.Now()}
			}
			if m, ok := meta[d.ID]; ok {
				metadata := launcherSyncMetadata(d, m)
				metadata.State, metadata.Error = state.State, state.Error
				state = metadata
			}
			states[d.ID] = state
		}
		if store != nil && loaded && len(synced) > 0 {
			_ = store.PutSetting(ctx, LaunchersZshrcKey, seen)
			_ = store.PutSetting(ctx, launchersMetaKey, meta)
		}
		st.ZshrcMu.Lock()
		if loaded {
			st.Zshrc, st.ZshrcSync = seen, states
			st.zshrcMissAt, st.zshrcMissStore, st.zshrcMissComparable = time.Time{}, nil, false
		}
		st.ZshrcMu.Unlock()
		st.zshrcWrite.Unlock()
	}
	return zshrcLauncherSnapshot(devices, seen, states)
}
