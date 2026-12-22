import PersonaWire
import SwiftUI

// Dual-anchor role-orchestration pipeline UI for Assistant chats (main conversation and direction/assistant chats).
// Strictly gated on `collaboration_roles` enabled: renders nothing and issues zero requests when off.
// Design rules: plain language in collapsed capsule (no raw @handle), progressive disclosure on expand, token-only styling.

nonisolated enum RolePipelineStop: String, Equatable, Sendable {
    case interrupted
    case usageLimit = "usage_limit"
    case failed
}

nonisolated struct RolePipelineDockItem: Identifiable, Equatable, Sendable {
    var todo: TodoItem
    var summary: RolePipelineSummary
    var stopped: RolePipelineStop?

    var id: String { todo.id }
}

nonisolated enum RolePipelineDockLogic {
    static let maxMicroSegments = 6

    /// True when the pipeline is still active (not completed and not cancelled).
    static func isActiveState(_ state: RolePipelineState) -> Bool {
        state != .completed && state != .cancelled
    }

    /// Matches server/internal/assistant/rolepipeline/rules.go:367-380.
    static func canHotSwap(_ summary: RolePipelineSummary) -> Bool {
        guard summary.state == .running || summary.state == .rework || summary.state == .ready else { return false }
        return (currentStage(summary)?.verifySeats ?? []).isEmpty
    }

    /// Detects when the current stage's Agent stopped without advancing the pipeline document.
    static func stoppedState(pipelineState: RolePipelineState, taskStatus: AssistantEntries.Status?) -> RolePipelineStop? {
        guard pipelineState == .ready || pipelineState == .running || pipelineState == .rework else { return nil }
        switch taskStatus {
        case .interrupted: return .interrupted
        case .usageLimit: return .usageLimit
        case .failed: return .failed
        default: return nil
        }
    }

    /// Unified conversation scoping shared by the Dock Live Capsule and the In Progress tray header pulse.
    static func belongsToConversation(_ todo: TodoItem, conversation: String, isMain: Bool, manager: String?) -> Bool {
        guard todo.rolePipeline != nil else { return false }
        if let manager, !manager.isEmpty, let owner = todo.manager, !owner.isEmpty, owner != manager {
            return false
        }
        if isMain { return true }
        if let eff = todo.effectiveDirectionID, eff == conversation { return true }
        if let dir = todo.directionID, dir == conversation { return true }
        if let sup = todo.supervision?.supervisor, !sup.isEmpty, sup == conversation { return true }
        return todo.origin == conversation
    }

    /// Urgency order: needs_user/stopped > rework > running > ready > pending_review > completed.
    static func urgencyRank(state: RolePipelineState, stopped: RolePipelineStop?) -> Int {
        if stopped != nil { return 0 }
        switch state {
        case .needsUser: return 0
        case .rework: return 1
        case .running: return 2
        case .ready: return 3
        case .pendingReview: return 4
        case .completed: return 5
        case .cancelled: return 6
        case .unknown: return 3
        }
    }

    /// Scoped, urgency-sorted pipelines to display in the Dock (includes lingering completed items for 3s feedback).
    static func visiblePipelines(
        todos: [TodoItem],
        conversation: String,
        isMain: Bool,
        manager: String?,
        lingerIDs: Set<String> = [],
        statusOf: (TodoItem) -> AssistantEntries.Status? = { _ in nil }
    ) -> [RolePipelineDockItem] {
        todos.compactMap { todo -> RolePipelineDockItem? in
            guard let summary = todo.rolePipeline else { return nil }
            guard belongsToConversation(todo, conversation: conversation, isMain: isMain, manager: manager) else {
                return nil
            }
            let active = isActiveState(summary.state)
            let lingering = summary.state == .completed && lingerIDs.contains(todo.id)
            guard active || lingering else { return nil }
            let stopped = stoppedState(pipelineState: summary.state, taskStatus: statusOf(todo))
            return RolePipelineDockItem(todo: todo, summary: summary, stopped: stopped)
        }
        .sorted { lhs, rhs in
            let lr = urgencyRank(state: lhs.summary.state, stopped: lhs.stopped)
            let rr = urgencyRank(state: rhs.summary.state, stopped: rhs.stopped)
            if lr != rr { return lr < rr }
            if lhs.summary.updatedAt != rhs.summary.updatedAt {
                return lhs.summary.updatedAt > rhs.summary.updatedAt
            }
            return lhs.id < rhs.id
        }
    }

    /// Active (non-lingering) scoped pipeline count for the In Progress tray header pulse.
    static func activeCount(
        todos: [TodoItem],
        conversation: String,
        isMain: Bool,
        manager: String?
    ) -> Int {
        todos.reduce(into: 0) { count, todo in
            guard let summary = todo.rolePipeline, isActiveState(summary.state) else { return }
            if belongsToConversation(todo, conversation: conversation, isMain: isMain, manager: manager) {
                count += 1
            }
        }
    }

    static func stateLabel(_ state: RolePipelineState, stopped: RolePipelineStop? = nil) -> String {
        if let stopped {
            switch stopped {
            case .interrupted: return String(localized: "Interrupted [Chat Layout]")
            case .usageLimit: return String(localized: "Usage Limit")
            case .failed: return String(localized: "Didn't start")
            }
        }
        switch state {
        case .ready: return String(localized: "Queued")
        case .running: return String(localized: "Running")
        case .rework: return String(localized: "Rework")
        case .pendingReview: return String(localized: "Pending Review")
        case .needsUser: return String(localized: "Needs you")
        case .completed: return String(localized: "Completed")
        case .cancelled: return String(localized: "Cancelled")
        case .unknown: return String(localized: "Stage")
        }
    }

    static func currentStage(_ summary: RolePipelineSummary) -> RolePipelineSummaryStage? {
        if let flagged = summary.stages.first(where: { $0.current == true }) { return flagged }
        let idx = max(0, min(summary.current, max(summary.stages.count - 1, 0)))
        return summary.stages.indices.contains(idx) ? summary.stages[idx] : nil
    }

    static func stepDisplay(_ summary: RolePipelineSummary) -> (step: Int, total: Int) {
        let total = max(summary.total, summary.stages.count, 1)
        let raw = summary.current + 1
        let step = min(max(raw, 1), total)
        return (step, total)
    }

    /// Plain-language capsule label without raw @role handles.
    static func capsuleLabel(items: [RolePipelineDockItem]) -> String {
        guard let first = items.first else { return "" }
        if items.count == 1 {
            let rp = first.summary
            let pair = stepDisplay(rp)
            let kindWord = currentStage(rp)?.kind.displayName ?? String(localized: "Stage")
            if rp.state == .completed {
                return String(localized: "Completed · \(pair.total)/\(pair.total)")
            }
            if rp.state == .pendingReview {
                return String(localized: "Pending Review · \(pair.total)/\(pair.total)")
            }
            if first.stopped != nil || rp.state == .needsUser {
                return String(localized: "Needs you · \(kindWord) \(pair.step)/\(pair.total)")
            }
            if rp.state == .rework {
                return String(localized: "Rework · \(kindWord) \(pair.step)/\(pair.total)")
            }
            if rp.state == .ready {
                return String(localized: "Queued · \(pair.step)/\(pair.total)")
            }
            return String(localized: "\(kindWord) \(pair.step)/\(pair.total)")
        }
        let needsCount = items.filter { $0.stopped != nil || $0.summary.state == .needsUser }.count
        let reworkCount = items.filter { $0.summary.state == .rework }.count
        if needsCount > 0 {
            return String(localized: "\(items.count) pipelines · \(needsCount) needs you")
        }
        if reworkCount > 0 {
            return String(localized: "\(items.count) pipelines · \(reworkCount) rework")
        }
        return String(localized: "\(items.count) pipelines")
    }

    static func stageSummaryLine(_ summary: RolePipelineSummary) -> String {
        let parts = summary.stages.map(\.kind.displayName)
        return parts.joined(separator: " › ")
    }

    static func seatStateLabel(_ state: RolePipelineSeatState) -> String {
        switch state {
        case .pending: String(localized: "Pending")
        case .running: String(localized: "Running")
        case .passed: String(localized: "Passed")
        case .changes: String(localized: "Changes")
        case .failed: String(localized: "Failed")
        case .unknown: String(localized: "Pending")
        }
    }

    static func roleLabel(_ slug: String) -> String {
        let trimmed = slug.trimmingCharacters(in: .whitespacesAndNewlines)
        if trimmed.isEmpty { return "" }
        return trimmed.hasPrefix("@") ? trimmed : "@\(trimmed)"
    }
}

/// Compact segmented progress bar representing pipeline stages (up to 6 segments).
struct RolePipelineMicroBar: View, Equatable {
    var summary: RolePipelineSummary
    var stopped: RolePipelineStop? = nil

    var body: some View {
        let count = min(max(summary.stages.count, summary.total, 1), RolePipelineDockLogic.maxMicroSegments)
        HStack(spacing: Theme.Space.xxs) {
            ForEach(0..<count, id: \.self) { index in
                Capsule()
                    .fill(segmentColor(at: index))
                    .frame(width: Theme.Size.dotL, height: Theme.Size.bar)
            }
        }
        .accessibilityHidden(true)
    }

    private func segmentColor(at index: Int) -> Color {
        if summary.state == .completed { return Theme.positive }
        let stage = summary.stages.indices.contains(index) ? summary.stages[index] : nil
        let isDone = stage?.done == true || index < summary.current
        let isCurrent = stage?.current == true || index == summary.current
        if isDone { return Theme.positive }
        if isCurrent {
            if stopped != nil || summary.state == .needsUser { return Theme.danger }
            if summary.state == .rework || stage?.sentBack == true { return Theme.caution }
            if summary.state == .pendingReview { return Theme.positive }
            if summary.state == .ready { return Theme.Fill.chip }
            return Theme.accent
        }
        return Theme.Fill.chip
    }
}

/// Single-line in-transcript launch receipt rendered inside `DispatchHandoffCard` for role pipelines.
struct RolePipelineLaunchReceipt: View, Equatable {
    var summary: RolePipelineSummary
    var stopped: RolePipelineStop? = nil

    var body: some View {
        let pair = RolePipelineDockLogic.stepDisplay(summary)
        let currentKind = RolePipelineDockLogic.currentStage(summary)?.kind.displayName ?? String(localized: "Stage")
        let label = summary.state == .completed
            ? RolePipelineDockLogic.stateLabel(.completed)
            : String(localized: "\(currentKind) \(pair.step)/\(pair.total) · \(RolePipelineDockLogic.stageSummaryLine(summary))")
        HStack(spacing: Theme.Space.xs) {
            RolePipelineMicroBar(summary: summary, stopped: stopped).equatable()
            Text(label)
                .font(Theme.Font.caption)
                .foregroundStyle(.secondary)
                .lineLimit(1)
        }
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("dispatch.pipeline.receipt")
    }
}

/// Compact mini stage rail used inside `In Progress` tray rows and multi-pipeline dock list rows.
struct RolePipelineMiniRail: View, Equatable {
    var summary: RolePipelineSummary
    var stopped: RolePipelineStop? = nil

    var body: some View {
        let pair = RolePipelineDockLogic.stepDisplay(summary)
        let currentKind = RolePipelineDockLogic.currentStage(summary)?.kind.displayName ?? String(localized: "Stage")
        let statusWord = RolePipelineDockLogic.stateLabel(summary.state, stopped: stopped)
        HStack(spacing: Theme.Space.xs) {
            RolePipelineMicroBar(summary: summary, stopped: stopped).equatable()
            Text("\(currentKind) \(pair.step)/\(pair.total)")
                .font(Theme.Font.captionMedium)
                .foregroundStyle(.primary)
                .monospacedDigit()
                .lineLimit(1)
            Text(verbatim: "·").foregroundStyle(.tertiary)
            Text(statusWord)
                .font(Theme.Font.caption)
                .foregroundStyle(statusColor)
                .lineLimit(1)
        }
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("pipeline.mini-rail")
    }

    private var statusColor: Color {
        if stopped != nil || summary.state == .needsUser { return Theme.danger }
        if summary.state == .rework { return Theme.cautionText }
        if summary.state == .completed || summary.state == .pendingReview { return Theme.positive }
        if summary.state == .ready { return .secondary }
        return Theme.accent
    }
}

/// Renders `RolePipelineMiniRail` inside an `In Progress` tray row only while `collaboration_roles` is enabled.
struct RolePipelineMiniRailIfPresent: View {
    var todo: TodoItem
    var status: AssistantEntries.Status

    var body: some View {
        if AppModel.shared.collaborationRolesEnabled, let summary = todo.rolePipeline {
            RolePipelineMiniRail(
                summary: summary,
                stopped: RolePipelineDockLogic.stoppedState(pipelineState: summary.state, taskStatus: status)
            )
            .equatable()
            .padding(.leading, Theme.Space.m + Theme.Size.markM + Theme.Space.s)
            .padding(.trailing, Theme.Space.m)
            .padding(.bottom, Theme.Space.xs)
        }
    }
}

/// Collapsible Dock Live Pipeline Capsule placed at the leading edge of `AssistantActionBar`.
struct MainPipelineDockEntry: View {
    var items: [RolePipelineDockItem]
    var expanded: Bool
    var handoffFlash: String?
    var onToggle: () -> Void

    var body: some View {
        let isAlert = items.contains { $0.stopped != nil || $0.summary.state == .needsUser }
        let isRework = !isAlert && items.contains { $0.summary.state == .rework }
        let allGreen = !items.isEmpty && items.allSatisfy { $0.summary.state == .completed || $0.summary.state == .pendingReview }
        let text = handoffFlash ?? RolePipelineDockLogic.capsuleLabel(items: items)
        let look: DockCapsule.Look = expanded ? .selected : (isAlert || isRework || allGreen || !items.isEmpty ? .active : .plain)
        return Button {
            Haptics.tap()
            onToggle()
        } label: {
            HStack(spacing: Theme.Space.xs) {
                if let single = items.count == 1 ? items.first : nil {
                    RolePipelineMicroBar(summary: single.summary, stopped: single.stopped).equatable()
                } else {
                    Circle()
                        .fill(isAlert ? Theme.danger : (isRework ? Theme.caution : (allGreen ? Theme.positive : Theme.accent)))
                        .scaledFrame(width: Theme.Size.dot, height: Theme.Size.dot)
                        .accessibilityHidden(true)
                }
                Text(text)
                    .font(Theme.Font.captionStrong)
                    .monospacedDigit()
                    .lineLimit(1)
                ThemedIcon(expanded ? Theme.Icon.expand : Theme.Icon.collapse)
                    .font(Theme.Font.labelStrong)
                    .foregroundStyle(.secondary)
                    .accessibilityHidden(true)
            }
            .dockCapsule(look)
            .background(Theme.pageBackground, in: .capsule)
            .fixedSize()
        }
        .buttonStyle(.plain)
        .accessibilityAddTraits(expanded ? .isSelected : [])
        .accessibilityLabel(text)
        .accessibilityValue(expanded ? String(localized: "Expanded") : String(localized: "Collapsed"))
        .accessibilityIdentifier("pipeline-dock.entry")
    }
}

/// Upward-expanding pipeline card rendered in `AssistantActionBar`'s shared tray slot.
struct MainPipelineDockCard: View {
    var items: [RolePipelineDockItem]
    var selectedID: String?
    var onSelect: (String?) -> Void
    var onOpenTask: (String) -> Void
    var onSwapRole: (TodoItem, String) async -> Void
    var onCollapse: () -> Void
    @State private var swapping = false
    @State private var swapError: String?

    var body: some View {
        let single = items.count == 1 ? items.first : items.first(where: { $0.id == selectedID })
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            header(single: single)
            if let single {
                singleBody(single)
            } else {
                multiBody
            }
        }
        .padding(Theme.Space.m)
        .surface(in: .rect(cornerRadius: Theme.Radius.panel, style: .continuous))
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("pipeline-dock.card")
    }

    private func header(single: RolePipelineDockItem?) -> some View {
        HStack(spacing: Theme.Space.s) {
            if single != nil, items.count > 1 {
                Button {
                    Haptics.tap()
                    onSelect(nil)
                } label: {
                    ThemedIcon(Theme.Icon.back)
                        .font(Theme.Font.captionStrong)
                        .foregroundStyle(.secondary)
                        .scaledFrame(width: Theme.Size.wellXS, height: Theme.Size.wellXS)
                        .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .accessibilityLabel(String(localized: "All Pipelines"))
                .accessibilityIdentifier("pipeline-dock.back")
            }
            Text(single?.todo.title ?? String(localized: "Pipelines · \(items.count)"))
                .font(Theme.Font.sectionHeader)
                .foregroundStyle(.primary)
                .lineLimit(1)
                .accessibilityAddTraits(.isHeader)
            Spacer(minLength: Theme.Space.s)
            Button {
                Haptics.tap()
                onCollapse()
            } label: {
                ThemedIcon(Theme.Icon.expand)
                    .font(Theme.Font.captionStrong)
                    .foregroundStyle(.secondary)
                    .scaledFrame(width: Theme.Size.wellXS, height: Theme.Size.wellXS)
                    .contentShape(.rect)
                    .tapTargetOutset(.all)
            }
            .buttonStyle(.plain)
            .accessibilityLabel(String(localized: "Collapse"))
            .accessibilityIdentifier("pipeline-dock.collapse")
        }
    }

    private func singleBody(_ item: RolePipelineDockItem) -> some View {
        let summary = item.summary
        let currentStage = RolePipelineDockLogic.currentStage(summary)
        let roleText = currentStage.map { RolePipelineDockLogic.roleLabel($0.role.rawValue) } ?? ""
        return VStack(alignment: .leading, spacing: Theme.Space.s) {
            HStack(spacing: Theme.Space.s) {
                RolePipelineMiniRail(summary: summary, stopped: item.stopped).equatable()
                if summary.reworkRounds > 0 {
                    Text(String(localized: "Round \(summary.reworkRounds)/\(max(summary.maxReworkRounds, summary.reworkRounds))"))
                        .font(Theme.Font.caption)
                        .foregroundStyle(Theme.cautionText)
                        .monospacedDigit()
                        .lineLimit(1)
                }
            }
            ScrollView(.horizontal, showsIndicators: false) {
                HStack(spacing: Theme.Space.xs) {
                    ForEach(Array(summary.stages.enumerated()), id: \.offset) { index, stage in
                        stagePill(stage: stage, index: index, summary: summary, stopped: item.stopped)
                    }
                }
            }
            .scrollBounceBehavior(.basedOnSize, axes: .horizontal)
            if let seats = currentStage?.verifySeats, !seats.isEmpty {
                ScrollView(.horizontal, showsIndicators: false) {
                    HStack(spacing: Theme.Space.xs) {
                        ForEach(Array(seats.enumerated()), id: \.offset) { _, seat in
                            verifySeatPill(seat)
                        }
                    }
                }
                .scrollBounceBehavior(.basedOnSize, axes: .horizontal)
            }
            if !roleText.isEmpty || (summary.lastFinding?.isEmpty == false) {
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    if !roleText.isEmpty {
                        Text(String(localized: "Active role: \(roleText)"))
                            .font(Theme.Font.caption)
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                    }
                    if let finding = summary.lastFinding, !finding.isEmpty {
                        Text(finding)
                            .font(Theme.Font.caption)
                            .foregroundStyle(Theme.cautionText)
                            .lineLimit(2)
                    }
                }
            }
            if let swapError, !swapError.isEmpty {
                Text(swapError)
                    .font(Theme.Font.caption)
                    .foregroundStyle(Theme.danger)
                    .lineLimit(2)
            }
            HStack(spacing: Theme.Space.s) {
                Button {
                    Haptics.tap()
                    onOpenTask(item.id)
                } label: {
                    Text(String(localized: "View Details"))
                        .font(Theme.Font.captionStrong)
                        .foregroundStyle(.primary)
                        .lineLimit(1)
                        .dockCapsule(.plain)
                }
                .buttonStyle(.plain)
                .accessibilityIdentifier("pipeline-dock.details")
                if RolePipelineDockLogic.canHotSwap(summary) {
                    swapMenu(for: item, currentRole: currentStage?.role.rawValue ?? "")
                }
                Spacer(minLength: Theme.Space.flush)
            }
        }
    }

    private func stagePill(stage: RolePipelineSummaryStage, index: Int, summary: RolePipelineSummary, stopped: RolePipelineStop?) -> some View {
        let isDone = stage.done == true || index < summary.current || summary.state == .completed
        let isCurrent = !isDone && (stage.current == true || index == summary.current)
        let role = RolePipelineDockLogic.roleLabel(stage.role.rawValue)
        let tint: Color = {
            if isDone { return Theme.positive }
            if isCurrent {
                if stopped != nil || summary.state == .needsUser { return Theme.danger }
                if summary.state == .rework || stage.sentBack == true { return Theme.cautionText }
                return Theme.accent
            }
            return .secondary
        }()
        return HStack(spacing: Theme.Space.xxs) {
            Circle()
                .fill(isDone ? Theme.positive : (isCurrent ? tint : Theme.Fill.chip))
                .scaledFrame(width: Theme.Size.dotXS, height: Theme.Size.dotXS)
                .accessibilityHidden(true)
            Text(stage.kind.displayName)
                .font(isCurrent ? Theme.Font.captionStrong : Theme.Font.caption)
                .foregroundStyle(isCurrent ? .primary : .secondary)
                .lineLimit(1)
            if isCurrent, !role.isEmpty {
                Text(role)
                    .font(Theme.Font.label)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
            }
        }
        .padding(.horizontal, Theme.Space.s)
        .padding(.vertical, Theme.Space.xs)
        .background(isCurrent ? Theme.Fill.pressed : Theme.Fill.well, in: .capsule)
    }

    private func verifySeatPill(_ seat: RolePipelineSummarySeat) -> some View {
        let tint: Color = switch seat.state {
        case .passed: Theme.positive
        case .changes: Theme.caution
        case .failed: Theme.danger
        case .running: Theme.accent
        case .pending, .unknown: Theme.Fill.chip
        }
        return HStack(spacing: Theme.Space.xxs) {
            Circle()
                .fill(tint)
                .scaledFrame(width: Theme.Size.dotXS, height: Theme.Size.dotXS)
                .accessibilityHidden(true)
            Text(RolePipelineDockLogic.roleLabel(seat.role.rawValue))
                .font(Theme.Font.label)
                .foregroundStyle(.primary)
                .lineLimit(1)
            Text(RolePipelineDockLogic.seatStateLabel(seat.state))
                .font(Theme.Font.label)
                .foregroundStyle(.secondary)
                .lineLimit(1)
        }
        .padding(.horizontal, Theme.Space.s)
        .padding(.vertical, Theme.Space.xxs)
        .background(Theme.Fill.well, in: .capsule)
    }

    private func swapMenu(for item: RolePipelineDockItem, currentRole: String) -> some View {
        let currentHandle = RolePipelineDockLogic.roleLabel(currentRole)
        let roles = (AppModel.shared.modelRoles.catalog?.roles ?? [:])
            .filter { $0.key != ModelRole.supervise }
            .sorted { $0.key < $1.key }
        return Menu {
            if roles.isEmpty {
                Button(String(localized: "Load roles")) {
                    Task { await AppModel.shared.modelRoles.load() }
                }
            } else {
                ForEach(roles, id: \.key) { id, role in
                    let handle = RolePipelineDockLogic.roleLabel(id)
                    let display = role.displayName.trimmingCharacters(in: .whitespacesAndNewlines)
                    let label = display.isEmpty ? handle : RolePipelineDockLogic.roleLabel(display)
                    Button {
                        Task {
                            swapping = true
                            swapError = nil
                            await onSwapRole(item.todo, handle)
                            swapping = false
                        }
                    } label: {
                        Text(label)
                    }
                    .disabled(handle.caseInsensitiveCompare(currentHandle) == .orderedSame || swapping)
                }
            }
        } label: {
            Text(swapping ? String(localized: "Swapping…") : String(localized: "Swap Role"))
                .font(Theme.Font.captionStrong)
                .foregroundStyle(.primary)
                .lineLimit(1)
                .dockCapsule(.plain)
        }
        .buttonStyle(.plain)
        .tint(.primary)
        .task {
            if AppModel.shared.modelRoles.catalog == nil {
                await AppModel.shared.modelRoles.load()
            }
        }
        .accessibilityIdentifier("pipeline-dock.swap")
    }

    @ViewBuilder
    private var multiBody: some View {
        // Keep short lists content-hugging; SwiftUI ScrollView expands to maxHeight even with 2 rows.
        if items.count > 3 {
            ScrollView {
                multiRows
            }
            .scrollBounceBehavior(.basedOnSize)
            .frame(maxHeight: Theme.Size.box280)
        } else {
            multiRows
        }
    }

    private var multiRows: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            ForEach(items) { item in
                Button {
                    Haptics.tap()
                    onSelect(item.id)
                } label: {
                    HStack(spacing: Theme.Space.s) {
                        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                            Text(item.todo.title)
                                .font(Theme.Font.bodyStrong)
                                .foregroundStyle(.primary)
                                .lineLimit(1)
                            RolePipelineMiniRail(summary: item.summary, stopped: item.stopped).equatable()
                        }
                        Spacer(minLength: Theme.Space.s)
                        ThemedIcon(Theme.Icon.disclosure)
                            .font(Theme.Font.caption)
                            .foregroundStyle(.secondary)
                            .accessibilityHidden(true)
                    }
                    .padding(.horizontal, Theme.Space.s)
                    .padding(.vertical, Theme.Space.xs)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
                }
                .buttonStyle(.plain)
                .accessibilityIdentifier("pipeline-dock.row.\(item.id)")
            }
        }
    }
}
