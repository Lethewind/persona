import BeautifulUI
import PersonaChat
import PersonaKit
import PersonaModuleAPI
import PersonaWire
import PhotosUI
import SwiftUI
#if os(iOS)
import UIKit
#endif

struct Composer: View, Equatable {
    /// Where a refused send's card button goes (`ReadinessSheets`).
    @State var failureRoute: ReadinessRoute?
    #if os(iOS)
    @State var activePromptDraft: SessionKey?
    @Environment(\.phoneChatComposer) var phoneComposer
    #endif
    /// What the page hands in; the rest it reads from the model itself. The page re-evaluates on every hub push for its
    /// conversation, and the composer (a text field, its buttons, the mode chips) used to go with it.
    nonisolated static func == (a: Self, b: Self) -> Bool {
        let baseEqual = a.key == b.key && a.status == b.status && a.placeholder == b.placeholder && (a.onCleared == nil) == (b.onCleared == nil)
            && (a.onOpenSession == nil) == (b.onOpenSession == nil)
            && a.covered == b.covered
            && a.assistantChrome == b.assistantChrome
            && a.itemManager == b.itemManager
            && (a.pickMode == nil) == (b.pickMode == nil)
            && (a.openAssistantModel == nil) == (b.openAssistantModel == nil)
        #if os(iOS)
        return baseEqual && (a.floatingController === b.floatingController)
        #else
        return baseEqual
        #endif
    }

    @Environment(AppModel.self) var model
    #if os(iOS)
    @Environment(\.replySpeechContext) var replySpeechContext
    #endif
    @Environment(\.shellChat) var shellChat
    @Environment(\.shell) var shell
    /// The shell's composer (`ShellComposerBar`): the assistant's conversation and, in the shell, an agent's too, in every
    /// style (#1091). Other platforms retain `ComposerRow` / `PromptComposer` and their mode chips. On the Mac
    /// the card in every style but BeautifulUI's (its prompt bar is already one): the field, and under it Add, the model
    /// and its modes, send / stop, as Codex's and ChatGPT's desktop apps (#2113).
    var usesShellComposer: Bool { shellChat || shell != nil || ChatComposerKind.card }
    /// The current assistant's saved prompts for the "/" lists (#9436); observed through the store, which changes only when
    /// the list does, never while typing.
    #if os(iOS)
    var composerPlacement: UIPlacementProjection? {
        model.link(key.group)?.composerShellPlacements.composer
    }
    #endif
    var savedPrompts: SavedPromptStore { .shared }
    let key: SessionKey
    var status: SessionStatus
    var assistantPlaceholder: String {
        if shell?.phoneChats == true, shellChat {
            return key == model.assistantMain
                ? String(localized: "Message \(model.assistantTitleName) [Phone Chats]")
                : String(localized: "Send a message [Phone Chats]")
        }
        return shellChat ? String(localized: "Ask \(model.assistantShownName)") : placeholder ?? String(localized: "Message Claude")
    }
    var placeholder: String?
    /// The link card covers the chat (ChatView's `link`): a picture handed in (a preview's screenshot, #150) lands without
    /// raising the keyboard, which would close the card.
    var covered = false
    /// Unified Assistant conversation chrome (#16165): fuses queued messages and task routing into `ShellComposerBar`'s
    /// top edge and arbitrates secondary advisory banners through `ComposerBannerCoordinator` while keeping all critical
    /// prompts visible.
    var assistantChrome = false
    /// The manager this conversation was opened for before its session is listed (`ChatView.itemManager`).
    var itemManager: String? = nil
    #if os(iOS)
    /// Coordinator for compact floating chrome expand triggers (`💬` focus, `+` attach, `🎙` dictation).
    var floatingController: CompactFloatingController? = nil
    #endif
    /// Glow While Replying (Settings › Appearance, off by default): the assistant's composer glows while its reply is
    /// being written (`working`), not while it waits on the user (`blocked`) and not in an Agent's chat.
    @StoredValue(ComposerGlowPrefs.enabledKey) var glowEnabled = false
    var glowsWhileReplying: Bool { glowEnabled && shellChat && status == .working }
    /// After /clear the pane runs a new session: the page follows it.
    var onCleared: ((SessionKey) -> Void)? = nil
    /// Auto-resume or another composer action sent into a different target session: the page follows it.
    var onOpenSession: ((SessionKey) -> Void)? = nil
    /// The box got or lost the keyboard.
    var onFocus: ((Bool) -> Void)? = nil
    /// A permission mode picked in the model menu goes through the page, which asks first where it must (#3719).
    var pickMode: ((String) -> Void)? = nil
    /// The page owns the conversation model sheet so both this row and a model-route card open the same picker.
    var openAssistantModel: (() -> Void)? = nil
    var pickAgyAccount: ((AgyAccountChoice) -> Void)? = nil
    var draftState: ComposerDraftState { model.draftState(key) }
    var text: String {
        get { draftState.text }
        nonmutating set { model.setDraft(newValue, for: key) }
    }
    /// Applies a typed draft edit while preserving hardware Return/Tab `@` menu selection (`MentionMenuKeys`).
    func applyTypedDraft(_ new: String) {
        let current = draftState.text
        if mentionKeys.takesTypedPick(from: current, to: new, hardware: MentionMenuKeys.hardwareKeyboard,
                                      composing: TypedText.composingFocused, keyHeld: MentionMenuKeys.lineBreakKeyHeld) {
            MentionTypedPick.restoreField(current, over: new)
            return
        }
        model.setDraft(new, for: key)
    }
    /// The draft as the field edits it. A hardware Return or Tab that reached the draft instead of the field's key
    /// handler right after the open @ list's word picks its row, and the draft keeps what it was (`MentionMenuKeys`).
    var textBinding: Binding<String> {
        let draft = draftState
        return Binding(get: { draft.text }, set: { applyTypedDraft($0) })
    }
    /// The failure notice Retry was tapped on: its note stays hidden (the host takes Continue, the list follows).
    @State var retried: String?
    @State var picks: [PhotosPickerItem] = []
    @State var showPhotos = false
    @State var showCamera = false
    @State var moduleSheet: ModuleComposerAction? // a module's composer action whose sheet is up (Glasses Photo)
    @State var showScan = false // Scan Document (#3720), only where the device can scan
    #if os(iOS)
    /// Add as Context › (#3721): the kind whose picker is open.
    @State var contextPick: ContextPickKind?
    #endif
    /// The photos, videos and file uploads for the next message: the app keeps them per conversation, as it keeps the
    /// text (#2626), so a composer built again still has them.
    var held: ComposerAttachments { model.composerAttachments(key) }
    var images: [(UIImage, ImagePayload)] {
        get { held.images }
        nonmutating set { held.images = newValue }
    }
    var videos: VideoAttachments { held.videos }
    var files: FileAttachments { held.files }
    @State var showFiles = false
    #if os(iOS)
    /// The iPhone's 「+」 panel (`AttachSheet`, Telegram's attachment menu).
    @State var attachPanel = AttachPanel()
    @State var mentionFilter: MentionSource.Filter?
    #endif
    /// The @ list's hardware keys, and the @word it was put away for (Escape, a swipe down; `MentionMenuKeys`).
    @State var mentionKeys = MentionMenuKeys()
    @State var selectionBox = ComposerSelectionBox()
    var selection: TextSelection? {
        get { selectionBox.selection }
        nonmutating set { selectionBox.selection = newValue }
    }
    var selectionBinding: Binding<TextSelection?> {
        let box = selectionBox
        return Binding(get: { box.selection }, set: { box.selection = $0 })
    }
    @State var declarations = ExtensionTextContributions()
    @State var confirmClear = false
    @State var confirmMainClear = false
    @State var routeAttachment: RouteAttachmentPrompt?
    @State var clearing = false
    /// The draft a "/" row was picked into: the list stays closed for it until the draft changes.
    @State var slashPicked: String?
    /// The chat's skills for the "/" list (#6171), read while it is up.
    @State var skillPicks = SkillPicks()
    /// Escape dismissed the open "/" list while keeping focus in the box; resets when "/" leaves the draft or focus ends.
    @State var slashDismissed = false
    /// `/permissions` (#6513): the mode list it opens, and the mode picked there, applied through `pickMode` once the
    /// sheet is gone (the page's confirmation is an alert, which can't show over it).
    @State var showPermissions = false
    @State var permissionsPick: String?
    @FocusState var fieldFocused: Bool
    #if os(iOS)
    @State var shellFocused = false
    var focused: Bool {
        get { usesShellComposer ? shellFocused : fieldFocused }
        nonmutating set {
            if usesShellComposer { shellFocused = newValue } else { fieldFocused = newValue }
        }
    }
    #else
    var focused: Bool {
        get { fieldFocused }
        nonmutating set { fieldFocused = newValue }
    }
    #endif
    /// The model menu's "Other Model…" (#1644): a model ID typed by hand, through POST …/modes.
    @State var typingModel = false
    #if canImport(PersonaAgentSwitch)
    /// Running terminal Agent engine switch sheet (Claude Code ↔ Codex, #23393).
    @State var showSwitchAgent = false
    #endif

    /// The composer's phone icon (docs/assistant/voice.md 6.1; #9887 one button: the one voice entry): only where a call
    /// can start. On the iPhone it calls this conversation through the system; elsewhere it is the voice chat in the app
    /// (the voice module's `ConversationVoice`). Why a call could not be placed shows over the app (`PersonaCalls.refusal`).
    var voiceEntry: (() -> Void)? {
        guard model.voice?.offersCall(in: key) == true else { return nil }
        #if os(iOS)
        // A live call uses this same button to return to its screen.
        guard ComposerActionPlacement.voiceCall.shows(in: composerPlacement) || PersonaCalls.shared.isOwnerCallConversation(key) else { return nil }
        #endif
        return { startVoice() }
    }

    /// `inApp`: the voice chat in the app whatever the device (DEBUG `-openVoice`).
    func startVoice(inApp: Bool = false) {
        focused = false
        model.voice?.start(key, inApp: inApp)
    }

    /// Voice Chat in the 「+」 menu of the composers with no phone icon (Apple Vision Pro's: the Mac has no call audio yet,
    /// docs/assistant/voice.md 6.9). The iPhone's and the iPad's + have none: the phone icon is their one voice entry.
    @ViewBuilder var voiceMenuItem: some View {
        if model.voice?.listsVoiceChat == true {
            Button { startVoice() } label: { Label("Voice Chat", systemImage: Theme.Icon.voiceChannel) }
                .accessibilityIdentifier("composer-menu-voice")
        }
    }

    /// The active modules' composer actions (Glasses Photo) in the + menus that list their rows themselves, after Take
    /// Photo; each opens its sheet (`ComposerCaptureSheets`). `Modules.registry` is built once at launch: a plain read.
    @ViewBuilder var moduleMenuItems: some View {
        ForEach(Modules.registry.composerActions) { action in
            Button { moduleSheet = action } label: { Label(String(localized: action.title), systemImage: action.symbol).lineLimit(1) }
        }
    }

    @ViewBuilder var extensionPrompts: some View {
        if !declarations.prompts.isEmpty {
            Section("Extension Prompts") {
                ForEach(declarations.prompts) { prompt in
                    Button {
                        text = ExtensionTextContributions.filling(prompt)
                        selection = TextSelection(insertionPoint: text.endIndex)
                        focused = true
                    } label: {
                        Label { Text(prompt.title).lineLimit(1) } icon: { ThemedIcon(Theme.Icon.insert) }
                    }
                    .accessibilityIdentifier("extension-prompt-\(prompt.id)")
                }
            }
        }
    }

    var visibleSavedPrompts: [SavedPrompt] {
        #if os(iOS)
        guard savedPrompts.placementManager != nil else { return savedPrompts.prompts }
        guard savedPrompts.matchesDraft(key, model: model) else { return [] }
        let projection = savedPrompts.placements.projection
        return savedPrompts.prompts.filter { SavedPromptPlacement.visibility($0.id, in: projection) != .hidden }
        #else
        return savedPrompts.prompts
        #endif
    }

    /// Quick messages and /clear in the + menu (`ComposerRow`, and an agent's in the shell).
    /// The main conversation's `/clear` stays in the "/" list; its + menu does not carry it (#18013).
    @ViewBuilder var quickCommands: some View {
        Section("Quick Commands [Chat View c813e6]") {
            ForEach(SlashCommand.commands(loop: canLoop)) { cmd in
                Button {
                    if cmd.drafts { startDraft(cmd.text) } else { Task { await sendText(cmd.text) } }
                } label: { Label(cmd.title, systemImage: cmd.symbol) }
            }
            if !offersMainClear, canClear {
                Button(role: .destructive) { confirmClear = true } label: {
                    Label("Clear Context /clear", systemImage: Theme.Icon.clearContext)
                }
                .disabled(status.isActive || clearing)
            }
        }
    }

    /// The @word whose list is up: the keyboard's, unless Escape or a swipe down put its list away. Hiding the keyboard,
    /// deleting the @, sending and another conversation close it with the @word itself.
    var mentionShown: MentionToken? {
        mentionToken.flatMap { mentionKeys.shows($0) ? $0 : nil }
    }

    /// The + menu's Mention: `@` at the caret, which opens the @ list (the web's @ button beside +).
    var mentionMenuItem: some View {
        Button { typeMention() } label: { Label("Mention a File or Session", systemImage: Theme.Icon.mention).lineLimit(1) }
            .accessibilityIdentifier("composer-menu-mention")
    }

    var contexts: Binding<[ContextRef]> {
        Binding(get: { model.composerContexts[key] ?? [] }, set: { model.setComposerContexts($0, for: key) })
    }

    var comments: Binding<[MessageComment]> {
        Binding(get: { model.composerComments[key] ?? [] }, set: { model.setComposerComments($0, for: key) })
    }

    #if os(iOS)
    /// Concrete non-generic host for the composer's vertical stack so `Composer.body` does not materialize the nested
    /// banner/menu/input-bar `VStack` tuple inside its outer modifier chain (keeps Debug main-thread stack frames shallow).
    private var composerStackLifecycleView: ComposerStackLifecycleView {
        ComposerStackLifecycleView(
            key: key,
            status: status,
            isMain: isMain,
            isMainAssistantChat: isMainAssistantChat,
            assistantChrome: assistantChrome,
            covered: covered,
            allowsSend: allowsSend,
            canAutoResumeStopped: canAutoResumeStopped,
            canLoop: canLoop,
            canSend: canSend,
            hasAttachments: hasAttachments,
            canPickModel: canPickModel,
            setsModes: setsModes,
            setsEffortOnly: setsEffortOnly,
            canSwitchEngine: canSwitchEngine,
            assistantModelPickAvailable: assistantModelPickAvailable,
            assistantEffectiveName: assistantEffectiveName,
            assistantPlaceholder: assistantPlaceholder,
            modesTitle: modesTitle,
            suggestion: suggestion,
            offlineManager: offlineManager,
            draftState: draftState,
            selectionBox: selectionBox,
            held: held,
            files: files,
            videos: videos,
            hasImages: !images.isEmpty,
            comments: comments,
            contexts: contexts,
            slash: slashList,
            promptEpoch: savedPrompts.epoch,
            mentionShown: mentionShown,
            textBinding: textBinding,
            selectionBinding: selectionBinding,
            mentionSource: mentionSource,
            mentionKeys: mentionKeys,
            gate: gate,
            attachOpener: attachOpener,
            glowsWhileReplying: glowsWhileReplying,
            floatingController: floatingController,
            composerPlacement: composerPlacement,
            attachMenuSections: attachMenuSections,
            phoneEffortSource: phoneEffortSource,
            activeListKeys: activeListKeys,
            voiceEntry: voiceEntry,
            activePromptDraft: $activePromptDraft,
            failureRoute: $failureRoute,
            retried: $retried,
            shellFocused: $shellFocused,
            showPhotos: $showPhotos,
            showFiles: $showFiles,
            typingModel: $typingModel,
            openAssistantModel: openAssistantModel,
            pickAgyAccount: pickAgyAccount,
            pickMode: pickMode,
            openSwitchAgent: {
                #if canImport(PersonaAgentSwitch)
                showSwitchAgent = true
                #endif
            },
            applyTypedDraft: { applyTypedDraft($0) },
            applyPhoneEffort: { applyPhoneEffort($0, $1) },
            reference: { reference($0) },
            fillSavedPrompt: { id, epoch in fillSavedPrompt(id, epoch: epoch, pinned: true) },
            addImage: { add($0) },
            deliverOrGate: { deliverOrGate() },
            dismissSlash: { withAnimation(Theme.Motion.standard) { slashDismissed = true } },
            pickSlash: { row, epoch in pickSlash(row, promptEpoch: epoch) },
            quoteMention: { quoteMention($0) },
            fillSuggestion: { suggestionText in
                text = suggestionText
                selection = TextSelection(insertionPoint: suggestionText.endIndex)
                focused = true
            },
            sendSuggestion: { suggestionText in
                Task { await sendText(suggestionText) }
            }
        )
    }
    #else
    /// The notes over the box, the attachments and the box itself (`body` adds what happens around them). In a voice
    /// call the voice bar takes the box's place (docs/assistant/voice.md 6.2); what goes with a typed message waits, kept.
    private var composerStack: some View {
        composerNotes
            .readinessSheets($failureRoute)
            .modifier(MainReadinessRefresh(enabled: isMain))
    }

    private var composerNotes: some View {
        let voice = model.voice
        let inCall = voice?.isLive(on: key) ?? false
        let session = model.session(key)
        // Keep the ordinary placeholder for Steer. Only the send path needs to inspect pending cards.
        let showQueueHint = status.isActive && session.flatMap { model.followUpPreference(for: $0) } != true
        let showsUltracodeLost = session.map { Ultracode.lostShown($0, features: model.features(key.group)) } == true
        let showsAgyQuota = !status.isActive && session.map(AgyQuotaNotice.applies) == true
        let showsModelFallback = session.flatMap { ModelFallbackText.card($0, headless: $0.assistant == true) } != nil
        let showsVoiceEnded = voice != nil && !inCall && voice?.showsEnded(on: key) == true
        let activeSuggestion = inCall ? nil : suggestion
        let assistantConversation = AssistantModelChoice.isAssistantConversation(
            pageIsAssistant: assistantChrome, isMain: isMainAssistantChat, sessionAssistant: session?.assistant == true)
        let autoResumeStopped = canAutoResumeStopped
        let advisory: ComposerAdvisoryBanner? = assistantChrome ? ComposerBannerCoordinator.advisory(for: .init(
            critical: .init(
                stoppedAgent: session?.isStopped == true && !autoResumeStopped,
                terminalOnly: session?.isTerminalOnly == true,
                readOnlySource: session?.canSend == false && !autoResumeStopped && session?.sourceSubtitle != nil,
                missingSession: session == nil && model.missingSessionReason(key) != nil,
                liveRetry: model.liveRetry(key) != nil,
                offlineAgent: offlineManager == nil && session.flatMap { model.offlineAgent($0) } != nil,
                managerOffline: offlineManager != nil,
                startingOrError: session.map { $0.starting == true || $0.startError != nil } == true,
                attention: session.map { !($0.attentionReason ?? "").isEmpty && $0.state == .needsYou } == true,
                failure: session.map { !($0.failureReason ?? "").isEmpty && !status.isActive && retried != $0.failureReason } == true,
                readinessOrFailure: isMain
                    ? (model.readiness.failure != nil || model.readiness.homeCardStep != nil
                       || model.readiness.probeError != nil || model.readiness.probe != nil)
                    : (session?.assistant == true && model.readiness.failure != nil),
                pendingConfirmation: !model.interactions(for: key).isEmpty,
                backgroundTasksBlocked: session?.undelivered?.contains(where: \.isBackgroundBlocked) == true
            ),
            advisories: .init(
                modelFallback: showsModelFallback && !showsAgyQuota,
                ultracodeLost: showsUltracodeLost,
                compaction: model.compactionNote(key) != nil,
                pushHealth: isMain && PushHealthStore.shared.notice(group: key.group) != nil,
                tabsMoved: isMain && TabBarNotice.waiting(shell: shell),
                voiceEnded: showsVoiceEnded,
                suggestion: activeSuggestion != nil
            )
        )) : nil
        let allowAdvisory: (ComposerAdvisoryBanner) -> Bool = { banner in
            !assistantChrome || advisory == banner
        }
        return VStack(spacing: Theme.Space.s) {
            ComposerCriticalBannersView(
                key: key,
                status: status,
                session: session,
                assistantConversation: assistantConversation,
                assistantChrome: assistantChrome,
                offlineManager: offlineManager,
                isMain: isMain,
                retried: $retried,
                failureRoute: $failureRoute,
                openAssistantModel: openAssistantModel,
                openSwitchAgent: {
                    #if canImport(PersonaAgentSwitch)
                    showSwitchAgent = true
                    #endif
                }
            )
            ComposerAdvisoryBannersView(
                key: key,
                status: status,
                session: session,
                isMain: isMain,
                canLoop: canLoop,
                draftState: draftState,
                showsUltracodeLost: showsUltracodeLost,
                showsAgyQuota: showsAgyQuota,
                assistantModelPickAvailable: assistantModelPickAvailable,
                activeSuggestion: activeSuggestion,
                allowAdvisory: allowAdvisory,
                pickAgyAccount: pickAgyAccount,
                fillSuggestion: { suggestionText in
                    text = suggestionText
                    selection = TextSelection(insertionPoint: suggestionText.endIndex)
                    focused = true
                },
                sendSuggestion: { suggestionText in
                    Task { await sendText(suggestionText) }
                }
            )
            ComposerAttachmentsAndMenusView(
                key: key,
                inCall: inCall,
                files: files,
                videos: videos,
                hasImages: !images.isEmpty,
                held: held,
                slash: slashList,
                promptEpoch: savedPrompts.epoch,
                mentionShown: mentionShown,
                textBinding: textBinding,
                selectionBinding: selectionBinding,
                mentionSource: mentionSource,
                mentionKeys: mentionKeys,
                dismissSlash: { withAnimation(Theme.Motion.standard) { slashDismissed = true } },
                pickSlash: { row, epoch in pickSlash(row, promptEpoch: epoch) },
                quoteMention: { quoteMention($0) }
            )
            // A call that ended by itself: 「语音已结束 · 继续」 over the box, until the page goes (docs/assistant/voice.md 1.2 L).
            if allowAdvisory(.voiceEnded), let voice, showsVoiceEnded {
                voice.endedLine(key: key)
                    .transition(.move(edge: .bottom).combined(with: .opacity))
            }
            if let voice, inCall {
                voice.bar(key: key, label: nil)
                    .transition(.opacity)
            } else {
                if usesShellComposer {
                    ComposerShellHost(draft: draftState, selectionBox: selectionBox, writeDraft: { applyTypedDraft($0) },
                                      placeholder: showQueueHint ? String(localized: "Add a note (queued)")
                                          : (suggestion ?? assistantPlaceholder),
                                      showsFieldHoldPrompt: !showQueueHint && suggestion == nil,
                                      focused: $fieldFocused, canSend: canSend,
                                      hasAttachments: hasAttachments,
                                      stop: status.isActive && session?.canInterrupt == true ? { Task { await model.interrupt(key) } } : nil,
                                      voice: voiceEntry,
                                      voiceLabel: model.voice?.iconLabel(key),
                                      modesTitle: modesTitle,
                                      modesDisclosure: assistantModelPickAvailable,
                                      quotes: contexts,
                                      gate: gate,
                                      openAttach: attachOpener,
                                      glows: glowsWhileReplying,
                                      dictationHints: { [model, key] in DictationLanguage.ownerTexts(model.chat(key).items) },
                                      dictationRequest: nil,
                                      takeDictation: nil,
                                      onDictationActiveChange: nil,
                                      pasteImage: { add($0) },
                                      send: { deliverOrGate() }) {
                        Button { showPhotos = true } label: { Label("Photos", systemImage: Theme.Icon.photos) }
                        if CameraPicker.isAvailable {
                            Button { showCamera = true } label: { Label("Take Photo [Chat View 6e3a10]", systemImage: Theme.Icon.camera) }
                        }
                        moduleMenuItems
                        Button { showFiles = true } label: { Label("Files", systemImage: Theme.Icon.file) }
                        mentionMenuItem
                        voiceMenuItem
                        extensionPrompts
                        if !shellChat || offersMainClear { quickCommands }
                    } modes: {
                        SessionModesMenu(key: key, session: session, picksModel: canPickModel, setsModes: setsModes,
                                         setsEffortOnly: setsEffortOnly, mainConversation: isMainAssistantChat,
                                         otherModel: canPickModel ? { typingModel = true } : nil,
                                         assistantPick: openAssistantModel,
                                         assistantModelName: assistantEffectiveName, pick: pickMode,
                                         switchAgent: canSwitchEngine ? {
                                             #if canImport(PersonaAgentSwitch)
                                             showSwitchAgent = true
                                             #endif
                                         } : nil,
                                         shown: .read(model, key: key, session: session))
                    } top: {
                        if assistantChrome { ComposerTopSlot(key: key) }
                    }
                    .environment(\.composerListKeys, activeListKeys)
                } else if StyleSpec.current.components == .beautiful {
                    // The BeautifulUI style's prompt bar; every other style keeps the original input line. Its direct
                    // model action opens the main chat's Change Model sheet, including on macOS (#6542).
                    PromptComposer(placeholder: showQueueHint ? String(localized: "Add a note (queued)") : (suggestion ?? placeholder ?? String(localized: "Message Claude")),
                                   text: textBinding, selection: selectionBinding, focused: $fieldFocused,
                                   hasAttachments: hasAttachments,
                                   disabled: isResumingStopped,
                                   stop: status.isActive && model.session(key)?.canInterrupt == true ? { Task { await model.interrupt(key) } } : nil,
                                   attach: PromptItems.attachments(camera: CameraPicker.isAvailable, modules: Modules.registry.composerActions)
                                       + (model.voice?.listsVoiceChat == true ? [PromptItems.voice] : []),
                                   offersRoles: offersRoleMentions,
                                   mentions: mentions,
                                   commands: promptCommands,
                                   models: canPickModel ? PromptItems.composerModels(running: model.session(key)?.shownModel, list: runningModels) : [],
                                   modelID: PromptItems.runningModelID(model.session(key)?.shownModel, list: runningModels),
                                   assistantModelName: assistantModelPickAvailable ? (assistantEffectiveName ?? String(localized: "Change Model…")) : nil,
                                   assistantPick: openAssistantModel,
                                   pickModel: { id in
                                       let currentSession = model.session(key)
                                       let pick = PromptItems.modelPick(id, running: currentSession?.shownModel, list: runningModels)
                                       // while it works, on a node that keeps the pick for after the turn (#38346)
                                       if pick != .typeID, let queued = SessionModes.queuedPick(currentSession, model: id, effort: SessionModes.keptEffort(current: currentSession?.effort, targetID: id, list: runningModels), list: runningModels) {
                                           Task { await model.applyQueuedPick(key, queued) }
                                           return
                                       }
                                       switch pick {
                                       case .typeID: typingModel = true // #1644: through …/modes
                                       case .keep: break
                                       // a session whose node takes the model (#6294) or a stopped Claude session (#28681): through …/modes, never as a message
                                       case .send where currentSession?.sendsModelViaModes == true:
                                           let keptEffort = SessionModes.keptEffort(current: currentSession?.effort, targetID: id, list: runningModels)
                                           Task {
                                               if currentSession?.canEditStoppedClaudeModel == true {
                                                   _ = await model.setModes(key, effort: keptEffort, model: id)
                                               } else {
                                                   let applied = await model.setModes(key, model: id)
                                                   if applied, let keptEffort {
                                                       await model.setModes(key, effort: keptEffort)
                                                   }
                                               }
                                           }
                                       case .send(let text): model.sendNow(key, text: text, images: []) // photos and quotes stay for the message
                                       }
                                   },
                                   onAttach: { source in
                                       // A PhotosPicker cannot present from inside the menu: these sheets hang off the composer.
                                       if let action = Modules.registry.composerAction(id: source.id) { moduleSheet = action; return }
                                       switch source.id {
                                       case "photo": showPhotos = true
                                       case "camera": showCamera = true
                                       case PromptItems.voice.id: startVoice()
                                       default: showFiles = true
                                       }
                                   },
                                   onMention: { source in
                                       guard let ref = PromptItems.quote(source, in: model.sessionsNow) else { return false }
                                       contexts.wrappedValue.append(ref)
                                       return true
                                   },
                                   onCommand: { command in
                                       // by id: a saved prompt of the same name types its text (#11410)
                                       switch PromptItems.ownCommand(command, permissions: canPickPermissions) {
                                       case .loop:
                                           Task { @MainActor in startDraft(SlashCommand.loop.text) }
                                       case .permissions: showPermissions = true
                                       case .clear:
                                           if let action = directionClear { action.start() }
                                           else if offersMainClear { Task { await runMainClear() } }
                                           else if canClear { confirmClear = true }
                                       case nil: return false
                                       }
                                       return true
                                   },
                                   quotes: contexts,
                                   pasteImage: { add($0) },
                                   send: { // the bar clears the draft right after
                                       let t = text
                                       if startDirectionClear(t) { return }
                                       if offersMainClear, MainClearCommand.isCommand(t, attachments: ridingAlong) {
                                           if model.mainClearNeedsConfirmation() {
                                               confirmMainClear = true
                                               Task { @MainActor in text = t }
                                               return
                                           }
                                           Task {
                                               let ok = await model.clearMainContext()
                                               if !ok { text = t }
                                           }
                                           return
                                       }
                                       if let gate { gate.action(); Task { @MainActor in text = t }; return } // the draft stays
                                       if held.busy { return holdForUploads(restoring: t) }
                                       Task {
                                           let accepted = await sendText(t, draftClearedByBar: true)
                                           if !accepted, model.restoreUnsentDraft(t, for: key) { selection = nil }
                                       }
                                   })
                } else {
                    ComposerRow(placeholder: showQueueHint ? String(localized: "Add a note (queued)") : (suggestion ?? placeholder ?? String(localized: "Message Claude")),
                                text: textBinding, selection: selectionBinding, focused: $fieldFocused, canSend: canSend,
                                stop: status.isActive && model.session(key)?.canInterrupt == true ? { Task { await model.interrupt(key) } } : nil,
                                send: { deliverOrGate() }, quotes: contexts,
                                gate: gate, pasteImage: { add($0) }) {
                        // A PhotosPicker inside a Menu never presents (the menu dismisses first): present it from here.
                        Button { showPhotos = true } label: { Label("Photos", systemImage: Theme.Icon.photos) }
                        if CameraPicker.isAvailable {
                            Button { showCamera = true } label: { Label("Take Photo [Chat View 6e3a10]", systemImage: Theme.Icon.camera) }
                        }
                        moduleMenuItems
                        Button { showFiles = true } label: { Label("Files", systemImage: Theme.Icon.file) }
                        voiceMenuItem
                        extensionPrompts
                        quickCommands
                    }
                }
            }
        }
    }
    #endif

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("Composer")
        #endif
        #if os(iOS)
        composerStackLifecycleView
            // Scene-phase-gated polling and voice support live in an isolated background child so pulling down
            // Notification Center / Control Center or backgrounding never redraws the entire `Composer` (#48751).
            .background {
                ComposerScenePhaseDriver(
                    key: key,
                    declarations: declarations,
                    ultracodeOffered: ultracodeOffered,
                    voiceOffered: { voiceEntry != nil },
                    startVoice: { startVoice(inApp: true) }
                )
            }
            .modifier(ComposerShellTasksModifier(
                key: key,
                allowsSend: allowsSend,
                canPickPermissions: canPickPermissions,
                canLoop: canLoop,
                contexts: contexts,
                comments: comments,
                showPermissions: $showPermissions,
                setDraftAndFocus: { value in
                    text = value
                    selection = .cursor(utf16: text.utf16.count, in: text)
                    focused = true
                },
                setDraftText: { text = $0 },
                setFocused: { focused = $0 }
            ))
            .modifier(composerStateObserversModifier)
            .modifier(ComposerConfirmationDialogsHost(
                key: key,
                confirmClear: $confirmClear,
                confirmMainClear: $confirmMainClear,
                routeAttachment: $routeAttachment,
                clearing: $clearing,
                onCleared: onCleared,
                performMainClear: { await performMainClear() },
                sendText: { raw in _ = await sendText(raw) }
            ))
            .modifier(composerPickersModifier)
            .modifier(composerSheetsAndSyncModifier)
        #else
        composerStack
            // Scene-phase-gated polling and voice support live in an isolated background child so pulling down
            // Notification Center / Control Center or backgrounding never redraws the entire `Composer` (#48751).
            .background {
                ComposerScenePhaseDriver(
                    key: key,
                    declarations: declarations,
                    ultracodeOffered: ultracodeOffered,
                    voiceOffered: { voiceEntry != nil },
                    startVoice: { startVoice(inApp: true) }
                )
            }
            .modifier(ComposerShellTasksModifier(
                key: key,
                allowsSend: allowsSend,
                canPickPermissions: canPickPermissions,
                canLoop: canLoop,
                contexts: contexts,
                comments: comments,
                showPermissions: $showPermissions,
                setDraftAndFocus: { value in
                    text = value
                    selection = .cursor(utf16: text.utf16.count, in: text)
                    focused = true
                },
                setDraftText: { text = $0 },
                setFocused: { focused = $0 }
            ))
            .modifier(composerStateObserversModifier)
            .modifier(ComposerConfirmationDialogsHost(
                key: key,
                confirmClear: $confirmClear,
                confirmMainClear: $confirmMainClear,
                routeAttachment: $routeAttachment,
                clearing: $clearing,
                onCleared: onCleared,
                performMainClear: { await performMainClear() },
                sendText: { raw in _ = await sendText(raw) }
            ))
            .modifier(composerPickersModifier)
            .modifier(composerSheetsAndSyncModifier)
        #endif
    }

    private var composerStateObserversModifier: ComposerStateObserversModifier {
        #if os(iOS)
        ComposerStateObserversModifier(
            key: key,
            suggestion: suggestion,
            slashEmpty: slashList.isEmpty,
            mentionShown: mentionShown != nil,
            slashSkillRequest: slashSkillRequest,
            skillPicks: skillPicks,
            mentionTokenStart: mentionToken?.start,
            mentionKeys: mentionKeys,
            hasSlashPrefix: draftState.hasSlashPrefix,
            focused: focused,
            isFocusedNow: { focused },
            setFocused: { focused = $0 },
            slashDismissed: $slashDismissed,
            onFocus: onFocus,
            canClear: canClear,
            confirmClear: $confirmClear,
            floatingController: floatingController
        )
        #else
        ComposerStateObserversModifier(
            key: key,
            suggestion: suggestion,
            slashEmpty: slashList.isEmpty,
            mentionShown: mentionShown != nil,
            slashSkillRequest: slashSkillRequest,
            skillPicks: skillPicks,
            mentionTokenStart: mentionToken?.start,
            mentionKeys: mentionKeys,
            hasSlashPrefix: draftState.hasSlashPrefix,
            focused: focused,
            isFocusedNow: { focused },
            setFocused: { focused = $0 },
            slashDismissed: $slashDismissed,
            onFocus: onFocus,
            canClear: canClear,
            confirmClear: $confirmClear
        )
        #endif
    }

    private var composerPickersModifier: ComposerPickersModifier {
        #if os(iOS)
        ComposerPickersModifier(
            key: key,
            showPhotos: $showPhotos,
            picks: $picks,
            showFiles: $showFiles,
            files: files,
            uploadDest: uploadDest,
            attachHost: attachHost,
            attachPanel: attachPanel,
            floatingController: floatingController,
            attachOpener: attachOpener,
            mentionOpen: mentionToken != nil,
            mentionFilter: $mentionFilter,
            contextPick: $contextPick,
            contexts: contexts,
            setFocused: { focused = $0 }
        )
        #else
        ComposerPickersModifier(
            key: key,
            showPhotos: $showPhotos,
            picks: $picks,
            showFiles: $showFiles,
            files: files,
            uploadDest: uploadDest
        )
        #endif
    }

    private var composerSheetsAndSyncModifier: ComposerSheetsAndSyncModifier {
        #if canImport(PersonaAgentSwitch)
        ComposerSheetsAndSyncModifier(
            key: key,
            files: files,
            uploadDest: uploadDest,
            showCamera: $showCamera,
            moduleSheet: $moduleSheet,
            showScan: $showScan,
            typingModel: $typingModel,
            showSwitchAgent: $showSwitchAgent,
            showPermissions: $showPermissions,
            permissionsPick: $permissionsPick,
            pickMode: pickMode,
            assistantModelTaskID: assistantModelTaskID(),
            refreshAssistantModels: { await refreshAssistantModels() },
            picks: picks,
            loadPicks: { await load($0) },
            covered: covered,
            addImage: { add($0) },
            addScan: { addScan($0) },
            setFocused: { focused = $0 }
        )
        #else
        ComposerSheetsAndSyncModifier(
            key: key,
            files: files,
            uploadDest: uploadDest,
            showCamera: $showCamera,
            moduleSheet: $moduleSheet,
            showScan: $showScan,
            typingModel: $typingModel,
            showPermissions: $showPermissions,
            permissionsPick: $permissionsPick,
            pickMode: pickMode,
            assistantModelTaskID: assistantModelTaskID(),
            refreshAssistantModels: { await refreshAssistantModels() },
            picks: picks,
            loadPicks: { await load($0) },
            covered: covered,
            addImage: { add($0) },
            addScan: { addScan($0) },
            setFocused: { focused = $0 }
        )
        #endif
    }
}

private struct ComposerCriticalBannersView: View {
    @Environment(AppModel.self) private var model
    let key: SessionKey
    let status: SessionStatus
    let session: Session?
    let assistantConversation: Bool
    let assistantChrome: Bool
    let offlineManager: HubManager?
    let isMain: Bool
    @Binding var retried: String?
    @Binding var failureRoute: ReadinessRoute?
    let openAssistantModel: (() -> Void)?
    let openSwitchAgent: () -> Void

    var body: some View {
        // Critical prompts below are never gated or suppressed by advisory arbitration.
        if !assistantConversation { SessionLiveRetryNote(key: key) }
        BackgroundTasksBlockerBanner(key: key)
        if offlineManager == nil, let session, let away = model.offlineAgent(session) {
            Text(verbatim: away.line)
                .font(Theme.Font.caption).foregroundStyle(.secondary)
                .frame(maxWidth: .infinity, alignment: .leading)
                .accessibilityIdentifier("chat-offline-agent")
        }
        if let m = offlineManager {
            ManagerOfflineNote(manager: m)
                .transition(.move(edge: .bottom).combined(with: .opacity))
        } else if let s = session, s.starting == true || s.startError != nil {
            StartingNote(error: s.startError, agent: s.agentLabel, coded: s.startErrorCode?.isEmpty == false)
                .transition(.move(edge: .bottom).combined(with: .opacity))
            SessionShellQuestion(session: s)
                .transition(.move(edge: .bottom).combined(with: .opacity))
        } else if let s = session, let reason = s.attentionReason, !reason.isEmpty, s.state == .needsYou {
            AttentionNote(reason: reason, link: s.externalLink, key: key)
                .transition(.move(edge: .bottom).combined(with: .opacity))
        } else if let s = session, let reason = s.failureReason, !reason.isEmpty, !status.isActive,
                  retried != reason {
            // Continue alone (not what is in the box); the note goes at once and stays gone for this notice, while the
            // host takes the message and the list catches up.
            FailureNote(reason: reason, link: s.externalLink) {
                retried = reason
                model.sendNow(key, text: "继续") // i18n-ignore
            }
            .transition(.move(edge: .bottom).combined(with: .opacity))
        }
        // Live in another engine too (docs/integrations/engines.md "Host sets"): this one owns it, as the web says.
        if let s = session, !s.assistant, let hosts = s.alsoOpenIn {
            AlsoOpenNote(hosts: hosts)
                .transition(.move(edge: .bottom).combined(with: .opacity))
        }
        #if canImport(PersonaAgentSwitch)
        if !assistantChrome {
            AgentSwitchStatusBanner(key: key, openPicker: openSwitchAgent)
        }
        #endif
        if isMain {
            // The main conversation: what it still needs, or a refused send (docs/assistant/onboarding.md 4.4, 5.2).
            ReadinessHomeCard(key: key, pickModel: openAssistantModel, route: $failureRoute)
                .transition(.move(edge: .bottom).combined(with: .opacity))
        } else if session?.assistant == true, let f = model.readiness.failure {
            CodedFailureCard(failure: f, route: $failureRoute)
                .transition(.move(edge: .bottom).combined(with: .opacity))
        }
    }
}

private struct ComposerAdvisoryBannersView: View {
    let key: SessionKey
    let status: SessionStatus
    let session: Session?
    let isMain: Bool
    let canLoop: Bool
    let draftState: ComposerDraftState
    let showsUltracodeLost: Bool
    let showsAgyQuota: Bool
    let assistantModelPickAvailable: Bool
    let activeSuggestion: String?
    let allowAdvisory: (ComposerAdvisoryBanner) -> Bool
    let pickAgyAccount: ((AgyAccountChoice) -> Void)?
    let fillSuggestion: (String) -> Void
    let sendSuggestion: (String) -> Void

    var body: some View {
        // Secondary advisory banners share a single slot in Assistant conversations (`ComposerBannerCoordinator`).
        // A resume turned ultracode off (#1307): one line to turn it back on, or dismiss.
        if allowAdvisory(.ultracodeLost), let s = session, showsUltracodeLost {
            UltracodeLostNote(key: key, session: s)
                .transition(.move(edge: .bottom).combined(with: .opacity))
        }
        // After an upstream refusal the session runs on a fallback model (#4489): which, and the way back.
        if showsAgyQuota, let s = session {
            AgyQuotaNotice(key: key, session: s,
                           pickAccount: s.canSend && assistantModelPickAvailable ? pickAgyAccount : nil)
                .transition(.move(edge: .bottom).combined(with: .opacity))
        } else if allowAdvisory(.modelFallback), let s = session, s.modelFallback != nil {
            ModelFallbackCard(key: key, session: s, working: status.isActive)
                .transition(.move(edge: .bottom).combined(with: .opacity))
        }
        if isMain, allowAdvisory(.tabsMoved) {
            TabBarNotice() // the first time the places are along the foot (#24480)
        }
        if isMain, allowAdvisory(.pushHealth) {
            PushHealthNotice(group: key.group)
        }
        if allowAdvisory(.compaction) {
            CompactionSlot(key: key) // an assistant conversation's Compact context (#1762)
        }
        if canLoop, draftState.isLoopDraft {
            ComposerLoopDraftHint(draft: draftState)
        }
        if allowAdvisory(.suggestion), let activeSuggestion {
            SuggestionPill(text: activeSuggestion, risky: session?.suggestionRisky == true) {
                fillSuggestion(activeSuggestion)
            } send: {
                sendSuggestion(activeSuggestion)
            }
            .transition(.move(edge: .bottom).combined(with: .opacity))
        }
    }
}

private struct ComposerAttachmentsAndMenusView: View {
    @Environment(AppModel.self) private var model
    let key: SessionKey
    let inCall: Bool
    let files: FileAttachments
    let videos: VideoAttachments
    let hasImages: Bool
    let held: ComposerAttachments
    #if os(iOS)
    let comments: Binding<[MessageComment]>
    #endif
    let slash: SlashList
    let promptEpoch: Int
    let mentionShown: MentionToken?
    let textBinding: Binding<String>
    let selectionBinding: Binding<TextSelection?>
    let mentionSource: MentionSource
    let mentionKeys: MentionMenuKeys
    let dismissSlash: () -> Void
    let pickSlash: (SlashMenuRow, Int) -> Void
    let quoteMention: (ContextRef) -> Void

    var body: some View {
        if !inCall {
            if !files.items.isEmpty { FileAttachmentsBar(files: files) }
            if !videos.items.isEmpty { VideoAttachmentsBar(videos: videos) }
            if hasImages {
                ComposerImages.editable(held) // a tap marks it up before sending
            }
            #if os(iOS)
            if !(model.composerComments[key] ?? []).isEmpty {
                CommentCardsRow(comments: comments)
                    .transition(.move(edge: .bottom).combined(with: .opacity))
            }
            #endif
            // In the stack, not over it: the composer sits in its own hosting controller, which takes no touches
            // outside its bounds (#518).
            if !slash.isEmpty {
                SlashMenu(rows: slash.rows, status: slash.status, dismiss: dismissSlash) {
                    pickSlash($0, promptEpoch)
                }
                .transition(.move(edge: .bottom).combined(with: .opacity))
            }
            if let token = mentionShown {
                ComposerMentionMenu(token: token, text: textBinding, selection: selectionBinding, source: mentionSource, keys: mentionKeys,
                                    quote: quoteMention)
                    .transition(.move(edge: .bottom).combined(with: .opacity))
            }
        }
    }
}

#if os(iOS)
private struct ComposerStackLifecycleView: View {
    let key: SessionKey
    let status: SessionStatus
    let isMain: Bool
    let isMainAssistantChat: Bool
    let assistantChrome: Bool
    let covered: Bool
    let allowsSend: Bool
    let canAutoResumeStopped: Bool
    let canLoop: Bool
    let canSend: Bool
    let hasAttachments: Bool
    let canPickModel: Bool
    let setsModes: Bool
    let setsEffortOnly: Bool
    let canSwitchEngine: Bool
    let assistantModelPickAvailable: Bool
    let assistantEffectiveName: String?
    let assistantPlaceholder: String
    let modesTitle: SessionModes.ComposerTitle?
    let suggestion: String?
    let offlineManager: HubManager?
    let draftState: ComposerDraftState
    let selectionBox: ComposerSelectionBox
    let held: ComposerAttachments
    let files: FileAttachments
    let videos: VideoAttachments
    let hasImages: Bool
    let comments: Binding<[MessageComment]>
    let contexts: Binding<[ContextRef]>
    let slash: SlashList
    let promptEpoch: Int
    let mentionShown: MentionToken?
    let textBinding: Binding<String>
    let selectionBinding: Binding<TextSelection?>
    let mentionSource: MentionSource
    let mentionKeys: MentionMenuKeys
    let gate: SendGate?
    let attachOpener: ((CGRect) -> Void)?
    let glowsWhileReplying: Bool
    let floatingController: CompactFloatingController?
    let composerPlacement: UIPlacementProjection?
    let attachMenuSections: [AttachMenuSection]
    let phoneEffortSource: PhoneEffortSource?
    let activeListKeys: ComposerListKeys?
    let voiceEntry: (() -> Void)?
    @Binding var activePromptDraft: SessionKey?
    @Binding var failureRoute: ReadinessRoute?
    @Binding var retried: String?
    @Binding var shellFocused: Bool
    @Binding var showPhotos: Bool
    @Binding var showFiles: Bool
    @Binding var typingModel: Bool
    let openAssistantModel: (() -> Void)?
    let pickAgyAccount: ((AgyAccountChoice) -> Void)?
    let pickMode: ((String) -> Void)?
    let openSwitchAgent: () -> Void
    let applyTypedDraft: (String) -> Void
    let applyPhoneEffort: (PhoneEffortSource, String) -> Void
    let reference: (AttachContextAction) -> Void
    let fillSavedPrompt: (String, Int) -> Void
    let addImage: (UIImage) -> Void
    let deliverOrGate: () -> Void
    let dismissSlash: () -> Void
    let pickSlash: (SlashMenuRow, Int) -> Void
    let quoteMention: (ContextRef) -> Void
    let fillSuggestion: (String) -> Void
    let sendSuggestion: (String) -> Void

    var body: some View {
        notesStack
            .onAppear { activePromptDraft = key }
            .onChange(of: key) { activePromptDraft = key }
            .onDisappear { activePromptDraft = nil }
            .readinessSheets($failureRoute)
            .modifier(MainReadinessRefresh(enabled: isMain))
    }

    private var notesStack: ComposerNotesStackView {
        ComposerNotesStackView(
            key: key,
            status: status,
            isMain: isMain,
            isMainAssistantChat: isMainAssistantChat,
            assistantChrome: assistantChrome,
            covered: covered,
            allowsSend: allowsSend,
            canAutoResumeStopped: canAutoResumeStopped,
            canLoop: canLoop,
            canSend: canSend,
            hasAttachments: hasAttachments,
            canPickModel: canPickModel,
            setsModes: setsModes,
            setsEffortOnly: setsEffortOnly,
            canSwitchEngine: canSwitchEngine,
            assistantModelPickAvailable: assistantModelPickAvailable,
            assistantEffectiveName: assistantEffectiveName,
            assistantPlaceholder: assistantPlaceholder,
            modesTitle: modesTitle,
            suggestion: suggestion,
            offlineManager: offlineManager,
            draftState: draftState,
            selectionBox: selectionBox,
            held: held,
            files: files,
            videos: videos,
            hasImages: hasImages,
            comments: comments,
            contexts: contexts,
            slash: slash,
            promptEpoch: promptEpoch,
            mentionShown: mentionShown,
            textBinding: textBinding,
            selectionBinding: selectionBinding,
            mentionSource: mentionSource,
            mentionKeys: mentionKeys,
            gate: gate,
            attachOpener: attachOpener,
            glowsWhileReplying: glowsWhileReplying,
            floatingController: floatingController,
            composerPlacement: composerPlacement,
            attachMenuSections: attachMenuSections,
            phoneEffortSource: phoneEffortSource,
            activeListKeys: activeListKeys,
            voiceEntry: voiceEntry,
            failureRoute: $failureRoute,
            retried: $retried,
            shellFocused: $shellFocused,
            showPhotos: $showPhotos,
            showFiles: $showFiles,
            typingModel: $typingModel,
            openAssistantModel: openAssistantModel,
            pickAgyAccount: pickAgyAccount,
            pickMode: pickMode,
            openSwitchAgent: openSwitchAgent,
            applyTypedDraft: applyTypedDraft,
            applyPhoneEffort: applyPhoneEffort,
            reference: reference,
            fillSavedPrompt: fillSavedPrompt,
            addImage: addImage,
            deliverOrGate: deliverOrGate,
            dismissSlash: dismissSlash,
            pickSlash: pickSlash,
            quoteMention: quoteMention,
            fillSuggestion: fillSuggestion,
            sendSuggestion: sendSuggestion
        )
    }
}

private struct ComposerNotesStackView: View {
    @Environment(AppModel.self) private var model
    @Environment(\.shell) private var shell
    let key: SessionKey
    let status: SessionStatus
    let isMain: Bool
    let isMainAssistantChat: Bool
    let assistantChrome: Bool
    let covered: Bool
    let allowsSend: Bool
    let canAutoResumeStopped: Bool
    let canLoop: Bool
    let canSend: Bool
    let hasAttachments: Bool
    let canPickModel: Bool
    let setsModes: Bool
    let setsEffortOnly: Bool
    let canSwitchEngine: Bool
    let assistantModelPickAvailable: Bool
    let assistantEffectiveName: String?
    let assistantPlaceholder: String
    let modesTitle: SessionModes.ComposerTitle?
    let suggestion: String?
    let offlineManager: HubManager?
    let draftState: ComposerDraftState
    let selectionBox: ComposerSelectionBox
    let held: ComposerAttachments
    let files: FileAttachments
    let videos: VideoAttachments
    let hasImages: Bool
    let comments: Binding<[MessageComment]>
    let contexts: Binding<[ContextRef]>
    let slash: SlashList
    let promptEpoch: Int
    let mentionShown: MentionToken?
    let textBinding: Binding<String>
    let selectionBinding: Binding<TextSelection?>
    let mentionSource: MentionSource
    let mentionKeys: MentionMenuKeys
    let gate: SendGate?
    let attachOpener: ((CGRect) -> Void)?
    let glowsWhileReplying: Bool
    let floatingController: CompactFloatingController?
    let composerPlacement: UIPlacementProjection?
    let attachMenuSections: [AttachMenuSection]
    let phoneEffortSource: PhoneEffortSource?
    let activeListKeys: ComposerListKeys?
    let voiceEntry: (() -> Void)?
    @Binding var failureRoute: ReadinessRoute?
    @Binding var retried: String?
    @Binding var shellFocused: Bool
    @Binding var showPhotos: Bool
    @Binding var showFiles: Bool
    @Binding var typingModel: Bool
    let openAssistantModel: (() -> Void)?
    let pickAgyAccount: ((AgyAccountChoice) -> Void)?
    let pickMode: ((String) -> Void)?
    let openSwitchAgent: () -> Void
    let applyTypedDraft: (String) -> Void
    let applyPhoneEffort: (PhoneEffortSource, String) -> Void
    let reference: (AttachContextAction) -> Void
    let fillSavedPrompt: (String, Int) -> Void
    let addImage: (UIImage) -> Void
    let deliverOrGate: () -> Void
    let dismissSlash: () -> Void
    let pickSlash: (SlashMenuRow, Int) -> Void
    let quoteMention: (ContextRef) -> Void
    let fillSuggestion: (String) -> Void
    let sendSuggestion: (String) -> Void

    var body: some View {
        let voice = model.voice
        let inCall = voice?.isLive(on: key) ?? false
        let session = model.session(key)
        // Keep the ordinary placeholder for Steer. Only the send path needs to inspect pending cards.
        let showQueueHint = status.isActive && session.flatMap { model.followUpPreference(for: $0) } != true
        let showsUltracodeLost = session.map { Ultracode.lostShown($0, features: model.features(key.group)) } == true
        let showsAgyQuota = !status.isActive && session.map(AgyQuotaNotice.applies) == true
        let showsModelFallback = session.flatMap { ModelFallbackText.card($0, headless: $0.assistant == true) } != nil
        let showsVoiceEnded = voice != nil && !inCall && voice?.showsEnded(on: key) == true
        let activeSuggestion = inCall ? nil : suggestion
        let assistantConversation = AssistantModelChoice.isAssistantConversation(
            pageIsAssistant: assistantChrome, isMain: isMainAssistantChat, sessionAssistant: session?.assistant == true)
        let advisory: ComposerAdvisoryBanner? = assistantChrome ? ComposerBannerCoordinator.advisory(for: .init(
            critical: .init(
                stoppedAgent: session?.isStopped == true && !canAutoResumeStopped,
                terminalOnly: session?.isTerminalOnly == true,
                readOnlySource: session?.canSend == false && !canAutoResumeStopped && session?.sourceSubtitle != nil,
                missingSession: session == nil && model.missingSessionReason(key) != nil,
                liveRetry: model.liveRetry(key) != nil,
                offlineAgent: offlineManager == nil && session.flatMap { model.offlineAgent($0) } != nil,
                managerOffline: offlineManager != nil,
                startingOrError: session.map { $0.starting == true || $0.startError != nil } == true,
                attention: session.map { !($0.attentionReason ?? "").isEmpty && $0.state == .needsYou } == true,
                failure: session.map { !($0.failureReason ?? "").isEmpty && !status.isActive && retried != $0.failureReason } == true,
                readinessOrFailure: isMain
                    ? (model.readiness.failure != nil || model.readiness.homeCardStep != nil
                       || model.readiness.probeError != nil || model.readiness.probe != nil)
                    : (session?.assistant == true && model.readiness.failure != nil),
                pendingConfirmation: !model.interactions(for: key).isEmpty,
                backgroundTasksBlocked: session?.undelivered?.contains(where: \.isBackgroundBlocked) == true
            ),
            advisories: .init(
                modelFallback: showsModelFallback && !showsAgyQuota,
                ultracodeLost: showsUltracodeLost,
                compaction: model.compactionNote(key) != nil,
                pushHealth: isMain && PushHealthStore.shared.notice(group: key.group) != nil,
                tabsMoved: isMain && TabBarNotice.waiting(shell: shell),
                voiceEnded: showsVoiceEnded,
                suggestion: activeSuggestion != nil
            )
        )) : nil
        let allowAdvisory: (ComposerAdvisoryBanner) -> Bool = { banner in
            !assistantChrome || advisory == banner
        }
        VStack(spacing: Theme.Space.s) {
            ComposerCriticalBannersView(
                key: key,
                status: status,
                session: session,
                assistantConversation: assistantConversation,
                assistantChrome: assistantChrome,
                offlineManager: offlineManager,
                isMain: isMain,
                retried: $retried,
                failureRoute: $failureRoute,
                openAssistantModel: openAssistantModel,
                openSwitchAgent: openSwitchAgent
            )
            ComposerAdvisoryBannersView(
                key: key,
                status: status,
                session: session,
                isMain: isMain,
                canLoop: canLoop,
                draftState: draftState,
                showsUltracodeLost: showsUltracodeLost,
                showsAgyQuota: showsAgyQuota,
                assistantModelPickAvailable: assistantModelPickAvailable,
                activeSuggestion: activeSuggestion,
                allowAdvisory: allowAdvisory,
                pickAgyAccount: pickAgyAccount,
                fillSuggestion: fillSuggestion,
                sendSuggestion: sendSuggestion
            )
            ComposerAttachmentsAndMenusView(
                key: key,
                inCall: inCall,
                files: files,
                videos: videos,
                hasImages: hasImages,
                held: held,
                comments: comments,
                slash: slash,
                promptEpoch: promptEpoch,
                mentionShown: mentionShown,
                textBinding: textBinding,
                selectionBinding: selectionBinding,
                mentionSource: mentionSource,
                mentionKeys: mentionKeys,
                dismissSlash: dismissSlash,
                pickSlash: pickSlash,
                quoteMention: quoteMention
            )
            ComposerIOSInputBarView(
                key: key,
                status: status,
                session: session,
                inCall: inCall,
                showsVoiceEnded: showsVoiceEnded,
                allowVoiceEnded: allowAdvisory(.voiceEnded),
                showQueueHint: showQueueHint,
                suggestion: suggestion,
                assistantPlaceholder: assistantPlaceholder,
                draftState: draftState,
                selectionBox: selectionBox,
                canSend: canSend,
                hasAttachments: hasAttachments,
                voiceEntry: voiceEntry,
                modesTitle: modesTitle,
                assistantModelPickAvailable: assistantModelPickAvailable,
                contexts: contexts,
                gate: gate,
                attachOpener: attachOpener,
                glowsWhileReplying: glowsWhileReplying,
                floatingController: floatingController,
                composerPlacement: composerPlacement,
                attachMenuSections: attachMenuSections,
                canPickModel: canPickModel,
                setsModes: setsModes,
                setsEffortOnly: setsEffortOnly,
                isMainAssistantChat: isMainAssistantChat,
                openAssistantModel: openAssistantModel,
                assistantEffectiveName: assistantEffectiveName,
                pickMode: pickMode,
                canSwitchEngine: canSwitchEngine,
                assistantChrome: assistantChrome,
                covered: covered,
                allowsSend: allowsSend,
                phoneEffortSource: phoneEffortSource,
                activeListKeys: activeListKeys,
                shellFocused: $shellFocused,
                showPhotos: $showPhotos,
                showFiles: $showFiles,
                typingModel: $typingModel,
                openSwitchAgent: openSwitchAgent,
                applyTypedDraft: applyTypedDraft,
                applyPhoneEffort: applyPhoneEffort,
                reference: reference,
                fillSavedPrompt: fillSavedPrompt,
                addImage: addImage,
                deliverOrGate: deliverOrGate
            )
        }
    }
}

private struct ComposerIOSInputBarView: View {
    @Environment(AppModel.self) private var model
    let key: SessionKey
    let status: SessionStatus
    let session: Session?
    let inCall: Bool
    let showsVoiceEnded: Bool
    let allowVoiceEnded: Bool
    let showQueueHint: Bool
    let suggestion: String?
    let assistantPlaceholder: String
    let draftState: ComposerDraftState
    let selectionBox: ComposerSelectionBox
    let canSend: Bool
    let hasAttachments: Bool
    let voiceEntry: (() -> Void)?
    let modesTitle: SessionModes.ComposerTitle?
    let assistantModelPickAvailable: Bool
    let contexts: Binding<[ContextRef]>
    let gate: SendGate?
    let attachOpener: ((CGRect) -> Void)?
    let glowsWhileReplying: Bool
    let floatingController: CompactFloatingController?
    let composerPlacement: UIPlacementProjection?
    let attachMenuSections: [AttachMenuSection]
    let canPickModel: Bool
    let setsModes: Bool
    let setsEffortOnly: Bool
    let isMainAssistantChat: Bool
    let openAssistantModel: (() -> Void)?
    let assistantEffectiveName: String?
    let pickMode: ((String) -> Void)?
    let canSwitchEngine: Bool
    let assistantChrome: Bool
    let covered: Bool
    let allowsSend: Bool
    let phoneEffortSource: PhoneEffortSource?
    let activeListKeys: ComposerListKeys?
    @Binding var shellFocused: Bool
    @Binding var showPhotos: Bool
    @Binding var showFiles: Bool
    @Binding var typingModel: Bool
    let openSwitchAgent: () -> Void
    let applyTypedDraft: (String) -> Void
    let applyPhoneEffort: (PhoneEffortSource, String) -> Void
    let reference: (AttachContextAction) -> Void
    let fillSavedPrompt: (String, Int) -> Void
    let addImage: (UIImage) -> Void
    let deliverOrGate: () -> Void

    var body: some View {
        composerNotes
    }

    @ViewBuilder private var composerNotes: some View {
        let voice = model.voice
        // A call that ended by itself: 「语音已结束 · 继续」 over the box, until the page goes (docs/assistant/voice.md 1.2 L).
        if allowVoiceEnded, let voice, showsVoiceEnded {
            voice.endedLine(key: key)
                .transition(.move(edge: .bottom).combined(with: .opacity))
        }
        if let voice, inCall {
            voice.bar(key: key, label: nil)
                .transition(.opacity)
        } else {
            // On iOS `ChatComposerKind.card` is always `true`, so iOS compiles directly to `ComposerShellHost`
            // without retaining unreachable `PromptComposer` / `ComposerRow` branches.
            ComposerShellHost(draft: draftState, selectionBox: selectionBox, writeDraft: applyTypedDraft,
                              placeholder: showQueueHint ? String(localized: "Add a note (queued)")
                                  : (suggestion ?? assistantPlaceholder),
                              showsFieldHoldPrompt: !showQueueHint && suggestion == nil,
                              focused: $shellFocused, canSend: canSend,
                              hasAttachments: hasAttachments,
                              stop: status.isActive && session?.canInterrupt == true ? { Task { await model.interrupt(key) } } : nil,
                              voice: voiceEntry,
                              voiceLabel: model.voice?.iconLabel(key),
                              modesTitle: modesTitle,
                              modesDisclosure: assistantModelPickAvailable,
                              quotes: contexts,
                              gate: gate,
                              openAttach: attachOpener,
                              glows: glowsWhileReplying,
                              dictationHints: { [model, key] in DictationLanguage.ownerTexts(model.chat(key).items) },
                              dictationRequest: floatingController?.pendingDictationRequest,
                              takeDictation: floatingController.map { controller in { controller.takeDictation($0) } },
                              onDictationActiveChange: floatingController.map { controller in
                                  { active in
                                      controller.isDictating = active
                                  }
                              },
                              pasteImage: addImage,
                              send: deliverOrGate) {
                // The iPhone's tap opens the panel, its touch and hold this menu; the iPad's + is the menu, with
                // Photos and Files first.
                let filesPlacement = composerPlacement?.deviceVisibility(of: ComposerActionPlacement.attachLocal.id)
                if attachOpener == nil || filesPlacement == .more {
                    Section {
                        if attachOpener == nil {
                            Button { showPhotos = true } label: { Label("Photos", systemImage: Theme.Icon.photos) }
                        }
                        if filesPlacement == nil || filesPlacement == .more {
                            Button { showFiles = true } label: { Label("Files", systemImage: Theme.Icon.file) }
                                .accessibilityIdentifier("composer-menu-files")
                        }
                    }
                }
                AttachMenuItems(sections: attachMenuSections)
            } modes: {
                SessionModesMenu(key: key, session: session, picksModel: canPickModel, setsModes: setsModes,
                                 setsEffortOnly: setsEffortOnly, mainConversation: isMainAssistantChat,
                                 otherModel: canPickModel ? { typingModel = true } : nil,
                                 assistantPick: openAssistantModel,
                                 assistantModelName: assistantEffectiveName, pick: pickMode,
                                 switchAgent: canSwitchEngine ? openSwitchAgent : nil,
                                 // Read here, not in the menu: it is drawn apart and compared (#29052).
                                 shown: .read(model, key: key, session: session))
            } top: {
                if assistantChrome { ComposerTopSlot(key: key) }
                if !covered, allowsSend {
                    PinnedSavedPromptRow(key: key) { id, epoch in fillSavedPrompt(id, epoch) }
                }
                ComposerAttachmentShortcuts(placement: composerPlacement, files: { showFiles = true }, mention: reference)
            }
            .modifier(PhoneEffortMenu(source: phoneEffortSource, apply: applyPhoneEffort))
            .environment(\.composerPlacement, composerPlacement)
            .environment(\.composerListKeys, activeListKeys)
        }
    }
}
#endif

private struct ComposerConfirmationDialogsHost: ViewModifier {
    @Environment(AppModel.self) private var model
    let key: SessionKey
    @Binding var confirmClear: Bool
    @Binding var confirmMainClear: Bool
    @Binding var routeAttachment: RouteAttachmentPrompt?
    @Binding var clearing: Bool
    let onCleared: ((SessionKey) -> Void)?
    let performMainClear: () async -> Void
    let sendText: (String) async -> Void

    func body(content: Content) -> some View {
        content
            .accessibleConfirmationDialog("Clear Context?", isPresented: $confirmClear, titleVisibility: .visible) {
                Button("Clear [Chat View 1ef3de]", role: .destructive) {
                    clearing = true
                    Task {
                        let next = await model.clearContext(key)
                        clearing = false
                        if let next { onCleared?(next) }
                    }
                }
            } message: {
                Text("\(model.session(key)?.agentLabel ?? "Claude") will start a new session. This chat stays in your history, and the page moves to the new session.")
            }
            .accessibleConfirmationDialog("Clear Context?", isPresented: $confirmMainClear, titleVisibility: .visible) {
                Button("Clear", role: .destructive) { Task { await performMainClear() } }
            } message: {
                Text("The current main chat will be archived with any running reply, waiting card, or unsent attachment. You can open it from the next notice.")
            }
            .accessibleConfirmationDialog("Attachments can't be sent straight to a task yet.", isPresented: Binding(
                get: { routeAttachment != nil },
                set: { if !$0 { routeAttachment = nil } }
            ), titleVisibility: .visible) {
                Button("Send to Persona") {
                    guard let pending = routeAttachment else { return }
                    routeAttachment = nil
                    TasksStore.shared.routes[pending.conversation] = nil
                    Task { await sendText(pending.raw) }
                }
                Button("Open Chat") {
                    guard let pending = routeAttachment else { return }
                    routeAttachment = nil
                    TasksStore.shared.detailTask = pending.todoID
                }
            } message: {
                Text("Send through Persona to forward, or open the task chat and attach them there.")
            }
    }
}

#if os(iOS)
private struct PinnedSavedPromptRow: View {
    @Environment(AppModel.self) private var model
    let key: SessionKey
    let fill: (String, Int) -> Void

    var body: some View {
        let store = SavedPromptStore.shared
        if let projection = store.placements.projection, store.matchesDraft(key, model: model) {
            let prompts = SavedPromptPlacement.pinned(in: projection, library: store.prompts)
            let epoch = store.epoch
            if !prompts.isEmpty {
                ScrollView(.horizontal) {
                    LazyHStack(spacing: Theme.Space.s) {
                        ForEach(prompts) { prompt in
                            Button { fill(prompt.id, epoch) } label: {
                                Chip(text: prompt.name, symbol: Theme.Icon.insert, shrinks: true)
                                    .scaledFrame(maxWidth: Theme.Size.box240)
                                    .tapTargetHeight()
                                    .contentShape(.rect)
                            }
                            .buttonStyle(.plain)
                            .accessibilityHint("Fills the input box.")
                            .accessibilityIdentifier("pinned-saved-prompt-\(prompt.id)")
                        }
                    }
                    .padding(.horizontal, Theme.Space.m)
                }
                .scrollIndicators(.hidden)
                .scaledFrame(height: Theme.Size.tapTarget)
            }
        }
    }
}

/// The starter supplies its existing bindings and catalog. The conversation tools host owns the
/// preview, placement and capability checks, including another check before applying a selection.
struct StarterPhoneEffort: ViewModifier {
    let modes: StarterComposer.ShellModes
    let starter: AssistantStarterModels
    let disabled: Bool
    let gated: Bool
    let source: @MainActor () -> String
    @Environment(AppModel.self) private var model
    @Environment(\.phoneChatComposer) private var phone
    @Environment(\.composerPlacement) private var placement

    private var available: Bool {
        guard phone, !disabled, !gated, !modes.health, ComposerModelVariant(in: placement) != .compact,
              (placement?.deviceVisibility(of: ComposerActionPlacement.model.id) ?? .pinned) == .pinned,
              let effective = StarterModesMenu.effective(modes: modes, mainDefault: starter.mainDefault, model: model),
              let list = starter.lists[effective.launcher] else { return false }
        return list.effortRule != "none" && list.locked == nil
    }

    @inline(never) private func phoneEffort() -> PhoneEffortChoice? {
        guard available else { return nil }
        let owner = source()
        let options = starter.options(for: owner)
        guard options.count > 1 else { return nil }
        let selected = modes.effort
        // Inherit the launcher's choice, exactly as in the regular starter menu.
        let inherit = SessionModes.Option(id: "", title: String(localized: "Use Launcher's"), detail: "", symbol: Theme.Icon.effortAuto)
        return PhoneEffortChoice(owner: owner, options: [inherit] + options, selected: selected) { id in
            guard available, source() == owner, selected == modes.effort, starter.options(for: owner) == options,
                  id != selected, id.isEmpty || options.contains(where: { $0.id == id }) else { return }
            modes.effort = id
        }
    }

    func body(content: Content) -> some View {
        content.environment(\.phoneEffortChoice, phoneEffort())
    }
}

private struct PhoneEffortMenu: ViewModifier {
    let source: PhoneEffortSource?
    let apply: (PhoneEffortSource, String) -> Void
    @Environment(AppModel.self) private var model
    @Environment(\.composerPlacement) private var placement
    @State private var resolved: PhoneEffortSource?
    @State private var options: [SessionModes.Option] = []

    private var choice: PhoneEffortChoice? {
        guard let source, source == resolved else { return nil }
        return PhoneEffortChoice(owner: source.key.sessionID, options: options, selected: source.selected) { id in
            guard resolved == source, options.contains(where: { $0.id == id }) else { return }
            apply(source, id)
        }
    }

    func body(content: Content) -> some View {
        let offered = source != nil && ComposerModelVariant(in: placement) != .compact
            && (placement?.deviceVisibility(of: ComposerActionPlacement.model.id) ?? .pinned) == .pinned
        content.environment(\.phoneEffortChoice, offered ? choice : nil)
            .tabActiveTask(id: offered ? source : nil) {
                guard offered, let source else {
                    if resolved != nil { resolved = nil }
                    return
                }
                let rows = await source.options(in: model)
                guard !Task.isCancelled else { return }
                options = rows
                resolved = source
            }
    }
}
#endif
