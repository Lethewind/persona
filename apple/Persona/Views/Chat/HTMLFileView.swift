import PersonaKit
import SwiftUI
import WebKit

/// An .html file previewed in isolation (docs/apple/ios.md「File viewer」): a web view of its own with no website data kept,
/// scripts off and every network load blocked unless the ⋯ menu turns them on; the page cannot navigate (a link is
/// opened the app's way instead). Files next to it (pictures, style sheets, fonts, scripts) are read from the machine
/// through the hub and put into the page first (`HTMLResources`), so they show with the network off. The page is shown
/// at an address of its own (`HTMLPageSite`, #38241), where what its script asks for beside it is read the same way.
struct HTMLFileView: View {
    let html: String
    /// The page's path on the machine, and how to read a file there.
    let path: String
    let fetch: HTMLResources.Fetch
    let scripts: Bool
    let network: Bool
    var onLink: (URL) -> Void
    @State private var page: HTMLResources.Result?

    var body: some View {
        VStack(spacing: 0) {
            Label(note, systemImage: scripts || network ? Theme.Icon.allowEverything : Theme.Icon.permissions)
                .font(Theme.Font.label)
                .foregroundStyle(scripts || network ? Theme.cautionText : Color.secondary)
                .lineLimit(1)
                .frame(maxWidth: .infinity, alignment: .leading)
                .padding(.horizontal, Theme.Space.page)
                .padding(.vertical, Theme.Space.s)
            if let page {
                IsolatedWebView(html: page.html, scripts: scripts, network: network, site: site, onLink: onLink)
                    .id([String(scripts), String(network), path]) // the settings apply when a web view is made
                    .accessibilityIdentifier("file-html")
            } else {
                ProgressView().frame(maxWidth: .infinity, maxHeight: .infinity)
            }
        }
        .task(id: html) { page = await HTMLResources.inline(html, dir: dir, fetch: fetch) }
    }

    private var dir: String { (path as NSString).deletingLastPathComponent }

    private var site: HTMLPageServer.Site? {
        let folder = HTMLResources.resolve(dir, ".")
        let name = (path as NSString).lastPathComponent
        return HTMLPageSite.address(of: (folder == "/" ? "" : folder) + "/" + name).map { .init(address: $0, folder: folder, fetch: fetch) }
    }

    private var note: String {
        let base = switch (scripts, network) {
        case (false, false): String(localized: "Isolated preview: scripts and network are off. Turn them on in ⋯")
        case (true, false): String(localized: "Scripts on, network still off")
        case (false, true): String(localized: "Network on, scripts still off")
        case (true, true): String(localized: "Scripts and network are on")
        }
        guard let page, page.loaded + page.missing > 0 else { return base }
        return page.missing > 0 ? String(localized: "\(base) · \(page.loaded) files from the same folder loaded, \(page.missing) missing")
            : String(localized: "\(base) · loaded \(page.loaded) files from the same folder")
    }
}

/// An HTML piece shown inline in isolation (a notebook's HTML result, docs/apple/ios.md「File viewer」): scripts and the
/// network off, a light stylesheet for tables, as tall as its content (sideways inside when wide); `failed` when it
/// does not load, for the text version to stand in.
struct HTMLSnippetView: View {
    let html: String
    var failed: () -> Void
    @State private var height: CGFloat = 0
    @Environment(\.openURL) private var openURL

    /// Tables and text in a notebook's HTML results look like the notebook's own (pandas leaves styling to the page); at
    /// the device's width (without a viewport the piece was laid out 980 px wide and shrunk to an unreadable table).
    static let style = """
        <meta name="viewport" content="width=device-width, initial-scale=1">
        <style>:root{color-scheme:light dark}body{margin:0;font:13px -apple-system,system-ui,sans-serif}
        table{border-collapse:collapse}th,td{border:1px solid rgba(128,128,128,.35);padding:3px 8px;text-align:right}
        th{font-weight:600}tr:nth-child(even) td{background:rgba(128,128,128,.08)}</style>
        """

    var body: some View {
        IsolatedWebView(html: Self.style + html, scripts: false, network: false, onLink: { openURL($0) },
                        onHeight: { height = $0 }, onFail: failed)
            .frame(height: max(height, Theme.Size.wellS))
            .accessibilityIdentifier("notebook-html")
    }
}

/// Blocks every load but the page itself (a string's page is about: or applewebdata:, a file's is its own address, whose
/// handler decides what else it answers) and inline data. One rule a scheme: content rule filters have no `|` (with one
/// the list did not compile and the page was not shown).
private let offlineRules = "[" + (
    [#"{"trigger":{"url-filter":".*"},"action":{"type":"block"}}"#] +
    ["about", "applewebdata", HTMLPageSite.scheme, "data", "blob"].map { #"{"trigger":{"url-filter":"^\#($0):"},"action":{"type":"ignore-previous-rules"}}"# }
).joined(separator: ",") + "]"

@MainActor
private func isolatedWebView(scripts: Bool, network: Bool, coordinator: IsolatedWebViewCoordinator) -> WKWebView {
    let config = WKWebViewConfiguration()
    config.websiteDataStore = .nonPersistent()
    config.defaultWebpagePreferences.allowsContentJavaScript = scripts
    config.preferences.javaScriptCanOpenWindowsAutomatically = false
    config.dataDetectorTypes = []
    if let server = coordinator.server { config.setURLSchemeHandler(server, forURLScheme: HTMLPageSite.scheme) }
    let web = WKWebView(frame: .zero, configuration: config)
    #if os(iOS)
    CallMediaGuard.shared.register(web) // a file's media stays still while a system call is live
    #endif
    web.navigationDelegate = coordinator
    web.uiDelegate = coordinator
    return web
}

@MainActor
final class IsolatedWebViewCoordinator: NSObject, WKNavigationDelegate, WKUIDelegate {
    var onLink: (URL) -> Void
    /// The content's height once loaded (snippets size to it); a load that failed.
    var onHeight: ((CGFloat) -> Void)?
    var onFail: (() -> Void)?
    var loaded: String?
    /// A file's page: what answers its own address (nil: a piece of HTML, shown at about:blank).
    var server: HTMLPageServer?
    init(onLink: @escaping (URL) -> Void) { self.onLink = onLink }

    func webView(_ webView: WKWebView, didFinish navigation: WKNavigation!) {
        guard let onHeight else { return }
        // The app's own script, which runs with the page's scripts off.
        webView.evaluateJavaScript("document.documentElement.scrollHeight") { value, _ in
            if let h = value as? NSNumber { MainActor.assumeIsolated { onHeight(CGFloat(truncating: h)) } }
        }
    }

    func webView(_ webView: WKWebView, didFail navigation: WKNavigation!, withError error: Error) { onFail?() }

    /// The page's address: nothing relative resolves against it (the files next to it are on the machine).
    static let blank = URL(string: "about:blank")

    func load(_ html: String, in web: WKWebView, network: Bool) {
        guard loaded != html else { return }
        loaded = html
        let show = { [server] in
            if let server {
                server.page = html
                web.load(URLRequest(url: server.site.address))
            } else {
                web.loadHTMLString(html, baseURL: Self.blank)
            }
        }
        guard !network else {
            show()
            return
        }
        Task {
            if let rules = try? await WKContentRuleListStore.default().compileContentRuleList(forIdentifier: "persona-html-offline",
                                                                                            encodedContentRuleList: offlineRules) {
                web.configuration.userContentController.add(rules)
                show()
            } else {
                // No rules, no page: never show it with the network open by accident.
                web.loadHTMLString("<p>\(String(localized: "Can't isolate the network, so this page isn't shown"))</p>", baseURL: Self.blank)
            }
        }
    }

    /// Only the page itself (a link to a part of it too): a tapped link goes to the app (the in-app link sheet), anything
    /// else stays put.
    func webView(_ webView: WKWebView, decidePolicyFor action: WKNavigationAction) async -> WKNavigationActionPolicy {
        let url = action.request.url
        let page = url.flatMap { url in server.map { HTMLPageSite.isPage(url, $0.site.address) } } ?? false
        if action.navigationType == .linkActivated, let url, !page {
            if url.scheme == "http" || url.scheme == "https" { onLink(url) }
            return .cancel
        }
        let own = page || ["about", "applewebdata"].contains(url?.scheme ?? "")
        return own || action.targetFrame?.isMainFrame == false ? .allow : .cancel
    }

    /// target=_blank and window.open: the same as a link.
    func webView(_ webView: WKWebView, createWebViewWith configuration: WKWebViewConfiguration, for action: WKNavigationAction,
                 windowFeatures: WKWindowFeatures) -> WKWebView? {
        if let url = action.request.url, url.scheme == "http" || url.scheme == "https" { onLink(url) }
        return nil
    }
}

struct IsolatedWebView: UIViewRepresentable {
    let html: String
    let scripts: Bool
    let network: Bool
    /// A file's page: its own address and the files beside it (nil: a piece of HTML at about:blank).
    var site: HTMLPageServer.Site? = nil
    var onLink: (URL) -> Void
    var onHeight: ((CGFloat) -> Void)? = nil
    var onFail: (() -> Void)? = nil

    func makeCoordinator() -> IsolatedWebViewCoordinator {
        let c = IsolatedWebViewCoordinator(onLink: onLink)
        c.server = site.map(HTMLPageServer.init)
        c.onHeight = onHeight
        c.onFail = onFail
        return c
    }

    func makeUIView(context: Context) -> WKWebView {
        let web = isolatedWebView(scripts: scripts, network: network, coordinator: context.coordinator)
        context.coordinator.load(html, in: web, network: network)
        return web
    }

    func updateUIView(_ web: WKWebView, context: Context) {
        context.coordinator.onLink = onLink
        context.coordinator.load(html, in: web, network: network)
    }
}

/// Answers an .html file's own address (`HTMLPageSite`, #38241): the page from memory; a file the page asks for in its
/// folder or below, of a kind a web page loads (`HTMLPageSite.file`), read from the machine through the hub; nothing else
/// (not found). At most `HTMLPageSite.maxFiles` reads in one showing, each up to the fetch's limit.
@MainActor final class HTMLPageServer: NSObject, WKURLSchemeHandler {
    struct Site {
        let address: URL
        /// The page's folder on the machine (absolute).
        let folder: String
        let fetch: HTMLResources.Fetch
    }

    let site: Site
    var page = ""
    private var open: [ObjectIdentifier: any WKURLSchemeTask] = [:]
    private var reads: [ObjectIdentifier: Task<Void, Never>] = [:]
    private var count = 0

    init(site: Site) { self.site = site }

    func webView(_ webView: WKWebView, start task: any WKURLSchemeTask) {
        guard let url = task.request.url, task.request.httpMethod == "GET" else { return answer(task, nil) }
        if HTMLPageSite.isPage(url, site.address) { return answer(task, Data(page.utf8), type: "text/html; charset=utf-8") }
        guard let path = HTMLPageSite.file(for: url, folder: site.folder), count < HTMLPageSite.maxFiles else { return answer(task, nil) }
        count += 1
        let id = ObjectIdentifier(task), fetch = site.fetch
        open[id] = task
        reads[id] = Task { [weak self] in
            let data = await fetch(path)
            self?.finish(id, data, type: HTMLResources.mime(path))
        }
    }

    func webView(_ webView: WKWebView, stop task: any WKURLSchemeTask) {
        let id = ObjectIdentifier(task)
        open[id] = nil
        reads.removeValue(forKey: id)?.cancel()
    }

    /// A read done: answered unless the page stopped asking meanwhile (a stopped task must not be answered).
    private func finish(_ id: ObjectIdentifier, _ data: Data?, type: String) {
        reads[id] = nil
        guard let task = open.removeValue(forKey: id) else { return }
        answer(task, data, type: type)
    }

    private func answer(_ task: any WKURLSchemeTask, _ data: Data?, type: String = "text/plain") {
        guard let url = task.request.url,
              let response = HTTPURLResponse(url: url, statusCode: data == nil ? 404 : 200, httpVersion: "HTTP/1.1",
                                             headerFields: ["Content-Type": type, "Content-Length": String(data?.count ?? 0),
                                                            "Cache-Control": "no-store", "X-Content-Type-Options": "nosniff"]) else {
            return task.didFailWithError(URLError(.badURL))
        }
        task.didReceive(response)
        if let data { task.didReceive(data) }
        task.didFinish()
    }
}
