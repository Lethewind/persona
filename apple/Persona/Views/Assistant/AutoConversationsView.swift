import PersonaAssistant
import PersonaKit
import SwiftUI

/// Which All Chats the sidebar opens: filtered to one source of Auto Chats (`AutoConversationSource.id`), or all (nil).
struct AutoConversationsRoute: Identifiable, Hashable {
    var source: String?
    var id: String { source ?? "" }
}

/// All Chats (#3264, docs/protocol/protocol.md「Sidebar」): the assistant's conversations, newest first, filtered along the top by
/// who opened them: All, Mine (the user's own), then each source of Auto Chats that has any. The sidebar's Auto Chats opens
/// it on a source. A tap opens one; a swipe or a long press archives it, as in the sidebar. In the user's own order once
/// there is one (#23285, `ConversationOrder`): a row pressed and held moves, as in Recent, and its menu moves it a step.
/// Archived ends the filters while there are any (#25970, as the web's All Chats): it lists the archived ones, which a
/// swipe or a long press brings back.
struct AutoConversationsView: View {
    /// What the list shows: every conversation, the user's own, archived, or one source's.
    enum Filter: Hashable {
        case all, mine, archived
        case source(String)

        var id: String {
            switch self {
            case .all: "all"
            case .mine: "mine"
            case .archived: "archived"
            case .source(let id): id
            }
        }
    }

    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    @State private var filter: Filter
    @State private var deleting = ConversationDeleteController()
    @State private var creatingGroupFor: ConversationGroupRequest?
    private let taskChats = AssistantTaskChatsStore.shared
    var open: (SessionKey) -> Void

    init(source: String?, open: @escaping (SessionKey) -> Void) {
        _filter = State(initialValue: source.map(Filter.source) ?? .all)
        self.open = open
    }

    var body: some View {
        let everyone = model.assistantConversations.filter { $0.key != model.assistantMain }
        let split = AutoConversations(everyone, tasks: taskChats.known(on: model.api), current: nil,
                                      hubSays: model.hubFeatures.contains(AutoConversationSource.feature))
        let groups = split.bySource(tasks: taskChats.known(on: model.api))
        let shown = ConversationOrder.sorted(
            AssistantSidebarGroups.newestFirst(Self.list(filter, all: everyone, mine: split.mine, groups: groups)),
            by: model.conversationOrder
        )
        let ids = shown.map(\.sessionID)
        let archived = model.archivedConversations
        let orthogonal = model.conversationPinsOrthogonal
        let orthogonalGroups = orthogonal && filter != .archived
            ? Self.orthogonalSections(shown, pinnedIDs: model.pinnedConversationIDs, customOrder: !model.conversationOrder.isEmpty)
            : []
        NavigationStack {
            List {
                filters(groups, all: everyone.count, mine: split.mine.count, archived: archived.count)
                    .themedRow()
                    .listRowSeparator(.hidden)
                if filter == .archived {
                    ForEach(archived) { s in ArchivedConversationRow(session: s, deleting: deleting, open: open).themedRow() }
                } else if orthogonal {
                    ForEach(orthogonalGroups, id: \.id) { section in
                        Section {
                            ForEach(section.sessions) { s in row(s, among: section.movable ? section.sessions.map(\.sessionID) : nil).themedRow() }
                                .onMove { offsets, destination in
                                    guard section.movable else { return }
                                    model.moveConversation(in: section.sessions.map(\.sessionID), from: offsets, to: destination)
                                }
                        } header: {
                            Text(section.title)
                                .font(Theme.Font.caption)
                                .foregroundStyle(.secondary)
                        }
                    }
                } else {
                    ForEach(shown) { s in row(s, among: ids).themedRow() }
                        .onMove { model.moveConversation(in: ids, from: $0, to: $1) }
                }
            }
            .listStyle(.plain)
            .themedPage()
            .overlay {
                if filter == .archived, archived.isEmpty {
                    ArchivedConversationRow.empty
                } else if filter != .archived, shown.isEmpty {
                    EmptyStateView(symbol: Theme.Icon.autoConversations, title: String(localized: "No Chats Here"),
                                   message: String(localized: "Chats started by the Inbox's AI twin, scheduled tasks and Lark /agent are collected here by source."))
                }
            }
            .navigationTitle("All Chats")
            #if os(iOS) || os(visionOS)
            .navigationBarTitleDisplayMode(.inline)
            #endif
            .toolbar {
                // ✕ at the leading corner, the page's own menu at the trailing one (#9653).
                SheetClose { dismiss() }
                if let on = model.assistantConfig?.recentTaskChats {
                    ToolbarItem(placement: .primaryAction) { recentMenu(on) }
                }
            }
            .confirmPermanentDelete(deleting)
            .newConversationGroupAlert($creatingGroupFor)
        }
    }

    /// The sidebar's Show Scheduled Task Chats (#8324) at the top left, opposite Done: the same setting as Assistant
    /// Profile's, a check in a menu that applies at once. Only with a hub that keeps the setting.
    private func recentMenu(_ on: Bool) -> some View {
        Menu {
            Section(AssistantProfileView.recentHeading) {
                Toggle(AssistantProfileView.recentTitle, isOn: Binding(get: { on }, set: { v in Task { await model.setRecentTaskChats(v) } }))
                    .accessibilityIdentifier("auto-recent-task-chats")
            }
        } label: {
            ThemedIcon(Theme.Icon.more)
        }
        .accessibilityLabel(String(localized: "Display Options"))
        .accessibilityIdentifier("auto-display-options")
    }

    nonisolated struct OrthogonalSection: Identifiable, Equatable {
        var id: String
        var title: String
        var sessions: [Session]
        var movable: Bool
    }

    /// Groups All Chats in orthogonal mode into Pinned (in server pin order, omitted when empty) followed by
    /// date groups (or a single movable Recent group when the user has a custom conversation order).
    nonisolated static func orthogonalSections(
        _ shown: [Session], pinnedIDs: [String], customOrder: Bool, now: Date = .now, calendar: Calendar = .current
    ) -> [OrthogonalSection] {
        guard !shown.isEmpty else { return [] }
        let byID = Dictionary(shown.map { ($0.sessionID, $0) }, uniquingKeysWith: { first, _ in first })
        var pinnedSet = Set<String>()
        var pinned: [Session] = []
        for id in pinnedIDs where pinnedSet.insert(id).inserted {
            if let session = byID[id] { pinned.append(session) }
        }
        let unpinned = shown.filter { !pinnedSet.contains($0.sessionID) }
        var out: [OrthogonalSection] = []
        if !pinned.isEmpty {
            out.append(OrthogonalSection(id: "pinned", title: String(localized: "Pinned [Conversation Pins]"),
                                         sessions: pinned, movable: false))
        }
        if !unpinned.isEmpty {
            if customOrder {
                out.append(OrthogonalSection(id: "recent", title: String(localized: "Recent"),
                                             sessions: unpinned, movable: true))
            } else {
                for group in AssistantSidebarGroups.group(unpinned, now: now, calendar: calendar) {
                    out.append(OrthogonalSection(id: "date:" + group.title, title: group.title,
                                                 sessions: group.sessions, movable: true))
                }
            }
        }
        return out
    }

    private static func list(
        _ filter: Filter, all: [Session], mine: [Session], groups: [AutoConversations.Group]
    ) -> [Session] {
        switch filter {
        case .all: all
        case .mine: mine
        case .archived: [] // its own list, the archived conversations (`body`)
        case .source(let id): groups.first { $0.source.id == id }?.sessions ?? []
        }
    }

    /// All, Mine, and each source, the chosen one tinted; then Archived while there are any.
    private func filters(_ groups: [AutoConversations.Group], all: Int, mine: Int, archived: Int) -> some View {
        FlowLayoutRow {
            chip(String(localized: "All"), symbol: Theme.Icon.list, count: all, filter: .all)
            chip(String(localized: "Mine"), symbol: Theme.Icon.user, count: mine, filter: .mine)
            ForEach(groups, id: \.source) { g in chip(g.source.name, symbol: g.source.symbol, count: g.sessions.count, filter: .source(g.source.id)) }
            if archived > 0 || filter == .archived {
                chip(String(localized: "Archived"), symbol: Theme.Icon.archive, count: archived, filter: .archived)
            }
        }
        .padding(.vertical, Theme.Space.xs)
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private func chip(_ name: String, symbol: String, count: Int, filter f: Filter) -> some View {
        let chosen = filter == f
        return Button {
            withAnimation(Theme.Motion.state) { filter = f }
        } label: {
            Chip(text: "\(name) \(count)", symbol: symbol, look: chosen ? .tint(Theme.accent) : .neutral)
                .contentShape(.capsule)
        }
        .buttonStyle(.plain)
        .accessibilityLabel("\(name), \(count) [Auto Conversations View 9c72ba]")
        .accessibilityAddTraits(chosen ? .isSelected : [])
        .accessibilityIdentifier("auto-filter-" + f.id)
    }

    /// `among`: the ids the list shows, in its order, for the menu's Move Up / Move Down.
    private func row(_ s: Session, among: [String]?) -> some View {
        let isDirection = model.assistantLeaders.contains(s.sessionID)
        let named = isDirection ? model.directionNames[s.sessionID].flatMap { $0.isEmpty ? nil : $0 } : nil
        let title = named ?? (s.title.isEmpty || s.title == "Claude Code" ? String(localized: "New Chat [Quick Actions ea4b29]") : s.title)
        let from = AutoConversations.source(of: s, tasks: taskChats.known(on: model.api))
        let opener = ConversationOpener.of(s) // the extension that opened it, whose own icon its mark draws when it can (#10358)
        let detail = [filter == .all ? from?.name : nil, [.working, .needsYou, .unread].contains(s.state) ? s.state.label : s.updatedAt.map { WhenText.text(of: $0) }]
            .compactMap { $0 }.joined(separator: " · ")
        // The hub's built-in background supervisor (#5083) stays listed: no Archive, no Pin.
        let builtIn = model.isBackgroundSupervisor(s.sessionID)
        return Button { open(s.key) } label: {
            HStack(spacing: Theme.Space.m) {
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    HStack(spacing: Theme.Space.xs) {
                        if let t = ConversationTitle(title) {
                            Text("\(Text(t.head).foregroundStyle(Color.secondary))\(t.topic)")
                                .font(Theme.Font.body).foregroundStyle(Color.primary).lineLimit(1)
                        } else {
                            Text(title).font(Theme.Font.body).foregroundStyle(Color.primary).lineLimit(1)
                        }
                        if let from { AutoSourceMark(source: from, opener: opener) } // what opened it, as in the sidebar (#3758, #5195)
                    }
                    if !detail.isEmpty {
                        Text(detail).font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(1)
                    }
                }
                Spacer(minLength: Theme.Space.xs)
                RowStateMark(state: s.state)
            }
            .padding(.vertical, Theme.Space.xs)
            .frame(maxWidth: .infinity, alignment: .leading)
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .sourceLabel([title],
                     source: filter == .all ? nil : from, opener: opener, [detail.isEmpty ? nil : detail],
                     separator: String(localized: ", ", comment: "Separator between the parts of a VoiceOver label"))
        .accessibilityIdentifier("auto-conversation")
        .swipeActions(edge: .trailing, allowsFullSwipe: true) {
            if !builtIn {
                Button { Task { await model.archiveConversation(s.key, true) } } label: {
                    Label("Archive", systemImage: Theme.Icon.archive)
                }
                .tint(Theme.accent)
            }
        }
        .moveDisabled(builtIn || among == nil) // the background supervisor and Pinned section keep their places (#23285, #32533)
        .contextMenu {
            if !builtIn {
                ConversationRoleMenuItems(session: s)
                ConversationGroupMenuItems(session: s, tasks: taskChats.known(on: model.api)) { target in
                    creatingGroupFor = target
                }
                Button { Task { await model.archiveConversation(s.key, true) } } label: {
                    Label("Archive", systemImage: Theme.Icon.archive)
                }
                if let among { ConversationOrderMenu(id: s.sessionID, shown: among) }
                if model.canDeleteAssistantConversation(s) {
                    Divider()
                    Button(role: .destructive) {
                        deleting.requestConfirmation(for: s, canDelete: true)
                    } label: {
                        Label(ConversationDeleteText.menuTitle, systemImage: Theme.Icon.delete)
                    }
                    .accessibilityIdentifier("auto-conversation-delete")
                }
            }
        }
    }
}
