#if os(iOS)
import CoreGraphics
import Foundation
import SwiftUI
import Testing
import UIKit
@testable import Persona

/// Preference, threshold, and release/flick rule tests for opt-in unfocused-field hold-to-transcribe (#32910).
struct ComposerFieldHoldRuleTests {
    @MainActor @Test func settingDefaultsOffAndPersistsViaStoredValue() throws {
        let suite = "PersonaTests.ComposerFieldHold." + UUID().uuidString
        let defaults = try #require(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }

        #expect(ComposerFieldHold.enabledKey == "ui.holdFieldToTranscribe")
        #expect(!ComposerFieldHold.enabledByDefault)

        let settingsToggle = StoredValue(
            wrappedValue: ComposerFieldHold.enabledByDefault,
            ComposerFieldHold.enabledKey,
            store: defaults
        )
        let composerReader = StoredValue(
            wrappedValue: ComposerFieldHold.enabledByDefault,
            ComposerFieldHold.enabledKey,
            store: defaults
        )
        #expect(defaults.object(forKey: ComposerFieldHold.enabledKey) == nil)
        #expect(!composerReader.wrappedValue)

        settingsToggle.wrappedValue = true
        #expect(composerReader.wrappedValue)
        #expect(defaults.bool(forKey: ComposerFieldHold.enabledKey))

        settingsToggle.wrappedValue = false
        #expect(!composerReader.wrappedValue)
        #expect(!defaults.bool(forKey: ComposerFieldHold.enabledKey))
    }

    @Test func tapSlopBoundsStationaryTouch() {
        #expect(ComposerFieldHold.withinTapSlop(.zero))
        #expect(ComposerFieldHold.withinTapSlop(CGSize(width: 6, height: -6)))
        #expect(ComposerFieldHold.withinTapSlop(CGSize(width: Theme.FieldHold.tapSlop, height: 0)))
        #expect(!ComposerFieldHold.withinTapSlop(CGSize(width: Theme.FieldHold.tapSlop + 1, height: 0)))
        #expect(!ComposerFieldHold.withinTapSlop(CGSize(width: 0, height: -24)))
    }

    @Test func fieldHoldDelayIsSnappierThanTrailingMicHold() {
        #expect(Theme.FieldHold.delay == .milliseconds(220))
        #expect(Theme.FieldHold.delay < Theme.Hold.delay)
    }

    @Test func releaseInsertsUnlessSlidOrFlickedLeft() {
        #expect(ComposerFieldHold.outcome(releasedAt: .zero) == .keep)
        #expect(ComposerFieldHold.outcome(releasedAt: CGSize(width: 0, height: -140)) == .keep)
        #expect(ComposerFieldHold.outcome(releasedAt: CGSize(width: 120, height: 0)) == .keep)
        #expect(ComposerFieldHold.outcome(releasedAt: CGSize(width: -(Theme.Hold.releaseCancelDistance + 1), height: 0)) == .cancel)
        #expect(ComposerFieldHold.outcome(releasedAt: CGSize(width: -18, height: 0), velocity: CGSize(width: -(Theme.Hold.flickSpeed + 20), height: 0)) == .cancel)
        #expect(ComposerFieldHold.outcome(releasedAt: CGSize(width: -18, height: 0), velocity: CGSize(width: -(Theme.Hold.flickSpeed - 20), height: 0)) == .keep)
    }
}

/// Velocity estimation tests for short fast left flicks vs paused lifts (#27743 finding #3, #32910).
struct ComposerFieldVelocityTrackerTests {
    @Test func shortFastLeftFlickCancelsEvenBelowDistanceThreshold() {
        var tracker = ComposerFieldVelocityTracker()
        tracker.record(CGPoint(x: 220, y: 760), at: 1.000)
        // Finger holds still for 350 ms, then flicks 36 pt left in 45 ms (-800 pt/s).
        tracker.record(CGPoint(x: 218, y: 760), at: 1.350)
        tracker.record(CGPoint(x: 202, y: 761), at: 1.372)
        let velocity = tracker.velocity(endingAt: CGPoint(x: 182, y: 762), time: 1.395)

        #expect(velocity.width < -Theme.Hold.flickSpeed)
        #expect(ComposerFieldHold.outcome(releasedAt: CGSize(width: -36, height: 2), velocity: velocity) == .cancel)
    }

    @Test func pausingAfterAShortLeftDragDecaysVelocityAndKeepsTranscript() {
        var tracker = ComposerFieldVelocityTracker()
        tracker.record(CGPoint(x: 220, y: 760), at: 1.000)
        tracker.record(CGPoint(x: 195, y: 760), at: 1.020)
        tracker.record(CGPoint(x: 175, y: 760), at: 1.040)
        // Finger stops at -45 pt (< 100 pt releaseCancelDistance) and pauses 160 ms before lifting.
        let velocity = tracker.velocity(endingAt: CGPoint(x: 175, y: 760), time: 1.200)

        #expect(velocity == .zero)
        #expect(ComposerFieldHold.outcome(releasedAt: CGSize(width: -45, height: 0), velocity: velocity) == .keep)
    }

    @Test func stationaryHoldWithNoMoveSamplesProducesZeroVelocity() {
        var tracker = ComposerFieldVelocityTracker()
        tracker.record(CGPoint(x: 180, y: 760), at: 2.000)
        let velocity = tracker.velocity(endingAt: CGPoint(x: 180, y: 760), time: 3.400)
        #expect(velocity == .zero)
    }
}

/// Pure touch state-machine tests for `ComposerFieldPress`.
struct ComposerFieldPressTests {
    @Test func quickStationaryLiftIsATap() {
        var press = ComposerFieldPress.idle
        #expect(!press.isActive && !press.isTracking)
        press.down()
        #expect(press.isActive && press.isTracking)
        #expect(press.move(CGSize(width: 5, height: -4)) == nil)
        #expect(press.isActive)
        #expect(press.up(CGSize(width: 6, height: -4)) == .tap)
        #expect(press == .idle)
    }

    @Test func driftingOutOfTapSlopBeforeDelayYieldsToScrollAndNeverTaps() {
        var press = ComposerFieldPress.idle
        press.down()
        _ = press.move(CGSize(width: 0, height: -24))
        #expect(!press.isActive)
        #expect(press.stage == .spent)
        #expect(press.isTracking)
        let pressDue = press.holdDue()
        #expect(!pressDue)
        // Returning back inside slop while scrolling must still lift to `.none`.
        _ = press.move(.zero)
        #expect(press.up(.zero) == .none)
    }

    @Test func holdMeasuresSlideFromHoldOriginAndForwardsVelocity() {
        var press = ComposerFieldPress.idle
        press.down()
        _ = press.move(CGSize(width: 4, height: 3))
        let pressDue = press.holdDue()
        #expect(pressDue)
        press.began(true)
        #expect(press.stage == .holding)

        let moved = press.move(CGSize(width: 4 - 32, height: 3 - 8))
        #expect(moved == CGSize(width: -32, height: -8))

        let flick = CGSize(width: -620, height: -40)
        let outcome = press.up(CGSize(width: 4 - 32, height: 3 - 8), velocity: flick)
        #expect(outcome == .release(translation: CGSize(width: -32, height: -8), velocity: flick))
        if case .release(let t, let v) = outcome {
            #expect(ComposerFieldHold.outcome(releasedAt: t, velocity: v) == .cancel)
        }
        #expect(press == .idle)
    }

    @Test func midSlideCancelMarksPressSpentSoLiftDoesNotDoubleFinish() {
        var press = ComposerFieldPress.idle
        press.down()
        let pressDue = press.holdDue()
        #expect(pressDue)
        press.began(true)
        _ = press.move(CGSize(width: -160, height: 0))
        press.markFinishedWhileHeld()
        #expect(press.stage == .spent)
        #expect(press.up(CGSize(width: -170, height: 0), velocity: CGSize(width: -900, height: 0)) == .none)
    }

    @Test func refusedHoldAndSystemCancelAndAbortBehaveCleanly() {
        var refused = ComposerFieldPress.idle
        refused.down()
        let refusedDue = refused.holdDue()
        #expect(refusedDue)
        refused.began(false)
        #expect(refused.stage == .spent)
        #expect(refused.up(.zero) == .none)

        var cancelledBeforeHold = ComposerFieldPress.idle
        cancelledBeforeHold.down()
        #expect(cancelledBeforeHold.cancel() == .none)

        var cancelledMidHold = ComposerFieldPress.idle
        cancelledMidHold.down()
        let cancelledMidHoldDue = cancelledMidHold.holdDue()
        #expect(cancelledMidHoldDue)
        cancelledMidHold.began(true)
        _ = cancelledMidHold.move(CGSize(width: -120, height: 0))
        #expect(cancelledMidHold.cancel() == .release(translation: CGSize(width: -120, height: 0), velocity: .zero))

        var abortedOnEnlarge = ComposerFieldPress.idle
        abortedOnEnlarge.down()
        let abortedOnEnlargeDue = abortedOnEnlarge.holdDue()
        #expect(abortedOnEnlargeDue)
        abortedOnEnlarge.began(true)
        abortedOnEnlarge.abort()
        #expect(abortedOnEnlarge == .idle)
        #expect(abortedOnEnlarge.up(.zero) == .none)
    }
}

/// Integration & conflict-resolution tests across `ComposerFieldTouchView`, `ComposerHold`, `enlarge()` page editor
/// handoff (#27743 finding #2), fast left flick (#27743 finding #3), and `#33330` Hub speech dictation.
@MainActor @Suite(.serialized)
struct ComposerFieldTouchIntegrationTests {
    private final class TouchToken {}

    @Test func openingFullPageEditorMidHoldCommitsHeardWordsAndLateFingerLiftNeverOverwritesPageEdits() {
        let dictation = StandInFieldDictation(streamed: "spoken note")
        let hold = ComposerHold()
        var draft = "initial draft"
        let text = Binding(get: { draft }, set: { draft = $0 })
        var focused = false

        let view = ComposerFieldTouchView(frame: CGRect(x: 0, y: 0, width: 260, height: 44))
        view.events = .init(
            onBegin: { hold.begin(dictation, text: text, reduceMotion: true) },
            onMove: { translation in
                guard hold.holding else { return false }
                hold.translation = translation
                if let outcome = DictationHold.whileHeld(translation) {
                    hold.finish(outcome, dictation, text: text, reduceMotion: true)
                    return false
                }
                return true
            },
            onRelease: { translation, velocity in
                hold.finish(ComposerFieldHold.outcome(releasedAt: translation, velocity: velocity), dictation, text: text, reduceMotion: true)
            },
            onTap: { focused = true }
        )
        view.syncState(enabled: true, isHolding: false, isTranscribing: false)

        let token = TouchToken()
        let touchID = ObjectIdentifier(token)
        view.handleTouchBegan(id: touchID, location: CGPoint(x: 130, y: 22), timestamp: 10.0)
        view.fireHoldTimerForTesting()
        #expect(hold.holding)
        #expect(view.pressStageForTesting == .holding)
        #expect(draft == "initial draft")

        // Simulate `ShellComposerBar.enlarge()`: closes hold into draft, opens `enlarged = true` (`enabled = false`),
        // and user edits the draft inside `ComposerPageEditor` while original finger has not lifted yet.
        hold.close(dictation, text: text, reduceMotion: true)
        view.syncState(enabled: false, isHolding: hold.holding, isTranscribing: hold.transcribing)
        #expect(!hold.holding)
        #expect(draft == "initial draft spoken note")
        #expect(view.pressStageForTesting == .idle)

        draft = "edited in full-page editor"
        // Original finger lifts later: must neither overwrite `draft` nor trigger focus tap.
        view.handleTouchEnded(id: touchID, location: CGPoint(x: 130, y: 22), timestamp: 11.2)
        #expect(draft == "edited in full-page editor")
        #expect(!focused)
    }

    @Test func shortFastLeftFlickOnTouchViewCancelsHoldAndPreservesDraft() {
        let dictation = StandInFieldDictation(streamed: "accidental words")
        let hold = ComposerHold()
        var draft = "keep me"
        let text = Binding(get: { draft }, set: { draft = $0 })

        let view = ComposerFieldTouchView(frame: CGRect(x: 0, y: 0, width: 260, height: 44))
        view.events = .init(
            onBegin: { hold.begin(dictation, text: text, reduceMotion: true) },
            onMove: { translation in
                guard hold.holding else { return false }
                hold.translation = translation
                if let outcome = DictationHold.whileHeld(translation) {
                    hold.finish(outcome, dictation, text: text, reduceMotion: true)
                    return false
                }
                return true
            },
            onRelease: { translation, velocity in
                hold.finish(ComposerFieldHold.outcome(releasedAt: translation, velocity: velocity), dictation, text: text, reduceMotion: true)
            },
            onTap: {}
        )
        view.syncState(enabled: true, isHolding: false, isTranscribing: false)

        let token = TouchToken()
        let touchID = ObjectIdentifier(token)
        view.handleTouchBegan(id: touchID, location: CGPoint(x: 180, y: 22), timestamp: 20.000)
        view.fireHoldTimerForTesting()
        #expect(hold.holding)

        // Short fast left flick: only 34 pt (< 100 pt releaseCancelDistance), but in 40 ms (-850 pt/s).
        view.handleTouchMoved(id: touchID, location: CGPoint(x: 178, y: 22), timestamp: 20.300)
        view.handleTouchMoved(id: touchID, location: CGPoint(x: 162, y: 22), timestamp: 20.320)
        view.handleTouchEnded(id: touchID, location: CGPoint(x: 144, y: 22), timestamp: 20.340)

        #expect(!hold.holding)
        #expect(draft == "keep me")
    }

    @Test func scrollDriftBeforeHoldDelayYieldsGestureClaimWithoutFocusingOrDictating() {
        let dictation = StandInFieldDictation(streamed: "unused")
        let hold = ComposerHold()
        var draft = ""
        let text = Binding(get: { draft }, set: { draft = $0 })
        var taps = 0

        let view = ComposerFieldTouchView(frame: CGRect(x: 0, y: 0, width: 260, height: 44))
        view.events = .init(
            onBegin: { hold.begin(dictation, text: text, reduceMotion: true) },
            onTap: { taps += 1 }
        )
        view.syncState(enabled: true, isHolding: false, isTranscribing: false)

        let token = TouchToken()
        let touchID = ObjectIdentifier(token)
        view.handleTouchBegan(id: touchID, location: CGPoint(x: 120, y: 22), timestamp: 30.000)
        // Vertical scroll drag > 16 pt before 220 ms hold delay: claim fails immediately so ScrollView pans.
        view.handleTouchMoved(id: touchID, location: CGPoint(x: 120, y: -4), timestamp: 30.060)
        #expect(view.pressStageForTesting == .spent)
        // The claim yields (`.failed`), but with no real UITouch tracked by the recognizer UIKit resets a failed
        // recognizer to `.possible` at once, so off-device the check is that it never took the touch.
        #expect(view.claimStateForTesting != .began && view.claimStateForTesting != .changed)

        view.fireHoldTimerForTesting()
        #expect(!hold.holding)
        view.handleTouchEnded(id: touchID, location: CGPoint(x: 120, y: -40), timestamp: 30.180)
        #expect(taps == 0)
        #expect(draft.isEmpty)
    }

    @Test func claimDoesNotDelayScreenEdgeNavigationOrDrawerPan() {
        let claim = ComposerFieldClaim()
        let edgePan = UIScreenEdgePanGestureRecognizer()
        let scrollPan = UIPanGestureRecognizer()
        #expect(!claim.shouldBeRequiredToFail(by: edgePan))
        #expect(claim.shouldBeRequiredToFail(by: scrollPan))
    }

    @Test func fieldHoldStreamsThroughHubSpeechServiceAndBlocksTapsWhileTranscribing() async throws {
        let mixed = "帮我 review 一下这个 PR" // i18n-ignore: mixed-language hub dictation transcript
        let dictation = Dictation()
        dictation.sample = "bang wo"
        dictation.permission = { true }
        let socket = FakeVoiceSocket(URLRequest(url: URL(string: "wss://hub.example/api/v1/assistant/dictation")!))
        var handed = false
        dictation.hubSocket = {
            defer { handed = true }
            return handed ? nil : socket
        }
        defer { dictation.stop() }

        var draft = "草稿：" // i18n-ignore
        let text = Binding(get: { draft }, set: { draft = $0 })
        let hold = ComposerHold()
        var taps = 0

        let view = ComposerFieldTouchView(frame: CGRect(x: 0, y: 0, width: 260, height: 44))
        view.events = .init(
            onBegin: { hold.begin(dictation, text: text, reduceMotion: true) },
            onMove: { translation in
                guard hold.holding else { return false }
                hold.translation = translation
                if let outcome = DictationHold.whileHeld(translation) {
                    hold.finish(outcome, dictation, text: text, reduceMotion: true)
                    return false
                }
                return true
            },
            onRelease: { translation, velocity in
                hold.finish(ComposerFieldHold.outcome(releasedAt: translation, velocity: velocity), dictation, text: text, reduceMotion: true)
            },
            onTap: { taps += 1 }
        )
        view.syncState(enabled: true, isHolding: false, isTranscribing: false)

        let holdTouch = TouchToken()
        let holdID = ObjectIdentifier(holdTouch)
        view.handleTouchBegan(id: holdID, location: CGPoint(x: 130, y: 22), timestamp: 40.000)
        view.fireHoldTimerForTesting()
        #expect(hold.holding)

        try await Self.waitUntil { socket.texts.first == HubDictationWire.start }
        socket.deliver(#"{"type":"ready"}"#)
        socket.deliver(#"{"type":"interim","text":"帮我 review"}"#) // i18n-ignore
        try await Self.waitUntil { hold.heard == "帮我 review" } // i18n-ignore
        #expect(dictation.finishesOnHub)

        // Finger lifts cleanly on the bar: enters `hold.transcribing` waiting for Hub's final sentence.
        view.handleTouchEnded(id: holdID, location: CGPoint(x: 132, y: 22), timestamp: 40.900)
        view.syncState(enabled: true, isHolding: hold.holding, isTranscribing: hold.transcribing)
        #expect(hold.transcribing && !hold.holding)

        // A stray tap while "Transcribing…" is settling must not raise the keyboard or start a second hold.
        let strayTap = TouchToken()
        let strayID = ObjectIdentifier(strayTap)
        view.handleTouchBegan(id: strayID, location: CGPoint(x: 130, y: 22), timestamp: 40.950)
        view.handleTouchEnded(id: strayID, location: CGPoint(x: 130, y: 22), timestamp: 41.000)
        #expect(taps == 0)

        try await Self.waitUntil { socket.texts.last == HubDictationWire.stop }
        socket.deliver(#"{"type":"sentence","text":"\#(mixed)"}"#)
        socket.deliver(#"{"type":"done"}"#)
        try await Self.waitUntil { !hold.transcribing }

        #expect(draft == "草稿： " + mixed) // i18n-ignore
        #expect(!dictation.isListening)
    }

    private static func waitUntil(seconds: Duration = .seconds(3), _ condition: () -> Bool) async throws {
        let deadline = ContinuousClock.now + seconds
        while ContinuousClock.now < deadline {
            if condition() { return }
            try await Task.sleep(for: .milliseconds(10))
        }
        Issue.record("timed out waiting for hub dictation state")
        throw CancellationError()
    }
}

@MainActor
private final class StandInFieldDictation: DictationStarting {
    var heard: String
    private let streamed: String
    private let failure: String?
    private let refusal: String?
    private(set) var starts = 0
    private(set) var stops: [Bool] = []

    var callRefusal: String? { refusal }

    init(streamed: String = "", failure: String? = nil, refusal: String? = nil) {
        self.heard = streamed
        self.streamed = streamed
        self.failure = failure
        self.refusal = refusal
    }

    func start(hints: [String], update: @escaping (String) -> Void, failed: @escaping (String) -> Void) {
        starts += 1
        if let failure {
            failed(failure)
            return
        }
        heard = streamed
        if !streamed.isEmpty { update(streamed) }
    }

    func finish(settling: Bool) async -> String { heard }

    func stop(settling: Bool) {
        stops.append(settling)
    }
}
#endif
