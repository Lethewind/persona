package persona.feature.chat

import persona.core.domain.tasks.TrayDraft
import persona.core.designsystem.dense
import persona.core.designsystem.text
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.animation.AnimatedVisibility
import androidx.compose.animation.fadeOut
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.LocalContentColor
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.*
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.luminance
import androidx.compose.ui.input.nestedscroll.nestedScroll
import androidx.compose.ui.layout.Layout
import androidx.compose.ui.layout.MeasurePolicy
import androidx.compose.ui.layout.Placeable
import androidx.compose.ui.layout.layoutId
import androidx.compose.ui.layout.onSizeChanged
import androidx.compose.ui.platform.LocalWindowInfo
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.constrainHeight
import androidx.compose.ui.unit.constrainWidth
import androidx.compose.ui.unit.dp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.compose.currentStateAsState
import persona.core.chatlist.*
import persona.core.contracts.*
import persona.core.contracts.api.*
import persona.core.contracts.archiveReason
import persona.core.contracts.localizedArchiveLabel
import persona.core.designsystem.*
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.icons.PhIcons
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.hideFromAccessibility
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import persona.core.domain.ChatTaps
import persona.core.domain.chatBubbles
import persona.core.domain.waitsAsCodex
import persona.core.domain.shownUndelivered
import persona.core.domain.lines.ChatLine
import persona.core.domain.lines.isBotmuxNothingToSend
import persona.core.domain.sort.isBotmux
import persona.core.domain.models.AgentModelPanel
import persona.core.domain.lines.isLiveStatus
import persona.core.domain.lines.placeFailed
import persona.core.domain.sort.READ_ONLY
import persona.core.domain.sort.canApprove
import persona.core.domain.sort.canAnswerInteraction
import persona.core.domain.sort.canChangeEffortOnly
import persona.core.domain.sort.canChangeModes
import persona.core.domain.sort.canConfigureStoppedClaudeModes
import persona.core.domain.sort.canContinueCodex
import persona.core.domain.sort.canSwitchListedModes
import persona.core.domain.sort.canInterrupt
import persona.core.domain.sort.isBackgroundOnly
import persona.core.domain.sort.isForegroundWorking
import persona.core.domain.sort.canSend
import persona.core.domain.sort.canComposeSession
import persona.core.domain.sort.canResumeOnSend
import persona.core.domain.sort.isStoppedAgent
import persona.core.domain.sort.stoppedClaudeModes
import persona.core.domain.sort.TerminalResume
import persona.core.domain.sort.terminalResume
import persona.core.domain.sort.canTerminal
import persona.core.domain.sort.canTypeClaudeCommands
import persona.core.domain.sort.displayTitle
import persona.core.domain.sort.shownCloseout
import persona.feature.chat.media.ChatImageViewer
import persona.core.domain.rewind.Rewind
import persona.core.navigation.MessageJumps
import dagger.hilt.android.EntryPointAccessors
import dagger.hilt.internal.GeneratedComponentManager
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import java.util.UUID
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.FlowPreview
import kotlinx.coroutines.flow.drop
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import persona.core.designsystem.R as DesignR

// Finish the fade in the existing gap below the tab strip, without changing the chat's content padding.
private val TabbedChatScrollEdgeStyle = ScrollEdgeStyle.Gradient.copy(overlap = Tokens.Space.Standard.s)

/** Guidance supplied by the Assistant host for its main conversation's composer. */
val LocalMainChatGuidance = androidx.compose.runtime.compositionLocalOf<(@Composable () -> Unit)?> { null }

/** Whether the Assistant host's setup gate currently blocks sending in this conversation. */
val LocalMainChatBlocked = androidx.compose.runtime.compositionLocalOf { false }

/** Optional composer placeholder override supplied by the Assistant host (e.g. a pinned leader conversation). */
val LocalAssistantChatPlaceholder = androidx.compose.runtime.compositionLocalOf<String?> { null }

/** The shell supplies repositories and optional terminal/navigation affordances, never wire clients. */
@OptIn(ExperimentalMaterial3Api::class, FlowPreview::class)
@Composable
fun ChatScreen(
    sessionKey: SessionKey, repository: ChatRepository, sender: MessageSender,
    interactions: InteractionCenter, sessions: SessionsRepository, onBack: () -> Unit,
    onTerminal: ((SessionKey) -> Unit)? = null,
    /** Resume in Terminal (#5565): open the terminal and resume there; null when the shell has no terminal. */
    onResumeInTerminal: ((SessionKey) -> Unit)? = null,
    chrome: ChatChromeBindings = ChatChromeBindings(),
    pendingBadge: @Composable () -> Unit = { PendingBadge(PendingStatus.NeedsReview) },
    readingKey: ChatReadingKey? = null,
    anchorStore: ChatAnchorStore? = null,
    renderStyle: ChatRenderStyle = ChatRenderStyle.Agent,
    textUpdates: Map<String, ChatTextUpdate> = emptyMap(),
    composerService: ChatComposerService? = null,
    composerState: ChatComposerState? = null,
    onDraftChanged: ((ChatComposerDraft) -> Unit)? = null,
    onContextCleared: ((SessionKey) -> Unit)? = null,
    statusBindings: ChatStatusBindings = ChatStatusBindings(),
    embedded: Boolean = false,
    showTopBar: Boolean = true,
    historyReadOnly: Boolean = false,
    historyFooter: (@Composable () -> Unit)? = null,
    /** Display metadata for a history entry that is absent from the live session list. */
    historySession: Session? = null,
    /** The host already knows this is Health; do not briefly route its files as ordinary attachments while the row loads. */
    healthChat: Boolean = false,
    composerUpload: ComposerAttachmentUpload? = null,
    /** The host reads only the newest item's role/kind for Persona's face; no second transcript subscription. */
    onLatestItemChanged: ((Item?) -> Unit)? = null,
) {
    PersonaTheme(darkTheme = MaterialTheme.colorScheme.background.luminance() < 0.5f) {
        LaunchedEffect(sessionKey, chrome.childSessionId) {
            chrome.childSessionId?.let {
                persona.core.navigation.MessageJumps.request(sessionKey.machineId, sessionKey.sessionId, persona.core.domain.lines.ChildSessionCards.call(it))
            }
        }
        val storage = repository as? ChatLocalStorage
        val local by (storage?.localStorage ?: remember { kotlinx.coroutines.flow.MutableStateFlow<ChatStorageSnapshot?>(null) })
            .collectAsStateWithLifecycle()
        val scopedReadingKey = readingKey ?: local?.let { ChatReadingKey(it.scope, sessionKey.path) }
        val questionReads = rememberChatQuestionReads(chrome.actions.takeUnless { historyReadOnly })
        key(sessionKey, scopedReadingKey) {
            val readOnlyRefusal = androidx.compose.ui.res.stringResource(R.string.chat_read_only_history)
            val pageSender = remember(sender, historyReadOnly) { if (historyReadOnly) ReadOnlyMessageSender(sender, readOnlyRefusal) else sender }
            ChatPage(
                ChatPageInputs(
                    key = sessionKey, repository = repository, sender = pageSender,
                    interactions = interactions, sessions = sessions, onBack = onBack,
                    onTerminal = onTerminal, onResumeInTerminal = onResumeInTerminal, chrome = chrome,
                    readingKey = scopedReadingKey, anchorStore = anchorStore ?: local?.anchors,
                    renderStyle = renderStyle, textUpdates = textUpdates,
                    composerService = composerService, composerUpload = composerUpload,
                    composer = composerState ?: rememberChatComposerState(),
                    onDraftChanged = onDraftChanged, onContextCleared = onContextCleared,
                    statusBindings = statusBindings, embedded = embedded, showTopBar = showTopBar,
                    historyReadOnly = historyReadOnly, historyFooter = historyFooter,
                    historySession = historySession, healthChat = healthChat,
                    onLatestItemChanged = onLatestItemChanged,
                    questionReads = questionReads,
                ),
            )
        }
    }
}

@Composable
private fun ChatLatestItemEffect(items: List<Item>, onLatestItemChanged: ((Item?) -> Unit)?) {
    val latestItemChanged by rememberUpdatedState(onLatestItemChanged)
    LaunchedEffect(items) { latestItemChanged?.invoke(items.lastOrNull()) }
    DisposableEffect(Unit) { onDispose { latestItemChanged?.invoke(null) } }
}

@Stable
private class ChatPageInputs(
    val key: SessionKey,
    val repository: ChatRepository,
    val sender: MessageSender,
    val interactions: InteractionCenter,
    val sessions: SessionsRepository,
    val onBack: () -> Unit,
    val onTerminal: ((SessionKey) -> Unit)?,
    val onResumeInTerminal: ((SessionKey) -> Unit)?,
    val chrome: ChatChromeBindings,
    val readingKey: ChatReadingKey?,
    val anchorStore: ChatAnchorStore?,
    val renderStyle: ChatRenderStyle,
    val textUpdates: Map<String, ChatTextUpdate>,
    val composerService: ChatComposerService?,
    val composerUpload: ComposerAttachmentUpload?,
    val composer: ChatComposerState,
    val onDraftChanged: ((ChatComposerDraft) -> Unit)?,
    val onContextCleared: ((SessionKey) -> Unit)?,
    val statusBindings: ChatStatusBindings,
    val embedded: Boolean,
    val showTopBar: Boolean,
    val historyReadOnly: Boolean,
    val historyFooter: (@Composable () -> Unit)?,
    val historySession: Session?,
    val healthChat: Boolean,
    val onLatestItemChanged: ((Item?) -> Unit)?,
    val questionReads: QuestionReadsSynchronizer?,
)

@Stable
private class ChatPageSaveables(
    val requestOpened: MutableState<Boolean>,
    val linkContexts: MutableState<List<ChatLinkContext>>,
    val conversationLauncher: MutableState<String?>,
    val conversationModel: MutableState<String?>,
    val hostRetried: MutableState<String?>,
    val clearingPane: MutableState<String?>,
    val openSubagentsPending: MutableState<Boolean>,
)

@Composable
private fun rememberChatPageSaveables(inputs: ChatPageInputs): ChatPageSaveables = ChatPageSaveables(
    requestOpened = rememberSaveable(inputs.chrome.requestId) { mutableStateOf(false) },
    linkContexts = rememberSaveable(stateSaver = ChatLinkContextsSaver) { mutableStateOf(emptyList()) },
    conversationLauncher = rememberSaveable(inputs.key.path, inputs.chrome.assistantManagement) { mutableStateOf(null) },
    conversationModel = rememberSaveable(inputs.key.path, inputs.chrome.assistantManagement) { mutableStateOf(null) },
    hostRetried = rememberSaveable(inputs.key.path) { mutableStateOf(null) },
    clearingPane = rememberSaveable { mutableStateOf(null) },
    openSubagentsPending = rememberSaveable(inputs.key.path, inputs.chrome.openSubagents) { mutableStateOf(inputs.chrome.openSubagents) },
)

@Stable
private class ChatPageAsyncProjections(
    val searchableItems: State<List<Item>>,
    val preloadUrls: State<List<String>>,
)

@Composable
private fun rememberChatPageAsyncProjections(
    liveItems: ChatLiveItems,
    searchVisible: Boolean,
    timeline: ChatTimeline,
    timelineVersionState: MutableIntState,
): ChatPageAsyncProjections {
    val searchableItems = produceState(emptyList<Item>(), liveItems, searchVisible) {
        if (!searchVisible) return@produceState
        val searchProjection = ChatSearchProjection()
        kotlinx.coroutines.flow.combine(
            liveItems.revisions,
            snapshotFlow { timelineVersionState.intValue },
        ) { revision, version -> revision to version }.collect { (revision, version) ->
            val items = withContext(Dispatchers.Default) {
                searchProjection.update(revision, timeline.isFrozen(), version) {
                    timeline.searchItems(revision.current())
                }
            }
            if (items != null) value = items
        }
    }
    // Only fresh Agent replies preload their links (ChatLinks.toPreload): paging old history never does.
    val preloadUrls = produceState(emptyList<String>(), liveItems) {
        chatLinkPreloads(liveItems.revisions).collect { value = it }
    }
    return ChatPageAsyncProjections(searchableItems, preloadUrls)
}

@Composable
private fun ChatCanSendState(canSend: Boolean) = rememberUpdatedState(canSend)

@Composable
private fun ChatReadOnlyState(readOnly: Boolean) = rememberUpdatedState(readOnly)

@Composable
private fun ChatStoppedResumeSessionState(session: Session?) = rememberUpdatedState(session)

@Composable
private fun ChatUserSendStarted(
    key: SessionKey,
    sendFlight: ChatSendFlightController,
    compactResend: CompactResendController,
    ownSendStore: OwnSendStore,
    appContext: android.content.Context,
): (String, ChatComposerDraft, List<ChatLinkContext>, String) -> Unit =
    remember(key, sendFlight, compactResend, ownSendStore, appContext) {
        { id: String, draft: ChatComposerDraft, contexts: List<ChatLinkContext>, wireText: String ->
            compactResend.recordUserSend(id, OutgoingPayload(wireText))
            ownSendStore.record(
                chatKey = key.path,
                clientMessageId = id,
                text = wireText,
                imageCount = draft.attachments.count { it.image },
                attachments = draft.attachments,
                context = appContext,
            )
            sendFlight.beginSend(
                clientMessageId = id,
                displayText = draft.text,
                wireText = wireText,
                hasAttachments = draft.attachments.isNotEmpty(),
                hasLinkContexts = contexts.isNotEmpty(),
            )
        }
    }

@Stable
private class ChatPageActions {
    lateinit var current: ChatPageContext

    val onDeliveryAction: (OutboxMessage, DeliveryAction) -> Unit = { message, action ->
        current.deliveryAction(message, action)
    }
    val onUndeliveredAction: (UndeliveredMessage, DeliveryAction) -> Unit = { message, action ->
        current.undeliveredAction(message, action)
    }
    val onReadFullText: (SessionKey, Item) -> Unit = { owner, item ->
        current.readFullText(owner, item)
    }
    val onReadOwnFullText: (Item) -> Unit = { item ->
        current.readFullText(current.key, item)
    }
    val onFreezeTimeline: () -> Unit = { current.freezeTimeline() }
    val onFollowTimeline: () -> Unit = { current.followTimeline() }
    val onRevealWithheldTimeline: () -> Unit = { current.advanceTimeline() }
    val onFollowEnd: () -> Unit = { current.followEnd() }
    val onExpand: (Item) -> Unit = { item -> current.expand(item) }
    val onToggle: (String) -> Unit = { id -> current.toggle(id) }
    val onSendDefault: () -> Unit = { current.send() }
    val onSendText: (String) -> Unit = { text -> current.send(text) }
    val onSendCommandUnit: (String?) -> Unit = { text -> current.send(text) }
    val onNotice: (String?) -> Unit = { current.interactionController.notice.value = it }
    val onStatusDetails: () -> Unit = { current.flags.statusSheet.value = true }
    val onQuoteTarget: (MessageTarget) -> Unit = { current.quoteTarget(it) }
    val onQuoteWords: (MessageTarget, String) -> Unit = { target, words -> current.quoteWords(target, words) }
    val onApproveTray: (List<Pair<Interaction, Resolution>>) -> Unit = { current.approveTray(it) }
    val onSendTray: (TrayDraft) -> Unit = { current.sendTray(it) }
    val onAnswerInteraction: (Interaction, Resolution) -> Unit = { interaction, resolution ->
        current.interactionController.answer(interaction, resolution)
    }
    val onDiscardInteraction: (Interaction) -> Unit = { current.interactionController.discard(it) }
    val onStackOverlay: (Boolean) -> Unit = { current.flags.stackOverlay.value = it }
    val onHeaderOverlay: (Boolean) -> Unit = { current.flags.headerOverlay.value = it }
    val onModeOverlay: (Boolean) -> Unit = { current.flags.modeOverlay.value = it }
    val onPillOverlay: (Boolean) -> Unit = { current.flags.pillOverlay.value = it }
    val onComposerOverlay: (Boolean) -> Unit = { current.flags.composerOverlay.value = it }
    val onTaskVisibilityChanged: (Boolean) -> Unit = { current.flags.taskPageVisible.value = it }
    val onOverviewVisible: (Boolean) -> Unit = { current.flags.overviewOpen.value = it }
    val onOpenSubagentsHandled: () -> Unit = { current.saveables.openSubagentsPending.value = false }
    val onSearchOpen: () -> Unit = { current.search.open(current.chatList, onFreezeTimeline) }
    val onLinkContext: (ChatLinkContext) -> Unit = { context ->
        val ctx = current
        if (ctx.readOnly || !ctx.canCompose) {
            ctx.interactionController.notice.value = ctx.res.getString(R.string.chat_screen_read_only_context)
        } else {
            ctx.saveables.linkContexts.value = ctx.saveables.linkContexts.value + context
        }
    }
    val onLinkEdit: suspend (ChatLinkContext, String) -> Unit = { selection, instruction ->
        val ctx = current
        if (ctx.readOnly || !ctx.canCompose) {
            ctx.interactionController.notice.value = ctx.res.getString(R.string.chat_screen_read_only_edit)
        } else {
            val targetKey = if (ctx.stoppedAutoResume && ctx.session != null) {
                val resumed = ctx.stoppedResumeBridge.resume(ctx.session!!)
                resumed.key.takeIf { it.machineId.isNotBlank() && it.sessionId.isNotBlank() } ?: ctx.key
            } else ctx.key
            ctx.inputs.sender.send(
                targetKey,
                ChatLinkContext.editMessage(selection, instruction, ctx.pageReader.context.resources),
                selection.id,
            )
            ctx.followEnd()
        }
    }
    val onLinkVisibilityChanged: (Boolean) -> Unit = { visible ->
        val flags = current.flags
        flags.linkVisible.value = visible
        if (visible) {
            flags.fullText.value = null
            flags.statusSheet.value = false
        }
    }
    val onOverlayContext: (String) -> Unit = { text ->
        val ctx = current
        val inputs = ctx.inputs
        val title = ctx.session?.displayTitle(inputs.renderStyle != ChatRenderStyle.Assistant && inputs.chrome.preferHerdrTabName)
            ?: ctx.res.getString(R.string.chat_screen_untitled)
        ctx.saveables.linkContexts.value = ctx.saveables.linkContexts.value +
            messageContext(title, text, ctx.pageReader.context.resources)
        ctx.interactionController.notice.value = ctx.res.getString(R.string.chat_screen_added_context)
    }
    val onOverlayDelete: (MessageTarget) -> Unit = { target ->
        val ctx = current
        ctx.messages.firstOrNull { it.clientMessageId == target.id }?.let { message ->
            ctx.deliveryAction(message, if (message.state.allows(DeliveryAction.Cancel)) DeliveryAction.Cancel else DeliveryAction.Delete)
        }
    }
    val onOverlayEditPending: (MessageTarget) -> Unit = { target ->
        val ctx = current
        ctx.messages.firstOrNull { it.clientMessageId == target.id }?.let { message ->
            ctx.deliveryAction(message, DeliveryAction.Edit)
        }
    }
}

@Stable
private class ChatPageContext(
    val privateView: MutableState<persona.core.contracts.api.OutboxView?>,
    val inputs: ChatPageInputs,
    val actions: ChatPageActions,
    val saveables: ChatPageSaveables,
    val flags: ChatPageFlags,
    val pageSources: ChatPageSources,
    val pageSession: ChatPageSession,
    val snapshot: persona.core.contracts.api.ChatSnapshot,
    val liveItems: ChatLiveItems,
    val pageCloseout: ChatPageCloseout,
    val canSend: Boolean,
    val canCompose: Boolean,
    val stoppedAutoResume: Boolean,
    val stoppedResumeBridge: ChatStoppedResumeBridge,
    val canApprove: Boolean,
    val canTerminal: Boolean,
    val connection: ConnectionState?,
    val controls: ChatChromeState,
    val chromeOverlay: Boolean,
    val requestFolds: RequestFolds,
    val pageTrays: ChatPageTrays,
    val pageRequests: ChatPageRequests,
    val decisionIds: List<String>,
    val decisionState: ToDecideState,
    val decisionIndex: Int?,
    val showingDecision: Boolean,
    val heldActions: persona.core.contracts.api.HeldAgentActions?,
    val held: HeldChatMessages,
    val keptMessages: List<UndeliveredMessage>,
    val backgroundOwner: Session?,
    val openBackground: ((BackgroundDestination) -> Unit)?,
    val openBackgroundList: (() -> Unit)?,
    val feedback: AppFeedback?,
    val deliveryActions: ChatDeliveryActions,
    val sendFlight: ChatSendFlightController,
    val interactionController: ChatInteractionController,
    val pageTakeover: CodexTakeoverCoordinator?,
    val pageHeaderFold: ChatPageHeaderFold,
    val activityInHeader: Boolean,
    val pageAwait: ChatPageAwait,
    val waitingOnYou: Boolean,
    val rewindEdit: ChatPageRewindEdit,
    val pageProjection: ChatPageProjection,
    val childCards: ChatChildren,
    val pageLines: ChatPageLines,
    val earlierEngines: EarlierEnginePresentation?,
    val asyncProjections: ChatPageAsyncProjections,
    val pageContent: ChatPageContent,
    val glass: Boolean,
    val agentChat: Boolean,
    val compactAgentPhone: Boolean,
    val compactGlassAgent: Boolean,
    val errorLine: String?,
    val status: StatusLineState,
    val assistantFooterStatus: StatusLineState?,
    val personaName: String,
    val readyLine: String?,
    val pageRecap: ChatPageRecap,
    val pageReader: ChatPageReader,
    val imageLimits: ImageLimits,
    val pageFolds: ChatPageFolds,
    val currentSnapshotItems: State<List<Item>>,
    val currentViewItems: State<List<Item>>,
    val currentLive: State<Boolean>,
    val currentOpenWork: State<Set<String>>,
    val currentProjectedFrom: State<List<Item>?>,
    val computer: persona.core.domain.ComputerActivity?,
    val computerLine: ChatLine.Work?,
    val persistModelPick: Boolean,
    val messageMenu: MessageMenuState,
    val forkRewind: ChatPageForkRewind,
    val pageSubagents: ChatPageSubagents,
    val messageActions: ChatRowActionPreparation,
    val lastUserId: String?,
    val continueText: String,
    val taskState: ChatPageTaskHost,
    val pushedDetail: TaskSheet?,
    val modelActions: ChatPageModelActions,
    val pageCovered: Boolean,
    val pageListKeys: ChatPageListKeys,
    val virtualReplies: VirtualChatReplies,
    val replacement: Session?,
    val pageLinks: ChatPageLinks,
    val liveAnswerId: String?,
    val replyUsage: Map<String, ReplyUsageView>,
    val starredChat: StarredChatContext,
    val onQuestionReadJump: (String) -> Unit,
    val followUpState: FollowUpModeState,
) {
    val key: SessionKey get() = inputs.key
    val session: Session? get() = pageSession.session
    val readOnly: Boolean get() = pageSession.readOnly
    val historyOnly: Boolean get() = pageSession.historyOnly
    val scope get() = pageSources.scope
    val res get() = pageSources.res
    val viewSnapshot get() = rewindEdit.displayedSnapshot
    val projection get() = pageProjection.projection
    val lines get() = pageLines.lines
    val messages get() = held.outbox
    val taskHost get() = taskState.host
    val chatList get() = pageHeaderFold.chatList
    val search get() = pageHeaderFold.search
    val timeline get() = pageAwait.timeline

    /**
     * Session-memory cache of lazily expanded server background folds by fold id (#35466). In-memory only: it never
     * reaches the Room history cache budget and is dropped with this page context.
     */
    private val backgroundFoldCache = java.util.concurrent.ConcurrentHashMap<String, List<Item>>()

    fun deliveryAction(message: OutboxMessage, action: DeliveryAction) =
        interactionController.deliveryAction(message, action)

    fun undeliveredAction(message: UndeliveredMessage, action: DeliveryAction) {
        val target = session ?: return
        runUndeliveredAction(
            target, inputs.chrome.actions, message, action, scope, res, feedback, flags.undeliveredBusy, flags.undeliveredEdits,
            pageSession.refreshDetail, inputs.sessions::refresh,
            onNotice = { interactionController.notice.value = it },
            onRestoreEdit = { restored ->
                val restoredContexts = inputs.composer.restoreQueued(restored.text, photosBeside = restored.images)
                if (restoredContexts.isNotEmpty()) {
                    saveables.linkContexts.value = restoredContexts.fold(saveables.linkContexts.value, ::withQuote)
                }
            },
            isCurrentSession = {
                val active = pageSession.session
                key == target.key && (active == null || active.key == target.key)
            },
        )
    }

    fun readFullText(owner: SessionKey, item: Item) {
        scope.launch {
            try { flags.fullText.value = inputs.repository.fullText(owner, item.id) }
            catch (e: CancellationException) { throw e }
            catch (e: Exception) {
                if (feedback?.failure(e) != true) interactionController.notice.value = operationFeedback(e).text.resolve(res)
            }
        }
    }

    fun freezeTimeline() {
        if (timeline.isFrozen()) return
        val frozenItems = pageReader.currentItems()
        if (!timeline.freezeChanged(frozenItems)) return
        pageAwait.timelineVersion.intValue++
        if (currentProjectedFrom.value !== currentSnapshotItems.value ||
            !timeline.matchesLastProjection(
                currentSnapshotItems.value, currentLive.value, currentOpenWork.value,
                pageProjection.currentEmptyGuards.value, inputs.chrome.collaborationRolesEnabled,
            )
        ) {
            pageAwait.projectionVersion.intValue++
        }
    }

    fun followTimeline() {
        if (!timeline.followChanged()) return
        pageAwait.timelineVersion.intValue++
        if (currentProjectedFrom.value !== currentSnapshotItems.value ||
            !timeline.matchesLastProjection(
                currentSnapshotItems.value, currentLive.value, currentOpenWork.value,
                pageProjection.currentEmptyGuards.value, inputs.chrome.collaborationRolesEnabled,
            )
        ) {
            pageAwait.projectionVersion.intValue++
        }
    }

    fun advanceTimeline() {
        if (!timeline.isFrozen()) return
        val viewItems = currentViewItems.value
        val live = if (viewItems === currentSnapshotItems.value) pageReader.currentItems() else viewItems
        if (!timeline.advanceChanged(live)) return
        pageAwait.timelineVersion.intValue++
        pageAwait.projectionVersion.intValue++
    }

    fun followEnd() {
        chatList.returnToLatest()
    }

    fun expand(item: Item) {
        val fold = item.fold ?: return
        // Server scope="background" placeholders use the dedicated fold_work=1 range read with more continuation and
        // a fold-id session-memory cache (#35466); ordinary work folds keep the reducer-driven expandFold path.
        if (fold.scope == "background") {
            expandBackgroundFold(item)
            return
        }
        var folding by pageFolds.folding
        var foldErrors by pageFolds.foldErrors
        if (item.id in folding) return
        val startedHistory = pageFolds.history.value
        folding = folding + item.id; foldErrors = foldErrors - item.id
        scope.launch {
            try {
                val outcome = fetchFoldItems { inputs.repository.expandFold(key, item.seq, fold.throughSeq) }
                val latestHistory = pageFolds.history.value
                if (startedHistory != null && latestHistory != null && latestHistory != startedHistory) return@launch
                when (outcome) {
                    is FoldExpandOutcome.Loaded -> {
                        timeline.unfold(item, outcome.items)
                        pageAwait.timelineVersion.intValue++
                        pageAwait.projectionVersion.intValue++
                    }
                    FoldExpandOutcome.Failed -> foldErrors = foldErrors + (item.id to res.getString(R.string.chat_screen_fold_failed))
                }
            } finally { folding = folding - item.id }
        }
    }

    /**
     * Lazy expansion of a server background fold: reads `[item.seq, fold.throughSeq]` with `fold_work=1`, follows
     * `more` under a bounded page cap, caches the accumulated items in session memory by fold id, and splices them into
     * the timeline (the same in-memory unfold as ordinary folds). Nothing here writes the persistent history cache.
     */
    private fun expandBackgroundFold(item: Item) {
        val fold = item.fold ?: return
        var folding by pageFolds.folding
        var foldErrors by pageFolds.foldErrors
        if (item.id in folding) return
        backgroundFoldCache[item.id]?.let { cached ->
            timeline.unfold(item, cached)
            pageAwait.timelineVersion.intValue++
            pageAwait.projectionVersion.intValue++
            return
        }
        folding = folding + item.id; foldErrors = foldErrors - item.id
        scope.launch {
            try {
                val accumulated = LinkedHashMap<String, Item>()
                var from = item.seq
                var more = true
                var pages = 0
                while (more && pages < persona.core.domain.tasks.MAX_BACKGROUND_FOLD_PAGES) {
                    val page = inputs.repository.loadBackgroundFoldPage(key, from, fold.throughSeq)
                    pages++
                    page.items.forEach { accumulated[it.id] = it }
                    val lastSeq = page.items.lastOrNull()?.seq
                    val next = persona.core.domain.tasks.backgroundFoldNextFromSeq(
                        currentFrom = from, throughSeq = fold.throughSeq, lastSeq = lastSeq, more = page.more,
                    )
                    if (next == null) { more = false } else { from = next }
                }
                val items = accumulated.values.toList()
                // A non-empty page is valid even when every row is an inner work fold: fold_work=1 returns those
                // collapsed tool runs, which the timeline renders as expandable work folds ("inner fold expansion").
                if (items.isEmpty()) {
                    foldErrors = foldErrors + (item.id to res.getString(R.string.chat_background_fold_failed))
                } else {
                    backgroundFoldCache[item.id] = items
                    timeline.unfold(item, items)
                    pageAwait.timelineVersion.intValue++
                    pageAwait.projectionVersion.intValue++
                }
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (_: Exception) {
                foldErrors = foldErrors + (item.id to res.getString(R.string.chat_background_fold_failed))
            } finally {
                folding = folding - item.id
            }
        }
    }

    fun toggle(id: String) {
        val openWork = pageHeaderFold.openWork
        val (next, opened) = toggleWork(WorkOpenState(openWork.toSet()), id)
        val rowId = lines.firstOrNull { it.id == id }?.contentKey ?: id
        val anchored = when {
            opened -> chatList.beginToggle(rowId, riseToTop = chatList.followsEnd)
            !chatList.followsEnd -> chatList.beginToggle(rowId, riseToTop = false)
            else -> false
        }
        if (!anchored) chatList.endExpansion()
        chatList.setExpanded(next.open)
        if (opened) (projection.lines.firstOrNull { it.id == id } as? ChatLine.Work)?.steps
            ?.filterIsInstance<persona.core.domain.lines.WorkItem.Folded>()?.forEach { expand(it.item.item) }
        if (opened) chatList.noteExpansionLoading(pageFolds.folding.value.isNotEmpty())
    }

    val computerPill: (@Composable (Modifier) -> Unit)? = computer?.let { activity ->
        { modifier ->
            ChatComputerPill(
                activity,
                onOpen = computerLine?.let { line ->
                    {
                        if (!line.open) toggle(line.id)
                        if (!chatList.followsEnd) scope.launch { chatList.scrollToRecord(line.contentKey) }
                    }
                },
                modifier,
            )
        }
    }

    fun followUpOptions(): persona.core.domain.FollowUpDeliveryOptions {
        val currentSession = session
        val backgroundEnded = pageAwait.withdrawnTail || currentSession?.isBackgroundOnly() == true ||
            (agentChat && pageRequests.machine?.online == false)
        val heldBackground = keptMessages.any { it.isBackgroundBlocked } ||
            (currentSession?.undelivered?.any { it.isBackgroundBlocked } == true)
        val cardWaits = decisionIds.isNotEmpty() ||
            pageRequests.requests.any { it.sessionKey == key } ||
            (currentSession?.pendingInteractions ?: 0) > 0
        val launcher = saveables.conversationLauncher.value.takeUnless { persistModelPick }
        val model = saveables.conversationModel.value.takeUnless { persistModelPick }
        val next = if (!agentChat && (launcher != null || model != null)) {
            persona.core.domain.FollowUpTurnOptions(launcher = launcher, model = model)
        } else null
        return persona.core.domain.FollowUpDeliveryOptions(
            assistant = pageRequests.assistantChat,
            interject = followUpState.steer,
            interjectAvailable = followUpState.available,
            backgroundEnded = backgroundEnded,
            heldBackground = heldBackground,
            cardWaits = cardWaits,
            next = next,
        )
    }

    fun send(command: String? = null, onFailed: () -> Unit = {}): Boolean {
        val composer = inputs.composer
        val contexts = saveables.linkContexts.value
        val plan = persona.core.domain.FollowUpDelivery.sendPlan(
            session = session,
            options = followUpOptions(),
            controlOrEdit = command != null,
        )
        return interactionController.send(
            command,
            draft = composer.draft, contexts = contexts, hasContent = composer.hasContent, ready = composer.ready,
            wireText = command ?: linkMessage(composer.message(), contexts, pageReader.context.resources),
            paneId = session?.paneId,
            conversationLauncher = saveables.conversationLauncher.value.takeUnless { persistModelPick },
            conversationModel = saveables.conversationModel.value.takeUnless { persistModelPick },
            agentChat = agentChat, onFailed = onFailed,
            onCleared = { refs ->
                saveables.linkContexts.value = saveables.linkContexts.value.filterNot { ref -> refs.any { it.id == ref.id } }
            },
            steer = plan.steer,
        )
    }

    val quoteTarget: (MessageTarget) -> Unit = { target ->
        saveables.linkContexts.value = withQuote(
            saveables.linkContexts.value,
            messageQuote(target.text, target.user, session?.agentLabel ?: "Claude", target.id),
        )
        if (rewindEdit.branchView.viewingHistory) rewindEdit.branchHistory.returnToCurrent()
        inputs.composer.focusRequest++
    }

    val quoteWords: (MessageTarget, String) -> Unit = { target, words ->
        saveables.linkContexts.value = withQuote(
            saveables.linkContexts.value,
            messageQuote(words, target.user, session?.agentLabel ?: "Claude", target.id, ChatLinkContext.PART_SELECTION),
        )
        if (rewindEdit.branchView.viewingHistory) rewindEdit.branchHistory.returnToCurrent()
        inputs.composer.focusRequest++
    }

    fun approveTray(captured: List<Pair<Interaction, Resolution>>) =
        interactionController.approve(captured, pageRequests.taskAgentSessions.value)

    fun sendTray(draft: TrayDraft) {
        if (draft.requiresFullBodyConfirmation) {
            pageTrays.pendingTraySend.value = draft
            return
        }
        sendTrayNow(draft)
    }

    fun confirmTraySend(draft: TrayDraft) {
        pageTrays.pendingTraySend.value = null
        sendTrayNow(draft)
    }

    fun cancelTraySend() {
        pageTrays.pendingTraySend.value = null
    }

    private fun sendTrayNow(draft: TrayDraft) = interactionController.sendTray(draft, confirmedFullBody = true) { current ->
        val chrome = inputs.chrome
        when (current) {
            is TrayDraft.Inbox -> {
                val accepted = chrome.inboxScope?.let { scopeId ->
                    chrome.inboxTrays?.send(
                        scopeId, current.draft,
                        pageTrays.traySendIds.getOrPut(current.draft) { UUID.randomUUID().toString() },
                    )
                } == true
                if (!accepted) interactionController.notice.value = res.getString(R.string.chat_tray_draft_changed)
            }
            is TrayDraft.Feed -> {
                val tasks = pageRequests.tasks
                val latest = tasks?.feeds?.value?.get(key.sessionId)?.firstOrNull { it.id == current.item.id }
                if (latest != current.item || !latest.canSend) {
                    interactionController.notice.value = res.getString(R.string.chat_tray_draft_changed)
                } else {
                    tasks.sendMessage(current.item, current.text) {
                        interactionController.notice.value = operationFeedback(it).text.resolve(res)
                    }
                }
            }
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class, FlowPreview::class)
@Composable
private fun ChatPage(inputs: ChatPageInputs) {
    val key = inputs.key
    val repository = inputs.repository
    val sender = inputs.sender
    val interactions = inputs.interactions
    val sessions = inputs.sessions
    val chrome = inputs.chrome
    val renderStyle = inputs.renderStyle
    val composerService = inputs.composerService
    val composer = inputs.composer
    val statusBindings = inputs.statusBindings
    val showTopBar = inputs.showTopBar
    val historyReadOnly = inputs.historyReadOnly
    val pageSources = rememberChatPageSources(key, repository, sender, interactions, sessions, chrome, statusBindings)
    val scope = pageSources.scope
    val res = pageSources.res
    val sourceSnapshot by pageSources.snapshot
    val sessionList by pageSources.sessionList
    val listedSessions by pageSources.listedSessions
    val machines by pageSources.machines
    val allRequests by pageSources.allRequests
    val allMessages by pageSources.allMessages
    val adoptedSessions by pageSources.adoptedSessions
    val writtenAt by pageSources.writtenAt
    val sendReceipts = pageSources.sendReceipts
    val keptReceipts = remember(sendReceipts) { sendReceipts.filter { it.state == "kept" } }
    var reconciledModes by remember(key) { mutableStateOf<ReconciledModes?>(null) }
    val pageSession = rememberChatPageSession(
        key, chrome, renderStyle, historyReadOnly, inputs.historyFooter, inputs.historySession, res,
        sessionList, listedSessions, adoptedSessions, keptReceipts, sessions,
        pageSources.optimisticUndelivered.value[key].orEmpty(),
        reconciledModes = reconciledModes,
    )
    LaunchedEffect(pageSession.rawSession) {
        val active = reconciledModes ?: return@LaunchedEffect
        val raw = pageSession.rawSession
        if (raw == null || !active.matchesBase(raw)) reconciledModes = null
    }
    val child = pageSession.child
    val workflowAgent = pageSession.workflowAgent
    val historyOnly = pageSession.historyOnly
    val readOnly = pageSession.readOnly
    val row = pageSession.row
    val session = pageSession.session
    val engineHistory = session?.engineHistory.orEmpty()
    val (windows, snapshot) = rememberChatEngineWindowSnapshot(key, renderStyle, engineHistory, sourceSnapshot)
    ChatLatestItemEffect(snapshot.items, inputs.onLatestItemChanged)
    val liveItems = rememberChatLiveItems(snapshot.items, snapshot.liveText, snapshot.streamingItemIds)
    val codexThread = session?.takeIf { it.waitsAsCodex && !historyOnly }?.let {
        pageSources.startedThreads.value[key] ?: codexThreadOf(sessionList, it)
    }
    val followSession = chrome.onFollowSession ?: inputs.onContextCleared ?: chrome.onOpenSession
    val switchedThread = remember(listedSessions, key, renderStyle, historyOnly) {
        if (renderStyle == ChatRenderStyle.Agent && !historyOnly) persona.core.domain.lines.EngineChanges.home(listedSessions, key) else null
    }
    val nextThread = codexThread ?: switchedThread
    LaunchedEffect(nextThread?.key) {
        nextThread?.let { followSession?.invoke(it.key) }
    }
    val pageCloseout = rememberChatPageCloseout(
        key, chrome, renderStyle, child, workflowAgent, row, session, pageSession.switchObservation,
    )
    val canDirectSend = session?.canSend ?: true
    val canApprove = session?.canApprove ?: true
    val canTerminal = session?.canTerminal ?: true
    val connection = chrome.connection?.state?.collectAsStateWithLifecycle()?.value
    val latestRawSession by rememberUpdatedState(pageSession.rawSession)
    val latestRefreshDetail by rememberUpdatedState(pageSession.refreshDetail)
    val controls = remember(key, chrome.actions, pageSources.renamer, interactions) {
        ChatChromeState(
            res, chrome.actions, scope,
            refresh = {
                sessions.refresh()
                latestRefreshDetail()
            },
            onClosed = inputs.onBack,
            renamer = pageSources.renamer,
            interactions = interactions,
            onModesReconciled = { _, action ->
                val base = latestRawSession ?: return@ChatChromeState
                reconciledModes = reconciledModes?.takeIf { it.matchesBase(base) }?.merge(action)
                    ?: ReconciledModes(key, base, action)
            },
        )
    }
    val flags = remember(key) { ChatPageFlags() }
    val actions = remember(key) { ChatPageActions() }
    val chromeOverlay = flags.headerOverlay.value || flags.modeOverlay.value || flags.pillOverlay.value || flags.composerOverlay.value
    val requestFolds = rememberRequestFolds()
    val pageTrays = rememberChatPageTrays(key, chrome, renderStyle, connection, session)
    val pageRequests = rememberChatPageRequests(
        key, chrome, renderStyle, composerService, snapshot, sessionList, machines, allRequests, allMessages, session,
    )
    val stoppedAutoResume = canResumeOnSend(
        session = session,
        machine = pageRequests.machine,
        assistant = renderStyle == ChatRenderStyle.Assistant,
        readOnly = readOnly,
        archived = session?.isArchivedAgent == true,
        subagent = child != null || workflowAgent != null || session?.isSubagent == true,
    )
    val canCompose = canComposeSession(
        session = session,
        machine = pageRequests.machine,
        assistant = renderStyle == ChatRenderStyle.Assistant,
        readOnly = readOnly,
        archived = session?.isArchivedAgent == true,
        subagent = child != null || workflowAgent != null || session?.isSubagent == true,
    )
    val stoppedResumeBridge = ChatStoppedResumeBridgeState(
        key = key,
        chrome = chrome,
        sessions = sessions,
        rawSession = pageSession.rawSession,
        onReconcileResumed = pageSession.onReconcileResumed,
        refreshDetail = pageSession.refreshDetail,
        scope = scope,
    )
    val appContext = LocalContext.current.applicationContext
    val decisionBundle = rememberChatPageDecisionBundle(key, pageRequests.decisions, appContext)
    val decisionIds = decisionBundle.ids
    val decisionState = decisionBundle.state
    val decisionAutoShow = decisionBundle.autoShow
    val decisionIndex = decisionState.selected(decisionIds)
    val showingDecision = decisionIndex != null && pageTrays.assistantTrays.expanded == null && !decisionState.isCollapsed(decisionIds)
    val saveables = rememberChatPageSaveables(inputs)
    LaunchedEffect(decisionIds, decisionAutoShow) { decisionAutoShow.onCards(decisionIds) }
    LaunchedEffect(decisionIds, decisionIndex) { decisionState.reconcile(decisionIds, decisionIndex) }
    LaunchedEffect(chrome.requestId, decisionIds) {
        val request = chrome.requestId ?: return@LaunchedEffect
        if (!saveables.requestOpened.value && request in decisionIds) {
            decisionState.show(decisionIds, request)
            saveables.requestOpened.value = true
        }
    }
    val heldActions = heldActionsFor(repository, key)
    val undelivered = session?.undelivered.takeIf { renderStyle != ChatRenderStyle.Assistant && session?.assistant != true }
    val held = remember(undelivered, snapshot.items, pageRequests.messages) {
        heldChatMessages(undelivered, snapshot.items, pageRequests.messages)
    }
    val messages = held.outbox
    val keptMessages = rememberChatPageKeptMessages(session, renderStyle, snapshot.items, messages, flags.undeliveredEdits)
    val backgroundOwner = session?.takeIf {
        !it.assistant && !it.isSubagent && '@' !in it.sessionId &&
            renderStyle == ChatRenderStyle.Agent && child == null && workflowAgent == null
    }
    val openBackground: ((BackgroundDestination) -> Unit)? = remember(backgroundOwner?.key, backgroundOwner?.manager, flags) {
        backgroundOwner?.let { owner ->
            { destination -> flags.activitySheet.value = BackgroundPanelRequest(owner.key, owner.manager, destination) }
        }
    }
    val openBackgroundList = remember(openBackground) { openBackground?.let { open -> { open(BackgroundDestination.List) } } }
    val feedback = persona.core.designsystem.LocalAppFeedback.current
    val ownSendStore = LocalOwnSendStore.current
    val deliveryActions = remember(sender) { ChatDeliveryActions(sender) }
    val sendFlight = rememberChatSendFlightController(key)
    val compactResendController = rememberChatCompactResend(
        key = key,
        scope = scope,
        resources = res,
        repository = repository,
        sender = sender,
        session = session,
        items = snapshot.items,
        assistantManagement = chrome.assistantManagement,
        refreshSessions = {
            try { sessions.refresh() } catch (cancelled: CancellationException) { throw cancelled } catch (_: Exception) { }
            try { pageSession.refreshDetail() } catch (cancelled: CancellationException) { throw cancelled } catch (_: Exception) { }
        },
        followEnd = actions.onFollowEnd,
        onNotice = { message -> if (feedback?.notice(message) != true) actions.onNotice(message) },
        onOwnSend = { resendId, payload ->
            ownSendStore.record(
                chatKey = key.path,
                clientMessageId = resendId,
                text = payload.text,
                imageCount = payload.images.size,
                images = payload.images,
                context = appContext,
            )
        },
    )
    val onUserSendStarted = ChatUserSendStarted(key, sendFlight, compactResendController, ownSendStore, appContext)
    val onUserSendCancelled = remember(key, sendFlight, compactResendController, ownSendStore, appContext) {
        { id: String ->
            compactResendController.discardUserSend(id)
            ownSendStore.discard(key.path, id, appContext)
            sendFlight.cancelSend(id)
        }
    }
    val interactionController = rememberChatInteractionController(
        key, sender, interactions, sessions, composer, composerService, scope, res, feedback, pageSources.haptics,
        pageRequests, pageTrays, ChatCanSendState(canCompose), ChatReadOnlyState(readOnly), flags.statusSheet,
        deliveryActions, saveables.clearingPane, pageCloseout.drawnSwitch, pageCloseout.switchSession,
        pageRequests.tasks, flags.timelineFollow, flags.submittedContexts,
        onUserSendStarted = onUserSendStarted, onUserSendCancelled = onUserSendCancelled,
        stoppedResumeSession = ChatStoppedResumeSessionState(session.takeIf { stoppedAutoResume }),
        resumeStoppedAgent = stoppedResumeBridge.resume,
        onResumedSessionMoved = followSession,
    )
    val takeoverClient = remember(chrome.takeoverActions, chrome.hubScope) {
        chrome.takeoverActions?.let { CodexTakeoverClient.of(it, chrome.hubScope) }
    }
    val takeoverCoordinator = rememberCodexTakeoverCoordinator(
        client = takeoverClient,
        sessions = sessions,
        onOpenSession = if (historyOnly) null else chrome.onOpenSession,
        onFallbackNotice = actions.onNotice,
        onCompleted = if (historyOnly) ({ _, adopted -> chrome.onOpenSession?.invoke(adopted.key) }) else null,
    )
    val pageTakeover = takeoverCoordinator.takeIf {
        takeoverClient != null && renderStyle != ChatRenderStyle.Assistant && child == null && workflowAgent == null
    }
    val pageHeaderFold = rememberChatPageHeaderFold(inputs.readingKey, inputs.anchorStore, renderStyle, showTopBar, scope)
    val activityInHeader = pageHeaderFold.activityInHeader && openBackgroundList != null
    val pageAwait = rememberChatPageAwait(snapshot, sendReceipts, readOnly, session, messages)
    val waitingOnYou = turnWaitsOnYou(session, key, pageRequests.requests)
    val sending = interactionController.sending.value
    val rewindSending = sending || flags.rewindBusy.value
    val rewindQueued = remember(messages) { Rewind.outgoing(messages.map { it.state }) }
    val rewindAssistant = renderStyle == ChatRenderStyle.Assistant || session?.assistant == true
    val rewindEdit = rememberChatPageFeedAndBranches(
        key, pageRequests.tasks, repository, chrome.actions, session, snapshot, readOnly,
        rewindSending, rewindQueued, rewindAssistant, composer, res, scope, sessions::refresh,
    )
    val viewSnapshot = rewindEdit.displayedSnapshot
    val pageProjection = rememberChatPageProjection(
        viewSnapshot, session, key, pageRequests.requests, pageAwait.live, pageHeaderFold.openWork,
        pageAwait.timeline, pageAwait.projectionVersion.intValue, flags.projectedFrom, repository, rewindEdit.branchView.viewingHistory || rewindEdit.inPlaceEdit.active != null, messages.size,
        collaborationRoles = chrome.collaborationRolesEnabled,
    )
    val childCards = rememberChatChildren(key, session, sessionList, chrome, repository, forceRead = flags.overviewOpen.value)
    val pageModeChanges = rememberChatPageModeChanges(
        key, repository, scope, session, renderStyle, pageAwait.timeline, pageAwait.timelineVersion, pageProjection.projection,
    )
    // The lines present the snapshot window the projection was built from (atomic pairing, see rememberChatPageProjection).
    val pageLines = rememberChatPageLines(
        key, renderStyle, pageProjection.projectedSnapshot, session, pageTrays.foldsBackground, pageTrays.supervisingConversation,
        pageRequests.tasks, pageRequests.taskTodos.value, pageHeaderFold.search, pageHeaderFold.openWork,
        pageProjection.projection, rewindEdit.displayedFeed, rewindEdit.taskPlans, rewindEdit.taskCards,
        childCards.list, modeChanges = pageModeChanges.changes, modeChangesUntil = pageModeChanges.until,
        collaborationRoles = chrome.collaborationRolesEnabled,
        pendingInteractions = allRequests,
        timelinePolicy = pageTrays.timelinePolicy,
    )
    // Opt latest / before_seq reads into timeline fold_classes (when adopted + capable) or legacy fold_background=1
    // for main and direction conversations (#35466, #37328). Any real policy change re-reads and rebuilds the window.
    LaunchedEffect(key, pageTrays.backgroundFoldRequest) {
        repository.setBackgroundFoldPolicy(key, pageTrays.backgroundFoldRequest)
    }
    val earlierEngines = rememberEarlierEngines(
        repository, key, windows, sourceSnapshot,
        ready = snapshot.olderBoundaryKnown && !snapshot.hasOlder && !snapshot.loading,
        collaborationRoles = chrome.collaborationRolesEnabled,
    )
    val asyncProjections = rememberChatPageAsyncProjections(
        liveItems, pageHeaderFold.search.visible, pageAwait.timeline, pageAwait.timelineVersion,
    )
    val pageContent = rememberChatPageContent(pageLines.lines)
    val glass = PersonaTheme.style == AppStyle.Glass
    val agentChat = renderStyle != ChatRenderStyle.Assistant
    val window = LocalWindowLayout.current
    val compactAgentPhone = agentChat && !inputs.embedded && !LocalLargeWindowInput.current &&
        !window.expanded && !window.tabletop && LocalSplitDetail.current == null
    val compactGlassAgent = glass && compactAgentPhone
    val showsItemsErrorBanner = snapshot.showsItemsErrorBanner()
    val errorLine = snapshot.error?.takeIf { agentChat && !showsItemsErrorBanner }
    val taps = pageRequests.taps.value
    val status = chatStatusState(
        res, snapshot, session, pageRequests.machine, messages, pageRequests.requests,
        taps.busy || controls.busy,
        operationUnknown = taps.uncertain.isNotEmpty() || controls.pending != null,
        awaiting = pageAwait.awaitingStatus,
        submittingId = interactionController.sendingId.value.takeIf { sending } ?: interactionController.submittedDraft.value?.first,
        receipts = sendReceipts,
        withdrawnTail = pageAwait.withdrawnTail,
    )
    val assistantFooterStatus = if (renderStyle == ChatRenderStyle.Assistant) {
        assistantListTailStatus(
            status, renderStyle, pageLines.lines, glass, messages,
            pageRequests.composerDeliveries.value, sendReceipts, keptMessages,
        )
    } else null
    val footerShowsSendProgress = assistantFooterStatus != null
    val personaName = persona.core.designsystem.LocalPersonaName.current
    val readyLine = if (readOnly || footerShowsSendProgress) null else gettingReady(
        res, session, messages, liveWork = pageProjection.liveWorkLines.isNotEmpty(),
        name = if (agentChat) chatAgentName(session) else personaName,
    )
    val tailRows = listOfNotNull(
        ERROR_ROW.takeIf { errorLine != null },
        READY_ROW.takeIf { readyLine != null },
        STATUS_ROW.takeIf { assistantFooterStatus != null },
    )
    val pageRecap = rememberChatPageRecap(key, composer, readOnly, pageLines.lines, glass, agentChat)
    val pageReader = rememberChatPageReader(key, repository, viewSnapshot, pageHeaderFold.chatList, pageLines.lines, liveItems)
    val imageLimits = rememberSessionImageLimits(chrome.connection, session?.agent)
    ChatPageComposerEffects(
        key, composer, inputs.onDraftChanged, sessionList, saveables.clearingPane, inputs.onContextCleared, allMessages,
        allRequests, interactionController.notice, res, readOnly, canCompose, imageLimits, saveables.linkContexts, scope,
        pageReader.context, composerService, feedback, interactionController.submittedDraft, flags.submittedContexts,
        pageRequests.taps,
    )
    WithdrawnMessageRestoreEffect(
        key = key,
        snapshot = snapshot,
        session = session,
        readOnly = readOnly,
        canSend = canCompose,
        messages = messages,
        composer = composer,
        repository = repository,
        imageLimits = imageLimits,
        sendFlight = sendFlight,
        ownSendStore = ownSendStore,
        linkContexts = saveables.linkContexts,
        notice = interactionController.notice,
        feedback = feedback,
        res = res,
        context = pageReader.context,
        scope = scope,
    )
    val pageFolds = rememberChatPageFolds(
        key, inputs.onTerminal, renderStyle, readOnly, canTerminal, pageReader.pairingLoader, pageReader.loader,
        inputs.onResumeInTerminal, snapshot.history,
    )
    val currentSnapshotItems = rememberUpdatedState(snapshot.items)
    val currentViewItems = rememberUpdatedState(viewSnapshot.items)
    val currentLive = rememberUpdatedState(pageAwait.live)
    val currentOpenWork = rememberUpdatedState(pageHeaderFold.openWork)
    val currentProjectedFrom = rememberUpdatedState(flags.projectedFrom.value)
    val (computer, computerLine) = rememberChatComputerActivity(readOnly, snapshot.items, machines, key.machineId, pageLines.lines)
    val persistModelPick = session != null &&
        persona.core.domain.models.PersonaModelPanel.MODEL_PICK in persona.core.designsystem.LocalHubFeatures.current
    val messageMenuState = remember(key) { MessageMenuState() }
    val forkRewind = rememberChatPageForkRewind(
        key, chrome, renderStyle, session, readOnly, historyReadOnly, pageSession.managerOffline,
        child == null && workflowAgent == null, canDirectSend, rewindSending, rewindQueued, snapshot.items, composer, flags,
        interactionController.notice, res, scope, sessions, snapshot.history, rewindEdit.branchView.viewingHistory, viewSnapshot.canonicalItemIds,
    )
    val pageSubagents = rememberChatPageSubagents(key, chrome, readOnly, session, openBackground)
    val compactBlocked = LocalMainChatBlocked.current
    val compactOffline = connection == ConnectionState.WaitingForNetwork ||
        pageSession.managerOffline ||
        pageRequests.machine?.online == false
    val compactRouted = pageRequests.tasks?.let { isRoutedToTask(it, key.sessionId) } == true
    val messageActions = rememberChatRowActionPreparation(
        key, repository, chrome, scope, renderStyle, session, pageProjection.projection, readOnly, canDirectSend,
        (!pageAwait.withdrawnTail && session?.isForegroundWorking == true) || messages.isNotEmpty(), pageReader.currentItems, messageMenuState,
        pageProjection.emptyGuards, snapshot.ended, snapshot.replaced,
        actions.onSendCommandUnit,
        compactResendController = compactResendController,
        blocked = compactBlocked,
        offline = compactOffline,
        routed = compactRouted,
        working = (!pageAwait.withdrawnTail && session?.isForegroundWorking == true) || pageAwait.live,
        outgoing = sending || messages.isNotEmpty() || interactionController.submittedDraft.value != null,
        conversationLauncher = saveables.conversationLauncher.value.takeUnless { persistModelPick },
        conversationModel = saveables.conversationModel.value.takeUnless { persistModelPick },
    )
    val lastUserId = remember(viewSnapshot.items) {
        val hidden = persona.core.domain.WithdrawnMessages.hiddenItemIds(viewSnapshot.items)
        viewSnapshot.items.lastOrNull { it.role == "user" && it.kind == "text" && it.id !in hidden }?.id
    }
    val continueText = stringResource(R.string.chat_screen_continue_message)
    val taskState = rememberChatPageTaskHost(
        key, chrome, pageRequests.tasks, pageRequests.taskKeys, pageRequests.taskTodos.value,
        pageRequests.taskAgentSessions.value, sessionList, machines, allRequests, taps,
        pageLines.assistantPresentation, session, scope, res, sender, actions.onNotice,
    )
    val pushedDetail = taskState.host?.let { host -> host.sheet.value?.takeIf { it.pushesOnWide(LocalLargeWindowInput.current) } }
    val modelActions = rememberChatPageModelActions(
        chrome, session, pageCloseout.switchSession != null, glass, renderStyle == ChatRenderStyle.Assistant,
        readOnly, canDirectSend, messageActions.turnFix, flags, interactionController.notice, res, scope, sessions,
    )
    val overlay = flags.stackOverlay.value
    val linkVisible = flags.linkVisible.value
    val statusSheet = flags.statusSheet.value
    val terminalHelp = flags.terminalHelp.value
    val taskPageVisible = flags.taskPageVisible.value
    val fullText = flags.fullText.value
    val pageCovered = chrome.covered || overlay || linkVisible || statusSheet || flags.activitySheet.value != null ||
        terminalHelp || taskPageVisible || fullText != null || pageHeaderFold.search.visible || pushedDetail != null
    val lifecycle = pageFolds.lifecycle.value
    val virtualReplies = remember(pageReader.markdownCache) { VirtualChatReplies() }
    val disclosureKeys = buildList {
        if (rewindEdit.branchView.tailDisclosure != null) add("branch-tail-disclosure")
        val edit = rewindEdit.inPlaceEdit
        edit.active?.takeIf { edit.hasDetachedOverlay(viewSnapshot.items) }?.let { add("in-place-edit-detached-${it.itemId}") }
    }
    val pageListKeys = rememberChatPageListKeys(
        chrome, snapshot, writtenAt, session, connection, chromeOverlay, pageRequests.requests, messages, statusSheet,
        overlay, terminalHelp, taskPageVisible, fullText, linkVisible, pageHeaderFold.chatList, pageHeaderFold.search,
        pageHeaderFold.foldsHeader, pageHeaderFold.headerFold, pageLines.lines, lifecycle, lastUserId,
        !agentChat, held.rows, tailRows + disclosureKeys,
        keptMessages, earlierEngines?.keys().orEmpty(),
    )
    val replacement = if (snapshot.replaced) sessionList.firstOrNull { candidate ->
        session != null && candidate.key != key && SessionRuntimeState.map(session, listOf(candidate), true).replaced
    } else null
    val pageLinks = rememberChatPageLinks(
        key, chrome, renderStyle, scope, snapshot, sessionList, machines, readOnly, session, canCompose,
        pageRequests.machine, pageRequests.tasks, pageRequests.taskTodos.value, pageRequests.taskAgentSessions.value,
        glass, taskState.host,
        conversationLauncher = saveables.conversationLauncher.value.takeUnless { persistModelPick },
    )
    val liveAnswerId = if (pageAwait.live && !waitingOnYou) pageProjection.projection.liveTurnId?.let { id ->
        pageProjection.projection.turns.firstOrNull { it.id == id }?.answer?.item?.id
    } else null
    val replyUsage = rememberReplyUsage(
        viewSnapshot.items, pageProjection.projection.lines,
        persona = renderStyle == ChatRenderStyle.Assistant, hideAnswerId = liveAnswerId, catalog = chrome.actions,
    )
    val starredChat = rememberStarredChat(key, renderStyle, session, personaName, viewSnapshot.canonicalItemIds)
    val followUpState = rememberFollowUpModeState(
        assistantManagement = chrome.assistantManagement,
        connection = connection,
        managerId = session?.manager ?: pageSources.managerChoice.value.shown,
    )
    val questionReadsActive = lifecycle == Lifecycle.State.RESUMED && !pageCovered && !readOnly && !rewindEdit.branchView.viewingHistory
    val onQuestionReadJump = rememberChatQuestionReadsEffect(
        key = key,
        synchronizer = inputs.questionReads,
        turns = pageProjection.projection.turns,
        lines = pageLines.lines,
        liveTurnId = pageProjection.projection.liveTurnId,
        live = pageAwait.live,
        streamingItemIds = viewSnapshot.streamingItemIds,
        liveAnswerId = liveAnswerId,
        canonicalItemIds = viewSnapshot.canonicalItemIds,
        list = pageReader.list,
        virtualReplies = virtualReplies,
        conversationActive = questionReadsActive,
        canObserveLayout = questionReadsActive && snapshot.verified && pageHeaderFold.chatList.restored &&
            !pageHeaderFold.chatList.programmaticScroll && !pageHeaderFold.search.pending && !pageHeaderFold.search.returning,
    )
    val ctx = ChatPageContext(
        privateView = remember(session?.machineId, session?.sessionId) {
            mutableStateOf<persona.core.contracts.api.OutboxView?>(null)
        },
        inputs = inputs, actions = actions, saveables = saveables, flags = flags, pageSources = pageSources, pageSession = pageSession,
        snapshot = snapshot, liveItems = liveItems, pageCloseout = pageCloseout, canSend = canDirectSend,
        canCompose = canCompose, stoppedAutoResume = stoppedAutoResume, stoppedResumeBridge = stoppedResumeBridge,
        canApprove = canApprove, canTerminal = canTerminal, connection = connection, controls = controls,
        chromeOverlay = chromeOverlay, requestFolds = requestFolds, pageTrays = pageTrays, pageRequests = pageRequests,
        decisionIds = decisionIds, decisionState = decisionState, decisionIndex = decisionIndex,
        showingDecision = showingDecision, heldActions = heldActions, held = held, keptMessages = keptMessages,
        backgroundOwner = backgroundOwner, openBackground = openBackground, openBackgroundList = openBackgroundList,
        feedback = feedback, deliveryActions = deliveryActions, sendFlight = sendFlight,
        interactionController = interactionController, pageTakeover = pageTakeover, pageHeaderFold = pageHeaderFold,
        activityInHeader = activityInHeader, pageAwait = pageAwait, waitingOnYou = waitingOnYou,
        rewindEdit = rewindEdit, pageProjection = pageProjection, childCards = childCards, pageLines = pageLines,
        earlierEngines = earlierEngines, asyncProjections = asyncProjections, pageContent = pageContent,
        glass = glass, agentChat = agentChat, compactAgentPhone = compactAgentPhone, compactGlassAgent = compactGlassAgent, errorLine = errorLine,
        status = status, assistantFooterStatus = assistantFooterStatus, personaName = personaName,
        readyLine = readyLine, pageRecap = pageRecap, pageReader = pageReader, imageLimits = imageLimits,
        pageFolds = pageFolds, currentSnapshotItems = currentSnapshotItems, currentViewItems = currentViewItems, currentLive = currentLive,
        currentOpenWork = currentOpenWork, currentProjectedFrom = currentProjectedFrom, computer = computer,
        computerLine = computerLine, persistModelPick = persistModelPick, messageMenu = messageMenuState,
        forkRewind = forkRewind, pageSubagents = pageSubagents, messageActions = messageActions,
        lastUserId = lastUserId, continueText = continueText, taskState = taskState, pushedDetail = pushedDetail,
        modelActions = modelActions, pageCovered = pageCovered, pageListKeys = pageListKeys, virtualReplies = virtualReplies,
        replacement = replacement, pageLinks = pageLinks, liveAnswerId = liveAnswerId,
        replyUsage = replyUsage, starredChat = starredChat, onQuestionReadJump = onQuestionReadJump,
        followUpState = followUpState,
    )
    actions.current = ctx
    flags.timelineFollow.value = actions.onFollowEnd
    val rowActions = messageActions.actions
    ChatPageContentEffects(
        pageHeaderFold.chatList, pageHeaderFold.openWork, pageProjection.liveWorkLines, flags.previousLiveWork,
        pageFolds.folding.value, pageProjection.projection, pageFolds.foldErrors.value.keys, actions.onExpand,
        messageMenuWrites(readOnly, session, canCompose), messageMenuState, actions.onQuoteTarget, actions.onQuoteWords,
        chrome.childSessionId, pageSubagents.subagentFolds, liveItems, pageFolds.markdownSplit,
        pageReader.markdownCache, rowActions.paths?.takeIf { rowActions.openPath != null }, pageFolds.markdownReadyFor,
    )
    ChatPageAuxiliarySheets(ctx)
    val unreadEntry = pageListKeys.unreadEntry
    val chatList = pageHeaderFold.chatList
    val selection = messageMenuState.selecting
    val picking = messageMenuState.forwardPick.selected != null
    val listKeys = remember(pageListKeys.listKeys, pageLines.lines, virtualReplies, selection, picking) {
        derivedStateOf { virtualReplies.expandKeys(pageListKeys.listKeys, pageLines.lines, selection, picking) }
    }.value
    val savedBlock = savedReplyBlock(chatList)
    val restoreLine = savedBlock?.let { block -> pageLines.lines.firstOrNull { it.contentKey == transcriptLineKey(block) } }
    val decodedBotmux = session?.isBotmux == true && rememberBotmuxMode() == BotmuxMode.Decode
    val restoreItem = restoreLine?.replyItem()?.takeIf {
        !(decodedBotmux && isBotmuxNothingToSend(it)) && !(messageActions.turnFix != null && restoreLine == pageLines.lines.firstOrNull())
    }
    val replyReady = restoreItem == null || virtualReplies.hasPlan(restoreLine?.contentKey.orEmpty(), restoreItem)
    val navigationKey: suspend (String) -> String = { lineKey ->
        val line = pageLines.lines.firstOrNull { it.contentKey == lineKey }
        val reply = line?.replyItem()
        if (reply != null && reply.isLongReply(inputs.textUpdates[reply.id]?.text) &&
            !(decodedBotmux && isBotmuxNothingToSend(reply)) && !(messageActions.turnFix != null && line == pageLines.lines.firstOrNull())) {
            virtualReplies.prepareNavigation(lineKey, reply.id)
        } else reply?.let { virtualReplies.firstKey(lineKey, it.id) } ?: lineKey
    }
    val hasWithheldState = remember(pageAwait.timeline, pageAwait.timelineVersion, viewSnapshot.items) {
        derivedStateOf {
            val _ = pageAwait.timelineVersion.intValue
            pageAwait.timeline.hasWithheld(viewSnapshot.items)
        }
    }
    ChatPageListEffects(
        key, repository, chatList, pageHeaderFold.search, pageLines.lines, listKeys,
        ready = !viewSnapshot.loading && (viewSnapshot.items.isEmpty() || pageLines.lines.isNotEmpty() ||
            viewSnapshot.items.none { !it.withdrawn } ||
            (renderStyle.compactToolSummary && flags.projectedFrom.value === viewSnapshot.items && pageLines.assistantPresentation.foreground.isEmpty())) &&
            (unreadEntry == null || pageFolds.markdownReadyFor.value == viewSnapshot.items) && replyReady,
        entry = unreadEntry,
        hasOlder = viewSnapshot.hasOlder, loadingOlder = viewSnapshot.loadingOlder, loading = viewSnapshot.loading,
        onFreeze = actions.onFreezeTimeline, onFollow = actions.onFollowTimeline, feedback = feedback,
        notice = interactionController.notice, res = res, foldErrors = pageFolds.foldErrors.value.keys,
        decisionSource = chrome.decisionSource, offline = connection == ConnectionState.WaitingForNetwork,
        jumpItem = pageLines.jumpItem, headerFold = pageHeaderFold.headerFold,
        foldsHeader = pageHeaderFold.foldsHeader, reduceMotion = pageHeaderFold.reduceMotion,
        headerBusy = pageCovered || chromeOverlay, list = pageReader.list,
        seenBlocked = session?.unlisted == true || chrome.covered || pageHeaderFold.search.visible || pageHeaderFold.search.pending ||
            pageHeaderFold.search.returning || !pageHeaderFold.chatList.restored ||
            pageHeaderFold.chatList.programmaticScroll || overlay || chromeOverlay || fullText != null ||
            linkVisible || statusSheet || terminalHelp || taskPageVisible || pushedDetail != null ||
            lifecycle != Lifecycle.State.RESUMED || !snapshot.verified,
        currentLinesByKey = pageReader.currentLinesByKey, reportedSeen = pageReader.reportedSeen, canonicalItemIds = viewSnapshot.canonicalItemIds,
        navigationKey = navigationKey,
        hasWithheld = hasWithheldState,
        onRevealWithheld = actions.onRevealWithheldTimeline,
        onJumpToRow = onQuestionReadJump,
        onExpandFold = actions.onExpand,
        projectedSnapshot = pageProjection.projectedSnapshot,
        projectedCurrent = flags.projectedFrom.value === viewSnapshot.items,
        viewingHistory = rewindEdit.branchView.viewingHistory,
        engineWindows = windows,
    )
    ChatPageBodyHost(ctx)
}

@NonRestartableComposable
@Composable
private fun ChatPageAuxiliarySheets(ctx: ChatPageContext) {
    val taskHost = ctx.taskHost
    val actions = ctx.actions
    AssistantTrayDetailSheets(ctx.pageTrays, taskHost)
    AssistantTraySendDialog(ctx)
    if (ctx.pushedDetail == null) taskHost?.let { AssistantTaskSheets(it) }
    ChatRouteAttachmentDialog(ctx.interactionController.routeAttachmentPrompt, taskHost, ctx.res)
    if (ctx.taskState.backgroundOpen.value) CompositionLocalProvider(LocalAssistantTaskHost provides taskHost) {
        AssistantBackgroundRecords(
            ctx.pageLines.assistantPresentation.background, ctx.key, ctx.pageReader.loader,
            onToggle = actions.onToggle, onFold = actions.onExpand,
            folding = ctx.pageFolds.folding.value, foldErrors = ctx.pageFolds.foldErrors.value,
            hideTaskPrompts = ctx.pageTrays.foldsBackground,
            onFullText = actions.onReadOwnFullText,
            onDismiss = { ctx.taskState.backgroundOpen.value = false },
        )
    }
}

@Stable
private class ChatPageFooterMeasureScope(
    val windowHeightPx: Int,
    val trayFooterBudget: AssistantTrayFooterBudget,
    val pageHeight: () -> Dp,
    val trayMaxForChrome: (Dp) -> Dp,
    val trayMax: () -> Dp,
    val ruleLine: (@Composable (Interaction) -> Unit)?,
)

@NonRestartableComposable
@Composable
private fun ChatPageBodyHost(ctx: ChatPageContext) {
    val inputs = ctx.inputs
    val actions = ctx.actions
    val chrome = inputs.chrome
    val pageLinks = ctx.pageLinks
    val pageSubagents = ctx.pageSubagents
    val handoffTasks = (chrome.handoffTasks ?: chrome.tasks).takeIf { chrome.collaborationRolesEnabled }
    val canRunHandoff = !ctx.readOnly && !ctx.rewindEdit.branchView.viewingHistory
    val handoffHost = remember(handoffTasks, inputs.repository, chrome.assistantManagement, ctx.key, chrome.handoffManager, canRunHandoff) {
        handoffTasks?.let {
            CompactHandoffHost(it, inputs.repository, chrome.assistantManagement, ctx.key, chrome.handoffManager, canAct = canRunHandoff)
        }
    }
    val rewindEdit = ctx.rewindEdit
    val jumpToCall = remember(pageLinks.callJumps) { pageLinks.callJumps::jump }
    val shell = rememberConversationShell()
    val replyAnswers = rememberReplyAnswers(ctx.viewSnapshot.items, ctx.liveAnswerId)
    val replyTranslation = rememberReplyTranslationHost(
        transport = chrome.translation,
        preferredTarget = chrome.translationTarget,
        defaultMode = chrome.replyTranslationMode,
        onModeChanged = chrome.onReplyTranslationModeChange,
    )
    val codeTerminal = rememberCodeTerminalController(
        assistant = ctx.inputs.renderStyle == ChatRenderStyle.Assistant || ctx.session?.assistant == true,
        chatMachineId = ctx.key.machineId,
        sessionCwd = ctx.session?.cwd,
        machines = ctx.pageSources.machines.value,
        panes = chrome.terminalPanes,
        onOpenHomeTerminal = chrome.onOpenHomeTerminal,
        historyReadOnly = ctx.historyOnly,
    )
    val allRequests = ctx.pageSources.allRequests.value
    val taps = ctx.pageRequests.taps.value
    val awaitingApprovalSteps = remember(allRequests, taps, ctx.projection.lines, ctx.key) {
        persona.core.domain.lines.awaitingApprovalStepIds(taps.shown(allRequests), ctx.projection.lines, ctx.key)
    }
    CompositionLocalProvider(
        LocalCodeTerminal provides codeTerminal,
        LocalChatMarkdownCache provides ctx.pageReader.markdownCache,
        LocalChatRowActions provides ctx.messageActions.actions,
        LocalContentColor provides PersonaTheme.palette.ink,
        LocalChatPorts provides pageLinks.chatPorts,
        persona.core.designsystem.LocalAssistantCards provides pageLinks.cardsHost,
        LocalChatSubagents provides pageSubagents.subagentLinks,
        LocalCompactHandoffHost provides handoffHost,
        LocalSubagentFolds provides pageSubagents.subagentFolds,
        LocalChatWorkflows provides pageSubagents.workflowCards,
        LocalChatTaskIndex provides ctx.projection.tasks,
        // Resolve pending permission cards once per session from taps.shown(allRequests) (not homeKey-filtered
        // pageRequests.requests) so task-dispatched child sessions and folded side sessions still surface waiting
        // approval steps while preserving optimistic tap dismissal (#27830, #27844).
        LocalChatAwaitingApprovalSteps provides awaitingApprovalSteps,
        // Pair running foreground subagent calls with the tool results in the displayed snapshot;
        // ChatContent reads this local for the working-count label and its announcement.
        LocalChatAnsweredCalls provides chatAnsweredCalls(ctx.viewSnapshot.items),
        LocalChatJumpToCall provides jumpToCall,
        LocalToolNames provides pageLinks.toolNames,
        LocalReplyUsage provides ctx.replyUsage,
        LocalReplyModels provides ctx.pageLines.replyModels,
        LocalReplyAnswers provides replyAnswers,
        LocalReplyTranslation provides replyTranslation,
        LocalConversationShell provides shell,
        LocalMessageReactions provides rememberChatReactions(
            chrome.reactions?.takeIf { ctx.inputs.renderStyle == ChatRenderStyle.Assistant || ctx.session?.assistant == true },
            ctx.key, ctx.snapshot.history, ctx.session?.manager, ctx.pageSources.managerChoice.value,
            ctx.canCompose && !ctx.readOnly && !rewindEdit.branchView.viewingHistory, shell, actions.onNotice,
        ),
        LocalLiveAnswerId provides ctx.liveAnswerId,
        LocalChatChildren provides ctx.childCards,
        LocalCanonicalItemIds provides ctx.viewSnapshot.canonicalItemIds,
        LocalStarredChatContext provides ctx.starredChat,
        LocalChatSendFlight provides ctx.sendFlight,
        LocalInPlaceEdit provides rewindEdit.inPlaceEdit,
        LocalBranchHistory provides rewindEdit.branchHistory,
        LocalBranchView provides rewindEdit.branchView,
        LocalSubagentHarness provides ctx.session?.let { subagentHarness(it, ctx.res) },
        LocalCollaborationRoles provides rememberCollaborationRoles(chrome.assistantManagement, chrome.collaborationRolesEnabled),
    ) {
        val list = ctx.pageReader.list
        val isListScrolling = remember(list) { { list.isScrollInProgress } }
        TrackGlassScroll(isListScrolling)
        ChatLinkHost(
            Modifier.fillMaxSize().background(PersonaTheme.palette.background)
                .then(if (inputs.embedded) Modifier else Modifier.imePadding())
                .then(if (chrome.covered) Modifier.clearAndSetSemantics {} else Modifier),
            preloadUrls = ctx.asyncProjections.preloadUrls.value,
            onContext = actions.onLinkContext,
            onEdit = actions.onLinkEdit,
            onVisibilityChanged = actions.onLinkVisibilityChanged,
            manager = pageLinks.linkManager,
            scrolling = isListScrolling,
        ) { linkInset ->
            ChatPageLinkBody(ctx, linkInset)
            ChatPageOverlaysHost(ctx)
            ctx.pageTakeover?.let { CodexTakeoverDialogs(it) }
        }
    }
}

@NonRestartableComposable
@Composable
private fun ChatPageLinkBody(ctx: ChatPageContext, linkInset: Dp) {
    val inputs = ctx.inputs
    val chrome = inputs.chrome
    val flags = ctx.flags
    val session = ctx.session
    val windowHeightPx = LocalWindowInfo.current.containerSize.height
    val pageDensity = LocalDensity.current
    val footerChrome = LocalChromeInsets.current
    val navigationInsets = WindowInsets.navigationBars
    val imeInsets = WindowInsets.ime
    val trayFooterBudget = remember { AssistantTrayFooterBudget() }
    val pageHeight: () -> Dp = {
        with(pageDensity) {
            val measured = flags.pageHeightPx.intValue
            (if (measured >= 0) measured else windowHeightPx).toDp()
        }
    }
    val trayMaxForChrome: (Dp) -> Dp = { trayChromeHeight ->
        with(pageDensity) {
            val measuredPagePx = flags.pageHeightPx.intValue
            val page = (if (trayFooterBudget.pageHeightPx >= 0) trayFooterBudget.pageHeightPx
            else if (measuredPagePx >= 0) measuredPagePx
            else windowHeightPx).toDp()
            val header = footerChrome.top + flags.topBarHeight.intValue.toDp()
            val bottomInset = if (footerChrome.handlesNavigationBar) footerChrome.bottom
            else (navigationInsets.getBottom(pageDensity) - imeInsets.getBottom(pageDensity)).coerceAtLeast(0).toDp()
            val keyboardOpen = imeInsets.getBottom(pageDensity) > 0
            val hasPending = trayFooterBudget.pendingSlots > 0
            val floor = if (keyboardOpen && !hasPending) Tokens.Space.flush else Tokens.Space.xl
            val pendingReserve = Tokens.MinTouch.android * trayFooterBudget.pendingSlots
            assistantTrayMaxHeight(
                page = page,
                header = header,
                occupied = trayFooterBudget.fixedHeightPx.toDp() + pendingReserve + trayChromeHeight,
                bottomInset = bottomInset,
                floor = floor,
            )
        }
    }
    val trayMax: () -> Dp = { trayMaxForChrome(Tokens.Space.flush) }
    val tasks = ctx.pageRequests.tasks
    val ruleLine: (@Composable (Interaction) -> Unit)? = if (tasks == null) null else { card ->
        RuleSuggestionLine(
            "card:${card.id}", card.suggestion, tasks,
            { ctx.interactionController.notice.value = operationFeedback(it).text.resolve(ctx.res) },
            card.manager, enabled = ctx.canApprove,
        )
    }
    val footerMeasure = ChatPageFooterMeasureScope(
        windowHeightPx = windowHeightPx,
        trayFooterBudget = trayFooterBudget,
        pageHeight = pageHeight,
        trayMaxForChrome = trayMaxForChrome,
        trayMax = trayMax,
        ruleLine = ruleLine,
    )
    Box(
        Modifier.fillMaxSize().padding(bottom = linkInset).onSizeChanged { flags.pageHeightPx.intValue = it.height }
            .then(if (ctx.pushedDetail != null) Modifier.clearAndSetSemantics {} else Modifier),
    ) {
        val onOpenSibling = chrome.onOpenSession
        val sessionList = ctx.pageSources.sessionList.value
        val siblingSessions = if (inputs.showTopBar && inputs.renderStyle != ChatRenderStyle.Assistant && onOpenSibling != null) {
            remember(session, sessionList) { spaceTabs(session, sessionList) }
        } else emptyList()
        val openBackgroundList = ctx.openBackgroundList
        val backgroundOwner = ctx.backgroundOwner
        val activityPill: (@Composable () -> Unit)? =
            if (ctx.activityInHeader && openBackgroundList != null && backgroundOwner != null && ChatActivity.shown(backgroundOwner))
                ({ ChatActivityPill(backgroundOwner, openBackgroundList) }) else null
        val tabs = session != null && onOpenSibling != null && siblingSessions.size > 1
        val preferHerdrTabName = inputs.renderStyle != ChatRenderStyle.Assistant && chrome.preferHerdrTabName
        JPage(
            title = session?.displayTitle(preferHerdrTabName) ?: stringResource(R.string.chat_screen_untitled),
            scrollEdgeStyle = ScrollEdgeStyle.Gradient,
            topScrollEdgeStyle = if (tabs || activityPill != null) TabbedChatScrollEdgeStyle else ScrollEdgeStyle.Gradient,
            topBar = { ChatPageTopBar(ctx, linkInset, siblingSessions, activityPill, tabs, preferHerdrTabName) },
            bottomBar = { ChatPageBottomBar(ctx, footerMeasure, linkInset) },
        ) { pagePaddingValues ->
            val privateView = ctx.privateView.value
            if (BuildConfig.FOCUS_LAB && ctx.viewSnapshot.items.isEmpty() && !ctx.readOnly &&
                !ctx.rewindEdit.branchView.viewingHistory && privateView?.enabled == true &&
                privateView.session == session?.sessionId && privateView.rows.any { it.state == "consumed" && it.body != null }
            ) {
                PrivateTranscript(privateView, Modifier.fillMaxSize().padding(pagePaddingValues))
            } else {
                ChatPageReaderHost(ctx, pagePaddingValues)
            }
        }
        ChatSendFlightOverlay(ctx.sendFlight)
    }
}

@Composable
private fun ChatPagePendingCards(
    ctx: ChatPageContext,
    footerMeasure: ChatPageFooterMeasureScope,
    cards: List<Interaction>,
    keyboard: Boolean,
) {
    val flags = ctx.flags
    val cardHeight = rememberCardHeightStore()
    val density = LocalDensity.current
    val above = LocalChromeInsets.current.top
    val lone = cards.singleOrNull()
    val canResize = !keyboard && lone != null
    val windowHeightPx = footerMeasure.windowHeightPx
    val resizeRange by remember(canResize, density, above, windowHeightPx) {
        derivedStateOf {
            if (!canResize) null else with(density) {
                PendingStack.resizeRange(
                    footerMeasure.pageHeight(),
                    rest = (flags.footerHeight.intValue - flags.stackHeight.intValue).coerceAtLeast(0).toDp(),
                    header = above + flags.topBarHeight.intValue.toDp(), floor = Tokens.Space.xl,
                )
            }
        }
    }
    // Keep the same CardResize while the lone card, its range and store hold, so the grabber's pointer input is not
    // restarted mid-drag every time the stack's measured height changes.
    val resize = remember(canResize, lone?.id, resizeRange, cardHeight, density) {
        if (canResize && lone != null && resizeRange != null) {
            CardResize(
                id = lone.id,
                height = { with(density) { flags.stackHeight.intValue.toDp() } },
                range = resizeRange!!,
                store = cardHeight,
            )
        } else null
    }
    val cap = if (cards.isEmpty()) Tokens.Space.flush else {
        val computedCap by remember(keyboard, density, above, windowHeightPx, resize, cardHeight) {
            derivedStateOf {
                val defaultCap = with(density) {
                    PendingStack.cap(
                        footerMeasure.pageHeight(), keyboard,
                        rest = (flags.footerHeight.intValue - flags.stackHeight.intValue).coerceAtLeast(0).toDp(),
                        header = above + flags.topBarHeight.intValue.toDp(), floor = Tokens.Space.xl,
                    )
                }
                if (resize != null && !ctx.requestFolds.isFolded(resize.id)) {
                    cardHeight.cap(defaultCap, resize.range, resize.id)
                } else defaultCap
            }
        }
        computedCap
    }
    val actions = ctx.actions
    val taps = ctx.pageRequests.taps.value
    val managerRoster = LocalManagerRoster.current
    val managerGroup = LocalManagerGroup.current
    Box(
        Modifier
            .then(if (cards.isNotEmpty()) Modifier.layoutId(PendingCardsFooterSlot) else Modifier)
            .onSizeChanged { flags.stackHeight.intValue = it.height },
    ) {
        InteractionPanel(
            cards, ctx.pageRequests.machine, cap, taps.busyId, taps.uncertain,
            actions.onAnswerInteraction,
            ctx.pageFolds.terminal, actions.onStackOverlay,
            linkVisible = flags.linkVisible.value,
            folds = ctx.requestFolds,
            blockedReason = if (ctx.canApprove) null else approvalBlockedReason(ctx.res, ctx.session),
            answerSession = ctx.session,
            terminalHelp = ctx.canTerminal,
            onDiscardLocal = actions.onDiscardInteraction,
            keyboard = keyboard,
            first = ctx.inputs.chrome.requestId,
            suggestion = footerMeasure.ruleLine,
            resize = resize,
            commandInputErrors = ctx.interactionController.commandInputErrors,
            stopFor = { request -> cardStopAction(ctx, request, managerRoster, managerGroup) },
            stopping = ctx.controls.busy,
        )
    }
}

private fun cardStopAction(
    ctx: ChatPageContext,
    request: Interaction,
    managerRoster: ManagerRoster?,
    managerGroup: String?,
): (() -> Unit)? {
    if (ctx.inputs.chrome.actions == null) return null
    val target = cardStopSession(
        request = request,
        chatSession = ctx.session,
        sessionList = ctx.pageSources.sessionList.value,
        childSessions = ctx.childCards.byKey,
        sideSessions = ctx.childCards.sides,
        taskAgentSessions = ctx.pageRequests.taskAgentSessions.value,
        lookupSessions = ctx.inputs.chrome.lookupRows,
        chatKey = ctx.key,
        readOnly = ctx.readOnly,
        online = ctx.connection == null || ctx.connection == ConnectionState.Online,
        managerOffline = { candidate ->
            if (candidate.key == ctx.key) ctx.pageSession.managerOffline
            else managerOfflineNote(ctx.res, managerRoster, managerGroup, candidate.machineId, candidate.manager) != null
        },
    ) ?: return null
    return { ctx.controls.run(target, ChatAction.Interrupt) }
}

@NonRestartableComposable
@Composable
private fun ChatPageTopBar(
    ctx: ChatPageContext,
    linkInset: Dp,
    siblingSessions: List<Session>,
    activityPill: (@Composable () -> Unit)?,
    tabs: Boolean,
    preferHerdrTabName: Boolean,
) {
    val inputs = ctx.inputs
    val actions = ctx.actions
    val chrome = inputs.chrome
    val flags = ctx.flags
    val session = ctx.session
    val onOpenSibling = chrome.onOpenSession
    val pageFolds = ctx.pageFolds
    val pageHeaderFold = ctx.pageHeaderFold
    var swarmBoardFilter by remember(session?.key) { mutableStateOf<SwarmBoardFilter?>(null) }
    val swarmProbeTarget = remember(inputs.showTopBar, session?.key, session?.assistant, session?.manager, session?.agent, session?.sourceKind, session?.deleted) {
        if (inputs.showTopBar && session != null && shouldProbeSwarm(session)) swarmBoardTargetOf(session) else null
    }
    val swarmOnline = ctx.connection == null || ctx.connection == ConnectionState.Online
    val swarmWorking = session?.isForegroundWorking == true
    val swarmProbe by rememberSwarmProbe(
        target = swarmProbeTarget,
        api = chrome.swarmBoard,
        online = swarmOnline,
        working = swarmWorking,
        paused = swarmBoardFilter != null,
        refreshKey = session?.agentState,
    )
    val bot = rememberChatBot(session, chrome.bots.takeIf { inputs.showTopBar }, ctx.pageSources.sessionList.value,
        cards = ctx.pageRequests.requests)
    Column(Modifier.onSizeChanged { flags.topBarHeight.intValue = it.height }) {
        val header: @Composable () -> Unit = {
            Column {
                val onFork = ctx.forkRewind.onFork
                if (inputs.showTopBar) ChatHeader(
                    session, ctx.pageRequests.machine, ctx.pageSources.sessionList.value, ctx.controls, ctx.connection,
                    ctx.readOnly, inputs.onBack, chrome.onOpenSession, chrome.onConnectionDetails,
                    onOverlay = actions.onHeaderOverlay,
                    onFiles = chrome.onFiles, onGit = chrome.onGit, gitLabel = chrome.gitLabel,
                    statusState = ctx.status, onDetails = actions.onStatusDetails,
                    onBackgroundTasks = ctx.openBackgroundList,
                    onOpenTodo = chrome.onOpenTodo, agentShares = chrome.agentShares, worktrees = chrome.worktrees,
                    onSearch = actions.onSearchOpen,
                    onTerminal = pageFolds.agentTerminal,
                    onTerminalHelp = if (pageFolds.hasTerminal && pageFolds.terminal == null) ({ flags.terminalHelp.value = true }) else null,
                    onResumeInTerminal = pageFolds.resumeInTerminal,
                    turnStart = ctx.pageProjection.runningSince,
                    sides = ctx.childCards.sides, sideRollup = ctx.childCards.sideRollup, onOpenSide = chrome.onOpenSide,
                    onForkSession = if (onFork != null && session?.canFork == true) ({ onFork("") }) else null,
                    forking = flags.forking.value,
                    takeover = ctx.pageTakeover,
                    menuOpen = flags.headerMenuOpen,
                    preferHerdrTabName = preferHerdrTabName,
                    machines = ctx.pageSources.machines.value,
                    childRows = ctx.childCards.list,
                    onOpenSubagent = chrome.onOpenSubagent ?: chrome.onOpenSession,
                    onOpenBackgroundDestination = ctx.openBackground,
                    onStopLoop = if (ctx.readOnly || !ctx.canSend) null else ({ ctx.send(ChatActivity.STOP_LOOP) }),
                    overviewActions = chrome.actions,
                    overviewConnection = chrome.connection,
                    openSubagentsRequested = ctx.saveables.openSubagentsPending.value,
                    onOpenSubagentsHandled = actions.onOpenSubagentsHandled,
                    onOverviewVisible = actions.onOverviewVisible,
                    assistantManagement = chrome.assistantManagement,
                    reviewApi = chrome.review,
                    pendingInteractions = ctx.pageRequests.requests,
                    withdrawnTail = ctx.pageAwait.withdrawnTail,
                    onInspectContext = { openContextInspector(ctx) },
                    swarmProbe = swarmProbe,
                    swarmBoardOpen = swarmBoardFilter != null,
                    onOpenSwarmBoard = if (chrome.swarmBoard != null && session != null) ({ filter -> swarmBoardFilter = filter }) else null,
                    bot = bot, bots = chrome.bots,
                )
                if (bot != null) BotMainChatNotice(session?.botName.orEmpty(), bot) { chrome.bots?.onOpen?.invoke(it) }
                if (tabs && session != null && onOpenSibling != null) {
                    ChatSiblingTabs(session, siblingSessions, onOpenSibling, trailing = activityPill)
                } else activityPill?.let { ChatActivityRow(it) }
                if (inputs.showTopBar && inputs.renderStyle != ChatRenderStyle.Assistant) ChatPortChips(session?.ports)
                if (inputs.showTopBar) ChatGoalBar(session?.goal)
            }
        }
        val activeSwarmFilter = swarmBoardFilter
        val activeSwarmApi = chrome.swarmBoard
        if (activeSwarmFilter != null && activeSwarmApi != null && session != null) {
            val openTarget = remember(session.key, session.assistant, session.manager) { swarmBoardTargetOf(session) }
            LiveSwarmBoardSheet(
                target = openTarget,
                api = activeSwarmApi,
                initialFilter = activeSwarmFilter,
                fallbackMachineId = session.machineId,
                currentSessionKey = session.key,
                onOpenWorkerSession = chrome.onOpenSubagent ?: chrome.onOpenSession,
                onDismiss = { swarmBoardFilter = null },
            )
        }
        val headerFold = pageHeaderFold.headerFold
        if (pageHeaderFold.foldsHeader) JFoldingHeader(
            { headerFold.fold }, onRange = { headerFold.range = it }, onTouch = headerFold::touched,
            full = header, compact = {
                ChatSlimHeader(
                    session, ctx.status, ctx.connection, inputs.onBack,
                    onMore = if (ctx.compactAgentPhone) ({ flags.headerMenuOpen.value = true }) else null,
                    preferHerdrTabName = preferHerdrTabName,
                    withdrawnTail = ctx.pageAwait.withdrawnTail,
                    onOpen = headerFold::open,
                )
            },
        )
        else header()
        AutoClassifierBannerHost(
            session = session,
            items = ctx.viewSnapshot.items,
            controls = ctx.controls,
            connection = ctx.connection,
            readOnly = ctx.readOnly,
        )
        ChatTasks(
            ctx.projection.tasks, ctx.lines, ctx.chatList,
            onFreeze = actions.onFreezeTimeline,
            onVisibilityChanged = actions.onTaskVisibilityChanged,
            onExpandFold = actions.onExpand, foldErrors = pageFolds.foldErrors.value,
            showBar = linkInset.value <= 0f && !ctx.agentChat,
            callJumps = ctx.pageLinks.callJumps,
        )
    }
}

@NonRestartableComposable
@Composable
private fun ChatPageBottomBar(
    ctx: ChatPageContext,
    footerMeasure: ChatPageFooterMeasureScope,
    linkInset: Dp,
) {
    val inputs = ctx.inputs
    val actions = ctx.actions
    val chrome = inputs.chrome
    val flags = ctx.flags
    val session = ctx.session
    val renderStyle = inputs.renderStyle
    if (ctx.messageMenu.forwardPick.selected != null) {
        val context = LocalContext.current
        val resources = LocalResources.current
        val personaName = LocalPersonaName.current
        val canForward = LocalChatForwarding.current != null
        ForwardPickFooter(
            pick = ctx.messageMenu.forwardPick,
            timeline = ctx.viewSnapshot.items,
            modifier = Modifier.onSizeChanged { flags.footerHeight.intValue = it.height },
            textUpdates = inputs.textUpdates,
            canonicalIds = ctx.viewSnapshot.canonicalItemIds,
            canForward = canForward,
            onCopy = { targets ->
                ctx.scope.launch {
                    try {
                        val messages = resolveExportMessages(
                            targets = targets,
                            key = ctx.key,
                            session = session,
                            machine = ctx.pageRequests.machine,
                            style = renderStyle,
                            repository = inputs.repository,
                            resources = resources,
                            personaName = personaName,
                            timeline = ctx.viewSnapshot.items,
                        )
                        val text = ExportText.copy(messages, resources)
                        if (copyExportTextToClipboard(context, text)) {
                            ctx.messageMenu.forwardPick.end()
                            val notice = if (messages.size == 1) resources.getString(R.string.chat_export_copied_one)
                            else resources.getString(R.string.chat_export_copied_other, messages.size)
                            if (ctx.feedback?.notice(notice, FeedbackStyle.Success) != true) actions.onNotice(notice)
                        } else {
                            val err = resources.getString(R.string.chat_export_copy_failed)
                            if (ctx.feedback?.notice(err, FeedbackStyle.Error) != true) actions.onNotice(err)
                        }
                    } catch (cancelled: CancellationException) {
                        throw cancelled
                    } catch (_: Exception) {
                        val err = resources.getString(R.string.chat_export_copy_failed)
                        if (ctx.feedback?.notice(err, FeedbackStyle.Error) != true) actions.onNotice(err)
                    }
                }
            },
            onExportImage = { ctx.messageMenu.forwardPick.openExport() },
        )
        return
    }
    val historyBanner = ctx.rewindEdit.branchView.banner
    if (ctx.rewindEdit.branchView.composerReadOnly && historyBanner != null) {
        HistoryReadOnlyComposerBar(
            historyBanner, ctx.rewindEdit.branchHistory::returnToCurrent,
            Modifier.onSizeChanged { flags.footerHeight.intValue = it.height },
        )
        return
    }
    ChatFooterColumn(
        footerMeasure.trayFooterBudget,
        Modifier.onSizeChanged { flags.footerHeight.intValue = it.height },
    ) {
        if (renderStyle != ChatRenderStyle.Assistant) ChatSessionStatusLine(
            ctx.status, session, ctx.snapshot.turnDurationSeconds,
            ctx.projection.turns.lastOrNull()?.toolCount ?: 0,
            onDetails = actions.onStatusDetails,
            terminal = ctx.pageFolds.terminal,
            draftSaveError = inputs.statusBindings.draftSaveError,
            activityInHeader = ctx.activityInHeader,
        )
        ChatRunningSpeedRow(
            key = ctx.key,
            session = session,
            renderStyle = renderStyle,
            historyOnly = ctx.historyOnly,
            readOnly = ctx.readOnly,
            agentChat = ctx.agentChat,
            machineOnline = ctx.pageRequests.machine?.online,
            streaming = ctx.snapshot.streamingItemIds.isNotEmpty(),
            connectionState = ctx.connection,
            hubConnection = chrome.connection,
            lastUserId = ctx.lastUserId,
            items = ctx.viewSnapshot.items,
            recordedTurnDurations = ctx.viewSnapshot.recordedTurnDurations,
            turnDurationSeconds = ctx.viewSnapshot.turnDurationSeconds,
            withdrawnTail = ctx.pageAwait.withdrawnTail,
        )
        val interactionFeedback = ctx.pageRequests.interactionFeedback.value
        AnimatedVisibility(interactionFeedback != null, exit = fadeOut()) {
            JNotice(interactionFeedback.orEmpty(), Modifier.padding(horizontal = Tokens.Space.m))
        }
        if (ctx.agentChat) ctx.computerPill?.invoke(Modifier.padding(horizontal = Tokens.Space.m))
        val openRequest = chrome.onOpenRequest
        val ime = WindowInsets.ime
        val imeDensity = LocalDensity.current
        val keyboard by remember(ime, imeDensity) { derivedStateOf { ime.getBottom(imeDensity) > 0 } }
        val requests = ctx.pageRequests.requests
        if (showsNextWaiting(
                ctx.pageRequests.offerNext.value, requests.size, ctx.readOnly,
                canOpen = openRequest != null, keyboard = keyboard,
            )) {
            nextWaiting(chrome.waiting, ctx.key)?.let { next ->
                NextWaitingRow(next, {
                    ctx.pageRequests.offerNext.value = false
                    openRequest?.invoke(next.request.session, next.request.requestId)
                })
            }
        }
        if (!ctx.readOnly && !ctx.pageRequests.assistantChat) {
            ChatPagePendingCards(ctx, footerMeasure, requests, keyboard)
        }
        if (ctx.agentChat && !ctx.readOnly) {
            DelegatedCard(
                ctx.key, inputs.interactions, ctx.canSend,
                Modifier.padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.xs),
            )
        }
        val notice = ctx.interactionController.notice.value
        val composerError = ctx.snapshot.error.takeIf { ctx.errorLine == null && !ctx.snapshot.showsItemsErrorBanner() }
        (if (ctx.feedback == null) notice ?: composerError else composerError)?.let {
            Text(it, Modifier.padding(horizontal = Tokens.Space.m), style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink2)
        }
        val historyOnly = ctx.historyOnly
        val readOnly = ctx.readOnly
        if (!historyOnly && !readOnly) ChatStartFailure(
            session, chrome.actions, inputs.sender, inputs.sessions,
            (chrome.connection?.lastHello?.features ?: persona.core.designsystem.LocalHubFeatures.current).toSet(),
        )
        if (!historyOnly && !readOnly && session != null) UltracodeLostNote(session, ctx.controls, ctx.canSend)
        if (!historyOnly && !readOnly) ChatHostNote(
            session, ctx.saveables.hostRetried.value, canRetry = ctx.canSend,
            retryEnabled = !ctx.interactionController.sending.value && ctx.interactionController.submittedDraft.value == null,
            onRetry = { reason ->
                val before = ctx.saveables.hostRetried.value
                ctx.saveables.hostRetried.value = reason
                if (!ctx.send(ctx.continueText, onFailed = {
                        if (ctx.saveables.hostRetried.value == reason) ctx.saveables.hostRetried.value = null
                    })) {
                    ctx.saveables.hostRetried.value = before
                }
            },
        )
        if (!historyOnly && !readOnly && session != null) ModelFallbackCard(session, chrome.actions)
        val machine = ctx.pageRequests.machine
        val pageTakeover = ctx.pageTakeover
        if (historyOnly && ctx.pageSession.footer != null) ctx.pageSession.footer.invoke()
        else if (session?.isArchivedAgent == true) {
            ArchivedAgentFooterNotice(
                session = session,
                archives = chrome.archives,
                onRestoreDone = {
                    try { ctx.inputs.sessions.refresh() } catch (cancelled: CancellationException) { throw cancelled } catch (_: Exception) { }
                    try { ctx.pageSession.refreshDetail() } catch (cancelled: CancellationException) { throw cancelled } catch (_: Exception) { }
                    chrome.onArchivedRestored?.invoke(session.key)
                },
                onNotice = { message, style ->
                    if (ctx.feedback?.notice(message, style) != true) ctx.actions.onNotice(message)
                },
            )
        } else if (historyOnly) ctx.pageSession.footer?.invoke()
        else if (readOnly) Text(
            stringResource(R.string.chat_screen_subagent_read_only),
            Modifier.padding(Tokens.Space.m), style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink2,
        )
        else if (ctx.stoppedAutoResume) ChatPageActiveFooter(ctx, footerMeasure, linkInset, keyboard)
        else if (session?.isStoppedAgent == true && machine?.online != false) {
            if (session.canContinueCodex && pageTakeover != null) {
                ChatSourceNote(
                    session = session,
                    takeover = pageTakeover,
                    takeoverEnabled = (ctx.connection == null || ctx.connection == ConnectionState.Online) && machine?.online != false,
                )
            }
            val stoppedSession = ctx.pageCloseout.switchSession ?: session
            val stoppedOnline = (ctx.connection == null || ctx.connection == ConnectionState.Online) && !ctx.pageSession.managerOffline
            val permissionModeShown = currentConversationShell().composer.shown(ComposerFixedSlot.PermissionMode)
            val (canModel, canEffort) = AgentModelPanel.switches(stoppedSession)
            // A stopped Claude session always has a control when this is true: the permission/effort entry or the
            // model/effort pill. After the permission entry is hidden, omit the whole "next start" block only when
            // the model/effort pill cannot be shown either (#45619).
            val canConfigureStopped = !ctx.readOnly && stoppedSession.stoppedClaudeModes &&
                ((permissionModeShown && stoppedSession.canConfigureStoppedClaudeModes) || canModel || canEffort)
            ChatStoppedNote(
                ctx.pageFolds.agentTerminal,
                ctx.pageFolds.resumeInTerminal?.takeIf { terminalResume(session, machine) == TerminalResume.Available },
                modes = if (canConfigureStopped) ({
                    if (stoppedSession.canConfigureStoppedClaudeModes) {
                        HeaderModeButton(
                            stoppedSession,
                            ctx.controls,
                            stoppedOnline,
                            onOverlay = actions.onModeOverlay,
                        )
                    }
                    if (canModel || canEffort) {
                        AgentModelPill(
                            stoppedSession,
                            ctx.controls,
                            chrome.worktrees?.invoke(),
                            stoppedOnline,
                            ModelPillWidth.AgentComposer,
                            onSwitch = { switch ->
                                ctx.pageCloseout.drawnSwitch.value = switch
                                ctx.scope.launch {
                                    try { ctx.pageSession.refreshDetail() }
                                    catch (cancelled: CancellationException) { throw cancelled }
                                    catch (_: Exception) { }
                                }
                            },
                            onOverlay = actions.onPillOverlay,
                            switchObservation = ctx.pageSession.switchObservation,
                            onConfigure = chrome.onFixModel?.let { fix ->
                                { fix(persona.core.designsystem.ReadinessActionId.EditProvider, null, stoppedSession.manager) }
                            },
                        )
                    }
                }) else null,
            )
        } else if (!ctx.canCompose && session != null && session.canContinueCodex && pageTakeover != null) {
            ChatSourceNote(
                session = session,
                takeover = pageTakeover,
                takeoverEnabled = (ctx.connection == null || ctx.connection == ConnectionState.Online) && machine?.online != false,
            )
        } else {
            ChatPageActiveFooter(ctx, footerMeasure, linkInset, keyboard)
        }
    }
}

@Composable
internal fun ArchivedAgentFooterNotice(
    session: Session,
    archives: persona.core.contracts.api.AgentArchives?,
    onRestoreDone: suspend () -> Unit,
    onNotice: (String, persona.core.designsystem.FeedbackStyle) -> Unit,
    modifier: Modifier = Modifier,
) {
    val scope = rememberCoroutineScope()
    val res = LocalResources.current
    var restoring by remember(session.key) { mutableStateOf(false) }
    val origin = session.archiveSource.localizedArchiveLabel().text()
    val reason = session.archiveSource.archiveReason(session.readOnlyReason, isArchived = true)
    val body = if (reason != null) "$origin\n$reason" else origin
    val canRestore = archives != null && archives.supports(session.key) && !restoring
    JNotice(
        text = body,
        title = stringResource(persona.core.designsystem.R.string.designsystem_core_archived_badge),
        status = Status.Idle,
        icon = PersonaIcons.archive,
        actionLabel = if (archives != null && archives.supports(session.key)) {
            stringResource(persona.core.designsystem.R.string.designsystem_core_archive_restore)
        } else null,
        onAction = if (canRestore) {
            {
                restoring = true
                scope.launch {
                    try {
                        archives.restore(session.key)
                        onNotice(
                            res.getString(persona.core.designsystem.R.string.designsystem_core_archive_restored),
                            persona.core.designsystem.FeedbackStyle.Success,
                        )
                        onRestoreDone()
                    } catch (cancelled: CancellationException) {
                        throw cancelled
                    } catch (error: Exception) {
                        onNotice(
                            persona.core.designsystem.operationFeedback(error).text.resolve(res),
                            persona.core.designsystem.FeedbackStyle.Error,
                        )
                    } finally {
                        restoring = false
                    }
                }
            }
        } else null,
        modifier = modifier
            .fillMaxWidth()
            .navigationBarsPadding()
            .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.s)
            .testTag("archived-agent-notice"),
    )
}

@NonRestartableComposable
@Composable
private fun ChatPageActiveFooter(
    ctx: ChatPageContext,
    footerMeasure: ChatPageFooterMeasureScope,
    linkInset: Dp,
    keyboard: Boolean,
) {
    val inputs = ctx.inputs
    val actions = ctx.actions
    val chrome = inputs.chrome
    val flags = ctx.flags
    val saveables = ctx.saveables
    val session = ctx.session
    val composer = inputs.composer
    val renderStyle = inputs.renderStyle
    val assistantChat = ctx.pageRequests.assistantChat
    val pageTrays = ctx.pageTrays
    val assistantTrays = pageTrays.assistantTrays
    val decisionIds = ctx.decisionIds
    val decisionState = ctx.decisionState
    val showingDecision = ctx.showingDecision
    val decisionIndex = ctx.decisionIndex
    var linkContexts by saveables.linkContexts
    if (renderStyle != ChatRenderStyle.Assistant && SlashCommand.suggestions(composer.value.text, clear = true).isEmpty()) {
        ChatQueueStrip(
            session, chrome.actions, composer, actions.onNotice, { refreshQueueState(inputs.sessions, ctx.pageSession.refreshDetail) },
            imageLimits = ctx.imageLimits,
            onRestoreContexts = { restored -> linkContexts = restored.fold(linkContexts, ::withQuote) },
            assistantManagement = chrome.assistantManagement,
            readOnly = ctx.readOnly || ctx.rewindEdit.branchView.viewingHistory,
            online = (ctx.connection == null || ctx.connection == ConnectionState.Online) && !ctx.pageSession.managerOffline,
        )
    }
    if (!ctx.canCompose && session != null) ChatSourceNote(session)
    val showDecisions = {
        assistantTrays.expanded = null
        decisionState.show(decisionIds)
    }
    if (assistantChat) Box(
        Modifier
            .then(if (showingDecision) Modifier.layoutId(PendingCardsFooterSlot) else Modifier)
            .onSizeChanged { flags.stackHeight.intValue = it.height },
    ) {
        if (showingDecision && decisionIndex != null) {
            val card = ctx.pageRequests.decisions[decisionIndex]
            val request = card.request
            val raw = GroupKeys.rawKey(request.sessionKey)
            val sessionList = ctx.pageSources.sessionList.value
            val source = sessionList.firstOrNull { it.key == request.sessionKey } ?: ctx.pageRequests.taskAgentSessions.value[raw]
            val blocked = when {
                request.isTerminalOnly -> null
                card.task && source != null -> if (source.canAnswerInteraction(request)) null else approvalBlockedReason(ctx.res, source)
                ctx.canApprove -> null
                else -> approvalBlockedReason(ctx.res, session)
            }
            val ownSource = if (card.task) null else remember(request, ctx.snapshot.items) {
                val question = request.questions?.firstOrNull()?.question
                if (request.toolUseId.isNullOrBlank() && question.isNullOrBlank()) null
                else decisionSourceItem(ctx.snapshot.items, request.toolUseId, question)
            }
            val viewSource = if (card.task) chrome.onOpenDecisionSource?.let { open ->
                { open(request.sessionKey, request.toolUseId) }
            } else ownSource?.let { message ->
                {
                    decisionState.collapse(decisionIds)
                    MessageJumps.request(ctx.key.machineId, ctx.key.sessionId, message)
                }
            }
            val density = LocalDensity.current
            val above = LocalChromeInsets.current.top
            val windowHeightPx = footerMeasure.windowHeightPx
            val cap by remember(keyboard, density, above, windowHeightPx) {
                derivedStateOf {
                    with(density) {
                        PendingStack.cap(
                            footerMeasure.pageHeight(), keyboard,
                            rest = (flags.footerHeight.intValue - flags.stackHeight.intValue).coerceAtLeast(0).toDp(),
                            header = above + flags.topBarHeight.intValue.toDp(), floor = Tokens.Space.xl,
                        )
                    }
                }
            }
            val taps = ctx.pageRequests.taps.value
            val managerRoster = LocalManagerRoster.current
            val managerGroup = LocalManagerGroup.current
            ToDecidePanel(
                card, decisionIds, decisionIndex, decisionState, cap,
                ctx.pageSources.machines.value.firstOrNull { it.id == request.machineId },
                taps.busy || pageTrays.trayApproving.value,
                request.id in taps.uncertain, flags.linkVisible.value, blocked, viewSource,
                { ctx.interactionController.answer(request, it) },
                onOverlay = actions.onStackOverlay, suggestion = footerMeasure.ruleLine,
                onDiscardLocal = { ctx.interactionController.discard(request) },
                onStop = cardStopAction(ctx, request, managerRoster, managerGroup),
                stopping = ctx.controls.busy,
            )
        }
    }
    val plainMainChat = LocalNativeTemplateStore.current?.state?.collectAsStateWithLifecycle()?.value?.plainMainChat == true
    if (assistantChat && !plainMainChat) ctx.taskHost?.let { host ->
        val managerChoice = ctx.pageSources.managerChoice.value
        val owner = session?.manager ?: managerChoice.shown
        val allRequests = ctx.pageSources.allRequests.value
        val taps = ctx.pageRequests.taps.value
        val taskKeys = ctx.pageRequests.taskKeys
        val mainConversation by host.tasks.mainConversation.collectAsStateWithLifecycle()
        val isMainConversation = mainConversation != null && mainConversation == ctx.key.sessionId
        val passedUpFrom = ctx.pageRequests.passedUpFrom
        val trayRequests = remember(allRequests, taps, ctx.key, taskKeys, host.sessions, owner, managerChoice.defaultId, isMainConversation, passedUpFrom) {
            persona.core.domain.tasks.trayRequests(
                ctx.key, taps.shown(allRequests), host.sessions, taskKeys, owner, managerChoice.defaultId,
                includeSessionlessOwnerCards = isMainConversation, passedUpFrom = passedUpFrom,
            )
        }
        val inboxDrafts = pageTrays.inboxDrafts.value
        val trayInboxDrafts = remember(inboxDrafts, owner, managerChoice.defaultId) {
            inboxDrafts.filter { (it.manager ?: managerChoice.defaultId) == owner }
        }
        AssistantTrays(
            host, assistantTrays, trayRequests, trayInboxDrafts,
            passedUpFrom = passedUpFrom,
            maximumHeight = footerMeasure.trayMax,
            busy = pageTrays.trayApproving.value || pageTrays.traySending.value || taps.busy,
            enabled = ctx.canSend,
            onApprove = actions.onApproveTray,
            onReview = { interaction ->
                assistantTrays.expanded = null
                val raw = GroupKeys.rawKey(interaction.sessionKey)
                if (interaction.id in decisionIds) decisionState.show(decisionIds, interaction.id)
                else ctx.pageRequests.taskTodos.value.firstOrNull { todo -> todo.activeAgents.any { it.key == raw } }
                    ?.let { todo -> openTask(host, todo) } ?: run { host.sheet.value = TaskSheet.Agent(raw) }
            },
            onSend = actions.onSendTray,
            onPlan = { pageTrays.trayPlan.value = it },
            backgroundRecords = host.backgroundRecords.isNotEmpty(),
            onBackground = host.onOpenBackground,
            groupByOrigin = pageTrays.foldsBackground,
            modifier = Modifier.layoutId(AssistantTrayFooterSlot),
            maximumHeightForChrome = footerMeasure.trayMaxForChrome,
            under = ctx.computerPill?.let { pill -> { pill(Modifier) } },
            leading = { ToDecideEntry(decisionIds, decisionState, showingDecision, showDecisions) },
        )
        TaskRouteChip(host)
    }
    if (assistantChat && (ctx.taskHost == null || plainMainChat)) ToDecideEntry(decisionIds, decisionState, showingDecision, showDecisions)
    val claudeCommands = session?.canTypeClaudeCommands == true
    ChatDirectionClearBridge(
        session = ctx.key,
        api = chrome.assistantManagement,
        leaderConversations = chrome.leaderConversations,
        mainConversation = chrome.mainConversation,
        readOnly = ctx.readOnly || ctx.rewindEdit.branchView.viewingHistory || !ctx.canCompose,
        assistantChat = assistantChat,
        hubScope = chrome.hubScope,
        onReloadChat = { receipt ->
            val floor = receipt?.clearFloorSeq
            if (receipt != null && receipt.history.isNotEmpty() && floor != null && floor >= 0) {
                inputs.repository.applyDirectionClear(ctx.key, receipt.history, floor)
            } else {
                inputs.repository.retryLatest(ctx.key)
            }
            inputs.sessions.refresh()
        },
        onNotice = actions.onNotice,
    ) { directionClearController, ownsDirectionClearDialog ->
    if (renderStyle == ChatRenderStyle.Assistant && SlashCommand.mainSuggestions(
            composer.value.text,
            clear = ctx.canSend && LocalMainChatClear.current != null,
            permissions = SessionModes.offersPermissions(session),
            resources = ctx.res,
            directionClear = ctx.canSend && LocalDirectionChatClear.current?.offered == true,
        ).isEmpty()) {
        ChatQueueStrip(
            session, chrome.actions, composer, actions.onNotice, { refreshQueueState(inputs.sessions, ctx.pageSession.refreshDetail) },
            imageLimits = ctx.imageLimits,
            onRestoreContexts = { restored -> linkContexts = restored.fold(linkContexts, ::withQuote) },
            assistantManagement = chrome.assistantManagement,
            readOnly = ctx.readOnly || ctx.rewindEdit.branchView.viewingHistory,
            online = (ctx.connection == null || ctx.connection == ConnectionState.Online) && !ctx.pageSession.managerOffline,
        )
    }
    if (renderStyle == ChatRenderStyle.Assistant || session?.assistant == true) ChatDeliveryBanner(
        ctx.keptMessages, flags.undeliveredBusy.value, ctx.canSend,
        if (ctx.readOnly || chrome.actions == null) null else actions.onUndeliveredAction,
        Modifier.padding(horizontal = Tokens.Space.m),
    )
    if (inputs.embedded && assistantChat) LocalMainChatGuidance.current?.invoke()
    DirectionClearStatusBanner(directionClearController)
    if (ownsDirectionClearDialog) DirectionClearConfirmDialog(directionClearController)
    val offlineHint = if (ctx.agentChat) offlineAgentPlaceholder(session, ctx.pageRequests.machine, ctx.heldActions != null) else null
    var conversationLauncher by saveables.conversationLauncher
    var conversationModel by saveables.conversationModel
    val switchSession = ctx.pageCloseout.switchSession
    val onWorkflows = remember(ctx.openBackground) {
        ctx.openBackground?.let { open -> { open(BackgroundDestination.LatestWorkflow) } }
    }
    val composerWorking = !ctx.pageAwait.withdrawnTail && session?.isForegroundWorking == true && !(ctx.agentChat && ctx.pageRequests.machine?.online == false)
    val followUpOpts = ctx.followUpOptions()
    val followUpDeliveryMode = persona.core.domain.FollowUpDelivery.deliveryMode(session, followUpOpts)
    if (BuildConfig.FOCUS_LAB && session != null && session.agent == "codex" && session.agentSurface == "desktop" &&
        !ctx.readOnly && !ctx.rewindEdit.branchView.viewingHistory && chrome.actions != null
    ) {
        if (PrivateOutbox(session, chrome.actions, ctx.privateView, ctx.viewSnapshot.items.isEmpty())) return@ChatDirectionClearBridge
    }
    ChatStoppedResumeStatus(
        stoppedAutoResume = ctx.stoppedAutoResume,
        resuming = ctx.interactionController.resumingStopped.value,
        error = ctx.interactionController.stoppedResumeError.value,
    )
    val composerSession = switchSession ?: session
    val composerOnline = (ctx.connection == null || ctx.connection == ConnectionState.Online) && !ctx.pageSession.managerOffline
    val keepStoppedModesToolbar = ctx.stoppedAutoResume && composerSession?.stoppedClaudeModes == true
    LargeWindowComposer(
        ctx.key, composer, composerWorking,
        ctx.interactionController.sending.value || ctx.interactionController.submittedDraft.value != null,
        canClear = saveables.clearingPane.value == null && session?.canTypeClaudeCommands == true,
        service = inputs.composerService,
        uploadDestination = if (inputs.healthChat || session?.isHealth == true) "health" else null,
        upload = inputs.composerUpload,
        onSend = actions.onSendDefault, onCommand = actions.onSendText,
        onNotice = actions.onNotice,
        onWorkflows = onWorkflows,
        extraContent = linkContexts.isNotEmpty(),
        assistantChat = assistantChat,
        keepToolbar = flags.openModes.value || flags.openModelRoutePicker.value || flags.clearModelPick.value ||
            flags.pillOverlay.value || flags.openPermissions.value || flags.modeOverlay.value || keepStoppedModesToolbar,
        useShellSurface = ctx.compactGlassAgent, covered = ctx.pageCovered,
        enabled = ctx.canCompose, wrapPlaceholder = offlineHint != null,
        placeholder = when {
            !ctx.canCompose -> READ_ONLY.text()
            !ctx.agentChat -> LocalAssistantChatPlaceholder.current?.takeIf(String::isNotBlank)
                ?: stringResource(R.string.chat_placeholder_ask, persona.core.designsystem.LocalPersonaName.current)
            else -> offlineHint ?: agentPlaceholder(ctx.res, session)
        },
        leading = if (composerSession != null && SessionModes.showsInComposer(composerSession)) ({
            HeaderModeButton(
                composerSession, ctx.controls, composerOnline,
                openRequested = flags.openPermissions.value,
                onOpenHandled = { flags.openPermissions.value = false },
                onOverlay = actions.onModeOverlay,
            )
        }) else null,
        modeHint = null,
        hintChips = null,
        modelPill = if (switchSession == null) null else ({ width ->
            if (ctx.agentChat) AgentModelPill(
                switchSession, ctx.controls, chrome.worktrees?.invoke(), composerOnline, width,
                onSwitch = { switch ->
                    ctx.pageCloseout.drawnSwitch.value = switch
                    ctx.scope.launch {
                        try { ctx.pageSession.refreshDetail() }
                        catch (cancelled: CancellationException) { throw cancelled }
                        catch (_: Exception) { }
                    }
                },
                onOverlay = actions.onPillOverlay,
                switchObservation = ctx.pageSession.switchObservation,
                openRequested = flags.openModes.value, onOpenHandled = { flags.openModes.value = false },
                onConfigure = chrome.onFixModel?.let { fix ->
                    { fix(persona.core.designsystem.ReadinessActionId.EditProvider, null, switchSession.manager) }
                },
            )
            else PersonaModelPill(
                switchSession, ctx.key.machineId, chrome.assistantManagement, width,
                pagePick = conversationLauncher?.let { persona.core.contracts.ModelPick(it, conversationModel) },
                onPagePick = { pick -> conversationLauncher = pick?.launcher; conversationModel = pick?.model },
                onNotice = actions.onNotice,
                enabled = composerOnline, onOverlay = actions.onPillOverlay,
                onConfigure = chrome.onFixModel?.let { fix ->
                    { fix(persona.core.designsystem.ReadinessActionId.EditProvider, null, switchSession.manager) }
                },
                onEffort = { effort -> ctx.controls.run(switchSession, ChatAction.Modes(effort = effort)) },
                onServiceTier = { tier, done ->
                    ctx.controls.run(switchSession, ChatAction.Modes(serviceTier = tier)) { ok ->
                        done(ok)
                        if (ok) ctx.scope.launch {
                            try { ctx.pageSession.refreshDetail() }
                            catch (cancelled: CancellationException) { throw cancelled }
                            catch (_: Exception) { }
                        }
                    }
                },
                openRequested = flags.openModes.value || flags.openModelRoutePicker.value,
                onOpenHandled = { flags.openModes.value = false; flags.openModelRoutePicker.value = false },
                clearRequested = flags.clearModelPick.value,
                onClearHandled = { flags.clearModelPick.value = false },
                leaderConversations = chrome.leaderConversations,
                execution = chrome.execution,
                onSwitched = {
                    ctx.scope.launch {
                        try { inputs.sessions.refresh() }
                        catch (cancelled: CancellationException) { throw cancelled }
                        catch (_: Exception) { }
                    }
                },
            )
        }),
        accessory = {
            if (linkContexts.isEmpty()) ComposerSuggestion(session, composer, onSend = actions.onSendText)
            if (linkContexts.isNotEmpty()) ComposerContextCards(linkContexts, compact = linkInset.value > 0f) { removed ->
                linkContexts = linkContexts - removed.toSet()
            }
        },
        onOverlay = actions.onComposerOverlay,
        agentName = session?.agentLabel ?: "Claude",
        canInterrupt = session?.canInterrupt ?: true,
        mentions = ctx.pageLinks.mentions,
        onMention = { ref -> linkContexts = withMention(linkContexts, ref) },
        onMentionTask = { id -> ctx.pageRequests.tasks?.setRoute(ctx.key.sessionId, id) },
        onModel = if (claudeCommands && session.canChangeModes) ({ flags.openModes.value = true }) else null,
        willQueue = composerWorking && followUpDeliveryMode == persona.core.domain.FollowUpDeliveryMode.Queue,
        onPermissions = if (SessionModes.offersPermissions(session)) ({ flags.openPermissions.value = true }) else null,
        loop = claudeCommands,
        imageLimits = ctx.imageLimits,
    )
    }
}

@NonRestartableComposable
@Composable
private fun ChatPageReaderHost(ctx: ChatPageContext, pagePaddingValues: PaddingValues) {
    val inputs = ctx.inputs
    val actions = ctx.actions
    val chrome = inputs.chrome
    val flags = ctx.flags
    val viewSnapshot = ctx.viewSnapshot
    val pageReader = ctx.pageReader
    val pageContent = ctx.pageContent
    val pageHeaderFold = ctx.pageHeaderFold
    val pageListKeys = ctx.pageListKeys
    val pageFolds = ctx.pageFolds
    val readOnly = ctx.readOnly
    val canSendQueuedNow = canSendQueuedUndeliveredNow(
        session = ctx.session,
        withdrawnTail = ctx.pageAwait.withdrawnTail,
        agentChat = ctx.agentChat,
        machineOnline = ctx.pageRequests.machine?.online != false,
        online = (ctx.connection == null || ctx.connection == ConnectionState.Online) && !ctx.pageSession.managerOffline,
        readOnly = readOnly || ctx.rewindEdit.branchView.viewingHistory,
        canSend = ctx.canSend,
        controlsBusy = ctx.controls.busy,
    )
    ChatPageReaderContent(
        pagePaddingValues, ctx.pageCloseout.closeoutShown, ctx.pageCloseout.closeoutWork, ctx.key,
        ctx.chatList, ctx.search, ctx.lines, pageReader.list, pageListKeys.listKeys, ctx.virtualReplies,
        pageHeaderFold.foldsHeader, pageHeaderFold.headerScroll, pageContent.contentPlans, inputs.renderStyle,
        pageReader.planSheet, pageReader.sheetPlan, ctx.glass, ctx.agentChat,
        ctx.scope, ctx.timeline, ctx.pageAwait.timelineVersion, actions.onFreezeTimeline,
        pageReader.newestVisibleItem, pageReader.readThrough, viewSnapshot,
        deferCount = viewSnapshot.streamingItemIds.isNotEmpty(),
        placed = pageListKeys.placed, pendingDay = pageListKeys.pendingDay,
        undeliveredPlacement = pageListKeys.undeliveredPlacement,
        heldRows = ctx.held.rows, heldActions = ctx.heldActions.takeUnless { readOnly },
        undeliveredRows = ctx.keptMessages, undeliveredBusy = flags.undeliveredBusy.value,
        onUndeliveredAction = if (readOnly || chrome.actions == null) null else actions.onUndeliveredAction,
        composerDeliveries = ctx.pageRequests.composerDeliveries.value,
        deliveryActions = ctx.deliveryActions, readOnly = readOnly,
        onDeliveryAction = if (readOnly) null else actions.onDeliveryAction,
        sendReceipts = ctx.pageSources.sendReceipts, canSend = ctx.canSend, canCompose = ctx.canCompose,
        onStatusDetails = actions.onStatusDetails,
        terminal = pageFolds.terminal, composerService = inputs.composerService,
        composer = inputs.composer, repository = inputs.repository, feedback = ctx.feedback,
        onNotice = actions.onNotice,
        errorLine = ctx.errorLine, readyLine = ctx.readyLine,
        assistantStatus = ctx.assistantFooterStatus, projectedFrom = flags.projectedFrom.value,
        messages = ctx.messages, textUpdates = inputs.textUpdates,
        contentUserImages = pageContent.contentUserImages, contentHiddenImages = pageContent.contentHiddenImages,
        contentWorkGroups = pageContent.contentWorkGroups, contentLastSteps = pageContent.contentLastSteps,
        contentSourceLabels = pageContent.contentSourceLabels, waitingOnYou = ctx.waitingOnYou,
        foldsBackground = ctx.pageTrays.foldsBackground, onTerminal = pageFolds.agentTerminal,
        lastUserId = ctx.lastUserId, turnFix = ctx.messageActions.turnFix,
        fixModel = ctx.modelActions.fixModel, turnModelActions = ctx.modelActions.turnModelActions,
        openRecap = ctx.pageRecap.openRecap, taskHost = ctx.taskHost,
        folding = pageFolds.folding.value, foldErrors = pageFolds.foldErrors.value,
        onToggle = actions.onToggle, onExpand = actions.onExpand,
        onFullText = actions.onReadOwnFullText,
        loader = pageReader.loader, session = ctx.session,
        earlierEngines = ctx.earlierEngines, onReadEarlierText = actions.onReadFullText,
        machineName = ctx.pageSources.machines.value.firstOrNull { it.id == ctx.key.machineId }?.name,
        subagentCards = ctx.pageLines.subagentCards, messageMenu = ctx.messageMenu,
        turnLauncher = ctx.session?.launcher, hasPendingCards = ctx.pageRequests.requests.isNotEmpty(),
        supervisionActivities = ctx.pageLines.assistantPresentation.supervisionActivities,
        onJumpToRow = ctx.onQuestionReadJump,
        canSendQueuedNow = canSendQueuedNow,
    )
}

@NonRestartableComposable
@Composable
private fun ChatPageOverlaysHost(ctx: ChatPageContext) {
    val inputs = ctx.inputs
    val actions = ctx.actions
    val chrome = inputs.chrome
    val flags = ctx.flags
    val session = ctx.session
    val readOnly = ctx.readOnly
    val messages = ctx.messages
    val rewindEdit = ctx.rewindEdit
    ChatPageOverlays(
        ctx.pushedDetail, ctx.taskHost, ctx.search, ctx.asyncProjections.searchableItems.value,
        ctx.projection.turns.size, ctx.viewSnapshot.hasOlder, inputs.repository, ctx.key, ctx.snapshot.history,
        flags.terminalHelp, flags.activitySheet, session, readOnly, ctx.canSend, ctx.canCompose,
        actions.onSendCommandUnit, chrome.onOpenPath, flags.statusSheet, ctx.status, messages, ctx.deliveryActions,
        if (readOnly) null else actions.onDeliveryAction, ctx.replacement, chrome.onOpenSession, chrome.onConnectionDetails,
        ctx.pageFolds.terminal, ctx.snapshot.turnDurationSeconds,
        ctx.interactionController.notice.value ?: ctx.snapshot.error, ctx.pageSources.recovery, ctx.pageRequests.machine,
        inputs.statusBindings.draftSaveError, flags.fullText, ctx.pageReader.sheetPlan, ctx.pageReader.planSheet,
        inputs.renderStyle, inputs.composer, ctx.messageMenu, actions.onQuoteTarget,
        onContext = actions.onOverlayContext,
        onNotice = actions.onNotice,
        onFork = ctx.forkRewind.onFork, rewindMenu = ctx.forkRewind.rewindMenu,
        onDelete = actions.onOverlayDelete,
        onEditPending = if (readOnly) null else actions.onOverlayEditPending,
        ctx.messageActions.viewer, ctx.chatList,
        backgroundActions = chrome.actions, backgroundConnection = chrome.connection, backgroundFiles = chrome.files,
        imageLimits = ctx.imageLimits, canUploadPhotos = inputs.composerService != null,
        eligibilityOf = rewindEdit.eligibilityOf, onEditTarget = rewindEdit.onEditTarget,
        viewingHistory = rewindEdit.branchView.viewingHistory,
        contextInspector = flags.contextInspector,
        onInspectContext = { openContextInspector(ctx) },
        timeline = ctx.viewSnapshot.items,
        turns = ctx.projection.turns,
        textUpdates = inputs.textUpdates,
        canonicalIds = ctx.viewSnapshot.canonicalItemIds,
        lines = ctx.lines,
        covered = chrome.covered,
    )
}

private fun openContextInspector(ctx: ChatPageContext) {
    ctx.flags.contextInspector.value = ContextInspector.build(
        items = ctx.viewSnapshot.items,
        lines = ctx.lines,
        contextTokens = ctx.session?.contextTokens,
        contextWindow = ctx.session?.contextWindow,
        hasOlder = ctx.viewSnapshot.hasOlder,
        canonicalItemIds = ctx.viewSnapshot.canonicalItemIds,
    )
}

private object AssistantTrayFooterSlot
private object PendingCardsFooterSlot

private class AssistantTrayFooterBudget {
    var fixedHeightPx: Int = 0
    var pageHeightPx: Int = -1
    var pendingSlots: Int = 0
}

private fun chatFooterMeasurePolicy(budget: AssistantTrayFooterBudget) = MeasurePolicy { measurables, constraints ->
    val loose = constraints.copy(minWidth = 0, minHeight = 0)
    val placeables = arrayOfNulls<Placeable>(measurables.size)
    var trayIndex = -1
    val pendingIndices = ArrayList<Int>(2)
    var fixedHeight = 0
    // 1. Measure non-tray, non-pending children bottom-up first so the composer, route chip, and queue strip
    //    always claim their full natural height before expandable cards/trays take what remains.
    for (index in measurables.lastIndex downTo 0) {
        val measurable = measurables[index]
        when (measurable.layoutId) {
            AssistantTrayFooterSlot -> { trayIndex = index; continue }
            PendingCardsFooterSlot -> { pendingIndices.add(index); continue }
        }
        val childMaxHeight = if (constraints.hasBoundedHeight) {
            (constraints.maxHeight - fixedHeight).coerceAtLeast(0)
        } else {
            constraints.maxHeight
        }
        val placeable = measurable.measure(loose.copy(maxHeight = childMaxHeight))
        placeables[index] = placeable
        fixedHeight += placeable.height
    }
    budget.fixedHeightPx = fixedHeight
    budget.pageHeightPx = if (constraints.hasBoundedHeight) constraints.maxHeight else -1
    budget.pendingSlots = pendingIndices.size
    var usedHeight = fixedHeight
    // 2. Measure AssistantTrays next (reserving each active pending-card slot's minimum touch floor in trayMax)
    //    so an open tray takes its room before pending cards yield via PendingStack.cap.
    if (trayIndex >= 0) {
        val pendingReservePx = Tokens.MinTouch.android.roundToPx() * pendingIndices.size
        val trayMaxHeight = if (constraints.hasBoundedHeight) {
            (constraints.maxHeight - usedHeight - pendingReservePx).coerceAtLeast(0)
        } else {
            constraints.maxHeight
        }
        val placeable = measurables[trayIndex].measure(loose.copy(maxHeight = trayMaxHeight))
        placeables[trayIndex] = placeable
        usedHeight += placeable.height
    }
    // 3. Measure active pending-card slots last within whatever height remains.
    for (index in pendingIndices) {
        val childMaxHeight = if (constraints.hasBoundedHeight) {
            (constraints.maxHeight - usedHeight).coerceAtLeast(0)
        } else {
            constraints.maxHeight
        }
        val placeable = measurables[index].measure(loose.copy(maxHeight = childMaxHeight))
        placeables[index] = placeable
        usedHeight += placeable.height
    }
    val totalWidth = placeables.maxOfOrNull { it?.width ?: 0 } ?: 0
    val totalHeight = placeables.sumOf { it?.height ?: 0 }
    layout(constraints.constrainWidth(totalWidth), constraints.constrainHeight(totalHeight)) {
        var y = 0
        for (placeable in placeables) {
            if (placeable != null) {
                placeable.placeRelative(0, y)
                y += placeable.height
            }
        }
    }
}

/**
 * Inline vertical chat footer layout (matching [Column]'s zero extra RecomposeScope overhead during IME slides)
 * that measures the composer and fixed chrome before [AssistantTrays] and pending cards in a single pass.
 */
@Composable
private inline fun ChatFooterColumn(
    budget: AssistantTrayFooterBudget,
    modifier: Modifier = Modifier,
    content: @Composable () -> Unit,
) {
    val policy = remember(budget) { chatFooterMeasurePolicy(budget) }
    Layout(content = content, modifier = modifier, measurePolicy = policy)
}

@Composable
private fun AssistantTraySendDialog(ctx: ChatPageContext) {
    val draft = ctx.pageTrays.pendingTraySend.value ?: return
    val destination = draft.title.ifBlank { ctx.res.getString(R.string.chat_tasks_message_destination_fallback) }
    persona.feature.inbox.SendAsYouDialog(
        confirmation = persona.feature.inbox.SendConfirmation(destination = destination, text = draft.text.trim()),
        onSend = { ctx.confirmTraySend(draft) },
        onDismiss = { ctx.cancelTraySend() },
        enabled = ctx.canSend && ctx.pageTrays.traySending.value != true,
    )
}

@Composable
private fun AssistantTrayDetailSheets(
    pageTrays: ChatPageTrays,
    taskHost: AssistantTaskHost?,
) {
    var trayPlan by pageTrays.trayPlan
    trayPlan?.let { plan -> taskHost?.let { host ->
        JSheet(onDismiss = { trayPlan = null }, title = plan.tasks.firstOrNull()?.title, scrollable = true) {
            PlanCard(plan, host)
        }
    } }
}

@Composable
internal fun ChatJumpToLatest(
    timeline: ChatTimeline,
    timelineVersion: State<Int>,
    items: List<Item>,
    newestVisibleItem: State<Item?>,
    readThrough: Item?,
    deferCount: Boolean,
    agentChat: Boolean,
    onClick: () -> Unit,
) {
    // A changing visible row or timeline state only invalidates this button, never the chat page.
    val count by remember(timeline, timelineVersion, items, newestVisibleItem, readThrough, deferCount) {
        derivedStateOf {
            val _ = timelineVersion.value
            timeline.newMessageCount(items, newestVisibleItem.value, readThrough, defer = deferCount)
        }
    }
    if (agentChat) AgentChatJumpToLatest(count, onClick)
    else JumpToLatest(count, onClick, Modifier.sizeIn(minWidth = Tokens.MinTouch.android, minHeight = Tokens.MinTouch.android))
}

@Composable
internal fun AgentChatJumpToLatest(count: Int, onClick: () -> Unit) {
    val label = if (count > 0) pluralStringResource(DesignR.plurals.designsystem_jump_latest_new, count, count)
        else stringResource(DesignR.string.designsystem_jump_latest)
    Row(
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
    ) {
        if (count > 0) {
            Text("$count", Modifier.semantics { hideFromAccessibility() },
                style = PersonaTheme.type.micro.copy(fontWeight = FontWeight.Bold),
                color = PersonaTheme.palette.ink, maxLines = 1, overflow = TextOverflow.Ellipsis)
        }
        JHomeNavigationIconButton(PhIcons.ArrowDown, label, onClick)
    }
}

private val composerContextMaxHeight = 140.dp

/** The contexts the next message carries, over the composer (a chat's, and New chat's sessions picked with @); a longer list scrolls. */
@Composable
internal fun ComposerContextCards(contexts: List<ChatLinkContext>, compact: Boolean = false, onRemove: (List<ChatLinkContext>) -> Unit) {
    // Give the batch preview room at larger text sizes without hiding the input on short screens.
    val maxHeight = if (!compact && contexts.size > 1 && contexts.any { it.isForward }) {
        val scaled = composerContextMaxHeight * LocalDensity.current.fontScale.coerceIn(1f, 2f)
        scaled.coerceAtMost((androidx.compose.ui.platform.LocalConfiguration.current.screenHeightDp.dp / 3).coerceAtLeast(composerContextMaxHeight))
    } else composerContextMaxHeight
    Column(
        Modifier.heightIn(max = maxHeight).verticalScroll(rememberScrollState()),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
    ) {
        ForwardComposerCards(contexts, compact, onRemove = onRemove)
    }
}

/** The rows at the chat's newest end, under your unsent messages: a load error (Glass), then "Claude is getting ready…". */
internal const val ERROR_ROW = "load-error"
internal const val READY_ROW = "getting-ready"
/** The assistant send/processing status line rendered as the transcript's newest tail row. */
internal const val STATUS_ROW = "send-status"
/** The day over a first message not in the transcript yet (Glass, Persona's conversation). */
internal const val PENDING_DAY_ROW = "pending-day"

private suspend fun refreshQueueState(sessions: SessionsRepository, refreshDetail: suspend () -> Unit) {
    try { refreshDetail() }
    catch (cancelled: CancellationException) { throw cancelled }
    catch (_: Exception) { /* List refresh still runs below. */ }
    sessions.refresh()
}
