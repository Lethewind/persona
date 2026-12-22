import Foundation
#if canImport(PersonaAgentSwitch)
import PersonaAgentSwitch
#endif

extension AppModel {
    /// Sends a model picked while the session works (#38346, `SessionModes.queuedPick`; docs/protocol/protocol.md
    /// "Queuing a model change"): it waits for the turn to end, or the one that waits goes. The row draws the answer
    /// until the hub's next list says otherwise: the waiting pick, or the model itself when the session was at rest and
    /// took it at once. Returns whether the node took it.
    @discardableResult
    func applyQueuedPick(_ key: SessionKey, _ pick: SessionModes.QueuedPick) async -> Bool {
        if pick == .keep { return true }
        guard allowSend(key), let api = api(key.group) else { return false }
        do {
            switch pick {
            case .keep:
                return true
            case .queue(let id, let effort):
                #if canImport(PersonaAgentSwitch)
                // an engine switch that waits for the next message gives way to the model picked now, as a pick at rest
                if agentSwitch.viewState(for: key)?.canCancel == true { _ = await cancelAgentSwitch(key) }
                #endif
                let answer = try await api.queueModel(key, model: id, effort: effort)
                patchListedSession(key) { row in
                    if answer == .queued {
                        row.pendingModel = QueuedModel(model: id, effort: effort)
                        return
                    }
                    row.pendingModel = nil
                    row.model = id // the node lists the pick until the transcript moves on
                    if row.requestedModel != nil { row.requestedModel = id }
                    if let effort { row.effort = effort }
                }
                if answer == .queued { toast = Toast(String(localized: "Takes effect after this reply")) }
            case .cancel:
                _ = try await api.cancelQueuedModel(key)
                patchListedSession(key) { $0.pendingModel = nil }
            }
            Haptics.success()
            return true
        } catch {
            if let api = error as? APIError, api.userMessage != nil, error.isTimeout {
                toast = Toast(api.localizedDescription, style: .error)
            } else {
                show(error)
            }
            Haptics.error()
            return false
        }
    }
}
