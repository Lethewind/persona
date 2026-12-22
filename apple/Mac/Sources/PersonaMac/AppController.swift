import AppKit
import Dispatch
import Foundation
import LoomCore
import LoomUI
import PersonaMacKit
import PersonaMacLoom
import PersonaModuleAPI
import PersonaWire

/// Owns the paired hub, the event socket and every surface (main window, menu bar, island, notifications).
/// Screens are `.loom` files from the profile; a route without a native screen opens the hub's web page,
/// so a new web feature is reachable on day one and gets a native screen when someone writes one.
/// A pairing that failed, with the `Error.<code>` string key the setup screen shows.
struct PairFailure: Error {
    let code: String
}

@MainActor
final class AppController {
    let profile: PersonaProfile
    let settings = MacSettings()
    let store: HubAccountStore = KeychainHubAccountStore()
    private(set) var account: HubAccount?
    private(set) var client: HubClient?
    private let windowShell: NSWindow
    private var socket: HubSocket?
    private var memoryPressureSource: DispatchSourceMemoryPressure?
    private(set) var counts = CountsBook()
    private(set) var link: HubLink = .signedOut
    private(set) var incompatibility: HubIncompatibility?
    private(set) var isCheckingCompatibility = false
    private(set) var sessions: [Value] = []
    private var lastIslandModel: IslandModel = .empty
    private var lastLiveSessions: [Value] = []
    private var sidebarTrees: [Bool: Value] = [:]
    private var sidebarTreeRead: Task<Void, Never>?
    private var sidebarTreeRefreshPending = false
    private var sidebarPagesRead: Task<Void, Never>?
    private var sidebarAssistantRead: Task<Void, Never>?
    private(set) var sidebarAssistant: ConversationSidebar.AssistantRoster?
    private(set) var sessionTerminalPlacement: UIPlacementVisibility = .pinned
    private var placementHello: UIPlacementHello?
    private var promptManagerRead: Task<Void, Never>?
    private var selectedPromptManager: String?
    private var defaultPromptManager: String?
    private var promptManagerNames: [String: String] = [:]
    private var ignoredRecommendationDigest = UserDefaults.standard.string(
        forKey: "layoutRecommendation.ignored.macos:regular") ?? ""
    private var recommendationReviewOpen = false
    private var recommendationSelection: Set<String> = []
    private var recommendationReviewKey = ""

    lazy var savedPrompts: SavedPromptLayout = {
        let layout = SavedPromptLayout()
        layout.onChange = { [weak self] in self?.window.savedPromptLayoutChanged() }
        return layout
    }()

    private lazy var uiPlacements: UIPlacementReader = {
        let reader = UIPlacementReader(scope: .mac, region: ConversationHeaderPlacement.region,
                                       additionalRegions: [MessageProcessBlock.registration(on: .mac)]
                                           + SecondaryPlacementRegion.registrations(on: .mac))
        reader.onProjectionChanged = { [weak self] in
            guard let self else { return }
            self.window.secondaryLayoutChanged()
            self.window.recommendationChanged()
            let placement = self.shellPlacements.effectiveHeaderVisibility(.terminal)
            guard placement != self.sessionTerminalPlacement else { return }
            self.sessionTerminalPlacement = placement
            self.window.sessionTerminalChanged(placement.rawValue)
        }
        reader.onEditorChanged = { [weak self] in
            guard let self else { return }
            self.window.placementEditorChanged(self.placementEditorValue())
            self.window.secondaryLayoutChanged()
            self.window.recommendationChanged()
        }
        return reader
    }()

    var shellPlacements: AppleShellPlacements {
        AppleShellPlacements(
            scope: .mac,
            header: uiPlacements.projection,
            sidebar: uiPlacements.currentProjection(in: SidebarConversationPlacement.region.id)
        )
    }

    lazy var window = MainWindow(controller: self, window: windowShell)
    lazy var statusMenu = StatusMenu(controller: self)
    lazy var island = IslandWindow(controller: self)
    lazy var notifier = Notifier(controller: self)
    lazy var dictation = DictationController(controller: self)

    /// Route names the sidebar and shortcuts use, and the web path for each.
    static let paths: [String: String] = [
        "persona": "/", "home": "/overview", "agent-list": "/agents", "todos": "/todos", "inbox": "/inbox",
        "machines": "/machines", "kb": "/kb", "starred": "/starred", "routines": "/routines", "settings": "/settings",
    ]

    init(profile: PersonaProfile, window: NSWindow) {
        self.profile = profile
        windowShell = window
        LoomHostProfile.current = profile.hostProfile
        account = store.load()
        if let account {
            let client = HubClient(account: account)
            self.client = client
            configureClient(client)
        }
    }

    var strings: [String: String] { profile.strings(for: Locale.preferredLanguages) }

    func l10n(_ key: String, _ args: String...) -> String {
        l10n(key, args: args)
    }

    func l10n(_ key: String, args: [String]) -> String {
        var text = strings[key] ?? key
        for (i, arg) in args.enumerated() { text = text.replacingOccurrences(of: "{\(i)}", with: arg) }
        return text
    }

    private func configureClient(_ client: HubClient) {
        client.onIncompatibility = { [weak self, weak client] issue in
            Task { @MainActor in
                guard let self, self.client === client else { return }
                self.handleIncompatibility(issue)
            }
        }
    }

    func start() {
        settings.onChange = { [weak self] setting in
            guard let self else { return }
            if setting == MacSettings.conversationTreeSetting {
                self.updateConversationSidebar()
                self.refreshSidebarTree(replaceInFlight: true)
                if self.sidebarAssistant == nil { self.refreshSidebarAssistant() }
            } else {
                self.applySettings()
            }
        }
        statusMenu.install()
        notifier.start()
        if account == nil { window.showSetup() } else { connect(); window.show(route: .persona) }
        applySettings()
        installMemoryPressureHandler()
    }

    private func installMemoryPressureHandler() {
        let source = DispatchSource.makeMemoryPressureSource(eventMask: [.warning, .critical], queue: .main)
        source.setEventHandler { [weak self] in
            Task { @MainActor in
                guard let self, !self.window.isVisible else { return }
                self.window.releaseHiddenScreen()
            }
        }
        source.resume()
        memoryPressureSource = source
    }

    // MARK: Hub

    private func connect() {
        let watched = socket?.watched // a new socket watches the open screen's session too
        socket?.stop()
        guard let client, let account else { return }
        let socket = HubSocket(client: client, pinSet: account.pinSet, pinnedOrigin: account.url)
        socket.onPinRotation = { [weak self, weak socket] rotated in
            guard let self, self.socket === socket, var current = self.account else { return }
            current.pin = HubPin(rotated.primary)
            current.pinNext = rotated.next.map(HubPin.init)
            self.account = current
            self.store.save(current)
            (self.client?.transport as? URLSessionTransport)?.updatePinSet(rotated)
        }
        socket.onLink = { [weak self] state in self?.linkChanged(state) }
        socket.onEvent = { [weak self, weak socket] event in
            guard let self, self.socket === socket else { return }
            self.received(event)
        }
        self.socket = socket
        if let watched { socket.watch(machineID: watched.machineID, sessionID: watched.sessionID) }
        socket.start()
    }

    /// The open screen's session, whose live items the socket subscribes to (`hub.watch`); one at a time.
    func watchSession(machineID: String, sessionID: String) {
        socket?.watch(machineID: machineID, sessionID: sessionID)
    }

    /// A screen is going away: stop watching its session.
    func unwatchSession() { socket?.unwatch() }

    func compatibilityGuide(for issue: HubIncompatibility) -> HubCompatibilityGuide {
        HubCompatibilityGuide(incompatibility: issue, identity: client?.identity ?? .current)
    }

    func handleIncompatibility(_ issue: HubIncompatibility) {
        let merged = incompatibility?.merged(with: issue) ?? issue
        incompatibility = merged
        isCheckingCompatibility = false
        socket?.markIncompatible(merged)
        window.linkChanged(merged.reason.rawValue)
        window.showCompatibilityGuide(compatibilityGuide(for: merged), checking: false)
        refreshStatusMenu()
    }

    func retryConnection() {
        guard account != nil, client != nil else { return }
        if let incompatibility {
            isCheckingCompatibility = true
            window.showCompatibilityGuide(compatibilityGuide(for: incompatibility), checking: true, force: true)
            refreshStatusMenu()
        }
        connect()
    }

    func openCompatibilityPrimaryAction() {
        guard let incompatibility else { return }
        openWeb(path: compatibilityGuide(for: incompatibility).primaryWebPath)
    }

    func openCompatibilityGuide() {
        window.show()
        if let incompatibility {
            window.showCompatibilityGuide(compatibilityGuide(for: incompatibility), checking: isCheckingCompatibility, force: true)
        }
    }

    private func linkChanged(_ state: HubLink) {
        link = state
        switch state {
        case .live:
            isCheckingCompatibility = false
            let wasIncompatible = incompatibility != nil
            incompatibility = nil
            window.linkChanged(state.name)
            if wasIncompatible {
                window.hideCompatibilityGuide()
            }
            refreshStatusMenu()
        case let .incompatible(issue):
            handleIncompatibility(issue)
        case .connecting:
            window.linkChanged(incompatibility?.reason.rawValue ?? state.name)
            if let incompatibility {
                window.showCompatibilityGuide(compatibilityGuide(for: incompatibility), checking: isCheckingCompatibility)
            }
            refreshStatusMenu()
        case .retrying:
            isCheckingCompatibility = false
            window.linkChanged(incompatibility?.reason.rawValue ?? state.name)
            if let incompatibility {
                window.showCompatibilityGuide(compatibilityGuide(for: incompatibility), checking: false)
            }
            refreshStatusMenu()
        case .signedOut:
            isCheckingCompatibility = false
            incompatibility = nil
            window.linkChanged(state.name)
            window.hideCompatibilityGuide()
            refreshStatusMenu()
        }
    }

    private func received(_ event: HubEvent) {
        switch event.type {
        case "hello":
            refreshSessions()
            refreshSidebarPages()
            refreshSidebarTree()
            refreshSidebarAssistant()
            if let client, let hello = try? JSON.decoder.decode(UIPlacementHello.self, from: event.json) {
                uiPlacements.hello(hello, write: { try await client.placements($0, hello: hello) }) {
                    try await client.placements(hello: hello)
                }
                if let previous = placementHello, previous.owner?.hubScope != hello.owner?.hubScope {
                    resetSavedPrompts()
                }
                placementHello = hello
                followPromptAssistant(reconnect: true)
                refreshPromptManagers()
            }
        case "navigation":
            refreshSidebarPages()
        case "directions":
            refreshSidebarTree()
        case "assistant_settings":
            refreshSidebarAssistant()
        case UIPlacementHello.invalidationType:
            if let change = try? JSON.decoder.decode(UIPlacementInvalidation.self, from: event.json) {
                switch change.owner.kind {
                case .hubPublic: uiPlacements.invalidate(change)
                case .assistantPrivate: savedPrompts.placements.invalidate(change)
                case .unknown: break
                }
            }
            return
        case "assistant_saved_prompts":
            let event = try? JSON.decoder.decode(SavedPromptEvent.self, from: event.json)
            if let event { savedPrompts.libraryChanged(manager: event.manager) }
            return
        case "managers":
            refreshPromptManagers()
        default: break
        }
        if event.type == "counts", counts.take(event: event.json) { countsChanged() }
        if event.type == "sessions" || event.type == "session" { refreshSessions() }
        if event.type == "interaction" || event.type == "interactions" { notifier.interactionEvent(event.json) }
        let payload = (try? ValueJSON.value(data: event.json)) ?? .null
        window.deliver(type: event.type, event: payload)
        island.deliver(type: event.type, event: payload)
    }

    private struct SavedPromptEvent: Decodable {
        let manager: String?
    }

    private func refreshPromptManagers() {
        guard let client, placementHello?.owner != nil else { return }
        promptManagerRead?.cancel()
        promptManagerRead = Task { [weak self] in
            guard let data = try? await client.get("/api/v1/managers"), !Task.isCancelled,
                  let self, self.client === client, case .record(let roster) = try? ValueJSON.value(data: data) else { return }
            let managers = (roster["managers"]?.asList ?? []).compactMap { row -> (id: String, name: String, isDefault: Bool)? in
                guard case .record(let manager) = row, let id = manager["id"]?.asString, !id.isEmpty else { return nil }
                return (id, manager["name"]?.asString ?? "", manager["default"]?.isTruthy == true)
            }
            self.promptManagerNames = Dictionary(managers.map { ($0.id, $0.name) }, uniquingKeysWith: { first, _ in first })
            let defaultID = roster["default"]?.asString
            self.defaultPromptManager = defaultID.flatMap { $0.isEmpty ? nil : $0 } ?? managers.first { $0.isDefault }?.id
            self.followPromptAssistant()
            self.window.savedPromptLayoutChanged()
        }
    }

    func selectPromptAssistant(_ manager: String?) {
        selectedPromptManager = manager
        followPromptAssistant()
    }

    func promptManager(for manager: String?) -> UIPlacementManagerID? {
        (manager ?? defaultPromptManager).map { UIPlacementManagerID($0) }
    }

    private func followPromptAssistant(reconnect: Bool = false) {
        guard let client, let placementHello else { return }
        savedPrompts.follow(promptManager(for: selectedPromptManager), hello: placementHello, client: client, reconnect: reconnect)
    }

    private func resetSavedPrompts() {
        promptManagerRead?.cancel()
        promptManagerRead = nil
        placementHello = nil
        selectedPromptManager = nil
        defaultPromptManager = nil
        promptManagerNames = [:]
        savedPrompts.reset()
    }

    func refreshSessions() {
        guard let client else { return }
        Task { [weak self] in
            guard let data = try? await client.get("/api/v1/sessions"),
                  case let .record(r) = (try? ValueJSON.value(data: data)) ?? .null,
                  let self, self.client === client else { return }
            self.sessions = r["sessions"]?.asList ?? []
            self.countsChanged()
            self.updateConversationSidebar()
        }
    }

    private func refreshSidebarTree(replaceInFlight: Bool = false) {
        guard let client else { return }
        if sidebarTreeRead != nil, !replaceInFlight {
            sidebarTreeRefreshPending = true
            return
        }
        sidebarTreeRead?.cancel()
        sidebarTreeRefreshPending = false
        let requested = settings.conversationTree
        sidebarTreeRead = Task { [weak self] in
            let path = ConversationSidebar.treePath(expandingConversations: requested)
            let response: Value?
            do {
                let value = try await ConversationSidebar.decode(client.get(path))
                response = ConversationSidebar.isTree(value) ? value : .null
            } catch HubError.http(status: 404, code: _, message: _) {
                response = .null
            } catch {
                response = nil
            }
            guard let self, !Task.isCancelled, self.client === client, self.settings.conversationTree == requested else { return }
            self.sidebarTreeRead = nil
            if let response {
                if response.isNull { self.sidebarTrees.removeAll() }
                else { self.sidebarTrees[requested] = response }
                self.updateConversationSidebar()
            }
            if self.sidebarTreeRefreshPending { self.refreshSidebarTree() }
        }
    }

    private func refreshSidebarPages() {
        sidebarPagesRead?.cancel()
        guard let client else { return }
        sidebarPagesRead = Task { [weak self] in
            guard let omitted = try? await client.sidebarOmissions(), !Task.isCancelled else { return }
            self?.window.sidebarOmissionsChanged(omitted)
        }
    }

    private func refreshSidebarAssistant() {
        sidebarAssistantRead?.cancel()
        guard let client else { return }
        sidebarAssistantRead = Task { [weak self] in
            guard let data = try? await client.get("/api/v1/assistant"),
                  let metadata = try? await ConversationSidebar.decode(data), case .record = metadata,
                  let self, !Task.isCancelled, self.client === client else { return }
            let hadOrthogonal = self.supportsOrthogonalConversationPins
            self.sidebarAssistant = ConversationSidebar.AssistantRoster(metadata)
            self.updateConversationSidebar()
            if self.supportsOrthogonalConversationPins != hadOrthogonal {
                self.window.secondaryLayoutChanged()
            }
        }
    }

    func sidebarConversation(_ id: String) -> Value? {
        sidebarAssistant?.conversation(id)
    }

    func updateConversationSidebar() {
        let projection = ConversationSidebar.project(
            classic: sidebarTrees[false], expanded: sidebarTrees[true], enabled: settings.conversationTree,
            sessions: sessions, current: window.currentRoute.params["sid"], assistant: sidebarAssistant
        )
        window.conversationsChanged(projection)
    }

    private func resetConversationSidebar() {
        sidebarPagesRead?.cancel()
        sidebarPagesRead = nil
        window.sidebarOmissionsChanged([])
        sidebarTreeRead?.cancel()
        sidebarTreeRead = nil
        sidebarTreeRefreshPending = false
        sidebarAssistantRead?.cancel()
        sidebarAssistantRead = nil
        let hadOrthogonal = supportsOrthogonalConversationPins
        sidebarAssistant = nil
        sidebarTrees.removeAll()
        window.resetConversationSidebar()
        updateConversationSidebar()
        if hadOrthogonal { window.secondaryLayoutChanged() }
    }

    private func state(of session: Value) -> String {
        guard case let .record(r) = session else { return "" }
        return r["state"]?.asString ?? ""
    }

    private func countsChanged() {
        let live = sessions.filter { if case let .record(r) = $0 { return r["deleted"]?.isTruthy != true } else { return false } }
        let needsYou = max(counts.needsYou, live.filter { state(of: $0) == "needs_you" }.count)
        let model = IslandModel.make(needsYou: needsYou,
                                     working: live.filter { state(of: $0) == "working" }.count,
                                     unread: live.filter { state(of: $0) == "unread" }.count)
        lastIslandModel = model
        lastLiveSessions = live
        NSApp.dockTile.badgeLabel = incompatibility == nil && model.badge > 0 ? "\(model.badge)" : nil
        refreshStatusMenu()
        island.update(model: incompatibility == nil ? model : .empty,
                      sessions: incompatibility == nil ? live.filter { state(of: $0) == "needs_you" || state(of: $0) == "working" } : [])
        window.needsYouChanged(needsYou)
    }

    private func refreshStatusMenu() {
        let guide = incompatibility.map(compatibilityGuide(for:))
        if guide != nil {
            NSApp.dockTile.badgeLabel = nil
            island.update(model: .empty, sessions: [])
        }
        statusMenu.update(model: lastIslandModel, sessions: lastLiveSessions, guide: guide, checking: isCheckingCompatibility)
    }

    func hubSaidUnauthorized() {
        socket?.stop()
        incompatibility = nil
        isCheckingCompatibility = false
        window.hideCompatibilityGuide()
        uiPlacements.reset()
        resetSavedPrompts()
        resetConversationSidebar()
        refreshStatusMenu()
        window.showSetup()
    }

    // MARK: Pairing

    func pair(_ raw: String) async -> Result<String, PairFailure> {
        let link: PairLink
        switch PairLink.parse(raw) {
        case let .success(parsed): link = parsed
        case let .failure(failure): return .failure(PairFailure(code: failure.code))
        }
        do {
            let account = try await Pairing(store: store).pair(link)
            uiPlacements.reset()
            resetSavedPrompts()
            sessions = []
            resetConversationSidebar()
            self.account = account
            incompatibility = nil
            isCheckingCompatibility = false
            window.hideCompatibilityGuide()
            let newClient = HubClient(account: account)
            client = newClient
            configureClient(newClient)
            connect()
            window.show(route: .persona)
            return .success(account.url.host ?? account.url.absoluteString)
        } catch let error as HubError {
            return .failure(PairFailure(code: profile.errorCode(error.code)))
        } catch {
            return .failure(PairFailure(code: "unreachable"))
        }
    }

    func signOut() async {
        socket?.stop()
        socket = nil
        incompatibility = nil
        isCheckingCompatibility = false
        window.hideCompatibilityGuide()
        uiPlacements.reset()
        resetSavedPrompts()
        await Pairing(store: store).signOut()
        account = nil
        client = nil
        sessions = []
        resetConversationSidebar()
        counts = CountsBook()
        countsChanged()
        window.showSetup()
    }

    func settingsValue() -> Value {
        settings.value(hub: account?.url.absoluteString ?? "", device: account?.deviceName ?? Host.current().localizedName ?? "Mac")
    }

    func placementEditorValue() -> Value {
        let terminal = ConversationHeaderPlacement.terminal
        return .record(placementEditorValue(uiPlacements.editor(for: terminal.id), fallback: terminal.defaultVisibility(on: .mac)))
    }

    var supportsOrthogonalConversationPins: Bool {
        sidebarAssistant?.supportsOrthogonalConversationPins == true
    }

    var directionMarkVisible: Bool {
        SidebarConversationPlacement.directionBadge.shows(in: shellPlacements.sidebar)
    }

    func secondaryPlacementValue(in region: SecondaryPlacementRegion) -> Value {
        let projection = uiPlacements.currentProjection(in: region.id)
        let placements = shellPlacements
        func value(_ action: some SecondaryPlacementAction) -> Value {
            .string(placements.secondaryVisibility(action, in: projection).rawValue)
        }
        switch region {
        case .inboxList: return .record(["history": value(InboxListPlacement.history)])
        case .agentDirectory:
            return .record(["search": value(AgentDirectoryPlacement.search), "filters": value(AgentDirectoryPlacement.filters)])
        default: return .null
        }
    }

    func secondaryEditorValue() -> Value {
        let groups: [(SecondaryPlacementRegion, String)] = [
            (.sidebarConversations, "Layout.ConversationRows"), (.inboxList, "Nav.Inbox"), (.agentDirectory, "Nav.Agents"),
        ]
        let orthogonalAvailable = supportsOrthogonalConversationPins
        return .list(groups.map { region, title in
            var group = placementEditorValue(uiPlacements.editor(in: region.id), fallback: .pinned)
            group["id"] = .string(region.rawValue)
            group["title"] = .string(title)
            if region == .sidebarConversations {
                group["available"] = .bool(orthogonalAvailable)
            }
            group["actions"] = .list(region.actions(on: .mac).map { action in
                let editor = uiPlacements.editor(for: action.id, in: region.id)
                var row = placementEditorValue(editor, fallback: action.defaultVisibility(on: .mac))
                row["id"] = .string(action.rawValue)
                if region == .sidebarConversations {
                    row["visibility"] = .string(directionMarkVisible ? "pinned" : "hidden")
                    row["allowsMore"] = .bool(false)
                    row["available"] = .bool(orthogonalAvailable)
                    row["unavailableReason"] = .string(orthogonalAvailable ? "" : ConversationSidebar.directionBadgeUnavailableReasonKey)
                } else if !editor.hasOverride {
                    row["visibility"] = .string("default")
                }
                return .record(row)
            })
            return .record(group)
        })
    }

    func editSecondaryPlacement(region key: String, id: String, choice: String) async {
        guard let region = SecondaryPlacementRegion(rawValue: key) else { return }
        let actions = region.actions(on: .mac)
        guard !actions.isEmpty else { return }
        if region == .sidebarConversations, !supportsOrthogonalConversationPins, choice != "retry" { return }
        switch choice {
        case "retry": uiPlacements.retry()
        case "restore": await uiPlacements.restoreDefaults(in: region.id)
        default:
            guard let action = actions.first(where: { $0.rawValue == id }) else { return }
            await uiPlacements.edit(.setVisibility(UIPlacementVisibility(rawValue: choice)), entry: action.id, in: region.id)
        }
    }

    func savedPromptEditorValue() -> Value {
        let reader = savedPrompts.placements
        var settings = placementEditorValue(reader.editor(), fallback: .more)
        settings["assistant"] = .string(savedPrompts.manager.flatMap { promptManagerNames[$0.rawValue] } ?? "")
        settings["generation"] = .int(savedPrompts.generation)
        settings["prompts"] = .list(savedPrompts.prompts.map { prompt in
            var entry = placementEditorValue(reader.editor(for: SavedPromptPlacement.entry(prompt.id)), fallback: .more)
            entry["id"] = .string(prompt.id)
            entry["name"] = .string(prompt.name)
            return .record(entry)
        })
        return .record(settings)
    }

    private func placementEditorValue(_ editor: UIPlacementReader.Editor, fallback: UIPlacementVisibility) -> [String: Value] {
        [
            "status": .string(editor.status.rawValue),
            "visibility": .string((editor.visibility ?? fallback).rawValue),
            "hasOverride": .bool(editor.hasOverride),
            "canRetry": .bool(editor.canRetry),
            "feedback": .string(editor.feedback?.rawValue ?? ""),
        ]
    }

    func editTerminalPlacement(_ choice: String) async {
        let terminal = ConversationHeaderPlacement.terminal
        switch choice {
        case "retry": uiPlacements.retry()
        case "restore": await uiPlacements.edit(.restoreDefault, entry: terminal.id)
        default: await uiPlacements.edit(.setVisibility(UIPlacementVisibility(rawValue: choice)), entry: terminal.id)
        }
    }

    // MARK: Layout recommendation update

    private func recommendationEditor() -> UIPlacementReader.Editor {
        uiPlacements.editor(in: ConversationHeaderPlacement.region.id)
    }

    private func recommendationStatusKey(_ editor: UIPlacementReader.Editor) -> String {
        switch editor.status {
        case .loading, .saving, .legacyHub, .unavailable, .readOnly:
            return "Layout.\(editor.status.rawValue)"
        case .ready:
            switch editor.feedback {
            case .conflict: return "Layout.conflict"
            case .saveFailed: return "Layout.saveFailed"
            case nil: return ""
            }
        }
    }

    private func recommendationRegionTitle(_ id: UIPlacementRegionID) -> String {
        if id == ConversationHeaderPlacement.region.id { return l10n("Layout.Header") }
        if id == MessageProcessBlock.regionID { return l10n("Layout.MessageBlocks") }
        switch id.rawValue {
        case SecondaryPlacementRegion.sidebarConversations.id.rawValue: return l10n("Layout.ConversationRows")
        case SecondaryPlacementRegion.inboxList.id.rawValue: return l10n("Layout.Recommendation.Region.inbox-list")
        case SecondaryPlacementRegion.agentDirectory.id.rawValue: return l10n("Layout.Recommendation.Region.agent-directory")
        default: return l10n("Layout.Recommendation.Layout")
        }
    }

    private func recommendationEntryTitle(_ id: UIPlacementID, in regionId: UIPlacementRegionID) -> String {
        if regionId == ConversationHeaderPlacement.region.id, id == ConversationHeaderPlacement.terminal.id {
            return l10n("Layout.Terminal")
        }
        if regionId == MessageProcessBlock.regionID {
            if id == MessageProcessBlock.answer.id { return l10n("Layout.AssistantReply") }
            if id == MessageProcessBlock.backgroundActivity.id {
                return l10n("Layout.Recommendation.Entry.background-activity")
            }
        }
        let secondaryKey = "Layout.Secondary.\(id.rawValue)"
        let secondaryTitle = l10n(secondaryKey)
        if secondaryTitle != secondaryKey { return secondaryTitle }
        return l10n("Layout.Recommendation.Setting")
    }

    private func recommendationChangeTitle(_ change: UIPlacementRecommendationChange) -> String {
        if let entryId = change.entryId {
            return recommendationEntryTitle(entryId, in: change.regionId)
        }
        switch change.leaf {
        case .limit: return l10n("Layout.Recommendation.VisibleLimit")
        case .variant: return l10n("Layout.Recommendation.Appearance")
        case .indent: return l10n("Layout.Recommendation.Indent")
        default: return l10n("Layout.Recommendation.Layout")
        }
    }

    private func recommendationFieldLabel(_ change: UIPlacementRecommendationChange) -> String {
        guard change.entryId != nil else { return "" }
        switch change.leaf {
        case .slot: return l10n("Layout.Recommendation.Placement")
        case .entryVariant: return l10n("Layout.Recommendation.Appearance")
        case .order: return l10n("Layout.Recommendation.Order")
        default: return ""
        }
    }

    private func recommendationValueText(_ value: UIPlacementRecommendationValue?, leaf: UIPlacementLeaf,
                                         entryId: UIPlacementID?) -> String {
        guard let value else {
            switch leaf {
            case .binding: return l10n("Layout.Recommendation.NotAdded")
            case .limit: return l10n("Layout.Recommendation.Unlimited")
            default: return l10n("Layout.Default")
            }
        }
        switch value {
        case .visibility(let visibility):
            switch visibility {
            case .pinned: return l10n("Layout.Shown")
            case .more: return l10n("Layout.more")
            case .hidden: return l10n("Layout.hidden")
            case .unknown: return l10n("Layout.Default")
            }
        case .slot(let slot):
            switch slot.rawValue {
            case "in-composer": return l10n("Layout.Recommendation.ComposerRow")
            case "bottom-bar": return l10n("Layout.Recommendation.BottomBar")
            default: return l10n("Layout.Recommendation.CustomValue")
            }
        case .entryVariant(let variant):
            if entryId == ComposerActionPlacement.model.id {
                switch variant.rawValue {
                case "full": return l10n("Layout.Recommendation.NameAndEffort")
                case "compact": return l10n("Layout.Recommendation.IconOnly")
                default: break
                }
            }
            return l10n("Layout.Recommendation.CustomValue")
        case .order(let position):
            return l10n("Layout.Recommendation.Position", String(position))
        case .limit(let limit):
            return l10n("Layout.Recommendation.Items", String(limit))
        case .variant(let variant):
            return variant.rawValue
        case .indent(let indent):
            let anchor: String
            switch indent.anchor {
            case .disclosure: anchor = l10n("Layout.Recommendation.Disclosure")
            case .dot: anchor = l10n("Layout.Recommendation.StatusDot")
            default: anchor = l10n("Layout.Default")
            }
            return l10n("Layout.Recommendation.IndentSummary",
                        String(indent.headingUnits ?? 0), String(indent.rowUnits ?? 0), anchor)
        }
    }

    private func syncRecommendationSelection(for plan: UIPlacementRecommendationPlan) {
        let key = "\(plan.revision.rawValue)|\(plan.recommendationDigest)"
        if recommendationReviewKey != key {
            recommendationReviewKey = key
            recommendationSelection = plan.defaultSelection
        }
    }

    func recommendationEditorValue() -> Value {
        let editor = recommendationEditor()
        let plan = uiPlacements.recommendationUpdatePlan
        syncRecommendationSelection(for: plan)
        let editable = editor.status == .ready
        let visible = editable && plan.available && !plan.changes.isEmpty
            && ignoredRecommendationDigest != plan.recommendationDigest
        var summary = l10n("Layout.Recommendation.Changes", String(plan.changes.count))
        if plan.safeCount > 0 {
            summary += " · " + l10n("Layout.Recommendation.Safe", String(plan.safeCount))
        }
        if plan.overrideCount > 0 {
            summary += " · " + l10n("Layout.Recommendation.CustomKept", String(plan.overrideCount))
        }
        let regions = plan.regions.map { region in
            Value.record([
                "id": .string(region.regionId.rawValue),
                "title": .string(recommendationRegionTitle(region.regionId)),
                "changes": .list(region.changes.map { change in
                    let field = recommendationFieldLabel(change)
                    let before = recommendationValueText(change.currentValue, leaf: change.leaf, entryId: change.entryId)
                    let after = recommendationValueText(change.recommendedValue, leaf: change.leaf, entryId: change.entryId)
                    let diff = field.isEmpty ? "\(before) → \(after)" : "\(field) · \(before) → \(after)"
                    return .record([
                        "id": .string(change.id),
                        "title": .string(recommendationChangeTitle(change)),
                        "diff": .string(diff),
                        "custom": .bool(change.overwritesUserOverride),
                        "customLabel": .string(l10n("Layout.Recommendation.Custom")),
                        "selected": .bool(recommendationSelection.contains(change.id)),
                    ])
                }),
            ])
        }
        let undo = uiPlacements.protectedUndo
        let undoTitle: String
        let undoHint: String
        if undo?.presetId == .compactFocus {
            undoTitle = l10n("Layout.Recommendation.UndoPreset")
            undoHint = l10n("Layout.Recommendation.UndoCompactHint")
        } else if undo?.presetId != nil {
            undoTitle = l10n("Layout.Recommendation.UndoPreset")
            undoHint = l10n("Layout.Recommendation.UndoPresetHint")
        } else {
            undoTitle = l10n("Layout.Recommendation.UndoGrouped")
            undoHint = l10n("Layout.Recommendation.UndoGroupedHint")
        }
        return .record([
            "available": .bool(visible),
            "summary": .string(summary),
            "reviewing": .bool(recommendationReviewOpen && plan.available && !plan.changes.isEmpty),
            "regions": .list(regions),
            "selected": .int(recommendationSelection.count),
            "reassurance": .string(l10n("Layout.Recommendation.Reassurance")),
            "customSettings": .string(l10n("Layout.Recommendation.CustomSettings")),
            "applyTitle": .string(l10n("Layout.Recommendation.Apply")),
            "title": .string(l10n("Layout.Recommendation.SheetTitle")),
            "status": .string(recommendationStatusKey(editor)),
            "busy": .bool(editor.status == .saving),
            "undoAvailable": .bool(undo != nil),
            "undoTitle": .string(undoTitle),
            "undoHint": .string(undoHint),
            "undoButton": .string(l10n("Layout.Recommendation.Undo")),
            "undoBusy": .bool(editor.status == .saving),
            "undoDisabled": .bool(editor.status != .ready),
        ])
    }

    func openRecommendationReview() {
        recommendationReviewOpen = true
        syncRecommendationSelection(for: uiPlacements.recommendationUpdatePlan)
        window.recommendationChanged()
    }

    func closeRecommendationReview() {
        recommendationReviewOpen = false
        window.recommendationChanged()
    }

    func approveRecommendationChange(_ id: String) {
        setRecommendationSelection(id, selected: true)
    }

    func cancelRecommendationChange(_ id: String) {
        setRecommendationSelection(id, selected: false)
    }

    private func setRecommendationSelection(_ id: String, selected: Bool) {
        let plan = uiPlacements.recommendationUpdatePlan
        syncRecommendationSelection(for: plan)
        guard plan.changes.contains(where: { $0.id == id }) else { return }
        if selected {
            recommendationSelection.insert(id)
        } else {
            recommendationSelection.remove(id)
        }
        window.recommendationChanged()
    }

    func ignoreRecommendation() {
        let digest = uiPlacements.recommendationUpdatePlan.recommendationDigest
        guard !digest.isEmpty else { return }
        ignoredRecommendationDigest = digest
        UserDefaults.standard.set(digest, forKey: "layoutRecommendation.ignored.macos:regular")
        window.recommendationChanged()
    }

    func applyRecommendationSelection() async -> Bool {
        let plan = uiPlacements.recommendationUpdatePlan
        syncRecommendationSelection(for: plan)
        let selection = recommendationSelection
        let outcome = await uiPlacements.applyRecommendationUpdate(selecting: selection)
        switch outcome {
        case .applied, .noChange:
            recommendationReviewOpen = false
            window.recommendationChanged()
            return true
        case .conflict, .failed, .readOnly, .unavailable:
            window.recommendationChanged()
            return false
        }
    }

    func undoProtectedChange() async {
        _ = await uiPlacements.undoProtectedChange()
        window.recommendationChanged()
    }

    private func applySettings() {
        island.setEnabled(settings.island)
        notifier.enabled = settings.notifications
        dictation.apply(settings)
    }

    // MARK: Navigation

    func navigate(routeName: String) {
        open(path: Self.paths[routeName] ?? "/")
    }

    func open(path raw: String) {
        let parts = raw.split(separator: "?", maxSplits: 1).map(String.init)
        let route = AppRoute.parse(path: parts.first ?? "/", query: parts.count > 1 ? parts[1] : "")
        if account == nil { window.showSetup(); return }
        if route.opensNatively(screens: Set(profile.screens)) {
            window.show(route: route)
        } else {
            openWeb(path: raw)
        }
    }

    func openWeb(path: String) {
        guard path.hasPrefix("/"), !path.hasPrefix("//"), let url = account?.webURL(route: path) else { return }
        NSWorkspace.shared.open(url)
    }

    func handle(url: URL) {
        if url.host?.lowercased() == "pair" {
            window.show()
            window.showSetup(link: url.absoluteString)
        } else if let route = AppRoute.deepLink(url) {
            window.show()
            open(path: route.path)
        }
    }

    func perform(_ action: AppAction) {
        switch action {
        case .newChat: open(path: "/persona/new")
        case .search: window.focusSearch()
        case .refresh: window.reload()
        case .toggleSidebar: window.toggleSidebar()
        case .openInBrowser: openWeb(path: window.currentRoute.path)
        case .signOut: Task { await signOut() }
        case .showMainWindow: window.show()
        }
    }

    func perform(_ shortcut: Shortcut) {
        switch shortcut.target {
        case let .route(name): window.show(); navigate(routeName: name)
        case let .action(action): perform(action)
        }
    }
}
