import Foundation
import PersonaWire

/// One event from the hub's socket: its `type` and the whole object.
public struct HubEvent: Sendable {
    public let type: String
    public let json: Data

    public init(type: String, json: Data) {
        self.type = type
        self.json = json
    }

    public static func decode(_ text: String) -> HubEvent? {
        let data = Data(text.utf8)
        guard let object = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
              let type = object["type"] as? String, !type.isEmpty else { return nil }
        return HubEvent(type: type, json: data)
    }
}

/// The connection state the shell shows (the web's ConnectionPill): connecting, live, waiting to retry, or incompatible.
public enum HubLink: Equatable, Sendable {
    case connecting
    case live
    case retrying(after: TimeInterval)
    case incompatible(HubIncompatibility)
    case signedOut

    public var name: String {
        switch self {
        case .connecting: return "connecting"
        case .live: return "live"
        case .retrying: return "retrying"
        case let .incompatible(issue): return issue.reason.rawValue
        case .signedOut: return "signed_out"
        }
    }
}

/// The client features this app asks for (`?features=`), the subset of the web client's `CLIENT_FEATURES`
/// (web/src/lib/api.ts) whose events the Mac screens handle. scripts/test/test_mac_web_parity.py keeps the two lists in step:
/// a feature the web adds must be listed here or in the parity file's `client_features_deferred`.
public enum MacClientFeatures {
    public static let requested = ["elicitation", "managers", "approval_mirrors", "counts_view", "feed_full", "tool_views", "agent_message_hold"]
    /// Public placements are currently consumed by the native session toolbar.
    static let socket = requested + [UIPlacementHello.feature]
}

/// Keeps the event socket open with backoff (1 s doubling to 30 s), the way the web client reconnects.
/// Admission runs on the Hub's first `hello` frame before `client_hello` or session subscriptions are sent;
/// an incompatible Hub or Mac app stops reconnecting immediately and retains the incompatibility state for the UI.
public final class HubSocket: NSObject, URLSessionWebSocketDelegate {
    public var onEvent: ((HubEvent) -> Void)?
    public var onLink: ((HubLink) -> Void)?
    public var onPinRotation: ((SPKIPinSet) -> Void)?
    public private(set) var incompatibility: HubIncompatibility?

    private let client: HubClient
    private let pinnedOrigin: URL?
    private var pinSet: SPKIPinSet?
    private var session: URLSession?
    private var task: URLSessionWebSocketTask?
    private var retryWorkItem: DispatchWorkItem?
    private var delay: TimeInterval = 1
    private var stopped = false
    private var sessions = SessionWatch()
    /// Whether the current connection passed compatibility admission on its `hello` frame.
    private var admitted = false
    /// Last `hello` contract received on the current connection, kept to enrich a following rejection `error` or close 1008.
    private var lastHello: HubHelloContract?
    /// True after a diagnostic rejection `hello` arrives while waiting for the server's localized `error` frame + close 1008.
    private var awaitingRejectionError = false
    /// Sends one text frame on the open connection; replaceable in tests.
    var sendFrame: ((String) -> Void)?
    /// Schedules a reconnect attempt after a delay; replaceable in tests.
    var scheduleRetry: ((TimeInterval, @escaping () -> Void) -> DispatchWorkItem)?

    public init(client: HubClient, pinSet: SPKIPinSet?, pinnedOrigin: URL? = nil) {
        self.client = client
        self.pinSet = pinSet
        self.pinnedOrigin = pinnedOrigin
    }

    public convenience init(client: HubClient, pin: HubPin?) {
        self.init(client: client, pinSet: pin.map { SPKIPinSet(primary: $0.spki) }, pinnedOrigin: nil)
    }

    public func start() {
        stopped = false
        incompatibility = nil
        awaitingRejectionError = false
        lastHello = nil
        cancelPendingRetry()
        connect()
    }

    /// Watch one session's live items (nil: none), unsubscribing the one watched before. Sent at once while the
    /// connection is admitted, else after admission on the next connection.
    public func watch(machineID: String, sessionID: String) {
        send(sessions.watch(SessionWatch.Key(machineID: machineID, sessionID: sessionID)))
    }

    public func unwatch() { send(sessions.watch(nil)) }

    public var watched: SessionWatch.Key? { sessions.current }

    /// Stops automatic reconnects and closes the socket after an HTTP 409 `app_too_old` / `hub_too_old` response.
    public func markIncompatible(_ issue: HubIncompatibility) {
        awaitingRejectionError = false
        blockForIncompatibility(issue, closeConnection: true)
    }

    private func send(_ frames: [String]) {
        guard admitted, incompatibility == nil else { return }
        for frame in frames { (sendFrame ?? sendOnTask)(frame) }
    }

    private func sendOnTask(_ frame: String) {
        task?.send(.string(frame)) { _ in }
    }

    /// Marks the connection admitted after a compatible `hello`: sends `client_hello` first so the Hub records
    /// this Mac app in `hub.client_apps` and preflight, then restores the watched session subscription.
    func admitConnection() {
        guard !admitted, incompatibility == nil else { return }
        admitted = true
        if let helloFrame = client.identity.clientHelloFrame(language: client.language, features: MacClientFeatures.socket) {
            (sendFrame ?? sendOnTask)(helloFrame)
        }
        for frame in sessions.reconnected() { (sendFrame ?? sendOnTask)(frame) }
    }

    public func stop() {
        stopped = true
        admitted = false
        client.noteHello(features: [])
        incompatibility = nil
        awaitingRejectionError = false
        lastHello = nil
        cancelPendingRetry()
        sessions.reset()
        closeTransport()
        onLink?(.signedOut)
    }

    private func closeTransport() {
        task?.cancel(with: .goingAway, reason: nil)
        task = nil
        session?.invalidateAndCancel()
        session = nil
    }

    private func cancelPendingRetry() {
        retryWorkItem?.cancel()
        retryWorkItem = nil
    }

    private func connect() {
        guard !stopped, incompatibility == nil, let request = client.socketRequest(features: MacClientFeatures.socket) else { return }
        // Until this connection's hello lists capabilities, use the legacy routes every hub serves.
        client.noteHello(features: [])
        cancelPendingRetry()
        onLink?(.connecting)
        admitted = false
        lastHello = nil
        awaitingRejectionError = false
        let pinned = PinnedSessionDelegate(pinSet: pinSet, pinnedOrigin: pinnedOrigin ?? client.base)
        closeTransport()
        let session = URLSession(configuration: .ephemeral, delegate: pinned, delegateQueue: .main)
        self.session = session
        let task = session.webSocketTask(with: request)
        self.task = task
        task.resume()
        receive(on: task)
    }

    private func receive(on task: URLSessionWebSocketTask) {
        task.receive { [weak self] result in
            DispatchQueue.main.async {
                guard let self, self.task === task else { return }
                switch result {
                case let .success(message):
                    if case let .string(text) = message {
                        self.handleIncomingText(text)
                    }
                    if self.task === task, self.incompatibility == nil || self.awaitingRejectionError {
                        self.receive(on: task)
                    }
                case .failure:
                    self.handleFailure(closeCode: task.closeCode, closeReason: task.closeReason)
                }
            }
        }
    }

    /// Processes one decoded text frame from the WebSocket. Exposed internally for direct unit testing.
    func handleIncomingText(_ text: String) {
        guard let event = HubEvent.decode(text) else { return }

        if event.type == "error", let issue = decodeCompatibilityError(from: event.json) {
            awaitingRejectionError = false
            blockForIncompatibility(issue, closeConnection: true)
            return
        }

        if incompatibility != nil {
            // An incompatible older Hub sent a non-error frame instead of closing: drop it and close cleanly.
            awaitingRejectionError = false
            closeTransport()
            return
        }

        if !admitted {
            guard event.type == "hello", let contract = HubHelloContract.decode(from: event.json) else {
                // Never restore subscriptions or deliver business events before the `hello` admission frame.
                return
            }
            lastHello = contract
            if let issue = HubCompatibility.evaluate(hello: contract, identity: client.identity) {
                awaitingRejectionError = true
                blockForIncompatibility(issue, closeConnection: false)
                return
            }
            client.noteHello(features: contract.features)
            delay = 1
            if let currentPins = pinSet {
                let rotated = currentPins.applyingAnnouncement(fp: contract.fp, fpNext: contract.fpNext)
                if rotated != currentPins {
                    pinSet = rotated
                    onPinRotation?(rotated)
                }
            }
            admitConnection()
            onLink?(.live)
            onEvent?(event)
            return
        }

        onEvent?(event)
    }

    /// Processes a socket close or receive error. Policy violation 1008 or an active incompatibility stops retries.
    func handleFailure(closeCode: URLSessionWebSocketTask.CloseCode?, closeReason: Data?) {
        admitted = false
        awaitingRejectionError = false
        if let issue = decodeCloseIncompatibility(closeCode: closeCode, closeReason: closeReason) {
            blockForIncompatibility(issue, closeConnection: true)
            return
        }
        if incompatibility != nil {
            closeTransport()
            return
        }
        retry()
    }

    /// The connection dropped: the next one waits for `hello` admission again before subscribing.
    func connectionLost() {
        admitted = false
        client.noteHello(features: [])
        lastHello = nil
        awaitingRejectionError = false
    }

    private func blockForIncompatibility(_ issue: HubIncompatibility, closeConnection: Bool) {
        admitted = false
        cancelPendingRetry()
        let merged = incompatibility?.merged(with: issue) ?? issue
        let changed = incompatibility != merged
        incompatibility = merged
        if closeConnection {
            closeTransport()
        }
        if changed {
            onLink?(.incompatible(merged))
        }
    }

    private func decodeCompatibilityError(from data: Data) -> HubIncompatibility? {
        guard let object = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
              let reason = HubIncompatibility.Reason(code: object["code"] as? String) else {
            return nil
        }
        return HubIncompatibility(reason: reason, message: object["error"] as? String, hello: lastHello)
    }

    private func decodeCloseIncompatibility(closeCode: URLSessionWebSocketTask.CloseCode?, closeReason: Data?) -> HubIncompatibility? {
        guard closeCode == .policyViolation,
              let closeReason,
              let raw = String(data: closeReason, encoding: .utf8)?.trimmingCharacters(in: .whitespacesAndNewlines),
              let reason = HubIncompatibility.Reason(code: raw) else {
            return nil
        }
        return HubIncompatibility(reason: reason, hello: lastHello)
    }

    private func retry() {
        connectionLost()
        guard !stopped, incompatibility == nil else { return }
        let wait = delay
        delay = min(delay * 2, 30)
        onLink?(.retrying(after: wait))
        cancelPendingRetry()
        let work = (scheduleRetry ?? Self.defaultScheduleRetry)(wait) { [weak self] in
            self?.connect()
        }
        retryWorkItem = work
    }

    private static func defaultScheduleRetry(_ wait: TimeInterval, action: @escaping () -> Void) -> DispatchWorkItem {
        let item = DispatchWorkItem(block: action)
        DispatchQueue.main.asyncAfter(deadline: .now() + wait, execute: item)
        return item
    }
}
