import AudioToolbox
import AVFoundation
import Foundation
import os
import PersonaKit

// The call's audio on an iPhone and in CarPlay (docs/assistant/voice.md 6.4). Adapted from the audio half of the earlier
// CarPlay `DuplexVoiceSession` in PR #1931 (coordination in #1951); #1931 now calls through `VoiceConversation`
// with this engine. Play-and-record / voice-chat with voice processing, AVAudioConverter down to the extension's
// PCM16, an AVAudioPlayerNode at its output rate behind a short jitter buffer (`VoicePlayout`, #4430) that reads how much
// the player has left off its render position (`VoicePlayerClock`, #13963), dropping what `clear` cancels by generation,
// and ending on a call or a media services reset. The microphone goes into a
// `VoiceUplink` (held until `ready`, muted as silence, measured for the orb). The route follows `VoiceRoute` (#3015): a connected headset plays and records, else the loudspeaker,
// and a device coming or going during the call is followed; a route change rebuilds the tap and converter (or the whole
// engine) instead of ending the call; voice processing that will not run falls back to plain capture. Nothing reads
// `engine.inputNode` before `VoiceCapture.plan` says there is an input that starts (#5029): the simulator records
// without voice processing, after a short AudioQueue recording proved the Mac lets it. Only APIs in the Xcode 26.0 SDK.
//
// A system call to Persona (#9290) runs it on the system's session (`PhoneVoiceAudio(session: .system)`): nothing sets
// the category or activates it (the call's manager set the category before the call, and the system activates the session
// for it), nothing moves the route (the system routes calls, the owner picks the speaker), the engine starts only once
// the system activated the session (`activate`) and stops when it takes it away (`deactivate`) without the call ending,
// and a route change does not start it again while the session is not the call's or the call is on hold. In-app voice
// chat, CarPlay and the meeting's spoken answers keep the app's own session as before.

/// Turns the microphone's buffers into PCM16 at the extension's input rate and hands them to the uplink. The tap calls
/// `feed` on the audio thread, one buffer at a time (the converter's one-buffer handoff is #1931's).
nonisolated final class VoiceCapturePump: @unchecked Sendable {
    private let converter: AVAudioConverter
    private let target: AVAudioFormat
    private let sourceRate: Double
    private let uplink: VoiceUplink
    private let rate: Int
    // Touched only from the audio thread (feed) and the converter's input block, which runs inside feed.
    private var input: AVAudioPCMBuffer?
    private var supplied = false

    init(converter: AVAudioConverter, target: AVAudioFormat, sourceRate: Double, uplink: VoiceUplink, rate: Int) {
        self.converter = converter
        self.target = target
        self.sourceRate = sourceRate
        self.uplink = uplink
        self.rate = rate
    }

    func feed(_ buffer: AVAudioPCMBuffer) {
        guard sourceRate > 0,
              let out = AVAudioPCMBuffer(pcmFormat: target,
                                         frameCapacity: AVAudioFrameCount(Double(buffer.frameLength) * target.sampleRate / sourceRate) + 1)
        else { return }
        input = buffer
        supplied = false
        var failure: NSError?
        let status = converter.convert(to: out, error: &failure, withInputFrom: { _, inputStatus in
            self.supply(inputStatus)
        })
        input = nil
        guard status != .error, failure == nil, out.frameLength > 0, let channel = out.int16ChannelData?[0] else { return }
        uplink.push(VoicePCM.data(UnsafeBufferPointer(start: channel, count: Int(out.frameLength))), rate: rate)
    }

    private func supply(_ status: UnsafeMutablePointer<AVAudioConverterInputStatus>) -> AVAudioBuffer? {
        guard !supplied, let buffer = input else {
            status.pointee = .noDataNow
            return nil
        }
        supplied = true
        status.pointee = .haveData
        return buffer
    }
}

/// Whether the simulator's input starts, asked before a call reads `AVAudioEngine.inputNode` (#5029). The simulator
/// records from the Mac's microphone through the Mac's audio server; where the Mac does not let it (seen on a Mac that
/// had never decided whether the simulator may use the microphone), the input never starts. The engine's I/O unit then
/// waits on its setup RPC, which times out and aborts the app; an AudioQueue waits in `AudioQueueStart` instead, without
/// aborting. So a short AudioQueue recording runs first on a queue of its own, and the call waits for it a moment. One
/// that does not come back is left waiting, and no other starts until it does.
nonisolated final class VoiceInputProbe: @unchecked Sendable {
    static let shared = VoiceInputProbe(attempt: VoiceInputProbe.recordBriefly)
    /// A simulator whose input works starts it in well under this.
    static let timeout: TimeInterval = 3

    private let attempt: @Sendable () -> OSStatus
    private let queue = DispatchQueue(label: "voice.input-probe")
    private let lock = NSLock()
    // Guarded by `lock`.
    private var outstanding = false
    private var status: OSStatus = noErr

    init(attempt: @escaping @Sendable () -> OSStatus) {
        self.attempt = attempt
    }

    /// An attempt has not come back yet.
    var isOutstanding: Bool { lock.withLock { outstanding } }

    /// Blocks the caller for at most `timeout`.
    func run(timeout: TimeInterval = VoiceInputProbe.timeout) -> VoiceCapture.Probe {
        let free = lock.withLock {
            guard !outstanding else { return false }
            outstanding = true
            return true
        }
        guard free else { return .timedOut }
        let done = DispatchSemaphore(value: 0)
        queue.async { [self] in
            let result = attempt()
            lock.withLock {
                status = result
                outstanding = false
            }
            done.signal()
        }
        guard done.wait(timeout: .now() + timeout) == .success else { return .timedOut }
        let result = lock.withLock { status }
        return result == noErr ? .started : .failed(result)
    }

    /// Starts and stops a mono 16-bit recording: noErr once the input ran.
    private static func recordBriefly() -> OSStatus {
        var format = AudioStreamBasicDescription(mSampleRate: 16000, mFormatID: kAudioFormatLinearPCM,
                                                 mFormatFlags: kLinearPCMFormatFlagIsSignedInteger | kLinearPCMFormatFlagIsPacked,
                                                 mBytesPerPacket: 2, mFramesPerPacket: 1, mBytesPerFrame: 2, mChannelsPerFrame: 1,
                                                 mBitsPerChannel: 16, mReserved: 0)
        var made: AudioQueueRef?
        var status = AudioQueueNewInputWithDispatchQueue(&made, &format, 0, DispatchQueue.global(qos: .utility)) { @Sendable _, _, _, _, _ in }
        guard status == noErr, let queue = made else { return status }
        defer { AudioQueueDispose(queue, true) }
        var buffer: AudioQueueBufferRef?
        status = AudioQueueAllocateBuffer(queue, 3200, &buffer)
        guard status == noErr, let buffer else { return status }
        status = AudioQueueEnqueueBuffer(queue, buffer, 0, nil)
        guard status == noErr else { return status }
        status = AudioQueueStart(queue, nil)
        if status == noErr { AudioQueueStop(queue, true) }
        return status
    }
}

@MainActor final class PhoneVoiceAudio: SystemCallAudio {
    nonisolated static let log = Logger(subsystem: "persona", category: "voice")

    /// Whose the audio session is: the app's (in-app voice chat, CarPlay), or the system's (a call to Persona, #9290).
    nonisolated enum SessionOwner: Equatable, Sendable {
        case app, system
    }

    let owner: SessionOwner
    /// The system's session only: the system activated it for the call and has not taken it away.
    private var systemActive = false
    /// The system's session only: the call is on hold (nothing starts the engine again until it is not).
    private var held = false
    /// The system's session only, on the simulator: its input is tried once the session is the call's.
    private var probeLater = false
    /// The app's session only: interrupted (a phone call, Siri, another app's audio), and not resumed yet (#9887): nothing
    /// starts the engine again until `resume`, not a route change and not new rates (`reconfigure`).
    private var interruptedNow = false
    /// The app's session only: new rates came while it was interrupted (a `ready` before the first one's audio, or after
    /// a reconnect): kept in `format`, and the engine wired for them by `resume`.
    private var rewireOnResume = false
    var onRunning: (@MainActor () -> Void)?
    var onStarting: (@MainActor () -> Void)?

    init(session owner: SessionOwner = .app) {
        self.owner = owner
    }

    /// Whether the microphone runs with echo cancellation (false on the simulator and where voice processing would not start).
    private(set) var cancelsEcho = false

    private var engine: AVAudioEngine?
    /// The engine's input node, once `wire` has read it: taking the tap off goes through this, not `engine.inputNode`
    /// (reading that property again can set the I/O unit up again).
    private var input: AVAudioInputNode?
    private var player: AVAudioPlayerNode?
    private var playFormat: AVAudioFormat?
    private var pump: VoiceCapturePump?
    private var uplink: VoiceUplink?
    private var format = VoiceAudioFormat.provisional
    private var events: (@MainActor (VoiceAudioEvent) -> Void)?
    /// Bumped by `clear` and every rebuild: completions of buffers scheduled before are ignored.
    private var generation = 0
    /// The loudness of the voice's buffers still queued, in order: the first is the one playing. Emptied by completions,
    /// which come an output latency after the player rendered the buffer: for the orb and `.playing`, which follow what is
    /// heard, never for whether the player has run dry (`clock`).
    private var queued: [Float] = []
    /// Where what was scheduled on the player ends on its timeline: how much it still has to play, for `playout`.
    private var clock = VoicePlayerClock()
    /// How long after the player renders a sample it is heard (the route's output latency and the I/O buffer), read as
    /// the player is wired: the avatar's pictures follow what is heard (`playhead`).
    private var heardLag: TimeInterval = 0
    /// The voice held back until enough of it has gathered (#4430), and the wait that plays it anyway (set for `holdDue`).
    private var playout = VoicePlayout<Piece>(rate: VoiceFrame.defaultOutputRate)
    private var holdTimer: Task<Void, Never>?
    private var holdDue: TimeInterval?
    /// A clear stops the player off the main actor (`flush`): until it is done nothing touches the node here, and what
    /// is to play waits in `afterFlush`. `flushEpoch` tells a flush's late answer from the current one's.
    private var flushing = false
    private var flushEpoch = 0
    private var afterFlush: [Piece] = []
    /// How often the voice ran dry mid-reply this call (#12922), for the log's last line.
    private var stalls = 0
    private var activated = false
    private var audioLease: AudioSessionBroker.Lease?
    private var observers: [NSObjectProtocol] = []
    /// The engine's configuration-change observer: a rebuilt engine gets its own.
    private var engineObserver: NSObjectProtocol?
    /// How the microphone was opened at the start: a rebuilt engine opens it the same way.
    private var capture = VoiceCapture.voiceProcessing
    private var route = VoiceRoute.Follower(startedAt: .now)
    /// The call asked for a microphone or the loudspeaker: taken back at the end, so a recording or dictation after it
    /// starts from the system's own route.
    private var preferredInput = false
    private var overrodeOutput = false

    /// Bluetooth explicitly (#3015): hands-free first, so a headset's microphone records too (`.voiceChat` implies it,
    /// said here so nothing depends on that); A2DP only so a device that can only listen (a speaker, headphones without
    /// hands-free) still plays the voice, with the phone's microphone. A device with both is routed over hands-free (the
    /// SDK: HFP ports get the higher priority). The loudspeaker, not the earpiece, when nothing is connected. No AirPlay:
    /// its delay is too long for a conversation.
    static let sessionOptions: AVAudioSession.CategoryOptions = [.defaultToSpeaker, .allowBluetoothHFP, .allowBluetoothA2DP]
    /// A system call's (#9290): Bluetooth as above, and the earpiece when nothing is connected, as a phone call; the owner
    /// turns the speaker on in the call page or the system's call UI.
    static let callSessionOptions: AVAudioSession.CategoryOptions = [.allowBluetoothHFP, .allowBluetoothA2DP]

    func start(_ format: VoiceAudioFormat, uplink: VoiceUplink, events: @escaping @MainActor (VoiceAudioEvent) -> Void) throws {
        stop(waiting: true)
        self.format = format
        self.uplink = uplink
        self.events = events
        if owner == .system { return try startOnSystemSession() }
        let broker = AudioSessionBroker.shared
        do {
            try broker.setCategory(.playAndRecord, mode: .voiceChat, options: Self.sessionOptions)
            try broker.setActive(true)
        } catch {
            Self.log.error("voice: audio session failed: \(error.localizedDescription, privacy: .public)")
            throw VoiceAudioError.session
        }
        activated = true
        audioLease = broker.acquire(id: "voice.conversation", module: "voice", kind: .voiceConversation)
        // The route before the engine, so it is built for the device that plays.
        route = VoiceRoute.Follower(startedAt: .now)
        follow(route.starting(Self.snapshot(broker)), why: "start")
        let capture = VoiceCapture.plan(recordingAllowed: AVAudioApplication.shared.recordPermission == .granted,
                                        inputAvailable: broker.isInputAvailable, simulator: VoiceCapture.simulator,
                                        probe: { VoiceInputProbe.shared.run() })
        self.capture = capture
        do {
            switch capture {
            case .unavailable(let problem):
                Self.log.error("voice: no microphone to record from (\(String(describing: problem), privacy: .public))")
                throw problem == .permission ? VoiceAudioError.permission : VoiceAudioError.noInput
            case .voiceProcessing, .plain:
                try build(voiceProcessing: capture == .voiceProcessing)
            }
        } catch {
            stop()
            throw error
        }
        observe()
        // Once more with the engine running: voice processing can move the route as it starts.
        follow(route.starting(Self.snapshot(broker)), why: "engine")
    }

    /// The system's session: the microphone is planned now, as `start` frames read `cancelsEcho` before any engine
    /// exists, and opened once the system activated the session (now, if it already did).
    private func startOnSystemSession() throws {
        let allowed = AVAudioApplication.shared.recordPermission == .granted
        let capture: VoiceCapture
        if VoiceCapture.simulator, allowed, !systemActive {
            // The simulator's input is tried (`VoiceInputProbe`) only once the session is the call's: before that no
            // recording can start on it (seen with the real call service, -showSystemCallService).
            capture = .plain
            probeLater = true
        } else {
            // Before the system activates the session it may not list the input yet: `bringUp` looks again.
            capture = VoiceCapture.plan(recordingAllowed: allowed, inputAvailable: AudioSessionBroker.shared.isInputAvailable || !systemActive,
                                        simulator: VoiceCapture.simulator, probe: { VoiceInputProbe.shared.run() })
        }
        self.capture = capture
        switch capture {
        case .unavailable(let problem):
            Self.log.error("voice: no microphone to record from (\(String(describing: problem), privacy: .public))")
            stop()
            throw problem == .permission ? VoiceAudioError.permission : VoiceAudioError.noInput
        case .voiceProcessing:
            cancelsEcho = true
        case .plain:
            cancelsEcho = false
        }
        observe()
        bringUp()
    }

    /// The system activated the call's session: the engine starts (a stopped one again).
    func activate() {
        guard owner == .system else { return }
        systemActive = true
        if engine == nil { bringUp() } else { routeChanged() }
    }

    /// The system took the session away (a hold, another call): the engine goes, the call stays.
    func deactivate() {
        guard owner == .system else { return }
        systemActive = false
        tearDown()
    }

    func setHeld(_ on: Bool) {
        guard owner == .system, held != on else { return }
        held = on
        guard !on, systemActive else { return }
        if engine == nil { bringUp() } else { routeChanged() }
    }

    /// The system's session: the engine, once `start` came and the system activated the session, and not while the call
    /// is on hold (taking it off hold brings it up).
    private func bringUp() {
        guard owner == .system, systemActive, !held, events != nil, engine == nil else { return }
        let broker = AudioSessionBroker.shared
        if probeLater {
            probeLater = false
            capture = VoiceCapture.plan(recordingAllowed: AVAudioApplication.shared.recordPermission == .granted,
                                        inputAvailable: broker.isInputAvailable, simulator: true, probe: { VoiceInputProbe.shared.run() })
        }
        if case .unavailable(let problem) = capture {
            Self.log.error("voice: no microphone to record from on the call (\(String(describing: problem), privacy: .public))")
            events?(.failed)
            return
        }
        guard broker.isInputAvailable else {
            Self.log.error("voice: the call's audio session has no input")
            events?(.failed)
            return
        }
        do {
            try build(voiceProcessing: capture == .voiceProcessing)
        } catch {
            Self.log.error("voice: the call's engine would not start: \(error.localizedDescription, privacy: .public)")
            events?(.failed)
            return
        }
        watchEngine()
        // Port kinds only, never device names (they can carry a person's name).
        Self.log.notice("voice: call audio on (echo cancellation \(self.cancelsEcho, privacy: .public), \(Self.describe(broker), privacy: .public))")
        onRunning?()
    }

    /// The system's session: the engine goes, and what was queued to play with it; the uplink, the events and the
    /// observers stay for the next `activate`.
    private func tearDown() {
        settleFlush()
        dropQueued("dropped as the system took the call's audio away")
        if let engineObserver { NotificationCenter.default.removeObserver(engineObserver) }
        engineObserver = nil
        input?.removeTap(onBus: 0)
        engine?.stop()
        player?.stop()
        engine = nil
        input = nil
        player = nil
        playFormat = nil
        pump = nil
        clock.restart()
    }

    func reconfigure(_ format: VoiceAudioFormat) throws {
        guard format != self.format else { return }
        self.format = format
        // Interrupted (#9887): the engine stays down, as the system left it; `resume` wires it for these rates. Started
        // now it would be refused while the other audio has the session, and the voice chat would end instead of pausing.
        if owner == .app, interruptedNow {
            rewireOnResume = engine != nil
            return
        }
        guard let engine else { return }
        stopForRewire(engine)
        try rewire(engine)
    }

    func play(_ pcm: Data) { schedule(pcm, voice: true) }

    func play(_ pcm: Data, at stamp: VoiceMediaStamp, after pause: TimeInterval) {
        schedule(pcm, voice: true, stamp: stamp, pause: pause)
    }

    /// The avatar's timeline as it is heard now (#29298): the player's render position less what is still on its way
    /// to the speaker, read off the timed buffers it has (`VoicePlayerClock.playhead`). Nil while nothing timed plays.
    var playhead: VoiceMediaStamp? {
        guard !flushing, let player, engine?.isRunning == true, player.isPlaying, let rendered = player.renderedSeconds else { return nil }
        return clock.playhead(heard: rendered - heardLag)
    }

    /// What of the voice given to `play` is not heard yet (`playout` reports, #33179): held by the jitter buffer, still
    /// in the player, and on its way to the speaker after the player rendered it.
    var pending: TimeInterval? {
        let held = playout.heldSeconds
        guard !flushing, let player, engine?.isRunning == true, player.isPlaying,
              let left = clock.left(rendered: player.renderedSeconds), left > 0 else { return held }
        return held + left + heardLag
    }

    func cue(_ pcm: Data) { schedule(pcm, voice: false) }

    /// A reply began, or ended: then what is held plays now, without waiting for `quiet` or the lead (#14933).
    func reply(_ open: Bool) {
        guard !open else {
            playout.replyBegan()
            logEndedReply()
            return holdUntilDue()
        }
        let ready = playout.replyEnded()
        logEndedReply()
        holdUntilDue()
        guard let player, engine?.isRunning == true else { return }
        for piece in ready { enqueue(piece.buffer, level: piece.level, stamp: piece.stamp, on: player) }
    }

    var lead: VoiceLead { playout.lead }

    func startLead(at level: Int) {
        dropHeld()
        playout = VoicePlayout(rate: playout.rate, level: level)
        if level > 0 {
            let lead = Int(playout.leadNow * 1000)
            Self.log.notice("voice: this voice came slower than it plays on a call before: gathering \(lead, privacy: .public) ms before playing")
        }
    }

    func clear() {
        logCut("cut off")
        generation += 1
        dropHeld()
        let was = !queued.isEmpty
        queued = []
        afterFlush = []
        if let player {
            clock.restart()
            flush(player)
        }
        if was {
            events?(.outputLevel(0))
            events?(.playing(false))
        }
    }

    /// Stops `player` off the main actor (#29298): `AVAudioPlayerNode.stop()` waits on the engine's own timer queue
    /// (#28858), which held the main thread for seconds at Interrupt Voice (9 s on a loaded simulator), with the call
    /// screen and the avatar's video frozen on the cut reply. The player is muted at once; what comes meanwhile waits
    /// (`afterFlush`) and goes to it once it stopped and plays again (`flushed`). A clear during a flush (Interrupt Voice,
    /// then the extension's clear) stops it once more after the first, and leaves the node alone meanwhile: it is muted
    /// already, and the teardown queue may be inside its `stop()`.
    private func flush(_ player: AVAudioPlayerNode) {
        if !flushing { player.volume = 0 }
        flushEpoch += 1
        flushing = true
        let epoch = flushEpoch
        let node = VoiceAudioTeardown.Node(player: player)
        VoiceAudioTeardown.queue.async { [weak self] in
            node.player.stop()
            DispatchQueue.main.async { MainActor.assumeIsolated { self?.flushed(epoch, node.player) } }
        }
    }

    /// The flush's stop is done: the player plays again at full volume, with what came meanwhile.
    private func flushed(_ epoch: Int, _ stopped: AVAudioPlayerNode) {
        guard epoch == flushEpoch, flushing else { return }
        flushing = false
        let held = afterFlush
        afterFlush = []
        guard stopped === player else { return }
        stopped.volume = 1
        clock.restart()
        guard engine?.isRunning == true else { return }
        stopped.play()
        // A cue was held with a level below 0 (it has none: it is not the voice).
        for piece in held { enqueue(piece.buffer, level: piece.level < 0 ? nil : piece.level, stamp: piece.stamp, on: stopped) }
    }

    /// Stops the engine to wire it again (new rates, back from an interruption): a clear's stop still running off the
    /// main actor finishes first, so the engine never stops under it (#29298).
    private func stopForRewire(_ engine: AVAudioEngine) {
        settleFlush()
        engine.stop()
    }

    /// Before the graph changes on the main actor (a new route, a new engine, the system taking the session): a flush still
    /// stopping the player finishes first, so two threads never work on the node at once. What it held goes with it.
    private func settleFlush() {
        guard flushing else { return }
        VoiceAudioTeardown.queue.sync {}
        flushEpoch += 1
        flushing = false
        afterFlush = []
        player?.volume = 1
    }

    /// The app's session after an interruption that may go on (#9887, the phone's voice chat): active again, and the
    /// engine running again on it (set up again, or a new one). Throws when the session or the engine will not come back:
    /// the voice chat ends then, with Continue.
    func resume() throws {
        guard owner == .app, events != nil else { return }
        interruptedNow = false
        let newRates = rewireOnResume
        rewireOnResume = false
        let broker = AudioSessionBroker.shared
        do {
            try broker.setActive(true)
        } catch {
            Self.log.error("voice: the audio session would not come back after the interruption: \(error.localizedDescription, privacy: .public)")
            throw VoiceAudioError.session
        }
        activated = true
        if audioLease == nil {
            audioLease = broker.acquire(id: "voice.conversation", module: "voice", kind: .voiceConversation)
        }
        guard let engine else { return }
        // Running again by itself, and at the rates it runs at: nothing to do.
        guard !engine.isRunning || newRates else { return }
        stopForRewire(engine)
        do {
            try rewire(engine)
        } catch {
            try rebuild()
        }
        Self.log.notice("voice: audio back after the interruption (\(Self.describe(broker), privacy: .public))")
    }

    /// The call ended (or the voice chat did): its audio graph goes down off the main actor and the session is handed back
    /// once it is down (`VoiceAudioTeardown`). Hanging up used to wait here, on the main thread, for
    /// `AVAudioPlayerNode.stop()`, which waits on the engine's own timer queue.
    func stop() { stop(waiting: false) }

    /// `waiting`: take the graph down before returning, for a start about to build a new one on the same session (`start`
    /// runs it, so a new engine never comes up while the old one still runs). Either way it goes down on the teardown
    /// queue, in order behind any earlier teardown.
    private func stop(waiting: Bool) {
        // A flush still stopping the player is ahead of the graph on the teardown queue; its answer finds no player.
        flushEpoch += 1
        flushing = false
        afterFlush = []
        probeLater = false
        interruptedNow = false
        rewireOnResume = false
        for token in observers { AudioSessionBroker.shared.removeObserver(token) }
        observers = []
        if let engineObserver { NotificationCenter.default.removeObserver(engineObserver) }
        engineObserver = nil
        let graph = VoiceAudioTeardown.Graph(engine: engine, player: player, input: input)
        engine = nil
        input = nil
        player = nil
        playFormat = nil
        pump = nil
        generation += 1
        dropHeld()
        queued = []
        clock.restart()
        if stalls > 0 {
            let times = stalls, lead = Int(playout.leadNow * 1000)
            Self.log.notice("voice: ran dry mid-reply \(times, privacy: .public) times this call; the lead reached \(lead, privacy: .public) ms")
        }
        stalls = 0
        playout = VoicePlayout(rate: format.outputRate)
        audioLease?.release()
        audioLease = nil
        // The session is handed back only once the graph is down: deactivating it under running I/O fails and leaves it
        // active. Not if a voice took it again meanwhile (this one started again, or another took the voice lease).
        let handBack = activated ? VoiceAudioTeardown.HandBack(preferredInput: preferredInput, overrodeOutput: overrodeOutput) : nil
        activated = false
        preferredInput = false
        overrodeOutput = false
        events = nil
        uplink = nil
        let taken: @MainActor @Sendable () -> Bool = { [weak self] in
            self?.activated == true || AudioSessionBroker.shared.activeLeases.contains { $0.kind == .voiceConversation }
        }
        if waiting {
            VoiceAudioTeardown.queue.sync { graph.takeDown() }
            handBack?.run(unless: taken)
        } else {
            VoiceAudioTeardown.queue.async {
                graph.takeDown()
                guard let handBack else { return }
                DispatchQueue.main.async { MainActor.assumeIsolated { handBack.run(unless: taken) } }
            }
        }
    }

    #if DEBUG
    /// Tests: a graph for `stop` to take down, with no session, engine wiring or microphone; `format`, the voice's to
    /// play through it.
    func adoptForTesting(engine: AVAudioEngine, player: AVAudioPlayerNode, format: AVAudioFormat? = nil) {
        self.engine = engine
        self.player = player
        playFormat = format
    }
    #endif

    // MARK: Engine

    /// Voice processing first, so the speaker's sound is taken out of the microphone; where it will not run, plain capture.
    /// Only after `VoiceCapture.plan` said the input starts: the first read of `engine.inputNode` sets the I/O unit up.
    private func build(voiceProcessing: Bool) throws {
        let engine = AVAudioEngine()
        let previouslyCancelledEcho = cancelsEcho
        cancelsEcho = false
        if voiceProcessing {
            do {
                // Before the formats are read: voice processing changes the input node's format.
                try engine.inputNode.setVoiceProcessingEnabled(true)
                cancelsEcho = true
            } catch {
                Self.log.notice("voice: no voice processing, capturing without echo cancellation: \(error.localizedDescription, privacy: .public)")
            }
        } else {
            Self.log.notice("voice: the simulator, capturing without echo cancellation")
        }
        do {
            try wire(engine)
            engine.prepare()
            try engine.start()
            self.engine = engine
        } catch where cancelsEcho {
            // Voice processing that turns on and then will not let the engine start.
            Self.log.notice("voice: the engine would not start with voice processing, capturing without echo cancellation")
            input?.removeTap(onBus: 0)
            engine.stop()
            cancelsEcho = false
            let plain = AVAudioEngine()
            try wire(plain)
            plain.prepare()
            do { try plain.start() } catch { throw VoiceAudioError.engine }
            self.engine = plain
        }
        if cancelsEcho != previouslyCancelledEcho { events?(.echoCancellation(cancelsEcho)) }
    }

    /// The tap and the converter for the input's format as it is now, and a player at the output rate.
    private func wire(_ engine: AVAudioEngine) throws {
        guard let uplink,
              let playFormat = AVAudioFormat(commonFormat: .pcmFormatFloat32, sampleRate: Double(format.outputRate),
                                             channels: 1, interleaved: false),
              let captureFormat = AVAudioFormat(commonFormat: .pcmFormatInt16, sampleRate: Double(format.inputRate),
                                                channels: 1, interleaved: true)
        else { throw VoiceAudioError.format }
        let input = engine.inputNode
        let hardware = input.outputFormat(forBus: 0)
        guard hardware.sampleRate > 0, hardware.channelCount > 0,
              let converter = AVAudioConverter(from: hardware, to: captureFormat) else { throw VoiceAudioError.format }
        let player = AVAudioPlayerNode()
        engine.attach(player)
        engine.connect(player, to: engine.mainMixerNode, format: playFormat)
        let pump = VoiceCapturePump(converter: converter, target: captureFormat, sourceRate: hardware.sampleRate,
                                    uplink: uplink, rate: format.inputRate)
        Self.installTap(input, pump)
        self.input = input
        self.player = player
        self.playFormat = playFormat
        self.pump = pump
        // A new player for the same call: the link is the one the voice stalled on, so the raised lead stays (#12922).
        playout = playout.moved(to: format.outputRate)
        clock.restart()
        let broker = AudioSessionBroker.shared
        heardLag = max(0, broker.outputLatency + broker.ioBufferDuration)
    }

    /// Takes the engine apart and puts it together again for the input as it is now (a new route or new rates). What
    /// was queued to play is gone with the old player.
    private func rewire(_ engine: AVAudioEngine) throws {
        settleFlush()
        dropQueued("dropped as the player was set up again")
        input?.removeTap(onBus: 0)
        input = nil
        if let player { engine.detach(player) }
        player = nil
        pump = nil
        // The new route may have no input (#5029): reading the input node then would set up an I/O unit that cannot start.
        guard AudioSessionBroker.shared.isInputAvailable else { throw VoiceAudioError.noInput }
        try wire(engine)
        engine.prepare()
        do { try engine.start() } catch { throw VoiceAudioError.engine }
    }

    /// A new engine for the route as it is now, opened the way the call started (voice processing, plain capture if it
    /// will not run): the old one would not start again there (voice processing on a route it does not run on, a
    /// headset still coming up).
    private func rebuild() throws {
        settleFlush()
        dropQueued("dropped with the old engine")
        if let engineObserver { NotificationCenter.default.removeObserver(engineObserver) }
        engineObserver = nil
        input?.removeTap(onBus: 0)
        engine?.stop()
        engine = nil
        input = nil
        player = nil
        playFormat = nil
        pump = nil
        guard AudioSessionBroker.shared.isInputAvailable else { throw VoiceAudioError.noInput }
        // A system call's manager hears of the new engine both ways: voice processing turning on again can surface as a
        // system mute, which is the engine's and not the owner's until a moment after it runs.
        if owner == .system { onStarting?() }
        try build(voiceProcessing: capture == .voiceProcessing)
        watchEngine()
        if owner == .system { onRunning?() }
    }

    /// What was queued to play is gone with the old player (`what` happened to it, for the log).
    private func dropQueued(_ what: String) {
        logCut(what)
        let was = !queued.isEmpty
        generation += 1
        dropHeld()
        queued = []
        if was {
            events?(.outputLevel(0))
            events?(.playing(false))
        }
    }

    // The tap runs on the audio thread: its closure is made here, outside the main actor.
    nonisolated private static func installTap(_ input: AVAudioInputNode, _ pump: VoiceCapturePump) {
        input.installTap(onBus: 0, bufferSize: 1024, format: input.outputFormat(forBus: 0)) { buffer, _ in
            pump.feed(buffer)
        }
    }

    // MARK: Playback

    /// A piece of the voice, its loudness and, for the avatar's voice, its presentation time; held until it goes to
    /// the player.
    private struct Piece {
        let buffer: AVAudioPCMBuffer
        let level: Float
        var stamp: VoiceMediaStamp?
    }

    private func schedule(_ pcm: Data, voice: Bool, stamp: VoiceMediaStamp? = nil, pause: TimeInterval = 0) {
        guard let player, let playFormat, engine?.isRunning == true else { return }
        let samples = VoicePCM.floats(pcm)
        guard !samples.isEmpty,
              let buffer = AVAudioPCMBuffer(pcmFormat: playFormat, frameCapacity: AVAudioFrameCount(samples.count)),
              let channel = buffer.floatChannelData?[0]
        else { return }
        buffer.frameLength = AVAudioFrameCount(samples.count)
        samples.withUnsafeBufferPointer { channel.update(from: $0.baseAddress!, count: samples.count) }
        guard voice else { return enqueue(buffer, level: nil, on: player) }
        if pause > 0, let stamp { schedulePause(pause, before: stamp, on: player, format: playFormat) }
        let stalled = playout.stalls
        let left = playerLeft(player)
        let ready = playout.add(Piece(buffer: buffer, level: VoicePCM.rms(samples), stamp: stamp), frames: samples.count, left: left,
                                at: ProcessInfo.processInfo.systemUptime)
        logEndedReply()
        if playout.stalls > stalled {
            stalls += 1
            let had = Int(((left ?? 0) * 1000).rounded()), lead = Int(playout.leadNow * 1000)
            Self.log.notice("voice: ran dry mid-reply, \(had, privacy: .public) ms left in the player as the next piece came (below 0: silent that long); gathering \(lead, privacy: .public) ms before playing")
        }
        holdUntilDue()
        for piece in ready { enqueue(piece.buffer, level: piece.level, stamp: piece.stamp, on: player) }
    }

    /// A pause inside the avatar's reply before the piece at `stamp` (#29298; Opus sends nothing for it): what of it is
    /// still ahead of the player goes on as silence first, timed, so the words after it keep their time (the reply's
    /// lead, not the pause, late) and the pictures keep to them. While the lead gathers, all of it is held with the rest.
    /// Never a stall: a voice that pauses has not run dry.
    private func schedulePause(_ pause: TimeInterval, before stamp: VoiceMediaStamp, on player: AVAudioPlayerNode,
                               format: AVAudioFormat) {
        let now = ProcessInfo.processInfo.systemUptime
        let (ahead, held) = playout.pause(pause, left: playerLeft(player), at: now)
        let frames = Int((ahead * format.sampleRate).rounded())
        guard frames > 0, let buffer = AVAudioPCMBuffer(pcmFormat: format, frameCapacity: AVAudioFrameCount(frames)) else { return }
        buffer.frameLength = AVAudioFrameCount(frames)
        for channel in 0..<Int(format.channelCount) { buffer.floatChannelData?[channel].update(repeating: 0, count: frames) }
        let silence = Piece(buffer: buffer, level: 0, stamp: stamp.advanced(by: -ahead))
        if held {
            for piece in playout.add(silence, frames: frames, left: nil, at: now) {
                enqueue(piece.buffer, level: piece.level, stamp: piece.stamp, on: player)
            }
        } else {
            enqueue(buffer, level: 0, stamp: silence.stamp, on: player)
        }
    }

    /// Plays what is held when `VoicePlayout.due` comes, lead or not; nothing held, no wait.
    private func holdUntilDue() {
        let due = playout.due
        guard due != holdDue else { return }
        holdTimer?.cancel()
        holdTimer = nil
        holdDue = due
        guard let due else { return }
        let generation = generation
        holdTimer = Task { [weak self] in
            try? await Task.sleep(for: .seconds(max(0, due - ProcessInfo.processInfo.systemUptime)))
            guard !Task.isCancelled, let self else { return }
            holdTimer = nil
            holdDue = nil
            guard generation == self.generation, let player, engine?.isRunning == true else { return playout.clear() }
            for piece in playout.release() { enqueue(piece.buffer, level: piece.level, stamp: piece.stamp, on: player) }
        }
    }

    private func dropHeld() {
        holdTimer?.cancel()
        holdTimer = nil
        holdDue = nil
        playout.clear()
        logEndedReply()
    }

    /// What the player still has to play, off its render position (`VoicePlayerClock.left`). A player that is not playing
    /// starts its timeline again when it does.
    private func playerLeft(_ player: AVAudioPlayerNode) -> TimeInterval? {
        // Being stopped off the main actor: nothing is left, and the node is not asked.
        guard !flushing, player.isPlaying else {
            clock.restart()
            return nil
        }
        return clock.left(rendered: player.renderedSeconds)
    }

    /// The reply that just ended, as it arrived (`VoiceReply`), into the call's log.
    private func logEndedReply() {
        guard let reply = playout.takeEnded() else { return }
        Self.log.notice("voice: \(reply.logLine(lead: self.playout.leadNow), privacy: .public)")
    }

    /// The voice still to play is about to go (`what`: cut off by `clear` (the extension's word, Interrupt, a connection
    /// that went), or dropped with a player): how much of it, and where it played. A cut-off while the loudspeaker plays
    /// may be the voice's own echo taken for the user cutting in (#13963).
    private func logCut(_ what: String) {
        // A stopped engine has no render position: how much was left is unknown then, but something was if it had not
        // all been heard.
        let measured = engine?.isRunning == true ? player.flatMap { playerLeft($0) } : nil
        let left = max(0, measured ?? 0)
        guard left > 0 || playout.isHolding || (measured == nil && !queued.isEmpty) else { return }
        let amount = measured == nil ? "an unknown amount" : "\(Int((left * 1000).rounded())) ms"
        let route = Self.describe(AudioSessionBroker.shared.currentRoute)
        Self.log.notice("voice: \(what, privacy: .public) with \(amount, privacy: .public) still in the player\(self.playout.isHolding ? " and more held" : "", privacy: .public) (\(route, privacy: .public), echo cancellation \(self.cancelsEcho, privacy: .public))")
    }

    /// Onto the player: the voice with its loudness, a cue without.
    private func enqueue(_ buffer: AVAudioPCMBuffer, level: Float?, stamp: VoiceMediaStamp? = nil, on player: AVAudioPlayerNode) {
        if flushing {
            afterFlush.append(Piece(buffer: buffer, level: level ?? -1, stamp: stamp))
            return
        }
        let generation = generation
        let voice = level != nil
        if let level {
            if queued.isEmpty {
                events?(.playing(true))
                events?(.outputLevel(level))
            }
            queued.append(level)
        }
        let playing = player.isPlaying
        if !playing { clock.restart() }
        clock.scheduled(Double(buffer.frameLength) / buffer.format.sampleRate, rendered: playing ? player.renderedSeconds : nil, stamp: stamp)
        player.scheduleBuffer(buffer, completionCallbackType: .dataPlayedBack) { @Sendable [weak self] _ in
            Task { @MainActor in self?.played(generation, voice: voice) }
        }
        if !playing { player.play() }
    }

    /// One buffer finished: the next one's loudness, or quiet when none is left.
    private func played(_ generation: Int, voice: Bool) {
        guard voice, generation == self.generation, !queued.isEmpty else { return }
        queued.removeFirst()
        if let next = queued.first {
            events?(.outputLevel(next))
        } else {
            events?(.outputLevel(0))
            events?(.playing(false))
        }
    }

    // MARK: System

    private func observe() {
        let broker = AudioSessionBroker.shared
        observers.append(broker.observeInterruptions(queue: .main) { @Sendable [weak self] event in
            // Both hear the end: a system call was held, the phone's voice chat paused (#9887), neither ended.
            switch event {
            case .ended(let shouldResume):
                MainActor.assumeIsolated { self?.events?(.interruptionEnded(shouldResume: shouldResume)) }
            case .began:
                MainActor.assumeIsolated { self?.interrupted() }
            }
        })
        observers.append(broker.observeMediaServicesReset(queue: .main) { @Sendable [weak self] in
            MainActor.assumeIsolated { self?.events?(.reset) }
        })
        // Headphones in or out, Bluetooth connected or gone: choose the route again (`VoiceRoute`).
        observers.append(broker.observeRouteChanges(queue: .main) { @Sendable [weak self] reason in
            MainActor.assumeIsolated { self?.routeMoved(reason) }
        })
        watchEngine()
    }

    /// A route change stops the engine when it changes the I/O (and can change the input's format): set the tap and the
    /// converter up again and go on, else a new engine; only when that fails too does the call end.
    private func watchEngine() {
        if let engineObserver { NotificationCenter.default.removeObserver(engineObserver) }
        engineObserver = nil
        guard let engine else { return }
        engineObserver = NotificationCenter.default.addObserver(forName: .AVAudioEngineConfigurationChange, object: engine,
                                                                queue: .main) { @Sendable [weak self] _ in
            MainActor.assumeIsolated { self?.routeChanged() }
        }
    }

    /// The session was interrupted: a system call's engine goes until the session is the call's again, and the call
    /// holds; the app's engine (stopped by the system) waits for `resume`, and the voice chat pauses (#9887;
    /// `VoiceConversation`; the car's ends).
    private func interrupted() {
        if owner == .system {
            systemActive = false
            tearDown()
        } else {
            interruptedNow = true
            dropQueued("dropped by an interruption")
        }
        events?(.interrupted)
    }

    private func routeMoved(_ reason: AVAudioSession.RouteChangeReason?) {
        guard engine != nil else { return }
        let broker = AudioSessionBroker.shared
        if owner == .app {
            let change: VoiceRoute.Change = switch reason {
            case .newDeviceAvailable: .deviceArrived
            case .oldDeviceUnavailable: .deviceLeft
            default: .other
            }
            follow(route.changed(Self.snapshot(broker), change, at: .now), why: Self.describe(reason))
        } else {
            // The system routes a call: the route is only followed, never moved.
            Self.log.notice("voice: call route after \(Self.describe(reason), privacy: .public): \(Self.describe(broker), privacy: .public)")
        }
        // An engine the change stopped without telling (the configuration change normally does).
        routeChanged()
    }

    private func routeChanged() {
        // The system's session while it is not the call's, or the call on hold: nothing starts until it is again. The
        // app's while interrupted: nothing until `resume`.
        if owner == .system, !systemActive || held { return }
        if owner == .app, interruptedNow { return }
        guard let engine, !engine.isRunning else { return }
        do {
            try rewire(engine)
            Self.log.notice("voice: audio route changed, microphone set up again (\(Self.describe(), privacy: .public))")
        } catch {
            Self.log.notice("voice: the engine would not start again on the new route, building a new one")
            do {
                try rebuild()
                Self.log.notice("voice: new engine on the new route (echo cancellation \(self.cancelsEcho, privacy: .public))")
            } catch {
                Self.log.error("voice: audio route changed and the microphone could not be set up again")
                events?(.failed)
            }
        }
    }

    // MARK: Route

    /// Applies what `VoiceRoute` decided. Failing to move the route never ends the call: it goes on where it is.
    private func follow(_ plan: VoiceRoute.Plan, why: String) {
        let broker = AudioSessionBroker.shared
        if let id = plan.input {
            if let port = broker.availableInputs.first(where: { $0.uid == id }) {
                do {
                    try broker.setPreferredInput(port)
                    preferredInput = true
                } catch {
                    Self.log.notice("voice: could not prefer the \(port.portType.rawValue, privacy: .public) microphone: \(error.localizedDescription, privacy: .public)")
                }
            }
        }
        if plan.speaker {
            do {
                try broker.overrideOutputAudioPort(.speaker)
                overrodeOutput = true
            } catch {
                Self.log.notice("voice: could not move the voice to the speaker: \(error.localizedDescription, privacy: .public)")
            }
        }
        // Port kinds only, never device names (they can carry a person's name).
        Self.log.notice("voice: route after \(why, privacy: .public): \(Self.describe(broker), privacy: .public)\(plan == .keep ? "" : " (moved)", privacy: .public)")
    }

    /// The session as `VoiceRoute` sees it (also the meeting's spoken answers, `MeetingSpeaker`).
    static func snapshot(_ broker: AudioSessionBroker = .shared) -> VoiceRoute.Snapshot {
        let route = broker.currentRoute
        return VoiceRoute.Snapshot(outputs: route.outputs.map(device), inputs: route.inputs.map(device),
                                   available: broker.availableInputs.map(device))
    }

    private static func device(_ port: AVAudioSessionPortDescription) -> VoiceRoute.Device {
        VoiceRoute.Device(port: kind(port.portType), id: port.uid, name: port.portName)
    }

    static func kind(_ port: AVAudioSession.Port) -> VoiceRoute.Port {
        switch port {
        case .builtInMic: .builtInMic
        case .builtInReceiver: .builtInReceiver
        case .builtInSpeaker: .builtInSpeaker
        case .headphones: .headphones
        case .headsetMic: .headsetMic
        case .bluetoothHFP: .bluetoothHFP
        case .bluetoothA2DP: .bluetoothA2DP
        case .bluetoothLE: .bluetoothLE
        case .usbAudio: .usbAudio
        case .carAudio: .carAudio
        default: .other
        }
    }

    /// The route as `describe(_:)` gives it, with how long after the player renders it is heard (#13963): the output
    /// latency, which delays every completion, and the I/O buffer, which is how old a render position can be.
    static func describe(_ broker: AudioSessionBroker = .shared) -> String {
        let latency = Int((broker.outputLatency * 1000).rounded()), buffer = Int((broker.ioBufferDuration * 1000).rounded())
        return describe(broker.currentRoute) + ", output latency \(latency) ms, I/O buffer \(buffer) ms"
    }

    static func describe(_ route: AVAudioSessionRouteDescription) -> String {
        "out " + route.outputs.map(\.portType.rawValue).joined(separator: "+")
            + ", in " + route.inputs.map(\.portType.rawValue).joined(separator: "+")
    }

    private static func describe(_ reason: AVAudioSession.RouteChangeReason?) -> String {
        switch reason {
        case .newDeviceAvailable: "a new device"
        case .oldDeviceUnavailable: "a device gone"
        case .categoryChange: "a category change"
        case .override: "an override"
        case .wakeFromSleep: "waking"
        case .noSuitableRouteForCategory: "no suitable route"
        case .routeConfigurationChange: "a configuration change"
        default: "a route change"
        }
    }
}

nonisolated extension AVAudioPlayerNode {
    /// How far the player has rendered, in seconds on its own timeline since it started playing (it goes on through
    /// silence): read off its last render cycle, so up to one I/O buffer old (#13963). Nil when it is not playing or has not
    /// rendered yet.
    var renderedSeconds: TimeInterval? {
        guard isPlaying, let node = lastRenderTime, node.isSampleTimeValid,
              let time = playerTime(forNodeTime: node), time.isSampleTimeValid, time.sampleRate > 0
        else { return nil }
        return max(0, Double(time.sampleTime) / time.sampleRate)
    }
}

/// Where a voice's audio graph goes down when the call ends (`PhoneVoiceAudio.stop`): `AVAudioPlayerNode.stop()` waits on
/// the engine's own timer queue (`AVAEDispatchQueueTimer::CancelTimer`), and on the main actor that wait held the main
/// thread at every hang-up, a priority inversion Xcode's Thread Performance Checker reports (#28858). One serial queue,
/// so graphs go down in the order their calls ended and a new graph (`stop(waiting:)`) comes up only after them. At the
/// engine timer queue's own default QoS, so the wait is not an inversion there either.
nonisolated enum VoiceAudioTeardown {
    static let queue = DispatchQueue(label: "persona.voice.teardown", qos: .default)

    /// A player a clear stops on this queue (`PhoneVoiceAudio.flush`): the main actor does not touch it meanwhile.
    struct Node: @unchecked Sendable {
        let player: AVAudioPlayerNode
    }

    /// What `stop` took from the voice. Nothing else holds them once they are here, so this queue is their only user.
    struct Graph: @unchecked Sendable {
        let engine: AVAudioEngine?
        let player: AVAudioPlayerNode?
        let input: AVAudioInputNode?

        func takeDown() {
            input?.removeTap(onBus: 0)
            engine?.stop()
            player?.stop()
        }
    }

    /// The session the voice activated, handed back once its graph is down: the microphone and the loudspeaker it chose
    /// taken back, then deactivated so other audio comes back.
    struct HandBack: Sendable {
        let preferredInput: Bool
        let overrodeOutput: Bool

        /// `taken`: a voice holds the session again (started again, or another call took the voice lease), which then
        /// keeps it.
        @MainActor func run(unless taken: () -> Bool) {
            guard !taken() else { return }
            let broker = AudioSessionBroker.shared
            if preferredInput { try? broker.setPreferredInput(nil) }
            if overrodeOutput { try? broker.overrideOutputAudioPort(.none) }
            try? broker.setActive(false, options: .notifyOthersOnDeactivation)
        }
    }
}
