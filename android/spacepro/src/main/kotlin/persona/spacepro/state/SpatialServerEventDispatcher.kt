package persona.spacepro.state

import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import persona.core.contracts.Hello
import persona.core.contracts.HubScope
import persona.core.contracts.Interaction
import persona.core.contracts.InteractionEvent
import persona.core.contracts.InteractionReansweredEvent
import persona.core.contracts.InteractionResolvedEvent
import persona.core.contracts.ItemsEvent
import persona.core.contracts.MachinesEvent
import persona.core.contracts.MessageSendStateEvent
import persona.core.contracts.Pong
import persona.core.contracts.SavedPromptsEvent
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.SessionRowEvent
import persona.core.contracts.SessionsEvent
import persona.core.contracts.StarredMessagesEvent
import persona.core.contracts.TerminalControlEvent
import persona.core.contracts.TerminalEvent
import persona.core.contracts.TodoSendStateEvent
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.TerminalTransport
import persona.core.hub.HubTerminalTransport
import persona.core.hub.HttpInboxAssistantTransport
import persona.core.hub.HttpMessageTransport
import persona.core.hub.OkHttpHubConnection

/**
 * Dispatches hub [ServerEvent] frames into [SpatialUiState] and coordinates coalesced live-snapshot
 * and parity refreshes under `runtime.hubStorageLock` while respecting hub generation fencing.
 */
internal class SpatialServerEventDispatcher(
    private val runtime: SpatialHubRuntime,
    private val state: MutableStateFlow<SpatialUiState>,
    private val defaultScope: CoroutineScope,
    private val onApplyTerminalEvent: (TerminalEvent, Long?) -> Unit,
    private val onApplyTerminalControlEvent: (TerminalControlEvent, Long?) -> Unit,
    private val onEventStreamHello: (Hello, Long?) -> Unit,
    private val onEventStreamPong: (String?, Long?) -> Unit,
    private val onEnsureTerminalPreview: (SessionKey, Long?, Boolean) -> Unit,
    private val onRefreshLiveSnapshot: suspend (
        hubGen: Long,
        connection: OkHttpHubConnection,
        hubScope: HubScope,
        childScope: CoroutineScope,
        chatTransport: ChatTransport,
        messageTransport: HttpMessageTransport,
        terminalTransport: TerminalTransport,
        inboxTransport: HttpInboxAssistantTransport,
    ) -> Unit,
    private val onRefreshHubParity: (hubGen: Long, connection: OkHttpHubConnection, childScope: CoroutineScope) -> Unit,
    private val onActiveAssistantChanged: () -> Unit,
    private val onSavedPromptsEvent: (manager: String?, hubGen: Long) -> Unit,
    private val onStarredMessagesEvent: (manager: String?, hubGen: Long) -> Unit,
    private val onHubUpdateEvent: (update: persona.core.contracts.api.HubUpdateStatus, redacted: Boolean, hubGen: Long) -> Unit,
    private val onReconcileSessionsLocked: (incoming: List<Session>, complete: Boolean, machineId: String?) -> List<SessionKey>,
    private val onVisibilityChanged: () -> Unit,
    private val onLiveSessionActivity: (hubGen: Long) -> Unit,
    private val onMessageDeliveredOrKeptLocked: (SessionKey, String) -> Unit,
    private val onFindPromotedStubTerminalsLocked: (previousSessions: List<Session>) -> List<SessionKey>,
    private val onCloseSubwindowIfInspecting: (expectedHubGen: Long, sessionKey: SessionKey) -> Unit,
    private val onCancelItemsAutoRetryLocked: (SessionKey) -> Unit,
    private val onCancelPagingForSessionLocked: (SessionKey) -> Unit = {},
    private val onReconcileEchoedItemsLocked: (SessionKey, List<persona.core.contracts.Item>) -> Unit,
    private val onUpdatePendingInteraction: (
        interactionId: String,
        replacement: Interaction?,
        expectedHubGen: Long,
        expectedHubScope: HubScope,
        chatTransport: ChatTransport?,
        childScope: CoroutineScope,
        reloadResolvedSession: Boolean,
    ) -> Unit,
) {
    private var eventCollectorJob: Job? = null
    private var wsSnapshotRefreshJob: Job? = null
    private var wsParityRefreshJob: Job? = null

    /**
     * Caller MUST hold `runtime.hubStorageLock`. Cancels coalesced refresh jobs and the event collector
     * in exact teardown order (`wsSnapshotRefreshJob -> wsParityRefreshJob -> eventCollectorJob`).
     */
    fun cancelForTeardownLocked() {
        wsSnapshotRefreshJob?.cancel()
        wsSnapshotRefreshJob = null
        wsParityRefreshJob?.cancel()
        wsParityRefreshJob = null
        eventCollectorJob?.cancel()
        eventCollectorJob = null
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
        // UNDISPATCHED registers the SharedFlow subscriber synchronously BEFORE connection.connect() runs,
        // guaranteeing Socket 1's initial Hello frame is never missed on fast loopback links.
        eventCollectorJob = activeScope.launch(start = CoroutineStart.UNDISPATCHED) {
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
                runtime.machinesEventSeq += 1L
                state.update { current ->
                    runtime.reconcileMachinesForRemoteScreenLocked(current, event.machines)
                }
            }
            is SessionsEvent -> {
                var assistantManagerChanged = false
                var confirmedRemovals: List<SessionKey> = emptyList()
                var promotedTerminalKeys: List<SessionKey> = emptyList()
                synchronized(runtime.hubStorageLock) {
                    if (runtime.lifecycleGen != hubGen) return
                    val effectiveSessions = if (runtime.activeDemoHub != null && runtime.demoSessionOverrides.isNotEmpty()) {
                        val byKey = LinkedHashMap<SessionKey, Session>(event.sessions.size + runtime.demoSessionOverrides.size)
                        for (row in event.sessions) byKey[row.key] = row
                        for ((key, row) in runtime.demoSessionOverrides) {
                            if (key.machineId == event.machineId) {
                                if (row.archived || row.deleted) byKey.remove(key) else byKey[key] = row
                            }
                        }
                        byKey.values.toList()
                    } else {
                        event.sessions
                    }
                    val previousSessions = state.value.sessions
                    runtime.recordSessionsEventLocked(event.machineId, effectiveSessions)
                    val prevManager = SpatialServerEventProjection.normalizeManager(state.value.activeAssistantSession?.manager)
                    // Reconcile against raw authoritative machine rows BEFORE merging preserved search stubs so
                    // confirmed removals drop stale stubs while authoritative offline rows in event.sessions stay visible.
                    confirmedRemovals = onReconcileSessionsLocked(effectiveSessions, false, event.machineId)
                    if (confirmedRemovals.isNotEmpty()) {
                        confirmedRemovals.forEach { runtime.searchOpenedSessions.remove(it) }
                    }
                    state.update { current ->
                        val combined = runtime.mergeMachineSessionsEventLocked(current.sessions, event.machineId, effectiveSessions)
                        current.copy(sessions = combined)
                    }
                    promotedTerminalKeys = onFindPromotedStubTerminalsLocked(previousSessions)
                    val nextManager = SpatialServerEventProjection.normalizeManager(state.value.activeAssistantSession?.manager)
                    assistantManagerChanged = prevManager != nextManager
                }
                confirmedRemovals.forEach { onCloseSubwindowIfInspecting(hubGen, it) }
                if (runtime.isCurrentHubGen(hubGen)) {
                    promotedTerminalKeys.forEach { key -> onEnsureTerminalPreview(key, hubGen, true) }
                }
                if (assistantManagerChanged) onActiveAssistantChanged()
                onVisibilityChanged()
                onLiveSessionActivity(hubGen)
            }
            is SessionRowEvent -> {
                var assistantManagerChanged = false
                var confirmedRemovals: List<SessionKey> = emptyList()
                var promotedTerminalKeys: List<SessionKey> = emptyList()
                synchronized(runtime.hubStorageLock) {
                    if (runtime.lifecycleGen != hubGen) return
                    val previousSessions = state.value.sessions
                    runtime.recordSessionRowEventLocked(event.session)
                    val prevManager = SpatialServerEventProjection.normalizeManager(state.value.activeAssistantSession?.manager)
                    runtime.searchOpenedSessions.remove(event.session.key)
                    state.update { current ->
                        val nextSessions = SpatialServerEventProjection.upsertSessionRow(current.sessions, event.session)
                        if (nextSessions === current.sessions) current else current.copy(sessions = nextSessions)
                    }
                    confirmedRemovals = onReconcileSessionsLocked(listOf(event.session), false, null)
                    promotedTerminalKeys = onFindPromotedStubTerminalsLocked(previousSessions)
                    val nextManager = SpatialServerEventProjection.normalizeManager(state.value.activeAssistantSession?.manager)
                    assistantManagerChanged = prevManager != nextManager
                }
                confirmedRemovals.forEach { onCloseSubwindowIfInspecting(hubGen, it) }
                if (runtime.isCurrentHubGen(hubGen)) {
                    promotedTerminalKeys.forEach { key -> onEnsureTerminalPreview(key, hubGen, true) }
                }
                if (assistantManagerChanged) onActiveAssistantChanged()
                onVisibilityChanged()
                onLiveSessionActivity(hubGen)
            }
            is ItemsEvent -> {
                synchronized(runtime.hubStorageLock) {
                    if (runtime.lifecycleGen != hubGen) return
                    val key = SessionKey(event.machineId, event.sessionId)
                    val authoritativeBacklog = event.backlog && !event.fallback
                    if (authoritativeBacklog) {
                        onCancelItemsAutoRetryLocked(key)
                    }
                    var epochChanged = false
                    state.update { current ->
                        if (authoritativeBacklog) {
                            val result = SpatialTranscriptPagingModel.applyLiveBacklogLoadState(
                                prev = current.itemsLoadBySession[key],
                                existingItems = current.itemsBySession[key].orEmpty(),
                                event = event,
                            )
                            epochChanged = result.historyEpochChanged
                            current.copy(
                                itemsBySession = current.itemsBySession + (key to result.items),
                                itemsLoadBySession = current.itemsLoadBySession + (key to result.loadState),
                            )
                        } else {
                            val merged = SpatialParityCodecs.mergeSessionItems(current.itemsBySession[key].orEmpty(), event.items)
                            current.copy(
                                itemsBySession = current.itemsBySession + (key to merged),
                            )
                        }
                    }
                    if (epochChanged) {
                        onCancelPagingForSessionLocked(key)
                    }
                    onReconcileEchoedItemsLocked(key, event.items)
                }
                if (event.items.isNotEmpty()) onLiveSessionActivity(hubGen)
            }
            is MessageSendStateEvent -> synchronized(runtime.hubStorageLock) {
                if (runtime.lifecycleGen != hubGen) return
                val normalized = event.state.trim().lowercase()
                if (event.clientMessageId.isNotBlank() && (normalized == "delivered" || normalized == "kept")) {
                    onMessageDeliveredOrKeptLocked(
                        SessionKey(event.machineId, event.sessionId),
                        event.clientMessageId,
                    )
                }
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
            is InteractionEvent -> onUpdatePendingInteraction(
                event.interaction.id,
                event.interaction,
                hubGen,
                hubScope,
                chatTransport,
                activeScope,
                false,
            )
            is InteractionResolvedEvent -> onUpdatePendingInteraction(
                event.id,
                null,
                hubGen,
                hubScope,
                chatTransport,
                activeScope,
                false,
            )
            is InteractionReansweredEvent -> synchronized(runtime.hubStorageLock) {
                if (runtime.lifecycleGen != hubGen) return
                runtime.recordInteractionReansweredLocked()
                state.update { current -> SpatialServerEventProjection.applyInteractionReanswered(current, event) }
            }
            is Hello -> onEventStreamHello(event, hubGen)
            is Pong -> onEventStreamPong(event.id, hubGen)
            is TerminalEvent -> onApplyTerminalEvent(event, hubGen)
            is TerminalControlEvent -> onApplyTerminalControlEvent(event, hubGen)
            is SavedPromptsEvent -> onSavedPromptsEvent(event.manager, hubGen)
            is StarredMessagesEvent -> onStarredMessagesEvent(event.manager, hubGen)
            is persona.core.contracts.HubUpdateEvent -> onHubUpdateEvent(event.update, event.redacted, hubGen)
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
            val terminal = runtime.activeTerminalTransport as? HubTerminalTransport ?: return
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
