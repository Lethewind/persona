import CoreGraphics
import Foundation
import SwiftUI
import Testing
import UIKit
@testable import Persona

/// Inline formulas (#36057): drawn by the real page (KaTeX in WebKit) and set in a line of words as MarkdownUI sets an
/// inline image (`Text(Image)`) and the chat draws it (`formulaBaselines()`), a formula's baseline lands within a point
/// of the words' baseline at the smallest, the default and the largest reading size, what it has under its baseline is
/// drawn there, and a small one leaves its line as tall as a line of words. Before, the picture's bottom stood on the
/// baseline: `L_i` rode 8 pt high at 17 pt and its line grew by as much.
@MainActor @Suite(.serialized, .timeLimit(.minutes(2)))
struct InlineMathBaselineTests {
    /// Each is drawn after an upright H and a space: that H stands on the formula's baseline as the words' H does on theirs.
    static let formulas = ["L_i", "B_{kv}", "\\sum L_i", "K", "x_i^2", "\\frac{a}{b}"]
    /// Formulas that reach no further above or below their baseline than the words do.
    static let small: Set<String> = ["L_i", "B_{kv}", "K"]
    static let sizes: [UIContentSizeCategory] = [.extraSmall, .large, .accessibilityExtraExtraExtraLarge]

    @Test func formulasSitOnTheWordsBaselineAtEveryTextSize() async throws {
        let (renderer, dir) = try await Self.renderer()
        defer { try? FileManager.default.removeItem(at: dir) }
        for category in Self.sizes {
            let points = Self.bodyPoints(category)
            for tex in Self.formulas {
                let image = try await renderer.image(.inlineMath, "\\mathrm{H}\\;" + tex, dark: false, points: points)
                let depth = try #require(image.baselineOffsetFromBottom, "\(tex) at \(points) pt has no baseline")
                let line = try #require(Self.measure(image, points: points), "\(tex) at \(points) pt: nothing to measure")
                #expect(abs(line.formulaBaseline - line.wordsBaseline) <= 1,
                        "\(tex) at \(points) pt: its baseline is \(line.wordsBaseline - line.formulaBaseline) pt above the words'")
                #expect(abs(line.formulaBottom - (line.wordsBaseline + depth)) <= 1,
                        "\(tex) at \(points) pt: drawn down to \(line.formulaBottom - line.wordsBaseline) pt under the baseline, not \(depth)")
                if Self.small.contains(tex) {
                    #expect(line.height - line.wordsHeight <= 0.5,
                            "\(tex) at \(points) pt makes its line \(line.height - line.wordsHeight) pt taller than the words'")
                }
            }
        }
    }

    @Test func aDeepFormulaReachesHalfAnEmUnderTheBaseline() async throws {
        let (renderer, dir) = try await Self.renderer()
        defer { try? FileManager.default.removeItem(at: dir) }
        let image = try await renderer.image(.inlineMath, "\\mathrm{H}\\;\\underbrace{a+b}_{n}", dark: false, points: 17)
        #expect((image.baselineOffsetFromBottom ?? 0) > 17 * InlineFormula.deepestShift)
        let line = try #require(Self.measure(image, points: 17))
        #expect(abs(line.formulaBottom - (line.wordsBaseline + 17 * InlineFormula.deepestShift)) <= 1)
    }

    @Test func formulasTheSameSizeEachKeepTheirOwnShift() throws {
        // 301 × 157 pixels at 3×: a size no other formula here has.
        let context = try #require(CGContext(data: nil, width: 301, height: 157, bitsPerComponent: 8, bytesPerRow: 0,
                                             space: CGColorSpaceCreateDeviceRGB(), bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue))
        let pixels = try #require(context.makeImage())
        _ = InlineFormula.lineImage(InlineFormula.image(pixels, scale: 3, baselinePixels: 3), points: 17)
        _ = InlineFormula.lineImage(InlineFormula.image(pixels, scale: 3, baselinePixels: 6), points: 17)
        _ = InlineFormula.lineImage(InlineFormula.image(pixels, scale: 3, baselinePixels: 3), points: 17)
        #expect(InlineFormula.shift(width: 301 / 3, height: 157 / 3) == 1)
        #expect(InlineFormula.shift(width: 302 / 3, height: 157 / 3) == 2)
        #expect(InlineFormula.shift(width: 303 / 3, height: 157 / 3) == nil)
    }

    @Test func aFormulaReadBackFromDiskKeepsItsBaseline() async throws {
        let (renderer, dir) = try await Self.renderer()
        defer { try? FileManager.default.removeItem(at: dir) }
        let drawn = try await renderer.image(.inlineMath, "L_i", dark: false, points: 17)
        let offset = try #require(drawn.baselineOffsetFromBottom)
        let file = dir.appending(path: MarkdownRenderer.key(.inlineMath, "L_i", dark: false, points: 17) + ".png")
        try await Self.waitUntil("the picture was kept on disk") { FileManager.default.fileExists(atPath: file.path) }
        // A renderer that cannot draw: what it gives was read from the disk.
        let reader = MarkdownRenderer(cacheDirectory: dir) { throw MarkdownRenderer.Failure.unavailable }
        let read = try await reader.image(.inlineMath, "L_i", dark: false, points: 17)
        #expect(read.size == drawn.size)
        #expect(abs((read.baselineOffsetFromBottom ?? -1) - offset) < 0.01)
        #expect(read.renderingMode == .alwaysTemplate)
    }

    @Test func keepsTheTeXBoxTheInkAndTheBaselineRows() {
        // A box 24 units tall in the page, drawn at 3 pixels a unit; the baseline 16 units down.
        let rect = CGRect(x: 64, y: 64, width: 20, height: 24)
        let line = MarkdownRenderer.Line(baseline: 80, top: 68.4, bottom: 82.6)
        // The TeX box (rows 13…55), widened by ink just outside it.
        #expect(InlineFormula.rows(height: 72, rect: rect, line: line, ink: 12...56) == .init(top: 12, bottom: 57, baselineFromBottom: 9))
        #expect(InlineFormula.rows(height: 72, rect: rect, line: line, ink: nil) == .init(top: 13, bottom: 56, baselineFromBottom: 8))
        // `\smash`: no TeX box, all ink.
        let smashed = MarkdownRenderer.Line(baseline: 80, top: 80, bottom: 80)
        #expect(InlineFormula.rows(height: 72, rect: rect, line: smashed, ink: 20...60) == .init(top: 20, bottom: 61, baselineFromBottom: 13))
        // A superscript alone, all above the baseline: the baseline's row is kept, so it still stands up there.
        let raised = MarkdownRenderer.Line(baseline: 80, top: 70, bottom: 76)
        #expect(InlineFormula.rows(height: 72, rect: rect, line: raised, ink: 18...35) == .init(top: 18, bottom: 48, baselineFromBottom: 0))
        #expect(InlineFormula.rows(height: 0, rect: rect, line: line, ink: nil) == nil)
    }

    @Test func readsTheLineAfterTheBox() throws {
        let inline = try WebKitMarkdownRenderPage.bounds(from: [64, 64, 20, 24, 80, 68.4, 82.6] as [NSNumber]).get()
        #expect(inline.rect == CGRect(x: 64, y: 64, width: 20, height: 24))
        #expect(inline.line == MarkdownRenderer.Line(baseline: 80, top: 68.4, bottom: 82.6))
        #expect(try WebKitMarkdownRenderPage.bounds(from: [64, 64, 20, 24] as [NSNumber]).get().line == nil)
        #expect((try? WebKitMarkdownRenderPage.bounds(from: [64, 64, 20, 24, 80] as [NSNumber]).get()) == nil)
    }

    @Test func onlyRepliesWithFormulasAreDrawnByTheFormulaRenderer() {
        #expect(AssistantRowText("每个格点记作 $L_i$，预算是 \\(B_{kv}\\)。").drawsFormulas)
        #expect(!AssistantRowText("费用大约 $5 到 $10 一个月（这不是公式）。").drawsFormulas)
        #expect(!AssistantRowText("No formula here, only `code` and **bold**.").drawsFormulas)
        #expect(InlineFormula.mayBeIn("the share \\(a\\) is") && InlineFormula.mayBeIn("$x$") && !InlineFormula.mayBeIn("plain words"))
    }

    @Test func formulasAreDrawnAtTheReadingSize() {
        let chosen = AppModel.shared.textSize
        defer { AppModel.shared.textSize = chosen }
        for size in TextSize.allCases {
            AppModel.shared.textSize = size
            let reading = UIContentSizeCategory(size.applied(to: WindowTextSize.system))
            #expect(RenderedText.points == Self.bodyPoints(reading), "\(size)")
        }
    }

    // MARK: - Helpers

    private static func bodyPoints(_ category: UIContentSizeCategory) -> CGFloat {
        UIFont.preferredFont(forTextStyle: .body, compatibleWith: UITraitCollection(preferredContentSizeCategory: category)).pointSize
    }

    private static func renderer() async throws -> (MarkdownRenderer, URL) {
        try await waitUntil("the test host has a window for WebKit") {
            UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.contains { !$0.windows.isEmpty }
        }
        let dir = FileManager.default.temporaryDirectory.appending(path: "inline-math-\(UUID().uuidString)", directoryHint: .isDirectory)
        return (MarkdownRenderer(cacheDirectory: dir), dir)
    }

    /// Where a line of words with the formula between them stands, in points from its top: the bottom of the formula's
    /// H and of the words' H (each on its baseline), the formula's lowest ink, the line's height and a line of words'.
    private static func measure(_ formula: UIImage, points: CGFloat)
        -> (formulaBaseline: CGFloat, wordsBaseline: CGFloat, formulaBottom: CGFloat, height: CGFloat, wordsHeight: CGFloat)? {
        let font = Font.system(size: points)
        let words = Color(red: 0, green: 0, blue: 0), mark = Color(red: 1, green: 0, blue: 0)
        let line = (Text(verbatim: "H").foregroundStyle(words)
                    + Text(InlineFormula.lineImage(formula, points: points)).foregroundStyle(mark)
                    + Text(verbatim: "H").foregroundStyle(words)).font(font)
        // Room under the line, as a column of text has below a line: the picture only holds the view's own frame.
        guard let set = Pixels(render(line.formulaBaselines().environment(\.drawsFormulas, true).padding(.bottom, points))),
              let alone = Pixels(render(Text(verbatim: "HH").font(font).padding(.bottom, points))) else { return nil }
        // The formula's H: its columns from the first marked one to the first without a mark.
        guard let first = (0..<set.width).first(where: { x in (0..<set.height).contains { set.isMark(x, $0) } }) else { return nil }
        let columns = first..<((first..<set.width).first { x in !(0..<set.height).contains { set.isMark(x, $0) } } ?? set.width)
        let all = 0..<set.width
        guard let hBottom = (0..<set.height).last(where: { y in columns.contains { set.isMark($0, y) } }),
              let wordsBottom = (0..<set.height).last(where: { y in all.contains { set.isWords($0, y) } }),
              let inkBottom = (0..<set.height).last(where: { y in all.contains { set.isMark($0, y) } })
        else { return nil }
        let scale = CGFloat(Pixels.scale)
        return (CGFloat(hBottom + 1) / scale, CGFloat(wordsBottom + 1) / scale, CGFloat(inkBottom + 1) / scale,
                CGFloat(set.height) / scale, CGFloat(alone.height) / scale)
    }

    private static func render(_ view: some View) -> CGImage? {
        let renderer = ImageRenderer(content: view)
        renderer.scale = CGFloat(Pixels.scale)
        return renderer.cgImage
    }

    /// A rendered line's pixels: the words drawn black, the formula red.
    private struct Pixels {
        static let scale = 3
        let width: Int
        let height: Int
        private let rgba: [UInt8]

        init?(_ image: CGImage?) {
            guard let image else { return nil }
            let w = image.width, h = image.height
            var rgba = [UInt8](repeating: 0, count: w * h * 4)
            let drawn = rgba.withUnsafeMutableBytes { buffer -> Bool in
                guard let context = CGContext(data: buffer.baseAddress, width: w, height: h, bitsPerComponent: 8,
                                              bytesPerRow: w * 4, space: CGColorSpaceCreateDeviceRGB(),
                                              bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue) else { return false }
                context.draw(image, in: CGRect(x: 0, y: 0, width: w, height: h))
                return true
            }
            guard drawn else { return nil }
            width = w
            height = h
            self.rgba = rgba
        }

        private func at(_ x: Int, _ y: Int) -> (r: Int, g: Int, a: Int) {
            let i = (y * width + x) * 4
            return (Int(rgba[i]), Int(rgba[i + 1]), Int(rgba[i + 3]))
        }

        /// At least half covered by the formula (red).
        func isMark(_ x: Int, _ y: Int) -> Bool { let p = at(x, y); return p.a >= 128 && p.r > 2 * p.g }
        /// At least half covered by the words (black).
        func isWords(_ x: Int, _ y: Int) -> Bool { let p = at(x, y); return p.a >= 128 && p.r <= 2 * p.g }
    }

    private static func waitUntil(_ description: String, _ condition: () -> Bool) async throws {
        let deadline = ContinuousClock.now + .seconds(5)
        while !condition(), ContinuousClock.now < deadline { try await Task.sleep(for: .milliseconds(20)) }
        try #require(condition(), "\(description)")
    }
}
