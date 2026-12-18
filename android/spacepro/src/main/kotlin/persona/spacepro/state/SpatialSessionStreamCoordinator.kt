package persona.spacepro.state

import android.content.Context
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import persona.core.contracts.HubScope
import persona.core.contracts.Interaction
import persona.core.contracts.InteractionEvent
import persona.core.contracts.InteractionReansweredEvent
import persona.core.contracts.InteractionResolvedEvent
import persona.core.contracts.ItemsEvent
import persona.core.contracts.MachinesEvent
import persona.core.contracts.MessageSendStateEvent
import persona.core.contracts.SavedPromptsEvent
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.SessionRowEvent
import persona.core.contracts.SessionsEvent
import persona.core.contracts.StarredMessagesEvent
import persona.core.contracts.TerminalEvent
import persona.core.contracts.TodoSendStateEvent
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.ItemsErrorKind
import persona.core.contracts.api.ItemsQuery
import persona.core.contracts.api.TerminalTransport
import persona.core.hub.HttpInboxAssistantTransport
import persona.core.hub.HttpMessageTransport
import persona.core.hub.HubTerminalTransport
import persona.core.hub.OkHttpHubConnection
import persona.spacepro.hooks.PicoOsHooks

internal data class SubscriptionWireDelta(
    val hubGen: Long,
    val connection: OkHttpHubConnection?,
    val terminalTransport: HubTerminalTransport?,
    val subscribeSessions: List<SessionKey> = emptyList(),
    val unsubscribeSessions: List<SessionKey> = emptyList(),
    val unsubscribeTerminals: List<SessionKey> = emptyList(),
)

/**
 * Coordinates session `/items` tail-loading with bounded auto-retry, reference-counted multi-window
 * subscription deltas, double-checked wire dispatch, server-event projection, and coalesced refreshes.
 *
 * Lock ordering invariant: ALWAYS acquires `runtime.hubStorageLock` before `runtime.terminalGridsLock`.
 */
internal class SpatialSessionStreamCoordinator(
    private val runtime: SpatialHubRuntime,
    private val state: MutableStateFlow<SpatialUiState>,
    private val defaultScope: CoroutineScope,
    private val onSubscribeTerminalAtCurrentSize: (TerminalTransport, SessionKey) -> Boolean,
    private val onApplyTerminalEvent: (TerminalEvent, Long?) -> Unit,
    private val onEnsureTerminalPreview: (SessionKey) -> Unit,
    private val onRefreshSessionFiles: (SessionKey) -> Unit,
    private val onRefreshSessionReview: (SessionKey) -> Unit,
    private val onRecordWorkspaceUpdate: (Context?, (SpatialWorkspaceSnapshot) -> SpatialWorkspaceSnapshot) -> Unit,
    private val onRefreshLiveSnapshot: suspend (
        hubGen: Long,
        connection: OkHttpHubConnection,
        hubScope: HubScope,
        childScope: CoroutineScope,
        chatTransport: ChatTransport,
        messageTransport: HttpMessageTransport,
        terminalTransport: HubTerminalTransport,
        inboxTransport: HttpInboxAssistantTransport,
    ) -> Unit,
    private val onRefreshHubParity: (hubGen: Long, connection: OkHttpHubConnection, childScope: CoroutineScope) -> Unit,
    private val onActiveAssistantChanged: () -> Unit = {},
    private val onSavedPromptsEvent: (manager: String?, hubGen: Long) -> Unit = { _, _ -> },
    private val onStarredMessagesEvent: (manager: String?, hubGen: Long) -> Unit = { _, _ -> },
    private val onReconcileSessionsLocked: (incoming: List<Session>, complete: Boolean, machineId: String?) -> List<SessionKey> = { _, _, _ -> emptyList() },
) {
    private val subscribedSessions = mutableSetOf<SessionKey>()
    private val activeTerminalSessions = mutableSetOf<SessionKey>()
    /** Reference count per session key so multiple detached windows for the same session do not drop subscriptions. */
    private val detachedAgentWindows = mutableMapOf<SessionKey, Int>()
    private val itemsAutoRetryJobs = mutableMapOf<SessionKey, Job>()
    private val itemsAutoRetryAttempts = mutableMapOf<SessionKey, Int>()
    private var eventCollectorJob: Job? = null
    private var wsSnapshotRefreshJob: Job? = null
    private var wsParityRefreshJob: Job? = null

    /** Bounded backoff delays (ms) for `/items` tail-load recovery (#22336); injectable for fast deterministic tests. */
    var itemsAutoRetryDelaysMs: LongArray = SpatialErrorFormatting.ITEMS_AUTO_RETRY_DELAYS_MS

    fun subwindowSessionKey(ui: SpatialUiState): SessionKey? = when (val mode = ui.subwindowMode) {
        is SubwindowMode.AgentInspector -> mode.sessionKey
        is SubwindowMode.NeedsYouReviewer -> mode.interactionId?.let { id ->
            ui.pendingInteractions.firstOrNull { it.id == id }?.sessionKey
        }
        SubwindowMode.None, SubwindowMode.PicoHooks -> null
    }

    /** Caller MUST hold `runtime.terminalGridsLock`. */
    fun isSessionInUseLocked(ui: SpatialUiState, sessionKey: SessionKey): Boolean {
        val usedByAssistant = ui.selectedAssistantSessionKey == sessionKey
        val usedByInspector = (ui.subwindowMode as? SubwindowMode.AgentInspector)?.sessionKey == sessionKey
        val usedByReviewer = subwindowSessionKey(ui) == sessionKey
        val usedByDetached = (detachedAgentWindows[sessionKey] ?: 0) > 0
        return usedByAssistant || usedByInspector || usedByReviewer || usedByDetached
    }

    /** Caller MUST hold `runtime.terminalGridsLock`. */
    fun isTerminalInUseLocked(ui: SpatialUiState, sessionKey: SessionKey): Boolean {
        val inspector = ui.subwindowMode as? SubwindowMode.AgentInspector
        val usedByInspector = inspector?.sessionKey == sessionKey && inspector.tab == SubwindowTab.Terminal
        val usedByDetached = (detachedAgentWindows[sessionKey] ?: 0) > 0
        return usedByInspector || usedByDetached
    }

    /** Caller MUST hold `runtime.terminalGridsLock`. */
    fun isTerminalTrackedLocked(sessionKey: SessionKey): Boolean = sessionKey in activeTerminalSessions

    /** Caller MUST hold `runtime.terminalGridsLock`. */
    fun markTerminalTrackedLocked(sessionKey: SessionKey) {
        activeTerminalSessions += sessionKey
    }

    /** Caller MUST hold `runtime.terminalGridsLock`. */
    fun snapshotAndTrackReconnectLocked(
        newlySelectedAssistant: SessionKey?,
        reviewerChanged: Boolean,
        nextReviewerKey: SessionKey?,
    ): Pair<List<SessionKey>, List<SessionKey>> {
        newlySelectedAssistant?.let { subscribedSessions += it }
        if (reviewerChanged) {
            nextReviewerKey?.let { subscribedSessions += it }
        }
        return subscribedSessions.toList() to activeTerminalSessions.toList()
    }

    fun selectAssistantSession(sessionKey: SessionKey) {
        val delta = synchronized(runtime.hubStorageLock) {
            val previous = state.value.selectedAssistantSessionKey
            state.update {
                it.copy(
                    selectedAssistantSessionKey = sessionKey,
                    settingsOpen = false,
                    activeWebDestination = null,
                )
            }
            buildCleanupDeltaLocked(
                candidateKeys = if (previous != null && previous != sessionKey) listOf(previous) else emptyList(),
                subscribeKey = sessionKey,
            )
        }
        dispatchWireDelta(delta)
        loadSessionItems(sessionKey)
        onActiveAssistantChanged()
        onRecordWorkspaceUpdate(null) { it.copy(activeAssistantSessionKey = sessionKey) }
    }

    /** Ensures an archived/unlisted Agent session row exists in state before opening the inspector for a verified star. */
    fun ensureAgentSessionStub(
        sessionKey: SessionKey,
        title: String,
        updatedAt: String? = null,
    ) {
        if (sessionKey.machineId.isBlank() || sessionKey.sessionId.isBlank()) return
        synchronized(runtime.hubStorageLock) {
            state.update { current ->
                if (current.sessions.any { it.key == sessionKey }) {
                    current
                } else {
                    val stub = Session(
                        machineId = sessionKey.machineId,
                        sessionId = sessionKey.sessionId,
                        title = title,
                        status = "done",
                        assistant = false,
                        updatedAt = updatedAt,
                    )
                    runtime.searchOpenedSessions[sessionKey] = stub
                    current.copy(sessions = current.sessions + stub)
                }
            }
        }
    }

    fun openAssistantSearchResult(
        sessionKey: SessionKey,
        title: String,
        updatedAt: String? = null,
        manager: String? = null,
    ) {
        if (sessionKey.machineId.isBlank() || sessionKey.sessionId.isBlank()) return
        synchronized(runtime.hubStorageLock) {
            state.update { current ->
                if (current.sessions.any { it.key == sessionKey }) {
                    current.copy(primaryDestination = PrimaryDestination.Assistant)
                } else {
                    val stub = Session(
                        machineId = sessionKey.machineId,
                        sessionId = sessionKey.sessionId,
                        title = title,
                        status = "idle",
                        assistant = true,
                        manager = manager,
                        updatedAt = updatedAt,
                    )
                    runtime.searchOpenedSessions[sessionKey] = stub
                    current.copy(
                        primaryDestination = PrimaryDestination.Assistant,
                        sessions = current.sessions + stub,
                    )
                }
            }
        }
        selectAssistantSession(sessionKey)
    }

    fun openAgentInSubwindow(sessionKey: SessionKey, tab: SubwindowTab = SubwindowTab.Chat, expectedHubGen: Long? = null) {
        val capturedHubGen: Long
        val transport: ChatTransport?
        val hubScope: HubScope?
        val activeScope: CoroutineScope
        val delta = synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return
            capturedHubGen = runtime.lifecycleGen
            transport = runtime.activeChatTransport
            hubScope = runtime.activeHubScope
            activeScope = runtime.hubCoroutineScope ?: defaultScope
            val previous = subwindowSessionKey(state.value)
            state.update {
                it.copy(
                    primaryDestination = PrimaryDestination.Agents,
                    activeWebDestination = null,
                    settingsOpen = false,
                    selectedAgentSessionKey = sessionKey,
                    subwindowMode = SubwindowMode.AgentInspector(sessionKey, tab),
                )
            }
            buildCleanupDeltaLocked(
                candidateKeys = listOfNotNull(previous),
                subscribeKey = sessionKey,
            )
        }
        dispatchWireDelta(delta)
        if (transport != null && hubScope != null) {
            loadSessionItemsFor(
                sessionKey = sessionKey,
                hubGen = capturedHubGen,
                transport = transport,
                hubScope = hubScope,
                activeScope = activeScope,
            )
        }
        if (runtime.isCurrentHubGen(capturedHubGen)) {
            if (tab == SubwindowTab.Terminal) onEnsureTerminalPreview(sessionKey)
            if (tab == SubwindowTab.Changes) onRefreshSessionFiles(sessionKey)
        }
    }

    /** Atomically closes the Agent inspector ONLY when still on [expectedHubGen] and inspecting [sessionKey]. */
    fun closeSubwindowIfInspecting(expectedHubGen: Long, sessionKey: SessionKey) {
        val delta = synchronized(runtime.hubStorageLock) {
            if (runtime.lifecycleGen != expectedHubGen) return
            val current = state.value
            val inspectingRemoved = (current.subwindowMode as? SubwindowMode.AgentInspector)?.sessionKey == sessionKey
            val selectedRemoved = current.selectedAgentSessionKey == sessionKey
            if (!inspectingRemoved && !selectedRemoved) return
            state.update { ui ->
                ui.copy(
                    subwindowMode = if ((ui.subwindowMode as? SubwindowMode.AgentInspector)?.sessionKey == sessionKey) {
                        SubwindowMode.None
                    } else {
                        ui.subwindowMode
                    },
                    selectedAgentSessionKey = if (ui.selectedAgentSessionKey == sessionKey) null else ui.selectedAgentSessionKey,
                )
            }
            if (inspectingRemoved) buildCleanupDeltaLocked(listOf(sessionKey)) else null
        }
        delta?.let(::dispatchWireDelta)
    }

    fun switchSubwindowTab(tab: SubwindowTab) {
        val sessionKey: SessionKey
        val delta = synchronized(runtime.hubStorageLock) {
            val mode = state.value.subwindowMode as? SubwindowMode.AgentInspector ?: return
            if (mode.tab == tab) return
            sessionKey = mode.sessionKey
            state.update { it.copy(subwindowMode = mode.copy(tab = tab)) }
            buildCleanupDeltaLocked(listOf(sessionKey))
        }
        dispatchWireDelta(delta)
        if (tab == SubwindowTab.Terminal) onEnsureTerminalPreview(sessionKey)
        if (tab == SubwindowTab.Changes) onRefreshSessionFiles(sessionKey)
    }

    fun closeSubwindow() {
        val delta = synchronized(runtime.hubStorageLock) {
            val closingKey = subwindowSessionKey(state.value)
            state.update { it.copy(subwindowMode = SubwindowMode.None) }
            buildCleanupDeltaLocked(listOfNotNull(closingKey))
        }
        dispatchWireDelta(delta)
    }

    fun reviewNextNeedsYou() {
        var nextKeyToLoad: SessionKey? = null
        val delta = synchronized(runtime.hubStorageLock) {
            val closingKey = subwindowSessionKey(state.value)
            val pending = state.value.actionableInteractions
            if (pending.isEmpty()) {
                state.update { it.copy(subwindowMode = SubwindowMode.NeedsYouReviewer(null)) }
                buildCleanupDeltaLocked(listOfNotNull(closingKey))
            } else {
                val currentId = (state.value.subwindowMode as? SubwindowMode.NeedsYouReviewer)?.interactionId
                val currentIdx = pending.indexOfFirst { it.id == currentId }
                val next = if (currentIdx >= 0 && pending.size > 1) {
                    pending[(currentIdx + 1) % pending.size]
                } else {
                    pending.first()
                }
                state.update {
                    it.copy(
                        selectedAgentSessionKey = next.sessionKey,
                        subwindowMode = SubwindowMode.NeedsYouReviewer(next.id),
                    )
                }
                nextKeyToLoad = next.sessionKey
                buildCleanupDeltaLocked(
                    candidateKeys = listOfNotNull(closingKey),
                    subscribeKey = next.sessionKey,
                )
            }
        }
        dispatchWireDelta(delta)
        nextKeyToLoad?.let(::loadSessionItems)
    }

    fun popOutAgentWindow(context: Context, sessionKey: SessionKey) {
        val delta = synchronized(runtime.hubStorageLock) {
            state.update {
                it.copy(
                    selectedAgentSessionKey = sessionKey,
                    poppedAgentWindowKey = sessionKey,
                )
            }
            buildCleanupDeltaLocked(emptyList(), subscribeKey = sessionKey)
        }
        dispatchWireDelta(delta)
        loadSessionItems(sessionKey)
        onEnsureTerminalPreview(sessionKey)
        onRecordWorkspaceUpdate(context) { snap ->
            val merged = (listOf(sessionKey) + snap.normalizedDetachedKeys.filterNot { it == sessionKey })
                .take(SpatialWorkspaceSnapshot.MAX_DETACHED_AGENTS)
            snap.copy(detachedAgentKey = merged.firstOrNull(), detachedAgentKeys = merged)
        }
        PicoOsHooks.openDetachedAgentWindow(context, sessionKey.machineId, sessionKey.sessionId)
    }

    fun attachDetachedAgentWindow(sessionKey: SessionKey) {
        val delta = synchronized(runtime.hubStorageLock) {
            synchronized(runtime.terminalGridsLock) {
                detachedAgentWindows[sessionKey] = (detachedAgentWindows[sessionKey] ?: 0) + 1
            }
            buildCleanupDeltaLocked(emptyList(), subscribeKey = sessionKey)
        }
        dispatchWireDelta(delta)
        loadSessionItems(sessionKey)
        onEnsureTerminalPreview(sessionKey)
    }

    fun detachAgentWindow(sessionKey: SessionKey) {
        val delta = synchronized(runtime.hubStorageLock) {
            synchronized(runtime.terminalGridsLock) {
                val remaining = (detachedAgentWindows[sessionKey] ?: 0) - 1
                if (remaining > 0) detachedAgentWindows[sessionKey] = remaining
                else detachedAgentWindows.remove(sessionKey)
            }
            buildCleanupDeltaLocked(listOf(sessionKey))
        }
        dispatchWireDelta(delta)
    }

    /** Cancels event collectors and auto-retry jobs under `runtime.hubStorageLock` and clears tracking under `terminalGridsLock`. */
    fun clearForTeardownLocked() {
        wsSnapshotRefreshJob?.cancel()
        wsSnapshotRefreshJob = null
        wsParityRefreshJob?.cancel()
        wsParityRefreshJob = null
        eventCollectorJob?.cancel()
        eventCollectorJob = null
        clearAutoRetryLocked()
    }

    /** Caller MUST hold `runtime.hubStorageLock`. */
    fun clearAutoRetryLocked() {
        itemsAutoRetryJobs.values.forEach { it.cancel() }
        itemsAutoRetryJobs.clear()
        itemsAutoRetryAttempts.clear()
    }

    /** Caller MUST hold `runtime.terminalGridsLock`. */
    fun clearTrackedSessionsLocked() {
        subscribedSessions.clear()
        activeTerminalSessions.clear()
    }

    /** Caller MUST hold `runtime.terminalGridsLock`. */
    fun seedTrackingForTestLocked(subscribed: Set<SessionKey>, activeTerminals: Set<SessionKey>) {
        subscribedSessions.clear()
        subscribedSessions += subscribed
        activeTerminalSessions.clear()
        activeTerminalSessions += activeTerminals
    }

    fun activeTerminalSessionsSnapshot(): Set<SessionKey> =
        synchronized(runtime.terminalGridsLock) { activeTerminalSessions.toSet() }

    fun subscribedSessionsSnapshot(): Set<SessionKey> =
        synchronized(runtime.terminalGridsLock) { subscribedSessions.toSet() }

    fun activeItemsAutoRetryCountForTest(): Int =
        synchronized(runtime.hubStorageLock) { itemsAutoRetryJobs.size }

    fun loadSessionItems(sessionKey: SessionKey) {
        val hubGen: Long
        val transport: ChatTransport
        val hubScope: HubScope
        val activeScope: CoroutineScope
        synchronized(runtime.hubStorageLock) {
            transport = runtime.activeChatTransport ?: return
            hubScope = runtime.activeHubScope ?: return
            activeScope = runtime.hubCoroutineScope ?: defaultScope
            hubGen = runtime.lifecycleGen
        }
        loadSessionItemsFor(
            sessionKey = sessionKey,
            hubGen = hubGen,
            transport = transport,
            hubScope = hubScope,
            activeScope = activeScope,
        )
    }

    fun retrySessionItems(sessionKey: SessionKey) {
        val hubGen: Long
        val transport: ChatTransport
        val hubScope: HubScope
        val activeScope: CoroutineScope
        synchronized(runtime.hubStorageLock) {
            if (state.value.itemsLoadBySession[sessionKey]?.retrying == true) return
            transport = runtime.activeChatTransport ?: return
            hubScope = runtime.activeHubScope ?: return
            activeScope = runtime.hubCoroutineScope ?: defaultScope
            hubGen = runtime.lifecycleGen
            itemsAutoRetryJobs.remove(sessionKey)?.cancel()
            itemsAutoRetryAttempts.remove(sessionKey)
            state.update { current ->
                val prev = current.itemsLoadBySession[sessionKey] ?: SessionItemsLoadState()
                current.copy(
                    itemsLoadBySession = current.itemsLoadBySession + (
                        sessionKey to prev.copy(retrying = true, autoRetryPending = false)
                    ),
                )
            }
        }
        loadSessionItemsFor(
            sessionKey = sessionKey,
            hubGen = hubGen,
            transport = transport,
            hubScope = hubScope,
            activeScope = activeScope,
            fromRetry = true,
        )
    }

    fun loadSessionItemsFor(
        sessionKey: SessionKey,
        hubGen: Long,
        transport: ChatTransport,
        hubScope: HubScope,
        activeScope: CoroutineScope,
        fromRetry: Boolean = false,
    ) {
        activeScope.launch {
            try {
                val response = transport.items(sessionKey, ItemsQuery())
                synchronized(runtime.hubStorageLock) {
                    if (runtime.lifecycleGen != hubGen || runtime.activeHubScope !== hubScope) return@launch
                    val prevLoad = state.value.itemsLoadBySession[sessionKey] ?: SessionItemsLoadState()
                    if (!response.fallback) {
                        itemsAutoRetryJobs.remove(sessionKey)?.cancel()
                        itemsAutoRetryAttempts.remove(sessionKey)
                    }
                    val fallbackRetryArmed = if (response.fallback && prevLoad.errorKind != ItemsErrorKind.Unavailable) {
                        armSpatialItemsAutoRetryLocked(sessionKey, hubGen, transport, hubScope, activeScope)
                    } else {
                        if (response.fallback) itemsAutoRetryJobs.remove(sessionKey)?.cancel()
                        false
                    }
                    state.update { current ->
                        val merged = SpatialParityCodecs.mergeSessionItems(current.itemsBySession[sessionKey].orEmpty(), response.items)
                        val nextLoad = if (response.fallback) {
                            prevLoad.copy(partial = true, retrying = false, autoRetryPending = fallbackRetryArmed)
                        } else {
                            SessionItemsLoadState(
                                anchored = true,
                                partial = false,
                                errorKind = null,
                                errorMessage = null,
                                retrying = false,
                                autoRetryPending = false,
                            )
                        }
                        current.copy(
                            itemsBySession = current.itemsBySession + (sessionKey to merged),
                            itemsLoadBySession = current.itemsLoadBySession + (sessionKey to nextLoad),
                        )
                    }
                }
            } catch (cancelled: CancellationException) {
                if (fromRetry) {
                    synchronized(runtime.hubStorageLock) {
                        if (runtime.lifecycleGen == hubGen && runtime.activeHubScope === hubScope) {
                            state.update { current ->
                                val prev = current.itemsLoadBySession[sessionKey] ?: return@update current
                                current.copy(itemsLoadBySession = current.itemsLoadBySession + (sessionKey to prev.copy(retrying = false)))
                            }
                        }
                    }
                }
                throw cancelled
            } catch (err: Exception) {
                synchronized(runtime.hubStorageLock) {
                    if (runtime.lifecycleGen != hubGen || runtime.activeHubScope !== hubScope) return@launch
                    val existingItems = state.value.itemsBySession[sessionKey].orEmpty()
                    val prevLoad = state.value.itemsLoadBySession[sessionKey] ?: SessionItemsLoadState()
                    val needsRecovery = existingItems.isEmpty() || !prevLoad.anchored
                    if (!needsRecovery) {
                        if (fromRetry) {
                            state.update { current ->
                                current.copy(itemsLoadBySession = current.itemsLoadBySession + (sessionKey to prevLoad.copy(retrying = false)))
                            }
                        }
                        return@launch
                    }
                    val (kind, retryable) = SpatialErrorFormatting.classifySpatialItemsError(err)
                    val canScheduleAuto = if (retryable) {
                        armSpatialItemsAutoRetryLocked(sessionKey, hubGen, transport, hubScope, activeScope)
                    } else {
                        itemsAutoRetryJobs.remove(sessionKey)?.cancel()
                        false
                    }
                    val nextLoad = prevLoad.copy(
                        errorKind = kind,
                        errorMessage = SpatialErrorFormatting.formatUserFacingError(err, state.value.selectedLanguageTag),
                        retrying = false,
                        autoRetryPending = canScheduleAuto,
                    )
                    state.update { current ->
                        current.copy(itemsLoadBySession = current.itemsLoadBySession + (sessionKey to nextLoad))
                    }
                }
            }
        }
    }

    /** Holding `runtime.hubStorageLock`: schedules the next bounded `/items` recovery attempt. */
    private fun armSpatialItemsAutoRetryLocked(
        sessionKey: SessionKey,
        hubGen: Long,
        transport: ChatTransport,
        hubScope: HubScope,
        activeScope: CoroutineScope,
    ): Boolean {
        val current = state.value
        val hasActiveSelection = synchronized(runtime.terminalGridsLock) {
            current.selectedAssistantSessionKey != null ||
                current.subwindowMode != SubwindowMode.None ||
                detachedAgentWindows.isNotEmpty()
        }
        if (hasActiveSelection && !synchronized(runtime.terminalGridsLock) { isSessionInUseLocked(current, sessionKey) }) {
            itemsAutoRetryJobs.remove(sessionKey)?.cancel()
            itemsAutoRetryAttempts.remove(sessionKey)
            return false
        }
        val attempts = itemsAutoRetryAttempts[sessionKey] ?: 0
        if (attempts >= itemsAutoRetryDelaysMs.size) {
            itemsAutoRetryJobs.remove(sessionKey)?.cancel()
            return false
        }
        if (itemsAutoRetryJobs[sessionKey]?.isActive == true) return true
        val delayMs = itemsAutoRetryDelaysMs[attempts]
        itemsAutoRetryJobs[sessionKey] = activeScope.launch {
            delay(delayMs)
            val selfJob = currentCoroutineContext()[Job]
            val runNow = synchronized(runtime.hubStorageLock) {
                if (itemsAutoRetryJobs[sessionKey] === selfJob) {
                    itemsAutoRetryJobs.remove(sessionKey)
                }
                if (runtime.lifecycleGen != hubGen || runtime.activeHubScope !== hubScope) return@synchronized false
                val load = state.value.itemsLoadBySession[sessionKey]
                val count = itemsAutoRetryAttempts[sessionKey] ?: 0
                val needsRecovery = load != null && !load.anchored &&
                    (load.errorKind != null || load.partial) &&
                    load.errorKind != ItemsErrorKind.Unavailable
                if (!needsRecovery || load.retrying || count >= itemsAutoRetryDelaysMs.size) {
                    if (load != null && load.autoRetryPending) {
                        state.update { cur ->
                            cur.copy(itemsLoadBySession = cur.itemsLoadBySession + (sessionKey to load.copy(autoRetryPending = false)))
                        }
                    }
                    return@synchronized false
                }
                itemsAutoRetryAttempts[sessionKey] = count + 1
                state.update { cur ->
                    cur.copy(
                        itemsLoadBySession = cur.itemsLoadBySession + (
                            sessionKey to load.copy(retrying = true, autoRetryPending = false)
                        ),
                    )
                }
                true
            }
            if (runNow) {
                loadSessionItemsFor(
                    sessionKey = sessionKey,
                    hubGen = hubGen,
                    transport = transport,
                    hubScope = hubScope,
                    activeScope = activeScope,
                    fromRetry = true,
                )
            }
        }
        return true
    }

    /** Caller MUST hold `runtime.hubStorageLock`. */
    fun buildCleanupDeltaLocked(
        candidateKeys: Collection<SessionKey>,
        subscribeKey: SessionKey? = null,
    ): SubscriptionWireDelta {
        val current = state.value
        val unsubTerms = mutableListOf<SessionKey>()
        val unsubSess = mutableListOf<SessionKey>()
        val subSess = mutableListOf<SessionKey>()
        synchronized(runtime.terminalGridsLock) {
            for (key in candidateKeys.distinct()) {
                if (!isTerminalInUseLocked(current, key) && activeTerminalSessions.remove(key)) {
                    unsubTerms += key
                }
                if (!isSessionInUseLocked(current, key)) {
                    if (subscribedSessions.remove(key)) {
                        unsubSess += key
                    }
                    itemsAutoRetryJobs.remove(key)?.cancel()
                    itemsAutoRetryAttempts.remove(key)
                    val prevLoad = state.value.itemsLoadBySession[key]
                    if (prevLoad != null && prevLoad.autoRetryPending) {
                        state.update { ui ->
                            val cur = ui.itemsLoadBySession[key] ?: return@update ui
                            ui.copy(itemsLoadBySession = ui.itemsLoadBySession + (key to cur.copy(autoRetryPending = false)))
                        }
                    }
                }
            }
            if (subscribeKey != null) {
                subscribedSessions += subscribeKey
                subSess += subscribeKey
            }
        }
        return SubscriptionWireDelta(
            hubGen = runtime.lifecycleGen,
            connection = runtime.activeLiveConnection,
            terminalTransport = runtime.activeTerminalTransport,
            subscribeSessions = subSess,
            unsubscribeSessions = unsubSess,
            unsubscribeTerminals = unsubTerms,
        )
    }

    fun dispatchWireDelta(delta: SubscriptionWireDelta) {
        val terminal = delta.terminalTransport
        if (terminal != null) {
            delta.unsubscribeTerminals.forEach { key ->
                unsubscribeTerminalIfUntracked(terminal, key, delta.hubGen)
            }
        }
        val conn = delta.connection
        if (conn != null) {
            delta.unsubscribeSessions.forEach { key ->
                sendSessionUnsubscribeIfUntracked(conn, key, delta.hubGen)
            }
            delta.subscribeSessions.forEach { key ->
                sendSessionSubscribeIfStillTracked(conn, key, delta.hubGen)
            }
        }
    }

    fun buildSessionSubscribePayload(sessionKey: SessionKey): JsonObject {
        val ui = state.value
        val anchored = ui.itemsLoadBySession[sessionKey]?.anchored == true
        val highestSeq = if (anchored) ui.itemsBySession[sessionKey]?.lastOrNull()?.seq else null
        return buildJsonObject {
            put("type", "subscribe")
            put("machine_id", sessionKey.machineId)
            put("session_id", sessionKey.sessionId)
            if (highestSeq != null && highestSeq > 0L) {
                put("since_seq", highestSeq)
            }
        }
    }

    private fun sendSessionSubscribe(connection: OkHttpHubConnection, sessionKey: SessionKey) {
        connection.send(buildSessionSubscribePayload(sessionKey))
    }

    private fun sendSessionUnsubscribe(connection: OkHttpHubConnection, sessionKey: SessionKey) {
        connection.send(
            buildJsonObject {
                put("type", "unsubscribe")
                put("machine_id", sessionKey.machineId)
                put("session_id", sessionKey.sessionId)
            },
        )
    }

    /**
     * Lock-free wire dispatch with double-checked reconciliation: checks connection + `[isTracked] == [wantTracked]`
     * under locks (`hubStorageLock -> terminalGridsLock`), runs [perform] off-lock, then re-checks and compensates
     * if tracking flipped while the connection remained live.
     */
    private inline fun <T> reconcileWireAction(
        isSameConn: () -> Boolean,
        isTracked: () -> Boolean,
        wantTracked: Boolean,
        perform: () -> T,
        compensate: () -> Unit,
        fallback: T,
    ): T {
        val okBefore = synchronized(runtime.hubStorageLock) {
            isSameConn() && synchronized(runtime.terminalGridsLock) { isTracked() == wantTracked }
        }
        if (!okBefore) return fallback
        val result = perform()
        val flipped = synchronized(runtime.hubStorageLock) {
            isSameConn() && synchronized(runtime.terminalGridsLock) { isTracked() != wantTracked }
        }
        if (flipped) {
            compensate()
            return fallback
        }
        return result
    }

    fun sendSessionSubscribeIfStillTracked(
        connection: OkHttpHubConnection,
        sessionKey: SessionKey,
        expectedHubGen: Long? = null,
    ) = reconcileWireAction(
        isSameConn = { (expectedHubGen == null || runtime.lifecycleGen == expectedHubGen) && runtime.activeLiveConnection === connection },
        isTracked = { sessionKey in subscribedSessions },
        wantTracked = true,
        perform = { sendSessionSubscribe(connection, sessionKey) },
        compensate = { sendSessionUnsubscribe(connection, sessionKey) },
        fallback = Unit,
    )

    fun sendSessionUnsubscribeIfUntracked(
        connection: OkHttpHubConnection,
        sessionKey: SessionKey,
        expectedHubGen: Long? = null,
    ) = reconcileWireAction(
        isSameConn = { (expectedHubGen == null || runtime.lifecycleGen == expectedHubGen) && runtime.activeLiveConnection === connection },
        isTracked = { sessionKey in subscribedSessions },
        wantTracked = false,
        perform = { sendSessionUnsubscribe(connection, sessionKey) },
        compensate = { sendSessionSubscribe(connection, sessionKey) },
        fallback = Unit,
    )

    fun subscribeTerminalIfStillTracked(
        hubGen: Long,
        connection: OkHttpHubConnection?,
        terminalTransport: TerminalTransport,
        sessionKey: SessionKey,
    ): Boolean = reconcileWireAction(
        isSameConn = {
            runtime.lifecycleGen == hubGen &&
                (connection == null || runtime.activeLiveConnection === connection) &&
                runtime.activeTerminalTransport === terminalTransport
        },
        isTracked = { sessionKey in activeTerminalSessions },
        wantTracked = true,
        perform = { onSubscribeTerminalAtCurrentSize(terminalTransport, sessionKey) },
        compensate = { terminalTransport.unsubscribe(sessionKey) },
        fallback = false,
    )

    fun unsubscribeTerminalIfUntracked(
        terminalTransport: HubTerminalTransport,
        sessionKey: SessionKey,
        expectedHubGen: Long? = null,
    ) = reconcileWireAction(
        isSameConn = { (expectedHubGen == null || runtime.lifecycleGen == expectedHubGen) && runtime.activeTerminalTransport === terminalTransport },
        isTracked = { sessionKey in activeTerminalSessions },
        wantTracked = false,
        perform = { terminalTransport.unsubscribe(sessionKey) },
        compensate = { val _ = onSubscribeTerminalAtCurrentSize(terminalTransport, sessionKey) },
        fallback = Unit,
    )

    fun updatePendingInteraction(
        interactionId: String,
        replacement: Interaction? = null,
        fallbackSessionKey: SessionKey? = null,
        expectedHubGen: Long? = null,
        expectedHubScope: HubScope? = null,
        chatTransport: ChatTransport? = null,
        childScope: CoroutineScope? = null,
        reloadResolvedSession: Boolean = false,
    ) {
        var keyToLoadNext: SessionKey? = null
        var keyToReloadResolved: SessionKey? = null
        var reviewKeyToRefresh: SessionKey? = null
        val delta = synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return
            if (expectedHubScope != null && runtime.activeHubScope !== expectedHubScope) return
            runtime.recordInteractionMutationLocked(interactionId, replacement)
            var removedSessionKey: SessionKey? = null
            var previousSubwindowKey: SessionKey? = null
            var nextSubwindowKey: SessionKey? = null
            var reviewerAdvanced = false
            state.update { current ->
                val removed = current.pendingInteractions.firstOrNull { it.id == interactionId }
                removedSessionKey = removed?.sessionKey
                val reviewAffectedKey = when {
                    replacement?.isSessionReview == true -> replacement.sessionKey
                    removed?.isSessionReview == true -> removed.sessionKey
                    else -> null
                }
                if (reviewAffectedKey != null && current.sessionReviews[reviewAffectedKey]?.status?.running == true) {
                    reviewKeyToRefresh = reviewAffectedKey
                }
                previousSubwindowKey = subwindowSessionKey(current)
                val remaining = current.pendingInteractions.filterNot { it.id == interactionId }
                val pending = if (replacement == null) remaining else remaining + replacement
                val updated = current.withPendingInteractions(pending)
                nextSubwindowKey = subwindowSessionKey(updated)
                reviewerAdvanced = current.subwindowMode is SubwindowMode.NeedsYouReviewer &&
                    (updated.subwindowMode != current.subwindowMode || previousSubwindowKey != nextSubwindowKey)
                updated
            }
            val departedKeys = buildSet {
                removedSessionKey?.let(::add)
                fallbackSessionKey?.let(::add)
                previousSubwindowKey?.let(::add)
            }
            val nextKey = nextSubwindowKey
            val subscribeNext = if (reviewerAdvanced && nextKey != null && nextKey != previousSubwindowKey) nextKey else null
            keyToLoadNext = subscribeNext
            val computedDelta = buildCleanupDeltaLocked(
                candidateKeys = departedKeys,
                subscribeKey = subscribeNext,
            )
            val resolvedKey = removedSessionKey ?: fallbackSessionKey
            if (reloadResolvedSession && resolvedKey != null && resolvedKey != subscribeNext) {
                val stillRelevant = synchronized(runtime.terminalGridsLock) {
                    isSessionInUseLocked(state.value, resolvedKey)
                }
                if (stillRelevant) {
                    keyToReloadResolved = resolvedKey
                }
            }
            computedDelta
        }
        dispatchWireDelta(delta)
        keyToLoadNext?.let { nextKey ->
            if (expectedHubGen != null && expectedHubScope != null && chatTransport != null && childScope != null) {
                loadSessionItemsFor(nextKey, expectedHubGen, chatTransport, expectedHubScope, childScope)
            } else {
                loadSessionItems(nextKey)
            }
        }
        keyToReloadResolved?.let { resolvedKey ->
            if (expectedHubGen != null && expectedHubScope != null && chatTransport != null && childScope != null) {
                loadSessionItemsFor(resolvedKey, expectedHubGen, chatTransport, expectedHubScope, childScope)
            } else {
                loadSessionItems(resolvedKey)
            }
        }
        reviewKeyToRefresh?.let(onRefreshSessionReview)
    }

    /** Caller MUST hold `runtime.hubStorageLock`. */
    fun attachHubCollectorsLocked(
        connection: HubConnection,
        hubGen: Long,
        activeScope: CoroutineScope,
        chatTransport: ChatTransport,
        hubScope: HubScope,
    ) {
        eventCollectorJob?.cancel()
        eventCollectorJob = activeScope.launch {
            connection.events.collect { event ->
                if (!runtime.isCurrentHubGen(hubGen)) return@collect
                applyServerEvent(
                    event = event,
                    hubGen = hubGen,
                    hubScope = hubScope,
                    chatTransport = chatTransport,
                    activeScope = activeScope,
                    liveConnection = connection as? OkHttpHubConnection,
                )
            }
        }
    }

    fun applyServerEventForTest(event: ServerEvent, expectedHubGen: Long? = null) {
        val hubGen: Long
        val hubScope: HubScope
        val transport: ChatTransport?
        val activeScope: CoroutineScope
        val liveConn: OkHttpHubConnection?
        synchronized(runtime.hubStorageLock) {
            hubGen = expectedHubGen ?: runtime.lifecycleGen
            hubScope = runtime.activeHubScope ?: HubScope("test-hub", "gen-$hubGen")
            transport = runtime.activeChatTransport
            activeScope = runtime.hubCoroutineScope ?: defaultScope
            liveConn = runtime.activeLiveConnection
        }
        applyServerEvent(
            event = event,
            hubGen = hubGen,
            hubScope = hubScope,
            chatTransport = transport,
            activeScope = activeScope,
            liveConnection = liveConn,
        )
    }

    private fun applyServerEvent(
        event: ServerEvent,
        hubGen: Long,
        hubScope: HubScope,
        chatTransport: ChatTransport?,
        activeScope: CoroutineScope,
        liveConnection: OkHttpHubConnection?,
    ) {
        if (!runtime.isCurrentHubGen(hubGen)) return
        when (event) {
            is MachinesEvent -> synchronized(runtime.hubStorageLock) {
                if (runtime.lifecycleGen != hubGen) return
                state.update { it.copy(machines = event.machines) }
            }
            is SessionsEvent -> {
                var assistantManagerChanged = false
                var confirmedRemovals: List<SessionKey> = emptyList()
                synchronized(runtime.hubStorageLock) {
                    if (runtime.lifecycleGen != hubGen) return
                    runtime.recordSessionsEventLocked(event.machineId, event.sessions)
                    val prevManager = SpatialServerEventProjection.normalizeManager(state.value.activeAssistantSession?.manager)
                    // Reconcile against raw authoritative machine rows BEFORE merging preserved search stubs so
                    // confirmed removals drop stale stubs while authoritative offline rows in event.sessions stay visible.
                    confirmedRemovals = onReconcileSessionsLocked(event.sessions, false, event.machineId)
                    if (confirmedRemovals.isNotEmpty()) {
                        confirmedRemovals.forEach { runtime.searchOpenedSessions.remove(it) }
                    }
                    state.update { current ->
                        val combined = runtime.mergeMachineSessionsEventLocked(current.sessions, event.machineId, event.sessions)
                        current.copy(sessions = combined)
                    }
                    val nextManager = SpatialServerEventProjection.normalizeManager(state.value.activeAssistantSession?.manager)
                    assistantManagerChanged = prevManager != nextManager
                }
                confirmedRemovals.forEach { closeSubwindowIfInspecting(hubGen, it) }
                if (assistantManagerChanged) onActiveAssistantChanged()
            }
            is SessionRowEvent -> {
                var assistantManagerChanged = false
                var confirmedRemovals: List<SessionKey> = emptyList()
                synchronized(runtime.hubStorageLock) {
                    if (runtime.lifecycleGen != hubGen) return
                    runtime.recordSessionRowEventLocked(event.session)
                    val prevManager = SpatialServerEventProjection.normalizeManager(state.value.activeAssistantSession?.manager)
                    runtime.searchOpenedSessions.remove(event.session.key)
                    state.update { current ->
                        val nextSessions = SpatialServerEventProjection.upsertSessionRow(current.sessions, event.session)
                        if (nextSessions === current.sessions) current else current.copy(sessions = nextSessions)
                    }
                    confirmedRemovals = onReconcileSessionsLocked(listOf(event.session), false, null)
                    val nextManager = SpatialServerEventProjection.normalizeManager(state.value.activeAssistantSession?.manager)
                    assistantManagerChanged = prevManager != nextManager
                }
                confirmedRemovals.forEach { closeSubwindowIfInspecting(hubGen, it) }
                if (assistantManagerChanged) onActiveAssistantChanged()
            }
            is ItemsEvent -> synchronized(runtime.hubStorageLock) {
                if (runtime.lifecycleGen != hubGen) return
                val key = SessionKey(event.machineId, event.sessionId)
                val authoritativeBacklog = event.backlog && !event.fallback
                if (authoritativeBacklog) {
                    itemsAutoRetryJobs.remove(key)?.cancel()
                    itemsAutoRetryAttempts.remove(key)
                }
                state.update { current ->
                    val merged = SpatialParityCodecs.mergeSessionItems(current.itemsBySession[key].orEmpty(), event.items)
                    val nextLoads = if (authoritativeBacklog) {
                        current.itemsLoadBySession + (
                            key to SessionItemsLoadState(
                                anchored = true,
                                partial = false,
                                errorKind = null,
                                errorMessage = null,
                                retrying = false,
                                autoRetryPending = false,
                            )
                        )
                    } else {
                        current.itemsLoadBySession
                    }
                    current.copy(
                        itemsBySession = current.itemsBySession + (key to merged),
                        itemsLoadBySession = nextLoads,
                    )
                }
            }
            is MessageSendStateEvent -> synchronized(runtime.hubStorageLock) {
                if (runtime.lifecycleGen != hubGen) return
                state.update { current ->
                    val nextOptimistic = SpatialServerEventProjection.applyMessageSendState(current.optimisticMessages, event)
                    if (nextOptimistic === current.optimisticMessages) current
                    else current.copy(optimisticMessages = nextOptimistic)
                }
            }
            is TodoSendStateEvent -> {
                var shouldRefresh = false
                synchronized(runtime.hubStorageLock) {
                    if (runtime.lifecycleGen != hubGen) return
                    val (nextMutating, refresh) = SpatialServerEventProjection.applyTodoSendState(state.value.mutatingTodoIds, event)
                    shouldRefresh = refresh
                    if (nextMutating != state.value.mutatingTodoIds) {
                        state.update { it.copy(mutatingTodoIds = nextMutating) }
                    }
                }
                if (shouldRefresh && liveConnection != null) {
                    scheduleCoalescedParityRefresh(hubGen, liveConnection, activeScope)
                }
            }
            is InteractionEvent -> updatePendingInteraction(
                interactionId = event.interaction.id,
                replacement = event.interaction,
                expectedHubGen = hubGen,
                expectedHubScope = hubScope,
                chatTransport = chatTransport,
                childScope = activeScope,
            )
            is InteractionResolvedEvent -> updatePendingInteraction(
                interactionId = event.id,
                expectedHubGen = hubGen,
                expectedHubScope = hubScope,
                chatTransport = chatTransport,
                childScope = activeScope,
                reloadResolvedSession = false,
            )
            is InteractionReansweredEvent -> synchronized(runtime.hubStorageLock) {
                if (runtime.lifecycleGen != hubGen) return
                runtime.recordInteractionReansweredLocked()
                state.update { current -> SpatialServerEventProjection.applyInteractionReanswered(current, event) }
            }
            is TerminalEvent -> onApplyTerminalEvent(event, hubGen)
            is SavedPromptsEvent -> onSavedPromptsEvent(event.manager, hubGen)
            is StarredMessagesEvent -> onStarredMessagesEvent(event.manager, hubGen)
            else -> {
                if (liveConnection == null) return
                when (SpatialServerEventProjection.classifyRefreshSignal(event)) {
                    ServerEventRefreshSignal.LiveSnapshot ->
                        scheduleCoalescedLiveSnapshotRefresh(hubGen, liveConnection, activeScope)
                    ServerEventRefreshSignal.HubParity ->
                        scheduleCoalescedParityRefresh(hubGen, liveConnection, activeScope)
                    ServerEventRefreshSignal.SavedPrompts ->
                        onSavedPromptsEvent(null, hubGen)
                    ServerEventRefreshSignal.StarredMessages ->
                        onStarredMessagesEvent(null, hubGen)
                    ServerEventRefreshSignal.None -> Unit
                }
            }
        }
    }

    private fun scheduleCoalescedLiveSnapshotRefresh(
        hubGen: Long,
        connection: OkHttpHubConnection,
        childScope: CoroutineScope,
    ) {
        synchronized(runtime.hubStorageLock) {
            if (runtime.lifecycleGen != hubGen || runtime.activeLiveConnection !== connection) return
            val chat = runtime.activeChatTransport ?: return
            val msg = runtime.activeMessageTransport as? HttpMessageTransport ?: return
            val inbox = runtime.activeInboxTransport as? HttpInboxAssistantTransport ?: return
            val terminal = runtime.activeTerminalTransport ?: return
            val scopeObj = runtime.activeHubScope ?: return
            wsSnapshotRefreshJob?.cancel()
            wsSnapshotRefreshJob = childScope.launch {
                delay(WS_REFRESH_COALESCE_MS)
                onRefreshLiveSnapshot(
                    hubGen,
                    connection,
                    scopeObj,
                    childScope,
                    chat,
                    msg,
                    terminal,
                    inbox,
                )
            }
        }
    }

    private fun scheduleCoalescedParityRefresh(
        hubGen: Long,
        connection: OkHttpHubConnection,
        childScope: CoroutineScope,
    ) {
        synchronized(runtime.hubStorageLock) {
            if (runtime.lifecycleGen != hubGen || runtime.activeLiveConnection !== connection) return
            wsParityRefreshJob?.cancel()
            wsParityRefreshJob = childScope.launch {
                delay(WS_REFRESH_COALESCE_MS)
                onRefreshHubParity(hubGen, connection, childScope)
            }
        }
    }

    companion object {
        private const val WS_REFRESH_COALESCE_MS = 250L
    }
}
