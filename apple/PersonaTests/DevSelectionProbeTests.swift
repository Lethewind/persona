import Foundation
import Testing
import UIKit
@testable import Persona

/// Developing Persona's selection-drift probe: a ring of the newest samples, nothing installed or recorded unless the
/// switch started it, a handle's drag sampled from the touch to after the lift, and only geometry in what it writes.
@Suite(.serialized) @MainActor struct DevSelectionProbeTests {
    /// What the probe wrote.
    private final class Sink: @unchecked Sendable {
        private let lock = NSLock()
        private var written: [[String: Any]] = []
        func add(_ fields: [String: Any]) { lock.withLock { written.append(fields) } }
        var lines: [[String: Any]] { lock.withLock { written } }
    }

    /// A page as the probe meets it: a scroll view taller than its window holding a label with a key in it, and a
    /// selection handle (the system's grabber, found by its identifier) over the label.
    @MainActor private struct Page {
        let window: UIWindow
        let scroll: UIScrollView
        let handle: UIView

        init() {
            window = UIWindow(frame: CGRect(x: 0, y: 0, width: 400, height: 800))
            scroll = UIScrollView(frame: window.bounds)
            scroll.contentSize = CGSize(width: 400, height: 4000)
            scroll.contentOffset = CGPoint(x: 0, y: 1200)
            window.addSubview(scroll)
            let label = UILabel(frame: CGRect(x: 20, y: 1500, width: 360, height: 40))
            label.text = "relay key sk-live-PLACEHOLDER-1234"
            label.accessibilityLabel = label.text
            scroll.addSubview(label)
            handle = Self.grabber("trailing", CGRect(x: 120, y: 1530, width: 16, height: 16), in: scroll)
        }

        /// A selection handle as the system draws one, found by the identifier it carries.
        @discardableResult
        static func grabber(_ side: String, _ frame: CGRect, in parent: UIView) -> UIView {
            let v = UIView(frame: frame)
            v.accessibilityIdentifier = "com.apple.text.grabber.\(side)"
            parent.addSubview(v)
            return v
        }

        /// The handle's middle in the window.
        var knob: CGPoint {
            let r = handle.convert(handle.bounds, to: window)
            return CGPoint(x: r.midX, y: r.midY)
        }
    }

    /// A view the system's loupe would be, by its kind's name.
    private final class FakeLoupeView: UIView {}

    /// One end of a selection as the system draws it: a handle view, found by the protocol it conforms to.
    private final class FakeLollipopView: UIView, UITextSelectionHandleView {
        var direction: NSDirectionalRectEdge = .top
        var isVertical: Bool { false }
        var customShape: UIBezierPath?
        func preferredFrame(for rect: CGRect) -> CGRect { rect }
    }

    /// The view a text view keeps its selection's handles in: its name says handles, but it is none.
    private final class FakeSelectionHandlesContainerView: UIView {}

    private static let quick = DevSelectionProbe.Tuning(rate: 30, capacity: 5, tail: 0.5, reach: 30)

    private static func column(_ name: String, _ sample: [Any]) throws -> Any {
        let i = try #require(DevSelectionSample.columns.firstIndex(of: name), "no column \(name)")
        return sample[i]
    }

    private static func samples(_ line: [String: Any]?) throws -> [[Any]] {
        let line = try #require(line, "nothing was written")
        return try #require(line["samples"] as? [[Any]])
    }

    // MARK: The ring

    @Test func theRingKeepsTheNewestInOrderAndCountsTheRest() {
        var ring = DevRing<Int>(capacity: 3)
        #expect(ring.isEmpty)
        for n in 1...2 { ring.append(n) }
        #expect(ring.elements == [1, 2])
        #expect(ring.dropped == 0)
        for n in 3...7 { ring.append(n) }
        #expect(ring.elements == [5, 6, 7], "oldest first, newest kept")
        #expect(ring.count == 3)
        #expect(ring.dropped == 4)
        ring.removeAll()
        #expect(ring.isEmpty && ring.dropped == 0)
        ring.append(9)
        #expect(ring.elements == [9])
    }

    // MARK: Gating

    @Test func offItWatchesNoWindowAndRecordsNothing() {
        let probe = DevSelectionProbe()
        let page = Page()
        let sink = Sink()
        #expect(!probe.isEnabled)
        probe.watch(page.window)
        #expect(page.window.gestureRecognizers?.contains { $0 is DevSelectionProbe.Watcher } != true, "a recognizer on a window while off")
        probe.touchBegan(at: page.knob, in: page.window, now: 0)
        probe.touchEnded(in: page.window, now: 0.1)
        probe.sample(now: 5)
        #expect(sink.lines.isEmpty)
        #expect(probe.watchedWindows == 0)
        #expect(!probe.isSampling)
    }

    @Test func stoppedItTakesItsRecognizersOffAndDropsADragUnderWay() {
        let probe = DevSelectionProbe()
        let page = Page()
        let sink = Sink()
        probe.start(tuning: Self.quick) { sink.add($0) }
        probe.watch(page.window)
        #expect(page.window.gestureRecognizers?.contains { $0 is DevSelectionProbe.Watcher } == true)
        probe.touchBegan(at: page.knob, in: page.window, now: 0)
        #expect(probe.isSampling)
        probe.stop()
        #expect(!probe.isEnabled)
        #expect(!probe.isSampling)
        #expect(page.window.gestureRecognizers?.contains { $0 is DevSelectionProbe.Watcher } != true, "the recognizer stays after stop")
        probe.touchEnded(in: page.window, now: 0.1)
        probe.sample(now: 5)
        #expect(sink.lines.isEmpty, "a stopped probe wrote a drag")
    }

    @Test func aTouchAwayFromAHandleIsNotADrag() {
        let probe = DevSelectionProbe()
        let page = Page()
        let sink = Sink()
        probe.start(tuning: Self.quick) { sink.add($0) }
        defer { probe.stop() }
        probe.touchBegan(at: CGPoint(x: 300, y: 100), in: page.window, now: 0)
        #expect(!probe.isSampling)
        probe.touchEnded(in: page.window, now: 0.1)
        probe.sample(now: 5)
        #expect(sink.lines.isEmpty, "a touch on the page was sampled as a handle's drag")
    }

    /// A touch that is not on a handle fails the watcher at once: it follows nothing more of that touch.
    @Test func aTouchAwayFromAHandleFailsTheWatcherAtOnce() throws {
        let probe = DevSelectionProbe()
        let page = Page()
        probe.start(tuning: Self.quick) { _ in }
        defer { probe.stop() }
        probe.watch(page.window)
        let watcher = try #require(page.window.gestureRecognizers?.compactMap { $0 as? DevSelectionProbe.Watcher }.first)
        let touch = UITouch()
        #expect(page.handle.convert(page.handle.bounds, to: page.window).insetBy(dx: -40, dy: -40).contains(touch.location(in: page.window)) == false)
        watcher.touchesBegan([touch], with: UIEvent())
        #expect(!watcher.following, "the watcher goes on following a touch that is no drag")
        #expect(!probe.isSampling)
    }

    // MARK: Windows (held weakly)

    @Test func aWindowThatClosesIsNotKeptByTheProbe() {
        let probe = DevSelectionProbe()
        probe.start(tuning: Self.quick) { _ in }
        defer { probe.stop() }
        let app = probe.watchedWindows // the test host's own
        weak var closed: UIWindow?
        autoreleasepool {
            let window = UIWindow(frame: CGRect(x: 0, y: 0, width: 400, height: 800))
            probe.watch(window)
            #expect(probe.watchedWindows == app + 1)
            closed = window
        }
        #expect(closed == nil, "the probe keeps a window that closed")
        #expect(probe.watchedWindows == app)
        let page = Page()
        probe.watch(page.window)
        #expect(probe.watchedWindows == app + 1)
    }

    // MARK: A drag

    @Test func aHandlesDragIsSampledUntilAfterTheLiftAndWrittenOnce() throws {
        let probe = DevSelectionProbe()
        let page = Page()
        let sink = Sink()
        probe.start(tuning: Self.quick) { sink.add($0) }
        defer { probe.stop() }
        let start = page.knob
        #expect(probe.touchBegan(at: start, in: page.window, now: 10))
        probe.touchMoved(to: CGPoint(x: start.x, y: start.y - 40), in: page.window)
        page.scroll.contentOffset.y = 1100 // the page moves while the finger is held
        probe.sample(now: 10.1)
        probe.sample(now: 10.2)
        probe.touchEnded(in: page.window, now: 10.25)
        page.scroll.contentOffset.y = 1000 // and goes on moving after the lift
        probe.sample(now: 10.5)
        #expect(sink.lines.isEmpty, "written before its tail was over")
        probe.sample(now: 10.8)

        #expect(sink.lines.count == 1)
        #expect(!probe.isSampling, "the display link runs on after the line")
        let line = try #require(sink.lines.first)
        #expect(line["host"] as? String == "stack")
        #expect(line["columns"] as? [String] == DevSelectionSample.columns)
        let samples = try Self.samples(line)
        #expect(samples.count == 4, "the touch, two while held, one in the tail")
        #expect(try samples.map { try Self.column("offset_y", $0) as? Double } == [1200, 1100, 1100, 1000])
        #expect(try samples.map { try Self.column("touching", $0) as? Bool } == [true, true, true, false])
        #expect(try Self.column("finger_y", samples[1]) as? Double == Double(start.y - 40))
        #expect(try Self.column("content_height", samples[0]) as? Double == 4000)
        #expect(try samples.allSatisfy { try Self.column("handle", $0) is [Double] }, "the handle's frame is missing")
        #expect((line["duration_ms"] as? Int ?? 0) >= 800)
    }

    @Test func aLongDragKeepsItsNewestSamples() throws {
        let probe = DevSelectionProbe()
        let page = Page()
        let sink = Sink()
        probe.start(tuning: Self.quick) { sink.add($0) }
        defer { probe.stop() }
        probe.touchBegan(at: page.knob, in: page.window, now: 0)
        for n in 1...20 { probe.sample(now: Double(n) / 30) }
        probe.touchEnded(in: page.window, now: 1)
        probe.sample(now: 2)
        let line = try #require(sink.lines.first)
        #expect((line["samples"] as? [[Any]])?.count == Self.quick.capacity)
        #expect(line["dropped"] as? Int == 21 - Self.quick.capacity, "the touch's sample and 20 more, the newest kept")
    }

    /// The handle the finger took is the one sampled all through the drag: when it jumps away from the finger, the line
    /// shows it there, not the selection's other handle that stayed by the finger.
    @Test func theHandleTheFingerTookIsFollowedNotTheNearestOne() throws {
        let probe = DevSelectionProbe()
        let page = Page() // the trailing handle at y 330 in the window
        let leading = Page.grabber("leading", CGRect(x: 40, y: 1500, width: 16, height: 16), in: page.scroll) // y 300
        let sink = Sink()
        probe.start(tuning: Self.quick) { sink.add($0) }
        defer { probe.stop() }
        #expect(probe.touchBegan(at: page.knob, in: page.window, now: 0))
        page.handle.frame.origin.y = 1200 + 120 // the handle taken jumps to the top
        let byLeading = leading.convert(leading.bounds, to: page.window)
        probe.touchMoved(to: CGPoint(x: byLeading.midX, y: byLeading.midY), in: page.window) // the finger ends by the other
        probe.sample(now: 0.1)
        probe.touchEnded(in: page.window, now: 0.2)
        probe.sample(now: 1)
        let samples = try Self.samples(sink.lines.first)
        let held = try #require(samples.dropFirst().first)
        let handle = try #require(try Self.column("handle", held) as? [Double])
        #expect(handle[1] == 120, "the sample gives the other handle, not the one taken: \(handle)")
        let other = try #require(try Self.column("other_handle", held) as? [Double])
        #expect(other[1] == 300)
        #expect(try Self.column("handle", samples[0]) as? [Double] == [120, 330, 16, 16])
    }

    /// As a page draws them: both handles in a container as large as the text, whose name says handles. The handle
    /// taken is the small one by the finger, and the other end is the selection's other handle.
    @Test func theHandlesAreTheSelectionsEndsNotTheirContainer() throws {
        let page = Page()
        page.handle.removeFromSuperview()
        let box = FakeSelectionHandlesContainerView(frame: CGRect(x: 30, y: 1330, width: 342, height: 527))
        page.scroll.addSubview(box)
        let start = FakeLollipopView(frame: CGRect(x: 98, y: 190, width: 18, height: 23)) // y 320 in the window
        let end = FakeLollipopView(frame: CGRect(x: 130, y: 190, width: 17, height: 23))
        for v in [start, end] {
            v.addSubview(UIView(frame: CGRect(x: 0, y: 0, width: 3, height: 23))) // the stem
            v.addSubview(UIView(frame: CGRect(x: -7, y: -14, width: 17, height: 18))) // the knob
            box.addSubview(v)
        }
        let probe = DevSelectionProbe()
        let sink = Sink()
        probe.start(tuning: Self.quick) { sink.add($0) }
        defer { probe.stop() }
        #expect(probe.touchBegan(at: CGPoint(x: 168, y: 331), in: page.window, now: 0))
        probe.touchEnded(in: page.window, now: 0.1)
        probe.sample(now: 1)
        let first = try #require(try Self.samples(sink.lines.first).first)
        #expect(try Self.column("handle", first) as? [Double] == [160, 320, 17, 23], "the handle is not the end by the finger")
        #expect(try Self.column("other_handle", first) as? [Double] == [128, 320, 18, 23])
    }

    // MARK: The page's scroll view

    /// A card's text view that does not scroll (but whose text runs a little past it) is not the page.
    @Test func aTextViewThatDoesNotScrollIsNotThePage() throws {
        let page = Page()
        let text = UITextView(frame: CGRect(x: 20, y: 1480, width: 360, height: 100))
        text.isScrollEnabled = false
        page.scroll.addSubview(text)
        text.contentSize = CGSize(width: 360, height: 140)
        #expect(text.contentSize.height > text.bounds.height + 1)
        let handle = Page.grabber("leading", CGRect(x: 100, y: 40, width: 16, height: 16), in: text)
        #expect(DevSelectionProbe.scrollView(above: handle) === page.scroll)
        let point = handle.convert(CGPoint(x: 8, y: 8), to: page.window)
        page.handle.removeFromSuperview()
        #expect(DevSelectionProbe.scrollView(at: point, in: page.window) === page.scroll)

        let probe = DevSelectionProbe()
        let sink = Sink()
        probe.start(tuning: Self.quick) { sink.add($0) }
        defer { probe.stop() }
        #expect(probe.touchBegan(at: point, in: page.window, now: 0))
        probe.touchEnded(in: page.window, now: 0.1)
        probe.sample(now: 1)
        let samples = try Self.samples(sink.lines.first)
        #expect(try Self.column("content_height", samples[0]) as? Double == 4000, "the samples read the text view")
        #expect(try Self.column("offset_y", samples[0]) as? Double == 1200)
    }

    /// A scroll view inside the page (a card that scrolls) gives way to the page around it.
    @Test func aScrollViewInsideThePageGivesWayToThePage() {
        let page = Page()
        let inner = UIScrollView(frame: CGRect(x: 20, y: 1480, width: 360, height: 200))
        inner.contentSize = CGSize(width: 360, height: 600)
        page.scroll.addSubview(inner)
        let handle = Page.grabber("leading", CGRect(x: 100, y: 40, width: 16, height: 16), in: inner)
        #expect(DevSelectionProbe.scrollView(above: handle) === page.scroll)
        #expect(DevSelectionProbe.scrollView(at: handle.convert(CGPoint(x: 8, y: 8), to: page.window), in: page.window) === page.scroll)
    }

    /// A hidden or transparent scroll view (a page under this one, a tab not shown) is not the page, however small.
    @Test func aHiddenScrollViewUnderThePageIsNotThePage() {
        let page = Page()
        let point = CGPoint(x: 200, y: 350)
        let hidden = UIScrollView(frame: CGRect(x: 0, y: 300, width: 400, height: 100))
        hidden.contentSize = CGSize(width: 400, height: 1000)
        hidden.isHidden = true
        page.window.addSubview(hidden)
        let clear = UIScrollView(frame: CGRect(x: 0, y: 320, width: 400, height: 80))
        clear.contentSize = CGSize(width: 400, height: 1000)
        clear.alpha = 0
        page.window.addSubview(clear)
        let shut = UIView(frame: CGRect(x: 0, y: 300, width: 400, height: 200))
        shut.isHidden = true
        let inShut = UIScrollView(frame: CGRect(x: 0, y: 0, width: 400, height: 120))
        inShut.contentSize = CGSize(width: 400, height: 1000)
        shut.addSubview(inShut)
        page.window.addSubview(shut)
        #expect(DevSelectionProbe.scrollView(at: point, in: page.window) === page.scroll)
    }

    // MARK: Whose touch it is

    @Test func anotherWindowsTouchNeitherMovesNorEndsTheDrag() throws {
        let probe = DevSelectionProbe()
        let a = Page(), b = Page()
        let sink = Sink()
        probe.start(tuning: Self.quick) { sink.add($0) }
        defer { probe.stop() }
        #expect(probe.touchBegan(at: a.knob, in: a.window, now: 0))
        #expect(!probe.touchBegan(at: b.knob, in: b.window, now: 0.05), "a second drag took over the one held")
        probe.touchMoved(to: CGPoint(x: 5, y: 5), in: b.window)
        probe.touchEnded(in: b.window, now: 0.1)
        probe.sample(now: 0.2)
        probe.sample(now: 3)
        #expect(sink.lines.isEmpty, "a lift in another window ended the drag")
        #expect(probe.isSampling)
        probe.touchEnded(in: a.window, now: 3.1)
        probe.sample(now: 4)
        let samples = try Self.samples(sink.lines.first)
        #expect(try samples.map { try Self.column("finger_y", $0) as? Double } == [Double(a.knob.y), Double(a.knob.y), Double(a.knob.y)])
        #expect(try samples.map { try Self.column("touching", $0) as? Bool } == [true, true, true])
    }

    @Test func aTouchAfterTheLiftLeavesTheTailAlone() throws {
        let probe = DevSelectionProbe()
        let page = Page()
        let sink = Sink()
        probe.start(tuning: Self.quick) { sink.add($0) }
        defer { probe.stop() }
        probe.touchBegan(at: page.knob, in: page.window, now: 0)
        probe.touchEnded(in: page.window, now: 0.1)
        #expect(!probe.touchBegan(at: CGPoint(x: 300, y: 700), in: page.window, now: 0.15))
        probe.touchMoved(to: CGPoint(x: 300, y: 700), in: page.window)
        probe.sample(now: 0.2)
        probe.sample(now: 1)
        let samples = try Self.samples(sink.lines.first)
        #expect(try samples.map { try Self.column("finger_y", $0) as? Double } == [Double(page.knob.y), Double(page.knob.y)])
        #expect(try samples.map { try Self.column("touching", $0) as? Bool } == [true, false])
    }

    /// A drag in its tail is written when the next one starts, and the next is sampled on its own.
    @Test func aNewDragDuringTheTailWritesTheLastOneFirst() throws {
        let probe = DevSelectionProbe()
        let page = Page()
        let sink = Sink()
        probe.start(tuning: Self.quick) { sink.add($0) }
        defer { probe.stop() }
        probe.touchBegan(at: page.knob, in: page.window, now: 0)
        probe.touchEnded(in: page.window, now: 0.1)
        #expect(probe.touchBegan(at: page.knob, in: page.window, now: 0.2))
        #expect(sink.lines.count == 1)
        probe.touchEnded(in: page.window, now: 0.3)
        probe.sample(now: 1)
        #expect(sink.lines.count == 2)
        #expect(!probe.isSampling)
    }

    /// The system can reset the recognizer without telling it the touch ended: the drag ends there, and its display link
    /// stops with its line.
    @Test func aRecognizerResetMidDragEndsTheDragAndItsDisplayLink() throws {
        let probe = DevSelectionProbe()
        let sink = Sink()
        probe.start(tuning: Self.quick) { sink.add($0) }
        defer { probe.stop() }
        let window = UIWindow(frame: CGRect(x: 0, y: 0, width: 400, height: 800))
        let touch = UITouch()
        let at = touch.location(in: window)
        Page.grabber("trailing", CGRect(x: at.x - 8, y: at.y - 8, width: 16, height: 16), in: window)
        probe.watch(window)
        let watcher = try #require(window.gestureRecognizers?.compactMap { $0 as? DevSelectionProbe.Watcher }.first)
        watcher.touchesBegan([touch], with: UIEvent())
        #expect(probe.isSampling, "a touch on a handle started no drag")
        #expect(watcher.following)
        watcher.reset()
        probe.sample(now: CACurrentMediaTime() + 5)
        #expect(sink.lines.count == 1, "the drag was never written")
        #expect(!probe.isSampling, "the display link runs on")
        #expect(!watcher.following)
        let touch2 = UITouch()
        watcher.touchesBegan([touch2], with: UIEvent())
        #expect(probe.isSampling, "no drag can start after the reset")
    }

    @Test func aDragWhoseWindowClosesIsWrittenAndStops() throws {
        let probe = DevSelectionProbe()
        let sink = Sink()
        probe.start(tuning: Self.quick) { sink.add($0) }
        defer { probe.stop() }
        weak var closed: UIWindow?
        autoreleasepool {
            let page = Page()
            probe.touchBegan(at: page.knob, in: page.window, now: 0)
            closed = page.window
        }
        #expect(closed == nil)
        probe.sample(now: 0.1)
        #expect(sink.lines.count == 1, "a drag whose window closed is never written")
        #expect(!probe.isSampling, "the display link runs on")
    }

    @Test func aDragWhoseLiftNeverComesIsWrittenAtTheLongest() throws {
        let probe = DevSelectionProbe()
        let page = Page()
        let sink = Sink()
        var tuning = Self.quick
        tuning.longest = 2
        probe.start(tuning: tuning) { sink.add($0) }
        defer { probe.stop() }
        probe.touchBegan(at: page.knob, in: page.window, now: 0)
        probe.sample(now: 1)
        #expect(sink.lines.isEmpty)
        probe.sample(now: 2.5)
        #expect(sink.lines.count == 1)
        #expect(!probe.isSampling)
    }

    // MARK: Handles not shown

    enum Unshown: String, CaseIterable, Sendable { case hidden, transparent, empty, inHiddenView }

    /// A handle left in the views but not shown (a selection gone, scrolled away) starts no drag.
    @Test(arguments: Unshown.allCases) func aHandleThatIsNotShownStartsNoDrag(_ how: Unshown) {
        let page = Page()
        let point = page.knob
        switch how {
        case .hidden: page.handle.isHidden = true
        case .transparent: page.handle.alpha = 0
        case .empty: page.handle.frame = CGRect(x: 128, y: 1538, width: 0, height: 0)
        case .inHiddenView:
            let box = UIView(frame: page.scroll.bounds)
            box.isHidden = true
            page.scroll.addSubview(box)
            page.handle.frame = page.scroll.convert(page.handle.frame, to: box)
            box.addSubview(page.handle)
        }
        let probe = DevSelectionProbe()
        let sink = Sink()
        probe.start(tuning: Self.quick) { sink.add($0) }
        defer { probe.stop() }
        probe.touchBegan(at: point, in: page.window, now: 0)
        #expect(!probe.isSampling, "a \(how) handle started a drag")
        probe.touchEnded(in: page.window, now: 0.1)
        probe.sample(now: 5)
        #expect(sink.lines.isEmpty, "a \(how) handle was written as a drag")
    }

    // MARK: What a sample holds

    @Test func eachSampleHasTheScrollViewsFrameAndState() throws {
        let probe = DevSelectionProbe()
        let page = Page()
        let sink = Sink()
        probe.start(tuning: Self.quick) { sink.add($0) }
        defer { probe.stop() }
        probe.touchBegan(at: page.knob, in: page.window, now: 0)
        probe.touchEnded(in: page.window, now: 0.1)
        probe.sample(now: 1)
        let first = try #require(try Self.samples(sink.lines.first).first)
        #expect(try Self.column("scroll", first) as? [Double] == [0, 0, 400, 800])
        for name in ["tracking", "dragging", "decelerating"] {
            #expect(try Self.column(name, first) as? Bool == false, "\(name)")
        }
    }

    @Test func theLoupeIsLookedForFromTheFirstSample() throws {
        let probe = DevSelectionProbe()
        let page = Page()
        page.window.addSubview(FakeLoupeView(frame: CGRect(x: 60, y: 250, width: 115, height: 85)))
        let sink = Sink()
        probe.start(tuning: Self.quick) { sink.add($0) }
        defer { probe.stop() }
        probe.touchBegan(at: page.knob, in: page.window, now: 0)
        probe.touchEnded(in: page.window, now: 0.1)
        probe.sample(now: 1)
        let first = try #require(try Self.samples(sink.lines.first).first)
        #expect(try Self.column("loupe", first) as? [Double] == [60, 250, 115, 85])
    }

    @Test func aFrameThatIsNoFrameIsNull() {
        #expect(DevSelectionSample.Box.of(.null) == nil)
        #expect(DevSelectionSample.Box.of(.infinite) == nil)
        #expect(DevSelectionSample.Box.of(CGRect(x: CGFloat.nan, y: 0, width: 1, height: 1)) == nil)
        #expect(DevSelectionSample.Box.of(CGRect(x: 1.04, y: 2, width: 3, height: 4))?.json == [1, 2, 3, 4])
        #expect(DevSelectionSample.Box.round(.nan) == 0)
        #expect(DevSelectionSample.Box.round(.infinity) == 0)
        #expect(DevSelectionSample.Box.round(12.345) == 12.3)
    }

    /// The walk for handles passes over a hidden or transparent view and everything in it, and stops when asked.
    @Test func theWalkPassesOverWhatIsNotShown() {
        let root = UIView()
        let shown = UIView(), hidden = UIView(), clear = UIView()
        hidden.isHidden = true
        clear.alpha = 0
        for v in [shown, hidden, clear] { root.addSubview(v) }
        for parent in [shown, hidden, clear] { for _ in 0..<3 { parent.addSubview(UIView()) } }
        var seen: [UIView] = []
        DevSelectionProbe.walk(root) { seen.append($0); return .into }
        #expect(seen.count == 4, "the shown view and its three")
        #expect(seen.first === shown)
        var count = 0
        DevSelectionProbe.walk(root) { _ in count += 1; return .stop }
        #expect(count == 1)
    }

    // MARK: No text

    @Test func nothingThePageSaysReachesTheLine() throws {
        let probe = DevSelectionProbe()
        let page = Page()
        let text = UITextView(frame: CGRect(x: 20, y: 1560, width: 360, height: 80))
        text.text = "relay key sk-live-PLACEHOLDER-5678"
        text.selectedRange = NSRange(location: 0, length: 12)
        text.accessibilityLabel = text.text
        page.scroll.addSubview(text)
        let loupe = FakeLoupeView(frame: CGRect(x: 60, y: 250, width: 115, height: 85))
        loupe.accessibilityLabel = "relay key sk-live-PLACEHOLDER-9999"
        page.window.addSubview(loupe)
        page.handle.accessibilityLabel = "relay"
        let sink = Sink()
        probe.start(tuning: Self.quick) { sink.add($0) }
        defer { probe.stop() }
        probe.touchBegan(at: page.knob, in: page.window, now: 0)
        probe.sample(now: 0.1)
        probe.touchEnded(in: page.window, now: 0.2)
        probe.sample(now: 1)
        let line = try #require(sink.lines.first)
        let json = String(decoding: try JSONSerialization.data(withJSONObject: line), as: UTF8.self)
        for word in ["PLACEHOLDER", "relay", "grabber", "Loupe", "UITextView", "UILabel"] {
            #expect(!json.contains(word), "\(word) in \(json)")
        }
        #expect(Set(line.keys) == ["host", "duration_ms", "dropped", "columns", "samples"])
        #expect(DevSelectionProbe.Host.allCases.map(\.rawValue).contains(line["host"] as? String ?? ""))
        // Every value in a sample is a number, yes / no, a frame's four numbers or nothing.
        for sample in line["samples"] as? [[Any]] ?? [] {
            #expect(sample.count == DevSelectionSample.columns.count)
            for value in sample {
                let ok = value is Int || value is Double || value is Bool || value is NSNull || value is [Double]
                #expect(ok, "a sample holds \(type(of: value))")
            }
        }
    }

    @Test func aSampleHasNoTextField() {
        let sample = DevSelectionSample(ms: 0, touching: true, fingerX: 0, fingerY: 0, offsetY: 0, contentHeight: 0, viewHeight: 0,
                                        insetTop: 0, insetBottom: 0, scroll: nil, tracking: false, dragging: false,
                                        decelerating: false, safeTop: 0, safeBottom: 0, handle: .init(.zero), otherHandle: nil,
                                        loupe: nil, tabBar: nil)
        func strings(_ value: Any) -> [String] {
            if value is String { return ["\(value)"] }
            return Mirror(reflecting: value).children.flatMap { strings($0.value) }
        }
        #expect(strings(sample).isEmpty, "a sample can carry text")
        #expect(Mirror(reflecting: sample).children.count == DevSelectionSample.columns.count)
        #expect(sample.json.count == DevSelectionSample.columns.count)
    }

    // MARK: Into the package

    @Test func theRecorderWritesTheDragAsOneLineOnTheScreenInFront() throws {
        let dir = FileManager.default.temporaryDirectory.appending(path: "dev-selection-\(UUID().uuidString)", directoryHint: .isDirectory)
        defer { try? FileManager.default.removeItem(at: dir) }
        let recorder = DevRecorder(store: DevStore(directory: dir), build: "1")
        recorder.selectionDrag(["host": "list"])
        recorder.settle()
        #expect(recorder.store.eventFiles().isEmpty, "written while the switch is off")
        recorder.start(active: true, page: "settings", device: .init())
        recorder.selectionDrag(["host": "list", "samples": [[0, true]]])
        recorder.settle()
        let lines = recorder.store.eventFiles().flatMap { url in
            ((try? String(contentsOf: url, encoding: .utf8)) ?? "").split(separator: "\n").compactMap {
                (try? JSONSerialization.jsonObject(with: Data($0.utf8))) as? [String: Any]
            }
        }
        let drag = try #require(lines.first { $0["kind"] as? String == "selection_drag" })
        #expect(drag["page"] as? String == "settings")
        #expect(drag["host"] as? String == "list")
    }
}
