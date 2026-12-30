/// Secondary advisory banners that may sit above the Assistant composer.
/// Critical prompts (stopped agent, read-only/offline state, pending confirmations or questions, turn/start failures,
/// live retries, and blocking readiness cards) are intentionally excluded and are never suppressed by this enum.
public nonisolated enum ComposerAdvisoryBanner: Equatable, Sendable {
    case modelFallback
    case ultracodeLost
    case compaction
    case pushHealth
    /// Where the phone's navigation went, the first time the places are along the foot (#24480).
    case tabsMoved
    case voiceEnded
    case suggestion
}

/// Arbitrates secondary advisory banners above the Assistant composer to at most one slot at a time, while preserving
/// every critical prompt unconditionally.
public nonisolated enum ComposerBannerCoordinator {
    /// Protected prompts that must remain visible and can never be crowded out by single-slot arbitration.
    public struct CriticalPrompts: Equatable, Sendable {
        let stoppedAgent: Bool
        let terminalOnly: Bool
        let readOnlySource: Bool
        let missingSession: Bool
        let liveRetry: Bool
        let offlineAgent: Bool
        let managerOffline: Bool
        let startingOrError: Bool
        let attention: Bool
        let failure: Bool
        let readinessOrFailure: Bool
        let pendingConfirmation: Bool
        let backgroundTasksBlocked: Bool

        public init(
            stoppedAgent: Bool = false, terminalOnly: Bool = false, readOnlySource: Bool = false,
            missingSession: Bool = false, liveRetry: Bool = false, offlineAgent: Bool = false,
            managerOffline: Bool = false, startingOrError: Bool = false, attention: Bool = false,
            failure: Bool = false, readinessOrFailure: Bool = false, pendingConfirmation: Bool = false,
            backgroundTasksBlocked: Bool = false
        ) {
            self.stoppedAgent = stoppedAgent
            self.terminalOnly = terminalOnly
            self.readOnlySource = readOnlySource
            self.missingSession = missingSession
            self.liveRetry = liveRetry
            self.offlineAgent = offlineAgent
            self.managerOffline = managerOffline
            self.startingOrError = startingOrError
            self.attention = attention
            self.failure = failure
            self.readinessOrFailure = readinessOrFailure
            self.pendingConfirmation = pendingConfirmation
            self.backgroundTasksBlocked = backgroundTasksBlocked
        }

        var any: Bool {
            stoppedAgent || terminalOnly || readOnlySource || missingSession || liveRetry || offlineAgent
                || managerOffline || startingOrError || attention || failure || readinessOrFailure
                || pendingConfirmation || backgroundTasksBlocked
        }
    }

    /// Candidate secondary advisories that share a single slot above the Assistant composer.
    public struct Advisories: Equatable, Sendable {
        var modelFallback: Bool
        var ultracodeLost: Bool
        var compaction: Bool
        var pushHealth: Bool
        var tabsMoved: Bool
        var voiceEnded: Bool
        var suggestion: Bool

        public init(
            modelFallback: Bool = false, ultracodeLost: Bool = false, compaction: Bool = false,
            pushHealth: Bool = false, tabsMoved: Bool = false, voiceEnded: Bool = false, suggestion: Bool = false
        ) {
            self.modelFallback = modelFallback
            self.ultracodeLost = ultracodeLost
            self.compaction = compaction
            self.pushHealth = pushHealth
            self.tabsMoved = tabsMoved
            self.voiceEnded = voiceEnded
            self.suggestion = suggestion
        }
    }

    public struct Inputs: Equatable, Sendable {
        let critical: CriticalPrompts
        let advisories: Advisories

        public init(critical: CriticalPrompts = .init(), advisories: Advisories = .init()) {
            self.critical = critical
            self.advisories = advisories
        }
    }

    /// Returns the single secondary advisory banner to show, or `nil` when none should show.
    /// Critical prompts themselves are never gated or hidden by this coordinator; when any critical prompt is active,
    /// lower-priority advisories (push health, the navigation's move, an ended voice call, a reply suggestion) yield so
    /// critical prompts stay clear.
    public static func advisory(for inputs: Inputs) -> ComposerAdvisoryBanner? {
        if inputs.advisories.modelFallback { return .modelFallback }
        if inputs.advisories.ultracodeLost { return .ultracodeLost }
        if inputs.advisories.compaction { return .compaction }
        guard !inputs.critical.any else { return nil }
        if inputs.advisories.pushHealth { return .pushHealth }
        if inputs.advisories.tabsMoved { return .tabsMoved }
        if inputs.advisories.voiceEnded { return .voiceEnded }
        if inputs.advisories.suggestion { return .suggestion }
        return nil
    }
}
