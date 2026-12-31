import Foundation
import PersonaAssistant
import SwiftUI

/// Pure ordering logic for pinned Persona conversations (Directions, #26887; server `leader_order`,
/// web `leader-order-save.ts`). Reordering visible directions preserves hidden or unlisted leader IDs
/// in their original relative positions and never drops them.
nonisolated enum LeaderOrder {
    /// Resolves a SwiftUI `List.onMove` drop in `shown` into the dragged ID and the ID whose place it takes.
    static func move(in shown: [String], from offsets: IndexSet, to destination: Int) -> (from: String, to: String)? {
        ConversationOrder.move(in: shown, from: offsets, to: destination)
    }

    /// Merges the reordered `visible` IDs back into `saved`, keeping every hidden/unlisted non-empty ID
    /// from `saved` at its original relative position while placing the reordered visible IDs into the
    /// visible slots. Deduplicates and ignores blank IDs.
    static func mergeHidden(visible: [String], saved: [String]) -> [String] {
        var cleanVisible: [String] = []
        var visibleSet = Set<String>()
        for raw in visible {
            let id = raw.trimmingCharacters(in: .whitespacesAndNewlines)
            guard !id.isEmpty, visibleSet.insert(id).inserted else { continue }
            cleanVisible.append(id)
        }
        var cleanSaved: [String] = []
        var savedSet = Set<String>()
        for raw in saved {
            let id = raw.trimmingCharacters(in: .whitespacesAndNewlines)
            guard !id.isEmpty, savedSet.insert(id).inserted else { continue }
            cleanSaved.append(id)
        }
        var out: [String] = []
        out.reserveCapacity(max(cleanSaved.count, cleanVisible.count))
        var emitted = Set<String>()
        var visibleIndex = 0
        for id in cleanSaved {
            if visibleSet.contains(id) {
                while visibleIndex < cleanVisible.count, !emitted.insert(cleanVisible[visibleIndex]).inserted {
                    visibleIndex += 1
                }
                if visibleIndex < cleanVisible.count {
                    out.append(cleanVisible[visibleIndex])
                    visibleIndex += 1
                }
            } else if emitted.insert(id).inserted {
                out.append(id)
            }
        }
        while visibleIndex < cleanVisible.count {
            let id = cleanVisible[visibleIndex]
            visibleIndex += 1
            if emitted.insert(id).inserted { out.append(id) }
        }
        return out
    }

    /// Computes the complete leader ID order after `from` takes `to`'s place within `shown`, preserving any
    /// hidden or unlisted IDs from `saved`. Returns `nil` for no-op or out-of-list inputs.
    static func afterMove(_ shown: [String], saved: [String], from: String, to: String) -> [String]? {
        guard from != to, let source = shown.firstIndex(of: from), let target = shown.firstIndex(of: to) else { return nil }
        var reordered = shown
        reordered.insert(reordered.remove(at: source), at: target)
        let merged = mergeHidden(visible: reordered, saved: saved)
        let baseline = mergeHidden(visible: shown, saved: saved)
        return merged == baseline ? nil : merged
    }

    /// Move Up (`by` -1) or Move Down (`by` 1) one slot within `shown`, preserving hidden/unlisted IDs from `saved`.
    /// Returns `nil` when `id` is missing or already at the boundary.
    static func afterStep(_ shown: [String], saved: [String], id: String, by step: Int) -> [String]? {
        guard step != 0, let at = shown.firstIndex(of: id), shown.indices.contains(at + step) else { return nil }
        return afterMove(shown, saved: saved, from: id, to: shown[at + step])
    }

    /// Mirrors server `reorderLeaders(current, requested)` so the client can detect an older hub that
    /// accepted `PUT /api/v1/assistant` while ignoring `leader_order`.
    static func expectedServerOrder(current: [String], requested: [String]) -> [String] {
        guard !current.isEmpty else { return current }
        let present = Set(current)
        var out: [String] = []
        out.reserveCapacity(current.count)
        var placed = Set<String>()
        for id in requested where present.contains(id) && placed.insert(id).inserted {
            out.append(id)
        }
        for id in current where placed.insert(id).inserted {
            out.append(id)
        }
        return out
    }
}

/// Optimistic serialized writer for pinned Persona direction order (`leader_order`, #26887).
/// Mirrors `ConversationArrange` and web `leader-order-save.ts`: a move shows at once, writes run
/// sequentially in invocation order, stale answers never overwrite newer optimistic moves, and a failed
/// or unsupported write rolls back to the hub's authoritative order.
@MainActor @Observable final class LeaderOrderArrange {
    static let shared = LeaderOrderArrange()

    enum Outcome: Equatable { case saved, superseded }

    struct Pending: Equatable {
        var scope: String
        var order: [String]
    }

    private(set) var pending: Pending?
    @ObservationIgnored private var revision = 0
    @ObservationIgnored private var tail: Task<Void, Never>?

    /// The leader order `scope`'s sidebar shows: a pending optimistic move, or the hub's saved leaders.
    func shown(in scope: String, saved: [String]?) -> [String] {
        if let pending, pending.scope == scope { return pending.order }
        return saved ?? []
    }

    /// Drops any pending optimistic direction order in `scope` when a direction role change replaces the roster.
    func clearPending(in scope: String) {
        if pending?.scope == scope { pending = nil }
    }

    /// Shows `order` optimistically and persists it via `put` after any earlier in-flight writes settle.
    /// `currentSaved` reads the last hub-acknowledged leader list right before `put` runs so an older hub
    /// that ignores `leader_order` and returns the unchanged list is detected cleanly.
    @discardableResult
    func save(_ order: [String], in scope: String,
              currentSaved: @escaping @MainActor () -> [String]? = { nil },
              put: @escaping @MainActor ([String]) async throws -> [String]?,
              keep: @escaping @MainActor ([String]) -> Void) async throws -> Outcome {
        revision += 1
        let mine = revision
        pending = Pending(scope: scope, order: order)
        let previous = tail
        let write = Task { () async throws -> [String] in
            await previous?.value
            let prior = currentSaved()
            let answer = try await put(order)
            guard let answer else {
                if !order.isEmpty { throw ConversationOrderUnsupported() }
                return []
            }
            if let prior, LeaderOrder.expectedServerOrder(current: prior, requested: order) != prior, answer == prior {
                throw ConversationOrderUnsupported()
            }
            return answer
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
}

extension AppModel {
    /// A direction row dropped in the sidebar (`List.onMove` over `shown`).
    func moveLeader(in shown: [String], from offsets: IndexSet, to destination: Int) {
        guard let move = LeaderOrder.move(in: shown, from: offsets, to: destination),
              let order = LeaderOrder.afterMove(shown, saved: assistantLeaders, from: move.from, to: move.to) else { return }
        Haptics.tap()
        Task { await saveLeaderOrder(order) }
    }

    /// Move Up (`by` -1) / Move Down (`by` 1) from a pinned direction row's context menu.
    func stepLeader(_ id: String, by step: Int, in shown: [String]) {
        guard let order = LeaderOrder.afterStep(shown, saved: assistantLeaders, id: id, by: step) else { return }
        Haptics.tap()
        Task { await saveLeaderOrder(order) }
    }

    /// Saves `order` through `LeaderOrderArrange` and rolls back with restrained feedback on failure or
    /// when talking to an older hub that does not persist `leader_order`.
    @discardableResult
    func saveLeaderOrder(_ order: [String]) async -> Bool {
        guard let api else { return false }
        do {
            return try await LeaderOrderArrange.shared.save(order, in: conversationOrderScope, currentSaved: { [weak self] in
                guard let self, self.showsPage(of: api) else { return nil }
                return self.savedAssistantLeaders
            }, put: { order in
                try await api.setAssistant(APIClient.AssistantConfigBody(leaderOrder: order)).leaders
            }, keep: { [weak self] answer in
                self?.keepLeaderOrder(answer, from: api)
            }) == .saved
        } catch {
            if showsPage(of: api) { await refreshAssistant() }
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

/// Move Up / Move Down for a pinned direction row in the Assistant sidebar (#26887).
/// Reuses the same labels, icons, and disabled-at-boundary behavior as `ConversationOrderMenu`.
struct LeaderOrderMenu: View {
    @Environment(AppModel.self) private var model
    let id: String
    let shown: [String]

    var body: some View {
        if shown.count >= 2, let at = shown.firstIndex(of: id) {
            Section {
                Button { model.stepLeader(id, by: -1, in: shown) } label: {
                    Label("Move Up", systemImage: Theme.Icon.up)
                }
                .disabled(at == shown.startIndex)
                Button { model.stepLeader(id, by: 1, in: shown) } label: {
                    Label("Move Down", systemImage: Theme.Icon.down)
                }
                .disabled(at == shown.index(before: shown.endIndex))
            }
        }
    }
}
