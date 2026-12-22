import Foundation
import Testing
@testable import Persona
import PersonaWire

/// A hub's `GET …/file/download` as `http.ServeContent` answers it (hub/download.go): Content-Length, a strong ETag,
/// `Range: bytes=N-` with `If-Range` (a 206 when the ETag still matches, the whole new file otherwise), 416 past the
/// end. Each file can cut the connection after a number of bytes, change, or answer with an error status.
private final class RangeHub: URLProtocol, @unchecked Sendable {
    struct File {
        var body: Data
        var etag: String
        /// The next answers end with a lost connection after this many body bytes, one entry per answer.
        var cuts: [Int] = []
        /// The next answers are this status, one entry per answer.
        var statuses: [Int] = []
        /// Ends the next answer cleanly this many bytes short of its Content-Length.
        var short: Int?
        /// Splits the body into this many writes with a pause between them (progress reports).
        var slices = 1
        /// Answers 206 from this offset whatever the Range said, once.
        var wrongStart: Int?
    }

    struct Seen: Equatable {
        var range: String?
        var ifRange: String?
        var encoding: String?
        var sent: Int
    }

    private static let lock = NSLock()
    nonisolated(unsafe) private static var files: [String: File] = [:]
    nonisolated(unsafe) private static var seen: [String: [Seen]] = [:]

    static func put(_ name: String, _ file: File) { lock.withLock { files[name] = file; seen[name] = [] } }
    static func change(_ name: String, _ edit: (inout File) -> Void) { lock.withLock { edit(&files[name]!) } }
    static func requests(_ name: String) -> [Seen] { lock.withLock { seen[name] ?? [] } }

    override class func canInit(with request: URLRequest) -> Bool { request.url?.host == "dl.invalid" }
    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }

    override func startLoading() {
        let name = URLComponents(url: request.url!, resolvingAgainstBaseURL: false)?.queryItems?.first { $0.name == "path" }?.value ?? ""
        let (file, status, cut, short, wrongStart) = Self.lock.withLock { () -> (File?, Int?, Int?, Int?, Int?) in
            guard var file = Self.files[name] else { return (nil, nil, nil, nil, nil) }
            let status = file.statuses.isEmpty ? nil : file.statuses.removeFirst()
            let cut = status == nil && !file.cuts.isEmpty ? file.cuts.removeFirst() : nil
            let short = status == nil ? file.short : nil
            if short != nil { file.short = nil }
            let wrong = status == nil ? file.wrongStart : nil
            if wrong != nil { file.wrongStart = nil }
            Self.files[name] = file
            return (file, status, cut, short, wrong)
        }
        guard let file else { return answer(404, ["Content-Type": "application/json"], Data(#"{"error":"not found"}"#.utf8), name: name) }
        if let status { return answer(status, ["Content-Type": "application/json"], Data(#"{"error":"computer away"}"#.utf8), name: name) }
        let size = file.body.count
        var start = 0
        var code = 200
        if let range = request.value(forHTTPHeaderField: "Range"), range.hasPrefix("bytes="), range.hasSuffix("-"),
           let from = Int(range.dropFirst(6).dropLast()) {
            let ifRange = request.value(forHTTPHeaderField: "If-Range")
            if ifRange == nil || ifRange == file.etag {
                guard from < size else { return answer(416, ["Content-Range": "bytes */\(size)"], Data(), name: name) }
                start = from
                code = 206
            }
        }
        if let wrongStart {
            start = wrongStart
            code = 206
        }
        var headers = ["Content-Type": "video/mp4", "ETag": file.etag, "Accept-Ranges": "bytes", "Content-Length": String(size - start)]
        if code == 206 { headers["Content-Range"] = "bytes \(start)-\(size - 1)/\(size)" }
        var body = file.body.subdata(in: start..<size)
        if let short { body = body.prefix(max(0, body.count - short)) }
        if let cut { body = body.prefix(cut) }
        Self.lock.withLock {
            Self.seen[name, default: []].append(Seen(range: request.value(forHTTPHeaderField: "Range"),
                                                     ifRange: request.value(forHTTPHeaderField: "If-Range"),
                                                     encoding: request.value(forHTTPHeaderField: "Accept-Encoding"), sent: body.count))
        }
        let response = HTTPURLResponse(url: request.url!, statusCode: code, httpVersion: "HTTP/1.1", headerFields: headers)!
        client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
        let slice = max(1, body.count / max(1, file.slices))
        var offset = 0
        while offset < body.count {
            let end = min(body.count, offset + slice)
            client?.urlProtocol(self, didLoad: body.subdata(in: offset..<end))
            offset = end
            if file.slices > 1 { Thread.sleep(forTimeInterval: 0.03) }
        }
        if cut != nil {
            // As on a network: the bytes that came are handed on before the connection is found gone (a failure right
            // after them drops what URLSession has not delivered yet).
            Thread.sleep(forTimeInterval: 0.1)
            client?.urlProtocol(self, didFailWithError: URLError(.networkConnectionLost))
        } else {
            client?.urlProtocolDidFinishLoading(self)
        }
    }

    private func answer(_ status: Int, _ headers: [String: String], _ body: Data, name: String) {
        Self.lock.withLock { Self.seen[name, default: []].append(Seen(range: request.value(forHTTPHeaderField: "Range"), sent: 0)) }
        let response = HTTPURLResponse(url: request.url!, statusCode: status, httpVersion: "HTTP/1.1", headerFields: headers)!
        client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
        client?.urlProtocol(self, didLoad: body)
        client?.urlProtocolDidFinishLoading(self)
    }

    override func stopLoading() {}
}

private extension RangeHub.Seen {
    init(range: String?, sent: Int) { self.init(range: range, ifRange: nil, encoding: nil, sent: sent) }
}

/// Reports as `download` gives them.
private final class Reports: @unchecked Sendable {
    private let lock = NSLock()
    private var list: [(Int64, Int64)] = []
    func add(_ received: Int64, _ total: Int64) { lock.withLock { list.append((received, total)) } }
    var all: [(Int64, Int64)] { lock.withLock { list } }
}

/// `APIClient.download` keeps what it got and goes on from there (#37542, `ResumableDownload.swift`).
@MainActor @Suite(.serialized)
struct ResumableDownloadTests {
    private let folder: URL

    init() throws {
        folder = FileManager.default.temporaryDirectory.appendingPathComponent("resumable-" + UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        DownloadParts.directory = folder.appendingPathComponent("parts", isDirectory: true)
        DownloadRetry.backoff = .milliseconds(20)
    }

    private var api: APIClient {
        let configuration = URLSessionConfiguration.ephemeral
        configuration.protocolClasses = [RangeHub.self]
        return APIClient(config: ServerConfig(url: URL(string: "http://dl.invalid")!, token: "fixture-token"),
                         session: URLSession(configuration: configuration))
    }

    private static let route = "/api/v1/machines/example-node/file/download"

    private func body(_ size: Int, seed: UInt8 = 1) -> Data {
        Data((0..<size).map { UInt8(truncatingIfNeeded: $0 &* 31 &+ Int(seed)) })
    }

    private func fetch(_ name: String, reports: Reports = Reports()) async throws -> Data {
        let dest = folder.appendingPathComponent(UUID().uuidString + "-" + name)
        try await api.download(Self.route, query: ["path": name, "cwd": ""], to: dest) { reports.add($0, $1) }
        return try Data(contentsOf: dest)
    }

    private func kept(_ name: String) async -> DownloadParts.Kept? {
        await api.keptDownload(Self.route, query: ["path": name, "cwd": ""])
    }

    /// Starts a download of `name` (whose first answer is cut), waits until that answer is in the part and the download
    /// waits to try again, and cancels it there.
    private func cutAndCancel(_ name: String) async throws {
        DownloadRetry.backoff = .seconds(30)
        defer { DownloadRetry.backoff = .milliseconds(20) }
        let task = Task { try await fetch(name) }
        while RangeHub.requests(name).isEmpty { try await Task.sleep(for: .milliseconds(5)) }
        try await Task.sleep(for: .milliseconds(300))
        task.cancel()
        await #expect(throws: (any Error).self) { try await task.value }
        #expect(RangeHub.requests(name).count == 1)
    }

    @Test func progressMovesAsTheBodyArrivesAndEndsAtTheTotal() async throws {
        let data = body(400_000)
        RangeHub.put("whole.mp4", .init(body: data, etag: "\"r1\"", slices: 10))
        let reports = Reports()
        #expect(try await fetch("whole.mp4", reports: reports) == data)
        let got = reports.all
        #expect(got.count >= 3, "a report at the start, some on the way and one at the end, not one when it is all there")
        #expect(got.allSatisfy { $0.1 == Int64(data.count) })
        #expect(zip(got, got.dropFirst()).allSatisfy { $0.0 <= $1.0 }, "never goes back")
        #expect(got.contains { $0.0 > 0 && $0.0 < Int64(data.count) })
        #expect(got.last?.0 == Int64(data.count))
        let sent = RangeHub.requests("whole.mp4")
        #expect(sent.count == 1 && sent[0].range == nil && sent[0].encoding == "identity")
    }

    @Test func aCutConnectionGoesOnFromTheKeptBytes() async throws {
        let data = body(300_000)
        RangeHub.put("cut.mp4", .init(body: data, etag: "\"r1\"", cuts: [120_000]))
        #expect(try await fetch("cut.mp4") == data)
        let sent = RangeHub.requests("cut.mp4")
        #expect(sent.map(\.range) == [nil, "bytes=120000-"])
        #expect(sent[1].ifRange == "\"r1\"")
        #expect(sent.reduce(0) { $0 + $1.sent } == data.count, "nothing downloaded twice")
        #expect(await kept("cut.mp4") == nil, "a finished download keeps nothing")
    }

    @Test func aChangedFileStartsOverAndIsNeverJoined() async throws {
        let old = body(200_000, seed: 1), new = body(250_000, seed: 9)
        RangeHub.put("changed.mp4", .init(body: old, etag: "\"r1\"", cuts: [80_000]))
        // The cut answer's bytes reach the part; then the file changes before the next try.
        let task = Task { try await fetch("changed.mp4") }
        while RangeHub.requests("changed.mp4").isEmpty { try await Task.sleep(for: .milliseconds(5)) }
        RangeHub.change("changed.mp4") { $0.body = new; $0.etag = "\"r2\"" }
        #expect(try await task.value == new)
        let sent = RangeHub.requests("changed.mp4")
        #expect(sent.count == 2 && sent[1].range == "bytes=80000-" && sent[1].ifRange == "\"r1\"")
        #expect(sent[1].sent == new.count, "the hub sent the new file whole")
    }

    @Test func aCancelledDownloadKeepsItsBytesAndTheNextOneGoesOn() async throws {
        let data = body(500_000)
        RangeHub.put("cancel.mp4", .init(body: data, etag: "\"r1\"", cuts: [200_000]))
        try await cutAndCancel("cancel.mp4")
        let left = try #require(await kept("cancel.mp4"))
        #expect(left == DownloadParts.Kept(received: 200_000, total: Int64(data.count), etag: "\"r1\""))
        #expect(try await fetch("cancel.mp4") == data)
        #expect(RangeHub.requests("cancel.mp4").last?.range == "bytes=200000-")
    }

    @Test func aRestartingHubIsTriedAgain() async throws {
        let data = body(100_000)
        RangeHub.put("restart.mp4", .init(body: data, etag: "\"r1\"", statuses: [503, 502]))
        #expect(try await fetch("restart.mp4") == data)
        #expect(RangeHub.requests("restart.mp4").count == 3)
    }

    @Test func afterTheTriesItSaysHowFarItGotAndTheNextDownloadGoesOn() async throws {
        let data = body(300_000)
        RangeHub.put("gave-up.mp4", .init(body: data, etag: "\"r1\"", cuts: [100_000, 0, 0, 0]))
        do {
            _ = try await fetch("gave-up.mp4")
            Issue.record("expected the download to stop")
        } catch let error as DownloadInterrupted {
            #expect(error.received == 100_000 && error.total == Int64(data.count))
        }
        #expect(RangeHub.requests("gave-up.mp4").count == 1 + DownloadRetry.limit)
        #expect(try await fetch("gave-up.mp4") == data)
        #expect(RangeHub.requests("gave-up.mp4").last?.range == "bytes=100000-")
    }

    @Test func aBodyShortOfItsLengthIsNotAFile() async throws {
        let data = body(100_000)
        RangeHub.put("short.mp4", .init(body: data, etag: "\"r1\"", short: 10))
        #expect(try await fetch("short.mp4") == data)
        let sent = RangeHub.requests("short.mp4")
        #expect(sent.count == 2 && sent[1].range == "bytes=99990-")
    }

    @Test func keptBytesPastTheEndStartOver() async throws {
        let data = body(100_000)
        RangeHub.put("past.mp4", .init(body: data, etag: "\"r1\"", cuts: [60_000]))
        try await cutAndCancel("past.mp4")
        RangeHub.change("past.mp4") { $0.body = data.prefix(50_000) } // same ETag, now shorter than what is kept
        #expect(try await fetch("past.mp4") == data.prefix(50_000))
        #expect(RangeHub.requests("past.mp4").map(\.range) == [nil, "bytes=60000-", nil])
    }

    @Test func aRangeThatDoesNotContinueTheKeptBytesStartsOver() async throws {
        let data = body(100_000)
        RangeHub.put("wrong.mp4", .init(body: data, etag: "\"r1\"", cuts: [40_000]))
        try await cutAndCancel("wrong.mp4")
        RangeHub.change("wrong.mp4") { $0.wrongStart = 30_000 }
        #expect(try await fetch("wrong.mp4") == data)
        #expect(RangeHub.requests("wrong.mp4").map(\.range) == [nil, "bytes=40000-", nil])
    }

    @Test func aMissingFileFailsAndKeepsNothing() async throws {
        let data = body(100_000)
        RangeHub.put("gone.mp4", .init(body: data, etag: "\"r1\"", cuts: [40_000]))
        try await cutAndCancel("gone.mp4")
        #expect(await kept("gone.mp4") != nil)
        RangeHub.change("gone.mp4") { $0.statuses = [404] }
        await #expect(throws: APIError.self) { try await fetch("gone.mp4") }
        #expect(await kept("gone.mp4") == nil)
    }

    @Test func twoDownloadsOfOneFileDoNotShareAPart() async throws {
        let data = body(400_000)
        RangeHub.put("twice.mp4", .init(body: data, etag: "\"r1\"", slices: 8))
        async let first = fetch("twice.mp4")
        async let second = fetch("twice.mp4")
        let (a, b) = try await (first, second)
        #expect(a == data && b == data)
        let names = try FileManager.default.contentsOfDirectory(atPath: DownloadParts.directory.path)
        #expect(names.isEmpty, "nothing left behind: \(names)")
    }

    @Test func oldAndOverBudgetPartsGo() throws {
        let dir = DownloadParts.directory
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        let old = dir.appendingPathComponent("old.part"), fresh = dir.appendingPathComponent("fresh.part")
        try Data(count: 10).write(to: old)
        try Data(#"{"etag":"\"x\"","total":20}"#.utf8).write(to: dir.appendingPathComponent("old.json"))
        try Data(count: 10).write(to: fresh)
        try Data("{}".utf8).write(to: dir.appendingPathComponent("orphan.json"))
        try FileManager.default.setAttributes([.modificationDate: Date().addingTimeInterval(-8 * 24 * 3600)], ofItemAtPath: old.path)
        DownloadParts.prune(now: Date())
        let names = Set(try FileManager.default.contentsOfDirectory(atPath: dir.path))
        #expect(names == ["fresh.part"])
    }

    @Test func contentRangeParsesOnlyWholeRanges() throws {
        let range = try #require(DownloadParts.contentRange("bytes 10-99/100"))
        #expect(range.first == 10 && range.last == 99 && range.total == 100)
        #expect(DownloadParts.contentRange("bytes */100") == nil)
        #expect(DownloadParts.contentRange("bytes 10-100/100") == nil)
        #expect(DownloadParts.contentRange("items 1-2/3") == nil)
    }
}
