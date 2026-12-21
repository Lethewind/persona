import CryptoKit
import Foundation
import Network
import os
import PersonaWire

// A download that keeps the bytes it got and goes on from there (#37542, docs/apple/ios.md「Large downloads」).
//
// `APIClient.download` writes the body into a partial file as it arrives, with a data task and a delegate of its own:
// the async `URLSession.download(for:delegate:)` it used before never calls a task delegate's `didWriteData`, so the
// progress of every large download sat at its start until the whole file was there. The partial file and the ETag and
// total it belongs to stay under Caches/persona-downloads. The next try asks for the rest with
// `Range: bytes=<kept>-` and `If-Range: <ETag>`: a 206 that goes on exactly there is appended; a 200 (the file changed,
// or the server sent all of it) starts the part again, so bytes of two versions of a file are never joined.

/// The partial files of downloads, one per hub group, route and query, under Caches/persona-downloads.
nonisolated enum DownloadParts {
    /// A download's name for its partial file: a hash of the hub group, the route and the query (no credential).
    struct Key: Hashable, Sendable {
        let name: String

        init(group: String, path: String, query: [String: String]) {
            let fields = [group, path] + query.sorted { $0.key < $1.key }.map { "\($0.key)=\($0.value)" }
            name = SHA256.hash(data: Data(fields.joined(separator: "\n").utf8)).prefix(16)
                .map { String(format: "%02x", $0) }.joined()
        }
    }

    /// What the kept bytes of a part belong to.
    struct Meta: Codable, Equatable, Sendable {
        var etag: String
        var total: Int64
    }

    /// Bytes a later try can go on from.
    struct Kept: Equatable, Sendable {
        var received: Int64
        var total: Int64
        var etag: String
    }

    /// Partial files older than this go (each new download looks).
    static let maxAge: TimeInterval = 7 * 24 * 3600
    /// Partial files beyond this many bytes go, oldest first: they are only a head start, and Caches is the system's
    /// to empty anyway (docs/apple/performance.md P11).
    static let budget: Int64 = 4 << 30

    /// Where the parts are; tests point it at a folder of their own.
    static var directory: URL {
        get { root.withLock { $0 } }
        set { root.withLock { $0 = newValue } }
    }

    private static let root = OSAllocatedUnfairLock(initialState: FileManager.default
        .urls(for: .cachesDirectory, in: .userDomainMask)[0].appendingPathComponent("persona-downloads", isDirectory: true))

    private static let active = OSAllocatedUnfairLock(initialState: Set<String>())

    /// The part a download writes, held until `release`. A second download of the same file while the first runs gets a
    /// part of its own that nothing keeps: two writers never share a file.
    static func lease(_ key: Key) -> Lease {
        let claimed = active.withLock { $0.insert(key.name).inserted }
        try? FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
        prune(now: Date())
        return claimed ? Lease(name: key.name, reusable: true) : Lease(name: "once-" + UUID().uuidString, reusable: false)
    }

    /// What a download of `key` would go on from, when nobody is downloading it (a paused card says how far it got).
    static func resumePoint(_ key: Key) -> Kept? {
        guard !active.withLock({ $0.contains(key.name) }) else { return nil }
        return Lease(name: key.name, reusable: true).resumePoint()
    }

    /// Forgets what was kept for `key` (the user cancelled a Save to Files for good).
    static func discard(_ key: Key) {
        guard !active.withLock({ $0.contains(key.name) }) else { return }
        Lease(name: key.name, reusable: true).discard()
    }

    /// Drops parts older than `maxAge`, then the oldest ones beyond `budget`; never one a download holds.
    static func prune(now: Date) {
        let fm = FileManager.default
        let keys: [URLResourceKey] = [.contentModificationDateKey, .fileSizeKey]
        guard let files = try? fm.contentsOfDirectory(at: directory, includingPropertiesForKeys: keys) else { return }
        let held = active.withLock { $0 }
        var parts: [(url: URL, date: Date, size: Int64)] = []
        for url in files where url.pathExtension == "part" {
            let name = url.deletingPathExtension().lastPathComponent
            guard !held.contains(name) else { continue }
            let values = try? url.resourceValues(forKeys: Set(keys))
            let date = values?.contentModificationDate ?? .distantPast
            if now.timeIntervalSince(date) > maxAge || name.hasPrefix("once-") {
                Lease(name: name, reusable: true).discard()
            } else {
                parts.append((url, date, Int64(values?.fileSize ?? 0)))
            }
        }
        var total = parts.reduce(0) { $0 + $1.size }
        for part in parts.sorted(by: { $0.date < $1.date }) where total > budget {
            Lease(name: part.url.deletingPathExtension().lastPathComponent, reusable: true).discard()
            total -= part.size
        }
        for url in files where url.pathExtension == "json" {
            let name = url.deletingPathExtension().lastPathComponent
            if !held.contains(name), !fm.fileExists(atPath: directory.appendingPathComponent(name + ".part").path) {
                try? fm.removeItem(at: url)
            }
        }
    }

    /// One download's partial file and what its bytes belong to.
    final class Lease: Sendable {
        let name: String
        /// False for a second download of a file another one holds: nothing is kept after it.
        let reusable: Bool
        var part: URL { DownloadParts.directory.appendingPathComponent(name + ".part") }
        var meta: URL { DownloadParts.directory.appendingPathComponent(name + ".json") }

        init(name: String, reusable: Bool) {
            self.name = name
            self.reusable = reusable
        }

        /// The kept bytes, when there are some to go on from: an ETag and total were written for them, and there are
        /// fewer than the total.
        func resumePoint() -> Kept? {
            guard reusable, let data = try? Data(contentsOf: meta),
                  let meta = try? JSONDecoder().decode(Meta.self, from: data) else { return nil }
            let size = (try? part.resourceValues(forKeys: [.fileSizeKey]).fileSize).map(Int64.init) ?? 0
            guard size > 0, size < meta.total else { return nil }
            return Kept(received: size, total: meta.total, etag: meta.etag)
        }

        /// A new body from its first byte: the part emptied, its ETag and total written first (when it has both), so
        /// a later try can go on from whatever lands after them.
        func start(etag: String?, total: Int64) throws -> FileHandle {
            try? FileManager.default.removeItem(at: meta)
            guard FileManager.default.createFile(atPath: part.path, contents: nil) else {
                throw CocoaError(.fileWriteUnknown, userInfo: [NSFilePathErrorKey: part.path])
            }
            if reusable, let etag, total > 0 {
                try JSONEncoder().encode(Meta(etag: etag, total: total)).write(to: meta, options: .atomic)
            }
            return try FileHandle(forWritingTo: part)
        }

        /// The rest of a body after the first `offset` bytes: anything past them (a write cut short) is dropped.
        func append(at offset: Int64) throws -> FileHandle {
            let handle = try FileHandle(forWritingTo: part)
            try handle.truncate(atOffset: UInt64(offset))
            try handle.seekToEnd()
            return handle
        }

        /// The whole file to `destination`.
        func finish(to destination: URL) throws {
            try FileManager.default.moveItem(at: part, to: destination)
            try? FileManager.default.removeItem(at: meta)
        }

        func discard() {
            try? FileManager.default.removeItem(at: part)
            try? FileManager.default.removeItem(at: meta)
        }

        /// The download is over: a part nothing keeps goes.
        func release() {
            if !reusable { discard() }
            _ = DownloadParts.active.withLock { $0.remove(name) }
        }
    }

    /// The response's ETag when it is a strong one (only those may go in If-Range).
    static func strongETag(_ response: HTTPURLResponse?) -> String? {
        guard let etag = response?.value(forHTTPHeaderField: "ETag"), etag.hasPrefix("\""), etag.count > 2 else { return nil }
        return etag
    }

    /// `bytes <first>-<last>/<total>` of a 206.
    static func contentRange(_ value: String?) -> (first: Int64, last: Int64, total: Int64)? {
        guard let value, value.hasPrefix("bytes ") else { return nil }
        let parts = value.dropFirst(6).split(separator: "/", maxSplits: 1)
        guard parts.count == 2, let total = Int64(parts[1]) else { return nil }
        let range = parts[0].split(separator: "-", maxSplits: 1)
        guard range.count == 2, let first = Int64(range[0]), let last = Int64(range[1]), first <= last, last < total else { return nil }
        return (first, last, total)
    }
}

/// One request of a download: the body into the lease's part, from `from` on, with progress as it arrives.
nonisolated final class DownloadAttempt: HubOriginRedirects, URLSessionDataDelegate, @unchecked Sendable {
    enum Outcome {
        /// The body ended: `received` bytes in the part, of `total` (-1: not said).
        case done(received: Int64, total: Int64)
        /// The kept bytes cannot be gone on from (416, or a 206 that does not continue them): start from zero.
        case restart
        /// An answer that is not the file (an error status), with the start of its body.
        case refused(Data, URLResponse)
        case failed(any Error)
    }

    /// Bytes reported at most this often (and at the start and the end): a 500 MB download calls `didReceive` tens
    /// of thousands of times (docs/apple/performance.md P7).
    static let reportEvery: Duration = .milliseconds(100)

    private let lease: DownloadParts.Lease
    private let kept: DownloadParts.Kept?
    private let report: @Sendable (Int64, Int64) -> Void
    // Touched only in the session's delegate callbacks, which run one at a time; the continuation is set before the
    // task starts.
    private var handle: FileHandle?
    private var received: Int64 = 0
    private var total: Int64 = -1
    private var refusal: Data?
    private var response: URLResponse?
    private var outcome: Outcome?
    private var reported = ContinuousClock.now
    private var continuation: CheckedContinuation<Outcome, Never>?

    init(lease: DownloadParts.Lease, kept: DownloadParts.Kept?, sameOriginOnly: Bool,
         report: @escaping @Sendable (Int64, Int64) -> Void) {
        self.lease = lease
        self.kept = kept
        self.report = report
        super.init(sameOriginOnly: sameOriginOnly)
    }

    func run(_ request: URLRequest, on session: URLSession) async -> Outcome {
        let task = session.dataTask(with: request)
        task.delegate = self
        return await withTaskCancellationHandler {
            await withCheckedContinuation { continuation in
                self.continuation = continuation
                task.resume()
            }
        } onCancel: {
            task.cancel()
        }
    }

    func urlSession(_ session: URLSession, dataTask: URLSessionDataTask, didReceive response: URLResponse,
                    completionHandler: @escaping @Sendable (URLSession.ResponseDisposition) -> Void) {
        self.response = response
        let http = response as? HTTPURLResponse
        switch http?.statusCode ?? 0 {
        case 206:
            guard let kept, let range = DownloadParts.contentRange(http?.value(forHTTPHeaderField: "Content-Range")),
                  range.first == kept.received, range.last == kept.total - 1, range.total == kept.total,
                  DownloadParts.strongETag(http) == kept.etag else {
                outcome = .restart
                return completionHandler(.cancel)
            }
            open { try lease.append(at: kept.received) }
            received = kept.received
            total = kept.total
        case 200..<300:
            total = response.expectedContentLength
            open { try lease.start(etag: DownloadParts.strongETag(http), total: total) }
        case 416:
            outcome = .restart
            return completionHandler(.cancel)
        default:
            refusal = Data()
        }
        guard outcome == nil else { return completionHandler(.cancel) }
        report(received, total)
        completionHandler(.allow)
    }

    private func open(_ make: () throws -> FileHandle) {
        do { handle = try make() } catch { outcome = .failed(error) }
    }

    func urlSession(_ session: URLSession, dataTask: URLSessionDataTask, didReceive data: Data) {
        if let refusal {
            self.refusal = refusal + data.prefix(max(0, (64 << 10) - refusal.count))
            return
        }
        guard let handle, outcome == nil else { return }
        do {
            try handle.write(contentsOf: data)
        } catch {
            outcome = .failed(error)
            return dataTask.cancel()
        }
        received += Int64(data.count)
        let now = ContinuousClock.now
        if now - reported >= Self.reportEvery {
            reported = now
            report(received, total)
        }
    }

    func urlSession(_ session: URLSession, task: URLSessionTask, didCompleteWithError error: (any Error)?) {
        try? handle?.close()
        handle = nil
        let result: Outcome
        if let outcome {
            result = outcome
        } else if let error {
            result = .failed(error)
        } else if let refusal, let response {
            result = .refused(refusal, response)
        } else {
            report(received, total)
            result = .done(received: received, total: total)
        }
        continuation?.resume(returning: result)
        continuation = nil
    }
}

/// When `APIClient.download` tries again, and how long it waits first.
nonisolated enum DownloadRetry {
    /// Tries after a failure, counted again from the start once a try got more bytes than the last.
    static let limit = 3
    /// How long a try waits for the phone's network to come back before it goes anyway.
    static let networkWait: Duration = .seconds(30)

    /// The kept bytes cannot be gone on from: the next try starts from zero, at once.
    struct Restart: Error {}

    /// The body ended before all the bytes the response said it had.
    struct Short: Error {}

    /// A failure another try may get past: no network, a connection cut midway, a timeout, a hub or computer that is
    /// restarting or away for a moment, a body cut short.
    static func retries(_ error: any Error) -> Bool {
        if error is Restart || error is Short || error.isOffline || error.isTimeout { return true }
        if let api = error as? APIError { return [502, 503, 504].contains(api.status) }
        return false
    }

    /// The first wait, doubled for each failure after it up to four times as long; tests shorten it.
    static var backoff: Duration {
        get { base.withLock { $0 } }
        set { base.withLock { $0 = newValue } }
    }

    private static let base = OSAllocatedUnfairLock<Duration>(initialState: .seconds(2))

    /// The wait before try `failures` + 1: 2, 4, 8 s (a hub restarting is back in seconds), cut short when the phone
    /// had no network and has one again.
    static func pause(after failures: Int, offline: Bool) async throws {
        if offline, await NetworkReturn.wait(atMost: networkWait) == .cameBack { return try Task.checkCancellation() }
        try await Task.sleep(for: backoff * (1 << min(max(failures - 1, 0), 2)))
    }
}

/// A download that stopped with part of the file kept: the next try goes on from there.
nonisolated struct DownloadInterrupted: LocalizedError, Sendable {
    var received: Int64
    var total: Int64

    var errorDescription: String? {
        String(localized: "The download stopped at \(received.storageText) of \(total.storageText). Try again to continue from there.")
    }
}

/// Waits for the phone to have a network again.
nonisolated enum NetworkReturn {
    enum Answer: Equatable { case up, cameBack, stillDown }

    /// `.up` when a path is satisfied already (the monitor's first report is the path as it is), `.cameBack` when one
    /// becomes satisfied within `limit`, else `.stillDown` (cancelled too).
    static func wait(atMost limit: Duration) async -> Answer {
        let monitor = NWPathMonitor()
        let box = OSAllocatedUnfairLock<(reports: Int, waiting: CheckedContinuation<Answer, Never>?)>(initialState: (0, nil))
        let settle: @Sendable (Answer) -> Void = { answer in box.withLock { $0.waiting.take() }?.resume(returning: answer) }
        let answer = await withTaskCancellationHandler {
            await withCheckedContinuation { continuation in
                box.withLock { $0.waiting = continuation }
                if Task.isCancelled { return settle(.stillDown) } // cancelled before there was anything to resume
                monitor.pathUpdateHandler = { @Sendable path in
                    let reports = box.withLock { box -> Int in
                        box.reports += 1
                        return box.reports
                    }
                    if path.status == .satisfied { settle(reports == 1 ? .up : .cameBack) }
                }
                monitor.start(queue: DispatchQueue(label: "persona.download.network"))
                Task {
                    try? await Task.sleep(for: limit)
                    settle(.stillDown)
                }
            }
        } onCancel: {
            settle(.stillDown)
        }
        monitor.cancel()
        return answer
    }
}
