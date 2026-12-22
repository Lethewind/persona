#if os(iOS)
import Foundation
import PersonaWire
import PersonalTodos
import SwiftUI
import TasksKernel

/// Resolved top-level state for the Tasks surface on iOS (`tasks-kernel` GA, #31885).
/// Core Tasks is the default on supporting managers; older hubs show read-only upgrade guidance
/// and unknown capabilities strictly forbid blind writes (no fallback to the legacy writable To-dos shell).
nonisolated enum TasksKernelState: Equatable, Sendable {
    /// Target manager capability is not yet loaded or could not be confirmed: read-only, zero blind writes.
    case capabilityUnknown
    /// Target manager is online and omits `tasks_contracts_v1` (or transport unavailable): read-only upgrade notice.
    case upgradeRequired
    /// Target manager is offline: read-only offline notice, zero writes.
    case assistantOffline
    /// Target manager supports `tasks_contracts_v1` (`readOnly` or `readWrite`): Core Tasks active (plus Personal To-dos if enabled).
    case active
}

/// Pure routing, formatting, and presentation helpers for TasksKernel & PersonalTodos (P4: no per-body allocations).
nonisolated enum TasksKernelRouting {
    /// Resolves the GA Tasks surface state from transport availability and manager capabilities.
    static func resolveState(
        hasTransport: Bool,
        core: TaskReadAccess,
        personal: TaskModuleAccess
    ) -> TasksKernelState {
        guard hasTransport else { return .upgradeRequired }
        switch core {
        case .readWrite, .readOnly:
            return .active
        case .offline:
            return .assistantOffline
        case .unavailable:
            return personal == .available ? .active : .upgradeRequired
        case .unannounced:
            return personal == .available ? .active : .capabilityUnknown
        }
    }

    /// Resolves which split surface renders on an active Tasks Kernel session.
    /// Collapses single-home to Core Tasks whenever `module.personal-todos` is off unless explicit setup was requested (calendar).
    static func resolveSurface(
        requested: TasksKernelSurface,
        allowsPersonalSetup: Bool,
        coreAccess: TaskReadAccess,
        hasPersonalStore: Bool
    ) -> TasksKernelSurface {
        switch requested {
        case .personal:
            if hasPersonalStore { return .personal }
            if allowsPersonalSetup && coreAccess.canRead { return .personal }
            return .core
        case .core:
            if !coreAccess.canRead && hasPersonalStore { return .personal }
            return .core
        }
    }

    enum DetailRoute: Equatable {
        case core(CoreTaskDetailRoute)
        case personal(PersonalTodoDetailRoute)
    }

    /// A detail ID belongs to the requested side even when the workspace is showing the other list.
    @MainActor static func detailRoute(
        for request: TodosSurfaceRequest, manager: TaskManagerID?,
        hasCoreStore: Bool, hasPersonalStore: Bool
    ) -> DetailRoute? {
        guard let id = request.detail else { return nil }
        switch request.surface {
        case .core:
            guard let manager, hasCoreStore else { return nil }
            return .core(CoreTaskDetailRoute(address: TaskAddress(manager: manager, id: TaskID(id))))
        case .personal:
            guard hasPersonalStore else { return nil }
            return .personal(PersonalTodoDetailRoute(itemID: PersonalTodoID(rawValue: id)))
        }
    }

    /// Whether the Core Tasks page offers the List / Board switch for Task Workspace.
    static func showsWorkspaceBoard(workspaceAccess: TaskModuleAccess, hasWorkspaceStore: Bool) -> Bool {
        workspaceAccess == .available && hasWorkspaceStore
    }

    /// Resolves the active Core Tasks view mode, collapsing back to List when Task Workspace is unavailable.
    static func effectiveCoreViewMode(_ requested: CoreTasksViewMode, workspaceAvailable: Bool) -> CoreTasksViewMode {
        workspaceAvailable ? requested : .list
    }
}

/// View mode for Core Tasks when Task Workspace is available on the active manager.
nonisolated enum CoreTasksViewMode: String, CaseIterable, Hashable, Sendable {
    case list
    case board
}

/// Top-level surface when both Core Tasks and Personal To-dos are active.
nonisolated enum TasksKernelSurface: String, CaseIterable, Hashable, Sendable {
    case core
    case personal
}

/// Filter buckets for Personal To-dos (preserving server list order within each bucket).
nonisolated enum PersonalTodoFilter: String, CaseIterable, Hashable, Identifiable, Sendable {
    case active
    case someday
    case done

    var id: String { rawValue }

    var title: String {
        switch self {
        case .active: String(localized: "Active [Tasks Kernel]")
        case .someday: String(localized: "Someday [Tasks Kernel]")
        case .done: String(localized: "Done [Tasks Kernel]")
        }
    }
}

nonisolated enum TasksKernelFormat {
    private static let isoDateTimeStyle = Date.ISO8601FormatStyle()
    private static let shortDateStyle = Date.FormatStyle(date: .abbreviated, time: .omitted)
    private static let shortDateTimeStyle = Date.FormatStyle(date: .abbreviated, time: .shortened)

    static func civilDateString(from date: Date, calendar: Calendar = .current) -> String {
        let comps = calendar.dateComponents([.year, .month, .day], from: date)
        let y = comps.year ?? 1970
        let m = comps.month ?? 1
        let d = comps.day ?? 1
        return String(format: "%04d-%02d-%02d", y, m, d)
    }

    static func parseCivilDate(_ string: String, calendar: Calendar = .current) -> Date? {
        let parts = string.split(separator: "-")
        guard parts.count == 3,
              let y = Int(parts[0]),
              let m = Int(parts[1]),
              let d = Int(parts[2]) else {
            return nil
        }
        var comps = DateComponents()
        comps.calendar = calendar
        comps.year = y
        comps.month = m
        comps.day = d
        return comps.date
    }

    static func rfc3339String(from date: Date) -> String {
        date.formatted(isoDateTimeStyle)
    }

    static func shortTimestamp(_ isoString: String) -> String {
        guard let date = JSON.parseDate(isoString) else { return "" }
        return shortDateTime(date)
    }

    static func shortDateTime(_ date: Date) -> String {
        date.formatted(shortDateTimeStyle)
    }

    static func shortDate(_ date: Date) -> String {
        date.formatted(shortDateStyle)
    }

    static func phaseTitle(_ phase: CoreTaskPhase) -> String {
        switch phase {
        case .idle: String(localized: "Idle [Tasks Kernel]")
        case .working: String(localized: "Working [Tasks Kernel]")
        case .waiting: String(localized: "Waiting [Tasks Kernel]")
        case .needsYou: String(localized: "Needs You [Tasks Kernel]")
        case .pendingReview: String(localized: "Pending Review [Tasks Kernel]")
        case .done: String(localized: "Done [Tasks Kernel]")
        case .cancelled: String(localized: "Cancelled [Tasks Kernel]")
        case .unknown: String(localized: "Unknown [Tasks Kernel]")
        }
    }

    /// The status chip's words (#24266): why an idle task is idle when the hub says, so work an Agent already did does
    /// not read "Idle"; else the phase. A task nobody has started, an older hub (no `idle`) and a reason this build does
    /// not know keep the phase's word. Each reason uses the words iOS already has for it.
    static func statusTitle(_ summary: TaskSummary) -> String {
        guard summary.phase == .idle, let idle = summary.idle else { return phaseTitle(summary.phase) }
        switch idle.reason {
        case .queued: return String(localized: "Queued [Tasks Kernel]")
        case .startFailed: return String(localized: "Didn't Start")
        case .finished: return StateName.followUp.text
        case .stopped: return String(localized: "Nobody is working on this")
        case .computerOffline: return String(localized: "Computer Offline [Tasks Kernel]")
        case .notStarted, .unknown: return phaseTitle(summary.phase)
        }
    }

    static func phaseTone(_ phase: CoreTaskPhase) -> StatusTone {
        switch phase {
        case .needsYou: StatusPalette.needsYou
        case .working: StatusPalette.working
        case .waiting: StatusPalette.backgroundWaiting
        case .pendingReview: StatusPalette.unread
        case .done: StatusPalette.unread
        case .cancelled, .idle, .unknown: StatusPalette.idle
        }
    }

    static func phaseSymbol(_ phase: CoreTaskPhase) -> String {
        switch phase {
        case .needsYou: Theme.Icon.needsYou
        case .working: Theme.Icon.working
        case .waiting: Theme.Icon.time
        case .pendingReview: Theme.Icon.supervised
        case .done: Theme.Icon.successFilled
        case .cancelled: Theme.Icon.end
        case .idle, .unknown: Theme.Icon.dot
        }
    }

    static func isTerminal(_ phase: CoreTaskPhase) -> Bool {
        phase == .done || phase == .cancelled
    }

    static func isClosedBoardSection(_ key: TodoBoardSectionKey) -> Bool {
        key == .done || key == .cancelled
    }

    static func boardSectionTitle(_ key: TodoBoardSectionKey) -> String {
        switch key {
        case .needsYou: String(localized: "Needs You [Tasks Kernel]")
        case .canWait: String(localized: "Can Wait [Tasks Kernel]")
        case .inProgress: String(localized: "In Progress [Tasks Kernel]")
        case .pendingReview: String(localized: "Pending Review [Tasks Kernel]")
        case .waiting: String(localized: "Waiting [Tasks Kernel]")
        case .todo: String(localized: "To Do [Tasks Kernel]")
        case .someday: String(localized: "Someday [Tasks Kernel]")
        case .done: String(localized: "Done [Tasks Kernel]")
        case .cancelled: String(localized: "Cancelled [Tasks Kernel]")
        case .unknown: String(localized: "Other [Tasks Kernel]")
        }
    }

    static func boardSectionTone(_ key: TodoBoardSectionKey) -> StatusTone {
        switch key {
        case .needsYou: StatusPalette.needsYou
        case .inProgress: StatusPalette.working
        case .canWait, .waiting: StatusPalette.backgroundWaiting
        case .pendingReview, .done: StatusPalette.unread
        case .todo, .someday, .cancelled, .unknown: StatusPalette.idle
        }
    }

    static func boardSectionSymbol(_ key: TodoBoardSectionKey) -> String {
        switch key {
        case .needsYou: Theme.Icon.needsYou
        case .inProgress: Theme.Icon.working
        case .canWait, .waiting: Theme.Icon.time
        case .pendingReview: Theme.Icon.supervised
        case .todo: Theme.Icon.todo
        case .someday: Theme.Icon.someday
        case .done: Theme.Icon.successFilled
        case .cancelled: Theme.Icon.end
        case .unknown: Theme.Icon.dot
        }
    }

    static func filterTitle(_ filter: CoreTaskFilter) -> String {
        switch filter {
        case .active: String(localized: "Active [Tasks Kernel]")
        case .needsYou: String(localized: "Needs You [Tasks Kernel]")
        case .closed: String(localized: "Closed [Tasks Kernel]")
        case .all: String(localized: "All [Tasks Kernel]")
        }
    }

    /// What a waiting task waits for, in words (#26743, the web's `taskWaitWords`): the task blocking it when the hub
    /// names one ("Blocked by Organize the test data", "… and 2 more"), else the hub's own reason, else the words for
    /// the kind of wait.
    static func waitSummary(_ wait: CoreTaskWait?) -> String? {
        guard let wait else { return nil }
        let titles = (wait.blockedBy ?? []).map { $0.title.trimmingCharacters(in: .whitespacesAndNewlines) }.filter { !$0.isEmpty }
        if let first = titles.first {
            return titles.count == 1
                ? String(localized: "Blocked by \(first) [Tasks Kernel]")
                : String(localized: "Blocked by \(first) and \(titles.count - 1) more [Tasks Kernel]")
        }
        if let reason = wait.reason?.rawValue.trimmingCharacters(in: .whitespacesAndNewlines), !reason.isEmpty {
            return reason
        }
        return waitKindTitle(wait.kind)
    }

    static func waitKindTitle(_ kind: TaskWaitKind) -> String {
        switch kind {
        case .user: String(localized: "Waiting for you [Tasks Kernel]")
        case .external: String(localized: "Waiting on external event [Tasks Kernel]")
        case .dependency: String(localized: "Waiting on a prerequisite [Tasks Kernel]")
        case .date: String(localized: "Scheduled [Tasks Kernel]")
        case .agent: String(localized: "Waiting on agent [Tasks Kernel]")
        case .usageLimit: String(localized: "Waiting on usage limit [Tasks Kernel]")
        case .parked: String(localized: "Parked [Tasks Kernel]")
        case .unknown: String(localized: "Waiting [Tasks Kernel]")
        }
    }

    static func timelineTitle(_ kind: CoreTaskTimeline.Kind) -> String {
        switch kind {
        case .created: String(localized: "Created [Tasks Kernel]")
        case .started: String(localized: "Started [Tasks Kernel]")
        case .delivered: String(localized: "Delivered [Tasks Kernel]")
        case .closed: String(localized: "Closed [Tasks Kernel]")
        case .cancelled: String(localized: "Cancelled [Tasks Kernel]")
        case .reopened: String(localized: "Reopened [Tasks Kernel]")
        case .unknown(let raw): raw
        }
    }

    static func timelineSymbol(_ kind: CoreTaskTimeline.Kind) -> String {
        switch kind {
        case .created: Theme.Icon.add
        case .started: Theme.Icon.working
        case .delivered: Theme.Icon.concluded
        case .closed: Theme.Icon.successFilled
        case .cancelled: Theme.Icon.end
        case .reopened: Theme.Icon.restoreShelved
        case .unknown: Theme.Icon.info
        }
    }

    static func criterionTitle(_ state: String) -> String {
        switch state {
        case "met": String(localized: "Met [Tasks Kernel]")
        case "not_met": String(localized: "Not Met [Tasks Kernel]")
        case "dropped": String(localized: "Dropped [Tasks Kernel]")
        default: String(localized: "Pending [Tasks Kernel]")
        }
    }

    static func criterionSymbol(_ state: String) -> String {
        switch state {
        case "met": Theme.Icon.successFilled
        case "not_met": Theme.Icon.unmet
        case "dropped": Theme.Icon.notChecked
        default: Theme.Icon.time
        }
    }

    static func personalDueBadge(_ item: PersonalTodoItem) -> String? {
        if let dueAt = item.dueAt {
            return shortDateTime(dueAt)
        }
        if let dueDate = item.dueDate, !dueDate.isEmpty {
            if let date = parseCivilDate(dueDate) {
                return shortDate(date)
            }
            return dueDate
        }
        return nil
    }

    static func isPersonalDone(_ item: PersonalTodoItem) -> Bool {
        item.doneAt != nil
    }

    static func isPersonalSomeday(_ item: PersonalTodoItem, now: Date = .now) -> Bool {
        guard let until = item.somedayUntil else { return false }
        return until > now
    }

    static func filteredPersonalItems(
        _ items: [PersonalTodoItem],
        filter: PersonalTodoFilter,
        now: Date = .now
    ) -> [PersonalTodoItem] {
        items.filter { item in
            switch filter {
            case .done:
                isPersonalDone(item)
            case .someday:
                !isPersonalDone(item) && isPersonalSomeday(item, now: now)
            case .active:
                !isPersonalDone(item) && !isPersonalSomeday(item, now: now)
            }
        }
    }

    /// One of Personal To-dos' due sections (#24893): a bucket of the module's, the rows of it the page shows in the
    /// module's order, and the number its title shows.
    struct PersonalDueSection: Identifiable {
        let key: TodoBoardDueKey
        let items: [PersonalTodoItem]
        let count: Int
        var id: String { key.rawValue }
    }

    /// The module's due buckets joined to the rows the page shows (`shown`), as the To-dos page joins the board's
    /// (`TodoDueGroups.sections`): in the module's order, an item not shown or already drawn skipped, a bucket this
    /// build does not know and one with no rows left out. Its number is the module's count, or the rows shown while a
    /// search narrows the list. No bucketing or ordering of its own.
    static func personalDueSections(_ due: TodoBoardDue, shown: [PersonalTodoItem], narrowed: Bool) -> [PersonalDueSection] {
        let byID = Dictionary(shown.map { ($0.id.rawValue, $0) }, uniquingKeysWith: { first, _ in first })
        var drawn: Set<String> = []
        return due.groups.compactMap { group -> PersonalDueSection? in
            guard TodoBoardDueKey.all.contains(group.key) else { return nil }
            let items = group.todoIds.compactMap { id -> PersonalTodoItem? in
                guard let item = byID[id.rawValue], drawn.insert(id.rawValue).inserted else { return nil }
                return item
            }
            guard !items.isEmpty else { return nil }
            return PersonalDueSection(key: group.key, items: items, count: narrowed ? items.count : group.totalCount)
        }
    }

    /// The `due.next_boundary` instant to schedule a list reload for: forwarded independently of whether
    /// `personalDueSections` rendered any rows, so an all-Someday Active list still reloads when a snoozed item
    /// wakes up.
    static func personalDueBoundary(_ due: TodoBoardDue?) -> String? {
        due?.nextBoundary
    }

    /// A day as this device keeps a page's calendar position (#24893): "yyyy-MM-dd" in `calendar`, nil for none or
    /// one it cannot read. Noon, so a daylight-saving midnight never moves it a day.
    static func storedDay(_ text: String, calendar: Calendar = .current) -> Date? {
        let parts = text.split(separator: "-").compactMap { Int($0) }
        guard parts.count == 3, let day = calendar.date(from: DateComponents(year: parts[0], month: parts[1], day: parts[2], hour: 12)),
              calendar.component(.day, from: day) == parts[2] else { return nil }
        return day
    }

    static func storedDay(_ date: Date, calendar: Calendar = .current) -> String {
        let c = calendar.dateComponents([.year, .month, .day], from: date)
        return String(format: "%04d-%02d-%02d", c.year ?? 0, c.month ?? 0, c.day ?? 0)
    }

    /// The Tasks page's filter as this device last left it (#24893), Active when none is kept or it cannot be read.
    static let taskFilterKey = "tasks.filter"
    static var rememberedTaskFilter: CoreTaskFilter {
        UserDefaults.standard.string(forKey: taskFilterKey).flatMap(CoreTaskFilter.init(rawValue:)) ?? .active
    }

    static func rememberTaskFilter(_ filter: CoreTaskFilter) {
        UserDefaults.standard.set(filter.rawValue, forKey: taskFilterKey)
    }

    /// Personal To-dos' search (#24893, the web's `matchesPersonalSearch`): `words` (`TodoSearch.words`, "" for no
    /// search) in the title, the notes, the section or a checklist step, compared as the To-dos page's search compares
    /// (`localizedStandardContains`: case and width ignored).
    static func personalItem(_ item: PersonalTodoItem, matches words: String) -> Bool {
        guard !words.isEmpty else { return true }
        return item.title.localizedStandardContains(words)
            || item.notes?.localizedStandardContains(words) == true
            || item.section?.localizedStandardContains(words) == true
            || item.checklist?.contains { $0.title.localizedStandardContains(words) } == true
    }

    static func personalCounts(_ items: [PersonalTodoItem], now: Date = .now) -> (active: Int, someday: Int, done: Int) {
        var active = 0
        var someday = 0
        var done = 0
        for item in items {
            if isPersonalDone(item) {
                done += 1
            } else if isPersonalSomeday(item, now: now) {
                someday += 1
            } else {
                active += 1
            }
        }
        return (active, someday, done)
    }

    /// Plain-language error copy for everyday users (Super Rule 4 & 5).
    static func errorMessage(_ error: any Error) -> String {
        if let taskError = error as? TaskRequestError {
            switch taskError {
            case .revisionConflict:
                return String(localized: "This task changed elsewhere. Refresh before saving again. [Tasks Kernel]")
            case .revisionUnavailable:
                return String(localized: "Couldn't verify the latest task version. Refresh and try again. [Tasks Kernel]")
            case .writeInProgress:
                return String(localized: "Another change is still saving. Wait a moment and try again. [Tasks Kernel]")
            case .invalidRevisionScope:
                return String(localized: "This change doesn't match the selected assistant. Refresh and try again. [Tasks Kernel]")
            case .invalidURL, .invalidResponse:
                return String(localized: "Received an unexpected response from the hub. [Tasks Kernel]")
            case .http(let status, let code, let message):
                if status == 404, code == "task_not_found" {
                    return String(localized: "This task is no longer available. [Tasks Kernel]")
                }
                if status == 409, code == "tasks_contracts_unavailable" {
                    return String(localized: "Core Tasks isn't enabled on this assistant. [Tasks Kernel]")
                }
                if status == 409 {
                    if let message, !message.isEmpty { return message }
                    return String(localized: "This item changed elsewhere. Refresh and try again. [Tasks Kernel]")
                }
                if let message, !message.isEmpty { return message }
                return HTTPURLResponse.localizedString(forStatusCode: status)
            }
        }
        if let localized = (error as? LocalizedError)?.errorDescription, !localized.isEmpty {
            return localized
        }
        return error.localizedDescription
    }
}

extension TaskSummary {
    nonisolated var taskAddress: TaskAddress { TaskAddress(self) }
}
#endif
