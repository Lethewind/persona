import Foundation
import Observation
import PersonaModuleAPI
#if os(iOS)
import UIKit
#endif
import PersonaWire

/// One group of paired hubs as the app runs it (docs/protocol/multi-hub.md): its socket, the hello of the hub it is on, and the
/// per-hub things that came with it. The default group's link is the only one until a second group is paired.
@Observable
final class HubLink: Identifiable {
    let group: String
    var id: String { group }
    let live = LiveConnection()
    let larkDisplay = LarkMessageDisplayModel()
    /// Who answered on the socket: the hub's id, name, features and group (its hello).
    private(set) var hello = HubHello()
    /// What the hub listed in its hello beyond the first protocol (`terminal_stream`, `file_upload`…).
    private(set) var features: Set<String> = []
    /// The credential whose authenticated hello supplied these capabilities; nil before the first hello.
    private(set) var surfaceCapabilitiesConfig: ServerConfig?
    /// The group's last Fleet state (hub/liveactivity.go): merged with the other groups' for the Live Activity.
    var fleet: FleetState?
    /// The hub's `desktops` list: Mac apps connected and computers where Persona Link reports you at them (the banner over
    /// the Agents list shows the hub-level group's).
    var desktops: [DesktopDevice] = []
    /// Pinned and muted spaces / agents: each hub keeps its own.
    @ObservationIgnored let pins: PinsStore
    /// Hub-wide Agents display settings (`use_herdr_tab_name`, #13899): each hub keeps its own.
    @ObservationIgnored let agentsDisplay: AgentsDisplayStore
    /// The last good workspace snapshot for this group's @ menus; replaced, never accumulated, and dropped with the link.
    @ObservationIgnored let workspaceMentions = MentionWorkspaceCache()
    /// The group's manager roster as AppModel last read it (`GET /api/v1/managers`), gating task/module routes by the
    /// target Manager's own advertised capability (#34278); nil before it is read or from a hub without one.
    @ObservationIgnored var managerRoster: @MainActor () -> ManagerRoster? = { nil }
    static var placementScope: AppleUIPlacementScope {
        #if os(iOS)
        UIDevice.current.userInterfaceIdiom == .pad ? .iPad : .iPhone
        #else
        // The shared regular-width host uses the existing macos:regular contract.
        .mac
        #endif
    }

    @ObservationIgnored lazy var uiPlacements = Self.placementReader(for: Self.placementScope)
    private var placementsCredential: String?

    static func placementReader(for placementScope: AppleUIPlacementScope) -> UIPlacementReader {
        UIPlacementReader(
            scope: placementScope, region: ConversationHeaderPlacement.region,
            additionalRegions: [MessageProcessBlock.registration(on: placementScope)]
                + (placementScope == .mac ? [] : [MessageFooterPlacement.region, ComposerActionPlacement.region, AgyAccountsPlacement.region])
                + (placementScope == .iPhone ? [PhoneTabPlacement.region] : [])
                + SecondaryPlacementRegion.registrations(on: placementScope)
        )
    }

    var uiPlacementProjection: UIPlacementProjection? {
        placementsCredential == config.token ? uiPlacements.projection : nil
    }

    /// The governed background-activity fold leaf (`core/message.background-activity`) for this hub: `true` when the
    /// managed entry is `hidden` (folded by default), `false` when `pinned` (expanded). Nil when the hub does not
    /// send the entry, so callers fall back to `assistant.main_background_folded`.
    var backgroundActivityFolded: Bool? {
        MessageProcessLayout.foldsBackgroundActivity(uiPlacementProjection(in: MessageProcessBlock.regionID),
                                                      on: Self.placementScope)
    }

    /// Re-reads placements after a canonical settings change so a profile-side fold toggle converges with the
    /// governed leaf on the next projection.
    func refreshBackgroundActivityPlacement() {
        uiPlacements.recommendationChanged()
    }

    func uiPlacementProjection(in region: UIPlacementRegionID) -> UIPlacementProjection? {
        guard placementsCredential == config.token else { return nil }
        return uiPlacements.currentProjection(in: region)
    }

    /// Region-narrow shell placement views so each SwiftUI host observes only the region it draws (P5).
    var headerShellPlacements: AppleShellPlacements {
        AppleShellPlacements(scope: Self.placementScope, header: uiPlacementProjection)
    }

    var messageShellPlacements: AppleShellPlacements {
        AppleShellPlacements(scope: Self.placementScope, messages: uiPlacementProjection(in: MessageFooterPlacement.region.id))
    }

    var composerShellPlacements: AppleShellPlacements {
        AppleShellPlacements(scope: Self.placementScope, composer: uiPlacementProjection(in: ComposerActionPlacement.region.id))
    }

    var sidebarShellPlacements: AppleShellPlacements {
        AppleShellPlacements(scope: Self.placementScope, sidebar: uiPlacementProjection(in: SidebarConversationPlacement.region.id))
    }

    var phoneTabShellPlacements: AppleShellPlacements {
        AppleShellPlacements(scope: Self.placementScope, phoneTabs: uiPlacementProjection(in: PhoneTabPlacement.region.id))
    }

    var agyAccountsShellPlacements: AppleShellPlacements {
        AppleShellPlacements(scope: Self.placementScope, agyAccounts: uiPlacementProjection(in: AgyAccountsPlacement.region.id))
    }

    var messageProcessProjection: UIPlacementProjection? {
        placementsCredential == config.token ? uiPlacements.projection(in: MessageProcessBlock.regionID) : nil
    }

    var uiPlacementEditor: UIPlacementReader? {
        guard !isDemo, placementsCredential == nil || placementsCredential == config.token else { return nil }
        return uiPlacements
    }

    private func receiveUIPlacementsHello(_ hello: HubHello) {
        // Separate credentials even when a replacement pairing reuses this HubLink's group.
        if placementsCredential != config.token {
            placementsCredential = config.token
            uiPlacements.reset()
        }
        // Bind edits to the authenticated route that supplied the owner and revision.
        let client = placementAPI
        let placements = UIPlacementHello(features: hello.features, owner: hello.readOnly ? nil : hello.uiPlacementsOwner)
        uiPlacements.hello(placements, write: { try await client.requestUIPlacements($0, hello: placements) }) {
            try await client.requestUIPlacements(hello: placements)
        }
    }

    var placementAPI: APIClient {
        var client = api
        client.requestRoute = nil
        return client
    }

    #if os(iOS)
    private(set) var questionReads: ChatQuestionReads?
    @ObservationIgnored private var questionReadPairings: [QuestionReadPairing] = []

    private struct QuestionReadPairing: Equatable {
        let id: String
        let config: ServerConfig
    }

    func updateQuestionReadPairings(_ members: [PairedHub]) {
        let pairings = members.map { QuestionReadPairing(id: $0.id, config: $0.config) }
        guard pairings != questionReadPairings else { return }
        questionReadPairings = pairings
        questionReads?.retire()
        questionReads = pairings.isEmpty ? nil : ChatQuestionReads { [weak self] in self?.api }
    }
    #endif
    var assistantModelPanels = AssistantModelPanelStore()
    /// Where requests go when the socket has not picked a hub yet: the group's first hub.
    @ObservationIgnored var fallback: ServerConfig
    @ObservationIgnored let snapshotRefresh = CoalescedRefresh()
    @ObservationIgnored var countsHello: (generation: Int, key: String)?
    @ObservationIgnored var routePreferences = HubRoute.Preferences()
    @ObservationIgnored var routeRechecks: Task<Void, Never>?
    @ObservationIgnored var routePromotion: (sample: HubRoute.Tried, generation: Int, path: Int)?
    @ObservationIgnored var routeDial: (generation: Int, path: Int)?

    func stopRouteRechecks() {
        routeRechecks?.cancel()
        routeRechecks = nil
        routePreferences.resetRecheck()
    }
    #if DEBUG
    /// Unit tests: what answers this link's requests instead of the network or `APIClient.local`
    /// (`AppModel.linkHooksForTests`).
    @ObservationIgnored var transportForTests: APIClient.Transport?
    #endif

    init(group: String, config: ServerConfig, pins: PinsStore, agentsDisplay: AgentsDisplayStore? = nil) {
        self.group = group
        self.fallback = config
        self.pins = pins
        self.agentsDisplay = agentsDisplay ?? AgentsDisplayStore(deps: .init(api: { nil }))
        live.usesSessionList = true
        #if os(iOS)
        live.usesExtensionUIStream = true
        #endif
        live.usesUIPlacements = true
    }

    /// The hub requests go to: the one the socket is on.
    var config: ServerConfig { live.currentConfig ?? fallback }
    var api: APIClient {
        var c = APIClient(config: config, group: group)
        c.requestRoute = { [weak live] in try await live?.waitForRoute() }
        c.extensionsAPI = hello.features.isEmpty ? Self.remembersExtensions(group) : features.contains("extensions")
        c.personaNaming = live.personaContracts
        let helloRoutes = TaskRouteFeatures(features)
        c.helloTaskRouteFeatures = helloRoutes
        if let roster = managerRoster() {
            let routes = roster.taskRouteFeatures(hello: helloRoutes)
            TaskRouteCapabilities.apply(managers: routes.managers, defaultManager: routes.defaultManager, to: &c)
        }
        c.sessionLookup = features.contains("sessions_lookup")
        c.agentSessionArchives = features.contains("agent_session_archives")
        c.sessionsSearch = features.contains("sessions_search")
        c.sessionList = features.contains("sessions_list")
        c.sessionsPageCounts = features.contains("sessions_page_counts")
        c.sessionsHierarchy = features.contains(ChildSessions.feature)
        c.sessionsCrossMachineHierarchy = features.contains(ChildSessions.crossMachineFeature)
        c.onIncompatibility = { [weak live] compat, message in
            Task { @MainActor in
                live?.reportHTTPIncompatibility(compat, message: message)
            }
        }
        #if DEBUG
        c.transport = transportForTests
        #endif
        return c
    }

    /// Whether the group's hub had the extension routes at its last hello (#1859): what requests made before this launch's
    /// hello use, so a hub from #1844 on is not asked on its old /api/v1/plugins (counted there until nobody calls it).
    /// Written only when it changes, so rarely.
    private static func remembersExtensions(_ group: String) -> Bool {
        UserDefaults.standard.bool(forKey: "hubExtensionsAPI." + group)
    }
    var isDemo: Bool { config.isDemo }

    /// The hub folds side sessions into their parent's chat (`SideFold.feature`, #7944): by its hello, or before this
    /// launch's hello by what the last one said, so a restored list does not show its sides for a moment.
    var foldsSides: Bool { hello.features.isEmpty ? SideFold.remembered(group) : features.contains(SideFold.feature) }

    /// The hub's messaging sources (#2138, docs/extensions/extension-messaging.md): the Feishu screens go through the first.
    private(set) var messagingSources: [ExtensionMessagingSource] = []

    /// Reads the sources when the hub has the feature, forgets them when it does not.
    func refreshMessagingSources(again: Bool = false) async {
        let hub = config.url
        guard features.contains("messaging") else {
            messagingSources = []
            if MessagingSources.setSources([], for: hub) { await sourceChanged() }
            live.followsMessaging = false
            return
        }
        guard let raw = try? await api.request("GET", "/api/v1/messaging"),
              let list = try? JSON.decoder.decode(ExtensionMessagingSources.self, from: raw) else { return }
        // An extension starting again lists no source for a moment (a reconnect then): the one this hub had is let go
        // only when it is still not there a little later.
        if list.sources.isEmpty, !again, MessagingSources.source(for: hub) != nil {
            try? await Task.sleep(for: .seconds(15))
            await refreshMessagingSources(again: true)
            return
        }
        messagingSources = list.sources
        if MessagingSources.setSources(list.sources, for: hub) { await sourceChanged() }
        // The legacy `lark` event is dropped while a source is used (`AppModel.handle`): the hub need not send it (#9591).
        live.followsMessaging = api.messagingSource != nil
    }

    /// The Feishu screens moved between the old API and a source (a first launch reads before the hello came): their
    /// settings and what is on screen are read again from the one they use now, nothing kept from the other.
    private func sourceChanged() async {
        await larkDisplay.refresh(using: api)
        LarkSync.shared.displayChanged()
    }

    /// Updates active socket and capability-gate pins in lockstep after an authenticated `wsHello` rotation.
    func syncActivePins(from previous: ServerConfig, to pin: HubTLSPin?, next: HubTLSPin?) {
        live.updateActivePins(pin, next: next)
        if var cap = surfaceCapabilitiesConfig, cap == previous {
            cap.spkiPin = pin
            cap.spkiPinNext = next
            surfaceCapabilitiesConfig = cap
        }
    }

    func received(_ hello: HubHello) {
        self.hello = hello
        if surfaceCapabilitiesConfig != config { surfaceCapabilitiesConfig = config }
        let f = Set(hello.features)
        let changed = f != features
        if changed { features = f }
        receiveUIPlacementsHello(hello)
        // The sources are read again when the hub's features change (a source coming or going changes `messaging`), or
        // while none is known; not on every reconnect.
        if changed || messagingSources.isEmpty { Task { await refreshMessagingSources() } }
        let ext = f.contains("extensions")
        if !f.isEmpty, ext != Self.remembersExtensions(group) { UserDefaults.standard.set(ext, forKey: "hubExtensionsAPI." + group) }
        if !f.isEmpty { SideFold.remember(f.contains(SideFold.feature), group: group) }
        if !f.isEmpty { TaskRouteCapabilities.remember(hello: f, group: group) }
        if !f.isEmpty { TodosV1.shared.heard(TodoFeatures(f), from: group) }
    }
}

extension APIClient {
    func requestUIPlacements(_ patch: UIPlacementPatch? = nil, hello: UIPlacementHello? = nil,
                             privateManager: UIPlacementManagerID? = nil) async throws -> Data {
        do {
            let path = try privateManager.map(UIPlacementHello.privatePath) ?? UIPlacementHello.path
            let view = privateManager == nil ? hello?.publicView : nil
            return try await request(patch == nil ? "GET" : "PATCH", path, query: view.map { ["view": $0] } ?? [:],
                                     body: patch, followRedirects: false)
        } catch let error as APIError {
            throw UIPlacementReader.HTTPFailure(status: error.status, code: error.code)
        }
    }
}

extension AppModel {
    #if os(iOS)
    /// This comes from the assistant roster. The fixed public layout owner can be another assistant.
    var promptPlacementManager: String? {
        guard let hub, !hub.isDemo, !rostersKept.contains(hub.group),
              hub.surfaceCapabilitiesConfig == hub.config else { return nil }
        return managerRoster?.owner(assistantManagerID)
    }

    func refreshSavedPromptPlacements(reconnect: Bool = false) {
        SavedPromptStore.shared.followPlacements(hub: hub, manager: promptPlacementManager, reconnect: reconnect)
    }
    #endif

    /// Sends the error reports kept on disk to `group`'s hub (the caller passes the hub-level one), or deletes them when its last hello has no
    /// `error_reports` (#5621, docs/protocol/protocol.md "Error reports"); starts or stops the Sentry SDK as the hello's
    /// `telemetry_sdk` says (#35649). The watch and visionOS do not report yet.
    func flushErrorReports(_ group: String) {
        #if os(iOS)
        guard let link = link(group), !link.isDemo else { return }
        let features = link.features, api = link.api
        #if canImport(Sentry)
        SDKTelemetry.hubSaid(features: features, api: api) // the Sentry SDK runs while the hub offers it (#35649)
        #endif
        Task.detached(priority: .utility) { _ = await ErrorReportSender.shared.flush(features: features, api: api) }
        #endif
    }

    // MARK: Groups (docs/protocol/multi-hub.md)

    /// The groups in order (the default group first).
    var groupIDs: [String] { links.map(\.group) }
    /// Several groups: lists say which group each row is from and can show one group only. One group: nothing changes.
    var isMultiHub: Bool { links.count > 1 }

    func link(_ group: String) -> HubLink? { links.first { $0.group == group } }

    /// The group hub-level pages (Persona, Inbox, the hub's settings) show: the one picked, else the first.
    var hub: HubLink? { link(hubGroup) ?? links.first }

    /// A client for the group a session, machine or interaction is from; the assistant's routes go to the manager its
    /// Persona page shows (`APIClient.showing`).
    func api(_ group: String) -> APIClient? {
        #if DEBUG
        if let apiForTests { return apiForTests }
        #endif
        return link(group)?.api.showing(assistantPick(in: group))
    }

    /// Back in the app: every group's socket opens again.
    func resumeLinks() {
        routesInForeground = true
        addressBoard.cameToFront(at: .now) // probes from now on say what they came to (#11390)
        reportGroups() // a period in front begins for Developing Persona's connection tally
        for link in links {
            link.live.suspended = false
            link.live.ensureConnected()
            watchRoutes(link)
        }
    }

    /// In the background: every socket closes (the hubs wake the phone with a silent push when they need it).
    func suspendLinks() {
        routesInForeground = false
        addressBoard.wentToBackground(at: .now) // probes still running are cut short (#11390)
        for link in links {
            link.stopRouteRechecks()
            link.routePromotion = nil
            link.live.suspended = true
            link.live.disconnect()
        }
        // iOS cuts them in the background anyway; back in front each socket picks its way again (docs/operations/network.md).
        closeTunnelsForBackground()
    }

    /// A silent push in the background: the group that sent it connects for its call (nil: every group).
    func wakeLinks(_ group: String?) {
        for link in links where group == nil || link.group == group { link.live.wake() }
    }

    /// The group's name as lists label it: the user's name for it, else its first hub's (`hub_name`), else what the
    /// hub the socket is on calls itself, else the address. Not the connected hub's first: that changes with the route.
    func groupName(_ group: String) -> String {
        if link(group)?.isDemo == true { return String(localized: "Demo Mode") }
        if let n = registry.groupNames[group]?.trimmingCharacters(in: .whitespacesAndNewlines), !n.isEmpty { return n }
        if let n = registry.primary(group)?.hubName?.trimmingCharacters(in: .whitespacesAndNewlines), !n.isEmpty { return n }
        if let name = link(group)?.hello.hubName, !name.isEmpty { return name }
        return registry.name(group)
    }

    /// Picks the group hub-level pages show.
    func selectHub(_ group: String) {
        guard group != hub?.group, link(group) != nil else { return }
        rememberHubGroup(group)
        hubChanged()
    }

    static let hubGroupKey = "hub.group"

    /// A key from outside the app's own lists (a deep link, a notification, Siri, a launch argument). `group` nil:
    /// not said (an older link, a push from an older hub) — the group that has this session, else the first group.
    /// A group that is gone is treated the same way.
    func resolve(machineID: String, sessionID: String, group: String?) -> SessionKey {
        if let group, link(group) != nil { return SessionKey(group: group, machineID: machineID, sessionID: sessionID) }
        let found = links.first { latest(SessionKey(group: $0.group, machineID: machineID, sessionID: sessionID)) != nil }?.group
        return SessionKey(group: found ?? links.first?.group ?? "", machineID: machineID, sessionID: sessionID)
    }

    /// A key a hub-level page read off its hub (a routine's conversation, the AI Twin's): in the hub-level group.
    func inHub(_ key: SessionKey) -> SessionKey {
        var k = key
        k.group = hub?.group ?? ""
        return k
    }

    /// `resolve` for a key read from a string (`SessionKey.path`): a path without a group says nothing about it.
    func resolve(path: String) -> SessionKey? {
        guard let k = SessionKey(path: path) else { return nil }
        return resolve(machineID: k.machineID, sessionID: k.sessionID, group: path.hasPrefix("|") ? "" : k.hubGroup)
    }

    func openExternal(path: String, latestAnswer: Bool = false) {
        guard let k = SessionKey(path: path) else { return }
        openExternal(machineID: k.machineID, sessionID: k.sessionID, group: path.hasPrefix("|") ? "" : k.hubGroup,
                     latestAnswer: latestAnswer)
    }

    /// The group a push came from: the hub that sent it (`hub_id`), the push key that opened it, else the group that
    /// has its session (docs/protocol/multi-hub.md「Push and notifications」).
    func pushGroup(_ info: [AnyHashable: Any]) -> String? {
        if let id = info["hub_id"] as? String, let g = registry.group(hubID: id), link(g) != nil { return g }
        if let g = PushCrypto.group(from: info), link(g) != nil { return g }
        return nil
    }
}

extension AppModel {
    // MARK: Routes, hellos, groups changing

    /// What a group's socket asks before each attempt when the group has more than one place to go: the quickest
    /// hub that answers (HubRoute), or a tunnel when none does (`tunnelRoute`, docs/operations/network.md「Connecting to hub through SSH」
    /// 「经 App 内隧道连 hub」). One place and no tunnel: nil, the socket goes where it was told.
    func routePicker(_ group: String) -> (@MainActor () async -> ServerConfig?)? {
        let tunneled = !hubTunnels(group).isEmpty
        guard tunneled || HubRoute.candidates(registry, group: group).count > 1 else { return nil }
        return { [weak self] in
            guard let self else { return nil }
            self.addressBoard.beginAttempt(group)
            let candidates = HubRoute.candidates(self.registry, group: group)
            let link = self.link(group)
            if let link, candidates.count > 1, !HubRoute.usesManualOrder(candidates) {
                link.routeDial = (link.live.generation, self.connection.pathGeneration)
            }
            let start = Date()
            let tunnels = self.hubTunnels(group)
            if let link, let promotion = link.routePromotion {
                link.routePromotion = nil
                if promotion.generation == link.live.generation, promotion.path == self.connection.pathGeneration,
                   candidates.contains(promotion.sample.candidate), !tunnels.contains(where: \.always),
                   HubTransport.via(promotion.sample.candidate.url) == nil {
                    self.attemptAnswered(group, [promotion.sample], since: start)
                    return promotion.sample.candidate.config
                }
            }
            if !tunnels.isEmpty { return await self.tunnelRoute(group) }
            guard candidates.count > 1 else { return candidates.first?.config }
            let (winner, tried) = await self.selectDirectRoute(group, candidates)
            self.attemptTried(group, tried, since: start)
            return (winner ?? candidates.first)?.config
        }
    }

    /// Each dial still verifies the candidate, even when the last verified route is tried first.
    func selectDirectRoute(_ group: String, _ candidates: [HubRoute.Candidate])
        async -> (winner: HubRoute.Candidate?, tried: [HubRoute.Tried]) {
        let link = link(group)
        let transport = connection.routeTransport
        let path = connection.pathGeneration
        let ordered = link?.routePreferences.order(candidates, on: transport) ?? candidates
        let deferred = HubRoute.usesManualOrder(candidates) ? [] : ordered.filter {
            link?.routePreferences.isDeferred($0, on: transport) == true
        }
        let ready = ordered.filter { !deferred.contains($0) }
        let check = routeCheck
        var result = await HubRoute.answeringTried(ready, check: check)
        if !deferred.isEmpty {
            let rest: (winner: HubRoute.Candidate?, tried: [HubRoute.Tried]) = if result.winner == nil, !Task.isCancelled {
                await HubRoute.answeringTried(deferred, check: check)
            } else {
                (nil, deferred.map { HubRoute.Tried(candidate: $0, outcome: .unknown, at: Date()) })
            }
            result = (result.winner ?? rest.winner, HubRoute.settled(result.tried + rest.tried, among: candidates))
        }
        if let link, !Task.isCancelled, self.link(group) === link, connection.pathGeneration == path,
           HubRoute.candidates(registry, group: group) == candidates {
            link.routePreferences.record(result.tried, winner: nil, on: transport)
        }
        return result
    }

    /// A hello came: remember which hub answered, its name and its group (`mesh`), and regroup the paired hubs when
    /// that changed what belongs together (docs/protocol/multi-hub.md「Grouping」).
    func learned(_ hello: HubHello, group: String) {
        guard let link = link(group), !link.isDemo else { return }
        reportConnected(hello, group: group)
        defer { watchRoutes(link) } // the hello may have introduced more addresses
        var r = registry
        let on = link.live.currentConfig
        // The paired hub the socket is on (at any of its addresses); on an address only the mesh gave, the group's first
        // hub stands for it.
        let at = { (h: PairedHub) in on.map { h.configs.contains($0) } == true }
        guard let i = r.hubs.firstIndex(where: { $0.group == group && at($0) })
                ?? r.hubs.firstIndex(where: { $0.group == group }) else { return }
        let paired = at(r.hubs[i])
        // On an added address, a hello from another hub (the probe let through what it could not tell apart) changes
        // nothing: the paired hub keeps who it is.
        if paired, on != r.hubs[i].config, let known = r.hubs[i].hubID, !known.isEmpty, hello.hubID != known { return }
        let previousConfig = r.hubs[i].config
        let previousAddresses = r.hubs[i].addresses
        if paired {
            if let id = hello.hubID, !id.isEmpty { r.hubs[i].hubID = id }
            if let name = hello.hubName, !name.isEmpty { r.hubs[i].hubName = name }
            r.hubs[i].applyPinRotation(fp: hello.fp, fpNext: hello.fpNext)
            // No mesh in its hello (a hub before the mesh, or one that left it): it lists nobody now. A mesh kept from
            // an earlier hello would show its old peers (and itself, under an old hub_id) as hubs of the group.
            if hello.mesh == nil { r.hubs[i].mesh = nil }
        } else if let id = hello.hubID, !id.isEmpty, r.hubs[i].hubID == id, let name = hello.hubName, !name.isEmpty {
            // Reached the paired hub through a member: keep its own name in sync too (#19592).
            r.hubs[i].hubName = name
        }
        if let mesh = hello.mesh {
            if !paired, let on, let centerID = r.hubs[i].hubID, !centerID.isEmpty {
                let onKey = HubRoute.key(on.url)
                let listed = mesh.contains { m in
                    m.endpoints?.contains { URL(string: $0).map(HubRoute.key) == onKey } == true
                }
                if listed {
                    r.hubs[i].mesh = mesh
                } else {
                    let prior = r.hubs[i].mesh?.first { m in
                        m.endpoints?.contains { URL(string: $0).map(HubRoute.key) == onKey } == true
                    }
                    r.hubs[i].mesh = HubRoute.meshWithMember(
                        mesh,
                        centerID: centerID,
                        centerName: r.hubs[i].hubName,
                        memberID: prior?.hubID,
                        memberName: prior?.name,
                        memberURL: on.url,
                        memberTLSPort: prior?.tlsPort ?? (on.spkiPin != nil ? on.url.port : nil),
                        memberFP: prior?.fp ?? on.spkiPin?.base64URL,
                        memberFPNext: prior?.fpNext ?? on.spkiPinNext?.base64URL
                    )
                }
            } else {
                r.hubs[i].mesh = mesh
            }
            // Paired hubs the socket was never on: who they are, from the address the mesh lists for them.
            for j in r.hubs.indices where r.hubs[j].hubID == nil || r.hubs[j].hubName == nil {
                let url = r.hubs[j].config.url.absoluteString.trimmingCharacters(in: CharacterSet(charactersIn: "/"))
                guard let m = mesh.first(where: { $0.endpoints?.contains { $0.trimmingCharacters(in: CharacterSet(charactersIn: "/")) == url } == true })
                else { continue }
                if r.hubs[j].hubID == nil { r.hubs[j].hubID = m.hubID }
                if r.hubs[j].hubName == nil, let n = m.name, !n.isEmpty { r.hubs[j].hubName = n }
            }
        }
        let regrouped = HubGrouping.regroup(r)
        guard regrouped != registry else { return }
        defer { relabelMachines() } // the hub may have a new name
        let groupsChanged = regrouped.groups != registry.groups || regrouped.hubs.map(\.group) != registry.hubs.map(\.group)
        let pinsChanged = r.hubs[i].config.spkiPin != previousConfig.spkiPin
            || r.hubs[i].config.spkiPinNext != previousConfig.spkiPinNext
            || r.hubs[i].addresses != previousAddresses
        registry = regrouped
        if pinsChanged {
            if HubAddressInput.key(link.fallback.url) == HubAddressInput.key(r.hubs[i].config.url) {
                link.fallback.spkiPin = r.hubs[i].config.spkiPin
                link.fallback.spkiPinNext = r.hubs[i].config.spkiPinNext
            }
            if let on, let updated = r.hubs[i].configs.first(where: { HubAddressInput.key($0.url) == HubAddressInput.key(on.url) }) {
                link.syncActivePins(from: on, to: updated.spkiPin, next: updated.spkiPinNext)
            }
        }
        saveRegistry(regrouped)
        guard groupsChanged else {
            // Same groups, a new address to try: the socket picks among them from its next attempt.
            for l in links where !l.isDemo { l.live.route = routePicker(l.group) }
            arrangeAddresses()
            if pinsChanged { pushWatchConfigs() }
            return
        }
        // Groups merged or split: the groups that are gone take their lists with them (the group that stays lists
        // the same computers), and the new ones connect.
        let before = Set(groupIDs)
        buildLinks()
        let gone = before.subtracting(groupIDs)
        // A merged-away group's push key stays: its hubs may still seal to it until the phone registers again.
        if !gone.isEmpty { forgetGroups(gone, keepingPushKeys: true) }
        for l in links where !before.contains(l.group) { l.live.connect(l.fallback) }
        pushWatchConfigs()
    }

    /// A new network invalidates any in-flight samples and starts a fresh streak on the new transport.
    func recheckRoutes() {
        for link in links where !link.isDemo {
            link.stopRouteRechecks()
            link.routePromotion = nil
            watchRoutes(link, immediately: true)
        }
    }

    private func watchRoutes(_ link: HubLink, immediately: Bool = false) {
        let candidates = HubRoute.candidates(registry, group: link.group)
        guard link.routeRechecks == nil, candidates.count > 1, canRecheck(link) else { return }
        link.routeRechecks = Task { @MainActor [weak self, weak link] in
            var delay = immediately ? Duration.zero : HubRoute.centerRecheck
            while !Task.isCancelled {
                if delay > .zero { try? await Task.sleep(for: delay) }
                delay = HubRoute.centerRecheck
                guard let self, let link, !Task.isCancelled else { return }
                await self.recheckDirectRoutes(link)
            }
        }
    }

    private func canRecheck(_ link: HubLink) -> Bool {
        guard routesInForeground, connection.networkUp, !link.isDemo, !link.live.suspended,
              link.live.state == .connected, let config = link.live.currentConfig else { return false }
        // A fallback tunnel has its own direct recovery watcher. An always-on tunnel must retain control.
        return HubTransport.via(config.url) == nil && !hubTunnels(link.group).contains(where: \.always)
    }

    func recheckDirectRoutes<C: Clock>(_ link: HubLink, clock: C = ContinuousClock()) async where C.Duration == Duration {
        guard !Task.isCancelled, canRecheck(link), let on = link.live.currentConfig else { return }
        let group = link.group
        let candidates = HubRoute.candidates(registry, group: group)
        guard candidates.count > 1 else { link.stopRouteRechecks(); return }
        let generation = link.live.generation
        let path = connection.pathGeneration
        let transport = connection.routeTransport
        let active = candidates.first { HubRoute.key($0.url) == HubRoute.key(on.url) }
        func isCurrent() -> Bool {
            !Task.isCancelled && self.link(group) === link && canRecheck(link)
                && generation == link.live.generation && path == connection.pathGeneration
                && candidates == HubRoute.candidates(registry, group: group)
        }

        if HubRoute.usesManualOrder(candidates) {
            link.routePreferences.resetRecheck()
            let preferred = candidates.filter { candidate in
                active.map { candidate.rank < $0.rank } ?? candidate.center
            }
            if await askPreferred(group, preferred, check: routeCheck), isCurrent() { link.live.reroute() }
            return
        }
        guard let active else { link.routePreferences.resetRecheck(); return }
        let start = Date()
        let ordered = link.routePreferences.order(candidates, on: transport)
        let measured = await HubRoute.measure(ordered, clock: clock, check: routeCheck)
        tried(group, measured, since: start)
        guard isCurrent(),
              let challenger = link.routePreferences.challenger(measured, active: active, on: transport),
              let verified = measured.first(where: { $0.candidate == challenger }) else { return }
        link.routePromotion = (verified, generation + 1, path)
        link.live.reroute()
    }

    /// Asks `candidates` in turn until one answers, each try onto the group's lines and the tally. One attempt: a probe
    /// under way at the background notice, or asked while the app was away, was cut short; one asked after the app came
    /// back says what it came to.
    func askPreferred(_ group: String, _ candidates: [HubRoute.Candidate], check: HubRoute.Check = HubRoute.healthCheck) async -> Bool {
        let all = HubRoute.candidates(registry, group: group)
        let start = Date()
        for c in candidates {
            let asked = Date()
            let outcome = await check(c)
            tried(group, HubRoute.settled([.init(candidate: c, outcome: outcome, at: Date())], among: all), since: start, asked: asked)
            if outcome == .answers { return true }
        }
        return false
    }

    // MARK: What each address came to (#11390)

    /// The groups' addresses in the order they are tried, for Connection Details' lines; a group that went takes its
    /// lines with it. Also tells Developing Persona's tally which groups there are.
    func arrangeAddresses() {
        let groups = links.filter { !$0.isDemo }.map(\.group)
        addressBoard.keep(Set(groups))
        for g in groups { addressBoard.arrange(g, addresses: HubRoute.candidates(registry, group: g).map(\.url)) }
        #if DEBUG
        // `-showConnectionAddresses YES`: every outcome on the hub-level group's addresses, made up (screenshots).
        if UserDefaults.standard.bool(forKey: "showConnectionAddresses"), let g = hub?.group, groups.contains(g) { addressBoard.seed(g) }
        #endif
        reportGroups()
    }

    /// What an attempt that began at `start` found at each address (the probes, asked at `asked` when not all at once):
    /// onto the group's lines, and into Developing Persona's tally while the switch is on. What came after the app went
    /// to the background meanwhile was cut short: unknown, unless it was asked after the app came back.
    func tried(_ group: String, _ tried: [HubRoute.Tried], since start: Date, asked: Date? = nil) {
        guard !tried.isEmpty, let link = link(group), !link.isDemo else { return }
        let tried = addressBoard.cutShort(tried, since: start, asked: asked)
        addressBoard.record(group, tried.map { ($0.candidate.url, $0.outcome, $0.at) })
        tally(.tried(group: group, tried.map(\.outcome), since: start))
    }

    /// What the route's health probes answer: `HubRoute.healthCheck` (unit tests answer for it).
    var routeCheck: HubRoute.Check {
        #if DEBUG
        if let routeCheckForTests { return routeCheckForTests }
        #endif
        return HubRoute.healthCheck
    }

    /// Tells Developing Persona's tally what the lines learned; nothing while the switch is off.
    private func tally(_ event: @autoclosure () -> DevProbe.Link) {
        #if DEBUG
        if let tallyForTests { tallyForTests(event()); return }
        #endif
        if DevProbe.listening { DevProbe.link(event()) }
    }

    /// `tried` for the probes of one of the group's socket attempts (its route picker): the addresses they found
    /// answering are the ones where the socket's own failure may then say what the attempt came to. A pick that was
    /// cancelled or replaced (Retry Now, the network back, a renewed credential, the background) keeps what its probes
    /// came to and hands the socket nothing: the next attempt may have begun already (#11683).
    func attemptTried(_ group: String, _ tried: [HubRoute.Tried], since start: Date) {
        self.tried(group, tried, since: start)
        guard !Task.isCancelled else { return }
        attemptAnswered(group, tried, since: start)
    }

    /// The addresses this attempt's probes found answering, for the socket (`HubAddressBoard.takeAnswered`).
    func attemptAnswered(_ group: String, _ tried: [HubRoute.Tried], since start: Date) {
        addressBoard.attemptAnswered(group, addressBoard.cutShort(tried, since: start).filter { $0.outcome == .answers }.map(\.candidate.url))
    }

    /// What one of the group's socket attempts, begun at `start`, came to at the address it went to
    /// (`LiveConnection.onAttempt`). One source per attempt and address: a group the socket goes to straight (one
    /// address, no tunnel) has no probe, so the socket says; otherwise the probe said, and the socket only replaces an
    /// Answers that the same attempt's probe found at the address it then failed to open (`attemptAnswered`).
    func socketTried(_ group: String, _ config: ServerConfig, _ outcome: HubOutcome, since start: Date) {
        guard let link = link(group), !link.isDemo else { return }
        if link.live.route != nil {
            // Only where this attempt's own probe found the address answering: through a tunnel set to be used every
            // time no probe runs, and the socket's failure there is the tunnel's, not the address's.
            let verified = outcome == .answers
                ? addressBoard.didAnswer(group, config.url)
                : addressBoard.takeAnswered(group, config.url)
            if let dial = link.routeDial, dial.generation == link.live.generation, dial.path == connection.pathGeneration,
               verified, HubTransport.via(config.url) == nil {
                let candidates = HubRoute.candidates(registry, group: group)
                if !HubRoute.usesManualOrder(candidates),
                   let candidate = candidates.first(where: { HubRoute.key($0.url) == HubRoute.key(config.url) }) {
                    link.routePreferences.socketResult(candidate, outcome: outcome, on: connection.routeTransport)
                }
            }
            guard outcome != .answers, verified else { return }
        }
        addressBoard.record(group, [(config.url, outcome, Date())])
        // Counted from when the attempt began, as the probes' tries: one begun before the period is left out of it.
        tally(.tried(group: group, [outcome], since: start))
    }

    /// The group's socket changed state (`LiveConnection.onChange`): not connected any more, for Developing Persona's
    /// tally. Nothing while the switch is off.
    func socketChanged(_ group: String) {
        guard let link = link(group), !link.isDemo, link.live.state != .connected else { return }
        link.stopRouteRechecks()
        if DevProbe.listening { DevProbe.link(.disconnected(group: group)) }
    }

    /// Developing Persona's tally: the groups there are (Demo Mode left out). Nothing while the switch is off.
    func reportGroups() {
        guard DevProbe.listening else { return }
        DevProbe.link(.groups(Set(links.filter { !$0.isDemo }.map(\.group))))
    }

    /// Developing Persona's tally: the group's socket is on its hub, and how it got there (only fixed words, never the
    /// address). Nothing while the switch is off.
    func reportConnected(_ hello: HubHello, group: String) {
        guard DevProbe.listening, let link = link(group), !link.isDemo, let on = link.live.currentConfig else { return }
        DevProbe.link(.connected(group: group, Self.connectedKind(on: on, hello: hello, registry: registry, group: group) { hub in
            if SSHTunnels.shared.routed.contains(hub.id) { return .sshTunnel }
            if LocalProxies.shared.routed.contains(hub.id) { return .localProxy }
            if InAppTunnels.shared.routed.contains(hub.id) { return .inAppTunnel }
            return .direct
        }))
    }

    /// How a group's socket on `on` got to its hub, as the tally words it: which address it is, the way it went
    /// (`routed`: the paired hub's tunnel or proxy carrying it, if any), what vouched for it, whether that address
    /// carries its own Access token, and whether the hello lists a key fingerprint for the hub that sent it.
    nonisolated static func connectedKind(on: ServerConfig, hello: HubHello, registry: HubRegistry, group: String,
                                          routed: (PairedHub) -> DevProbe.Connected.Route) -> DevProbe.Connected {
        let key = HubRoute.key(on.url)
        let candidate = HubRoute.candidates(registry, group: group).first { HubRoute.key($0.url) == key }
        let address: DevProbe.Connected.Address = candidate.map { $0.hub == nil ? .mesh : $0.address == 0 ? .paired : .added } ?? .paired
        let route = registry.members(group).first(where: { $0.configs.contains { HubRoute.key($0.url) == key } }).map(routed) ?? .direct
        let own = hello.mesh?.first { $0.isSelf == true } ?? hello.mesh?.first { $0.hubID == hello.hubID }
        // Through a tunnel or proxy the socket goes to its loopback end in plain HTTP: the way vouches, not the system.
        let trust: DevProbe.Connected.Trust = route != .direct ? .tunnel : on.url.scheme?.lowercased() == "https" ? .system : .plainHTTP
        return .init(trust: trust, accessToken: on.access != nil, route: route, address: address,
                     helloFingerprint: own?.fp?.isEmpty == false)
    }

    /// The SSH tunnels that go with group (#2379): each of its hubs may have one, kept under the hub's id.
    nonisolated static func tunnelIDs(removing group: String, from registry: HubRegistry) -> [String] {
        registry.members(group).map(\.id)
    }

    /// Settings › hub › Disconnect: a whole group (every hub of it) goes; the others keep everything. The last group: `unpair`.
    func removeGroup(_ group: String) {
        guard links.count > 1 else { unpair(); return }
        // Before the registry changes: afterwards the group's hubs (and their tunnels' ids) are gone from it.
        for id in Self.tunnelIDs(removing: group, from: registry) { closeTunnels(id) }
        var r = registry
        r.hubs.removeAll { $0.group == group }
        r.groupNames[group] = nil
        registry = r
        saveRegistry(r)
        // buildLinks retargets a removed current group to the first remaining one; remember this before it does, or the
        // old group's assistant and direction metadata survives on the newly selected group's page (#8236).
        let removedCurrent = hubGroup == group
        buildLinks()
        forgetGroups([group])
        if removedCurrent { hubChanged() }
        pushWatchConfigs()
    }

    /// One hub of a group goes (the group stays with its other hubs). Its last hub: the group goes.
    func removeHub(_ id: String) {
        guard let hub = registry.hubs.first(where: { $0.id == id }) else { return }
        guard registry.members(hub.group).count > 1 else { removeGroup(hub.group); return }
        #if os(iOS)
        workoutReports.forgetGroups([hub.group], model: self, removing: hub)
        #endif
        closeTunnels(id)
        updateHeldRetryReceipts { receipts in receipts.filter { $0.target.pairing != id } }
        var r = registry
        r.hubs.removeAll { $0.id == id }
        registry = r
        saveRegistry(r)
        buildLinks()
        // A socket on that hub's credential moves to the group's other hubs: at its address, or at an address only the
        // mesh listed (those go with the first hub's credential). Disconnect This Hub has revoked it (HubSignOut.swift).
        if let link = link(hub.group), let on = link.live.currentConfig,
           DeviceCredentialTrade.current(on, traded: tradedTokens).token == DeviceCredentialTrade.current(hub.config, traded: tradedTokens).token {
            link.live.disconnect()
            link.live.connect(link.fallback)
        }
        pushWatchConfigs()
    }

    /// Settings › hub › Rename: what lists call a group ("" goes back to its hub's own name).
    func renameGroup(_ group: String, to name: String) {
        var r = registry
        let n = name.trimmingCharacters(in: .whitespacesAndNewlines)
        r.groupNames[group] = n.isEmpty ? nil : n
        registry = r
        saveRegistry(r)
        relabelMachines()
        pushWatchConfigs()
    }

    /// The registry with one hub changed (its device token, its watch's credential), saved.
    func updateHub(_ id: String, _ change: (inout PairedHub) -> Void) {
        guard let i = registry.hubs.firstIndex(where: { $0.id == id }) else { return }
        var r = registry
        change(&r.hubs[i])
        registry = r
        saveRegistry(r)
    }

    /// Settings › hub › Cloudflare Access saved (nil: cleared): the hub's requests carry it from now on, the group's
    /// socket reconnects with it, and the watch and the widgets get it.
    func setHubAccess(_ access: HubAccess?, hub id: String) {
        guard let hub = registry.hubs.first(where: { $0.id == id }), hub.config.access != access else { return }
        updateHub(id) { $0.config.access = access }
        buildLinks() // the links' fallback config, and the widgets' credentials
        pushWatchConfigs()
        guard let link = link(hub.group), !link.isDemo else { return }
        link.live.disconnect()
        link.live.connect(link.fallback) // its route picks the group's hub again, from the registry
    }

    /// Settings › hub › Addresses saved: the hub's added addresses in the order to try (#4670). The group's socket picks
    /// its way again among them.
    func setHubAddresses(_ addresses: [HubAddress], hub id: String) {
        guard let hub = registry.hubs.first(where: { $0.id == id }), (hub.addresses ?? []) != addresses else { return }
        updateHub(id) {
            $0.addresses = addresses.isEmpty ? nil : addresses
            $0.automaticAddresses = nil
        }
        buildLinks() // the links' route pickers
        guard let link = link(hub.group), !link.isDemo else { return }
        link.live.disconnect()
        link.live.connect(link.fallback)
    }

    // MARK: Live Activity

    /// Every group's Fleet state as one (docs/protocol/multi-hub.md「Live Activities」): counts added up, the requests of every group
    /// first, then the working and finished agents; another group's rows carry it in their ids ("group|…"), so a tap
    /// or a button reaches the right hub. One group: its state as the hub sent it.
    /// Agents of quiet tasks (#1731) are left out of each group's first: a hub that knows them never sends them, this
    /// catches a fleet from before the task was marked.
    func mergedFleet() -> FleetState {
        let states = links.compactMap { l in l.fleet.map { (group: l.group, state: quietless($0, group: l.group)) } }
        guard states.count > 1 || states.first?.group.isEmpty == false else { return states.first?.state ?? FleetState() }
        return FleetMerge.merge(states, base: hub?.fleet.map { quietless($0, group: hub?.group ?? "") } ?? states.first?.state)
    }

    private func quietless(_ fleet: FleetState, group: String) -> FleetState {
        fleet.leavingOut { item in
            guard let k = item.key else { return false }
            return isQuiet(SessionKey(group: group, machineID: k.machine, sessionID: k.session))
        }
    }

    // MARK: Watch

    /// What the watch gets (#1185): each group's answer-only credential for the watch, and the groups without one yet,
    /// never the phone's own (it opens everything); a group the watch has no credential for is left off it.
    func watchConfigs() -> WatchConfigs {
        let (configs, missing) = registry.watchCredentials()
        return WatchConfigs(configs: configs, names: Dictionary(uniqueKeysWithValues: registry.groups.map { ($0, groupName($0)) }),
                            missing: missing,
                            deviceIDs: Dictionary(uniqueKeysWithValues: configs.keys.compactMap { group in
                                registry.primary(group)?.watchDeviceID.map { (group, $0) }
                            }), features: extensionSurfaceCapabilities.filter { configs[$0.key] != nil })
    }

    /// Only the authenticated hello of the hub whose credential is exported, never another mesh member's.
    var extensionSurfaceCapabilities: [String: [String]] {
        Dictionary(uniqueKeysWithValues: registry.groups.compactMap { group in
            guard let primary = registry.primary(group), let link = link(group),
                  link.surfaceCapabilitiesConfig == primary.config else { return nil }
            return (group, link.features.sorted())
        })
    }

    func pushWatchConfigs() {
        guard !isDemo else { return }
        WatchSync.shared.push(watchConfigs())
    }
}

/// What a push names: its machine and session, and which group it came from when it says (`hub_id` of the hub that
/// sent it, or the group whose key opened it). Read off the main thread; `key` resolves it on it.
nonisolated struct PushRef: Sendable, Equatable {
    var machine: String
    var session: String
    var hubID: String?
    var group: String?

    init?(_ info: [AnyHashable: Any]) {
        guard let machine = info["machine_id"] as? String, let session = info["session_id"] as? String,
              !machine.isEmpty, !session.isEmpty else { return nil }
        self.machine = machine
        self.session = session
        hubID = info["hub_id"] as? String
        group = PushCrypto.group(from: info)
    }

    /// The paired group identified by the sender or decryption key, if the push names one.
    @MainActor func sourceGroup(_ model: AppModel) -> String? {
        var info: [AnyHashable: Any] = [:]
        if let hubID { info["hub_id"] = hubID }
        if let group { info[PushCrypto.groupKey] = group }
        return model.pushGroup(info)
    }

    /// Notification actions need a concrete key even when the push did not specify a group.
    @MainActor func key(_ model: AppModel) -> SessionKey {
        model.resolve(machineID: machine, sessionID: session, group: sourceGroup(model))
    }
}

/// Merging the groups' Fleet states (pure, for the tests).
nonisolated enum FleetMerge {
    static func merge(_ states: [(group: String, state: FleetState)], base: FleetState?) -> FleetState {
        var out = base ?? FleetState()
        out.needsYou = states.reduce(0) { $0 + $1.state.needsYou }
        out.working = states.reduce(0) { $0 + $1.state.working }
        out.unread = states.reduce(0) { $0 + $1.state.unread }
        out.phase = out.needsYou > 0 ? .needsYou : out.working > 0 ? .working : out.unread > 0 ? .done : .none
        out.workingSince = states.compactMap(\.state.workingSince).min()
        out.assistant = states.contains { $0.state.assistant }
        let items = states.flatMap { g, s in s.items.map { qualified($0, group: g) } }
        out.items = items.filter(\.needsYou) + items.filter { !$0.needsYou }
        return out
    }

    static func qualified(_ item: FleetState.Item, group: String) -> FleetState.Item {
        guard !group.isEmpty else { return item }
        var i = item
        i.id = group + "|" + item.id
        i.interaction = item.interaction.map { group + "|" + $0 }
        return i
    }

    /// An interaction id from the activity: its group ("" when the hub pushed it, unqualified) and the hub's id.
    static func split(_ id: String) -> (group: String?, id: String) {
        guard let bar = id.firstIndex(of: "|") else { return (nil, id) }
        return (String(id[..<bar]), String(id[id.index(after: bar)...]))
    }
}
