import AuthenticationServices
import CryptoKit
import QuickLook
import SwiftUI
import WebKit
import PersonaWire
import UIKit

extension APIClient {
    struct AccountsResponse: Decodable { var accounts: [MailAccount] }
    struct MessageResponse: Decodable { var message: MailMessage }

    func mailAccounts() async throws -> [MailAccount] { try await get("/api/v1/mail/accounts", as: AccountsResponse.self).accounts }
    func mailMessage(account: String, uid: UInt32, mailbox: String) async throws -> MailMessage {
        try await get("/api/v1/mail/messages/\(account)/\(uid)", query: ["mailbox": mailbox], as: MessageResponse.self).message
    }
    struct FlagsBody: Encodable { var mailbox: String; var seen: Bool?; var flagged: Bool? }
    func mailFlags(account: String, uid: UInt32, _ body: FlagsBody) async throws {
        try await post("/api/v1/mail/messages/\(account)/\(uid)/flags", body: body)
    }
    func mailAttachmentData(account: String, uid: UInt32, attachmentID: String, mailbox: String) async throws -> Data {
        let encodedAccount = account.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed) ?? account
        let encodedID = attachmentID.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed) ?? attachmentID
        return try await request(
            "GET",
            "/api/v1/mail/messages/\(encodedAccount)/\(uid)/attachments/\(encodedID)",
            query: ["mailbox": mailbox],
            timeout: 120
        )
    }
    struct SendMail: Encodable {
        var accountID: String
        var to: [MailAddress]
        var cc: [MailAddress]
        var subject: String
        var text: String
        var inReplyTo: String?
        /// Space-separated Message-IDs, the way the hub's `SendRequest` takes them.
        var references: String?
        enum CodingKeys: String, CodingKey {
            case to, cc, subject, text, references
            case accountID = "account_id", inReplyTo = "in_reply_to"
        }
    }
    func sendMail(_ m: SendMail) async throws { try await post("/api/v1/mail/send", body: m, timeout: 60) }
    struct AddAccount: Codable {
        var name: String
        var email: String
        var provider: String?
        var auth: String?
        var username: String?
        var password: String?
        var imapHost: String?
        var imapPort: Int?
        var smtpHost: String?
        var smtpPort: Int?
        var smtpSecurity: String?
        enum CodingKeys: String, CodingKey {
            case name, email, provider, auth, username, password
            case imapHost = "imap_host", imapPort = "imap_port", smtpHost = "smtp_host", smtpPort = "smtp_port", smtpSecurity = "smtp_security"
        }
    }
    struct AccountResponse: Decodable { var account: MailAccount }
    func addMailAccount(_ a: AddAccount) async throws -> MailAccount {
        try await post("/api/v1/mail/accounts", body: a, timeout: 60, as: AccountResponse.self).account
    }
    struct GoogleStart: Decodable {
        var authURL: URL
        var callbackScheme: String
        var state: String
        enum CodingKeys: String, CodingKey { case authURL = "auth_url", callbackScheme = "callback_scheme", state }
    }
    struct GoogleFinish: Encodable { var state: String; var code: String?; var error: String? }
    /// Whether this hub can start "Sign in with Google" (google.client_id in the manager's manager.json). An older hub has no
    /// such route (404): nil, and the page offers the button as before.
    struct GoogleConfig: Decodable { var configured: Bool }
    func googleConfig() async throws -> GoogleConfig? {
        do {
            return try await get("/api/v1/mail/oauth/google/config", as: GoogleConfig.self)
        } catch let e as APIError where e.status == 404 {
            return nil
        }
    }
    /// Begins Gmail's "Sign in with Google": the hub builds the consent URL (PKCE) for the app to open.
    func googleSignInStart() async throws -> GoogleStart {
        try await post("/api/v1/mail/oauth/google/start", as: GoogleStart.self)
    }
    /// Hands the callback's code to the hub, which exchanges it, checks IMAP / SMTP and saves the account.
    func googleSignInFinish(_ f: GoogleFinish) async throws -> MailAccount {
        try await post("/api/v1/mail/oauth/google/finish", body: f, timeout: 60, as: AccountResponse.self).account
    }
    func deleteMailAccount(_ id: String) async throws { try await delete("/api/v1/mail/accounts/\(id)") }

    /// Outlook's "Sign in with Microsoft" (docs/extensions/mail.md「Outlook: Sign In with Microsoft」): the client ID the user registered in
    /// Microsoft Entra (kept on the hub) and the redirect URI to register with it.
    struct MicrosoftConfig: Codable, Equatable {
        var configured: Bool
        var clientID: String?
        var source: String?
        var redirectURI: String
        enum CodingKeys: String, CodingKey { case configured, source, clientID = "client_id", redirectURI = "redirect_uri" }
    }
    struct MicrosoftFinish: Encodable {
        var state: String
        var code: String?
        var error: String?
        var errorDescription: String?
        enum CodingKeys: String, CodingKey { case state, code, error, errorDescription = "error_description" }
    }
    func microsoftConfig() async throws -> MicrosoftConfig { try await get("/api/v1/mail/oauth/microsoft/config") }
    /// Keeps the client ID on the hub ("" forgets it).
    func setMicrosoftClientID(_ id: String) async throws -> MicrosoftConfig {
        try JSON.decoder.decode(MicrosoftConfig.self, from: await request("PUT", "/api/v1/mail/oauth/microsoft/config", body: ["client_id": id]))
    }
    func microsoftSignInStart() async throws -> GoogleStart {
        try await post("/api/v1/mail/oauth/microsoft/start", as: GoogleStart.self)
    }
    /// Hands the callback to the hub (also an error: it says what to do about it, e.g. an admin has to consent).
    func microsoftSignInFinish(_ f: MicrosoftFinish) async throws -> MailAccount {
        try await post("/api/v1/mail/oauth/microsoft/finish", body: f, timeout: 60, as: AccountResponse.self).account
    }

}

/// Provider webmail and native Apple Mail deep-link derivation for mail items.
nonisolated enum MailPlatformLink {
    private static let messageIDAllowed: CharacterSet = {
        var set = CharacterSet.alphanumerics
        set.insert(charactersIn: ".-_~")
        return set
    }()

    /// Builds an Apple Mail `message://%3C...%3E` deep link from an RFC 5322 Message-ID.
    static func appleMailURL(messageID: String?) -> URL? {
        guard var raw = messageID?.trimmingCharacters(in: .whitespacesAndNewlines), !raw.isEmpty else { return nil }
        if raw.hasPrefix("<"), raw.hasSuffix(">"), raw.count >= 2 {
            raw = String(raw.dropFirst().dropLast()).trimmingCharacters(in: .whitespacesAndNewlines)
        }
        guard !raw.isEmpty,
              !raw.unicodeScalars.contains(where: { $0.value < 0x20 || $0.value == 0x7f }),
              let encoded = raw.addingPercentEncoding(withAllowedCharacters: messageIDAllowed)
        else { return nil }
        return URL(string: "message://%3C\(encoded)%3E")
    }

    /// Validated credential-free http(s) URL for the message or its account's webmail.
    static func webmailURL(message: MailMessage?, account: MailAccount?) -> URL? {
        if let raw = message?.openURL, let url = safeWebURL(raw) { return url }
        if let raw = account?.webURL, let url = safeWebURL(raw) { return url }
        return nil
    }

    /// Whether `url` points directly to a specific message rather than a webmail home page.
    static func isExactDeepLink(_ url: URL) -> Bool {
        url.host?.lowercased() == "mail.google.com" && (url.fragment?.lowercased().contains("rfc822msgid") == true)
    }

    /// Human-readable provider name for a webmail URL.
    static func providerName(for url: URL) -> String {
        switch url.host?.lowercased() ?? "" {
        case "mail.google.com":
            return "Gmail"
        case "mail.qq.com", "exmail.qq.com":
            return String(localized: "QQ Mail")
        case "mail.163.com", "mail.126.com", "mail.yeah.net", "vip.163.com", "vip.126.com", "www.188.com":
            return String(localized: "NetEase Mail")
        case "outlook.live.com", "outlook.office.com":
            return "Outlook"
        case "www.icloud.com", "icloud.com":
            return "iCloud Mail"
        case "mail.feishu.cn":
            return String(localized: "Feishu Mail")
        case "mail.larkoffice.com":
            return String(localized: "Lark Mail")
        case "mail.yahoo.com", "mail.yahoo.co.jp":
            return "Yahoo Mail"
        case "app.fastmail.com":
            return "Fastmail"
        case "mail.zoho.com", "mail.zoho.com.cn":
            return "Zoho Mail"
        case "mail.yandex.com":
            return "Yandex Mail"
        default:
            return String(localized: "Webmail")
        }
    }

    static func safeWebURL(_ raw: String) -> URL? {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty,
              !trimmed.unicodeScalars.contains(where: { $0.value < 0x20 || $0.value == 0x7f }),
              let comps = URLComponents(string: trimmed),
              let scheme = comps.scheme?.lowercased(),
              scheme == "https" || scheme == "http",
              let host = comps.host, !host.isEmpty,
              comps.user == nil, comps.password == nil
        else { return nil }
        return comps.url
    }
}

/// Sanitizes untrusted email HTML off the main actor and wraps it with a strict CSP + no-referrer policy.
nonisolated enum MailHTMLSanitizer {
    static let csp =
        "default-src 'none'; img-src https: http: data: cid:; style-src 'unsafe-inline'; font-src https: http: data:; base-uri 'none'; form-action 'none'"

    private static let pairedBannedTags = [
        "script", "iframe", "frame", "frameset", "object", "embed", "applet",
        "template", "foreignobject", "xmp", "noembed", "noframes", "plaintext",
        "animate", "animatemotion", "animatetransform", "set", "discard",
    ]
    private static let voidOrControlBannedTags = [
        "base", "meta", "link", "form", "script", "iframe", "frame", "frameset",
        "object", "embed", "applet", "template", "foreignobject", "xmp", "noembed", "noframes",
    ]

    /// Strips active/dangerous tags, inline event handlers, and unsafe URL schemes across fixed-point passes.
    static func sanitizeFragment(_ raw: String) -> String {
        var html = raw
        for _ in 0..<4 {
            let before = html
            for tag in pairedBannedTags {
                html = html.replacingOccurrences(
                    of: "<\(tag)\\b[^>]*>[\\s\\S]*?</\(tag)\\s*>",
                    with: "",
                    options: [.regularExpression, .caseInsensitive]
                )
            }
            for tag in voidOrControlBannedTags {
                html = html.replacingOccurrences(
                    of: "</?\(tag)\\b[^>]*>",
                    with: "",
                    options: [.regularExpression, .caseInsensitive]
                )
            }
            // Strip inline event handlers (on*=...) and dangerous form/frame attributes.
            html = html.replacingOccurrences(
                of: "\\s+(?:on[a-z0-9_-]*|srcdoc|formaction|action|ping|dynsrc|lowsrc)\\s*=\\s*(?:\"[^\"]*\"|'[^']*'|[^\\s>]+)",
                with: "",
                options: [.regularExpression, .caseInsensitive]
            )
            // Neutralize dangerous schemes inside href / src / xlink:href / poster / background.
            html = html.replacingOccurrences(
                of: "(\\s+(?:href|xlink:href|src|poster|background)\\s*=\\s*)(?:\"(?:\\s*(?:javascript|vbscript|file):[^\"]*|\\s*data:(?!image/(?:png|jpe?g|gif|webp|avif|bmp|x-icon|vnd\\.microsoft\\.icon))[^\"]*)\"|'(?:\\s*(?:javascript|vbscript|file):[^']*'|\\s*data:(?!image/(?:png|jpe?g|gif|webp|avif|bmp|x-icon|vnd\\.microsoft\\.icon))[^']*)'|(?:javascript|vbscript|file):[^\\s>]+)",
                with: "",
                options: [.regularExpression, .caseInsensitive]
            )
            // Remove @import and javascript:/file: CSS url() calls.
            html = html.replacingOccurrences(
                of: "@import\\b[^;\"']*(?:\"[^\"]*\"|'[^']*')?[^;]*(?:;|$)",
                with: "",
                options: [.regularExpression, .caseInsensitive]
            )
            html = html.replacingOccurrences(
                of: "url\\(\\s*['\"]?\\s*(?:javascript|vbscript|file):[^)]*\\)",
                with: "none",
                options: [.regularExpression, .caseInsensitive]
            )
            if html == before { break }
        }
        return html
    }

    /// Validates link clicks inside rendered email HTML: credential-free http(s) or strict mailto:.
    static func safeMailHref(_ url: URL) -> Bool {
        let raw = url.absoluteString
        guard !raw.unicodeScalars.contains(where: { $0.value < 0x20 || $0.value == 0x7f }) else { return false }
        guard let scheme = url.scheme?.lowercased() else { return false }
        if scheme == "https" || scheme == "http" {
            return MailPlatformLink.safeWebURL(raw) != nil
        }
        if scheme == "mailto" {
            guard let comps = URLComponents(url: url, resolvingAgainstBaseURL: false),
                  comps.user == nil, comps.password == nil, comps.host == nil
            else { return false }
            let rest = String(raw.dropFirst("mailto:".count))
            return !rest.isEmpty && !rest.hasPrefix("//")
        }
        return false
    }

    /// Wraps a sanitized HTML body in an isolated document with strict CSP and no-referrer.
    static func document(from rawHTML: String) -> String {
        let clean = sanitizeFragment(rawHTML)
        return """
        <!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><meta name="referrer" content="no-referrer"><meta http-equiv="Content-Security-Policy" content="\(csp)"><style>:root{color-scheme:light}html{background:Canvas;color:CanvasText}body{font:-apple-system-body;margin:0;padding:12px 14px;overflow-wrap:anywhere}img{max-width:100%;height:auto}table{max-width:100%}pre{white-space:pre-wrap}</style></head><body>\(clean)</body></html>
        """
    }
}

/// Reconciles an explicitly selected older UID against thread updates without jumping on new arrivals.
nonisolated enum MailThreadSelection {
    static func reconciledPinnedUID(_ pinned: UInt32?, summaryUID: UInt32, effectiveUIDs: [UInt32]) -> UInt32? {
        guard let pinned, effectiveUIDs.contains(pinned), pinned != summaryUID else { return nil }
        return pinned
    }
}

/// Stable wrapper for rendering mail attachments without relying on `id: \.offset`.
private struct MailAttachmentItem: Identifiable {
    let id: String
    let attachment: MailAttachment
}

struct MailDetailView: View {
    @Environment(AppModel.self) private var model
    @Environment(\.openURL) private var openURL
    var summary: MailSummary
    var accounts: [MailAccount]
    var threadUIDs: [UInt32] = []
    var manager: String? = nil
    var embedded: Bool = false

    /// Explicit older UID selected via the thread switcher; nil follows `summary.uid` (the newest unread UID).
    @State private var pinnedOlderUID: UInt32? = nil
    @State private var scopedAccounts: [MailAccount] = []
    @State private var message: MailMessage?
    @State private var sanitizedHTML: String?
    @State private var error: String?
    @State private var markedSeenUIDs: Set<UInt32> = []
    @State private var markingSeenUID: UInt32? = nil
    @State private var markSeenError: String?
    @State private var preferPlainText = false
    @State private var reply: ComposeDraft?
    @State private var askClaude = false
    @State private var webHeight: CGFloat = 240
    @State private var loadingAttachmentKey: String?
    @State private var attachmentTask: Task<Void, Never>?
    @State private var attachmentError: String?
    @State private var previewAttachmentURL: URL?
    @State private var copiedSubject = false
    /// Settings › Translation: the mail in the target language (shown instead of the original until Show Original).
    @State private var translation: MailTranslation?
    @State private var showOriginal = false
    @State private var translating = false
    @State private var translateError: String?
    @AppStorage(TranslationPrefs.targetKey) private var target = TranslationPrefs.defaultTarget

    init(summary: MailSummary, accounts: [MailAccount], threadUIDs: [UInt32] = [], manager: String? = nil, embedded: Bool = false) {
        self.summary = summary
        self.accounts = accounts
        self.threadUIDs = threadUIDs
        self.manager = manager
        self.embedded = embedded
    }

    private var translated: MailTranslation? { showOriginal ? nil : translation }
    private var effectiveUIDs: [UInt32] {
        if threadUIDs.isEmpty { return [summary.uid] }
        return threadUIDs.contains(summary.uid) ? threadUIDs : [summary.uid]
    }
    private var activeUID: UInt32 {
        if let pinned = pinnedOlderUID, effectiveUIDs.contains(pinned) { return pinned }
        return summary.uid
    }
    private var activeIndex: Int { effectiveUIDs.firstIndex(of: activeUID) ?? max(0, effectiveUIDs.count - 1) }
    private var usesScopedManager: Bool { manager?.isEmpty == false }
    private var effectiveAccounts: [MailAccount] { usesScopedManager ? scopedAccounts : accounts }
    private var account: MailAccount? { effectiveAccounts.first(where: { $0.id == summary.accountID }) }
    private var isSeen: Bool {
        if markedSeenUIDs.contains(activeUID) { return true }
        if let seen = message?.seen { return seen }
        return activeUID == summary.uid ? summary.seen : true
    }
    private var activeSubject: String {
        if let subject = message?.subject, !subject.isEmpty { return subject }
        if activeUID == summary.uid, let subject = summary.subject, !subject.isEmpty { return subject }
        return String(localized: "(No subject)")
    }
    private var activeFrom: MailAddress? { message?.from ?? (activeUID == summary.uid ? summary.from : nil) }
    private var activeDate: Date? { message?.date ?? (activeUID == summary.uid ? summary.date : nil) }
    private var webmailURL: URL? { MailPlatformLink.webmailURL(message: message, account: account) }
    private var appleMailURL: URL? {
        let messageID = message?.messageID ?? (activeUID == summary.uid ? summary.messageID : nil)
        return MailPlatformLink.appleMailURL(messageID: messageID)
    }
    private var hasHTML: Bool { message?.html?.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty == false }
    private var hasPlainText: Bool { message?.text?.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty == false }
    private var attachmentItems: [MailAttachmentItem] {
        (message?.attachments ?? []).enumerated().map { index, item in
            let stable = item.id?.isEmpty == false ? item.id! : "\(index):\(item.filename ?? ""):\(item.size ?? 0)"
            return MailAttachmentItem(id: stable, attachment: item)
        }
    }

    private var activeSummary: MailSummary {
        MailSummary(
            accountID: summary.accountID,
            mailbox: summary.mailbox,
            uid: activeUID,
            messageID: message?.messageID ?? summary.messageID,
            subject: message?.subject ?? summary.subject,
            from: activeFrom,
            date: activeDate,
            snippet: summary.snippet,
            seen: isSeen
        )
    }

    private func makeReplyDraft() -> ComposeDraft {
        var draft = ComposeDraft.reply(to: activeSummary, message: message)
        if let manager, !manager.isEmpty {
            draft.manager = model.itemManager(manager)
        }
        draft.accounts = effectiveAccounts
        return draft
    }

    var body: some View {
        Group {
            if embedded {
                contentStack
            } else {
                ScrollView {
                    contentStack
                        .padding(Theme.Space.xl)
                }
                .pageToolbar {
                    ToolbarItemGroup(placement: .bottomBar) {
                        Button { askClaude = true } label: { Label("Ask Persona [Mail Views c931e0]", systemImage: Theme.Icon.ai) }
                        Spacer()
                        Button {
                            reply = makeReplyDraft()
                        } label: { ThemedIcon(Theme.Icon.reply) }
                            .disabled(message == nil)
                    }
                }
            }
        }
        .quickLookPreview($previewAttachmentURL)
        .sheet(item: $reply) { d in ComposeView(draft: d, accounts: d.accounts ?? effectiveAccounts) }
        .sheet(isPresented: $askClaude) {
            NewChatPrefilled(prompt: String(localized: "Use mail_read to read the email (account_id: \(summary.accountID), mailbox: \(summary.mailbox), uid: \(activeUID), subject: \(activeSubject)), summarize the key points, and draft a suggested reply."))
        }
        .onChange(of: "\(summary.accountID)/\(summary.mailbox)/\(manager ?? "")") { _, _ in
            pinnedOlderUID = nil
        }
        .onChange(of: effectiveUIDs) { _, updated in
            pinnedOlderUID = MailThreadSelection.reconciledPinnedUID(
                pinnedOlderUID,
                summaryUID: summary.uid,
                effectiveUIDs: updated
            )
        }
        .onChange(of: summary.uid) { _, newUID in
            pinnedOlderUID = MailThreadSelection.reconciledPinnedUID(
                pinnedOlderUID,
                summaryUID: newUID,
                effectiveUIDs: effectiveUIDs
            )
        }
        .onChange(of: target) { _, _ in
            translating = false
            translation = nil
            translateError = nil
            showOriginal = false
        }
        .onDisappear {
            attachmentTask?.cancel()
            attachmentTask = nil
        }
        .task(id: "\(summary.accountID)/\(summary.mailbox)/\(activeUID)/\(manager ?? "")/\(target)") {
            await loadMessage()
        }
    }

    @ViewBuilder private var contentStack: some View {
        VStack(alignment: .leading, spacing: Theme.Space.l) {
            if effectiveUIDs.count > 1 {
                threadSwitcher
            }
            if !embedded {
                Text(translated.flatMap { $0.subject.isEmpty ? nil : $0.subject } ?? activeSubject)
                    .font(Theme.Font.title)
            }
            HStack(alignment: .top, spacing: Theme.Space.m) {
                Monogram(name: activeFrom?.display ?? "", fill: Theme.accent.opacity(0.15), ink: Theme.accent)
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Text(activeFrom?.display ?? "").font(Theme.Font.secondaryStrong)
                    Text(activeFrom?.email ?? "").font(Theme.Font.label).foregroundStyle(.secondary)
                    if let to = message?.to, !to.isEmpty {
                        Text("To: \(Self.recipients(to))").font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(2)
                    }
                    if let cc = message?.cc, !cc.isEmpty {
                        Text("Cc: \(Self.recipients(cc))").font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(2)
                    }
                }
                Spacer()
                Text(activeDate.map { $0.formatted(date: .abbreviated, time: .shortened) } ?? "").font(Theme.Font.label).foregroundStyle(.secondary)
            }
            actionStrip
            if let markSeenError {
                Label(markSeenError, systemImage: Theme.Icon.error)
                    .font(Theme.Font.caption)
                    .foregroundStyle(Theme.danger)
            }
            Divider()
            translationBar
            if let m = message {
                if let t = translated {
                    Text(t.text).font(Theme.Font.body).lineHeight(.body).textSelection(.enabled).readingContent()
                    if t.clipped == true {
                        Text("This email is long, so only the beginning was translated. See the original for the full text.").font(Theme.Font.caption).foregroundStyle(.secondary)
                    }
                } else if !preferPlainText, let document = sanitizedHTML {
                    HTMLView(document: document, height: $webHeight)
                        .frame(height: webHeight)
                        .clipShape(.rect(cornerRadius: Theme.Radius.card))
                        .overlay(
                            RoundedRectangle(cornerRadius: Theme.Radius.card)
                                .stroke(Theme.Fill.well, lineWidth: 1)
                        )
                        .accessibilityIdentifier("mail.htmlBody")
                } else if let text = m.text, !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                    Text(text)
                        .font(Theme.Font.body)
                        .lineHeight(.body)
                        .textSelection(.enabled)
                        .readingContent()
                        .accessibilityIdentifier("mail.plainBody")
                } else {
                    Text("(No message body)")
                        .font(Theme.Font.secondary)
                        .foregroundStyle(.secondary)
                }
                if !attachmentItems.isEmpty {
                    attachmentsSection
                }
            } else if let error {
                Text(error).foregroundStyle(Theme.danger)
            } else {
                ProgressView().frame(maxWidth: .infinity).padding(Theme.Space.xxl)
            }
        }
    }

    private var threadSwitcher: some View {
        HStack(spacing: Theme.Space.s) {
            Button {
                if activeIndex > 0 { pinnedOlderUID = effectiveUIDs[activeIndex - 1] }
            } label: {
                Label("Older", systemImage: Theme.Icon.back).font(Theme.Font.captionMedium).lineLimit(1)
            }
            .buttonStyle(.borderless)
            .disabled(activeIndex <= 0)
            .accessibilityIdentifier("mail.thread.prev")
            Spacer(minLength: Theme.Space.xs)
            Text("Message \(activeIndex + 1) of \(effectiveUIDs.count)")
                .font(Theme.Font.captionMedium)
                .foregroundStyle(.secondary)
                .lineLimit(1)
                .accessibilityIdentifier("mail.thread.position")
            Spacer(minLength: Theme.Space.xs)
            Button {
                if activeIndex + 1 < effectiveUIDs.count {
                    let nextUID = effectiveUIDs[activeIndex + 1]
                    pinnedOlderUID = nextUID == summary.uid ? nil : nextUID
                }
            } label: {
                Label("Newer", systemImage: Theme.Icon.forward).font(Theme.Font.captionMedium).lineLimit(1)
            }
            .buttonStyle(.borderless)
            .disabled(activeIndex + 1 >= effectiveUIDs.count)
            .accessibilityIdentifier("mail.thread.next")
        }
        .padding(.horizontal, Theme.Space.m)
        .padding(.vertical, Theme.Space.s)
        .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.control))
    }

    private var actionStrip: some View {
        ScrollView(.horizontal, showsIndicators: false) {
            HStack(spacing: Theme.Space.s) {
                openPlatformControl
                if message != nil, !isSeen {
                    let markingCurrent = markingSeenUID == activeUID
                    Button {
                        let targetUID = activeUID
                        Task { await markAsRead(uid: targetUID) }
                    } label: {
                        HStack(spacing: Theme.Space.xs) {
                            if markingCurrent {
                                ProgressView().controlSize(.mini)
                            } else {
                                ThemedIcon(Theme.Icon.done)
                            }
                            Text("Mark as Read").lineLimit(1)
                        }
                        .font(Theme.Font.captionMedium)
                        .padding(.horizontal, Theme.Space.m)
                        .padding(.vertical, Theme.Space.xs)
                        .background(Theme.Fill.well, in: .capsule)
                    }
                    .buttonStyle(.plain)
                    .disabled(markingCurrent)
                    .accessibilityIdentifier("mail.markRead")
                }
                if translated == nil, hasHTML, hasPlainText {
                    Button {
                        withAnimation(Theme.Motion.state) { preferPlainText.toggle() }
                    } label: {
                        Label(
                            preferPlainText ? String(localized: "Rich View") : String(localized: "Plain Text"),
                            systemImage: preferPlainText ? Theme.Icon.document : Theme.Icon.text
                        )
                        .font(Theme.Font.captionMedium)
                        .lineLimit(1)
                        .padding(.horizontal, Theme.Space.m)
                        .padding(.vertical, Theme.Space.xs)
                        .background(Theme.Fill.well, in: .capsule)
                    }
                    .buttonStyle(.plain)
                    .accessibilityIdentifier("mail.formatToggle")
                }
                if embedded, message != nil {
                    Button {
                        reply = makeReplyDraft()
                    } label: {
                        Label("Reply", systemImage: Theme.Icon.reply)
                            .font(Theme.Font.captionMedium)
                            .lineLimit(1)
                            .padding(.horizontal, Theme.Space.m)
                            .padding(.vertical, Theme.Space.xs)
                            .background(Theme.Fill.well, in: .capsule)
                    }
                    .buttonStyle(.plain)
                    .accessibilityIdentifier("mail.inlineReply")
                }
            }
        }
    }

    @ViewBuilder private var openPlatformControl: some View {
        let web = webmailURL
        let apple = appleMailURL
        let subjectText = message?.subject?.trimmingCharacters(in: .whitespacesAndNewlines)
            ?? summary.subject?.trimmingCharacters(in: .whitespacesAndNewlines)
            ?? ""
        let needsCopyHelper = web.map { !MailPlatformLink.isExactDeepLink($0) } ?? false
        if web != nil || apple != nil {
            Menu {
                if let web {
                    let provider = MailPlatformLink.providerName(for: web)
                    Button {
                        openURL(web)
                    } label: {
                        Label("Open in \(provider)", systemImage: Theme.Icon.openExternal)
                    }
                }
                if let apple {
                    Button {
                        openURL(apple)
                    } label: {
                        Label("Open in Mail", systemImage: Theme.Icon.mail)
                    }
                }
                if !subjectText.isEmpty, needsCopyHelper || web != nil {
                    Divider()
                    Button {
                        copySubject(subjectText)
                    } label: {
                        Label(copiedSubject ? String(localized: "Subject Copied") : String(localized: "Copy Subject"), systemImage: Theme.Icon.copy)
                    }
                }
            } label: {
                let title: String = {
                    if let web {
                        let provider = MailPlatformLink.providerName(for: web)
                        return String(localized: "Open in \(provider)")
                    }
                    return String(localized: "Open in Mail")
                }()
                Label(title, systemImage: Theme.Icon.openExternal)
                    .font(Theme.Font.captionMedium)
                    .lineLimit(1)
                    .padding(.horizontal, Theme.Space.m)
                    .padding(.vertical, Theme.Space.xs)
                    .foregroundStyle(Theme.accent)
                    .background(Theme.accent.opacity(0.12), in: .capsule)
            }
            .accessibilityIdentifier("mail.openPlatform")
        }
    }

    private var attachmentsSection: some View {
        VStack(alignment: .leading, spacing: Theme.Space.sm) {
            ForEach(attachmentItems) { item in
                let a = item.attachment
                let name = a.filename?.isEmpty == false ? a.filename! : String(localized: "Attachment")
                let sizeText = Int64(a.size ?? 0).storageText
                if let attachmentID = a.id, !attachmentID.isEmpty {
                    Button {
                        let targetUID = activeUID
                        attachmentTask?.cancel()
                        attachmentTask = Task {
                            await previewAttachment(uid: targetUID, id: attachmentID, filename: name, key: item.id)
                        }
                    } label: {
                        HStack(spacing: Theme.Space.s) {
                            ThemedIcon(Theme.Icon.attachment)
                                .foregroundStyle(Theme.accent)
                            Text(name)
                                .font(Theme.Font.captionMedium)
                                .lineLimit(1)
                                .truncationMode(.middle)
                            Spacer(minLength: Theme.Space.xs)
                            if loadingAttachmentKey == item.id {
                                ProgressView().controlSize(.small)
                            } else {
                                Text(sizeText)
                                    .font(Theme.Font.label)
                                    .foregroundStyle(.secondary)
                                    .lineLimit(1)
                            }
                        }
                        .contentShape(.rect)
                    }
                    .buttonStyle(.plain)
                    .disabled(loadingAttachmentKey != nil)
                    .accessibilityIdentifier("mail.attachment.\(attachmentID)")
                } else {
                    Label("\(name)  \(sizeText)", systemImage: Theme.Icon.attachment)
                        .font(Theme.Font.caption)
                }
            }
            if let attachmentError {
                Label(attachmentError, systemImage: Theme.Icon.error)
                    .font(Theme.Font.caption)
                    .foregroundStyle(Theme.danger)
            }
        }
        .card(padding: Theme.Space.m)
    }

    private func mailAPI() -> APIClient? {
        if let manager, !manager.isEmpty {
            return model.api?.manager(model.itemManager(manager))
        }
        return model.api
    }

    /// Reads the message strictly via BODY.PEEK without sending `seen: true` flags.
    private func loadMessage() async {
        guard let api = mailAPI() else { return }
        let requestUID = activeUID
        let requestAccount = summary.accountID
        let requestMailbox = summary.mailbox
        let requestSubject = summary.subject ?? ""
        attachmentTask?.cancel()
        attachmentTask = nil
        loadingAttachmentKey = nil
        previewAttachmentURL = nil
        message = nil
        sanitizedHTML = nil
        error = nil
        markSeenError = nil
        attachmentError = nil
        preferPlainText = false
        copiedSubject = false
        webHeight = 240
        translation = nil
        translateError = nil
        translating = false
        showOriginal = false
        if usesScopedManager {
            if let loadedAccounts = try? await api.mailAccounts(), !Task.isCancelled, activeUID == requestUID {
                scopedAccounts = loadedAccounts
            }
        }
        do {
            let fetched = try await api.mailMessage(account: requestAccount, uid: requestUID, mailbox: requestMailbox)
            guard !Task.isCancelled, activeUID == requestUID else { return }
            message = fetched
            if fetched.seen == true {
                markedSeenUIDs.insert(requestUID)
            } else if fetched.seen == false {
                markedSeenUIDs.remove(requestUID)
            }
            let rawHTML = fetched.html
            let rawText = fetched.text
            let subjectForSample = fetched.subject ?? requestSubject
            let needsLangSample = TranslationPrefs.translatesMail
            let prepared = await Task.detached(priority: .userInitiated) { () -> (document: String?, sample: String?) in
                let doc: String? = if let rawHTML, !rawHTML.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                    MailHTMLSanitizer.document(from: rawHTML)
                } else {
                    nil
                }
                let sample: String? = needsLangSample ? MailText.languageSample(subject: subjectForSample, text: rawText, html: rawHTML) : nil
                return (doc, sample)
            }.value
            guard !Task.isCancelled, activeUID == requestUID else { return }
            sanitizedHTML = prepared.document
            if let sample = prepared.sample {
                await translateIfNeeded(uid: requestUID, sample: sample, api: api)
            }
        } catch {
            guard !Task.isCancelled, activeUID == requestUID else { return }
            self.error = error.shown
        }
    }

    private func markAsRead(uid targetUID: UInt32) async {
        guard markingSeenUID != targetUID, let api = mailAPI() else { return }
        markingSeenUID = targetUID
        if activeUID == targetUID { markSeenError = nil }
        defer {
            if markingSeenUID == targetUID { markingSeenUID = nil }
        }
        do {
            try await api.mailFlags(account: summary.accountID, uid: targetUID, .init(mailbox: summary.mailbox, seen: true))
            markedSeenUIDs.insert(targetUID)
        } catch {
            if activeUID == targetUID {
                markSeenError = error.shown ?? String(localized: "Couldn't mark as read")
            }
        }
    }

    private func previewAttachment(uid targetUID: UInt32, id attachmentID: String, filename: String, key: String) async {
        guard let api = mailAPI() else { return }
        let accountID = summary.accountID
        let mailbox = summary.mailbox
        loadingAttachmentKey = key
        attachmentError = nil
        defer {
            if loadingAttachmentKey == key { loadingAttachmentKey = nil }
        }
        do {
            let data = try await api.mailAttachmentData(
                account: accountID,
                uid: targetUID,
                attachmentID: attachmentID,
                mailbox: mailbox
            )
            guard !Task.isCancelled, activeUID == targetUID else { return }
            let cacheSeed = "\(accountID)/\(mailbox)/\(targetUID)/\(attachmentID)"
            let localURL = try await Task.detached(priority: .userInitiated) {
                let digest = SHA256.hash(data: Data(cacheSeed.utf8)).map { String(format: "%02x", $0) }.joined()
                let folder = URL.temporaryDirectory.appending(path: "mail-att-\(digest)", directoryHint: .isDirectory)
                let cleanName = filename
                    .replacingOccurrences(of: "/", with: "_")
                    .replacingOccurrences(of: ":", with: "_")
                    .trimmingCharacters(in: .whitespacesAndNewlines)
                let safeName = cleanName.isEmpty || cleanName == "." || cleanName == ".." ? "attachment" : cleanName
                let file = folder.appending(path: safeName)
                try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
                try data.write(to: file, options: .atomic)
                return file
            }.value
            guard !Task.isCancelled, activeUID == targetUID else { return }
            previewAttachmentURL = localURL
        } catch {
            guard !Task.isCancelled, activeUID == targetUID else { return }
            attachmentError = error.shown ?? String(localized: "Couldn't open attachment")
        }
    }

    private func copySubject(_ subject: String) {
        UIPasteboard.general.string = subject
        copiedSubject = true
        model.toast = Toast(String(localized: "Subject copied"))
    }
}

extension MailDetailView {
    /// The recipients' names in one line, joined with the language's separator.
    static func recipients(_ to: [MailAddress]) -> String {
        to.map(\.display).joined(separator: String(localized: ", ", comment: "Separator between mail recipients"))
    }

    /// While translating, or once translated: what happened and the way back to the original (or to the translation).
    @ViewBuilder var translationBar: some View {
        if translating {
            HStack(spacing: Theme.Space.s) {
                ProgressView().controlSize(.small)
                Text("Translating to \(TranslationPrefs.name(of: target))…").font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(1)
            }
        } else if translation != nil {
            HStack(spacing: Theme.Space.s) {
                Label(showOriginal ? String(localized: "Original") : String(localized: "Translated to \(TranslationPrefs.name(of: target))"), systemImage: Theme.Icon.translate)
                    .font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(1)
                Spacer(minLength: Theme.Space.s)
                Button(showOriginal ? String(localized: "Show Translation") : String(localized: "Show Original")) {
                    withAnimation(Theme.Motion.state) { showOriginal.toggle() }
                }
                .font(Theme.Font.captionMedium)
                .lineLimit(1)
                .buttonStyle(.borderless)
            }
        } else if let translateError {
            Label("Couldn't translate: \(translateError)", systemImage: Theme.Icon.error).font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(2)
        }
    }

    /// Settings › Translation is on for mail and this one is in another language: ask the hub.
    func translateIfNeeded(uid requestUID: UInt32, sample: String, api: APIClient) async {
        let requestTarget = target
        guard TranslationPrefs.translatesMail, translation == nil, !sample.isEmpty else { return }
        guard Translator.shared.isForeign(sample, target: requestTarget) else { return }
        translating = true
        defer {
            if activeUID == requestUID, target == requestTarget {
                translating = false
            }
        }
        do {
            let result = try await Translator.shared.mail(
                account: summary.accountID,
                uid: requestUID,
                mailbox: summary.mailbox,
                to: requestTarget,
                api: api,
                manager: manager
            )
            guard !Task.isCancelled, activeUID == requestUID, target == requestTarget else { return }
            translation = result
            translateError = nil
        } catch {
            guard !Task.isCancelled, activeUID == requestUID, target == requestTarget else { return }
            translateError = error.shown
        }
    }
}

/// A mail's HTML as rough text, bounded for off-main-actor language detection.
nonisolated enum MailText {
    static func stripped(_ html: String) -> String {
        var s = html
        for block in ["style", "script", "head"] {
            s = s.replacingOccurrences(of: "<\(block)[^>]*>[\\s\\S]*?</\(block)>", with: " ", options: [.regularExpression, .caseInsensitive])
        }
        s = s.replacingOccurrences(of: "<[^>]+>", with: " ", options: .regularExpression)
        return s.replacingOccurrences(of: "&nbsp;", with: " ")
    }

    /// Bounded sample (at most 1,500 chars) computed off the main actor for language detection.
    static func languageSample(subject: String, text: String?, html: String?) -> String {
        let body: String
        if let text, !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
            body = String(text.prefix(1500))
        } else if let html, !html.isEmpty {
            body = String(stripped(String(html.prefix(16_000))).prefix(1500))
        } else {
            body = ""
        }
        return String((subject + "\n" + body).prefix(1500))
    }
}

/// New chat sheet with the first message filled in (used by mail's "Ask Persona").
struct NewChatPrefilled: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    var prompt: String

    var body: some View {
        NewChatView(initialPrompt: prompt) { s in
            dismiss()
            model.selectedTab = .chats
            model.openChat = s.key
        }
    }
}

struct HTMLView: UIViewRepresentable {
    /// Pre-sanitized HTML document (built off the main actor via `MailHTMLSanitizer.document(from:)`).
    var document: String
    @Binding var height: CGFloat

    func makeCoordinator() -> Coordinator { Coordinator(height: $height) }

    func makeUIView(context: Context) -> WKWebView {
        let config = WKWebViewConfiguration()
        config.defaultWebpagePreferences.allowsContentJavaScript = false
        let v = WKWebView(frame: .zero, configuration: config)
        #if os(iOS)
        CallMediaGuard.shared.register(v) // a mail's media stays still while a system call is live
        #endif
        v.scrollView.isScrollEnabled = false
        v.isOpaque = false
        v.backgroundColor = .clear
        v.navigationDelegate = context.coordinator
        return v
    }

    func updateUIView(_ v: WKWebView, context: Context) {
        context.coordinator.openURL = context.environment.openURL
        if context.coordinator.loaded != document {
            context.coordinator.loaded = document
            v.loadHTMLString(document, baseURL: nil)
        }
    }

    final class Coordinator: NSObject, WKNavigationDelegate {
        var height: Binding<CGFloat>
        var loaded: String?
        /// The page's link handling (the inbox's: web pages in the in-app link sheet, other schemes to the system).
        var openURL: OpenURLAction?
        init(height: Binding<CGFloat>) { self.height = height }

        func webView(_ webView: WKWebView, didFinish navigation: WKNavigation!) {
            webView.evaluateJavaScript("Math.max(document.body ? document.body.scrollHeight : 0, document.documentElement ? document.documentElement.scrollHeight : 0)") { value, _ in
                guard let number = value as? NSNumber else { return }
                let raw = CGFloat(number.doubleValue)
                guard raw.isFinite else { return }
                let measured = raw + 16
                let overflows = measured > 20_000
                let clamped = min(max(measured, 60), 20_000)
                Task { @MainActor in
                    webView.scrollView.isScrollEnabled = overflows
                    if abs(self.height.wrappedValue - clamped) > 2 {
                        self.height.wrappedValue = clamped
                    }
                }
            }
        }

        func webView(_ webView: WKWebView, decidePolicyFor action: WKNavigationAction) async -> WKNavigationActionPolicy {
            if action.navigationType == .linkActivated {
                if let url = action.request.url, MailHTMLSanitizer.safeMailHref(url) {
                    if let openURL { openURL(url) } else { await UIApplication.shared.open(url) }
                }
                return .cancel
            }
            if action.navigationType == .other,
               action.targetFrame?.isMainFrame == true,
               action.request.url?.absoluteString == "about:blank" {
                return .allow
            }
            return .cancel
        }
    }
}

struct ComposeDraft: Identifiable {
    let id = UUID()
    var accountID: String
    var to = ""
    var cc = ""
    var subject = ""
    var body = ""
    var inReplyTo: String?
    var references: [String]?
    /// The manager whose account it is sent from, when that is another than the default (a new mail written on the
    /// inbox page of another assistant): kept from when it was started, so it goes out through that one whichever
    /// assistant is current by then. nil: the default's, as before.
    var manager: String? = nil
    /// The accounts it can be sent from, where they are not the page's of the moment: a new mail's assistant's, kept
    /// with it when another assistant becomes current while it is written.
    var accounts: [MailAccount]? = nil

    static func reply(to s: MailSummary, message: MailMessage?) -> ComposeDraft {
        var d = ComposeDraft(accountID: s.accountID)
        d.to = s.from?.email ?? ""
        let subj = s.subject ?? ""
        d.subject = subj.lowercased().hasPrefix("re:") ? subj : "Re: " + subj
        d.inReplyTo = message?.messageID ?? s.messageID
        d.references = (message?.references ?? []) + [message?.messageID ?? s.messageID].compactMap { $0 }
        let quoted = (message?.text ?? "").split(separator: "\n", omittingEmptySubsequences: false).prefix(40).map { "> " + $0 }.joined(separator: "\n")
        d.body = String(localized: "\\n\\nOn \(s.date.map { $0.formatted() } ?? ""), \(s.from?.display ?? "") wrote:\\n") + quoted
        return d
    }
}

struct ComposeView: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    @State var draft: ComposeDraft
    var accounts: [MailAccount]
    @State private var sending = false
    @State private var error: String?

    var body: some View {
        NavigationStack {
            Form {
                Picker("From", selection: $draft.accountID) {
                    ForEach(accounts) { a in Text(a.email).tag(a.id) }
                }
                TextField(String(localized: "To (comma-separated)"), text: $draft.to).keyboardType(.emailAddress).textInputAutocapitalization(.never)
                TextField(String(localized: "Cc"), text: $draft.cc).keyboardType(.emailAddress).textInputAutocapitalization(.never)
                TextField(String(localized: "Subject"), text: $draft.subject)
                Section {
                    TextField(String(localized: "Message [Mail Views d661c3]"), text: $draft.body, axis: .vertical).lineLimit(10...40)
                }
                if let error { Text(error).foregroundStyle(Theme.danger).font(Theme.Font.caption) }
            }
            .themedPage()
            .navigationTitle("New Email")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                SheetClose { dismiss() }
                ToolbarItem(placement: .confirmationAction) {
                    Button { Task { await send() } } label: {
                        if sending { ProgressView() } else { Label("Send", systemImage: Theme.Icon.sendMail) }
                    }
                    .disabled(sending || draft.to.isEmpty)
                }
            }
        }
    }

    private func addresses(_ s: String) -> [MailAddress] {
        s.split(whereSeparator: { $0 == "," || $0 == "，" || $0 == ";" }) // i18n-ignore: parsing what was typed
            .map { $0.trimmingCharacters(in: .whitespaces) }.filter { !$0.isEmpty }
            .map { MailAddress(name: nil, email: $0) }
    }

    private func send() async {
        guard let hub = model.api else { return }
        let api = draft.manager.map { hub.manager($0) } ?? hub
        sending = true
        defer { sending = false }
        do {
            try await api.sendMail(.init(accountID: draft.accountID, to: addresses(draft.to), cc: addresses(draft.cc),
                                         subject: draft.subject, text: draft.body, inReplyTo: draft.inReplyTo,
                                         references: draft.references?.joined(separator: " ")))
            Haptics.success()
            model.toast = Toast(String(localized: "Sent"), style: .success)
            dismiss()
        } catch {
            self.error = error.shown
        }
    }
}

struct MailAccountsView: View {
    @State private var capturedAPI: APIClient?
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    @State private var accounts: [MailAccount] = []
    @State private var adding = false
    /// Mail's Show in Inbox (#5307): nil until read, or on a hub without the switch.
    @State private var inbox: Bool?
    @State private var inboxBusy = false
    /// A sheet of its own (with Done), or a page pushed in Settings › Connectors › Mail.
    var inSheet = true

    var body: some View {
        if inSheet {
            NavigationStack { page.toolbar { SheetClose { dismiss() } } }
        } else {
            page
        }
    }

    private var page: some View {
            SettingsForm {
                Section {
                    ForEach(accounts) { a in
                        HStack {
                            MailProviderMark(provider: a.provider ?? "")
                            VStack(alignment: .leading) {
                                Text(a.email).font(Theme.Font.heading)
                                Text(a.status == "error" ? (a.error ?? String(localized: "Error")) : a.auth == "oauth2" ? (a.provider == "outlook" ? String(localized: "Outlook · Microsoft account") : String(localized: "Gmail · Google account")) : (a.provider == "feishu" ? String(localized: "Lark Mail") : (a.imapHost ?? "")))
                                    .font(Theme.Font.label).foregroundStyle(a.status == "error" ? Theme.danger : .secondary)
                            }
                        }
                    }
                    .onDelete { idx in
                        let ids = idx.map { accounts[$0].id }
                        Task { await delete(ids) }
                    }
                }
                Section {
                    Button { adding = true } label: { Label("Add Mail Account", systemImage: "plus.circle.fill") }
                }
                #if os(iOS)
                // The same switch as Settings › Inbox Sources › Mail: off, no account's mail comes into the Inbox; search,
                // replies and the knowledge base go on (#5307). The frozen Mac app gets no new feature.
                if let on = inbox, !accounts.isEmpty {
                    Section {
                        Toggle(isOn: Binding(get: { on }, set: { v in Task { await setInbox(v) } })) {
                            Text("Show in Inbox").lineLimit(1)
                        }
                        .disabled(inboxBusy)
                        .accessibilityIdentifier("mail.inbox")
                    } footer: {
                        // The other connectors' footer when theirs is off (ConnectorFeedsSection).
                        if !on { Text("Not showing in Inbox: nothing new arrives; existing items stay.") }
                    }
                }
                #endif
            }
            .themedPage()
            .detailTitle(String(localized: "Mail [Mail Views 730752]"))
            .navigationBarTitleDisplayMode(.inline)
            .sheet(isPresented: $adding, onDismiss: { Task { await load() } }) { AddMailAccountView(settingsAPI: capturedAPI ?? model.api?.currentAssistantSettings()) }
            .task { await load() }
            #if DEBUG
            .onAppear { if UserDefaults.standard.bool(forKey: "addMail") { adding = true } }
            #endif
    }

    private func load() async {
        if capturedAPI == nil { capturedAPI = model.api?.currentAssistantSettings() }
        guard let api = capturedAPI else { return }
        accounts = (try? await api.mailAccounts()) ?? []
        #if os(iOS)
        if let list = try? await api.connectors(all: true) { inbox = list.first { $0.id == "mail" }?.inbox }
        #endif
    }

    #if os(iOS)
    /// Turns mail's Show in Inbox on or off; a change that didn't go through keeps the switch as it was and says why.
    private func setInbox(_ on: Bool) async {
        guard let api = capturedAPI else { return }
        inboxBusy = true
        defer { inboxBusy = false }
        do {
            inbox = try await api.setConnector("mail", feed: .inbox, on: on).inbox ?? on
        } catch {
            model.show(error)
        }
    }
    #endif

    /// Deletes the accounts, says why when one could not be (the row comes back with the reload), then reloads.
    private func delete(_ ids: [String]) async {
        guard let api = capturedAPI else { return }
        for id in ids {
            do {
                try await api.deleteMailAccount(id)
            } catch {
                model.show(error)
            }
        }
        await load()
    }
}

/// The password footer for a QQ / NetEase / Gmail / iCloud address: where its authorization code or app password is made, and a button to that page (#5123, #9389).
private struct CodeGuideSteps: View {
    let guide: CodeGuide
    @Environment(\.openURL) private var openURL

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            switch guide.provider {
            case .qq:
                Text("Servers fill in automatically. The password is an authorization code, not your QQ password: on a computer, open QQ Mail on the web, go to Settings › Account & Security › Security Settings, turn on “POP3/IMAP/SMTP/Exchange/CardDAV service”, verify as prompted, then tap “Generate authorization code” and paste the 16-character code above.")
            case .netease:
                Text("Servers fill in automatically. The password is an authorization code, not your login password: on a computer, open NetEase Mail on the web, go to Settings › POP3/SMTP/IMAP and turn on “IMAP/SMTP service”. After you verify with your phone as prompted, the code is shown: paste it above.")
            case .gmail:
                Text("The password is an app password, not your Google password: turn on 2-Step Verification for the Google account, then open App passwords, create one and paste the 16-character password above.")
            case .icloud:
                Text("The password is an app-specific password, not your Apple Account password: sign in to your Apple Account, open Sign-In and Security › App-Specific Passwords, create one and paste it above.")
            }
            Button { openURL(guide.webMail) } label: {
                Label(guide.buttonTitle, systemImage: Theme.Icon.safari)
                    .lineLimit(1)
            }
            .font(Theme.Font.caption)
            .accessibilityIdentifier("mail.codeGuide.open")
        }
    }
}

private extension CodeGuide {
    var buttonTitle: String {
        switch provider {
        case .qq: String(localized: "Open QQ Mail on the web")
        case .netease: String(localized: "Open NetEase Mail on the web")
        case .gmail: String(localized: "Open Google App passwords")
        case .icloud: String(localized: "Open Apple Account")
        }
    }
}

/// An account's provider: Gmail's and Lark's own marks, an envelope for any other IMAP server.
struct MailProviderMark: View {
    var provider: String

    var body: some View {
        Group {
            switch provider {
            case "gmail": BrandMark(Theme.Brand.gmail, side: Theme.Size.wellXS)
            case "outlook": BrandMark(Theme.Brand.microsoft, side: Theme.Size.wellXS)
            case "feishu": BrandMark(Theme.Brand.lark, side: Theme.Size.wellXS)
            default: Image(systemName: "envelope.circle.fill").resizable().scaledToFit().foregroundStyle(Theme.accent)
                .scaledFrame(width: Theme.Size.wellXS, height: Theme.Size.wellXS)
            }
        }
    }
}

/// A provider's sign-in button as Google's branding guidelines draw it (developers.google.com/identity/branding-guidelines),
/// which Microsoft's allow too: the mark on white with a gray outline in light mode, on #131314 in dark mode; not the
/// app's accent.
struct AccountSignInLabel: View {
    @Environment(\.colorScheme) private var scheme
    var mark: String
    var title: String
    var busy = false

    var body: some View {
        let dark = scheme == .dark
        HStack(spacing: Theme.Space.m) {
            if busy { ProgressView().controlSize(.small) } else {
                BrandMark(mark, side: Theme.Size.iconXS)
            }
            Text(title).font(Theme.Font.heading).lineLimit(1)
        }
        .foregroundStyle(Color(hex: dark ? 0xE3E3E3 : 0x1F1F1F))
        .scaledFrame(maxWidth: .infinity, minHeight: Theme.Size.avatarXL)
        .background(Color(hex: dark ? 0x131314 : 0xFFFFFF), in: .capsule)
        .overlay(Capsule().stroke(Color(hex: dark ? 0x8E918F : 0x747775), lineWidth: 1))
        .contentShape(.capsule)
    }
}

struct AddMailAccountView: View {
    var settingsAPI: APIClient? = nil
    @State private var capturedAPI: APIClient?
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    @Environment(\.webAuthenticationSession) private var webAuth
    typealias Kind = MailAccountForm.Kind
    @State private var form = MailAccountForm()
    @State private var saving = false
    @State private var error: String?

    var body: some View {
        NavigationStack {
            Form {
                Picker("Type", selection: $form.kind) { ForEach(Kind.allCases) { Text($0.title).tag($0) } }
                    .pickerStyle(.segmented)
                    .listRowBackground(Color.clear)
                if form.kind == .gmail && form.gmailAppPassword {
                    // #2442: this hub has no Google OAuth client, so there is nothing to sign in with: say who sets it
                    // up, and add the account with an app password meanwhile. The banner shows three lines at most:
                    // the rest is in the footer.
                    Section {
                        NoticeBanner(text: String(localized: "Google sign-in isn't set up on this hub: an admin adds google.client_id to manager.json."))
                            .listRowBackground(Color.clear)
                            .listRowInsets(EdgeInsets())
                    }
                    Section {
                        TextField(String(localized: "Gmail address"), text: $form.email).keyboardType(.emailAddress).textInputAutocapitalization(.never).autocorrectionDisabled()
                        SecretField(String(localized: "App password"), filled: String(localized: "Filled in. Tap Connect."), text: $form.password, identifier: "mail.password")
                    } footer: {
                        CodeGuideSteps(guide: .gmailAppPassword)
                    }
                } else if form.kind == .gmail {
                    Section {
                        Button { Task { await signInWithGoogle() } } label: {
                            AccountSignInLabel(mark: Theme.Brand.google, title: saving ? String(localized: "Connecting to Gmail…") : String(localized: "Sign In with Google"), busy: saving)
                        }
                        .buttonStyle(.plain)
                        .disabled(saving)
                        .listRowBackground(Color.clear)
                        .listRowInsets(EdgeInsets())
                    } footer: {
                        Text("Choose an account on Google and let Persona send and receive mail. No password needed. You can revoke access anytime under “Third-party apps & services” in your Google Account; if access expires, just sign in again.")
                    }
                } else if form.kind == .outlook {
                    OutlookSignInSection(api: settingsAPI ?? capturedAPI, error: $error) { dismiss() }
                } else {
                    Section {
                        TextField(String(localized: "Email address"), text: $form.email).keyboardType(.emailAddress).textInputAutocapitalization(.never).autocorrectionDisabled()
                        // The mail server's password or a code made for one client, handed to the hub (kept there,
                        // encrypted): not this app's password, so not offered to the system's passwords (#1598).
                        SecretField(String(localized: "Password / app password"), filled: String(localized: "Filled in. Tap Connect."), text: $form.password, identifier: "mail.password")
                    } footer: {
                        switch form.kind {
                        case .gmail, .outlook: EmptyView()
                        case .feishu: Text("Lark Mail: the servers are always imap.larkoffice.com:993 and smtp.larkoffice.com:465 (SSL), so just enter your address and password. Use the third-party client password from your Lark Mail settings.")
                        case .imap:
                            if let guide = form.codeGuide {
                                CodeGuideSteps(guide: guide)
                            } else {
                                Text("Servers fill in automatically for QQ, 163, iCloud and similar. Most mail providers in China need an authorization code instead of your login password. For Outlook, use the “Outlook” option above.")
                            }
                        }
                    }
                }
                if form.kind == .imap {
                    Section("Servers (Optional, Auto-Detected)") {
                        TextField(String(localized: "IMAP server"), text: $form.imapHost).textInputAutocapitalization(.never).autocorrectionDisabled()
                        TextField(String(localized: "IMAP port"), text: $form.imapPort).keyboardType(.numberPad)
                        TextField(String(localized: "SMTP server"), text: $form.smtpHost).textInputAutocapitalization(.never).autocorrectionDisabled()
                        TextField(String(localized: "SMTP port"), text: $form.smtpPort).keyboardType(.numberPad)
                    }
                }
                if let error { Section { Text(error).foregroundStyle(Theme.danger).font(Theme.Font.caption) } }
                Section {
                } footer: {
                    // 2026-11-01: 「AI 一键添加」 (paste and recognize) is gone; Persona adds accounts itself (mail_account_add).
                    Label("You can also just tell Persona “Add a mail account for me”, give it the address and password, and confirm on your phone.", systemImage: Theme.Icon.ai)
                }
            }
            .themedPage()
            .navigationTitle("Add Mail Account")
            .navigationBarTitleDisplayMode(.inline)
            // Ask before offering "Sign in with Google" (#2442); an older hub or a failed read keeps the button.
            .task { form.gmailAppPassword = (try? await requestAPI()?.googleConfig())?.configured == false }
            .toolbar {
                SheetClose { dismiss() }
                if form.request != nil {
                    ToolbarItem(placement: .confirmationAction) {
                        Button { Task { await save() } } label: { if saving { ProgressView() } else { Text("Connect [V N C Page a55741]") } }
                            .disabled(saving || form.email.isEmpty || form.password.isEmpty)
                    }
                }
            }
        }
    }

    private func requestAPI() -> APIClient? {
        if capturedAPI == nil { capturedAPI = settingsAPI ?? model.api?.currentAssistantSettings() }
        return capturedAPI
    }

    /// Gmail: Google's consent page in the system browser, then the hub swaps the code for a refresh token.
    private func signInWithGoogle() async {
        guard let api = requestAPI() else { return }
        saving = true
        defer { saving = false }
        error = nil
        do {
            let start = try await api.googleSignInStart()
            let callback = try await webAuth.authenticate(using: start.authURL, callback: .customScheme(start.callbackScheme),
                                                          preferredBrowserSession: .shared, additionalHeaderFields: [:])
            let items = URLComponents(url: callback, resolvingAgainstBaseURL: false)?.queryItems ?? []
            let value = { (name: String) in items.first(where: { $0.name == name })?.value }
            if value("error") == "access_denied" { return }
            _ = try await api.googleSignInFinish(.init(state: value("state") ?? start.state, code: value("code"), error: value("error")))
            Haptics.success()
            dismiss()
        } catch let e as ASWebAuthenticationSessionError where e.code == .canceledLogin {
            return
        } catch {
            if let shown = error.shown { self.error = shown; Haptics.error() }
        }
    }

    private func save() async {
        guard let api = requestAPI(), let req = form.request else { return }
        saving = true
        defer { saving = false }
        do {
            _ = try await api.addMailAccount(req)
            Haptics.success()
            dismiss()
        } catch {
            self.error = error.shown
        }
    }
}
