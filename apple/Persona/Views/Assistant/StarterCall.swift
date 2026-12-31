import Foundation
import Observation
import PersonaAssistant
import SwiftUI

/// The new-conversation page's call (docs/assistant/voice.md 6.14, #31254): where there is no conversation to bind yet (a
/// new conversation, or the main page before there is a main conversation), the composer's phone icon opens the
/// conversation for the call and calls it there, so the call, its captions and what it hands over end up in a
/// conversation listed like any other. The page owns the conversation's start (its picks, the main flag, the durable
/// start, the failure card, the one start at a time: `AssistantStarts`); the call's side (the voice module,
/// `PersonaCalls`) owns "Calling…" and the call.
struct StarterCall {
    /// The hub whose voice extension takes the call (the hub-level group the Persona page shows).
    let group: String
    /// The page it was made on (one per window): why a call from it did not start, and its "Calling…" row, are that
    /// page's alone.
    let page: UUID
    /// Opens the conversation on `api` (the route the call resolved) as a typed first message opens it, with the page's
    /// picks but an empty first message, and lists it at once; its key. Retries through a gap only while `keepTrying`
    /// (a hung-up call stops them). Throws the start's failure (the page's failure card already shows a coded one), or
    /// `Refusal.startInFlight` while another start holds the page.
    let open: @MainActor (_ api: APIClient, _ keepTrying: @escaping () -> Bool) async throws -> SessionKey
    /// Moves the page to the conversation once the call goes ahead in it. False, and nothing moved, when the page was
    /// left meanwhile (another conversation, a pushed page, another assistant's page, a typed start).
    let show: @MainActor (SessionKey, APIClient) -> Bool
    /// The most the opening may take before the call ends with why (`Refusal.timedOut`): the hub waits up to 110 s for
    /// one try, and the durable start tries again through a gap.
    var limit: Duration = StarterCall.defaultLimit

    static let defaultLimit: Duration = .seconds(120)
    /// "Opening the conversation…" becomes "Still opening the conversation…" after this long (as the web's, 6.14).
    nonisolated static let slowAfter: Duration = .seconds(8)

    /// Why a call from the page did not open its conversation, besides the start's own failure.
    nonisolated enum Refusal: LocalizedError, Equatable {
        /// Another start (a typed first message, or another call) holds the page's start (`AssistantStarts`).
        case startInFlight
        /// The opening took longer than `limit`; its request was given up (the hub may still open the conversation).
        case timedOut

        /// What a start refused this way says where it shows its error (the Inbox's hand-off).
        var errorDescription: String? {
            switch self {
            case .startInFlight: String(localized: "A conversation is already starting here. Try again in a moment.")
            case .timedOut: String(localized: "The computer that runs the assistant didn't respond in time")
            }
        }
    }

    /// The note a call ends with when its conversation did not open.
    static func note(_ error: Error) -> VoiceUnavailableNote {
        switch error as? Refusal {
        case .startInFlight?: .startInFlight
        case .timedOut?: .notOpened(String(localized: "The computer that runs the assistant didn't respond in time"))
        case nil: .notOpened(error.shown)
        }
    }

    /// The call-first start on `api` with the page's picks (`choice`, built as for a typed first message): its session.
    /// On a hub with `assistant_start_ops` it carries `op` and is tried again as a typed start is (`AssistantStart`),
    /// only while `keepTrying`.
    static func start(api: APIClient, choice: FailedStart.Choice, receipts: Bool, op: UUID = UUID(),
                      keepTrying: @escaping () -> Bool = { true }) async throws -> Session {
        try await AssistantStart.run(receipts: receipts, op: op, keepTrying: keepTrying) { op in
            try await api.openConversation(launcher: choice.launcher, model: choice.model, permissionMode: choice.permissionMode,
                                           effort: choice.effort, main: choice.main, opID: op)
        }
    }

    /// Runs `open` for at most `limit` on `clock`. Past it, its request is cancelled and `Refusal.timedOut` thrown;
    /// as with a hang-up, a request that already reached the hub may still open the conversation there.
    static func bounded(_ limit: Duration, clock: any VoiceClock,
                        _ open: @escaping @MainActor () async throws -> SessionKey) async throws -> SessionKey {
        let expiry = Expiry()
        let work = Task { @MainActor in try await open() }
        let timer = Task { @MainActor in
            guard (try? await clock.sleep(for: limit)) != nil, !Task.isCancelled else { return }
            expiry.fired = true
            work.cancel()
        }
        defer { timer.cancel() }
        do {
            return try await work.value
        } catch {
            throw expiry.fired ? Refusal.timedOut : error
        }
    }

    @MainActor private final class Expiry {
        var fired = false
    }
}

extension StarterCall {
    /// Persona's page's call (`AssistantView`): `choice` builds the page's picks on an assistant's client for a start
    /// that is the main conversation's or not; `onPage`: the page still shows its new conversation, at its root, with
    /// nothing starting there; `began`: what a start resets on the page (its effort pick).
    static func persona(model: AppModel, group: String, page: UUID, choice: @escaping (APIClient, Bool) -> FailedStart.Choice,
                        onPage: @escaping () -> Bool, began: @escaping () -> Void = {}) -> StarterCall {
        StarterCall(group: group, page: page, open: { api, keepTrying in
            try await openPersona(api: api, model: model, choice: { choice(api, $0) }, began: began, keepTrying: keepTrying)
        }, show: { key, api in
            showPersona(key, api: api, model: model, onPage: onPage)
        })
    }

    /// Opens Persona's conversation for a call: the start a typed first message makes (the page's launcher, model, mode
    /// and effort; `main` on the main page before there is a main conversation; the durable start), with an empty first
    /// message, holding the page's one start until its request settles (`AssistantStarts`: not when the call is hung
    /// up, since the hub may still open it), and listed at once. A coded refusal shows the page's failure card, as a
    /// typed start's does. A main start given up after its request reached the hub may still become the main
    /// conversation; the page then shows it as any main conversation (`refreshAssistant`).
    static func openPersona(api: APIClient, model: AppModel, choice: (Bool) -> FailedStart.Choice, began: () -> Void = {},
                            keepTrying: @escaping () -> Bool = { true }, op: UUID = UUID()) async throws -> SessionKey {
        let configured: Bool = model.assistantConfig != nil
        let noMain: Bool = model.assistantMain == nil
        let picked = choice(configured && noMain)
        let newChat = model.assistantNewChat
        do {
            let s = try await model.assistantStarts.run(op, kind: .call, group: api.group) {
                began()
                model.readiness.failure = nil
                return try await start(api: api, choice: picked, receipts: model.hubFeatures.contains(AssistantStart.feature), op: op,
                                       keepTrying: keepTrying)
            }
            if picked.main { Task { await model.refreshAssistant() } }
            model.adopt(s)
            return s.key
        } catch let refusal as Refusal {
            throw refusal
        } catch {
            let decision = AssistantStartDecision(startGeneration: newChat, currentGeneration: model.assistantNewChat, pendingOp: nil,
                                                  op: op, succeeded: false, space: nil, showsPage: model.showsPage(of: api))
            if decision.failure == .show, let coded = CodedFailure(error) {
                model.readiness.failure = coded
                model.readinessChanged()
            }
            throw error
        }
    }

    /// The call went ahead in the conversation it opened: the page moves there, as the web's does, while it still shows
    /// its new conversation (`onPage`) on `api`'s assistant; true when it moved.
    static func showPersona(_ key: SessionKey, api: APIClient, model: AppModel, onPage: () -> Bool) -> Bool {
        guard model.assistantCurrent == nil, onPage(), model.showsPage(of: api) else { return false }
        withAnimation(Theme.Motion.standard) { model.assistantCurrent = key }
        return true
    }
}

/// The Persona page's one start at a time, by hub (#31254 review B1). A typed first message and the call button's
/// call-first start both open a conversation, and on the main page before there is a main conversation both would open
/// it as the main one, which the hub hands everything the old main conversation held. Whichever starts first holds
/// the start until its request settles (a hung-up call's start too: the hub may still open it): the composer, the
/// suggestions, Resend and the phone icon wait (`busy`), and a second start is refused. Health's and the spaces' starts
/// never become the main conversation and do not take it.
@MainActor @Observable final class AssistantStarts {
    nonisolated enum Kind: Equatable, Sendable {
        case typed, call
    }

    nonisolated struct InFlight: Equatable, Sendable {
        let op: UUID
        let kind: Kind
    }

    /// The start under way on each hub (by group).
    private(set) var inFlight: [String: InFlight] = [:]

    func busy(_ group: String) -> Bool { inFlight[group] != nil }

    /// Takes `group`'s start for `op`; false while another holds it.
    func begin(_ op: UUID, kind: Kind, group: String) -> Bool {
        guard inFlight[group] == nil else { return false }
        inFlight[group] = InFlight(op: op, kind: kind)
        return true
    }

    /// `op`'s request settled: the start is free again (a newer one's is left alone).
    func settle(_ op: UUID, group: String) {
        if inFlight[group]?.op == op { inFlight[group] = nil }
    }

    /// Runs `request` holding `group`'s start; `StarterCall.Refusal.startInFlight` while another holds it.
    func run<T>(_ op: UUID, kind: Kind, group: String, _ request: () async throws -> T) async throws -> T {
        guard begin(op, kind: kind, group: group) else { throw StarterCall.Refusal.startInFlight }
        defer { settle(op, group: group) }
        return try await request()
    }

    /// Whether Persona's page may start a conversation now (a typed first message, a suggestion, Resend): not while
    /// another start holds its hub's. A space's start (Health's) never becomes the main conversation and never waits.
    func mayStart(space: String?, group: String) -> Bool {
        space != nil || !busy(group)
    }

    /// The Persona page's typed first message (`AssistantView.start`, its suggestions and Resend): the start request
    /// with the message, through the durable start (`AssistantStart`, `op`), holding the page's start until it settles
    /// unless it opens in a space. `StarterCall.Refusal.startInFlight`, and nothing sent, while another start holds it.
    func typed(api: APIClient, receipts: Bool, text: String, images: [ImagePayload], choice: FailedStart.Choice, space: String?,
               op: UUID) async throws -> Session {
        let send = {
            try await AssistantStart.run(receipts: receipts, op: op) { op in
                try await api.startConversation(prompt: text, images: images, launcher: choice.launcher, model: choice.model,
                                                permissionMode: choice.permissionMode, effort: choice.effort,
                                                main: choice.main, space: space, opID: op)
            }
        }
        guard space == nil else { return try await send() }
        return try await run(op, kind: .typed, group: api.group, send)
    }
}

extension APIClient {
    /// A call-first start (docs/assistant/voice.md 6.14): `POST /api/v1/assistant/conversations` with an empty first
    /// message and no images, so nothing goes to the model and the conversation starts idle; the call bound to it hands
    /// it its first message. Otherwise the request a typed start sends: the page's picks, `main` on the main page before
    /// there is a main conversation, and the start's op id. Typed starts keep `startConversation`.
    func openConversation(launcher: String? = nil, model: String? = nil, permissionMode: String? = nil, effort: String? = nil,
                          main: Bool = false, opID: UUID? = nil) async throws -> Session {
        try await startConversation(prompt: "", launcher: launcher, model: model, permissionMode: permissionMode, effort: effort,
                                    main: main, opID: opID)
    }
}
