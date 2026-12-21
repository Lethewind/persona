import SwiftUI
import PersonaWire

/// One dispatch, one card per Agent (docs/design/DESIGN_SYSTEM.md §3.3; the web's `HandoffCard`): an arrow, the Agent's
/// title with how it came to the task (New, Already Active, Resumed, Continuation), when it last moved and its state, and an arrow out.
/// A plan names only its own tasks. Before an Agent is up the card stands for the task: starting, why it did not start,
/// or that it closed. Agents linked together are each a card; a later Agent is not on this hand-off. It is the task's only
/// card in the chat (#8237): a start that failed or a turn the model service cut off shows here, in place, with why.
struct DispatchHandoffCards: View {
    var tasks: [DispatchedTasks.Entry]
    var showsRoles: Bool
    /// Collaboration roles on: the child a successful `task_spawn` card already represents is not drawn again as a
    /// task handoff row (the Web's `excludeSpawned`).
    var excludesSpawned = false
    private var store: TasksStore { .shared }

    private var cards: [DispatchedTasks.Entry] {
        tasks.flatMap { entry in
            DispatchedTasks.cards(of: entry, todo: entry.todoID.flatMap { store.todos[$0] },
                                  excludeSpawned: excludesSpawned)
        }
    }

    var body: some View {
        let rows = cards
        if !rows.isEmpty {
            let shared = Set(Dictionary(grouping: rows, by: { $0.todoID ?? $0.id }).filter { $0.value.count > 1 }.map(\.key))
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                ForEach(rows) {
                    DispatchHandoffCard(entry: $0, showsRoles: showsRoles, disambiguate: shared.contains($0.todoID ?? $0.id))
                }
            }
        }
    }
}

/// What a hand-off card says about its task, worked out from the stores. The card reads them (which makes it re-evaluate
/// on any to-do or session change, as the stores are shared) and hands this value to `DispatchHandoffCardBody`, which is
/// `Equatable`: a change that leaves it as it was redraws nothing below (docs/apple/performance.md P5, P6).
struct DispatchHandoffCard: View {
    var entry: DispatchedTasks.Entry
    var showsRoles: Bool
    /// Two Agents of one task need different accessibility ids. One keeps `dispatch.task.<todo>`.
    var disambiguate = false
    private var store: TasksStore { .shared }
    private var todoStore: TodoStore { .shared }

    /// The facts a missing to-do id is judged against. `syncedWriteSeq` comes from the list read; older hubs leave it 0.
    nonisolated struct MissingTodoSync: Equatable, Sendable {
        var loaded: Bool
        var syncedWriteSeq: UInt64 = 0
        var refreshing: Bool = false
        var legacyRefetchDone: Bool = false
        var legacyElapsed: TimeInterval = 0
    }

    /// What the meta line under the title says.
    nonisolated enum Meta: Equatable, Sendable {
        /// An Agent has the task: when it last moved (nil when nothing yet) and the task's state.
        case agent(at: Date?, state: TaskState, limit: Bool)
        /// The Agent stopped on a model service error nothing continues: when, and why in words ("" when unknown).
        case interrupted(at: Date?, reason: String)
        /// Settled calmly as already covered by another task or explicitly skipped (#21809).
        case covered(String)
        /// Its Agent did not start: the line that says so, in plain words (`StartFailureWords.cardLine`).
        case failed(String)
        case gone
        case closedEarly
        case starting
        case placementWait(String)
        /// No Agent yet because it waits for other tasks to be done (`after`, #26928): their titles ([] when none is
        /// named).
        case waitingPrerequisites([String])
    }

    var body: some View {
        let todo = entry.todoID.flatMap { store.todos[$0] }
        let session = agentSession(todo)
        let superseded = todo.flatMap { store.supersededInfo(for: $0) }
        let shown = enriched(session: session, superseded: superseded)
        let meta = meta(entry: shown, todo: todo, session: session, superseded: superseded)
        let binding = Self.bindingLine(entry: shown, session: session, showsRoles: showsRoles,
                                       roleName: resolvedRoleName(shown))
        let pipeline = showsRoles ? todo?.rolePipeline : nil
        let pipelineStopped: RolePipelineStop? = {
            guard let pipeline else { return nil }
            let status: AssistantEntries.Status? = {
                if case .interrupted = meta { return .interrupted }
                if case .agent(_, let state, let limit) = meta {
                    if limit { return .usageLimit }
                    if state == .failed { return .failed }
                }
                return nil
            }()
            return RolePipelineDockLogic.stoppedState(pipelineState: pipeline.state, taskStatus: status)
        }()
        let missingTodoID = todo == nil ? entry.todoID : nil
        DispatchHandoffCardBody(entry: shown, meta: meta, binding: binding, disambiguate: disambiguate,
                                showsRoles: showsRoles, rolePipeline: pipeline, pipelineStopped: pipelineStopped).equatable()
            .task(id: missingTodoID) {
                if let missingTodoID { todoStore.ensureTodo(missingTodoID, writeSeq: entry.todoWriteSeq) }
            }
            .task(id: showsRoles) {
                // The owning Assistant's catalog names a role the dispatch recorded only by its handle.
                if showsRoles, AppModel.shared.modelRoles.catalog == nil { await AppModel.shared.modelRoles.load() }
            }
    }

    /// The role's label in the fallback order Web uses: the name recorded on the dispatch, then the Assistant's
    /// catalog, then the handle. `entry.role` already carries the recorded display name when the hub had one.
    private func resolvedRoleName(_ entry: DispatchedTasks.Entry) -> String? {
        guard showsRoles, let recorded = entry.role else { return nil }
        return Self.roleLabel(recorded)
    }

    @MainActor private static func roleLabel(_ recorded: String) -> String {
        if let role = AppModel.shared.modelRoles.catalog?.roles[recorded] {
            let name = role.displayName.trimmingCharacters(in: .whitespacesAndNewlines)
            if !name.isEmpty { return "@" + name }
        }
        return "@" + recorded
    }

    nonisolated static func bindingLine(entry: DispatchedTasks.Entry, session: Session?, showsRoles: Bool,
                                        roleName: String? = nil) -> String? {
        guard !entry.covered else { return nil }
        let role = showsRoles ? (roleName ?? entry.role.map { "@\($0)" }) : nil
        let agent = executionAgentName(entry: entry, session: session)
        if let role, let agent { return String(localized: "\(role) · \(agent)") }
        return role ?? agent
    }

    nonisolated private static func executionAgentName(entry: DispatchedTasks.Entry, session: Session?) -> String? {
        if let session {
            if session.isCodex { return AgentKind(session).name }
            let label = DispatchedTasks.reportedAgent(session.agentLabelHint)
            if let agent = DispatchedTasks.reportedAgent(session.agent) {
                let name = Session.namesOnlyEngine(agent: agent, label: label)
                    ? DispatchedTasks.reportedAgent(session.launcher)
                    : DispatchedTasks.reportedAgent(AgentKind(session).name) ?? agent
                if let name { return AssistantModelChoice.otherEngineName(name) }
            } else if let label {
                return AssistantModelChoice.otherEngineName(label)
            }
        }
        if let agent = entry.agent, !Session.providerEngines.contains(agent.lowercased()) {
            return AssistantModelChoice.otherEngineName(agent)
        }
        if let launcher = entry.launcher,
           entry.agent != nil || AgentKind.brand(named: launcher) != nil || AssistantModelChoice.agentID(launcher) == "omp" {
            return AssistantModelChoice.otherEngineName(launcher)
        }
        return nil
    }

    private func enriched(session: Session?, superseded: TodoSupersededInfo?) -> DispatchedTasks.Entry {
        var shown = entry
        shown.title = title(session: session)
        if let superseded, shown.sessionID == nil {
            shown.covered = true
            if shown.coveredTodoID == nil { shown.coveredTodoID = superseded.todoID }
            if shown.coveredTodoTitle == nil { shown.coveredTodoTitle = superseded.todoTitle }
            shown.error = nil
            shown.placementWait = nil
            shown.quotaNote = nil
        }
        return shown
    }

    /// The session's own title, then the Agent row's, then the task's. Same order as the web, including a session
    /// whose title is the runtime's default.
    private func title(session: Session?) -> String {
        DispatchedTasks.cardTitle(sessionTitle: session?.title, agentTitle: entry.agentTitle, taskTitle: entry.title)
    }

    private func agentSession(_ todo: TodoItem?) -> Session? {
        guard let mid = entry.machineID, let sid = entry.sessionID, !mid.isEmpty, !sid.isEmpty else { return nil }
        if let todo, let found = store.sessions(todo).first(where: { $0.machineID == mid && $0.sessionID == sid }) { return found }
        let group = AppModel.shared.hub?.group ?? ""
        return AppModel.shared.sessionWithLine(SessionKey(group: group, machineID: mid, sessionID: sid))
    }

    private func meta(entry: DispatchedTasks.Entry, todo: TodoItem?, session: Session?, superseded: TodoSupersededInfo?) -> Meta {
        if entry.sessionID != nil, let todo {
            let at = (session?.activityAt ?? session?.updatedAt).flatMap { $0.isMeaningful ? $0 : nil }
            let state = session.map { TaskState(todo: todo, sessions: [$0]) } ?? store.state(todo)
            let limit = session.map { Self.limited(state: state, closed: todo.doneAt != nil, lead: $0) } ?? false
            if !limit, let session, let reason = Self.interruption(session, closed: todo.doneAt != nil) {
                return .interrupted(at: at, reason: reason)
            }
            return .agent(at: at, state: state, limit: limit)
        }
        let missingID = todo == nil ? entry.todoID : nil
        _ = todoStore.legacyRefetchVersion // a second legacy read can confirm without changing the set
        let missingSync = MissingTodoSync(
            loaded: todoStore.readAt != nil,
            syncedWriteSeq: todoStore.syncedWriteSeq,
            refreshing: todoStore.loading,
            legacyRefetchDone: missingID.map { todoStore.legacyRefetchDone.contains($0) } ?? false,
            legacyElapsed: missingID.map { todoStore.missingElapsed($0) } ?? 0
        )
        return Self.resolveUnstartedMeta(
            entry: entry,
            todo: todo,
            superseded: superseded,
            startFailureCard: todo.flatMap { store.startFailureCard($0, canOpen: entry.detailTodoID != nil) },
            fallbackFailure: failure(todo),
            sync: missingSync,
            waitingFor: DispatchedTasks.waitingPrerequisites(todo: todo, planned: entry.prerequisites,
                                                             plannedAfter: entry.after, lookup: { store.todos[$0] })
        )
    }

    /// Calm status text for a covered, skipped, or superseded handoff entry; nil when not covered (#21809).
    nonisolated static func coveredLine(entry: DispatchedTasks.Entry, superseded: TodoSupersededInfo?) -> String? {
        if let superseded { return superseded.text }
        guard entry.covered else { return nil }
        if let title = entry.coveredTodoTitle?.trimmingCharacters(in: .whitespacesAndNewlines), !title.isEmpty {
            return String(localized: "Covered by “\(title)” [To-dos Line]")
        }
        if entry.coveredTodoID != nil || entry.coveredTodoURL != nil {
            return String(localized: "Covered by another task [To-dos Line]")
        }
        if entry.skipped {
            return String(localized: "Skipped")
        }
        return String(localized: "Covered by another task [To-dos Line]")
    }

    /// Resolves the meta line when no running agent session owns the card: covered/superseded always settles calmly
    /// before failure or starting states (#21809).
    nonisolated static func resolveUnstartedMeta(
        entry: DispatchedTasks.Entry,
        todo: TodoItem?,
        superseded: TodoSupersededInfo?,
        startFailureCard: String?,
        fallbackFailure: String?,
        sync: MissingTodoSync,
        waitingFor: [String]? = nil
    ) -> Meta {
        if let line = coveredLine(entry: entry, superseded: superseded) { return .covered(line) }
        if let startFailureCard { return .failed(startFailureCard) }
        if let fallbackFailure, !fallbackFailure.isEmpty {
            return .failed(StartFailureWords.cardLine(fallbackFailure, canOpen: entry.detailTodoID != nil))
        }
        if todo?.doneAt != nil { return .closedEarly }
        if let waitingFor { return .waitingPrerequisites(waitingFor) }
        if let reason = entry.placementWait, !reason.isEmpty { return .placementWait(reason) }
        if todo == nil, entry.todoID != nil, Self.confirmedMissing(entry: entry, sync: sync) { return .gone }
        return .starting
    }

    /// A missing row is proof of deletion only after a current list read with no read in flight. A hub without write
    /// sequences uses the explicit refetch and grace window instead; a non-empty cached list is never enough.
    nonisolated static func confirmedMissing(entry: DispatchedTasks.Entry, sync: MissingTodoSync) -> Bool {
        guard sync.loaded, !sync.refreshing, let id = entry.todoID, !id.isEmpty else { return false }
        if let seq = entry.todoWriteSeq, seq > 0, sync.syncedWriteSeq > 0 {
            return sync.syncedWriteSeq >= seq
        }
        return sync.legacyRefetchDone && sync.legacyElapsed >= DispatchedTasks.todoLegacyGrace
    }

    /// The reason an open task's Agent was interrupted. Returns nil for usage limits and deferred work.
    nonisolated static func interruption(_ session: Session, closed: Bool) -> String? {
        let error = (session.turnError ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        guard !closed, !error.isEmpty, session.turnErrorKind != "usage_limit", session.work?.deferred != true,
              session.state == .unread || session.state == .idle else { return nil }
        return TurnErrorReason.of(error) ?? error
    }

    /// The Agent is waiting out a usage limit: not when it needs you, not once the task is closed.
    static func limited(state: TaskState, closed: Bool, lead: Session, now: Date = .now) -> Bool {
        state != .needsYou && !closed && lead.isUsageLimited(now: now)
    }

    /// Why the task's Agent did not start: the hub's word on the to-do, its plan's, the Agent's own row, or the plan task's.
    private func failure(_ todo: TodoItem?) -> String? {
        let why = todo.flatMap { store.startFailure($0) ?? $0.agents.first(where: { !($0.startError ?? "").isEmpty })?.startError } ?? entry.error
        let trimmed = why?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        return trimmed.isEmpty ? nil : trimmed
    }
}

struct DispatchHandoffCardBody: View, Equatable {
    var entry: DispatchedTasks.Entry
    var meta: DispatchHandoffCard.Meta
    var binding: String?
    var disambiguate = false
    var showsRoles = false
    var rolePipeline: RolePipelineSummary? = nil
    var pipelineStopped: RolePipelineStop? = nil
    private var store: TasksStore { .shared }

    private static let justNow = String(localized: "Just now")
    private static let relative: RelativeDateTimeFormatter = {
        let f = RelativeDateTimeFormatter()
        f.unitsStyle = .short
        return f
    }()

    static func activityTime(_ at: Date, now: Date) -> String {
        // Match the web hand-off card's recent window, including timestamps ahead of the device clock.
        if now.timeIntervalSince(at) < 45 { return justNow }
        return relative.localizedString(for: at, relativeTo: now)
    }

    var body: some View {
        let isCovered: Bool = {
            if case .covered = meta { return true }
            return false
        }()
        // Waiting on a prerequisite, the card says so in place of New (as the web dropped its badges, #26928)
        let showsBadge: Bool = {
            if case .waitingPrerequisites = meta { return false }
            return !isCovered
        }()
        let canOpen = entry.detailTodoID != nil || (isCovered && entry.coveredTodoURL != nil)
        let card = HStack(spacing: Theme.Space.m) {
            ThemedIcon(Theme.Icon.followOn).font(Theme.Font.bodyStrong)
                .scaledFrame(width: Theme.Size.well, height: Theme.Size.well)
                .background(Theme.Fill.well, in: .circle)
                .accessibilityHidden(true)
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                HStack(spacing: Theme.Space.s) {
                    Text(entry.title).font(Theme.Font.bodyStrong).lineLimit(1)
                    if showsBadge { badge }
                }
                if let binding {
                    Text(binding).font(Theme.Font.caption).foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
                metaLine
                if let rolePipeline {
                    RolePipelineLaunchReceipt(summary: rolePipeline, stopped: pipelineStopped).equatable()
                }
                if let note = entry.quotaNote {
                    Text(note).font(Theme.Font.caption).foregroundStyle(.secondary)
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            if canOpen {
                ThemedIcon(Theme.Icon.open).font(Theme.Font.labelStrong).foregroundStyle(.secondary)
                    .accessibilityHidden(true)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .card(padding: Theme.Space.m)
        if canOpen {
            let ident: String = {
                if let id = entry.detailTodoID {
                    return (disambiguate && entry.sessionID != nil) ? "dispatch.task.\(id).\(entry.sessionID!)" : "dispatch.task.\(id)"
                }
                return "dispatch.covered.open"
            }()
            Button { open(isCovered: isCovered) } label: { card.contentShape(.rect) }
                .buttonStyle(.plain)
                .accessibilityElement(children: .combine)
                .accessibilityAddTraits(.isButton)
                .accessibilityIdentifier(ident)
        } else {
            card
                .accessibilityElement(children: .combine)
                .accessibilityIdentifier(isCovered ? "dispatch.covered" : "dispatch.unstarted")
        }
    }

    /// Filled for New, Resumed and Continuation, outlined for an Agent that was running already.
    @ViewBuilder private var badge: some View {
        let active = entry.wake == "active"
        Text(badgeTitle)
            .font(Theme.Font.labelHeavy)
            .textCase(.uppercase)
            .lineLimit(1)
            .fixedSize()
            .foregroundStyle(active ? AnyShapeStyle(.primary) : AnyShapeStyle(Theme.pageBackground))
            .padding(.horizontal, Theme.Space.s)
            .padding(.vertical, Theme.Space.xxs)
            .background { if !active { Capsule().fill(.primary) } }
            .overlay { if active { Capsule().strokeBorder(.primary, lineWidth: Theme.Size.hairline) } }
            .accessibilityIdentifier("dispatch.badge")
    }

    private var badgeTitle: String {
        switch entry.wake {
        case "active": String(localized: "Already Active")
        case "resumed": String(localized: "Resumed")
        case "continuation": String(localized: "Continuation [Task Handoff Badge]")
        default: String(localized: "New [Task Handoff Badge]")
        }
    }

    @ViewBuilder private var metaLine: some View {
        switch meta {
        case .agent(let at, let state, let limit):
            HStack(spacing: Theme.Space.xs) {
                if let at {
                    ThemedIcon(Theme.Icon.recent).font(Theme.Font.label).foregroundStyle(.secondary)
                    VisibleTimelineView(interval: 60) { now in
                        Text(Self.activityTime(at, now: now)).lineLimit(1)
                    }
                } else {
                    Text("No activity yet").lineLimit(1).foregroundStyle(.tertiary)
                }
                Text(verbatim: "·").foregroundStyle(.tertiary)
                if limit {
                    ThemedIcon(Theme.Icon.backgroundWaiting).foregroundStyle(Theme.caution).scaledFrame(width: Theme.Size.markM)
                        .accessibilityIdentifier("dispatch.limit-mark")
                    Text("Usage Limit").lineLimit(1).foregroundStyle(Theme.cautionText)
                } else {
                    TaskMark(state: state).scaledFrame(width: Theme.Size.markM)
                    Text(state.label).lineLimit(1).foregroundStyle(state == .needsYou ? AnyShapeStyle(state.labelColor) : AnyShapeStyle(.secondary))
                }
            }
            .font(Theme.Font.caption)
            .foregroundStyle(.secondary)
        case .interrupted(let at, let reason):
            HStack(alignment: .firstTextBaseline, spacing: Theme.Space.xs) {
                if let at {
                    ThemedIcon(Theme.Icon.recent).font(Theme.Font.label).foregroundStyle(.secondary)
                    VisibleTimelineView(interval: 60) { now in
                        Text(Self.activityTime(at, now: now)).lineLimit(1).foregroundStyle(.secondary)
                    }
                    Text(verbatim: "·").foregroundStyle(.tertiary)
                }
                ThemedIcon(Theme.Icon.infoFilled).foregroundStyle(Theme.danger).scaledFrame(width: Theme.Size.markM)
                    .accessibilityHidden(true)
                Text(Self.interruptedLine(reason)).foregroundStyle(Theme.danger).lineLimit(2)
            }
            .font(Theme.Font.caption)
            .accessibilityElement(children: .combine)
            .accessibilityIdentifier("dispatch.interrupted")
        case .covered(let line):
            HStack(alignment: .firstTextBaseline, spacing: Theme.Space.xs) {
                ThemedIcon(Theme.Icon.done).font(Theme.Font.label).foregroundStyle(.tertiary)
                    .accessibilityHidden(true)
                Text(line).foregroundStyle(.secondary).lineLimit(2)
            }
            .font(Theme.Font.caption)
            .accessibilityElement(children: .combine)
            .accessibilityIdentifier("dispatch.covered")
        case .failed(let line):
            // the raw error is the task's details' (TaskDetailSheet), never the card's
            Text(line).font(Theme.Font.caption).foregroundStyle(Theme.danger).fixedSize(horizontal: false, vertical: true)
                .accessibilityIdentifier("dispatch.failure")
        case .gone:
            Text("This task no longer exists").font(Theme.Font.caption).foregroundStyle(.tertiary).lineLimit(1)
        case .closedEarly:
            Text("Closed before an Agent started").font(Theme.Font.caption).foregroundStyle(.tertiary).lineLimit(1)
        case .placementWait(let reason):
            Text(reason).font(Theme.Font.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
        case .starting:
            Text("Starting the agent").font(Theme.Font.caption).foregroundStyle(.tertiary).lineLimit(1)
        case .waitingPrerequisites(let titles):
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                HStack(alignment: .firstTextBaseline, spacing: Theme.Space.xs) {
                    ThemedIcon(Theme.Icon.time).font(Theme.Font.label).foregroundStyle(.secondary)
                        .accessibilityHidden(true)
                    Text("Waiting on a prerequisite [Task Handoff]").lineLimit(1).foregroundStyle(.secondary)
                }
                if let line = DispatchedTasks.prerequisiteLine(titles) {
                    Text(line).foregroundStyle(.secondary).lineLimit(2)
                        .accessibilityIdentifier("dispatch.prerequisites")
                }
            }
            .font(Theme.Font.caption)
            .accessibilityElement(children: .combine)
            .accessibilityIdentifier("dispatch.waitingPrerequisites")
        }
    }

    /// "Interrupted · <why>", or the word alone when nothing readable says why (the tray row's words, #8237).
    nonisolated static func interruptedLine(_ reason: String) -> String {
        let word = String(localized: "Interrupted [Chat Layout]")
        return reason.isEmpty ? word : word + " · " + reason
    }

    private func open(isCovered: Bool) {
        Haptics.tap()
        if isCovered {
            store.openCoveringTodo(id: entry.detailTodoID, url: entry.coveredTodoURL)
            return
        }
        guard let id = entry.detailTodoID else { return }
        if showsRoles, rolePipeline != nil {
            store.detailTask = id
            return
        }
        let agent: SessionKey? = {
            if let mid = entry.machineID, let sid = entry.sessionID, !mid.isEmpty, !sid.isEmpty {
                return SessionKey(group: AppModel.shared.hub?.group ?? "", machineID: mid, sessionID: sid)
            }
            return store.todos[id].flatMap { store.leadSession($0)?.key }
        }()
        #if os(iOS)
        store.openDispatchedTask(id, agent: agent, pushAgent: true)
        #else
        store.openDispatchedTask(id, agent: agent, pushAgent: false)
        #endif
    }
}
