import Foundation
import os
import Testing
@testable import Persona
import PersonaWire

/// The address of a local of a function that is never inlined: how far down the stack the caller is (#12624).
@inline(never) private nonisolated func stackAddress() -> UInt {
    var mark = 0
    return withUnsafeMutablePointer(to: &mark) { UInt(bitPattern: $0) }
}

private nonisolated func currentThreadID() -> UInt64 {
    var id: UInt64 = 0
    pthread_threadid_np(nil, &id)
    return id
}

/// How far below `depth(_:)` a closure that calls `mark()` runs. Only calls on the measuring thread count: other tests'
/// requests may call the same closure meanwhile.
private nonisolated final class StackProbe: Sendable {
    private struct State: Sendable {
        var thread: UInt64 = 0
        var top: UInt = 0
        var used: UInt?
    }

    private let state = OSAllocatedUnfairLock(initialState: State())

    func mark() {
        let here = stackAddress(), thread = currentThreadID()
        state.withLock { s in
            if s.thread == thread, s.top > here { s.used = s.top - here }
        }
    }

    /// The bytes of stack between here and `mark()` while `call` runs, or nil when `call` did not reach `mark()`.
    func depth(_ call: () -> Void) -> UInt? {
        let top = stackAddress(), thread = currentThreadID()
        state.withLock { $0 = State(thread: thread, top: top) }
        call()
        return state.withLock { s in
            defer { s.thread = 0 }
            return s.used
        }
    }
}

/// The Sentry SDK's way out (#35649, docs/apple/ios.md "Sentry SDK"): what an envelope keeps when it leaves the phone,
/// what each server answer tells the SDK, the trace header, the options' privacy switches, and the app's own reports
/// while the SDK has them.
struct SDKTelemetryTests {
    private let bundleID = "com.example.persona"

    // MARK: Envelopes

    /// An envelope: the header line, then each item's header line (with its length, or none) and payload.
    private func envelope(_ header: [String: Any], _ items: [(header: [String: Any], payload: Data, withLength: Bool)]) -> Data {
        var out = try! JSONSerialization.data(withJSONObject: header)
        out.append(0x0A)
        for item in items {
            var h = item.header
            if item.withLength { h["length"] = item.payload.count }
            out.append(try! JSONSerialization.data(withJSONObject: h))
            out.append(0x0A)
            out.append(item.payload)
            out.append(0x0A)
        }
        return out
    }

    private func json(_ o: [String: Any]) -> Data { try! JSONSerialization.data(withJSONObject: o) }

    /// The envelope's header and its items as (type, payload object), reading each length as the server does.
    private func read(_ data: Data) throws -> (header: [String: Any], items: [(String, [String: Any])]) {
        var r = try #require(SDKEnvelope.Reader(data))
        let first = r.line() ?? Data()
        let header = try #require(try JSONSerialization.jsonObject(with: first) as? [String: Any])
        var items: [(String, [String: Any])] = []
        while let line = r.line(), !line.isEmpty {
            let h = try #require(try JSONSerialization.jsonObject(with: line) as? [String: Any])
            let length = try #require(h["length"] as? Int)
            let bytes = r.bytes(length)
            let payload = try #require(bytes)
            r.skipNewline()
            let body = try #require(try JSONSerialization.jsonObject(with: payload) as? [String: Any])
            items.append((h["type"] as? String ?? "", body))
        }
        return (header, items)
    }

    private var event: [String: Any] {
        [
            "event_id": "0123456789abcdef0123456789abcdef", "level": "fatal", "platform": "cocoa",
            "user": ["id": "8C3F-INSTALL"], "server_name": "box", "request": ["url": "https://example.com/x?q=1"],
            "contexts": ["app": ["app_identifier": bundleID, "device_app_hash": "abcdef", "app_name": "Persona", "app_build": "406"],
                         "device": ["model": "iPhone19,7", "name": "Ann's iPhone"],
                         "culture": ["timezone": "Asia/Shanghai", "locale": "zh_CN", "is_24_hour_format": true, "calendar": "GregorianCalendar"]],
            "exception": ["values": [[
                "type": "EXC_CRASH", "value": "\(bundleID) died at /private/var/containers/Bundle/Application/1F2E/Persona.app/Persona",
                "stacktrace": ["frames": [["package": "/private/var/containers/Bundle/Application/1F2E/Persona.app/Persona",
                                           "instruction_addr": "0x1"]]],
            ]]],
            "threads": ["values": [["id": 0, "stacktrace": ["frames": [["package": "/usr/lib/system/libsystem_kernel.dylib"]]]]]],
            "debug_meta": ["images": [["code_file": "/private/var/containers/Bundle/Application/1F2E/Persona.app/Persona",
                                       "debug_id": "70b89f27-1634-3580-a695-57cdb41d7743"]]],
            "breadcrumbs": ["values": [
                ["category": "navigation", "type": "navigation", "data": ["screen": "agents", "title": "Ann's notes"]],
                ["category": "touch", "message": "buttonTapped:", "data": ["title": "Send to Ann"]],
                ["category": "console", "message": "secret"],
                ["category": "ui.lifecycle", "data": ["screen": "UIHostingController", "title": "Chat with Ann"]],
                ["category": "persona.check", "message": "new_chat_check from=main"],
            ]],
            "spans": [["op": "http.client", "description": "GET https://example.com/api/v1/machines/studio"],
                      ["op": "file.read", "description": "/private/var/mobile/x"], ["op": "ui.load", "description": "ChatView"]],
        ]
    }

    @Test func anEventLeavesWithoutIDsPathsTextOrAnAddress() throws {
        let data = envelope(["event_id": "e", "dsn": "https://k@h/1", "trace": ["trace_id": "t", "user_id": "u", "public_key": "k"]],
                            [(["type": "event"], json(event), true)])
        let (header, items) = try read(try #require(SDKEnvelope.scrubbed(data, bundleID: bundleID)))
        #expect(header["dsn"] == nil)
        #expect((header["trace"] as? [String: Any])?.keys.sorted() == ["public_key", "trace_id"])
        let e = try #require(items.first?.1)
        #expect(items.count == 1 && items.first?.0 == "event")
        #expect(e["user"] == nil && e["server_name"] == nil && e["request"] as? [String: String] == ["url": "/:id"])
        let contexts = try #require(e["contexts"] as? [String: [String: Any]])
        #expect(contexts["app"]?.keys.sorted() == ["app_build", "app_name"])
        #expect(contexts["device"]?.keys.sorted() == ["model"])
        #expect(contexts["culture"] == nil)
        let exception = try #require((e["exception"] as? [String: Any])?["values"] as? [[String: Any]]).first
        #expect(exception?["value"] as? String == "<app> died at Persona")
        let frame = try #require(((exception?["stacktrace"] as? [String: Any])?["frames"] as? [[String: Any]])?.first)
        #expect(frame["package"] as? String == "Persona" && frame["instruction_addr"] as? String == "0x1")
        let image = try #require(((e["debug_meta"] as? [String: Any])?["images"] as? [[String: Any]])?.first)
        #expect(image["code_file"] as? String == "Persona" && image["debug_id"] != nil)
        let raw = String(decoding: try #require(SDKEnvelope.scrubbed(data, bundleID: bundleID)), as: UTF8.self)
        for gone in ["Ann", "8C3F", "1F2E", bundleID, "secret", "example.com", "studio", "/private/var", "Asia/Shanghai", "zh_CN"] {
            #expect(!raw.contains(gone), "\(gone)")
        }
    }

    @Test func breadcrumbsKeepScreensAndTheAppsOwnMarksOnly() throws {
        let data = envelope(["event_id": "e"], [(["type": "event"], json(event), true)])
        let scrubbed = try #require(SDKEnvelope.scrubbed(data, bundleID: bundleID))
        let e = try #require(try read(scrubbed).items.first?.1)
        let crumbs = try #require((e["breadcrumbs"] as? [String: Any])?["values"] as? [[String: Any]])
        #expect(crumbs.map { $0["category"] as? String } == ["navigation", "ui.lifecycle", "persona.check"])
        #expect(crumbs[0]["data"] as? [String: String] == ["screen": "agents"])
        #expect(crumbs[1]["data"] as? [String: String] == ["screen": "UIHostingController"])
        #expect(crumbs[2]["message"] as? String == "new_chat_check from=main")
        let spans = try #require(e["spans"] as? [[String: Any]])
        #expect(spans.map { $0["op"] as? String } == ["http.client", "file.read", "ui.load"])
        #expect(spans.map { $0["description"] as? String } == ["GET /api/v1/machines/:id", "file.read", "ChatView"])
    }

    // MARK: Requests, files and the network (#36371)

    @Test func aRequestLeavesAsItsMethodRouteStatusAndSizesOnly() throws {
        let transaction: [String: Any] = [
            "type": "transaction", "transaction": "ChatView", "contexts": ["trace": ["op": "ui.load"]],
            "spans": [
                ["op": "http.client", "description": "POST https://hub.example.com:8443/api/v1/sessions/mac-1/abc/messages?draft=hi#x",
                 "data": ["url": "https://hub.example.com:8443/api/v1/sessions/mac-1/abc/messages", "http.query": "draft=hi",
                          "http.fragment": "x", "http.request.method": "POST", "http.response.status_code": 202,
                          "server.address": "hub.example.com", "blocked_main_thread": false],
                 "tags": ["peer": "hub.example.com"]],
                ["op": "file.write", "description": "/private/var/mobile/Containers/Data/Application/1F2E/Library/Caches/chat-images/Ann's trip.JPG",
                 "data": ["file.path": "/private/var/mobile/x/Ann's trip.JPG", "file.size": 2048, "blocked_main_thread": true]],
                ["op": "db.sql.query", "description": "SELECT * FROM notes WHERE title = 'Ann'", "data": ["db.system": "SQLite"]],
            ],
            "breadcrumbs": [
                ["category": "http", "type": "http", "data": ["url": "https://hub.example.com/api/v1/todos?since=9", "method": "GET",
                                                              "status_code": 200, "request_body_size": 0, "response_body_size": 4096,
                                                              "reason": "OK"]],
                ["category": "device.connectivity", "type": "connectivity", "data": ["connectivity": "cellular"]],
                ["category": "persona.network", "data": ["state": "online", "connectivity": "cellular", "expensive": "yes",
                                                        "constrained": "no", "ssid": "Ann's Wi-Fi"]],
            ],
        ]
        let data = envelope(["event_id": "e"], [(["type": "transaction"], json(transaction), true)])
        let scrubbed = try #require(SDKEnvelope.scrubbed(data, bundleID: bundleID))
        let t = try #require(try read(scrubbed).items.first?.1)
        let spans = try #require(t["spans"] as? [[String: Any]])
        #expect(spans[0]["description"] as? String == "POST /api/v1/sessions/:id/:id/messages")
        let request = try #require(spans[0]["data"] as? [String: Any])
        #expect(request.keys.sorted() == ["blocked_main_thread", "http.request.method", "http.response.status_code", "url"])
        #expect(request["url"] as? String == "/api/v1/sessions/:id/:id/messages" && spans[0]["tags"] == nil)
        #expect(spans[1]["description"] as? String == "*.jpg")
        #expect((spans[1]["data"] as? [String: Any])?.keys.sorted() == ["blocked_main_thread", "file.size"])
        #expect(spans[2]["description"] as? String == "db.sql.query")
        let crumbs = try #require((t["breadcrumbs"] as? [String: Any])?["values"] as? [[String: Any]] ?? t["breadcrumbs"] as? [[String: Any]])
        #expect(crumbs.map { $0["category"] as? String } == ["http", "device.connectivity", "persona.network"])
        let http = try #require(crumbs[0]["data"] as? [String: Any])
        #expect(http.keys.sorted() == ["method", "request_body_size", "response_body_size", "status_code", "url"])
        #expect(http["url"] as? String == "/api/v1/todos" && http["response_body_size"] as? Int == 4096)
        #expect(crumbs[2]["data"] as? [String: String] == ["state": "online", "connectivity": "cellular", "expensive": "yes", "constrained": "no"])
        let raw = String(decoding: scrubbed, as: UTF8.self)
        for gone in ["hub.example.com", "8443", "draft", "mac-1", "Ann", "1F2E", "/private/var", "notes"] {
            #expect(!raw.contains(gone), "\(gone)")
        }
    }

    @Test func aFailedRequestsEventKeepsItsRouteMethodStatusAndSizeOnly() throws {
        let event: [String: Any] = [
            "event_id": "0123456789abcdef0123456789abcdef", "level": "error", "message": ["formatted": "HTTP Client Error with status code: 502"],
            "request": ["url": "https://hub.example.com/api/v1/sessions/mac-1/abc/items", "method": "get", "query_string": "after=9",
                        "headers": ["Authorization": "Bearer secret"], "cookies": "s=1", "fragment": "x"],
            "contexts": ["response": ["status_code": 502, "body_size": 12, "headers": ["Set-Cookie": "s=1"], "cookies": "s=1"]],
        ]
        let data = envelope(["event_id": "e"], [(["type": "event"], json(event), true)])
        let scrubbed = try #require(SDKEnvelope.scrubbed(data, bundleID: bundleID))
        let e = try #require(try read(scrubbed).items.first?.1)
        #expect(e["request"] as? [String: String] == ["url": "/api/v1/sessions/:id/:id/items", "method": "GET"])
        #expect((e["contexts"] as? [String: Any])?["response"] as? [String: Int] == ["status_code": 502, "body_size": 12])
        let raw = String(decoding: scrubbed, as: UTF8.self)
        for gone in ["hub.example.com", "secret", "after=9", "s=1", "mac-1"] { #expect(!raw.contains(gone), "\(gone)") }
    }

    @Test func aProfileLeavesWithFileNamesOnly() throws {
        let chunk: [String: Any] = [
            "chunk_id": "c1", "profiler_id": "p1", "platform": "cocoa", "release": "persona-ios@1.0+1",
            "debug_meta": ["images": [["code_file": "/private/var/containers/Bundle/Application/1F2E/Persona.app/Persona", "debug_id": "d"]]],
            "profile": ["frames": [["instruction_addr": "0x1", "package": "/private/var/containers/Bundle/Application/1F2E/Persona.app/Persona"]],
                        "samples": [], "stacks": [],
                        "thread_metadata": ["259": ["name": "\(bundleID).queue"]]],
        ]
        let data = envelope(["event_id": "e"], [(["type": "profile_chunk"], json(chunk), true)])
        let scrubbed = try #require(SDKEnvelope.scrubbed(data, bundleID: bundleID))
        let items = try read(scrubbed).items
        #expect(items.map(\.0) == ["profile_chunk"])
        let raw = String(decoding: scrubbed, as: UTF8.self)
        for gone in ["1F2E", "/private/var", bundleID] { #expect(!raw.contains(gone), "\(gone)") }
        #expect(raw.contains("\"Persona\"") && raw.contains("<app>.queue"))
    }

    @Test func aRouteTemplateKeepsTheAPIsWordsOnly() {
        #expect(SDKEnvelope.urlTemplate("https://hub.example.com/api/v1/sessions/mac-1/abc/items?after=9#x") == "/api/v1/sessions/:id/:id/items")
        #expect(SDKEnvelope.urlTemplate("/api/v1/todos") == "/api/v1/todos")
        #expect(SDKEnvelope.urlTemplate("https://hub.example.com/api/v1") == "/api/v1")
        #expect(SDKEnvelope.urlTemplate("https://cdn.example.com/avatars/ann.png") == "/:id/:id")
        #expect(SDKEnvelope.urlTemplate("https://hub.example.com/persona/api/v1/sessions/m/s") == "/api/v1/sessions/:id/:id")
    }

    @Test func aRequestToTheHubBecomesASpanWithTheWebsNamesAndNoAddress() throws {
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        var m = SDKRequests.Metrics(start: t0, end: t0 + 0.8)
        m.tries = 2
        m.times = ["fetch_start": t0, "request_start": t0 + 0.1, "response_start": t0 + 0.6, "response_end": t0 + 0.8]
        m.sizes = ["http.response.body.size": 2_000, "http.response.body.decoded_size": 9_000]
        m.protocolName = "h2"
        m.flags = ["network.connection.reused": true, "network.connection.cellular": true]
        let url = URL(string: "https://hub.example.com:8443/persona/api/v1/sessions/mac-1/abc/items?after=9")!
        let r = try #require(SDKRequests.request(method: "get", url: url, status: 200, error: nil, metrics: m))
        #expect(r.name == "GET /api/v1/sessions/:id/:id/items")
        #expect(r.start == t0 && r.end == t0 + 0.8 && !r.failed)
        #expect(r.numbers["http.response.status_code"] == 200 && r.numbers["http.request.tries"] == 2)
        #expect(r.numbers["http.request.response_start"] == (t0 + 0.6).timeIntervalSince1970)
        #expect(r.numbers["http.response.body.decoded_size"] == 9_000 && r.numbers["http.error_code"] == nil)
        #expect(r.words["network.protocol.name"] == "http" && r.words["network.protocol.version"] == "2")
        #expect(r.words["http.response_delivery_type"] == "network" && r.flags["network.connection.reused"] == true)
        let all = "\(r.name) \(r.words.values.joined(separator: " "))"
        for gone in ["hub.example.com", "8443", "after", "mac-1", "abc"] { #expect(!all.contains(gone), "\(gone)") }

        let offline = try #require(SDKRequests.request(method: "POST", url: URL(string: "https://h.example/api/v1/todos")!, status: nil,
                                                       error: URLError(.notConnectedToInternet), metrics: SDKRequests.Metrics(start: t0, end: t0 + 0.01)))
        #expect(offline.failed && offline.numbers["http.response.status_code"] == 0 && offline.numbers["http.error_code"] == -1009)
        #expect(SDKRequests.request(method: "GET", url: URL(string: "https://h.example/api/v1/sessions")!, status: 503, error: nil,
                                    metrics: SDKRequests.Metrics(start: t0, end: t0 + 1))?.failed == true)
    }

    @Test func aMeasuredRequestsSpanKeepsItsTimesSizesAndConnectionOnTheWayOut() throws {
        let measured: [String: Any] = [
            "url.path": "/api/v1/sessions/:id/:id/items", "http.request.method": "GET", "http.response.status_code": 200,
            "http.request.fetch_start": 1_800_000_000.25, "http.request.response_start": 1_800_000_000.75,
            "http.response.body.size": 2_000, "http.response.body.decoded_size": 9_000, "network.protocol.version": "2",
            "network.connection.reused": true, "http.request.tries": 1, "http.response_delivery_type": "network",
        ]
        let batch: [String: Any] = ["type": "transaction", "transaction": "http.requests", "contexts": ["trace": ["op": "http.batch"]],
                                    "spans": [["op": "http.client", "description": "GET /api/v1/sessions/:id/:id/items", "data": measured]]]
        let data = envelope(["event_id": "e"], [(["type": "transaction"], json(batch), true)])
        let scrubbed = try #require(SDKEnvelope.scrubbed(data, bundleID: bundleID))
        let t = try #require(try read(scrubbed).items.first?.1)
        let span = try #require((t["spans"] as? [[String: Any]])?.first)
        #expect(span["description"] as? String == "GET /api/v1/sessions/:id/:id/items")
        #expect((span["data"] as? [String: Any])?.keys.sorted() == measured.keys.sorted())
    }

    @Test func theAppsOwnReportsAreNeverMeasured() {
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        for path in ["/api/v1/telemetry/envelope", "/base/api/v1/telemetry/envelope", "/api/v1/error-reports"] {
            #expect(SDKRequests.request(method: "POST", url: URL(string: "https://h.example\(path)")!, status: 200, error: nil,
                                        metrics: SDKRequests.Metrics(start: t0, end: t0 + 1)) == nil, "\(path)")
        }
        #expect(SDKRequests.request(method: "GET", url: URL(string: "https://h.example/api/v1/x")!, status: 200, error: nil,
                                    metrics: SDKRequests.Metrics(start: nil, end: nil)) == nil)
        #expect(SDKRequests.protocolParts("http/1.1") == ("http", "1.1"))
        #expect(SDKRequests.protocolParts("h3") == ("http", "3"))
        #expect(SDKRequests.protocolParts("spdy/3; evil") == ("other", nil))
    }

    @Test func theNetworkPathIsTaggedInWordsAndADropNamesItsCause() {
        let wifi = SDKLink.Path(up: true, transport: .wifi, expensive: false, constrained: false)
        #expect(wifi.tags == ["net.state": "online", "net.interface": "wifi", "net.expensive": "no", "net.constrained": "no"])
        let cell = SDKLink.Path(up: true, transport: .cellular, expensive: true, constrained: true)
        #expect(cell.tags["net.interface"] == "cellular" && cell.tags["net.expensive"] == "yes" && cell.tags["net.constrained"] == "yes")
        #expect(SDKLink.Path(up: false, transport: .wifi, expensive: false, constrained: false).tags["net.interface"] == "none")
        #expect(SDKLink.cause(restart: true, offline: 5) == "restart")
        #expect(SDKLink.cause(restart: false, offline: 0.5) == "offline")
        #expect(SDKLink.cause(restart: false, offline: 0) == "other")
        let t0 = Date(timeIntervalSince1970: 1_000)
        let stretches: [(Date, Date?)] = [(t0, t0 + 10), (t0 + 20, t0 + 30), (t0 + 50, nil)]
        #expect(SDKLink.overlap(stretches, from: t0 + 5, to: t0 + 55) == 20) // 5 + 10 + 5
        #expect(SDKLink.overlap(stretches, from: t0 + 11, to: t0 + 19) == 0)
    }

    @Test func sessionsLoseTheInstallIDAndOtherItemsAreDropped() throws {
        let session: [String: Any] = ["sid": "s1", "did": "8C3F-INSTALL", "status": "ok", "attrs": ["release": "persona-ios@1.0+1"]]
        let aggregates: [String: Any] = ["aggregates": [["started": "2026-12-19T00:00:00Z", "did": "8C3F", "exited": 1]],
                                         "attrs": ["release": "r"]]
        let data = envelope(["sent_at": "now"], [
            (["type": "attachment", "filename": "screenshot.png"], Data("png".utf8), true),
            (["type": "session"], json(session), false), // no length: up to the newline
            (["type": "replay_video"], Data("v".utf8), true),
            (["type": "sessions"], json(aggregates), true),
            (["type": "client_report"], json(["discarded_events": [["reason": "ratelimit_backoff", "category": "error", "quantity": 1]]]), true),
        ])
        let items = try read(try #require(SDKEnvelope.scrubbed(data, bundleID: bundleID))).items
        #expect(items.map(\.0) == ["session", "sessions", "client_report"])
        #expect(items[0].1["did"] == nil && items[0].1["sid"] as? String == "s1" && items[0].1["attrs"] != nil)
        #expect((items[1].1["aggregates"] as? [[String: Any]])?.first?["did"] == nil)
        #expect((items[1].1["aggregates"] as? [[String: Any]])?.first?["exited"] as? Int == 1)
    }

    @Test func whatIsNotAnEnvelopeIsNotSent() {
        #expect(SDKEnvelope.scrubbed(Data(), bundleID: nil) == nil)
        #expect(SDKEnvelope.scrubbed(Data("not json\n".utf8), bundleID: nil) == nil)
        #expect(SDKEnvelope.scrubbed(Data("{}\n{\"type\":\"event\",\"length\":99}\n{}".utf8), bundleID: nil) == nil)
    }

    /// `data` as a gzip member: the header (with a file name when `named`), raw DEFLATE, and a trailer the reader
    /// does not check.
    private func gzip(_ data: Data, named: Bool = false) throws -> Data {
        var out = Data([0x1F, 0x8B, 8, named ? 0x08 : 0, 0, 0, 0, 0, 0, 3])
        if named { out.append(contentsOf: Array("envelope".utf8) + [0]) }
        out.append(try (data as NSData).compressed(using: .zlib) as Data)
        out.append(contentsOf: [UInt8](repeating: 0, count: 8))
        return out
    }

    @Test func aGzippedEnvelopeIsReadAndSentPlain() async throws {
        let plain = envelope(["event_id": "e"], [(["type": "session"], json(["sid": "s", "did": "d"]), true)])
        #expect(SDKEnvelope.gunzipped(try gzip(plain)) == plain)
        #expect(SDKEnvelope.gunzipped(try gzip(plain, named: true)) == plain)
        #expect(SDKEnvelope.gunzipped(plain) == nil)

        let hub = FakeHub()
        hub.on("POST", SDKTelemetry.path, json: #"{"enabled":true}"#)
        #expect(await SDKTelemetry.send(try gzip(plain), encoding: "gzip", via: hub.client) == .response(200, [:]))
        let sent = try #require(hub.sent("POST", SDKTelemetry.path).first?.body)
        #expect(try read(sent).items.first?.1["did"] == nil)
    }

    // MARK: Answers

    @Test func eachServerAnswerTellsTheSDKToDeleteWaitOrKeep() {
        #expect(SDKTelemetry.answer(status: 200, headers: [:]) == .response(200, [:]))
        #expect(SDKTelemetry.answer(status: 204, headers: ["X": "y"]) == .response(200, [:]))
        let limits = ["Retry-After": "30", "X-Sentry-Rate-Limits": "30::organization", "Set-Cookie": "x"]
        #expect(SDKTelemetry.answer(status: 429, headers: limits)
            == .response(429, ["Retry-After": "30", "X-Sentry-Rate-Limits": "30::organization"]))
        for refused in [400, 413, 415, 422] { #expect(SDKTelemetry.answer(status: refused, headers: [:]) == .response(refused, [:])) }
        for kept in [0, 401, 403, 404, 408, 500, 502, 503] { #expect(SDKTelemetry.answer(status: kept, headers: [:]) == .retry, "\(kept)") }
    }

    @Test func withoutAServerOrThroughAFailingOneTheEnvelopeIsKept() async {
        let plain = envelope(["event_id": "e"], [(["type": "session"], json(["sid": "s"]), true)])
        #expect(await SDKTelemetry.send(plain, encoding: nil, via: nil) == .retry)
        let hub = FakeHub()
        hub.on("POST", SDKTelemetry.path) { _ in throw APIError(status: 502, message: "backend down") }
        #expect(await SDKTelemetry.send(plain, encoding: nil, via: hub.client) == .retry)
        let refusing = FakeHub()
        refusing.on("POST", SDKTelemetry.path) { _ in throw APIError(status: 422, message: "refused") }
        #expect(await SDKTelemetry.send(plain, encoding: nil, via: refusing.client) == .response(422, [:]))
        #expect(await SDKTelemetry.send(Data("x".utf8), encoding: "gzip", via: hub.client) == .response(400, [:]))
    }

    // MARK: Trace

    @Test func theTraceHeaderIsW3CsOrNone() {
        let trace = "0af7651916cd43dd8448eb211c80319c", span = "b7ad6b7169203331"
        #expect(SDKTelemetry.traceparent(trace: trace, span: span, sampled: true) == "00-\(trace)-\(span)-01")
        #expect(SDKTelemetry.traceparent(trace: trace, span: span, sampled: false) == "00-\(trace)-\(span)-00")
        #expect(SDKTelemetry.traceparent(trace: trace.uppercased(), span: span, sampled: true) == nil)
        #expect(SDKTelemetry.traceparent(trace: String(repeating: "0", count: 32), span: span, sampled: true) == nil)
        #expect(SDKTelemetry.traceparent(trace: trace, span: "b7ad", sampled: true) == nil)
    }

    /// Every request to the hub reads `RequestClientMetadata.traceparent` while the SDK runs (#36196). As the bare
    /// state of a lock it came back from each read wrapped in two more thunks: after a few thousand requests one call
    /// overflowed a thread's 512 KB stack and the app crashed.
    @Test func readingTheTraceparentDoesNotDeepenTheNextCall() throws {
        let previous = RequestClientMetadata.traceparent
        defer { RequestClientMetadata.traceparent = previous }
        let probe = StackProbe()
        RequestClientMetadata.traceparent = { @Sendable in
            probe.mark()
            return nil
        }
        let first = try #require(probe.depth { _ = RequestClientMetadata.traceparent?() })
        let metadata = RequestClientMetadata(version: "1.0.0+1")
        var request = URLRequest(url: URL(string: "https://hub.invalid/api/v1/sessions")!)
        for _ in 0..<2000 { metadata.apply(to: &request) }
        let later = try #require(probe.depth { _ = RequestClientMetadata.traceparent?() })
        // Unchanged it is 0; each read used to add two thunk frames (2000 reads: well over 100 KB).
        #expect(later <= first + 1024, "one call through the traceparent grew from \(first) to \(later) bytes after 2000 requests")
    }

    // MARK: Options

    #if os(iOS)
    @Test func theOptionsTurnOnWhatTheSDKOffersAndKeepScreenshotsReplaysAndPIIOff() {
        let o = SDKTelemetry.optionValues()
        #expect(o["dsn"] == SDKTelemetry.dsn && o["urlSession"] == "app")
        #expect(o["release"]?.hasPrefix("persona-ios@") == true && o["release"]?.contains("+") == true)
        for off in ["sendDefaultPii", "attachScreenshot", "attachViewHierarchy", "propagateTraceparent", "memoryIntrospection", "logs"] {
            #expect(o[off] == "false", "\(off)")
        }
        #expect(o["replaySession"] == "0.0" && o["replayOnError"] == "0.0" && o["tracePropagationTargets"] == "0")
        for on in ["appHangTracking", "crashHandler", "watchdogTerminations", "sessions", "networkBreadcrumbs", "failedRequests",
                   "networkTracking", "fileIOTracing", "userInteractionTracing", "coreDataTracing", "fullDisplay", "profiling",
                   "allThreads"] {
            #expect(o[on] == "true", "\(on)")
        }
    }
    #endif

    // MARK: The app's own reports

    private func queue(handOff: ErrorReports.HandOff) -> ErrorReportQueue {
        ErrorReportQueue(directory: URL.temporaryDirectory.appending(path: "sdk-reports-" + UUID().uuidString), handOff: handOff)
    }

    @Test func whileTheSDKHasTheReportsWhatIsWrittenGoesToItAndNothingIsKept() {
        let taken = OSAllocatedUnfairLock<[String]>(initialState: [])
        let handOff = ErrorReports.HandOff { report in taken.withLock { $0.append(report.kind) } }
        let q = queue(handOff: handOff)
        #expect(!q.write(ErrorReports.report(kind: "log", level: "warning", message: "new_chat_check from=main")))
        #expect(!q.write(ErrorReports.report(kind: "crash", level: "fatal", message: "EXC_CRASH")))
        #expect(q.pending().isEmpty && q.handedOff)
        #expect(taken.withLock { $0 } == ["log", "crash"])
        handOff.take = nil
        #expect(q.write(ErrorReports.report(kind: "log", level: "warning", message: "again")) && q.pending().count == 1)
    }

    /// Every report the app writes and every MetricKit check reads the hand-off (#36196): reading it leaves the next
    /// call as deep as the first.
    @Test func readingTheHandOffDoesNotDeepenTheNextReport() throws {
        let probe = StackProbe()
        let handOff = ErrorReports.HandOff { @Sendable _ in probe.mark() }
        let report = ErrorReports.report(kind: "log", level: "warning", message: "probe")
        let first = try #require(probe.depth { handOff.take?(report) })
        let q = queue(handOff: handOff)
        for _ in 0..<2000 {
            q.write(report)
            _ = q.sdkMayRun
        }
        let later = try #require(probe.depth { handOff.take?(report) })
        #expect(later <= first + 1024, "one report through the hand-off grew from \(first) to \(later) bytes after 2000 reads")
        #expect(q.pending().isEmpty)
    }

    @Test func whileTheSDKHasTheReportsTheQueueIsNotSent() async {
        let handOff = ErrorReports.HandOff()
        let q = queue(handOff: handOff)
        q.write(ErrorReports.report(kind: "exception", level: "error", message: "before"))
        handOff.take = { _ in }
        let hub = FakeHub()
        hub.on("POST", ErrorReports.path, json: #"{"enabled":true,"accepted":1,"dropped":0}"#)
        let result = await ErrorReportSender(queue: q).flush(features: [ErrorReports.feature], api: hub.client)
        #expect(result == ErrorReportSender.Result(kept: 1))
        #expect(hub.sent("POST", ErrorReports.path).isEmpty && q.pending().count == 1)
    }

    // MARK: Before the SDK starts

    @Test func theProcessesThatStartedTheSDKAreTheNewestFifty() {
        let file = URL.temporaryDirectory.appending(path: "sdk-processes-" + UUID().uuidString)
        for pid in Int32(1)...Int32(60) { SDKProcesses.note(pid, file: file) }
        SDKProcesses.note(7, file: file) // again: it moves to the end
        #expect(SDKProcesses.started(60, file: file) && SDKProcesses.started(7, file: file))
        #expect(!SDKProcesses.started(5, file: file))
        #expect(!SDKProcesses.started(1, file: URL.temporaryDirectory.appending(path: "none-" + UUID().uuidString)))
    }

    @Test func whileTheSDKIsToRunMetricKitKeepsOnlyACrashOfAProcessThatNeverStartedIt() {
        let taken = OSAllocatedUnfairLock<[String]>(initialState: [])
        let handOff = ErrorReports.HandOff { report in taken.withLock { $0.append(report.kind) } }
        let expected = OSAllocatedUnfairLock(initialState: true)
        let q = ErrorReportQueue(directory: URL.temporaryDirectory.appending(path: "sdk-mk-" + UUID().uuidString),
                                 handOff: handOff, sdkExpected: expected)
        let processes = URL.temporaryDirectory.appending(path: "sdk-processes-" + UUID().uuidString)
        SDKProcesses.note(812, file: processes)
        let reporter = MetricKitReporter(queue: q, sdkProcesses: processes)
        func diagnostic(_ kind: MetricKitReports.Diagnostic.Kind, pid: Int32) -> MetricKitReports.Diagnostic {
            var d = MetricKitReports.Diagnostic(kind: kind, callStackTree: Data(#"{"callStacks":[]}"#.utf8), time: Date())
            d.pid = pid
            d.duration = 3
            d.signal = 9
            return d
        }
        reporter.keep(diagnostic(.crash, pid: 812)) // it started the SDK: the SDK's own
        reporter.keep(diagnostic(.hang, pid: 900)) // the SDK's MetricKit integration has it
        reporter.keep(diagnostic(.crash, pid: 900)) // died before its first frame: kept, and handed to the SDK
        #expect(taken.withLock { $0 } == ["crash"])
        #expect(q.pending().isEmpty)
    }

    @Test func whatTheAppKeptBeforeTheSDKStartedGoesToItAndLeavesTheQueue() {
        let q = ErrorReportQueue(directory: URL.temporaryDirectory.appending(path: "sdk-kept-" + UUID().uuidString),
                                 handOff: ErrorReports.HandOff(), sdkExpected: OSAllocatedUnfairLock(initialState: false))
        q.write(ErrorReports.report(kind: "crash", level: "fatal", message: "NSRangeException"))
        q.write(ErrorReports.report(kind: "log", level: "warning", message: "new_chat_check from=main"))
        #expect(q.pending().count == 2)
        SDKTelemetry.forwardKept(queue: q)
        #expect(q.pending().isEmpty)
    }

    #if os(iOS)
    @Test func aCrashReportBecomesAnEventTheDSYMsSymbolicate() throws {
        var r = ErrorReports.report(kind: "crash", level: "fatal", message: "EXC_CRASH (SIGKILL)",
                                    exceptions: [ExtensionErrorException(type: "EXC_CRASH (SIGKILL)", value: "code 0",
                                                                         frames: [ExtensionErrorFrame(function: "Persona + 16", module: "Persona",
                                                                                                      inApp: true, address: "0x100000010")])])
        r.release = "1.0.0"
        r.build = "406"
        r.tags = ["mechanism": "metrickit"]
        r.images = [ExtensionErrorImage(name: "Persona", uuid: "70b89f27-1634-3580-a695-57cdb41d7743", address: "0x100000000", size: 4096)]
        let e = SDKTelemetry.eventValues(r)
        #expect(e["level"] as? String == "fatal" && e["release"] as? String == "persona-ios@1.0.0+406" && e["dist"] as? String == "406")
        let exception = try #require(((e["exception"] as? [String: Any])?["values"] as? [[String: Any]])?.first)
        #expect(exception["type"] as? String == "EXC_CRASH (SIGKILL)" && exception["value"] as? String == "code 0")
        #expect((exception["mechanism"] as? [String: Any])?["type"] as? String == "metrickit")
        let frame = try #require(((exception["stacktrace"] as? [String: Any])?["frames"] as? [[String: Any]])?.first)
        #expect(frame["instruction_addr"] as? String == "0x100000010" && frame["in_app"] as? Bool == true)
        let image = try #require(((e["debug_meta"] as? [String: Any])?["images"] as? [[String: Any]])?.first)
        #expect(image["debug_id"] as? String == "70b89f27-1634-3580-a695-57cdb41d7743" && image["image_addr"] as? String == "0x100000000")
        #expect((e["tags"] as? [String: String])?["kind"] == "crash")
    }
    #endif
}
