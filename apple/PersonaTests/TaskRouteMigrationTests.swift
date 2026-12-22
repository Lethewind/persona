import Foundation
import Testing
@testable import Persona
import PersonaWire

/// Apple's calls moved from `/api/v1/todos…` to `/api/v1/tasks…` and module routes (#34278): writes choose their
/// prefix before sending from the Hub's advertised capability and are never replayed after a failure; reads may fall
/// back to the legacy route only when the canonical route or Task Kernel contract is missing.
@MainActor
struct TaskRouteMigrationTests {
    private let round = "2026-11-12T01:02:03Z"
    private let write = TaskRouteCapabilities.writeRoutesFeature
    private let personal = TaskRouteCapabilities.personalTodosFeature

    private func capableHub(_ features: Set<String>) -> FakeHub {
        let hub = FakeHub()
        hub.taskRouteFeatures = features
        return hub
    }

    @Test func readFallbackOnlyForAPreHandlerMissingRouteOrContract() {
        #expect(TaskRouteFallback.isUnavailable(APIError(status: 405, message: "Method Not Allowed",
                                                         fields: ["code": "method_not_allowed", "error": "Method Not Allowed"])))
        #expect(TaskRouteFallback.isUnavailable(APIError(status: 404, message: "The requested resource was not found.",
                                                         fields: ["code": "not_found",
                                                                  "error": "The requested resource was not found."])))
        #expect(TaskRouteFallback.isUnavailable(APIError(status: 409, message: "unavailable",
                                                         fields: ["code": "tasks_contracts_unavailable"])))
        // Broad statuses and handler wording are not a missing route: no replay.
        #expect(!TaskRouteFallback.isUnavailable(APIError(status: 405, message: "method not allowed")))
        #expect(!TaskRouteFallback.isUnavailable(APIError(status: 404, message: "no route")))
        #expect(!TaskRouteFallback.isUnavailable(APIError(status: 501, message: "not implemented")))
        #expect(!TaskRouteFallback.isUnavailable(APIError(status: 404, message: "gone", fields: ["code": "task_not_found"])))
        #expect(!TaskRouteFallback.isUnavailable(APIError(status: 404, message: "gone", fields: ["code": "todo_not_found"])))
        #expect(!TaskRouteFallback.isUnavailable(APIError(status: 404, message: "gone", fields: ["code": "ask_not_found"])))
        #expect(!TaskRouteFallback.isUnavailable(APIError(status: 404, message: "space not found",
                                                          fields: ["code": "not_found", "error": "space not found"])))
        #expect(!TaskRouteFallback.isUnavailable(APIError(status: 409, message: "changed", fields: ["code": "ask_stale"])))
        #expect(!TaskRouteFallback.isUnavailable(APIError(status: 500, message: "boom")))
        #expect(!TaskRouteFallback.isUnavailable(APIError(status: 403, message: "forbidden")))
        #expect(!TaskRouteFallback.isUnavailable(URLError(.notConnectedToInternet)))
    }

    /// Only the router's and pre-handler refusal signatures count as a missing twin; handler business 404/405 and a
    /// 501 never permit a write replay. Covers the plain ServeMux text and the localized `apierr` JSON forms.
    @Test func preHandlerRouteMissingSignaturesAreStrict() {
        let plain404 = APIError(status: 404, message: "not found")
        var plain404Body = plain404
        plain404Body.rawBody = Data("404 page not found\n".utf8)
        #expect(TaskRouteFallback.isPreHandlerRouteMissing(plain404Body))
        #expect(TaskRouteFallback.isPreHandlerRouteMissing(APIError(status: 404, message: "Not Found",
                                                                     fields: ["error": "Not Found", "code": "not_found"])))
        for text in ["The requested resource was not found.", "找不到请求的内容。", "要求された内容が見つかりません。"] {
            #expect(TaskRouteFallback.isPreHandlerRouteMissing(APIError(status: 404, message: text,
                                                                         fields: ["error": text, "code": "not_found"])))
        }
        var plain405 = APIError(status: 405, message: "Method Not Allowed")
        plain405.rawBody = Data("Method Not Allowed".utf8)
        #expect(TaskRouteFallback.isPreHandlerRouteMissing(plain405))
        for text in ["This operation is not supported.", "当前操作不受支持。", "この操作はサポートされていません。"] {
            #expect(TaskRouteFallback.isPreHandlerRouteMissing(APIError(status: 405, message: text,
                                                                         fields: ["error": text, "code": "method_not_allowed"])))
        }
        #expect(TaskRouteFallback.isPreHandlerRouteMissing(APIError(status: 404, message: "route missing",
                                                                     fields: ["code": "route_not_found"])))

        // Handler business refusals carry a domain code or sentence and must never match.
        #expect(!TaskRouteFallback.isPreHandlerRouteMissing(APIError(status: 404, message: "todo not found",
                                                                      fields: ["code": "todo_not_found"])))
        #expect(!TaskRouteFallback.isPreHandlerRouteMissing(APIError(status: 404, message: "todo not found",
                                                                      fields: ["code": "not_found", "error": "todo not found"])))
        #expect(!TaskRouteFallback.isPreHandlerRouteMissing(APIError(status: 405, message: "retry is not allowed",
                                                                      fields: ["code": "method_not_allowed",
                                                                               "error": "retry is not allowed"])))
        #expect(!TaskRouteFallback.isPreHandlerRouteMissing(APIError(status: 501, message: "not implemented")))
        #expect(!TaskRouteFallback.isPreHandlerRouteMissing(APIError(status: 404, message: "something else")))
    }

    @Test func taskWritesUseTheCanonicalRoutesWithTheCapability() async throws {
        let hub = capableHub([write])
        hub.on("POST", "/api/v1/tasks/t1/accept", json: #"{"ok":true}"#)
        hub.on("POST", "/api/v1/tasks/t1/decision-dismiss", json: #"{"review_at":"\#(round)","dismissal_id":"d1"}"#)
        hub.on("POST", "/api/v1/tasks/t1/decision-undo-dismiss", json: #"{"review_at":"\#(round)"}"#)
        hub.on("POST", "/api/v1/tasks/t1/retry", json: #"{"todo":{"id":"t1","title":"After"}}"#)
        hub.on("POST", "/api/v1/tasks/t1/start/answer", json: #"{"todo":{"id":"t1","title":"After"}}"#)
        hub.on("POST", "/api/v1/tasks/t1/asks/ask%2F1/answer", json: #"{"ask":"ask/1","outcome":"answered"}"#)
        hub.on("GET", "/api/v1/tasks/t1/handoffs", json: #"{"handoffs":[]}"#)
        hub.on("POST", "/api/v1/tasks/t1/handoffs", json: #"{"handoff":null}"#)
        hub.on("POST", "/api/v1/tasks/t1/decisions", json: #"{"decision":{"id":"d2","question":"Q","choice":"C"}}"#)
        hub.on("PATCH", "/api/v1/tasks/t1/decisions/d2", json: #"{"decision":{"id":"d2","question":"Q","choice":"C"}}"#)
        hub.on("DELETE", "/api/v1/tasks/t1", json: #"{"ok":true}"#)
        hub.on("PUT", "/api/v1/tasks/t1/agents/m/s", json: #"{"ok":true}"#)
        hub.on("DELETE", "/api/v1/tasks/t1/agents/m/s", json: #"{"ok":true}"#)

        let api = hub.client
        _ = try await api.acceptTodo("t1", askedAt: round)
        _ = try await api.dismissDecision("t1", reviewAt: round)
        try await api.undoDecisionDismissal("t1", reviewAt: round, receipt: "d1")
        _ = try await api.retryTodo("t1")
        _ = try await api.answerTaskStart("t1", choice: "y")
        _ = try await api.answerAsk(todo: "t1", ask: "ask/1", TodoAskAnswer(option: "Yes"), opID: UUID())
        #expect(try await api.todoHandoffRecords("t1").isEmpty)
        _ = try await api.submitTodoHandoff("t1", TodoHandoffRequest(operationID: UUID(),
                                                                    target: .engine("claude", machine: "m"), preview: true))
        _ = try await api.addTodoDecision(todoID: "t1", question: "Q", choice: "C")
        _ = try await api.setTodoDecisionSupersedes(todoID: "t1", id: "d2", supersedesID: "d1")
        try await api.deleteTodo(id: "t1")
        try await api.linkTodoAgent(todoID: "t1", machineID: "m", sessionID: "s")
        try await api.unlinkTodoAgent(todoID: "t1", machineID: "m", sessionID: "s")

        for (method, path) in [
            ("POST", "/api/v1/tasks/t1/accept"),
            ("POST", "/api/v1/tasks/t1/decision-dismiss"),
            ("POST", "/api/v1/tasks/t1/decision-undo-dismiss"),
            ("POST", "/api/v1/tasks/t1/retry"),
            ("POST", "/api/v1/tasks/t1/start/answer"),
            ("POST", "/api/v1/tasks/t1/asks/ask%2F1/answer"),
            ("GET", "/api/v1/tasks/t1/handoffs"),
            ("POST", "/api/v1/tasks/t1/handoffs"),
            ("POST", "/api/v1/tasks/t1/decisions"),
            ("PATCH", "/api/v1/tasks/t1/decisions/d2"),
            ("DELETE", "/api/v1/tasks/t1"),
            ("PUT", "/api/v1/tasks/t1/agents/m/s"),
            ("DELETE", "/api/v1/tasks/t1/agents/m/s"),
        ] {
            #expect(hub.sent(method, path).count == 1, "\(method) \(path)")
        }
        #expect(hub.requests.filter { $0.path.hasPrefix("/api/v1/todos") }.isEmpty,
                "the legacy paths stay untouched when the canonical route answers")
    }

    /// Without the advertised write capability, writes use the legacy route directly and never send to `/tasks`.
    @Test func writesWithoutTheCapabilityUseLegacyDirectly() async throws {
        let hub = FakeHub()
        hub.on("POST", "/api/v1/todos/t1/accept", json: #"{"ok":true}"#)
        hub.on("POST", "/api/v1/todos/t1/retry", json: #"{"todo":{"id":"t1","title":"After"}}"#)
        hub.on("POST", "/api/v1/todos/t1/asks/ask%2F1/answer", json: #"{"ask":"ask/1","outcome":"answered"}"#)
        hub.on("GET", "/api/v1/todos/t1/handoffs", json: #"{"handoffs":[]}"#)
        hub.on("POST", "/api/v1/todos/t1/handoff", json: #"{"handoff":null}"#)
        hub.on("DELETE", "/api/v1/todos/t1", json: #"{"ok":true}"#)
        hub.on("PUT", "/api/v1/todos/t1/agents/m/s", json: #"{"ok":true}"#)

        let api = hub.client
        _ = try await api.acceptTodo("t1", askedAt: round)
        _ = try await api.retryTodo("t1")
        _ = try await api.answerAsk(todo: "t1", ask: "ask/1", TodoAskAnswer(option: "Yes"), opID: UUID())
        #expect(try await api.todoHandoffRecords("t1").isEmpty)
        _ = try await api.submitTodoHandoff("t1", TodoHandoffRequest(operationID: UUID(),
                                                                    target: .engine("claude", machine: "m"), preview: true))
        try await api.deleteTodo(id: "t1")
        try await api.linkTodoAgent(todoID: "t1", machineID: "m", sessionID: "s")

        for (method, path) in [
            ("POST", "/api/v1/todos/t1/accept"),
            ("POST", "/api/v1/todos/t1/retry"),
            ("POST", "/api/v1/todos/t1/asks/ask%2F1/answer"),
            ("GET", "/api/v1/todos/t1/handoffs"),
            ("POST", "/api/v1/todos/t1/handoff"),
            ("DELETE", "/api/v1/todos/t1"),
            ("PUT", "/api/v1/todos/t1/agents/m/s"),
        ] {
            #expect(hub.sent(method, path).count == 1, "\(method) \(path)")
        }
        #expect(hub.requests.filter { $0.path.hasPrefix("/api/v1/tasks") }.isEmpty,
                "no canonical write is attempted without the advertised capability")
    }

    /// A handler's 404/405/501 on a write is a business refusal, never a reason to replay the write under `/todos`.
    @Test func handler404OnAWriteNeverReplaysItOnTheLegacyRoute() async {
        let errors = [
            APIError(status: 404, message: "todo not found", fields: ["code": "todo_not_found"]),
            APIError(status: 404, message: "todo not found", fields: ["code": "not_found"]),
            APIError(status: 404, message: "no route"),
            APIError(status: 405, message: "method not allowed"),
            APIError(status: 501, message: "not implemented"),
            APIError(status: 409, message: "contracts unavailable", fields: ["code": "tasks_contracts_unavailable"]),
        ]
        for error in errors {
            let hub = capableHub([write])
            hub.on("POST", "/api/v1/tasks/t1/accept") { _ in throw error }
            hub.on("POST", "/api/v1/todos/t1/accept", json: #"{"ok":true}"#)
            await #expect(throws: APIError.self) { _ = try await hub.client.acceptTodo("t1", askedAt: round) }
            #expect(hub.sent("POST", "/api/v1/tasks/t1/accept").count == 1)
            #expect(hub.sent("POST", "/api/v1/todos/t1/accept").isEmpty,
                    "a failed write must never be replayed on the legacy route (\(error.status))")
        }

        // The same rule for an ask answer carrying an idempotency key.
        let hub = capableHub([write])
        hub.on("POST", "/api/v1/tasks/t1/asks/missing/answer") { _ in
            throw APIError(status: 404, message: "ask not found", fields: ["code": "ask_not_found"])
        }
        hub.on("POST", "/api/v1/todos/t1/asks/missing/answer", json: #"{"ask":"missing","outcome":"answered"}"#)
        await #expect(throws: APIError.self) {
            _ = try await hub.client.answerAsk(todo: "t1", ask: "missing", TodoAskAnswer(option: "Yes"), opID: UUID())
        }
        #expect(hub.sent("POST", "/api/v1/tasks/t1/asks/missing/answer").count == 1)
        #expect(hub.sent("POST", "/api/v1/todos/t1/asks/missing/answer").isEmpty)
    }

    /// The decisions section reads the Core Task route when advertised, with a read-only fallback when the route is
    /// missing; without the capability it uses the legacy route directly.
    @Test func decisionsReadUsesCapabilityAndReadFallback() async throws {
        let list = #"{"decisions":[{"id":"d1","todo_id":"t1","question":"Q","choice":"C"}]}"#
        let hub = capableHub([write])
        hub.on("GET", "/api/v1/tasks/t1/decisions", json: list)
        hub.on("POST", "/api/v1/tasks/t1/decisions", json: #"{"decision":{"id":"d2","question":"Q2","choice":"C2"}}"#)
        hub.on("PATCH", "/api/v1/tasks/t1/decisions/d2", json: #"{"decision":{"id":"d2","question":"Q2","choice":"C2"}}"#)
        let api = hub.client
        #expect(try await api.todoDecisions(todoID: "t1").map(\.id) == ["d1"])
        _ = try await api.addTodoDecision(todoID: "t1", question: "Q2", choice: "C2")
        _ = try await api.setTodoDecisionSupersedes(todoID: "t1", id: "d2", supersedesID: "d1")
        #expect(hub.sent("GET", "/api/v1/tasks/t1/decisions").count == 1)
        #expect(hub.sent("POST", "/api/v1/tasks/t1/decisions").count == 1)
        #expect(hub.sent("PATCH", "/api/v1/tasks/t1/decisions/d2").count == 1)
        #expect(hub.requests.filter { $0.path.hasPrefix("/api/v1/todos") }.isEmpty)

        // Capability advertised, but the route is missing on this Hub: a GET falls back safely.
        let missing = capableHub([write])
        missing.on("GET", "/api/v1/todos/t1/decisions", json: list)
        #expect(try await missing.client.todoDecisions(todoID: "t1").map(\.id) == ["d1"])
        #expect(missing.sent("GET", "/api/v1/tasks/t1/decisions").count == 1)
        #expect(missing.sent("GET", "/api/v1/todos/t1/decisions").count == 1)

        // Without the capability the legacy route is used directly.
        let old = FakeHub()
        old.on("GET", "/api/v1/todos/t1/decisions", json: list)
        #expect(try await old.client.todoDecisions(todoID: "t1").map(\.id) == ["d1"])
        #expect(old.sent("GET", "/api/v1/tasks/t1/decisions").isEmpty)
        #expect(old.sent("GET", "/api/v1/todos/t1/decisions").count == 1)
    }

    /// Seen, Accept all and space links use their `/tasks` twins when the target Manager advertises writes, preserving
    /// that Manager's selector and choosing the route before sending (#34278).
    @Test func writeTwinsUseTaskRoutesWithCapabilityAndManager() async throws {
        let hub = capableHub([write])
        hub.taskRouteManagers = ["work": TaskRouteFeatures([write])]
        hub.taskRouteDefaultManager = "work"
        hub.on("POST", "/api/v1/tasks/accept-verifications",
               json: #"{"results":[{"todo_id":"t1","result":"accepted"}],"accepted":1,"handled":0,"skipped":0,"failed":0}"#)
        hub.on("PUT", "/api/v1/tasks/t1/spaces/m/p", json: #"{"ok":true,"linked":1}"#)
        hub.on("DELETE", "/api/v1/tasks/t1/spaces/m/p", json: #"{"ok":true}"#)
        hub.on("PUT", "/api/v1/tasks/t1/seen",
               json: #"{"task":{"id":"t1","manager":"work","title":"Seen","notes":"","created_at":"2026-11-10T08:00:00Z","updated_at":"2026-11-10T08:00:00Z","done_at":"2026-11-10T09:00:00Z","seen_at":"2026-11-10T10:00:00Z"}}"#)
        hub.on("DELETE", "/api/v1/tasks/t1/seen",
               json: #"{"task":{"id":"t1","manager":"work","title":"Seen","notes":"","created_at":"2026-11-10T08:00:00Z","updated_at":"2026-11-10T08:00:00Z","done_at":"2026-11-10T09:00:00Z"}}"#)

        let api = hub.client.manager("work")
        _ = try await api.acceptVerifications(conversation: "main", items: [.init(todoID: "t1", askedAt: nil)])
        try await api.linkTodoSpace(todoID: "t1", machineID: "m", space: "p")
        try await api.unlinkTodoSpace(todoID: "t1", machineID: "m", space: "p")
        let seen = try await api.setTodoSeen(id: "t1", seen: true)
        let unseen = try await api.setTodoSeen(id: "t1", seen: false)

        #expect(seen.seenAt == ISO8601DateFormatter().date(from: "2026-11-10T10:00:00Z"))
        #expect(unseen.seenAt == nil)
        for (method, path) in [
            ("POST", "/api/v1/tasks/accept-verifications"),
            ("PUT", "/api/v1/tasks/t1/spaces/m/p"),
            ("DELETE", "/api/v1/tasks/t1/spaces/m/p"),
            ("PUT", "/api/v1/tasks/t1/seen"),
            ("DELETE", "/api/v1/tasks/t1/seen"),
        ] {
            let sent = try #require(hub.sent(method, path).first)
            #expect(sent.headers[APIClient.managerHeader] == "work", "\(method) \(path) keeps the target manager")
        }
        #expect(hub.requests.filter { $0.path.hasPrefix("/api/v1/todos") }.isEmpty)
    }

    /// Without the capability, the migrated writes stay on their legacy routes and never probe `/tasks`.
    @Test func writeTwinsWithoutCapabilityUseLegacyDirectly() async throws {
        let hub = FakeHub()
        hub.on("POST", "/api/v1/todos/accept-verifications",
               json: #"{"results":[],"accepted":1,"handled":0,"skipped":0,"failed":0}"#)
        hub.on("PUT", "/api/v1/todos/t1/spaces/m/p", json: #"{"ok":true}"#)
        hub.on("DELETE", "/api/v1/todos/t1/spaces/m/p", json: #"{"ok":true}"#)
        hub.on("PUT", "/api/v1/todos/t1/seen",
               json: #"{"todo":{"id":"t1","title":"Seen","done_at":"2026-11-10T09:00:00Z","seen_at":"2026-11-10T10:00:00Z"}}"#)
        hub.on("DELETE", "/api/v1/todos/t1/seen", json: #"{"todo":{"id":"t1","title":"Seen"}}"#)
        let api = hub.client
        _ = try await api.acceptVerifications(conversation: "main", items: [.init(todoID: "t1", askedAt: nil)])
        try await api.linkTodoSpace(todoID: "t1", machineID: "m", space: "p")
        try await api.unlinkTodoSpace(todoID: "t1", machineID: "m", space: "p")
        _ = try await api.setTodoSeen(id: "t1", seen: true)
        _ = try await api.setTodoSeen(id: "t1", seen: false)
        #expect(hub.sent("POST", "/api/v1/todos/accept-verifications").count == 1)
        #expect(hub.sent("PUT", "/api/v1/todos/t1/spaces/m/p").count == 1)
        #expect(hub.sent("DELETE", "/api/v1/todos/t1/spaces/m/p").count == 1)
        #expect(hub.sent("PUT", "/api/v1/todos/t1/seen").count == 1)
        #expect(hub.sent("DELETE", "/api/v1/todos/t1/seen").count == 1)
        #expect(hub.requests.filter { $0.path.hasPrefix("/api/v1/tasks") }.isEmpty)
    }

    /// An N-1 Hub with the write capability but without a Wave 0 twin answers with a provable router 404/405; the
    /// write retries the identical legacy call once, keeping the Manager selector. The plain ServeMux 404 and the
    /// localized router 405 are both covered (#34278).
    @Test func preHandlerRouterMissOnWriteFallsBackOnceToLegacy() async throws {
        var withRaw = APIError(status: 404, message: "not found")
        withRaw.rawBody = Data("404 page not found\n".utf8)
        var plain405 = APIError(status: 405, message: "method not allowed")
        plain405.rawBody = Data("Method Not Allowed".utf8)
        let router405 = APIError(status: 405, message: "This operation is not supported.",
                                 fields: ["error": "This operation is not supported.", "code": "method_not_allowed"])
        let router404 = APIError(status: 404, message: "Not Found",
                                 fields: ["error": "Not Found", "code": "not_found"])
        for (error, method, taskPath, legacyPath) in [
            (withRaw, "PUT", "/api/v1/tasks/t1/spaces/m/p", "/api/v1/todos/t1/spaces/m/p"),
            (router404, "DELETE", "/api/v1/tasks/t1/spaces/m/p", "/api/v1/todos/t1/spaces/m/p"),
            (plain405, "POST", "/api/v1/tasks/accept-verifications", "/api/v1/todos/accept-verifications"),
            (router405, "POST", "/api/v1/tasks/accept-verifications", "/api/v1/todos/accept-verifications"),
            (router405, "PUT", "/api/v1/tasks/t1/seen", "/api/v1/todos/t1/seen"),
        ] {
            let hub = capableHub([write])
            hub.taskRouteManagers = ["work": TaskRouteFeatures([write])]
            hub.taskRouteDefaultManager = "work"
            hub.on(method, taskPath) { _ in throw error }
            if method == "POST" {
                hub.on(method, legacyPath, json: #"{"results":[],"accepted":1,"handled":0,"skipped":0,"failed":0}"#)
            } else if legacyPath.hasSuffix("/seen") {
                hub.on(method, legacyPath, json: #"{"todo":{"id":"t1","title":"Seen"}}"#)
            } else {
                hub.on(method, legacyPath, json: #"{"ok":true}"#)
            }
            let api = hub.client.manager("work")
            if method == "POST" {
                _ = try await api.acceptVerifications(conversation: "main", items: [.init(todoID: "t1", askedAt: nil)])
            } else if legacyPath.hasSuffix("/seen") {
                _ = try await api.setTodoSeen(id: "t1", seen: true)
            } else if method == "PUT" {
                try await api.linkTodoSpace(todoID: "t1", machineID: "m", space: "p")
            } else {
                try await api.unlinkTodoSpace(todoID: "t1", machineID: "m", space: "p")
            }
            #expect(hub.sent(method, taskPath).count == 1)
            let fallback = try #require(hub.sent(method, legacyPath).first)
            #expect(fallback.headers[APIClient.managerHeader] == "work", "\(method) fallback keeps manager")
            #expect(hub.requests.count == 2)
        }
    }

    /// The Task Kernel's pre-handler `409 tasks_contracts_unavailable` gate is safe to retry once; a handler business
    /// 404/405/501 is a real refusal and must never replay the write (#34278).
    @Test func handlerRefusalOnWriteTwinsNeverReplaysLegacy() async throws {
        let contractGate = APIError(status: 409, message: "task contracts unavailable",
                                    fields: ["code": "tasks_contracts_unavailable"])
        let gateHub = capableHub([write])
        gateHub.on("PUT", "/api/v1/tasks/t1/spaces/m/p") { _ in throw contractGate }
        gateHub.on("PUT", "/api/v1/todos/t1/spaces/m/p", json: #"{"ok":true}"#)
        try await gateHub.client.linkTodoSpace(todoID: "t1", machineID: "m", space: "p")
        #expect(gateHub.sent("PUT", "/api/v1/tasks/t1/spaces/m/p").count == 1)
        #expect(gateHub.sent("PUT", "/api/v1/todos/t1/spaces/m/p").count == 1)

        let refusals = [
            APIError(status: 404, message: "todo not found", fields: ["code": "todo_not_found"]),
            APIError(status: 404, message: "todo not found", fields: ["code": "not_found", "error": "todo not found"]),
            APIError(status: 404, message: "space not found", fields: ["code": "not_found", "error": "space not found"]),
            APIError(status: 404, message: "the task is gone", fields: ["code": "not_found", "error": "the task is gone"]),
            APIError(status: 405, message: "todo not found", fields: ["code": "not_found", "error": "todo not found"]),
            APIError(status: 405, message: "accept verifications are disabled",
                     fields: ["code": "method_not_allowed", "error": "accept verifications are disabled"]),
            APIError(status: 405, message: "retry is not allowed in this task state",
                     fields: ["code": "method_not_allowed", "error": "retry is not allowed in this task state"]),
            APIError(status: 501, message: "not implemented", fields: ["code": "not_implemented"]),
        ]
        for error in refusals {
            for kind in ["link", "seen", "accept"] {
                let hub = capableHub([write])
                let method = kind == "accept" ? "POST" : "PUT"
                let taskPath: String
                let legacyPath: String
                switch kind {
                case "link":
                    taskPath = "/api/v1/tasks/t1/spaces/m/p"
                    legacyPath = "/api/v1/todos/t1/spaces/m/p"
                    hub.on(method, taskPath) { _ in throw error }
                    hub.on(method, legacyPath, json: #"{"ok":true}"#)
                case "seen":
                    taskPath = "/api/v1/tasks/t1/seen"
                    legacyPath = "/api/v1/todos/t1/seen"
                    hub.on(method, taskPath) { _ in throw error }
                    hub.on(method, legacyPath, json: #"{"todo":{"id":"t1","title":"Seen"}}"#)
                default:
                    taskPath = "/api/v1/tasks/accept-verifications"
                    legacyPath = "/api/v1/todos/accept-verifications"
                    hub.on(method, taskPath) { _ in throw error }
                    hub.on(method, legacyPath, json: #"{"results":[],"accepted":1,"handled":0,"skipped":0,"failed":0}"#)
                }
                await #expect(throws: APIError.self) {
                    switch kind {
                    case "link":
                        try await hub.client.linkTodoSpace(todoID: "t1", machineID: "m", space: "p")
                    case "seen":
                        _ = try await hub.client.setTodoSeen(id: "t1", seen: true)
                    default:
                        _ = try await hub.client.acceptVerifications(conversation: "main",
                                                                    items: [.init(todoID: "t1", askedAt: nil)])
                    }
                }
                #expect(hub.sent(method, taskPath).count == 1, "\(kind) sends the refusal once to /tasks")
                #expect(hub.sent(method, legacyPath).isEmpty,
                        "\(kind) must not replay a handler refusal on /todos (\(error.status) \(error.code ?? ""))")
            }
        }
    }

    /// Module writes choose the module route only when its capability is advertised.
    @Test func moduleWritesChooseByCapability() async throws {
        let hub = capableHub([personal])
        hub.on("POST", "/api/v1/modules/personal-todos/items", json: #"{"item":{"id":"todo_1","title":"Milk","notes":""}}"#)
        hub.on("POST", "/api/v1/modules/personal-todos/import/reminders", json: #"{"created":1}"#)
        let todo = try await hub.client.createPersonalTodo(title: "Milk", notes: nil)
        #expect(todo.id == "todo_1" && todo.notes == nil)
        let batch = RemindersImport.Batch(items: [.init(externalID: "a", title: "Milk")])
        try await RemindersImport.send(batch, api: hub.client)
        #expect(hub.sent("POST", "/api/v1/modules/personal-todos/items").count == 1)
        #expect(hub.sent("POST", "/api/v1/modules/personal-todos/import/reminders").count == 1)
        #expect(hub.requests.filter { $0.path.hasPrefix("/api/v1/todos") }.isEmpty)

        let old = FakeHub()
        old.on("POST", "/api/v1/todos", json: #"{"todo":{"id":"todo_2","title":"Milk","agents":[]}}"#)
        old.on("POST", "/api/v1/todos/import/reminders", json: #"{"created":1}"#)
        _ = try await old.client.createPersonalTodo(title: "Milk", notes: nil)
        try await RemindersImport.send(batch, api: old.client)
        #expect(old.sent("POST", "/api/v1/todos").count == 1)
        #expect(old.sent("POST", "/api/v1/todos/import/reminders").count == 1)
        #expect(old.requests.filter { $0.path.hasPrefix("/api/v1/modules/personal-todos") }.isEmpty)
    }

    /// Module capability memory: accepted only from a non-empty hello and remembered per hub group.
    @Test func capabilitiesAreRememberedPerGroup() {
        let name = "TaskRouteMigrationTests." + UUID().uuidString
        let d = try! #require(UserDefaults(suiteName: name))
        defer { d.removePersistentDomain(forName: name) }
        TaskRouteCapabilities.remember(hello: ["tasks_write_routes_v1", "module.personal-todos", "other"],
                                       group: "work", in: d)
        #expect(TaskRouteCapabilities.remembered("work", in: d) == ["tasks_write_routes_v1", "module.personal-todos"])
        #expect(TaskRouteCapabilities.remembered("other", in: d).isEmpty)
        // A hello without features says nothing and keeps the remembered answer.
        TaskRouteCapabilities.remember(hello: [], group: "work", in: d)
        #expect(TaskRouteCapabilities.remembered("work", in: d) == ["tasks_write_routes_v1", "module.personal-todos"])
    }

    /// Decision rows name the task's manager on the task route, where the legacy route found it by the to-do id.
    @Test func decisionAnswerNamesTheTasksManager() async throws {
        let hub = capableHub([write])
        hub.taskRouteManagers = ["assistant": TaskRouteFeatures(), "work": TaskRouteFeatures([write])]
        hub.taskRouteDefaultManager = "assistant"
        hub.on("POST", "/api/v1/tasks/t1/accept", json: #"{"ok":true}"#)
        let answers = DecisionAnswers(api: { _ in hub.client }, failed: { _ in }, taken: {})
        let ask = TodoAsk(outcome: "decide", askedAt: round, options: [.init(label: "A"), .init(label: "B")])
        await answers.choose(0, of: ask, todo: "t1", group: "", manager: "work")
        let sent = try #require(hub.sent("POST", "/api/v1/tasks/t1/accept").first)
        #expect(sent.headers[APIClient.managerHeader] == "work")
    }

    private func twoHubModel(_ hub: FakeHub) throws -> (model: AppModel, home: String, work: String) {
        let home = "home-" + UUID().uuidString
        let work = "work-" + UUID().uuidString
        let defaults = UserDefaults(suiteName: "TaskRouteMigrationTests." + UUID().uuidString) ?? .standard
        let model = AppModel(stateFolder: FileManager.default.temporaryDirectory.appending(path: "task-route-multi-" + UUID().uuidString),
                             hubSelectionDefaults: defaults)
        model.linkHooksForTests = (transport: try #require(hub.client.transport), socket: { SyncSocket() })
        model.registry = HubRegistry(hubs: [
            PairedHub(id: "home", config: ServerConfig(url: URL(string: "https://home.invalid")!, token: "t-home"), group: home, hubID: "home"),
            PairedHub(id: "work", config: ServerConfig(url: URL(string: "https://work.invalid")!, token: "t-work"), group: work, hubID: "work"),
        ])
        model.buildLinks()
        return (model, home, work)
    }

    private func singleManagerRoster(writes: Bool) throws -> ManagerRoster {
        try roster([(id: "assistant", write: writes, modules: nil)])
    }

    /// Roster freshness is per hub group, not the selected hub's: with the selected Home hub fresh, a Work hub still
    /// showing its kept snapshot must not accept that stale snapshot's write capability (a Work Manager that lost
    /// `tasks_write_routes_v1` stays on the legacy route instead of hitting `/tasks` and a 409). Switching hubs does
    /// not change either group's answer (#34278).
    @Test func keptRosterOnAnotherHubNeverUsesSelectedHubsFreshness() async throws {
        let hub = FakeHub()
        let (model, home, work) = try twoHubModel(hub)
        defer {
            for link in model.links { link.live.disconnect() }
            UserDefaults.standard.removeObject(forKey: "hubTaskRouteFeatures." + home)
            UserDefaults.standard.removeObject(forKey: "hubTaskRouteFeatures." + work)
        }
        model.selectHub(home)
        model.managerRosters[home] = try singleManagerRoster(writes: true)
        model.managerRosters[work] = try singleManagerRoster(writes: true)
        model.rostersKept = [work]
        // Home's hello advertises writes, Work's Manager has since lost them.
        model.link(home)?.received(HubHello(features: [write]))
        model.link(work)?.received(HubHello(features: []))
        hub.on("POST", "/api/v1/tasks/t1/accept", json: #"{"ok":true}"#)
        hub.on("POST", "/api/v1/todos/t1/accept", json: #"{"ok":true}"#)

        #expect(model.rosterAsked)
        #expect(model.api(home)?.taskWriteRoutes == true)
        #expect(model.api(work)?.taskWriteRoutes == false, "Work's kept roster is not fresh, so its hello governs")
        _ = try await model.api(home)?.acceptTodo("t1", askedAt: round)
        _ = try await model.api(work)?.acceptTodo("t1", askedAt: round)
        #expect(hub.sent("POST", "/api/v1/tasks/t1/accept").count == 1)
        #expect(hub.sent("POST", "/api/v1/todos/t1/accept").count == 1)

        model.selectHub(work)
        #expect(model.api(home)?.taskWriteRoutes == true, "Home's fresh roster stays usable after switching away")
        #expect(model.api(work)?.taskWriteRoutes == false)
        _ = try await model.api(home)?.acceptTodo("t1", askedAt: round)
        _ = try await model.api(work)?.acceptTodo("t1", askedAt: round)
        #expect(hub.sent("POST", "/api/v1/tasks/t1/accept").count == 2)
        #expect(hub.sent("POST", "/api/v1/todos/t1/accept").count == 2)
    }

    /// Roster freshness is per hub group, not the selected hub's: when the selected Home hub has no roster yet, a
    /// fresh roster on the Work hub still gates Work's writes; switching hubs does not change either group's answer
    /// (#34278).
    @Test func freshRosterOnAnotherHubIsUsedWhileSelectedHubHasNone() async throws {
        let hub = FakeHub()
        let (model, home, work) = try twoHubModel(hub)
        defer {
            for link in model.links { link.live.disconnect() }
            UserDefaults.standard.removeObject(forKey: "hubTaskRouteFeatures." + home)
            UserDefaults.standard.removeObject(forKey: "hubTaskRouteFeatures." + work)
        }
        model.selectHub(home)
        model.managerRosters[home] = nil
        model.managerRosters[work] = try singleManagerRoster(writes: true)
        model.rostersKept = []
        model.link(home)?.received(HubHello(features: []))
        model.link(work)?.received(HubHello(features: []))
        hub.on("POST", "/api/v1/tasks/t1/accept", json: #"{"ok":true}"#)
        hub.on("POST", "/api/v1/todos/t1/accept", json: #"{"ok":true}"#)

        #expect(!model.rosterAsked, "the selected Home hub has not answered its roster")
        #expect(model.api(home)?.taskWriteRoutes == false)
        #expect(model.api(work)?.taskWriteRoutes == true, "Work answered its roster in this run, so it governs Work")
        _ = try await model.api(home)?.acceptTodo("t1", askedAt: round)
        _ = try await model.api(work)?.acceptTodo("t1", askedAt: round)
        #expect(hub.sent("POST", "/api/v1/todos/t1/accept").count == 1)
        #expect(hub.sent("POST", "/api/v1/tasks/t1/accept").count == 1)

        model.selectHub(work)
        #expect(model.rosterAsked)
        #expect(model.api(home)?.taskWriteRoutes == false)
        #expect(model.api(work)?.taskWriteRoutes == true)
        _ = try await model.api(home)?.acceptTodo("t1", askedAt: round)
        _ = try await model.api(work)?.acceptTodo("t1", askedAt: round)
        #expect(hub.sent("POST", "/api/v1/todos/t1/accept").count == 2)
        #expect(hub.sent("POST", "/api/v1/tasks/t1/accept").count == 2)
    }

    private func roster(_ managers: [(id: String, write: Bool?, modules: [String]?)]) throws -> ManagerRoster {
        let rows: [[String: Any]] = managers.map { m in
            var row: [String: Any] = ["id": m.id, "name": m.id, "online": true]
            if let write = m.write { row["tasks_write_routes_v1"] = write }
            if let modules = m.modules { row["module_features"] = ["modules"] + modules }
            return row
        }
        let object: [String: Any] = ["managers": rows, "default": managers.first?.id ?? "assistant"]
        let data = try JSONSerialization.data(withJSONObject: object)
        return ManagerRoster(try JSON.decoder.decode(APIClient.ManagerList.self, from: data))
    }

    /// A request targeting a Manager is gated by that Manager's roster capability, not the hub hello aggregate, in
    /// both mismatch directions; an explicit Manager without a roster entry stays legacy (#34278).
    @Test func targetManagerCapabilityOverridesHelloAggregate() async throws {
        // Hello advertises writes and modules, but only the default Manager does.
        let hub = capableHub([write, personal])
        let r = try roster([
            (id: "home", write: true, modules: ["module.personal-todos"]),
            (id: "work", write: false, modules: []),
        ])
        let mapped = r.taskRouteFeatures(hello: TaskRouteFeatures(hub.taskRouteFeatures))
        hub.taskRouteManagers = mapped.managers
        hub.taskRouteDefaultManager = mapped.defaultManager
        hub.on("POST", "/api/v1/tasks/t1/accept", json: #"{"ok":true}"#)
        hub.on("POST", "/api/v1/todos/t1/accept", json: #"{"ok":true}"#)

        _ = try await hub.client.acceptTodo("t1", askedAt: round)
        _ = try await hub.client.manager("home").acceptTodo("t1", askedAt: round)
        _ = try await hub.client.manager("work").acceptTodo("t1", askedAt: round)
        _ = try await hub.client.manager("ghost").acceptTodo("t1", askedAt: round)
        #expect(hub.sent("POST", "/api/v1/tasks/t1/accept").count == 2)
        #expect(hub.sent("POST", "/api/v1/todos/t1/accept").count == 2,
                "work and an unknown manager never send writes to /tasks")
        #expect(hub.client.taskWriteRoutes && hub.client.manager("home").taskWriteRoutes)
        #expect(!hub.client.manager("work").taskWriteRoutes && !hub.client.manager("ghost").taskWriteRoutes)
        #expect(hub.client.personalTodosModule && hub.client.manager("home").personalTodosModule)
        #expect(!hub.client.manager("work").personalTodosModule)

        // Hello advertises nothing, but the non-default Manager advertises writes and modules: its requests use them.
        let oldHello = FakeHub()
        let r2 = try roster([
            (id: "home", write: false, modules: []),
            (id: "work", write: true, modules: ["module.personal-todos"]),
        ])
        let mapped2 = r2.taskRouteFeatures(hello: TaskRouteFeatures(oldHello.taskRouteFeatures))
        oldHello.taskRouteManagers = mapped2.managers
        oldHello.taskRouteDefaultManager = mapped2.defaultManager
        oldHello.on("POST", "/api/v1/tasks/t1/accept", json: #"{"ok":true}"#)
        oldHello.on("POST", "/api/v1/todos/t1/accept", json: #"{"ok":true}"#)
        _ = try await oldHello.client.acceptTodo("t1", askedAt: round)
        _ = try await oldHello.client.manager("work").acceptTodo("t1", askedAt: round)
        #expect(oldHello.sent("POST", "/api/v1/todos/t1/accept").count == 1)
        #expect(oldHello.sent("POST", "/api/v1/tasks/t1/accept").count == 1)
        #expect(oldHello.client.manager("work").personalTodosModule)
        #expect(!oldHello.client.personalTodosModule)
    }

    /// A Manager reconnecting with a changed capability (the roster refreshes) changes the route of its next request:
    /// adding writes moves them to `/tasks`, losing them moves them back to the legacy route.
    @Test func managerReconnectCapabilityChangeUpdatesRouting() async throws {
        let hub = capableHub([write])
        let offline = try roster([(id: "home", write: true, modules: nil), (id: "work", write: false, modules: nil)])
        let mapped = offline.taskRouteFeatures(hello: TaskRouteFeatures(hub.taskRouteFeatures))
        hub.taskRouteManagers = mapped.managers
        hub.taskRouteDefaultManager = mapped.defaultManager
        hub.on("POST", "/api/v1/todos/t1/accept", json: #"{"ok":true}"#)
        hub.on("POST", "/api/v1/tasks/t1/accept", json: #"{"ok":true}"#)
        _ = try await hub.client.manager("work").acceptTodo("t1", askedAt: round)
        #expect(hub.sent("POST", "/api/v1/todos/t1/accept").count == 1)
        #expect(hub.sent("POST", "/api/v1/tasks/t1/accept").isEmpty)

        // It reconnects with Core Task write routes, while the old hello aggregate still says nothing for it.
        let online = try roster([(id: "home", write: true, modules: nil), (id: "work", write: true, modules: nil)])
        let refreshed = online.taskRouteFeatures(hello: TaskRouteFeatures(hub.taskRouteFeatures))
        hub.taskRouteManagers = refreshed.managers
        hub.taskRouteDefaultManager = refreshed.defaultManager
        _ = try await hub.client.manager("work").acceptTodo("t1", askedAt: round)
        #expect(hub.sent("POST", "/api/v1/tasks/t1/accept").count == 1)
        #expect(hub.sent("POST", "/api/v1/todos/t1/accept").count == 1)

        // It reconnects without them again: its next write stays legacy instead of hitting a 409 on /tasks.
        let dropped = try roster([(id: "home", write: true, modules: nil), (id: "work", write: false, modules: nil)])
        let remapped = dropped.taskRouteFeatures(hello: TaskRouteFeatures(hub.taskRouteFeatures))
        hub.taskRouteManagers = remapped.managers
        hub.taskRouteDefaultManager = remapped.defaultManager
        _ = try await hub.client.manager("work").acceptTodo("t1", askedAt: round)
        #expect(hub.sent("POST", "/api/v1/tasks/t1/accept").count == 1)
        #expect(hub.sent("POST", "/api/v1/todos/t1/accept").count == 2)
    }

    /// Switching the target with `manager(_:)` uses that target's capability and preserves the hello default when
    /// switching back.
    @Test func switchingTargetManagerUsesItsOwnCapability() async throws {
        let hub = capableHub([write, personal])
        hub.taskRouteManagers = [
            "home": TaskRouteFeatures([write, personal]),
            "work": TaskRouteFeatures([personal]),
        ]
        hub.taskRouteDefaultManager = "home"
        hub.on("POST", "/api/v1/tasks/t1/accept", json: #"{"ok":true}"#)
        hub.on("POST", "/api/v1/todos/t1/accept", json: #"{"ok":true}"#)
        let base = hub.client
        #expect(base.taskWriteRoutes)
        let work = base.manager("work")
        #expect(!work.taskWriteRoutes)
        _ = try await work.acceptTodo("t1", askedAt: round)
        let back = work.manager(nil)
        #expect(back.taskWriteRoutes)
        _ = try await back.acceptTodo("t1", askedAt: round)
        let home = work.manager("home")
        #expect(home.taskWriteRoutes)
        _ = try await home.acceptTodo("t1", askedAt: round)
        #expect(hub.sent("POST", "/api/v1/todos/t1/accept").count == 1)
        #expect(hub.sent("POST", "/api/v1/tasks/t1/accept").count == 2)
    }
}
