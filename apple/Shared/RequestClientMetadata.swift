import Foundation
import os

/// Bounded diagnostic attribution, not authentication or a device identity. Only fixed platform/surface names
/// and the public app version are sent: no bundle ids, accounts, host names or installation identifiers.
nonisolated struct RequestClientMetadata: Equatable, Sendable {
    enum Platform: String, Sendable {
        case iOS = "ios", macOS = "macos", watchOS = "watchos", visionOS = "visionos", other

        static var current: Self {
            #if os(watchOS)
            .watchOS
            #elseif os(visionOS)
            .visionOS
            #elseif os(iOS)
            .iOS
            #else
            .other
            #endif
        }
    }

    enum Surface: String, Sendable {
        case app, widget, intent, systemExtension = "extension"

        static func detect(isExtension: Bool, extensionPoint: String?) -> Self {
            if extensionPoint == "com.apple.widgetkit-extension" { return .widget }
            return isExtension ? .systemExtension : .app
        }
    }

    static let headerName = "X-Persona-Client"
    static let clientProtocolHeader = "X-Persona-Client-Protocol"
    static let minHubProtocolHeader = "X-Persona-Min-Hub-Protocol"
    static let appBuildHeader = "X-Persona-App-Build"
    /// The protocol level this client implements.
    static let clientProtocol = 2
    /// The oldest Hub protocol this client works with (kept at 1 for N-1 Hub compatibility).
    static let minHubProtocol = 1
    static let current = RequestClientMetadata()
    let value: String
    let clientProtocol: Int
    let minHubProtocol: Int
    let appBuild: Int?
    var headers: [String: String] {
        var out = [
            Self.headerName: value,
            LegacyNames.clientHeader: value,
            Self.clientProtocolHeader: String(clientProtocol),
            Self.minHubProtocolHeader: String(minHubProtocol),
        ]
        if let appBuild, appBuild > 0 {
            out[Self.appBuildHeader] = String(appBuild)
        }
        return out
    }
    /// The header's two halves ("ios-app", "1.2.3+4"), as the hub reads them: what `client_hello` says, so that the hub
    /// can match this app's requests to the connection that declared a capability (docs/protocol/protocol.md "MCP elicitation").
    var platform: String { String(value.prefix { $0 != "/" }) }
    var version: String { value.firstIndex(of: "/").map { String(value[value.index(after: $0)...]) } ?? "" }

    init(platform: Platform = .current, surface: Surface? = nil, version: String? = nil, appBuild: Int? = nil,
         clientProtocol: Int = Self.clientProtocol, minHubProtocol: Int = Self.minHubProtocol) {
        let bundle = Bundle.main
        let extensions = bundle.object(forInfoDictionaryKey: "NSExtension") as? [String: Any]
        let detected = Surface.detect(isExtension: extensions != nil || bundle.bundleURL.pathExtension == "appex",
                                      extensionPoint: extensions?["NSExtensionPointIdentifier"] as? String)
        let caller = platform.rawValue + "-" + (surface ?? detected).rawValue
        let publicVersion = version ?? Self.version(in: bundle)
        // A slash belongs only between caller and version. Sanitize before constructing any HTTP header.
        let token = publicVersion.utf8.prefix(96).map { byte -> UInt8 in
            switch byte {
            case 65...90, 97...122, 48...57, 46, 95, 43, 45: byte
            default: 45
            }
        }
        value = caller + "/" + (token.isEmpty ? "unknown" : String(decoding: token, as: UTF8.self))
        self.clientProtocol = max(1, clientProtocol)
        self.minHubProtocol = max(1, minHubProtocol)
        let resolvedBuild = appBuild ?? (version != nil ? Self.parsedBuild(from: publicVersion) : Self.numericBuild(in: bundle))
        self.appBuild = resolvedBuild.flatMap { $0 > 0 ? $0 : nil }
    }

    func apply(to request: inout URLRequest) {
        for (name, value) in headers {
            request.setValue(value, forHTTPHeaderField: name)
        }
        if appBuild == nil {
            request.setValue(nil, forHTTPHeaderField: Self.appBuildHeader)
        }
        if let trace = Self.traceparent?() {
            request.setValue(trace, forHTTPHeaderField: Self.traceparentHeader)
        }
    }

    static let traceparentHeader = "traceparent"

    /// The W3C `traceparent` of the trace the app is in, when it is in one (`SDKTelemetry`, #35649): a request to the
    /// hub continues it (docs/server/server.md "Operations", its Trace context). Set while the Sentry SDK runs; nil otherwise, in the
    /// extensions and on the watch.
    static var traceparent: (@Sendable () -> String?)? {
        get { traceparentSource.withLock { $0.read } }
        set { traceparentSource.withLock { $0.read = newValue } }
    }

    /// The closure lives in a struct and is never the lock's whole state (#36196, as `HubRedirects.Observer`, #12624):
    /// a bare function type there came back from every `withLock`, reads included, wrapped in two more thunks, so each
    /// request to the hub made the next call deeper until it overflowed a thread's stack.
    nonisolated private struct TraceparentSource: Sendable {
        var read: (@Sendable () -> String?)?
    }

    private static let traceparentSource = OSAllocatedUnfairLock(initialState: TraceparentSource())

    private static func version(in bundle: Bundle) -> String {
        let release = bundle.object(forInfoDictionaryKey: "CFBundleShortVersionString") as? String ?? "unknown"
        guard let build = bundle.object(forInfoDictionaryKey: "CFBundleVersion") as? String, !build.isEmpty else { return release }
        return release + "+" + build
    }

    private static func numericBuild(in bundle: Bundle) -> Int? {
        guard let raw = bundle.object(forInfoDictionaryKey: "CFBundleVersion") as? String else { return nil }
        return Int(raw.trimmingCharacters(in: .whitespacesAndNewlines))
    }

    private static func parsedBuild(from version: String) -> Int? {
        guard let plus = version.lastIndex(of: "+") else { return nil }
        let suffix = version[version.index(after: plus)...].trimmingCharacters(in: .whitespacesAndNewlines)
        return Int(suffix)
    }
}
