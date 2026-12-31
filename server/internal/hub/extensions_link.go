package hub

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/causaltrace"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/extwire"
	devicerelay "github.com/nwverse/persona/server/internal/hub/device/relay"
	"github.com/nwverse/persona/server/internal/hub/extterminal"
	"github.com/nwverse/persona/server/internal/hub/federation/voice"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/hub/personas"
	"github.com/nwverse/persona/server/internal/hub/push"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
	"github.com/nwverse/persona/server/internal/hub/taskcaps"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The extensions, the connectors and the bots are the manager's (internal/extmgr, docs/extensions/extensions.md "Who owns what"): the
// registry, the programs, their secrets and tokens, every source, mail, the Feishu and WeChat bots. The hub relays:
//
//   - the apps' requests on their routes (extwire.Routes, the admin UI's /api/v1/admin/extensions…, and the parts of
//     the API the running extensions serve, the report's APIs) go to the manager over a relay stream as they are, so
//     an extension's SSE or WebSocket streams as it did; who asked goes with them (extwire.Header*);
//   - an extension's token on one of the hub's own routes is the manager's to judge (extensions.authorize);
//   - what the hub's own features need of them (the MCP tools of connectors, Cua and ego, a voice extension's
//     models, a quota, the presets) is asked over the bus (extensions.hub_call);
//   - what it shows of them (features, the extensions' prefixes, Cua's and ego's state on each machine) is the
//     manager's last report (extensions.report), kept while the manager is away, as are the last answers of the GET
//     routes the apps draw from (extwire.KeptRoutes).
//
// While the manager is away the routes answer 503 assistant_offline (the kept GETs their last answer).

// extLink is what the hub keeps of the manager's extensions.
type extLink struct {
	report atomic.Pointer[extwire.Report] // the assistant's
	// savePending is the latest assistant report not written yet. One save worker runs at a time, with at most one
	// trailing report coalesced behind its write; the manager bus loop only replaces savePending.
	saveMu          sync.Mutex
	savePending     *extwire.Report
	saveRunning     bool
	saveBeforeBegin func() // tests: runs between popping savePending and calling quiesce.beginOrDefer
	// reports are the other managers' (manager_state.go).
	reportsMu sync.Mutex
	reports   map[string]*extwire.Report
	keptMu    sync.Mutex
	kept      map[string]keptAnswer // GET path?query → its last answer
	// calls are the requests being relayed, by caller, so a revoked device's end (extension_calls.go).
	calls relayedCalls
	// voiceCalls tracks active live voice WebSockets per (manager, extension, paired device); the
	// registry and its rules are owned by hub/federation/voice (voice_origin.go).
	voiceCalls voice.Calls
	// relays are the relay streams kept open to each manager between requests (extensions_relays.go).
	relays               relayPools
	webBundleOwnerProofs sync.Map // proof -> webBundleOwnerAdmission
	looks                personas.LookCache[*personaPackage]
	// Hub.mu serializes this event with phone registration and disconnect.
	phoneReady taskcaps.PhoneReadiness[*client]
}
type keptAnswer struct {
	header http.Header
	body   []byte
}

// keptMost bounds a kept answer.
const keptMost = 4 << 20

const relayWriteIdleTimeout = 30 * time.Second

func init() {
	handleBusEvent(extwire.EventReport, func(h *Hub, c *busConn, params json.RawMessage) {
		var r extwire.Report
		if err := json.Unmarshal(params, &r); err != nil {
			h.logf("bus: [%s] extensions.report: %v", c.ident.ID, err)
			return
		}
		// Each manager's report is its own; what the hub shows is all of them merged (manager_state.go).
		from := c.managerID()
		before := h.extReport()
		old := h.keepExtReport(from, &r)
		var oldBots []extwire.BotIdentity
		var oldModules []extwire.ModuleProvider
		if old != nil {
			oldBots = old.BotIdentities
			oldModules = old.Modules
		}
		if !slices.Equal(oldBots, r.BotIdentities) {
			h.managersChanged()
		} else if !slices.Equal(oldModules, r.Modules) {
			h.tellManagers()
		}
		after := h.extReport()
		h.errorReportsChanged() // error_reports came or went (error_reports.go)
		if old == nil || !slices.Equal(before.Features, after.Features) || !machineExtrasEqual(before.Machines, after.Machines) {
			h.broadcastMachines()
		}
		h.looksReported(before, after) // the extensions' looks (looks.go)
		if r.PushGradingDeclared {
			h.push.ReconcileLayer(from, r.PushGradingExtensions)
		}
		if h.store != nil && from == assistantwire.AssistantID { // kept across a restart: the assistant's
			h.queueExtReportSave(r)
		}
	})
}
func init() {
	handleBusEvent(extwire.EventLooksGone, func(h *Hub, _ *busConn, params json.RawMessage) {
		var g extwire.LooksGone
		if json.Unmarshal(params, &g) == nil {
			go h.looksGone(context.Background(), g.IDs)
		}
	})
}

// extReportKey keeps the manager's last report across a hub restart (the hub's own key).
const extReportKey = "hub.extensions_report"

// extReportStoreTimeout bounds one report write; the settings pool has no statement_timeout of its own.
const extReportStoreTimeout = push.DeviceStoreTimeout

// queueExtReportSave persists only the assistant's latest report, after its in-memory changes and broadcasts were
// made in the bus loop. While a write is out, every report replaces the one pending behind it: N reports make at most
// that write and one trailing write. A failure is logged and dropped, not retried in a loop; the next report tries.
func (h *Hub) queueExtReportSave(r extwire.Report) {
	r = personas.StripExtReportLooksForStore(r)
	h.ext.saveMu.Lock()
	h.ext.savePending = &r
	if h.ext.saveRunning {
		h.ext.saveMu.Unlock()
		return
	}
	h.ext.saveRunning = true
	h.nodeWorkers.Add(1)
	h.ext.saveMu.Unlock()
	go h.saveExtReports()
}
func (h *Hub) saveExtReports() {
	defer h.nodeWorkers.Done()
	for {
		h.ext.saveMu.Lock()
		r := h.ext.savePending
		h.ext.savePending = nil
		h.ext.saveMu.Unlock()
		if r != nil {
			if hook := h.ext.saveBeforeBegin; hook != nil {
				hook()
			}
			// A snapshot refuses new writes; publish the deferred report and
			// clear saveRunning atomically with quiesce.mu so resume cannot
			// observe saveRunning==true and miss it (quiesce.go).
			if !h.quiesce.beginOrDefer(func() {
				h.ext.saveMu.Lock()
				if h.ext.savePending == nil {
					h.ext.savePending = r
				}
				h.ext.saveRunning = false
				h.ext.saveMu.Unlock()
			}) {
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), extReportStoreTimeout)
			err := h.store.PutSetting(ctx, extReportKey, personas.StripExtReportLooksForStore(*r))
			cancel()
			h.quiesce.end()
			if err != nil {
				h.logf("extensions: keep the report: %v", err)
			}
		}
		h.ext.saveMu.Lock()
		if h.ext.savePending == nil {
			h.ext.saveRunning = false
			h.ext.saveMu.Unlock()
			return
		}
		h.ext.saveMu.Unlock()
	}
}

// resumeExtReportSave writes a report left pending by a snapshot's pause.
func (h *Hub) resumeExtReportSave() {
	h.ext.saveMu.Lock()
	if h.ext.savePending == nil || h.ext.saveRunning {
		h.ext.saveMu.Unlock()
		return
	}
	h.ext.saveRunning = true
	h.nodeWorkers.Add(1)
	h.ext.saveMu.Unlock()
	go h.saveExtReports()
}

// loadExtReport is the report kept before the hub restarted, until the manager reports again.
func (h *Hub) loadExtReport(ctx context.Context) {
	if h.store == nil {
		return
	}
	var r extwire.Report
	if ok, err := h.store.Setting(ctx, extReportKey, &r); err == nil && ok {
		h.ext.report.CompareAndSwap(nil, &r)
	}
	h.errorReportsChanged()
}
func machineExtrasEqual(a, b map[string]extwire.MachineExtras) bool {
	if len(a) != len(b) {
		return false
	}
	for k, x := range a {
		y, ok := b[k]
		if !ok || string(x.Computer) != string(y.Computer) || string(x.Browser) != string(y.Browser) || string(x.IPhone) != string(y.IPhone) ||
			!desktopEqual(x.Desktop, y.Desktop) || x.ScreenPort != y.ScreenPort {
			return false
		}
	}
	return true
}
func desktopEqual(a, b *proto.Desktop) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.VNC == b.VNC &&
		a.Port == b.Port &&
		a.Version == b.Version &&
		slices.Equal(a.SecurityTypes, b.SecurityTypes) && a.ScreenVideo.Equal(b.ScreenVideo) &&
		a.Checked.Equal(b.Checked)
}

// features are the hub's features with those of the extensions serving part of the API.
func (h *Hub) features() []string {
	out := append(slices.Clone(proto.Features), proto.FeatureSnapshotPages, featureSessionsList, featureSessionsLookup, featureSessionsPaneSource, featureSessionsManager, featureSessionsPageCounts,
		featureSessionsSearch, featureAgentsPageCounts, featureAgentsProviderOR, featureSessionsHierarchy, featureSessionsCrossMachineHierarchy, featureSessionsCatalog, featureSessionsTodo, featureSessionsQuickFilters, featureSessionsJustFinished, featureSessionsAgentIntroduced, featureSessionsBackgroundUnread, featureSessionsAgentsOnly, featureMachineRename, featureMachineRemove, featureDesktopUnregister, nodeproto.MCPWait, "starred_messages", "message_reactions", extwire.FeatureExtTerminal)
	out = append(out, "hub_changelog")
	if terminalLocalOutputEnabled() {
		out = append(out, devicewire.CapabilityTerminalOutput, featureTerminalReplay)
	}
	out = append(out, h.agentSessionArchiveFeatures()...)
	out = append(out, h.agentAutonameFeatures()...)
	out = append(out, h.sessionsManagerFeatures()...)
	_, defaultManager, defaultOnline, _ := h.defaultManagerFeaturesState()
	out = append(out, assistantwire.ManagerFeatures(defaultOnline, defaultManager.Capabilities, assistantwire.BeforeDefaultManager)...)
	out = append(out, h.assistantSearchFeatures()...)
	if h.defaultManagerNames(assistantwire.CapabilityConversationTopics) {
		out = append(out, assistantwire.CapabilityConversationTopics)
	}
	out = append(out, h.assistantPagesFeatures()...)
	out = append(out, h.taskContractsFeatures()...)
	if owner, capabilities := h.placementManager(h.uiPlacementsOwner()); owner != nil {
		out = append(out, assistantwire.UIPlacementCapabilities(capabilities)...)
	}
	out = h.appendDefaultManagerFeatures(out)
	out = append(out, assistantwire.ManagerFeatures(defaultOnline, defaultManager.Capabilities, assistantwire.AfterDefaultManager)...)
	for _, capability := range []string{
		assistantwire.CapabilityAssistantSegments, assistantwire.CapabilityAssistantNewSegment, assistantwire.CapabilityAssistantDirectionClear, assistantwire.CapabilityAssistantTimelineV1,
		assistantwire.CapabilityExecutionPools, assistantwire.CapabilityFeatureChannels, assistantwire.CapabilityQuickActions,
		assistantwire.CapabilityEntityLinks, assistantwire.CapabilityConversationOrganize, assistantwire.CapabilityDirectionSessions,
		assistantwire.CapabilityExternalQuietMessages, assistantwire.CapabilityTaskInput, assistantwire.CapabilityModelRoles, assistantwire.CapabilityRemoteImages,
	} {
		if h.defaultManagerNames(capability) {
			out = append(out, capability)
		}
	}
	out = append(out, h.assistantStartServiceTierFeatures()...)
	out = append(out, h.todoViewFeatures()...)
	out = append(out, h.todoRevisionFeatures()...)
	out = append(out, h.todoListNotesFeatures()...)
	out = append(out, h.todoRelatedConversationFeatures()...)
	out = append(out, h.todoDecisionLaterFeatures()...)
	out = append(out, h.todoAsksFeatures()...)
	out = append(out, h.todoTimelineFeatures()...)
	out = append(out, h.todoImageFeatures()...)
	out = append(out, h.allManagersFeature(assistantwire.CapabilityPlanPermissionPreview, assistantwire.CapabilityHandoffImages, assistantwire.CapabilityAssistantAsideImages, assistantwire.CapabilityDecisionReplyImages)...)
	out = append(out, h.previewOriginFeatures()...)
	out = append(out, h.sandboxOriginFeatures()...)
	// The assistant's card interfaces, always on (docs/assistant/assistant-views.md, #5509): assistant_views is declarative
	// actions (expected_version), live cards and transcript cards; assistant_html_bridge is …/html-actions. Neither says
	// a client may run HTML: that is each platform's own security sign-off, else fallback.
	out = append(out, "assistant_views", "assistant_html_bridge")
	for _, f := range h.extReport().Features {
		if isModuleFeature(f) {
			continue // only the default manager's hello and its approved providers (reportedModules) publish module presence
		}
		if assistantwire.ManagerOnlyFeature(f) {
			continue // declared in assistantwire: only the default manager's hello can promise these
		}
		if assistantwire.IsUIPlacementCapability(f) {
			continue // only the public owner's current Manager capability enables the Hub contract
		}
		switch f {
		case devicewire.CapabilityTerminalOutput, featureTerminalReplay:
			continue // only the Hub's opt-in enables the local terminal protocol
		case assistantwire.CapabilityNavigationSidebarVisibilityV1, assistantwire.CapabilityNavigationSidebarVisibilityV2, assistantwire.CapabilityTaskContracts, assistantwire.CapabilityTaskWriteRoutes, assistantwire.CapabilityTaskSearch, assistantwire.CapabilityTaskSummaryV2, assistantwire.CapabilityTaskConversationFilter, assistantwire.CapabilityTaskRounds, assistantwire.CapabilityTaskWriteAckV2, assistantwire.CapabilityTodoListNotes, assistantwire.CapabilityTodoRelatedConversation, assistantwire.CapabilityModelRoles, assistantwire.CapabilityHandoffImages, assistantwire.CapabilityAssistantAsideImages, assistantwire.CapabilityDecisionReplyImages, assistantwire.CapabilityFeatureChannels, assistantwire.CapabilityChannelProxyPreserve, assistantwire.CapabilityAssistantTimelineV1, assistantwire.CapabilityQuickActions:
			continue // reserved for negotiation with the live managers
		case assistantwire.CapabilityExecutionPools, assistantwire.CapabilityEntityLinks,
			assistantwire.CapabilityAssistantSegments, assistantwire.CapabilityAssistantNewSegment, assistantwire.CapabilityAssistantDirectionClear, featureAgentSessionArchives, featureAgentSessionArchiveClose, featureAgentSessionIdleArchive, featureAgentSessionVisibility, featureAgentAutoname,
			assistantwire.CapabilityTaskInput, featureAssistantSearch, featureConversationTopics, featureAssistantPages, featureDirectionSessions, featureQuietExternalMessages, featureAssistantStartServiceTier, featureSessionsSideFold, featureSessionsSpaceOrder, featureRemoteImages, featureTodoView, featureTodoRevision, featureTodoPlaces, featureTodoAsks, featureTodoTimeline, featurePreviewOrigin, featureSandboxOrigin:
			continue // only manager hello can promise fleet archives, requested names, meetings, all-day recordings, chat search, dashboards, direction sessions, start speed, the side-session fold, the space order, remote images, the To-dos view, its answers and its history
		}
		out = taskcaps.AppendIfMissing(out, f)
	}
	return out
}

const managerModulesMarker = taskcaps.ModulesMarker // moduleswitch.Marker, without linking moduleswitch into the hub
func isModuleFeature(f string) bool                 { return taskcaps.IsModuleFeature(f) }

// replaceModuleFeatures keeps the other hello flags and returns a fresh slice for the live roster.
func replaceModuleFeatures(current, modules []string) []string {
	return taskcaps.ReplaceModuleFeatures(current, modules)
}

// appendDefaultManagerFeatures keeps forwarding the live default manager's hello features to older clients.
func (h *Hub) appendDefaultManagerFeatures(out []string) []string {
	id, manager, online, held := h.defaultManagerFeaturesState()
	if !online {
		if len(held) == 0 {
			return out
		}
		return h.reportedModules(id, taskcaps.AppendUnique(out, held))
	}
	if slices.Contains(manager.Capabilities, assistantwire.CapabilityNavigationSidebarVisibilityV1) {
		out = append(out, assistantwire.CapabilityNavigationSidebarVisibilityV1)
	}
	if slices.Contains(manager.Capabilities, assistantwire.CapabilityNavigationSidebarVisibilityV2) {
		out = append(out, assistantwire.CapabilityNavigationSidebarVisibilityV2)
	}
	for _, f := range manager.Features {
		if assistantwire.IsUIPlacementCapability(f) {
			continue // the default Manager does not determine the public layout capability
		}
		switch f {
		case devicewire.CapabilityTerminalOutput, featureTerminalReplay:
			continue // keep the Hub's opt-in authoritative
		case assistantwire.CapabilityNavigationSidebarVisibilityV1, assistantwire.CapabilityNavigationSidebarVisibilityV2, assistantwire.CapabilityAssistantNewSegment, assistantwire.CapabilityExecutionPools, assistantwire.CapabilityEntityLinks, assistantwire.CapabilityTaskContracts, assistantwire.CapabilityTaskWriteRoutes, assistantwire.CapabilityTaskSearch, assistantwire.CapabilityTaskSummaryV2, assistantwire.CapabilityTaskConversationFilter, assistantwire.CapabilityTaskRounds, assistantwire.CapabilityTaskWriteAckV2, assistantwire.CapabilityTodoListNotes, assistantwire.CapabilityTodoRelatedConversation, assistantwire.CapabilityModelRoles, assistantwire.CapabilityHandoffImages, assistantwire.CapabilityAssistantAsideImages, assistantwire.CapabilityDecisionReplyImages, assistantwire.CapabilityFeatureChannels, assistantwire.CapabilityChannelProxyPreserve:
			continue // publish these from negotiated manager capabilities
		}
		out = taskcaps.AppendIfMissing(out, f)
	}
	if slices.Contains(manager.Features, managerModulesMarker) {
		return h.reportedModules(id, out)
	}
	return out
}

// defaultManagerNames reports whether the default manager (the one the recordings' routes go to) is connected and
// named capability in its hello.
func (h *Hub) defaultManagerNames(capability string) bool {
	id, _, _, _ := h.defaultManagerFeaturesState()
	return h.archiveManagerHas(id, capability) == http.StatusOK
}

// managerModuleFeatures is the module list of one manager from the live bus roster.
func (h *Hub) managerModuleFeatures(manager busPresence) []string {
	if mods := taskcaps.ModuleFeatures(manager.Features); len(mods) > 0 {
		return h.reportedModules(manager.ID, mods)
	}
	return nil
}

// moduleChoiceOff reports whether manager id has the module owning capability authoritatively off. It reads that
// manager's hello and approved extension report and applies the single taskcaps rule: a push asks about the manager
// that sent it, a receipt about the one its call is bound to. Core names only the capability a declaration passes.
func (h *Hub) moduleChoiceOff(id, capability string) bool {
	manager, online, _ := h.liveManagerHello(id)
	state := h.moduleStateOf(manager, online)
	moduleID, extension := modapi.ModuleIDForHelloCapability(capability)
	var providers []extwire.ModuleProvider
	if extension {
		if report := h.extReportOf(id); report != nil {
			providers = report.Modules
		}
	}
	return state.ChoiceOff(capability, string(moduleID), extension, providers)
}

// reportedModules applies approved installed providers from a live manager that announced the modules marker
// (#16254). An installed provider decides its flag: on adds it, off removes the built-in flag of the same id.
func (h *Hub) reportedModules(id string, out []string) []string {
	r := h.extReportOf(id)
	if r == nil {
		return out
	}
	return taskcaps.ApplyModuleProviders(out, len(r.Modules),
		func(i int) (string, bool) { return string(r.Modules[i].ID), r.Modules[i].On },
		func(mid string) bool {
			return slices.ContainsFunc(modapi.ExtensionModules(), func(x modapi.ExtensionModule) bool { return string(x.ID) == mid })
		})
}

// extrasOf is machine m's Cua, ego and iPhone state as the manager reports it (each nil when not on), read from one
// report: extReport merges every manager's report each time it is called.
func (h *Hub) extrasOf(m *Machine) (*proto.Computer, *proto.Browser, *proto.IPhone) {
	x, ok := h.extReport().Machines[m.cfg.ID]
	if !ok {
		return nil, nil, nil
	}
	return decodeExtra[proto.Computer](x.Computer), decodeExtra[proto.Browser](x.Browser), decodeExtra[proto.IPhone](x.IPhone)
}
func decodeExtra[T any](raw json.RawMessage) *T {
	if len(raw) == 0 {
		return nil
	}
	var v T
	if json.Unmarshal(raw, &v) != nil {
		return nil
	}
	return &v
}

// screenAllowed: the app may open m's screen (cua or ego is on for it).
func (h *Hub) screenAllowed(m *Machine) bool { return h.extReport().Machines[m.cfg.ID].ScreenPort }

// managerBusCaller binds the manager ID while keeping the hub's bus call policy.
type managerBusCaller struct {
	id   string
	call func(context.Context, string, string, any, any) error
}

func (c managerBusCaller) Call(ctx context.Context, method string, params, out any) error {
	return c.call(ctx, c.id, method, params, out)
}
func (h *Hub) managerCaller(id string) managerBusCaller {
	return managerBusCaller{id: id, call: h.callBus}
}

// extCall asks the default manager what the hub's own features need of the extensions (extwire.Hub*).
func (h *Hub) extCall(ctx context.Context, method string, params, out any) error {
	return h.extCallTo(ctx, h.defaultOwner(ctx), method, params, out)
}

// extCallTo is extCall of manager id's extensions.
func (h *Hub) extCallTo(ctx context.Context, id, method string, params, out any) error {
	return callExtensionManager(ctx, h.managerCaller(id), method, params, out)
}
func callExtensionManager(ctx context.Context, c buswire.Caller, method string, params, out any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	reply, err := buswire.Call(ctx, c, extwire.HubCallMethod, extwire.HubCall{Method: method, Params: raw})
	if err != nil || out == nil || len(reply) == 0 {
		return err
	}
	return json.Unmarshal(reply, out)
}

// phoneReadyLocked runs on registration and on a late hello. Only the live
// socket matters here. Storage and manager writes stay off the socket reader.
func (h *Hub) phoneReadyLocked(c *client, platform string) {
	physical := c.phonePhysical && !clientClosed(c) && !h.socketUnavailableLocked(c)
	if event := h.ext.phoneReady.Register(c, c.device, c.osName(), platform, physical, c.phoneToolNames, time.Now(), randomHex); event != nil {
		go h.emitPhoneToolsReady(event)
	}
}

func (h *Hub) emitPhoneToolsReady(event map[string]string) {
	for _, peer := range h.busRoster() {
		if r := h.extReportOf(peer.ID); peer.Role == bus.RoleManager && r != nil && r.PhoneToolsReady {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			h.emitToExtensionsContext(ctx, peer.ID, "phone.tools.ready", event)
			cancel()
		}
	}
}

// emitToExtensions tells manager owner's extensions something the hub saw about one of its sessions (agent.finished,
// agent.needs_you, agent.changed): only the session's manager's, never another's (ownership.go).
func (h *Hub) emitToExtensions(owner, event string, params any) {
	raw, err := json.Marshal(params)
	if err != nil {
		return
	}
	_ = h.notifyBus(owner, extwire.EventEmit, extwire.Emit{Event: event, Params: raw})
}

// emitToExtensionsContext is emitToExtensions that gives up once ctx ends, while the event still waits for the
// connection's writer: nothing of it is written then (notifyBusContext). An event whose write has begun is written.
func (h *Hub) emitToExtensionsContext(ctx context.Context, owner, event string, params any) {
	raw, err := json.Marshal(params)
	if err != nil {
		return
	}
	_ = h.notifyBusContext(ctx, owner, extwire.EventEmit, extwire.Emit{Event: event, Params: raw})
}

// ---- the routes ----

// extensionRoutesRelayed relays the apps' requests on the manager's routes.
func (h *Hub) extensionRoutesRelayed(api *http.ServeMux) {
	for _, pattern := range extwire.Routes {
		relay := func(w http.ResponseWriter, r *http.Request) { h.relayToManager(w, r, false) }
		if op := extwire.WebBundleRoute(pattern); op != "" {
			relay = func(w http.ResponseWriter, r *http.Request) { h.relayWebBundleOwner(w, r, op) }
		}
		if strings.HasPrefix(pattern, "/api/v1/agents/") || strings.Contains(pattern, " /api/v1/agents/") {
			// Messages to the personal Agents (terminal_controls.go), on both broad and concrete relay patterns.
			relay = h.withoutTerminalControls(relay)
		}
		api.HandleFunc(pattern, relay)
	}
	// The lists: every manager's extensions and sources (ownership_lists.go).
	for pattern, key := range mergedLists {
		if p, ok := strings.CutPrefix(pattern, "GET "); ok && slices.Contains(extwire.Routes, p) {
			api.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
				h.mergeList(w, r, key, func(w http.ResponseWriter, r *http.Request, id string) { h.relayTo(w, r, false, id) })
			})
		}
	}
}

// adminExtensionRoutes relays the admin UI's extension pages (a signed-in admin session).
func (h *Hub) adminExtensionRoutes(mux *http.ServeMux) {
	relay := func(w http.ResponseWriter, r *http.Request) {
		if id, ok := h.owner(w, r, h.byAdminExtension); ok {
			h.relayTo(w, r, true, id)
		}
	}
	for _, pattern := range []string{"/api/v1/admin/extensions", "/api/v1/admin/extensions/", "/api/v1/admin/plugins", "/api/v1/admin/plugins/"} {
		mux.HandleFunc(pattern, relay)
	}
}

// adminUploadPath is where the browser uploads a package (its body is not JSON); legacyAdminUploadPath before #1844.
const (
	adminUploadPath       = "/api/v1/admin/extensions/upload"
	legacyAdminUploadPath = "/api/v1/admin/plugins/upload"
)

// extensionAPIs serves the requests for an extension's part of the API (the report's prefixes): before the hub's own
// routes for a prefix being moved out of the hub (migratablePrefixes: the extension's wins), after them otherwise (an
// extension cannot take the hub's own API). A send it declared a receipt for keeps the hub's receipt, like the hub's
// own sends (GET /api/v1/ops/{id}).
func (h *Hub) extensionAPIs(next http.Handler, mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.EscapedPath()
		if !strings.HasPrefix(path, "/api/v1/") || assistantwire.CoreReservedRecordingRoute(r.Method, path) {
			next.ServeHTTP(w, r)
			return
		}
		seg, under, _ := strings.Cut(strings.TrimPrefix(path, "/api/v1/"), "/")
		named, namedErr := impliedManager(r)
		var ownerID string
		var api *extwire.APIPrefix
		recordingNative := false
		if assistantwire.MigratableRecordingRoute(r.Method, path) {
			// Recording has one native Manager owner. Never let another Manager's recording announcement capture it.
			// A missing candidate announcement still flows through the common receipt/relay path below so body-ID
			// idempotency is identical to the native route.
			managerID, ok := h.owner(w, r, h.byRequest)
			if !ok {
				return
			}
			recordingNative = true
			ownerID, api = h.extAPIOwner(seg, r.Method, path, managerID, "")
		} else if named != "" || h.extPrefixOwner(seg, named, "") != "" {
			def := ""
			if named == "" {
				def = h.defaultOwner(r.Context())
			}
			ownerID, api = h.extAPIOwner(seg, r.Method, path, named, def)
		}
		if api == nil && recordingNative {
			// The native route owns body-ID receipt resolution and relay. Candidate mode's Manager-side handler still
			// refuses the request when no verified candidate generation is available.
			next.ServeHTTP(w, r)
			return
		}
		if api == nil {
			if id := h.componentOwner(seg); id != "" && !hubOwns(mux, seg) {
				if _, pattern := mux.Handler(r); pattern == "" {
					h.relayTo(w, r, false, id)
					return
				}
			}
			next.ServeHTTP(w, r)
			return
		}
		if !slices.Contains(migratablePrefixes, seg) && !assistantwire.MigratableRecordingRoute(r.Method, path) && hubOwns(mux, seg) {
			next.ServeHTTP(w, r)
			return
		}
		// The selected declaration's manager answers. A request naming another manager never crosses to the default
		// or a manager that merely reports the same prefix.
		relay := func(w http.ResponseWriter, r *http.Request) {
			if namedErr != nil {
				writeErrCode(w, http.StatusForbidden, codeOtherManager, namedErr)
				return
			}
			if ownerID != "" && (named == "" || ownerID == named) {
				h.relayTo(w, r, false, ownerID)
				return
			}
			h.relayToManager(w, r, false)
		}
		if _, receipt, ok := assistantwire.RecordingBodyIDReceiptForRequest(r.Method, path); ok {
			h.withBodyIDReceipt(string(receipt.Kind), relay)(w, withManager(r, ownerID))
			return
		}
		if api != nil {
			for _, rc := range api.Receipts {
				if rc.Matches(r.Method, "/"+under) {
					h.withReplyReceipt(string(rc.Kind), relay)(w, r)
					return
				}
			}
		}
		relay(w, r)
	})
}

// migratablePrefixes are the hub's own prefixes an extension may take over while they move out of the hub.
var migratablePrefixes = []string{"lark"}

// hubOwns says whether the hub has any route under /api/v1/<prefix>: probed once per prefix.
func hubOwns(mux *http.ServeMux, prefix string) bool {
	if v, ok := ownedPrefixes.Load(prefix); ok {
		return v.(bool)
	}
	owned := muxOwnsPrefix(mux, prefix)
	ownedPrefixes.Store(prefix, owned)
	return owned
}
func muxOwnsPrefix(mux *http.ServeMux, prefix string) bool {
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete} {
		for _, p := range []string{"/api/v1/" + prefix, "/api/v1/" + prefix + "/", "/api/v1/" + prefix + "/x", "/api/v1/" + prefix + "/x/y"} {
			req, _ := http.NewRequest(method, p, nil)
			if _, pattern := mux.Handler(req); pattern != "" {
				return true
			}
		}
	}
	return false
}

var ownedPrefixes sync.Map

// relayToManager is relayTo the manager r is for: its machine's ({mid}), else the one it names, else the default.
func (h *Hub) relayToManager(w http.ResponseWriter, r *http.Request, admin bool) {
	by := h.byRequest
	if r.PathValue("mid") != "" {
		by = h.byMachine
	}
	if id, ok := h.owner(w, r, by); ok {
		h.relayTo(w, r, admin, id)
	}
}

// relayTo passes r on to manager id over one of its relay streams (a warm one when there is one:
// extensions_relays.go) and streams its answer back. Who asked goes with it in the hub's headers (any the client sent
// are dropped); the hub's credentials stay with the hub. While the manager is away: 503 assistant_offline, or the
// last answer of a kept GET.
func (h *Hub) relayTo(w http.ResponseWriter, r *http.Request, admin bool, id string) {
	guardedApps, guardedRevoke, ok := computerAppsPrecondition(w, r, id)
	if !ok {
		return
	}
	keep := r.Method == http.MethodGet && slices.Contains(extwire.KeptRoutes, r.URL.Path)
	platform := relayedUIPlatform(r)
	caps := extwire.ParseUICapabilities(r.Header.Values(extwire.HeaderUICapabilities))
	key := keptAnswerKey(r, id, platform, caps)
	if _, err := h.bus.handover.Wait(r.Context(), id); err != nil {
		if keep && h.writeKept(w, key) {
			return
		}
		h.writeHandoverHoldErr(w, r, false, err)
		return
	}
	conn := h.busConnOf(id)
	if conn == nil && (id != assistantwire.AssistantID || !h.awaitManagerFor(r.Context(), id, linkManagerWait)) {
		if keep && h.writeKept(w, key) {
			return
		}
		if errors.Is(r.Context().Err(), context.Canceled) {
			w.WriteHeader(statusClientClosedRequest)
			return
		}
		writeErrCode(w, http.StatusServiceUnavailable, assistantwire.CodeAssistantOffline, errAssistantOffline)
		return
	}
	if conn == nil {
		conn = h.busConnOf(id)
	}
	isComponent := conn != nil && conn.ident.Role == bus.RoleComponent
	// Who asked, as the hub's auth found it. Set on the outgoing request in Rewrite, after the proxy has dropped the
	// hop-by-hop headers: set on r, a client's "Connection: X-Persona-…" would make the proxy drop them again.
	p := principalOf(r.Context())
	who := http.Header{}
	set := func(k, v string) {
		if v != "" {
			who.Set(k, v)
		}
	}
	set(extwire.HeaderHub, h.hubID())
	set(extwire.HeaderUIPlatform, platform)
	set(extwire.HeaderUICapabilities, string(caps))
	set(extwire.HeaderWebBundleOwnerProof, webBundleOwnerProofOf(r.Context()))
	if rc := requestClientOf(r.Context()); rc.Platform != "" {
		v := rc.Platform
		if rc.Version != "" {
			v += "/" + rc.Version
		}
		set(extwire.HeaderClient, v)
	}
	set(extwire.HeaderDevice, p.ID)
	set(extwire.HeaderDeviceName, p.Name)
	set(extwire.HeaderRole, p.Role)
	set(extwire.HeaderExtension, p.Extension)
	set(extwire.HeaderScopes, strings.Join(p.Scopes, ","))
	set(extwire.HeaderLang, string(h.requestLang(r)))
	set(extwire.HeaderRemote, remoteIP(r).String())
	if p.PairHash != "" {
		set(extwire.HeaderPaired, "1")
	}
	if h.fromThisMachine(r) {
		set(extwire.HeaderOwner, "1")
	}
	if r.Method == http.MethodPost && (strings.HasSuffix(r.URL.Path, "/login") || strings.HasSuffix(r.URL.Path, "/-/auth/step")) {
		fwd, forwarded := forwardedOf(r)
		secure := r.TLS != nil
		if forwarded {
			secure = fwd.tls
		}
		scheme := "https://"
		if !secure {
			scheme = "http://"
		}
		if secure || (!forwarded && h.sourceOf(r) == sourceLoopback) {
			if origin, ok := extwire.OAuthOrigin(scheme + r.Host); ok {
				set(extwire.HeaderOAuthOrigin, origin)
			}
		}
	}
	if isExtensionLoopbackAuthStartRequest(r) {
		if _, fwd := forwardedOf(r); !fwd && h.sourceOf(r) == sourceLoopback && r.TLS == nil {
			if origin, ok := extwire.LoopbackOriginFromHost(r.Host); ok {
				set(extwire.HeaderLoopbackOrigin, origin)
			}
		}
	}
	if admin {
		set(extwire.HeaderAdmin, "1")
	}
	// Capture the caller's original context before trackRelayed swaps in a child context that credential
	// revocation can cancel: a revoked relay is a server-side failure (502), not a client 499 (ports.go, preview.go).
	origCtx := r.Context()
	// Kept under its caller's credential: revoking a device ends its WebSockets and streams (extension_calls.go).
	r, done := h.trackRelayed(r)
	defer done()
	if !admin {
		doneVoice := h.trackLiveVoiceCall(origCtx, r, id)
		defer doneVoice()
	}
	var rec *keptRecorder
	if keep {
		rec = &keptRecorder{ResponseWriter: w, status: http.StatusOK}
		w = rec
	}
	// What may change the manager's inbox, as in relayHTTP: before it goes, and when it is answered (inbox_answers.go).
	changes := r.Method != http.MethodGet && r.Method != http.MethodHead
	if changes {
		h.inboxAnswers.changed(id)
	}
	pool := h.relayPool(id)
	defer pool.settle()
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme, pr.Out.URL.Host = "http", "manager"
			if isComponent && pr.In.Host != "" {
				pr.Out.Host = pr.In.Host
			} else {
				pr.Out.Host = "manager"
			}
			if guardedRevoke {
				// A legacy manager receives its existing endpoint only after this hub enforced the owner.
				segments := strings.SplitN(pr.Out.URL.EscapedPath(), "/", 8)
				segments[7] = strings.TrimPrefix(segments[7], "revoke/")
				pr.Out.URL.RawPath = strings.Join(segments, "/")
				pr.Out.URL.Path, _ = url.PathUnescape(pr.Out.URL.RawPath)
			}
			for k := range pr.Out.Header {
				if strings.HasPrefix(strings.ToLower(k), "x-persona-") {
					pr.Out.Header.Del(k)
				}
			}
			for k, v := range who {
				pr.Out.Header[k] = v
			}
			pr.Out.Header.Del("Authorization")
			pr.Out.Header.Del("Cookie")
			if keep {
				// Kept replies are replayed to both gzip and identity clients; let Transport negotiate and decode gzip into identity bytes.
				pr.Out.Header.Del("Accept-Encoding")
			}
			if q := pr.Out.URL.Query(); q.Has("token") || q.Has(urlSignParam) { // query credentials stay on the hub
				q.Del("token")
				q.Del(urlSignParam)
				pr.Out.URL.RawQuery = q.Encode()
			}
			pr.Out.Header["X-Forwarded-For"] = nil
		},
		ModifyResponse: func(res *http.Response) error {
			if changes {
				h.inboxAnswers.changed(id)
			}
			if isComponent {
				sanitizeComponentResponse(res)
			}
			if apps, _ := computerAppsRoute(r); apps {
				res.Header.Del(computerAppsOwnerHeader)
				if guardedApps && res.StatusCode >= 200 && res.StatusCode < 300 {
					res.Header.Set(computerAppsOwnerHeader, id)
				}
			}
			if signedURLOf(r.Context()) {
				res.Header.Set("Cache-Control", signedNoStoreHeader)
			}
			return context.Cause(r.Context())
		},
		Transport:     pool,
		FlushInterval: -1,
		ErrorHandler: func(_ http.ResponseWriter, r *http.Request, err error) {
			if changes {
				h.inboxAnswers.changed(id)
			}
			if errors.Is(origCtx.Err(), context.Canceled) {
				w.WriteHeader(statusClientClosedRequest)
				return
			}
			if errors.Is(err, errBusOffline) || h.busConnOf(id) == nil {
				writeErrCode(w, http.StatusServiceUnavailable, assistantwire.CodeAssistantOffline, errAssistantOffline)
				return
			}
			writeErr(w, http.StatusBadGateway, err)
		},
	}
	// Go's HTTP/1 server would close the body as the answer starts, while the proxy may still read it:
	// docs/lessons/server.md, "A reverse proxy behind an HTTP/1 server enables full duplex".
	_ = http.NewResponseController(w).EnableFullDuplex()
	httpauth.ServeRelay(w, r, proxy, relayWriteIdleTimeout)
	if rec != nil && rec.wroteHeader && rec.status == http.StatusOK && !rec.over && rec.header.Get("Content-Encoding") == "" {
		h.ext.keptMu.Lock()
		if h.ext.kept == nil {
			h.ext.kept = map[string]keptAnswer{}
		}
		h.ext.kept[key] = keptAnswer{header: rec.header, body: rec.body}
		h.ext.keptMu.Unlock()
	}
}
func keptAnswerKey(r *http.Request, manager, platform string, caps extwire.UICapabilities) string {
	key := r.URL.Path + "?" + r.URL.RawQuery
	if manager != assistantwire.AssistantID {
		key = manager + " " + key
	}
	if platform != "" {
		key = platform + " " + key
	}
	if caps != "" {
		key = string(caps) + "\x00" + key
	}
	return key
}

// The kept key and the relay must name the same renderer. Older hubs forward
// the diagnostic client header but cannot keep different answers by platform.
func relayedUIPlatform(r *http.Request) string {
	switch r.URL.Path {
	case "/api/v1/extensions/-/ui", "/api/v1/extensions/-/widgets", "/api/v1/plugins/-/ui", "/api/v1/plugins/-/widgets":
		return requestClientOf(r.Context()).uiPlatform(r.URL.Query().Get("platform"))
	default:
		return ""
	}
}

// fromThisMachine says whether r carries the master token over loopback: installing runs code on this machine, so
// only its owner there (`personad extension`) may.
func (h *Hub) fromThisMachine(r *http.Request) bool {
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	return remoteIP(r).IsLoopback() && tok != "" && h.cfg != nil && tok == h.cfg.Token
}

// writeKept answers with the last answer kept for key; false when there is none.
func (h *Hub) writeKept(w http.ResponseWriter, key string) bool {
	h.ext.keptMu.Lock()
	k, ok := h.ext.kept[key]
	h.ext.keptMu.Unlock()
	if !ok {
		return false
	}
	httpauth.WriteKeptResponse(w, k.header, k.body)
	return true
}

// keptRecorder copies what it writes, to keep it.
type keptRecorder struct {
	http.ResponseWriter
	status      int
	header      http.Header
	wroteHeader bool
	body        []byte
	over        bool
}

func (k *keptRecorder) captureHeader(code int) {
	if k.wroteHeader || code < 200 {
		return
	}
	k.wroteHeader = true
	k.status = code
	k.header = k.Header().Clone()
	k.header.Del("X-Request-Id")
	k.header.Del(causaltrace.HeaderTraceID)
}
func (k *keptRecorder) WriteHeader(code int) {
	k.captureHeader(code)
	k.ResponseWriter.WriteHeader(code)
}
func (k *keptRecorder) Write(p []byte) (int, error) {
	k.captureHeader(http.StatusOK)
	if !k.over {
		if len(k.body)+len(p) > keptMost {
			k.over, k.body = true, nil
		} else {
			k.body = append(k.body, p...)
		}
	}
	return k.ResponseWriter.Write(p)
}

// Flush goes through http.ResponseController, as codeWriter.Flush does.
func (k *keptRecorder) FlushError() error {
	return http.NewResponseController(k.ResponseWriter).Flush()
}
func (k *keptRecorder) Flush()                      { _ = k.FlushError() }
func (k *keptRecorder) Unwrap() http.ResponseWriter { return k.ResponseWriter }

// dialManager opens a relay stream manager id serves HTTP on (extwire.AcceptMethod).
func (h *Hub) dialManager(ctx context.Context, id string) (net.Conn, error) {
	if h.busConnOf(id) == nil {
		return nil, errBusOffline
	}
	taken, err := h.handToManagerVia(ctx, relayFor{manager: id}, func(ctx context.Context, relayID string) error {
		_, err := buswire.Call(ctx, h.managerCaller(id), extwire.AcceptMethod, extwire.Accept{ID: extwire.RelayID(relayID)})
		return err
	})
	if err != nil {
		return nil, err
	}
	cctx, cancel := context.WithCancel(context.Background())
	nc := websocket.NetConn(cctx, taken.conn, websocket.MessageBinary)
	rc := &relayConn{Conn: nc, ws: taken.conn, done: func() {
		cancel()
		close(taken.done)
	}}
	go h.pingRelay(cctx, taken.conn, rc)
	return rc, nil
}

// relayConn ends its relay when it is closed.
type relayConn struct {
	net.Conn
	ws   *websocket.Conn
	once sync.Once
	done func()
	// uses counts the requests the transport gave it, idleAt is that count when it last went back to the pool idle
	// (relayPool.RoundTrip): it waits there while they are equal.
	uses, idleAt atomic.Uint64
}

// idle says whether c waits in its pool for a request.
func (c *relayConn) idle() bool { return c.idleAt.Load() == c.uses.Load() }
func (c *relayConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.done)
	return err
}

// pushPayloadAllowed: a push manager from's extensions ask for names only its own machine and session (machine_id,
// session_id: ownsRef), and only a pending card of its own (interaction_id), so it cannot look like another manager's
// question and get the user's answer from the notification.
func (h *Hub) pushPayloadAllowed(from string, payload map[string]any) error {
	machine, _ := payload["machine_id"].(string)
	session, _ := payload["session_id"].(string)
	ix, _ := payload["interaction_id"].(string)
	if !h.ownsRef(from, machine, session) {
		return &rpc.Error{Code: devicewire.CodeNoDevice, Message: "a push about another manager's machine or session"}
	}
	if card, ok := h.reported.cards.Find(ix); ix != "" && (!ok || cmp.Or(card.Manager, assistantwire.AssistantID) != from) {
		return &rpc.Error{Code: devicewire.CodeNoDevice, Message: "a push about another manager's card"}
	}
	return nil
}
func localizedPayload(payloads map[string]map[string]any, lang i18n.Lang) map[string]any {
	return pushburst.LocalizedPayload(payloads, lang)
}

// ---- an extension's token on the hub's own routes ----

// extTokenPrefix starts every extension's token (the manager makes them).
const extTokenPrefix = httpauth.ExtTokenPrefix

// roleExtension is an extension's token.
const roleExtension = "extension"

// authorizeExtension asks the manager whose token tok is and whether it opens r's route on the hub's mux: the
// principal (ok false: no such token), and when it does not open the route, the scope it lacks (opens false).
//
// sure (when ok is false): every manager asked answered that the token is not its own. A manager that timed out or
// is not ready yet gave no verdict, and neither then does this; one not on the bus is not asked (listManagers).
func (h *Hub) authorizeExtension(ctx context.Context, tok string, r *http.Request) (p principal, ok, opens bool, scope string, sure bool) {
	pattern, method, path := "", "", ""
	if h.apiMux != nil && r != nil {
		_, pattern = h.apiMux.Handler(r)
		// The escaped path: the one relayHTTP passes on and the manager serves. Decoded, an escaped dot segment would
		// be cleaned away and the check made on another route than the one the request reaches (#5182).
		method, path = r.Method, r.URL.EscapedPath()
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// The token is one manager's extension's: each is asked, the default first, until one knows it.
	sure = true
	asked := time.Now()
	query := extwire.Authorize{Hash: hashToken(tok), Pattern: pattern, Method: method, Path: path}
	for _, id := range h.listManagers(ctx) {
		c := h.busConnOf(id)
		if c == nil { // the default manager, listed first, may be off the bus
			continue
		}
		a, err := buswire.Call(ctx, c, extwire.AuthorizeMethod, query)
		if err != nil {
			sure = sure && errors.Is(err, errBusOffline)
			continue
		}
		if a.Extension == "" {
			continue
		}
		p = principal{ID: "extension:" + a.Extension, Name: a.Name, Role: roleExtension, Extension: a.Extension, Scopes: a.Scopes,
			Manager: id, extHash: query.Hash, extAt: asked}
		if a.OK {
			p.extAuthConn, p.extOwner = c, a.Owner
			p.notifyInstallation = a.NotifyInstallation
		}
		return p, true, a.OK, a.Scope, true
	}
	return principal{}, false, false, "", sure
}

// tokenHash says whether s is a hash as hashToken makes one.
func tokenHash(s string) bool {
	if len(s) != 2*sha256.Size {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// answerOnly says whether the request comes from an answer-only device (a watch).
func answerOnly(r *http.Request) bool { return principalOf(r.Context()).Role == roleAnswer }

// ---- what the manager asks of the hub (app.call hub.*) ----

// managerCollapseID is the apns-collapse-id of a push a manager asked for with collapse id id: the same id from the same
// manager still replaces its earlier push, but no manager's id replaces another manager's push, one the hub named (a
// to-do's, its update notice) or a notify API caller's, and any id fits APNs' 64 bytes. An empty id stays empty: a push
// of its own.
func managerCollapseID(manager, id string) string {
	if id == "" {
		return ""
	}
	sum := sha256.New()
	sum.Write(binary.AppendUvarint(nil, uint64(len(manager))))
	sum.Write([]byte(manager))
	sum.Write([]byte(id))
	return "ext:" + hex.EncodeToString(sum.Sum(nil)[:16])
}
func (h *Hub) extAppCall(ctx context.Context, from string, p assistantwire.AppCall) (json.RawMessage, bool, error) {
	if p.AppID != extwire.AppHub {
		return nil, false, nil
	}
	var out any
	var err error
	var a struct {
		Interaction   proto.Interaction              `json:"interaction"`
		InteractionID string                         `json:"interaction_id"`
		Resolution    proto.Resolution               `json:"resolution"`
		Payload       map[string]any                 `json:"payload"`
		Payloads      map[string]map[string]any      `json:"payloads"`
		CollapseID    string                         `json:"collapse_id"`
		Devices       []string                       `json:"devices"`
		Purpose       string                         `json:"purpose"`
		Name          string                         `json:"name"`
		Machine       string                         `json:"machine"`
		Sender        string                         `json:"sender"`
		Extension     string                         `json:"extension"`
		Request       json.RawMessage                `json:"request"`
		Origin        *wire.DeviceRelayOriginBinding `json:"origin"`
		OriginProof   string                         `json:"origin_proof"`
		Hash          string                         `json:"hash"`
		Level         string                         `json:"level"`
	}
	if len(p.Params) > 0 {
		if err := json.Unmarshal(p.Params, &a); err != nil {
			return nil, true, err
		}
	}
	switch p.Method {
	case extwire.HubDeviceRelayCall, extwire.HubDeviceRelayCancel:
		relayOrigin, originErr := devicerelay.VerifyOrigin(h.busProofKey(from), from, a.Extension, a.Origin, a.OriginProof)
		if originErr != nil {
			return nil, true, originErr
		}
		if p.Method == extwire.HubDeviceRelayCall {
			out, err = h.deviceRelay.Call(ctx, from, a.Extension, a.Request, relayOrigin, h.phoneKnownForRelay)
		} else {
			out, err = h.deviceRelay.Cancel(from, a.Extension, a.Request, relayOrigin)
		}
	case extwire.HubDeviceRelayDevices:
		out, err = h.deviceRelayDevices(a.Request)
	case extwire.HubPushLocalized:
		if localizedPayload(a.Payloads, i18n.Default) == nil {
			return nil, true, errors.New("hub: push.localized without a payload in any language")
		}
		for _, pl := range a.Payloads {
			if err := h.pushPayloadAllowed(from, pl); err != nil {
				return nil, true, err
			}
		}
		// the manager's extension's: not to the devices that turned that manager's pushes off. Graded P1 unless the manager
		// says P0 or P2 (an extension that stopped and waits for the owner, extmgr extensionPaused).
		level := assistantwire.LevelP1
		if a.Level == assistantwire.LevelP0 || a.Level == assistantwire.LevelP2 {
			level = a.Level
		}
		h.push.SendFromPolicy(from, push.Policy{Kind: push.KindAlert, Level: level, RelatedKey: a.CollapseID, Manager: from},
			func(l i18n.Lang) map[string]any { return localizedPayload(a.Payloads, l) }, managerCollapseID(from, a.CollapseID), nil, push.QuietNone, nil, nil)
		out = map[string]any{}
	case extwire.HubPushBackground:
		if err := h.pushPayloadAllowed(from, a.Payload); err != nil {
			return nil, true, err
		}
		h.push.SendAs(a.Payload, "", "background", "5", func(d push.Device) bool { return slices.Contains(a.Devices, d.DeviceID) })
		out = map[string]any{}
	case extwire.HubMailTargets:
		out = map[string]any{"targets": h.push.MailTargets()}
	case extwire.HubTokenRevoked:
		if !tokenHash(a.Hash) {
			return nil, true, errors.New("hub: extensions.token_revoked without a token's hash")
		}
		h.dropRevokedToken(from, a.Hash)
		out = map[string]any{}
	case extwire.HubMachinesPairLink:
		out, err = h.hubMachinesPairLink(ctx, from, a.Extension, a.Request)
	case extwire.HubMachinesStatus:
		out, err = h.hubMachinesStatus(from, a.Request)
	case extwire.HubViewLinkMint:
		out, err = h.hubViewLinkMint(ctx, p.Params)
	case extwire.HubMachinesExec:
		out, err = extterminal.MachinesExec(ctx, a.Extension, a.Request, cmp.Or(from, h.devicesOwner()), h.execMachines())
	default:
		return nil, true, errors.New("hub: no method " + p.Method)
	}
	if err != nil {
		return nil, true, err
	}
	raw, err := json.Marshal(out)
	return raw, true, err
}
func isExtensionLoopbackAuthStartRequest(r *http.Request) bool {
	if r == nil || r.Method != http.MethodPost {
		return false
	}
	p := r.URL.Path
	return (strings.HasPrefix(p, "/api/v1/extensions/") || strings.HasPrefix(p, "/api/v1/plugins/")) &&
		strings.HasSuffix(p, "/-/auth/loopback")
}

const (
	featureConversationTopics    = assistantwire.CapabilityConversationTopics
	featureDirectionSessions     = assistantwire.CapabilityDirectionSessions
	directionSessionFilingRoute  = "PUT /api/v1/assistant/sessions/{mid}/{sid}/direction"
	featureQuietExternalMessages = assistantwire.CapabilityExternalQuietMessages
	featureRecordingDay          = assistantwire.CapabilityRecordingDay
)
