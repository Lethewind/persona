import XCTest
import PersonaWire
@testable import PersonaMacKit

final class MockTransport: HubTransporting {
    var requests: [URLRequest] = []
    var answers: [(Int, String)]

    init(_ answers: [(Int, String)]) { self.answers = answers }

    func send(_ request: URLRequest) async throws -> (Data, HTTPURLResponse) {
        requests.append(request)
        guard !answers.isEmpty else { throw HubError.unreachable("no answer") }
        let (status, body) = answers.removeFirst()
        if status == 0 { throw HubError.unreachable("down") }
        let response = HTTPURLResponse(url: request.url!, statusCode: status, httpVersion: nil, headerFields: nil)!
        return (Data(body.utf8), response)
    }
}

final class HubClientTests: XCTestCase {
    func testSidebarOmissionsOnlyReadEntryPreferences() async throws {
        let transport = MockTransport([
            (200, #"{"pages":{"hidden":["todos"]},"sidebar_omitted":["settings","inbox"]}"#),
            (200, #"{"pages":{"hidden":["inbox"]}}"#),
        ])
        let client = HubClient(base: URL(string: "https://hub.example.com")!, token: "t", transport: transport)
        let omitted = try await client.sidebarOmissions()
        XCTAssertEqual(omitted, ["inbox"])
        XCTAssertEqual(transport.requests.first?.url?.path, "/api/v1/navigation")
        let legacy = try await client.sidebarOmissions()
        XCTAssertEqual(legacy, [])
    }

    func testPlacementReadUsesThePublicRouteAndOptsIntoInvalidations() async throws {
        let transport = MockTransport([(503, #"{"code":"assistant_offline"}"#)])
        let client = HubClient(base: URL(string: "https://hub.example.com")!, token: "t", transport: transport)
        do {
            _ = try await client.get(UIPlacementHello.path)
            XCTFail("offline layout owner succeeded")
        } catch let error as HubError {
            XCTAssertEqual(error.code, "assistant_offline")
        }
        let request = try XCTUnwrap(transport.requests.first)
        XCTAssertEqual(request.httpMethod, "GET")
        XCTAssertEqual(request.url?.path, "/api/v1/navigation/placements")
        XCTAssertNil(request.value(forHTTPHeaderField: "X-Persona-Manager"))
        XCTAssertTrue(MacClientFeatures.socket.contains(UIPlacementHello.feature))
    }

    func testPlacementPatchSendsTheNamedEnvelopeToThePublicOwner() async throws {
        let transport = MockTransport([(409, #"{"code":"revision_conflict","reread":true}"#)])
        let client = HubClient(base: URL(string: "https://hub.example.com")!, token: "t", transport: transport)
        let owner = UIPlacementOwnerRef(kind: .hubPublic, hubScope: "example", managerId: UIPlacementManagerID("layout"))
        let target = UIPlacementTarget(scope: UIPlacementScope("macos:regular"), regionId: UIPlacementRegionID("core/conversation.header"),
                                       id: UIPlacementID("core/conversation.terminal"))
        let patch = UIPlacementPatch(owner: owner, revision: UIPlacementRevision("rev"),
                                     operations: [.setVisibility(.init(target: target, visibility: .more))])
        do {
            _ = try await client.placements(patch)
            XCTFail("a rejected placement patch returned a receipt")
        } catch {
            XCTAssertTrue(error is UIPlacementReader.HTTPFailure)
        }
        let request = try XCTUnwrap(transport.requests.first)
        XCTAssertEqual(request.httpMethod, "PATCH")
        XCTAssertEqual(request.url?.path, UIPlacementHello.path)
        XCTAssertNil(request.value(forHTTPHeaderField: "X-Persona-Manager"))
        let data = try XCTUnwrap(request.httpBody)
        XCTAssertEqual(try JSON.decoder.decode(UIPlacementPatch.self, from: data), patch)
    }

    func testOnlyPublicPlacementsNegotiateTheViewOnReadAndWrite() async throws {
        let transport = MockTransport(Array(repeating: (200, "{}"), count: 4))
        let client = HubClient(base: URL(string: "https://hub.example.com")!, token: "t", transport: transport)
        let hello = UIPlacementHello(features: ["ui_placements_v1", "ui_placements_entry_presentation_v1"], owner: nil)
        let manager = UIPlacementManagerID("assistant")
        for patch in [nil, UIPlacementPatch()] {
            _ = try await client.placements(patch, hello: hello)
            _ = try await client.placements(patch, hello: hello, privateManager: manager)
        }
        let query = "view=ui_placements_entry_presentation_v1"
        XCTAssertEqual(transport.requests.map { $0.url?.query }, [query, nil, query, nil])
        XCTAssertEqual(transport.requests.map(\.httpMethod), ["GET", "GET", "PATCH", "PATCH"])
    }

    func testPrivatePlacementsAndPromptLibraryUseIndependentAssistantRoutes() async throws {
        let transport = MockTransport([(200, "{}"), (200, "{}"), (200, #"{"prompts":[{"id":"p1","name":"Plan","text":"Fill the draft"}]}"#)])
        let client = HubClient(base: URL(string: "https://hub.example.com")!, token: "t", transport: transport)
        let assistant = UIPlacementManagerID("assistant-b")
        let owner = UIPlacementOwnerRef(kind: .assistantPrivate, hubScope: "example", managerId: assistant)
        let entry = SavedPromptPlacement.entry("p1")
        let target = UIPlacementTarget(scope: UIPlacementScope("macos:regular"), regionId: SavedPromptPlacement.region.id, id: entry)
        let patch = UIPlacementPatch(owner: owner, revision: UIPlacementRevision("rev"),
                                     operations: [.setVisibility(.init(target: target, visibility: .pinned))])
        _ = try await client.placements(privateManager: assistant)
        _ = try await client.placements(patch, privateManager: assistant)
        let library = try await client.savedPrompts(for: assistant)
        XCTAssertEqual(library.map(\.id), ["p1"])
        XCTAssertEqual(transport.requests.map { $0.url?.path }, [
            "/api/v1/managers/assistant-b/navigation/placements",
            "/api/v1/managers/assistant-b/navigation/placements",
            "/api/v1/assistant/saved-prompts",
        ])
        XCTAssertEqual(transport.requests.map(\.httpMethod), ["GET", "PATCH", "GET"])
        XCTAssertNil(transport.requests[0].value(forHTTPHeaderField: "X-Persona-Manager"))
        XCTAssertEqual(transport.requests[2].value(forHTTPHeaderField: "X-Persona-Manager"), assistant.rawValue)
        XCTAssertEqual(try JSON.decoder.decode(UIPlacementPatch.self, from: XCTUnwrap(transport.requests[1].httpBody)), patch)
    }

    func testOnlyAPIPathsAreAllowed() {
        XCTAssertTrue(HubClient.isAllowed("/api/v1/sessions"))
        XCTAssertTrue(HubClient.isAllowed("/api/v1/sessions/m/s/screen?lines=60"))
        for bad in ["/api/v2/x", "api/v1/x", "/api/v1/../admin", "/api/v1/%2e%2e/x", "/api/v1/x#y", "/api/v1/http://evil", "/api/v1/a\\b", "/login"] {
            XCTAssertFalse(HubClient.isAllowed(bad), bad)
        }
    }

    func testALinkInAQueryValueIsAllowedButNotInThePath() {
        XCTAssertTrue(HubClient.isAllowed("/api/v1/kb-search?q=https://example.com&results=1"))
        XCTAssertTrue(HubClient.isAllowed("/api/v1/kb/search?q=https://example.com"))
        XCTAssertFalse(HubClient.isAllowed("/api/v1/https://evil.com"))
        XCTAssertFalse(HubClient.isAllowed("/api/v1/x/https://evil.com?q=1"))
        XCTAssertFalse(HubClient.isAllowed("/api/v1/x?q=a#frag"))
        XCTAssertFalse(HubClient.isAllowed("/api/v1/x?q=a\\b"))
        XCTAssertFalse(HubClient.isAllowed("/api/v1/../x?q=https://example.com"))
    }

    func testEveryClientIDIsNew() {
        let ids = (0..<100).map { _ in HubClient.newClientID() }
        XCTAssertFalse(ids.contains(""))
        XCTAssertEqual(Set(ids).count, ids.count)
    }

    func testQueryValuesAreEncoded() throws {
        XCTAssertEqual(HubClient.queryValue("https://example.com/a?b=1&c#d"), "https%3A%2F%2Fexample.com%2Fa%3Fb%3D1%26c%23d")
        XCTAssertEqual(HubClient.queryValue("a b+c"), "a%20b%2Bc")
        XCTAssertEqual(HubClient.queryValue("日记"), "%E6%97%A5%E8%AE%B0")
        let path = "/api/v1/kb-search?q=\(HubClient.queryValue("https://example.com"))&results=1"
        XCTAssertTrue(HubClient.isAllowed(path))
        let client = HubClient(base: URL(string: "https://hub.example.com")!, token: "t", transport: MockTransport([]))
        XCTAssertEqual(try client.url(for: path).absoluteString, "https://hub.example.com/api/v1/kb-search?q=https%3A%2F%2Fexample.com&results=1")
    }

    func testRequestsCarryTheTokenAndJSONBody() async throws {
        let transport = MockTransport([(200, "{\"ok\":true}")])
        let client = HubClient(base: URL(string: "https://hub.example.com/")!, token: "jd_1", transport: transport, language: "ja")
        _ = try await client.post("/api/v1/todos", json: ["title": "x"])
        let request = try XCTUnwrap(transport.requests.first)
        XCTAssertEqual(request.url?.absoluteString, "https://hub.example.com/api/v1/todos")
        XCTAssertEqual(request.value(forHTTPHeaderField: "Authorization"), "Bearer jd_1")
        XCTAssertEqual(request.value(forHTTPHeaderField: "Content-Type"), "application/json")
        XCTAssertEqual(request.value(forHTTPHeaderField: "Accept-Language"), "ja")
    }

    func testErrorsMapToCodes() async {
        let transport = MockTransport([(401, ""), (409, "{\"code\":\"conflict\",\"error\":\"busy\"}")])
        let client = HubClient(base: URL(string: "https://hub.example.com")!, token: "t", transport: transport)
        do { _ = try await client.get("/api/v1/sessions"); XCTFail() } catch { XCTAssertEqual((error as? HubError)?.code, "unauthorized") }
        do { _ = try await client.get("/api/v1/sessions"); XCTFail() } catch { XCTAssertEqual((error as? HubError)?.code, "conflict") }
        do { _ = try await client.get("/etc/passwd"); XCTFail() } catch { XCTAssertEqual((error as? HubError)?.code, "bad_path") }
    }

    func testSocketURLCarriesNoToken() {
        let identity = HubClientIdentity(shortVersion: "1.4.0", build: "52")
        let client = HubClient(base: URL(string: "https://hub.example.com:18663")!, token: "jd_1", transport: MockTransport([]), identity: identity)
        XCTAssertEqual(client.socketURL(features: ["counts_view", "managers"])?.absoluteString,
                       "wss://hub.example.com:18663/api/v1/ws?features=counts_view,managers&client_protocol=2&min_hub_protocol=1&app_build=52")
        XCTAssertEqual(client.socketURL(features: [])?.absoluteString,
                       "wss://hub.example.com:18663/api/v1/ws?client_protocol=2&min_hub_protocol=1&app_build=52")
        let plain = HubClient(base: URL(string: "http://192.0.2.10:18662/persona/")!, token: "jd_1", transport: MockTransport([]), identity: identity)
        XCTAssertEqual(plain.socketURL(features: ["managers"])?.absoluteString,
                       "ws://192.0.2.10:18662/persona/api/v1/ws?features=managers&client_protocol=2&min_hub_protocol=1&app_build=52")
    }

    func testSocketRequestSendsTheTokenInAHeader() throws {
        let identity = HubClientIdentity(shortVersion: "1.4.0", build: "52")
        let client = HubClient(base: URL(string: "https://hub.example.com:18663")!, token: "jd_1+/=",
                               transport: MockTransport([]), language: "ja", identity: identity)
        let request = try XCTUnwrap(client.socketRequest(features: ["counts_view"]))
        XCTAssertEqual(request.url?.absoluteString,
                       "wss://hub.example.com:18663/api/v1/ws?features=counts_view&client_protocol=2&min_hub_protocol=1&app_build=52")
        XCTAssertEqual(request.value(forHTTPHeaderField: "Authorization"), "Bearer jd_1+/=")
        XCTAssertEqual(request.value(forHTTPHeaderField: "Accept-Language"), "ja")
        XCTAssertEqual(request.value(forHTTPHeaderField: "X-Persona-Client"), "macos-app/1.4.0+52")
        XCTAssertEqual(request.value(forHTTPHeaderField: "X-Persona-Client-Protocol"), "2")
        XCTAssertEqual(request.value(forHTTPHeaderField: "X-Persona-Min-Hub-Protocol"), "1")
        XCTAssertEqual(request.value(forHTTPHeaderField: "X-Persona-App-Build"), "52")
        XCTAssertNil(request.value(forHTTPHeaderField: "Sec-WebSocket-Protocol"), "the header alone authenticates, on hubs old and new")
        XCTAssertFalse(request.url?.absoluteString.contains("jd_1") ?? true, "the token stays out of the address")

        client.replaceToken("jd_2")
        let next = try XCTUnwrap(client.socketRequest(features: []))
        XCTAssertEqual(next.value(forHTTPHeaderField: "Authorization"), "Bearer jd_2", "a reconnect uses the current credential")
        XCTAssertEqual(next.url?.query, "client_protocol=2&min_hub_protocol=1&app_build=52")
    }

    func testWebURLKeepsTheQuery() {
        let account = HubAccount(url: URL(string: "https://hub.example.com:18663")!, token: "t", deviceName: "Mac")
        XCTAssertEqual(account.webURL(route: "/todos?view=calendar")?.absoluteString, "https://hub.example.com:18663/todos?view=calendar")
    }

    func testWebURLKeepsTheHubsSubPath() {
        func web(_ base: String, _ route: String) -> String? {
            HubAccount(url: URL(string: base)!, token: "t", deviceName: "Mac").webURL(route: route)?.absoluteString
        }
        XCTAssertEqual(web("https://host.example.com", "/todos/t1"), "https://host.example.com/todos/t1")
        XCTAssertEqual(web("https://host.example.com/", "/todos/t1"), "https://host.example.com/todos/t1")
        XCTAssertEqual(web("https://host.example.com/persona", "/todos/t1"), "https://host.example.com/persona/todos/t1")
        XCTAssertEqual(web("https://host.example.com/persona/", "/todos/t1"), "https://host.example.com/persona/todos/t1")
        XCTAssertEqual(web("https://host.example.com/persona/", "/inbox?view=history"), "https://host.example.com/persona/inbox?view=history")
        XCTAssertEqual(web("https://host.example.com/persona", "kb/projects/a%2Fb?x=1%262"), "https://host.example.com/persona/kb/projects/a%2Fb?x=1%262")
        XCTAssertEqual(web("https://host.example.com/persona", "/"), "https://host.example.com/persona/")
    }
}

final class PairingTests: XCTestCase {
    func testPairingTradesTheTokenAndFallsBackPastADeadAddress() async throws {
        let fp = "43YZE9hfQiS_lt5Jcl-UeAT3jQvIioSjYYBWEGfG5wY"
        let fpNext = "aAXjxfewbLJxAa-suB36yp9z_YhkdaS6yagRIamlOB0"
        let link = try PairLink.parse("persona://pair?url=http%3A%2F%2F192.0.2.10%3A18662&token=jp_a&hub=h1&fp=\(fp)&fp_next=\(fpNext)&tls=18663&alt=https%3A%2F%2Fhub.example.com").get()
        let transport = MockTransport([(0, ""), (200, "{\"id\":\"c1\",\"token\":\"jd_full\",\"role\":\"full\",\"name\":\"Mac\"}")])
        let store = MemoryHubAccountStore()
        var passedPinSets: [SPKIPinSet?] = []
        let account = try await Pairing(store: store, deviceName: "Mac") { pinSet in
            passedPinSets.append(pinSet)
            return transport
        }.pair(link)
        XCTAssertEqual(account.token, "jd_full")
        XCTAssertEqual(account.credentialID, "c1")
        XCTAssertEqual(account.url.absoluteString, "https://192.0.2.10:18663")
        XCTAssertEqual(account.pin?.base64URL, fp)
        XCTAssertEqual(account.pinNext?.base64URL, fpNext)
        XCTAssertEqual(passedPinSets.count, 2)
        XCTAssertNil(passedPinSets[0], "reverse-proxy alt must not receive self-signed pin")
        XCTAssertEqual(passedPinSets[1]?.primary.base64URL, fp)
        XCTAssertEqual(passedPinSets[1]?.next?.base64URL, fpNext)
        XCTAssertEqual(store.load(), account)
        XCTAssertEqual(transport.requests.count, 2)
        let body = try XCTUnwrap(transport.requests.last?.httpBody)
        let json = try XCTUnwrap(JSONSerialization.jsonObject(with: body) as? [String: Any])
        XCTAssertEqual(json["kind"] as? String, "web")
        XCTAssertEqual(transport.requests.last?.value(forHTTPHeaderField: "Authorization"), "Bearer jp_a")
    }

    func testPairingOverReverseProxyAltSavesUnpinnedAccount() async throws {
        let fp = "43YZE9hfQiS_lt5Jcl-UeAT3jQvIioSjYYBWEGfG5wY"
        let link = try PairLink.parse("persona://pair?url=http%3A%2F%2F192.0.2.10%3A18662&token=jp_a&hub=h1&fp=\(fp)&tls=18663&alt=https%3A%2F%2Fhub.example.com").get()
        let transport = MockTransport([(200, "{\"id\":\"c1\",\"token\":\"jd_full\",\"role\":\"full\",\"name\":\"Mac\"}")])
        let store = MemoryHubAccountStore()
        let account = try await Pairing(store: store, deviceName: "Mac") { pinSet in
            XCTAssertNil(pinSet)
            return transport
        }.pair(link)
        XCTAssertEqual(account.url.absoluteString, "https://hub.example.com")
        XCTAssertNil(account.pin)
        XCTAssertNil(account.pinNext)
    }

    func testHubSocketAppliesWSHelloRotationAndRejectsUnknownFP() throws {
        let pinA = try XCTUnwrap(SPKIPin(base64URL: "43YZE9hfQiS_lt5Jcl-UeAT3jQvIioSjYYBWEGfG5wY"))
        let pinB = try XCTUnwrap(SPKIPin(base64URL: "aAXjxfewbLJxAa-suB36yp9z_YhkdaS6yagRIamlOB0"))
        let attacker = try XCTUnwrap(SPKIPin(base64URL: "pFKJn0Cj7FqAz-MRi9q8lQnD7Q941dYssUoObAX7pSA"))
        let client = HubClient(base: URL(string: "https://192.0.2.10:18663")!, token: "jd_1", transport: MockTransport([]))
        let socket = HubSocket(client: client, pinSet: SPKIPinSet(primary: pinA), pinnedOrigin: client.base)
        socket.sendFrame = { _ in }
        var rotations: [SPKIPinSet] = []
        socket.onPinRotation = { rotations.append($0) }

        // Soak: hub announces fp == pinA, fp_next == pinB.
        socket.handleIncomingText("{\"type\":\"hello\",\"protocol\":2,\"min_client_protocol\":1,\"fp\":\"\(pinA.base64URL)\",\"fp_next\":\"\(pinB.base64URL)\"}")
        XCTAssertEqual(rotations, [SPKIPinSet(primary: pinA, next: pinB)])

        // Malformed non-empty fp_next must NOT wipe existing staged pinB.
        socket.connectionLost()
        socket.handleIncomingText("{\"type\":\"hello\",\"protocol\":2,\"min_client_protocol\":1,\"fp\":\"\(pinA.base64URL)\",\"fp_next\":\"corrupt\"}")
        XCTAssertEqual(rotations.count, 1)

        // Reconnect MITM: unknown fp must be ignored.
        socket.connectionLost()
        socket.handleIncomingText("{\"type\":\"hello\",\"protocol\":2,\"min_client_protocol\":1,\"fp\":\"\(attacker.base64URL)\"}")
        XCTAssertEqual(rotations.count, 1)

        // Reconnect cutover: hub now serves pinB, clears fp_next.
        socket.connectionLost()
        socket.handleIncomingText("{\"type\":\"hello\",\"protocol\":2,\"min_client_protocol\":1,\"fp\":\"\(pinB.base64URL)\"}")
        XCTAssertEqual(rotations.last, SPKIPinSet(primary: pinB, next: nil))
    }

    func testSignOutRevokesAndForgets() async {
        let transport = MockTransport([(204, "")])
        let store = MemoryHubAccountStore(HubAccount(url: URL(string: "https://hub.example.com")!, token: "jd", credentialID: "c1", deviceName: "Mac"))
        await Pairing(store: store, deviceName: "Mac") { _ in transport }.signOut()
        XCTAssertNil(store.load())
        XCTAssertEqual(transport.requests.first?.httpMethod, "DELETE")
        XCTAssertEqual(transport.requests.first?.url?.path, "/api/v1/auth/tokens/c1")
    }
}
