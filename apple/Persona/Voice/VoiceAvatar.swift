import CoreVideo
import Foundation
import Observation
import os

/// How a call shows its talking-head avatar (#30533, the web's three modes in the same words): the video filling the
/// call's page behind its words and controls, beside them (a banner over them on a phone, a column on a wide iPad), or
/// none at all (the assistant's own round picture, and no video asked for).
nonisolated enum VoiceAvatarMode: String, CaseIterable, Equatable, Sendable {
    case full
    case side
    case voice

    /// The video is asked for at all (`avatar_view` can say `on`).
    var showsVideo: Bool { self != .voice }

    /// The mode's name on its switch, the web's words.
    var label: String {
        switch self {
        case .full: String(localized: "Full Screen [Avatar Mode]")
        case .side: String(localized: "Side by Side [Avatar Mode]")
        case .voice: String(localized: "Voice Only [Avatar Mode]")
        }
    }
}

/// The owner's choice of `VoiceAvatarMode` (#30533), kept on the device for every call. None chosen: Full Screen on a
/// phone, Side by Side on an iPad. The Show Avatar switch it replaced (#29298) turned off reads as Voice Only until a
/// mode is chosen.
nonisolated enum VoiceAvatarPreference {
    static let key = "callAvatarMode"
    /// The Show Avatar switch's key (#29298): read, never written.
    static let legacyKey = "callAvatarVideo"

    /// The device's default without a choice.
    static func defaultMode(pad: Bool) -> VoiceAvatarMode { pad ? .side : .full }

    static func mode(_ defaults: UserDefaults = .standard, pad: Bool) -> VoiceAvatarMode {
        if let raw = defaults.string(forKey: key), let mode = VoiceAvatarMode(rawValue: raw) { return mode }
        if defaults.object(forKey: legacyKey) as? Bool == false { return .voice }
        return defaultMode(pad: pad)
    }

    static func set(_ mode: VoiceAvatarMode, _ defaults: UserDefaults = .standard) {
        defaults.set(mode.rawValue, forKey: key)
    }
}

/// What a call's avatar needs from the call (`VoiceConversation` gives it; the tests their own).
@MainActor struct VoiceAvatarDeps {
    /// The avatar's own socket (`/avatar/ws?call=`), to the extension the call's socket went to; nil while there is no
    /// route.
    var open: @MainActor (_ token: String) -> (any VoiceSocket)?
    /// A text frame on the call's socket (`avatar_view`).
    var send: @MainActor (String) -> Void
    /// Where the avatar's voice is heard now (`VoiceAudio.playhead`).
    var playhead: @MainActor () -> VoiceMediaStamp?
    /// The pictures' decoder; its pictures come to the closure on the main actor.
    var decoder: @MainActor (@escaping @MainActor @Sendable (VoiceMediaStamp, VoiceAvatarPicture) -> Void) -> any VoiceAvatarDecoding
    /// Seconds on a monotonic clock (the pictures' schedule).
    var now: @MainActor () -> TimeInterval = { ProcessInfo.processInfo.systemUptime }
    /// The call's clock, for the avatar socket's retries.
    var clock: any VoiceClock
    var defaults: UserDefaults = .standard
    /// An iPad: its default display mode is Side by Side, a phone's Full Screen (#30533).
    var pad = false
    /// The poster of `version` through the hub (`GET …/avatar/poster?v=`): its bytes, or nil (none, or it failed).
    var fetchPoster: @MainActor (_ version: String) async -> Data? = { _ in nil }
    /// Turns a poster's bytes into a picture for the screen, off the main actor.
    var decodePoster: @Sendable (_ data: Data, _ version: String) async -> VoiceAvatarPosterImage? = VoiceAvatarPosterImage.decode
    /// Which extension's poster this is (its id and manager): the last one each kept for the next call.
    var posterKey = ""
}

/// A system call's talking-head avatar (#29298, docs/assistant/voice.md 5.13, docs/apple/calls.md "The avatar's
/// video"): the extension renders it and the hub relays it; this decides when its video comes, decodes it and says which
/// picture shows, by the voice the owner hears.
///
/// - **Negotiated or nothing**: the call's `start` offers H.264 and Opus; only an extension whose `ready` lists `avatar`
///   gets anything of this. Against an older hub the call is a voice call as before.
/// - **Video only while it is seen**: the call screen shows it (the avatar on screen, the page in front, the app active,
///   the details closed), the owner's switch is on, and neither Low Power Mode nor Reduce Motion is: then
///   `avatar_view{on:true}` goes on the call's socket and the avatar's own socket opens (the hub starts it at a
///   keyframe); otherwise `avatar_view{on:false}` and the socket closes. Each `ready` hears which at once, `off` too
///   (one only the screen explains after up to `screenWait`), then each change once. A socket that drops while seen is
///   opened again.
/// - **Shown by the voice**: pictures decode in order and wait in `VoiceAvatarSchedule`, which picks the one whose time
///   the voice has reached; between replies the idle pictures show as they come.
/// - **A clear** shows the avatar's last idle picture at once (`restPicture`): the cut reply's own pictures still come
///   until the avatar answered the clear and 300 ms after (up to 2.3 s, 5.13), hidden by their generation, so the idle
///   look never waits for them. Before any idle picture showed, the assistant's own picture shows instead.
/// - **The assistant's own picture otherwise** (`showing` false): whenever the avatar is not live, while a reply comes as
///   the extension's PCM, before the first picture, and after `stallAfter` without a new one.
@MainActor @Observable final class VoiceAvatar {
    nonisolated static let log = Logger(subsystem: "persona", category: "voice")

    /// Without a new picture this long, the assistant's own picture shows instead.
    static let stallAfter: TimeInterval = 1
    /// A reply as PCM whose end never came (an extension that does not mark its replies) is taken as over once nothing
    /// plays and none of it came for this long.
    static let pcmQuiet: TimeInterval = 3
    /// The avatar socket's retries while it is seen: after 1, 2, then every 4 seconds.
    static let retryDelays: [Duration] = [.seconds(1), .seconds(2), .seconds(4)]
    /// How long a connection's first `avatar_view` waits for the call screen when only the screen keeps it `off`
    /// (`seen`): the screen says so from its own callback, which can come after `ready`, and its first word is `false`
    /// until the page has appeared. A shown call so says `on` first, never `off` then `on`.
    static let screenWait: Duration = .seconds(1)

    /// The call's extension has an avatar for this connection (`ready` lists `avatar`).
    private(set) var negotiated = false
    private(set) var state: VoiceAvatarState = .starting
    /// A picture of the avatar is on the screen; otherwise the poster, or the assistant's own picture, shows in its place.
    private(set) var showing = false
    /// How the owner shows the avatar (#30533): kept on the device for every call.
    private(set) var mode: VoiceAvatarMode
    /// The poster the box shows in the video's place (#30533, 5.13 "Poster").
    private(set) var poster: VoiceAvatarPosterState = .none
    /// The video's size the extension said to expect (`ready.avatar.video`, `avatar.video`): a frame without it keeps
    /// the last one said, as the web's; a new connection's `ready` says it again.
    private(set) var announcedSize: VoiceAvatarVideoSize?
    /// The size of the pictures shown (the decoder's): the box follows it once a picture showed.
    private(set) var decodedSize: VoiceAvatarVideoSize?

    /// The video is wanted by the owner at all: any mode but Voice Only.
    var enabled: Bool { mode.showsVideo }

    /// The shape the box is laid out by (width over height, `VoiceAvatarLayout.aspect`): the pictures' own size once one
    /// showed, else the size said ahead, else a square (a service from before the size, 5.13 "Video size").
    var aspect: Double { VoiceAvatarLayout.aspect(decoded: decodedSize, announced: announcedSize) }

    /// The call's connection is ready.
    private(set) var connected = false
    /// The call screen shows the avatar's place and its motion is allowed.
    private(set) var seen = false
    /// The avatar's socket is open.
    private(set) var open = false

    @ObservationIgnored private let deps: VoiceAvatarDeps
    /// The poster's version the call names now (nil: none), and its fetch.
    @ObservationIgnored private var posterWanted: String?
    /// The call named its poster (or none) at least once: a first `none` forgets the kept one too.
    @ObservationIgnored private var posterHeard = false
    @ObservationIgnored private var posterFetch: Task<Void, Never>?
    /// The last poster each extension's calls showed (`VoiceAvatarDeps.posterKey`): the next call shows it at once when it
    /// names the same version; forgotten when a call names none or a version does not load (5.13).
    private static var keptPosters: [String: VoiceAvatarPosterImage] = [:]
    /// The token of this connection's video socket (`ready.avatar.token`); nil without one.
    @ObservationIgnored private var token: String?
    /// The hub said the token is unknown or ended (404 `avatar_not_found`): no more tries until the next `ready`.
    @ObservationIgnored private var tokenGone = false
    /// What the last `avatar_view` said (nil: none on this connection yet).
    @ObservationIgnored private var viewSent: Bool?
    /// The first `avatar_view` waits for the screen (`screenWait`); `screenWaited`: that wait is over on this connection.
    @ObservationIgnored private var screenWaiting: Task<Void, Never>?
    @ObservationIgnored private var screenWaited = false
    @ObservationIgnored private var socket: (any VoiceSocket)?
    @ObservationIgnored private var socketEpoch = 0
    @ObservationIgnored private var attempt = 0
    @ObservationIgnored private var retry: Task<Void, Never>?
    @ObservationIgnored private var decoder: (any VoiceAvatarDecoding)?
    @ObservationIgnored private(set) var schedule = VoiceAvatarSchedule<VoiceAvatarPicture>()
    /// When the newest picture came, shown or hidden: the video is alive.
    @ObservationIgnored private var pictureAt: TimeInterval?
    /// When the last clear came, until the idle look shows (at the next step of the display's clock).
    @ObservationIgnored private var clearedAt: TimeInterval?
    /// The avatar's last idle picture (generation 0) shown on this socket: what shows at a clear.
    @ObservationIgnored private var restPicture: VoiceAvatarPicture?
    /// The reply whose first picture was logged.
    @ObservationIgnored private var loggedReply: UInt32?
    /// Pictures dropped for being late since the socket opened (for its closing line).
    @ObservationIgnored private var lateDrops = 0
    @ObservationIgnored private var shownCount = 0
    /// A reply comes as the extension's PCM (the avatar did not answer it in time, or left): the assistant's own picture
    /// shows until that voice is over, even while the avatar is live (5.13).
    @ObservationIgnored private var voiceAsPCM = false
    /// None of that PCM comes any more (its `reply{end}`, or the avatar's next reply came); it may still be playing, and
    /// the player plays in order: it is over once the voice stops or the avatar's voice is heard after it.
    @ObservationIgnored private var pcmReplyEnded = false
    /// When its last PCM came.
    @ObservationIgnored private var pcmAt: TimeInterval = 0
    /// The call's voice plays now (the player's word).
    @ObservationIgnored private var playing = false

    init(deps: VoiceAvatarDeps) {
        self.deps = deps
        mode = VoiceAvatarPreference.mode(deps.defaults, pad: deps.pad)
    }

    /// The video is wanted now: negotiated on a connection that is ready, seen, switched on, and the avatar not off. The
    /// socket opens while it starts, so the first run comes as soon as it is live.
    var wanted: Bool { negotiated && connected && seen && enabled && state != .off }

    /// The highest reply generation a clear cut: its voice and pictures (and older replies') are dropped.
    var cut: UInt32 { schedule.cut }

    /// The display's clock runs: the video is wanted and its socket is open.
    var runs: Bool { wanted && open }

    // MARK: The call

    /// A connection is ready: whether its extension has an avatar (`ready.features`), its state and its video token.
    func connected(_ ready: VoiceReady) {
        if !connected { connected = true }
        viewSent = nil
        stopScreenWait()
        newConversation()
        let has = ready.features.contains(VoiceAvatarWire.feature)
        if negotiated != has { negotiated = has }
        token = has ? ready.avatar?.token : nil
        tokenGone = false
        if has {
            let said = ready.avatar.map { "\($0.state)" + ($0.reason.map { ", \($0)" } ?? "") } ?? "no token"
            Self.log.notice("avatar: negotiated (\(said, privacy: .public))")
            let next = ready.avatar?.state ?? .starting
            if state != next { state = next }
            if announcedSize != ready.avatar?.video { announcedSize = ready.avatar?.video }
            if decodedSize != nil { decodedSize = nil }
            wantPoster(ready.avatar?.poster)
        }
        update()
    }

    /// A new connection is a new conversation at the extension, with an avatar stage of its own: its replies count from 1
    /// again and its times start again (5.13). Nothing keyed by the last one's generations stays: what its clears cut
    /// (else the new one's first replies would be dropped as cut), its newest reply, the pictures held and the reply
    /// waiting to be heard, the last idle picture, the reply whose first picture was logged, a reply as PCM. Within a
    /// connection a new avatar session (`starting` again) goes on counting, and what a clear cut stays cut.
    private func newConversation() {
        schedule = VoiceAvatarSchedule()
        restPicture = nil
        loggedReply = nil
        clearedAt = nil
        voiceAsPCM = false
        pcmReplyEnded = false
    }

    /// The call's connection went (a drop, a new connection, the end): the video goes with it; the next `ready` says
    /// again whether there is an avatar.
    func disconnected() {
        if connected { connected = false }
        viewSent = nil
        stopScreenWait()
        voiceAsPCM = false
        closeSocket(reason: "the call's connection went")
        if showing { showing = false }
    }

    /// The call is over. The poster it showed stays kept for the next call.
    func ended() {
        disconnected()
        if negotiated { negotiated = false }
        posterFetch?.cancel()
        posterFetch = nil
    }

    /// The `avatar` frame.
    func status(_ status: VoiceAvatarStatus) {
        guard negotiated else { return }
        Self.log.notice("avatar: \(String(describing: status.state), privacy: .public)\(status.reason.map { " (\($0))" } ?? "", privacy: .public)")
        // A session starting again (after `off`) is a new timeline: nothing of the last one's pictures goes by it.
        if status.state == .starting, state != .starting {
            schedule.reset()
            restPicture = nil
        }
        if state != status.state { state = status.state }
        if let video = status.video, announcedSize != video { announcedSize = video }
        wantPoster(status.poster)
        update()
    }

    /// A piece of the avatar's voice came (before the jitter buffer).
    func voiceArrived(_ stamp: VoiceMediaStamp) {
        // A reply as PCM may still be playing when the avatar's next one comes (sent ahead of time; one begun as PCM
        // stays PCM to its end, 5.13): its picture gives way when this voice is heard, not now.
        if voiceAsPCM { pcmReplyEnded = true }
        schedule.voiceArrived(stamp, at: deps.now())
    }

    /// A piece of the extension's own PCM came on a call with the avatar: this reply is not the avatar's.
    func voiceAsPCMArrived() {
        guard negotiated else { return }
        if !voiceAsPCM, state == .live {
            Self.log.notice("avatar: a reply comes as the extension's voice; the assistant's own picture shows")
        }
        voiceAsPCM = true
        pcmReplyEnded = false
        pcmAt = deps.now()
    }

    /// The extension said a reply ended (`reply{end}`); `playing`: its voice still plays.
    func replyEnded(playing: Bool) {
        guard voiceAsPCM else { return }
        if playing { pcmReplyEnded = true } else { voiceAsPCM = false }
    }

    /// The voice started or stopped playing: a PCM reply that ended is over once it stops.
    func audioPlaying(_ on: Bool) {
        playing = on
        guard !on, voiceAsPCM, pcmReplyEnded else { return }
        voiceAsPCM = false
        pcmReplyEnded = false
    }

    /// The voice was cut off (`clear`, its reply's generation when the extension says it): the cut reply's pictures go,
    /// queued or still on their way; the avatar's last idle picture shows at the next step, then idle ones as they come.
    func clear(generation: UInt32?) {
        guard negotiated else { return }
        voiceAsPCM = false
        pcmReplyEnded = false
        schedule.clear(generation: generation)
        // Interrupt Voice cuts here first, the extension's clear follows: the time to idle runs from the first.
        if socket != nil, shownCount > 0, clearedAt == nil { clearedAt = deps.now() }
    }

    // MARK: The call screen

    /// Whether the call screen shows the avatar's place now with its motion allowed.
    func setSeen(_ on: Bool) {
        guard seen != on else { return }
        seen = on
        Self.log.notice("avatar: \(on ? "seen" : "not seen", privacy: .public)")
        update()
    }

    /// The owner's display mode, kept on the device. Voice Only asks for no video (`avatar_view{on:false}`). Display
    /// only: it changes nothing about the audio session.
    func setDisplayMode(_ next: VoiceAvatarMode) {
        guard mode != next else { return }
        mode = next
        VoiceAvatarPreference.set(next, deps.defaults)
        Self.log.notice("avatar: the owner chose \(next.rawValue, privacy: .public)")
        update()
    }

    // MARK: The poster

    /// The call names poster `version` (`ready.avatar.poster`, an `avatar` frame's), or none: the box shows it in the
    /// video's place. Fetched once per version; the kept one shows at once when it is the same; a newer version loads
    /// behind the one shown. None, or a version that does not load: the app's own avatar, and nothing kept for the next
    /// call (5.13).
    private func wantPoster(_ version: String?) {
        guard !posterHeard || version != posterWanted else { return }
        posterHeard = true
        posterWanted = version
        posterFetch?.cancel()
        posterFetch = nil
        guard let version else {
            Self.keptPosters[deps.posterKey] = nil
            if poster != .none { poster = .none }
            return
        }
        if let kept = Self.keptPosters[deps.posterKey], kept.version == version {
            poster = .ready(kept)
            return
        }
        if poster.image == nil { poster = .loading }
        let deps = deps
        posterFetch = Task { [weak self] in
            let data = await deps.fetchPoster(version)
            let image: VoiceAvatarPosterImage? = if let data { await deps.decodePoster(data, version) } else { nil }
            guard !Task.isCancelled, let self, self.posterWanted == version else { return }
            self.posterFetch = nil
            if let image {
                Self.keptPosters[deps.posterKey] = image
                self.poster = .ready(image)
                Self.log.notice("avatar: poster \(version, privacy: .public) (\(image.size.width, privacy: .public)x\(image.size.height, privacy: .public))")
            } else {
                Self.keptPosters[deps.posterKey] = nil
                self.poster = .failed
                Self.log.notice("avatar: poster \(version, privacy: .public) did not load; the assistant's own picture shows")
            }
        }
    }

    /// One step of the display's clock: the picture to show now, if a new one is due. Only while the avatar is live: the
    /// assistant's own picture shows whenever it is not.
    func picture() -> VoiceAvatarPicture? {
        guard state == .live else {
            if showing { showing = false }
            return nil
        }
        let now = deps.now()
        let voice = deps.playhead()
        let decision = schedule.next(voice: voice, at: now)
        lateDrops += decision.dropped
        if let show = decision.show { noteSize(show.picture) }
        // A reply as PCM: the pictures go on (idle ones) behind the assistant's own picture, so the layer is current
        // when it gives way again: once the avatar's voice after it is heard, or (a reply with no end) once nothing plays
        // and no more came for a while.
        let avatarHeard = voice.map { $0.generation > schedule.cut } ?? false
        if voiceAsPCM, (pcmReplyEnded && avatarHeard) || (!playing && now - pcmAt > Self.pcmQuiet) {
            voiceAsPCM = false
            pcmReplyEnded = false
        }
        if voiceAsPCM {
            if showing { showing = false }
            return decision.show?.picture
        }
        if let show = decision.show, show.stamp.generation == VoiceAvatarWire.idleGeneration { restPicture = show.picture }
        if let show = decision.show {
            shownCount += 1
            if case .voice(let voice) = decision.clock, show.stamp.generation != VoiceAvatarWire.idleGeneration,
               loggedReply != show.stamp.generation {
                loggedReply = show.stamp.generation
                let position = voice.micros / 1000, offset = (show.stamp.micros - voice.micros) / 1000
                Self.log.notice("avatar: reply first frame shown at audio position \(position, privacy: .public) ms (offset \(offset, privacy: .public) ms)")
            }
            if let clearedAt {
                self.clearedAt = nil
                let ms = Int(((now - clearedAt) * 1000).rounded())
                Self.log.notice("avatar: clear → idle in \(ms, privacy: .public) ms")
            }
            if !showing { showing = true }
        }
        if let clearedAt {
            // No idle picture is due yet: the cut reply's tail is still coming, hidden, until the avatar answered the
            // clear and 300 ms after. Its last idle picture shows now, whenever the video comes back.
            self.clearedAt = nil
            let ms = Int(((now - clearedAt) * 1000).rounded())
            if let restPicture {
                Self.log.notice("avatar: clear → idle in \(ms, privacy: .public) ms (its last idle picture)")
                if !showing { showing = true }
                return restPicture
            }
            Self.log.notice("avatar: clear → idle in \(ms, privacy: .public) ms (no idle picture yet: the assistant's own)")
            if showing { showing = false }
        }
        if showing, now - (pictureAt ?? -.infinity) > Self.stallAfter {
            Self.log.notice("avatar: no picture for over \(Int(Self.stallAfter), privacy: .public) s; the assistant's own shows")
            showing = false
        }
        return decision.show?.picture
    }

    /// The box follows the pictures' own size (it can change at a keyframe, 5.13 "Video size"): told only when it does.
    private func noteSize(_ picture: VoiceAvatarPicture) {
        let width = CVPixelBufferGetWidth(picture.buffer), height = CVPixelBufferGetHeight(picture.buffer)
        guard width > 0, height > 0, decodedSize?.width != width || decodedSize?.height != height else { return }
        decodedSize = VoiceAvatarVideoSize(width: width, height: height)
        Self.log.notice("avatar: pictures \(width, privacy: .public)x\(height, privacy: .public)")
    }

    // MARK: The avatar's socket

    private func update() {
        let want = wanted
        // Said as soon as the connection is ready, `off` too (#30338, as the web does): the extension routes the replies
        // by it (5.13 "Shown or not"), and an `off` locks nothing out, since it tells a hidden avatar `starting`. A first
        // `off` that only the screen explains waits for it a moment; the switch and the avatar's state are known now.
        if connected, negotiated, viewSent != want {
            if viewSent == nil, !want, !seen, enabled, state != .off, !screenWaited {
                waitForScreen()
            } else {
                screenWaiting?.cancel()
                screenWaiting = nil
                deps.send(VoiceMessage.avatarView(want))
                viewSent = want
            }
        }
        if want {
            if socket == nil, retry == nil, !tokenGone { openSocket() }
        } else {
            closeSocket(reason: seen ? "not wanted" : "not seen")
            if showing { showing = false }
        }
    }

    private func openSocket() {
        guard let token else {
            Self.log.error("avatar: negotiated without a video token")
            return
        }
        guard let socket = deps.open(token) else { return }
        socketEpoch += 1
        let epoch = socketEpoch
        self.socket = socket
        open = true
        let decoder = deps.decoder { [weak self] stamp, picture in
            guard let self, self.socketEpoch == epoch else { return }
            self.decoded(stamp, picture)
        }
        self.decoder = decoder
        schedule.reset()
        pictureAt = nil
        restPicture = nil
        lateDrops = 0
        shownCount = 0
        Self.log.notice("avatar: video socket opening\(self.attempt == 0 ? "" : ", try \(self.attempt + 1)", privacy: .public)")
        socket.open { [weak self] event in
            guard let self, self.socketEpoch == epoch else { return }
            self.received(event)
        }
    }

    private func received(_ event: VoiceSocketEvent) {
        switch event {
        case .data(let frame):
            guard let unit = VoiceAvatarWire.video(frame) else { return }
            // Every picture decodes, the cut reply's too: the ones after it are predicted from it.
            decoder?.decode(unit)
        case .text:
            break
        case .closed(let close):
            socket = nil
            open = false
            decoder = nil
            Self.log.notice("avatar: video socket closed (\(close.status.map { "status \($0), " } ?? "", privacy: .public)\(close.reason ?? "no reason", privacy: .public)); \(self.shownCount, privacy: .public) shown, \(self.lateDrops, privacy: .public) late")
            if showing { showing = false }
            // The hub no longer knows the token (the call ended, or another connection took its place): only the next
            // `ready` gives one again.
            if close.status == 404 {
                tokenGone = true
                return
            }
            scheduleRetry()
        }
    }

    private func decoded(_ stamp: VoiceMediaStamp, _ picture: VoiceAvatarPicture) {
        // A picture a clear hides still says the video is alive: the stall rule is for pictures that stop coming.
        pictureAt = deps.now()
        attempt = 0
        schedule.add(stamp, picture)
    }

    private func waitForScreen() {
        guard screenWaiting == nil else { return }
        let clock = deps.clock
        screenWaiting = Task { [weak self] in
            try? await clock.sleep(for: Self.screenWait)
            guard !Task.isCancelled, let self else { return }
            self.screenWaiting = nil
            self.screenWaited = true
            self.update()
        }
    }

    /// A connection came or went: its wait for the screen goes with it.
    private func stopScreenWait() {
        screenWaiting?.cancel()
        screenWaiting = nil
        screenWaited = false
    }

    private func scheduleRetry() {
        guard wanted, retry == nil else { return }
        let delay = attempt < Self.retryDelays.count ? Self.retryDelays[attempt] : Self.retryDelays[Self.retryDelays.count - 1]
        attempt += 1
        let clock = deps.clock
        retry = Task { [weak self] in
            try? await clock.sleep(for: delay)
            guard !Task.isCancelled, let self else { return }
            self.retry = nil
            if self.wanted, self.socket == nil { self.openSocket() }
        }
    }

    private func closeSocket(reason: String) {
        retry?.cancel()
        retry = nil
        attempt = 0
        guard let socket else { return }
        socketEpoch += 1
        socket.close()
        self.socket = nil
        open = false
        decoder = nil
        schedule.reset()
        pictureAt = nil
        restPicture = nil
        clearedAt = nil
        Self.log.notice("avatar: video socket closed here (\(reason, privacy: .public)); \(self.shownCount, privacy: .public) shown, \(self.lateDrops, privacy: .public) late")
    }
}
