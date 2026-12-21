import PersonaWire

/// Blocks the native transcript can place within an exchange.
public enum MessageProcessBlock: String, CaseIterable, Sendable, Identifiable {
    // The unified non-user background-activity fold switch (#36137). It shares the process-blocks region for
    // governance but is a fold control rather than a rendered turn block; the conversation canvas binds it in a
    // later phase. It defaults to hidden and stays hideable.
    case backgroundActivity = "core/message.background-activity"
    case thinking = "core/message.thinking-block"
    case workSteps = "core/message.work-steps"
    case answer = "core/message.answer-body"
    case turnChanges = "core/message.turn-changes"

    public var id: UIPlacementID { UIPlacementID(rawValue) }
    public var canHide: Bool { self != .answer }

    public static func blocks(on scope: AppleUIPlacementScope) -> [Self] {
        // The macOS parity reader enumerates this explicit list, so the shared fold switch is declared there too.
        scope == .mac ? [.backgroundActivity, .answer] : allCases
    }

    public static let regionID = UIPlacementRegionID("core/message.process-blocks")

    public static func registration(on scope: AppleUIPlacementScope) -> UIPlacementRegion {
        let blocks = blocks(on: scope)
        return UIPlacementRegion(id: regionID, defaultOrder: blocks.map(\.id),
                                 protectedEntries: Set(blocks.filter { !$0.canHide }.map(\.id)))
    }
}

public struct MessageProcessLayout: Equatable, Sendable {
    public let order: [MessageProcessBlock]
    private let visibilities: [MessageProcessBlock: UIPlacementVisibility]

    public init(_ projection: UIPlacementProjection?, on scope: AppleUIPlacementScope) {
        let native = MessageProcessBlock.blocks(on: scope)
        let accepted = (projection?.entries ?? []).compactMap { entry -> (MessageProcessBlock, UIPlacementVisibility)? in
            guard let block = MessageProcessBlock(rawValue: entry.id.rawValue), native.contains(block) else { return nil }
            return (block, entry.visibility)
        }
        let selected = Set(accepted.map(\.0))
        var ranked = accepted.makeIterator()
        // Keep a native slot for anything the owner has yet to adopt.
        order = native.map { block in selected.contains(block) ? (ranked.next()?.0 ?? block) : block }
        visibilities = Dictionary(accepted, uniquingKeysWith: { _, newer in newer })
    }

    /// The accepted placement visibility for `block`, or nil when the hub did not send the entry (an older hub or a
    /// host that does not bind it). Unlike `shows`, this keeps every visibility value for callers with special
    /// semantics such as the two-state background fold switch.
    public func visibility(of block: MessageProcessBlock) -> UIPlacementVisibility? { visibilities[block] }

    public func shows(_ block: MessageProcessBlock) -> Bool {
        guard block.canHide, let visibility = visibilities[block] else { return true }
        return visibility != .hidden
    }

    /// Whether unified background activity is folded (`core/message.background-activity`): `hidden` folds into the
    /// compact summary row (the default), `pinned` expands every round. Nil when the hub omits the managed leaf or
    /// sends an unsupported value, so clients fall back to the legacy `assistant.main_background_folded` setting.
    public var foldsBackgroundActivity: Bool? {
        switch visibilities[.backgroundActivity] {
        case .hidden: return true
        case .pinned: return false
        default: return nil
        }
    }

    /// Resolves the governed background-activity fold switch for `scope` from a placement projection; nil means the
    /// hub does not offer the managed leaf.
    public static func foldsBackgroundActivity(_ projection: UIPlacementProjection?, on scope: AppleUIPlacementScope) -> Bool? {
        MessageProcessLayout(projection, on: scope).foldsBackgroundActivity
    }
}
