import Foundation
import Observation
import Synchronization
import Testing
@testable import Persona
import PersonaWire

@MainActor
struct ChatStoreTests {
    private func item(_ seq: Int, _ kind: ItemKind, role: String = "assistant", text: String? = nil, tool: String? = nil, id: String? = nil) -> Item {
        Item(id: "\(seq)#0", seq: seq, ts: nil, role: role, kind: kind, text: text, toolUseID: id, toolName: tool, toolInput: nil, isError: nil, image: nil)
    }

    @Test func cachedTranscriptKeepsOnlyPublicExtensionViews() throws {
        let root = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: root) }
        let key = SessionKey(machineID: "fixture", sessionID: "cards")
        let copy = #"{"sections":[{"items":[{"type":"button","title":"Copy","action":{"id":"copy","copy":{"sensitive":true,"text":"private fixture"}}}]}]}"#
        let safe = ExtensionView(title: "Public view")
        var message = item(1, .text, text: "Before\n```persona-view\n" + copy + "\n```\nAfter")
        message.toolViews = [try JSONDecoder().decode(ExtensionView.self, from: Data(copy.utf8)), safe]
        ChatCache.save(key, items: [message], hasMore: false, in: root)
        let saved = try #require(ChatCache.load(key, in: root)?.items.first)
        #expect(saved.toolViews == [safe])
        #expect(saved.text?.hasPrefix("Before") == true && saved.text?.hasSuffix("After") == true)
        let file = root.appending(path: ChatCache.folder).appending(path: "fixture_cards.json")
        #expect(try !String(contentsOf: file, encoding: .utf8).contains("private fixture"))
    }

    @Test func liveTextPresenceDoesNotPublishEveryDelta() {
        let store = ChatStore(key: SessionKey(machineID: "test", sessionID: "reply-presence"))
        store.showLive("A")
        #expect(store.hasLiveText)
        nonisolated(unsafe) var changed = false
        withObservationTracking { _ = store.hasLiveText } onChange: { changed = true }
        store.showLive("A longer reply")
        #expect(!changed)
        store.showLive("")
        #expect(changed && !store.hasLiveText)
    }

    @Test func backgroundFlushAndLastUnsubscribeKeepTheNewestChatSnapshot() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) })
        let key = SessionKey(machineID: "cache", sessionID: "flush")
        let store = model.chat(key)
        let owner = UUID(), another = UUID()
        model.subscribe(key, by: owner)
        model.subscribe(key, by: another)
        let first = item(1, .text, text: "First")
        store.apply([first], span: ItemSpan(history: "sample", from: 0, to: 1))
        model.flushChatCaches()
        await CacheWrites.drain()
        #expect(ChatCache.load(key, in: folder)?.items == [first])

        let second = item(2, .text, text: "Second")
        store.apply([second], span: ItemSpan(history: "sample", from: 1, to: 2))
        model.unsubscribe(key, by: owner)
        try await Task.sleep(for: .milliseconds(2200))
        await CacheWrites.drain()
        #expect(ChatCache.load(key, in: folder)?.covered == 1)
        store.apply([], span: ItemSpan(history: "sample", from: 2, to: 3)) // a line with no display item
        model.unsubscribe(key, by: another)
        await CacheWrites.drain()
        let reopened = ChatStore(key: key, cacheFolder: folder)
        #expect(reopened.items == [first, second])
        #expect(reopened.covered == 3)
    }

    @Test func queuedChatFlushesKeepTheirOrderAndSkipIdenticalBytes() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }
        let key = SessionKey(machineID: "cache", sessionID: "order")
        let store = ChatStore(key: key, cacheFolder: folder)
        let first = item(1, .text, text: "First")
        let latest = item(2, .text, text: "Latest")
        store.apply([first], span: ItemSpan(history: "sample", from: 0, to: 1))
        store.flushCache()
        store.apply([latest], span: ItemSpan(history: "sample", from: 1, to: 2))
        store.flushCache()
        await CacheWrites.drain()
        let cached = try #require(ChatCache.load(key, in: folder))
        #expect(cached.items == [first, latest] && cached.covered == 2)

        let file = folder.appending(path: ChatCache.folder).appending(path: "cache_order.json")
        let attrs = try FileManager.default.attributesOfItem(atPath: file.path)
        let inode = try #require(attrs[.systemFileNumber] as? NSNumber)
        ChatCache.save(key, items: cached.items, hasMore: cached.hasMore, history: cached.history, covered: cached.covered, in: folder)
        #expect(try FileManager.default.attributesOfItem(atPath: file.path)[.systemFileNumber] as? NSNumber == inode)
    }

    @Test func reopeningAnEvictedChatReadsItsQueuedSnapshotAndKeepsLaterItems() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) })
        let key = SessionKey(machineID: "cache", sessionID: "reopen")
        let first = item(1, .text, text: "First")
        let second = item(2, .text, text: "Second")
        let third = item(3, .text, text: "Third")
        ChatCache.save(key, items: [first], hasMore: false, history: "sample", covered: 1, in: folder)
        let file = folder.appending(path: ChatCache.folder).appending(path: "cache_reopen.json")
        let originalBytes = try Data(contentsOf: file)
        let store = model.chat(key)
        let writerGate = DispatchSemaphore(value: 0)
        CacheWrites.enqueue { _ = writerGate.wait(timeout: .now() + 5) }
        defer { writerGate.signal() }

        store.apply([second], span: ItemSpan(history: "sample", from: 1, to: 2), backlog: true, hasMore: true)
        for index in 0..<AppModel.keptChats {
            _ = model.chat(SessionKey(machineID: "cache", sessionID: "other-\(index)"))
        }
        #expect(model.existingChat(key) == nil)
        #expect(try Data(contentsOf: file) == originalBytes, "eviction has submitted the write, but disk still has the older file")
        let reopened = model.chat(key)
        #expect(reopened !== store)
        #expect(reopened.items == [first, second])
        #expect(reopened.history == "sample" && reopened.covered == 2 && reopened.hasMore)

        reopened.apply([third], span: ItemSpan(history: "sample", from: 2, to: 3))
        reopened.flushCache()
        writerGate.signal()
        await CacheWrites.drain()
        let persisted = try #require(ChatCache.load(key, in: folder))
        #expect(persisted.items == [first, second, third])
        #expect(persisted.covered == 3)
    }

    @Test(arguments: [false, true])
    func replacingHistoryKeepsTheLastValidCacheUntilTheReplacementPageArrives(pendingOldSnapshot: Bool) async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }
        let key = SessionKey(machineID: "cache", sessionID: "replacement")
        let first = item(1, .text, text: "Old first item")
        let second = item(2, .text, text: "Old second item")
        ChatCache.save(key, items: [first], hasMore: false, history: "old", covered: 1, in: folder)
        let store = ChatStore(key: key, cacheFolder: folder)
        if pendingOldSnapshot {
            // Leave a scheduled write that will read the store's state when it runs.
            store.apply([second], span: ItemSpan(history: "old", from: 1, to: 2))
        }

        let partial = item(4, .text, text: "Partial replacement")
        #expect(store.apply([partial], span: ItemSpan(history: "new", from: 3, to: 4)) == .reload)
        #expect(store.items.isEmpty)
        store.flushCache()
        await CacheWrites.drain()
        let firstReopen = ChatStore(key: key, cacheFolder: folder)
        let oldItems = pendingOldSnapshot ? [first, second] : [first]
        #expect(firstReopen.items == oldItems)
        #expect(firstReopen.history == "old" && firstReopen.covered == oldItems.count)

        // Another continuation arrived during the reload. It still cannot supply the missing baseline.
        store.apply([partial], span: ItemSpan(history: "new", from: 3, to: 4))
        store.flushCache()
        await CacheWrites.drain()
        #expect(ChatCache.load(key, in: folder)?.items == oldItems)

        let replacement = item(5, .text, text: "Replacement page")
        store.replace(with: [replacement], hasMore: false, span: ItemSpan(history: "new", from: nil, to: 5))
        store.flushCache()
        await CacheWrites.drain()
        let secondReopen = ChatStore(key: key, cacheFolder: folder)
        #expect(secondReopen.items == [replacement])
        #expect(secondReopen.history == "new" && secondReopen.covered == 5)

        store.replace(with: [], hasMore: false, span: ItemSpan(history: "empty", from: nil, to: 0))
        store.flushCache()
        await CacheWrites.drain()
        #expect(ChatCache.load(key, in: folder) == nil, "a confirmed empty page invalidates the old disk cache")
    }

    @Test func aQueuedChatRemovalHidesOldBytesAndFollowsOlderWrites() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }
        let key = SessionKey(group: "test-group", machineID: "cache", sessionID: "remove")
        let old = item(1, .text, text: "First")
        ChatCache.save(key, items: [old], hasMore: false, in: folder)
        let store = ChatStore(key: key, cacheFolder: folder)
        let waitForRemoval = DispatchSemaphore(value: 0)
        CacheWrites.enqueue { _ = waitForRemoval.wait(timeout: .now() + 5) }
        store.apply([item(2, .text, text: "Second")], span: ItemSpan(history: "old", from: 1, to: 2))
        store.flushCache()
        ChatCache.queueRemoval(group: key.group, in: folder)
        #expect(ChatStore(key: key, cacheFolder: folder).items.isEmpty)
        waitForRemoval.signal()
        await CacheWrites.drain()
        #expect(ChatCache.load(key, in: folder) == nil)
    }

    @Test func groupsToolRunsAndAttachesResults() {
        let items = [
            item(1, .text, role: "user", text: "hi"),
            item(2, .thinking, text: "plan"),
            item(3, .toolUse, tool: "Bash", id: "a"),
            item(4, .toolResult, role: "user", text: "ok", id: "a"),
            item(5, .thinking, text: "next"),
            item(6, .toolUse, tool: "Read", id: "b"),
            item(7, .text, text: "done"),
        ]
        let rows = ChatStore.buildRows(items)
        #expect(rows.count == 4)
        guard case .tools(let steps) = rows[2] else { Issue.record("expected tools"); return }
        #expect(steps.count == 3)
        if case .call(let c) = steps[0] { #expect(c.result?.text == "ok") } else { Issue.record("expected call") }
    }

    /// `backlogBuilt` turns true only once the first backlog is in `blocks` (#597): a cold start with the chat cached looked
    /// for the saved reading place in the cache's lines, the page already merged, and gave up on it.
    @Test func backlogBuiltWaitsForTheBacklogsLines() async throws {
        let s = ChatStore(key: SessionKey(machineID: "test", sessionID: UUID().uuidString)) // nothing on disk
        s.merge([item(9, .text, role: "user", text: "最后一问"), item(10, .text, text: "最后一答")]) // the cache's tail
        try await Task.sleep(for: .milliseconds(200))
        #expect(!s.loadedOnce && !s.backlogBuilt)

        let page = (1...10).map { item($0, .text, role: $0 % 2 == 1 ? "user" : "assistant", text: "第 \($0) 条") }
        s.merge(page, backlog: true, hasMore: false)
        #expect(s.loadedOnce)
        #expect(!s.backlogBuilt && s.isRebuilding) // merged, its lines not built yet
        for _ in 0..<50 where !s.backlogBuilt { try await Task.sleep(for: .milliseconds(20)) }
        #expect(s.backlogBuilt && !s.isRebuilding)
        #expect(s.rows.count == 10) // built from the whole page
    }

    @Test func aBacklogWithNothingNewIsBuiltAtOnce() async throws {
        let s = ChatStore(key: SessionKey(machineID: "test", sessionID: UUID().uuidString))
        let items = [item(1, .text, role: "user", text: "问"), item(2, .text, text: "答")]
        s.merge(items)
        for _ in 0..<50 where s.rows.count < 2 { try await Task.sleep(for: .milliseconds(20)) }
        s.merge(items, backlog: true, hasMore: false) // the hub's page holds what the cache had: no rebuild comes
        #expect(s.backlogBuilt)
    }

    @Test func everyOlderCacheFolderIsRemovedNotOnlyThePreviousOne() throws {
        let base = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        defer { try? FileManager.default.removeItem(at: base) }
        let older = ["chats", "chats-v2", "chats-v11", "chats-v16"]
        let others = [ChatCache.folder, "chat-images", "chats-vX", "state"]
        for name in older + others {
            try FileManager.default.createDirectory(at: base.appending(path: name), withIntermediateDirectories: true)
        }
        ChatCache.removeOlderFolders(in: base)
        let left = try FileManager.default.contentsOfDirectory(atPath: base.path)
        #expect(Set(left) == Set(others))
    }

    @Test func duplicateCachedIDsDoNotCrashWhenBacklogRepeatsThem() throws {
        let key = SessionKey(machineID: "test", sessionID: UUID().uuidString)
        let folder = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: folder) }
        let cached = item(1, .text, text: "cached")
        ChatCache.save(key, items: [cached, cached], hasMore: false, in: folder)
        let s = ChatStore(key: key, cacheFolder: folder)
        var fresh = cached
        fresh.text = "fresh"
        #expect(s.apply([fresh], span: ItemSpan(history: "h", from: nil, to: 1), backlog: true, hasMore: false) == .none)
        #expect(s.items.count == 1)
        #expect(s.items.first?.text == "fresh")
    }

    @Test func duplicateIDsInOneBacklogKeepTheNewestCopy() {
        let s = ChatStore(key: SessionKey(machineID: "test", sessionID: UUID().uuidString))
        let old = item(1, .text, text: "old")
        var newest = old
        newest.text = "newest"
        s.merge([old, newest], backlog: true, hasMore: false)
        #expect(s.items.count == 1)
        #expect(s.items.first?.text == "newest")
    }

    @Test func duplicateCachedIDsKeepTheNewestCopyBeforeAnEmptyMerge() throws {
        let key = SessionKey(machineID: "test", sessionID: UUID().uuidString)
        let folder = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: folder) }
        var old = item(1, .text, text: "old")
        old.supervisionUser = true
        var newest = old
        newest.text = "newest"
        newest.supervisionUser = nil
        ChatCache.save(key, items: [old, newest], hasMore: false, in: folder)
        let s = ChatStore(key: key, cacheFolder: folder)
        s.merge([])
        #expect(s.items.count == 1)
        #expect(s.items.first?.text == "newest")
        #expect(s.items.first?.supervisionUser == true)
    }

    @Test func interleavedDuplicateCacheRestoresTranscriptOrder() async throws {
        let key = SessionKey(machineID: "test", sessionID: UUID().uuidString)
        let folder = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: folder) }
        let old = item(1, .text, role: "user", text: "old")
        let answer = item(2, .text, text: "answer")
        var newest = old
        newest.text = "newest"
        ChatCache.save(key, items: [old, answer, newest], hasMore: false, in: folder)
        let s = ChatStore(key: key, cacheFolder: folder)
        s.merge([])
        #expect(s.items.map(\.id) == ["1#0", "2#0"])
        for _ in 0..<50 where s.isRebuilding { try await Task.sleep(for: .milliseconds(20)) }
        #expect(!s.isRebuilding)
        #expect(s.rows.count == 2)
        guard s.rows.count == 2, case .user(let question) = s.rows[0], case .assistant(let builtAnswer) = s.rows[1] else {
            Issue.record("expected the question before its answer")
            return
        }
        #expect(question.text == "newest")
        #expect(builtAnswer.text == "answer")
    }

    @Test func reconnectReplayKeepsToolResultsAndImagesUnique() async throws {
        let key = SessionKey(machineID: "test", sessionID: UUID().uuidString)
        let folder = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: folder) }
        let call = item(1, .toolUse, tool: "Read", id: "tool")
        let result = item(2, .toolResult, role: "user", text: "ok", id: "tool")
        var picture = item(3, .image, role: "user", id: "tool")
        picture.image = ImagePayload(mime: "image/png", data: "")
        picture.image?.lazy = true
        let answer = item(4, .text, text: "done")
        let replay = [call, result, picture, answer]
        ChatCache.save(key, items: replay + replay, hasMore: false, in: folder)
        let s = ChatStore(key: key, cacheFolder: folder)
        let span = ItemSpan(history: "h", from: nil, to: 4)
        #expect(s.apply(replay, span: span, backlog: true, hasMore: false) == .none)
        #expect(s.apply(replay, span: span, backlog: true, hasMore: false) == .none)
        for _ in 0..<50 where s.isRebuilding || !s.backlogBuilt { try await Task.sleep(for: .milliseconds(20)) }
        #expect(s.backlogBuilt && !s.isRebuilding)
        #expect(s.items.map(\.id) == ["1#0", "2#0", "3#0", "4#0"])
        #expect(s.images.count == 1)
        #expect(s.images.first?.ref == ImageRef.make(key, item: picture.id))
        #expect(s.rows.count == 2)
        guard let firstRow = s.rows.first, case .tools(let steps) = firstRow else { Issue.record("expected tools"); return }
        #expect(steps.count == 1)
        guard let firstStep = steps.first, case .call(let built) = firstStep else { Issue.record("expected call"); return }
        #expect(built.result?.text == "ok")
        #expect(built.images.count == 1)
    }

    @Test func parsesSpinnerAndOptions() {
        let screen = """
        ⏺ Working on it
        ✻ Cogitating… (12s · ↓ 3.2k tokens · esc to interrupt)
        ──────────────────────────────────────────
        ❯ 1. Yes
          2. No, exit
        """
        #expect(ScreenParser.spinner(screen) == "Cogitating… (12s · ↓ 3.2k tokens)")
        let opts = ScreenParser.options(screen)
        #expect(opts.map(\.key) == ["1", "2"])
        #expect(opts.first?.selected == true)
    }

    @Test func pairURL() {
        let c = ServerConfig(pairURL: "persona://pair?url=http%3A%2F%2Fhost%3A18660&token=abc")
        #expect(c?.url.absoluteString == "http://host:18660")
        #expect(c?.token == "abc")
    }

    @Test func goDates() {
        #expect(JSON.parseDate("2026-10-24T11:15:05.251344371Z") != nil)
        #expect(JSON.parseDate("2026-10-24T11:15:05Z") != nil)
        #expect(JSON.parseDate("0001-01-01T00:00:00Z")?.isMeaningful == false)
    }
}

struct FilePathTests {
    @Test func keepsTildeAndFindsPaths() {
        let text = "cat > ~/.config/systemd/user/personad.service 并读 /tmp/persona-tasks/05-image-viewer.md 和 ios/Persona/Foo.swift，网址 https://example.com/a/b 不算"
        let paths = FilePaths.find(in: text)
        #expect(paths == ["~/.config/systemd/user/personad.service", "/tmp/persona-tasks/05-image-viewer.md", "ios/Persona/Foo.swift"])
        #expect(FilePaths.find(in: "模型 deepseek/v4.1-flash-chain 和 model_hub/es1_orange_o50").isEmpty)
    }
}

@MainActor
struct TurnTests {
    private func item(_ seq: Int, _ kind: ItemKind, role: String = "assistant", text: String? = nil, tool: String? = nil, id: String? = nil, queued: Bool? = nil) -> Item {
        Item(id: "\(seq)#0", seq: seq, ts: nil, role: role, kind: kind, text: text, toolUseID: id, toolName: tool, toolInput: nil, isError: nil, image: nil, queued: queued)
    }

    @Test func finishedTurnGathersQueuedMessagesAndKeepsTheLastAnswer() {
        let items = [
            item(1, .text, role: "user", text: "do it"),
            item(2, .text, text: "你好，我先看看"),
            item(3, .toolUse, tool: "Bash", id: "a"),
            item(4, .toolResult, role: "user", text: "ok", id: "a"),
            item(5, .text, role: "user", text: "also this", queued: true),
            item(6, .thinking, text: "hmm"),
            item(7, .toolUse, tool: "Read", id: "b"),
            item(8, .text, text: "done: here is the result"),
            item(9, .recap, role: "system", text: "recap"),
            item(10, .text, role: "user", text: "next"),
            item(11, .text, text: "sure"),
        ]
        let blocks = ChatBlock.build(ChatStore.buildRows(items))
        #expect(blocks.count == 3)
        guard case .turn(let t) = blocks[0] else { Issue.record("turn expected"); return }
        #expect(t.users.count == 2)
        #expect(t.toolCount == 2)
        #expect(t.interimCount == 1)
        if case .assistant(let a) = t.answer { #expect(a.text == "done: here is the result") } else { Issue.record("answer") }
        if case .row(.recap) = blocks[1] {} else { Issue.record("recap stays standalone") }
    }

    @Test func compactionMidTurnDoesNotSplitIt() {
        let items = [
            item(1, .text, role: "user", text: "do it"),
            item(2, .toolUse, tool: "Bash", id: "a"),
            item(3, .notice, role: "system", text: "上下文已压缩"),
            item(4, .toolUse, tool: "Read", id: "b"),
            item(5, .text, text: "done"),
        ]
        let blocks = ChatBlock.build(ChatStore.buildRows(items))
        #expect(blocks.count == 1)
        guard case .turn(let t) = blocks[0] else { Issue.record("turn expected"); return }
        #expect(t.users.count == 1)
        #expect(t.toolCount == 2)
    }

    @Test func bubbleHidesTheImageNote() {
        #expect(UserBubble.display("看这个\n\n相关图片：/a/1.jpg、/a/2.jpg") == "看这个")
        #expect(UserBubble.display("看这个\n\n（我从手机发来了图片，请用 Read 查看：/a/1.jpg）") == "看这个")
        #expect(UserBubble.display("相关图片：/a/1.jpg").isEmpty) // only photos: thumbnails, no bubble
        #expect(UserBubble.imagePaths("看这个\n\n相关图片：/a/1.jpg、/a/2.jpg") == ["/a/1.jpg", "/a/2.jpg"])
        #expect(UserBubble.imagePaths("看\n\n（我从手机发来了图片，请用 Read 查看：/a/1.jpg）") == ["/a/1.jpg"])
        #expect(UserBubble.imagePaths("没有图片").isEmpty)
        let tagged = "看这个\n\n<attached_images>\n/a/1.jpg\n/a/2.jpg\n</attached_images>"
        #expect(UserBubble.display(tagged) == "看这个")
        #expect(UserBubble.imagePaths(tagged) == ["/a/1.jpg", "/a/2.jpg"])
        // typed mid-sentence, not the note
        #expect(UserBubble.display("改成，相关图片：xx 就行") == "改成，相关图片：xx 就行")
    }

    @Test func cacheKeepsTheLastTwoExchanges() {
        let items = [
            item(1, .text, role: "user", text: "one"), item(2, .text, text: "a1"),
            item(3, .text, role: "user", text: "two"), item(4, .text, role: "user", text: "two more", queued: true),
            item(5, .text, text: "a2"),
            item(6, .text, role: "user", text: "three"), item(7, .text, text: "a3"),
        ]
        #expect(ChatCache.tail(items, turns: 2).map(\.seq) == [3, 4, 5, 6, 7])
    }

    /// Whether a subagent runs goes by its Agent call's result in the chat (#5602), not only by the hub's list: done once
    /// the result is in, whatever the list says; one sent to the background, once it reported back.
    @Test func aSubagentRunsUntilItsCallsResultIsIn() {
        let agent = Subagent(id: "x", sessionID: "s@x", toolUseID: "a", running: true)
        let asked = [item(1, .text, role: "user", text: "go"), item(2, .toolUse, tool: "Agent", id: "a")]
        #expect(agent.running(in: TaskIndex.build(asked)))
        let answered = asked + [item(3, .toolResult, role: "user", text: "found it", id: "a")]
        #expect(!agent.running(in: TaskIndex.build(answered))) // the list still says running: the result wins
        var stale = agent
        stale.running = false
        #expect(!stale.running(in: TaskIndex.build(asked))) // no result yet, its session not at work: the list's word
        #expect(stale.running(in: TaskIndex.build(asked), sessionWorks: true)) // …at work: it runs
        #expect(Subagent(id: "y", sessionID: "s@y", running: true).running(in: TaskIndex.build(answered))) // no call to go by

        // In the background: its receipt is a result, but it runs until its notice.
        let launched = asked + [item(3, .toolResult, role: "user", text: "Async agent launched successfully. agentId: x1", id: "a")]
        #expect(agent.running(in: TaskIndex.build(launched)))
        var done = item(4, .notice, role: "system", text: "Agent \"Explore\" completed")
        done.task = TaskNote(kind: "agent", status: "completed", title: "Explore", toolUseID: "a")
        #expect(!agent.running(in: TaskIndex.build(launched + [done])))
    }

    @Test func agentOverridesItsMutedSpace() {
        var p = Pins()
        p.spaces = ["server/app"]
        #expect(p.mutes(session: "server/a", space: "server/app"))         // muted by its space
        p = p.togglingMute(session: "server/a", space: "server/app")       // Unmute
        #expect(!p.mutes(session: "server/a", space: "server/app") && p.allowed == ["server/a"])
        #expect(p.mutes(session: "server/b", space: "server/app"))         // the others stay muted
        p = p.togglingMute(session: "server/a", space: "server/app")       // Mute again
        #expect(p.mutes(session: "server/a", space: "server/app") && p.sessions == ["server/a"] && p.allowed.isEmpty)
        p.spaces = []                                                       // space unmuted: own mute still holds
        #expect(p.mutes(session: "server/a", space: "server/app"))
        p = p.togglingMute(session: "server/a", space: "server/app")
        #expect(!p.mutes(session: "server/a", space: "server/app") && p.sessions.isEmpty && p.allowed.isEmpty)
    }

    @Test func noticeAfterARecapJoinsTheWork() {
        let items = [
            item(1, .text, role: "user", text: "go"), item(2, .text, text: "done"),
            item(3, .recap, role: "system", text: "recap"),
            item(4, .notice, role: "system", text: "Background command \"x\" completed (exit code 0)"),
            item(5, .text, text: "the command finished"),
        ]
        let blocks = ChatBlock.build(ChatStore.buildRows(items))
        #expect(blocks.count == 3) // turn, recap, a turn holding the notice in its work
        guard case .turn(let t) = blocks[2] else { Issue.record("turn expected"); return }
        #expect(t.users.isEmpty && t.process.count == 1)
        if case .assistant(let a) = t.answer { #expect(a.text == "the command finished") } else { Issue.record("answer") }
    }

    /// #9140: a background task that wakes the idle agent starts an exchange of its own. The turn before it had ended,
    /// so its last words stay its answer; the chat still ends on the newest words (#3783), now the woken exchange's.
    @Test func aBackgroundWakeOpensItsOwnExchange() {
        var wake = item(4, .notice, role: "system", text: "Background command \"Release\" completed (exit code 0)")
        wake.wake = true
        let summary = "All four are done and pushed; here is what changed and how to try each of them on the phone."

        // A full summary, then a short follow-up once the build is up: each is the answer of its own exchange.
        var items = [
            item(1, .text, role: "user", text: "go"), item(2, .toolUse, tool: "Bash", id: "a"),
            item(3, .text, text: summary),
            wake, item(5, .toolUse, tool: "Bash", id: "b"), item(6, .text, text: "build 42 is up"),
        ]
        var blocks = ChatBlock.build(ChatStore.buildRows(items))
        guard blocks.count == 2, case .turn(let a) = blocks[0], case .turn(let woken) = blocks[1] else { Issue.record("two turns \(blocks)"); return }
        if case .assistant(let i) = a.answer { #expect(i.text == summary) } else { Issue.record("answer") }
        #expect(a.wakes.isEmpty && a.ordered.map(\.id) == ["1#0", "tools-2#0", "3#0"])
        #expect(woken.users.isEmpty && woken.wakes.map(\.id) == [wake.id])
        if case .assistant(let i) = woken.answer { #expect(i.text == "build 42 is up") } else { Issue.record("answer") }
        #expect(woken.ordered.first?.id == wake.id && woken.ordered.last?.id == "6#0")
        #expect(!woken.process.contains { $0.id == "3#0" }) // the summary is no step of the woken work
        // Woken, at work, no new words yet: the answer before the wake is untouched, the new work is the woken exchange's.
        blocks = ChatBlock.build(ChatStore.buildRows(Array(items.prefix(5))))
        guard blocks.count == 2, case .turn(let before) = blocks[0], case .turn(let w) = blocks[1] else { Issue.record("two turns"); return }
        if case .assistant(let i) = before.answer { #expect(i.text == summary) } else { Issue.record("answer") }
        #expect(w.answer == nil && w.process.count == 2) // the wake, its tool

        // "Waiting for it", then the summary after the wake: the same split whichever words are longer.
        items = [
            item(1, .text, role: "user", text: "go"), item(2, .toolUse, tool: "Bash", id: "a"),
            item(3, .text, text: "waiting for the build"),
            wake, item(5, .toolUse, tool: "Bash", id: "b"), item(6, .text, text: summary),
        ]
        blocks = ChatBlock.build(ChatStore.buildRows(items))
        guard blocks.count == 2, case .turn(let b0) = blocks[0], case .turn(let b1) = blocks[1] else { Issue.record("two turns"); return }
        if case .assistant(let i) = b0.answer { #expect(i.text == "waiting for the build") } else { Issue.record("answer") }
        if case .assistant(let i) = b1.answer { #expect(i.text == summary) } else { Issue.record("answer") }
        #expect(b0.process.count == 1 && b1.process.count == 2) // its tool; the wake and its tool

        // Absorbed mid-turn (no wake): an ordinary turn, the last words are the answer.
        wake.wake = nil
        blocks = ChatBlock.build(ChatStore.buildRows(items.map { $0.seq == 4 ? wake : $0 }))
        guard blocks.count == 1, case .turn(let c) = blocks[0] else { Issue.record("one turn"); return }
        #expect(c.wakes.isEmpty)
        if case .assistant(let i) = c.answer { #expect(i.text == summary) } else { Issue.record("answer") }
    }

    /// The issue's timeline (#9140): a background check for A is still running when B is asked and answered in full;
    /// then its notifications wake the agent three times. Four final texts lie between the two messages, and each is
    /// the answer of its own exchange.
    @Test func theAnswerToANewerQuestionSurvivesLaterWakes() {
        func wake(_ seq: Int) -> Item {
            var n = item(seq, .notice, role: "system", text: "Background command \"Timetable check\" completed (exit code 0)")
            n.wake = true
            return n
        }
        let packing = "Pack a rain jacket, two shirts and walking shoes."
        let items = [
            item(1, .text, role: "user", text: "Check which trains run on Saturday."), item(2, .toolUse, tool: "Bash", id: "a"),
            item(3, .text, text: "The timetable check is running in the background."),
            item(4, .text, role: "user", text: "What should I pack for two days?"), item(5, .text, text: packing),
            wake(6), item(7, .toolUse, tool: "Bash", id: "b"), item(8, .text, text: "First result: the 08:10 runs on Saturday."),
            wake(9), item(10, .text, text: "Second result: the 10:40 runs too."),
            wake(11), item(12, .toolUse, tool: "Bash", id: "c"), item(13, .text, text: "All done: three trains run on Saturday."),
            item(14, .text, role: "user", text: "Thanks. Book the 08:10."),
        ]
        let turns = ChatBlock.build(ChatStore.buildRows(items)).compactMap { if case .turn(let t) = $0 { t } else { nil } }
        #expect(turns.map(\.id) == ["1#0", "4#0", "6#0", "9#0", "11#0", "14#0"])
        #expect(turns.map { $0.answer?.id } == ["3#0", "5#0", "8#0", "10#0", "13#0", nil])
        #expect(turns[1].process.isEmpty, "the answer to B is no step of any exchange's work")
        // The lines: B's answer is a reply row of its own, each woken exchange opens with its notice.
        let lines = ChatLines(openWork: []).build(ChatBlock.build(ChatStore.buildRows(items)), live: nil)
        let drawn = lines.map { line -> String in
            switch line.content {
            case .row(.user): "user"
            case .row(.assistant(let i)): "reply:" + i.id
            case .row(.notice(let i)): "notice:" + i.id
            case .work(let id, _, _, _, _): id
            default: "other"
            }
        }
        #expect(drawn == ["user", "w-1#0", "reply:3#0", "user", "reply:5#0", "notice:6#0", "w-6#0", "reply:8#0",
                          "notice:9#0", "reply:10#0", "notice:11#0", "w-11#0", "reply:13#0", "user"])
        for case .work(_, let steps, _, _, _) in lines.map(\.content) {
            #expect(!steps.contains { if case .text(let i) = $0 { i.id == "5#0" } else { false } })
        }
    }

    @Test func aWakeAfterARecapOpensItsExchangeAfterTheRecap() {
        var wake = item(4, .notice, role: "system", text: "Background command \"Release\" completed (exit code 0)")
        wake.wake = true
        let summary = "Agent tags and XML handling are done and pushed; the build is still packaging."
        let items = [
            item(1, .text, role: "user", text: "go"), item(2, .text, text: summary),
            item(3, .recap, role: "system", text: "recap"),
            wake, item(5, .toolUse, tool: "Bash", id: "b"), item(6, .text, text: "build 42 is up"),
        ]
        let blocks = ChatBlock.build(ChatStore.buildRows(items))
        // the exchange with its answer, the recap card where it was, then the woken exchange
        guard blocks.count == 3, case .turn(let t) = blocks[0], case .row(.recap) = blocks[1], case .turn(let woken) = blocks[2] else {
            Issue.record("shape \(blocks)"); return
        }
        if case .assistant(let a) = t.answer { #expect(a.text == summary) } else { Issue.record("answer") }
        if case .assistant(let a) = woken.answer { #expect(a.text == "build 42 is up") } else { Issue.record("answer") }
        #expect(t.wakes.isEmpty && woken.wakes.count == 1)
    }

    @Test func catchUpNeverEndsTheHistory() {
        let store = ChatStore(key: SessionKey(machineID: "test", sessionID: UUID().uuidString))
        store.merge((100...110).map { item($0, .text, text: "m\($0)") }, backlog: true, hasMore: true)
        #expect(store.hasMore)
        // A catch-up after since_seq (only newer items) saying "nothing older": not about our start, ignored.
        store.merge((111...112).map { item($0, .text, text: "m\($0)") }, backlog: true, hasMore: false)
        #expect(store.hasMore)
        // No answer at all (newer hubs omit it on catch-ups): unchanged.
        store.merge([item(113, .text, text: "m")], backlog: true, hasMore: Bool?.none)
        #expect(store.hasMore)
    }

    private func store() -> ChatStore { ChatStore(key: SessionKey(machineID: "test", sessionID: UUID().uuidString)) }
    private func texts(_ seqs: ClosedRange<Int>) -> [Item] { seqs.map { item($0, .text, text: "m\($0)") } }

    @Test func aBatchThatDoesNotContinueRevealsAHole() {
        let s = store()
        #expect(s.apply(texts(1...10), span: ItemSpan(history: "h", from: nil, to: 12), backlog: true, hasMore: false) == .none)
        #expect(s.covered == 12) // lines 11-12 had no items, still covered
        // Continues from 12: fine, and covered moves to its end.
        #expect(s.apply(texts(13...14), span: ItemSpan(history: "h", from: 12, to: 15)) == .none)
        #expect(s.covered == 15)
        // Starts after 20: lines 16-20 never came. Kept, but covered stays and the hole is to be fetched.
        #expect(s.apply(texts(21...22), span: ItemSpan(history: "h", from: 20, to: 22)) == .fill)
        #expect(s.covered == 15 && s.lastSeq == 22)
        // The fill: everything after 15, through 22.
        #expect(s.apply(texts(16...22), span: ItemSpan(history: "h", from: 15, to: 22)) == .none)
        #expect(s.covered == 22 && s.items.map(\.seq) == Array(1...10) + [13, 14] + Array(16...22)) // 11, 12, 15: no items
    }

    @Test func emptyBatchesMoveCoveredForward() {
        let s = store()
        s.apply(texts(1...3), span: ItemSpan(history: "h", from: nil, to: 3), backlog: true, hasMore: false)
        #expect(s.apply([], span: ItemSpan(history: "h", from: 3, to: 5)) == .none) // a title line, a mode line
        #expect(s.apply(texts(6...6), span: ItemSpan(history: "h", from: 5, to: 6)) == .none)
        #expect(s.covered == 6)
    }

    @Test func aCappedCatchUpAsksForTheRest() {
        let s = store()
        s.apply(texts(1...3), span: ItemSpan(history: "h", from: nil, to: 3), backlog: true, hasMore: false)
        #expect(s.apply(texts(4...9), span: ItemSpan(history: "h", from: 3, to: 9), backlog: true, moreAfter: true) == .fill)
        #expect(s.covered == 9)
    }

    @Test func anotherHistoryStartsOver() {
        let s = store()
        s.apply(texts(1...30), span: ItemSpan(history: "old", from: nil, to: 30), backlog: true, hasMore: false)
        // A page from the end of the replaced file: it is all there is.
        #expect(s.apply(texts(1...4), span: ItemSpan(history: "new", from: nil, to: 4), backlog: true, hasMore: false) == .none)
        #expect(s.items.map(\.seq) == Array(1...4) && s.covered == 4 && s.history == "new")
        // A continuing batch from yet another file: nothing here fits it, start from the latest page.
        #expect(s.apply(texts(9...9), span: ItemSpan(history: "newer", from: 8, to: 9)) == .reload)
        #expect(s.covered == 0)
    }

    @Test func aLatestPageThatDoesNotReachTheCacheReplacesIt() {
        let s = store()
        s.apply(texts(1...10), span: ItemSpan(history: "h", from: nil, to: 10), backlog: true, hasMore: true) // the old cache
        // Opened cold after several more exchanges: the latest page starts at 40, nothing in between is here.
        s.apply(texts(40...45), span: ItemSpan(history: "h", from: nil, to: 46), backlog: true, hasMore: true)
        #expect(s.items.map(\.seq) == Array(40...45))
        #expect(s.covered == 46 && s.hasMore)
        // One that overlaps is merged.
        s.apply(texts(44...48), span: ItemSpan(history: "h", from: nil, to: 48), backlog: true, hasMore: true)
        #expect(s.items.map(\.seq) == Array(40...48))
    }

    @Test func noFillBeforeABaseline() {
        let s = store()
        // A live push overtakes the subscribe backlog of an empty chat: no hole to fill from 0.
        #expect(s.apply(texts(50...51), span: ItemSpan(history: "h", from: 49, to: 51)) == .none)
        #expect(s.covered == 0)
        s.apply(texts(45...51), span: ItemSpan(history: "h", from: nil, to: 51), backlog: true, hasMore: true)
        #expect(s.covered == 51 && s.items.map(\.seq) == Array(45...51))
    }

    @Test func olderHubsWithoutSpansWorkAsBefore() {
        let s = store()
        #expect(s.apply(texts(1...3), span: ItemSpan(), backlog: true, hasMore: false) == .none)
        #expect(s.apply(texts(7...8), span: ItemSpan()) == .none)
        #expect(s.covered == 8)
        #expect(s.apply(texts(9...9), span: ItemSpan(), moreAfter: true) == .reload)
    }

    @Test func blocksOfALineSortNumerically() {
        let a = Item(id: "u#10", seq: 5, ts: nil, role: "user", kind: .image, text: nil, toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
        let b = Item(id: "u#2", seq: 5, ts: nil, role: "user", kind: .text, text: "x", toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
        #expect(ChatStore.ordered([a, b]).map(\.id) == ["u#2", "u#10"])
    }

    @Test func cacheTailKeepsWholeLines() {
        func it(_ id: String, _ seq: Int, _ role: String, _ kind: ItemKind) -> Item {
            Item(id: id, seq: seq, ts: nil, role: role, kind: kind, text: "t", toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
        }
        // Line 3 is an image and then the user's words: the tail starts at the image, not halfway through the line.
        let items = [it("a#0", 1, "user", .text), it("b#0", 2, "assistant", .text), it("c#0", 3, "user", .image), it("c#1", 3, "user", .text),
                     it("d#0", 4, "assistant", .text)]
        #expect(ChatCache.tail(items, turns: 1).map(\.id) == ["c#0", "c#1", "d#0"])
    }

    @Test func shortPendingMessagesNeedTheirOwnCopy() {
        #expect(PendingMessage.same("好", "好"))
        #expect(!PendingMessage.same("好", "好的，我先看看日志再说"))
        #expect(PendingMessage.same("帮我看一下这个构建为什么失败", "帮我看一下这个构建为什么失败 [Image #1]"))
    }

    @Test func wakeSummaryReadsInChinese() {
        #expect(NoticeRow.wakeSummary("Background command \"Release master\" completed (exit code 0)") == ("后台命令完成 · Release master", false))
        #expect(NoticeRow.wakeSummary("Background command \"Build\" failed with exit code 65").failed)
        #expect(NoticeRow.wakeSummary("Agent \"Explore\" completed").text == "子 Agent 完成 · Explore")
        #expect(NoticeRow.wakeSummary("后台任务有更新").text == "后台任务有更新")
    }

    @Test func pendingMatchesTheTranscriptCopy() {
        #expect(PendingMessage.same("[Image #21]1 多了一个空格色块\n2 有的 agent", "1 多了一个空格色块 2 有的 agent"))
        #expect(PendingMessage.same("看这个", "看这个\n\n<attached_images>\n/a/1.jpg\n</attached_images>"))
        #expect(!PendingMessage.same("别的话", "看这个"))
        #expect(UserBubble.display("[Image #21]1 多了一个色块") == "1 多了一个色块")
    }

    @Test func cutOutputsKnowTheirWholeSize() throws {
        let json = #"{"id":"u1#0","seq":3,"role":"user","kind":"tool_result","text":"a\nb\n…（已截断，点开看全文，共 4874 字节）","full_size":4874}"#
        let it = try JSON.decoder.decode(Item.self, from: Data(json.utf8))
        #expect(it.fullSize == 4874 && it.cutText == "a\nb")
        let whole = try JSON.decoder.decode(Item.self, from: Data(#"{"id":"u1#0","seq":3,"role":"user","kind":"tool_result","text":"a\nb"}"#.utf8))
        #expect(whole.fullSize == nil && whole.cutText == "a\nb")
    }

    @Test func watchShowsMessagesWithoutMarkup() {
        let ref = ContextRef(kind: "context", title: "设计稿 \"v2\"", url: "https://example.com/d", text: "选中的文字")
        #expect(WatchText.shown(ref.xml + "\n\n看看这个") == "〔设计稿 \"v2\"〕\n看看这个")
        #expect(WatchText.shown("[Image #1] [Image #2] 这个按钮歪了\n\n<attached_images>\n/tmp/a.jpg\n</attached_images>") == "〔图片〕 这个按钮歪了\n〔图片〕")
        #expect(WatchText.shown("<pasted_content id=\"x\">长文本</pasted_content>") == "长文本")
        #expect(WatchText.shown("普通的话") == "普通的话")
        // Markdown's marks go; the words stay.
        #expect(WatchText.shown("## 支持 HEIC\n\n1. 用 `sips` 把 HEIC 转成 JPEG") == "支持 HEIC\n\n1. 用 sips 把 HEIC 转成 JPEG")
        #expect(WatchText.shown("**粗体**和*斜体*，看[文档](https://example.com/d)") == "粗体和斜体，看文档")
        #expect(WatchText.shown("- 一\n  - 二\n> 引用\n---\n```swift\nlet a = 1\n```") == "• 一\n  • 二\n引用\n\nlet a = 1")
        #expect(WatchText.shown("2 * 3 = 6，snake_case_name") == "2 * 3 = 6，snake_case_name")
    }

    @Test func timeoutsAreNotShown() {
        #expect(URLError(.timedOut).shown == nil)
        #expect(URLError(.cancelled).shown == nil)
        #expect(APIError(status: 504, message: "gateway timeout").shown == nil)
        #expect(APIError(status: 502, message: "node call: context deadline exceeded").shown == nil)
        #expect(APIError(status: 502, message: "machine offline").shown == "machine offline")
        #expect(URLError(.notConnectedToInternet).shown == nil)
        #expect(URLError(.cannotConnectToHost).isOffline)
        #expect(!URLError(.timedOut).isOffline)
        #expect(URLError(.badServerResponse).shown != nil)
    }

    @Test func subagentItemsComeFromTheSubagentsTranscript() throws {
        let main = SessionKey(machineID: "m", sessionID: "s1")
        let agent = try JSON.decoder.decode(Subagent.self, from: Data(#"{"id":"a1","session_id":"s1/subagents/agent-a1","running":false}"#.utf8))
        #expect(ChatView.shownKey(main, viewing: nil) == main)
        #expect(ChatView.shownKey(main, viewing: agent) == SessionKey(machineID: "m", sessionID: agent.sessionID))
    }

    @Test func aBatchFromTheFirstLineIsABaseline() {
        let s = ChatStore(key: SessionKey(machineID: "t", sessionID: "baseline-\(UUID())"))
        // A new session watched from its first line: pushes from 0, then one is lost.
        #expect(s.apply([item(1, .text, role: "user", text: "hi")], span: ItemSpan(history: "h", from: 0, to: 1)) == .none)
        #expect(s.covered == 1)
        #expect(s.apply([item(4, .text, text: "x")], span: ItemSpan(history: "h", from: 3, to: 4)) == .fill)
    }

    @Test func aLostFirstPushOfANewSessionIsNoticed() {
        let s = ChatStore(key: SessionKey(machineID: "t", sessionID: "first-\(UUID())"))
        // Opened before the transcript existed: an empty backlog without a span. Then the first push is lost.
        #expect(s.apply([], span: ItemSpan(), backlog: true, hasMore: false) == .none)
        #expect(s.apply([item(5, .text, text: "x")], span: ItemSpan(history: "h", from: 4, to: 5)) == .reload)
        // Before any backlog came, the one on its way sets the baseline: nothing to do yet.
        let t = ChatStore(key: SessionKey(machineID: "t", sessionID: "first2-\(UUID())"))
        #expect(t.apply([item(5, .text, text: "x")], span: ItemSpan(history: "h", from: 4, to: 5)) == .none)
    }

    @Test func theLatestPageKeepsPushesThatOvertookIt() {
        let s = ChatStore(key: SessionKey(machineID: "t", sessionID: "replace-\(UUID())"))
        _ = s.apply([item(1, .text, role: "user", text: "a")], span: ItemSpan(history: "h", from: 0, to: 1))
        _ = s.apply([item(9, .text, text: "pushed meanwhile")], span: ItemSpan(history: "h", from: 8, to: 9))
        let resets = s.resets
        s.replace(with: [item(7, .text, role: "user", text: "b"), item(8, .text, text: "c")], hasMore: true, span: ItemSpan(history: "h", to: 8))
        #expect(s.items.map(\.seq) == [7, 8, 9] && s.covered == 8 && s.resets == resets + 1)
    }

    @Test func frozenChatCountsItemsUpToTheSnapshot() {
        let items = [(1, 0), (2, 0), (2, 1), (3, 0), (5, 0)].map { seq, part in
            Item(id: "i\(seq)#\(part)", seq: seq, ts: nil, role: "assistant", kind: .text, text: "x")
        }
        #expect(ChatView.prefixCount(items) { ($0.seq, $0.part) <= (2, 0) } == 2)
        #expect(ChatView.prefixCount(items) { ($0.seq, $0.part) <= (4, 0) } == 4)
        #expect(ChatView.prefixCount(items) { ($0.seq, $0.part) <= (0, 0) } == 0)
        #expect(ChatView.prefixCount(items) { ($0.seq, $0.part) <= (9, 0) } == 5)
    }

    @Test func picturesSentAfterAWakeStayWithTheirMessage() {
        // A turn a background task woke up again; then a message with a picture typed while the agent worked.
        var img = item(5, .image, role: "user")
        img.id = "m#1"
        img.image = ImagePayload(mime: "image/png", data: "iVBORw0KGgo=")
        img.queued = true
        var wake = item(3, .notice, role: "system", text: "后台任务完成")
        wake.wake = true
        var msg = item(5, .text, role: "user", text: "看这个")
        msg.id = "m#0"
        msg.queued = true
        let items = [item(1, .text, role: "user", text: "开始"), item(2, .text, text: "好的，在跑"), wake,
                     item(4, .text, text: "跑完了，结果如下：……"), msg, img, item(6, .text, text: "收到")]
        let blocks = ChatBlock.build(ChatStore.buildRows(items))
        // the picture is with its message in the woken exchange, which took the message in
        guard blocks.count == 2, case .turn(let t) = blocks.last else { Issue.record("no turn"); return }
        #expect(t.id == wake.id && t.users.map(\.id) == ["m#0", "m#1"])
        #expect(t.ordered.contains { if case .image(let i) = $0 { i.id == "m#1" } else { false } })
        #expect(!t.process.contains { if case .image = $0 { true } else { false } })
    }

    @Test func contextTagRoundTrips() {
        let ref = ContextRef(kind: "edit", title: "A \"quoted\" <title>", url: "https://x.y/a?b=1&c=2", text: "选中的 <b>文字</b>")
        let msg = ref.xml + "\n\n按要求修改上面选中的内容：更短"
        let parsed = ContextRef.parse(msg)
        #expect(parsed.refs.count == 1)
        #expect(parsed.refs[0].kind == "edit" && parsed.refs[0].title == ref.title && parsed.refs[0].url == ref.url && parsed.refs[0].text == ref.text)
        #expect(parsed.rest == "按要求修改上面选中的内容：更短")
        #expect(ContextRef.parse("没有标签").refs.isEmpty)
    }

    @Test(arguments: [
        #"kind="compaction-recovery""#,
        #"kind="compaction-recovery" title="Other title" url="""#,
        #"kind="context" title="Compaction recovery" checkpoint="cp-1""#,
        #"kind="context" title="压缩恢复块" checkpoint="cp-1""#, // i18n-ignore: canonical persisted prompt title
        #"kind="context" title="圧縮後の復元" checkpoint="cp-1""#, // i18n-ignore: canonical persisted prompt title
        #"title="Compaction recovery" checkpoint="cp-1""#,
        #"kind="context" checkpoint="cp-1""#,
        #"checkpoint="cp-1""#,
    ]) func recoveryContextIsAbsentFromTheUserRow(_ attributes: String) {
        let row = UserRowText("""
            <persona-context \(attributes)>Private recovery record</persona-context>
            <persona-context kind="context" title="Trip notes" url="">Confirmed dates</persona-context>
            What should I book?
            """)
        let quotes = ContextRef.quotes(row.refs)
        #expect(quotes?.map(\.title) == ["Trip notes"])
        #expect(quotes?.map(\.text) == ["Confirmed dates"])
        #expect(row.shown == "What should I book?")
    }

    @Test(arguments: [
        #"kind="context" title="Compaction recovery""#,
        #"kind="context" title="Compaction recovery" checkpoint=" ""#,
        #"kind="context" title="Compaction recovery" checkpoint="cp-1" url="""#,
        #"kind="context" title="Design notes" checkpoint="cp-1""#,
        #"kind="context" title="" checkpoint="cp-1""#,
        #"kind="quote" title="Compaction recovery" checkpoint="cp-1""#,
    ]) func contextWithoutARecoveryHeaderIsKept(_ attributes: String) {
        let parsed = ContextRef.parse("<persona-context \(attributes)>Quoted wording</persona-context>\nRevise this.")
        #expect(parsed.refs.map(\.text) == ["Quoted wording"])
        #expect(parsed.rest == "Revise this.")
    }

    /// A Feishu /agent request (prompts/lark): instructions and context in blocks without a url, the request outside.
    static let larkAgentMessage = """
        <persona-context kind="instructions" title="给 Agent 的说明">
        示例用户在飞书「发布群」里用 /agent 叫你。

        ## 怎么做

        - 做完回复一次。
        </persona-context>
        <persona-context kind="context" title="请求的位置">
        位置：群聊「发布群」
        </persona-context>
        <persona-context kind="doc" title="文档 · 手册" url="https://example.com/d">
        第一步
        </persona-context>
        <persona-context kind="context" title="项目 · 发布">
        </persona-context>
        看下构建为什么挂了
        """

    @Test func larkAgentRequestShowsOnlyWhatWasWritten() {
        let parsed = ContextRef.parse(Self.larkAgentMessage)
        #expect(parsed.rest == "看下构建为什么挂了")
        #expect(parsed.refs.map(\.kind) == ["instructions", "context", "doc", "context"])
        #expect(parsed.refs.map(\.title) == ["给 Agent 的说明", "请求的位置", "文档 · 手册", "项目 · 发布"])
        #expect(parsed.refs[2].url == "https://example.com/d" && parsed.refs[1].url.isEmpty && parsed.refs[3].text.isEmpty)
        #expect(ContextRef.summary(parsed.refs) == "上下文 · 4 项")
        #expect(ContextRef.summary([parsed.refs[1]]) == "上下文 · 请求的位置")
        #expect(UserRowText(Self.larkAgentMessage).shown == "看下构建为什么挂了")
        // Attributes in another order still read.
        let swapped = ContextRef.parse("<persona-context url=\"https://x\" title=\"T\" kind=\"edit\">x</persona-context>改短")
        #expect(swapped.refs.first?.kind == "edit" && swapped.refs.first?.title == "T" && swapped.rest == "改短")
        #expect(WatchText.shown(Self.larkAgentMessage) == "〔上下文 4 项〕\n看下构建为什么挂了")
        // Only Persona context blocks fold; an unrelated tag remains message text.
        let foreign = Self.larkAgentMessage.replacingOccurrences(of: "persona-context", with: "other-context")
        #expect(ContextRef.parse(foreign).refs.isEmpty)
        #expect(ContextRef.parse(foreign).rest == foreign)
        let adjacent = ContextRef.parse("<persona-context kind=\"doc\" title=\"A\">a</persona-context>\n<persona-context kind=\"context\" title=\"B\">b</persona-context>\n问题")
        #expect(adjacent.refs.map(\.title) == ["A", "B"] && adjacent.rest == "问题")
    }

    @Test func historyChangeFromZeroMultiFrameReplayKeepsVisiblePageAndRequestsReload() {
        let s = store()
        var fold = item(4901, .fold)
        fold.id = "fold:4901#0"
        fold.fold = Fold(items: 98, tools: 4, thoughts: 1, until: nil, throughSeq: 4999, throughID: "4999#0")
        let initial = [item(4900, .text, role: "user", text: "Today prompt"), fold, item(5000, .text, text: "Today reply")]
        #expect(s.apply(initial, span: ItemSpan(history: "v1", from: nil, to: 5000), backlog: true, hasMore: true) == .none)
        let resetsBefore = s.resets

        // Multi-frame from_seq: 0 replay with a new history must keep visible items intact and ask for .reload once.
        let frame1 = [item(1, .text, role: "user", text: "Yesterday prompt"), item(100, .text, text: "Yesterday reply")]
        #expect(s.apply(frame1, span: ItemSpan(history: "v2", from: 0, to: 100)) == .reload)
        #expect(s.items.map(\.seq) == [4900, 4901, 5000])
        #expect(s.resets == resetsBefore)
        #expect(s.isReloadingHistory)

        // Further replay frames while GET /items is in flight do not reset or trigger duplicate reloads.
        let frame2 = [item(101, .text, role: "user", text: "Yesterday prompt 2"), item(200, .text, text: "Yesterday reply 2")]
        #expect(s.apply(frame2, span: ItemSpan(history: "v2", from: 100, to: 200)) == .none)
        #expect(s.items.map(\.seq) == [4900, 4901, 5000])

        // Authoritative folded latest page commits the new history cleanly.
        s.replace(with: initial, hasMore: true, span: ItemSpan(history: "v2", from: nil, to: 5000))
        #expect(s.history == "v2")
        #expect(!s.isReloadingHistory)
        #expect(s.hasMore)
        #expect(s.items.map(\.seq) == [4900, 4901, 5000])

        // Post-reload early and straddling replay chunks must not prepend items or break the fold.
        #expect(s.apply([item(201, .text, text: "Early chunk")], span: ItemSpan(history: "v2", from: 200, to: 300)) == .none)
        #expect(s.apply([item(401, .text, text: "Skipped early chunk")], span: ItemSpan(history: "v2", from: 400, to: 500)) == .none)
        #expect(s.apply([item(4801, .text, text: "Pre-window"), item(4910, .toolUse, text: "Read")],
                        span: ItemSpan(history: "v2", from: 4800, to: 4950)) == .none)
        #expect(s.apply([item(5000, .text, text: "Today reply")], span: ItemSpan(history: "v2", from: 4950, to: 5000)) == .none)
        #expect(s.items.map(\.seq) == [4900, 4901, 5000])
        #expect(s.items[1].kind == .fold)

        // Genuine live tail pushes continue normally after replay finishes.
        #expect(s.apply([item(5001, .text, role: "user", text: "Live follow-up")],
                        span: ItemSpan(history: "v2", from: 5000, to: 5001)) == .none)
        #expect(s.items.map(\.seq) == [4900, 4901, 5000, 5001])
    }

    @Test func sameHistoryEarlyReplayChunksDoNotOpenGapsWhileHasMore() {
        let s = store()
        var fold = item(4901, .fold)
        fold.id = "fold:4901#0"
        fold.fold = Fold(items: 98, tools: 4, thoughts: 1, until: nil, throughSeq: 4999, throughID: "4999#0")
        let window = [item(4900, .text, role: "user", text: "Latest prompt"), fold, item(5000, .text, text: "Latest answer")]
        #expect(s.apply(window, span: ItemSpan(history: "v1", from: nil, to: 5000), backlog: true, hasMore: true) == .none)

        // Both a from_seq: 0 replay and a standalone gapped early continuation are ignored while hasMore == true.
        #expect(s.apply([item(1, .text, role: "user", text: "Old")], span: ItemSpan(history: "v1", from: 0, to: 100)) == .none)
        #expect(s.apply([item(101, .text, role: "user", text: "Old 2")], span: ItemSpan(history: "v1", from: 100, to: 200)) == .none)
        #expect(s.apply([item(301, .text, role: "user", text: "Old 3")], span: ItemSpan(history: "v1", from: 300, to: 400)) == .none)
        #expect(s.items.map(\.seq) == [4900, 4901, 5000])

        // Manual prepend and live tail append remain unaffected.
        s.prepend([item(4850, .text, role: "user", text: "Earlier loaded turn")], hasMore: true)
        #expect(s.apply([item(5001, .text, text: "New live line")], span: ItemSpan(history: "v1", from: 5000, to: 5001)) == .none)
        #expect(s.items.map(\.seq) == [4850, 4900, 4901, 5000, 5001])
    }

    @Test func promptMarkersTrackIndexedUserInputsAndClearOnEmptyReplace() {
        let s = store()
        let user1 = item(1, .text, role: "user", text: "First question")
        let loopTick = item(2, .text, role: "user", text: "/loop check status")
        #expect(s.apply([user1, loopTick], span: ItemSpan(history: "h1", from: 0, to: 2)) == .none)
        #expect(s.lastPromptID == "2#0")
        #expect(s.latestIndexedInputID == "1")

        var photo = item(3, .image, role: "user", text: nil)
        photo.id = "3#1"
        #expect(s.apply([photo], span: ItemSpan(history: "h1", from: 2, to: 3)) == .none)
        #expect(s.latestIndexedInputID == "3")

        s.replace(with: [], hasMore: false, span: ItemSpan(history: "h2", from: nil, to: 0))
        #expect(s.lastPromptID == nil)
        #expect(s.latestIndexedInputID == nil)
    }

    @Test func lightweightTipResetKeepsVisibleItemsAndHasMoreWhileReloading() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }
        let key = SessionKey(machineID: "test", sessionID: "tip-reset-\(UUID())")
        let s = ChatStore(key: key, cacheFolder: folder)
        var fold = item(4901, .fold)
        fold.id = "fold:4901#0"
        fold.fold = Fold(items: 98, tools: 4, thoughts: 1, until: nil, throughSeq: 4999, throughID: "4999#0")
        let initial = [item(4900, .text, role: "user", text: "Latest prompt"), fold, item(5000, .text, text: "Latest reply")]
        #expect(s.apply(initial, span: ItemSpan(history: "v1", from: nil, to: 5000), backlog: true, hasMore: true) == .none)
        let resetsBefore = s.resets

        // Lightweight tip-reset (from_seq > 0, empty items, new history) enters non-destructive reloadingHistory:
        // visible items, hasMore, loadedOnce, covered, history, and resets stay intact until reload returns.
        #expect(s.apply([], span: ItemSpan(history: "v2", from: 5000, to: 5000)) == .reload)
        #expect(s.items.map(\.seq) == [4900, 4901, 5000])
        #expect(s.hasMore)
        #expect(s.loadedOnce)
        #expect(s.covered == 5000)
        #expect(s.history == "v1")
        #expect(s.resets == resetsBefore)
        #expect(s.isReloadingHistory)

        // Last valid disk snapshot stays intact while reload is in flight.
        s.flushCache()
        await CacheWrites.drain()
        #expect(ChatCache.load(key, in: folder)?.history == "v1")

        // Duplicate tip-reset for the same pending history while reload is in flight does not reset or re-trigger reload.
        #expect(s.apply([], span: ItemSpan(history: "v2", from: 5000, to: 5000)) == .none)
        #expect(s.items.map(\.seq) == [4900, 4901, 5000])
        #expect(s.hasMore)
        #expect(s.isReloadingHistory)

        // Authoritative folded latest page commits the new history cleanly.
        let refreshed = [item(4900, .text, role: "user", text: "Latest prompt"), fold, item(5001, .text, text: "Updated reply")]
        s.replace(with: refreshed, hasMore: true, span: ItemSpan(history: "v2", from: nil, to: 5001))
        #expect(s.history == "v2")
        #expect(!s.isReloadingHistory)
        #expect(s.hasMore)
        #expect(s.loadedOnce)
        #expect(s.covered == 5001)
        #expect(s.items.map(\.seq) == [4900, 4901, 5001])

        // If a subsequent tip-reset reload fails and clears pending reload, visible items remain and the next push retries.
        #expect(s.apply([], span: ItemSpan(history: "v3", from: 5001, to: 5001)) == .reload)
        #expect(s.isReloadingHistory)
        s.clearPendingReload()
        #expect(!s.isReloadingHistory)
        #expect(s.items.map(\.seq) == [4900, 4901, 5001])
        #expect(s.hasMore)
        #expect(s.apply([], span: ItemSpan(history: "v3", from: 5001, to: 5001)) == .reload)
        #expect(s.isReloadingHistory)

        // A third history arriving mid-reload re-targets cleanly without blanking the chat.
        #expect(s.apply([], span: ItemSpan(history: "v4", from: 5002, to: 5002)) == .reload)
        #expect(s.items.map(\.seq) == [4900, 4901, 5001])
        #expect(s.apply([item(5002, .text, text: "V4 reply")], span: ItemSpan(history: "v4", from: nil, to: 5002), backlog: true, hasMore: true) == .none)
        #expect(s.history == "v4")
        #expect(!s.isReloadingHistory)
        #expect(s.items.map(\.seq) == [5002])
        s.stopCaching()
        await CacheWrites.drain()
    }

    @Test func blocksWindowPublishesAtomicallyWithBlocksAcrossColdLoadReloadAndRapidReplacements() async throws {
        func dated(_ seq: Int, at ts: Date, role: String = "assistant", text: String) -> Item {
            Item(id: "\(seq)#0", seq: seq, ts: ts, role: role, kind: .text, text: text,
                 toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
        }
        func feedWindow(for store: ChatStore) -> ChatLines.FeedWindow {
            let w = store.blocksWindow
            return ChatLines.feedWindow(
                assistant: true,
                viewingBranchHistory: false,
                loadedOnce: w.loadedOnce || w.anchored,
                hasMore: w.hasMore,
                reloadingHistory: store.isReloadingHistory,
                earliestTimestamp: w.earliestTimestamp,
                anchored: w.anchored,
                settledUnanchored: store.unanchoredFeedSettled
            )
        }

        let folder = FileManager.default.temporaryDirectory.appending(path: "blocks-window-" + UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }
        let dayStart = Date(timeIntervalSince1970: 1_800_000_000)
        let yesterday = dayStart.addingTimeInterval(-3600)
        let morningLate = dayStart.addingTimeInterval(8 * 3600 + 1800)
        let morningEarly = dayStart.addingTimeInterval(8 * 3600)
        let todayCard = FeedItem(id: "today", conversation: "main", at: dayStart, kind: .today, ref: "2027-01-15", body: nil)

        // 1. Cold empty store: authoritative backlog commits `items` synchronously while `blocksWindow` stays
        // unanchored until the async rebuild publishes `blocks` and `blocksWindow` in the same MainActor pass.
        let cold = ChatStore(key: SessionKey(machineID: "test", sessionID: "cold-" + UUID().uuidString), cacheFolder: folder)
        #expect(!cold.blocksWindow.anchored && feedWindow(for: cold).holdUnanchored)
        let latePage = [
            dated(80, at: morningLate, role: "user", text: "Late morning"),
            dated(81, at: morningLate.addingTimeInterval(30), text: "Reply"),
        ]
        _ = cold.apply(latePage, span: ItemSpan(history: "h1", from: nil, to: 81), backlog: true, hasMore: true)
        #expect(cold.anchored && cold.isRebuilding)
        #expect(!cold.blocksWindow.anchored && feedWindow(for: cold).holdUnanchored)
        #expect(ChatLines.placeholder(lines: [], hasTranscript: false, hasPending: false, hasLiveText: false,
                                      loadedOnce: cold.blocksWindow.loadedOnce || cold.blocksWindow.anchored) == .loading)
        for _ in 0..<50 where cold.isRebuilding { try await Task.sleep(for: .milliseconds(20)) }
        #expect(cold.blocksWindow == ChatStore.BlocksWindowSnapshot(
            history: "h1", firstSequence: 80, hasItems: true, earliestTimestamp: morningLate, hasMore: true, loadedOnce: true, anchored: true, partial: false
        ))
        #expect(feedWindow(for: cold) == ChatLines.FeedWindow(holdUnanchored: false, earliest: morningLate))
        #expect(!ChatLines.mergeFeed(ChatLines(openWork: []).build(cold.blocks, live: nil), [todayCard], earliest: feedWindow(for: cold).earliest)
            .contains { $0.id == "feed-today" })

        // 2. Already-anchored session `replace` (reconnect / reload): `items` and `hasMore` switch synchronously to
        // a full window (hasMore == false), while `blocks` and `blocksWindow` BOTH remain on Generation 1 until
        // Generation 2's rebuild completes—so TodayCard cannot flash early over Generation 1 blocks.
        let fullToday = [
            dated(10, at: morningEarly, role: "user", text: "First today"),
            dated(11, at: morningEarly.addingTimeInterval(30), text: "Reply today"),
        ]
        cold.replace(with: fullToday, hasMore: false, span: ItemSpan(history: "h2", from: nil, to: 11))
        #expect(cold.isRebuilding && !cold.hasMore)
        #expect(cold.blocksWindow.hasMore && cold.blocksWindow.earliestTimestamp == morningLate)
        #expect(feedWindow(for: cold) == ChatLines.FeedWindow(holdUnanchored: false, earliest: morningLate))
        for _ in 0..<50 where cold.isRebuilding { try await Task.sleep(for: .milliseconds(20)) }
        #expect(cold.blocksWindow == ChatStore.BlocksWindowSnapshot(
            history: "h2", firstSequence: 10, hasItems: true, earliestTimestamp: morningEarly, hasMore: false, loadedOnce: true, anchored: true, partial: false
        ))
        #expect(feedWindow(for: cold) == ChatLines.FeedWindow(holdUnanchored: false, earliest: nil))
        let gen2Merged = ChatLines.mergeFeed(ChatLines(openWork: []).build(cold.blocks, live: nil), [todayCard], earliest: feedWindow(for: cold).earliest)
        #expect(gen2Merged.first?.id == "feed-today" && gen2Merged.contains { $0.id == "10#0" })

        // 3. Consecutive rapid replacements (`rebuildRevision` supersedes the earlier snapshot): final published
        // `blocks` and `blocksWindow` must match the second replacement, never the superseded first one.
        let superseded = [dated(50, at: yesterday, role: "user", text: "Superseded")]
        let winner = [
            dated(200, at: morningLate, role: "user", text: "Winner"),
            dated(201, at: morningLate.addingTimeInterval(15), text: "Winner reply"),
        ]
        cold.replace(with: superseded, hasMore: true, span: ItemSpan(history: "h3", from: nil, to: 50))
        cold.replace(with: winner, hasMore: false, span: ItemSpan(history: "h4", from: nil, to: 201))
        for _ in 0..<50 where cold.isRebuilding { try await Task.sleep(for: .milliseconds(20)) }
        #expect(cold.blocksWindow == ChatStore.BlocksWindowSnapshot(
            history: "h4", firstSequence: 200, hasItems: true, earliestTimestamp: morningLate, hasMore: false, loadedOnce: true, anchored: true, partial: false
        ))
        #expect(cold.rows.map(\.id) == ["200#0", "201#0"])

        // 4. Older pagination (`prepend`) and live incremental append keep `blocksWindow` consistent with `blocks`.
        cold.replace(with: latePage, hasMore: true, span: ItemSpan(history: "h5", from: nil, to: 81))
        for _ in 0..<50 where cold.isRebuilding { try await Task.sleep(for: .milliseconds(20)) }
        cold.prepend([dated(1, at: yesterday, role: "user", text: "Older")], hasMore: false)
        #expect(cold.isRebuilding && cold.blocksWindow.hasMore && cold.blocksWindow.earliestTimestamp == morningLate)
        for _ in 0..<50 where cold.isRebuilding { try await Task.sleep(for: .milliseconds(20)) }
        #expect(!cold.blocksWindow.hasMore && cold.blocksWindow.earliestTimestamp == yesterday && cold.blocksWindow.anchored)

        _ = cold.apply([dated(82, at: morningLate.addingTimeInterval(60), role: "user", text: "Live")],
                       span: ItemSpan(history: "h5", from: 81, to: 82), backlog: false)
        #expect(cold.blocksWindow.anchored && !feedWindow(for: cold).holdUnanchored)
        for _ in 0..<50 where cold.isRebuilding { try await Task.sleep(for: .milliseconds(20)) }
        #expect(cold.blocksWindow.anchored)
        cold.stopCaching()

        // 5. Identical-page authoritative confirmation arriving while an unanchored rebuild is still in flight
        // must still publish `anchored == true` when that rebuild completes (no permanent hold).
        let race = ChatStore(key: SessionKey(machineID: "test", sessionID: "same-page-race-" + UUID().uuidString), cacheFolder: folder)
        let sameItems = [dated(1, at: morningEarly, role: "user", text: "Pushed first")]
        _ = race.apply(sameItems, span: ItemSpan(history: "hr", from: 0, to: 1), backlog: false, hasMore: false, moreAfter: true)
        #expect(!race.anchored && race.isRebuilding)
        _ = race.apply(sameItems, span: ItemSpan(history: "hr", from: nil, to: 1), backlog: true, hasMore: false)
        #expect(race.anchored)
        for _ in 0..<50 where race.isRebuilding { try await Task.sleep(for: .milliseconds(20)) }
        #expect(race.blocksWindow.anchored && race.blocksWindow.loadedOnce && !feedWindow(for: race).holdUnanchored)
        race.stopCaching()

        // 6. Authoritative empty conversation anchors synchronously (no rebuild needed).
        let empty = ChatStore(key: SessionKey(machineID: "test", sessionID: "empty-" + UUID().uuidString), cacheFolder: folder)
        _ = empty.apply([], span: ItemSpan(history: "h0", from: nil, to: 0), backlog: true, hasMore: false)
        #expect(empty.blocksWindow.anchored && empty.blocksWindow.loadedOnce && !empty.isRebuilding)
        #expect(feedWindow(for: empty) == ChatLines.FeedWindow(holdUnanchored: false, earliest: nil))
        empty.stopCaching()
        await CacheWrites.drain()
    }

    @Test func unanchoredFeedSettlesOnOfflineFailureRetryExhaustionFallbackAndRecovers() async throws {
        func dated(_ seq: Int, at ts: Date, role: String = "assistant", text: String) -> Item {
            Item(id: "\(seq)#0", seq: seq, ts: ts, role: role, kind: .text, text: text,
                 toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
        }
        func feedWindow(for store: ChatStore) -> ChatLines.FeedWindow {
            let w = store.blocksWindow
            return ChatLines.feedWindow(
                assistant: true,
                viewingBranchHistory: false,
                loadedOnce: w.loadedOnce || w.anchored,
                hasMore: w.hasMore,
                reloadingHistory: store.isReloadingHistory,
                earliestTimestamp: w.earliestTimestamp,
                anchored: w.anchored,
                settledUnanchored: store.unanchoredFeedSettled
            )
        }

        let folder = FileManager.default.temporaryDirectory.appending(path: "offline-settle-" + UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }
        let dayStart = Date(timeIntervalSince1970: 1_800_000_000)
        let yesterday = dayStart.addingTimeInterval(-3600)
        let morning = dayStart.addingTimeInterval(8 * 3600)

        // 1. Cached store: starts unanchored and held while initial read / auto-retries are pending, settles once
        // retries exhaust, and transitions cleanly to authoritative once connectivity returns.
        let cachedKey = SessionKey(machineID: "test", sessionID: "offline-cached-" + UUID().uuidString)
        let cachedItems = [dated(1, at: yesterday, role: "user", text: "Yesterday"), dated(2, at: yesterday.addingTimeInterval(30), text: "Reply")]
        ChatCache.save(cachedKey, items: cachedItems, hasMore: true, history: "hc", covered: 2, in: folder)
        let cached = ChatStore(key: cachedKey, cacheFolder: folder)
        #expect(!cached.blocksWindow.anchored && !cached.unanchoredFeedSettled)
        #expect(feedWindow(for: cached).holdUnanchored)

        let offlineFailure = try #require(ItemsLoadErrorClassifier.classify(URLError(.notConnectedToInternet)))
        cached.recordItemsLoadError(offlineFailure)
        cached.setAutoRetryPending(true)
        #expect(!cached.unanchoredFeedSettled && feedWindow(for: cached).holdUnanchored)

        cached.setAutoRetryPending(false)
        #expect(cached.unanchoredFeedSettled)
        #expect(feedWindow(for: cached) == ChatLines.FeedWindow(holdUnanchored: false, earliest: yesterday))

        // Recovery after network returns: authoritative tail replaces cached window atomically.
        _ = cached.apply([dated(90, at: morning, role: "user", text: "Morning")],
                         span: ItemSpan(history: "hc", from: nil, to: 90), backlog: true, hasMore: true)
        for _ in 0..<50 where cached.isRebuilding { try await Task.sleep(for: .milliseconds(20)) }
        #expect(cached.blocksWindow.anchored && !cached.unanchoredFeedSettled)
        #expect(feedWindow(for: cached) == ChatLines.FeedWindow(holdUnanchored: false, earliest: morning))
        cached.stopCaching()

        // 2. Uncached empty store: retries exhausted settles and releases available feed cards (avoiding permanent hide).
        let uncached = ChatStore(key: SessionKey(machineID: "test", sessionID: "offline-empty-" + UUID().uuidString), cacheFolder: folder)
        #expect(feedWindow(for: uncached).holdUnanchored)
        uncached.recordItemsLoadError(offlineFailure)
        uncached.setAutoRetryPending(false)
        #expect(uncached.unanchoredFeedSettled)
        #expect(feedWindow(for: uncached) == ChatLines.FeedWindow(holdUnanchored: false, earliest: nil))
        uncached.stopCaching()

        // 3. Degraded fallback snapshot settles only after its blocks rebuild finishes, and clips safely to its window.
        let degraded = ChatStore(key: SessionKey(machineID: "test", sessionID: "fallback-settle-" + UUID().uuidString), cacheFolder: folder)
        _ = degraded.apply([dated(90, at: morning, role: "user", text: "Fallback tail")],
                           span: ItemSpan(history: "hf", from: nil, to: 90), backlog: true, hasMore: true, fallback: true)
        #expect(degraded.isRebuilding && !degraded.blocksWindow.partial && !degraded.unanchoredFeedSettled)
        #expect(feedWindow(for: degraded).holdUnanchored)
        for _ in 0..<50 where degraded.isRebuilding { try await Task.sleep(for: .milliseconds(20)) }
        #expect(degraded.blocksWindow.partial && !degraded.blocksWindow.anchored && degraded.unanchoredFeedSettled)
        #expect(feedWindow(for: degraded) == ChatLines.FeedWindow(holdUnanchored: false, earliest: morning))
        degraded.stopCaching()

        // 4. Cached store whose authoritative empty replacement clears stale blocks waits for rebuild before settling.
        let cleared = ChatStore(key: cachedKey, cacheFolder: folder)
        cleared.replace(with: [], hasMore: false, span: ItemSpan(history: "hc2", from: nil, to: 0))
        #expect(cleared.isRebuilding && !cleared.blocksWindow.anchored && feedWindow(for: cleared).holdUnanchored)
        for _ in 0..<50 where cleared.isRebuilding { try await Task.sleep(for: .milliseconds(20)) }
        #expect(cleared.blocksWindow.anchored && !cleared.blocksWindow.hasItems && cleared.blocks.isEmpty)
        #expect(feedWindow(for: cleared) == ChatLines.FeedWindow(holdUnanchored: false, earliest: nil))
        cleared.stopCaching()
        await CacheWrites.drain()
    }
}

/// Alignment with Rust `persona-core` and Android `ContinuityReducer` for `committed_to_seq` watermarks,
/// synthetic tail replacement on persistence, reconnect/catch-up cursor anchoring, and `ChatCache` self-healing.
@MainActor
struct CommittedWatermarkTests {
    private func makeItem(_ id: String, seq: Int, role: String = "assistant", kind: ItemKind = .text,
                          text: String? = nil, clientMsgID: String? = nil) -> Item {
        var it = Item(id: id, seq: seq, ts: nil, role: role, kind: kind, text: text,
                      toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
        it.clientMsgID = clientMsgID
        return it
    }

    private func userLine(_ id: String, seq: Int, clientMsgID: String? = "m-1") -> Item {
        makeItem(id, seq: seq, role: "user", kind: .text, text: "question", clientMsgID: clientMsgID)
    }

    private func syntheticTurnStore(cacheFolder: URL? = nil) -> ChatStore {
        let store = ChatStore(key: SessionKey(machineID: "fixture", sessionID: "synth-\(UUID())"), cacheFolder: cacheFolder)
        let live = [
            makeItem("40#0", seq: 40, text: "previous answer"),
            userLine("41@live#0", seq: 41),
            makeItem("42@live#0", seq: 42, kind: .thinking, text: "live step"),
        ]
        #expect(store.apply(live, span: ItemSpan(history: "h1", from: nil, to: 42, committedToSeq: 40),
                            backlog: true, hasMore: false) == .none)
        #expect(store.covered == 42)
        #expect(store.committedToSeq == 40)
        #expect(store.stableCovered == 40)
        return store
    }

    @Test func protocolDecodesCommittedToSeqAcrossHTTPAndWebSocketFrames() throws {
        let latestJSON = Data("""
            {"items":[],"has_more":true,"history":"h1","to_seq":12,"committed_to_seq":8}
            """.utf8)
        let latest = try JSON.decoder.decode(APIClient.ItemsResponse.self, from: latestJSON)
        #expect(latest.committedToSeq == 8)
        #expect(latest.span == ItemSpan(history: "h1", from: nil, to: 12, committedToSeq: 8))

        let newerJSON = Data("""
            {"items":[],"history":"h1","from_seq":8,"to_seq":12,"committed_to_seq":0,"more_after":true}
            """.utf8)
        let newer = try JSON.decoder.decode(APIClient.NewerResponse.self, from: newerJSON)
        #expect(newer.committedToSeq == 0)
        #expect(newer.span == ItemSpan(history: "h1", from: 8, to: 12, committedToSeq: 0))

        let wsJSON = Data("""
            {"type":"items","machine_id":"m1","session_id":"s1","items":[],"backlog":false,"history":"h1","from_seq":8,"to_seq":12,"committed_to_seq":9,"batch_more":true}
            """.utf8)
        guard case .items(_, _, false, nil, let span, false, nil, false, true) = ServerEvent.decode(wsJSON) else {
            Issue.record("expected decoded WebSocket items event with batch_more")
            return
        }
        #expect(span == ItemSpan(history: "h1", from: 8, to: 12, committedToSeq: 9))

        let wsDefaultBatchMoreJSON = Data("""
            {"type":"items","machine_id":"m1","session_id":"s1","items":[],"backlog":true,"history":"h1","from_seq":8,"to_seq":12,"committed_to_seq":9}
            """.utf8)
        guard case .items(_, _, true, nil, let span2, false, nil, false, false) = ServerEvent.decode(wsDefaultBatchMoreJSON) else {
            Issue.record("expected decoded WebSocket items event defaulting batch_more to false")
            return
        }
        #expect(span2 == ItemSpan(history: "h1", from: 8, to: 12, committedToSeq: 9))

        let omittedJSON = Data("""
            {"items":[],"has_more":false,"history":"h1","to_seq":12}
            """.utf8)
        let omitted = try JSON.decoder.decode(APIClient.ItemsResponse.self, from: omittedJSON)
        #expect(omitted.committedToSeq == nil)
        #expect(omitted.span.committedToSeq == nil)
    }

    @Test func incrementalRereadReplacesSameSeqProjectionThatChangedIDOnPersistence() {
        let store = syntheticTurnStore()
        defer { store.stopCaching() }
        let persisted = [
            userLine("41@disk#0", seq: 41),
            makeItem("42@disk#0", seq: 42, kind: .thinking, text: "step"),
            makeItem("43#0", seq: 43, text: "answer"),
        ]
        #expect(store.apply(persisted, span: ItemSpan(history: "h1", from: 40, to: 43)) == .none)
        #expect(store.items.map(\.id) == ["40#0", "41@disk#0", "42@disk#0", "43#0"])
        #expect(store.covered == 43)
        #expect(store.committedToSeq == nil)
        #expect(store.stableCovered == 43)
    }

    @Test func cappedIncrementalRereadPrunesEachPageAndSettlesWatermarkAtTip() {
        let store = syntheticTurnStore()
        defer { store.stopCaching() }
        let first = [userLine("41@disk#0", seq: 41)]
        #expect(store.apply(first, span: ItemSpan(history: "h1", from: 40, to: 41), moreAfter: true) == .fill)
        #expect(store.items.map(\.id) == ["40#0", "41@disk#0", "42@live#0"])
        #expect(store.committedToSeq == 40)
        #expect(store.stableCovered == 40)

        let second = [
            makeItem("42@disk#0", seq: 42, kind: .thinking, text: "step"),
            makeItem("42@disk#1", seq: 42, text: "answer"),
        ]
        #expect(store.apply(second, span: ItemSpan(history: "h1", from: 41, to: 42), moreAfter: false) == .none)
        #expect(store.items.map(\.id) == ["40#0", "41@disk#0", "42@disk#0", "42@disk#1"])
        #expect(store.committedToSeq == nil)
        #expect(store.stableCovered == 42)
    }

    @Test func syntheticTailShrinkTriggersReloadAndReplaceDropsGhostSteps() {
        let store = ChatStore(key: SessionKey(machineID: "fixture", sessionID: "shrink-\(UUID())"))
        defer { store.stopCaching() }
        let initial = [
            makeItem("6#0", seq: 6, role: "user", text: "prompt"),
            makeItem("7#0", seq: 7, kind: .thinking, text: "step 1"),
            makeItem("10#0", seq: 10, kind: .thinking, text: "step 3"),
        ]
        #expect(store.apply(initial, span: ItemSpan(history: "h1", from: nil, to: 10, committedToSeq: 6),
                            backlog: true, hasMore: true) == .none)
        #expect(store.committedToSeq == 6 && store.stableCovered == 6)

        // WebSocket replay omitting committed_to_seq above the watermark must not clear the active watermark.
        #expect(store.apply([], span: ItemSpan(history: "h1", from: 10, to: 10)) == .none)
        #expect(store.committedToSeq == 6)

        // Complete incremental re-read ending below inflated covered triggers reload.
        let shrunk = [
            makeItem("7#0", seq: 7, kind: .thinking, text: "final plan"),
            makeItem("8#0", seq: 8, text: "final persisted answer"),
        ]
        #expect(store.apply(shrunk, span: ItemSpan(history: "h1", from: 6, to: 8), moreAfter: false) == .reload)

        // Authoritative replace drops obsolete synthetic items above 8 and clears committedToSeq.
        let reloaded = [
            makeItem("6#0", seq: 6, role: "user", text: "prompt"),
            makeItem("7#0", seq: 7, kind: .thinking, text: "final plan"),
            makeItem("8#0", seq: 8, text: "final persisted answer"),
        ]
        store.replace(with: reloaded, hasMore: true, span: ItemSpan(history: "h1", from: nil, to: 8))
        #expect(store.covered == 8)
        #expect(store.committedToSeq == nil)
        #expect(store.stableCovered == 8)
        #expect(store.items.map(\.seq) == [6, 7, 8])
    }

    @Test func authoritativeLatestShrinksOverlappingTailAndReplacesWhenDisjoint() {
        let store = ChatStore(key: SessionKey(machineID: "fixture", sessionID: "latest-shrink-\(UUID())"))
        defer { store.stopCaching() }
        let initial = [
            makeItem("6#0", seq: 6, role: "user", text: "prompt"),
            makeItem("7#synth", seq: 7, kind: .thinking, text: "live step"),
            makeItem("8#synth", seq: 8, kind: .thinking, text: "vanishing step"),
        ]
        #expect(store.apply(initial, span: ItemSpan(history: "h1", from: nil, to: 8, committedToSeq: 6),
                            backlog: true, hasMore: true) == .none)
        store.prepend([
            makeItem("1#0", seq: 1, role: "user", text: "old Q"),
            makeItem("2#0", seq: 2, text: "old A"),
        ], hasMore: false)
        #expect(!store.hasMore)

        // Overlapping authoritative latest page drops obsolete synthetic steps while preserving older history.
        let graduated = [
            makeItem("6#0", seq: 6, role: "user", text: "prompt"),
            makeItem("7#real", seq: 7, text: "real persisted reply"),
        ]
        #expect(store.apply(graduated, span: ItemSpan(history: "h1", from: nil, to: 7),
                            backlog: true, hasMore: true) == .none)
        #expect(store.covered == 7)
        #expect(store.committedToSeq == nil)
        #expect(!store.hasMore)
        #expect(store.items.map(\.id) == ["1#0", "2#0", "6#0", "7#real"])

        // Re-enter a synthetic watermark, then arrive with a disjoint authoritative latest page (first.seq > prevCommitted + 1).
        #expect(store.apply([
            makeItem("7#real", seq: 7, text: "real persisted reply"),
            makeItem("8#synth", seq: 8, kind: .thinking, text: "live"),
            makeItem("9#synth", seq: 9, kind: .thinking, text: "live"),
        ], span: ItemSpan(history: "h1", from: nil, to: 9, committedToSeq: 7), backlog: true, hasMore: true) == .none)
        #expect(store.committedToSeq == 7)

        let disjoint = [
            makeItem("9#disk", seq: 9, role: "user", text: "jumped"),
            makeItem("10#disk", seq: 10, text: "jumped reply"),
        ]
        #expect(store.apply(disjoint, span: ItemSpan(history: "h1", from: nil, to: 10, committedToSeq: 9),
                            backlog: true, hasMore: true) == .none)
        #expect(store.items.map(\.id) == ["9#disk", "10#disk"])
        #expect(store.covered == 10)
        #expect(store.committedToSeq == 9)
        #expect(store.hasMore)

        // Disjoint rewind where to < prevCommitted also replaces cleanly without retaining synthetic higher seqs.
        let rewound = [makeItem("4#0", seq: 4, role: "user", text: "rewound")]
        #expect(store.apply(rewound, span: ItemSpan(history: "h1", from: nil, to: 4),
                            backlog: true, hasMore: false) == .none)
        #expect(store.items.map(\.id) == ["4#0"])
        #expect(store.covered == 4)
        #expect(store.committedToSeq == nil)

        // An empty authoritative latest page at to == prevCommitted still drops the obsolete synthetic tail.
        let emptyTail = ChatStore(key: SessionKey(machineID: "fixture", sessionID: "latest-empty-tail-\(UUID())"))
        defer { emptyTail.stopCaching() }
        #expect(emptyTail.apply([
            makeItem("6#0", seq: 6, role: "user", text: "prompt"),
            makeItem("7#synth", seq: 7, kind: .thinking, text: "ephemeral"),
        ], span: ItemSpan(history: "h1", from: nil, to: 7, committedToSeq: 6), backlog: true, hasMore: false) == .none)
        #expect(emptyTail.apply([], span: ItemSpan(history: "h1", from: nil, to: 6), backlog: true, hasMore: false) == .none)
        #expect(emptyTail.items.map(\.id) == ["6#0"])
        #expect(emptyTail.covered == 6)
        #expect(emptyTail.committedToSeq == nil)
    }

    @Test func pushesAboveWatermarkEmptyRereadsAndStillSyntheticRereadsKeepUnreplacedItems() {
        let store = syntheticTurnStore()
        defer { store.stopCaching() }

        // A live push past the watermark is not a re-read: nothing below it is dropped and the watermark stays.
        let push = [makeItem("43@live#0", seq: 43, kind: .thinking, text: "next live step")]
        #expect(store.apply(push, span: ItemSpan(history: "h1", from: 42, to: 43)) == .none)
        #expect(store.items.map(\.id) == ["40#0", "41@live#0", "42@live#0", "43@live#0"])
        #expect(store.committedToSeq == 40)

        // A WebSocket backlog omitting committed_to_seq does not wipe the active watermark.
        #expect(store.apply(store.items, span: ItemSpan(history: "h1", from: nil, to: 43),
                            backlog: true, hasMore: false, authoritativeTail: false) == .none)
        #expect(store.committedToSeq == 40)

        // An empty answer proves nothing about the range: keep the projection and watermark intact.
        #expect(store.apply([], span: ItemSpan(history: "h1", from: 40, to: 43)) == .none)
        #expect(store.items.count == 4)
        #expect(store.committedToSeq == 40)

        // A re-read that is itself still partly synthetic replaces the range and advances the watermark.
        let reread = [
            userLine("41@disk#0", seq: 41),
            makeItem("42@disk#0", seq: 42, kind: .thinking, text: "step"),
            makeItem("43@live#0", seq: 43, kind: .thinking, text: "next live step"),
        ]
        #expect(store.apply(reread, span: ItemSpan(history: "h1", from: 40, to: 43, committedToSeq: 42)) == .none)
        #expect(store.items.map(\.id) == ["40#0", "41@disk#0", "42@disk#0", "43@live#0"])
        #expect(store.committedToSeq == 42)
        #expect(store.stableCovered == 42)
    }

    @Test func historyResetAndClearBoundaryClearCommittedWatermarkAndRereadState() {
        let store = syntheticTurnStore()
        defer { store.stopCaching() }
        // Start a capped re-read so rereadThrough is active alongside committedToSeq.
        #expect(store.apply([userLine("41@disk#0", seq: 41)],
                            span: ItemSpan(history: "h1", from: 40, to: 41), moreAfter: true) == .fill)
        #expect(store.committedToSeq == 40)

        // Adopting a clear boundary clears committedToSeq and rereadThrough.
        #expect(store.adoptClearBoundary(ItemSpan(history: "h2", clearFloorSeq: 50)))
        #expect(store.committedToSeq == nil)
        #expect(store.covered == 50)
        #expect(store.stableCovered == 50)

        // A fresh synthetic turn followed by a history reset also clears committedToSeq and rereadThrough.
        let second = syntheticTurnStore()
        defer { second.stopCaching() }
        #expect(second.apply([makeItem("1#0", seq: 1, role: "user", text: "fresh")],
                             span: ItemSpan(history: "h-new", from: 0, to: 1)) == .none)
        #expect(second.committedToSeq == nil)
        #expect(second.stableCovered == 1)
    }

    @Test func appModelSubscribeAndFillAnchorOnStableCoveredAndAdvanceMultiPageRereads() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "committed-appmodel-\(UUID())", directoryHint: .isDirectory)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: folder) }

        let model = AppModel(stateFolder: folder)
        model.linksUpForTests = false
        let subscribeSince = Mutex<[Int?]>([])
        let afterQueries = Mutex<[String]>([])
        model.linkHooksForTests = (
            transport: { request in
                guard request.path.hasSuffix("/items"), let after = request.query["after_seq"] else {
                    throw APIError(status: 404, message: "ignored")
                }
                afterQueries.withLock { $0.append(after) }
                let payload: [String: Any]
                if after == "40" {
                    payload = [
                        "items": [["id": "41@disk#0", "seq": 41, "role": "user", "kind": "text", "text": "question", "client_msg_id": "m-1"]],
                        "history": "h1", "from_seq": 40, "to_seq": 41, "more_after": true,
                    ]
                } else {
                    payload = [
                        "items": [
                            ["id": "42@disk#0", "seq": 42, "role": "assistant", "kind": "thinking", "text": "step"],
                            ["id": "43#0", "seq": 43, "role": "assistant", "kind": "text", "text": "answer"],
                        ],
                        "history": "h1", "from_seq": 41, "to_seq": 43, "more_after": false,
                    ]
                }
                return try JSONSerialization.data(withJSONObject: payload)
            },
            socket: {
                let socket = SyncSocket()
                socket.onReceive = { message in
                    if message["type"] as? String == "subscribe" {
                        subscribeSince.withLock { $0.append(message["since_seq"] as? Int) }
                    }
                }
                return socket
            }
        )
        model.connectOnly(.demo)
        defer { for link in model.links { link.live.disconnect() } }

        let key = SessionKey(machineID: "fixture", sessionID: "model-committed-\(UUID())")
        let store = model.chat(key)
        #expect(store.apply([
            makeItem("40#0", seq: 40, text: "previous answer"),
            userLine("41@live#0", seq: 41),
            makeItem("42@live#0", seq: 42, kind: .thinking, text: "live step"),
        ], span: ItemSpan(history: "h1", from: nil, to: 42, committedToSeq: 40), backlog: true, hasMore: false) == .none)

        // Subscribing anchors since_seq at committedToSeq (40), not inflated covered (42).
        let owner = UUID()
        model.subscribe(key, by: owner)
        #expect(subscribeSince.withLock { $0 } == [40])
        model.unsubscribe(key, by: owner)

        // Catch-up fill starts at stableCovered (40), advances cleanly to 41 on capped page 1, replaces 41@live#0, and settles.
        await model.fill(key)
        #expect(afterQueries.withLock { $0 } == ["40", "41"])
        #expect(store.items.map(\.id) == ["40#0", "41@disk#0", "42@disk#0", "43#0"])
        #expect(store.committedToSeq == nil)
        #expect(store.covered == 43)

        // When committedToSeq == 0, subscribe omits since_seq rather than anchoring at the inflated covered seq.
        let zeroKey = SessionKey(machineID: "fixture", sessionID: "model-committed-zero-\(UUID())")
        let zeroStore = model.chat(zeroKey)
        #expect(zeroStore.apply([
            makeItem("1@live#0", seq: 1, role: "user", text: "first"),
            makeItem("5@live#0", seq: 5, kind: .thinking, text: "live"),
        ], span: ItemSpan(history: "h1", from: nil, to: 5, committedToSeq: 0), backlog: true, hasMore: false) == .none)
        let zeroOwner = UUID()
        model.subscribe(zeroKey, by: zeroOwner)
        #expect(subscribeSince.withLock { $0 } == [40, nil])
        model.unsubscribe(zeroKey, by: zeroOwner)
        #if DEBUG && os(iOS)
        ProductionContinuityShadow.shared.close(store)
        ProductionContinuityShadow.shared.close(zeroStore)
        #endif
        store.stopCaching()
        zeroStore.stopCaching()
        await CacheWrites.drain()
    }

    @Test func chatCacheStoresOnlyCommittedPrefixAndPersistsOnceGraduated() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "committed-cache-\(UUID())", directoryHint: .isDirectory)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: folder) }

        let key = SessionKey(machineID: "fixture", sessionID: "synthetic-tail")
        let store = ChatStore(key: key, cacheFolder: folder)
        let live = [
            userLine("39#0", seq: 39, clientMsgID: "m-0"),
            makeItem("40#0", seq: 40, text: "answer"),
            userLine("41@live#0", seq: 41),
            makeItem("42@live#0", seq: 42, kind: .thinking, text: "live step"),
        ]
        #expect(store.apply(live, span: ItemSpan(history: "h", from: nil, to: 42, committedToSeq: 40),
                            backlog: true, hasMore: false) == .none)
        store.flushCache()
        await CacheWrites.drain()

        let cached = try #require(ChatCache.load(key, in: folder))
        #expect(cached.items.map(\.id) == ["39#0", "40#0"])
        #expect(cached.covered == 40)
        #expect(cached.history == "h")

        // When items graduate to committed without changing ids or to_seq, the cache updates through 42.
        #expect(store.apply(live, span: ItemSpan(history: "h", from: nil, to: 42, committedToSeq: nil),
                            backlog: true, hasMore: false) == .none)
        store.flushCache()
        await CacheWrites.drain()
        let graduated = try #require(ChatCache.load(key, in: folder))
        #expect(graduated.items.map(\.id) == ["39#0", "40#0", "41@live#0", "42@live#0"])
        #expect(graduated.covered == 42)

        // When committedToSeq is 0, nothing synthetic is cached on disk.
        let zeroKey = SessionKey(machineID: "fixture", sessionID: "synthetic-zero")
        let zeroStore = ChatStore(key: zeroKey, cacheFolder: folder)
        #expect(zeroStore.apply([userLine("1@live#0", seq: 1)],
                                span: ItemSpan(history: "h0", from: nil, to: 1, committedToSeq: 0),
                                backlog: true, hasMore: false) == .none)
        zeroStore.flushCache()
        await CacheWrites.drain()
        #expect(ChatCache.load(zeroKey, in: folder) == nil)

        // Direct committedSnapshot boundary checks: out-of-range or nil watermarks keep the full snapshot.
        let unchangedAtTip = ChatCache.committedSnapshot(
            items: live, hasMore: true, history: "h", covered: 42, committedToSeq: 42
        )
        #expect(unchangedAtTip == ChatCache.Snapshot(items: live, hasMore: true, history: "h", covered: 42))
        let unchangedNegative = ChatCache.committedSnapshot(
            items: live, hasMore: true, history: "h", covered: 42, committedToSeq: -1
        )
        #expect(unchangedNegative == ChatCache.Snapshot(items: live, hasMore: true, history: "h", covered: 42))
        let clipped = ChatCache.committedSnapshot(
            items: live, hasMore: true, history: "h", covered: 42, committedToSeq: 40
        )
        #expect(clipped == ChatCache.Snapshot(items: Array(live.prefix(2)), hasMore: true, history: "h", covered: 40))
    }

    @Test func chatCacheSelfHealsLegacyDuplicateUserProjectionsWithoutAffectingHealthyLines() throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "duplicate-repair-\(UUID())", directoryHint: .isDirectory)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: folder) }

        let polluted = [
            userLine("39#0", seq: 39, clientMsgID: "m-0"),
            makeItem("40#0", seq: 40, text: "answer"),
            userLine("41@live#0", seq: 41, clientMsgID: "m-1"),
            userLine("41@disk#0", seq: 41, clientMsgID: "m-1"),
            makeItem("42#0", seq: 42, text: "reply"),
        ]
        let repaired = try #require(ChatCache.withoutDuplicateUserProjections(
            items: polluted, hasMore: false, history: "h", covered: 42
        ))
        #expect(repaired == ChatCache.Snapshot(
            items: Array(polluted.prefix(2)), hasMore: false, history: "h", covered: 40
        ))

        // Nothing before the duplicated line drops the cache entirely so the chat opens on its latest page.
        #expect(ChatCache.withoutDuplicateUserProjections(
            items: Array(polluted.dropFirst(2)), hasMore: false, history: "h", covered: 42
        ) == nil)

        // End-to-end through disk save + ChatStore restore: polluted cache truncates before seq 41.
        let key = SessionKey(machineID: "fixture", sessionID: "polluted")
        ChatCache.save(key, items: polluted, hasMore: false, history: "h", covered: 42, in: folder)
        let restored = ChatStore(key: key, cacheFolder: folder)
        defer { restored.stopCaching() }
        #expect(restored.items.map(\.id) == ["39#0", "40#0"])
        #expect(restored.covered == 40)

        // Multi-block user lines, distinct client_msg_id messages, assistant items, empty/nil client_msg_ids,
        // and same-id duplicates are never truncated.
        let healthy = [
            userLine("41#0", seq: 41, clientMsgID: "m-1"),
            makeItem("41#1", seq: 41, role: "user", kind: .image, clientMsgID: "m-1"),
            userLine("42@a#0", seq: 42, clientMsgID: "m-2"),
            userLine("42@b#0", seq: 42, clientMsgID: "m-3"),
            makeItem("43@a#0", seq: 43, role: "assistant", text: "one"),
            makeItem("43@b#0", seq: 43, role: "assistant", text: "two"),
            userLine("44@a#0", seq: 44, clientMsgID: ""),
            userLine("44@b#0", seq: 44, clientMsgID: ""),
            userLine("45@a#0", seq: 45, clientMsgID: nil),
            userLine("45@b#0", seq: 45, clientMsgID: nil),
            userLine("46#0", seq: 46, clientMsgID: "m-4"),
            userLine("46#0", seq: 46, clientMsgID: "m-4"),
        ]
        let unchanged = try #require(ChatCache.withoutDuplicateUserProjections(
            items: healthy, hasMore: false, history: "h", covered: 46
        ))
        #expect(unchanged == ChatCache.Snapshot(items: healthy, hasMore: false, history: "h", covered: 46))
    }

    @Test func webSocketZeroWatermarkBacklogReplacesSyntheticTailWithoutDuplicates() throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "ws-zero-watermark-\(UUID())", directoryHint: .isDirectory)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: folder) }

        let model = AppModel(stateFolder: folder)
        model.linksUpForTests = false
        model.linkHooksForTests = (transport: { _ in throw APIError(status: 404, message: "unused") }, socket: { SyncSocket() })
        model.connectOnly(.demo)
        defer { for link in model.links { link.live.disconnect() } }

        let group = model.groupIDs.first ?? ""
        let key = SessionKey(group: group, machineID: "fixture", sessionID: "ws-zero-\(UUID())")
        let store = model.chat(key)
        defer {
            #if DEBUG && os(iOS)
            ProductionContinuityShadow.shared.close(store)
            #endif
            store.stopCaching()
        }

        // Initial WebSocket live push arrives with explicit committed_to_seq = 0.
        let pushFrame = try JSONSerialization.data(withJSONObject: [
            "type": "items", "machine_id": key.machineID, "session_id": key.sessionID,
            "items": [
                ["id": "1@live#0", "seq": 1, "role": "user", "kind": "text", "text": "hello", "client_msg_id": "m-zero"],
                ["id": "2@live#0", "seq": 2, "role": "assistant", "kind": "thinking", "text": "working"],
            ],
            "history": "h1", "from_seq": 0, "to_seq": 2, "committed_to_seq": 0,
        ])
        let pushEvent = try #require(ServerEvent.decode(pushFrame))
        model.handle(pushEvent.stamped(group), group: group)
        #expect(store.covered == 2)
        #expect(store.committedToSeq == 0)
        #expect(store.stableCovered == 0)

        // Reconnect backlog still carrying committed_to_seq = 0 preserves the watermark without duplicating items.
        let stillLiveFrame = try JSONSerialization.data(withJSONObject: [
            "type": "items", "machine_id": key.machineID, "session_id": key.sessionID,
            "items": [
                ["id": "1@live#0", "seq": 1, "role": "user", "kind": "text", "text": "hello", "client_msg_id": "m-zero"],
                ["id": "2@live#0", "seq": 2, "role": "assistant", "kind": "thinking", "text": "working"],
            ],
            "backlog": true, "has_more": false, "history": "h1", "to_seq": 2, "committed_to_seq": 0,
        ])
        let stillLiveEvent = try #require(ServerEvent.decode(stillLiveFrame))
        model.handle(stillLiveEvent.stamped(group), group: group)
        #expect(store.items.map(\.id) == ["1@live#0", "2@live#0"])
        #expect(store.committedToSeq == 0)

        // Reconnect backlog after persistence (from_seq omitted, committed_to_seq omitted) replaces 1@live#0/2@live#0.
        let persistedFrame = try JSONSerialization.data(withJSONObject: [
            "type": "items", "machine_id": key.machineID, "session_id": key.sessionID,
            "items": [
                ["id": "1@disk#0", "seq": 1, "role": "user", "kind": "text", "text": "hello", "client_msg_id": "m-zero"],
                ["id": "2@disk#0", "seq": 2, "role": "assistant", "kind": "text", "text": "done"],
            ],
            "backlog": true, "has_more": false, "history": "h1", "to_seq": 2,
        ])
        let persistedEvent = try #require(ServerEvent.decode(persistedFrame))
        model.handle(persistedEvent.stamped(group), group: group)
        #expect(store.items.map(\.id) == ["1@disk#0", "2@disk#0"])
        #expect(store.covered == 2)
        #expect(store.committedToSeq == nil)
    }

    @Test func prefixReplayAnchorsCutoffAtStableCoveredAndReplacesUncommittedTail() {
        // 1. Direct prefix replay from seq 0 over a windowed store (firstSeq=90, committed=100, covered=110).
        let store = ChatStore(key: SessionKey(machineID: "fixture", sessionID: "prefix-watermark-\(UUID())"))
        defer { store.stopCaching() }
        let initialWindow = (90...100).map { makeItem("\($0)#0", seq: $0, text: "committed \($0)") }
            + (101...110).map { makeItem("\($0)@live#0", seq: $0, kind: .thinking, text: "live \($0)") }
        #expect(store.apply(initialWindow, span: ItemSpan(history: "h1", from: nil, to: 110, committedToSeq: 100),
                            backlog: true, hasMore: true) == .none)
        #expect(store.committedToSeq == 100 && store.covered == 110)

        let replay = (1...100).map { makeItem("\($0)#0", seq: $0, text: "committed \($0)") }
            + (101...110).map { makeItem("\($0)@disk#0", seq: $0, text: "persisted \($0)") }
        #expect(store.apply(replay, span: ItemSpan(history: "h1", from: 0, to: 110)) == .none)
        #expect(store.items.first?.seq == 90)
        #expect(store.items.count == 21)
        #expect(store.items.filter { $0.seq > 100 }.map(\.id) == (101...110).map { "\($0)@disk#0" })
        #expect(!store.items.contains { $0.id.contains("@live") })
        #expect(store.committedToSeq == nil && store.covered == 110)

        // 2. Prefix replay continuing after a history-switch reload whose latest page still carries a watermark.
        let switched = ChatStore(key: SessionKey(machineID: "fixture", sessionID: "prefix-switch-\(UUID())"))
        defer { switched.stopCaching() }
        #expect(switched.apply([makeItem("1#0", seq: 1, text: "old")],
                               span: ItemSpan(history: "h-old", from: nil, to: 1), backlog: true, hasMore: true) == .none)
        let firstChunk = (1...50).map { makeItem("\($0)#0", seq: $0, text: "new \($0)") }
        #expect(switched.apply(firstChunk, span: ItemSpan(history: "h-new", from: 0, to: 50), moreAfter: true) == .reload)

        let reloadedWindow = (90...100).map { makeItem("\($0)#0", seq: $0, text: "new \($0)") }
            + (101...110).map { makeItem("\($0)@live#0", seq: $0, kind: .thinking, text: "live \($0)") }
        switched.replace(with: reloadedWindow, hasMore: true,
                         span: ItemSpan(history: "h-new", from: nil, to: 110, committedToSeq: 100))
        #expect(switched.committedToSeq == 100 && switched.covered == 110)

        let remainingReplay = (51...100).map { makeItem("\($0)#0", seq: $0, text: "new \($0)") }
            + (101...110).map { makeItem("\($0)@disk#0", seq: $0, text: "disk \($0)") }
        #expect(switched.apply(remainingReplay, span: ItemSpan(history: "h-new", from: 50, to: 110)) == .none)
        #expect(switched.items.first?.seq == 90)
        #expect(switched.items.filter { $0.seq > 100 }.map(\.id) == (101...110).map { "\($0)@disk#0" })
        #expect(switched.committedToSeq == nil && switched.covered == 110)
    }

    @Test func prefixReplayEndingAtWatermarkTriggersReloadToDropStaleProjection() {
        // Window 90..110 with committedToSeq=100, covered=110: a complete prefix replay ending at to=100 leaves
        // tail.isEmpty && to <= cutoff, so it must trigger .reload instead of returning .none with stale 101..110.
        let store = ChatStore(key: SessionKey(machineID: "fixture", sessionID: "prefix-shrink-\(UUID())"))
        defer { store.stopCaching() }
        let window = (90...100).map { makeItem("\($0)#0", seq: $0, text: "committed \($0)") }
            + (101...110).map { makeItem("\($0)@live#0", seq: $0, kind: .thinking, text: "live \($0)") }
        #expect(store.apply(window, span: ItemSpan(history: "h1", from: nil, to: 110, committedToSeq: 100),
                            backlog: true, hasMore: true) == .none)

        let completeToWatermark = (1...100).map { makeItem("\($0)#0", seq: $0, text: "committed \($0)") }
        #expect(store.apply(completeToWatermark, span: ItemSpan(history: "h1", from: 0, to: 100)) == .reload)

        // Multi-frame prefix replay: intermediate chunk (batchMore: true) waits with .none, then final chunk ending
        // at to=100 (batchMore: false) triggers .reload.
        let multi = ChatStore(key: SessionKey(machineID: "fixture", sessionID: "prefix-multi-shrink-\(UUID())"))
        defer { multi.stopCaching() }
        #expect(multi.apply(window, span: ItemSpan(history: "h1", from: nil, to: 110, committedToSeq: 100),
                            backlog: true, hasMore: true) == .none)
        #expect(multi.apply((1...50).map { makeItem("\($0)#0", seq: $0, text: "committed \($0)") },
                            span: ItemSpan(history: "h1", from: 0, to: 50), batchMore: true) == .none)
        #expect(multi.apply((51...100).map { makeItem("\($0)#0", seq: $0, text: "committed \($0)") },
                            span: ItemSpan(history: "h1", from: 50, to: 100), batchMore: false) == .reload)

        // History-switch reload followed by remaining prefix replay ending at to=100 also triggers .reload.
        let switched = ChatStore(key: SessionKey(machineID: "fixture", sessionID: "prefix-switch-shrink-\(UUID())"))
        defer { switched.stopCaching() }
        #expect(switched.apply([makeItem("old#0", seq: 1, text: "old")],
                               span: ItemSpan(history: "h-old", from: nil, to: 1), backlog: true, hasMore: true) == .none)
        #expect(switched.apply((1...50).map { makeItem("\($0)#0", seq: $0, text: "new \($0)") },
                               span: ItemSpan(history: "h-new", from: 0, to: 50), batchMore: true) == .reload)
        switched.replace(with: window, hasMore: true,
                         span: ItemSpan(history: "h-new", from: nil, to: 110, committedToSeq: 100))
        #expect(switched.apply((51...100).map { makeItem("\($0)#0", seq: $0, text: "new \($0)") },
                               span: ItemSpan(history: "h-new", from: 50, to: 100)) == .reload)
    }

    @Test func wsMultiFrameBatchMoreContinuesRereadWithoutPrematureReloadAndDetectsFinalShrink() {
        let initial = [makeItem("40#0", seq: 40, text: "committed")]
            + (41...50).map { makeItem("\($0)@live#0", seq: $0, kind: .thinking, text: "live \($0)") }

        // Sub-case A: WS multi-page backlog / split frames 40->44 (batch_more=true) then 44->50 (batch_more=false)
        // replace all uncommitted items without triggering a premature reload or leaving duplicates.
        let fullStore = ChatStore(key: SessionKey(machineID: "fixture", sessionID: "ws-batch-more-full-\(UUID())"))
        defer { fullStore.stopCaching() }
        #expect(fullStore.apply(initial, span: ItemSpan(history: "h1", from: nil, to: 50, committedToSeq: 40),
                                backlog: true, hasMore: false) == .none)
        #expect(fullStore.apply((41...44).map { makeItem("\($0)@disk#0", seq: $0, text: "disk \($0)") },
                                span: ItemSpan(history: "h1", from: 40, to: 44), backlog: true,
                                moreAfter: false, batchMore: true) == .none)
        #expect(fullStore.committedToSeq == 40)
        #expect(fullStore.items.filter { $0.seq <= 44 }.map(\.id) == ["40#0"] + (41...44).map { "\($0)@disk#0" })

        #expect(fullStore.apply((45...50).map { makeItem("\($0)@disk#0", seq: $0, text: "disk \($0)") },
                                span: ItemSpan(history: "h1", from: 44, to: 50), backlog: true,
                                moreAfter: false, batchMore: false) == .none)
        #expect(fullStore.committedToSeq == nil && fullStore.covered == 50)
        #expect(fullStore.items.map(\.id) == ["40#0"] + (41...50).map { "\($0)@disk#0" })

        // Sub-case B: WS multi-page backlog 40->44 (batch_more=true) then final shrunk frame 44->47 (batch_more=false)
        // waits on frame 1 and triggers .reload on frame 2.
        let shrinkStore = ChatStore(key: SessionKey(machineID: "fixture", sessionID: "ws-batch-more-shrink-\(UUID())"))
        defer { shrinkStore.stopCaching() }
        #expect(shrinkStore.apply(initial, span: ItemSpan(history: "h1", from: nil, to: 50, committedToSeq: 40),
                                  backlog: true, hasMore: false) == .none)
        #expect(shrinkStore.apply((41...44).map { makeItem("\($0)@disk#0", seq: $0, text: "disk \($0)") },
                                  span: ItemSpan(history: "h1", from: 40, to: 44), backlog: true,
                                  moreAfter: false, batchMore: true) == .none)
        #expect(shrinkStore.apply((45...47).map { makeItem("\($0)@disk#0", seq: $0, text: "disk \($0)") },
                                  span: ItemSpan(history: "h1", from: 44, to: 47), backlog: true,
                                  moreAfter: false, batchMore: false) == .reload)

        // Sub-case C: oversized multi-block seq 41 (41#0, 41#1) split across batch_more frames must NOT advance
        // committedToSeq to 41 on chunk 1, so a mid-split reconnect still subscribes from 40 and never skips 41#1.
        let splitSeqInitial = [
            makeItem("40#0", seq: 40, text: "committed"),
            makeItem("41@live#0", seq: 41, kind: .thinking, text: "live block 0"),
            makeItem("41@live#1", seq: 41, kind: .text, text: "live block 1"),
            makeItem("42@live#0", seq: 42, kind: .text, text: "live 42"),
        ]
        let splitStore = ChatStore(key: SessionKey(machineID: "fixture", sessionID: "ws-split-seq-\(UUID())"))
        defer { splitStore.stopCaching() }
        #expect(splitStore.apply(splitSeqInitial, span: ItemSpan(history: "h1", from: nil, to: 42, committedToSeq: 40),
                                 backlog: true, hasMore: false) == .none)
        // Chunk 1 carries only 41#0 with server committed_to_seq=42 and batch_more=true.
        #expect(splitStore.apply([makeItem("41@disk#0", seq: 41, kind: .thinking, text: "disk block 0")],
                                 span: ItemSpan(history: "h1", from: 40, to: 41, committedToSeq: 42),
                                 backlog: true, moreAfter: false, batchMore: true) == .none)
        #expect(splitStore.committedToSeq == 40)
        #expect(splitStore.stableCovered == 40)

        // Chunk 2 arrives contiguously (from=41, to=42, batch_more=false) carrying 41#1 and 42#0 without dropping 41#0.
        #expect(splitStore.apply([
            makeItem("41@disk#1", seq: 41, kind: .text, text: "disk block 1"),
            makeItem("42@disk#0", seq: 42, kind: .text, text: "disk 42"),
        ], span: ItemSpan(history: "h1", from: 41, to: 42), backlog: true, moreAfter: false, batchMore: false) == .none)
        #expect(splitStore.committedToSeq == nil && splitStore.covered == 42)
        #expect(splitStore.items.map(\.id) == ["40#0", "41@disk#0", "41@disk#1", "42@disk#0"])
    }

    @Test func rereadAndSameHistoryReplacePreserveSupervisionUserEvidence() {
        // 1. Incremental re-read dropping an uncommitted item and an opened promoted fold must monotonically preserve
        // `supervisionUser` on both the same-ID replacement item and work items inside the dropped opened fold.
        let store = ChatStore(key: SessionKey(machineID: "fixture", sessionID: "supervision-reread-\(UUID())"))
        defer { store.stopCaching() }
        var promotedItem = makeItem("41@live#0", seq: 41, kind: .thinking, text: "live step")
        promotedItem.supervisionUser = true
        var promotedFold = makeItem("fold:42#0", seq: 42, kind: .fold, text: nil)
        var foldMeta = Fold(items: 2, tools: 2, thoughts: 0, until: nil, throughSeq: 43, throughID: "43#0")
        foldMeta.supervisionUser = true
        promotedFold.fold = foldMeta
        promotedFold.supervisionUser = true

        #expect(store.apply([
            makeItem("40#0", seq: 40, text: "committed"),
            promotedItem,
            promotedFold,
        ], span: ItemSpan(history: "h1", from: nil, to: 43, committedToSeq: 40), backlog: true, hasMore: false) == .none)
        // Expand the promoted fold into `opened` so dropUncommittedTail removes it from `opened`.
        store.unfold(promotedFold, into: [
            makeItem("42@live#0", seq: 42, kind: .toolUse, text: "call"),
            makeItem("43@live#0", seq: 43, kind: .toolResult, text: "result"),
        ])

        // Re-read returns same-ID 41@live#0 and persisted 42@disk#0 / 43@disk#0 omitting `supervisionUser`.
        #expect(store.apply([
            makeItem("41@live#0", seq: 41, kind: .thinking, text: "live step persisted"),
            makeItem("42@disk#0", seq: 42, kind: .toolUse, text: "call"),
            makeItem("43@disk#0", seq: 43, kind: .toolResult, text: "result"),
        ], span: ItemSpan(history: "h1", from: 40, to: 43)) == .none)
        #expect(store.items.first(where: { $0.id == "41@live#0" })?.supervisionUser == true)
        #expect(store.items.first(where: { $0.id == "42@disk#0" })?.supervisionUser == true)
        #expect(store.items.first(where: { $0.id == "43@disk#0" })?.supervisionUser == true)

        // 2. Same-generation replaceNative also preserves `supervisionUser` when the refreshed page omits it.
        store.replace(with: [
            makeItem("40#0", seq: 40, text: "committed"),
            makeItem("41@live#0", seq: 41, kind: .thinking, text: "reloaded"),
        ], hasMore: false, span: ItemSpan(history: "h1", from: nil, to: 41))
        #expect(store.items.first(where: { $0.id == "41@live#0" })?.supervisionUser == true)
    }

    @Test func cappedRereadTriggersReloadOnFinalShrinkAndNeverSkipsRaisedWatermarkGap() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "capped-reread-\(UUID())", directoryHint: .isDirectory)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: folder) }

        // Scenario A: committed=40, covered=50 -> capped page 40->44, then final page 44->47 must trigger .reload.
        let shrinkStore = ChatStore(key: SessionKey(machineID: "fixture", sessionID: "capped-shrink-\(UUID())"))
        defer { shrinkStore.stopCaching() }
        let initialShrink = [makeItem("40#0", seq: 40, text: "committed")]
            + (41...50).map { makeItem("\($0)@live#0", seq: $0, kind: .thinking, text: "live \($0)") }
        #expect(shrinkStore.apply(initialShrink, span: ItemSpan(history: "h1", from: nil, to: 50, committedToSeq: 40),
                                  backlog: true, hasMore: false) == .none)
        #expect(shrinkStore.apply((41...44).map { makeItem("\($0)@disk#0", seq: $0, text: "disk \($0)") },
                                  span: ItemSpan(history: "h1", from: 40, to: 44), moreAfter: true) == .fill)
        #expect(shrinkStore.apply((45...47).map { makeItem("\($0)@disk#0", seq: $0, text: "disk \($0)") },
                                  span: ItemSpan(history: "h1", from: 44, to: 47), moreAfter: false) == .reload)
        shrinkStore.replace(with: [makeItem("40#0", seq: 40, text: "committed")]
            + (41...47).map { makeItem("\($0)@disk#0", seq: $0, text: "disk \($0)") },
            hasMore: false, span: ItemSpan(history: "h1", from: nil, to: 47))
        #expect(shrinkStore.items.map(\.seq) == Array(40...47))
        #expect(shrinkStore.committedToSeq == nil && shrinkStore.covered == 47)

        // Scenario B (aligns with hub sessioncache cache_test.go): committed=3, covered=10; capped page 1 reads
        // through to=5 while reporting a raised committed_to_seq=8. Neither cache nor fill may jump past 5 to 8.
        let raisedKey = SessionKey(machineID: "fixture", sessionID: "raised-watermark-\(UUID())")
        let raisedStore = ChatStore(key: raisedKey, cacheFolder: folder)
        defer { raisedStore.stopCaching() }
        let initialRaised = (1...3).map { makeItem("\($0)#0", seq: $0, text: "committed \($0)") }
            + (4...10).map { makeItem("\($0)@live#0", seq: $0, kind: .thinking, text: "live \($0)") }
        #expect(raisedStore.apply(initialRaised, span: ItemSpan(history: "h1", from: nil, to: 10, committedToSeq: 3),
                                  backlog: true, hasMore: false) == .none)

        #expect(raisedStore.apply([
            makeItem("4@disk#0", seq: 4, text: "disk 4"),
            makeItem("5@disk#0", seq: 5, text: "disk 5"),
        ], span: ItemSpan(history: "h1", from: 3, to: 5, committedToSeq: 8), moreAfter: true) == .fill)
        #expect(raisedStore.committedToSeq == 5)
        #expect(raisedStore.stableCovered == 5)

        // Disk cache must stop at 5 and never persist unreplaced projections 6@live..8@live.
        raisedStore.flushCache()
        await CacheWrites.drain()
        let cachedMid = try #require(ChatCache.load(raisedKey, in: folder))
        #expect(cachedMid.covered == 5)
        #expect(cachedMid.items.map(\.id) == ["1#0", "2#0", "3#0", "4@disk#0", "5@disk#0"])

        // A skipped continuation from 8 must not settle the watermark or drop the unreplaced 6..8 frontier.
        #expect(raisedStore.apply([
            makeItem("9@disk#0", seq: 9, text: "disk 9"),
            makeItem("10@disk#0", seq: 10, text: "disk 10"),
        ], span: ItemSpan(history: "h1", from: 8, to: 10), moreAfter: false) == .none)
        #expect(raisedStore.committedToSeq == 5)

        // Legal continuation from 5 replaces 6..10 and settles cleanly.
        #expect(raisedStore.apply((6...10).map { makeItem("\($0)@disk#0", seq: $0, text: "disk \($0)") },
                                  span: ItemSpan(history: "h1", from: 5, to: 10), moreAfter: false) == .none)
        #expect(raisedStore.committedToSeq == nil && raisedStore.covered == 10)
        #expect(!raisedStore.items.contains { $0.id.contains("@live") })

        // End-to-end AppModel.fill: page 1 (to=5, committed_to_seq=8) must continue at after_seq=5, not 8.
        let model = AppModel(stateFolder: folder)
        model.linksUpForTests = false
        let queries = Mutex<[String]>([])
        model.linkHooksForTests = (
            transport: { request in
                guard request.path.hasSuffix("/items"), let after = request.query["after_seq"] else {
                    throw APIError(status: 404, message: "ignored")
                }
                queries.withLock { $0.append(after) }
                let body: [String: Any]
                if after == "3" {
                    body = [
                        "items": [
                            ["id": "4@disk#0", "seq": 4, "role": "assistant", "kind": "text", "text": "disk 4"],
                            ["id": "5@disk#0", "seq": 5, "role": "assistant", "kind": "text", "text": "disk 5"],
                        ],
                        "history": "h1", "from_seq": 3, "to_seq": 5, "committed_to_seq": 8, "more_after": true,
                    ]
                } else {
                    body = [
                        "items": (6...10).map { ["id": "\($0)@disk#0", "seq": $0, "role": "assistant", "kind": "text", "text": "disk \($0)"] },
                        "history": "h1", "from_seq": 5, "to_seq": 10, "more_after": false,
                    ]
                }
                return try JSONSerialization.data(withJSONObject: body)
            },
            socket: { SyncSocket() }
        )
        model.connectOnly(.demo)
        defer { for link in model.links { link.live.disconnect() } }

        let fillKey = SessionKey(machineID: "fixture", sessionID: "fill-raised-\(UUID())")
        let fillStore = model.chat(fillKey)
        defer {
            #if DEBUG && os(iOS)
            ProductionContinuityShadow.shared.close(fillStore)
            #endif
            fillStore.stopCaching()
        }
        #expect(fillStore.apply(initialRaised, span: ItemSpan(history: "h1", from: nil, to: 10, committedToSeq: 3),
                                backlog: true, hasMore: false) == .none)
        await model.fill(fillKey)
        #expect(queries.withLock { $0 } == ["3", "5"])
        #expect(fillStore.items.map(\.id) == ["1#0", "2#0", "3#0"] + (4...10).map { "\($0)@disk#0" })
        #expect(fillStore.committedToSeq == nil && fillStore.covered == 10)

        // Scenario C (symmetric): committed advances 3->5 while capped page 1 reads further through to=7.
        // Page 2 must continue at after_seq=7 rather than falling back to stableCovered=5 and re-reading 5->7.
        let aheadQueries = Mutex<[String]>([])
        let aheadModel = AppModel(stateFolder: folder)
        aheadModel.linksUpForTests = false
        aheadModel.linkHooksForTests = (
            transport: { request in
                guard request.path.hasSuffix("/items"), let after = request.query["after_seq"] else {
                    throw APIError(status: 404, message: "ignored")
                }
                aheadQueries.withLock { $0.append(after) }
                let body: [String: Any]
                if after == "3" {
                    body = [
                        "items": (4...7).map { ["id": "\($0)@disk#0", "seq": $0, "role": "assistant", "kind": "text", "text": "disk \($0)"] },
                        "history": "h1", "from_seq": 3, "to_seq": 7, "committed_to_seq": 5, "more_after": true,
                    ]
                } else {
                    body = [
                        "items": (8...10).map { ["id": "\($0)@disk#0", "seq": $0, "role": "assistant", "kind": "text", "text": "disk \($0)"] },
                        "history": "h1", "from_seq": 7, "to_seq": 10, "more_after": false,
                    ]
                }
                return try JSONSerialization.data(withJSONObject: body)
            },
            socket: { SyncSocket() }
        )
        aheadModel.connectOnly(.demo)
        defer { for link in aheadModel.links { link.live.disconnect() } }

        let aheadKey = SessionKey(machineID: "fixture", sessionID: "fill-ahead-\(UUID())")
        let aheadStore = aheadModel.chat(aheadKey)
        defer {
            #if DEBUG && os(iOS)
            ProductionContinuityShadow.shared.close(aheadStore)
            #endif
            aheadStore.stopCaching()
        }
        #expect(aheadStore.apply(initialRaised, span: ItemSpan(history: "h1", from: nil, to: 10, committedToSeq: 3),
                                 backlog: true, hasMore: false) == .none)
        await aheadModel.fill(aheadKey)
        #expect(aheadQueries.withLock { $0 } == ["3", "7"])
        #expect(aheadStore.items.map(\.id) == ["1#0", "2#0", "3#0"] + (4...10).map { "\($0)@disk#0" })
        #expect(aheadStore.committedToSeq == nil && aheadStore.covered == 10)
        await CacheWrites.drain()
    }

    @Test func crossHistoryFallbackReplaceDropsOldGenerationWatermarkAndCursor() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "fallback-history-\(UUID())", directoryHint: .isDirectory)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: folder) }

        let key = SessionKey(machineID: "fixture", sessionID: "fallback-cross-history-\(UUID())")
        let store = ChatStore(key: key, cacheFolder: folder)
        defer { store.stopCaching() }

        #expect(store.apply([
            makeItem("40#0", seq: 40, text: "old committed"),
            makeItem("41@live#0", seq: 41, kind: .thinking, text: "old live"),
            makeItem("50@live#0", seq: 50, kind: .thinking, text: "old tail"),
        ], span: ItemSpan(history: "h1", from: nil, to: 50, committedToSeq: 40), backlog: true, hasMore: true) == .none)
        #expect(store.apply([makeItem("41@disk#0", seq: 41, text: "old disk")],
                            span: ItemSpan(history: "h1", from: 40, to: 41), moreAfter: true) == .fill)
        store.flushCache()
        await CacheWrites.drain()
        let savedBeforeFallback = try #require(ChatCache.load(key, in: folder))

        // Degraded cross-history reload replaces visible items with the new generation but must clear h1's covered,
        // committedToSeq, and rereadThrough so the subsequent authoritative h2 page is not judged against h1's seqs.
        store.replace(with: [makeItem("1#fb", seq: 1, text: "degraded new gen")],
                      hasMore: false, span: ItemSpan(history: "h2", from: nil, to: 5), fallback: true)
        #expect(store.history == "h2")
        #expect(store.partial && !store.anchored && !store.loadedOnce)
        #expect(store.covered == 0)
        #expect(store.committedToSeq == nil)
        #expect(store.stableCovered == 0)
        await CacheWrites.drain()
        #expect(ChatCache.load(key, in: folder)?.history == savedBeforeFallback.history)

        // Next authoritative h2 page (to=10) replaces degraded fallback rows instead of merging `1#fb` beside `1#0`.
        #expect(store.apply([
            makeItem("1#0", seq: 1, text: "real h2 1"),
            makeItem("10#0", seq: 10, text: "real h2 10"),
        ], span: ItemSpan(history: "h2", from: nil, to: 10), backlog: true, hasMore: false) == .none)
        #expect(store.anchored && !store.partial)
        #expect(store.covered == 10 && store.committedToSeq == nil)
        #expect(store.items.map(\.id) == ["1#0", "10#0"])

        // Same-history fallback carrying higher-seq degraded rows (20#fb) is also replaced whole without keeping 20#fb,
        // and a previously scheduled throttled cache save must never flush fallback items to disk.
        let throttleKey = SessionKey(machineID: "fixture", sessionID: "fallback-throttle-\(UUID())")
        let throttleStore = ChatStore(key: throttleKey, cacheFolder: folder)
        defer { throttleStore.stopCaching() }
        #expect(throttleStore.apply([makeItem("1#0", seq: 1, text: "healthy")],
                                    span: ItemSpan(history: "h1", from: nil, to: 1), backlog: true, hasMore: false) == .none)
        throttleStore.flushCache()
        await CacheWrites.drain()
        // Trigger a new throttled save (not yet flushed), then mutate in-memory items with a degraded fallback page.
        #expect(throttleStore.apply([makeItem("2#0", seq: 2, text: "healthy 2")],
                                    span: ItemSpan(history: "h1", from: 1, to: 2)) == .none)
        throttleStore.replace(with: [
            makeItem("1#fb", seq: 1, text: "degraded 1"),
            makeItem("20#fb", seq: 20, text: "degraded high"),
        ], hasMore: false, span: ItemSpan(history: "h1", from: nil, to: 20), fallback: true)
        throttleStore.flushCache()
        await CacheWrites.drain()
        #expect(ChatCache.load(throttleKey, in: folder)?.items.map(\.id) == ["1#0"])

        // Next authoritative latest page removes both 1#fb and higher-seq 20#fb.
        #expect(throttleStore.apply([
            makeItem("1#0", seq: 1, text: "healthy"),
            makeItem("2#0", seq: 2, text: "healthy 2"),
        ], span: ItemSpan(history: "h1", from: nil, to: 2), backlog: true, hasMore: false) == .none)
        #expect(throttleStore.items.map(\.id) == ["1#0", "2#0"])
        #expect(throttleStore.anchored && !throttleStore.partial && throttleStore.covered == 2)

        // AppModel.applyPrefetch also preserves fallback=true without advancing covered or clearing committedToSeq.
        let model = AppModel(stateFolder: folder)
        model.linksUpForTests = false
        let prefetchStore = model.chat(SessionKey(machineID: "fixture", sessionID: "prefetch-fallback-\(UUID())"))
        defer {
            #if DEBUG && os(iOS)
            ProductionContinuityShadow.shared.close(prefetchStore)
            #endif
            prefetchStore.stopCaching()
        }
        #expect(prefetchStore.apply([
            makeItem("40#0", seq: 40, text: "committed"),
            makeItem("42@live#0", seq: 42, kind: .thinking, text: "live"),
        ], span: ItemSpan(history: "h1", from: nil, to: 42, committedToSeq: 40), backlog: true, hasMore: false) == .none)
        _ = model.applyPrefetch(prefetchStore, items: [makeItem("43#fb", seq: 43, text: "degraded")],
                                span: ItemSpan(history: "h1", from: 40, to: 43), moreAfter: false, fallback: true)
        #expect(prefetchStore.partial)
        #expect(prefetchStore.covered == 42)
        #expect(prefetchStore.committedToSeq == 40)
    }

    @Test func committedSnapshotDropsCrossWatermarkFoldAndPullsCursorBack() {
        var spanningFold = makeItem("fold:40#0", seq: 40, kind: .fold, text: nil)
        spanningFold.fold = Fold(items: 3, tools: 2, thoughts: 1, until: nil, throughSeq: 42, throughID: "42#0")
        var committedFold = makeItem("fold:38#0", seq: 38, kind: .fold, text: nil)
        committedFold.fold = Fold(items: 2, tools: 1, thoughts: 1, until: nil, throughSeq: 39, throughID: "39#0")
        let anchor = makeItem("37#0", seq: 37, role: "user", text: "prompt")

        let clipped = ChatCache.committedSnapshot(
            items: [anchor, committedFold, spanningFold],
            hasMore: true,
            history: "h1",
            covered: 42,
            committedToSeq: 40
        )
        #expect(clipped.items.map(\.id) == ["37#0", "fold:38#0"])
        #expect(clipped.covered == 39)

        // A fold ending right at committedToSeq is fully committed and stays in the snapshot.
        var exactFold = makeItem("fold:39#0", seq: 39, kind: .fold, text: nil)
        exactFold.fold = Fold(items: 2, tools: 1, thoughts: 1, until: nil, throughSeq: 40, throughID: "40#0")
        let kept = ChatCache.committedSnapshot(
            items: [anchor, exactFold, makeItem("41@live#0", seq: 41, kind: .thinking, text: "live")],
            hasMore: false,
            history: "h1",
            covered: 41,
            committedToSeq: 40
        )
        #expect(kept.items.map(\.id) == ["37#0", "fold:39#0"])
        #expect(kept.covered == 40)

        // A plan-bearing fold with retainedFromSeq=39 and seq=43 straddles committedToSeq=40 even though item.seq > 40:
        // the fixed-point loop must pull safeCovered back to 38 (and drop the fold).
        var planFold = makeItem("fold:43#0", seq: 43, kind: .fold, text: nil)
        var planMeta = Fold(items: 4, tools: 2, thoughts: 2, until: nil, throughSeq: 43, throughID: "43#0")
        planMeta.retainedFromSeq = 39
        planFold.fold = planMeta
        let keep38 = makeItem("38#0", seq: 38, role: "assistant", text: "safe 38")
        let planClipped = ChatCache.committedSnapshot(
            items: [anchor, keep38, planFold],
            hasMore: true,
            history: "h1",
            covered: 43,
            committedToSeq: 40
        )
        #expect(planClipped.covered == 38)
        #expect(planClipped.items.map(\.id) == ["37#0", "38#0"])

        // Cascading fixed-point pullback: pulling safeCovered to 38 exposes an earlier fold (37..39), pulling to 36.
        var earlierFold = makeItem("fold:37#0", seq: 37, kind: .fold, text: nil)
        earlierFold.fold = Fold(items: 3, tools: 1, thoughts: 2, until: nil, throughSeq: 39, throughID: "39#0")
        let keep36 = makeItem("36#0", seq: 36, role: "user", text: "prompt 36")
        let cascaded = ChatCache.committedSnapshot(
            items: [keep36, earlierFold, planFold],
            hasMore: true,
            history: "h1",
            covered: 43,
            committedToSeq: 40
        )
        #expect(cascaded.covered == 36)
        #expect(cascaded.items.map(\.id) == ["36#0"])
    }

    @Test func crossWatermarkVisibleFoldReloadsWhenUncoveredAndDropsWhenCovered() {
        var spanningFold = makeItem("fold:40#0", seq: 40, kind: .fold, text: nil)
        spanningFold.fold = Fold(items: 3, tools: 2, thoughts: 1, until: nil, throughSeq: 42, throughID: "42#0")
        var planFold = makeItem("fold:41#0", seq: 41, kind: .fold, text: nil)
        var planMeta = Fold(items: 4, tools: 2, thoughts: 2, until: nil, throughSeq: 42, throughID: "42#0")
        planMeta.retainedFromSeq = 39
        planFold.fold = planMeta

        // Incremental re-read starting at from=40 cannot cover fold start 40 (or retainedFromSeq 39): must .reload.
        let uncoveredStore = ChatStore(key: SessionKey(machineID: "fixture", sessionID: "fold-uncovered-\(UUID())"))
        defer { uncoveredStore.stopCaching() }
        #expect(uncoveredStore.apply([makeItem("38#0", seq: 38, text: "ok"), spanningFold],
                                     span: ItemSpan(history: "h1", from: nil, to: 42, committedToSeq: 40),
                                     backlog: true, hasMore: false) == .none)
        #expect(uncoveredStore.apply([
            makeItem("41@disk#0", seq: 41, text: "disk 41"),
            makeItem("42@disk#0", seq: 42, text: "disk 42"),
        ], span: ItemSpan(history: "h1", from: 40, to: 42)) == .reload)

        // Incremental re-read starting strictly before fold start (from=38 < 39) covers it and drops it cleanly.
        let coveredStore = ChatStore(key: SessionKey(machineID: "fixture", sessionID: "fold-covered-\(UUID())"))
        defer { coveredStore.stopCaching() }
        #expect(coveredStore.apply([makeItem("38#0", seq: 38, text: "ok"), planFold],
                                   span: ItemSpan(history: "h1", from: nil, to: 42, committedToSeq: 40),
                                   backlog: true, hasMore: false) == .none)
        #expect(coveredStore.apply([
            makeItem("39@disk#0", seq: 39, text: "disk 39"),
            makeItem("40@disk#0", seq: 40, text: "disk 40"),
            makeItem("41@disk#0", seq: 41, text: "disk 41"),
            makeItem("42@disk#0", seq: 42, text: "disk 42"),
        ], span: ItemSpan(history: "h1", from: 38, to: 42)) == .none)
        #expect(coveredStore.items.map(\.id) == ["38#0", "39@disk#0", "40@disk#0", "41@disk#0", "42@disk#0"])
        #expect(coveredStore.committedToSeq == nil)

        // Authoritative latest page starting past fold start (seq=41 > 40) replaces whole so no hole or dirty fold stays.
        let latestStore = ChatStore(key: SessionKey(machineID: "fixture", sessionID: "fold-latest-\(UUID())"))
        defer { latestStore.stopCaching() }
        #expect(latestStore.apply([makeItem("38#0", seq: 38, text: "ok"), spanningFold],
                                  span: ItemSpan(history: "h1", from: nil, to: 42, committedToSeq: 40),
                                  backlog: true, hasMore: false) == .none)
        #expect(latestStore.apply([
            makeItem("41@disk#0", seq: 41, text: "disk 41"),
            makeItem("42@disk#0", seq: 42, text: "disk 42"),
        ], span: ItemSpan(history: "h1", from: nil, to: 42), backlog: true, hasMore: true) == .none)
        #expect(latestStore.items.map(\.id) == ["41@disk#0", "42@disk#0"])
        #expect(latestStore.committedToSeq == nil)

        // Prefix replay trimmed at cutoff=40 also cannot cover a visible fold starting at seq=40: must .reload.
        let prefixFoldStore = ChatStore(key: SessionKey(machineID: "fixture", sessionID: "fold-prefix-\(UUID())"))
        defer { prefixFoldStore.stopCaching() }
        #expect(prefixFoldStore.apply([makeItem("38#0", seq: 38, text: "ok"), spanningFold],
                                      span: ItemSpan(history: "h1", from: nil, to: 42, committedToSeq: 40),
                                      backlog: true, hasMore: true) == .none)
        let replayItems = (1...40).map { makeItem("\($0)#0", seq: $0, text: "line \($0)") }
            + [makeItem("41@disk#0", seq: 41, text: "disk 41"), makeItem("42@disk#0", seq: 42, text: "disk 42")]
        #expect(prefixFoldStore.apply(replayItems, span: ItemSpan(history: "h1", from: 0, to: 42)) == .reload)

        // Dropping a cross-watermark server background fold also clears its session-memory expansion state.
        var bgFold = makeItem("bgfold:40#0", seq: 40, kind: .fold, text: nil)
        bgFold.fold = Fold(items: 3, tools: 1, thoughts: 0, until: nil, throughSeq: 42, throughID: "42#0",
                           scope: "background", rounds: 2)
        let bgStore = ChatStore(key: SessionKey(machineID: "fixture", sessionID: "bgfold-drop-\(UUID())"))
        defer { bgStore.stopCaching() }
        #expect(bgStore.apply([makeItem("38#0", seq: 38, text: "ok"), bgFold],
                              span: ItemSpan(history: "h1", from: nil, to: 42, committedToSeq: 40),
                              backlog: true, hasMore: false) == .none)
        bgStore.applyBackgroundFoldPage(bgFold.id,
                                        page: ExpandedBackgroundFold(items: [makeItem("41@exp#0", seq: 41, text: "expanded")],
                                                                     more: false, nextFrom: nil),
                                        continuation: false)
        #expect(bgStore.loadedBackgroundFold(bgFold.id) != nil)
        #expect(bgStore.apply([
            makeItem("40@disk#0", seq: 40, text: "disk 40"),
            makeItem("41@disk#0", seq: 41, text: "disk 41"),
            makeItem("42@disk#0", seq: 42, text: "disk 42"),
        ], span: ItemSpan(history: "h1", from: 39, to: 42)) == .none)
        #expect(bgStore.items.map(\.id) == ["38#0", "40@disk#0", "41@disk#0", "42@disk#0"])
        #expect(bgStore.loadedBackgroundFold(bgFold.id) == nil)
        #expect(bgStore.committedToSeq == nil)
    }

    @Test func sameIDRereadDoesNotConsumeNewerPendingMessageViaTextFallback() {
        let store = ChatStore(key: SessionKey(machineID: "fixture", sessionID: "pending-same-id-\(UUID())"))
        defer { store.stopCaching() }

        // Display an uncommitted user item without client_msg_id.
        let existingUser = makeItem("41@live#0", seq: 41, role: "user", kind: .text, text: "Continue", clientMsgID: nil)
        let liveStep = makeItem("42@live#0", seq: 42, kind: .thinking, text: "working")
        #expect(store.apply([
            makeItem("40#0", seq: 40, text: "previous"),
            existingUser,
            liveStep,
        ], span: ItemSpan(history: "h1", from: nil, to: 42, committedToSeq: 40), backlog: true, hasMore: false) == .none)

        // User sends a second "Continue" while 41@live#0 is still uncommitted.
        let newerPending = PendingMessage(text: "Continue", images: [], state: .sending)
        store.pending = [newerPending]

        // Incremental re-read returning the same id "41@live#0" must not treat it as newly arrived or consume pending.
        #expect(store.apply([existingUser, liveStep],
                            span: ItemSpan(history: "h1", from: 40, to: 42, committedToSeq: 40)) == .none)
        #expect(store.pending.map(\.id) == [newerPending.id])

        // Authoritative latest page returning the same id "41@live#0" also leaves the newer pending bubble intact.
        #expect(store.apply([makeItem("40#0", seq: 40, text: "previous"), existingUser, liveStep],
                            span: ItemSpan(history: "h1", from: nil, to: 42, committedToSeq: 40),
                            backlog: true, hasMore: false) == .none)
        #expect(store.pending.map(\.id) == [newerPending.id])

        // Re-read replacing 41@live#0 with a different persisted id 41@disk#0 at the same (seq: 41, part: 0) without
        // client_msg_id must also leave the newer pending bubble intact.
        let persistedDifferentID = makeItem("41@disk#0", seq: 41, role: "user", kind: .text, text: "Continue", clientMsgID: nil)
        #expect(store.apply([persistedDifferentID, makeItem("42@disk#0", seq: 42, kind: .thinking, text: "working")],
                            span: ItemSpan(history: "h1", from: 40, to: 42)) == .none)
        #expect(store.pending.map(\.id) == [newerPending.id])

        // Same-generation whole-page replace (both same id and switched id at seq 41) leaves the newer pending intact.
        store.replace(with: [
            makeItem("40#0", seq: 40, text: "previous"),
            persistedDifferentID,
            makeItem("42@disk#0", seq: 42, kind: .thinking, text: "working"),
        ], hasMore: false, span: ItemSpan(history: "h1", from: nil, to: 42))
        #expect(store.pending.map(\.id) == [newerPending.id])

        store.replace(with: [
            makeItem("40#0", seq: 40, text: "previous"),
            makeItem("41@reloaded#0", seq: 41, role: "user", kind: .text, text: "Continue", clientMsgID: nil),
            makeItem("42@disk#0", seq: 42, kind: .thinking, text: "working"),
        ], hasMore: false, span: ItemSpan(history: "h1", from: nil, to: 42))
        #expect(store.pending.map(\.id) == [newerPending.id])

        // Once the genuinely new second "Continue" lands at a new seq, pending is consumed as expected.
        let secondArrived = makeItem("43#0", seq: 43, role: "user", kind: .text, text: "Continue", clientMsgID: nil)
        #expect(store.apply([secondArrived], span: ItemSpan(history: "h1", from: 42, to: 43)) == .none)
        #expect(store.pending.isEmpty)

        // Explicit client_msg_id on a same-generation replace still consumes its tied pending message normally.
        let tiedPending = PendingMessage(text: "Continue", images: [], state: .sending)
        store.pending = [tiedPending]
        store.replace(with: [
            makeItem("40#0", seq: 40, text: "previous"),
            makeItem("41@tied#0", seq: 41, role: "user", kind: .text, text: "Continue", clientMsgID: tiedPending.id.uuidString),
        ], hasMore: false, span: ItemSpan(history: "h1", from: nil, to: 41))
        #expect(store.pending.isEmpty)
    }
}
