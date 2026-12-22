import PersonaKit
import SwiftUI
import PersonaWire

// The unified entry's pieces in the assistant's conversation (docs/assistant/unified-entry.md): the plan card, the hand-off card,
// the lines the hub adds (answered, receipt, routed), the dock above the composer, the questions of the tasks' agents,
// and the route chip with its @ list. They read `TasksStore` and `AppModel`, so a card follows its task live.

/// A task's mark: the agent state dot it borrows (needs you breathes), a check once done.
struct TaskMark: View {
    var state: TaskState
    var size: CGFloat = Theme.Size.dotL

    var body: some View {
        if state == .failed {
            ThemedIcon(Theme.Icon.errorFilled)
                .font(Theme.Font.labelStrong)
                .foregroundStyle(Theme.danger)
                .accessibilityLabel("Didn't Start")
        } else if state == .done || state == .unread {
            ThemedIcon(Theme.Icon.successFilled)
                .font(Theme.Font.labelStrong)
                .foregroundStyle(state == .done ? Color.secondary : Theme.positive)
                .accessibilityLabel(state == .done ? StateName.done.text : StateName.unread.text)
        } else {
            StatusDot(state: state.agentState, size: size)
        }
    }
}

extension TaskState {
    var label: String {
        switch self {
        case .needsYou: StateName.needsYou.text
        case .working: StateName.working.text
        case .unread: StateName.unread.text
        case .waiting: StateName.taskWaiting.text
        case .followup: StateName.followUp.text
        case .notStarted: String(localized: "Starting [Task Views d14c3a]")
        case .done: StateName.done.text
        case .failed: String(localized: "Didn't Start")
        }
    }

    /// The color of the task's state label: its agent state's, red when it never started.
    var labelColor: Color { self == .failed ? Theme.danger : agentState.tone.text }
}

// MARK: - Removing a task

/// Remove for a task that does not run, like the Agents page's Close for an agent: a task whose agents ran asks first (their
/// chats stay on the Agents page), one whose agent never started goes at once.
struct TaskRemoval: ViewModifier {
    @Binding var pending: TodoItem?

    func body(content: Content) -> some View {
        content.accessibleConfirmationDialog(pending.map { String(localized: "Remove “\($0.title)”?") } ?? "",
                                   isPresented: Binding(get: { pending != nil }, set: { if !$0 { pending = nil } }),
                                   titleVisibility: .visible, hasCancel: true, presenting: pending) { todo in
            Button("Remove [Task Sheets 6135d4]", role: .destructive) { Task { await TasksStore.shared.remove(todo) } }
            Button("Cancel", role: .cancel) {}
        } message: { todo in
            if todo.agents.isEmpty {
                Text("The task is removed from this chat.")
            } else {
                Text("The task is removed from this chat. Its agent and chat history stay on the Agents tab.")
            }
        }
    }
}

extension View {
    func confirmTaskRemoval(_ pending: Binding<TodoItem?>) -> some View { modifier(TaskRemoval(pending: pending)) }
}

extension TasksStore {
    /// Asks before removing a task, even when none of its agents ran.
    func askRemove(_ todo: TodoItem, pending: Binding<TodoItem?>) {
        pending.wrappedValue = todo
    }
}

/// The Remove Task of a task's menus (long press on its card, line or pill), when nothing of it runs.
struct TaskRemoveMenuItem: View {
    var todo: TodoItem
    var state: TaskState
    var pending: Binding<TodoItem?>

    var body: some View {
        if state.isRemovable {
            Button(role: .destructive) { TasksStore.shared.askRemove(todo, pending: pending) } label: {
                Label("Remove Task", systemImage: Theme.Icon.delete)
            }
        }
    }
}

/// "12 min", "1 h 5 min" since a date.
enum TaskClock {
    /// How often a running step's time is drawn again: it shows minutes.
    static let tick: TimeInterval = 30

    static func since(_ date: Date?, now: Date = .now) -> String? {
        guard let date, date.isMeaningful else { return nil }
        let m = max(0, Int(now.timeIntervalSince(date) / 60))
        if m < 1 { return String(localized: "Just started") }
        if m < 60 { return String(localized: "\(m) min [Task Views 135d12]") }
        let h = m / 60
        return m % 60 == 0 ? String(localized: "\(h) hr") : String(localized: "\(h) hr \(m % 60) min")
    }
}

/// Where a task runs, as the user names it: the machine's name, the project, the agent.
@MainActor
enum TaskPlace {
    static func machineName(_ id: String) -> String {
        let model = AppModel.shared
        return model.machine(model.hubRef(id))?.name ?? id
    }

    static func line(_ todo: TodoItem, lead: Session?) -> String {
        var parts: [String] = []
        if let a = todo.activeAgents.first ?? todo.agents.first {
            parts.append(machineName(a.machineID))
            if let cwd = a.cwd, !cwd.isEmpty { parts.append((cwd as NSString).lastPathComponent) }
        } else if let planned = todo.planID.flatMap({ TasksStore.shared.plans[$0] })?.tasks.first(where: { $0.todoID == todo.id }) {
            // No agent (yet, or ever): where the plan meant it to run.
            parts.append(machineName(planned.machine))
            if !planned.project.isEmpty { parts.append(planned.project) }
        }
        if let lead { parts.append(lead.agentLabel) }
        return parts.joined(separator: " · ")
    }
}

// MARK: - Plan card

/// What the user picked on an open plan's card, kept where the card's buttons can read it: the card's own, or the tray's
/// when it draws Start, Edit and Don't Start under its list.
@MainActor @Observable final class PlanChoices {
    /// Start These Directly: this kind of task starts without asking from now on.
    var remember = false
    /// Let the scheduled task whose run planned this start this kind by itself from now on (#8045).
    var scheduleGrant = false
    var editing = false
    /// Whether the inline advisory Second Opinion panel is expanded on the open plan card.
    var showSecondOpinion = false
    /// Each task's ultracode as set on the card (#12), by index; the assistant's where it is not.
    var ultra: [Int: Bool] = [:]
    /// Pending edits applied before calling permission-start.
    var edits: [PlanTask]? = nil
    /// Latest permission preview from `POST /api/v1/task-plans/{id}/permission-preview`.
    var preview: PlanPermissionReview? = nil
    var previewKey = ""
    var previewLoading = false
    var previewError = false
    var permissionChanged = false
    var previewAttempt = 0
    /// Rows the owner confirmed on their own (owner_confirmable): index → the preview revision confirmed; a new preview
    /// of the row asks again.
    var ownerConfirmed: [Int: String] = [:]

    /// The rows of `preview` the owner confirmed, still on the revision they saw.
    func confirmedRows(_ preview: PlanPermissionReview?) -> [Int] {
        guard let preview else { return [] }
        return ownerConfirmed.keys.sorted().filter { i in
            preview.permissions.indices.contains(i) && preview.permissions[i].ownerConfirmable == true
                && preview.permissions[i].revision == ownerConfirmed[i]
        }
    }

    /// Starts `plan` with its checked permissions, with the rows the owner confirmed and `also` (one confirmed just now).
    func startChecked(_ plan: TaskPlan, also: [Int] = [], store: TasksStore = .shared) {
        guard let preview else { return }
        let confirm = Array(Set(confirmedRows(preview) + also)).sorted()
        guard preview.readyCount + confirm.count > 0 else { return }
        let blocked = preview.blockedCount - confirm.count
        let displayed = edits ?? plan.tasks
        let startEdits = effectiveEdits(for: plan, blocked: Ultracode.blockedMachines(displayed))
        Task {
            let result = await store.start(plan, edits: startEdits, remember: plan.rememberStart(remember),
                                           scheduleGrant: grantsSchedule(plan), permissions: preview.permissions,
                                           startReadyOnly: blocked > 0, confirmUnverified: confirm)
            if result == .permissionChanged {
                previewFailedChanged()
            } else if result == .started {
                edits = nil
                permissionChanged = false
                remember = false
                scheduleGrant = false
                ownerConfirmed = [:]
            }
        }
    }

    func effectiveEdits(for plan: TaskPlan, blocked: Set<String>) -> [PlanTask]? {
        let choices = Ultracode.choices(plan, card: ultra)
        let base = edits ?? Ultracode.cardEdits(plan, choices: choices, blocked: { blocked.contains($0) })
        guard let edits else { return base }
        return edits.enumerated().map { index, task in
            var copy = task
            if let picked = ultra[index] {
                copy.ultracode = blocked.contains(copy.machine) ? false : picked
            }
            return copy
        }
    }

    func activePreview(for key: String) -> PlanPermissionReview? {
        previewKey == key ? preview : nil
    }

    func refreshPreview(for plan: TaskPlan, key: String, edits: [PlanTask]?, store: TasksStore = .shared) async {
        previewKey = key
        previewLoading = true
        previewError = false
        do {
            let result = try await store.previewPlanPermissions(plan, edits: edits)
            guard !Task.isCancelled, previewKey == key else { return }
            preview = result
            previewLoading = false
        } catch {
            guard !Task.isCancelled, previewKey == key else { return }
            preview = nil
            previewError = true
            previewLoading = false
        }
    }

    func previewFailedChanged() {
        permissionChanged = true
        remember = false
        scheduleGrant = false
        previewAttempt &+= 1
    }
}

/// A covered or skipped task row displayed on a settled plan card.
nonisolated struct PlanSettledCovered: Equatable, Sendable {
    var taskTitle: String
    var todoID: String?
    var todoTitle: String?
    var todoURL: URL?
    var skipped: Bool
    var text: String

    var hasTarget: Bool { todoID != nil || todoURL != nil }
}

/// Settled started-plan classification: separates dispatched tasks, genuine uncovered failures, and calm
/// covered/skipped/superseded tasks (#21809).
nonisolated struct PlanSettledSummary: Equatable, Sendable {
    var dispatchedCount: Int
    var failed: [PlanTask]
    var covered: [PlanSettledCovered]

    var headerText: String {
        if dispatchedCount > 0 {
            return String(localized: "Started \(dispatchedCount) tasks")
        }
        if covered.count == 1 {
            return covered[0].text
        }
        if covered.count > 1 {
            return String(localized: "\(covered.count) covered [Plan Card]")
        }
        return String(localized: "Started \(dispatchedCount) tasks")
    }
}

struct PlanCard: View {
    var plan: TaskPlan
    /// The tray's, when it pins the buttons (`PlanActions`) under its list: the card then leaves them out.
    var choices: PlanChoices? = nil
    var actionsPinned = false
    @State private var own = PlanChoices()
    private var picked: PlanChoices { choices ?? own }
    private var store: TasksStore { .shared }

    /// Classifies a started plan's tasks into dispatched count, genuine uncovered failures, and calm covered or skipped
    /// items.
    nonisolated static func settledSummary(
        plan: TaskPlan,
        todos: [TodoItem],
        views: [String: TodoSummary] = [:],
        now: Date = .now
    ) -> PlanSettledSummary {
        let byID = Dictionary(todos.map { ($0.id, $0) }, uniquingKeysWith: { a, _ in a })
        let needsSupersede = todos.contains(where: \.failedToStart) || views.values.contains(where: \.isSuperseded)
        let targets = needsSupersede ? TodoTriageLogic.supersededFailedStartTargets(todos, now: now, views: views) : [:]

        var dispatchedCount = 0
        var failed: [PlanTask] = []
        var covered: [PlanSettledCovered] = []

        for task in plan.tasks {
            if task.isCoveredOrSkipped {
                let parsed = PlanOverlapNotice.parseTarget(
                    todoID: task.coveredBy?.todoId.rawValue,
                    rawURL: task.coveredBy?.todoUrl ?? ""
                )
                let rawTitle = task.coveredBy?.todoTitle?.trimmingCharacters(in: .whitespacesAndNewlines)
                let lookupTitle = parsed.todoID.flatMap { byID[$0]?.title.trimmingCharacters(in: .whitespacesAndNewlines) }
                let todoTitle = (rawTitle?.isEmpty == false ? rawTitle : nil)
                    ?? (lookupTitle?.isEmpty == false ? lookupTitle : nil)
                let text: String
                if let todoTitle {
                    text = String(localized: "Covered by “\(todoTitle)” [To-dos Line]")
                } else if parsed.todoID != nil || parsed.url != nil {
                    text = String(localized: "Covered by another task [To-dos Line]")
                } else {
                    text = String(localized: "Skipped")
                }
                covered.append(PlanSettledCovered(
                    taskTitle: task.title,
                    todoID: parsed.todoID,
                    todoTitle: todoTitle,
                    todoURL: parsed.url,
                    skipped: task.skipped == true,
                    text: text
                ))
                continue
            }

            dispatchedCount += 1

            let hasError = !(task.error?.trimmingCharacters(in: .whitespacesAndNewlines) ?? "").isEmpty
            if let tid = task.todoID,
               let todo = byID[tid],
               (hasError || todo.failedToStart || views[tid]?.isSuperseded == true),
               let info = TodoTriageLogic.supersededSummary(
                   view: views[tid],
                   superseded: targets[tid] != nil,
                   target: targets[tid],
                   titleOf: { byID[$0]?.title }
               ) {
                covered.append(PlanSettledCovered(
                    taskTitle: task.title,
                    todoID: info.todoID,
                    todoTitle: info.todoTitle,
                    todoURL: nil,
                    skipped: false,
                    text: info.text
                ))
                continue
            }

            if hasError {
                failed.append(task)
            }
        }
        return PlanSettledSummary(dispatchedCount: dispatchedCount, failed: failed, covered: covered)
    }

    var body: some View {
        if plan.isPendingStart {
            open
        } else {
            switch plan.state {
            case .open: open
            case .started:
                let summary = Self.settledSummary(plan: plan, todos: Array(store.todos.values), views: store.views)
                settled(symbol: Theme.Icon.done, text: summary.headerText, failed: summary.failed, covered: summary.covered)
            case .dismissed, .unknown:
                settled(symbol: Theme.Icon.close, text: String(localized: "Not started · \(plan.tasks.count) tasks"), failed: [], covered: [])
            }
        }
    }

    /// The open card, and under it the standing rule the hub suggests for this kind of plan (#5802); without one the
    /// card alone, as before.
    private var open: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            openCard
            RuleSuggestionLine(suggestion: plan.suggestion, card: .plan(id: plan.id, conversation: plan.conversation),
                               group: AppModel.shared.hub?.group ?? "", inset: true)
        }
    }

    private var verifyPermissions: Bool {
        AppModel.shared.hubFeatures.contains(TaskPlan.permissionPreviewFeature)
    }

    private var openCard: some View {
        @Bindable var picked = picked
        let partial = plan.hasDeferredTasks
        let offered = Ultracode.planOffered
        let displayedTasks = picked.edits ?? plan.tasks
        let ultracode = Ultracode.choices(plan, card: picked.ultra)
        let blockedMachines = Ultracode.blockedMachines(displayedTasks)
        let sentEdits = picked.effectiveEdits(for: plan, blocked: blockedMachines)
        let previewEnabled = verifyPermissions && plan.isPendingStart
        let previewKey = previewEnabled
            ? "\(plan.id)|\(plan.state.rawValue)|\(plan.tasks.map { $0.permissionDeferred == true ? "1" : "0" }.joined())|\(sentEdits?.hashValue ?? 0)|\(picked.previewAttempt)"
            : ""
        let activePreview = previewEnabled ? picked.activePreview(for: previewKey) : nil
        let pendingCount = plan.pendingTaskCount
        let heading = partial
            ? (pendingCount == 1
                ? String(localized: "1 task still needs attention [Agent Permissions]")
                : String(localized: "\(pendingCount) tasks still need attention [Agent Permissions]"))
            : (plan.tasks.count > 1 ? String(localized: "Split into \(plan.tasks.count) tasks, started like this") : String(localized: "Start like this"))
        return VStack(alignment: .leading, spacing: Theme.Space.m) {
            Label(heading, systemImage: Theme.Icon.taskPlan)
                .font(Theme.Font.captionStrong)
                .foregroundStyle(.secondary)
            if previewEnabled {
                planPermissionNotice(preview: activePreview, error: picked.previewKey == previewKey && picked.previewError,
                                     changed: picked.permissionChanged) {
                    picked.previewAttempt &+= 1
                }
            }
            ForEach(Array(displayedTasks.enumerated()), id: \.offset) { n, task in
                if n > 0 { Divider() }
                let alreadyStarted = partial && plan.tasks.indices.contains(n)
                    && plan.tasks[n].permissionDeferred != true && !plan.tasks[n].isCoveredOrSkipped
                if alreadyStarted {
                    HStack(spacing: Theme.Space.s) {
                        ThemedIcon(Theme.Icon.done)
                            .font(Theme.Font.labelStrong)
                            .foregroundStyle(.secondary)
                        Text(task.title)
                            .font(Theme.Font.secondary)
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                        Spacer(minLength: 0)
                        Text((task.error?.isEmpty == false)
                             ? String(localized: "Failed to start [Agent Permissions]")
                             : String(localized: "Submitted [Agent Permissions]"))
                            .font(Theme.Font.label)
                            .foregroundStyle((task.error?.isEmpty == false) ? Theme.danger : .secondary)
                    }
                    .accessibilityIdentifier("plan.task.started.\(n)")
                } else {
                    let preview = activePreview.flatMap { $0.permissions.indices.contains(n) ? $0.permissions[n] : nil }
                    PlanTaskRow(number: n + 1, task: task, numbered: displayedTasks.count > 1,
                                permission: preview,
                                ultra: offered ? .init(on: ultracode.indices.contains(n) ? ultracode[n] : (task.ultracode == true),
                                                       blocked: Ultracode.blocked(machine: task.machine)) : nil,
                                onUltra: { picked.ultra[n] = $0 },
                                ownerConfirm: preview?.reason == "unverified" && preview?.ownerConfirmable == true ? .init(
                                    confirmed: picked.confirmedRows(activePreview).contains(n),
                                    // the plan's only task: the owner's confirmation starts it at once
                                    confirm: {
                                        if displayedTasks.count == 1 { picked.startChecked(plan, also: [n]) }
                                        else if let revision = preview?.revision { picked.ownerConfirmed[n] = revision }
                                    },
                                    cancel: { picked.ownerConfirmed[n] = nil }) : nil)
                }
            }
            .disabled(store.busyPlans.contains(plan.id))
            if plan.startRememberOffered {
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Button {
                        withAnimation(Theme.Motion.state) { picked.remember.toggle() }
                    } label: {
                        Label("Start These Directly", systemImage: picked.remember ? Theme.Icon.successFilled : Theme.Icon.unchecked)
                            .font(Theme.Font.caption)
                            .foregroundStyle(picked.remember ? Theme.accent : .secondary)
                            .lineLimit(1)
                            .contentShape(.rect)
                    }
                    .buttonStyle(.plain)
                    Text("Skips this confirmation card next time (tool permission unchanged). [Agent Permissions]")
                        .font(Theme.Font.label)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
            if let title = grantTitle { PlanScheduleGrant(title: title, choices: picked) }
            if let overlap = store.planOverlaps[plan.id] {
                NoticeBanner(text: overlap.message, tone: .danger, lineLimit: nil) {
                    if overlap.hasTarget {
                        Button(String(localized: "Open Task")) { store.openPlanOverlap(overlap) }
                            .foregroundStyle(Theme.accent)
                            .accessibilityIdentifier("plan.overlap.open")
                    }
                }
                .accessibilityIdentifier("plan.overlap")
            }
            planSecondOpinion
            if !actionsPinned { PlanActions(plan: plan, choices: picked) }
        }
        .card(padding: Theme.Space.l)
        .task(id: previewKey) {
            guard previewEnabled, !previewKey.isEmpty else { return }
            await picked.refreshPreview(for: plan, key: previewKey, edits: sentEdits, store: store)
        }
        .sheet(isPresented: $picked.editing) {
            PlanEditSheet(plan: plan, initialTasks: picked.edits, ultracode: Ultracode.choices(plan, card: picked.ultra),
                          applyOnly: previewEnabled) { edits in
                picked.editing = false
                if previewEnabled {
                    picked.edits = edits
                    picked.permissionChanged = false
                    picked.previewAttempt &+= 1
                } else {
                    let blocked = Ultracode.blockedMachines(edits)
                    let sent = Ultracode.editsToSend(plan, edits: edits, blocked: { blocked.contains($0) })
                    Task { await store.start(plan, edits: sent, remember: plan.rememberStart(picked.remember), scheduleGrant: picked.grantsSchedule(plan)) }
                }
            }
        }
    }

    @ViewBuilder private func planPermissionNotice(preview: PlanPermissionReview?, error: Bool, changed: Bool,
                                                   retry: @escaping () -> Void) -> some View {
        if error {
            NoticeBanner(text: String(localized: "Couldn’t check launch permissions. [Agent Permissions]"),
                         tone: .caution, lineLimit: nil) {
                Button(String(localized: "Check again [Agent Permissions]"), action: retry)
                    .foregroundStyle(Theme.accent)
                    .lineLimit(1)
                    .accessibilityIdentifier("plan.permission.retry")
            }
            .accessibilityIdentifier("plan.permission.error")
        } else if changed || (preview?.blockedCount ?? 0) > 0 {
            let ready = preview?.readyCount ?? 0
            let blocked = preview?.blockedCount ?? 0
            let text: String = {
                var lines: [String] = []
                if changed {
                    lines.append(String(localized: "Launch permissions changed. Review them before you start. [Agent Permissions]"))
                }
                if blocked > 0 {
                    lines.append(String(localized: "\(ready) ready to start · \(blocked) need attention [Agent Permissions]"))
                    lines.append(String(localized: "Tasks that need attention will stay here for you to review. [Agent Permissions]"))
                }
                return lines.joined(separator: "\n")
            }()
            NoticeBanner(text: text, tone: .caution, lineLimit: nil)
                .accessibilityIdentifier("plan.permission.summary")
        }
    }

    @ViewBuilder private var planSecondOpinion: some View {
        let group = AppModel.shared.hub?.group ?? ""
        if AppModel.shared.features(group).contains(CrossModelReviewWire.secondOpinionFeature) {
            if picked.showSecondOpinion {
                SecondOpinionPanel(
                    target: .plan(plan: plan, draftTasks: nil),
                    group: group,
                    manager: AppModel.shared.feedManager(of: plan.conversation, group: group),
                    autoRun: true
                ) {
                    withAnimation(Theme.Motion.standard) { picked.showSecondOpinion = false }
                }
            } else {
                Button {
                    Haptics.tap()
                    withAnimation(Theme.Motion.standard) { picked.showSecondOpinion = true }
                } label: {
                    Label("Second opinion", systemImage: Theme.Icon.reviewChanges)
                        .font(Theme.Font.captionStrong)
                        .foregroundStyle(Theme.accent)
                }
                .buttonStyle(.plain)
                .disabled(store.busyPlans.contains(plan.id))
                .accessibilityIdentifier("plan.second-opinion.trigger")
            }
        }
    }

    /// The name under which the card offers "Let … Start These by Itself" (#8045), nil where it offers nothing.
    private var grantTitle: String? {
        #if DEBUG
        if StartGrantSample.on, plan.tasks.contains(where: { !$0.isReadOnly }) { return plan.grantableSchedule?.title ?? StartGrantSample.title }
        #endif
        return plan.grantableSchedule?.title
    }

    private func settled(symbol: String, text: String, failed: [PlanTask], covered: [PlanSettledCovered]) -> some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            Label(text, systemImage: symbol)
                .font(Theme.Font.secondary)
                .foregroundStyle(.secondary)
                .lineLimit(1)
            ForEach(Array(failed.enumerated()), id: \.offset) { _, t in
                // No reason from the hub says so, as the task's status line does, rather than ending on the colon (#4138).
                let reason = t.error?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
                Label("“\(t.title)” didn't start: \(reason.isEmpty ? String(localized: "unknown reason") : reason)", systemImage: Theme.Icon.error)
                    .font(Theme.Font.caption)
                    .foregroundStyle(Theme.danger)
                    .lineLimit(2)
            }
            ForEach(Array(covered.enumerated()), id: \.offset) { index, item in
                HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                    Text(verbatim: "\(item.taskTitle) · \(item.text)")
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .lineLimit(2)
                    if item.hasTarget {
                        Button(String(localized: "View Task [To-dos Superseded]")) {
                            store.openCoveringTodo(id: item.todoID, url: item.todoURL)
                        }
                        .font(Theme.Font.captionStrong)
                        .foregroundStyle(Theme.accent)
                        .buttonStyle(.plain)
                        .accessibilityIdentifier("plan.covered.open.\(index)")
                    }
                }
                .accessibilityIdentifier("plan.covered.\(index)")
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}

#if DEBUG
/// `-showStartGrantSample YES` (#8045, screenshots against a mock hub that has no start grants): every open plan with a
/// task that changes files offers the schedule's option, and a scheduled task's editor lists two kinds.
enum StartGrantSample {
    static let on = UserDefaults.standard.bool(forKey: "showStartGrantSample")
    static let title = Locale.current.language.languageCode?.identifier == "zh" ? "周报" : "Weekly report" // i18n-ignore
    static let kinds = ["macbook|/Users/me/code/weather|edit", "studio|/Users/me/notes|read"]
}
#endif

extension PlanChoices {
    /// Whether Start lets the plan's scheduled task start this kind by itself: ticked, and offered on this plan.
    func grantsSchedule(_ plan: TaskPlan) -> Bool { scheduleGrant && plan.grantableSchedule != nil }
}

/// "Let “…” Start These by Itself" under Start These Directly (#8045), on a plan a scheduled task's own run made: drawn
/// as that one, with what it covers under it.
struct PlanScheduleGrant: View {
    var title: String
    var choices: PlanChoices

    var body: some View {
        let name = title.isEmpty ? String(localized: "This Scheduled Task") : title
        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
            Button {
                withAnimation(Theme.Motion.state) { choices.scheduleGrant.toggle() }
            } label: {
                Label {
                    Text("Let “\(name)” Start These by Itself").buttonLabelLine()
                } icon: {
                    // the same mark as Start These Directly's, so the two read as one group
                    ThemedIcon(choices.scheduleGrant ? Theme.Icon.successFilled : Theme.Icon.unchecked)
                }
                .font(Theme.Font.caption)
                .foregroundStyle(choices.scheduleGrant ? Theme.accent : .secondary)
                .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .accessibilityAddTraits(choices.scheduleGrant ? .isSelected : [])
            Text("Only in this scheduled task's own runs, never after it read mail, Inbox or web pages. You can remove this on its page.")
                .font(Theme.Font.label)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
        }
    }
}

/// Start, Edit and Don't Start under an open plan: Start has the width, in one row when the three fit, else on its own
/// line over the other two (docs/design/task-cards.md §3.1). On the card, or pinned under the tray's list so a tall card
/// never scrolls them away.
struct PlanActions: View {
    var plan: TaskPlan
    var choices: PlanChoices
    private var store: TasksStore { .shared }

    var body: some View {
        ViewThatFits(in: .horizontal) {
            HStack(spacing: Theme.Space.s) { start.frame(maxWidth: .infinity); edit; dismiss }
            VStack(spacing: Theme.Space.s) {
                start.frame(maxWidth: .infinity)
                HStack(spacing: Theme.Space.s) { edit.frame(maxWidth: .infinity); dismiss.frame(maxWidth: .infinity) }
            }
        }
        .disabled(store.busyPlans.contains(plan.id))
    }

    private var verifyPermissions: Bool {
        AppModel.shared.hubFeatures.contains(TaskPlan.permissionPreviewFeature)
    }

    private var start: some View {
        let preview = verifyPermissions ? choices.preview : nil
        let loading = verifyPermissions && choices.previewLoading
        let confirmed = choices.confirmedRows(preview).count // rows the owner confirmed count as ready
        let ready = (preview?.readyCount ?? 0) + confirmed
        let blocked = (preview?.blockedCount ?? 0) - confirmed
        let label: String = {
            if loading { return String(localized: "Checking permissions… [Agent Permissions]") }
            if verifyPermissions, blocked > 0, ready > 0 {
                return ready == 1
                    ? String(localized: "Start 1 ready task [Agent Permissions]")
                    : String(localized: "Start \(ready) ready tasks [Agent Permissions]")
            }
            if plan.hasDeferredTasks {
                return plan.pendingTaskCount == 1
                    ? String(localized: "Start")
                    : String(localized: "Start \(plan.pendingTaskCount) Tasks")
            }
            return plan.tasks.count > 1 ? String(localized: "Start \(plan.tasks.count) Tasks") : String(localized: "Start")
        }()
        let startDisabled = verifyPermissions && (loading || preview == nil || ready == 0)
        return Button {
            let displayed = choices.edits ?? plan.tasks
            let blockedMachines = Ultracode.blockedMachines(displayed)
            let edits = choices.effectiveEdits(for: plan, blocked: blockedMachines)
            if verifyPermissions {
                choices.startChecked(plan)
            } else {
                Task { await store.start(plan, edits: edits, remember: plan.rememberStart(choices.remember), scheduleGrant: choices.grantsSchedule(plan)) }
            }
        } label: {
            Text(label)
                .lineLimit(1).fixedSize(horizontal: true, vertical: false)
                .frame(maxWidth: .infinity)
        }
        .themedButton(prominent: true)
        .disabled(startDisabled)
        .accessibilityIdentifier("plan.start")
    }

    private var edit: some View {
        Button { choices.editing = true } label: { Text("Edit [Task Views 928324]").lineLimit(1).fixedSize(horizontal: true, vertical: false) }
            .themedButton()
    }

    private var dismiss: some View {
        Button {
            Task { await store.dismiss(plan) }
        } label: { Text("Don't Start").lineLimit(1).fixedSize(horizontal: true, vertical: false) }
            .themedButton()
    }
}

/// One task of an open plan: its title, where it would run (each a chip), and why there.
struct PlanTaskRow: View {
    struct Ultra { var on: Bool; var blocked: String? }

    var number: Int
    var task: PlanTask
    var numbered: Bool
    /// Server-verified permission preview for this task when `permissions.task-plan-preview` is enabled.
    var permission: TaskPermissionPreview? = nil
    /// The task's ultracode on the card (#12): nil where the hub has none, and the row is drawn as before.
    var ultra: Ultra? = nil
    var onUltra: (Bool) -> Void = { _ in }
    /// The owner's own confirmation of this row when its permission is unverified (owner_confirmable): confirm starts it,
    /// or in a plan of several marks it for Start; cancel takes a mark back. nil: the row is drawn as before.
    struct OwnerConfirm { var confirmed: Bool; var confirm: () -> Void; var cancel: () -> Void }
    var ownerConfirm: OwnerConfirm? = nil

    private var machineDisplay: String {
        TaskPlace.machineName(permission?.machine.isEmpty == false ? (permission?.machine ?? task.machine) : task.machine)
    }

    var body: some View {
        let machineName = machineDisplay
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                if numbered {
                    Text("\(number)")
                        .font(Theme.Font.labelHeavy)
                        .foregroundStyle(Theme.accent)
                        .scaledFrame(width: Theme.Size.badge, height: Theme.Size.badge)
                        .background(Theme.accent.opacity(0.14), in: .circle)
                }
                Text(task.title).font(Theme.Font.bodyStrong)
            }
            FlowLayoutRow(spacing: Theme.Space.xs) {
                Chip(text: machineName, symbol: Theme.Icon.laptop)
                Chip(text: task.project, symbol: Theme.Icon.folder)
                if let role = permission?.role, !role.isEmpty {
                    Chip(text: role, symbol: Theme.Icon.agents, look: .outline)
                }
                Chip(text: modelLabel, symbol: Theme.Icon.cpu)
                if task.isReadOnly {
                    Chip(text: String(localized: "Read-only"), symbol: Theme.Icon.view, look: .tint(Theme.accent))
                } else if let preview = permission, preview.reason == nil {
                    if !preview.effective.isEmpty {
                        Chip(text: Self.permissionLabel(preview.effective),
                             look: preview.effective == "bypassPermissions" ? .tint(Theme.danger) : .neutral)
                    } else if task.nativePermission?.isEmpty == false {
                        Chip(text: String(localized: "Managed by the Agent [Agent Permissions]"))
                    }
                } else if let p = task.permission, !p.isEmpty {
                    Chip(text: Self.permissionLabel(p))
                }
                if let ultra {
                    UltracodeChip(on: ultra.on, blocked: ultra.blocked, change: onUltra)
                }
            }
            if let summary = task.rolePipeline?.summaryText, !summary.isEmpty {
                Text(summary)
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                    .accessibilityIdentifier("plan.task.pipeline.summary")
            }
            if let preview = permission {
                if let ownerConfirm, preview.reason == "unverified", preview.ownerConfirmable == true, !preview.requested.isEmpty {
                    ownerConfirmView(ownerConfirm, mode: AgentPermissionCopy.modeTitle(preview.requested), machine: machineName)
                } else if preview.reason == "unverified" {
                    let copy = Self.unverifiedText(preview, machine: machineName)
                    VStack(alignment: .leading, spacing: Theme.Space.xs) {
                        Label(copy.why, systemImage: Theme.Icon.info)
                            .font(Theme.Font.caption)
                            .foregroundStyle(Theme.cautionText)
                            .fixedSize(horizontal: false, vertical: true)
                            .accessibilityIdentifier("plan.task.permission.blocked")
                        Text(copy.next)
                            .font(Theme.Font.caption)
                            .foregroundStyle(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                            .accessibilityIdentifier("plan.task.permission.next")
                    }
                } else if let reason = preview.reason, !reason.isEmpty {
                    let message = Self.blockedReasonText(reason: reason, requested: preview.requested, machine: machineName)
                    Label(message, systemImage: Theme.Icon.info)
                        .font(Theme.Font.caption)
                        .foregroundStyle(Theme.cautionText)
                        .fixedSize(horizontal: false, vertical: true)
                        .accessibilityIdentifier("plan.task.permission.blocked")
                } else {
                    let source = AgentPermissionCopy.sourceText(preview.source)
                    if !source.isEmpty {
                        Text(source)
                            .font(Theme.Font.label)
                            .foregroundStyle(.secondary)
                    }
                }
            }
            // Asked for on a computer that can't: it starts without.
            if let ultra, ultra.on, let reason = ultra.blocked {
                Text("Starts without ultracode: \(reason)")
                    .font(Theme.Font.caption)
                    .foregroundStyle(Theme.cautionText)
            }
            if let why = task.why, !why.isEmpty {
                Text(why).font(Theme.Font.caption).foregroundStyle(.secondary)
            }
            // what the task will be held to, shown before Start confirms it
            if let brief = task.brief { PlanBriefView(brief: brief, title: task.title) }
        }
    }

    @ViewBuilder
    private func ownerConfirmView(_ owner: OwnerConfirm, mode: String, machine: String) -> some View {
        if owner.confirmed {
            HStack(spacing: Theme.Space.s) {
                Label(String(localized: "Confirmed: starts with \(mode) [Agent Permissions]"), systemImage: Theme.Icon.success)
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
                Button(String(localized: "Undo"), action: owner.cancel)
                    .font(Theme.Font.caption)
                    .accessibilityIdentifier("plan.task.permission.confirm.undo")
            }
        } else {
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                Label(String(localized: "Couldn’t verify the requested permissions on \(machine). [Agent Permissions]"), systemImage: Theme.Icon.info)
                    .font(Theme.Font.caption)
                    .foregroundStyle(Theme.cautionText)
                    .fixedSize(horizontal: false, vertical: true)
                    .accessibilityIdentifier("plan.task.permission.blocked")
                Text("Persona can’t confirm which Agent will run on this computer. If you confirm, it starts with the selected permission. [Agent Permissions]")
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
                Button(action: owner.confirm) {
                    Text(String(localized: "I confirm — start with \(mode) [Agent Permissions]")).lineLimit(1)
                }
                .themedButton()
                .accessibilityIdentifier("plan.task.permission.confirm")
            }
        }
    }

    /// Why an unverified row can't start and what the owner can do, by the hub's unverified_cause (a hub from before it
    /// sends none: the generic sentence); `edit` is the card's Edit button.
    private static func unverifiedText(_ preview: TaskPermissionPreview, machine: String) -> (why: String, next: String) {
        let edit = String(localized: "Edit [Task Views 928324]")
        let pickComputer = String(localized: "Tap “\(edit)” to pick a computer, or tell Persona what to change. [Agent Permissions]")
        switch preview.unverifiedCause {
        case "agent_unknown":
            let launcher = preview.launcher
            return (launcher.isEmpty
                    ? String(localized: "Persona can’t tell which Agent this task’s launcher runs, so it can’t check this permission for you. [Agent Permissions]")
                    : String(localized: "Persona can’t tell which Agent the launcher “\(launcher)” runs, so it can’t check this permission for you. [Agent Permissions]"),
                    String(localized: "Ask Persona to switch to a launcher it recognizes, such as Claude Code or Codex, or tap “\(edit)” to pick another computer. [Agent Permissions]"))
        case "computer_offline":
            return (String(localized: "\(machine) isn’t connected right now. [Agent Permissions]"),
                    String(localized: "Start it once the computer is back, or tap “\(edit)” to pick another one. [Agent Permissions]"))
        case "target_unresolved":
            return (String(localized: "Persona couldn’t settle ahead of time the computer, folder or launcher this task needs. [Agent Permissions]"), pickComputer)
        default:
            return (String(localized: "Couldn’t verify the requested permissions on \(machine). [Agent Permissions]"), pickComputer)
        }
    }

    private static func blockedReasonText(reason: String, requested: String, machine: String) -> String {
        switch reason {
        case "unsupported" where !requested.isEmpty:
            let mode = AgentPermissionCopy.modeTitle(requested)
            return String(localized: "\(machine) doesn’t support \(mode) with this Agent. [Agent Permissions]")
        case "blocked_dependency":
            return String(localized: "Waiting for another task’s launch settings. [Agent Permissions]")
        case "readonly":
            return String(localized: "This task is restricted to reading. [Agent Permissions]")
        default:
            return String(localized: "Couldn’t verify the requested permissions on \(machine). [Agent Permissions]")
        }
    }

    /// An explicit model wins; a tier names its preset with the task's launcher, then the existing launcher/default.
    private var modelLabel: String {
        if let model = task.model, !model.isEmpty { return model }
        let launcher = task.launcher.flatMap { $0.isEmpty ? nil : $0 }
        if let tier = task.tier, !tier.isEmpty {
            let preset = String(localized: "Preset \(tier)")
            return launcher.map { "\($0) · \(preset)" } ?? preset
        }
        return launcher ?? String(localized: "Default Model")
    }

    /// The modes a planned task can start with (web PLAN_PERMISSIONS, Android PlanPermissions); Auto too, which the hub
    /// may settle an unset one to from Claude Code's default mode (#3026).
    static let permissions = ["default", "acceptEdits", "plan", "auto", "bypassPermissions"]

    static func permissionLabel(_ mode: String, fallbackToDefault: Bool = false) -> String {
        switch mode {
        case "acceptEdits": AgentPermissionCopy.modeTitle("acceptEdits")
        case "plan": String(localized: "Plan first")
        case "auto": AgentPermissionCopy.modeTitle("auto")
        case "bypassPermissions": AgentPermissionCopy.modeTitle("bypassPermissions")
        default: fallbackToDefault ? String(localized: "Ask every step") : AgentPermissionCopy.modeTitle("default")
        }
    }
}

/// Edit: the plan's fields the user can change before it starts.
struct PlanEditSheet: View {
    var plan: TaskPlan
    var initialTasks: [PlanTask]? = nil
    /// Each task's ultracode as the card shows it (#12): where Edit starts.
    var ultracode: [Bool] = []
    /// When true, saves edits back to the card so permission preview re-runs before launching.
    var applyOnly = false
    var start: ([PlanTask]) -> Void
    @State private var tasks: [PlanTask] = []
    /// What the sheet opened with: anything else is unsaved.
    @State private var opened: [PlanTask] = []
    @State private var showSecondOpinion = false
    @Environment(\.dismiss) private var dismiss

    var body: some View {
        NavigationStack {
            Form {
                ForEach(tasks.indices, id: \.self) { i in
                    Section(tasks.count > 1 ? String(localized: "Task \(i + 1)") : String(localized: "Tasks")) {
                        TextField(String(localized: "Title"), text: $tasks[i].title)
                        Picker("Computers", selection: $tasks[i].machine) {
                            ForEach(AppModel.shared.hubMachines, id: \.id) { m in Text(m.name).tag(m.id) }
                            if !AppModel.shared.hubMachines.contains(where: { $0.id == tasks[i].machine }) {
                                Text(tasks[i].machine).tag(tasks[i].machine)
                            }
                        }
                        TextField(String(localized: "Folder [Task Views 52daa7]"), text: $tasks[i].cwd)
                            .font(Theme.Font.code)
                            .textInputAutocapitalization(.never)
                            .autocorrectionDisabled()
                        TextField(String(localized: "Model (blank for default)"), text: Binding(get: { tasks[i].model ?? "" }, set: { tasks[i].model = $0 }))
                            .textInputAutocapitalization(.never)
                            .autocorrectionDisabled()
                        Picker("Permissions", selection: Binding(get: { tasks[i].permission ?? "default" }, set: { tasks[i].permission = $0 })) {
                            ForEach(PlanTaskRow.permissions, id: \.self) { Text(PlanTaskRow.permissionLabel($0)).tag($0) }
                        }
                        if Ultracode.planOffered {
                            PlanUltracodeRow(on: Binding(get: { tasks[i].ultracode == true }, set: { tasks[i].ultracode = $0 }),
                                             blocked: Ultracode.blocked(machine: tasks[i].machine))
                        }
                    }
                    Section("Message for the Agent") {
                        TextField(String(localized: "First Message"), text: $tasks[i].prompt, axis: .vertical).lineLimit(3...8)
                    }
                }
                editSecondOpinionSection
            }
            .navigationTitle("Edit [Task Views 928324]")
            .navigationBarTitleDisplayMode(.inline)
            .sheetCancel(unsaved: !tasks.isEmpty && tasks != opened) { dismiss() }
            .toolbar {
                ToolbarItem(placement: .confirmationAction) {
                    Button(applyOnly ? String(localized: "Apply changes [Agent Permissions]") : String(localized: "Start")) { start(tasks) }.bold()
                }
            }
        }
        .onAppear {
            guard tasks.isEmpty else { return }
            tasks = initialTasks ?? Ultracode.editsOf(plan, choices: ultracode)
            opened = tasks
        }
    }

    @ViewBuilder private var editSecondOpinionSection: some View {
        let group = AppModel.shared.hub?.group ?? ""
        if AppModel.shared.features(group).contains(CrossModelReviewWire.secondOpinionFeature), !tasks.isEmpty {
            Section {
                if showSecondOpinion {
                    SecondOpinionPanel(
                        target: .plan(plan: plan, draftTasks: tasks),
                        group: group,
                        manager: AppModel.shared.feedManager(of: plan.conversation, group: group),
                        autoRun: true
                    ) {
                        withAnimation(Theme.Motion.standard) { showSecondOpinion = false }
                    }
                } else {
                    Button {
                        Haptics.tap()
                        withAnimation(Theme.Motion.standard) { showSecondOpinion = true }
                    } label: {
                        Label("Second opinion", systemImage: Theme.Icon.reviewChanges)
                    }
                    .accessibilityIdentifier("plan.edit.second-opinion.trigger")
                }
            }
        }
    }
}

// MARK: - The hub's lines

/// One line the hub added to the conversation (docs/protocol/protocol.md「Tasks and the chat feed」).
struct FeedLine: View {
    var item: FeedItem
    var group: String = ""
    @Environment(\.chatLayout) private var layout
    private var store: TasksStore { .shared }

    var body: some View {
        switch item.kind {
        case .plan, .task:
            if let tasks = DispatchedTasks.entries(for: item, plans: store.plans,
                                                  titleOf: { store.todos[$0]?.title }, fallback: String(localized: "Tasks")) {
                let model = AppModel.shared
                let rolesHere = model.collaborationRolesEnabled
                    && model.collaborationRolesEnabled(in: group, manager: model.feedManager(of: item.conversation, group: group))
                DispatchHandoffCards(tasks: tasks, showsRoles: rolesHere && tasks.contains { $0.role != nil },
                                     excludesSpawned: rolesHere)
            } else if let id = item.ref, let plan = store.plans[id] ?? item.plan {
                PlanCard(plan: plan)
            }
        case .today:
            if let body = item.today { TodayCard(item: item, body: body) }
        case .brief:
            // A routine's facts (#2320); a body this build can't read leaves the card out, never the feed around it.
            if let brief = item.brief { BriefCard(brief: brief, group: group, conversation: item.conversation) }
        case .message:
            if let id = item.ref, !store.isLater(item) { MessageCard(item: item, itemID: id) }
        case .inboxSuggestion:
            // A hand-off conversation's write-back (#5932); a body this build can't read leaves the card out.
            if let id = item.ref, let card = item.handoffCard { HandoffCardView(item: item, card: card, itemID: id) }
        case .answered: AnsweredLine(item: item, taskTitle: taskTitle)
        case .receipt, .review, .report:
            // A task's progress is its row in Needs You / In Progress, not a card in the chat (#8237): the chat leaves
            // these out before they get here (`ChatLines.drawnFeed`).
            EmptyView()
        case .routed:
            // Persona's own message to the task's agent is never the user's bubble (#1542). The new conversation layout
            // (#1666): "Persona → @task" folded in Persona's box, the user's own "Me → @task" in the user's box.
            // Hub-relayed answers to decision/conclusion/acceptance cards render as a compact expandable capsule (#19825).
            if item.sentByPersona {
                if layout.on, item.inboxForwardStatus == nil {
                    RoutedExchange(item: item, taskTitle: taskTitle, layout: layout)
                } else {
                    AgentSentLine(item: item, taskTitle: taskTitle)
                }
            } else if item.relayedAnswer {
                AnsweredLine(item: item, taskTitle: taskTitle)
            } else if layout.on {
                UserRoutedExchange(item: item, taskTitle: taskTitle)
            } else {
                routed
            }
        case .view:
            // A live card, drawn where it was first shown, at its current version. The progress summary the hub pins to
            // the top is one line here, opening the Summary entry's tray (#25535); the cards it replaced, no longer
            // pinned, keep their own drawing.
            if let id = item.ref,
               let view = AssistantViewsStore.shared.view(id, conversation: item.conversation, group: group) ?? item.assistantView,
               view.id == id, view.conversation == item.conversation {
                if view.pin == .top {
                    SummaryLine(card: view, conversation: item.conversation)
                } else {
                    let location = AssistantCardLocation(key: id, scope: AssistantViewScope(group: group, conversation: item.conversation))
                    InteractiveAssistantViewCard(view: view.view, version: view.version,
                        registered: AppModel.shared.features(group).contains("assistant_views"),
                        location: location, deps: .live(location))
                }
            }
        case .notice:
            // A line the hub wrote (a routine running again once the computer and model are ready, #4305).
            if let text = item.noticeText {
                Text(text)
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .multilineTextAlignment(.center)
                    .frame(maxWidth: .infinity)
                    .padding(.horizontal, Theme.Space.xl)
                    .accessibilityIdentifier("feed.notice")
            }
        case .unknown: EmptyView()
        }
    }

    private var taskTitle: String { item.ref.flatMap { store.todos[$0]?.title } ?? String(localized: "Tasks") }

    /// What the user said straight to the task (its card's Message): the user's bubble under where it went.
    private var routed: some View {
        VStack(alignment: .trailing, spacing: Theme.Space.xs) {
            // Persona stopped the agent's turn and then told it (agent_interrupt with then, #5112): from a hub before #1542,
            // which did not say it was Persona's.
            Label(item.interrupted ? String(localized: "Stopped “\(taskTitle)” and told it") : String(localized: "Message “\(taskTitle)”"),
                  systemImage: item.interrupted ? Theme.Icon.interrupt : Theme.Icon.routeToTask)
                .font(Theme.Font.captionMedium)
                .foregroundStyle(Theme.accent)
                .lineLimit(1)
            Text(item.text ?? "")
                .font(Theme.Font.body)
                .foregroundStyle(Theme.userBubbleText)
                .padding(.horizontal, Theme.Space.m)
                .padding(.vertical, Theme.Space.s)
                .background(Theme.userBubbleFill, in: .rect(cornerRadius: Theme.Radius.bubble, style: .continuous))
        }
        .frame(maxWidth: .infinity, alignment: .trailing)
        .padding(.leading, Theme.Space.xxl)
    }
}

/// A card of a task's agent the user dealt with (`answered`), or a hub-relayed decision/conclusion/acceptance answer
/// (`routed` with `relay: "answer"`, #19825), kept as a line "✓ task · answer". Tap it for the full details (every
/// question with its answer for `answered`, or the full relayed prompt text for `routed`), selectable, and again to
/// fold it; the task's name opens the task.
struct AnsweredLine: View {
    var item: FeedItem
    var taskTitle: String
    @State private var open = false
    @State private var unfold = Unfolding()
    /// Where the answers end on screen, to bring them into view once open (`ChatPin.show`).
    @State private var bottom: CGFloat = 0
    @Environment(\.chatPin) private var pin
    private var store: TasksStore { .shared }
    private var pinKey: String { "answered-" + item.id }

    private var displayItems: [AnsweredItem] {
        guard item.relayedAnswer else { return item.answeredItems }
        return item.relayedAnswerDetail.map { [AnsweredItem(question: "", answer: $0)] } ?? []
    }

    private var displaySummary: String {
        let raw = item.relayedAnswer ? item.relayedAnswerSummary : item.answer
        return raw ?? String(localized: "Answered")
    }

    var body: some View {
        let items = displayItems
        VStack(alignment: .leading, spacing: 0) {
            header(expandable: !items.isEmpty)
            if open {
                VStack(alignment: .leading, spacing: Theme.Space.m) {
                    ForEach(Array(items.enumerated()), id: \.offset) { _, it in
                        VStack(alignment: .leading, spacing: Theme.Space.xs) {
                            if !it.question.isEmpty {
                                Text(it.question).font(Theme.Font.captionStrong).foregroundStyle(.secondary)
                            }
                            if !it.answer.isEmpty {
                                Text(it.answer).font(Theme.Font.secondary).foregroundStyle(.primary)
                            }
                        }
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .fixedSize(horizontal: false, vertical: true)
                        .textSelection(.enabled)
                        .accessibilityElement(children: .combine)
                    }
                }
                .padding(.horizontal, Theme.Space.m)
                .padding(.bottom, Theme.Space.m)
                .accessibilityIdentifier("answered-detail")
                .unfolding(unfold)
                .transition(.opacity.combined(with: .move(edge: .top)))
            }
        }
        .frame(maxWidth: open ? .infinity : nil, alignment: .leading)
        .onGeometryChange(for: CGFloat.self, of: { $0.frame(in: .global).maxY }) { bottom = $0 }
        .background(Theme.Fill.chip, in: open ? AnyShape(.rect(cornerRadius: Theme.Radius.card, style: .continuous)) : AnyShape(.capsule))
        .frame(maxWidth: .infinity, alignment: .leading)
        .chatPinned(pinKey)
    }

    private func header(expandable: Bool) -> some View {
        HStack(spacing: Theme.Space.s) {
            ThemedIcon(Theme.Icon.done).font(Theme.Font.labelStrong)
            HStack(spacing: Theme.Space.xs) {
                if let id = item.ref, store.todos[id] != nil {
                    Button { store.detailTask = id } label: { Text(taskTitle).lineLimit(1) }
                        .buttonStyle(.plain)
                } else {
                    Text(taskTitle).lineLimit(1)
                }
                Text("· \(displaySummary)").lineLimit(1)
            }
            if expandable {
                DisclosureChevron(open: open)
                    .font(Theme.Font.labelStrong)
                    .foregroundStyle(.tertiary)
                    .accessibilityHidden(true)
            }
        }
        .font(Theme.Font.caption)
        .foregroundStyle(.secondary)
        .padding(.horizontal, Theme.Space.m)
        .padding(.vertical, Theme.Space.sm)
        .contentShape(.rect)
        .onTapGesture { if expandable { toggle() } }
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier(item.relayedAnswer ? "relayed-answer-line" : "answered-line")
        .accessibilityValue(expandable ? (open ? String(localized: "Expanded") : String(localized: "Collapsed [Assistant Sidebar e64447]")) : "")
        .accessibilityAction(named: open ? String(localized: "Collapse") : String(localized: "Expand")) { if expandable { toggle() } }
        .accessibilityAction(named: "Open Task") { if let id = item.ref, store.todos[id] != nil { store.detailTask = id } }
    }

    private func toggle() {
        Haptics.tap()
        let opening = !open
        toggleInPlace(pin, pinKey, animation: Theme.Motion.state, unfold: $unfold, closing: open) { open.toggle() }
        // The line as the chat's last row: the answers open under it, past the composer.
        guard opening, let pin else { return }
        Task { @MainActor in
            try? await Task.sleep(for: .seconds(Theme.Motion.revealTime))
            if open { pin.show(pinKey, bottom: bottom) }
        }
    }
}

/// A message about one of the conversation's tasks, with the reply the AI twin drafted from the task's progress
/// (docs/assistant/unified-entry.md「Message cards link to tasks」): who said what, the task (live), the draft and its actions.
/// A per-card dismissal leaves the work open; handled messages keep their reply as plain text without Send.
struct MessageCard: View {
    var item: FeedItem
    var itemID: String
    @State private var editing = false
    @State private var text = ""
    @State private var senderState = OutboundSenderSelectionState()
    @Environment(\.chatPin) private var pin
    private var store: TasksStore { .shared }
    /// Edit turns the draft into a field in place: in the chat the card's top stays where it is (#3757).
    private var pinKey: String { "message-card-" + itemID }

    var body: some View {
        let card = store.messageCard(item)
        let state = store.messageState(card, itemID: itemID)
        let filed = state == .filed || state == .dismissed
        let inboxItem = store.inboxItem(for: itemID, conversation: card.conversation)
        let eligibleSenders = state == .open && (inboxItem.map(OutboundSenderRules.isEligibleInboxItem) ?? OutboundSenderRules.isEligibleSenderSource(item.source))
        let senderTaskKey = "\(card.id)|\(itemID)|\(eligibleSenders)|\(OutboundSendersCache.shared.revision)"
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            HStack(spacing: Theme.Space.s) {
                ThemedIcon(item.source == "mail" ? Theme.Icon.mail : Theme.Icon.groupChat)
                    .font(Theme.Font.labelStrong)
                    .foregroundStyle(Theme.loop)
                Text([item.sender, item.chat].compactMap { $0?.isEmpty == false ? $0 : nil }.joined(separator: " · "))
                    .font(Theme.Font.captionStrong).foregroundStyle(.secondary).lineLimit(1)
            }
            Text(item.text ?? "")
                .font(Theme.Font.body)
                .lineLimit(4)
                .padding(.leading, Theme.Space.m)
                .overlay(alignment: .leading) { Capsule().fill(Theme.loop).frame(width: Theme.Size.bar) }
            if let id = item.todoID, let todo = store.todos[id] {
                let state = store.state(todo)
                Button { store.detailTask = id } label: {
                    HStack(spacing: Theme.Space.s) {
                        TaskMark(state: state).scaledFrame(width: Theme.Size.markM)
                        Text(todo.title).font(Theme.Font.captionStrong).lineLimit(1)
                        Text(TaskNow(lead: store.leadSession(todo), working: state == .working)?.text ?? state.label)
                            .font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(1)
                        Spacer(minLength: 0)
                        ThemedIcon(Theme.Icon.disclosure).font(Theme.Font.labelStrong).foregroundStyle(.tertiary)
                    }
                    .padding(.horizontal, Theme.Space.m)
                    .padding(.vertical, Theme.Space.s)
                    .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
                    .contentShape(.rect)
                }
                .buttonStyle(.plain)
            }
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                Label(heading(state), systemImage: icon(state))
                    .font(Theme.Font.captionStrong)
                    .foregroundStyle(tint(state))
                    .lineLimit(1)
                if editing && state == .open {
                    TextField(String(localized: "Reply"), text: $text, axis: .vertical)
                        .font(Theme.Font.body)
                        .lineLimit(2...8)
                } else {
                    let draft = text.isEmpty ? card.draft : text
                    if let displayed = state == .sent ? card.sent : draft, !displayed.isEmpty {
                        Text(displayed)
                            .font(Theme.Font.body)
                            .foregroundStyle(filed ? .secondary : .primary)
                    }
                }
            }
            .padding(Theme.Space.m)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(filed ? Theme.Fill.well : tint(state).opacity(0.12), in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
            .accessibilityIdentifier("messageCard.reply")
            if filed {
                Text("Already dealt with, so this reply wasn't sent.")
                    .font(Theme.Font.caption).foregroundStyle(.secondary)
                    .accessibilityIdentifier("messageCard.filed")
            }
            if eligibleSenders {
                OutboundSenderPickerView(selection: senderState, style: .card, forApproval: false, busy: store.busyMessages.contains(card.id)) {
                    senderState.select($0)
                }
            }
            if state == .open {
                // Send, Edit and the ⋯ with Later and Don't handle (#24224, as the web's), on one row while they fit.
                let aside = CardActions.replyDraft(card.pendingCard)
                ViewThatFits(in: .horizontal) {
                    HStack(spacing: Theme.Space.s) {
                        sendButton(card, eligibleSenders: eligibleSenders); editButton(card); more(card, aside)
                    }
                    VStack(spacing: Theme.Space.s) {
                        sendButton(card, eligibleSenders: eligibleSenders)
                        HStack(spacing: Theme.Space.s) { editButton(card); more(card, aside) }
                    }
                }
                .disabled(store.busyMessages.contains(card.id))
            }
        }
        .card(padding: Theme.Space.l)
        .accessibilityElement(children: .contain)
        .animation(Theme.Motion.state, value: state)
        .chatPinned(pinKey)
        .task(id: senderTaskKey) {
            await loadSenders(card: card, enabled: eligibleSenders)
        }
    }

    private func loadSenders(card: FeedItem, enabled: Bool) async {
        let scope = "\(card.id)#\(itemID)"
        guard enabled else {
            senderState.update(scopeKey: scope, options: [], defaultSender: nil, loading: false)
            return
        }
        let api = store.feedAPI(for: card.conversation)
        if let hit = OutboundSenderLoader.cachedInbox(api: api, itemID: itemID) {
            senderState.update(scopeKey: scope, options: hit.options, defaultSender: hit.defaultSender, loading: false)
            return
        }
        let keep = senderState.scopeKey == scope
        senderState.update(scopeKey: scope, options: keep ? senderState.options : [], defaultSender: keep ? senderState.defaultSender : nil, loading: true)
        let response = await OutboundSenderLoader.fetchInbox(api: api, itemID: itemID)
        guard !Task.isCancelled else { return }
        senderState.update(scopeKey: scope, options: response.options, defaultSender: response.defaultSender, loading: false)
    }

    private func sendButton(_ card: FeedItem, eligibleSenders: Bool) -> some View {
        Button {
            let selected = eligibleSenders ? senderState.effectiveSelected : nil
            Task {
                await store.sendMessage(card, itemID: itemID, text: text.isEmpty ? (card.draft ?? "") : text, selectedSender: selected)
                editing = false
            }
        } label: {
            Text("Send").lineLimit(1).fixedSize(horizontal: true, vertical: false).frame(maxWidth: .infinity)
        }
        .draftDecisionButton(prominent: true)
        .disabled(eligibleSenders && !senderState.canSend)
        .accessibilityIdentifier("messageCard.send")
    }

    private func editButton(_ card: FeedItem) -> some View {
        Button {
            if text.isEmpty { text = card.draft ?? "" }
            toggleInPlace(pin, pinKey, animation: Theme.Motion.state, closing: editing) { editing.toggle() }
        } label: {
            Text(editing ? String(localized: "Done [Task Views 9b8ee8]") : String(localized: "Edit [Task Views 928324]"))
                .lineLimit(1).fixedSize(horizontal: true, vertical: false)
        }
        .draftDecisionButton()
        .accessibilityIdentifier("messageCard.edit")
    }

    /// Later and Don't handle, as the hub declares them (`CardActions.replyDraft`), in the card's ⋯ under **Put It
    /// Aside**, as a task decision's are (#24536).
    @ViewBuilder private func more(_ card: FeedItem, _ aside: CardActions.ReplyDraft) -> some View {
        if aside.later != nil || aside.dismiss != nil {
            CardMoreMenu(id: "messageCard.more") {
                Section(String(localized: "Put It Aside")) {
                    if aside.later != nil {
                        Button { withAnimation(Theme.Motion.state) { store.later(card.id) } } label: { Text("Later [Task Views 9d2ca2]") }
                    }
                    if let dismiss = aside.dismiss {
                        Button { Task { await store.dismissMessage(card) } } label: { Text("Do not handle [Task Draft]") }
                            .disabled(dismiss.disabled)
                    }
                }
            }
        }
    }

    private func heading(_ state: TasksStore.MessageState) -> String {
        switch state {
        case .open: String(localized: "Reply drafted from the task's progress")
        case .sent: String(localized: "Replied as you")
        case .filed: String(localized: "Handled elsewhere, draft not sent")
        case .dismissed: String(localized: "Draft dismissed, not sent")
        }
    }

    private func icon(_ state: TasksStore.MessageState) -> String {
        switch state {
        case .open: Theme.Icon.draftReply
        case .sent: Theme.Icon.done
        case .filed, .dismissed: Theme.Icon.handledElsewhere
        }
    }

    private func tint(_ state: TasksStore.MessageState) -> Color {
        switch state {
        case .open: Theme.accent
        case .sent: Theme.positive
        case .filed, .dismissed: .secondary
        }
    }
}

// MARK: - Above the composer

/// The capsule the row above the assistant's composer draws an entry in: the action bar's Needs You / In Progress (#3393)
/// and its trays' All, the look the dock's All had (#1094), so the bar is exactly as low as the dock was:
/// caption medium (13 pt at the default text size; it follows Dynamic Type), 12 pt sideways and 6 pt up and down
/// (`Theme.Space.m` / `.sm`), a capsule, `Theme.Fill.chip` behind its words: 28 pt tall at the default text size.
/// As the web's entries since #24551 (#26826, the owner's 7a, 2026-12-07): `.plain` has secondary words, `.active` (something
/// in it waits on the owner or runs) the ink, and `.selected` (its tray is open) is the segmented control's selected
/// segment, the card's raised surface with its hairline and the ink, never the accent behind white. What waits on the
/// owner stands out by its mark and its count (`ActionBarEntryMark`), on the same fill as the rest.
struct DockCapsule: ViewModifier {
    enum Look: Equatable {
        case plain, active, selected
    }

    var look: Look = .plain

    func body(content: Content) -> some View {
        content
            .font(Theme.Font.captionMedium)
            .foregroundStyle(look == .plain ? AnyShapeStyle(.secondary) : AnyShapeStyle(.primary))
            .lineLimit(1)
            .padding(.horizontal, Theme.Space.m)
            .padding(.vertical, Theme.Space.sm)
            .background(look == .selected ? Theme.card : Theme.Fill.chip, in: .capsule)
            .overlay {
                if look == .selected { Capsule().strokeBorder(Theme.cardStroke, lineWidth: Theme.Size.hairline) }
            }
    }
}

/// An entry's mark, before its title, as the web's (`TRAY_DOT`, #24551): a dot of the entry's color, In Progress the
/// Working mark while something runs, To Decide the hand; faded while the entry is empty. Kept on the open entry too.
struct ActionBarEntryMark: View {
    enum Kind: Equatable { case dot(Color), working, hand }

    var kind: Kind
    var quiet = false

    var body: some View {
        Group {
            switch kind {
            case .working where !quiet:
                StatusDot(state: .working, size: Theme.Size.dot)
            case .hand:
                ThemedIcon(Theme.Icon.askFirst).foregroundStyle(AgentState.needsYou.tone.text)
            case .dot(let color) where !quiet:
                Circle().fill(color).scaledFrame(width: Theme.Size.dot, height: Theme.Size.dot)
            case .dot, .working:
                Circle().fill(.quaternary).scaledFrame(width: Theme.Size.dot, height: Theme.Size.dot)
            }
        }
        .accessibilityHidden(true)
    }
}

extension View {
    /// An entry of the row above the assistant's composer (`DockCapsule`).
    func dockCapsule(_ look: DockCapsule.Look = .plain) -> some View { modifier(DockCapsule(look: look)) }
}

/// A dock pill's face, the same for a task and an agent: its marks, the title (which gives way), and Needs You tinted with
/// the state's tone while it waits for the user.
struct DockPillLabel<Marks: View>: View {
    var title: String
    var state: AgentState
    var waiting: Bool
    var maxWidth: CGFloat = Theme.Size.box200
    @ViewBuilder var marks: Marks

    var body: some View {
        HStack(spacing: Theme.Space.sm) {
            marks
            Text(title).lineLimit(1)
            if waiting { Text(StateName.needsYou.text).lineLimit(1).fixedSize() } // the title gives way, the ask does not
        }
        .font(Theme.Font.captionStrong)
        .foregroundStyle(waiting ? state.tone.text : .primary)
        .padding(.horizontal, Theme.Space.m)
        .padding(.vertical, Theme.Space.sm)
        .background(waiting ? state.tone.tint : Theme.Fill.chip, in: .capsule)
        // Not `scaledFrame(maxWidth:)`: the dock's ScrollView offers no width, so a long title took its full width
        // and its capsule spilled over the pills beside it (#3010).
        .scaledWidthCap(maxWidth)
    }
}

/// Message “xx” above the composer while the next message goes straight to a task; × sends it to Persona again.
struct RouteChip: View {
    var conversation: String
    private var store: TasksStore { .shared }
    static let closeTapTarget = Theme.Size.tapTarget

    var body: some View {
        if let id = store.routes[conversation], let todo = store.todos[id] {
            HStack(spacing: Theme.Space.xs) {
                Label("Message “\(todo.title)”", systemImage: Theme.Icon.routeToTask).lineLimit(1)
                Button {
                    withAnimation(Theme.Motion.state) { store.routes[conversation] = nil }
                } label: {
                    ThemedIcon(Theme.Icon.close).font(Theme.Font.labelStrong)
                        .tapTargetFrame()
                }
                .buttonStyle(.plain)
                .accessibilityLabel("Hand to Persona")
            }
            .font(Theme.Font.captionStrong)
            .foregroundStyle(Theme.accent)
            .padding(.leading, Theme.Space.m)
            .padding(.trailing, Theme.Space.xs)
            .padding(.vertical, Theme.Space.xs)
            .background(Theme.accent.opacity(0.14), in: .capsule)
            .frame(maxWidth: .infinity, alignment: .leading)
            .transition(.move(edge: .bottom).combined(with: .opacity))
        }
    }
}

/// The @ list of a composer that has no list of its own over it (visionOS's): the conversation's tasks, ranked and
/// narrowed by the word after the @ as the composer's list ranks them (`MentionRows.taskRows`) and drawn by the same
/// compact list (`MentionMenu`); picking one routes the next message to it. Where the composer has its @ list
/// (`ComposerMentionMenu`, the iPhone's and the iPad's) the tasks lead that list instead.
struct TaskMentionList: View {
    var conversation: String
    /// What is typed after the @.
    var query = ""
    var pick: (TodoItem) -> Void
    private var store: TasksStore { .shared }
    /// The tasks, read outside `body` while the list is open, and the rows as ranked for `query` (kept in that order
    /// while it stays, `MentionRows.refreshed`).
    @State private var feed = MentionTaskFeed()
    @State private var page = TaskMentionPage.none

    var body: some View {
        MentionMenu(rows: page.rows, empty: query.isEmpty ? .noTasks : .noMatchingTasks, moreTasks: page.more,
                    moreFiltered: page.filtered, tasksOnly: true, pick: { row in
            guard case .task(let id) = row.kind, let todo = store.todos[id] else { return }
            pick(todo)
        })
        .onAppear {
            feed.follow(conversation)
            page = MentionRows.taskRows(feed.candidates, query: query)
        }
        .onDisappear { feed.stop() }
        .onChange(of: query) { _, query in page = MentionRows.taskRows(feed.candidates, query: query) }
        .onChange(of: feed.candidates) { _, tasks in
            page = page.rows.isEmpty ? MentionRows.taskRows(tasks, query: query) : MentionRows.refreshed(page, with: tasks)
        }
        .transition(.move(edge: .bottom).combined(with: .opacity))
    }

    /// The @ the draft ends with ("@", "@login"), if any.
    static func mention(in draft: String) -> Range<String.Index>? {
        guard let at = draft.lastIndex(of: "@") else { return nil }
        let rest = draft[draft.index(after: at)...]
        guard !rest.contains(where: \.isWhitespace) else { return nil }
        if at > draft.startIndex, !draft[draft.index(before: at)].isWhitespace { return nil } // an address, not a mention
        return at..<draft.endIndex
    }
}

extension TasksStore {
    /// The conversation's tasks as the @ list ranks them (`MentionRows.taskRows`), finished ones too: the list shows
    /// those only for a typed word that matches them. A task is found by its title, where it runs (`TaskPlace.line`),
    /// its computer, its folder and its Agent's name and session title.
    func mentionCandidates(of conversation: String) -> [TaskMentionCandidate] {
        tasks(of: conversation).map { todo in
            let lead = leadSession(todo)
            var names: [String] = []
            if let agent = todo.activeAgents.first ?? todo.agents.first {
                names.append(TaskPlace.machineName(agent.machineID))
                if let cwd = agent.cwd, !cwd.isEmpty { names.append((cwd as NSString).lastPathComponent) }
                if let title = agent.title, !title.isEmpty { names.append(title) }
            }
            if let lead { names += [lead.agentLabel, lead.displayTitle] }
            let recent = [todo.updatedAt, todo.createdAt, lead?.updatedAt].compactMap { $0 }.max()
            return TaskMentionCandidate(id: todo.id, title: todo.title, place: TaskPlace.line(todo, lead: nil),
                                        names: names, state: state(todo), recent: recent)
        }
    }
}

/// A card's ⋯ beside its buttons (#24224): what it offers besides its answer (a reply draft's and a write-back's Later
/// and Don't handle, under **Put It Aside**, #24536), at the draft buttons' own height.
struct CardMoreMenu<Items: View>: View {
    var id: String
    @ViewBuilder var items: Items

    var body: some View {
        Menu {
            items
        } label: {
            // An icon-only themed button takes its glyph's size (docs/lessons/ios.md): a line of text gives it the other
            // buttons' height, and the icon token its width.
            Text(verbatim: " ").lineLimit(1)
                .scaledFrame(width: Theme.Size.icon)
                .overlay { ThemedIcon(Theme.Icon.more) }
        }
        .draftDecisionButton()
        .fixedSize()
        .accessibilityLabel(Text("More"))
        .accessibilityIdentifier(id)
    }
}
