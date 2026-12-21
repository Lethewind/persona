import Foundation
import PersonaWire

/// Display provenance is independent of the model input role. Raw additive metadata is retained in `Item.source`
/// so a newer server's unknown fields or kind cannot make an older Apple client drop the transcript.
nonisolated struct MessageSource: Hashable, Sendable {
    var kind: String
    var conversationID: String?
    var title: String?
    var ownerSubscribed = false
    var ownerQuoted = false

    var ownerVisible: Bool { ownerSubscribed || ownerQuoted }
    var isCollaborationRole: Bool { kind == "supervision" }

    var identity: String { kind + "|" + (conversationID ?? title ?? "") }
    var automated: Bool { kind != "conversation" }

    var name: String {
        if let title, !title.isEmpty, title != "Persona" { return title }
        switch kind {
        case "conversation": return String(localized: "Conversation [Message Source]")
        case "patrol": return String(localized: "Patrol [Message Source]")
        case "followup": return String(localized: "Follow-up [Message Source]")
        case "scheduled_task": return String(localized: "Sent by a scheduled task")
        case "supervision": return String(localized: "Supervision [Message Source]")
        case "notice": return String(localized: "Task Notifications")
        case "extension": return String(localized: "Extension [Integrations]")
        // A batch from a recorded meeting the session attends (#2981); its title is the meeting's name when it has one.
        case "meeting": return String(localized: "Meeting [Message Source]")
        default: return String(localized: "System [Message Source]")
        }
    }

    var displayLabel: String {
        let name = name
        return isCollaborationRole && !name.hasPrefix("@") ? "@" + name : name
    }
    var origin: String? {
        guard kind == "conversation", let title, !title.isEmpty else { return nil }
        return String(localized: "From conversation “\(title)” [Message Source]")
    }

    /// The compact header for a source that reaches the main conversation's timeline.
    func compactLabel(_ item: Item) -> String? {
        switch kind {
        case "notice":
            if inboxForwardFallback(item) != nil {
                let task = name.hasPrefix("Task ") ? String(name.dropFirst("Task ".count)) : name
                return Self.inboxForwardLabel(task)
            }
            return displayLabel
        case "patrol", "extension": return displayLabel
        case "followup":
            let state = Injected.of(item)?.state
            // These inputs resume the owner's own turn.
            return state == "limit_continue" || state == "wake" ? nil : displayLabel
        default: return nil
        }
    }

    static func inboxForwardLabel(_ task: String) -> String {
        String(localized: "Inbox") + " · " + task
    }

    struct InboxForwardFallback {
        var taskID: String
        var inboxItemID: String?
    }

    /// The hub's fallback transcript and feed audit describe the same event. The task and Inbox IDs occur in
    /// the hub-written header, above the external payload. Compacted events can omit the Inbox ID.
    func inboxForwardFallback(_ item: Item) -> InboxForwardFallback? {
        let prefix = "Inbox auto-forward fallback for task \""
        guard kind == "notice", let raw = item.text, raw.contains(prefix) else { return nil }
        let lines = HubNaming.stripLeadingContextBlocks(raw).prefix(4096).split(separator: "\n", omittingEmptySubsequences: false)
        guard let header = lines.first, header.hasPrefix(prefix), header.hasSuffix(")"),
              let taskStart = header.range(of: "\" (", options: .backwards) else { return nil }
        let taskID = header[taskStart.upperBound...].dropLast()
        guard !taskID.isEmpty, !taskID.contains(where: \.isWhitespace) else { return nil }
        let idPrefix = "inbox_item_id: "
        let fields = lines.drop(while: { $0 != "<persona-untrusted-inbox-event>" }).dropFirst()
        let idField = fields.first?.hasPrefix("source: ") == true ? fields.dropFirst().first : nil
        let id = idField.flatMap { $0.hasPrefix(idPrefix) ? Self.clean(String($0.dropFirst(idPrefix.count))) : nil }
        return InboxForwardFallback(taskID: String(taskID), inboxItemID: id)
    }

    static func of(_ item: Item) -> MessageSource? {
        guard item.role == "user", item.kind == .text else { return nil }
        if let value = item.source, let source = decode(value) { return source }
        // Only unmarked runtime input is text-inferred. Explicit injected metadata still carries server provenance.
        let inferText = item.clientMsgID == nil && item.from == nil
        if inferText {
            let persisted = metadata(item.text ?? "")
            if persisted.found { return persisted.source }
        }
        if let injected = Injected.of(item) {
            if injected.kind == "followup" {
                return MessageSource(kind: injected.state == "daily" || injected.state == "interval" ? "patrol" : "followup",
                                     title: clean(injected.title))
            }
            if injected.kind == "system", injected.state == "supervise" {
                return MessageSource(kind: "supervision", title: nil)
            }
        }
        guard inferText else { return nil }
        return legacy(item.text ?? "")
    }

    /// What is shown and copied, without the model-only delivery envelope. Parsed once by the text memo.
    static func body(_ item: Item) -> String {
        if let injected = Injected.of(item), injected.kind == "followup" {
            return injected.detail.flatMap { $0.isEmpty ? nil : $0 } ?? injected.line
        }
        return legacyBody(item.cutText)
    }

    private static func decode(_ value: JSONValue) -> MessageSource? {
        guard let kind = clean(string(value["kind"])) else { return nil }
        return MessageSource(kind: kind, conversationID: clean(string(value["conversation_id"])),
                             title: clean(string(value["title"])), ownerSubscribed: value["owner_subscribed"]?.bool == true,
                             ownerQuoted: value["owner_quoted"]?.bool == true)
    }

    /// JSONValue.string deliberately coerces numbers/bools for generic UI; provenance requires actual strings.
    private static func string(_ value: JSONValue?) -> String? {
        guard let value, case .string(let text) = value else { return nil }
        return text
    }

    private static func clean(_ text: String?) -> String? {
        text.map { $0.trimmingCharacters(in: .whitespacesAndNewlines) }.flatMap { $0.isEmpty ? nil : $0 }
    }

    private static let memo = TextMemo<MessageSource?>(limit: 1024)
    private static let bodyMemo = TextMemo<String>(limit: 1024)
    private static let titleAttribute = try! NSRegularExpression(pattern: #"\btitle="([^"]*)""#)
    private static let relayLine = try! NSRegularExpression(
        pattern: #"^这条消息不是用户本人发的，是 Persona 的另一段对话（([A-Za-z0-9._-]{1,128})）用 conversation_(?:send|new) 发来的，第 \d+ 跳（最多 \d+ 跳）。\n按里面说的做。要把结果告诉那段对话就用 conversation_send 发回 ([A-Za-z0-9._-]{1,128})；只是确认收到就不要回，免得两段对话来回发。$"#) // i18n-ignore: complete canonical relay envelope, including matching sender/reply ids
    private static let supervisionHead = try! NSRegularExpression(
        pattern: #"^📋 督办：你派出去的任务有 \d+ 个要你处理\n（这是 Persona 的督办消息，不是用户发的。[^\n]*）(?:\n|$)"#) // i18n-ignore: exact legacy supervision envelope

    private struct Metadata: Sendable {
        var found: Bool
        var source: MessageSource?
    }
    private static let metadataMemo = TextMemo<Metadata>(limit: 1024)
    private static let strippedMemo = TextMemo<String>(limit: 1024)

    /// The first persisted block is authoritative even when malformed. The user sentinel must prevent every
    /// downstream legacy classifier from interpreting a pasted relay or scheduled template as automation.
    static func protectsUser(_ text: String) -> Bool {
        let result = metadata(text)
        return result.found && result.source == nil
    }

    /// Whether the input carries the canonical owner-request quote a relayed request adds: a
    /// `<persona-context kind="owner-request" message_id="…">` block directly after a canonical relay context block
    /// (prompts.ParseRelayQuoteID / web `hasOwnerRequestContext`). Such a round carries the owner's own directed words
    /// and stays visible instead of folding as background activity.
    static func hasOwnerRequestContext(_ raw: String) -> Bool {
        let blocks = HubNaming.findLeadingContextBlocks(raw).blocks
        var relay = false
        for block in blocks {
            if relay { return ownerRequestAttrs(block.attributes) }
            let content = block.body.trimmingCharacters(in: .whitespacesAndNewlines)
            guard block.attributes.contains(#"kind="context""#),
                  let titleMatch = titleAttribute.firstMatch(in: block.attributes, range: NSRange(block.attributes.startIndex..., in: block.attributes)),
                  let titleRange = Range(titleMatch.range(at: 1), in: block.attributes),
                  block.attributes[titleRange].hasPrefix("来自对话「"), // i18n-ignore: canonical relay template
                  let match = relayLine.firstMatch(in: content, range: NSRange(content.startIndex..., in: content)),
                  let id = Range(match.range(at: 1), in: content), let reply = Range(match.range(at: 2), in: content),
                  content[id] == content[reply] else { continue }
            relay = true
        }
        return false
    }

    private static let ownerRequestAttrsRe = try! NSRegularExpression(pattern: #"^\s*kind="owner-request"\s+message_id="[^"]*"\s*$"#)

    private static func ownerRequestAttrs(_ attributes: String) -> Bool {
        ownerRequestAttrsRe.firstMatch(in: attributes, range: NSRange(attributes.startIndex..., in: attributes)) != nil
    }

    /// The frame may predate persisted source metadata. When present, only supervision metadata permits parsing it.
    static func permitsSupervisionFrame(_ text: String) -> Bool {
        let result = metadata(text)
        return !result.found || result.source?.isCollaborationRole == true
    }

    static func strippingMetadata(_ text: String) -> String {
        strippedMemo(text) { raw in
            let blocks = HubNaming.findContextBlocks(raw)
            guard !blocks.isEmpty else { return raw }
            let ns = raw as NSString
            var out = ""
            var prev = 0
            var changed = false
            for block in blocks {
                guard block.attributes.contains(#"kind="message-source""#) else { continue }
                out += ns.substring(with: NSRange(location: prev, length: block.start - prev))
                var end = block.end
                while end < ns.length {
                    let c = ns.character(at: end)
                    if c != 0x20 && c != 0x09 && c != 0x0A && c != 0x0D { break }
                    end += 1
                }
                prev = end
                changed = true
            }
            guard changed else { return raw }
            out += ns.substring(from: prev)
            return out
        }
    }

    private static func metadata(_ text: String) -> Metadata {
        metadataMemo(text) { raw in
            for block in HubNaming.findLeadingContextBlocks(raw).blocks {
                if block.attributes.contains(#"kind="message-source""#) {
                    let value = try? JSONDecoder().decode(JSONValue.self, from: Data(block.body.utf8))
                    guard let value, string(value["author"]) != "user" else { return Metadata(found: true, source: nil) }
                    return Metadata(found: true, source: decode(value))
                }
            }
            return Metadata(found: false, source: nil)
        }
    }

    private static func legacy(_ text: String) -> MessageSource? { memo(text) { envelope($0).source } }
    private static func legacyBody(_ text: String) -> String { bodyMemo(text) { envelope(strippingMetadata($0)).body } }

    private static func envelope(_ raw: String) -> (source: MessageSource?, body: String) {
        let ns = raw as NSString
        let (blocks, endUTF16) = HubNaming.findLeadingContextBlocks(raw)
        var relay: MessageSource?
        var kept = ""
        var prev = 0
        for block in blocks {
            let attributes = block.attributes
            let content = block.body.trimmingCharacters(in: .whitespacesAndNewlines)
            var isRelay = false
            if attributes.contains(#"kind="context""#),
               let t = titleAttribute.firstMatch(in: attributes, range: NSRange(attributes.startIndex..., in: attributes)),
               let r = Range(t.range(at: 1), in: attributes),
               let m = relayLine.firstMatch(in: content, range: NSRange(content.startIndex..., in: content)),
               let id = Range(m.range(at: 1), in: content), let reply = Range(m.range(at: 2), in: content),
               content[id] == content[reply] {
                let title = unescape(String(attributes[r]))
                if title.hasPrefix("来自对话「"), title.hasSuffix("」") { // i18n-ignore: legacy context title
                    relay = MessageSource(kind: "conversation", conversationID: String(content[id]),
                                          title: clean(String(title.dropFirst(5).dropLast())))
                    isRelay = true
                }
            }
            if !isRelay {
                kept += ns.substring(with: NSRange(location: prev, length: block.end - prev))
            }
            prev = block.end
        }
        let rest = endUTF16 > 0 ? ns.substring(from: endUTF16) : raw
        if let relay { return (relay, (kept + rest).trimmingCharacters(in: .whitespacesAndNewlines)) }
        let trimmed = rest.trimmingCharacters(in: .whitespacesAndNewlines)
        if let match = supervisionHead.firstMatch(in: trimmed, range: NSRange(trimmed.startIndex..., in: trimmed)),
           let range = Range(match.range, in: trimmed) {
            let body = String(trimmed[range.upperBound...])
                .replacingOccurrences(of: #"(?m)^<persona-supervision\b[^>]*?/>\s*"#, with: "", options: .regularExpression)
                .trimmingCharacters(in: .whitespacesAndNewlines)
            return (MessageSource(kind: "supervision", title: nil), body.isEmpty ? String(trimmed[..<range.upperBound]) : body)
        }
        return (nil, raw)
    }

    private static func unescape(_ text: String) -> String {
        text.replacingOccurrences(of: "&quot;", with: "\"").replacingOccurrences(of: "&lt;", with: "<")
            .replacingOccurrences(of: "&gt;", with: ">").replacingOccurrences(of: "&amp;", with: "&")
    }
}
