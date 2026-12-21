import Foundation
import Testing
@testable import Persona
import PersonaWire

@MainActor
struct ItemsLoadRecoveryTests {
    private func item(_ seq: Int, text: String = "Sample message") -> Item {
        Item(id: "\(seq)#0", seq: seq, ts: Date(timeIntervalSince1970: 1_700_000_000 + Double(seq)),
             role: "assistant", kind: .text, text: text,
             toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
    }

    @Test func classifierDistinguishesTimeoutRetryableNonRetryableAndCancellation() {
        #expect(ItemsLoadErrorClassifier.classify(CancellationError()) == nil)
        #expect(ItemsLoadErrorClassifier.classify(URLError(.cancelled)) == nil)

        let urlTimeout = ItemsLoadErrorClassifier.classify(URLError(.timedOut))
        #expect(urlTimeout?.kind == .timeout && urlTimeout?.retryable == true)

        let http504 = ItemsLoadErrorClassifier.classify(APIError(status: 504, message: "gateway timeout"))
        #expect(http504?.kind == .timeout && http504?.retryable == true)

        let deadline = ItemsLoadErrorClassifier.classify(APIError(status: 500, message: "context deadline exceeded"))
        #expect(deadline?.kind == .timeout && deadline?.retryable == true)

        let http503 = ItemsLoadErrorClassifier.classify(APIError(status: 503, message: "temporarily unavailable"))
        #expect(http503?.kind == .failed && http503?.retryable == true)

        let offline = ItemsLoadErrorClassifier.classify(URLError(.notConnectedToInternet))
        #expect(offline?.kind == .failed && offline?.retryable == true)

        for status in [401, 403, 404, 409] {
            let err = ItemsLoadErrorClassifier.classify(APIError(status: status, message: "client error"))
            #expect(err?.kind == .unavailable && err?.retryable == false)
        }
        for code in ["assistant_offline", "agent_stopped", "conversation_deleted", "not_loaded"] {
            let err = ItemsLoadErrorClassifier.classify(APIError(status: 503, message: code, fields: ["code": code]))
            #expect(err?.kind == .unavailable && err?.retryable == false)
        }
        #expect(ItemsAutoRetryPolicy.delaysSeconds == [2, 5, 10])
        #expect(ItemsAutoRetryPolicy.delay(forAttempt: 3) == nil)
    }

    @Test func incrementalPushDoesNotClearUnanchoredErrorOrJumpCoveredCursor() {
        let store = ChatStore(key: SessionKey(machineID: "m1", sessionID: "unanchored-" + UUID().uuidString))
        let failure = ItemsLoadErrorClassifier.classify(URLError(.timedOut))!
        store.recordItemsLoadError(failure)
        #expect(store.shouldShowItemsLoadError)
        #expect(!store.anchored)
        #expect(store.covered == 0)

        // A single incremental WS push while unanchored must neither clear pageError nor jump covered from 0.
        _ = store.apply([item(12)], span: ItemSpan(history: "h1", from: 11, to: 12), backlog: false, hasMore: nil)
        #expect(!store.anchored)
        #expect(store.pageErrorKind == .timeout)
        #expect(store.shouldShowItemsLoadError)
        #expect(store.covered == 0)

        // A capped mid-stream backlog (`backlog: true, moreAfter: true, from > 0`) must NOT prematurely anchor or clear pageError.
        _ = store.apply([item(13)], span: ItemSpan(history: "h1", from: 12, to: 13), backlog: true, hasMore: nil, moreAfter: true)
        #expect(!store.anchored)
        #expect(store.pageErrorKind == .timeout)
        #expect(store.shouldShowItemsLoadError)

        // Feed cards stay withheld when unanchored and empty.
        let emptyStore = ChatStore(key: SessionKey(machineID: "m1", sessionID: "empty-unanchored-" + UUID().uuidString))
        let held = ChatLines.feedWindow(assistant: true, viewingBranchHistory: false, loadedOnce: true,
                                        hasMore: false, reloadingHistory: false, items: emptyStore.items,
                                        anchored: emptyStore.anchored)
        #expect(held.holdUnanchored)
    }

    @Test func fallbackPageDoesNotAnchorClearErrorOrLockUpwardPaging() async throws {
        let store = ChatStore(key: SessionKey(machineID: "m1", sessionID: "fallback-" + UUID().uuidString))
        // Seed an earlier state with hasMore == true so we verify fallback never locks upward paging or writes disk cache.
        let folder = FileManager.default.temporaryDirectory.appending(path: "fallback-cache-" + UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }
        store.apply([item(5)], span: ItemSpan(history: "h1", from: nil, to: 5), backlog: true, hasMore: true)
        #expect(store.hasMore)

        // Unanchored fallback must not anchor, clear error, lock hasMore, or persist degraded items to disk cache.
        let fallbackKey = SessionKey(machineID: "m1", sessionID: "fallback-2-" + UUID().uuidString)
        let unanchored = ChatStore(key: fallbackKey, cacheFolder: folder)
        unanchored.recordItemsLoadError(ItemsLoadErrorClassifier.classify(URLError(.timedOut))!)
        unanchored.apply([item(10)], span: ItemSpan(history: "h1", from: nil, to: 10), backlog: true, hasMore: true, fallback: true)
        unanchored.flushCache()
        await CacheWrites.drain()
        #expect(!unanchored.anchored)
        #expect(unanchored.partial)
        #expect(unanchored.hasMore)
        #expect(unanchored.shouldShowItemsLoadError)
        #expect(ChatCache.load(fallbackKey, in: folder) == nil)

        // A subsequent degraded fallback saying has_more: false must NEVER overwrite hasMore down to false.
        unanchored.replace(with: [item(10)], hasMore: false, span: ItemSpan(history: "h1", from: nil, to: 10), fallback: true)
        #expect(!unanchored.anchored)
        #expect(unanchored.partial)
        #expect(unanchored.hasMore)
        #expect(unanchored.shouldShowItemsLoadError)

        // Authoritative non-fallback page anchors, clears error, and updates hasMore.
        unanchored.apply([item(10)], span: ItemSpan(history: "h1", from: nil, to: 10), backlog: true, hasMore: false, fallback: false)
        #expect(unanchored.anchored)
        #expect(!unanchored.partial)
        #expect(!unanchored.hasMore)
        #expect(!unanchored.shouldShowItemsLoadError)
        #expect(unanchored.pageErrorKind == nil)

        // Wire decoding of `fallback: true` on both HTTP response and WS items frame.
        let httpJSON = #"{"items":[],"has_more":false,"fallback":true}"#
        let httpResp = try JSON.decoder.decode(APIClient.ItemsResponse.self, from: Data(httpJSON.utf8))
        #expect(httpResp.fallback == true)

        let wsJSON = #"{"type":"items","machine_id":"m1","session_id":"s1","items":[],"backlog":true,"has_more":false,"fallback":true}"#
        guard case .items(_, _, true, false, _, false, _, true, false) = ServerEvent.decode(Data(wsJSON.utf8)) else {
            Issue.record("Expected ServerEvent.items with fallback == true")
            return
        }
    }

    @Test func boundedAutoRetryStopsAtThreeAttemptsAndSkipsNonRetryable404() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "items-retry-" + UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }

        // Retryable timeout: 1 initial + 3 automatic retries = 4 total requests.
        let hub = FakeHub()
        let key = SessionKey(machineID: "box", sessionID: "timeout-" + UUID().uuidString)
        let path = "/api/v1/sessions/box/\(key.sessionID)/items"
        hub.on("GET", path) { _ in throw URLError(.timedOut) }
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) })
        model.forgetRestoredForTests()
        model.apiForTests = hub.client
        model.itemsRetryDelaysForTests = [0.01, 0.01, 0.01]

        await model.loadInitial(key)
        for _ in 0..<60 where model.chat(key).autoRetryPending {
            try? await Task.sleep(for: .milliseconds(15))
        }
        try? await Task.sleep(for: .milliseconds(40))
        #expect(hub.sent("GET", path).count == 4)
        #expect(model.chat(key).pageErrorKind == .timeout)
        #expect(model.chat(key).shouldShowItemsLoadError)
        #expect(!model.chat(key).autoRetryPending)

        // Manual retry succeeds and clears banner.
        hub.on("GET", path, json: #"{"items":[{"id":"1#0","seq":1,"role":"assistant","kind":"text","text":"Recovered"}],"has_more":false,"history":"h1","to_seq":1}"#)
        model.retryLoadItems(key)
        for _ in 0..<60 where !model.chat(key).anchored {
            try? await Task.sleep(for: .milliseconds(15))
        }
        #expect(model.chat(key).anchored)
        #expect(!model.chat(key).shouldShowItemsLoadError)
        #expect(model.chat(key).items.count == 1)

        // Non-retryable 404: ZERO automatic retries (1 total request).
        let key404 = SessionKey(machineID: "box", sessionID: "notfound-" + UUID().uuidString)
        let path404 = "/api/v1/sessions/box/\(key404.sessionID)/items"
        hub.on("GET", path404) { _ in throw APIError(status: 404, message: "missing session") }
        await model.loadInitial(key404)
        try? await Task.sleep(for: .milliseconds(60))
        #expect(hub.sent("GET", path404).count == 1)
        #expect(model.chat(key404).pageErrorKind == .unavailable)
        #expect(!model.chat(key404).autoRetryPending)
        #expect(model.chat(key404).shouldShowItemsLoadError)
    }

    @Test func unsubscribeCancelsPendingAutoRetryAndWSDeadlineErrorSurfacesBanner() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "items-cancel-" + UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }

        let hub = FakeHub()
        let key = SessionKey(machineID: "box", sessionID: "cancel-" + UUID().uuidString)
        let path = "/api/v1/sessions/box/\(key.sessionID)/items"
        hub.on("GET", path) { _ in throw URLError(.timedOut) }

        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) })
        model.forgetRestoredForTests()
        model.apiForTests = hub.client
        model.itemsRetryDelaysForTests = [0.2, 0.2, 0.2]

        let owner = UUID()
        defer { model.unsubscribe(key, by: owner) }
        // With no socket, subscribing starts the one initial GET. Wait for its timeout to queue a retry.
        model.subscribe(key, by: owner)
        for _ in 0..<80 where !model.chat(key).autoRetryPending {
            try await Task.sleep(for: .milliseconds(15))
        }
        try #require(model.chat(key).autoRetryPending)
        #expect(hub.sent("GET", path).count == 1)

        // Unsubscribing (session switch) cancels the pending retry timer immediately.
        model.unsubscribe(key, by: owner)
        #expect(!model.chat(key).autoRetryPending)

        // Leaving another session before its subscription task runs cancels even the initial GET.
        let unopenedKey = SessionKey(machineID: "box", sessionID: "unopened-" + UUID().uuidString)
        let unopenedPath = "/api/v1/sessions/box/\(unopenedKey.sessionID)/items"
        hub.on("GET", unopenedPath) { _ in throw URLError(.timedOut) }
        model.subscribe(unopenedKey, by: owner)
        model.unsubscribe(unopenedKey, by: owner)

        try await Task.sleep(for: .milliseconds(300))
        #expect(hub.sent("GET", path).count == 1)
        #expect(hub.sent("GET", unopenedPath).isEmpty)

        // A WS timeout error on an unanchored session must surface the timeout banner instead of being dropped.
        let wsKey = SessionKey(machineID: "box", sessionID: "ws-timeout-" + UUID().uuidString)
        model.handle(.error(wsKey, "context deadline exceeded"), group: "")
        #expect(model.chat(wsKey).pageErrorKind == .timeout)
        #expect(model.chat(wsKey).shouldShowItemsLoadError)
    }

    @Test func fallbackAutoRetryConvergesAndClearsHandleForLaterWSRecovery() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "items-fallback-retry-" + UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }

        let hub = FakeHub()
        let key = SessionKey(machineID: "box", sessionID: "fb-retry-" + UUID().uuidString)
        let path = "/api/v1/sessions/box/\(key.sessionID)/items"
        var calls = 0
        hub.on("GET", path) { _ in
            calls += 1
            if calls == 1 { throw URLError(.timedOut) }
            return Data(#"{"items":[{"id":"1#0","seq":1,"role":"assistant","kind":"text","text":"Partial"}],"has_more":true,"history":"h1","to_seq":1,"fallback":true}"#.utf8)
        }

        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) })
        model.forgetRestoredForTests()
        model.apiForTests = hub.client
        model.itemsRetryDelaysForTests = [0.01, 0.01, 0.01]

        let owner = UUID()
        defer { model.unsubscribe(key, by: owner) }
        // Subscribing without a socket already starts the initial GET.
        model.subscribe(key, by: owner)
        let store = model.chat(key)
        for _ in 0..<80 where !store.partial || store.autoRetryPending {
            try await Task.sleep(for: .milliseconds(15))
        }
        try await Task.sleep(for: .milliseconds(40))
        // One initial timeout from subscribe plus three fallback retries exhausts the budget.
        #expect(calls == 4)
        #expect(!store.autoRetryPending)
        #expect(!store.anchored)
        #expect(store.partial)
        #expect(store.shouldShowItemsLoadError)

        // Task handle was cleaned up after budget exhaustion, so a subsequent WS error can trigger a fresh recovery cycle.
        hub.on("GET", path, json: #"{"items":[{"id":"1#0","seq":1,"role":"assistant","kind":"text","text":"Authoritative"}],"has_more":false,"history":"h1","to_seq":1}"#)
        model.handle(.error(key, "context deadline exceeded"), group: "")
        for _ in 0..<80 where !store.anchored {
            try await Task.sleep(for: .milliseconds(15))
        }
        #expect(hub.sent("GET", path).count == 5)
        #expect(store.anchored)
        #expect(!store.shouldShowItemsLoadError)
    }

    @Test func loadInitialRespectsStableCoveredAndSkipsAfterSeqOnZeroWatermarkOrFallback() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "items-load-watermark-" + UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }

        let hub = FakeHub()
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) })
        model.forgetRestoredForTests()
        model.apiForTests = hub.client

        // 1. Store with committed prefix (1..2) and live synthetic tail (3..4, committedToSeq=2):
        // loadInitial must anchor its incremental sync on stableCovered (after_seq=2), not inflated covered (4).
        let syntheticKey = SessionKey(machineID: "box", sessionID: "wm-partial-" + UUID().uuidString)
        let syntheticPath = "/api/v1/sessions/box/\(syntheticKey.sessionID)/items"
        let syntheticStore = model.chat(syntheticKey)
        defer {
            #if DEBUG && os(iOS)
            ProductionContinuityShadow.shared.close(syntheticStore)
            #endif
            syntheticStore.stopCaching()
        }
        _ = syntheticStore.apply([
            item(1, text: "Committed 1"),
            item(2, text: "Committed 2"),
            Item(id: "3@live#0", seq: 3, ts: Date(timeIntervalSince1970: 1_700_000_003),
                 role: "assistant", kind: .thinking, text: "Live 3",
                 toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil),
            Item(id: "4@live#0", seq: 4, ts: Date(timeIntervalSince1970: 1_700_000_004),
                 role: "assistant", kind: .text, text: "Live 4",
                 toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil),
        ], span: ItemSpan(history: "h1", from: 0, to: 4, committedToSeq: 2), backlog: false)
        #expect(syntheticStore.covered == 4 && syntheticStore.committedToSeq == 2 && syntheticStore.stableCovered == 2)
        hub.on("GET", syntheticPath, json: #"{"items":[{"id":"3@disk#0","seq":3,"role":"assistant","kind":"thinking","text":"Disk 3"},{"id":"4@disk#0","seq":4,"role":"assistant","kind":"text","text":"Disk 4"}],"more_after":false,"history":"h1","from_seq":2,"to_seq":4}"#)
        await model.loadInitial(syntheticKey)
        let syntheticReqs = hub.sent("GET", syntheticPath)
        #expect(syntheticReqs.count == 1)
        #expect(syntheticReqs.first?.query["after_seq"] == "2")
        #expect(syntheticStore.items.map(\.id) == ["1#0", "2#0", "3@disk#0", "4@disk#0"])
        #expect(syntheticStore.committedToSeq == nil && syntheticStore.anchored && syntheticStore.loadedOnce)

        // 2. Store with only uncommitted synthetic items (committedToSeq=0, covered=2):
        // stableCovered is 0, so loadInitial skips after_seq and fetches the authoritative latest page.
        let zeroKey = SessionKey(machineID: "box", sessionID: "wm-zero-" + UUID().uuidString)
        let zeroPath = "/api/v1/sessions/box/\(zeroKey.sessionID)/items"
        let zeroStore = model.chat(zeroKey)
        defer {
            #if DEBUG && os(iOS)
            ProductionContinuityShadow.shared.close(zeroStore)
            #endif
            zeroStore.stopCaching()
        }
        _ = zeroStore.apply([
            Item(id: "1@live#0", seq: 1, ts: Date(timeIntervalSince1970: 1_700_000_001),
                 role: "user", kind: .text, text: "Prompt",
                 toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil),
            Item(id: "2@live#0", seq: 2, ts: Date(timeIntervalSince1970: 1_700_000_002),
                 role: "assistant", kind: .text, text: "Draft",
                 toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil),
        ], span: ItemSpan(history: "h1", from: 0, to: 2, committedToSeq: 0), backlog: false)
        #expect(zeroStore.covered == 2 && zeroStore.committedToSeq == 0 && zeroStore.stableCovered == 0)
        hub.on("GET", zeroPath, json: #"{"items":[{"id":"1@disk#0","seq":1,"role":"user","kind":"text","text":"Prompt"},{"id":"2@disk#0","seq":2,"role":"assistant","kind":"text","text":"Final"}],"has_more":false,"history":"h1","to_seq":2}"#)
        await model.loadInitial(zeroKey)
        let zeroReqs = hub.sent("GET", zeroPath)
        #expect(zeroReqs.count == 1)
        #expect(zeroReqs.first?.query["after_seq"] == nil)
        #expect(zeroStore.items.map(\.id) == ["1@disk#0", "2@disk#0"])
        #expect(zeroStore.committedToSeq == nil && zeroStore.anchored && zeroStore.loadedOnce)

        // 3. Store holding degraded fallback rows skips after_seq and replaces whole from latest page.
        let fallbackKey = SessionKey(machineID: "box", sessionID: "wm-fallback-" + UUID().uuidString)
        let fallbackPath = "/api/v1/sessions/box/\(fallbackKey.sessionID)/items"
        let fallbackStore = model.chat(fallbackKey)
        defer {
            #if DEBUG && os(iOS)
            ProductionContinuityShadow.shared.close(fallbackStore)
            #endif
            fallbackStore.stopCaching()
        }
        fallbackStore.replace(with: [
            Item(id: "1#fb", seq: 1, ts: Date(timeIntervalSince1970: 1_700_000_001),
                 role: "assistant", kind: .text, text: "Degraded",
                 toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil),
        ], hasMore: true, span: ItemSpan(history: "h1", from: nil, to: 1), fallback: true)
        #expect(fallbackStore.hasFallbackItems && fallbackStore.partial)
        hub.on("GET", fallbackPath, json: #"{"items":[{"id":"1#0","seq":1,"role":"assistant","kind":"text","text":"Healthy"}],"has_more":false,"history":"h1","to_seq":1}"#)
        await model.loadInitial(fallbackKey)
        let fallbackReqs = hub.sent("GET", fallbackPath)
        #expect(fallbackReqs.count == 1)
        #expect(fallbackReqs.first?.query["after_seq"] == nil)
        #expect(fallbackStore.items.map(\.id) == ["1#0"])
        #expect(!fallbackStore.hasFallbackItems && !fallbackStore.partial && fallbackStore.anchored)
    }
}
