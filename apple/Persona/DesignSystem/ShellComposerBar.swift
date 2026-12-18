import BeautifulUI
#if os(iOS)
import PersonaModuleAPI
#endif
import PersonaWire
import SwiftUI
import UIKit

enum ComposerPresentation: Equatable {
    case line, capsule, card

    init(onPhone: Bool, dictating: Bool, focused: Bool, hasDraft: Bool, hasAttachments: Bool) {
        if !dictating && (focused || hasDraft || hasAttachments) {
            self = .card
        } else {
            self = onPhone ? .capsule : .line
        }
    }
}

/// The shell's composer rests on one line and opens into a card with the field over the toolbar.
/// On iPhone, its idle capsule has one speech control. Voice Chat takes that place when offered, and dictation is
/// still in the focused toolbar. While an agent works, the stop button stays available. The assistant's
/// conversation and an agent's (in the shell) both type here (#1091). The field is one view in both
/// shapes, so focus and the IME's marked text survive the change; so are + and the mic (voice and stop too), which move
/// with the box between the shapes (`ComposerBoxLayout`, #7278). Only what the card alone has comes and goes.
/// The callers keep their own state (drafts, uploads, SendSafety in `Composer`; the starter's text in StarterComposer).
struct ShellComposerBar<Attach: View, Modes: View & Equatable, Top: View>: View {
    var placeholder: String
    /// Preserves a contextual prompt, such as a queued note, instead of the idle gesture hint.
    var showsFieldHoldPrompt = true
    @Binding var text: String
    @Binding var selection: TextSelection?
    #if os(iOS)
    var focused: Binding<Bool>
    #else
    var focused: FocusState<Bool>.Binding
    #endif
    var canSend: Bool
    /// Something is attached (photos, quotes): the card stays open, there is something to send.
    var hasAttachments = false
    /// Set while the agent works: a stop button takes send's place while nothing is typed.
    var stop: (() -> Void)?
    /// Voice Chat (docs/assistant/voice.md 6.1): set where the conversation offers a voice call; nil, the composer is as it was.
    var voice: (() -> Void)? = nil
    /// What the voice button says to VoiceOver: what its tap does here (#9887 one button, `VoiceEntry.iconLabel`); nil,
    /// Voice Chat.
    var voiceLabel: String? = nil
    /// The page holds the composer (a new conversation's start under way, #31254): dictation's ↑ keeps the words in the
    /// draft and sends nothing (`sendDictated`).
    var sendPaused = false
    /// What the model button says, ChatGPT's "6.1 Sol Medium": the model, then the effort (`SessionModes.composerTitle`);
    /// nil: no button. Its menu says what needs saying about the permission mode (Allow Everything), not the button (#1117).
    var modesTitle: SessionModes.ComposerTitle?
    /// Show that the model itself can be changed here, not only which model happens to be running.
    var modesDisclosure = false
    /// What goes with the message, quoted at the top of the card (#986); quotes keep it open (`hasAttachments`).
    var quotes: Binding<[ContextRef]>? = nil
    /// The main conversation cannot answer yet: send says what to do first and goes there, the draft stays.
    var gate: SendGate? = nil
    /// The iPhone's 「+」 opens the composer's panel (`AttachSheet`, a half-height system sheet), given where the button is
    /// in the window, and touched and held, the menu of `attach` (#3225); nil: a tap opens the menu of `attach`.
    var openAttach: ((CGRect) -> Void)? = nil
    @Environment(\.composerPlacement) private var placement
    @Environment(\.composerListKeys) private var listKeys
    /// Glow While Replying (`ComposerGlow`): the band around the bar while the assistant's reply is being written. Drawn
    /// inside the bar's animations so it follows the surface when the line grows into the card.
    var glows = false
    /// What tells dictation the language spoken besides the draft (`DictationLanguage`): the owner's recent messages in
    /// this chat, read only when the mic starts.
    var dictationHints: () -> [String] = { [] }
    /// The visible new-assistant starter takes this control request before entering the mic's own start path below.
    var dictationRequest: DictationRequest? = nil
    var takeDictation: ((DictationRequest) -> Bool)? = nil
    /// Attaches an image pasted from the inline clipboard placeholder prompt.
    var pasteImage: ((UIImage) -> Void)? = nil
    var send: () -> Void
    @ViewBuilder var attach: () -> Attach
    /// The model button's menu. Equal while it draws the same: the button and its menu are drawn apart from the bar,
    /// given a new menu only when it differs (`ComposerModesMenu`, #29052).
    var modes: () -> Modes
    /// Composer-bound accessories fused into the top edge of the card surface (queued messages, task routing).
    @ViewBuilder var top: () -> Top
    @State private var dictation = Dictation()
    @Environment(\.buiTheme) private var theme
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    #if os(iOS)
    /// The mic held down (`ComposerHoldMic`): the box draws the strip, the circle and the lock over itself.
    @State private var hold = ComposerHold()
    /// The mic tapped: the capsule is the dictation bar (`DictationBar`).
    @State private var dictationBar = DictationBarModel()
    /// The mic ends its row: the bar's ■ goes last, where the finger is (#9619). It follows the composer while the bar is
    /// off, so a tap moves nothing; from a tap until the bar has gone it stays as it was.
    @State private var barStopLast = false
    /// When the bar last closed: the order waits until it has gone (`followMicPlace`).
    @State private var barClosedAt = Date.distantPast
    /// The composer's row under the bar has left the accessibility tree (`Theme.DictationBar.treeAfter` after it opened).
    @State private var rowOutOfTree = false
    /// Where 「+」 is in the window, for the panel it opens. Read when tapped, never drawn, so it is kept outside the
    /// view's state: as a `@State` rectangle it was written on every frame the shell's pages slid (the window frame of
    /// everything on a page changes with the strip) and the whole bar, its menus included, was drawn again 30 times a
    /// switch (#5438, docs/apple/performance.md P7).
    @State private var plusFrame = WindowFrame()
    /// The draft's bounded height at its unreserved width, a line's height, and the editor's committed height.
    @State private var textHeight: CGFloat = 0
    @State private var lineHeight: CGFloat = 0
    @State private var editorHeight: CGFloat = 0
    @State private var viewportHeight: CGFloat = 0
    @State private var enlargeWidth: CGFloat = Theme.Size.tapTarget
    /// The full-page editor is up (`ComposerPageEditor`), on the same draft.
    @State private var enlarged = false
    /// Opt-in gesture setting (#32910): touch and hold anywhere on the unfocused input field to dictate.
    @StoredValue(ComposerFieldHold.enabledKey) private var holdFieldToTranscribe = ComposerFieldHold.enabledByDefault
    /// It went down because its Send sent: the keyboard does not come back to the emptied field.
    @State private var sentFromPage = false
    /// What the box's field is bound to while the page is up, so it cannot move the caller's `selection` under the
    /// sheet (the page hands its cursor back to that when it goes down).
    @State private var parkedSelection: TextSelection?
    /// Asks the page for the keyboard: something asked for the box's (⌘I)
    /// while the page is up. A focus binding does not reach into a sheet, so the page keeps its own.
    @State private var pageFocusRequest = 0

    private var offersEnlarge: Bool { visibility(.expand) == .pinned && canEnlarge }

    private var canEnlarge: Bool {
        ComposerGrowth.showsExpandButton(text: text, focused: focused.wrappedValue, textHeight: textHeight, lineHeight: lineHeight, maximumLines: maximumLines)
    }
    #endif

    private var maximumLines: Int {
        #if os(iOS)
        ComposerGrowth.maximumLines
        #else
        Theme.Shell.composerMaximumLines // Other platforms retain their existing composer height.
        #endif
    }

    private var fieldRightInset: CGFloat {
        let inset = expanded ? Theme.Space.l : Theme.Space.xs
        #if os(iOS)
        return inset + (offersEnlarge ? enlargeWidth : 0)
        #else
        return inset
        #endif
    }

    private var fieldMinimumHeight: CGFloat {
        #if os(iOS)
        // Even when quotes compress the text, the corner button's target must stay above the toolbar.
        Theme.Size.tapTarget + (offersEnlarge ? Theme.Space.xs : 0)
        #else
        Theme.Size.tapTarget
        #endif
    }

    private var fieldSelection: Binding<TextSelection?> {
        #if os(iOS)
        enlarged ? $parkedSelection : $selection
        #else
        $selection
        #endif
    }

    /// ⌘⏎ sends from the box; while the page is up, from the page only (its own Send has it).
    private var sendShortcut: KeyboardShortcut? {
        #if os(iOS)
        if enlarged { return nil }
        #endif
        return KeyboardShortcut(.return, modifiers: .command)
    }

    /// The icons' ink: the text color, or in the BeautifulUI style its quieter second ink.
    private var ink: Color { ComposerInk.icon(theme) }

    /// How far the send button's tap area sits from the card's right and bottom edges. In the BeautifulUI style the
    /// button's circle is concentric with the card's corner: its gap to both edges is the card's radius less its own,
    /// so the gap along the corner is the same as along the sides. The other styles keep their row inset.
    private var sendInset: CGFloat {
        guard AppStyle.current.usesBeautifulUI else { return Theme.Space.s }
        let well = Theme.Size.wellL
        return Theme.Shell.composerRadius - well / 2 - (Theme.Size.tapTarget - well) / 2
    }

    private var onPhone: Bool {
        #if os(iOS)
        UIDevice.current.userInterfaceIdiom == .phone
        #else
        false
        #endif
    }

    private var presentation: ComposerPresentation {
        ComposerPresentation(onPhone: onPhone, dictating: barOn, focused: focused.wrappedValue,
                             hasDraft: !text.isEmpty, hasAttachments: hasAttachments)
    }

    private var expanded: Bool { presentation == .card }

    private var showsMic: Bool {
        #if os(iOS)
        guard visibility(.dictation) == .pinned else { return false }
        #endif
        if expanded || voice == nil { return true }
        if stop != nil { return false }
        #if os(iOS)
        if presentation == .capsule {
            return hold.holding || dictation.isListening || LiveCallGate.callIsLive
        }
        #endif
        return true
    }

    /// The composer is a flat card rather than glass (`ComposerSurface`'s `flat`): it has the keyboard and that keyboard is
    /// docked on the screen. Elsewhere there is no on-screen keyboard to stand on, and the glass stays (#28217).
    private var flat: Bool {
        #if os(iOS)
        focused.wrappedValue && KeyboardState.shared.isUp
        #else
        false
        #endif
    }

    /// The dictation bar is up: the composer keeps its one-line shape under it.
    private var barOn: Bool {
        #if os(iOS)
        dictationBar.on
        #else
        false
        #endif
    }

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("ShellComposerBar")
        #endif
        // One layout for both shapes (`ComposerBoxLayout`, #7278): the field, then the box's leading and trailing corners.
        // Each control is one view in both shapes and moves with the box; what only the card has fades in and out in place.
        let box = ComposerBoxLayout(open: expanded, spacing: Theme.Space.xs, rowGap: Theme.Space.xs + Theme.Space.s + Theme.Space.xs,
                                    rowLeading: Theme.Space.s, rowTrailing: sendInset, rowBottom: sendInset) {
            VStack(alignment: .leading, spacing: 0) {
                VStack(spacing: 0) {
                    if expanded, let quotes, !quotes.wrappedValue.isEmpty {
                        QuoteBar(refs: quotes, compactReplies: onPhone)
                            .padding(.leading, onPhone ? Theme.Space.s : Theme.Space.l)
                            .padding(.trailing, Theme.Space.s)
                            .padding(.top, onPhone ? Theme.Space.s : Theme.Space.m)
                            .transition(quoteTransition)
                    }
                }
                #if os(iOS)
                .clipped() // the quotes slide in from under the box's top edge (Telegram's reply bar)
                #endif
                field
                    #if os(iOS)
                    // Prefer the native, line-limited text region over surrounding content without forcing UIKit's size.
                    .layoutPriority(1)
                    #endif
            }
            HStack(spacing: Theme.Space.xs) {
                plus
                #if os(iOS)
                if expanded, focused.wrappedValue {
                    dismissKeyboardButton
                }
                #endif
            }
            HStack(spacing: Theme.Space.xs) {
                if expanded, showsModel, let modesTitle {
                    ComposerModesSlot(title: modesTitle, disclosure: modesDisclosure, modes: modes)
                }
                // While the agent works, voice and stop share the line and dictation waits in the card's row.
                // The one voice entry (#26755, #27743): a tap opens the dictation bar, a hold dictates while held.
                if showsMic { mic }
                // One place for send and what it replaces, so they swap over each other rather than side by side. The line
                // has it only for voice and stop: empty, it would still take the row's spacing.
                if expanded || voice != nil || stop != nil {
                    ZStack(alignment: .trailing) {
                        if expanded, let gate {
                            SendGateButton(gate: gate)
                        } else if expanded, canSend {
                            HStack(spacing: Theme.Space.flush) {
                                ComposerRoundButton(symbol: Theme.Icon.send, label: String(localized: "Send"), id: "shell-composer-send",
                                                    pressScales: telegramMotion, prominent: onPhone) { endDictation(then: sendTyped) }
                                    .keyboardShortcut(sendShortcut)
                            }
                            .transition(reduceMotion ? .opacity : telegramMotion ? .composerSend : .scale.combined(with: .opacity))
                        } else if voice != nil || stop != nil {
                            HStack(spacing: Theme.Space.xs) {
                                if let voice { voiceButton(voice) }
                                if let stop { stopButton(stop) }
                            }
                            .transition(reduceMotion ? .opacity : telegramMotion ? .composerSwapped : .scale.combined(with: .opacity))
                        }
                    }
                    .animation(swapMotion, value: canSend)
                }
            }
        }
        #if os(iOS)
        // Under the bar the one-line composer stays in place, so the capsule keeps its size and the field its text. Out
        // of the accessibility tree, children and all (hiding the row alone left the text view UIKit draws in it), once
        // the bar's spring has run: rebuilding the tree on the tap's frame made it the longest one of the bar opening.
        let layered = ZStack {
            box
                .opacity(barOn ? 0 : 1)
                .allowsHitTesting(!barOn)
                .accessibilityElement(children: rowOutOfTree ? .ignore : .contain)
                .accessibilityHidden(rowOutOfTree)
            DictationBar(model: dictationBar, meter: dictation.meter, stopLast: barStopLast,
                         cancel: { dictationBar.cancel(dictation, reduceMotion: reduceMotion) },
                         stop: { dictationBar.end(.stop, dictation, text: $text, reduceMotion: reduceMotion, send: { false }) },
                         send: { dictationBar.end(.send, dictation, text: $text, reduceMotion: reduceMotion, send: sendDictated) })
                .onChange(of: barOn) { _, on in if !on { barClosedAt = .now } }
                .task(id: DictationBarOrder(micEndsRow: micEndsRow, barOn: barOn)) { await followMicPlace() }
        }
        let erased = AnyView(layered)
        #else
        let erased = AnyView(box)
        #endif
        // Erased (#6735): generic, so every intermediate of the chain below took a run-time-sized stack slot holding the box.
        let input = erased
            .padding(.horizontal, expanded ? 0 : Theme.Space.xs)
            .padding(.vertical, presentation == .line ? Theme.Space.xxs : 0)
            .background {
                // Keep the card's focus tap behind the composer controls so it never steals touches from UIKit-backed
                // controls inside the field (e.g. `PasteButton` in `ComposerPastePlaceholder`).
                Color.clear
                    .contentShape(.rect(cornerRadius: Theme.Shell.composerRadius))
                    .onTapGesture {
                        #if os(iOS)
                        // A held mic or field hold ends as the finger lifts (or settles on the hub): not a keyboard tap.
                        guard !hold.holding, !hold.transcribing else { return }
                        #endif
                        if !barOn { focused.wrappedValue = true }
                    }
            }
        VStack(alignment: .leading, spacing: 0) {
            top()
                .clipShape(
                    UnevenRoundedRectangle(
                        topLeadingRadius: Theme.Shell.composerRadius,
                        topTrailingRadius: Theme.Shell.composerRadius,
                        style: .continuous
                    )
                )
            input
        }
        .modifier(ComposerSurface(glass: true, flat: flat))
        #if os(iOS)
        .overlay { ComposerHoldOverlay(hold: hold, meter: dictation.meter) }
        .coordinateSpace(.named(ComposerHold.space))
        #endif
        .composerGlow(glows)
        .shellScaled()
        .animation(reduceMotion ? nil : openMotion, value: expanded)
        .animation(Theme.Motion.state, value: canSend)
        .animation(reduceMotion ? nil : focusMotion, value: focused.wrappedValue)
        #if os(iOS)
        .animation(reduceMotion ? nil : Theme.Motion.composerAccessory, value: quotes?.wrappedValue.isEmpty == false)
        // A line more or less in the draft: the box follows at once, briefly eased (Telegram's 0.1 s).
        .animation(reduceMotion ? nil : Theme.Motion.composerGrow, value: editorHeight)
        .onChange(of: text) {
            // Only a changed draft requests post-layout caret following; UIKit handles a moved cursor itself.
            if focused.wrappedValue, !enlarged { TextViewScroll.settleFocused(revealCaret: true) }
        }
        #if DEBUG
        .background {
            if ScreenProbe.enabled {
                ComposerViewportReader { viewportHeight = $0 }
                    .allowsHitTesting(false)
                    .accessibilityHidden(true)
            }
        }
        .background {
            if ScreenProbe.enabled && ComposerLinesProbe.enabled {
                ComposerLinesProbe(maximumLines: maximumLines, viewport: viewportHeight, line: lineHeight)
            }
        }
        #endif
        .animation(Theme.Motion.state, value: offersEnlarge)
        .onChange(of: focused.wrappedValue) { _, wants in
            // The box asked for while the page is up: the page takes it, the hidden box under the sheet does not.
            guard enlarged, wants else { return }
            focused.wrappedValue = false
            pageFocusRequest += 1
        }
        .sheet(isPresented: $enlarged, onDismiss: {
            // Collapse or a swipe down: back to the box, the text and the cursor where the page left them.
            if !sentFromPage { focused.wrappedValue = true }
            sentFromPage = false
        }) {
            ComposerPageEditor(placeholder: placeholder, text: $text, selection: $selection, focusRequest: pageFocusRequest,
                               canSend: canSend, stop: stop.map { stop in { endDictation(then: stop) } }, quotes: quotes,
                               collapse: { enlarged = false }, send: sendFromPage)
                .presentationSizing(.page) // the iPad's too: a page's height, not the small form
        }
        #endif
        .onDisappear {
            #if os(iOS)
            #if DEBUG
            if dictationBar.on { ShellTrace.shared.note("dictation composer disappeared") }
            #endif
            dictationBar.reset(dictation, text: $text)
            #endif
            dictation.stop() // a start still asking for permission too (#3407)
        }
        #if os(iOS)
        .task {
            dictationBar.warm()
        }
        .task(id: barOn) {
            guard barOn else {
                rowOutOfTree = false
                return
            }
            try? await Task.sleep(for: Theme.DictationBar.treeAfter)
            if !Task.isCancelled, barOn { rowOutOfTree = true }
        }
        .tabActiveTask(id: dictationRequest) {
            #if DEBUG
            ShellTrace.shared.note("dictation starter task request=\(dictationRequest != nil)")
            #endif
            guard let request = dictationRequest, takeDictation?(request) == true else { return }
            guard !dictation.isListening else { return }
            startDictationBar(focusOnFailure: true)
            #if DEBUG
            ShellTrace.shared.note("dictation bar start requested")
            #endif
        }
        .onChange(of: dictation.isListening) { _, on in
            if !on {
                dictationBar.listeningEnded(dictation, text: $text, reduceMotion: reduceMotion)
            }
        }
        #endif
    }

    /// The draft's field: one view in both shapes, so focus and the IME's marked text survive the change.
    private var field: some View {
        #if os(iOS)
        let prompt = fieldPrompt
        return BoundedComposerEditor(
            text: $text,
            selection: fieldSelection.fitting($text),
            focused: focused,
            placeholder: prompt,
            accessibilityIdentifier: "shell-composer-field",
            maximumLines: expanded ? maximumLines : 1,
            reservedTrailingWidth: offersEnlarge ? enlargeWidth : 0,
            isActive: !enlarged && !barOn,
            canSend: canSend,
            gate: gate?.action,
            returnSendsPaused: enlarged || barOn,
            listKeys: listKeys,
            onReturnSend: { endDictation(then: sendTyped) },
            onMetricsChange: { metrics in
                if textHeight != metrics.textHeight { textHeight = metrics.textHeight }
                if lineHeight != metrics.lineHeight { lineHeight = metrics.lineHeight }
                if editorHeight != metrics.committedHeight { editorHeight = metrics.committedHeight }
            }
        )
        .readingContent() // what is typed grows past the interface's cap, as in Messages
        .overlay(alignment: .leading) {
            // The placeholder stays at the leading edge (unobscured by the insertion caret), capped as interface
            // text and shrunk before truncation ("Ask Per…"). While focused and empty with unconsumed clipboard
            // content, `ComposerPastePlaceholder` adds a trailing paste capsule inside `fieldRightInset`, staying
            // clear of the top-trailing expand button.
            if text.isEmpty {
                ComposerPastePlaceholder(
                    placeholder: prompt,
                    focused: focused.wrappedValue && !barOn,
                    pasteText: { pasted in
                        text = text.isEmpty ? pasted : text + pasted
                        selection = TextSelection(insertionPoint: text.endIndex)
                        focused.wrappedValue = true
                    },
                    pasteImage: pasteImage
                )
            }
        }
        .padding(.leading, expanded ? Theme.Space.l : Theme.Space.xs)
        .padding(.trailing, fieldRightInset)
        .padding(.top, expanded ? Theme.Space.l : 0)
        .scaledFrame(minHeight: fieldMinimumHeight)
        .overlay {
            if holdFieldToTranscribe {
                fieldHoldCatcher
            }
        }
        // A long draft's expand button in the field's corner.
        .overlay(alignment: .topTrailing) {
            if offersEnlarge {
                enlargeButton
                    .padding(.trailing, Theme.Space.s)
                    .padding(.top, Theme.Space.xs)
            }
        }
        .stackSegment()
        #else
        TextField("", text: $text, selection: fieldSelection.fitting($text), axis: .vertical)
            // The field's name and identifier on the field itself, before the placeholder drawn over it: applied after the
            // overlay, they also went to the placeholder, a second `shell-composer-field` element in the tree, listed
            // first (#8002).
            .accessibilityLabel(placeholder)
            .accessibilityIdentifier("shell-composer-field")
            .readingContent() // what is typed grows past the interface's cap, as in Messages
            .font(Theme.Font.body)
            .overlay(alignment: .leading) {
                if text.isEmpty {
                    ComposerPastePlaceholder(
                        placeholder: placeholder,
                        focused: focused.wrappedValue && !barOn,
                        pasteText: { pasted in
                            text = text.isEmpty ? pasted : text + pasted
                            selection = TextSelection(insertionPoint: text.endIndex)
                            focused.wrappedValue = true
                        },
                        pasteImage: pasteImage
                    )
                }
            }
            .lineLimit(expanded ? 1...maximumLines : 1...1)
            // Grown taller, the field must not stay scrolled down a line (#909, TextViewScroll).
            .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { _ in
                if focused.wrappedValue { TextViewScroll.settleFocused() }
            }
            .focused(focused)
            // A list over the box (the @ list) moves and picks with the arrows (held, they repeat), Return and Tab, and goes
            // with Escape. When a key does not reach this, the list's own fallbacks take it: Escape as a key command, a
            // typed Return or Tab off the draft (`MentionMenuKeys`).
            .onKeyPress(keys: [.upArrow, .downArrow, .return, .tab, .escape], phases: [.down, .repeat]) { press in
                listKeys?.handle(press) ?? .ignored
            }
            .padding(.leading, expanded ? Theme.Space.l : Theme.Space.xs)
            .padding(.trailing, fieldRightInset)
            .padding(.top, expanded ? Theme.Space.l : 0)
            .scaledFrame(minHeight: fieldMinimumHeight)
        #endif
    }

    #if os(iOS)
    /// The mic tapped: the bar, with the keyboard down (what it was composing goes into the draft first). A hold
    /// locked on keeps dictating into the draft; a tap then ends it, as before.
    private func startDictationBar() {
        startDictationBar(focusOnFailure: false)
    }

    /// The control enters here too, after its one-shot request was taken. Only that automatic start restores focus
    /// when the existing permission / availability path fails; an ordinary mic tap behaves exactly as it did.
    private func startDictationBar(focusOnFailure: Bool) {
        if dictation.isListening {
            dictation.stop()
            return
        }
        if focused.wrappedValue {
            TypedText.commitFocused(into: $text)
            focused.wrappedValue = false
        }
        dictationBar.start(dictation, hints: [text] + dictationHints(), reduceMotion: reduceMotion,
                           onFailure: focusOnFailure ? { focused.wrappedValue = true } : nil)
    }

    /// ↑ on the bar, once the words are in the draft: sent as the card's send would, unless there is nothing to send,
    /// the page holds the composer (`sendPaused`) or the main conversation cannot take it yet (`gate`); the draft waits.
    /// Not private: the page-hold tests call it on a bar (`StarterCallTests`).
    func sendDictated() -> Bool {
        guard DictationSend.sends(paused: sendPaused, gated: gate != nil, text: text, attachments: hasAttachments) else { return false }
        send()
        return true
    }

    #endif

    #if os(iOS)
    /// An icon in the text area's corner, never competing with the model and send controls below it.
    private var enlargeButton: some View {
        Button(action: enlarge) {
            ThemedIcon(Theme.Icon.expandMessage)
                .font(Theme.Font.secondary)
                .foregroundStyle(ink)
                .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
                .onGeometryChange(for: CGFloat.self) { ceil($0.size.width) } action: { width in
                    if width > 0, abs(enlargeWidth - width) >= 0.5 { enlargeWidth = width }
                }
                .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .accessibilityLabel("Expand the message box")
        .accessibilityIdentifier("shell-composer-expand")
        .transition(.opacity)
    }

    /// True while the unfocused composer field accepts press-and-hold dictation (`ComposerFieldHoldCatcher`, #32910):
    /// only when opted in, unfocused, and neither covered by the dictation bar nor open in the full-page editor.
    private var holdCatches: Bool {
        holdFieldToTranscribe && !focused.wrappedValue && !barOn && !enlarged
    }

    /// Use the old wording in the ordinary placeholder, not a second mic or centered hold surface.
    private var fieldPrompt: String {
        guard showsFieldHoldPrompt, holdCatches, !expanded, text.isEmpty,
              !hold.holding, !hold.transcribing else { return placeholder }
        return String(localized: "Hold to transcribe")
    }

    @inline(never) private var fieldHoldCatcher: AnyView {
        ComposerFieldHoldCatcher(
            enabled: holdCatches,
            hold: hold,
            dictation: dictation,
            text: $text,
            hints: dictationHints,
            tap: {
                guard !hold.holding, !hold.transcribing else { return }
                focused.wrappedValue = true
            }
        )
        .padding(.vertical, presentation == .line ? -Theme.Space.xxs : 0)
        .stackSegment()
    }

    private func enlarge() {
        // A held mic is still down (#27743): it ends here with what it heard in the draft, so the finger
        // lifting later can't write the pre-hold draft back over the page's edits.
        hold.close(dictation, text: $text, reduceMotion: reduceMotion)
        // What the keyboard is still composing goes into the draft first: the page's editor is another text view (#2203).
        if focused.wrappedValue {
            TypedText.commitFocused(into: $text)
        } else {
            // An unfocused field's selection is stale (a restored draft's): the page starts at the end.
            selection = TextSelection(insertionPoint: text.endIndex)
        }
        dictation.stop()
        enlarged = true
    }

    /// The page's Send (or ⌘⏎ there), after it confirmed what the keyboard was composing: as the box's send
    /// (`sendTyped`), then the page goes down and the keyboard with it.
    private func sendFromPage() {
        sentFromPage = true
        enlarged = false
        send()
    }

    private var dismissKeyboardButton: some View {
        Button(action: dismissKeyboard) {
            ThemedIcon(Theme.Icon.dismissKeyboard)
                .font(Theme.Font.heading)
                .fontWeight(.medium)
                .foregroundStyle(ink)
                .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
                .contentShape(.circle)
        }
        .buttonStyle(.plain)
        .accessibilityLabel("Hide Keyboard")
        .accessibilityIdentifier("shell-composer-dismiss-keyboard")
        .transition(.opacity)
    }

    private func dismissKeyboard() {
        Haptics.tap()
        if focused.wrappedValue { TypedText.commitFocused(into: $text) }
        focused.wrappedValue = false
        Keyboard.dismiss()
    }
    #endif

    private var showsModel: Bool {
        #if os(iOS)
        visibility(.model) == .pinned
        #else
        true
        #endif
    }

    #if os(iOS)
    private func visibility(_ action: ComposerActionPlacement) -> UIPlacementVisibility {
        AppleShellPlacements(scope: HubLink.placementScope, composer: placement).deviceVisibility(of: action)
            ?? action.defaultVisibility
    }

    @ViewBuilder private var moreTools: some View {
        if visibility(.openAttachments) == .more, let openAttach {
            Button { openAttach(plusFrame.rect) } label: {
                Label("Add photo or file", systemImage: Theme.Icon.add)
            }
        }
        if visibility(.model) == .more, modesTitle != nil {
            Menu { modes() } label: { Label("Model and thinking effort", systemImage: Theme.Icon.effort) }
        }
        if visibility(.dictation) == .more {
            Button(action: micTapped) { Label("Dictate", systemImage: Theme.Icon.dictate) }
        }
        if visibility(.expand) == .more, canEnlarge {
            Button(action: enlarge) { Label("Expand the message box", systemImage: Theme.Icon.expandMessage) }
        }
    }
    #endif

    @ViewBuilder private var plus: some View {
        #if os(iOS)
        if visibility(.openAttachments) != .pinned {
            Menu {
                moreTools
                attach()
            } label: {
                plusFace(Theme.Icon.more)
            }
            .menuStyle(.button)
            .buttonStyle(.plain)
            .accessibilityLabel("More Composer Tools")
            .accessibilityIdentifier("shell-composer-more")
        } else if let openAttach {
            // A tap opens the panel; touch and hold opens the menu (Safari's tabs button, Mail's compose button).
            Menu {
                attach()
                moreTools
            } label: { plusFace() } primaryAction: { openAttach(plusFrame.rect) }
                .menuStyle(.button)
                .buttonStyle(.plain)
                .onGeometryChange(for: CGRect.self) { $0.frame(in: .global) } action: { [plusFrame] in plusFrame.rect = $0 } // perf-ok: kept unobserved (`WindowFrame`), read on a tap
                .accessibilityLabel("Add photo or file")
                .accessibilityIdentifier("shell-composer-add")
        } else {
            plusMenu
        }
        #else
        plusMenu
        #endif
    }

    private var plusMenu: some View {
        Menu {
            attach()
            #if os(iOS)
            moreTools
            #endif
        } label: { plusFace() }
            .menuStyle(.button)
            .buttonStyle(.plain)
            .accessibilityLabel("Add photo or file")
            .accessibilityIdentifier("shell-composer-add")
    }

    private func plusFace(_ symbol: String = Theme.Icon.add) -> some View {
        ThemedIcon(symbol)
            .font(Theme.Font.title)
            .fontWeight(.regular)
            .foregroundStyle(ink)
            .background {
                if presentation == .capsule {
                    Circle().fill(Theme.Fill.well).scaledFrame(width: Theme.Size.wellL, height: Theme.Size.wellL)
                }
            }
            .tapTargetFrame()
            .contentShape(.circle)
    }

    /// The box opening and closing as the keyboard comes and goes: on the iPhone with the keyboard's own spring.
    private var openMotion: Animation {
        #if os(iOS)
        Theme.Motion.keyboard
        #else
        Theme.Motion.layout
        #endif
    }

    private var focusMotion: Animation {
        #if os(iOS)
        Theme.Motion.keyboard
        #else
        Theme.Motion.standard
        #endif
    }

    /// Telegram's motion (send growing in, the quote bar sliding) is the iPhone's and iPad's; the Mac's card keeps its own.
    private var telegramMotion: Bool {
        #if os(iOS)
        true
        #else
        false
        #endif
    }

    private var quoteTransition: AnyTransition { telegramMotion && !reduceMotion ? .composerAccessory : .opacity }

    private var swapMotion: Animation {
        if reduceMotion { return Theme.Motion.composerSwapFade }
        return telegramMotion ? Theme.Motion.composerSwap : Theme.Motion.state
    }

    /// Speech to text into the field (`ComposerMicButton`, shared with an agent's composer); on the iPhone it can also
    /// be held down (`ComposerHoldMic`).
    @ViewBuilder private var mic: some View {
        #if os(iOS)
        ComposerHoldMic(dictation: dictation, text: $text, hold: hold, id: "shell-composer-mic", hints: dictationHints,
                        tap: micTapped, quiet: barOn,
                        idleSymbol: presentation == .capsule && voice == nil ? Theme.Icon.voiceMessage : Theme.Icon.dictate)
        #else
        ComposerMicButton(dictation: dictation, text: $text, id: "shell-composer-mic", hints: dictationHints)
        #endif
    }

    #if os(iOS)
    /// Nothing follows the mic in its row: no voice or stop on the line, no send or send gate in the card.
    private var micEndsRow: Bool { voice == nil && stop == nil && !(expanded && (gate != nil || canSend)) }

    /// The mic tapped: the bar puts ■ where the finger is, so a second tap there stops and sends nothing (#9619). The
    /// order is normally right already (`followMicPlace`); only a tap just after the bar closed changes it here.
    private func micTapped() {
        if barStopLast != micEndsRow { barStopLast = micEndsRow }
        startDictationBar()
    }

    /// The bar's ■ follows the mic's place while the bar is off, so the tap's frame reorders nothing (a reorder there
    /// left a button without a frame for a moment and rebuilt the bar's accessibility). Just after the bar closed it
    /// waits until the bar has gone (`Theme.DictationBar.reorderAfter`), so ■ and ↑ never swap as they fade.
    private func followMicPlace() async {
        guard !barOn, barStopLast != micEndsRow else { return }
        let left = Theme.DictationBar.reorderAfter - Date.now.timeIntervalSince(barClosedAt)
        if left > 0 {
            try? await Task.sleep(for: .seconds(left))
            guard !Task.isCancelled, !barOn else { return }
        }
        barStopLast = micEndsRow
    }
    #endif

    private func stopButton(_ stop: @escaping () -> Void) -> some View {
        ComposerRoundButton.stop(id: "shell-composer-stop") { endDictation(then: stop) }
    }

    /// Round in send's place; beside stop (the agent works) a plain icon like dictation's, so the line keeps one round button.
    private func voiceButton(_ voice: @escaping () -> Void) -> some View {
        ComposerVoiceButton(round: stop == nil, id: "shell-composer-voice", label: voiceLabel ?? String(localized: "Voice Chat"),
                            symbol: presentation == .capsule && stop == nil && !showsMic ? Theme.Icon.voiceMessage : Theme.Icon.voiceChannel) {
            focused.wrappedValue = false
            endDictation(then: voice)
        }
    }

    /// Sends what the field shows: the keyboard's composition confirmed into the draft first (`TypedText`, #2203).
    private func sendTyped() {
        if focused.wrappedValue { TypedText.commitFocused(into: $text) }
        send()
    }

    /// Ends dictation, and a start still asking for permission with it, so nothing writes into the emptied box (#3407).
    private func endDictation(then action: () -> Void) {
        #if os(iOS)
        hold.finish(.cancel, dictation, text: $text, reduceMotion: reduceMotion)
        #endif
        dictation.stop()
        action()
    }
}

extension ShellComposerBar where Top == EmptyView {
    #if os(iOS)
    init(placeholder: String, showsFieldHoldPrompt: Bool = true, text: Binding<String>, selection: Binding<TextSelection?>,
         focused: Binding<Bool>, canSend: Bool, hasAttachments: Bool = false,
         stop: (() -> Void)? = nil, voice: (() -> Void)? = nil, voiceLabel: String? = nil,
         modesTitle: SessionModes.ComposerTitle? = nil, modesDisclosure: Bool = false,
         quotes: Binding<[ContextRef]>? = nil, gate: SendGate? = nil,
         openAttach: ((CGRect) -> Void)? = nil, glows: Bool = false,
         dictationHints: @escaping () -> [String] = { [] },
         dictationRequest: DictationRequest? = nil, takeDictation: ((DictationRequest) -> Bool)? = nil,
         pasteImage: ((UIImage) -> Void)? = nil,
         send: @escaping () -> Void,
         @ViewBuilder attach: @escaping () -> Attach,
         modes: @escaping () -> Modes) {
        self.init(placeholder: placeholder, showsFieldHoldPrompt: showsFieldHoldPrompt, text: text,
                  selection: selection, focused: focused, canSend: canSend,
                  hasAttachments: hasAttachments, stop: stop, voice: voice, voiceLabel: voiceLabel,
                  modesTitle: modesTitle, modesDisclosure: modesDisclosure, quotes: quotes, gate: gate,
                  openAttach: openAttach, glows: glows, dictationHints: dictationHints,
                  dictationRequest: dictationRequest, takeDictation: takeDictation, pasteImage: pasteImage, send: send,
                  attach: attach, modes: modes, top: { EmptyView() })
    }
    #else
    init(placeholder: String, showsFieldHoldPrompt: Bool = true, text: Binding<String>, selection: Binding<TextSelection?>,
         focused: FocusState<Bool>.Binding, canSend: Bool, hasAttachments: Bool = false,
         stop: (() -> Void)? = nil, voice: (() -> Void)? = nil, voiceLabel: String? = nil,
         modesTitle: SessionModes.ComposerTitle? = nil, modesDisclosure: Bool = false,
         quotes: Binding<[ContextRef]>? = nil, gate: SendGate? = nil,
         openAttach: ((CGRect) -> Void)? = nil, glows: Bool = false,
         dictationHints: @escaping () -> [String] = { [] },
         dictationRequest: DictationRequest? = nil, takeDictation: ((DictationRequest) -> Bool)? = nil,
         pasteImage: ((UIImage) -> Void)? = nil,
         send: @escaping () -> Void,
         @ViewBuilder attach: @escaping () -> Attach,
         modes: @escaping () -> Modes) {
        self.init(placeholder: placeholder, showsFieldHoldPrompt: showsFieldHoldPrompt, text: text,
                  selection: selection, focused: focused, canSend: canSend,
                  hasAttachments: hasAttachments, stop: stop, voice: voice, voiceLabel: voiceLabel,
                  modesTitle: modesTitle, modesDisclosure: modesDisclosure, quotes: quotes, gate: gate,
                  openAttach: openAttach, glows: glows, dictationHints: dictationHints,
                  dictationRequest: dictationRequest, takeDictation: takeDictation, pasteImage: pasteImage, send: send,
                  attach: attach, modes: modes, top: { EmptyView() })
    }
    #endif
}

/// Where the composer's model button goes. The menu is made in this body, not the bar's: what making it reads (the
/// session, the launcher's list, the quota, the outbox) is then followed by this view alone, not by the whole bar
/// (#29052). On iOS the button and its menu are drawn in a view graph of their own (`MenuIsland`): the composer and its
/// traits change on every push for its conversation, and each change put the open menu back at its first item, next to
/// the button. visionOS keeps the menu in the page's graph, as before.
private struct ComposerModesSlot<Modes: View & Equatable>: View {
    let title: SessionModes.ComposerTitle
    let disclosure: Bool
    let modes: () -> Modes
    #if os(iOS)
    @Environment(\.composerPlacement) private var placement
    #endif

    var body: some View {
        #if os(iOS)
        let compact = ComposerModelVariant(in: placement) == .compact
        MenuIsland(content: ComposerModesMenu(title: title, disclosure: disclosure, items: modes(), compact: compact))
        #else
        ComposerModesMenu(title: title, disclosure: disclosure, items: modes())
        #endif
    }
}

/// The composer's model button and its menu (`ShellComposerBar`). On iOS it is drawn in a view graph of its own
/// (`MenuIsland`, #29052): the bar runs again on every push for its conversation (a working agent's last line, its time,
/// its steps), and SwiftUI handed the open menu to UIKit again each time, even unchanged, which put it back at its first
/// item, next to the button. Scrolled up from the models toward the effort, it jumped back to the models. Here it is
/// given a new menu only when the button's words or what the menu draws (`items`, Equatable) change, and the traits
/// SwiftUI sets on the island on each of those pushes stop short of it (`MenuIslandController`). `items` reads nothing a
/// push changes in its body: what it draws is handed in, and compared.
struct ComposerModesMenu<Items: View & Equatable>: View, Equatable {
    let title: SessionModes.ComposerTitle
    /// The button shows that the model itself can be changed here (`ShellComposerBar.modesDisclosure`).
    let disclosure: Bool
    let items: Items
    var compact = false

    nonisolated static func == (a: Self, b: Self) -> Bool {
        guard a.title == b.title, a.disclosure == b.disclosure, a.compact == b.compact else { return false }
        return a.items == b.items
    }

    var body: some View {
        Menu { items } label: {
            ComposerModelLabel(title: title, disclosure: disclosure, compact: compact)
        }
        .menuStyle(.button)
        .buttonStyle(.plain)
        .accessibilityLabel("Model and thinking effort")
        .accessibilityValue(title.spoken)
        .accessibilityIdentifier("shell-composer-modes")
    }
}

struct ComposerModelLabel: View {
    let title: SessionModes.ComposerTitle
    let disclosure: Bool
    let compact: Bool
    @Environment(\.buiTheme) private var theme

    var body: some View {
        if compact {
            ThemedIcon(Theme.Icon.model)
                .font(Theme.Font.bodyStrong)
                .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
                .contentShape(.circle)
        } else {
            label
        }
    }

    /// The model button's face, ChatGPT's: the model in the text's ink, a little bold, then the effort in the quieter
    /// ink, a space apart, on one line; a long model name is cut at its end, the effort stays. Its trailing room is the
    /// round button's, so the gap to the mic matches the mic's to send / stop (#1117).
    private var label: some View {
        HStack(spacing: Theme.Space.xs) {
            Text(title.model)
                .font(Theme.Font.secondaryStrong)
                .foregroundStyle(AppStyle.current.usesBeautifulUI ? theme.colors.ink : Color.primary)
                .truncationMode(.tail)
            if let effort = title.effort {
                Text(effort)
                    .font(Theme.Font.secondary)
                    .foregroundStyle(AppStyle.current.usesBeautifulUI ? theme.colors.ink2 : Color.secondary)
                    .fixedSize()
            }
            if disclosure {
                ThemedIcon(Theme.Icon.expand)
                    .font(Theme.Font.label)
                    .foregroundStyle(.secondary)
                    .fixedSize()
                    .accessibilityHidden(true)
            }
            if let change = title.effortChange {
                ThemedIcon(change.symbol)
                    .font(Theme.Font.label)
                    .foregroundStyle(.secondary)
                    .accessibilityHidden(true)
            }
            // Claude Code's ultracode on, or a Codex thread at "ultra" (#1307): read out with the title (`spoken`).
            if title.mark != nil {
                UltracodeMark(font: Theme.Font.labelStrong, spoken: nil).transition(.opacity)
            }
        }
        .animation(UltracodeMark.motion, value: title.mark)
        .lineLimit(1)
        .padding(.leading, Theme.Space.s)
        .padding(.trailing, Theme.Space.xs)
        .scaledFrame(minHeight: Theme.Size.tapTarget)
        .contentShape(.capsule)
    }
}

/// Whether ↑ on the dictation bar sends (`ShellComposerBar`'s): not while the page holds the composer (`sendPaused`, a new
/// conversation's start under way, #31254) or the main conversation cannot answer yet (`gate`), and only with something
/// to send. Not the bar's `canSend`: that was read before the words reached the draft. Not sent, the words stay there.
nonisolated enum DictationSend {
    static func sends(paused: Bool, gated: Bool, text: String, attachments: Bool) -> Bool {
        !paused && !gated && (!text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty || attachments)
    }
}

/// The box's two shapes in one layout (#7278), so + and the mic (voice and stop too) are each one view that moves with
/// the box as it opens and closes, in the box's own motion, rather than one leaving and another arriving. Subviews: the
/// field (with the quotes over it), what sits at the box's leading corner, what sits at its trailing corner. The line: the
/// corners either side of the field, bottom-aligned (an HStack's). The card: the field on top, the corners in a row
/// under it, apart as far as the row allows (an HStack with a spacer between them).
///
/// Reuses cached sizing frames during placement only when the layout parameters, subview structure, and resolved bounds
/// are equivalent (#32104), avoiding duplicate `arrange` passes without returning stale sizes across updates.
struct ComposerBoxLayout: Layout {
    struct Configuration: Equatable {
        var open: Bool
        var spacing: CGFloat
        var rowGap: CGFloat
        var rowLeading: CGFloat
        var rowTrailing: CGFloat
        var rowBottom: CGFloat
    }

    struct SubviewSignature: Equatable {
        var count: Int
        var priorities: [Double]

        init(count: Int, priorities: [Double]) {
            self.count = count
            self.priorities = priorities
        }

        init(_ subviews: Subviews) {
            count = subviews.count
            priorities = subviews.map(\.priority)
        }
    }

    struct CachedArrangement {
        var configuration: Configuration
        var subviews: SubviewSignature
        var proposal: ProposedViewSize
        var size: CGSize
        var frames: [CGRect]
    }

    struct Cache {
        var entries: [CachedArrangement] = []
        var placedSinceLastMeasure = false
        #if DEBUG
        var arrangeCount = 0
        var reuseCount = 0
        #endif

        mutating func invalidate() {
            entries.removeAll(keepingCapacity: true)
            placedSinceLastMeasure = false
        }

        mutating func record(_ entry: CachedArrangement) {
            if let existing = entries.firstIndex(where: { Self.sameProposal($0.proposal, entry.proposal) }) {
                entries.remove(at: existing)
            }
            entries.append(entry)
            if entries.count > 4 {
                entries.removeFirst(entries.count - 4)
            }
        }

        func reusable(for configuration: Configuration, subviews: SubviewSignature,
                      boundsSize: CGSize, proposal: ProposedViewSize) -> CachedArrangement? {
            guard boundsSize.width.isFinite, boundsSize.height.isFinite else { return nil }
            var fallback: CachedArrangement?
            for entry in entries.reversed() {
                guard entry.configuration == configuration,
                      entry.subviews == subviews,
                      abs(entry.size.width - boundsSize.width) <= ComposerBoxLayout.geometryTolerance,
                      abs(entry.size.height - boundsSize.height) <= ComposerBoxLayout.geometryTolerance,
                      Self.constraintsCompatible(entry.proposal, boundsSize: boundsSize, placementProposal: proposal)
                else { continue }
                if Self.sameProposal(entry.proposal, proposal) {
                    return entry
                }
                if fallback == nil {
                    fallback = entry
                }
            }
            return fallback
        }

        private static func constraintsCompatible(_ cached: ProposedViewSize, boundsSize: CGSize,
                                                  placementProposal: ProposedViewSize) -> Bool {
            let widthOK = cached.width.map { abs($0 - boundsSize.width) <= ComposerBoxLayout.geometryTolerance } ?? true
            let heightOK = cached.height.map {
                $0 >= boundsSize.height - ComposerBoxLayout.geometryTolerance || sameDimension($0, placementProposal.height)
            } ?? true
            return widthOK && heightOK
        }

        private static func sameProposal(_ a: ProposedViewSize, _ b: ProposedViewSize) -> Bool {
            sameDimension(a.width, b.width) && sameDimension(a.height, b.height)
        }

        private static func sameDimension(_ a: CGFloat?, _ b: CGFloat?) -> Bool {
            switch (a, b) {
            case (nil, nil): return true
            case let (lhs?, rhs?):
                if lhs.isInfinite && rhs.isInfinite { return lhs == rhs }
                guard lhs.isFinite, rhs.isFinite else { return false }
                return abs(lhs - rhs) <= ComposerBoxLayout.geometryTolerance
            default: return false
            }
        }
    }

    private static let geometryTolerance: CGFloat = 0.001

    /// The card; else the line.
    var open: Bool
    /// Between the field and each corner in the line.
    var spacing: CGFloat
    /// The least room between the corners in the card's row.
    var rowGap: CGFloat
    /// The card's row from the box's leading, trailing and bottom edges.
    var rowLeading: CGFloat
    var rowTrailing: CGFloat
    var rowBottom: CGFloat

    private var configuration: Configuration {
        Configuration(open: open, spacing: spacing, rowGap: rowGap,
                      rowLeading: rowLeading, rowTrailing: rowTrailing, rowBottom: rowBottom)
    }

    func makeCache(subviews: Subviews) -> Cache {
        Cache()
    }

    func updateCache(_ cache: inout Cache, subviews: Subviews) {
        cache.invalidate()
    }

    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache: inout Cache) -> CGSize {
        #if DEBUG || PERF_SIGNPOST
        ChatBaseline.count("proposal")
        #endif
        if cache.placedSinceLastMeasure {
            cache.invalidate()
        }
        let arranged = arrange(proposal, subviews)
        #if DEBUG
        cache.arrangeCount += 1
        #endif
        cache.record(CachedArrangement(
            configuration: configuration,
            subviews: SubviewSignature(subviews),
            proposal: proposal,
            size: arranged.size,
            frames: arranged.frames
        ))
        return arranged.size
    }

    func placeSubviews(in bounds: CGRect, proposal: ProposedViewSize, subviews: Subviews, cache: inout Cache) {
        #if DEBUG || PERF_SIGNPOST
        ChatBaseline.count("placement")
        #endif
        cache.placedSinceLastMeasure = true
        let config = configuration
        let signature = SubviewSignature(subviews)
        let frames: [CGRect]
        if let cached = cache.reusable(for: config, subviews: signature, boundsSize: bounds.size, proposal: proposal) {
            #if DEBUG
            cache.reuseCount += 1
            #endif
            frames = cached.frames
        } else {
            let boundsProposal = ProposedViewSize(bounds.size)
            let arranged = arrange(boundsProposal, subviews)
            #if DEBUG
            cache.arrangeCount += 1
            #endif
            cache.record(CachedArrangement(
                configuration: config,
                subviews: signature,
                proposal: boundsProposal,
                size: arranged.size,
                frames: arranged.frames
            ))
            frames = arranged.frames
        }
        for (subview, frame) in zip(subviews, frames) {
            subview.place(at: CGPoint(x: bounds.minX + frame.minX, y: bounds.minY + frame.minY), proposal: ProposedViewSize(frame.size))
        }
    }

    /// The box's size and the frames of the field, the leading corner and the trailing corner, from the box's top left.
    private func arrange(_ proposal: ProposedViewSize, _ subviews: Subviews) -> (size: CGSize, frames: [CGRect]) {
        guard subviews.count == 3 else { return (.zero, []) }
        let field = subviews[0], leading = subviews[1], trailing = subviews[2]
        let lead = leading.sizeThatFits(.unspecified)
        if open {
            let width = proposal.width ?? rowLeading + lead.width + rowGap + trailing.sizeThatFits(.unspecified).width + rowTrailing
            let trail = trailing.sizeThatFits(ProposedViewSize(width: max(0, width - rowLeading - lead.width - rowGap - rowTrailing), height: nil))
            let row = max(lead.height, trail.height)
            #if DEBUG || PERF_SIGNPOST
            ChatBaseline.count("fieldFit")
            #endif
            let top = field.sizeThatFits(ProposedViewSize(width: width, height: proposal.height.map { max(0, $0 - row - rowBottom) }))
            let middle = top.height + row / 2
            return (CGSize(width: width, height: top.height + row + rowBottom), [
                CGRect(x: 0, y: 0, width: width, height: top.height),
                CGRect(x: rowLeading, y: middle - lead.height / 2, width: lead.width, height: lead.height),
                CGRect(x: width - rowTrailing - trail.width, y: middle - trail.height / 2, width: trail.width, height: trail.height),
            ])
        }
        let trail = trailing.sizeThatFits(.unspecified)
        let sides = lead.width + spacing + spacing + trail.width
        let room = proposal.width.map { max(0, $0 - sides) }
        #if DEBUG || PERF_SIGNPOST
        ChatBaseline.count("fieldFit")
        #endif
        let line = field.sizeThatFits(ProposedViewSize(width: room, height: proposal.height))
        let width = proposal.width ?? sides + line.width
        let height = max(lead.height, line.height, trail.height)
        return (CGSize(width: width, height: height), [
            CGRect(x: lead.width + spacing, y: height - line.height, width: room ?? line.width, height: line.height),
            CGRect(x: 0, y: height - lead.height, width: lead.width, height: lead.height),
            CGRect(x: width - trail.width, y: height - trail.height, width: trail.width, height: trail.height),
        ])
    }
}

/// The composer's surface: the white card with its stroke and shadow, or in the BeautifulUI style its raised surface.
/// `glass` is for what floats over a chat's messages (the shell composer, and the voice bar that takes its place in a call,
/// docs/assistant/voice.md 6.2): Liquid Glass in the glass styles. Everything else that wears the composer's shape (search,
/// the attach and image sheets, the meeting question, the held mic's card) keeps the solid card, so nothing under it reads
/// through: the held mic's card covers the composer's own stop and send (#28095).
///
/// `flat` (the shell composer while it has the docked keyboard, #28160): the glass is switched off and the card is the
/// composer's fill and hairline with no shadow. With the docked keyboard up the list rests at its newest message and a
/// scroll dismisses the keyboard, so nothing is ever behind the glass: all it drew was a frosted plate and the system's
/// shadow, a gray halo out to the screen's edges and down into the keyboard, the whole reading as a masked bottom bar.
/// Focus alone is not enough (#28217): on iPad the field keeps focus under a hardware or floating keyboard, which
/// `KeyboardState` counts as down, the page keeps its height and messages still scroll behind the glass.
struct ComposerSurface: ViewModifier {
    var glass = false
    var flat = false

    func body(content: Content) -> some View {
        let shape = RoundedRectangle(cornerRadius: Theme.Shell.composerRadius, style: .continuous)
        if AppStyle.current.usesBeautifulUI {
            content.buiSurface(radius: Theme.Shell.composerRadius, elevation: .raised)
        } else if glass, StyleSpec.current.usesGlass {
            // The token rounds the single line into a capsule and gives taller cards (including queue banners) room.
            // The fill and stroke fade rather than come and go, and the glass is switched off rather than left out: a
            // different view tree would remake the text field inside and drop its focus as it is taken.
            content
                .background { shape.fill(Theme.Shell.composer).opacity(flat ? 1 : 0) }
                .overlay { shape.strokeBorder(Theme.Shell.composerStroke, lineWidth: Theme.Size.hairline).opacity(flat ? 1 : 0) }
                .surface(flat: flat, in: shape)
        } else {
            content
                .background {
                    shape
                        .fill(Theme.Shell.composer)
                        .shadow(color: .black.opacity(0.08), radius: 12, y: 4)
                }
                .overlay {
                    shape
                        .strokeBorder(Theme.Shell.composerStroke, lineWidth: Theme.Size.hairline)
                }
        }
    }
}

#if os(iOS)
/// The composer's full page (#3167, ChatGPT's): the same draft and cursor as the box (`text`, `selection` are the
/// caller's, `model.drafts` stays the one copy), its quotes on top, Collapse and Send in the bar. Photos and files stay in the
/// composer under the sheet and go with the message all the same.
private struct ComposerPageEditor: View {
    var placeholder: String
    @Binding var text: String
    /// The caller's cursor: the page's own starts from it, takes it again when something moved it (a file's path
    /// inserted) and gives it back as the page goes down. Bound straight to it, every keystroke's cursor went round
    /// through the caller's view and came back late: a letter now and then went missing (iPad, both styles).
    @Binding var selection: TextSelection?
    /// Bumped when something asked the box for the keyboard: the page takes it.
    var focusRequest: Int
    var canSend: Bool
    var stop: (() -> Void)?
    var quotes: Binding<[ContextRef]>?
    var collapse: () -> Void
    var send: () -> Void
    @FocusState private var focused: Bool
    /// Sent once: a second tap or ⌘⏎ before the page is gone does not send again.
    @State private var sent = false
    @State private var cursor: TextSelection?
    /// The caller's cursor as the page took it: moved since, someone else put it somewhere.
    @State private var taken: TextSelection?
    @Environment(\.buiTheme) private var theme

    private var ink: Color { ComposerInk.icon(theme) }

    private var controls: some View {
        HStack(spacing: Theme.Space.xs) {
            // The way back to the box first, at the leading corner, as every presented page's way out (#9653).
            Button {
                commitTypedAndSelection()
                collapse()
            } label: {
                ThemedIcon(Theme.Icon.collapseMessage)
                    .font(Theme.Font.secondary)
                    .foregroundStyle(ink)
                    .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
                    .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .accessibilityLabel("Collapse the message box")
            .accessibilityIdentifier("composer-page-collapse")
            Spacer(minLength: Theme.Space.s)
            if focused {
                Button(action: dismissPageKeyboard) {
                    ThemedIcon(Theme.Icon.dismissKeyboard)
                        .font(Theme.Font.secondary)
                        .foregroundStyle(ink)
                        .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
                        .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .accessibilityLabel("Hide Keyboard")
                .accessibilityIdentifier("composer-page-dismiss-keyboard")
            }
        }
        .fixedSize(horizontal: false, vertical: true)
        .padding(.horizontal, Theme.Space.l)
        .padding(.top, Theme.Space.s)
    }

    var body: some View {
        NavigationStack {
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                controls
                if let quotes, !quotes.wrappedValue.isEmpty {
                    QuoteBar(refs: quotes)
                        .padding(.horizontal, Theme.Space.l)
                        .accessibilityIdentifier("composer-page-quotes")
                }
                TextEditor(text: $text, selection: $cursor.fitting($text))
                    .readingContent()
                    .font(Theme.Font.body)
                    .focused($focused)
                    .scrollContentBackground(.hidden)
                    .accessibilityIdentifier("composer-page-field") // on the editor, not over its placeholder (#7632)
                    .overlay(alignment: .topLeading) {
                        if text.isEmpty {
                            // Where the text view's first line starts: its inset, then its line padding.
                            Text(placeholder)
                                .font(Theme.Font.body)
                                .foregroundStyle(.tertiary)
                                .padding(.top, Theme.Space.s)
                                .padding(.leading, Theme.Space.xs + Theme.Space.xxs)
                                .allowsHitTesting(false)
                                .accessibilityHidden(true)
                        }
                    }
                    .padding(.horizontal, Theme.Space.m)
                    .shellScaled() // the box's type size, a size up
                    .accessibilityLabel(placeholder)
                HStack {
                    Spacer()
                    if !canSend, let stop {
                        ComposerRoundButton.stop(id: "composer-page-stop", stop)
                    } else {
                        ComposerRoundButton(symbol: Theme.Icon.send, label: String(localized: "Send"), id: "composer-page-send", action: sendOnce)
                            .keyboardShortcut(.return, modifiers: .command)
                            .disabled(!canSend)
                    }
                }
                .fixedSize(horizontal: false, vertical: true)
                .padding(.horizontal, Theme.Space.l)
                .padding(.vertical, Theme.Space.s)
            }
            .frame(maxWidth: ChatView.readableWidth) // an iPad's page: the conversation's measure, not the window's
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .top)
            .themedPage()
            .toolbar(.hidden, for: .navigationBar)
        }
        .onAppear {
            cursor = selection ?? TextSelection(insertionPoint: text.endIndex)
            taken = selection
            focused = true
        }
        .onChange(of: focusRequest) {
            if selection != taken { // where the caller put it (after an inserted path); not for a bare ⌘I
                cursor = selection
                taken = selection
            }
            focused = true
        }
        // A swipe down, or the page going away under it (another conversation, the tree swapped): what the keyboard
        // is still composing stays in the draft. Not after a send: the text view could still hold the sent text.
        .onDisappear {
            guard !sent else { return }
            commitTypedAndSelection()
        }
    }

    private func sendOnce() {
        guard !sent else { return }
        sent = true
        commitTyped()
        cursor = nil
        send()
    }

    /// The keyboard's composition confirmed into the draft (`TypedText`, #2203); only while the page's editor has the
    /// keyboard, never another text field's text.
    private func commitTyped() {
        if focused { TypedText.commitFocused(into: $text) }
    }

    /// Commits any marked text and carries the page's cursor back to the box in the draft's own string encoding.
    private func commitTypedAndSelection() {
        if focused, let view = FirstResponder.current as? UITextView {
            TypedText.commit(view, into: $text)
            let current = text
            if let fitted = cursor?.fitting(current) {
                selection = fitted
            } else if let converted = BoundedComposerSelection.textSelection(from: view.selectedRange, in: current) {
                cursor = converted
                selection = converted
            }
            return
        }
        commitTyped()
        if let fitted = cursor?.fitting(text) {
            selection = fitted
        }
    }

    private func dismissPageKeyboard() {
        Haptics.tap()
        commitTyped()
        focused = false
        Keyboard.dismiss()
    }
}
#endif

#if DEBUG && os(iOS)
/// `probe.composer-lines` (`-probes YES`): whether the focused text view cuts a line at its top or its foot, for a test
/// that the composer shows whole lines while typing (#3703). Read from the text's line fragments (TextKit 2 only:
/// asking a TextKit 2 view for its layout manager would turn it into a TextKit 1 one).
private struct ComposerLinesProbe: View {
    static let enabled = UserDefaults.standard.bool(forKey: "probeComposerWholeLines")
    var maximumLines: Int
    var viewport: CGFloat
    var line: CGFloat
    @State private var lines = ComposerLines()

    var body: some View {
        Color.clear
            .scaledFrame(width: Theme.Size.nonvisualProbe, height: Theme.Size.nonvisualProbe)
            .task {
                while !Task.isCancelled {
                    if let view = FirstResponder.current as? UITextView, let read = ComposerLines(view) { lines = read }
                    try? await Task.sleep(for: .milliseconds(300))
                }
            }
            .screenProbe("composer-lines", lines.sized(maximumLines: maximumLines, viewport: viewport, line: line))
    }
}

struct ComposerLines: Encodable, Equatable {
    /// Lines of text, and whether one is cut by the text view's top or foot edge (part of it shows, part does not).
    var count = 0
    var cutTop = false
    var cutFoot = false
    var visible = 0.0
    var offset = 0.0
    /// What the box was sized by: its line limit, the height it measured above the keyboard, a line's height.
    var maximumLines = 0
    var viewport = 0.0
    var line = 0.0

    init() {}

    func sized(maximumLines: Int, viewport: CGFloat, line: CGFloat) -> ComposerLines {
        var sized = self
        sized.maximumLines = maximumLines
        sized.viewport = viewport.rounded()
        sized.line = line.rounded()
        return sized
    }

    @MainActor init?(_ view: UITextView) {
        guard let layout = view.textLayoutManager, let range = layout.textContentManager?.documentRange else { return nil }
        layout.ensureLayout(for: range)
        var lines: [CGRect] = []
        layout.enumerateTextLayoutFragments(from: range.location, options: [.ensuresLayout]) { fragment in
            let origin = fragment.layoutFragmentFrame.origin
            for line in fragment.textLineFragments {
                lines.append(line.typographicBounds.offsetBy(dx: origin.x, dy: origin.y))
            }
            return true
        }
        // What the view's bounds show (it clips to them), in the text container's coordinates.
        let container = view.textContainerInset
        let top = view.contentOffset.y - container.top
        let foot = view.contentOffset.y + view.bounds.height - container.top
        count = lines.count
        // Cut: more than a quarter of the line on each side of the edge. A sliver of a line's leading past the edge (a
        // scroll to the caret leaves a few points) shows no glyph.
        func cut(_ line: CGRect, at edge: CGFloat) -> Bool {
            let quarter = line.height / 4
            return edge - line.minY > quarter && line.maxY - edge > quarter
        }
        cutTop = lines.contains { cut($0, at: top) }
        cutFoot = lines.contains { cut($0, at: foot) }
        visible = (foot - top).rounded()
        offset = top.rounded()
    }
}
#endif

#if os(iOS)
/// A view's frame in the window, for an action to read when it runs. Not observed: writing it draws nothing again.
@MainActor final class WindowFrame {
    var rect: CGRect = .zero
}
#endif

#if os(iOS)
/// What the dictation bar's order follows (`ShellComposerBar.followMicPlace`).
private struct DictationBarOrder: Hashable {
    var micEndsRow: Bool
    var barOn: Bool
}
#endif

extension EnvironmentValues {
    @Entry var composerPlacement: UIPlacementProjection? = nil
    /// A list over the composer that takes a hardware keyboard's ↑ ↓ Return, Tab and Escape (the @ list's
    /// `MentionMenuKeys`), set only while it is up: the field hands it those keys first, and Return Key Sends waits.
    @Entry var composerListKeys: ComposerListKeys? = nil
}
