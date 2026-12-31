import Foundation
import Observation
import PersonaWire

/// What one row of the personal Agents says of a bot, as far as blocking goes.
nonisolated struct BotWord: Hashable, Sendable {
    let row: BotRowID
    /// Nil on a row that names no bot: it is about what this row opens and no more, whatever its title.
    let bot: BotAddress?
    let blocked: Bool
    /// The row has no `bot` at all. One registered by hand has it only while its bot is blocked, so this is how it says that
    /// the block is over; to every other row it means nothing.
    let plain: Bool
    /// The chat a tap on the row opens now, and every chat it names.
    let home: SessionKey?
    let chats: Set<SessionKey>

    init(_ session: PersonalAgentSession, group: String) {
        let bot = session.botAddress(group: group)
        row = BotRowID(rawValue: session.id)
        self.bot = bot
        blocked = session.bot?.blocked == true
        plain = session.bot == nil
        home = blocked ? nil : session.botChat(group: group)
        chats = Set((session.bot?.waiting ?? []).compactMap { bot?.key($0.sessionId) } + [home].compactMap(\.self))
    }
}

/// What is blocked on a bot's computer (#50237), by the hub's word alone, and what that shuts: it is not read, opened, written to
/// or answered here. Each word shuts what it is about (docs/protocol/protocol.md, "A bot in a blocked folder"), and each ends by
/// itself: one chat's never shuts another, and a row that is open does not open a chat that was shut for its own.
/// - A row that names its bot: that bot with all its chats, until the same row says otherwise.
/// - A row that names none: what that row opens, until the same row says otherwise.
/// - A card, or a refusal about a chat: that chat, until a list asked for later has it. The card is whole again as the hub tells it.
/// - A refusal about a row: that row, which is then read.
///
/// So a hub out of reach, a read that fails and a restart of the app change nothing. Kept per account and by computer: a bot of the
/// same id elsewhere is another bot.
@MainActor @Observable final class BotBlocks {
    /// What an account keeps: ids only, never what a chat says.
    nonisolated struct Kept: Codable, Equatable, Sendable {
        struct Bot: Codable, Equatable, Sendable {
            /// The bot's own row, as far as known.
            var row: BotRowID?
            /// The rows that say it is blocked: each has to take it back.
            var rows: Set<BotRowID> = []
            var chats: Set<SessionKey> = []
        }
        var bots: [BotAddress: Bot] = [:]
        var rows: [String: Set<BotRowID>] = [:] // by group: rows shut for themselves
        /// Chats shut for themselves, whatever their bot is.
        var alone: Set<SessionKey> = []
        /// Chats of a bot that is open again, until the hub's lists have them or its row opens them.
        var waits: Set<SessionKey> = []

        var isEmpty: Bool { bots.isEmpty && rows.allSatisfy(\.value.isEmpty) && alone.isEmpty && waits.isEmpty }

        func subjects(_ group: String) -> Set<BotSubject> {
            var out = Set(alone.union(waits).lazy.filter { $0.group == group }.map(BotSubject.chat))
            for (address, bot) in bots where address.group == group {
                out.formUnion(bot.chats.map(BotSubject.chat))
                for row in bot.rows.union([bot.row].compactMap(\.self)) { out.insert(.row(row.rawValue, group: group)) }
            }
            for row in rows[group] ?? [] { out.insert(.row(row.rawValue, group: group)) }
            return out
        }
    }

    /// What the last word changed.
    struct Change: Equatable {
        var shut: Set<BotSubject> = []
        var opened: Set<BotSubject> = []
        /// Bots blocked now, or no longer: their cards change also where none of their chats is known.
        var blocked: Set<BotAddress> = []
        var unblocked: Set<BotAddress> = []

        var lifted: Bool { !opened.isEmpty || !unblocked.isEmpty }
        /// The groups something is open again in.
        var groups: Set<String> { Set(unblocked.map(\.group)).union(opened.compactMap(\.group)) }
    }

    private(set) var subjects: Set<BotSubject> = []
    private(set) var bots: Set<BotAddress> = []

    /// Whose word it is (`AppModel.phoneAccount(in:)`): nothing one account was told holds for another.
    @ObservationIgnored var account: (_ group: String) -> String? = { _ in nil }
    /// Whether the hub's lists have the chat now.
    @ObservationIgnored var listed: (SessionKey) -> Bool = { _ in false }
    @ObservationIgnored var changed: (Change) -> Void = { _ in }
    @ObservationIgnored var card: (_ uid: String) -> Interaction? = { _ in nil }
    /// Reads the Bots rows of the bot's group; whether all of them came.
    @ObservationIgnored var read: (BotAddress) async -> Bool = { _ in false }
    /// Reads one row by its id, also one that no list has loaded. False when the hub has no such row, and only then.
    @ObservationIgnored var readRow: (BotRowID, _ group: String) async -> Bool = { _, _ in true }

    @ObservationIgnored private var kept: [String: Kept] = [:]
    /// Which bot's each chat is, as far as any list, row or card has said, and each bot's own row.
    @ObservationIgnored private var owners: [SessionKey: BotAddress] = [:]
    @ObservationIgnored private var rowOf: [BotAddress: BotRowID] = [:]

    // When each thing was last said, by the mark of the read it came with (`ask`): one asked for before is old, whenever it lands.
    @ObservationIgnored private var clock = 0
    private struct RowKey: Hashable { let row: BotRowID, group: String }
    /// `named`: when it last said that a bot is blocked. `vague`: that it is, but no longer whose; or it is gone.
    private struct RowSaid { var asked = 0, named = 0, vague = false }
    /// `open`: when a row that names it last said that it is not blocked.
    private struct BotSaid { var asked = 0, open = 0, shut = Shut(), lifted = Date.distantPast }
    /// Since when a chat or a bot is shut, by the clock and for what was told with a time.
    private struct Shut { var mark = 0, at = Date.distantPast, refused = false }
    @ObservationIgnored private var rowSaid: [RowKey: RowSaid] = [:]
    @ObservationIgnored private var botSaid: [BotAddress: BotSaid] = [:]
    @ObservationIgnored private var shutAt: [SessionKey: Shut] = [:]
    /// When a chat was last opened: a list of cards asked for before says nothing of it now.
    @ObservationIgnored private var openedAt: [SessionKey: Date] = [:]
    /// The mark of the list a later page belongs to: the hub froze it with the first page.
    @ObservationIgnored private var windows: [Window: Int] = [:]
    /// Blocked bots of which a list had a chat since.
    @ObservationIgnored private var doubted: Set<BotAddress> = []
    /// The groups whose rows are being read, and whether to read them once more after.
    @ObservationIgnored private var reading: [String: Bool] = [:]
    /// The rows the hub named and nothing has read since, by group, each with when it was named; and how many are being read.
    @ObservationIgnored private var named: [String: [BotRowID: Int]] = [:]
    @ObservationIgnored private var rowReads: [String: Int] = [:]
    @ObservationIgnored private var cards: Set<String> = []
    @ObservationIgnored private let folder: URL?
    @ObservationIgnored private nonisolated let shut = ShutSubjects()

    init(folder: URL? = nil) { self.folder = folder }

    // MARK: What is shut

    func shuts(chat key: SessionKey) -> Bool { subjects.contains(.chat(key)) }
    func shuts(row id: String, group: String) -> Bool { subjects.contains(.row(id, group: group)) }
    /// `toldAt`: when the hub told the card like this. One told as open after its chat was shut for its own is open again; the chat
    /// may still wait for its list.
    func shuts(_ card: Interaction, toldAt: Date) -> Bool {
        if card.isWithheld || address(of: card).map(bots.contains) == true { return true }
        return shuts(chat: card.sessionKey) && toldAt <= shutAt[card.sessionKey]?.at ?? .distantPast
    }
    func owner(of key: SessionKey) -> BotAddress? { owners[key] }
    /// Whose chat an open page is on, also once its session has left the lists: that says nothing of a block, and only the
    /// bot's row can, for a subscription that is open just falls silent.
    func bot(of key: SessionKey, _ session: Session?) -> BotAddress? { BotAddress(session) ?? owners[key] }

    // MARK: What the hub says

    /// The mark a read takes before it leaves, for `hear(_:group:asked:)`.
    func ask() -> Int { clock += 1; return clock }

    /// A list that a group's hub gives in pages. A cursor is one list's own word: another list's, or another hub's, can read the same.
    nonisolated enum Paged: Hashable { case sessions(String), rows(String) }
    private struct Window: Hashable { let list: Paged, cursor: String }

    /// The mark of one page of a list, for `hear(page:)` and `hear(rows:)`: a page after the first is as old as that one, and 0 is of no known age.
    func ask(page cursor: String?, of list: Paged) -> Int { cursor.map { windows[Window(list: list, cursor: $0)] ?? 0 } ?? ask() }
    func hear(page: [Session], next cursor: String?, group: String, asked: Int) {
        keep(cursor, of: .sessions(group), asked: asked)
        hear(sessions: page, group: group, asked: asked)
    }
    /// A page of no known age can say that a bot is blocked, and never that one is not: a block kept from the last run has no mark
    /// to be compared with.
    func hear(rows page: [BotWord], next cursor: String?, group: String, asked: Int) {
        keep(cursor, of: .rows(group), asked: asked)
        hear(asked > 0 ? page : page.filter(\.blocked), group: group, asked: asked)
    }

    private func keep(_ cursor: String?, of list: Paged, asked: Int) {
        guard let cursor else { return }
        if windows.count >= 32, let oldest = windows.min(by: { $0.value < $1.value })?.key { windows[oldest] = nil }
        windows[Window(list: list, cursor: cursor)] = asked
    }

    func hear(_ words: [BotWord], group: String, asked: Int) {
        guard !words.isEmpty else { return }
        for word in words { if let bot = word.bot { for chat in word.chats { owners[chat] = bot } } }
        var touched = Set<BotAddress>(), homes: [BotAddress: SessionKey] = [:], old: [BotRowID] = [], unsure: BotAddress?, isVague = false
        edit(group) { kept in
            for word in words where asked >= rowSaid[RowKey(row: word.row, group: group)]?.asked ?? 0 {
                let key = RowKey(row: word.row, group: group)
                rowSaid[key, default: RowSaid()].asked = asked
                let named = kept.bots.filter { $0.key.group == group && $0.value.rows.contains(word.row) }.keys
                if word.blocked, word.bot == nil {
                    kept.rows[group, default: []].insert(word.row)
                    if !named.isEmpty, rowSaid[key]?.vague == false { // whose, the hub may only not know yet: the bot's own row says
                        rowSaid[key]?.vague = true
                        isVague = true
                    }
                    touched.formUnion(named)
                    continue
                }
                kept.rows[group]?.remove(word.row)
                guard let bot = word.bot else {
                    guard word.plain else { continue }
                    for bot in named { kept.bots[bot]?.rows.remove(word.row) }
                    touched.formUnion(named)
                    continue
                }
                botSaid[bot, default: BotSaid()].asked = asked
                if !word.blocked || rowOf[bot] == nil { rowOf[bot] = word.row }
                for bot in named where bot != word.bot || !word.blocked { kept.bots[bot]?.rows.remove(word.row) }
                touched.formUnion(named)
                if word.blocked {
                    rowSaid[key] = RowSaid(asked: asked, named: asked)
                    block(bot, by: word.row, in: &kept)
                } else {
                    botSaid[bot]?.open = asked
                    homes[bot] = word.home
                    touched.insert(bot)
                }
            }
            // After all of them: two rows of one answer can tell of one bot, in any order.
            for bot in touched { settle(bot, in: &kept, old: &old, unsure: &unsure) }
            for (bot, home) in homes where kept.bots[bot] == nil && asked > shutAt[home]?.mark ?? 0 { kept.waits.remove(home) }
        }
        readRows(old, group: group)
        if isVague, let unsure { readAgain(unsure) }
    }

    /// Lifts the bot once no row says any more that it is blocked. One that is gone, or says it no longer of a bot, gives way to a
    /// newer word of the bot's own row; any other that is older than that word is read again.
    private func settle(_ bot: BotAddress, in kept: inout Kept, old: inout [BotRowID], unsure: inout BotAddress?) {
        guard var entry = kept.bots[bot] else { return }
        let open = botSaid[bot]?.open ?? 0
        func said(_ row: BotRowID) -> RowSaid { rowSaid[RowKey(row: row, group: bot.group)] ?? RowSaid() }
        entry.rows = entry.rows.filter { !(said($0).vague && said($0).named < open) }
        guard entry.rows.isEmpty else {
            kept.bots[bot] = entry
            old += entry.rows.filter { said($0).asked < open }
            if entry.rows.allSatisfy({ said($0).vague }) { unsure = bot }
            return
        }
        kept.bots[bot] = nil
        doubted.remove(bot)
        botSaid[bot, default: BotSaid()].lifted = .now
        // Its chats open as the hub's lists have them; one they do not have waits until they do.
        for chat in entry.chats where !kept.alone.contains(chat) && !listed(chat) {
            kept.waits.insert(chat)
            shutAt[chat] = botSaid[bot]?.shut
        }
    }

    private func block(_ bot: BotAddress, by row: BotRowID, in kept: inout Kept) {
        doubted.remove(bot)
        if kept.bots[bot] == nil { botSaid[bot, default: BotSaid()].shut = Shut(mark: ask(), at: .now) }
        var entry = kept.bots[bot] ?? Kept.Bot()
        entry.rows.insert(row)
        entry.row = rowOf[bot] ?? entry.row
        entry.chats.formUnion(owners.lazy.filter { $0.value == bot }.map(\.key))
        kept.bots[bot] = entry
        kept.waits.subtract(entry.chats)
    }

    /// Shuts this chat and no other. True when it was not shut for its own before.
    @discardableResult private func shutAlone(_ chat: SessionKey, refused: Bool, in kept: inout Kept) -> Bool {
        shutAt[chat] = Shut(mark: ask(), at: .now, refused: refused || shutAt[chat]?.refused == true)
        kept.waits.remove(chat)
        return kept.alone.insert(chat).inserted
    }

    /// Session rows as an answer of the hub has them, never the app's own copies: `asked` is the mark of its request, nil for what
    /// the hub pushes. It lists no chat that is shut, so one that it lists since is open.
    func hear(sessions: [Session], group: String, asked: Int? = nil) {
        let asked = asked ?? ask()
        let news = sessions.filter { $0.bot != nil || shuts(chat: $0.key) }
        guard !news.isEmpty else { return }
        for row in news { if let bot = BotAddress(row) { owners[row.key] = bot } }
        var unsure: BotAddress?
        edit(group) { kept in
            for row in news {
                if row.isWithheld { shutAlone(row.key, refused: false, in: &kept); continue }
                opened([row.key], asked: asked, in: &kept)
                guard let bot = owners[row.key], kept.bots[bot] != nil, asked > botSaid[bot]?.shut.mark ?? 0 else { continue }
                kept.bots[bot]?.chats.insert(row.key) // its bot's word stands until the bot's row says another
                doubted.insert(bot)
                unsure = bot
            }
        }
        if let unsure { readAgain(unsure) }
    }

    /// The hub lists `chats` as the bot's, which it does for none that is blocked: a closed one stands in no other list.
    func hear(chats: [SessionKey], of bot: BotAddress, asked: Int) {
        guard asked >= botSaid[bot]?.asked ?? 0 else { return }
        for chat in chats { owners[chat] = bot }
        edit(bot.group) { opened(chats, asked: asked, in: &$0) }
    }

    /// A list asked for at `asked` has these chats.
    private func opened(_ chats: [SessionKey], asked: Int, in kept: inout Kept) {
        for chat in chats where asked > shutAt[chat]?.mark ?? 0 {
            if kept.alone.remove(chat) != nil || kept.waits.remove(chat) != nil { shutAt[chat] = nil }
        }
    }

    /// Rows the app has: whose chats they are, and no word on a block. They can be from the last run, or from a list read long ago.
    func know(sessions: [Session], group: String) {
        edit(group) { kept in
            for row in sessions {
                guard let bot = BotAddress(row) else { continue }
                owners[row.key] = bot
                if kept.bots[bot] != nil { kept.bots[bot]?.chats.insert(row.key) }
            }
        }
    }

    /// A card as the hub sent it, `askedAt` for one read in a list. A blocked one shuts its chat, not its bot, though it names it:
    /// whether that is blocked too, the bot's own row says.
    func hear(_ card: Interaction, askedAt: Date? = nil) {
        guard card.bot != nil else { return }
        let bot = address(of: card)
        if let bot, !card.isSessionless { owners[card.sessionKey] = bot }
        if card.isWithheld {
            let since = max(openedAt[card.sessionKey] ?? .distantPast, bot.flatMap { botSaid[$0]?.lifted } ?? .distantPast)
            if card.isSessionless || askedAt ?? .distantFuture < since { return }
            var isNew = false
            edit(card.group) { isNew = shutAlone(card.sessionKey, refused: false, in: &$0) }
            if isNew, let bot, !bots.contains(bot) { readAgain(bot) }
        } else if let bot, bots.contains(bot) {
            readAgain(bot)
        }
    }

    /// The hub says that the rows `ids` changed; none named is all of them. While something of the group's is shut or a bot's
    /// chat is `open`, each is read by its id, for the word may be on a row that no list has loaded or that did not name the bot
    /// before (one registered by hand). Its answer tells whose it is, never its title.
    func rowsChanged(_ ids: [String], group: String, open: [SessionKey] = []) {
        let shut = subjects.filter { $0.group == group }
        let chats = open.compactMap { owners[$0] } + shut.compactMap { if case .chat(let key) = $0 { owners[key] } else { nil } }
        let mine = bots.union(chats).filter { $0.group == group }
        guard !mine.isEmpty || !shut.isEmpty else { return }
        guard ids.isEmpty else { return readRows(ids.map(BotRowID.init(rawValue:)), group: group) }
        if let bot = mine.first { readAgain(bot) }
        readRows(shut.compactMap { if case .row(let id, _) = $0 { BotRowID(rawValue: id) } else { nil } }, group: group)
    }

    /// The hub has the row no more, so it never says that the block is over: the bot's own row does, or a list that has its chat.
    private func gone(_ row: BotRowID, group: String) {
        var old: [BotRowID] = [], unsure: BotAddress?
        edit(group) { kept in
            for bot in kept.bots.filter({ $0.key.group == group && $0.value.rows.contains(row) }).keys {
                rowSaid[RowKey(row: row, group: group), default: RowSaid()].vague = true
                if doubted.contains(bot) { botSaid[bot, default: BotSaid()].open = ask() }
                settle(bot, in: &kept, old: &old, unsure: &unsure)
            }
        }
        if let unsure, !doubted.contains(unsure) { readAgain(unsure) }
    }

    /// Reads the rows by id, a few at a time. One that a list brought meanwhile is not read again. A row that cannot be read says
    /// nothing.
    private func readRows(_ rows: [BotRowID], group: String) {
        guard !rows.isEmpty else { return }
        let now = ask()
        for row in rows { named[group, default: [:]][row] = now }
        while rowReads[group, default: 0] < min(4, named[group]?.count ?? 0) {
            rowReads[group, default: 0] += 1
            Task {
                while let (row, since) = named[group]?.popFirst() {
                    guard rowSaid[RowKey(row: row, group: group)]?.asked ?? 0 <= since else { continue }
                    if await !readRow(row, group) { gone(row, group: group) }
                }
                rowReads[group, default: 1] -= 1
            }
        }
    }

    /// The group's hub answers again, for the account it has now: what it said of its bots may have changed meanwhile.
    func connected(_ group: String) {
        publish()
        rowsChanged([], group: group)
    }

    /// The hub refused a request about the chat. Asking again tells no more: the next list does.
    func refusedLately(_ key: SessionKey) -> Bool { shutAt[key]?.refused == true }

    /// Asks for the rows once more, one read at a time, when something says that a block may be over.
    private func readAgain(_ bot: BotAddress) {
        guard reading[bot.group] == nil else { reading[bot.group] = true; return }
        reading[bot.group] = false
        Task {
            repeat {
                reading[bot.group] = false
                let asked = ask()
                if await read(bot) { believeLists(of: bot.group, asked: asked) }
            } while reading[bot.group] == true
            reading[bot.group] = nil
        }
    }

    /// The bots a whole read of the Bots page said nothing of: the rows that named one are read by their ids, for that page does not
    /// have every row.
    private func believeLists(of group: String, asked: Int) {
        let silent = doubted.filter { $0.group == group && botSaid[$0]?.asked ?? 0 < asked }
        let kept = kept[account(group) ?? ""] ?? Kept()
        readRows(silent.flatMap { kept.bots[$0]?.rows ?? [] }, group: group)
    }

    /// The hub refused a request about `subject`: that chat, or that row, and nothing else of the bot's.
    func refuse(_ subject: BotSubject) {
        switch subject {
        case .chat(let key):
            var isNew = false
            edit(key.group) { isNew = shutAlone(key, refused: true, in: &$0) }
            if !isNew { changed(Change(shut: [subject])) } // refused once more: what was told in between is old
            if isNew, let bot = owners[key], !bots.contains(bot) { readAgain(bot) }
        case .row(let id, let group):
            let row = BotRowID(rawValue: id)
            rowSaid[RowKey(row: row, group: group), default: RowSaid()].asked = ask()
            edit(group) { $0.rows[group, default: []].insert(row) }
            readRows([row], group: group)
        case .card(let uid):
            if let key = card(uid)?.sessionKey { refuse(.chat(key)) }
        }
    }

    private func address(of card: Interaction) -> BotAddress? {
        card.bot.flatMap { BotAddress(group: card.group, machine: card.machineID, bot: $0.id) } ?? owners[card.sessionKey]
    }

    // MARK: Keeping it

    private static let file = "bot-blocks"

    /// Before anything saved is shown: a block known at the last quit holds from the first frame.
    func restore() {
        guard let saved = LocalStateStore.load(Self.file, as: [String: Kept].self, in: folder) else { return }
        for (account, was) in saved where kept[account] == nil {
            kept[account] = was
            for (bot, known) in was.bots {
                rowOf[bot] = known.row
                for chat in known.chats { owners[chat] = bot }
            }
        }
        publish()
    }

    private func edit(_ group: String, _ change: (inout Kept) -> Void) {
        let account = account(group) ?? ""
        let was = kept[account] ?? Kept()
        var now = was
        change(&now)
        guard now != was else { return }
        kept[account] = now.isEmpty ? nil : now
        LocalStateStore.saveIfChanged(Self.file, kept, in: folder)
        publish()
    }

    private func publish() {
        var nextSubjects = Set<BotSubject>(), nextBots = Set<BotAddress>()
        for (account, kept) in kept {
            let groups = Set(kept.bots.keys.map(\.group)).union(kept.rows.keys).union(kept.alone.union(kept.waits).map(\.group))
            for group in groups where (self.account(group) ?? "") == account {
                nextSubjects.formUnion(kept.subjects(group))
                nextBots.formUnion(kept.bots.keys.filter { $0.group == group })
            }
        }
        let change = Change(shut: nextSubjects.subtracting(subjects), opened: subjects.subtracting(nextSubjects),
                            blocked: nextBots.subtracting(bots), unblocked: bots.subtracting(nextBots))
        guard change != Change() else { return }
        subjects = nextSubjects
        bots = nextBots
        shutRequests() // before anything reacts: no request leaves in between
        for case .chat(let key) in change.opened { (shutAt[key], openedAt[key]) = (nil, .now) }
        changed(change)
    }

    /// The cards withheld now, by `uid`: no request answers one. True when one of them was not before.
    @discardableResult func withheld(cards now: Set<String>) -> Bool {
        guard now != cards else { return false }
        defer { cards = now; shutRequests() }
        return !now.isSubset(of: cards)
    }

    private func shutRequests() { shut.all = subjects.union(cards.map(BotSubject.card)) }
}

extension BotBlocks: BotGate {
    nonisolated func shuts(_ subject: BotSubject) -> Bool { shut.contains(subject) }
    nonisolated func refused(_ subject: BotSubject) { Task { @MainActor in refuse(subject) } }
}
