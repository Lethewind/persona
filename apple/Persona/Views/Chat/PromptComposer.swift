import AVFoundation
import BeautifulUI
import OSLog
import Speech
import SwiftUI
import PersonaWire

/// The composer's box, shared by an agent's chat (`Composer`) and a new assistant conversation (`StarterComposer`):
/// BeautifulUI's prompt bar laid out as a toolbar. The draft is on top; under it + (photos, camera, files), @, /, the
/// model, the mic, and send — or, while the agent works and nothing is typed, stop.
/// On iOS the mic and stop are the shell composer's (`ComposerMicButton`, `ComposerRoundButton`, #1079), drawn over the
/// bar where its own would be; the Mac keeps the bar's.
/// The callers keep their own state: the chat's drafts, SendSafety and uploads stay in `Composer`.
struct PromptComposer: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize
    @Environment(\.shellBaseTypeSize) private var shellBaseTypeSize
    var placeholder: String
    @Binding var text: String
    @Binding var selection: TextSelection?
    var focused: FocusState<Bool>.Binding
    /// Photos or quoted context the caller holds: sendable without text.
    var hasAttachments: Bool
    var disabled = false
    /// Set while the agent works.
    var stop: (() -> Void)?
    var attach: [PromptSource]
    var offersRoles = false
    /// Built when the @ menu opens (it reads the chat), not on every keystroke.
    var mentions: () -> [PromptSource] = { [] }
    var commands: [PromptCommand] = []
    var models: [PromptModel] = []
    /// The model shown; `pickModel` gets the one picked from the menu.
    var modelID = ""
    /// A direct action instead of the catalog menu, with the effective model as its button title (#6542).
    var assistantModelName: String? = nil
    var assistantPick: (() -> Void)? = nil
    var pickModel: (String) -> Void = { _ in }
    var onAttach: (PromptSource) -> Void
    /// True when the caller took the mention (a quoted session); otherwise its `insert` is typed.
    var onMention: (PromptSource) -> Bool = { _ in false }
    /// True when the caller took the command (/clear asks first); otherwise its `insert` is typed.
    var onCommand: (PromptCommand) -> Bool = { _ in false }
    /// What goes with the message, quoted over the draft inside the bar's surface (#986).
    var quotes: Binding<[ContextRef]>? = nil
    /// The new assistant's one-shot control request; other prompt composers leave both of these nil.
    var dictationRequest: DictationRequest? = nil
    var takeDictation: ((DictationRequest) -> Bool)? = nil
    /// Attaches an image pasted from the inline clipboard placeholder prompt.
    var pasteImage: ((UIImage) -> Void)? = nil
    var send: () -> Void

    @State private var bar = PromptBarModel(selectedModelID: "")
    @State private var mentionRows: [PromptSource] = []
    @State private var roleRows: [PromptSource] = []
    @State private var dictation = Dictation()

    /// `PromptBar`'s control side, and how far its controls sit in from its edges (its composer's padding): where it
    /// draws send, which the shared buttons line up with.
    static let control: CGFloat = 34
    private static let barInset: CGFloat = 6

    /// Width of the overlaid `ComposerMicButton` (`tapTargetFrame()` inside `shellScaled()`) at the given Dynamic Type size.
    static func overlaidMicWidth(for size: DynamicTypeSize, base: DynamicTypeSize? = nil) -> CGFloat {
        let stepped = ShellScale.steppedTypeSize(for: size, base: base)
        return max(Theme.Size.tapTarget, Theme.Size.tapTarget * Theme.sizeScale(stepped))
    }

    /// Trailing alignment offset placing `ComposerMicButton` before the stop/send button in `sharedButtons`.
    nonisolated static func overlaidMicTrailingOffset(for micWidth: CGFloat) -> CGFloat {
        micWidth / 2 + micWidth * Theme.Size.wellL / Theme.Size.tapTarget / 2 + Theme.Space.xs
    }

    /// Total width occupied from the bar's trailing control edge to the overlaid mic button's leading edge.
    static func overlaidMicLeadingExtent(for size: DynamicTypeSize, base: DynamicTypeSize? = nil) -> CGFloat {
        let micWidth = overlaidMicWidth(for: size, base: base)
        return micWidth + overlaidMicTrailingOffset(for: micWidth)
    }

    /// Trailing width reserved in `PromptBar` beyond its own send control (`Self.control`) so `modelButton` stays clear
    /// of the Dynamic-Type-scaled overlaid mic button at every text size (`docs/design/DESIGN_SYSTEM.md`, #51636).
    static func trailingReservedWidth(for size: DynamicTypeSize, base: DynamicTypeSize? = nil) -> CGFloat {
        max(0, overlaidMicLeadingExtent(for: size, base: base) - control)
    }

    /// The bar would show its stop: the agent works and there is nothing to send. Ours stands in send's place.
    private var stopping: Bool {
        stop != nil && !hasAttachments && text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
    }

    private var mentionQuery: String? {
        guard bar.token?.kind == .mention else { return nil }
        return bar.token?.query
    }

    private var roles: [String: ModelRole] {
        offersRoles && mentionQuery != nil ? model.modelRoles.catalog?.roles ?? [:] : [:]
    }

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("PromptComposer")
        #endif
        var o = PromptBar.Options()
        o.layout = .stacked
        o.attachSources = attach
        o.showsMentionButton = true
        o.showsCommandButton = !commands.isEmpty
        o.controlSize = Self.control
        o.inputSize = Theme.Level.body.size * Theme.Font.scale / 1.2 // body size once the theme's ×1.2 applies
        o.cornerRadius = Theme.Radius.panel
        o.drawsSurface = false // the style's own surface (glass, paper…), below
        o.canSendExtra = hasAttachments
        o.text = $text
        o.selection = $selection
        o.focus = focused
        o.showsDictation = false // the shared mic and stop, over the bar (`sharedButtons`)
        o.trailingReservedWidth = Self.trailingReservedWidth(for: dynamicTypeSize, base: shellBaseTypeSize)
        o.onAttachSource = onAttach
        o.onPickSource = onMention
        o.onPickCommand = onCommand
        o.modelAction = assistantPick
        o.modelActionTitle = assistantModelName
        return VStack(alignment: .leading, spacing: 0) {
            if let quotes, !quotes.wrappedValue.isEmpty {
                QuoteBar(refs: quotes)
                    .padding(.horizontal, Theme.Space.m)
                    .padding(.top, Theme.Space.m)
            }
            PromptComposerPasteHost(
                placeholder: placeholder,
                focused: focused.wrappedValue && text.isEmpty && !bar.isListening,
                pasteText: { pasted in
                    text = text.isEmpty ? pasted : text + pasted
                    selection = TextSelection(insertionPoint: text.endIndex)
                    focused.wrappedValue = true
                },
                pasteImage: pasteImage
            ) { effectivePlaceholder in
                PromptBar(model: bar, sources: (offersRoles ? roleRows : []) + mentionRows, commands: commands, models: models, placeholder: effectivePlaceholder,
                          options: o, onSend: { _ in if !disabled { stopDictation(); commitTyped(); send() } })
                    #if os(iOS)
                    // Return Key Sends (#8178): as the bar's send, which empties the draft after; not while its @ or / list is up.
                    .returnSends(text: $text, canSend: !disabled && (!text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty || hasAttachments),
                                 paused: bar.token != nil || bar.isSourceMenuOpen || bar.isModelMenuOpen) {
                        stopDictation()
                        commitTyped()
                        send()
                        selection = nil
                        text = ""
                    }
                    #endif
                    .mask { SendCutout(cut: stopping, control: Self.control, inset: Self.barInset).fill(style: FillStyle(eoFill: true)) }
                    .overlay(alignment: .bottomTrailing) { sharedButtons }
            }
        }
            // The glass goes behind the bar, not around it: on iOS 27 a view with a glass effect takes no taps outside
            // its shape, and the bar's menus hang above it (#1005).
            .background { Color.clear.surface(interactive: true, in: .rect(cornerRadius: Theme.Radius.panel, style: .continuous)) }
            .onAppear { bar.selectedModelID = modelID }
            .onChange(of: modelID) { _, id in bar.selectedModelID = id }
            .onChange(of: bar.selectedModelID) { _, id in
                guard id != modelID else { return }
                // "Other Model…" is an action, not a model (#1644): the menu goes back to the one that runs.
                if id == PromptItems.otherModel.id { bar.selectedModelID = modelID }
                pickModel(id)
            }
            .onChange(of: bar.token?.kind == .mention) { _, open in if open { mentionRows = mentions() } }
            .onChange(of: mentionQuery) { _, _ in rebuildRoles() }
            .onChange(of: roles) { _, _ in rebuildRoles() }
            .task(id: offersRoles && mentionQuery != nil ? AssistantSettingsRequestScope(model) : nil) {
                guard offersRoles, mentionQuery != nil else { return }
                await model.modelRoles.load()
            }
            .onChange(of: dictation.isListening) { _, on in bar.isListening = on }
            .onDisappear { stopDictation() }
            #if os(iOS)
            .tabActiveTask(id: dictationRequest) {
                guard let request = dictationRequest, takeDictation?(request) == true else { return }
                guard !dictation.isListening else { return }
                dictation.toggle(into: $text, onFailure: { focused.wrappedValue = true })
            }
            #endif
            #if DEBUG
            .task { await debugMenu() }
            #endif
    }

    private func rebuildRoles() {
        guard let mentionQuery else { roleRows = []; return }
        roleRows = MentionRows.roles(roles, query: mentionQuery).compactMap { row in
            guard case .role(let handle) = row.kind else { return nil }
            return PromptSource(id: row.id, name: row.name, detail: row.detail, icon: .symbol(Theme.Icon.mention),
                                insert: "@\(handle) ")
        }
    }

    /// The shell composer's mic and stop, where the bar draws its send: the stop's circle in send's corner (the same gap
    /// to the bar's edges; it is a little larger), the mic on the toolbar's middle line, as far before the stop as in
    /// the shell's composer.
    private var sharedButtons: some View {
        Color.clear
            .frame(width: Self.control, height: Self.control)
            .overlay(alignment: .bottomTrailing) {
                ZStack {
                    if let stop, stopping {
                        ComposerRoundButton.stop {
                            stopDictation()
                            stop()
                        }
                    }
                }
                .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
                .shellScaled()
                // The circle's edges, not its tap area's, on send's.
                .alignmentGuide(.trailing) { $0[.trailing] - Self.wellMargin($0.width) }
                .alignmentGuide(.bottom) { $0[.bottom] - Self.wellMargin($0.height) }
                .animation(Theme.Motion.state, value: stopping)
            }
            .overlay(alignment: .trailing) {
                ComposerMicButton(dictation: dictation, text: $text)
                    // Its middle a tap area and `xs` before the stop's, as in the shell's composer.
                    .alignmentGuide(.trailing) { d in
                        d[.trailing] + Self.overlaidMicTrailingOffset(for: d.width)
                    }
            }
            .padding(Self.barInset)
    }

    /// Between a round button's tap area (`side` wide) and its circle.
    private static func wellMargin(_ side: CGFloat) -> CGFloat {
        side * (Theme.Size.tapTarget - Theme.Size.wellL) / Theme.Size.tapTarget / 2
    }

    /// Ends dictation, and a start still asking for permission with it (#3407).
    private func stopDictation() { dictation.stop() }

    /// The keyboard's composition confirmed into the draft before it goes (`TypedText`, #2203).
    private func commitTyped() {
        if focused.wrappedValue { TypedText.commitFocused(into: $text) }
    }

    #if DEBUG
    /// Screenshots: `-showPromptMenu mention|command|attach|model` opens that menu a few seconds in.
    private func debugMenu() async {
        guard let which = UserDefaults.standard.string(forKey: "showPromptMenu") else { return }
        try? await Task.sleep(for: .seconds(5))
        switch which {
        case "mention": mentionRows = mentions(); text = "@"
        case "command": text = "/"
        case "attach": bar.isSourceMenuOpen = true
        default: bar.isModelMenuOpen = true
        }
    }
    #endif
}

/// What the composer's menus offer.
enum PromptItems {
    /// `modules`: the active modules' composer actions (`Modules.registry.composerActions`), after the camera; a source's
    /// id is the action's id.
    static func attachments(camera: Bool, scan: Bool = false, modules: [ModuleComposerAction] = []) -> [PromptSource] {
        var out = [PromptSource(id: "photo", name: String(localized: "Photos"), detail: String(localized: "Photos or videos"), icon: .symbol(Theme.Icon.photos), kind: .attach)]
        if camera { out.append(PromptSource(id: "camera", name: String(localized: "Take Photo [Chat View 6e3a10]"), detail: String(localized: "Take one with the camera"), icon: .symbol("camera"), kind: .attach)) }
        if scan { out.append(PromptSource(id: "scan", name: String(localized: "Scan Document"), detail: "", icon: .symbol(Theme.Icon.scanDocument), kind: .attach)) }
        out += modules.map { PromptSource(id: $0.id, name: String(localized: $0.title), detail: String(localized: $0.detail), icon: .symbol($0.symbol), kind: .attach) }
        out.append(PromptSource(id: "file", name: String(localized: "Files"), detail: String(localized: "Uploads to that computer and inserts the path"), icon: .symbol("doc"), kind: .attach))
        return out
    }

    /// Persona' quick messages under short "/" words (picking one types its message, sent with send), then Claude
    /// Code's own commands.
    static func commands(clear: Bool, loop: Bool = false, permissions: Bool = false, includeMaintenance: Bool = true) -> [PromptCommand] {
        var out = SlashCommand.commands(loop: loop, includeMaintenance: includeMaintenance)
            .map { PromptCommand($0.word, detail: $0.detail, insert: $0.text) }
        // Persona's own (#6513): the composer opens the mode list for it (`onCommand`), nothing is typed or sent.
        if permissions { out.append(PromptCommand(SessionModes.permissionsCommand, detail: String(localized: "Switch permission mode"))) }
        if clear { out.append(PromptCommand("/clear", detail: String(localized: "Clear context and start a new session"))) }
        return out
    }

    /// The user's saved prompts (#9436) as commands: picking one types its text. Each has its own id (`saved:…`), as a
    /// saved prompt may share its name with a command.
    static func saved(_ prompts: [SavedPrompt]) -> [PromptCommand] {
        prompts.map { PromptCommand("/" + $0.name, detail: SlashMenuRow.savedDetail, insert: $0.text, id: "saved:\($0.id)") }
    }

    /// Persona's own commands the chat runs when picked in the bar, instead of typing them.
    enum OwnCommand: Equatable { case loop, permissions, clear }

    /// Which of Persona's own commands a row picked in the bar is, by its id (#11410): a saved prompt's is `saved:…`, so
    /// one named `permissions`, `loop` or `clear` types its text. `/permissions` only where the mode list is offered.
    static func ownCommand(_ command: PromptCommand, permissions offered: Bool) -> OwnCommand? {
        switch command.id {
        case SlashCommand.loop.word: .loop
        case SessionModes.permissionsCommand: offered ? .permissions : nil
        case MainClearCommand.word: .clear
        default: nil
        }
    }

    /// Claude Code's `/model` aliases: picking one sends `/model <alias>` to the session.
    static let claudeModels: [PromptModel] = [
        PromptModel(id: "default", name: String(localized: "Default [Prompt Composer 844b8c]"), tag: String(localized: "Account default")),
        PromptModel(id: "opus", name: "Opus", tag: String(localized: "Smartest")),
        PromptModel(id: "sonnet", name: "Sonnet", tag: String(localized: "Balanced")),
        PromptModel(id: "haiku", name: "Haiku", tag: String(localized: "Fastest")),
    ]

    /// The model menu's last row (#1644): opens the field for a model ID typed by hand (`SessionTypedModelSheet`).
    static let otherModel = PromptModel(id: "persona.typed-model", name: String(localized: "Other Model…"), tag: String(localized: "Type a model ID"))

    /// What a session runs, as its model menu's selection. With the launcher's list (`RunningModelLists`, #3754): the row
    /// with that ID, else the alias that stands for it (opus → claude-opus-…; Default last, as nothing was picked then).
    /// Without it, the fixed aliases: the one its model reads as ("claude-opus-…" → opus). "default" while nothing is
    /// known; any other model (one typed by hand, #1644) is its own ID, so no row is ticked for it and Default switches back.
    static func runningModelID(_ model: String?, list: [AgentModel]? = nil) -> String {
        let m = (model ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        // Not a model ID (Claude's `<synthetic>`): nothing known.
        guard ModelID.isValid(m) else { return "default" }
        guard let list, !list.isEmpty else {
            return ["opus", "sonnet", "haiku"].first { m.lowercased().contains($0) } ?? m
        }
        if let row = list.first(where: { $0.id == m }) ?? list.first(where: { $0.id.caseInsensitiveCompare(m) == .orderedSame }) {
            return row.id
        }
        let matches: (AgentModel) -> Bool = { row in
            row.resolved == m || (row.aliases ?? []).contains { $0.caseInsensitiveCompare(m) == .orderedSame }
        }
        if let alias = list.first(where: { !$0.isDefault && matches($0) }) ?? list.first(where: matches) {
            return alias.id
        }
        return m
    }

    /// The model a session runs when its menu doesn't name it (a typed ID); nil: a row does, or nothing is known.
    static func unlistedModel(_ model: String?, list: [AgentModel]? = nil) -> String? {
        let id = runningModelID(model, list: list)
        if let list, !list.isEmpty { return list.contains { $0.id == id } || id == "default" ? nil : id }
        return claudeModels.contains { $0.id == id } ? nil : id
    }

    /// A running session's model menu: the launcher's list when it has been read (New Agent's rows for that launcher:
    /// Default, the agent's models with their versions, the IDs typed before, #3754), else the fixed aliases; then the
    /// model it runs when the menu doesn't name it, by its ID (the one ticked; a menu row has no room for a second line
    /// saying it). Rows that share a display name append their exact model ID so custom catalog entries stay distinct
    /// from built-in or sibling models (#5575).
    static func runningModels(_ model: String?, list: [AgentModel]? = nil) -> [PromptModel] {
        let rows = list.flatMap { $0.isEmpty ? nil : $0.map { PromptModel(id: $0.id, name: menuName($0), tag: $0.detail ?? "") } }
        let combined = (rows ?? claudeModels)
            + (unlistedModel(model, list: list).map { [PromptModel(id: $0, name: $0, tag: String(localized: "Current"))] } ?? [])
        return disambiguatedModelRows(combined)
    }

    /// Maximum character length for keeping a disambiguated `name · id` directly on the compact trigger button before
    /// falling back to the base display name (menu rows always keep the full disambiguated title, #5575 / #51583).
    static let maxDisambiguatedTriggerLength = 24

    /// Compact trigger title for a disambiguated model row: keeps `displayName · id` when short, otherwise uses the
    /// shorter base display name so long custom IDs don't crowd the composer controls (`PromptBar.modelButton` also
    /// bounds its width).
    static func disambiguatedTriggerTitle(displayName: String, id: String) -> String {
        let full = "\(displayName) · \(id)"
        return full.count <= maxDisambiguatedTriggerLength ? full : displayName
    }

    /// Distinguishes model menu rows that share the same display name (case-insensitively) by appending their exact
    /// model ID, leaving unique names untouched and avoiding self-duplication when a row's name already equals its ID.
    private static func disambiguatedModelRows(_ rows: [PromptModel]) -> [PromptModel] {
        guard rows.count > 1 else { return rows }
        var idsByName: [String: Set<String>] = [:]
        idsByName.reserveCapacity(rows.count)
        for row in rows {
            let key = row.name.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
            idsByName[key, default: []].insert(row.id)
        }
        guard idsByName.values.contains(where: { $0.count > 1 }) else { return rows }
        return rows.map { row in
            let trimmed = row.name.trimmingCharacters(in: .whitespacesAndNewlines)
            let key = trimmed.lowercased()
            guard (idsByName[key]?.count ?? 0) > 1, !row.id.isEmpty, trimmed != row.id else { return row }
            return PromptModel(
                id: row.id,
                name: "\(trimmed) · \(row.id)",
                tag: row.tag,
                triggerTitle: disambiguatedTriggerTitle(displayName: trimmed, id: row.id)
            )
        }
    }

    /// A list row's name in a running session's menu: an alias says the version it stands for ("Opus" → "Opus 5.5",
    /// from its `resolved`), so it reads apart from the versions beside it; Default, typed IDs and models that name
    /// their version keep their name. A menu row has room for one line only.
    static func menuName(_ m: AgentModel) -> String {
        guard !m.isDefault, !m.custom, let resolved = m.resolved, resolved != m.id,
              let version = SessionModes.modelName(resolved), version != resolved,
              !m.displayName.localizedCaseInsensitiveContains(version) else { return m.displayName }
        return version
    }

    /// BeautifulUI's model menu for a running session: `runningModels` (the button names the ticked one), then "Other Model…".
    static func composerModels(running model: String?, list: [AgentModel]? = nil) -> [PromptModel] {
        runningModels(model, list: list) + [otherModel]
    }

    /// What picking a row of a running Claude Code session's model menu does where the pick is typed as `/model`
    /// (the shell composer's, BeautifulUI's): "Other Model…" opens the field (its ID goes through POST …/modes, #1644),
    /// the model it runs already does nothing, another row sends `/model <alias>`.
    enum ModelPick: Equatable {
        case typeID
        case keep
        case send(String)
    }

    static func modelPick(_ picked: String, running model: String?, list: [AgentModel]? = nil) -> ModelPick {
        if picked == otherModel.id { return .typeID }
        if picked == runningModelID(model, list: list) { return .keep }
        return .send("/model \(picked)")
    }

    /// Files the chat's tools read or wrote, newest first: picking one types `@path` (relative to the session's
    /// folder), which Claude Code and Codex read as that file.
    static func files(_ items: [Item], cwd: String) -> [PromptSource] {
        MentionRows.usedPaths(items).map { path in
            let rel = !cwd.isEmpty && path.hasPrefix(cwd + "/") ? String(path.dropFirst(cwd.count + 1)) : path
            let name = (rel as NSString).lastPathComponent
            let dir = (rel as NSString).deletingLastPathComponent
            return PromptSource(id: "file:" + path, name: name, detail: dir.isEmpty ? String(localized: "Used in this session") : dir,
                                icon: .symbol(FileViewer.symbol(for: name)), insert: "@\(rel) ")
        }
    }

    /// Other agents' sessions, most recently active first: picking one quotes it (title, folder, state, its last
    /// words) as context for the message.
    static func sessions(_ all: [Session], except key: SessionKey?) -> [PromptSource] {
        all.filter { $0.key != key && !$0.assistant }
            .sorted { ($0.updatedAt ?? .distantPast) > ($1.updatedAt ?? .distantPast) }
            .prefix(8)
            .map { s in
                PromptSource(id: "session:" + s.id, name: s.displayTitle, detail: "\(s.agentLabel) · \(s.folderName)",
                             icon: .symbol(Theme.Icon.agentChat))
            }
    }

    /// The quote for a picked session (`ContextRef`, sent as a `<persona-context>` tag before the message).
    static func quote(_ source: PromptSource, in all: [Session]) -> ContextRef? {
        guard source.id.hasPrefix("session:"), let s = all.first(where: { "session:" + $0.id == source.id }) else { return nil }
        return quote(s)
    }

    /// A session's quote: its title, agent and folder, and its last words (the shell composer's @ list, #2319, too).
    static func quote(_ s: Session) -> ContextRef {
        var lines = ["另一个会话：\(s.displayTitle)（\(s.agentLabel)）", "目录：\(s.cwd)"] // i18n-ignore
        if let last = s.lastText?.trimmingCharacters(in: .whitespacesAndNewlines), !last.isEmpty {
            lines.append("它最近说：\(String(last.prefix(600)))") // i18n-ignore
        }
        return ContextRef(kind: "context", title: s.displayTitle, url: "persona://session/\(s.machineID)/\(s.sessionID)",
                          text: lines.joined(separator: "\n"))
    }
}

/// Voice to text for the composer's mic: what is heard goes into the draft as it comes; a second tap ends it.
///
/// When the hub can transcribe dictation (`HubDictationWire.available`: a speech service such as an OpenAI-compatible
/// Whisper server or Volcengine is set up and ready), the same microphone also streams to it (`HubDictationSession`),
/// which hears Chinese and English mixed in one sentence where the device's recognizer hears only one language
/// (`DictationLanguage`). The device's recognizer always runs too: its words are shown until the hub has some, and kept
/// whenever the hub is not set up, cannot be reached, fails or takes too long (`HubDictationChoice`), so dictation never
/// waits on the hub for longer than `HubDictationSession.finalWait`.
@Observable
final class Dictation {
    private(set) var isListening = false
    @ObservationIgnored private var engine: AVAudioEngine?
    @ObservationIgnored private var request: SFSpeechAudioBufferRecognitionRequest?
    @ObservationIgnored private var task: SFSpeechRecognitionTask?
    @ObservationIgnored private var update: ((String) -> Void)?
    @ObservationIgnored private lazy var microphoneOwner = UUID()
    @ObservationIgnored private var listeningRun: UUID?
    /// The newest start's turn, taken when it was asked for: a start whose turn has passed (a newer start, or `stop()`,
    /// while it waited for permission) ends without listening (#3407).
    @ObservationIgnored private var startTurn: UUID?
    /// Stands in for asking the person for the microphone and speech recognition (tests hold a start inside that wait);
    /// nil asks the system.
    @ObservationIgnored var permission: (() async -> Bool)?
    /// Why dictation does not start now: a system call is live (`LiveCallGate`), and dictation's own audio session would
    /// cut the call's microphone. Nil while it may. The tests' own stands in for the gate.
    @ObservationIgnored var callGate: () -> String? = { LiveCallGate.dictationRefusal }
    /// Why a start now would be refused at once (the call is on), for the mic's tap and hold to say before anything opens.
    var callRefusal: String? { callGate() }
    #if DEBUG
    @ObservationIgnored private var customSample: String??
    /// `-showDictationSample "<words>"`: hears these words, one every beat, instead of the microphone (simulators
    /// may have none), for screenshots and recordings of the composer's mic. Without `permission` nothing is asked.
    var sample: String? {
        get { customSample ?? UserDefaults.standard.string(forKey: "showDictationSample") }
        set { customSample = .some(newValue) }
    }
    #endif
    /// The microphone's loudness, for the dictation bar's wave; nothing observes it (`DictationMeter`).
    @ObservationIgnored private lazy var meterStorage = DictationMeter()
    var meter: DictationMeter { meterStorage }
    /// Everything heard so far in this run, as the last update gave it.
    @ObservationIgnored private(set) var heard = ""
    /// `finish()` is waiting for the recognizer's last words; set when they came.
    @ObservationIgnored private var finishing = false
    @ObservationIgnored private var gotFinal = false
    @ObservationIgnored private var audioLease: AudioSessionBroker.Lease?
    /// The hub's socket for a new dictation, nil while dictation stays on the device (`liveHubSocket`); tests hand in
    /// their own.
    @ObservationIgnored var hubSocket: () -> VoiceSocket? = { Dictation.liveHubSocket() }
    /// This run's dictation on the hub, if any.
    @ObservationIgnored private var hub: HubDictationSession?
    /// What the device's recognizer heard in this run, and whether it has ended (its time limit, an error).
    @ObservationIgnored private var deviceHeard = ""
    @ObservationIgnored private var deviceEnded = false

    /// This run's words are on their way from the hub: `finish` waits for them (at most `HubDictationSession.finalWait`).
    var finishesOnHub: Bool { hub?.isWorking == true }

    /// The hub's dictation socket on the hub-level group's client, when the hub says dictation goes to it now.
    static func liveHubSocket() -> VoiceSocket? {
        let model = AppModel.shared
        guard let config = model.assistantConfig,
              HubDictationWire.available(mode: config.dictationTranscriptionMode, ready: config.dictationTranscriptionReady),
              let api = model.api else { return nil }
        return HubVoiceSocket(request: HubDictationEndpoint.request(api), api: api)
    }

    /// A recognizer for the language the owner speaks (`DictationLanguage`): their choice, else the language of `hints`
    /// (the draft and their recent messages in this chat), else the last sure choice, else the interface language.
    /// A sure choice is remembered for the next chat, written only when it changed.
    private static func recognizer(hints: [String]) -> SFSpeechRecognizer? {
        let defaults = UserDefaults.standard
        let context = DictationLanguage.Context(
            choice: defaults.string(forKey: DictationLanguage.choiceKey), texts: hints,
            recent: defaults.string(forKey: DictationLanguage.recentKey),
            interface: Bundle.main.preferredLocalizations.first ?? "zh-Hans", preferred: Locale.preferredLanguages,
            region: Locale.current.region?.identifier, supported: SFSpeechRecognizer.supportedLocales().map(\.identifier))
        let pick = DictationLanguage.pick(context)
        if pick.sure, pick.locale != context.recent { defaults.set(pick.locale, forKey: DictationLanguage.recentKey) }
        Self.log.info("dictation in \(pick.locale, privacy: .public) (\(String(describing: pick.source), privacy: .public))")
        return SFSpeechRecognizer(locale: Locale(identifier: pick.locale))
    }

    private static let log = Logger(subsystem: "persona", category: "dictation")

    /// Starts listening; `update` gets the whole transcript so far. `hints` are what tells the language spoken: the
    /// draft, then the owner's recent messages in this chat, newest first. `failed` gets what went wrong, if it could not
    /// start. The start takes its turn now, in the caller's step, and then waits for permission: the person's newest
    /// action decides. A start asked for after it, or `stop()`, ends it in that wait: it never listens and says nothing
    /// (a tap, then a hold, or a send, while the system still asks; #3407). A newer start takes over from an older one
    /// already listening, which would otherwise hold the microphone and fail it as in use.
    func start(hints: [String] = [], update: @escaping (String) -> Void, failed: @escaping (String) -> Void = { _ in }) {
        // A live system call keeps the microphone and its audio session: refused at once, nothing opens, the call goes on.
        if let refusal = callGate() {
            failed(refusal)
            return
        }
        let turn = UUID()
        startTurn = turn
        heard = ""
        meter.reset()
        Task {
            if let problem = await listen(turn, hints: hints, update: update) { failed(problem) }
        }
    }

    /// `start`'s work in its task: what went wrong, or nil when it listens or its turn passed while it waited.
    private func listen(_ turn: UUID, hints: [String], update: @escaping (String) -> Void) async -> String? {
        #if DEBUG
        let sample = self.sample.flatMap { $0.isEmpty ? nil : $0 }
        #else
        let sample: String? = nil
        #endif
        if sample == nil, RecordingCapture.shared.state != .idle { return String(localized: "A recording is in progress. Stop it before dictating.") }
        var granted = true
        if let permission { granted = await permission() } else if sample == nil { granted = await Self.allowed() }
        guard startTurn == turn else { return nil }
        // A system call that went live during that wait (an urgent call answered) keeps the microphone and its session:
        // refused, nothing claimed or opened (the call manager's voice does not claim `RecordingMicrophone`).
        if let refusal = callGate() { return refusal }
        guard granted else { return String(localized: "No access to the microphone or speech recognition. Turn it on in Settings › Persona.") }
        if isListening { stopListening() }
        #if DEBUG
        if let sample { return startSample(sample, update: update) }
        #endif
        guard RecordingCapture.shared.state == .idle else { return String(localized: "A recording is in progress. Stop it before dictating.") }
        guard let recognizer = Self.recognizer(hints: hints), recognizer.isAvailable else {
            return String(localized: "Speech recognition isn't available right now")
        }
        guard RecordingMicrophone.shared.claim(microphoneOwner) else { return String(localized: "The microphone is in use. Stop the recording or dictation first.") }
        // On the audio session's queue, after any deactivation a closing bar left there (`stop(settling:)`), and in order
        // with a system call's own category (`LiveCallGate.sessionQueue`): a call that went live before this block runs
        // has the session, and this touches nothing.
        let opened: SessionOpening = await withCheckedContinuation { c in
            Self.audioQueue.async {
                guard !LiveCallGate.liveNow else { return c.resume(returning: .call) }
                do {
                    try AudioSessionBroker.shared.setCategory(.record, mode: .measurement, options: .duckOthers)
                    try AudioSessionBroker.shared.setActive(true, options: .notifyOthersOnDeactivation)
                    c.resume(returning: .opened)
                } catch {
                    c.resume(returning: .failed)
                }
            }
        }
        // A call live now has the session (its category was queued after this one's): the microphone goes back and the
        // session stays as the call has it.
        if opened == .call || callGate() != nil {
            RecordingMicrophone.shared.release(microphoneOwner)
            return callGate() ?? LiveCallGate.dictationLine
        }
        guard opened == .opened else {
            RecordingMicrophone.shared.release(microphoneOwner)
            return String(localized: "Couldn't open the microphone")
        }
        let engine = AVAudioEngine()
        let request = SFSpeechAudioBufferRecognitionRequest()
        request.shouldReportPartialResults = true
        let hub = makeHub()
        let pump = hub.flatMap { HubDictationPump(input: engine.inputNode.outputFormat(forBus: 0), uplink: $0.uplink) }
        Self.tap(engine.inputNode, into: request, meter: meter, pump: pump)
        engine.prepare()
        do { try engine.start() } catch {
            self.hub = nil
            engine.inputNode.removeTap(onBus: 0)
            if callGate() == nil { try? AudioSessionBroker.shared.setActive(false, options: .notifyOthersOnDeactivation) }
            RecordingMicrophone.shared.release(microphoneOwner)
            return String(localized: "Couldn't open the microphone")
        }
        self.engine = engine
        self.request = request
        self.update = update
        audioLease = AudioSessionBroker.shared.acquire(id: "core.dictation", kind: .meetingRecording)
        isListening = true
        let run = UUID()
        listeningRun = run
        if pump != nil { hub?.open() } else { self.hub = nil } // no audio for the hub: the device's words alone
        task = Self.recognize(recognizer, request) { [weak self] heard, done in
            Task { @MainActor in
                guard let self, self.listeningRun == run else { return }
                if let heard {
                    self.deviceHeard = heard
                    self.publish()
                }
                if done {
                    self.deviceEnded = true
                    if self.finishing { self.gotFinal = true } else if !self.finishesOnHub { self.stop() }
                }
            }
        }
        return nil
    }

    /// A new run's state, and its dictation on the hub when the hub takes it now (not yet opened).
    private func makeHub() -> HubDictationSession? {
        deviceHeard = ""
        deviceEnded = false
        hub = nil
        guard let socket = hubSocket() else { return nil }
        let session = HubDictationSession(socket: socket)
        session.changed = { [weak self, weak session] in
            guard let self, let session, self.hub === session else { return }
            if !session.isWorking, let why = session.failure {
                Self.log.info("hub dictation ended (\(why, privacy: .public)): the device's words stay")
            }
            self.publish()
            // The device's recognizer already ended and the hub can no longer listen: nothing hears the person now.
            if !session.isWorking, self.deviceEnded, !self.finishing, self.isListening { self.stop() }
        }
        hub = session
        return session
    }

    /// What is heard now (`HubDictationChoice.shown`), to `update` when it changed.
    private func publish() {
        let words = HubDictationChoice.shown(hub: hub?.text ?? "", hubWorking: hub?.isWorking == true, device: deviceHeard)
        guard words != heard else { return }
        heard = words
        update?(words)
    }

    /// How dictation's session opening went on the audio session's queue: opened, failed, or not tried because a system
    /// call is live.
    private nonisolated enum SessionOpening: Sendable { case opened, failed, call }

    #if DEBUG
    private func startSample(_ sample: String, update: @escaping (String) -> Void) -> String? {
        guard RecordingMicrophone.shared.claim(microphoneOwner) else { return String(localized: "The microphone is in use. Stop the recording or dictation first.") }
        self.update = update
        meter.reset(synthetic: true)
        isListening = true
        let run = UUID()
        listeningRun = run
        // The sample stands in for the device's recognizer; a hub (a test's socket) still answers as it would.
        makeHub()?.open()
        let words = sample.split(separator: " ").map(String.init)
        Task { @MainActor [weak self] in
            for count in 1...max(1, words.count) {
                try? await Task.sleep(for: .milliseconds(350))
                guard let self, self.listeningRun == run else { return }
                self.deviceHeard = words.prefix(count).joined(separator: " ")
                self.publish()
            }
        }
        return nil
    }
    #endif

    /// Stops listening and returns everything heard: the microphone closes at once, then the recognizer gets up to
    /// `Theme.DictationBar.finalWait` for its last words (the dictation bar's stop and send, which show "Transcribing").
    /// With the hub listening too, its last words are waited for at the same time, for at most
    /// `HubDictationSession.finalWait`, and the words kept are `HubDictationChoice.kept`.
    func finish(settling: Bool = false) async -> String {
        startTurn = UUID()
        guard isListening else { return heard }
        let run = listeningRun
        // This run's words as they stand, should a newer start take the microphone over while this waits.
        let shownAtStop = heard
        finishing = true
        if engine != nil, task != nil {
            gotFinal = deviceEnded
            engine?.stop()
            engine?.inputNode.removeTap(onBus: 0)
            request?.endAudio()
            meter.reset()
        }
        // The microphone is closed: the hub gets the rest of the audio and `stop`, while the device's recognizer
        // settles below.
        let hub = self.hub
        let hubWait = hub.map { session in Task { await session.stop() } }
        if engine != nil, task != nil {
            let deadline = ContinuousClock.now + Theme.DictationBar.finalWait
            while !gotFinal, isListening, listeningRun == run, ContinuousClock.now < deadline {
                try? await Task.sleep(for: .milliseconds(30))
            }
        }
        let hubFinished = await hubWait?.value ?? false
        finishing = false
        // A newer start took the microphone over while this waited: it is that start's now, and this run keeps what the
        // hub finished with, else what was shown.
        guard listeningRun == run else {
            return hub.map { HubDictationChoice.kept(hub: $0.text, hubFinished: hubFinished, device: shownAtStop) } ?? shownAtStop
        }
        let words = hub.map { HubDictationChoice.kept(hub: $0.text, hubFinished: hubFinished, device: deviceHeard) } ?? heard
        heard = words
        stopListening(settling: settling)
        return words
    }

    /// Ends dictation, and a start still waiting for permission (its turn passes). `settling`: the audio session is let
    /// go a moment later, off the main thread, when the microphone is still free then; giving it up blocks for about
    /// 50 ms, a dropped frame in the middle of the dictation bar closing. Callers that hand the audio to something else
    /// straight away (a voice call) stop without settling.
    func stop(settling: Bool = false) {
        startTurn = UUID()
        stopListening(settling: settling)
    }

    private func stopListening(settling: Bool = false) {
        finishing = false
        meter.reset()
        hub?.cancel()
        hub = nil
        audioLease?.release()
        audioLease = nil
        guard RecordingMicrophone.shared.release(microphoneOwner) else { return }
        listeningRun = UUID()
        engine?.stop()
        engine?.inputNode.removeTap(onBus: 0)
        request?.endAudio()
        task?.finish()
        engine = nil
        request = nil
        task = nil
        update = nil
        isListening = false
        // A system call that went live while dictating (an urgent call answered) has the session now: it stays active.
        guard callGate() == nil else { return }
        if settling {
            Task { @MainActor [weak self] in
                try? await Task.sleep(for: Theme.DictationBar.settle)
                // Someone took the microphone meanwhile, or a call went live: theirs now.
                guard RecordingMicrophone.shared.isFree, (self?.callGate() ?? LiveCallGate.dictationRefusal) == nil else { return }
                Self.audioQueue.async {
                    guard !LiveCallGate.liveNow else { return }
                    try? AudioSessionBroker.shared.setActive(false, options: .notifyOthersOnDeactivation)
                }
            }
        } else {
            try? AudioSessionBroker.shared.setActive(false, options: .notifyOthersOnDeactivation)
        }
    }

    /// Dictation's audio session calls, in order, off the main thread, on the queue a system call sets its category on.
    private static var audioQueue: DispatchQueue { LiveCallGate.sessionQueue }

    private static func allowed() async -> Bool {
        let speech = await withCheckedContinuation { c in
            // Answered on a background queue: `@Sendable` keeps the block off the main actor (test_apple_background_callbacks.py).
            SFSpeechRecognizer.requestAuthorization { @Sendable in c.resume(returning: $0) }
        }
        guard speech == .authorized else { return false }
        return await AVAudioApplication.requestRecordPermission()
    }

    // The audio tap and the recognizer call back off the main thread: their closures are made here, outside the
    // main actor, so they are not taken for main-actor code.
    nonisolated private static func tap(_ input: AVAudioInputNode, into request: SFSpeechAudioBufferRecognitionRequest,
                                        meter: DictationMeter, pump: HubDictationPump?) {
        input.installTap(onBus: 0, bufferSize: 1024, format: input.outputFormat(forBus: 0)) { buffer, _ in
            request.append(buffer)
            pump?.feed(buffer)
            meter.take(buffer)
        }
    }

    nonisolated private static func recognize(_ recognizer: SFSpeechRecognizer, _ request: SFSpeechAudioBufferRecognitionRequest,
                                              report: @escaping @Sendable (String?, Bool) -> Void) -> SFSpeechRecognitionTask {
        recognizer.recognitionTask(with: request) { result, error in
            report(result?.bestTranscription.formattedString, error != nil || result?.isFinal == true)
        }
    }
}

/// Isolates `PasteboardImages` observation from `PromptComposer.body` (P5): hides `PromptBar`'s placeholder and draws
/// `ComposerPastePlaceholder` across its input row (placeholder leading, compact paste capsule trailing) only while
/// focused, empty, and holding unconsumed clipboard content.
private struct PromptComposerPasteHost<Content: View>: View {
    var placeholder: String
    var focused: Bool
    var pasteText: (String) -> Void
    var pasteImage: ((UIImage) -> Void)?
    @ViewBuilder var content: (String) -> Content

    private var offersPaste: Bool {
        ComposerPastePlaceholder.activeOffer(focused: focused, offer: PasteboardImages.shared.offer,
                                             supportsImage: pasteImage != nil) != nil
    }

    var body: some View {
        content(offersPaste ? "" : placeholder)
            .overlay(alignment: .top) {
                if offersPaste {
                    ComposerPastePlaceholder(
                        placeholder: placeholder,
                        focused: true,
                        pasteText: pasteText,
                        pasteImage: pasteImage
                    )
                    .scaledFrame(minHeight: Theme.Size.wellM)
                    .padding(.horizontal, Theme.Space.m)
                    .padding(.top, Theme.Space.sm)
                }
            }
    }
}

/// What of `PromptBar` shows: all of it but, while the shared stop stands in its place, the bar's own send. The menus
/// hang above the bar, so the shape reaches far past its edges.
private nonisolated struct SendCutout: Shape {
    var cut: Bool
    var control: CGFloat
    var inset: CGFloat
    private static let reach: CGFloat = 4000

    func path(in rect: CGRect) -> Path {
        var p = Path(rect.insetBy(dx: -Self.reach, dy: -Self.reach))
        if cut {
            p.addRect(CGRect(x: rect.maxX - inset - control, y: rect.maxY - inset - control, width: control, height: control))
        }
        return p
    }
}
