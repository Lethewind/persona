import Foundation
import Testing
@testable import Persona
import PersonaWire

/// The Agents' chats that are not open are warmed only while an Agents list is in sight (#10582): out of sight nothing
/// is read or written, coming back reads what moved at once, leaving stops a read on its way without counting it as a
/// failure, and a read that changes nothing shown leaves the cache file as it was.
@MainActor
@Suite(.serialized)
struct AgentSyncWarmingTests {
    /// The hub's side: every `/items` read, answered with `answer` (the latest page or what came after a cursor), or
    /// held until its task is cancelled. Other requests are refused.
    final class Hub: @unchecked Sendable {
        private let lock = NSLock()
        private var queries: [[String: String]] = []
        private var holding = false
        private var page: [String: JSONValue] = [:]
        private var responder: (@Sendable ([String: String]) -> [String: JSONValue])?
        private var beforeReply: (@Sendable () async -> Void)?

        var reads: [[String: String]] { lock.withLock { queries } }
        func hold(_ on: Bool) { lock.withLock { holding = on } }
        func answer(_ object: [String: JSONValue], beforeReply: (@Sendable () async -> Void)? = nil) {
            lock.withLock {
                page = object
                responder = nil
                self.beforeReply = beforeReply
            }
        }
        func answerDynamic(_ handler: @escaping @Sendable ([String: String]) -> [String: JSONValue]) {
            lock.withLock {
                responder = handler
                beforeReply = nil
            }
        }

        var transport: APIClient.Transport {
            { [self] req in try await serve(req) }
        }

        private func serve(_ req: LocalRequest) async throws -> Data {
            guard req.method == "GET", req.path.hasSuffix("/items") else { throw APIError(status: 404, message: "not here") }
            let (held, object, beforeReply) = lock.withLock {
                queries.append(req.query)
                let reply = responder?(req.query) ?? page
                return (holding, reply, self.beforeReply)
            }
            if held { try await Task.sleep(for: .seconds(60)) }
            if let beforeReply { await beforeReply() }
            return try JSONEncoder().encode(JSONValue.object(object))
        }
    }

    private let machine = "warm-" + String(UUID().uuidString.prefix(8))
    private var key: SessionKey { SessionKey(machineID: machine, sessionID: "s1") }
    private let folder = FileManager.default.temporaryDirectory.appending(path: "agent-sync-warming-\(UUID().uuidString)")

    nonisolated private static func line(_ seq: Int, _ role: String, _ text: String) -> JSONValue {
        .object(["id": .string("l\(seq)#0"), "seq": .number(Double(seq)), "ts": .string("2026-01-02T03:04:05Z"),
                 "role": .string(role), "kind": .string("text"), "text": .string(text)])
    }

    /// A model connected to `hub`, with `AgentSync` working for it and no list in sight.
    private func connected(_ hub: Hub) throws -> AppModel {
        try #require(!AgentSync.shared.warming, "the test host's own window shows an Agents list")
        let model = AppModel(stateFolder: folder)
        model.linkHooksForTests = (transport: hub.transport, socket: { SyncSocket() })
        model.connectOnly(ServerConfig(url: URL(string: "https://hub.invalid")!, token: "t"))
        model.linksUpForTests = true
        AgentSync.shared.forgetChatsForTests()
        AgentSync.shared.model = { [weak model] in model ?? AppModel.shared }
        return model
    }

    private func finish(_ model: AppModel, sight: UUID?) {
        if let sight { AgentSync.shared.listInSight(sight, false) }
        AgentSync.shared.model = { AppModel.shared }
        for link in model.links { link.live.disconnect() }
        try? FileManager.default.removeItem(at: folder)
    }

    /// The hub's list for the machine: the one session, `state` (working, idle) at `rev`.
    private func list(_ model: AppModel, state: String, rev: Int) throws {
        let row: JSONValue = .object([
            "machine_id": .string(machine), "session_id": .string("s1"), "title": .string("Chat"), "cwd": .string("/home/user/project"),
            "updated_at": .string(Date.now.ISO8601Format()), "rev": .number(Double(rev)), "state": .string(state),
            "status": .string(state == "working" ? "working" : "idle"),
        ])
        let frame = try JSONEncoder().encode(JSONValue.object(["type": .string("sessions"), "machine_id": .string(machine),
                                                               "sessions": .array([row])]))
        let ev = try #require(ServerEvent.decode(frame))
        let group = model.groupIDs.first ?? ""
        model.handle(ev.stamped(group), group: group)
    }

    private func until(_ what: String, within seconds: Double = 5, _ done: () -> Bool,
                       sourceLocation: SourceLocation = #_sourceLocation) async throws {
        let end = Date.now.addingTimeInterval(seconds)
        while !done() {
            if Date.now > end {
                Issue.record("timed out: \(what)", sourceLocation: sourceLocation)
                return
            }
            try await Task.sleep(for: .milliseconds(20))
        }
    }

    /// Long enough for a list to be flushed and a plan to run (300 ms after the last event) and pull, had it pulled.
    private func settle() async throws { try await Task.sleep(for: .milliseconds(900)) }

    @Test func outOfSightNothingIsReadAndComingIntoSightReadsWhatMovedAtOnce() async throws {
        let hub = Hub()
        hub.answer(["items": .array([Self.line(1, "user", "Plan a trip."), Self.line(2, "assistant", "A hike.")]),
                    "has_more": .bool(false), "history": .string("h1"), "to_seq": .number(2)])
        let model = try connected(hub)
        let sight = UUID()
        defer { finish(model, sight: sight) }

        try list(model, state: "idle", rev: 100)
        try await settle()
        #expect(hub.reads.isEmpty, "no Agents list in sight: nothing warmed")

        AgentSync.shared.listInSight(sight, true)
        try await until("the latest page read once a list is in sight") { hub.reads.count == 1 }
        #expect(hub.reads.first?["after_seq"] == nil) // nothing cached yet: the latest page
        try await until("the page cached") { ChatCache.load(key, in: model.stateFolder)?.covered == 2 }

        AgentSync.shared.listInSight(sight, false)
        hub.answer(["items": .array([Self.line(3, "user", "And Sunday?")]), "from_seq": .number(2), "to_seq": .number(3),
                    "more_after": .bool(false), "history": .string("h1")])
        try list(model, state: "idle", rev: 200)
        try await settle()
        #expect(hub.reads.count == 1, "out of sight again: the moved transcript waits")

        AgentSync.shared.listInSight(sight, true)
        try await until("what came after the cache read as the list is back") { hub.reads.count == 2 }
        #expect(hub.reads.last?["after_seq"] == "2")
        try await until("the line added to the cache") { ChatCache.load(key, in: model.stateFolder)?.covered == 3 }
    }

    @Test func leavingStopsAReadWithoutHoldingTheNextOne() async throws {
        let hub = Hub()
        hub.answer(["items": .array([Self.line(1, "user", "Fix the build.")]), "has_more": .bool(false), "to_seq": .number(1)])
        hub.hold(true)
        let model = try connected(hub)
        let sight = UUID()
        defer { finish(model, sight: sight) }

        try list(model, state: "working", rev: 100)
        AgentSync.shared.listInSight(sight, true)
        try await until("a read on its way") { hub.reads.count == 1 }
        AgentSync.shared.listInSight(sight, false)
        try await settle()
        #expect(ChatCache.load(key, in: model.stateFolder) == nil, "the stopped read wrote nothing")

        // A working agent is read at most once a minute and a failed read waits 30 s: a stopped one is neither.
        hub.hold(false)
        AgentSync.shared.listInSight(sight, true)
        try await until("read again at once", within: 3) { hub.reads.count == 2 }
        try await until("the page cached") { ChatCache.load(key, in: model.stateFolder)?.covered == 1 }
    }

    @Test(arguments: [false, true])
    func openingAChatReadsItsQueuedPrefetchAndPreservesItOnTheNextSave(incremental: Bool) async throws {
        let hub = Hub()
        let model = try connected(hub)
        let sight = UUID()
        defer { finish(model, sight: sight) }
        let first = Self.line(1, "user", "First")
        let second = Self.line(2, "assistant", "Second")
        var page: [String: JSONValue] = ["history": .string("h1"), "to_seq": .number(2), "has_more": .bool(false)]
        if incremental {
            let items = try JSON.decoder.decode([Item].self, from: JSONEncoder().encode(JSONValue.array([first])))
            ChatCache.save(key, items: items, hasMore: false, history: "h1", covered: 1, in: folder)
            page["from_seq"] = .number(1)
            page["items"] = .array([second])
        } else {
            page["items"] = .array([first, second])
        }
        let file = folder.appending(path: ChatCache.folder).appending(path: "\(key.machineID)_\(key.sessionID).json")
        let oldBytes = try? Data(contentsOf: file)
        let response = AsyncStream<Void>.makeStream()
        hub.answer(page) { for await _ in response.stream { break } }
        defer { response.continuation.finish() }
        try list(model, state: "idle", rev: 100)
        AgentSync.shared.listInSight(sight, true)
        try await until("prefetch reached the hub") { hub.reads.count == 1 }
        #expect(hub.reads.first?["after_seq"] == (incremental ? "1" : nil))

        // The request has read disk. Keep its result from reaching disk until after opening the chat.
        let writerGate = DispatchSemaphore(value: 0)
        CacheWrites.enqueue { _ = writerGate.wait(timeout: .now() + 15) }
        defer { writerGate.signal() }
        response.continuation.finish()
        try await until("the warmed snapshot is visible before its disk write") { ChatCache.load(key, in: folder)?.covered == 2 }
        #expect((try? Data(contentsOf: file)) == oldBytes)
        let store = model.chat(key) // cancels the warming task, whose result has already been submitted
        #expect(store.items.map(\.seq) == [1, 2])
        #expect(store.covered == 2 && store.history == "h1")

        let third = Self.line(3, "user", "Third")
        let items = try JSON.decoder.decode([Item].self, from: JSONEncoder().encode(JSONValue.array([third])))
        #expect(store.apply(items, span: ItemSpan(history: "h1", from: 2, to: 3)) == .none)
        store.flushCache()
        writerGate.signal()
        await CacheWrites.drain()
        #expect(ChatCache.load(key, in: folder)?.items.map(\.seq) == [1, 2, 3])
        #expect(ChatCache.load(key, in: folder)?.covered == 3)
    }

    @Test func aReadThatChangesNothingShownLeavesTheCacheFile() async throws {
        let hub = Hub()
        let model = try connected(hub)
        let sight = UUID()
        defer { finish(model, sight: sight) }
        let lines = [Self.line(1, "user", "Plan a trip."), Self.line(2, "assistant", "A hike.")]
        let items = try JSON.decoder.decode([Item].self, from: JSONEncoder().encode(JSONValue.array(lines)))
        ChatCache.save(key, items: items, hasMore: false, history: "h1", covered: 2, in: model.stateFolder)

        // The transcript grew by lines that show nothing.
        hub.answer(["items": .array([]), "from_seq": .number(2), "to_seq": .number(5), "more_after": .bool(false),
                    "history": .string("h1")])
        try list(model, state: "idle", rev: 100)
        AgentSync.shared.listInSight(sight, true)
        try await until("the read after the cache") { hub.reads.count == 1 }
        try await settle()
        #expect(ChatCache.load(key, in: model.stateFolder)?.covered == 2, "not written again for nothing")

        // Then by a line that shows: written, from the cursor the file still has.
        hub.answer(["items": .array([Self.line(6, "user", "And Sunday?")]), "from_seq": .number(2), "to_seq": .number(6),
                    "more_after": .bool(false), "history": .string("h1")])
        try list(model, state: "idle", rev: 200)
        try await until("the next read") { hub.reads.count == 2 }
        #expect(hub.reads.last?["after_seq"] == "2")
        try await until("the line added to the cache") { ChatCache.load(key, in: model.stateFolder)?.covered == 6 }
        #expect(ChatCache.load(key, in: model.stateFolder)?.items.map(\.seq) == [1, 2, 6])
    }

    @Test func fallbackWatermarkPullbackAndEmptyLatestPrefixKeepDiskCacheConsistent() async throws {
        let hub = Hub()
        let model = try connected(hub)
        let sight = UUID()
        defer { finish(model, sight: sight) }
        let initialLines = [Self.line(1, "user", "Plan a trip."), Self.line(2, "assistant", "A hike.")]
        let initialItems = try JSON.decoder.decode([Item].self, from: JSONEncoder().encode(JSONValue.array(initialLines)))
        ChatCache.save(key, items: initialItems, hasMore: false, history: "h1", covered: 5, in: model.stateFolder)

        // 1. Degraded fallback response must never overwrite the healthy cache file.
        hub.answer(["items": .array([Self.line(6, "assistant", "Degraded")]), "from_seq": .number(5), "to_seq": .number(6),
                    "more_after": .bool(false), "history": .string("h1"), "fallback": .bool(true)])
        try list(model, state: "idle", rev: 100)
        AgentSync.shared.listInSight(sight, true)
        try await until("fallback read completed") { hub.reads.count == 1 }
        try await settle()
        #expect(ChatCache.load(key, in: model.stateFolder)?.covered == 5)
        #expect(ChatCache.load(key, in: model.stateFolder)?.items.map(\.seq) == [1, 2])

        // 2. Watermark pullback updates disk covered even when visible items are unchanged.
        hub.answer(["items": .array([]), "from_seq": .number(5), "to_seq": .number(6), "committed_to_seq": .number(2),
                    "more_after": .bool(false), "history": .string("h1")])
        try list(model, state: "idle", rev: 200)
        try await until("watermark pullback written") { ChatCache.load(key, in: model.stateFolder)?.covered == 2 }
        #expect(ChatCache.load(key, in: model.stateFolder)?.items.map(\.seq) == [1, 2])

        // 3. Authoritative latest page whose committed prefix is empty clears stale disk cache instead of keeping h1.
        hub.answer(["items": .array([Self.line(1, "user", "Live only")]), "has_more": .bool(false),
                    "history": .string("h2"), "to_seq": .number(1), "committed_to_seq": .number(0)])
        try list(model, state: "idle", rev: 300)
        try await until("stale cache cleared on empty committed latest page") { ChatCache.load(key, in: model.stateFolder) == nil }
        #expect(!ChatCache.hasCacheFile(key, in: model.stateFolder))

        // 4. Corrupt legacy cache whose load() truncates to nil is still removed on disk when the latest page has an
        // empty committed prefix (committed_to_seq == 0).
        var liveDup = Item(id: "1@live#0", seq: 1, ts: nil, role: "user", kind: .text, text: "Hello",
                           toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
        liveDup.clientMsgID = "cid-corrupt"
        var diskDup = Item(id: "1@disk#0", seq: 1, ts: nil, role: "user", kind: .text, text: "Hello",
                           toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
        diskDup.clientMsgID = "cid-corrupt"
        ChatCache.save(key, items: [liveDup, diskDup], hasMore: false, history: "h-corrupt", covered: 1, in: model.stateFolder)
        #expect(ChatCache.load(key, in: model.stateFolder) == nil)
        #expect(ChatCache.hasCacheFile(key, in: model.stateFolder))
        hub.answer(["items": .array([Self.line(1, "user", "Live only")]), "has_more": .bool(false),
                    "history": .string("h3"), "to_seq": .number(1), "committed_to_seq": .number(0)])
        try list(model, state: "idle", rev: 400)
        try await until("corrupt legacy cache file deleted") { !ChatCache.hasCacheFile(key, in: model.stateFolder) }
    }

    @Test func visibleChatStallCatchUpDoesNotMarkFallbackCaughtUpAndAdvancesPaginatedReread() async throws {
        let hub = Hub()
        let model = try connected(hub)
        let owner = UUID()
        defer {
            model.unsubscribe(key, by: owner)
            finish(model, sight: nil)
        }
        try list(model, state: "idle", rev: 100)
        let store = model.chat(key)
        model.subscribe(key, by: owner)
        let seeded = (1...3).map {
            Item(id: "\($0)#0", seq: $0, ts: nil, role: "assistant", kind: .text, text: "committed \($0)",
                 toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
        } + (4...10).map {
            Item(id: "\($0)@live#0", seq: $0, ts: nil, role: "assistant", kind: .thinking, text: "live \($0)",
                 toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
        }
        #expect(store.apply(seeded, span: ItemSpan(history: "h1", from: nil, to: 10, committedToSeq: 3),
                            backlog: true, hasMore: false) == .none)
        try list(model, state: "idle", rev: 200)

        // 1. A degraded fallback response during visible catch-up must NOT mark revReads answered or caughtUpFor set.
        hub.answer(["items": .array([Self.line(4, "assistant", "degraded")]), "from_seq": .number(3), "to_seq": .number(4),
                    "more_after": .bool(false), "history": .string("h1"), "fallback": .bool(true)])
        let afterFallback = try await AgentSync.shared.catchUpVisibleForTests(key)
        #expect(afterFallback.revUnread)
        #expect(afterFallback.caughtUpFor == nil)

        // 2. Next non-fallback paginated re-read (committed 3->5, to=7, more_after=true) must continue at after_seq=7
        // (never falling back to stableCovered=5) and mark the visible chat caught up once complete.
        let beforeReads = hub.reads.count
        hub.answerDynamic { query in
            if query["after_seq"] == "3" {
                return [
                    "items": .array((4...7).map { Self.line($0, "assistant", "disk \($0)") }),
                    "from_seq": .number(3), "to_seq": .number(7), "committed_to_seq": .number(5),
                    "more_after": .bool(true), "history": .string("h1"),
                ]
            }
            return [
                "items": .array((8...10).map { Self.line($0, "assistant", "disk \($0)") }),
                "from_seq": .number(7), "to_seq": .number(10),
                "more_after": .bool(false), "history": .string("h1"),
            ]
        }
        let afterReal = try await AgentSync.shared.catchUpVisibleForTests(key)
        let followUpCursors = hub.reads.dropFirst(beforeReads).compactMap { $0["after_seq"] }
        #expect(followUpCursors == ["3", "7"])
        #expect(!afterReal.revUnread)
        #expect(store.committedToSeq == nil && store.covered == 10)

        // 3. Healthy page 1 (.fill) followed by a degraded fallback page 2 must NOT mark revReads answered or caughtUpFor set.
        store.replace(with: seeded, hasMore: false, span: ItemSpan(history: "h1", from: nil, to: 10, committedToSeq: 3))
        try list(model, state: "idle", rev: 300)
        hub.answerDynamic { query in
            if query["after_seq"] == "3" {
                return [
                    "items": .array((4...5).map { Self.line($0, "assistant", "disk \($0)") }),
                    "from_seq": .number(3), "to_seq": .number(5),
                    "more_after": .bool(true), "history": .string("h1"),
                ]
            }
            return [
                "items": .array([Self.line(6, "assistant", "degraded page 2")]),
                "from_seq": .number(5), "to_seq": .number(6),
                "more_after": .bool(false), "history": .string("h1"), "fallback": .bool(true),
            ]
        }
        let afterFollowUpFallback = try await AgentSync.shared.catchUpVisibleForTests(key)
        #expect(afterFollowUpFallback.revUnread)
        #expect(afterFollowUpFallback.caughtUpFor == nil)

        // 4. Healthy shrink page 1 (.reload) followed by a degraded fallback reload must NOT mark revReads answered or caughtUpFor set.
        store.replace(with: seeded, hasMore: false, span: ItemSpan(history: "h1", from: nil, to: 10, committedToSeq: 3))
        try list(model, state: "idle", rev: 400)
        hub.answerDynamic { query in
            if query["after_seq"] != nil {
                return [
                    "items": .array([Self.line(4, "assistant", "shrunk")]),
                    "from_seq": .number(3), "to_seq": .number(4),
                    "more_after": .bool(false), "history": .string("h1"),
                ]
            }
            return [
                "items": .array([Self.line(4, "assistant", "degraded reload")]),
                "has_more": .bool(false), "to_seq": .number(4),
                "history": .string("h1"), "fallback": .bool(true),
            ]
        }
        let afterReloadFallback = try await AgentSync.shared.catchUpVisibleForTests(key)
        #expect(afterReloadFallback.revUnread)
        #expect(afterReloadFallback.caughtUpFor == nil)

        // 5. Symmetric paginated pullInto case: committed jumps 3->8 while page 1 only reads through to=5;
        // follow-up must continue at after_seq=5 instead of skipping 6..8.
        store.replace(with: seeded, hasMore: false, span: ItemSpan(history: "h1", from: nil, to: 10, committedToSeq: 3))
        let beforeRaised = hub.reads.count
        hub.answerDynamic { query in
            if query["after_seq"] == "3" {
                return [
                    "items": .array((4...5).map { Self.line($0, "assistant", "disk \($0)") }),
                    "from_seq": .number(3), "to_seq": .number(5), "committed_to_seq": .number(8),
                    "more_after": .bool(true), "history": .string("h1"),
                ]
            }
            return [
                "items": .array((6...10).map { Self.line($0, "assistant", "disk \($0)") }),
                "from_seq": .number(5), "to_seq": .number(10),
                "more_after": .bool(false), "history": .string("h1"),
            ]
        }
        let afterRaised = try await AgentSync.shared.catchUpVisibleForTests(key)
        let raisedCursors = hub.reads.dropFirst(beforeRaised).compactMap { $0["after_seq"] }
        #expect(raisedCursors == ["3", "5"])
        #expect(!afterRaised.revUnread)
        #expect(store.committedToSeq == nil && store.covered == 10)

        // 6. Single-page non-fallback catch-up clears revUnread and stamps caughtUpFor.
        try list(model, state: "idle", rev: 500)
        hub.answer(["items": .array([Self.line(11, "assistant", "fresh 11")]), "from_seq": .number(10), "to_seq": .number(11),
                    "more_after": .bool(false), "history": .string("h1")])
        let afterSingle = try await AgentSync.shared.catchUpVisibleForTests(key)
        #expect(!afterSingle.revUnread)
        #expect(afterSingle.caughtUpFor != nil)
    }
}
