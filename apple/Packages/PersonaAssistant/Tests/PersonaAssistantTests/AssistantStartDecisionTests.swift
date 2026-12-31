import Foundation
import PersonaAssistant
import Testing

struct AssistantStartDecisionTests {
    @Test func theNewestNewChatCompletionAdoptsNavigatesAndClearsAsBefore() {
        let op = UUID()
        let decision = AssistantStartDecision(startGeneration: 4, currentGeneration: 4, pendingOp: op, op: op,
                                              succeeded: true, space: nil, showsPage: true)

        #expect(decision.began)
        #expect(decision.open)
        #expect(decision.haptic == .success)
        #expect(decision.clearPending)
        #expect(decision.failure == .clear)
    }

    @Test func aCompletionOvertakenByNewerNewChatHasNoVisibleFeedback() {
        let op = UUID()
        let accepted = AssistantStartDecision(startGeneration: 4, currentGeneration: 5, pendingOp: op, op: op,
                                              succeeded: true, space: nil, showsPage: true)
        #expect(accepted.began)
        #expect(!accepted.open)
        #expect(accepted.haptic == nil)
        #expect(accepted.clearPending)
        #expect(accepted.failure == .none)

        let failed = AssistantStartDecision(startGeneration: 4, currentGeneration: 5, pendingOp: op, op: op,
                                            succeeded: false, space: nil, showsPage: true)
        #expect(!failed.began)
        #expect(!failed.open)
        #expect(failed.haptic == nil)
        #expect(failed.clearPending)
        #expect(failed.failure == .none)
    }

    @Test func aLateCompletionNeverClearsANewerSendsBubble() {
        let op = UUID(), newer = UUID()
        for succeeded in [true, false] {
            let decision = AssistantStartDecision(startGeneration: 4, currentGeneration: 4, pendingOp: newer, op: op,
                                                  succeeded: succeeded, space: nil, showsPage: true)
            #expect(!decision.clearPending)
        }
    }

    @Test func noInterveningNewChatMatchesEveryOriginalCompletionOutcome() {
        struct Case {
            let succeeded: Bool, space: String?, showsPage: Bool, open: Bool
            let haptic: AssistantStartDecision.Haptic, failure: AssistantStartDecision.FailureAction
        }
        let cases = [
            Case(succeeded: true, space: nil, showsPage: true, open: true, haptic: .success, failure: .clear),
            Case(succeeded: true, space: nil, showsPage: false, open: false, haptic: .success, failure: .clear),
            Case(succeeded: true, space: "space", showsPage: true, open: true, haptic: .success, failure: .clear),
            Case(succeeded: true, space: "space", showsPage: false, open: true, haptic: .success, failure: .clear),
            Case(succeeded: false, space: nil, showsPage: true, open: false, haptic: .error, failure: .show),
            Case(succeeded: false, space: nil, showsPage: false, open: false, haptic: .error, failure: .record),
            Case(succeeded: false, space: "space", showsPage: true, open: false, haptic: .error, failure: .show),
            Case(succeeded: false, space: "space", showsPage: false, open: false, haptic: .error, failure: .show),
        ]
        let op = UUID()
        for c in cases {
            let decision = AssistantStartDecision(startGeneration: 7, currentGeneration: 7, pendingOp: op, op: op,
                                                  succeeded: c.succeeded, space: c.space, showsPage: c.showsPage)
            #expect(decision.began == c.succeeded)
            #expect(decision.open == c.open)
            #expect(decision.haptic == c.haptic)
            #expect(decision.clearPending)
            #expect(decision.failure == c.failure)
        }
    }

    @Test func aCallFailureHasNoSendingBubbleToClear() {
        let op = UUID()
        let current = AssistantStartDecision(startGeneration: 1, currentGeneration: 1, pendingOp: nil, op: op,
                                             succeeded: false, space: nil, showsPage: true)
        #expect(!current.clearPending)
        #expect(current.failure == .show)

        let stale = AssistantStartDecision(startGeneration: 1, currentGeneration: 2, pendingOp: nil, op: op,
                                           succeeded: false, space: nil, showsPage: true)
        #expect(!stale.clearPending)
        #expect(stale.failure == .none)
    }
}
