import CoreGraphics
import ImageIO
import os
import SwiftUI
import UIKit
import UniformTypeIdentifiers

/// A formula drawn for a line of text, set on the line's baseline (docs/apple/ios.md「Math and diagrams」, #36057). The
/// page's snapshot of a formula is as tall as the page's line box around it: for `L_i` at 17 pt it is 24 pt with 8 pt
/// under the baseline, where the formula itself reaches 3 pt under it. A picture in a line of text stands on the
/// baseline by its bottom, so every formula rode above the words like a superscript, and its height spread its line
/// apart.
/// - The picture is cropped to the formula: the rows of its TeX box (`MarkdownRenderer.Line`), of any ink outside that
///   box (`\smash`, the edges of its letters) and of its baseline. It carries how far its baseline is above its bottom,
///   its depth, as `UIImage.baselineOffsetFromBottom`; its PNG on disk keeps it too.
/// - SwiftUI ignores that baseline in `Text(Image)` (and an image's alignment insets; what an image draws past its own
///   size is cut off), and MarkdownUI's inline images are a bare `Text(image)`. So a line of text that may hold formulas
///   is drawn by `InlineFormulaBaselines`, which draws each formula's run that much lower; `lineImage` notes the size
///   it is known by.
nonisolated enum InlineFormula {
    /// The pixel rows kept of a snapshot: from `top` up to `bottom` (not included), its baseline that far above `bottom`.
    nonisolated struct Rows: Equatable {
        var top: Int
        var bottom: Int
        var baselineFromBottom: CGFloat
    }

    /// The rows to keep of a snapshot `height` pixels tall of the page's `rect`, with ink on rows `ink`.
    static func rows(height: Int, rect: CGRect, line: MarkdownRenderer.Line, ink: ClosedRange<Int>?) -> Rows? {
        guard height > 0, rect.height > 0 else { return nil }
        let perUnit = CGFloat(height) / rect.height // pixels per unit of the page (a point on the iPhone)
        func row(_ y: CGFloat) -> CGFloat { (y - rect.minY) * perUnit }
        let baseline = row(line.baseline)
        var top = Int(row(min(line.top, line.baseline)).rounded(.down))
        var bottom = Int(row(max(line.bottom, line.baseline)).rounded(.up))
        if let ink {
            top = min(top, ink.lowerBound)
            bottom = max(bottom, ink.upperBound + 1)
        }
        top = max(0, top)
        bottom = min(height, bottom)
        guard bottom > top else { return nil }
        return Rows(top: top, bottom: bottom, baselineFromBottom: CGFloat(bottom) - baseline)
    }

    /// The first and last pixel rows with any ink; nil when nothing was drawn.
    static func inkRows(_ image: CGImage) -> ClosedRange<Int>? {
        let width = image.width, height = image.height
        guard width > 0, height > 0,
              let context = CGContext(data: nil, width: width, height: height, bitsPerComponent: 8, bytesPerRow: 0,
                                      space: CGColorSpaceCreateDeviceRGB(), bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue)
        else { return nil }
        context.draw(image, in: CGRect(x: 0, y: 0, width: width, height: height))
        guard let pixels = context.data?.assumingMemoryBound(to: UInt8.self) else { return nil }
        let stride = context.bytesPerRow
        func inked(_ y: Int) -> Bool { (0..<width).contains { pixels[y * stride + $0 * 4 + 3] > 0 } }
        guard let first = (0..<height).first(where: inked), let last = (0..<height).last(where: inked) else { return nil }
        return first...last
    }

    /// The snapshot of a formula in a line of text, cropped to the formula and carrying its baseline; nil when it cannot be.
    static func cropped(_ snapshot: UIImage, rect: CGRect, line: MarkdownRenderer.Line) -> UIImage? {
        guard let cg = snapshot.cgImage, let rows = rows(height: cg.height, rect: rect, line: line, ink: inkRows(cg)),
              let kept = cg.cropping(to: CGRect(x: 0, y: rows.top, width: cg.width, height: rows.bottom - rows.top))
        else { return nil }
        return image(kept, scale: snapshot.scale, baselinePixels: rows.baselineFromBottom)
    }

    /// A formula's picture: a template, so it takes the words' color, with its baseline `baselinePixels` above its bottom.
    static func image(_ cg: CGImage, scale: CGFloat, baselinePixels: CGFloat) -> UIImage {
        UIImage(cgImage: cg, scale: scale, orientation: .up)
            .withRenderingMode(.alwaysTemplate)
            .withBaselineOffset(fromBottom: baselinePixels / scale)
    }

    /// The PNG of a formula's picture, its baseline in it (`baseline(in:)`); nil for a picture without a baseline.
    static func png(_ image: UIImage) -> Data? {
        guard let offset = image.baselineOffsetFromBottom, let cg = image.cgImage else { return nil }
        let data = NSMutableData()
        guard let destination = CGImageDestinationCreateWithData(data, UTType.png.identifier as CFString, 1, nil) else { return nil }
        let note = mark + String(Double(offset * image.scale))
        CGImageDestinationAddImage(destination, cg, [kCGImagePropertyPNGDictionary: [kCGImagePropertyPNGDescription: note]] as CFDictionary)
        return CGImageDestinationFinalize(destination) ? data as Data : nil
    }

    /// The baseline a formula's PNG keeps (`png`), in pixels above its bottom; nil in any other picture.
    static func baseline(in source: CGImageSource) -> CGFloat? {
        guard let properties = CGImageSourceCopyPropertiesAtIndex(source, 0, nil) as? [CFString: Any],
              let png = properties[kCGImagePropertyPNGDictionary] as? [CFString: Any],
              let note = png[kCGImagePropertyPNGDescription] as? String, note.hasPrefix(mark),
              let value = Double(note.dropFirst(mark.count)), value.isFinite
        else { return nil }
        return CGFloat(value)
    }

    private static let mark = "persona-formula-baseline:"

    // MARK: - In a line of text

    /// The most a formula is drawn under the baseline, in ems of its size. Common inline formulas reach less (a fraction
    /// 0.38, a sum 0.27); a deeper one (`\underbrace`, a fraction in a fraction) keeps this much under the baseline and
    /// rides up by the rest rather than reach into the line below.
    static let deepestShift: CGFloat = 0.5

    /// A formula's picture for a line of text drawn by `InlineFormulaBaselines`, its size noted with how much lower to
    /// draw it. Of two formulas the same size that sit differently, the later is made a pixel wider, so a size names one.
    static func lineImage(_ picture: UIImage, points: CGFloat) -> Image {
        guard let depth = picture.baselineOffsetFromBottom else { return Image(uiImage: picture).renderingMode(.template) }
        let shift = max(0, min(depth, points * deepestShift))
        var shown = picture
        while true {
            let key = Key(shown.size)
            if shifts.withLock({ $0.note(key, shift) }) { break }
            guard let wider = widened(shown) else { break }
            shown = wider
        }
        return Image(uiImage: shown).renderingMode(.template)
    }

    /// How much lower a picture this size in a line of text is drawn; nil when no formula is this size.
    static func shift(width: CGFloat, height: CGFloat) -> CGFloat? {
        let key = Key(CGSize(width: width, height: height))
        return shifts.withLock { $0.byKey[key] }
    }

    /// The most any formula noted so far is drawn lower.
    static var deepest: CGFloat { shifts.withLock { $0.deepest } }

    /// A picture's size to a hundredth of a point (pictures are whole pixels: thirds and halves of a point).
    nonisolated struct Key: Hashable, Sendable {
        let width: Int
        let height: Int

        init(_ size: CGSize) {
            width = Int((size.width * 100).rounded())
            height = Int((size.height * 100).rounded())
        }
    }

    /// The formulas handed to lines of text: how much lower each size is drawn, the oldest forgotten past `limit`.
    nonisolated struct Shifts: Sendable {
        var byKey: [Key: CGFloat] = [:]
        var order: [Key] = []
        var deepest: CGFloat = 0
        static let limit = 2048

        /// Notes a size and its shift; false when the size is another formula's that sits differently.
        mutating func note(_ key: Key, _ shift: CGFloat) -> Bool {
            if let known = byKey[key] { return abs(known - shift) < 0.01 }
            if order.count >= Self.limit { byKey[order.removeFirst()] = nil }
            byKey[key] = shift
            order.append(key)
            deepest = max(deepest, shift)
            return true
        }
    }

    private static let shifts = OSAllocatedUnfairLock(initialState: Shifts())

    /// The picture with a clear column of one pixel on its right, its baseline kept.
    private static func widened(_ picture: UIImage) -> UIImage? {
        guard let cg = picture.cgImage,
              let context = CGContext(data: nil, width: cg.width + 1, height: cg.height, bitsPerComponent: 8, bytesPerRow: 0,
                                      space: CGColorSpaceCreateDeviceRGB(), bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue)
        else { return nil }
        context.draw(cg, in: CGRect(x: 0, y: 0, width: cg.width, height: cg.height))
        guard let wider = context.makeImage() else { return nil }
        return image(wider, scale: picture.scale, baselinePixels: (picture.baselineOffsetFromBottom ?? 0) * picture.scale)
    }
}

/// Draws lines of text with their inline formulas on the baseline (`InlineFormula`): a picture the size of a formula's
/// is drawn as much lower as the formula reaches under its baseline. The layout stays SwiftUI's, the line as tall as
/// before. Only where words hold formulas (`formulaBaselines()`, `drawsFormulas`).
nonisolated struct InlineFormulaBaselines: TextRenderer {
    var displayPadding: EdgeInsets { EdgeInsets(top: 0, leading: 0, bottom: InlineFormula.deepest, trailing: 0) }

    func draw(layout: Text.Layout, in context: inout GraphicsContext) {
        let any = InlineFormula.deepest > 0
        for line in layout {
            guard any, line.contains(where: { Self.shift(of: $0) != nil }) else {
                context.draw(line)
                continue
            }
            for run in line {
                if let shift = Self.shift(of: run) {
                    var lower = context
                    lower.translateBy(x: 0, y: shift)
                    lower.draw(run)
                } else {
                    context.draw(run)
                }
            }
        }
    }

    /// How much lower a run is drawn: a picture (it has no descent) the size of a formula's.
    private static func shift(of run: Text.Layout.Run) -> CGFloat? {
        let bounds = run.typographicBounds
        guard bounds.descent == 0, let shift = InlineFormula.shift(width: bounds.width, height: bounds.ascent), shift > 0 else { return nil }
        return shift
    }
}

extension InlineFormula {
    /// Whether text may hold an inline formula: a `$` or a `\(` (a price too). For text still being written, which is not
    /// rewritten yet; a written message asks its Markdown (`AssistantRowText.drawsFormulas`).
    static func mayBeIn(_ text: String) -> Bool { text.contains("$") || text.contains("\\(") }
}

extension EnvironmentValues {
    /// Set by a chat message whose words hold an inline formula (`AssistantRowText.drawsFormulas`, a streaming reply):
    /// its blocks are drawn by `InlineFormulaBaselines`. Off everywhere else, where text is drawn as SwiftUI draws it: a
    /// custom renderer costs every paragraph it is on (a long one took about 2.5 times as long to draw, measured in a
    /// Debug build), and most replies have no formula.
    @Entry var drawsFormulas = false
}

extension View {
    /// Its text drawn with inline formulas on the baseline (`InlineFormulaBaselines`), in a message that sets
    /// `drawsFormulas`; otherwise as it was.
    func formulaBaselines() -> some View { modifier(FormulaBaselines()) }
}

private struct FormulaBaselines: ViewModifier {
    @Environment(\.drawsFormulas) private var on

    func body(content: Content) -> some View {
        if on { content.textRenderer(InlineFormulaBaselines()) } else { content }
    }
}
