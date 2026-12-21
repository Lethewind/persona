import QuartzCore
import UIKit

/// A fixed number of the newest values, oldest first: older ones are dropped and counted.
nonisolated struct DevRing<Element> {
    let capacity: Int
    private var storage: [Element] = []
    private var head = 0
    /// How many values were dropped to make room.
    private(set) var dropped = 0

    init(capacity: Int) {
        precondition(capacity > 0)
        self.capacity = capacity
        storage.reserveCapacity(capacity)
    }

    var count: Int { storage.count }
    var isEmpty: Bool { storage.isEmpty }

    mutating func append(_ value: Element) {
        if storage.count < capacity {
            storage.append(value)
        } else {
            storage[head] = value
            head = (head + 1) % capacity
            dropped += 1
        }
    }

    /// The values kept, oldest first.
    var elements: [Element] { Array(storage[head...] + storage[..<head]) }

    mutating func removeAll() {
        storage.removeAll(keepingCapacity: true)
        head = 0
        dropped = 0
    }
}

/// One moment of a text-selection drag, in points: where the finger, the page and the selection's handles were. Numbers
/// and yes / no only, so nothing a page shows can be recorded.
nonisolated struct DevSelectionSample: Equatable, Sendable {
    struct Box: Equatable, Sendable {
        var x: Double, y: Double, width: Double, height: Double

        init(_ r: CGRect) {
            x = Self.round(r.minX); y = Self.round(r.minY); width = Self.round(r.width); height = Self.round(r.height)
        }

        /// `r` as a box, or nil when it is no frame (null, infinite or not a number).
        static func of(_ r: CGRect) -> Box? {
            guard !r.isNull, !r.isInfinite, r.minX.isFinite, r.minY.isFinite, r.width.isFinite, r.height.isFinite else { return nil }
            return Box(r)
        }

        var json: [Double] { [x, y, width, height] }
        /// To a tenth of a point; what is not a number is 0 (JSON has no NaN or infinity).
        static func round(_ v: CGFloat) -> Double { v.isFinite ? (Double(v) * 10).rounded() / 10 : 0 }
    }

    /// Milliseconds since the drag began.
    var ms: Int
    /// The finger is still down.
    var touching: Bool
    /// The finger in the window.
    var fingerX: Double
    var fingerY: Double
    /// The page's scroll view (the outermost one around the handle that scrolls up and down): its offset, content height,
    /// visible height and adjusted insets, its frame in the window, and whether a finger is on it, it is being dragged or
    /// it is coasting.
    var offsetY: Double
    var contentHeight: Double
    var viewHeight: Double
    var insetTop: Double
    var insetBottom: Double
    var scroll: Box?
    var tracking: Bool
    var dragging: Bool
    var decelerating: Bool
    /// The window's safe area.
    var safeTop: Double
    var safeBottom: Double
    /// In the window, while shown: the handle the finger took (the same one all through the drag), the selection's other
    /// handle, the loupe and the tab bar.
    var handle: Box?
    var otherHandle: Box?
    var loupe: Box?
    var tabBar: Box?

    /// The columns of `json`, in order (`samples` in a `selection_drag` line).
    static let columns = ["ms", "touching", "finger_x", "finger_y", "offset_y", "content_height", "view_height", "inset_top",
                          "inset_bottom", "scroll", "tracking", "dragging", "decelerating", "safe_top", "safe_bottom", "handle",
                          "other_handle", "loupe", "tab_bar"]

    var json: [Any] {
        func box(_ b: Box?) -> Any { b.map { $0.json as Any } ?? NSNull() }
        return [ms, touching, fingerX, fingerY, offsetY, contentHeight, viewHeight, insetTop, insetBottom, box(scroll), tracking,
                dragging, decelerating, safeTop, safeBottom, box(handle), box(otherHandle), box(loupe), box(tabBar)]
    }
}

/// Developing Persona's selection-drift probe: while the switch is on, a drag of a text selection's handle is sampled
/// about 30 times a second, from the touch until a moment after the finger lifts, and written as one `selection_drag`
/// line (docs/operations/developing-persona.md). It is for a page that scrolls by itself while a handle is dragged: the
/// line says whether the finger stayed still while the page moved, where the handle taken and the other one were, where
/// the loupe was, whether the content's height changed as it moved, and the insets and tab bar around it.
///
/// What it records is geometry only: no text of the page or the selection, no view's content, no class name.
///
/// Off, nothing of it exists: no recognizer on any window, no display link (`DevMode` starts and stops it with the
/// recording). On, a touch that starts looks through its window's shown views once for a selection handle near it; only
/// a touch on one goes further.
@MainActor final class DevSelectionProbe {
    /// What a finished drag writes: the line's fields.
    typealias Write = @Sendable (_ fields: [String: Any]) -> Void

    /// The view a drag's samples are read from: a list (collection or table view) or any other scroll view.
    enum Host: String, CaseIterable, Sendable { case list, stack, none }

    struct Tuning: Sendable {
        /// Samples a second.
        var rate = 30
        /// The most samples one drag keeps (the newest): 30 s at 30 a second.
        var capacity = 900
        /// How long sampling goes on after the finger lifts: a page that keeps moving shows in it.
        var tail: TimeInterval = 1.5
        /// How far from a handle's frame a touch may start and still drag it.
        var reach: CGFloat = 30
        /// The longest a drag is followed: one whose lift never comes (a touch the system dropped) is written then.
        var longest: TimeInterval = 120
    }

    static let shared = DevSelectionProbe()

    private(set) var isEnabled = false
    private var tuning = Tuning()
    private var write: Write?
    private var watched: [ObjectIdentifier: Watched] = [:]
    private var observers: [NSObjectProtocol] = []
    private var episode: Episode?
    private var link: CADisplayLink?

    /// A window and its watcher, both held weakly: a window that closes is not kept for the probe.
    private struct Watched {
        weak var window: UIWindow?
        weak var watcher: Watcher?
    }

    /// One drag under way: what it samples and where.
    private struct Episode {
        weak var window: UIWindow?
        weak var scroll: UIScrollView?
        /// The handle the finger took, followed all through the drag, and the selection's other handles.
        weak var handle: UIView?
        var others: [Weak]
        weak var loupe: UIView?
        weak var tabBar: UIView?
        var host: Host
        var began: CFTimeInterval
        var lifted: CFTimeInterval?
        var finger: CGPoint
        var samples: DevRing<DevSelectionSample>
        var lastLoupeSearch: CFTimeInterval = -.infinity
    }

    private struct Weak { weak var view: UIView? }

    init() {}

    /// Watches every window of the app's scenes from now on (on: the switch turned on). Again while on: nothing.
    func start(tuning: Tuning = Tuning(), write: @escaping Write) {
        guard !isEnabled else { return }
        isEnabled = true
        self.tuning = tuning
        self.write = write
        for scene in UIApplication.shared.connectedScenes {
            for window in (scene as? UIWindowScene)?.windows ?? [] { watch(window) }
        }
        // A window that comes later (an alert's, a sheet's, another scene's) is watched once it shows or becomes key.
        for name in [UIWindow.didBecomeVisibleNotification, UIWindow.didBecomeKeyNotification] {
            observers.append(NotificationCenter.default.addObserver(forName: name, object: nil, queue: .main) { [weak self] note in
                let window = note.object as? UIWindow
                MainActor.assumeIsolated { if let window { self?.watch(window) } }
            })
        }
    }

    /// Stops watching and drops a drag under way without writing it.
    func stop() {
        guard isEnabled else { return }
        isEnabled = false
        for o in observers { NotificationCenter.default.removeObserver(o) }
        observers = []
        for w in watched.values {
            if let window = w.window, let watcher = w.watcher { window.removeGestureRecognizer(watcher) }
        }
        watched = [:]
        endSampling()
        episode = nil
        write = nil
    }

    /// The windows it watches that are still there (tests).
    var watchedWindows: Int { watched.values.filter { $0.window != nil }.count }

    /// A display link is sampling a drag (tests).
    var isSampling: Bool { link != nil }

    /// Adds the watcher to `window` (once), forgetting windows that have gone.
    func watch(_ window: UIWindow) {
        guard isEnabled else { return }
        watched = watched.filter { $0.value.window != nil }
        guard watched[ObjectIdentifier(window)]?.watcher == nil else { return }
        let watcher = Watcher(probe: self)
        window.addGestureRecognizer(watcher)
        watched[ObjectIdentifier(window)] = Watched(window: window, watcher: watcher)
    }

    // MARK: A drag

    /// A finger came down at `point` in `window`. With a shown selection handle within reach it starts a drag of the
    /// nearest one and is true; a drag still held (in any window) keeps the probe, one in its tail is written first.
    @discardableResult
    func touchBegan(at point: CGPoint, in window: UIWindow, now: CFTimeInterval = CACurrentMediaTime()) -> Bool {
        guard isEnabled else { return false }
        if let e = episode, e.lifted == nil { return false }
        let seen = Self.look(in: window, around: point)
        let reach = tuning.reach
        let near = seen.handles.filter { $0.convert($0.bounds, to: window).insetBy(dx: -reach, dy: -reach).contains(point) }
        guard let taken = near.min(by: { Self.distance($0, point, in: window) < Self.distance($1, point, in: window) }) else {
            return false
        }
        if let e = episode { finish(e, now: now) }
        let scroll = Self.scrollView(above: taken) ?? seen.scrolls.first
        let host: Host = switch scroll {
        case is UICollectionView, is UITableView: .list
        case .some: .stack
        case .none: .none
        }
        episode = Episode(window: window, scroll: scroll, handle: taken,
                          others: seen.handles.filter { $0 !== taken }.map { Weak(view: $0) }, tabBar: seen.tabBar,
                          host: host, began: now, finger: point, samples: DevRing(capacity: tuning.capacity))
        sample(now: now)
        startSampling()
        return true
    }

    /// The finger of the drag under way moved to `point` in `window`. A touch in another window, or one after the lift,
    /// is not that finger.
    func touchMoved(to point: CGPoint, in window: UIWindow) {
        guard let e = episode, e.lifted == nil, e.window === window else { return }
        episode?.finger = point
    }

    /// The drag's finger lifted in `window` (or its touch was cancelled): sampling goes on for `Tuning.tail`, then the
    /// line is written. Another window's lift is not this drag's.
    func touchEnded(in window: UIWindow, now: CFTimeInterval = CACurrentMediaTime()) {
        guard let e = episode, e.lifted == nil, e.window === window else { return }
        episode?.lifted = now
    }

    /// Takes one sample; writes the drag once its tail is over, its window has gone, or it has run `Tuning.longest`.
    func sample(now: CFTimeInterval = CACurrentMediaTime()) {
        guard isEnabled, var e = episode else { return }
        guard let window = e.window, now - (e.lifted ?? now) < tuning.tail, now - e.began < tuning.longest else {
            finish(e, now: now)
            return
        }
        if !(e.loupe.map(Self.shows) ?? false), now - e.lastLoupeSearch >= 0.2 {
            e.lastLoupeSearch = now
            e.loupe = Self.loupe(near: window)
        }
        let scroll = e.scroll
        let r = DevSelectionSample.Box.round
        func box(_ v: UIView?) -> DevSelectionSample.Box? {
            guard let v, Self.shows(v) else { return nil }
            return .of(v.convert(v.bounds, to: window))
        }
        e.samples.append(DevSelectionSample(
            ms: Int(((now - e.began) * 1000).rounded()), touching: e.lifted == nil,
            fingerX: r(e.finger.x), fingerY: r(e.finger.y),
            offsetY: r(scroll?.contentOffset.y ?? 0), contentHeight: r(scroll?.contentSize.height ?? 0),
            viewHeight: r(scroll?.bounds.height ?? 0),
            insetTop: r(scroll?.adjustedContentInset.top ?? 0), insetBottom: r(scroll?.adjustedContentInset.bottom ?? 0),
            scroll: box(scroll), tracking: scroll?.isTracking ?? false, dragging: scroll?.isDragging ?? false,
            decelerating: scroll?.isDecelerating ?? false,
            safeTop: r(window.safeAreaInsets.top), safeBottom: r(window.safeAreaInsets.bottom),
            handle: box(e.handle), otherHandle: box(e.others.lazy.compactMap(\.view).first(where: Self.shows)),
            loupe: box(e.loupe), tabBar: box(e.tabBar)))
        episode = e
    }

    /// The line a drag writes: its host, how long it lasted, how many samples were dropped, and the samples.
    static func fields(host: Host, samples: DevRing<DevSelectionSample>, durationMs: Int) -> [String: Any] {
        ["host": host.rawValue, "duration_ms": durationMs, "dropped": samples.dropped,
         "columns": DevSelectionSample.columns, "samples": samples.elements.map(\.json)]
    }

    private func finish(_ e: Episode, now: CFTimeInterval) {
        endSampling()
        episode = nil
        guard !e.samples.isEmpty else { return }
        write?(Self.fields(host: e.host, samples: e.samples, durationMs: Int(((now - e.began) * 1000).rounded())))
    }

    private func startSampling() {
        guard link == nil else { return }
        let link = CADisplayLink(target: Tick(probe: self), selector: #selector(Tick.fire(_:)))
        let rate = Float(tuning.rate)
        link.preferredFrameRateRange = CAFrameRateRange(minimum: rate, maximum: rate, preferred: rate)
        link.add(to: .main, forMode: .common)
        self.link = link
    }

    private func endSampling() {
        link?.invalidate()
        link = nil
    }

    // MARK: Finding the views

    /// What one walk of a window's shown views finds: its selection handles, the scroll views that scroll up and down
    /// with the point in them (outermost and frontmost first) and its tab bar.
    private struct Seen {
        var handles: [UIView] = []
        var scrolls: [UIScrollView] = []
        var tabBar: UITabBar?
    }

    private static func look(in window: UIWindow, around point: CGPoint) -> Seen {
        var seen = Seen()
        walk(window) { v in
            if isHandle(v) {
                guard !v.bounds.isEmpty else { return .into }
                seen.handles.append(v)
                return .over // its parts are not handles of their own
            }
            if let bar = v as? UITabBar {
                if seen.tabBar == nil { seen.tabBar = bar }
                return .over
            }
            if let s = v as? UIScrollView, scrollsUpAndDown(s), s.convert(s.bounds, to: window).contains(point) {
                seen.scrolls.append(s)
            }
            return .into
        }
        return seen
    }

    private static var loupeKinds: [ObjectIdentifier: Bool] = [:]

    /// A selection handle the system draws: a `UITextSelectionHandleView` (the stem and knob of one end of a
    /// selection), or a view carrying the system's grabber identifier; never by its text or its class's name, so the
    /// container a text view keeps its handles in is not one.
    static func isHandle(_ v: UIView) -> Bool {
        if v is UITextSelectionHandleView { return true }
        return v.accessibilityIdentifier?.hasPrefix("com.apple.text.grabber") ?? false
    }

    /// The text loupe the system shows while a handle is dragged (what a kind of view is gets worked out once).
    static func isLoupe(_ v: UIView) -> Bool {
        let kind = ObjectIdentifier(type(of: v))
        if let known = loupeKinds[kind] { return known }
        let isOne = NSStringFromClass(type(of: v)).contains("Loupe")
        loupeKinds[kind] = isOne
        return isOne
    }

    /// The loupe in any shown window of `window`'s scene (the system may draw it in a window of its own).
    private static func loupe(near window: UIWindow) -> UIView? {
        var found: UIView?
        for w in window.windowScene?.windows.filter({ !$0.isHidden }) ?? [window] where found == nil {
            walk(w) { v in
                guard isLoupe(v), !v.bounds.isEmpty else { return .into }
                found = v
                return .stop
            }
        }
        return found
    }

    /// A scroll view a person can move up and down: scrolling is on and its content is taller than it (or it always
    /// bounces). A text view that does not scroll, or a row scrolling sideways, is not one.
    static func scrollsUpAndDown(_ s: UIScrollView) -> Bool {
        s.isScrollEnabled && (s.contentSize.height > s.bounds.height + 1 || s.alwaysBounceVertical)
    }

    /// The outermost scroll view around `view` that moves up and down: the page, not a card's text inside it. Nil when
    /// a view around it is hidden.
    static func scrollView(above view: UIView) -> UIScrollView? {
        var outer: UIScrollView?
        var next = view.superview
        while let v = next, !(v is UIWindow) {
            if v.isHidden || v.alpha <= 0.01 { return nil }
            if let s = v as? UIScrollView, scrollsUpAndDown(s) { outer = s }
            next = v.superview
        }
        return outer
    }

    /// The outermost, frontmost shown scroll view that moves up and down and holds `point` (the handles may be drawn
    /// outside the page's scroll view).
    static func scrollView(at point: CGPoint, in window: UIWindow) -> UIScrollView? {
        look(in: window, around: point).scrolls.first
    }

    /// `v` is in a window, has a size, and neither it nor any view around it (below the window) is hidden or transparent.
    static func shows(_ v: UIView) -> Bool {
        guard v.window != nil, !v.bounds.isEmpty else { return false }
        var next: UIView? = v
        while let x = next, !(x is UIWindow) {
            if x.isHidden || x.alpha <= 0.01 { return false }
            next = x.superview
        }
        return true
    }

    enum Step { case into, over, stop }

    /// Visits the views under `root` front to back, depth first (an outer view before the views in it), at most `limit`.
    /// A hidden or transparent view is passed over with everything in it; `visit` says whether to go into a view, pass
    /// over what is in it, or stop.
    static func walk(_ root: UIView, limit: Int = 20_000, _ visit: (UIView) -> Step) {
        var stack = root.subviews, seen = 0
        while let v = stack.popLast(), seen < limit {
            seen += 1
            guard !v.isHidden, v.alpha > 0.01 else { continue }
            switch visit(v) {
            case .into: stack.append(contentsOf: v.subviews)
            case .over: continue
            case .stop: return
            }
        }
    }

    private static func distance(_ v: UIView, _ p: CGPoint, in window: UIWindow) -> CGFloat {
        let r = v.convert(v.bounds, to: window)
        return hypot(r.midX - p.x, r.midY - p.y)
    }

    /// The display link's target (it keeps its target); with the probe gone it stops the link.
    private final class Tick: NSObject {
        weak var probe: DevSelectionProbe?
        init(probe: DevSelectionProbe) { self.probe = probe }

        @objc func fire(_ link: CADisplayLink) {
            let alive = MainActor.assumeIsolated { () -> Bool in
                guard let probe else { return false }
                probe.sample()
                return true
            }
            if !alive { link.invalidate() }
        }
    }

    /// Follows a window's touches without taking any: it never recognizes, cannot be prevented, recognizes alongside
    /// every other recognizer and neither delays nor cancels a touch. A touch that is not on a selection handle fails it
    /// at once, so it sees nothing more of that touch; one that is, it follows alone, in its own window, to the lift.
    final class Watcher: UIGestureRecognizer, UIGestureRecognizerDelegate {
        private weak var probe: DevSelectionProbe?
        private weak var tracked: UITouch?
        /// A drag is being followed (also when the system has let go of its touch).
        private(set) var following = false

        init(probe: DevSelectionProbe) {
            self.probe = probe
            super.init(target: nil, action: nil)
            cancelsTouchesInView = false
            delaysTouchesBegan = false
            delaysTouchesEnded = false
            delegate = self
        }

        override func touchesBegan(_ touches: Set<UITouch>, with event: UIEvent) {
            guard !following else { return }
            guard touches.count == 1, let t = touches.first, let window = view as? UIWindow,
                  probe?.touchBegan(at: t.location(in: window), in: window) == true else {
                state = .failed
                return
            }
            tracked = t
            following = true
        }

        override func touchesMoved(_ touches: Set<UITouch>, with event: UIEvent) {
            guard following, let t = tracked, touches.contains(t), let window = view as? UIWindow else { return }
            probe?.touchMoved(to: t.location(in: window), in: window)
        }

        override func touchesEnded(_ touches: Set<UITouch>, with event: UIEvent) { lifted(touches) }
        override func touchesCancelled(_ touches: Set<UITouch>, with event: UIEvent) { lifted(touches) }

        private func lifted(_ touches: Set<UITouch>) {
            guard following, let t = tracked, touches.contains(t) else { return }
            letGo()
            state = .failed
        }

        /// Ends the drag it follows, as a lift.
        private func letGo() {
            following = false
            tracked = nil
            if let window = view as? UIWindow { probe?.touchEnded(in: window) }
        }

        override func reset() {
            super.reset()
            if following { letGo() }
        }

        override func canPrevent(_ preventedGestureRecognizer: UIGestureRecognizer) -> Bool { false }
        override func canBePrevented(by preventingGestureRecognizer: UIGestureRecognizer) -> Bool { false }
        func gestureRecognizer(_ g: UIGestureRecognizer, shouldRecognizeSimultaneouslyWith other: UIGestureRecognizer) -> Bool { true }
    }
}
