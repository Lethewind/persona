import Foundation
import PersonaWire
#if os(iOS) && canImport(Sentry)
@preconcurrency import Sentry
import UIKit
#endif

/// Every request to the hub as a span, for the Sentry SDK (#36371, docs/apple/ios.md "Sentry SDK"). The SDK's own
/// request spans exist only inside a transaction it is running (a screen loading), which most of the app's requests are
/// not; these come from each request's `URLSessionTaskMetrics` (`HubRedirects.measured`), with the same attribute names
/// as the web app's request spans, so one query reads both:
///
/// - `http.request.method`, `url.path` (the route template, `SDKEnvelope.urlTemplate`), `http.response.status_code` (0
///   without an answer) and, for a failed one, `http.error_code` (its `URLError` code: -1001 timed out, -1009 offline);
/// - the times of its last try, in seconds since 1970: `http.request.fetch_start`, `domain_lookup_start` / `_end`,
///   `connect_start`, `secure_connection_start`, `connection_end`, `request_start`, `response_start`, `response_end`;
/// - its sizes: `http.response.body.size` (as sent, compressed when it was), `http.response.body.decoded_size`,
///   `http.response.size` (with its headers), `http.request.body.size`;
/// - its connection: `network.protocol.name` / `version`, `network.connection.reused`, `cellular`, `expensive`,
///   `constrained`, `multipath`, and how it was fetched (`http.response_delivery_type`: `network`, `cache`, `push`);
///   `http.request.tries` (its tries, redirects included) and `http.request.redirect_count`.
///
/// The spans go in batches, as the children of one `http.requests` transaction (op `http.batch`): one envelope at most
/// every `flushAfter` seconds or `batchMost` requests, and at once as the app goes to the background, instead of one per
/// request. The SDK's own envelopes and the app's error reports are not measured (each would be another request).
/// Never a host, an address, a query or a header.
enum SDKRequests {
    /// A batch goes this long after its first request, or once it has `batchMost`.
    nonisolated static let flushAfter: TimeInterval = 20
    nonisolated static let batchMost = 40
    /// The app's own reports, which are never measured.
    nonisolated static let unmeasured = ["/api/v1/telemetry/", "/api/v1/error-reports"]

    /// One finished request, as its span will say it.
    nonisolated struct Request: Sendable, Equatable {
        var name: String
        var start: Date
        var end: Date
        var failed: Bool
        var numbers: [String: Double]
        var words: [String: String]
        var flags: [String: Bool]
    }

    /// A request's span, from its task and metrics; nil for one that is never measured.
    nonisolated static func request(method: String?, url: URL?, status: Int?, error: Error?, metrics: Metrics) -> Request? {
        guard let url, let start = metrics.start, let end = metrics.end, end >= start else { return nil }
        // anywhere in the path: a hub may be served under a path of its own
        if unmeasured.contains(where: { url.path.contains($0) }) { return nil }
        let method = (method ?? "GET").uppercased()
        let route = SDKEnvelope.urlTemplate(url.absoluteString)
        var numbers: [String: Double] = ["http.response.status_code": Double(status ?? 0), "http.request.tries": Double(metrics.tries),
                                         "http.request.redirect_count": Double(metrics.redirects)]
        if let code = (error as? URLError)?.code.rawValue { numbers["http.error_code"] = Double(code) }
        for (key, date) in metrics.times { numbers["http.request.\(key)"] = date.timeIntervalSince1970 }
        for (key, value) in metrics.sizes { numbers[key] = Double(value) }
        var words = ["http.request.method": method, "url.path": route, "http.response_delivery_type": metrics.fetch]
        if let p = metrics.protocolName {
            let (name, version) = protocolParts(p)
            words["network.protocol.name"] = name
            if let version { words["network.protocol.version"] = version }
        }
        let failed = error != nil || (status ?? 0) >= 500 || status == nil
        return Request(name: "\(method) \(route)", start: start, end: end, failed: failed, numbers: numbers, words: words, flags: metrics.flags)
    }

    /// `h2` as `http` `2`, `http/1.1` as `http` `1.1`, `h3` as `http` `3`.
    nonisolated static func protocolParts(_ alpn: String) -> (String, String?) {
        let p = alpn.lowercased()
        if p.hasPrefix("http/") { return ("http", String(p.dropFirst(5))) }
        if p == "h2" || p == "h3" { return ("http", String(p.dropFirst())) }
        return (p.count <= 16 && p.allSatisfy { $0.isLetter || $0.isNumber || "/.-".contains($0) } ? p : "other", nil)
    }

    /// What a request's metrics say, read once (URLSessionTaskMetrics cannot be built in a test).
    nonisolated struct Metrics: Sendable {
        var start: Date?
        var end: Date?
        var tries = 1
        var redirects = 0
        var times: [String: Date] = [:]
        var sizes: [String: Int64] = [:]
        var fetch = "network"
        var protocolName: String?
        var flags: [String: Bool] = [:]

        init(start: Date?, end: Date?) {
            self.start = start
            self.end = end
        }

        init(_ m: URLSessionTaskMetrics) {
            start = m.taskInterval.start
            end = m.taskInterval.end
            tries = max(1, m.transactionMetrics.count)
            redirects = m.redirectCount
            guard let t = m.transactionMetrics.last else { return }
            let named: [(String, Date?)] = [
                ("fetch_start", t.fetchStartDate), ("domain_lookup_start", t.domainLookupStartDate),
                ("domain_lookup_end", t.domainLookupEndDate), ("connect_start", t.connectStartDate),
                ("secure_connection_start", t.secureConnectionStartDate), ("connection_end", t.connectEndDate),
                ("request_start", t.requestStartDate), ("response_start", t.responseStartDate), ("response_end", t.responseEndDate),
            ]
            for (key, date) in named { if let date { times[key] = date } }
            sizes = ["http.response.body.size": t.countOfResponseBodyBytesReceived,
                     "http.response.body.decoded_size": t.countOfResponseBodyBytesAfterDecoding,
                     "http.response.size": t.countOfResponseBodyBytesReceived + t.countOfResponseHeaderBytesReceived,
                     "http.request.body.size": t.countOfRequestBodyBytesSent]
            fetch = switch t.resourceFetchType {
            case .localCache: "cache"
            case .serverPush: "push"
            default: "network"
            }
            protocolName = t.networkProtocolName
            flags = ["network.connection.reused": t.isReusedConnection, "network.connection.cellular": t.isCellular,
                     "network.connection.expensive": t.isExpensive, "network.connection.constrained": t.isConstrained,
                     "network.connection.multipath": t.isMultipath]
        }
    }

    private static var batch: [Request] = []
    private static var due: Task<Void, Never>?
    private static var observer: NSObjectProtocol?

    /// The SDK started: each request to the hub is measured from now on.
    static func started() {
        HubRedirects.measured = { @Sendable task, metrics in
            let http = task.response as? HTTPURLResponse
            guard let r = SDKRequests.request(method: task.originalRequest?.httpMethod, url: task.originalRequest?.url,
                                              status: http?.statusCode, error: task.error, metrics: Metrics(metrics)) else { return }
            Task { @MainActor in SDKRequests.add(r) }
        }
        #if os(iOS) && canImport(Sentry)
        observer = NotificationCenter.default.addObserver(forName: UIApplication.didEnterBackgroundNotification, object: nil,
                                                          queue: .main) { _ in
            MainActor.assumeIsolated { SDKRequests.flush() }
        }
        #endif
    }

    /// The SDK stopped: nothing more is measured, and what waits is dropped.
    static func stopped() {
        HubRedirects.measured = nil
        if let observer { NotificationCenter.default.removeObserver(observer) }
        observer = nil
        due?.cancel()
        due = nil
        batch = []
    }

    static func add(_ r: Request) {
        batch.append(r)
        if batch.count >= batchMost {
            flush()
        } else if due == nil {
            due = Task { @MainActor in
                try? await Task.sleep(for: .seconds(flushAfter))
                guard !Task.isCancelled else { return }
                SDKRequests.flush()
            }
        }
    }

    /// The batch as one transaction with a span for each request.
    static func flush() {
        due?.cancel()
        due = nil
        #if os(iOS) && canImport(Sentry)
        let requests = batch
        batch = []
        guard !requests.isEmpty, SentrySDK.isEnabled,
              let start = requests.map(\.start).min(), let end = requests.map(\.end).max() else { return }
        let t = SentrySDK.startTransaction(name: "http.requests", operation: "http.batch")
        t.startTimestamp = start
        t.setData(value: requests.count, key: "requests")
        for r in requests {
            let span = t.startChild(operation: "http.client", description: r.name)
            span.startTimestamp = r.start
            for (key, value) in r.numbers { span.setData(value: value, key: key) }
            for (key, value) in r.words { span.setData(value: value, key: key) }
            for (key, value) in r.flags { span.setData(value: value, key: key) }
            span.status = r.failed ? .internalError : .ok
            span.timestamp = r.end // kept: the SDK sets the end only when it has none
            span.finish()
        }
        t.timestamp = end
        t.finish()
        #else
        batch = []
        #endif
    }
}
