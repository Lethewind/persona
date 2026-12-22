import Foundation
import PersonaWire
import PersonalTodos
import TasksKernel
import Testing
@testable import Persona

/// Unit tests for the iOS TasksKernel & Personal To-dos GA integration layer (#23382, #31885):
/// thin `TaskTransport` adapter, capability negotiation & upgrade/unknown guards, store lifecycle (scope switch + teardown),
/// Core write commands (with strict blind-write prevention), and Personal To-dos CRUD/calendar/delegation.
@MainActor
struct TasksKernelSessionTests {
    private actor MockHTTP {
        struct Captured: Sendable {
            let method: String
            let url: URL
            let managerHeader: String?
            let opID: String?
            let ifNoneMatch: String?
            let body: Data?
        }

        private(set) var requests: [Captured] = []
        private var handlers: [String: @Sendable (URLRequest) throws -> (Int, [String: String], Data)] = [:]

        func on(_ method: String, _ path: String, status: Int = 200, headers: [String: String] = [:], json: String) {
            let key = "\(method) \(path)"
            let data = Data(json.utf8)
            handlers[key] = { _ in (status, headers, data) }
        }

        func on(_ method: String, _ path: String, handler: @escaping @Sendable (URLRequest) throws -> (Int, [String: String], Data)) {
            handlers["\(method) \(path)"] = handler
        }

        func handle(_ request: URLRequest) throws -> (Data, HTTPURLResponse) {
            let method = request.httpMethod ?? "GET"
            let url = request.url ?? URL(string: "https://hub.example")!
            requests.append(Captured(
                method: method,
                url: url,
                managerHeader: request.value(forHTTPHeaderField: "X-Persona-Manager"),
                opID: request.value(forHTTPHeaderField: "X-Persona-Op-Id"),
                ifNoneMatch: request.value(forHTTPHeaderField: "If-None-Match"),
                body: request.httpBody
            ))
            let key = "\(method) \(url.path)"
            guard let handler = handlers[key] else {
                let response = HTTPURLResponse(url: url, statusCode: 404, httpVersion: nil, headerFields: nil)!
                return (Data(#"{"code":"not_found","error":"unhandled route"}"#.utf8), response)
            }
            let (status, headers, data) = try handler(request)
            let response = HTTPURLResponse(url: url, statusCode: status, httpVersion: nil, headerFields: headers)!
            return (data, response)
        }

        nonisolated func makeTransport() -> TaskTransport {
            TaskTransport(baseURL: URL(string: "https://hub.example")!) { request in
                try await self.handle(request)
            }
        }
    }

    private static let fullRosterJSON = #"""
    {
      "default": "assistant",
      "managers": [
        {
          "id": "assistant",
          "online": true,
          "tasks_contracts_v1": true,
          "tasks_write_routes_v1": true,
          "module_features": ["modules", "module.personal-todos"]
        },
        {
          "id": "work",
          "online": true,
          "tasks_contracts_v1": true,
          "tasks_write_routes_v1": true,
          "module_features": ["modules", "module.personal-todos"]
        }
      ]
    }
    """#

    private static let legacyRosterJSON = #"""
    {
      "default": "assistant",
      "managers": [
        {
          "id": "assistant",
          "online": true
        }
      ]
    }
    """#

    private static let coreListJSON = #"""
    {
      "tasks": [
        {
          "id": "task_1",
          "manager": "assistant",
          "title": "Review release checklist",
          "phase": "needs_you",
          "updated_at": "2026-12-05T10:00:00Z"
        }
      ],
      "counts": { "open": 1, "closed": 0, "needs_you": 1 }
    }
    """#

    private static let coreDetailJSON = #"""
    {
      "task": {
        "id": "task_1",
        "manager": "assistant",
        "title": "Review release checklist",
        "phase": "needs_you",
        "updated_at": "2026-12-05T10:00:00Z",
        "notes": "Check dark mode",
        "created_at": "2026-12-05T09:00:00Z",
        "quiet": false,
        "agents": []
      },
      "criteria": [],
      "rounds": [],
      "decisions": []
    }
    """#

    private static let personalListJSON = #"""
    {
      "items": [
        {
          "id": "pt_1",
          "title": "Buy coffee beans",
          "created_at": "2026-12-05T08:00:00Z",
          "updated_at": "2026-12-05T08:30:00Z",
          "due_date": "2026-12-06",
          "priority": "high"
        }
      ]
    }
    """#

    @Test func transportAdapterPreservesManagerHeaderAndAuthorizesRequests() async throws {
        let baseConfig = ServerConfig(url: URL(string: "https://hub.example/sub")!, token: "secret-token")
        let tunnelConfig = ServerConfig(url: URL(string: "https://tunnel.example/base")!, token: "routed-token")
        var api = APIClient(config: baseConfig)
        api.requestRoute = { tunnelConfig }

        actor Box {
            var seen: [URLRequest] = []
            func append(_ req: URLRequest) { seen.append(req) }
        }
        let box = Box()

        let transport = TasksKernelTransportAdapter.make(api: api) { req in
            await box.append(req)
            let response = HTTPURLResponse(
                url: req.url!,
                statusCode: 200,
                httpVersion: nil,
                headerFields: ["X-Persona-Tasks-Revision": "rev-1"]
            )!
            return (Data(#"{"revision":"rev-1"}"#.utf8), response)
        }

        let client = CoreTasksClient(transport: transport)
        // Fleet read omits X-Persona-Manager.
        _ = try await client.revision(scope: .all)
        // Manager-scoped read preserves X-Persona-Manager.
        _ = try await client.revision(scope: .manager(TaskManagerID("work")))

        let captured = await box.seen
        #expect(captured.count == 2)
        #expect(captured[0].url?.absoluteString == "https://tunnel.example/base/api/v1/tasks/revision")
        #expect(captured[0].value(forHTTPHeaderField: "Authorization") == "Bearer routed-token")
        #expect(captured[0].value(forHTTPHeaderField: "X-Persona-Manager") == nil)
        #expect(captured[1].value(forHTTPHeaderField: "X-Persona-Manager") == "work")
    }

    @Test func discoveryActivatesIsolatedStoresAndShowsUpgradeGuidanceOnLegacyHub() async {
        let mock = MockHTTP()
        await mock.on("GET", "/api/v1/managers", json: Self.fullRosterJSON)
        await mock.on("GET", "/api/v1/tasks", headers: ["X-Persona-Tasks-Revision": "rev-a"], json: Self.coreListJSON)
        await mock.on("GET", "/api/v1/modules/personal-todos/items", json: Self.personalListJSON)

        let session = TasksKernelSession()
        session.configure(.init(makeTransport: { _ in TaskTransport(baseURL: URL(string: "https://hub.example")!) { req in
            try await mock.handle(req)
        }}, toast: { _ in }))

        let scopeA = TasksKernelScopeKey(
            group: "",
            hubURL: "https://hub.example",
            tokenFingerprint: "tok-a",
            scope: .manager(TaskManagerID("assistant"))
        )
        await session.activate(
            scopeKey: scopeA,
            helloFeatures: ["tasks_contracts_v1", "tasks_write_routes_v1", "modules", "module.personal-todos"]
        )

        #expect(session.discoveryLoaded)
        #expect(session.state == .active)
        #expect(session.coreAccess == .readWrite)
        #expect(session.canWriteCore)
        #expect(session.personalAccess == .available)
        #expect(session.coreStore?.list.value?.rows.map(\.id) == [TaskID("task_1")])
        #expect(session.personalStore?.list.value?.map(\.id) == [PersonalTodoID("pt_1")])

        // Scope switch resets old stores and shows read-only upgrade guidance on an older Hub without tasks_contracts_v1.
        let legacyMock = MockHTTP()
        await legacyMock.on("GET", "/api/v1/managers", json: Self.legacyRosterJSON)
        session.configure(.init(makeTransport: { _ in TaskTransport(baseURL: URL(string: "https://old.example")!) { req in
            try await legacyMock.handle(req)
        }}, toast: { _ in }))

        let legacyScope = TasksKernelScopeKey(
            group: "old",
            hubURL: "https://old.example",
            tokenFingerprint: "tok-old",
            scope: .manager(TaskManagerID("assistant"))
        )
        await session.activate(scopeKey: legacyScope, helloFeatures: [])

        #expect(session.discoveryLoaded)
        #expect(session.state == .upgradeRequired)
        #expect(!session.canWriteCore)
        #expect(session.coreStore == nil)
        #expect(session.personalStore == nil)
    }

    @Test func coreWritesAndPersonalDelegationTargetExplicitManagerAddress() async throws {
        let mock = MockHTTP()
        await mock.on("GET", "/api/v1/managers", json: Self.fullRosterJSON)
        await mock.on("GET", "/api/v1/tasks", headers: ["X-Persona-Tasks-Revision": "rev-1"], json: Self.coreListJSON)
        await mock.on("GET", "/api/v1/tasks/revision", headers: ["X-Persona-Tasks-Revision": "rev-1"], json: #"{"revision":"rev-1"}"#)
        await mock.on("GET", "/api/v1/tasks/task_1", json: Self.coreDetailJSON)
        await mock.on("POST", "/api/v1/tasks", json: #"""
        {"task":{"id":"task_2","manager":"assistant","title":"Ship PR 2","notes":"","quiet":false,"created_at":"2026-12-05T10:00:00Z","updated_at":"2026-12-05T10:00:00Z"}}
        """#)
        await mock.on("PUT", "/api/v1/tasks/task_1/seen", json: #"""
        {"task":{"id":"task_1","manager":"assistant","title":"Review release checklist","notes":"Check dark mode","quiet":false,"created_at":"2026-12-05T09:00:00Z","updated_at":"2026-12-05T10:05:00Z","seen_at":"2026-12-05T10:05:00Z"}}
        """#)
        await mock.on("PUT", "/api/v1/tasks/task_1/quiet", json: #"""
        {"task":{"id":"task_1","manager":"assistant","title":"Review release checklist","notes":"Check dark mode","quiet":true,"created_at":"2026-12-05T09:00:00Z","updated_at":"2026-12-05T10:06:00Z"}}
        """#)
        await mock.on("GET", "/api/v1/modules/personal-todos/items", json: Self.personalListJSON)
        await mock.on("POST", "/api/v1/modules/personal-todos/items/pt_1/delegate", json: #"{"task_id":"task_delegated"}"#)
        await mock.on("GET", "/api/v1/modules/personal-todos/calendar", json: #"""
        {"time_zone":"Asia/Shanghai","entries":[{"id":"pt_1","title":"Buy coffee beans","day":"2026-12-06","all_day":true,"done":false,"reminding":false}]}
        """#)

        let session = TasksKernelSession()
        session.configure(.init(makeTransport: { _ in TaskTransport(baseURL: URL(string: "https://hub.example")!) { req in
            try await mock.handle(req)
        }}, toast: { _ in }))

        let scopeKey = TasksKernelScopeKey(
            group: "",
            hubURL: "https://hub.example",
            tokenFingerprint: "tok-1",
            scope: .manager(TaskManagerID("assistant"))
        )
        await session.activate(scopeKey: scopeKey, helloFeatures: ["tasks_contracts_v1", "tasks_write_routes_v1", "modules", "module.personal-todos"])

        // Create Core Task with idempotent operationID.
        let created = try await session.createCoreTask(title: "Ship PR 2", notes: nil, operationID: "op-123")
        #expect(created.id == TaskID("task_2"))
        let postReq = await mock.requests.first { $0.method == "POST" && $0.url.path == "/api/v1/tasks" }
        #expect(postReq?.opID == "op-123")
        #expect(postReq?.managerHeader == "assistant")

        // Seen & Quiet writes.
        let address = TaskAddress(manager: TaskManagerID("assistant"), id: TaskID("task_1"))
        _ = try await session.markCoreTaskSeen(true, at: address)
        _ = try await session.setCoreTaskQuiet(true, at: address)

        // Personal Calendar load.
        await session.loadPersonalCalendar(from: "2026-12-05", to: "2026-12-12", showDone: false)
        #expect(session.personalCalendar.value?.entries.count == 1)

        // Personal To-do delegation returns explicit Core TaskAddress in same manager.
        let delegatedAddress = try await session.delegatePersonalTodo(PersonalTodoID("pt_1"))
        #expect(delegatedAddress == TaskAddress(manager: TaskManagerID("assistant"), id: TaskID("task_delegated")))

        // Teardown releases retained stores and resets discovery.
        await session.teardown()
        #expect(session.coreStore == nil)
        #expect(session.personalStore == nil)
        #expect(!session.discoveryLoaded)
    }

    /// Blockers (#26743): adding one posts its kind and target to the task's gates on its own manager, marking one done
    /// and removing one go to that gate, each reads the task again; Add Blocker's picker reads the open tasks, and asks
    /// the hub to search only where the manager searches.
    @Test func blockerWritesAndPickerReadsTargetTheTasksManager() async throws {
        let mock = MockHTTP()
        let searching = Self.fullRosterJSON.replacingOccurrences(of: #""id": "assistant","#, with: #""id": "assistant", "tasks_search_v1": true,"#)
        await mock.on("GET", "/api/v1/managers", json: searching)
        await mock.on("GET", "/api/v1/tasks", headers: ["X-Persona-Tasks-Revision": "rev-1"], json: Self.coreListJSON)
        await mock.on("GET", "/api/v1/tasks/task_1", json: Self.coreDetailJSON)
        await mock.on("GET", "/api/v1/modules/personal-todos/items", json: Self.personalListJSON)
        await mock.on("POST", "/api/v1/tasks/task_1/gates", json: #"""
        {"gate":{"id":"blk_1","kind":"todo_done","target":"task_0","state":"active","edge_epoch":1,
                 "created_at":"2026-12-05T10:00:00Z","updated_at":"2026-12-05T10:00:00Z","target_title":"Organize the test data","target_status":"open"}}
        """#)
        await mock.on("POST", "/api/v1/tasks/task_1/gates/blk_2/satisfy", json: #"{"ok":true}"#)
        await mock.on("DELETE", "/api/v1/tasks/task_1/gates/blk_1", json: #"{"ok":true}"#)

        let session = TasksKernelSession()
        session.configure(.init(makeTransport: { _ in TaskTransport(baseURL: URL(string: "https://hub.example")!) { req in
            try await mock.handle(req)
        }}, toast: { _ in }))
        let manager = TaskManagerID("assistant")
        await session.activate(scopeKey: TasksKernelScopeKey(group: "", hubURL: "https://hub.example", tokenFingerprint: "tok-1",
                                                             scope: .manager(manager)),
                               helloFeatures: ["tasks_contracts_v1", "tasks_write_routes_v1", "modules", "module.personal-todos"])
        let address = TaskAddress(manager: manager, id: TaskID("task_1"))

        try await session.addCoreTaskBlocker(.task(TaskID("task_0")), to: address)
        try await session.finishCoreTaskBlocker("blk_2", done: true, at: address)
        try await session.finishCoreTaskBlocker("blk_1", done: false, at: address)
        let requests = await mock.requests
        let add = try #require(requests.first { $0.method == "POST" && $0.url.path == "/api/v1/tasks/task_1/gates" })
        #expect(add.managerHeader == "assistant")
        let body = try JSONSerialization.jsonObject(with: try #require(add.body)) as? [String: String]
        #expect(body == ["kind": "todo_done", "target": "task_0"])
        #expect(requests.contains { $0.method == "POST" && $0.url.path == "/api/v1/tasks/task_1/gates/blk_2/satisfy" && $0.managerHeader == "assistant" })
        #expect(requests.contains { $0.method == "DELETE" && $0.url.path == "/api/v1/tasks/task_1/gates/blk_1" && $0.managerHeader == "assistant" })
        // each write reads the task's page again
        #expect(requests.filter { $0.method == "GET" && $0.url.path == "/api/v1/tasks/task_1" }.count == 3)
        #expect(CoreTaskGateInput.pullRequest(" https://example.com/o/r/pull/7 ") == .pullRequest("https://example.com/o/r/pull/7"))

        let picked = try #require(try await session.blockerCandidates(on: manager))
        #expect(picked.tasks.map(\.id) == [TaskID("task_1")])
        let found = try await session.blockerCandidates(on: manager, search: "release")
        #expect(found != nil)
        let reads = await mock.requests.filter { $0.method == "GET" && $0.url.path == "/api/v1/tasks" }.suffix(2)
        let queries = reads.map { URLComponents(url: $0.url, resolvingAgainstBaseURL: false)?.queryItems ?? [] }
        #expect(queries.first?.contains(URLQueryItem(name: "filter", value: "active")) == true)
        #expect(queries.first?.contains(URLQueryItem(name: "limit", value: "200")) == true)
        #expect(queries.last?.contains(URLQueryItem(name: "q", value: "release")) == true)
        await session.teardown()
    }

    /// Unknown capabilities (failed roster or missing target manager) and read-only managers strictly forbid blind writes (#31885).
    @Test func unknownCapabilitiesAndReadOnlyManagersForbidBlindWrites() async {
        // 1. Roster fails -> capabilityUnknown, zero stores, zero write requests sent.
        let failingMock = MockHTTP()
        await failingMock.on("GET", "/api/v1/managers", status: 503, json: #"{"code":"offline","error":"roster unavailable"}"#)
        let session = TasksKernelSession()
        session.configure(.init(makeTransport: { _ in failingMock.makeTransport() }, toast: { _ in }))
        let unknownScope = TasksKernelScopeKey(
            group: "",
            hubURL: "https://hub.example",
            tokenFingerprint: "tok-u",
            scope: .manager(TaskManagerID("assistant"))
        )
        await session.activate(scopeKey: unknownScope, helloFeatures: ["tasks_contracts_v1", "tasks_write_routes_v1"])

        let address = TaskAddress(manager: TaskManagerID("assistant"), id: TaskID("task_1"))
        #expect(session.discoveryLoaded)
        #expect(session.state == .capabilityUnknown)
        #expect(!session.canWriteCore)
        #expect(!session.canWriteCoreTask(at: address))
        #expect(session.coreStore == nil)
        #expect(session.personalStore == nil)

        await #expect(throws: TaskRequestError.self) {
            _ = try await session.createCoreTask(title: "Blind write", notes: nil, operationID: "op-blind")
        }
        await #expect(throws: TaskRequestError.self) {
            _ = try await session.markCoreTaskSeen(true, at: address)
        }
        let blindWrites = await failingMock.requests.filter { $0.method != "GET" }
        #expect(blindWrites.isEmpty)

        // 2. Target manager missing from roster -> capabilityUnknown, zero writes.
        let missingMock = MockHTTP()
        await missingMock.on("GET", "/api/v1/managers", json: Self.fullRosterJSON)
        session.configure(.init(makeTransport: { _ in missingMock.makeTransport() }, toast: { _ in }))
        let missingScope = TasksKernelScopeKey(
            group: "",
            hubURL: "https://hub.example",
            tokenFingerprint: "tok-m",
            scope: .manager(TaskManagerID("missing"))
        )
        await session.activate(scopeKey: missingScope, helloFeatures: ["tasks_contracts_v1", "tasks_write_routes_v1"])
        #expect(session.state == .capabilityUnknown)
        #expect(!session.canWriteCore)
        #expect(session.coreStore == nil)

        // 3. Read-only manager (tasks_contracts_v1 without tasks_write_routes_v1) reads cleanly and forbids writes.
        let readOnlyRoster = #"""
        {
          "default": "assistant",
          "managers": [
            {
              "id": "assistant",
              "online": true,
              "tasks_contracts_v1": true,
              "module_features": ["modules"]
            }
          ]
        }
        """#
        let readOnlyMock = MockHTTP()
        await readOnlyMock.on("GET", "/api/v1/managers", json: readOnlyRoster)
        await readOnlyMock.on("GET", "/api/v1/tasks", headers: ["X-Persona-Tasks-Revision": "rev-ro"], json: Self.coreListJSON)
        session.configure(.init(makeTransport: { _ in readOnlyMock.makeTransport() }, toast: { _ in }))
        let readOnlyScope = TasksKernelScopeKey(
            group: "",
            hubURL: "https://hub.example",
            tokenFingerprint: "tok-ro",
            scope: .manager(TaskManagerID("assistant"))
        )
        await session.activate(scopeKey: readOnlyScope, helloFeatures: ["tasks_contracts_v1", "modules"])
        #expect(session.state == .active)
        #expect(session.coreAccess == .readOnly)
        #expect(session.personalAccess == .unavailable)
        #expect(!session.canWriteCore)
        #expect(!session.canWriteCoreTask(at: address))
        #expect(session.coreStore?.list.value?.rows.map(\.id) == [TaskID("task_1")])
        #expect(session.personalStore == nil)
        await #expect(throws: TaskRequestError.self) {
            _ = try await session.createCoreTask(title: "Read-only write", notes: nil, operationID: "op-ro")
        }
        await #expect(throws: TaskRequestError.self) {
            _ = try await session.setCoreTaskQuiet(true, at: address)
        }
        let readOnlyWrites = await readOnlyMock.requests.filter { $0.method != "GET" }
        #expect(readOnlyWrites.isEmpty)
    }

    @Test func personalDetailWaitsForPersonalStoreWhileCoreIsMounted() {
        let request = TodosSurfaceRequest()
        request.surface = .personal
        request.detail = "item-1"
        func route(hasPersonalStore: Bool) -> TasksKernelRouting.DetailRoute? {
            TasksKernelRouting.detailRoute(for: request, manager: TaskManagerID("work"),
                                          hasCoreStore: true, hasPersonalStore: hasPersonalStore)
        }

        #expect(route(hasPersonalStore: false) == nil)
        #expect(request.detail == "item-1")
        #expect(route(hasPersonalStore: true) == .personal(PersonalTodoDetailRoute(itemID: PersonalTodoID(rawValue: "item-1"))))
    }

    @Test func coreDetailWaitsForCoreStoreAndManagerWhilePersonalIsMounted() {
        let request = TodosSurfaceRequest()
        request.surface = .core
        request.detail = "item-1"
        let manager = TaskManagerID("work")
        func route(hasCoreStore: Bool, manager: TaskManagerID?) -> TasksKernelRouting.DetailRoute? {
            TasksKernelRouting.detailRoute(for: request, manager: manager,
                                          hasCoreStore: hasCoreStore, hasPersonalStore: true)
        }

        #expect(route(hasCoreStore: false, manager: manager) == nil)
        #expect(route(hasCoreStore: true, manager: nil) == nil)
        #expect(request.detail == "item-1")
        let address = TaskAddress(manager: manager, id: TaskID("item-1"))
        #expect(route(hasCoreStore: true, manager: manager) == .core(CoreTaskDetailRoute(address: address)))
    }

    @Test func routingAndFormattingHelpersStayDeterministic() {
        #expect(TasksKernelRouting.resolveState(hasTransport: false, core: .readWrite, personal: .available) == .upgradeRequired)
        #expect(TasksKernelRouting.resolveState(hasTransport: true, core: .readWrite, personal: .unavailable) == .active)
        #expect(TasksKernelRouting.resolveState(hasTransport: true, core: .readOnly, personal: .unavailable) == .active)
        #expect(TasksKernelRouting.resolveState(hasTransport: true, core: .offline, personal: .unavailable) == .assistantOffline)
        #expect(TasksKernelRouting.resolveState(hasTransport: true, core: .unavailable, personal: .unavailable) == .upgradeRequired)
        #expect(TasksKernelRouting.resolveState(hasTransport: true, core: .unannounced, personal: .unavailable) == .capabilityUnknown)
        #expect(TasksKernelRouting.resolveState(hasTransport: true, core: .unavailable, personal: .available) == .active)

        #expect(TasksKernelRouting.resolveSurface(requested: .personal, allowsPersonalSetup: false, coreAccess: .readWrite, hasPersonalStore: true) == .personal)
        #expect(TasksKernelRouting.resolveSurface(requested: .personal, allowsPersonalSetup: false, coreAccess: .readWrite, hasPersonalStore: false) == .core)
        #expect(TasksKernelRouting.resolveSurface(requested: .personal, allowsPersonalSetup: true, coreAccess: .readWrite, hasPersonalStore: false) == .personal)
        #expect(TasksKernelRouting.resolveSurface(requested: .core, allowsPersonalSetup: false, coreAccess: .readOnly, hasPersonalStore: false) == .core)

        let calendar = Calendar(identifier: .gregorian)
        let date = TasksKernelFormat.parseCivilDate("2026-12-05", calendar: calendar)!
        #expect(TasksKernelFormat.civilDateString(from: date, calendar: calendar) == "2026-12-05")
    }

    /// An idle task's chip says why it is idle when the hub says (#24266); a task nobody has started, an older hub and a
    /// reason this build does not know keep the phase's word, and another phase never reads the reason.
    @Test func idleTaskStatusSaysWhy() {
        func title(_ phase: CoreTaskPhase, _ reason: CoreTaskIdleReason?) -> String {
            TasksKernelFormat.statusTitle(TaskSummary(phase: phase, idle: reason.map { CoreTaskIdle(reason: $0) }))
        }
        let idle = TasksKernelFormat.phaseTitle(.idle)
        #expect(title(.idle, .stopped) == String(localized: "Nobody is working on this"))
        #expect(title(.idle, .startFailed) == String(localized: "Didn't Start"))
        #expect(title(.idle, .queued) == String(localized: "Queued [Tasks Kernel]"))
        #expect(title(.idle, .finished) == StateName.followUp.text)
        #expect(title(.idle, .computerOffline) == String(localized: "Computer Offline [Tasks Kernel]"))
        #expect(title(.idle, .notStarted) == idle)
        #expect(title(.idle, nil) == idle)
        #expect(title(.idle, .unknown("later_reason")) == idle)
        #expect(title(.working, .stopped) == TasksKernelFormat.phaseTitle(.working))
        #expect(title(.idle, .stopped) != idle)
    }

    /// 「交给 Agent」 on the task page (#24893): an open task with no Agent working on it, the web's and the to-dos page's rule.
    @Test func taskPageOffersHandOffOnlyOnAnOpenTaskWithNoAgentAtWork() {
        let offers = CoreTaskDetailView.offersHandOff
        #expect(offers(.idle, false, false))
        #expect(offers(.needsYou, false, false))
        #expect(!offers(.idle, false, true))
        #expect(!offers(.working, false, true))
        #expect(!offers(.done, false, false))
        #expect(!offers(.cancelled, false, false))
        #expect(!offers(.idle, true, false))
    }

    /// Personal To-dos' search (#24893), the web's rule: the title, notes, section or a step, case ignored; "" is all.
    @Test func personalSearchMatchesTitleNotesSectionAndSteps() throws {
        let decoder = JSONDecoder()
        decoder.dateDecodingStrategy = .iso8601
        let item = try decoder.decode(PersonalTodoItem.self, from: Data(#"""
        {"id":"todo_p1","title":"Renew the passport","notes":"Bring two photos","section":"Paperwork",
         "created_at":"2026-12-01T09:00:00Z","updated_at":"2026-12-01T09:00:00Z",
         "checklist":[{"id":"s1","title":"Book the appointment","done":false}]}
        """#.utf8))
        let matches = { (query: String) in TasksKernelFormat.personalItem(item, matches: TodoSearch.words(query)) }
        #expect(matches(""))
        #expect(matches("   "))
        #expect(matches("PASSPORT"))
        #expect(matches(" photos "))
        #expect(matches("paperwork"))
        #expect(matches("appointment"))
        #expect(!matches("groceries"))
    }

    /// Personal To-dos' due sections (#24893): the module's buckets joined to the rows shown, in its order, an unknown
    /// bucket, an item not shown and an empty bucket left out; the module's counts, or the rows shown under a search.
    @Test func personalDueSectionsFollowTheModulesBuckets() throws {
        let decoder = JSONDecoder()
        decoder.dateDecodingStrategy = .iso8601
        func item(_ id: String) throws -> PersonalTodoItem {
            try decoder.decode(PersonalTodoItem.self, from: Data(#"""
            {"id":"\#(id)","title":"\#(id)","created_at":"2026-12-01T09:00:00Z","updated_at":"2026-12-01T09:00:00Z"}
            """#.utf8))
        }
        let shown = try ["a", "b", "c", "d"].map(item)
        let due = try JSONDecoder().decode(TodoBoardDue.self, from: Data("""
        {"groups":[{"key":"overdue","total_count":2,"visible_count":2,"todo_ids":["b","gone"]},
                   {"key":"someday_new","total_count":1,"visible_count":1,"todo_ids":["a"]},
                   {"key":"due_today","total_count":0,"visible_count":0,"todo_ids":[]},
                   {"key":"later","total_count":3,"visible_count":3,"todo_ids":["d","a","b"]}]}
        """.utf8))
        let whole = TasksKernelFormat.personalDueSections(due, shown: shown, narrowed: false)
        #expect(whole.map(\.key) == [.overdue, .later])
        #expect(whole.map { $0.items.map(\.id.rawValue) } == [["b"], ["d", "a"]])
        #expect(whole.map(\.count) == [2, 3])
        let searched = TasksKernelFormat.personalDueSections(due, shown: [shown[1], shown[3]], narrowed: true)
        #expect(searched.map(\.count) == [1, 1])
    }

    /// An all-Someday Active list renders no due sections while items are snoozed, yet still forwards
    /// `due.next_boundary` so the boundary timer reloads the list when the next snoozed item wakes up.
    @Test func personalDueBoundaryForwardsWhenAllBucketsAreEmpty() throws {
        let wakeAt = "2026-12-08T15:00:00Z"
        let due = try JSONDecoder().decode(TodoBoardDue.self, from: Data("""
        {"groups":[{"key":"overdue","total_count":0,"visible_count":0,"todo_ids":[]},
                   {"key":"due_today","total_count":0,"visible_count":0,"todo_ids":[]},
                   {"key":"later","total_count":0,"visible_count":0,"todo_ids":[]}],
         "next_boundary":"\(wakeAt)","zone":"UTC"}
        """.utf8))
        #expect(TasksKernelFormat.personalDueSections(due, shown: [], narrowed: false).isEmpty)
        #expect(TasksKernelFormat.personalDueBoundary(due) == wakeAt)
        #expect(TasksKernelFormat.personalDueBoundary(nil) == nil)
    }

    /// The page reopens where this device left it (#24893): the calendar's day kept as a civil date, the Tasks filter
    /// read back, and what cannot be read falling back to the default.
    @Test func pagePositionsReadBackAndFallBack() {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = TimeZone(identifier: "America/New_York")!
        let march = calendar.date(from: DateComponents(year: 2027, month: 3, day: 14, hour: 23, minute: 30))!
        let kept = TasksKernelFormat.storedDay(march, calendar: calendar)
        #expect(kept == "2027-03-14")
        let back = TasksKernelFormat.storedDay(kept, calendar: calendar)
        #expect(back.map { calendar.dateComponents([.year, .month, .day], from: $0) } == DateComponents(year: 2027, month: 3, day: 14))
        #expect(TasksKernelFormat.storedDay("", calendar: calendar) == nil)
        #expect(TasksKernelFormat.storedDay("2027-02-30", calendar: calendar) == nil)
        #expect(TasksKernelFormat.storedDay("soon", calendar: calendar) == nil)

        let key = TasksKernelFormat.taskFilterKey
        let before = UserDefaults.standard.object(forKey: key)
        defer { UserDefaults.standard.set(before, forKey: key) }
        UserDefaults.standard.removeObject(forKey: key)
        #expect(TasksKernelFormat.rememberedTaskFilter == .active)
        TasksKernelFormat.rememberTaskFilter(.closed)
        #expect(TasksKernelFormat.rememberedTaskFilter == .closed)
        TasksKernelFormat.rememberTaskFilter(.all)
        #expect(TasksKernelFormat.rememberedTaskFilter == .all)
        UserDefaults.standard.set("later_choice", forKey: key)
        #expect(TasksKernelFormat.rememberedTaskFilter == .active)
    }
}
