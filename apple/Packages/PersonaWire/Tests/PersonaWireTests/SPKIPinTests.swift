import Foundation
import Security
import Testing
@testable import PersonaWire

struct SPKIPinTests {
    // Self-signed X.509 DER fixtures cross-verified against Go `link.Pin` (`crypto/x509` RawSubjectPublicKeyInfo SHA-256)
    // and `openssl x509 -pubkey | openssl pkey -pubin -outform der | openssl dgst -sha256 -binary`.
    private static let p256CertBase64 =
        "MIIBTTCB9KADAgECAgEBMAoGCCqGSM49BAMCMBwxGjAYBgNVBAMTEXAyNTYudGVzdC5pbnZhbGlkMB4XDTI2MDEwMTAwMDAwMFoXDTM2MDEwMTAwMDAwMFowHDEaMBgGA1UEAxMRcDI1Ni50ZXN0LmludmFsaWQwWTATBgcqhkjOPQIBBggqhkjOPQMBBwNCAAS6k2npXYwRolMyAsIl6KRe6PtKMQCXIWamo0JVYjyot1X43ajScW8uu9r7yDfwHtSvDf7mNq9bXBvY6YQp5UJToycwJTAOBgNVHQ8BAf8EBAMCB4AwEwYDVR0lBAwwCgYIKwYBBQUHAwEwCgYIKoZIzj0EAwIDSAAwRQIgV6J8eKDwc9oYC73RYtECvAMGbvpthDOrRQjIdSum2Y0CIQDIyXqChymh8v2BJyQLmCwS3tw/wy3a7rEQ/oGDHtShyA=="
    private static let p256ExpectedFP = "43YZE9hfQiS_lt5Jcl-UeAT3jQvIioSjYYBWEGfG5wY"

    private static let p384CertBase64 =
        "MIIBizCCARGgAwIBAgIBATAKBggqhkjOPQQDAzAcMRowGAYDVQQDExFwMzg0LnRlc3QuaW52YWxpZDAeFw0yNjAxMDEwMDAwMDBaFw0zNjAxMDEwMDAwMDBaMBwxGjAYBgNVBAMTEXAzODQudGVzdC5pbnZhbGlkMHYwEAYHKoZIzj0CAQYFK4EEACIDYgAEfHs5Y3BvffvBN3+OwVmCIUUotd7/XV5bRXeOTXWj9gHF1lguohR3tb6i3px6XQU2n9O9sR9Fby4CZxKiSvSmbG9y5n4dzqwyxGO+47fuJvGlqW1BUOKGXKYhfJvDTg9AoycwJTAOBgNVHQ8BAf8EBAMCB4AwEwYDVR0lBAwwCgYIKwYBBQUHAwEwCgYIKoZIzj0EAwMDaAAwZQIxAK0h0tP51ldr3qt4JZzKD7gi6M1sI0um7HnCfF6d84Hwv0IcBtgRYlMDZM6IhINNIgIwDm2DnqEghWWkPl4/A7Avvh5gtqhxnD7iGtJGmDHW7Q7Tr/Bwelqyh7tG5cY/HuGX"
    private static let p384ExpectedFP = "aAXjxfewbLJxAa-suB36yp9z_YhkdaS6yagRIamlOB0"

    private static let rsa2048CertBase64 =
        "MIIC4DCCAcigAwIBAgIBATANBgkqhkiG9w0BAQsFADAfMR0wGwYDVQQDExRyc2EyMDQ4LnRlc3QuaW52YWxpZDAeFw0yNjAxMDEwMDAwMDBaFw0zNjAxMDEwMDAwMDBaMB8xHTAbBgNVBAMTFHJzYTIwNDgudGVzdC5pbnZhbGlkMIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEAuQZVBrWRG8MVyqcRQFH1SIRc6kmWW6A7gnjwkTOzrLL91L2SRF/cN1MnymGD0MlwNnjQZOQKi2E2pYiS/bGYJrrcPJVpHw0CaCVPfWatGFetKZuDEn6If1WAar55HLROQEqDGyB6sJReW4jbEpEShvokh1muEDtqnpcrkiNiFvVYCpKIqqa1dUtgkI1QuH4i/4ZoHean0hZFeOFgueqe6TyMSdqLiiNQMkgjv/3Imd/Hl79JVOGOaLBMetHbQomwlZMEuGuxnVOWvLEbQGD3YFGBFv/za+rpegBNg0dgjaXF9JT796gAhpOte1lgq2EcIX8Eu/GuSZpjju75Fh9G7wIDAQABoycwJTAOBgNVHQ8BAf8EBAMCB4AwEwYDVR0lBAwwCgYIKwYBBQUHAwEwDQYJKoZIhvcNAQELBQADggEBAHpFTRbvdKpfkstkEcUpkVRHzSwkjHR4cuegDx7opMcZ3DCtI0fynB9bwqGsIGqeJbU3FeQ+8e17rvlRybSmmutH5Z0OAlsoh+SnIAOfM1DEfoIcSdgQA0wpNkflv7LGimY8F1QAilHQe/hfQ25oD3Z+wCUUGUIpSavpshmg1+qSmXYRDeOsSRKZGj43Vb+wbH+20Nfl3/Qr6jVxRqMAE0u8iO3SuiR8PC4DdFdZpfNGh42K+d8GNv/aqrVADLWsMds2FMyNjjg2vNru658xjXmPI0HH2zIYxOx3SXBM9y7uBXut02UZNHXWsk+0IaEtz0L1J5cl9/WO2DOUd6hYly8="
    private static let rsa2048ExpectedFP = "pFKJn0Cj7FqAz-MRi9q8lQnD7Q941dYssUoObAX7pSA"

    private static let ed25519CertBase64 =
        "MIIBEzCBxqADAgECAgEBMAUGAytlcDAfMR0wGwYDVQQDExRlZDI1NTE5LnRlc3QuaW52YWxpZDAeFw0yNjAxMDEwMDAwMDBaFw0zNjAxMDEwMDAwMDBaMB8xHTAbBgNVBAMTFGVkMjU1MTkudGVzdC5pbnZhbGlkMCowBQYDK2VwAyEAnPP9gpCNoiiyyD71v4igqkR0FP9ZiA43rVdSIfsYGKCjJzAlMA4GA1UdDwEB/wQEAwIHgDATBgNVHSUEDDAKBggrBgEFBQcDATAFBgMrZXADQQBq15IPbDjtwu7D/SJ+tIUVFwTm823F3YEBAo/4v2HoGS8abPvPhYFaPycPi1mncRYtOMnJWHCbEyApeLiVXEcG"
    private static let ed25519ExpectedFP = "bCXjJr1ziIaQktn39eylVUGG9EbUPo0aSZ2lkEzsS_E"

    // X.509 v1 certificate (no [0] EXPLICIT Version field), verified against Go x509.ParseCertificate.
    private static let x509v1CertBase64 =
        "MIIBGjCBwgIBBzAKBggqhkjOPQQDAjAaMRgwFgYDVQQDEw92MS50ZXN0LmludmFsaWQwHhcNMjYwMTAxMDAwMDAwWhcNMzYwMTAxMDAwMDAwWjAaMRgwFgYDVQQDEw92MS50ZXN0LmludmFsaWQwWTATBgcqhkjOPQIBBggqhkjOPQMBBwNCAARH55DuLDFDmREKV3KUjNuvb/dfKFOkrf/qbp/B2AB9xf4Dj0t+jNMq5Rb9Be6mddX4SXTrCybrCX6xeiZ7OBCNMAoGCCqGSM49BAMCA0cAMEQCIGxsdJjwpTJDXwIQi64eiBw8GJAaZnowt13uR9Q0HPeOAiAvKgng3+9OJV1IcQMJ4Ips6JbyDysY9MHNNN9RcmgvBQ=="
    private static let x509v1ExpectedFP = "aDgv6m23qnTOXMgxvom68vnLqx7BZE-ROajYWvhQcJo"

    private static func der(_ base64: String) throws -> Data {
        try #require(Data(base64Encoded: base64))
    }

    private static func makeTrust(der: Data) throws -> SecTrust {
        let cert = try #require(SecCertificateCreateWithData(nil, der as CFData))
        var trust: SecTrust?
        let status = SecTrustCreateWithCertificates(cert, SecPolicyCreateSSL(true, nil), &trust)
        #expect(status == errSecSuccess)
        return try #require(trust)
    }

    private static func makeChallenge(
        host: String,
        port: Int,
        protocol proto: String? = "https",
        method: String = NSURLAuthenticationMethodServerTrust,
        trust: SecTrust?
    ) -> URLAuthenticationChallenge {
        final class FakeProtectionSpace: URLProtectionSpace, @unchecked Sendable {
            private let _trust: SecTrust?
            init(host: String, port: Int, proto: String?, method: String, trust: SecTrust?) {
                self._trust = trust
                super.init(host: host, port: port, protocol: proto, realm: nil, authenticationMethod: method)
            }
            required init?(coder: NSCoder) { fatalError("unused") }
            override var serverTrust: SecTrust? { _trust }
        }
        final class DummySender: NSObject, URLAuthenticationChallengeSender {
            func use(_ credential: URLCredential, for challenge: URLAuthenticationChallenge) {}
            func continueWithoutCredential(for challenge: URLAuthenticationChallenge) {}
            func cancel(_ challenge: URLAuthenticationChallenge) {}
        }
        let space = FakeProtectionSpace(host: host, port: port, proto: proto, method: method, trust: trust)
        return URLAuthenticationChallenge(
            protectionSpace: space,
            proposedCredential: trust.map(URLCredential.init(trust:)),
            previousFailureCount: 0,
            failureResponse: nil,
            error: nil,
            sender: DummySender()
        )
    }

    @Test func extractsAlgorithmAgnosticSPKIFingerprintsMatchingGoAndOpenSSL() throws {
        let vectors: [(String, String, String)] = [
            ("P-256", Self.p256CertBase64, Self.p256ExpectedFP),
            ("P-384", Self.p384CertBase64, Self.p384ExpectedFP),
            ("RSA-2048", Self.rsa2048CertBase64, Self.rsa2048ExpectedFP),
            ("Ed25519", Self.ed25519CertBase64, Self.ed25519ExpectedFP),
            ("X.509 v1 P-256", Self.x509v1CertBase64, Self.x509v1ExpectedFP),
        ]
        for (name, certB64, expectedFP) in vectors {
            let bytes = try Self.der(certB64)
            let pin = try #require(SPKIPin.fingerprint(ofCertificateDER: bytes), "failed for \(name)")
            #expect(pin.base64URL == expectedFP, "mismatch for \(name)")
            #expect(pin.digest.count == 32)
            // Verify non-zero slice startIndex works identically.
            var padded = Data([0xFF, 0xEE, 0xDD])
            padded.append(bytes)
            let slice = padded[3..<padded.endIndex]
            #expect(SPKIPin.fingerprint(ofCertificateDER: slice) == pin, "slice mismatch for \(name)")
        }
    }

    @Test func rejectsMalformedAndNonCanonicalDERInputs() throws {
        let valid = try Self.der(Self.p256CertBase64)
        // Truncated certificate.
        #expect(SPKIPin.extractSPKI(fromCertificateDER: Data(valid.prefix(valid.count / 2))) == nil)
        #expect(SPKIPin.extractSPKI(fromCertificateDER: Data()) == nil)
        // Trailing bytes after outer SEQUENCE.
        var trailing = valid
        trailing.append(0x00)
        #expect(SPKIPin.extractSPKI(fromCertificateDER: trailing) == nil)
        // Indefinite length (0x80).
        #expect(SPKIPin.extractSPKI(fromCertificateDER: Data([0x30, 0x80, 0x30, 0x00, 0x00, 0x00])) == nil)
        // Non-minimal long-form length (< 128 encoded with 0x81).
        #expect(SPKIPin.extractSPKI(fromCertificateDER: Data([0x30, 0x81, 0x02, 0x05, 0x00])) == nil)
        // Leading zero octet in long-form length (0x82 0x00 0x80).
        var overlong = Data([0x30, 0x82, 0x00, 0x80])
        overlong.append(Data(repeating: 0, count: 0x80))
        #expect(SPKIPin.extractSPKI(fromCertificateDER: overlong) == nil)
        // Length > 4 octets (0x85) and 32-bit-overflow length (0x84 0x80 ...).
        #expect(SPKIPin.extractSPKI(fromCertificateDER: Data([0x30, 0x85, 0x01, 0x00, 0x00, 0x00, 0x00])) == nil)
        #expect(SPKIPin.extractSPKI(fromCertificateDER: Data([0x30, 0x84, 0x80, 0x00, 0x00, 0x00])) == nil)
        // High-tag-number form (0x1F).
        #expect(SPKIPin.extractSPKI(fromCertificateDER: Data([0x3F, 0x01, 0x00])) == nil)
        // Corrupt SPKI BIT STRING unused-bits octet (> 7) rejected.
        let spki = try #require(SPKIPin.extractSPKI(fromCertificateDER: valid))
        if let range = valid.range(of: spki), let bitStringIdx = valid[range].firstIndex(of: 0x03) {
            var badUnusedBits = valid
            let unusedIdx = bitStringIdx + 2 // tag 0x03, 1-byte length (0x42), then unused-bits octet
            if unusedIdx < badUnusedBits.endIndex {
                badUnusedBits[unusedIdx] = 0x08
                #expect(SPKIPin.extractSPKI(fromCertificateDER: badUnusedBits) == nil)
            }
        }
    }

    @Test func validatesCanonicalBase64URLAndCodable() throws {
        let valid = try #require(SPKIPin(base64URL: Self.p256ExpectedFP))
        #expect(valid.base64URL == Self.p256ExpectedFP)
        #expect(SPKIPin(base64URL: Self.p256ExpectedFP + "=") == nil)
        #expect(SPKIPin(base64URL: String(Self.p256ExpectedFP.dropLast())) == nil)
        // Non-canonical trailing 2 padding bits ('Y' -> 'Z').
        #expect(SPKIPin(base64URL: String(Self.p256ExpectedFP.dropLast()) + "Z") == nil)
        // Standard base64 chars '+' and '/' rejected.
        #expect(SPKIPin(base64URL: String(repeating: "+", count: 43)) == nil)
        #expect(SPKIPin(base64URL: String(repeating: "/", count: 43)) == nil)
        #expect(SPKIPin(digest: Data(repeating: 1, count: 31)) == nil)

        let encoded = try JSONEncoder().encode(valid)
        #expect(String(data: encoded, encoding: .utf8) == "\"\(Self.p256ExpectedFP)\"")
        #expect(try JSONDecoder().decode(SPKIPin.self, from: encoded) == valid)
        #expect(throws: DecodingError.self) {
            _ = try JSONDecoder().decode(SPKIPin.self, from: Data("\"not-a-pin\"".utf8))
        }
    }

    @Test func pinSetDualMatchingAndRotationLifecycleRejectsMITM() throws {
        let pinA = try #require(SPKIPin(base64URL: Self.p256ExpectedFP))
        let pinB = try #require(SPKIPin(base64URL: Self.p384ExpectedFP))
        let pinC = try #require(SPKIPin(base64URL: Self.rsa2048ExpectedFP))
        let attacker = try #require(SPKIPin(base64URL: Self.ed25519ExpectedFP))

        let p256DER = try Self.der(Self.p256CertBase64)
        let p384DER = try Self.der(Self.p384CertBase64)
        let rsaDER = try Self.der(Self.rsa2048CertBase64)

        // Duplicate next normalized to nil.
        let deduped = SPKIPinSet(primary: pinA, next: pinA)
        #expect(deduped.primary == pinA && deduped.next == nil)

        // Stage 1: soak learns fp_next = pinB.
        let soaked = deduped.applyingRotation(announcedPrimary: pinA, announcedNext: pinB)
        #expect(soaked == SPKIPinSet(primary: pinA, next: pinB))
        #expect(soaked.matches(certificateDER: p256DER))
        #expect(soaked.matches(certificateDER: p384DER))
        #expect(!soaked.matches(certificateDER: rsaDER))

        // MITM attempt announcing unknown primary is refused; pin set stays untouched.
        let afterMITM = soaked.applyingRotation(announcedPrimary: attacker, announcedNext: pinC)
        #expect(afterMITM == soaked)
        // Missing announcedPrimary (older hub) also leaves pin set untouched.
        #expect(soaked.applyingRotation(announcedPrimary: nil, announcedNext: attacker) == soaked)

        // Stage 2: Hub cutover promotes pinB -> primary and clears next.
        let cutover = soaked.applyingRotation(announcedPrimary: pinB, announcedNext: nil)
        #expect(cutover == SPKIPinSet(primary: pinB, next: nil))
        #expect(!cutover.matches(certificateDER: p256DER))
        #expect(cutover.matches(certificateDER: p384DER))

        // Stage 3: Chained rotation promotes pinB and immediately stages pinC.
        let chained = soaked.applyingRotation(announcedPrimary: pinB, announcedNext: pinC)
        #expect(chained == SPKIPinSet(primary: pinB, next: pinC))
        // Abort clears next while keeping primary.
        let aborted = chained.applyingRotation(announcedPrimary: pinB, announcedNext: nil)
        #expect(aborted == SPKIPinSet(primary: pinB, next: nil))

        // Wire announcement parsing: malformed non-empty fp_next must NOT wipe existing staged next.
        #expect(soaked.applyingAnnouncement(fp: pinA.base64URL, fpNext: "not-valid-pin") == soaked)
        // Explicit empty/nil fp_next clears staged next.
        #expect(soaked.applyingAnnouncement(fp: pinA.base64URL, fpNext: "") == SPKIPinSet(primary: pinA, next: nil))
        #expect(soaked.applyingAnnouncement(fp: pinA.base64URL, fpNext: nil) == SPKIPinSet(primary: pinA, next: nil))
    }

    @Test func evaluatesTrustChallengesWithStrictOriginAndIPv6Support() throws {
        let pinA = try #require(SPKIPin(base64URL: Self.p256ExpectedFP))
        let pinB = try #require(SPKIPin(base64URL: Self.p384ExpectedFP))
        let pinSet = SPKIPinSet(primary: pinA, next: pinB)

        let trustA = try Self.makeTrust(der: Self.der(Self.p256CertBase64))
        let trustB = try Self.makeTrust(der: Self.der(Self.p384CertBase64))
        let trustWrong = try Self.makeTrust(der: Self.der(Self.rsa2048CertBase64))

        #expect(pinSet.matches(serverTrust: trustA))
        #expect(pinSet.matches(serverTrust: trustB))
        #expect(!pinSet.matches(serverTrust: trustWrong))

        // Direct IPv4 origin: primary and next accepted; wrong cert cancelled (never default handling).
        let ipv4Origin = try #require(URL(string: "https://192.0.2.10:18663"))
        let okPrimary = pinSet.evaluate(challenge: Self.makeChallenge(host: "192.0.2.10", port: 18663, trust: trustA), pinnedOrigin: ipv4Origin)
        #expect(okPrimary.0 == .useCredential && okPrimary.1 != nil)
        let okNext = pinSet.evaluate(challenge: Self.makeChallenge(host: "192.0.2.10", port: 18663, trust: trustB), pinnedOrigin: ipv4Origin)
        #expect(okNext.0 == .useCredential && okNext.1 != nil)
        let badSameOrigin = pinSet.evaluate(challenge: Self.makeChallenge(host: "192.0.2.10", port: 18663, trust: trustWrong), pinnedOrigin: ipv4Origin)
        #expect(badSameOrigin.0 == .cancelAuthenticationChallenge && badSameOrigin.1 == nil)

        // IPv6 literal origin: non-compressed URL vs compressed protectionSpace.host + empty space.protocol.
        let ipv6Origin = try #require(URL(string: "https://[2001:0db8::1]:18663"))
        let okIPv6 = pinSet.evaluate(challenge: Self.makeChallenge(host: "2001:db8::1", port: 18663, protocol: "", trust: trustB), pinnedOrigin: ipv6Origin)
        #expect(okIPv6.0 == .useCredential && okIPv6.1 != nil)
        let badIPv6 = pinSet.evaluate(challenge: Self.makeChallenge(host: "2001:0DB8:0:0:0:0:0:1", port: 18663, protocol: nil, trust: trustWrong), pinnedOrigin: ipv6Origin)
        #expect(badIPv6.0 == .cancelAuthenticationChallenge)

        // Trailing-dot FQDN canonicalization.
        let fqdnOrigin = try #require(URL(string: "https://Hub.Example.com.:18663"))
        let badFQDN = pinSet.evaluate(challenge: Self.makeChallenge(host: "hub.example.com", port: 18663, trust: trustWrong), pinnedOrigin: fqdnOrigin)
        #expect(badFQDN.0 == .cancelAuthenticationChallenge)

        // Non-TLS pinnedOrigin (http / ws) fails closed (.cancelAuthenticationChallenge), never falling back.
        let httpOrigin = try #require(URL(string: "http://192.0.2.10:18662"))
        #expect(pinSet.evaluate(challenge: Self.makeChallenge(host: "192.0.2.10", port: 18662, trust: trustA), pinnedOrigin: httpOrigin).0 == .cancelAuthenticationChallenge)
        let wsOrigin = try #require(URL(string: "ws://192.0.2.10:18662"))
        #expect(pinSet.evaluate(challenge: Self.makeChallenge(host: "192.0.2.10", port: 18662, trust: trustA), pinnedOrigin: wsOrigin).0 == .cancelAuthenticationChallenge)

        // Unrelated host or port defers to system trust (.performDefaultHandling).
        let otherHost = pinSet.evaluate(challenge: Self.makeChallenge(host: "cdn.example.com", port: 443, trust: trustWrong), pinnedOrigin: ipv4Origin)
        #expect(otherHost.0 == .performDefaultHandling && otherHost.1 == nil)
        let otherPort = pinSet.evaluate(challenge: Self.makeChallenge(host: "192.0.2.10", port: 443, trust: trustWrong), pinnedOrigin: ipv4Origin)
        #expect(otherPort.0 == .performDefaultHandling && otherPort.1 == nil)

        // Non-ServerTrust challenges defer to default handling.
        let basic = pinSet.evaluate(
            challenge: Self.makeChallenge(host: "192.0.2.10", port: 18663, method: NSURLAuthenticationMethodHTTPBasic, trust: nil),
            pinnedOrigin: ipv4Origin
        )
        #expect(basic.0 == .performDefaultHandling && basic.1 == nil)
    }

    @Test func sessionCacheReusesPerOriginAndPinSetConcurrentlyWithoutInvalidatingLiveSessions() async throws {
        let pinA = try #require(SPKIPin(base64URL: Self.p256ExpectedFP))
        let pinB = try #require(SPKIPin(base64URL: Self.p384ExpectedFP))
        let origin = try #require(URL(string: "https://192.0.2.10:18663"))
        let cache = SPKIPinSessionCache()
        let setA = SPKIPinSet(primary: pinA)
        let setAB = SPKIPinSet(primary: pinA, next: pinB)

        let first = cache.session(for: origin, pinSet: setA) { _, _ in URLSession(configuration: .ephemeral) }
        let rotated = cache.session(for: origin, pinSet: setAB) { _, _ in URLSession(configuration: .ephemeral) }
        #expect(rotated !== first)
        // Stale caller holding setA still reuses the live session without thrashing setAB.
        #expect(cache.session(for: origin, pinSet: setA) { _, _ in URLSession(configuration: .ephemeral) } === first)
        #expect(cache.session(for: origin, pinSet: setAB) { _, _ in URLSession(configuration: .ephemeral) } === rotated)

        await withTaskGroup(of: Bool.self) { group in
            for i in 0..<32 {
                let targetSet = i.isMultiple(of: 2) ? setA : setAB
                let expected = i.isMultiple(of: 2) ? first : rotated
                group.addTask {
                    let s = cache.session(for: origin, pinSet: targetSet) { _, _ in URLSession(configuration: .ephemeral) }
                    return s === expected
                }
            }
            for await matched in group { #expect(matched) }
        }
    }
}
