import PersonaWire
import SwiftUI

/// Answering a decision on its row (#3804, docs/assistant/todos.md "Decisions the owner can answer"): which option of
/// a round is armed, which answer is on its way, and what became of it. Kept here by round, not in the row, so the same
/// decision drawn in the Needs You tray, on the task board, on a V1 To-dos row and in its `AskCard` says the same thing,
/// and a row drawn again (scrolled away and back) still says what happened. Every answer goes through
/// `POST /api/v1/todos/{id}/accept`, as the recommendation's Take always did.
///
/// While To-dos is V1 (#10465; DESIGN_SYSTEM 4.8 "To-dos"; `Hold`), a chosen answer is held instead: written with its op
/// id to `TodoOutbox` at the tap, "✓ You chose … · Undo" for `Theme.Motion.todoUndo`, then sent (through the asks route
/// while the hub lists `todo_asks`), at once when the scene leaves the foreground, and again at launch with the same op
/// id. Its ask counts as answered from the tap on (`TodoCountsSource`). A round answered elsewhere meanwhile says
/// "Answered elsewhere", with no error haptic; one nobody can say reached the Agent says so, and is never sent again.
/// Nothing undoes a decision on the hub, so Undo works only while it is held. The fixed answers are not held: they go
/// at once, through the asks route while the hub lists it.
@MainActor @Observable final class DecisionAnswers {
    /// Where answering a round stands.
    enum State: Equatable, Sendable {
        /// Its request is out: `answer` names the button that shows it ("option:1", "response:explain_first").
        case busy(answer: String)
        /// The hub took one of the fixed answers: nothing was chosen and the round may still wait (`explain_first`
        /// keeps it open until the decision is asked again), so the row says "Sent back to Persona" and keeps its
        /// options, Other… and ⋯. Only an option, or the hub ending the round, ends the row.
        case sentBack
        /// The hub took an option; the row says this instead of its buttons.
        case answered(String)
        /// 409: that round was over (asked again since, or answered elsewhere).
        case alreadyHandled
        /// V1: the owner chose this answer (its words, "You chose …"): held on this device, then sent; the row says so
        /// instead of its buttons, with Undo while it is held (`canUndo`).
        case chosen(String)
        /// V1: the round ended before this device's answer reached it (answered on another device, asked again): the
        /// first answer anywhere won.
        case elsewhere
        /// V1: nobody can say whether this device's answer reached the Agent (`TodoOutbox.Sent.inDoubt`): never sent
        /// again; the to-do's view says next whether the round still waits.
        case unsure
        /// V1: the hub recorded this device's answer before its Agent has it (#25289, `TodoOutbox.Sent.pending`): on its
        /// way, until the hub's final `todo_send_state` for it says how it went (`received`).
        case onItsWay(String)
        /// V1: the hub recorded it and no Agent could take it: the to-do's supervisor passes it on.
        case recorded
        /// V1: the hub kept this answer (the option's label) though the Agent's computer refused it before anything was
        /// typed (#25289): the round waits blocked (#25490) and takes that answer again, Send again (#25534).
        case notReached(String)

        /// The round is over for this row: no button sends anything again.
        var ended: Bool {
            switch self {
            case .answered, .alreadyHandled, .chosen, .elsewhere, .unsure, .onItsWay, .recorded: true
            case .busy, .sentBack, .notReached: false
            }
        }

        /// The answer a refused round kept (`notReached`), which Send again sends.
        var kept: String? { if case .notReached(let option) = self { option } else { nil } }
    }

    /// What V1 holds an answer with: the outbox it waits in, the numbers its ask leaves at once, and how its to-do's view
    /// names the ask. nil while V1 is off: every answer goes at once, as before.
    struct Hold {
        var outbox: TodoOutbox
        var counts: TodoCountsSource
        /// The id the to-do's view lists for its decision asked at `round` ("" when its view lists none).
        var askID: @MainActor (_ todo: String, _ round: String) -> String
        /// The to-do's assistant (its `manager` stamp), whose route the answer goes through.
        var manager: @MainActor (_ todo: String) -> String?
        /// How long an answer waits for Undo: longer while VoiceOver or Switch Control runs, whose users reach Undo
        /// through the row's actions.
        var window: @MainActor () -> Duration = { Theme.Motion.todoUndo }
        var toast: @MainActor (Toast) -> Void
        /// A fixed answer to the decision asked at `round`, not held: through the asks route while the hub lists it, else
        /// today's accept route (`TodoStore.respond`).
        var respond: @MainActor (_ todo: String, _ round: String, _ response: String) async throws -> Void

        /// The app's, while To-dos is V1: made once, since every read of a round's state asks for it.
        static var live: Hold? { TodosV1.shared.isOn ? app : nil }

        private static let app: Hold = {
            let store = TodoStore.shared
            return Hold(outbox: .shared, counts: store.countsSource, askID: { store.askID(todo: $0, round: $1) },
                        manager: { store.byID[$0]?.manager }, window: {
                            #if canImport(UIKit)
                            if UIAccessibility.isVoiceOverRunning || UIAccessibility.isSwitchControlRunning {
                                return Theme.Motion.todoUndoAssistive
                            }
                            #endif
                            return Theme.Motion.todoUndo
                        }, toast: { AppModel.shared.toast = $0 },
                        respond: { try await store.respond(todo: $0, round: $1, response: $2) })
        }()
    }

    static let shared = DecisionAnswers(hold: { Hold.live })

    private(set) var states: [String: State] = [:]
    /// The option a first tap armed, for a decision that takes two (`TodoAsk.needsConfirmation`).
    private(set) var armed: [String: Int] = [:]
    /// The hub of the conversation the row is in.
    @ObservationIgnored private let api: (String) -> APIClient?
    /// The manager a request about the to-do names on the task routes (`TodoStore.named`); nil with one manager.
    private static let defaultManager: @MainActor (String) -> String? = { TodoStore.shared.named($0) }
    @ObservationIgnored private let manager: @MainActor (String) -> String?
    /// Says why an answer did not go; the buttons work again.
    @ObservationIgnored private let failed: (String) -> Void
    /// After an answer was taken (or found already handled): the to-do's state changed on the hub.
    @ObservationIgnored private let taken: () -> Void
    @ObservationIgnored private let hold: @MainActor () -> Hold?
    /// Waits for the hub's receipts of an answer's op id (`SendReceiptStore.expect`).
    @ObservationIgnored private let expect: @MainActor (SendReceipt.Key, SendReceipt.Target) -> Void
    /// The answers on their way (`State.onItsWay`), by their op id's receipt key: the round and the answer.
    @ObservationIgnored private var onTheirWay: [SendReceipt.Key: (key: String, answer: TodoOutbox.AskAnswer, todo: String?)] = [:]

    init(api: @escaping (String) -> APIClient? = { AppModel.shared.api($0) },
         failed: @escaping (String) -> Void = { AppModel.shared.toast = Toast($0, style: .error) },
         taken: @escaping () -> Void = { TasksStore.shared.reloadTodos() },
         hold: @escaping @MainActor () -> Hold? = { nil },
         manager: (@MainActor (String) -> String?)? = nil,
         expect: @escaping @MainActor (SendReceipt.Key, SendReceipt.Target) -> Void = { AppModel.shared.sendReceipts.expect($0, target: $1) }) {
        self.api = api
        self.failed = failed
        self.taken = taken
        self.hold = hold
        self.manager = manager ?? Self.defaultManager
        self.expect = expect
    }

    /// A round of a to-do on a hub: the same round on two surfaces is one answer.
    static func key(todo: String, ask: TodoAsk, group: String) -> String { key(todo: todo, round: ask.askedAt, group: group) }

    /// A round by its moment, so the list's `asked_at` and the view's `round` meet however the hub spelled the time; an
    /// ask without a round (a retry) by its id, which is never parsed (`todo:retry@…` fails every parser, the slowest
    /// last; P4).
    static func key(todo: String, round: String, group: String) -> String {
        let moment = round.first?.isASCII == true && round.first?.isNumber == true
            ? JSON.parseDate(round).map { String($0.timeIntervalSince1970) } ?? round : round
        return "\(group)|\(todo)|\(moment)"
    }

    /// The round a held answer keeps on this device: its step's when it is a step's ask on its parent's row.
    static func key(_ entry: TodoOutbox.Entry, _ answer: TodoOutbox.AskAnswer) -> String {
        key(todo: answer.step ?? entry.todo, round: answer.round ?? answer.ask, group: entry.hub)
    }

    func state(todo: String, ask: TodoAsk, group: String) -> State? { state(todo: todo, round: ask.askedAt, group: group) }

    /// What answering the round stands at: an answer still in the outbox says it was chosen, also after a relaunch.
    func state(todo: String, round: String, group: String) -> State? {
        let key = Self.key(todo: todo, round: round, group: group)
        if let held = heldAnswer(key, group: group) { return .chosen(held.answer.label) }
        return states[key]
    }

    func armedOption(todo: String, ask: TodoAsk, group: String) -> Int? { armed[Self.key(todo: todo, ask: ask, group: group)] }
    func armedOption(todo: String, round: String, group: String) -> Int? { armed[Self.key(todo: todo, round: round, group: group)] }

    /// The answer chosen for the round still waits out its Undo window here, unsent.
    func canUndo(todo: String, round: String, group: String) -> Bool {
        guard let hold = hold(), let held = heldAnswer(Self.key(todo: todo, round: round, group: group), group: group)
        else { return false }
        return hold.outbox.holds(held.id)
    }

    /// A tap on option `index`. A step that cannot be undone, or that other people will see, takes two: the first
    /// arms the option ("Confirm: …"), the second on the same one sends it. Any other decision sends at once (V1:
    /// holds it).
    func choose(_ index: Int, of ask: TodoAsk, todo: String, group: String, manager: String? = nil,
                executionMode: String? = nil, executionRevision: String? = nil) async {
        let options = ask.decisionOptions
        guard options.indices.contains(index) else { return }
        let key = Self.key(todo: todo, ask: ask, group: group)
        guard Self.free(state(todo: todo, ask: ask, group: group)) else { return }
        if ask.needsConfirmation, armed[key] != index {
            armed[key] = index
            return
        }
        let label = options[index].label
        if let hold = hold() {
            let answer = TodoOutbox.AskAnswer(ask: hold.askID(todo, ask.askedAt), kind: OwnerAskKind.decision, round: ask.askedAt,
                                              option: label, label: String(localized: "You chose \(label) [To-dos Answers]"),
                                              executionMode: executionMode, executionRevision: executionRevision)
            held(answer, todo: todo, group: group, key: key, hold)
            return
        }
        await send(key, todo: todo, manager: manager, group: group, answer: "option:\(index)",
                   done: .answered(String(localized: "Answered: \(label)"))) {
            try await $0.acceptTodo(todo, askedAt: ask.askedAt, option: label,
                                    executionMode: executionMode, executionRevision: executionRevision)
        }
    }

    /// An answer to one of a V1 to-do's own asks (a row's OK or Retry, an `AskCard`'s option): held through its Undo
    /// window, then sent. `arm`: an option that takes two taps (an open decision) is armed by the first, as `choose`.
    /// While V1 is off (a card drawn before the gate went), at once through today's routes. `todo` is the row's; a step's
    /// ask lifted onto it is kept, and answered through today's routes, as the step's.
    func answer(_ answer: TodoOutbox.AskAnswer, todo: String, group: String, arm option: Int? = nil,
                manager: String? = nil) async {
        let round = answer.round ?? answer.ask
        let target = answer.step ?? todo
        let key = Self.key(todo: target, round: round, group: group)
        guard Self.free(state(todo: target, round: round, group: group)) else { return }
        if let option, armed[key] != option {
            armed[key] = option
            return
        }
        if let hold = hold() {
            held(answer, todo: todo, group: group, key: key, hold)
            return
        }
        await send(key, todo: todo, manager: manager, group: group,
                   answer: answer.option.map { "option:" + $0 } ?? answer.kind,
                   done: .answered(String(localized: "Answered: \(answer.label)"))) {
            if answer.kind == OwnerAskKind.retry {
                _ = try await $0.retryTodo(target)
            } else if let round = answer.round {
                // an OK that passed it while its Agent still runs something (#25811): the hub says so only then
                if let work = try await $0.acceptTodo(target, askedAt: round, option: answer.option, response: answer.response,
                                                      executionMode: answer.executionMode, executionRevision: answer.executionRevision) {
                    StillRunningNotice.show(work, title: "", todoID: target, passed: true, group: group)
                }
            } else {
                // No round to answer by (an ask the accept route cannot name): nothing went.
                throw APIError(status: 409, message: String(localized: "Already handled"), fields: ["code": TodoAskRefusal.stale])
            }
        }
    }

    /// Undo on an answer still held: taken back, nothing sent, and its ask counts again. Said when it has gone already,
    /// since nothing undoes a decision on the hub.
    @discardableResult
    func undo(todo: String, round: String, group: String) -> Bool {
        let key = Self.key(todo: todo, round: round, group: group)
        guard let hold = hold(), let held = heldAnswer(key, group: group) else { return false }
        guard hold.outbox.holds(held.id), hold.outbox.takeBack(held.id) else {
            Haptics.error()
            hold.toast(Toast(String(localized: "It can't be undone anymore. [To-dos Toast]"), style: .error))
            return false
        }
        Haptics.tap()
        states[key] = nil
        armed[key] = nil
        return true
    }

    /// How a held answer's send ended (`TodoOutbox.Deps.settled`): taken, its words stay until the to-do's view moves
    /// it on; recorded and on its way, said so until the hub's receipt settles it (`received`); with the supervisor,
    /// said so; answered elsewhere, said so (no error haptic); nobody sure it reached the Agent, said so; kept though the
    /// Agent's computer refused it, said with Send again, and its ask still counts (the round waits, #25490); refused
    /// (or let go unsent), its buttons back (the outbox said why). The others keep its ask out of the numbers until the
    /// view stops listing it.
    func settled(_ entry: TodoOutbox.Entry, _ sent: TodoOutbox.Sent) {
        guard case .answer(let a) = entry.write else { return }
        let key = Self.key(entry, a)
        switch sent {
        case .done:
            states[key] = .chosen(a.label)
        case .pending:
            // The round leaves the list once the hub has it recorded, its row with it: said where the owner is.
            states[key] = .onItsWay(a.label)
            let receipt = SendReceipt.Key(group: entry.hub, kind: .todo, id: entry.id.uuidString)
            onTheirWay[receipt] = (key, a, entry.todo)
            expect(receipt, .todo(entry.todo))
            hold()?.toast(Toast(String(localized: "Choice recorded. Delivering it to the Agent… [To-dos Answers]")))
        case .recorded:
            states[key] = .recorded
            hold()?.toast(Toast(String(localized: "Recorded. It couldn't reach the Agent, so the supervisor will pass it on [To-dos Answers]"),
                                style: .success))
        case .elsewhere:
            states[key] = .elsewhere
        case .inDoubt:
            states[key] = .unsure
        case .notReached:
            states[key] = a.option.map(State.notReached)
            taken()
            return
        case .refused, .notSent, .unknown:
            states[key] = nil
            return
        }
        if !a.ask.isEmpty { hold()?.counts.answered(a.ask, of: entry.todo) }
        taken()
    }

    /// The hub's receipt for an answer on its way (`todo_send_state`, #25289): delivered (the Agent has it, or the
    /// supervisor does), it says what was chosen; failed (the Agent's computer refused it, nothing typed), it is kept
    /// and takes Send again. Unknown is how the hub says "recorded, not settled yet" for such an answer, so it keeps
    /// waiting: the receipt table let the op id go with that state, and is asked to wait for it again. Processing
    /// changes nothing.
    func received(_ receipt: SendReceipt.Key, _ state: SendReceipt.State) {
        guard let way = onTheirWay[receipt] else { return }
        let said = way.answer.option ?? way.answer.label
        switch state {
        case .delivered:
            states[way.key] = .chosen(way.answer.label)
            hold()?.toast(Toast(String(localized: "“\(said)” reached the Agent [To-dos Answers]"), style: .success))
        case .failed:
            // Refused before anything was typed: the round comes back blocked (#25490), its row with Send again.
            states[way.key] = way.answer.option.map(State.notReached)
            hold()?.toast(Toast(String(localized: "Recorded “\(said)”, but it didn't reach the Agent [To-dos Answers]")))
        case .unknown:
            if let todo = way.todo { expect(receipt, .todo(todo)) }
            return
        case .kept, .processing: return
        }
        onTheirWay[receipt] = nil
        taken()
    }

    /// Send again on a blocked round (#25490): its recorded answer, `option`, answers it once more, held as any answer.
    func sendAgain(_ option: String, of ask: TodoAsk, todo: String, group: String, manager: String? = nil) async {
        let key = Self.key(todo: todo, ask: ask, group: group)
        guard Self.free(state(todo: todo, ask: ask, group: group)) else { return }
        armed[key] = nil
        if let hold = hold() {
            let answer = TodoOutbox.AskAnswer(ask: hold.askID(todo, ask.askedAt), kind: OwnerAskKind.decision, round: ask.askedAt,
                                              option: option, label: String(localized: "You chose \(option) [To-dos Answers]"))
            held(answer, todo: todo, group: group, key: key, hold)
            return
        }
        await send(key, todo: todo, manager: manager, group: group, answer: "resend",
                   done: .answered(String(localized: "Answered: \(option)"))) {
            try await $0.acceptTodo(todo, askedAt: ask.askedAt, option: option)
        }
    }

    /// One of the fixed answers ("You Decide", "This Isn't What I Asked For", "Tell Me the Background First"): never armed,
    /// nothing is taken, the task's supervisor hears it. The row stays answerable: "Tell Me the Background First"
    /// leaves the round open on the hub, and the others end it there, which the to-dos read after it says.
    func respond(_ response: TodoAsk.Response, to ask: TodoAsk, todo: String, group: String,
                 manager: String? = nil) async {
        let key = Self.key(todo: todo, ask: ask, group: group)
        guard Self.free(state(todo: todo, ask: ask, group: group)) else { return }
        let hold = hold()
        await send(key, todo: todo, manager: manager, group: group, answer: "response:\(response.rawValue)",
                   done: .sentBack) {
            if let hold {
                try await hold.respond(todo, ask.askedAt, response.rawValue)
            } else {
                try await $0.acceptTodo(todo, askedAt: ask.askedAt, response: response.rawValue)
            }
        }
    }

    /// No request of the round is out and it has not ended: a tap may send.
    private static func free(_ state: State?) -> Bool { state == nil || state == .sentBack || state?.kept != nil }

    /// V1: `answer` into the outbox for its Undo window; its ask leaves the numbers at once (`TodoOutbox.answering`).
    private func held(_ answer: TodoOutbox.AskAnswer, todo: String, group: String, key: String, _ hold: Hold) {
        guard hold.outbox.add(.answer(answer), todo: todo, manager: hold.manager(todo), hold: hold.window(), hub: group) != nil else {
            let why = String(localized: "Not connected to a hub [Todo Store 04f822]")
            failed(String(localized: "Couldn't send your answer. \(why)"))
            return
        }
        Haptics.tap()
        armed[key] = nil
        states[key] = .chosen(answer.label)
    }

    /// The outbox's latest answer to round `key`, while one is there: by its round, so two answers held on one to-do
    /// (two rounds, or a step's ask and its parent's) each keep their own.
    private func heldAnswer(_ key: String, group: String) -> (id: UUID, answer: TodoOutbox.AskAnswer)? {
        guard let hold = hold() else { return nil }
        return hold.outbox.lastAnswer(hub: group) { Self.key($0, $1) == key }.map { ($0.entry.id, $0.answer) }
    }

    private func send(_ key: String, todo: String, manager rowManager: String?, group: String, answer: String,
                      done: State, _ call: (APIClient) async throws -> Void) async {
        guard let base = api(group) else {
            let why = String(localized: "Not connected to a hub [Todo Store 04f822]")
            failed(String(localized: "Couldn't send your answer. \(why)"))
            return
        }
        // The task routes carry the manager in the request; the legacy /todos/{id} routes found it by the to-do.
        let api = (rowManager ?? manager(todo)).map { base.manager($0) } ?? base
        let before = states[key]
        states[key] = .busy(answer: answer)
        do {
            try await call(api)
            states[key] = done
            armed[key] = nil
            taken()
        } catch let e as APIError where e.status == 409 && e.code == TodoAskRefusal.executionPermissionChanged {
            states[key] = before
            armed[key] = nil
            failed(String(localized: "Permissions changed. Check them and choose again."))
            taken()
        } catch let e as APIError where e.status == 409 {
            states[key] = .alreadyHandled
            armed[key] = nil
            taken()
        } catch {
            // A 502 (the choice did not reach the task's agent), a 503 or no answer: nothing was taken. The option
            // stays armed, so the next tap sends it again, and a fixed answer sent before still says so.
            states[key] = before
            failed(String(localized: "Couldn't send your answer. \(error.localizedDescription)"))
        }
    }
}

/// A to-do's open ask where the app lists what needs the owner (the Needs You tray, the task board): a decision with
/// options is answered on its row (`DecisionRow`); any other ask keeps its one button (`BriefAcceptRow`), as does a
/// decision from a hub that sends no options.
struct TodoAskRow: View {
    var todo: TodoItem
    var ask: TodoAsk
    var group: String
    var open: (() -> Void)? = nil
    /// Later and Don't handle belong on the row (the Needs You tray), as on `BriefAcceptRow` given its `decision`.
    var deferrable = false
    /// False where a line right above already says the title (a Needs You row opened in place).
    var showsTitle = true
    /// After Ask in Main Chat opened the main chat: the tray or the board steps aside for it.
    var openedChat: (() -> Void)? = nil

    var body: some View {
        if ask.decisionOptions.isEmpty {
            if AssistantEntries.isCalmUserCheck(todo) {
                ToVerifyCardView(todo: todo, ask: ask, group: group, open: open, showsTitle: showsTitle)
            } else {
                BriefAcceptRow(row: ask.row(for: todo), group: group, open: open, decision: deferrable ? todo : nil, verification: todo, card: ask.card,
                               showsTitle: showsTitle)
            }
        } else {
            DecisionRow(todo: todo, ask: ask, group: group, open: open, showsTitle: showsTitle, deferrable: deferrable,
                        openedChat: openedChat)
        }
    }
}

/// A decision that can be answered on its row (#3804; the web's views/assistant/DecisionRow.tsx): what is to be decided,
/// where the task came from and where it stands, what each option leads to (the recommended one first and marked),
/// what happens when nobody answers, then the options as buttons (the recommended one the only solid one), as many as
/// fit, and "Other…", which unfolds a field in the card to answer in words (#24485; it opens the task where the answer
/// cannot go from here). Its ⋯ menu (#24224, as the web's) has, in the Needs You
/// tray, **Put It Aside** (Later, Don't handle) and **Answer Another Way**: Ask in Main Chat, the answers that are no
/// option ("You Decide", "This Isn't What I Asked For", "Tell Me the Background First") and the options that do not fit;
/// elsewhere only the second group, without its title. Which of Later, Don't handle, Ask in Main Chat and Other… it has
/// is the hub's (`CardActions`). A decision with options is answered by one of them: no Complete Directly.
struct DecisionRow: View {
    var todo: TodoItem
    var ask: TodoAsk
    var group: String
    var open: (() -> Void)? = nil
    /// False where a line right above already says the title (a Needs You row opened in place).
    var showsTitle = true
    /// Later and Don't handle in the ⋯ (the Needs You tray), as `BriefAcceptRow` has them for a decision.
    var deferrable = false
    /// After Ask in Main Chat opened the main chat: the tray or the board steps aside for it.
    var openedChat: (() -> Void)? = nil
    var answers: DecisionAnswers = .shared
    /// A Complete Directly the row's round had under way (#3038, as `BriefAcceptRow`'s button): the row waits for it.
    var actions: BriefActions = .shared
    /// The round's answer in the owner's own words (#24485): what Other… unfolds in the card.
    var replies: DecisionReplies = .shared
    @State private var showSecondOpinion = false
    @State private var executionModes: [Int: String] = [:]

    private func executionChoice(for option: TodoAsk.Option, index: Int) -> ExecutionPermissionChoice? {
        guard let offer = option.executionPermission else { return nil }
        return ExecutionPermissionChoice(offer: offer, selectedMode: executionModes[index])
    }

    private var secondOpinionEnabled: Bool {
        AppModel.shared.features(group).contains(CrossModelReviewWire.secondOpinionFeature)
    }

    private var options: [TodoAsk.Option] { ask.decisionOptions }
    /// Later, Don't handle, Ask in Main Chat and Other…, as the hub declares them (`CardActions`).
    private var secondary: CardActions.Decision {
        CardActions.decision(ask.card, todo: todo, tray: deferrable, options: true)
    }
    private var state: DecisionAnswers.State? { answers.state(todo: todo.id, ask: ask, group: group) }
    /// The round, as the answers and the typed answer keep it.
    private var roundKey: String { DecisionAnswers.key(todo: todo.id, ask: ask, group: group) }
    /// Where the typed answer goes; nil: nowhere from here, and Other… opens the task as it did.
    private var replyTarget: DecisionReplies.Target? { TodoStore.shared.replyTarget(todo: todo, round: ask.askedAt) }
    private var armed: Int? { answers.armedOption(todo: todo.id, ask: ask, group: group) }
    /// Complete Directly's request for this round, or what it came to.
    private var completion: BriefActions.Outcome? { actions.outcome(accepting: todo.id, askedAt: ask.askedAt, group: group) }
    /// A request of this round is out, an answer's or Complete Directly's: every control of the row waits for it, so
    /// nothing is sent twice and an option cannot race the completion.
    var busy: Bool {
        if case .busy? = state { return true }
        return completion == .busy
    }
    /// A fixed answer went back to Persona (from this phone, or the hub says so): the decision may still wait, and the
    /// row keeps its controls.
    var sentBack: Bool { state == .sentBack || ask.response != nil }
    /// The answer this round kept though its Agent's computer refused it: just now, or as the hub lists the round (#25490).
    private var keptChoice: String? { state?.kept ?? ask.keptAnswer }

    var body: some View {
        // Completed directly: the task is done, and the row goes as `BriefAcceptRow` does.
        if completion != .completed {
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                if showsTitle {
                    Text(todo.title)
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                }
                // Keyed by round (`ask.askedAt`) so reusing a row on the same `todo.id` recreates
                // `@State` (`expanded`, `cuts`) and every `ClampMeasure` even when a new round has
                // the exact same measured height as the previous one.
                // a kept answer (refused, or the round listed blocked) takes only itself again: no options to read as choices
                DecisionRowTextBody(ask: ask, options: keptChoice == nil ? options : [])
                    .id(ask.askedAt)
                TodoCardLinks(links: ask.links, legacy: ask.link)
                // Held for the briefing (#5803): nothing was pushed for it, which is why it did not ring.
                if ask.isForBriefing, state?.ended != true { BriefHeldMark(id: todo.id) }
                footer.padding(.top, Theme.Space.xs)
                if secondOpinionEnabled, state?.ended != true {
                    if showSecondOpinion {
                        SecondOpinionPanel(
                            target: .decision(todo: todo, ask: ask),
                            group: group,
                            manager: AppModel.shared.itemManager(todo.manager),
                            autoRun: true
                        ) {
                            withAnimation(Theme.Motion.standard) { showSecondOpinion = false }
                        }
                    } else {
                        Button {
                            Haptics.tap()
                            withAnimation(Theme.Motion.standard) { showSecondOpinion = true }
                        } label: {
                            Label("Second opinion", systemImage: Theme.Icon.reviewChanges)
                                .font(Theme.Font.captionStrong)
                                .foregroundStyle(Theme.accent)
                        }
                        .buttonStyle(.plain)
                        .disabled(busy)
                        .accessibilityIdentifier("decision.second-opinion.\(todo.id)")
                    }
                }
                // A go-ahead the owner gave three times carries a suggested rule (#5802), under the row as on
                // `BriefAcceptRow`.
                RuleSuggestionLine(suggestion: ask.suggestion, card: .todo(todo.id, round: ask.askedAt), group: group)
            }
            .padding(.vertical, Theme.Space.xs)
            .onChange(of: todo.id) { _, _ in showSecondOpinion = false; executionModes = [:] }
            .onChange(of: ask.askedAt) { _, _ in showSecondOpinion = false; executionModes = [:] }
            .accessibilityElement(children: .contain)
        }
    }

    // MARK: Answers

    @ViewBuilder private var footer: some View {
        switch state {
        case .answered(let text)?:
            outcome(text)
        case .alreadyHandled?:
            outcome(String(localized: "Already handled"))
        case .chosen(let text)?:
            // V1: held on this device, then sent; Undo while it is held.
            AskChosenLine(text: text, undo: answers.canUndo(todo: todo.id, round: ask.askedAt, group: group)
                ? { _ = answers.undo(todo: todo.id, round: ask.askedAt, group: group) } : nil)
                .accessibilityIdentifier("decision.chosen.\(todo.id)")
        case .elsewhere?:
            AskChosenLine(text: String(localized: "Answered elsewhere [To-dos Answers]"), elsewhere: true)
                .accessibilityIdentifier("decision.elsewhere.\(todo.id)")
        case .unsure?:
            AskChosenLine(text: String(localized: "Not sure your answer went through [To-dos Answers]"), elsewhere: true)
                .accessibilityIdentifier("decision.unsure.\(todo.id)")
        case .onItsWay?:
            // Recorded on the hub, not yet with the Agent (#25289): never said as answered, nor as failed.
            AskChosenLine(text: String(localized: "Choice recorded. Delivering it to the Agent… [To-dos Answers]"))
                .accessibilityIdentifier("decision.on-its-way.\(todo.id)")
        case .recorded?:
            AskChosenLine(text: String(localized: "Recorded. It couldn't reach the Agent, so the supervisor will pass it on [To-dos Answers]"))
                .accessibilityIdentifier("decision.recorded.\(todo.id)")
        case .notReached(let option)?:
            kept(option)
        case .busy?, .sentBack?, nil:
            if let option = ask.keptAnswer {
                kept(option)
            } else {
                answerable
            }
        }
    }

    /// A blocked round (#25490): the answer it kept, said as recorded and not delivered, and the one thing it takes, that
    /// answer again (#25534); the terminal that holds it where the hub knows it; Later and Don't handle in its ⋯ where
    /// the row has them (Don't handle there hands the kept answer to the supervisor). No options, no other answers.
    private func kept(_ option: String) -> some View {
        let sending = state == .busy(answer: "resend")
        let secondary = secondary
        return VStack(alignment: .leading, spacing: Theme.Space.xs) {
            Text("Recorded “\(option)”, but it didn't reach the Agent [To-dos Answers]")
                .font(Theme.Font.caption)
                .foregroundStyle(Theme.cautionText)
                .lineLimit(3)
                .fixedSize(horizontal: false, vertical: true)
                .accessibilityIdentifier("decision.kept.\(todo.id)")
            HStack(spacing: Theme.Space.s) {
                Button {
                    Task { await answers.sendAgain(option, of: ask, todo: todo.id, group: group, manager: todo.manager) }
                } label: {
                    Label("Send again [To-dos Answers]", systemImage: Theme.Icon.send).lineLimit(1).buttonLabelHeight()
                        .opacity(sending ? 0 : 1)
                        .overlay { if sending { ProgressView().controlSize(.small) } }
                }
                .font(Theme.Font.captionStrong)
                .themedButton(prominent: true)
                .fixedSize()
                .disabled(busy)
                .accessibilityLabel(String(localized: "Send \(option) again for \(todo.title)"))
                .accessibilityIdentifier("decision.send-again.\(todo.id)")
                if let terminal = ask.resumeTerminal {
                    Button {
                        AppModel.shared.terminalAsk = SessionKey(group: group, machineID: terminal.machineID, sessionID: terminal.sessionID)
                    } label: {
                        Text("Open terminal").lineLimit(1).buttonLabelHeight()
                    }
                    .font(Theme.Font.captionStrong)
                    .themedButton()
                    .fixedSize()
                    .accessibilityIdentifier("decision.open-terminal.\(todo.id)")
                }
                if secondary.later != nil || secondary.dismiss != nil {
                    Menu {
                        Section(String(localized: "Put It Aside")) { asideItems(secondary) }
                    } label: {
                        Text(verbatim: " ").lineLimit(1).buttonLabelHeight()
                            .scaledFrame(width: Theme.Size.icon)
                            .overlay { ThemedIcon(Theme.Icon.more) }
                    }
                    .font(Theme.Font.captionStrong)
                    .themedButton()
                    .fixedSize()
                    .disabled(busy)
                    .accessibilityLabel("More answers")
                    .accessibilityIdentifier("decision.more.\(todo.id)")
                }
            }
        }
    }

    /// The options, Other… and ⋯ of a round that waits for an answer.
    @ViewBuilder private var answerable: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            // A fixed answer was given ("Tell Me the Background First"): the decision still waits, and can still
            // be answered here.
            if sentBack {
                // A line of words, not a button: it wraps at the large text sizes rather than losing its end.
                Text("Sent back to Persona")
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .lineLimit(2)
                    .fixedSize(horizontal: false, vertical: true)
                    .accessibilityIdentifier("decision.sent-back.\(todo.id)")
            }
            let offerIndices = options.indices.filter { options[$0].executionPermission != nil }
            if !offerIndices.isEmpty {
                ForEach(offerIndices, id: \.self) { index in
                    if let choice = executionChoice(for: options[index], index: index) {
                        ExecutionPermissionBox(
                            choice: choice,
                            optionLabel: offerIndices.count > 1 ? options[index].label : nil,
                            leadsTo: nil,
                            disabled: busy,
                            onSelectMode: { mode in executionModes[index] = mode }
                        )
                    }
                }
            }
            ViewThatFits(in: .horizontal) {
                ForEach(Array(stride(from: options.count, to: 1, by: -1)), id: \.self) { shown in
                    HStack(spacing: Theme.Space.s) { controls(shown: shown) }
                        .fixedSize(horizontal: true, vertical: false)
                }
                // Alone and still wider than the row, the option gives way and cuts its label; it never wraps,
                // and "Other…" and ⋯ keep theirs.
                HStack(spacing: Theme.Space.s) { controls(shown: 1) }
            }
            // Other…'s field, in the card (#24485): open, or holding words or what became of them.
            if secondary.writeOther != nil, let target = replyTarget, replies.shows(roundKey) {
                DecisionReplyField(key: roundKey, todo: todo, ask: ask, target: target, disabled: busy, replies: replies)
            }
        }
    }

    /// What the answer came to, in the buttons' place.
    private func outcome(_ text: String) -> some View {
        Text(text)
            .font(Theme.Font.captionMedium)
            .foregroundStyle(.secondary)
            .lineLimit(2)
            .fixedSize(horizontal: false, vertical: true)
            .accessibilityIdentifier("decision.outcome.\(todo.id)")
    }

    /// The options drawn as buttons when `shown` fit: the first ones, and always the armed one, so that the "Confirm: …"
    /// a first tap made (a longer label) never moves into the ⋯ menu; it takes the last place instead.
    func buttonIndices(shown: Int) -> [Int] {
        let count = min(max(shown, 1), options.count)
        guard count > 0 else { return [] }
        var indices = Array(0..<count)
        if let armed, options.indices.contains(armed), !indices.contains(armed) { indices[count - 1] = armed }
        return indices
    }

    /// The options as buttons (`buttonIndices`), "Other…", and the menu with the rest; each a finger's height
    /// (`buttonLabelHeight`), as `BriefAcceptRow`'s buttons and Later / Don't handle beside them are.
    @ViewBuilder private func controls(shown: Int) -> some View {
        let indices = buttonIndices(shown: shown)
        let secondary = secondary
        ForEach(indices, id: \.self) { index in
            optionButton(options[index], index: index)
        }
        // Other…: a field in the card where the answer can go from here (#24485), else the task, as before. Gone while
        // its field shows.
        if secondary.writeOther != nil, !(replyTarget != nil && replies.shows(roundKey)) {
            let inCard = replyTarget != nil
            Button {
                if inCard {
                    Haptics.tap()
                    withAnimation(Theme.Motion.standard) { replies.open(roundKey) }
                } else if let open {
                    open()
                } else {
                    TasksStore.shared.detailTask = todo.id
                }
            } label: {
                Text("Other…").lineLimit(1).buttonLabelHeight()
            }
            .font(Theme.Font.captionStrong)
            .themedButton()
            .fixedSize()
            .disabled(busy)
            .accessibilityLabel(inCard ? String(localized: "Answer \(todo.title) in your own words")
                                       : String(localized: "Open \(todo.title) to answer another way"))
            .accessibilityIdentifier("decision.other.\(todo.id)")
        }
        if Self.hasMenu(secondary, options: options.count, shown: indices.count, responses: !ask.fixedResponses.isEmpty)
            || completion == .busy
            || secondOpinionEnabled {
            more(secondary, without: indices)
        }
    }

    /// Whether the ⋯ has anything in it: something put aside, another way to answer, or an option with no button.
    static func hasMenu(_ secondary: CardActions.Decision, options: Int, shown: Int, responses: Bool) -> Bool {
        secondary.later != nil || secondary.dismiss != nil || secondary.askInMain != nil || responses || shown < options
    }

    private func more(_ secondary: CardActions.Decision, without indices: [Int]) -> some View {
        Menu {
            menuItems(secondary, without: indices)
        } label: {
            // An icon-only themed button takes its glyph's size (docs/lessons/ios.md): a line of the buttons' own
            // text gives it their height, and the icon token its width. While Complete Directly is out it spins.
            Text(verbatim: " ").lineLimit(1).buttonLabelHeight()
                .scaledFrame(width: Theme.Size.icon)
                .overlay {
                    if completion == .busy { ProgressView().controlSize(.small) } else { ThemedIcon(Theme.Icon.more) }
                }
        }
        .font(Theme.Font.captionStrong)
        .themedButton()
        .fixedSize()
        .disabled(busy)
        .accessibilityLabel("More answers")
        .accessibilityIdentifier("decision.more.\(todo.id)")
    }

    private func label(_ option: TodoAsk.Option, index: Int) -> String {
        armed == index ? String(localized: "Confirm: \(option.label)") : option.label
    }

    private func optionButton(_ option: TodoAsk.Option, index: Int) -> some View {
        let sending = state == .busy(answer: "option:\(index)")
        let choice = executionChoice(for: option, index: index)
        return Button {
            Task {
                await answers.choose(index, of: ask, todo: todo.id, group: group, manager: todo.manager,
                                     executionMode: choice?.mode, executionRevision: choice?.offer.revision)
            }
        } label: {
            // Its own height kept: a minimum-height frame alone gives way to a short proposal (the one column at the
            // accessibility sizes) and the words spill out of the capsule; Other… and ⋯ are fixed whole.
            Text(label(option, index: index)).lineLimit(1).buttonLabelHeight().fixedSize(horizontal: false, vertical: true)
                .opacity(sending ? 0 : 1)
                .overlay { if sending { ProgressView().controlSize(.small) } }
        }
        .font(Theme.Font.captionStrong)
        .themedButton(prominent: index == 0)
        .disabled(busy || choice?.blocked == true)
        .accessibilityLabel(index == 0 ? String(localized: "Choose \(option.label), the recommended option, for \(todo.title)")
                                       : String(localized: "Choose \(option.label) for \(todo.title)"))
        .accessibilityValue(armed == index ? String(localized: "Tap again to confirm") : "")
        .accessibilityIdentifier(armed == index ? "decision.option.\(index).armed" : "decision.option.\(index)")
    }

    /// **Put It Aside** where the row has Later or Don't handle (the Needs You tray), then **Answer Another Way** (titled
    /// only after the first): Ask in Main Chat, the fixed answers, each with what it does, and the options that have no
    /// button, each with what it leads to (the web's order, #23314).
    @ViewBuilder private func menuItems(_ secondary: CardActions.Decision, without shown: [Int]) -> some View {
        let aside = secondary.later != nil || secondary.dismiss != nil
        if aside {
            Section(String(localized: "Put It Aside")) { asideItems(secondary) }
        }
        if aside {
            Section(String(localized: "Answer Another Way")) { anotherWay(secondary, without: shown) }
        } else {
            anotherWay(secondary, without: shown)
        }
        if secondOpinionEnabled {
            Section {
                Button {
                    withAnimation(Theme.Motion.standard) { showSecondOpinion.toggle() }
                } label: {
                    Label(showSecondOpinion ? String(localized: "Hide") : String(localized: "Second opinion"),
                          systemImage: showSecondOpinion ? Theme.Icon.close : Theme.Icon.reviewChanges)
                }
            }
        }
    }

    /// Later and Don't handle where the row has them. On a blocked round Don't handle hands the kept answer to the
    /// supervisor (the asks route's decline, #25534), which no Undo takes back.
    @ViewBuilder private func asideItems(_ secondary: CardActions.Decision) -> some View {
        // each with what it does, as the web's ⋯ says it
        if secondary.later != nil {
            Button {
                withAnimation(Theme.Motion.state) { TasksStore.shared.laterDecision(todo) }
            } label: {
                Text("Later [Task Views 9d2ca2]")
                Text("Hide it here for now; nothing is sent [Decision Menu]")
            }
            .disabled(TasksStore.shared.busyDecisions.contains(todo.id))
        }
        if let dismiss = secondary.dismiss {
            Button {
                Task { await TasksStore.shared.dismissDecision(todo) }
            } label: {
                Text("Do not handle [Task Draft]")
                if let kept = keptChoice {
                    Text("The supervisor passes on “\(kept)” instead; this can't be undone [Decision Menu]")
                } else {
                    Text("Keep the task open and choose nothing; you can undo it [Decision Menu]")
                }
            }
            .disabled(dismiss.disabled || TasksStore.shared.busyDecisions.contains(todo.id))
        }
    }

    @ViewBuilder private func anotherWay(_ secondary: CardActions.Decision, without shown: [Int]) -> some View {
        if secondary.askInMain != nil {
            Button {
                if AskAboutDecision.open(todo, ask: ask) { openedChat?() }
            } label: {
                Text("Ask in Main Chat")
                Text("Talk it over with Persona in the main chat first")
            }
        }
        ForEach(ask.fixedResponses, id: \.self) { response in
            Button {
                Task { await answers.respond(response, to: ask, todo: todo.id, group: group, manager: todo.manager) }
            } label: {
                Text(Self.title(response))
                Text(Self.detail(response))
            }
        }
        ForEach(options.indices.filter { !shown.contains($0) }, id: \.self) { index in
            let option = options[index]
            let choice = executionChoice(for: option, index: index)
            Button {
                Task {
                    await answers.choose(index, of: ask, todo: todo.id, group: group, manager: todo.manager,
                                         executionMode: choice?.mode, executionRevision: choice?.offer.revision)
                }
            } label: {
                Text(label(option, index: index))
                if let leadsTo = option.leadsTo, !leadsTo.isEmpty { Text(leadsTo) }
            }
            .disabled(busy || choice?.blocked == true)
        }
    }

    static func title(_ response: TodoAsk.Response) -> String {
        switch response {
        case .decideYourself: String(localized: "You Decide")
        case .notWhatIAsked: String(localized: "This Isn't What I Asked For")
        case .explainFirst: String(localized: "Tell Me the Background First")
        }
    }

    static func detail(_ response: TodoAsk.Response) -> String {
        switch response {
        case .decideYourself: String(localized: "Persona decides and records what it assumed.")
        case .notWhatIAsked: String(localized: "The work pauses until Persona checks it against your request.")
        case .explainFirst: String(localized: "Persona asks again with what this is and why.")
        }
    }
}

/// Ask in Main Chat on a task decision (#24224; the web's `useAskAboutDecision`, #14880): the decision as context in
/// the main chat's composer (its question, its options with what each leads to, the recommendation, and a word to
/// Persona to talk it over and leave the decision open), then the main chat with its keyboard up. Nothing is sent.
@MainActor enum AskAboutDecision {
    /// False when there is no main chat to open (the hub has not set one up yet), said in a toast.
    @discardableResult
    static func open(_ todo: TodoItem, ask: TodoAsk, model: AppModel = .shared) -> Bool {
        guard let main = model.assistantMain else {
            model.toast = Toast(String(localized: "Persona's main chat isn't set up yet"), style: .error)
            return false
        }
        let ref = context(todo, ask: ask)
        var refs = model.composerContexts[main] ?? []
        // Asked twice, the decision is over the box once.
        if !refs.contains(where: { $0.url == ref.url && $0.text == ref.text }) { refs.append(ref) }
        model.composerContexts[main] = refs
        Haptics.tap()
        model.openAssistantConversation(main)
        model.composerFocus = main
        return true
    }

    /// The decision as the composer's context block: it opens the to-do (`persona://task/`), as the @ menu's to-do does.
    nonisolated static func context(_ todo: TodoItem, ask: TodoAsk) -> ContextRef {
        let options = ask.decisionOptions
        let lines = options.map { o in o.leadsTo.map { $0.isEmpty ? "- \(o.label)" : "- \(o.label): \($0)" } ?? "- \(o.label)" }
        let recommended = [ask.recommend, options.first?.label].compactMap { $0 }.first { !$0.isEmpty }
        let text = ([ask.questionLine, ""] + lines
            + (recommended.map { ["", String(localized: "Recommended: \($0)")] } ?? [])
            + ["", String(localized: "The owner is asking about this pending decision. Explain the background or consequences and leave it open until the owner explicitly decides in a separate message or on the card.")])
            .joined(separator: "\n")
        return ContextRef(kind: "context", title: String(localized: "To-do · \(todo.title)"), url: "persona://task/\(todo.id)", text: text)
    }
}

/// "Taken by default at 17:30 · If it waits: …" for each round, worked out once (docs/apple/performance.md P4): the
/// date parsing and formatting stay out of the `body` of a row the tray and the board redraw on every
/// push. Kept by round and day (the line names the date on another day); a handful of rounds are open at a time.
@MainActor enum DecisionWaitingLines {
    private struct Key: Hashable {
        var asked: String
        var deadline: String?
        var defaultAction: String?
        var cost: String?
        var day: Date
    }

    private struct Line { var text: String? }
    private static var lines: [Key: Line] = [:]

    static func line(for ask: TodoAsk, now: Date = .now, calendar: Calendar = .current) -> String? {
        let key = Key(asked: ask.askedAt, deadline: ask.deadline, defaultAction: ask.defaultAction, cost: ask.costOfWaiting,
                      day: calendar.startOfDay(for: now))
        if let hit = lines[key] { return hit.text }
        let text = ask.waitingLine(now: now, calendar: calendar)
        if lines.count >= 64 { lines.removeAll() }
        lines[key] = Line(text: text)
        return text
    }
}

/// Expandable text body of `DecisionRow` (question, background, option labels/leadsTo, waiting line, and toggle).
/// Isolated as its own view so `.id(ask.askedAt)` resets both `@State` and every `ClampMeasure` on a new round.
private struct DecisionRowTextBody: View {
    var ask: TodoAsk
    var options: [TodoAsk.Option]
    @State private var expanded = false
    /// Clamped field ids whose natural height exceeds their collapsed line limit at the current width and Dynamic Type size.
    @State private var cuts: Set<Int> = []

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            Text(ask.questionLine)
                .font(Theme.Font.secondaryMedium)
                .lineLimit(expanded ? nil : 5)
                .frame(maxWidth: .infinity, alignment: .leading)
                .fixedSize(horizontal: false, vertical: true)
                .background { ClampMeasure(text: AttributedString(ask.questionLine), lines: 5, font: Theme.Font.secondaryMedium, id: 0, cuts: $cuts) }
                .textSelection(.enabled)
                .accessibilityIdentifier("decision.question")
            if let background = ask.background, !background.isEmpty {
                Text(background)
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .lineLimit(expanded ? nil : 2)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .fixedSize(horizontal: false, vertical: true)
                    .background { ClampMeasure(text: AttributedString(background), lines: 2, font: Theme.Font.caption, id: 1, cuts: $cuts) }
                    .accessibilityIdentifier("decision.background")
            }
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                ForEach(Array(options.enumerated()), id: \.offset) { index, option in
                    leads(option, index: index, recommended: index == 0)
                }
            }
            .padding(.top, Theme.Space.xxs)
            if let waits = DecisionWaitingLines.line(for: ask) {
                Text(waits)
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .lineLimit(expanded ? nil : 3)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .fixedSize(horizontal: false, vertical: true)
                    .background { ClampMeasure(text: AttributedString(waits), lines: 3, font: Theme.Font.caption, id: 2, cuts: $cuts) }
                    .accessibilityIdentifier("decision.default")
            }
            if !cuts.isEmpty || expanded {
                // The shared Full Text fold (3.10.1 `.full`, #23900): decision.expand / decision.collapse.
                FoldToggle(open: expanded, prefix: "decision") { expanded.toggle() }
            }
        }
    }

    /// An option and what choosing it leads to, the recommended one marked.
    private func leads(_ option: TodoAsk.Option, index: Int, recommended: Bool) -> some View {
        let labelId = 10 + index * 2
        let leadsId = labelId + 1
        return VStack(alignment: .leading, spacing: Theme.Space.flush) {
            // The tag beside the label while both fit on its line, under it when not: beside a long label or at the
            // large text sizes the tag kept its width and squeezed the label to a character a line.
            ViewThatFits(in: .horizontal) {
                HStack(alignment: .firstTextBaseline, spacing: Theme.Space.sm) {
                    optionLabel(option, clampId: labelId)
                    if recommended { RecommendedTag() }
                }
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    optionLabel(option, clampId: labelId)
                    if recommended { RecommendedTag() }
                }
            }
            if let leadsTo = option.leadsTo, !leadsTo.isEmpty {
                Text(leadsTo)
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .lineLimit(expanded ? nil : 2)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .fixedSize(horizontal: false, vertical: true)
                    .background { ClampMeasure(text: AttributedString(leadsTo), lines: 2, font: Theme.Font.caption, id: leadsId, cuts: $cuts) }
            }
        }
        .accessibilityElement(children: .combine)
    }

    private func optionLabel(_ option: TodoAsk.Option, clampId: Int) -> some View {
        Text(option.label)
            .font(Theme.Font.captionStrong)
            .lineLimit(expanded ? nil : 2)
            .fixedSize(horizontal: false, vertical: true)
            .background { ClampMeasure(text: AttributedString(option.label), lines: 2, font: Theme.Font.captionStrong, id: clampId, cuts: $cuts) }
    }
}
