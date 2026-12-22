import Foundation
import Observation
import PersonaWire
import UIKit

// Whether a conversation's page offers Voice Chat (docs/assistant/voice.md 6.1「Visibility」, 3.1「Version negotiation」), and the voice
// extension's own read-only endpoints the app asks: /info, /models, /voices. Pure apart from the client calls; Apple
// Vision Pro has the phone's call audio.

/// The extension's `GET /info` (docs/assistant/voice.md 5.6): which protocol it speaks and what it still needs.
nonisolated struct VoiceInfo: Decodable, Equatable, Sendable {
    var protocolVersion: Int
    var features: [String]
    /// What it still needs before it can talk (no upstream address or key), in words; empty when it is set up.
    var setup: [String]
    var warnings: [String]

    init(protocolVersion: Int, features: [String] = [], setup: [String] = [], warnings: [String] = []) {
        self.protocolVersion = protocolVersion
        self.features = features
        self.setup = setup
        self.warnings = warnings
    }

    private enum CodingKeys: String, CodingKey {
        case features, setup, warnings
        case protocolVersion = "protocol"
    }

    init(from decoder: any Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        protocolVersion = (try? c.decodeIfPresent(Int.self, forKey: .protocolVersion)) ?? 1
        features = (try? c.decodeIfPresent([String].self, forKey: .features)) ?? []
        // One reason or a list of them.
        if let one = try? c.decodeIfPresent(String.self, forKey: .setup) {
            setup = one.isEmpty ? [] : [one]
        } else {
            setup = (try? c.decodeIfPresent([String].self, forKey: .setup)) ?? []
        }
        warnings = (try? c.decodeIfPresent([String].self, forKey: .warnings)) ?? []
    }
}

extension VoiceInfo {
    /// The extension can say a given text in the realtime voice (`POST …/speak`, #5004); older ones can't.
    nonisolated static let speakFeature = "speak"
    /// The extension sends anyway what its user-speech gate held back (a resend of a run refused `unprompted`), and its
    /// `start` takes `speech_gate` (#5904): the bar's Send Anyway and the setting Only Send What I Just Said.
    nonisolated static let speechGateFeature = "speech_gate"
    /// `reply` frames carry an id and the app reports what it played of each reply (`playout`, #33179).
    nonisolated static let playoutFeature = "playout"
}

/// The realtime voice saying a text (`POST …/speak`): mono PCM16, little-endian, at `rate`, in pieces as they come.
nonisolated struct VoiceSpeech: Sendable {
    var rate: Int
    var audio: AsyncThrowingStream<Data, Error>

    struct Body: Encodable, Sendable {
        var text: String
        var model: String?
        var voice: String?
        var lang: String?
    }

    /// The header with the audio's rate in Hz; without it, the rate the services speak at.
    static let rateHeader = "X-Persona-Audio-Rate"
    static let defaultRate = 24000
    /// What one piece holds: 100 ms at 24 kHz, so the player gets the voice as it comes, not byte by byte.
    static let pieceBytes = 4800

    /// The response's bytes in pieces of `pieceBytes`, read off the main actor; ending the stream (a stop) cancels
    /// the request.
    static func chunks(_ bytes: URLSession.AsyncBytes) -> AsyncThrowingStream<Data, Error> {
        AsyncThrowingStream { continuation in
            let reader = Task.detached {
                do {
                    var piece = Data(capacity: pieceBytes)
                    for try await byte in bytes {
                        piece.append(byte)
                        if piece.count >= pieceBytes {
                            continuation.yield(piece)
                            piece = Data(capacity: pieceBytes)
                        }
                    }
                    if !piece.isEmpty { continuation.yield(piece) }
                    continuation.finish()
                } catch {
                    continuation.finish(throwing: error)
                }
            }
            continuation.onTermination = { @Sendable _ in reader.cancel() }
        }
    }
}

/// What asking `/info` came to.
nonisolated enum VoiceInfoState: Equatable, Sendable {
    case info(VoiceInfo)
    /// 404: the hub or the extension is from before protocol 2.
    case missing
    /// 403: the hub does not let this device reach extensions (it may only answer).
    case forbidden
    /// The request failed otherwise (offline…): asked again later.
    case failed(String)
}

nonisolated enum VoicePlatform: Equatable, Sendable {
    /// iPhone, iPad and Apple Vision Pro: the ones with call audio (`PhoneVoiceAudio`); not the Mac yet.
    case phone
    case other

    static var current: VoicePlatform {
        .phone
    }

    /// An iPad: its voice chat in the app shows the call's avatar in a column (#30533), and its default display mode is
    /// Side by Side.
    @MainActor static var isPad: Bool {
        #if os(iOS)
        UIDevice.current.userInterfaceIdiom == .pad
        #else
        false
        #endif
    }
}

/// Whether Voice Chat is offered on a conversation, and if not, why (the 「+」 menu says the why).
nonisolated enum VoiceAvailability: Equatable, Sendable {
    /// `manager`: the manager the extension runs on, which every request to it names (`manager(of:defaultID:)`); nil for
    /// the default manager's.
    case available(extensionID: String, manager: String? = nil)
    /// Not on this platform (the Mac).
    case unsupported
    /// No conversation to bind, on a page that does not open one for the call (`evaluate`'s `opens`). The
    /// new-conversation page does (docs/assistant/voice.md 6.14): it asks the hub's side alone.
    case noConversation
    /// The conversation cannot take messages from here (a read-only source).
    case readOnly
    /// A meeting's room conversation (origin `meeting`) opened as a chat: a room takes only meeting calls, from the
    /// meeting's page while it records (#3862 phase 4); an ordinary call would bring its tools in front of the room.
    case meetingRoom
    /// The hub has no voice extension running (none, switched off, or a hub too old to list them).
    case noExtension
    /// The voice extension runs but has no upstream yet (no address or key).
    case needsSetup([String])
    /// The extension is from before protocol 2 (no /info, or a lower protocol): iOS has no protocol 1 client.
    case outdated
    /// This device may only answer: the hub refuses it the extension.
    case limitedDevice
    /// Not known yet (being asked, or the last ask failed).
    case unknown

    var isAvailable: Bool { if case .available = self { true } else { false } }

    /// The origin of a meeting's room conversation (docs/assistant/meeting-minutes.md「The room conversation」).
    static let meetingOrigin = "meeting"

    /// The extension the app talks to: the first one with `kind == "voice"` that runs (as Android and hub/channels.go).
    static func pick(_ extensions: [HubExtension]) -> HubExtension? {
        extensions.first { $0.kind == "voice" && $0.status == "running" && validID($0.id) }
    }

    /// The manager the requests to `voice` name (docs/protocol/protocol.md "Per-manager routing"): the merged list stamps
    /// each item with its manager, and a request that names none goes to the default manager, which answers 404 for an
    /// extension that runs on another (#21994). nil for the default's (`defaultID`; the hub's own assistant until the
    /// roster is read, as `ManagerRoster.pushed` has it) and for an unstamped one (a hub from before managers): those
    /// requests name none, as before.
    static func manager(of voice: HubExtension, defaultID: String?) -> String? {
        manager(named: voice.manager, defaultID: defaultID)
    }

    /// The same rule for a manager id the app already holds: the copy a Settings page shows (`ExtensionDetailView`), a
    /// speech contribution's extension. nil for the default's and for none.
    static func manager(named stamp: String?, defaultID: String?) -> String? {
        let id = stamp.flatMap { $0.isEmpty ? nil : $0 } ?? ManagerRoster.assistant
        return id == (defaultID.flatMap { $0.isEmpty ? nil : $0 } ?? ManagerRoster.assistant) ? nil : id
    }

    /// Extension ids are a-z, 0-9, `_` and `-` (docs/extensions/extensions.md): anything else must not become a path.
    static func validID(_ id: String) -> Bool {
        !id.isEmpty && id.allSatisfy { ("a"..."z").contains($0) || ("0"..."9").contains($0) || $0 == "_" || $0 == "-" }
    }

    /// `extensions`: the group's (`GET /api/v1/extensions`); nil while not known. `info`: the picked extension's /info,
    /// asked of `manager` (`manager(of:defaultID:)`), which an available one carries. `opens`: the page opens the
    /// conversation for the call (the new-conversation page, and the main page before there is a main conversation,
    /// docs/assistant/voice.md 6.14), so with no session it asks the hub's side alone; elsewhere no session is
    /// `.noConversation`.
    static func evaluate(platform: VoicePlatform, session: Session?, extensions: [HubExtension]?, info: VoiceInfoState?,
                         manager: String? = nil, opens: Bool = false) -> VoiceAvailability {
        guard platform == .phone else { return .unsupported }
        guard let session else {
            return opens ? evaluateExtension(extensions: extensions, info: info, manager: manager) : .noConversation
        }
        guard session.origin != Self.meetingOrigin else { return .meetingRoom }
        // The composer's own rule: a call hands things over only where typing could. A conversation with no source
        // (herdr) takes messages without capabilities; a source has to say it does.
        guard session.canSend else { return .readOnly }
        return evaluateExtension(extensions: extensions, info: info, manager: manager)
    }

    /// The hub's side alone: a voice extension that runs, speaks protocol 2 and is set up. A call to Persona (#9290) asks
    /// only this when the app does not have the main conversation yet (a redial from Recents as the app launches).
    static func evaluateExtension(extensions: [HubExtension]?, info: VoiceInfoState?, manager: String? = nil) -> VoiceAvailability {
        guard let extensions else { return .unknown }
        guard let voice = pick(extensions) else {
            if let waiting = extensions.first(where: { $0.kind == "voice" && $0.status == "needs_setup" }) {
                return .needsSetup(waiting.needsSetup ?? [])
            }
            return .noExtension
        }
        switch info {
        case nil, .failed?: return .unknown
        case .forbidden?: return .limitedDevice
        case .missing?: return .outdated
        case .info(let i)?:
            guard i.protocolVersion >= 2 else { return .outdated }
            guard i.setup.isEmpty else { return .needsSetup(i.setup) }
            return .available(extensionID: voice.id, manager: manager)
        }
    }
}

/// The models the extension offers (`GET …/models`).
nonisolated struct VoiceModels: Decodable, Equatable, Sendable {
    struct Model: Decodable, Equatable, Sendable {
        var id: String
        var name: String?
    }

    var models: [Model]
    var `default`: String?

    init(models: [Model] = [], default: String? = nil) {
        self.models = models
        self.default = `default`
    }

    private enum CodingKeys: String, CodingKey { case models, `default` }

    init(from decoder: any Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        models = (try? c.decodeIfPresent([Model].self, forKey: .models)) ?? []
        `default` = try? c.decodeIfPresent(String.self, forKey: .default)
    }
}

/// The voices of a model (`GET …/voices?model=`).
nonisolated struct VoiceVoices: Decodable, Equatable, Sendable {
    struct Voice: Decodable, Equatable, Sendable {
        var id: String
        var name: String?
        /// "female", "male" or nil.
        var gender: String?
        var languages: [String]?
    }

    var voices: [Voice]
    var `default`: String?
    /// The hub could not read the service's list just now: this is the last good one, or the dialect's built-in one
    /// (#2411). Shown all the same, and asked for again the next time a picker opens.
    var stale: Bool

    private enum CodingKeys: String, CodingKey { case voices, `default`, stale }

    init(voices: [Voice] = [], default: String? = nil, stale: Bool = false) {
        self.voices = voices
        self.default = `default`
        self.stale = stale
    }

    init(from decoder: any Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        voices = (try? c.decodeIfPresent([Voice].self, forKey: .voices)) ?? []
        `default` = try? c.decodeIfPresent(String.self, forKey: .default)
        stale = (try? c.decodeIfPresent(Bool.self, forKey: .stale)) ?? false
    }
}

/// What the hub's model configuration says for the extension (the use `plugin.<id>`, docs/assistant/voice.md 5.7).
nonisolated struct VoiceModelChoice: Equatable, Sendable {
    var model: String?
    /// The use's status when it is not usable as it stands; nil when it is.
    var status: String?

    /// The hub's status word for a usable model nobody has tried yet (docs/assistant/model-config.md); not a problem. Matched
    /// against what the hub sends, so it is never translated.
    static let unverified = "未验证" // i18n-ignore

    init(model: String?, status: String?) {
        self.model = model.flatMap { $0.trimmingCharacters(in: .whitespaces).isEmpty ? nil : $0 }
        let s = status?.trimmingCharacters(in: .whitespaces)
        self.status = s.flatMap { $0.isEmpty || $0 == Self.unverified ? nil : $0 }
    }
}

/// The model a call starts with.
nonisolated enum VoiceModelPick: Equatable, Sendable {
    /// nil: the extension's default.
    case ready(String?)
    /// Why it cannot start: the use's status, or the model no longer offered.
    case unavailable(String)

    /// The model to send, as Android's resolveVoiceModel: no configuration (an older hub) or none chosen takes the
    /// extension's default; a use whose status says it is not usable stops the call; so does a chosen model the
    /// extension no longer lists (only when it lists any: an empty or unreadable list cannot tell).
    static func resolve(choice: VoiceModelChoice?, models: VoiceModels?) -> VoiceModelPick {
        guard let choice else { return .ready(nil) }
        if let status = choice.status { return .unavailable(status) }
        guard let model = choice.model else { return .ready(nil) }
        if let listed = models?.models, !listed.isEmpty, !listed.contains(where: { $0.id == model }) {
            return .unavailable(model)
        }
        return .ready(model)
    }
}

extension APIClient {
    /// This client for the voice extension of `manager` (`VoiceAvailability.manager(of:defaultID:)`): every request names
    /// that manager. nil, the default's: the client as it is, so its requests name none, as before.
    func voiceManager(_ manager: String?) -> APIClient {
        manager.map { self.manager($0) } ?? self
    }

    /// `GET /api/v1/extensions/<id>/info`: the extension's protocol, or why it cannot be asked.
    func voiceInfo(_ extensionID: String) async -> VoiceInfoState {
        do {
            return .info(try await get(extensionPath("/\(extensionID)/info")))
        } catch let error as APIError where error.status == 404 {
            return .missing
        } catch let error as APIError where error.status == 403 {
            return .forbidden
        } catch {
            return .failed(error.localizedDescription)
        }
    }

    /// `GET …/models`; an extension without the endpoint (404) offers none.
    func voiceModels(_ extensionID: String) async throws -> VoiceModels {
        do {
            return try await get(extensionPath("/\(extensionID)/models"))
        } catch let error as APIError where error.status == 404 {
            return VoiceModels()
        }
    }

    /// `GET …/voices?model=`: the voices of `model` (nil: the extension's default model).
    func voiceVoices(_ extensionID: String, model: String?) async throws -> VoiceVoices {
        try await get(extensionPath("/\(extensionID)/voices"), query: ["model": model ?? ""])
    }

    /// `POST …/speak` (docs/assistant/voice.md, #5004): the realtime voice saying `text` with `model` and `voice` (nil:
    /// the extension's default model, the model's default voice), streamed back as it is made. Throws as `request` does
    /// when the extension refuses (`no_upstream`, `upstream_*`, `no_audio`), and when this client cannot stream.
    func voiceSpeak(_ extensionID: String, text: String, model: String?, voice: String?, lang: String?) async throws -> VoiceSpeech {
        let body = VoiceSpeech.Body(text: text, model: model, voice: voice, lang: lang)
        let (response, bytes) = try await streamed("POST", extensionPath("/\(extensionID)/speak"), body: body)
        let rate = response.value(forHTTPHeaderField: VoiceSpeech.rateHeader).flatMap(Int.init) ?? VoiceSpeech.defaultRate
        return VoiceSpeech(rate: rate, audio: VoiceSpeech.chunks(bytes))
    }

    /// The use `plugin.<id>`; nil on a hub without model configuration (404).
    func voiceModelChoice(_ extensionID: String) async throws -> VoiceModelChoice? {
        do {
            let detail = try await modelPurpose("plugin." + extensionID)
            return VoiceModelChoice(model: detail.purpose.effective.model, status: detail.purpose.status)
        } catch let error as APIError where error.status == 404 {
            return nil
        }
    }
}

/// What each group's hub said about voice, kept 60 seconds (docs/assistant/voice.md 6.3「/info cached per group for 60 seconds」): its extensions and
/// the voice extension's /info. Asked again after that and back in the foreground (the last answer stays until the new
/// one comes, so the entry does not blink), and forgotten when a setting changed (the settings page calls `forget`).
@MainActor @Observable final class VoiceSupport {
    static let shared = VoiceSupport(watchesApp: true, defaultManager: { AppModel.shared.managerRosters[$0]?.defaultID })

    struct Probe: Equatable {
        var extensions: [HubExtension]
        var info: VoiceInfoState?
        /// The roster's default manager when it was asked (nil: not read, or a hub without one).
        var defaultID: String? = nil
        /// The speech service the hub recommends while no voice extension can take a call (#23457, `calls.offer` of
        /// GET /api/v1/extensions/-/speech-setup); nil when it can, when it offers none, and on a hub older than it.
        var callsOffer: SpeechSetupOffer? = nil

        /// The manager the picked voice extension runs on, which `info` was asked of and every request to it names;
        /// nil for the default's.
        var manager: String? {
            VoiceAvailability.pick(extensions).flatMap(manager(of:))
        }

        /// The manager the requests to `ext` (one of `extensions`) name: nil for the default's.
        func manager(of ext: HubExtension) -> String? {
            VoiceAvailability.manager(of: ext, defaultID: defaultID)
        }
    }

    static let ttl: TimeInterval = 60

    private(set) var probes: [String: Probe] = [:]
    /// When each group was last asked: kept apart from `probes`, so asking again and hearing the same does not redraw.
    @ObservationIgnored private var askedAt: [String: Date] = [:]
    /// Each group's ask on its way: a second asker waits for it instead of reading a probe that is not there yet.
    @ObservationIgnored private var asking: [String: Task<Void, Never>] = [:]
    @ObservationIgnored private var observers: [NSObjectProtocol] = []
    /// Each group's default manager as its roster says (nil until it is read): whose voice extension names none.
    @ObservationIgnored private let defaultManager: @MainActor (String) -> String?

    /// `watchesApp`: ask again when the app comes back to the foreground (the shared one). `defaultManager`: the group's
    /// default manager (the app's rosters for the shared one).
    init(watchesApp: Bool = false, defaultManager: @escaping @MainActor (String) -> String? = { _ in nil }) {
        self.defaultManager = defaultManager
        guard watchesApp else { return }
        observers.append(NotificationCenter.default.addObserver(forName: UIApplication.willEnterForegroundNotification, object: nil,
                                                                queue: .main) { @Sendable [weak self] _ in
            MainActor.assumeIsolated { self?.expire() }
        })
    }

    /// Whether `session`'s page offers a call, from what the group's hub said last. `opens`: a page that opens the
    /// conversation for the call (the new-conversation page, docs/assistant/voice.md 6.14).
    func availability(for session: Session?, group: String, platform: VoicePlatform = .current, opens: Bool = false) -> VoiceAvailability {
        let probe = probes[group]
        return VoiceAvailability.evaluate(platform: platform, session: session, extensions: probe?.extensions, info: probe?.info,
                                          manager: probe?.manager, opens: opens)
    }

    /// The speech service the group's hub recommends for calls while it can take none (#23457), as it said last.
    func callsOffer(group: String) -> SpeechSetupOffer? { probes[group]?.callsOffer }

    /// The hub's calls offer where `availability` misses only the hub's side (no voice extension, or one not set up):
    /// its steps open instead of the refusal, from the composer's phone icon (#23457) and a call placed from Siri or
    /// Recents (#23926). Nil for any other refusal, and while the hub offers nothing (an older hub, one that takes calls).
    func callsSetupOffer(_ availability: VoiceAvailability, group: String) -> SpeechSetupOffer? {
        switch availability {
        case .noExtension, .needsSetup: callsOffer(group: group)
        default: nil
        }
    }

    /// What the calls offer's button does (#23457): posts `key` (nil: an offer that asks none) to the hub's calls setup
    /// route, where the hub turns the service and voice on, checks and saves the key, and throws its words when it
    /// refuses; then asks the hub again, so the next call goes through.
    func setUpCalls(key: String?, api: APIClient) async throws {
        let _: SpeechSetup = try await api.post("/api/v1/extensions/-/speech-setup/calls", body: CallsSetUp(key: key))
        forget(group: api.group)
        await refresh(group: api.group, api: api)
    }

    private nonisolated struct CallsSetUp: Encodable {
        var key: String?
    }

    /// Whether the group's hub takes a call at all (its voice extension), whatever the conversation.
    func extensionAvailability(group: String) -> VoiceAvailability {
        let probe = probes[group]
        return VoiceAvailability.evaluateExtension(extensions: probe?.extensions, info: probe?.info, manager: probe?.manager)
    }

    /// Asks the group's hub unless its answer is younger than a minute, and returns once the answer is in. Asked already
    /// (the chat's page on a cold launch, then a call from Recents): it waits for that ask. Not on platforms without calls.
    func refresh(group: String, api: APIClient, now: Date = .now, platform: VoicePlatform = .current) async {
        guard platform == .phone else { return }
        if let ask = asking[group] { return await ask.value }
        if let probe = probes[group], let at = askedAt[group], now.timeIntervalSince(at) < Self.ttl {
            if case .failed? = probe.info {} else { return }
        }
        // On a task of its own: an asker that goes away (its page) leaves the answer to the ones still waiting.
        let ask = Task { await self.ask(group: group, api: api, now: now) }
        asking[group] = ask
        await ask.value
        asking[group] = nil
    }

    private func ask(group: String, api: APIClient, now: Date) async {
        let extensions: [HubExtension]
        do {
            extensions = try await api.plugins()
        } catch let error as APIError where error.status == 404 {
            extensions = []
        } catch {
            return
        }
        var probe = Probe(extensions: extensions, info: nil, defaultID: defaultManager(group))
        if let voice = VoiceAvailability.pick(extensions) { probe.info = await api.voiceManager(probe.manager).voiceInfo(voice.id) }
        // A hub without the speech setup (older than #23457) answers 404: no offer, as before.
        let setup: SpeechSetup? = try? await api.get("/api/v1/extensions/-/speech-setup")
        probe.callsOffer = setup?.calls.ready == false ? setup?.calls.offer : nil
        askedAt[group] = now
        if probes[group] != probe { probes[group] = probe }
    }

    /// Back in the foreground: the next refresh asks again, but what the hubs said stays until it answers.
    func expire() {
        askedAt = [:]
    }

    /// Forgets what the hubs said (a setting changed): the entry waits for the next answer.
    func forget(group: String? = nil) {
        if let group {
            probes[group] = nil
            askedAt[group] = nil
        } else {
            if !probes.isEmpty { probes = [:] }
            askedAt = [:]
        }
    }
}
