import Darwin
import Foundation
import PersonaWire

/// A `persona://pair` link as the hub prints it (docs/protocol/protocol.md, "Temporary pairing"): the compatible URL, the
/// temporary token and, from a hub with TLS, its id, the certificate's SPKI pin(s), its TLS port and up to two HTTPS candidates.
public struct PairLink: Equatable, Sendable {
    public var url: URL
    public var token: String
    public var hubID: String?
    public var pin: HubPin?
    public var pinNext: HubPin?
    public var tlsPort: Int?
    public var alternatives: [URL]
    public var via: [URL]

    public var pinSet: SPKIPinSet? {
        pin.map { SPKIPinSet(primary: $0.spki, next: pinNext?.spki) }
    }

    public enum Failure: Error, Equatable, Sendable {
        case notAPairLink
        case missingURL
        case missingToken
        case badURL
        case badPin

        /// The `Error.<code>` string key the screens show.
        public var code: String {
            switch self {
            case .notAPairLink: return "not_a_pair_link"
            case .missingURL: return "missing_url"
            case .missingToken: return "missing_token"
            case .badURL: return "bad_url"
            case .badPin: return "bad_pin"
            }
        }
    }

    public init(url: URL, token: String, hubID: String? = nil, pin: HubPin? = nil, pinNext: HubPin? = nil,
                tlsPort: Int? = nil, alternatives: [URL] = [], via: [URL] = []) {
        self.url = url
        self.token = token
        self.hubID = hubID
        self.pin = pin
        self.pinNext = (pin != nil && pinNext != pin) ? pinNext : nil
        self.tlsPort = tlsPort
        self.alternatives = alternatives
        self.via = via
    }

    /// Reads a pasted or opened link. Whitespace around it (a copy from a terminal) is ignored.
    public static func parse(_ text: String) -> Result<PairLink, Failure> {
        let trimmed = text.trimmingCharacters(in: .whitespacesAndNewlines)
        guard let comps = URLComponents(string: trimmed), comps.scheme?.lowercased() == "persona",
              comps.host?.lowercased() == "pair", comps.path.isEmpty || comps.path == "/" else { return .failure(.notAPairLink) }
        let items = comps.queryItems ?? []
        func first(_ name: String) -> String? {
            items.first { $0.name == name }?.value.flatMap { $0.isEmpty ? nil : $0 }
        }
        func all(_ name: String) -> [String] { items.filter { $0.name == name }.compactMap(\.value) }
        guard let rawURL = first("url") else { return .failure(.missingURL) }
        guard let hub = webURL(rawURL) else { return .failure(.badURL) }
        guard let token = first("token") else { return .failure(.missingToken) }
        var pin: HubPin?
        if let fp = first("fp") {
            guard let parsed = HubPin(base64URL: fp) else { return .failure(.badPin) }
            pin = parsed
        }
        var pinNext: HubPin?
        if let fpNext = first("fp_next") {
            guard let parsed = HubPin(base64URL: fpNext) else { return .failure(.badPin) }
            if let pin, parsed != pin { pinNext = parsed }
        }
        let tls = first("tls").flatMap(Int.init).flatMap { (1...65535).contains($0) ? $0 : nil }
        let alternatives = all("alt").compactMap(webURL).filter { $0.scheme == "https" }
        let via = all("via").compactMap(webURL).filter { $0.scheme == "https" }
        return .success(PairLink(url: hub, token: token, hubID: first("hub"), pin: pin, pinNext: pinNext, tlsPort: tls,
                                 alternatives: Array(alternatives.prefix(2)), via: Array(via.prefix(4))))
    }

    /// Where to try the token exchange, in order. With a pin only HTTPS addresses are tried, so the temporary token never
    /// crosses plain HTTP to a hub that offers TLS: the alternatives, then the compatible URL's host on the TLS port. Without
    /// one (a hub with TLS off) only the compatible URL is tried.
    public var candidates: [URL] {
        guard pin != nil else { return [url] }
        var out = alternatives
        if url.scheme == "https" { out.append(url) }
        if let tlsPort, var comps = URLComponents(url: url, resolvingAgainstBaseURL: false) {
            comps.scheme = "https"
            comps.port = tlsPort
            if let tlsURL = comps.url { out.append(tlsURL) }
        }
        var seen = Set<String>()
        return out.filter { seen.insert($0.absoluteString).inserted }
    }

    /// Returns the self-signed `pinSet` only for candidate URLs targeting the hub's own TLS listener (IP literals,
    /// `tlsPort`, or the unproxied primary URL). Reverse-proxy `alt` URLs return `nil` so system CA trust applies.
    public func pinSet(for candidate: URL) -> SPKIPinSet? {
        guard let pinSet, candidate.scheme?.lowercased() == "https" else { return nil }
        if Self.isIPLiteral(candidate) { return pinSet }
        if let tlsPort {
            return (candidate.port ?? 443) == tlsPort ? pinSet : nil
        }
        return candidate == url && alternatives.isEmpty && via.isEmpty ? pinSet : nil
    }

    private static func isIPLiteral(_ url: URL) -> Bool {
        guard var host = url.host?.lowercased(), !host.isEmpty else { return false }
        if host.hasPrefix("["), host.hasSuffix("]") { host = String(host.dropFirst().dropLast()) }
        if let pct = host.firstIndex(of: "%") { host = String(host[..<pct]) }
        var v4 = in_addr()
        if inet_pton(AF_INET, host, &v4) == 1 { return true }
        var v6 = in6_addr()
        return host.contains(":") && inet_pton(AF_INET6, host, &v6) == 1
    }

    private static func webURL(_ raw: String) -> URL? {
        guard var comps = URLComponents(string: raw), let scheme = comps.scheme?.lowercased(), scheme == "http" || scheme == "https",
              let host = comps.host, !host.isEmpty, comps.user == nil, comps.password == nil, comps.fragment == nil else { return nil }
        comps.scheme = scheme
        return comps.url
    }
}
