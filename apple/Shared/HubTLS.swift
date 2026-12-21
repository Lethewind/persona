import Foundation
import PersonaWire

/// A trusted pairing code's SHA-256 of the hub leaf certificate's DER SubjectPublicKeyInfo, backed by `PersonaWire.SPKIPin`.
nonisolated struct HubTLSPin: Codable, Hashable, Sendable {
    let spki: SPKIPin

    var digest: Data { spki.digest }
    var base64URL: String { spki.base64URL }

    init(_ spki: SPKIPin) { self.spki = spki }
    init?(_ fingerprint: String) {
        guard let spki = SPKIPin(base64URL: fingerprint) else { return nil }
        self.spki = spki
    }
    init(from decoder: any Decoder) throws { self.spki = try SPKIPin(from: decoder) }
    func encode(to encoder: any Encoder) throws { try spki.encode(to: encoder) }

    /// Read the encoded SPKI directly so the fingerprint has the certificate's algorithm identifier and key bytes.
    static func fingerprint(of certificate: Data) -> Data? {
        SPKIPin.fingerprint(ofCertificateDER: certificate)?.digest
    }

    /// Whether a hub's self-signed TLS pin applies to `url` (IP literals, explicit `tlsPort`, or single-URL fallback).
    static func applies(to url: URL, tlsPort: Int?, fallbackWhenNoPort: Bool = false) -> Bool {
        guard url.scheme?.lowercased() == "https" else { return false }
        if let tlsPort { return HubAddressScope.isIPLiteral(url) || (url.port ?? 443) == tlsPort }
        return HubAddressScope.isIPLiteral(url) || fallbackWhenNoPort
    }
}

nonisolated enum HubPinSessionPool {
    private static let cache = SPKIPinSessionCache()

    static func session(for origin: URL, pinSet: SPKIPinSet) -> URLSession {
        cache.session(for: origin, pinSet: pinSet) { origin, pinSet in
            let configuration = URLSessionConfiguration.ephemeral
            configuration.urlCache = nil
            configuration.httpMaximumConnectionsPerHost = 64
            return URLSession(configuration: configuration, delegate: HubPinTrust(origin: origin, pinSet: pinSet), delegateQueue: nil)
        }
    }
}

nonisolated class HubOriginRedirects: HubRedirects, @unchecked Sendable {
    static let strict = HubOriginRedirects(sameOriginOnly: true)
    private let sameOriginOnly: Bool

    init(sameOriginOnly: Bool) { self.sameOriginOnly = sameOriginOnly }

    override func urlSession(_ session: URLSession, task: URLSessionTask, willPerformHTTPRedirection response: HTTPURLResponse,
                             newRequest request: URLRequest, completionHandler: @escaping @Sendable (URLRequest?) -> Void) {
        guard !sameOriginOnly || CloudflareAccess.sameOrigin(request.url, task.originalRequest?.url) else {
            completionHandler(nil)
            return
        }
        super.urlSession(session, task: task, willPerformHTTPRedirection: response, newRequest: request, completionHandler: completionHandler)
    }
}

private nonisolated final class HubPinTrust: HubOriginRedirects, @unchecked Sendable {
    private let origin: URL
    private let pinSet: SPKIPinSet

    init(origin: URL, pinSet: SPKIPinSet) {
        self.origin = origin
        self.pinSet = pinSet
        super.init(sameOriginOnly: true)
    }

    func urlSession(_ session: URLSession, didReceive challenge: URLAuthenticationChallenge,
                    completionHandler: @escaping @Sendable (URLSession.AuthChallengeDisposition, URLCredential?) -> Void) {
        let (disposition, credential) = pinSet.evaluate(challenge: challenge, pinnedOrigin: origin)
        completionHandler(disposition, credential)
    }

    func urlSession(_ session: URLSession, task: URLSessionTask, didReceive challenge: URLAuthenticationChallenge,
                    completionHandler: @escaping @Sendable (URLSession.AuthChallengeDisposition, URLCredential?) -> Void) {
        let (disposition, credential) = pinSet.evaluate(challenge: challenge, pinnedOrigin: origin)
        completionHandler(disposition, credential)
    }
}
