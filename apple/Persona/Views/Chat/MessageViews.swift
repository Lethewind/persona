import BeautifulUI
import MarkdownUI
import PersonaKit
import SwiftUI
import PersonaWire

extension MarkdownUI.Theme {
    /// Reading-first markdown: system body text, roomy lists, quiet code blocks.
    /// The base size is the body level's (`Theme.Level.body`: 17 on the iPhone, 13 on the Mac, where a fixed 17 put
    /// replies and profiles a size above the user's bubble, #779); MarkdownUI scales it with Dynamic Type (a
    /// ScaledMetric relative to .body), so a reply and the user's bubble are one size at every setting. Headings follow
    /// `Theme.Font`: the first is the title level (1.3 em), the second and third the heading level (body size, semibold),
    /// told apart by the space above them, the rest a step smaller in a quieter ink (`minorHeading`); code blocks are the
    /// code level. Paragraphs have the body's line height (1.45: 0.26 em over SF's own 1.19). On the Mac, where
    /// ScaledMetric does not follow Small / Standard / Large, the base size is times `Theme.Font.scale` (#833) and the
    /// theme is made again when it changes (once on the iPhone).
    @MainActor static var persona: MarkdownUI.Theme { personaAtScale.value }
    @MainActor private static let personaAtScale = PerTextScale { makePersona() }

    @MainActor private static func makePersona() -> MarkdownUI.Theme {
        MarkdownUI.Theme()
            .text { FontSize(Theme.Level.body.size * Theme.Font.scale) }
            .code {
                // The system's monospaced face on no background (#9477), tappable to copy (#2984, `CodeCopyMarkdown`).
                // Monospaced as the code blocks are, which holds because the blocks give their runs their fonts
                // (`runFonts`); its ink is `InlineCodeInk`'s. A thin space where it meets a CJK letter (`InlineCodeGap`).
                FontFamilyVariant(.monospaced)
                FontSize(.em(ReplyMetrics.inlineCode))
                InlineCodeInk()
            }
            .strong { FontWeight(.semibold) }
            .link { ForegroundColor(Theme.accent) }
            .heading1 { config in personaHeading1(config) }
            .heading2 { config in personaHeading2(config) }
            .heading3 { config in personaHeading3(config) }
            .heading4 { config in minorHeading(config) }
            .heading5 { config in minorHeading(config) }
            .heading6 { config in minorHeading(config) }
            .paragraph { config in personaParagraph(config) }
            .listItem { config in config.label.markdownMargin(top: .em(ReplyMetrics.itemTop)) }
            .codeBlock { config in
                // A run of pictures (`ReplyImages`, #9474): one, or squares, the viewer on all of the reply's.
                if config.language == ReplyImages.language, let block = ReplyImages.block(config.content) {
                    ReplyPictureRun(block: block).markdownMargin(top: ReplyMetrics.codeTop, bottom: ReplyMetrics.codeBottom)
                } else
                // A card the assistant drew (persona-view, or the older persona-card, #886), drawn with the extensions'
                // components (docs/extensions/extensions.md「Assistant cards: `persona-view` and `persona-card`」); one the app cannot read stays a code block.
                if AssistantCardBlock.handles(config.language), let view = AssistantCardBlock.parse(language: config.language, config.content) {
                    AssistantViewCard(view: view).markdownMargin(top: ReplyMetrics.codeTop, bottom: ReplyMetrics.codeBottom)
                } else if let words = AssistantCardBlock.words(language: config.language, config.content) {
                    // A persona-card of a type this app does not know yet, or one missing what its type needs: its numbers in words, not its JSON.
                    AssistantCardWords(title: words.title, lines: words.lines)
                        .markdownMargin(top: ReplyMetrics.codeTop, bottom: ReplyMetrics.codeBottom)
                } else if let kind = RenderedFence.kind(config.language) {
                    // A formula or a diagram (docs/apple/ios.md「Math and diagrams」); the code block when it cannot be drawn.
                    RenderedBlock(kind: kind, source: config.content.trimmingCharacters(in: .whitespacesAndNewlines)) { plainCodeBlock(config) }
                        .markdownMargin(top: ReplyMetrics.codeTop, bottom: ReplyMetrics.codeBottom)
                } else {
                    ReplyCodeBlock(config: config).markdownMargin(top: ReplyMetrics.codeTop, bottom: ReplyMetrics.codeBottom)
                }
            }
            .blockquote { config in
                ReplyQuote(config: config)
            }
            .table { config in FittedTable(config: config).oneBlockInLift() } // fits the width it gets; scrolls only when it cannot
            .tableCell { config in FittedTableCell(config: config).runFonts().formulaBaselines() }
    }
}

/// A block's words each keep their own font (#2984). The style's font design set on the root (RootView's `fontDesign`)
/// replaces every run's font with the system one of that design, a monospaced or named one included, so inline code was
/// drawn in the body font. Under a block that draws words the design is cleared and given to its runs as their family
/// instead (read from the style: SwiftUI has no public environment value for it), and inline code's monospaced variant
/// holds.
struct RunFonts: ViewModifier {
    func body(content: Content) -> some View {
        content.markdownTextStyle { FontFamily(.system(StyleSpec.current.fontDesign)) }.fontDesign(nil)
    }
}

extension View {
    /// The block's runs keep their fonts under the style's font design (`RunFonts`).
    func runFonts() -> some View { modifier(RunFonts()) }
}

/// Inline code's ink (#9477): `Theme.Reply.codeInk`, a step quieter than the words, where they are in the body's own
/// ink. Words drawn in an ink of their own (a quote, a quieter heading, an agent's quiet words between its steps) keep it
/// for their code too, and so does a written link: code in it is the link's. A copy link (`CodeCopyMarkdown`, what
/// every other code span is in a chat) is no link to the eye: the code's ink, not the link's.
struct InlineCodeInk: TextStyle {
    func _collectAttributes(in attributes: inout AttributeContainer) {
        if let url = attributes.link {
            if CodeCopyURL.parse(url) != nil { attributes.swiftUI.foregroundColor = Theme.Reply.codeInk }
        } else if attributes.swiftUI.foregroundColor == nil {
            attributes.swiftUI.foregroundColor = Theme.Reply.codeInk
        }
    }
}

extension MarkdownUI.Theme {
    /// A fenced code block: monospaced, scrolling sideways, on the code background.
    @MainActor static func plainCodeBlock(_ config: CodeBlockConfiguration) -> some View {
        ScrollView(.horizontal, showsIndicators: false) {
            config.label
                .relativeLineSpacing(.em(ReplyMetrics.codeLineSpacing))
                .markdownTextStyle { FontFamilyVariant(.monospaced); FontSize(.em(Theme.Level.code.size / Theme.Level.body.size)) }
                .padding(Theme.Space.m)
        }
        .clipped() // not past the block into the safe area beside it (`ReplyCodeBlock`, #8212)
        .background(Theme.codeBackground, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
    }

    /// The reply's paragraph (also `personaBilingual`'s, with a block's translation under it). Its words and headings',
    /// cells' and list items' (paragraphs too) are drawn with their inline formulas on the baseline (`formulaBaselines`).
    @MainActor static func personaParagraph(_ config: BlockConfiguration) -> some View {
        // Words a reading surface makes tappable for lookup (#10977, `textLookupSurface`); as they were elsewhere.
        config.label.lookUpWords(config.content).pressableLinks(config.content).runFonts().formulaBaselines().fixedSize(horizontal: false, vertical: true).relativeLineSpacing(.em(ReplyMetrics.lineSpacing))
            .markdownMargin(top: 0, bottom: ReplyMetrics.paragraphBottom)
    }

    @MainActor static func personaHeading1(_ config: BlockConfiguration) -> some View {
        config.label.lookUpWords(config.content).pressableLinks(config.content).runFonts().formulaBaselines().markdownMargin(top: ReplyMetrics.heading1.top, bottom: ReplyMetrics.heading1.bottom)
            .markdownTextStyle { FontWeight(.bold); FontSize(.em(ReplyMetrics.heading1.size)) }
    }

    @MainActor static func personaHeading2(_ config: BlockConfiguration) -> some View {
        config.label.lookUpWords(config.content).pressableLinks(config.content).runFonts().formulaBaselines().markdownMargin(top: ReplyMetrics.heading2.top, bottom: ReplyMetrics.heading2.bottom)
            .markdownTextStyle { FontWeight(.semibold); FontSize(.em(1)) }
    }

    @MainActor static func personaHeading3(_ config: BlockConfiguration) -> some View {
        config.label.lookUpWords(config.content).pressableLinks(config.content).runFonts().formulaBaselines().markdownMargin(top: ReplyMetrics.heading3.top, bottom: ReplyMetrics.heading3.bottom)
            .markdownTextStyle { FontWeight(.semibold); FontSize(.em(1)) }
    }

    /// H4–H6 (#3863): MarkdownUI's own were the bare text, so `#### Notes` read as the next paragraph's first line. A step
    /// below the third level (the secondary level's size), semibold in the quieter ink, more space above than below.
    /// Its label is built as heading1–3's are: a modifier theirs gains (the style's run fonts, say) belongs here too.
    @MainActor static func minorHeading(_ config: BlockConfiguration) -> some View {
        config.label.lookUpWords(config.content).pressableLinks(config.content).runFonts().formulaBaselines().markdownMargin(top: ReplyMetrics.heading4.top, bottom: ReplyMetrics.heading4.bottom)
            .markdownTextStyle {
                FontWeight(.semibold)
                FontSize(.em(ReplyMetrics.heading4.size))
                ForegroundColor(Theme.Reply.secondaryInk)
            }
    }
}

/// The fences drawn as pictures: ```math (also latex, tex, katex) and ```mermaid.
nonisolated enum RenderedFence {
    static func kind(_ language: String?) -> MarkdownRenderer.Kind? {
        switch language?.lowercased() {
        case MathMarkdown.fence, "latex", "tex", "katex": .displayMath
        case "mermaid": .mermaid
        default: nil
        }
    }
}

/// Offers its content at most `max` points of width (the whole `max` when the parent leaves width open), so text wraps
/// there and narrower content keeps its own size.
struct MaxWidthLayout: Layout {
    var max: CGFloat

    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) -> CGSize {
        guard let s = subviews.first else { return .zero }
        return s.sizeThatFits(.init(width: min(proposal.width ?? max, max), height: nil))
    }

    func placeSubviews(in bounds: CGRect, proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) {
        subviews.first?.place(at: bounds.origin, proposal: .init(width: bounds.width, height: bounds.height))
    }
}

/// Trailing-aligns the user bubble within `width - gutterMinWidth` and places an optional status mark in the outer
/// leading gutter aligned to the single-line center or multi-line last line, keeping bubble width and height invariant.
struct UserBubbleGutterLayout: Layout {
    /// The room a bubble leaves on its left at least; a message's pictures leave it too (`MessagePictureBlock`).
    static let gutter: CGFloat = 48
    var gutterMinWidth: CGFloat = UserBubbleGutterLayout.gutter
    var lastLineAnchor: CGFloat = Theme.Space.l + Theme.Space.s

    nonisolated static func layoutFrames(
        containerOrigin: CGPoint = .zero,
        containerWidth: CGFloat,
        bubbleSize: CGSize,
        markSize: CGSize?,
        lastLineAnchor: CGFloat = Theme.Space.l + Theme.Space.s
    ) -> (bubbleFrame: CGRect, markFrame: CGRect?) {
        let bubbleX = containerOrigin.x + max(0, containerWidth - bubbleSize.width)
        let bubbleFrame = CGRect(x: bubbleX, y: containerOrigin.y, width: bubbleSize.width, height: bubbleSize.height)
        guard let markSize else { return (bubbleFrame, nil) }
        let anchorY = containerOrigin.y + max(bubbleSize.height / 2, bubbleSize.height - lastLineAnchor)
        let markX = max(containerOrigin.x, bubbleX - markSize.width)
        let markY = anchorY - markSize.height / 2
        return (bubbleFrame, CGRect(x: markX, y: markY, width: markSize.width, height: markSize.height))
    }

    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) -> CGSize {
        guard let bubble = subviews.first else { return .zero }
        let bubbleProposal = ProposedViewSize(
            width: proposal.width.map { max(0, $0 - gutterMinWidth) },
            height: proposal.height
        )
        let bubbleSize = bubble.sizeThatFits(bubbleProposal)
        let totalWidth = proposal.width ?? (bubbleSize.width + gutterMinWidth)
        return CGSize(width: totalWidth, height: bubbleSize.height)
    }

    func placeSubviews(in bounds: CGRect, proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) {
        guard let bubble = subviews.first else { return }
        let bubbleProposal = ProposedViewSize(
            width: max(0, bounds.width - gutterMinWidth),
            height: bounds.height
        )
        let bubbleSize = bubble.sizeThatFits(bubbleProposal)
        let mark = subviews.count > 1 ? subviews[1] : nil
        let markSize = mark?.sizeThatFits(ProposedViewSize(width: gutterMinWidth, height: nil))
        let frames = Self.layoutFrames(
            containerOrigin: bounds.origin,
            containerWidth: bounds.width,
            bubbleSize: bubbleSize,
            markSize: markSize,
            lastLineAnchor: lastLineAnchor
        )
        bubble.place(
            at: frames.bubbleFrame.origin,
            anchor: .topLeading,
            proposal: ProposedViewSize(bubbleSize)
        )
        if let mark, let markFrame = frames.markFrame {
            mark.place(
                at: markFrame.origin,
                anchor: .topLeading,
                proposal: ProposedViewSize(markFrame.size)
            )
        }
    }
}

extension EnvironmentValues {
    /// Opens a path mentioned in the conversation on the session's machine (set by ChatView).
    @Entry var openFile: FileOpener? = nil
}

/// `\.openFile`, one object for the chat's life (`ChatActions`). Handed down as a closure, SwiftUI reported it changed each
/// time it looked: every message and work step that reads it ran its body again whenever SwiftUI looked at its inputs again,
/// which the chat's list does for its rows as it leaves the window and comes back (three or four times on each switch
/// between the open iPhone Duo's tabs, #10303).
@MainActor final class FileOpener {
    let open: (String) -> Void

    init(_ open: @escaping (String) -> Void) {
        self.open = open
    }

    func callAsFunction(_ path: String) { open(path) }
}

/// `\.loadImage`, one object for the chat's life, as `FileOpener`.
@MainActor final class ImageLoader {
    let load: @Sendable (String) async -> ImagePayload?

    init(_ load: @escaping @Sendable (String) async -> ImagePayload?) {
        self.load = load
    }
}

extension EnvironmentValues {
    /// Every image in the conversation, in order: the viewer pages through all of them (set by ChatView).
    @Entry var chatImages: [ImagePayload] = []
    /// Puts an (edited) image into this chat's composer as an attachment for the next message (set by ChatView).
    @Entry var attachImage: ((UIImage) -> Void)? = nil
    /// Loads an image file on the session's machine (photos sent from the phone are saved there; set by ChatView).
    @Entry var loadImage: ImageLoader? = nil
    /// Fetches the whole text of an item the page cut (`Item.fullSize`), by item id (set by ChatView).
    @Entry var loadFullText: ((String) async throws -> String)? = nil
    /// Opens the full-screen image viewer from the chat page (set by ChatView). A viewer presented by the row it was
    /// tapped in went away with the row: the lazy list drops rows it moves away from, and it moves to every new step
    /// while you are at the newest end (2026-10-31: a screenshot in a working agent's steps closed itself).
    @Entry var viewImages: ((ImageViewing) -> Void)? = nil
    /// The chat page's namespace for the viewer's zoom from its thumbnail.
    @Entry var imageZoom: Namespace.ID? = nil
    /// Which tool calls are open (set by ChatView): like the work lines, kept by the page so a row the lazy list
    /// dropped and made again comes back the way it was.
    @Entry var openTools: OpenTools? = nil
}

/// The viewer to show: the images to page through, where to start, and the thumbnail it zooms from.
struct ImageViewing: Identifiable {
    let id = UUID()
    var images: [ImagePayload]
    var index: Int
    /// The conversation's images (the viewer's 「对话里的图片」), as they were when it opened.
    var conversation: [ImagePayload]
    var source: String
    /// A turn's images it looked at (`ViewedImagesRow`), with their names and files: shown instead of `images`.
    var viewed: [ViewerImage]? = nil
}

/// Tool calls opened or closed by the user, by call id; the rest follow their own default.
@Observable final class OpenTools {
    private var state: [String: Bool] = [:]
    func isOpen(_ id: String) -> Bool? { state[id] }
    func set(_ id: String, _ open: Bool) { state[id] = open }
}

struct UserBubble: View, Equatable {
    @Environment(\.rowMemoScope) private var memoScope
    var item: Item
    /// The extension that opened the conversation with this message (#3758): 「来自 飞书 /agent」 under it. Set by the chat
    /// page on the conversation's first message only.
    var external: AutoConversationSource? = nil
    /// Which extension that was, whose own icon that line draws when it can (#10358).
    var opener: ConversationOpener? = nil
    /// Version switcher state (`‹ 2/2 ›`) for messages replaced by an in-place edit (#18238).
    var branchSwitcher: BranchSwitcherState? = nil
    var onBranchPrev: (() -> Void)? = nil
    var onBranchNext: (() -> Void)? = nil
    /// Where a card reply sits against its card (`CardReplyPlacement`, #24998).
    var cardReplyPlace: CardReplyPlace? = nil
    /// Only the message itself: the chat page re-evaluates its body on every hub push, and without this every row on
    /// screen (and in the lazy list's buffer) ran its body again too (about 45 a push on a long Persona conversation).
    nonisolated static func == (a: Self, b: Self) -> Bool {
        a.item == b.item && a.external == b.external && a.opener == b.opener
            && a.branchSwitcher == b.branchSwitcher && a.cardReplyPlace == b.cardReplyPlace
    }
    @Environment(\.openFile) private var openFile
    @Environment(\.loadImage) private var loadImage
    @Environment(\.chatPin) private var pin

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("UserBubble")
        #endif
        let key = RowMemo.renderKey(memoScope, item)
        let d = RowMemo.user(key) { _ in UserRowText(item.text ?? "") } // once per message
        let parsed = (refs: d.refs, rest: d.text)
        let shown = d.shown
        let images = d.images
        let hasExternalSource = ChannelSource.possible(item.clientMsgID) || external != nil
        let presentation = CardReplyPlacement.presentation(row: d, place: cardReplyPlace, hasExternalSource: hasExternalSource)
        Group {
            switch presentation {
            case .attached(let source):
                VStack(alignment: .leading, spacing: Theme.Space.sm) {
                    CardReplyNote(id: item.id, text: shown, source: source, pathRefs: d.pathRefs, attached: true, cardLineID: nil)
                    if let note = d.side { SideRequestLine(note: note, key: key) }
                    if let branchSwitcher, let onBranchPrev, let onBranchNext {
                        BranchSwitcherPill(state: branchSwitcher, onPrevious: onBranchPrev, onNext: onBranchNext)
                    }
                }
                .frame(maxWidth: .infinity, alignment: .leading)
            case .receipt(let source, let cardLineID):
                VStack(alignment: .trailing, spacing: Theme.Space.sm) {
                    if !parsed.refs.isEmpty { ContextGroup(refs: parsed.refs, key: item.id) }
                    if !images.isEmpty, let loadImage {
                        AttachedImages(paths: images, load: loadImage.load)
                    }
                    if !d.attached.isEmpty { AttachedFileCards(files: d.attached) }
                    if let openFile, !d.chips.isEmpty { FileChips(paths: d.chips, open: openFile.open) }
                    CardReplyNote(id: item.id, text: shown, source: source, pathRefs: d.pathRefs, attached: false, cardLineID: cardLineID)
                    if let note = d.side { SideRequestLine(note: note, key: key) }
                    if let branchSwitcher, let onBranchPrev, let onBranchNext {
                        BranchSwitcherPill(state: branchSwitcher, onPrevious: onBranchPrev, onNext: onBranchNext)
                    }
                }
                .frame(maxWidth: .infinity, alignment: .trailing)
            case .bubble:
                // What the user picked to go with it opens the bubble as quotes; the hub's own context folds above it.
                let quotes = ContextRef.quotes(parsed.refs) ?? []
                VStack(alignment: .trailing, spacing: Theme.Space.sm) {
                    if quotes.isEmpty, !parsed.refs.isEmpty { ContextGroup(refs: parsed.refs, key: item.id) }
                    if !images.isEmpty, let loadImage {
                        AttachedImages(paths: images, load: loadImage.load)
                    }
                    if !d.attached.isEmpty { AttachedFileCards(files: d.attached) }
                    if !shown.isEmpty || !quotes.isEmpty {
                        UserBubbleGutterLayout {
                            let fold = BubbleFoldKey(id: item.id)
                            UserBubbleBody(quotes: quotes, text: d.words, paths: d.pathRefs, comments: d.comments, lead: d.lead, fold: fold)
                                .environment(\.pressesLinks, d.pressesLinks) // #26211
                                .messageLongPress(id: item.id, opens: { fold.openOnPress(scope: memoScope, pin: pin) }) {
                                    UserBubbleBody(quotes: quotes, text: d.words, paths: d.pathRefs, comments: d.comments, lead: d.lead)
                                }
                        }
                    }
                    if let openFile { FileChips(paths: d.chips, open: openFile.open) }
                    // Came in from a channel (WeChat, the Feishu bot…): 「来自 微信」 under it; an extension opened the conversation
                    // with it: 「来自 飞书 /agent」.
                    if ChannelSource.possible(item.clientMsgID) {
                        ChannelSourceLine(clientMsgID: item.clientMsgID)
                    } else if let external {
                        ExternalSourceLine(source: external, opener: opener)
                    }
                    if d.cardSource != nil {
                        Text("From a card").font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(1)
                            .accessibilityIdentifier("assistant-card-source")
                    }
                    if let note = d.side { SideRequestLine(note: note, key: key) }
                    if let branchSwitcher, let onBranchPrev, let onBranchNext {
                        BranchSwitcherPill(state: branchSwitcher, onPrevious: onBranchPrev, onNext: onBranchNext)
                    }
                }
                .frame(maxWidth: .infinity, alignment: .trailing)
            }
        }
        .lookUpFiles(d.asked)
        .messageActionBar(id: item.id, text: shown, isUser: true, date: item.ts, starItem: item)
    }
}

extension UserBubble {
    /// `<attached_images>` (current), and the plain-text notes older builds appended (own last line / old wording).
    nonisolated private static let notePatterns = [#"\s*<attached_images>[\s\S]*?</attached_images>\s*"#,
                                       #"(?:\A|\n)\s*相关图片：[^\n]*\z"#, #"\s*（我从手机发来了图片，请用 Read 查看：[^）]*）\s*\z"#] // i18n-ignore

    /// What was typed: the note the phone appends for attached photos becomes thumbnails above the bubble instead.
    nonisolated private static let displayMemo = TextMemo<String>()
    nonisolated private static let pathsMemo = TextMemo<[String]>()

    nonisolated static func display(_ text: String) -> String { displayMemo(text, computeDisplay) }

    nonisolated private static func computeDisplay(_ text: String) -> String {
        var t = AttachedFile.parse(text).rest // the videos sent with it are cards
        for pattern in notePatterns {
            while let r = t.range(of: pattern, options: .regularExpression) { t.replaceSubrange(r, with: "\n") }
        }
        // Claude's placeholder for an image it attached; the image itself shows as a thumbnail.
        t = t.replacingOccurrences(of: #"\[Image #\d+\]\s*"#, with: "", options: .regularExpression)
        return t.trimmingCharacters(in: .whitespacesAndNewlines)
    }

    /// The photo paths listed in that note.
    nonisolated static func imagePaths(_ text: String) -> [String] { pathsMemo(text, computeImagePaths) }

    nonisolated private static func computeImagePaths(_ text: String) -> [String] {
        for pattern in notePatterns {
            guard let r = text.range(of: pattern, options: .regularExpression) else { continue }
            var note = String(text[r])
            for token in ["<attached_images>", "</attached_images>", "相关图片：", "（我从手机发来了图片，请用 Read 查看：", "）"] { // i18n-ignore
                note = note.replacingOccurrences(of: token, with: "\n")
            }
            return note.components(separatedBy: CharacterSet(charactersIn: "\n、"))
                .map { $0.trimmingCharacters(in: .whitespaces) }
                .filter { $0.hasPrefix("/") || $0.hasPrefix("~") }
        }
        return []
    }
}

/// A message another Claude session sent this one: on the left like the agent's side, in a quiet card that names
/// the sender — it was not typed by you. Its words are Markdown like an answer (agents write Markdown, and the hub
/// turns a teammate's JSON status notes into it); a single line break stays one, as in the message it was.
struct PeerMessage: View {
    var item: Item
    var from: String
    @Environment(\.rowMemoScope) private var memoScope
    @Environment(\.subagentsByCall) private var agents

    var body: some View {
        card
            .padding(.trailing, Theme.Space.xxl)
            .chatPinned(pinKey)
            .messageLongPress(id: item.id) { card }
            .messageActionBar(id: item.id, text: item.text ?? "", isUser: false, date: item.ts, from: from, starItem: item)
    }

    /// The message in its card (also what a long press lifts).
    var card: some View {
        let key = RowMemo.renderKey(memoScope, item)
        let d = RowMemo.assistant(key) { _ in AssistantRowText(item.text ?? "") } // once per message
        return VStack(alignment: .leading, spacing: Theme.Space.sm) {
            Label("From \(from)", systemImage: "arrow.left.arrow.right.circle")
                .font(Theme.Font.labelStrong)
                .foregroundStyle(.secondary)
                .lineLimit(1)
            if Self.isHandback(from: from, agents: agents.values) {
                // A subagent's report that came as a message: one line until opened, as in its card.
                FoldedReport(id: pinKey, text: item.text ?? "", font: Theme.Font.secondary) { words(d, key: key) }
            } else {
                // A long one: its first lines until opened, as many as an exchange shows (#2010).
                LineFold(lines: ChatLayoutSettings.defaultLines, id: pinKey) { words(d, key: key) }
            }
        }
        .padding(Theme.Space.m)
        .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
        .overlay(RoundedRectangle(cornerRadius: Theme.Radius.card, style: .continuous).stroke(Color.primary.opacity(0.08), lineWidth: 0.5))
    }

    private var pinKey: String { "peer-" + item.id }

    private func words(_ d: AssistantRowText, key: String) -> some View {
        Markdown(d.markdown)
            .markdownSoftBreakMode(.lineBreak)
            .markdownTheme(.persona)
            .readingContent()
            .environment(\.replyKey, key) // its quotes' folds, the lifted copy's too
            .selectableInLift(item.text ?? "", as: .reply(quiet: false)) // #603
            .frame(maxWidth: .infinity, alignment: .leading)
    }
}

private struct SendingClockTaskKey: Equatable {
    let id: UUID
    let active: Bool
}

/// A message just sent from this phone, before the transcript has it: drawn like a sent bubble right away, with a
/// quiet delayed clock while sending (hidden once the hub accepts the message), the clock and "Sends when connected"
/// immediately while waiting for the network (Outbox.swift), and a red "Resend" immediately when it failed. A long
/// press gives an action bar like a sent message's, with Copy, Select Text and Share (#6427): one that never went out
/// can be copied rather than typed again. One only on this phone (failed or waiting) ends the bar in Delete / Don't
/// Send, as its mark's menu does (#4626).
struct PendingBubble: View {
    static let sendMarkDelayMS = 500

    nonisolated static func shouldShowSendingClock(
        state: PendingMessage.State,
        sendPhase: ChatSendFeedback.Phase?,
        elapsedMS: Int
    ) -> Bool {
        state == .sending && sendPhase != .processing && elapsedMS >= sendMarkDelayMS
    }

    nonisolated static func scopedSendPhase(
        for messageID: UUID,
        feedbackID: UUID?,
        phase: ChatSendFeedback.Phase?
    ) -> ChatSendFeedback.Phase? {
        feedbackID == messageID ? phase : nil
    }

    var msg: PendingMessage
    var sendPhase: ChatSendFeedback.Phase? = nil
    /// Standalone first-message views animate insertion; rows inside the flipped chat `LazyVStack` omit row-level
    /// insertion transitions so SwiftUI does not destabilize adjacent lazy row layout during scrolling.
    var animatesTransition = true
    var retry: () -> Void
    var discard: () -> Void
    /// A failed one's Resend can go now: a new conversation's first message waits while another start holds the page
    /// (`AssistantStarts`, #31254), and its Resend shows so.
    var canRetry = true
    @State private var showSendingClock = false
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @Environment(\.viewImages) private var viewImages
    @Environment(\.chatImages) private var chatImages
    @Environment(\.rowMemoScope) private var memoScope
    @Environment(\.chatPin) private var pin

    var body: some View {
        let cardSource = AssistantActionSource.parse(msg.text)
        let parsed = ContextRef.parse(cardSource?.text ?? msg.text)
        let shown = AttachedFile.parse(parsed.rest).rest
        let quotes = ContextRef.quotes(parsed.refs) ?? []
        let shouldRevealClock = msg.state == .sending && sendPhase != .processing
        VStack(alignment: .trailing, spacing: Theme.Space.sm) {
            if quotes.isEmpty, !parsed.refs.isEmpty { ContextGroup(refs: parsed.refs, key: "pending-" + msg.id.uuidString) }
            let files = AttachedFile.parse(cardSource?.text ?? msg.text).files
            if !files.isEmpty { AttachedFileCards(files: files) }
            if !msg.images.isEmpty {
                // The same block and viewer as the pictures the transcript has (`SentPhotos`), while it is being sent.
                MessagePictureBlock(shapes: msg.images.map(\.aspect)) { slot in
                    let p = msg.images[slot.index]
                    Button {
                        viewImages?(ImageViewing(images: msg.images, index: slot.index, conversation: chatImages, source: p.identity))
                    } label: {
                        MessagePictureFace { ChatThumbnail(payload: p, side: slot.pixels) }
                    }
                    .buttonStyle(.plain)
                    .disabled(viewImages == nil)
                    .accessibilityLabel(slot.label(Text("Image \(slot.index + 1), tap to view full size")))
                }
            }
            UserBubbleGutterLayout {
                let split = MessageComments.inBubble(shown)
                let fold = BubbleFoldKey(id: "pending-" + msg.id.uuidString) // folded as a sent bubble is (#5676)
                UserBubbleBody(quotes: quotes, text: split?.rest ?? shown, comments: split?.comments ?? [], lead: split?.quote,
                               fold: fold)
                    .opacity(msg.state == .failed || msg.state == .waiting ? 0.6 : 1)
                    .messageLongPress(id: msg.id.uuidString, opens: { fold.openOnPress(scope: memoScope, pin: pin) }) {
                        UserBubbleBody(quotes: quotes, text: split?.rest ?? shown, comments: split?.comments ?? [], lead: split?.quote)
                    }
                switch msg.state {
                case .sending:
                    if shouldRevealClock && showSendingClock {
                        ThemedIcon(Theme.Icon.time)
                            .font(Theme.Font.label)
                            .foregroundStyle(.tertiary)
                            .padding(.trailing, Theme.Space.s)
                            .transition(.opacity)
                            .accessibilityHidden(true)
                    }
                case .sent:
                    EmptyView()
                case .waiting:
                    Menu {
                        Button(action: retry) { Label("Retry Now [Message Views f40f4f]", systemImage: Theme.Icon.retry) }
                        Button(role: .destructive, action: discard) { Label("Don't Send", systemImage: Theme.Icon.delete) }
                    } label: {
                        ThemedIcon(Theme.Icon.time).font(Theme.Font.caption).foregroundStyle(.secondary)
                            .scaledFrame(width: Theme.Size.icon, height: Theme.Size.icon)
                            .padding(.trailing, Theme.Space.s)
                            .frame(minWidth: Theme.Size.tapTarget, minHeight: Theme.Size.tapTarget, alignment: .trailing)
                            .contentShape(.rect)
                    }
                    .accessibilityLabel("Waiting for network, will send once connected")
                case .failed:
                    Menu {
                        Button(action: retry) { Label("Resend", systemImage: Theme.Icon.retry) }
                            .disabled(!canRetry)
                        Button(role: .destructive, action: discard) { Label("Delete", systemImage: Theme.Icon.delete) }
                    } label: {
                        ThemedIcon(Theme.Icon.errorFilled).font(Theme.Font.body).foregroundStyle(Theme.danger)
                            .padding(.trailing, Theme.Space.s)
                            .frame(minWidth: Theme.Size.tapTarget, minHeight: Theme.Size.tapTarget, alignment: .trailing)
                            .contentShape(.rect)
                    }
                    .accessibilityLabel("Failed to send. Resend or delete.")
                    // The menu's items as actions too: VoiceOver's Actions rotor, and the Runtime CLI (`activate`
                    // `action:`), which cannot touch a menu's items.
                    .accessibilityAction(named: Text("Resend")) { if canRetry { retry() } }
                    .accessibilityAction(named: Text("Delete"), discard)
                }
            }
            if msg.state == .waiting {
                Text("Sends when connected").font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(1)
                    .transition(.opacity)
            } else if msg.state == .failed, msg.editGroupID != nil {
                HStack(spacing: Theme.Space.s) {
                    if let failure = msg.failure, !failure.isEmpty {
                        Text(failure)
                            .font(Theme.Font.label)
                            .foregroundStyle(Theme.danger)
                            .lineLimit(2)
                    }
                    Button(action: retry) {
                        Label("Retry send [Rewind Edit]", systemImage: Theme.Icon.retry)
                            .font(Theme.Font.labelStrong)
                            .lineLimit(1)
                            .minimumScaleFactor(0.8)
                    }
                    .themedButton()
                    .accessibilityIdentifier("chat.editRetrySend")
                }
            }
            if cardSource != nil {
                Text("From a card").font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(1)
                    .accessibilityIdentifier("assistant-card-source")
            }
        }
        .frame(maxWidth: .infinity, alignment: .trailing)
        // The bar's last item on one only on this phone (#4626): what its mark's menu says, doing the same.
        .messageActionBar(id: msg.id.uuidString, text: shown, isUser: true, date: msg.createdAt, pending: true,
                          delete: .of(msg, run: discard))
        .transition(animatesTransition ? .move(edge: .bottom).combined(with: .opacity) : .identity)
        .task(id: SendingClockTaskKey(id: msg.id, active: shouldRevealClock)) {
            showSendingClock = false
            guard shouldRevealClock else { return }
            try? await Task.sleep(for: .milliseconds(Self.sendMarkDelayMS))
            guard !Task.isCancelled else { return }
            withAnimation(reduceMotion ? nil : Theme.Motion.reveal) {
                showSendingClock = true
            }
        }
    }
}

/// One of your messages the assistant keeps after it could not go in (`Session.undelivered`, #10194): your bubble as a
/// failed one looks (`PendingBubble`), with a line under it. Waiting: why, and that it goes by itself; its mark's menu
/// offers Delete. When blocked only by running background tasks (#25101), it shows the running tasks and offers the
/// explicit owner action to stop them and send. Given up: why, with Retry and Delete. Shown on every device, from the chat's row.
struct UndeliveredBubble: View {
    var message: UndeliveredMessage
    var canManage: Bool
    var retryDisabled = false
    var stoppingBackground = false
    /// Rows inside the flipped chat `LazyVStack` omit row-level transitions so SwiftUI does not destabilize adjacent
    /// lazy row layout during scrolling.
    var animatesTransition = true
    var retry: () -> Void
    var discard: () -> Void
    var stopBackgroundAndSend: (() -> Void)? = nil
    @State private var confirmingDelete = false
    @Environment(\.rowMemoScope) private var memoScope
    @Environment(\.chatPin) private var pin

    private func requestDelete() {
        if message.heldForComputer { confirmingDelete = true } else { discard() }
    }

    var body: some View {
        let cardSource = AssistantActionSource.parse(message.text)
        let parsed = ContextRef.parse(cardSource?.text ?? message.text)
        let shown = AttachedFile.parse(parsed.rest).rest
        let quotes = ContextRef.quotes(parsed.refs) ?? []
        let heldStatus = message.heldStatus
        let reason = message.error ?? String(localized: "The assistant could not start")
        let backgroundBlocked = message.isBackgroundBlocked
        let canStopBackground = backgroundBlocked && canManage && stopBackgroundAndSend != nil
        VStack(alignment: .trailing, spacing: Theme.Space.sm) {
            if quotes.isEmpty, !parsed.refs.isEmpty { ContextGroup(refs: parsed.refs, key: "undelivered-" + message.id) }
            let files = AttachedFile.parse(cardSource?.text ?? message.text).files
            if !files.isEmpty { AttachedFileCards(files: files) }
            UserBubbleGutterLayout {
                let split = MessageComments.inBubble(shown)
                let fold = BubbleFoldKey(id: "undelivered-" + message.id)
                UserBubbleBody(quotes: quotes, text: split?.rest ?? shown, comments: split?.comments ?? [], lead: split?.quote,
                               fold: fold)
                    .opacity(0.6)
                    .messageLongPress(id: "undelivered-" + message.id, opens: { fold.openOnPress(scope: memoScope, pin: pin) }) {
                        UserBubbleBody(quotes: quotes, text: split?.rest ?? shown, comments: split?.comments ?? [], lead: split?.quote)
                    }
                Menu {
                    if canStopBackground {
                        Button(action: { stopBackgroundAndSend?() }) {
                            Label("Stop background tasks and send", systemImage: Theme.Icon.interrupt)
                        }
                        .disabled(stoppingBackground)
                    }
                    if message.canRetry {
                        Button(action: retry) { Label("Retry", systemImage: Theme.Icon.retry) }
                            .disabled(retryDisabled)
                    }
                    Button(role: .destructive, action: requestDelete) { Label("Delete", systemImage: Theme.Icon.delete) }
                } label: {
                    Group {
                        if message.gaveUp {
                            ThemedIcon(Theme.Icon.errorFilled).font(Theme.Font.body).foregroundStyle(Theme.danger)
                        } else if backgroundBlocked {
                            ThemedIcon(Theme.Icon.time).font(Theme.Font.caption).foregroundStyle(Theme.cautionText)
                                .scaledFrame(width: Theme.Size.icon, height: Theme.Size.icon)
                        } else if message.isQueued {
                            ThemedIcon(Theme.Icon.time).font(Theme.Font.caption).foregroundStyle(.secondary)
                                .scaledFrame(width: Theme.Size.icon, height: Theme.Size.icon)
                        } else {
                            ThemedIcon(Theme.Icon.time).font(Theme.Font.caption).foregroundStyle(Theme.cautionText)
                                .scaledFrame(width: Theme.Size.icon, height: Theme.Size.icon)
                        }
                    }
                    .padding(.trailing, Theme.Space.s)
                    .frame(minWidth: Theme.Size.tapTarget, minHeight: Theme.Size.tapTarget, alignment: .trailing)
                    .contentShape(.rect)
                }
                .disabled(!canManage)
                .accessibilityLabel(heldStatus != nil || message.deleteOnly == true ? Text(verbatim: heldStatus ?? reason) :
                    backgroundBlocked ? Text(verbatim: message.backgroundBlockerLine()) :
                    message.isQueued ? Text(verbatim: message.error?.isEmpty == false ? message.error! : String(localized: "Queued — will send when the current work finishes")) :
                    message.gaveUp ? Text("Not delivered. Retry or delete.") : Text("Not delivered yet. It will be sent automatically."))
                // The menu's items as actions too (VoiceOver's Actions rotor, the Runtime CLI), as on PendingBubble.
                .accessibilityActions {
                    if canManage {
                        if canStopBackground && !stoppingBackground {
                            Button("Stop background tasks and send") { stopBackgroundAndSend?() }
                        }
                        if message.canRetry && !retryDisabled { Button("Retry", action: retry) }
                        Button("Delete", action: requestDelete)
                    }
                }
            }
            Group {
                if let heldStatus {
                    Text(verbatim: heldStatus).foregroundStyle(message.gaveUp ? Theme.danger : Theme.cautionText)
                } else if message.deleteOnly == true {
                    Text(verbatim: reason).foregroundStyle(Theme.danger)
                } else if backgroundBlocked {
                    UndeliveredBackgroundStatus(message: message)
                } else if message.isQueued {
                    Text(verbatim: message.error?.isEmpty == false ? message.error! : String(localized: "Queued — will send when the current work finishes"))
                        .foregroundStyle(.secondary)
                } else if message.gaveUp {
                    Text("Not delivered: \(reason)").foregroundStyle(Theme.danger)
                } else {
                    Text("Not delivered: \(reason). It will be sent automatically.").foregroundStyle(Theme.cautionText)
                }
            }
            .font(Theme.Font.label)
            .multilineTextAlignment(.trailing)
            if canStopBackground {
                Button {
                    Haptics.tap()
                    stopBackgroundAndSend?()
                } label: {
                    HStack(spacing: Theme.Space.xs) {
                        if stoppingBackground {
                            ProgressView().controlSize(.mini)
                        } else {
                            ThemedIcon(Theme.Icon.interrupt)
                                .font(Theme.Font.captionStrong)
                        }
                        Text("Stop background tasks and send")
                            .font(Theme.Font.captionStrong)
                            .lineLimit(1)
                            .minimumScaleFactor(0.85)
                    }
                    .tapTargetHeight()
                }
                .themedButton()
                .disabled(stoppingBackground)
                .accessibilityIdentifier("chat.undelivered.stop-background.\(message.id)")
            }
            if let n = message.images, n > 0 {
                Text("Pictures: \(n)").font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(1)
            }
            if cardSource != nil {
                Text("From a card").font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(1)
                    .accessibilityIdentifier("assistant-card-source")
            }
        }
        .frame(maxWidth: .infinity, alignment: .trailing)
        // Copy, and Delete, from the long-press bar as on a message only on this phone (#6427).
        .messageActionBar(id: "undelivered-" + message.id, text: shown, isUser: true, date: message.at, pending: true,
                          delete: canManage ? MessageBarDelete(title: String(localized: "Delete"), run: requestDelete) : nil)
        .accessibleConfirmationDialog("Delete this held message?", isPresented: $confirmingDelete, titleVisibility: .visible, hasCancel: true) {
            Button("Delete", role: .destructive, action: discard)
            Button("Cancel", role: .cancel) {}
        }
        .transition(animatesTransition ? .opacity : .identity)
    }
}

/// Live-updating caution status text under a queued bubble blocked by running background tasks (#25101).
private struct UndeliveredBackgroundStatus: View {
    var message: UndeliveredMessage

    var body: some View {
        if message.hasBlockingTaskStartTimes {
            VisibleTimelineView(interval: 60) { now in
                Text(verbatim: message.backgroundBlockerLine(now: now))
                    .foregroundStyle(Theme.cautionText)
                    .fixedSize(horizontal: false, vertical: true)
            }
        } else {
            Text(verbatim: message.backgroundBlockerLine())
                .foregroundStyle(Theme.cautionText)
                .fixedSize(horizontal: false, vertical: true)
        }
    }
}

/// Composer banner shown when a queued assistant message is waiting on running background tasks (#25101).
/// Reads only `model.session(key)` unless a background-blocked kept message is present (P5).
struct BackgroundTasksBlockerBanner: View {
    @Environment(AppModel.self) private var model
    let key: SessionKey

    private var blockedMessage: UndeliveredMessage? {
        guard let list = model.session(key)?.undelivered, list.contains(where: \.isBackgroundBlocked) else { return nil }
        let chat = model.existingChat(key)
        let landed: [String] = chat?.items.compactMap(\.clientMsgID) ?? []
        let pendingIDs: [String] = (chat?.pending ?? []).map(\.id.uuidString)
        let arrivingIDs: [String] = (chat?.arriving ?? []).map(\.id.uuidString)
        let shown = UndeliveredMessage.shown(list, landed: landed, drawn: pendingIDs + arrivingIDs)
        return UndeliveredMessage.backgroundBlockedMessage(in: shown)
    }

    var body: some View {
        if let blocked = blockedMessage {
            BackgroundTasksBlockerCard(
                message: blocked,
                stopping: model.isStoppingBackgroundUndelivered(key),
                refusal: model.stopBackgroundUndeliveredError(key)
            ) {
                Task { await model.stopBackgroundTasksAndSend(key, blocked.id) }
            }
            .transition(.move(edge: .bottom).combined(with: .opacity))
        }
    }
}

/// Presentation card for a background-task-blocked queued message above the composer (#25101).
struct BackgroundTasksBlockerCard: View {
    var message: UndeliveredMessage
    var stopping: Bool = false
    var refusal: String? = nil
    var onStopAndSend: () -> Void

    var body: some View {
        if message.hasBlockingTaskStartTimes {
            VisibleTimelineView(interval: 60) { now in
                card(now: now)
            }
        } else {
            card(now: .now)
        }
    }

    private func card(now: Date) -> some View {
        let items = message.backgroundTaskDisplayItems(now: now)
        return VStack(alignment: .leading, spacing: Theme.Space.s) {
            HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                ThemedIcon(Theme.Icon.backgroundTask)
                    .font(Theme.Font.captionStrong)
                    .foregroundStyle(Theme.cautionText)
                    .accessibilityHidden(true)
                Text(verbatim: message.backgroundBlockerHeadline())
                    .font(Theme.Font.captionStrong)
                    .foregroundStyle(Theme.cautionText)
                    .fixedSize(horizontal: false, vertical: true)
                Spacer(minLength: 0)
            }
            if !items.rows.isEmpty {
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    ForEach(Array(items.rows.enumerated()), id: \.offset) { _, row in
                        HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                            Text(verbatim: row.title)
                                .font(Theme.Font.caption)
                                .foregroundStyle(.primary)
                                .lineLimit(2)
                                .fixedSize(horizontal: false, vertical: true)
                            Spacer(minLength: Theme.Space.s)
                            if let running = row.runningText {
                                Text(verbatim: running)
                                    .font(Theme.Font.label.monospacedDigit())
                                    .foregroundStyle(.secondary)
                                    .lineLimit(1)
                                    .fixedSize()
                            }
                        }
                    }
                    if items.overflowCount > 0 {
                        Text(verbatim: UndeliveredMessage.backgroundTasksOverflowText(items.overflowCount))
                            .font(Theme.Font.label)
                            .foregroundStyle(.secondary)
                    }
                }
            }
            if let footer = message.backgroundBlockerFooter() {
                Text(verbatim: footer)
                    .font(Theme.Font.label)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
            if let refusal, !refusal.isEmpty {
                Text(verbatim: refusal)
                    .font(Theme.Font.caption)
                    .foregroundStyle(Theme.danger)
                    .fixedSize(horizontal: false, vertical: true)
                    .accessibilityIdentifier("chat.delivery.background-tasks.error")
            }
            Button {
                Haptics.tap()
                onStopAndSend()
            } label: {
                HStack(spacing: Theme.Space.xs) {
                    if stopping {
                        ProgressView().controlSize(.mini)
                    } else {
                        ThemedIcon(Theme.Icon.interrupt)
                            .font(Theme.Font.captionStrong)
                    }
                    Text("Stop background tasks and send")
                        .font(Theme.Font.captionStrong)
                        .lineLimit(1)
                        .minimumScaleFactor(0.85)
                }
                .tapTargetHeight()
            }
            .themedButton()
            .disabled(stopping)
            .accessibilityIdentifier("chat.delivery.stop-background.\(message.id)")
        }
        .padding(.horizontal, Theme.Space.m)
        .padding(.vertical, Theme.Space.s)
        .frame(maxWidth: .infinity, alignment: .leading)
        .surface(tint: Theme.softTint(Theme.caution), in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("chat.delivery.background-tasks")
    }
}

/// Photos that came with one of your messages (from the transcript): one block on your side (`MessagePictureBlock`,
/// #23286); a tap on one opens the viewer on it, with all of them.
struct SentPhotos: View {
    @Environment(\.chatImages) private var chatImages
    @Environment(\.attachImage) private var attachImage
    @Environment(\.viewImages) private var viewImages
    var images: [ImagePayload]
    @State private var viewer: Int?

    var body: some View {
        MessagePictureBlock(shapes: images.map(\.aspect)) { slot in
            let p = images[slot.index]
            // A photo that did not load: the tap asks the hub again instead of opening an empty viewer (#559).
            let again = ImageRetries.shared.canRetry(p)
            Button {
                if ImageRetries.shared.retry(p) { return }
                if let viewImages {
                    viewImages(ImageViewing(images: images, index: slot.index, conversation: chatImages, source: p.identity))
                } else { viewer = slot.index }
            } label: {
                MessagePictureFace { ChatThumbnail(payload: p, side: slot.pixels) }
            }
            .buttonStyle(.plain)
            .accessibilityLabel(again ? Text("Image didn't load. Tap to retry") : slot.label(Text("Image \(slot.index + 1), tap to view full size")))
            .accessibilityIdentifier("sent-photo-\(slot.index)")
        }
        .fullScreenCover(isPresented: Binding(get: { viewer != nil }, set: { if !$0 { viewer = nil } })) {
            if let i = viewer { ImageViewer(images: images, index: min(i, images.count - 1), conversation: chatImages, attach: attachImage) }
        }
    }
}

/// Photos sent with a message (its `<attached_images>` paths): one block above the text (`MessagePictureBlock`; their
/// shapes are not known here, so one alone is a square); tap one to view them full screen.
struct AttachedImages: View {
    @Environment(\.chatImages) private var chatImages
    @Environment(\.attachImage) private var attachImage
    @Environment(\.viewImages) private var viewImages
    var paths: [String]
    var load: @Sendable (String) async -> ImagePayload?
    @State private var loaded: [String: ImagePayload] = [:]
    @State private var viewer: Int?

    var body: some View {
        MessagePictureBlock(shapes: [CGFloat?](repeating: nil, count: paths.count)) { slot in
            Button { open(slot.index) } label: { thumb(paths[slot.index], pixels: slot.pixels) }
                .buttonStyle(.plain)
                .accessibilityLabel(slot.label(Text("Image \(slot.index + 1) [Composer Parts 0d2e3a]")))
        }
        .task(id: paths) {
            // Cache hits show immediately; each miss is an independent request.
            var missing: [String] = []
            for path in paths where loaded[path] == nil {
                if let cached = AttachedImageCache.get(path) {
                    loaded[path] = cached
                } else if !missing.contains(path) {
                    missing.append(path) // one request per path
                }
            }
            await withTaskGroup(of: (String, ImagePayload?).self) { group in
                for path in missing {
                    group.addTask { (path, await load(path)) }
                }
                for await (path, payload) in group {
                    if let payload { // nil stays a spinner
                        AttachedImageCache.put(path, payload)
                        loaded[path] = payload
                    }
                }
            }
        }
        .fullScreenCover(isPresented: Binding(get: { viewer != nil }, set: { if !$0 { viewer = nil } })) {
            let images = paths.compactMap { loaded[$0] }
            if let i = viewer, !images.isEmpty { ImageViewer(images: images, index: min(i, images.count - 1), conversation: chatImages, attach: attachImage) }
        }
    }

    private func open(_ i: Int) {
        guard loaded[paths[i]] != nil else { return }
        guard let viewImages else { return viewer = i }
        let images = paths.compactMap { loaded[$0] }
        let at = paths.prefix(i).filter { loaded[$0] != nil }.count
        viewImages(ImageViewing(images: images, index: at, conversation: chatImages, source: paths[i]))
    }

    private func thumb(_ path: String, pixels: CGFloat) -> some View {
        MessagePictureFace { // the tile sets the size; the photo fills and is cropped to it
            if let p = loaded[path] {
                ChatThumbnail(payload: p, side: pixels)
            } else {
                ProgressView().controlSize(.small)
            }
        }
    }
}

/// Decoded thumbnails survive scrolling a lazy list (rows are rebuilt when they come back on screen).
enum AttachedImageCache {
    private static var payloads: [String: ImagePayload] = [:]

    static func get(_ path: String) -> ImagePayload? { payloads[path] }
    static func put(_ path: String, _ p: ImagePayload) { payloads[path] = p }
}

struct AssistantText: View, Equatable {
    var item: Item
    /// The words between an agent's steps (Liquid Glass's work timeline): smaller and gray, part of the process.
    var quiet = false
    /// Like `UserBubble`: a hub push re-evaluating the page does not re-run every answer's body (Markdown is the
    /// heaviest row there is).
    nonisolated static func == (a: Self, b: Self) -> Bool { a.item == b.item && a.quiet == b.quiet }
    @Environment(\.openFile) private var openFile
    @Environment(\.rowMemoScope) private var memoScope
    /// The new conversation layout (#1666, `ChatLayout`): Persona's answer in its pale gray box.
    @Environment(\.chatLayout) private var layout
    @Environment(\.assistantCardConversation) private var cardConversation

    /// In the new layout's box (not the words between an agent's steps).
    private var boxed: Bool { layout.on && !quiet }
    /// Keep inline `persona-view` cards directly on the chat canvas instead of nesting them inside the prose box.
    private var splitsCardsOutOfBox: Bool {
        boxed && cardConversation != nil && !AssistantViewBlocks.parse(item.text ?? "").isEmpty
    }

    /// The answer's words, in their box when there is one (also what a long press lifts).
    private func answer(_ d: AssistantRowText, key: String) -> some View {
        let translation = ReplyTranslations.shared.row(key)
        let splitBox = splitsCardsOutOfBox && translation.shown(for: item.text ?? "") == nil
        // Its translation in its place, or under its blocks, while one shows (#20662).
        return ReplyTranslationSwitch(row: translation, text: item.text ?? "") { entry in
            ReplyTranslationWords(entry: entry, itemID: item.id, memoKey: key)
        } original: {
            AssistantRichMarkdown(text: item.text ?? "", itemID: item.id, memo: d, memoKey: key, boxed: splitBox)
        }
            // Inside the theme (applied first), or the theme's text style wins (docs/lessons/ios.md).
            .modifier(QuietMarkdown(on: quiet))
            .markdownTheme(.persona)
            .readingContent()
            .environment(\.replyKey, key) // its quotes' folds, the lifted copy's too
            .selectableInLift(item.text ?? "", as: .reply(quiet: quiet), translation: translation) // #603; what shows, #21598
            .frame(maxWidth: .infinity, alignment: .leading)
            .chatBoxed(Theme.ChatBox.persona, on: boxed && !splitBox)
    }

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("AssistantText")
        #endif
        let key = RowMemo.renderKey(memoScope, item)
        let d = RowMemo.assistant(key) { _ in AssistantRowText(item.text ?? "") } // once per message
        VStack(alignment: .leading, spacing: Theme.Space.sm) {
            answer(d, key: key)
                .environment(\.pressesLinks, d.pressesLinks) // a long press on a link shows its address (#26211)
                .environment(\.drawsFormulas, d.drawsFormulas) // formulas on the baseline (#36057)
                .task(id: key) { await Self.preloadLinks(item) }
                .contentShape(.rect)
                // A boxed answer is lifted in its own box, a bare one on a card.
                .messageLongPress(id: item.id, card: !boxed) { answer(d, key: key) }
            if let openFile {
                // Pictures as thumbnails, documents as cards with their first page (#1543), the rest as chips; the files
                // other than pictures folded past one (#25541).
                ReplyFileRows(chips: d.chips, documents: d.files.filter(DocumentCards.isDocument), open: openFile.open)
            }
            PortChips(text: item.text ?? "")
        }
        // A single line break is one, as in the terminal and Claude's web chat (#2088): not a space.
        .markdownSoftBreakMode(.lineBreak)
        .lookUpFiles(d.asked)
        .messageActionBar(id: item.id, text: item.text ?? "", isUser: false, date: item.ts, starItem: item)
    }

    /// Links in a fresh answer open instantly: their pages load in the background. Only for recent answers — every
    /// old one scrolling past used to create web views on the main thread, and those were the long freezes.
    static func preloadLinks(_ item: Item) async {
        guard let ts = item.ts, Date.now.timeIntervalSince(ts) < 15 * 60, let text = item.text else { return }
        // Not a machine's localhost (it is opened through the hub, docs/operations/ports.md).
        let links = await Task.detached(priority: .utility) { WebLinks.find(in: text).filter { PortLinks.link($0) == nil } }.value
        if !links.isEmpty, !Task.isCancelled { WebViewPool.shared.preload(links) }
    }
}

/// Smaller, gray Markdown text (an agent's words between its steps).
private struct QuietMarkdown: ViewModifier {
    var on: Bool
    func body(content: Content) -> some View {
        if on {
            content.markdownTextStyle { FontSize(.em(0.88)); ForegroundColor(.secondary) }
        } else {
            content
        }
    }
}


struct CopyButton: View {
    var text: String
    var asMarkdown = false
    var body: some View {
        Button {
            if asMarkdown {
                RichClipboard.copyMarkdown(text)
            } else {
                UIPasteboard.general.string = text
            }
            Haptics.success()
        } label: { Label("Copy [Readiness Views d37380]", systemImage: Theme.Icon.copy) }
        ShareLink(item: text) { Label("Share", systemImage: Theme.Icon.share) }
    }
}

/// A thought. In a work card (`compact`) it is a row like the tools' around it — "✦ Thinking [its first line]", open the
/// whole text under a guide rule (the reference's Thinking row); elsewhere BeautifulUI's thinking trace.
struct ThinkingRow: View {
    var item: Item
    var compact = false
    @State private var open = false
    @Environment(\.chatPin) private var pin

    private var pinKey: String { "think-" + item.id }
    @State private var unfold = Unfolding()

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("ThinkingRow")
        #endif
        if !AppStyle.current.usesBeautifulUI { plain } else if compact { chipRow } else { trace }
    }

    /// Persona' own: the memory mark, the first line, a chevron; opened, the text beside a rule.
    private var plain: some View {
        VStack(alignment: .leading, spacing: Theme.Space.sm) {
            Button {
                toggleInPlace(pin, pinKey, animation: Theme.Motion.standard, unfold: $unfold, closing: open) { open.toggle() }
            } label: {
                HStack(spacing: Theme.Space.sm) {
                    ThemedIcon(Theme.Icon.memory).font(Theme.Font.label)
                    Text(open ? String(localized: "Thinking [Message Views a62acb]") : ToolPresentation.firstLine(item.text ?? ""))
                        .font(Theme.Font.label)
                        .lineLimit(1)
                    Spacer(minLength: 0)
                    DisclosureChevron(open: open).font(Theme.Font.label)
                }
                .foregroundStyle(.secondary)
                .padding(.horizontal, compact ? 10 : 0)
                .padding(.vertical, compact ? 4 : 2)
                .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .chatPinned(pinKey)
            if open {
                Text(item.text ?? "")
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .textSelection(.enabled)
                    .padding(.leading, Theme.Space.m)
                    .overlay(alignment: .leading) { Rectangle().fill(Color.secondary.opacity(0.3)).frame(width: Theme.Size.rule) }
                    .padding(.horizontal, compact ? 10 : 0)
                    .unfolding(unfold)
            }
        }
    }

    private var chipRow: some View {
        let text = item.text ?? ""
        return VStack(alignment: .leading, spacing: 0) {
            ToolChipRow(BeautifulUI.ToolCall(id: item.id, .think, label: String(localized: "Thinking [Message Views 8cf010]"), chip: ToolPresentation.firstLine(text), monospacedChip: false),
                        isOpen: open) {
                Haptics.tap()
                toggleInPlace(pin, pinKey, animation: Theme.Motion.state, unfold: $unfold, closing: open) { open.toggle() }
            }
            .padding(ToolCallRow.chipInsets(grouped: true))
            .chatPinned(pinKey)
            if open {
                Text(text)
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .textSelection(.enabled)
                    .padding(.leading, Theme.Space.m)
                    .overlay(alignment: .leading) { Rectangle().fill(Theme.cardStroke).frame(width: Theme.Size.line) }
                    .padding(.horizontal, WorkCardSlice.inset)
                    .padding(.bottom, Theme.Space.m)
                    .unfolding(unfold)
                    .transition(.opacity)
            }
        }
    }

    private var trace: some View {
        let text = item.text ?? ""
        return ThinkingState(
            .reasoning,
            isWorking: false,
            doneTitle: open ? String(localized: "Thinking [Message Views a62acb]") : ToolPresentation.firstLine(text),
            rows: [BeautifulUI.ThinkingRow(id: item.id, text)],
            isExpanded: Binding(get: { open }, set: { v in toggleInPlace(pin, pinKey, animation: Theme.Motion.standard, closing: !v) { open = v } }),
            maxWidth: .infinity
        )
        .chatPinned(pinKey) // the trace's header is its top
        .textSelection(.enabled)
    }
}

/// Where Claude Code compacted the context (`Item.compact`): a hairline across the chat, 「以上内容已压缩」 in the middle with
/// where it came from (Manual / Auto / While idle) and the size before it, when known, as the web and Android write it (#1762).
/// A tap shows the notes that came with it and when.
/// The words of a permission mode change line (#10297, `ModeChangeLine`): who changed which mode to which, the modes in
/// quotes, and what became of a restart into one, with why where the node said (its codes; rows from before them hold
/// English words, left out). The web's `modeChangeLabel` says the same.
nonisolated enum ModeChangeWords {
    /// A mode's name as the session's own menu calls it.
    static func mode(_ id: String?, session: Session?) -> String {
        guard let id, !id.isEmpty else { return "" }
        if session?.listedModes?.contains(id) == true { return SessionModes.listedOption(id).title }
        return SessionModes.modeLabel(id) ?? id
    }

    static func who(_ c: APIClient.ModeChange) -> String {
        if c.actorKind == "hub" { return spacedBeforeChinese(String(localized: "The hub [mode change]")) }
        let name = c.deviceName?.trimmingCharacters(in: .whitespaces) ?? ""
        return spacedBeforeChinese(name.isEmpty ? String(localized: "A device [mode change]") : name)
    }

    /// Chinese puts no space after the name in these lines (「Persona 服务器把…」); a name that ends in a Latin letter or a
    /// digit keeps one before the Chinese that follows (「MacBook 把…」). English and Japanese word their own spacing.
    static func spacedBeforeChinese(_ name: String, language: String = LanguageStore.shared.launched) -> String {
        guard language.hasPrefix("zh"), let last = name.unicodeScalars.last, last.isASCII,
              CharacterSet.alphanumerics.contains(last) else { return name }
        return name + " "
    }

    static func why(_ code: String?) -> String? {
        switch code {
        case "replaced": String(localized: "another switch took its place")
        case "cancelled": String(localized: "the session stays in its current mode") // the mode it runs in picked again (#11089)
        case "process_exited": String(localized: "the process it was picked for has exited")
        case "process_replaced": String(localized: "the session runs in another process now")
        case "process_unknown": String(localized: "it couldn't tell which process to restart")
        case "expired": String(localized: "it waited over two hours")
        case "not_stopped": String(localized: "the agent didn't quit")
        case "start_failed": String(localized: "the new process didn't start, so the session carries on as before")
        case "stopped": String(localized: "the new process didn't start, and the session has stopped")
        default: nil
        }
    }

    static func label(_ c: APIClient.ModeChange, session: Session?) -> String {
        let to = mode(c.to, session: session)
        switch c.kind {
        case "restart_done":
            return c.reason == "already_in" ? String(localized: "Already in “\(to)”, no restart needed")
                : String(localized: "Restarted in “\(to)”")
        case "restart_failed":
            if let why = why(c.reason) { return String(localized: "Couldn't restart in “\(to)”: \(why)") }
            return String(localized: "Couldn't restart in “\(to)”")
        case "restart_dropped":
            if let why = why(c.reason) { return String(localized: "Called off, won't restart in “\(to)”: \(why)") }
            return String(localized: "Called off, won't restart in “\(to)”")
        default:
            let who = who(c)
            if c.applied == "restart" { return String(localized: "\(who) picked “\(to)”: the session restarts in it once this turn ends") }
            let from = mode(c.from, session: session)
            return from.isEmpty || from == to ? String(localized: "\(who) changed the permission mode to “\(to)”")
                : String(localized: "\(who) changed the permission mode from “\(from)” to “\(to)”")
        }
    }
}

/// A permission mode change in an Agent's chat (#10297, `ChatLines.mergeModeChanges`): rules either side of a line of
/// words, as the compaction divider draws (`CompactDivider`), but not a control. Rules only where the words fit on one
/// line with at least `Theme.Space.l` of rule each side; otherwise the words alone, wrapped and centered: rules a point
/// or two long read as dots, and rules beside the first of two lines read as crooked (the owner, 2026-11-18).
struct ModeChangeLine: View {
    var change: APIClient.ModeChange
    var session: Session?

    private var rule: some View {
        let beautiful = AppStyle.current.usesBeautifulUI
        return Rectangle().fill(beautiful ? Theme.cardStroke : Color(uiColor: .separator))
            .frame(height: beautiful ? Theme.Size.line : Theme.Size.hairline)
            .frame(minWidth: Theme.Space.l, maxWidth: .infinity)
    }

    var body: some View {
        let label = ModeChangeWords.label(change, session: session)
        ViewThatFits(in: .horizontal) {
            HStack(spacing: Theme.Space.s) {
                rule
                Text(label).lineLimit(1).fixedSize()
                rule
            }
            Text(label)
                .multilineTextAlignment(.center)
                .fixedSize(horizontal: false, vertical: true)
                .frame(maxWidth: .infinity)
        }
        .font(Theme.Font.label)
        .foregroundStyle(.secondary)
        .padding(.vertical, Theme.Space.s)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(label)
        .accessibilityIdentifier("chat.modeChange")
    }
}

struct CompactDivider: View {
    var item: Item
    @State private var open = false
    /// Where the notes end on screen, to bring them into view once open (`ChatPin.show`).
    @State private var notesBottom: CGFloat = 0
    @Environment(\.chatPin) private var pin

    private var title: String { (item.compact ?? Compaction()).dividerTitle }

    private var notes: [String] {
        var n = item.compact?.notes ?? [item.text ?? ""]
        if let ts = item.ts {
            let at = ts.formatted(date: .abbreviated, time: .shortened)
            n.append(String(localized: "Compacted \(at)"))
        }
        return n.filter { !$0.isEmpty }
    }

    private var rule: some View {
        let beautiful = AppStyle.current.usesBeautifulUI
        return Rectangle().fill(beautiful ? Theme.cardStroke : Color(uiColor: .separator))
            .frame(height: beautiful ? Theme.Size.line : Theme.Size.hairline)
            .frame(maxWidth: .infinity)
    }

    var body: some View {
        VStack(spacing: Theme.Space.s) {
            Button {
                let opening = !open
                toggleInPlace(pin, "compact-" + item.id, animation: Theme.Motion.state, closing: open) { open.toggle() }
                // The divider as the last row: the notes open under it, past the composer on a short screen.
                guard opening, let pin else { return }
                Task { @MainActor in
                    try? await Task.sleep(for: .seconds(Theme.Motion.revealTime))
                    if open { pin.show("compact-" + item.id, bottom: notesBottom) }
                }
            } label: {
                HStack(spacing: Theme.Space.s) {
                    rule
                    HStack(spacing: Theme.Space.xs) {
                        Text(title).lineLimit(1)
                        DisclosureChevron(open: open).font(Theme.Font.caption)
                    }
                    .font(Theme.Font.label)
                    .foregroundStyle(.secondary)
                    .fixedSize()
                    rule
                }
                .padding(.vertical, Theme.Space.s)
                .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .chatPinned("compact-" + item.id)
            .accessibilityLabel(open ? String(localized: "\(title), hide notes") : String(localized: "\(title), show notes"))
            .accessibilityIdentifier("compact-divider")
            if open {
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    ForEach(Array(notes.enumerated()), id: \.offset) { _, n in
                        Text(n).frame(maxWidth: .infinity, alignment: .leading)
                    }
                }
                .font(Theme.Font.label)
                .foregroundStyle(.secondary)
                .multilineTextAlignment(.leading)
                .padding(.horizontal, Theme.Space.m)
                .padding(.vertical, Theme.Space.s)
                .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
                .onGeometryChange(for: CGFloat.self, of: { $0.frame(in: .global).maxY }) { notesBottom = $0 }
            }
        }
        .contextMenu { CopyButton(text: notes.joined(separator: "\n")) }
    }
}

struct NoticeRow: View {
    var item: Item
    /// Kept by the chat (`OpenTools`) so a row built again stays as it was (#5602); on its own without one.
    @Environment(\.openTools) private var openTools
    @State private var expandedHere = false
    private var expanded: Bool { openTools?.isOpen("notice-" + item.id) ?? expandedHere }
    /// The long notice's height cut to four lines, and its whole height: the fold shows only when they differ.
    @State private var cutHeight: CGFloat = 0
    @State private var fullHeight: CGFloat = 0
    @Environment(\.chatPin) private var pin

    var body: some View {
        if item.isModelSwitch { EmptyView() } // drawn on the next reply (#26534)
        else if let r = item.modelRefusal { RefusalNotice(refusal: r) } // an upstream refusal (#4489)
        else if item.compact != nil { CompactDivider(item: item) }
        else if item.wake == true { wake } else if item.task != nil { TaskNoteRow(item: item) } else if Self.isShort(item.text ?? "") { plain } else { long }
    }

    /// One short line reads as a centered capsule ("Interrupted", "Context compacted"); anything longer would be a block of centered
    /// gray text, screens tall (a local command's output): it is a left-aligned box of a few lines instead.
    static func isShort(_ s: String) -> Bool { !s.contains("\n") && s.count <= 60 }

    /// A long notice cut to four lines, with the shared Full Text fold under it only when the words run past them
    /// (3.10.1 `.full`, #23900): the box used to open on a tap with nothing saying it would.
    private var long: some View {
        HStack(alignment: .top, spacing: Theme.Space.s) {
            ThemedIcon(Theme.Icon.info).font(Theme.Font.label).foregroundStyle(.tertiary)
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                Text(item.text ?? "")
                    .font(Theme.Font.label)
                    .foregroundStyle(.secondary)
                    .multilineTextAlignment(.leading)
                    .lineLimit(expanded ? nil : 4)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { h in if !expanded { cutHeight = h } }
                    .background(alignment: .top) {
                        Text(item.text ?? "")
                            .font(Theme.Font.label)
                            .fixedSize(horizontal: false, vertical: true)
                            .hidden()
                            .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { fullHeight = $0 }
                    }
                if fullHeight > cutHeight + 1 || expanded {
                    FoldToggle(open: expanded, prefix: "notice") {
                        toggleInPlace(pin, "notice-" + item.id, animation: Theme.Motion.state, closing: expanded) {
                            if let openTools { openTools.set("notice-" + item.id, !expanded) } else { expandedHere.toggle() }
                        }
                    }
                }
            }
        }
        .padding(.horizontal, Theme.Space.m)
        .padding(.vertical, Theme.Space.s)
        .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
        .chatPinned("notice-" + item.id)
        .contextMenu { CopyButton(text: item.text ?? "") }
    }

    private var plain: some View {
        Text(item.text ?? "")
            .font(Theme.Font.label)
            .foregroundStyle(.secondary)
            .multilineTextAlignment(.center)
            .padding(.horizontal, Theme.Space.m)
            .padding(.vertical, Theme.Space.sm)
            .background(Theme.Fill.well, in: .capsule)
            .frame(maxWidth: .infinity)
    }

    /// A background task woke the agent: opens the work that follows, like a message would.
    private var wake: some View {
        let w = Self.wakeSummary(item)
        return HStack(spacing: Theme.Space.sm) {
            ThemedIcon(w.failed ? Theme.Icon.errorFilled : Theme.Icon.notification)
                .foregroundStyle(w.failed ? Theme.danger : Theme.accent)
            Text(w.text).foregroundStyle(.secondary).lineLimit(1).truncationMode(.middle)
        }
        .font(Theme.Font.label)
        .padding(.horizontal, Theme.Space.m)
        .padding(.vertical, Theme.Space.sm)
        .background(Theme.Fill.well, in: .capsule)
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    /// `Background command "Release" completed (exit code 0)` → "Background command done · Release".
    private static let wakeMemo = TextMemo<(text: String, failed: Bool)>(limit: 500)

    static func wakeSummary(_ s: String) -> (text: String, failed: Bool) { wakeMemo(s, computeWakeSummary) }

    /// The hub's one line when it read the notification (`Item.task`), else worked out from an older hub's summary.
    static func wakeSummary(_ item: Item) -> (text: String, failed: Bool) {
        if let n = item.task { return (item.text ?? n.title, n.failed) }
        return wakeSummary(item.text ?? "")
    }

    private static func computeWakeSummary(_ s: String) -> (text: String, failed: Bool) {
        guard let m = s.firstMatch(of: /^(.*?)\s*"(.+)"\s*(.*)$/) else { return (s, false) }
        let kind = switch String(m.1) {
        case "Background command": String(localized: "Background command")
        case "Agent": String(localized: "Subagent [Message Views e6e12c]")
        case "Monitor": String(localized: "Monitor [Message Views fdc390]")
        default: String(localized: "Background Task")
        }
        let rest = m.3.lowercased()
        let code = rest.firstMatch(of: /exit code (\d+)/).flatMap { Int($0.1) }
        let failed = rest.contains("fail") || rest.contains("error") || (code ?? 0) != 0
        let what = String(m.2)
        let text = if failed {
            String(localized: "\(kind) failed · \(what)")
        } else if rest.contains("kill") || rest.contains("stop") {
            String(localized: "\(kind) stopped · \(what)")
        } else if rest.contains("complet") {
            String(localized: "\(kind) done · \(what)")
        } else {
            String(localized: "\(kind) updated · \(what)")
        }
        return (text, failed)
    }
}

/// Claude Code's "while you were away" recap: like a background task's report, one short line ("While You Were Away · 10:02 ›");
/// the recap itself opens in a drawer. Several in a row are one line ("While You Were Away · 3 times · 10:02 ›"), the newest first
/// in the drawer.
struct RecapCard: View {
    /// Oldest first, as they came.
    var items: [Item]
    @State private var open = false

    init(item: Item) { items = [item] }
    init(items: [Item]) { self.items = items }

    private var newest: Item { items[items.count - 1] }

    var body: some View {
        Button {
            Haptics.tap()
            open = true
        } label: {
            HStack(spacing: Theme.Space.sm) {
                ThemedIcon("arrow.uturn.backward.circle.fill").foregroundStyle(Theme.accent)
                Text("While You Were Away").lineLimit(1)
                if items.count > 1 { Text("· \(items.count)×").lineLimit(1) }
                if let ts = newest.ts, ts.isMeaningful { Text("· " + WhenText.text(of: ts)).lineLimit(1) }
                ThemedIcon(Theme.Icon.disclosure).font(Theme.Font.labelStrong)
            }
            .font(Theme.Font.caption)
            .foregroundStyle(.secondary)
            .padding(.horizontal, Theme.Space.m)
            .padding(.vertical, Theme.Space.sm)
            .background(Theme.Fill.well, in: .capsule)
            .contentShape(.capsule)
        }
        .buttonStyle(.plain)
        .frame(maxWidth: .infinity, alignment: .leading)
        .contextMenu { CopyButton(text: newest.text ?? "", asMarkdown: true) }
        .accessibilityLabel(items.count > 1 ? String(localized: "\(items.count) recaps while you were away, tap to view") : String(localized: "Recap while you were away, tap to view"))
        .sheet(isPresented: $open) { RecapDrawer(items: items) }
        #if DEBUG
        .task { if UserDefaults.standard.bool(forKey: "showRecapDrawer") { try? await Task.sleep(for: .seconds(3)); open = true } }
        #endif
    }
}

/// The newest recap in full, as the chat's last line when you come back to it (in the flow, #1360): a tap closes it
/// back to the one-line `RecapCard`.
struct RecapStrip: View {
    var item: Item
    var close: () -> Void
    private var recap: String { item.text ?? "" }

    var body: some View {
        Button {
            Haptics.tap()
            close()
        } label: {
            HStack(alignment: .top, spacing: Theme.Space.m) {
                Capsule().fill(Theme.accent).frame(width: Theme.Size.bar)
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    HStack(spacing: Theme.Space.sm) {
                        ThemedIcon("arrow.uturn.backward.circle.fill").foregroundStyle(Theme.accent)
                        Text("While You Were Away").font(Theme.Font.captionStrong).lineLimit(1)
                        if let ts = item.ts, ts.isMeaningful {
                            Text("· " + WhenText.text(of: ts)).font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(1)
                        }
                        Spacer(minLength: 4)
                        ThemedIcon(Theme.Icon.close).font(Theme.Font.labelHeavy).foregroundStyle(.tertiary)
                    }
                    Text(Fmt.plain(item.text ?? ""))
                        .font(Theme.Font.secondary)
                        .foregroundStyle(.primary)
                        .lineLimit(8)
                        .multilineTextAlignment(.leading)
                        .frame(maxWidth: .infinity, alignment: .leading)
                }
            }
            .fixedSize(horizontal: false, vertical: true) // as tall as the text: the bar would take all the room
            .padding(.horizontal, Theme.Space.m)
            .padding(.vertical, Theme.Space.m)
            .background(Theme.accent.opacity(0.08), in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
            .contentShape(.rect(cornerRadius: Theme.Radius.card))
        }
        .buttonStyle(.plain)
        .contextMenu { CopyButton(text: item.text ?? "", asMarkdown: true) }
        .accessibilityLabel(String(localized: "Recap while you were away: \(recap). Tap to close"))
        .accessibilityIdentifier("chat.recapStrip")
    }
}

/// The recap in full, in the same kind of drawer as a background task's report.
struct RecapDrawer: View {
    @Environment(\.dismiss) private var dismiss
    /// Oldest first, as they came; shown newest first (it is the one that says where things are now).
    var items: [Item]

    /// When a recap was written; the newest of several says so.
    private static func written(_ ts: Date, latest: Bool) -> String {
        let when = WhenText.text(of: ts)
        return latest ? String(localized: "Latest · Written \(when)") : String(localized: "Written \(when)")
    }

    var body: some View {
        NavigationStack {
            ScrollView {
                VStack(alignment: .leading, spacing: Theme.Space.l) {
                    ForEach(Array(items.reversed().enumerated()), id: \.element.id) { n, item in
                        if n > 0 { Divider() }
                        VStack(alignment: .leading, spacing: Theme.Space.m) {
                            if let ts = item.ts, ts.isMeaningful {
                                Text(Self.written(ts, latest: n == 0 && items.count > 1))
                                    .font(Theme.Font.caption).foregroundStyle(.secondary)
                            }
                            Markdown(SingleTildeEscape.apply(Links.markdown(MathMarkdown.rewrite(CJKEmphasis.apply(InlineCodeGap.apply(ReplyImages.apply(ReplyBreaks.apply(item.text ?? ""))))))))
                                .markdownTheme(.persona)
                                .readingContent()
                                .markdownSoftBreakMode(.lineBreak)
                                .textSelection(.enabled)
                                .frame(maxWidth: .infinity, alignment: .leading)
                        }
                    }
                }
                .padding(Theme.Space.l)
            }
            .background(Theme.pageBackground)
            .navigationTitle(items.count > 1 ? String(localized: "While You Were Away · \(items.count)") : String(localized: "While You Were Away"))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar { SheetClose { dismiss() } }
        }
        .presentationDetents([.medium, .large])
        .presentationDragIndicator(.visible)
    }
}

/// Settings › Appearance › Reply Animation (#26224), on by default: the web's "Reply animation" (`web/src/ui/stream/motion.ts`).
/// A streaming reply is revealed word by word while it is on and the system's Reduce Motion is off; otherwise it shows
/// as it arrives (docs/lessons/ios.md: Reduce Motion means still, not slower).
nonisolated enum ReplyMotion {
    static let enabledKey = "ui.replyMotion"
}

/// The assistant's answer while it is still being generated, with a caret after its words (`StreamTail`).
struct StreamingText: View {
    var text: String
    /// The stream is over (`ChatStore.liveDone`): the whole text at once.
    var done = false
    /// What of `text` is shown, a few words a frame (`StreamReveal`, #6651): read only by this view, so the frames
    /// redraw the reply and nothing around it.
    @State private var reveal = StreamRevealClock()
    @StoredValue(ReplyMotion.enabledKey) private var replyMotion = true
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("StreamingText")
        #endif
        let reveals = replyMotion && !reduceMotion
        StreamingMarkdown(text: done || !reveals ? text : reveal.shown(of: text))
            .onChange(of: text, initial: true) { _, new in reveal.receive(new, revealing: reveals) }
            .onChange(of: done) { _, done in if done { reveal.finish() } }
            .onChange(of: reveals) { _, on in if !on { reveal.finish() } }
            .onAppear { reveal.resume() }
            .onDisappear { reveal.stop() }
    }
}

/// The reply as far as it is shown. A delta comes every 80 ms with the whole text so far, and the reveal adds a few
/// characters a frame. Parsing and laying out all of it each time cost a long reply 10–20 ms on the simulator: the
/// blocks already finished are their own Markdown views that stay as they are (`StreamChunks`), and only the block
/// being written is parsed and laid out again.
private struct StreamingMarkdown: View {
    var text: String
    @Environment(\.rowMemoScope) private var memoScope

    var body: some View {
        #if DEBUG
        let _ = StreamCadence.shown = text.utf16.count
        #endif
        let parts = StreamChunks.split(AssistantCardText.replacingCards(text))
        VStack(alignment: .leading, spacing: 0) {
            ForEach(Array(parts.done.enumerated()), id: \.offset) { i, chunk in
                StreamChunk(text: chunk, scope: memoScope).equatable()
                    .padding(.top, i == 0 ? 0 : StreamChunks.gap(after: parts.done[i - 1], before: chunk))
            }
            Markdown(StreamTail.content(parts.tail))
                .markdownTheme(.persona)
                .padding(.top, parts.done.last.map { StreamChunks.gap(after: $0, before: parts.tail) } ?? 0)
        }
        .markdownSoftBreakMode(.lineBreak) // as the finished reply (`AssistantText`)
        .environment(\.replyStreaming, true) // its quotes fold once it is done
        .environment(\.drawsFormulas, InlineFormula.mayBeIn(text)) // formulas on the baseline (#36057)
        .readingContent()
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}

/// Drives `StreamReveal` with the display's frames: a display link runs only while received text waits to be shown
/// (P9), 10 times a second, and stops when the view goes. On the Mac (frozen, docs/apple/mac.md) the text shows
/// as it comes.
@MainActor @Observable
final class StreamRevealClock {
    /// Bumped when what is shown changed: the view's only dependency.
    private var revision = 0
    @ObservationIgnored private var reveal: StreamReveal?
    @ObservationIgnored private var link: CADisplayLink?

    /// What of `text` to draw. `text` is the newest the view was given; `receive` takes it in right after this redraw,
    /// so until then what was shown stays (or, first time, `StreamReveal`'s start; a text that does not continue it,
    /// all of it).
    func shown(of text: String) -> String {
        _ = revision
        guard let reveal else { return String(StreamReveal(text).shown) }
        let shown = reveal.shown
        return text.hasPrefix(shown) ? String(shown) : text
    }

    /// `revealing` false (Reply Animation off, Reduce Motion): the text shows as it arrives; the reveal is kept caught
    /// up with it, so one turned on mid-reply goes on from there.
    func receive(_ text: String, revealing: Bool = true) {
        guard revealing else {
            reveal = StreamReveal(text)
            reveal?.finish()
            return stop()
        }
        let now = CACurrentMediaTime()
        if reveal == nil { reveal = StreamReveal(text) } else { reveal?.receive(text, at: now) }
        revision &+= 1
        if reveal?.caughtUp == false { start() }
    }

    func finish() {
        reveal?.finish()
        revision &+= 1
        stop()
    }

    func stop() {
        link?.invalidate()
        link = nil
    }

    /// Back on screen: what still waits goes on (a stream that paused meanwhile sends nothing to restart it).
    func resume() {
        if reveal?.caughtUp == false { start() }
    }

    private func start() {
        guard link == nil else { return }
        // The link holds its target strongly: a weak hop, so a view gone without onDisappear frees this.
        let link = CADisplayLink(target: Tick(self), selector: #selector(Tick.tick(_:)))
        // 10 a second, the owner's choice between smoothness and power (#7135): each change re-measures the chat's rows
        // and redraws the reply (about 4 ms of the main thread on the simulator), so the main thread's time while a
        // reply streams follows the rate: 60 → about 300 ms a second, 30 → about 190. A step is then 2–15 characters.
        link.preferredFrameRateRange = CAFrameRateRange(minimum: 8, maximum: 10, preferred: 10)
        link.add(to: .main, forMode: .common)
        self.link = link
    }

    fileprivate func tick(_ link: CADisplayLink) {
        guard var r = reveal else { return stop() }
        let moved = r.advance(to: link.timestamp, maxStep: 0.2) // a step is a tenth of a second
        reveal = r
        if moved { revision &+= 1 }
        if r.caughtUp { stop() }
    }

    private final class Tick: NSObject {
        weak var clock: StreamRevealClock?
        init(_ clock: StreamRevealClock) { self.clock = clock }
        @objc func tick(_ link: CADisplayLink) {
            MainActor.assumeIsolated {
                if let clock { clock.tick(link) } else { link.invalidate() }
            }
        }
    }
}

/// The block of a streaming reply still being written, as it is drawn (#2916): made whole for the moment
/// (`StreamRepair`: no `**` or half a link showing raw and then snapping), with the caret only where it is prose (inside a
/// code fence, a table or a formula it was drawn as code, a cell or TeX), and an unfinished ```mermaid or ```math fence as
/// plain code until it closes (a half-written diagram was sent to the renderer at every draw: a spinner, or "Couldn't draw
/// this"). Only this block changes; the finished ones (`StreamChunk`) are drawn as before.
nonisolated enum StreamTail {
    /// Its own small memo: a tail is a new text at every delta, and in `MarkdownMemo` they filled it every half minute
    /// and wiped the finished replies' entries with them.
    private static let memo = TextMemo<MarkdownContent>(limit: 32)

    static func content(_ tail: String) -> MarkdownContent {
        memo(tail) { tail in
            var shown = StreamRepair.repair(StreamRepair.plainOpenFence(tail) { RenderedFence.kind($0) != nil })
            if StreamRepair.end(of: tail) == .text { shown += " ▍" }
            return MarkdownContent(SingleTildeEscape.apply(Links.markdown(MathMarkdown.rewrite(CJKEmphasis.apply(InlineCodeGap.apply(ReplyImages.apply(ReplyBreaks.apply(shown))))))))
        }
    }
}

/// A finished block of a streaming reply: the same text draws the same, so later deltas skip it.
private struct StreamChunk: View, Equatable {
    var text: String
    var scope: String

    var body: some View {
        // A finished block: its paths are written whole, so they are asked about and linked (the block still being
        // written is not: its last word may be half a path).
        let paths = MarkdownMemo.paths(text)
        LinkedMarkdown(plain: MarkdownMemo.content(text), paths: paths, key: RowMemo.key(scope, text))
            .markdownTheme(.persona)
            .lookUpFiles(paths.paths)
    }
}

nonisolated enum WebLinks {
    private static let memo = TextMemo<[URL]>()

    /// The web links in a message, in order (memoized: rows ask on every appearance). Same rule as the links drawn
    /// in the message (`Links`).
    static func find(in text: String) -> [URL] { memo(text) { Links.find(in: $0) } }

    /// Where they are, in UTF-16 offsets (`Links.scan`, memoized): your own bubble's links (#26211, `PathText`).
    static func spans(in text: String) -> [Span] { spansMemo(text) { Links.scan($0).map { Span(range: $0.range, url: $0.url) } } }
    private static let spansMemo = TextMemo<[Span]>()

    struct Span: Equatable {
        var range: NSRange
        var url: URL
    }
}


/// Parsed Markdown per text: MarkdownUI parses (cmark) in `Markdown.init`, on every redraw of the row.
nonisolated enum MarkdownMemo {
    private static let memo = TextMemo<MarkdownContent>(limit: 128)
    static func content(_ text: String) -> MarkdownContent { memo(text) { MarkdownContent(SingleTildeEscape.apply(Links.markdown(MathMarkdown.rewrite(CJKEmphasis.apply(InlineCodeGap.apply(ReplyImages.apply(ReplyBreaks.apply($0)))))))) } }

    private static let pathsMemo = TextMemo<PathMarkdown>(limit: 128)
    /// Where the paths are in the same Markdown (`content`).
    static func paths(_ text: String) -> PathMarkdown { pathsMemo(text) { PathMarkdown(Links.markdown(MathMarkdown.rewrite(CJKEmphasis.apply(InlineCodeGap.apply(ReplyImages.apply(ReplyBreaks.apply($0))))))) } }
}

/// Markdown with the paths that are there on the conversation's machine as links (docs/apple/ios.md「File viewer」), the code
/// spans that are a whole path too; tapping one opens it in the file viewer at its line (`PathLinkURL`, the chat's
/// `openURL`). Until the machine answers, and outside a chat, the plain Markdown: the same words in the same place, only
/// their color changes when the answer comes (a link is the text's size, so the row does not grow).
struct LinkedMarkdown: View {
    @Environment(AppModel.self) private var model: AppModel?
    @Environment(\.fileScope) private var scope
    var plain: MarkdownContent
    var paths: PathMarkdown
    /// The message's memo key: with the paths linked, the key of the linked Markdown.
    var key: String

    private static let memo = TextMemo<MarkdownContent>(limit: 512)

    /// The paths of a message that are there to open, which it links: none outside a chat. Only a message with paths
    /// reads the presence (and is drawn again when an answer comes). Also how its words are laid out to select them
    /// in place (`SelectableInLift`): a path written as code that is linked is drawn as words.
    static func linkable(_ paths: PathMarkdown, model: AppModel?, scope: FileScope?) -> [String] {
        guard !paths.paths.isEmpty, let model, let scope else { return [] }
        return paths.paths.filter { model.filePresence.linkable($0, in: scope) }
    }

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("LinkedMarkdown")
        #endif
        Markdown(content)
    }

    private var content: MarkdownContent {
        // In a chat on the iPhone and iPad a tap on inline code copies it (#2984): its spans are links the chat's
        // `openURL` answers (`CodeCopyMarkdown`), the ones linked to a file first.
        #if os(iOS)
        let copies = scope != nil
        #else
        let copies = false
        #endif
        let paths = paths
        let there = Self.linkable(paths, model: model, scope: scope)
        guard !there.isEmpty else {
            return copies ? Self.memo(key + "\u{1}") { _ in MarkdownContent(SingleTildeEscape.apply(CodeCopyMarkdown.linked(paths.source))) } : plain
        }
        return Self.memo(key + "\u{0}" + there.joined(separator: "\n")) { _ in
            let linked = paths.linked(plainCode: copies) { there.contains($0) }.markdown
            return MarkdownContent(SingleTildeEscape.apply(copies ? CodeCopyMarkdown.linked(linked) : linked))
        }
    }
}

/// Stable row IDs keep scroll targets and receipts intact. Only derived output includes the
/// input revision, so a late prewarm can populate only the old message's entry.
nonisolated enum RowMemo {
    static let assistant = TextMemo<AssistantRowText>(limit: 20_000) // a very long session's worth of messages
    static let user = TextMemo<UserRowText>(limit: 20_000)

    /// The memo key of item `id` in the chat of `scope` (`scope(_:)`; "" outside a chat: the id alone).
    static func key(_ scope: String, _ id: String) -> String { MemoScope.key(scope, id) }

    static func scope(_ key: SessionKey) -> String { key.path }

    /// Compute only for the individual row being drawn or warmed. Never walk the transcript
    /// to construct a projection key. These keys live only in this process.
    static func renderKey(_ scope: String, _ item: Item) -> String {
        var revision = Hasher()
        revision.combine(item.text)
        revision.combine(item.toolName)
        revision.combine(item.toolInput)
        revision.combine(item.fullSize)
        revision.combine(item.sourceFingerprint)
        revision.combine(item.isWithdrawn)
        return key(scope, item.id) + "\u{2}" + String(revision.finalize())
    }

    /// Fills both memos off the main thread for messages just loaded (of the chat of `scope`), so a row scrolling
    /// into view only lays out.
    static func prewarm(_ items: [Item], scope: String) {
        for it in items where !it.isWithdrawn {
            if Task.isCancelled { return }
            if it.botmux?.isInbound == true {
                let shown = BotmuxPresentation.user(it)
                _ = user(renderKey(scope, shown)) { _ in UserRowText(shown.text ?? "") }
            }
            if let reply = it.botmux, reply.kind == "reply" {
                let shown = BotmuxPresentation.reply(reply, from: it)
                _ = assistant(renderKey(scope, shown)) { _ in AssistantRowText(reply.text) }
            }
            for (index, reply) in (it.fold?.botmux ?? []).enumerated() where reply.kind == "reply" {
                let shown = BotmuxPresentation.reply(reply, from: it, index: index)
                _ = assistant(renderKey(scope, shown)) { _ in AssistantRowText(reply.text) }
            }
            if it.kind == .toolUse { ToolDiffMemo.prewarm(it) }
            if it.kind == .toolUse || it.kind == .toolResult { ToolTextMemo.prewarm(it, scope: scope) }
            guard it.kind == .text else { continue }
            guard let text = it.text, !text.isEmpty else { continue }
            let message = renderKey(scope, it)
            if it.role == "assistant" {
                _ = assistant(message) { _ in AssistantRowText(text) }
                // A long answer's parts, as their rows draw them (`AssistantTextPart`).
                for (n, part) in AnswerPartMemo.parts(text).enumerated() {
                    _ = assistant(AnswerPartMemo.key(message, n)) { _ in AssistantRowText(part.text) }
                }
            }
            if it.role == "user" { _ = user(message) { _ in UserRowText(text) } }
        }
    }
}

extension EnvironmentValues {
    /// The chat the rows below belong to (`RowMemo.scope`): what their per-message memos are keyed by, with the id.
    @Entry var rowMemoScope: String = ""
}

nonisolated struct AssistantRowText {
    let markdown: MarkdownContent
    /// Where its paths are, to link the ones that are there (`LinkedMarkdown`).
    let paths: PathMarkdown
    let files: [String]
    /// What to ask the machine about: the paths in the text and in its code blocks (those stay chips).
    let asked: [String]
    /// The chips under the answer: the files it names that are not linked in its words (in code blocks, past the
    /// limit) and its pictures, videos and sounds; documents aside (their cards).
    let chips: [String]
    /// It has a web link: its blocks read where their links are, for a long press on one (#26211, `pressableLinks`).
    let pressesLinks: Bool
    /// It has an inline formula: its blocks are drawn with formulas on the baseline (#36057, `formulaBaselines`).
    let drawsFormulas: Bool
    init(_ text: String) {
        pressesLinks = !Links.scan(text).isEmpty
        // Steps that go on at "5." under a line of text are a list (`ReplyBreaks`, #2088); bold next to CJK punctuation
        // closes (`CJKEmphasis`, #3863); links end where `Links` says, not at the next space; formulas as pictures.
        let source = Links.markdown(MathMarkdown.rewrite(CJKEmphasis.apply(InlineCodeGap.apply(ReplyImages.apply(ReplyBreaks.apply(text))))))
        drawsFormulas = source.contains("](\(MathMarkdown.scheme):")
        markdown = MarkdownContent(SingleTildeEscape.apply(source))
        let paths = PathMarkdown(source)
        self.paths = paths
        let files = FilePaths.find(in: text)
        self.files = files
        asked = PathRefs.unique(paths.paths + files, limit: 40)
        let inline = Set(paths.paths)
        // A picture the reply draws (`ReplyImages`, #9474) is not a chip too: a path found inside its address is its.
        let pictures = ReplyImages.all(in: text).map(\.url)
        chips = files.filter { file in
            !FileThumbnails.isDocument(file) && (!inline.contains(file) || FilePaths.isMedia(file)) && !pictures.contains { $0.contains(file) }
        }
    }
}

nonisolated struct UserRowText {
    /// The paths in `shown`, linked where they are there (`PathText`).
    let pathRefs: [PathRef]
    let refs: [ContextRef]
    let text: String   // without the context tags
    let cardSource: AssistantActionSource.Parsed?
    let shown: String  // without the image notes and the files' tags (what Copy and Edit take)
    /// The bubble's words: `shown` without the comment blocks it led with, drawn as cards (`comments`, `lead`).
    let words: String
    let comments: [MessageComment]
    let lead: String?
    let images: [String]
    /// The files sent with it (videos), drawn as cards.
    let attached: [AttachedFile]
    let files: [String]
    /// The chips under the bubble: the files it names that are not linked in it, and its pictures, videos and sounds.
    let chips: [String]
    let asked: [String]
    /// A side conversation's note for the Agent ("" with only the marker), or nil: the line under the bubble (#24294).
    let side: String?
    /// Its words have a web link: drawn as a link, and a long press on it shows its address (#26211).
    let pressesLinks: Bool
    init(_ raw: String) {
        let source = AssistantActionSource.parse(raw)
        cardSource = source
        side = ContextRef.sideRequest(source?.text ?? raw)
        let parsed = ContextRef.parse(source?.text ?? raw)
        #if canImport(PersonaAgentSwitch)
        refs = EngineHandoffExtract.split(parsed.refs).ordinary
        #else
        refs = parsed.refs
        #endif
        text = parsed.rest
        let shown = UserBubble.display(parsed.rest)
        self.shown = shown
        let split = MessageComments.inBubble(shown)
        let words = split?.rest ?? shown
        self.words = words
        pressesLinks = !Links.scan(words).isEmpty
        comments = split?.comments ?? []
        lead = split?.quote
        let images = UserBubble.imagePaths(parsed.rest)
        self.images = images
        let sent = AttachedFile.parse(parsed.rest)
        attached = sent.files
        // The comments' files are on their cards: the chips are the ones the words name.
        let named = split == nil ? sent.rest : (MessageComments.split(sent.rest)?.rest ?? sent.rest)
        let files = FilePaths.find(in: named).filter { !images.contains($0) }
        self.files = files
        let found = PathRefs.find(in: words)
        pathRefs = found
        let inline = PathRefs.unique(found, limit: 40)
        let linked = Set(inline)
        chips = files.filter { !linked.contains($0) || FilePaths.isMedia($0) }
        asked = PathRefs.unique(inline + files, limit: 40)
    }
}
