import Foundation
import CoreGraphics
import PersonaInputKit
#if os(macOS)

/// Passive HID tap that detects physical input on its own dedicated thread/RunLoop.
///
/// The control server blocks the main thread on the socket read, so the tap source must not be
/// scheduled on the main RunLoop: a dedicated run loop keeps human-input preemption responsive even
/// while a request/response read is blocked. The callback does only short, locked state work.
///
/// Cross-thread isolation: `runLoop`, `tap`, `startResult` and `thread` are guarded by `stateLock`;
/// `onHumanInput` is immutable after init and the callback only enters the session's own lock.
final class HumanInputTap: @unchecked Sendable {
    private let onHumanInput: () -> Void

    private let stateLock = NSLock()
    private var thread: Thread?
    private var runLoop: RunLoop?
    private var tap: CFMachPort?
    private var startResult = false
    private let ready = DispatchSemaphore(value: 0)

    init(onHumanInput: @escaping () -> Void) {
        self.onHumanInput = onHumanInput
    }

    @discardableResult
    func start() -> Bool {
        stateLock.lock()
        if thread != nil {
            stateLock.unlock()
            return startResult
        }
        // A typed value, not a literal: a literal can take `Thread(block:)`'s main-actor isolation (#4703).
        let body: @Sendable () -> Void = { [weak self] in
            self?.runOnTapThread()
        }
        let worker = Thread(block: body)
        thread = worker
        worker.start()
        stateLock.unlock()
        // The tap is created and added to the worker run loop before signalling readiness.
        _ = ready.wait(timeout: .now() + 3)
        return startResult
    }

    func stop() {
        stateLock.lock()
        let loop = runLoop
        stateLock.unlock()
        // CFRunLoopStop is safe to call from another thread; the worker invalidates the tap and exits.
        if let loop { CFRunLoopStop(loop.getCFRunLoop()) }
    }

    private func runOnTapThread() {
        let loop = RunLoop.current
        let events: CGEventMask = (1 << CGEventType.keyDown.rawValue)
            | (1 << CGEventType.keyUp.rawValue)
            | (1 << CGEventType.leftMouseDown.rawValue)
            | (1 << CGEventType.leftMouseUp.rawValue)
            | (1 << CGEventType.rightMouseDown.rawValue)
            | (1 << CGEventType.rightMouseUp.rawValue)
            | (1 << CGEventType.otherMouseDown.rawValue)
            | (1 << CGEventType.otherMouseUp.rawValue)
        let refcon = Unmanaged.passUnretained(self).toOpaque()
        guard let tap = CGEvent.tapCreate(tap: .cgSessionEventTap,
                                          place: .headInsertEventTap,
                                          options: .listenOnly,
                                          eventsOfInterest: events,
                                          callback: { _, _, event, refcon -> Unmanaged<CGEvent>? in
            // Ignore events this helper itself posted; otherwise the Agent's action would look like human input.
            if SyntheticEvent.isSynthetic(userData: event.getIntegerValueField(.eventSourceUserData)) {
                return Unmanaged.passUnretained(event)
            }
            guard let refcon else { return Unmanaged.passUnretained(event) }
            let instance = Unmanaged<HumanInputTap>.fromOpaque(refcon).takeUnretainedValue()
            instance.onHumanInput()
            return Unmanaged.passUnretained(event)
        }, userInfo: refcon) else {
            startResult = false
            ready.signal()
            return
        }

        let source = CFMachPortCreateRunLoopSource(kCFAllocatorDefault, tap, 0)
        CFRunLoopAddSource(loop.getCFRunLoop(), source, .commonModes)
        CGEvent.tapEnable(tap: tap, enable: true)

        stateLock.lock()
        self.tap = tap
        self.runLoop = loop
        stateLock.unlock()
        startResult = true
        ready.signal()

        loop.run()

        // Runs on the tap thread once the run loop stops.
        CGEvent.tapEnable(tap: tap, enable: false)
        CFMachPortInvalidate(tap)
        CFRunLoopRemoveSource(loop.getCFRunLoop(), source, .commonModes)
    }
}
#endif
