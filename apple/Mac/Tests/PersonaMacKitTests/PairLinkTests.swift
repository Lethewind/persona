import Foundation
import PersonaWire
import Security
import XCTest
@testable import PersonaMacKit

final class PairLinkTests: XCTestCase {
    let fp = "43YZE9hfQiS_lt5Jcl-UeAT3jQvIioSjYYBWEGfG5wY"
    let fpNext = "aAXjxfewbLJxAa-suB36yp9z_YhkdaS6yagRIamlOB0"

    func testParsesAFullLink() throws {
        let raw = "  persona://pair?url=http%3A%2F%2F192.0.2.10%3A18662&token=jp_abc&hub=h1&fp=\(fp)&fp_next=\(fpNext)&tls=18663&alt=https%3A%2F%2Fhub.example.com&alt=http%3A%2F%2Fplain.example.com&via=https%3A%2F%2Frelay.example.com\n"
        let link = try PairLink.parse(raw).get()
        XCTAssertEqual(link.url.absoluteString, "http://192.0.2.10:18662")
        XCTAssertEqual(link.token, "jp_abc")
        XCTAssertEqual(link.hubID, "h1")
        XCTAssertEqual(link.pin?.base64URL, fp)
        XCTAssertEqual(link.pinNext?.base64URL, fpNext)
        XCTAssertEqual(link.tlsPort, 18663)
        XCTAssertEqual(link.alternatives.map(\.absoluteString), ["https://hub.example.com"], "plain-HTTP alternatives are dropped")
        XCTAssertEqual(link.via.count, 1)
    }

    func testPinnedCandidatesAreHTTPSOnlyAndIsolateReverseProxyAlt() throws {
        let link = try PairLink.parse("persona://pair?url=http%3A%2F%2F192.0.2.10%3A18662&token=jp_a&fp=\(fp)&fp_next=\(fpNext)&tls=18663&alt=https%3A%2F%2Fhub.example.com").get()
        XCTAssertEqual(link.candidates.map(\.absoluteString), ["https://hub.example.com", "https://192.0.2.10:18663"])
        XCTAssertTrue(link.candidates.allSatisfy { $0.scheme == "https" })
        // Reverse-proxy alt must NOT receive the hub's self-signed pin; direct TLS candidate receives {fp, fp_next}.
        XCTAssertNil(link.pinSet(for: URL(string: "https://hub.example.com")!))
        let directPins = try XCTUnwrap(link.pinSet(for: URL(string: "https://192.0.2.10:18663")!))
        XCTAssertEqual(directPins.primary.base64URL, fp)
        XCTAssertEqual(directPins.next?.base64URL, fpNext)
    }

    func testProxyMainURLWithIPAltWithoutTLSPortDoesNotPinProxy() throws {
        let link = try PairLink.parse("persona://pair?url=HTTPS%3A%2F%2Fproxy.example.com&token=jp_a&fp=\(fp)&alt=HTTPS%3A%2F%2F192.0.2.10%3A18663").get()
        XCTAssertEqual(link.url.scheme, "https")
        XCTAssertEqual(link.alternatives.map(\.absoluteString), ["https://192.0.2.10:18663"])
        XCTAssertNil(link.pinSet(for: link.url), "reverse-proxy primary URL with IP alt must stay on system trust")
        XCTAssertEqual(link.pinSet(for: URL(string: "https://192.0.2.10:18663")!)?.primary.base64URL, fp)
    }

    func testDuplicateFPNextIsNormalizedToNil() throws {
        let link = try PairLink.parse("persona://pair?url=https%3A%2F%2F192.0.2.10%3A18663&token=jp_a&fp=\(fp)&fp_next=\(fp)").get()
        XCTAssertEqual(link.pin?.base64URL, fp)
        XCTAssertNil(link.pinNext)
    }

    func testUnpinnedLinkTriesOnlyItsURL() throws {
        let link = try PairLink.parse("persona://pair?url=http%3A%2F%2F192.0.2.10%3A18662&token=jp_a").get()
        XCTAssertEqual(link.candidates.map(\.absoluteString), ["http://192.0.2.10:18662"])
    }

    func testRejectsBrokenLinks() {
        XCTAssertEqual(failure("https://example.com/pair?token=x"), .notAPairLink)
        XCTAssertEqual(failure("persona://pair?token=jp_a"), .missingURL)
        XCTAssertEqual(failure("persona://pair?url=http%3A%2F%2Fh&"), .missingToken)
        XCTAssertEqual(failure("persona://pair?url=ftp%3A%2F%2Fh&token=jp_a"), .badURL)
        XCTAssertEqual(failure("persona://pair?url=http%3A%2F%2Fh&token=jp_a&fp=short"), .badPin)
        XCTAssertEqual(failure("persona://pair?url=http%3A%2F%2Fh&token=jp_a&fp=\(fp)&fp_next=bad"), .badPin)
        XCTAssertEqual(PairLink.Failure.badPin.code, "bad_pin")
    }

    private func failure(_ raw: String) -> PairLink.Failure? {
        if case let .failure(f) = PairLink.parse(raw) { return f }
        return nil
    }
}

final class HubPinTests: XCTestCase {
    private static let p256DER = Data(base64Encoded:
        "MIIBTTCB9KADAgECAgEBMAoGCCqGSM49BAMCMBwxGjAYBgNVBAMTEXAyNTYudGVzdC5pbnZhbGlkMB4XDTI2MDEwMTAwMDAwMFoXDTM2MDEwMTAwMDAwMFowHDEaMBgGA1UEAxMRcDI1Ni50ZXN0LmludmFsaWQwWTATBgcqhkjOPQIBBggqhkjOPQMBBwNCAAS6k2npXYwRolMyAsIl6KRe6PtKMQCXIWamo0JVYjyot1X43ajScW8uu9r7yDfwHtSvDf7mNq9bXBvY6YQp5UJToycwJTAOBgNVHQ8BAf8EBAMCB4AwEwYDVR0lBAwwCgYIKwYBBQUHAwEwCgYIKoZIzj0EAwIDSAAwRQIgV6J8eKDwc9oYC73RYtECvAMGbvpthDOrRQjIdSum2Y0CIQDIyXqChymh8v2BJyQLmCwS3tw/wy3a7rEQ/oGDHtShyA==")!
    private static let p384DER = Data(base64Encoded:
        "MIIBizCCARGgAwIBAgIBATAKBggqhkjOPQQDAzAcMRowGAYDVQQDExFwMzg0LnRlc3QuaW52YWxpZDAeFw0yNjAxMDEwMDAwMDBaFw0zNjAxMDEwMDAwMDBaMBwxGjAYBgNVBAMTEXAzODQudGVzdC5pbnZhbGlkMHYwEAYHKoZIzj0CAQYFK4EEACIDYgAEfHs5Y3BvffvBN3+OwVmCIUUotd7/XV5bRXeOTXWj9gHF1lguohR3tb6i3px6XQU2n9O9sR9Fby4CZxKiSvSmbG9y5n4dzqwyxGO+47fuJvGlqW1BUOKGXKYhfJvDTg9AoycwJTAOBgNVHQ8BAf8EBAMCB4AwEwYDVR0lBAwwCgYIKwYBBQUHAwEwCgYIKoZIzj0EAwMDaAAwZQIxAK0h0tP51ldr3qt4JZzKD7gi6M1sI0um7HnCfF6d84Hwv0IcBtgRYlMDZM6IhINNIgIwDm2DnqEghWWkPl4/A7Avvh5gtqhxnD7iGtJGmDHW7Q7Tr/Bwelqyh7tG5cY/HuGX")!
    private static let rsa2048DER = Data(base64Encoded:
        "MIIC4DCCAcigAwIBAgIBATANBgkqhkiG9w0BAQsFADAfMR0wGwYDVQQDExRyc2EyMDQ4LnRlc3QuaW52YWxpZDAeFw0yNjAxMDEwMDAwMDBaFw0zNjAxMDEwMDAwMDBaMB8xHTAbBgNVBAMTFHJzYTIwNDgudGVzdC5pbnZhbGlkMIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEAuQZVBrWRG8MVyqcRQFH1SIRc6kmWW6A7gnjwkTOzrLL91L2SRF/cN1MnymGD0MlwNnjQZOQKi2E2pYiS/bGYJrrcPJVpHw0CaCVPfWatGFetKZuDEn6If1WAar55HLROQEqDGyB6sJReW4jbEpEShvokh1muEDtqnpcrkiNiFvVYCpKIqqa1dUtgkI1QuH4i/4ZoHean0hZFeOFgueqe6TyMSdqLiiNQMkgjv/3Imd/Hl79JVOGOaLBMetHbQomwlZMEuGuxnVOWvLEbQGD3YFGBFv/za+rpegBNg0dgjaXF9JT796gAhpOte1lgq2EcIX8Eu/GuSZpjju75Fh9G7wIDAQABoycwJTAOBgNVHQ8BAf8EBAMCB4AwEwYDVR0lBAwwCgYIKwYBBQUHAwEwDQYJKoZIhvcNAQELBQADggEBAHpFTRbvdKpfkstkEcUpkVRHzSwkjHR4cuegDx7opMcZ3DCtI0fynB9bwqGsIGqeJbU3FeQ+8e17rvlRybSmmutH5Z0OAlsoh+SnIAOfM1DEfoIcSdgQA0wpNkflv7LGimY8F1QAilHQe/hfQ25oD3Z+wCUUGUIpSavpshmg1+qSmXYRDeOsSRKZGj43Vb+wbH+20Nfl3/Qr6jVxRqMAE0u8iO3SuiR8PC4DdFdZpfNGh42K+d8GNv/aqrVADLWsMds2FMyNjjg2vNru658xjXmPI0HH2zIYxOx3SXBM9y7uBXut02UZNHXWsk+0IaEtz0L1J5cl9/WO2DOUd6hYly8=")!

    private static func makeTrust(der: Data) throws -> SecTrust {
        let cert = try XCTUnwrap(SecCertificateCreateWithData(nil, der as CFData))
        var trust: SecTrust?
        XCTAssertEqual(SecTrustCreateWithCertificates(cert, SecPolicyCreateSSL(true, nil), &trust), errSecSuccess)
        return try XCTUnwrap(trust)
    }

    private static func makeChallenge(host: String, port: Int, trust: SecTrust) -> URLAuthenticationChallenge {
        final class FakeSpace: URLProtectionSpace, @unchecked Sendable {
            private let _trust: SecTrust
            init(host: String, port: Int, trust: SecTrust) {
                self._trust = trust
                super.init(host: host, port: port, protocol: "https", realm: nil, authenticationMethod: NSURLAuthenticationMethodServerTrust)
            }
            required init?(coder: NSCoder) { fatalError("unused") }
            override var serverTrust: SecTrust? { _trust }
        }
        final class DummySender: NSObject, URLAuthenticationChallengeSender {
            func use(_ credential: URLCredential, for challenge: URLAuthenticationChallenge) {}
            func continueWithoutCredential(for challenge: URLAuthenticationChallenge) {}
            func cancel(_ challenge: URLAuthenticationChallenge) {}
        }
        return URLAuthenticationChallenge(
            protectionSpace: FakeSpace(host: host, port: port, trust: trust),
            proposedCredential: nil,
            previousFailureCount: 0,
            failureResponse: nil,
            error: nil,
            sender: DummySender()
        )
    }

    func testExtractsAlgorithmAgnosticSPKIPinsFromDERAndSecTrust() throws {
        let p256 = try XCTUnwrap(HubPin.certificate(der: Self.p256DER))
        let p384 = try XCTUnwrap(HubPin.certificate(der: Self.p384DER))
        let rsa = try XCTUnwrap(HubPin.certificate(der: Self.rsa2048DER))
        XCTAssertEqual(p256.base64URL, "43YZE9hfQiS_lt5Jcl-UeAT3jQvIioSjYYBWEGfG5wY")
        XCTAssertEqual(p384.base64URL, "aAXjxfewbLJxAa-suB36yp9z_YhkdaS6yagRIamlOB0")
        XCTAssertEqual(rsa.base64URL, "pFKJn0Cj7FqAz-MRi9q8lQnD7Q941dYssUoObAX7pSA")
        XCTAssertEqual(HubPin(base64URL: p256.base64URL), p256)
        XCTAssertNil(HubPin(base64URL: "AAAA"))
        XCTAssertNil(HubPin.certificate(der: Data(Self.p256DER.prefix(40))))

        let p384Trust = try Self.makeTrust(der: Self.p384DER)
        let rsaTrust = try Self.makeTrust(der: Self.rsa2048DER)
        XCTAssertTrue(p384.matches(p384Trust))
        XCTAssertTrue(rsa.matches(rsaTrust))
        XCTAssertFalse(p256.matches(rsaTrust))
    }

    func testPinnedSessionDelegateValidatesDualPinOnSessionAndTaskChallenges() throws {
        let p256 = try XCTUnwrap(HubPin.certificate(der: Self.p256DER))
        let p384 = try XCTUnwrap(HubPin.certificate(der: Self.p384DER))
        let origin = URL(string: "https://192.0.2.10:18663")!
        let delegate = PinnedSessionDelegate(pinSet: SPKIPinSet(primary: p256.spki, next: p384.spki), pinnedOrigin: origin)

        let trustPrimary = try Self.makeTrust(der: Self.p256DER)
        let trustNext = try Self.makeTrust(der: Self.p384DER)
        let trustWrong = try Self.makeTrust(der: Self.rsa2048DER)
        let dummySession = URLSession(configuration: .ephemeral)
        defer { dummySession.finishTasksAndInvalidate() }
        let dummyTask = dummySession.dataTask(with: origin)

        func askSession(_ challenge: URLAuthenticationChallenge) -> URLSession.AuthChallengeDisposition {
            var got: URLSession.AuthChallengeDisposition = .rejectProtectionSpace
            delegate.urlSession(dummySession, didReceive: challenge) { disposition, _ in got = disposition }
            return got
        }
        func askTask(_ challenge: URLAuthenticationChallenge) -> URLSession.AuthChallengeDisposition {
            var got: URLSession.AuthChallengeDisposition = .rejectProtectionSpace
            delegate.urlSession(dummySession, task: dummyTask, didReceive: challenge) { disposition, _ in got = disposition }
            return got
        }

        XCTAssertEqual(askSession(Self.makeChallenge(host: "192.0.2.10", port: 18663, trust: trustPrimary)), .useCredential)
        XCTAssertEqual(askTask(Self.makeChallenge(host: "192.0.2.10", port: 18663, trust: trustNext)), .useCredential)
        XCTAssertEqual(askSession(Self.makeChallenge(host: "192.0.2.10", port: 18663, trust: trustWrong)), .cancelAuthenticationChallenge)
        XCTAssertEqual(askTask(Self.makeChallenge(host: "192.0.2.10", port: 18663, trust: trustWrong)), .cancelAuthenticationChallenge)
        XCTAssertEqual(askTask(Self.makeChallenge(host: "other.example.com", port: 443, trust: trustWrong)), .performDefaultHandling)

        // Concurrent in-place pin rotation on URLSessionTransport must not crash or invalidate live session.
        let transport = URLSessionTransport(pinSet: SPKIPinSet(primary: p256.spki), pinnedOrigin: origin)
        DispatchQueue.concurrentPerform(iterations: 20) { i in
            transport.updatePinSet(i.isMultiple(of: 2) ? SPKIPinSet(primary: p256.spki, next: p384.spki) : SPKIPinSet(primary: p384.spki))
        }
    }

    func testHubPinAndAccountCodableRemainBackwardCompatible() throws {
        let p256 = try XCTUnwrap(HubPin.certificate(der: Self.p256DER))
        // Legacy saved HubAccount JSON: pin encoded as {"digest": "<std-base64>"} and no pinNext key.
        let legacyJSON = """
        {"url":"https://192.0.2.10:18663","hubID":"h1","pin":{"digest":"\(p256.digest.base64EncodedString())"},"token":"jd_1","credentialID":"c1","deviceName":"Mac"}
        """
        let decoded = try JSONDecoder().decode(HubAccount.self, from: Data(legacyJSON.utf8))
        XCTAssertEqual(decoded.pin, p256)
        XCTAssertNil(decoded.pinNext)
        // Single-value base64url string also decodes cleanly.
        let stringPinJSON = "\"\(p256.base64URL)\""
        XCTAssertEqual(try JSONDecoder().decode(HubPin.self, from: Data(stringPinJSON.utf8)), p256)
    }
}
