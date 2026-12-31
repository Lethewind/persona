import Foundation
import Testing
import PersonaWire
@testable import Persona

/// What the app does while a bot is blocked on its computer (#50237): it reads and sends nothing, keeps what the user wrote,
/// and after the block sends nothing by itself. Against a `FakeHub`, with made-up names.
@MainActor
@Suite(.serialized)
struct BotBlockedAppTests {
    private let folder = FileManager.default.temporaryDirectory.appending(path: "bot-blocked-\(UUID().uuidString)")
    private let key = SessionKey(machineID: "m", sessionID: "blocked-\(UUID().uuidString)")
    private var messages: String { "/api/v1/sessions/m/\(key.sessionID)/messages" }

    private func model(_ hub: FakeHub) throws -> AppModel {
        let model = AppModel(stateFolder: folder)
        model.forgetRestoredForTests()
        model.apiForTests = hub.client
        model.linksUpForTests = true
        model.landCompleteSessionList([try session()], group: "")
        return model
    }

    private func session() throws -> Session {
        let json = #"{"machine_id":"m","session_id":"\#(key.sessionID)","title":"Private plan","cwd":"/tmp/p","status":"idle","last_text":"the last words","bot":{"id":"b-1","name":"Helper"}}"#
        return try JSON.decoder.decode(Session.self, from: Data(json.utf8))
    }

    private func bot(_ model: AppModel, blocked: Bool) throws {
        let json = #"{"id":"bot_orca-example:one","source":"bot_orca-example","provider":"bot","sessionKey":"one","title":"Helper","canSend":false,"unreadCount":0,"rankTimeMs":1,"#
            + #""bot":{"botId":"b-1","machineId":"m","status":"idle""# + (blocked ? #","blocked":true"# : "") + "}}"
        let row = try JSON.decoder.decode(PersonalAgentSession.self, from: Data(json.utf8))
        model.botBlocks.hear([BotWord(row, group: "")], group: "", asked: model.botBlocks.ask())
    }

    private func card() -> Interaction {
        var card = Interaction(id: "ix_1", machineID: "m", sessionID: key.sessionID, kind: .question,
                               questions: [Question(question: "Which color?", header: nil, multiSelect: false, options: [QuestionOption(label: "Blue")])])
        card.bot = SessionBot(id: "b-1", name: "Helper")
        return card
    }

    private func waiting(_ text: String, dispatched: Bool) -> PendingMessage {
        var message = PendingMessage(text: text, images: [])
        message.state = .waiting
        message.dispatched = dispatched
        return message
    }

    private static func refusal() -> APIError {
        APIError(status: 403, message: "", fields: ["code": BotBlocked.code, "delivered": "none"])
    }

    private func flushed(_ model: AppModel) async throws {
        model.flushOutbox()
        for _ in 0 ..< 300 where !model.flushingOutbox.isEmpty { try await Task.sleep(for: .milliseconds(10)) }
        try #require(model.flushingOutbox.isEmpty, "the pass did not end within 3 s")
    }

    @Test func whatWaitedIsNotSentDuringTheBlockNorAfterIt() async throws {
        let hub = FakeHub()
        hub.on("POST", messages, json: #"{"ok":true}"#)
        hub.on("GET", "/api/v1/interactions", json: #"{"interactions":[]}"#)
        let model = try model(hub)
        let new = waiting("Book the table", dispatched: false), tried = waiting("And ask about parking", dispatched: true)
        model.chat(key).pending = [new, tried]

        try bot(model, blocked: true)
        try await flushed(model)
        var pending = model.chat(key).pending
        #expect(pending.map(\.state) == [.failed, .failed])
        #expect(pending.map(\.id) == [new.id, tried.id])
        #expect(pending.map(\.mayHaveArrived) == [nil, true])
        #expect(!model.sendNow(key, text: "Another one"))
        #expect(model.unsentWords(key).map(\.state) == [.unsent, .unknown])

        try bot(model, blocked: false)
        #expect(!model.botBlocks.shuts(chat: key)) // the hub's list still has it
        try await flushed(model)
        pending = model.chat(key).pending
        #expect(pending.map(\.state) == [.failed, .failed])
        #expect(hub.sent("POST", messages).isEmpty)
    }

    @Test func aRefusedSendEndsAndAnEarlierUnknownOneStaysUnknown() async throws {
        let hub = FakeHub()
        var tries = 0
        hub.on("POST", messages) { _ in
            tries += 1
            if tries == 1 { throw URLError(.timedOut) }
            throw Self.refusal()
        }
        let model = try model(hub)
        let message = waiting("Book the table", dispatched: false)
        model.chat(key).pending = [message]
        try await flushed(model) // no answer: it waits
        #expect(model.chat(key).pending.first?.state == .waiting)
        try await flushed(model) // and is refused: nothing is known of the first
        let left = try #require(model.chat(key).pending.first)
        #expect(left.state == .failed && left.mayHaveArrived == true && left.id == message.id)
        #expect(model.botBlocks.shuts(chat: key))
        try await flushed(model)
        #expect(tries == 2)
    }

    @Test func aFirstTryThatIsRefusedWasNotSent() async throws {
        let hub = FakeHub()
        hub.on("POST", messages) { _ in throw Self.refusal() }
        let model = try model(hub)
        model.chat(key).pending = [waiting("Book the table", dispatched: false)]
        try await flushed(model)
        let left = try #require(model.chat(key).pending.first)
        #expect(left.state == .failed && left.mayHaveArrived == nil && left.failure == BotBlocked.words)
    }

    @Test func aRefusedAnswerLeavesTheCardWaitingAndIsNotSentAgain() async throws {
        let hub = FakeHub(), path = "/api/v1/interactions/ix_1/resolve"
        hub.on("POST", path) { _ in throw Self.refusal() }
        let model = try model(hub)
        model.replaceInteractions("", [card()])
        await model.resolve(card(), Resolution(answers: ["Which color?": "Blue"]))
        let left = try #require(model.pendingInteractions.first)
        #expect(left.uid == "ix_1" && left.isWithheld && left.questions == nil)
        #expect(model.answerProgress("ix_1") == nil)
        #expect(!model.canActOnCard(left))
        await model.resolve(card(), Resolution(answers: ["Which color?": "Blue"]))
        #expect(hub.sent("POST", path).count == 1)
    }

    /// A hub that started again while the bot is blocked does not put its card up again. An answer that was out then, refused
    /// or lost, does not bring the card back over the list that has not got it, and nothing says it was answered.
    @Test(arguments: [true, false]) func aCardTheHubNoLongerHasDoesNotComeBack(refused: Bool) async throws {
        let hub = FakeHub()
        let model = try model(hub)
        hub.on("POST", "/api/v1/interactions/ix_1/resolve") { _ in
            model.replaceInteractions("", [], askedAt: .now) // the list after the restart
            throw refused ? Self.refusal() : APIError(status: 500, message: "x")
        }
        model.replaceInteractions("", [card()], askedAt: .now)
        await model.resolve(card(), Resolution(answers: ["Which color?": "Blue"]))
        #expect(model.pendingInteractions.isEmpty)
        #expect(model.delegatedAnswers.isEmpty)
        model.replaceInteractions("", [], askedAt: .now) // nor after the block
        #expect(model.pendingInteractions.isEmpty)
        model.replaceInteractions("", [card()], askedAt: .now) // the hub has it after all
        #expect(model.pendingInteractions.count == 1)
    }

    /// The Bots list of `hub`: another bot on the first page, the bot itself on the next, and both without a page size.
    private func bots(_ hub: FakeHub, blocked: Bool) {
        func row(_ id: String, bot: String, blocked: Bool = false) -> [String: Any] {
            var fields: [String: Any] = ["machineId": "m", "botId": bot, "status": "idle"]
            if blocked { fields["blocked"] = true }
            return ["id": id, "source": "bot_orca-example", "provider": "bot", "sessionKey": "one", "title": "Helper", "canSend": false, "unreadCount": 0, "rankTimeMs": 1, "bot": fields]
        }
        let other = row("bot_orca-example:other", bot: "b-2"), mine = row("bot_orca-example:one", bot: "b-1", blocked: blocked)
        hub.on("GET", "/api/v1/agents/sessions") { request in
            var answer: [String: Any] = ["sessions": [other, mine]]
            if request.query["limit"] != nil {
                let first = request.query["cursor"] == nil
                answer = ["sessions": [first ? other : mine], "remove": [], "has_more": first, "revision": "r", "total": 2]
                if first { answer["next_cursor"] = "next" }
            }
            return try JSONSerialization.data(withJSONObject: answer)
        }
    }

    /// The block is heard from the whole list, as a searched Bots page reads it, and a page from before it, scrolled to later,
    /// changes nothing: the draft stays, nothing goes out, and the card still counts and takes no answer.
    @Test func anOldPageOfTheBotsListLeavesTheBlockAsItIs() async throws {
        let hub = FakeHub(), all = SessionListQuery()
        hub.on("POST", messages, json: #"{"ok":true}"#)
        hub.on("GET", "/api/v1/interactions", json: #"{"interactions":[]}"#)
        let model = try model(hub), api = try #require(model.api(""))
        model.replaceInteractions("", [card()])
        model.setDraft("Ask about parking", for: key)
        model.chat(key).pending = [waiting("Book the table", dispatched: false)]
        bots(hub, blocked: false)
        let first = try await api.personalAgentListPage(all)
        #expect(!model.botBlocks.shuts(chat: key))

        bots(hub, blocked: true)
        _ = try await api.personalAgentListPage(SessionListQuery(legacy: true, text: "Helper"))
        func holds(_ when: String) throws {
            #expect(model.botBlocks.shuts(chat: key), "\(when)")
            #expect(model.pendingInteractions.map(\.isWithheld) == [true], "\(when)")
            #expect(model.answerBlock(try #require(model.pendingInteractions.first)) == .botBlocked, "\(when)")
            #expect(model.chat(key).pending.map(\.state) == [.failed] && model.drafts[key] == "Ask about parking", "\(when)")
        }
        try holds("heard")
        bots(hub, blocked: false) // as the hub froze the second page with the first
        _ = try await api.personalAgentListPage(all, cursor: try #require(first.nextCursor))
        try await flushed(model)
        try holds("after the old page")
        #expect(hub.sent("GET", "/api/v1/interactions").isEmpty) // which are read anew after a lift

        _ = try await api.personalAgentListPage(SessionListQuery(legacy: true))
        #expect(!model.botBlocks.shuts(chat: key)) // the hub's newer word, and its list still has the chat
        try await flushed(model)
        #expect(model.chat(key).pending.map(\.state) == [.failed] && model.drafts[key] == "Ask about parking")
        #expect(hub.sent("POST", messages).isEmpty)
    }

    @Test func aBlockedBotsCardsAndRowsSayNothingAndAreReadAnewAfterwards() async throws {
        let hub = FakeHub()
        let cards = try JSON.encoder.encode(["interactions": [card()]])
        hub.on("GET", "/api/v1/interactions") { _ in cards }
        let model = try model(hub)
        model.replaceInteractions("", [card()])
        try bot(model, blocked: true)
        #expect(model.latest(key)?.title == "Helper" && model.latest(key)?.lastText == nil)
        #expect(model.pendingInteractions.map(\.isWithheld) == [true])
        let shut = try #require(model.pendingInteractions.first)
        #expect(model.answerBlock(shut) == .botBlocked)
        model.handle(.sessions(machineID: "m", [try session()]), group: "") // told before the block reached the list
        model.applyPendingSessions()
        #expect(model.latest(key)?.lastText == nil)

        try bot(model, blocked: false)
        for _ in 0 ..< 200 where model.pendingInteractions.first?.isWithheld != false { try await Task.sleep(for: .milliseconds(10)) }
        #expect(model.pendingInteractions.first?.questions?.first?.question == "Which color?")
        model.handle(.sessions(machineID: "m", [try session()]), group: "")
        model.applyPendingSessions()
        #expect(model.latest(key)?.lastText == "the last words")
    }

    /// Neither an alert that comes late nor the Live Activity says what a blocked bot's card asks, and the card is still counted.
    @Test func noAlertAndNoLiveActivityTellsWhatAWithheldCardAsks() throws {
        let model = try model(FakeHub())
        let link = HubLink(group: "", config: ServerConfig(url: URL(string: "https://fake.invalid")!, token: "t"),
                           pins: PinsStore(deps: .init(api: { nil }, report: { _ in }, suffix: folder.lastPathComponent)))
        link.fleet = FleetState(phase: .needsYou, needsYou: 1, items: [
            .init(id: "m/\(key.sessionID)", title: "Private plan", kind: .question, detail: "Which color?", interaction: "ix_1"),
        ])
        model.links = [link]
        model.replaceInteractions("", [card()])
        #expect(model.withheldCards.isEmpty && model.presentation(of: key, urgent: true) == .system)
        #expect(model.mergedFleet().items.map(\.detail) == ["Which color?"])
        try bot(model, blocked: true)
        #expect(model.withheldCards == ["ix_1"] && model.pendingInteractions.count == 1)
        #expect(model.presentation(of: key, urgent: true) == .hidden)
        #expect(model.presentation(of: SessionKey(machineID: "m2", sessionID: key.sessionID), urgent: true) == .system)
        let shut = model.mergedFleet()
        #expect(shut.needsYou == 1 && shut.items.map(\.title) == ["Helper"] && shut.items.map(\.detail) == [BotBlocked.words])
        #expect(shut.items.first?.interaction == nil)
    }

    @Test func aBlockedChatIsNotSubscribedAndAnOpenOneIsLetGo() throws {
        let model = try model(FakeHub()), page = UUID()
        model.subscribe(key, by: page)
        #expect(model.isSubscribed(key))
        model.handle(.botBlocked(key), group: "")
        #expect(!model.isSubscribed(key))
        model.subscribe(key, by: page)
        #expect(!model.isSubscribed(key))
        model.handle(.sessions(machineID: "m", [try session()]), group: "")
        model.subscribe(key, by: page)
        #expect(model.isSubscribed(key))
    }

    // MARK: On a live socket

    /// The app connected to `hub` with the bot's chat in its list, and the page of the chat open.
    private func connected(_ hub: FakeHub, page: UUID) async throws -> (AppModel, SyncSocket) {
        let model = AppModel(stateFolder: folder), socket = SyncSocket()
        model.linkHooksForTests = (transport: try #require(hub.client.transport), socket: { socket })
        LiveConnection.makeLocal = nil
        model.connectOnly(.demo)
        try await until { socket.deliver != nil }
        socket.send(.object(["type": .string("hello"), "server_version": .string("test"), "resumed": .bool(false),
                             "features": .array(SyncHub.features.map { .string($0) })]))
        socket.send(sessions([.object(["machine_id": .string("m"), "session_id": .string(key.sessionID), "title": .string("Private plan"), "cwd": .string("/tmp/p"),
                                       "status": .string("idle"), "state": .string("idle"), "rev": .number(1),
                                       "bot": .object(["id": .string("b-1"), "name": .string("Helper"), "home": .bool(true)])])]))
        try await until { model.session(key) != nil && model.socket("")?.takesWrites == true }
        try #require(model.session(key) != nil)
        model.subscribe(key, by: page)
        return (model, socket)
    }

    private func sessions(_ rows: [JSONValue]) -> JSONValue {
        .object(["type": .string("sessions"), "machine_id": .string("m"), "sessions": .array(rows)])
    }

    private func finish(_ model: AppModel) {
        model.outboxRetry.values.forEach { $0.cancel() }
        for link in model.links { link.live.disconnect() }
    }

    private func until(_ done: () -> Bool) async throws {
        for _ in 0 ..< 400 where !done() { try await Task.sleep(for: .milliseconds(10)) }
    }

    /// The frame a failed backlog has always had, now with the hub's code. Any other error leaves the chat as it was.
    @Test func aSubscriptionRefusedForTheBlockShutsItsChat() async throws {
        let (model, socket) = try await connected(FakeHub(), page: UUID())
        defer { finish(model) }
        func frame(_ code: String) -> JSONValue {
            .object(["type": .string("error"), "machine_id": .string("m"), "session_id": .string(key.sessionID), "backlog": .bool(true), "incomplete": .bool(true),
                     "code": .string(code), "retryable": .bool(false), "delivered": .string("none"), "error": .string("x")])
        }
        model.setDraft("Book the table", for: key)
        socket.send(frame("forbidden"))
        socket.send(sessions([])) // seen once this has landed
        try await until { model.latest(key) == nil }
        #expect(!model.botBlocks.shuts(chat: key))
        socket.send(frame(BotBlocked.code))
        try await until { model.botBlocks.shuts(chat: key) }
        #expect(model.botBlocks.shuts(chat: key))
        #expect(!model.isSubscribed(key))
        #expect(model.unsentWords(key).map(\.text) == ["Book the table"])
    }

    /// A subscription that is open gets no frame: the chat leaves the list and the hub falls silent. The bot's row says why.
    @Test func anOpenPageThatFallsSilentIsShutByTheBotsRowAlone() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/agents/sessions", json: #"{"revision":"r1","sessions":[{"id":"bot_orca-example:one","source":"bot_orca-example","provider":"bot","sessionKey":"one","title":"Helper","#
            + #""canSend":false,"unreadCount":0,"rankTimeMs":1,"bot":{"botId":"b-1","machineId":"m","status":"idle","blocked":true}}]}"#)
        let (model, socket) = try await connected(hub, page: UUID())
        defer { finish(model) }
        socket.send(sessions([]))
        try await until { model.latest(key) == nil }
        #expect(!model.botBlocks.shuts(chat: key))
        let bot = try #require(model.botBlocks.bot(of: key, model.session(key))) // as the page follows it
        await BotDirectory().read(bot, api: try #require(model.api("")))
        #expect(model.botBlocks.shuts(chat: key))
        #expect(!model.isSubscribed(key))
    }

    /// The bot is registered by hand: all that comes is an `agents` event for a row no list has, which has a `bot` only while the
    /// block lasts.
    @Test func anEventForARowRegisteredByHandShutsTheOpenPageAndOpensItAgain() async throws {
        let hub = FakeHub(), path = "/api/v1/agents/sessions/bot_mine%3Aendpoint"
        func row(_ bot: String) -> String {
            #"{"session":{"id":"bot_mine:endpoint","source":"bot_mine","provider":"orca","sessionKey":"endpoint","title":"My helper","canSend":true,"unreadCount":0,"rankTimeMs":1"# + bot + "}}"
        }
        let (model, socket) = try await connected(hub, page: UUID())
        defer { finish(model) }
        let event = JSONValue.object(["type": .string("agents"), "session_ids": .array([.string("bot_mine:endpoint")])])
        model.setDraft("Book the table", for: key)
        hub.on("GET", path, json: row(#","bot":{"machineId":"m","botId":"b-1","status":"idle","blocked":true}"#))
        socket.send(event)
        try await until { model.botBlocks.shuts(chat: key) }
        #expect(model.botBlocks.shuts(chat: key) && !model.isSubscribed(key))
        #expect(model.unsentWords(key).map(\.text) == ["Book the table"])
        socket.send(sessions([]))
        try await until { model.latest(key) == nil }
        hub.on("GET", path, json: row(""))
        socket.send(event)
        try await until { model.botBlocks.bots.isEmpty }
        #expect(model.botBlocks.bots.isEmpty && model.botBlocks.shuts(chat: key)) // not listed yet
        model.handle(.sessions(machineID: "m", [try session()]), group: "")
        #expect(!model.botBlocks.shuts(chat: key))
        #expect(hub.sent("POST", messages).isEmpty)
    }

    /// The hub learned after all that a message arrived whose request had no answer: it goes, and is not sent again.
    @Test func aMessageTheHubHasAfterAllGoes() async throws {
        let hub = FakeHub(), tried = waiting("Book the table", dispatched: true), new = waiting("And ask about parking", dispatched: false)
        hub.on("GET", "/api/v1/ops/\(tried.id.uuidString.lowercased())", json: #"{"state":"unknown"}"#)
        hub.on("POST", messages, json: #"{"ok":true}"#)
        let (model, _) = try await connected(hub, page: UUID())
        defer { finish(model) }
        model.chat(key).pending = [tried, new]
        model.stopOutbox(key)
        try await until { !hub.sent("GET", "/api/v1/ops/\(tried.id.uuidString.lowercased())").isEmpty }
        #expect(model.chat(key).pending.map(\.id) == [tried.id, new.id]) // not known yet: it stays, uncertain
        #expect(model.chat(key).pending.first?.mayHaveArrived == true)
        try bot(model, blocked: true)
        hub.on("GET", "/api/v1/ops/\(tried.id.uuidString.lowercased())", json: #"{"state":"done"}"#)
        model.askAboutFailed() // as after each catch-up
        try await until { model.chat(key).pending.count == 1 }
        #expect(model.chat(key).pending.map(\.id) == [new.id])
        #expect(hub.sent("POST", messages).isEmpty)
    }

    /// Off the page: a 403 for a blocked bot is no lost pairing, and the words of a notification's Reply are kept.
    @Test func awayFromThePageItSaysOrcaAndKeepsTheWords() throws {
        #expect(IntentFailure.sentence(for: Self.refusal()) == BotBlocked.words)
        #expect(IntentFailure.sentence(for: APIError(status: 403, message: "")) != BotBlocked.words)
        let model = try model(FakeHub())
        model.keepAsDraft("Book the table", for: key)
        #expect(model.unsentWords(key).map(\.text) == ["Book the table"])
        model.keepAsDraft("And ask about parking", for: key)
        #expect(model.drafts[key] == "Book the table\nAnd ask about parking")
        #expect(NotificationActions.category(for: card().withheld()) == NotificationActions.inputCategory) // no buttons
        #expect(!NotificationActions.answerable("ix_1", action: NotificationActions.allow, among: [card().withheld()]))
    }

    @Test func aBlockedBotIsListedInBotsAlone() throws {
        var row = try session()
        row.bot = SessionBot(id: "b-1", name: "Helper", home: true)
        #expect(!BotHomeChats.omits(row, botsShown: true, listedChats: []))
        row.withhold()
        #expect(BotHomeChats.omits(row, botsShown: true, listedChats: []))
        #expect(!BotHomeChats.omits(row, botsShown: false, listedChats: []))
    }

    @Test func aRefusedSubscriptionIsReadByItsCode() throws {
        func event(_ code: String) -> ServerEvent? {
            ServerEvent.decode(Data(#"{"type":"error","machine_id":"m","session_id":"s","backlog":true,"incomplete":true,"code":"\#(code)","retryable":false,"delivered":"none","error":"x"}"#.utf8))
        }
        guard case .botBlocked(let key)? = event("bot_blocked")?.stamped("work") else { Issue.record("not read"); return }
        #expect(key == SessionKey(group: "work", machineID: "m", sessionID: "s"))
        guard case .error(let other, _, let code, _)? = event("forbidden") else { Issue.record("read as a block"); return }
        #expect(other == SessionKey(machineID: "m", sessionID: "s") && code == "forbidden") // an error as any other
    }
}
