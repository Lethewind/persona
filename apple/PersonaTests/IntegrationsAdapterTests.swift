import Foundation
import PersonaIntegrations
import PersonaWire
import Testing
@testable import Persona

@MainActor
struct IntegrationsAdapterTests {
    private static let hubURL = URL(string: "https://hub.example.com/persona")!
    private static let tunnelURL = URL(string: "http://127.0.0.1:41880/persona")!

    @Test(arguments: [
        ("HtTpS://Mixed-Case-Hub.local:443/base//api/v1///?foo=bar#frag", "https://mixed-case-hub.local/base"),
        ("HTTP://Hub.Example.com:80/", "http://hub.example.com"),
        ("https://Hub.Example.com:8443/base%2Fchild/api/v1", "https://hub.example.com:8443/base%2Fchild"),
        ("https://Hub.Example.com:80/base", "https://hub.example.com:80/base"),
    ])
    func normalizesHubBaseURL(_ address: String, _ expected: String) throws {
        let url = try #require(URL(string: address))
        #expect(IntegrationsHubScope.normalizedBaseURL(from: url).absoluteString == expected)
    }

    @Test func transportPreparePreservesManagerHeaderAndScopesCloudflareAccessToHubOrigin() throws {
        let access = try #require(HubAccess(clientID: "cf-id", clientSecret: "cf-secret"))
        let config = ServerConfig(url: Self.hubURL, token: "hub-token-1", access: access)

        var directRequest = URLRequest(url: Self.hubURL.appending(path: "api/v1/assistant/integrations"))
        directRequest.setValue("m-work", forHTTPHeaderField: APIClient.managerHeader)
        let preparedDirect = IntegrationsTransport.prepare(directRequest, config: config, locale: "ja")
        #expect(preparedDirect.value(forHTTPHeaderField: APIClient.managerHeader) == "m-work")
        #expect(preparedDirect.value(forHTTPHeaderField: "Authorization") == "Bearer hub-token-1")
        #expect(preparedDirect.value(forHTTPHeaderField: "Accept-Language") == "ja")
        #expect(preparedDirect.value(forHTTPHeaderField: CloudflareAccess.idHeader) == "cf-id")
        #expect(preparedDirect.value(forHTTPHeaderField: CloudflareAccess.secretHeader) == "cf-secret")
        #expect(preparedDirect.value(forHTTPHeaderField: "X-Client-Request-Id")?.isEmpty == false)

        // Over a loopback tunnel, Bearer + X-Persona-Manager stay while Cloudflare Access stays off loopback.
        var tunneledRequest = URLRequest(url: Self.tunnelURL.appending(path: "api/v1/assistant/integrations"))
        tunneledRequest.setValue("assistant", forHTTPHeaderField: APIClient.managerHeader)
        let preparedTunneled = IntegrationsTransport.prepare(tunneledRequest, config: config, locale: "zh-Hans")
        #expect(preparedTunneled.value(forHTTPHeaderField: APIClient.managerHeader) == "assistant")
        #expect(preparedTunneled.value(forHTTPHeaderField: "Authorization") == "Bearer hub-token-1")
        #expect(preparedTunneled.value(forHTTPHeaderField: "Accept-Language") == "zh-Hans")
        #expect(preparedTunneled.value(forHTTPHeaderField: CloudflareAccess.idHeader) == nil)
        #expect(preparedTunneled.value(forHTTPHeaderField: CloudflareAccess.secretHeader) == nil)
    }

    @Test(arguments: ["https://hub.example.com/other", "https://other.example.com/"])
    func noRedirectDelegateRefusesHTTPRedirects(_ target: String) async throws {
        let delegate = IntegrationsNoRedirectDelegate.shared
        let targetURL = try #require(URL(string: target))
        let response = try #require(HTTPURLResponse(
            url: Self.hubURL,
            statusCode: 302,
            httpVersion: "HTTP/1.1",
            headerFields: ["Location": target]
        ))
        let task = URLSession.shared.dataTask(with: Self.hubURL)
        let redirected: URLRequest? = await withCheckedContinuation { continuation in
            delegate.urlSession(
                URLSession.shared,
                task: task,
                willPerformHTTPRedirection: response,
                newRequest: URLRequest(url: targetURL)
            ) { next in
                continuation.resume(returning: next)
            }
        }
        #expect(redirected == nil)
    }

    @Test func requestsUseActiveAddressAndTunnelWithTheMatchingSession() async throws {
        let pin = try #require(HubTLSPin(String(repeating: "A", count: 43)))
        let access = try #require(HubAccess(clientID: "cf-id", clientSecret: "cf-secret"))
        let paired = ServerConfig(url: Self.hubURL, token: "paired")
        let activeURL = try #require(URL(string: "HTTPS://Active.Example.com:443/persona/api/v1/"))
        let active = ServerConfig(url: activeURL, token: "active", access: access, spkiPin: pin)
        let folder = FileManager.default.temporaryDirectory.appending(path: "integrations-route-" + UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) })
        model.registry = HubRegistry(hubs: [PairedHub(config: paired)])
        model.buildLinks()
        let hub = try #require(model.hub)
        let activeConfig: IntegrationsTransport.ActiveConfig = { @MainActor in hub.config }
        defer { HubTransport.route(activeURL, via: nil) }

        func client(
            _ scope: IntegrationsHubScope, expectedURL: String, token: String, session: URLSession, accessID: String?
        ) -> IntegrationsClient {
            let send: IntegrationsTransport.RawSessionSend = { request, selectedSession in
                let url = try #require(request.url)
                #expect(url.absoluteString == expectedURL)
                #expect(request.value(forHTTPHeaderField: "Authorization") == "Bearer \(token)")
                #expect(request.value(forHTTPHeaderField: CloudflareAccess.idHeader) == accessID)
                #expect(selectedSession === session)
                let response = try #require(HTTPURLResponse(url: url, statusCode: 200, httpVersion: nil, headerFields: nil))
                return (Data(#"{"default":"assistant","managers":[]}"#.utf8), response)
            }
            let transport = IntegrationsTransport.make(scope: scope, activeConfig: activeConfig, locale: { "en" }, send: send)
            return IntegrationsClient(baseURL: scope.routedBaseURL, usesExtensionRoutes: scope.usesExtensionRoutes, transport: transport)
        }

        let initial = try #require(IntegrationsHubScope.current(from: model))
        let initialClient = client(initial, expectedURL: "https://hub.example.com/persona/api/v1/managers", token: "paired",
                                   session: IntegrationsNoRedirectDelegate.session, accessID: nil)
        #expect(try await initialClient.roster() != nil)

        hub.live.adoptRoute(active)
        let direct = try #require(IntegrationsHubScope.current(from: model))
        #expect(direct.config == active)
        let directClient = client(direct, expectedURL: "https://active.example.com/persona/api/v1/managers", token: "active",
                                  session: active.session(for: activeURL, otherwise: IntegrationsNoRedirectDelegate.session), accessID: "cf-id")
        #expect(try await directClient.roster() != nil)
        await #expect(throws: IntegrationFailure.transport) { try await initialClient.roster() }

        HubTransport.route(activeURL, via: Self.tunnelURL)
        let tunneled = try #require(IntegrationsHubScope.current(from: model))
        #expect(tunneled.config == direct.config)
        #expect(tunneled.routedBaseURL == Self.tunnelURL)
        let tunneledClient = client(tunneled, expectedURL: "http://127.0.0.1:41880/persona/api/v1/managers", token: "active",
                                    session: IntegrationsNoRedirectDelegate.session, accessID: nil)
        #expect(try await tunneledClient.roster() != nil)
        await #expect(throws: IntegrationFailure.transport) { try await directClient.roster() }

        HubTransport.unroute(activeURL, from: Self.tunnelURL)
        #expect(IntegrationsHubScope.current(from: model) == direct)
        await #expect(throws: IntegrationFailure.transport) { try await tunneledClient.roster() }
        #expect(try await directClient.roster() != nil)
    }

    @Test func hostReusesStoreAcrossAssistantSwitchesAndRebuildsOnHubOrCredentialChange() async throws {
        let host = IntegrationsHost()
        var createdScopes: [IntegrationsHubScope] = []
        host.configureFactory { scope in
            createdScopes.append(scope)
            let client = IntegrationsClient(baseURL: scope.routedBaseURL, usesExtensionRoutes: scope.usesExtensionRoutes) { request in
                let url = try #require(request.url)
                let response = try #require(HTTPURLResponse(url: url, statusCode: 200, httpVersion: "HTTP/1.1", headerFields: nil))
                if url.path.hasSuffix("/managers") {
                    let body = #"{"default":"assistant","managers":[{"id":"assistant","name":"Home","online":true,"integrations_projection_v1":true},{"id":"m-work","name":"Work","online":true,"integrations_projection_v1":true}]}"#
                    return (Data(body.utf8), response)
                }
                let body = #"{"items":[],"counts":{"all":0,"channels":0,"data":0,"tools":0},"availability":[]}"#
                return (Data(body.utf8), response)
            }
            return IntegrationsStore(client: client)
        }

        let scopeA = IntegrationsHubScope(
            group: "",
            config: ServerConfig(url: Self.hubURL, token: "token-a"),
            routedBaseURL: Self.hubURL,
            usesExtensionRoutes: true,
            isDemo: false
        )
        let firstStore = try #require(await host.sync(scope: scopeA, manager: IntegrationManagerID("assistant")))
        #expect(firstStore.viewState.manager == IntegrationManagerID("assistant"))

        // Switching assistants on the same hub reuses the exact Store instance.
        let secondStore = try #require(await host.sync(scope: scopeA, manager: IntegrationManagerID("m-work")))
        #expect(firstStore === secondStore)
        #expect(secondStore.viewState.manager == IntegrationManagerID("m-work"))
        #expect(createdScopes.count == 1)

        // Changing credential token rebuilds the Store.
        var scopeB = scopeA
        scopeB.config.token = "token-b"
        let thirdStore = try #require(await host.sync(scope: scopeB, manager: IntegrationManagerID("m-work")))
        #expect(thirdStore !== firstStore)
        #expect(createdScopes.count == 2)

        // Changing tunnel route rebuilds the Store.
        var scopeC = scopeB
        scopeC.routedBaseURL = Self.tunnelURL
        let fourthStore = try #require(await host.sync(scope: scopeC, manager: IntegrationManagerID("m-work")))
        #expect(fourthStore !== thirdStore)
        #expect(createdScopes.count == 3)
    }

    private actor ConflictHubState {
        var channelGetCount = 0
        var channelPutCount = 0
        var extensionGetCount = 0
        var extensionPutCount = 0
        var capturedManagers: [String?] = []

        func respond(to req: LocalRequest) throws -> Data {
            capturedManagers.append(req.headers[APIClient.managerHeader])
            switch (req.method, req.path) {
            case ("GET", "/persona/api/v1/managers"):
                return Data(#"{"default":"assistant","managers":[{"id":"assistant","name":"Personal","online":true,"integrations_projection_v1":true}]}"#.utf8)
            case ("GET", "/persona/api/v1/assistant/integrations"):
                return Data(#"{"items":[],"counts":{"all":0,"channels":0,"data":0,"tools":0},"availability":[]}"#.utf8)
            case ("GET", "/persona/api/v1/channels/wechat"):
                channelGetCount += 1
                let rev = channelGetCount == 1 ? "rev-1" : "rev-2"
                let hours = channelGetCount == 1 ? 12 : 18
                return Data(#"{"id":"wechat","name":"WeChat","revision":"\#(rev)","enabled":true,"thread_mode":"per_topic","thread_idle_hours":\#(hours),"target":{"kind":"main"},"target_override":{"mode":"topics"}}"#.utf8)
            case ("PUT", "/persona/api/v1/channels/wechat"):
                channelPutCount += 1
                if channelPutCount == 1 {
                    throw APIError(status: 409, message: "Settings changed", fields: ["code": "settings_moved"])
                }
                return Data(#"{"id":"wechat","name":"WeChat","revision":"rev-3","enabled":true,"thread_mode":"per_group_and_topic","thread_idle_hours":24,"target":{"kind":"new"},"target_override":{"mode":"topics"}}"#.utf8)
            case ("GET", "/persona/api/v1/extensions/notes/-/"):
                extensionGetCount += 1
                if extensionGetCount == 1 {
                    return Data(#"{"id":"notes","revision":"e-1","config":{"title":"Local","folder":"Inbox","hidden_flag":true},"form":{"fields":[]}}"#.utf8)
                }
                return Data(#"{"id":"notes","revision":"e-2","config":{"title":"Local","folder":"Archive","hidden_flag":true},"form":{"fields":[]}}"#.utf8)
            case ("PUT", "/persona/api/v1/extensions/notes/-/config"):
                extensionPutCount += 1
                if extensionPutCount == 1 {
                    throw APIError(status: 409, message: "Settings changed", fields: ["code": "settings_moved"])
                }
                let rawBody = try #require(req.body)
                let decoded = try JSON.decoder.decode(JSONValue.self, from: rawBody)
                #expect(decoded["expected_revision"] == .string("e-2"))
                #expect(decoded["config"]?["title"] == .string("Renamed"))
                #expect(decoded["config"]?["folder"] == .string("Archive"))
                #expect(decoded["config"]?["hidden_flag"] == .bool(true))
                return Data(#"{"id":"notes","revision":"e-3","config":{"title":"Renamed","folder":"Archive","hidden_flag":true},"form":{"fields":[]}}"#.utf8)
            default:
                throw APIError(status: 404, message: "Not found")
            }
        }
    }

    @Test func channelAndExtensionConflictPreservationAndMergeFlow() async throws {
        let scope = IntegrationsHubScope(
            group: "",
            config: ServerConfig(url: Self.hubURL, token: "token-live"),
            routedBaseURL: Self.hubURL,
            usesExtensionRoutes: true,
            isDemo: false
        )
        let state = ConflictHubState()
        let transport: APIClient.Transport = { req in
            try await state.respond(to: req)
        }

        let host = IntegrationsHost()
        let store = try #require(await host.sync(scope: scope, manager: IntegrationManagerID("assistant"), localTransport: transport))

        // Channel 409 conflict -> keep draft -> refresh -> merge -> save.
        let channelRef = IntegrationRef(manager: IntegrationManagerID("assistant"), kind: .channel, id: IntegrationResourceID("wechat"))
        await store.send(.showEditor(channelRef))
        let baseSnapshot = try #require(store.viewState.editor?.base.map(ChannelSettingsSnapshot.init))
        #expect(baseSnapshot.savedTarget == .main)
        #expect(baseSnapshot.targetOverrideMode == "topics")

        let channelDraft = ChannelRoutingEdit(target: .new, threadMode: .perGroupAndTopic, threadIdleHours: 24)
        await store.send(.edit(channelRef, .channel(channelDraft)))
        await store.send(.save(channelRef))
        #expect(store.viewState.editor?.conflict != nil)
        #expect(store.viewState.editor?.draft == .channel(channelDraft))
        #expect(store.viewState.editor?.canSave == false)

        await store.send(.refreshEditor(channelRef))
        let latestChannel = try #require(store.viewState.editor?.conflict?.latest)
        let mergedChannel = ChannelSettingsSnapshot.mergeDraft(channelDraft, onto: latestChannel)
        await store.send(.resolveConflict(channelRef, .merge(.channel(mergedChannel))))
        #expect(store.viewState.editor?.canSave == true)
        await store.send(.save(channelRef))
        #expect(store.viewState.editor?.base?.revision == "rev-3")
        #expect(store.viewState.editor?.draft == nil)

        // Extension 409 conflict -> keep draft -> refresh -> 3-way merge preserves remote + hidden fields -> save.
        let extRef = IntegrationRef(manager: IntegrationManagerID("assistant"), kind: .extension, id: IntegrationResourceID("notes"))
        await store.send(.showEditor(extRef))
        let originalConfig = try #require(store.viewState.editor?.base?.configuration)
        let editedConfig = ExtensionConfigMerge.setting(originalConfig, at: ["title"], to: .string("Renamed"))
        await store.send(.edit(extRef, .extensionConfiguration(editedConfig)))
        await store.send(.save(extRef))
        #expect(store.viewState.editor?.conflict != nil)
        #expect(store.viewState.editor?.draft == .extensionConfiguration(editedConfig))

        await store.send(.refreshEditor(extRef))
        let latestExt = try #require(store.viewState.editor?.conflict?.latest)
        let mergedExt = ExtensionConfigMerge.threeWayMerge(
            originalBase: originalConfig,
            localDraft: editedConfig,
            latestBase: latestExt.configuration ?? [:]
        )
        #expect(mergedExt["title"] == .string("Renamed"))
        #expect(mergedExt["folder"] == .string("Archive"))
        #expect(mergedExt["hidden_flag"] == .bool(true))

        await store.send(.resolveConflict(extRef, .merge(.extensionConfiguration(mergedExt))))
        await store.send(.save(extRef))
        #expect(store.viewState.editor?.base?.revision == "e-3")
        #expect(store.viewState.editor?.draft == nil)

        // Roster call sends no manager header; every assistant/domain call sends X-Persona-Manager.
        let capturedManagers = await state.capturedManagers
        let firstManager = try #require(capturedManagers.first)
        #expect(firstManager == nil)
        #expect(capturedManagers.dropFirst().allSatisfy { $0 == "assistant" })
    }

    @Test func catalogFiltersSectionEditabilityAndThreeWayMergeHelpers() {
        let manager = IntegrationManagerID("assistant")
        let channelItem = IntegrationCatalogItem(
            ref: IntegrationRef(manager: manager, kind: .channel, id: IntegrationResourceID("apps")),
            name: "Persona Apps",
            origin: .standaloneChannel,
            capabilities: [.channels],
            availability: IntegrationAvailability(state: .readOnly)
        )
        let extItem = IntegrationCatalogItem(
            ref: IntegrationRef(manager: manager, kind: .extension, id: IntegrationResourceID("github")),
            name: "GitHub",
            origin: .installedExtension,
            capabilities: [.data, .tools],
            availability: IntegrationAvailability(state: .available)
        )
        let catalog = IntegrationCatalog(
            items: [channelItem, extItem],
            counts: IntegrationCounts(all: 2, channels: 1, data: 1, tools: 1),
            availability: []
        )

        #expect(IntegrationCatalogFilter.all.count(in: catalog.counts) == 2)
        #expect(IntegrationCatalogFilter.channels.count(in: catalog.counts) == 1)
        #expect(IntegrationsPresentation.filteredItems(from: catalog, filter: .channels).map(\.ref) == [channelItem.ref])
        #expect(IntegrationsPresentation.filteredItems(from: catalog, filter: .tools).map(\.ref) == [extItem.ref])
        #expect(IntegrationsPresentation.status(for: channelItem.availability, ref: channelItem.ref).tone == .positive)

        // File-managed credentials coexist with editable service controls (`edit == .settings`).
        let fileCredsEditable = IntegrationSection(
            kind: .connection,
            ref: IntegrationRef(manager: manager, kind: .service, id: IntegrationResourceID("mail")),
            availability: IntegrationAvailability(state: .available),
            edit: .settings,
            credentialsReadOnly: true
        )
        #expect(IntegrationsPresentation.isSectionEditable(fileCredsEditable))

        let readOnlySection = IntegrationSection(
            kind: .extensionConfiguration,
            ref: extItem.ref,
            availability: IntegrationAvailability(state: .readOnly),
            edit: .settings
        )
        #expect(!IntegrationsPresentation.isSectionEditable(readOnlySection))

        // 3-way nested object merge preserves untouched remote fields and removes deleted local keys.
        let orig: [String: JSONValue] = ["nested": .object(["a": .string("1"), "b": .string("2")]), "drop": .bool(true)]
        let draft: [String: JSONValue] = ["nested": .object(["a": .string("local"), "b": .string("2")])]
        let latest: [String: JSONValue] = ["nested": .object(["a": .string("1"), "b": .string("remote")]), "drop": .bool(true), "added": .number(7)]
        let merged = ExtensionConfigMerge.threeWayMerge(originalBase: orig, localDraft: draft, latestBase: latest)
        #expect(merged["nested"]?["a"] == .string("local"))
        #expect(merged["nested"]?["b"] == .string("remote"))
        #expect(merged["drop"] == nil)
        #expect(merged["added"] == .number(7))

        // Entry lists and object arrays are never treated as destructive string lists.
        let stringArrayField = ExtensionField(name: "tags", type: "array", items: ExtensionItems(type: "string"))
        #expect(IntegrationsPresentation.isEditableStringList(stringArrayField, value: .array([.string("a")])))
        #expect(!IntegrationsPresentation.isEditableStringList(stringArrayField, value: .array([.object(["id": .string("1")])])))

        let entryListField = ExtensionField(
            name: "accounts",
            type: "array",
            items: ExtensionItems(type: "object", fields: [ExtensionField(name: "host", type: "string")]),
            secret: ExtensionEntrySecret(name: "token", title: "Token")
        )
        let savedEntries: JSONValue = .array([.object(["id": .string("acc-1"), "host": .string("example.com")])])
        #expect(entryListField.isEntryList)
        #expect(!IntegrationsPresentation.isEditableStringList(entryListField, value: savedEntries))
        #expect(IntegrationsPresentation.arrayControlKind(entryListField, value: savedEntries) == .preservedEntries)

        // Schema-defined multi-select enum arrays and machine-list arrays route to structured controls, not free-text lists.
        let enumArrayField = ExtensionField(
            name: "modes",
            type: "array",
            items: ExtensionItems(type: "string", enum: [
                ExtensionFormChoice(value: .string("fast"), title: "Fast"),
                ExtensionFormChoice(value: .string("safe"), title: "Safe"),
            ])
        )
        #expect(IntegrationsPresentation.arrayControlKind(enumArrayField, value: .array([.string("fast")])) == .enumMultiSelect)
        #expect(!IntegrationsPresentation.isEditableStringList(enumArrayField, value: .array([.string("fast")])))

        let machineArrayField = ExtensionField(
            name: "machines",
            type: "array",
            items: ExtensionItems(type: "string", format: "machine", os: ["darwin"])
        )
        #expect(IntegrationsPresentation.arrayControlKind(machineArrayField, value: .array([.string("mac-1")])) == .machineSwitches)
        #expect(!IntegrationsPresentation.isEditableStringList(machineArrayField, value: .array([.string("mac-1")])))

        let launcherField = ExtensionField(name: "runner", type: "string", format: "launcher")
        let nestedObject = ExtensionField(name: "nested", type: "object", fields: [launcherField])
        #expect(IntegrationsPresentation.hasLauncherPickerField([nestedObject]))
        #expect(!IntegrationsPresentation.hasLauncherPickerField([stringArrayField, machineArrayField]))

        let configWithEntries: [String: JSONValue] = ["title": .string("Old"), "accounts": savedEntries]
        let updatedConfig = ExtensionConfigMerge.setting(configWithEntries, at: ["title"], to: .string("New"))
        #expect(updatedConfig["accounts"] == savedEntries)
    }

    @Test func hubManagerDecodesCapabilitiesCatalogFlagAndDefaultsToNilOnOlderHubs() throws {
        let modern = try JSON.decoder.decode(
            HubManager.self,
            from: Data(#"{"id":"assistant","name":"Personal","online":true,"capabilities_catalog_v1":true}"#.utf8)
        )
        #expect(modern.capabilitiesCatalogV1 == true)

        let older = try JSON.decoder.decode(
            HubManager.self,
            from: Data(#"{"id":"m-old","name":"Older","online":true}"#.utf8)
        )
        #expect(older.capabilitiesCatalogV1 == nil)
    }

    @Test func capabilitiesPresentationFiltersFoldsHandlesUnknownsAndPreservesAll22Modules() throws {
        let repoRoot = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // PersonaTests
            .deletingLastPathComponent() // apple
            .deletingLastPathComponent() // repo root
        let fixtureURL = repoRoot.appending(path: "spec/fixtures/capabilities-catalog/views.json")
        struct Doc: Decodable {
            struct Entry: Decodable {
                struct Expected: Decodable { let catalog: CapabilityCatalog?; let detail: CapabilityDetail? }
                let expected: Expected
            }
            let cases: [Entry]
        }
        let doc = try JSONDecoder().decode(Doc.self, from: Data(contentsOf: fixtureURL))
        let catalog = try #require(doc.cases.first?.expected.catalog)

        // Zero-count categories are hidden; custom categories with count > 0 are preserved in order.
        let visible = IntegrationsPresentation.visibleCategories(from: catalog.categories)
        #expect(visible.map(\.id.rawValue) == ["data", "models_engines", "study-notes"])
        #expect(IntegrationsPresentation.categorySymbol(for: visible.last?.icon) == Theme.Icon.label)
        #expect(IntegrationsPresentation.categorySymbol(for: "completely_unknown_icon_token") == Theme.Icon.label)
        #expect(IntegrationsPresentation.categorySymbol(for: "channels") == Theme.Icon.channels)

        // Default All view folds tier == .advanced built-ins into advancedBuiltins while keeping featured items inline.
        let defaultResult = IntegrationsPresentation.filteredCapabilities(from: catalog, source: .all, category: nil, query: "")
        #expect(defaultResult.primary.map(\.ref.id.rawValue) == ["example-notes"])
        #expect(defaultResult.advancedBuiltins.map(\.ref.id.rawValue) == ["execution-pools"])

        // Switching to Built-in, selecting a specific category, or searching unfolds advanced built-ins directly into primary.
        let builtinResult = IntegrationsPresentation.filteredCapabilities(from: catalog, source: .builtin, category: nil, query: "")
        #expect(builtinResult.primary.map(\.ref.id.rawValue) == ["execution-pools"])
        #expect(builtinResult.advancedBuiltins.isEmpty)

        let categoryResult = IntegrationsPresentation.filteredCapabilities(
            from: catalog, source: .all, category: IntegrationCategoryID("models_engines"), query: ""
        )
        #expect(categoryResult.primary.map(\.ref.id.rawValue) == ["execution-pools"])
        #expect(categoryResult.advancedBuiltins.isEmpty)

        let searchResult = IntegrationsPresentation.filteredCapabilities(from: catalog, source: .all, category: nil, query: "execution")
        #expect(searchResult.primary.map(\.ref.id.rawValue) == ["execution-pools"])
        #expect(searchResult.advancedBuiltins.isEmpty)

        // Official / installed extensions retain their own name, origin badge, and extension owning page (credentials & uninstall).
        let extItem = try #require(catalog.items.first)
        #expect(IntegrationsPresentation.displayTitle(for: extItem) == "Example Notes")
        #expect(IntegrationsPresentation.originLabel(extItem.origin) != nil)
        #expect(IntegrationsPresentation.owningPage(for: extItem.ref, manager: nil) == .plugin("example-notes", manager: nil))

        // Unknown kind/origin/contribution points degrade cleanly with zero crashes.
        let unknownItem = CapabilityCatalogItem(
            ref: CapabilityRef(manager: CapabilityManagerID("assistant"), kind: .unknown("future_kind"), id: CapabilityResourceID("x-1")),
            name: "Future Thing",
            origin: .unknown("future_origin"),
            categories: [IntegrationCategoryID("custom-cat")],
            tier: .unknown("future_tier"),
            availability: CapabilityAvailability(state: .unknown("future_state")),
            contributions: [CapabilityContribution(point: CapabilityContributionPointID("future_point"), count: 1)]
        )
        #expect(IntegrationsPresentation.originLabel(unknownItem.origin) == nil)
        #expect(IntegrationsPresentation.symbol(for: unknownItem) == Theme.Icon.integrations)
        #expect(IntegrationsPresentation.contributionDisplay(for: CapabilityContributionPointID("future_point")).symbol == Theme.Icon.label)
        #expect(IntegrationsPresentation.contributionDisplay(for: CapabilityContributionPointID("future_point")).label == "Future point")

        // Contributions distinguish active vs inactive built-in state.
        let offItem = try #require(catalog.items.last)
        #expect(IntegrationsPresentation.areContributionsInactive(for: offItem) == true)
        #expect(IntegrationsPresentation.areContributionsInactive(for: extItem) == false)

        // All 22 built-in server modules have localized plain-language title and description.
        let all22 = [
            "briefing", "cache-monitor", "computer-use", "engines-extra", "execution-pools", "github",
            "health", "imessage", "knowledge-history", "lark", "mail", "office",
            "personal-todos", "phone-extra", "recording", "screen-share", "second-opinion",
            "task-workspace", "voice", "volc", "web-publishing", "weekly-review",
        ]
        for id in all22 {
            let copy = try #require(IntegrationsPresentation.builtinModuleCopy(for: id), "Missing copy for \(id)")
            #expect(!copy.title.isEmpty)
            #expect(!copy.description.isEmpty)
        }
    }

    @Test func needsSetupIsNeutralForAttentionAndStaysFoldedWhenAdvanced() {
        let manager = CapabilityManagerID("assistant")
        let optionalUnconfigured = CapabilityCatalogItem(
            ref: CapabilityRef(manager: manager, kind: .extension, id: CapabilityResourceID("optional-ext")),
            name: "Optional Extension",
            origin: .installedExtension,
            categories: [IntegrationCategoryID("tools")],
            tier: .featured,
            availability: CapabilityAvailability(state: .needsSetup)
        )
        let advancedNeedsSetup = CapabilityCatalogItem(
            ref: CapabilityRef(manager: manager, kind: .builtinModule, id: CapabilityResourceID("execution-pools")),
            name: "Execution Pools",
            origin: .builtinModule,
            categories: [IntegrationCategoryID("models_engines")],
            tier: .advanced,
            availability: CapabilityAvailability(state: .needsSetup)
        )
        let advancedDisabled = CapabilityCatalogItem(
            ref: CapabilityRef(manager: manager, kind: .builtinModule, id: CapabilityResourceID("cache-monitor")),
            name: "Cache Diagnostics",
            origin: .builtinModule,
            categories: [IntegrationCategoryID("diagnostics")],
            tier: .advanced,
            availability: CapabilityAvailability(state: .disabled)
        )
        let advancedNotCompiled = CapabilityCatalogItem(
            ref: CapabilityRef(manager: manager, kind: .builtinModule, id: CapabilityResourceID("engines-extra")),
            name: "Extra Terminal Engines",
            origin: .builtinModule,
            categories: [IntegrationCategoryID("models_engines")],
            tier: .advanced,
            availability: CapabilityAvailability(state: .moduleOff),
            moduleLifecycle: CapabilityModuleLifecycle(
                moduleId: CapabilityModuleID("engines-extra"),
                enabled: false,
                loaded: false,
                compiled: false,
                restartRequired: true,
                hotReload: false
            )
        )
        let pendingRestartAdvanced = CapabilityCatalogItem(
            ref: CapabilityRef(manager: manager, kind: .builtinModule, id: CapabilityResourceID("office")),
            name: "Office Documents",
            origin: .builtinModule,
            categories: [IntegrationCategoryID("data")],
            tier: .advanced,
            availability: CapabilityAvailability(state: .moduleOff),
            moduleLifecycle: CapabilityModuleLifecycle(
                moduleId: CapabilityModuleID("office"),
                enabled: true,
                loaded: false,
                compiled: true,
                restartRequired: true,
                hotReload: false
            )
        )
        let brokenRuntime = CapabilityCatalogItem(
            ref: CapabilityRef(manager: manager, kind: .connector, id: CapabilityResourceID("mail-broken")),
            name: "Broken Mail",
            origin: .standaloneConnector,
            categories: [IntegrationCategoryID("channels")],
            tier: .featured,
            availability: CapabilityAvailability(state: .unavailable, reason: .runtimeError)
        )
        let needsSetupWithConflict = CapabilityCatalogItem(
            ref: CapabilityRef(manager: manager, kind: .service, id: CapabilityResourceID("conflicted")),
            name: "Conflicted Service",
            origin: .builtinService,
            categories: [IntegrationCategoryID("channels")],
            tier: .advanced,
            availability: CapabilityAvailability(state: .needsSetup),
            relationshipIssue: .ownerConflict
        )

        #expect(IntegrationsPresentation.alertTone(for: optionalUnconfigured) == nil)
        #expect(IntegrationsPresentation.alertTone(for: advancedNeedsSetup) == nil)
        #expect(IntegrationsPresentation.alertTone(for: advancedDisabled) == nil)
        #expect(IntegrationsPresentation.alertTone(for: advancedNotCompiled) == nil)
        #expect(IntegrationsPresentation.alertTone(for: pendingRestartAdvanced) == .caution)
        #expect(IntegrationsPresentation.alertTone(for: brokenRuntime) == .danger)
        #expect(IntegrationsPresentation.alertTone(for: needsSetupWithConflict) == .caution)

        let neutralCatalog = CapabilityCatalog(
            categories: [],
            items: [optionalUnconfigured, advancedNeedsSetup, advancedDisabled, advancedNotCompiled],
            total: 4
        )
        let neutralCounts = IntegrationsPresentation.capabilitySourceCounts(in: neutralCatalog.items)
        #expect(neutralCounts.attention == 0)
        #expect(neutralCounts.hasDangerAttention == false)

        let neutralAttention = IntegrationsPresentation.filteredCapabilities(
            from: neutralCatalog, source: .attention, category: nil, query: ""
        )
        #expect(neutralAttention.primary.isEmpty)
        #expect(neutralAttention.advancedBuiltins.isEmpty)

        let defaultAll = IntegrationsPresentation.filteredCapabilities(
            from: neutralCatalog, source: .all, category: nil, query: ""
        )
        #expect(defaultAll.primary.map(\.ref.id.rawValue) == ["optional-ext"])
        #expect(defaultAll.advancedBuiltins.map(\.ref.id.rawValue) == ["execution-pools", "cache-monitor", "engines-extra"])

        let mixedCatalog = CapabilityCatalog(
            categories: [],
            items: [optionalUnconfigured, advancedNeedsSetup, pendingRestartAdvanced, brokenRuntime, needsSetupWithConflict],
            total: 5
        )
        let mixedCounts = IntegrationsPresentation.capabilitySourceCounts(in: mixedCatalog.items)
        #expect(mixedCounts.attention == 3)
        #expect(mixedCounts.hasDangerAttention == true)

        let mixedDefaultAll = IntegrationsPresentation.filteredCapabilities(
            from: mixedCatalog, source: .all, category: nil, query: ""
        )
        #expect(mixedDefaultAll.primary.map(\.ref.id.rawValue) == ["optional-ext", "office", "mail-broken", "conflicted"])
        #expect(mixedDefaultAll.advancedBuiltins.map(\.ref.id.rawValue) == ["execution-pools"])
    }

    @Test func hostNegotiatesCapabilitiesWithLangAndIsolatesOlderManagerFallback() async throws {
        actor NegotiatingHub {
            var requests: [(method: String, path: String, lang: String?, manager: String?)] = []

            func respond(to req: LocalRequest) throws -> Data {
                requests.append((req.method, req.path, req.query["lang"], req.headers[APIClient.managerHeader]))
                switch (req.method, req.path) {
                case ("GET", "/persona/api/v1/managers"):
                    return Data(#"""
                    {"default":"assistant","managers":[
                        {"id":"assistant","name":"Personal","online":true,"capabilities_catalog_v1":true,"integrations_projection_v1":true},
                        {"id":"m-older","name":"Older","online":true,"integrations_projection_v1":true}
                    ]}
                    """#.utf8)
                case ("GET", "/persona/api/v1/assistant/capabilities"):
                    guard req.headers[APIClient.managerHeader] == "assistant" else {
                        throw APIError(status: 403, message: "Wrong manager")
                    }
                    return Data(#"{"categories":[],"items":[],"total":0}"#.utf8)
                case ("GET", "/persona/api/v1/assistant/integrations"):
                    guard req.headers[APIClient.managerHeader] == "m-older" else {
                        throw APIError(status: 403, message: "Wrong manager")
                    }
                    return Data(#"{"items":[],"counts":{"all":0,"channels":0,"data":0,"tools":0},"availability":[]}"#.utf8)
                default:
                    throw APIError(status: 404, message: "Not found")
                }
            }
        }

        let scope = IntegrationsHubScope(
            group: "",
            config: ServerConfig(url: Self.hubURL, token: "token-live"),
            routedBaseURL: Self.hubURL,
            usesExtensionRoutes: true,
            isDemo: false
        )
        let hub = NegotiatingHub()
        let host = IntegrationsHost()
        let store = try #require(await host.sync(
            scope: scope,
            manager: IntegrationManagerID("assistant"),
            localTransport: { try await hub.respond(to: $0) }
        ))

        guard case .loaded(.capabilities) = store.viewState.catalog else {
            Issue.record("Expected capabilities catalog on modern manager")
            return
        }

        // Switching to an older manager reuses the Store and falls back cleanly to /api/v1/assistant/integrations.
        _ = await host.sync(scope: scope, manager: IntegrationManagerID("m-older"), localTransport: { try await hub.respond(to: $0) })
        guard case .loaded(.projection) = store.viewState.catalog else {
            Issue.record("Expected legacy projection fallback on older manager")
            return
        }

        let recorded = await hub.requests
        let capReq = try #require(recorded.first(where: { $0.path == "/persona/api/v1/assistant/capabilities" }))
        #expect(capReq.manager == "assistant")
        #expect(capReq.lang?.isEmpty == false)
        let projReq = try #require(recorded.first(where: { $0.path == "/persona/api/v1/assistant/integrations" }))
        #expect(projReq.manager == "m-older")
    }

    @Test func channelSettingsSnapshotSupportsPerChatAndTopicAndOmittedZeroIdleHours() {
        let ref = IntegrationRef(manager: IntegrationManagerID("assistant"), kind: .channel, id: IntegrationResourceID("wechat"))

        // Server advertises `per_chat_and_topic` and omits zero (default 30-day) `thread_idle_hours`.
        let perChatSettings = IntegrationSettings(
            ref: ref,
            revision: "rev-1",
            readOnly: false,
            fields: [
                "id": .string("wechat"),
                "name": .string("WeChat"),
                "enabled": .bool(true),
                "thread_mode": .string("per_chat_and_topic"),
                "target": .object(["kind": .string("main")]),
                "target_override": .object(["mode": .string("chats_and_topics")]),
            ]
        )
        let perChat = ChannelSettingsSnapshot(settings: perChatSettings)
        #expect(perChat.supportsThreadMode == true)
        #expect(perChat.threadMode == .perChatAndTopic)
        #expect(perChat.supportsThreadIdleHours == true)
        #expect(perChat.threadIdleHours == 0)
        #expect(perChat.showsThreadIdleHours(for: .perChatAndTopic) == true)
        #expect(!ChannelSettingsSnapshot.threadModeTitle(.perChatAndTopic).isEmpty)
        #expect(ChannelSettingsSnapshot.threadModeTitle(.perChatAndTopic) != ChannelSettingsSnapshot.threadModeTitle(.perGroupAndTopic))
        #expect(!ChannelSettingsSnapshot.threadModeDescription(.perChatAndTopic).isEmpty)
        #expect(ChannelSettingsSnapshot.targetOverrideDescription("chats_and_topics")
            != ChannelSettingsSnapshot.targetOverrideDescription("unknown_override"))

        // `channel_default` with omitted zero idle timeout still supports idle timeout once a routed mode is selected.
        let defaultSettings = IntegrationSettings(
            ref: ref,
            revision: "rev-2",
            readOnly: false,
            fields: [
                "id": .string("wechat"),
                "name": .string("WeChat"),
                "enabled": .bool(true),
                "thread_mode": .string("channel_default"),
            ]
        )
        let defaultSnapshot = ChannelSettingsSnapshot(settings: defaultSettings)
        #expect(defaultSnapshot.supportsThreadMode == true)
        #expect(defaultSnapshot.threadMode == .channelDefault)
        #expect(defaultSnapshot.supportsThreadIdleHours == true)
        #expect(defaultSnapshot.threadIdleHours == 0)
        #expect(defaultSnapshot.showsThreadIdleHours(for: .channelDefault) == false)
        #expect(defaultSnapshot.showsThreadIdleHours(for: .perGroupAndTopic) == true)
        #expect(defaultSnapshot.showsThreadIdleHours(for: .perTopic) == true)
        #expect(defaultSnapshot.showsThreadIdleHours(for: .perChatAndTopic) == true)

        // Older hubs omitting both `thread_mode` and `thread_idle_hours` do not advertise thread routing.
        let legacySettings = IntegrationSettings(
            ref: ref,
            revision: nil,
            readOnly: false,
            fields: [
                "id": .string("wechat"),
                "name": .string("WeChat"),
                "enabled": .bool(true),
            ]
        )
        let legacySnapshot = ChannelSettingsSnapshot(settings: legacySettings)
        #expect(legacySnapshot.supportsThreadMode == false)
        #expect(legacySnapshot.threadMode == nil)
        #expect(legacySnapshot.supportsThreadIdleHours == false)
        #expect(legacySnapshot.threadIdleHours == nil)
        #expect(legacySnapshot.showsThreadIdleHours(for: .perChatAndTopic) == false)

        // Unknown future modes from newer hubs stay preserved as `.unknown` rather than silently reverting to default.
        let futureSettings = IntegrationSettings(
            ref: ref,
            revision: "rev-3",
            readOnly: false,
            fields: [
                "id": .string("wechat"),
                "name": .string("WeChat"),
                "thread_mode": .string("future_v5"),
            ]
        )
        let futureSnapshot = ChannelSettingsSnapshot(settings: futureSettings)
        #expect(futureSnapshot.supportsThreadMode == true)
        #expect(futureSnapshot.threadMode == .unknown("future_v5"))
        #expect(futureSnapshot.supportsThreadIdleHours == true)
        #expect(futureSnapshot.threadIdleHours == 0)
        #expect(futureSnapshot.showsThreadIdleHours(for: .unknown("future_v5")) == true)

        // Merging a local draft onto a latest snapshot with omitted zero idle timeout deduplicates 0 cleanly.
        let merged = ChannelSettingsSnapshot.mergeDraft(
            ChannelRoutingEdit(threadMode: .perChatAndTopic, threadIdleHours: 0),
            onto: defaultSettings
        )
        #expect(merged.threadMode == .perChatAndTopic)
        #expect(merged.threadIdleHours == nil)
    }
}
