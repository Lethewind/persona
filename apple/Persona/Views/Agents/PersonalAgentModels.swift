import Foundation
import PersonaWire

// Personal agents: the hub's /api/v1/agents/* (server/internal/agents), the gateway's agent-bridge for now. A session
// id is "<source>:<sessionKey>"; bridge keys contain "/" and ":", so ids are fully percent-encoded in paths.

nonisolated struct PersonalAgentSession: Codable, Identifiable, Hashable, Sendable {
    var id: String
    var source: String
    var sessionKey: String
    var accountId: String?
    var provider: String
    var title: String
    var kind: String?
    var canSend: Bool
    var unreadCount: Int
    var rankTimeMs: Int64
    var parentSessionKey: String?
    var hasAvatar: Bool?
    var avatarVersion: String?
    /// The latest message as the source lists it, and whether the user sent it; nil from a source that sends neither.
    var previewText: String?
    var previewIsMine: Bool?
    /// When the user pinned it at the source; nil or 0: not pinned there.
    var onTopRankTimeMs: Int64?
    /// What is left of the account's allowance at its service (`PersonalAgentCharge` draws it); nil from a source without.
    var quota: PersonalAgentQuota?
    /// The model the conversation last used, as its source saw it; nil from a source that does not say.
    var model: String?
    /// What an Orca bot is doing and the chat that is its own (`PersonalAgentBot`); nil for every other row, from an older
    /// hub, and for an object this version cannot read.
    var bot: PersonalAgentBot?

    var rankTime: Date { Date(timeIntervalSince1970: Double(rankTimeMs) / 1000) }
}

nonisolated struct PersonalAgentProvider: Codable, Hashable, Sendable {
    var provider: String
    var connection: String?
    var available: Bool?
}

nonisolated struct PersonalAgentAccount: Codable, Hashable, Sendable {
    var accountId: String
    var provider: String
    var displayName: String?
    var status: String?
    var lastError: String?
    var sessionCount: Int?
}

nonisolated struct PersonalAgentSourceStatus: Codable, Hashable, Sendable {
    var source: String
    /// The extension contributing the source (its account pages open from a conversation's settings); nil from an
    /// older hub or for a bot endpoint.
    var `extension`: String?
    var enabled: Bool
    var error: String?
    /// Why a reachable source has nothing to list yet: "missing" / "disabled" / "no_accounts" (agents.Setup*).
    var setup: String?
    var providers: [PersonalAgentProvider]?
    var accounts: [PersonalAgentAccount]?

    /// What to do so this source lists agents, for an empty list; nil when it is set up.
    var setupHint: String? {
        switch setup {
        case "missing": return String(localized: "This Lark gateway version has no personal agents yet. Upgrade the Lark gateway and try again.")
        case "disabled": return String(localized: "The extension that provides personal agents hasn't turned them on. Turn them on as its instructions say, then restart.")
        case "no_accounts": return String(localized: "No personal agent account connected yet: add Cue or Grok Bot in the Lark gateway's settings")
        default: return nil
        }
    }
}

/// One block of a message. Unknown types keep their raw JSON so they can be shown as a summary, not dropped.
nonisolated struct PersonalAgentBlock: Decodable, Hashable, Sendable {
    var type: String
    var text: String?
    var name: String?
    var status: String?
    var summary: String?
    var emoji: String?
    /// An attachment's kind ("image", a MIME type, "file") and address; only an https:// one is ever used
    /// (`PersonalAgentAttachment`).
    var kind: String?
    var url: String?
    var raw: JSONValue

    private enum Keys: String, CodingKey { case type, text, name, status, summary, emoji, kind, url }

    init(from decoder: Decoder) throws {
        raw = try JSONValue(from: decoder)
        let c = try decoder.container(keyedBy: Keys.self)
        type = (try? c.decode(String.self, forKey: .type)) ?? "unknown"
        text = try? c.decode(String.self, forKey: .text)
        name = try? c.decode(String.self, forKey: .name)
        status = try? c.decode(String.self, forKey: .status)
        summary = try? c.decode(String.self, forKey: .summary)
        emoji = try? c.decode(String.self, forKey: .emoji)
        kind = try? c.decode(String.self, forKey: .kind)
        url = try? c.decode(String.self, forKey: .url)
    }

    init(text: String) {
        type = "text"; self.text = text; raw = .object(["type": .string("text"), "text": .string(text)])
    }
}

/// What an `attachment` block shows (#31778; the web's `blockView`, the same rules): a picture when its kind is an image
/// and its address a safe https:// one, else its file name alone. A source may put a whole path on its computer in
/// `name`; only its last part is shown, and the block's JSON never is.
nonisolated struct PersonalAgentAttachment: Equatable, Sendable {
    /// The file name to show; "" when the block names none (the view says "Attachment").
    var name: String
    var isImage: Bool
    /// The address, only when it is an absolute https:// URL with a host and no credentials.
    var url: String?

    init(name: String, isImage: Bool, url: String?) {
        self.name = name
        self.isImage = isImage
        self.url = url
    }

    init(_ block: PersonalAgentBlock) {
        url = Self.safeURL(block.url)
        isImage = Self.isImageKind(block.kind)
        name = Self.displayName(block.name, url: url)
    }

    /// `raw` when it is an absolute https:// address with a host and no user or password; nil for javascript:, data:,
    /// file:, http:, relative and malformed ones.
    static func safeURL(_ raw: String?) -> String? {
        guard let trimmed = raw?.trimmingCharacters(in: .whitespacesAndNewlines), !trimmed.isEmpty,
              let c = URLComponents(string: trimmed), c.scheme?.lowercased() == "https",
              let host = c.host, !host.isEmpty, c.user == nil, c.password == nil, let url = c.url
        else { return nil }
        return url.absoluteString
    }

    static func isImageKind(_ kind: String?) -> Bool {
        let k = (kind ?? "").trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        return k == "image" || k.hasPrefix("image/")
    }

    /// The last part of `name` (either slash), else of the safe address's path; control characters dropped, at most
    /// 200 characters.
    static func displayName(_ name: String?, url: String?) -> String {
        func base(_ s: String) -> String {
            s.split(whereSeparator: { $0 == "/" || $0 == "\\" }).last.map(String.init) ?? ""
        }
        func clean(_ s: String) -> String {
            String(String(s.unicodeScalars.filter { $0.value >= 0x20 && $0.value != 0x7f })
                .trimmingCharacters(in: .whitespacesAndNewlines).prefix(200))
        }
        let own = clean(base(name ?? ""))
        if !own.isEmpty { return own }
        guard let url, let path = URLComponents(string: url)?.percentEncodedPath else { return "" }
        return clean(base(path.removingPercentEncoding ?? path))
    }
}

nonisolated struct PersonalAgentLocal: Codable, Hashable, Sendable {
    var clientId: String?
    var status: String?
    var error: String?
}

nonisolated struct PersonalAgentMessage: Decodable, Identifiable, Hashable, Sendable {
    var externalId: String
    var role: String
    var blocks: [PersonalAgentBlock]
    var createTimeMs: Int64?
    var position: Int?
    var local: PersonalAgentLocal?

    var id: String { externalId }
    var plainText: String { blocks.compactMap(\.text).joined(separator: "\n") }
}

nonisolated struct PersonalAgentPage: Decodable, Sendable {
    var session: PersonalAgentSession?
    var messages: [PersonalAgentMessage]
    var hasMore: Bool
    var nextCursor: String?
}

nonisolated struct PersonalAgentOutboxEntry: Decodable, Hashable, Sendable {
    var clientId: String
    var sessionId: String
    var status: String // sending, sent, failed, deleted
    var error: String?
    var attempts: Int?
}

nonisolated struct PersonalAgentSendResult: Decodable, Sendable {
    var outbox: PersonalAgentOutboxEntry
    var duplicate: Bool?
}

extension APIClient {
    nonisolated static func agentPath(_ id: String) -> String {
        var allowed = CharacterSet.alphanumerics
        allowed.insert(charactersIn: "-._~")
        return "/api/v1/agents/sessions/" + (id.addingPercentEncoding(withAllowedCharacters: allowed) ?? id)
    }

    private struct AgentSources: Decodable { var sources: [PersonalAgentSourceStatus] }
    private struct AgentSessions: Decodable { var sessions: [PersonalAgentSession] }
    private struct AgentHidden: Decodable { var sessions: [PersonalAgentSession]? }
    private struct AgentSend: Encodable { var clientId: String; var text: String }

    func personalAgentSources() async throws -> [PersonalAgentSourceStatus] {
        try await get("/api/v1/agents", as: AgentSources.self).sources
    }

    func personalAgentListPage(_ query: SessionListQuery, cursor: String? = nil, since: String? = nil, limit: Int? = nil) async throws -> SessionListPage<PersonalAgentSession> {
        if query.legacy {
            return SessionListPage(sessions: try await personalAgentSessions(), remove: [], hasMore: nil, nextCursor: nil, revision: nil, total: nil)
        }
        let blocks = (bots ?? Self.bots) as? BotBlocks
        let asked = blocks?.ask(page: cursor, of: .rows(group))
        var parameters = query.parameters
        if let limit { parameters["limit"] = String(limit) }
        if let cursor { parameters["cursor"] = cursor }
        if let since { parameters["since"] = since }
        var data = try await request("GET", "/api/v1/agents/sessions", query: parameters)
        // Older personal-agent routes interpret q as a transcript search and return items rather than sessions.
        if let raw = try? JSON.decoder.decode(JSONValue.self, from: data), raw["revision"] == nil, raw["sessions"] == nil, raw["items"] != nil {
            data = try await request("GET", "/api/v1/agents/sessions")
        }
        let response = data
        let page = try await Task.detached(priority: .userInitiated) {
            try JSON.decoder.decode(SessionListPage<PersonalAgentSession>.self, from: response)
        }.value
        if let blocks, let asked { blocks.hear(rows: page.sessions.map { BotWord($0, group: group) }, next: page.nextCursor, group: group, asked: asked) }
        return page
    }

    /// One row by its id, as the hub has it now, whether or not a list has it.
    @discardableResult func personalAgentRow(_ id: BotRowID) async throws -> PersonalAgentSession {
        struct Answer: Decodable { var session: PersonalAgentSession }
        let blocks = (bots ?? Self.bots) as? BotBlocks
        let asked = blocks?.ask()
        let row = try await get(Self.agentPath(id.rawValue), as: Answer.self).session
        guard row.id == id.rawValue else { throw BotChatError.mismatch }
        if let blocks, let asked { blocks.hear([BotWord(row, group: group)], group: group, asked: asked) }
        return row
    }

    /// Every row at once: what a view reads that searches, pins, groups, sorts or filters them itself, and what Siri lists.
    func personalAgentSessions() async throws -> [PersonalAgentSession] {
        let blocks = (bots ?? Self.bots) as? BotBlocks
        let asked = blocks?.ask()
        let rows = try await get("/api/v1/agents/sessions", as: AgentSessions.self).sessions
        if let blocks, let asked { blocks.hear(rows.map { BotWord($0, group: group) }, group: group, asked: asked) }
        return rows
    }

    func personalAgentMessages(_ id: String, cursor: String? = nil, limit: Int = 30) async throws -> PersonalAgentPage {
        var q = ["limit": String(limit)]
        if let cursor { q["cursor"] = cursor }
        return try await getDecodedOffMain(Self.agentPath(id) + "/messages", query: q, as: PersonalAgentPage.self)
    }

    /// Same clientId again is safe: the hub answers the first result with duplicate=true and sends nothing.
    func sendPersonalAgent(_ id: String, clientId: String, text: String) async throws -> PersonalAgentSendResult {
        try await post(Self.agentPath(id) + "/messages", body: AgentSend(clientId: clientId, text: text),
                       timeout: 60, as: PersonalAgentSendResult.self)
    }

    func markPersonalAgentRead(_ id: String) async throws {
        try await post(Self.agentPath(id) + "/read")
    }

    /// Remove from List (docs/protocol/protocol.md "Removing a personal Agent from the list"): Persona's own, the source
    /// keeps the conversation and a new message brings it back.
    func hidePersonalAgent(_ id: String) async throws {
        try await post(Self.agentPath(id) + "/hide")
    }

    func unhidePersonalAgent(_ id: String) async throws {
        try await post(Self.agentPath(id) + "/unhide")
    }

    /// The removed conversations the sources still list and that got nothing new since.
    func hiddenPersonalAgents() async throws -> [PersonalAgentSession] {
        try await get("/api/v1/agents/hidden", as: AgentHidden.self).sessions ?? []
    }
}
