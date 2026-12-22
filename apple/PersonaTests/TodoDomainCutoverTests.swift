import Foundation
import Network
import Testing
@testable import Persona
import PersonaWire

@MainActor
private final class DomainCallCounts {
    var reads = 0
    var revisions = 0
}

/// The strict Tasks/Personal split on Apple (#34278, #34745): an explicitly switched-off Personal To-dos module refuses
/// instead of falling back to legacy `/api/v1/todos`; reads combine Core `/api/v1/tasks` with the personal module and
/// keep the Core snapshot across a 304; and every write chooses its route by domain with the same op id.
@Suite(.serialized)
@MainActor
struct TodoDomainCutoverTests {
    private let coreRead = TaskRouteCapabilities.coreReadFeature
    private let writes = TaskRouteCapabilities.writeRoutesFeature
    private let personal = TaskRouteCapabilities.personalTodosFeature
    private let modules = TaskRouteCapabilities.modulesMarker

    private var allFeatures: Set<String> { [coreRead, writes, personal, modules] }

    private func expectModuleOff(_ label: String, _ body: () async throws -> Void) async {
        do {
            try await body()
            Issue.record("\(label): expected the personal-todos module-off refusal")
        } catch {
            #expect(TaskRouteFallback.isPersonalTodosModuleOff(error), "\(label): \(error)")
        }
    }

    private func expectIdentityMismatch(_ label: String, _ body: () async throws -> Void) async {
        do {
            try await body()
            Issue.record("\(label): expected identity_mismatch")
        } catch let error as APIError {
            #expect(error.status == 502 && error.code == "identity_mismatch", "\(label): \(error)")
        } catch {
            Issue.record("\(label): unexpected error \(error)")
        }
    }

    private func pushedStore(counts: DomainCallCounts) -> TodoStore {
        let pushes = TodoStore.Pushes(gap: .zero, maxGap: .zero, hiddenWait: .zero, revisionListed: { true },
                                      shown: { true },
                                      revision: { _, _ in
                                          counts.revisions += 1
                                          return .unchanged
                                      },
                                      sleep: { _ in })
        return TodoStore(cachedTodos: [], cacheWriter: nil, hubListChanged: {},
                         read: { _, _ in
                             counts.reads += 1
                             return TodosPage(list: [TodoItem(id: "p1", title: "P")], etag: "e1", revision: "r1")
                         },
                         v1: .on(features: TodoFeatures()), pushes: pushes)
    }

    private func outboxStore(_ rows: [TodoItem]) -> TodoStore {
        TodoStore(cachedTodos: rows, cacheWriter: nil, hubListChanged: {},
                  read: { _, _ in TodosPage(list: rows) },
                  v1: .on(features: TodoFeatures()), pushes: .immediate)
    }

    // MARK: - Module-off distinction

    @Test func featureClassificationDistinguishesModuleOffFromOldHub() {
        #expect(TaskRouteFeatures().personalTodosRoute == .legacy)
        #expect(!TaskRouteFeatures().personalTodosDisabled)

        let off = TaskRouteFeatures([modules])
        #expect(off.modulesSupported && !off.personalTodos)
        #expect(off.personalTodosDisabled)
        #expect(off.personalTodosRoute == .disabled)

        let on = TaskRouteFeatures([modules, personal])
        #expect(!on.personalTodosDisabled)
        #expect(on.personalTodosRoute == .module)

        #expect(TaskRouteFallback.PersonalTodosModuleOffError().localizedDescription == TodoIntentText.moduleOff)

        #expect(!FakeHub().client.personalTodosDisabled)
        let disabledHub = FakeHub()
        disabledHub.taskRouteFeatures = [modules]
        #expect(disabledHub.client.personalTodosDisabled)
        #expect(disabledHub.client.taskRouteFeatures.personalTodosRoute == .disabled)
    }

    @Test func personalModuleOffRefusesEveryWriteAndReadWithoutLegacyFallback() async {
        let hub = FakeHub()
        hub.taskRouteFeatures = [modules]
        let api = hub.client
        let batch = RemindersImport.Batch(items: [.init(externalID: "ext-1", title: "Milk")])

        await expectModuleOff("createPersonalTodo") { _ = try await api.createPersonalTodo(title: "Milk") }
        await expectModuleOff("reminders import") { try await RemindersImport.send(batch, api: api) }
        await expectModuleOff("createTodo personal") { _ = try await api.createTodo(title: "Milk", domain: .personal) }
        await expectModuleOff("updateTodoReply") {
            _ = try await api.updateTodoReply(id: "p1", done: true, domain: .personal)
        }
        await expectModuleOff("updateTodoPlan") {
            _ = try await api.updateTodoPlan(id: "p1", APIClient.TodoPlanChange(priority: "high", project: "kb"),
                                             domain: .personal)
        }
        await expectModuleOff("setTodoDoneReply personal") {
            _ = try await api.setTodoDoneReply(id: "p1", done: true, opID: UUID(), domain: .personal)
        }
        await expectModuleOff("deleteTodo") { try await api.deleteTodo(id: "p1", domain: .personal) }
        await expectModuleOff("setSomeday") { _ = try await api.setSomeday(id: "p1", until: nil) }
        await expectModuleOff("clearSomeday") { _ = try await api.clearSomeday(id: "p1") }
        await expectModuleOff("restore") { _ = try await api.restore(id: "p1") }
        await expectModuleOff("detail personal") { _ = try await api.todo(id: "p1", domain: .personal) }
        await expectModuleOff("detail default") { _ = try await api.todo(id: "p1") }

        do {
            _ = try await AddTodoFlow.add(api, title: "Milk", notes: nil)
            Issue.record("AddTodoFlow.add: expected the module-off refusal")
        } catch {
            #expect(error.localizedDescription == TodoIntentText.moduleOff)
        }
        #expect(hub.requests.isEmpty, "an explicitly off module must not fall back to legacy /api/v1/todos writes")
    }

    @Test func oldHubWithoutModulesMarkerKeepsLegacyPersonalRoutes() async throws {
        let hub = FakeHub()
        hub.on("POST", "/api/v1/todos", json: #"{"todo":{"id":"old1","title":"Milk","notes":""}}"#)
        hub.on("PUT", "/api/v1/todos/old1/someday", json: #"{"todo":{"id":"old1","title":"Milk"}}"#)
        hub.on("POST", "/api/v1/todos/import/reminders", json: #"{"created":1}"#)
        let api = hub.client
        let made = try await api.createTodo(title: "Milk", domain: .personal)
        #expect(made.id == "old1")
        _ = try await api.setSomeday(id: "old1", until: nil)
        try await RemindersImport.send(RemindersImport.Batch(items: [.init(externalID: "e", title: "Milk")]), api: api)
        #expect(hub.sent("POST", "/api/v1/todos").count == 1)
        #expect(hub.sent("PUT", "/api/v1/todos/old1/someday").count == 1)
        #expect(hub.sent("POST", "/api/v1/todos/import/reminders").count == 1)
        #expect(hub.requests.filter { $0.path.contains("/modules/") }.isEmpty)
    }

    // MARK: - Strict pre-handler fallback

    @Test func moduleAdvertisedPersonalWritesFallBackOnceOnlyForPreHandlerMissingRoute() async throws {
        let hub = FakeHub()
        hub.taskRouteFeatures = [modules, personal]
        hub.on("POST", "/api/v1/todos", json: #"{"todo":{"id":"l1","title":"Milk"}}"#)
        let made = try await hub.client.createPersonalTodo(title: "Milk")
        #expect(made.id == "l1")
        #expect(hub.sent("POST", "/api/v1/modules/personal-todos/items").count == 1)
        #expect(hub.sent("POST", "/api/v1/todos").count == 1)

        let refusing = FakeHub()
        refusing.taskRouteFeatures = [modules, personal]
        refusing.on("POST", "/api/v1/modules/personal-todos/items") { _ in
            throw APIError(status: 404, message: "Milk not found",
                           fields: ["code": "todo_not_found", "error": "Milk not found"])
        }
        refusing.on("POST", "/api/v1/todos", json: #"{"todo":{"id":"l2","title":"Milk"}}"#)
        await #expect(throws: APIError.self) { _ = try await refusing.client.createPersonalTodo(title: "Milk") }
        #expect(refusing.sent("POST", "/api/v1/modules/personal-todos/items").count == 1)
        #expect(refusing.sent("POST", "/api/v1/todos").isEmpty,
                "a handler refusal must not replay the write on the legacy route")
    }

    @Test func coreListReadFallsBackOnlyForStrictPreHandlerMissingRoute() async throws {
        let hub = FakeHub()
        hub.taskRouteFeatures = [coreRead]
        hub.on("GET", "/api/v1/todos", json: #"{"todos":[{"id":"l1","title":"Legacy","agents":[]}]}"#)
        let page = try await hub.client.todos(etag: nil)
        #expect(page.list?.map(\.id) == ["l1"])
        #expect(hub.sent("GET", "/api/v1/tasks").count == 1)
        #expect(hub.sent("GET", "/api/v1/todos").count == 1)

        let refuses = FakeHub()
        refuses.taskRouteFeatures = [coreRead]
        refuses.on("GET", "/api/v1/tasks") { _ in
            throw APIError(status: 404, message: "nope", fields: ["code": "not_found", "error": "nope"])
        }
        refuses.on("GET", "/api/v1/todos", json: #"{"todos":[{"id":"l1","title":"Legacy","agents":[]}]}"#)
        await #expect(throws: APIError.self) { _ = try await refuses.client.todos(etag: nil) }
        #expect(refuses.sent("GET", "/api/v1/todos").isEmpty)
    }

    // MARK: - Dual-domain reads

    @Test func dualListReadMapsCoreTasksPersonalItemsDedupAndCounts() async throws {
        let hub = FakeHub()
        hub.taskRouteFeatures = [coreRead, personal, modules]
        hub.on("GET", "/api/v1/tasks", json: #"""
            {"tasks":[
              {"id":"t1","manager":"work","title":"Ship","phase":"open",
               "created_at":"2026-12-20T08:00:00Z","updated_at":"2026-12-21T08:00:00Z",
               "due_at":"2026-12-24T08:00:00Z","priority":"high","project":"kb",
               "wait":{"kind":"date","reason":"paused"},"effective_direction_id":"dir1"},
              {"id":"dup","title":"Core wins"}
             ],
             "counts":{"open":5,"needs_you":2,"closed":3}}
            """#)
        hub.on("GET", "/api/v1/modules/personal-todos/items", json: #"""
            {"items":[
              {"id":"p1","title":"Milk","notes":"two","due_date":"2026-12-24",
               "remind_at":"2026-12-24T08:00:00Z","priority":"high","schedule_only":false},
              {"id":"p2","title":"Schedule only","schedule_only":true},
              {"id":"dup","title":"Personal duplicate"}
             ],
             "due":{"groups":[{"key":"overdue","total_count":1,"visible_count":1,"todo_ids":["p1"]}]}}
            """#)
        let page = try await hub.client.todos(etag: nil)
        #expect(page.list?.map(\.id) == ["t1", "dup", "p1"])
        let task = try #require(page.list?.first { $0.id == "t1" })
        #expect(task.title == "Ship" && task.manager == "work")
        #expect(task.itemType == .task && task.domain == .task)
        #expect(task.project == "kb" && task.priority == "high")
        #expect(task.dueAt != nil && task.wait?.kind == .date && task.effectiveDirectionID == "dir1")
        let duplicate = try #require(page.list?.first { $0.id == "dup" })
        #expect(duplicate.title == "Core wins" && duplicate.domain == .task)
        let item = try #require(page.list?.first { $0.id == "p1" })
        #expect(item.title == "Milk" && item.notes == "two")
        #expect(item.itemType == .personal && item.domain == .personal)
        #expect(item.dueDate == "2026-12-24" && item.remindAt != nil && item.priority == "high")
        #expect(item.manager == nil)
        #expect(page.list?.contains { $0.id == "p2" } == false, "schedule_only rows belong to Core tasks only")
        #expect(page.counts?.open == 5 && page.counts?.needsYou == 2 && page.counts?.inProgress == 3)
        #expect(page.due?.groups.first?.key == .overdue)
        #expect(hub.sent("GET", "/api/v1/tasks").count == 1)
        #expect(hub.sent("GET", "/api/v1/modules/personal-todos/items").count == 1)
        #expect(hub.sent("GET", "/api/v1/todos").isEmpty)
    }

    @Test func moduleOffListDegradesToCoreTasksOnly() async throws {
        let hub = FakeHub()
        hub.taskRouteFeatures = [coreRead, modules]
        hub.on("GET", "/api/v1/tasks", json: #"{"tasks":[{"id":"t1","title":"Ship"}],"counts":{"open":1,"needs_you":0}}"#)
        let page = try await hub.client.todos(etag: nil)
        #expect(page.list?.map(\.id) == ["t1"])
        #expect(page.counts?.open == 1 && page.counts?.inProgress == 1 && page.counts?.needsYou == 0)
        #expect(hub.sent("GET", "/api/v1/modules/personal-todos/items").isEmpty)
        #expect(hub.sent("GET", "/api/v1/todos").isEmpty)
    }

    @Test func multiManagerPersonalListReadsEachManagerWithOwnership() async throws {
        let features: Set<String> = [coreRead, personal, modules]
        let hub = FakeHub()
        hub.taskRouteManagers = ["home": TaskRouteFeatures(features), "work": TaskRouteFeatures(features)]
        hub.taskRouteDefaultManager = "home"
        hub.on("GET", "/api/v1/tasks",
               json: #"{"tasks":[{"id":"t1","manager":"work","title":"Ship"}],"counts":{"open":1,"needs_you":0}}"#)
        hub.on("GET", "/api/v1/modules/personal-todos/items") { req in
            if req.headers[APIClient.managerHeader] == "work" {
                return Data(#"{"items":[{"id":"pw","title":"Work personal"}]}"#.utf8)
            }
            return Data(#"{"items":[{"id":"ph","title":"Home personal"}]}"#.utf8)
        }
        let page = try await hub.client.todos(etag: nil)
        #expect(page.list?.map(\.id) == ["t1", "ph", "pw"])
        #expect(page.list?.first { $0.id == "ph" }?.manager == "home")
        #expect(page.list?.first { $0.id == "pw" }?.manager == "work")
        let items = hub.sent("GET", "/api/v1/modules/personal-todos/items")
        #expect(items.count == 2)
        #expect(items.compactMap { $0.headers[APIClient.managerHeader] }.sorted() == ["work"])
        #expect(items.filter { $0.headers[APIClient.managerHeader] == nil }.count == 1)
    }

    @Test func contextPickerUsesDualDomainList() async throws {
        let hub = FakeHub()
        hub.taskRouteFeatures = [coreRead, personal, modules]
        hub.on("GET", "/api/v1/tasks",
               json: #"{"tasks":[{"id":"t1","title":"Ship"}],"counts":{"open":1,"needs_you":1}}"#)
        hub.on("GET", "/api/v1/modules/personal-todos/items", json: #"{"items":[{"id":"p1","title":"Milk"}]}"#)
        let deps = AssistantDeps(api: { hub.client }, report: { _ in }, toast: { _ in }, open: { _ in })
        let page = ContextPickerModel(kind: .todo, deps: deps)
        await page.load(query: "")
        #expect(page.loaded && page.error == nil)
        #expect(Set(page.rows.map(\.title)) == ["Ship", "Milk"])
        #expect(hub.sent("GET", "/api/v1/tasks").count == 1)
        #expect(hub.sent("GET", "/api/v1/modules/personal-todos/items").count == 1)
        #expect(hub.sent("GET", "/api/v1/todos").isEmpty)
    }

    // MARK: - Revision

    @Test func revisionUsesCoreTasksRevisionAndFallsBackStrictly() async throws {
        let hub = FakeHub()
        hub.taskRouteFeatures = [coreRead]
        hub.on("GET", "/api/v1/tasks/revision") { req in
            if req.query["If-None-Match"] == "r1" { throw APIError(status: 304, message: "") }
            return Data(#"{"revision":"r2"}"#.utf8)
        }
        let api = hub.client
        #expect(try await api.todoRevision(known: "r1") == .unchanged)
        #expect(try await api.todoRevision(known: "old") == .changed("r2"))
        #expect(hub.sent("GET", "/api/v1/tasks/revision").map { $0.query["If-None-Match"] } == ["r1", "old"])
        #expect(hub.sent("GET", "/api/v1/todos/revision").isEmpty)

        let fallback = FakeHub()
        fallback.taskRouteFeatures = [coreRead]
        fallback.on("GET", "/api/v1/todos/revision") { req in
            if req.query["If-None-Match"] == "L1" { throw APIError(status: 304, message: "") }
            return Data(#"{"revision":"L2"}"#.utf8)
        }
        #expect(try await fallback.client.todoRevision(known: "L1") == .unchanged)
        #expect(fallback.sent("GET", "/api/v1/tasks/revision").count == 1)
        #expect(fallback.sent("GET", "/api/v1/todos/revision").count == 1)

        let business = FakeHub()
        business.taskRouteFeatures = [coreRead]
        business.on("GET", "/api/v1/tasks/revision") { _ in
            throw APIError(status: 404, message: "not here", fields: ["code": "not_found", "error": "not here"])
        }
        business.on("GET", "/api/v1/todos/revision", json: #"{"revision":"L2"}"#)
        await #expect(throws: APIError.self) { _ = try await business.client.todoRevision(known: "r1") }
        #expect(business.sent("GET", "/api/v1/todos/revision").isEmpty)
    }

    @Test func pushedReadRefreshesPersonalSideOnUnchangedRevisionOnlyWhileModuleIsOn() async throws {
        let on = FakeHub()
        on.taskRouteFeatures = [coreRead, personal, modules]
        let onCounts = DomainCallCounts()
        let onStore = pushedStore(counts: onCounts)
        defer { onStore.forget() }
        let onAPI = on.client
        await onStore.refresh(api: onAPI)
        #expect(onCounts.reads == 1 && onStore.revision == "r1")
        onStore.pushed(api: onAPI)
        await onStore.pushesSettled()
        #expect(onCounts.revisions == 1)
        #expect(onCounts.reads == 2, "a Core revision 304 still refreshes the personal side while the module is on")

        let off = FakeHub()
        off.taskRouteFeatures = [coreRead, modules]
        let offCounts = DomainCallCounts()
        let offStore = pushedStore(counts: offCounts)
        defer { offStore.forget() }
        let offAPI = off.client
        await offStore.refresh(api: offAPI)
        #expect(offCounts.reads == 1 && offStore.revision == "r1")
        offStore.pushed(api: offAPI)
        await offStore.pushesSettled()
        #expect(offCounts.revisions == 1)
        #expect(offCounts.reads == 1, "with the personal module off an unchanged Core revision needs no list read")
    }

    // MARK: - Detail and writes

    @Test func detailRoutesByDomainChecksIdentityAndKeepsManager() async throws {
        let features: Set<String> = [coreRead, personal, modules]
        let hub = FakeHub()
        hub.taskRouteFeatures = features
        hub.on("GET", "/api/v1/tasks/t1",
               json: #"{"task":{"id":"t1","title":"Ship","notes":"N","item_type":"task","manager":"work"}}"#)
        hub.on("GET", "/api/v1/modules/personal-todos/items/p1",
               json: #"{"item":{"id":"p1","title":"Milk","notes":"two"}}"#)
        let api = hub.client
        let task = try await api.todo(id: "t1", domain: .task)
        #expect(task.todo.id == "t1" && task.todo.title == "Ship" && task.todo.notes == "N")
        #expect(task.todo.itemType == .task && task.todo.manager == "work")
        let personal = try await api.todo(id: "p1", domain: .personal)
        #expect(personal.todo.id == "p1" && personal.todo.title == "Milk" && personal.todo.notes == "two")
        #expect(personal.todo.itemType == .personal)
        #expect(hub.sent("GET", "/api/v1/todos/t1").isEmpty)
        #expect(hub.sent("GET", "/api/v1/todos/p1").isEmpty)

        let defaultHub = FakeHub()
        defaultHub.taskRouteFeatures = features
        defaultHub.on("GET", "/api/v1/tasks/p1") { _ in
            throw APIError(status: 404, message: "task not found",
                           fields: ["code": "task_not_found", "error": "task not found"])
        }
        defaultHub.on("GET", "/api/v1/modules/personal-todos/items/p1", json: #"{"item":{"id":"p1","title":"Milk"}}"#)
        let found = try await defaultHub.client.todo(id: "p1")
        #expect(found.todo.id == "p1")
        #expect(defaultHub.sent("GET", "/api/v1/tasks/p1").count == 1)
        #expect(defaultHub.sent("GET", "/api/v1/modules/personal-todos/items/p1").count == 1)

        let refused = FakeHub()
        refused.taskRouteFeatures = features
        refused.on("GET", "/api/v1/modules/personal-todos/items/p1") { _ in
            throw APIError(status: 404, message: "todo not found",
                           fields: ["code": "todo_not_found", "error": "todo not found"])
        }
        refused.on("GET", "/api/v1/todos/p1", json: #"{"todo":{"id":"p1","title":"Legacy"}}"#)
        await #expect(throws: APIError.self) { _ = try await refused.client.todo(id: "p1", domain: .personal) }
        #expect(refused.sent("GET", "/api/v1/todos/p1").isEmpty)

        let mismatch = FakeHub()
        mismatch.taskRouteFeatures = features
        mismatch.on("GET", "/api/v1/tasks/t1", json: #"{"task":{"id":"t9","title":"Other"}}"#)
        mismatch.on("GET", "/api/v1/modules/personal-todos/items/p1", json: #"{"item":{"id":"p9","title":"Other"}}"#)
        await expectIdentityMismatch("task detail") { _ = try await mismatch.client.todo(id: "t1", domain: .task) }
        await expectIdentityMismatch("personal detail") { _ = try await mismatch.client.todo(id: "p1", domain: .personal) }

        let managed = FakeHub()
        managed.taskRouteManagers = ["home": TaskRouteFeatures(features), "work": TaskRouteFeatures(features)]
        managed.taskRouteDefaultManager = "home"
        managed.on("GET", "/api/v1/modules/personal-todos/items/p1", json: #"{"item":{"id":"p1","title":"Milk"}}"#)
        let stamped = try await managed.client.manager("work").todo(id: "p1", domain: .personal)
        #expect(stamped.todo.manager == "work")
        #expect(managed.sent("GET", "/api/v1/modules/personal-todos/items/p1").first?.headers[APIClient.managerHeader]
                == "work")
    }

    @Test func completeRoutesByDomainKeepsStillRunningAndOpID() async throws {
        let hub = FakeHub()
        hub.taskRouteFeatures = allFeatures
        hub.on("PATCH", "/api/v1/tasks/t1",
               json: #"{"task":{"id":"t1","title":"Ship","done_at":"2026-12-22T01:00:00Z"},"still_running":{"machine_id":"m","session_id":"s","agent":"A","kinds":["background"]}}"#)
        hub.on("PATCH", "/api/v1/modules/personal-todos/items/p1",
               json: #"{"item":{"id":"p1","title":"Milk","done_at":"2026-12-22T01:00:00Z"}}"#)
        let api = hub.client
        let op = UUID()
        let task = try await api.setTodoDoneReply(id: "t1", done: true, opID: op, domain: .task)
        #expect(task.todo.id == "t1" && task.todo.doneAt != nil)
        #expect(task.stillRunning?.sessionID == "s" && task.stillRunning?.agent == "A")
        let personal = try await api.setTodoDoneReply(id: "p1", done: true, opID: op, domain: .personal)
        #expect(personal.todo.id == "p1" && personal.todo.doneAt != nil && personal.stillRunning == nil)
        #expect(hub.sent("PATCH", "/api/v1/tasks/t1").count == 1)
        #expect(hub.sent("PATCH", "/api/v1/modules/personal-todos/items/p1").count == 1)
        #expect(hub.sent("PATCH", "/api/v1/todos/t1").isEmpty)
        #expect(hub.sent("PATCH", "/api/v1/todos/p1").isEmpty)
        let expected = op.uuidString.lowercased()
        #expect(hub.sent("PATCH", "/api/v1/tasks/t1").first?.headers[OpRetry.header] == expected)
        #expect(hub.sent("PATCH", "/api/v1/modules/personal-todos/items/p1").first?.headers[OpRetry.header] == expected)
    }

    @Test func createAndPlanWritesRouteByDomainAndStripPersonalProject() async throws {
        let hub = FakeHub()
        hub.taskRouteFeatures = allFeatures
        hub.on("POST", "/api/v1/tasks", json: #"{"task":{"id":"t1","title":"Ship","project":"kb"}}"#)
        hub.on("POST", "/api/v1/modules/personal-todos/items", json: #"{"item":{"id":"p1","title":"Milk"}}"#)
        hub.on("PATCH", "/api/v1/tasks/t1",
               json: #"{"task":{"id":"t1","title":"Ship","project":"kb","priority":"high"}}"#)
        hub.on("PATCH", "/api/v1/modules/personal-todos/items/p1",
               json: #"{"item":{"id":"p1","title":"Milk","priority":"high"}}"#)
        let api = hub.client
        let op = UUID()
        let task = try await api.createTodo(title: "Ship", notes: nil, dueAt: nil, dueDate: "2026-12-24",
                                            project: "kb", opID: op, domain: .task)
        #expect(task.id == "t1" && task.project == "kb")
        let personal = try await api.createTodo(title: "Milk", notes: "two", dueAt: nil, dueDate: "2026-12-24",
                                                project: nil, opID: op, domain: .personal)
        #expect(personal.id == "p1" && personal.title == "Milk")
        let taskSent = try #require(hub.sent("POST", "/api/v1/tasks").first)
        let taskJSON = try JSONSerialization.jsonObject(with: try #require(taskSent.body)) as? [String: Any]
        #expect(taskJSON?["title"] as? String == "Ship" && taskJSON?["project"] as? String == "kb")
        #expect(taskSent.headers[OpRetry.header] == op.uuidString.lowercased())
        let personalSent = try #require(hub.sent("POST", "/api/v1/modules/personal-todos/items").first)
        let personalJSON = try JSONSerialization.jsonObject(with: try #require(personalSent.body)) as? [String: Any]
        #expect(personalJSON?["title"] as? String == "Milk" && personalJSON?["notes"] as? String == "two")
        #expect(personalJSON?["due_date"] as? String == "2026-12-24")
        #expect(personalJSON?["project"] == nil, "the Personal module rejects unknown fields like project")
        #expect(hub.sent("POST", "/api/v1/todos").isEmpty)

        let plan = APIClient.TodoPlanChange(priority: "high", project: "kb")
        let plannedTask = try await api.updateTodoPlan(id: "t1", plan, domain: .task)
        #expect(plannedTask.project == "kb" && plannedTask.priority == "high")
        let plannedPersonal = try await api.updateTodoPlan(id: "p1", plan, domain: .personal)
        #expect(plannedPersonal.priority == "high")
        let taskPlan = try #require(hub.sent("PATCH", "/api/v1/tasks/t1").first)
        let taskPlanJSON = try JSONSerialization.jsonObject(with: try #require(taskPlan.body)) as? [String: Any]
        #expect(taskPlanJSON?["project"] as? String == "kb" && taskPlanJSON?["priority"] as? String == "high")
        let personalPlan = try #require(hub.sent("PATCH", "/api/v1/modules/personal-todos/items/p1").first)
        let personalPlanJSON = try JSONSerialization.jsonObject(with: try #require(personalPlan.body)) as? [String: Any]
        #expect(personalPlanJSON?["priority"] as? String == "high")
        #expect(personalPlanJSON?["project"] == nil, "project is stripped for the Personal module")
    }

    @Test func deleteSomedayClearSomedayAndRestoreRouteByDomain() async throws {
        let hub = FakeHub()
        hub.taskRouteFeatures = allFeatures
        hub.on("DELETE", "/api/v1/tasks/t1", json: "{}")
        hub.on("DELETE", "/api/v1/modules/personal-todos/items/p1", json: "{}")
        hub.on("PUT", "/api/v1/modules/personal-todos/items/p1/someday",
               json: #"{"item":{"id":"p1","title":"Milk","someday_until":"2026-12-30T00:00:00Z"}}"#)
        hub.on("DELETE", "/api/v1/modules/personal-todos/items/p1/someday", json: #"{"item":{"id":"p1","title":"Milk"}}"#)
        hub.on("PUT", "/api/v1/modules/personal-todos/items/p1/restored",
               json: #"{"item":{"id":"p1","title":"Milk","restored_at":"2026-12-22T01:00:00Z"}}"#)
        let api = hub.client
        let op = UUID()
        try await api.deleteTodo(id: "t1", opID: op, domain: .task)
        try await api.deleteTodo(id: "p1", opID: op, domain: .personal)
        #expect(hub.sent("DELETE", "/api/v1/tasks/t1").count == 1)
        #expect(hub.sent("DELETE", "/api/v1/modules/personal-todos/items/p1").count == 1)
        #expect(hub.sent("DELETE", "/api/v1/todos/t1").isEmpty)
        #expect(hub.sent("DELETE", "/api/v1/todos/p1").isEmpty)
        let someday = try await api.setSomeday(id: "p1", until: nil, opID: op)
        #expect(someday.id == "p1" && someday.somedayUntil != nil)
        let cleared = try await api.clearSomeday(id: "p1", opID: op)
        #expect(cleared.id == "p1")
        let restored = try await api.restore(id: "p1")
        #expect(restored.id == "p1" && restored.restoredAt != nil)
        #expect(hub.sent("PUT", "/api/v1/modules/personal-todos/items/p1/someday").count == 1)
        #expect(hub.sent("DELETE", "/api/v1/modules/personal-todos/items/p1/someday").count == 1)
        #expect(hub.sent("PUT", "/api/v1/modules/personal-todos/items/p1/restored").count == 1)
        #expect(hub.requests.filter { $0.path.hasPrefix("/api/v1/todos/") }.isEmpty)

        let fallback = FakeHub()
        fallback.taskRouteFeatures = allFeatures
        fallback.on("PUT", "/api/v1/todos/p1/someday", json: #"{"todo":{"id":"p1","title":"Milk"}}"#)
        let fb = try await fallback.client.setSomeday(id: "p1", until: nil, opID: op)
        #expect(fb.id == "p1")
        #expect(fallback.sent("PUT", "/api/v1/modules/personal-todos/items/p1/someday").count == 1)
        let legacySent = try #require(fallback.sent("PUT", "/api/v1/todos/p1/someday").first)
        #expect(legacySent.headers[OpRetry.header] == op.uuidString.lowercased())
    }

    @Test func outboxWritesRouteByDomainAndRefuseModuleOff() async throws {
        var taskRow = TodoItem(id: "t1", title: "Ship")
        taskRow.itemType = .task
        var personalRow = TodoItem(id: "p1", title: "Milk")
        personalRow.itemType = .personal

        let hub = FakeHub()
        hub.taskRouteFeatures = allFeatures
        hub.on("POST", "/api/v1/modules/personal-todos/items", json: #"{"item":{"id":"p9","title":"Milk"}}"#)
        hub.on("POST", "/api/v1/tasks", json: #"{"task":{"id":"t9","title":"Ship","project":"kb"}}"#)
        hub.on("PATCH", "/api/v1/tasks/t1",
               json: #"{"task":{"id":"t1","title":"Ship","done_at":"2026-12-22T01:00:00Z"}}"#)
        hub.on("PATCH", "/api/v1/modules/personal-todos/items/p1",
               json: #"{"item":{"id":"p1","title":"Milk","done_at":"2026-12-22T01:00:00Z"}}"#)
        hub.on("PUT", "/api/v1/modules/personal-todos/items/p1/someday", json: #"{"item":{"id":"p1","title":"Milk"}}"#)
        hub.on("DELETE", "/api/v1/tasks/t1", json: "{}")
        hub.on("DELETE", "/api/v1/modules/personal-todos/items/p1", json: "{}")
        let store = outboxStore([taskRow, personalRow])
        defer { store.forget() }
        let api = hub.client
        let op = UUID()
        let createdPersonal = try await store.write(.create(title: "Milk", notes: nil), todo: "new-p",
                                                    manager: nil, opID: op, api: api)
        #expect(createdPersonal.created == "p9")
        let createdTask = try await store.write(.create(title: "Ship", notes: nil, project: "kb"), todo: "new-t",
                                                manager: nil, opID: op, api: api)
        #expect(createdTask.created == "t9")
        _ = try await store.write(.done(true), todo: "t1", manager: nil, opID: op, api: api)
        _ = try await store.write(.done(true), todo: "p1", manager: nil, opID: op, api: api)
        _ = try await store.write(.someday(true), todo: "p1", manager: nil, opID: op, api: api)
        _ = try await store.write(.delete, todo: "t1", manager: nil, opID: op, api: api)
        _ = try await store.write(.delete, todo: "p1", manager: nil, opID: op, api: api)

        #expect(hub.sent("POST", "/api/v1/modules/personal-todos/items").count == 1)
        #expect(hub.sent("POST", "/api/v1/tasks").count == 1)
        #expect(hub.sent("PATCH", "/api/v1/tasks/t1").count == 1)
        #expect(hub.sent("PATCH", "/api/v1/modules/personal-todos/items/p1").count == 1)
        #expect(hub.sent("PUT", "/api/v1/modules/personal-todos/items/p1/someday").count == 1)
        #expect(hub.sent("DELETE", "/api/v1/tasks/t1").count == 1)
        #expect(hub.sent("DELETE", "/api/v1/modules/personal-todos/items/p1").count == 1)
        #expect(hub.sent("POST", "/api/v1/todos").isEmpty)
        #expect(hub.sent("PATCH", "/api/v1/todos/t1").isEmpty)
        #expect(hub.sent("PATCH", "/api/v1/todos/p1").isEmpty)
        let headers = hub.requests.compactMap { $0.headers[OpRetry.header] }
        #expect(headers.count == 7 && headers.allSatisfy { $0 == op.uuidString.lowercased() })

        let offHub = FakeHub()
        offHub.taskRouteFeatures = [modules]
        let offStore = outboxStore([personalRow])
        defer { offStore.forget() }
        let offAPI = offHub.client
        await expectModuleOff("outbox create") {
            _ = try await offStore.write(.create(title: "Milk", notes: nil), todo: "new-p",
                                         manager: nil, opID: op, api: offAPI)
        }
        await expectModuleOff("outbox done") {
            _ = try await offStore.write(.done(true), todo: "p1", manager: nil, opID: op, api: offAPI)
        }
        await expectModuleOff("outbox someday") {
            _ = try await offStore.write(.someday(true), todo: "p1", manager: nil, opID: op, api: offAPI)
        }
        await expectModuleOff("outbox delete") {
            _ = try await offStore.write(.delete, todo: "p1", manager: nil, opID: op, api: offAPI)
        }
        #expect(offHub.requests.isEmpty)
    }

    // MARK: - Response headers and 304

    @Test func urlSessionHeadersCarryTasksRevisionAnd304RefreshesPersonalSide() async throws {
        let features: Set<String> = [coreRead, personal, modules]
        let hub = try TodoCutoverHttpHub()
        try await hub.start()
        defer { hub.stop() }
        var api = APIClient(config: ServerConfig(url: URL(string: "http://127.0.0.1:\(hub.port)")!, token: "t"))
        api.transport = nil
        TaskRouteCapabilities.apply(features, to: &api)

        let first = try await api.todos(etag: nil)
        #expect(first.list?.map(\.id) == ["t1", "p1"])
        #expect(first.etag == "core-etag")
        #expect(first.revision == "r1")
        let second = try await api.todos(etag: first.etag)
        #expect(second.list == nil)
        #expect(second.personalItems?.map(\.id) == ["p2"])
        #expect(second.etag == "core-etag")
        #expect(second.revision == "r2")
        #expect(hub.personalReads == 2)
        #expect(hub.requests.filter { $0.path == "/api/v1/tasks" }.map(\.ifNoneMatch) == [nil, "core-etag"])

        #expect(try await api.todoRevision(known: "r1") == .unchanged)
        #expect(try await api.todoRevision(known: "old") == .changed("r2"))
        #expect(hub.requests.filter { $0.path == "/api/v1/tasks/revision" }.map(\.ifNoneMatch) == ["r1", "old"])

        let storeHub = try TodoCutoverHttpHub()
        try await storeHub.start()
        defer { storeHub.stop() }
        var storeAPI = APIClient(config: ServerConfig(url: URL(string: "http://127.0.0.1:\(storeHub.port)")!, token: "t"))
        storeAPI.transport = nil
        TaskRouteCapabilities.apply(features, to: &storeAPI)
        let store = TodoStore(cachedTodos: [], cacheWriter: nil, hubListChanged: {},
                              read: { try await $0.todos(etag: $1) },
                              v1: .on(features: TodoFeatures()), pushes: .immediate)
        defer { store.forget() }
        await store.refresh(api: storeAPI)
        #expect(store.todos.map(\.id) == ["t1", "p1"])
        #expect(store.revision == "r1")
        await store.refresh(api: storeAPI)
        #expect(store.todos.map(\.id) == ["t1", "p2"])
        #expect(store.revision == "r2")
        #expect(storeHub.personalReads == 2)
    }
}

/// A loopback HTTP hub for the Tasks revision headers and the 304 response that only a real URLSession can carry.
private final class TodoCutoverHttpHub: @unchecked Sendable {
    struct Recorded: Sendable {
        var method: String
        var path: String
        var ifNoneMatch: String?
    }

    private let lock = NSLock()
    private var recorded: [Recorded] = []
    private var personalListReads = 0
    private var server: LoopbackServer!

    var requests: [Recorded] { lock.withLock { recorded } }
    var personalReads: Int { lock.withLock { personalListReads } }
    var port: Int { server.port }

    init() throws {
        server = try LoopbackServer { [weak self] connection in
            Task { await self?.serve(connection) }
        }
    }

    func start() async throws { try await server.start() }
    func stop() { server.stop() }

    private func serve(_ connection: NWConnection) async {
        var request = Data()
        while !request.contains(Data("\r\n\r\n".utf8)), let more = await Wire.readSome(connection) {
            request.append(more)
        }
        let text = String(decoding: request, as: UTF8.self)
        let firstLine = text.prefix(while: { $0 != "\r" && $0 != "\n" })
        let parts = firstLine.split(separator: " ").map(String.init)
        let method = parts.first ?? "GET"
        let target = parts.count > 1 ? parts[1] : ""
        let path = target.split(separator: "?", maxSplits: 1).first.map(String.init) ?? target
        let ifNoneMatch = Self.headers(text)["if-none-match"]
        lock.withLock { recorded.append(Recorded(method: method, path: path, ifNoneMatch: ifNoneMatch)) }
        let answer = self.answer(path: path, ifNoneMatch: ifNoneMatch)
        let reason = answer.status == 304 ? "Not Modified" : answer.status == 200 ? "OK" : "Not Found"
        var lines = ["HTTP/1.1 \(answer.status) \(reason)", "Connection: close"]
        for (name, value) in answer.headers { lines.append("\(name): \(value)") }
        if answer.status != 304 {
            lines.append("Content-Type: application/json")
            lines.append("Content-Length: \(answer.body.count)")
        }
        let raw = Data((lines.joined(separator: "\r\n") + "\r\n\r\n").utf8)
            + (answer.status == 304 ? Data() : answer.body)
        await Wire.write(connection, Array(raw))
        connection.send(content: nil, contentContext: .finalMessage, isComplete: true,
                        completion: .contentProcessed { _ in connection.cancel() })
    }

    private static func headers(_ text: String) -> [String: String] {
        var out: [String: String] = [:]
        for line in text.components(separatedBy: "\r\n").dropFirst() {
            guard let colon = line.firstIndex(of: ":") else { continue }
            let name = line[..<colon].trimmingCharacters(in: .whitespaces).lowercased()
            let value = line[line.index(after: colon)...].trimmingCharacters(in: .whitespaces)
            out[name] = value
        }
        return out
    }

    private func answer(path: String, ifNoneMatch: String?) -> (status: Int, headers: [String: String], body: Data) {
        switch path {
        case "/api/v1/tasks":
            if ifNoneMatch == "core-etag" {
                return (304, ["ETag": "core-etag", APIClient.tasksRevisionHeader: "r2"], Data())
            }
            return (200, ["ETag": "core-etag", APIClient.tasksRevisionHeader: "r1"],
                    Data(#"{"tasks":[{"id":"t1","title":"Ship"}],"counts":{"open":1,"needs_you":1,"closed":0}}"#.utf8))
        case "/api/v1/modules/personal-todos/items":
            let read = lock.withLock { () -> Int in
                personalListReads += 1
                return personalListReads
            }
            let json = read == 1 ? #"{"items":[{"id":"p1","title":"Milk"}]}"# : #"{"items":[{"id":"p2","title":"Bread"}]}"#
            return (200, [:], Data(json.utf8))
        case "/api/v1/tasks/revision":
            if ifNoneMatch == "r1" {
                return (304, [APIClient.tasksRevisionHeader: "r1"], Data())
            }
            return (200, [APIClient.tasksRevisionHeader: "r2"], Data(#"{"revision":"body-r2"}"#.utf8))
        default:
            return (404, [:], Data("404 page not found\n".utf8))
        }
    }
}
