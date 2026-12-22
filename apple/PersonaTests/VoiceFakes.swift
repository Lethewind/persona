import CoreVideo
import Foundation
@testable import Persona
import PersonaWire

// Stand-ins for a voice call's socket, audio, permission, screen lock and clock (docs/assistant/voice.md 6.10), so
// VoiceConversation and VoiceCalls run their real logic with no network, microphone or waiting.

/// A clock that only moves when a test says so; `sleep` waits until it has moved far enough.
final class FakeVoiceClock: VoiceClock, @unchecked Sendable {
    private let lock = NSLock()
    private var current: Date
    private var sleepers: [(id: UUID, until: Date, wake: CheckedContinuation<Void, Error>)] = []

    init(_ start: Date = Date(timeIntervalSince1970: 1_800_000_000)) {
        current = start
    }

    var now: Date { lock.withLock { current } }

    /// How many are waiting on it.
    var sleeping: Int { lock.withLock { sleepers.count } }

    func sleep(for duration: Duration) async throws {
        let id = UUID()
        let seconds = Double(duration.components.seconds) + Double(duration.components.attoseconds) / 1e18
        try await withTaskCancellationHandler {
            try await withCheckedThrowingContinuation { (wake: CheckedContinuation<Void, Error>) in
                let cancelled = lock.withLock { () -> Bool in
                    if Task.isCancelled { return true }
                    sleepers.append((id, current.addingTimeInterval(seconds), wake))
                    return false
                }
                if cancelled { wake.resume(throwing: CancellationError()) }
            }
        } onCancel: {
            let wake = lock.withLock { () -> CheckedContinuation<Void, Error>? in
                guard let i = sleepers.firstIndex(where: { $0.id == id }) else { return nil }
                return sleepers.remove(at: i).wake
            }
            wake?.resume(throwing: CancellationError())
        }
    }

    /// Moves time on and wakes every sleeper that is due.
    func advance(_ seconds: TimeInterval) {
        let due = lock.withLock { () -> [CheckedContinuation<Void, Error>] in
            current = current.addingTimeInterval(seconds)
            let now = current
            let due = sleepers.filter { $0.until <= now }.sorted { $0.until < $1.until }
            sleepers.removeAll { $0.until <= now }
            return due.map(\.wake)
        }
        for wake in due { wake.resume() }
    }
}

/// The socket a call opened: what it sent, and the frames a test hands it.
final class FakeVoiceSocket: VoiceSocket, @unchecked Sendable {
    let request: URLRequest
    private let lock = NSLock()
    private var handler: (@MainActor @Sendable (VoiceSocketEvent) -> Void)?
    private var sentTexts: [String] = []
    private var sentAudio: [Data] = []
    private var closedHere = false

    init(_ request: URLRequest) {
        self.request = request
    }

    func open(_ handler: @escaping @MainActor @Sendable (VoiceSocketEvent) -> Void) {
        lock.withLock { self.handler = handler }
    }

    func send(text: String) { lock.withLock { sentTexts.append(text) } }

    func send(data: Data) { lock.withLock { sentAudio.append(data) } }

    func close() {
        lock.withLock {
            closedHere = true
            handler = nil
        }
    }

    var texts: [String] { lock.withLock { sentTexts } }
    var audio: [Data] { lock.withLock { sentAudio } }
    var closed: Bool { lock.withLock { closedHere } }

    /// The text frames it sent, decoded.
    var frames: [[String: Any]] {
        texts.compactMap { (try? JSONSerialization.jsonObject(with: Data($0.utf8))) as? [String: Any] }
    }

    var start: [String: Any]? { frames.first { $0["type"] as? String == "start" } }

    @MainActor func deliver(_ text: String) {
        lock.withLock { handler }?(.text(text))
    }

    @MainActor func deliver(data: Data) {
        lock.withLock { handler }?(.data(data))
    }

    /// The extension's `ready`, protocol 2, bound to `key`; `hold`: it takes a system call's hold frames (#9290).
    @MainActor func ready(_ key: SessionKey, input: Int = 16000, output: Int = 24000, protocolVersion: Int = 2, hold: Bool = false,
                          playout: Bool = false) {
        deliver(#"{"type":"ready","protocol":\#(protocolVersion),"features":["target","runs","asks","resume","suspend"\#(hold ? #","hold""# : "")\#(playout ? #","reply","playout""# : "")],"input_rate":\#(input),"output_rate":\#(output),"target":{"machine_id":"\#(key.machineID)","session_id":"\#(key.sessionID)","kind":"agent","title":"web-api","agent_label":"Claude Code","machine_name":"Mac"}}"#)
    }

    /// The socket goes away from the other side (`status`: the handshake refused with it).
    @MainActor func drop(status: Int? = nil) {
        let handler = lock.withLock { () -> (@MainActor @Sendable (VoiceSocketEvent) -> Void)? in
            defer { self.handler = nil }
            return self.handler
        }
        handler?(.closed(VoiceSocketClose(status: status)))
    }
}

/// The call's audio without a microphone or speaker; a system call's too (#9290: the system activates it).
@MainActor final class FakeVoiceAudio: SystemCallAudio {
    var failStart = false
    var cancelsEcho = true
    /// What a failing start throws.
    var startError = VoiceAudioError.engine
    private(set) var format: VoiceAudioFormat?
    private(set) var reconfigured: [VoiceAudioFormat] = []
    private(set) var played: [Data] = []
    private(set) var cues: [Data] = []
    private(set) var clears = 0
    private(set) var stops = 0
    private(set) var uplink: VoiceUplink?
    private var events: (@MainActor (VoiceAudioEvent) -> Void)?
    /// A system call's: the system activated the session (and has not taken it away).
    private(set) var active = false
    private(set) var activations = 0
    private(set) var deactivations = 0
    private(set) var heldNow = false
    /// The phone's voice chat brought back after an interruption (#9887): how many times, and what the next one throws.
    private(set) var resumes = 0
    var resumeError: (any Error)?
    /// What the next reconfigures throw (an engine that would not start under another app's audio).
    var reconfigureError: (any Error)?
    /// Reconfigures and resumes, in order (#9887: new rates during an interruption go before the resume).
    private(set) var steps: [String] = []
    var onRunning: (@MainActor () -> Void)?
    var onStarting: (@MainActor () -> Void)?

    var running: Bool { uplink != nil }

    func activate() {
        active = true
        activations += 1
        if running { onRunning?() }
    }

    func deactivate() {
        active = false
        deactivations += 1
    }

    func setHeld(_ held: Bool) { heldNow = held }

    func start(_ format: VoiceAudioFormat, uplink: VoiceUplink, events: @escaping @MainActor (VoiceAudioEvent) -> Void) throws {
        if failStart { throw startError }
        self.format = format
        self.uplink = uplink
        self.events = events
    }

    func reconfigure(_ format: VoiceAudioFormat) throws {
        if let reconfigureError { throw reconfigureError }
        self.format = format
        reconfigured.append(format)
        steps.append("reconfigure")
    }

    func resume() throws {
        resumes += 1
        steps.append("resume")
        if let resumeError { throw resumeError }
    }

    func play(_ pcm: Data) { played.append(pcm) }
    /// The avatar's voice with its times (#29298), as it came.
    private(set) var stamped: [(pcm: Data, stamp: VoiceMediaStamp, pause: TimeInterval)] = []
    func play(_ pcm: Data, at stamp: VoiceMediaStamp, after pause: TimeInterval) {
        stamped.append((pcm, stamp, pause))
        played.append(pcm)
    }
    /// Where the avatar's voice is heard now, as the test says.
    var playhead: VoiceMediaStamp?
    func cue(_ pcm: Data) { cues.append(pcm) }
    func clear() { clears += 1 }

    /// The extension's reply edges, in order (`true`: began).
    /// What is still to be heard, as the test sets it (`playout` reports, #33179); nil: not measured.
    var pending: TimeInterval?
    private(set) var replies: [Bool] = []
    func reply(_ open: Bool) { replies.append(open) }
    /// What the call reads as it ends or changes voice.
    var lead = VoiceLead()
    /// Where the call started the jitter buffer, each time.
    private(set) var startedLeads: [Int] = []
    func startLead(at level: Int) { startedLeads.append(level) }

    func stop() {
        stops += 1
        uplink = nil
        events = nil
    }

    /// What the microphone heard, at the rate the audio runs at.
    func capture(_ pcm: Data) {
        uplink?.push(pcm, rate: format?.inputRate ?? 16000)
    }

    func emit(_ event: VoiceAudioEvent) { events?(event) }

    /// The session interrupted, as `PhoneVoiceAudio(session: .system)` hears it: its engine goes and the session is not
    /// the call's until the next `activate`, whether or not the system also says so (`didDeactivate`).
    func interruptSystemSession() {
        active = false
        events?(.interrupted)
    }

    /// A route change the engine could not be wired again for: a new engine, voice processing turned on again, as
    /// `PhoneVoiceAudio.rebuild` tells a system call.
    func rebuildEngine() {
        onStarting?()
        onRunning?()
    }
}

struct FakeMicPermission: MicPermission {
    var allowed = true
    func request() async -> Bool { allowed }
}

@MainActor final class FakeIdleTimer: IdleTimerControl {
    var isDisabled = false {
        didSet { changes.append(isDisabled) }
    }
    private(set) var changes: [Bool] = []
}

/// Everything a call needs, faked; `deps` hands them to a VoiceConversation or VoiceCalls.
@MainActor final class VoiceRig {
    let hub = FakeHub()
    let clock = FakeVoiceClock()
    let audio = FakeVoiceAudio()
    let idleTimer = FakeIdleTimer()
    let microphone = RecordingMicrophone()
    var allowed = true
    var session: Session?
    var voice: String? = "marin"
    private(set) var sockets: [FakeVoiceSocket] = []
    /// What a call told its system call's manager (`VoiceDeps.callEvents`).
    private(set) var heard: [VoiceCallEvent] = []

    var socket: FakeVoiceSocket? { sockets.last }

    /// A group of its own per rig: the rates a call learns are remembered per group and extension.
    let key = SessionKey(group: "g-" + UUID().uuidString, machineID: "m1", sessionID: "s1")
    /// Where the rig's calls remember how far each voice's jitter buffer grew: never the app's own defaults.
    let leads = VoiceLeadMemory(defaults: UserDefaults(suiteName: "PersonaTests.VoiceRig")!)

    var api: APIClient {
        var c = hub.client
        c.extensionsAPI = true
        return c
    }

    /// The avatar's decoders, newest last (#29298), its schedule's clock and where its switch is kept.
    private(set) var decoders: [FakeAvatarDecoder] = []
    var avatarNow: TimeInterval = 100
    let avatarDefaults = UserDefaults(suiteName: "PersonaTests.VoiceRig.avatar-" + UUID().uuidString)!
    /// The avatar's poster by version (#30533); nil: none (as the hub's 404).
    var avatarPoster: @MainActor (String) async -> Data? = { _ in nil }

    var deps: VoiceDeps {
        var deps = VoiceDeps(api: { self.api },
                  socket: { request, _ in
                      let socket = FakeVoiceSocket(request)
                      self.sockets.append(socket)
                      return socket
                  },
                  audio: { self.audio },
                  mic: FakeMicPermission(allowed: allowed), microphone: microphone, idleTimer: idleTimer, clock: clock,
                  session: { _ in self.session }, voice: { _, _, _ in self.voice }, callEvents: { self.heard.append($0) },
                  leads: leads)
        deps.avatarDecoder = { onPicture in
            let decoder = FakeAvatarDecoder(onPicture)
            self.decoders.append(decoder)
            return decoder
        }
        deps.avatarNow = { self.avatarNow }
        deps.avatarDefaults = avatarDefaults
        deps.avatarPoster = { _, _, version in await self.avatarPoster(version) }
        return deps
    }

    /// The voice extension's id (a test of what is kept per extension names its own).
    var extensionID = "voice"

    func call(_ key: SessionKey? = nil, surface: VoiceSurface = .phone, recent: [VoiceLine] = []) -> VoiceConversation {
        VoiceConversation(key: key ?? self.key, extensionID: extensionID, surface: surface, recent: recent, deps: deps)
    }

    /// Waits (at most two seconds) for work the call started on its own tasks.
    func waitUntil(_ condition: () -> Bool) async {
        let deadline = Date.now.addingTimeInterval(2)
        while !condition(), Date.now < deadline { try? await Task.sleep(for: .milliseconds(5)) }
    }

    /// Moves the clock on once something sleeps on it, then lets the woken tasks run.
    func advance(_ seconds: TimeInterval, sleepers: Int = 1) async {
        await waitUntil { clock.sleeping >= sleepers }
        clock.advance(seconds)
        for _ in 0..<20 { await Task.yield() }
    }

    static func session(_ json: String) -> Session {
        try! JSON.decoder.decode(Session.self, from: Data(json.utf8))
    }
}

extension Data {
    /// PCM16 of `count` samples, all `value`.
    static func pcm(_ count: Int, _ value: Int16 = 1000) -> Data {
        VoicePCM.data([Int16](repeating: value, count: count))
    }
}

/// The avatar's decoder without VideoToolbox (#29298): it keeps the units it got, and a test says which of them
/// "decoded" (`picture`), with a tiny pixel buffer as the picture.
final class FakeAvatarDecoder: VoiceAvatarDecoding, @unchecked Sendable {
    private let lock = NSLock()
    private let onPicture: @MainActor @Sendable (VoiceMediaStamp, VoiceAvatarPicture) -> Void
    private var got: [VoiceAvatarAccessUnit] = []
    private var resets = 0

    init(_ onPicture: @escaping @MainActor @Sendable (VoiceMediaStamp, VoiceAvatarPicture) -> Void) {
        self.onPicture = onPicture
    }

    func decode(_ unit: VoiceAvatarAccessUnit) { lock.withLock { got.append(unit) } }
    func reset() { lock.withLock { resets += 1 } }

    var units: [VoiceAvatarAccessUnit] { lock.withLock { got } }

    /// A picture at `stamp`, as the real decoder hands one over.
    @MainActor func picture(_ stamp: VoiceMediaStamp) {
        onPicture(stamp, VoiceAvatarPicture(buffer: Self.buffer))
    }

    static var buffer: CVPixelBuffer {
        var pb: CVPixelBuffer?
        CVPixelBufferCreate(nil, 2, 2, kCVPixelFormatType_32BGRA, nil, &pb)
        return pb!
    }
}
