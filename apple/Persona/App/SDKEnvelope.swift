import Foundation

/// What the Sentry SDK's envelopes may carry when they leave the phone (#35649, docs/apple/ios.md "Sentry SDK"): every
/// envelope passes through here on its way to the server (`SDKTelemetry`), which forwards it as it is. The SDK's own
/// options already leave out screenshots and the view hierarchy and mask every text and image in a session replay's
/// video; this is the last line, on the bytes,
/// so whatever an SDK release adds is held to the same rule as the app's error reports: no install or device id, no
/// account, no bundle identifier, no path on the device, no text the user wrote. A request is its method and its route
/// template (`/api/v1/sessions/:id/:id/items`), never its host, query or headers; a file its extension (#36371).
///
/// An envelope is a JSON header line, then for each item a JSON header line and its payload (`length` bytes, or up to the
/// next newline). Only the items the server forwards are kept, each payload rewritten; anything else is dropped.
nonisolated enum SDKEnvelope {
    /// The item types kept: errors and hangs (`event`), traces (`transaction`), release health (`session`,
    /// `sessions`), the SDK's counts of what it dropped (`client_report`), profiles (`profile_chunk`, `profile`) and a
    /// session replay's segments (`replay_video`, rewritten by `replay`). Attachments and logs are never sent.
    static let keptItems: Set<String> = ["event", "transaction", "session", "sessions", "client_report", "profile_chunk", "profile",
                                         "replay_video"]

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

    /// The headers a session replay keeps of a request to the app's own API and of its answer (the web app's lists,
    /// `web/src/lib/sentry/scrub.ts`): what kind of body it was and how big, how to cache it, when to ask again and the
    /// server's id for the request; never a cookie, a token or anything else.
    static let replayRequestHeaders = ["accept", "content-type", "content-length", "content-encoding"]
    static let replayResponseHeaders = ["content-type", "content-length", "content-encoding", "cache-control", "retry-after", "vary",
                                        "x-request-id"]

    /// Where the SDK keeps a request's details for the replay's network tab, in its breadcrumb's data
    /// (`SentryReplayNetworkDetails.replayNetworkDetailsKey`).
    static let networkDetailsKey = "__sentry_networkDetails"

    /// Breadcrumb categories a replay's recording names besides `keptCrumbs`: the app coming to the front or going to
    /// the back, and the battery (its level and whether it charges).
    static let replayCrumbs: Set<String> = ["app.foreground", "app.background", "device.battery"]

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
        if type == "replay_video" { return replay(payload, bundleID: bundleID) }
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
            crumbs["values"] = values.compactMap { crumb($0) }
            e["breadcrumbs"] = crumbs
        } else if let values = e["breadcrumbs"] as? [[String: Any]] {
            e["breadcrumbs"] = values.compactMap { crumb($0) }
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

    /// A breadcrumb that may leave, with only its kept data; nil to drop it. `also` are more categories to keep and
    /// `alsoData` more data keys (a replay's recording, `replayCrumbs`).
    static func crumb(_ c: [String: Any], also: Set<String> = [], alsoData: Set<String> = []) -> [String: Any]? {
        let category = c["category"] as? String ?? ""
        let ours = category.hasPrefix("persona.") || category.hasPrefix("sentry.")
        guard ours || keptCrumbs.contains(category) || also.contains(category) else { return nil }
        var out = c.filter { ["type", "category", "level", "timestamp"].contains($0.key) }
        if ours, let message = c["message"] { out["message"] = message }
        if let data = c["data"] as? [String: Any] {
            var kept = data.filter { keptCrumbData.contains($0.key) || alsoData.contains($0.key) }
            if let url = kept["url"] as? String { kept["url"] = urlTemplate(url) } else { kept.removeValue(forKey: "url") }
            if !kept.isEmpty { out["data"] = kept }
        }
        return out
    }

    /// A breadcrumb as the SDK may keep it (`SDKTelemetry`'s `beforeBreadcrumb`): what `crumb` keeps of it, and of a
    /// request also its start (`request_start`) and the replay's details of it (`networkDetailsKey`: its method,
    /// status, sizes and the listed headers, never a body), which the replay's recording is made from; nil to drop it.
    /// A session replay reads the scope's breadcrumbs, never an envelope's, so this is where its are scrubbed.
    static func liveCrumb(category: String, message: String?, data: [String: Any]?) -> (message: String?, data: [String: Any]?)? {
        var c: [String: Any] = ["category": category]
        if let message { c["message"] = message }
        if let data { c["data"] = data }
        guard let out = crumb(c) else { return nil }
        var kept = out["data"] as? [String: Any] ?? [:]
        if category == "http" {
            for key in ["request_start", networkDetailsKey] { if let v = data?[key] { kept[key] = v } }
        }
        return (out["message"] as? String, kept.isEmpty ? nil : kept)
    }

    // MARK: Session replay

    /// A session replay's segment as it may leave: a MessagePack map of its event (`replay_event`, scrubbed as an event
    /// is, its screens' names as text), its recording (`replay_recording`, each of its events only as `recordingEvent`
    /// keeps it) and its video (`replay_video`: every text and image in it masked by the SDK, `SDKTelemetry`). nil, and
    /// so not sent, when it is not that.
    static func replay(_ payload: Data, bundleID: String?) -> Data? {
        guard let parts = MessagePack.map(payload) else { return nil }
        let byKey = Dictionary(parts, uniquingKeysWith: { first, _ in first })
        guard let eventData = byKey["replay_event"], var event = object(eventData),
              let recording = byKey["replay_recording"], let video = byKey["replay_video"] else { return nil }
        scrubEvent(&event, bundleID: bundleID)
        if let urls = event["urls"] as? [String] { event["urls"] = urls.map { text($0, bundleID: bundleID) } }
        guard let eventOut = json(event), let recordingOut = replayRecording(recording, bundleID: bundleID) else { return nil }
        return MessagePack.pack([("replay_event", eventOut), ("replay_recording", recordingOut), ("replay_video", video)])
    }

    /// A replay's recording (its header line, then a JSON array of rrweb events) with each event as `recordingEvent`
    /// keeps it.
    static func replayRecording(_ data: Data, bundleID: String?) -> Data? {
        guard let newline = data.firstIndex(of: 0x0A), let header = object(Data(data[data.startIndex..<newline])),
              let events = (try? JSONSerialization.jsonObject(with: Data(data[data.index(after: newline)...]))) as? [[String: Any]],
              let headerOut = json(header.filter { $0.key == "segment_id" }),
              let eventsOut = try? JSONSerialization.data(withJSONObject: events.compactMap { recordingEvent($0, bundleID: bundleID) },
                                                          options: [.withoutEscapingSlashes]) else { return nil }
        var out = headerOut
        out.append(0x0A)
        out.append(eventsOut)
        return out
    }

    /// One event of a replay's recording as it may leave; nil to drop it. A touch (3) is where, never what; the screen
    /// (4) only its size; of the SDK's own (5): the video's segment and the replay's options as they are, a breadcrumb
    /// as `crumb` keeps it, a request by its route template with its method, status, sizes and listed headers. Any other
    /// is dropped.
    static func recordingEvent(_ e: [String: Any], bundleID: String?) -> [String: Any]? {
        var out = e.filter { ["type", "timestamp"].contains($0.key) }
        switch e["type"] as? Int {
        case 3:
            guard let data = e["data"] as? [String: Any] else { return nil }
            out["data"] = data.filter { ["source", "pointerId", "pointerType", "type", "id", "x", "y"].contains($0.key) && $0.value is NSNumber }
        case 4:
            out["data"] = (e["data"] as? [String: Any] ?? [:]).filter { ["width", "height"].contains($0.key) && $0.value is NSNumber }
        case 5:
            guard let data = e["data"] as? [String: Any], let tag = data["tag"] as? String,
                  let payload = data["payload"] as? [String: Any] else { return nil }
            let kept: [String: Any]?
            switch tag {
            case "video", "options": kept = payload.filter { $0.value is NSNumber || $0.value is String }
            case "breadcrumb": kept = crumb(payload, also: replayCrumbs, alsoData: ["level", "charging"])
            case "performanceSpan": kept = replaySpan(payload)
            default: kept = nil
            }
            guard let kept else { return nil }
            out["data"] = ["tag": tag, "payload": kept]
        default:
            return nil
        }
        return out
    }

    /// A request as a replay's recording shows it: its route template, its times, method, status and sizes, and of its
    /// headers only the listed ones; never its host, query or body.
    static func replaySpan(_ p: [String: Any]) -> [String: Any] {
        var out = p.filter { ["op", "startTimestamp", "endTimestamp"].contains($0.key) }
        out["description"] = urlTemplate(p["description"] as? String ?? "")
        guard let data = p["data"] as? [String: Any] else { return out }
        var kept = data.filter { ["method", "statusCode", "requestBodySize", "responseBodySize"].contains($0.key) }
        for (side, listed) in [("request", replayRequestHeaders), ("response", replayResponseHeaders)] {
            guard let detail = data[side] as? [String: Any] else { continue }
            var k = detail.filter { $0.key == "size" && $0.value is NSNumber }
            if let headers = detail["headers"] as? [String: Any] {
                let h = headers.filter { listed.contains($0.key.lowercased()) && $0.value is String }
                if !h.isEmpty { k["headers"] = h }
            }
            kept[side] = k
        }
        out["data"] = kept
        return out
    }

    /// The MessagePack a replay's segment comes in (`SentryMsgPackSerializer`): a map of up to 15 entries, each a
    /// string key (str 8) and its bytes (bin 32).
    enum MessagePack {
        static func map(_ data: Data) -> [(String, Data)]? {
            let bytes = [UInt8](data)
            guard let first = bytes.first, first & 0xF0 == 0x80 else { return nil }
            var at = 1
            var out: [(String, Data)] = []
            for _ in 0..<Int(first & 0x0F) {
                guard at + 2 <= bytes.count, bytes[at] == 0xD9 else { return nil }
                let keyLength = Int(bytes[at + 1])
                at += 2
                guard at + keyLength + 5 <= bytes.count, let key = String(bytes: bytes[at..<at + keyLength], encoding: .utf8),
                      bytes[at + keyLength] == 0xC6 else { return nil }
                at += keyLength + 1
                let length = bytes[at..<at + 4].reduce(0) { $0 << 8 | Int($1) }
                at += 4
                guard at + length <= bytes.count else { return nil }
                out.append((key, Data(bytes[at..<at + length])))
                at += length
            }
            return at == bytes.count ? out : nil
        }

        static func pack(_ entries: [(String, Data)]) -> Data? {
            guard entries.count <= 15 else { return nil }
            var out = Data([0x80 | UInt8(entries.count)])
            for (key, value) in entries {
                let k = Data(key.utf8)
                guard k.count <= 255, value.count <= Int(UInt32.max) else { return nil }
                out.append(contentsOf: [0xD9, UInt8(k.count)])
                out.append(k)
                out.append(0xC6)
                withUnsafeBytes(of: UInt32(value.count).bigEndian) { out.append(contentsOf: $0) }
                out.append(value)
            }
            return out
        }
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

    /// `data` as one gzip member (RFC 1952): the header, raw DEFLATE (what `.zlib` writes), then the CRC-32 and the size;
    /// nil when it does not compress. The app sends a scrubbed envelope this way (#38013): the server's 6 MiB limit is
    /// on the bytes as sent, and a 60 s profile chunk is some 6 to 7 MB plain and a tenth of that gzipped.
    static func gzipped(_ data: Data) -> Data? {
        guard let deflated = try? (data as NSData).compressed(using: .zlib) as Data else { return nil }
        var out = Data(capacity: deflated.count + 18)
        out.append(contentsOf: [0x1F, 0x8B, 8, 0, 0, 0, 0, 0, 0, 0xFF]) // no flags, no time, unknown system
        out.append(deflated)
        let size = UInt32(truncatingIfNeeded: data.count)
        for value in [crc32(data), size] {
            out.append(contentsOf: (0..<4).map { UInt8(truncatingIfNeeded: value >> ($0 * 8)) })
        }
        return out
    }

    /// The CRC-32 gzip's trailer holds (ISO-HDLC: reflected 0xEDB88320, all ones in and out).
    static func crc32(_ data: Data) -> UInt32 {
        var crc: UInt32 = 0xFFFF_FFFF
        let table = crcTable
        data.withUnsafeBytes { raw in
            for byte in raw.bindMemory(to: UInt8.self) {
                crc = table[Int((crc ^ UInt32(byte)) & 0xFF)] ^ (crc >> 8)
            }
        }
        return crc ^ 0xFFFF_FFFF
    }

    private static let crcTable: [UInt32] = (0..<256).map { n in
        (0..<8).reduce(UInt32(n)) { c, _ in c & 1 == 1 ? 0xEDB8_8320 ^ (c >> 1) : c >> 1 }
    }
}
