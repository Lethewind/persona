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
import persona.core.contracts.Hello
import persona.core.contracts.HubScope
import persona.core.contracts.Interaction
import persona.core.contracts.ServerEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.TerminalControlEvent
import persona.core.contracts.TerminalEvent
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.ItemsErrorKind
import persona.core.contracts.api.ItemsQuery
import persona.core.contracts.api.TerminalTransport
import persona.core.hub.HttpInboxAssistantTransport
import persona.core.hub.HttpMessageTransport
import persona.core.hub.OkHttpHubConnection
import persona.spacepro.hooks.PicoOsHooks

internal data class SubscriptionWireDelta(
    val hubGen: Long,
    val connection: OkHttpHubConnection?,
    val terminalTransport: TerminalTransport?,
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
    private val onSubscribeTerminalAtCurrentSize: (TerminalTransport, SessionKey, Boolean) -> Boolean,
    private val onApplyTerminalEvent: (TerminalEvent, Long?) -> Unit,
    private val onApplyTerminalControlEvent: (TerminalControlEvent, Long?) -> Unit = { _, _ -> },
    private val onEventStreamHello: (Hello, Long?) -> Unit = { _, _ -> },
    private val onEventStreamPong: (String?, Long?) -> Unit = { _, _ -> },
    private val onRecordTerminalUnsubscribeBarrier: (SessionKey, Long?) -> Unit = { _, _ -> },
    private val onClearTerminalControlLocked: (SessionKey) -> Unit = {},
    private val onEnsureTerminalPreview: (SessionKey, Long?, Boolean) -> Unit,
    private val onRefreshSessionFiles: (SessionKey) -> Unit,
    private val onRefreshSessionReview: (SessionKey) -> Unit,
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
    private val onActiveAssistantChanged: () -> Unit = {},
    private val onSavedPromptsEvent: (manager: String?, hubGen: Long) -> Unit = { _, _ -> },
    private val onStarredMessagesEvent: (manager: String?, hubGen: Long) -> Unit = { _, _ -> },
    private val onHubUpdateEvent: (update: persona.core.contracts.api.HubUpdateStatus, redacted: Boolean, hubGen: Long) -> Unit = { _, _, _ -> },
    private val onReconcileSessionsLocked: (incoming: List<Session>, complete: Boolean, machineId: String?) -> List<SessionKey> = { _, _, _ -> emptyList() },
    private val onVisibilityChanged: () -> Unit = {},
    private val onLiveSessionActivity: (hubGen: Long) -> Unit = {},
    private val onInvalidateReadOnlyStubLocked: (SessionKey) -> Unit = {},
    private val onStopInlineDictationForSession: (SessionKey, Long) -> Unit = { _, _ -> },
    private val onMessageDeliveredOrKeptLocked: (SessionKey, String) -> Unit = { _, _ -> },
    private val currentLayoutVersionLocked: () -> Long = { 0L },
) {
    private data class DetachedAttachment(
        val id: Long,
        val hubGen: Long,
        var focusEpoch: Long,
        val launchLayoutVersion: Long? = null,
        val launchToken: Long? = null,
    )

    private data class RelocalizedDetachedAttachment(
        val id: Long,
        val hubGen: Long,
        val sessionKey: SessionKey,
        val launchLayoutVersion: Long?,
        val launchToken: Long?,
    )

    private val subscribedSessions = mutableSetOf<SessionKey>()
    private val activeTerminalSessions = mutableSetOf<SessionKey>()
    private data class DetachedLaunchOwnership(
        val layoutVersion: Long,
        val fromPreset: Boolean,
        val launchToken: Long,
        val hasBundleToken: Boolean = true,
    )

    /** Per-attachment Focus epochs so multiple detached windows for the same session stay isolated. */
    private val detachedAgentWindowEpochs = mutableMapOf<SessionKey, MutableList<DetachedAttachment>>()
    /** Unattached launches started via [popOutAgentWindow] while containers mount; guarded by `hubStorageLock`. */
    private val pendingDetachedLaunches = LinkedHashMap<SessionKey, MutableList<DetachedLaunchOwnership>>()
    /** Per-attachment identities preserved across in-place Demo relocalization; guarded by `hubStorageLock`. */
    private val relocalizedMountedDetachedAgents = mutableListOf<RelocalizedDetachedAttachment>()
    /** Monotonic launch token identifying each individual pop-out window launch; guarded by `hubStorageLock`. */
    private var nextDetachedLaunchToken: Long = 0L
    /** Monotonic attachment token assigned under `runtime.terminalGridsLock`. */
    private var nextDetachedAttachmentId: Long = 0L
    /** Monotonic epoch bumped whenever Focus excludes companions, fencing delayed pre-Focus window attachments. */
    @Volatile
    private var focusExclusionEpoch: Long = 0L
    private val itemsAutoRetryJobs = mutableMapOf<SessionKey, Job>()
    private val itemsAutoRetryAttempts = mutableMapOf<SessionKey, Int>()
    private val olderLoadJobs = HashMap<SessionKey, Job>()
    private val olderLoadSeqs = HashMap<SessionKey, Long>()
    private val fullItemJobs = HashMap<Pair<SessionKey, String>, Job>()
    private val fullItemSeqs = HashMap<Pair<SessionKey, String>, Long>()
    internal val eventDispatcher: SpatialServerEventDispatcher = SpatialServerEventDispatcher(
        runtime = runtime,
        state = state,
        defaultScope = defaultScope,
        onApplyTerminalEvent = onApplyTerminalEvent,
        onApplyTerminalControlEvent = onApplyTerminalControlEvent,
        onEventStreamHello = onEventStreamHello,
        onEventStreamPong = onEventStreamPong,
        onEnsureTerminalPreview = onEnsureTerminalPreview,
        onRefreshLiveSnapshot = onRefreshLiveSnapshot,
        onRefreshHubParity = onRefreshHubParity,
        onActiveAssistantChanged = onActiveAssistantChanged,
        onSavedPromptsEvent = onSavedPromptsEvent,
        onStarredMessagesEvent = onStarredMessagesEvent,
        onHubUpdateEvent = onHubUpdateEvent,
        onReconcileSessionsLocked = onReconcileSessionsLocked,
        onVisibilityChanged = onVisibilityChanged,
        onLiveSessionActivity = onLiveSessionActivity,
        onMessageDeliveredOrKeptLocked = onMessageDeliveredOrKeptLocked,
        onFindPromotedStubTerminalsLocked = ::findPromotedStubTerminalsLocked,
        onCloseSubwindowIfInspecting = ::closeSubwindowIfInspecting,
        onCancelItemsAutoRetryLocked = { key ->
            itemsAutoRetryJobs.remove(key)?.cancel()
            itemsAutoRetryAttempts.remove(key)
        },
        onCancelPagingForSessionLocked = ::cancelPagingForSessionLocked,
        onReconcileEchoedItemsLocked = ::reconcileEchoedItemsLocked,
        onUpdatePendingInteraction = { interactionId, replacement, expectedHubGen, expectedHubScope, chatTransport, childScope, reloadResolvedSession ->
            updatePendingInteraction(
                interactionId = interactionId,
                replacement = replacement,
                expectedHubGen = expectedHubGen,
                expectedHubScope = expectedHubScope,
                chatTransport = chatTransport,
                childScope = childScope,
                reloadResolvedSession = reloadResolvedSession,
            )
        },
    )
    /** Monotonic token bumped on every navigation/subwindow/terminal-launch action under `runtime.hubStorageLock`. */
    private var terminalNavigationToken: Long = 0L

    /** Caller MUST hold `runtime.hubStorageLock`. */
    fun advanceTerminalNavigationTokenLocked(): Long {
        terminalNavigationToken += 1L
        return terminalNavigationToken
    }

    fun bumpTerminalNavigationToken() {
        synchronized(runtime.hubStorageLock) {
            terminalNavigationToken += 1L
        }
    }

    /**
     * Routes voice navigation to Assistant through the same terminal cleanup & navigation-token invalidation path
     * as explicit tab/session selection, so active terminals unsubscribe cleanly and pending splits cannot hijack.
     */
    fun navigateToAssistantForVoice(expectedHubGen: Long? = null) {
        val delta = synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return
            terminalNavigationToken += 1L
            val closingSubwindowKey = when (val mode = state.value.subwindowMode) {
                is SubwindowMode.TerminalPane -> mode.paneKey
                is SubwindowMode.AgentInspector -> mode.sessionKey
                else -> null
            }
            state.update { current ->
                current.copy(
                    primaryDestination = PrimaryDestination.Assistant,
                    activeWebDestination = null,
                    settingsOpen = false,
                    subwindowMode = if (current.subwindowMode is SubwindowMode.TerminalPane ||
                        current.subwindowMode is SubwindowMode.AgentInspector
                    ) {
                        SubwindowMode.None
                    } else {
                        current.subwindowMode
                    },
                )
            }
            buildCleanupDeltaLocked(candidateKeys = listOfNotNull(closingSubwindowKey))
        }
        dispatchWireDelta(delta)
    }

    /** Bounded backoff delays (ms) for `/items` tail-load recovery (#22336); injectable for fast deterministic tests. */
    var itemsAutoRetryDelaysMs: LongArray = SpatialErrorFormatting.ITEMS_AUTO_RETRY_DELAYS_MS

    fun subwindowSessionKey(ui: SpatialUiState): SessionKey? = when (val mode = ui.subwindowMode) {
        is SubwindowMode.AgentInspector -> mode.sessionKey
        is SubwindowMode.TerminalPane -> mode.paneKey
        is SubwindowMode.NeedsYouReviewer -> mode.interactionId?.let { id ->
            ui.pendingInteractions.firstOrNull { it.id == id }?.sessionKey
        }
        SubwindowMode.None, SubwindowMode.PicoHooks -> null
    }

    /** Caller MUST hold `runtime.terminalGridsLock`. */
    fun isSessionInUseLocked(ui: SpatialUiState, sessionKey: SessionKey): Boolean {
        if (persona.core.contracts.api.TerminalAddress.isPane(sessionKey.sessionId)) return false
        val usedByAssistant = ui.selectedAssistantSessionKey == sessionKey
        val usedByInspector = (ui.subwindowMode as? SubwindowMode.AgentInspector)?.sessionKey == sessionKey
        val usedByReviewer = (ui.subwindowMode as? SubwindowMode.NeedsYouReviewer)?.let { subwindowSessionKey(ui) } == sessionKey
        val usedByDetached = detachedAgentWindowEpochs[sessionKey]?.any { it.focusEpoch >= focusExclusionEpoch } == true
        return usedByAssistant || usedByInspector || usedByReviewer || usedByDetached
    }

    /** Caller MUST hold `runtime.terminalGridsLock`. */
    fun isTerminalInUseLocked(ui: SpatialUiState, sessionKey: SessionKey): Boolean {
        if (SpatialSwarmBoardModel.isReadOnlySwarmStub(ui.sessions.firstOrNull { it.key == sessionKey })) {
            return false
        }
        val inspector = ui.subwindowMode as? SubwindowMode.AgentInspector
        val usedByInspector = inspector?.sessionKey == sessionKey && inspector.tab == SubwindowTab.Terminal
        val usedByStandalonePane = (ui.subwindowMode as? SubwindowMode.TerminalPane)?.paneKey == sessionKey
        val usedByDetached = detachedAgentWindowEpochs[sessionKey]?.any { it.focusEpoch >= focusExclusionEpoch } == true
        return usedByInspector || usedByStandalonePane || usedByDetached
    }

    /** Returns a snapshot of session keys currently attached in at least one Detached Agent Window. */
    fun attachedDetachedWindowKeysLocked(): Set<SessionKey> = synchronized(runtime.terminalGridsLock) {
        detachedAgentWindowEpochs.keys.toSet()
    }

    /**
     * Returns any session keys that just transitioned from a read-only Swarm worker stub to an
     * authoritative server row while still mounted in a terminal-consuming surface (Detached window or
     * Inspector Terminal tab) and not yet terminal-tracked. Caller MUST hold `runtime.hubStorageLock`.
     */
    fun findPromotedStubTerminalsLocked(previousSessions: List<Session>): List<SessionKey> {
        val prevStubKeys = previousSessions
            .filter(SpatialSwarmBoardModel::isReadOnlySwarmStub)
            .mapTo(HashSet()) { it.key }
        if (prevStubKeys.isEmpty()) return emptyList()
        val current = state.value
        val promotedCandidates = current.sessions
            .filter { it.key in prevStubKeys && !SpatialSwarmBoardModel.isReadOnlySwarmStub(it) }
            .map { it.key }
        if (promotedCandidates.isEmpty()) return emptyList()
        return synchronized(runtime.terminalGridsLock) {
            promotedCandidates.filter { key ->
                isTerminalInUseLocked(current, key) && key !in activeTerminalSessions
            }
        }
    }

    /** Caller MUST hold `runtime.terminalGridsLock`. */
    fun isTerminalTrackedLocked(sessionKey: SessionKey): Boolean = sessionKey in activeTerminalSessions

    /** Caller MUST hold `runtime.hubStorageLock`. */
    fun detachedFocusEpochLocked(): Long = focusExclusionEpoch

    /**
     * Caller MUST hold `runtime.hubStorageLock`. Returns true iff [excludedFocusEpoch] is behind
     * [focusExclusionEpoch] AND no newer post-Focus launch or mounted attachment currently owns the
     * shared `(AGENT_WINDOW_ID, tag)` container for [sessionKey].
     */
    private fun recordPendingDetachedLaunchLocked(sessionKey: SessionKey, owner: DetachedLaunchOwnership) {
        pendingDetachedLaunches.getOrPut(sessionKey) { mutableListOf() }.add(owner)
    }

    private fun removePendingDetachedLaunchLocked(sessionKey: SessionKey, owner: DetachedLaunchOwnership): Boolean {
        val list = pendingDetachedLaunches[sessionKey] ?: return false
        val removed = list.remove(owner)
        if (list.isEmpty()) pendingDetachedLaunches.remove(sessionKey)
        return removed
    }

    /** Caller MUST hold [runtime.hubStorageLock]. Clears popped key & builds wire cleanup delta when no detached owner remains for [sessionKey]. */
    private fun finalizeRemovedDetachedOwnerLocked(sessionKey: SessionKey): SubscriptionWireDelta? {
        val stillOwned = hasCurrentEpochDetachedAttachmentLocked(sessionKey) ||
            hasPendingDetachedLaunchLocked(sessionKey) ||
            relocalizedMountedDetachedAgents.any { it.sessionKey == sessionKey }
        if (stillOwned) return null
        state.update { current ->
            if (current.poppedAgentWindowKey == sessionKey) current.copy(poppedAgentWindowKey = null) else current
        }
        return buildCleanupDeltaLocked(listOf(sessionKey))
    }

    fun retireUnattachedLaunch(sessionKey: SessionKey, launchToken: Long) {
        val delta = synchronized(runtime.hubStorageLock) {
            val list = pendingDetachedLaunches[sessionKey] ?: return
            val idx = list.indexOfFirst { it.launchToken == launchToken }
            if (idx < 0) return
            list.removeAt(idx)
            if (list.isEmpty()) pendingDetachedLaunches.remove(sessionKey)
            finalizeRemovedDetachedOwnerLocked(sessionKey) ?: return
        }
        dispatchWireDelta(delta)
        onVisibilityChanged()
    }

    private fun hasPendingDetachedLaunchTokenLocked(sessionKey: SessionKey, launchToken: Long): Boolean =
        pendingDetachedLaunches[sessionKey]?.any { it.launchToken == launchToken } == true

    private fun consumePendingDetachedLaunchLocked(
        sessionKey: SessionKey,
        launchToken: Long?,
        launchLayoutVersion: Long?,
    ) {
        val list = pendingDetachedLaunches[sessionKey] ?: return
        if (launchToken != null) {
            val matched = list.firstOrNull { it.launchToken == launchToken } ?: return
            list.removeAll { candidate ->
                candidate.launchToken == launchToken ||
                    (candidate.launchToken < launchToken && (!matched.fromPreset || candidate.fromPreset))
            }
        } else if (launchLayoutVersion != null) {
            list.removeAll { it.fromPreset && it.layoutVersion == launchLayoutVersion }
        } else {
            // Tokenless attachment must never consume a bundle-token-bearing direct launch.
            list.removeAll { !it.fromPreset && !it.hasBundleToken }
        }
        if (list.isEmpty()) pendingDetachedLaunches.remove(sessionKey)
    }

    private fun hasPendingDetachedLaunchLocked(sessionKey: SessionKey): Boolean =
        pendingDetachedLaunches[sessionKey]?.isNotEmpty() == true

    fun canSafelyCloseExcludedDetachedLocked(
        sessionKey: SessionKey,
        excludedFocusEpoch: Long?,
    ): Boolean {
        val staleEpoch = excludedFocusEpoch == null || excludedFocusEpoch < focusExclusionEpoch
        if (!staleEpoch) return false
        if (hasPendingDetachedLaunchLocked(sessionKey)) return false
        if (relocalizedMountedDetachedAgents.any { it.sessionKey == sessionKey }) return false
        return synchronized(runtime.terminalGridsLock) {
            detachedAgentWindowEpochs[sessionKey]?.none { it.focusEpoch >= focusExclusionEpoch } != false
        }
    }

    fun canSafelyCloseRevokedDetachedLocked(sessionKey: SessionKey): Boolean {
        if (hasPendingDetachedLaunchLocked(sessionKey)) return false
        if (relocalizedMountedDetachedAgents.any { it.sessionKey == sessionKey }) return false
        return !hasCurrentEpochDetachedAttachmentLocked(sessionKey)
    }

    /**
     * Invalidates unattached preset/restore launches whose layout version predates [newPresetVersion],
     * preserving mounted companions and independently requested direct pop-outs.
     * Caller MUST hold `runtime.hubStorageLock`.
     */
    fun pruneSupersededPresetLaunchesLocked(newPresetVersion: Long): Set<SessionKey> {
        val pruned = LinkedHashSet<SessionKey>()
        val iter = pendingDetachedLaunches.entries.iterator()
        while (iter.hasNext()) {
            val (key, owners) = iter.next()
            owners.removeAll { it.fromPreset && it.layoutVersion < newPresetVersion }
            if (owners.isEmpty()) {
                iter.remove()
                if (!hasCurrentEpochDetachedAttachmentLocked(key)) {
                    pruned += key
                }
            }
        }
        return pruned
    }

    /** Caller MUST hold `runtime.hubStorageLock`. */
    private fun hasCurrentEpochDetachedAttachmentLocked(sessionKey: SessionKey): Boolean =
        synchronized(runtime.terminalGridsLock) {
            detachedAgentWindowEpochs[sessionKey]?.any { it.focusEpoch >= focusExclusionEpoch } == true
        }

    /**
     * Returns session keys currently attached in at least one Detached Agent Window whose attachment
     * epoch meets or exceeds [focusExclusionEpoch] (excluding pre-Focus companion windows until reopened).
     * Caller MUST hold `runtime.hubStorageLock`.
     */
    fun saveableDetachedWindowKeysLocked(includePendingLaunches: Boolean = false): Set<SessionKey> {
        val minEpoch = focusExclusionEpoch
        return synchronized(runtime.terminalGridsLock) {
            buildSet {
                detachedAgentWindowEpochs.entries.forEach { (key, attachments) ->
                    if (attachments.any { it.focusEpoch >= minEpoch }) add(key)
                }
                if (includePendingLaunches) {
                    relocalizedMountedDetachedAgents.forEach { add(it.sessionKey) }
                    pendingDetachedLaunches.forEach { (key, pending) ->
                        if (pending.isNotEmpty()) add(key)
                    }
                }
            }
        }
    }

    /**
     * Captures every attached or recently-launched Detached Agent window key and bumps [focusExclusionEpoch]
     * so Focus can close existing companion windows while fencing any still-mounting launches.
     * Caller MUST hold `runtime.hubStorageLock`.
     */
    fun collectAndMarkDetachedExcludedForFocusLocked(): Set<SessionKey> {
        val keys = buildSet {
            addAll(attachedDetachedWindowKeysLocked())
            addAll(pendingDetachedLaunches.keys)
        }
        pendingDetachedLaunches.clear()
        relocalizedMountedDetachedAgents.clear()
        focusExclusionEpoch += 1L
        return keys
    }

    /**
     * Reconciles wire subscriptions and tracked terminals for companion detached windows canceled or
     * excluded by Focus, preserving any key still consumed by Assistant, Inspector, TerminalPane, or NeedsYou.
     * Caller MUST hold `runtime.hubStorageLock` AFTER clearing `poppedAgentWindowKey` and bumping [focusExclusionEpoch].
     */
    fun cleanupFocusExcludedDetachedLocked(candidateKeys: Collection<SessionKey>): SubscriptionWireDelta? {
        if (candidateKeys.isEmpty()) return null
        return buildCleanupDeltaLocked(candidateKeys = candidateKeys.toList())
    }

    /** Caller MUST hold `runtime.terminalGridsLock`. */
    fun markTerminalTrackedLocked(sessionKey: SessionKey) {
        activeTerminalSessions += sessionKey
    }

    /** Thread-safe snapshot of currently tracked terminal keys for immediate reconnect resubscription. */
    fun trackedTerminalsSnapshot(): List<SessionKey> = synchronized(runtime.hubStorageLock) {
        synchronized(runtime.terminalGridsLock) { activeTerminalSessions.toList() }
    }

    /** Thread-safe snapshot of currently subscribed session keys for unit tests. */
    internal fun trackedSubscribedSessionsSnapshotForTest(): Set<SessionKey> = synchronized(runtime.hubStorageLock) {
        synchronized(runtime.terminalGridsLock) { subscribedSessions.toSet() }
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

    fun selectAssistantSession(
        sessionKey: SessionKey,
        expectedHubGen: Long? = null,
        departedSessionKey: SessionKey? = null,
    ) {
        val capturedHubGen: Long
        var departedKeys: List<SessionKey> = emptyList()
        val delta = synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return
            capturedHubGen = runtime.lifecycleGen
            terminalNavigationToken += 1L
            val previous = state.value.selectedAssistantSessionKey
            val closingSubwindowKey = when (val mode = state.value.subwindowMode) {
                is SubwindowMode.TerminalPane -> mode.paneKey
                is SubwindowMode.AgentInspector -> mode.sessionKey
                else -> null
            }
            val ownedClosingSubwindowKey = ownedCockpitSubwindowDictationKeyLocked(state.value)
            departedKeys = buildList {
                if (previous != null && previous != sessionKey) add(previous)
                if (departedSessionKey != null && departedSessionKey != sessionKey && departedSessionKey !in this) {
                    add(departedSessionKey)
                }
                if (ownedClosingSubwindowKey != null && ownedClosingSubwindowKey != sessionKey && ownedClosingSubwindowKey !in this) {
                    add(ownedClosingSubwindowKey)
                }
            }
            state.update {
                it.copy(
                    selectedAssistantSessionKey = sessionKey,
                    settingsOpen = false,
                    activeWebDestination = null,
                    subwindowMode = if (it.subwindowMode is SubwindowMode.TerminalPane || it.subwindowMode is SubwindowMode.AgentInspector) {
                        SubwindowMode.None
                    } else {
                        it.subwindowMode
                    },
                )
            }
            buildCleanupDeltaLocked(
                candidateKeys = buildList {
                    if (previous != null && previous != sessionKey) add(previous)
                    if (departedSessionKey != null && departedSessionKey != sessionKey && departedSessionKey !in this) {
                        add(departedSessionKey)
                    }
                    if (closingSubwindowKey != null) add(closingSubwindowKey)
                },
                subscribeKey = sessionKey,
            )
        }
        departedKeys.forEach { departed -> onStopInlineDictationForSession(departed, capturedHubGen) }
        dispatchWireDelta(delta)
        loadSessionItems(sessionKey, expectedHubGen = capturedHubGen)
        if (runtime.isCurrentHubGen(capturedHubGen)) {
            onActiveAssistantChanged()
            onVisibilityChanged()
        }
    }

    /** Ensures an archived/unlisted Agent session row exists in state before opening the inspector for a verified star. */
    fun ensureAgentSessionStub(
        sessionKey: SessionKey,
        title: String,
        updatedAt: String? = null,
        expectedHubGen: Long? = null,
    ) {
        if (sessionKey.machineId.isBlank() || sessionKey.sessionId.isBlank()) return
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return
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
                        sourceKind = READ_ONLY_ARCHIVED_STUB_SOURCE_KIND,
                        updatedAt = updatedAt,
                        capabilities = persona.core.contracts.SessionCapabilities(
                            read = true,
                            send = false,
                            modes = false,
                            model = false,
                            close = false,
                            rename = false,
                            terminal = false,
                        ),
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
        expectedHubGen: Long? = null,
    ) {
        if (sessionKey.machineId.isBlank() || sessionKey.sessionId.isBlank()) return
        val capturedHubGen: Long
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return
            capturedHubGen = runtime.lifecycleGen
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
        selectAssistantSession(sessionKey, expectedHubGen = capturedHubGen)
    }

    /**
     * Atomically verifies [expectedHubGen], inserts a read-only Agent session stub if [sessionKey] is unlisted,
     * and opens it in Agent Inspector while holding `runtime.hubStorageLock` so a hub replacement can NEVER
     * leak a stale worker stub into the new workspace.
     */
    fun openAgentWorkerSession(
        sessionKey: SessionKey,
        title: String,
        tab: SubwindowTab = SubwindowTab.Chat,
        expectedHubGen: Long,
    ): Boolean {
        if (sessionKey.machineId.isBlank() || sessionKey.sessionId.isBlank()) return false
        val transport: ChatTransport?
        val hubScope: HubScope?
        val activeScope: CoroutineScope
        val delta = synchronized(runtime.hubStorageLock) {
            if (runtime.lifecycleGen != expectedHubGen) return false
            terminalNavigationToken += 1L
            transport = runtime.activeChatTransport
            hubScope = runtime.activeHubScope
            activeScope = runtime.hubCoroutineScope ?: defaultScope
            val previous = subwindowSessionKey(state.value)
            state.update { current ->
                val stub = Session(
                    machineId = sessionKey.machineId,
                    sessionId = sessionKey.sessionId,
                    title = title,
                    status = "stopped",
                    sourceKind = SpatialSwarmBoardModel.READ_ONLY_SWARM_STUB_SOURCE_KIND,
                    assistant = false,
                    capabilities = persona.core.contracts.SessionCapabilities(
                        read = true,
                        send = false,
                        interrupt = false,
                        approve = false,
                        terminal = false,
                        attach = false,
                        modes = false,
                        close = false,
                        rename = false,
                        model = false,
                    ),
                )
                val existingIdx = current.sessions.indexOfFirst { it.key == sessionKey }
                val nextSessions = when {
                    existingIdx < 0 -> {
                        runtime.searchOpenedSessions[sessionKey] = stub
                        current.sessions + stub
                    }
                    sessionKey in runtime.searchOpenedSessions -> {
                        // Upgrade any pre-existing unauthoritative placeholder (e.g., from Starred recall)
                        // into a strict read-only worker stub until an authoritative server row arrives.
                        runtime.searchOpenedSessions[sessionKey] = stub
                        current.sessions.toMutableList().apply { set(existingIdx, stub) }
                    }
                    else -> current.sessions
                }
                current.copy(
                    sessions = nextSessions,
                    primaryDestination = PrimaryDestination.Agents,
                    activeWebDestination = null,
                    settingsOpen = false,
                    selectedAgentSessionKey = sessionKey,
                    subwindowMode = SubwindowMode.AgentInspector(sessionKey, tab),
                )
            }
            val isNowReadOnlyStub = SpatialSwarmBoardModel.isReadOnlySwarmStub(
                state.value.sessions.firstOrNull { it.key == sessionKey },
            )
            if (isNowReadOnlyStub) {
                runtime.bumpReadOnlyStubGenerationLocked(sessionKey)
                onInvalidateReadOnlyStubLocked(sessionKey)
            }
            buildCleanupDeltaLocked(
                candidateKeys = listOfNotNull(previous, sessionKey.takeIf { isNowReadOnlyStub }),
                subscribeKey = sessionKey,
            )
        }
        dispatchWireDelta(delta)
        onVisibilityChanged()
        if (transport != null && hubScope != null) {
            loadSessionItemsFor(
                sessionKey = sessionKey,
                hubGen = expectedHubGen,
                transport = transport,
                hubScope = hubScope,
                activeScope = activeScope,
            )
        }
        if (runtime.isCurrentHubGen(expectedHubGen)) {
            if (tab == SubwindowTab.Terminal) onEnsureTerminalPreview(sessionKey, expectedHubGen, false)
            if (tab == SubwindowTab.Changes) onRefreshSessionFiles(sessionKey)
        }
        return true
    }

    fun openAgentInSubwindow(
        sessionKey: SessionKey,
        tab: SubwindowTab = SubwindowTab.Chat,
        expectedHubGen: Long? = null,
        returnWebDestination: HubWebDestination? = null,
    ) {
        val capturedHubGen: Long
        val transport: ChatTransport?
        val hubScope: HubScope?
        val activeScope: CoroutineScope
        var departedKey: SessionKey? = null
        val delta = synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return
            terminalNavigationToken += 1L
            capturedHubGen = runtime.lifecycleGen
            transport = runtime.activeChatTransport
            hubScope = runtime.activeHubScope
            activeScope = runtime.hubCoroutineScope ?: defaultScope
            val previous = subwindowSessionKey(state.value)
            departedKey = ownedCockpitSubwindowDictationKeyLocked(state.value)?.takeIf { it != sessionKey }
            state.update {
                it.copy(
                    primaryDestination = PrimaryDestination.Agents,
                    activeWebDestination = null,
                    settingsOpen = false,
                    selectedAgentSessionKey = sessionKey,
                    subwindowMode = SubwindowMode.AgentInspector(
                        sessionKey = sessionKey,
                        tab = tab,
                        returnWebDestination = returnWebDestination,
                    ),
                )
            }
            buildCleanupDeltaLocked(
                candidateKeys = listOfNotNull(previous),
                subscribeKey = sessionKey,
            )
        }
        departedKey?.let { onStopInlineDictationForSession(it, capturedHubGen) }
        dispatchWireDelta(delta)
        onVisibilityChanged()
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
            if (tab == SubwindowTab.Terminal) onEnsureTerminalPreview(sessionKey, capturedHubGen, false)
            if (tab == SubwindowTab.Changes) onRefreshSessionFiles(sessionKey)
        }
    }

    /** Opens a standalone plain-shell terminal (`pane:<id>`) without touching chat session subscriptions. */
    fun openStandaloneTerminalPane(
        paneKey: SessionKey,
        title: String,
        hostKind: String? = null,
        workspaceId: String? = null,
        tabId: String? = null,
        paneId: String = paneKey.sessionId.removePrefix(persona.core.contracts.api.TerminalAddress.PREFIX),
        isHomeSpace: Boolean = false,
        expectedHubGen: Long? = null,
        onlyIfStillOnMachinesOrTerminal: Boolean = false,
        expectedNavigationToken: Long? = null,
    ) {
        val capturedHubGen: Long
        val delta = synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return
            if (expectedNavigationToken != null && terminalNavigationToken != expectedNavigationToken) return
            if (onlyIfStillOnMachinesOrTerminal) {
                val cur = state.value
                val stillInTerminalFlow = !cur.settingsOpen && (
                    cur.subwindowMode is SubwindowMode.TerminalPane ||
                        (cur.activeWebDestination == HubWebDestination.Machines && cur.subwindowMode == SubwindowMode.None)
                    )
                if (!stillInTerminalFlow) return
            }
            terminalNavigationToken += 1L
            capturedHubGen = runtime.lifecycleGen
            val previous = subwindowSessionKey(state.value)
            state.update {
                it.copy(
                    settingsOpen = false,
                    subwindowMode = SubwindowMode.TerminalPane(
                        paneKey = paneKey,
                        title = title,
                        hostKind = hostKind,
                        workspaceId = workspaceId,
                        tabId = tabId,
                        paneId = paneId,
                        isHomeSpace = isHomeSpace,
                    ),
                )
            }
            buildCleanupDeltaLocked(
                candidateKeys = listOfNotNull(previous),
                subscribeKey = null,
            )
        }
        dispatchWireDelta(delta)
        if (runtime.isCurrentHubGen(capturedHubGen)) {
            onEnsureTerminalPreview(paneKey, capturedHubGen, false)
        }
    }

    /** Atomically closes standalone terminal inspector ONLY when still on [expectedHubGen] and viewing one of [paneKeys]. */
    fun closeStandaloneTerminalsIfInspecting(expectedHubGen: Long, paneKeys: Set<SessionKey>) {
        if (paneKeys.isEmpty()) return
        val delta = synchronized(runtime.hubStorageLock) {
            if (runtime.lifecycleGen != expectedHubGen) return
            val currentPane = (state.value.subwindowMode as? SubwindowMode.TerminalPane)?.paneKey ?: return
            if (currentPane !in paneKeys) return
            terminalNavigationToken += 1L
            state.update { ui ->
                if ((ui.subwindowMode as? SubwindowMode.TerminalPane)?.paneKey in paneKeys) {
                    ui.copy(subwindowMode = SubwindowMode.None)
                } else {
                    ui
                }
            }
            buildCleanupDeltaLocked(listOf(currentPane))
        }
        dispatchWireDelta(delta)
    }

    /** Atomically closes the Agent inspector ONLY when still on [expectedHubGen] and inspecting [sessionKey]. */
    fun closeSubwindowIfInspecting(expectedHubGen: Long, sessionKey: SessionKey) {
        val delta = synchronized(runtime.hubStorageLock) {
            if (runtime.lifecycleGen != expectedHubGen) return
            val current = state.value
            val currentInspector = current.subwindowMode as? SubwindowMode.AgentInspector
            val inspectingRemoved = currentInspector?.sessionKey == sessionKey
            val selectedRemoved = current.selectedAgentSessionKey == sessionKey
            if (!inspectingRemoved && !selectedRemoved) return
            if (inspectingRemoved) terminalNavigationToken += 1L
            state.update { ui ->
                val activeInspector = (ui.subwindowMode as? SubwindowMode.AgentInspector)?.takeIf { it.sessionKey == sessionKey }
                val restoreDest = activeInspector?.returnWebDestination
                ui.copy(
                    subwindowMode = if (activeInspector != null) SubwindowMode.None else ui.subwindowMode,
                    primaryDestination = if (restoreDest != null) PrimaryDestination.Assistant else ui.primaryDestination,
                    activeWebDestination = restoreDest ?: ui.activeWebDestination,
                    selectedAgentSessionKey = if (ui.selectedAgentSessionKey == sessionKey) null else ui.selectedAgentSessionKey,
                )
            }
            if (inspectingRemoved) buildCleanupDeltaLocked(listOf(sessionKey)) else null
        }
        delta?.let(::dispatchWireDelta)
        onVisibilityChanged()
    }

    fun switchSubwindowTab(tab: SubwindowTab) {
        val sessionKey: SessionKey
        val capturedHubGen: Long
        val delta = synchronized(runtime.hubStorageLock) {
            val mode = state.value.subwindowMode as? SubwindowMode.AgentInspector ?: return
            if (mode.tab == tab) return
            capturedHubGen = runtime.lifecycleGen
            sessionKey = mode.sessionKey
            state.update { it.copy(subwindowMode = mode.copy(tab = tab)) }
            buildCleanupDeltaLocked(listOf(sessionKey))
        }
        dispatchWireDelta(delta)
        if (runtime.isCurrentHubGen(capturedHubGen)) {
            onVisibilityChanged()
            if (tab == SubwindowTab.Terminal) onEnsureTerminalPreview(sessionKey, capturedHubGen, false)
            if (tab == SubwindowTab.Changes) onRefreshSessionFiles(sessionKey)
        }
    }

    fun focusComputerAgents(
        machineId: String,
        expectedHubGen: Long? = null,
    ) {
        if (machineId.isBlank()) return
        val capturedHubGen: Long
        var departedKey: SessionKey? = null
        val delta = synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return
            capturedHubGen = runtime.lifecycleGen
            terminalNavigationToken += 1L
            val closingKey = subwindowSessionKey(state.value)
            departedKey = ownedCockpitSubwindowDictationKeyLocked(state.value)
            state.update {
                val layoutChanged = it.primaryDestination != PrimaryDestination.Agents ||
                    it.selectedMachineFilterId != machineId
                it.copy(
                    primaryDestination = PrimaryDestination.Agents,
                    selectedMachineFilterId = machineId,
                    activeCustomDeskPresetId = if (layoutChanged) null else it.activeCustomDeskPresetId,
                    settingsOpen = false,
                    activeWebDestination = null,
                    forceWebParity = false,
                    quickSwitcherOpen = false,
                    subwindowMode = SubwindowMode.None,
                )
            }
            if (closingKey != null) buildCleanupDeltaLocked(listOf(closingKey)) else null
        }
        departedKey?.let { onStopInlineDictationForSession(it, capturedHubGen) }
        delta?.let(::dispatchWireDelta)
        if (runtime.isCurrentHubGen(capturedHubGen)) {
            onVisibilityChanged()
        }
    }

    /**
     * Returns the cockpit inspector session key ONLY when the cockpit actually owns a mounted Chat composer
     * and no detached Agent window is attached for that session. Caller MUST hold `runtime.hubStorageLock`.
     */
    private fun ownedCockpitSubwindowDictationKeyLocked(ui: SpatialUiState): SessionKey? {
        val inspector = ui.subwindowMode as? SubwindowMode.AgentInspector ?: return null
        if (inspector.tab != SubwindowTab.Chat) return null
        val key = inspector.sessionKey
        return key.takeIf { detachedAgentWindowEpochs[key]?.isNotEmpty() != true }
    }

    fun closeSubwindow(
        expectedHubGen: Long? = null,
        restoreReturnDestination: Boolean = true,
    ) {
        val capturedHubGen: Long
        var closingSession: SessionKey? = null
        val delta = synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return
            capturedHubGen = runtime.lifecycleGen
            terminalNavigationToken += 1L
            val closingKey = subwindowSessionKey(state.value)
            closingSession = ownedCockpitSubwindowDictationKeyLocked(state.value)
            val restoreDest = if (restoreReturnDestination) {
                (state.value.subwindowMode as? SubwindowMode.AgentInspector)?.returnWebDestination
            } else {
                null
            }
            state.update { ui ->
                if (restoreDest != null) {
                    ui.copy(
                        subwindowMode = SubwindowMode.None,
                        primaryDestination = PrimaryDestination.Assistant,
                        activeWebDestination = restoreDest,
                    )
                } else {
                    ui.copy(subwindowMode = SubwindowMode.None)
                }
            }
            buildCleanupDeltaLocked(listOfNotNull(closingKey))
        }
        closingSession?.let { onStopInlineDictationForSession(it, capturedHubGen) }
        dispatchWireDelta(delta)
        onVisibilityChanged()
    }

    fun reviewNextNeedsYou() {
        var nextKeyToLoad: SessionKey? = null
        val capturedHubGen: Long
        val delta = synchronized(runtime.hubStorageLock) {
            capturedHubGen = runtime.lifecycleGen
            terminalNavigationToken += 1L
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
        onVisibilityChanged()
        nextKeyToLoad?.let { loadSessionItems(it, expectedHubGen = capturedHubGen) }
    }

    fun popOutAgentWindow(
        context: Context,
        sessionKey: SessionKey,
        expectedHubGen: Long? = null,
        expectedLayoutVersion: Long? = null,
    ) {
        val capturedHubGen: Long
        val capturedFocusEpoch: Long
        val capturedLayoutVersion: Long
        val launchOwner: DetachedLaunchOwnership
        val isUnpaired: Boolean
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return
            if (expectedLayoutVersion != null && currentLayoutVersionLocked() != expectedLayoutVersion) return
            capturedHubGen = runtime.lifecycleGen
            capturedFocusEpoch = focusExclusionEpoch
            capturedLayoutVersion = currentLayoutVersionLocked()
            val token = ++nextDetachedLaunchToken
            launchOwner = DetachedLaunchOwnership(
                layoutVersion = capturedLayoutVersion,
                fromPreset = expectedLayoutVersion != null,
                launchToken = token,
            )
            isUnpaired = state.value.workspaceMode == WorkspaceMode.Unpaired
            // Register pending launch BEFORE invoking the OS window container so a concurrent stale-window
            // close guard running during launch cannot close the freshly launched shared tag.
            if (!isUnpaired) {
                recordPendingDetachedLaunchLocked(sessionKey, launchOwner)
                if (expectedLayoutVersion == null && state.value.activeCustomDeskPresetId != null) {
                    state.update { it.copy(activeCustomDeskPresetId = null) }
                }
            }
        }
        val launched = PicoOsHooks.openDetachedAgentWindow(
            context = context,
            machineId = sessionKey.machineId,
            sessionId = sessionKey.sessionId,
            expectedHubGen = if (isUnpaired) null else capturedHubGen,
            focusEpoch = if (isUnpaired) null else capturedFocusEpoch,
            expectedLayoutVersion = if (isUnpaired) null else expectedLayoutVersion,
            launchToken = launchOwner.launchToken,
        )
        if (!launched) {
            var rollbackDelta: SubscriptionWireDelta? = null
            if (!isUnpaired) {
                synchronized(runtime.hubStorageLock) {
                    val removed = removePendingDetachedLaunchLocked(sessionKey, launchOwner)
                    if (removed) {
                        rollbackDelta = finalizeRemovedDetachedOwnerLocked(sessionKey)
                    }
                }
            }
            rollbackDelta?.let {
                dispatchWireDelta(it)
                onVisibilityChanged()
            }
            return
        }
        var superseded = false
        var closeStaleLaunch = false
        var rollbackDelta: SubscriptionWireDelta? = null
        val delta = synchronized(runtime.hubStorageLock) {
            if (runtime.lifecycleGen != capturedHubGen) {
                // Preserve a successful direct launch that survived an in-place Demo language relocalization
                // within the same Focus epoch; only remove invalidated/preset owners.
                val preservedDirectDemoLaunch = !isUnpaired &&
                    expectedLayoutVersion == null &&
                    focusExclusionEpoch == capturedFocusEpoch &&
                    hasPendingDetachedLaunchTokenLocked(sessionKey, launchOwner.launchToken)
                if (!preservedDirectDemoLaunch && !isUnpaired) {
                    val removed = removePendingDetachedLaunchLocked(sessionKey, launchOwner)
                    if (removed) {
                        rollbackDelta = finalizeRemovedDetachedOwnerLocked(sessionKey)
                    }
                }
                superseded = true
                return@synchronized null
            }
            val layoutMatches = expectedLayoutVersion == null || currentLayoutVersionLocked() == expectedLayoutVersion
            val allowPoppedKey = focusExclusionEpoch == capturedFocusEpoch && layoutMatches
            if (!allowPoppedKey) {
                superseded = true
                if (!isUnpaired) {
                    val removed = removePendingDetachedLaunchLocked(sessionKey, launchOwner)
                    if (removed) {
                        rollbackDelta = finalizeRemovedDetachedOwnerLocked(sessionKey)
                    }
                }
                closeStaleLaunch = if (focusExclusionEpoch != capturedFocusEpoch) {
                    canSafelyCloseExcludedDetachedLocked(sessionKey, capturedFocusEpoch)
                } else {
                    !isUnpaired && canSafelyCloseRevokedDetachedLocked(sessionKey)
                }
                return@synchronized null
            }
            state.update {
                it.copy(
                    selectedAgentSessionKey = sessionKey,
                    poppedAgentWindowKey = sessionKey,
                )
            }
            buildCleanupDeltaLocked(emptyList(), subscribeKey = sessionKey)
        }
        if (superseded) {
            rollbackDelta?.let {
                dispatchWireDelta(it)
                onVisibilityChanged()
            }
            if (closeStaleLaunch) {
                PicoOsHooks.closeDetachedAgentWindow(context, sessionKey.machineId, sessionKey.sessionId)
            }
            return
        }
        delta?.let(::dispatchWireDelta)
        loadSessionItems(sessionKey, expectedHubGen = capturedHubGen)
        onEnsureTerminalPreview(sessionKey, capturedHubGen, false)
    }

    fun attachDetachedAgentWindow(
        sessionKey: SessionKey,
        expectedHubGen: Long? = null,
        launchFocusEpoch: Long? = null,
        launchLayoutVersion: Long? = null,
        launchToken: Long? = null,
    ): Long? {
        val capturedHubGen: Long
        val attachmentId: Long
        val isEligible: Boolean
        val delta = synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return null
            val matchesPendingToken = launchToken != null &&
                hasPendingDetachedLaunchTokenLocked(sessionKey, launchToken)
            val relocIdx = if (matchesPendingToken) {
                -1
            } else {
                relocalizedMountedDetachedAgents.indexOfFirst { entry ->
                    entry.sessionKey == sessionKey &&
                        entry.launchLayoutVersion == launchLayoutVersion &&
                        entry.launchToken == launchToken
                }
            }
            val allowedByRelocalization = relocIdx >= 0
            if (launchLayoutVersion != null &&
                launchLayoutVersion != currentLayoutVersionLocked() &&
                !allowedByRelocalization
            ) {
                return null
            }
            if (allowedByRelocalization) {
                relocalizedMountedDetachedAgents.removeAt(relocIdx)
            }
            capturedHubGen = runtime.lifecycleGen
            val effectiveEpoch = launchFocusEpoch ?: focusExclusionEpoch
            isEligible = effectiveEpoch >= focusExclusionEpoch
            if (isEligible && !allowedByRelocalization) {
                consumePendingDetachedLaunchLocked(
                    sessionKey = sessionKey,
                    launchToken = launchToken,
                    launchLayoutVersion = launchLayoutVersion,
                )
            }
            attachmentId = synchronized(runtime.terminalGridsLock) {
                nextDetachedAttachmentId += 1L
                val id = nextDetachedAttachmentId
                detachedAgentWindowEpochs
                    .getOrPut(sessionKey) { mutableListOf() }
                    .add(
                        DetachedAttachment(
                            id = id,
                            hubGen = capturedHubGen,
                            focusEpoch = effectiveEpoch,
                            launchLayoutVersion = launchLayoutVersion,
                            launchToken = launchToken,
                        ),
                    )
                id
            }
            if (isEligible) {
                buildCleanupDeltaLocked(emptyList(), subscribeKey = sessionKey)
            } else {
                null
            }
        }
        if (!isEligible) {
            return attachmentId
        }
        delta?.let(::dispatchWireDelta)
        if (runtime.isCurrentHubGen(capturedHubGen)) {
            onVisibilityChanged()
        }
        loadSessionItems(sessionKey, expectedHubGen = capturedHubGen)
        onEnsureTerminalPreview(sessionKey, capturedHubGen, true)
        return attachmentId
    }

    fun detachAgentWindow(
        sessionKey: SessionKey,
        expectedHubGen: Long? = null,
        attachmentId: Long? = null,
        finalContainerDispose: Boolean = false,
    ) {
        val delta = synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) {
                if (!finalContainerDispose) return
                val relocIdx = if (attachmentId != null) {
                    relocalizedMountedDetachedAgents.indexOfFirst {
                        it.sessionKey == sessionKey && it.hubGen == expectedHubGen && it.id == attachmentId
                    }
                } else {
                    relocalizedMountedDetachedAgents.indexOfLast {
                        it.sessionKey == sessionKey && it.hubGen == expectedHubGen
                    }
                }
                if (relocIdx < 0) return
                relocalizedMountedDetachedAgents.removeAt(relocIdx)
                if (!hasCurrentEpochDetachedAttachmentLocked(sessionKey) &&
                    !hasPendingDetachedLaunchLocked(sessionKey) &&
                    relocalizedMountedDetachedAgents.none { it.sessionKey == sessionKey }
                ) {
                    state.update { current ->
                        if (current.poppedAgentWindowKey == sessionKey) current.copy(poppedAgentWindowKey = null) else current
                    }
                }
                return
            }
            val minEpoch = focusExclusionEpoch
            var noCurrentEpochAttachmentsLeft = false
            var removedCurrentEpochAttachment = false
            synchronized(runtime.terminalGridsLock) {
                val attachments = detachedAgentWindowEpochs[sessionKey]
                if (attachments != null && attachments.isNotEmpty()) {
                    val removed = if (attachmentId != null) {
                        val idx = attachments.indexOfFirst { it.id == attachmentId }
                        if (idx >= 0) attachments.removeAt(idx) else null
                    } else {
                        attachments.removeAt(attachments.lastIndex)
                    }
                    if (removed != null) {
                        if (removed.focusEpoch >= minEpoch) {
                            removedCurrentEpochAttachment = true
                        }
                        if (attachments.isEmpty()) {
                            detachedAgentWindowEpochs.remove(sessionKey)
                            noCurrentEpochAttachmentsLeft = true
                        } else if (attachments.none { it.focusEpoch >= minEpoch }) {
                            noCurrentEpochAttachmentsLeft = true
                        }
                    }
                }
            }
            // Pending unattached launches are tracked separately and consumed only when their own
            // container attaches, so disposing any mounted attachment never strips a genuinely pending launch.
            if (noCurrentEpochAttachmentsLeft &&
                !hasPendingDetachedLaunchLocked(sessionKey) &&
                relocalizedMountedDetachedAgents.none { it.sessionKey == sessionKey }
            ) {
                state.update { current ->
                    val activePresetMatchesKey = removedCurrentEpochAttachment &&
                        current.activeCustomDeskPresetId?.let { activeId ->
                            current.customDeskPresets.firstOrNull { it.id == activeId }
                                ?.snapshot?.normalizedDetachedKeys?.contains(sessionKey) == true
                        } == true
                    val clearPopped = current.poppedAgentWindowKey == sessionKey
                    if (!clearPopped && !activePresetMatchesKey) {
                        current
                    } else {
                        current.copy(
                            poppedAgentWindowKey = if (clearPopped) null else current.poppedAgentWindowKey,
                            activeCustomDeskPresetId = if (activePresetMatchesKey) null else current.activeCustomDeskPresetId,
                        )
                    }
                }
            }
            buildCleanupDeltaLocked(listOf(sessionKey))
        }
        dispatchWireDelta(delta)
        onVisibilityChanged()
    }

    /** Cancels event collectors and auto-retry jobs under `runtime.hubStorageLock` and clears tracking under `terminalGridsLock`. */
    fun clearForTeardownLocked(preserveFocusEpoch: Boolean = false) {
        terminalNavigationToken += 1L
        if (preserveFocusEpoch) {
            synchronized(runtime.terminalGridsLock) {
                detachedAgentWindowEpochs.forEach { (key, attachments) ->
                    attachments.forEach { att ->
                        if (att.focusEpoch >= focusExclusionEpoch) {
                            relocalizedMountedDetachedAgents.add(
                                RelocalizedDetachedAttachment(
                                    id = att.id,
                                    hubGen = att.hubGen,
                                    sessionKey = key,
                                    launchLayoutVersion = att.launchLayoutVersion,
                                    launchToken = att.launchToken,
                                ),
                            )
                        }
                    }
                }
            }
            // Preserve independent pending direct launches across in-place Demo language refreshes while dropping preset claims.
            val pendingIter = pendingDetachedLaunches.entries.iterator()
            while (pendingIter.hasNext()) {
                val entry = pendingIter.next()
                entry.value.removeAll { it.fromPreset }
                if (entry.value.isEmpty()) pendingIter.remove()
            }
        } else {
            pendingDetachedLaunches.clear()
            relocalizedMountedDetachedAgents.clear()
            focusExclusionEpoch += 1L
        }
        eventDispatcher.cancelForTeardownLocked()
        clearAutoRetryLocked()
        clearPagingJobsLocked()
    }

    /** Caller MUST hold `runtime.hubStorageLock`. */
    private fun clearPagingJobsLocked() {
        olderLoadJobs.values.forEach { it.cancel() }
        olderLoadJobs.clear()
        olderLoadSeqs.clear()
        fullItemJobs.values.forEach { it.cancel() }
        fullItemJobs.clear()
        fullItemSeqs.clear()
    }

    /** Caller MUST hold `runtime.hubStorageLock`. */
    private fun cancelPagingForSessionLocked(sessionKey: SessionKey) {
        olderLoadJobs.remove(sessionKey)?.cancel()
        olderLoadSeqs[sessionKey] = (olderLoadSeqs[sessionKey] ?: 0L) + 1L
        val iter = fullItemJobs.entries.iterator()
        while (iter.hasNext()) {
            val (keyPair, job) = iter.next()
            if (keyPair.first == sessionKey) {
                job.cancel()
                iter.remove()
                fullItemSeqs[keyPair] = (fullItemSeqs[keyPair] ?: 0L) + 1L
            }
        }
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
        detachedAgentWindowEpochs.clear()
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

    fun loadSessionItems(sessionKey: SessionKey, expectedHubGen: Long? = null) {
        val hubGen: Long
        val transport: ChatTransport
        val hubScope: HubScope
        val activeScope: CoroutineScope
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return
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

    fun retrySessionItems(sessionKey: SessionKey, expectedHubGen: Long? = null) {
        val hubGen: Long
        val transport: ChatTransport
        val hubScope: HubScope
        val activeScope: CoroutineScope
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return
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
                    var epochChanged = false
                    state.update { current ->
                        val mergedResult = SpatialTranscriptPagingModel.mergeTailLoadState(
                            prev = current.itemsLoadBySession[sessionKey],
                            existingItems = current.itemsBySession[sessionKey].orEmpty(),
                            response = response,
                            fallbackRetryArmed = fallbackRetryArmed,
                        )
                        epochChanged = mergedResult.historyEpochChanged
                        current.copy(
                            itemsBySession = current.itemsBySession + (sessionKey to mergedResult.items),
                            itemsLoadBySession = current.itemsLoadBySession + (sessionKey to mergedResult.loadState),
                        )
                    }
                    if (epochChanged) {
                        cancelPagingForSessionLocked(sessionKey)
                    }
                    reconcileEchoedItemsLocked(sessionKey, response.items)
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

    /** Loads the next older page of transcript items (`beforeSeq`) for [sessionKey] (Wave 37). */
    fun loadOlderSessionItems(sessionKey: SessionKey, expectedHubGen: Long? = null) {
        val hubGen: Long
        val seq: Long
        val beforeSeq: Int
        val expectedHistory: String?
        val transport: ChatTransport
        val hubScope: HubScope
        val activeScope: CoroutineScope
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return
            val prevLoad = state.value.itemsLoadBySession[sessionKey] ?: return
            if (!prevLoad.hasOlder) {
                if (prevLoad.olderError != null) {
                    state.update { current ->
                        val cur = current.itemsLoadBySession[sessionKey] ?: return@update current
                        current.copy(itemsLoadBySession = current.itemsLoadBySession + (sessionKey to cur.copy(olderError = null)))
                    }
                }
                return
            }
            if (prevLoad.loadingOlder || olderLoadJobs[sessionKey]?.isActive == true) return
            val candidateBefore = prevLoad.oldestSeq ?: state.value.itemsBySession[sessionKey]?.minOfOrNull { it.seq }
            if (candidateBefore == null || candidateBefore <= 0) return
            transport = runtime.activeChatTransport ?: return
            hubScope = runtime.activeHubScope ?: return
            activeScope = runtime.hubCoroutineScope ?: defaultScope
            hubGen = runtime.lifecycleGen
            beforeSeq = candidateBefore
            expectedHistory = prevLoad.historyToken
            seq = (olderLoadSeqs[sessionKey] ?: 0L) + 1L
            olderLoadSeqs[sessionKey] = seq
            state.update { current ->
                val cur = current.itemsLoadBySession[sessionKey] ?: SessionItemsLoadState()
                current.copy(
                    itemsLoadBySession = current.itemsLoadBySession + (
                        sessionKey to cur.copy(loadingOlder = true, olderError = null)
                    ),
                )
            }
        }

        val job = activeScope.launch {
            var reloadTailForEpoch = false
            try {
                val response = transport.items(sessionKey, ItemsQuery(beforeSeq = beforeSeq))
                synchronized(runtime.hubStorageLock) {
                    if (runtime.lifecycleGen != hubGen ||
                        runtime.activeHubScope !== hubScope ||
                        olderLoadSeqs[sessionKey] != seq
                    ) {
                        return@launch
                    }
                    olderLoadJobs.remove(sessionKey)
                    val prevLoad = state.value.itemsLoadBySession[sessionKey] ?: SessionItemsLoadState()
                    val existing = state.value.itemsBySession[sessionKey].orEmpty()
                    when (val merged = SpatialTranscriptPagingModel.mergeOlderPageState(prevLoad, existing, response, expectedHistory)) {
                        SpatialOlderPageMergeResult.EpochChanged -> {
                            reloadTailForEpoch = true
                            state.update { current ->
                                val cur = current.itemsLoadBySession[sessionKey] ?: SessionItemsLoadState()
                                current.copy(
                                    itemsLoadBySession = current.itemsLoadBySession + (
                                        sessionKey to cur.copy(loadingOlder = false, olderError = null)
                                    ),
                                )
                            }
                        }
                        is SpatialOlderPageMergeResult.Applied -> {
                            state.update { current ->
                                current.copy(
                                    itemsBySession = current.itemsBySession + (sessionKey to merged.items),
                                    itemsLoadBySession = current.itemsLoadBySession + (sessionKey to merged.loadState),
                                )
                            }
                            reconcileEchoedItemsLocked(sessionKey, response.items)
                        }
                    }
                }
                if (reloadTailForEpoch) {
                    loadSessionItemsFor(
                        sessionKey = sessionKey,
                        hubGen = hubGen,
                        transport = transport,
                        hubScope = hubScope,
                        activeScope = activeScope,
                    )
                }
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (err: Exception) {
                synchronized(runtime.hubStorageLock) {
                    if (runtime.lifecycleGen != hubGen ||
                        runtime.activeHubScope !== hubScope ||
                        olderLoadSeqs[sessionKey] != seq
                    ) {
                        return@launch
                    }
                    olderLoadJobs.remove(sessionKey)
                    val msg = SpatialTranscriptPagingModel.redactError(err, state.value.selectedLanguageTag)
                    state.update { current ->
                        val cur = current.itemsLoadBySession[sessionKey] ?: SessionItemsLoadState()
                        current.copy(
                            itemsLoadBySession = current.itemsLoadBySession + (
                                sessionKey to cur.copy(loadingOlder = false, olderError = msg)
                            ),
                        )
                    }
                }
            } finally {
                synchronized(runtime.hubStorageLock) {
                    if (runtime.lifecycleGen == hubGen &&
                        runtime.activeHubScope === hubScope &&
                        olderLoadSeqs[sessionKey] == seq
                    ) {
                        olderLoadJobs.remove(sessionKey)
                        val cur = state.value.itemsLoadBySession[sessionKey]
                        if (cur != null && cur.loadingOlder) {
                            state.update { current ->
                                val latest = current.itemsLoadBySession[sessionKey] ?: return@update current
                                current.copy(
                                    itemsLoadBySession = current.itemsLoadBySession + (
                                        sessionKey to latest.copy(loadingOlder = false)
                                    ),
                                )
                            }
                        }
                    }
                }
            }
        }
        synchronized(runtime.hubStorageLock) {
            if (runtime.lifecycleGen == hubGen &&
                runtime.activeHubScope === hubScope &&
                olderLoadSeqs[sessionKey] == seq
            ) {
                if (job.isActive) olderLoadJobs[sessionKey] = job
            } else {
                job.cancel()
            }
        }
    }

    /** Fetches the full uncut item text via `ChatTransport.fullItem` for a truncated row (Wave 37). */
    fun expandFullItem(sessionKey: SessionKey, itemId: String, expectedHubGen: Long? = null) {
        val cleanId = itemId.trim()
        if (cleanId.isEmpty()) return
        val keyPair = sessionKey to cleanId
        val hubGen: Long
        val seq: Long
        val transport: ChatTransport
        val hubScope: HubScope
        val activeScope: CoroutineScope
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return
            val prevLoad = state.value.itemsLoadBySession[sessionKey] ?: SessionItemsLoadState()
            if (cleanId in prevLoad.expandingItemIds || fullItemJobs[keyPair]?.isActive == true) return
            transport = runtime.activeChatTransport ?: return
            hubScope = runtime.activeHubScope ?: return
            activeScope = runtime.hubCoroutineScope ?: defaultScope
            hubGen = runtime.lifecycleGen
            seq = (fullItemSeqs[keyPair] ?: 0L) + 1L
            fullItemSeqs[keyPair] = seq
            state.update { current ->
                val cur = current.itemsLoadBySession[sessionKey] ?: SessionItemsLoadState()
                current.copy(
                    itemsLoadBySession = current.itemsLoadBySession + (
                        sessionKey to cur.copy(
                            expandingItemIds = cur.expandingItemIds + cleanId,
                            itemExpandErrorsById = cur.itemExpandErrorsById - cleanId,
                        )
                    ),
                )
            }
        }

        val job = activeScope.launch {
            try {
                val rawFetched = transport.fullItem(sessionKey, cleanId)
                synchronized(runtime.hubStorageLock) {
                    if (runtime.lifecycleGen != hubGen ||
                        runtime.activeHubScope !== hubScope ||
                        fullItemSeqs[keyPair] != seq
                    ) {
                        return@launch
                    }
                    fullItemJobs.remove(keyPair)
                    val existingItems = state.value.itemsBySession[sessionKey].orEmpty()
                    val existingRow = existingItems.firstOrNull { it.id == cleanId }
                    val resolved = SpatialTranscriptPagingModel.resolveExpandedItem(existingRow, rawFetched)
                    if (resolved != null) {
                        state.update { current ->
                            val existing = current.itemsBySession[sessionKey].orEmpty()
                            val merged = SpatialParityCodecs.mergeSessionItems(existing, listOf(resolved))
                            val cur = current.itemsLoadBySession[sessionKey] ?: SessionItemsLoadState()
                            current.copy(
                                itemsBySession = current.itemsBySession + (sessionKey to merged),
                                itemsLoadBySession = current.itemsLoadBySession + (
                                    sessionKey to cur.copy(
                                        expandingItemIds = cur.expandingItemIds - cleanId,
                                        itemExpandErrorsById = cur.itemExpandErrorsById - cleanId,
                                    )
                                ),
                            )
                        }
                        reconcileEchoedItemsLocked(sessionKey, listOf(resolved))
                    } else {
                        val unavailableMsg = SpatialTranscriptPagingModel.fullItemUnavailableMessage(
                            state.value.selectedLanguageTag,
                        )
                        state.update { current ->
                            val cur = current.itemsLoadBySession[sessionKey] ?: SessionItemsLoadState()
                            current.copy(
                                itemsLoadBySession = current.itemsLoadBySession + (
                                    sessionKey to cur.copy(
                                        expandingItemIds = cur.expandingItemIds - cleanId,
                                        itemExpandErrorsById = cur.itemExpandErrorsById + (cleanId to unavailableMsg),
                                    )
                                ),
                            )
                        }
                    }
                }
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (err: Exception) {
                synchronized(runtime.hubStorageLock) {
                    if (runtime.lifecycleGen != hubGen ||
                        runtime.activeHubScope !== hubScope ||
                        fullItemSeqs[keyPair] != seq
                    ) {
                        return@launch
                    }
                    fullItemJobs.remove(keyPair)
                    val msg = SpatialTranscriptPagingModel.redactError(err, state.value.selectedLanguageTag)
                    state.update { current ->
                        val cur = current.itemsLoadBySession[sessionKey] ?: SessionItemsLoadState()
                        current.copy(
                            itemsLoadBySession = current.itemsLoadBySession + (
                                sessionKey to cur.copy(
                                    expandingItemIds = cur.expandingItemIds - cleanId,
                                    itemExpandErrorsById = cur.itemExpandErrorsById + (cleanId to msg),
                                )
                            ),
                        )
                    }
                }
            } finally {
                synchronized(runtime.hubStorageLock) {
                    if (runtime.lifecycleGen == hubGen &&
                        runtime.activeHubScope === hubScope &&
                        fullItemSeqs[keyPair] == seq
                    ) {
                        fullItemJobs.remove(keyPair)
                        val cur = state.value.itemsLoadBySession[sessionKey]
                        if (cur != null && cleanId in cur.expandingItemIds) {
                            state.update { current ->
                                val latest = current.itemsLoadBySession[sessionKey] ?: return@update current
                                current.copy(
                                    itemsLoadBySession = current.itemsLoadBySession + (
                                        sessionKey to latest.copy(expandingItemIds = latest.expandingItemIds - cleanId)
                                    ),
                                )
                            }
                        }
                    }
                }
            }
        }
        synchronized(runtime.hubStorageLock) {
            if (runtime.lifecycleGen == hubGen &&
                runtime.activeHubScope === hubScope &&
                fullItemSeqs[keyPair] == seq
            ) {
                if (job.isActive) fullItemJobs[keyPair] = job
            } else {
                job.cancel()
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
                detachedAgentWindowEpochs.isNotEmpty()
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
                    onClearTerminalControlLocked(key)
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
            if (subscribeKey != null && !persona.core.contracts.api.TerminalAddress.isPane(subscribeKey.sessionId)) {
                subscribedSessions += subscribeKey
                subSess += subscribeKey
            }
        }
        val terminal = runtime.activeTerminalTransport
        if (terminal != null && unsubTerms.isNotEmpty()) {
            // Enqueue terminal_unsubscribe + FIFO ping barrier atomically while still holding hubStorageLock,
            // so a concurrent reopen can never restore tracking before the unsubscribe + barrier are sent.
            for (key in unsubTerms) {
                val _ = runCatching { terminal.unsubscribe(key) }
                onRecordTerminalUnsubscribeBarrier(key, runtime.lifecycleGen)
            }
        }
        return SubscriptionWireDelta(
            hubGen = runtime.lifecycleGen,
            connection = runtime.activeLiveConnection,
            terminalTransport = terminal,
            subscribeSessions = subSess,
            unsubscribeSessions = unsubSess,
            unsubscribeTerminals = emptyList(),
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

    /**
     * Atomically verifies hub/connection identity and terminal tracking under `hubStorageLock -> terminalGridsLock`
     * before enqueueing `terminal_subscribe` (non-blocking in-memory WebSocket buffer write), eliminating
     * close/subscribe races and ensuring strict wire ordering with [unsubscribeTerminalIfUntracked].
     */
    fun subscribeTerminalIfStillTracked(
        hubGen: Long,
        connection: OkHttpHubConnection?,
        terminalTransport: TerminalTransport,
        sessionKey: SessionKey,
        isReconnect: Boolean = false,
    ): Boolean = synchronized(runtime.hubStorageLock) {
        val sameConn = runtime.lifecycleGen == hubGen &&
            (connection == null || runtime.activeLiveConnection === connection) &&
            runtime.activeTerminalTransport === terminalTransport
        if (!sameConn) return false
        val isReadOnlyStub = SpatialSwarmBoardModel.isReadOnlySwarmStub(
            state.value.sessions.firstOrNull { it.key == sessionKey },
        )
        if (isReadOnlyStub) return false
        val tracked = synchronized(runtime.terminalGridsLock) { sessionKey in activeTerminalSessions }
        if (!tracked) return false
        onSubscribeTerminalAtCurrentSize(terminalTransport, sessionKey, isReconnect)
    }

    /**
     * Atomically verifies the pane is untracked and enqueues `terminal_unsubscribe` followed immediately by
     * its FIFO WebSocket `ping` barrier under `hubStorageLock`, so no concurrent reopen `terminal_subscribe`
     * can interleave between `unsubscribe` and `ping`.
     */
    fun unsubscribeTerminalIfUntracked(
        terminalTransport: TerminalTransport,
        sessionKey: SessionKey,
        expectedHubGen: Long? = null,
    ) {
        synchronized(runtime.hubStorageLock) {
            val sameConn = (expectedHubGen == null || runtime.lifecycleGen == expectedHubGen) &&
                runtime.activeTerminalTransport === terminalTransport
            if (!sameConn) return
            val isReadOnlyStub = SpatialSwarmBoardModel.isReadOnlySwarmStub(
                state.value.sessions.firstOrNull { it.key == sessionKey },
            )
            val stillTracked = !isReadOnlyStub &&
                synchronized(runtime.terminalGridsLock) { sessionKey in activeTerminalSessions }
            if (stillTracked) return
            terminalTransport.unsubscribe(sessionKey)
            onRecordTerminalUnsubscribeBarrier(sessionKey, expectedHubGen)
        }
    }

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
    ) = eventDispatcher.attachHubCollectorsLocked(
        connection = connection,
        hubGen = hubGen,
        activeScope = activeScope,
        chatTransport = chatTransport,
        hubScope = hubScope,
    )

    fun applyServerEventForTest(event: ServerEvent, expectedHubGen: Long? = null) =
        eventDispatcher.applyServerEventForTest(event = event, expectedHubGen = expectedHubGen)

    /**
     * Reconciles echoed `clientMsgId`s from authoritative transcript items (backlog or live items) so a
     * message already committed on the server can never remain restorable, sendable, or in `retryOpIds`
     * even if the separate `MessageSendStateEvent(delivered)` was missed. Caller MUST hold `runtime.hubStorageLock`.
     */
    internal fun reconcileEchoedItemsLocked(sessionKey: SessionKey, items: List<persona.core.contracts.Item>) {
        if (items.isEmpty()) return
        val echoedClientIds = LinkedHashSet<String>(items.size * 2)
        for (item in items) {
            collectEchoedClientIds(item, echoedClientIds)
        }
        if (echoedClientIds.isEmpty()) return
        for (cid in echoedClientIds) {
            onMessageDeliveredOrKeptLocked(sessionKey, cid)
        }
        state.update { current ->
            val existing = current.optimisticMessages[sessionKey].orEmpty()
            if (existing.isEmpty()) return@update current
            var changed = false
            val updated = existing.map { msg ->
                if (msg.clientMessageId in echoedClientIds && msg.status != OptimisticStatus.Delivered) {
                    changed = true
                    msg.copy(status = OptimisticStatus.Delivered)
                } else {
                    msg
                }
            }
            if (!changed) current else current.copy(optimisticMessages = current.optimisticMessages + (sessionKey to updated))
        }
    }

    companion object {
        internal const val READ_ONLY_ARCHIVED_STUB_SOURCE_KIND: String = "archived_stub"
    }
}
