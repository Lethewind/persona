#if os(iOS)
import BeautifulUI
import SwiftUI
import UIKit
import UIKit.UIGestureRecognizerSubclass

nonisolated extension Theme {
    /// Opt-in press-and-hold on the unfocused composer input field (`ComposerFieldHoldCatcher`, #32910):
    /// a short stationary tap focuses the field, while holding dictates through `ComposerHold`. The gesture
    /// does not change the floating composer’s glass, layout, or controls.
    enum FieldHold {
        /// Maximum finger drift in points while waiting for a field press to become a hold (or count as a tap).
        static let tapSlop: CGFloat = 16
        /// How long a press on the unfocused field waits before starting a hold (`ComposerFieldPress`):
        /// snappier than the trailing mic's `Theme.Hold.delay` because a tap on the field only focuses it.
        static let delay: Duration = .milliseconds(220)
        /// Rolling window in seconds used to estimate finger release velocity for short left flicks.
        static let velocityWindow: TimeInterval = 0.12
        /// Maximum pause in seconds between the last move sample and lift before prior velocity decays to zero.
        static let velocityStaleAfter: TimeInterval = 0.10
        /// Minimum elapsed sample span in seconds required for a stable velocity estimate.
        static let velocityMinSpan: TimeInterval = 0.008
    }
}

/// Pure rules and preference keys for opt-in press-and-hold dictation on the unfocused composer field (#32910).
nonisolated enum ComposerFieldHold {
    /// Device-local preference key (`@StoredValue`), off by default so fresh installs keep the single-mic default.
    static let enabledKey = "ui.holdFieldToTranscribe"
    static let enabledByDefault = false

    /// True while a touch has stayed close enough to its touch-down point to count as a tap or start a hold.
    static func withinTapSlop(_ translation: CGSize) -> Bool {
        hypot(translation.width, translation.height) <= Theme.FieldHold.tapSlop
    }

    /// Evaluates what lifting a field hold at `translation` (from where the hold began) with `velocity` (in pt/s) does,
    /// sharing the trailing mic's `DictationHold.onRelease` distance and flick-speed thresholds.
    static func outcome(releasedAt translation: CGSize, velocity: CGSize = .zero) -> DictationHold.Outcome {
        DictationHold.onRelease(translation, velocity: velocity)
    }
}

/// Bounded rolling-window touch velocity estimator in points per second (`ComposerFieldTouchView`, #27743 / #32910).
/// Negative `width` indicates leftward motion, matching `DragGesture` and `DictationHold.onRelease`.
nonisolated struct ComposerFieldVelocityTracker: Equatable, Sendable {
    struct Sample: Equatable, Sendable {
        var point: CGPoint
        var time: TimeInterval
    }

    private static let maxSamples = 16
    private(set) var samples: [Sample] = []

    mutating func reset() {
        samples.removeAll(keepingCapacity: true)
    }

    mutating func record(_ point: CGPoint, at time: TimeInterval) {
        if let last = samples.last {
            if time < last.time {
                samples.removeAll(keepingCapacity: true)
            } else if time - last.time > Theme.FieldHold.velocityStaleAfter {
                // Finger paused stationary before moving/lifting again: discard pre-pause motion.
                samples.removeAll(keepingCapacity: true)
                samples.append(last)
            }
        }
        samples.append(Sample(point: point, time: time))
        let cutoff = time - Theme.FieldHold.velocityWindow
        while samples.count > 2, let first = samples.first, first.time < cutoff {
            samples.removeFirst()
        }
        if samples.count > Self.maxSamples {
            samples.removeFirst(samples.count - Self.maxSamples)
        }
    }

    /// Records the lift sample and returns the estimated release velocity in points per second.
    mutating func velocity(endingAt point: CGPoint, time: TimeInterval) -> CGSize {
        if let last = samples.last, time - last.time > Theme.FieldHold.velocityStaleAfter {
            let dt = time - last.time
            reset()
            guard dt >= Theme.FieldHold.velocityMinSpan else { return .zero }
            return CGSize(width: (point.x - last.point.x) / dt, height: (point.y - last.point.y) / dt)
        }
        record(point, at: time)
        let cutoff = time - Theme.FieldHold.velocityWindow
        let windowSamples = samples.filter { $0.time >= cutoff }
        guard let first = windowSamples.first ?? samples.first,
              let last = windowSamples.last ?? samples.last else {
            return .zero
        }
        let dt = last.time - first.time
        guard dt >= Theme.FieldHold.velocityMinSpan else { return .zero }
        return CGSize(
            width: (last.point.x - first.point.x) / dt,
            height: (last.point.y - first.point.y) / dt
        )
    }
}

/// Pure state machine for one touch on the unfocused composer field (`ComposerFieldHoldCatcher`):
/// `.pressed` on touch-down, `.holding` once `Theme.FieldHold.delay` passes inside `tapSlop`, `.tap` when lifted
/// sooner inside `tapSlop`, and `.spent` once it drifts out of `tapSlop` before the delay, is refused, or finishes
/// mid-slide via `DictationHold.whileHeld`.
nonisolated struct ComposerFieldPress: Equatable, Sendable {
    enum Stage: Equatable, Sendable {
        case idle
        /// Finger is down inside `tapSlop`, waiting for `Theme.FieldHold.delay`.
        case pressed
        /// Past the hold delay: `ComposerHold` is listening and tracks finger translation from `origin`.
        case holding
        /// Drifted out of `tapSlop` before the delay, refused, or already cancelled mid-slide: lifting does nothing.
        case spent
    }

    /// Action to run when the touch lifts or is cancelled by the system.
    enum Outcome: Equatable, Sendable {
        case none
        /// Short stationary press: focus the composer input field and raise the keyboard.
        case tap
        /// Finish the active hold at `translation` (from `origin`) with `velocity` (in pt/s).
        case release(translation: CGSize, velocity: CGSize)
    }

    static let idle = ComposerFieldPress(stage: .idle, translation: .zero, origin: .zero)

    private(set) var stage: Stage
    private(set) var translation: CGSize
    /// Finger translation at the moment the hold began; slide-to-cancel counts from here.
    private(set) var origin: CGSize

    /// True while the press is still eligible to become a hold or is actively holding.
    var isActive: Bool { stage == .pressed || stage == .holding }
    /// True while a touch is currently tracked from down to lift.
    var isTracking: Bool { stage != .idle }

    mutating func down() {
        self = Self.idle
        stage = .pressed
    }

    /// Updates finger translation from the touch-down point; returns translation from `origin` while holding.
    mutating func move(_ to: CGSize) -> CGSize? {
        translation = to
        switch stage {
        case .pressed:
            if !ComposerFieldHold.withinTapSlop(to) { stage = .spent }
            return nil
        case .holding:
            return holdTranslation
        case .idle, .spent:
            return nil
        }
    }

    /// Called when `Theme.FieldHold.delay` elapses: returns `true` when the press should start a hold now.
    mutating func holdDue() -> Bool {
        guard stage == .pressed, ComposerFieldHold.withinTapSlop(translation) else { return false }
        origin = translation
        return true
    }

    /// Records whether `ComposerHold.begin` accepted the hold (false during a live phone call or active settle).
    mutating func began(_ ok: Bool) {
        guard stage == .pressed else { return }
        stage = ok ? .holding : .spent
    }

    /// Marks an active hold as already decided mid-slide (`DictationHold.whileHeld`), so lifting later does nothing.
    mutating func markFinishedWhileHeld() {
        if stage == .holding { stage = .spent }
    }

    mutating func up(_ at: CGSize, velocity: CGSize = .zero) -> Outcome {
        translation = at
        let outcome: Outcome = switch stage {
        case .pressed:
            ComposerFieldHold.withinTapSlop(at) ? .tap : .none
        case .holding:
            .release(translation: holdTranslation, velocity: velocity)
        case .idle, .spent:
            .none
        }
        self = Self.idle
        return outcome
    }

    /// System touch cancellation (`touchesCancelled`, window detach): ends an active hold at the last known position.
    mutating func cancel() -> Outcome {
        let outcome: Outcome = stage == .holding ? .release(translation: holdTranslation, velocity: .zero) : .none
        self = Self.idle
        return outcome
    }

    /// Silent abort when another composer surface takes over mid-touch (e.g. `enlarge()` opening `ComposerPageEditor`,
    /// which already called `ComposerHold.close`): drops tracking without emitting `.tap` or `.release`.
    mutating func abort() {
        self = Self.idle
    }

    private var holdTranslation: CGSize {
        CGSize(width: translation.width - origin.width, height: translation.height - origin.height)
    }
}

/// Invisible UIKit touch catcher mounted over the unfocused composer field only when `ComposerFieldHold` is enabled
/// (#32910). The catcher draws nothing. `ShellComposerBar` may show the hold prompt in the existing placeholder
/// slot when the field is empty, idle, and unfocused; a contextual queue or suggestion prompt takes priority.
/// While focused, `enabled` is false and every touch passes straight through to `BoundedComposerEditor`'s `UITextView`
/// for caret placement, text selection, and the paste callout.
struct ComposerFieldHoldCatcher: View {
    var enabled: Bool
    let hold: ComposerHold
    let dictation: Dictation
    @Binding var text: String
    var hints: () -> [String]
    var tap: () -> Void

    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    var body: some View {
        ComposerFieldTouchLayer(
            enabled: enabled,
            isHolding: hold.holding,
            isTranscribing: hold.transcribing,
            events: events
        )
        .accessibilityHidden(true)
    }

    private var events: ComposerFieldTouchView.Events {
        let hold = hold, dictation = dictation, text = $text, hints = hints, reduceMotion = reduceMotion, tap = tap
        return ComposerFieldTouchView.Events(
            onBegin: {
                hold.begin(dictation, text: text, hints: hints(), reduceMotion: reduceMotion)
            },
            onMove: { translation in
                guard hold.holding else { return false }
                hold.translation = translation
                if let outcome = DictationHold.whileHeld(translation) {
                    hold.finish(outcome, dictation, text: text, reduceMotion: reduceMotion)
                    return false
                }
                return true
            },
            onRelease: { translation, velocity in
                let outcome = ComposerFieldHold.outcome(releasedAt: translation, velocity: velocity)
                hold.finish(outcome, dictation, text: text, reduceMotion: reduceMotion)
            },
            onTap: tap
        )
    }
}

private struct ComposerFieldTouchLayer: UIViewRepresentable {
    var enabled: Bool
    var isHolding: Bool
    var isTranscribing: Bool
    var events: ComposerFieldTouchView.Events

    func makeUIView(context: Context) -> ComposerFieldTouchView {
        ComposerFieldTouchView(frame: .zero)
    }

    func updateUIView(_ view: ComposerFieldTouchView, context: Context) {
        view.events = events
        view.syncState(enabled: enabled, isHolding: isHolding, isTranscribing: isTranscribing)
    }

    static func dismantleUIView(_ view: ComposerFieldTouchView, coordinator: ()) {
        view.cancelTouch()
    }
}

/// Clear UIKit touch surface driving `ComposerFieldPress`, `ComposerFieldVelocityTracker`, and `ComposerFieldClaim`.
final class ComposerFieldTouchView: UIView {
    struct Events {
        /// Starts the hold; returns `false` when refused (live phone call or active transcription settle).
        var onBegin: () -> Bool = { false }
        /// Updates finger translation while held; returns `false` when the hold ended mid-slide (`whileHeld` cancel).
        var onMove: (CGSize) -> Bool = { _ in true }
        var onRelease: (CGSize, CGSize) -> Void = { _, _ in }
        var onTap: () -> Void = {}
    }

    var events = Events()
    private(set) var enabled = false
    private(set) var isHolding = false
    private(set) var isTranscribing = false

    private var press = ComposerFieldPress.idle
    private var velocityTracker = ComposerFieldVelocityTracker()
    /// Arbitrates against surrounding gesture recognizers (chat scroll pan, background focus tap):
    /// they wait while a stationary press may become a hold, proceed seamlessly if the finger drifts past `tapSlop`
    /// before `delay`, and fail once a hold takes ownership so slide-left-to-cancel is never stolen mid-drag.
    private let claim = ComposerFieldClaim()
    private weak var touch: UITouch?
    private var activeTouchID: ObjectIdentifier?
    private var start: CGPoint = .zero
    private var timer: Task<Void, Never>?

    var pressStageForTesting: ComposerFieldPress.Stage { press.stage }
    var claimStateForTesting: UIGestureRecognizer.State { claim.state }

    override init(frame: CGRect) {
        super.init(frame: frame)
        backgroundColor = .clear
        isOpaque = false
        isMultipleTouchEnabled = false
        isAccessibilityElement = false
        addGestureRecognizer(claim)
        syncInteraction()
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) { fatalError("init(coder:) is not used") }

    /// Synchronizes external composer state. When another surface takes over (`enabled == false`, such as `enlarge()`
    /// opening `ComposerPageEditor`, focusing the keyboard, or opening `DictationBar`), or when `isHolding` ends
    /// externally while `press.stage == .holding`, any active touch is aborted immediately so a later finger lift
    /// cannot overwrite full-page editor edits or raise the keyboard (#27743).
    func syncState(enabled: Bool, isHolding: Bool, isTranscribing: Bool) {
        let wasHoldingStage = press.stage == .holding
        self.isHolding = isHolding
        self.isTranscribing = isTranscribing
        self.enabled = enabled
        if !enabled, press.isTracking {
            abortTouch()
            return
        }
        if wasHoldingStage, !isHolding {
            abortTouch()
            return
        }
        syncInteraction()
    }

    override func touchesBegan(_ touches: Set<UITouch>, with event: UIEvent?) {
        guard touch == nil, let first = touches.first else { return }
        handleTouchBegan(id: ObjectIdentifier(first), touch: first, location: first.location(in: nil), timestamp: first.timestamp)
    }

    override func touchesMoved(_ touches: Set<UITouch>, with event: UIEvent?) {
        guard let touch, touches.contains(touch) else { return }
        handleTouchMoved(id: ObjectIdentifier(touch), location: touch.location(in: nil), timestamp: touch.timestamp)
    }

    override func touchesEnded(_ touches: Set<UITouch>, with event: UIEvent?) {
        guard let touch, touches.contains(touch) else { return }
        handleTouchEnded(id: ObjectIdentifier(touch), location: touch.location(in: nil), timestamp: touch.timestamp)
    }

    override func touchesCancelled(_ touches: Set<UITouch>, with event: UIEvent?) {
        guard let touch, touches.contains(touch) else { return }
        handleTouchCancelled(id: ObjectIdentifier(touch))
    }

    override func didMoveToWindow() {
        super.didMoveToWindow()
        if window == nil { cancelTouch() }
    }

    /// System teardown (`didMoveToWindow` / `dismantleUIView`): ends an active hold cleanly at its last position.
    func cancelTouch() {
        guard activeTouchID != nil else { return }
        finish(press.cancel())
    }

    /// External takeover (`enlarge()`, focus change, setting disabled): drops touch tracking silently.
    func abortTouch() {
        guard activeTouchID != nil || press.isTracking else {
            syncInteraction()
            return
        }
        timer?.cancel()
        timer = nil
        touch = nil
        activeTouchID = nil
        press.abort()
        velocityTracker.reset()
        claim.abort()
        syncInteraction()
    }

    // MARK: - Deterministic touch entry points (used directly by UIKit touches and unit tests)

    func handleTouchBegan(id: ObjectIdentifier, touch: UITouch? = nil, location: CGPoint, timestamp: TimeInterval) {
        guard enabled, !isHolding, !isTranscribing, activeTouchID == nil else { return }
        self.touch = touch
        activeTouchID = id
        start = location
        velocityTracker.reset()
        velocityTracker.record(location, at: timestamp)
        press.down()
        syncInteraction()
        let delay = Theme.FieldHold.delay
        timer?.cancel()
        timer = Task { @MainActor [weak self] in
            guard (try? await Task.sleep(for: delay)) != nil else { return }
            self?.holdDue(for: id)
        }
    }

    func handleTouchMoved(id: ObjectIdentifier, location: CGPoint, timestamp: TimeInterval) {
        guard activeTouchID == id else { return }
        velocityTracker.record(location, at: timestamp)
        let wasActive = press.isActive
        let delta = CGSize(width: location.x - start.x, height: location.y - start.y)
        if let holdDelta = press.move(delta) {
            if !events.onMove(holdDelta) {
                press.markFinishedWhileHeld()
            }
        }
        if wasActive, press.stage == .spent, claim.state == .possible {
            timer?.cancel()
            timer = nil
            claim.yield()
        }
    }

    func handleTouchEnded(id: ObjectIdentifier, location: CGPoint, timestamp: TimeInterval) {
        guard activeTouchID == id else { return }
        let delta = CGSize(width: location.x - start.x, height: location.y - start.y)
        let velocity = velocityTracker.velocity(endingAt: location, time: timestamp)
        finish(press.up(delta, velocity: velocity))
    }

    func handleTouchCancelled(id: ObjectIdentifier) {
        guard activeTouchID == id else { return }
        finish(press.cancel())
    }

    /// Triggers the hold transition when `Theme.FieldHold.delay` elapses (exposed for deterministic unit tests).
    func fireHoldTimerForTesting() {
        guard let id = activeTouchID else { return }
        timer?.cancel()
        timer = nil
        holdDue(for: id)
    }

    private func holdDue(for id: ObjectIdentifier) {
        guard activeTouchID == id, enabled, !isTranscribing, press.holdDue() else { return }
        let started = events.onBegin()
        press.began(started)
        if press.stage == .holding {
            isHolding = true
            claim.take()
        } else {
            claim.yield()
        }
    }

    private func finish(_ outcome: ComposerFieldPress.Outcome) {
        timer?.cancel()
        timer = nil
        touch = nil
        activeTouchID = nil
        velocityTracker.reset()
        claim.done()
        syncInteraction()
        switch outcome {
        case .none:
            break
        case .tap:
            if enabled, !isHolding, !isTranscribing {
                events.onTap()
            }
        case .release(let translation, let velocity):
            isHolding = false
            events.onRelease(translation, velocity)
        }
    }

    private func syncInteraction() {
        isUserInteractionEnabled = enabled
    }
}

/// Gesture-arbitration recognizer attached to `ComposerFieldTouchView`:
/// surrounding recognizers (scroll pan, background tap) wait while `state == .possible` during the initial
/// `220 ms` / `16 pt` window, proceed seamlessly when `yield()` fails on a quick drift or tap, and give way
/// when `take()` transitions to `.began` for an active hold so slide-to-cancel is never stolen mid-gesture.
/// Screen-edge navigation/drawer pans (`UIScreenEdgePanGestureRecognizer`) are never delayed.
final class ComposerFieldClaim: UIGestureRecognizer {
    override init(target: Any?, action: Selector?) {
        super.init(target: target, action: action)
        cancelsTouchesInView = false
        delaysTouchesBegan = false
        delaysTouchesEnded = false
    }

    convenience init() { self.init(target: nil, action: nil) }

    func take() {
        if state == .possible { state = .began }
    }

    func yield() {
        if state == .possible { state = .failed }
    }

    func abort() {
        switch state {
        case .began, .changed: state = .cancelled
        case .possible: state = .failed
        default: break
        }
    }

    func done() {
        switch state {
        case .began, .changed: state = .ended
        case .possible: state = .failed
        default: break
        }
    }

    override func touchesMoved(_ touches: Set<UITouch>, with event: UIEvent) {
        if state == .began || state == .changed { state = .changed }
    }

    override func touchesEnded(_ touches: Set<UITouch>, with event: UIEvent) {
        done()
    }

    override func touchesCancelled(_ touches: Set<UITouch>, with event: UIEvent) {
        abort()
    }

    override func shouldBeRequiredToFail(by other: UIGestureRecognizer) -> Bool {
        if other is UIScreenEdgePanGestureRecognizer { return false }
        return true
    }

    override func canBePrevented(by other: UIGestureRecognizer) -> Bool {
        false
    }
}
#endif
