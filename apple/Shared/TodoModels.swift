import Foundation
import SwiftUI
import PersonaWire

/// How far a todo's work got, as the hub sends it in `TodoItem.stage` (#2776): the six steps, in order. A hub that
/// sends nothing, or a name this build does not know (an older or a newer hub), has none, and no stage bar is drawn.
nonisolated enum TodoStage: String, CaseIterable, Sendable {
    case plan, develop, review, merge, deploy, verify

    /// The step's name on the bar (App copy is Chinese, docs/protocol/i18n.md).
    var label: String {
        switch self {
        case .plan: String(localized: "Plan [Todo Models 6f949a]")
        case .develop: String(localized: "Develop")
        case .review: String(localized: "Review [Todo Models 747dd8]")
        case .merge: String(localized: "Merge")
        case .deploy: String(localized: "Deploy")
        case .verify: String(localized: "Verified [Todo Models 0a1b6f]")
        }
    }

    /// The name of the step that ends the bar of work closed with nothing left to deploy (`stage_done`, #11590).
    static var doneLabel: String { String(localized: "Done [Todo Stage Bar]") }

    /// How far along the six it is: 1 … 6.
    var stepNumber: Int { (Self.allCases.firstIndex(of: self) ?? 0) + 1 }

    /// How many steps the bar has.
    static var stepCount: Int { allCases.count }

    /// The stage the hub named; none for nothing or a name this build does not know.
    init?(hub: String?) {
        guard let hub, let stage = TodoStage(rawValue: hub) else { return nil }
        self = stage
    }
}

nonisolated extension TodoItem {
    var isDone: Bool { doneAt != nil }

    /// The stage the hub sent (`stage`), none when it sent none or one this build does not know (#2776), and none for
    /// general work (`stage_kind`, #3380), whose status already says how it goes, as on the web and Android.
    var todoStage: TodoStage? { stageKind == "general" ? nil : TodoStage(hub: stage) }

    /// The pull request its work is in (`pr_url`, #2768), when the hub sent a web address the in-app link sheet opens.
    var prLink: URL? {
        guard let raw = prURL?.trimmingCharacters(in: .whitespacesAndNewlines), !raw.isEmpty,
              let url = URL(string: raw), let scheme = url.scheme?.lowercased(),
              scheme == "http" || scheme == "https" else { return nil }
        return url
    }

    /// "PR #128" from the pull request's address, the way a task's receipt names it (#2768).
    var prLabel: String? {
        guard let last = prLink?.absoluteString.split(separator: "/").last, Int(last) != nil else { return nil }
        return "PR #\(last)"
    }

    /// The state's label for this todo: "Auto-completed" for one the hub closed (docs/assistant/todos.md), "Accepted" /
    /// "Canceled" for one its supervisor closed after a review (#3124), "Accepted" too for one accepted and at rest again.
    func statusLabel(_ state: TaskState) -> String {
        if isCancelled { return String(localized: "Canceled") }
        if acceptedAtRest(state) { return String(localized: "Accepted") }
        if state == .done {
            if reviewDone { return supervision?.state == "cancelled" ? String(localized: "Canceled") : String(localized: "Accepted") }
            return autoDone ? String(localized: "Auto-completed") : state.todoLabel
        }
        if waitsForOwner { return StateName.needsYou.text }
        if deliveredAwaitingReview(state) { return String(localized: "Delivered · Awaiting Review [To-do Sections]") }
        if wait != nil { return StateName.taskWaiting.text }
        return state.todoLabel
    }

    /// An open task whose next move belongs to the owner, with the same wording on the row and detail as in triage (#5732).
    var waitsForOwner: Bool {
        doneAt == nil && !decisionDismissed && (reviewState == .needsUser || openAsk?.outcome == "decide" || openAsk?.outcome == "cannot")
    }

    /// Delivered work at rest still awaits acceptance; `live` alone never means done (#5732).
    func deliveredAwaitingReview(_ state: TaskState) -> Bool {
        guard doneAt == nil, !waitsForOwner else { return false }
        let atRest = state == .followup || state == .unread || state == .notStarted
        let reviewRequired = reviewState == .pendingReview || openAsk != nil || (!isConcern && delivery?.state == "live")
        return atRest && reviewRequired
    }

    /// The review this decision belongs to: the latest review's time, else the hub's, else the ask's (web / Android).
    private var decisionRound: Date? {
        if let at = supervision?.latestReview?.at { return at }
        if let at = decisionReview?.reviewAt, !at.isEmpty { return JSON.parseDate(at) }
        return openAsk.flatMap { JSON.parseDate($0.askedAt) }
    }

    /// Don't handle was pressed for this very round and not undone; a newer review is a new decision round (#4874).
    /// An unparseable legacy round keeps the previous hub-receipt behavior only when no newer review supersedes it.
    var decisionDismissed: Bool {
        guard let review = decisionReview, !(review.dismissalID ?? "").isEmpty, !review.reviewAt.isEmpty else { return false }
        if let at = JSON.parseDate(review.reviewAt), let round = decisionRound { return at == round }
        return supervision?.latestReview?.at == nil && JSON.parseDate(review.reviewAt) == nil
    }

    /// An open task its supervisor accepted, reopened by the hub when its agent got more work, with nothing of it
    /// running or asking now: it reads Accepted, not Follow Up (#3156, docs/assistant/todo-status-sop.md "Accepted tasks").
    /// An open concern still waits for its report, so acceptance gives it neither that word nor Done styling (#3582).
    func acceptedAtRest(_ state: TaskState) -> Bool {
        !isConcern && doneAt == nil && (!waitsForOwner || decisionDismissed) && acceptanceStands && (state == .followup || state == .unread || state == .notStarted)
    }

    /// The state a row draws its tone and mark from: accepted, owner wait and delivered work match their labels (#5732).
    func shownState(_ state: TaskState) -> TaskState {
        if acceptedAtRest(state) { return .done }
        if waitsForOwner { return .needsYou }
        if deliveredAwaitingReview(state) { return .unread }
        if wait != nil { return .waiting }
        return state
    }

    /// Why the hub closed it, when it did.
    var autoDoneReason: String? {
        guard autoDone, let r = doneReason?.trimmingCharacters(in: .whitespacesAndNewlines), !r.isEmpty else { return nil }
        return r
    }
}

nonisolated extension TodoSummary {
    /// Rolled-up active task state when the hub's canonical projection reports open working or waiting steps.
    var activeStepTaskState: TaskState? {
        guard (steps?.total ?? 0) > 0 else { return nil }
        if phase == .working || section == .working { return .working }
        if phase == .waiting || section == .waiting { return .waiting }
        return nil
    }

    /// Whether the server's view reports active (working or waiting) child steps for this to-do.
    var hasActiveStepView: Bool { activeStepTaskState != nil }

    /// Whether the hub's view marks this failed start as superseded by another to-do (#21809).
    var isSuperseded: Bool {
        reason == .superseded || line?.key == TodoLineKey.superseded.rawValue
    }
}

nonisolated extension TaskState {
    var todoLabel: String {
        switch self {
        case .done: StateName.done.text
        case .needsYou: StateName.needsYou.text
        case .unread: StateName.unread.text
        case .working: StateName.working.text
        case .waiting: StateName.taskWaiting.text
        case .followup: StateName.followUp.text
        case .notStarted: String(localized: "Not started")
        case .failed: String(localized: "Didn't Start")
        }
    }

    var todoRank: Int {
        switch self {
        case .needsYou: 0
        case .unread: 1
        case .working: 2
        case .waiting: 3
        case .followup: 4
        case .notStarted: 5
        case .done: 6
        case .failed: 7
        }
    }

    var todoTone: StatusTone {
        switch self {
        case .done: StatusPalette.idle
        case .needsYou: StatusPalette.needsYou
        case .unread: StatusPalette.unread
        case .working, .waiting: StatusPalette.working
        case .followup: StatusPalette.idle
        case .notStarted: StatusPalette.idle
        case .failed: StatusPalette.idle
        }
    }
}

nonisolated struct TodoMostUrgent: Sendable {
    var agent: TodoItem.Agent
    var session: Session?
    var status: AgentState
    var isFailed: Bool
}

nonisolated struct TodoAgentGroup: Identifiable, Sendable {
    var key: String
    var name: String
    var sessions: [Session]
    var todoID: String?
    var todoStatus: TaskState?
    /// Starts folded (a group of agents on no to-do below the to-dos with nothing in it waiting for you, #1836, #6458).
    var folded = false
    /// A group of agents on no to-do: what its agents are and how to file one, behind its header's ⓘ and said in its
    /// place when the group is open and empty (#6458).
    var hint: String? = nil

    var id: String { key }

    /// A group's state for its count's color, as a to-do's takes its agents' (`TaskState(todo:agents:)`): needs you, then
    /// finished unseen, then working; nil when none is (#6458).
    var mostUrgent: AgentState? {
        let has = Set(sessions.map(\.state))
        return [AgentState.needsYou, .unread, .working].first(where: has.contains)
    }
}

nonisolated enum TodosLogic {
    /// A successfully loaded empty list allows creating the first todo; nonempty lists need an explicit array.
    /// The store keeps support unknown until its first successful response.
    static func supportsSpaces(_ todos: [TodoItem]) -> Bool {
        todos.isEmpty || todos.contains { $0.spaces != nil }
    }

    /// Modern hub JSON errors always carry a code; older hubs without this route return plain-text 404s.
    /// Reads the raw fields (the status, `code` and the router's literal "Not Found"), not `message`, which is text for people.
    static func isLegacySpacesRoute(_ error: Error) -> Bool {
        guard let api = error as? APIError, api.status == 404 else { return false }
        let code = api.fields["code"] ?? ""
        return code.isEmpty || (code == "not_found" && api.fields["error"] == "Not Found")
    }

    static func findTodoForSpace(_ todos: [TodoItem], machineID: String, space: String) -> TodoItem? {
        guard !machineID.isEmpty, !space.isEmpty else { return nil }
        return todos.first { todo in
            !todo.isDone && (todo.spaces ?? []).contains { $0.machineID == machineID && $0.space == space }
        }
    }

    /// Each path component follows encodeURIComponent, including slashes inside a project name.
    static func spacePath(todoID: String, machineID: String, space: String, prefix: String = "/api/v1/todos") -> String {
        "\(prefix)/\(pathComponent(todoID))/spaces/\(pathComponent(machineID))/\(pathComponent(space))"
    }

    /// One segment of a todo route, as `encodeURIComponent` encodes it.
    static func pathComponent(_ value: String) -> String {
        let allowed = CharacterSet(charactersIn: "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_.!~*'()")
        return value.addingPercentEncoding(withAllowedCharacters: allowed) ?? value
    }

    static func agentSource(_ agent: TodoItem.Agent, lookup: SessionLookup? = nil) -> String? {
        switch agent.source {
        case "space":
            let via = agent.via ?? ""
            let name = via.firstIndex(of: "/").map { String(via[via.index(after: $0)...]) } ?? via
            return name.isEmpty ? String(localized: "With project") : String(localized: "With project \(name)")
        case "spawned":
            if let via = agent.via, let slash = via.firstIndex(of: "/"),
               let parent = lookup?(String(via[..<slash]), String(via[via.index(after: slash)...])),
               !parent.title.isEmpty {
                return String(localized: "Spawned by \(parent.title)")
            }
            return String(localized: "Spawned")
        case "chat": return String(localized: "Same Group")
        default: return nil
        }
    }

    /// Whether a project of a todo has an Agent running on it (else the detail says 「当前没有 Agent」): a live session
    /// in that project, on the todos' hub group (`isOnTodosHub`: another group's computer may share the id and the
    /// project's name), on a computer that is connected (as the web: a disconnected computer's sessions turn unknown,
    /// not offline).
    static func hasLiveAgent(in space: TodoItem.Space, sessions: [Session], hubGroup: String?,
                             machineOnline: (String) -> Bool) -> Bool {
        guard machineOnline(space.machineID) else { return false }
        return sessions.contains { session in
            guard session.machineID == space.machineID, session.state.isLive,
                  isOnTodosHub(sessionGroup: session.group, hubGroup: hubGroup) else { return false }
            let name = session.spaceName.flatMap { $0.isEmpty ? nil : $0 } ?? session.spaceID
            return name == space.space
        }
    }

    static func createdLinkFailure(_ error: Error, isSpace: Bool) -> String {
        isSpace
            ? String(localized: "To-do created, but adding the project failed: \(error.localizedDescription)")
            : String(localized: "To-do created, but linking failed: \(error.localizedDescription)")
    }

    /// Whether a session may take a todo's actions here. The todos are the selected hub's (`AppModel.hub`), so a
    /// session on another hub group would send its request to the wrong hub and find no todo.
    static func isOnTodosHub(sessionGroup: String, hubGroup: String?) -> Bool {
        sessionGroup == (hubGroup ?? "")
    }

    /// The Agents of the given todos, read one by one through `session` (a view reads one session's own cell, not the
    /// whole list). Only Agents on `hubGroup` can be linked (`isOnTodosHub`), so the keys are built on that group.
    static func linkedSessions(of todos: [TodoItem], hubGroup: String, session: (SessionKey) -> Session?) -> [Session] {
        todos.flatMap { todo in
            todo.agents.compactMap { a in
                session(SessionKey(group: hubGroup, machineID: a.machineID, sessionID: a.sessionID))
            }
        }
    }

    /// GET /api/v1/todos answered 404: an older hub without todos. The entrance is hidden and nothing is shown as an error.
    public static func isOldHub(_ error: Error) -> Bool {
        (error as? APIError)?.status == 404
    }

    public typealias SessionLookup = @Sendable (_ machineID: String, _ sessionID: String) -> Session?

    public static func makeSessionLookup(_ sessions: [Session]) -> SessionLookup {
        var map = [String: Session]()
        for s in sessions {
            map["\(s.machineID)/\(s.sessionID)"] = s
        }
        let immutableMap = map
        return { mid, sid in immutableMap["\(mid)/\(sid)"] }
    }

    /// The Agent a task card names (#10904): the working one, else the one that moved last; nil while no row is known.
    /// A deleted row is absent from the lookup, like one the app has not read. Released Agents are not the task's any more.
    public static func taskLeadAgent(_ todo: TodoItem, lookup: SessionLookup) -> Session? {
        func movedAt(_ session: Session) -> Date { max(session.updatedAt ?? .distantPast, session.stateSince ?? .distantPast) }
        var lead: Session?
        for agent in todo.agents where agent.releasedAt == nil {
            guard let candidate = lookup(agent.machineID, agent.sessionID) else { continue }
            guard let current = lead else { lead = candidate; continue }
            let working = candidate.state == .working, leadWorking = current.state == .working
            if working != leadWorking ? working : movedAt(candidate) > movedAt(current) { lead = candidate }
        }
        return lead
    }

    /**
     * TodoItem status, first match wins:
     * 1. Done: the user marked it done (done_at != nil)
     * 2. Needs you: an attached agent needs the user (a question or an approval)
     * 3. Unread: an attached agent finished and the user has not looked yet
     * 4. Working: an attached agent is working or starting
     * 4.5 Waiting: an attached agent ended its turn but waits to be woken (`Session.waitsToBeWoken`, #3274)
     * 5. Follow-up: every attached agent is idle (seen, not running, or failed to start)
     * 6. Not started: no attached agent
     */
    public static func todoStatus(_ todo: TodoItem, lookup: SessionLookup? = nil, view: TodoSummary? = nil) -> TaskState {
        var waiting = false
        let states: [AgentState] = todo.agents.filter { $0.releasedAt == nil }.compactMap { agent in
            if let error = agent.startError, !error.isEmpty { return .idle }
            guard let session = lookup?(agent.machineID, agent.sessionID) else { return .offline }
            if session.state == .needsYou || session.state == .unread { return session.state }
            if session.starting == true { return .working }
            if session.waitsToBeWoken { waiting = true; return nil }
            return session.state
        }
        let state = TaskState(todo: todo, agents: states, waiting: waiting)
        if state == .notStarted, !todo.isDone, !todo.isCancelled, let rolled = view?.activeStepTaskState {
            return rolled
        }
        return state
    }

    /// Active status rolled up from open direct `part_of` subtasks when a parent to-do has no direct agents yet.
    /// `.working` takes precedence over `.waiting`; `needs_you` is never absorbed because it surfaces on its own row.
    public static func activeSubtaskStatus(
        for parentID: String,
        in todos: [TodoItem],
        lookup: SessionLookup? = nil,
        views: [String: TodoSummary] = [:]
    ) -> TaskState? {
        var rolled: TaskState?
        for child in todos {
            guard child.partOf == parentID, child.id != parentID,
                  !child.isDone, !child.isCancelled, !child.id.hasPrefix("todo_od_") else { continue }
            let status = todoStatus(child, lookup: lookup, view: views[child.id])
            if status == .working { return .working }
            if status == .waiting || child.wait != nil { rolled = .waiting }
        }
        return rolled
    }

    /// One-pass map of parent to-do ID → rolled-up active subtask state (`.working` beats `.waiting`), combining
    /// server `hasActiveStepView` projections with open direct `part_of` children.
    public static func activeSubtaskStatuses(
        in todos: [TodoItem],
        lookup: SessionLookup? = nil,
        views: [String: TodoSummary] = [:]
    ) -> [String: TaskState] {
        var out: [String: TaskState] = [:]
        for td in todos where !td.isDone && !td.isCancelled {
            if let step = views[td.id]?.activeStepTaskState {
                out[td.id] = step
            }
        }
        for child in todos {
            guard let parentID = child.partOf, !parentID.isEmpty, parentID != child.id,
                  !child.isDone, !child.isCancelled, !child.id.hasPrefix("todo_od_") else { continue }
            let status = todoStatus(child, lookup: lookup, view: views[child.id])
            if status == .working {
                out[parentID] = .working
            } else if (status == .waiting || child.wait != nil), out[parentID] != .working {
                out[parentID] = .waiting
            }
        }
        return out
    }

    /// Open direct `part_of` subtasks currently working or waiting, working first then most recently moved.
    public static func activeSubtasks(
        for parentID: String,
        in todos: [TodoItem],
        lookup: SessionLookup? = nil,
        views: [String: TodoSummary] = [:]
    ) -> [(todo: TodoItem, state: TaskState)] {
        todos.compactMap { child -> (todo: TodoItem, state: TaskState)? in
            guard child.partOf == parentID, child.id != parentID,
                  !child.isDone, !child.isCancelled, !child.id.hasPrefix("todo_od_") else { return nil }
            let status = todoStatus(child, lookup: lookup, view: views[child.id])
            if status == .working { return (child, .working) }
            if status == .waiting || child.wait != nil { return (child, .waiting) }
            return nil
        }.sorted { a, b in
            if a.state != b.state { return a.state == .working }
            let ta = a.todo.updatedAt ?? a.todo.createdAt ?? .distantPast
            let tb = b.todo.updatedAt ?? b.todo.createdAt ?? .distantPast
            if ta != tb { return ta > tb }
            return a.todo.id < b.todo.id
        }
    }

    /// Whether an open parent to-do has active (working or waiting) child steps via server `view` or `part_of` subtasks.
    public static func hasActiveSubtasks(
        _ todo: TodoItem,
        in todos: [TodoItem],
        lookup: SessionLookup? = nil,
        views: [String: TodoSummary] = [:]
    ) -> Bool {
        guard !todo.isDone, !todo.isCancelled else { return false }
        if views[todo.id]?.hasActiveStepView == true { return true }
        return activeSubtaskStatus(for: todo.id, in: todos, lookup: lookup, views: views) != nil
    }

    /// Resolves a to-do's displayed status, lifting an open parent with no direct agents when subtasks are working/waiting.
    public static func resolvedTodoStatus(
        _ todo: TodoItem,
        in todos: [TodoItem],
        lookup: SessionLookup? = nil,
        views: [String: TodoSummary] = [:]
    ) -> TaskState {
        let own = todoStatus(todo, lookup: lookup)
        guard own == .notStarted, !todo.isDone, !todo.isCancelled else { return own }
        let viewState = views[todo.id]?.activeStepTaskState
        let childState = activeSubtaskStatus(for: todo.id, in: todos, lookup: lookup, views: views)
        if childState == .working || viewState == .working { return .working }
        return childState ?? viewState ?? own
    }

    /**
     * Sorts the todo list:
     * - open todos first; what needs the user (needs you, unread) on top
     * - then by due date, earliest first (an overdue one before the rest), those without one after (#1683)
     * - then by status priority (working > follow-up > not started), newer first, by creation time
     * - done todos at the bottom
     */
    public static func sortTodos(_ todos: [TodoItem], lookup: SessionLookup? = nil, calendar: Calendar = .current) -> [TodoItem] {
        todos.sorted { a, b in
            let aDone = a.isDone
            let bDone = b.isDone
            if aDone != bDone { return !aDone }

            let aStat = todoStatus(a, lookup: lookup)
            let bStat = todoStatus(b, lookup: lookup)
            if (aStat.todoRank <= 1 || bStat.todoRank <= 1) && aStat.todoRank != bStat.todoRank {
                return aStat.todoRank < bStat.todoRank
            }
            if !aDone {
                switch (dueBy(a, calendar: calendar), dueBy(b, calendar: calendar)) {
                case let (x?, y?) where x != y: return x < y
                case (.some, nil): return true
                case (nil, .some): return false
                default: break
                }
            }
            if aStat.todoRank != bStat.todoRank { return aStat.todoRank < bStat.todoRank }

            let tA = a.createdAt?.timeIntervalSince1970 ?? 0
            let tB = b.createdAt?.timeIntervalSince1970 ?? 0
            if tA != tB { return tA > tB }
            return a.id < b.id
        }
    }

    /// The day of a todo's `due_date` ("yyyy-MM-dd") at its start in `calendar`'s time zone; nil without a readable one.
    public static func dueDay(_ todo: TodoItem, calendar: Calendar = .current) -> Date? {
        guard let s = todo.dueDate else { return nil }
        let parts = s.split(separator: "-").compactMap { Int($0) }
        guard parts.count == 3 else { return nil }
        return calendar.date(from: DateComponents(year: parts[0], month: parts[1], day: parts[2]))
    }

    /// The day `date` is in, written as a `due_date` ("yyyy-MM-dd"): what `dueDay` reads back.
    public static func dayKey(_ date: Date, calendar: Calendar = .current) -> String {
        let c = calendar.dateComponents([.year, .month, .day], from: date)
        return String(format: "%04d-%02d-%02d", c.year ?? 0, c.month ?? 0, c.day ?? 0) // i18n-ignore: wire format
    }

    /// The moment a todo is due by: its `due_at`, or the end of its due day; nil without either.
    public static func dueBy(_ todo: TodoItem, calendar: Calendar = .current) -> Date? {
        if let at = todo.dueAt { return at }
        guard let day = dueDay(todo, calendar: calendar),
              let next = calendar.date(byAdding: .day, value: 1, to: day) else { return nil }
        return next.addingTimeInterval(-1)
    }

    /// An open todo whose due moment has passed.
    public static func isOverdue(_ todo: TodoItem, now: Date = .now, calendar: Calendar = .current) -> Bool {
        guard !todo.isDone, let by = dueBy(todo, calendar: calendar) else { return false }
        return by < now
    }

    /**
     * Finds the most urgent attached agent of a todo, with its summary
     */
    public static func mostUrgentAgent(_ todo: TodoItem, lookup: SessionLookup? = nil) -> TodoMostUrgent? {
        let active = todo.agents.filter { $0.releasedAt == nil }
        if active.isEmpty { return nil }

        func score(_ st: AgentState, isFailed: Bool) -> Int {
            if isFailed { return 1 }
            switch st {
            case .needsYou: return 4
            case .unread: return 3
            case .working: return 2
            default: return 0
            }
        }

        var best: TodoMostUrgent?
        var bestScore = -1

        for a in active {
            let isFailed = a.startError.map { !$0.isEmpty } ?? false
            let s = lookup?(a.machineID, a.sessionID)
            let st = isFailed ? .offline : (s?.state ?? .offline)
            let sc = score(st, isFailed: isFailed)
            if sc > bestScore || best == nil {
                bestScore = sc
                best = TodoMostUrgent(agent: a, session: s, status: st, isFailed: isFailed)
            }
        }

        return best
    }

    private static func sessionRank(_ s: Session, isMuted: (Session) -> Bool) -> Int {
        let state = s.state
        let waiting = (state == .idle || state == .unknown) && (s.loop != nil || !(s.background ?? []).isEmpty || (s.subagents ?? []).contains(where: \.running) || !s.runningWorkflows.isEmpty)
        let muted = isMuted(s)
        if state == .needsYou { return 0 }
        if muted && (state == .working || state == .unread || waiting) { return 4 }
        if state == .unread { return 1 }
        if state == .working { return 2 }
        if waiting { return 3 }
        return 5
    }

    /// An agent opened by hand in herdr or Orca (its terminals and its own chats, #17056): not started by Persona (nor
    /// spawned through it). Android's `isOpenedByHand`.
    static func isOpenedByHand(_ s: Session) -> Bool {
        (s.spaceKind == "herdr" || s.spaceKind == "orca") && !s.startedByPersona
    }

    private static func byDate(_ a: Session, _ b: Session) -> Bool {
        if a.sortDate != b.sortDate { return a.sortDate > b.sortDate }
        if a.sessionID != b.sessionID { return a.sessionID < b.sessionID }
        return a.machineID < b.machineID
    }

    /**
     * Pure grouping for the Agents sidebar, by todo:
     * - one section per open todo with attached agents; the header shows the todo title and status, and tapping it opens the todo
     * - agents with no todo opened by hand (a terminal, or Orca's own chats, #17056) get their own section, "Started Manually",
     *   before Unassigned (#2608, #2917)
     * - the other agents with no todo go into the last section, "Unassigned"
     * - both start folded below todos unless one of their agents needs you (unread alone stays folded, many lists always
     *   have some); with no todo above they are the whole list, open (#1836, #6458). Each says what it holds (`hint`);
     *   `keepEmpty`: both are listed while empty, to say it (the list with nothing narrowing it)
     * - pinning, muting and the "Recent (Not Running)" rules match the "By Status" grouping
     */
    public static func buildTodoAgentGroups(
        sessions: [Session],
        todos: [TodoItem],
        isMuted: (Session) -> Bool,
        keepEmpty: Bool = false
    ) -> [TodoAgentGroup] {
        let live = sessions.filter { $0.state.isLive }
        let lookup = makeSessionLookup(live)

        let openTodos = sortTodos(todos.filter { !$0.isDone }, lookup: lookup)

        var liveByKey = [String: Session]()
        for s in live {
            liveByKey["\(s.machineID)/\(s.sessionID)"] = s
        }

        var assignedSessionKeys = Set<String>()
        var groups: [TodoAgentGroup] = []

        for todo in openTodos {
            var todoSessions: [Session] = []
            let activeAgents = todo.agents.filter { $0.releasedAt == nil }

            for a in activeAgents {
                let key = "\(a.machineID)/\(a.sessionID)"
                if let s = liveByKey[key], !assignedSessionKeys.contains(key) {
                    todoSessions.append(s)
                    assignedSessionKeys.insert(key)
                }
            }

            for s in live {
                let key = "\(s.machineID)/\(s.sessionID)"
                if s.todo?.id == todo.id, !assignedSessionKeys.contains(key) {
                    todoSessions.append(s)
                    assignedSessionKeys.insert(key)
                }
            }

            if !todoSessions.isEmpty {
                todoSessions.sort { a, b in
                    let rA = sessionRank(a, isMuted: isMuted)
                    let rB = sessionRank(b, isMuted: isMuted)
                    if rA != rB { return rA < rB }
                    return byDate(a, b)
                }

                let st = todoStatus(todo, lookup: lookup)
                groups.append(TodoAgentGroup(
                    key: "todo:\(todo.id)",
                    name: todo.title,
                    sessions: todoSessions,
                    todoID: todo.id,
                    todoStatus: st
                ))
            }
        }

        let byRank = { (a: Session, b: Session) -> Bool in
            let rA = sessionRank(a, isMuted: isMuted)
            let rB = sessionRank(b, isMuted: isMuted)
            if rA != rB { return rA < rB }
            return byDate(a, b)
        }
        let rest = live.filter { !assignedSessionKeys.contains("\($0.machineID)/\($0.sessionID)") }

        // Opened by hand in herdr or Orca and on no todo: no auto-link rule knows them (not spawned, their space is on no
        // todo), so they get a section of their own before Unassigned (#2608, #2917, #17056).
        let below = !groups.isEmpty
        let manual = rest.filter(isOpenedByHand).sorted(by: byRank)
        let unassigned = rest.filter { !isOpenedByHand($0) }.sorted(by: byRank)
        for (key, name, hint, list) in [
            ("todo:manual", String(localized: "Started Manually"), String(localized: "Agents you opened yourself on your computer, not on any to-do. Touch and hold one › Link to To-do… to file it."), manual),
            ("todo:none", String(localized: "Unassigned"), String(localized: "On no to-do; often started from Lark, the phone or elsewhere. Touch and hold one › Link to To-do… to file it."), unassigned),
        ] where !list.isEmpty || keepEmpty {
            groups.append(TodoAgentGroup(key: key, name: name, sessions: list, todoID: nil, todoStatus: nil,
                                         folded: below && !list.contains { $0.state == .needsYou }, hint: hint))
        }

        return groups
    }

    /// What is handed over, which names it in the context title: the old to-dos page's to-do, or a task from the Tasks page
    /// (the same ledger entry and id; the web's `TodoContextKind`, #24893).
    public enum TodoContextKind: Sendable {
        case todo, task
    }

    /**
     * Format of the context attached when a todo is handed to an Agent (the same as the inbox's)
     * `<persona-context kind="context" title="…" url="">notes</persona-context>`, the title 「待办 · <title>」, or
     * 「任务 · <title>」 for a task
     */
    public static func formatTodoContext(title: String, notes: String?, kind: TodoContextKind = .todo) -> String {
        let t = title
            .replacingOccurrences(of: "&", with: "&amp;")
            .replacingOccurrences(of: "\"", with: "&quot;")
            .replacingOccurrences(of: "<", with: "&lt;")
            .replacingOccurrences(of: ">", with: "&gt;")
        let body = ContextText.inBlock((notes ?? "").trimmingCharacters(in: .whitespacesAndNewlines))
        let label = switch kind {
        case .todo: "待办" // i18n-ignore: context sent to the agent
        case .task: "任务" // i18n-ignore: context sent to the agent
        }
        return "<persona-context kind=\"context\" title=\"\(label) · \(t)\" url=\"\">\(body)</persona-context>" // i18n-ignore: context sent to the agent
    }
}

// MARK: - APIClient extensions for Todos

extension APIClient {
    /// How long closing or accepting a to-do may wait for the owner's confirmation card: the assistant manager waits up
    /// to 45 s (`confirmOwnerTaskClose` in `server/internal/assistant/task_close_work.go`) when a linked Agent still
    /// has active monitoring, background work, or a scheduled wake, so the request waits longer than that to receive
    /// the confirmation result or 422 refusal instead of aborting early at 30 s.
    nonisolated static let todoCloseConfirmWait: TimeInterval = 45 + 20

    struct TodoResponse: Decodable, Sendable {
        var todo: TodoItem
        /// What the closed to-do's Agent still runs (#25811); absent when nothing does, and from an older hub.
        var stillRunning: StillRunningWork?

        enum CodingKeys: String, CodingKey { case todo, stillRunning = "still_running" }

        init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            todo = try c.decode(TodoItem.self, forKey: .todo)
            stillRunning = (try? c.decodeIfPresent(StillRunningWork.self, forKey: .stillRunning)).flatMap { $0 }
        }
    }

    /// Enforce that a domain write answered for the item it was asked about (#34278).
    nonisolated func checkedTodoIdentity(_ item: TodoItem, expected: String) throws -> TodoItem {
        guard item.id == expected else {
            throw APIError(status: 502, message: "The server answered for another item.",
                           fields: ["code": "identity_mismatch"])
        }
        return item
    }

    /// Which domain a generic write targets when the caller does not name one: Core Tasks when the write routes are
    /// advertised, else the Personal module when advertised, else the legacy route.
    nonisolated var defaultTodoWriteDomain: TodoDomain {
        if taskWriteRoutes { return .task }
        if taskRouteFeatures.personalTodosRoute == .module { return .personal }
        if taskContractsReadable { return .task }
        return .personal
    }

    /// Link a whole project to a to-do (`PUT …/tasks/{id}/spaces…` when advertised, `/todos/…` on an older hub).
    func linkTodoSpace(todoID: String, machineID: String, space: String) async throws {
        let legacy = TodosLogic.spacePath(todoID: todoID, machineID: machineID, space: space)
        let task = TodosLogic.spacePath(todoID: todoID, machineID: machineID, space: space, prefix: "/api/v1/tasks")
        _ = try await TaskRouteFallback.twinWrite(canonical: taskWriteRoutes) {
            try await request("PUT", task)
        } legacy: {
            try await request("PUT", legacy)
        }
    }

    func unlinkTodoSpace(todoID: String, machineID: String, space: String) async throws {
        let legacy = TodosLogic.spacePath(todoID: todoID, machineID: machineID, space: space)
        let task = TodosLogic.spacePath(todoID: todoID, machineID: machineID, space: space, prefix: "/api/v1/tasks")
        _ = try await TaskRouteFallback.twinWrite(canonical: taskWriteRoutes) {
            try await request("DELETE", task)
        } legacy: {
            try await request("DELETE", legacy)
        }
    }

    public struct CreateTodoRequest: Encodable, Sendable {
        var title: String
        var notes: String?
        /// Due at a moment or on a day ("yyyy-MM-dd"), as `TodoPlanChange.Due` (#2029: one made on the calendar).
        var dueAt: Date?
        var dueDate: String?

        enum CodingKeys: String, CodingKey {
            case title, notes
            case dueAt = "due_at", dueDate = "due_date"
        }
    }

    public func createTodo(title: String, notes: String? = nil, due: TodoPlanChange.Due? = nil,
                           domain: TodoDomain = .personal) async throws -> TodoItem {
        var body = CreateTodoRequest(title: title.trimmingCharacters(in: .whitespacesAndNewlines),
                                     notes: notes?.trimmingCharacters(in: .whitespacesAndNewlines))
        switch due {
        case .some(.at(let at)): body.dueAt = at
        case .some(.day(let day)): body.dueDate = day
        case .some(.none), nil: break
        }
        switch domain {
        case .task:
            if taskWriteRoutes {
                return try await TaskRouteFallback.twinWrite(canonical: true) {
                    let data = try await request("POST", "/api/v1/tasks", body: body)
                    return try JSON.decoder.decode(CoreTaskWriteReplyWire.self, from: data).task.todo()
                } legacy: {
                    try await post("/api/v1/todos", body: body, as: TodoResponse.self).todo
                }
            }
            return try await post("/api/v1/todos", body: body, as: TodoResponse.self).todo
        case .personal:
            struct PersonalBody: Encodable {
                var title: String
                var notes: String?
                var dueAt: Date?
                var dueDate: String?
                enum CodingKeys: String, CodingKey {
                    case title, notes, dueAt = "due_at", dueDate = "due_date"
                }
            }
            let personal = PersonalBody(title: body.title, notes: body.notes, dueAt: body.dueAt, dueDate: body.dueDate)
            return try await TaskRouteFallback.personalWrite(api: self) {
                let data = try await request("POST", "/api/v1/modules/personal-todos/items", body: personal)
                return try JSON.decoder.decode(PersonalTodoReplyWire.self, from: data).item.todo(manager: managerID)
            } legacy: {
                try await post("/api/v1/todos", body: body, as: TodoResponse.self).todo
            }
        }
    }

    public struct UpdateTodoRequest: Encodable, Sendable {
        var title: String?
        var notes: String?
        var done: Bool?
    }

    public func updateTodo(id: String, title: String? = nil, notes: String? = nil, done: Bool? = nil,
                           domain: TodoDomain? = nil) async throws -> TodoItem {
        try await updateTodoReply(id: id, title: title, notes: notes, done: done, domain: domain).todo
    }

    /// `updateTodo` with what a closed to-do's Agent still runs (#25811). A hub since #25875 closes it at once; an older one
    /// may still wait for the owner's confirmation in the main chat, so the long wait stays. Task rows use the narrow
    /// Core receipt (`{task, still_running?}`); personal rows use the module item (`{item}`).
    func updateTodoReply(id: String, title: String? = nil, notes: String? = nil, done: Bool? = nil,
                         domain: TodoDomain? = nil, opID: UUID? = nil) async throws -> TodoWriteReply {
        let encId = id.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed) ?? id
        let body = UpdateTodoRequest(title: title, notes: notes, done: done)
        let timeout: TimeInterval = done == true ? Self.todoCloseConfirmWait : 30
        let target = domain ?? defaultTodoWriteDomain
        switch target {
        case .task:
            if taskWriteRoutes {
                return try await TaskRouteFallback.twinWrite(canonical: true) {
                    let data = try await request("PATCH", "/api/v1/tasks/\(encId)", body: body, timeout: timeout, opID: opID)
                    let reply = try JSON.decoder.decode(CoreTaskWriteReplyWire.self, from: data)
                    let todo = try checkedTodoIdentity(reply.task.todo(), expected: id)
                    return TodoWriteReply(todo: todo, stillRunning: reply.stillRunning)
                } legacy: {
                    let data = try await request("PATCH", "/api/v1/todos/\(encId)", body: body, timeout: timeout, opID: opID)
                    let answer = try JSON.decoder.decode(TodoResponse.self, from: data)
                    return TodoWriteReply(todo: try checkedTodoIdentity(answer.todo, expected: id), stillRunning: answer.stillRunning)
                }
            }
            let data = try await request("PATCH", "/api/v1/todos/\(encId)", body: body, timeout: timeout, opID: opID)
            let answer = try JSON.decoder.decode(TodoResponse.self, from: data)
            return TodoWriteReply(todo: try checkedTodoIdentity(answer.todo, expected: id), stillRunning: answer.stillRunning)
        case .personal:
            return try await TaskRouteFallback.personalWrite(api: self) {
                let data = try await request("PATCH", "/api/v1/modules/personal-todos/items/\(encId)", body: body,
                                             timeout: timeout, opID: opID)
                let item = try JSON.decoder.decode(PersonalTodoReplyWire.self, from: data).item
                let todo = try checkedTodoIdentity(item.todo(manager: managerID), expected: id)
                return TodoWriteReply(todo: todo, stillRunning: nil)
            } legacy: {
                let data = try await request("PATCH", "/api/v1/todos/\(encId)", body: body, timeout: timeout, opID: opID)
                let answer = try JSON.decoder.decode(TodoResponse.self, from: data)
                return TodoWriteReply(todo: try checkedTodoIdentity(answer.todo, expected: id), stillRunning: answer.stillRunning)
            }
        }
    }

    /// A change to a todo's due date, reminder or priority (#1683): nil leaves a field as it is; `.none` / a nil
    /// reminder clear it (sent as JSON null).
    nonisolated public struct TodoPlanChange: Encodable, Sendable, Equatable {
        nonisolated public enum Due: Sendable, Equatable {
            case none
            /// Due at a moment.
            case at(Date)
            /// Due on a day, "yyyy-MM-dd" in the user's time zone.
            case day(String)
        }

        public var due: Due?
        public var remindAt: Date??
        /// "" normal, "high", "low".
        public var priority: String?
        /// A knowledge-base project's slug, "" for none (#2581); nil leaves it as it is.
        public var project: String?

        public init(due: Due? = nil, remindAt: Date?? = nil, priority: String? = nil, project: String? = nil) {
            self.due = due
            self.remindAt = remindAt
            self.priority = priority
            self.project = project
        }

        enum CodingKeys: String, CodingKey {
            case priority, project
            case dueAt = "due_at", dueDate = "due_date", remindAt = "remind_at"
        }

        public func encode(to encoder: Encoder) throws {
            var c = encoder.container(keyedBy: CodingKeys.self)
            switch due {
            case nil: break
            case .some(.none): try c.encodeNil(forKey: .dueAt)
            case .some(.at(let d)): try c.encode(d, forKey: .dueAt)
            case .some(.day(let day)): try c.encode(day, forKey: .dueDate)
            }
            if let remindAt {
                if let d = remindAt { try c.encode(d, forKey: .remindAt) } else { try c.encodeNil(forKey: .remindAt) }
            }
            if let priority { try c.encode(priority, forKey: .priority) }
            if let project { try c.encode(project, forKey: .project) }
        }
    }

    public func updateTodoPlan(id: String, _ change: TodoPlanChange, domain: TodoDomain? = nil) async throws -> TodoItem {
        let encId = id.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed) ?? id
        let target = domain ?? defaultTodoWriteDomain
        switch target {
        case .task:
            if taskWriteRoutes {
                return try await TaskRouteFallback.twinWrite(canonical: true) {
                    let data = try await request("PATCH", "/api/v1/tasks/\(encId)", body: change)
                    return try checkedTodoIdentity(try JSON.decoder.decode(CoreTaskWriteReplyWire.self, from: data).task.todo(), expected: id)
                } legacy: {
                    let data = try await request("PATCH", "/api/v1/todos/\(encId)", body: change)
                    return try checkedTodoIdentity(try JSON.decoder.decode(TodoResponse.self, from: data).todo, expected: id)
                }
            }
            let data = try await request("PATCH", "/api/v1/todos/\(encId)", body: change)
            return try checkedTodoIdentity(try JSON.decoder.decode(TodoResponse.self, from: data).todo, expected: id)
        case .personal:
            // The Personal module rejects unknown fields: `project` belongs to Core Tasks and is never sent here.
            var personalChange = change
            personalChange.project = nil
            return try await TaskRouteFallback.personalWrite(api: self) {
                let data = try await request("PATCH", "/api/v1/modules/personal-todos/items/\(encId)", body: personalChange)
                let item = try JSON.decoder.decode(PersonalTodoReplyWire.self, from: data).item
                return try checkedTodoIdentity(item.todo(manager: managerID), expected: id)
            } legacy: {
                let data = try await request("PATCH", "/api/v1/todos/\(encId)", body: change)
                return try checkedTodoIdentity(try JSON.decoder.decode(TodoResponse.self, from: data).todo, expected: id)
            }
        }
    }

    /// A seen/unseen reply is `{"todo": Todo}` on `/todos` and `{"task": TaskWritten}` on `/tasks`; both carry the
    /// mark `seen_at` the caller reads, while the legacy reply also carries the list fields.
    private struct TodoSeenResponse: Decodable, Sendable {
        var todo: TodoItem

        enum CodingKeys: String, CodingKey { case todo, task }

        init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            if let todo = try? c.decode(TodoItem.self, forKey: .todo) {
                self.todo = todo
            } else {
                self.todo = try c.decode(TodoItem.self, forKey: .task)
            }
        }
    }

    /// Got It on a Just finished to-do, or opening it (#5707, docs/assistant/todo-status-sop.md "Seen"): the hub marks it
    /// seen (`PUT …/seen`) or, with `seen` false, takes the mark off (`DELETE`, Undo), and answers the to-do. Only for a
    /// hub that lists `todo_seen` (`TodoSeen.feature`).
    public func setTodoSeen(id: String, seen: Bool) async throws -> TodoItem {
        let encId = id.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed) ?? id
        let method = seen ? "PUT" : "DELETE"
        let legacy = "/api/v1/todos/\(encId)/seen"
        let task = "/api/v1/tasks/\(encId)/seen"
        let data = try await TaskRouteFallback.twinWrite(canonical: taskWriteRoutes) {
            try await request(method, task)
        } legacy: {
            try await request(method, legacy)
        }
        return try JSON.decoder.decode(TodoSeenResponse.self, from: data).todo
    }

    /// Siri's New To-Do: creates a plain to-do through the personal-todos module route (#34278), so it stays a
    /// Personal To-do rather than the item_type task `POST /api/v1/tasks` forces. A Hub without the module route uses
    /// the legacy to-do create.
    public func createPersonalTodo(title: String, notes: String? = nil) async throws -> TodoItem {
        struct Body: Encodable { var title: String; var notes: String? }
        struct Reply: Decodable { var item: TodoItem }
        let body = Body(title: title, notes: notes)
        let item = try await TaskRouteFallback.personalWrite(api: self) {
            let data = try await request("POST", "/api/v1/modules/personal-todos/items", body: body)
            return try JSON.decoder.decode(Reply.self, from: data).item
        } legacy: {
            try await post("/api/v1/todos", body: body, as: TodoResponse.self).todo
        }
        var normalized = item
        if normalized.notes?.isEmpty == true { normalized.notes = nil }
        return normalized
    }

    public func deleteTodo(id: String, domain: TodoDomain? = nil) async throws {
        let encId = id.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed) ?? id
        let target = domain ?? defaultTodoWriteDomain
        switch target {
        case .task:
            _ = try await TaskRouteFallback.twinWrite(canonical: taskWriteRoutes) {
                try await request("DELETE", "/api/v1/tasks/\(encId)")
            } legacy: {
                try await request("DELETE", "/api/v1/todos/\(encId)")
            }
        case .personal:
            _ = try await TaskRouteFallback.personalWrite(api: self) {
                try await request("DELETE", "/api/v1/modules/personal-todos/items/\(encId)")
            } legacy: {
                try await request("DELETE", "/api/v1/todos/\(encId)")
            }
        }
    }

    public func linkTodoAgent(todoID: String, machineID: String, sessionID: String) async throws {
        let encTodo = todoID.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed) ?? todoID
        let encMid = machineID.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed) ?? machineID
        let encSid = sessionID.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed) ?? sessionID
        _ = try await TaskRouteFallback.write(canonical: taskWriteRoutes) {
            try await request("PUT", "/api/v1/tasks/\(encTodo)/agents/\(encMid)/\(encSid)")
        } legacy: {
            try await request("PUT", "/api/v1/todos/\(encTodo)/agents/\(encMid)/\(encSid)")
        }
    }

    public func unlinkTodoAgent(todoID: String, machineID: String, sessionID: String) async throws {
        let encTodo = todoID.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed) ?? todoID
        let encMid = machineID.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed) ?? machineID
        let encSid = sessionID.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed) ?? sessionID
        _ = try await TaskRouteFallback.write(canonical: taskWriteRoutes) {
            try await request("DELETE", "/api/v1/tasks/\(encTodo)/agents/\(encMid)/\(encSid)")
        } legacy: {
            try await request("DELETE", "/api/v1/todos/\(encTodo)/agents/\(encMid)/\(encSid)")
        }
    }
}

/// The text a todo's detail page edits: its title and notes. The page takes the stored text when it shows a todo, and
/// keeps what the user is typing, so one todo's text never lands in another todo's fields.
nonisolated struct TodoEditorText: Equatable {
    var title: String
    var notes: String

    init(title: String = "", notes: String = "") {
        self.title = title
        self.notes = notes
    }

    init(_ todo: TodoItem) {
        title = todo.title
        notes = todo.notes ?? ""
    }

    /// Takes the stored text of `todo`, except in a field the user is editing.
    mutating func reseed(from todo: TodoItem, editingTitle: Bool, editingNotes: Bool) {
        if !editingTitle { title = todo.title }
        if !editingNotes { notes = todo.notes ?? "" }
    }
}

/// The session marker remains authoritative even before the todo list is available.
nonisolated enum TodoLinkTarget: Equatable, Sendable {
    case agent(machineID: String, sessionID: String, currentTodoID: String?)
    case space(TodoItem.Space)

    var id: String {
        switch self {
        case .agent(let machine, let session, _): "agent/\(machine)/\(session)"
        case .space(let project): "space/\(project.machineID)/\(project.space)"
        }
    }

    var isSpace: Bool { if case .space = self { true } else { false } }

    func currentTodoID(in todos: [TodoItem]) -> String? {
        switch self {
        case .agent(_, _, let current): current
        case .space(let project): TodosLogic.findTodoForSpace(todos, machineID: project.machineID, space: project.space)?.id
        }
    }
}

nonisolated struct TodoLinkDraft: Equatable {
    var selectedTodoID = ""
    var creating = false
    var newTitle = ""
    var busy = false

    mutating func reset(currentTodoID: String?) {
        self = TodoLinkDraft(selectedTodoID: currentTodoID ?? "")
    }
}
