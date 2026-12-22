import Foundation
@testable import Persona

/// A hub in memory for unit tests: canned JSON by "METHOD path", every request recorded. Hand its `transport` to an
/// `APIClient` (`FakeHub.client`); a view model built with that client runs its real requests and decoding.
final class FakeHub: @unchecked Sendable {
    /// Model-test handlers capture actor-owned fixtures. Preserve that contract
    /// across the asynchronous, Sendable API transport boundary.
    typealias Route = @MainActor (LocalRequest) throws -> Data
    typealias AsyncRoute = @MainActor (LocalRequest) async throws -> Data

    private let lock = NSLock()
    private var routes: [String: Route] = [:]
    private var asyncRoutes: [String: AsyncRoute] = [:]
    private(set) var requests: [LocalRequest] = []
    /// The address its client says it is at: two hubs (two groups) are told apart by it.
    let url: URL

    init(url: String = "https://fake.invalid") {
        self.url = URL(string: url)!
    }

    /// Answers `method path` with `json` (an object or array literal, as the hub would send it).
    func on(_ method: String, _ path: String, json: String) {
        lock.withLock { routes["\(method) \(path)"] = { _ in Data(json.utf8) } }
    }

    /// Answers with what `make` returns for the request (to look at the body, or to fail).
    func on(_ method: String, _ path: String, _ make: @escaping Route) {
        lock.withLock { routes["\(method) \(path)"] = make }
    }

    /// Answers after awaiting a controllable asynchronous route (for cancellation and progress tests).
    func onAsync(_ method: String, _ path: String, _ make: @escaping AsyncRoute) {
        lock.withLock { asyncRoutes["\(method) \(path)"] = make }
    }

    /// Task/module route capabilities this fake hub advertises in its hello, deciding canonical versus legacy routes.
    var taskRouteFeatures: Set<String> = []
    /// Per-manager route capabilities from the hub's roster (`GET /api/v1/managers`), by Manager id; when set they
    /// gate per-target routes instead of the hello aggregate.
    var taskRouteManagers: [String: TaskRouteFeatures] = [:]
    var taskRouteDefaultManager: String?

    var client: APIClient {
        var c = APIClient(config: ServerConfig(url: url, token: "t"))
        TaskRouteCapabilities.apply(taskRouteFeatures, to: &c)
        if !taskRouteManagers.isEmpty {
            TaskRouteCapabilities.apply(managers: taskRouteManagers, defaultManager: taskRouteDefaultManager, to: &c)
        }
        c.transport = { [self] req in try await self.answer(req) }
        return c
    }

    func sent(_ method: String, _ path: String) -> [LocalRequest] {
        lock.withLock { requests.filter { $0.method == method && $0.path == path } }
    }

    @MainActor private func answer(_ req: LocalRequest) async throws -> Data {
        let (route, asyncRoute) = lock.withLock { () -> (Route?, AsyncRoute?) in
            requests.append(req)
            return (routes["\(req.method) \(req.path)"], asyncRoutes["\(req.method) \(req.path)"])
        }
        if let asyncRoute { return try await asyncRoute(req) }
        guard let route else {
            // The hub's router answers an undeclared route with its standard pre-handler 404 text and no domain code.
            let error = "The requested resource was not found."
            throw APIError(status: 404, message: error, rawBody: Data(error.utf8), requestPath: req.path)
        }
        return try route(req)
    }
}
