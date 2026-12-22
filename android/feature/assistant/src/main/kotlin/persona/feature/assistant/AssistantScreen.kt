package persona.feature.assistant

import persona.core.moduleapi.SecondaryAction
import persona.core.moduleapi.serves
import persona.feature.chat.ConversationHeaderAction as HeaderAction
import persona.feature.chat.ConversationHeaderPlacement
import persona.feature.chat.ConversationTopicsBadge
import persona.feature.chat.ConversationTopicsEntryButton
import persona.feature.chat.ConversationTopicsUiState
import persona.feature.chat.rememberConversationShell
import persona.feature.chat.toBadge
import androidx.activity.compose.BackHandler
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.LazyItemScope
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.lazy.grid.GridCells
import androidx.compose.foundation.lazy.grid.GridItemSpan
import androidx.compose.foundation.lazy.grid.LazyVerticalGrid
import androidx.compose.foundation.lazy.grid.items
import androidx.compose.material3.Text
import androidx.compose.runtime.*
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.drawBehind
import androidx.compose.ui.graphics.drawOutline
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.layout.onGloballyPositioned
import androidx.compose.ui.layout.onSizeChanged
import androidx.compose.ui.layout.positionInRoot
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.CustomAccessibilityAction
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.customActions
import androidx.compose.ui.semantics.selected
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.IntOffset
import androidx.compose.ui.zIndex
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import persona.core.contracts.Session
import persona.core.contracts.Machine
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.AssistantConfigUpdate
import persona.core.contracts.api.AssistantRefused
import persona.core.contracts.api.AssistantRepository
import persona.core.contracts.api.AssistantReadinessFeature
import persona.core.contracts.api.ReadinessSuggestion
import persona.core.contracts.api.ReadinessStep
import persona.core.contracts.api.ChannelSources
import persona.core.designsystem.*
import persona.core.navigation.MessageJumps
import persona.core.designsystem.dense
import persona.core.designsystem.icons.PhIcon
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.icons.PhIcons
import persona.core.contracts.api.MainConversationSender
import persona.core.contracts.api.PendingMainConversation
import persona.core.contracts.api.MessageSender
import persona.core.contracts.api.DraftRepository
import persona.core.contracts.api.DraftKey
import persona.core.contracts.api.ChatComposerService
import persona.core.designsystem.row
import persona.core.domain.ConversationTitle
import persona.core.domain.sort.isForegroundWorking
import persona.feature.chat.ChatComposerState
import persona.feature.chat.ChatDraftEditor
import persona.feature.chat.LargeWindowComposer
import persona.feature.chat.LocalSavedPromptDraftOwner
import persona.feature.chat.MentionFolders
import persona.feature.chat.MentionRoles
import persona.feature.chat.StarterQuoteCards
import persona.feature.chat.directionMentions
import persona.feature.chat.rememberChatComposerState
import persona.feature.chat.rememberStarterMentions
import persona.feature.chat.savedPromptDraftOwner
import persona.feature.chat.starterMentionSource
import persona.core.navigation.AppTab
import persona.core.navigation.InboxRoute
import persona.core.navigation.SettingsRoute
import persona.core.navigation.ChatRoute
import persona.core.navigation.ConversationKind
import persona.core.navigation.TodoDetailRoute
import persona.core.navigation.ModelPurposeRoute
import persona.core.navigation.Navigator
import persona.core.navigation.UsageCalendarRoute
import persona.core.navigation.SettingsPage
import persona.core.navigation.SettingsPageRoute
import persona.feature.assistant.proactive.AssistantProactiveScreen
import persona.feature.assistant.settings.AssistantSettingsScreen
import persona.feature.assistant.settings.StoredTimezoneChoice
import persona.feature.assistant.settings.followPhoneZone
import persona.feature.assistant.settings.settingsApi
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.first
import java.time.LocalTime
import kotlin.math.roundToInt
import java.util.UUID

/** One assistant's in-flight operation and retry target survive switching away and back. */
internal class AssistantSendState {
    val sending = mutableStateOf(false)
    val clientId = mutableStateOf<String?>(null)
    val text = mutableStateOf<String?>(null)
    val launcher = mutableStateOf<String?>(null)
    /** The model and effort picked with it in the model panel (Glass, #5055); null: the launcher's defaults. */
    val model = mutableStateOf<String?>(null)
    val effort = mutableStateOf<String?>(null)
    val serviceTier = mutableStateOf<String?>(null)
    val started = mutableStateOf<StarterStart?>(null)
    /** A new conversation's first message while it starts, or kept after its start failed (#4339 C18). */
    val first = mutableStateOf<FirstMessage?>(null)
}

/** New chat's blank page (#2804): [from] is the conversation it was opened on, where Back returns; [started] is the
 *  conversation its first message started, kept so a retry after that message failed does not start another;
 *  [space] is the assistant space the chat starts in (`health`, docs/assistant/health.md), null for the assistant's own. */
internal data class NewChatStart(val from: SessionKey?, val started: SessionKey? = null, val space: String? = null)

/** Where Back goes on the assistant page; see [assistantBack]. */
internal sealed interface AssistantBack {
    /** The conversation New chat was opened on. */
    data class Open(val key: SessionKey) : AssistantBack
    /** The main conversation; with none yet, the blank page whose first message starts it. */
    data object Main : AssistantBack
}

/**
 * Where Back goes on the assistant page, as iOS has it: there is no home page (#4339 C11), so Back from any other
 * conversation opens the main one, and Back on New chat's page ([newChat]) returns to the conversation it was opened on.
 * Null on the main conversation ([mainQueue]: its messages still on their way) and on the page that starts it when
 * there is none: Back is the shell's there, and leaves the app.
 */
internal fun assistantBack(active: SessionKey?, main: SessionKey?, newChat: NewChatStart?, mainQueue: Boolean): AssistantBack? = when {
    mainQueue -> null
    active == null -> newChat?.let { page -> page.from?.takeUnless { it == main }?.let(AssistantBack::Open) ?: AssistantBack.Main }
    active == main -> null
    else -> AssistantBack.Main
}

/** Supply the shared chat content when available, or use the shell's ChatRoute entry. */
@Composable
fun AssistantScreen(
    navigator: Navigator,
    repository: AssistantRepository,
    messageSender: MessageSender,
    startConversation: suspend () -> SessionKey,
    connectionLabel: String? = null,
    hubOnline: Boolean = true,
    chatContent: (@Composable (SessionKey) -> Unit)? = null,
    demo: Boolean = false,
    machines: List<Machine> = LocalAssistantHost.current?.machines.orEmpty(),
    phoneToolsAvailable: Boolean? = LocalAssistantHost.current?.phoneToolsAvailable,
    management: AssistantManagement? = LocalAssistantHost.current?.management,
    usageHistory: persona.core.contracts.api.UsageHistoryApi? = null,
    assistantChatContent: (@Composable (SessionKey, AssistantChatOptions) -> Unit)? = LocalAssistantHost.current?.chatContent,
    requestedSession: SessionKey? = null,
    mainConversationSender: MainConversationSender? = LocalAssistantHost.current?.mainSender ?: messageSender as? MainConversationSender,
    onKnowledge: (() -> Unit)? = null,
    draftRepository: DraftRepository? = LocalAssistantHost.current?.drafts,
    draftScope: CoroutineScope? = LocalAssistantHost.current?.coroutineScope,
    composerService: ChatComposerService? = assistantComposerService(),
    /** The launcher's "Ask Persona": put the cursor in the composer and bring up the keyboard. */
    composerFocus: ComposerFocusRequests = AssistantComposerFocus,
    /** "Needs you now" over the blank page's suggestions; [onOpenNeed] opens a line where it lives (none: not shown). */
    needsYou: NeedsYou = NeedsYou(),
    /**
     * On Glass, what needs the user over the blank page's composer instead (#4339 C17, [needsYouBySession]): a line per
     * session the Agents tab's badge counts, then the inbox's, all of them; the page shows as many as fit.
     */
    shellNeedsYou: List<NeedsYouLine> = emptyList(),
    onOpenNeed: ((NeedsYouLine) -> Unit)? = null,
    /** "N more in the inbox": opens the inbox as a secondary page. */
    onOpenInbox: (() -> Unit)? = null,
    /** The modules' actions in the title menu ([persona.core.moduleapi.MenuSlot.AssistantTitle]), after Details. */
    moduleActions: List<persona.core.moduleapi.ModuleMenuAction> = emptyList(),
    onTodos: (() -> Unit)? = null,
    todoCount: Int = 0,
    showTodos: Boolean = true,
    /** A new conversation on a launcher picked for it alone (the blank page composer's "Launcher" chip); null: no chip. */
    startConversationWith: (suspend (String) -> SessionKey)? =
        (repository as? persona.core.contracts.api.AssistantConversations)?.let { conversations -> { launcher -> conversations.startConversation(launcher) } },
    /** A new conversation on the launcher, model and effort picked in the model panel (Glass, #5055, `{launcher, model, effort}`). */
    startConversationPicked: (suspend (persona.core.contracts.ModelPick) -> SessionKey)? =
        (repository as? persona.core.contracts.api.AssistantConversations)?.let { conversations -> { pick -> conversations.startConversation(pick) } },
    /** A new conversation with an explicit Codex start `service_tier` (`assistant_start_service_tier`). */
    startConversationWithServiceTier: (suspend (persona.core.contracts.ModelPick, String?) -> SessionKey)? =
        (repository as? persona.core.contracts.api.AssistantConversations)?.let { conversations -> { pick, tier -> conversations.startConversation(pick, tier) } },
    /** The hub's link: while it is not up, the title menu offers Connection details (iOS); null: never. */
    connection: persona.core.contracts.api.ConnectionState? = null,
    /** The sessions New chat's @ lists (every computer's, iOS `StarterComposer`); null: no @ on New chat's page. */
    mentionSessions: StateFlow<List<Session>>? = null,
    /** Reads the assistant's computer's folders for a path typed after @ on New chat's page; null: sessions only. */
    mentionFiles: persona.core.contracts.api.SessionFiles? = assistantSessionFiles(),
    /** The selected hub group's name while several are paired, which ends the title menu's heading as on iOS; null with one. */
    hubGroup: String? = null,
    composerUpload: persona.feature.chat.ComposerAttachmentUpload? = null,
    composerState: persona.feature.chat.ChatComposerState? = null,
    agentShares: persona.core.contracts.api.AgentSharesProvider? = LocalAssistantHost.current?.agentShares,
    knowledge: persona.core.contracts.api.KnowledgeConnection? = LocalAssistantHost.current?.knowledge,
    swarmBoard: persona.core.contracts.api.SwarmBoardApi? = LocalAssistantHost.current?.swarmBoard,
) = PersonaTheme {
    AssistantScreenContent(
        AssistantScreenInputs(
            navigator = navigator,
            repository = repository,
            messageSender = messageSender,
            startConversation = startConversation,
            connectionLabel = connectionLabel,
            hubOnline = hubOnline,
            chatContent = chatContent,
            demo = demo,
            machines = machines,
            phoneToolsAvailable = phoneToolsAvailable,
            management = management,
            usageHistory = usageHistory,
            assistantChatContent = assistantChatContent,
            requestedSession = requestedSession,
            mainConversationSender = mainConversationSender,
            onKnowledge = onKnowledge,
            draftRepository = draftRepository,
            draftScope = draftScope,
            composerService = composerService,
            composerFocus = composerFocus,
            needsYou = needsYou,
            shellNeedsYou = shellNeedsYou,
            onOpenNeed = onOpenNeed,
            onOpenInbox = onOpenInbox,
            moduleActions = moduleActions,
            onTodos = onTodos,
            todoCount = todoCount,
            showTodos = showTodos,
            startConversationWith = startConversationWith,
            startConversationPicked = startConversationPicked,
            startConversationWithServiceTier = startConversationWithServiceTier,
            connection = connection,
            mentionSessions = mentionSessions,
            mentionFiles = mentionFiles,
            hubGroup = hubGroup,
            composerUpload = composerUpload,
            composerState = composerState,
            agentShares = agentShares,
            knowledge = knowledge,
            swarmBoard = swarmBoard,
        ),
    )
}

@Stable
private class AssistantScreenInputs(
    val navigator: Navigator,
    val repository: AssistantRepository,
    val messageSender: MessageSender,
    val startConversation: suspend () -> SessionKey,
    val connectionLabel: String?,
    val hubOnline: Boolean,
    val chatContent: (@Composable (SessionKey) -> Unit)?,
    val demo: Boolean,
    val machines: List<Machine>,
    val phoneToolsAvailable: Boolean?,
    val management: AssistantManagement?,
    val usageHistory: persona.core.contracts.api.UsageHistoryApi?,
    val assistantChatContent: (@Composable (SessionKey, AssistantChatOptions) -> Unit)?,
    val requestedSession: SessionKey?,
    val mainConversationSender: MainConversationSender?,
    val onKnowledge: (() -> Unit)?,
    val draftRepository: DraftRepository?,
    val draftScope: CoroutineScope?,
    val composerService: ChatComposerService?,
    val composerFocus: ComposerFocusRequests,
    val needsYou: NeedsYou,
    val shellNeedsYou: List<NeedsYouLine>,
    val onOpenNeed: ((NeedsYouLine) -> Unit)?,
    val onOpenInbox: (() -> Unit)?,
    val moduleActions: List<persona.core.moduleapi.ModuleMenuAction>,
    val onTodos: (() -> Unit)?,
    val todoCount: Int,
    val showTodos: Boolean,
    val startConversationWith: (suspend (String) -> SessionKey)?,
    val startConversationPicked: (suspend (persona.core.contracts.ModelPick) -> SessionKey)?,
    val startConversationWithServiceTier: (suspend (persona.core.contracts.ModelPick, String?) -> SessionKey)?,
    val connection: persona.core.contracts.api.ConnectionState?,
    val mentionSessions: StateFlow<List<Session>>?,
    val mentionFiles: persona.core.contracts.api.SessionFiles?,
    val hubGroup: String?,
    val composerUpload: persona.feature.chat.ComposerAttachmentUpload?,
    val composerState: persona.feature.chat.ChatComposerState?,
    val agentShares: persona.core.contracts.api.AgentSharesProvider?,
    val knowledge: persona.core.contracts.api.KnowledgeConnection?,
    val swarmBoard: persona.core.contracts.api.SwarmBoardApi?,
)

@Stable
private class AssistantPageFlags {
    val ending = mutableStateOf<Session?>(null)
    val endingBusy = mutableStateOf(false)
    // Direction transitions (Make / End / Convert to pinned) ask before the hub call (#6214, #31269).
    val leaderConfirm = mutableStateOf<DirectionActionConfirm?>(null)
    val directionMembership = mutableStateOf<Session?>(null)
    // Archiving a leader conversation via its menu asks before calling the archive API.
    val leaderArchiveConfirm = mutableStateOf<Session?>(null)
    val spaceBusy = mutableStateOf(false)
    val spaceArchiveBusy = mutableStateOf(false)
    val spaceMenu = mutableStateOf(false)
    val menu = mutableStateOf(false)
    val developerMenu = mutableStateOf(false)
    val sharing = mutableStateOf<persona.core.contracts.api.AgentShares?>(null)
    val projectSession = mutableStateOf<SessionKey?>(null)
    val readinessHelp = mutableStateOf<persona.core.designsystem.ReadinessHelp?>(null)
    val mainClearAsk = mutableStateOf<(() -> Unit)?>(null)
    val mentionOpen = mutableStateOf(false)
    val starterCallError = mutableStateOf<String?>(null)
    val starterHeld = mutableStateOf(false)
}

@Stable
private class AssistantSessionViewState(
    val drawerOpen: MutableState<Boolean>,
    val sidebarVisible: MutableState<Boolean>,
    val query: MutableState<String>,
    val activeMachine: MutableState<String?>,
    val activeSession: MutableState<String?>,
    val viewingMainQueue: MutableState<Boolean>,
    val openedMain: MutableState<Boolean>,
    val proactiveOpen: MutableState<Boolean>,
    val settingsOpen: MutableState<Boolean>,
    val newChat: MutableState<NewChatStart?>,
    val ended: MutableState<Set<SessionKey>>,
    val archived: MutableState<Set<SessionKey>>,
    val assistantMachine: MutableState<String>,
    val menuConfig: MutableState<persona.core.contracts.api.AssistantConfig?>,
    val info: MutableState<AssistantInfo?>,
    val healthChats: MutableState<List<Session>?>,
    val healthKeys: MutableState<Set<SessionKey>>,
    val spaceChats: MutableState<Map<String, List<Session>>>,
    val spaceKeys: MutableState<Map<SessionKey, String>>,
    val spaceFailed: MutableState<Set<String>>,
    val newSpaceOpen: MutableState<Boolean>,
    val spaceMdEditing: MutableState<String?>,
    val spaceMdSaved: MutableState<Pair<String, persona.core.contracts.api.SpaceMd>?>,
    val spaceArchiving: MutableState<persona.core.contracts.api.Track?>,
)

@Composable
private fun rememberAssistantSessionViewState(
    hubId: String?,
    shown: String,
    pageManagement: AssistantManagement?,
    sharedSidebar: AssistantSidebarHost?,
): AssistantSessionViewState {
    val drawerOpen = sharedSidebar?.opened ?: rememberSaveable { mutableStateOf(false) }
    val sidebarVisible = rememberSaveable { mutableStateOf(true) }
    val query = rememberSaveable(hubId, shown) { mutableStateOf("") }
    val activeMachine = rememberSaveable(hubId, shown) { mutableStateOf<String?>(null) }
    val activeSession = rememberSaveable(hubId, shown) { mutableStateOf<String?>(null) }
    val viewingMainQueue = rememberSaveable(hubId, shown) { mutableStateOf(false) }
    val openedMain = rememberSaveable(hubId, shown) { mutableStateOf(false) }
    val proactiveOpen = rememberSaveable(hubId, shown) { mutableStateOf(false) }
    val settingsOpen = rememberSaveable(hubId, shown) { mutableStateOf(false) }
    // Per manager, so switching manager leaves New chat's page.
    val newChat = remember(hubId, shown) { mutableStateOf<NewChatStart?>(null) }
    val ended = remember(pageManagement) { mutableStateOf(emptySet<SessionKey>()) }
    val archived = remember(pageManagement) { mutableStateOf(emptySet<SessionKey>()) }
    val assistantMachine = remember(pageManagement) { mutableStateOf("") }
    val menuConfig = remember(pageManagement) { mutableStateOf<persona.core.contracts.api.AssistantConfig?>(null) }
    val info = rememberSaveable { mutableStateOf<AssistantInfo?>(null) }
    // The health space (docs/assistant/health.md, #4329): its chats as last read, and every chat known to be one, so New
    // on a health chat opens the health space's new-chat page.
    val healthChats = remember(hubId) { mutableStateOf<List<Session>?>(null) }
    val healthKeys = remember(hubId) { mutableStateOf(emptySet<SessionKey>()) }
    // The domain spaces (#13500, docs/android/android.md "Domain spaces").
    val spaceChats = remember(hubId) { mutableStateOf<Map<String, List<Session>>>(emptyMap()) }
    val spaceKeys = remember(hubId) { mutableStateOf<Map<SessionKey, String>>(emptyMap()) }
    val spaceFailed = remember(hubId) { mutableStateOf(emptySet<String>()) }
    val newSpaceOpen = remember(hubId) { mutableStateOf(false) }
    val spaceMdEditing = remember(hubId) { mutableStateOf<String?>(null) }
    val spaceMdSaved = remember(hubId) { mutableStateOf<Pair<String, persona.core.contracts.api.SpaceMd>?>(null) }
    val spaceArchiving = remember(hubId) { mutableStateOf<persona.core.contracts.api.Track?>(null) }
    return AssistantSessionViewState(
        drawerOpen = drawerOpen, sidebarVisible = sidebarVisible, query = query,
        activeMachine = activeMachine, activeSession = activeSession, viewingMainQueue = viewingMainQueue,
        openedMain = openedMain, proactiveOpen = proactiveOpen, settingsOpen = settingsOpen, newChat = newChat,
        ended = ended, archived = archived, assistantMachine = assistantMachine,
        menuConfig = menuConfig, info = info, healthChats = healthChats, healthKeys = healthKeys,
        spaceChats = spaceChats, spaceKeys = spaceKeys, spaceFailed = spaceFailed,
        newSpaceOpen = newSpaceOpen, spaceMdEditing = spaceMdEditing, spaceMdSaved = spaceMdSaved,
        spaceArchiving = spaceArchiving,
    )
}

@Stable
private class AssistantPageContext(
    val inputs: AssistantScreenInputs,
    val view: AssistantSessionViewState,
    val flags: AssistantPageFlags,
    val composerState: AssistantComposerState,
    val firstMessageFlight: persona.feature.chat.ChatSendFlightController,
    val managerChoice: persona.core.contracts.api.AssistantManagerChoice.Choice,
    val snapshot: persona.core.contracts.api.AssistantSnapshot,
    val conversationsOf: persona.core.contracts.api.AssistantConversations?,
    val pageManagement: AssistantManagement?,
    val conversationArranger: ConversationArranger?,
    val usageApi: persona.core.contracts.api.UsageHistoryApi?,
    val managers: AssistantManagers,
    val assistantName: String,
    val outbox: List<persona.core.contracts.api.OutboxMessage>,
    val receivedSendReceipts: List<persona.core.contracts.api.MessageSendReceipt>,
    val mainReceipts: List<persona.core.contracts.api.MessageSendReceipt>,
    val mainMessages: List<persona.core.contracts.api.OutboxMessage>,
    val scope: CoroutineScope,
    val conversationWriteScope: CoroutineScope,
    val sharedSidebar: AssistantSidebarHost?,
    val onLatestItemChanged: ((persona.core.contracts.Item?) -> Unit)? = null,
    val toast: persona.core.designsystem.JToastState,
    val feedback: persona.core.designsystem.AppFeedback?,
    val archivedWords: String,
    val context: android.content.Context,
    val history: ConversationHistory,
    val starterMentions: persona.feature.chat.StarterMentions,
    val focusAsk: persona.feature.chat.ComposerFocusAsk,
    val copy: CopyAction,
    val resources: android.content.res.Resources,
    val locale: java.util.Locale,
    val words: ConversationWords,
    val topicsController: persona.feature.chat.ConversationTopicsController?,
    val spaces: SpacesModel?,
    val spacesApi: AssistantManagement?,
    val mainActions: MainActions,
    val readinessPreparation: AssistantReadinessPreparation,
    val currentReadinessAction: State<(ReadinessActionId, String?) -> Unit>,
    val shownCompaction: persona.core.contracts.SessionCompaction?,
    val mainConversation: MainConversationController,
    val groupController: SidebarConversationGroupController? = null,
    val conversationPreparation: AssistantConversationPreparation,
    val faceState: PersonaState,
    val navigationActions: AssistantNavigationActions,
    val mainChatClear: persona.feature.chat.MainChatClear,
    val mutations: AssistantConversationMutations,
    val needsRoom: NeedsRoom,
    val focusTarget: State<ChatComposerState>,
    val latestMain: State<SessionKey?>,
    val hubFeatures: Set<String> = emptySet(),
    val swarmBoardFilter: MutableState<persona.feature.chat.SwarmBoardFilter?>,
    val swarmTarget: persona.feature.chat.SwarmBoardTarget? = null,
    val swarmProbe: persona.feature.chat.SwarmProbeState = persona.feature.chat.SwarmProbeState.Hidden,
) {
    val hasChat: Boolean get() = inputs.chatContent != null || inputs.assistantChatContent != null
    val active: SessionKey? get() = view.activeSession.value?.let { SessionKey(view.activeMachine.value.orEmpty(), it) }
    val healthPage: Boolean get() = active == null && view.newChat.value?.space == persona.core.contracts.api.AssistantSpace.HEALTH
    /** The space whose home is on screen (New chat's page in a space other than health). */
    val homeSpace: String? get() = view.newChat.value?.space?.takeIf { active == null && it != persona.core.contracts.api.AssistantSpace.HEALTH }
    val spacePage: Boolean get() = homeSpace != null
    // New chat's page takes @ (iOS: the shell's starter composer; Health's has none). Its picked sessions go with its message.
    val mentionsHere: Boolean get() = active == null && !view.viewingMainQueue.value && !healthPage && !spacePage && inputs.mentionSessions != null
    val starterQuotes: List<persona.feature.chat.ChatLinkContext> get() = if (mentionsHere) starterMentions.quotes else emptyList()
    val onHealthChat: Boolean get() = active != null && active in view.healthKeys.value
    /** The domain space the open chat is in, as far as this page knows. */
    val onSpaceChat: String? get() = active?.let { view.spaceKeys.value[it] }
    /** The space in front: its chat or its home. */
    val frontSpace: String? get() = onSpaceChat ?: homeSpace
    val onMain: Boolean get() = active != null && active == snapshot.mainSession
    val conversationIdentity: AssistantConversationIdentity
        get() = resolveAssistantConversationIdentity(
            active = active,
            snapshot = snapshot,
            words = words,
            onHealthChat = onHealthChat,
            onSpaceChat = onSpaceChat,
            demo = inputs.demo,
        )
    val clearedPage: Boolean
        get() = mainConversation.clearedMain.value != null && active == null && view.newChat.value == null && !view.viewingMainQueue.value

    fun say(message: String) = assistantSay(feedback, toast, message)
    fun copyId(key: SessionKey) = copyAssistantSessionId(key, resources, copy)
    fun copyDiagnostics(session: Session) = copyAssistantDiagnostics(session, resources, copy)

    fun runReadinessAction(
        action: ReadinessActionId,
        launcher: String? = readinessPreparation.blocking?.launcher ?: readinessPreparation.readiness?.launcher,
    ) = currentReadinessAction.value(action, launcher)

    fun openConversation(key: SessionKey) = navigationActions.open(key, hasChat, inputs.navigator)

    /** Opening a conversation from a list: a forward waiting for the new-conversation page is dropped with it (#3901). */
    fun openFromList(key: SessionKey) {
        persona.feature.chat.ForwardPlacements.home = emptyList()
        openConversation(key)
    }

    // The blank page with no New chat on it: with no main conversation yet, the page whose first message starts it.
    fun newConversation() = navigationActions.newConversation(composerState.sendState.sending.value)

    // There is no home page (#4339 C11, as iOS): Back, "Back to main chat", a closed conversation and Ask Persona land
    // on the main conversation; with none yet, on the page that starts it (or its messages on their way). Archiving stays open.
    fun openMain() {
        snapshot.mainSession?.let(::openConversation) ?: run {
            newConversation()
            if (mainMessages.isNotEmpty()) view.viewingMainQueue.value = true
        }
    }

    fun compactConversation() = mainConversation.compact(active, snapshot, shownCompaction)
    fun newMain() = mainConversation.replace(snapshot.mainSession, ::newConversation)
    fun performClearMain(onFailed: () -> Unit = {}) =
        mainConversation.clear(snapshot.mainSession, active, onFailed, ::newConversation, ::openConversation)
    fun clearMain(onFailed: () -> Unit = {}) = mainChatClear.request(onFailed = onFailed)

    fun archive(session: Session) {
        if (session.key in view.archived.value) return
        mutations.archive(
            session, archivedWords,
            hide = { view.archived.value = view.archived.value + session.key; history.cancelRestore(session.key) },
            restore = { view.archived.value = view.archived.value - session.key },
        )
    }

    fun requestArchive(session: Session) {
        if (session.key in view.archived.value) return
        if (isLeaderArchiveTarget(session, snapshot)) flags.leaderArchiveConfirm.value = session
        else archive(session)
    }

    fun togglePin(session: Session) =
        mutations.togglePin(session, session.sessionId in conversationPreparation.groups.pinnedIds, snapshot.conversationPins)

    fun setLeader(session: Session) = mutations.setLeader(session, snapshot.leaders)

    fun endDirectionAndPin(session: Session) = mutations.endDirectionAndPin(session)

    fun fileToDirection(session: Session, directionId: String, directionName: String?) =
        mutations.fileToDirection(session, directionId, directionName)

    fun startNewConversation(forCompose: Boolean = false) {
        if (composerState.sendState.sending.value) return
        val page = view.newChat.value
        if (forCompose && page != null && page.space == null && page.started == null) return
        if (!forCompose && snapshot.mainSession == null) {
            newConversation()
            return
        }
        HealthEntry.start(page?.from ?: active, health = false,
            clear = ::newConversation, show = { view.newChat.value = it })
    }

    fun startHealthConversation() {
        if (composerState.sendState.sending.value) return
        HealthEntry.start(view.newChat.value?.from ?: active, health = true,
            clear = ::newConversation, show = { view.newChat.value = it })
    }

    suspend fun loadHealth(): List<Session> {
        val chats = requireNotNull(conversationsOf).spaceConversations(persona.core.contracts.api.AssistantSpace.HEALTH)
        view.healthChats.value = chats
        view.healthKeys.value = view.healthKeys.value + chats.map { it.key }
        return chats
    }

    fun openHealth() = startHealthConversation()

    fun startSpaceConversation(slug: String) {
        if (composerState.sendState.sending.value) return
        val from = view.newChat.value?.from ?: active
        newConversation()
        view.newChat.value = NewChatStart(from, space = slug)
    }

    suspend fun loadSpace(slug: String): List<Session> {
        val chats = try {
            requireNotNull(conversationsOf).spaceConversations(slug)
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (error: Exception) {
            view.spaceFailed.value = view.spaceFailed.value + slug
            throw error
        }
        view.spaceFailed.value = view.spaceFailed.value - slug
        view.spaceChats.value = view.spaceChats.value + (slug to chats)
        view.spaceKeys.value = view.spaceKeys.value + chats.associate { it.key to slug }
        return chats
    }

    fun openSpacePlace(slug: String) {
        if (slug == SpacesModel.NEW) { if (spacesApi != null) view.newSpaceOpen.value = true; return }
        if (composerState.sendState.sending.value || flags.spaceBusy.value || conversationsOf == null) return
        flags.spaceBusy.value = true
        scope.launch {
            try {
                val latest = HealthEntry.history(loadSpace(slug)).firstOrNull()
                if (latest != null) openConversation(latest.key) else startSpaceConversation(slug)
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (_: Exception) {
                startSpaceConversation(slug)
            } finally {
                flags.spaceBusy.value = false
            }
        }
    }

    fun archiveSpace(track: persona.core.contracts.api.Track) {
        val api = spacesApi ?: return
        if (flags.spaceArchiveBusy.value) return
        flags.spaceArchiveBusy.value = true
        scope.launch {
            try {
                spaces?.note(api.changeTrack(track.slug, persona.core.contracts.api.TrackChange(revision = track.revision, archived = true)))
                view.spaceArchiving.value = null
                say(resources.getString(R.string.assistant_spaces_archived, track.name))
                openMain()
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (error: Exception) {
                say(resources.getString(R.string.assistant_spaces_archive_failed,
                    persona.core.designsystem.operationFeedback(error).text.resolve(resources)))
            } finally {
                flags.spaceArchiveBusy.value = false
            }
        }
    }

    suspend fun newChatRefused(error: Exception): String =
        assistantNewChatRefused(error, readinessPreparation.enabled, readinessPreparation.controller, resources)

    suspend fun spaceStartRefused(error: Exception): String =
        assistantSpaceStartRefused(error, readinessPreparation.enabled, readinessPreparation.controller, resources)

    suspend fun openEmptyForStarter(wanted: () -> Boolean): SessionKey? {
        val sendState = composerState.sendState
        val currentNewChat = view.newChat.value
        val startsMain = currentNewChat == null
        val launcher = sendState.launcher.value.takeIf { active == null && currentNewChat?.space == null }
        val effectiveTier = sendState.serviceTier.value?.takeIf {
            persona.core.domain.models.PersonaModelPanel.START_SERVICE_TIER in hubFeatures
        }
        val submittedChoice = managerChoice
        return openStarterEmptyConversation(
            startsMain = startsMain,
            launcher = launcher,
            model = sendState.model.value,
            effort = sendState.effort.value,
            serviceTier = effectiveTier,
            fresh = currentNewChat,
            shownManager = managerChoice.shown,
            snapshot = snapshot,
            submittedChoice = submittedChoice,
            conversations = conversationsOf,
            startConversation = inputs.startConversation,
            startConversationWith = inputs.startConversationWith,
            startConversationPicked = inputs.startConversationPicked,
            startConversationWithServiceTier = inputs.startConversationWithServiceTier,
            onClearStarterPicks = {
                sendState.launcher.value = null
                sendState.model.value = null
                sendState.effort.value = null
                sendState.serviceTier.value = null
                sendState.started.value = null
            },
            onOpenConversation = { key ->
                view.openedMain.value = true
                openConversation(key)
            },
            onFailure = { error ->
                assistantStarterCallRefused(error, readinessPreparation.enabled, readinessPreparation.controller, resources)
            },
            onError = { flags.starterCallError.value = it },
            onRefreshAsync = { scope.launch { assistantAttempt { inputs.repository.refresh() } } },
            wanted = wanted,
        )
    }

    /** [resend]: the failed first message's Resend, in place of what the composer holds. */
    fun submit(resend: FirstMessage? = null) {
        if (flags.starterHeld.value) return
        flags.starterCallError.value = null
        val blocking = readinessPreparation.blocking
        val composer = composerState.composer
        val draftEditor = composerState.draftEditor
        val draftReady = composerState.draftReady
        val sendState = composerState.sendState
        val failedStarts = composerState.failedStarts
        val firstPage = composerState.firstPage
        var sending by sendState.sending
        var firstMessage by sendState.first
        var pendingClientId by sendState.clientId
        var pendingText by sendState.text
        val starterLauncher by sendState.launcher
        val starterModel by sendState.model
        val starterEffort by sendState.effort
        val starterServiceTier by sendState.serviceTier
        val currentActive = active
        val currentNewChat = view.newChat.value
        val currentQuotes = starterQuotes
        if (currentActive == null && blocking != null) { blocking.primaryAction()?.let { runReadinessAction(it) }; return }
        if (managers.offline != null) return
        if (sending || !draftReady) return
        val forwards = if (resend == null && currentActive == null) persona.feature.chat.ForwardPlacements.home else emptyList()
        if (resend == null && (currentActive == null && firstMessage != null ||
                !(composer.hasContent || currentQuotes.isNotEmpty() || forwards.isNotEmpty()) || !composer.ready)) return
        val sentDraft = composer.draft.takeIf { resend == null }
        val sentQuotes = currentQuotes.takeIf { resend == null }.orEmpty()
        val typed = if (sentQuotes.isEmpty()) composer.message() else starterMentions.message(composer.message(), resources)
        val text = resend?.text ?: if (forwards.isEmpty()) typed else persona.feature.chat.forwardMessage(typed, forwards, resources)
        val launcher = if (resend != null) resend.launcher else starterLauncher.takeIf { currentActive == null && currentNewChat?.space == null }
        val startWith = inputs.startConversationWith
        val fresh = if (resend != null) currentNewChat?.takeIf { currentActive == null && it.space == resend.space }
            ?: NewChatStart(currentNewChat?.from, space = resend.space)
        else currentNewChat.takeIf { currentActive == null }
        val forManager = managerChoice.manager
        val submittedManager = managerChoice.shown
        val shownSnapshot = snapshot
        sending = true
        val submitted = text.trim()
        view.openedMain.value = true
        val startsOne = (launcher != null && startWith != null || fresh != null) && currentActive == null
        val page = firstPage
        if (startsOne) {
            val flightId = if (resend == null) "first-${UUID.randomUUID()}" else null
            if (flightId != null) {
                firstMessageFlight.beginSend(
                    clientMessageId = flightId,
                    displayText = sentDraft?.text.orEmpty(),
                    wireText = submitted,
                    hasAttachments = sentDraft?.attachments?.isNotEmpty() == true,
                    hasLinkContexts = sentQuotes.isNotEmpty() || forwards.isNotEmpty(),
                )
            }
            firstMessage = FirstMessage(submitted, space = fresh?.space, launcher = launcher, flightId = flightId)
            failedStarts.write(page, null)
            if (sentDraft != null) { composer.clearIfUnchanged(sentDraft); draftEditor?.changed(composer.draft) }
            if (forwards.isNotEmpty()) persona.feature.chat.ForwardPlacements.home =
                persona.feature.chat.ForwardPlacements.home.filterNot { ref -> forwards.any { it.id == ref.id } }
            starterMentions.sent(sentQuotes)
        }
        if (pendingClientId == null || pendingText != submitted) {
            pendingClientId = UUID.randomUUID().toString()
            pendingText = submitted
        }
        val operationId = requireNotNull(pendingClientId)
        val submittedChoice = managerChoice
        val inDomainSpace = startsOne && fresh?.space.let { it != null && it != persona.core.contracts.api.AssistantSpace.HEALTH }
        val effectiveStarterTier = starterServiceTier?.takeIf {
            persona.core.domain.models.PersonaModelPanel.START_SERVICE_TIER in hubFeatures
        }
        scope.launch {
            sendAssistantPrepared(
                AssistantPreparedSend(submitted, operationId, currentActive, fresh, launcher, startsOne,
                    forwards, sentDraft, sentQuotes, forManager, submittedManager, submittedChoice,
                    shownSnapshot, page, starterModel, starterEffort, effectiveStarterTier),
                inputs.repository, conversationsOf, inputs.mainConversationSender, inputs.messageSender, sendState,
                composer, draftEditor, starterMentions, failedStarts, resources, feedback, toast,
                view.newChat, view.viewingMainQueue, view.healthKeys,
                inputs.startConversation, inputs.startConversationWith, inputs.startConversationPicked,
                onStartFailure = if (inDomainSpace) ::spaceStartRefused else ::newChatRefused,
                onOpenConversation = ::openConversation, spaceKeys = view.spaceKeys,
                startConversationWithServiceTier = inputs.startConversationWithServiceTier,
            )
        }
    }

    fun deleteFirst() {
        deleteAssistantFirstMessage(
            composerState.sendState.first.value, composerState.firstPage, composerState.failedStarts,
            composerState.sendState.first,
            resources.getString(persona.feature.chat.R.string.chat_delivery_deleted),
            resources.getString(persona.feature.chat.R.string.chat_delivery_undo), feedback, toast,
        )
    }

    fun askMain(main: SessionKey) = askAssistantMain(main, focusAsk, scope, ::openConversation)
    fun historyFailed(error: Throwable) = assistantHistoryFailed(error, feedback, toast, resources)
}

@Composable
@NonRestartableComposable
private fun AssistantScreenContent(inputs: AssistantScreenInputs) {
    val receivedSnapshot by inputs.repository.assistant.collectAsStateWithLifecycle()
    val conversationsOf = inputs.repository as? persona.core.contracts.api.AssistantConversations
    val reportedRoster = LocalManagerRoster.current
    val managerRoster = if (inputs.hubOnline) reportedRoster else reportedRoster?.copy(
        managers = reportedRoster.managers.map { it.copy(online = false) },
    )
    val managerChoice by persona.core.contracts.api.AssistantManagerChoice.current.collectAsStateWithLifecycle()
    val snapshot = receivedSnapshot.takeIf { it.managerId == managerChoice.shown }
        ?: persona.core.contracts.api.AssistantSnapshot(manager = managerChoice.manager, managerId = managerChoice.shown)
    val pageManagement = AssistantManagement(inputs.management, managerChoice.hubId, managerChoice.shown)
    val conversationArranger = remember(pageManagement, inputs.repository, inputs.demo) {
        pageManagement?.takeUnless { inputs.demo }?.let { api ->
            ConversationArranger(
                prepare = { inputs.repository.conversationOrderUpdater() },
                write = { order ->
                    api.updateConfig(AssistantConfigUpdate(conversationOrder = order)).conversationOrder
                },
            )
        }
    }
    val conversationArrangeUi = conversationArranger?.ui?.collectAsStateWithLifecycle()?.value ?: ConversationArrangeUi()
    val usageApi = remember(pageManagement, inputs.usageHistory) {
        (pageManagement as? persona.core.contracts.api.UsageHistoryApi) ?: inputs.usageHistory
    }
    val resources = androidx.compose.ui.platform.LocalResources.current
    val managers = assistantManagers(managerRoster, managerChoice, resources)
    val assistantName = managerRoster.assistantDisplayName(managerChoice.shown, LocalPersonaName.current)
    val outbox by (inputs.mainConversationSender?.outbox ?: inputs.messageSender.outbox).collectAsStateWithLifecycle()
    val receivedSendReceipts by key(inputs.mainConversationSender, inputs.messageSender, managerChoice.hubId, managerChoice.shown) {
        (inputs.mainConversationSender?.sendReceipts ?: inputs.messageSender.sendReceipts).collectAsStateWithLifecycle()
    }
    val mainReceipts = receivedSendReceipts.filter { receipt ->
        receipt.session == snapshot.mainSession ||
            (managerChoice.manager == null && receipt.mainTarget && outbox.any {
                it.mainTarget && (it.session == receipt.session ||
                    (receipt.session == PendingMainConversation && it.clientMessageId == receipt.clientMessageId))
            })
    }
    val mainMessages = if (managerChoice.manager == null) outbox.filter {
        (it.mainTarget || it.session == PendingMainConversation) &&
            (it.session == PendingMainConversation || it.session == snapshot.mainSession)
    } else emptyList()
    val scope = rememberCoroutineScope()
    val conversationWriteScope = inputs.draftScope ?: LocalAssistantHost.current?.coroutineScope ?: scope
    val sharedSidebar = LocalAssistantSidebarHost.current
    val view = rememberAssistantSessionViewState(managerChoice.hubId, managerChoice.shown, pageManagement, sharedSidebar)
    val flags = remember { AssistantPageFlags() }
    val toast = persona.core.designsystem.rememberToastState()
    val feedback = persona.core.designsystem.LocalAppFeedback.current
    val haptics = persona.core.designsystem.rememberHaptics()
    val archivedWords = stringResource(R.string.assistant_archived)
    val composerState = rememberAssistantComposerState(
        managerChoice.hubId, managerChoice.shown, inputs.draftRepository, inputs.draftScope, inputs.demo, inputs.composerState,
    )
    val firstMessageFlight = persona.feature.chat.rememberChatSendFlightController(composerState.firstPage)
    val context = androidx.compose.ui.platform.LocalContext.current
    val history = rememberConversationHistory(pageManagement?.takeUnless { inputs.demo }, inputs.repository)
    val starterMentions = rememberStarterMentions(managerChoice.hubId, managerChoice.shown)
    val focusAsk = remember { persona.feature.chat.ComposerFocusAsk() }
    val copy = rememberCopy()
    val locale = currentLocale
    val words = conversationWords()
    val active = view.activeSession.value?.let { SessionKey(view.activeMachine.value.orEmpty(), it) }
    val topicsController = assistantTopicsController(active, inputs.demo, pageManagement)
    val spacesEnabled = LocalSpaceConversationsEnabled.current?.collectAsStateWithLifecycle()?.value == true
    val spaces = rememberSpaces(managerChoice.hubId, inputs.management, enabled = spacesEnabled && conversationsOf != null && !inputs.demo)
    val spacesApi = AssistantSpacesApi(inputs.management, managerChoice.hubId)
    val hubFeatures = LocalHubFeatures.current
    val mainActions = if (pageManagement != null && !inputs.demo) MainActions.of(hubFeatures) else MainActions(false, false)
    val mainSession = snapshot.mainSession?.let { key -> snapshot.conversations.firstOrNull { it.key == key } }
    val readinessPreparation = rememberAssistantReadinessPreparation(
        pageManagement, inputs.demo, snapshot, active, inputs.machines, scope, inputs.navigator, mainSession,
        mainMessages, managers.offline != null, managerChoice.shown, flags.readinessHelp.value,
        { flags.readinessHelp.value = it },
    ) {
        if (!view.settingsOpen.value) scope.launch { assistantAttempt { inputs.repository.refresh() } }
    }
    val currentReadinessAction = rememberUpdatedState(readinessPreparation.onAction)
    val shownCompaction = active?.let { key -> snapshot.conversations.firstOrNull { it.key == key }?.compaction }
    val mainConversation = rememberMainConversationController(
        pageManagement, inputs.repository, inputs.mainConversationSender, resources, feedback, toast,
        managerChoice.shown, shownCompaction, AssistantActiveState(active), AssistantMainState(snapshot.mainSession),
    )
    val pageFoldStore = remember(context) { SidebarFoldStore(context) }
    val groupController = rememberSidebarConversationGroupController(
        management = pageManagement?.takeUnless { inputs.demo },
        repository = inputs.repository,
        scope = conversationWriteScope,
        resources = resources,
        haptics = haptics,
        feedback = feedback,
        toast = toast,
        onRenameFold = pageFoldStore::renameTagGroupFold,
    )
    val conversationPreparation = rememberAssistantConversationPreparation(
        snapshot, pageManagement, inputs.demo, inputs.repository, conversationArranger, conversationArrangeUi,
        conversationWriteScope, history, view.ended.value, view.archived.value, view.query.value, { view.query.value = it },
        words, resources, feedback, toast, "${managerChoice.hubId.orEmpty()}|${managerChoice.shown}",
        groupController = if (pageManagement != null && !inputs.demo) groupController else null,
    )
    val (faceState, onLatestItemChanged) = assistantFaceState(
        active,
        active?.let { key -> snapshot.conversations.firstOrNull { it.key == key } },
        inputs.hubOnline, inputs.machines, view.assistantMachine.value,
    )
    val navigationActions = remember(
        view.newChat, view.openedMain, view.viewingMainQueue, view.activeMachine, view.activeSession,
        view.ended, view.drawerOpen, scope,
    ) {
        AssistantNavigationActions(
            view.newChat, view.openedMain, view.viewingMainQueue, view.activeMachine, view.activeSession,
            view.ended, view.drawerOpen, scope,
        )
    }
    val latestMainClearRisk = rememberUpdatedState {
        val row = snapshot.mainSession?.let { main -> snapshot.conversations.firstOrNull { it.key == main } }
        row?.isForegroundWorking == true || (row?.pendingInteractions ?: 0) > 0
    }
    val latestAskMainClear = rememberUpdatedState<(accepted: () -> Unit) -> Unit> { accepted -> flags.mainClearAsk.value = accepted }
    val latestPerformClearHolder = remember { mutableStateOf<(onFailed: () -> Unit) -> Unit>({}) }
    val mainChatClear = remember {
        persona.feature.chat.MainChatClear(
            needsHostConfirmation = { latestMainClearRisk.value() },
            askConfirmation = { accepted -> latestAskMainClear.value(accepted) },
            clear = { onFailed -> latestPerformClearHolder.value(onFailed) },
        )
    }
    val mutations = remember(pageManagement, inputs.repository, scope, haptics, feedback, resources, toast) {
        AssistantConversationMutations(pageManagement, inputs.repository, scope, haptics, feedback, toast, resources)
    }
    val needsRoom = remember { NeedsRoom() }
    val focusTarget = rememberUpdatedState(composerState.composer)
    val latestMain = rememberUpdatedState(snapshot.mainSession)
    val activeConversationRow = remember(active, snapshot.conversations) {
        active?.let { key -> snapshot.conversations.firstOrNull { it.key == key } }
    }
    // The hub stamps live rows, but the assistant profile can carry the owner only at page level.
    val swarmManager = activeConversationRow?.manager?.takeIf(String::isNotBlank) ?: snapshot.managerId
    val swarmTarget = remember(active, inputs.demo, swarmManager) {
        if (inputs.demo || active == null) null
        else persona.feature.chat.SwarmBoardTarget.AssistantTarget(
            conversationId = active.sessionId,
            machineId = active.machineId.takeIf(String::isNotBlank),
            manager = swarmManager,
        )
    }
    val swarmBoardFilter = remember(managerChoice.generation, swarmTarget, inputs.swarmBoard) {
        mutableStateOf<persona.feature.chat.SwarmBoardFilter?>(null)
    }
    // A hub or owner switch can reuse the same machine and conversation IDs.
    val swarmProbe by key(managerChoice.generation) {
        persona.feature.chat.rememberSwarmProbe(
            target = swarmTarget,
            api = inputs.swarmBoard,
            online = inputs.hubOnline && managers.offline == null,
            working = activeConversationRow?.isForegroundWorking == true,
            paused = swarmBoardFilter.value != null,
            refreshKey = activeConversationRow?.agentState,
        )
    }
    val ctx = AssistantPageContext(
        inputs = inputs, view = view, flags = flags, composerState = composerState,
        firstMessageFlight = firstMessageFlight, managerChoice = managerChoice, snapshot = snapshot,
        conversationsOf = conversationsOf, pageManagement = pageManagement, conversationArranger = conversationArranger,
        usageApi = usageApi, managers = managers, assistantName = assistantName, outbox = outbox,
        receivedSendReceipts = receivedSendReceipts, mainReceipts = mainReceipts, mainMessages = mainMessages,
        scope = scope, conversationWriteScope = conversationWriteScope, sharedSidebar = sharedSidebar,
        toast = toast, feedback = feedback, archivedWords = archivedWords, context = context, history = history,
        starterMentions = starterMentions, focusAsk = focusAsk, copy = copy, resources = resources, locale = locale,
        words = words, topicsController = topicsController, spaces = spaces, spacesApi = spacesApi,
        mainActions = mainActions, readinessPreparation = readinessPreparation,
        currentReadinessAction = currentReadinessAction, shownCompaction = shownCompaction,
        mainConversation = mainConversation, conversationPreparation = conversationPreparation,
        groupController = if (pageManagement != null && !inputs.demo) groupController else null,
        faceState = faceState, navigationActions = navigationActions, mainChatClear = mainChatClear,
        mutations = mutations, needsRoom = needsRoom, focusTarget = focusTarget, latestMain = latestMain,
        onLatestItemChanged = onLatestItemChanged, hubFeatures = hubFeatures,
        swarmTarget = swarmTarget, swarmProbe = swarmProbe, swarmBoardFilter = swarmBoardFilter,
    )
    latestPerformClearHolder.value = { onFailed -> ctx.performClearMain(onFailed) }
    SideEffect {
        sharedSidebar?.personaState = faceState
        sharedSidebar?.active = ctx.active
        sharedSidebar?.healthInFront = ctx.onHealthChat || ctx.healthPage
        sharedSidebar?.spaceInFront = if (view.newSpaceOpen.value) SpacesModel.NEW else ctx.frontSpace
    }
    AssistantDataEffects(ctx)
    AssistantNavigationEffects(ctx)
    val back = assistantBack(ctx.active, snapshot.mainSession, view.newChat.value, view.viewingMainQueue.value)
    BackHandler(view.drawerOpen.value || back != null) {
        if (view.drawerOpen.value) { scope.launch { view.drawerOpen.value = false }; return@BackHandler }
        if (composerState.sendState.sending.value) return@BackHandler
        when (back) {
            is AssistantBack.Open -> ctx.openConversation(back.key)
            AssistantBack.Main -> ctx.openMain()
            null -> Unit
        }
    }
    val openFromSchedule: (SessionKey) -> Unit = {
        view.proactiveOpen.value = false; view.settingsOpen.value = false; view.openedMain.value = true
        ctx.openConversation(it)
        scope.launch { assistantAttempt { inputs.repository.refresh() } }
    }
    val openModelConfiguration: (String, String) -> Unit = { purpose, owner ->
        inputs.navigator.navigate(ModelPurposeRoute(purpose, owner))
    }
    if (view.settingsOpen.value && pageManagement != null) {
        AssistantSettingsScreen(
            pageManagement, inputs.machines, initialManager = managerChoice.shown,
            onBack = { view.settingsOpen.value = false }, inPlace = true,
            onMoved = {
                assistantAttempt { inputs.repository.refresh() }
                assistantAttempt { view.assistantMachine.value = pageManagement.notes().machineId }
                ctx.newConversation()
            },
            onOpenConversation = openFromSchedule, onModelConfiguration = openModelConfiguration,
            onStandingAuthorizations = { inputs.navigator.navigate(SettingsPageRoute(SettingsPage.StandingAuthorizations)) },
            conversations = inputs.repository,
        )
        return
    }
    if (view.proactiveOpen.value && pageManagement != null) {
        BackHandler { view.proactiveOpen.value = false }
        AssistantProactiveScreen(
            onBack = { view.proactiveOpen.value = false }, onOpenConversation = openFromSchedule,
            onModelConfiguration = { purpose -> openModelConfiguration(purpose, managerChoice.shown) },
            management = pageManagement, machines = inputs.machines, owner = managerChoice.shown,
        )
        return
    }
    val headerActions = assistantHeaderActions(ctx)
    BoxWithConstraints(Modifier.fillMaxSize()) {
        if (sharedSidebar != null) {
            AssistantBodyPane(ctx, headerActions, wide = false)
        } else if (maxWidth >= Tokens.Android.Size.assistantSplitMin) {
            Row(Modifier.fillMaxSize()) {
                if (view.sidebarVisible.value) Box(Modifier.width(Tokens.Size.box300).fillMaxHeight()) {
                    PageBackdrop()
                    Box(Modifier.fillMaxSize().statusBarsPadding().navigationBarsPadding()) { AssistantSidebarPane(ctx) }
                }
                Box(Modifier.weight(1f)) { AssistantBodyPane(ctx, headerActions, wide = true) }
            }
        } else {
            AssistantBodyPane(ctx, headerActions, wide = false)
            if (view.drawerOpen.value) JSheet(
                onDismiss = { view.drawerOpen.value = false },
                title = stringResource(R.string.assistant_conversation_list),
            ) {
                Box(Modifier.fillMaxWidth().fillMaxHeight(0.9f)) { AssistantSidebarPane(ctx) }
            }
        }
    }
    AssistantOverlaysAndDialogs(ctx, headerActions)
}

@Composable
@NonRestartableComposable
private fun AssistantDataEffects(ctx: AssistantPageContext) {
    val inputs = ctx.inputs
    val view = ctx.view
    val managerChoice = ctx.managerChoice
    val snapshot = ctx.snapshot
    val pageManagement = ctx.pageManagement
    val conversationsOf = ctx.conversationsOf
    val spaces = ctx.spaces
    LaunchedEffect(ctx.mainMessages, view.viewingMainQueue.value, managerChoice) {
        if (managerChoice.manager == null &&
            (view.viewingMainQueue.value || (!view.openedMain.value && ctx.mainMessages.isNotEmpty() && inputs.requestedSession == null))) {
            view.openedMain.value = true
            view.viewingMainQueue.value = true
            ctx.mainMessages.firstOrNull { it.session != PendingMainConversation }?.session?.let { target ->
                ctx.openConversation(target)
                assistantAttempt { inputs.repository.refresh() }
            }
        }
    }
    LaunchedEffect(inputs.repository) {
        assistantAttempt { inputs.mainConversationSender?.mainChanged() }
        try { inputs.repository.refresh() }
        catch (cancelled: CancellationException) { throw cancelled }
        catch (_: Exception) { /* Cached conversations remain available while offline. */ }
    }
    LaunchedEffect(pageManagement) {
        if (pageManagement != null) {
            assistantAttempt { pageManagement.warm() }
            assistantAttempt { view.assistantMachine.value = pageManagement.notes().machineId }
            assistantAttempt { followPhoneZone(pageManagement.settingsApi(), StoredTimezoneChoice(ctx.context)) }
        }
    }
    LaunchedEffect(ctx.active, view.newChat.value, managerChoice.shown) {
        ctx.flags.starterCallError.value = null
    }
    LaunchedEffect(ctx.healthPage) { if (ctx.healthPage && conversationsOf != null) assistantAttempt { ctx.loadHealth() } }
    val homeSpace = ctx.homeSpace
    LaunchedEffect(homeSpace) { homeSpace?.let { slug -> if (conversationsOf != null) assistantAttempt { ctx.loadSpace(slug) } } }
    LaunchedEffect(homeSpace, spaces?.tracks, spaces?.supported) {
        val slug = homeSpace ?: return@LaunchedEffect
        val model = spaces ?: return@LaunchedEffect
        val tracks = model.tracks
        if (model.supported == false || (tracks != null && tracks.none { it.slug == slug && !it.archived })) ctx.openMain()
    }
    val spacesKnown = spaces?.sidebar != null
    val currentActive = ctx.active
    LaunchedEffect(currentActive, spacesKnown) {
        val shown = currentActive ?: return@LaunchedEffect
        if (inputs.demo || conversationsOf == null || shown in view.healthKeys.value || shown in view.spaceKeys.value ||
            shown == snapshot.mainSession || snapshot.conversations.any { it.key == shown }) return@LaunchedEffect
        assistantAttempt { ctx.loadHealth() }
        if (shown in view.healthKeys.value) return@LaunchedEffect
        for (track in spaces?.sidebar.orEmpty()) {
            if (ctx.active != shown) return@LaunchedEffect
            assistantAttempt { ctx.loadSpace(track.slug) }
            if (shown in view.spaceKeys.value) return@LaunchedEffect
        }
    }
}

@Composable
@NonRestartableComposable
private fun AssistantNavigationEffects(ctx: AssistantPageContext) {
    val inputs = ctx.inputs
    val view = ctx.view
    val managerChoice = ctx.managerChoice
    val snapshot = ctx.snapshot
    val pageManagement = ctx.pageManagement
    val sharedSidebar = ctx.sharedSidebar
    LaunchedEffect(inputs.requestedSession) {
        inputs.requestedSession?.let {
            view.openedMain.value = true; view.proactiveOpen.value = false; view.settingsOpen.value = false
            ctx.openConversation(it)
        }
    }
    LaunchedEffect(sharedSidebar?.action) {
        val action = sharedSidebar?.action ?: return@LaunchedEffect
        when (action) {
            AssistantSidebarAction.NewConversation -> ctx.startNewConversation()
            AssistantSidebarAction.ComposeNewConversation -> ctx.startNewConversation(forCompose = true)
            AssistantSidebarAction.Health -> ctx.openHealth()
            AssistantSidebarAction.Space -> sharedSidebar.openSpace?.let { slug ->
                sharedSidebar.openSpace = null
                ctx.openSpacePlace(slug)
            }
            AssistantSidebarAction.MainConversation -> {
                view.openedMain.value = true
                snapshot.mainSession?.let(ctx::openConversation) ?: run { ctx.newConversation(); view.viewingMainQueue.value = true }
            }
            AssistantSidebarAction.ScheduledTasks -> if (pageManagement != null) view.proactiveOpen.value = true else view.info.value = AssistantInfo.Schedule
            AssistantSidebarAction.SessionInfo -> view.info.value = AssistantInfo.Session
            AssistantSidebarAction.Launcher -> if (pageManagement != null) view.settingsOpen.value = true else view.info.value = AssistantInfo.Launcher
        }
        if (sharedSidebar.action == action) sharedSidebar.action = null
    }
    LaunchedEffect(sharedSidebar?.retired) {
        val retired = sharedSidebar?.retired.orEmpty()
        val activeNow = ctx.active
        if (activeNow != null && activeNow in retired) ctx.openMain()
        sharedSidebar?.retired = emptySet()
    }
    LaunchedEffect(ctx.active, snapshot.conversations, ctx.history.deleted) {
        val activeNow = ctx.active
        if (activeNow != null && (activeNow in ctx.history.deleted || snapshot.conversations.any { it.key == activeNow && it.deleted })) {
            ctx.openMain()
        }
    }
    LaunchedEffect(snapshot.mainSession, snapshot.conversations, managerChoice) {
        if (!inputs.demo && !view.openedMain.value && inputs.requestedSession == null && ctx.mainMessages.isEmpty()) {
            snapshot.mainSession?.let(ctx::openConversation)
        }
    }
    val keyboard = androidx.compose.ui.platform.LocalSoftwareKeyboardController.current
    val draftEditor = ctx.composerState.draftEditor
    val savedComposerState = rememberUpdatedState(ctx.composerState.savedComposer)
    LaunchedEffect(inputs.composerFocus) {
        inputs.composerFocus.requests.collect { at ->
            if (at == null || !inputs.composerFocus.take(at)) return@collect
            view.proactiveOpen.value = false; view.settingsOpen.value = false; view.drawerOpen.value = false
            if (ctx.hasChat && !inputs.demo) {
                ctx.latestMain.value?.let { main ->
                    persona.feature.chat.AssistDraftBus.claim(persona.feature.chat.AssistDraftTarget.Session(main))
                    ctx.askMain(main)
                    return@collect
                }
                if (view.activeSession.value != null || view.newChat.value != null) ctx.newConversation()
                val shownSession = view.activeSession.value?.let { sid ->
                    view.activeMachine.value?.takeIf { it.isNotBlank() }?.let { mid -> SessionKey(mid, sid) }
                }
                if (shownSession != null) {
                    persona.feature.chat.AssistDraftBus.claim(persona.feature.chat.AssistDraftTarget.Session(shownSession))
                    return@collect
                }
                if (!view.openedMain.value) {
                    ctx.scope.launch {
                        val arrived = kotlinx.coroutines.withTimeoutOrNull(3_000) {
                            snapshotFlow { ctx.latestMain.value }.first { it != null }
                        }
                        if (arrived != null && (!view.openedMain.value ||
                                arrived == SessionKey(view.activeMachine.value.orEmpty(), view.activeSession.value.orEmpty()))) {
                            persona.feature.chat.AssistDraftBus.claim(persona.feature.chat.AssistDraftTarget.Session(arrived))
                            ctx.askMain(arrived)
                        } else if (ctx.latestMain.value == null && view.activeSession.value == null) {
                            persona.feature.chat.AssistDraftBus.claim(persona.feature.chat.AssistDraftTarget.Starter)
                        }
                    }
                } else if (ctx.latestMain.value == null && view.activeSession.value == null) {
                    persona.feature.chat.AssistDraftBus.claim(persona.feature.chat.AssistDraftTarget.Starter)
                }
            } else {
                persona.feature.chat.AssistDraftBus.claim(persona.feature.chat.AssistDraftTarget.Starter)
            }
            kotlinx.coroutines.withTimeoutOrNull(3_000) { snapshotFlow { draftEditor == null || savedComposerState.value != null }.first { it } }
            kotlinx.coroutines.delay(300)
            ctx.focusTarget.value.focusRequest++
            kotlinx.coroutines.delay(100)
            keyboard?.show()
        }
    }
}

@Composable
@NonRestartableComposable
private fun AssistantSidebarPane(ctx: AssistantPageContext) {
    val inputs = ctx.inputs
    val view = ctx.view
    val flags = ctx.flags
    val snapshot = ctx.snapshot
    val pageManagement = ctx.pageManagement
    val history = ctx.history
    val prep = ctx.conversationPreparation
    val deleteSupported = pageManagement != null && !inputs.demo && ConversationDeleteFeature in LocalHubFeatures.current
    val openKeys = AssistantOpenKeys(snapshot.conversations, history.deleted)
    AssistantDrawer(
        view.query.value, { view.query.value = it }, prep.groups, ctx.active, snapshot.mainSession != null,
        onEnd = if (pageManagement != null) ({ flags.ending.value = it }) else null,
        onMain = {
            view.openedMain.value = true
            snapshot.mainSession?.let(ctx::openConversation) ?: run { ctx.newConversation(); view.viewingMainQueue.value = true }
            ctx.scope.launch { view.drawerOpen.value = false }
        },
        onOpen = { ctx.openFromList(it); ctx.scope.launch { view.drawerOpen.value = false } },
        onInfo = {
            if (it == AssistantInfo.Knowledge && inputs.onKnowledge != null) inputs.onKnowledge.invoke()
            else if (pageManagement != null && it == AssistantInfo.Launcher) view.settingsOpen.value = true
            else if (pageManagement != null && it == AssistantInfo.Schedule) view.proactiveOpen.value = true
            else view.info.value = it
            ctx.scope.launch { view.drawerOpen.value = false }
        },
        onNew = { ctx.startNewConversation() },
        onHealth = if (ctx.conversationsOf != null && !inputs.demo) ({ ctx.scope.launch { view.drawerOpen.value = false }; ctx.openHealth() }) else null,
        onSettings = { view.drawerOpen.value = false; inputs.navigator.navigate(SettingsRoute) },
        onInbox = { view.drawerOpen.value = false; inputs.onOpenInbox?.invoke() ?: inputs.navigator.navigate(InboxRoute) },
        onCopy = { ctx.copyId(it.key) },
        onArchive = if (pageManagement != null && !inputs.demo) ({ ctx.requestArchive(it) }) else null,
        onDelete = if (deleteSupported) ({ history.requestDelete(it) }) else null,
        canDelete = { session -> conversationDeleteAllowed(session, deleteSupported, snapshot.mainSession, snapshot.backgroundSupervisor) },
        onPin = if (pageManagement != null && !inputs.demo && snapshot.conversationPinsSupported) ({ ctx.togglePin(it) }) else null,
        onLeader = if (pageManagement != null && !inputs.demo) ({ session ->
            if (snapshot.conversationPinsOrthogonal) {
                flags.directionMembership.value = session
            } else {
                flags.leaderConfirm.value = if (session.sessionId in snapshot.leaders) {
                    DirectionActionConfirm.End(session)
                } else {
                    DirectionActionConfirm.Make(session)
                }
            }
        }) else null,
        onEndDirectionAndPin = if (pageManagement != null && !inputs.demo && snapshot.conversationPinsSupported && !snapshot.conversationPinsOrthogonal) ({ session ->
            flags.leaderConfirm.value = DirectionActionConfirm.EndAndPin(session)
        }) else null,
        onRename = if (pageManagement != null && !inputs.demo) ({ history.renaming = it }) else null,
        onEditTags = if (pageManagement != null && !inputs.demo) ({ history.editingTags = it }) else null,
        onDiagnostics = { ctx.copyDiagnostics(it) },
        archivedCount = history.shownArchived(openKeys).size, onArchived = { history.archivedOpen = true },
        tagChoices = prep.tagChoices, activeTag = history.activeTag, onTag = history::selectTag,
        tagFilterBar = if (pageManagement != null && !inputs.demo && snapshot.conversationTagFilters.supported) ({
            ConversationTagFilterBar(
                entries = conversationTagFilterEntries(prep.tagChoices, snapshot.conversationTagFilters),
                activeTag = history.activeTag,
                customized = snapshot.conversationTagFilters.customized,
                editing = history.editingTagFilters,
                busy = history.tagFiltersBusy,
                onSelect = history::selectTag,
                onChange = { next ->
                    val result = history.saveConversationTagFilters(next)
                    result.exceptionOrNull()?.let(ctx::historyFailed)
                    result.isSuccess
                },
                onEdit = { history.editingTagFilters = true },
                onDone = { history.editingTagFilters = false },
            )
        }) else null,
        onTodos = inputs.onTodos?.let { action -> { ctx.scope.launch { view.drawerOpen.value = false }; action() } },
        todoCount = inputs.todoCount,
        showTodos = inputs.showTodos,
        onOpenTodo = { id -> ctx.scope.launch { view.drawerOpen.value = false }; inputs.navigator.navigate(TodoDetailRoute(id)) },
        onOpenAgent = { key -> ctx.scope.launch { view.drawerOpen.value = false }; inputs.navigator.navigate(ChatRoute(key.machineId, key.sessionId, ConversationKind.Agent)) },
        found = prep.foundChats, searchPartial = prep.searchPartial,
        arranger = ctx.conversationArranger, arrangeScope = ctx.conversationWriteScope, onArrange = prep.beginArrange,
        groupController = ctx.groupController,
        spaces = ctx.spaces?.sidebar,
        onSpace = { slug -> ctx.scope.launch { view.drawerOpen.value = false }; ctx.openSpacePlace(slug) },
        onNewSpace = ctx.spacesApi?.let { { ctx.scope.launch { view.drawerOpen.value = false }; view.newSpaceOpen.value = true } },
        frontSpace = if (view.newSpaceOpen.value) SpacesModel.NEW else ctx.frontSpace,
        orthogonalPins = snapshot.conversationPinsOrthogonal,
    )
    ConversationHistoryDialogs(
        history, snapshot.conversations, ctx.scope,
        customizedTagFilters = snapshot.conversationTagFilters.customized,
        mainSession = snapshot.mainSession,
        builtInSupervisor = snapshot.backgroundSupervisor,
        deleteSupported = deleteSupported,
        onDeleted = { key -> if (ctx.active == key) ctx.openMain() },
        showDeleteDialog = false,
        onOpen = { ctx.openFromList(it); ctx.scope.launch { view.drawerOpen.value = false } },
        notice = { message -> assistantHistoryNotice(message, ctx.feedback, ctx.toast) },
        failure = { ctx.historyFailed(it) },
    )
}

@Composable
@NonRestartableComposable
private fun AssistantBodyPane(ctx: AssistantPageContext, headerActions: AssistantHeaderActions, wide: Boolean) {
    val inputs = ctx.inputs
    val active = ctx.active
    val hasComposer = active == null || !ctx.hasChat || inputs.demo
    val blankPage = active == null && !ctx.view.viewingMainQueue.value && !ctx.healthPage && !ctx.spacePage && !ctx.clearedPage
    val needsOverComposer = PersonaTheme.style == AppStyle.Glass
    val shellLines = if (needsOverComposer && blankPage && inputs.onOpenNeed != null) inputs.shellNeedsYou else emptyList()
    val needsFade = with(androidx.compose.ui.platform.LocalDensity.current) { NeedsFade.roundToPx() }
    CompositionLocalProvider(
        persona.feature.chat.LocalMainChatClear provides (if (ctx.clearedPage) persona.feature.chat.MainChatClear { _ -> } else null),
        persona.feature.chat.LocalChatSendFlight provides ctx.firstMessageFlight,
    ) {
        Box(
            Modifier.fillMaxSize()
                .then(if (shellLines.isEmpty()) Modifier else Modifier.onSizeChanged { ctx.needsRoom.pageSize(it) }),
        ) {
            JPage(
                title = ctx.assistantName,
                modifier = Modifier.fillMaxSize().imePadding(),
                topBar = { AssistantTopBar(ctx, headerActions, wide) },
                bottomBar = if (hasComposer) ({
                    CompositionLocalProvider(LocalSavedPromptDraftOwner provides savedPromptDraftOwner(ctx.managerChoice.hubId, ctx.managerChoice.shown)) {
                        AssistantBottomBar(ctx, shellLines, needsFade)
                    }
                }) else null,
                edges = !(active != null && ctx.hasChat),
                scrollEdgeStyle = ScrollEdgeStyle.Gradient,
            ) { padding ->
                AssistantMainBodyContent(ctx, padding, needsOverComposer, shellLines)
            }
            persona.feature.chat.ChatSendFlightOverlay(ctx.firstMessageFlight)
            persona.core.designsystem.JToastHost(
                ctx.toast,
                Modifier.align(Alignment.TopCenter).statusBarsPadding().padding(top = persona.core.designsystem.ToastTopBarClearance),
            )
        }
    }
}

@Composable
@NonRestartableComposable
private fun AssistantTopBar(ctx: AssistantPageContext, headerActions: AssistantHeaderActions, wide: Boolean) {
    val inputs = ctx.inputs
    val view = ctx.view
    val flags = ctx.flags
    val active = ctx.active
    CompositionLocalProvider(
        LocalRootLeading provides if (ctx.sharedSidebar == null) ({
            JPersonaButton(ctx.faceState, stringResource(R.string.assistant_conversation_list), {
                if (wide) view.sidebarVisible.value = !view.sidebarVisible.value else view.drawerOpen.value = true
            })
        }) else null,
    ) {
        JTopBar(
            title = assistantTopBarTitle(ctx.conversationIdentity, ctx.assistantName), subtitle = inputs.connectionLabel,
            titleBusy = !inputs.connectionLabel.isNullOrBlank(), onTitleClick = { flags.menu.value = true },
            actions = {
                val chatSpace = ctx.onSpaceChat
                val homeSpace = ctx.homeSpace
                if (chatSpace != null && active != null && ctx.spacesApi != null && !inputs.demo) {
                    ConversationCategoriesChip(active, ctx.spacesApi)
                }
                if (HeaderAction.Topics in headerActions.pinned) {
                    ConversationTopicsEntryButton(headerActions.topics, onClick = headerActions.actions.getValue(HeaderAction.Topics).onClick)
                }
                val swarmPresent = (ctx.swarmProbe as? persona.feature.chat.SwarmProbeState.Present)
                    ?.takeIf { !inputs.demo && inputs.swarmBoard != null }
                if (swarmPresent != null) {
                    persona.feature.chat.SwarmTopBarButton(
                        summary = swarmPresent.summary,
                        selected = ctx.swarmBoardFilter.value != null,
                        onClick = { ctx.swarmBoardFilter.value = persona.feature.chat.SwarmBoardFilter.All },
                    )
                }
                if (ctx.spacePage && ctx.spacesApi != null && ctx.spaces?.track(homeSpace.orEmpty())?.builtin == false) Box {
                    JIconButton(PersonaIcons.more, stringResource(R.string.assistant_spaces_actions), { flags.spaceMenu.value = true })
                    JMenu(flags.spaceMenu.value, { flags.spaceMenu.value = false }, listOf(
                        JAction(stringResource(R.string.assistant_spaces_md_edit), PersonaIcons.edit) {
                            flags.spaceMenu.value = false; view.spaceMdEditing.value = homeSpace
                        },
                        JAction(stringResource(R.string.assistant_spaces_archive), PersonaIcons.archive) {
                            flags.spaceMenu.value = false; view.spaceArchiving.value = homeSpace?.let { ctx.spaces.track(it) }
                        },
                    ))
                }
                for (action in headerActions.pinned) {
                    if (action == HeaderAction.Topics) continue
                    val item = headerActions.actions.getValue(action)
                    JIconButton(action.icon, item.label, item.onClick, enabled = item.enabled)
                }
                if (LocalHomeChrome.current == null) JIconButton(PhIcons.UserCircle, stringResource(R.string.assistant_profile), {
                    if (ctx.pageManagement != null) view.settingsOpen.value = true else view.info.value = AssistantInfo.Settings
                })
            },
        )
    }
}

private class AssistantHeaderActions(
    private val placement: ConversationHeaderPlacement,
    val topics: ConversationTopicsBadge,
    val actions: Map<HeaderAction, JAction>,
    room: Int,
) {
    val pinned = placement.pinned(actions.keys, room)
    fun inMore(action: HeaderAction) = action in actions && placement.inMore(action, pinned)
}

@Composable
private fun assistantHeaderActions(ctx: AssistantPageContext): AssistantHeaderActions {
    val placement = rememberConversationShell().header
    val topics = (ctx.topicsController?.state?.collectAsStateWithLifecycle()?.value ?: ConversationTopicsUiState.Hidden).toBadge()
    val health = ctx.onHealthChat || ctx.healthPage
    val inSpace = ctx.frontSpace.takeUnless { health }
    val showNew = health || inSpace != null || LocalHomeChrome.current?.showSwitch != false
    val views = persona.core.moduleapi.LocalModulePlaces.current
    val actions = buildMap {
        if (showNew) {
            put(HeaderAction.NewChat, JAction(
                stringResource(when {
                    health -> R.string.assistant_health_new
                    inSpace != null -> R.string.assistant_spaces_new_chat
                    else -> R.string.assistant_new_conversation
                }),
                HeaderAction.NewChat.icon,
                enabled = !ctx.composerState.sendState.sending.value && ctx.managers.offline == null &&
                    (ctx.active != null || ctx.view.viewingMainQueue.value),
            ) {
                if (health) ctx.startHealthConversation()
                else if (inSpace != null) ctx.startSpaceConversation(inSpace)
                else ctx.startNewConversation()
            })
        }
        if (topics.shown) {
            put(HeaderAction.Topics, JAction(stringResource(HeaderAction.Topics.label), HeaderAction.Topics.icon) {
                ctx.view.info.value = AssistantInfo.Session
            })
        }
        if (ctx.active != null) {
            put(HeaderAction.Overview, JAction(stringResource(R.string.assistant_info_session), HeaderAction.Overview.icon) {
                ctx.view.info.value = AssistantInfo.Session
            })
        }
        if (views.serves(persona.core.navigation.KnowledgeRoute::class)) {
            put(HeaderAction.Knowledge, JAction(stringResource(R.string.assistant_info_knowledge), HeaderAction.Knowledge.icon) {
                ctx.inputs.onKnowledge?.invoke() ?: run { ctx.view.info.value = AssistantInfo.Knowledge }
            })
        }
    }
    val swarmPresent = (ctx.swarmProbe as? persona.feature.chat.SwarmProbeState.Present)
        ?.takeIf { !ctx.inputs.demo && ctx.inputs.swarmBoard != null } != null
    val compactRoom = (2 - if (swarmPresent) 1 else 0).coerceAtLeast(1)
    val room = if (LocalWindowLayout.current.regular) actions.size else compactRoom
    return AssistantHeaderActions(placement, topics, actions, room)
}

@Composable
@NonRestartableComposable
private fun AssistantBottomBar(ctx: AssistantPageContext, shellLines: List<NeedsYouLine>, needsFade: Int) {
    val inputs = ctx.inputs
    val view = ctx.view
    val sendState = ctx.composerState.sendState
    val active = ctx.active
    val readinessPrep = ctx.readinessPreparation
    val blocking = readinessPrep.blocking
    val readiness = readinessPrep.readiness
    val mainReadiness = readinessPrep.controller
    val readinessOn = readinessPrep.enabled
    Box {
        if (shellLines.isNotEmpty()) NeedsBackdrop(NeedsFade, Modifier.matchParentSize())
        Column {
            blankPageStatusLine(
                active, view.viewingMainQueue.value, sendState.first.value, sendState.sending.value,
                sendState.clientId.value, ctx.mainReceipts,
            )?.let { StatusLine(it) }
            if (active == null && !view.viewingMainQueue.value) {
                val cardModifier = (if (shellLines.isEmpty()) Modifier else Modifier.onSizeChanged { ctx.needsRoom.above = it.height })
                    .padding(horizontal = pagePadding).padding(bottom = Tokens.Space.s)
                if (shellLines.isNotEmpty() && blocking == null && !(mainReadiness.chatOnly && readinessOn)) {
                    SideEffect { ctx.needsRoom.above = 0 }
                }
                if (blocking != null) ReadinessStepCard(
                    blocking, { ctx.runReadinessAction(it) }, cardModifier,
                    busy = ReadinessActionId.TestAssistant.takeIf { mainReadiness.probing },
                    note = readiness?.probe?.let { probe ->
                        if (probe.ok) stringResource(persona.core.designsystem.R.string.designsystem_readiness_probe_ok, probe.answer.orEmpty())
                        else stringResource(persona.core.designsystem.R.string.designsystem_readiness_probe_failed, probe.error.orEmpty())
                    },
                )
                else if (mainReadiness.chatOnly && readinessOn) JNotice(
                    stringResource(persona.core.designsystem.R.string.designsystem_readiness_chat_only), cardModifier,
                    actionLabel = stringResource(ReadinessActionId.AddComputer.label),
                    onAction = { ctx.runReadinessAction(ReadinessActionId.AddComputer) },
                )
            }
            if (shellLines.isNotEmpty()) NeedsStepAside(ctx.flags.mentionOpen.value, Modifier.testTag("shell-needs-aside")) {
                ShellNeedsYou(shellLines, { ctx.needsRoom.height(needsFade) }, requireNotNull(inputs.onOpenNeed), onMore = { more ->
                    if (more.opensAgents) inputs.navigator.selectTab(AppTab.Agents)
                    else inputs.onOpenInbox?.invoke() ?: inputs.navigator.navigate(InboxRoute)
                }, Modifier.padding(horizontal = Tokens.Space.m))
            }
            AssistantBottomComposer(ctx, shellLines)
        }
    }
}

@Composable
@NonRestartableComposable
private fun AssistantBottomComposer(ctx: AssistantPageContext, shellLines: List<NeedsYouLine>) {
    val inputs = ctx.inputs
    val view = ctx.view
    val composerState = ctx.composerState
    val composer = composerState.composer
    val draftError = composerState.draftError
    val draftReady = composerState.draftReady
    val sendState = composerState.sendState
    val sending = sendState.sending.value
    val firstMessage = sendState.first.value
    var starterLauncher by sendState.launcher
    var starterModel by sendState.model
    var starterEffort by sendState.effort
    var starterServiceTier by sendState.serviceTier
    var starterStarted by sendState.started
    val active = ctx.active
    val blocking = ctx.readinessPreparation.blocking
    draftError?.let {
        JNotice(
            androidx.compose.ui.res.stringResource(it),
            (if (shellLines.isEmpty()) Modifier else Modifier.onSizeChanged { ctx.needsRoom.below = it.height })
                .padding(horizontal = pagePadding),
            status = Status.NeedsYou,
        )
    }
    if (shellLines.isNotEmpty() && draftError == null) SideEffect { ctx.needsRoom.below = 0 }
    if (shellLines.isNotEmpty()) Spacer(Modifier.fillMaxWidth().onGloballyPositioned {
        ctx.needsRoom.composerAt(it.positionInRoot().y.roundToInt())
    })
    val uploadTarget = active ?: ctx.snapshot.mainSession
        ?: SessionKey(view.assistantMachine.value, PendingMainConversation.sessionId)
    val mentionMachine = persona.core.contracts.GroupKeys.raw(uploadTarget.machineId)
    val folders = remember(inputs.mentionFiles, mentionMachine) {
        inputs.mentionFiles?.takeIf { mentionMachine.isNotBlank() }?.let { files ->
            MentionFolders { dir, cwd -> files.directory(mentionMachine, cwd, dir).entries }
        }
    }
    val roleApi = ctx.pageManagement?.takeIf { ctx.snapshot.collaborationRoles == true && !inputs.demo }
    val roles = remember(roleApi) { roleApi?.let { api -> MentionRoles { api.modelRoles().roles } } }
    val untitledDirection = stringResource(persona.feature.chat.R.string.chat_mention_direction_untitled)
    val mentionSessions = if (ctx.mentionsHere) inputs.mentionSessions?.collectAsStateWithLifecycle()?.value else null
    val mentionDirections = remember(ctx.snapshot, mentionSessions, ctx.managerChoice.shown, untitledDirection) {
        if (mentionSessions == null) emptyList()
        else ctx.snapshot.directionMentions(
            liveSessions = mentionSessions,
            current = null,
            untitled = untitledDirection,
            expectedManager = ctx.managerChoice.shown,
        )
    }
    val mentions = mentionSessions?.let { starterMentionSource(it, folders, roles, directions = mentionDirections) }
    val homeForwards = if (active == null) persona.feature.chat.ForwardPlacements.home else emptyList()
    val homePhotoHandoffs = if (active == null) persona.feature.chat.ForwardPlacements.homePhotoHandoffs() else emptyMap()
    val assistantImageLimits = persona.core.designsystem.LocalHubImageLimits.current.forAgent(null)
    val assistantComposerService = inputs.composerService?.takeIf {
        uploadTarget.machineId.isNotBlank() && !ctx.healthPage && !ctx.spacePage
    }
    LaunchedEffect(homeForwards, composer, homePhotoHandoffs, composer.attachments.map { it.id }, assistantImageLimits) {
        if (homeForwards.isEmpty()) return@LaunchedEffect
        val present = composer.attachments.mapTo(mutableSetOf()) { it.id }
        val pending = homePhotoHandoffs.mapValues { (_, handoff) ->
            handoff.copy(attachments = handoff.attachments.filterNot { it.id in present })
        }
        val rejected = persona.feature.chat.attachForwardedPhotos(
            ctx.context, composer, pending.values.toList(),
            limits = assistantImageLimits, canSpill = assistantComposerService != null,
            onNotice = { message ->
                if (ctx.feedback?.notice(message) != true) ctx.toast.show(persona.core.designsystem.FeedbackNotice(message))
            },
        )
        val lost = pending.values.sumOf { it.lost } + rejected.size
        if (lost > 0) {
            val message = persona.feature.chat.forwardedPhotoNotice(ctx.resources, lost)
            if (ctx.feedback?.notice(message) != true) ctx.toast.show(persona.core.designsystem.FeedbackNotice(message))
        }
        if (rejected.isNotEmpty() || pending.values.any { it.lost > 0 }) {
            persona.feature.chat.ForwardPlacements.finishHomePhotoHandoffs(rejected.mapTo(mutableSetOf()) { it.id })
        }
    }
    val pendingAssist by persona.feature.chat.AssistDraftBus.pending.collectAsStateWithLifecycle()
    LaunchedEffect(pendingAssist, active, composer, composer.draftLoaded, draftReady, assistantImageLimits) {
        if (active != null && ctx.hasChat && !inputs.demo) return@LaunchedEffect
        val draft = pendingAssist ?: return@LaunchedEffect
        if (draft.target != persona.feature.chat.AssistDraftTarget.Starter || !draft.hasUnappliedContent) return@LaunchedEffect
        if (!draftReady || !composer.draftLoaded) return@LaunchedEffect
        val result = persona.feature.chat.applyAssistDraft(
            context = ctx.context,
            composer = composer,
            draft = draft,
            bus = persona.feature.chat.AssistDraftBus,
            existingContextIds = persona.feature.chat.ForwardPlacements.home.mapTo(mutableSetOf()) { it.id },
            onContext = { ref ->
                if (ctx.active == null) persona.feature.chat.ForwardPlacements.home =
                    persona.feature.chat.ForwardPlacements.home + ref
            },
            limits = assistantImageLimits,
            onPhotoLimit = {
                val message = ctx.resources.getString(
                    persona.feature.chat.R.string.chat_composer_photo_limit,
                    assistantImageLimits.perMessage,
                )
                if (ctx.feedback?.notice(message) != true) ctx.toast.show(persona.core.designsystem.FeedbackNotice(message))
            },
        )
        if (result.screenshotAdded || result.contextAdded) {
            composer.focusRequest++
        }
    }
    val starterQuotes = ctx.starterQuotes
    val homeSpace = ctx.homeSpace
    val isNewChatStarter = active == null && !view.viewingMainQueue.value && !ctx.healthPage && !ctx.spacePage && !inputs.demo
    val starterOnline = inputs.hubOnline && ctx.managers.offline == null &&
        inputs.connection in setOf(null, persona.core.contracts.api.ConnectionState.Online)
    val starterCanStart = isNewChatStarter && starterOnline && draftReady && !sending &&
        firstMessage == null && blocking == null
    val starterAction = rememberAndRenderStarterSlot(
        activeStarter = isNewChatStarter,
        canStart = starterCanStart,
        assistantName = ctx.assistantName,
        startsMain = view.newChat.value == null,
        callError = ctx.flags.starterCallError.value,
        onDismissError = { ctx.flags.starterCallError.value = null },
        onHeldChanged = { ctx.flags.starterHeld.value = it },
        openConversation = { wanted -> ctx.openEmptyForStarter(wanted) },
    )
    val starterHeld = ctx.flags.starterHeld.value
    LargeWindowComposer(
        uploadTarget, composer, working = false, sending = sending || !draftReady,
        canClear = false, service = assistantComposerService,
        imageLimits = assistantImageLimits,
        uploadDestination = if (ctx.onHealthChat) "health" else null,
        upload = inputs.composerUpload,
        onSend = { ctx.submit() }, onCommand = { composer.insert(it, composer.focused) },
        onNotice = { message ->
            if (ctx.feedback?.notice(message) != true) ctx.toast.show(persona.core.designsystem.FeedbackNotice(message))
        },
        enabled = draftReady && !sending && !starterHeld && ctx.managers.offline == null && !(active == null && firstMessage != null),
        placeholder = ctx.managers.offline ?: if (ctx.healthPage) stringResource(R.string.assistant_health_placeholder)
        else if (ctx.spacePage) stringResource(
            R.string.assistant_spaces_ask_placeholder,
            homeSpace?.let { ctx.spaces?.track(it)?.name } ?: homeSpace.orEmpty(),
        )
        else stringResource(R.string.assistant_composer_placeholder, ctx.assistantName),
        blockedLabel = blocking?.takeIf { active == null }?.let { stringResource(blockedSendLabel(it)) },
        onBlocked = { blocking?.primaryAction()?.let { ctx.runReadinessAction(it) } },
        extraContent = starterQuotes.isNotEmpty() || homeForwards.isNotEmpty(), assistantChat = true,
        mentions = mentions, onMention = ctx.starterMentions::add,
        onMentionOpen = { ctx.flags.mentionOpen.value = it },
        modelPill = if (active == null && !ctx.healthPage && !ctx.spacePage &&
            ctx.pageManagement != null && inputs.startConversationWith != null && !inputs.demo) ({ width ->
            persona.feature.chat.PersonaModelPill(
                null, view.assistantMachine.value, ctx.pageManagement, width,
                pagePick = starterLauncher?.let { persona.core.contracts.ModelPick(it, starterModel, starterEffort) },
                onPagePick = { pick ->
                    if (pick?.launcher != starterLauncher) starterServiceTier = null
                    if (pick?.launcher != starterLauncher || pick?.model != starterModel || pick?.effort != starterEffort) starterStarted = null
                    starterLauncher = pick?.launcher; starterModel = pick?.model; starterEffort = pick?.effort
                },
                onNotice = { message ->
                    if (ctx.feedback?.notice(message) != true) ctx.toast.show(persona.core.designsystem.FeedbackNotice(message))
                },
                enabled = !sending && !starterHeld,
                pageServiceTier = starterServiceTier,
                onPageServiceTier = { tier ->
                    if (tier != starterServiceTier) starterStarted = null
                    starterServiceTier = tier
                },
                startSpeedSupported = inputs.startConversationWithServiceTier != null,
            )
        }) else null,
        accessory = if (homeForwards.isNotEmpty() || starterQuotes.isNotEmpty()) ({
            persona.feature.chat.ForwardComposerCards(homeForwards) { removed ->
                persona.feature.chat.ForwardPlacements.home = persona.feature.chat.ForwardPlacements.home - removed.toSet()
            }
            if (starterQuotes.isNotEmpty()) StarterQuoteCards(ctx.starterMentions)
        }) else null,
        trailingAction = starterAction,
    )
}

@Composable
@NonRestartableComposable
private fun AssistantMainBodyContent(
    ctx: AssistantPageContext,
    padding: PaddingValues,
    needsOverComposer: Boolean,
    shellLines: List<NeedsYouLine>,
) {
    val inputs = ctx.inputs
    val view = ctx.view
    val active = ctx.active
    val sending = ctx.composerState.sendState.sending.value
    val firstMessage = ctx.composerState.sendState.first.value
    val homeSpace = ctx.homeSpace
    if (active != null && ctx.hasChat) {
        val identity = ctx.conversationIdentity
        val banner = identity as? AssistantConversationIdentity.Banner
        val hasTopBanner = inputs.demo || banner != null
        val canReturnToMain = canReturnToMainConversation(active, ctx.snapshot.mainSession, ctx.mainMessages.isNotEmpty())
        val chatPlaceholder = (identity as? AssistantConversationIdentity.PinnedLeader)?.let { leader ->
            stringResource(R.string.assistant_leader_composer_placeholder, leader.title)
        }
        val host = ChromeInsets(bottom = padding.calculateBottomPadding(), handlesNavigationBar = true)
        Column(Modifier.fillMaxSize().then(if (hasTopBanner) Modifier.padding(top = padding.calculateTopPadding()) else Modifier)) {
            if (inputs.demo) AssistantDemoNotice()
            if (banner != null) AssistantConversationIdentityBar(
                identity = banner,
                onBackToMain = if (canReturnToMain) ({ ctx.openMain() }) else null,
            )
            Box(Modifier.weight(1f)) {
                CompositionLocalProvider(LocalChromeInsets provides if (hasTopBanner) host else host.copy(top = padding.calculateTopPadding())) {
                    CompositionLocalProvider(
                        persona.feature.chat.LocalNewMainChat provides
                            (if (ctx.onMain && ctx.mainActions.newMain) ({ ctx.mainConversation.newMainOpen = true }) else null),
                        persona.feature.chat.LocalMainChatClear provides (if (ctx.onMain && ctx.mainActions.clear) ctx.mainChatClear else null),
                        persona.feature.chat.LocalMainChatGuidance provides ctx.readinessPreparation.guidance,
                        persona.feature.chat.LocalMainChatBlocked provides (ctx.readinessPreparation.blocking != null),
                        persona.feature.chat.LocalComposerFocusAsk provides ctx.focusAsk,
                        persona.feature.chat.LocalAssistantChatPlaceholder provides chatPlaceholder,
                    ) {
                        if (inputs.assistantChatContent != null) inputs.assistantChatContent.invoke(
                            active, AssistantChatOptions(
                                readOnlyNote = ctx.managers.offline, healthChat = ctx.onHealthChat,
                                onLatestItemChanged = ctx.onLatestItemChanged,
                            ),
                        )
                        else inputs.chatContent?.invoke(active)
                    }
                }
                ctx.mainConversation.compaction.line?.let { line ->
                    CompactionStatusLine(
                        line,
                        onDismiss = { ctx.mainConversation.compaction = ctx.mainConversation.compaction.dismissed() },
                        modifier = Modifier.align(Alignment.TopCenter)
                            .then(if (hasTopBanner) Modifier else Modifier.padding(top = padding.calculateTopPadding())),
                    )
                }
            }
        }
    } else if (view.viewingMainQueue.value || (active != null && !ctx.hasChat)) {
        val visible = if (active != null) ctx.outbox.filter { it.session == active } else ctx.mainMessages
        val readinessPrep = ctx.readinessPreparation
        AssistantPendingConversation(
            visible, ctx.snapshot.conversations.firstOrNull { it.key == active },
            Modifier.fillMaxSize(), contentPadding = padding, demo = inputs.demo,
            receipts = if (active != null) ctx.receivedSendReceipts.filter { it.session == active } else ctx.mainReceipts,
            emptyDetail = ctx.managers.offlineEmpty,
            onRefusal = { action -> ctx.runReadinessAction(action) },
            onRetry = { message ->
                ctx.scope.launch {
                    if (readinessPrep.enabled) readinessPrep.controller.refresh()
                    val missing = readinessPrep.controller.blocking.takeIf { readinessPrep.enabled }
                    if (missing != null) missing.primaryAction()?.let { ctx.runReadinessAction(it) }
                    else assistantAttempt {
                        (inputs.mainConversationSender as? MessageSender ?: inputs.messageSender).retry(message.clientMessageId)
                    }
                }
            },
        )
    } else if (firstMessage != null) {
        FirstMessagePending(
            firstMessage, padding, busy = sending,
            onResend = { ctx.composerState.sendState.first.value?.let { ctx.submit(resend = it) } },
            onDelete = { ctx.deleteFirst() },
        )
    } else if (ctx.clearedPage) {
        Box(Modifier.fillMaxSize().padding(padding).testTag("main-cleared"))
    } else if (ctx.healthPage) {
        HealthHome(view.healthChats.value, contentPadding = padding, onOpen = { ctx.openConversation(it) }, onCopy = { ctx.copyId(it) })
    } else if (homeSpace != null) {
        val track = ctx.spaces?.track(homeSpace)
        SpaceHome(
            track, homeSpace, view.spaceChats.value[homeSpace], loadFailed = homeSpace in view.spaceFailed.value,
            api = ctx.spacesApi, latestMd = view.spaceMdSaved.value?.takeIf { it.first == homeSpace }?.second,
            contentPadding = padding, onOpen = { ctx.openConversation(it) }, onCopy = { ctx.copyId(it) },
            onEdit = if (track?.builtin == false && ctx.spacesApi != null) ({ view.spaceMdEditing.value = homeSpace }) else null,
        )
    } else {
        val readinessPrep = ctx.readinessPreparation
        val composer = ctx.composerState.composer
        NewChatPage(
            enabled = !sending && !ctx.flags.starterHeld.value && ctx.composerState.draftReady && composer.ready,
            machines = inputs.machines, usageHistory = ctx.usageApi,
            onOpenUsage = { inputs.navigator.navigate(UsageCalendarRoute) },
            phoneToolsAvailable = inputs.phoneToolsAvailable, contentPadding = padding, demo = inputs.demo,
            setup = readinessPrep.blocking != null, startsMain = view.newChat.value == null,
            hubSuggestions = readinessPrep.readiness?.suggestions?.takeIf { it.isNotEmpty() },
            onLocalSuggestion = { ctx.flags.readinessHelp.value = persona.core.designsystem.ReadinessHelp.ofSuggestion(it) },
            onSuggestion = {
                composer.value = androidx.compose.ui.text.input.TextFieldValue(it, androidx.compose.ui.text.TextRange(it.length))
                ctx.submit()
            },
            needsYou = if (!inputs.needsYou.isEmpty) inputs.needsYou else needsYouFromLines(inputs.shellNeedsYou),
            onNeed = inputs.onOpenNeed.takeUnless { needsOverComposer },
            onMore = inputs.onOpenInbox ?: { inputs.navigator.navigate(InboxRoute) },
            room = ctx.needsRoom.takeIf { shellLines.isNotEmpty() },
        )
    }
}

@Composable
@NonRestartableComposable
private fun AssistantOverlaysAndDialogs(ctx: AssistantPageContext, headerActions: AssistantHeaderActions) {
    val inputs = ctx.inputs
    val view = ctx.view
    val flags = ctx.flags
    val pageManagement = ctx.pageManagement
    LaunchedEffect(flags.menu.value, pageManagement) {
        if (flags.menu.value && !inputs.demo) {
            pageManagement?.let { api -> assistantAttempt { api.config() }.onSuccess { view.menuConfig.value = it } }
        }
    }
    LaunchedEffect(ctx.active, inputs.agentShares) {
        flags.sharing.value = null
    }
    LaunchedEffect(ctx.active, pageManagement) {
        flags.projectSession.value = null
    }
    val openConnectionDetails = persona.core.designsystem.rememberConnectionDetails(
        inputs.connection ?: persona.core.contracts.api.ConnectionState.Online,
        { inputs.navigator.navigate(persona.core.navigation.ConnectionSettingsRoute) },
    )
    val deleteSupported = pageManagement != null && !inputs.demo && ConversationDeleteFeature in LocalHubFeatures.current
    if (flags.menu.value) {
        val shown = ctx.active?.let { key -> ctx.snapshot.conversations.firstOrNull { it.key == key } }
        val canDeleteActive = shown != null && conversationDeleteAllowed(
            shown, deleteSupported, ctx.snapshot.mainSession, ctx.snapshot.backgroundSupervisor,
        )
        val projectSupported = pageManagement != null && !inputs.demo
        val canProjectActive = conversationProjectAllowed(
            shown, projectSupported, ctx.snapshot.mainSession, ctx.snapshot.backgroundSupervisor,
        )
        val shareProvider = inputs.agentShares
        val shareFailure = stringResource(persona.feature.chat.R.string.chat_agent_share_authority)
        val shareManager = shown?.manager?.takeIf(String::isNotBlank)
            ?: ctx.snapshot.managerId.takeIf(String::isNotBlank)
            ?: ctx.managerChoice.shown.takeIf(String::isNotBlank)
            ?: ctx.managerChoice.defaultId.takeIf(String::isNotBlank)
        val activeKey = ctx.active
        val shareEnabled = inputs.hubOnline && inputs.connection in setOf(null, persona.core.contracts.api.ConnectionState.Online)
        val onShare: (() -> Unit)? = if (activeKey != null && !inputs.demo && shareProvider != null && shareManager != null) {
            {
                try {
                    flags.sharing.value = shareProvider.forSession(
                        activeKey,
                        shareManager,
                        persona.core.contracts.api.ShareTargetKind.Assistant,
                    )
                } catch (_: Exception) {
                    ctx.say(shareFailure)
                }
            }
        } else {
            null
        }
        AssistantTitleMenu(
            ctx.assistantName, inputs.hubGroup, ctx.active, ctx.onMain, ctx.snapshot,
            view.assistantMachine.value, inputs.machines, view.menuConfig.value,
            inputs.composerService, inputs.demo, inputs.connection, ctx.mainActions, inputs.moduleActions,
            ctx.mainConversation, ctx.copy, ctx.scope,
            onDismiss = { flags.menu.value = false },
            onKnowledge = headerActions.actions[HeaderAction.Knowledge]?.takeIf { headerActions.inMore(HeaderAction.Knowledge) }?.onClick,
            onDetails = { if (pageManagement != null) view.settingsOpen.value = true else view.info.value = AssistantInfo.Settings },
            onInfo = { view.info.value = it },
            onOpenConversation = { ctx.openConversation(it) },
            onCopyId = { ctx.copyId(it) },
            onCopyDiagnostics = { ctx.copyDiagnostics(it) },
            onCompact = { ctx.compactConversation() },
            onClear = { ctx.clearMain() },
            onNotice = { ctx.say(it) },
            onConnectionDetails = openConnectionDetails,
            canDelete = canDeleteActive,
            onDelete = if (deleteSupported) ctx.history::requestDelete else null,
            canProject = canProjectActive,
            onProject = if (canProjectActive && activeKey != null) ({ flags.projectSession.value = activeKey }) else null,
            showSessionInfo = headerActions.inMore(HeaderAction.Overview),
            onShare = onShare,
            shareEnabled = shareEnabled,
            onDeveloper = { flags.developerMenu.value = true },
            extraActions = listOf(HeaderAction.NewChat, HeaderAction.Topics).filter(headerActions::inMore).map(headerActions.actions::getValue),
        )
    }
    if (flags.developerMenu.value) {
        AssistantDeveloperMenu(
            active = ctx.active,
            onMain = ctx.onMain,
            snapshot = ctx.snapshot,
            assistantMachine = view.assistantMachine.value,
            machines = inputs.machines,
            menuConfig = view.menuConfig.value,
            mainActions = ctx.mainActions,
            mainConversation = ctx.mainConversation,
            copy = ctx.copy,
            showSessionInfo = headerActions.inMore(HeaderAction.Overview),
            onDismiss = { flags.developerMenu.value = false },
            onInfo = { view.info.value = it },
            onCopyId = { ctx.copyId(it) },
            onCopyDiagnostics = { ctx.copyDiagnostics(it) },
            onCompact = { ctx.compactConversation() },
        )
    }
    flags.sharing.value?.let { api ->
        ctx.active?.let { key ->
            val words = conversationWords()
            val mainTitle = ctx.assistantName.trim().ifEmpty { stringResource(R.string.assistant_main_chat) }
            val titleText = assistantShareTitle(
                active = key,
                onMain = ctx.onMain,
                snapshot = ctx.snapshot,
                words = words,
                mainTitle = mainTitle,
            )
            val machineName = inputs.machines.firstOrNull { it.id == key.machineId }?.displayName.orEmpty()
            persona.feature.chat.AgentShareSheet(
                session = key,
                api = api,
                onDismiss = { flags.sharing.value = null },
                title = titleText,
                computerName = machineName,
            )
        }
    }
    flags.projectSession.value?.let { targetSession ->
        if (pageManagement != null) {
            val knowledgeRepo = inputs.knowledge?.current?.collectAsStateWithLifecycle()?.value
            ConversationProjectDialog(
                session = targetSession,
                management = pageManagement,
                knowledge = knowledgeRepo,
                managerId = ctx.managerChoice.shown,
                onDismiss = { flags.projectSession.value = null },
                onSaved = { _, notice ->
                    flags.projectSession.value = null
                    ctx.say(notice)
                },
            )
        }
    }
    AssistantPageDialogs(
        mainConversation = ctx.mainConversation,
        locale = ctx.locale,
        onNewMain = { ctx.newMain() },
        mainClearAsk = flags.mainClearAsk.value,
        onMainClearDismiss = { flags.mainClearAsk.value = null },
        ending = flags.ending.value,
        endingBusy = flags.endingBusy.value,
        pageManagement = pageManagement,
        scope = ctx.scope,
        onEndingBusy = { flags.endingBusy.value = it },
        onEndingDismiss = { flags.ending.value = null },
        onEnded = { view.ended.value = view.ended.value + it },
        active = ctx.active,
        onOpenMain = { ctx.openMain() },
        onRefresh = { ctx.scope.launch { assistantAttempt { inputs.repository.refresh() } } },
        onEndFailure = {
            val failed = ctx.resources.getString(R.string.assistant_end_failed)
            if (ctx.feedback?.notice(failed, persona.core.designsystem.FeedbackStyle.Error) != true) {
                ctx.toast.show(persona.core.designsystem.FeedbackNotice(failed, style = persona.core.designsystem.FeedbackStyle.Error))
            }
        },
        leaderConfirm = flags.leaderConfirm.value,
        directionNames = ctx.snapshot.directionNames,
        words = ctx.words,
        onLeaderDismiss = { flags.leaderConfirm.value = null },
        onDirectionAction = { action ->
            flags.leaderConfirm.value = null
            when (action) {
                is DirectionActionConfirm.Make, is DirectionActionConfirm.End -> ctx.setLeader(action.session)
                is DirectionActionConfirm.EndAndPin -> ctx.endDirectionAndPin(action.session)
            }
        },
        readinessHelp = flags.readinessHelp.value,
        readinessMachine = ctx.readinessPreparation.readiness?.machine?.name,
        onReadinessDismiss = { flags.readinessHelp.value = null },
        onReadinessAction = { ctx.runReadinessAction(it) },
        info = view.info.value, demo = inputs.demo, topicsController = ctx.topicsController,
        onOpenTodo = { id -> inputs.navigator.navigate(TodoDetailRoute(id)) },
        swarmProbe = ctx.swarmProbe,
        onOpenSwarmBoard = if (inputs.swarmBoard != null) ({ filter ->
            view.info.value = null
            ctx.swarmBoardFilter.value = filter
        }) else null,
        onOpenWorkerSession = { workerKey ->
            view.info.value = null
            inputs.navigator.navigate(ChatRoute(workerKey.machineId, workerKey.sessionId, ConversationKind.Agent))
        },
        onInfoDismiss = { view.info.value = null },
    )
    val openSwarmFilter = ctx.swarmBoardFilter.value
    val openSwarmApi = inputs.swarmBoard
    val openSwarmTarget = ctx.swarmTarget
    if (openSwarmFilter != null && openSwarmApi != null && openSwarmTarget != null) {
        persona.feature.chat.LiveSwarmBoardSheet(
            target = openSwarmTarget,
            api = openSwarmApi,
            initialFilter = openSwarmFilter,
            fallbackMachineId = ctx.active?.machineId,
            currentSessionKey = ctx.active,
            onOpenWorkerSession = { workerKey ->
                inputs.navigator.navigate(ChatRoute(workerKey.machineId, workerKey.sessionId, ConversationKind.Agent))
            },
            onDismiss = { ctx.swarmBoardFilter.value = null },
        )
    }
    DirectionMembershipSheet(
        session = flags.directionMembership.value,
        snapshot = ctx.snapshot,
        words = ctx.words,
        onDismiss = { flags.directionMembership.value = null },
        onMakeDirection = { ctx.setLeader(it) },
        onEndDirection = { ctx.setLeader(it) },
        onFileToDirection = { session, directionId, directionName ->
            ctx.fileToDirection(session, directionId, directionName)
        },
    )
    LeaderArchiveConfirmDialog(
        pending = flags.leaderArchiveConfirm.value,
        snapshot = ctx.snapshot,
        archiving = view.archived.value,
        words = ctx.words,
        enabled = pageManagement != null && !inputs.demo,
        active = ctx.active,
        scopeKey = pageManagement,
        drawerOpen = view.drawerOpen.value,
        sidebarVisible = view.sidebarVisible.value,
        onDismiss = { flags.leaderArchiveConfirm.value = null },
        onConfirm = { session ->
            if (flags.leaderArchiveConfirm.value?.key == session.key) {
                flags.leaderArchiveConfirm.value = null
                ctx.archive(session)
            }
        },
    )
    if (view.newSpaceOpen.value && ctx.spacesApi != null) NewSpaceSheet(
        ctx.spacesApi, taken = ctx.spaces?.tracks.orEmpty().map { it.slug },
        onDismiss = { view.newSpaceOpen.value = false },
    ) { created ->
        ctx.spaces?.note(created)
        view.newSpaceOpen.value = false
        ctx.startSpaceConversation(created.slug)
    }
    view.spaceMdEditing.value?.let { slug ->
        if (ctx.spacesApi != null) SpaceMdEditor(
            slug, ctx.spacesApi, onDismiss = { view.spaceMdEditing.value = null },
        ) { saved -> view.spaceMdSaved.value = slug to saved }
    }
    view.spaceArchiving.value?.let { track ->
        JDialog(
            onDismiss = { if (!flags.spaceArchiveBusy.value) view.spaceArchiving.value = null },
            title = stringResource(R.string.assistant_spaces_archive_title, track.name),
            text = stringResource(R.string.assistant_spaces_archive_body),
            confirmEnabled = !flags.spaceArchiveBusy.value,
            confirm = stringResource(R.string.assistant_spaces_archive) to { ctx.archiveSpace(track) },
            dismiss = stringResource(R.string.assistant_spaces_cancel) to {
                if (!flags.spaceArchiveBusy.value) view.spaceArchiving.value = null
            },
        )
    }
    ConversationDeleteDialogHost(
        history = ctx.history,
        conversations = ctx.snapshot.conversations,
        scope = ctx.scope,
        mainSession = ctx.snapshot.mainSession,
        builtInSupervisor = ctx.snapshot.backgroundSupervisor,
        deleteSupported = deleteSupported,
        onDeleted = { key -> if (ctx.active == key) ctx.openMain() },
        notice = { message -> assistantHistoryNotice(message, ctx.feedback, ctx.toast) },
    )
}

@Composable
private fun AssistantManagement(management: AssistantManagement?, hubId: String?, manager: String?) =
    remember(management, hubId, manager) { management?.forManager(manager.orEmpty()) }

@Composable
private fun AssistantSpacesApi(management: AssistantManagement?, hubId: String?) =
    remember(management, hubId) { management?.forManager(null) }

@Composable
private fun AssistantOpenKeys(conversations: List<Session>, deleted: Set<SessionKey> = emptySet()) =
    remember(conversations, deleted) { openKeys(conversations.filterNot { it.deleted || it.key in deleted }) }

@Composable
private fun AssistantActiveState(active: SessionKey?) = rememberUpdatedState(active)

@Composable
private fun AssistantMainState(main: SessionKey?) = rememberUpdatedState(main)

@Composable
private fun AssistantPageDialogs(
    mainConversation: MainConversationController,
    locale: java.util.Locale,
    onNewMain: () -> Unit,
    mainClearAsk: (() -> Unit)?,
    onMainClearDismiss: () -> Unit,
    ending: Session?,
    endingBusy: Boolean,
    pageManagement: AssistantManagement?,
    scope: CoroutineScope,
    onEndingBusy: (Boolean) -> Unit,
    onEndingDismiss: () -> Unit,
    onEnded: (SessionKey) -> Unit,
    active: SessionKey?,
    onOpenMain: () -> Unit,
    onRefresh: () -> Unit,
    onEndFailure: () -> Unit,
    leaderConfirm: DirectionActionConfirm?,
    directionNames: Map<String, String>,
    words: ConversationWords,
    onLeaderDismiss: () -> Unit,
    onDirectionAction: (DirectionActionConfirm) -> Unit,
    readinessHelp: persona.core.designsystem.ReadinessHelp?,
    readinessMachine: String?,
    onReadinessDismiss: () -> Unit,
    onReadinessAction: (ReadinessActionId) -> Unit,
    info: AssistantInfo?,
    demo: Boolean,
    topicsController: persona.feature.chat.ConversationTopicsController? = null,
    onOpenTodo: ((String) -> Unit)? = null,
    swarmProbe: persona.feature.chat.SwarmProbeState = persona.feature.chat.SwarmProbeState.Hidden,
    onOpenSwarmBoard: ((persona.feature.chat.SwarmBoardFilter) -> Unit)? = null,
    onOpenWorkerSession: ((SessionKey) -> Unit)? = null,
    onInfoDismiss: () -> Unit,
) {
    if (mainConversation.newMainOpen) {
        JDialog(onDismiss = { if (!mainConversation.newMainBusy) mainConversation.newMainOpen = false }, title = stringResource(R.string.assistant_new_main_title),
            text = newMainText(androidx.compose.ui.platform.LocalResources.current, java.time.LocalDate.now(), locale), confirmEnabled = !mainConversation.newMainBusy,
            confirm = stringResource(R.string.assistant_create) to onNewMain,
            dismiss = stringResource(R.string.assistant_cancel) to { if (!mainConversation.newMainBusy) mainConversation.newMainOpen = false }) {
            JSwitchRow(stringResource(R.string.assistant_carry_summary), mainConversation.carrySummary.value, { mainConversation.carrySummary.value = it },
                subtitle = stringResource(R.string.assistant_carry_summary_hint),
                enabled = !mainConversation.newMainBusy)
        }
    }
    mainClearAsk?.let { accepted ->
        JDialog(
            onDismiss = onMainClearDismiss,
            title = stringResource(persona.feature.chat.R.string.chat_composer_clear_title),
            text = stringResource(R.string.assistant_clear_confirm_body),
            confirm = stringResource(R.string.assistant_clear_context) to {
                onMainClearDismiss()
                accepted()
            },
            destructive = true,
            confirmEnabled = !mainConversation.clearBusy,
        )
    }
    ending?.let { session ->
        JDialog(onDismiss = { if (!endingBusy) onEndingDismiss() }, title = stringResource(R.string.assistant_end_title),
            text = stringResource(R.string.assistant_end_text, session.conversationTitle(words)),
            destructive = true, confirmEnabled = !endingBusy,
            confirm = stringResource(R.string.assistant_end) to {
                onEndingBusy(true)
                scope.launch {
                    try {
                        requireNotNull(pageManagement).endConversation(session.key)
                        onEnded(session.key)
                        onEndingDismiss()
                        if (active == session.key) onOpenMain()
                        onRefresh()
                    } catch (cancelled: CancellationException) { throw cancelled }
                    catch (_: Exception) { onEndFailure() }
                    finally { onEndingBusy(false) }
                }
            }, dismiss = stringResource(R.string.assistant_cancel) to { if (!endingBusy) onEndingDismiss() })
    }
    DirectionActionConfirmDialog(
        pending = leaderConfirm,
        directionNames = directionNames,
        words = words,
        busy = false,
        onDismiss = onLeaderDismiss,
        onConfirm = onDirectionAction,
    )
    readinessHelp?.let { help ->
        ReadinessHelpDialog(help, readinessMachine, onDismiss = onReadinessDismiss, onAction = onReadinessAction)
    }
    // An open conversation's "Session info" also lists what it was always allowed (#890); the rest explain in a dialog.
    val infoSession = active?.takeIf { info == AssistantInfo.Session && !demo }
    if (infoSession != null && pageManagement != null) AssistantSessionInfoSheet(
        session = infoSession,
        management = pageManagement,
        topicsController = topicsController,
        onOpenTodo = onOpenTodo,
        swarmProbe = swarmProbe,
        onOpenSwarmBoard = onOpenSwarmBoard,
        onOpenWorkerSession = onOpenWorkerSession,
        onDismiss = onInfoDismiss,
    )
    else info?.let { topic ->
        JDialog(onDismiss = onInfoDismiss, title = stringResource(topic.title),
            text = when (topic) {
                AssistantInfo.Schedule -> stringResource(R.string.assistant_info_schedule_text)
                AssistantInfo.Knowledge -> stringResource(R.string.assistant_info_knowledge_text)
                AssistantInfo.Settings -> stringResource(R.string.assistant_info_settings_text)
                AssistantInfo.Session -> if (active == null) stringResource(R.string.assistant_info_session_none)
                    else stringResource(R.string.assistant_info_session_text, active.sessionId)
                AssistantInfo.Launcher -> stringResource(R.string.assistant_info_launcher_text)
            }, confirm = stringResource(R.string.assistant_got_it) to onInfoDismiss, dismiss = null)
    }
}

/** What the drawer's "More" rows and the title menu explain when there is nothing to open (the demo, a missing hub). */
internal enum class AssistantInfo(@androidx.annotation.StringRes val title: Int) {
    Schedule(R.string.assistant_info_schedule),
    Knowledge(R.string.assistant_info_knowledge),
    Settings(R.string.assistant_info_settings),
    Session(R.string.assistant_info_session),
    Launcher(R.string.assistant_info_launcher),
}

/** A suggestion card; [prompt] is sent as the user's own message, so it is in the user's language too. */
private data class Suggestion(val icon: PhIcon, @androidx.annotation.StringRes val title: Int,
    @androidx.annotation.StringRes val detail: Int, @androidx.annotation.StringRes val prompt: Int)
private val suggestions = listOf(
    Suggestion(PhIcons.Tray, R.string.assistant_suggest_inbox, R.string.assistant_suggest_inbox_detail, R.string.assistant_suggest_inbox_prompt),
    Suggestion(PhIcons.Terminal, R.string.assistant_suggest_agents, R.string.assistant_suggest_agents_detail, R.string.assistant_suggest_agents_prompt),
    Suggestion(PhIcons.CalendarBlank, R.string.assistant_suggest_calendar, R.string.assistant_suggest_calendar_detail, R.string.assistant_suggest_calendar_prompt),
    Suggestion(PhIcons.Clock, R.string.assistant_suggest_remind, R.string.assistant_suggest_remind_detail, R.string.assistant_suggest_remind_prompt),
    Suggestion(PhIcons.BookOpen, R.string.assistant_suggest_knowledge, R.string.assistant_suggest_knowledge_detail, R.string.assistant_suggest_knowledge_prompt),
    Suggestion(PhIcons.FileText, R.string.assistant_suggest_doc, R.string.assistant_suggest_doc_detail, R.string.assistant_suggest_doc_prompt),
)

/**
 * The words under the greeting on the blank page (iOS `ShellHome` header): "This is your main chat…" on the page that starts the
 * main conversation, "Start a new side chat…" on New chat's; with a step to finish first, the step's own line.
 */
@androidx.annotation.StringRes
internal fun homeLead(setup: Boolean, startsMain: Boolean): Int = when {
    setup -> R.string.assistant_home_setup_lead
    startsMain -> R.string.assistant_home_lead_main
    else -> R.string.assistant_home_lead_side
}

/**
 * The assistant's one blank page (iOS `ShellHome`; #4339 C11: Android has no home page): New chat's, whose first message
 * starts a new conversation, or with no main conversation yet the page whose first message starts that one. A greeting,
 * what needs the user, things to ask and the devices Persona can reach, over the composer.
 */
@Composable
@OptIn(ExperimentalLayoutApi::class)
private fun NewChatPage(
    enabled: Boolean, machines: List<Machine>, phoneToolsAvailable: Boolean?, contentPadding: PaddingValues,
    usageHistory: persona.core.contracts.api.UsageHistoryApi?, onOpenUsage: () -> Unit,
    demo: Boolean, onSuggestion: (String) -> Unit,
    needsYou: NeedsYou = NeedsYou(), onNeed: ((NeedsYouLine) -> Unit)? = null, onMore: () -> Unit = {},
    /** The main conversation still misses a step (docs/assistant/onboarding.md 4.4): the lead says so. */
    setup: Boolean = false,
    /** The first message here starts the main conversation (the page that starts it, not New chat's): the lead says "This is your main chat" (iOS `assistantMain == nil`), else "Start a new side chat". */
    startsMain: Boolean = true,
    /** The hub's example questions (readiness `suggestions`), in place of the app's own; null: the app's. */
    hubSuggestions: List<ReadinessSuggestion>? = null,
    onLocalSuggestion: (String) -> Unit = {},
    /** On Glass, the room Needs you over the composer may take: told where the first two rows of things to ask end. */
    room: NeedsRoom? = null,
) {
    val grid = androidx.compose.foundation.lazy.grid.rememberLazyGridState()
    var gridTop by remember { mutableIntStateOf(0) }
    if (room != null) {
        // The items before the things to ask: the demo's notice, the lead, and "Needs you now" where the scroll has it.
        val first = (if (demo) 1 else 0) + 1 + (if (onNeed != null && !needsYou.isEmpty) 1 else 0)
        val fold = welcomeFold(first, hubSuggestions?.size ?: suggestions.size)
        LaunchedEffect(grid, room, fold) {
            snapshotFlow { if (grid.canScrollBackward) null else foldBottom(grid.layoutInfo, fold)?.let { gridTop + it } }
                .collect { bottom -> if (bottom != null) room.fold = bottom }
        }
    }
    LazyVerticalGrid(
        columns = GridCells.Fixed(2), state = grid,
        modifier = Modifier.fillMaxSize().testTag("assistant-new-chat-grid").then(if (room == null) Modifier else Modifier.onGloballyPositioned { gridTop = it.positionInRoot().y.roundToInt() }),
        contentPadding = PaddingValues(start = pagePadding, end = pagePadding,
            top = contentPadding.calculateTopPadding() + 16.dp.dense, bottom = contentPadding.calculateBottomPadding() + 24.dp.dense),
        horizontalArrangement = Arrangement.spacedBy(12.dp.dense), verticalArrangement = Arrangement.spacedBy(12.dp.dense),
    ) {
        if (demo) item(span = { GridItemSpan(2) }) { AssistantDemoNotice() }
        item(span = { GridItemSpan(2) }) {
            Column(Modifier.padding(vertical = 20.dp.dense), verticalArrangement = Arrangement.spacedBy(12.dp.dense)) {
                Text(stringResource(greeting(LocalTime.now().hour)), style = PersonaTheme.type.largeTitle, color = PersonaTheme.palette.ink)
                Text(stringResource(homeLead(setup, startsMain)), style = PersonaTheme.type.voice, color = PersonaTheme.palette.ink2)
            }
        }
        // What waits on the user comes before what Persona could do: the suggestions stay under it.
        if (onNeed != null && !needsYou.isEmpty) item(key = "needs-you", span = { GridItemSpan(2) }) {
            NeedsYouSection(needsYou, onNeed, onMore)
        }
        if (hubSuggestions != null) items(hubSuggestions, key = { "hub-${it.id}" }) { suggestion ->
            HubSuggestionCard(suggestion, enabled, onOpen = {
                val prompt = suggestion.prompt?.takeIf(String::isNotBlank)
                if (suggestion.local || prompt == null) onLocalSuggestion(suggestion.id) else onSuggestion(prompt)
            })
        } else items(suggestions) { suggestion ->
            val prompt = stringResource(suggestion.prompt)
            SuggestionCard(suggestion.icon, stringResource(suggestion.title), stringResource(suggestion.detail),
                onClick = if (enabled) ({ onSuggestion(prompt) }) else null)
        }
        item(span = { GridItemSpan(2) }) {
            UsageHomeSection(usageHistory, machines, phoneToolsAvailable, onOpenUsage)
        }
    }
}

/**
 * The health space's new-chat page (docs/assistant/health.md): what it is for, then its past chats, newest first (the
 * history: tap one to open it). The composer under it starts a health chat.
 */
@Composable
private fun HealthHome(
    chats: List<Session>?, contentPadding: PaddingValues, onOpen: (SessionKey) -> Unit, onCopy: (SessionKey) -> Unit,
) {
    val history = remember(chats) { HealthEntry.history(chats.orEmpty()) }
    LazyColumn(Modifier.fillMaxSize(), contentPadding = PaddingValues(start = pagePadding, end = pagePadding,
        top = contentPadding.calculateTopPadding() + Tokens.Space.l, bottom = contentPadding.calculateBottomPadding() + Tokens.Space.xl)) {
        item(key = "health-lead") {
            Column(Modifier.padding(vertical = Tokens.Space.l), verticalArrangement = Arrangement.spacedBy(Tokens.Space.m)) {
                Text(stringResource(R.string.assistant_health_title), style = PersonaTheme.type.largeTitle, color = PersonaTheme.palette.ink)
                Text(stringResource(R.string.assistant_health_lead), style = PersonaTheme.type.voice, color = PersonaTheme.palette.ink2)
            }
        }
        if (history.isNotEmpty()) item(key = "health-history") {
            JSectionHeader(stringResource(R.string.assistant_health_history), count = history.size)
        }
        itemsIndexed(history, key = { _, session -> "health/" + session.key.path }) { index, session ->
            ConversationRow(session, selected = false, position = GroupPosition.of(index, history.size),
                onOpen = { onOpen(session.key) }, onEnd = null, onCopy = { onCopy(session.key) })
        }
    }
}

/** One of the hub's example questions: a local one opens help here, never sent to the model. */
@Composable
private fun HubSuggestionCard(suggestion: ReadinessSuggestion, enabled: Boolean, onOpen: () -> Unit) {
    val detail = when {
        suggestion.local -> stringResource(R.string.assistant_suggest_local_detail)
        "phone_calendar" in suggestion.needs -> stringResource(R.string.assistant_suggest_needs_calendar)
        else -> null
    }
    SuggestionCard(if (suggestion.local) PhIcons.Question else PhIcons.Sparkle, suggestion.title, detail,
        onClick = if (enabled || suggestion.local) onOpen else null)
}

/** A suggestion card on the blank page: an icon, a one-line title and a line under it. */
@Composable
private fun SuggestionCard(icon: PhIcon, title: String, detail: String?, onClick: (() -> Unit)?) {
    JCard(Modifier.fillMaxWidth().heightIn(min = 144.dp.row), padding = 16.dp.dense, onClick = onClick) {
        JIcon(icon, null, tint = PersonaTheme.palette.accent)
        Spacer(Modifier.height(12.dp.dense))
        Text(title, maxLines = 1, overflow = TextOverflow.Ellipsis,
            style = PersonaTheme.type.headline, color = PersonaTheme.palette.ink)
        Spacer(Modifier.height(4.dp.dense))
        Text(detail.orEmpty(), style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink2,
            maxLines = 1, overflow = TextOverflow.Ellipsis)
    }
}

@Composable
internal fun AssistantDrawer(
    query: String, onQuery: (String) -> Unit, groups: ConversationGroups, active: SessionKey?, hasMain: Boolean,
    onEnd: ((Session) -> Unit)?,
    onMain: () -> Unit, onOpen: (SessionKey) -> Unit, onInfo: (AssistantInfo) -> Unit,
    onNew: () -> Unit, onSettings: () -> Unit,
    /** The health space (docs/assistant/health.md): its newest chat, else its new-chat page; null: no Health row. */
    onHealth: (() -> Unit)? = null,
    onCopy: (Session) -> Unit = {},
    onArchive: ((Session) -> Unit)? = null,
    /** Permanently deletes a non-main chat (feature `assistant_conversation_delete`); null hides Delete. */
    onDelete: ((Session) -> Unit)? = null,
    /** Eligibility guard applied per row before offering [onDelete]. */
    canDelete: (Session) -> Boolean = { true },
    /** Pins or unpins an ordinary conversation immediately when the hub supports conversation pins (#31269); null hides it. */
    onPin: ((Session) -> Unit)? = null,
    /** Makes a chat a direction or ends its direction role (#4331); null: the menu offers neither. */
    onLeader: ((Session) -> Unit)? = null,
    /** Atomically ends a current direction and keeps the chat pinned (#31269); null hides conversion. */
    onEndDirectionAndPin: ((Session) -> Unit)? = null,
    /** Rename… on a chat's menu (not the main one's); null: no Rename. */
    onRename: ((Session) -> Unit)? = null,
    /** Edit tags… on main, ordinary and archived chats; null in demos and on the built-in supervisor. */
    onEditTags: ((Session) -> Unit)? = null,
    /** Copy diagnostics on a chat's menu; null: none. */
    onDiagnostics: ((Session) -> Unit)? = null,
    /** "Archived (N)" at the end of the list when there are any (iOS `archivedRow`); [onArchived] opens them. */
    archivedCount: Int = 0, onArchived: (() -> Unit)? = null,
    /** Every tag in use across open and archived chats; empty draws no filter strip. */
    tagChoices: List<String> = emptyList(), activeTag: String? = null, onTag: (String) -> Unit = {},
    /** Parent-controlled customizable filter bar; null keeps the original automatic chip path above. */
    tagFilterBar: (@Composable () -> Unit)? = null,
    onTodos: (() -> Unit)? = null, todoCount: Int = 0, showTodos: Boolean = true,
    onInbox: (() -> Unit)? = null, inboxCount: Int = 0,
    settingsCount: Int = 0, settingsDot: Boolean = false, settingsBadge: String? = null,
    pages: List<NavItem> = emptyList(), onPage: (String) -> Unit = {},
    /** Opens a to-do's card / an Agent's session from a 常驻 lead's tree (#4352); null: those rows only fold. */
    onOpenTodo: ((String) -> Unit)? = null, onOpenAgent: ((SessionKey) -> Unit)? = null,
    /** The sidebar's head with the assistant switcher (docs/assistant/managers.md "Clients"); none: the head as it was. */
    switcher: AssistantSwitcherSlot? = null,
    /**
     * The results list while a query is non-blank and the hub lists assistant search: local matches at once, the
     * manager's results merged in when they arrive. Null keeps today's groups.
     */
    found: List<FoundChat>? = null,
    /** The manager is still reading older chats, so some matches may be missing. */
    searchPartial: Boolean = false,
    /**
     * A regular window: the Search control opens the full-window search (#9171) via [onFullSearch] instead of the
     * inline field. Compact drawers leave this false.
     */
    fullWindowSearch: Boolean = false,
    onFullSearch: () -> Unit = {},
    /**
     * The row that stays shaded for the visible root (iOS `shownPlace`), including an Agent on either tab.
     * Null: the compact Persona drawer, which shades the open conversation as before.
     */
    shadedPlace: String? = null,
    /** Folds the sidebar column from its own header while it sits beside the page; null in a drawer or floating overlay. */
    onFoldColumn: (() -> Unit)? = null,
    merged: MergedSidebarContent? = null,
    showSchedule: Boolean = true,
    onAgentSearch: () -> Unit = {},
    /** Null keeps the drawer without Arrange (demos and hubs without assistant settings). */
    arranger: ConversationArranger? = null,
    arrangeScope: CoroutineScope? = null,
    onArrange: (() -> Unit)? = null,
    /**
     * The Spaces section (#13500): the domain spaces after the pages, each opening through [onSpace], then New space
     * ([onNewSpace]). Null (an assistant without tracks, demo mode) draws no section, so the drawer stays as it was.
     */
    spaces: List<persona.core.contracts.api.Track>? = null,
    onSpace: ((String) -> Unit)? = null,
    onNewSpace: (() -> Unit)? = null,
    /** The space in front ([AssistantSidebarHost.spaceInFront]), shading its row where there is no [shadedPlace]. */
    frontSpace: String? = null,
    /** Synced sidebar page order, visibility (More) and groups (`/api/v1/navigation`). */
    navigation: persona.core.contracts.api.SidebarNavigationState = persona.core.contracts.api.SidebarNavigationState(),
    onOverview: (() -> Unit)? = null,
    overviewCount: Int = 0,
    overviewDot: Boolean = false,
    tasksSplit: SidebarTasksSplit? = null,
    onHomeTerminal: (() -> Unit)? = null,
    pendingRequests: List<persona.core.contracts.Interaction> = emptyList(),
    groupController: SidebarConversationGroupController? = null,
    groupActions: SidebarGroupActions? = null,
    orthogonalPins: Boolean = false,
) {
    // iOS UnifiedSidebar.atRoot (UnifiedSidebar.swift:39–41): a place root shades its row, not a conversation.
    val shadeConversations = shadedPlace == null || shadedPlace == AssistantSidebarShade.Conversation
    // "All chats" opens the rest of the conversations in place: this app has no all-conversations page.
    var showAllChats by rememberSaveable { mutableStateOf(false) }
    val showDirectionBadges = orthogonalPins && rememberConversationShell().sidebar
        .pinned(SecondaryAction.ConversationDirectionMark)
    var directionsOnly by rememberSaveable { mutableStateOf(false) }
    LaunchedEffect(showAllChats, orthogonalPins) {
        if (!showAllChats || !orthogonalPins) directionsOnly = false
    }
    // Recent folds on its own too (#6228): the choice is kept on this device across cold starts (the web's
    // localStorage, iOS's @StoredValue), not just configuration changes.
    val foldContext = androidx.compose.ui.platform.LocalContext.current
    val foldStore = remember { SidebarFoldStore(foldContext) }
    var recentFolded by remember { mutableStateOf(foldStore.recentFolded) }
    var directionsFolded by remember { mutableStateOf(foldStore.directionsFolded) }
    var directionsOverflowExpanded by rememberSaveable { mutableStateOf(false) }
    val styleStore = LocalAppStyleStore.current
    val directionsMaxVisible = if (styleStore != null) {
        styleStore.directionsMaxVisible.collectAsStateWithLifecycle().value
    } else DIRECTIONS_MAX_VISIBLE_DEFAULT
    LaunchedEffect(directionsMaxVisible, groups.directions.size) {
        if (directionsOverflowExpanded && (directionsMaxVisible <= 0 || groups.directions.size <= directionsMaxVisible)) {
            directionsOverflowExpanded = false
        }
    }
    // The drawer's head and main-conversation row read the same name as the page's top bar and the switcher (#6401):
    // the current manager's name, with the persona pack's name only as the no-roster fallback.
    val drawerRoster = LocalManagerRoster.current
    val drawerChoice by persona.core.contracts.api.AssistantManagerChoice.current.collectAsStateWithLifecycle()
    val assistantName = drawerRoster.assistantDisplayName(drawerChoice.shown, LocalPersonaName.current)
    var searchVisible by rememberSaveable { mutableStateOf(false) }
    val drawer = LocalHomeDrawer.current
    // Narrow non-merged phone drawer shares the Web Mobile compact layout across Glass, Brief, and Board,
    // without changing LocalHomeDrawer Glass token contracts or wide/Merged columns.
    val narrowDrawer = merged == null && !fullWindowSearch
    val holdsActiveRecent = shadeConversations && active != null && groups.recent.any { it.key == active }
    val narrowRecentFold = rememberNarrowChatsFoldState(recentFolded, { recentFolded = it; foldStore.setRecentFolded(it) }, holdsActiveRecent, forceOpen = false)
    val activeDirection = remember(groups, active, shadedPlace, merged, shadeConversations) {
        activeDirectionId(groups, active, shadedPlace, merged != null, shadeConversations)
    }
    val directionsFold = rememberDirectionsFoldState(
        directionsFolded = directionsFolded,
        onDirectionsFoldedChange = { directionsFolded = it; foldStore.setDirectionsFolded(it) },
        heldDirectionId = activeDirection,
        forceOpen = false,
    )
    // Wide / Merged keeps holdsCurrent; narrow drawer uses edge-triggered narrowRecentFold (use-folded.ts).
    val holdsCurrent = (merged == null || shadeConversations) && active != null && groups.recent.any { it.key == active }
    val recentOpen = if (narrowDrawer) narrowRecentFold.open else (!recentFolded || holdsCurrent)
    // Regular-window column: Search opens the full-window page. Narrow drawer: handled by NarrowSidebarHead.
    val searchInHead = merged == null && fullWindowSearch
    var pagesFolded by remember { mutableStateOf(foldStore.pagesFolded) }
    var chatsFolded by remember { mutableStateOf(foldStore.chatsFolded) }
    var spacesFolded by remember { mutableStateOf(foldStore.spacesFolded) }
    var morePagesExpanded by rememberSaveable { mutableStateOf(false) }
    val resources = androidx.compose.ui.platform.LocalResources.current
    val haptics = rememberHaptics()
    val arrangeState = arranger?.ui?.collectAsStateWithLifecycle()
    val arrangeUi = arrangeState?.value ?: ConversationArrangeUi()
    val arranging = arranger != null && arrangeUi.arranging
    val localArrangeScope = rememberCoroutineScope()
    val writesScope = arrangeScope ?: localArrangeScope
    val listState = rememberLazyListState()
    val conversationDrag = arranger?.let { controller ->
        rememberConversationDrag(listState, controller) { groups.others.map { it.sessionId } }
    }
    val tagGroupsFoldState = rememberTagGroupsFoldState(foldStore)
    val resolvedGroupActions = groupActions ?: groupController?.let { controller ->
        SidebarGroupActions(
            pending = controller.busy,
            onMoveChat = controller::moveChatToGroup,
            onRename = { from, to ->
                controller.renameGroup(from, to) { confirmedFrom, confirmedTo ->
                    tagGroupsFoldState.onRenamed(confirmedFrom, confirmedTo)
                }
            },
            onRecolor = controller::recolorGroup,
            onMove = controller::moveGroup,
            onUngroup = controller::ungroup,
        )
    }
    val canEditGroups = groups.conversationGroupsEditable && resolvedGroupActions != null
    var groupMenu by remember { mutableStateOf<persona.core.contracts.api.ConversationGroup?>(null) }
    var groupEditor by remember { mutableStateOf<ConversationGroupEditorTarget?>(null) }
    var moveToGroupChat by remember { mutableStateOf<Session?>(null) }
    val groupDefinitions = groups.groupDefinitions
    val arrangedForDrag = remember(arranging, groups.others, arrangeUi.drag?.order, arrangeUi.order) {
        if (arranging) orderConversations(groups.others, arrangeUi.drag?.order ?: arrangeUi.order) else emptyList()
    }
    val groupedArrange = arranging && canEditGroups && groupDefinitions.isNotEmpty()
    val partitionedArrange = remember(groupedArrange, arrangedForDrag, groupDefinitions) {
        if (groupedArrange) persona.core.domain.partitionConversationsByGroup(arrangedForDrag, groupDefinitions, Session::tags)
        else null
    }
    SideEffect {
        val drag = conversationDrag ?: return@SideEffect
        if (groupedArrange && partitionedArrange != null) {
            val sessionById = arrangedForDrag.associateBy { it.sessionId }
            val groupById = buildMap {
                partitionedArrange.sections.forEach { sec ->
                    sec.items.forEach { put(it.sessionId, sec.group.tag) }
                }
                partitionedArrange.ungrouped.forEach { put(it.sessionId, "") }
            }
            val dropTargets = buildMap {
                partitionedArrange.sections.forEach { sec ->
                    put("arrange-group-head:${sec.group.tag}", sec.group.tag)
                    put("arrange-group-empty:${sec.group.tag}", sec.group.tag)
                    sec.items.forEach { put("arrange:${it.sessionId}", sec.group.tag) }
                }
                put("arrange-ungrouped-head", "")
                partitionedArrange.ungrouped.forEach { put("arrange:${it.sessionId}", "") }
            }
            drag.groupDropTargets = { dropTargets }
            drag.currentGroupOf = { id -> groupById[id].orEmpty() }
            drag.onDropIntoGroup = { sessionId, targetGroup ->
                val droppedSession = sessionById[sessionId]
                if (droppedSession != null && droppedSession.sessionId != groups.background) {
                    resolvedGroupActions?.onMoveChat?.invoke(droppedSession, targetGroup, null)
                }
            }
        } else {
            drag.groupDropTargets = { emptyMap() }
            drag.currentGroupOf = { "" }
            drag.onDropIntoGroup = null
        }
    }
    val holdsActiveChat = shadeConversations && active != null && active != groups.main?.key && (
        groups.directions.any { it.key == active } ||
            groups.pinned.any { it.key == active } ||
            groups.sidebarGroups.any { section -> section.items.any { it.key == active } } ||
            groups.recent.any { it.key == active } ||
            groups.others.any { it.key == active }
        )
    val narrowChatsFold = rememberNarrowChatsFoldState(
        chatsFolded = chatsFolded,
        onChatsFoldedChange = { chatsFolded = it; foldStore.setChatsFolded(it) },
        holdsActiveChat = holdsActiveChat,
        forceOpen = arranging || searchVisible || query.isNotBlank(),
    )
    val mainHit = found?.firstOrNull { it.session.key == groups.main?.key }?.hit
    val openMain: () -> Unit = {
        if (arranging) arranger?.done()
        val main = groups.main
        if (main != null && mainHit != null) MessageJumps.request(main.machineId, main.sessionId, mainHit.itemId)
        onMain()
    }
    val mainActivity = remember(groups.main, groups.mainSession, groups.conversationTreeEnabled, groups.conversationHomes, pendingRequests) {
        if (groups.conversationTreeEnabled) {
            mainSidebarActivity(groups.main, groups.mainSession, groups.secretary, groups.conversationHomes?.conversations.orEmpty(), pendingRequests)
        } else null
    }
    val mainSelected = shadeConversations && groups.main?.key == active && (merged != null || groups.main != null)
    val mainEnd = groups.main?.let { m -> onEnd?.let { action -> { action(m) } } }
    val mainEditTags = groups.main?.let { m -> onEditTags?.let { action -> { action(m) } } }
    val mainDiagnostics = groups.main?.let { m -> onDiagnostics?.let { action -> { action(m) } } }
    Column(Modifier.fillMaxHeight().padding(horizontal = if (PersonaTheme.style == AppStyle.Brief) Tokens.Space.Standard.l else if (drawer || narrowDrawer) Tokens.Space.s else 12.dp.dense)) {
        SidebarDrawerTopBar(
            narrowDrawer = narrowDrawer, assistantName = assistantName, switcher = switcher,
            drawer = drawer, merged = merged != null, searchInHead = searchInHead,
            arranging = arranging, onExitArrange = { arranger?.done() },
            query = query, onQuery = onQuery, searchVisible = searchVisible, onSearchVisibleChange = { searchVisible = it },
            main = groups.main, mainSelected = mainSelected, onMain = openMain,
            onEndMain = mainEnd, onCopyMain = { groups.main?.let(onCopy) },
            onEditMainTags = mainEditTags, onDiagnosticsMain = mainDiagnostics,
            onFullSearch = onFullSearch, onFoldColumn = onFoldColumn?.let(haptics::tapped),
            showMainShortcut = !groups.conversationTreeEnabled,
        )
        val pinnedKeys = groups.pinnedKeys
        val mainRow: @Composable () -> Unit = {
            DirectionLeadRows(groups.secretary, stringResource(R.string.assistant_main_chat),
                GroupPosition.Single, onOpenTodo, onOpenAgent, shadedPlace,
                compact = narrowDrawer, mode = SidebarTreeMode.Main, onOpenConversation = onOpen,
                hiddenFiledKeys = pinnedKeys) { _, disclosure ->
                MainConversationRow(groups.main,
                    selected = mainSelected,
                    hasMain = hasMain,
                    onMain = openMain, onEnd = mainEnd,
                    onCopy = { groups.main?.let(onCopy) },
                    onEditTags = mainEditTags,
                    onDiagnostics = mainDiagnostics,
                    said = mainHit?.let(::markedSnippet),
                    activity = mainActivity,
                    disclosure = disclosure,
                    compact = narrowDrawer)
            }
        }
        if (merged != null && !groups.conversationTreeEnabled) mainRow()
        // An expanded conversation keeps one visible home even when the extra history is open.
        val allChats = if (recentOpen && groups.conversationHomes != null) {
            val recentKeys = groups.recent.mapTo(HashSet()) { it.key }
            groups.others.filterNot { it.key in recentKeys }
        } else groups.others
        val pinnedHasDisclosure = groups.pinned.any { groups.sidebarTreeNode(it).hasSidebarChildren(hiddenFiledKeys = pinnedKeys) }
        val recentHasDisclosure = groups.recent.any { groups.sidebarTreeNode(it).hasSidebarChildren(hiddenFiledKeys = pinnedKeys) }
        val othersHaveDisclosure = allChats.any { groups.sidebarTreeNode(it).hasSidebarChildren(hiddenFiledKeys = pinnedKeys) }
        val ordinaryRow: @Composable (Session, GroupPosition, Boolean, Boolean) -> Unit = { session, groupPosition, reserveSlot, isPinned ->
            val external = groups.externalDirections[session.sessionId]
            val target = external?.target
            val isLeader = !session.archived && session.sessionId in groups.leaderIds
            val node = groups.sidebarTreeNode(session)
            val rowTitle = if (isLeader) groups.names[session.sessionId] ?: session.conversationTitle(conversationWords())
                else session.conversationTitle(conversationWords())
            DirectionLeadRows(node, rowTitle, groupPosition,
                onOpenTodo, onOpenAgent, shadedPlace.takeIf { merged == null || !isLeader }, compact = narrowDrawer,
                mode = SidebarTreeMode.Conversation, onOpenConversation = onOpen,
                hiddenFiledKeys = pinnedKeys) { position, disclosure ->
                val builtIn = session.sessionId == groups.background
                val currentGroup = if (canEditGroups && !builtIn && !isLeader && external == null && !session.archived) {
                    persona.core.domain.conversationGroupOf(session.tags, groupDefinitions)
                } else null
                val open: (() -> Unit)? = when {
                    external == null -> {{ onOpen(session.key) }}
                    target != null && onOpenAgent != null -> {{ onOpenAgent(target) }}
                    else -> null
                }
                val isSelected = when {
                    external == null -> shadeConversations && session.key == active
                    target == null || merged != null -> false
                    shadedPlace != null -> shadedPlace == AssistantSidebarShade.agent(target)
                    else -> shadeConversations && target == active
                }
                ConversationRow(session, selected = isSelected,
                    position = position,
                    onOpen = open, onEnd = onEnd?.takeIf { !builtIn && external == null }?.let { action -> { action(session) } },
                    onCopy = { onCopy(session) }, onArchive = onArchive?.takeIf { !builtIn && external == null }?.let { action -> { action(session) } },
                    onDelete = onDelete?.takeIf { !builtIn && external == null && canDelete(session) }?.let { action -> { action(session) } },
                    onRename = onRename?.takeIf { !builtIn && external == null }?.let { action -> { action(session) } },
                    onEditTags = onEditTags?.takeIf { !builtIn && !isLeader && external == null }?.let { action -> { action(session) } },
                    onDiagnostics = onDiagnostics?.takeIf { external == null }?.let { action -> { action(session) } },
                    pinned = isPinned,
                    onPin = onPin?.takeIf { !builtIn && external == null && groups.conversationPinsSupported && (!isLeader || orthogonalPins) }?.let { action -> { action(session) } },
                    leader = isLeader,
                    onLeader = onLeader?.takeIf { !builtIn && external == null }?.let { action -> { action(session) } },
                    onEndDirectionAndPin = onEndDirectionAndPin?.takeIf { isLeader && !orthogonalPins && external == null && groups.conversationPinsSupported }?.let { action -> { action(session) } },
                    onArrange = onArrange?.takeIf { !isLeader && external == null },
                    onNewGroup = if (canEditGroups && !builtIn && !isLeader && external == null && !session.archived) ({ groupEditor = ConversationGroupEditorTarget.New(session) }) else null,
                    onMoveToGroup = if (canEditGroups && !builtIn && !isLeader && external == null && !session.archived && groupDefinitions.isNotEmpty()) ({ moveToGroupChat = session }) else null,
                    onRemoveFromGroup = if (canEditGroups && !builtIn && !isLeader && external == null && !session.archived && currentGroup != null) ({
                        resolvedGroupActions?.onMoveChat?.invoke(session, "", null)
                    }) else null,
                    counts = if (isLeader) leaderCountsLabel(groups.counts[session.sessionId], resources) else null,
                    named = if (builtIn) stringResource(R.string.assistant_background_supervisor)
                        else if (isLeader) groups.names[session.sessionId]
                        else null,
                    origin = if (builtIn) AssistantConversationOrigin.Task.id else session.origin,
                    menuEnabled = external == null,
                    showState = external == null,
                    compact = narrowDrawer, disclosure = disclosure,
                    working = if (isLeader) groups.counts[session.sessionId]?.running == true else node?.running == true,
                    reserveLeadingSlot = narrowDrawer && reserveSlot,
                    showDirectionMark = isLeader && showDirectionBadges,
                    orthogonalPins = orthogonalPins)
            }
        }
        val sidebarPageEntries = buildSidebarPageEntries(
            onInbox = onInbox, inboxCount = inboxCount, showTodos = showTodos, onTodos = onTodos, todoCount = todoCount,
            showSchedule = showSchedule, showKnowledge = merged?.showKnowledge != false, onHealth = onHealth,
            onInfo = onInfo, pages = pages, onPage = onPage, shadedPlace = shadedPlace, onSettings = onSettings,
            settingsCount = if (narrowDrawer) settingsCount else 0,
            settingsDot = narrowDrawer && (settingsDot || settingsBadge != null),
            onOverview = onOverview, overviewCount = overviewCount, overviewDot = overviewDot,
            tasksSplit = tasksSplit,
            onHomeTerminal = onHomeTerminal,
        )
        val chatRows: androidx.compose.foundation.lazy.LazyListScope.() -> Unit = {
            // Regular window: the field lives in full-window search; any stale query typed before unfolding remains clearable.
            if (!narrowDrawer && !arranging && merged == null && query.isNotBlank()) {
                item { JSearchField(query, onQuery, stringResource(R.string.assistant_search_chats)) }
            }
            if (!arranging) {
                if (tagFilterBar != null) item(key = "conversation-tag-filter") { tagFilterBar() }
                else if (tagChoices.isNotEmpty()) item(key = "conversation-tag-filter") {
                    ConversationTagFilter(tagChoices, activeTag, onTag)
                }
            }
            if (searchPartial) item {
                Text(stringResource(R.string.assistant_search_partial),
                    Modifier.padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.s),
                    style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink2)
            }
            if (arranging) {
                val controller = requireNotNull(arranger)
                val drag = requireNotNull(conversationDrag)
                val activityIds = groups.others.map { it.sessionId }
                item(key = "arrange-controls") {
                    Column(Modifier.fillMaxWidth().padding(bottom = Tokens.Space.s)) {
                        JSectionHeader(stringResource(R.string.assistant_arrange_chats))
                        Row(
                            Modifier.fillMaxWidth().padding(horizontal = Tokens.Space.m),
                            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
                            verticalAlignment = Alignment.CenterVertically,
                        ) {
                            JButton(stringResource(R.string.assistant_arrange_reset),
                                { writesScope.launch { controller.reset(activityIds) } },
                                // Measure Done at its intrinsic width first; at accessibility text sizes the reset label gets the rest.
                                modifier = Modifier.weight(1f),
                                kind = JButtonKind.Quiet, size = JButtonSize.Medium,
                                enabled = arrangeUi.order.isNotEmpty() && arrangeUi.drag == null)
                            JButton(stringResource(persona.core.designsystem.R.string.designsystem_done), controller::done,
                                kind = JButtonKind.Primary, size = JButtonSize.Medium,
                                modifier = Modifier.testTag("conversation-arrange-done"))
                        }
                    }
                }
                directionSidebarSection(
                    groups = groups, narrowDrawer = narrowDrawer, active = active, shadedPlace = shadedPlace,
                    merged = merged != null, shadeConversations = shadeConversations, resources = resources,
                    keyPrefix = "arrange-direction-", headerKey = "arrange-directions-header", headingTestTag = null,
                    onOpen = { controller.done(); onOpen(it) },
                    onOpenAgent = onOpenAgent?.let { open -> { key -> controller.done(); open(key) } },
                    onOpenTodo = onOpenTodo, onEnd = onEnd, onCopy = onCopy, onArchive = onArchive,
                    onDelete = onDelete, canDelete = canDelete, onRename = onRename, onDiagnostics = onDiagnostics,
                    onLeader = onLeader, onEndDirectionAndPin = onEndDirectionAndPin,
                )
                pinnedSidebarSection(
                    pinned = groups.pinned, narrowDrawer = narrowDrawer, keyPrefix = "arrange-pinned-",
                    headerKey = "arrange-pinned-header", headingTestTag = null,
                    row = { session, pos -> ordinaryRow(session, pos, pinnedHasDisclosure, true) },
                )
                val arranged = arrangedForDrag
                if (groupedArrange && partitionedArrange != null) {
                    partitionedArrange.sections.forEach { section ->
                        val group = section.group
                        item(key = "arrange-group-head:${group.tag}") {
                            SidebarConversationGroupCapsuleRow(
                                group = group,
                                count = section.items.size,
                                folded = false,
                                tally = null,
                                editable = false,
                                narrowDrawer = narrowDrawer,
                                highlighted = drag.hoveredGroupTarget == group.tag,
                                onToggle = {},
                                onLongPress = null,
                                onEdit = null,
                            )
                        }
                        if (section.items.isEmpty()) {
                            item(key = "arrange-group-empty:${group.tag}") {
                                SidebarConversationGroupEmptyRow(
                                    group = group,
                                    narrowDrawer = narrowDrawer,
                                    highlighted = drag.hoveredGroupTarget == group.tag,
                                )
                            }
                        } else {
                            itemsIndexed(section.items, key = { _, session -> "arrange:" + session.sessionId }) { index, session ->
                                val barColor = PersonaTheme.palette.hue(conversationGroupHue(group.color)).dot
                                Box(
                                    Modifier.fillMaxWidth().conversationGroupSideBar(
                                        barColor = barColor,
                                        narrowDrawer = narrowDrawer,
                                        isFirst = index == 0,
                                        isLast = index == section.items.lastIndex,
                                    ),
                                ) {
                                    ArrangeConversationItem(session, GroupPosition.of(index, section.items.size), drag,
                                        canMoveUp = index > 0,
                                        canMoveDown = index < section.items.lastIndex,
                                        onMoveUp = {
                                            if (index > 0) {
                                                writesScope.launch {
                                                    controller.moveToNeighbor(session.sessionId, section.items[index - 1].sessionId, activityIds)
                                                }
                                            }
                                        },
                                        onMoveDown = {
                                            if (index < section.items.lastIndex) {
                                                writesScope.launch {
                                                    controller.moveToNeighbor(session.sessionId, section.items[index + 1].sessionId, activityIds)
                                                }
                                            }
                                        },
                                        named = if (session.sessionId == groups.background) stringResource(R.string.assistant_background_supervisor) else null)
                                }
                            }
                        }
                    }
                    if (partitionedArrange.ungrouped.isNotEmpty() || drag.dragging != null) {
                        item(key = "arrange-ungrouped-head") {
                            Box(
                                modifier = Modifier
                                    .fillMaxWidth()
                                    .then(
                                        if (drag.hoveredGroupTarget == "") {
                                            Modifier
                                                .clip(PersonaTheme.shapes.controlShape)
                                                .border(Tokens.Space.xxs, PersonaTheme.palette.accent, PersonaTheme.shapes.controlShape)
                                        } else {
                                            Modifier
                                        },
                                    )
                                    .testTag("arrange-ungrouped-drop-target"),
                            ) {
                                JSectionHeader(stringResource(R.string.assistant_recent))
                            }
                        }
                    }
                    itemsIndexed(partitionedArrange.ungrouped, key = { _, session -> "arrange:" + session.sessionId }) { index, session ->
                        ArrangeConversationItem(session, GroupPosition.of(index, partitionedArrange.ungrouped.size), drag,
                            canMoveUp = index > 0,
                            canMoveDown = index < partitionedArrange.ungrouped.lastIndex,
                            onMoveUp = {
                                if (index > 0) {
                                    writesScope.launch {
                                        controller.moveToNeighbor(session.sessionId, partitionedArrange.ungrouped[index - 1].sessionId, activityIds)
                                    }
                                }
                            },
                            onMoveDown = {
                                if (index < partitionedArrange.ungrouped.lastIndex) {
                                    writesScope.launch {
                                        controller.moveToNeighbor(session.sessionId, partitionedArrange.ungrouped[index + 1].sessionId, activityIds)
                                    }
                                }
                            },
                            named = if (session.sessionId == groups.background) stringResource(R.string.assistant_background_supervisor) else null)
                    }
                } else {
                    itemsIndexed(arranged, key = { _, session -> "arrange:" + session.sessionId }) { index, session ->
                        ArrangeConversationItem(session, GroupPosition.of(index, arranged.size), drag,
                            canMoveUp = index > 0, canMoveDown = index < arranged.lastIndex,
                            onMoveUp = { writesScope.launch { controller.moveUp(session.sessionId, activityIds) } },
                            onMoveDown = { writesScope.launch { controller.moveDown(session.sessionId, activityIds) } },
                            named = if (session.sessionId == groups.background) stringResource(R.string.assistant_background_supervisor) else null)
                    }
                }
                if (groups.directions.isEmpty() && groups.pinned.isEmpty() && arranged.isEmpty() && groups.main == null) item {
                    JEmptyState(stringResource(R.string.assistant_empty_title), stringResource(R.string.assistant_empty_detail))
                }
            } else if (found != null) {
                val showFoundMain = narrowDrawer && groups.main != null && found.any { it.session.key == groups.main.key }
                if (showFoundMain && !groups.conversationTreeEnabled) {
                    item(key = "found-main") { mainRow() }
                }
                val rows = found.filter { groups.main == null || it.session.key != groups.main.key }
                itemsIndexed(rows, key = { _, row -> "found-" + row.session.key.path }) { index, row ->
                    val external = groups.externalDirections[row.session.sessionId]
                    val target = external?.target
                    val open: (() -> Unit)? = when {
                        external == null -> {{
                            row.hit?.let { MessageJumps.request(row.session.machineId, row.session.sessionId, it.itemId) }
                            onOpen(row.session.key)
                        }}
                        target != null && onOpenAgent != null -> {{ onOpenAgent(target) }}
                        else -> null
                    }
                    val isLeader = !row.session.archived && row.session.sessionId in groups.leaderIds
                    val isPinned = !row.session.archived && (orthogonalPins || !isLeader) && row.session.sessionId in groups.pinnedIds
                    val isBuiltIn = row.session.sessionId == groups.background
                    ConversationRow(row.session, selected = when {
                        external == null -> shadeConversations && row.session.key == active
                        target == null || merged != null -> false
                        shadedPlace != null -> shadedPlace == AssistantSidebarShade.agent(target)
                        else -> shadeConversations && target == active
                    },
                        position = GroupPosition.of(index, rows.size),
                        onOpen = open,
                        onEnd = onEnd?.let { action -> { action(row.session) } },
                        onCopy = { onCopy(row.session) },
                        onArchive = onArchive?.let { action -> { action(row.session) } },
                        onDelete = onDelete?.takeIf { !isBuiltIn && canDelete(row.session) }
                            ?.let { action -> { action(row.session) } },
                        onRename = onRename?.let { action -> { action(row.session) } },
                        onEditTags = if (isBuiltIn) null
                            else onEditTags?.let { action -> { action(row.session) } },
                        onDiagnostics = onDiagnostics?.let { action -> { action(row.session) } },
                        pinned = isPinned,
                        onPin = onPin?.takeIf { !row.session.archived && (orthogonalPins || !isLeader) && !isBuiltIn && external == null && groups.conversationPinsSupported }
                            ?.let { action -> { action(row.session) } },
                        leader = isLeader,
                        onLeader = onLeader?.takeIf { !row.session.archived && !isBuiltIn && external == null }
                            ?.let { action -> { action(row.session) } },
                        onEndDirectionAndPin = onEndDirectionAndPin?.takeIf { isLeader && !orthogonalPins && external == null && groups.conversationPinsSupported }
                            ?.let { action -> { action(row.session) } },
                        onArrange = onArrange,
                        named = if (isLeader) groups.names[row.session.sessionId] else null,
                        menuEnabled = external == null,
                        showState = external == null,
                        said = row.hit?.takeIf { external == null }?.let(::markedSnippet),
                        compact = narrowDrawer,
                        showDirectionMark = isLeader && showDirectionBadges,
                        orthogonalPins = orthogonalPins)
                }
                if (rows.isEmpty() && !showFoundMain) item {
                    JEmptyState(stringResource(R.string.assistant_no_match), stringResource(R.string.assistant_no_match_detail))
                }
            } else {
            if (narrowDrawer && !groups.conversationTreeEnabled && activeTag != null && groups.main != null) {
                item(key = "tag-filtered-main") { mainRow() }
            }
            // The leader conversations ("Directions", #4331), under their names, each saying what it has open.
            directionSidebarSection(
                groups = groups, narrowDrawer = narrowDrawer, active = active, shadedPlace = shadedPlace,
                merged = merged != null, shadeConversations = shadeConversations, resources = resources,
                keyPrefix = "direction-", headerKey = "directions-header", headingTestTag = "sidebar-directions-heading",
                sectionOpen = directionsFold.open, onToggleSection = directionsFold.toggle,
                maxVisible = directionsMaxVisible, overflowExpanded = directionsOverflowExpanded,
                onToggleOverflow = { directionsOverflowExpanded = !directionsOverflowExpanded },
                activeDirectionId = activeDirection,
                onOpen = onOpen, onOpenAgent = onOpenAgent, onOpenTodo = onOpenTodo, onEnd = onEnd, onCopy = onCopy,
                onArchive = onArchive, onDelete = onDelete, canDelete = canDelete, onRename = onRename,
                onDiagnostics = onDiagnostics, onLeader = onLeader, onEndDirectionAndPin = onEndDirectionAndPin,
            )
            pinnedSidebarSection(
                pinned = groups.pinned, narrowDrawer = narrowDrawer, keyPrefix = "pinned-",
                headerKey = "pinned-header", headingTestTag = "sidebar-pinned-heading",
                row = { session, pos -> ordinaryRow(session, pos, pinnedHasDisclosure, true) },
            )
            if (groups.sidebarGroups.isNotEmpty()) {
                sidebarTagGroupsSection(
                    sections = groups.sidebarGroups,
                    foldState = tagGroupsFoldState,
                    active = active,
                    shadeConversations = shadeConversations,
                    counts = groups.counts,
                    narrowDrawer = narrowDrawer,
                    editable = canEditGroups,
                    pinnedKeys = pinnedKeys,
                    conversationHome = groups::conversationHome,
                    onEditGroup = { group -> groupEditor = ConversationGroupEditorTarget.Edit(group.tag) },
                    onGroupMenu = { group -> groupMenu = group },
                    row = { session, pos, reserveSlot, _ -> ordinaryRow(session, pos, reserveSlot, false) },
                )
            }
            // The newest eligible chats (#4922, #5196), the same rows and menu; All chats below still lists everything.
            // The heading folds them, and the choice is kept on this device (#6228).
            if (groups.recent.isNotEmpty()) item(key = "recent-header") {
                if (narrowDrawer) NarrowRecentSubHeading(recentOpen, narrowRecentUnreadCount(groups.recent), narrowRecentFold.toggle)
                else JSectionHeader(stringResource(R.string.assistant_recent),
                    onClick = { recentFolded = !recentFolded; foldStore.setRecentFolded(recentFolded) }, open = recentOpen,
                    action = { JIcon(if (recentOpen) PhIcons.CaretUp else PhIcons.CaretDown, null,
                        size = Tokens.Space.l, tint = PersonaTheme.palette.ink3) })
            }
            if (recentOpen) itemsIndexed(groups.recent, key = { _, session -> "recent-" + session.key.path }) { index, session ->
                ordinaryRow(session, GroupPosition.of(index, groups.recent.size), recentHasDisclosure, false)
            }
            // Every other chat is under one "All chats" row, which opens the list in place (a search lists what it finds
            // at once instead; the drawer's search finds every conversation either way).
            val searching = query.isNotBlank()
            val canFilterDirections = orthogonalPins && groups.leaderIds.isNotEmpty()
            val hasExpandableAllChats = allChats.isNotEmpty() || canFilterDirections
            if (!searching && (hasExpandableAllChats || groups.unarchivedChatCount != null)) item(key = "all-chats") {
                AllChatsSidebarRow(
                    narrowDrawer = narrowDrawer,
                    expanded = showAllChats && hasExpandableAllChats,
                    unarchivedChatCount = groups.unarchivedChatCount,
                    onClick = { if (hasExpandableAllChats || showAllChats) showAllChats = !showAllChats },
                )
            }
            if (!searching && showAllChats && canFilterDirections) item(key = "all-chats-directions-filter") {
                Row(Modifier.fillMaxWidth().padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.xs)) {
                    JChip(
                        text = stringResource(R.string.assistant_directions_only),
                        selected = directionsOnly,
                        icon = PersonaIcons.goal,
                        modifier = Modifier.testTag("sidebar-all-chats-directions-filter"),
                        onClick = { directionsOnly = !directionsOnly },
                    )
                }
            }
            val displayedAllChats = if (!searching && showAllChats && canFilterDirections && directionsOnly) {
                (groups.pinned + groups.others).distinctBy { it.key }.filter { it.sessionId in groups.leaderIds }
            } else allChats
            if (searching || showAllChats) itemsIndexed(displayedAllChats, key = { _, session -> session.key.path }) { index, session ->
                ordinaryRow(session, GroupPosition.of(index, displayedAllChats.size), othersHaveDisclosure, session.sessionId in groups.pinnedIds)
            }
            // Archived (N) at the end, where the archived conversations are (iOS `archivedRow`); a search lists only what it finds.
            if (!searching && archivedCount > 0 && onArchived != null) item(key = "archived") {
                val label = stringResource(R.string.assistant_archived_count, archivedCount)
                if (narrowDrawer) NarrowSidebarUtilityRow(label, PersonaIcons.archive, onArchived, Modifier.testTag("sidebar-archived-chats"))
                else JGroupItem(GroupPosition.Single) { DrawerItem(label, PersonaIcons.archive, onClick = onArchived) }
            }
            if (groups.directions.isEmpty() && groups.pinned.isEmpty() && groups.others.isEmpty() && (groups.main == null || query.isNotBlank())) {
                item { JEmptyState(stringResource(if (query.isBlank()) R.string.assistant_empty_title else R.string.assistant_no_match),
                    stringResource(if (query.isBlank()) R.string.assistant_empty_detail else R.string.assistant_no_match_detail)) }
            }
            }
        }
        val chatsSummary = remember(groups) { sidebarChatsFoldSummary(groups) }
        val assistantRows: androidx.compose.foundation.lazy.LazyListScope.() -> Unit = {
            if (groups.conversationTreeEnabled || (!narrowDrawer && merged == null && (activeTag == null || groups.main != null))) item(key = "persona") {
                mainRow()
                if (!narrowDrawer && merged == null) JDivider(Modifier.padding(vertical = Tokens.Space.s))
            }
            if (merged != null) item(key = "sidebar-pages") {
                JSidebarSectionHeading(stringResource(R.string.assistant_sidebar_pages), open = !pagesFolded,
                    onToggle = { pagesFolded = !pagesFolded; foldStore.setPagesFolded(pagesFolded) })
            }
            if (merged == null || !pagesFolded) {
                sidebarPageSections(
                    entries = sidebarPageEntries,
                    prefs = navigation.prefs,
                    sidebarOmitted = navigation.sidebarOmitted,
                    drawer = drawer,
                    narrowDrawer = narrowDrawer,
                    merged = merged != null,
                    moreExpanded = morePagesExpanded,
                    onToggleMore = { morePagesExpanded = !morePagesExpanded },
                )
            }
            if (spaces != null && onSpace != null) {
                if (merged != null) item(key = "sidebar-spaces") {
                    JSidebarSectionHeading(stringResource(R.string.assistant_sidebar_spaces), open = !spacesFolded,
                        onToggle = { spacesFolded = !spacesFolded; foldStore.setSpacesFolded(spacesFolded) })
                } else item(key = "sidebar-spaces") { JSectionHeader(stringResource(R.string.assistant_sidebar_spaces)) }
                if (merged == null || !spacesFolded) spaceRows(spaces, shadedPlace ?: frontSpace?.let(AssistantSidebarShade::space), onSpace, onNewSpace)
            }
            if (narrowDrawer) {
                item(key = "sidebar-persona-chats") {
                    NarrowChatsSectionHeader(
                        open = narrowChatsFold.open,
                        summary = chatsSummary,
                        onToggle = narrowChatsFold.toggle,
                        onNew = { if (arranging) arranger?.done(); onNew() },
                    )
                }
                if (narrowChatsFold.open) {
                    chatRows()
                }
            } else {
                if (drawer && merged == null) item { JDivider(Modifier.padding(vertical = Tokens.Space.s)) }
                if (merged != null) item(key = "sidebar-persona-chats") {
                    JSidebarSectionHeading(stringResource(R.string.assistant_sidebar_chats), open = !chatsFolded,
                        onToggle = { chatsFolded = !chatsFolded; foldStore.setChatsFolded(chatsFolded) })
                }
                if (merged == null || !chatsFolded) {
                    chatRows()
                }
            }
        }
        val footer: @Composable () -> Unit = {
            SidebarDrawerFooter(drawer, merged, onNew, onFullSearch, onSettings, settingsCount, settingsDot, settingsBadge)
        }
        if (merged != null) {
            Box(Modifier.weight(1f)) { merged.list(listState, assistantRows, footer, onAgentSearch) }
        } else if (narrowDrawer) {
            LazyColumn(Modifier.weight(1f), state = listState, contentPadding = PaddingValues(bottom = Tokens.Space.l), content = assistantRows)
        } else {
            LazyColumn(Modifier.weight(1f), state = listState, contentPadding = PaddingValues(bottom = 12.dp.dense), content = assistantRows)
            footer()
        }
    }
    groupMenu?.let { targetGroup ->
        if (canEditGroups) {
            val idx = groupDefinitions.indexOfFirst { it.tag == targetGroup.tag }
            ConversationGroupMenuSheet(
                group = targetGroup,
                groups = groupDefinitions,
                onDismiss = { groupMenu = null },
                onEdit = { groupEditor = ConversationGroupEditorTarget.Edit(targetGroup.tag) },
                onMoveUp = { if (idx > 0) resolvedGroupActions?.onMove?.invoke(targetGroup.tag, idx - 1) },
                onMoveDown = { if (idx in 0 until groupDefinitions.lastIndex) resolvedGroupActions?.onMove?.invoke(targetGroup.tag, idx + 1) },
                onUngroup = { resolvedGroupActions?.onUngroup?.invoke(targetGroup.tag) },
            )
        }
    }
    moveToGroupChat?.let { targetChat ->
        if (canEditGroups) {
            val currentTag = persona.core.domain.conversationGroupOf(targetChat.tags, groupDefinitions)
            MoveToConversationGroupSheet(
                sessionTitle = targetChat.conversationTitle(conversationWords()),
                groups = groupDefinitions,
                currentGroupTag = currentTag,
                onDismiss = { moveToGroupChat = null },
                onSelectGroup = { destination -> resolvedGroupActions?.onMoveChat?.invoke(targetChat, destination, null) },
                onNewGroup = { groupEditor = ConversationGroupEditorTarget.New(targetChat) },
            )
        }
    }
    groupEditor?.let { target ->
        if (canEditGroups) {
            ConversationGroupEditorSheet(
                target = target,
                groups = groupDefinitions,
                conversations = (groups.pinned + groups.others).distinctBy { it.key },
                pending = resolvedGroupActions?.pending == true,
                onDismiss = { groupEditor = null },
                onCreate = { chat, name, color -> resolvedGroupActions?.onMoveChat?.invoke(chat, name, color) },
                onRename = { from, to -> resolvedGroupActions?.onRename?.invoke(from, to) },
                onRecolor = { tag, color -> resolvedGroupActions?.onRecolor?.invoke(tag, color) },
                onMove = { tag, toIndex -> resolvedGroupActions?.onMove?.invoke(tag, toIndex) },
                onUngroup = { tag -> resolvedGroupActions?.onUngroup?.invoke(tag) },
            )
        }
    }
}

private fun androidx.compose.foundation.lazy.LazyListScope.directionSidebarSection(
    groups: ConversationGroups,
    narrowDrawer: Boolean,
    active: SessionKey?,
    shadedPlace: String?,
    merged: Boolean,
    shadeConversations: Boolean,
    resources: android.content.res.Resources,
    keyPrefix: String,
    headerKey: String,
    headingTestTag: String?,
    sectionOpen: Boolean = true,
    onToggleSection: (() -> Unit)? = null,
    maxVisible: Int = DIRECTIONS_MAX_VISIBLE_DEFAULT,
    overflowExpanded: Boolean = false,
    onToggleOverflow: (() -> Unit)? = null,
    activeDirectionId: String? = null,
    onOpen: (SessionKey) -> Unit,
    onOpenAgent: ((SessionKey) -> Unit)?,
    onOpenTodo: ((String) -> Unit)?,
    onEnd: ((Session) -> Unit)?,
    onCopy: (Session) -> Unit,
    onArchive: ((Session) -> Unit)?,
    onDelete: ((Session) -> Unit)?,
    canDelete: (Session) -> Boolean,
    onRename: ((Session) -> Unit)?,
    onDiagnostics: ((Session) -> Unit)?,
    onLeader: ((Session) -> Unit)?,
    onEndDirectionAndPin: ((Session) -> Unit)?,
) {
    if (groups.directions.isEmpty()) return
    val pinnedKeys = groups.pinnedKeys
    val sectionTally = if (!sectionOpen) {
        directionFoldedCounts(groups.directions, groups.counts, groups.externalDirections.keys)
    } else null
    item(key = headerKey) {
        val label = stringResource(R.string.assistant_directions)
        when {
            narrowDrawer && onToggleSection != null -> NarrowDirectionsSubHeading(
                open = sectionOpen,
                tally = sectionTally,
                onToggle = onToggleSection,
                headingTestTag = headingTestTag,
            )
            narrowDrawer -> NarrowSidebarSubHeading(label, if (headingTestTag != null) Modifier.testTag(headingTestTag) else Modifier)
            onToggleSection != null -> JSectionHeader(
                title = label,
                modifier = if (headingTestTag != null) Modifier.testTag(headingTestTag) else Modifier,
                count = groups.directions.size,
                onClick = onToggleSection,
                open = sectionOpen,
                action = {
                    Row(
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
                    ) {
                        if (!sectionOpen && sectionTally != null && sectionTally.hasAny) {
                            DirectionsStateTally(sectionTally, Modifier.testTag("sidebar-directions-folded-tally"))
                        }
                        JIcon(
                            if (sectionOpen) PersonaIcons.collapse else PersonaIcons.expand,
                            null,
                            size = Tokens.Space.l,
                            tint = PersonaTheme.palette.ink3,
                            decorative = true,
                        )
                    }
                },
            )
            else -> JSectionHeader(label, count = groups.directions.size)
        }
    }
    if (!sectionOpen) return
    val plan = partitionVisibleDirections(groups.directions, maxVisible, overflowExpanded, activeDirectionId)
    val showOverflowRow = plan.hasOverflow && onToggleOverflow != null
    val totalRows = plan.visible.size + if (showOverflowRow) 1 else 0
    val overflowTally = if (showOverflowRow && !overflowExpanded) {
        directionFoldedCounts(plan.hidden, groups.counts, groups.externalDirections.keys)
    } else null
    itemsIndexed(plan.visible, key = { _, session -> keyPrefix + session.key.path }) { index, session ->
        val external = groups.externalDirections[session.sessionId]
        val target = external?.target
        val open: (() -> Unit)? = when {
            external == null -> {{ onOpen(session.key) }}
            target != null && onOpenAgent != null -> {{ onOpenAgent(target) }}
            else -> null
        }
        val selected = when {
            external == null -> shadeConversations && session.key == active
            target == null || merged -> false
            shadedPlace != null -> shadedPlace == AssistantSidebarShade.agent(target)
            else -> shadeConversations && target == active
        }
        DirectionLeadRows(
            groups.tree?.direction(session.sessionId)?.takeUnless { it.secretary },
            groups.names[session.sessionId] ?: session.conversationTitle(conversationWords()),
            GroupPosition.of(index, totalRows), onOpenTodo, onOpenAgent, shadedPlace.takeIf { !merged },
            compact = narrowDrawer, hiddenFiledKeys = pinnedKeys,
        ) { position, disclosure ->
            ConversationRow(
                session, selected = selected, position = position,
                onOpen = open, onEnd = onEnd?.let { action -> { action(session) } },
                onCopy = { onCopy(session) }, onArchive = onArchive?.let { action -> { action(session) } },
                onDelete = onDelete?.takeIf { canDelete(session) }?.let { action -> { action(session) } },
                onRename = onRename?.let { action -> { action(session) } },
                onDiagnostics = onDiagnostics?.let { action -> { action(session) } },
                leader = true, onLeader = onLeader?.let { action -> { action(session) } },
                onEndDirectionAndPin = onEndDirectionAndPin?.takeIf { external == null && groups.conversationPinsSupported }
                    ?.let { action -> { action(session) } },
                counts = leaderCountsLabel(groups.counts[session.sessionId], resources),
                working = groups.counts[session.sessionId]?.running == true,
                named = groups.names[session.sessionId], disclosure = disclosure,
                menuEnabled = external == null, showState = external == null,
                compact = narrowDrawer, reserveLeadingSlot = narrowDrawer,
            )
        }
    }
    if (showOverflowRow) {
        item(key = "${keyPrefix}overflow-toggle") {
            val row: @Composable () -> Unit = {
                DirectionsOverflowToggleRow(
                    hiddenCount = plan.hidden.size,
                    expanded = overflowExpanded,
                    overflowTally = overflowTally,
                    onToggle = requireNotNull(onToggleOverflow),
                    narrowDrawer = narrowDrawer,
                )
            }
            if (narrowDrawer) row()
            else JGroupItem(GroupPosition.of(plan.visible.size, totalRows)) { row() }
        }
    }
}

private fun androidx.compose.foundation.lazy.LazyListScope.pinnedSidebarSection(
    pinned: List<Session>,
    narrowDrawer: Boolean,
    keyPrefix: String,
    headerKey: String,
    headingTestTag: String?,
    row: @Composable (Session, GroupPosition) -> Unit,
) {
    if (pinned.isEmpty()) return
    item(key = headerKey) {
        val label = stringResource(R.string.assistant_pinned)
        if (narrowDrawer) NarrowSidebarSubHeading(label, if (headingTestTag != null) Modifier.testTag(headingTestTag) else Modifier)
        else JSectionHeader(label, count = pinned.size)
    }
    itemsIndexed(pinned, key = { _, session -> keyPrefix + session.key.path }) { index, session ->
        row(session, GroupPosition.of(index, pinned.size))
    }
}

@Composable
private fun LazyItemScope.ArrangeConversationItem(
    session: Session,
    position: GroupPosition,
    drag: ConversationDragState,
    canMoveUp: Boolean,
    canMoveDown: Boolean,
    onMoveUp: () -> Unit,
    onMoveDown: () -> Unit,
    named: String?,
) {
    val id = session.sessionId
    val lifted = drag.lifted(id)
    val shape = PersonaTheme.shapes.cardShape
    val backing = PersonaTheme.palette.surfaceOpaque
    val elevation = with(androidx.compose.ui.platform.LocalDensity.current) { ConversationLiftElevation.toPx() }
    val modifier = if (lifted) {
        Modifier.zIndex(1f).graphicsLayer {
            val lift = drag.liftOf(id)
            translationY = drag.translation(id)
            shadowElevation = elevation * lift
            scaleX = 1f + ConversationLiftScale * lift
            scaleY = scaleX
            this.shape = shape
            clip = true
        }.drawBehind {
            drawOutline(shape.createOutline(size, layoutDirection, this), backing.copy(alpha = backing.alpha * drag.liftOf(id)))
        }
    } else Modifier.animateItem(placementSpec = conversationPlacement())
    Box(modifier.conversationDragAfterLongPress(drag, id)) {
        JGroupItem(if (lifted) GroupPosition.Single else position) {
            val up = stringResource(R.string.assistant_arrange_move_up)
            val down = stringResource(R.string.assistant_arrange_move_down)
            val dragDescription = stringResource(R.string.assistant_arrange_drag)
            val moves = listOfNotNull(
                CustomAccessibilityAction(up) { onMoveUp(); true }.takeIf { canMoveUp },
                CustomAccessibilityAction(down) { onMoveDown(); true }.takeIf { canMoveDown },
            )
            JRow(named ?: session.conversationTitle(conversationWords()),
                subtitle = session.lastText?.takeIf { it.isNotBlank() },
                leading = {
                    Column(
                        Modifier.width(ConversationHandleWidth).heightIn(min = Tokens.MinTouch.android)
                            .conversationDragHandle(drag, id)
                            .testTag("conversation-arrange-handle-$id")
                            .semantics(mergeDescendants = true) {
                                contentDescription = dragDescription
                                customActions = moves
                            },
                        horizontalAlignment = Alignment.CenterHorizontally,
                        verticalArrangement = Arrangement.Center,
                    ) {
                        ConversationGrip(if (drag.dragging == id) PersonaTheme.palette.ink2 else PersonaTheme.palette.ink3)
                    }
                },
                trailing = {
                    JIconButton(PhIcons.ArrowUp, up, onMoveUp, enabled = canMoveUp,
                        modifier = Modifier.testTag("conversation-arrange-up-$id"))
                    JIconButton(PhIcons.ArrowDown, down, onMoveDown, enabled = canMoveDown,
                        modifier = Modifier.testTag("conversation-arrange-down-$id"))
                }, chevron = false)
        }
    }
}

@Composable
private fun conversationPlacement() = if (PersonaTheme.reduceMotion) null else PersonaTheme.motion.enter<IntOffset>()
private val ConversationHandleWidth = GripWidth + Tokens.Space.Standard.m
private val ConversationLiftElevation = Tokens.Space.Standard.s
private const val ConversationLiftScale = 0.02f

/**
 * One conversation of the history (iOS `AssistantSidebar.row`). A swipe left archives non-leader chats ([onArchive]; not the main one or a leader).
 * Its menu (⋯, or a long press) shows what it last said and when, over iOS's items: Pin / Unpin ([onLeader]), Rename…
 * ([onRename]), Archive, Copy session ID, Copy diagnostics ([onDiagnostics]) and End… while it runs ([onEnd]). [counts]
 * is what the leader has open (#4331).
 */
@Composable
internal fun ConversationRow(
    session: Session, selected: Boolean, onOpen: (() -> Unit)?, onEnd: (() -> Unit)?,
    modifier: Modifier = Modifier, position: GroupPosition = GroupPosition.Single,
    leader: Boolean = false, onLeader: (() -> Unit)? = null,
    pinned: Boolean = false, onPin: (() -> Unit)? = null,
    onEndDirectionAndPin: (() -> Unit)? = null,
    onCopy: () -> Unit = {}, onArchive: (() -> Unit)? = null,
    onDelete: (() -> Unit)? = null,
    onArrange: (() -> Unit)? = null,
    onNewGroup: (() -> Unit)? = null,
    onMoveToGroup: (() -> Unit)? = null,
    onRemoveFromGroup: (() -> Unit)? = null,
    onRename: (() -> Unit)? = null, onEditTags: (() -> Unit)? = null, onDiagnostics: (() -> Unit)? = null,
    counts: String? = null, named: String? = null, origin: String? = session.origin,
    /** A 常驻 lead's caret that folds its to-dos open (#4352, DirectionRows.kt), before its ⋯; null: none. */
    disclosure: (@Composable () -> Unit)? = null,
    /** Any Agent under this lead is working, even if the conversation's own turn is idle (#6230): the row spins. */
    working: Boolean = false,
    /** The sentence a search found, its match marked. Replaces the last message (and, on the compact drawer, the counts). */
    said: AnnotatedString? = null,
    /** Outside directions are presentation only: no conversation swipe, long press, overflow or action sheet. */
    menuEnabled: Boolean = true,
    /** A direction without a Persona conversation has no read / working state of its own to label. */
    showState: Boolean = true,
    /** Narrow non-merged drawer renders the flat single-line Web Mobile tree row across Glass, Brief, and Board. */
    compact: Boolean = false,
    /** Reserves the leading tree disclosure slot (used by narrow Pinned leads so status dots align vertically). */
    reserveLeadingSlot: Boolean = false,
    /** Shows a lightweight direction indicator badge on direction rows in orthogonal mode (#32533). */
    showDirectionMark: Boolean = false,
    /** Uses consolidated Pin/Unpin + Direction… menu semantics when orthogonal pins are supported (#32533). */
    orthogonalPins: Boolean = false,
) {
    var menu by remember { mutableStateOf(false) }
    // What opened an automatic chat takes precedence; a user's own chat keeps its latest message's channel mark (#5196).
    val source = automaticConversationOrigin(origin)
    // The extension that opened it, whose own icon its mark draws once it is there (#10358).
    val opener = ConversationOpener.of(session, origin)
    val channels = LocalChannels.current
    val channel = remember(session.channels, channels) { ChannelSources.latest(session.channels, channels) }
    val sourceMark: (@Composable () -> Unit)? = source?.let { s -> { ConversationOriginMark(s, opener) } }
        ?: channel?.let { c -> { JChannelMark(c, size = MarkSize.Inline) } }
    val archivedLabel = if (session.archived) stringResource(R.string.assistant_archived) else null
    val accessory: (@Composable () -> Unit)? = if (sourceMark == null && archivedLabel == null && !showDirectionMark) null else {
        {
            if (showDirectionMark) {
                JIcon(
                    icon = PersonaIcons.goal,
                    contentDescription = stringResource(R.string.assistant_direction_badge),
                    modifier = Modifier.testTag("conversation-direction-mark-${session.sessionId}"),
                    size = Tokens.Size.markS,
                    tint = PersonaTheme.palette.ink3,
                )
            }
            archivedLabel?.let { Text(it, style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink3, maxLines = 1) }
            sourceMark?.invoke()
        }
    }
    // [named]: a direction's name, shown instead of its leader conversation's title
    val title = named ?: session.conversationTitle(conversationWords())
    // One activity mark for the whole row (#6230): an own needs-you / unread / working turn still wins; otherwise a lead
    // with anything running under it (the tree's `running`, an Agent at work, #6626) spins.
    val ownStatus = session.conversationStatus()
    val leadActive = working && ownStatus != Status.NeedsYou && ownStatus != Status.Unread && ownStatus != Status.Working
    // A hub title's day and kind ("1101 | Fix | ") in the quiet ink across every style, so the topic is what the eye finds.
    val dated = ConversationTitle.parse(title)
    val resources = androidx.compose.ui.platform.LocalResources.current
    val swipe = onArchive?.takeIf { menuEnabled && !leader }?.let {
        SwipeAction(stringResource(R.string.assistant_archive), PersonaIcons.archive, Status.Working, it)
    }
    val deliveryHint = if (said == null) assistantDeliveryHint(session) else null
    val openMenu: (() -> Unit)? = if (menuEnabled) ({ menu = true }) else null
    if (compact) {
        val dotStatus = compactConversationDotStatus(ownStatus, working, showState)
        val emphasized = selected || (showState && (ownStatus == Status.Unread || ownStatus == Status.NeedsYou))
        val muted = showState && ownStatus == Status.Offline
        SidebarCompactConversationRow(
            data = CompactConversationRowData(
                session = session,
                titleLead = dated?.head,
                titleTopic = dated?.topic ?: title,
                dotStatus = dotStatus,
                emphasized = emphasized,
                muted = muted,
                selected = selected,
                reserveLeadingSlot = reserveLeadingSlot,
                compactHint = if (said == null) deliveryHint ?: counts else null,
                time = historyTime(session.updated, resources),
                said = said,
            ),
            onOpen = onOpen,
            openMenu = openMenu,
            swipe = swipe,
            modifier = modifier,
            leadingDisclosure = disclosure,
            accessory = accessory,
        )
    } else if (LocalHomeDrawer.current) JSwipeActions(modifier, end = swipe) {
        Column {
            JSidebarHistoryRow(dated?.topic ?: title, ownStatus, selected, onOpen, openMenu,
                stringResource(R.string.assistant_conversation_actions), hint = if (said == null) deliveryHint ?: counts else null, hintMark = said,
                titleAccessory = accessory, titleLead = dated?.head, trailingAccessory = disclosure, working = leadActive)
            ConversationTagLabels(session, Modifier.padding(horizontal = Tokens.Space.l).padding(bottom = Tokens.Space.xs))
        }
    } else JSwipeActions(modifier, end = swipe) { JGroupItem(position) {
        val selectedIconTint = if (PersonaTheme.style == AppStyle.Brief) PersonaTheme.palette.ink else PersonaTheme.palette.accent
        val selectedSemantics = if (selected) Modifier.semantics(mergeDescendants = true) { this.selected = true } else Modifier
        Column(Modifier.selectedRow(selected, includeSemantics = false)) {
            // The time goes on the line under the title, with the state: beside the title it left the title two or three
            // characters in the wide window's 300dp list (2026-11-02), and a narrow drawer cut it short too.
            JRow(dated?.topic ?: title, modifier = selectedSemantics.swipeActionSemantics(), onClick = onOpen, onLongClick = openMenu,
                titleAccessory = accessory, titleLead = dated?.head,
                subtitle = if (said == null) deliveryHint ?: session.lastText?.takeIf { it.isNotBlank() } else null,
                subtitleMark = said,
                leading = {
                    if (leadActive) JSpinner(Modifier.size(Tokens.Size.iconXS), color = PersonaTheme.palette.accent, stroke = SpinnerTokens.compactStroke)
                    else JIcon(PhIcons.ChatCircle, null,
                        selected = selected, tint = if (selected) selectedIconTint else PersonaTheme.palette.ink2)
                },
                trailing = {
                    disclosure?.invoke()
                    openMenu?.let { JIconButton(PhIcons.DotsThree, stringResource(R.string.assistant_conversation_actions), it) }
                }, chevron = false)
            ConversationTagLabels(session, Modifier.padding(start = rowTitleStart, end = rowPadding, bottom = Tokens.Space.xs))
            // Under the title, not the icon: a fixed 16dp put it under the icon in glass and board and past it in brief.
            Row(Modifier.padding(start = rowTitleStart, end = rowPadding, bottom = 10.dp.dense),
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s), verticalAlignment = Alignment.CenterVertically) {
                if (showState) StatusLabel(ownStatus)
                counts?.let { Text(it, style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink3, maxLines = 1) }
                historyTime(session.updated, resources)?.let { time ->
                    Text(time, Modifier.weight(1f), style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink3,
                        maxLines = 1, overflow = TextOverflow.Ellipsis, textAlign = TextAlign.End)
                }
            }
        }
    } }
    if (menu && menuEnabled) JActionSheet(
        title = title, onDismiss = { menu = false },
        actions = conversationActions(androidx.compose.ui.platform.LocalResources.current, leader, session.isLive, onLeader, onCopy, onEnd,
            onArchive, onRename = onRename, onEditTags = onEditTags, onDiagnostics = onDiagnostics, onArrange = onArrange,
            onDelete = onDelete, glass = true, pinned = pinned, onPin = onPin, onEndDirectionAndPin = onEndDirectionAndPin,
            onNewGroup = onNewGroup, onMoveToGroup = onMoveToGroup, onRemoveFromGroup = onRemoveFromGroup,
            orthogonalPins = orthogonalPins),
        // The long press's preview (iOS's context menu): what it last said (the row shows only the title) and when.
        preview = session.lastText?.let { persona.core.domain.plainMarkdown(it) }?.takeIf { it.isNotBlank() },
        previewCaption = historyTime(session.updated, resources),
    )
}

/**
 * What opened an automatic chat: Lark's official brand for /agent, otherwise the source's icon (#5196). A chat an
 * extension opened ([opener]) draws that extension's own icon instead once it is there, named "From <its name>"
 * (#10358, ConversationOpener.kt); until then, and for every fallback, the origin's mark and words stay.
 */
@Composable
private fun ConversationOriginMark(source: AssistantConversationOrigin, opener: ConversationOpener? = null, withText: Boolean = false) {
    val drawn = rememberDrawnOpener(opener, source)
    val label = originMarkLabel(source, drawn?.name, androidx.compose.ui.platform.LocalResources.current)
    if (withText) JSourceLine(label) { OriginIcon(source, drawn, label) }
    else OriginIcon(source, drawn, label)
}

/** The first user message uses the drawer's exact mark, label, manager and icon fallbacks. */
fun conversationOpeningSource(session: Session): (@Composable () -> Unit)? {
    val source = automaticConversationOrigin(session.origin)
    if (source != AssistantConversationOrigin.LarkAgent && source != AssistantConversationOrigin.Extension) return null
    val opener = ConversationOpener.of(session)
    return { ConversationOriginMark(source, opener, withText = true) }
}

@Composable
private fun OriginIcon(source: AssistantConversationOrigin, drawn: DrawnOpener?, label: String) {
    if (drawn != null) {
        JSourceMark(label, size = MarkSize.Inline, picture = drawn.picture)
    } else if (source == AssistantConversationOrigin.LarkAgent) {
        JSourceMark(label, brand = Brand.Lark, size = MarkSize.Inline)
    } else {
        val icon = when (source) {
            AssistantConversationOrigin.Inbox -> PersonaIcons.inbox
            AssistantConversationOrigin.Task -> PersonaIcons.schedule
            AssistantConversationOrigin.LarkAgent -> PersonaIcons.mention
            AssistantConversationOrigin.Spawned -> PersonaIcons.forkChat
            AssistantConversationOrigin.Extension -> PersonaIcons.plugins
            AssistantConversationOrigin.Other -> PersonaIcons.ai
        }
        JIcon(icon, label, size = Tokens.Size.markS, tint = PersonaTheme.palette.ink2)
    }
}

/**
 * The history row's menu, in iOS's order (`AssistantSidebar.row`): "Pin" / "Unpin" (making a chat a leader or ending
 * that, when it can), "Rename…", "Archive" (when it can be), "Copy session ID", "Copy diagnostics", then "End…" while it
 * runs. Each is there only with its action. [glass]: iOS's icons for the copy and End… (decision 8: Brief and Board keep
 * theirs).
 */
internal fun conversationActions(
    resources: android.content.res.Resources, leader: Boolean, live: Boolean, onLeader: (() -> Unit)?, onCopy: () -> Unit,
    onEnd: (() -> Unit)?, onArchive: (() -> Unit)? = null, onRename: (() -> Unit)? = null,
    onEditTags: (() -> Unit)? = null, onDiagnostics: (() -> Unit)? = null, glass: Boolean = false,
    onArrange: (() -> Unit)? = null, onDelete: (() -> Unit)? = null,
    pinned: Boolean = false, onPin: (() -> Unit)? = null, onEndDirectionAndPin: (() -> Unit)? = null,
    onNewGroup: (() -> Unit)? = null, onMoveToGroup: (() -> Unit)? = null, onRemoveFromGroup: (() -> Unit)? = null,
    orthogonalPins: Boolean = false,
): List<JAction> =
    buildList {
        val hasGroupActions = !leader && (onNewGroup != null || onMoveToGroup != null || onRemoveFromGroup != null)
        if (hasGroupActions) {
            onNewGroup?.let {
                add(JAction(resources.getString(R.string.assistant_group_new), PersonaIcons.add, onClick = it))
            }
            onMoveToGroup?.let {
                add(JAction(resources.getString(R.string.assistant_group_move_to), PersonaIcons.groupChat, onClick = it))
            }
            onRemoveFromGroup?.let {
                add(JAction(resources.getString(R.string.assistant_group_remove_from), PersonaIcons.close, onClick = it))
            }
        }
        var needsGroupSeparator = hasGroupActions
        fun addWithGroupSep(action: JAction) {
            if (needsGroupSeparator) {
                add(action.copy(separatorBefore = true))
                needsGroupSeparator = false
            } else {
                add(action)
            }
        }
        if (!leader) {
            onPin?.let {
                addWithGroupSep(JAction(
                    resources.getString(if (pinned) R.string.assistant_unpin_conversation else R.string.assistant_pin_conversation),
                    if (pinned) PersonaIcons.pinned else PersonaIcons.pin,
                    onClick = it,
                ))
            }
            onLeader?.let {
                addWithGroupSep(JAction(
                    resources.getString(if (orthogonalPins) R.string.assistant_direction_membership_menu else R.string.assistant_make_leader),
                    PersonaIcons.goal,
                    separatorBefore = orthogonalPins && onPin != null,
                    onClick = it,
                ))
            }
        } else {
            val pinOrConvert = if (orthogonalPins) onPin else onEndDirectionAndPin
            val pinOrConvertLabel = when {
                orthogonalPins && pinned -> R.string.assistant_unpin_conversation
                orthogonalPins -> R.string.assistant_pin_conversation
                else -> R.string.assistant_convert_direction_to_pin
            }
            val pinOrConvertIcon = if (orthogonalPins && pinned) PersonaIcons.pinned else PersonaIcons.pin
            pinOrConvert?.let {
                add(JAction(resources.getString(pinOrConvertLabel), pinOrConvertIcon, onClick = it))
            }
            onLeader?.let {
                add(JAction(
                    resources.getString(if (orthogonalPins) R.string.assistant_direction_membership_menu else R.string.assistant_end_leader),
                    PersonaIcons.goal,
                    separatorBefore = orthogonalPins && pinOrConvert != null,
                    onClick = it,
                ))
            }
        }
        onRename?.let { addWithGroupSep(JAction(resources.getString(R.string.assistant_rename_menu), PersonaIcons.edit, onClick = it)) }
        onEditTags?.let { addWithGroupSep(JAction(resources.getString(R.string.assistant_edit_tags_menu), PersonaIcons.edit, onClick = it)) }
        onArrange?.let { addWithGroupSep(JAction(resources.getString(R.string.assistant_arrange_chats), PhIcons.ChatsCircle, onClick = it)) }
        onArchive?.let { addWithGroupSep(JAction(resources.getString(R.string.assistant_archive), PersonaIcons.archive, onClick = it)) }
        addWithGroupSep(JAction(resources.getString(R.string.assistant_copy_session_id), if (glass) PersonaIcons.id else PhIcons.Copy, onClick = onCopy))
        onDiagnostics?.let { add(JAction(resources.getString(R.string.assistant_copy_diagnostics), PersonaIcons.diagnostics, onClick = it)) }
        onDelete?.let {
            add(JAction(resources.getString(R.string.assistant_delete_menu), PersonaIcons.delete,
                destructive = true, separatorBefore = true, onClick = it))
        }
        if (onEnd != null && live) add(JAction(resources.getString(R.string.assistant_end_menu), if (glass) PersonaIcons.end else PhIcons.Stop,
            destructive = true, separatorBefore = onDelete == null, onClick = onEnd))
    }

/**
 * The drawer's main conversation, with its pending count or status. Its menu copies the session ID and
 * diagnostics, and can end the session while it runs.
 */
@Composable
private fun MainConversationRow(main: Session?, selected: Boolean, hasMain: Boolean, onMain: () -> Unit, onEnd: (() -> Unit)?, onCopy: () -> Unit,
    onEditTags: (() -> Unit)? = null, onDiagnostics: (() -> Unit)? = null, said: AnnotatedString? = null,
    activity: MainSidebarActivity? = null, disclosure: (@Composable () -> Unit)? = null, compact: Boolean = false,
) {
    var menu by remember { mutableStateOf(false) }
    val status = main?.conversationStatus()
    val pending = activity?.pending ?: main?.pendingInteractions ?: 0
    val title = stringResource(if (activity == null) R.string.assistant_main_conversation else R.string.assistant_main_chat)
    Column {
        Row(verticalAlignment = Alignment.CenterVertically) {
            if (compact && disclosure != null) {
                Box(Modifier.padding(start = Tokens.Space.xs).width(compactDisclosureSlotWidth()),
                    contentAlignment = Alignment.Center) { disclosure() }
            }
            JRow(title, modifier = Modifier.weight(1f), onClick = onMain, onLongClick = main?.let { { menu = true } }, selected = selected,
                subtitle = if (main == null && !hasMain) stringResource(R.string.assistant_start_main) else null,
                subtitleMark = said,
                leadingIcon = PersonaIcons.home, leading = activity?.let { { MainSidebarAvatar(it.running) } }, chevron = false,
                trailing = if (main == null && disclosure == null && pending == 0) null else ({
                    Row(horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s), verticalAlignment = Alignment.CenterVertically) {
                        if (pending > 0) {
                            val label = activity?.pendingLabel()
                            JBadge(pending, if (label == null) Modifier else Modifier.clearAndSetSemantics { contentDescription = label })
                        } else if (status != null && ((status == Status.Working && activity == null) || status == Status.NeedsYou || status == Status.Unread)) {
                            StatusLabel(status)
                        }
                        if (!compact) disclosure?.invoke()
                        if (main != null) JIconButton(PhIcons.DotsThree, stringResource(R.string.assistant_conversation_actions), { menu = true })
                    }
                }))
        }
        if (main != null) ConversationTagLabels(main,
            Modifier.padding(start = rowTitleStart, end = rowPadding, bottom = Tokens.Space.xs))
    }
    if (menu && main != null) JActionSheet(
        title = title, onDismiss = { menu = false },
        actions = conversationActions(androidx.compose.ui.platform.LocalResources.current, leader = false, live = main.isLive,
            onLeader = null, onCopy = onCopy, onEnd = onEnd, onEditTags = onEditTags, onDiagnostics = onDiagnostics,
            glass = true),
    )
}

@Composable
private fun AllChatsSidebarRow(
    narrowDrawer: Boolean,
    expanded: Boolean,
    unarchivedChatCount: Int?,
    onClick: () -> Unit,
) {
    val label = stringResource(R.string.assistant_all_chats)
    val countDescription = unarchivedChatCount?.let {
        pluralStringResource(R.plurals.assistant_unarchived_chat_count, it, it)
    }
    if (narrowDrawer) {
        NarrowSidebarUtilityRow(
            title = label,
            icon = if (expanded) PersonaIcons.expand else PersonaIcons.groupChat,
            onClick = onClick,
            modifier = Modifier.testTag("sidebar-all-chats"),
            trailingCount = unarchivedChatCount,
            trailingCountDescription = countDescription,
            trailingCountTestTag = "sidebar-all-chats-total",
        )
    } else {
        JGroupItem(GroupPosition.Single) {
            DrawerItem(
                title = label,
                icon = if (expanded) PhIcons.CaretDown else PhIcons.ChatsCircle,
                trailingCount = unarchivedChatCount,
                trailingCountDescription = countDescription,
                trailingCountTestTag = "sidebar-all-chats-total",
                modifier = Modifier.testTag("sidebar-all-chats"),
                onClick = onClick,
            )
        }
    }
}

@Composable
private fun DrawerItem(title: String, icon: PhIcon, onClick: () -> Unit, selected: Boolean = false) {
    JRow(title, leadingIcon = icon, onClick = onClick, selected = selected)
}

@Composable
private fun DrawerItem(
    title: String,
    icon: PhIcon,
    trailingCount: Int?,
    trailingCountDescription: String?,
    trailingCountTestTag: String? = null,
    modifier: Modifier = Modifier,
    onClick: () -> Unit,
    selected: Boolean = false,
) {
    val palette = PersonaTheme.palette
    JRow(
        title = title,
        modifier = modifier,
        leadingIcon = icon,
        onClick = onClick,
        selected = selected,
        chevron = true,
        trailing = trailingCount?.let { count ->
            {
                Text(
                    text = count.toString(),
                    modifier = Modifier
                        .then(if (trailingCountTestTag != null) Modifier.testTag(trailingCountTestTag) else Modifier)
                        .semantics {
                            if (trailingCountDescription != null) contentDescription = trailingCountDescription
                        },
                    style = PersonaTheme.type.micro,
                    color = palette.ink2,
                    maxLines = 1,
                    softWrap = false,
                )
            }
        },
    )
}

@Composable
private fun DrawerItem(title: String, icon: PhIcon, badge: Int, onClick: () -> Unit, selected: Boolean = false) {
    JRow(
        title,
        leadingIcon = icon,
        onClick = onClick,
        selected = selected,
        trailing = if (badge > 0) ({ JBadge(badge) }) else null
    )
}

@Composable
internal fun AssistantDemoNotice() = JNotice(stringResource(R.string.assistant_demo_notice), title = stringResource(R.string.assistant_demo_title), icon = PhIcons.Info)

@Composable
internal fun AssistantDemo(navigator: Navigator) {
    val words = demoWords()
    val repository = remember { DemoAssistantRepository(words) }
    val messages by repository.outbox.collectAsStateWithLifecycle()
    AssistantScreen(navigator, repository, repository, repository::start, demo = true,
        chatContent = { session ->
            LazyColumn(Modifier.fillMaxSize(), contentPadding = PaddingValues(16.dp.dense), verticalArrangement = Arrangement.spacedBy(12.dp.dense)) {
                items(messages.filter { it.session == session }, key = { it.clientMessageId }) { message ->
                    UserBubble(message.text)
                }
                item { Text(stringResource(R.string.assistant_demo_reply), style = PersonaTheme.type.callout, color = PersonaTheme.palette.ink2) }
            }
        })
}
