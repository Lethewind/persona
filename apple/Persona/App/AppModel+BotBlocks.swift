import Foundation
import PersonaWire

// What follows from a bot being blocked on its computer, and from it no longer being (`BotBlocks`, #50237).
extension AppModel {
    /// At launch, before anything saved is read back.
    func followBotBlocks() {
        botBlocks.account = { [weak self] in self?.phoneAccount(in: $0) }
        botBlocks.listed = { [weak self] key in
            guard let self, !self.chatSubscriptions.retainedSessionKeys.contains(key) else { return false }
            return self.sessionsByMachineNow[key.machineRef]?.contains { $0.key == key } == true
        }
        botBlocks.card = { [weak self] uid in self?.interactionStore.interactions[uid] }
        botBlocks.changed = { [weak self] in self?.botBlocksChanged($0) }
        botBlocks.read = { [weak self] bot in
            guard let api = self?.api(bot.group) else { return false }
            return await BotDirectory.shared.read(bot, api: api) // each page tells `botBlocks` (`personalAgentListPage`)
        }
        botBlocks.readRow = { [weak self] row, group in
            do { _ = try await self?.api(group)?.personalAgentRow(row) } catch { return (error as? APIError)?.status != 404 }
            return true
        }
    }

    private func botBlocksChanged(_ change: BotBlocks.Change) {
        for case .chat(let key) in change.shut {
            chatSubscriptions.stopReading(key, in: self)
            stopOutbox(key)
        }
        withholdBlocked()
        if links.contains(where: { $0.fleet != nil }) { LiveActivityController.shared.apply(mergedFleet()) }
        guard change.lifted else { return }
        // Nothing the user wrote goes by itself. What was taken out is read anew: a card is answered again only as the hub gives it.
        for group in change.groups { Task { await readCards(group) } }
        for case .chat(let key) in change.opened where latest(key)?.isWithheld == true {
            Task { await refreshSessionDetail(key, force: true) }
        }
    }

    /// Takes what a blocked bot's chats say out of the lists and cards held now.
    private func withholdBlocked() {
        let open = sessionsByMachineNow.filter { $0.value.contains { !$0.isWithheld && botBlocks.shuts(chat: $0.key) } }
        if !open.isEmpty { applySessions(open, complete: false) } // which withholds what is shut
        var cards = interactionStore.interactions
        for (uid, card) in cards { cards[uid] = withholdingBlocked(card, toldAt: interactionStore.interactionSourceObservedAt[uid] ?? .distantPast) }
        guard cards != interactionStore.interactions else { return }
        interactionStore.interactions = cards
        summariesChanged()
    }

    var withheldCards: Set<String> { Set(interactionStore.interactions.values.lazy.filter(\.isWithheld).map(\.uid)) }

    /// The Live Activity's row of a shut chat: its bot and that Orca takes it from here. Its place and the counts are the hub's.
    func withholdingBlocked(_ fleet: FleetState, group: String) -> FleetState {
        guard !botBlocks.subjects.isEmpty else { return fleet }
        return fleet.withholding(saying: BotBlocked.words) { item in
            guard let id = item.key.map({ SessionKey(group: group, machineID: $0.machine, sessionID: $0.session) }), botBlocks.shuts(chat: id) else { return nil }
            return latest(id)?.botName ?? String(localized: "Agent")
        }
    }

    /// How a notification that comes while the app is in front shows. One about a shut chat was sent before the block and says
    /// what is no longer said here: it does not show, and its card waits in the lists as before.
    func presentation(of key: SessionKey?, urgent: Bool) -> ForegroundPresentation {
        .of(key: key, visible: visibleSession, quiet: key.map { isQuiet($0) || botBlocks.shuts(chat: $0) } ?? false, urgent: urgent)
    }

    private func readCards(_ group: String) async {
        let asked = Date.now
        guard let cards = try? await api(group)?.interactions() else { return } // the next connection reads them
        replaceInteractions(group, cards, askedAt: asked)
        summariesChanged()
    }

    /// Session rows as they may be shown: a shut chat's without what it says.
    func withholdingBlocked(_ rows: [Session]) -> [Session] {
        guard !botBlocks.subjects.isEmpty else { return rows }
        return rows.map { row in
            guard !row.isWithheld, botBlocks.shuts(chat: row.key) else { return row }
            var row = row
            row.withhold()
            return row
        }
    }

    /// `toldAt`: when the hub told the card like this; the distant past for one from the last run.
    func withholdingBlocked(_ card: Interaction, toldAt: Date) -> Interaction {
        !card.isWithheld && botBlocks.shuts(card, toldAt: toldAt) ? card.withheld() : card
    }

    /// One page of a hub's sessions. A chat that was shut for its own opens by the answer that has it, and by no row the app had.
    func sessionPage(_ query: SessionListQuery, cursor: String?, since: String?, of api: APIClient) async throws -> SessionListPage<Session> {
        let asked = botBlocks.ask(page: cursor, of: .sessions(api.group))
        let page = try await api.sessionListPage(query, cursor: cursor, since: since)
        botBlocks.hear(page: page.sessions, next: page.nextCursor, group: api.group, asked: asked)
        return page
    }

    /// Stops what waits here for a blocked bot's chat. It stays, for the user to send, copy or delete (`stopForBlockedBot`).
    func stopOutbox(_ key: SessionKey) {
        guard let store = existingChat(key) else { return }
        var stopped: [PendingMessage] = []
        for i in store.pending.indices where store.pending[i].state == .waiting {
            store.pending[i].stopForBlockedBot()
            store.settleSendFeedback(store.pending[i].id, state: .failed)
            stopped.append(store.pending[i])
        }
        guard !stopped.isEmpty else { return }
        saveSent()
        for message in stopped where message.mayHaveArrived == true { Task { await askAboutFailed(key, message.id) } }
    }

    /// Words written away from the chat's page (a notification's Reply) that its blocked bot did not get: they stay as its draft.
    func keepAsDraft(_ words: String, for key: SessionKey) {
        let draft = drafts[key] ?? ""
        setDraft(draft.isEmpty ? words : draft + "\n" + words, for: key)
    }

    /// What the user wrote for `key` here and did not send, or is not known to have arrived: to take along to Orca.
    func unsentWords(_ key: SessionKey) -> [BotUnsentWords] {
        let draft = (drafts[key] ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        let failed = (existingChat(key)?.pending ?? []).filter { $0.state == .failed && !$0.text.isEmpty }
        return (draft.isEmpty ? [] : [BotUnsentWords(id: "draft", text: draft, state: .draft)])
            + failed.map { BotUnsentWords(id: $0.id.uuidString, text: $0.text, state: $0.mayHaveArrived == true ? .unknown : .unsent) }
    }
}

/// Words of the user's that stay on this device while their bot is blocked.
nonisolated struct BotUnsentWords: Identifiable, Hashable, Sendable {
    enum State: Hashable, Sendable { case draft, unsent, unknown }
    let id: String
    let text: String
    let state: State
}
