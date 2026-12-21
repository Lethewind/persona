import Foundation
import PersonaWire
import Testing
@testable import Persona

@MainActor
struct DirectionClearTests {
    private let key = SessionKey(machineID: "computer", sessionID: "direction")
    private let segments = "/api/v1/assistant/conversations/direction/segments"
    private let clear = "/api/v1/assistant/conversations/direction/clear"
    private let items = "/api/v1/sessions/computer/direction/items"
    private let feed = "/api/v1/assistant/conversations/direction/feed"
    private let features: Set<String> = [DirectionClearAction.feature]
    private let now = Date(timeIntervalSince1970: 1_800_000_000)
    private let floorAt = "2027-01-15T08:00:00Z"

    private func prepare(_ hub: FakeHub) async -> DirectionClearAction {
        hub.on("GET", segments, json: #"{"enabled":true,"epoch":7,"direction_clear":true}"#)
        let action = DirectionClearAction()
        await action.refresh(key: key, api: hub.client, features: features, isLeader: true)
        return action
    }

    private func run(_ action: DirectionClearAction, _ hub: FakeHub, accepted: (DirectionClearReceipt) async -> Void = { _ in },
                     refreshed: () async -> Void = {}) async {
        await action.run(key: key, api: hub.client, features: features, isLeader: true,
                         now: { now }, sleep: {}, accepted: accepted, refreshConversation: refreshed)
    }

    private func refusal(_ code: String, state: String = "null", token: String = "") throws -> APIError {
        let details = #"{"code":"\#(code)","message":"Fixture refusal","state":\#(state),"confirmation_token":"\#(token)"}"#
        return APIError(status: 409, message: "Fixture refusal", details: try JSON.decoder.decode(JSONValue.self, from: Data(details.utf8)))
    }

    private func confirmation() throws -> APIError {
        try refusal("segment_confirmation_required", state: #"{"status":"working","turn_id":"turn-original","expires_at":"2027-01-15T08:02:00Z"}"#,
                    token: "proof")
    }

    @Test func needsBothAnnouncementsAndThePinnedLead() async {
        let hub = FakeHub()
        let action = DirectionClearAction()
        await action.refresh(key: key, api: hub.client, features: [], isLeader: true)
        action.start()
        await run(action, hub)
        await action.refresh(key: key, api: hub.client, features: features, isLeader: false)
        #expect(hub.sent("GET", segments).isEmpty)
        hub.on("GET", segments, json: #"{"enabled":true,"epoch":7}"#)
        await action.refresh(key: key, api: hub.client, features: features, isLeader: true)
        #expect(!action.offered)
        action.start()
        await run(action, hub)
        #expect(hub.sent("POST", clear).isEmpty)
        let eligible = await prepare(hub)
        #expect(eligible.offered)
        #expect(hub.sent("GET", segments).last?.query["machine_id"] == key.machineID)
    }

    @Test func confirmsOnlyTheObservedTurnAndPollsWithTheSameRequest() async throws {
        let hub = FakeHub()
        let action = await prepare(hub)
        var sends = 0
        hub.on("POST", clear) { req in
            sends += 1
            let body = try JSON.decoder.decode(JSONValue.self, from: #require(req.body))
            let operation = try #require(body["operation_id"]?.string)
            if sends == 1 { throw try confirmation() }
            let phase = sends == 2 ? "preparing" : "accepted"
            return Data(#"{"operation_id":"\#(operation)","epoch":8,"phase":"\#(phase)","history":"new","clear_floor_seq":41,"clear_floor_at":"\#(floorAt)"}"#.utf8)
        }
        action.start()
        await run(action, hub)
        let shown = try #require(action.confirmation)
        #expect(shown.turnID == "turn-original")
        #expect(hub.sent("POST", clear).count == 1)
        action.confirm(shown, now: now)
        var accepted: DirectionClearReceipt?
        await run(action, hub, accepted: { accepted = $0 })
        #expect(accepted?.history == "new")
        #expect(accepted?.clearFloorSeq == 41)
        let bodies = try hub.sent("POST", clear).map { try JSON.decoder.decode(JSONValue.self, from: #require($0.body)) }
        #expect(bodies.count == 3)
        #expect(bodies[0]["confirmation_token"] == nil)
        #expect(bodies[1]["confirmation_token"]?.string == "proof")
        #expect(bodies[1]["operation_id"] == bodies[0]["operation_id"])
        #expect(bodies[1]["expected_epoch"] == bodies[0]["expected_epoch"])
        #expect(bodies[1] == bodies[2])
    }

    @Test(arguments: ["segment_confirmation_expired", "segment_turn_changed", "segment_interaction_pending", "segment_clear_epoch_changed"])
    func staleOrBlockedConfirmationRefreshesWithoutAnotherWrite(_ code: String) async throws {
        let hub = FakeHub()
        let action = await prepare(hub)
        var refreshed = 0
        hub.on("POST", clear) { _ in throw try confirmation() }
        action.start()
        await run(action, hub)
        action.confirm(try #require(action.confirmation), now: now)
        hub.on("POST", clear) { _ in throw try refusal(code, state: #"{"status":"blocked","turn_id":"turn-current"}"#) }
        await run(action, hub, refreshed: { refreshed += 1 })
        #expect(action.confirmation == nil)
        #expect(action.refusal?.state?.turnID == "turn-current")
        #expect(action.refusal?.code.rawValue == code)
        #expect(hub.sent("POST", clear).count == 2)
        #expect(hub.sent("GET", segments).count == 3)
        #expect(refreshed == 1)
    }

    @Test func aSignedOutConnectionKeepsClearOfferedWithTheHubsWords() async throws {
        let hub = FakeHub()
        let action = await prepare(hub)
        var refreshed = 0
        hub.on("POST", clear) { _ in throw try refusal("segment_clear_not_logged_in") }
        action.start()
        await run(action, hub, refreshed: { refreshed += 1 })
        #expect(action.refusal?.code == .notLoggedIn)
        #expect(action.refusal?.message == "Fixture refusal")
        // Signing in, or picking a signed-in connection, and clearing again fixes it.
        #expect(action.offered && !action.failed && !action.canRetry)
        #expect(hub.sent("POST", clear).count == 1 && hub.sent("GET", segments).count == 1 && refreshed == 0)
    }

    @Test func localExpiryAndCancelNeverTransmitAProof() async throws {
        let hub = FakeHub()
        let action = await prepare(hub)
        hub.on("POST", clear) { _ in throw try confirmation() }
        action.start()
        await run(action, hub)
        let first = try #require(action.confirmation)
        action.cancelConfirmation()
        action.confirm(first, now: now)
        await run(action, hub)
        #expect(hub.sent("POST", clear).count == 1)
        action.start()
        await run(action, hub)
        let second = try #require(action.confirmation)
        action.expire(second, now: second.expiresAt)
        var refreshed = 0
        await run(action, hub, refreshed: { refreshed += 1 })
        #expect(action.expiredLocally)
        #expect(action.confirmation == nil)
        #expect(hub.sent("POST", clear).count == 2)
        #expect(refreshed == 1)
    }

    @Test func aLostReceiptRetriesTheOriginalOperation() async throws {
        let hub = FakeHub()
        let action = await prepare(hub)
        hub.on("POST", clear) { _ in throw URLError(.networkConnectionLost) }
        action.start()
        await run(action, hub)
        #expect(action.canRetry)
        hub.on("POST", clear) { _ in throw try refusal("segment_interaction_pending") }
        action.retry()
        await run(action, hub)
        let requests = hub.sent("POST", clear)
        #expect(requests.count == 2)
        #expect(try JSON.decoder.decode(JSONValue.self, from: #require(requests[0].body)) ==
            JSON.decoder.decode(JSONValue.self, from: #require(requests[1].body)))
        #expect(action.refusal?.code == .interactionPending)
    }

    @Test func websocketBoundaryReplacesCacheAndRejectsAnOldReply() async throws {
        let root = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: root) }
        let old = Item(id: "old#0", seq: 9, role: "user", kind: .text, text: "Earlier message")
        ChatCache.save(key, items: [old], hasMore: true, history: "old", covered: 10, in: root)
        let store = ChatStore(key: key, cacheFolder: root)
        #expect(store.items.map(\.id) == [old.id])
        store.showLive("Earlier live reply")
        let frame = #"{"type":"items","machine_id":"computer","session_id":"direction","items":[],"history":"new","from_seq":41,"to_seq":41,"clear_floor_seq":41}"#
        guard case .items(_, let page, _, _, let span, _, _, _, _) = ServerEvent.decode(Data(frame.utf8)) else {
            Issue.record("Expected a zero-width items frame")
            return
        }
        #expect(store.apply(page, span: span) == .none)
        #expect(store.liveText.isEmpty)
        #expect(store.items.isEmpty && store.rows.isEmpty)
        #expect(store.loadedOnce && store.covered == 41)
        store.apply([old], span: ItemSpan(history: "old", from: 10, to: 11))
        #expect(store.items.isEmpty)
        await CacheWrites.drain()
        let reopened = ChatStore(key: key, cacheFolder: root)
        #expect(reopened.items.isEmpty && reopened.covered == 41)
        #expect(reopened.history == "new" && reopened.clearFloorSeq == 41)
        let current = Item(id: "new#0", seq: 42, role: "user", kind: .text, text: "New message")
        #expect(reopened.apply([current], span: ItemSpan(history: "new", from: 41, to: 42, clearFloorSeq: 41)) == .none)
        #expect(reopened.items == [current])
        reopened.stopCaching()
        await CacheWrites.drain()
    }

    @Test func readingPositionBelongsToOneGeneration() {
        #expect(ChatStore.restoreReadingLine(history: "new", savedHistory: "old", line: "previous#0") == nil)
        #expect(ChatStore.restoreReadingLine(history: "new", savedHistory: nil, line: "legacy#0") == nil)
        #expect(ChatStore.restoreReadingLine(history: "new", savedHistory: "new", line: "current#0") == "current#0")
    }

    @Test func firstPageAndIndexReadNoEarlierWindowsUntilExplicitRequest() async throws {
        let hub = FakeHub()
        let root = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: root) }
        let model = AppModel(stateFolder: root)
        model.apiForTests = hub.client
        hub.on("GET", items) { req in
            switch (req.query["user_inputs"], req.query["include_before_clear"], req.query["before_seq"]) {
            case ("1", nil, nil): return Data(#"{"total":0,"inputs":[],"history":"new","clear_floor_seq":41}"#.utf8)
            case ("1", "1", nil): return Data(#"{"total":1,"inputs":[{"id":"older#0","seq":20}],"history":"new","clear_floor_seq":41}"#.utf8)
            case (nil, nil, nil): return Data(#"{"items":[],"has_more":false,"history":"new","from_seq":41,"to_seq":41,"clear_floor_seq":41}"#.utf8)
            case (nil, "1", "42"):
                return Data(#"{"items":[{"id":"older#0","seq":20,"kind":"text","role":"user","text":"Earlier"}],"has_more":true,"history":"new","from_seq":19,"to_seq":41,"clear_floor_seq":41}"#.utf8)
            case (nil, "1", "20"):
                return Data(#"{"items":[{"id":"first#0","seq":1,"kind":"text","role":"user","text":"First"}],"has_more":false,"history":"new","from_seq":0,"to_seq":19,"clear_floor_seq":41}"#.utf8)
            default: throw APIError(status: 400, message: "Unexpected history window")
            }
        }
        await model.loadInitial(key)
        let defaultIndex = try await hub.client.userInputIndex(key)
        let store = model.chat(key)
        #expect(defaultIndex.clearFloorSeq == 41 && defaultIndex.inputs.isEmpty)
        #expect(store.items.isEmpty && store.covered == 41)
        #expect(await model.loadOlder(key) == false)
        #expect(hub.sent("GET", items).count == 2)
        #expect(hub.sent("GET", items).allSatisfy { $0.query["include_before_clear"] == nil })
        #expect(await model.loadEarlierDirectionHistory(key))
        #expect(await model.loadOlder(key))
        let expanded = try await hub.client.userInputIndex(key, includeBeforeClear: store.showingEarlierHistory)
        #expect(expanded.inputs.map(\.id) == ["older#0"])
        #expect(store.items.map(\.id) == ["first#0", "older#0"])
        #expect(store.covered == 41 && store.earlierBefore == nil)
        store.flushCache()
        await CacheWrites.drain()
        #expect(ChatCache.load(key, in: root)?.items.isEmpty == true)
        store.hideEarlierHistory()
        #expect(store.items.isEmpty)
    }

    @Test func zeroTranscriptFloorStillLetsTheUserReadEarlierCards() async throws {
        let hub = FakeHub()
        let root = FileManager.default.temporaryDirectory.appending(path: UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: root) }
        let model = AppModel(stateFolder: root)
        model.apiForTests = hub.client
        hub.on("GET", items, json: #"{"items":[],"has_more":false,"history":"empty","from_seq":0,"to_seq":0,"clear_floor_seq":0}"#)
        hub.on("GET", feed) { req in
            let earlier = req.query["before_clear"] == "1" ? #"{"id":"earlier-card","kind":"notice","conversation":"direction","at":"2027-01-15T07:59:00Z"}"# : ""
            return Data(#"{"items":[\#(earlier)],"next_cursor":"","clear_floor_at":"\#(floorAt)"}"#.utf8)
        }
        let tasks = TasksStore(toast: { _ in })
        await model.loadInitial(key)
        if let loading = tasks.load(key.sessionID, refreshTodos: false, api: hub.client) { await loading.value }
        #expect(tasks.feed(key.sessionID).isEmpty)
        #expect(hub.sent("GET", feed).allSatisfy { $0.query["before_clear"] == nil })
        #expect(await model.loadEarlierDirectionHistory(key))
        let store = model.chat(key)
        #expect(store.showingEarlierHistory && store.earlierBefore == nil)
        #expect(hub.sent("GET", items).count == 1)
        try await tasks.loadEarlierFeed(key.sessionID, api: hub.client)
        #expect(tasks.feed(key.sessionID, includeBeforeClear: store.showingEarlierHistory).map(\.id) == ["earlier-card"])
        #expect(tasks.feed(key.sessionID).isEmpty)
        store.stopCaching()
        await CacheWrites.drain()
    }

    @Test func aLegacyDeepLinkReadsATargetWithoutExpandingTheDefaultWindow() async throws {
        let hub = FakeHub()
        let old = #"{"id":"old#0","seq":9,"kind":"text","role":"assistant","text":"Earlier reply"}"#
        hub.on("GET", items + "/old%230/full", json: old)
        hub.on("GET", items) { req in
            #expect(req.query["around_seq"] == "9")
            #expect(req.query["history"] == "new")
            #expect(req.query["include_before_clear"] == nil)
            return Data(#"{"items":[\#(old)]}"#.utf8)
        }
        let window = try await hub.client.linkedItems(key, itemID: "old#0", history: "new")
        #expect(window.map(\.id) == ["old#0"])
        #expect(hub.sent("GET", items).count == 1)
    }

    @Test func feedWindowResetsAndOnlyExplicitContinuationReadsOldCards() async throws {
        let hub = FakeHub()
        let views = AssistantViewsStore()
        let tasks = TasksStore(viewStore: views, toast: { _ in })
        tasks.received(FeedItem(id: "stale", conversation: key.sessionID, at: now, kind: .notice))
        hub.on("GET", feed) { req in
            if req.query["before_clear"] == "1" {
                if req.query["cursor"] == "next-old" {
                    return Data(#"{"items":[],"next_cursor":"","clear_floor_at":"\#(floorAt)"}"#.utf8)
                }
                return Data(#"{"items":[{"id":"older-card","kind":"notice","conversation":"direction","at":"2027-01-15T07:59:00Z"}],"next_cursor":"next-old","clear_floor_at":"\#(floorAt)"}"#.utf8)
            }
            #expect(req.query["since"] == nil)
            #expect(req.query["cursor"] == nil)
            return Data(#"{"items":[{"id":"new-card","kind":"notice","conversation":"direction","at":"2027-01-15T08:01:00Z"}],"next_cursor":"","clear_floor_at":"\#(floorAt)"}"#.utf8)
        }
        views.receiveBlocks(["older-block"], conversation: key.sessionID, group: "")
        tasks.resetFeedAfterClear(key.sessionID, group: "", at: JSON.parseDate(floorAt), api: hub.client)
        if let loading = tasks.load(key.sessionID, refreshTodos: false, api: hub.client) { await loading.value }
        #expect(!views.isRegistered("older-block", scope: AssistantViewScope(group: "", conversation: key.sessionID)))
        tasks.received(FeedItem(id: "late-old", conversation: key.sessionID, at: now.addingTimeInterval(-10), kind: .notice))
        #expect(tasks.feed(key.sessionID).map(\.id) == ["new-card"])
        #expect(hub.sent("GET", feed).count == 1)
        try await tasks.loadEarlierFeed(key.sessionID, api: hub.client)
        #expect(tasks.feed(key.sessionID).map(\.id) == ["new-card"])
        #expect(tasks.feed(key.sessionID, includeBeforeClear: true).map(\.id) == ["older-card", "new-card"])
        var updated = try #require(tasks.feed(key.sessionID, includeBeforeClear: true).first)
        updated.body = .object(["text": .string("Updated earlier card")])
        tasks.received(updated)
        #expect(tasks.feed(key.sessionID).map(\.id) == ["new-card"])
        #expect(tasks.feed(key.sessionID, includeBeforeClear: true).first?.noticeText == "Updated earlier card")
        let queries = hub.sent("GET", feed).map(\.query)
        #expect(queries.dropFirst().allSatisfy { $0["before_clear"] == "1" })
        #expect(queries.last?["cursor"] == "next-old")
    }
}
