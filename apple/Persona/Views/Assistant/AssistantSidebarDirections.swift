import SwiftUI

extension View {
    /// Center the drawer's trailing marks in the same column as the separately tappable direction toggle.
    func sidebarTrailingSlot(_ enabled: Bool = true) -> some View {
        padding(.trailing, enabled ? Theme.Space.s : 0)
            .scaledFrame(minWidth: enabled ? Theme.Size.tapTarget : nil)
    }
}

// The sidebar's Directions group (the leader directions), opened up (#4352, docs/apple/sidebar.md "Pinned directions"):
// each lead's row (#4331's, with its "N working · N need you") gets a chevron that folds open its to-dos, each with
// its state; a to-do folds open to its Agents, an Agent to its sub-Agents. All of it is the hub's direction tree
// (`AppModel.directionTree`, the one the counts come from too). Kept apart from AssistantSidebar.swift, which only
// places these rows. The secretary group has no row here: the main conversation's row stands for it.
// Ordinary pinned conversations (#31269) are not directions: when the sidebar conversation tree is enabled, they use
// `home == .conversation` like other ordinary chats and never enter `DirectionFiledRows`.
// With the hub's `direction_sessions` (#11516) the open row also lists the live sessions filed there, then All ›,
// which opens the page of everything under it (DirectionPage.swift).

/// One direction under Pinned: `head` (the leader conversation's own row, counts included) with a chevron on the
/// right, and while open the rows of its to-dos. Folded at first; this device remembers it per direction. Without a
/// tree (an older hub, another manager's page, or before it is read) only `head`, as the sidebar drew it before.
struct AssistantSidebarDirection<Head: View>: View {
    enum Home { case pinned, main, conversation }

    var direction: DirectionTree.Direction?
    var home: Home
    /// The direction's name as its row says it, for VoiceOver.
    var name: String
    var isShell: Bool
    var onOpenAgent: (SessionKey) -> Void
    var onOpenChat: ((SessionKey) -> Void)?
    /// Whether the head is the open conversation, and the fill the sidebar marks that with.
    var selected: Bool
    var selectedFill: Color
    /// The head row, told whether to draw its own selected and hover shade: not while the chevron sits beside it,
    /// where this view draws one shade across both.
    var head: (Bool) -> Head
    /// The leader conversation: All › opens the page over it (#11516).
    var lead: SessionKey?
    /// Whether the direction header row may be dragged to reorder within Directions (#26887).
    var canMove = false
    /// The Main row in the wide sidebar is fixed above its list. Its children can scroll separately when they overflow.
    var fixedHeader: Bool
    @Environment(AppModel.self) private var model
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @StoredValue private var open: Bool
    @State private var openTasks: Set<String> = []
    @State private var openAgents: Set<String> = []
    @State private var shownTodo: TodoDetailRoute?

    init(direction: DirectionTree.Direction?, id: String, name: String, isShell: Bool, openAgent: @escaping (SessionKey) -> Void,
         selected: Bool = false, selectedFill: Color = .clear, lead: SessionKey? = nil, canMove: Bool = false,
         home: Home = .pinned, openChat: ((SessionKey) -> Void)? = nil, fixedHeader: Bool = false,
         @ViewBuilder head: @escaping (_ drawsShade: Bool) -> Head) {
        self.direction = direction
        self.name = name
        self.isShell = isShell
        self.onOpenAgent = openAgent
        self.onOpenChat = openChat
        self.selected = selected
        self.selectedFill = selectedFill
        self.lead = lead
        self.canMove = canMove
        self.home = home
        self.fixedHeader = fixedHeader
        self.head = head
        _open = StoredValue(wrappedValue: false, Self.foldKey(id))
    }

    /// Where this device keeps whether a direction is open.
    nonisolated static func foldKey(_ id: String) -> String { "assistant.direction.open." + id }

    var body: some View {
        // The one card presenter for every to-do row below: on the head, which stays while the tree replaces the
        // to-dos (one accepted or closed leaves it) or the direction folds, so an open card is not torn down under
        // the owner.
        headRow
            .moveDisabled(!canMove)
            .sheet(item: $shownTodo) { r in
                NavigationStack {
                    TodoDetailView(todoID: r.id).sheetDone { shownTodo = nil }
                }
            }
        if let direction, open {
            // Whether the filed rows and All › are drawn, and so whether "No open to-dos" still shows, is read by
            // `DirectionFiledRows` alone (P5): the tree's `sessions` and the moves out redraw only it.
            if home == .pinned {
                DirectionFiledRows(direction: direction, name: name, inset: taskInset, lead: lead, openAgent: onOpenAgent) {
                    Text("No open to-dos")
                        .font(Theme.Font.secondary).foregroundStyle(.secondary).lineLimit(1)
                        .padding(.leading, taskInset)
                        .padding(.vertical, Theme.Sidebar.rowPadding)
                        .scaledFrame(minHeight: Theme.Sidebar.row)
                        .frame(maxWidth: .infinity, alignment: .leading)
                } tasks: { taskRows(direction.tasks) }
                .moveDisabled(true)
            } else if fixedHeader {
                ViewThatFits(in: .vertical) {
                    VStack(spacing: 0) { conversationChildren(direction) }
                    ScrollView {
                        LazyVStack(spacing: 0) { conversationChildren(direction) }
                    }
                }
                .frame(maxHeight: Theme.Size.box240)
            } else {
                conversationChildren(direction).moveDisabled(true)
            }
        }
    }

    private func conversationChildren(_ direction: DirectionTree.Direction) -> some View {
        Group {
            taskRows(direction.tasks)
            ForEach(SidebarConversationTaskPresentation.looseAgents(direction)) { agent in
                let node = DirectionTree.AgentNode(machineID: agent.machineID, sessionID: agent.sessionID,
                                                  title: agent.title, state: agent.state)
                DirectionAgentRow(line: .init(node: node, depth: 0), inset: taskInset, unfolded: false,
                                  toggle: {}, open: agent.assistant == true ? onOpenChat ?? onOpenAgent : onOpenAgent)
            }
        }
    }

    @ViewBuilder private func taskRows(_ tasks: [DirectionTree.TaskNode]) -> some View {
        ForEach(tasks) { task in
            let shortcut = home == .pinned ? nil : SidebarConversationTaskPresentation.singleAgent(task)
            if home == .conversation, let shortcut {
                DirectionAgentRow(line: .init(node: shortcut, depth: 0), inset: taskInset, unfolded: false,
                                  toggle: {}, open: onOpenAgent, backingTask: task,
                                  onOpenTask: { shownTodo = TodoDetailRoute(id: task.id) })
            } else {
                DirectionTaskRow(task: task, inset: taskInset, unfolded: openTasks.contains(task.id),
                                 toggle: { openTasks.formSymmetricDifference([task.id]) },
                                 open: { shownTodo = TodoDetailRoute(id: task.id) },
                                 openSingleAgent: shortcut.map { agent in { onOpenAgent(model.inHub(agent.key(group: ""))) } })
                if shortcut == nil, openTasks.contains(task.id) {
                    ForEach(task.agentLines(opened: openAgents)) { line in
                        DirectionAgentRow(line: line, inset: taskInset, unfolded: openAgents.contains(line.id),
                                          toggle: { openAgents.formSymmetricDifference([line.id]) }, open: onOpenAgent)
                    }
                }
            }
        }
    }

    /// The head, and with a tree its chevron beside it, not inside it: the head keeps its own tap (the conversation),
    /// menu, swipe and counts. The selected and hover shade then spans both, as wide as every other row's.
    @ViewBuilder private var headRow: some View {
        if let direction {
            head(false)
                .safeAreaInset(edge: .trailing, spacing: 0) { toggle(direction) }
                .background {
                    if selected {
                        RoundedRectangle(cornerRadius: Theme.Sidebar.radius, style: .continuous).fill(selectedFill)
                    }
                }
        } else {
            head(true)
        }
    }

    /// The row's right end: the chevron that folds the direction (the counts stay in the head, as #4331 drew them).
    private func toggle(_ direction: DirectionTree.Direction) -> some View {
        Button {
            withAnimation(reduceMotion ? nil : Theme.Motion.state) { open.toggle() }
        } label: {
            // The head opens the direction's conversation: its fold is the in-place ⌄ / ⌃ (3.10.1).
            DisclosureChevron(open: open, style: .besideNavigation)
                .font(Theme.Font.labelStrong).foregroundStyle(.tertiary)
                .sidebarTrailingSlot()
                .padding(.vertical, Theme.Sidebar.rowPadding)
                .scaledFrame(minHeight: Theme.Sidebar.row)
                .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .layoutPriority(1)
        .accessibilityLabel([name, direction.counts.label ?? ""].filter { !$0.isEmpty }
            .joined(separator: String(localized: ", ", comment: "Separator between the parts of a VoiceOver label")))
        .accessibilityValue(open ? String(localized: "Expanded") : String(localized: "Collapsed [Assistant Sidebar e64447]"))
        .accessibilityIdentifier(home == .pinned ? "sidebar-direction-toggle" : "sidebar-conversation-tree-toggle")
    }

    /// Set in from the direction's row as Auto Chats' sources are.
    private var taskInset: CGFloat { isShell ? Theme.Space.xl : Theme.Space.m + Theme.Sidebar.mark + Theme.Space.m }
}

/// A to-do of a direction under its sidebar row (#4352), and on the page's In Progress (#11516): its title and its
/// state; a tap opens its card. Its Agents fold out from the chevron on the right.
struct DirectionTaskRow: View {
    let task: DirectionTree.TaskNode
    /// How far its words are set in.
    var inset: CGFloat
    var unfolded: Bool
    var toggle: () -> Void
    var open: () -> Void
    var openSingleAgent: (() -> Void)? = nil

    var body: some View {
        let title = task.displayTitle
        return HStack(spacing: Theme.Space.xs) {
            Button(action: open) {
                HStack(spacing: Theme.Space.s) {
                    Text(title).font(Theme.Font.secondary).foregroundStyle(Color.primary).lineLimit(1)
                    Spacer(minLength: Theme.Space.xs)
                    DirectionTaskStateWord(state: task.state)
                }
                .padding(.leading, inset)
                .padding(.vertical, Theme.Sidebar.rowPadding)
                .scaledFrame(minHeight: Theme.Sidebar.row)
                .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .accessibilityLabel([title, task.state.text]
                .joined(separator: String(localized: ", ", comment: "Separator between the parts of a VoiceOver label")))
            .accessibilityHint(String(localized: "View to-do details"))
            .accessibilityIdentifier("sidebar-direction-task")
            if let openSingleAgent {
                DirectionTreeLink(symbol: Theme.Icon.conversation,
                                  label: String(localized: "sidebar.taskTree.openAgent", defaultValue: "Open Agent for \(title)"),
                                  id: "sidebar-conversation-task-agent", open: openSingleAgent)
            } else if task.agents.isEmpty {
                Color.clear.scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.dot).accessibilityHidden(true)
            } else {
                DirectionFoldButton(unfolded: unfolded, label: String(localized: "Agents of \(title)"),
                                    id: "sidebar-direction-task-toggle", toggle: toggle)
            }
        }
        .padding(.trailing, Theme.Space.m)
    }
}

/// An Agent of a to-do (or a sub-Agent, a level further in) under a direction's sidebar row, and on the page's In
/// Progress: its live state, its title; a tap opens its session. Its own view, so only it follows its session (P5).
struct DirectionAgentRow: View {
    @Environment(AppModel.self) private var model
    let line: DirectionTree.AgentLine
    var inset: CGFloat
    var unfolded: Bool
    var toggle: () -> Void
    var open: (SessionKey) -> Void
    var backingTask: DirectionTree.TaskNode? = nil
    var onOpenTask: (() -> Void)? = nil

    var body: some View {
        let key = model.inHub(SessionKey(machineID: line.node.machineID, sessionID: line.node.sessionID))
        let session = model.session(key)
        let state = backingTask?.state == .needsYou ? AgentState.needsYou : session?.state ?? line.node.agentState
        let title = !line.node.title.isEmpty ? line.node.title
            : session?.displayTitle ?? (line.node.agent.isEmpty ? String(localized: "Agent") : line.node.agent)
        return HStack(spacing: Theme.Space.xs) {
            Button {
                open(key)
            } label: {
                DirectionSessionLine(state: state, title: title, word: state.label, tone: state.tone.text)
                    .padding(.leading, inset + (backingTask == nil ? Theme.Space.l * CGFloat(line.depth + 1) : 0))
                    .padding(.vertical, Theme.Sidebar.rowPadding)
                    .scaledFrame(minHeight: Theme.Sidebar.row)
                    .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .accessibilityElement(children: .ignore)
            .accessibilityLabel([title, state.label]
                .joined(separator: String(localized: ", ", comment: "Separator between the parts of a VoiceOver label")))
            .accessibilityAddTraits(.isButton)
            .accessibilityAction { open(key) }
            .accessibilityIdentifier("sidebar-direction-agent")
            if let onOpenTask {
                DirectionTreeLink(symbol: Theme.Icon.todo, label: String(localized: "View to-do details"),
                                  id: "sidebar-conversation-agent-task", open: onOpenTask)
            } else if line.hasChildren {
                DirectionFoldButton(unfolded: unfolded, label: String(localized: "Subagents of \(title)"),
                                    id: "sidebar-direction-agent-toggle", toggle: toggle)
            } else {
                Color.clear.scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.dot).accessibilityHidden(true)
            }
        }
        .padding(.trailing, Theme.Space.m)
    }
}

private struct DirectionTreeLink: View {
    var symbol: String
    var label: String
    var id: String
    var open: () -> Void

    var body: some View {
        Button(action: open) {
            ThemedIcon(symbol).font(Theme.Font.labelStrong).foregroundStyle(.secondary)
                .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Sidebar.row)
                .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .accessibilityLabel(label)
        .accessibilityIdentifier(id)
    }
}

/// What a session's row under a direction says (an Agent of a to-do, a filed session): its state's dot, its title,
/// and its state in words, not the dot's color alone (HIG-040).
struct DirectionSessionLine: View {
    var state: AgentState
    var title: String
    var word: String?
    var tone: Color

    var body: some View {
        HStack(spacing: Theme.Space.s) {
            StatusDot(state: state)
            Text(title).font(Theme.Font.secondary).foregroundStyle(Color.primary).lineLimit(1)
            Spacer(minLength: Theme.Space.xs)
            if let word {
                Text(word).font(Theme.Font.caption).foregroundStyle(tone).lineLimit(1)
            }
        }
    }
}

/// A chevron that folds what is under a row, with a 44 pt target, spoken as what it folds (a to-do's Agents, an
/// Agent's subagents: not the row's bare title, which its open button already says) and expanded / collapsed.
struct DirectionFoldButton: View {
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    var unfolded: Bool
    var label: String
    var id: String
    var toggle: () -> Void

    var body: some View {
        Button {
            withAnimation(reduceMotion ? nil : Theme.Motion.state) { toggle() }
        } label: {
            DisclosureChevron(open: unfolded, style: .besideNavigation)
                .font(Theme.Font.labelStrong).foregroundStyle(.tertiary)
                .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Sidebar.row)
                .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .accessibilityLabel(label)
        .accessibilityValue(unfolded ? String(localized: "Expanded") : String(localized: "Collapsed [Assistant Sidebar e64447]"))
        .accessibilityIdentifier(id)
    }
}

/// Keep the conversation's name readable when the breakdown cannot fit. The containing button speaks every count.
struct SidebarConversationAttention: View {
    let counts: DirectionTree.Counts
    let label: String

    var body: some View {
        ViewThatFits(in: .horizontal) {
            Text(label).font(Theme.Font.label.monospacedDigit()).foregroundStyle(.secondary).fixedSize()
            CountBadge(count: SidebarConversationTaskPresentation.attentionTotal(counts),
                       look: counts.needsYou > 0 ? .needs : .neutral)
        }
        .accessibilityHidden(true)
    }
}

nonisolated enum SidebarConversationTaskPresentation {
    private struct RequestID: Hashable {
        let manager: String
        let id: String
    }

    static func hasChildren(_ node: DirectionTree.Direction) -> Bool {
        !node.tasks.isEmpty || !node.sessions.isEmpty
    }

    static func singleAgent(_ task: DirectionTree.TaskNode) -> DirectionTree.AgentNode? {
        guard task.agents.count == 1, let agent = task.agents.first, agent.children.isEmpty,
              !agent.machineID.isEmpty, !agent.sessionID.isEmpty else { return nil }
        return agent
    }

    static func looseAgents(_ node: DirectionTree.Direction) -> [DirectionTree.FiledSession] {
        guard !node.sessions.isEmpty else { return [] }
        var shown = Set(agentIDs(node.tasks))
        return node.sessions.filter { session in
            !session.machineID.isEmpty && !session.sessionID.isEmpty && shown.insert(session.id).inserted
        }
    }

    static func countsWithLooseRequests(_ node: DirectionTree.Direction) -> DirectionTree.Counts {
        var counts = node.counts
        counts.needsYou += looseAgents(node).lazy.filter { $0.ownState == .needsYou }.count
        return counts
    }

    /// The hub gives each task one home. A request from a listed Agent contributes through that home, including
    /// when the request also appears in Main. Mirror cards share the authoritative request's identity.
    static func mainCounts(_ main: DirectionTree.Direction, conversations: [DirectionTree.Direction],
                           requests: [Interaction], pending: Int) -> DirectionTree.Counts {
        var counts = countsWithLooseRequests(main)
        guard !requests.isEmpty else {
            counts.needsYou = max(counts.needsYou, pending)
            return counts
        }
        var represented = Set(agentIDs(main.tasks.filter { $0.state == .needsYou }))
        represented.formUnion(main.sessions.filter { $0.ownState == .needsYou }.map(\.id))
        for conversation in conversations {
            represented.formUnion(agentIDs(conversation.tasks))
            represented.formUnion(conversation.sessions.map(\.id))
        }
        var alreadyCounted = Set<RequestID>()
        for request in requests where represented.contains(request.machineID + "/" + request.sessionID) {
            alreadyCounted.insert(requestID(request))
        }
        for request in requests where Supervision.directUserRequest(request) {
            if alreadyCounted.insert(requestID(request)).inserted {
                counts.needsYou += 1
            }
        }
        return counts
    }

    private static func requestID(_ request: Interaction) -> RequestID {
        RequestID(manager: request.manager ?? "", id: request.isDisplayMirror ? request.mirrorOf ?? request.id : request.id)
    }

    private static func agentIDs(_ tasks: [DirectionTree.TaskNode]) -> [String] {
        tasks.flatMap { $0.agentLines().map(\.id) }
    }

    static func reviewing(_ counts: DirectionTree.Counts) -> Int {
        max(0, counts.review - counts.userCheck)
    }

    static func attentionTotal(_ counts: DirectionTree.Counts) -> Int {
        counts.needsYou + counts.stuck + reviewing(counts) + counts.userCheck
    }

    static func attentionLabel(_ counts: DirectionTree.Counts) -> String? {
        let stuck = counts.stuck
        let review = reviewing(counts)
        let userCheck = counts.userCheck
        let words = [
            DirectionCountsText.label(needsYou: counts.needsYou),
            stuck > 0 ? String(localized: "sidebar.taskTree.stuck", defaultValue: "\(stuck) stuck") : nil,
            review > 0 ? String(localized: "sidebar.taskTree.review", defaultValue: "\(review) in review") : nil,
            userCheck > 0 ? String(localized: "sidebar.taskTree.userCheck", defaultValue: "\(userCheck) to verify") : nil
        ].compactMap { $0 }
        return words.isEmpty ? nil : words.joined(separator: String(localized: ", [List Separator]"))
    }
}

/// What an open direction row lists under its head (#4352, #11516): its to-dos (`tasks`), then, while the hub files
/// sessions (`DirectionFilings.shows`), the live sessions filed there and All ›, which opens the page. `empty` ("No
/// open to-dos") shows only while there are neither to-dos nor filed rows. Its own view, so the tree's `sessions` and
/// the moves out are read here alone (P5), not by the row above or the sidebar.
struct DirectionFiledRows<Empty: View, Tasks: View>: View {
    @Environment(AppModel.self) private var model
    /// The phone's shell: All › first puts its Assistant page in front, which takes the ask (and is built by it).
    @Environment(\.shell) private var shell
    let direction: DirectionTree.Direction
    /// The direction's name as its row says it: All › is spoken as whose it is.
    var name: String
    var inset: CGFloat
    var lead: SessionKey?
    var onOpenAgent: (SessionKey) -> Void
    let empty: Empty
    let tasks: Tasks

    init(direction: DirectionTree.Direction, name: String, inset: CGFloat, lead: SessionKey?,
         openAgent: @escaping (SessionKey) -> Void,
         @ViewBuilder empty: () -> Empty, @ViewBuilder tasks: () -> Tasks) {
        self.direction = direction
        self.name = name
        self.inset = inset
        self.lead = lead
        self.onOpenAgent = openAgent
        self.empty = empty()
        self.tasks = tasks()
    }

    var body: some View {
        let filings = DirectionFilings.shared
        let shows = filings.shows(model)
        // The tree's filed sessions are kept apart from it (`DirectionFilings.takeFiled`): read here, per direction.
        let rows = shows ? filings.rows(filings.filedLive(direction.id), in: direction.id, group: model.hub?.group ?? "",
                                        live: true) : []
        if direction.tasks.isEmpty && rows.isEmpty { empty }
        tasks
        if shows {
            ForEach(rows) { row in
                DirectionFiledRow(row: row, inset: inset, open: onOpenAgent)
            }
            allRow
        }
    }

    /// All ›: the page of everything under this direction, pushed over its leader conversation (#11516).
    private var allRow: some View {
        Button {
            guard let lead else { return }
            // As the drawer's other picks (`ShellView`): the Assistant page in front, built if it was not yet, so the
            // ask is taken now and not when Assistant is next shown.
            shell?.select(0, animated: false)
            DirectionPages.shared.open(direction.id, over: lead, fromSidebar: true)
        } label: {
            HStack(spacing: Theme.Space.xs) {
                Text("All").font(Theme.Font.secondary).lineLimit(1)
                ThemedIcon(Theme.Icon.forward).font(Theme.Font.caption)
                Spacer(minLength: 0)
            }
            .foregroundStyle(.secondary)
            .padding(.leading, inset)
            .padding(.vertical, Theme.Sidebar.rowPadding)
            .scaledFrame(minHeight: Theme.Sidebar.row)
            .frame(maxWidth: .infinity, alignment: .leading)
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .padding(.trailing, Theme.Space.m)
        .accessibilityLabel(String(localized: "Tasks and Chats [Direction Page]"))
        .accessibilityValue(name)
        // Voice Control says what it sees: "Tap All".
        .accessibilityInputLabels([Text("All"), Text("Tasks and Chats [Direction Page]")])
        .accessibilityIdentifier("sidebar-direction-all")
    }
}

/// A live session filed under a direction, drawn as an Agent row is (its state's dot, title and state word); a tap
/// closes the drawer and opens it. While its move is out it says Moving… in place of its state.
struct DirectionFiledRow: View {
    @Environment(AppModel.self) private var model
    let row: DirectionFilings.Row
    var inset: CGFloat
    var open: (SessionKey) -> Void

    var body: some View {
        let session = model.session(row.key)
        let state = session?.state ?? row.session.ownState ?? .unknown
        let title = DirectionPageLogic.title(row.session, session: session)
        let word = row.moving ? String(localized: "Moving… [Move To]") : state.label
        HStack(spacing: Theme.Space.xs) {
            Button { open(row.key) } label: {
                DirectionSessionLine(state: state, title: title, word: word,
                                     tone: row.moving ? Color.secondary : state.tone.text)
                    .padding(.leading, inset)
                    .padding(.vertical, Theme.Sidebar.rowPadding)
                    .scaledFrame(minHeight: Theme.Sidebar.row)
                    .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .accessibilityElement(children: .ignore)
            .accessibilityLabel([title, word]
                .joined(separator: String(localized: ", ", comment: "Separator between the parts of a VoiceOver label")))
            .accessibilityAddTraits(.isButton)
            .accessibilityIdentifier("sidebar-direction-filed")
            Color.clear.scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.dot).accessibilityHidden(true)
        }
        .padding(.trailing, Theme.Space.m)
    }
}
