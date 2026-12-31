#if os(iOS)
import Foundation
import PersonaAssistant

/// Only the item's manager can offer an existing conversation. A search hit is never an offer.
nonisolated struct InboxHandOffPage: Decodable, Sendable {
    nonisolated struct Address: Codable, Equatable, Sendable {
        var machine_id: String
        var session_id: String

        init(_ key: SessionKey) {
            machine_id = key.machineID
            session_id = key.sessionID
        }
    }

    nonisolated struct Chat: Decodable, Sendable {
        var machine_id: String
        var session_id: String
        var title: String
        var active_at: Date?
        var reason: String?

        func row(group: String, unavailable: Bool) -> InboxDestination {
            let key = SessionKey(group: group, machineID: machine_id, sessionID: session_id)
            return InboxDestination(id: key, title: title, active: active_at,
                                    reason: unavailable ? (reason ?? "unknown") : reason)
        }
    }

    nonisolated struct Offers: Decodable, Sendable {
        var targets: [Address]
        var more: Int
        var conversations: [Chat]?
        var more_conversations: Int?

        func permits(_ key: SessionKey) -> Bool { more > 0 || targets.contains(Address(key)) }
    }

    let item: InboxItem
    let offers: Offers
    let unavailable: [Chat]

    nonisolated enum CodingKeys: String, CodingKey { case handoff, handoff_unavailable }

    init(from decoder: Decoder) throws {
        item = try InboxItem(from: decoder)
        let c = try decoder.container(keyedBy: CodingKeys.self)
        offers = try c.decode(Offers.self, forKey: .handoff)
        unavailable = try c.decodeIfPresent([Chat].self, forKey: .handoff_unavailable) ?? []
    }

    func chats(group: String, pins: [String]) -> [InboxDestination] {
        let live = (offers.conversations ?? []).map { $0.row(group: group, unavailable: false) }
        let blocked = unavailable.map { $0.row(group: group, unavailable: true) }
        return InboxDestination.ordered(live + blocked, pins: pins, pinID: { $0.sessionID })
    }
}

nonisolated struct InboxDestination: Identifiable, Sendable {
    let id: SessionKey
    var title: String
    var active: Date?
    var reason: String?
    var agent: Session?
    var machine: String?
    var pinned = false
    var hit: AssistantSearchAnswer.Hit?

    var explanation: String? {
        switch reason {
        case nil: nil
        case "archived": String(localized: "Archived")
        case "stopped": String(localized: "Stopped")
        case "read_only": String(localized: "Read Only")
        default: String(localized: "Unavailable")
        }
    }

    /// Use the manager's default stamp only for an absent stamp. A retired manager is never the default.
    static func owner(_ stamp: String?, defaultID: String?) -> String {
        if let stamp, !stamp.isEmpty { return stamp }
        return defaultID ?? ""
    }

    static func agent(_ s: Session, machine: Machine?, owner: String, defaultID: String?,
                      offers: InboxHandOffPage.Offers) -> Self? {
        guard let machine, !machine.isPending, machine.ref == s.machineRef,
              Self.owner(machine.manager, defaultID: defaultID) == owner,
              Self.owner(s.manager, defaultID: defaultID) == owner,
              !s.machineID.isEmpty, !s.sessionID.isEmpty, !s.assistant, !s.isAgentIntroduced,
              s.deleted != true, s.hiddenByDirectory != true, (s.foldedUnder ?? "").isEmpty,
              s.capabilities?.read ?? !s.hasSource else { return nil }
        let reason: String?
        let readOnly = s.readOnlyReason ?? ""
        let cause = s.capabilities?.stopCause ?? ""
        if s.archived == true {
            reason = "archived"
        } else if ["user", "exit", "resume_failed", "compact_failed"].contains(cause)
                    || s.turnErrorKind == "stopped" || readOnly == "stopped" || readOnly == "agent_stopped"
                    || readOnly.hasPrefix("Agent 已停止") // i18n-ignore: legacy node read_only_reason
                    || (cause.isEmpty && s.isStopped && s.capabilities?.terminal == true) {
            reason = "stopped"
        } else if !s.canSend || !readOnly.isEmpty {
            reason = "read_only"
        } else {
            guard machine.online, s.status != .offline, s.state != .offline, offers.permits(s.key) else { return nil }
            reason = nil
        }
        return Self(id: s.key, title: s.displayTitle, active: s.updatedAt, reason: reason, agent: s, machine: machine.title)
    }

    /// A blocked duplicate wins even if another page still reports the session as writable.
    static func ordered(_ input: [Self], pins: [String], pinID: (SessionKey) -> String) -> [Self] {
        let pinned = Set(pins)
        var byKey: [SessionKey: Self] = [:]
        for var row in input where !row.id.machineID.isEmpty && !row.id.sessionID.isEmpty {
            if let old = byKey[row.id], old.reason != nil ||
                (row.reason == nil && (old.active ?? .distantPast) >= (row.active ?? .distantPast)) { continue }
            row.pinned = pinned.contains(pinID(row.id))
            byKey[row.id] = row
        }
        let recent = byKey.values.sorted {
            let a = $0.active ?? .distantPast, b = $1.active ?? .distantPast
            return a == b ? $0.id.path < $1.id.path : a > b
        }
        return ConversationOrder.sorted(recent, by: pins) { pinID($0.id) }
    }

    static func listed(_ rows: [Self], more: Bool, query: String = "", chats: AssistantSearchAnswer? = nil,
                       agents: Set<SessionKey> = []) -> [Self] {
        let q = query.trimmingCharacters(in: .whitespacesAndNewlines)
        if !more || q.isEmpty {
            let visible = rows.filter { $0.pinned || $0.reason == nil }
            return more ? Array(visible.dropFirst(5)) : Array(visible.prefix(5))
        }
        let terms = q.split(whereSeparator: \.isWhitespace).map(String.init)
        let results = Dictionary((chats?.results ?? []).map {
            (SessionKey(machineID: $0.machineID, sessionID: $0.sessionID), $0)
        }, uniquingKeysWith: { first, _ in first })
        return rows.compactMap { row in
            let key = SessionKey(machineID: row.id.machineID, sessionID: row.id.sessionID)
            let match = results[key]
            guard match != nil || agents.contains(row.id) || row.title.localizedCaseInsensitiveContains(q)
                    || row.machine?.localizedCaseInsensitiveContains(q) == true
                    || row.agent?.matchesScope(.all, terms: terms) == true else { return nil }
            var found = row
            found.hit = match?.hits.first
            if match?.archived == true { found.reason = "archived" }
            return found
        }
    }
}

extension APIClient {
    func handOffPage(_ id: String) async throws -> InboxHandOffPage {
        try await getDecodedOffMain("/api/v1/inbox/" + id, query: ["handoff_conversations": "all", "handoff_resume": "1"])
    }

    func handOffAgents() async throws -> [Session] {
        var rows: [Session] = []
        var cursor: String?
        var seen = Set<String>()
        repeat {
            try Task.checkCancellation()
            let page = try await sessionListPage(SessionListQuery(legacy: true), cursor: cursor)
            rows += page.sessions
            guard page.hasMore == true else { break }
            guard let next = page.nextCursor, !next.isEmpty, seen.insert(next).inserted else { throw URLError(.cannotParseResponse) }
            cursor = next
        } while true
        if agentSessionArchives { rows += try await archivedAgents() }
        return rows
    }
}
#endif
