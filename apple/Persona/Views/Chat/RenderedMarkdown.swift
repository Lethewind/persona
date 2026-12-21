import CryptoKit
import ImageIO
import MarkdownUI
import PersonaKit
import SwiftUI
import UniformTypeIdentifiers
import WebKit

/// Formulas (KaTeX) and diagrams (Mermaid) drawn into pictures for Markdown (docs/apple/ios.md「Math and diagrams」): one hidden web
/// view loads the bundled `render.html` (no network: its content security policy and a rule list block everything
/// but the bundle), draws one thing at a time and snapshots it; pictures are kept in memory and on disk by what was
/// drawn. Formulas are drawn black and shown as template images, so they take the text's color in both appearances;
/// a diagram is drawn once per appearance in Mermaid's light or dark theme.
@MainActor
final class MarkdownRenderer {
    static let shared = MarkdownRenderer()

    nonisolated enum Kind: String, Sendable {
        case inlineMath, displayMath, mermaid
    }

    struct Failure: Error, LocalizedError {
        let message: String
        let isRetryable: Bool
        var errorDescription: String? { message }

        static var timedOut: Self { Self(message: String(localized: "Timed out"), isRetryable: true) }
        static var unavailable: Self { Self(message: String(localized: "Nothing was drawn"), isRetryable: true) }
    }

    /// Diagrams wider than this are drawn at this width (and shown smaller, opened full size).
    static let maxWidth: CGFloat = 2048

    /// What the page drew: its box in the page, and for a formula in a line of text where its line is in the page.
    nonisolated struct Drawing: Sendable, Equatable {
        var rect: CGRect
        var line: Line? = nil
    }

    /// A formula's baseline and the top and bottom of its TeX box (KaTeX's struts), in the page (`render.js`, `line`).
    nonisolated struct Line: Sendable, Equatable {
        var baseline: CGFloat
        var top: CGFloat
        var bottom: CGFloat
    }

    private let images = NSCache<NSString, UIImage>()
    /// Source diagnostics, by key. The same invalid source does not need to be parsed again.
    private let failures = NSCache<NSString, NSString>()
    private let timeout: Duration
    private let makePage: () throws -> any MarkdownRenderPage
    private var web: (any MarkdownRenderPage)?
    private var loaded = false
    private var pendingStep: (id: UUID, fail: (Failure) -> Void)?
    /// The drawings asked for and not done yet, by key: whoever asks for one already asked for waits for the same one.
    private var jobs: [String: Job] = [:]
    /// The keys of those not begun, oldest first: the web view draws one thing at a time.
    private var waiting: [String] = []
    private var drawing = false
    private let dir: URL

    init(
        timeout: Duration = .seconds(15),
        cacheDirectory: URL = URL.cachesDirectory.appending(path: "markdown-render", directoryHint: .isDirectory),
        makePage: @escaping () throws -> any MarkdownRenderPage = { try WebKitMarkdownRenderPage() }
    ) {
        self.timeout = timeout
        self.dir = cacheDirectory
        self.makePage = makePage
        images.totalCostLimit = 48 << 20
        failures.countLimit = 256
    }

    /// A drawing asked for, and those waiting for it (each by its own id, so one can stop waiting alone).
    private final class Job {
        let kind: Kind
        let source: String
        let dark: Bool
        let points: CGFloat
        var waiters: [UUID: CheckedContinuation<UIImage, Error>] = [:]

        init(kind: Kind, source: String, dark: Bool, points: CGFloat) {
            self.kind = kind
            self.source = source
            self.dark = dark
            self.points = points
        }
    }

    /// Part of every key: bumped when the drawing changes (the bundled scripts, the template), so old pictures go.
    /// 10: inline formulas cropped to themselves and carrying their baseline (`InlineFormula`).
    nonisolated static let version = "10"

    nonisolated static func key(_ kind: Kind, _ source: String, dark: Bool, points: CGFloat) -> String {
        let id = [version, kind.rawValue, source, kind == .mermaid && dark ? "dark" : "", String(Int(points * 10))].joined(separator: "\n")
        return SHA256.hash(data: Data(id.utf8)).prefix(16).map { String(format: "%02x", $0) }.joined()
    }

    func cached(_ kind: Kind, _ source: String, dark: Bool, points: CGFloat) -> UIImage? {
        images.object(forKey: Self.key(kind, source, dark: dark, points: points) as NSString)
    }

    /// The picture, drawn when no copy is kept; throws with KaTeX's or Mermaid's message when the source is wrong.
    /// `cancellable`: when the asking task is cancelled (its view went away, or asks for another source now), it stops
    /// waiting with `CancellationError`, and a drawing nobody waits for any more is not begun. One already begun is
    /// finished and kept.
    func image(_ kind: Kind, _ source: String, dark: Bool, points: CGFloat, cancellable: Bool = false) async throws -> UIImage {
        if cancellable { try Task.checkCancellation() }
        let key = Self.key(kind, source, dark: dark, points: points)
        if let image = images.object(forKey: key as NSString) { return image }
        if let message = failures.object(forKey: key as NSString) { throw Failure(message: message as String, isRetryable: false) }
        // A Full Page strip waits for this (#1609).
        let fullPageLoad = FullPageLoads.shared.begin()
        defer { FullPageLoads.shared.end(fullPageLoad) }
        let file = dir.appending(path: key + ".png")
        let scale = Self.screenScale, template = kind != .mermaid
        let diskImage = await Task.detached(priority: .userInitiated, operation: { Self.decode(file, scale: scale, template: template) }).value
        if cancellable { try Task.checkCancellation() }
        if let image = diskImage {
            store(image, key)
            return image
        }
        let waiter = UUID()
        let image = try await withTaskCancellationHandler {
            try await withCheckedThrowingContinuation { (continuation: CheckedContinuation<UIImage, Error>) in
                if cancellable && Task.isCancelled {
                    continuation.resume(throwing: CancellationError())
                    return
                }
                // Another request may have drawn this picture while this one read the disk.
                if let image = images.object(forKey: key as NSString) {
                    continuation.resume(returning: image)
                    return
                }
                if let message = failures.object(forKey: key as NSString) {
                    continuation.resume(throwing: Failure(message: message as String, isRetryable: false))
                    return
                }
                // Register before starting the job, so simultaneous cancellations and subscribers cannot orphan it.
                let job: Job
                if let queued = jobs[key] {
                    job = queued
                } else {
                    job = Job(kind: kind, source: source, dark: dark, points: points)
                    jobs[key] = job
                    waiting.append(key)
                }
                job.waiters[waiter] = continuation
                drawNext()
            }
        } onCancel: {
            if cancellable { Task { @MainActor in self.stopWaiting(waiter, for: key) } }
        }
        if cancellable { try Task.checkCancellation() }
        return image
    }

    /// One waiter's task was cancelled: it stops waiting, and a drawing not begun that nobody waits for is dropped (a
    /// source a streaming reply has since grown past, a block scrolled away).
    private func stopWaiting(_ waiter: UUID, for key: String) {
        guard let job = jobs[key], let continuation = job.waiters.removeValue(forKey: waiter) else { return }
        continuation.resume(throwing: CancellationError())
        if job.waiters.isEmpty, let i = waiting.firstIndex(of: key) {
            waiting.remove(at: i)
            jobs[key] = nil
        }
    }

    /// Draws the oldest drawing waiting, once the one before is done: the web view draws one thing.
    private func drawNext() {
        guard !drawing, !waiting.isEmpty else { return }
        let key = waiting.removeFirst()
        guard let job = jobs[key] else { return drawNext() }
        drawing = true
        Task {
            let result: Result<UIImage, Failure>
            do {
                result = .success(try await self.draw(job.kind, job.source, dark: job.dark, points: job.points))
            } catch {
                result = .failure(error as? Failure ?? .unavailable)
            }
            self.finish(job, key, result)
            self.drawing = false
            self.drawNext()
        }
    }

    /// Keeps what was drawn (also when nobody waits for it any more) and tells those waiting.
    private func finish(_ job: Job, _ key: String, _ result: Result<UIImage, Failure>) {
        jobs[key] = nil
        switch result {
        case .success(let image):
            store(image, key)
            let dir = dir, file = dir.appending(path: key + ".png")
            Task.detached(priority: .utility) {
                guard let png = Self.png(image) else { return }
                try? FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
                try? png.write(to: file, options: .atomic)
            }
        case .failure(let failure) where !failure.isRetryable:
            failures.setObject(failure.message as NSString, forKey: key as NSString)
        case .failure:
            break
        }
        for continuation in job.waiters.values { continuation.resume(with: result) }
        job.waiters = [:]
    }

    private func store(_ image: UIImage, _ key: String) {
        images.setObject(image, forKey: key as NSString, cost: Int(image.size.width * image.size.height * 4 * 4))
    }

    private func draw(_ kind: Kind, _ source: String, dark: Bool, points: CGFloat) async throws -> UIImage {
        let page: any MarkdownRenderPage
        if let web {
            page = web
        } else {
            page = try makePage()
            web = page
            page.onTermination = { [weak self, weak page] in
                guard let page else { return }
                self?.reset(page, because: .unavailable)
            }
        }

        do {
            if !loaded {
                try await step(on: page, start: page.load)
                loaded = true
            }
            // Draw twice as large on the Mac's offscreen window so the result is sharp on Retina displays.
            let drawing = try await step(on: page) { complete in
                page.render(kind, source, dark: dark, points: points * Self.density, completion: complete)
            }
            let image = try await step(on: page) { complete in
                page.snapshot(drawing.rect, completion: complete)
            }
            #if os(iOS) || os(visionOS)
            if kind == .mermaid { return image }
            if kind == .inlineMath, let line = drawing.line {
                let rect = drawing.rect
                let cropped = await Task.detached(priority: .userInitiated) { InlineFormula.cropped(image, rect: rect, line: line) }.value
                if let cropped { return cropped }
            }
            return image.withRenderingMode(.alwaysTemplate)
            #else
            let pixels = drawing.rect.size
            guard let rep = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: Int(pixels.width), pixelsHigh: Int(pixels.height),
                                             bitsPerSample: 8, samplesPerPixel: 4, hasAlpha: true, isPlanar: false,
                                             colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0) else { return image }
            NSGraphicsContext.saveGraphicsState()
            NSGraphicsContext.current = NSGraphicsContext(bitmapImageRep: rep)
            image.draw(in: NSRect(origin: .zero, size: pixels))
            NSGraphicsContext.restoreGraphicsState()
            let sharp = NSImage(size: NSSize(width: pixels.width / Self.density, height: pixels.height / Self.density))
            sharp.addRepresentation(rep)
            sharp.isTemplate = kind != .mermaid
            return sharp
            #endif
        } catch let failure as Failure {
            if failure.isRetryable { reset(page, because: failure) }
            throw failure
        }
    }

    /// WebKit can abandon a callback altogether. The first callback, timeout, or reset settles this continuation
    /// independently of WebKit, and a late callback cannot settle a different step.
    private func step<Value: Sendable>(
        on page: any MarkdownRenderPage,
        start: (@escaping (Result<Value, Failure>) -> Void) -> Void
    ) async throws -> Value {
        guard web === page else { throw Failure.unavailable }
        let value = try await withCheckedThrowingContinuation { (continuation: CheckedContinuation<Value, Error>) in
            let id = UUID()
            let deadline = ContinuousClock.now + timeout
            let timer = Task { [weak self, weak page] in
                do { try await Task.sleep(until: deadline, clock: .continuous) } catch { return }
                guard let self, let page, self.pendingStep?.id == id else { return }
                self.reset(page, because: .timedOut)
            }
            let complete: (Result<Value, Failure>) -> Void = { [weak self] result in
                guard let self, self.pendingStep?.id == id else { return }
                self.pendingStep = nil
                timer.cancel()
                continuation.resume(with: result)
            }
            pendingStep = (id, { complete(.failure($0)) })
            start(complete)
        }
        // A termination callback can arrive after success but before this task resumes.
        guard web === page else { throw Failure.unavailable }
        return value
    }

    private func reset(_ page: any MarkdownRenderPage, because failure: Failure) {
        guard web === page else { return }
        web = nil
        loaded = false
        pendingStep?.fail(failure)
        page.discard()
    }

    /// A kept picture, at the screen's scale, a formula as a template again (an inline one with its baseline).
    nonisolated private static func decode(_ file: URL, scale: CGFloat, template: Bool) -> UIImage? {
        guard let src = CGImageSourceCreateWithURL(file as CFURL, nil), let cg = CGImageSourceCreateImageAtIndex(src, 0, nil) else { return nil }
        #if os(iOS) || os(visionOS)
        if let baseline = InlineFormula.baseline(in: src) { return InlineFormula.image(cg, scale: scale, baselinePixels: baseline) }
        let image = UIImage(cgImage: cg, scale: scale, orientation: .up)
        return template ? image.withRenderingMode(.alwaysTemplate) : image
        #else
        let image = NSImage(cgImage: cg, size: NSSize(width: CGFloat(cg.width) / density, height: CGFloat(cg.height) / density))
        image.isTemplate = template
        return image
        #endif
    }

    static var displayScale: CGFloat { screenScale }

    /// How many times larger than shown the page draws (`draw`): 2 on the Mac, 1 on the iPhone (its snapshot has the
    /// screen's pixels already).
    nonisolated static var density: CGFloat {
        #if os(iOS) || os(visionOS)
        1
        #else
        2
        #endif
    }

    private static var screenScale: CGFloat {
        #if os(iOS) || os(visionOS)
        UITraitCollection.current.displayScale
        #else
        NSScreen.main?.backingScaleFactor ?? 2
        #endif
    }

    nonisolated private static func png(_ image: UIImage) -> Data? {
        #if os(iOS) || os(visionOS)
        return InlineFormula.png(image) ?? image.pngData()
        #else
        guard let tiff = image.tiffRepresentation, let rep = NSBitmapImageRep(data: tiff) else { return nil }
        return rep.representation(using: .png, properties: [:])
        #endif
    }
}

@MainActor
protocol MarkdownRenderPage: AnyObject {
    var onTermination: (() -> Void)? { get set }
    func load(_ complete: @escaping (Result<Void, MarkdownRenderer.Failure>) -> Void)
    func render(_ kind: MarkdownRenderer.Kind, _ source: String, dark: Bool, points: CGFloat,
                completion: @escaping (Result<MarkdownRenderer.Drawing, MarkdownRenderer.Failure>) -> Void)
    func snapshot(_ rect: CGRect, completion: @escaping (Result<UIImage, MarkdownRenderer.Failure>) -> Void)
    func discard()
}

/// The hidden page lives in a window so WebKit can paint snapshots. The renderer retains this delegate for the
/// lifetime of the page, including after navigation finishes.
@MainActor
final class WebKitMarkdownRenderPage: NSObject, MarkdownRenderPage, WKNavigationDelegate {
    private typealias Failure = MarkdownRenderer.Failure

    let webView: WKWebView
    private var web: WKWebView { webView }
    private let bundle: Bundle
    var onTermination: (() -> Void)?
    private var onLoad: ((Result<Void, Failure>) -> Void)?
    private var loadTask: Task<Void, Never>?
    private var discarded = false
    #if !(os(iOS) || os(visionOS))
    private var window: NSWindow?
    #endif

    init(bundle: Bundle = .main) throws {
        self.bundle = bundle
        let config = WKWebViewConfiguration()
        config.websiteDataStore = .nonPersistent()
        let width = MarkdownRenderer.maxWidth
        webView = WKWebView(frame: CGRect(x: -width * 8, y: 0, width: 800, height: 600), configuration: config)
        super.init()
        #if os(iOS) || os(visionOS)
        web.isOpaque = false
        web.backgroundColor = .clear
        web.scrollView.backgroundColor = .clear
        // Safe area insets would shift the snapshot's contents below its rectangle.
        web.scrollView.contentInsetAdjustmentBehavior = .never
        web.scrollView.contentInset = .zero
        web.isUserInteractionEnabled = false
        web.accessibilityElementsHidden = true
        let scenes = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }
        guard let window = scenes.compactMap(\.keyWindow).first ?? scenes.compactMap({ $0.windows.first }).first else {
            throw Failure.unavailable
        }
        window.insertSubview(web, at: 0)
        #else
        web.setValue(false, forKey: "drawsBackground")
        let window = NSWindow(contentRect: NSRect(x: -10_000, y: -10_000, width: 800, height: 600),
                              styleMask: .borderless, backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = web
        window.orderBack(nil)
        self.window = window
        #endif
        web.navigationDelegate = self
    }

    /// Blocks every load but the bundle's own files.
    private static let offline = #"[{"trigger":{"url-filter":".*"},"action":{"type":"block"}},{"trigger":{"url-filter":"^file:"},"action":{"type":"ignore-previous-rules"}}]"#

    func load(_ complete: @escaping (Result<Void, MarkdownRenderer.Failure>) -> Void) {
        guard let html = bundle.url(forResource: "render", withExtension: "html") else {
            complete(.failure(Failure(message: String(localized: "The render page is missing"), isRetryable: true)))
            return
        }
        onLoad = complete
        loadTask = Task { [weak self] in
            let rules = try? await WKContentRuleListStore.default().compileContentRuleList(
                forIdentifier: "persona-render-offline", encodedContentRuleList: Self.offline)
            guard let self, !self.discarded else { return }
            guard let rules else { self.finishLoading(.failure(.unavailable)); return }
            self.web.configuration.userContentController.add(rules)
            self.web.loadFileURL(html, allowingReadAccessTo: html.deletingLastPathComponent())
        }
    }

    private func finishLoading(_ result: Result<Void, Failure>) {
        let completion = onLoad
        onLoad = nil
        loadTask = nil
        completion?(result)
    }

    func webView(_ webView: WKWebView, didFinish navigation: WKNavigation!) { finishLoading(.success(())) }

    func webView(_ webView: WKWebView, didFail navigation: WKNavigation!, withError error: Error) {
        finishLoading(.failure(.unavailable))
    }

    func webView(_ webView: WKWebView, didFailProvisionalNavigation navigation: WKNavigation!, withError error: Error) {
        finishLoading(.failure(.unavailable))
    }

    func webViewWebContentProcessDidTerminate(_ webView: WKWebView) { onTermination?() }

    func render(_ kind: MarkdownRenderer.Kind, _ source: String, dark: Bool, points: CGFloat,
                completion: @escaping (Result<MarkdownRenderer.Drawing, MarkdownRenderer.Failure>) -> Void) {
        guard web.window != nil else { completion(.failure(.unavailable)); return }
        let script: String
        let arguments: [String: Any]
        switch kind {
        case .mermaid:
            script = "return await renderMermaid(source, dark, points)"
            arguments = ["source": source, "dark": dark, "points": points]
        case .inlineMath, .displayMath:
            script = "return await renderMath(tex, display, points)"
            arguments = ["tex": source, "display": kind == .displayMath, "points": points]
        }
        web.callAsyncJavaScript(script, arguments: arguments, in: nil, in: .page, completionHandler: { result in
            completion(result.mapError { _ in Failure.unavailable }.flatMap { Self.bounds(from: $0) })
        })
    }

    /// `[x, y, width, height]`, and for a formula in a line of text `[baseline, top, bottom]` after it (`render.js`).
    static func bounds(from answer: Any?) -> Result<MarkdownRenderer.Drawing, MarkdownRenderer.Failure> {
        if let error = (answer as? [String: Any])?["sourceError"] as? String {
            return .failure(Failure(message: error, isRetryable: false))
        }
        guard let box = answer as? [NSNumber], box.count == 4 || box.count == 7 else { return .failure(.unavailable) }
        let values = box.map(\.doubleValue)
        guard values.allSatisfy(\.isFinite), values[2] > 0, values[3] > 0 else { return .failure(.unavailable) }
        let width = MarkdownRenderer.maxWidth
        let rect = CGRect(x: max(0, values[0]), y: max(0, values[1]), width: min(values[2], width), height: min(values[3], width * 4))
        let line = box.count == 7 ? MarkdownRenderer.Line(baseline: values[4], top: values[5], bottom: values[6]) : nil
        return .success(MarkdownRenderer.Drawing(rect: rect, line: line))
    }

    func snapshot(_ rect: CGRect, completion: @escaping (Result<UIImage, MarkdownRenderer.Failure>) -> Void) {
        if web.frame.width < rect.maxX || web.frame.height < rect.maxY {
            web.frame.size = CGSize(width: max(web.frame.width, rect.maxX), height: max(web.frame.height, rect.maxY))
            Task { [weak self] in
                try? await Task.sleep(for: .milliseconds(50))
                self?.takeSnapshot(rect, completion: completion)
            }
        } else {
            takeSnapshot(rect, completion: completion)
        }
    }

    private func takeSnapshot(_ rect: CGRect, completion: @escaping (Result<UIImage, Failure>) -> Void) {
        guard !discarded, web.window != nil else { completion(.failure(.unavailable)); return }
        let config = WKSnapshotConfiguration()
        config.rect = rect
        #if os(iOS) || os(visionOS)
        config.afterScreenUpdates = true
        #else
        // The offscreen window may never receive a screen update.
        config.afterScreenUpdates = false
        #endif
        web.takeSnapshot(with: config) { [weak self] image, _ in
            guard let self, !self.discarded else { return }
            guard let image else { completion(.failure(.unavailable)); return }
            // Enqueue cleanup before the next drawing, without waiting for another result from WebKit.
            self.web.evaluateJavaScript("clearOut()", completionHandler: nil)
            completion(.success(image))
        }
    }

    func discard() {
        discarded = true
        onLoad = nil
        onTermination = nil
        loadTask?.cancel()
        loadTask = nil
        web.navigationDelegate = nil
        web.stopLoading()
        web.removeFromSuperview()
        #if !(os(iOS) || os(visionOS))
        window?.contentView = nil
        window?.close()
        window = nil
        #endif
    }
}

/// The text size formulas are drawn at (the body's) and diagrams at (the caption's: a diagram at the body's size
/// filled the screen with one box).
@MainActor
enum RenderedText {
    static var points: CGFloat {
        #if os(iOS) || os(visionOS)
        // The size the words of a reply are (`MarkdownUI.Theme.persona`: the body's, at the reader's size, which Small /
        // Standard / Large move from the system's): at the system's own, formulas were a size off the words around them.
        UIFont.preferredFont(forTextStyle: .body, compatibleWith: UITraitCollection(preferredContentSizeCategory: WindowTextSize.readingCategory)).pointSize
        #else
        // KaTeX's own size for formulas in text (1.21 em): its serif at the body's 13 pt looked a size smaller than the
        // text around it on the Mac.
        Theme.Font.pointSize(.body) * 1.21
        #endif
    }

    static var diagramPoints: CGFloat {
        #if os(iOS) || os(visionOS)
        UIFont.preferredFont(forTextStyle: .footnote).pointSize
        #else
        Theme.Font.pointSize(.caption)
        #endif
    }

    static func points(_ kind: MarkdownRenderer.Kind) -> CGFloat { kind == .mermaid ? diagramPoints : points }
}

/// A ```math or ```mermaid fence in Markdown: the picture once drawn (a diagram opens full screen when tapped), the
/// fence as code with why underneath when it cannot be drawn.
struct RenderedBlock<Fallback: View>: View {
    let kind: MarkdownRenderer.Kind
    let source: String
    var renderer: MarkdownRenderer = .shared
    @ViewBuilder var fallback: Fallback
    @Environment(\.colorScheme) private var scheme
    @Environment(\.dynamicTypeSize) private var typeSize
    @State private var response: (request: Request, result: Result<UIImage, MarkdownRenderer.Failure>)?
    @State private var retryNonce = 0
    @State private var full: Full?

    private struct Request: Equatable {
        let kind: MarkdownRenderer.Kind
        let source: String
        let scheme: ColorScheme
        let typeSize: DynamicTypeSize
        let retryNonce: Int

        var dark: Bool { scheme == .dark }
    }

    /// The diagram opened full screen.
    struct Full: Identifiable {
        let id = UUID()
        var payload: ImagePayload
    }

    var body: some View {
        let request = Request(kind: kind, source: source, scheme: scheme, typeSize: typeSize, retryNonce: retryNonce)
        let points = RenderedText.points(kind)
        let result = response?.request == request ? response?.result : nil
        return Group {
            if let image = (try? result?.get()) ?? renderer.cached(kind, source, dark: request.dark, points: points) {
                picture(image)
            } else if case .failure(let error) = result {
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    fallback
                    Label("Couldn't draw this: \(error.message)", systemImage: Theme.Icon.error)
                        .font(Theme.Font.label)
                        .foregroundStyle(Theme.cautionText)
                        .lineLimit(2)
                    if error.isRetryable {
                        Button { retryNonce += 1 } label: { Text("Retry").buttonLabelLine() }
                            .themedButton()
                            .accessibilityIdentifier("rendered-markdown-retry")
                    }
                }
            } else {
                ProgressView()
                    .frame(maxWidth: .infinity)
                    .scaledFrame(minHeight: Theme.Size.box56)
            }
        }
        .task(id: request) {
            do {
                let image = try await renderer.image(kind, source, dark: request.dark, points: points, cancellable: true)
                guard !Task.isCancelled else { return }
                response = (request, .success(image))
            } catch is CancellationError {
                // Gone, or asking for another picture now: what it shows is the next task's to say.
            } catch {
                guard !Task.isCancelled else { return }
                response = (request, .failure(error as? MarkdownRenderer.Failure ?? .unavailable))
            }
        }
        .fullScreenCover(item: $full) { full in ImageViewer(items: [ViewerImage(payload: full.payload, title: String(localized: "Chart"))], index: 0) }
    }

    @ViewBuilder private func picture(_ image: UIImage) -> some View {
        switch kind {
        case .mermaid:
            FittedDiagram(image: image)
                .contentShape(.rect)
                .onTapGesture { full = Self.payload(image).map { Full(payload: $0) } }
                .accessibilityLabel("Diagram: \(source.prefix(80))")
                .accessibilityAddTraits(.isImage)
                .accessibilityIdentifier("rendered-mermaid")
        default:
            let formula = Image(uiImage: image).renderingMode(.template).foregroundStyle(Color.primary)
            // Centered as a display formula is; sideways when wider than the column.
            ViewThatFits(in: .horizontal) {
                formula.frame(maxWidth: .infinity)
                ScrollView(.horizontal, showsIndicators: false) { formula }
            }
            .accessibilityLabel("Formula: \(source)")
            .accessibilityIdentifier("rendered-math")
        }
    }

    private static func payload(_ image: UIImage) -> ImagePayload? {
        #if os(iOS) || os(visionOS)
        guard let data = image.pngData() else { return nil }
        #else
        guard let tiff = image.tiffRepresentation, let data = NSBitmapImageRep(data: tiff)?.representation(using: .png, properties: [:]) else { return nil }
        #endif
        return ImagePayload(mime: "image/png", data: data.base64EncodedString())
    }
}

/// A diagram fitted to the column: scaled down to fit whole, but not below `minScale` (its text would be too small to
/// read); then it scrolls sideways, its right edge fading while there is more.
private struct FittedDiagram: View {
    let image: UIImage
    @State private var width: CGFloat = 0

    /// Diagrams are drawn at the caption's size; at 0.7 of it they are still readable.
    static let minScale: CGFloat = 0.7

    var body: some View {
        let natural = image.size
        let scale = width > 0 ? max(min(1, width / natural.width), Self.minScale) : 1
        let shown = CGSize(width: natural.width * scale, height: natural.height * scale)
        let picture = Image(uiImage: image).resizable().frame(width: shown.width, height: shown.height)
        // The column's width, taken from a frame that only fills what it is offered: measured on the picture, the
        // picture's own width widened the whole message (its text and formulas ran off the screen).
        Color.clear
            .frame(maxWidth: .infinity)
            .frame(height: shown.height)
            .overlay(alignment: .leading) {
                if width > 0, shown.width > width + 1 {
                    SidewaysScroll { picture }
                } else {
                    picture
                }
            }
            .clipped() // before the width is known the picture is at its own size
            .onGeometryChange(for: CGFloat.self) { $0.size.width } action: { width = $0 }
    }
}

/// Inline formulas (`persona-math:` images, `MathMarkdown`): drawn at the body's size as template images, so they take
/// the text's color; TeX that KaTeX cannot read shows as its source in monospace. A web picture inside a line of text
/// is as tall as the line (#9474), loaded through the hub when it can (`ReplyPictureSource`); other inline images load
/// as before.
struct MathInlineImages: InlineImageProvider {
    /// Whether web pictures load: not in what other people wrote (`AskedMarkdownImages`), where one may be a tracking
    /// pixel and an inline picture has no tap to ask.
    var web = true

    func image(with url: URL, label: String) async throws -> Image {
        guard let tex = MathMarkdown.tex(url) else {
            guard ReplyImages.isWeb(url.absoluteString) else { return try await DefaultInlineImageProvider.default.image(with: url, label: label) }
            guard web else { throw URLError(.cancelled) }
            return try await Self.linePicture(url.absoluteString)
        }
        let points = await RenderedText.points
        if let image = try? await MarkdownRenderer.shared.image(.inlineMath, tex, dark: false, points: points) {
            return InlineFormula.lineImage(image, points: points) // on the baseline where the words are `formulaBaselines()`
        }
        return await MainActor.run {
            let renderer = ImageRenderer(content: Text(tex).font(Theme.Font.code).foregroundStyle(Color.black))
            renderer.scale = MarkdownRenderer.displayScale
            #if os(iOS) || os(visionOS)
            return renderer.uiImage.map { Image(uiImage: $0.withRenderingMode(.alwaysTemplate)) } ?? Image(systemName: Theme.Icon.code)
            #else
            return renderer.nsImage.map { i in i.isTemplate = true; return Image(nsImage: i) } ?? Image(systemName: Theme.Icon.code)
            #endif
        }
    }

    /// A web picture inside a line of text: the hub's smallest size, drawn as tall as the line (never enlarged).
    private static func linePicture(_ url: String) async throws -> Image {
        let line = await RenderedText.points * Theme.ReplyPicture.inlineHeight
        let size = ReplyImageLayout.sizes[0]
        let path = await ReplyPictureSource.path(url, size: size)
        guard let picture = await LarkMedia.shared.image(path, maxPixel: CGFloat(size)), let cg = picture.cgImage else {
            throw URLError(.cannotDecodeContentData)
        }
        return Image(uiImage: UIImage(cgImage: cg, scale: max(1, CGFloat(cg.height) / line), orientation: .up))
    }
}

