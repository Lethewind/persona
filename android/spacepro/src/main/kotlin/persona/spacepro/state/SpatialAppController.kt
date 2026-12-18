package persona.spacepro.state

import android.content.Context
import android.view.View
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import kotlinx.serialization.json.JsonObject
import persona.core.contracts.CoreText
import persona.core.contracts.HubScope
import persona.core.contracts.ImageLimits
import persona.core.contracts.ImageLimitsTable
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.Machine
import persona.core.contracts.Resolution
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.SessionReviewRequest
import persona.core.contracts.TerminalEvent
import persona.core.contracts.api.AgentLauncher
import persona.core.contracts.api.AssistantSearchResult
import persona.core.contracts.api.ChatComposerService
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.InboxAssistantTransport
import persona.core.contracts.api.ItemsErrorKind
import persona.core.contracts.api.KnowledgeKind
import persona.core.contracts.api.MessageTransport
import persona.core.contracts.api.ResolveOutcome
import persona.core.contracts.api.ReviewApi
import persona.core.contracts.api.SshHostKey
import persona.core.contracts.api.TasksApi
import persona.core.contracts.api.TerminalSize
import persona.core.contracts.api.UsageDay
import persona.core.domain.answer.AnswerAction
import persona.core.domain.answer.AnswerDraft
import persona.core.hub.HubWebViewAuth
import persona.core.hub.PairedHub
import persona.spacepro.hooks.PicoOsHooks
import persona.spacepro.i18n.SpatialLocale
import persona.spacepro.pairing.ParsedPairingInput
import persona.spacepro.pairing.QrPairingScanActivity
import persona.spacepro.photo.PhotoCaptureActivity
import persona.spacepro.photo.PhotoFailure
import persona.spacepro.remote.ScreenPhase
import persona.spacepro.tunnel.SpaceProSshTunnel
import persona.spacepro.tunnel.SpaceProTunnelStore
import persona.spacepro.tunnel.SshTunnelForm
import persona.spacepro.ui.NativeSpatialWorkbenchDestinations
import java.io.File

/**
 * Facade state holder coordinating Persona's native PICO Space Pro multi-window cockpit.
 * Delegates lifecycle, transport, streaming, messaging, parity, knowledge, review, terminal,
 * photo, and dictation responsibilities to focused internal coordinators sharing [SpatialHubRuntime]
 * strictly under the canonical lock hierarchy (`hubStorageLock -> terminalGridsLock`).
 */
class SpatialAppController(
    private val scope: CoroutineScope = CoroutineScope(SupervisorJob() + Dispatchers.IO),
) {
    private val _state = MutableStateFlow(SpatialUiState())
    val state: StateFlow<SpatialUiState> = _state.asStateFlow()

    private val runtime = SpatialHubRuntime()

    /** Injectable override for deterministic unit tests of SpacePro independent session reviews. */
    internal var reviewApiOverride: ReviewApi?
        get() = runtime.reviewApiOverride
        set(value) { runtime.reviewApiOverride = value }

    /** Injectable override for deterministic unit tests of Saved Prompts. */
    internal var savedPromptsApiOverride: persona.core.contracts.api.SavedPromptsApi?
        get() = savedPromptsCoordinator.apiOverride
        set(value) { savedPromptsCoordinator.apiOverride = value }

    /** Injectable manager-scoped factory override for deterministic multi-assistant Saved Prompts tests. */
    internal var savedPromptsApiFactoryOverride: ((manager: String?) -> persona.core.contracts.api.SavedPromptsApi?)?
        get() = savedPromptsCoordinator.apiFactoryOverride
        set(value) { savedPromptsCoordinator.apiFactoryOverride = value }

    /** Injectable override for deterministic unit tests of Starred Messages. */
    internal var starredMessagesApiOverride: persona.core.contracts.api.StarredMessagesApi?
        get() = starredMessagesCoordinator.apiOverride
        set(value) { starredMessagesCoordinator.apiOverride = value }

    /** Injectable manager-scoped factory override for deterministic multi-assistant Starred Messages tests. */
    internal var starredMessagesApiFactoryOverride: ((manager: String?) -> persona.core.contracts.api.StarredMessagesApi?)?
        get() = starredMessagesCoordinator.apiFactoryOverride
        set(value) { starredMessagesCoordinator.apiFactoryOverride = value }
    /** Injectable override for deterministic unit tests of Agent lifecycle operations. */
    internal var agentOperationsOverride: persona.core.contracts.api.AgentOperations?
        get() = agentLifecycleCoordinator.agentOperationsOverride
        set(value) { agentLifecycleCoordinator.agentOperationsOverride = value }

    /** Injectable override for deterministic unit tests of Agent session archives. */
    internal var agentArchivesOverride: persona.core.contracts.api.AgentArchives?
        get() = agentLifecycleCoordinator.agentArchivesOverride
        set(value) { agentLifecycleCoordinator.agentArchivesOverride = value }

    /** Bounded backoff delays (ms) for `/items` tail-load recovery (#22336); injectable for fast tests. */
    internal var itemsAutoRetryDelaysMs: LongArray
        get() = sessionStreamCoordinator.itemsAutoRetryDelaysMs
        set(value) { sessionStreamCoordinator.itemsAutoRetryDelaysMs = value }

    /** The headset's SSH tunnel: its route and device key, and the tunnels pairing and the live connection go through. */
    private val sshTunnel = SpaceProSshTunnel().also { tunnel ->
        tunnel.onRouteChanged = { connectionCoordinator.applySshRoute() }
    }

    /** Settings › Connection › SSH tunnel, with the tunnel's status. */
    val sshTunnelView: Flow<SshTunnelForm> get() = sshTunnel.view

    private val parityCoordinator = SpatialParityCoordinator(
        hubStorageLock = runtime.hubStorageLock,
        state = _state,
        defaultScope = scope,
        currentGenLocked = { runtime.lifecycleGen },
        activeScopeLocked = { runtime.hubCoroutineScope },
        activeLiveConnectionLocked = { runtime.activeLiveConnection },
        activeDemoHubLocked = { runtime.activeDemoHub },
        activeChatTransportLocked = { runtime.activeChatTransport },
        activeInboxTransportLocked = { runtime.activeInboxTransport },
        activeTasksApiLocked = { runtime.activeTasksApi },
        activeExtensionManagementLocked = { runtime.activeExtensionManagement },
        activeTokenLocked = { runtime.activeToken },
        activeHubUrlLocked = { runtime.activeHubUrl },
        isCurrentHubGen = runtime::isCurrentHubGen,
        isCurrentLiveConnection = runtime::isCurrentLiveConnection,
        onSelectAssistantSession = ::selectAssistantSession,
    )

    private val knowledgeAndFilesCoordinator = SpatialKnowledgeAndFilesCoordinator(
        hubStorageLock = runtime.hubStorageLock,
        state = _state,
        defaultScope = scope,
        currentGenLocked = { runtime.lifecycleGen },
        activeScopeLocked = { runtime.hubCoroutineScope },
        activeLiveConnectionLocked = { runtime.activeLiveConnection },
        activeDemoHubLocked = { runtime.activeDemoHub },
        activeHubScopeLocked = { runtime.activeHubScope },
        activeTokenLocked = { runtime.activeToken },
        activeHubUrlLocked = { runtime.activeHubUrl },
        isCurrentLiveConnection = runtime::isCurrentLiveConnection,
    )

    private val savedPromptsCoordinator = SpatialSavedPromptsCoordinator(
        hubStorageLock = runtime.hubStorageLock,
        state = _state,
        defaultScope = scope,
        currentGenLocked = { runtime.lifecycleGen },
        activeScopeLocked = { runtime.hubCoroutineScope },
        activeLiveConnectionLocked = { runtime.activeLiveConnection },
        activeDemoHubLocked = { runtime.activeDemoHub },
        isCurrentHubGen = runtime::isCurrentHubGen,
    )

    private val starredMessagesCoordinator = SpatialStarredMessagesCoordinator(
        hubStorageLock = runtime.hubStorageLock,
        state = _state,
        defaultScope = scope,
        currentGenLocked = { runtime.lifecycleGen },
        activeScopeLocked = { runtime.hubCoroutineScope },
        activeLiveConnectionLocked = { runtime.activeLiveConnection },
        activeDemoHubLocked = { runtime.activeDemoHub },
        isCurrentHubGen = runtime::isCurrentHubGen,
        onNavigateToVerifiedMessage = { snapshot, hubGen ->
            if (!runtime.isCurrentHubGen(hubGen)) return@SpatialStarredMessagesCoordinator
            val key = snapshot.source.sessionKey
            if (snapshot.conversation == persona.core.contracts.api.StarredConversation.Assistant) {
                val known = _state.value.sessions.any { it.key == key }
                if (known) {
                    selectPrimaryDestination(PrimaryDestination.Assistant)
                    selectAssistantSession(key)
                } else {
                    openAssistantSearchResult(
                        sessionKey = key,
                        title = snapshot.title.ifBlank { snapshot.speaker },
                        updatedAt = snapshot.writtenAt,
                        manager = snapshot.sourceManager,
                    )
                }
            } else {
                sessionStreamCoordinator.ensureAgentSessionStub(
                    sessionKey = key,
                    title = snapshot.title.ifBlank { snapshot.speaker },
                    updatedAt = snapshot.writtenAt,
                )
                openAgentInSubwindow(key, SubwindowTab.Chat)
            }
        },
    )

    internal var snapshotRefreshOverrideForTest: ((expectedHubGen: Long, onComplete: ((Boolean) -> Unit)?) -> Unit)? = null

    private val agentLifecycleCoordinator: SpatialAgentLifecycleCoordinator = SpatialAgentLifecycleCoordinator(
        hubStorageLock = runtime.hubStorageLock,
        state = _state,
        defaultScope = scope,
        currentGenLocked = { runtime.lifecycleGen },
        activeScopeLocked = { runtime.hubCoroutineScope },
        activeLiveConnectionLocked = { runtime.activeLiveConnection },
        activeDemoHubLocked = { runtime.activeDemoHub },
        activeHubScopeLocked = { runtime.activeHubScope },
        activeTokenLocked = { runtime.activeToken },
        activeHubUrlLocked = { runtime.activeHubUrl },
        isCurrentHubGen = runtime::isCurrentHubGen,
        onRequestSnapshotRefresh = { hubGen, onComplete ->
            val testOverride = snapshotRefreshOverrideForTest
            if (testOverride != null) {
                testOverride(hubGen, onComplete)
            } else {
                connectionCoordinator.requestLiveSnapshotRefresh(hubGen, onComplete)
            }
        },
        onOpenForkedSession = { hubGen, key -> sessionStreamCoordinator.openAgentInSubwindow(key, SubwindowTab.Chat, expectedHubGen = hubGen) },
        onSessionRemoved = { hubGen, key -> sessionStreamCoordinator.closeSubwindowIfInspecting(hubGen, key) },
        onClearPreservedSessionStubLocked = { key -> runtime.searchOpenedSessions.remove(key) },
        isPreservedStubLocked = { key -> key in runtime.searchOpenedSessions },
        onRegisterDemoSyntheticSessionLocked = { key, items ->
            runtime.demoSyntheticItems[key] = items.toMutableList()
        },
    )

    private val dictationCoordinator = SpatialDictationCoordinator(
        scope = scope,
        state = _state,
        getAppContext = { runtime.appContext },
        setAppContext = { runtime.appContext = it },
        hubDictationConfigProvider = {
            runtime.currentHubDictationConfig { _state.value.dictationSettings.shouldUseHub }
        },
        onSendMessage = ::sendMessage,
        onDispatchVoicePrompt = ::dispatchVoicePrompt,
        onInterruptSession = ::interruptSession,
    )

    /** High-frequency (~30 Hz) microphone meter stream isolated from [state] to avoid full-tree recompositions. */
    val voiceMeter: StateFlow<VoiceMeterFrame> get() = dictationCoordinator.voiceMeter

    private val photoCoordinator = SpatialPhotoCoordinator(
        state = _state,
        defaultScope = scope,
        activeScopeProvider = { runtime.hubCoroutineScope },
        activeHubScopeProvider = { runtime.activeHubScope },
        activeComposerProvider = { runtime.activeComposerService },
        activeImageLimitsProvider = { runtime.activeImageLimits() },
    )

    /** Turns a capture into the JPEG that goes up; replaced in tests, which cannot decode images. */
    internal var photoStager: suspend (File, ImageLimits) -> File
        get() = photoCoordinator.photoStager
        set(value) { photoCoordinator.photoStager = value }

    private val approvalCoordinator = SpatialApprovalAndReviewCoordinator(
        hubStorageLock = runtime.hubStorageLock,
        state = _state,
        defaultScope = scope,
        currentGenLocked = { runtime.lifecycleGen },
        activeScopeLocked = { runtime.hubCoroutineScope },
        activeHubScopeLocked = { runtime.activeHubScope },
        activeChatTransportLocked = { runtime.activeChatTransport },
        activeReviewApiLocked = { runtime.reviewApiOverride ?: runtime.activeReviewApi },
        onInteractionResolved = { interactionId, fallbackKey, hubGen, hubScope, transport, activeScope ->
            sessionStreamCoordinator.updatePendingInteraction(
                interactionId = interactionId,
                fallbackSessionKey = fallbackKey,
                expectedHubGen = hubGen,
                expectedHubScope = hubScope,
                chatTransport = transport,
                childScope = activeScope,
                reloadResolvedSession = true,
            )
        },
    )

    private val terminalCoordinator = SpatialTerminalCoordinator(
        hubStorageLock = runtime.hubStorageLock,
        terminalGridsLock = runtime.terminalGridsLock,
        state = _state,
        defaultScope = scope,
        currentGenLocked = { runtime.lifecycleGen },
        activeScopeLocked = { runtime.hubCoroutineScope },
        activeHubScopeLocked = { runtime.activeHubScope },
        activeTerminalTransportLocked = { runtime.activeTerminalTransport },
        isTerminalInUseLocked = { ui, key -> sessionStreamCoordinator.isTerminalInUseLocked(ui, key) },
        isTerminalTrackedLocked = { key -> sessionStreamCoordinator.isTerminalTrackedLocked(key) },
        markTerminalTrackedLocked = { key -> sessionStreamCoordinator.markTerminalTrackedLocked(key) },
        subscribeTerminalIfStillTracked = { hubGen, transport, sessionKey ->
            sessionStreamCoordinator.subscribeTerminalIfStillTracked(
                hubGen = hubGen,
                connection = null,
                terminalTransport = transport,
                sessionKey = sessionKey,
            )
        },
    )

    private val sessionStreamCoordinator: SpatialSessionStreamCoordinator = SpatialSessionStreamCoordinator(
        runtime = runtime,
        state = _state,
        defaultScope = scope,
        onSubscribeTerminalAtCurrentSize = { transport, key -> terminalCoordinator.subscribeAtCurrentSize(transport, key) },
        onApplyTerminalEvent = { event, expectedHubGen -> terminalCoordinator.applyTerminalEvent(event, expectedHubGen) },
        onEnsureTerminalPreview = { key -> terminalCoordinator.ensureTerminalPreview(key) },
        onRefreshSessionFiles = { key -> knowledgeAndFilesCoordinator.refreshSessionFiles(key) },
        onRefreshSessionReview = { key -> approvalCoordinator.refreshSessionReview(key) },
        onRecordWorkspaceUpdate = { ctx, transform -> recordWorkspaceUpdate(ctx ?: runtime.appContext, transform) },
        onRefreshLiveSnapshot = { hubGen, connection, hubScope, childScope, chatTransport, messageTransport, terminalTransport, inboxTransport ->
            connectionCoordinator.refreshLiveSnapshot(
                hubGen = hubGen,
                connection = connection,
                hubScope = hubScope,
                childScope = childScope,
                chatTransport = chatTransport,
                messageTransport = messageTransport,
                terminalTransport = terminalTransport,
                inboxTransport = inboxTransport,
            )
        },
        onRefreshHubParity = { hubGen, connection, childScope ->
            parityCoordinator.refreshHubParityFor(hubGen, connection, childScope)
        },
        onActiveAssistantChanged = {
            savedPromptsCoordinator.onActiveAssistantChanged()
            starredMessagesCoordinator.onActiveAssistantChanged()
        },
        onSavedPromptsEvent = { manager, hubGen -> savedPromptsCoordinator.onSavedPromptsEvent(manager, hubGen) },
        onStarredMessagesEvent = { manager, hubGen -> starredMessagesCoordinator.onStarredMessagesEvent(manager, hubGen) },
        onReconcileSessionsLocked = { incoming, complete, machineId ->
            agentLifecycleCoordinator.reconcileSessionsLocked(incoming, complete, machineId)
        },
    )

    private val messageSendCoordinator = SpatialMessageSendCoordinator(
        runtime = runtime,
        state = _state,
        defaultScope = scope,
        photoCoordinator = photoCoordinator,
        onLoadSessionItemsFor = { key, hubGen, transport, hubScope, activeScope ->
            sessionStreamCoordinator.loadSessionItemsFor(
                sessionKey = key,
                hubGen = hubGen,
                transport = transport,
                hubScope = hubScope,
                activeScope = activeScope,
            )
        },
        onOpenAgentInSubwindow = ::openAgentInSubwindow,
        onSendTerminalKeys = ::sendTerminalKeys,
    )

    private val connectionCoordinator: SpatialConnectionCoordinator = SpatialConnectionCoordinator(
        runtime = runtime,
        state = _state,
        defaultScope = scope,
        sshTunnel = sshTunnel,
        photoCoordinator = photoCoordinator,
        approvalCoordinator = approvalCoordinator,
        terminalCoordinator = terminalCoordinator,
        parityCoordinator = parityCoordinator,
        knowledgeAndFilesCoordinator = knowledgeAndFilesCoordinator,
        savedPromptsCoordinator = savedPromptsCoordinator,
        starredMessagesCoordinator = starredMessagesCoordinator,
        agentLifecycleCoordinator = agentLifecycleCoordinator,
        messageSendCoordinator = messageSendCoordinator,
        sessionStreamCoordinator = sessionStreamCoordinator,
        onCancelVoiceListening = ::cancelVoiceListening,
        onEnsureTerminalPreview = { key -> terminalCoordinator.ensureTerminalPreview(key) },
        onRefreshSessionReview = ::refreshSessionReview,
    )

    // ---- Bootstrap & Cockpit Navigation ----

    fun bootstrap(context: Context) {
        val app = context.applicationContext
        runtime.appContext = app
        val savedLang = SpatialLocale.loadSavedSelection(app)
        val savedAppearance = SpatialAppearance.fromPrefKey(SpatialLocale.loadAppearanceKey(app))
        val savedCollapsed = SpatialLocale.loadSidebarCollapsed(app)
        val savedWorkspace = SpatialWorkspacePrefs.load(app)
        _state.update {
            it.copy(
                selectedLanguageTag = savedLang,
                spatialAppearance = savedAppearance,
                sidebarCollapsed = savedCollapsed,
                savedWorkspace = savedWorkspace,
            )
        }
        val captures = File(app.cacheDir, PhotoCaptureActivity.CAPTURE_DIRECTORY)
        scope.launch(Dispatchers.IO) { sweepPhotoCaptures(captures) }
        sshTunnel.attach(SpaceProTunnelStore(app))
        val restored = connectionCoordinator.restoreSavedHubIfPresent(app)
        if (!restored) {
            probeLocalMacHub()
        }
    }

    fun selectPrimaryDestination(destination: PrimaryDestination) {
        if (_state.value.subwindowMode is SubwindowMode.AgentInspector) closeSubwindow()
        _state.update {
            it.copy(
                primaryDestination = destination,
                settingsOpen = false,
                activeWebDestination = null,
                forceWebParity = false,
            )
        }
    }

    fun openHubWebDestination(destination: HubWebDestination?, forceWeb: Boolean = false) {
        _state.update {
            it.copy(
                activeWebDestination = destination,
                forceWebParity = forceWeb,
                settingsOpen = false,
            )
        }
        if (destination != null && !forceWeb && destination in NativeSpatialWorkbenchDestinations) {
            if (destination == HubWebDestination.Knowledge) {
                knowledgeAndFilesCoordinator.refreshKnowledge()
            } else {
                refreshHubParity()
            }
        }
    }

    // ---- Knowledge, Files, and Hub Parity Workbenches ----

    fun selectKnowledgeKind(kind: KnowledgeKind) = knowledgeAndFilesCoordinator.selectKnowledgeKind(kind)
    fun refreshKnowledge() = knowledgeAndFilesCoordinator.refreshKnowledge()
    fun updateKnowledgeSearch(query: String) = knowledgeAndFilesCoordinator.updateKnowledgeSearch(query)
    fun openKnowledgeEntry(kind: KnowledgeKind, id: String) = knowledgeAndFilesCoordinator.openKnowledgeEntry(kind, id)
    fun closeKnowledgeEntry() = knowledgeAndFilesCoordinator.closeKnowledgeEntry()
    fun refreshSessionFiles(sessionKey: SessionKey) = knowledgeAndFilesCoordinator.refreshSessionFiles(sessionKey)
    fun toggleSessionFileDiff(sessionKey: SessionKey, path: String, staged: Boolean) =
        knowledgeAndFilesCoordinator.toggleSessionFileDiff(sessionKey, path, staged)

    fun refreshHubParity() = parityCoordinator.refreshHubParity()
    fun setInboxItemDone(itemId: String, done: Boolean) = parityCoordinator.setInboxItemDone(itemId, done)
    fun loadInboxThread(itemId: String, feedId: String? = null) = parityCoordinator.loadInboxThread(itemId, feedId)
    fun replyToInboxItem(itemId: String, feedId: String? = null, text: String) =
        parityCoordinator.replyToInboxItem(itemId, feedId, text)
    fun loadInboxDoneHistory(limit: Int = 30) = parityCoordinator.loadInboxDoneHistory(limit)
    fun createTodo(title: String) = parityCoordinator.createTodo(title)
    fun setTodoDone(todoId: String, done: Boolean) = parityCoordinator.setTodoDone(todoId, done)
    fun retryTodoTask(todoId: String) = parityCoordinator.retryTodoTask(todoId)
    fun answerTodoAsk(todoId: String, askedAt: String, optionLabel: String) =
        parityCoordinator.answerTodoAsk(todoId, askedAt, optionLabel)
    fun startTodoPlan(planId: String, todoId: String) =
        parityCoordinator.resolveTodoPlan(planId = planId, todoId = todoId, start = true)
    fun dismissTodoPlan(planId: String, todoId: String) =
        parityCoordinator.resolveTodoPlan(planId = planId, todoId = todoId, start = false)
    fun acceptTodoDelivery(todoId: String, askedAt: String) =
        parityCoordinator.acceptTodoDelivery(todoId, askedAt)
    fun refreshSecondOpinionStatus(targetKey: String, manager: String? = null) =
        approvalCoordinator.refreshSecondOpinionStatus(targetKey, manager)
    fun requestSecondOpinion(
        targetKey: String,
        request: persona.core.contracts.SecondOpinionRequest,
        manager: String? = null,
    ) = approvalCoordinator.requestSecondOpinion(targetKey, request, manager)
    fun refreshSavedPrompts() = savedPromptsCoordinator.refreshSavedPrompts()
    fun saveSavedPrompt(id: String?, name: String, text: String) =
        savedPromptsCoordinator.saveSavedPrompt(id = id, rawName = name, rawText = text)
    fun deleteSavedPrompt(
        id: String,
        expectedName: String? = null,
        expectedText: String? = null,
    ) = savedPromptsCoordinator.deleteSavedPrompt(id, expectedName, expectedText)
    fun moveSavedPrompt(id: String, delta: Int) = savedPromptsCoordinator.moveSavedPrompt(id, delta)
    fun refreshStarredIndex() = starredMessagesCoordinator.refreshStarredIndex()
    fun refreshStarredList(clearMutationError: Boolean = false) =
        starredMessagesCoordinator.refreshStarredList(clearMutationError)
    fun retryStarredMutationOrRefresh() = starredMessagesCoordinator.retryFailedMutationOrRefresh()
    fun toggleMessageStar(session: Session, row: TranscriptRow.MessageRow, speakerFallback: String) =
        starredMessagesCoordinator.toggleStar(session, row, speakerFallback)
    fun unstarSnapshot(snapshot: persona.core.contracts.api.StarredSnapshot) =
        starredMessagesCoordinator.unstarSnapshot(snapshot)
    fun openStarredSnapshot(snapshot: persona.core.contracts.api.StarredSnapshot) =
        starredMessagesCoordinator.openStarredSnapshot(snapshot)
    fun clearHighlightedMessage() {
        _state.update { if (it.highlightedMessageTarget != null) it.copy(highlightedMessageTarget = null) else it }
    }
    fun createNewAssistantChat() = parityCoordinator.createNewAssistantChat()
    suspend fun loadChatImage(sessionKey: SessionKey, itemId: String): ByteArray? =
        parityCoordinator.loadChatImage(sessionKey, itemId)
    suspend fun searchAssistantChats(query: String, limit: Int = 20): List<AssistantSearchResult> =
        parityCoordinator.searchAssistantChats(query, limit)

    // ---- Settings, Quick Switcher, Workspace Restore & Back Navigation ----

    fun openSettings(section: SettingsSection = SettingsSection.Connection) {
        if (_state.value.subwindowMode is SubwindowMode.AgentInspector) closeSubwindow()
        _state.update { it.copy(settingsOpen = true, settingsSection = section, activeWebDestination = null) }
    }

    fun closeSettings() {
        _state.update { it.copy(settingsOpen = false) }
    }

    fun openQuickSwitcher() {
        var opened = false
        _state.update {
            if (it.quickSwitcherAvailable) {
                opened = true
                it.copy(quickSwitcherOpen = true)
            } else it
        }
        if (opened && _state.value.starredMessages.supported) {
            starredMessagesCoordinator.refreshStarredList()
        }
    }

    fun closeQuickSwitcher() {
        _state.update { if (it.quickSwitcherOpen) it.copy(quickSwitcherOpen = false) else it }
    }

    fun toggleQuickSwitcher() {
        var opened = false
        _state.update {
            if (it.quickSwitcherAvailable) {
                val next = !it.quickSwitcherOpen
                opened = next
                it.copy(quickSwitcherOpen = next)
            } else it
        }
        if (opened && _state.value.starredMessages.supported) {
            starredMessagesCoordinator.refreshStarredList()
        }
    }

    fun focusComputerAgents(machineId: String) {
        if (machineId.isBlank()) return
        if (_state.value.subwindowMode != SubwindowMode.None) closeSubwindow()
        _state.update {
            it.copy(
                primaryDestination = PrimaryDestination.Agents,
                selectedMachineFilterId = machineId,
                settingsOpen = false,
                activeWebDestination = null,
                forceWebParity = false,
                quickSwitcherOpen = false,
            )
        }
    }

    fun restoreSavedWorkspace(context: Context): Boolean {
        val current = _state.value
        val resolved = SpatialWorkspacePrefs.resolveAvailable(current.savedWorkspace, current) ?: return false
        resolved.normalizedDetachedKeys.forEach { key -> popOutAgentWindow(context, key) }
        resolved.remoteScreenMachineId?.let { id ->
            current.machines.firstOrNull { it.id == id && it.online }?.let { machine ->
                openRemoteScreenWindow(context, machine)
            }
        }
        if (resolved.overviewOpen) {
            if (current.overviewWindowOpen) PicoOsHooks.recallOverviewWindow(context)
            else PicoOsHooks.openOverviewWindow(context)
        }
        resolved.activeAssistantSessionKey?.let(::selectAssistantSession)
        resolved.selectedMachineId?.let(::selectMachineFilter)
        resolved.agentFilter?.let(::selectAgentFilter)
        resolved.sidebarCollapsed?.let { collapsed ->
            _state.update { it.copy(sidebarCollapsed = collapsed) }
        }
        closeQuickSwitcher()
        return true
    }

    private fun recordWorkspaceUpdate(
        context: Context? = runtime.appContext,
        transform: (SpatialWorkspaceSnapshot) -> SpatialWorkspaceSnapshot,
    ) {
        val hubId = synchronized(runtime.hubStorageLock) { runtime.currentWorkspaceHubIdLocked() }
        var nextSnapshot: SpatialWorkspaceSnapshot? = null
        _state.update { current ->
            val updated = transform(current.savedWorkspace ?: SpatialWorkspaceSnapshot())
                .takeIf { it.hasAnyPreference }
            nextSnapshot = updated
            current.copy(savedWorkspace = updated)
        }
        val targetContext = context ?: return
        SpatialWorkspacePrefs.save(targetContext, nextSnapshot ?: SpatialWorkspaceSnapshot(), hubId = hubId)
    }

    fun handleBackNavigation(): Boolean {
        val current = _state.value
        if (current.quickSwitcherOpen) {
            closeQuickSwitcher()
            return true
        }
        if (current.subwindowMode != SubwindowMode.None) {
            closeSubwindow()
            return true
        }
        if (current.settingsOpen) {
            closeSettings()
            return true
        }
        if (current.activeWebDestination != null) {
            openHubWebDestination(null)
            return true
        }
        return false
    }

    fun selectSettingsSection(section: SettingsSection) {
        _state.update { it.copy(settingsSection = section) }
    }

    fun openManualPairingSettings() {
        _state.update { it.copy(settingsOpen = true, settingsSection = SettingsSection.Connection, activeWebDestination = null) }
    }

    fun updatePairingLinkInput(value: String) {
        _state.update { it.copy(pairingLinkInput = value, pairingStatus = PairingStatus.Idle) }
    }

    fun updatePairingTokenInput(value: String) {
        _state.update { it.copy(pairingTokenInput = value, pairingStatus = PairingStatus.Idle) }
    }

    fun setLanguageSelection(context: Context, tag: String) {
        SpatialLocale.saveSelection(context, tag)
        _state.update { it.copy(selectedLanguageTag = tag) }
        if (_state.value.workspaceMode == WorkspaceMode.Demo) {
            enterDemo(SpatialLocale.wrapContext(context, tag))
        }
    }

    fun dismissBannerNotice() {
        synchronized(runtime.hubStorageLock) {
            var clearedReceipt = false
            _state.update { current ->
                val next = current.withShownNoticeDismissed()
                if (current.approvalReceipt != null && next.approvalReceipt == null) {
                    clearedReceipt = true
                }
                next
            }
            if (clearedReceipt) approvalCoordinator.advanceReceiptSeqLocked()
        }
    }

    fun dismissApprovalReceipt() {
        synchronized(runtime.hubStorageLock) {
            approvalCoordinator.advanceReceiptSeqLocked()
            _state.update { it.copy(approvalReceipt = null) }
        }
    }

    // ---- Session Selection, Companion Windows, and Multi-Window Lifecycle ----

    fun selectAssistantSession(sessionKey: SessionKey) = sessionStreamCoordinator.selectAssistantSession(sessionKey)
    fun openAssistantSearchResult(
        sessionKey: SessionKey,
        title: String,
        updatedAt: String? = null,
        manager: String? = null,
    ) = sessionStreamCoordinator.openAssistantSearchResult(sessionKey, title, updatedAt, manager)

    fun selectMachineFilter(machineId: String?) {
        if (_state.value.subwindowMode is SubwindowMode.AgentInspector) closeSubwindow()
        _state.update { it.copy(selectedMachineFilterId = machineId) }
        recordWorkspaceUpdate { it.copy(selectedMachineId = machineId) }
    }

    fun selectAgentFilter(filter: AgentQuickFilter) {
        _state.update { it.copy(agentFilter = filter) }
        recordWorkspaceUpdate { it.copy(agentFilter = filter) }
    }

    fun updateDraft(sessionKey: SessionKey, draft: String) {
        _state.update { current -> current.copy(drafts = current.drafts + (sessionKey to draft)) }
    }

    fun toggleToolGroupExpanded(groupId: String) {
        _state.update { current ->
            val updated = if (groupId in current.expandedToolGroups) {
                current.expandedToolGroups - groupId
            } else {
                current.expandedToolGroups + groupId
            }
            current.copy(expandedToolGroups = updated)
        }
    }

    fun markPlanReviewed(interactionId: String) {
        _state.update { it.copy(reviewedPlanIds = it.reviewedPlanIds + interactionId) }
    }

    fun openAgentInSubwindow(sessionKey: SessionKey, tab: SubwindowTab = SubwindowTab.Chat) =
        sessionStreamCoordinator.openAgentInSubwindow(sessionKey, tab)
    fun switchSubwindowTab(tab: SubwindowTab) = sessionStreamCoordinator.switchSubwindowTab(tab)
    fun closeSubwindow() = sessionStreamCoordinator.closeSubwindow()
    fun reviewNextNeedsYou() = sessionStreamCoordinator.reviewNextNeedsYou()
    fun popOutAgentWindow(context: Context, sessionKey: SessionKey) =
        sessionStreamCoordinator.popOutAgentWindow(context, sessionKey)
    fun attachDetachedAgentWindow(sessionKey: SessionKey) =
        sessionStreamCoordinator.attachDetachedAgentWindow(sessionKey)
    fun detachAgentWindow(sessionKey: SessionKey) = sessionStreamCoordinator.detachAgentWindow(sessionKey)

    fun openRemoteScreenWindow(context: Context, machine: Machine) {
        synchronized(runtime.hubStorageLock) {
            val currentState = _state.value
            val isDemo = currentState.workspaceMode == WorkspaceMode.Demo
            val existing = currentState.remoteScreenTargets[machine.id]
            val webAccess = runtime.resolveHubWebAccessLocked()
            val liveUrl = webAccess?.hubUrl ?: runtime.activeLiveConnection?.route?.value?.endpoint?.url ?: runtime.activeHubUrl
            val isSystemTrusted = webAccess?.systemTrusted
                ?: RemoteScreenTargets.systemTrusted(runtime.activeFingerprint, liveUrl, runtime.activeSystemOrigins)
            val target = RemoteScreenTarget(
                machineId = machine.id,
                machineName = machine.displayName,
                hubUrl = liveUrl,
                bearerToken = runtime.activeToken,
                hubFingerprint = webAccess?.hubFingerprint ?: runtime.activeFingerprint,
                systemTrusted = isSystemTrusted,
                demoMode = isDemo,
                viewOnly = existing?.viewOnly ?: true,
                phase = existing?.phase ?: ScreenPhase.Unknown,
                os = RemoteScreenTargets.osOf(machine),
            )
            _state.update { current ->
                current.copy(
                    remoteScreenTargets = current.remoteScreenTargets + (machine.id to target),
                    activeRemoteScreenMachineId = machine.id,
                )
            }
        }
        recordWorkspaceUpdate(context) { it.copy(remoteScreenMachineId = machine.id) }
        PicoOsHooks.openDetachedRemoteScreenWindow(context, machine.id)
    }

    fun toggleRemoteScreenViewOnly(machineId: String? = null) {
        _state.update { current ->
            val target = if (machineId == null) current.remoteScreenTarget else current.remoteScreenTargetFor(machineId)
            if (target == null) return@update current
            val updated = target.copy(viewOnly = !target.viewOnly)
            current.copy(remoteScreenTargets = current.remoteScreenTargets + (target.machineId to updated))
        }
    }

    fun setRemoteScreenPhase(machineId: String, phase: ScreenPhase) {
        _state.update { current -> RemoteScreenTargets.withPhase(current, machineId, phase) }
    }

    fun setOverviewWindowOpen(open: Boolean) {
        _state.update { if (it.overviewWindowOpen == open) it else it.copy(overviewWindowOpen = open) }
        recordWorkspaceUpdate { it.copy(overviewOpen = open) }
    }

    fun toggleSidebarCollapsed(context: Context? = null) {
        val nextCollapsed = !_state.value.sidebarCollapsed
        _state.update { it.copy(sidebarCollapsed = nextCollapsed) }
        val app = (context ?: runtime.appContext)?.applicationContext
        if (app != null) {
            SpatialLocale.saveSidebarCollapsed(app, nextCollapsed)
        }
        recordWorkspaceUpdate(app) { it.copy(sidebarCollapsed = nextCollapsed) }
    }

    fun setSpatialAppearance(context: Context, appearance: SpatialAppearance) {
        SpatialLocale.saveAppearanceKey(context.applicationContext, appearance.prefKey)
        _state.update { it.copy(spatialAppearance = appearance) }
    }

    // ---- Voice Dictation & 3D Voice Orb ----

    fun startInlineDictation(context: Context, sessionKey: SessionKey, hostView: View? = null) =
        dictationCoordinator.startInlineDictation(context, sessionKey, hostView)
    fun stopInlineDictation(sendNow: Boolean = false) = dictationCoordinator.stopInlineDictation(sendNow)
    fun cancelInlineDictation() = dictationCoordinator.cancelInlineDictation()
    fun startVoiceListening(context: Context) = dictationCoordinator.startVoiceListening(context)
    fun stopVoiceListening(autoSend: Boolean = false) = dictationCoordinator.stopVoiceListening(autoSend)
    fun toggleVoiceListening(context: Context) = dictationCoordinator.toggleVoiceListening(context)
    fun toggleVoiceListening() = dictationCoordinator.toggleVoiceListening()
    fun cancelVoiceListening() = dictationCoordinator.cancelVoiceListening()
    fun clearVoiceTranscript() = dictationCoordinator.clearVoiceTranscript()
    fun requestRecordAudioPermission(context: Context) = dictationCoordinator.requestRecordAudioPermission(context)
    fun onRecordAudioPermissionResult(context: Context, granted: Boolean) =
        dictationCoordinator.onRecordAudioPermissionResult(context, granted)
    fun onVoicePermissionResult(context: Context, granted: Boolean) =
        dictationCoordinator.onRecordAudioPermissionResult(context, granted)
    fun sendVoiceTranscript() = dictationCoordinator.sendVoiceTranscript()
    fun interruptVoiceOrAssistant() = dictationCoordinator.interruptVoiceOrAssistant()
    fun dispatchQuickVoicePrompt(context: Context, prompt: String) =
        dictationCoordinator.dispatchQuickVoicePrompt(prompt)

    // ---- Messaging, Quick Agent Launch & Interrupt ----

    internal enum class SubmitResult { Sent, NoHub, NothingToSend, PhotosNotReady }

    fun sendMessage(sessionKey: SessionKey, rawText: String) = messageSendCoordinator.sendMessage(sessionKey, rawText)
    fun sendQuickPrompt(sessionKey: SessionKey, prompt: String) = messageSendCoordinator.sendQuickPrompt(sessionKey, prompt)
    internal fun submitMessage(sessionKey: SessionKey, rawText: String, withComposer: Boolean = true): SubmitResult =
        messageSendCoordinator.submitMessage(sessionKey, rawText, withComposer)
    fun dispatchVoicePrompt(prompt: String): Boolean = messageSendCoordinator.dispatchVoicePrompt(prompt)
    suspend fun quickAgentLaunchers(machineId: String): List<AgentLauncher> =
        messageSendCoordinator.quickAgentLaunchers(machineId)
    fun startQuickAgentSession(
        machineId: String? = null,
        agent: String = "claude",
        cwd: String? = null,
        launcherName: String? = null,
    ) = messageSendCoordinator.startQuickAgentSession(machineId, agent, cwd, launcherName)
    fun interruptSession(sessionKey: SessionKey) = messageSendCoordinator.interruptSession(sessionKey)

    // ---- Native Agent Session Lifecycle Operations (Wave 14) ----

    fun refreshAgentLifecyclePreferences() = agentLifecycleCoordinator.refreshPreferences()
    fun refreshArchivedAgentSessions(machineId: String? = null) =
        agentLifecycleCoordinator.refreshArchivedSessions(machineId)
    fun toggleAgentPin(sessionKey: SessionKey) = agentLifecycleCoordinator.togglePin(sessionKey)
    fun toggleAgentMute(sessionKey: SessionKey) = agentLifecycleCoordinator.toggleMute(sessionKey)
    fun renameAgentSession(sessionKey: SessionKey, title: String) =
        agentLifecycleCoordinator.renameAgentSession(sessionKey, title)
    fun forkAgentSession(sessionKey: SessionKey) = agentLifecycleCoordinator.forkAgentSession(sessionKey)
    fun closeAgentSession(sessionKey: SessionKey) = agentLifecycleCoordinator.closeAgentSession(sessionKey)
    fun deleteAgentSession(sessionKey: SessionKey) = agentLifecycleCoordinator.deleteAgentSession(sessionKey)
    fun archiveAgentSession(sessionKey: SessionKey) = agentLifecycleCoordinator.archiveAgentSession(sessionKey)
    fun restoreArchivedAgentSession(sessionKey: SessionKey) =
        agentLifecycleCoordinator.restoreArchivedSession(sessionKey)
    fun verifyUncertainAgentSession(sessionKey: SessionKey) =
        agentLifecycleCoordinator.verifyUncertainSession(sessionKey)
    fun dismissAgentLifecycleError(sessionKey: SessionKey? = null) =
        agentLifecycleCoordinator.dismissError(sessionKey)

    // ---- Connection, Pairing, Demo, SSH Tunnel & WebView Auth ----

    fun reconnectHub() = connectionCoordinator.reconnectHub()
    fun refreshLiveSnapshot() = connectionCoordinator.requestLiveSnapshotRefresh()
    fun probeLocalMacHub(endpoint: String = DEFAULT_LOCAL_HUB_URL) = connectionCoordinator.probeLocalMacHub(endpoint)
    fun connectDetectedLocalHub(context: Context) = connectionCoordinator.connectDetectedLocalHub(context)
    internal fun pairFromPrivateHandoff(context: Context, link: String) =
        connectionCoordinator.pairFromPrivateHandoff(context, link)
    fun startPasswordLogin(context: Context, hubAddress: String) =
        connectionCoordinator.startPasswordLogin(context, hubAddress)
    fun enterDemo(context: Context) = connectionCoordinator.enterDemo(context)
    fun exitDemo() = connectionCoordinator.exitDemo()
    fun onQrPairingScanned(context: Context, scannedText: String) =
        connectionCoordinator.onQrPairingScanned(context, scannedText)
    internal fun queueReplacementIfPaired(parsed: ParsedPairingInput, hasStoredHub: Boolean): Boolean =
        connectionCoordinator.queueReplacementIfPaired(parsed, hasStoredHub)
    fun confirmPendingPairLink(context: Context) = connectionCoordinator.confirmPendingPairLink(context)
    fun dismissPendingPairLink() = connectionCoordinator.dismissPendingPairLink()
    fun pairFromInputs(
        context: Context,
        rawLink: String = _state.value.pairingLinkInput,
        manualToken: String = _state.value.pairingTokenInput,
    ) = connectionCoordinator.pairFromInputs(context, rawLink, manualToken)
    fun disconnectHub(context: Context) = connectionCoordinator.disconnectHub(context)
    suspend fun prepareWebViewSession(
        hubUrl: String,
        fallbackToken: String,
        forceRefresh: Boolean = false,
    ): HubWebViewAuth.WebViewAuthSession? =
        connectionCoordinator.prepareWebViewSession(hubUrl, fallbackToken, forceRefresh)
    suspend fun signHubResourceUrl(target: String, fresh: Boolean = false): String? =
        connectionCoordinator.signHubResourceUrl(target, fresh)

    fun loadSshKey() { scope.launch { sshTunnel.loadKey() } }
    fun editSshTunnel(
        host: String? = null,
        port: String? = null,
        user: String? = null,
        targetHost: String? = null,
        targetPort: String? = null,
    ) = sshTunnel.edit(host, port, user, targetHost, targetPort)
    fun setSshAlways(on: Boolean) { scope.launch { val _ = sshTunnel.setAlways(on) } }
    fun testAndSaveSshTunnel(trust: SshHostKey? = null) { scope.launch { val _ = sshTunnel.testAndSave(trust) } }
    fun dismissSshQuestion() = sshTunnel.dismissQuestion()
    fun deleteSshTunnel() { scope.launch { val _ = sshTunnel.delete() } }

    // ---- Photos, Approvals, Reviews, Terminals & Session Streaming ----

    fun attachPhoto(context: Context, sessionKey: SessionKey) = photoCoordinator.attachPhoto(context, sessionKey)
    internal fun beginPhotoCapture(sessionKey: SessionKey): String? = photoCoordinator.beginPhotoCapture(sessionKey)
    fun onPhotoCaptured(sessionKey: SessionKey, photoId: String, file: File) =
        photoCoordinator.onPhotoCaptured(sessionKey, photoId, file)
    internal suspend fun uploadStagedPhoto(sessionKey: SessionKey, photoId: String, staged: File) =
        photoCoordinator.uploadStagedPhoto(sessionKey, photoId, staged)
    fun onPhotoCaptureFailed(sessionKey: SessionKey, photoId: String, reason: PhotoFailure) =
        photoCoordinator.onPhotoCaptureFailed(sessionKey, photoId, reason)
    fun removePendingPhoto(sessionKey: SessionKey, photoId: String) =
        photoCoordinator.removePendingPhoto(sessionKey, photoId)
    fun retryPendingPhoto(context: Context, sessionKey: SessionKey, photoId: String) =
        photoCoordinator.retryPendingPhoto(context, sessionKey, photoId)
    internal fun sweepPhotoCaptures(
        directory: File,
        sweptBefore: Long = System.currentTimeMillis() - SpatialPhotoCoordinator.CAPTURE_SWEEP_GRACE_MILLIS,
    ) = photoCoordinator.sweepPhotoCaptures(directory, sweptBefore)

    fun toggleSessionReviewPicker(sessionKey: SessionKey) = approvalCoordinator.toggleSessionReviewPicker(sessionKey)
    fun openSessionReviewPicker(sessionKey: SessionKey) = approvalCoordinator.openSessionReviewPicker(sessionKey)
    fun closeSessionReviewPicker(sessionKey: SessionKey) = approvalCoordinator.closeSessionReviewPicker(sessionKey)
    fun refreshSessionReview(sessionKey: SessionKey) = approvalCoordinator.refreshSessionReview(sessionKey)
    fun startSessionReview(sessionKey: SessionKey, request: SessionReviewRequest = SessionReviewRequest()) =
        approvalCoordinator.startSessionReview(sessionKey, request)
    fun resolveInteraction(
        interaction: Interaction,
        action: AnswerAction,
        draft: AnswerDraft = AnswerDraft(),
    ) = approvalCoordinator.resolveInteraction(interaction, action, draft)

    fun sendTerminalKeys(sessionKey: SessionKey, keys: List<String>, text: String = "") =
        terminalCoordinator.sendTerminalKeys(sessionKey, keys, text)
    fun setTerminalViewport(sessionKey: SessionKey, role: TerminalPanelRole, size: TerminalSize) =
        terminalCoordinator.setTerminalViewport(sessionKey, role, size)
    fun releaseTerminalViewport(sessionKey: SessionKey, role: TerminalPanelRole) =
        terminalCoordinator.releaseTerminalViewport(sessionKey, role)
    internal fun applyTerminalEvent(event: TerminalEvent, expectedHubGen: Long? = null) =
        terminalCoordinator.applyTerminalEvent(event, expectedHubGen)

    fun loadSessionItems(sessionKey: SessionKey) = sessionStreamCoordinator.loadSessionItems(sessionKey)
    fun retrySessionItems(sessionKey: SessionKey) = sessionStreamCoordinator.retrySessionItems(sessionKey)
    internal fun buildSessionSubscribePayload(sessionKey: SessionKey): JsonObject =
        sessionStreamCoordinator.buildSessionSubscribePayload(sessionKey)

    fun handleIncomingCommand(context: Context, command: PicoOsHooks.ResolvedIntentCommand) {
        when (command) {
            PicoOsHooks.ResolvedIntentCommand.OpenAssistant -> selectPrimaryDestination(PrimaryDestination.Assistant)
            PicoOsHooks.ResolvedIntentCommand.OpenAgents -> selectPrimaryDestination(PrimaryDestination.Agents)
            PicoOsHooks.ResolvedIntentCommand.ReviewNeedsYou -> reviewNextNeedsYou()
            PicoOsHooks.ResolvedIntentCommand.StartQrPairing -> QrPairingScanActivity.launch(context)
            PicoOsHooks.ResolvedIntentCommand.StartVoiceInput -> {
                PicoOsHooks.openVoiceOrbWindow(context)
                startVoiceListening(context)
            }
            PicoOsHooks.ResolvedIntentCommand.EnterDemo -> enterDemo(context)
            is PicoOsHooks.ResolvedIntentCommand.PairLink -> onQrPairingScanned(context, command.link)
            is PicoOsHooks.ResolvedIntentCommand.OpenAgentWindow -> {
                val target = if (!command.machineId.isNullOrBlank() && !command.sessionId.isNullOrBlank()) {
                    SessionKey(command.machineId, command.sessionId)
                } else {
                    _state.value.agentSessions.firstOrNull()?.key
                }
                if (target != null) popOutAgentWindow(context, target)
            }
            is PicoOsHooks.ResolvedIntentCommand.OpenRemoteScreen -> {
                val requestedId = command.machineId?.trim()?.takeIf(String::isNotEmpty)
                val machine = RemoteScreenTargets.machineForRequest(_state.value, requestedId)
                val boundId = requestedId ?: _state.value.activeRemoteScreenMachineId
                when {
                    machine != null -> openRemoteScreenWindow(context, machine)
                    boundId != null -> PicoOsHooks.openDetachedRemoteScreenWindow(context, boundId)
                }
            }
        }
    }

    // ---- JVM Test Hooks ----

    internal fun installLiveTransportsForTest(
        hubScope: HubScope,
        transport: MessageTransport,
        composer: ChatComposerService?,
        workspaceMode: WorkspaceMode = WorkspaceMode.Live("https://hub.example.com", hubScope.hubId, ConnectionState.Online),
        imageLimits: ImageLimitsTable = ImageLimitsTable.Standard,
        sessions: List<Session> = emptyList(),
        chatTransport: ChatTransport? = null,
        inboxTransport: InboxAssistantTransport? = null,
        tasksApi: TasksApi? = null,
        hubParity: HubParitySnapshot? = null,
    ) {
        synchronized(runtime.hubStorageLock) {
            runtime.activeHubScope = hubScope
            runtime.activeMessageTransport = transport
            runtime.activeComposerService = composer
            if (chatTransport != null) runtime.activeChatTransport = chatTransport
            if (inboxTransport != null) runtime.activeInboxTransport = inboxTransport
            if (tasksApi != null) runtime.activeTasksApi = tasksApi
            runtime.activeImageLimits = { imageLimits }
            sessionStreamCoordinator.clearAutoRetryLocked()
            approvalCoordinator.clearResolvingCountsLocked()
        }
        _state.update { current ->
            current.copy(
                workspaceMode = workspaceMode,
                sessions = sessions,
                resolvingInteractionIds = emptySet(),
                interactionAckResetGenerations = emptyMap(),
                hubParity = hubParity ?: current.hubParity,
            )
        }
    }

    internal fun activeItemsAutoRetryCountForTest(): Int = sessionStreamCoordinator.activeItemsAutoRetryCountForTest()
    internal fun retryOpIdCountForTest(): Int = messageSendCoordinator.retryOpIdCountForTest()
    internal fun activeTerminalSessionsSnapshot(): Set<SessionKey> = sessionStreamCoordinator.activeTerminalSessionsSnapshot()
    internal fun subscribedSessionsSnapshot(): Set<SessionKey> = sessionStreamCoordinator.subscribedSessionsSnapshot()
    internal fun currentLifecycleGenForTest(): Long = synchronized(runtime.hubStorageLock) { runtime.lifecycleGen }

    internal fun seedTestStateForTest(
        state: SpatialUiState,
        subscribed: Set<SessionKey> = emptySet(),
        activeTerminals: Set<SessionKey> = emptySet(),
    ) {
        synchronized(runtime.hubStorageLock) {
            _state.value = state
            synchronized(runtime.terminalGridsLock) {
                sessionStreamCoordinator.seedTrackingForTestLocked(subscribed, activeTerminals)
            }
        }
    }

    internal fun simulateInlineDictationForTest(sessionKey: SessionKey, baseDraft: String, voice: VoiceOrbState) =
        dictationCoordinator.simulateInlineDictationForTest(sessionKey, baseDraft, voice)

    internal fun applyInteractionResolvedForTest(interactionId: String) =
        sessionStreamCoordinator.updatePendingInteraction(interactionId = interactionId)

    internal fun applyServerEventForTest(event: ServerEvent, expectedHubGen: Long? = null) =
        sessionStreamCoordinator.applyServerEventForTest(event, expectedHubGen)

    internal fun reconcileLiveSnapshotForTest(
        machines: List<Machine>? = null,
        sessions: List<Session>? = null,
        interactions: List<Interaction>? = null,
        mainAssistantId: String? = null,
    ) {
        val (hubGen, confirmedRemovals) = synchronized(runtime.hubStorageLock) {
            val res = connectionCoordinator.reconcileLiveSnapshotLocked(
                machines = machines,
                sessions = sessions,
                interactions = interactions,
                mainAssistantId = mainAssistantId,
            )
            runtime.lifecycleGen to res.confirmedRemovalKeys
        }
        confirmedRemovals.forEach { key ->
            sessionStreamCoordinator.closeSubwindowIfInspecting(hubGen, key)
        }
    }

    internal fun reconcileMachineSessionsForTest(machineId: String, sessions: List<Session>) {
        val (hubGen, confirmedRemovals) = synchronized(runtime.hubStorageLock) {
            runtime.recordSessionsEventLocked(machineId, sessions)
            val removals = agentLifecycleCoordinator.reconcileSessionsLocked(sessions, complete = false, machineId = machineId)
            removals.forEach { runtime.searchOpenedSessions.remove(it) }
            _state.update { current ->
                current.copy(sessions = runtime.mergeMachineSessionsEventLocked(current.sessions, machineId, sessions))
            }
            runtime.lifecycleGen to removals
        }
        confirmedRemovals.forEach { key ->
            sessionStreamCoordinator.closeSubwindowIfInspecting(hubGen, key)
        }
    }

    internal fun ensureAgentSessionStubForTest(sessionKey: SessionKey, title: String) {
        sessionStreamCoordinator.ensureAgentSessionStub(sessionKey, title)
    }

    companion object {
        internal const val DEMO_WORKSPACE_HUB_ID = "demo"
        const val DEFAULT_LOCAL_HUB_URL = SpatialHubEndpoints.DEFAULT_LOCAL_HUB_URL
        internal const val SSH_TUNNEL_STAGE = SpatialErrorFormatting.SSH_TUNNEL_STAGE
        internal const val SSH_TUNNEL_FAILED = SpatialErrorFormatting.SSH_TUNNEL_FAILED
        internal val ITEMS_AUTO_RETRY_DELAYS_MS = SpatialErrorFormatting.ITEMS_AUTO_RETRY_DELAYS_MS

        val shared: SpatialAppController = SpatialAppController()

        internal fun mergeSessionItems(existing: List<Item>, incoming: List<Item>): List<Item> =
            SpatialParityCodecs.mergeSessionItems(existing, incoming)
        internal fun parseHubDictationSettings(assistantJson: JsonObject): HubDictationSettings =
            SpatialParityCodecs.parseHubDictationSettings(assistantJson)
        internal fun filterAllowedHubUrls(address: String, candidates: List<String> = emptyList()): List<String> =
            SpatialHubEndpoints.filterAllowedHubUrls(address, candidates)
        internal fun pairedHubUrls(paired: PairedHub, previous: SecureHubStore.StoredHub?, loopback: Boolean): List<String> =
            SpatialHubEndpoints.pairedHubUrls(paired, previous, loopback)
        internal fun prioritizeLoopbackUrls(urls: List<String>): List<String> =
            SpatialHubEndpoints.prioritizeLoopbackUrls(urls)
        internal fun resolveHubWebAccess(
            liveUrl: String,
            allAllowedUrls: List<String>,
            token: String,
            fingerprint: String?,
            systemOrigins: Set<String>,
        ): HubWebAccess? = SpatialHubEndpoints.resolveHubWebAccess(liveUrl, allAllowedUrls, token, fingerprint, systemOrigins)
        fun buildAuthenticatedWebUrl(access: HubWebAccess, path: String): String? =
            SpatialHubEndpoints.buildAuthenticatedWebUrl(access, path)
        internal fun parseLocalHealthPayload(endpoint: String, bodyText: String): LocalHubProbeState =
            SpatialHubEndpoints.parseLocalHealthPayload(endpoint, bodyText)
        internal fun parseInboxItems(root: JsonObject): List<InboxItemSummary> =
            SpatialParityCodecs.parseInboxItems(root)
        internal fun parseDirectionSummaries(root: JsonObject): List<DirectionSummary> =
            SpatialParityCodecs.parseDirectionSummaries(root)
        internal fun summarizeTokenUsage(days: List<UsageDay>, activeWindowsCount: Int = 0): TokenUsageSummary =
            SpatialParityCodecs.summarizeTokenUsage(days, activeWindowsCount)
        internal fun normalizeQuickAgentId(rawAgent: String): String =
            SpatialParityCodecs.normalizeQuickAgentId(rawAgent)
        internal fun buildApprovalReceipt(
            interaction: Interaction,
            submitted: Resolution,
            outcome: ResolveOutcome,
        ): SpatialApprovalReceipt? = SpatialParityCodecs.buildApprovalReceipt(interaction, submitted, outcome)
        internal fun formatCoreText(text: CoreText, languageTag: String = ""): String =
            SpatialErrorFormatting.formatCoreText(text, languageTag)
        internal fun formatPairingFailure(error: Throwable, languageTag: String = ""): String =
            SpatialErrorFormatting.formatPairingFailure(error, languageTag)
        internal fun formatUserFacingError(error: Throwable, languageTag: String = ""): String =
            SpatialErrorFormatting.formatUserFacingError(error, languageTag)
        internal fun classifySpatialItemsError(error: Throwable): Pair<ItemsErrorKind, Boolean> =
            SpatialErrorFormatting.classifySpatialItemsError(error)
    }
}
