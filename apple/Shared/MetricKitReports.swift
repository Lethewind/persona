import Foundation
import PersonaWire
#if canImport(MetricKit)
import MetricKit
#endif

/// MetricKit's crash, hang and slow-launch diagnostics as error reports (#34775, docs/apple/ios.md "Error reports"): what
/// the uncaught-exception handler never sees (a Swift trap such as force-unwrapping nil or an index out of range,
/// `EXC_BAD_ACCESS`, a watchdog kill) arrives from the system at a later launch and goes into the same queue, sent only
/// while the hub takes error reports.
///
/// A report carries only what the system or the code chose: image names and offsets, the exception's and the signal's
/// names and codes, the termination reason (the app's bundle identifier and any path cut out), a duration, the version
/// and the device model. Never `virtualMemoryRegionInfo` (it names the app container's directory), an Objective-C
/// exception's composed message or arguments, or signpost data.
nonisolated enum MetricKitReports {
    /// The shortest hang reported, the app's own hang recorder's threshold (`DevHangRecorder`): Apple's tools call 250 ms
    /// a hang, this is for the ones that freeze the app.
    static let minimumHang: TimeInterval = 1

    /// One diagnostic in plain values: `MetricKitReporter` reads them from MetricKit, tests write them.
    struct Diagnostic: Sendable {
        enum Kind: Sendable { case crash, hang, launch }

        var kind: Kind
        /// `MXCallStackTree.jsonRepresentation()`.
        var callStackTree: Data
        /// When the payload ended.
        var time: Date
        var appVersion: String?
        var appBuild: String?
        /// MetricKit's form: "iPhone OS 18.6 (22G86)".
        var osVersion: String?
        var deviceType: String?
        var pid: Int32?
        /// The process's (iOS 26 and later): the app's, or one of its extensions'.
        var bundleIdentifier: String?
        var exceptionType: Int?
        var exceptionCode: Int?
        var signal: Int?
        var terminationReason: String?
        var objcExceptionName: String?
        var objcExceptionFormat: String?
        /// A hang's or a launch's, in seconds.
        var duration: TimeInterval?
        /// The device's CPU architecture, such as arm64e (`MXMetaData.platformArchitecture`).
        var arch: String?
    }

    /// The running app, as a report compares a diagnostic with it.
    struct App: Sendable {
        var bundleIdentifier: String?
        /// The images that are Persona's own code (`in_app`).
        var images: Set<String>
        var pid: Int32

        static var current: App { App(bundleIdentifier: Bundle.main.bundleIdentifier, images: ownImages, pid: getpid()) }
    }

    /// The app's own images (`ErrorReports.appImages`) and its extensions' executables: a widget's crash is the app's code too.
    static let ownImages: Set<String> = {
        var names = ErrorReports.appImages
        if let plugins = Bundle.main.builtInPlugInsURL,
           let found = try? FileManager.default.contentsOfDirectory(at: plugins, includingPropertiesForKeys: nil) {
            for appex in found where appex.pathExtension == "appex" {
                if let exe = Bundle(url: appex)?.executableURL?.lastPathComponent { names.insert(exe) }
            }
        }
        return names
    }()

    /// The report of `d`, or nil for a hang under `minimumHang`. The id comes from the diagnostic, so a payload the system
    /// delivers again is dropped by the hub; the version, build and system are the ones that crashed, not the running app's.
    static func report(_ d: Diagnostic, app: App = .current) -> ExtensionErrorReport? {
        let type: String
        var value: String?
        let message: String
        let kind: String
        let level: String
        switch d.kind {
        case .crash:
            kind = "crash"
            level = "fatal"
            if let name = d.objcExceptionName, !name.isEmpty {
                type = name
                value = d.objcExceptionFormat
            } else {
                type = crashType(exception: d.exceptionType, signal: d.signal)
                let parts = [d.exceptionCode.map { "code \($0)" }, d.terminationReason.map { scrubbed(reason: $0, app: app) }]
                value = parts.compactMap { $0 }.filter { !$0.isEmpty }.joined(separator: "; ")
            }
            message = type
        case .hang:
            guard let seconds = d.duration, seconds >= minimumHang else { return nil }
            kind = "anr"
            level = "warning"
            type = "Hang"
            message = "The app hung for \(format(seconds))"
            value = message
        case .launch:
            kind = "anr"
            level = "warning"
            type = "Slow launch"
            message = d.duration.map { "Launch took \(format($0))" } ?? "Launch was slow"
            value = message
        }
        let stack = stack(d.callStackTree, images: app.images, arch: d.arch)
        let thrown = ExtensionErrorException(type: ErrorReports.clip(type, 256),
                                             value: value.flatMap { $0.isEmpty ? nil : ErrorReports.clip($0, ErrorReports.maxText) },
                                             frames: nilIfEmpty(stack.frames))
        var r = ErrorReports.report(kind: kind, level: level, message: message, at: min(d.time, Date()),
                                    previousLaunch: d.pid.map { $0 != app.pid } ?? true, exceptions: [thrown])
        r.images = nilIfEmpty(stack.images)
        r.id = "mk-" + digest(d)
        if let v = d.appVersion, !v.isEmpty { r.release = v }
        if let b = d.appBuild, !b.isEmpty { r.build = b }
        if let os = d.osVersion.flatMap(version) { r.osVersion = os }
        if let model = d.deviceType, !model.isEmpty { r.deviceModel = model }
        var tags = ["mechanism": "metrickit"]
        if let id = d.bundleIdentifier, !id.isEmpty { tags["process"] = id == app.bundleIdentifier ? "app" : "extension" }
        r.tags = tags
        return r
    }

    /// The attributed thread's stack (the crashed or hung one; the first when none is), fitted into
    /// `ErrorReports.maxFrames` (`ErrorReports.fit`: a recursion folded, then the top, the bottom and the app's own frames
    /// kept), innermost last: the image as `module`, `<image> + <offset>` as `function` (the same on every launch of one
    /// build) and the instruction's `address`. With it, the images the frames sent run through, each once: its UUID and
    /// where it was loaded (a frame's address less its offset into the image), for a backend that symbolicates.
    static func stack(_ tree: Data, images own: Set<String>, arch: String? = nil) -> (frames: [ExtensionErrorFrame], images: [ExtensionErrorImage]) {
        guard let threads = CallStackTree.threads(tree, limit: ErrorReports.maxReadFrames),
              let thread = threads.first(where: \.attributed) ?? threads.first else { return ([], []) }
        func inApp(_ image: String) -> Bool { own.contains { image == $0 || image.hasPrefix($0 + ".") } }
        var lines = thread.frames.filter { $0.image != nil || $0.offset != nil }.map { ErrorReports.StackLine.frame($0) }
        if thread.unread > 0 { lines.append(.omitted(thread.unread, note: nil)) }
        lines = ErrorReports.fit(lines, inApp: { inApp($0.image ?? "?") }, name: { "\($0.image ?? "?") + \($0.offset ?? 0)" })
        var images: [ExtensionErrorImage] = []
        var seen: Set<String> = []
        let frames = lines.map { line -> ExtensionErrorFrame in
            let f: CallStackTree.Frame
            switch line {
            case .omitted(let count, let note): return ErrorReports.omittedFrame(count, note: note)
            case .frame(let frame): f = frame
            }
            let image = f.image ?? "?"
            if let uuid = f.uuid.flatMap(ErrorReports.uuid), let address = f.address, let offset = f.offset, address >= offset,
               seen.insert(uuid).inserted {
                images.append(ExtensionErrorImage(name: f.image.map { ErrorReports.clip($0, 256) }, uuid: uuid,
                                                  address: ErrorReports.hex(address - offset), arch: arch))
            }
            return ExtensionErrorFrame(function: ErrorReports.clip("\(image) + \(f.offset ?? 0)", 256),
                                       module: f.image.map { ErrorReports.clip($0, 256) }, inApp: inApp(image),
                                       address: f.address.map(ErrorReports.hex))
        }
        return (frames.reversed(), images)
    }

    /// The stack's frames alone (`stack`).
    static func frames(_ tree: Data, images: Set<String>) -> [ExtensionErrorFrame] { stack(tree, images: images).frames }

    /// "EXC_BAD_ACCESS (SIGSEGV)": the Mach exception and the signal, either alone when the other is missing.
    static func crashType(exception: Int?, signal: Int?) -> String {
        let mach = exception.map { machNames[$0] ?? "EXC_\($0)" }
        let sig = signal.map { signalNames[$0] ?? "signal \($0)" }
        switch (mach, sig) {
        case let (m?, s?): return "\(m) (\(s))"
        case let (m?, nil): return m
        case let (nil, s?): return s
        case (nil, nil): return "Crash"
        }
    }

    private static let machNames: [Int: String] = [
        1: "EXC_BAD_ACCESS", 2: "EXC_BAD_INSTRUCTION", 3: "EXC_ARITHMETIC", 4: "EXC_EMULATION", 5: "EXC_SOFTWARE",
        6: "EXC_BREAKPOINT", 7: "EXC_SYSCALL", 8: "EXC_MACH_SYSCALL", 9: "EXC_RPC_ALERT", 10: "EXC_CRASH",
        11: "EXC_RESOURCE", 12: "EXC_GUARD", 13: "EXC_CORPSE_NOTIFY",
    ]

    private static let signalNames: [Int: String] = [
        1: "SIGHUP", 2: "SIGINT", 3: "SIGQUIT", 4: "SIGILL", 5: "SIGTRAP", 6: "SIGABRT", 7: "SIGEMT", 8: "SIGFPE",
        9: "SIGKILL", 10: "SIGBUS", 11: "SIGSEGV", 12: "SIGSYS", 13: "SIGPIPE", 14: "SIGALRM", 15: "SIGTERM",
    ]

    /// A path on the device (the app container's directory is named by a per-install id) keeps its last component.
    private static let devicePath = try! NSRegularExpression(
        pattern: #"(?:/private)?/(?:var|Users|home)(?:/[^\s/'"|,;()<>\[\]]+)*/([^\s/'"|,;()<>\[\]]+)"#)

    /// The system's termination reason without the app's bundle identifier (a watchdog's names the app) or a device path.
    static func scrubbed(reason: String, app: App) -> String {
        var s = reason
        if let id = app.bundleIdentifier, !id.isEmpty { s = s.replacingOccurrences(of: id, with: "<app>", options: .caseInsensitive) }
        s = devicePath.stringByReplacingMatches(in: s, range: NSRange(s.startIndex..., in: s), withTemplate: "$1")
        return s
    }

    /// "18.6" of MetricKit's "iPhone OS 18.6 (22G86)": the first number with a dot.
    static func version(_ os: String) -> String? {
        os.split(whereSeparator: { $0 == " " || $0 == "(" || $0 == ")" })
            .first { $0.contains(".") && $0.allSatisfy { $0.isNumber || $0 == "." } }
            .map(String.init)
    }

    /// Seconds with one decimal, the same in every locale: "3.2 s".
    static func format(_ seconds: TimeInterval) -> String { String(format: "%.1f s", seconds) }

    /// A stable id for a diagnostic (FNV-1a over what tells one apart), as hex.
    static func digest(_ d: Diagnostic) -> String {
        var hash: UInt64 = 0xcbf29ce484222325
        func mix(_ bytes: some Sequence<UInt8>) { for b in bytes { hash = (hash ^ UInt64(b)) &* 0x100000001b3 } }
        let kind: String
        switch d.kind {
        case .crash: kind = "crash"
        case .hang: kind = "hang"
        case .launch: kind = "launch"
        }
        let fields: [String] = [kind, d.pid.map { "\($0)" } ?? "", d.exceptionType.map { "\($0)" } ?? "",
                                d.exceptionCode.map { "\($0)" } ?? "", d.signal.map { "\($0)" } ?? "",
                                d.duration.map { "\($0)" } ?? "", d.appBuild ?? ""]
        mix(fields.joined(separator: "\u{0}").utf8)
        mix(d.callStackTree)
        return String(format: "%016llx", hash)
    }

    private static func nilIfEmpty<T>(_ a: [T]) -> [T]? { a.isEmpty ? nil : a }
}

/// MetricKit's call-stack tree (`MXCallStackTree.jsonRepresentation()`) read without recursion: a stack overflow's
/// crash nests thousands of `subFrames`, which recursive JSON readers refuse (512 levels) or overflow on. Only the parts
/// a report uses are kept: each call stack's `threadAttributed` and the frames down its first-child path, which on a
/// crash or a hang (one stack a thread) is the thread's stack, innermost first, and how many more that path has.
nonisolated enum CallStackTree {
    struct Frame: Hashable, Sendable {
        var image: String?
        var uuid: String?
        var offset: UInt64?
        var address: UInt64?
    }

    struct Thread: Equatable, Sendable {
        var attributed = false
        var frames: [Frame] = []
        /// The frames of the path past `limit`, not read.
        var unread = 0
    }

    /// The call stacks of `json`, each with at most `limit` frames; nil when it is not JSON.
    static func threads(_ json: Data, limit: Int) -> [Thread]? {
        json.withUnsafeBytes { raw in
            var reader = Reader(bytes: raw.bindMemory(to: UInt8.self), limit: limit)
            return reader.run()
        }
    }

    /// What an open container is to the reader: the parts it keeps, and everything else (`skip`).
    private enum Role {
        case top, callStacks, thread, rootFrames, frame(Int), subFrames(Int), skip
    }

    private enum Expect { case keyOrEnd, key, colon, value, valueOrEnd, commaOrEnd }

    private struct Container {
        var role: Role
        var isObject: Bool
        var expect: Expect
        var key: String?
        var count = 0
    }

    private enum Scalar {
        case string(String), number(UInt64?), bool(Bool), null
    }

    private struct Reader {
        let bytes: UnsafeBufferPointer<UInt8>
        let limit: Int
        var i = 0
        var stack: [Container] = []
        var threads: [Thread] = []
        var done = false

        init(bytes: UnsafeBufferPointer<UInt8>, limit: Int) {
            self.bytes = bytes
            self.limit = limit
        }

        mutating func run() -> [Thread]? {
            while true {
                skipSpace()
                guard i < bytes.count else { return done ? threads : nil }
                guard !done else { return nil } // something after the top value
                let b = bytes[i]
                switch b {
                case 0x7B, 0x5B: // { [
                    i += 1
                    guard let index = valueStarts() else { return nil }
                    let isObject = b == 0x7B
                    stack.append(Container(role: role(isObject: isObject, index: index), isObject: isObject,
                                           expect: isObject ? .keyOrEnd : .valueOrEnd))
                case 0x7D, 0x5D: // } ]
                    i += 1
                    guard let top = stack.last, top.isObject == (b == 0x7D),
                          top.expect == .commaOrEnd || top.expect == (top.isObject ? .keyOrEnd : .valueOrEnd) else { return nil }
                    stack.removeLast()
                    valueEnds()
                case 0x2C: // ,
                    i += 1
                    guard let top = stack.last, top.expect == .commaOrEnd else { return nil }
                    stack[stack.count - 1].expect = top.isObject ? .key : .value
                case 0x3A: // :
                    i += 1
                    guard let top = stack.last, top.expect == .colon else { return nil }
                    stack[stack.count - 1].expect = .value
                case 0x22: // "
                    guard let s = readString() else { return nil }
                    if let top = stack.last, top.isObject, top.expect == .keyOrEnd || top.expect == .key {
                        stack[stack.count - 1].key = s
                        stack[stack.count - 1].expect = .colon
                    } else {
                        guard valueStarts() != nil else { return nil }
                        scalar(.string(s))
                        valueEnds()
                    }
                default:
                    guard valueStarts() != nil, let s = readScalar() else { return nil }
                    scalar(s)
                    valueEnds()
                }
            }
        }

        /// A value may start here: its index in the array it is in (0 in an object or at the top), or nil when not.
        private mutating func valueStarts() -> Int? {
            guard let top = stack.last else { return done ? nil : 0 }
            guard top.expect == .value || top.expect == .valueOrEnd else { return nil }
            let index = top.count
            stack[stack.count - 1].count += 1
            return index
        }

        private mutating func valueEnds() {
            if stack.isEmpty { done = true } else { stack[stack.count - 1].expect = .commaOrEnd }
        }

        /// The role of a container that opens now, as the one it is in and that one's key make it.
        private mutating func role(isObject: Bool, index: Int) -> Role {
            guard let parent = stack.last else { return isObject ? .top : .skip }
            switch (parent.role, isObject) {
            case (.top, false) where parent.key == "callStacks": return .callStacks
            case (.callStacks, true):
                threads.append(Thread())
                return .thread
            case (.thread, false) where parent.key == "callStackRootFrames": return .rootFrames
            case (.rootFrames, true): return index == 0 ? frame(0) : .skip
            case (.frame(let slot), false) where parent.key == "subFrames": return .subFrames(slot)
            case (.subFrames(let slot), true): return index == 0 ? frame(slot + 1) : .skip
            default: return .skip
            }
        }

        /// A frame down the first-child path: one past `limit` is only counted (its own subFrames go on down the path).
        private mutating func frame(_ slot: Int) -> Role {
            guard let t = threads.indices.last else { return .skip }
            if slot >= limit {
                threads[t].unread = max(threads[t].unread, slot - limit + 1)
                return .frame(slot)
            }
            guard threads[t].frames.count == slot else { return .skip }
            threads[t].frames.append(Frame())
            return .frame(slot)
        }

        private mutating func scalar(_ value: Scalar) {
            guard let top = stack.last, top.isObject, let key = top.key, let t = threads.indices.last else { return }
            if case .frame(let s) = top.role, s >= limit { return }
            switch (top.role, key, value) {
            case (.thread, "threadAttributed", .bool(let b)): threads[t].attributed = b
            case (.frame(let s), "binaryName", .string(let v)): threads[t].frames[s].image = v
            case (.frame(let s), "binaryUUID", .string(let v)): threads[t].frames[s].uuid = v
            case (.frame(let s), "offsetIntoBinaryTextSegment", .number(let n)): threads[t].frames[s].offset = n
            case (.frame(let s), "address", .number(let n)): threads[t].frames[s].address = n
            default: break
            }
        }

        private mutating func skipSpace() {
            while i < bytes.count, bytes[i] == 0x20 || bytes[i] == 0x0A || bytes[i] == 0x0D || bytes[i] == 0x09 { i += 1 }
        }

        /// A number (its value when it is a whole number that fits UInt64), true, false or null.
        private mutating func readScalar() -> Scalar? {
            switch bytes[i] {
            case 0x74: return literal([0x74, 0x72, 0x75, 0x65], .bool(true)) // true
            case 0x66: return literal([0x66, 0x61, 0x6C, 0x73, 0x65], .bool(false)) // false
            case 0x6E: return literal([0x6E, 0x75, 0x6C, 0x6C], .null) // null
            case 0x2D, 0x30...0x39: break
            default: return nil
            }
            let start = i
            var whole = true
            var value: UInt64? = 0
            while i < bytes.count {
                let b = bytes[i]
                if (0x30...0x39).contains(b) {
                    if let v = value {
                        let (times, o1) = v.multipliedReportingOverflow(by: 10)
                        let (sum, o2) = times.addingReportingOverflow(UInt64(b - 0x30))
                        value = o1 || o2 ? nil : sum
                    }
                } else if b == 0x2D || b == 0x2B || b == 0x2E || b == 0x65 || b == 0x45 { // - + . e E
                    whole = false
                } else {
                    break
                }
                i += 1
            }
            return i > start ? .number(whole ? value : nil) : nil
        }

        private mutating func literal(_ word: [UInt8], _ value: Scalar) -> Scalar? {
            guard i + word.count <= bytes.count, bytes[i..<(i + word.count)].elementsEqual(word) else { return nil }
            i += word.count
            return value
        }

        /// A string at `i` (on its opening quote), escapes decoded.
        private mutating func readString() -> String? {
            i += 1
            var out: [UInt8] = []
            while i < bytes.count {
                let b = bytes[i]
                switch b {
                case 0x22:
                    i += 1
                    return String(bytes: out, encoding: .utf8)
                case 0x5C:
                    i += 1
                    guard i < bytes.count else { return nil }
                    let e = bytes[i]
                    i += 1
                    switch e {
                    case 0x22, 0x5C, 0x2F: out.append(e)
                    case 0x62: out.append(0x08)
                    case 0x66: out.append(0x0C)
                    case 0x6E: out.append(0x0A)
                    case 0x72: out.append(0x0D)
                    case 0x74: out.append(0x09)
                    case 0x75:
                        guard let u = hex4() else { return nil }
                        var scalar = UInt32(u)
                        if (0xD800...0xDBFF).contains(u) {
                            guard i + 1 < bytes.count, bytes[i] == 0x5C, bytes[i + 1] == 0x75 else { return nil }
                            i += 2
                            guard let low = hex4(), (0xDC00...0xDFFF).contains(low) else { return nil }
                            scalar = 0x10000 + (UInt32(u - 0xD800) << 10) + UInt32(low - 0xDC00)
                        }
                        guard let s = Unicode.Scalar(scalar) else { return nil }
                        out.append(contentsOf: String(Character(s)).utf8)
                    default: return nil
                    }
                default:
                    guard b >= 0x20 else { return nil }
                    out.append(b)
                    i += 1
                }
            }
            return nil
        }

        private mutating func hex4() -> UInt16? {
            guard i + 4 <= bytes.count else { return nil }
            var v: UInt16 = 0
            for b in bytes[i..<(i + 4)] {
                switch b {
                case 0x30...0x39: v = v << 4 | UInt16(b - 0x30)
                case 0x41...0x46: v = v << 4 | UInt16(b - 0x41 + 10)
                case 0x61...0x66: v = v << 4 | UInt16(b - 0x61 + 10)
                default: return nil
                }
            }
            i += 4
            return v
        }
    }
}

#if canImport(MetricKit)
/// Subscribes to MetricKit and writes the reports of its crash, hang and launch diagnostics to the error reports' queue,
/// which sends them only while the hub takes error reports and drops them otherwise. An Objective-C exception's crash
/// that the uncaught-exception handler already wrote (the same process, the same name) is not written again.
nonisolated final class MetricKitReporter: NSObject, MXMetricManagerSubscriber, @unchecked Sendable {
    static let shared = MetricKitReporter(queue: .shared)

    let queue: ErrorReportQueue
    /// The processes that started the Sentry SDK (`SDKProcesses`).
    let sdkProcesses: URL
    private let lock = NSLock()
    private var started = false

    init(queue: ErrorReportQueue, sdkProcesses: URL = SDKProcesses.file) {
        self.queue = queue
        self.sdkProcesses = sdkProcesses
    }

    /// Subscribes once, on a utility queue (any caller, the main actor included). The system delivers what it has at a
    /// launch and about once a day.
    func start() {
        guard lock.withLock({ () -> Bool in
            defer { started = true }
            return !started
        }) else { return }
        DispatchQueue.global(qos: .utility).async { [self] in MXMetricManager.shared.add(self) }
    }

    func didReceive(_ payloads: [MXDiagnosticPayload]) {
        guard !payloads.isEmpty else { return }
        let box = LargeStack.Box(payloads)
        LargeStack.run(name: "persona.error-reports.metrickit", wait: true) { [self] in
            for p in box.value {
                for d in Self.diagnostics(p) { keep(d) }
            }
        }
    }

    /// Writes `d`'s report unless it is a short hang, or an exception the handler wrote. While the Sentry SDK runs or is
    /// to run (#35649), its own MetricKit integration takes the hang, CPU, disk-write, memory and launch diagnostics, and
    /// its crash handler a crash of a process it ran in: only a crash of a process that never started it (one that died
    /// before its first frame) is written, and the queue hands it to the SDK.
    func keep(_ d: MetricKitReports.Diagnostic) {
        if queue.sdkMayRun {
            guard d.kind == .crash, let pid = d.pid, !SDKProcesses.started(pid, file: sdkProcesses) else { return }
        }
        if d.kind == .crash, let name = d.objcExceptionName, let pid = d.pid, queue.takeExceptionNote(pid: pid, name: name) { return }
        guard let r = MetricKitReports.report(d) else { return }
        queue.write(r)
    }

    private static func diagnostics(_ p: MXDiagnosticPayload) -> [MetricKitReports.Diagnostic] {
        var out: [MetricKitReports.Diagnostic] = []
        for c in p.crashDiagnostics ?? [] {
            var d = values(c, tree: c.callStackTree, kind: .crash, time: p.timeStampEnd)
            d.exceptionType = c.exceptionType?.intValue
            d.exceptionCode = c.exceptionCode?.intValue
            d.signal = c.signal?.intValue
            d.terminationReason = c.terminationReason
            if let reason = c.exceptionReason {
                d.objcExceptionName = reason.exceptionName
                d.objcExceptionFormat = reason.formatString
            }
            out.append(d)
        }
        for h in p.hangDiagnostics ?? [] {
            var d = values(h, tree: h.callStackTree, kind: .hang, time: p.timeStampEnd)
            d.duration = h.hangDuration.converted(to: .seconds).value
            out.append(d)
        }
        for l in p.appLaunchDiagnostics ?? [] {
            var d = values(l, tree: l.callStackTree, kind: .launch, time: p.timeStampEnd)
            d.duration = l.launchDuration.converted(to: .seconds).value
            out.append(d)
        }
        return out
    }

    private static func values(_ d: MXDiagnostic, tree: MXCallStackTree, kind: MetricKitReports.Diagnostic.Kind,
                               time: Date) -> MetricKitReports.Diagnostic {
        var out = MetricKitReports.Diagnostic(kind: kind, callStackTree: tree.jsonRepresentation(), time: time)
        out.appVersion = d.applicationVersion
        out.appBuild = d.metaData.applicationBuildVersion
        out.osVersion = d.metaData.osVersion
        out.deviceType = d.metaData.deviceType
        out.pid = d.metaData.pid
        out.arch = d.metaData.platformArchitecture
        if #available(iOS 26.0, *) { out.bundleIdentifier = d.metaData.bundleIdentifier }
        return out
    }
}
#endif
