import Foundation
import os
import PersonaWire
import Security

/// The hub certificate's pin: SHA-256 of its RFC 5280 DER SubjectPublicKeyInfo, base64url without padding (the `fp`
/// of a pairing link), backed by `PersonaWire.SPKIPin` for all key algorithms (ECDSA P-256/P-384, RSA, Ed25519).
public struct HubPin: Equatable, Hashable, Codable, Sendable {
    public let spki: SPKIPin

    public var digest: Data { spki.digest }
    public var base64URL: String { spki.base64URL }

    private enum CodingKeys: String, CodingKey { case digest }

    public init(_ spki: SPKIPin) { self.spki = spki }
    public init?(base64URL: String) { guard let s = SPKIPin(base64URL: base64URL) else { return nil }; self.spki = s }
    public init?(digest: Data) { guard let s = SPKIPin(digest: digest) else { return nil }; self.spki = s }

    public init(from decoder: Decoder) throws {
        if let single = try? decoder.singleValueContainer(), let raw = try? single.decode(String.self) {
            guard let s = SPKIPin(base64URL: raw) else {
                throw DecodingError.dataCorruptedError(in: single, debugDescription: "Invalid hub SPKI pin")
            }
            self.spki = s; return
        }
        let c = try decoder.container(keyedBy: CodingKeys.self)
        guard let s = SPKIPin(digest: try c.decode(Data.self, forKey: .digest)) else {
            throw DecodingError.dataCorruptedError(forKey: .digest, in: c, debugDescription: "Invalid hub SPKI digest length")
        }
        self.spki = s
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(spki.digest, forKey: .digest)
    }

    /// The pin of a DER-encoded X.509 certificate or presented server trust leaf.
    public static func certificate(der: Data) -> HubPin? { SPKIPin.fingerprint(ofCertificateDER: der).map(HubPin.init) }
    public static func leaf(of trust: SecTrust) -> HubPin? { SPKIPin.leaf(of: trust).map(HubPin.init) }
    public func matches(_ trust: SecTrust) -> Bool { SPKIPinSet(primary: spki).matches(serverTrust: trust) }
}

/// URLSession delegate that accepts a server only when its leaf certificate SPKI matches `pinSet` (primary or staged
/// `fp_next`). Without a pin set, system trust applies. Every request carries the device token in `Authorization`, so
/// redirects stay within the original origin (`redirect(_:from:)`).
public final class PinnedSessionDelegate: NSObject, URLSessionDelegate, URLSessionTaskDelegate {
    private let pinState: OSAllocatedUnfairLock<SPKIPinSet?>
    public let pinnedOrigin: URL?
    public var pinSet: SPKIPinSet? { pinState.withLock { $0 } }
    public var pin: HubPin? { pinSet.map { HubPin($0.primary) } }

    public init(pinSet: SPKIPinSet?, pinnedOrigin: URL? = nil) {
        self.pinState = OSAllocatedUnfairLock(initialState: pinSet)
        self.pinnedOrigin = pinnedOrigin
    }

    public convenience init(pin: HubPin?) { self.init(pinSet: pin.map { SPKIPinSet(primary: $0.spki) }, pinnedOrigin: nil) }

    public func updatePinSet(_ newPinSet: SPKIPinSet?) {
        pinState.withLock { $0 = newPinSet }
    }

    public func urlSession(_ session: URLSession, task: URLSessionTask, willPerformHTTPRedirection response: HTTPURLResponse,
                           newRequest request: URLRequest, completionHandler: @escaping (URLRequest?) -> Void) {
        completionHandler(Self.redirect(request, from: task.originalRequest))
    }

    /// The redirect to follow, nil to stop at the redirect's own answer: only to the same origin (scheme, host and port,
    /// a WebSocket's scheme as http / https), never to Cloudflare Access's login. Another origin would get the device
    /// token with the request. The rule of the iOS app's `HubOriginRedirects.strict`, on PersonaWire's `CloudflareAccess`.
    static func redirect(_ next: URLRequest, from original: URLRequest?) -> URLRequest? {
        guard CloudflareAccess.sameOrigin(next.url, original?.url) else { return nil }
        return CloudflareAccess.follow(next, from: original)
    }

    public func urlSession(_ session: URLSession, didReceive challenge: URLAuthenticationChallenge,
                           completionHandler: @escaping (URLSession.AuthChallengeDisposition, URLCredential?) -> Void) {
        decide(challenge, completionHandler)
    }

    public func urlSession(_ session: URLSession, task: URLSessionTask, didReceive challenge: URLAuthenticationChallenge,
                           completionHandler: @escaping (URLSession.AuthChallengeDisposition, URLCredential?) -> Void) {
        decide(challenge, completionHandler)
    }

    private func decide(_ challenge: URLAuthenticationChallenge,
                        _ completionHandler: @escaping (URLSession.AuthChallengeDisposition, URLCredential?) -> Void) {
        guard let pinSet = pinState.withLock({ $0 }) else {
            completionHandler(.performDefaultHandling, nil)
            return
        }
        let (disposition, credential) = pinSet.evaluate(challenge: challenge, pinnedOrigin: pinnedOrigin)
        completionHandler(disposition, credential)
    }
}
