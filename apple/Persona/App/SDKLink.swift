import Foundation
#if os(iOS) && canImport(Sentry)
@preconcurrency import Sentry
import UIKit
#endif

/// The phone's link, for the Sentry SDK (#36371, docs/apple/ios.md "Sentry SDK"): what the SDK cannot know itself.
///
/// - Every event and span carries the network path as `NWPathMonitor` says it (`ConnectionStatus`): the tags
///   `net.state` (`online` / `offline`), `net.interface` (`wifi`, `cellular`, `wired`, `other`, `none`),
///   `net.expensive` and `net.constrained` (`yes` / `no`: a metered link, Low Data Mode), the same in the `network`
///   context, and a `persona.network` breadcrumb when it changes.
/// - An offline stretch is a `net.offline` transaction (op `network.offline`) from the path going down to it coming
///   back, unless the app was in the background meanwhile (it hears nothing there).
/// - A dropped socket is a `ws.drop` transaction (op `network.reconnect`) from the drop to the socket's next hello
///   (`LiveConnection.dropEnded`), with `attempts`, `cause` (`restart`: the hub said so; `offline`: the path was down
///   in it; `other`), `offline_ms`, and how it ended: `close_code` (when a close frame came) and `error_code` (#38434).
///   A drop the app ended itself (the background) is not one.
/// - A connected socket the app replaced itself (`LiveConnection.switchEnded`: a better route, a stalled link, another
///   address) is a `ws.switch` transaction (op `network.reroute`) to the new socket's hello, with its `reason` and
///   `offline_ms`: the app had no socket meanwhile, and the old one, on a network that is gone, may die at the hub
///   unclosed (#38434).
///
/// Words and numbers only: never an address, a network's name or an interface's name.
enum SDKLink {
    /// A network path, as `ConnectionStatus` reads it.
    nonisolated struct Path: Equatable, Sendable {
        var up: Bool
        var interface: String
        var expensive: Bool
        var constrained: Bool

        init(up: Bool, transport: HubRoute.Transport, expensive: Bool, constrained: Bool) {
            self.up = up
            let name = switch transport {
            case .wifi: "wifi"
            case .cellular: "cellular"
            case .wired: "wired"
            case .other: "other"
            }
            interface = up ? name : "none"
            self.expensive = expensive
            self.constrained = constrained
        }

        /// What every event and span carries.
        var tags: [String: String] {
            ["net.state": up ? "online" : "offline", "net.interface": interface,
             "net.expensive": expensive ? "yes" : "no", "net.constrained": constrained ? "yes" : "no"]
        }
    }

    /// Why a drop went: the hub restarting before the path being down before anything else.
    nonisolated static func cause(restart: Bool, offline: TimeInterval) -> String {
        restart ? "restart" : offline > 0 ? "offline" : "other"
    }

    /// How much of `from...to` the path was down in, from its stretches (an open one runs to `to`).
    nonisolated static func overlap(_ stretches: [(Date, Date?)], from: Date, to: Date) -> TimeInterval {
        stretches.reduce(0) { sum, s in
            let start = max(s.0, from), end = min(s.1 ?? to, to)
            return sum + max(0, end.timeIntervalSince(start))
        }
    }

    /// The path now; nil before the first.
    private(set) static var path: Path?
    /// The path's recent down stretches (the last twenty), the latest still open while it is down.
    private static var down: [(Date, Date?)] = []
    /// When the app last went to the background.
    private static var backgrounded: Date?
    private static var observers: [NSObjectProtocol] = []
    private static var running = false

    /// The path changed (`ConnectionStatus`): the scope's tags, a breadcrumb, and an offline stretch once it is back.
    static func pathChanged(_ next: Path, at now: Date = .now) {
        let was = path
        path = next
        if !next.up, was?.up != false {
            down.append((now, nil))
            if down.count > 20 { down.removeFirst(down.count - 20) }
        }
        var ended: Date?
        if next.up, let last = down.last, last.1 == nil {
            down[down.count - 1].1 = now
            ended = last.0
        }
        #if os(iOS) && canImport(Sentry)
        guard running, SentrySDK.isEnabled else { return }
        apply(next)
        if next != was {
            let crumb = Breadcrumb(level: .info, category: "persona.network")
            crumb.data = ["state": next.tags["net.state"]!, "connectivity": next.interface,
                          "expensive": next.tags["net.expensive"]!, "constrained": next.tags["net.constrained"]!]
            SentrySDK.addBreadcrumb(crumb)
        }
        if let ended, backgrounded.map({ $0 < ended }) ?? true {
            record(name: "net.offline", operation: "network.offline", from: ended, to: now,
                   data: ["down_ms": Int(now.timeIntervalSince(ended) * 1000)])
        }
        #else
        _ = ended
        #endif
    }

    /// The SDK started: the path on its scope from now on, and the socket's drops.
    static func started() {
        running = true
        #if os(iOS) && canImport(Sentry)
        if let path { apply(path) }
        LiveConnection.dropEnded = { drop, attempts in SDKLink.dropEnded(drop, attempts: attempts) }
        LiveConnection.switchEnded = { replaced in SDKLink.switchEnded(replaced) }
        observers = [NotificationCenter.default.addObserver(forName: UIApplication.didEnterBackgroundNotification, object: nil,
                                                            queue: .main) { _ in
            MainActor.assumeIsolated { SDKLink.backgrounded = .now }
        }]
        #endif
    }

    /// The SDK stopped.
    static func stopped() {
        running = false
        LiveConnection.dropEnded = nil
        LiveConnection.switchEnded = nil
        for observer in observers { NotificationCenter.default.removeObserver(observer) }
        observers = []
    }

    /// A socket that dropped said hello again.
    static func dropEnded(_ drop: LinkDrop, attempts: Int, at now: Date = .now) {
        #if os(iOS) && canImport(Sentry)
        guard running, SentrySDK.isEnabled, now > drop.at else { return }
        let offline = overlap(down, from: drop.at, to: now)
        record(name: "ws.drop", operation: "network.reconnect", from: drop.at, to: now, data: dropData(drop, attempts: attempts,
                                                                                                         offline: offline, now: now))
        #endif
    }

    /// What a drop's transaction says: its attempts, cause and lengths, and the close and error codes it ended with.
    nonisolated static func dropData(_ drop: LinkDrop, attempts: Int, offline: TimeInterval, now: Date) -> [String: Any] {
        var data: [String: Any] = [
            "attempts": attempts, "cause": cause(restart: drop.restart, offline: offline),
            "offline_ms": Int(offline * 1000), "down_ms": Int(now.timeIntervalSince(drop.at) * 1000),
        ]
        if let code = drop.closeCode { data["close_code"] = code }
        if let code = drop.errorCode { data["error_code"] = code }
        return data
    }

    /// A socket the app replaced itself said hello on its new connection.
    static func switchEnded(_ replaced: LinkSwitch, at now: Date = .now) {
        #if os(iOS) && canImport(Sentry)
        guard running, SentrySDK.isEnabled, now > replaced.at else { return }
        let offline = overlap(down, from: replaced.at, to: now)
        record(name: "ws.switch", operation: "network.reroute", from: replaced.at, to: now, data: [
            "reason": replaced.reason.rawValue, "offline_ms": Int(offline * 1000),
            "down_ms": Int(now.timeIntervalSince(replaced.at) * 1000),
        ])
        #endif
    }

    #if os(iOS) && canImport(Sentry)
    private static func apply(_ p: Path) {
        let tags = p.tags
        SentrySDK.configureScope { scope in
            for (key, value) in tags { scope.setTag(value: value, key: key) }
            scope.setContext(value: ["state": tags["net.state"]!, "interface": p.interface, "expensive": p.expensive,
                                     "constrained": p.constrained], key: "network")
        }
    }

    /// A transaction of its own from `from` to `to`, with the scope's tags and `data`.
    private static func record(name: String, operation: String, from: Date, to: Date, data: [String: Any]) {
        let t = SentrySDK.startTransaction(name: name, operation: operation)
        t.startTimestamp = from
        for (key, value) in data { t.setData(value: value, key: key) }
        t.timestamp = to // kept: the SDK sets the end only when it has none
        t.finish()
    }
    #endif
}
