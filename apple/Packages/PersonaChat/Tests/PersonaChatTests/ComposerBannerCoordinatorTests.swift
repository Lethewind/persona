import Testing
@testable import PersonaChat

/// Single-slot advisory arbitration above the Assistant composer (#16165): critical prompts ("Agent stopped",
/// confirmations, errors, offline/readiness states) are never gated or suppressed, while secondary advisories share
/// one slot in strict priority order and low-priority advisories yield whenever a critical prompt is active.
struct ComposerBannerCoordinatorTests {
    @Test func emptyInputsShowNoAdvisory() {
        #expect(ComposerBannerCoordinator.advisory(for: .init()) == nil)
    }

    @Test func secondaryAdvisoriesFollowStrictSingleSlotPriority() {
        var advisories = ComposerBannerCoordinator.Advisories(
            modelFallback: true,
            ultracodeLost: true,
            compaction: true,
            pushHealth: true,
            tabsMoved: true,
            voiceEnded: true,
            suggestion: true
        )
        #expect(ComposerBannerCoordinator.advisory(for: .init(advisories: advisories)) == .modelFallback)

        advisories.modelFallback = false
        #expect(ComposerBannerCoordinator.advisory(for: .init(advisories: advisories)) == .ultracodeLost)

        advisories.ultracodeLost = false
        #expect(ComposerBannerCoordinator.advisory(for: .init(advisories: advisories)) == .compaction)

        advisories.compaction = false
        #expect(ComposerBannerCoordinator.advisory(for: .init(advisories: advisories)) == .pushHealth)

        advisories.pushHealth = false
        #expect(ComposerBannerCoordinator.advisory(for: .init(advisories: advisories)) == .tabsMoved)

        advisories.tabsMoved = false
        #expect(ComposerBannerCoordinator.advisory(for: .init(advisories: advisories)) == .voiceEnded)

        advisories.voiceEnded = false
        #expect(ComposerBannerCoordinator.advisory(for: .init(advisories: advisories)) == .suggestion)

        advisories.suggestion = false
        #expect(ComposerBannerCoordinator.advisory(for: .init(advisories: advisories)) == nil)
    }

    /// Every critical prompt ("Agent stopped", "needs confirmation", offline, failures, live retries, readiness)
    /// marks `critical.any` and forces background advisories (`pushHealth`, `tabsMoved`, `voiceEnded`, `suggestion`) to yield so
    /// critical prompts can never be crowded out.
    @Test func criticalPromptsNeverYieldAndSuppressLowPriorityAdvisories() {
        let lowPriority = ComposerBannerCoordinator.Advisories(
            pushHealth: true,
            tabsMoved: true,
            voiceEnded: true,
            suggestion: true
        )
        let criticalCases: [(String, ComposerBannerCoordinator.CriticalPrompts)] = [
            ("stoppedAgent", .init(stoppedAgent: true)),
            ("terminalOnly", .init(terminalOnly: true)),
            ("readOnlySource", .init(readOnlySource: true)),
            ("missingSession", .init(missingSession: true)),
            ("liveRetry", .init(liveRetry: true)),
            ("offlineAgent", .init(offlineAgent: true)),
            ("managerOffline", .init(managerOffline: true)),
            ("startingOrError", .init(startingOrError: true)),
            ("attention", .init(attention: true)),
            ("failure", .init(failure: true)),
            ("readinessOrFailure", .init(readinessOrFailure: true)),
            ("pendingConfirmation", .init(pendingConfirmation: true)),
            ("backgroundTasksBlocked", .init(backgroundTasksBlocked: true)),
        ]
        for (name, critical) in criticalCases {
            #expect(critical.any, "\(name) must register as a protected critical prompt")
            #expect(
                ComposerBannerCoordinator.advisory(for: .init(critical: critical, advisories: lowPriority)) == nil,
                "\(name) must suppress low-priority advisories so it is never crowded out"
            )
        }
    }

    @Test func actionableRuntimeAdvisoriesStillArbitrateToOneSlotWithCriticalPrompt() {
        let critical = ComposerBannerCoordinator.CriticalPrompts(pendingConfirmation: true)
        var advisories = ComposerBannerCoordinator.Advisories(
            modelFallback: true,
            ultracodeLost: true,
            compaction: true,
            pushHealth: true
        )
        #expect(ComposerBannerCoordinator.advisory(for: .init(critical: critical, advisories: advisories)) == .modelFallback)
        advisories.modelFallback = false
        #expect(ComposerBannerCoordinator.advisory(for: .init(critical: critical, advisories: advisories)) == .ultracodeLost)
        advisories.ultracodeLost = false
        #expect(ComposerBannerCoordinator.advisory(for: .init(critical: critical, advisories: advisories)) == .compaction)
        advisories.compaction = false
        #expect(ComposerBannerCoordinator.advisory(for: .init(critical: critical, advisories: advisories)) == nil)
    }
}
