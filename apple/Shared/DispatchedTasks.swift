import Foundation
import PersonaWire

/// The dispatch's own links, not the conversation's running-task list. This uses the existing feed contract shared
/// with web and Android (#3718): task.ref, and a started plan's tasks[].todo_id in plan order.
nonisolated enum DispatchedTasks {
    struct Entry: Identifiable, Equatable, Sendable {
        var id: String
        var todoID: String?
        var detailTodoID: String? {
            if let coveredTodoID, !coveredTodoID.isEmpty { return coveredTodoID }
            return todoID.flatMap { $0.isEmpty ? nil : $0 }
        }
        var title: String
        /// How the hand-off came about: active or resumed from a task item, continuation from a plan, or new (nil).
        var wake: String? = nil
        /// Why a plan's task did not start, before there is a to-do to say so.
        var error: String? = nil
        var placementWait: String? = nil
        var quotaNote: String? = nil
        /// The conversation the card is in: its failed receipt, if any, says why a task did not start.
        var conversation: String? = nil
        /// The Agent this card opens. Empty while the card still stands for the task.
        var machineID: String? = nil
        var sessionID: String? = nil
        /// The Agent row's title, used until the session has one of its own.
        var agentTitle: String? = nil
        /// The matched role from the dispatch. A requested role that did not match is left out.
        var role: String? = nil
        /// The linked Agent, or the resolved Agent while the session is still starting.
        var agent: String? = nil
        var launcher: String? = nil
        /// Settled as already covered or skipped rather than dispatched (#21809).
        var covered = false
        /// Explicitly skipped without a separate covering target (#21809).
        var skipped = false
        /// Covering to-do target when settled via `covered_by` (#21809).
        var coveredTodoID: String? = nil
        var coveredTodoTitle: String? = nil
        var coveredTodoURL: URL? = nil
        /// A plan task's prerequisites as the hub read them, and the ids it waits for (#25039): what the card says it
        /// waits for before its Agent can start, until its to-do says so itself.
        var prerequisites: [TodoPrerequisite]? = nil
        var after: [String]? = nil
        /// Hub to-do write water mark from the plan task or live task item; nil on an older hub.
        var todoWriteSeq: UInt64? = nil
    }

    /// How long an older hub's explicit refetch must remain missing before a card may call the task gone.
    static let todoLegacyGrace: TimeInterval = 2

    /// How many prerequisite titles a card names before it says "and N more" (the web's `HANDOFF_PREREQ_INLINE_LIMIT`).
    static let prerequisitesShown = 3

    /// The titles of the to-dos a task with no Agent still waits for (#26928, the web's `resolveHandoffPrerequisites`),
    /// nil when it waits for none: its to-do's own read first (`prerequisites`, then `after` from an older hub), then
    /// its plan task's. A title the hub left out, or one that is the id itself, is the loaded to-do's or none; an
    /// unnamed prerequisite still counts. A closed task waits for nothing.
    static func waitingPrerequisites(todo: TodoItem?, planned: [TodoPrerequisite]?, plannedAfter: [String]?,
                                     lookup: (String) -> TodoItem?) -> [String]? {
        if let todo, todo.doneAt != nil || todo.cancelledAt != nil { return nil }
        func completed(_ id: String) -> Bool {
            lookup(id).map { $0.doneAt != nil && $0.cancelledAt == nil && ($0.startError ?? "").isEmpty } ?? false
        }
        let unmet: [(id: String, title: String?)]
        if let read = todo?.prerequisites, !read.isEmpty {
            unmet = read.filter { !$0.done }.map { ($0.todoID, $0.title) }
        } else if let ids = todo?.after, !ids.isEmpty {
            unmet = ids.filter { !completed($0) }.map { ($0, nil) }
        } else if let read = planned, !read.isEmpty {
            unmet = read.filter { !$0.done && !completed($0.todoID) }.map { ($0.todoID, $0.title) }
        } else if let ids = plannedAfter, !ids.isEmpty {
            unmet = ids.filter { !completed($0) }.map { ($0, nil) }
        } else {
            return nil
        }
        guard !unmet.isEmpty else { return nil }
        var titles: [String] = []
        for (id, title) in unmet {
            let words = [title, lookup(id)?.title].lazy.compactMap { $0?.split(whereSeparator: \.isWhitespace).joined(separator: " ") }
                .first { !$0.isEmpty && $0 != id }
            if let words, !titles.contains(words) { titles.append(words) }
        }
        return titles
    }

    /// The card's second line for `titles` (#26928): "Waiting for A, B", or the first ones "and N more"; nil for none.
    static func prerequisiteLine(_ titles: [String]) -> String? {
        guard !titles.isEmpty else { return nil }
        let separator = String(localized: ", [List Separator]")
        if titles.count <= prerequisitesShown {
            return String(localized: "Waiting for \(titles.joined(separator: separator)) [Task Handoff]")
        }
        let shown = titles.prefix(prerequisitesShown - 1).joined(separator: separator)
        return String(localized: "Waiting for \(shown) and \(titles.count - (prerequisitesShown - 1)) more [Task Handoff]")
    }

    /// Agents linked within this of the first belong to the same hand-off. A later one is its own card (the web's
    /// `SAME_HANDOFF_MS`, #5096).
    static let sameHandoff: TimeInterval = 120

    /// The card's title, as the web's (`session.title`, then the Agent row, then the task). A session titled "Claude Code"
    /// stays: the web does not skip that name (`Handoff.tsx`).
    static func cardTitle(sessionTitle: String?, agentTitle: String?, taskTitle: String) -> String {
        let session = sessionTitle?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        if !session.isEmpty { return session }
        let agent = agentTitle?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        if !agent.isEmpty { return agent }
        return taskTitle
    }

    /// A missing or unknown Agent identity should not replace the one we already have.
    static func reportedAgent(_ raw: String?) -> String? {
        guard let name = nonBlank(raw), name.lowercased() != "unknown" else { return nil }
        return name
    }

    private static func nonBlank(_ raw: String?) -> String? {
        guard let value = raw?.trimmingCharacters(in: .whitespacesAndNewlines), !value.isEmpty else { return nil }
        return value
    }

    private static func roleName(preset: String?, displayName: String?) -> String? {
        guard let preset = nonBlank(preset) else { return nil }
        return nonBlank(displayName) ?? preset
    }

    /// One card per Agent this hand-off started (#5110). No Agent yet: the one task card, which says it is starting,
    /// why it did not, or that it closed. With collaboration roles on, a `spawned` Agent already has its own role
    /// card in the chat and is not repeated here (the Web's `excludeSpawned`).
    static func cards(of entry: Entry, todo: TodoItem?, excludeSpawned: Bool = false) -> [Entry] {
        if entry.covered { return [entry] }
        var started = (todo?.agents ?? []).filter { ($0.startError ?? "").isEmpty && !$0.sessionID.isEmpty }
        if excludeSpawned { started = started.filter { $0.source != "spawned" } }
        let shown = handoffAgents(started)
        guard let todo, !shown.isEmpty else { return [entry] }
        return shown.map { agent in
            var card = entry
            card.id = "\(agent.machineID)/\(agent.sessionID)"
            card.todoID = todo.id
            card.machineID = agent.machineID
            card.sessionID = agent.sessionID
            card.agentTitle = agent.title
            card.agent = reportedAgent(agent.agent) ?? card.agent
            return card
        }
    }

    /// The Agents of one hand-off: those linked within [sameHandoff] of the first. One with no time counts as earliest.
    static func handoffAgents(_ started: [TodoItem.Agent]) -> [TodoItem.Agent] {
        guard !started.isEmpty else { return [] }
        let at = { (agent: TodoItem.Agent) in agent.linkedAt ?? .distantPast }
        let first = started.map(at).min() ?? .distantPast
        return started.filter { at($0).timeIntervalSince(first) <= sameHandoff }
    }

    /// The task detail's actual session selection. A requested target must still belong to this task; neither a
    /// stale request nor a stale lead can send the page to another task/hub. Pure so Mac routing is testable unlocked
    /// or locked, independently of the native UI test host.
    static func selectedAgent(_ requested: SessionKey?, available: [SessionKey], lead: SessionKey?) -> SessionKey? {
        if let requested, available.contains(requested) { return requested }
        if let lead, available.contains(lead) { return lead }
        return nil
    }

    /// nil means this is not a dispatch (keep its normal card); [] means a task already named by its plan.
    static func entries(for item: FeedItem, plans: [String: TaskPlan], titleOf: (String) -> String?, fallback: String) -> [Entry]? {
        switch item.kind {
        case .plan:
            guard let ref = item.ref, let plan = plans[ref] ?? item.plan,
                  plan.conversation == item.conversation, plan.state == .started, !plan.hasDeferredTasks else { return nil }
            return plan.tasks.enumerated().map { index, task in
                if task.isCoveredOrSkipped {
                    let parsed = PlanOverlapNotice.parseTarget(todoID: task.coveredBy?.todoId.rawValue,
                                                               rawURL: task.coveredBy?.todoUrl ?? "")
                    let rawTitle = task.coveredBy?.todoTitle?.trimmingCharacters(in: .whitespacesAndNewlines)
                    let lookupTitle = parsed.todoID.flatMap(titleOf)?.trimmingCharacters(in: .whitespacesAndNewlines)
                    let coveredTitle = (rawTitle?.isEmpty == false ? rawTitle : nil)
                        ?? (lookupTitle?.isEmpty == false ? lookupTitle : nil)
                    return Entry(id: "plan:\(plan.id):\(index)", todoID: task.todoID,
                                 title: task.todoID.flatMap(titleOf) ?? task.title,
                                 wake: task.continues?.isEmpty == false ? "continuation" : nil,
                                 error: nil, placementWait: nil, quotaNote: nil, conversation: item.conversation,
                                 covered: true, skipped: task.skipped == true,
                                 coveredTodoID: parsed.todoID, coveredTodoTitle: coveredTitle,
                                 coveredTodoURL: parsed.url)
                }
                let preset = task.resolved == nil ? task.dispatch?.tier : task.resolved?.preset
                return Entry(id: "plan:\(plan.id):\(index)", todoID: task.todoID,
                             title: task.todoID.flatMap(titleOf) ?? task.title,
                             wake: task.continues?.isEmpty == false ? "continuation" : nil,
                             error: task.error, placementWait: task.placementWait, quotaNote: task.error == nil ? task.dispatch?.quotaNote : nil, conversation: item.conversation,
                             role: roleName(preset: preset, displayName: task.resolved?.presetDisplayName),
                             agent: reportedAgent(task.resolved?.agent) ?? reportedAgent(task.resolved?.runtime),
                             launcher: nonBlank(task.resolved?.launcher) ?? nonBlank(task.dispatch?.launcher) ?? nonBlank(task.launcher),
                             prerequisites: task.prerequisites, after: task.after,
                             todoWriteSeq: task.todoWriteSeq)
            }
        case .task:
            guard let id = item.ref else { return [] }
            guard !plans.values.contains(where: { plan in
                plan.conversation == item.conversation && plan.tasks.contains(where: { $0.todoID == id })
            }) else { return [] }
            return [Entry(id: "todo:" + id, todoID: id, title: titleOf(id) ?? fallback, wake: item.wake, conversation: item.conversation,
                          role: roleName(preset: item.dispatchPreset, displayName: item.dispatchPresetDisplayName),
                          agent: reportedAgent(item.dispatchAgent) ?? reportedAgent(item.dispatchRuntime),
                          launcher: nonBlank(item.dispatchLauncher), todoWriteSeq: item.todoWriteSeq)]
        default: return nil
        }
    }
}
