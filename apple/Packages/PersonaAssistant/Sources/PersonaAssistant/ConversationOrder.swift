import Foundation

/// The user's own order of the Assistant's conversations (#12017, #23285), kept by the hub as `conversation_order` on
/// GET / PUT /api/v1/assistant, one order for every device: the web's `lib/conversation-order.ts` and
/// `conversation-order-edit.ts`, Android's `ConversationArranger.kt`. It is presentation only: the main conversation and
/// the Directions keep their own places, and an empty order is the activity-time order the lists had before.
public nonisolated enum ConversationOrder {
    /// `rows` with the ids `order` names first, in its order, then the others in the order they came (newest first): a
    /// new conversation, or one this device did not have when the order was saved, stays listed. An id the order names
    /// that `rows` lacks changes nothing; an empty order leaves `rows` as they are.
    public static func sorted<Row>(_ rows: [Row], by order: [String], id: (Row) -> String) -> [Row] {
        guard !order.isEmpty else { return rows }
        var rank: [String: Int] = [:]
        for (i, named) in order.enumerated() where rank[named] == nil { rank[named] = i }
        let unnamed = order.count
        return rows.enumerated().sorted { a, b in
            let ra = rank[id(a.element)] ?? unnamed, rb = rank[id(b.element)] ?? unnamed
            return ra != rb ? ra < rb : a.offset < b.offset
        }.map(\.element)
    }

    /// The whole order to save after `from` takes `to`'s place among `ids` (every arranged conversation, as listed): the
    /// listed ids, then each saved id this device does not list, in its saved order, so a reader that sees fewer
    /// conversations never drops the others' places.
    public static func afterMove(_ ids: [String], saved: [String], from: String, to: String) -> [String] {
        var ids = ids
        if let source = ids.firstIndex(of: from), let target = ids.firstIndex(of: to), source != target {
            ids.insert(ids.remove(at: source), at: target)
        }
        return keeping(saved, after: ids)
    }

    /// Move Up (`by` -1) or Move Down (1) in a row's menu: onto the place of the row beside it in `shown`, the list the
    /// row is in (Recent, or All Chats with a filter), with the same rule as a drag. nil at that list's end, or for a row
    /// not in it.
    public static func afterStep(_ ids: [String], shown: [String], saved: [String], id: String, by step: Int) -> [String]? {
        guard let at = shown.firstIndex(of: id), shown.indices.contains(at + step) else { return nil }
        return afterMove(ids, saved: saved, from: id, to: shown[at + step])
    }

    /// What a `List`'s `onMove` hands over in `shown` (`Array.move(fromOffsets:toOffset:)`'s offsets): the row picked up
    /// and the row whose place it takes. nil for a drop where it was, or for offsets that are not one row of `shown`.
    public static func move(in shown: [String], from offsets: IndexSet, to destination: Int) -> (from: String, to: String)? {
        guard offsets.count == 1, let source = offsets.first, shown.indices.contains(source) else { return nil }
        let landing = destination > source ? destination - 1 : destination
        guard landing != source, shown.indices.contains(landing) else { return nil }
        return (shown[source], shown[landing])
    }

    /// `ids`, then every id of `saved` they lack, each once.
    private static func keeping(_ saved: [String], after ids: [String]) -> [String] {
        var seen = Set(ids)
        var out = ids
        for id in saved where seen.insert(id).inserted { out.append(id) }
        return out
    }
}
