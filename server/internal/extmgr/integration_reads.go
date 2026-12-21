package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/cliport"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/githubwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/subscriptions"
)

func (h *Manager) IntegrationExtensions(ctx context.Context) ([]assistantwire.IntegrationExtensionRead, error) {
	if !h.ready(ctx) || h.extensions == nil {
		return nil, errAssistantOffline
	}
	snapshots := h.extensions.reg.Snapshots()
	var out []assistantwire.IntegrationExtensionRead
	for _, p := range snapshots {
		out = append(out, integrationExtension(p, h.extensions.summaryView(ctx, p)))
	}
	return out, nil
}

// CapabilityExtensions adds verified host ownership and metadata for the new catalog. Legacy settings
// continue to read live registrations alone.
func (h *Manager) CapabilityExtensions(ctx context.Context) ([]assistantwire.IntegrationExtensionRead, error) {
	if !h.ready(ctx) || h.extensions == nil || h.extensions.loadFailed.Load() {
		return nil, errAssistantOffline
	}
	snapshots, dormant, epochs := h.extensions.reg.CatalogSnapshots()
	out := make([]assistantwire.IntegrationExtensionRead, 0, len(snapshots)+len(dormant))
	for _, p := range snapshots {
		// The module's connector already represents its standard built-in in the catalog.
		id := p.Record.ID
		if builtinModuleConnector(id) && p.Record.Source == extension.SourceBuiltin && p.Record.UsesPublicRuntime() {
			if owner := h.extensions.ownerOf(h.connectors.Get(id)); owner != nil && owner.id == id {
				continue
			}
		}
		view := h.extensions.summaryView(ctx, p)
		item := integrationExtension(p, view)
		item.Blocker = h.extensions.capabilityBlocker(p, view.NodeStatus)
		item.Categories = p.Full.CatalogCategories()
		item.Provider = h.integrationModuleProvider(ctx, p, epochs[id])
		if item.Provider.HotAlias && p.Record.Enabled && !item.Provider.Loaded && item.Availability.State == assistantwire.IntegrationStateAvailable {
			item.Availability = integrationUnavailable(assistantwire.IntegrationReasonNotConnected)
		}
		out = append(out, item)
	}
	for _, row := range dormant {
		item := assistantwire.IntegrationExtensionRead{
			ID: assistantwire.IntegrationResourceID(row.ID), Origin: assistantwire.IntegrationOriginInstalledExtension,
			Availability: assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateModuleOff},
			Dormant:      true, ReadOnly: true,
			Provider: h.installedModuleProvider(ctx, &extension.Extension{Record: row}),
		}
		if manifest, err := extension.Parse(row.Manifest); err == nil {
			item.Name, item.Description = manifest.Name, manifest.Description
			item.Categories, item.Contributions = manifest.CatalogCategories(), manifest.Contributions()
		}
		out = append(out, item)
	}
	return out, nil
}

func (ps *extensions) capabilityBlocker(p *extension.Extension, nodes *ExtensionNodeStatusView) assistantwire.CapabilityReasonCode {
	if p.Record.Source == extension.SourceInstalled && !p.Record.Granted.Covers(p.Full.Permissions) {
		return assistantwire.CapabilityReasonCodeNoPermission
	}
	if auth, known := ps.cachedAuthView(p); known && (auth.State == authSignedOut || auth.State == authExpired) {
		return assistantwire.CapabilityReasonCodeSignedOut
	}
	if nodes != nil && nodes.Offline == nodes.Total {
		return assistantwire.CapabilityReasonCodeDeviceOffline
	}
	return ""
}

func integrationExtension(p *extension.Extension, v ExtensionView) assistantwire.IntegrationExtensionRead {
	origin := assistantwire.IntegrationOriginInstalledExtension
	switch p.Record.Source {
	case extension.SourceBuiltin:
		origin = assistantwire.IntegrationOriginBuiltinExtension
	case extension.SourceHubJSON:
		origin = assistantwire.IntegrationOriginConfiguredExtension
	}
	item := assistantwire.IntegrationExtensionRead{ID: assistantwire.IntegrationResourceID(p.Record.ID), Name: v.Name,
		Origin: origin, Availability: extensionIntegrationState(v.Status), Description: v.Description,
		Contributions: v.Contributes, ReadOnly: p.ReadOnly()}
	for _, ch := range p.Manifest.Channels() {
		if ch.Connector != "" {
			item.ChannelConnectors = append(item.ChannelConnectors, ch.Connector)
		}
	}
	return item
}

func (h *Manager) ProjectModuleAliases(ctx context.Context, view *assistantwire.ModuleSwitchView) error {
	return h.SnapshotModuleAliases(ctx, view, nil)
}

// SnapshotModuleAliases captures exactly the installations used for the approval card.
func (h *Manager) SnapshotModuleAliases(ctx context.Context, view *assistantwire.ModuleSwitchView, approved *extension.BuiltinSwitches) error {
	if h == nil || len(h.opts.BuiltinModuleAliases) == 0 {
		return nil
	}
	if !h.Available() || h.extensions == nil || h.extensions.loadFailed.Load() {
		return errAssistantOffline
	}
	for _, id := range h.opts.BuiltinModuleAliases {
		provider, epoch := h.extensions.reg.SnapshotExactWithSettingsEpoch(id)
		if _, compiled := builtinext.LookupProgram(id); !compiled && provider == nil {
			continue
		}
		set := func(values []string, present bool) []string {
			values = slices.DeleteFunc(slices.Clone(values), func(value string) bool { return value == id })
			if present {
				values = append(values, id)
				slices.Sort(values)
			}
			return values
		}
		slot, reason := h.verifiedInstallation(ctx, provider, epoch)
		if reason != "" {
			if approved != nil {
				return extension.ErrIdentity
			}
			if view.Unavailable == nil {
				view.Unavailable = make(map[assistantwire.CapabilityModuleID]assistantwire.CapabilityReasonCode)
			}
			view.Unavailable[assistantwire.CapabilityModuleID(id)] = reason
			// A legacy disabled entry may only fence a retired producer.
			// Older clients also build switches from the opt-in list.
			view.Disabled = set(view.Disabled, false)
			view.Enabled = set(view.Enabled, false)
			view.OptIn = set(view.OptIn, false)
			view.Loaded = set(view.Loaded, false)
			view.HotReload = set(view.HotReload, false)
			continue
		}
		if approved != nil {
			approved.Capture(slot.provider.Record, slot.epoch)
		}
		view.Disabled = set(view.Disabled, !slot.Enabled())
		view.Enabled = set(view.Enabled, slot.Enabled() && slices.Contains(view.OptIn, id))
		view.Loaded = set(view.Loaded, slot.activeRuntime() != nil)
		view.HotReload = set(view.HotReload, true)
	}
	return nil
}

func (h *Manager) integrationModuleProvider(ctx context.Context, p *extension.Extension, epoch uint64) assistantwire.IntegrationModuleProvider {
	row := p.Record
	if h.isModuleAlias(row.ID) {
		if slot, reason := h.verifiedInstallation(ctx, p, epoch); reason == "" {
			return assistantwire.IntegrationModuleProvider{Module: assistantwire.CapabilityModuleID(row.ID), Official: true, Loaded: slot.activeRuntime() != nil, HotAlias: true}
		}
	}
	switch row.Source {
	case extension.SourceBuiltin:
		switch {
		case h.extensions.isVoice(p):
			return assistantwire.IntegrationModuleProvider{Module: "voice"}
		case row.ID == imessageExtensionID:
			return assistantwire.IntegrationModuleProvider{Module: "imessage"}
		case row.ID == iphoneExtensionID:
			return assistantwire.IntegrationModuleProvider{Module: "phone-extra"}
		case row.UsesPublicRuntime():
			for _, module := range modapi.ExtensionModules() {
				if string(module.ID) == row.ID {
					return assistantwire.IntegrationModuleProvider{Module: assistantwire.CapabilityModuleID(module.ID)}
				}
			}
		}
	case extension.SourceHubJSON:
		if row.ID == h.extensions.voiceConfigID {
			return assistantwire.IntegrationModuleProvider{Module: "voice"}
		}
	case extension.SourceInstalled:
		return h.installedModuleProvider(ctx, p)
	}
	return assistantwire.IntegrationModuleProvider{}
}

func (h *Manager) installedModuleProvider(ctx context.Context, p *extension.Extension) assistantwire.IntegrationModuleProvider {
	spec := func(id string) (string, bool) { return h.marketSpecFor(ctx, id) }
	for _, module := range modapi.ExtensionModules() {
		if approvedModuleProvider(module, p.Record, spec) {
			// A held record has no loaded manifest and cannot serve yet.
			loaded := p.Full != nil && p.Problem == "" && h.moduleProviderOn(module, p)
			return assistantwire.IntegrationModuleProvider{Module: assistantwire.CapabilityModuleID(module.ID), Official: true, Loaded: loaded}
		}
	}
	return assistantwire.IntegrationModuleProvider{}
}

// IntegrationConfiguration reads the group hints of one readable settings form.
func (h *Manager) IntegrationConfiguration(ctx context.Context, id string) ([]string, error) {
	if !h.ready(ctx) || h.extensions == nil {
		return nil, errAssistantOffline
	}
	p := h.extensions.reg.Snapshot(id)
	if p == nil {
		return nil, errors.New("extension settings unavailable")
	}
	var groups []string
	if form := withoutIPhonePhones(p, p.Schema); form != nil {
		for _, field := range form.Fields {
			groups = append(groups, field.Section)
		}
	}
	if !p.ReadOnly() && len(p.Full.Secrets) > 0 {
		groups = append(groups, "")
	}
	return groups, nil
}

// IntegrationChannels uses the installed settings views. The Lark bot is read on its own and the market is on
// the installation path, so neither can delay this read.
func (h *Manager) IntegrationChannels(ctx context.Context) ([]channel.View, error) {
	if !h.ready(ctx) {
		return nil, errAssistantOffline
	}
	out := []channel.View{appChannel(h.botLang(ctx))}
	if v, ok := h.voiceChannel(ctx); ok {
		out = append(out, v)
	}
	for _, pc := range h.extensionChannels() {
		out = append(out, h.extensionChannelView(ctx, pc))
	}
	// A paused independent contribution still has settings and can be addressed through its extension.
	if h.extensions != nil {
		for _, p := range h.extensions.reg.Snapshots() {
			for _, item := range p.Full.Channels() {
				if item.Connector == "" && slices.Contains(p.Record.DisabledContributions, extension.ContributionKey("channel", item.ID)) {
					out = append(out, channel.View{ID: item.ID, Name: item.Name, Kind: item.Kind, Source: channel.SourcePlugin,
						Plugin: p.Record.ID, Installed: true, State: channel.StateDisabled, ReadOnly: p.ReadOnly()})
				}
			}
		}
	}
	return out, nil
}

func (h *Manager) IntegrationConnectors(ctx context.Context) ([]assistantwire.IntegrationConnectorRead, error) {
	return h.integrationConnectors(ctx, false)
}

func (h *Manager) CapabilityConnectors(ctx context.Context) ([]assistantwire.IntegrationConnectorRead, error) {
	return h.integrationConnectors(ctx, true)
}

func (h *Manager) integrationConnectors(ctx context.Context, catalog bool) ([]assistantwire.IntegrationConnectorRead, error) {
	if !h.ready(ctx) || h.connectors == nil {
		return nil, errAssistantOffline
	}
	var out []assistantwire.IntegrationConnectorRead
	for _, c := range h.connectors.All() {
		manifest := c.Manifest()
		status := connector.StatusOf(ctx, c)
		v := assistantwire.IntegrationConnectorRead{ID: assistantwire.IntegrationResourceID(c.ID()), Name: connector.DisplayName(ctx, c),
			Availability: connectorIntegrationState(status), Builtin: !manifest.Proxy,
			StoresData: len(connector.Capabilities(c)) == 0 ||
				manifest.Has(connector.CapArchive) || manifest.Has(connector.CapInbox) || manifest.InboxSwitch}
		if owner := h.extensions.ownerOf(c); owner != nil {
			v.OwnerExtension, v.Builtin = assistantwire.IntegrationResourceID(owner.id), false
		}
		if catalog {
			identifyIntegrationConnector(c, &v)
			switch {
			case status.State == connector.StateNoPermission:
				v.Blocker = assistantwire.CapabilityReasonCodeNoPermission
			case status.Reason == connector.ReasonOffline:
				v.Blocker = assistantwire.CapabilityReasonCodeDeviceOffline
			case status.Reason == connector.ReasonSignedOut:
				v.Blocker = assistantwire.CapabilityReasonCodeSignedOut
			case status.Reason == connector.ReasonMissingDependency:
				v.Blocker = assistantwire.CapabilityReasonCodeMissingDependency
			case status.Reason == connector.ReasonMissingMachine || status.Reason == connector.ReasonBadConfiguration:
				v.Blocker = assistantwire.CapabilityReasonCodeNotConfigured
			}
		}
		out = append(out, v)
	}
	return out, nil
}

// These modules keep their historical settings address when their own program holds the connector slot.
func builtinModuleConnector(id string) bool {
	switch id {
	case mailID:
		return true
	case githubwire.ID:
		_, compiled := builtinext.LookupProgram(id)
		return compiled
	}
	return false
}

func identifyIntegrationConnector(c connector.Connector, row *assistantwire.IntegrationConnectorRead) {
	if id := c.ID(); row.OwnerExtension.String() == id && builtinModuleConnector(id) {
		row.Module, row.OwnerExtension, row.Builtin = assistantwire.CapabilityModuleID(id), "", true
		return
	}
	if row.OwnerExtension == "" {
		if registered, ok := c.(connector.IdentifiedConnector); ok {
			if owner, found := registered.ExtensionIdentity(); found && owner.Extension != "" {
				row.OwnerExtension, row.Builtin = assistantwire.IntegrationResourceID(owner.Extension), false
			}
		}
	}
	if !row.Builtin || row.OwnerExtension != "" {
		return
	}
	if _, ok := c.(cliport.Connector); ok {
		row.Module = "lark"
	}
}

func (h *Manager) IntegrationSubscriptions(ctx context.Context) ([]assistantwire.IntegrationSubscriptionRead, error) {
	if !h.ready(ctx) || h.subs == nil {
		return nil, errAssistantOffline
	}
	list, _, err := h.subs.List(ctx, subscriptions.Filter{})
	if err != nil {
		return nil, err
	}
	out := make([]assistantwire.IntegrationSubscriptionRead, 0, len(list))
	for _, sub := range list {
		push := subscriptions.IsPush(sub) || sub.RecipeOrigin == subscriptions.OriginPush
		name := firstNonEmpty(sub.Label, sub.SourceName)
		if push && name == "" {
			name = i18n.T(h.contextLang(ctx), "subscriptions-pages.list.push_section")
		}
		availability, alert := subscriptionIntegrationState(sub.State)
		var message string
		if alert != "" && sub.Error != nil {
			message = strings.TrimSpace(sub.Error.Message)
		}
		out = append(out, assistantwire.IntegrationSubscriptionRead{ID: assistantwire.IntegrationResourceID(sub.ID), Name: name,
			Connector: assistantwire.IntegrationResourceID(sub.Connector), Extension: assistantwire.IntegrationResourceID(sub.Extension),
			Availability: availability, Push: push, AlertState: alert, AlertMessage: message})
	}
	return out, nil
}

// IntegrationServices describes the host registrations and their provider switches, including dormant routes
// so an existing settings link can report the module state.
func (h *Manager) IntegrationServices(ctx context.Context) []assistantwire.IntegrationServiceRead {
	registrations := h.IntegrationServiceRegistrations(ctx)
	services := make([]assistantwire.IntegrationServiceRead, 0, len(registrations))
	for _, registration := range registrations {
		services = append(services, registration.Read(ctx))
	}
	return services
}

// IntegrationServiceRegistrations reads the host's service addresses without contacting their providers.
func (h *Manager) IntegrationServiceRegistrations(ctx context.Context) []assistantwire.IntegrationServiceRegistration {
	l := h.contextLang(ctx)
	bot := assistantwire.IntegrationServiceRegistration{
		IntegrationServiceRead: assistantwire.IntegrationServiceRead{ID: "feishu-bot", Name: i18n.T(l, "hub-channels.feishu_name"),
			ModuleFeature: "module.lark", Channel: channel.Feishu, Connector: "larkcli", Capability: assistantwire.IntegrationFilterCapabilityChannels},
		Probe: h.integrationBotAvailability,
	}
	if !botport.Available(h.modules()) {
		bot.Availability.State, bot.Probe = assistantwire.IntegrationStateModuleOff, nil
	}
	mail := assistantwire.IntegrationServiceRegistration{
		IntegrationServiceRead: assistantwire.IntegrationServiceRead{ID: "mail", Name: i18n.T(l, "hub-self_settings.title_mail"),
			ModuleFeature: "module.mail", Connector: "mail", Capability: assistantwire.IntegrationFilterCapabilityData, ExternalSources: true},
		Probe: func(ctx context.Context) (assistantwire.IntegrationAvailability, bool) {
			return h.integrationMailAvailability(ctx), false
		},
	}
	if !h.modules().On(mailID) || h.connectors == nil || h.connectors.Get(mailID) == nil {
		mail.Availability.State, mail.Probe = assistantwire.IntegrationStateModuleOff, nil
	}
	services := []assistantwire.IntegrationServiceRegistration{bot, mail}
	if !h.ready(ctx) {
		return services
	}
	if gateway, _ := h.extensions.apiRoute(http.MethodGet, "/api/v1/lark/status"); gateway != nil {
		services = append(services, assistantwire.IntegrationServiceRegistration{
			IntegrationServiceRead: assistantwire.IntegrationServiceRead{ID: "lark", Name: i18n.T(l, "hub-self_settings.title_lark"), Connector: "lark",
				Capability: assistantwire.IntegrationFilterCapabilityData, InboxAndSync: true, ExternalSources: true, LegacyConnectorAlias: true},
			Probe: func(ctx context.Context) (assistantwire.IntegrationAvailability, bool) {
				return integrationLarkGatewayAvailability(ctx, gateway), false
			},
		})
	}
	return services
}

func integrationLarkGatewayAvailability(ctx context.Context, gateway *hubExtension) assistantwire.IntegrationAvailability {
	end, err := gateway.proc.BeginHTTP(ctx)
	if err != nil {
		return integrationReadFailed()
	}
	defer end()
	// The projection route requires full access. The fixed status probe carries that role without a device credential.
	ctx = withPrincipal(ctx, principal{Role: roleFull})
	res, err := larkGatewayRequest(ctx, gateway, "status", nil)
	if err != nil {
		return integrationReadFailed()
	}
	defer res.Body.Close()
	var status struct {
		Configured *bool  `json:"configured"`
		Connected  *bool  `json:"connected"`
		Error      string `json:"error"`
	}
	if res.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(res.Body, larkDefaultMost)).Decode(&status) != nil ||
		status.Configured == nil || status.Connected == nil {
		return integrationReadFailed()
	}
	switch {
	case status.Error != "":
		return integrationUnavailable(assistantwire.IntegrationReasonRuntimeError)
	case !*status.Configured:
		return assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateNeedsSetup, Reason: assistantwire.IntegrationReasonNotConfigured}
	case !*status.Connected:
		return integrationUnavailable(assistantwire.IntegrationReasonNotConnected)
	default:
		return integrationAvailable()
	}
}

func (h *Manager) integrationBotAvailability(ctx context.Context) (assistantwire.IntegrationAvailability, bool) {
	if !h.ready(ctx) {
		return integrationReadFailed(), false
	}
	b := &h.bots
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := h.loadBotsLocked(ctx); err != nil {
		return integrationReadFailed(), false
	}
	appID, _, _, fromConfig, err := h.botCredentialsLocked()
	switch {
	case err != nil:
		return integrationReadFailed(), fromConfig
	case appID == "" || b.set.Owner == nil:
		return assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateNeedsSetup}, fromConfig
	case !b.set.Enabled:
		return assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateDisabled}, fromConfig
	case b.conn == nil || !b.conn.State().Connected:
		return assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateUnavailable, Reason: assistantwire.IntegrationReasonNotConnected}, fromConfig
	default:
		return assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateAvailable}, fromConfig
	}
}

func (h *Manager) integrationMailAvailability(ctx context.Context) assistantwire.IntegrationAvailability {
	if !h.ready(ctx) || h.mail == nil {
		return integrationReadFailed()
	}
	accounts, err := h.mail.ListAccounts()
	switch {
	case err != nil:
		return integrationReadFailed()
	case len(accounts) == 0:
		return assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateNeedsSetup, Reason: assistantwire.IntegrationReasonNotConfigured}
	}
	for _, account := range accounts {
		if account.Status == "error" {
			return assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateUnavailable, Reason: assistantwire.IntegrationReasonRuntimeError}
		}
	}
	return assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateAvailable}
}

func integrationReadFailed() assistantwire.IntegrationAvailability {
	return assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateUnavailable, Reason: assistantwire.IntegrationReasonReadFailed}
}

func integrationAvailable() assistantwire.IntegrationAvailability {
	return assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateAvailable}
}

func integrationUnavailable(reason assistantwire.IntegrationReason) assistantwire.IntegrationAvailability {
	return assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateUnavailable, Reason: reason}
}

func extensionIntegrationState(status string) assistantwire.IntegrationAvailability {
	switch status {
	case "needs_setup":
		return assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateNeedsSetup}
	case "disabled":
		return assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateDisabled}
	case "incompatible":
		return integrationUnavailable(assistantwire.IntegrationReasonIncompatible)
	case host.StateError:
		return integrationUnavailable(assistantwire.IntegrationReasonRuntimeError)
	case host.StateRunning, host.StateStopped:
		return integrationAvailable()
	default:
		return integrationUnavailable(assistantwire.IntegrationReasonNotConnected)
	}
}

// connectorIntegrationState maps a connector's coarse state plus its stable in-process reason to the catalog
// availability. Only a connector the source marks ReasonNeverConfigured is the neutral "connect entry" setup state
// with reason not_configured. A configured source that is offline, revoked, signed out, missing its machine or
// dependency, or misconfigured is an unavailable outage so the Inbox health banner keeps reporting it. Connectors
// that do not provide a granular reason keep the historic coarse needs_setup value without a reason.
func connectorIntegrationState(st connector.Status) assistantwire.IntegrationAvailability {
	switch st.State {
	case connector.StateOK:
		return integrationAvailable()
	case connector.StateStarting:
		return integrationUnavailable(assistantwire.IntegrationReasonNotConnected)
	case connector.StateDisabled:
		return assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateDisabled}
	case connector.StateRateLimited:
		return integrationUnavailable(assistantwire.IntegrationReasonRateLimited)
	case connector.StateNoPermission:
		if st.Reason == connector.ReasonNoPermission {
			return assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateNeedsSetup, Reason: assistantwire.IntegrationReasonNoPermission}
		}
		return assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateNeedsSetup}
	case connector.StateNotConfigured:
		switch st.Reason {
		case connector.ReasonNeverConfigured:
			return assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateNeedsSetup, Reason: assistantwire.IntegrationReasonNotConfigured}
		case connector.ReasonMissingMachine, connector.ReasonBadConfiguration:
			// A configured-but-removed machine or an invalid saved configuration is a live problem, not the connect entry.
			return integrationUnavailable(assistantwire.IntegrationReasonNotConnected)
		default:
			// A connector that has not adopted a granular reason keeps the historic coarse setup state.
			return assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateNeedsSetup}
		}
	case connector.StateNotSignedIn:
		switch st.Reason {
		case connector.ReasonNeverConfigured:
			return assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateNeedsSetup, Reason: assistantwire.IntegrationReasonNotConfigured}
		case connector.ReasonOffline:
			// The computer supplying the login is temporarily offline; reconnect is automatic when it returns.
			return integrationUnavailable(assistantwire.IntegrationReasonNotConnected)
		case connector.ReasonUnauthorized:
			return integrationUnavailable(assistantwire.IntegrationReasonSignedOut)
		case connector.ReasonSignedOut, connector.ReasonMissingDependency, connector.ReasonMissingMachine, connector.ReasonBadConfiguration:
			return integrationUnavailable(assistantwire.IntegrationReasonNotConnected)
		default:
			// No granular reason (a connector that has not adopted Reason yet): preserve the coarse setup state.
			return assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateNeedsSetup}
		}
	default:
		return integrationUnavailable(assistantwire.IntegrationReasonRuntimeError)
	}
}

func subscriptionIntegrationState(state string) (assistantwire.IntegrationAvailability, assistantwire.IntegrationSubscriptionAlertState) {
	switch state {
	case subscriptions.StateOK:
		return integrationAvailable(), ""
	case subscriptions.StateOff:
		return assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateDisabled}, ""
	case subscriptions.StateNeedsRecipe:
		return assistantwire.IntegrationAvailability{State: assistantwire.IntegrationStateNeedsSetup}, assistantwire.IntegrationSubscriptionAlertStateNeedsRecipe
	case subscriptions.StateNotConnected:
		return integrationUnavailable(assistantwire.IntegrationReasonNotConnected), assistantwire.IntegrationSubscriptionAlertStateNotConnected
	case subscriptions.StateRateLimited:
		return integrationUnavailable(assistantwire.IntegrationReasonRateLimited), assistantwire.IntegrationSubscriptionAlertStateRateLimited
	case subscriptions.StateFailing:
		return integrationUnavailable(assistantwire.IntegrationReasonRuntimeError), assistantwire.IntegrationSubscriptionAlertStateFailing
	default:
		return integrationUnavailable(assistantwire.IntegrationReasonRuntimeError), ""
	}
}
