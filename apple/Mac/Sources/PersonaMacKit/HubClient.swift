import Foundation
import PersonaNavigationSchedules
import PersonaWire

/// What a hub call came to when it did not succeed, in the terms the screens show.
public enum HubError: Error, Equatable, Sendable {
    case badPath
    case unreachable(String)
    case pinMismatch
    case unauthorized
    case http(status: Int, code: String?, message: String?)
    case badResponse
    /// The hub reported its module system without `module.personal-todos`: the personal module is switched off.
    case personalTodosModuleOff

    /// A short stable code the screens map to localized text (`Error.<code>` in the strings).
    public var code: String {
        switch self {
        case .badPath: return "bad_path"
        case .unreachable: return "unreachable"
        case .pinMismatch: return "pin_mismatch"
        case .unauthorized: return "unauthorized"
        case let .http(_, code, _): return code ?? "http"
        case .badResponse: return "bad_response"
        case .personalTodosModuleOff: return HubTodoRoutePolicy.personalTodosDisabledCode
        }
    }

    /// Non-nil when the Hub rejected a request with HTTP 409 `app_too_old` or `hub_too_old`.
    public var incompatibility: HubIncompatibility? {
        guard case let .http(status: 409, code: code, message: message) = self,
              let reason = HubIncompatibility.Reason(code: code) else {
            return nil
        }
        return HubIncompatibility(reason: reason, message: message)
    }
}

public enum HubMethod: String, Sendable {
    case get = "GET", post = "POST", put = "PUT", patch = "PATCH", delete = "DELETE"
}

/// Sends requests to one hub with one credential. Paths are checked here, the one place a screen's request reaches the
/// network: only `/api/v1/…`, no dot segments, no scheme or host of their own. The body and the answer are JSON.
public protocol HubTransporting: AnyObject {
    func send(_ request: URLRequest) async throws -> (Data, HTTPURLResponse)
}

public final class URLSessionTransport: HubTransporting {
    private let delegate: PinnedSessionDelegate
    private let session: URLSession

    public init(pinSet: SPKIPinSet?, pinnedOrigin: URL? = nil) {
        let delegate = PinnedSessionDelegate(pinSet: pinSet, pinnedOrigin: pinnedOrigin)
        let config = URLSessionConfiguration.ephemeral
        config.timeoutIntervalForRequest = 30; config.waitsForConnectivity = false
        self.delegate = delegate
        self.session = URLSession(configuration: config, delegate: delegate, delegateQueue: nil)
    }

    public convenience init(pin: HubPin?) { self.init(pinSet: pin.map { SPKIPinSet(primary: $0.spki) }, pinnedOrigin: nil) }

    deinit { session.finishTasksAndInvalidate() }

    public func updatePinSet(_ newPinSet: SPKIPinSet?) {
        guard delegate.pinSet != newPinSet else { return }
        delegate.updatePinSet(newPinSet)
        session.reset {}
    }

    public func send(_ request: URLRequest) async throws -> (Data, HTTPURLResponse) {
        do {
            let (data, response) = try await session.data(for: request)
            guard let http = response as? HTTPURLResponse else { throw HubError.badResponse }
            return (data, http)
        } catch let error as URLError where error.code == .cancelled || error.code == .serverCertificateUntrusted
                    || error.code == .secureConnectionFailed {
            throw HubError.pinMismatch
        } catch let error as URLError {
            throw HubError.unreachable(error.code.rawValue.description)
        }
    }
}

public final class HubClient {
    public let base: URL
    public private(set) var token: String
    public let transport: HubTransporting
    public var language: String
    public let identity: HubClientIdentity
    /// Invoked whenever a Hub HTTP call returns 409 `app_too_old` or `hub_too_old`.
    public var onIncompatibility: ((HubIncompatibility) -> Void)?
    /// Capabilities from the authenticated `hello`; absent features mean an older Hub's legacy routes.
    public private(set) var taskRouteFeatures = HubTaskRouteFeatures()
    /// Managers named by the last hello/roster are not needed here; each call may name its own `X-Persona-Manager`.
    public func noteHello(features: [String]) {
        taskRouteFeatures = HubTaskRouteFeatures(features: features)
    }

    public init(
        base: URL,
        token: String,
        transport: HubTransporting,
        language: String = Locale.preferredLanguages.first ?? "en",
        identity: HubClientIdentity = .current
    ) {
        self.base = base
        self.token = token
        self.transport = transport
        self.language = language
        self.identity = identity
    }

    public convenience init(account: HubAccount, identity: HubClientIdentity = .current) {
        self.init(base: account.url, token: account.token,
                  transport: URLSessionTransport(pinSet: account.pinSet, pinnedOrigin: account.url), identity: identity)
    }

    public func replaceToken(_ token: String) { self.token = token }

    /// Whether a screen may ask for this path.
    /// A scheme (`://`) and dot segments are refused in the path itself, before `?`; a query value may hold a link
    /// (a knowledge search for `https://…`). A backslash or a fragment is refused anywhere.
    public static func isAllowed(_ path: String) -> Bool {
        guard path.hasPrefix("/api/v1/"), !path.contains("\\"), !path.contains("#") else { return false }
        let pathOnly = path.split(separator: "?", maxSplits: 1).first.map(String.init) ?? path
        guard !pathOnly.contains("://") else { return false }
        let segments = pathOnly.split(separator: "/", omittingEmptySubsequences: false)
        return !segments.contains { $0 == "." || $0 == ".." || $0.lowercased().hasPrefix("%2e") }
    }

    /// A new id for one send's `client_msg_id` / `client_id` (`hub.clientID`). Every call is new: the hub and the
    /// node take a repeated id as a retry of the same send for ten minutes and deliver it once.
    public static func newClientID() -> String { UUID().uuidString.lowercased() }

    /// Text percent-encoded as one query value (`hub.query`): only unreserved characters stay, so `&`, `=`, `+`, `#`
    /// and spaces in what the user typed cannot change the request.
    public static func queryValue(_ text: String) -> String {
        let unreserved = CharacterSet(charactersIn: "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~")
        return text.addingPercentEncoding(withAllowedCharacters: unreserved) ?? ""
    }

    public func url(for path: String) throws -> URL {
        guard Self.isAllowed(path) else { throw HubError.badPath }
        var root = base.absoluteString
        while root.hasSuffix("/") { root.removeLast() }
        guard let url = URL(string: root + path) else { throw HubError.badPath }
        return url
    }

    public func request(_ method: HubMethod, _ path: String, body: Data? = nil, manager: String? = nil) throws -> URLRequest {
        var req = URLRequest(url: try url(for: path))
        req.httpMethod = method.rawValue
        req.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization")
        req.setValue("application/json", forHTTPHeaderField: "Accept")
        req.setValue(language, forHTTPHeaderField: "Accept-Language")
        if let manager, !manager.isEmpty {
            req.setValue(manager, forHTTPHeaderField: "X-Persona-Manager")
        }
        identity.applyHeaders(to: &req)
        if let body {
            req.httpBody = body
            req.setValue("application/json", forHTTPHeaderField: "Content-Type")
        }
        return req
    }

    /// The answer's JSON, or an empty object for a 204. Canonical task and personal-todos paths are resolved here:
    /// capability chooses the route before sending, and only a provable pre-handler refusal tries the legacy twin.
    public func call(_ method: HubMethod, _ path: String, body: Data? = nil, manager: String? = nil) async throws -> Data {
        switch HubTodoRoutePolicy.resolve(method, path: path, features: taskRouteFeatures) {
        case let .reply(data):
            return data
        case let .failure(error):
            throw error
        case let .plan(plan):
            do {
                let data = try await call(try request(method, plan.path, body: body, manager: manager))
                return HubTodoRoutePolicy.convert(data, shape: plan.responseShape)
            } catch let error as HubError {
                guard let fallbackPath = plan.fallbackPath, HubTodoRoutePolicy.allowsTwinRetry(error) else {
                    throw error
                }
                let data = try await call(try request(method, fallbackPath, body: body, manager: manager))
                let converted = HubTodoRoutePolicy.convert(data, shape: plan.fallbackResponseShape)
                return converted
            }
        }
    }

    private func call(_ request: URLRequest) async throws -> Data {
        let (data, http) = try await transport.send(request)
        switch http.statusCode {
        case 200..<300:
            return data.isEmpty ? Data("{}".utf8) : data
        case 401:
            throw HubError.unauthorized
        default:
            let object = (try? JSONSerialization.jsonObject(with: data)) as? [String: Any]
            let rawText = String(data: data, encoding: .utf8)?.trimmingCharacters(in: .whitespacesAndNewlines)
            let plainText = (object == nil && rawText?.isEmpty == false) ? rawText : nil
            let error = HubError.http(status: http.statusCode, code: object?["code"] as? String,
                                      message: (object?["error"] as? String) ?? plainText)
            if let incompatibility = error.incompatibility {
                onIncompatibility?(incompatibility)
            }
            throw error
        }
    }

    public func get(_ path: String, manager: String? = nil) async throws -> Data { try await call(.get, path, manager: manager) }

    public func sidebarOmissions() async throws -> [String] {
        let data = try await get("/api/v1/navigation")
        let preferences = try JSON.decoder.decode(NavigationPreferences.self, from: data)
        return preferences.sidebarOmitted?.map(\.rawValue) ?? []
    }

    public func placements(_ patch: UIPlacementPatch? = nil, hello: UIPlacementHello? = nil,
                           privateManager: UIPlacementManagerID? = nil) async throws -> Data {
        do {
            let body = try patch.map { try JSON.encoder.encode($0) }
            let query = hello?.publicView.map { "?view=\($0)" } ?? ""
            let path = try privateManager.map(UIPlacementHello.privatePath) ?? (UIPlacementHello.path + query)
            return try await call(patch == nil ? .get : .patch, path, body: body)
        } catch let HubError.http(status, code, _) {
            throw UIPlacementReader.HTTPFailure(status: status, code: code)
        }
    }

    public func savedPrompts(for manager: UIPlacementManagerID) async throws -> [SavedPrompt] {
        var request = try request(.get, SavedPromptPlacement.libraryPath)
        request.setValue(manager.rawValue, forHTTPHeaderField: "X-Persona-Manager")
        let data = try await call(request)
        return try JSON.decoder.decode(SavedPromptPlacement.Library.self, from: data).prompts
    }

    public func post(_ path: String, json: [String: Any], manager: String? = nil) async throws -> Data {
        try await call(.post, path, body: try JSONSerialization.data(withJSONObject: json), manager: manager)
    }

    /// The event socket's address: `ws(s)://…/api/v1/ws?features=…&client_protocol=…&min_hub_protocol=…&app_build=…`.
    /// It carries no credential: the device token is a long-lived secret, and an address ends up in logs that a header
    /// does not. Internal, so the authorized `socketRequest` is the only way to open the socket.
    func socketURL(features: [String]) -> URL? {
        guard var comps = URLComponents(url: base, resolvingAgainstBaseURL: false) else { return nil }
        comps.scheme = comps.scheme == "https" ? "wss" : "ws"
        var path = comps.path
        while path.hasSuffix("/") { path.removeLast() }
        comps.path = path + "/api/v1/ws"
        var queryItems: [URLQueryItem] = []
        if !features.isEmpty {
            queryItems.append(URLQueryItem(name: "features", value: features.joined(separator: ",")))
        }
        queryItems.append(contentsOf: identity.socketQueryItems)
        comps.queryItems = queryItems
        return comps.url
    }

    /// The event socket's opening request: `socketURL` with the token in `Authorization`, as the iOS app opens the same
    /// socket and as every REST call here sends it (docs/protocol/protocol.md "Authentication"). The web's
    /// `persona-auth.` subprotocol exists because a browser cannot set that header on a WebSocket; every hub reads the
    /// header, while one older than the subprotocol would refuse a socket that only offered it.
    public func socketRequest(features: [String]) -> URLRequest? {
        guard let url = socketURL(features: features) else { return nil }
        var req = URLRequest(url: url)
        req.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization")
        req.setValue(language, forHTTPHeaderField: "Accept-Language")
        identity.applyHeaders(to: &req)
        return req
    }
}
