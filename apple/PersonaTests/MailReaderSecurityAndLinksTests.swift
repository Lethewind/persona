import Foundation
import Testing
@testable import Persona

struct MailReaderSecurityAndLinksTests {
    @Test func htmlSanitizerStripsScriptsFramesHandlersAndUnsafeSchemes() {
        let dirty = """
        <p onclick="alert(1)">Hello</p>
        <script>alert('xss')</script>
        <iframe src="https://evil.example/frame"></iframe>
        <form action="https://evil.example/steal"><input name="x"></form>
        <meta http-equiv="refresh" content="0;url=https://evil.example">
        <a href="javascript:alert(2)">Bad Link</a>
        <a href="https://example.com/ok">Good Link</a>
        <img src="data:text/html,<script>alert(3)</script>">
        <img src="data:image/png;base64,iVBORw0KGgo=">
        <style>@import url("https://evil.example/a.css"); body { background: url(javascript:alert(4)); }</style>
        """
        let clean = MailHTMLSanitizer.sanitizeFragment(dirty)
        #expect(!clean.localizedCaseInsensitiveContains("<script"))
        #expect(!clean.localizedCaseInsensitiveContains("<iframe"))
        #expect(!clean.localizedCaseInsensitiveContains("<form"))
        #expect(!clean.localizedCaseInsensitiveContains("<meta"))
        #expect(!clean.localizedCaseInsensitiveContains("onclick="))
        #expect(!clean.localizedCaseInsensitiveContains("javascript:"))
        #expect(!clean.localizedCaseInsensitiveContains("@import"))
        #expect(!clean.localizedCaseInsensitiveContains("data:text/html"))
        #expect(clean.contains("Hello"))
        #expect(clean.contains("https://example.com/ok"))
        #expect(clean.contains("data:image/png;base64,iVBORw0KGgo="))

        let doc = MailHTMLSanitizer.document(from: dirty)
        #expect(doc.contains("Content-Security-Policy"))
        #expect(doc.contains("default-src 'none'"))
        #expect(doc.contains("no-referrer"))
    }

    @Test func htmlSanitizerAllowsOnlySafeWebAndMailtoLinks() throws {
        #expect(MailHTMLSanitizer.safeMailHref(try #require(URL(string: "https://example.com/path"))))
        #expect(MailHTMLSanitizer.safeMailHref(try #require(URL(string: "http://example.com"))))
        #expect(MailHTMLSanitizer.safeMailHref(try #require(URL(string: "mailto:user@example.com"))))
        #expect(!MailHTMLSanitizer.safeMailHref(try #require(URL(string: "javascript:alert(1)"))))
        #expect(!MailHTMLSanitizer.safeMailHref(try #require(URL(string: "file:///etc/passwd"))))
        #expect(!MailHTMLSanitizer.safeMailHref(try #require(URL(string: "https://user:pass@example.com"))))
        #expect(!MailHTMLSanitizer.safeMailHref(try #require(URL(string: "mailto://evil.example"))))
    }

    @Test func platformLinksBuildAppleMailAndValidateWebmailURLs() throws {
        let apple = try #require(MailPlatformLink.appleMailURL(messageID: "<CA+123/456@mail.gmail.com>"))
        #expect(apple.absoluteString == "message://%3CCA%2B123%2F456%40mail.gmail.com%3E")
        #expect(MailPlatformLink.appleMailURL(messageID: nil) == nil)
        #expect(MailPlatformLink.appleMailURL(messageID: "  ") == nil)
        #expect(MailPlatformLink.appleMailURL(messageID: "<bad\r\nid@example.com>") == nil)

        let decoder = JSONDecoder()
        let gmailMessage = try decoder.decode(MailMessage.self, from: Data(#"""
        {
          "account_id": "acc1",
          "uid": 10,
          "message_id": "<m1@example.com>",
          "open_url": "https://mail.google.com/mail/u/?authuser=me%40example.com#search/rfc822msgid%3Am1%40example.com",
          "attachments": [{"id": "att_1", "filename": "report.pdf", "mime": "application/pdf", "size": 1024}]
        }
        """#.utf8))
        #expect(gmailMessage.attachments?.first?.id == "att_1")
        let gmailURL = try #require(MailPlatformLink.webmailURL(message: gmailMessage, account: nil))
        #expect(MailPlatformLink.isExactDeepLink(gmailURL))
        #expect(MailPlatformLink.providerName(for: gmailURL) == "Gmail")

        let qqAccount = try decoder.decode(MailAccount.self, from: Data(#"""
        {"id": "acc2", "email": "user@qq.com", "web_url": "https://mail.qq.com"}
        """#.utf8))
        let badMessage = try decoder.decode(MailMessage.self, from: Data(#"""
        {"account_id": "acc2", "uid": 11, "open_url": "javascript:alert(1)"}
        """#.utf8))
        let qqURL = try #require(MailPlatformLink.webmailURL(message: badMessage, account: qqAccount))
        #expect(qqURL.absoluteString == "https://mail.qq.com")
        #expect(!MailPlatformLink.isExactDeepLink(qqURL))
    }

    @Test func threadSelectionPreservesPinnedOlderUIDAcrossThreadAdvancement() {
        // Explicit older UID stays selected when a new message advances summary.uid in the same thread.
        #expect(MailThreadSelection.reconciledPinnedUID(100, summaryUID: 102, effectiveUIDs: [100, 101, 102]) == 100)
        // Latest-following mode stays nil when a new message arrives.
        #expect(MailThreadSelection.reconciledPinnedUID(nil, summaryUID: 102, effectiveUIDs: [100, 101, 102]) == nil)
        // Switching to another thread clears the stale pin.
        #expect(MailThreadSelection.reconciledPinnedUID(100, summaryUID: 201, effectiveUIDs: [200, 201]) == nil)
        // Pinning the same UID as summary.uid normalizes back to nil (follow latest).
        #expect(MailThreadSelection.reconciledPinnedUID(100, summaryUID: 100, effectiveUIDs: [100]) == nil)
    }
}
