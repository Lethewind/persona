import Foundation
import PersonaAssistant
import Testing

/// The order shown after a drag or menu step (#23285), matching the web's `conversation-order.test.ts`.
struct ConversationOrderTests {
    private let rows = ["a", "b", "c", "d"]

    private func sorted(_ order: [String]) -> [String] {
        ConversationOrder.sorted(rows, by: order) { $0 }
    }

    @Test func noOrderLeavesTheActivityOrder() {
        #expect(sorted([]) == ["a", "b", "c", "d"])
    }

    /// The named ones first, in the order; the rest after them as they came; an id this device lacks changes nothing.
    @Test func namedRowsComeFirstAndTheRestKeepTheirOrder() {
        #expect(sorted(["c", "a", "not-loaded"]) == ["c", "a", "b", "d"])
        #expect(sorted(["d", "d", "b"]) == ["d", "b", "a", "c"]) // a repeated id counts once, at its first place
    }

    /// A drag moves within the whole list and keeps, at the end, the ids only another device lists.
    @Test func aMoveKeepsIdsAnotherDeviceListed() {
        let saved = ["c", "a", "elsewhere"]
        let listed = sorted(saved)
        #expect(ConversationOrder.afterMove(listed, saved: saved, from: "c", to: "d") == ["a", "b", "d", "c", "elsewhere"])
        #expect(ConversationOrder.afterMove(listed, saved: saved, from: "b", to: "c") == ["b", "c", "a", "d", "elsewhere"])
        // onto its own place, or a row that is gone: the order as listed, nothing dropped
        #expect(ConversationOrder.afterMove(listed, saved: saved, from: "a", to: "a") == ["c", "a", "b", "d", "elsewhere"])
        #expect(ConversationOrder.afterMove(listed, saved: saved, from: "gone", to: "a") == ["c", "a", "b", "d", "elsewhere"])
    }

    /// Move Up / Move Down: one place in the list the row is in, by the same rule; nothing at either end.
    @Test func menuStepsUseTheSameRule() {
        #expect(ConversationOrder.afterStep(rows, shown: rows, saved: [], id: "b", by: -1) == ["b", "a", "c", "d"])
        #expect(ConversationOrder.afterStep(rows, shown: rows, saved: ["elsewhere"], id: "a", by: 1)
                == ["b", "a", "c", "d", "elsewhere"])
        #expect(ConversationOrder.afterStep(rows, shown: rows, saved: [], id: "a", by: -1) == nil)
        #expect(ConversationOrder.afterStep(rows, shown: rows, saved: [], id: "d", by: 1) == nil)
        #expect(ConversationOrder.afterStep(rows, shown: rows, saved: [], id: "gone", by: 1) == nil)
    }

    /// A list that shows part of the conversations (All Chats with a filter): a step passes the row beside it there,
    /// and the rows the list does not show keep their places.
    @Test func aStepInAFilteredListKeepsTheHiddenRowsInPlace() {
        let shown = ["a", "c", "d"] // b is filtered out
        let order = ConversationOrder.afterStep(rows, shown: shown, saved: [], id: "a", by: 1)
        #expect(order == ["b", "c", "a", "d"])
        #expect(ConversationOrder.sorted(shown, by: order ?? []) { $0 } == ["c", "a", "d"])
        #expect(ConversationOrder.afterStep(rows, shown: shown, saved: [], id: "d", by: -1) == ["a", "b", "d", "c"])
    }

    /// `List.onMove`'s offsets: down lands after the row it was dropped under, up before the one it was dropped over.
    @Test func listOffsetsNameTheRowWhosePlaceItTakes() throws {
        let down = try #require(ConversationOrder.move(in: rows, from: [0], to: 3))
        #expect(down.from == "a" && down.to == "c")
        #expect(ConversationOrder.afterMove(rows, saved: [], from: down.from, to: down.to) == ["b", "c", "a", "d"])
        let last = try #require(ConversationOrder.move(in: rows, from: [1], to: 4))
        #expect(last.from == "b" && last.to == "d")
        let up = try #require(ConversationOrder.move(in: rows, from: [3], to: 1))
        #expect(up.from == "d" && up.to == "b")
        #expect(ConversationOrder.afterMove(rows, saved: [], from: up.from, to: up.to) == ["a", "d", "b", "c"])
        // dropped where it was (above or below itself), several rows, or offsets outside the list: no move
        #expect(ConversationOrder.move(in: rows, from: [1], to: 1) == nil)
        #expect(ConversationOrder.move(in: rows, from: [1], to: 2) == nil)
        #expect(ConversationOrder.move(in: rows, from: [0, 1], to: 3) == nil)
        #expect(ConversationOrder.move(in: rows, from: [7], to: 0) == nil)
    }
}
