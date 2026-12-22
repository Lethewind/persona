import Foundation

/// Bounded client metadata and protocol contract sent on HTTP requests, WebSocket upgrades and `client_hello`.
/// Only fixed platform names, public app versions and numeric protocol declarations are sent — never device IDs,
/// host names, credentials or account details.
public struct HubClientIdentity: Equatable, Sendable {
    public static let defaultPlatform = "macos-app"
    public static let defaultClientProtocol = 2
    /// Keep at 1 so this Mac app stays compatible with N-1 Hubs during rolling upgrades.
    public static let defaultMinHubProtocol = 1

    public let platform: String
    public let shortVersion: String
    public let build: String
    public let appBuild: Int
    public let clientProtocol: Int
    public let minHubProtocol: Int
    public let osName: String
    public let osVersion: String

    public static let current = HubClientIdentity(bundle: .main)

    public init(
        platform: String = defaultPlatform,
        shortVersion: String,
        build: String = "",
        appBuild: Int? = nil,
        clientProtocol: Int = defaultClientProtocol,
        minHubProtocol: Int = defaultMinHubProtocol,
        osName: String = "macOS",
        osVersion: String = Self.currentOSVersion()
    ) {
        self.platform = Self.sanitize(platform, fallback: Self.defaultPlatform)
        self.shortVersion = Self.sanitize(shortVersion, fallback: "0.0.0")
        let trimmedBuild = build.trimmingCharacters(in: .whitespacesAndNewlines)
        self.build = trimmedBuild.isEmpty ? "" : Self.sanitize(trimmedBuild, fallback: "")
        if let appBuild {
            self.appBuild = max(0, appBuild)
        } else {
            self.appBuild = Self.parseBuildNumber(self.build)
        }
        self.clientProtocol = max(1, clientProtocol)
        self.minHubProtocol = max(1, minHubProtocol)
        self.osName = osName.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ? "macOS" : osName
        self.osVersion = osVersion.trimmingCharacters(in: .whitespacesAndNewlines)
    }

    public init(
        bundle: Bundle,
        clientProtocol: Int = defaultClientProtocol,
        minHubProtocol: Int = defaultMinHubProtocol,
        osVersion: String = Self.currentOSVersion()
    ) {
        let info = bundle.infoDictionary ?? [:]
        let release = info["CFBundleShortVersionString"] as? String ?? "0.0.0"
        let build = info["CFBundleVersion"] as? String ?? ""
        self.init(
            platform: Self.defaultPlatform,
            shortVersion: release,
            build: build,
            clientProtocol: clientProtocol,
            minHubProtocol: minHubProtocol,
            osName: "macOS",
            osVersion: osVersion
        )
    }

    /// The version half of `X-Persona-Client` (`"1.4.0+52"` when build is present, else `"1.4.0"`),
    /// matching what `client_hello.version` sends so the Hub can match REST requests to the live socket
    /// and extract both `version` and `build` in `hub.client_apps`.
    public var headerVersion: String {
        let raw = build.isEmpty ? shortVersion : "\(shortVersion)+\(build)"
        return Self.sanitize(raw, fallback: "0.0.0")
    }

    /// Value for `X-Persona-Client`, e.g. `"macos-app/1.4.0+52"`.
    public var clientHeaderValue: String {
        "\(platform)/\(headerVersion)"
    }

    /// Version shown to people in upgrade guidance (e.g. `"1.4.0 (52)"`, `"1.4.0"`, or empty if unversioned dev build).
    public var displayVersion: String {
        guard shortVersion != "0.0.0" else {
            return appBuild > 0 ? "\(appBuild)" : ""
        }
        if !build.isEmpty && build != shortVersion {
            return "\(shortVersion) (\(build))"
        }
        return shortVersion
    }

    /// Headers attached to every Hub HTTP request and WebSocket upgrade.
    public var admissionHeaders: [(String, String)] {
        [
            ("X-Persona-Client", clientHeaderValue),
            ("X-Persona-Client-Protocol", "\(clientProtocol)"),
            ("X-Persona-Min-Hub-Protocol", "\(minHubProtocol)"),
            ("X-Persona-App-Build", "\(appBuild)"),
        ]
    }

    /// Numeric admission query items for `/api/v1/ws`, matching the Hub's `declaredClient` fallback.
    public var socketQueryItems: [URLQueryItem] {
        [
            URLQueryItem(name: "client_protocol", value: "\(clientProtocol)"),
            URLQueryItem(name: "min_hub_protocol", value: "\(minHubProtocol)"),
            URLQueryItem(name: "app_build", value: "\(appBuild)"),
        ]
    }

    /// Applies the client metadata and protocol admission headers to an outgoing HTTP or WS `URLRequest`.
    public func applyHeaders(to request: inout URLRequest) {
        for (name, value) in admissionHeaders {
            request.setValue(value, forHTTPHeaderField: name)
        }
    }

    /// Encodes the `client_hello` WebSocket frame sent immediately after admission passes.
    public func clientHelloFrame(language: String, features: [String]) -> String? {
        var os: [String: Any] = ["name": osName]
        if !osVersion.isEmpty { os["version"] = osVersion }
        let payload: [String: Any] = [
            "type": "client_hello",
            "platform": platform,
            "version": headerVersion,
            "client_protocol": clientProtocol,
            "min_hub_protocol": minHubProtocol,
            "locale": Self.canonicalLocale(for: language),
            "os": os,
            "features": features,
        ]
        guard let data = try? JSONSerialization.data(withJSONObject: payload, options: [.sortedKeys]) else {
            return nil
        }
        return String(decoding: data, as: UTF8.self)
    }

    /// Maps an `Accept-Language` / `Locale.preferredLanguages` tag to one of the Hub's supported locales (`en`, `zh-Hans`, `ja`).
    public static func canonicalLocale(for language: String) -> String {
        let lower = language.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        if lower.hasPrefix("zh") { return "zh-Hans" }
        if lower.hasPrefix("ja") { return "ja" }
        return "en"
    }

    public static func currentOSVersion() -> String {
        let v = ProcessInfo.processInfo.operatingSystemVersion
        return v.patchVersion == 0
            ? "\(v.majorVersion).\(v.minorVersion)"
            : "\(v.majorVersion).\(v.minorVersion).\(v.patchVersion)"
    }

    static func parseBuildNumber(_ raw: String) -> Int {
        guard !raw.isEmpty, raw.allSatisfy(\.isASCII), raw.allSatisfy(\.isNumber),
              let number = Int(raw), number > 0 else {
            return 0
        }
        return number
    }

    static func sanitize(_ raw: String, fallback: String) -> String {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return fallback }
        let bytes = trimmed.utf8.prefix(96).map { byte -> UInt8 in
            switch byte {
            case 65...90, 97...122, 48...57, 46, 95, 43, 45: return byte
            default: return 45
            }
        }
        let cleaned = String(decoding: bytes, as: UTF8.self)
        return cleaned.isEmpty ? fallback : cleaned
    }
}

/// Compatibility fields decoded from the Hub's first `hello` WebSocket frame.
/// Every field is optional so N-1 and older Hubs that omit `min_client_protocol` or other newer keys decode cleanly.
public struct HubHelloContract: Equatable, Sendable {
    public let serverVersion: String?
    public let build: Int64?
    public let protocolVersion: Int?
    public let minClientProtocol: Int?
    public let minAppBuild: Int?
    public let fp: String?
    public let fpNext: String?
    /// Feature flags the Hub advertises in its hello; empty for older Hubs.
    public let features: [String]

    public init(
        serverVersion: String? = nil,
        build: Int64? = nil,
        protocolVersion: Int? = nil,
        minClientProtocol: Int? = nil,
        minAppBuild: Int? = nil,
        fp: String? = nil,
        fpNext: String? = nil,
        features: [String] = []
    ) {
        self.serverVersion = serverVersion
        self.build = build
        self.protocolVersion = protocolVersion
        self.minClientProtocol = minClientProtocol
        self.minAppBuild = minAppBuild
        self.fp = fp
        self.fpNext = fpNext
        self.features = features
    }

    public static func decode(from data: Data) -> HubHelloContract? {
        guard let object = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
              (object["type"] as? String) == "hello" else {
            return nil
        }
        func nonEmpty(_ key: String) -> String? {
            (object[key] as? String).flatMap { $0.isEmpty ? nil : $0 }
        }
        return HubHelloContract(
            serverVersion: nonEmpty("server_version"),
            build: Self.int64Value(object["build"]),
            protocolVersion: Self.intValue(object["protocol"]),
            minClientProtocol: Self.intValue(object["min_client_protocol"]),
            minAppBuild: Self.intValue(object["min_app_build"]),
            fp: nonEmpty("fp"),
            fpNext: nonEmpty("fp_next"),
            features: (object["features"] as? [String]) ?? []
        )
    }

    private static func intValue(_ raw: Any?) -> Int? {
        if let n = raw as? Int { return n }
        if let n = raw as? NSNumber, CFGetTypeID(n) != CFBooleanGetTypeID() { return n.intValue }
        return nil
    }

    private static func int64Value(_ raw: Any?) -> Int64? {
        if let n = raw as? Int64 { return n }
        if let n = raw as? Int { return Int64(n) }
        if let n = raw as? NSNumber, CFGetTypeID(n) != CFBooleanGetTypeID() { return n.int64Value }
        return nil
    }
}

/// Why the Hub and this Mac app cannot talk to each other until one side is updated.
public struct HubIncompatibility: Equatable, Sendable {
    public enum Reason: String, Equatable, Sendable {
        case appTooOld = "app_too_old"
        case hubTooOld = "hub_too_old"

        public init?(code: String?) {
            guard let code else { return nil }
            self.init(rawValue: code)
        }
    }

    public let reason: Reason
    public let message: String?
    public let hello: HubHelloContract?

    public init(reason: Reason, message: String? = nil, hello: HubHelloContract? = nil) {
        self.reason = reason
        let trimmed = message?.trimmingCharacters(in: .whitespacesAndNewlines)
        self.message = (trimmed?.isEmpty == false) ? trimmed : nil
        self.hello = hello
    }

    /// Merges a later server rejection error (which carries localized `message`) with an earlier diagnostic `hello`.
    public func merged(with next: HubIncompatibility) -> HubIncompatibility {
        HubIncompatibility(
            reason: next.reason,
            message: next.message ?? self.message,
            hello: next.hello ?? self.hello
        )
    }
}

/// Pure compatibility evaluator mirroring the Hub's `HubPolicy.CheckClient`.
public enum HubCompatibility {
    /// Returns `nil` when compatible, or a `HubIncompatibility` explaining which side needs an update.
    ///
    /// Rules:
    /// 1. If `min_client_protocol > 0` and `identity.clientProtocol < min_client_protocol` -> `.appTooOld`.
    /// 2. If `min_app_build > 0` and `identity.appBuild < min_app_build` -> `.appTooOld`.
    /// 3. If `(hello.protocolVersion ?? 0) < identity.minHubProtocol` -> `.hubTooOld`.
    /// 4. Otherwise compatible (`nil`). N-1 Hubs sending `protocol: 1` without `min_client_protocol` are compatible.
    public static func evaluate(hello: HubHelloContract, identity: HubClientIdentity) -> HubIncompatibility? {
        if let minClient = hello.minClientProtocol, minClient > 0, identity.clientProtocol < minClient {
            return HubIncompatibility(reason: .appTooOld, hello: hello)
        }
        if let minBuild = hello.minAppBuild, minBuild > 0, identity.appBuild < minBuild {
            return HubIncompatibility(reason: .appTooOld, hello: hello)
        }
        if (hello.protocolVersion ?? 0) < identity.minHubProtocol {
            return HubIncompatibility(reason: .hubTooOld, hello: hello)
        }
        return nil
    }
}

/// Pure presentation descriptor for the Mac upgrade guide (main window, sidebar status and menu bar).
public struct HubCompatibilityGuide: Equatable, Sendable {
    public let reason: HubIncompatibility.Reason
    public let symbolName: String
    public let menuSymbolName: String
    public let titleKey: String
    public let bodyKey: String
    public let primaryActionKey: String
    public let primaryWebPath: String
    public let sidebarStatusKey: String
    public let menuHeaderKey: String
    public let serverMessage: String?
    public let appVersion: String
    public let hubVersion: String

    public init(incompatibility: HubIncompatibility, identity: HubClientIdentity = .current) {
        self.reason = incompatibility.reason
        self.serverMessage = incompatibility.message
        self.appVersion = identity.displayVersion
        self.hubVersion = incompatibility.hello?.serverVersion ?? ""
        switch incompatibility.reason {
        case .appTooOld:
            self.symbolName = "arrow.down.app.fill"
            self.menuSymbolName = "arrow.down.app"
            self.titleKey = "Compat.AppTooOld.Title"
            self.bodyKey = "Compat.AppTooOld.Body"
            self.primaryActionKey = "Compat.AppTooOld.OpenWeb"
            self.primaryWebPath = "/"
            self.sidebarStatusKey = "Link.AppTooOld"
            self.menuHeaderKey = "Compat.Menu.AppTooOld"
        case .hubTooOld:
            self.symbolName = "arrow.triangle.2.circlepath.circle.fill"
            self.menuSymbolName = "exclamationmark.triangle"
            self.titleKey = "Compat.HubTooOld.Title"
            self.bodyKey = "Compat.HubTooOld.Body"
            self.primaryActionKey = "Compat.HubTooOld.OpenSettings"
            self.primaryWebPath = "/settings"
            self.sidebarStatusKey = "Link.HubTooOld"
            self.menuHeaderKey = "Compat.Menu.HubTooOld"
        }
    }
}
