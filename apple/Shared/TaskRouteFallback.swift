import Foundation

/// The task and module routes one Hub connection (or one Manager entry of its roster) advertises (#34278).
nonisolated struct TaskRouteFeatures: Equatable, Sendable {
    var writeRoutes = false
    /// The Task Kernel read routes and contracts (`tasks_contracts_v1`) are available.
    var tasksContracts = false
    var personalTodos = false
    var taskWorkspace = false
    /// The hub reported the module system itself (`"modules"`), so a missing `module.*` flag means the module is
    /// explicitly switched off rather than an older hub that has never heard of modules.
    var modulesSupported = false

    init() {}

    init(_ listed: Set<String>) {
        writeRoutes = listed.contains(TaskRouteCapabilities.writeRoutesFeature)
        tasksContracts = listed.contains(TaskRouteCapabilities.coreReadFeature)
        personalTodos = listed.contains(TaskRouteCapabilities.personalTodosFeature)
        taskWorkspace = listed.contains(TaskRouteCapabilities.taskWorkspaceFeature)
        modulesSupported = listed.contains(TaskRouteCapabilities.modulesMarker)
    }

    /// The hub explicitly reported its module system but not Personal To-dos: the module is off, not an older hub.
    var personalTodosDisabled: Bool { modulesSupported && !personalTodos }

    /// Which personal-todos route a write or read should use. An explicit off state must not fall back to `/todos`.
    var personalTodosRoute: PersonalTodosRoute {
        if personalTodos { return .module }
        if personalTodosDisabled { return .disabled }
        return .legacy
    }
}

nonisolated enum PersonalTodosRoute: Equatable, Sendable {
    case module
    case legacy
    case disabled
}

/// Capabilities a Hub advertises in its authenticated hello that decide the `/api/v1/tasks…` and module routes an
/// Apple client uses (#34278).
nonisolated enum TaskRouteCapabilities {
    static let writeRoutesFeature = "tasks_write_routes_v1"
    static let coreReadFeature = "tasks_contracts_v1"
    static let modulesMarker = "modules"
    static let personalTodosFeature = "module.personal-todos"
    static let taskWorkspaceFeature = "module.task-workspace"

    private static let rememberedKeys: Set<String> = [
        writeRoutesFeature, coreReadFeature, modulesMarker, personalTodosFeature, taskWorkspaceFeature,
    ]

    /// Keeps what `group`'s hub last listed for these features, for clients that read no hello (Intents and
    /// notification actions). A hello without features says nothing and keeps the remembered answer.
    static func remember(hello listed: Set<String>, group: String, in defaults: UserDefaults = .standard) {
        guard !listed.isEmpty else { return }
        defaults.set(listed.intersection(rememberedKeys).sorted(), forKey: key(group))
    }

    static func remembered(_ group: String, in defaults: UserDefaults = .standard) -> Set<String> {
        Set(defaults.stringArray(forKey: key(group)) ?? [])
    }

    /// The hub hello's aggregate features (its default target before a manager roster is read, or an older hub's only
    /// answer).
    static func apply(_ listed: Set<String>, to api: inout APIClient) {
        api.helloTaskRouteFeatures = TaskRouteFeatures(listed)
    }

    /// The capabilities of each Manager in the roster (`GET /api/v1/managers`) and the roster's default Manager; an
    /// explicit target is gated by its own entry instead of the hub hello aggregate.
    static func apply(managers: [String: TaskRouteFeatures], defaultManager: String?, to api: inout APIClient) {
        api.managerTaskRouteFeatures = managers
        api.taskRouteDefaultManager = defaultManager
    }

    private static func key(_ group: String) -> String { "hubTaskRouteFeatures." + group }
}

/// Choosing between the canonical `/api/v1/tasks…` / module route and the legacy `/api/v1/todos…` route (#34278).
///
/// A **write** chooses its prefix before sending, from the target Manager's advertised capability. It is never
/// replayed under the other path after a handler failure (docs/protocol/rolling-upgrade-compatibility.md, "Negotiation
/// rules"): a handler can answer 404/405 for an unknown task or a refused action, and repeating a side-effecting
/// request could apply it twice. A Wave 0 twin write (`twinWrite`) may try the identical legacy call once only when
/// the first answer is provably from before any handler ran: the router's missing-route 404/405 signature or the
/// Task Kernel's pre-handler `409 tasks_contracts_unavailable` gate.
///
/// A **read** may try the canonical route when advertised and fall back to the legacy route only when the Hub answers
/// that the route or Task Kernel contract is missing; it has no side effect.
nonisolated enum TaskRouteFallback {
    static let contractsUnavailable = "tasks_contracts_unavailable"
    /// The Hub reported the module system (`"modules"`) without `module.personal-todos`: the module is off. Its routes
    /// are absent on purpose, so a write must surface the refusal instead of posting to the legacy `/todos` route.
    static let personalTodosDisabledCode = "personal_todos_module_off"

    nonisolated struct PersonalTodosModuleOffError: LocalizedError, Equatable, Sendable {
        var code: String { personalTodosDisabledCode }
        var errorDescription: String? { String(localized: "Personal To-dos is turned off on this server.") }
    }

    nonisolated static func isPersonalTodosModuleOff(_ error: Error) -> Bool {
        if error is PersonalTodosModuleOffError { return true }
        guard let api = error as? APIError else { return false }
        return api.code == personalTodosDisabledCode
    }

    /// Only a provable pre-handler missing-route answer or the Task Kernel's pre-handler contracts gate permits a
    /// read fallback. A handler 404/405/501 or any other status is a real answer and must not be replayed.
    nonisolated static func isUnavailable(_ error: Error) -> Bool {
        guard let api = error as? APIError else { return false }
        if api.status == 409 { return api.code == contractsUnavailable }
        return isPreHandlerRouteMissing(api)
    }

    /// A side-effecting request: pick the path before sending and never retry it under the other path.
    nonisolated static func write<Value>(canonical: Bool, _ task: () async throws -> Value,
                                         legacy: () async throws -> Value) async throws -> Value {
        try await (canonical ? task() : legacy())
    }

    /// The Hub router's standard texts for a missing route or method (localized through `Accept-Language`). A handler
    /// business 404/405 carries a domain code or sentence and must not match.
    private static let routerNotFoundTexts: Set<String> = [
        "404 page not found",
        "Not Found",
        "The requested resource was not found.",
        "找不到请求的内容。", // i18n-ignore: hub router standard 404 body
        "要求された内容が見つかりません。", // i18n-ignore: hub router standard 404 body
    ]

    private static let routerMethodNotAllowedTexts: Set<String> = [
        "Method Not Allowed",
        "This operation is not supported.",
        "当前操作不受支持。", // i18n-ignore: hub router standard 405 body
        "この操作はサポートされていません。", // i18n-ignore: hub router standard 405 body
    ]

    /// Whether `error` is provably the pre-handler missing-route/method answer, not a handler business refusal.
    /// Modern hubs wrap ServeMux's fallback in `apierr` JSON (`not_found` / `method_not_allowed` with the standard
    /// status text); older ones may return the plain ServeMux text. On an N-1 hub `POST /tasks/accept-verifications`
    /// can also hit the method-specific `/tasks/{id}` wildcard and be rejected by ServeMux before any handler runs.
    nonisolated static func isPreHandlerRouteMissing(_ error: Error) -> Bool {
        guard let api = error as? APIError else { return false }
        let code = (api.fields["code"] ?? "").lowercased()
        let text = routerStatusText(api)
        switch api.status {
        case 404:
            if code == "route_not_found" { return true }
            guard code.isEmpty || code == "not_found" else { return false }
            return text.map(routerNotFoundTexts.contains) ?? false
        case 405:
            guard code.isEmpty || code == "method_not_allowed" else { return false }
            return text.map(routerMethodNotAllowedTexts.contains) ?? false
        default:
            return false
        }
    }

    /// The body's own error text, never a caller-localized display override when the raw fields or body are present:
    /// a handler's bare `not_found` with a domain sentence must stay distinguishable from the router's standard text.
    private static func routerStatusText(_ api: APIError) -> String? {
        if let field = api.fields["error"] {
            let text = field.trimmingCharacters(in: .whitespacesAndNewlines)
            if !text.isEmpty { return text }
        }
        if let raw = api.rawBody.flatMap({ String(data: $0, encoding: .utf8) }) {
            let text = raw.trimmingCharacters(in: .whitespacesAndNewlines)
            if !text.isEmpty {
                // The JSON body's `error` field is already in `fields`; a JSON body without one is not the router text.
                return text.hasPrefix("{") ? nil : text
            }
        }
        let message = api.message.trimmingCharacters(in: .whitespacesAndNewlines)
        return message.isEmpty ? nil : message
    }

    /// A side-effecting request on a Wave 0 `/tasks` twin. Capability chooses `/tasks` first; only a provable
    /// pre-handler refusal may try the identical request once under `/todos`: the router's missing-route 404/405
    /// signature, or the Task Kernel's pre-handler `409 tasks_contracts_unavailable` gate. A handler 404/405/501 is a
    /// real refusal and is never replayed (docs/protocol/rolling-upgrade-compatibility.md, "Negotiation rules").
    nonisolated static func twinWrite<Value>(canonical: Bool, _ task: () async throws -> Value,
                                             legacy: () async throws -> Value) async throws -> Value {
        guard canonical else { return try await legacy() }
        do {
            return try await task()
        } catch let error where allowsTwinLegacyRetry(error) {
            return try await legacy()
        }
    }

    private static func allowsTwinLegacyRetry(_ error: Error) -> Bool {
        if isPreHandlerRouteMissing(error) { return true }
        guard let api = error as? APIError else { return false }
        return api.status == 409 && api.code == contractsUnavailable
    }

    /// A personal-todos write: the module route when advertised (one pre-handler N-1 fallback only), the legacy route
    /// only when the hub never advertised modules, and a surfaced refusal when the module is explicitly off.
    nonisolated static func personalWrite<Value>(api: APIClient, module: () async throws -> Value,
                                                 legacy: () async throws -> Value) async throws -> Value {
        switch api.taskRouteFeatures.personalTodosRoute {
        case .module:
            return try await twinWrite(canonical: true, module, legacy: legacy)
        case .disabled:
            throw PersonalTodosModuleOffError()
        case .legacy:
            return try await legacy()
        }
    }

    /// A read-only request: use the canonical route when advertised, with a fallback when it is missing.
    nonisolated static func read<Value>(canonical: Bool, _ task: () async throws -> Value,
                                        legacy: () async throws -> Value) async throws -> Value {
        guard canonical else { return try await legacy() }
        do {
            return try await task()
        } catch let error where isUnavailable(error) {
            return try await legacy()
        }
    }
}
