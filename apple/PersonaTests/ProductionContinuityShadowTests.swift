import Foundation
import Testing
@testable import Persona

@MainActor
struct ProductionContinuityShadowTests {
    init() { ProductionContinuityShadow.shared.installForTests() }

    private func item(_ seq: Int, kind: ItemKind = .text) -> Item {
        Item(id: "\(seq)#0", seq: seq, ts: nil, role: "assistant", kind: kind, text: "Synthetic shadow fixture",
             toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
    }

    private func fold(_ seq: Int, through: Int) -> Item {
        var item = item(seq, kind: .fold)
        item.id = "fold:\(seq)#0"
        item.fold = Fold(items: through - seq + 1, tools: through - seq + 1, thoughts: 0, until: nil,
                         throughSeq: through, throughID: "\(through)#0")
        return item
    }

    @Test func productionInputsComparePatchesAndState() async throws {
        let shadow = ProductionContinuityShadow.shared
        let store = ChatStore(key: SessionKey(machineID: "fixture", sessionID: "production-shadow"))
        let first = [item(1), fold(2, through: 3)]
        _ = store.apply(.batch(.latest, items: first, span: ItemSpan(history: "h", to: 2), backlog: true, hasMore: true))
        _ = store.apply(.event(.openFold, fold: first[1]))
        _ = store.apply(.range([item(2, kind: .toolUse), item(3, kind: .toolResult)], fold: first[1], more: false))
        shadow.loadOlder(store)
        _ = store.apply(.batch(.older, items: [item(0)], span: ItemSpan(), hasMore: false))
        _ = store.apply(.batch(.pushed, items: [item(4)], span: ItemSpan(history: "h", from: 2, to: 4)))
        let result = try await shadow.compare(store)
        #expect(result.compared >= 5)
        #expect(result.mismatches == 0)
        shadow.close(store)
    }

    @Test func restoredCacheAndIndependentFoldsKeepTheirOrder() async throws {
        let shadow = ProductionContinuityShadow.shared
        let key = SessionKey(machineID: "fixture", sessionID: "shadow-cache")
        let folder = FileManager.default.temporaryDirectory.appending(path: "shadow-cache-\(UUID())", directoryHint: .isDirectory)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: folder) }
        ChatCache.save(key, items: [item(1), fold(2, through: 3), fold(5, through: 6)], hasMore: true,
                       history: "h", covered: 3, in: folder)
        let store = ChatStore(key: key, cacheFolder: folder)
        let folds = store.items.filter { $0.kind == .fold }
        _ = store.apply(.batch(.latest, items: store.items, span: ItemSpan(history: "h", to: 3), backlog: true, hasMore: true))
        _ = store.apply(.event(.openFold, fold: folds[0]))
        _ = store.apply(.event(.openFold, fold: folds[1]))
        _ = store.apply(.range([item(5, kind: .toolUse), item(6, kind: .toolResult)], fold: folds[1], more: false))
        _ = store.apply(.range([item(2, kind: .toolUse), item(3, kind: .toolResult)], fold: folds[0], more: false))
        let result = try await shadow.compare(store)
        #expect(result.compared >= 3)
        #expect(result.mismatches == 0)
        shadow.close(store)
    }

    @Test func sameInputTwiceDoesNotLosePatchState() async throws {
        let shadow = ProductionContinuityShadow.shared
        let store = ChatStore(key: SessionKey(machineID: "fixture", sessionID: "same-input"))
        let input = NativeContinuityInput.batch(.latest, items: [item(1)], span: ItemSpan(history: "h", to: 1), backlog: true, hasMore: false)
        _ = store.apply(input)
        _ = store.apply(input)
        let result = try await shadow.compare(store)
        #expect(result.mismatches == 0)
        shadow.close(store)
    }

    @Test func diagnosticsHaveOnlyDomainRuleAndShape() async throws {
        ProductionContinuityShadow.shared.installForTests()
        let reports = MutexBox<[ProductionContinuityShadow.Report]>([])
        let shadow = ProductionContinuityShadow { report in reports.withLock { $0.append(report) } }
        let store = ChatStore(key: SessionKey(machineID: "fixture", sessionID: "private-identifiers"))
        var secret = item(1)
        secret.text = "synthetic-message-content-that-must-not-be-reported"
        secret.id = "synthetic-item-identifier"
        _ = store.apply(.batch(.latest, items: [secret], span: ItemSpan(history: "h", to: 1), backlog: true, hasMore: false))
        store.setContinuityShadowEnabledForFixtureReplay(false)
        // A native result that deliberately disagrees proves the mismatch reporter rather than a silent comparison.
        var wrong = store.nativeResult()
        wrong = NativeContinuityResult(items: [], covered: 999, history: "synthetic-history", hasMore: true, loadedOnce: false)
        shadow.accept(.batch(.pushed, items: [item(2)], span: ItemSpan(history: "h", from: 1, to: 2)),
                      into: store, snapshot: store.nativeSnapshot(), native: wrong, gap: nil)
        _ = try await shadow.compare(store)
        let data = try JSONEncoder().encode(reports.withLock { $0 })
        let text = try #require(String(data: data, encoding: .utf8))
        for forbidden in [secret.text ?? "", secret.id, "synthetic-history", "private-identifiers", "999"] {
            #expect(!text.contains(forbidden))
        }
        #expect(reports.withLock { $0.allSatisfy { $0.domain == "continuity" && !$0.rule.isEmpty && $0.inputShape.contains("kind=pushed") } })
        ProductionContinuityShadow.shared.close(store)
    }

    @Test func directOlderResponseDoesNotInventASchedulingRequest() async throws {
        let shadow = ProductionContinuityShadow.shared
        let store = ChatStore(key: SessionKey(machineID: "fixture", sessionID: "direct-older"))
        _ = store.apply(.batch(.latest, items: [item(2)], span: ItemSpan(history: "h", to: 2), backlog: true, hasMore: true))
        // ChatView.jumpToInput calls prepend directly; there is no AppModel.loadOlder scheduling event.
        store.prepend([item(1)], hasMore: false)
        let result = try await shadow.compare(store)
        #expect(result.compared == 2)
        #expect(result.mismatches == 0)
        shadow.close(store)
    }

    @Test func pushWhileFillResponseIsOutstandingKeepsItsEvidence() async throws {
        let shadow = ProductionContinuityShadow.shared
        let store = ChatStore(key: SessionKey(machineID: "fixture", sessionID: "outstanding-fill"))
        _ = store.apply(.batch(.latest, items: [item(1)], span: ItemSpan(history: "h", to: 1), backlog: true))
        _ = store.apply(.batch(.pushed, items: [item(3)], span: ItemSpan(history: "h", from: 2, to: 3)))
        // Another push while the first fetchAfter response is held must reuse, not expire, the in-flight request.
        _ = store.apply(.batch(.pushed, items: [item(4)], span: ItemSpan(history: "h", from: 3, to: 4)))
        let result = try await shadow.compare(store)
        #expect(result.compared == 3)
        #expect(result.mismatches == 0)
        shadow.close(store)
    }

    @Test func completedFillThenGapUsesItsOwnAfterRequest() async throws {
        ProductionContinuityShadow.shared.installForTests()
        let reports = MutexBox<[ProductionContinuityShadow.Report]>([])
        let shadow = ProductionContinuityShadow { report in reports.withLock { $0.append(report) } }
        let store = ChatStore(key: SessionKey(machineID: "fixture", sessionID: "completed-fill"))
        store.setContinuityShadowEnabledForFixtureReplay(false)
        func mirror(_ input: NativeContinuityInput) {
            let before = store.nativeSnapshot()
            let gap = store.applyNativeOnly(input)
            shadow.accept(input, into: store, snapshot: before, native: store.nativeResult(), gap: gap)
        }
        mirror(.batch(.latest, items: [item(1)], span: ItemSpan(history: "h", to: 1), backlog: true, hasMore: false))
        mirror(.batch(.pushed, items: [item(3)], span: ItemSpan(history: "h", from: 1, to: 3)))
        mirror(.batch(.after, items: [item(2), item(3)], span: ItemSpan(history: "h", from: 0, to: 3)))
        // The completed catch-up clears filling; this skipped sequence must request another page, not reuse an old one.
        let pushed = NativeContinuityInput.batch(.pushed, items: [item(5)], span: ItemSpan(history: "h", from: 5, to: 5))
        let before = store.nativeSnapshot()
        let gap = store.applyNativeOnly(pushed)
        #expect(gap == .fill)
        shadow.accept(pushed, into: store, snapshot: before, native: store.nativeResult(), gap: gap)
        let result = try await shadow.compare(store)
        #expect(result.compared == 4)
        #expect(reports.withLock { $0.allSatisfy { $0.domain == "continuity" && $0.rule != "missing-request" } })
        #expect(result.mismatches == 0)
        ProductionContinuityShadow.shared.close(store)
    }

    @Test func independentFoldCompletionDoesNotEraseAnotherOutstandingFold() async throws {
        ProductionContinuityShadow.shared.installForTests()
        let shadow = ProductionContinuityShadow.shared
        let store = ChatStore(key: SessionKey(machineID: "fixture", sessionID: "independent-fold-state"))
        let first = fold(2, through: 3), second = fold(5, through: 6), third = fold(8, through: 9)
        _ = store.apply(.batch(.latest, items: [first, second, third], span: ItemSpan(), backlog: true))
        _ = store.apply(.event(.openFold, fold: first))
        _ = store.apply(.event(.openFold, fold: second))
        _ = store.apply(.event(.openFold, fold: third))
        // A delayed completion for one fold must not clear the other outstanding fold's scheduling evidence.
        _ = store.apply(.range([item(2, kind: .toolUse), item(3, kind: .toolResult)], fold: first, more: false))
        _ = store.apply(.range([item(5, kind: .toolUse), item(6, kind: .toolResult)], fold: second, more: false))
        _ = store.apply(.range([item(8, kind: .toolUse), item(9, kind: .toolResult)], fold: third, more: false))
        let result = try await shadow.compare(store)
        #expect(result.compared == 7)
        #expect(result.mismatches == 0)
        shadow.close(store)
    }

    @Test func completedPrefetchThenNewGapUsesItsOwnAfterRequest() async throws {
        let shadow = ProductionContinuityShadow.shared
        let store = ChatStore(key: SessionKey(machineID: "fixture", sessionID: "prefetch-fill"))
        _ = store.apply(.batch(.pushed, items: [item(3)], span: ItemSpan(history: "h", from: 1, to: 3)))
        // A prefetch can complete the core fill. It does not imply another native request after this synchronous call.
        _ = store.apply(.batch(.after, items: [item(2), item(3)], span: ItemSpan(history: "h", from: 0, to: 3)))
        let pushed = NativeContinuityInput.batch(.pushed, items: [item(5)], span: ItemSpan(history: "h", from: 5, to: 5))
        #expect(store.apply(pushed) == .fill)
        let result = try await shadow.compare(store)
        #expect(result.compared == 3)
        #expect(result.mismatches == 0)
        shadow.close(store)
    }

    @Test func failureAfterAReceivedPageClearsTheOutstandingCoreRequest() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "shadow-fill-failure-\(UUID())", directoryHint: .isDirectory)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: folder) }
        let model = AppModel(stateFolder: folder)
        model.linksUpForTests = false
        model.connectOnly(.demo)
        let key = SessionKey(machineID: "fixture", sessionID: "fill-failure-after-page")
        let store = model.chat(key)
        _ = store.apply(.batch(.latest, items: [item(1)], span: ItemSpan(history: "h", from: 0, to: 1), backlog: true))
        _ = store.apply(.batch(.pushed, items: [item(3)], span: ItemSpan(history: "h", from: 2, to: 3)))
        let responses = ContinuityFillResponses()
        var client = APIClient(config: ServerConfig(url: URL(string: "https://fake.invalid")!, token: "test-only"))
        client.transport = { [weak store] request in
            await responses.setNextPage(store?.covered ?? 0)
            return try await responses.answer(request)
        }
        model.apiForTests = client
        let allowed = MutexBox(true)
        let first = Task { await model.fill(key, shouldApply: { allowed.withLock { $0 } }) }
        try await responses.waitForRequests(1)
        allowed.withLock { $0 = false }
        try await responses.release(after: 1, items: [item(2)], from: 1, to: 2, moreAfter: true)
        await first.value
        // A later fence cancellation must clear the core request even though its first response arrived.
        _ = store.apply(.batch(.pushed, items: [item(5)], span: ItemSpan(history: "h", from: 5, to: 5)))
        let result = try await ProductionContinuityShadow.shared.compare(store)
        #expect(result.compared == 4)
        #expect(result.mismatches == 0)
        ProductionContinuityShadow.shared.close(store)
    }

    @Test func prefetchAcrossAnOccupiedNativeFillGateKeepsActualRequestEvidence() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "shadow-fill-gate-\(UUID())", directoryHint: .isDirectory)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: folder) }
        let model = AppModel(stateFolder: folder)
        model.linksUpForTests = false
        model.connectOnly(.demo)
        let key = SessionKey(machineID: "fixture", sessionID: "occupied-fill-gate")
        let store = model.chat(key)
        _ = store.apply(.batch(.latest, items: [item(1)], span: ItemSpan(history: "h", from: 0, to: 1), backlog: true))
        _ = store.apply(.batch(.pushed, items: [item(3)], span: ItemSpan(history: "h", from: 2, to: 3)))
        let responses = ContinuityFillResponses()
        var client = APIClient(config: ServerConfig(url: URL(string: "https://fake.invalid")!, token: "test-only"))
        client.transport = { [weak store] request in
            await responses.setNextPage(store?.covered ?? 0)
            return try await responses.answer(request)
        }
        model.apiForTests = client

        let first = Task { await model.fill(key) }
        try await responses.waitForRequests(1)
        // An independent HTTP prefetch completes the gap while the first native request remains outstanding.
        #expect(model.applyPrefetch(store, items: [item(2), item(3)], span: ItemSpan(history: "h", from: 1, to: 3), moreAfter: false) == .none)
        await model.fill(key) // The existing native fill owns this gate; there is no second transport request.
        #expect(await responses.count == 1)
        try await responses.release(after: 1, items: [item(2)], from: 1, to: 2)
        await first.value
        // Once the prefetch and the native fill have finished, this new gap needs its own core request.
        _ = store.apply(.batch(.pushed, items: [item(5)], span: ItemSpan(history: "h", from: 5, to: 5)))
        let result = try await ProductionContinuityShadow.shared.compare(store)
        #expect(store.items.map(\.seq) == [1, 2, 3, 5])
        #expect(result.compared == 6)
        #expect(result.mismatches == 0)
        ProductionContinuityShadow.shared.close(store)
    }

    @Test func lateInputForAClosedStoreCannotRecreateItsShadow() async throws {
        let shadow = ProductionContinuityShadow()
        shadow.installForTests()
        var store: ChatStore? = ChatStore(key: SessionKey(machineID: "fixture", sessionID: "retired-shadow"))
        _ = store?.apply(.batch(.latest, items: [item(1)], span: ItemSpan(history: "h", to: 1), backlog: true))
        if let store {
            shadow.accept(.event(.loadOlder), into: store, snapshot: store.nativeSnapshot(), native: store.nativeResult(), gap: nil)
            shadow.close(store)
        }
        let input = NativeContinuityInput.batch(.pushed, items: [item(3)], span: ItemSpan(history: "h", from: 2, to: 3))
        if let store {
            shadow.accept(input, into: store, snapshot: store.nativeSnapshot(), native: store.nativeResult(), gap: .fill)
        }
        weak var retired = store
        store = nil
        shadow.waitForTests()
        #expect(retired == nil)
        #expect(shadow.debugStateForTests.chats == 0, "unexpected lifecycle state: \(shadow.debugStateForTests)")
    }

    @Test func disabledShadowDoesNotCreateAClientForDirectSchedulingInputs() {
        let shadow = ProductionContinuityShadow()
        let store = ChatStore(key: SessionKey(machineID: "fixture", sessionID: "disabled-shadow"))
        shadow.install(enabled: false)
        _ = store.apply(.batch(.latest, items: [item(1)], span: ItemSpan(history: "h", to: 1), backlog: true, hasMore: true))
        shadow.loadOlder(store)
        shadow.failed(.fillFailed, in: store)
        #expect(shadow.coreClientForTests == nil)
    }

    @Test func diagnosticShapeCacheIsBounded() {
        let shadow = ProductionContinuityShadow()
        for count in 0..<600 {
            shadow.recordReportForTests(rule: "test-shape", shape: "items=\(count)")
        }
        #expect(shadow.reportShapeCountForTests <= 256)
    }

    @Test func shapeCountsAndPresenceFlagsNeverCarrySequences() {
        let input = NativeContinuityInput.batch(.pushed, items: [item(982451653)],
            span: ItemSpan(history: "private-history", from: 1234567, to: 9876543, committedToSeq: 456789), backlog: true, hasMore: nil, moreAfter: true)
        let shape = ProductionContinuityShadow.shape(input)
        #expect(shape.contains("kind=pushed"))
        #expect(shape.contains("items=1"))
        #expect(shape.contains("history=set"))
        #expect(shape.contains("committed=set"))
        #expect(!shape.contains("private-history"))
        #expect(!shape.contains("1234567"))
        #expect(!shape.contains("456789"))
        #expect(!shape.contains("982451653"))
    }

    @Test func lightweightTipResetMatchesNativeAndCoreShadowWithoutMismatches() async throws {
        let shadow = ProductionContinuityShadow.shared
        let store = ChatStore(key: SessionKey(machineID: "fixture", sessionID: "tip-reset-shadow-\(UUID())"))
        let initial = [item(4900), item(5000)]
        #expect(store.apply(.batch(.latest, items: initial, span: ItemSpan(history: "v1", to: 5000), backlog: true, hasMore: true)) == ChatStore.Gap.none)
        #expect(store.apply(.batch(.pushed, items: [], span: ItemSpan(history: "v2", from: 5000, to: 5000))) == ChatStore.Gap.reload)
        #expect(store.apply(.batch(.pushed, items: [], span: ItemSpan(history: "v2", from: 5000, to: 5000))) == ChatStore.Gap.none)
        _ = store.apply(.batch(.reloaded, items: [item(4900), item(5001)], span: ItemSpan(history: "v2", to: 5001), hasMore: true))
        let result = try await shadow.compare(store)
        #expect(result.compared == 4)
        #expect(result.mismatches == 0)
        shadow.close(store)
    }

    @Test func committedToSeqRereadAndShrinkMatchCoreShadowWithoutMismatches() async throws {
        let shadow = ProductionContinuityShadow.shared
        let store = ChatStore(key: SessionKey(machineID: "fixture", sessionID: "committed-shadow-\(UUID())"))
        func user(_ id: String, seq: Int) -> Item {
            var it = Item(id: id, seq: seq, ts: nil, role: "user", kind: .text, text: "question",
                          toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
            it.clientMsgID = "m-1"
            return it
        }
        func step(_ id: String, seq: Int, kind: ItemKind = .thinking, text: String) -> Item {
            Item(id: id, seq: seq, ts: nil, role: "assistant", kind: kind, text: text,
                 toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
        }

        // Latest page with synthetic projection watermark committedToSeq=40, to=42.
        #expect(store.apply(.batch(.latest, items: [
            step("40#0", seq: 40, kind: .text, text: "previous"),
            user("41@live#0", seq: 41),
            step("42@live#0", seq: 42, text: "live step"),
        ], span: ItemSpan(history: "h1", to: 42, committedToSeq: 40), backlog: true, hasMore: false)) == ChatStore.Gap.none)

        // Push above the watermark preserves committedToSeq.
        #expect(store.apply(.batch(.pushed, items: [
            step("43@live#0", seq: 43, text: "next live"),
        ], span: ItemSpan(history: "h1", from: 42, to: 43))) == ChatStore.Gap.none)

        // Capped two-page re-read replaces same-seq/new-id user message and settles the watermark at tip.
        #expect(store.apply(.batch(.after, items: [
            user("41@disk#0", seq: 41),
        ], span: ItemSpan(history: "h1", from: 40, to: 41), moreAfter: true)) == ChatStore.Gap.fill)
        #expect(store.apply(.batch(.after, items: [
            step("42@disk#0", seq: 42, text: "persisted step"),
            step("43@disk#0", seq: 43, kind: .text, text: "persisted answer"),
        ], span: ItemSpan(history: "h1", from: 41, to: 43), moreAfter: false)) == ChatStore.Gap.none)

        // Re-enter a synthetic watermark, then trigger shrink reload and authoritative replacement with a non-nil watermark.
        #expect(store.apply(.batch(.latest, items: [
            step("43@disk#0", seq: 43, kind: .text, text: "persisted answer"),
            step("44@live#0", seq: 44, text: "ephemeral 1"),
            step("45@live#0", seq: 45, text: "ephemeral 2"),
        ], span: ItemSpan(history: "h1", to: 45, committedToSeq: 43), backlog: true, hasMore: false)) == ChatStore.Gap.none)
        #expect(store.apply(.batch(.pushed, items: [
            step("44@disk#0", seq: 44, kind: .text, text: "short final"),
        ], span: ItemSpan(history: "h1", from: 43, to: 44), moreAfter: false)) == ChatStore.Gap.reload)
        _ = store.apply(.batch(.reloaded, items: [
            step("43@disk#0", seq: 43, kind: .text, text: "persisted answer"),
            step("44@disk#0", seq: 44, kind: .text, text: "short final"),
            step("45@live#0", seq: 45, text: "new live projection"),
        ], span: ItemSpan(history: "h1", to: 45, committedToSeq: 44), hasMore: false))
        _ = store.apply(.event(.reconnected))
        shadow.recordSubscribeCursor(44, for: store)

        // Production WS backlog with `from == nil` and `committed_to_seq == 0` routed as `.latest` cleans superseded
        // live projections in both native ChatStore and Rust shadow without mismatch.
        let zeroStore = ChatStore(key: SessionKey(machineID: "fixture", sessionID: "committed-zero-shadow-\(UUID())"))
        #expect(zeroStore.apply(.batch(.latest, items: [
            user("1@live#0", seq: 1),
            step("2@live#0", seq: 2, text: "live step"),
        ], span: ItemSpan(history: "h1", to: 2, committedToSeq: 0), backlog: true, hasMore: false)) == ChatStore.Gap.none)
        _ = zeroStore.apply(.event(.reconnected))
        shadow.recordSubscribeCursor(nil, for: zeroStore)
        #expect(zeroStore.apply(.batch(.latest, items: [
            user("1@disk#0", seq: 1),
            step("2@disk#0", seq: 2, kind: .text, text: "persisted"),
        ], span: ItemSpan(history: "h1", to: 2), backlog: true, hasMore: false)) == ChatStore.Gap.none)

        let result = try await shadow.compare(store)
        #expect(result.compared == 8)
        #expect(result.mismatches == 0)
        #expect(store.items.map(\.id) == ["43@disk#0", "44@disk#0", "45@live#0"])
        #expect(store.covered == 45)
        #expect(store.committedToSeq == 44)
        shadow.close(store)

        let zeroResult = try await shadow.compare(zeroStore)
        #expect(zeroResult.compared == 3)
        #expect(zeroResult.mismatches == 0)
        #expect(zeroStore.items.map(\.id) == ["1@disk#0", "2@disk#0"])
        #expect(zeroStore.committedToSeq == nil && zeroStore.covered == 2)
        shadow.close(zeroStore)
    }

    @Test func shadowStartingAfterSyntheticProjectionSeedsWatermarkAndDetectsCursorDivergence() async throws {
        // 1. A shadow attached after a live synthetic projection is already displayed seeds committedToSeq from the
        // initial snapshot so actual outgoing subscribe (`since_seq=40`) and gap fill (`after_seq=40`) cursors match
        // Rust's emitted effects with zero mismatches.
        let healthyReports = MutexBox<[ProductionContinuityShadow.Report]>([])
        let healthyShadow = ProductionContinuityShadow { report in healthyReports.withLock { $0.append(report) } }
        let store = ChatStore(key: SessionKey(machineID: "fixture", sessionID: "late-shadow-\(UUID())"))
        store.setContinuityShadowEnabledForFixtureReplay(false)
        _ = store.applyNativeOnly(.batch(.latest, items: [
            item(40),
            item(41),
            item(42),
        ], span: ItemSpan(history: "h1", to: 42, committedToSeq: 40), backlog: true, hasMore: false))
        let initialSnapshot = store.nativeSnapshot()
        #expect(initialSnapshot.committedToSeq == 40)

        healthyShadow.accept(.event(.reconnected), into: store, snapshot: initialSnapshot,
                             native: store.nativeResult(), gap: nil)
        healthyShadow.recordSubscribeCursor(40, for: store)
        let gapped = NativeContinuityInput.batch(.pushed, items: [item(45)], span: ItemSpan(history: "h1", from: 44, to: 45))
        let gap = store.applyNativeOnly(gapped)
        #expect(gap == .fill)
        healthyShadow.accept(gapped, into: store, snapshot: initialSnapshot, native: store.nativeResult(), gap: gap)
        healthyShadow.recordAfterCursor(40, for: store)
        let healthyResult = try await healthyShadow.compare(store)
        #expect(healthyResult.compared == 2)
        #expect(healthyResult.mismatches == 0)
        #expect(healthyReports.withLock { $0 }.isEmpty)
        healthyShadow.close(store)

        // 2. Sending inflated outgoing cursors (42 instead of 40) while native state is otherwise identical must
        // trigger both subscribe-cursor and after-cursor diagnostics without leaking sequence numbers.
        let mismatchReports = MutexBox<[ProductionContinuityShadow.Report]>([])
        let mismatchShadow = ProductionContinuityShadow { report in mismatchReports.withLock { $0.append(report) } }
        let divergedStore = ChatStore(key: SessionKey(machineID: "fixture", sessionID: "cursor-divergence-\(UUID())"))
        divergedStore.setContinuityShadowEnabledForFixtureReplay(false)
        _ = divergedStore.applyNativeOnly(.batch(.latest, items: [
            item(40),
            item(41),
            item(42),
        ], span: ItemSpan(history: "h1", to: 42, committedToSeq: 40), backlog: true, hasMore: false))
        let seedSnapshot = divergedStore.nativeSnapshot()
        mismatchShadow.accept(.event(.reconnected), into: divergedStore, snapshot: seedSnapshot,
                              native: divergedStore.nativeResult(), gap: nil)
        mismatchShadow.recordSubscribeCursor(42, for: divergedStore)
        let gapPush = NativeContinuityInput.batch(.pushed, items: [item(45)], span: ItemSpan(history: "h1", from: 44, to: 45))
        let pushGap = divergedStore.applyNativeOnly(gapPush)
        #expect(pushGap == .fill)
        mismatchShadow.accept(gapPush, into: divergedStore, snapshot: seedSnapshot,
                              native: divergedStore.nativeResult(), gap: pushGap)
        mismatchShadow.recordAfterCursor(42, for: divergedStore)
        let mismatchResult = try await mismatchShadow.compare(divergedStore)
        #expect(mismatchResult.mismatches == 2)
        let recorded = mismatchReports.withLock { $0 }
        #expect(recorded.contains { $0.rule == "subscribe-cursor" })
        #expect(recorded.contains { $0.rule == "after-cursor" })
        let encoded = try String(decoding: JSONEncoder().encode(recorded), as: UTF8.self)
        #expect(!encoded.contains("40") && !encoded.contains("42"))
        mismatchShadow.close(divergedStore)
    }
}

private actor ContinuityFillResponses {
    enum Failure: Error { case timeout, wrongRequest }
    private var pending: [(after: Int, resume: CheckedContinuation<Data, Error>)] = []
    private var requests = 0
    var nextPage = 0
    var count: Int { pending.count }
    func setNextPage(_ value: Int) { nextPage = value }

    func answer(_ request: LocalRequest) async throws -> Data {
        guard request.path.hasSuffix("/items"), let value = request.query["after_seq"], let after = Int(value) else {
            throw Failure.wrongRequest
        }
        requests += 1
        if requests > 2 {
            return try JSONSerialization.data(withJSONObject: [
                "items": [], "history": "h", "from_seq": nextPage, "to_seq": nextPage, "more_after": false,
            ])
        }
        return try await withTaskCancellationHandler {
            try await withCheckedThrowingContinuation { resume in pending.append((after, resume)) }
        } onCancel: {
            Task { await cancelAll() }
        }
    }

    func waitForRequests(_ expected: Int) async throws {
        for _ in 0..<200 {
            if requests >= expected { return }
            try await Task.sleep(for: .milliseconds(10))
        }
        await cancelAll()
        throw Failure.timeout
    }

    func release(after: Int, items: [Item], from: Int, to: Int, moreAfter: Bool = false) throws {
        guard let index = pending.firstIndex(where: { $0.after == after }) else { throw Failure.wrongRequest }
        let pending = pending.remove(at: index)
        let encoded = try items.map { try JSONSerialization.jsonObject(with: JSONEncoder().encode($0)) }
        pending.resume.resume(returning: try JSONSerialization.data(withJSONObject: [
            "items": encoded, "history": "h", "from_seq": from, "to_seq": to, "more_after": moreAfter,
        ]))
    }

    private func cancelAll() {
        for request in pending { request.resume.resume(throwing: Failure.timeout) }
        pending.removeAll()
    }
}

private final class MutexBox<Value>: @unchecked Sendable {
    private let lock = NSLock()
    private var value: Value
    init(_ value: Value) { self.value = value }
    func withLock<T>(_ body: (inout Value) -> T) -> T { lock.withLock { body(&value) } }
}
