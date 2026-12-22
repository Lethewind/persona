import Foundation
import XCTest
@testable import PersonaMacKit

final class HubTodoRouteTests: XCTestCase {
    private let modern = ["tasks_contracts_v1", "tasks_write_routes_v1", "modules", "module.personal-todos"]
    private let modulesOnly = ["tasks_contracts_v1", "tasks_write_routes_v1", "modules"]

    private func client(_ features: [String], _ answers: [(Int, String)]) -> (HubClient, MockTransport) {
        let transport = MockTransport(answers)
        let client = HubClient(base: URL(string: "https://hub.example.com")!, token: "t", transport: transport)
        client.noteHello(features: features)
        return (client, transport)
    }

    private func object(_ data: Data) throws -> [String: Any] {
        try XCTUnwrap(JSONSerialization.jsonObject(with: data) as? [String: Any])
    }

    private func plan(_ method: HubMethod, _ path: String, _ features: HubTaskRouteFeatures) throws -> HubRoutePlan {
        var resolved: HubRoutePlan?
        if case let .plan(plan) = HubTodoRoutePolicy.resolve(method, path: path, features: features) {
            resolved = plan
        }
        return try XCTUnwrap(resolved, "expected a route plan for \(method.rawValue) \(path)")
    }

    func testFeaturesClassifyModernLegacyAndExplicitlyDisabledModules() {
        let listed = HubTaskRouteFeatures(features: modern)
        XCTAssertTrue(listed.tasksContracts && listed.taskWriteRoutes)
        XCTAssertEqual(listed.personalTodosRoute, .module)
        XCTAssertEqual(HubTaskRouteFeatures(features: modulesOnly).personalTodosRoute, .disabled)
        XCTAssertEqual(HubTaskRouteFeatures(features: []).personalTodosRoute, .legacy)
    }

    func testHelloContractDecodesAdvertisedFeatures() throws {
        let hello = HubHelloContract.decode(from: Data(#"{"type":"hello","protocol":1,"features":["tasks_contracts_v1","modules"]}"#.utf8))
        XCTAssertEqual(hello?.features, ["tasks_contracts_v1", "modules"])
        let old = HubHelloContract.decode(from: Data(#"{"type":"hello","protocol":1}"#.utf8))
        XCTAssertEqual(old?.features, [])
    }

    func testModernRoutesUseCanonicalPathsWithStrictLegacyFallbacks() throws {
        let features = HubTaskRouteFeatures(features: modern)
        let tasks = try plan(.get, "/api/v1/tasks?limit=20", features)
        XCTAssertEqual(tasks.path, "/api/v1/tasks?limit=20")
        XCTAssertEqual(tasks.responseShape, .none)
        XCTAssertEqual(tasks.fallbackPath, "/api/v1/todos?limit=20")
        XCTAssertEqual(tasks.fallbackResponseShape, .taskList)

        let create = try plan(.post, "/api/v1/tasks", features)
        XCTAssertEqual(create.path, "/api/v1/tasks")
        XCTAssertEqual(create.fallbackPath, "/api/v1/todos")
        XCTAssertEqual(create.fallbackResponseShape, .taskObject)

        let revision = try plan(.get, "/api/v1/tasks/revision", features)
        XCTAssertEqual(revision.fallbackPath, "/api/v1/todos/revision")
        XCTAssertEqual(revision.responseShape, .none)

        let detail = try plan(.patch, "/api/v1/tasks/a%2Fb", features)
        XCTAssertEqual(detail.path, "/api/v1/tasks/a%2Fb")
        XCTAssertEqual(detail.fallbackPath, "/api/v1/todos/a%2Fb")
        XCTAssertEqual(detail.fallbackResponseShape, .taskObject)

        let hotSwap = try plan(.post, "/api/v1/tasks/t1/pipeline/hot-swap", features)
        XCTAssertEqual(hotSwap.path, "/api/v1/tasks/t1/pipeline/hot-swap")
        XCTAssertEqual(hotSwap.fallbackPath, "/api/v1/todos/t1/pipeline/hot-swap")

        let items = try plan(.get, "/api/v1/modules/personal-todos/items", features)
        XCTAssertEqual(items.path, "/api/v1/modules/personal-todos/items")
        XCTAssertEqual(items.fallbackPath, "/api/v1/todos")
        XCTAssertEqual(items.fallbackResponseShape, .personalList)

        let item = try plan(.delete, "/api/v1/modules/personal-todos/items/p1", features)
        XCTAssertEqual(item.path, "/api/v1/modules/personal-todos/items/p1")
        XCTAssertEqual(item.fallbackPath, "/api/v1/todos/p1")
        XCTAssertEqual(item.fallbackResponseShape, .personalObject)

        for path in ["/api/v1/modules/personal-todos/items/p1/someday", "/api/v1/modules/personal-todos/items/p1/restored"] {
            let method: HubMethod = path.hasSuffix("restored") ? .put : .delete
            let write = try plan(method, path, features)
            XCTAssertEqual(write.path, path)
            XCTAssertTrue(write.fallbackPath?.hasPrefix("/api/v1/todos/") == true)
        }
    }

    func testOldHubUsesLegacyTwinDirectlyWithoutRetryPlan() throws {
        let features = HubTaskRouteFeatures(features: [])
        let tasks = try plan(.get, "/api/v1/tasks", features)
        XCTAssertEqual(tasks.path, "/api/v1/todos")
        XCTAssertEqual(tasks.responseShape, .taskList)
        XCTAssertNil(tasks.fallbackPath)

        let items = try plan(.get, "/api/v1/modules/personal-todos/items", features)
        XCTAssertEqual(items.path, "/api/v1/todos")
        XCTAssertEqual(items.responseShape, .personalList)
        XCTAssertNil(items.fallbackPath)

        let hotSwap = try plan(.post, "/api/v1/tasks/t1/pipeline/hot-swap", features)
        XCTAssertEqual(hotSwap.path, "/api/v1/todos/t1/pipeline/hot-swap")
        XCTAssertNil(hotSwap.fallbackPath)

        // Tasks contracts alone do not advertise write routes.
        let readOnly = HubTaskRouteFeatures(features: ["tasks_contracts_v1", "modules"])
        XCTAssertEqual(try plan(.get, "/api/v1/tasks", readOnly).path, "/api/v1/tasks")
        XCTAssertEqual(try plan(.post, "/api/v1/tasks/t1/pipeline/hot-swap", readOnly).path,
                       "/api/v1/todos/t1/pipeline/hot-swap")
    }

    func testModernCallsSendCanonicalRoutesBodiesAndManagerHeader() async throws {
        let (client, transport) = client(modern, [
            (200, #"{"tasks":[{"id":"t1"}],"counts":{"open":1}}"#),
            (200, #"{"items":[{"id":"p1"}]}"#),
            (200, #"{"item":{"id":"p1","title":"Done"}}"#),
            (200, "{}"),
        ])
        let tasks = try await client.get("/api/v1/tasks", manager: "work")
        XCTAssertEqual((try object(tasks)["tasks"] as? [[String: Any]])?.first?["id"] as? String, "t1")
        _ = try await client.post("/api/v1/modules/personal-todos/items", json: ["title": "Milk"], manager: "work")
        _ = try await client.call(.patch, "/api/v1/modules/personal-todos/items/p1",
                                  body: Data(#"{"done":true}"#.utf8), manager: "personal")
        _ = try await client.post("/api/v1/tasks/t1/pipeline/hot-swap", json: ["role": "@reviewer"], manager: "work")

        XCTAssertEqual(transport.requests.map { $0.url?.path }, [
            "/api/v1/tasks",
            "/api/v1/modules/personal-todos/items",
            "/api/v1/modules/personal-todos/items/p1",
            "/api/v1/tasks/t1/pipeline/hot-swap",
        ])
        XCTAssertEqual(transport.requests.map { $0.value(forHTTPHeaderField: "X-Persona-Manager") },
                       ["work", "work", "personal", "work"])
        XCTAssertEqual(transport.requests.map(\.httpMethod), ["GET", "POST", "PATCH", "POST"])
        XCTAssertEqual(try object(XCTUnwrap(transport.requests[3].httpBody))["role"] as? String, "@reviewer")
    }

    func testLegacyRepliesConvertToCanonicalRecordKeys() async throws {
        let (client, transport) = client([], [
            (200, #"{"todos":[{"id":"t1"}],"counts":{"open":1}}"#),
            (200, #"{"todos":[{"id":"p1"}]}"#),
            (200, #"{"todo":{"id":"t1","title":"Task"}}"#),
            (200, #"{"todo":{"id":"p1","title":"Personal"}}"#),
        ])
        let tasks = try object(try await client.get("/api/v1/tasks"))
        XCTAssertNotNil(tasks["tasks"])
        XCTAssertNil(tasks["todos"])
        XCTAssertEqual((tasks["tasks"] as? [[String: Any]])?.first?["id"] as? String, "t1")

        let items = try object(try await client.get("/api/v1/modules/personal-todos/items"))
        XCTAssertNotNil(items["items"])
        XCTAssertNil(items["todos"])

        let task = try object(try await client.call(.patch, "/api/v1/tasks/t1", body: Data("{}".utf8)))
        XCTAssertEqual((task["task"] as? [String: Any])?["title"] as? String, "Task")
        XCTAssertNil(task["todo"])

        let item = try object(try await client.call(.patch, "/api/v1/modules/personal-todos/items/p1", body: Data("{}".utf8)))
        XCTAssertEqual((item["item"] as? [String: Any])?["title"] as? String, "Personal")
        XCTAssertNil(item["todo"])

        XCTAssertEqual(transport.requests.map { $0.url?.path }, [
            "/api/v1/todos", "/api/v1/todos", "/api/v1/todos/t1", "/api/v1/todos/p1",
        ])
    }

    func testPreHandlerMissingRouteFallsBackOnceButHandlerRefusalsDoNotReplay() async throws {
        // Plain router 404: falls back and converts the legacy list.
        let (plain, plainTransport) = client(modern, [
            (404, "404 page not found\n"),
            (200, #"{"todos":[{"id":"t1"}]}"#),
        ])
        let data = try await plain.get("/api/v1/tasks")
        XCTAssertEqual((try object(data)["tasks"] as? [[String: Any]])?.first?["id"] as? String, "t1")
        XCTAssertEqual(plainTransport.requests.map { $0.url?.path }, ["/api/v1/tasks", "/api/v1/todos"])

        // Localized router 404 with the router's code: one retry.
        let (localized, localizedTransport) = client(modern, [
            (404, #"{"code":"not_found","error":"找不到请求的内容。"}"#),
            (200, #"{"todos":[]}"#),
        ])
        _ = try await localized.get("/api/v1/tasks")
        XCTAssertEqual(localizedTransport.requests.map { $0.url?.path }, ["/api/v1/tasks", "/api/v1/todos"])

        // Task Kernel pre-handler contracts gate on a twin write: one retry.
        let (gate, gateTransport) = client(modern, [
            (409, #"{"code":"tasks_contracts_unavailable","error":"unavailable"}"#),
            (200, #"{"todo":{"id":"p1","title":"Milk"}}"#),
        ])
        let gateReply = try object(try await gate.post("/api/v1/modules/personal-todos/items", json: ["title": "Milk"]))
        XCTAssertEqual((gateReply["item"] as? [String: Any])?["id"] as? String, "p1")
        XCTAssertEqual(gateTransport.requests.map { $0.url?.path },
                       ["/api/v1/modules/personal-todos/items", "/api/v1/todos"])

        // Plain router 405 on hot-swap: one retry on the legacy twin.
        let (method, methodTransport) = client(modern, [
            (405, "Method Not Allowed"),
            (200, "{}"),
        ])
        _ = try await method.post("/api/v1/tasks/t1/pipeline/hot-swap", json: ["role": "@reviewer"])
        XCTAssertEqual(methodTransport.requests.map { $0.url?.path },
                       ["/api/v1/tasks/t1/pipeline/hot-swap", "/api/v1/todos/t1/pipeline/hot-swap"])

        // Handler refusals and 501s are real answers: no replay.
        let refusals: [(Int, String, String)] = [
            (404, #"{"code":"task_not_found","error":"missing"}"#, "task_not_found"),
            (404, #"{"code":"not_found","error":"space not found"}"#, "not_found"),
            (405, #"{"code":"method_not_allowed","error":"retry is not allowed"}"#, "method_not_allowed"),
            (501, #"{"code":"not_implemented","error":"not implemented"}"#, "not_implemented"),
        ]
        for (status, body, code) in refusals {
            let (refused, transport) = client(modern, [(status, body), (200, "{}")])
            do {
                _ = try await refused.post("/api/v1/tasks/t1/pipeline/hot-swap", json: ["role": "@reviewer"])
                XCTFail("handler refusal \(status) succeeded")
            } catch let error as HubError {
                XCTAssertEqual(error.code, code)
            }
            XCTAssertEqual(transport.requests.count, 1, "\(status) \(body) must not replay")
        }
    }

    func testModuleOffReturnsEmptyListAndRefusesEveryWriteWithoutLegacyCall() async throws {
        let (client, transport) = client(modulesOnly, [])
        let list = try object(try await client.get("/api/v1/modules/personal-todos/items"))
        XCTAssertEqual((list["items"] as? [Any])?.count, 0)
        XCTAssertTrue(transport.requests.isEmpty)

        for (method, path) in [
            (HubMethod.get, "/api/v1/modules/personal-todos/items/p1"),
            (.post, "/api/v1/modules/personal-todos/items"),
            (.patch, "/api/v1/modules/personal-todos/items/p1"),
            (.delete, "/api/v1/modules/personal-todos/items/p1"),
            (.put, "/api/v1/modules/personal-todos/items/p1/someday"),
            (.delete, "/api/v1/modules/personal-todos/items/p1/someday"),
            (.put, "/api/v1/modules/personal-todos/items/p1/restored"),
            (.post, "/api/v1/modules/personal-todos/import/reminders"),
        ] {
            do {
                _ = try await client.call(method, path, body: Data("{}".utf8))
                XCTFail("\(method.rawValue) \(path) succeeded with the module off")
            } catch let error as HubError {
                XCTAssertEqual(error, .personalTodosModuleOff)
                XCTAssertEqual(error.code, "personal_todos_module_off")
            }
        }
        XCTAssertTrue(transport.requests.isEmpty, "an explicitly off module never falls back to /api/v1/todos")
    }

    func testSocketHelloDrivesRouteSelectionAndLossRestoresLegacyDefault() async throws {
        let transport = MockTransport([(200, #"{"tasks":[]}"#)])
        let client = HubClient(base: URL(string: "https://hub.example.com")!, token: "t", transport: transport)
        let socket = HubSocket(client: client, pin: nil)
        XCTAssertEqual(client.taskRouteFeatures.personalTodosRoute, .legacy)

        socket.handleIncomingText(#"{"type":"hello","protocol":1,"features":["tasks_contracts_v1","modules","module.personal-todos"]}"#)
        XCTAssertEqual(client.taskRouteFeatures.personalTodosRoute, .module)
        _ = try await client.get("/api/v1/tasks")
        XCTAssertEqual(transport.requests.last?.url?.path, "/api/v1/tasks")

        socket.connectionLost()
        XCTAssertEqual(client.taskRouteFeatures, HubTaskRouteFeatures())
        XCTAssertEqual(client.taskRouteFeatures.personalTodosRoute, .legacy)
        transport.answers.append((200, #"{"todos":[]}"#))
        _ = try await client.get("/api/v1/tasks")
        XCTAssertEqual(transport.requests.last?.url?.path, "/api/v1/todos")
    }
}
