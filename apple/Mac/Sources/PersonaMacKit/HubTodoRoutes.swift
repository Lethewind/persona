import Foundation

/// Which personal-todos route a Mac hub call uses, from the features in the hub's authenticated `hello` (#34278).
public enum HubPersonalTodosRoute: Equatable, Sendable {
    case module
    case legacy
    case disabled
}

/// The task and module capabilities a Mac hub connection advertised in its authenticated `hello` (#34278).
/// A missing `module.personal-todos` with the module system (`modules`) present means the module is switched off,
/// not that the hub predates modules.
public struct HubTaskRouteFeatures: Equatable, Sendable {
    public var tasksContracts: Bool
    public var taskWriteRoutes: Bool
    public var modulesSupported: Bool
    public var personalTodos: Bool

    public init(features: [String] = []) {
        let listed = Set(features)
        tasksContracts = listed.contains("tasks_contracts_v1")
        taskWriteRoutes = listed.contains("tasks_write_routes_v1")
        modulesSupported = listed.contains("modules")
        personalTodos = listed.contains("module.personal-todos")
    }

    public var personalTodosRoute: HubPersonalTodosRoute {
        if personalTodos { return .module }
        if modulesSupported { return .disabled }
        return .legacy
    }
}

enum HubResponseShape: Equatable {
    case none
    case taskList
    case taskObject
    case personalList
    case personalObject
}

struct HubRoutePlan: Equatable {
    let path: String
    let responseShape: HubResponseShape
    let fallbackPath: String?
    let fallbackResponseShape: HubResponseShape
}

enum HubRouteResolution: Equatable {
    case plan(HubRoutePlan)
    case reply(Data)
    case failure(HubError)
}

/// Resolves the canonical task and personal-todos routes at the native request boundary (#34278). Screens ask the
/// canonical route; this decides whether to reach it, the legacy `/api/v1/todos…` twin (an older hub or a provable
/// pre-handler missing-route refusal), or, when the module is explicitly off, an empty list or a surfaced refusal.
enum HubTodoRoutePolicy {
    static let contractsUnavailable = "tasks_contracts_unavailable"
    static let personalTodosDisabledCode = "personal_todos_module_off"
    private static let legacyTodos = "/api/v1/todos"
    private static let legacyTaskList = "/api/v1/todos"
    private static let personalItems = "/api/v1/modules/personal-todos/items"
    private static let taskList = "/api/v1/tasks"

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

    static func resolve(_ method: HubMethod, path: String, features: HubTaskRouteFeatures) -> HubRouteResolution {
        let (pathOnly, query) = split(path)
        let segments = pathOnly.split(separator: "/", omittingEmptySubsequences: false).map(String.init)
        func withQuery(_ value: String) -> String { value + query }

        if pathOnly == taskList {
            switch method {
            case .get:
                return taskRead(canonical: withQuery(taskList), legacy: withQuery(legacyTaskList),
                                legacyShape: .taskList, features: features)
            case .post:
                return taskWrite(canonical: withQuery(taskList), legacy: withQuery(legacyTaskList),
                                 legacyShape: .taskObject, features: features)
            default:
                return .plan(HubRoutePlan(path: withQuery(pathOnly), responseShape: .none,
                                          fallbackPath: nil, fallbackResponseShape: .none))
            }
        }

        if segments.count == 5, segments[0].isEmpty, segments[1] == "api", segments[2] == "v1", segments[3] == "tasks" {
            let id = segments[4]
            if id == "revision" {
                guard method == .get else { return direct(pathOnly, query: query) }
                return taskRead(canonical: withQuery(pathOnly), legacy: withQuery(legacyTodos + "/revision"),
                                legacyShape: .none, features: features)
            }
            switch method {
            case .get:
                return taskRead(canonical: withQuery(pathOnly), legacy: withQuery(legacyTodos + "/" + id),
                                legacyShape: .taskObject, features: features)
            case .patch, .delete:
                return taskWrite(canonical: withQuery(pathOnly), legacy: withQuery(legacyTodos + "/" + id),
                                 legacyShape: .taskObject, features: features)
            default:
                return direct(pathOnly, query: query)
            }
        }

        if segments.count == 7, segments[0].isEmpty, segments[1] == "api", segments[2] == "v1",
           segments[3] == "tasks", segments[5] == "pipeline", segments[6] == "hot-swap" {
            let id = segments[4]
            guard method == .post else { return direct(pathOnly, query: query) }
            return taskWrite(canonical: withQuery(pathOnly),
                             legacy: withQuery(legacyTodos + "/" + id + "/pipeline/hot-swap"),
                             legacyShape: .none, features: features)
        }

        if pathOnly == personalItems {
            switch method {
            case .get:
                return personalRead(canonical: withQuery(pathOnly), legacy: withQuery(legacyTodos),
                                    legacyShape: .personalList, readsList: true, features: features)
            case .post:
                return personalWrite(canonical: withQuery(pathOnly), legacy: withQuery(legacyTodos),
                                     legacyShape: .personalObject, features: features)
            default:
                return direct(pathOnly, query: query)
            }
        }

        if segments.count == 7, segments[0].isEmpty, segments[1] == "api", segments[2] == "v1",
           segments[3] == "modules", segments[4] == "personal-todos", segments[5] == "items" {
            let id = segments[6]
            let legacy = legacyTodos + "/" + id
            switch method {
            case .get:
                return personalRead(canonical: withQuery(pathOnly), legacy: withQuery(legacy),
                                    legacyShape: .personalObject, readsList: false, features: features)
            case .patch, .delete:
                return personalWrite(canonical: withQuery(pathOnly), legacy: withQuery(legacy),
                                     legacyShape: .personalObject, features: features)
            default:
                return direct(pathOnly, query: query)
            }
        }

        if segments.count == 8, segments[0].isEmpty, segments[1] == "api", segments[2] == "v1",
           segments[3] == "modules", segments[4] == "personal-todos", segments[5] == "items" {
            let id = segments[6]
            let tail = segments[7]
            if tail == "someday", method == .put || method == .delete {
                let legacy = legacyTodos + "/" + id + "/someday"
                return personalWrite(canonical: withQuery(pathOnly), legacy: withQuery(legacy),
                                     legacyShape: .personalObject, features: features)
            }
            if tail == "restored", method == .put {
                let legacy = legacyTodos + "/" + id + "/restored"
                return personalWrite(canonical: withQuery(pathOnly), legacy: withQuery(legacy),
                                     legacyShape: .personalObject, features: features)
            }
        }

        if pathOnly == "/api/v1/modules/personal-todos/import/reminders", method == .post {
            let legacy = legacyTodos + "/import/reminders"
            return personalWrite(canonical: withQuery(pathOnly), legacy: withQuery(legacy),
                                 legacyShape: .none, features: features)
        }

        return direct(pathOnly, query: query)
    }

    private static func direct(_ path: String, query: String) -> HubRouteResolution {
        .plan(HubRoutePlan(path: path + query, responseShape: .none, fallbackPath: nil, fallbackResponseShape: .none))
    }

    private static func taskRead(canonical: String, legacy: String, legacyShape: HubResponseShape,
                                 features: HubTaskRouteFeatures) -> HubRouteResolution {
        if features.tasksContracts {
            return .plan(HubRoutePlan(path: canonical, responseShape: .none,
                                      fallbackPath: legacy, fallbackResponseShape: legacyShape))
        }
        return .plan(HubRoutePlan(path: legacy, responseShape: legacyShape,
                                  fallbackPath: nil, fallbackResponseShape: .none))
    }

    private static func taskWrite(canonical: String, legacy: String, legacyShape: HubResponseShape,
                                  features: HubTaskRouteFeatures) -> HubRouteResolution {
        if features.taskWriteRoutes {
            return .plan(HubRoutePlan(path: canonical, responseShape: .none,
                                      fallbackPath: legacy, fallbackResponseShape: legacyShape))
        }
        return .plan(HubRoutePlan(path: legacy, responseShape: legacyShape,
                                  fallbackPath: nil, fallbackResponseShape: .none))
    }

    private static func personalRead(canonical: String, legacy: String, legacyShape: HubResponseShape,
                                     readsList: Bool, features: HubTaskRouteFeatures) -> HubRouteResolution {
        switch features.personalTodosRoute {
        case .module:
            return .plan(HubRoutePlan(path: canonical, responseShape: .none,
                                      fallbackPath: legacy, fallbackResponseShape: legacyShape))
        case .legacy:
            return .plan(HubRoutePlan(path: legacy, responseShape: legacyShape,
                                      fallbackPath: nil, fallbackResponseShape: .none))
        case .disabled:
            if readsList { return .reply(Data("{\"items\":[]}".utf8)) }
            return .failure(.personalTodosModuleOff)
        }
    }

    private static func personalWrite(canonical: String, legacy: String, legacyShape: HubResponseShape,
                                      features: HubTaskRouteFeatures) -> HubRouteResolution {
        switch features.personalTodosRoute {
        case .module:
            return .plan(HubRoutePlan(path: canonical, responseShape: .none,
                                      fallbackPath: legacy, fallbackResponseShape: legacyShape))
        case .legacy:
            return .plan(HubRoutePlan(path: legacy, responseShape: legacyShape,
                                      fallbackPath: nil, fallbackResponseShape: .none))
        case .disabled:
            return .failure(.personalTodosModuleOff)
        }
    }

    /// Whether a failed canonical call was refused before any handler ran: the Task Kernel's contracts gate or the
    /// router's standard missing-route/method text. A handler's business 404/405/501 is never replayed.
    static func allowsTwinRetry(_ error: HubError) -> Bool {
        guard case let .http(status, code, message) = error else { return false }
        if status == 409 { return code == contractsUnavailable }
        let normalized = code?.lowercased()
        let text = message?.trimmingCharacters(in: .whitespacesAndNewlines)
        switch status {
        case 404:
            if normalized == "route_not_found" { return true }
            guard normalized == nil || normalized == "" || normalized == "not_found" else { return false }
            return text.map(routerNotFoundTexts.contains) ?? false
        case 405:
            guard normalized == nil || normalized == "" || normalized == "method_not_allowed" else { return false }
            return text.map(routerMethodNotAllowedTexts.contains) ?? false
        default:
            return false
        }
    }

    /// Rewrites a legacy `/todos` reply into the canonical record key the screen reads (`todos` -> `tasks`/`items`,
    /// `todo` -> `task`/`item`) only when it came from the legacy twin.
    static func convert(_ data: Data, shape: HubResponseShape) -> Data {
        let keys: (from: String, to: String)
        switch shape {
        case .none: return data
        case .taskList: keys = ("todos", "tasks")
        case .taskObject: keys = ("todo", "task")
        case .personalList: keys = ("todos", "items")
        case .personalObject: keys = ("todo", "item")
        }
        guard let root = (try? JSONSerialization.jsonObject(with: data)) as? [String: Any],
              root[keys.to] == nil, let value = root[keys.from] else { return data }
        var converted = root
        converted.removeValue(forKey: keys.from)
        converted[keys.to] = value
        return (try? JSONSerialization.data(withJSONObject: converted, options: [.sortedKeys])) ?? data
    }

    private static func split(_ path: String) -> (path: String, query: String) {
        guard let index = path.firstIndex(of: "?") else { return (path, "") }
        return (String(path[..<index]), String(path[index...]))
    }
}
