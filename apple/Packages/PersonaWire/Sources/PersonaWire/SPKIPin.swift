import CryptoKit
import Darwin
import Foundation
import os
import Security

/// SHA-256 fingerprint of an X.509 certificate's RFC 5280 DER SubjectPublicKeyInfo, encoded as 43-character unpadded
/// canonical base64url (matching Go `link.Pin` byte-for-byte).
public nonisolated struct SPKIPin: Hashable, Codable, Sendable {
    public let digest: Data

    public init?(digest: Data) {
        guard digest.count == 32 else { return nil }
        self.digest = Data(digest)
    }

    public init?(base64URL: String) {
        let bytes = base64URL.utf8
        guard bytes.count == 43, bytes.allSatisfy({
            (65...90).contains($0) || (97...122).contains($0) || (48...57).contains($0) || $0 == 45 || $0 == 95
        }) else { return nil }
        let std = base64URL.replacingOccurrences(of: "-", with: "+").replacingOccurrences(of: "_", with: "/") + "="
        guard let decoded = Data(base64Encoded: std), decoded.count == 32, Self.encode(decoded) == base64URL else { return nil }
        self.digest = decoded
    }

    public var base64URL: String { Self.encode(digest) }

    public init(from decoder: any Decoder) throws {
        let container = try decoder.singleValueContainer()
        guard let parsed = SPKIPin(base64URL: try container.decode(String.self)) else {
            throw DecodingError.dataCorruptedError(in: container, debugDescription: "Invalid SPKI pin")
        }
        self = parsed
    }

    public func encode(to encoder: any Encoder) throws {
        var container = encoder.singleValueContainer()
        try container.encode(base64URL)
    }

    /// Constant-time 32-byte digest comparison via XOR accumulation.
    public func constantTimeEquals(_ other: SPKIPin) -> Bool {
        guard digest.count == 32, other.digest.count == 32 else { return false }
        var diff: UInt8 = 0
        for (a, b) in zip(digest, other.digest) { diff |= a ^ b }
        return diff == 0
    }

    public static func == (lhs: SPKIPin, rhs: SPKIPin) -> Bool { lhs.constantTimeEquals(rhs) }
    public func hash(into hasher: inout Hasher) { hasher.combine(digest) }

    /// Extracts the raw DER SubjectPublicKeyInfo TLV from an X.509 certificate (RFC 5280), independent of key
    /// algorithm (ECDSA P-256/P-384, RSA-2048/4096, Ed25519). Enforces strict DER length and boundary checks.
    public static func extractSPKI(fromCertificateDER der: Data) -> Data? {
        var offset = der.startIndex
        guard let outer = readTLV(der, offset: &offset, end: der.endIndex), outer.tag == 0x30, offset == der.endIndex else { return nil }
        offset = outer.body.lowerBound
        guard let tbs = readTLV(der, offset: &offset, end: outer.body.upperBound), tbs.tag == 0x30 else { return nil }
        offset = tbs.body.lowerBound
        let tbsEnd = tbs.body.upperBound
        if offset < tbsEnd, der[offset] == 0xA0, readTLV(der, offset: &offset, end: tbsEnd) == nil { return nil }
        for _ in 0..<5 { guard readTLV(der, offset: &offset, end: tbsEnd) != nil else { return nil } }
        let spkiStart = offset
        guard let spki = readTLV(der, offset: &offset, end: tbsEnd), spki.tag == 0x30 else { return nil }
        var inner = spki.body.lowerBound
        guard let alg = readTLV(der, offset: &inner, end: spki.body.upperBound), alg.tag == 0x30,
              let key = readTLV(der, offset: &inner, end: spki.body.upperBound), key.tag == 0x03,
              key.body.count >= 1, der[key.body.lowerBound] <= 7,
              inner == spki.body.upperBound else { return nil }
        return Data(der[spkiStart..<offset])
    }

    public static func fingerprint(ofCertificateDER der: Data) -> SPKIPin? {
        extractSPKI(fromCertificateDER: der).flatMap { SPKIPin(digest: Data(SHA256.hash(data: $0))) }
    }

    public static func fingerprint(of certificate: SecCertificate) -> SPKIPin? {
        fingerprint(ofCertificateDER: SecCertificateCopyData(certificate) as Data)
    }

    public static func leaf(of trust: SecTrust) -> SPKIPin? {
        (SecTrustCopyCertificateChain(trust) as? [SecCertificate])?.first.flatMap(fingerprint(of:))
    }

    private static func encode(_ digest: Data) -> String {
        digest.base64EncodedString()
            .replacingOccurrences(of: "+", with: "-").replacingOccurrences(of: "/", with: "_").replacingOccurrences(of: "=", with: "")
    }

    private static func readTLV(_ data: Data, offset: inout Int, end: Int) -> (tag: UInt8, body: Range<Int>)? {
        guard offset < end, end - offset >= 2 else { return nil }
        let tag = data[offset]
        guard (tag & 0x1F) != 0x1F else { return nil }
        let lenByte = data[offset + 1]
        offset += 2
        let length: Int
        if lenByte < 0x80 {
            length = Int(lenByte)
        } else {
            let count = Int(lenByte & 0x7F)
            guard (1...4).contains(count), count <= end - offset, data[offset] != 0 else { return nil }
            var value: UInt64 = 0
            for _ in 0..<count { value = (value << 8) | UInt64(data[offset]); offset += 1 }
            guard value >= 0x80, value <= UInt64(end - offset) else { return nil }
            length = Int(value)
        }
        guard length >= 0, length <= end - offset else { return nil }
        let bodyStart = offset
        offset += length
        return (tag, bodyStart..<offset)
    }
}

/// Active SPKI pin plus optional staged rotation successor (`fp_next`) for zero-downtime key rotation.
public nonisolated struct SPKIPinSet: Hashable, Codable, Sendable {
    public var primary: SPKIPin
    public var next: SPKIPin?

    public init(primary: SPKIPin, next: SPKIPin? = nil) {
        self.primary = primary
        self.next = next.flatMap { $0.constantTimeEquals(primary) ? nil : $0 }
    }

    public func matches(_ candidate: SPKIPin) -> Bool {
        let primaryMatch = primary.constantTimeEquals(candidate)
        let nextMatch = next?.constantTimeEquals(candidate) ?? false
        return primaryMatch || nextMatch
    }

    public func matches(certificateDER der: Data) -> Bool { SPKIPin.fingerprint(ofCertificateDER: der).map(matches) ?? false }
    public func matches(serverTrust trust: SecTrust) -> Bool { SPKIPin.leaf(of: trust).map(matches) ?? false }

    /// Applies an authenticated Hub announcement (`fp`, `fp_next`). Refuses unknown `announcedPrimary` against MITM.
    public func applyingRotation(announcedPrimary: SPKIPin?, announcedNext: SPKIPin?) -> SPKIPinSet {
        guard let announcedPrimary else { return self }
        if announcedPrimary.constantTimeEquals(primary) { return SPKIPinSet(primary: primary, next: announcedNext) }
        if let staged = next, announcedPrimary.constantTimeEquals(staged) { return SPKIPinSet(primary: staged, next: announcedNext) }
        return self
    }

    /// Parses raw wire `fp`/`fp_next` strings before rotating; non-empty malformed `fp_next` leaves `self` unchanged.
    public func applyingAnnouncement(fp: String?, fpNext: String?) -> SPKIPinSet {
        guard let rawPrimary = fp?.trimmingCharacters(in: .whitespacesAndNewlines), !rawPrimary.isEmpty,
              let announcedPrimary = SPKIPin(base64URL: rawPrimary) else { return self }
        let announcedNext: SPKIPin?
        if let rawNext = fpNext?.trimmingCharacters(in: .whitespacesAndNewlines), !rawNext.isEmpty {
            guard let parsedNext = SPKIPin(base64URL: rawNext) else { return self }
            announcedNext = parsedNext
        } else {
            announcedNext = nil
        }
        return applyingRotation(announcedPrimary: announcedPrimary, announcedNext: announcedNext)
    }

    /// Evaluates a server-trust challenge with strict TLS origin matching (canonical IPv6 & hostnames); matched origins never fall back.
    public func evaluate(challenge: URLAuthenticationChallenge, pinnedOrigin: URL? = nil) -> (URLSession.AuthChallengeDisposition, URLCredential?) {
        let space = challenge.protectionSpace
        guard space.authenticationMethod == NSURLAuthenticationMethodServerTrust else { return (.performDefaultHandling, nil) }
        if let pinnedOrigin {
            guard let expected = Self.normalizedOrigin(of: pinnedOrigin) else { return (.cancelAuthenticationChallenge, nil) }
            guard Self.originMatches(space: space, expected: expected) else { return (.performDefaultHandling, nil) }
        }
        guard let trust = space.serverTrust, matches(serverTrust: trust) else { return (.cancelAuthenticationChallenge, nil) }
        return (.useCredential, URLCredential(trust: trust))
    }

    static func originMatches(space: URLProtectionSpace, expected: (scheme: String, host: String, port: Int)) -> Bool {
        let rawProto = space.protocol?.lowercased() ?? ""
        let scheme = (rawProto.isEmpty || rawProto == "wss") ? "https" : rawProto
        guard scheme == "https", let host = canonicalHost(space.host) else { return false }
        let port = space.port > 0 ? space.port : 443
        return scheme == expected.scheme && host == expected.host && port == expected.port
    }

    static func normalizedOrigin(of url: URL) -> (scheme: String, host: String, port: Int)? {
        guard let rawScheme = url.scheme?.lowercased(), rawScheme == "https" || rawScheme == "wss",
              let rawHost = url.host(percentEncoded: false), let host = canonicalHost(rawHost) else { return nil }
        return ("https", host, url.port ?? 443)
    }

    static func canonicalHost(_ raw: String) -> String? {
        var host = raw.lowercased()
        if host.hasPrefix("["), host.hasSuffix("]") { host = String(host.dropFirst().dropLast()) }
        if let pct = host.firstIndex(of: "%") { host = String(host[..<pct]) }
        while host.hasSuffix(".") { host.removeLast() }
        guard !host.isEmpty else { return nil }
        if host.contains(":") {
            var addr = in6_addr()
            if inet_pton(AF_INET6, host, &addr) == 1 {
                var buf = [CChar](repeating: 0, count: Int(INET6_ADDRSTRLEN))
                if inet_ntop(AF_INET6, &addr, &buf, socklen_t(buf.count)) != nil {
                    let len = buf.firstIndex(of: 0) ?? buf.count
                    return String(decoding: buf.prefix(len).map(UInt8.init(bitPattern:)), as: UTF8.self)
                }
            }
        }
        return host
    }
}

/// Cache of pinned `URLSession`s keyed by `(origin, pinSet)` without invalidating live returned sessions.
public nonisolated final class SPKIPinSessionCache: Sendable {
    private struct CacheKey: Hashable, Sendable { var origin: String; var pinSet: SPKIPinSet }
    private let entries = OSAllocatedUnfairLock<[CacheKey: URLSession]>(initialState: [:])

    public init() {}

    deinit {
        for session in entries.withLock({ Array($0.values) }) { session.finishTasksAndInvalidate() }
    }

    public func session(for origin: URL, pinSet: SPKIPinSet, make: @Sendable (URL, SPKIPinSet) -> URLSession) -> URLSession {
        let key = CacheKey(origin: CloudflareAccess.origin(origin) ?? origin.absoluteString, pinSet: pinSet)
        if let existing = entries.withLock({ $0[key] }) { return existing }
        let candidate = make(origin, pinSet)
        let winner = entries.withLock { cache -> URLSession in
            if let existing = cache[key] { return existing }
            cache[key] = candidate
            return candidate
        }
        if winner !== candidate { candidate.invalidateAndCancel() }
        return winner
    }
}
