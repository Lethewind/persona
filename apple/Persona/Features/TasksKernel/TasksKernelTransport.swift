#if os(iOS)
import CryptoKit
import Foundation
import PersonaWire
import TasksKernel

/// Identifies the active Hub, credential, and manager scope for a TasksKernel UI session.
/// Whenever this key changes, the page resets its stores and builds a fresh transport and clients.
nonisolated struct TasksKernelScopeKey: Equatable, Hashable, Sendable {
    let group: String
    let hubURL: String
    let tokenFingerprint: String
    let scope: TaskScope

    init(group: String, config: ServerConfig, scope: TaskScope) {
        self.group = group
        self.hubURL = config.url.absoluteString
        let digest = SHA256.hash(data: Data(config.token.utf8))
        self.tokenFingerprint = digest.prefix(8).map { String(format: "%02x", $0) }.joined()
        self.scope = scope
    }

    init(group: String, hubURL: String, tokenFingerprint: String, scope: TaskScope) {
        self.group = group
        self.hubURL = hubURL
        self.tokenFingerprint = tokenFingerprint
        self.scope = scope
    }
}

/// Thin `TaskTransport` adapter backed by the app's current Hub `APIClient` credentials and routing.
/// Passes `X-Persona-Manager`, `If-None-Match`, `X-Persona-Op-Id`, and all request headers from
/// `TasksKernel` / `PersonalTodos` through unchanged (fleet reads omit `X-Persona-Manager`).
nonisolated enum TasksKernelTransportAdapter {
    typealias RawSend = @Sendable (URLRequest) async throws -> (Data, URLResponse)

    static func make(
        api: APIClient,
        rawSend: RawSend? = nil
    ) -> TaskTransport {
        let baseConfig = api.config
        let session = api.session
        let requestRoute = api.requestRoute
        let clientMetadata = api.clientMetadata
        let language = LanguageStore.shared.launched

        return TaskTransport(baseURL: baseConfig.url) { incoming in
            try Task.checkCancellation()
            let config = (try await requestRoute?()) ?? baseConfig
            try Task.checkCancellation()

            var request = Self.prepareRequest(
                incoming,
                config: config,
                clientMetadata: clientMetadata,
                acceptLanguage: language
            )

            // Preserve X-Persona-Manager exactly as supplied by TasksKernel / PersonalTodos.
            let sender: RawSend = rawSend ?? { req in
                try await config.session(for: req, otherwise: session)
                    .data(for: req, delegate: config.spkiPin != nil ? HubOriginRedirects.strict : HubRedirects.shared)
            }
            if request.timeoutInterval <= 0 {
                request.timeoutInterval = 30
            }
            let (data, response) = try await sender(request)
            try Task.checkCancellation()
            try CloudflareAccessError.check(response, body: data, access: config.access)
            guard let http = response as? HTTPURLResponse else {
                throw TaskRequestError.invalidResponse
            }
            return (data, http)
        }
    }

    /// Rewrites origin for the active route/tunnel and attaches Hub credentials + diagnostics
    /// while leaving `X-Persona-Manager` and all caller headers untouched.
    static func prepareRequest(
        _ incoming: URLRequest,
        config: ServerConfig,
        clientMetadata: RequestClientMetadata = .current,
        acceptLanguage: String = LanguageStore.shared.launched
    ) -> URLRequest {
        var request = incoming
        if let currentURL = incoming.url,
           let rewritten = Self.rewrittenURL(currentURL, to: config.url) {
            request.url = HubTransport.resolve(rewritten, hub: config.url)
        }
        config.authorize(&request)
        if request.value(forHTTPHeaderField: "Accept-Language") == nil {
            request.setValue(acceptLanguage, forHTTPHeaderField: "Accept-Language")
        }
        clientMetadata.apply(to: &request)
        if request.value(forHTTPHeaderField: "X-Client-Request-Id") == nil {
            request.setValue(String(UUID().uuidString.prefix(8)).lowercased(), forHTTPHeaderField: "X-Client-Request-Id")
        }
        return request
    }

    /// Rebinds scheme/host/port/base-path to `targetBase` when the Hub route changes (e.g. tunnel switch),
    /// preserving `/api/v1/...` suffix and percent-encoded query.
    static func rewrittenURL(_ incoming: URL, to targetBase: URL) -> URL? {
        guard var incomingComps = URLComponents(url: incoming, resolvingAgainstBaseURL: false),
              let targetComps = URLComponents(url: targetBase, resolvingAgainstBaseURL: false) else {
            return incoming
        }
        incomingComps.scheme = targetComps.scheme
        incomingComps.host = targetComps.host
        incomingComps.port = targetComps.port
        if let range = incomingComps.percentEncodedPath.range(of: "/api/v1/") {
            let suffix = String(incomingComps.percentEncodedPath[range.lowerBound...])
            let basePrefix = targetComps.percentEncodedPath.replacingOccurrences(of: "/+$", with: "", options: .regularExpression)
            incomingComps.percentEncodedPath = basePrefix + suffix
        }
        return incomingComps.url
    }
}
#endif
