#if os(iOS)
import ImageIO
import MarkdownUI
import PersonaKit
import SwiftUI
import UIKit
import UniformTypeIdentifiers

// Export Image (#9468): the picked messages drawn as the chat shows them into a picture as wide as the phone, at the
// screen's scale, light or dark as the phone is: the chat's title and date on top (Title and Date), your messages as
// bubbles, replies with their Markdown, code, tables, cards, formulas and pictures, and Persona's mark at the foot.
// Each block (the heading, a bubble, a reply's parts) is drawn offscreen on its own, so no one bitmap is huge; the
// blocks are stacked into pages of at most `maxPixels` (and `maxBytes` to decode), broken between blocks, a block taller
// than a page cut at a blank row of its pixels. Pages are PNG files: the preview shows small copies, Share hands the
// files to the system's share sheet (Save Image, Messages…), so the app never asks for Photos.

/// What Export Image draws: the chat's title and who answers in it, the picked messages without and with the questions
/// they bring, how to read your messages' pictures, and the phone's width.
struct ExportRequest: Identifiable {
    let id = UUID()
    var title: String
    var agent: String
    var pieces: (_ questions: Bool) -> [ForwardDraft.Piece]
    var loadImage: (String) async -> UIImage?
    var width: CGFloat
    var prefersLetterMark = false
}

/// The choices the preview offers, and the appearance the picture is drawn in.
nonisolated struct ExportOptions: Hashable, Sendable {
    var questions: Bool
    var heading: Bool
    var dark: Bool
    var redactMode: ShareRedact.Mode = .semantic
    var enabledCategories: Set<ShareRedact.Category> = Set(ShareRedact.Category.allCases)
    var customTerms: [String] = []
    var anonymizeSenders: Bool = false
    var watermark: Bool = false
}

/// One page of the picture: its PNG file and its size in pixels.
nonisolated struct ExportPage: Identifiable, Sendable {
    var id: Int
    var file: URL
    var pixels: CGSize
}

/// Rendered pages together with the decoupled detection/redaction summary across the selected messages.
nonisolated struct ExportResult: Sendable {
    var pages: [ExportPage]
    var summary: ExportRedactSummary
}

/// Sanitized inputs ready for offscreen rendering: zero plaintext remains in active spans.
nonisolated struct ExportPrepared: Equatable, Sendable {
    var title: String
    var subtitle: String
    var messages: [ExportMessage]
    var summary: ExportRedactSummary
}

@MainActor
enum ChatExportRenderer {
    /// The picture's width: the phone's, in points (an iPad draws a phone's).
    static func width(_ screen: CGFloat) -> CGFloat { min(max(screen, 360), 430) }
    /// Sharp on every phone: 2× or 3×.
    static func scale(_ screen: CGFloat) -> CGFloat { min(max(screen.rounded(), 2), 3) }
    /// A page is at most this tall, in pixels…
    nonisolated static let maxPixels: CGFloat = 16_000
    /// …and at most this much to decode (4 bytes a pixel).
    nonisolated static let maxBytes: CGFloat = 64 * 1024 * 1024
    /// Where the files go; emptied before each export.
    static var folder: URL { URL.temporaryDirectory.appending(path: "chat-export", directoryHint: .isDirectory) }

    /// A page's height at most, in points, for a picture `width` points wide at `scale`.
    nonisolated static func pageHeight(width: CGFloat, scale: CGFloat) -> CGFloat {
        min(maxPixels, maxBytes / (4 * width * scale)) / scale
    }

    /// The messages as they go: the whole of each (read when the chat holds it cut), as a forward carries it.
    static func messages(_ pieces: [ForwardDraft.Piece], prefersLetterMark: Bool = false) async throws -> [ExportMessage] {
        var out: [ExportMessage] = []
        for p in pieces {
            let raw = try await p.full?() ?? p.raw
            out.append(ExportMessage(id: p.source.item, role: p.source.role,
                                     author: p.source.role == .user ? String(localized: "Me") : p.source.author,
                                     text: ForwardMessage.body(raw, limit: ExportMessage.limit), time: p.source.time, images: p.images,
                                     prefersLetterMark: p.source.role == .agent && prefersLetterMark))
        }
        return out
    }

    /// Applies `ShareRedact`, anonymizes senders and subtitle when requested, and returns zero-plaintext rendering inputs.
    nonisolated static func prepare(
        _ rawMessages: [ExportMessage],
        title: String,
        agent: String,
        options: ExportOptions
    ) throws -> ExportPrepared {
        let redactOptions = ShareRedact.Options(
            mode: options.redactMode,
            enabledCategories: options.enabledCategories,
            customTerms: options.customTerms,
            placeholders: ExportRedactor.localizedPlaceholders()
        )
        let bundle = try ExportRedactor.redactMessages(
            rawMessages,
            title: title,
            options: redactOptions,
            anonymizeSenders: options.anonymizeSenders,
            userFallback: ExportRedactor.anonymousUserLabel(),
            assistantFallback: ExportRedactor.officialAssistantLabel
        )
        let sub = subtitle(bundle.messages, agent: agent, anonymizeSenders: options.anonymizeSenders)
        return ExportPrepared(title: bundle.title, subtitle: sub, messages: bundle.messages, summary: bundle.summary)
    }

    /// One thing to draw and the room above it.
    private struct Block {
        var view: AnyView
        var gap: CGFloat
    }

    /// A drawn block, kept as a PNG until its page is put together; the rows where it may be cut, in points.
    nonisolated private struct Drawn: Sendable {
        var png: Data
        var size: CGSize
        var blanks: [CGFloat]
    }

    /// Draws the picture's pages for `request` with `options` at `scale`; checks for cancellation between blocks.
    static func render(_ request: ExportRequest, options: ExportOptions, scale: CGFloat) async throws -> [ExportPage] {
        try await renderResult(request, options: options, scale: scale).pages
    }

    /// Draws the picture's pages and returns the aggregated redaction summary. Pass `cachedMessages` to skip re-reading
    /// message bodies when only display or redaction options changed.
    static func renderResult(
        _ request: ExportRequest,
        options: ExportOptions,
        scale: CGFloat,
        cachedMessages: [ExportMessage]? = nil
    ) async throws -> ExportResult {
        let rawMessages: [ExportMessage]
        if let cachedMessages {
            rawMessages = cachedMessages
        } else {
            rawMessages = try await messages(request.pieces(options.questions), prefersLetterMark: request.prefersLetterMark)
        }
        try Task.checkCancellation()
        // Hoist Sendable scalars before entering `@Sendable` `Task.detached` so non-Sendable `ExportRequest` is never captured.
        let title = request.title
        let agent = request.agent
        let prepared = try await Task.detached(priority: .userInitiated) {
            try Self.prepare(rawMessages, title: title, agent: agent, options: options)
        }.value
        try Task.checkCancellation()

        let width = width(request.width)
        let cardWidth = width - 2 * Layout.cardInset
        let column = cardWidth - 2 * Layout.margin
        let assets = await ExportAssets.load(prepared.messages, dark: options.dark, column: column, scale: scale, loadImage: request.loadImage)
        try Task.checkCancellation()

        var blocks: [Block] = []
        if options.heading {
            blocks.append(Block(
                view: AnyView(ExportHeading(title: prepared.title, subtitle: prepared.subtitle, dark: options.dark, scale: scale)),
                gap: 0
            ))
        }
        for m in prepared.messages {
            let gap = blocks.isEmpty ? 0 : Layout.message
            if m.isUser {
                blocks.append(Block(
                    view: AnyView(ExportBubble(message: m, photos: assets.photos[m.id] ?? [], column: column, dark: options.dark, scale: scale)),
                    gap: gap
                ))
                continue
            }
            let parts = ExportParts.of(m.text)
            for (i, part) in parts.enumerated() {
                let view = ExportPartView(part: part, assets: assets, column: column, dark: options.dark, scale: scale)
                // The author goes with the first part, never alone at the foot of a page.
                // A long code block's pieces follow each other closely: one block, cut where a page could be.
                let follows = i > 0 && ExportParts.isCodePiece(parts[i - 1]) && ExportParts.isCodePiece(part)
                blocks.append(i == 0
                    ? Block(view: AnyView(VStack(alignment: .leading, spacing: Theme.Space.xs) {
                        ExportAuthor(message: m, anonymized: options.anonymizeSenders)
                        view
                    }), gap: gap)
                    : Block(view: AnyView(view), gap: follows ? Theme.Space.xxs : Layout.part))
            }
            if parts.isEmpty {
                blocks.append(Block(view: AnyView(ExportAuthor(message: m, anonymized: options.anonymizeSenders)), gap: gap))
            }
        }

        // Each block drawn, then kept as a PNG with its blank rows, off the main actor.
        let footerProbe = draw(ExportFooter(page: "9/9"), width: cardWidth, scale: scale, dark: options.dark)
            .map { CGFloat($0.height) / scale } ?? 0
        let room = pageHeight(width: width, scale: scale) - 2 * Layout.cardInset - Layout.top - Layout.bottom - Layout.footerGap - footerProbe
        var drawn: [Drawn] = []
        for b in blocks {
            guard let cg = draw(b.view, width: column, scale: scale, dark: options.dark) else { continue }
            let tall = CGFloat(cg.height) / scale > room
            drawn.append(await Task.detached(priority: .userInitiated) { Self.keep(cg, scale: scale, blanks: tall) }.value)
            try Task.checkCancellation()
            await Task.yield()
        }
        let gaps = blocks.map(\.gap)
        let kept = drawn
        let pages = ExportPages.split(kept.map(\.size.height), gaps: gaps, room: room) { i, from, limit in
            kept[i].blanks.last { $0 > from + ExportPages.least && $0 <= limit } ?? limit
        }

        // The pages, each with its own pure official Persona footer ("2/3"), put together and written off the main actor.
        let dir = folder
        await Task.detached(priority: .utility) {
            try? FileManager.default.removeItem(at: dir)
            try? FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        }.value
        let watermarkText = options.watermark ? ExportRedactor.watermarkLabel() : nil
        var out: [ExportPage] = []
        for (n, slices) in pages.enumerated() {
            let label = pages.count > 1 ? "\(n + 1)/\(pages.count)" : nil
            guard let footer = draw(ExportFooter(page: label), width: cardWidth, scale: scale, dark: options.dark) else { continue }
            let file = dir.appending(path: "Persona-\(n + 1).png")
            let dark = options.dark
            let page = try await Task.detached(priority: .userInitiated) {
                try Self.compose(slices, drawn: kept, gaps: gaps, footer: footer, width: width, scale: scale,
                                 dark: dark, watermark: watermarkText, to: file)
            }.value
            out.append(ExportPage(id: n + 1, file: file, pixels: page))
            try Task.checkCancellation()
        }
        return ExportResult(pages: out, summary: prepared.summary)
    }

    /// The heading's second line: the date (or the days) the messages are from, and who answers (hidden when anonymized).
    nonisolated static func subtitle(_ messages: [ExportMessage], agent: String, anonymizeSenders: Bool = false) -> String {
        let times = messages.compactMap(\.time)
        let first = times.min() ?? .now, last = times.max() ?? first
        let day = Date.FormatStyle.dateTime.year().month().day()
        let date = Calendar.current.isDate(first, inSameDayAs: last) ? first.formatted(day) : first.formatted(day) + " – " + last.formatted(day)
        guard !anonymizeSenders else { return date }
        return [date, agent].filter { !$0.isEmpty }.joined(separator: " · ")
    }

    /// `view` drawn `width` points wide at `scale`, transparent around it, in the picture's appearance and text size.
    static func draw(_ view: some View, width: CGFloat, scale: CGFloat, dark: Bool) -> CGImage? {
        let r = ImageRenderer(content: view
            .frame(width: width, alignment: .leading)
            .environment(\.colorScheme, dark ? .dark : .light)
            .environment(\.dynamicTypeSize, .large) // reading size: the picture is for others to read too
            .environment(AppModel.shared))
        r.proposedSize = ProposedViewSize(width: width, height: nil)
        r.scale = scale
        r.isOpaque = false
        return r.cgImage
    }

    /// A drawn block as a PNG, with the rows it may be cut at when it is taller than a page.
    nonisolated private static func keep(_ cg: CGImage, scale: CGFloat, blanks: Bool) -> Drawn {
        let png = UIImage(cgImage: cg).pngData() ?? Data()
        let rows = blanks ? ExportSlicer.blankRows(cg).map { CGFloat($0) / scale } : []
        return Drawn(png: png, size: CGSize(width: CGFloat(cg.width) / scale, height: CGFloat(cg.height) / scale), blanks: rows)
    }

    /// One page: its soft canvas backdrop, floating rounded card with subtle shadow, content slices, pure official
    /// Persona footer, and optional diagonal tiled watermark, written atomically to `file` as a PNG.
    nonisolated private static func compose(
        _ slices: [ExportPages.Slice],
        drawn: [Drawn],
        gaps: [CGFloat],
        footer: CGImage,
        width: CGFloat,
        scale: CGFloat,
        dark: Bool,
        watermark: String?,
        to file: URL
    ) throws -> CGSize {
        let footerHeight = CGFloat(footer.height) / scale
        var cardHeight = Layout.top + Layout.bottom + Layout.footerGap + footerHeight
        for (i, s) in slices.enumerated() { cardHeight += s.height + (i == 0 ? 0 : gaps[s.block]) }
        cardHeight = cardHeight.rounded(.up)
        let height = (cardHeight + 2 * Layout.cardInset).rounded(.up)
        let cardRect = CGRect(x: Layout.cardInset, y: Layout.cardInset, width: width - 2 * Layout.cardInset, height: cardHeight)
        let cardPath = UIBezierPath(roundedRect: cardRect, cornerRadius: Theme.Radius.panel)

        let format = UIGraphicsImageRendererFormat()
        format.scale = scale
        format.opaque = true
        let image = UIGraphicsImageRenderer(size: CGSize(width: width, height: height), format: format).image { ctx in
            let cg = ctx.cgContext
            let canvasColor = dark ? Theme.Export.canvasDark : Theme.Export.canvasLight
            let cardColor = dark ? Theme.Export.cardDark : Theme.Export.cardLight
            let borderColor = dark ? Theme.Export.cardBorderDark : Theme.Export.cardBorderLight
            let shadowColor = dark ? Theme.Export.shadowDark : Theme.Export.shadowLight
            let shadowBlur = dark ? Theme.Export.shadowBlurDark : Theme.Export.shadowBlurLight
            let shadowOffset = CGSize(width: 0, height: dark ? Theme.Export.shadowOffsetYDark : Theme.Export.shadowOffsetYLight)

            // Canvas backdrop.
            cg.setFillColor(canvasColor.cgColor)
            cg.fill(CGRect(x: 0, y: 0, width: width, height: height))

            // Elevated rounded card surface.
            cg.saveGState()
            cg.setShadow(offset: shadowOffset, blur: shadowBlur, color: shadowColor.cgColor)
            cg.setFillColor(cardColor.cgColor)
            cg.addPath(cardPath.cgPath)
            cg.fillPath()
            cg.restoreGState()

            // Card content, footer, and optional diagonal tiled watermark clipped cleanly to the card silhouette.
            cg.saveGState()
            cg.addPath(cardPath.cgPath)
            cg.clip()

            var y = cardRect.minY + Layout.top
            var decoded: (Int, CGImage)?
            for (i, s) in slices.enumerated() {
                if i > 0 { y += gaps[s.block] }
                if decoded?.0 != s.block, let img = ExportSlicer.decode(drawn[s.block].png) { decoded = (s.block, img) }
                if let (_, img) = decoded {
                    let rect = CGRect(x: 0, y: (s.from * scale).rounded(), width: CGFloat(img.width), height: (s.height * scale).rounded())
                    if let part = img.cropping(to: rect) {
                        UIImage(cgImage: part, scale: scale, orientation: .up)
                            .draw(in: CGRect(
                                x: cardRect.minX + Layout.margin,
                                y: y,
                                width: CGFloat(part.width) / scale,
                                height: CGFloat(part.height) / scale
                            ))
                    }
                }
                y += s.height
            }

            UIImage(cgImage: footer, scale: scale, orientation: .up)
                .draw(in: CGRect(x: cardRect.minX, y: cardRect.maxY - Layout.bottom - footerHeight,
                                 width: cardRect.width, height: footerHeight))

            if let watermark, !watermark.isEmpty {
                drawWatermark(in: cg, rect: cardRect, text: watermark, dark: dark)
            }
            cg.restoreGState()

            // Crisp hairline border around the floating card.
            cg.saveGState()
            cg.setStrokeColor(borderColor.cgColor)
            cg.setLineWidth(Theme.Size.hairline)
            cg.addPath(cardPath.cgPath)
            cg.strokePath()
            cg.restoreGState()
        }
        guard let data = image.pngData() else { throw CocoaError(.fileWriteUnknown) }
        try data.write(to: file, options: .atomic)
        return CGSize(width: width * scale, height: height * scale)
    }

    /// Draws a restrained diagonal brick-grid watermark across `rect`, legible in both light and dark modes.
    nonisolated private static func drawWatermark(in cg: CGContext, rect: CGRect, text: String, dark: Bool) {
        let color = dark ? Theme.Export.watermarkDark : Theme.Export.watermarkLight
        let font = UIFont.systemFont(ofSize: Theme.Export.watermarkFontSize, weight: .medium)
        let attrs: [NSAttributedString.Key: Any] = [
            .font: font,
            .foregroundColor: color,
            .kern: Theme.Export.watermarkTracking,
        ]
        let attributed = NSAttributedString(string: text, attributes: attrs)
        let size = attributed.size()
        guard size.width > 0, size.height > 0 else { return }

        let stepX = max(Theme.Export.watermarkStepX, size.width + 48)
        let stepY = Theme.Export.watermarkStepY
        let diagonal = hypot(rect.width, rect.height)

        cg.saveGState()
        cg.translateBy(x: rect.midX, y: rect.midY)
        cg.rotate(by: Theme.Export.watermarkAngle)
        var row = 0
        var y = -diagonal * 0.65
        while y <= diagonal * 0.65 {
            let offsetX = row.isMultiple(of: 2) ? 0 : stepX * 0.5
            var x = -diagonal * 0.65 - offsetX
            while x <= diagonal * 0.65 {
                UIGraphicsPushContext(cg)
                attributed.draw(at: CGPoint(x: x, y: y))
                UIGraphicsPopContext()
                x += stepX
            }
            y += stepY
            row += 1
        }
        cg.restoreGState()
    }

    /// The picture's margins and gaps, in points.
    nonisolated enum Layout {
        static let cardInset = Theme.Space.m
        static let margin = Theme.Space.l
        static let top = Theme.Space.xl
        static let bottom = Theme.Space.l
        static let footerGap = Theme.Space.l
        /// Between messages, and between the parts of one reply.
        static let message = Theme.Space.l
        static let part = Theme.Space.m
    }
}

/// What the picture draws that loads later in the chat, loaded first: formulas and diagrams (`MarkdownRenderer`), the
/// pictures in replies, your messages' photos.
struct ExportAssets {
    /// By address.
    var images: [String: UIImage] = [:]
    var photos: [String: [UIImage]] = [:]
    var column: CGFloat = 0
    /// Your message's photos an exported page draws: a layout choice, not the pictures a message may carry (#12973).
    static let photosDrawn = 4

    static func load(_ messages: [ExportMessage], dark: Bool, column: CGFloat, scale: CGFloat,
                     loadImage: (String) async -> UIImage?) async -> ExportAssets {
        var out = ExportAssets(column: column)
        for m in messages {
            if m.isUser {
                var photos: [UIImage] = []
                for path in m.images.prefix(Self.photosDrawn) {
                    if let img = await loadImage(path) { photos.append(img) }
                }
                out.photos[m.id] = photos
                continue
            }
            for part in ExportParts.of(m.text) {
                switch part {
                case .images(let pictures):
                    // As the chat loads them (through the hub when it fetches pictures, #9473), at the picture's size.
                    let size = ReplyImageLayout.size(points: max(column, Theme.Size.replyPicture), scale: scale)
                    for p in pictures where out.images[p.url] == nil {
                        let img: UIImage?
                        if p.isLocal {
                            // The same session-scoped file loader used for message photos; relative paths use the session cwd.
                            img = await loadImage(p.localPath ?? p.url)
                        } else {
                            img = await LarkMedia.shared.image(ReplyPictureSource.path(p.url, size: size), maxPixel: CGFloat(size))
                        }
                        if let img { out.images[p.url] = img }
                    }
                case .mathText(let md):
                    for tex in ExportMath.formulas(md) {
                        _ = try? await MarkdownRenderer.shared.image(.inlineMath, tex, dark: false, points: ExportRenderedFence.textPoints)
                    }
                case .markdown(let md):
                    for (kind, source) in ExportMath.fences(md) {
                        _ = try? await MarkdownRenderer.shared.image(kind, source, dark: ExportRenderedFence.dark(kind, dark ? .dark : .light),
                                                                     points: ExportRenderedFence.points(kind))
                    }
                case .card:
                    break
                }
            }
        }
        return out
    }
}

/// Formulas in a part's Markdown (after `MathMarkdown.rewrite`): its inline ones' TeX, its ```math and ```mermaid fences.
nonisolated enum ExportMath {
    static func formulas(_ md: String) -> [String] {
        var out: [String] = []
        var rest = Substring(md)
        let marker = "](\(MathMarkdown.scheme):"
        while let hit = rest.range(of: marker), let close = rest[hit.upperBound...].firstIndex(of: ")") {
            if let tex = String(rest[hit.upperBound..<close]).removingPercentEncoding { out.append(tex) }
            rest = rest[rest.index(after: close)...]
        }
        return out
    }

    static func fences(_ md: String) -> [(MarkdownRenderer.Kind, String)] {
        var out: [(MarkdownRenderer.Kind, String)] = []
        var open: (MarkdownFence, MarkdownRenderer.Kind?)?
        var lines: [String] = []
        for line in md.components(separatedBy: "\n") {
            let t = line.trimmingCharacters(in: .whitespaces)
            if let (fence, kind) = open {
                if fence.isClosed(by: t) {
                    if let kind { out.append((kind, lines.joined(separator: "\n"))) }
                    open = nil
                    lines = []
                } else {
                    lines.append(line)
                }
            } else if let fence = MarkdownFence.opening(t) {
                let info = t.drop { $0 == "`" || $0 == "~" }.trimmingCharacters(in: .whitespaces)
                open = (fence, RenderedFence.kind(info.split(separator: " ").first.map(String.init)))
            }
        }
        return out
    }
}

/// Where a tall block may be cut: rows of its pixels that are all one color (the gaps between lines, a code block's
/// background between its lines), preferring wholly clear ones.
nonisolated enum ExportSlicer {
    static func blankRows(_ cg: CGImage) -> [Int] {
        let w = cg.width, h = cg.height
        guard w > 0, h > 0, let ctx = CGContext(data: nil, width: w, height: h, bitsPerComponent: 8, bytesPerRow: w * 4,
                                                 space: CGColorSpaceCreateDeviceRGB(),
                                                 bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue),
              let base = ctx.data else { return [] }
        ctx.draw(cg, in: CGRect(x: 0, y: 0, width: w, height: h))
        let px = base.bindMemory(to: UInt32.self, capacity: w * h)
        var rows: [Int] = []
        // The context's first row in memory is the image's top row.
        for y in 0..<h {
            let row = px + y * w
            let first = row[0]
            var same = true
            for x in 1..<w where row[x] != first {
                same = false
                break
            }
            if same { rows.append(y) }
        }
        return rows
    }

    static func decode(_ png: Data) -> CGImage? {
        guard let src = CGImageSourceCreateWithData(png as CFData, nil) else { return nil }
        return CGImageSourceCreateImageAtIndex(src, 0, [kCGImageSourceShouldCacheImmediately: true] as CFDictionary)
    }

    /// A page's small copy for the preview, `width` pixels wide.
    static func thumbnail(_ file: URL, pixels: CGSize, width: CGFloat) -> UIImage? {
        guard pixels.width > 0, let src = CGImageSourceCreateWithURL(file as CFURL, nil) else { return nil }
        let longest = max(width, width * pixels.height / pixels.width)
        let opts: [CFString: Any] = [kCGImageSourceCreateThumbnailFromImageAlways: true, kCGImageSourceThumbnailMaxPixelSize: longest,
                                     kCGImageSourceCreateThumbnailWithTransform: true]
        return CGImageSourceCreateThumbnailAtIndex(src, 0, opts as CFDictionary).map { UIImage(cgImage: $0) }
    }
}

// MARK: Irreversible mask rendering

/// Draws rounded solid bars and deterministic pixel mosaic blocks for irreversible redaction (#26837).
/// Receives only `ExportMaskToken` (style, clamped character-width estimate, deterministic seed) — never plaintext.
enum ExportMaskRenderer {
    nonisolated(unsafe) private static let cache: NSCache<NSString, UIImage> = {
        let c = NSCache<NSString, UIImage>()
        c.countLimit = 128
        c.totalCostLimit = 4 * 1024 * 1024
        return c
    }()

    @MainActor static func image(
        for token: ExportMaskToken,
        fontPoints: CGFloat,
        dark: Bool,
        scale: CGFloat,
        onUserBubble: Bool = false
    ) -> UIImage {
        let bubbleKey: String
        let bubbleColor: UIColor?
        if onUserBubble {
            let resolved = UIColor(Theme.userBubbleText).resolvedColor(with: UITraitCollection(userInterfaceStyle: dark ? .dark : .light))
            var r: CGFloat = 0, g: CGFloat = 0, b: CGFloat = 0, a: CGFloat = 0
            resolved.getRed(&r, green: &g, blue: &b, alpha: &a)
            bubbleKey = "\(Int((r * 255).rounded()))-\(Int((g * 255).rounded()))-\(Int((b * 255).rounded()))"
            bubbleColor = resolved
        } else {
            bubbleKey = "card"
            bubbleColor = nil
        }
        let key = "\(token.style.rawValue)-\(token.widthChars)-\(token.seed)-\(Int(fontPoints.rounded()))-\(dark ? 1 : 0)-\(Int(scale.rounded()))-\(bubbleKey)" as NSString
        if let hit = cache.object(forKey: key) { return hit }

        let img = renderImage(for: token, fontPoints: fontPoints, dark: dark, scale: scale, bubbleInk: bubbleColor)
        let cost = Int(img.size.width * img.scale * img.size.height * img.scale * 4)
        cache.setObject(img, forKey: key, cost: max(cost, 1))
        return img
    }

    nonisolated static func renderImage(
        for token: ExportMaskToken,
        fontPoints: CGFloat,
        dark: Bool,
        scale: CGFloat,
        bubbleInk: UIColor? = nil
    ) -> UIImage {
        let width = min(max(CGFloat(token.widthChars) * fontPoints * 0.48, fontPoints * 2.2), fontPoints * 6.8).rounded(.up)
        let height = (fontPoints * 0.92).rounded(.up)
        let size = CGSize(width: width, height: height)
        let rect = CGRect(origin: .zero, size: size)
        let format = UIGraphicsImageRendererFormat()
        format.scale = max(scale, 2)
        format.opaque = false

        return UIGraphicsImageRenderer(size: size, format: format).image { ctx in
            let cg = ctx.cgContext
            switch token.style {
            case .solid:
                let radius = height * 0.28
                let path = UIBezierPath(roundedRect: rect, cornerRadius: radius)
                let fill: UIColor
                if let bubbleInk {
                    fill = bubbleInk.withAlphaComponent(Theme.Export.solidMaskBubbleAlpha)
                } else {
                    fill = dark ? Theme.Export.solidMaskDark : Theme.Export.solidMaskLight
                }
                cg.setFillColor(fill.cgColor)
                cg.addPath(path.cgPath)
                cg.fillPath()

            case .mosaic:
                let radius = height * 0.24
                let path = UIBezierPath(roundedRect: rect, cornerRadius: radius)
                cg.saveGState()
                cg.addPath(path.cgPath)
                cg.clip()

                let palette: [UIColor]
                if let bubbleInk {
                    palette = Theme.Export.mosaicBubbleAlphas.map { bubbleInk.withAlphaComponent($0) }
                } else {
                    palette = dark ? Theme.Export.mosaicDarkPalette : Theme.Export.mosaicLightPalette
                }
                let cell = max(Theme.Export.mosaicCellPoints, (height / 4).rounded(.down))
                let cols = max(1, Int(ceil(width / cell)))
                let rows = max(1, Int(ceil(height / cell)))
                for row in 0..<rows {
                    for col in 0..<cols {
                        let toneIndex = Int(mix(token.seed, row: row, col: col) % UInt64(palette.count))
                        cg.setFillColor(palette[toneIndex].cgColor)
                        cg.fill(CGRect(x: CGFloat(col) * cell, y: CGFloat(row) * cell, width: cell + 0.5, height: cell + 0.5))
                    }
                }
                cg.restoreGState()

                let border: UIColor
                if let bubbleInk {
                    border = bubbleInk.withAlphaComponent(0.20)
                } else {
                    border = dark ? Theme.Export.mosaicBorderDark : Theme.Export.mosaicBorderLight
                }
                cg.setStrokeColor(border.cgColor)
                cg.setLineWidth(Theme.Size.hairline)
                cg.addPath(UIBezierPath(roundedRect: rect.insetBy(dx: 0.25, dy: 0.25), cornerRadius: radius).cgPath)
                cg.strokePath()
            }
        }
    }

    /// SplitMix64 hash from mask seed and cell coordinates for crisp, deterministic mosaic shading.
    nonisolated private static func mix(_ seed: UInt64, row: Int, col: Int) -> UInt64 {
        var z = seed ^ (UInt64(row & 0xFFFF) << 16) ^ UInt64(col & 0xFFFF)
        z = (z &+ 0x9E37_79B9_7F4A_7C15)
        z = (z ^ (z >> 30)) &* 0xBF58_476D_1CE4_E5B9
        z = (z ^ (z >> 27)) &* 0x94D0_49BB_1331_11EB
        return z ^ (z >> 31)
    }
}

/// Composes SwiftUI `Text` with inline pre-rendered solid/mosaic mask images (synchronous for `ImageRenderer`).
@MainActor
enum ExportRedactedText {
    static func text(
        _ raw: String,
        fontPoints: CGFloat,
        dark: Bool,
        scale: CGFloat,
        inlineMarkdown: Bool = false,
        onUserBubble: Bool = false
    ) -> Text {
        if inlineMarkdown,
           let parsed = try? AttributedString(
               markdown: SingleTildeEscape.apply(raw),
               options: .init(interpretedSyntax: .inlineOnlyPreservingWhitespace)
           ) {
            return attributedText(parsed, fontPoints: fontPoints, dark: dark, scale: scale, onUserBubble: onUserBubble)
        }
        let segments = ExportRedactor.segments(in: raw)
        return segments.reduce(Text(verbatim: "")) { acc, seg in
            switch seg {
            case .text(let s):
                return acc + Text(verbatim: s)
            case .mask(let token):
                let img = ExportMaskRenderer.image(for: token, fontPoints: fontPoints, dark: dark, scale: scale, onUserBubble: onUserBubble)
                return acc + Text(Image(uiImage: img)).baselineOffset(-img.size.height * 0.14)
            }
        }
    }

    /// Walks parsed inline Markdown runs so formatting like `**secret**` or `` `/Users/a/file` `` keeps its styling
    /// and never leaves literal `*` or `` ` `` characters next to an inline mask bar.
    private static func attributedText(
        _ attributed: AttributedString,
        fontPoints: CGFloat,
        dark: Bool,
        scale: CGFloat,
        onUserBubble: Bool
    ) -> Text {
        var result = Text(verbatim: "")
        for run in attributed.runs {
            let slice = attributed[run.range]
            let plain = String(slice.characters)
            guard ExportRedactor.containsMask(plain) else {
                result = result + Text(AttributedString(slice))
                continue
            }
            let attrs = run.attributes
            for seg in ExportRedactor.segments(in: plain) {
                switch seg {
                case .text(let s):
                    if !s.isEmpty {
                        result = result + Text(AttributedString(s, attributes: attrs))
                    }
                case .mask(let token):
                    let img = ExportMaskRenderer.image(for: token, fontPoints: fontPoints, dark: dark, scale: scale, onUserBubble: onUserBubble)
                    result = result + Text(Image(uiImage: img)).baselineOffset(-img.size.height * 0.14)
                }
            }
        }
        return result
    }
}

/// Renders Markdown blocks that contain irreversible mask tokens (fenced code blocks, headings, quotes, lists, tables,
/// and inline-formatted paragraphs) without passing any raw marker text to `MarkdownUI`.
struct ExportMaskedMarkdownView: View {
    var markdown: String
    var dark: Bool
    var scale: CGFloat

    var body: some View {
        let blocks = ExportParts.split(markdown)
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            ForEach(Array(blocks.enumerated()), id: \.offset) { _, block in
                blockView(block)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    @ViewBuilder private func blockView(_ block: String) -> some View {
        let lines = block.components(separatedBy: "\n")
        if let first = lines.first, let fence = MarkdownFence.opening(first.trimmingCharacters(in: .whitespaces)) {
            let closed = lines.count > 1 && fence.isClosed(by: lines[lines.count - 1].trimmingCharacters(in: .whitespaces))
            let bodyLines = Array(lines.dropFirst().dropLast(closed ? 1 : 0))
            codeBlock(bodyLines.joined(separator: "\n"))
        } else if lines.count >= 2, lines[0].contains("|"), ShareCardBlocks.isDelimiter(lines[1]) {
            tableBlock(lines)
        } else if lines.allSatisfy({ $0.trimmingCharacters(in: .whitespaces).hasPrefix(">") }) {
            let content = lines.map { line -> String in
                let t = line.trimmingCharacters(in: .whitespaces)
                return t.hasPrefix("> ") ? String(t.dropFirst(2)) : String(t.dropFirst())
            }.joined(separator: "\n")
            quoteBlock(content)
        } else if lines.count == 1, let heading = parseHeading(lines[0]) {
            ExportRedactedText.text(heading.text, fontPoints: heading.points, dark: dark, scale: scale, inlineMarkdown: true)
                .font(heading.font)
                .fixedSize(horizontal: false, vertical: true)
                .frame(maxWidth: .infinity, alignment: .leading)
        } else if isList(lines) {
            listBlock(lines)
        } else {
            ExportRedactedText.text(block, fontPoints: Theme.Level.secondary.size, dark: dark, scale: scale, inlineMarkdown: true)
                .font(Theme.Font.secondary)
                .lineHeight(.secondary)
                .fixedSize(horizontal: false, vertical: true)
                .frame(maxWidth: .infinity, alignment: .leading)
        }
    }

    private func codeBlock(_ code: String) -> some View {
        ExportRedactedText.text(code, fontPoints: Theme.Level.code.size, dark: dark, scale: scale, inlineMarkdown: false)
            .font(Theme.Font.code)
            .fixedSize(horizontal: false, vertical: true)
            .padding(Theme.Space.m)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(Theme.codeBackground, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
    }

    private func quoteBlock(_ content: String) -> some View {
        HStack(alignment: .top, spacing: Theme.Space.s) {
            Capsule()
                .fill(Theme.accent)
                .frame(width: Theme.Size.ruleWide)
            ExportRedactedText.text(content, fontPoints: Theme.Level.secondary.size, dark: dark, scale: scale, inlineMarkdown: true)
                .font(Theme.Font.secondary)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
        }
        .padding(.horizontal, Theme.Space.m)
        .padding(.vertical, Theme.Space.s)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Theme.quoteBackground, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
    }

    private func listBlock(_ lines: [String]) -> some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            ForEach(Array(lines.enumerated()), id: \.offset) { _, line in
                let parsed = parseListItem(line)
                HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                    Text(verbatim: parsed.bullet)
                        .font(Theme.Font.secondaryStrong)
                        .foregroundStyle(.secondary)
                    ExportRedactedText.text(parsed.body, fontPoints: Theme.Level.secondary.size, dark: dark, scale: scale, inlineMarkdown: true)
                        .font(Theme.Font.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
                .frame(maxWidth: .infinity, alignment: .leading)
            }
        }
    }

    private func tableBlock(_ lines: [String]) -> some View {
        let rows = ([lines[0]] + Array(lines.dropFirst(2))).map { splitTableCells($0) }
        return VStack(alignment: .leading, spacing: Theme.Space.flush) {
            ForEach(Array(rows.enumerated()), id: \.offset) { rowIndex, cells in
                HStack(alignment: .top, spacing: Theme.Space.s) {
                    ForEach(Array(cells.enumerated()), id: \.offset) { _, cell in
                        ExportRedactedText.text(cell, fontPoints: Theme.Level.caption.size, dark: dark, scale: scale, inlineMarkdown: true)
                            .font(rowIndex == 0 ? Theme.Font.captionStrong : Theme.Font.caption)
                            .fixedSize(horizontal: false, vertical: true)
                            .frame(maxWidth: .infinity, alignment: .leading)
                    }
                }
                .padding(.horizontal, Theme.Space.s)
                .padding(.vertical, Theme.Space.sm)
                .background(rowIndex.isMultiple(of: 2) ? Color.clear : Color.primary.opacity(0.03))
                if rowIndex + 1 < rows.count { Divider() }
            }
        }
        .clipShape(.rect(cornerRadius: Theme.Radius.badge, style: .continuous))
        .overlay(
            RoundedRectangle(cornerRadius: Theme.Radius.badge, style: .continuous)
                .stroke(Theme.cardStroke, lineWidth: Theme.Size.hairline)
        )
    }

    private func parseHeading(_ line: String) -> (font: SwiftUI.Font, points: CGFloat, text: String)? {
        let trimmed = line.trimmingCharacters(in: .whitespaces)
        let hashes = trimmed.prefix { $0 == "#" }
        guard !hashes.isEmpty, hashes.count <= 6 else { return nil }
        let rest = trimmed.dropFirst(hashes.count)
        guard rest.hasPrefix(" ") else { return nil }
        let title = rest.trimmingCharacters(in: .whitespaces)
        guard !title.isEmpty else { return nil }
        if hashes.count == 1 { return (Theme.Font.title, Theme.Level.title.size, title) }
        if hashes.count == 2 { return (Theme.Font.heading, Theme.Level.heading.size, title) }
        return (Theme.Font.secondaryStrong, Theme.Level.secondary.size, title)
    }

    private func isList(_ lines: [String]) -> Bool {
        !lines.isEmpty && lines.allSatisfy { line in
            let t = line.trimmingCharacters(in: .whitespaces)
            if t.hasPrefix("- ") || t.hasPrefix("* ") || t.hasPrefix("+ ") { return true }
            if let dot = t.firstIndex(where: { $0 == "." || $0 == ")" }),
               !t[..<dot].isEmpty, t[..<dot].allSatisfy(\.isNumber) {
                let after = t.index(after: dot)
                return after < t.endIndex && t[after] == " "
            }
            return false
        }
    }

    private func parseListItem(_ line: String) -> (bullet: String, body: String) {
        let t = line.trimmingCharacters(in: .whitespaces)
        if t.hasPrefix("- ") || t.hasPrefix("* ") || t.hasPrefix("+ ") {
            return ("•", String(t.dropFirst(2)))
        }
        if let dot = t.firstIndex(where: { $0 == "." || $0 == ")" }) {
            let after = t.index(after: dot)
            let prefix = String(t[...dot])
            let body = after < t.endIndex ? String(t[after...]).trimmingCharacters(in: .whitespaces) : ""
            return (prefix, body)
        }
        return ("•", t)
    }

    private func splitTableCells(_ line: String) -> [String] {
        var trimmed = line.trimmingCharacters(in: .whitespaces)
        if trimmed.hasPrefix("|") { trimmed.removeFirst() }
        if trimmed.hasSuffix("|") { trimmed.removeLast() }
        return trimmed.split(separator: "|", omittingEmptySubsequences: false)
            .map { $0.trimmingCharacters(in: .whitespaces) }
    }
}

// MARK: What the picture draws

/// The picture's heading: the chat's title, then the day and who answers; a hairline under them.
struct ExportHeading: View {
    var title: String
    var subtitle: String
    var dark = false
    var scale: CGFloat = 2

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            if !title.isEmpty {
                ExportRedactedText.text(title, fontPoints: Theme.Level.heading.size, dark: dark, scale: scale)
                    .font(Theme.Font.heading)
                    .fixedSize(horizontal: false, vertical: true)
            }
            if !subtitle.isEmpty {
                Text(verbatim: subtitle).font(Theme.Font.caption).foregroundStyle(.secondary)
            }
            Divider().padding(.top, Theme.Space.s)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}

/// Who wrote a reply, over it: the Agent's mark (or the official Persona icon when anonymized) and its name.
struct ExportAuthor: View {
    var message: ExportMessage
    var anonymized = false

    var body: some View {
        HStack(spacing: Theme.Space.xs) {
            mark
            Text(verbatim: message.author).font(Theme.Font.labelStrong).foregroundStyle(.secondary)
        }
    }

    @ViewBuilder private var mark: some View {
        if anonymized {
            ExportOfficialIcon(size: Theme.Size.markM)
        } else if message.role == .persona {
            PersonaAvatar(size: Theme.Size.markM)
        } else if !message.prefersLetterMark, let brand = AgentKind.brand(named: message.author) {
            Image(brand).resizable().scaledToFit().foregroundStyle(.primary)
                .padding(Theme.Space.xxs)
                .frame(width: Theme.Size.markM, height: Theme.Size.markM)
                .background(Color(.secondarySystemBackground), in: .circle)
        } else {
            Text(verbatim: AgentKind(brand: nil, name: message.author, surface: nil).letter)
                .font(Theme.Font.label).foregroundStyle(.secondary)
                .frame(width: Theme.Size.markM, height: Theme.Size.markM)
                .background(Color(.secondarySystemBackground), in: .circle)
        }
    }
}

/// Your message: its photos, three to a row, and its words in your bubble, on the right.
struct ExportBubble: View {
    var message: ExportMessage
    var photos: [UIImage]
    var column: CGFloat
    var dark = false
    var scale: CGFloat = 2

    var body: some View {
        let widest = column * 0.8
        VStack(alignment: .trailing, spacing: Theme.Space.xs) {
            if !photos.isEmpty { ExportGrid(images: photos.map(Optional.some), width: widest, trailing: true) }
            if !message.text.isEmpty {
                ExportRedactedText.text(
                    message.text,
                    fontPoints: Theme.Level.secondary.size,
                    dark: dark,
                    scale: scale,
                    inlineMarkdown: false,
                    onUserBubble: true
                )
                    .font(Theme.Font.secondary)
                    .foregroundStyle(Theme.userBubbleText)
                    .fixedSize(horizontal: false, vertical: true)
                    .padding(.horizontal, Theme.Space.m)
                    .padding(.vertical, Theme.Space.s)
                    .background(Theme.userBubble, in: .rect(cornerRadius: Theme.Radius.bubble, style: .continuous))
                    .frame(maxWidth: widest, alignment: .trailing)
            }
        }
        .frame(maxWidth: .infinity, alignment: .trailing)
    }
}

/// One part of a reply as the picture draws it.
struct ExportPartView: View {
    var part: ExportPart
    var assets: ExportAssets
    var column: CGFloat
    var dark = false
    var scale: CGFloat = 2

    var body: some View {
        switch part {
        case .markdown(let md):
            if ExportRedactor.containsMask(md) {
                ExportMaskedMarkdownView(markdown: md, dark: dark, scale: scale)
            } else {
                Markdown(SingleTildeEscape.apply(Links.markdown(md)))
                    .markdownTheme(.export)
                    .fixedSize(horizontal: false, vertical: true)
                    .frame(maxWidth: .infinity, alignment: .leading)
            }
        case .mathText(let md):
            ExportMathText(markdown: md, dark: dark, scale: scale)
        case .images(let pictures):
            ExportGrid(images: pictures.map { assets.images[$0.url] }, width: column, trailing: false)
        case .card(let card):
            ShareCardPartView(part: card)
        }
    }
}

/// A paragraph with formulas in it: its words as text and each formula as the picture drawn first, in the line.
struct ExportMathText: View {
    var markdown: String
    var dark = false
    var scale: CGFloat = 2

    var body: some View {
        segments.reduce(Text(verbatim: "")) { $0 + $1 }
            .font(Theme.Font.secondary)
            .textRenderer(InlineFormulaBaselines()) // it holds formulas
            .fixedSize(horizontal: false, vertical: true)
            .frame(maxWidth: .infinity, alignment: .leading)
    }

    private var segments: [Text] {
        var out: [Text] = []
        var rest = Substring(markdown)
        let marker = "](\(MathMarkdown.scheme):"
        while let hit = rest.range(of: marker), let open = rest[..<hit.lowerBound].range(of: "![", options: .backwards),
              let close = rest[hit.upperBound...].firstIndex(of: ")") {
            out.append(words(rest[..<open.lowerBound]))
            let tex = String(rest[hit.upperBound..<close]).removingPercentEncoding ?? ""
            if let img = MarkdownRenderer.shared.cached(.inlineMath, tex, dark: false, points: ExportRenderedFence.textPoints) {
                // On the words' baseline (`InlineFormula`, `InlineFormulaBaselines` above).
                out.append(Text(InlineFormula.lineImage(img, points: ExportRenderedFence.textPoints)))
            } else {
                out.append(Text(verbatim: tex).font(Theme.Font.code))
            }
            rest = rest[rest.index(after: close)...]
        }
        out.append(words(rest))
        return out
    }

    private func words(_ s: Substring) -> Text {
        ExportRedactedText.text(String(s), fontPoints: Theme.Level.secondary.size, dark: dark, scale: scale, inlineMarkdown: true)
    }
}

/// Pictures in a reply or your photos, laid out as the chat lays out a reply's (`ReplyImageLayout`, #9474): one alone
/// `Theme.Size.replyPicture` high and as wide as its shape allows, never larger than itself; several as squares, two
/// side by side, three to a row past that (four 2 × 2), and all of them: a picture cannot open "+3". One that did not
/// load is a tile with the broken-picture mark.
struct ExportGrid: View {
    var images: [UIImage?]
    var width: CGFloat
    var trailing: Bool

    var body: some View {
        let align: HorizontalAlignment = trailing ? .trailing : .leading
        if images.count == 1, let one = images[0] {
            let pixels = CGSize(width: one.size.width * one.scale, height: one.size.height * one.scale)
            let size = ReplyImageLayout.single(pixels: pixels, column: width, height: Theme.Size.replyPicture)
            tile(one, size: size)
                .frame(maxWidth: .infinity, alignment: trailing ? .trailing : .leading)
        } else {
            let grid = ReplyImageLayout.grid(count: images.count, column: width, widest: Theme.Size.replyPictures,
                                             gap: Theme.Space.replyPictureGap)
            let columns = grid.columns, side = grid.tile
            VStack(alignment: align, spacing: Theme.Space.replyPictureGap) {
                ForEach(Array(stride(from: 0, to: images.count, by: columns)), id: \.self) { start in
                    HStack(spacing: Theme.Space.replyPictureGap) {
                        ForEach(start..<min(start + columns, images.count), id: \.self) { i in
                            tile(images[i], size: CGSize(width: side, height: side))
                        }
                    }
                }
            }
            .frame(maxWidth: .infinity, alignment: trailing ? .trailing : .leading)
        }
    }

    @ViewBuilder private func tile(_ image: UIImage?, size: CGSize) -> some View {
        Group {
            if let image {
                Image(uiImage: image).resizable().scaledToFill()
            } else {
                ThemedIcon(Theme.Icon.brokenImage).font(Theme.Font.heading).foregroundStyle(.secondary)
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
                    .background(Theme.codeBackground)
            }
        }
        .frame(width: size.width, height: size.height)
        .clipShape(.rect(cornerRadius: Theme.Radius.control, style: .continuous))
    }
}

/// Official Persona app icon mark for exported images: never depends on the user's custom assistant avatar or name.
struct ExportOfficialIcon: View {
    var size: CGFloat

    var body: some View {
        Image(AppIconChoice.standard.preview)
            .resizable()
            .scaledToFill()
            .frame(width: size, height: size)
            .clipShape(.rect(cornerRadius: Theme.Radius.appIcon(size), style: .continuous))
            .overlay(
                RoundedRectangle(cornerRadius: Theme.Radius.appIcon(size), style: .continuous)
                    .stroke(Theme.cardStroke, lineWidth: Theme.Size.hairline)
            )
            .accessibilityHidden(true)
    }
}

/// Pure official Persona brand footer: displays only the official Persona icon, the product name `"Persona"`, and the
/// page number when paginated. Never reads or leaks the user's custom private assistant name or custom avatar.
struct ExportFooter: View {
    var page: String?

    /// The exact brand label rendered in the footer.
    static let brandName = PersonaBrandLockup.product

    var body: some View {
        VStack(spacing: Theme.Space.m) {
            Divider()
            HStack(spacing: Theme.Space.xs) {
                ExportOfficialIcon(size: Theme.Size.badge)
                Text(verbatim: Self.brandName)
                    .font(Theme.Font.labelStrong)
                    .foregroundStyle(.secondary)
                if let page {
                    Text(verbatim: "· " + page)
                        .font(Theme.Font.label)
                        .foregroundStyle(.tertiary)
                        .monospacedDigit()
                }
            }
            .frame(maxWidth: .infinity)
        }
        .padding(.horizontal, Theme.Space.l)
        .accessibilityElement(children: .combine)
    }
}
#endif
