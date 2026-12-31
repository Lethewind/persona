import Foundation
import PersonaAssistant
import PersonaWire

/// The sidebar's conversations by day, newest first: Today, Yesterday, Previous 7 Days, Earlier (and those without a time).
nonisolated extension AssistantSidebarGroups.Attention {
    /// Waiting for You's heading (the running and unread chats have none: they stay in Recent).
    static var waitingTitle: String { String(localized: "Waiting for You [Assistant Sidebar dd81ed]") }

    /// The fold row's words (#28606): "3 more running" for one kind, "5 more: 2 running, 3 unread" for several.
    static func foldedText(_ folded: [Self: Int]) -> String {
        let kinds = allCases.filter { (folded[$0] ?? 0) > 0 }
        let total = kinds.reduce(0) { $0 + (folded[$1] ?? 0) }
        if kinds.count == 1, let kind = kinds.first {
            switch kind {
            case .waiting: return String(localized: "\(total) more waiting for you [Assistant Sidebar 75a65b]")
            case .running: return String(localized: "\(total) more running [Assistant Sidebar f54ff7]")
            case .unread: return String(localized: "\(total) more unread [Assistant Sidebar 058f30]")
            }
        }
        let parts = kinds.map { kind -> String in
            let n = folded[kind] ?? 0
            switch kind {
            case .waiting: return String(localized: "\(n) waiting for you [Assistant Sidebar f33b5b]")
            case .running: return String(localized: "\(n) running [Assistant Sidebar cc10db]")
            case .unread: return String(localized: "\(n) unread [Assistant Sidebar dc1b1a]")
            }
        }.joined(separator: String(localized: ", [List Separator]"))
        return String(localized: "\(total) more: \(parts) [Assistant Sidebar 4b11bf]")
    }
}

nonisolated enum AssistantSidebarGroups {
    static let older = String(localized: "Earlier")

    struct Group: Equatable {
        var title: String
        var sessions: [Session]
    }

    /// One row in Directions, keyed by the hub's opaque direction id. A real conversation wins if both representations
    /// exist. `target` belongs only to an outside direction and is navigation metadata, never row or fold identity.
    struct DirectionEntry: Identifiable, Equatable {
        var id: String
        var session: Session?
        var outside: DirectionTree.Direction?

        init(id: String, session: Session? = nil, outside: DirectionTree.Direction? = nil) {
            self.id = id
            self.session = session
            self.outside = outside
        }

        var target: SessionKey? { session == nil ? outside?.externalTarget : nil }
        /// A targetless outside row has no navigation and no disclosure chevron, even if its tree entry lists tasks.
        var canDisclose: Bool { session != nil || target != nil }
    }

    /// The sidebar's Directions in `leaders`' order (the hub's), never the main one. Listed conversations come first;
    /// otherwise a current outside direction can stand on its own. An id described by neither stays omitted (#8236).
    static func directions(
        _ sessions: [Session], leaders: [String], main: SessionKey?,
        outside: [String: DirectionTree.Direction] = [:]
    ) -> [DirectionEntry] {
        var conversations: [String: Session] = [:]
        for session in sessions where conversations[session.sessionID] == nil {
            conversations[session.sessionID] = session
        }
        return leaders.compactMap { id in
            if id == main?.sessionID { return nil }
            if let session = conversations[id] { return DirectionEntry(id: id, session: session) }
            if let direction = outside[id], direction.isExternal {
                return DirectionEntry(id: id, outside: direction)
            }
            return nil
        }
    }

    /// Pinned conversations in server order (newest-pinned-first), excluding main, background supervisor,
    /// archived/deleted sessions, and (on legacy non-orthogonal hubs) active directions (#31269, #32533).
    static func pinned(
        _ sessions: [Session], pinnedIDs: [String], leaders: [String], main: SessionKey?, background: String?,
        orthogonal: Bool = false
    ) -> [Session] {
        guard !pinnedIDs.isEmpty else { return [] }
        let lead = orthogonal ? Set<String>() : Set(leaders)
        var byID: [String: Session] = [:]
        for session in sessions where session.archived != true && session.deleted != true && byID[session.sessionID] == nil {
            byID[session.sessionID] = session
        }
        var seen = Set<String>()
        return pinnedIDs.compactMap { id in
            guard !id.isEmpty, id != main?.sessionID, id != background, !lead.contains(id),
                  seen.insert(id).inserted, let session = byID[id] else { return nil }
            return session
        }
    }

    /// How many conversations the sidebar's Recent lists (#4873) while the hub's `core/navigation.sidebar-conversations`
    /// placement sets no limit; the rest are in All Chats.
    static let defaultRecentLimit = 5

    /// Recent's places for the region's placement `limit` (#28869), as the web reads it (`projectSidebarConversations`):
    /// none set, or one the hub should never send (below 0), keeps `defaultRecentLimit`; 0 lists every ordinary chat;
    /// any other number is the count. The attention limit is not part of it (#28606).
    static func recentLimit(placement: Int?) -> Int {
        guard let placement, placement >= 0 else { return defaultRecentLimit }
        return placement == 0 ? Int.max : placement
    }

    /// How many chats waiting on you, running or unread show together before a row folds the rest (#28606). Not measured
    /// from anyone's chats: 8 was picked first, then set to the most that still leaves Recent's first other chat on the
    /// drawer's first screen of the smallest iPhone (iPhone SE, 3rd generation, default text size) in any mix; with 6,
    /// more waiting chats than that and the fold row under them pushed it under the bottom bar.
    /// Fixed here: no setting changes it, on iPhone or iPad.
    static let attentionLimit = 5

    /// What takes none of Recent's places (#28606): a chat waiting on you (a question or an approval, or a reply that
    /// asked you something), one at work, one holding a reply nobody has read. Just Finished stays an ordinary chat.
    enum Attention: CaseIterable, Sendable { case waiting, running, unread }

    static func attention(of s: Session) -> Attention? {
        // the order matters: a chat waiting on you is that before anything else
        if s.state == .needsYou { return .waiting }
        if case .asks = s.agentView.reason { return .waiting }
        if s.state == .working { return .running }
        if s.state == .unread { return .unread }
        return nil
    }

    /// The sidebar's chats under its directions (#28606), as on the web: Waiting for You, then Recent, which keeps its
    /// running and unread chats in its own order and adds the first `recentLimit` of the others. The waiting, running
    /// and unread ones take none of those places and show at most `attentionLimit` together, the places going to the
    /// waiting ones first, then in Recent's order.
    struct Sections: Equatable {
        var waiting: [Session] = []
        var recent: [Session] = []
        /// How many of each kind the limit folds away; the same while they are shown (the row then offers Show Less).
        var folded: [Attention: Int] = [:]
        /// Where the fold row goes: under Waiting for You when the limit reaches into it, else at the end of Recent;
        /// nil with nothing to fold.
        var foldAt: FoldPlace?

        enum FoldPlace: Equatable { case waiting, recent }
    }

    /// `recentLimit`: Recent's places for the other chats (`recentLimit(placement:)`); `limit`: the attention limit.
    /// `open`: the rows past the limit are shown too (a tap on the fold row). `filed`: the chats a direction drawn above
    /// lists (`filed(_:under:)`), which Recent does not repeat, as on the web (`personaChatOrder`). A chat the owner moved
    /// to Agents (`listedInAgents`) is not in Recent either. One waiting on you is in Waiting for You whichever it is: the
    /// app's Agents list does not draw the moved ones, so nothing else would say so.
    static func sections(_ sessions: [Session], leaders: [String], pinned: [String] = [], main: SessionKey?, background: String?,
                         tasks: AssistantTaskChats = .none, withTasks: Bool = false, order: [String] = [],
                         recentLimit: Int = defaultRecentLimit, limit: Int = attentionLimit, open: Bool = false,
                         runningConversationHomes: Set<String> = [],
                         needsYouConversationHomes: Set<String> = [], filed: Set<SessionKey> = []) -> Sections {
        sections(listed: ordered(sessions, leaders: leaders, pinned: pinned, main: main, background: background, tasks: tasks,
                                 withTasks: withTasks, order: order),
                 recentLimit: recentLimit, limit: limit, open: open, runningConversationHomes: runningConversationHomes,
                 needsYouConversationHomes: needsYouConversationHomes, filed: filed)
    }

    /// The sidebar's Recent (#4873, #5195): the newest `recentLimit` conversations by last activity, whoever opened them
    /// (the user, Lark /agent, the Inbox…; a row says which with its source's mark), except the main one, the
    /// directions (listed above it), the hub's built-in background supervisor (#4927, listed with the scheduled tasks'
    /// ones in All Chats only) and the scheduled tasks' own chats (#6228: those have their own Scheduled Tasks entry and
    /// stay in All Chats). `tasks` also catches a task chat a hub did not mark with `origin` (#2838). `sessions` are the
    /// open ones (no archived). `leaders`: the directions' session ids; `background`: the background supervisor's.
    /// `withTasks`: the user's Show Scheduled Task Chats (#8324) brings those last two back, by time with the rest.
    /// `order`: the user's own order (#23285, `ConversationOrder`): the conversations it names first, in it, then the rest
    /// by time; Recent is the first `recentLimit` of that that neither waits on you, works nor is unread (#28606: those
    /// are `sections`' own), as on the web.
    static func recent(_ sessions: [Session], leaders: [String], pinned: [String] = [], main: SessionKey?, background: String?, tasks: AssistantTaskChats = .none,
                       withTasks: Bool = false, order: [String] = [], recentLimit: Int = defaultRecentLimit) -> [Session] {
        sections(sessions, leaders: leaders, pinned: pinned, main: main, background: background, tasks: tasks, withTasks: withTasks,
                 order: order, recentLimit: recentLimit).recent
    }

    /// No direction or task hierarchy in Chats. Keep the user's order, custom conversation groups
    /// (preserving order and colors), and the existing scheduled-chat policy; an unanswered request
    /// always stays reachable, whatever opened its conversation.
    static func history(_ all: [Session], main: SessionKey?, pins: [String], background: String?, order: [String],
                        tasks: AssistantTaskChats, includeTasks: Bool,
                        groups: [ConversationGroup] = []) -> (pinned: [Session], groups: [ConversationGroups.Section], recent: [Session]) {
        let eligible = all.filter {
            $0.key != main && $0.sessionID != background && $0.archived != true && $0.deleted != true && !$0.unlisted
                && ($0.listedInAgents != true || $0.state == .needsYou)
        }
        let fixed = pinned(eligible, pinnedIDs: pins, leaders: [], main: main, background: background)
        let used = Set(fixed.map(\.key))
        let rest = eligible.filter {
            !used.contains($0.key) && (includeTasks || $0.state == .needsYou || AutoConversations.source(of: $0, tasks: tasks) != .task)
        }
        let sorted = ConversationOrder.sorted(rest, by: order)
        let groupSections = ConversationGroups.split(sorted.filter { $0.listedInAgents != true }, into: groups).sections.map { section in
            var s = section
            var waiting = 0
            for chat in s.sessions where attention(of: chat) == .waiting {
                waiting += 1
            }
            s.waitingCount = waiting
            return s
        }
        let groupedKeys = Set(groupSections.flatMap { $0.sessions.map(\.key) })
        let recent = groupedKeys.isEmpty ? sorted : sorted.filter { !groupedKeys.contains($0.key) }
        return (fixed, groupSections, recent)
    }

    /// Recent's list before any limit: the chats `recent` describes, in the user's order, then by time.
    static func ordered(_ sessions: [Session], leaders: [String], pinned: [String] = [], main: SessionKey?, background: String?, tasks: AssistantTaskChats = .none,
                        withTasks: Bool = false, order: [String] = []) -> [Session] {
        let lead = Set(leaders)
        let pin = Set(pinned)
        let rest = sessions.filter {
            $0.key != main && !lead.contains($0.sessionID) && !pin.contains($0.sessionID)
                && (withTasks || ($0.sessionID != background && AutoConversations.source(of: $0, tasks: tasks) != .task))
        }
        return ConversationOrder.sorted(newestFirst(rest), by: order)
    }

    /// The sidebar's Persona chats as it lists them (#28723, #31269): Directions, then Pinned, then the owner's groups,
    /// then Waiting for You and Recent (`sections`), then the rest of Recent's list (`ordered`, All Chats' only). The
    /// sidebar draws them from it, and Forward To lists Persona's chats by it.
    struct Chats {
        var directions: [DirectionEntry]
        var pinned: [Session]
        /// Outside (external) directions folded into Pinned in orthogonal mode (#32533); empty on legacy hubs.
        var pinnedOutside: [DirectionEntry] = []
        /// The groups in the owner's order, empty ones too (`ConversationGroups`). A chat in one is in no list below it,
        /// also while it waits on the owner.
        var groups: [ConversationGroups.Section] = []
        var sections: Sections
        var rest: [Session]
    }

    /// What the order is made from, as values: the hub's settings, the direction tree and the open page. The app fills it
    /// in `chats`; the cases shared with the web do in `SidebarChatsFixtureTests` (`spec/fixtures/sidebar-chats`), so
    /// both go through `arrange`.
    struct Facts: Equatable {
        var main: SessionKey?
        var background: String?
        var leaders: [String] = []
        var outside: [String: DirectionTree.Direction] = [:]
        var pinnedIDs: [String] = []
        var orthogonal = false
        var tasks = AssistantTaskChats.none
        var withTasks = false
        var order: [String] = []
        var groups: [ConversationGroup] = []
        var recentLimit = AssistantSidebarGroups.defaultRecentLimit
        /// The chats with work running, or something waiting on the owner, under them in the tree.
        var running: Set<String> = []
        var needsYou: Set<String> = []
        /// What the directions list, when their rows are drawn with it; none for a list without those rows (Forward To).
        var filedChats: [String: Set<FiledChat>] = [:]
        /// The chats a direction lists that stay in Recent all the same: the open one, whose row says where you are, one on
        /// its way to or from a direction (`keeps`), and one with something of its own waiting on the owner, which the
        /// row under a direction does not say (`asking`).
        var keeps: Set<SessionKey> = []
        var asking: Set<String> = []
        var assistantMachine: String?
        /// The rows past the attention limit are shown too (Forward To lists them in their place).
        var open = false
    }

    /// `all` (the open conversations) as the sidebar lists them.
    /// The chats among `sessions` that the directions drawn now list under them: `chats` is each direction's
    /// (`DirectionFilings.filedChats`), `shown` the ids of the ones drawn with something to open.
    static func filed(_ sessions: [Session], under shown: [String], chats: [String: Set<FiledChat>],
                      assistantMachine: String?) -> Set<SessionKey> {
        let listed = shown.reduce(into: [String: [FiledChat]]()) { out, id in
            for chat in chats[id] ?? [] { out[chat.sessionID, default: []].append(chat) }
        }
        guard !listed.isEmpty else { return [] }
        return Set(sessions.lazy.filter { s in
            listed[s.sessionID]?.contains { $0.names(s, assistantMachine: assistantMachine) } == true
        }.map(\.key))
    }

    /// Builds the value-typed `Facts` snapshot for `arrange` from live `AppModel` state (keeping SwiftUI observation
    /// tracking intact when called inside `body`, while allowing `SidebarFeed` to cache the projected `Chats`).
    @MainActor static func makeFacts(model: AppModel, tasks: AssistantTaskChats, open: Bool,
                                     filedChats: [String: Set<FiledChat>] = [:], keeps: Set<SessionKey> = [],
                                     includeGroups: Bool = false) -> Facts {
        var f = Facts(main: model.assistantMain, background: model.assistantConfig?.backgroundSupervisor,
                      leaders: model.assistantLeaders, outside: model.outsideDirections,
                      pinnedIDs: model.conversationPinsSupported ? model.pinnedConversationIDs : [],
                      orthogonal: model.conversationPinsOrthogonal, tasks: tasks, withTasks: model.recentTaskChats,
                      order: model.conversationOrder, filedChats: filedChats, keeps: keeps,
                      assistantMachine: model.assistantConfig?.machineID, open: open)
        f.recentLimit = recentLimit(placement: model.hub?.sidebarShellPlacements.sidebar?.limit)
        if includeGroups {
            f.groups = model.sidebarConversationGroups
        }
        if f.orthogonal, let treeLeaders = model.directionTree?.leaders {
            for node in treeLeaders {
                if node.running { f.running.insert(node.id) }
                if node.counts.needsYou > 0 { f.needsYou.insert(node.id) }
            }
        }
        return f
    }

    /// `arrange` with the app's facts. `all`: the open conversations the sidebar shows; `tasks`: the scheduled tasks' chats
    /// it knows (`AssistantTaskChatsStore`); `open`, `filedChats`, `keeps`: `Facts`. Recent's places follow the hub's
    /// `core/navigation.sidebar-conversations` placement limit (`recentLimit(placement:)`).
    @MainActor static func chats(_ all: [Session], model: AppModel, tasks: AssistantTaskChats, open: Bool,
                                 filedChats: [String: Set<FiledChat>] = [:], keeps: Set<SessionKey> = [],
                                 includeGroups: Bool = false) -> Chats {
        arrange(all, makeFacts(model: model, tasks: tasks, open: open, filedChats: filedChats, keeps: keeps, includeGroups: includeGroups))
    }

    /// Newest first, a fixed order for equal times (the sidebar's Recent).
    static func newestFirst(_ sessions: [Session]) -> [Session] {
        sessions.sorted {
            let a = $0.updatedAt ?? .distantPast, b = $1.updatedAt ?? .distantPast
            return a != b ? a > b : $0.sessionID < $1.sessionID
        }
    }

    static func group(_ sessions: [Session], now: Date = .now, calendar: Calendar = .current) -> [Group] {
        let sorted = sessions.sorted {
            let a = $0.updatedAt ?? .distantPast, b = $1.updatedAt ?? .distantPast
            return a != b ? a > b : $0.sessionID < $1.sessionID // a fixed order for equal times
        }
        let today = calendar.startOfDay(for: now)
        let yesterday = calendar.date(byAdding: .day, value: -1, to: today) ?? today
        let week = calendar.date(byAdding: .day, value: -7, to: today) ?? today
        var out: [Group] = []
        for s in sorted {
            let title: String
            if let d = s.updatedAt, d.isMeaningful {
                title = d >= today ? String(localized: "Today") : d >= yesterday ? String(localized: "Yesterday") : d >= week ? String(localized: "Previous 7 Days") : older
            } else {
                title = older
            }
            if out.last?.title == title { out[out.count - 1].sessions.append(s) } else { out.append(Group(title: title, sessions: [s])) }
        }
        return out
    }
}

/// The sidebar's search: a conversation matches on its title or its last message, ignoring case and width.
nonisolated enum AssistantSidebarSearch {
    /// `names`: the directions' names by session id; a direction is found by its name too.
    static func filter(_ sessions: [Session], _ query: String, names: [String: String] = [:]) -> [Session] {
        let q = query.trimmingCharacters(in: .whitespaces)
        guard !q.isEmpty else { return sessions }
        let opts: String.CompareOptions = [.caseInsensitive, .widthInsensitive, .diacriticInsensitive]
        return sessions.filter {
            $0.title.range(of: q, options: opts) != nil || ($0.lastText ?? "").range(of: q, options: opts) != nil
                || (names[$0.sessionID] ?? "").range(of: q, options: opts) != nil
        }
    }
}

nonisolated extension AssistantSidebarGroups {
    /// `sections` of a list already in its order (`ordered`).
    static func sections(listed: [Session], recentLimit: Int, limit: Int = attentionLimit, open: Bool,
                         runningConversationHomes: Set<String>, needsYouConversationHomes: Set<String>,
                         filed: Set<SessionKey>) -> Sections {
        func rowAttention(_ s: Session) -> Attention? {
            if needsYouConversationHomes.contains(s.sessionID) { return .waiting }
            return attention(of: s)
        }
        let waiting = listed.filter { rowAttention($0) == .waiting }
        let rest = listed.filter { rowAttention($0) != .waiting && $0.listedInAgents != true && !filed.contains($0.key) }
        let over = Array((waiting + rest.filter {
            !runningConversationHomes.contains($0.sessionID) && rowAttention($0) != nil
        }).dropFirst(limit))
        var out = Sections()
        for s in over { if let kind = rowAttention(s) { out.folded[kind, default: 0] += 1 } }
        let hidden = open ? Set<String>() : Set(over.map(\.sessionID))
        out.waiting = waiting.filter { !hidden.contains($0.sessionID) }
        var ordinary = 0
        out.recent = rest.filter { s in
            if hidden.contains(s.sessionID) { return false }
            if attention(of: s) != nil || runningConversationHomes.contains(s.sessionID) { return true }
            ordinary += 1
            return ordinary <= recentLimit
        }
        if !over.isEmpty { out.foldAt = waiting.count > limit ? .waiting : .recent }
        return out
    }

    static func arrange(_ all: [Session], _ f: Facts) -> Chats {
        let pinnedRows = pinned(all, pinnedIDs: f.pinnedIDs, leaders: f.leaders, main: f.main, background: f.background,
                                orthogonal: f.orthogonal)
        let shownPinnedIDs = pinnedRows.map(\.sessionID)
        let allDirections = directions(all, leaders: f.leaders, main: f.main, outside: f.outside)
        let listed = ordered(all, leaders: f.orthogonal ? [] : f.leaders, pinned: shownPinnedIDs, main: f.main,
                             background: f.background, tasks: f.tasks, withTasks: f.withTasks, order: f.order)
        let groups = ConversationGroups.split(listed.filter { $0.listedInAgents != true }, into: f.groups).sections
        let grouped = Set(groups.flatMap { $0.sessions.map(\.key) })
        let free = grouped.isEmpty ? listed : listed.filter { !grouped.contains($0.key) }
        var filedRows = Set<SessionKey>()
        if !f.filedChats.isEmpty {
            let leaders = Set(f.leaders)
            // Orthogonal pins draw only the pinned directions and the outside ones; the others are ordinary rows.
            let shown = f.orthogonal
                ? shownPinnedIDs.filter(leaders.contains) + allDirections.filter { $0.session == nil && $0.canDisclose }.map(\.id)
                : allDirections.filter(\.canDisclose).map(\.id)
            filedRows = filed(free, under: shown, chats: f.filedChats, assistantMachine: f.assistantMachine)
                .filter { !f.keeps.contains($0) && !f.asking.contains($0.sessionID) }
        }
        let drawn = sections(listed: free, recentLimit: f.recentLimit, open: f.open, runningConversationHomes: f.running,
                             needsYouConversationHomes: f.needsYou, filed: filedRows)
        let shown = Set((drawn.waiting + drawn.recent).map(\.sessionID))
        return Chats(directions: f.orthogonal ? [] : allDirections, pinned: pinnedRows,
                     pinnedOutside: f.orthogonal ? allDirections.filter { $0.session == nil } : [],
                     groups: groups, sections: drawn, rest: free.filter { !shown.contains($0.sessionID) })
    }
}
