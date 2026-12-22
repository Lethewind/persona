package models

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	gatewayCatalogTTL     = 2 * time.Minute
	gatewayCatalogRetry   = 30 * time.Second
	gatewayDiscoveryRetry = 30 * time.Minute // a gateway without a model endpoint may add one later
	gatewaySyncTimeout    = 3 * time.Second
	gatewaySyncParallel   = 4
)

type gatewayModelCatalog struct {
	Models   []proto.ProviderModel `json:"models"`
	SyncedAt time.Time             `json:"synced_at"`
}

const (
	gatewaySyncing                                         = assistantwire.GatewayModelSyncing
	gatewayReady                                           = assistantwire.GatewayModelReady
	gatewayFailed                                          = assistantwire.GatewayModelFailed
	gatewayUnsupported assistantwire.GatewayModelSyncState = "unsupported" // internal: no model endpoint was found
)

type gatewayModelSync struct {
	State    assistantwire.GatewayModelSyncState `json:"state"`
	SyncedAt time.Time                           `json:"synced_at,omitzero"`
	Unlisted []string                            `json:"unlisted_models,omitempty"`
}

type gatewayModelRefreshes struct {
	mu       sync.Mutex
	byName   map[string]*gatewayModelRefresh
	inFlight int
}

type gatewayModelRefresh struct {
	created, updated time.Time
	done             chan struct{}
	state            assistantwire.GatewayModelSyncState
	next             time.Time
	catalog          *gatewayModelCatalog
}

func gatewayDiscoveryConnection(l StoredLauncher) [10]string {
	return [10]string{l.LaunchBaseURL(), l.Kind, l.AgentType(), l.API, l.Auth, l.ViaMachine, l.Proxy, l.NoProxy, l.KeySealed, l.HeadersSealed}
}

func canSyncGatewayModels(l StoredLauncher) bool {
	if l.ChannelAlias != "" || proto.IsExternalLauncher(l.Name) || checkGateway(l.BaseURL) != nil || l.AgentType() == "agy" {
		return false
	}
	t := probeTarget{base: l.LaunchBaseURL(), Api: l.API}
	return t.modelsEndpoint() == t.endpoint("models")
}

// startGatewayModelRefresh serves warm reads from the last complete catalog. Cold and expired reads share at most
// one refresh per launcher. Work that would exceed the manager's parallel limit can try on a subsequent read.
func (c *Component) startGatewayModelRefresh(ctx context.Context, l StoredLauncher, force bool) (assistantwire.GatewayModelSyncState, *gatewayModelRefresh) {
	if !canSyncGatewayModels(l) {
		return "", nil
	}
	now := time.Now()
	b := &c.gatewayModels
	b.mu.Lock()
	defer b.mu.Unlock()
	if r := b.byName[l.Name]; r != nil {
		if l.Created.Equal(r.created) && l.Updated.Equal(r.updated) {
			if r.state == gatewaySyncing || !force && now.Before(r.next) {
				return r.state, r
			}
		} else if r.state == gatewaySyncing {
			return gatewaySyncing, nil // a save superseded the request; wait for its slot to be returned
		}
	}
	if !force && l.GatewayCatalog != nil && now.Sub(l.GatewayCatalog.SyncedAt) < gatewayCatalogTTL {
		return gatewayReady, nil
	}
	if b.inFlight >= gatewaySyncParallel || ctx.Err() != nil {
		return gatewaySyncing, nil
	}
	if b.byName == nil {
		b.byName = map[string]*gatewayModelRefresh{}
	}
	maps.DeleteFunc(b.byName, func(_ string, r *gatewayModelRefresh) bool {
		return r.state != gatewaySyncing && !now.Before(r.next)
	})
	r := &gatewayModelRefresh{created: l.Created, updated: l.Updated, done: make(chan struct{}), state: gatewaySyncing}
	b.byName[l.Name] = r
	b.inFlight++
	go c.refreshGatewayModels(context.WithoutCancel(c.host.WithoutRequestDeviceMemo(ctx)), l, r)
	return gatewaySyncing, r
}

func (c *Component) refreshGatewayModels(ctx context.Context, l StoredLauncher, r *gatewayModelRefresh) {
	ctx, cancel := context.WithTimeout(ctx, gatewaySyncTimeout)
	defer cancel()
	state, delay := gatewayFailed, gatewayCatalogRetry
	var catalog *gatewayModelCatalog
	t, err := c.ProbeTarget(WithManagedSnapshot(ctx, []StoredLauncher{l}), ProbeInput{Name: l.Name})
	if err == nil {
		result := discoverProviderModels(ctx, t, false)
		models, _ := result["models"].([]proto.ProviderModel)
		models = slices.DeleteFunc(models, func(m proto.ProviderModel) bool { return !proto.ValidModelID(m.ID) })
		if result["error"] == nil && len(models) != 0 && ctx.Err() == nil {
			fresh := &gatewayModelCatalog{Models: models, SyncedAt: time.Now().UTC()}
			if c.saveGatewayCatalog(ctx, l, fresh) {
				catalog, state, delay = fresh, gatewayReady, gatewayCatalogTTL
			}
		} else if result["code"] == "not_found" && len(models) == 0 && l.GatewayCatalog == nil {
			state, delay = gatewayUnsupported, gatewayDiscoveryRetry
		}
	}
	b := &c.gatewayModels
	b.mu.Lock()
	r.catalog, r.state, r.next = catalog, state, time.Now().Add(delay)
	b.inFlight--
	close(r.done)
	b.mu.Unlock()
}

func (c *Component) saveGatewayCatalog(ctx context.Context, fetched StoredLauncher, catalog *gatewayModelCatalog) bool {
	c.models.Mu.Lock()
	publish := false
	defer func() {
		c.models.Mu.Unlock()
		if publish {
			c.PushManaged(context.WithoutCancel(ctx), "")
		}
	}()
	if ctx.Err() != nil {
		return false
	}
	list, err := c.ReadStoredLaunchers(ctx)
	if err != nil {
		return false
	}
	i := slices.IndexFunc(list, func(l StoredLauncher) bool { return l.Name == fetched.Name && l.ChannelAlias == "" })
	if i < 0 || !list[i].Created.Equal(fetched.Created) || !list[i].Updated.Equal(fetched.Updated) ||
		gatewayDiscoveryConnection(list[i]) != gatewayDiscoveryConnection(fetched) {
		return false
	}
	beforeRev := list[i].SavedRev()
	list[i].GatewayCatalog = catalog
	changedResolution := beforeRev != list[i].SavedRev()
	if err := c.PutSetting(ctx, LaunchersManagedKey, persistedLaunchers(list)); err != nil {
		return false
	}
	// Catalog rows stay a manager projection. Only a changed alias resolution changes the delivered Rev and
	// publishes it; an unchanged result neither invalidates pulled node entries nor interrupts running processes.
	c.invalidateGatewayModelRows(fetched.Name)
	publish = changedResolution
	return true
}

// gatewayModelSnapshot can wait briefly for a single provider's refresh. A list never waits on its gateways.
func (c *Component) gatewayModelSnapshot(ctx context.Context, l StoredLauncher, wait, force bool) (StoredLauncher, assistantwire.GatewayModelSyncState) {
	state, refresh := c.startGatewayModelRefresh(ctx, l, force)
	if refresh != nil && (wait || state != gatewaySyncing) {
		select {
		case <-refresh.done:
			if refresh.catalog != nil {
				l.GatewayCatalog = refresh.catalog
			}
			state = refresh.state
		case <-ctx.Done():
		}
	}
	if force && (state == gatewaySyncing || state == gatewayUnsupported) {
		state = gatewayFailed
	}
	return l, state
}

// gatewayModelBindings reads the current choices in one pass for an entire provider list. The active profile's tier
// candidates are usable immediately. A saved profile's inactive choices and superseded record keys do not keep rows.
func (c *Component) gatewayModelBindings(ctx context.Context) map[string][]string {
	byLauncher := map[string][]string{}
	add := func(launcher, model string) {
		if launcher != "" && model != "" {
			byLauncher[launcher] = append(byLauncher[launcher], model)
		}
	}
	records := map[string]ModelRecord{}
	if store, ok := c.host.Store().(SettingsPrefixStore); ok {
		raw, err := store.SettingsPrefix(ctx, ModelKeyPrefix)
		if err != nil {
			return nil
		}
		for key, body := range raw {
			id, ok := modelRecordKeyID(key)
			if !ok || key != ModelRecordKey(id) || !slices.Contains(ModelConfigIDs, id) && !OwnModelRecord(id) && !isExtensionPurpose(id) {
				continue
			}
			var r ModelRecord
			if json.Unmarshal(body, &r) != nil {
				return nil
			}
			records[id] = r
		}
	} else {
		for _, id := range ModelConfigIDs {
			r, err := c.ModelRecord(ctx, id)
			if err != nil {
				return nil
			}
			records[id] = r
		}
	}
	ctx = WithSettingsMemo(ctx)
	for id, record := range records {
		b := record.Binding
		if b.Model != "" && b.Provider == "" {
			var err error
			switch {
			case IsTaskPurpose(id):
				var parent assistantwire.ModelBinding
				parent, err = c.ResolveModel(ctx, "assistant")
				b.Provider = parent.Provider
			case isExtensionPurpose(id):
				var parent assistantwire.ModelBinding
				parent, err = c.ResolveModel(ctx, "kb")
				b.Provider = parent.Provider
			default:
				b, err = c.ResolveModelRecord(ctx, id, &record)
			}
			if err != nil {
				return nil
			}
		}
		if launcher, ok := strings.CutPrefix(b.Provider, "launcher."); ok {
			add(launcher, b.Model)
		}
		if record.Candidates != nil && record.Candidates.Mode == CandidatesCustom {
			for _, b := range record.Candidates.Custom {
				if launcher, ok := strings.CutPrefix(b.Provider, "launcher."); ok {
					add(launcher, b.Model)
				}
			}
		}
		for _, fb := range record.FallbackList() {
			if launcher, ok := strings.CutPrefix(fb.Provider, "launcher."); ok {
				add(launcher, fb.Model)
			}
		}
	}
	profile, err := c.ActiveTiers(ctx)
	if err != nil {
		return byLauncher
	}
	if profile != nil {
		for _, tier := range profile.Tiers {
			for _, candidate := range tier.List() {
				launcher := candidate.Launcher
				if name, ok := proto.ShellChannelLauncher(candidate.Channel); ok {
					launcher = name
				}
				add(launcher, candidate.Model)
			}
		}
	}
	return byLauncher
}

// reconcileGatewayCatalog keeps the gateway's order and the user's edited metadata. Manual entries survive as
// entered. An active binding can name a model that was never saved in the list, so materialize that row too.
func reconcileGatewayCatalog(l StoredLauncher, bindings []string) ([]proto.ProviderModel, []string) {
	if l.GatewayCatalog == nil || len(l.GatewayCatalog.Models) == 0 {
		return l.Models, nil
	}
	saved := savedProviderModels(l)
	listed := make(map[string]bool, len(l.GatewayCatalog.Models))
	rows := make([]proto.ProviderModel, 0, len(l.GatewayCatalog.Models))
	vocab := ProviderEffortVocab(l.Kind, l.AgentType())
	for _, m := range l.GatewayCatalog.Models {
		listed[m.ID] = true
		if previous, ok := saved[m.ID]; ok {
			if previous.Manual {
				rows = append(rows, previous)
				continue
			}
			m.Name = cmp.Or(previous.Name, m.Name)
			m.ContextWindow = cmp.Or(previous.ContextWindow, m.ContextWindow)
			if len(previous.Efforts) > 0 || previous.DefaultEffort != "" {
				m.Efforts, m.DefaultEffort = previous.Efforts, previous.DefaultEffort
			}
			m = mergeModelMeta(m, previous)
		}
		rows = append(rows, SettleSavedEfforts(m, vocab))
	}
	for _, m := range l.Models {
		if m.Manual && m.ID != "" && !listed[m.ID] {
			rows = append(rows, m)
		}
	}
	bound := map[string]bool{}
	for _, id := range append([]string{l.Model, l.SmallModel, l.SubagentModel, l.CustomModel, l.OpusModel, l.SonnetModel, l.HaikuModel, l.FableModel}, bindings...) {
		if !listed[id] {
			// Tier names can be aliases for the concrete model stored in the provider's corresponding slot.
			if resolved, err := resolveAPITierAlias(l, id); err == nil {
				id = resolved
			}
		}
		if id != "" && !listed[id] {
			bound[id] = true
		}
	}
	var unlisted []string
	for _, id := range slices.Sorted(maps.Keys(bound)) {
		if !(l.MessagesBase() && !l.DisableOneMillionSuffix && listed[proto.TrimModelWindow(id)]) {
			unlisted = append(unlisted, id)
		}
		m := saved[id]
		if !m.Manual {
			m.ID = id
			rows = append(rows, m)
		}
	}
	return rows, unlisted
}

// UnlistedGatewayModel reports whether the last complete gateway catalog omits model. An empty model checks the
// launcher's default. A missing or empty catalog is unknown, not proof that a configured model was withdrawn.
// The returned string is the configured model checked, including a launcher default used for an empty input.
func UnlistedGatewayModel(l StoredLauncher, model string) (string, bool) {
	model = cmp.Or(strings.TrimSpace(model), strings.TrimSpace(l.Model))
	if model == "" || l.GatewayCatalog == nil || len(l.GatewayCatalog.Models) == 0 {
		return model, false
	}
	listed := func(id string) bool {
		return slices.ContainsFunc(l.GatewayCatalog.Models, func(m proto.ProviderModel) bool { return m.ID == id })
	}
	resolved := model
	if !listed(resolved) {
		// Use the launcher's existing tier aliases; this check adds no alias vocabulary of its own.
		if alias, err := resolveAPITierAlias(l, resolved); err == nil {
			resolved = alias
		}
	}
	if listed(resolved) || l.MessagesBase() && !l.DisableOneMillionSuffix && listed(proto.TrimModelWindow(resolved)) {
		return model, false
	}
	return model, true
}

// UnlistedGatewayCandidate resolves an accepted family or catalog alias before checking the saved gateway catalog.
// Unknown catalogs and launchers stay unknown; an empty candidate model still checks the launcher's default.
func (c *Component) UnlistedGatewayCandidate(ctx context.Context, machine, launcher, model string) (string, bool) {
	l, ok := c.ManagedNamed(ctx, launcher)
	if !ok {
		return "", false
	}
	if l.GatewayCatalog != nil && len(l.GatewayCatalog.Models) > 0 && strings.TrimSpace(model) != "" {
		if resolved, offered := c.ResolveCandidateModel(ctx, machine, launcher, model); offered {
			model = resolved
		}
	}
	return UnlistedGatewayModel(l, model)
}

// unlistedFallbackTarget judges only an automatic target/default choice. Expansion carries a caller's forced model
// into targets that do not pin their own; a different pinned model remains subject to the catalog check.
func unlistedFallbackTarget(stored []StoredLauncher, target proto.FallbackTarget, forcedModel string) (string, bool) {
	if forced, model := strings.TrimSpace(forcedModel), strings.TrimSpace(target.Model); forced != "" && (model == "" || model == forced) {
		return "", false
	}
	name, ok := strings.CutPrefix(target.Provider, "launcher.")
	if !ok {
		return "", false
	}
	for _, l := range stored {
		if l.Name == name {
			return UnlistedGatewayModel(l, target.Model)
		}
	}
	return "", false
}

// A node's CLI cache can still contain rows from an older gateway report. Keep its default and typed choice and
// the rows whose concrete model still belongs to this provider (including an actively bound one).
func gatewayLauncherModelRows(res proto.LauncherModels, l StoredLauncher) proto.LauncherModels {
	allowed := savedProviderModels(l)
	allows := func(id string) bool {
		_, ok := allowed[id]
		if !ok && l.MessagesBase() && !l.DisableOneMillionSuffix {
			_, ok = allowed[proto.TrimModelWindow(id)]
		}
		return ok
	}
	res.Models = slices.DeleteFunc(slices.Clone(res.Models), func(row proto.AgentModel) bool {
		return !row.Default && !row.Custom && !allows(cmp.Or(row.Resolved, row.ID)) && !allows(row.ID)
	})
	return res
}

func (c *Component) gatewayLauncherView(l StoredLauncher, state assistantwire.GatewayModelSyncState, bindings func() map[string][]string) LauncherView {
	v := c.launcherView(l)
	if state == "" || state == gatewayUnsupported && l.GatewayCatalog == nil {
		return v
	}
	v.ModelSync = &gatewayModelSync{State: state}
	if l.GatewayCatalog != nil {
		v.ModelSync.SyncedAt = l.GatewayCatalog.SyncedAt
		if active := bindings(); active != nil {
			rows, unlisted := reconcileGatewayCatalog(l, active[l.Name])
			v.ModelSync.Unlisted = unlisted
			// The catalog is the offered universe, not the selection. Expose it separately and keep Models the
			// durable checked set, enriched with the fresh catalog metadata. Returning the whole catalog as Models
			// made every gateway model render as checked to clients built on the pre-catalog contract (#25509).
			v.CatalogModels = rows
			v.Models = selectedGatewayModels(l, rows)
		} else {
			v.ModelSync.State = gatewayFailed
		}
	}
	return v
}

// selectedGatewayModels returns the provider's saved selection in saved order, refreshing each row's metadata from
// the reconciled catalog row when present. It never adds catalog-only models: the catalog is exposed separately as
// CatalogModels so clients can render the available universe without treating it as the checked set.
func selectedGatewayModels(l StoredLauncher, reconciled []proto.ProviderModel) []proto.ProviderModel {
	byID := make(map[string]proto.ProviderModel, len(reconciled))
	for _, m := range reconciled {
		byID[m.ID] = m
	}
	selected := make([]proto.ProviderModel, 0, len(l.Models))
	seen := map[string]bool{}
	for _, m := range l.Models {
		if m.ID == "" || seen[m.ID] {
			continue
		}
		seen[m.ID] = true
		if r, ok := byID[m.ID]; ok {
			selected = append(selected, r)
		} else {
			selected = append(selected, m)
		}
	}
	return selected
}

// offeredGatewayModels is the set a usage surface (chat / new-Agent picker) may offer: the durable checked
// selection in saved order, enriched from the reconciled catalog, plus models currently pinned by a purpose
// binding or a default/tier slot so an in-use model never disappears from the picker. Catalog-only models the
// user has not checked are excluded.
func offeredGatewayModels(l StoredLauncher, reconciled []proto.ProviderModel, activeBindings []string) []proto.ProviderModel {
	byID := make(map[string]proto.ProviderModel, len(reconciled))
	for _, m := range reconciled {
		byID[m.ID] = m
	}
	pinned := map[string]bool{}
	for _, id := range activeBindings {
		if id != "" {
			pinned[id] = true
		}
	}
	for _, id := range []string{l.Model, l.SmallModel, l.SubagentModel, l.CustomModel, l.OpusModel, l.SonnetModel, l.HaikuModel, l.FableModel} {
		if id != "" {
			pinned[id] = true
		}
	}
	out := make([]proto.ProviderModel, 0, len(l.Models)+len(pinned))
	seen := map[string]bool{}
	add := func(m proto.ProviderModel) {
		if m.ID == "" || seen[m.ID] {
			return
		}
		seen[m.ID] = true
		out = append(out, m)
	}
	for _, m := range l.Models {
		if r, ok := byID[m.ID]; ok {
			add(r)
		} else {
			add(m)
		}
	}
	for _, r := range reconciled {
		if pinned[r.ID] {
			add(r)
		}
	}
	return out
}

func (c *Component) writeGatewayLauncherView(w http.ResponseWriter, ctx context.Context, l StoredLauncher, force bool) {
	wait, cancel := context.WithTimeout(ctx, gatewaySyncTimeout+time.Second)
	defer cancel()
	l, state := c.gatewayModelSnapshot(wait, l, true, force)
	v := c.gatewayLauncherView(l, state, func() map[string][]string { return c.gatewayModelBindings(ctx) })
	apierr.WriteJSON(w, map[string]any{"launcher": c.withKeyMachines(ctx, []LauncherView{v})[0]})
}
