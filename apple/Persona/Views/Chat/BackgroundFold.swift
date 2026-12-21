import Foundation
import PersonaKit
import PersonaWire

/// Category of a folded background activity in the unified summary row (Web Phase 2A parity). Unknown server
/// category kinds from a newer hub fall back to `.notice`.
nonisolated enum BackgroundFoldCategory: String, CaseIterable, Hashable, Sendable {
    case supervision
    case conversation
    case patrol
    case scheduledTask = "scheduled_task"
    case internalReview = "internal_review"
    case settledApproval = "settled_approval"
    case extensionKind = "extension"
    case notice
    case autoForward = "auto_forward"
    case autoRouted = "auto_routed"
    case autoSection = "auto_section"

    init(kind: String) {
        self = BackgroundFoldCategory(rawValue: kind) ?? .notice
    }

    var title: String {
        switch self {
        case .supervision: String(localized: "Supervision [Background Fold]")
        case .conversation: String(localized: "Conversation sync [Background Fold]")
        case .patrol: String(localized: "Patrol [Background Fold]")
        case .scheduledTask: String(localized: "Scheduled task [Background Fold]")
        case .internalReview: String(localized: "Internal review [Background Fold]")
        case .settledApproval: String(localized: "Settled approval [Background Fold]")
        case .extensionKind: String(localized: "Extension [Background Fold]")
        case .notice: String(localized: "Task notice [Background Fold]")
        case .autoForward: String(localized: "Auto-forward [Background Fold]")
        case .autoRouted: String(localized: "Auto-routed [Background Fold]")
        case .autoSection: String(localized: "Auto section [Background Fold]")
        }
    }
}

/// Live pending approval/decision/plan identifiers that keep active cards fail-visible while settled approval rounds
/// collapse into the unified background summary.
nonisolated struct BackgroundFoldPending: Equatable, Sendable {
    var toolUseIDs: Set<String> = []
    var interactionIDs: Set<String> = []
    var planIDs: Set<String> = []

    static let none = BackgroundFoldPending()
}

/// Loading, failure or load-more state of one server-side background fold expanded lazily in place.
nonisolated enum BackgroundFoldNotice: Equatable, Sendable {
    case loading
    case failed(String)
    case more(nextFrom: Int)
}

/// One member of a unified background fold row: a client background round, a server `KindFold(scope="background")`
/// placeholder, or an automated background feed receipt.
enum BackgroundFoldMember {
    case round(ChatLine)
    case serverFold(Item)
    case feed(FeedItem)
}

/// Total count, category breakdown and precomputed localized title for one unified background fold row (P4: rendered
/// outside a view body).
struct BackgroundFoldSummary: Equatable {
    struct Part: Equatable {
        var category: BackgroundFoldCategory
        var count: Int
    }

    var total: Int
    var parts: [Part]
    var live: Bool
    var title: String

    static func make(members: [BackgroundFoldMember], live: Bool) -> BackgroundFoldSummary {
        var counts: [BackgroundFoldCategory: Int] = [:]
        var total = 0
        for member in members {
            switch member {
            case .round(let line):
                let category = line.backgroundCategory ?? .supervision
                counts[category, default: 0] += 1
                total += 1
            case .serverFold(let item):
                let fold = item.fold
                let rounds = fold?.roundCount ?? 1
                total += rounds
                let categories = (fold?.categories ?? []).filter { $0.count > 0 }
                if categories.isEmpty {
                    counts[.supervision, default: 0] += rounds
                } else {
                    for entry in categories {
                        counts[BackgroundFoldCategory(kind: entry.kind), default: 0] += entry.count
                    }
                }
            case .feed(let item):
                let category: BackgroundFoldCategory =
                    item.inboxForwardStatus != nil || (item.text ?? "").hasPrefix("Inbox auto-forward (")
                    ? .autoForward : .autoRouted
                counts[category, default: 0] += 1
                total += 1
            }
        }
        let parts = BackgroundFoldCategory.allCases.compactMap { category in
            counts[category].map { Part(category: category, count: $0) }
        }
        let title: String
        if live {
            title = total == 1
                ? String(localized: "Working in the background · 1 report [Background Fold]")
                : String(localized: "Working in the background · \(total) reports [Background Fold]")
        } else if total == 1, let only = parts.first {
            title = String(localized: "Background report · \(only.category.title) [Background Fold]")
        } else {
            let breakdown = parts
                .map { String(localized: "\($0.category.title) \($0.count) [Background Fold]") }
                .joined(separator: " · ")
            title = String(localized: "Background reports · \(total) (\(breakdown)) [Background Fold]")
        }
        return BackgroundFoldSummary(total: total, parts: parts, live: live, title: title)
    }
}

/// Classification and fail-visible boundaries for full background folding (Web `main-chat-fold.ts` Phase 2A).
nonisolated enum BackgroundFoldPolicy {
    struct Evaluation: Equatable {
        /// Keep the round expanded for the owner: active pending card, urgent call, owner flags, terminal error or refusal.
        var failVisible: Bool
        /// Fold even when the older visibility rule would keep a reply shown (settled approval, explicit P1 background news).
        var forceFold: Bool
        var category: BackgroundFoldCategory?
    }

    /// Tool calls the Persona assistant makes, reading through `persona_call` / `persona_tool_call` wrappers.
    private static func personaCall(_ use: Item) -> (name: String, input: JSONValue?)? {
        let folded = HubNaming.foldedPersonaTool(use.toolName, input: use.toolInput)
        guard let name = HubNaming.barePersonaTool(folded?.name ?? use.toolName) else { return nil }
        return (name, folded?.input ?? use.toolInput)
    }

    private static func isBackgroundFoldableTool(_ name: String) -> Bool {
        switch name {
        case "urgent_call", "ask_user", "task_plan", "notify_user", "supervision_finish", "task_review", "ask_escalate":
            true
        default:
            false
        }
    }

    /// A terminal model refusal, interruption or non-retrying API error notice: the round must stay visible.
    static func terminalNotice(_ item: Item) -> Bool {
        if item.modelRefusal != nil { return true }
        if isTurnInterrupt(item) { return true }
        if item.role == "assistant", item.kind == .text, item.narration != true {
            if item.isError == true { return true }
            if let text = item.text?.trimmingCharacters(in: .whitespacesAndNewlines), !text.isEmpty,
               !text.hasSuffix("（正在重试）"), APIErrorInfo.parse(text) != nil { // i18n-ignore: transcript marker
                return true
            }
        }
        guard item.kind == .notice, item.task == nil, item.wake != true, let raw = item.text else { return false }
        let text = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        if text.isEmpty { return false }
        if text == "Interrupted" || text == "中断しました" || text == "已中断" { return true } // i18n-ignore: transcript markers
        guard !text.hasSuffix("（正在重试）") else { return false } // i18n-ignore: transcript marker
        return APIErrorInfo.parse(text) != nil
    }

    private static func jsonValue(_ result: Item?) -> JSONValue? {
        guard let result, let text = result.text else { return nil }
        let raw = HubNaming.stripToolResultTimestampHeaders(text)
        if let value = try? JSONDecoder().decode(JSONValue.self, from: Data(raw.utf8)) { return value }
        if let start = raw.firstIndex(of: "{"), let end = raw.lastIndex(of: "}"), start < end,
           let value = try? JSONDecoder().decode(JSONValue.self, from: Data(raw[start...end].utf8)) { return value }
        return nil
    }

    private static func planReceiptID(_ result: Item?) -> String? {
        guard let result else { return nil }
        let raw = HubNaming.stripToolResultTimestampHeaders(result.text ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        if raw.hasPrefix("Plan ") {
            let rest = raw.dropFirst("Plan ".count).drop(while: \.isWhitespace)
            if let range = rest.range(of: "needs the user's Start") {
                let id = rest[..<range.lowerBound].trimmingCharacters(in: .whitespacesAndNewlines)
                if !id.isEmpty, !id.contains(where: \.isWhitespace) { return id }
            }
        }
        guard let object = jsonValue(result)?.object else { return nil }
        let primary = object["plan_id"]?.string?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        if !primary.isEmpty { return primary }
        let fallback = object["id"]?.string?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        return fallback.isEmpty ? nil : fallback
    }

    /// Mirrors the server `taskReviewEscalatedToOwner`: a parked/rework review the server converted into an owner
    /// decision (a postponement ask, a user-waiting receipt or an owner-action JSON receipt) stays visible.
    private static func taskReviewEscalatedToOwner(_ result: Item) -> Bool {
        guard result.isError != true, let text = result.text else { return false }
        let raw = HubNaming.stripToolResultTimestampHeaders(text).trimmingCharacters(in: .whitespacesAndNewlines)
        guard !raw.isEmpty else { return false }
        if raw.contains("The owner was asked whether to postpone it") || raw.contains("waits for the user")
            || raw.contains("started on the next model candidate") {
            return true
        }
        guard raw.hasPrefix("{"), let object = jsonValue(result)?.object else { return false }
        return object["needs_user"]?.bool == true || object["owner_action"]?.bool == true
            || object["verdict"]?.string == "needs_user"
    }

    /// Mirrors the server `internalAskEscalateResult`: a custody-chain escalation that did not reach the owner stays
    /// internal, while unrecognized or owner-bound results fail closed and stay visible.
    private static func internalAskEscalateResult(_ result: Item?) -> Bool {
        guard let result, result.isError != true, let text = result.text else { return false }
        let raw = HubNaming.stripToolResultTimestampHeaders(text)
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        if trimmed.hasPrefix("{") || trimmed.hasPrefix("[") {
            guard let object = jsonValue(result)?.object, object["background"]?.bool == true else { return false }
            return object.keys.allSatisfy { key in key == "background" || (key == "message" && object["message"]?.string != nil) }
        }
        let standalone = #"^The card went one level up its custody chain, to [^\s.]+\.$"#
        let spaceChain = #"^[1-9]\d* card\(s\) of task [^\s,]+ went one level up, to [^\s,]+, with your reason; the owner is not asked\. Tell the main conversation how it ends with conversation_send when that matters\.$"#
        return raw.range(of: standalone, options: .regularExpression) != nil
            || raw.range(of: spaceChain, options: .regularExpression) != nil
    }

    private static func carriesOwnerQuote(_ use: Item) -> Bool {
        let input = HubNaming.foldedPersonaTool(use.toolName, input: use.toolInput)?.input ?? use.toolInput
        guard let quote = input?["owner_quote"]?.string else { return false }
        return !quote.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
    }

    /// Evaluates one completed or running round for full background folding (Plan A, #36137).
    static func evaluate(_ items: [Item], results: [String: Item], source: MessageSource?,
                         pending: BackgroundFoldPending? = nil) -> Evaluation {
        let fail = Evaluation(failVisible: true, forceFold: false, category: nil)
        if items.contains(where: { $0.fold?.supervisionUser == true || $0.supervisionUser == true }) { return fail }
        if source?.ownerVisible == true || items.contains(where: { MessageSource.of($0)?.ownerVisible == true }) { return fail }
        if items.contains(where: terminalNotice) { return fail }
        if items.contains(where: { item in
            guard let injected = Injected.of(item), injected.isSupervision else { return false }
            return injected.level == "user"
        }) { return fail }
        if items.contains(where: { item in
            item.role == "user" && item.kind == .text && MessageSource.hasOwnerRequestContext(item.text ?? "")
        }) { return fail }
        if let pending, items.contains(where: { item in
            guard let id = item.toolUseID, !id.isEmpty else { return false }
            return pending.toolUseIDs.contains(id)
        }) { return fail }
        // A tool call without its paired result is still running: it is a hard fold boundary.
        for use in items where use.kind == .toolUse {
            if let id = use.toolUseID, !id.isEmpty, results[id] == nil { return fail }
            if carriesOwnerQuote(use) { return fail }
        }
        var settled = false
        var forceFold = false
        for use in items where use.kind == .toolUse {
            guard let call = personaCall(use), isBackgroundFoldableTool(call.name) else { continue }
            let result = use.toolUseID.flatMap { results[$0] }
            switch call.name {
            case "urgent_call":
                return fail
            case "ask_user":
                if result == nil { return fail }
                if let id = Supervision.receipt(result)?["interaction_id"]?.string, pending?.interactionIDs.contains(id) == true {
                    return fail
                }
                if result?.isError != true {
                    settled = true
                    forceFold = true
                }
            case "task_plan":
                if result == nil { return fail }
                if let planID = planReceiptID(result), pending?.planIDs.contains(planID) == true { return fail }
                if result?.isError != true {
                    settled = true
                    forceFold = true
                }
            default:
                if result?.isError == true { continue }
                switch call.name {
                case "notify_user":
                    let p1 = call.input?["push_level"]?.string == "P1"
                    let quote = call.input?["owner_quote"]?.string?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
                    if p1 && quote.isEmpty {
                        forceFold = true
                    } else {
                        return fail
                    }
                case "supervision_finish":
                    let requested = call.input?["visibility"]?.string == "user"
                    let recorded = jsonValue(result ?? use)?["visibility"]?.string == "user"
                    if requested || recorded { return fail }
                case "task_review":
                    // Missing, clipped or non-object arguments leave the verdict unknown: fail closed.
                    if use.fullSize != nil { return fail }
                    guard let input = call.input, let arguments = input.object else { return fail }
                    switch arguments["verdict"]?.string {
                    case "needs_user":
                        return fail
                    case "accepted":
                        // Plan A: an autonomous acceptance folds unless the call asks the owner to confirm; the
                        // receipt's background marker is no longer required.
                        if arguments["user_check"]?.bool == true { return fail }
                        settled = true
                        forceFold = true
                    case "parked", "rework":
                        if let result, taskReviewEscalatedToOwner(result) { return fail }
                        settled = true
                        forceFold = true
                    default:
                        break
                    }
                case "ask_escalate":
                    if !internalAskEscalateResult(result) { return fail }
                    settled = true
                default:
                    break
                }
            }
        }
        if settled {
            return Evaluation(failVisible: false, forceFold: true, category: .settledApproval)
        }
        return Evaluation(failVisible: false, forceFold: forceFold, category: category(items, source))
    }

    /// The category a foldable round collapses under; nil keeps it visible (unknown provenance or unmarked notice).
    static func category(_ items: [Item], _ source: MessageSource?) -> BackgroundFoldCategory? {
        if let source = source ?? items.lazy.compactMap({ MessageSource.of($0) }).first {
            switch source.kind {
            case "supervision": return .supervision
            case "conversation": return .conversation
            case "patrol", "followup": return .patrol
            case "scheduled_task": return .scheduledTask
            case "extension": return .extensionKind
            case "notice": return .notice
            default: break
            }
        }
        let injected = items.lazy.compactMap { Injected.of($0) }.first
        if let injected {
            if injected.isSupervision { return .supervision }
            switch injected.kind {
            case "extension_event": return injected.state == "info" ? .extensionKind : nil
            case "task_notice": return injected.state == "done" ? .notice : nil
            case "followup": return .patrol
            default: break
            }
        }
        return nil
    }
}

extension ChatLine {
    /// The first supervision round carried by a background group (or this line when it is one), for navigation and tests.
    var backgroundMemberRound: ChatLine? {
        switch content {
        case .supervision:
            return self
        case .backgroundGroup(_, let members, _, _):
            for member in members {
                if case .round(let round) = member { return round }
            }
            return nil
        default:
            return nil
        }
    }
}
