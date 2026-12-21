import BeautifulUI
import MarkdownUI
import PersonaKit
import SwiftUI
import PersonaWire

extension InteractionKind {
    var title: String {
        switch self {
        case .question: String(localized: "Persona Has a Question")
        case .plan: String(localized: "Plan Awaiting Approval")
        case .permission: String(localized: "Waiting for Your Approval")
        case .screen: String(localized: "Needs Your Answer")
        case .elicitation: String(localized: "MCP Request")
        }
    }

    var symbol: String {
        switch self {
        case .question: Theme.Icon.questionFilled
        case .plan: Theme.Icon.planFilled
        case .permission: Theme.Icon.waitsForYou
        case .screen: Theme.Icon.terminalFilled
        case .elicitation: Theme.Icon.mcpForm
        }
    }
}

extension Interaction {
    /// The assistant asks through its ask_user tool: it is Persona asking, not a Claude Code agent; a Codex card names
    /// Codex.
    var title: String { title(session: nil) }

    /// `title`, its agent named as `session`'s row names it where the card names only the engine that runs it
    /// (`agentName(session:)`, #8144).
    func title(session: Session?) -> String {
        if isWebPublish {
            return webPublishPayload?.targetArtifactID != nil
                ? String(localized: "Update Published Page [Web Publishing]")
                : String(localized: "Publish Web Page [Web Publishing]")
        }
        if isSessionReview { return String(localized: "Independent Review") }
        if Supervision.tool(toolName, input: toolInput) == "ask_user" { return String(localized: "Persona Has a Question") }
        if isSecretRun { return secretRunTitle }
        if isSecretHandoff {
            let request = SecretHandoffRequest(toolInput)
            if request.isAppFill { return String(localized: "Fill Passwords Into an App?") }
            if request.isFill { return String(localized: "Fill Passwords Into a Website?") }
        }
        if kind == .elicitation {
            return elicitation?.isURL == true ? String(localized: "MCP Link Needs You") : String(localized: "MCP Form Needs You")
        }
        if let name = agentName(session: session) {
            switch kind {
            case .question: return String(localized: "\(name) Has a Question")
            case .permission: return String(localized: "\(name) Is Waiting for Your Approval")
            default: break
            }
        }
        // Claude Code's own question tool, from a card that names no other agent (#24745): Claude asks, not Persona,
        // whose questions are its ask_user and its manager's cards (persona_triage, persona_tool_loop, a follow-up).
        if kind == .question, agent == "claude" || toolName == Self.claudeQuestionTool {
            return String(localized: "Claude Has a Question")
        }
        return kind.title
    }

    /// Claude Code's tool for asking the user (`AskUserQuestion`).
    static let claudeQuestionTool = "AskUserQuestion"

    /// The one post-plan mode the card may approve (#3784). Absent, empty, `plan`, and unknown modes keep the legacy choices.
    var recordedPlanThen: String? {
        switch planThen {
        case "default", "acceptEdits", "auto", "bypassPermissions": planThen
        default: nil
        }
    }

    /// Whether the card offers Always: as the manager says where it does (`alwaysHonored`, #3590: its own cards keep
    /// nothing), else on a conversation's card, and on another agent's (Codex) only when it says what always allows.
    /// Outbound cards with sender options or voice-lint hard blocks never offer Always.
    var offersAlways: Bool {
        if hasSenderOptions || hasVoiceLintHardBlocks { return false }
        if let alwaysHonored { return alwaysHonored }
        if agentName != nil { return !(alwaysLabel ?? "").isEmpty }
        return sessionID != ""
    }

    /// The card's symbol: its kind's, a link for an MCP link, or a globe for web publishing.
    var symbol: String {
        if isWebPublish { return Theme.Icon.web }
        return kind == .elicitation && elicitation?.isURL == true ? Theme.Icon.link : kind.symbol
    }

    /// Describe the actual remembered rule, not just the command or file in this request. A shell grant is the whole
    /// tool (`tool:Bash`) for the conversation with no read-only narrowing, so its caption says it reaches every later
    /// command, ones that change or delete files included (#28030, matching the web's `always_scope_commands`).
    var alwaysScopeDetail: String? {
        if let alwaysLabel, !alwaysLabel.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty { return alwaysLabel }
        let keys = alwaysKeys ?? []
        guard agentName == nil || !keys.isEmpty else { return nil }
        if !keys.isEmpty, keys.allSatisfy({ $0.hasPrefix("tool:Read(") && $0.hasSuffix("/**)") }) {
            return String(localized: "All reads in this directory in this conversation")
        }
        if !keys.isEmpty, keys.allSatisfy({ $0.hasPrefix("tool:Edit(") && $0.hasSuffix("/**)") }) {
            return String(localized: "All file edits in this directory in this conversation")
        }
        if keys.isEmpty || keys.allSatisfy({ $0 == "tool:" + (toolName ?? "") }) {
            if toolName == "Bash" {
                return String(localized: "Every shell command in this conversation, not only this one — including later commands that change or delete files")
            }
            return String(localized: "All uses of this tool in this conversation")
        }
        return String(localized: "The approved scope remains allowed in this conversation")
    }

    /// The agent's name on a card not from Claude Code: one the node read off a Codex / TRAE CLI TUI, or an agent
    /// runtime's own ("DSH", the hub's agent_label; docs/integrations/runtimes.md). Nil for Claude's.
    var agentName: String? {
        switch agent {
        case "codex": "Codex"
        case "traex", "traecli", "trae-cli": Session.traeCLIName
        case MachineEngine.paseo.rawValue where agentLabelHint.map(Session.isTraeCLIName) == true: Session.traeCLIName
        case nil, "", "claude": nil
        default: agentLabelHint ?? agent
        }
    }

    /// The card names only the engine that runs its agent, not the provider (`Session.namesOnlyEngine`): a Paseo card
    /// with no label of its own, or the node's "Paseo", which a node gave every card of a provider other than Claude
    /// Code before its rows' labels reached the cards (#8142). Its session's row says who answers.
    var namesOnlyEngine: Bool { Session.namesOnlyEngine(agent: agent, label: agentLabelHint) }

    /// `agentName`, with the provider's name from `session`'s row where the card names only the engine (#8144): a Paseo
    /// card asks "Tell Grok what to do instead", never Paseo. A card that carries its provider's label keeps it.
    func agentName(session: Session?) -> String? {
        guard let name = agentName else { return nil }
        guard namesOnlyEngine, let session else { return name }
        return session.agentLabel
    }
}

/// Compact card on the chat list: enough context plus one-tap answers for simple questions. A terminal dialog
/// reads like the chat's panel: its question, the command it is about, its options as quick answers.
struct InteractionPreviewCard: View {
    @Environment(AppModel.self) private var model
    var interaction: Interaction
    /// Its machine's name and its agent's label ("Claude", "Codex"): given, not read here. The Agents list holds what
    /// it shows still while it is scrolled (`AgentsFeed`); a card reading them itself was drawn again with every
    /// push, measured itself anew, and the list moved under the finger.
    var machine: String?
    var agentLabel = "Claude"
    /// The list's cell is the card (same width and corners as the agents' rows): no chrome of its own.
    var inCell = false
    /// Under its session's first card in the Agents list (`AgentsNeedsYou`), a card does not repeat the session's place.
    var showsPlace = true
    /// Optional promoted herdr tab name override when `use_herdr_tab_name` is on (#13899).
    var sessionTitleOverride: String? = nil
    var open: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            if interaction.contextView != nil || interaction.hasQuestionBody {
                Button(action: open) { previewHeader }
                    .buttonStyle(.plain)
            } else {
                previewHeader
            }
            if interaction.kind == .question, let question = interaction.questions?.first,
               let preview = QuestionBodyPreview(question: question) {
                preview.id(question.id)
            }
            if let context = interaction.contextView {
                QuestionContextEvidence(context: context).id(interaction.uid)
            }
            quickActions.disabled(interaction.answerDeliveryState?.blocksAnswer == true)
            if let delivery = interaction.answerDeliveryState {
                AnswerDeliveryRow(delivery: delivery)
            }
        }
        .modifier(PreviewChrome(on: !inCell))
        .contentShape(.rect)
        .gesture(TapGesture().onEnded { _ in open() }, isEnabled: interaction.contextView == nil && !interaction.hasQuestionBody)
    }

    private var previewHeader: some View {
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            HStack(spacing: Theme.Space.s) {
                ThemedIcon(interaction.symbol)
                    .foregroundStyle(StatusPalette.needsYou.dot)
                    .scaledFrame(width: Theme.Size.icon) // one column: the titles line up card to card
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Text(title).font(Theme.Font.heading).lineLimit(2) // a row title may wrap; the buttons below never do
                    if showsPlace {
                        Text(interaction.placeLine(machine: machine, sessionTitleOverride: sessionTitleOverride))
                            .font(Theme.Font.label)
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                    }
                }
                Spacer()
                ThemedIcon(Theme.Icon.disclosure).font(Theme.Font.labelStrong).foregroundStyle(.tertiary)
            }
            if !summary.isEmpty {
                Text(summary)
                    .font(Theme.Font.body).lineHeight(.body)
                    .lineLimit(3)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .modifier(UnderTitle())
            }
            if let detail, !detail.isEmpty {
                Text(detail)
                    .font(Theme.Font.code)
                    .foregroundStyle(.secondary)
                    .lineLimit(3)
                    .padding(Theme.Space.s)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
                    .modifier(UnderTitle())
            }
        }
        .contentShape(.rect)
    }

    /// The Mac: the summary and the command under the title, on its leading edge (after the icon's column), as a list
    /// row's lines sit under its title (#2318). iOS: on the card's edge, as it always was.
    private struct UnderTitle: ViewModifier {
        func body(content: Content) -> some View {
            content
        }
    }

    private struct PreviewChrome: ViewModifier {
        var on: Bool
        func body(content: Content) -> some View {
            if on { content.card() } else { content.padding(.vertical, Theme.Space.xs) }
        }
    }

    /// A terminal dialog that reads as a question is titled like one (as in the chat's panel); a command's permission
    /// prompt as the permission card is (#5266).
    private var title: String {
        if interaction.heldMessage != nil { return HeldMessage.kicker } // a held message (#25971): the web's kicker
        if interaction.kind == .screen, let d = interaction.screenDialog {
            return d.commandAsk != nil ? String(localized: "\(agentLabel) Is Waiting for Your Approval") : String(localized: "\(agentLabel) Has a Question")
        }
        return interaction.title
    }

    /// Under the summary, in code type: the command a terminal dialog is about, or (no dialog read) the last lines
    /// the terminal shows.
    private var detail: String? {
        guard interaction.kind == .screen else { return nil }
        if let held = interaction.heldMessage { return held.text.isEmpty ? nil : held.text }
        if let d = interaction.screenDialog {
            if let ask = d.commandAsk { return ask.command }
            return d.detail.map { ScreenParser.plainLines($0, max: 3) }
        }
        return ScreenParser.waitingOn(interaction.screen ?? "")
    }

    private var summary: String { interaction.heldMessage?.title ?? interaction.askLine(includeToolName: true) ?? "" }

    @ViewBuilder private var quickActions: some View {
        // A card its task's supervisor holds is not the user's to answer: no buttons, a line saying who has it.
        if !interaction.answerableHere {
            SupervisorHeldNote(compact: true).modifier(UnderTitle())
        } else {
            quickAnswers
        }
    }

    @ViewBuilder private var quickAnswers: some View {
        switch interaction.kind {
        case .question:
            if interaction.isWebPublish || interaction.hasQuestionBody {
                Button { open() } label: {
                    Text("Open to Review").lineLimit(1)
                }
                .themedButton(prominent: true)
            } else if !interaction.isSessionReview, let qs = interaction.questions, qs.count == 1, let q = qs.first, !q.multiSelect, q.options.count <= 4 {
                FlowButtons(labels: q.options.map(\.label)) { label in
                    Task { await model.resolve(interaction, Resolution(answers: [q.question: label])) }
                }
            }
        case .permission:
            if interaction.requiresInput {
                Button { open() } label: {
                    Text(interaction.requiresFieldInput ? String(localized: "Open to Fill In") : String(localized: "Open to Review")).lineLimit(1)
                }
                .themedButton(prominent: true)
            } else {
                HStack {
                    Button(interaction.agentName == nil ? String(localized: "Allow [Notification Actions ce7ef2]") : String(localized: "Approve [Interaction Views 905819]")) { Task { await model.resolve(interaction, Resolution(allow: true)) } }
                        .themedButton(prominent: true)
                    Button("Deny") { Task { await model.resolve(interaction, Resolution(allow: false)) } }
                        .themedButton()
                }
                .controlSize(.small)
            }
        case .screen:
            // Only when the hub read the dialog too (it checks the screen before pressing the key).
            if let held = interaction.heldMessage {
                // A held message (#25971): only its own Deliver and Don't Deliver, and neither when a key is unknown.
                if held.pressable, let deliver = held.held.deliver, let deny = held.held.deny {
                    HStack {
                        Button(String(localized: "Deliver [Held Message]")) { Task { await model.resolve(interaction, Resolution(option: deliver)) } }
                            .themedButton(prominent: true)
                        Button(String(localized: "Don't Deliver [Held Message]")) { Task { await model.resolve(interaction, Resolution(option: deny)) } }
                            .themedButton()
                    }
                    .controlSize(.small)
                }
            } else if interaction.dialog != nil, let d = interaction.screenDialog, let pair = d.allowDeny {
                // A command's Yes / No (#5266): Deny and Allow, as on a permission card.
                HStack {
                    Button(String(localized: "Allow [Notification Actions ce7ef2]")) { Task { await model.resolve(interaction, Resolution(option: pair.allow.key)) } }
                        .themedButton(prominent: true)
                    Button("Deny") { Task { await model.resolve(interaction, Resolution(option: pair.deny.key)) } }
                        .themedButton()
                }
                .controlSize(.small)
            } else if interaction.dialog != nil, let d = interaction.screenDialog {
                // Every plain option: a length cap here silently dropped options whose labels ran long — wrapped
                // terminal rows rejoin into one label, and a "(Recommended)" suffix (drawn as the Recommended chip, not
                // words) pushed the first option over most often — and the row still looked complete (#1069).
                // Long labels scroll in the row, single-line, as the hook path's already do.
                let plain = d.options.filter { $0.kind == .plain }
                if !d.multi, (1...4).contains(plain.count) { // several ticks go together: in the full card
                    FlowButtons(labels: plain.map(\.label)) { label in
                        guard let opt = plain.first(where: { $0.label == label }) else { return }
                        Task { await model.resolve(interaction, Resolution(option: opt.key)) }
                    }
                }
            }
        default:
            EmptyView()
        }
    }
}

/// What a card its task's supervisor holds shows in place of its answers (`Interaction.supervisorHeld`): the supervisor
/// has it, and it reaches the user only once the supervisor passes it up. Read-only: nothing here answers it.
/// `compact`: the title line alone, under a list's card.
struct SupervisorHeldNote: View {
    var compact = false

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
            ThemedIcon(Theme.Icon.view)
                .font(Theme.Font.captionStrong)
                .foregroundStyle(.secondary)
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Text("Supervisor is handling this")
                    .font(Theme.Font.captionStrong)
                if !compact {
                    Text("This went to its task's supervisor first. It comes to you only if the supervisor passes it up.")
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
            Spacer(minLength: 0)
        }
        .padding(compact ? Theme.Space.s : Theme.Space.m)
        .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("interaction.supervisor-held")
    }
}

struct FlowButtons: View {
    var labels: [String]
    var action: (String) -> Void

    var body: some View {
        ScrollView(.horizontal, showsIndicators: false) {
            HStack(spacing: Theme.Space.s) {
                ForEach(labels, id: \.self) { label in
                    let (text, recommended) = QuestionForm.display(label)
                    Button { action(label) } label: {
                        HStack(spacing: Theme.Space.sm) {
                            Text(text).lineLimit(1)
                            if recommended { RecommendedTag() }
                        }
                    }
                    .themedButton()
                    .controlSize(.small)
                    .accessibilityLabel(text + (recommended ? String(localized: ", recommended", comment: "Accessibility suffix: the recommended option") : ""))
                }
            }
        }
        .scrollClipDisabled()
    }
}

/// 「推荐」 beside the option Claude suggests ("… (Recommended)", `QuestionForm.display`): the question panel, the
/// terminal dialog and the quick answers on the Agents card draw the same tag, in the AI's color (it is Claude's
/// suggestion; the accent would read as something to tap).
struct RecommendedTag: View {
    var body: some View { Chip(text: String(localized: "Recommended"), look: .tint(Theme.ai)) }
}

/// Set by a card's form while a field in it has the keyboard (on a Mac, the focus) and the form ends with what the
/// field is for (the password card's Run and Decline): the card keeps that end in sight, also as the keyboard takes
/// the page's room (#1581).
/// How many of a question card's questions are not answered yet, as its form counts them (#9392): the card's folded line
/// says it. Nil: the form does not count (BeautifulUI's card holds its answers itself).
struct QuestionsLeft: PreferenceKey {
    static let defaultValue: Int? = nil
    static func reduce(value: inout Int?, nextValue: () -> Int?) { value = nextValue() ?? value }
}

/// Where each pending card's message is in the chat, for its View in Chat (#9392): the chat finds them and keeps this
/// up to date; a card reads only its own. A class, so the environment holding it never changes and redraws no card.
@Observable final class CardSources {
    /// The message each card is about (the item's id), by the card's interaction id.
    var items: [String: String] = [:]
    /// Brings the chat to that message.
    @ObservationIgnored var open: ((String) -> Void)?

    /// What View in Chat does for the card, or nil where the chat has not found its message.
    func opener(for interaction: String) -> (() -> Void)? {
        guard let item = items[interaction], let open else { return nil }
        return { open(item) }
    }
}

extension EnvironmentValues {
    /// The chat's `CardSources`; nil outside a chat (a card in a sheet), where a card has no View in Chat.
    @Entry var cardSources: CardSources? = nil
}

struct CardFormKeepsEnd: PreferenceKey {
    static let defaultValue = false
    static func reduce(value: inout Bool, nextValue: () -> Bool) { value = value || nextValue() }
}

/// Full interaction UI pinned above the composer in a chat. Capped in height (scrolls inside) and collapsible,
/// so a long question never hides the conversation it is about.
struct InteractionPanel: View {
    @Environment(AppModel.self) private var model
    var interaction: Interaction
    /// Whose card it is when it is not the chat's own session's: a side session's card in its parent's chat (#7944).
    var from: String? = nil
    @Environment(\.cardLocalOnly) private var localOnly
    @State private var collapsed = false
    @State private var formHeight: CGFloat = 0
    /// What the page has (PendingCards measures it): the form's cap. Not `containerRelativeFrame`: inside the cards'
    /// scroll area the container is that area, and every card cut itself off at half of it (#926).
    @Environment(\.cardRoom) private var room
    @Environment(\.cardFits) private var fits
    @Environment(\.cardArea) private var area
    /// A lone question card that may grow past half the page (`PendingCards.growsAlone`, #6277): the area is its only cap.
    @Environment(\.cardTakesArea) private var takesArea
    /// The header row's height: with the card's margins, what of `fits` the form may not have.
    @State private var headerHeight: CGFloat = 0
    /// The plan full screen. Its button sits in this header: floating over the plan it covered the last line.
    @State private var showFullPlan = false
    /// The form asks to keep its end in sight (`CardFormKeepsEnd`), and where its scroll area is.
    @State private var keepsEnd = false
    @State private var formPosition = ScrollPosition(edge: .top)
    /// The suggested rule's line under the form (#5802) while it is drawn: what of the card the form may not have.
    @State private var suggestionHeight: CGFloat = 0
    @State private var deliveryHeight: CGFloat = 0
    /// The questions not answered yet in a question card of several (`QuestionsLeft`): the folded line says how many.
    @State private var questionsLeft: Int?
    /// The message the card is about, where the chat can find it (#9392): View in Chat goes there.
    @Environment(\.cardSources) private var sources
    /// Its container lets the user size it (#12306): the grabber on its top edge.
    @Environment(\.cardResize) private var resize
    /// The question's Skip, in the title row's ⋯ (#12306, #24224).
    @State private var headerSkip: HeaderSkip?
    /// The card is the assistant's pager's (#12831): its fold and View in Chat collapse the pager.
    @Environment(\.cardDock) private var dock
    /// Hand back under the card's body, while it is drawn: what of the card the form may not have.
    @State private var handBackHeight: CGFloat = 0
    /// Hand back was pressed and its request is out.
    @State private var handingBack = false

    private var delivery: AnswerDelivery? { interaction.answerDeliveryState }
    private var answerLocked: Bool { delivery?.blocksAnswer == true }
    /// What the hub declares beside the card's answer, else the app's own rules (`CardActions`).
    private var actions: CardActions.AgentCard { CardActions.agentCard(interaction, localOnly: localOnly) }
    /// Hand back where it is drawn under the body: every card but a question (whose header has it) and a form this app
    /// cannot fill (which has it in Submit's place).
    private var handBackUnderBody: CardActions.Drawn? {
        guard interaction.kind != .question, !ElicitationForm.handsBackInPlace(interaction) else { return nil }
        return actions.handBack
    }

    /// The form's cap while the keyboard is up (`cardFits`): the area less the card's header and margins; at least a tap
    /// target, so a sliver of a form never shows (a small iPhone with the shell's composer leaves the cards little more).
    private func cap(for available: CGFloat) -> CGFloat {
        guard available > 0, headerHeight > 0 else { return .infinity }
        let row = headerAway ? 0 : headerHeight + Theme.Space.m // the row and the gap under it
        let line = suggestionHeight > 0 ? suggestionHeight + Theme.Space.m : 0 // a suggested rule's line and its gap
        let back = handBackUnderBody != nil && handBackHeight > 0 ? handBackHeight + Theme.Space.m : 0 // hand back and its gap
        let deliveryLine = delivery != nil ? deliveryHeight + Theme.Space.m : 0
        let top = grabber == nil ? Theme.Space.m : Theme.Space.l // the top margin, or the grabber's strip in its place
        return max(available - row - line - back - deliveryLine - top - Theme.Space.l, Theme.Size.tapTarget) // and the margins
    }

    private var fitsCap: CGFloat { cap(for: fits) }

    /// The same fit without the keyboard: a long question's actions stay inside the cards' actual area, not below it.
    private var areaCap: CGFloat { cap(for: area) }

    /// A little over half of what the page has; a lone question growing past half the page (`takesArea`) has only the
    /// area's cap, or this would stop it short again.
    private var formCap: CGFloat { min(room > 0 && !takesArea ? room * 0.55 : .infinity, fitsCap, areaCap) }

    /// The forms that keep their answers out of their own one scroll area, which the panel caps (`cardFormCap`): questions
    /// (#4839), permissions, plans, the default style's terminal dialogs (#6605) and a held message's card in either style
    /// (#25971). A password, a form to fill in, an MCP
    /// form, a raw terminal and Beautiful UI's terminal dialog scroll whole in the panel, capped to the cards' area too.
    private var ownsScroll: Bool {
        switch interaction.kind {
        case .question, .plan: true
        case .permission: !interaction.requiresFieldInput && !interaction.isSecretHandoff
        case .screen: interaction.heldMessage != nil || (!AppStyle.current.usesBeautifulUI && interaction.screenDialog != nil)
        case .elicitation: false
        }
    }

    /// The keyboard leaves the card so little that under its header row the form would show the question and hardly
    /// a choice (a small iPhone, the shell's composer): the row (its title, ⋯ and fold) steps aside while the keyboard
    /// is up, so the first choice shows (#1912). The question's own line (`header · 1/2`) stays.
    private var headerAway: Bool {
        guard fits > 0, headerHeight > 0, !collapsed else { return false }
        return fits - headerHeight - Theme.Space.m - Theme.Space.m - Theme.Space.l < Theme.Size.box120
    }

    /// The grabber shows on an open card its container lets the user size, the keyboard down (`headerAway` is only while up).
    private var grabber: CardResize? { collapsed || headerAway ? nil : resize }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            if let grabber { CardGrabber(resize: grabber) }
            if !headerAway { header }
            // Folded, the form stays in the card at no height (#9392): a question of several keeps its page and its
            // picks, and folding and unfolding animate its height, not a cut between two cards.
            VStack(alignment: .leading, spacing: Theme.Space.m) {
                if ownsScroll {
                    // These forms own their one scroll area and keep their answers outside it (#4839, #6605).
                    form.environment(\.cardFormCap, formCap)
                        .environment(\.cardHeaderTakesSkip, !headerAway)
                        .transition(.opacity)
                } else {
                    ScrollView {
                        form.onGeometryChange(for: CGFloat.self) { $0.size.height } action: { formHeight = $0 }
                    }
                    .scrollBounceBehavior(.basedOnSize)
                    // A field taking the keyboard brings the form's end into view, and while the keyboard takes the room the
                    // area gives it up at the top, so the field and its Run stay above the keyboard (#1581). An area shorter
                    // than the field and its Run shows Run whole and the field cut at the top.
                    .scrollPosition($formPosition)
                    .defaultScrollAnchor(keepsEnd ? .bottom : nil, for: .sizeChanges)
                    .onPreferenceChange(CardFormKeepsEnd.self) { keep in
                        keepsEnd = keep
                        if keep { withAnimation(Theme.Motion.standard) { formPosition.scrollTo(edge: .bottom) } }
                    }
                    // Folded, the form is gone with its field: unfolded again it starts at its top, its commands first.
                    .onDisappear {
                        keepsEnd = false
                        formPosition = ScrollPosition(edge: .top)
                    }
                    // At most a little over half of what the page has (not the screen: iPhone Duo's displays differ), and
                    // no more than lets the whole card fit the cards' area: a card taller than it scrolled there too (#6605).
                    .frame(height: room > 0 ? min(formHeight == 0 ? room : formHeight, formCap) : nil)
                    .transition(.opacity)
                }
                // Hand back to the computer under the body (#24224; a question has it in its header).
                if let back = handBackUnderBody {
                    HandBackButton(sending: handingBack) { handBack() }
                        .disabled(back.disabled || answerLocked || handingBack)
                        .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { handBackHeight = $0 }
                }
                if let delivery {
                    AnswerDeliveryRow(delivery: delivery)
                        .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { deliveryHeight = $0 }
                }
                // A standing rule the hub suggests on a question a supervisor passed up (#5802); nothing otherwise.
                RuleSuggestionLine(suggestion: interaction.suggestion,
                                   card: .interaction(uid: interaction.uid, manager: interaction.manager),
                                   group: interaction.group, height: $suggestionHeight)
            }
            .padding(.top, headerAway || collapsed ? 0 : Theme.Space.m)
            .frame(height: collapsed ? 0 : nil, alignment: .top)
            .clipped()
            .opacity(collapsed ? 0 : 1)
            .allowsHitTesting(!collapsed)
            .accessibilityHidden(collapsed)
        }
        .onPreferenceChange(QuestionsLeft.self) { questionsLeft = $0 }
        .onPreferenceChange(HeaderSkipKey.self) { headerSkip = $0 }
        .padding(.horizontal, Theme.Space.l)
        // The grabber's strip takes the top margin's place, and a little more (#12306).
        .padding(.top, grabber == nil ? Theme.Space.m : Theme.Space.flush)
        .padding(.bottom, Theme.Space.l)
        .foregroundStyle(Theme.primaryText)
        .surface(in: .rect(cornerRadius: Theme.Radius.panel, style: .continuous))
        .transition(.move(edge: .bottom).combined(with: .opacity))
    }

    /// The title, ⋯ and fold; a tap anywhere on it folds the card.
    private var header: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
            HStack(spacing: Theme.Space.sm) {
                ThemedIcon(interaction.symbol)
                    .font(Theme.Font.labelStrong)
                    .foregroundStyle(StatusPalette.needsYou.dot)
                Text(panelTitle).font(Theme.Font.labelStrong).foregroundStyle(StatusPalette.needsYou.text)
                    .lineLimit(1)
                AppModel.shared.voice?.askMark(interaction) // Asking by Voice (the voice module) (docs/assistant/voice.md 1.2 H)
                if collapsed {
                    Text(previewText).font(Theme.Font.secondary).foregroundStyle(.primary).lineLimit(1)
                        .layoutPriority(-1)
                    // How many of a card's several questions are still to answer (#9392).
                    if let left = foldedQuestionsLeft {
                        Text("\(left) left [Question Card]")
                            .font(Theme.Font.captionMedium).foregroundStyle(.secondary).lineLimit(1).fixedSize()
                            .accessibilityIdentifier("interaction-questions-left")
                    }
                }
                Spacer(minLength: 4)
                // Back to the message the card is about (#9392): the chat goes there and the card folds out of the way.
                // A task's card in the assistant's pager opens its Agent's chat at that message instead (#12625), the pager
                // left as it is for Back.
                let inChat = sources?.opener(for: interaction.id)
                if !collapsed, let open = inChat ?? dock?.source {
                    Button {
                        Haptics.tap()
                        if inChat != nil {
                            if let dock { dock.collapse() } else { withAnimation(Theme.Motion.standard) { collapsed = true } }
                        }
                        open()
                    } label: {
                        Text("View in Chat [Question Card]").lineLimit(1).fixedSize()
                            .contentShape(.rect.inset(by: -Theme.Space.s)) // a finger's room without a taller row
                    }
                    .buttonStyle(.plain)
                    .font(Theme.Font.captionMedium)
                    .foregroundStyle(Theme.accent)
                    .accessibilityIdentifier("interaction-source")
                }
                // Hand back, a word beside View in Chat on a question (#24224): it was in the ⋯. The other cards have it
                // under their body.
                if !collapsed, interaction.kind == .question, let back = actions.handBack {
                    HandBackButton(inHeader: true, sending: handingBack) { handBack() }
                        .disabled(back.disabled || answerLocked || handingBack)
                }
                if interaction.kind == .plan && !collapsed {
                    Button { showFullPlan = true } label: {
                        ThemedIcon(Theme.Icon.enlarge)
                            .font(Theme.Font.captionStrong)
                            .foregroundStyle(.secondary)
                            .scaledFrame(width: Theme.Size.wellXS, height: Theme.Size.wellXS)
                            .contentShape(.rect)
                    }
                    .buttonStyle(.plain)
                    .accessibilityLabel("View plan full screen")
                }
                // Skip, in the ⋯ (#24224): it was a word beside View in Chat (#12306), and before that a row under the
                // options. In flight the sending mark is beside the ⋯, and Skip in it is disabled.
                if !collapsed, let skip = headerSkip {
                    if skip.skipping { SendingMark() }
                    Menu {
                        Button { skip.action() } label: { Text(String(localized: "Skip [Question Card]")) }
                            .disabled(skip.sending || answerLocked)
                    } label: {
                        ThemedIcon(Theme.Icon.more)
                            .font(Theme.Font.captionStrong)
                            .foregroundStyle(.secondary)
                            .scaledFrame(width: Theme.Size.wellXS, height: Theme.Size.wellXS)
                            .contentShape(.rect)
                    }
                    .labelOnlyMenu() // just the ⋯, next to the fold ⌄
                    .accessibilityLabel(Text("More"))
                    .accessibilityIdentifier("interaction-menu")
                }
                // The fold, a button of its own (the whole row folds the card too): in a circle, so it reads as one.
                Button(action: toggleFold) {
                    ThemedIcon(Theme.Icon.expand)
                        .font(Theme.Font.captionStrong)
                        .foregroundStyle(.secondary)
                        .rotationEffect(.degrees(collapsed ? 180 : 0))
                        .scaledFrame(width: Theme.Size.wellXS, height: Theme.Size.wellXS)
                        .background(Theme.Fill.chip, in: .circle)
                        .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .accessibilityLabel(collapsed ? Text("Expand [Question Card]") : Text("Collapse [Question Card]"))
                .accessibilityIdentifier(dock == nil ? "interaction-fold" : "question-dock.collapse")
            }
            // A side session's card in its parent's chat says whose it is: "From Side Session · <title>" (#7944).
            if let from {
                Text(from).font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(1)
            }
            if let noSkip, !collapsed {
                Text(Self.noSkipReason(noSkip)).font(Theme.Font.caption).foregroundStyle(Theme.cautionText)
                    .fixedSize(horizontal: false, vertical: true)
                    .accessibilityIdentifier("interaction-no-skip")
            }
            // A stopped Agent's work card says why only putting it off is on (#6839).
            if localOnly {
                Text("This Agent has stopped. You can put this off or dismiss it.")
                    .font(Theme.Font.caption).foregroundStyle(.secondary)
                    .accessibilityIdentifier("interaction-local-only")
            }
        }
        .contentShape(.rect)
        .onTapGesture(perform: toggleFold)
        .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { headerHeight = $0 }
    }

    /// Hand back: the card is answered on the computer instead (`.dismissed`).
    private func handBack() {
        guard !handingBack else { return }
        Haptics.tap()
        handingBack = true
        Task {
            await model.resolve(interaction, .dismissed)
            handingBack = false
        }
    }

    private func toggleFold() {
        Haptics.tap()
        // In the pager the fold collapses the pager into its entry (#12831): a card folded to one line there hid itself.
        if let dock { return dock.collapse() }
        withAnimation(Theme.Motion.standard) { collapsed.toggle() }
    }

    /// Why the card's Skip is greyed, in the pager only (#12831); nil where it keeps today's Skip.
    private var noSkip: QuestionDockLogic.NoSkip? {
        guard dock != nil else { return nil }
        return QuestionDockLogic.noSkip(kind: interaction.kind, command: interaction.screenDialog?.commandAsk != nil,
                                        canSkip: headerSkip != nil || interaction.canCancel == true)
    }

    static func noSkipReason(_ reason: QuestionDockLogic.NoSkip) -> String {
        switch reason {
        case .terminal: String(localized: "This request can't be skipped here. Choose Reply in Chat to answer it.")
        case .permission: String(localized: "This request can't be skipped. Choose Deny to stop it.")
        case .plan: String(localized: "This is a plan approval. Send it back to stop it from going ahead.")
        }
    }

    /// Folded, a question card of several says how many are left: what the form reports, or all of them before it does.
    private var foldedQuestionsLeft: Int? {
        guard interaction.kind == .question, let count = interaction.questions?.count, count > 1 else { return nil }
        let left = questionsLeft ?? count
        return left > 0 ? left : nil
    }

    @ViewBuilder private var form: some View {
        // A card its task's supervisor holds (`Interaction.supervisorHeld`): no form to answer it, a line saying who has it.
        if !interaction.answerableHere {
            SupervisorHeldNote()
        } else {
            answerForm.disabled(answerLocked)
        }
    }

    @ViewBuilder private var answerForm: some View {
        switch interaction.kind {
        case .question:
            if interaction.isWebPublish {
                WebPublishConfirmCard(interaction: interaction).id(interaction.uid)
            } else if interaction.isSessionReview, let q = interaction.questions?.first, q.options.count == 2 {
                SessionReviewCard(interaction: interaction).id(interaction.uid)
            } else {
                QuestionForm(interaction: interaction)
            }
        case .plan: PlanForm(interaction: interaction, showFull: $showFullPlan)
        case .permission:
            if interaction.agentName != nil { AgentPermissionForm(interaction: interaction) } else { PermissionForm(interaction: interaction) }
        case .screen: ScreenForm(interaction: interaction)
        // One view per card, as the password card: another card in its place starts empty.
        case .elicitation: ElicitationForm(interaction: interaction).id(interaction.uid)
        }
    }

    private var previewText: String {
        switch interaction.kind {
        case .question:
            if interaction.isWebPublish, let title = interaction.webPublishPayload?.title, !title.isEmpty {
                return title
            }
            return interaction.questions?.first?.question ?? ""
        case .plan: return PlanText.title(interaction.plan ?? "")
        case .permission: return interaction.permissionTarget ?? ""
        case .screen: return interaction.askLine(includeToolName: false) ?? ""
        case .elicitation: return interaction.elicitation?.message ?? ""
        }
    }

    /// A terminal dialog that reads as a question is titled like one; a command's permission prompt as the permission
    /// card is (#5266).
    private var panelTitle: String {
        if interaction.heldMessage != nil { return HeldMessage.kicker } // a held message (#25971): the web's kicker
        if interaction.kind == .screen, let d = interaction.screenDialog {
            let name = model.session(interaction.sessionKey)?.agentLabel ?? "Claude"
            return d.commandAsk != nil ? String(localized: "\(name) Is Waiting for Your Approval") : String(localized: "\(name) Has a Question")
        }
        // A card that names only the engine (a Paseo provider's, #8144) takes its provider's name from its row.
        return interaction.title(session: interaction.namesOnlyEngine ? model.session(interaction.sessionKey) : nil)
    }
}

/// Close a supported question without answering. A text action with a finger-sized target, not the card's fold mark.
/// Where the card's title row shows, Skip is in its ⋯ instead (#24224); this is the one under the options while the
/// keyboard moves that row aside, and the review's.
struct QuestionSkipButton: View {
    var action: () -> Void

    var body: some View {
        Button(action: action) {
            Text(String(localized: "Skip [Question Card]"))
                .lineLimit(1)
                .minimumScaleFactor(0.8)
                .scaledFrame(minWidth: Theme.Size.tapTarget, minHeight: Theme.Size.tapTarget)
                .frame(minWidth: Theme.Size.tapTarget, minHeight: Theme.Size.tapTarget)
                .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .font(Theme.Font.captionMedium)
        .foregroundStyle(Theme.accent)
        .accessibilityIdentifier("question-skip")
    }
}

/// Hand back to the computer (#24224): the card is answered there instead, and goes from here. A word in the accent: in
/// a question card's title row beside View in Chat (`inHeader`), else under the card's body. Its target is a finger's
/// size and reaches over the row's margins, so neither row grows for it.
struct HandBackButton: View {
    var inHeader = false
    /// Its request is out: the sending mark beside it.
    var sending = false
    var action: () -> Void

    var body: some View {
        HStack(spacing: Theme.Space.xs) {
            Button(action: action) {
                Text("Hand Back to Computer").lineLimit(1).minimumScaleFactor(0.8)
                    .contentShape(.rect.inset(by: -Theme.Space.s))
            }
            .buttonStyle(.plain)
            .font(Theme.Font.captionMedium)
            .foregroundStyle(Theme.accent)
            .fixedSize(horizontal: inHeader, vertical: false)
            .tapTargetOutset()
            .accessibilityIdentifier("interaction-handback")
            if sending { SendingMark() }
        }
        .frame(maxWidth: inHeader ? nil : .infinity, alignment: .leading)
    }
}

/// A question's Skip for its card's title row (#12306): the form owns what Skip does (its sending state, the field's
/// focus), the panel draws it in its header. Before, Skip stood alone on a row under the options, about 60 pt for one word.
/// `occurrence`: the card's `created_at` as the hub sent it. The hub can ask the same card again (after a restart, in a
/// reconnect's snapshot), and the app then shows that later occurrence. Two values the same but for it are still
/// different, so the title row takes the new `action`. Before, the row kept the earlier one, whose Skip went to the
/// card no longer shown and was dropped without a word (#24527).
struct HeaderSkip: Equatable {
    var id: String
    var occurrence: String?
    var sending: Bool
    var skipping: Bool
    var action: @MainActor () -> Void
    static func == (a: Self, b: Self) -> Bool {
        a.id == b.id && a.occurrence == b.occurrence && a.sending == b.sending && a.skipping == b.skipping
    }
}

struct HeaderSkipKey: PreferenceKey {
    static var defaultValue: HeaderSkip? { nil }
    static func reduce(value: inout HeaderSkip?, nextValue: () -> HeaderSkip?) { value = value ?? nextValue() }
}

extension EnvironmentValues {
    /// The card's title row shows and takes the question's Skip (`HeaderSkip`, #12306); false while it steps aside for
    /// the keyboard (`InteractionPanel.headerAway`), when Skip goes back under the options.
    @Entry var cardHeaderTakesSkip = false
}

/// AskUserQuestion, iOS-list style: the question, its options in one grouped box (numbered like the terminal, a
/// check when picked, Recommended for the suggested one), "Other" as the box's last row. One question, one choice: a tap answers.
/// Several questions: "header · 1/2" on top, small Previous / Next / Submit below.
struct QuestionForm: View {
    @Environment(AppModel.self) private var model
    @Environment(\.cardFormCap) private var formCap
    @Environment(\.cardLocalOnly) private var localOnly
    var interaction: Interaction
    @State private var contentHeight: CGFloat = 0
    @State private var footerHeight: CGFloat = 0
    @State private var dragged = false
    @State private var picks: [String: Set<String>] = [:]
    @State private var other: [String: String] = [:]
    @State private var page = 0
    @State private var sending = false
    @State private var skipping = false
    @State private var writing = false
    /// Several questions (#2970): the review shown before the answers go.
    @State private var reviewing = false
    @State private var failureHeight: CGFloat = 0
    /// A single-select pick's step to the next question while its pause runs (#6549): the next pick or Previous / Next
    /// cancels it. Not read in `body`.
    @State private var pendingStep: Task<Void, Never>?
    @FocusState private var otherFocused: Bool

    private var questions: [Question] { interaction.questions ?? [] }
    private var stepped: Bool { QuestionSteps.enabled(questions) }
    /// Its answer is on the way (#6279): this form sent it a moment ago, or the model says so (the card was drawn again).
    private var isSending: Bool { !answerLocked && (sending || model.answerProgress(interaction.uid) == .sending) }
    private var answerLocked: Bool { interaction.answerDeliveryState?.blocksAnswer == true }
    private var failure: String? { answerLocked ? nil : model.answerFailure(interaction.uid) }
    /// Skip and the answer of one's own, as the hub declares them (`CardActions`): neither on a stopped Agent's work card
    /// (`cardLocalOnly`), which sends nothing to the Agent.
    private var actions: CardActions.AgentCard { CardActions.agentCard(interaction, localOnly: localOnly) }
    /// Skip cancels the question.
    private var canSkip: Bool { actions.skip != nil }
    @Environment(\.cardHeaderTakesSkip) private var headerTakesSkip
    /// Skip is in the card's title row's ⋯ (#12306, #24224), not under the options.
    private var skipInHeader: Bool { canSkip && headerTakesSkip }

    var body: some View {
        if AppStyle.current.usesBeautifulUI { BUIQuestionForm(interaction: interaction) } else {
            plainLayout
                // Its page, picks and typed answers outlive the view (#12831): the assistant's pager draws one card at a
                // time and none while collapsed, and a card paged back to or opened again starts where it was.
                .onAppear {
                    guard let kept = QuestionFormMemory.shared.take(interaction.uid) else { return }
                    picks = kept.picks
                    other = kept.other
                    page = min(kept.page, max(questions.count - 1, 0))
                    reviewing = kept.reviewing
                }
                .onDisappear {
                    QuestionFormMemory.shared.keep(interaction.uid, .init(picks: picks, other: other, page: page, reviewing: reviewing))
                }
        }
    }

    /// The options (or the review) scroll; Previous / Next / Submit are outside that scroll and stay in the panel.
    private var plainLayout: some View {
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            ScrollView {
                plain.onGeometryChange(for: CGFloat.self) { $0.size.height } action: { contentHeight = $0 }
            }
            .scrollBounceBehavior(.basedOnSize)
            .frame(height: contentCap)
            if let failure, !isSending {
                AnswerFailureRow(message: failure) { retry() }
                    .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { failureHeight = $0 }
            }
            if showsReviewFooter {
                ScreenReviewFooter(rows: QuestionSteps.rows(questions, answers: shownAnswers), sending: isSending ? "submit" : nil,
                                   back: { withAnimation(Theme.Motion.standard) { reviewing = false } }, submit: { send() }, answer: nil,
                                   skip: canSkip && !skipInHeader ? { skip() } : nil)
                    .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { footerHeight = $0 }
            } else if showsFooter {
                footer.onGeometryChange(for: CGFloat.self) { $0.size.height } action: { footerHeight = $0 }
            }
        }
        .deliberateTap($dragged)
        .onChange(of: answerLocked) { _, locked in
            if locked {
                pendingStep?.cancel()
                otherFocused = false
            }
        }
        .preference(key: QuestionsLeft.self, value: questions.filter { answer($0) == nil }.count)
        .preference(key: HeaderSkipKey.self,
                    value: skipInHeader ? HeaderSkip(id: interaction.uid, occurrence: interaction.createdAtWire ?? interaction.createdAt?.description,
                                                     sending: isSending, skipping: skipping) { skip() } : nil)
    }

    private var showsFooter: Bool { (needsFooter || (canSkip && !skipInHeader)) && !(stepped && reviewing) }
    private var showsReviewFooter: Bool { stepped && reviewing }

    private var contentCap: CGFloat? {
        guard formCap > 0, formCap.isFinite else { return nil }
        let fixed = (showsFooter || showsReviewFooter ? footerHeight + Theme.Space.m : 0) + (failure != nil ? failureHeight + Theme.Space.m : 0)
        let available = max(formCap - fixed, Theme.Size.tapTarget)
        return min(contentHeight == 0 ? available : contentHeight, available)
    }

    @ViewBuilder private var plain: some View {
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            DelegateNotes(interaction: interaction)
            if stepped {
                ScreenSteps(steps: QuestionSteps.steps(questions) { answer(questions[$0]) != nil }, current: reviewing ? nil : page)
            }
            if stepped, reviewing {
                ScreenReview(rows: QuestionSteps.rows(questions, answers: shownAnswers), sending: isSending ? "submit" : nil,
                             back: { withAnimation(Theme.Motion.standard) { reviewing = false } },
                             submit: { send() }, showsFooter: false)
            } else if questions.indices.contains(page) {
                let q = questions[page]
                if stepped {
                    // The capsules carry the header and where it is.
                    if q.multiSelect {
                        Text("Select multiple").font(Theme.Font.labelStrong).foregroundStyle(.secondary)
                    }
                } else if questions.count > 1 || q.header != nil || q.multiSelect {
                    Text([q.header.flatMap { $0.isEmpty ? nil : $0 },
                          questions.count > 1 ? "\(page + 1)/\(questions.count)" : nil,
                          q.multiSelect ? String(localized: "Select multiple") : nil].compactMap { $0 }.joined(separator: " · "))
                        .monospacedDigit()
                    .font(Theme.Font.labelStrong)
                    .foregroundStyle(.secondary)
                }
                if interaction.format == "markdown" {
                    InteractionMarkdown(text: q.question)
                } else {
                    Text(q.question)
                        .font(Theme.Font.heading)
                        .fixedSize(horizontal: false, vertical: true)
                }
                if let preview = QuestionBodyPreview(question: q) {
                    preview.id(q.id)
                }
                if let context = interaction.contextView {
                    QuestionContextEvidence(context: context).id(interaction.uid)
                }
                options(q)
                    .id(page)
                    .transition(.asymmetric(insertion: .move(edge: .trailing).combined(with: .opacity), removal: .opacity))
            }
        }
        .onChange(of: page) { _, p in writing = questions.indices.contains(p) && !(other[questions[p].question] ?? "").isEmpty }
    }

    // MARK: Options

    private func options(_ q: Question) -> some View {
        VStack(spacing: 0) {
            ForEach(Array(q.options.enumerated()), id: \.element.label) { i, opt in
                if i > 0 { Divider().padding(.leading, 50) }
                option(q, opt, number: i + 1)
            }
            // Not on a stopped Agent's card (a typed answer would go to it), nor where the question takes none (the
            // tool-loop check).
            if actions.writeOther != nil {
                Divider().padding(.leading, 50)
                otherRow(q)
            }
        }
        .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
    }

    private func option(_ q: Question, _ opt: QuestionOption, number: Int) -> some View {
        let selected = picks[q.question, default: []].contains(opt.label)
        let (label, recommended) = Self.display(opt.label)
        let assistantPick = assistantPicks(q).contains(opt.label)
        let blocked = localOnly && !interaction.isLocalChoice(opt, in: q) // it would message a stopped Agent
        return Button { if !dragged { pick(q, opt) } } label: {
            HStack(alignment: .top, spacing: Theme.Space.m) {
                ZStack {
                    Circle().fill(selected ? Theme.accent : Theme.Fill.chip)
                    if selected {
                        ThemedIcon(Theme.Icon.done).font(Theme.Font.labelHeavy).dynamicTypeSize(...DynamicTypeSize.xxLarge).foregroundStyle(.white)
                    } else {
                        Text("\(number)").font(Theme.Font.labelStrong.monospacedDigit()).foregroundStyle(.secondary)
                    }
                }
                .scaledFrame(width: Theme.Size.icon, height: Theme.Size.icon)
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    HStack(spacing: Theme.Space.sm) {
                        Text(label).font(Theme.Font.heading).foregroundStyle(blocked ? .tertiary : .primary)
                        if recommended { RecommendedTag() }
                        if assistantPick { AssistantPickTag() }
                    }
                    if let d = opt.description, !d.isEmpty {
                        Text(d).font(Theme.Font.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
                    }
                }
                Spacer(minLength: 0)
                // The picked row says it is on its way (one question, one choice: the tap was the answer).
                if isSending, selected, !needsFooter { SendingMark() }
            }
            .multilineTextAlignment(.leading)
            .padding(.horizontal, Theme.Space.l)
            .padding(.vertical, Theme.Space.m)
            .background(selected ? Theme.Fill.chip : .clear)
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .disabled(isSending || blocked)
        .accessibilityLabel(label + (recommended ? String(localized: ", recommended", comment: "Accessibility suffix: the recommended option") : "")
                            + (assistantPick ? String(localized: ", the assistant's pick", comment: "Accessibility suffix: the option the assistant recommends") : "")
                            + (selected ? String(localized: ", selected", comment: "Accessibility suffix: a selected option") : ""))
    }

    /// The options the assistant recommends on `q` (#544: its `delegate.recommend` in the options' own words).
    private func assistantPicks(_ q: Question) -> [String] {
        let picks = Delegated.recommendedLabels(questions, interaction.delegate?.recommend)
        guard let i = questions.firstIndex(where: { $0.question == q.question }), picks.indices.contains(i) else { return [] }
        return picks[i]
    }

    /// "Other": a quiet row; tapping it turns it into a field with its own send arrow.
    @ViewBuilder private func otherRow(_ q: Question) -> some View {
        let text = Binding(get: { other[q.question] ?? "" }, set: { other[q.question] = $0 })
        HStack(alignment: .center, spacing: Theme.Space.m) {
            ThemedIcon(Theme.Icon.edit)
                .font(Theme.Font.labelStrong).dynamicTypeSize(...DynamicTypeSize.xxLarge)
                .foregroundStyle(.secondary)
                .scaledFrame(width: Theme.Size.icon, height: Theme.Size.icon)
                .background(Theme.Fill.chip, in: .circle)
            if writing {
                TextField(String(localized: "Write your answer"), text: text, axis: .vertical)
                    .lineLimit(1...4)
                    .focused($otherFocused)
                    .onChange(of: text.wrappedValue) { _, v in
                        if !v.trimmingCharacters(in: .whitespaces).isEmpty, !q.multiSelect { picks[q.question] = [] }
                    }
                if !needsFooter, !text.wrappedValue.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                    if isSending {
                        SendingMark()
                    } else {
                        Button { submit() } label: {
                            ThemedIcon(Theme.Icon.submit).font(Theme.Font.title).foregroundStyle(Theme.accent)
                        }
                        .buttonStyle(.plain)
                        .accessibilityLabel("Send answer")
                    }
                }
            } else {
                Text("Other answer…").foregroundStyle(.secondary)
                Spacer(minLength: 0)
            }
        }
        .padding(.horizontal, Theme.Space.l)
        .padding(.vertical, Theme.Space.m)
        .contentShape(.rect)
        .onTapGesture {
            guard !writing, !answerLocked else { return }
            withAnimation(Theme.Motion.standard) { writing = true }
            otherFocused = true
        }
    }

    // MARK: Footer (several questions, or several choices)

    private var needsFooter: Bool { questions.count > 1 || questions.first?.multiSelect == true }

    private var footer: some View {
        HStack(spacing: Theme.Space.m) {
            if canSkip && !skipInHeader {
                QuestionSkipButton { skip() }
                    .disabled(isSending)
            }
            if page > 0 {
                Button { pendingStep?.cancel(); withAnimation(Theme.Motion.standard) { page -= 1 } } label: { Text("Previous [Interaction Views 39b1c2]").lineLimit(1) }
                    .themedButton()
            }
            Spacer(minLength: 0)
            if needsFooter {
                Button { advance() } label: {
                    HStack(spacing: Theme.Space.sm) {
                        if isSending { ProgressView().controlSize(.small).tint(.white) }
                        Text(isSending ? String(localized: "Sending…") : isLast ? String(localized: "Submit") : String(localized: "Next [Interaction Views f82c68]")).lineLimit(1)
                    }
                    .padding(.horizontal, Theme.Space.s)
                }
                .themedButton(prominent: true)
                .disabled(!canAdvance || isSending)
            } else if skipping && !skipInHeader {
                SendingMark()
            }
        }
        .controlSize(.regular)
    }

    // MARK: Logic

    /// "Take the longest part (Recommended)" → ("Take the longest part", true). The answer sent back keeps the original label.
    static func display(_ label: String) -> (String, Bool) { QuestionOption.display(label) }

    private func pick(_ q: Question, _ opt: QuestionOption) {
        Haptics.tap()
        var set = picks[q.question, default: []]
        if q.multiSelect {
            if set.contains(opt.label) { set.remove(opt.label) } else { set.insert(opt.label) }
        } else {
            set = [opt.label]
            other[q.question] = ""
            writing = false
        }
        withAnimation(.snappy(duration: 0.2)) { picks[q.question] = set }
        guard !q.multiSelect else { return }
        if questions.count == 1 {
            submit() // one question, one choice: the tap is the answer
        } else if page < questions.count - 1 {
            let from = page // a newer pick starts the pause again, Previous / Next cancel it (QuestionSteps.step, #6549)
            pendingStep = QuestionSteps.step(replacing: pendingStep) {
                if let next = QuestionSteps.next(after: from, now: page, count: questions.count) {
                    withAnimation(Theme.Motion.standard) { page = next }
                }
            }
        }
    }

    private var isLast: Bool { page >= questions.count - 1 || allAnswered }

    private func advance() {
        pendingStep?.cancel()
        if isLast { submit() } else { withAnimation(Theme.Motion.standard) { page += 1 } }
    }

    private func answer(_ q: Question) -> String? {
        let custom = (other[q.question] ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        if !custom.isEmpty { return custom }
        let set = picks[q.question, default: []]
        guard !set.isEmpty else { return nil }
        return q.options.map(\.label).filter(set.contains).joined(separator: ", ")
    }

    private var allAnswered: Bool { questions.allSatisfy { answer($0) != nil } }
    private var canAdvance: Bool { questions.indices.contains(page) && answer(questions[page]) != nil && allowed(questions[page]) }

    /// Only put-off choices while the card takes nothing else (`cardLocalOnly`): a pick made before the Agent stopped
    /// doesn't go.
    private func allowed(_ q: Question) -> Bool {
        guard localOnly else { return true }
        let set = picks[q.question, default: []]
        return !set.isEmpty && (other[q.question] ?? "").trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
            && q.options.filter { set.contains($0.label) }.allSatisfy { interaction.isLocalChoice($0, in: q) }
    }

    /// Takes back what a stopped Agent's card no longer sends (a pick made before it stopped, a typed answer), as
    /// BeautifulUI clears its held answers, and shows the first question that lost one.
    private func dropRefused() {
        let first = questions.firstIndex { !allowed($0) }
        for q in questions {
            picks[q.question] = picks[q.question, default: []].filter { label in
                q.options.contains { $0.label == label && interaction.isLocalChoice($0, in: q) }
            }
            other[q.question] = nil
        }
        withAnimation(Theme.Motion.standard) {
            reviewing = false
            if let first { page = first }
        }
    }

    /// The answers as the review shows them, by question.
    private var shownAnswers: [Int: String] {
        var out: [Int: String] = [:]
        for (i, q) in questions.enumerated() {
            out[i] = QuestionSteps.shown(q, picked: picks[q.question, default: []], typed: other[q.question] ?? "")
        }
        return out
    }

    private func submit() {
        guard questions.allSatisfy(allowed) else { dropRefused(); return }
        if !allAnswered {
            if let next = questions.firstIndex(where: { answer($0) == nil }) { withAnimation(Theme.Motion.standard) { page = next } }
            return
        }
        if stepped, !reviewing { // several questions: the review first
            otherFocused = false
            withAnimation(Theme.Motion.standard) { reviewing = true }
            return
        }
        send()
    }

    private func send() {
        guard !isSending, !answerLocked else { return } // a second tap sends nothing
        var answers: [String: String] = [:]
        for q in questions { answers[q.question] = answer(q) }
        let resolution = Resolution(answers: answers)
        // A review made while the Agent could answer, sent after it stopped: only put-off answers go (#6839).
        if localOnly, !interaction.isLocalResolution(resolution) {
            dropRefused()
            return
        }
        sending = true
        otherFocused = false
        Task {
            await model.resolve(interaction, resolution)
            sending = false
        }
    }

    /// Close only the question. Its options and typed answers stay here if the request fails.
    private func skip() {
        guard canSkip, !isSending, !answerLocked else { return }
        sending = true
        skipping = true
        otherFocused = false
        Task {
            await model.resolve(interaction, .cancelled)
            skipping = false
            sending = false
        }
    }

    /// The same answer again, with the op id it had (the picks and text are still here).
    private func retry() {
        guard !isSending else { return }
        sending = true
        Task {
            await model.retryAnswer(interaction)
            sending = false
        }
    }
}

/// "Sending…" on the row (or the button) whose answer is on its way (#6279).
struct SendingMark: View {
    var body: some View {
        HStack(spacing: Theme.Space.sm) {
            ProgressView().controlSize(.small)
            Text("Sending…").font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(1)
        }
        .accessibilityElement(children: .combine)
    }
}

/// What the hub says about delivery while it still holds the question (#18270).
private struct AnswerDeliveryRow: View {
    var delivery: AnswerDelivery

    var body: some View {
        Text(message)
            .font(Theme.Font.caption)
            .foregroundStyle(.secondary)
            .fixedSize(horizontal: false, vertical: true)
            .accessibilityIdentifier("answer-delivery")
    }

    private var message: LocalizedStringKey {
        switch delivery {
        case .queued: "The answer is queued. It will be delivered when the Agent is idle."
        case .unconfirmed: "Codex did not confirm the answer. Check the conversation or terminal before trying again."
        case .inputDraft: "The terminal has a draft. Send or clear it there, then submit your answer again."
        case .dialogOpen: "The terminal is waiting for a choice. Resolve it there, then submit your answer again."
        }
    }
}

/// A question whose answer failed: the error and Retry, under the card's options, which keep what was picked (#6279).
struct AnswerFailureRow: View {
    var message: String
    var retry: () -> Void

    var body: some View {
        HStack(alignment: .center, spacing: Theme.Space.m) {
            ThemedIcon(Theme.Icon.errorFilled).font(Theme.Font.labelStrong).foregroundStyle(Theme.danger)
            Text("Couldn't send: \(message)")
                .font(Theme.Font.caption).foregroundStyle(Theme.danger)
                .lineLimit(2).fixedSize(horizontal: false, vertical: true)
            Spacer(minLength: 0)
            Button { retry() } label: { Text("Retry").lineLimit(1) }
                .themedButton(prominent: true)
                .controlSize(.regular)
        }
        .accessibilityElement(children: .contain)
    }
}

struct PlanForm: View {
    @Environment(AppModel.self) private var model
    var interaction: Interaction
    @Binding var showFull: Bool
    @State private var feedback = ""
    @State private var rejecting = false

    var body: some View {
        if AppStyle.current.usesBeautifulUI { BUIPlanForm(interaction: interaction, showFull: $showFull) } else { plain }
    }

    /// The card's agent, its provider's name where the card names only the engine (#8144); nil: Claude Code.
    private var agentName: String? {
        interaction.agentName(session: interaction.namesOnlyEngine ? model.session(interaction.sessionKey) : nil)
    }

    /// The plan's first lines (Show Full Text opens it whole, #6605) over the answers, which stay in view.
    @ViewBuilder private var plain: some View {
        CardForm {
            CardPlan(plan: interaction.plan ?? "") { showFull = true }
        } answers: {
            answers
        }
        .sheet(isPresented: $showFull) { PlanTextSheet(plan: interaction.plan ?? "") { showFull = false } }
    }

    @ViewBuilder private var answers: some View {
        if rejecting {
            // The card's own agent: a runtime's plan (DSH…) names it, as AgentPermissionForm does; the default is nil.
            TextField(agentName.map { String(localized: "Tell \($0) what to change…") }
                      ?? String(localized: "Tell the agent what to change…"), text: $feedback, axis: .vertical)
                .lineLimit(2...6)
                .padding(Theme.Space.m)
                .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
            HStack {
                Button("Cancel") { withAnimation { rejecting = false } }.themedButton()
                Button {
                    Task { await model.resolve(interaction, Resolution(approve: false, feedback: feedback)) }
                } label: { Text("Send Back [Notification Actions cd3150]").lineLimit(1).minimumScaleFactor(0.8).frame(maxWidth: .infinity) }
                    .themedButton(prominent: true)
            }
        } else if let mode = interaction.recordedPlanThen {
            Text(PlanTaskRow.permissionLabel(mode))
                .font(Theme.Font.secondary)
                .foregroundStyle(.secondary)
            Button {
                Task { await model.resolve(interaction, Resolution(approve: true, mode: mode)) }
            } label: {
                Text("Approve [Interaction Views 905819]").lineLimit(1).minimumScaleFactor(0.8).frame(maxWidth: .infinity)
            }
            .themedButton(prominent: true)
            .controlSize(.large)
            Button { withAnimation { rejecting = true } } label: {
                Text("Send Back [Notification Actions a20f13]").lineLimit(1).minimumScaleFactor(0.8).frame(maxWidth: .infinity)
            }
            .themedButton()
        } else {
            Button {
                Task { await model.resolve(interaction, Resolution(approve: true, mode: "bypassPermissions")) }
            } label: {
                Label("Approve & Auto-Run", systemImage: Theme.Icon.run).lineLimit(1).minimumScaleFactor(0.8).frame(maxWidth: .infinity)
            }
            .themedButton(prominent: true)
            .controlSize(.large)
            HStack {
                Button {
                    Task { await model.resolve(interaction, Resolution(approve: true, mode: "acceptEdits")) }
                } label: { Text("Auto-Accept Edits").lineLimit(1).minimumScaleFactor(0.8).frame(maxWidth: .infinity) }
                Button { withAnimation { rejecting = true } } label: { Text("Send Back [Notification Actions a20f13]").lineLimit(1).minimumScaleFactor(0.8).frame(maxWidth: .infinity) }
            }
            .themedButton()
        }
    }
}

/// A plan whole, from its card's Show Full Text or its header's button: it scrolls here.
struct PlanTextSheet: View {
    var plan: String
    /// The bar's title; the plan's own (its first heading) when not given.
    var title: String? = nil
    var done: () -> Void

    var body: some View {
        NavigationStack {
            ScrollView {
                Markdown(MarkdownMemo.content(plan)).readingContent().markdownTheme(.persona)
                    .markdownTextStyle { ForegroundColor(Theme.primaryText) }.padding()
            }
            .navigationTitle(title ?? PlanText.title(plan))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar { SheetClose { done() } }
        }
    }
}

struct QuestionBodyPreview: View {
    var text: String?
    var format: String?

    init?(question: Question) {
        self.init(text: question.body, format: question.bodyFormat)
        guard text != nil else { return nil }
    }

    init(text: String?, format: String?) {
        self.text = Question.hasBody(text) ? text : nil
        self.format = format
    }

    var usesMarkdown: Bool { format?.trimmingCharacters(in: .whitespacesAndNewlines) == "markdown" }
    @State private var disclosure = Disclosure()
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    struct Disclosure {
        private(set) var isExpanded = false
        var contentHeight: CGFloat = 0

        var canExpand: Bool { contentHeight > Theme.Size.quoteFold }
        var isClipped: Bool { canExpand && !isExpanded }
        var heightLimit: CGFloat? { isExpanded ? nil : Theme.Size.quoteFold }

        mutating func toggle() {
            if canExpand || isExpanded { isExpanded.toggle() }
        }
    }

    var body: some View {
        if let text {
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                words(text)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .fixedSize(horizontal: false, vertical: true)
                    .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { disclosure.contentHeight = $0 }
                    .frame(maxHeight: disclosure.heightLimit, alignment: .topLeading)
                    .clipped()
                    .contentShape(.rect)
                    .mask {
                        if disclosure.isClipped {
                            FoldFadeMask(line: Theme.Level.body.size)
                        } else {
                            Rectangle()
                        }
                    }
                    // Clipping alone leaves links beyond the preview reachable by assistive technologies.
                    .allowsHitTesting(!disclosure.isClipped)
                    .accessibilityHidden(disclosure.isClipped)
                if disclosure.canExpand || disclosure.isExpanded {
                    Button {
                        disclosure.toggle()
                    } label: {
                        HStack(spacing: Theme.Space.xs) {
                            DisclosureChevron(open: disclosure.isExpanded)
                                .transaction { if reduceMotion { $0.disablesAnimations = true } }
                            // The shared fold's Full Text words (3.10.1 `.full`, #23900).
                            Text(DisclosureKind.full.words(open: disclosure.isExpanded))
                                .lineLimit(1)
                                .minimumScaleFactor(0.8)
                        }
                        .font(Theme.Font.captionStrong)
                        .foregroundStyle(Theme.accent)
                        .frame(minWidth: Theme.Size.tapTarget, minHeight: Theme.Size.tapTarget, alignment: .leading)
                        .contentShape(.rect)
                    }
                    .buttonStyle(.plain)
                    .accessibilityValue(disclosure.isExpanded ? String(localized: "Expanded") : String(localized: "Collapsed [Readiness Card ee6046]"))
                    .accessibilityIdentifier("question-body-toggle")
                }
            }
            // Answer delivery can disable the form while the supporting text still needs to be readable.
            .environment(\.isEnabled, true)
            .accessibilityElement(children: .contain)
            .accessibilityIdentifier("question-body")
        }
    }

    @ViewBuilder private func words(_ text: String) -> some View {
        if usesMarkdown {
            InteractionMarkdown(text: text, displayOnly: true)
        } else {
            Text(verbatim: text)
                .font(Theme.Font.body)
                .lineHeight(.body)
                .foregroundStyle(Theme.primaryText)
        }
    }
}

/// An opt-in Markdown interaction headline or a display-only question body.
struct InteractionMarkdown: View {
    var text: String
    var displayOnly = false
    @Environment(\.openURL) private var openURL

    private static let displayContent = TextMemo<MarkdownContent>(limit: 128)
    private static let displayTheme = PerTextScale { makeDisplayTheme() }

    var body: some View {
        Group {
            if displayOnly {
                Markdown(Self.displayContent(text) { MarkdownContent(SingleTildeEscape.apply($0)) })
                    .markdownTheme(Self.displayTheme.value)
                    .markdownInlineImageProvider(NoInlineImages())
                    .environment(\.openURL, OpenURLAction { url in
                        guard Self.isSafeDisplayLink(url) else { return .discarded }
                        openURL(url)
                        return .handled
                    })
            } else {
                Markdown(MarkdownMemo.content(text))
                    .markdownTheme(.persona)
            }
        }
        .readingContent()
        .markdownTextStyle { ForegroundColor(Theme.primaryText) }
        .frame(maxWidth: .infinity, alignment: .leading)
        .accessibilityIdentifier("interaction-markdown")
    }

    static func isSafeDisplayLink(_ url: URL) -> Bool {
        guard let scheme = url.scheme?.lowercased(), scheme == "https" || scheme == "http",
              url.host?.isEmpty == false else { return false }
        return url.user == nil && url.password == nil
    }

    private struct NoInlineImages: InlineImageProvider {
        func image(with url: URL, label: String) async throws -> Image { throw URLError(.unsupportedURL) }
    }

    /// A fenced block stays code regardless of its language. The chat theme can promote those fences to live views.
    private static func makeDisplayTheme() -> MarkdownUI.Theme {
        MarkdownUI.Theme()
            .text {
                FontSize(Theme.Level.body.size * Theme.Font.scale)
                FontWeight(.regular)
            }
            .link { ForegroundColor(Theme.accent) }
            .paragraph { config in
                config.label.runFonts().relativeLineSpacing(.em(ReplyMetrics.lineSpacing))
                    .markdownMargin(top: 0, bottom: Theme.Space.s)
            }
            .heading1 { displayHeading($0) }
            .heading2 { displayHeading($0) }
            .heading3 { displayHeading($0) }
            .heading4 { displayHeading($0) }
            .heading5 { displayHeading($0) }
            .heading6 { displayHeading($0) }
            .blockquote { config in
                config.label.padding(.leading, Theme.Space.s)
                    .overlay(alignment: .leading) { Rectangle().fill(Theme.accent).frame(width: Theme.Size.rule) }
            }
            .codeBlock { config in
                Text(verbatim: config.content)
                    .font(Theme.Font.code)
                    .fixedSize(horizontal: false, vertical: true)
                    .padding(Theme.Space.s)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .background(Theme.codeBackground, in: .rect(cornerRadius: Theme.Radius.control))
                    .markdownMargin(top: Theme.Space.xs, bottom: Theme.Space.s)
            }
            .image { (_: BlockConfiguration) in EmptyView() }
    }

    private static func displayHeading(_ config: BlockConfiguration) -> some View {
        config.label.runFonts().markdownTextStyle { FontWeight(.semibold) }
            .markdownMargin(top: Theme.Space.s, bottom: Theme.Space.xs)
    }
}

func ownerApprovalReplyLabel(_ phrase: String) -> String {
    String(localized: "Reply “\(phrase)” Once")
}

/// One plain line on a card the session level would have allowed as a read-only command, asked only because its
/// computer did not confirm every path the command reads is in its workspace (`read_paths_unconfirmed`).
struct UnconfirmedReadNote: View {
    var interaction: Interaction

    var body: some View {
        if interaction.readPathsUnconfirmed == true {
            Text("May read files outside its working directory")
                .font(Theme.Font.secondary)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
                .accessibilityIdentifier("permission-unconfirmed-read")
        }
    }
}

struct PermissionForm: View {
    @Environment(AppModel.self) private var model
    var interaction: Interaction

    var body: some View {
        // One view per card: another card in this place starts with an empty password field (a field still being
        // typed in keeps its UIKit text when only the binding is cleared).
        if interaction.isSecretRun { SecretRunForm(interaction: interaction).id(interaction.id) }
        else if interaction.isSecretHandoff { SecretHandoffForm(interaction: interaction).id(interaction.id) }
        else if interaction.requiresFieldInput { PermissionInputForm(interaction: interaction) }
        else if interaction.usesOutboundPermissionForm { OutboundPermissionForm(interaction: interaction).id("\(interaction.uid)|\(interaction.createdAtWire ?? "")") }
        else if AppStyle.current.usesBeautifulUI { BUIPermissionForm(interaction: interaction) } else { plain }
    }

    /// What it asks in the card's scroll area, a long command folded (#6605); Deny / Allow under it, always in view.
    @ViewBuilder private var plain: some View {
        let tool = interaction.toolDisplayName ?? String(localized: "Tool")
        CardForm {
            HStack(spacing: Theme.Space.s) {
                ThemedIcon(ToolPresentation.symbol(interaction.toolName ?? "")).foregroundStyle(Theme.accent)
                Text(tool).font(Theme.Font.secondaryStrong)
            }
            UnconfirmedReadNote(interaction: interaction)
            if let settings = interaction.settingsApprovalDiff {
                CardSettingsDiff(diff: settings, title: tool)
            } else if let diff = PermissionDiff(interaction) {
                PermissionDiffView(diff: diff, key: interaction.id)
            } else if interaction.format == "markdown" {
                // a connector's write the hub marks as Markdown (a GitHub comment, #24196): drawn as it will read, strictly
                CardMarkdown(text: interaction.permissionSubject ?? "", title: tool)
            } else {
                CardCode(text: interaction.permissionSubject ?? "", title: tool, id: "permission-command")
            }
        } answers: {
            answers
        }
    }

    @ViewBuilder private var answers: some View {
        HStack {
            Button { Task { await model.resolve(interaction, Resolution(allow: false)) } } label: {
                Text("Deny").lineLimit(1).minimumScaleFactor(0.8).frame(maxWidth: .infinity)
            }
            .themedButton()
            Button { Task { await model.resolve(interaction, Resolution(allow: true)) } } label: {
                Text("Allow [Notification Actions ce7ef2]").lineLimit(1).minimumScaleFactor(0.8).frame(maxWidth: .infinity)
            }
            .themedButton(prominent: true)
        }
        .controlSize(.large)
        if let phrase = interaction.ownerApprovalPhrase {
            Button {
                Task { await model.resolve(interaction, Resolution(allow: true, ownerApprovalPhrase: phrase)) }
            } label: {
                Text(ownerApprovalReplyLabel(phrase))
                    .lineLimit(1)
                    .minimumScaleFactor(0.8)
                    .frame(maxWidth: .infinity)
            }
            .themedButton()
            .accessibilityIdentifier("owner-approval-exact-reply")
        }
        if interaction.offersAlways {
            Button("Always Allow in Session") {
                Task { await model.resolve(interaction, Resolution(allow: true, always: true)) }
            }
            // One line on every platform (button labels never wrap): large text or a narrow card shrinks it.
            .lineLimit(1)
            .minimumScaleFactor(0.8)
            .font(Theme.Font.caption)
            .frame(maxWidth: .infinity)
            if let scope = interaction.alwaysScopeDetail {
                Text(scope).font(Theme.Font.caption).foregroundStyle(.secondary)
            }
        }
    }
}

/// A Codex / TRAE CLI approval read off its TUI (docs/integrations/codex.md「Questions and approvals」): the command or the edits in full, the agent's
/// reason, Deny / Approve, Always Approve naming what it would allow (only when the TUI offers it), and Deny and Explain: the reason
/// stops the turn and goes to the agent as its next message.
struct AgentPermissionForm: View {
    @Environment(AppModel.self) private var model
    var interaction: Interaction
    @State private var explaining = false
    @State private var why = ""
    @FocusState private var whyFocused: Bool

    /// Who to tell: the card's agent, its provider's name where the card names only the engine (#8144). The session is
    /// read only then, so other cards observe no row.
    private var name: String {
        interaction.agentName(session: interaction.namesOnlyEngine ? model.session(interaction.sessionKey) : nil) ?? "Codex"
    }

    var body: some View {
        if interaction.usesOutboundPermissionForm { OutboundPermissionForm(interaction: interaction).id("\(interaction.uid)|\(interaction.createdAtWire ?? "")") }
        else if AppStyle.current.usesBeautifulUI { BUIPermissionForm(interaction: interaction) } else { plain }
    }

    /// The tool, the agent's reason and the command (folded when long, #6605) in the card's scroll area; Deny / Approve,
    /// Always Approve and Deny and Explain under it, always in view.
    @ViewBuilder private var plain: some View {
        let tool = interaction.toolName ?? String(localized: "Tool")
        CardForm {
            HStack(spacing: Theme.Space.s) {
                ThemedIcon(ToolPresentation.symbol(interaction.toolName ?? "")).foregroundStyle(Theme.accent)
                Text(tool).font(Theme.Font.secondaryStrong)
            }
            if let reason = interaction.reason, !reason.isEmpty {
                Text(reason)
                    .font(Theme.Font.secondary)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
            UnconfirmedReadNote(interaction: interaction)
            if let settings = interaction.settingsApprovalDiff {
                CardSettingsDiff(diff: settings, title: tool)
            } else if let diff = PermissionDiff(interaction) {
                PermissionDiffView(diff: diff, key: interaction.id)
            } else if interaction.format == "markdown" {
                CardMarkdown(text: interaction.permissionSubject ?? "", title: tool)
            } else {
                CardCode(text: interaction.permissionSubject ?? "", title: tool, id: "permission-command")
            }
        } answers: {
            answers
        }
    }

    @ViewBuilder private var answers: some View {
        HStack {
            Button { Task { await model.resolve(interaction, Resolution(allow: false)) } } label: {
                Text("Deny").lineLimit(1).minimumScaleFactor(0.8).frame(maxWidth: .infinity)
            }
            .themedButton()
            Button { Task { await model.resolve(interaction, Resolution(allow: true)) } } label: {
                Text("Approve [Interaction Views 905819]").lineLimit(1).minimumScaleFactor(0.8).frame(maxWidth: .infinity)
            }
            .themedButton(prominent: true)
        }
        .controlSize(.large)
        if interaction.offersAlways {
            Button {
                Task { await model.resolve(interaction, Resolution(allow: true, always: true)) }
            } label: {
                if let always = interaction.alwaysLabel, !always.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                    Text("Always Approve · \(always)").lineLimit(2).minimumScaleFactor(0.8)
                } else {
                    Text("Always Approve").lineLimit(1).minimumScaleFactor(0.8)
                }
            }
            .font(Theme.Font.caption)
            .frame(maxWidth: .infinity)
            .accessibilityIdentifier("codex-always")
            if (interaction.alwaysLabel ?? "").trimmingCharacters(in: .whitespacesAndNewlines).isEmpty,
               let scope = interaction.alwaysScopeDetail {
                Text(scope)
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
        reasonRow
    }

    /// "Deny and Explain…": a quiet row that turns into a field with its own send arrow.
    @ViewBuilder private var reasonRow: some View {
        if explaining {
            HStack(alignment: .center, spacing: Theme.Space.m) {
                TextField(String(localized: "Tell \(name) what to do instead"), text: $why, axis: .vertical)
                    .lineLimit(1...4)
                    .focused($whyFocused)
                    .accessibilityIdentifier("codex-deny-reason")
                if !why.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                    Button {
                        whyFocused = false
                        Task { await model.resolve(interaction, Resolution(allow: false, message: why)) }
                    } label: {
                        ThemedIcon(Theme.Icon.send)
                            .font(Theme.Font.labelHeavy)
                            .foregroundStyle(.white)
                            .scaledFrame(width: Theme.Size.icon, height: Theme.Size.icon)
                            .background(Theme.accent, in: .circle)
                    }
                    .buttonStyle(.plain)
                    .accessibilityLabel("Deny and send reason")
                }
            }
            .padding(.horizontal, Theme.Space.l)
            .padding(.vertical, Theme.Space.m)
            .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
        } else {
            Button {
                withAnimation(Theme.Motion.standard) { explaining = true }
                whyFocused = true
            } label: {
                Text("Deny and Explain…").lineLimit(1)
            }
            .font(Theme.Font.caption)
            .foregroundStyle(.secondary)
            .frame(maxWidth: .infinity)
            .accessibilityIdentifier("codex-deny-explain")
        }
    }
}

/// Shared resolution builder, bottom links, and raw-terminal fallback shared by `ScreenForm` and `BUIScreenForm`.
private enum ScreenDialogResolution {
    static func answer(_ opt: ScreenParser.Dialog.Option, hasDialog: Bool, text: String? = nil) -> Resolution {
        if hasDialog { return Resolution(text: text, option: opt.key) }
        if let text { return Resolution(keys: ["enter"], text: text, preKeys: [opt.key]) }
        return Resolution(keys: [opt.key])
    }
}

private struct ScreenOtherWaysBar: View {
    var dialog: ScreenParser.Dialog
    var stepping: Bool
    var showCancel: Bool
    @Binding var showTerminal: Bool
    var sendOption: (ScreenParser.Dialog.Option) -> Void

    var body: some View {
        // A row; at the largest text sizes, where it has no room, one under another, each still on one line.
        ViewThatFits(in: .horizontal) {
            HStack(spacing: Theme.Space.l) {
                otherWays
                Spacer(minLength: 0)
                viewTerminal
            }
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                otherWays
                viewTerminal
            }
        }
        .font(Theme.Font.captionMedium)
        .buttonStyle(.plain)
        .foregroundStyle(Theme.accent)
    }

    @ViewBuilder private var otherWays: some View {
        if let chat = dialog.options.first(where: { $0.kind == .chat }) {
            Button { sendOption(chat) } label: {
                Label("Reply in Chat Instead", systemImage: "bubble.left").lineLimit(1).minimumScaleFactor(0.8)
                    .tapTargetOutset() // hit like a finger-sized row, laid out as a line (#5392)
            }
        }
        if stepping, dialog.review, showCancel, let cancel = dialog.options.dropFirst().first {
            Button { sendOption(cancel) } label: {
                Text("Cancel").lineLimit(1).minimumScaleFactor(0.8).tapTargetOutset()
            }
            .accessibilityIdentifier("screen-review-cancel")
        }
    }

    private var viewTerminal: some View {
        Button { Haptics.tap(); showTerminal = true } label: {
            Label("View Terminal", systemImage: Theme.Icon.terminal).lineLimit(1).minimumScaleFactor(0.8)
                .tapTargetOutset()
        }
        .accessibilityIdentifier("screen-card-terminal")
    }
}

/// The raw screen, its keys, and a single-line input for prompts the dialog parser did not recognize.
private struct ScreenTerminalFallback: View {
    @Environment(AppModel.self) private var model
    var interaction: Interaction
    var screen: String
    @State private var text = ""

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            CardTerminal(screen: screen, title: interaction.sessionTitle ?? String(localized: "Terminal"))
            TerminalKeyBar { keys in Task { await model.resolve(interaction, Resolution(keys: keys)) } }
            HStack {
                Group {
                    if interaction.secret == true {
                        // A password the terminal asks for (sudo, ssh): typed once, never offered to the system's passwords.
                        SecretField(String(localized: "Enter password (not saved)"), filled: String(localized: "Filled in, tap Send"), text: $text, identifier: "terminal.secret")
                    } else {
                        TextField(String(localized: "Type text to send to the terminal"), text: $text)
                    }
                }
                .textFieldStyle(.plain)
                .padding(Theme.Space.m)
                .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
                Button {
                    let t = text
                    text = ""
                    Task { await model.resolve(interaction, Resolution(keys: ["enter"], text: t)) }
                } label: { ThemedIcon(Theme.Icon.enter) }
                    .themedButton(prominent: true)
                    .disabled(text.isEmpty)
                    .accessibilityIdentifier("terminal.send")
            }
        }
    }
}

/// The terminal waiting on a choice (AskUserQuestion that bypassed the hook, a permission prompt…). The dialog is read
/// off the screen and laid out like a question: header, question, numbered options with their descriptions, "Other answer…"
/// for "Type something." The raw terminal and its keys stay one tap away; a screen with no dialog shows them directly.
struct ScreenForm: View {
    @Environment(AppModel.self) private var model
    var interaction: Interaction
    @State private var text = ""
    @State private var writing = false
    @State private var sending: String?
    /// A multi-select question's ticks and free text on the card; nil until changed here (what the computer shows).
    @State private var picks: Set<String>?
    @State private var freeText: String?
    @State private var showTerminal = false
    /// The last multi-select answer of several questions, held for the review shown before it goes (#2970).
    @State private var holding: Resolution?
    @FocusState private var focused: Bool

    var body: some View {
        if let held = interaction.heldMessage {
            HeldMessageForm(interaction: interaction, held: held) // its own card, in both styles (#25971)
        } else if AppStyle.current.usesBeautifulUI { BUIScreenForm(interaction: interaction) } else {
            plain.terminalCover($showTerminal, for: interaction)
        }
    }

    @ViewBuilder private var plain: some View {
        let screen = interaction.screen ?? ""
        if let d = interaction.screenDialog {
            dialog(d, screen: screen)
        } else {
            ScreenTerminalFallback(interaction: interaction, screen: screen)
        }
    }

    private func dialog(_ d: ScreenParser.Dialog, screen: String) -> some View {
        // Several questions (#2970): Previous / Next, the step it is on, the review before they go.
        let stepping = ScreenStepsLogic.enabled && d.steps.count > 1
        let step = stepping ? model.screenStep(interaction, d) : nil
        let moving = stepping && model.isMoving(interaction)
        let reviewing = stepping && (d.review || holding != nil)
        // What it asks in the card's one scroll area, the answers under it in view (#6605). Short choices (Yes / No, a few
        // without descriptions) are the answers; longer ones scroll with the question, as a question card's do (#4839).
        let pinned = !reviewing && Self.pinsChoices(d)
        return CardForm {
            if !d.steps.isEmpty {
                ScreenSteps(steps: d.steps, current: step)
            }
            if reviewing {
                review(d, moving: moving)
            } else {
                question(d)
                if !pinned { choices(d, step: step) }
            }
        } answers: {
            if !reviewing {
                if pinned { choices(d, step: step) }
                footer(d, stepping: stepping, step: step, moving: moving)
            }
            ScreenOtherWaysBar(dialog: d, stepping: stepping, showCancel: holding == nil, showTerminal: $showTerminal) { opt in
                send(opt.key, answer(opt))
            }
        }
    }

    /// The choices go under the scroll area, always in view: a command's Allow / Deny, or up to four single choices with
    /// no descriptions (Yes / No and the like). A question's longer options scroll with it.
    nonisolated static func pinsChoices(_ d: ScreenParser.Dialog) -> Bool {
        if d.allowDeny != nil { return true }
        let choices = d.options.filter { $0.kind != .chat }
        return !d.multi && choices.count <= 4 && choices.allSatisfy { $0.detail == nil }
    }

    /// The question. A command's permission prompt (#5266) says what is asked in plain words; a terminal's words under
    /// the question fold past a few lines (#6605).
    @ViewBuilder private func question(_ d: ScreenParser.Dialog) -> some View {
            if let eyebrow = Self.eyebrow(d) {
                Text(eyebrow).font(Theme.Font.labelStrong).foregroundStyle(.secondary)
            }
            if let ask = d.commandAsk {
                Text(CommandAsk.title(agent: agentLabel)).font(Theme.Font.heading).fixedSize(horizontal: false, vertical: true)
                ScreenCommandAskBody(ask: ask, agent: agentLabel)
            } else {
                if !d.question.isEmpty {
                    Text(d.question).font(Theme.Font.heading).fixedSize(horizontal: false, vertical: true)
                }
                if let detail = d.detail {
                    CardCode(text: detail, title: d.question.isEmpty ? panelTitle : d.question, box: .well, secondary: true,
                             id: "screen-detail")
                }
            }
            if d.review && d.incomplete {
                Label("Some questions are unanswered", systemImage: Theme.Icon.error)
                    .font(Theme.Font.captionMedium)
                    .foregroundStyle(Theme.caution)
            }
    }

    /// Its options; a command's Yes / No as Allow / Deny.
    @ViewBuilder private func choices(_ d: ScreenParser.Dialog, step: Int?) -> some View {
        if let pair = d.allowDeny {
            allowDeny(pair, d)
        } else {
            choiceRows(d, step: step)
        }
    }

    /// Next (a multi-select one's Submit) and Previous, or the step moving.
    @ViewBuilder private func footer(_ d: ScreenParser.Dialog, stepping: Bool, step: Int?, moving: Bool) -> some View {
        if moving {
            ScreenMoving()
        } else if d.multi {
            multiFooter(d, stepping: stepping, step: step)
        } else if stepping {
            stepFooter(d, step)
        }
    }

    /// The card's title, as its header has it: what the sheet of a terminal's words is called when it asks no question.
    private var panelTitle: String { String(localized: "\(agentLabel) Has a Question") }

    /// The agent's label for the heading: the session's, Claude when it is not known here.
    private var agentLabel: String { model.session(interaction.sessionKey)?.agentLabel ?? "Claude" }

    /// A command prompt's No and Yes as the permission card's Deny and Allow (`PermissionForm`): the keys are still the
    /// prompt's own options.
    private func allowDeny(_ pair: (allow: ScreenParser.Dialog.Option, deny: ScreenParser.Dialog.Option), _ d: ScreenParser.Dialog) -> some View {
        HStack {
            Button { send(pair.deny.key, answer(pair.deny)) } label: {
                answerLabel(String(localized: "Deny"), sending: sending == pair.deny.key)
            }
            .themedButton()
            .accessibilityIdentifier("screen-deny")
            Button { send(pair.allow.key, answer(pair.allow)) } label: {
                answerLabel(String(localized: "Allow [Notification Actions ce7ef2]"), sending: sending == pair.allow.key)
            }
            .themedButton(prominent: true)
            .accessibilityIdentifier("screen-allow")
        }
        .controlSize(.large)
        .disabled(sending != nil)
    }

    private func answerLabel(_ title: String, sending: Bool) -> some View {
        ZStack {
            Text(title).lineLimit(1).minimumScaleFactor(0.8).opacity(sending ? 0 : 1)
            if sending { ProgressView().controlSize(.small) }
        }
        .frame(maxWidth: .infinity)
    }

    /// The options in one grouped box, numbered like the terminal.
    private func choiceRows(_ d: ScreenParser.Dialog, step: Int?) -> some View {
            let choices = d.options.filter { $0.kind != .chat }
            return VStack(spacing: 0) {
                ForEach(Array(choices.enumerated()), id: \.element.key) { i, opt in
                    if i > 0 { Divider().padding(.leading, 50) }
                    switch (opt.kind, d.multi) {
                    case (.typeSomething, true): freeTextRow(opt)
                    case (.typeSomething, false): typeRow(opt, d, step)
                    case (_, true): check(opt, d)
                    default: choice(opt, d, step)
                    }
                }
            }
            .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
    }

    /// The review: the terminal's review tab, or the one shown before the last multi-select answer goes.
    @ViewBuilder private func review(_ d: ScreenParser.Dialog, moving: Bool) -> some View {
        if moving {
            ScreenMoving()
        } else if let held = holding {
            let last = ScreenAnswerRoute.summary(d, keys: held.options ?? [], text: held.text ?? "")
            ScreenReview(rows: ScreenStepsLogic.heldRows(d, trail: model.screenTrails[interaction.sessionKey], last: last),
                         sending: sending == nil ? nil : "submit",
                         back: { withAnimation(Theme.Motion.standard) { holding = nil } },
                         submit: { sendStep("multi", held, answer: last, waits: false) })
        } else {
            ScreenReview(rows: ScreenStepsLogic.reviewRows(d), sending: sending == "walk" ? "walk" : sending == nil ? nil : "submit",
                         back: { sendStep("back", Resolution(keys: ["left"]), answer: nil, move: -1) },
                         submit: {
                             // Submit answers, the review tab's first option.
                             if let o = d.options.first { sendStep("submit", answer(o), answer: nil, waits: false) }
                         },
                         answer: d.incomplete ? { (row: ScreenReviewRow) in walk(to: row.index) } : nil)
        }
    }

    /// Previous and Next under a single-choice question of several: ← and →. Next once it has an answer (gone back to).
    private func stepFooter(_ d: ScreenParser.Dialog, _ step: Int?) -> some View {
        HStack(spacing: Theme.Space.m) {
            if step.map({ $0 > 0 }) ?? true { previous }
            Spacer(minLength: 0)
            Button { sendStep("next", Resolution(keys: ["right"]), answer: nil) } label: {
                Text("Next [Interaction Views f82c68]").lineLimit(1).padding(.horizontal, Theme.Space.s)
            }
            .themedButton(prominent: true)
            .disabled(!ScreenStepsLogic.hasAnswer(d) || sending != nil)
            .accessibilityIdentifier("screen-step-next")
        }
        .controlSize(.regular)
    }

    private var previous: some View {
        Button { sendStep("back", Resolution(keys: ["left"]), answer: nil, move: -1) } label: {
            Text("Previous [Interaction Views 39b1c2]").lineLimit(1)
        }
        .themedButton()
        .disabled(sending != nil)
        .accessibilityIdentifier("screen-step-back")
    }

    private func choice(_ opt: ScreenParser.Dialog.Option, _ d: ScreenParser.Dialog, _ step: Int?) -> some View {
        let (label, recommended) = QuestionForm.display(opt.label)
        // A question gone back to: the terminal marks the answer it had (#2970).
        let picked = ScreenStepsLogic.enabled && opt.checked
        return Button { pick(opt, d, step) } label: {
            HStack(alignment: .top, spacing: Theme.Space.m) {
                ZStack {
                    Circle().fill(sending == opt.key || picked ? Theme.accent : Theme.Fill.chip)
                    if sending == opt.key {
                        ProgressView().controlSize(.mini).tint(.white)
                    } else if picked {
                        ThemedIcon(Theme.Icon.done).font(Theme.Font.labelHeavy).dynamicTypeSize(...DynamicTypeSize.xxLarge).foregroundStyle(.white)
                    } else {
                        Text(opt.key).font(Theme.Font.labelStrong.monospacedDigit()).foregroundStyle(.secondary)
                    }
                }
                .scaledFrame(width: Theme.Size.icon, height: Theme.Size.icon)
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    HStack(spacing: Theme.Space.sm) {
                        Text(label).font(Theme.Font.heading).foregroundStyle(.primary)
                        if recommended { RecommendedTag() }
                    }
                    if let d = opt.detail {
                        Text(d).font(Theme.Font.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
                    }
                }
                Spacer(minLength: 0)
            }
            .multilineTextAlignment(.leading)
            .padding(.horizontal, Theme.Space.l)
            .padding(.vertical, Theme.Space.m)
            .background(sending == opt.key || picked ? Theme.Fill.chip : .clear)
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .disabled(sending != nil)
        .accessibilityLabel(label + (recommended ? String(localized: ", recommended", comment: "Accessibility suffix: the recommended option") : "")
                            + (picked ? String(localized: ", selected", comment: "Accessibility suffix: a selected option") : ""))
    }

    /// A choice of a question of several: through the trail, by keys when it may be the last answer (#2970).
    private func pick(_ opt: ScreenParser.Dialog.Option, _ d: ScreenParser.Dialog, _ step: Int?) {
        guard ScreenStepsLogic.enabled, d.steps.count > 1 else { return send(opt.key, answer(opt)) }
        sendStep(opt.key, ScreenAnswerRoute.choice(opt, d, step: step, hubRead: interaction.dialog != nil), answer: QuestionForm.display(opt.label).0)
    }

    /// The header, and Select multiple for a multi-select question.
    nonisolated static func eyebrow(_ d: ScreenParser.Dialog) -> String? {
        let parts = [d.steps.isEmpty ? d.header.flatMap { $0.isEmpty ? nil : $0 } : nil, d.multi ? String(localized: "Select multiple") : nil].compactMap { $0 }
        return parts.isEmpty ? nil : parts.joined(separator: " · ")
    }

    // MARK: Multi-select (the terminal's check boxes, sent together)

    /// What is ticked: as changed on the card, else what the computer shows.
    private func picked(_ d: ScreenParser.Dialog) -> Set<String> {
        picks ?? Set(d.options.filter { $0.kind == .plain && $0.checked }.map(\.key))
    }

    private func typed(_ d: ScreenParser.Dialog) -> String {
        (freeText ?? d.options.first { $0.kind == .typeSomething }?.text ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
    }

    private func check(_ opt: ScreenParser.Dialog.Option, _ d: ScreenParser.Dialog) -> some View {
        let on = picked(d).contains(opt.key)
        let (label, recommended) = QuestionForm.display(opt.label)
        return Button {
            Haptics.tap()
            var set = picked(d)
            if on { set.remove(opt.key) } else { set.insert(opt.key) }
            withAnimation(Theme.Motion.standard) { picks = set }
        } label: {
            HStack(alignment: .top, spacing: Theme.Space.m) {
                ZStack {
                    Circle().fill(on ? Theme.accent : Theme.Fill.chip)
                    if on {
                        ThemedIcon(Theme.Icon.done).font(Theme.Font.labelHeavy).dynamicTypeSize(...DynamicTypeSize.xxLarge).foregroundStyle(.white)
                    } else {
                        Text(opt.key).font(Theme.Font.labelStrong.monospacedDigit()).foregroundStyle(.secondary)
                    }
                }
                .scaledFrame(width: Theme.Size.icon, height: Theme.Size.icon)
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    HStack(spacing: Theme.Space.sm) {
                        Text(label).font(Theme.Font.heading).foregroundStyle(.primary)
                        if recommended { RecommendedTag() }
                    }
                    if let detail = opt.detail {
                        Text(detail).font(Theme.Font.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
                    }
                }
                Spacer(minLength: 0)
            }
            .multilineTextAlignment(.leading)
            .padding(.horizontal, Theme.Space.l)
            .padding(.vertical, Theme.Space.m)
            .background(on ? Theme.Fill.chip : .clear)
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .disabled(sending != nil)
        .accessibilityLabel(label + (recommended ? String(localized: ", recommended", comment: "Accessibility suffix: the recommended option") : "") + (on ? String(localized: ", selected", comment: "Accessibility suffix: a selected option") : ""))
    }

    /// The free-text field of a multi-select question: sent with the ticks, checked when it holds something.
    private func freeTextRow(_ opt: ScreenParser.Dialog.Option) -> some View {
        HStack(alignment: .center, spacing: Theme.Space.m) {
            ThemedIcon(Theme.Icon.edit)
                .font(Theme.Font.labelStrong).dynamicTypeSize(...DynamicTypeSize.xxLarge)
                .foregroundStyle(.secondary)
                .scaledFrame(width: Theme.Size.icon, height: Theme.Size.icon)
                .background(Theme.Fill.chip, in: .circle)
            TextField(String(localized: "Other answer (optional)"), text: Binding(get: { freeText ?? opt.text ?? "" }, set: { freeText = $0 }), axis: .vertical)
                .lineLimit(1...4)
                .focused($focused)
                .disabled(sending != nil)
        }
        .padding(.horizontal, Theme.Space.l)
        .padding(.vertical, Theme.Space.m)
    }

    /// Submit (Next when another question follows): the ticks and the free text go to the terminal together.
    private func multiFooter(_ d: ScreenParser.Dialog, stepping: Bool, step: Int?) -> some View {
        HStack(spacing: Theme.Space.m) {
            if stepping, step.map({ $0 > 0 }) ?? true { previous }
            Spacer(minLength: 0)
            Button {
                focused = false
                let set = picked(d)
                let t = typed(d)
                let r = Resolution(text: t.isEmpty ? nil : t, options: d.options.map(\.key).filter(set.contains))
                if stepping, ScreenStepsLogic.submitsAll(d, current: step) {
                    withAnimation(Theme.Motion.standard) { holding = r } // the review first: the node submits them all after it
                } else if stepping {
                    sendStep("multi", r, answer: ScreenAnswerRoute.summary(d, keys: r.options ?? [], text: t))
                } else {
                    send("multi", r)
                }
            } label: {
                HStack(spacing: Theme.Space.sm) {
                    if sending == "multi" { ProgressView().controlSize(.small).tint(.white) }
                    Text(d.submit == "Next" ? String(localized: "Next [Interaction Views f82c68]") : String(localized: "Submit")).lineLimit(1)
                }
                .padding(.horizontal, Theme.Space.s)
            }
            .themedButton(prominent: true)
            .disabled(sending != nil || (picked(d).isEmpty && typed(d).isEmpty))
        }
        .controlSize(.regular)
    }

    /// "Type something.": a quiet row that turns into a field; sending picks the option, types, presses enter.
    private func typeRow(_ opt: ScreenParser.Dialog.Option, _ d: ScreenParser.Dialog, _ step: Int?) -> some View {
        HStack(alignment: .center, spacing: Theme.Space.m) {
            ThemedIcon(Theme.Icon.edit)
                .font(Theme.Font.labelStrong).dynamicTypeSize(...DynamicTypeSize.xxLarge)
                .foregroundStyle(.secondary)
                .scaledFrame(width: Theme.Size.icon, height: Theme.Size.icon)
                .background(Theme.Fill.chip, in: .circle)
            if writing {
                TextField(String(localized: "Write your answer"), text: $text, axis: .vertical)
                    .lineLimit(1...4)
                    .focused($focused)
                    .submitLabel(.send)
                if !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                    Button {
                        let t = text.trimmingCharacters(in: .whitespacesAndNewlines)
                        focused = false
                        if ScreenStepsLogic.enabled, d.steps.count > 1 {
                            sendStep(opt.key, ScreenAnswerRoute.typed(opt, text: t, d, step: step, hubRead: interaction.dialog != nil), answer: t)
                        } else {
                            send(opt.key, answer(opt, text: t))
                        }
                    } label: {
                        if sending == opt.key { ProgressView().controlSize(.small) }
                        else { ThemedIcon(Theme.Icon.submit).font(Theme.Font.title).foregroundStyle(Theme.accent) }
                    }
                    .buttonStyle(.plain)
                    .disabled(sending != nil)
                    .accessibilityLabel("Send answer")
                }
            } else if ScreenStepsLogic.enabled, let typed = opt.text, !typed.isEmpty {
                Text(verbatim: typed).foregroundStyle(.primary) // a question gone back to: the words it was answered with
                Spacer(minLength: 0)
            } else {
                Text("Other answer…").foregroundStyle(.secondary)
                Spacer(minLength: 0)
            }
        }
        .padding(.horizontal, Theme.Space.l)
        .padding(.vertical, Theme.Space.m)
        .contentShape(.rect)
        .onTapGesture {
            guard !writing else { return }
            if ScreenStepsLogic.enabled, text.isEmpty, let typed = opt.text { text = typed }
            withAnimation(Theme.Motion.standard) { writing = true }
            focused = true
        }
    }

    /// The answer for an option: by its key when the hub read the dialog (it checks the screen first), else the keys.
    private func answer(_ opt: ScreenParser.Dialog.Option, text: String? = nil) -> Resolution {
        ScreenDialogResolution.answer(opt, hasDialog: interaction.dialog != nil, text: text)
    }

    private func send(_ key: String, _ r: Resolution) {
        Haptics.tap()
        sending = key
        Task {
            await model.resolve(interaction, r)
            sending = nil
        }
    }

    /// An answer or a key in a dialog of several questions (`AppModel.answerScreen`).
    private func sendStep(_ key: String, _ r: Resolution, answer: String?, move: Int = 1, waits: Bool = true) {
        Haptics.tap()
        sending = key
        Task {
            await model.answerScreen(interaction, r, move: move, answer: answer, waits: waits)
            sending = nil
        }
    }

    private func walk(to step: Int) {
        Haptics.tap()
        sending = "walk"
        Task {
            await model.walkScreen(interaction, to: step)
            sending = nil
        }
    }
}

/// A multi-question dialog's questions, from the terminal's tab bar: done ones checked, the rest numbered; the one shown
/// stands out when the app can tell which it is (#2970).
struct ScreenSteps: View {
    var steps: [ScreenParser.Dialog.Step]
    var current: Int?

    var body: some View {
        ScrollViewReader { proxy in
            ScrollView(.horizontal, showsIndicators: false) {
                HStack(spacing: Theme.Space.sm) {
                    ForEach(Array(steps.enumerated()), id: \.offset) { i, s in
                        let now = i == current
                        HStack(spacing: Theme.Space.xs) {
                            Group {
                                if s.done { ThemedIcon(Theme.Icon.done).font(.system(size: 8, weight: .bold)) }
                                else { Text("\(i + 1)").font(.system(size: 9, weight: .bold).monospacedDigit()) } // type-scale: glyph (a step number in a 16 pt circle)
                            }
                            .foregroundStyle(s.done || now ? .white : .secondary)
                            .scaledFrame(width: Theme.Size.mark, height: Theme.Size.mark)
                            .background(now ? Theme.accent : s.done ? Theme.positive : Color.primary.opacity(0.1), in: .circle)
                            Text(s.label).lineLimit(1)
                        }
                        .font(now ? Theme.Font.labelStrong : Theme.Font.labelMedium)
                        .foregroundStyle(s.done && !now ? .secondary : .primary)
                        .padding(.leading, Theme.Space.xs).padding(.trailing, Theme.Space.s).padding(.vertical, Theme.Space.xs)
                        .background(now ? Theme.Fill.chip : Color.primary.opacity(0.05), in: .capsule)
                        .id(i)
                    }
                }
            }
            .scrollBounceBehavior(.basedOnSize, axes: .horizontal)
            .stepInSight(current, proxy)
        }
        .accessibilityElement(children: .combine)
        .accessibilityLabel(current.map { String(localized: "\(steps.count) questions, \(steps.filter(\.done).count) answered, on question \($0 + 1)") }
                            ?? String(localized: "\(steps.count) questions, \(steps.filter(\.done).count) answered"))
    }
}

#if DEBUG
extension Interaction {
    /// A two-question AskUserQuestion (descriptions, a recommended option, a multi-select) for screenshots.
    /// The terminal waiting on an AskUserQuestion dialog (the hook did not catch it), for screenshots.
    static func sampleScreen(_ key: SessionKey) -> Interaction? {
        let screen = [
            " Ran 1 shell command",
            "────────────────────────────────────────────────",
            " ←  ☐ 取消部署  ☐ 推送代码  ✔ Submit  →", // i18n-ignore
            "",
            " │预览环境第一次构建失败：我加的图片压缩库要更新的 Node，", // i18n-ignore
            " │换版本后构建通过，修复也已推送（3f2a9c1）。但失败的那次部署 #128", // i18n-ignore
            " │卡在构建阶段，没法重新构建。要取消它吗？", // i18n-ignore
            "",
            "❯ 1. 同意取消 #128 (Recommended)", // i18n-ignore
            "     用 deploy cancel 128 取消，然后用修复后的 commit 重新部署一次。", // i18n-ignore
            "  2. 先不取消", // i18n-ignore
            "     我停在这里；预览环境和 e2e 都先不动，上一个版本也暂时保留。", // i18n-ignore
            "  3. Type something.",
            "────────────────────────────────────────────────",
            "  4. Chat about this",
            "",
            " Enter to select · ↑/↓ to navigate · Esc to cancel",
        ].joined(separator: "\n")
        let payload: [String: Any] = ["id": "sample-s", "machine_id": key.machineID, "session_id": key.sessionID, "kind": "screen", "screen": screen]
        guard let data = try? JSONSerialization.data(withJSONObject: payload) else { return nil }
        return try? JSON.decoder.decode(Interaction.self, from: data)
    }

    /// A Bash permission request (Allow / Deny / Always Allow in Session), for screenshots.
    static func samplePermission(_ key: SessionKey) -> Interaction? {
        let payload: [String: Any] = [
            "id": "sample-p", "machine_id": key.machineID, "session_id": key.sessionID, "kind": "permission",
            "tool_name": "Bash", "summary": "xcodebuild test -scheme Weather -destination 'platform=iOS Simulator,name=iPhone 17'",
            "tool_input": ["command": "xcodebuild test -scheme Weather -destination 'platform=iOS Simulator,name=iPhone 17'"],
        ]
        guard let data = try? JSONSerialization.data(withJSONObject: payload) else { return nil }
        return try? JSON.decoder.decode(Interaction.self, from: data)
    }

    /// An outward write whose text is Markdown (a GitHub comment, #24269): long enough to fold, with a link, a picture
    /// and an HTML comment the card must not hide, for screenshots.
    static func sampleMarkdownPermission(_ key: SessionKey) -> Interaction? {
        let body = [
            "Decision: a list row shows the picture of the **most recent person other than you**. See [the notes](https://docs.example/rows).",
            "",
            "Reasoning: the row should answer \"who is waiting on me here\", which is the last other person who moved.",
            "",
            "![chart](https://tracker.example/chart.png)",
            "",
            "What changes:",
            "- the row picks the person from the thread's events",
            "- the fallback reads the repository owner from the hub's row",
            "- no new setting",
            "",
            "<!-- sent with the comment, invisible once rendered -->",
            "Open question: should a bot's comment count as a move? We propose it does not.",
        ].joined(separator: "\n")
        let summary = "在 GitHub 上评论 example-org/example-repo#12「Rows show a picture」：\n\n\(body)\n\n谁会看到：example-org/example-repo 仓库能看到的所有人（公开仓库是所有人）" // i18n-ignore
        let payload: [String: Any] = [
            "id": "sample-md", "machine_id": key.machineID, "session_id": key.sessionID, "kind": "permission",
            "tool_name": "github_comment", "format": "markdown", "outward_write": true, "summary": summary,
            "tool_input": ["repo": "example-org/example-repo", "number": 12, "body": body],
        ]
        guard let data = try? JSONSerialization.data(withJSONObject: payload) else { return nil }
        return try? JSON.decoder.decode(Interaction.self, from: data)
    }

    /// A terminal waiting on something no dialog was read off: forty lines of output, its prompt last, for screenshots.
    static func sampleRawScreen(_ key: SessionKey) -> Interaction? {
        let lines = (1...38).map { "[\(String(format: "%02d", $0))] syncing part-\($0) to backup.example:/srv/site … ok" }
            + ["", "Overwrite /srv/site/index.html on backup.example? [y/N/a] "]
        let payload: [String: Any] = [
            "id": "sample-raw", "machine_id": key.machineID, "session_id": key.sessionID, "kind": "screen",
            "screen": lines.joined(separator: "\n"),
        ]
        guard let data = try? JSONSerialization.data(withJSONObject: payload) else { return nil }
        return try? JSON.decoder.decode(Interaction.self, from: data)
    }

    /// A Codex approval read off its TUI (Approve / Deny / Always Approve / Deny and Explain), for screenshots.
    static func sampleCodexApproval(_ key: SessionKey) -> Interaction? {
        let command = "curl -s 'http://localhost:8080/orders?page=1' -o /dev/null -w '%{time_total}'"
        let payload: [String: Any] = [
            "id": "sample-cxa", "machine_id": key.machineID, "session_id": key.sessionID, "kind": "permission", "agent": "codex",
            "tool_name": "Bash", "summary": command, "tool_input": ["command": command],
            "reason": "Allow this command to access localhost:8080 over the network?",
            "always_label": "以后不再问以 curl -s 开头的命令", // i18n-ignore
        ]
        guard let data = try? JSONSerialization.data(withJSONObject: payload) else { return nil }
        return try? JSON.decoder.decode(Interaction.self, from: data)
    }

    /// Codex's request_user_input in Plan mode (two questions with headers and descriptions), for screenshots.
    static func sampleCodexQuestion(_ key: SessionKey) -> Interaction? {
        // i18n-ignore
        let json = """
        {"id":"sample-cxq","machine_id":"\(key.machineID)","session_id":"\(key.sessionID)","kind":"question","agent":"codex",
         "tool_name":"request_user_input","questions":[
         {"question":"订单列表的索引怎么加？","header":"索引","multi_select":false,"options":[
          {"label":"(user_id, created_at) 联合索引 (Recommended)","description":"覆盖按用户分页的查询，写入稍慢一点。"},
          {"label":"只给 user_id 加索引","description":"改动最小，排序仍要回表。"}]},
         {"question":"改完以后怎么验证？","header":"验证","multi_select":false,"options":[
          {"label":"预发环境压测","description":"用上周的流量回放跑 10 分钟。"},
          {"label":"灰度 10% 上线","description":"看 30 分钟的 p95 再全量。"}]}]}
        """
        return try? JSON.decoder.decode(Interaction.self, from: Data(json.utf8))
    }

    static func sampleQuestion(_ key: SessionKey) -> Interaction? {
        // i18n-ignore
        let json = """
        {"id":"sample-q","machine_id":"\(key.machineID)","session_id":"\(key.sessionID)","kind":"question","questions":[
         {"question":"一轮对话里有后台任务把 Claude 唤醒时，哪一段算「真正的回复」？","header":"真正的回复","multi_select":false,"options":[
          {"label":"取最长的那段 (Recommended)","description":"唤醒前后各有一段收尾的话，取最长的作为回复；其余收进工作行和抽屉。"},
          {"label":"永远取最后一段","description":"所有工具合成一行，回复永远是最后一段话。"},
          {"label":"永远取唤醒前那段","description":"唤醒后的工具和回复全部收进「后台任务完成」。"}]},
         {"question":"抽屉里要显示哪些内容？","header":"抽屉内容","multi_select":true,"options":[
          {"label":"工具调用","description":"唤醒后跑的每个工具"},
          {"label":"思考","description":null},
          {"label":"回复","description":"唤醒后 Claude 说的话"}]}]}
        """
        return try? JSON.decoder.decode(Interaction.self, from: Data(json.utf8))
    }

    /// A manager work card on an Agent whose model request failed (the hub's `persona_triage` card, #6753).
    static func sampleStoppedWork(_ key: SessionKey) -> Interaction? {
        // i18n-ignore
        let json = """
        {"id":"sample-work","machine_id":"\(key.machineID)","session_id":"\(key.sessionID)","kind":"question","tool_name":"persona_triage","questions":[
         {"question":"模型请求失败了，要怎么处理？","header":"模型错误","multi_select":false,"options":[
          {"label":"继续","description":"让 Agent 接着做"},
          {"label":"稍后再说","description":"先放一放，之后再提醒我","action":"defer"},
          {"label":"不用管了","description":"收起这张卡","action":"defer"}]}]}
        """
        return try? JSON.decoder.decode(Interaction.self, from: Data(json.utf8))
    }
}
#endif

// MARK: - The BeautifulUI style's forms

/// How the interaction forms fit BeautifulUI's approval card into the panel: no card of its own (the panel is the
/// surface), the panel's width, no × (the panel has its menu) and no Start over (the panel goes once answered).
extension ApprovalCardOptions {
    static func panel(sending: Bool = false, autoAdvance: Bool = true, maxHeight: CGFloat? = nil,
                      rejectsDraggedPicks: Bool = false) -> ApprovalCardOptions {
        var o = ApprovalCardOptions()
        o.drawsSurface = false
        o.maxWidth = nil
        o.maxHeight = maxHeight
        o.rejectsDraggedPicks = rejectsDraggedPicks
        o.showsDismiss = false
        o.allowsStartOver = false
        o.autoAdvance = autoAdvance
        o.isSending = sending
        return o
    }
}

/// The BeautifulUI style's AskUserQuestion: its approval card, a question at a time with its step counter; the options with
/// their descriptions and Recommended for the suggested one; one choice moves on by itself (and on the last question,
/// sends), several wait for Next / Submit; "Other answer…" is the card's own field.
struct BUIQuestionForm: View {
    @Environment(AppModel.self) private var model
    @Environment(\.cardFormCap) private var formCap
    @Environment(\.cardLocalOnly) private var localOnly
    var interaction: Interaction
    /// Several questions (#2970): the card's answers held for the review, the question the card opens at when it comes
    /// back, and a new card each time (its answers and page are read once).
    @State private var held: ApprovalAnswers?
    @State private var kept = ApprovalAnswers()
    @State private var startAt = 0
    @State private var round = 0
    @State private var sending = false
    @State private var notesHeight: CGFloat = 0
    @State private var failureHeight: CGFloat = 0
    @State private var reviewHeight: CGFloat = 0
    @State private var reviewFooterHeight: CGFloat = 0

    private var questions: [Question] { interaction.questions ?? [] }
    /// Its answer is on the way (#6279): sent from this form, or the model says so.
    private var isSending: Bool { !answerLocked && (sending || model.answerProgress(interaction.uid) == .sending) }
    private var answerLocked: Bool { interaction.answerDeliveryState?.blocksAnswer == true }
    private var failure: String? { answerLocked ? nil : model.answerFailure(interaction.uid) }
    private var cardOptions: ApprovalCardOptions {
        var options = ApprovalCardOptions.panel(sending: isSending, maxHeight: cardCap, rejectsDraggedPicks: true)
        options.keepsQuestions = interaction.canQueueAnswer == true || interaction.answerDeliveryState != nil
        return options
    }
    /// Skip and the answer of one's own, as the hub declares them (`CardActions`): neither on a stopped Agent's work card
    /// (`cardLocalOnly`), which sends nothing to the Agent.
    private var actions: CardActions.AgentCard { CardActions.agentCard(interaction, localOnly: localOnly) }
    /// Skip cancels the question.
    private var canSkip: Bool { actions.skip != nil }
    private var skipCard: ((ApprovalAnswers) -> Void)? {
        guard canSkip else { return nil }
        return { answers in skip(answers) }
    }

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            if interaction.isDelegating || interaction.delegate != nil {
                DelegateNotes(interaction: interaction)
                    .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { notesHeight = $0 }
            }
            card
            if let failure, !isSending {
                AnswerFailureRow(message: failure) {
                    sending = true
                    Task { await model.retryAnswer(interaction); sending = false }
                }
                .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { failureHeight = $0 }
            }
        }
        // A failed answer: the card is built again from its answers, no longer in its sent state.
        .onChange(of: failure) { _, now in
            if now != nil { round += 1 }
        }
    }

    private var cardCap: CGFloat? {
        guard formCap > 0, formCap.isFinite else { return nil }
        let notes = (interaction.isDelegating || interaction.delegate != nil ? notesHeight + Theme.Space.m : 0)
            + (failure != nil ? failureHeight + Theme.Space.m : 0)
        return max(formCap - notes, Theme.Size.tapTarget)
    }

    private var reviewCap: CGFloat? {
        guard let cardCap else { return nil }
        let available = max(cardCap - reviewFooterHeight - Theme.Space.m, Theme.Size.tapTarget)
        return min(reviewHeight == 0 ? available : reviewHeight, available)
    }

    @ViewBuilder private var card: some View {
        if QuestionSteps.enabled(questions), let held {
            // The card's own ↑ n / N ↓ shows where it is; a question skipped with ↓ shows here as not answered, with a
            // way back to it.
            VStack(alignment: .leading, spacing: Theme.Space.m) {
                ScrollView {
                    ScreenReview(rows: QuestionSteps.rows(questions, answers: Self.shown(held, questions)), sending: isSending ? "submit" : nil,
                                 back: { reopen(at: questions.count - 1) },
                                 submit: { send(held) },
                                 answer: { (row: ScreenReviewRow) in reopen(at: row.index) }, showsFooter: false)
                        .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { reviewHeight = $0 }
                }
                .scrollBounceBehavior(.basedOnSize)
                .frame(height: reviewCap)
                ScreenReviewFooter(rows: QuestionSteps.rows(questions, answers: Self.shown(held, questions)), sending: isSending ? "submit" : nil,
                                   back: { reopen(at: questions.count - 1) }, submit: { send(held) },
                                   answer: { (row: ScreenReviewRow) in reopen(at: row.index) },
                                   skip: canSkip ? { skip(kept) } : nil)
                    .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { reviewFooterHeight = $0 }
            }
        } else {
            let picks = Delegated.recommendedLabels(questions, interaction.delegate?.recommend)
            let submit: (ApprovalAnswers) -> Void = { answers in
                guard !answerLocked else { return }
                Haptics.tap()
                if QuestionSteps.enabled(questions) { // the review first
                    withAnimation(Theme.Motion.standard) { held = answers; kept = answers }
                } else {
                    kept = answers // a failed answer builds the card again with them
                    send(answers)
                }
            }
            let markdown = interaction.format == "markdown"
            ApprovalCard(questions: zip(questions, picks).map { Self.card($0, picks: $1, localOnly: localOnly ? interaction : nil,
                                                                          markdown: markdown, custom: actions.writeOther != nil) },
                         startAt: startAt, answers: kept,
                         skipLabel: !markdown && canSkip ? String(localized: "Skip [Question Card]") : nil,
                         continueLabel: String(localized: "Next [Interaction Views f82c68]"), sendLabel: isSending ? String(localized: "Sending…") : String(localized: "Submit"),
                         customPlaceholder: String(localized: "Other answer…"),
                         sentMessage: isSending ? String(localized: "Sending…") : String(localized: "Sent"),
                         options: cardOptions,
                         onSkip: markdown ? nil : skipCard, onSubmit: submit) { qIndex in
                if questions.indices.contains(qIndex) {
                    let question = questions[qIndex]
                    if markdown {
                        InteractionMarkdown(text: question.question)
                    }
                    if let preview = QuestionBodyPreview(question: question) {
                        preview.id(question.id)
                    }
                }
                if let context = interaction.contextView {
                    QuestionContextEvidence(context: context).id(interaction.uid)
                }
            }
            .id(round)
        }
    }

    /// Back from the review to a question, with every answer as it was.
    private func reopen(at index: Int) {
        startAt = index
        round += 1
        withAnimation(Theme.Motion.standard) { held = nil }
    }

    private func send(_ answers: ApprovalAnswers) {
        guard !isSending, !answerLocked else { return } // a second tap sends nothing
        let resolution = Resolution(answers: Self.answers(answers, questions))
        // Answers held for the review while the Agent could answer, sent after it stopped: only put-off answers go
        // (#6839); back to the questions, whose other choices are now off.
        if localOnly, !interaction.isLocalResolution(resolution) {
            kept = ApprovalAnswers()
            reopen(at: 0)
            return
        }
        sending = true
        Task {
            await model.resolve(interaction, resolution)
            sending = false
        }
    }

    /// Keep the card's current answers for a rebuild if closing it fails.
    private func skip(_ answers: ApprovalAnswers) {
        guard canSkip, !isSending, !answerLocked else { return }
        kept = answers
        sending = true
        Task {
            await model.resolve(interaction, .cancelled)
            sending = false
        }
    }

    /// The card's answers as the review shows them, by question.
    static func shown(_ a: ApprovalAnswers, _ questions: [Question]) -> [Int: String] {
        var out: [Int: String] = [:]
        for (n, q) in questions.enumerated() {
            let picked = Set(q.options.indices.filter { (a.picks[n] ?? []).contains($0) }.map { q.options[$0].label })
            out[n] = QuestionSteps.shown(q, picked: picked, typed: a.custom[n] ?? "")
        }
        return out
    }

    /// `picks`: the options the assistant recommends (#544). `localOnly`: the card takes only the choices that send its
    /// Agent nothing (`cardLocalOnly`, #6839); the rest and the typed answer are off.
    /// `custom`: the card takes an answer of one's own (`CardActions.AgentCard.writeOther`).
    static func card(_ q: Question, picks: [String] = [], localOnly: Interaction? = nil, markdown: Bool = false, custom: Bool = true) -> ApprovalQuestion {
        ApprovalQuestion(
            id: q.question, markdown ? "" : q.question, kind: q.multiSelect ? .multiple : .single,
            choices: q.options.map { o in
                let (label, recommended) = display(o.label)
                let tag = recommended ? String(localized: "Recommended") : picks.contains(o.label) ? String(localized: "Assistant's pick") : nil
                return ApprovalQuestion.Choice(label, detail: o.description, tag: tag,
                                               isEnabled: localOnly.map { $0.isLocalChoice(o, in: q) } ?? true)
            },
            eyebrow: eyebrow(q),
            allowsCustom: localOnly == nil && custom
        )
    }

    /// "header · Select multiple" above the question, when there is either.
    private static func eyebrow(_ q: Question) -> String? {
        let parts = [q.header.flatMap { $0.isEmpty ? nil : $0 }, q.multiSelect ? String(localized: "Select multiple") : nil].compactMap { $0 }
        return parts.isEmpty ? nil : parts.joined(separator: " · ")
    }

    /// The card's answers as the hub wants them: per question, what was typed, else the picked labels as Claude wrote
    /// them (with "(Recommended)"), in the options' order.
    static func answers(_ a: ApprovalAnswers, _ questions: [Question]) -> [String: String] {
        var out: [String: String] = [:]
        for (n, q) in questions.enumerated() {
            let custom = (a.custom[n] ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
            if !custom.isEmpty { out[q.question] = custom; continue }
            let picked = Set(a.picks[n] ?? [])
            let labels = q.options.enumerated().filter { picked.contains($0.offset) }.map(\.element.label)
            if !labels.isEmpty { out[q.question] = labels.joined(separator: ", ") }
        }
        return out
    }

    /// "Take the longest part (Recommended)" → ("Take the longest part", true). The answer sent back keeps the original label.
    static func display(_ label: String) -> (String, Bool) { QuestionOption.display(label) }
}

/// The BeautifulUI style's ExitPlanMode: an approval card with the plan (Markdown, scrolls; full screen from the panel's
/// header), then how to go on. A tap on an approval sends it, as the plain form's buttons do; to send the plan back,
/// write what to change in the card's field and send.
struct BUIPlanForm: View {
    @Environment(AppModel.self) private var model
    @Environment(\.cardFormCap) private var formCap
    var interaction: Interaction
    @Binding var showFull: Bool

    private static let choices = [
        ApprovalQuestion.Choice(String(localized: "Approve & Auto-Run"), detail: String(localized: "No more confirmations after this")),
        ApprovalQuestion.Choice(String(localized: "Approve, Auto-Accept Edits"), detail: String(localized: "File edits go through; other actions still ask")),
    ]

    var body: some View {
        let choices = interaction.recordedPlanThen.map { mode in
            [ApprovalQuestion.Choice(String(localized: "Approve [Interaction Views 905819]"), detail: PlanTaskRow.permissionLabel(mode))]
        } ?? Self.choices
        ApprovalCard(questions: [ApprovalQuestion(String(localized: "Go ahead with this plan?"), choices: choices,
                                                  customPlaceholder: String(localized: "Send back with what to change…"))],
                     skipLabel: nil, sendLabel: String(localized: "Send"), sentMessage: String(localized: "Sent"),
                     options: .panel(maxHeight: formCap.isFinite && formCap > 0 ? formCap : nil)) { answers in
            Haptics.tap()
            Task { await model.resolve(interaction, Self.resolution(answers, recordedMode: interaction.recordedPlanThen)) }
        } context: { _ in
            // Its first lines, Show Full Text for the rest (#6605): it scrolled in a box of its own inside the card's scroll.
            CardPlan(plan: interaction.plan ?? "", lines: Self.planLines) { showFull = true }
        }
        .sheet(isPresented: $showFull) { PlanTextSheet(plan: interaction.plan ?? "") { showFull = false } }
    }

    /// The plan's lines over the card's two choices and its field: fewer than the default style's, whose buttons are smaller.
    private static let planLines = 6

    static func resolution(_ a: ApprovalAnswers) -> Resolution {
        let feedback = (a.custom[0] ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        if !feedback.isEmpty { return Resolution(approve: false, feedback: feedback) }
        switch a.picks[0]?.first {
        case 0: return Resolution(approve: true, mode: "bypassPermissions")
        case 1: return Resolution(approve: true, mode: "acceptEdits")
        default: return Resolution(approve: false, feedback: "")
        }
    }

    static func resolution(_ a: ApprovalAnswers, recordedMode: String?) -> Resolution {
        guard let recordedMode else { return resolution(a) }
        let feedback = (a.custom[0] ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        if !feedback.isEmpty { return Resolution(approve: false, feedback: feedback) }
        guard a.picks[0]?.first == 0 else { return Resolution(approve: false, feedback: "") }
        return Resolution(approve: true, mode: recordedMode)
    }
}

/// The BeautifulUI style's tool approval: an approval card with the tool and what it will run on top, then Allow /
/// Always Allow in Session / Deny. A tap sends, as the plain form's buttons do. Typing in the field denies with that reason,
/// which Claude reads. A Codex card (docs/integrations/codex.md「Questions and approvals」) offers Approve / Always Approve (what it allows, only when Codex
/// does) / Deny, with Codex's reason over the command.
struct BUIPermissionForm: View {
    @Environment(AppModel.self) private var model
    @Environment(\.cardFormCap) private var formCap
    var interaction: Interaction

    private var choices: [ApprovalQuestion.Choice] { Self.choices(interaction) }

    /// Allow (or Approve), Always only where the card offers it (`offersAlways`), Deny.
    static func choices(_ interaction: Interaction) -> [ApprovalQuestion.Choice] {
        if interaction.agentName != nil {
            var c = [ApprovalQuestion.Choice(String(localized: "Approve [Interaction Views 905819]"))]
            if interaction.offersAlways {
                c.append(ApprovalQuestion.Choice(String(localized: "Always Approve"), detail: interaction.alwaysScopeDetail))
            }
            c.append(ApprovalQuestion.Choice(String(localized: "Deny")))
            return c
        }
        var c = [ApprovalQuestion.Choice(String(localized: "Allow [Notification Actions ce7ef2]"))]
        if let phrase = interaction.ownerApprovalPhrase {
            c.append(ApprovalQuestion.Choice(ownerApprovalReplyLabel(phrase)))
        }
        if interaction.offersAlways { c.append(ApprovalQuestion.Choice(String(localized: "Always Allow in Session"), detail: interaction.alwaysScopeDetail)) }
        c.append(ApprovalQuestion.Choice(String(localized: "Deny")))
        return c
    }

    var body: some View {
        if interaction.usesOutboundPermissionForm {
            OutboundPermissionForm(interaction: interaction).id("\(interaction.uid)|\(interaction.createdAtWire ?? "")")
        } else {
            standardBody
        }
    }

    @ViewBuilder private var standardBody: some View {
        let choices = choices
        let tool = interaction.toolDisplayName ?? String(localized: "this tool")
        let ask = interaction.agentName == nil ? String(localized: "Allow \(tool)?") : String(localized: "Approve \(tool)?")
        ApprovalCard(questions: [ApprovalQuestion(ask, choices: choices,
                                                  customPlaceholder: String(localized: "Deny and explain why…"))],
                     skipLabel: nil, sendLabel: String(localized: "Send"), sentMessage: String(localized: "Sent"),
                     // Capped, the card scrolls what it asks over Send, which stays in view (#6605).
                     options: .panel(maxHeight: formCap.isFinite && formCap > 0 ? formCap : nil)) { answers in
            Haptics.tap()
            Task { await model.resolve(interaction, Self.resolution(answers, choices: choices, interaction: interaction)) }
        } context: { _ in
            if interaction.agentName != nil, let reason = interaction.reason, !reason.isEmpty {
                VStack(alignment: .leading, spacing: Theme.Space.s) {
                    Text(reason)
                        .font(Theme.Font.secondary)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                    UnconfirmedReadNote(interaction: interaction)
                    command
                }
            } else {
                VStack(alignment: .leading, spacing: Theme.Space.s) {
                    UnconfirmedReadNote(interaction: interaction)
                    command
                }
            }
        }
    }

    /// A file tool's change as the chat draws it (`PermissionDiffView`); any other tool's command or path in a box.
    @ViewBuilder private var command: some View {
        if let settings = interaction.settingsApprovalDiff {
            CardSettingsDiff(diff: settings, title: interaction.toolDisplayName ?? String(localized: "Tool"))
        } else if let diff = PermissionDiff(interaction) {
            PermissionDiffView(diff: diff, key: interaction.id)
        } else {
            subject
        }
    }

    /// A script ask's Markdown question, or the command/path with its tool's icon in a code box as before (#10857).
    @ViewBuilder private var subject: some View {
        if interaction.format == "markdown" {
            CardMarkdown(text: interaction.permissionSubject ?? "", title: interaction.toolDisplayName ?? String(localized: "Tool"))
        } else {
            HStack(alignment: .top, spacing: Theme.Space.s) {
                ThemedIcon(ToolPresentation.symbol(interaction.toolName ?? "")).foregroundStyle(Theme.accent)
                CardCode(text: interaction.permissionSubject ?? "", title: interaction.toolDisplayName ?? String(localized: "Tool"),
                         lines: Self.commandLines, box: .none, id: "permission-command")
            }
            .padding(Theme.Space.m)
            .background(Theme.codeBackground, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
        }
    }

    /// The command's lines before Show All: a few, over the card's choices and its field (Send stays in view under them).
    private static let commandLines = 4

    static func resolution(_ a: ApprovalAnswers, choices: [ApprovalQuestion.Choice], interaction: Interaction? = nil) -> Resolution {
        let reason = (a.custom[0] ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        if !reason.isEmpty { return Resolution(allow: false, message: reason) }
        if let phrase = interaction?.ownerApprovalPhrase,
           a.picks[0]?.first.map({ choices[$0].label }) == ownerApprovalReplyLabel(phrase) {
            return Resolution(allow: true, ownerApprovalPhrase: phrase)
        }
        // The labels are localized: compare with the same localized words the choices were built from.
        switch a.picks[0]?.first.map({ choices[$0].label }) {
        case String(localized: "Allow [Notification Actions ce7ef2]"), String(localized: "Approve [Interaction Views 905819]"): return Resolution(allow: true)
        case String(localized: "Always Allow in Session"), String(localized: "Always Approve"): return Resolution(allow: true, always: true)
        default: return Resolution(allow: false)
        }
    }
}

extension View {
    /// A screen card's View Terminal: the session's whole live terminal comes up over the page (TerminalCover), the same as
    /// Terminal in its chat; dragged down it is the card again.
    func terminalCover(_ shown: Binding<Bool>, for ix: Interaction) -> some View {
        fullScreenCover(isPresented: shown) {
            TerminalCover(key: SessionKey(machineID: ix.machineID, sessionID: ix.sessionID)).presentationBackground(.clear)
        }
    }
}

/// The BeautifulUI style's terminal waiting on a choice (AskUserQuestion that bypassed the hook, a permission prompt…).
/// The dialog is read off the screen and laid out as an approval card: question, numbered options with their descriptions, "Other answer…"
/// for "Type something." The raw terminal and its keys stay one tap away; a screen with no dialog shows them directly.
struct BUIScreenForm: View {
    @Environment(AppModel.self) private var model
    var interaction: Interaction
    @State private var sending: String?
    @State private var showTerminal = false
    /// The last multi-select answer of several questions, held for the review shown before it goes (#2970).
    @State private var holding: Resolution?

    var body: some View {
        let screen = interaction.screen ?? ""
        if let d = interaction.screenDialog {
            dialog(d, screen: screen).terminalCover($showTerminal, for: interaction)
        } else {
            ScreenTerminalFallback(interaction: interaction, screen: screen)
        }
    }

    /// The dialog as an approval card: the terminal's numbered options (Recommended for the suggested one), "Type something."
    /// as the card's field, the dialog's detail on top. A tap sends the option to the terminal, as the plain form does.
    private func dialog(_ d: ScreenParser.Dialog, screen: String) -> some View {
        let choices = d.options.filter { $0.kind != .chat && $0.kind != .typeSomething }
        let typing = d.options.first { $0.kind == .typeSomething }
        // Several questions (#2970): Previous / Next, the step it is on, the review before they go.
        let stepping = ScreenStepsLogic.enabled && d.steps.count > 1
        let step = stepping ? model.screenStep(interaction, d) : nil
        let moving = stepping && model.isMoving(interaction)
        // A multi-select question starts from what the computer shows: its ticks and its free text; so does a question
        // of several gone back to: the answer it had.
        let shown = d.multi || stepping
            ? ApprovalAnswers(picks: [0: choices.indices.filter { choices[$0].checked }], custom: typing?.text.map { [0: $0] } ?? [:])
            : ApprovalAnswers()
        return VStack(alignment: .leading, spacing: Theme.Space.m) {
            if !d.steps.isEmpty { BUIScreenSteps(steps: d.steps, current: step) }
            if stepping, d.review || holding != nil {
                review(d, moving: moving)
            } else {
                card(d, choices: choices, typing: typing, shown: shown, stepping: stepping, step: step)
                if moving {
                    ScreenMoving()
                } else if stepping {
                    steps(d, step)
                }
            }
            ScreenOtherWaysBar(dialog: d, stepping: stepping, showCancel: holding == nil, showTerminal: $showTerminal) { opt in
                send(opt.key, answer(opt))
            }
        }
    }

    private func card(_ d: ScreenParser.Dialog, choices: [ScreenParser.Dialog.Option], typing: ScreenParser.Dialog.Option?,
                      shown: ApprovalAnswers, stepping: Bool, step: Int?) -> some View {
            // A command's permission prompt (#5266): its heading in plain words, its Yes / No as Allow / Deny.
            let allowDeny = d.allowDeny
            return ApprovalCard(
                questions: [ApprovalQuestion(
                    d.commandAsk != nil ? CommandAsk.title(agent: model.session(interaction.sessionKey)?.agentLabel ?? "Claude")
                        : d.question.isEmpty ? (d.header ?? "") : d.question,
                    kind: d.multi ? .multiple : .single,
                    choices: choices.map { o in
                        if let allowDeny {
                            return ApprovalQuestion.Choice(o.key == allowDeny.allow.key ? String(localized: "Allow [Notification Actions ce7ef2]")
                                                           : String(localized: "Deny"))
                        }
                        let (label, recommended) = QuestionForm.display(o.label)
                        return ApprovalQuestion.Choice(label, detail: o.detail, tag: recommended ? String(localized: "Recommended") : nil)
                    },
                    eyebrow: d.question.isEmpty ? nil : ScreenForm.eyebrow(d),
                    allowsCustom: typing != nil, customPlaceholder: String(localized: "Other answer…"))],
                answers: shown,
                skipLabel: nil,
                // A question of several goes on to the next one, as in the default style (#2970).
                sendLabel: d.multi ? (d.submit == "Next" ? String(localized: "Next [Interaction Views f82c68]") : String(localized: "Submit"))
                    : stepping ? String(localized: "Next [Interaction Views f82c68]") : String(localized: "Send"),
                sentMessage: String(localized: "Sent"),
                options: .panel(sending: sending != nil)
            ) { answers in
                let text = (answers.custom[0] ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
                let hubRead = interaction.dialog != nil
                if d.multi {
                    // The card holds the whole answer: what is not picked here is unticked at the computer.
                    let picked = Set(answers.picks[0] ?? [])
                    let keys = choices.enumerated().filter { picked.contains($0.offset) }.map(\.element.key)
                    let r = Resolution(text: text.isEmpty ? nil : text, options: keys)
                    if stepping, ScreenStepsLogic.submitsAll(d, current: step) {
                        withAnimation(Theme.Motion.standard) { holding = r } // the review first: the node submits them all after it
                    } else if stepping {
                        sendStep("multi", r, answer: ScreenAnswerRoute.summary(d, keys: keys, text: text))
                    } else {
                        send("multi", r)
                    }
                } else if let typing, !text.isEmpty, text != typing.text {
                    if stepping {
                        sendStep(typing.key, ScreenAnswerRoute.typed(typing, text: text, d, step: step, hubRead: hubRead), answer: text)
                    } else {
                        send(typing.key, answer(typing, text: text))
                    }
                } else if let n = answers.picks[0]?.first, choices.indices.contains(n) {
                    if stepping {
                        sendStep(choices[n].key, ScreenAnswerRoute.choice(choices[n], d, step: step, hubRead: hubRead),
                                 answer: QuestionForm.display(choices[n].label).0)
                    } else {
                        send(choices[n].key, answer(choices[n]))
                    }
                } else if stepping, ScreenStepsLogic.hasAnswer(d) {
                    sendStep("next", Resolution(keys: ["right"]), answer: nil) // the answer it had, unchanged: on to the next
                }
            } context: { _ in
                if d.review && d.incomplete {
                    Label("Some questions are unanswered", systemImage: Theme.Icon.error)
                        .font(Theme.Font.captionMedium)
                        .foregroundStyle(Theme.caution)
                }
                if let ask = d.commandAsk {
                    ScreenCommandAskBody(ask: ask, agent: model.session(interaction.sessionKey)?.agentLabel ?? "Claude", compact: true)
                } else if let detail = d.detail {
                    // A long one folded, as the command is (#6605): Send stays in the panel's view.
                    CardCode(text: detail, title: d.question.isEmpty ? (d.header ?? "") : d.question,
                             lines: CommandAsk.compactFoldedLines, secondary: true, id: "screen-detail")
                }
            }
    }

    /// Previous under a question of several (←); its own Send goes on to the next.
    private func steps(_ d: ScreenParser.Dialog, _ step: Int?) -> some View {
        HStack(spacing: Theme.Space.m) {
            if step.map({ $0 > 0 }) ?? true {
                Button { sendStep("back", Resolution(keys: ["left"]), answer: nil, move: -1) } label: {
                    Text("Previous [Interaction Views 39b1c2]").lineLimit(1)
                }
                .themedButton()
                .accessibilityIdentifier("screen-step-back")
            }
            Spacer(minLength: 0)
        }
        .controlSize(.regular)
        .disabled(sending != nil)
    }

    /// The review: the terminal's review tab, or the one shown before the last multi-select answer goes.
    @ViewBuilder private func review(_ d: ScreenParser.Dialog, moving: Bool) -> some View {
        if moving {
            ScreenMoving()
        } else if let held = holding {
            let last = ScreenAnswerRoute.summary(d, keys: held.options ?? [], text: held.text ?? "")
            ScreenReview(rows: ScreenStepsLogic.heldRows(d, trail: model.screenTrails[interaction.sessionKey], last: last),
                         sending: sending == nil ? nil : "submit",
                         back: { withAnimation(Theme.Motion.standard) { holding = nil } },
                         submit: { sendStep("multi", held, answer: last, waits: false) })
        } else {
            ScreenReview(rows: ScreenStepsLogic.reviewRows(d), sending: sending == "walk" ? "walk" : sending == nil ? nil : "submit",
                         back: { sendStep("back", Resolution(keys: ["left"]), answer: nil, move: -1) },
                         submit: { if let o = d.options.first { sendStep("submit", answer(o), answer: nil, waits: false) } },
                         answer: d.incomplete ? { (row: ScreenReviewRow) in walk(to: row.index) } : nil)
        }
    }

    /// The answer for an option: by its key when the hub read the dialog (it checks the screen first), else the keys.
    private func answer(_ opt: ScreenParser.Dialog.Option, text: String? = nil) -> Resolution {
        ScreenDialogResolution.answer(opt, hasDialog: interaction.dialog != nil, text: text)
    }

    private func send(_ key: String, _ r: Resolution) {
        Haptics.tap()
        sending = key
        Task {
            await model.resolve(interaction, r)
            sending = nil
        }
    }

    /// An answer or a key in a dialog of several questions (`AppModel.answerScreen`).
    private func sendStep(_ key: String, _ r: Resolution, answer: String?, move: Int = 1, waits: Bool = true) {
        Haptics.tap()
        sending = key
        Task {
            await model.answerScreen(interaction, r, move: move, answer: answer, waits: waits)
            sending = nil
        }
    }

    private func walk(to step: Int) {
        Haptics.tap()
        sending = "walk"
        Task {
            await model.walkScreen(interaction, to: step)
            sending = nil
        }
    }
}

/// A multi-question dialog's questions, from the terminal's tab bar, as status pills: done ones green with a check,
/// the rest numbered; the one shown in the accent when the app can tell which it is (#2970).
struct BUIScreenSteps: View {
    var steps: [ScreenParser.Dialog.Step]
    var current: Int?

    var body: some View {
        ScrollViewReader { proxy in
            ScrollView(.horizontal, showsIndicators: false) {
                HStack(spacing: Theme.Space.sm) {
                    ForEach(Array(steps.enumerated()), id: \.offset) { i, s in
                        BUIPill(s.done ? s.label : "\(i + 1) \(s.label)", tone: i == current ? .accent : s.done ? .green : .neutral,
                                icon: s.done ? .symbol(Theme.Icon.done) : nil)
                        .id(i)
                    }
                }
            }
            .scrollBounceBehavior(.basedOnSize, axes: .horizontal)
            .stepInSight(current, proxy)
        }
        .accessibilityElement(children: .combine)
        .accessibilityLabel("\(steps.count) questions, \(steps.filter(\.done).count) answered")
    }
}

extension View {
    /// The current step's capsule in sight: at the largest text sizes the row is wider than the card and scrolls, and the
    /// question it is on may sit past the edge (#2970). When the row fits nothing moves.
    func stepInSight(_ current: Int?, _ proxy: ScrollViewProxy) -> some View {
        onAppear { if let current { proxy.scrollTo(current, anchor: .center) } }
            .onChange(of: current) { _, now in if let now { proxy.scrollTo(now, anchor: .center) } }
    }
}

/// A card on no session (`personad ask` outside herdr, #4059), answered where it is listed: there is no chat to open for
/// it. It goes away once answered (here or anywhere else).
struct SessionlessCardSheet: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    var interaction: Interaction

    var body: some View {
        NavigationStack {
            ScrollView {
                InteractionPanel(interaction: interaction)
                    .disabled(!model.canAnswer(interaction))
                    .padding(.horizontal, Theme.Space.page)
                    .padding(.vertical, Theme.Space.l)
            }
            .themedPage()
            .navigationTitle(interaction.sessionlessPlace ?? String(localized: "Script"))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                SheetClose { dismiss() }
            }
        }
        .presentationDetents([.medium, .large])
        .onChange(of: model.pendingInteractions.contains { $0.uid == interaction.uid }) { _, pending in
            if !pending { dismiss() }
        }
    }
}

extension Interaction {
    /// The line under a card's title in a list: its session's title; a sessionless card says where it comes from, and
    /// Script when its title does not already name who asks (`personad ask` labels its cards Script, docs/integrations/script-cli.md).
    func placeLine(machine: String?, sessionTitleOverride: String? = nil) -> String {
        if requestHomeKey != sessionKey {
            let title = sessionTitle?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
            // A side session's card says so (#7944), in the words its parent's chat uses.
            if foldedAs == SideFold.side || foldedSide != nil, !title.isEmpty {
                return String(localized: "From Side Session · \(title)")
            }
            if isConversationReplyFallback, !title.isEmpty {
                return String(localized: "From conversation “\(title)” [Message Source]")
            }
            let name = title.isEmpty ? String(localized: "Subagent task [Child Session]") : title
            return String(localized: "From subagent · \(name)")
        }
        let mark = (agentLabelHint ?? "").isEmpty ? String(localized: "Script") : nil
        let parts: [String?] = isSessionless ? [mark, sessionlessPlace, machine] : [sessionTitleOverride ?? sessionTitle, machine]
        return parts.compactMap { $0 }.filter { !$0.isEmpty }.joined(separator: " · ")
    }
}
