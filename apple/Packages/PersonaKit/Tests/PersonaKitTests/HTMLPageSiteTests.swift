import Foundation
import Testing
@testable import PersonaKit

/// What an .html preview's own address serves (#38241).
struct HTMLPageSiteTests {
    let folder = "/w/docs/改版 对比"

    private func url(_ relative: String) -> URL? {
        HTMLPageSite.address(of: folder + "/index.html").flatMap { URL(string: relative, relativeTo: $0)?.absoluteURL }
    }

    @Test func thePageHasAnAddressOfItsOwn() throws {
        let page = try #require(HTMLPageSite.address(of: folder + "/a#b?.html"))
        #expect(page.scheme == HTMLPageSite.scheme && page.host == HTMLPageSite.host)
        #expect(page.fragment == nil && page.query == nil) // a name with # and ? stays the name
        #expect(HTMLPageSite.file(for: page, folder: folder) == folder + "/a#b?.html")
        #expect(HTMLPageSite.isPage(try #require(URL(string: "#part", relativeTo: page)?.absoluteURL), page))
        #expect(!HTMLPageSite.isPage(try #require(url("other.html")), page))
    }

    @Test func filesInThePagesFolderAndBelow() throws {
        #expect(HTMLPageSite.file(for: try #require(url("data.json")), folder: folder) == folder + "/data.json")
        #expect(HTMLPageSite.file(for: try #require(url("./shots/首页 改前.png?v=2#x")), folder: folder) == folder + "/shots/首页 改前.png")
        #expect(HTMLPageSite.file(for: try #require(url("shots/../app.js")), folder: folder) == folder + "/app.js")
        // A page in a hidden folder still loads what is beside it.
        let hidden = "/w/.cache/report"
        let inHidden = try #require(HTMLPageSite.address(of: hidden + "/index.html").flatMap { URL(string: "a.css", relativeTo: $0)?.absoluteURL })
        #expect(HTMLPageSite.file(for: inHidden, folder: hidden) == hidden + "/a.css")
    }

    @Test func nothingElse() throws {
        for ref in ["../README.md", "../../etc/hosts.txt", "/etc/hosts.txt", "..%2F..%2Fsecret.txt", "%2E%2E/x.txt", "%2e%2e%2fx.txt",
                    "a%5C..%5Cx.txt", ".git/config.txt", "shots/.hidden.png", ".env.json", "id_rsa", "key.pem", "db.sqlite", "notes.yaml",
                    "x%00.png", "."] {
            #expect(HTMLPageSite.file(for: try #require(url(ref)), folder: folder) == nil, "\(ref)")
        }
        for other in ["https://example.com/w/docs/改版%20对比/a.png", "persona-page://other/w/docs/改版%20对比/a.png",
                      "persona-sealed://file/w/docs/改版%20对比/a.png"] {
            #expect(HTMLPageSite.file(for: try #require(URL(string: other)), folder: folder) == nil, "\(other)")
        }
        // A folder that only starts with the page's folder's name is another folder.
        #expect(HTMLPageSite.file(for: try #require(url("../改版 对比2/a.png")), folder: folder) == nil)
    }

    /// Each kind a page may load goes out with its own type (with `nosniff`, a script or style sheet sent as
    /// application/octet-stream would not run).
    @Test func eachTypeHasItsMediaType() {
        for ext in HTMLPageSite.types { #expect(HTMLResources.mime("a." + ext) != "application/octet-stream", "\(ext)") }
    }
}

/// The switches kept per file (#38241).
struct HTMLPreviewChoicesTests {
    private func store() -> HTMLPreviewChoices {
        let name = "HTMLPreviewChoicesTests." + UUID().uuidString
        let defaults = UserDefaults(suiteName: name)!
        defaults.removePersistentDomain(forName: name)
        return HTMLPreviewChoices(defaults: defaults)
    }

    @Test func keptPerFile() {
        let s = store()
        let a = HTMLPreviewChoices.file(group: "home", machine: "mac", path: "/w/a.html")
        let b = HTMLPreviewChoices.file(group: "home", machine: "mac", path: "/w/b.html")
        let c = HTMLPreviewChoices.file(group: "home", machine: "linux", path: "/w/a.html")
        #expect(s.choice(for: a) == .off)
        s.set(.init(scripts: true, network: true), for: a)
        s.set(.init(scripts: true, network: false), for: b)
        #expect(s.choice(for: a) == .init(scripts: true, network: true))
        #expect(s.choice(for: b) == .init(scripts: true, network: false))
        #expect(s.choice(for: c) == .off) // the same path on another computer is another file
        // The same page in two archives is two files, and neither is the archive's own path.
        let one = HTMLPreviewChoices.file(group: "home", machine: "mac", path: "/w/one.zip", entry: "site/index.html")
        let two = HTMLPreviewChoices.file(group: "home", machine: "mac", path: "/w/two.zip", entry: "site/index.html")
        s.set(.init(scripts: true, network: true), for: one)
        #expect(s.choice(for: two) == .off)
        #expect(s.choice(for: HTMLPreviewChoices.file(group: "home", machine: "mac", path: "/w/one.zip")) == .off)
        s.set(.off, for: a)
        #expect(s.choice(for: a) == .off)
        s.forgetAll()
        #expect(s.choice(for: b) == .off)
    }

    @Test func onlyTheLastFilesAreKept() {
        let s = store()
        for i in 0...HTMLPreviewChoices.limit { s.set(.init(scripts: true, network: false), for: "f\(i)") }
        #expect(s.choice(for: "f0") == .off)
        #expect(s.choice(for: "f1").scripts && s.choice(for: "f\(HTMLPreviewChoices.limit)").scripts)
        s.set(.init(scripts: true, network: true), for: "f1") // used again: kept longest
        s.set(.init(scripts: true, network: false), for: "g")
        #expect(s.choice(for: "f1").network && s.choice(for: "f2") == .off)
    }
}
