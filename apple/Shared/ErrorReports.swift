import Foundation
import MachO
import os
import PersonaWire

/// The app's errors and crashes for the hub's error reports (#5621, docs/protocol/protocol.md "Error reports"): sent only while
/// the hub's `features` has `error_reports` (an extension such as Sentry takes them). A report says what failed where
/// and on which build and system; never what the user wrote, a device id, its name or an account.
nonisolated enum ErrorReports {
    static let feature = "error_reports"
    static let path = "/api/v1/error-reports"
    /// The hub's field limits (it cuts longer ones): a message 1 KB, 64 frames an exception.
    static let maxText = 1024
    static let maxFrames = 64

    #if os(watchOS)
    static let source = "watch", os = "watchos"
    #elseif os(visionOS)
    static let source = "vision", os = "visionos"
    #else
    static let source = "ios", os = "ios"
    #endif

    /// RFC 3339 UTC, whole seconds.
    static func timestamp(_ date: Date) -> String { date.formatted(.iso8601) }

    static func date(_ timestamp: String) -> Date? { try? Date(timestamp, strategy: .iso8601) }

    /// A report with a new id (a retry sends this one again), the app's version and build, and the system's.
    static func report(kind: String, level: String, message: String?, at: Date = Date(), previousLaunch: Bool = false,
                       exceptions: [ExtensionErrorException]? = nil) -> ExtensionErrorReport {
        let info = Bundle.main.infoDictionary
        return ExtensionErrorReport(id: UUID().uuidString.lowercased(), source: source, kind: kind, level: level,
                                    time: timestamp(at), release: info?["CFBundleShortVersionString"] as? String,
                                    build: info?["CFBundleVersion"] as? String, os: os, osVersion: osVersion,
                                    deviceModel: deviceModel, message: message.map { clip($0, maxText) },
                                    exceptions: exceptions, previousLaunch: previousLaunch ? true : nil)
    }

    /// An uncaught exception: the app dies right after, so it goes at the next launch. `addresses` are its return
    /// addresses (innermost first), whose images go with it so a backend can symbolicate the frames: those of the
    /// frames sent, or the first `maxFrames` when there are no frames.
    static func report(exception: NSException, callStack: [String], addresses: [UInt] = [], at: Date = Date()) -> ExtensionErrorReport {
        let name = exception.name.rawValue
        let sent = frames(callStackSymbols: callStack)
        let thrown = ExtensionErrorException(type: name, value: exception.reason.map { clip($0, maxText) }, frames: sent)
        var r = report(kind: "crash", level: "fatal", message: name, at: at, previousLaunch: true, exceptions: [thrown])
        let framed = sent.compactMap { $0.address.flatMap { UInt($0.dropFirst(2), radix: 16) } }
        let loaded = images(addresses: framed.isEmpty ? Array(addresses.prefix(maxFrames)) : framed)
        r.images = loaded.isEmpty ? nil : loaded
        return r
    }

    /// The images that are Persona's own code: the app's executable (`Persona.debug.dylib` in a debug build too) and
    /// its frameworks.
    static let appImages: Set<String> = {
        var names: Set<String> = ["PersonaKit", "PersonaSSH"]
        if let exe = Bundle.main.executableURL?.lastPathComponent { names.insert(exe) }
        return names
    }()

    /// `callStackSymbols` (innermost first: "2   Persona   0x0000000104f1c2a8 symbol + 120") as frames innermost last,
    /// fitted into `maxFrames` (`fit`). Not symbolicated on the device: the symbol, or the image's address and offset, is
    /// the function, the image the module and the address the instruction's; there is no file.
    static func frames(callStackSymbols: [String], appImages: Set<String> = appImages) -> [ExtensionErrorFrame] {
        let all = callStackSymbols.prefix(maxReadFrames).compactMap { line -> ExtensionErrorFrame? in
            let parts = line.split(separator: " ", maxSplits: 3, omittingEmptySubsequences: true)
            guard parts.count == 4 else { return nil }
            let module = String(parts[1])
            var function = String(parts[3])
            if !function.hasPrefix("0x"), let plus = function.range(of: " + ", options: .backwards) {
                function = String(function[..<plus.lowerBound])
            }
            let own = appImages.contains { module == $0 || module.hasPrefix($0 + ".") }
            let address = parts[2].hasPrefix("0x") ? UInt64(parts[2].dropFirst(2), radix: 16).map(hex) : nil
            return ExtensionErrorFrame(function: clip(function, 256), module: module, inApp: own, address: address)
        }
        let lines = fit(all.map { StackLine.frame($0) }, inApp: { $0.inApp == true }, name: { $0.function ?? "?" })
        return lines.map { line in
            switch line {
            case .frame(let f): f
            case .omitted(let count, let note): omittedFrame(count, note: note)
            }
        }.reversed()
    }

    // MARK: Long stacks

    /// One line of a stack being fitted into a report, innermost first: a frame, or `count` frames left out there, with
    /// what they were when that is known (a recursion).
    enum StackLine<Frame> {
        case frame(Frame)
        case omitted(Int, note: String?)
    }

    /// The most frames of one stack read before it is fitted: as many as a 1 MB stack (an iPhone's main thread) holds at
    /// 16 bytes a frame, so even a stack overflow's bottom is read.
    static let maxReadFrames = 65_536

    /// The longest cycle a recursion is looked for in: UIKit laying out through SwiftUI and back runs through a few frames
    /// a turn.
    static let maxCycle = 16

    /// What a fitted stack keeps of its top (where it crashed or hung) and its bottom (how the thread got there) before
    /// Persona's own frames between; the rest goes to the top and the bottom, two to one.
    static let keptTop = 16, keptBottom = 8

    /// `lines` (innermost first) in at most `limit` lines. A stack that fits stays as it is. A longer one keeps each run
    /// of a cycle of frames repeated over and over (a recursion) once, with a line for its repeats; one still too long
    /// keeps its top, its bottom and Persona's own frames between, with a line for each gap. A thread that hung or
    /// crashed deep in a recursion so keeps the app's frames below it, which the frames nearest the top alone would cut.
    static func fit<Frame: Hashable>(_ lines: [StackLine<Frame>], limit: Int = maxFrames, inApp: (Frame) -> Bool,
                                     name: (Frame) -> String) -> [StackLine<Frame>] {
        guard lines.count > limit else { return lines }
        let folded = folded(lines, name: name)
        guard folded.count > limit else { return folded }
        return trimmed(folded, limit: limit, inApp: inApp)
    }

    /// The frame standing for `count` frames left out: only a function, which says so; no image, no address.
    static func omittedFrame(_ count: Int, note: String?) -> ExtensionErrorFrame {
        let text = note.map { "<\(count) frames left out: \($0)>" } ?? "<\(count) frames left out>"
        return ExtensionErrorFrame(function: clip(text, 256), inApp: false)
    }

    /// `lines` with each run of a repeated cycle kept once and a line for the rest of it: the longest run starting at a
    /// line wins, the shortest cycle of equal runs; a run is folded only when its line saves one.
    private static func folded<Frame: Hashable>(_ lines: [StackLine<Frame>], name: (Frame) -> String) -> [StackLine<Frame>] {
        let frames = lines.map { line -> Frame? in
            if case .frame(let f) = line { f } else { nil }
        }
        func same(_ a: Int, _ b: Int) -> Bool { frames[a] != nil && frames[a] == frames[b] }
        var out: [StackLine<Frame>] = []
        var i = 0
        while i < lines.count {
            var best = (cycle: 0, turns: 0)
            for cycle in 1...maxCycle where i + 2 * cycle <= lines.count {
                var turns = 1
                while i + (turns + 1) * cycle <= lines.count, (0..<cycle).allSatisfy({ same(i + $0, i + turns * cycle + $0) }) {
                    turns += 1
                }
                if (turns - 1) * cycle >= 2, turns * cycle > best.cycle * best.turns { best = (cycle, turns) }
            }
            guard best.turns > 1 else {
                out.append(lines[i])
                i += 1
                continue
            }
            let turn = i..<(i + best.cycle)
            out += lines[turn]
            let names = turn.compactMap { frames[$0].map(name) }.joined(separator: ", ")
            let more = best.turns - 1
            out.append(.omitted(more * best.cycle, note: "\(names) repeated \(more) more \(more == 1 ? "time" : "times")"))
            i += best.turns * best.cycle
        }
        return out
    }

    /// The top and the bottom of `lines` and Persona's own frames between, in at most `limit` lines counting one for
    /// each gap; then more of the top and the bottom.
    private static func trimmed<Frame>(_ lines: [StackLine<Frame>], limit: Int, inApp: (Frame) -> Bool) -> [StackLine<Frame>] {
        let n = lines.count
        var kept = [Bool](repeating: false, count: n)
        var used = 1 // the lines kept and one for each gap: at first the whole stack is one gap
        func keep(_ j: Int) {
            guard !kept[j] else { return }
            let gapBefore = j > 0 && !kept[j - 1], gapAfter = j < n - 1 && !kept[j + 1]
            let cost = gapBefore && gapAfter ? 2 : gapBefore || gapAfter ? 1 : 0 // splits a gap, shortens it, or fills it
            guard used + cost <= limit else { return }
            kept[j] = true
            used += cost
        }
        for j in 0..<min(keptTop, n) { keep(j) }
        for j in max(0, n - keptBottom)..<n { keep(j) }
        for j in 0..<n {
            if case .frame(let f) = lines[j], inApp(f) { keep(j) }
        }
        var top = 0, bottom = n - 1
        while top <= bottom, used < limit {
            for _ in 0..<2 where top <= bottom {
                keep(top)
                top += 1
            }
            if top <= bottom {
                keep(bottom)
                bottom -= 1
            }
        }
        var out: [StackLine<Frame>] = []
        var left = 0
        for j in 0..<n {
            if kept[j] {
                if left > 0 { out.append(.omitted(left, note: nil)) }
                left = 0
                out.append(lines[j])
            } else if case .omitted(let count, _) = lines[j] {
                left += count
            } else {
                left += 1
            }
        }
        if left > 0 { out.append(.omitted(left, note: nil)) }
        return out
    }

    // MARK: Symbolication data

    /// An address as the wire writes it: lowercase hexadecimal with 0x, no leading zeros.
    static func hex(_ value: UInt64) -> String { "0x" + String(value, radix: 16) }

    /// A UUID as the wire writes it (lowercase, 8-4-4-4-12) from MetricKit's (upper case, with or without dashes); nil
    /// when it is not one.
    static func uuid(_ raw: String) -> String? {
        let hex = Array(raw.lowercased().filter { $0 != "-" })
        guard hex.count == 32, hex.allSatisfy({ $0.isASCII && $0.isHexDigit }) else { return nil }
        return [0..<8, 8..<12, 12..<16, 16..<20, 20..<32].map { String(hex[$0]) }.joined(separator: "-")
    }

    /// The images `addresses` fall in, each once, read from the loaded binaries (`dladdr` and the Mach-O header): the
    /// file name, the UUID, where it was loaded, its `__TEXT` size and its architecture. An image without a UUID is left out.
    static func images(addresses: [UInt]) -> [ExtensionErrorImage] {
        var out: [ExtensionErrorImage] = []
        var seen: Set<UInt> = []
        for address in addresses {
            var info = Dl_info()
            guard let pointer = UnsafeRawPointer(bitPattern: address), dladdr(pointer, &info) != 0,
                  let base = info.dli_fbase.map({ UnsafeRawPointer($0) }), seen.insert(UInt(bitPattern: base)).inserted else { continue }
            let header = base.loadUnaligned(as: mach_header_64.self)
            guard header.magic == UInt32(MH_MAGIC_64) else { continue }
            var uuid: String?
            var size: Int?
            var cursor = base + MemoryLayout<mach_header_64>.size
            for _ in 0..<header.ncmds {
                let command = cursor.loadUnaligned(as: load_command.self)
                if command.cmd == UInt32(LC_UUID) {
                    uuid = UUID(uuid: cursor.loadUnaligned(as: uuid_command.self).uuid).uuidString.lowercased()
                } else if command.cmd == UInt32(LC_SEGMENT_64) {
                    let segment = cursor.loadUnaligned(as: segment_command_64.self)
                    if cString(segment.segname) == "__TEXT" { size = Int(exactly: segment.vmsize) }
                }
                guard command.cmdsize > 0 else { break }
                cursor += Int(command.cmdsize)
            }
            guard let uuid else { continue }
            let file = info.dli_fname.map { String(cString: $0) }.map { URL(fileURLWithPath: $0).lastPathComponent }
            out.append(ExtensionErrorImage(name: file.map { clip($0, 256) }, uuid: uuid, address: hex(UInt64(UInt(bitPattern: base))),
                                           size: size, arch: arch(header)))
        }
        return out
    }

    /// A Mach-O header's CPU as a backend names it.
    private static func arch(_ header: mach_header_64) -> String? {
        switch (UInt32(bitPattern: header.cputype), UInt32(bitPattern: header.cpusubtype) & 0x00ff_ffff) {
        case (0x0100_000c, 2): "arm64e"
        case (0x0100_000c, _): "arm64"
        case (0x0100_0007, _): "x86_64"
        default: nil
        }
    }

    /// A fixed-size C string field (a segment's name) as a String.
    private static func cString<T>(_ field: T) -> String {
        withUnsafeBytes(of: field) { String(decoding: $0.prefix { $0 != 0 }, as: UTF8.self) }
    }

    static var osVersion: String {
        let v = ProcessInfo.processInfo.operatingSystemVersion
        return "\(v.majorVersion).\(v.minorVersion).\(v.patchVersion)"
    }

    /// The hardware model identifier only (iPhone17,1, Mac15,3): the simulator's is the one it simulates.
    static let deviceModel: String = {
        if let sim = ProcessInfo.processInfo.environment["SIMULATOR_MODEL_IDENTIFIER"], !sim.isEmpty { return sim }
        var info = utsname()
        guard uname(&info) == 0 else { return "" }
        return withUnsafeBytes(of: &info.machine) { String(decoding: $0.prefix { $0 != 0 }, as: UTF8.self) }
    }()

    /// s cut to at most `bytes` of UTF-8, on a character boundary.
    static func clip(_ s: String, _ bytes: Int) -> String {
        guard s.utf8.count > bytes else { return s }
        var out = ""
        var used = 0
        for c in s {
            let n = String(c).utf8.count
            if used + n > bytes { break }
            out.append(c)
            used += n
        }
        return out
    }

    // MARK: Hand-off to the Sentry SDK

    /// While the Sentry SDK runs (`SDKTelemetry`, #35649) the app's reports are its: what is still written goes to it
    /// through this (a `log` line as a message, a crash it could not catch itself as an event), while the uncaught-exception
    /// handler and MetricKit leave out what the SDK records itself, so nothing goes twice. nil: the reports go to the
    /// queue, as before.
    static let handOff = HandOff()

    /// Who takes the reports instead of the queue: nil, the queue keeps them.
    nonisolated final class HandOff: Sendable {
        /// The closure lives in a struct and is never the lock's whole state (#36196, as `HubRedirects.Observer`,
        /// #12624): a bare function type there came back from every `withLock`, reads included, wrapped in two more
        /// thunks, so each report made the next call deeper until it overflowed a thread's stack.
        nonisolated private struct State: Sendable {
            var take: (@Sendable (ExtensionErrorReport) -> Void)?
        }

        private let state: OSAllocatedUnfairLock<State>

        init(_ take: (@Sendable (ExtensionErrorReport) -> Void)? = nil) {
            state = OSAllocatedUnfairLock(initialState: State(take: take))
        }

        var take: (@Sendable (ExtensionErrorReport) -> Void)? {
            get { state.withLock { $0.take } }
            set { state.withLock { $0.take = newValue } }
        }

        var taken: Bool { state.withLock { $0.take != nil } }
    }

    /// Whether the Sentry SDK has taken the reports.
    static var handedOff: Bool { handOff.taken }

    /// The Sentry SDK is to run in this process (the last hello offered it), though it starts only after the first frame:
    /// MetricKit's reports already keep to what the SDK will not report itself (`MetricKitReporter.keep`).
    static let sdkExpected = OSAllocatedUnfairLock(initialState: false)

    // MARK: Uncaught exceptions

    nonisolated(unsafe) private static var crashQueue: ErrorReportQueue?
    nonisolated(unsafe) private static var previousHandler: (@convention(c) (NSException) -> Void)?

    /// Writes an uncaught exception's report to `queue` before the app dies, then hands it on to the handler that
    /// was there (another reporter, the system's). Once, at launch.
    static func installExceptionHandler(queue: ErrorReportQueue) {
        guard crashQueue == nil else { return }
        crashQueue = queue
        previousHandler = NSGetUncaughtExceptionHandler()
        NSSetUncaughtExceptionHandler { exception in
            let addresses = exception.callStackReturnAddresses.map(\.uintValue)
            if let queue = ErrorReports.crashQueue, !queue.handedOff,
               queue.write(ErrorReports.report(exception: exception, callStack: exception.callStackSymbols, addresses: addresses)) {
                // MetricKit reports the same crash at a later launch (MetricKitReporter): it is not sent twice.
                queue.noteException(pid: getpid(), name: exception.name.rawValue)
            }
            ErrorReports.previousHandler?(exception)
        }
    }
}

/// The processes that started the Sentry SDK (`SDKTelemetry`, #35649), the newest `maxCount` process ids one a line: a
/// crash or a hang in one of them is the SDK's own to report. A MetricKit crash of any other process (one that died before
/// its first frame, when the SDK starts, or ran before the SDK was offered) goes to the SDK from `MetricKitReporter`.
nonisolated enum SDKProcesses {
    static let maxCount = 50
    static let file = URL.applicationSupportDirectory.appending(path: "error-reports/sdk-processes")

    /// Notes that process `pid` started the SDK. Off the main actor: it writes a file.
    static func note(_ pid: Int32, file: URL = file) {
        var pids = read(file).filter { $0 != pid }
        pids.append(pid)
        let text = pids.suffix(maxCount).map(String.init).joined(separator: "\n")
        try? FileManager.default.createDirectory(at: file.deletingLastPathComponent(), withIntermediateDirectories: true)
        try? Data(text.utf8).write(to: file, options: .atomic)
    }

    static func started(_ pid: Int32, file: URL = file) -> Bool { read(file).contains(pid) }

    private static func read(_ file: URL) -> [Int32] {
        guard let data = try? Data(contentsOf: file) else { return [] }
        return String(decoding: data, as: UTF8.self).split(whereSeparator: \.isNewline).compactMap { Int32($0) }
    }
}

/// The body of `POST /api/v1/error-reports`.
nonisolated struct ErrorReportBatch: Codable, Sendable {
    var reports: [ExtensionErrorReport]
}

/// Reports kept on disk until a hub with `error_reports` takes them: one file a report (`<time ms>-<id>.json`, so the
/// oldest sort first and an age is known without reading it), at most `maxReports`, at most `maxAge` old. A file, not
/// UserDefaults: a crash writes it right before the app dies, and the next launch finds it.
nonisolated final class ErrorReportQueue: @unchecked Sendable {
    static let maxReports = 50
    static let maxAge: TimeInterval = 7 * 24 * 3600

    /// A kept report and its encoded bytes (what a batch carries).
    nonisolated struct Entry: Sendable {
        var file: URL
        var report: ExtensionErrorReport
        var json: Data
    }

    static let shared = ErrorReportQueue(directory: URL.applicationSupportDirectory.appending(path: "error-reports", directoryHint: .isDirectory))

    private let directory: URL
    private let now: @Sendable () -> Date
    private let lock = NSLock()
    /// Who has the reports instead of this queue (the Sentry SDK, `ErrorReports.handOff`).
    private let handOff: ErrorReports.HandOff
    /// The Sentry SDK is to run in this process (`ErrorReports.sdkExpected`).
    private let sdkExpected: OSAllocatedUnfairLock<Bool>

    init(directory: URL, now: @escaping @Sendable () -> Date = { Date() }, handOff: ErrorReports.HandOff = ErrorReports.handOff,
         sdkExpected: OSAllocatedUnfairLock<Bool> = ErrorReports.sdkExpected) {
        self.directory = directory
        self.now = now
        self.handOff = handOff
        self.sdkExpected = sdkExpected
    }

    /// Whether the Sentry SDK has the reports: nothing is written or sent.
    var handedOff: Bool { handOff.taken }

    /// Whether the Sentry SDK runs or is to run in this process (it starts after the first frame).
    var sdkMayRun: Bool { sdkExpected.withLock { $0 } || handedOff }

    /// Writes `report` at once (the crash handler calls it right before the app dies); false when it could not.
    /// While the Sentry SDK has the reports (`ErrorReports.handOff`) nothing is written: the report goes to the SDK (what
    /// still reaches the queue then is a log line or a crash the SDK could not catch itself); false.
    @discardableResult
    func write(_ report: ExtensionErrorReport) -> Bool {
        DevProbe.error(report) // kept on the device too while Developing Persona is on (#9460)
        if let sdk = handOff.take {
            sdk(report)
            return false
        }
        return lock.withLock {
            guard let json = try? JSON.encoder.encode(report) else { return false }
            let ms = Int64(((ErrorReports.date(report.time) ?? now()).timeIntervalSince1970 * 1000).rounded(.down))
            let id = String(report.id.filter { $0.isLetter || $0.isNumber || $0 == "-" }.prefix(64))
            do {
                try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
                try json.write(to: directory.appending(path: "\(ms)-\(id).json"), options: .atomic)
            } catch { return false }
            pruneLocked()
            return true
        }
    }

    /// The kept reports, oldest first, after dropping the expired, the unreadable and all but the newest `maxReports`.
    func pending() -> [Entry] {
        lock.withLock {
            pruneLocked()
            return filesLocked().compactMap { file in
                guard let json = try? Data(contentsOf: file), let report = try? JSON.decoder.decode(ExtensionErrorReport.self, from: json),
                      !report.id.isEmpty else {
                    try? FileManager.default.removeItem(at: file)
                    return nil
                }
                return Entry(file: file, report: report, json: json)
            }
        }
    }

    func delete(_ entries: some Sequence<Entry>) {
        lock.withLock { for e in entries { try? FileManager.default.removeItem(at: e.file) } }
    }

    /// The hub takes no reports: nothing kept is ever sent.
    func clear() {
        lock.withLock { for f in filesLocked() { try? FileManager.default.removeItem(at: f) } }
    }

    // MARK: Exception notes

    /// Where the uncaught-exception handler notes the exceptions it wrote, a file a process (`<pid>`, holding the name).
    private var notes: URL { directory.appending(path: "exception-notes", directoryHint: .isDirectory) }

    /// Notes that process `pid`'s uncaught exception `name` was written, so MetricKit's report of the same crash
    /// (`MetricKitReporter`, at a later launch) is not written again. Called in the crash handler, right before the app dies.
    func noteException(pid: Int32, name: String) {
        lock.withLock {
            try? FileManager.default.createDirectory(at: notes, withIntermediateDirectories: true)
            try? Data(name.utf8).write(to: notes.appending(path: "\(pid)"), options: .atomic)
        }
    }

    /// Whether process `pid` noted the uncaught exception `name`. Its note goes either way, and so does any older than `maxAge`.
    func takeExceptionNote(pid: Int32, name: String) -> Bool {
        lock.withLock {
            let file = notes.appending(path: "\(pid)")
            let noted = (try? Data(contentsOf: file)).map { String(decoding: $0, as: UTF8.self) == name } ?? false
            try? FileManager.default.removeItem(at: file)
            let cutoff = now().addingTimeInterval(-Self.maxAge)
            let all = (try? FileManager.default.contentsOfDirectory(at: notes, includingPropertiesForKeys: [.contentModificationDateKey])) ?? []
            for f in all where ((try? f.resourceValues(forKeys: [.contentModificationDateKey]))?.contentModificationDate ?? .distantPast) < cutoff {
                try? FileManager.default.removeItem(at: f)
            }
            return noted
        }
    }

    private func pruneLocked() {
        let cutoff = (now().timeIntervalSince1970 - Self.maxAge) * 1000
        var kept: [URL] = []
        for f in filesLocked() {
            if let ms = Self.millis(f), Double(ms) >= cutoff { kept.append(f) } else { try? FileManager.default.removeItem(at: f) }
        }
        for f in kept.dropLast(Self.maxReports) { try? FileManager.default.removeItem(at: f) }
    }

    private func filesLocked() -> [URL] {
        let all = (try? FileManager.default.contentsOfDirectory(at: directory, includingPropertiesForKeys: nil)) ?? []
        return all.filter { $0.pathExtension == "json" }
            .sorted { (Self.millis($0) ?? .min, $0.lastPathComponent) < (Self.millis($1) ?? .min, $1.lastPathComponent) }
    }

    private static func millis(_ file: URL) -> Int64? {
        file.lastPathComponent.split(separator: "-", maxSplits: 1).first.flatMap { Int64($0) }
    }
}

/// Sends the queue while the hub says `error_reports`, at most `maxBatch` reports and `maxBatchBytes` a request. A 2xx
/// takes the batch (what the hub dropped is not sent again either; `{"enabled": false}` clears the rest); a 4xx refuses
/// it for good, except 408 and 429, which wait for the next try like a 5xx or no answer. One flush at a time: one that
/// finds another going returns at once (the next hello or `machines` message tries again), so a batch never goes twice.
actor ErrorReportSender {
    nonisolated static let maxBatch = 20
    /// Under the hub's 256 KB a request.
    nonisolated static let maxBatchBytes = 240 * 1024
    /// `{"reports":[]}`.
    private nonisolated static let envelope = 14

    nonisolated static let shared = ErrorReportSender(queue: .shared)

    /// What one `flush` did.
    nonisolated struct Result: Sendable, Equatable {
        var sent = 0, dropped = 0, kept = 0
        var cleared = false
    }

    private nonisolated struct Answer: Decodable { var enabled: Bool? }

    let queue: ErrorReportQueue
    private var flushing = false

    init(queue: ErrorReportQueue) { self.queue = queue }

    func flush(features: Set<String>, api: APIClient) async -> Result {
        guard !flushing else { return Result() }
        flushing = true
        defer { flushing = false }
        guard features.contains(ErrorReports.feature) else {
            queue.clear()
            return Result(cleared: true)
        }
        // The Sentry SDK has the app's reports (#35649): what the queue kept from before stays for a time it has not.
        guard !queue.handedOff else { return Result(kept: queue.pending().count) }
        var result = Result()
        var pending = queue.pending()[...]
        while !pending.isEmpty {
            let batch = Self.batch(pending)
            if batch.isEmpty { // one report over the request limit: the hub would refuse it every time
                queue.delete([pending.removeFirst()])
                result.dropped += 1
                continue
            }
            do {
                let data = try await api.post(ErrorReports.path, body: ErrorReportBatch(reports: batch.map(\.report)))
                queue.delete(batch)
                result.sent += batch.count
                if (try? JSON.decoder.decode(Answer.self, from: data))?.enabled == false {
                    queue.clear()
                    result.cleared = true
                    return result
                }
            } catch let e as APIError where (400..<500).contains(e.status) && e.status != 408 && e.status != 429 {
                queue.delete(batch)
                result.dropped += batch.count
            } catch {
                result.kept = pending.count
                return result
            }
            pending.removeFirst(batch.count)
        }
        return result
    }

    private nonisolated static func batch(_ pending: ArraySlice<ErrorReportQueue.Entry>) -> [ErrorReportQueue.Entry] {
        var out: [ErrorReportQueue.Entry] = []
        var bytes = envelope
        for e in pending {
            let size = e.json.count + (out.isEmpty ? 0 : 1)
            if out.count == maxBatch || bytes + size > maxBatchBytes { break }
            out.append(e)
            bytes += size
        }
        return out
    }
}
