import Foundation
import PersonaAssistant
import Testing
@testable import Persona
import PersonaWire

/// How the Assistant sidebar and the hub use the saved order (#23285).
struct ConversationOrderTests {
    @Test func savedOrderUsesSessionIDs() throws {
        let json = #"[{"machine_id":"hub","session_id":"a","title":"b"},{"machine_id":"hub","session_id":"b","title":"a"}]"#
        let rows = try JSON.decoder.decode([Session].self, from: Data(json.utf8))
        #expect(ConversationOrder.sorted(rows, by: ["b"]).map(\.sessionID) == ["b", "a"])
    }

    /// The sidebar's Recent is the first five of the arranged list: a conversation the order names first is listed
    /// before newer ones; the main one, a direction and a task's chat stay out as before.
    @Test func recentFollowsTheOrder() throws {
        let now = Date(timeIntervalSince1970: 1_800_000_000)
        func s(_ id: String, hoursAgo: Double, origin: String? = nil) throws -> Session {
            var o: [String: Any] = ["session_id": id, "machine_id": "hub", "status": "idle", "title": id, "assistant": true]
            if let origin { o["origin"] = origin }
            var x = try JSON.decoder.decode(Session.self, from: JSONSerialization.data(withJSONObject: o))
            x.updatedAt = now.addingTimeInterval(-hoursAgo * 3600)
            return x
        }
        let all = [try s("main", hoursAgo: 0), try s("lead", hoursAgo: 0.5), try s("task", hoursAgo: 0.3, origin: "task"),
                   try s("n1", hoursAgo: 1), try s("n2", hoursAgo: 2), try s("n3", hoursAgo: 3), try s("n4", hoursAgo: 4),
                   try s("n5", hoursAgo: 5), try s("old", hoursAgo: 48)]
        let main = all[0].key
        func recent(_ order: [String]) -> [String] {
            AssistantSidebarGroups.recent(all, leaders: ["lead"], main: main, background: nil, order: order).map(\.sessionID)
        }
        #expect(recent([]) == ["n1", "n2", "n3", "n4", "n5"])
        #expect(recent(["old", "n3", "main", "lead", "task"]) == ["old", "n3", "n1", "n2", "n4"])
        // Ordinary pinned conversations leave Recent while keeping their slot in `conversation_order` when unpinned (#31269).
        let withPinned = AssistantSidebarGroups.recent(all, leaders: ["lead"], pinned: ["n3"], main: main, background: nil, order: ["old", "n3", "n1"]).map(\.sessionID)
        #expect(withPinned == ["old", "n1", "n2", "n4", "n5"])
    }

    /// GET /api/v1/assistant's `conversation_order` (left out when empty, and by a hub before it); PUT sends only the
    /// order, `[]` for activity time.
    @Test func theOrderDecodesAndWritesAlone() throws {
        func decode(_ json: String) throws -> APIClient.AssistantState {
            try JSON.decoder.decode(APIClient.AssistantState.self, from: Data(json.utf8))
        }
        let none = try decode(#"{"machine_id":"box","launcher":"claude","cwd":"/a","conversations":[]}"#)
        #expect(none.conversationOrder == nil)
        let some = try decode(#"{"machine_id":"box","launcher":"claude","cwd":"/a","conversations":[],"conversation_order":["b","a"]}"#)
        #expect(some.conversationOrder == ["b", "a"])
        func body(_ b: APIClient.AssistantConfigBody) throws -> [String: Any] {
            try #require(try JSONSerialization.jsonObject(with: JSONEncoder().encode(b)) as? [String: Any])
        }
        let move = try body(APIClient.AssistantConfigBody(conversationOrder: ["b", "a"]))
        #expect(move.count == 1 && move["conversation_order"] as? [String] == ["b", "a"])
        let reset = try body(APIClient.AssistantConfigBody(conversationOrder: []))
        #expect(reset.count == 1 && reset["conversation_order"] as? [String] == [])
        #expect(try body(APIClient.AssistantConfigBody(recentTaskChats: true))["conversation_order"] == nil)
    }
}

/// `ConversationArrange`: a move shows at once, writes go one at a time in the order asked, the newest move stays shown
/// until its own write settles, and a failed or unacknowledged write puts the hub's order back.
@MainActor
struct ConversationArrangeTests {
    /// A hub whose answers the test gives, one at a time, and what the writer kept of them.
    @MainActor final class Hub {
        var asked: [[String]] = []
        var kept: [[String]] = []
        private var answers: [CheckedContinuation<[String]?, Error>] = []

        func keep(_ order: [String]) { kept.append(order) }

        func put(_ order: [String]) async throws -> [String]? {
            asked.append(order)
            return try await withCheckedThrowingContinuation { answers.append($0) }
        }

        func answer(_ order: [String]?) { answers.removeFirst().resume(returning: order) }
        func fail() { answers.removeFirst().resume(throwing: URLError(.badServerResponse)) }
        var waiting: Int { answers.count }
    }

    private static let scope = "hub|"

    /// Lets the writes' tasks run until `done` holds (bounded).
    private func until(_ done: () -> Bool) async {
        for _ in 0..<1000 where !done() { await Task.yield() }
    }

    @Test func aMoveShowsAtOnceAndKeepsTheHubsAnswer() async throws {
        let arrange = ConversationArrange()
        let hub = Hub()
        let saving = Task { try await arrange.save([" b ", "a", "b"], in: Self.scope, put: hub.put, keep: hub.keep) }
        await until { arrange.pending != nil } // the move is shown before the hub has answered
        #expect(arrange.shown(in: Self.scope, saved: ["a", "b"]) == [" b ", "a", "b"])
        #expect(arrange.shown(in: "other|", saved: ["x"]) == ["x"]) // another hub's or assistant's lists
        await until { hub.waiting == 1 }
        hub.answer(["b", "a"]) // the hub's normalized order
        #expect(try await saving.value == .saved)
        #expect(hub.kept == [["b", "a"]])
        #expect(arrange.pending == nil)
        #expect(arrange.shown(in: Self.scope, saved: ["b", "a"]) == ["b", "a"])
    }

    @Test func aFailedWriteShowsTheHubsOrderAgain() async {
        let arrange = ConversationArrange()
        let hub = Hub()
        let saving = Task { try await arrange.save(["b", "a"], in: Self.scope, put: hub.put, keep: hub.keep) }
        await until { hub.waiting == 1 }
        hub.fail()
        await #expect(throws: URLError.self) { try await saving.value }
        #expect(hub.kept.isEmpty)
        #expect(arrange.shown(in: Self.scope, saved: ["a", "b"]) == ["a", "b"])
    }

    /// A hub before `conversation_order` answers without it: a move is not taken as saved; an empty order (activity
    /// time) is, since the hub leaves an empty one out.
    @Test func anAnswerWithoutTheOrderIsAnOldHub() async throws {
        let arrange = ConversationArrange()
        let hub = Hub()
        let move = Task { try await arrange.save(["b", "a"], in: Self.scope, put: hub.put, keep: hub.keep) }
        await until { hub.waiting == 1 }
        hub.answer(nil)
        await #expect(throws: ConversationOrderUnsupported.self) { try await move.value }
        #expect(arrange.shown(in: Self.scope, saved: nil) == [])
        let reset = Task { try await arrange.save([], in: Self.scope, put: hub.put, keep: hub.keep) }
        await until { hub.waiting == 1 }
        hub.answer(nil)
        _ = try await reset.value
        #expect(hub.kept == [[]])
    }

    @Test func rapidMovesWriteOneAtATimeAndTheNewestStaysShown() async throws {
        let arrange = ConversationArrange()
        let hub = Hub()
        let first = Task { try await arrange.save(["b", "a"], in: Self.scope, put: hub.put, keep: hub.keep) }
        await until { hub.waiting == 1 }
        let second = Task { try await arrange.save(["c", "b", "a"], in: Self.scope, put: hub.put, keep: hub.keep) }
        await until { arrange.pending?.order == ["c", "b", "a"] }
        for _ in 0..<50 { await Task.yield() }
        #expect(hub.asked == [["b", "a"]]) // the second waits for the first's answer
        hub.answer(["b", "a"])
        _ = try await first.value
        // the older answer is kept as the hub's, but the newer move stays shown
        #expect(arrange.shown(in: Self.scope, saved: ["b", "a"]) == ["c", "b", "a"])
        await until { hub.waiting == 1 }
        #expect(hub.asked == [["b", "a"], ["c", "b", "a"]])
        hub.answer(["c", "b", "a"])
        _ = try await second.value
        #expect(hub.kept == [["b", "a"], ["c", "b", "a"]])
        #expect(arrange.pending == nil)
    }

    @Test func anOlderFailedWriteLeavesTheNewerMoveShown() async throws {
        let arrange = ConversationArrange()
        let hub = Hub()
        let first = Task { try await arrange.save(["b", "a"], in: Self.scope, put: hub.put, keep: hub.keep) }
        await until { hub.waiting == 1 }
        let second = Task { try await arrange.save(["c", "b", "a"], in: Self.scope, put: hub.put, keep: hub.keep) }
        await until { arrange.pending?.order == ["c", "b", "a"] }
        hub.fail()
        #expect(try await first.value == .superseded) // nothing put back or said: the newer move writes the whole order
        #expect(arrange.shown(in: Self.scope, saved: ["a", "b"]) == ["c", "b", "a"])
        await until { hub.waiting == 1 }
        hub.answer(["c", "b", "a"])
        _ = try await second.value
        #expect(hub.kept == [["c", "b", "a"]])
        #expect(arrange.pending == nil)
    }
}
