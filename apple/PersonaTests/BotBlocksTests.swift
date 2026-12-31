import Foundation
import Testing
import PersonaWire
@testable import Persona

/// A bot whose folder is blocked on its computer is Orca's alone (#50237): the hub's `bot.blocked` and `bot_blocked` shut it,
/// nothing else does, and only the hub's newer word opens it. Every name and id here is made up.
@MainActor struct BotBlocksTests {
    /// Which account each group is, and which chats the hub's lists have.
    private final class World {
        var accounts = ["": "hub-a", "work": "hub-w"]
        var lists: Set<SessionKey> = []
    }

    private let folder: URL
    private let world = World()

    init() throws {
        folder = FileManager.default.temporaryDirectory.appendingPathComponent("bot-blocks-" + UUID().uuidString)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
    }

    private func store() -> BotBlocks {
        let blocks = BotBlocks(folder: folder)
        blocks.account = { [world] in world.accounts[$0] }
        blocks.listed = { [world] in world.lists.contains($0) }
        return blocks
    }

    private func chat(_ id: String, on machine: String = "m1", group: String = "") -> SessionKey {
        SessionKey(group: group, machineID: machine, sessionID: id)
    }

    private func bot(_ id: String = "b-1", on machine: String = "m1", group: String = "") throws -> BotAddress {
        try #require(BotAddress(group: group, machine: machine, bot: id))
    }

    /// A Bots row; `bot` are its fields beside the ones each has.
    private func row(_ id: String = "bot_orca-example:one", bot: [String: Any]) throws -> PersonalAgentSession {
        let fields = ["machineId": "m1", "status": "idle"].merging(bot) { _, given in given }
        let json: [String: Any] = ["id": id, "source": "bot_orca-example", "provider": "bot", "sessionKey": "one", "title": "Helper",
                                   "canSend": bot["blocked"] == nil, "unreadCount": 0, "rankTimeMs": 123_456, "bot": fields]
        return try JSON.decoder.decode(PersonalAgentSession.self, from: JSONSerialization.data(withJSONObject: json))
    }

    private func hear(_ rows: PersonalAgentSession..., by blocks: BotBlocks, group: String = "", asked: Int? = nil) {
        blocks.hear(rows.map { BotWord($0, group: group) }, group: group, asked: asked ?? blocks.ask())
    }

    private func session(_ id: String, bot: [String: Any]?, group: String = "", extra: [String: Any] = [:]) throws -> Session {
        var json: [String: Any] = ["machine_id": "m1", "session_id": id, "title": "Private plan", "cwd": "/w", "status": "idle"]
        if let bot { json["bot"] = bot }
        var row = try JSON.decoder.decode(Session.self, from: JSONSerialization.data(withJSONObject: json.merging(extra) { _, given in given }))
        if !group.isEmpty { row.group = group }
        return row
    }

    private func card(_ id: String, chat: String, blocked: Bool, bot: String = "b-1") throws -> Interaction {
        var json: [String: Any] = ["id": id, "machine_id": "m1", "session_id": chat, "kind": "question", "session_title": "Private plan",
                                   "tool_name": "Ask", "created_at": "2026-12-30T10:00:00.123456789Z", "bot": ["id": bot, "name": "Helper", "home": false]]
        if blocked {
            json["bot"] = ["id": bot, "name": "Helper", "home": false, "blocked": true]
            json["terminal_only"] = true
            json["answer_in"] = "orca"
        }
        return try JSON.decoder.decode(Interaction.self, from: JSONSerialization.data(withJSONObject: json))
    }

    // MARK: The signal

    @Test func aBlockedRowShutsTheBotOnItsComputerAndNoOther() async throws {
        let blocks = store()
        blocks.hear(sessions: [try session("side", bot: ["id": "b-1", "name": "Helper"])], group: "")
        hear(try row(bot: ["botId": "b-1", "sessionId": "home"]), try row("bot_orca-other:one", bot: ["botId": "b-1", "machineId": "m2", "sessionId": "far"]), by: blocks)
        #expect(blocks.subjects.isEmpty)

        hear(try row(bot: ["botId": "b-1", "blocked": true]), by: blocks)
        #expect(blocks.bots == [try bot()])
        for id in ["home", "side"] { #expect(blocks.shuts(chat: chat(id)), "\(id)") }
        #expect(blocks.shuts(row: "bot_orca-example:one", group: ""))
        // The same bot id on another computer, the same ids on another hub, and an ordinary chat there.
        #expect(!blocks.shuts(chat: chat("far", on: "m2")))
        #expect(!blocks.shuts(row: "bot_orca-other:one", group: ""))
        #expect(!blocks.shuts(chat: chat("home", group: "work")))
        #expect(!blocks.shuts(chat: chat("ordinary")))
    }

    @Test func nothingButTheFieldSaysABotIsBlocked() async throws {
        let blocks = store()
        let silent: [[String: Any]] = [
            ["botId": "b-1", "sessionId": "home"], // an older hub, whatever its rules are
            ["botId": "b-1"], ["botId": "b-1", "status": "unavailable"], ["botId": "b-1", "chatsAvailable": false, "waiting": []],
            ["botId": "b-1", "needsYou": 2, "waiting": [["id": "q", "terminalOnly": true]]],
            ["botId": "b-1", "blocked": false], ["botId": "b-1", "blocked": "yes"], ["botId": "b-1", "hidden": true],
        ]
        for fields in silent {
            hear(try row(bot: fields), by: blocks)
            #expect(blocks.subjects.isEmpty && blocks.bots.isEmpty, "\(fields)")
        }
        blocks.hear(sessions: [try session("home", bot: ["id": "b-1", "name": "Helper"])], group: "")
        blocks.hear(try card("ix", chat: "home", blocked: false))
        #expect(blocks.subjects.isEmpty)
    }

    @Test func aRowThatNamesNoBotStandsForItselfAlone() async throws {
        let blocks = store()
        hear(try row("hand:one", bot: ["blocked": true]), try row(bot: ["botId": "b-1", "sessionId": "home"]), by: blocks) // both are "Helper"
        #expect(blocks.shuts(row: "hand:one", group: ""))
        #expect(!blocks.shuts(row: "bot_orca-example:one", group: ""))
        #expect(!blocks.shuts(chat: chat("home")))
        #expect(blocks.bots.isEmpty)
        hear(try row("hand:one", bot: [:]), by: blocks)
        #expect(blocks.subjects.isEmpty)
    }

    private func helpers(_ blocks: BotBlocks, _ ids: String...) throws {
        blocks.hear(sessions: try ids.map { try session($0, bot: ["id": "b-1", "name": "Helper", "home": $0 == "home"]) }, group: "")
    }

    /// A side chat can work in a blocked folder of its own: its card, or the refusal of a request about it, is that chat's alone,
    /// though the card names the bot. A list asked for later opens it, and neither the bot's row nor any row the app had does.
    @Test(arguments: ["card", "refusal"]) func oneChatsWordIsThatChatsAlone(by way: String) async throws {
        let blocks = store()
        try helpers(blocks, "home", "side")
        let far = try session("side", bot: ["id": "b-1", "name": "Helper"], extra: ["machine_id": "m2"])
        blocks.hear(sessions: [far, try session("side", bot: ["id": "b-1", "name": "Helper"], group: "work")], group: "")
        world.lists = [chat("home"), chat("side")] // the app's list is as it was
        let before = blocks.ask(), told = Date.now
        if way == "card" { blocks.hear(try card("ix", chat: "side", blocked: true)) } else { blocks.refuse(.chat(chat("side"))) }
        func alone(_ blocks: BotBlocks, _ what: String) {
            #expect(blocks.subjects == [.chat(chat("side"))] && blocks.bots.isEmpty, "\(what)")
        }
        alone(blocks, "at once")
        #expect(try !blocks.shuts(card("ix2", chat: "home", blocked: false), toldAt: told))
        #expect(try blocks.shuts(card("ix3", chat: "side", blocked: false), toldAt: told)) // told before
        #expect(try !blocks.shuts(card("ix3", chat: "side", blocked: false), toldAt: .now)) // told since: the card ends by itself
        await CacheWrites.drain()
        let again = store()
        again.restore()
        alone(again, "the app started again")
        #expect(try again.shuts(card("ix3", chat: "side", blocked: false), toldAt: .distantPast)) // kept from the last run

        for blocks in [blocks, again] {
            hear(try row(bot: ["botId": "b-1", "sessionId": "side", "waiting": [["id": "ix", "sessionId": "side"]]]), by: blocks)
            alone(blocks, "the bot's row, which names it")
            blocks.know(sessions: [try session("side", bot: ["id": "b-1", "name": "Helper"])], group: "")
            alone(blocks, "a row the app had")
            blocks.hear(sessions: [], group: "")
            blocks.hear(sessions: [far], group: "")
            alone(blocks, "lists without it")
        }
        blocks.hear(sessions: [try session("side", bot: ["id": "b-1", "name": "Helper"])], group: "", asked: before)
        blocks.hear(chats: [chat("side")], of: try bot(), asked: before)
        alone(blocks, "answers asked for before")
        for blocks in [blocks, again] {
            try helpers(blocks, "side")
            #expect(blocks.subjects.isEmpty)
        }
        blocks.hear(try card("ix", chat: "side", blocked: true), askedAt: told) // a list of cards from the time of the block
        #expect(blocks.subjects.isEmpty)
    }

    /// A page after the first is as old as the first: the hub froze them together.
    @Test func aLaterPageOpensNothingThatWasShutSinceTheFirst() async throws {
        let blocks = store(), side = [try session("side", bot: ["id": "b-1", "name": "Helper"])]
        let old = blocks.ask(page: nil, of: .sessions(""))
        blocks.hear(page: [], next: "old-2", group: "", asked: old)
        blocks.refuse(.chat(chat("side")))
        for cursor in ["old-2", "unknown"] {
            blocks.hear(page: side, next: "old-3", group: "", asked: blocks.ask(page: cursor, of: .sessions("")))
            #expect(blocks.shuts(chat: chat("side")), "\(cursor)")
        }
        blocks.hear(page: side, next: nil, group: "", asked: blocks.ask(page: "old-3", of: .sessions("")))
        #expect(blocks.shuts(chat: chat("side")))
        blocks.hear(page: [], next: "new-2", group: "", asked: blocks.ask(page: nil, of: .sessions("")))
        #expect(blocks.shuts(chat: chat("side"))) // not on it, which says nothing
        blocks.hear(page: side, next: nil, group: "", asked: blocks.ask(page: "new-2", of: .sessions("")))
        #expect(!blocks.shuts(chat: chat("side")))
    }

    /// The bot, one of its chats by a card, another by a refusal, and a row that names no bot: each is shut and opened for itself,
    /// in any order.
    @Test func restrictionsOnTopOfEachOtherEndEachByItself() async throws {
        let own = "bot_orca-example:one", mine = "bot_mine:endpoint"
        let shut: [(BotBlocks) throws -> Void] = [
            { self.hear(try self.row(bot: ["botId": "b-1", "blocked": true]), by: $0) },
            { self.hear(try self.hand(["blocked": true]), by: $0) },
            { $0.hear(try self.card("ix", chat: "side", blocked: true)) },
            { $0.refuse(.chat(self.chat("home"))) },
        ]
        let lift: [(BotBlocks) throws -> Void] = [
            { self.hear(try self.row(bot: ["botId": "b-1", "sessionId": "home"]), by: $0) },
            { self.hear(try self.hand(), by: $0) },
            { try self.helpers($0, "side") },
            { try self.helpers($0, "home") },
        ]
        func expected(_ on: Set<Int>) -> Set<BotSubject> {
            var out: Set<BotSubject> = []
            if on.contains(0) { out.formUnion(["home", "side", "third"].map { .chat(chat($0)) } + [.row(own, group: "")]) }
            if on.contains(1) { out.insert(.row(mine, group: "")) }
            if on.contains(2) { out.insert(.chat(chat("side"))) }
            if on.contains(3) { out.insert(.chat(chat("home"))) }
            return out
        }
        func orders(_ left: [Int]) -> [[Int]] { left.isEmpty ? [[]] : left.flatMap { first in orders(left.filter { $0 != first }).map { [first] + $0 } } }
        world.lists = [chat("home"), chat("side"), chat("third")]
        let all = orders([0, 1, 2, 3])
        for (n, up) in all.enumerated() {
            for down in [all[n], all[(n * 7 + 5) % all.count]] {
                let blocks = store()
                try helpers(blocks, "home", "side", "third")
                var on: Set<Int> = []
                for i in up { try shut[i](blocks); on.insert(i); #expect(blocks.subjects == expected(on), "\(up) up to \(i)") }
                for i in down { try lift[i](blocks); on.remove(i); #expect(blocks.subjects == expected(on), "\(up), then \(down) to \(i)") }
                #expect(blocks.bots.isEmpty)
            }
        }
    }

    /// Two hubs, or the bot's twin on another computer of the same hub, have every id in common: what one says is its own, for each of
    /// the restrictions and their ends, also while the app does not know yet which account a hub is.
    @Test(arguments: [true, false]) func theSameIdsElsewhereAreAnothersBot(accountsKnown: Bool) async throws {
        if !accountsKnown { world.accounts = [:] }
        let blocks = store(), own = "bot_orca-example:one", mine = "bot_mine:endpoint"
        func say(_ on: Bool, _ group: String) throws {
            hear(try row(bot: ["botId": "b-1"].merging(on ? ["blocked": true] : ["sessionId": "home"]) { _, new in new }), try hand(on ? ["blocked": true, "botId": "b-1"] : nil), by: blocks, group: group)
            var card = try card("ix", chat: "side", blocked: on)
            card.group = group
            blocks.hear(card)
            if on { blocks.refuse(.chat(chat("home", group: group))) } else {
                blocks.hear(sessions: try ["home", "side"].map { try session($0, bot: ["id": "b-1", "name": "Helper"], group: group) }, group: group)
            }
        }
        func shut(_ group: String) -> [Bool] {
            ["home", "side"].map { blocks.shuts(chat: chat($0, group: group)) } + [own, mine].map { blocks.shuts(row: $0, group: group) }
        }
        let twin = try session("home", bot: ["id": "b-1", "name": "Helper"], extra: ["machine_id": "m2"])
        blocks.hear(sessions: [twin], group: "")
        for (first, second) in [("", "work"), ("work", "")] {
            try say(true, first)
            #expect(shut(first) == [true, true, true, true] && shut(second) == [false, false, false, false])
            try say(true, second)
            try say(false, first)
            #expect(shut(first) == [false, false, false, false] && shut(second) == [true, true, true, true])
            #expect(!blocks.shuts(chat: chat("home", on: "m2")) && !blocks.shuts(chat: chat("home", on: "m2", group: "work")))
            try say(false, second)
            #expect(blocks.subjects.isEmpty)
        }
        let slow = blocks.ask()
        hear(try hand(), by: blocks)
        hear(try hand(["blocked": true]), by: blocks, group: "work", asked: slow) // older than a word of the other hub's row, and still this one's last
        #expect(blocks.subjects == [.row(mine, group: "work")])
    }

    /// Whether the bot is blocked too, its own row says: it is read once for a chat that is shut, and not for what is said again.
    @Test(arguments: ["card", "refusal"]) func theBotsOwnRowIsReadOnceForAChat(shutBy way: String) async throws {
        for blocked in [true, false] {
            let blocks = store()
            try helpers(blocks, "home", "side")
            var reads = 0
            blocks.read = { _ in
                reads += 1
                if let row = try? self.row(bot: ["botId": "b-1"].merging(blocked ? ["blocked": true] : ["sessionId": "home"]) { _, new in new }) { self.hear(row, by: blocks) }
                return true
            }
            func say() throws { if way == "card" { blocks.hear(try card("ix", chat: "side", blocked: true)) } else { blocks.refuse(.chat(chat("side"))) } }
            for _ in 0 ..< 3 { try say() }
            #expect(!blocks.shuts(chat: chat("home")))
            await settle()
            try say()
            await settle()
            #expect(reads == 1)
            #expect(blocks.shuts(chat: chat("home")) == blocked && blocks.shuts(chat: chat("side")))
        }
    }

    /// A subscription that is open just falls silent when the bot is blocked: its page learns it from the bot's row, which it
    /// has to go on following once the chat has left the lists. That a chat is gone says nothing.
    @Test func anOpenPageStillKnowsItsBotOnceTheChatIsGone() async throws {
        let blocks = store()
        let row = try session("home", bot: ["id": "b-1", "name": "Helper", "home": true])
        blocks.hear(sessions: [row], group: "")
        #expect(blocks.bot(of: chat("home"), row) == (try bot()))
        blocks.hear(sessions: [], group: "") // the list without it
        #expect(!blocks.shuts(chat: chat("home")))
        #expect(blocks.bot(of: chat("home"), nil) == (try bot()))
        #expect(blocks.bot(of: chat("ordinary"), nil) == nil)
        var reads = 0
        blocks.readRow = { _, _ in reads += 1; return true }
        blocks.rowsChanged(["bot_orca-example:one"], group: "")
        blocks.rowsChanged(["bot_orca-example:one"], group: "work", open: [chat("home")])
        for _ in 0 ..< 20 { await Task.yield() }
        #expect(reads == 0) // nobody waits for a word on it
        blocks.rowsChanged(["bot_orca-example:one"], group: "", open: [chat("home"), chat("ordinary")])
        for _ in 0 ..< 20 { await Task.yield() }
        #expect(reads == 1)
        #expect(!blocks.shuts(chat: chat("home"))) // a read that says nothing of a block shuts nothing
        hear(try self.row(bot: ["botId": "b-1", "blocked": true]), by: blocks)
        #expect(blocks.shuts(chat: chat("home")))
    }

    /// The rows say it as their answer comes, whatever becomes of the counts read after them.
    @Test func aRowIsHeardThoughTheCountsFail() async throws {
        let blocks = store()
        blocks.hear(sessions: [try session("home", bot: ["id": "b-1", "name": "Helper"])], group: "")
        var api = APIClient(config: ServerConfig(url: URL(string: "http://127.0.0.1:9")!, token: "t"))
        api.bots = blocks
        api.transport = { request in
            if request.query["counts"] != nil || request.path != "/api/v1/agents/sessions" { throw APIError(status: 502, message: "x") }
            return Data(#"{"revision":"r1","hasMore":false,"sessions":[{"id":"bot_orca-example:one","source":"bot_orca-example","provider":"bot","sessionKey":"one","title":"Helper","canSend":false,"unreadCount":0,"rankTimeMs":1,"bot":{"botId":"b-1","machineId":"m1","status":"idle","blocked":true}}]}"#.utf8)
        }
        let defaults = try #require(UserDefaults(suiteName: folder.lastPathComponent))
        await PersonalAgentListModel().load(api, query: SessionListQuery(provider: "bot"), prefs: PersonalAgentPrefsStore(defaults: defaults))
        #expect(blocks.shuts(chat: chat("home")))
    }

    // MARK: The Bots list as its readers get it

    /// A hub's list of Bots rows, one row a page: the first page freezes the list, or what changed `since`, for the pages after it,
    /// and every other answer is as of now. Without a page size it gives all rows at once.
    private final class ListHub {
        private(set) var rows: [(id: String, json: [String: Any], revision: Int)] = []
        private var revision = 0
        private var frozen: [String: (rows: [[String: Any]], revision: Int)] = [:]
        /// Runs before the answer is given: what else comes while it is on its way.
        var meanwhile: () -> Void = {}

        func set(_ id: String, _ bot: [String: Any]) {
            revision += 1
            let json: [String: Any] = ["id": id, "source": "bot_orca-example", "provider": "bot", "sessionKey": id, "title": "Helper", "canSend": bot["blocked"] == nil,
                                       "unreadCount": 0, "rankTimeMs": 1, "bot": ["machineId": "m1", "status": "idle"].merging(bot) { _, given in given }]
            if let i = rows.firstIndex(where: { $0.id == id }) { rows[i] = (id, json, revision) } else { rows.append((id, json, revision)) }
        }

        func answer(_ request: LocalRequest) throws -> Data {
            let query = request.query, answer: [String: Any]
            if request.path != "/api/v1/agents/sessions" {
                guard let row = rows.first(where: { APIClient.agentPath($0.id) == request.path }) else { throw APIError(status: 404, message: "x") }
                answer = ["session": row.json]
            } else if query["limit"] == nil {
                answer = ["sessions": rows.map(\.json)]
            } else {
                let at = query["cursor"]?.split(separator: "/").compactMap { Int($0) } ?? [frozen.count, 0]
                if query["cursor"] == nil { frozen["\(at[0])"] = (rows.filter { $0.revision > Int(query["since"] ?? "") ?? 0 }.map(\.json), revision) }
                guard at.count == 2, let list = frozen["\(at[0])"] else { throw APIError(status: 409, message: "x") }
                let more = at[1] + 1 < list.rows.count
                var page: [String: Any] = ["sessions": list.rows.dropFirst(at[1]).prefix(1).map(\.self), "remove": [], "has_more": more, "revision": "\(list.revision)", "total": rows.count]
                if more { page["next_cursor"] = "\(at[0])/\(at[1] + 1)" }
                answer = page
            }
            let data = try JSONSerialization.data(withJSONObject: answer)
            meanwhile()
            return data
        }
    }

    private func api(_ hub: ListHub, _ blocks: BotBlocks, group: String = "") -> APIClient {
        var api = APIClient(config: ServerConfig(url: URL(string: "http://127.0.0.1:9")!, token: "t"))
        (api.bots, api.group) = (blocks, group)
        api.transport = { @MainActor in try hub.answer($0) }
        return api
    }

    private static let helper = "bot_orca-example:one", other = "bot_orca-example:other"

    /// The app with the bot's chats known and a hub that lists another bot first, so the bot itself is on the second page.
    private func listed(_ blocked: Bool) throws -> (BotBlocks, ListHub) {
        let blocks = store(), hub = ListHub()
        try helpers(blocks, "home", "side")
        hub.set(Self.other, ["botId": "b-2", "sessionId": "other"])
        hub.set(Self.helper, blocked ? ["botId": "b-1", "blocked": true] : ["botId": "b-1", "sessionId": "home"])
        return (blocks, hub)
    }

    /// The user scrolls on in a list from before the block, or reads the rest of what changed before it. The page still has the row
    /// without the block, and says nothing of now: nothing opens, and nothing is told as lifted, by which cards are read anew.
    @Test(arguments: [false, true]) func aLaterPageFromBeforeTheBlockLiftsNothing(ofChanges: Bool) async throws {
        let (blocks, hub) = try listed(false), api = api(hub, blocks), all = SessionListQuery(), since = ofChanges ? "0" : nil
        let first = try await api.personalAgentListPage(all, since: since)
        hub.set(Self.helper, ["botId": "b-1", "blocked": true])
        try await api.personalAgentRow(BotRowID(rawValue: Self.helper))
        let shut = blocks.subjects
        #expect(blocks.bots == [try bot()] && shut.contains(.chat(chat("side"))))

        var changes: [BotBlocks.Change] = []
        blocks.changed = { changes.append($0) }
        let next = try await api.personalAgentListPage(all, cursor: try #require(first.nextCursor), since: since)
        #expect(next.sessions.map(\.id) == [Self.helper] && next.sessions.first?.bot?.blocked != true) // as the hub froze it
        #expect(blocks.bots == [try bot()] && blocks.subjects == shut)
        #expect(changes.isEmpty)

        // Read anew after the block, the same list opens it.
        hub.set(Self.helper, ["botId": "b-1", "sessionId": "home"])
        let anew = try await api.personalAgentListPage(all)
        #expect(blocks.bots == [try bot()]) // it is not on the first page, which says nothing
        _ = try await api.personalAgentListPage(all, cursor: try #require(anew.nextCursor))
        #expect(blocks.bots.isEmpty && changes.contains(where: \.lifted))
    }

    /// The other way round: a list from the time of the block shuts nothing once that is over.
    @Test(arguments: [false, true]) func aLaterPageFromTheTimeOfTheBlockShutsNothingAfterIt(ofChanges: Bool) async throws {
        let (blocks, hub) = try listed(true), api = api(hub, blocks), all = SessionListQuery(), since = ofChanges ? "0" : nil
        try await api.personalAgentRow(BotRowID(rawValue: Self.helper))
        let first = try await api.personalAgentListPage(all, since: since)
        #expect(blocks.bots == [try bot()])
        world.lists = [chat("home"), chat("side")]
        hub.set(Self.helper, ["botId": "b-1", "sessionId": "home"])
        try await api.personalAgentRow(BotRowID(rawValue: Self.helper))
        #expect(blocks.subjects.isEmpty)
        _ = try await api.personalAgentListPage(all, cursor: try #require(first.nextCursor), since: since)
        #expect(blocks.subjects.isEmpty)
    }

    /// Searched, pinned, sorted or filtered here, the view reads every row at once (`AgentListLoadingPolicy`). What they say of a
    /// block counts as on a page: heard as it comes, for this hub alone, and old once something newer was said.
    @Test func theWholeListIsHeardLikeAPage() async throws {
        let (blocks, hub) = try listed(true), api = api(hub, blocks), whole = SessionListQuery(legacy: true)
        blocks.hear(sessions: [try session("home", bot: ["id": "b-1", "name": "Helper"], group: "work")], group: "work")
        _ = try await api.personalAgentListPage(whole)
        #expect(blocks.bots == [try bot()])
        for id in ["home", "side"] { #expect(blocks.shuts(chat: chat(id)) && !blocks.shuts(chat: chat(id, group: "work"))) }
        #expect(blocks.shuts(row: Self.helper, group: "") && !blocks.shuts(row: Self.other, group: ""))
        #expect(!blocks.shuts(chat: chat("other")) && !blocks.shuts(row: Self.helper, group: "work"))

        world.lists = [chat("home"), chat("side")]
        hub.set(Self.helper, ["botId": "b-1", "sessionId": "home"])
        _ = try await api.personalAgentListPage(whole)
        #expect(blocks.subjects.isEmpty)

        // Blocked while the whole list was on its way: that one left before.
        let word = try row(bot: ["botId": "b-1", "blocked": true])
        hub.meanwhile = { self.hear(word, by: blocks) }
        _ = try await api.personalAgentListPage(whole)
        #expect(blocks.bots == [try bot()] && blocks.shuts(chat: chat("side")))
        hub.meanwhile = {}

        // The bot of the same id on another computer is another one, and a chat shut for its own is not the bot's to open.
        hub.set(Self.other, ["botId": "b-1", "machineId": "m2", "sessionId": "far"])
        blocks.refuse(.chat(chat("side")))
        _ = try await api.personalAgentListPage(whole)
        #expect(blocks.subjects == [.chat(chat("side"))])
        hub.set(Self.other, ["botId": "b-1", "machineId": "m2", "blocked": true])
        _ = try await api.personalAgentListPage(whole)
        #expect(blocks.bots == [try bot(on: "m2")] && !blocks.shuts(chat: chat("home")))
    }

    /// Two hubs, and two lists of one hub, can give the same cursor. A page is as old as its own list, and one of no known age
    /// opens nothing that was kept from the last run.
    @Test func aCursorIsItsOwnListsAlone() async throws {
        let blocks = store(), open = BotWord(try row(bot: ["botId": "b-1", "sessionId": "home"]), group: ""), shut = BotWord(try row(bot: ["botId": "b-1", "blocked": true]), group: "")
        blocks.hear(rows: [], next: "next", group: "", asked: blocks.ask(page: nil, of: .rows("")))
        blocks.hear([shut], group: "", asked: blocks.ask())
        blocks.hear(rows: [], next: "next", group: "work", asked: blocks.ask(page: nil, of: .rows("work")))
        blocks.hear(page: [], next: "next", group: "", asked: blocks.ask(page: nil, of: .sessions("")))
        blocks.hear(rows: [open], next: nil, group: "", asked: blocks.ask(page: "next", of: .rows("")))
        #expect(blocks.bots == [try bot()])
        await CacheWrites.drain()

        let again = store()
        again.restore()
        #expect(again.bots == [try bot()])
        again.hear(rows: [open], next: "third", group: "", asked: again.ask(page: "lost", of: .rows("")))
        again.hear(rows: [open], next: nil, group: "", asked: again.ask(page: "third", of: .rows(""))) // nor what follows it
        #expect(again.bots == [try bot()])
        again.hear(rows: [open], next: nil, group: "", asked: again.ask(page: nil, of: .rows("")))
        #expect(again.bots.isEmpty)

        // Lists come and go; those read last are still known. A block that a page of no known age tells of is believed.
        let fresh = store()
        for i in 0 ..< 40 { fresh.hear(rows: [], next: "list-\(i)", group: "", asked: fresh.ask(page: nil, of: .rows(""))) }
        #expect(fresh.ask(page: "list-39", of: .rows("")) == 40 && fresh.ask(page: "list-9", of: .rows("")) == 10)
        #expect(fresh.ask(page: "list-0", of: .rows("")) == 0)
        fresh.hear(rows: [shut], next: nil, group: "", asked: 0)
        #expect(fresh.bots == [try bot()])
    }

    // MARK: A row registered by hand

    /// The hub's rows by id, as `GET /agents/sessions/{id}` has them, and what was asked for.
    private final class Rows {
        var rows: [String: [String: Any]] = [:]
        var error: Error?
        var asked: [String] = []
        /// Runs before the answer is given: what else comes while it is on its way.
        var meanwhile: () -> Void = {}
    }

    private func follow(_ blocks: BotBlocks, _ hub: Rows, group: String = "") {
        blocks.readRow = { row, _ in
            var api = APIClient(config: ServerConfig(url: URL(string: "http://127.0.0.1:9")!, token: "t"))
            (api.bots, api.group) = (blocks, group)
            api.transport = { @MainActor _ in
                hub.asked.append(row.rawValue)
                let answer = hub.rows[row.rawValue]
                hub.meanwhile()
                if let error = hub.error { throw error }
                guard let answer else { throw APIError(status: 404, message: "x") }
                return try JSONSerialization.data(withJSONObject: ["session": answer])
            }
            do { _ = try await api.personalAgentRow(row) } catch { return (error as? APIError)?.status != 404 }
            return true
        }
    }

    /// A row as the hub gives it for a bot registered by its session: no `bot` until that bot is blocked.
    private func handRow(_ id: String = "bot_mine:endpoint", _ bot: [String: Any]? = nil) -> [String: Any] {
        var row: [String: Any] = ["id": id, "source": "bot_mine", "provider": "orca", "sessionKey": "endpoint", "title": "Helper",
                                  "canSend": bot == nil, "unreadCount": 0, "rankTimeMs": 1]
        if let bot { row["bot"] = ["machineId": "m1", "status": "idle"].merging(bot) { _, given in given } }
        return row
    }

    private func settle() async { for _ in 0 ..< 40 { await Task.yield() } }

    /// Its page is open, no card waits and nothing is asked: the `agents` event names a row that no list has, which says whose it
    /// is only now. The same row without a `bot` ends it, and the chat opens with the next list.
    @Test func aRowRegisteredByHandShutsAnOpenChatAndOpensIt() async throws {
        let blocks = store(), hub = Rows(), row = "bot_mine:endpoint"
        follow(blocks, hub)
        let mine = try session("home", bot: ["id": "b-1", "name": "Helper", "home": true])
        let far = try session("home", bot: ["id": "b-1", "name": "Helper", "home": true], extra: ["machine_id": "m2"]) // the same bot and session ids on another computer
        blocks.hear(sessions: [mine, far], group: "")
        let open = [chat("home"), chat("home", on: "m2")]
        hub.rows[row] = handRow()
        blocks.rowsChanged([row], group: "", open: open) // before any block it says nothing, whatever its title
        await settle()
        #expect(hub.asked == [row] && blocks.subjects.isEmpty)

        hub.rows[row] = handRow(row, ["blocked": true]) // a hub that has just started does not know whose it is
        blocks.rowsChanged([row], group: "", open: open)
        await settle()
        #expect(blocks.shuts(row: row, group: ""))
        #expect(!blocks.shuts(chat: chat("home")) && blocks.bots.isEmpty)
        hub.rows[row] = handRow(row, ["blocked": true, "botId": "b-1"])
        blocks.rowsChanged([row], group: "", open: open)
        await settle()
        #expect(blocks.shuts(chat: chat("home")) && !blocks.shuts(chat: chat("home", on: "m2")))
        #expect(blocks.bots == [try bot()])
        await CacheWrites.drain()

        for again in [blocks, store()] { // and as the app started again has it
            if again !== blocks { again.restore(); follow(again, hub) }
            #expect(again.shuts(chat: chat("home")))
            hub.rows[row] = handRow()
            again.rowsChanged([row], group: "") // the page is shut, and nothing subscribes
            await settle()
            #expect(!again.shuts(row: row, group: "") && again.bots.isEmpty)
            #expect(again.shuts(chat: chat("home"))) // not in a list yet
            again.hear(sessions: [mine], group: "")
            #expect(again.subjects.isEmpty)
        }
    }

    /// What does not say that the block of a bot registered by hand is over.
    @Test func onlyItsOwnRowEndsTheBlock() async throws {
        let row = "bot_mine:endpoint", other = "bot_other:endpoint"
        func blocked() throws -> (BotBlocks, Rows) {
            let blocks = store(), hub = Rows()
            follow(blocks, hub)
            blocks.hear(sessions: [try session("home", bot: ["id": "b-1", "name": "Helper"])], group: "")
            hub.rows[row] = handRow(row, ["blocked": true, "botId": "b-1"])
            hub.rows[other] = handRow(other)
            blocks.hear([BotWord(try JSON.decoder.decode(PersonalAgentSession.self, from: JSONSerialization.data(withJSONObject: hub.rows[row] ?? [:])), group: "")],
                        group: "", asked: blocks.ask())
            return (blocks, hub)
        }
        let cases: [(String, (BotBlocks, Rows) -> [String])] = [
            ("gone", { _, hub in hub.rows[row] = nil; return [row] }),
            ("offline", { _, hub in hub.error = URLError(.notConnectedToInternet); return [row] }),
            ("refused", { _, hub in hub.error = APIError(status: 502, message: "x"); return [row] }),
            ("another row", { _, _ in [other] }),
            ("no id yet", { _, hub in hub.rows[row] = self.handRow(row, ["blocked": true]); return [row] }),
            ("neither id nor block", { _, hub in hub.rows[row] = self.handRow(row, [:]); return [row] }),
            ("an old answer", { blocks, hub in // blocked again while it was on its way
                hub.rows[row] = self.handRow()
                hub.meanwhile = { if let again = try? self.hand(["blocked": true, "botId": "b-1"]) { self.hear(again, by: blocks) } }
                return [row]
            }),
        ]
        for (name, change) in cases {
            let (blocks, hub) = try blocked()
            #expect(blocks.shuts(chat: chat("home")), "\(name)")
            blocks.rowsChanged(change(blocks, hub), group: "")
            await settle()
            #expect(!hub.asked.isEmpty, "\(name)")
            #expect(blocks.bots == [try bot()] && blocks.shuts(chat: chat("home")), "\(name)")
        }
        // The Bots page has not got the row, and an old list still has the chat: the row itself is asked, and says so still.
        let (blocks, hub) = try blocked()
        blocks.read = { _ in true }
        blocks.hear(sessions: [try session("home", bot: ["id": "b-1", "name": "Helper"])], group: "")
        await settle()
        #expect(hub.asked == [row] && blocks.shuts(chat: chat("home")))
    }

    /// A list that brought the row after the event has said it: no request more.
    @Test func aRowAListBroughtMeanwhileIsNotReadAgain() async throws {
        let blocks = store(), hub = Rows()
        follow(blocks, hub)
        blocks.hear(sessions: [try session("home", bot: ["id": "b-1", "name": "Helper"])], group: "")
        blocks.rowsChanged(["bot_orca-example:one", "bot_mine:endpoint"], group: "", open: [chat("home")])
        hear(try row(bot: ["botId": "b-1", "blocked": true]), by: blocks)
        #expect(blocks.shuts(chat: chat("home")))
        await settle()
        #expect(hub.asked == ["bot_mine:endpoint"])
    }

    // MARK: Two rows of one bot

    private func hand(_ bot: [String: Any]? = nil) throws -> PersonalAgentSession {
        try JSON.decoder.decode(PersonalAgentSession.self, from: JSONSerialization.data(withJSONObject: handRow("bot_mine:endpoint", bot)))
    }

    /// A row found on the computer and one registered by hand can both name the bot. Each has to take its word back; when only the
    /// other says that the bot is open, the one that does not is read by its id.
    @Test func aBotTwoRowsBlockStaysShutUntilEachTakesItBack() async throws {
        let mine = "bot_mine:endpoint", helper = try bot(), own = try row(bot: ["botId": "b-1", "sessionId": "home"])
        func blocked() throws -> (BotBlocks, Rows) {
            let blocks = store(), hub = Rows()
            follow(blocks, hub)
            try helpers(blocks, "home")
            hub.rows[mine] = handRow(mine, ["blocked": true, "botId": "b-1"])
            hear(try row(bot: ["botId": "b-1", "blocked": true]), try hand(["blocked": true, "botId": "b-1"]), by: blocks)
            return (blocks, hub)
        }
        world.lists = [chat("home")]
        for ownFirst in [true, false] { // in one answer, in any order: nothing is left to ask
            let (blocks, hub) = try blocked(), side = try hand(["blocked": true, "botId": "b-1"])
            if ownFirst { hear(own, side, by: blocks) } else { hear(side, own, by: blocks) }
            await settle()
            #expect(blocks.bots == [helper] && hub.asked.isEmpty)
        }
        let (blocks, _) = try blocked()
        hear(try hand(), by: blocks)
        #expect(blocks.bots == [helper] && !blocks.shuts(row: mine, group: ""))
        hear(own, by: blocks)
        #expect(blocks.subjects.isEmpty)

        // What the row by hand says then, whether the bot is open, and whether that row is.
        let answers: [(String, [String: Any]?, bot: Bool, row: Bool)] = [
            ("still", handRow(mine, ["blocked": true, "botId": "b-1"]), false, false), ("no more", handRow(mine), true, true),
            ("only its own chat", handRow(mine, ["blocked": true]), true, false), ("gone", nil, true, true),
        ]
        for (name, answer, bot, row) in answers {
            let (blocks, hub) = try blocked()
            hub.rows[mine] = answer
            hear(own, by: blocks)
            #expect(blocks.bots == [helper], "\(name)")
            await settle()
            #expect(hub.asked == [mine], "\(name)")
            #expect(blocks.bots.isEmpty == bot && blocks.shuts(row: mine, group: "") != row, "\(name)")
            #expect(blocks.shuts(chat: chat("home")) != bot, "\(name)")
        }
    }

    /// A hub that has just started says `blocked` before it knows of whom, and a row can go with its entry: neither ends the block,
    /// unless the bot's own row has said since that it is over.
    @Test(arguments: [true, false]) func aRowThatNoLongerNamesTheBotLeavesItToTheBotsOwn(gone: Bool) async throws {
        let blocks = store(), hub = Rows(), mine = "bot_mine:endpoint", helper = try bot()
        follow(blocks, hub)
        try helpers(blocks, "home")
        world.lists = [chat("home")]
        var reads = 0
        blocks.read = { _ in // the Bots page has the row too, and says no more of it
            reads += 1
            if !gone, let same = try? self.hand(["blocked": true]) { self.hear(same, by: blocks) }
            return true
        }
        let before = blocks.ask()
        hear(try hand(["blocked": true, "botId": "b-1"]), by: blocks)
        hear(try row(bot: ["botId": "b-1", "sessionId": "home"]), by: blocks, asked: before) // older than the block
        await settle()
        hub.rows[mine] = gone ? nil : handRow(mine, ["blocked": true])
        for _ in 0 ..< 3 { blocks.rowsChanged([mine], group: ""); await settle() }
        #expect(blocks.bots == [helper] && blocks.shuts(chat: chat("home")))
        #expect(reads <= 3) // it asks for the bot's own row, and not over and over
        hear(try row(bot: ["botId": "b-1", "sessionId": "home"]), by: blocks)
        #expect(blocks.bots.isEmpty && !blocks.shuts(chat: chat("home")))
        #expect(blocks.shuts(row: mine, group: "") != gone)
    }

    // MARK: Opening again

    @Test func aLiftedBotsChatsOpenOnceTheHubHasThem() async throws {
        let blocks = store()
        blocks.hear(sessions: [try session("home", bot: ["id": "b-1", "name": "Helper", "home": true]), try session("side", bot: ["id": "b-1", "name": "Helper"]),
                               try session("listed", bot: ["id": "b-1", "name": "Helper"])], group: "")
        let before = blocks.ask()
        hear(try row(bot: ["botId": "b-1", "blocked": true]), by: blocks)
        world.lists = [chat("listed")]
        hear(try row(bot: ["botId": "b-1"]), by: blocks) // open, and its Home Chat not known yet
        #expect(blocks.bots.isEmpty)
        #expect(!blocks.shuts(row: "bot_orca-example:one", group: ""))
        #expect(!blocks.shuts(chat: chat("listed")))
        #expect(blocks.shuts(chat: chat("home")))
        #expect(blocks.shuts(chat: chat("side")))
        hear(try row(bot: ["botId": "b-1", "sessionId": "home"]), by: blocks)
        #expect(!blocks.shuts(chat: chat("home")))
        #expect(blocks.shuts(chat: chat("side")))
        blocks.hear(sessions: [try session("side", bot: ["id": "b-1", "name": "Helper"])], group: "", asked: before)
        #expect(blocks.shuts(chat: chat("side"))) // a list from before the block
        blocks.hear(sessions: [try session("side", bot: ["id": "b-1", "name": "Helper"])], group: "")
        #expect(blocks.subjects.isEmpty)
    }

    @Test func anAnswerAskedForBeforeANewerWordIsOld() async throws {
        let blocks = store(), helper = try bot()
        try helpers(blocks, "home")
        let before = blocks.ask()
        hear(try row(bot: ["botId": "b-1", "blocked": true]), by: blocks)
        hear(try row(bot: ["botId": "b-1", "sessionId": "home"]), by: blocks, asked: before) // it left before the block
        blocks.hear(sessions: [try session("home", bot: ["id": "b-1", "name": "Helper"])], group: "", asked: before)
        #expect(blocks.shuts(chat: chat("home")) && blocks.bots == [helper])

        let slow = blocks.ask(), asked = Date.now
        hear(try row(bot: ["botId": "b-1", "sessionId": "home"]), by: blocks)
        #expect(!blocks.shuts(chat: chat("home")))
        hear(try row(bot: ["botId": "b-1", "blocked": true]), by: blocks, asked: slow) // and this one before it was lifted
        blocks.hear(try card("ix", chat: "home", blocked: true), askedAt: asked)
        #expect(blocks.subjects.isEmpty)

        // Lifted, and the chat waits for its list: a list of cards from the time of the block does not shut it for its own.
        hear(try row(bot: ["botId": "b-1", "blocked": true]), by: blocks)
        let during = Date.now
        hear(try row(bot: ["botId": "b-1"]), by: blocks)
        let list = blocks.ask()
        blocks.hear(try card("ix", chat: "home", blocked: true), askedAt: during)
        #expect(blocks.shuts(chat: chat("home")))
        blocks.hear(sessions: [try session("home", bot: ["id": "b-1", "name": "Helper"])], group: "", asked: list)
        #expect(blocks.subjects.isEmpty)
    }

    @Test func aRefusalShutsItsChatUntilTheNextList() async throws {
        let blocks = store()
        blocks.hear(sessions: [try session("home", bot: ["id": "b-1", "name": "Helper"]), try session("side", bot: ["id": "b-1", "name": "Helper"])], group: "")
        world.lists = [chat("home"), chat("side")]
        let before = blocks.ask()
        blocks.refuse(.chat(chat("home")))
        #expect(blocks.shuts(chat: chat("home")))
        #expect(blocks.refusedLately(chat("home")))
        #expect(!blocks.shuts(chat: chat("side")))
        hear(try row(bot: ["botId": "b-1", "sessionId": "home"]), by: blocks, asked: before)
        #expect(blocks.shuts(chat: chat("home")))
        blocks.hear(sessions: [try session("home", bot: ["id": "b-1", "name": "Helper"])], group: "")
        #expect(!blocks.shuts(chat: chat("home")))
        #expect(!blocks.refusedLately(chat("home")))

        let between = blocks.ask() // refused once more after this list was asked for
        blocks.refuse(.chat(chat("home")))
        let list = blocks.ask()
        blocks.refuse(.chat(chat("home")))
        for asked in [between, list] {
            blocks.hear(sessions: [try session("home", bot: ["id": "b-1", "name": "Helper"])], group: "", asked: asked)
            #expect(blocks.shuts(chat: chat("home")))
        }
        try helpers(blocks, "home")
        #expect(!blocks.shuts(chat: chat("home")))

        blocks.card = { uid in uid == "ix" ? try? card("ix", chat: "side", blocked: false) : nil }
        blocks.refuse(.card("ix"))
        #expect(blocks.shuts(chat: chat("side")))
        // An ordinary session the hub lists by its id again, with no bot at all.
        blocks.refuse(.chat(chat("other")))
        blocks.hear(sessions: [try session("other", bot: nil)], group: "")
        #expect(!blocks.shuts(chat: chat("other")))
    }

    /// The refusal of a row's request is about that row: it is read then, and says itself whether its bot is blocked.
    @Test func aRefusedRowIsShutForItselfAndRead() async throws {
        let own = "bot_orca-example:one"
        for blocked in [true, false] {
            let blocks = store(), hub = Rows()
            follow(blocks, hub)
            try helpers(blocks, "home")
            hear(try row(bot: ["botId": "b-1", "sessionId": "home"]), by: blocks)
            hub.rows[own] = ["id": own, "source": "bot_orca-example", "provider": "bot", "sessionKey": "one", "title": "Helper", "canSend": !blocked, "unreadCount": 0, "rankTimeMs": 1,
                             "bot": ["machineId": "m1", "status": "idle", "botId": "b-1"].merging(blocked ? ["blocked": true] : ["sessionId": "home"]) { _, new in new }]
            blocks.refuse(.row(own, group: ""))
            #expect(blocks.subjects == [.row(own, group: "")] && blocks.bots.isEmpty)
            await settle()
            #expect(hub.asked == [own])
            #expect(blocks.shuts(row: own, group: "") == blocked && blocks.shuts(chat: chat("home")) == blocked)
        }
    }

    @Test func aChatThatIsStillListedIsAskedAboutAndNotOpened() async throws {
        let blocks = store()
        var reads = 0, held = true
        blocks.read = { _ in
            reads += 1
            while held { await Task.yield() }
            return false
        }
        func listed() throws { blocks.hear(sessions: [try session("new", bot: ["id": "b-1", "name": "Helper"])], group: "") }
        hear(try row(bot: ["botId": "b-1", "blocked": true]), by: blocks)
        try listed()
        #expect(blocks.shuts(chat: chat("new")))
        await settle()
        try listed()
        try listed()
        await settle()
        #expect(reads == 1) // one at a time
        held = false
        await settle()
        #expect(reads == 2) // and one more for all that came during it
        var rows: [String] = []
        blocks.readRow = { row, _ in rows.append(row.rawValue); return true }
        blocks.rowsChanged(["bot_orca-example:one"], group: "work") // another hub's row of the same id
        await settle()
        #expect(rows.isEmpty)
        blocks.rowsChanged(["bot_orca-example:one"], group: "") // the row alone is read, not the list
        await settle()
        #expect(rows == ["bot_orca-example:one"] && reads == 2)
        #expect(blocks.shuts(chat: chat("new"))) // no read said otherwise
    }

    /// The row that said it is gone with its entry, and the Bots page has none of the bot: a list that has its chat again is all
    /// that can say that the block is over.
    @Test func aBotWhoseRowIsGoneOpensByTheHubsList() async throws {
        let blocks = store(), hub = Rows(), helper = try bot()
        follow(blocks, hub)
        blocks.read = { _ in true }
        try helpers(blocks, "home")
        let before = blocks.ask()
        hear(try hand(["blocked": true, "botId": "b-1"]), by: blocks)
        blocks.rowsChanged([], group: "")
        await settle()
        blocks.hear(sessions: [try session("home", bot: ["id": "b-1", "name": "Helper"])], group: "", asked: before)
        await settle()
        #expect(blocks.bots == [helper] && blocks.shuts(chat: chat("home"))) // no list since has it
        world.lists = [chat("home")]
        try helpers(blocks, "home")
        await settle()
        #expect(blocks.subjects.isEmpty)
    }

    /// A closed chat is in no list of sessions. The bot's own list, which a blocked bot has none of, names it.
    @Test func aClosedChatOpensByItsBotsList() async throws {
        let blocks = store(), address = try bot()
        var api = APIClient(config: ServerConfig(url: URL(string: "http://127.0.0.1:9")!, token: "t"))
        api.bots = blocks
        api.transport = { _ in Data(#"{"machineId":"m1","botId":"b-1","canCreate":true,"chats":[{"chatId":"c1","sessionId":"old","closed":true},{"chatId":"c2","closed":true}]}"#.utf8) }
        blocks.hear(sessions: [try session("old", bot: ["id": "b-1", "name": "Helper"]), try session("older", bot: ["id": "b-1", "name": "Helper"])], group: "")
        hear(try row(bot: ["botId": "b-1", "blocked": true]), by: blocks)
        let late = blocks.ask()
        hear(try row(bot: ["botId": "b-1", "chatsAvailable": true]), by: blocks)
        blocks.hear(chats: [chat("old")], of: address, asked: late) // asked before it was lifted
        #expect(blocks.shuts(chat: chat("old")))
        _ = try await api.botChats(BotChatTarget(row: BotRowID(rawValue: "bot_orca-example:one"), address: address))
        #expect(!blocks.shuts(chat: chat("old")))
        #expect(blocks.shuts(chat: chat("older")))
    }

    // MARK: Keeping it

    @Test func aKnownBlockOutlivesARestartAndAFailedRead() async throws {
        let first = store()
        first.hear(sessions: [try session("home", bot: ["id": "b-1", "name": "Helper"])], group: "")
        hear(try row(bot: ["botId": "b-1", "blocked": true]), by: first)
        await CacheWrites.drain()

        let second = store()
        #expect(!second.shuts(chat: chat("home")))
        second.restore()
        #expect(second.shuts(chat: chat("home")))
        #expect(second.shuts(row: "bot_orca-example:one", group: ""))
        var api = APIClient(config: ServerConfig(url: URL(string: "http://127.0.0.1:9")!, token: "t"))
        api.bots = second
        api.transport = { _ in throw URLError(.notConnectedToInternet) }
        await BotDirectory().read(try bot(), api: api)
        second.connected("")
        #expect(second.shuts(chat: chat("home")))
        // A row of the last run belongs to the bot too, and says nothing of the block.
        second.know(sessions: [try session("older", bot: ["id": "b-1", "name": "Helper"])], group: "")
        #expect(second.shuts(chat: chat("older")))
    }

    @Test func aBlockIsOfTheAccountThatWasToldIt() async throws {
        let blocks = store()
        blocks.hear(sessions: [try session("home", bot: ["id": "b-1", "name": "Helper"])], group: "")
        hear(try row(bot: ["botId": "b-1", "blocked": true]), by: blocks)
        world.accounts[""] = "hub-b"
        blocks.connected("")
        #expect(!blocks.shuts(chat: chat("home")))
        #expect(blocks.bots.isEmpty)
        world.accounts[""] = "hub-a"
        blocks.connected("")
        #expect(blocks.shuts(chat: chat("home")))
    }

    // MARK: Requests

    @Test func whatIsRefusedForABlockedBot() async throws {
        func shut(_ method: String, _ path: String) -> Bool { BotSubject(refusing: method, "/api/v1" + path, group: "") != nil }
        for path in ["items", "items/i-1/image", "info", "screen", "skills", "checkpoints"] { #expect(shut("GET", "/sessions/m1/s1/" + path), "\(path)") }
        for path in ["messages", "annotation-messages", "agent-messages", "queue", "queue/send-now", "held/h1/retry", "attach", "keys", "rename", "close", "clear",
                     "rewind", "fork", "continue-in-new-chat", "modes", "review", "autoname"] { #expect(shut("POST", "/sessions/m1/s1/" + path), "\(path)") }
        for path in ["interrupt", "queue/withdraw", "seen", "hide", "snooze", "archive", "unarchive"] { #expect(!shut("POST", "/sessions/m1/s1/" + path), "\(path)") }
        #expect(!shut("DELETE", "/sessions/m1/s1/held/h1"))
        let bots = "/agents/sessions/bot_orca-example%3Aone"
        for (method, path) in [("GET", "/messages?limit=30"), ("POST", "/messages"), ("GET", "/chats"), ("POST", "/chats"), ("POST", "/chats/open")] {
            #expect(shut(method, bots + path), "\(method + path)")
        }
        for (method, path) in [("GET", ""), ("GET", "/avatar"), ("POST", "/read"), ("POST", "/hide"), ("POST", "/unhide"), ("DELETE", "/messages/c1")] {
            #expect(!shut(method, bots + path), "\(method + path)")
        }
        for end in ["resolve", "clarify"] { #expect(shut("POST", "/interactions/ix-1/" + end)) }
        for (method, path) in [("GET", "/interactions"), ("GET", "/interactions/history"), ("GET", "/sessions"), ("GET", "/agents/sessions"), ("GET", "/machines")] {
            #expect(!shut(method, path), "\(path)")
        }
        #expect(BotSubject(refusing: "GET", "/api/v1" + bots + "/chats", group: "work") == .row("bot_orca-example:one", group: "work"))
        #expect(BotSubject(refusing: "GET", "/api/v1/sessions/a%20b/s%2F1/items", group: "work") == .chat(chat("s/1", on: "a b", group: "work")))
        #expect(BotSubject(refusing: "POST", "/api/v1/interactions/ix-1/resolve", group: "work") == .card("work|ix-1"))
    }

    private actor Sent {
        private(set) var paths: [String] = []
        func add(_ path: String) { paths.append(path) }
    }

    @Test func noRequestLeavesForAShutChatAndTheHubsRefusalShutsOne() async throws {
        let blocks = store(), sent = Sent()
        var api = APIClient(config: ServerConfig(url: URL(string: "http://127.0.0.1:9")!, token: "t"))
        api.bots = blocks
        api.transport = { request in
            await sent.add(request.path)
            if request.path.contains("/refused/") { throw APIError(status: 403, message: "x", fields: ["code": "bot_blocked", "delivered": "none"]) }
            if request.path.contains("/denied/") { throw APIError(status: 403, message: "x", fields: ["code": "forbidden"]) }
            return Data("{}".utf8)
        }
        blocks.hear(sessions: [try session("home", bot: ["id": "b-1", "name": "Helper"])], group: "")
        hear(try row(bot: ["botId": "b-1", "blocked": true]), by: blocks)
        blocks.withheld(cards: ["ix-1"])
        for (method, path) in [("GET", "/api/v1/sessions/m1/home/items"), ("POST", "/api/v1/sessions/m1/home/messages"),
                               ("GET", APIClient.agentPath("bot_orca-example:one") + "/chats"), ("POST", "/api/v1/interactions/ix-1/resolve")] {
            do { _ = try await api.request(method, path); Issue.record("sent: \(path)") } catch {
                #expect(BotBlocked.refused(error), "\(path)")
                #expect((error as? APIError)?.fields["delivered"] == "none")
                #expect(error.localizedDescription == BotBlocked.words)
            }
        }
        var paths = await sent.paths
        #expect(paths == [])
        for path in ["/api/v1/sessions/m1/home/interrupt", "/api/v1/sessions/m2/home/items", "/api/v1/interactions/ix-2/resolve"] { _ = try await api.request("POST", path) }
        paths = await sent.paths
        #expect(paths.count == 3)

        for name in ["refused", "denied"] { _ = try? await api.request("GET", "/api/v1/sessions/m1/\(name)/items") }
        for _ in 0 ..< 20 { await Task.yield() }
        #expect(blocks.shuts(chat: chat("refused")))
        #expect(!blocks.shuts(chat: chat("denied"))) // no permission is not a block
    }

    @Test func aBlockSaysNothingOfANewChatAskedForBefore() async throws {
        let key = BotChatRequests.Key(account: "hub-a", target: BotChatTarget(row: BotRowID(rawValue: "bot_orca-example:one"), address: try bot()))
        let refusal = BotBlocked.refusal("/api/v1/agents/sessions/x/chats"), requests = BotChatRequests(folder: folder)
        actor Ids { var all: [UUID] = []; func add(_ id: UUID) { all.append(id) } }
        let ids = Ids()
        _ = try? await requests.start(key) { id in await ids.add(id); throw URLError(.timedOut) }
        _ = try? await requests.start(key) { id in await ids.add(id); throw refusal }
        var left = await requests.outcome(key)
        #expect(left == .unconfirmed) // the first may have made its chat: it is kept, under its own id
        let all = await ids.all
        #expect(Set(all).count == 1)

        let fresh = BotChatRequests(folder: folder.appendingPathComponent("fresh"))
        _ = try? await fresh.start(key) { _ in throw refusal }
        left = await fresh.outcome(key)
        #expect(left == nil) // refused at its first try: nothing was started, and nothing waits
    }

    // MARK: What stays, and what is shown

    @Test func aMessageThatWaitedStopsForGood() async throws {
        func message(_ state: PendingMessage.State, dispatched: Bool?, refused: Bool? = nil) -> PendingMessage {
            var message = PendingMessage(text: "words", images: [])
            (message.state, message.dispatched, message.refused) = (state, dispatched, refused)
            return message
        }
        let cases: [(PendingMessage, may: Bool?)] = [
            (message(.waiting, dispatched: false), nil), (message(.waiting, dispatched: true, refused: true), nil),
            (message(.waiting, dispatched: true), true), (message(.waiting, dispatched: nil), true),
        ]
        for (before, may) in cases {
            var after = before
            after.stopForBlockedBot()
            #expect(after.state == .failed) // which nothing sends by itself, now or after the block
            #expect(after.mayHaveArrived == may)
            #expect((after.failure == BotBlocked.words) == (may == nil))
            #expect([after.id.uuidString, after.text] == [before.id.uuidString, before.text])
        }
        var sent = message(.sent, dispatched: true), failed = message(.failed, dispatched: true)
        sent.stopForBlockedBot()
        failed.stopForBlockedBot()
        #expect(sent.state == .sent)
        #expect(failed.mayHaveArrived == nil)
        var refused = message(.sending, dispatched: true)
        refused.stopForBlockedBot(unknown: false) // the hub's word on its only try
        #expect(refused.mayHaveArrived == nil)
    }

    @Test func aBlockedRowKeepsItsPlaceAndSaysOnlyThat() async throws {
        let row = try row(bot: ["botId": "b-1", "status": "needs_you", "needsYou": 2, "blocked": true, "sessionId": "home", "ask": "Which color?", "chatsAvailable": true,
                                "waiting": [["id": "q1", "terminalOnly": true], ["id": "q2", "sessionId": "side", "chatTitle": "Private plan", "ask": "Which color?"]]])
        let bot = try #require(row.bot)
        #expect(bot.needsYou == 2 && bot.waiting.count == 2)
        #expect(bot.waits)
        #expect(row.botChat(group: "") == nil)
        #expect(row.botChatTarget(group: "") == nil)
        #expect(bot.waiting.allSatisfy { $0.terminalOnly && $0.sessionId == nil && $0.ask == nil && $0.chatTitle == nil })
        #expect(bot.line(preview: "the last words") == StateName.needsYou.text + " · " + BotBlocked.words)
        #expect(try self.row(bot: ["blocked": true]).bot?.line(preview: "the last words") == BotBlocked.words)
        #expect(try self.row(bot: [:]).bot?.line(preview: "the last words") == "the last words")
        // Taken over by a row held back until the list is still.
        let held = try self.row(bot: ["botId": "b-1", "sessionId": "home", "chatsAvailable": true]).withoutWhatIsGone(from: row)
        #expect([held.bot?.blocked, held.bot?.chatsAvailable] == [true, false])
        #expect(held.botChat(group: "") == nil)
    }

    @Test func aBlockedCardAndChatSayNothingOfTheirs() async throws {
        let card = try card("ix", chat: "side", blocked: true)
        #expect(card.isWithheld)
        #expect(card.sessionTitle == nil)
        #expect(card.createdAtWire == "2026-12-30T10:00:00.123456789Z")
        #expect([card.id, card.sessionID, card.botName] == ["ix", "side", "Helper"])
        let open = try self.card("ix", chat: "side", blocked: false), shut = open.withheld()
        #expect([shut.uid, shut.createdAtWire, shut.botName] == [open.uid, open.createdAtWire, open.botName])
        #expect(shut.sessionTitle == nil)
        #expect(shut.terminalOnly == true)
        #expect(!open.isWithheld)

        let row = try session("side", bot: ["id": "b-1", "name": "Helper", "blocked": true], extra: ["last_text": "the last words"])
        #expect([row.title, row.lastText] == ["Helper", nil])
        let same = try session("side", bot: ["id": "b-1", "name": "Helper"], extra: ["last_text": "the last words"])
        #expect([same.title, same.lastText] == ["Private plan", "the last words"])
    }

    /// A hub may go on sending what a waiting card of a blocked bot's asks, or only that it waits. Both show the same: the bot has a
    /// request, with nothing of what it is, no answer and no count changed.
    @Test(arguments: [("question", "Helper", false), ("permission", "Helper", false), ("plan", "Helper", false), ("question", "", true)])
    func aWithheldCardIsTheSameWithAndWithoutItsWords(kind: String, name: String, later: Bool) async throws {
        func card(_ blocked: Bool, words: Bool) throws -> Interaction {
            var json: [String: Any] = ["id": "ix", "machine_id": "m1", "session_id": "side", "kind": kind, "created_at": "2026-12-30T10:00:00.123456789Z",
                                       "bot": ["id": "b-1", "name": name, "home": false].merging(blocked ? ["blocked": true] : [:]) { _, new in new }]
            if blocked { (json["terminal_only"], json["answer_in"]) = (true, "orca") }
            if words {
                json.merge(["session_title": "Private plan", "cwd": "/w/private", "summary": "Paint the wall", "tool_name": "Bash", "plan": "# Paint it blue",
                            "questions": [["question": "Which color?", "header": "Color", "multi_select": false, "options": [["label": "Blue", "description": "As the sky"]]]]]) { _, new in new }
            }
            return try JSON.decoder.decode(Interaction.self, from: JSONSerialization.data(withJSONObject: json))
        }
        let full = try card(true, words: true), bare = try card(true, words: false), open = try card(false, words: true)
        #expect(full == bare && open.withheld() == bare)
        for shut in [full, bare] {
            #expect([shut.questions?.first?.question, shut.summary, shut.plan, shut.cwd, shut.toolName, shut.sessionTitle, shut.askLine(includeToolName: true)] == [nil, nil, nil, nil, nil, nil, nil])
            #expect(TaskAsk.line([shut]) == nil)
            #expect(!IntentText.waitingPrompt(shut).isEmpty && !shut.title.isEmpty)
            for word in ["Private", "private", "color", "Blue", "sky", "Paint", "Bash"] { #expect(!IntentText.waitingPrompt(shut).contains(word) && !shut.title.contains(word)) }
        }
        // Nothing but the hub's word says it: a card that is only empty is an ordinary one.
        #expect(try !card(false, words: false).isWithheld)

        let app = AppModel(stateFolder: folder)
        app.receiveLiveInteraction(open)
        #expect(!AppModel.announcesInteraction(bare, replacing: open) && !AppModel.announcesInteraction(open, replacing: bare))
        app.receiveLiveInteraction(later ? full : bare)
        app.receiveLiveInteraction(later ? bare : full)
        app.replaceInteractions("", [try card(true, words: later)], askedAt: .now)
        app.replaceInteractions("", [open], askedAt: Date(timeIntervalSinceNow: -60)) // a late answer from before
        #expect(app.pendingInteractions == [bare])
    }

    /// A request the assistant or a supervisor still has does not become the user's by the block: it would be counted, and alert.
    @Test func aCardTheAssistantHoldsStaysItsWhenItGoesQuiet() async throws {
        for kind in ["question", "permission"] {
            var held = try JSON.decoder.decode(Interaction.self, from: Data(#"{"id":"ix","machine_id":"m1","session_id":"side","kind":"\#(kind)","bot":{"id":"b-1","name":"Helper"}}"#.utf8))
            held.delegating = true
            let shut = held.withheld()
            #expect(shut.delegating == true && shut.supervisorHeld == held.supervisorHeld && shut.answerableHere == held.answerableHere)
            #expect(!AppModel.announcesInteraction(shut, replacing: held))
            held.delegating = nil
            #expect(held.withheld().delegating == nil)
        }
    }

    /// The card and its chat end each by its own: the card as the hub tells it whole, while its chat still waits for a list.
    @Test func aCardIsWholeAgainBeforeItsChatIs() async throws {
        let app = AppModel(stateFolder: folder), key = chat("side")
        let open = try card("ix", chat: "side", blocked: false), old = Date.now
        app.receiveLiveInteraction(open)
        app.botBlocks.refuse(.chat(key))
        app.replaceInteractions("", [open], askedAt: old) // asked for before the refusal
        #expect(app.withholdingBlocked(open, toldAt: old).isWithheld)
        app.replaceInteractions("", [open], askedAt: .now)
        #expect(app.pendingInteractions == [open] && app.botBlocks.shuts(chat: key))
        var again: [BotBlocks.Change] = []
        app.botBlocks.changed = { again.append($0) }
        app.botBlocks.refuse(.chat(key)) // once more: what was told in between is old, and the app is told so
        #expect(again.map(\.shut) == [[.chat(key)]])
        #expect(app.withholdingBlocked(open, toldAt: old).isWithheld && !app.withholdingBlocked(open, toldAt: .now).isWithheld)
    }

    @Test func aCardGoesQuietInPlaceAndComesBackWholeFromTheHub() async throws {
        let app = AppModel(stateFolder: folder)
        app.receiveLiveInteraction(try card("ix", chat: "side", blocked: false))
        app.receiveLiveInteraction(try card("ix", chat: "side", blocked: true))
        #expect(app.pendingInteractions.map(\.isWithheld) == [true])
        app.replaceInteractions("", [try card("ix", chat: "side", blocked: false)], askedAt: Date(timeIntervalSinceNow: -60)) // asked before the block
        #expect(app.pendingInteractions.map(\.isWithheld) == [true])
        app.replaceInteractions("", [try card("ix", chat: "side", blocked: false)], askedAt: .now)
        #expect(app.pendingInteractions.map(\.sessionTitle) == ["Private plan"])
        #expect(app.pendingInteractions.map(\.toolName) == ["Ask"]) // whole again, not only its name
        app.replaceInteractions("", [try card("ix", chat: "side", blocked: true)], askedAt: .now)
        #expect(app.pendingInteractions.map(\.isWithheld) == [true])
        #expect(app.pendingInteractions.count == 1)
    }
}
