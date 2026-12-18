package persona.spacepro.state

import android.content.Context
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import persona.core.contracts.HubScope
import persona.core.contracts.ImageLimitsTable
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatComposerService
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.InboxAssistantTransport
import persona.core.contracts.api.MessageTransport
import persona.core.contracts.api.ReviewApi
import persona.core.contracts.api.TasksApi
import persona.core.demo.DemoHub
import persona.core.hub.HttpExtensionManagement
import persona.core.hub.HubTerminalTransport
import persona.core.hub.HubUrlSigner
import persona.core.hub.HubWebViewAuth
import persona.core.hub.OkHttpHubConnection
import persona.spacepro.voice.HubDictationConfig

/**
 * Shared hub-lifecycle runtime state owned by [SpatialAppController] and accessed by its internal
 * coordinators strictly under the canonical lock hierarchy: `hubStorageLock -> terminalGridsLock`.
 */
internal class SpatialHubRuntime(
    val hubStorageLock: Any = Any(),
    val terminalGridsLock: Any = Any(),
) {
    @Volatile
    var appContext: Context? = null

    var activeDemoHub: DemoHub? = null
    @Volatile var activeLiveConnection: OkHttpHubConnection? = null
    @Volatile var activeWebViewAuth: HubWebViewAuth? = null
    @Volatile var activeUrlSigner: HubUrlSigner? = null
    var activeChatTransport: ChatTransport? = null
    var activeMessageTransport: MessageTransport? = null
    @Volatile var activeComposerService: ChatComposerService? = null
    @Volatile var activeImageLimits: () -> ImageLimitsTable = { ImageLimitsTable.Standard }
    @Volatile var activeTerminalTransport: HubTerminalTransport? = null
    var activeInboxTransport: InboxAssistantTransport? = null
    var activeTasksApi: TasksApi? = null
    @Volatile var activeReviewApi: ReviewApi? = null
    var reviewApiOverride: ReviewApi? = null
    var activeExtensionManagement: HttpExtensionManagement? = null
    @Volatile var activeHubScope: HubScope? = null
    var activeHubId: String? = null
    var activeHubUrl: String? = null
    var activeCandidates: List<String> = emptyList()
    var activeToken: String? = null
    var activeFingerprint: String? = null
    var activeSystemOrigins: Set<String> = emptySet()
    var hubJob: Job? = null
    @Volatile var hubCoroutineScope: CoroutineScope? = null

    /** Monotonic hub-lifecycle generation guarded by [hubStorageLock]. */
    var lifecycleGen: Long = 0L

    /** Monotonic counter bumped on every live `SessionsEvent` / `SessionRowEvent` under [hubStorageLock]. */
    var sessionsEventSeq: Long = 0L

    /** Monotonic counter bumped on every live `InteractionEvent` / `InteractionResolvedEvent` / `InteractionReansweredEvent` under [hubStorageLock]. */
    var interactionsEventSeq: Long = 0L

    sealed interface SessionWsMutation {
        data class MachineSnapshot(val machineId: String, val sessions: List<Session>) : SessionWsMutation
        data class RowUpsert(val session: Session) : SessionWsMutation
    }

    data class InteractionWsMutation(
        val id: String,
        val replacement: Interaction?,
    )

    private val recentSessionMutations = ArrayDeque<Pair<Long, SessionWsMutation>>()
    private val recentInteractionMutations = ArrayDeque<Pair<Long, InteractionWsMutation>>()

    /** Synthetic Demo sessions created locally by Demo Fork/Restore (never known to `DemoHub`). */
    val demoSyntheticItems = LinkedHashMap<SessionKey, MutableList<Item>>()

    fun recordSessionsEventLocked(machineId: String, sessions: List<Session>) {
        sessionsEventSeq += 1L
        recentSessionMutations.addLast(sessionsEventSeq to SessionWsMutation.MachineSnapshot(machineId, sessions))
        while (recentSessionMutations.size > MAX_WAL_MUTATIONS) recentSessionMutations.removeFirst()
    }

    fun recordSessionRowEventLocked(session: Session) {
        sessionsEventSeq += 1L
        recentSessionMutations.addLast(sessionsEventSeq to SessionWsMutation.RowUpsert(session))
        while (recentSessionMutations.size > MAX_WAL_MUTATIONS) recentSessionMutations.removeFirst()
    }

    fun recordInteractionMutationLocked(interactionId: String, replacement: Interaction?) {
        interactionsEventSeq += 1L
        recentInteractionMutations.addLast(interactionsEventSeq to InteractionWsMutation(interactionId, replacement))
        while (recentInteractionMutations.size > MAX_WAL_MUTATIONS) recentInteractionMutations.removeFirst()
    }

    fun recordInteractionReansweredLocked() {
        interactionsEventSeq += 1L
    }

    /**
     * Replays any WebSocket session events received after [startEventSeq] onto the HTTP [snapshot],
     * preserving newer live updates without discarding other machines' sessions.
     * Returns null only when the bounded WAL overflowed (caller schedules a replacement refresh).
     * Caller MUST hold [hubStorageLock].
     */
    fun replaySessionsSinceLocked(snapshot: List<Session>, startEventSeq: Long): List<Session>? {
        if (sessionsEventSeq == startEventSeq) return snapshot
        val firstKeptSeq = recentSessionMutations.firstOrNull()?.first
        if (firstKeptSeq == null || firstKeptSeq > startEventSeq + 1L) return null
        var merged = snapshot
        for ((seq, mutation) in recentSessionMutations) {
            if (seq <= startEventSeq) continue
            merged = when (mutation) {
                is SessionWsMutation.MachineSnapshot ->
                    merged.filterNot { it.machineId == mutation.machineId } + mutation.sessions
                is SessionWsMutation.RowUpsert ->
                    SpatialServerEventProjection.upsertSessionRow(merged, mutation.session)
            }
        }
        return merged
    }

    /**
     * Replays any WebSocket interaction mutations received after [startInteractionsSeq] onto [snapshot],
     * preserving newer live approvals/resolutions without dropping unrelated pending approvals.
     * Returns null only when the bounded WAL overflowed (caller schedules a replacement refresh).
     * Caller MUST hold [hubStorageLock].
     */
    fun replayInteractionsSinceLocked(snapshot: List<Interaction>, startInteractionsSeq: Long): List<Interaction>? {
        if (interactionsEventSeq == startInteractionsSeq) return snapshot
        val after = recentInteractionMutations.filter { it.first > startInteractionsSeq }
        if (after.isEmpty()) return snapshot
        val oldestKept = recentInteractionMutations.firstOrNull()?.first ?: return null
        if (recentInteractionMutations.size >= MAX_WAL_MUTATIONS && oldestKept > startInteractionsSeq + 1L) return null
        var merged = snapshot
        for ((_, mutation) in after) {
            val remaining = merged.filterNot { it.id == mutation.id }
            merged = if (mutation.replacement == null) remaining else remaining + mutation.replacement
        }
        return merged
    }

    /**
     * Archived or otherwise unlisted assistant sessions opened via Hub chat search. Preserved across
     * subsequent `SessionsEvent` and full snapshot reconciliations until replaced by an authoritative row
     * or hub teardown (Wave 9 review hardening).
     */
    val searchOpenedSessions = LinkedHashMap<SessionKey, Session>()

    fun isCurrentHubGen(hubGen: Long): Boolean = synchronized(hubStorageLock) {
        lifecycleGen == hubGen
    }

    fun isCurrentLiveConnection(hubGen: Long, connection: OkHttpHubConnection): Boolean = synchronized(hubStorageLock) {
        lifecycleGen == hubGen && activeLiveConnection === connection
    }

    fun currentWorkspaceHubIdLocked(): String? =
        activeHubId ?: if (activeDemoHub != null) SpatialAppController.DEMO_WORKSPACE_HUB_ID else null

    fun createHubCoroutineScopeLocked(parentScope: CoroutineScope): CoroutineScope {
        hubJob?.cancel()
        val childJob = SupervisorJob(parentScope.coroutineContext[Job])
        val childScope = CoroutineScope(parentScope.coroutineContext + childJob)
        hubJob = childJob
        hubCoroutineScope = childScope
        return childScope
    }

    fun resolveHubWebAccessLocked(): HubWebAccess? {
        val token = activeToken?.takeIf(String::isNotBlank) ?: return null
        val liveUrl = activeLiveConnection?.route?.value?.endpoint?.url ?: activeHubUrl ?: return null
        return SpatialHubEndpoints.resolveHubWebAccess(
            liveUrl = liveUrl,
            allAllowedUrls = (listOfNotNull(activeHubUrl) + activeCandidates).distinct(),
            token = token,
            fingerprint = activeFingerprint,
            systemOrigins = activeSystemOrigins,
        )
    }

    fun currentHubDictationConfig(shouldUseHubLocked: () -> Boolean): HubDictationConfig? = synchronized(hubStorageLock) {
        if (!shouldUseHubLocked()) return@synchronized null
        val connection = activeLiveConnection ?: return@synchronized null
        val token = activeToken?.takeIf(String::isNotBlank) ?: return@synchronized null
        val url = (connection.route.value?.endpoint?.url ?: activeHubUrl)?.takeIf(String::isNotBlank)
            ?: return@synchronized null
        HubDictationConfig(
            hubBaseUrl = url,
            bearerToken = token,
            httpClient = connection.http.client,
        )
    }

    /**
     * Preserves search-opened archived/unlisted sessions across a full authoritative Hub snapshot while
     * dropping stubs once the Hub delivers an authoritative row for the same [SessionKey].
     * Caller MUST hold [hubStorageLock].
     */
    fun mergePreservedSearchSessionsLocked(authoritativeIncoming: List<Session>): List<Session> {
        if (searchOpenedSessions.isEmpty()) return authoritativeIncoming
        val incomingKeys = authoritativeIncoming.mapTo(HashSet(authoritativeIncoming.size)) { it.key }
        incomingKeys.forEach { searchOpenedSessions.remove(it) }
        if (searchOpenedSessions.isEmpty()) return authoritativeIncoming
        return authoritativeIncoming + searchOpenedSessions.values
    }

    /**
     * Applies a per-machine `SessionsEvent` while promoting only rows actually delivered in [incoming]
     * as authoritative (never treating preserved stubs from other machines as authoritative).
     * Caller MUST hold [hubStorageLock].
     */
    fun mergeMachineSessionsEventLocked(
        current: List<Session>,
        machineId: String,
        incoming: List<Session>,
    ): List<Session> {
        if (searchOpenedSessions.isNotEmpty()) {
            incoming.forEach { searchOpenedSessions.remove(it.key) }
        }
        val others = current.filterNot { it.machineId == machineId }
        val combined = others + incoming
        if (searchOpenedSessions.isEmpty()) return combined
        val presentKeys = combined.mapTo(HashSet(combined.size)) { it.key }
        val missingStubs = searchOpenedSessions.values.filter { it.key !in presentKeys }
        return if (missingStubs.isEmpty()) combined else combined + missingStubs
    }

    /** Cancels and clears the active hub coroutine scope early in teardown. Caller MUST hold [hubStorageLock]. */
    fun cancelHubScopeLocked() {
        hubJob?.cancel()
        hubJob = null
        hubCoroutineScope = null
    }

    /** Clears active connection handles during teardown. Caller MUST hold [hubStorageLock]. */
    fun clearHandlesForTeardownLocked(): Pair<DemoHub?, OkHttpHubConnection?> {
        cancelHubScopeLocked()
        val previousDemo = activeDemoHub
        activeDemoHub = null
        val previousLive = activeLiveConnection
        activeLiveConnection = null
        activeWebViewAuth = null
        activeUrlSigner = null
        activeChatTransport = null
        activeMessageTransport = null
        activeComposerService = null
        activeImageLimits = { ImageLimitsTable.Standard }
        activeTerminalTransport = null
        activeInboxTransport = null
        activeTasksApi = null
        activeReviewApi = null
        activeExtensionManagement = null
        activeHubScope = null
        activeHubId = null
        activeHubUrl = null
        activeCandidates = emptyList()
        activeToken = null
        activeFingerprint = null
        activeSystemOrigins = emptySet()
        sessionsEventSeq = 0L
        interactionsEventSeq = 0L
        recentSessionMutations.clear()
        recentInteractionMutations.clear()
        demoSyntheticItems.clear()
        searchOpenedSessions.clear()
        return previousDemo to previousLive
    }

    companion object {
        private const val MAX_WAL_MUTATIONS = 64
    }
}
