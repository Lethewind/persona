import Foundation

/// What the Sentry SDK's envelopes may carry when they leave the phone (#35649, docs/apple/ios.md "Sentry SDK"): every
/// envelope passes through here on its way to the server (`SDKTelemetry`), which forwards it as it is. The SDK's own
/// options already leave out screenshots, the view hierarchy and session replay; this is the last line, on the bytes,
/// so whatever an SDK release adds is held to the same rule as the app's error reports: no install or device id, no
/// account, no bundle identifier, no path on the device, no text the user wrote. A request is its method and its route
/// template (`/api/v1/sessions/:id/:id/items`), never its host, query or headers; a file its extension (#36371).
///
/// An envelope is a JSON header line, then for each item a JSON header line and its payload (`length` bytes, or up to the
/// next newline). Only the items the server forwards are kept, each payload rewritten; anything else is dropped.
nonisolated enum SDKEnvelope {
    /// The item types kept: errors and hangs (`event`), traces (`transaction`), release health (`session`,
    /// `sessions`), the SDK's counts of what it dropped (`client_report`) and profiles (`profile_chunk`, `profile`).
    /// Attachments, replays and logs are never sent.
    static let keptItems: Set<String> = ["event", "transaction", "session", "sessions", "client_report", "profile_chunk", "profile"]

    /// Breadcrumb categories kept: screens, the app's and the device's state, the network (`device.connectivity`),
    /// requests (`http`, by their route template), and the app's own (`persona.*`) and the SDK's (`sentry.*`) marks.
    /// Others (console lines, taps that carry a button's title) are dropped.
    static let keptCrumbs: Set<String> = ["navigation", "ui.lifecycle", "app.lifecycle", "device.orientation", "device.event",
                                          "network.event", "device.connectivity", "http"]

    /// The breadcrumb data keys kept: names the code chose and numbers, never a title or text on the screen; a
    /// request's `url` only as its template.
    static let keptCrumbData: Set<String> = ["screen", "action", "state", "position", "connectivity", "from", "to", "method",
                                             "status_code", "request_body_size", "response_body_size", "url", "expensive",
                                             "constrained"]

    /// What a request's, a file's and a database's span keeps of its data (the SDK's keys and `SDKRequests`'): its
    /// method, status and sizes, its times, its connection, which thread and whether it blocked the main one; never a
    /// URL but its template, a query, a fragment or a path.
    static let keptSpanData: Set<String> = [
        "http.request.method", "http.response.status_code", "http.response_content_length", "http.request_content_length",
        "file.size", "blocked_main_thread", "thread.id", "thread.name", "frames.delay", "db.system", "db.operation",
        "read_count", "url", "url.path", "http.error_code", "http.request.tries", "http.request.redirect_count",
        "http.request.fetch_start", "http.request.domain_lookup_start", "http.request.domain_lookup_end",
        "http.request.connect_start", "http.request.secure_connection_start", "http.request.connection_end",
        "http.request.request_start", "http.request.response_start", "http.request.response_end",
        "http.request.body.size", "http.response.body.size", "http.response.body.decoded_size", "http.response.size",
        "http.response_delivery_type", "network.protocol.name", "network.protocol.version", "network.connection.reused",
        "network.connection.cellular", "network.connection.expensive", "network.connection.constrained",
        "network.connection.multipath",
    ]

    /// The span operations whose description and data name a host, a path or a query: kept only as `span` makes them.
    static let scrubbedSpanOps = ["http", "file", "db"]

    /// A URL or a path as its route template: the API's words kept, every other segment `:id`, no scheme, host, query
    /// or fragment (`DevScrub.route`, the web's `pathPattern`), under `/api/v1` when it was the API's.
    static func urlTemplate(_ raw: String) -> String {
        let path = URLComponents(string: raw)?.path ?? raw
        // the API's own part, wherever it starts (a hub may be served under a path of its own)
        if let api = path.range(of: "/api/v1"), path[api.upperBound...].isEmpty || path[api.upperBound...].hasPrefix("/") {
            let route = DevScrub.route(String(path[api.upperBound...]))
            return "/api/v1" + (route == "/" ? "" : route)
        }
        return DevScrub.route(raw)
    }

    /// `data` (an envelope, plain) with only what may leave; nil when it is not an envelope. `bundleID` is the app's,
    /// replaced by `<app>` wherever text names it.
    static func scrubbed(_ data: Data, bundleID: String?) -> Data? {
        guard var reader = Reader(data), let header = reader.line(), var top = object(header) else { return nil }
        top.removeValue(forKey: "dsn")
        if var trace = top["trace"] as? [String: Any] {
            trace.removeValue(forKey: "user_id")
            trace.removeValue(forKey: "user_segment")
            top["trace"] = trace
        }
        guard let topLine = json(top) else { return nil }
        var out = topLine
        out.append(0x0A)
        while !reader.done {
            guard let itemLine = reader.line(), !itemLine.isEmpty else { continue }
            guard var item = object(itemLine) else { return nil }
            let payload: Data?
            if let length = item["length"] as? Int {
                payload = reader.bytes(length)
                reader.skipNewline()
            } else {
                payload = reader.line()
            }
            guard let payload else { return nil }
            guard let type = item["type"] as? String, keptItems.contains(type),
                  let kept = rewritten(type: type, payload: payload, bundleID: bundleID) else { continue }
            item["length"] = kept.count
            guard let line = json(item) else { return nil }
            out.append(line)
            out.append(0x0A)
            out.append(kept)
            out.append(0x0A)
        }
        return out
    }

    /// One item's payload with what may leave.
    static func rewritten(type: String, payload: Data, bundleID: String?) -> Data? {
        guard var body = object(payload) else { return type == "client_report" ? payload : nil }
        switch type {
        case "session":
            body.removeValue(forKey: "did")
        case "sessions":
            if let aggregates = body["aggregates"] as? [[String: Any]] {
                body["aggregates"] = aggregates.map { a in a.filter { $0.key != "did" } }
            }
        case "event", "transaction":
            scrubEvent(&body, bundleID: bundleID)
        case "profile_chunk", "profile":
            scrubProfile(&body, bundleID: bundleID)
        default:
            break
        }
        return json(body)
    }

    /// An event's or a transaction's fields that could tell the user or the device apart, or carry their text.
    static func scrubEvent(_ e: inout [String: Any], bundleID: String?) {
        for key in ["user", "server_name"] { e.removeValue(forKey: key) }
        // a failed request's event: its route template and method only, never its query, headers, cookies or body
        if let request = e["request"] as? [String: Any], let url = request["url"] as? String {
            var kept: [String: Any] = ["url": urlTemplate(url)]
            if let method = request["method"] as? String { kept["method"] = method.uppercased() }
            e["request"] = kept
        } else {
            e.removeValue(forKey: "request")
        }
        if var contexts = e["contexts"] as? [String: Any] {
            if var app = contexts["app"] as? [String: Any] {
                app.removeValue(forKey: "app_identifier")
                app.removeValue(forKey: "device_app_hash")
                contexts["app"] = app
            }
            if var device = contexts["device"] as? [String: Any] {
                device.removeValue(forKey: "name")
                contexts["device"] = device
            }
            // the SDK's locale, calendar, clock and time zone (the time zone says where the user is): the web app sends
            // none of it (#36449)
            contexts.removeValue(forKey: "culture")
            // a failed request's answer: its status and size, never its headers or cookies
            if let response = contexts["response"] as? [String: Any] {
                contexts["response"] = response.filter { ["status_code", "body_size"].contains($0.key) && $0.value is NSNumber }
            }
            e["contexts"] = contexts
        }
        if var exception = e["exception"] as? [String: Any], var values = exception["values"] as? [[String: Any]] {
            for i in values.indices {
                if let value = values[i]["value"] as? String { values[i]["value"] = text(value, bundleID: bundleID) }
                if var trace = values[i]["stacktrace"] as? [String: Any] {
                    scrubFrames(&trace)
                    values[i]["stacktrace"] = trace
                }
            }
            exception["values"] = values
            e["exception"] = exception
        }
        if var threads = e["threads"] as? [String: Any], var values = threads["values"] as? [[String: Any]] {
            for i in values.indices {
                if var trace = values[i]["stacktrace"] as? [String: Any] {
                    scrubFrames(&trace)
                    values[i]["stacktrace"] = trace
                }
            }
            threads["values"] = values
            e["threads"] = threads
        }
        if var meta = e["debug_meta"] as? [String: Any], var images = meta["images"] as? [[String: Any]] {
            for i in images.indices {
                for key in ["code_file", "debug_file"] {
                    if let path = images[i][key] as? String { images[i][key] = lastComponent(path) }
                }
            }
            meta["images"] = images
            e["debug_meta"] = meta
        }
        if var crumbs = e["breadcrumbs"] as? [String: Any], let values = crumbs["values"] as? [[String: Any]] {
            crumbs["values"] = values.compactMap(crumb)
            e["breadcrumbs"] = crumbs
        } else if let values = e["breadcrumbs"] as? [[String: Any]] {
            e["breadcrumbs"] = values.compactMap(crumb)
        }
        if let spans = e["spans"] as? [[String: Any]] {
            e["spans"] = spans.map(span)
        }
    }

    /// A span as it may leave: a request by its method and route template, a file by its extension, a database access by
    /// its operation, each with only `keptSpanData`; any other span as it is.
    static func span(_ s: [String: Any]) -> [String: Any] {
        let op = s["op"] as? String ?? ""
        guard let kind = scrubbedSpanOps.first(where: { op == $0 || op.hasPrefix($0 + ".") }) else { return s }
        var out = s
        out.removeValue(forKey: "tags")
        var data = (s["data"] as? [String: Any] ?? [:]).filter { keptSpanData.contains($0.key) }
        let description = s["description"] as? String ?? ""
        switch kind {
        case "http":
            for key in ["url", "url.path"] { if let url = data[key] as? String { data[key] = urlTemplate(url) } }
            let parts = description.split(separator: " ", maxSplits: 1).map(String.init)
            out["description"] = parts.count == 2 ? "\(parts[0]) \(urlTemplate(parts[1]))" : urlTemplate(description)
        case "file":
            data.removeValue(forKey: "url")
            data.removeValue(forKey: "url.path")
            let ext = (description as NSString).pathExtension
            out["description"] = ext.isEmpty || ext.count > 8 || !ext.allSatisfy({ $0.isLetter || $0.isNumber }) ? op : "*.\(ext.lowercased())"
        default:
            data.removeValue(forKey: "url")
            data.removeValue(forKey: "url.path")
            out["description"] = op
        }
        out["data"] = data
        return out
    }

    /// A profile with each image's and frame's path cut to its file name and the bundle identifier as `<app>` in thread
    /// names: the profiler records functions and addresses, never arguments or values.
    static func scrubProfile(_ p: inout [String: Any], bundleID: String?) {
        if var meta = p["debug_meta"] as? [String: Any], var images = meta["images"] as? [[String: Any]] {
            for i in images.indices {
                for key in ["code_file", "debug_file"] {
                    if let path = images[i][key] as? String { images[i][key] = lastComponent(path) }
                }
            }
            meta["images"] = images
            p["debug_meta"] = meta
        }
        if var profile = p["profile"] as? [String: Any] {
            if var frames = profile["frames"] as? [[String: Any]] {
                for i in frames.indices {
                    for key in ["package", "abs_path", "filename"] {
                        if let path = frames[i][key] as? String { frames[i][key] = lastComponent(path) }
                    }
                }
                profile["frames"] = frames
            }
            if var threads = profile["thread_metadata"] as? [String: [String: Any]] {
                for (id, meta) in threads {
                    var m = meta
                    if let name = m["name"] as? String { m["name"] = text(name, bundleID: bundleID) }
                    threads[id] = m
                }
                profile["thread_metadata"] = threads
            }
            p["profile"] = profile
        }
        for key in ["user", "device_id", "server_name"] { p.removeValue(forKey: key) }
    }

    /// A breadcrumb that may leave, with only its kept data; nil to drop it.
    static func crumb(_ c: [String: Any]) -> [String: Any]? {
        let category = c["category"] as? String ?? ""
        let ours = category.hasPrefix("persona.") || category.hasPrefix("sentry.")
        guard ours || keptCrumbs.contains(category) else { return nil }
        var out = c.filter { ["type", "category", "level", "timestamp"].contains($0.key) }
        if ours, let message = c["message"] { out["message"] = message }
        if let data = c["data"] as? [String: Any] {
            var kept = data.filter { keptCrumbData.contains($0.key) }
            if let url = kept["url"] as? String { kept["url"] = urlTemplate(url) } else { kept.removeValue(forKey: "url") }
            if !kept.isEmpty { out["data"] = kept }
        }
        return out
    }

    /// A stack trace's frames with each image path cut to its file name (the app's lies in a directory named by a
    /// per-install id).
    static func scrubFrames(_ trace: inout [String: Any]) {
        guard var frames = trace["frames"] as? [[String: Any]] else { return }
        for i in frames.indices {
            for key in ["package", "abs_path", "filename"] {
                if let path = frames[i][key] as? String { frames[i][key] = lastComponent(path) }
            }
        }
        trace["frames"] = frames
    }

    /// An exception's text as the app's error reports send it (`MetricKitReports.scrubbed`): the bundle identifier as
    /// `<app>`, a path on the device cut to its last component.
    static func text(_ s: String, bundleID: String?) -> String {
        MetricKitReports.scrubbed(reason: s, app: MetricKitReports.App(bundleIdentifier: bundleID, images: [], pid: 0))
    }

    static func lastComponent(_ path: String) -> String {
        guard let slash = path.lastIndex(where: { $0 == "/" || $0 == "\\" }) else { return path }
        return String(path[path.index(after: slash)...])
    }

    private static func object(_ data: Data) -> [String: Any]? {
        (try? JSONSerialization.jsonObject(with: data)) as? [String: Any]
    }

    private static func json(_ object: [String: Any]) -> Data? {
        try? JSONSerialization.data(withJSONObject: object, options: [.withoutEscapingSlashes])
    }

    /// Reads an envelope's lines and payloads.
    struct Reader {
        let data: Data
        var at: Data.Index

        init?(_ data: Data) {
            guard !data.isEmpty else { return nil }
            self.data = data
            at = data.startIndex
        }

        var done: Bool { at >= data.endIndex }

        /// The bytes up to the next newline (or the end), the newline read too; nil at the end.
        mutating func line() -> Data? {
            guard !done else { return nil }
            let end = data[at...].firstIndex(of: 0x0A) ?? data.endIndex
            let out = data[at..<end]
            at = end < data.endIndex ? data.index(after: end) : end
            return Data(out)
        }

        /// The next `count` bytes; nil when there are fewer.
        mutating func bytes(_ count: Int) -> Data? {
            guard count >= 0, data.distance(from: at, to: data.endIndex) >= count else { return nil }
            let end = data.index(at, offsetBy: count)
            defer { at = end }
            return Data(data[at..<end])
        }

        mutating func skipNewline() {
            if !done, data[at] == 0x0A { at = data.index(after: at) }
        }
    }

    // MARK: gzip

    /// The bytes a gzip member (RFC 1952) holds; nil when `data` is not one. The SDK compresses every envelope it sends.
    static func gunzipped(_ data: Data) -> Data? {
        let b = [UInt8](data.prefix(10))
        guard b.count == 10, b[0] == 0x1F, b[1] == 0x8B, b[2] == 8 else { return nil }
        let flags = b[3]
        var i = 10
        let bytes = [UInt8](data)
        if flags & 0x04 != 0 { // FEXTRA
            guard bytes.count >= i + 2 else { return nil }
            i += 2 + Int(bytes[i]) + Int(bytes[i + 1]) << 8
        }
        for flag: UInt8 in [0x08, 0x10] where flags & flag != 0 { // FNAME, FCOMMENT: zero-terminated
            guard let zero = bytes[min(i, bytes.count)...].firstIndex(of: 0) else { return nil }
            i = zero + 1
        }
        if flags & 0x02 != 0 { i += 2 } // FHCRC
        guard bytes.count >= i + 8 else { return nil }
        let deflated = Data(bytes[i..<(bytes.count - 8)])
        return try? (deflated as NSData).decompressed(using: .zlib) as Data
    }
}
