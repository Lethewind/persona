import Foundation
import PersonaAssistant
import SwiftUI

nonisolated extension ConversationOrder {
    static func sorted(_ rows: [Session], by order: [String]) -> [Session] {
        sorted(rows, by: order, id: \.sessionID)
    }
}

/// The hub took a conversation order without keeping it (#23285): a hub from before `conversation_order` answers a
/// write without the field, which must not pass for an order saved (the web's conversation-order-save.ts).
nonisolated struct ConversationOrderUnsupported: LocalizedError {
    var errorDescription: String? {
        String(localized: "The hub is too old to keep a chat order. Update the hub and try again.")
    }
}

/// The order the Assistant's lists show while a move is on its way to the hub (#23285), and the writer behind it: the
/// web's `conversation-order-save.ts`, Android's `ConversationArranger`. A move shows at once; its write waits for every
/// write asked before it; the hub's answer goes into the held settings (`keep`), and the newest move asked stays shown
/// until its own write has settled, so an older answer or a refresh in between never puts an older order back. A
/// failed write shows the hub's order again, unless a newer move is already on its way: that one carries the whole
/// order (Android's `ConversationArranger` rolls back only its newest revision too).
@MainActor @Observable final class ConversationArrange {
    static let shared = ConversationArrange()

    /// How a write ended when it did not fail: saved, or failed after a newer move was asked for, which writes the whole
    /// order again after it (nothing to put back or say).
    enum Outcome: Equatable { case saved, superseded }

    /// The newest order asked for and not settled yet, and the lists it is for (`AppModel.conversationOrderScope`).
    struct Pending: Equatable {
        var scope: String
        var order: [String]
    }

    private(set) var pending: Pending?
    @ObservationIgnored private var revision = 0
    @ObservationIgnored private var tail: Task<Void, Never>?

    /// The order `scope`'s lists show: a move not settled yet, else the hub's (`saved`, nil: activity time).
    func shown(in scope: String, saved: [String]?) -> [String] {
        if let pending, pending.scope == scope { return pending.order }
        return saved ?? []
    }

    /// Shows `order` at once and writes it with `put` after the writes before it. `put` answers the hub's order (nil
    /// when its answer named none, as the hub does for an empty one), which goes to `keep`. Throws the write's error,
    /// or `ConversationOrderUnsupported` for a non-empty order answered without one, when no newer move was asked for.
    @discardableResult
    func save(_ order: [String], in scope: String,
              put: @escaping @MainActor ([String]) async throws -> [String]?,
              keep: @escaping @MainActor ([String]) -> Void) async throws -> Outcome {
        revision += 1
        let mine = revision
        pending = Pending(scope: scope, order: order)
        let previous = tail
        let write = Task { () async throws -> [String] in
            await previous?.value
            let answer = try await put(order)
            if answer == nil && !order.isEmpty { throw ConversationOrderUnsupported() }
            return answer ?? []
        }
        tail = Task { _ = await write.result }
        do {
            keep(try await write.value)
            if revision == mine { pending = nil }
            return .saved
        } catch {
            guard revision == mine else { return .superseded }
            pending = nil
            throw error
        }
    }
    /// Computes the next `conversation_order` after moving `from` onto `to` within `shown`, preserving the exact slot
    /// index of any ordinary pinned conversation temporarily hidden from `shown` (e.g. shown in Pinned rather than
    /// Recent, #31269). When no pinned conversation is hidden from `shown`, matches `ConversationOrder.afterMove`.
    nonisolated static func orderAfterMove(
        arranged: [String],
        shown: [String],
        saved: [String],
        pinnedHidden: Set<String>,
        from: String,
        to: String
    ) -> [String] {
        let hiddenPins = pinnedHidden.subtracting(shown)
        guard !hiddenPins.isEmpty else {
            return ConversationOrder.afterMove(arranged, saved: saved, from: from, to: to)
        }
        var seen = Set<String>()
        var baseline: [String] = []
        for id in arranged + saved where !id.isEmpty && seen.insert(id).inserted {
            baseline.append(id)
        }
        let movable = baseline.filter { !hiddenPins.contains($0) }
        let reordered = ConversationOrder.afterMove(movable, saved: [], from: from, to: to)
        var out: [String] = []
        out.reserveCapacity(baseline.count)
        var movableIndex = 0
        for id in baseline {
            if hiddenPins.contains(id) {
                out.append(id)
            } else if movableIndex < reordered.count {
                out.append(reordered[movableIndex])
                movableIndex += 1
            }
        }
        while movableIndex < reordered.count {
            out.append(reordered[movableIndex])
            movableIndex += 1
        }
        return out
    }

    /// Computes the next `conversation_order` after Move Up / Move Down in `shown`, preserving hidden pinned slots.
    nonisolated static func orderAfterStep(
        arranged: [String],
        shown: [String],
        saved: [String],
        pinnedHidden: Set<String>,
        id: String,
        by step: Int
    ) -> [String]? {
        guard let at = shown.firstIndex(of: id), shown.indices.contains(at + step) else { return nil }
        return orderAfterMove(arranged: arranged, shown: shown, saved: saved,
                              pinnedHidden: pinnedHidden, from: id, to: shown[at + step])
    }
}

extension AppModel {
    /// Whose lists an order is for: this hub's and this assistant's.
    var conversationOrderScope: String { (hub?.group ?? "") + "|" + (assistantManagerID ?? "") }

    /// The user's own order of the Assistant's conversations (#12017, #23285): the hub's `conversation_order`, or a move
    /// on its way there. Empty: activity time.
    var conversationOrder: [String] {
        ConversationArrange.shared.shown(in: conversationOrderScope, saved: assistantConfig?.conversationOrder)
    }

    /// Every conversation an order arranges, as the lists show them: the open ones but the main one, newest first, in
    /// the user's order. Read when a row moves; Recent and All Chats list parts of it in this order.
    private var arrangedConversationIDs: [String] {
        let main = assistantMain
        let open = assistantConversations.filter { $0.key != main }
        return ConversationOrder.sorted(AssistantSidebarGroups.newestFirst(open), by: conversationOrder).map(\.sessionID)
    }

    /// A row dropped in a list (`List`'s `onMove` over `shown`, the ids the list shows): it takes the place of the row
    /// it landed on, and the whole order is saved while preserving temporarily pinned slots (#31269).
    func moveConversation(in shown: [String], from offsets: IndexSet, to destination: Int) {
        guard let move = ConversationOrder.move(in: shown, from: offsets, to: destination) else { return }
        let hiddenPins = Set(conversationPinsSupported ? pinnedConversationIDs : [])
        let order = ConversationArrange.orderAfterMove(arranged: arrangedConversationIDs, shown: shown,
                                                       saved: conversationOrder, pinnedHidden: hiddenPins,
                                                       from: move.from, to: move.to)
        Task { await saveConversationOrder(order) }
    }

    /// Move Up (`by` -1) / Move Down (1) from a row's menu, past the row beside it in `shown`.
    func stepConversation(_ id: String, by step: Int, in shown: [String]) {
        let hiddenPins = Set(conversationPinsSupported ? pinnedConversationIDs : [])
        guard let order = ConversationArrange.orderAfterStep(arranged: arrangedConversationIDs, shown: shown,
                                                             saved: conversationOrder, pinnedHidden: hiddenPins,
                                                             id: id, by: step) else { return }
        Task { await saveConversationOrder(order) }
    }

    /// Use Activity Time (the web's reset): the lists go back to activity time, with an Undo that brings the order back
    /// unless a newer one has been saved meanwhile.
    func resetConversationOrder() {
        let before = conversationOrder
        guard !before.isEmpty else { return }
        Task {
            guard await saveConversationOrder([]) else { return }
            toast = Toast(String(localized: "Chats are ordered by activity time again"), style: .success,
                          action: Toast.Action(title: String(localized: "Undo")) { [weak self] in
                guard let self else { return }
                guard self.conversationOrder.isEmpty else {
                    self.toast = Toast(String(localized: "A newer chat order is already in place"))
                    return
                }
                Task { await self.saveConversationOrder(before) }
            })
        }
    }

    /// Saves `order` through `ConversationArrange` and says when it could not: the order shown goes back to the hub's,
    /// read again. Whether it was saved (false too when a newer move took over from a failed write).
    @discardableResult
    private func saveConversationOrder(_ order: [String]) async -> Bool {
        guard let api else { return false }
        do {
            return try await ConversationArrange.shared.save(order, in: conversationOrderScope, put: { order in
                try await api.setAssistant(APIClient.AssistantConfigBody(conversationOrder: order)).conversationOrder
            }, keep: { [weak self] answer in
                self?.keepConversationOrder(answer, from: api)
            }) == .saved
        } catch {
            if showsPage(of: api) { await refreshAssistant() }
            // A move that did not hold is put back where everyone sees it, so a timeout is said too (no network: the
            // calm line every action out of reach gets).
            if error.isOffline {
                notDone()
            } else if !error.isCancellation {
                let why = error is ConversationOrderUnsupported ? error.localizedDescription
                    : String(localized: "Couldn't save the chat order: \(error.localizedDescription)")
                toast = Toast(why, style: .error)
                Haptics.error()
            }
            return false
        }
    }
}

/// Move Up / Move Down for a row of a list the user can arrange (#23285; the web's row menu), and Use Activity Time
/// once the order is the user's own. `shown`: the ids of the list the row is in, in its order.
struct ConversationOrderMenu: View {
    @Environment(AppModel.self) private var model
    let id: String
    let shown: [String]

    var body: some View {
        let at = shown.firstIndex(of: id)
        Section {
            Button { model.stepConversation(id, by: -1, in: shown) } label: {
                Label("Move Up", systemImage: Theme.Icon.up)
            }
            .disabled(at == nil || at == shown.startIndex)
            Button { model.stepConversation(id, by: 1, in: shown) } label: {
                Label("Move Down", systemImage: Theme.Icon.down)
            }
            .disabled(at == nil || at == shown.index(before: shown.endIndex))
            if !model.conversationOrder.isEmpty {
                Button { model.resetConversationOrder() } label: {
                    Label("Use Activity Time", systemImage: Theme.Icon.time)
                }
            }
        }
    }
}
