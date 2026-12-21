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
import persona.core.contracts.api.InboxActionsTransport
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
import persona.spacepro.remote.ScreenPhase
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
    @Volatile var activeTerminalTransport: persona.core.contracts.api.TerminalTransport? = null
    var activeInboxTransport: InboxAssistantTransport? = null
    var activeInboxActionsTransport: InboxActionsTransport? = null
    var activeTasksApi: TasksApi? = null
    @Volatile var activeReviewApi: ReviewApi? = null
    var reviewApiOverride: ReviewApi? = null
    var activeExtensionManagement: HttpExtensionManagement? = null
    @Volatile var activeHubScope: HubScope? = null
    var activeHubId: String? = null
    var activeHubUrl: String? = null
    var activeCandidates: List<String> = emptyList()
    var activeToken: String? = null
    var activeDeviceId: String? = null
    var activeFingerprint: String? = null
    var activeSystemOrigins: Set<String> = emptySet()
    var hubJob: Job? = null
    @Volatile var hubCoroutineScope: CoroutineScope? = null

    /** Monotonic hub-lifecycle generation guarded by [hubStorageLock]. */
    var lifecycleGen: Long = 0L

    /** All lifecycle generations belonging to the active continuous Demo session (across Demo language refreshes). */
    var activeDemoSessionGens: Set<Long> = emptySet()

    /** Unsent drafts preserved across in-place Demo relocalization (including rapid consecutive language switches). */
    var pendingRelocalizedDemoDrafts: Map<SessionKey, String> = emptyMap()

    /** Active desk preset preserved across in-place Demo relocalization while companions remain open. */
    var pendingRelocalizedDemoPreset: SpatialDeskPresetKind? = null

    /** True after Focus suppresses Overview while the OS Overview window may still remain mounted; guarded by [hubStorageLock]. */
    var overviewExcludedByFocus: Boolean = false
    /** Monotonic epoch incremented each time Focus hides Overview; guarded by [hubStorageLock]. */
    var overviewFocusEpoch: Long = 0L

    data class OverviewAttachment(
        val id: Long,
        val focusEpoch: Long,
    )

    data class PendingOverviewLaunch(
        val token: Long,
        val hubGen: Long,
        val layoutVersion: Long,
        val focusEpoch: Long,
        val isRecall: Boolean,
    )

    /** Per-attachment Focus epochs for mounted Overview windows; guarded by [hubStorageLock]. */
    val attachedOverviews = mutableListOf<OverviewAttachment>()
    var nextOverviewAttachmentId: Long = 0L
    /** Active Overview launch/recall bridging close-reopen and launch-to-mount gaps; guarded by [hubStorageLock]. */
    var nextOverviewLaunchToken: Long = 0L
    var pendingOverviewLaunch: PendingOverviewLaunch? = null

    /** Mounted native Machines workbench attachments coordinating visibility-scoped telemetry polling; guarded by [hubStorageLock]. */
    val attachedMachinesWorkbenches = HashSet<Long>()
    var nextMachinesWorkbenchAttachmentId: Long = 0L
    var machinesPeriodicRefreshJob: Job? = null

    data class RemoteScreenAttachment(
        val id: Long,
        val hubGen: Long,
        val machineId: String,
        val focusEpoch: Long,
        val launchLayoutVersion: Long? = null,
        val launchToken: Long? = null,
        var phase: ScreenPhase = ScreenPhase.Unknown,
    )

    data class RelocalizedRemoteScreenAttachment(
        val id: Long,
        val hubGen: Long,
        val machineId: String,
        val launchLayoutVersion: Long?,
        val launchToken: Long?,
    )

    data class RemoteScreenLaunchOwnership(
        val layoutVersion: Long,
        val fromPreset: Boolean,
        val launchToken: Long,
        val hasBundleToken: Boolean = true,
    )

    /** Per-attachment Focus epochs for mounted Remote Screen windows; guarded by [hubStorageLock]. */
    val attachedRemoteScreens = mutableListOf<RemoteScreenAttachment>()
    /** Per-attachment identities preserved across in-place Demo relocalization; guarded by [hubStorageLock]. */
    val relocalizedMountedRemoteScreens = mutableListOf<RelocalizedRemoteScreenAttachment>()
    /** Unattached Remote Screen launches explicitly started in the current Focus epoch; guarded by [hubStorageLock]. */
    val pendingRemoteScreenLaunches = LinkedHashMap<String, MutableList<RemoteScreenLaunchOwnership>>()
    /** Pending launch token that established [SpatialUiState.activeRemoteScreenMachineId] (explicitly or via fallback), or null when owned by a mounted attachment; guarded by [hubStorageLock]. */
    var activeRemoteScreenLaunchToken: Long? = null
    /** Monotonic epoch bumped whenever live Remote Screen route credentials rotate; guarded by [hubStorageLock]. */
    var remoteScreenRouteEpoch: Long = 0L
    var nextRemoteScreenLaunchToken: Long = 0L
    var nextRemoteScreenAttachmentId: Long = 0L
    var remoteScreenFocusEpoch: Long = 0L
    /** Monotonic workspace layout version fencing Overview/preset/restore operations; guarded by [hubStorageLock]. */
    var workspaceLayoutVersion: Long = 0L
    /** Monotonic preset/restore layout version (distinct from Overview recall) fencing companion window ownership; guarded by [hubStorageLock]. */
    var presetLayoutVersion: Long = 0L

    /** Caller MUST hold [hubStorageLock]. Appends a pending launch for [machineId]. */
    fun recordPendingRemoteScreenLaunchLocked(machineId: String, owner: RemoteScreenLaunchOwnership) {
        pendingRemoteScreenLaunches.getOrPut(machineId) { mutableListOf() }.add(owner)
    }

    /** Caller MUST hold [hubStorageLock]. Removes one specific pending launch (e.g., on failed/superseded launch rollback). Returns true if removed. */
    fun removePendingRemoteScreenLaunchLocked(machineId: String, owner: RemoteScreenLaunchOwnership): Boolean {
        val list = pendingRemoteScreenLaunches[machineId] ?: return false
        val removed = list.remove(owner)
        if (list.isEmpty()) pendingRemoteScreenLaunches.remove(machineId)
        return removed
    }

    /** Caller MUST hold [hubStorageLock]. Removes one pending launch by exact [launchToken] when an unattached container closes. Returns true if removed. */
    fun removePendingRemoteScreenLaunchByTokenLocked(machineId: String, launchToken: Long): RemoteScreenLaunchOwnership? {
        val list = pendingRemoteScreenLaunches[machineId] ?: return null
        val idx = list.indexOfFirst { it.launchToken == launchToken }
        if (idx < 0) return null
        val removed = list.removeAt(idx)
        if (list.isEmpty()) pendingRemoteScreenLaunches.remove(machineId)
        return removed
    }

    /** Caller MUST hold [hubStorageLock]. True when [launchToken] matches a currently pending launch for [machineId]. */
    fun hasPendingRemoteScreenLaunchTokenLocked(machineId: String, launchToken: Long): Boolean =
        pendingRemoteScreenLaunches[machineId]?.any { it.launchToken == launchToken } == true

    /** Caller MUST hold [hubStorageLock]. Consumes the matching pending launch once its window container attaches. */
    fun consumePendingRemoteScreenLaunchLocked(
        machineId: String,
        launchToken: Long?,
        launchLayoutVersion: Long?,
    ) {
        val list = pendingRemoteScreenLaunches[machineId] ?: return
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
        if (list.isEmpty()) pendingRemoteScreenLaunches.remove(machineId)
    }

    /** Caller MUST hold [hubStorageLock]. True when [machineId] has at least one unattached pending launch. */
    fun hasPendingRemoteScreenLaunchLocked(machineId: String): Boolean =
        pendingRemoteScreenLaunches[machineId]?.isNotEmpty() == true

    /**
     * Caller MUST hold [hubStorageLock]. Resets cached per-attachment phases and advances [remoteScreenRouteEpoch]
     * whenever a route change rotates URL/token/fingerprint credentials on live Remote Screen targets or credentials.
     */
    fun invalidateRemoteScreenPhasesForRouteChangeLocked(
        previousTargets: Map<String, RemoteScreenTarget>,
        updatedTargets: Map<String, RemoteScreenTarget>,
        previousCredentials: RemoteScreenCredentials? = null,
        updatedCredentials: RemoteScreenCredentials? = null,
    ) {
        val credsRotated = previousCredentials != null && updatedCredentials != null && (
            previousCredentials.hubUrl != updatedCredentials.hubUrl ||
                previousCredentials.bearerToken != updatedCredentials.bearerToken ||
                previousCredentials.hubFingerprint != updatedCredentials.hubFingerprint ||
                previousCredentials.systemTrusted != updatedCredentials.systemTrusted ||
                previousCredentials.demoMode != updatedCredentials.demoMode
            )
        var anyRotated = credsRotated
        if (credsRotated) {
            attachedRemoteScreens.forEach { att ->
                att.phase = ScreenPhase.Unknown
            }
        }
        updatedTargets.forEach { (machineId, next) ->
            val prev = previousTargets[machineId]
            val rotated = prev != null && (
                prev.hubUrl != next.hubUrl ||
                    prev.bearerToken != next.bearerToken ||
                    prev.hubFingerprint != next.hubFingerprint ||
                    prev.systemTrusted != next.systemTrusted
                )
            if (rotated) {
                anyRotated = true
                attachedRemoteScreens.forEach { att ->
                    if (att.machineId == machineId) {
                        att.phase = ScreenPhase.Unknown
                    }
                }
            }
        }
        if (anyRotated) {
            remoteScreenRouteEpoch += 1L
        }
    }

    /** Caller MUST hold [hubStorageLock]. Returns the effective ScreenPhase across current-epoch attachments for [machineId]. */
    fun effectiveRemoteScreenPhaseLocked(machineId: String): ScreenPhase {
        val eligible = attachedRemoteScreens.filter {
            it.machineId == machineId && it.focusEpoch >= remoteScreenFocusEpoch
        }
        if (eligible.isEmpty()) return ScreenPhase.Unknown
        if (eligible.any { it.phase == ScreenPhase.Live }) return ScreenPhase.Live
        return eligible.lastOrNull { it.phase != ScreenPhase.Unknown }?.phase ?: ScreenPhase.Unknown
    }

    /** Caller MUST hold [hubStorageLock]. Returns the most recent online mounted, relocalized, or pending-launched Remote Screen machine ID. */
    fun fallbackOnlineRemoteScreenIdLocked(onlineIds: Set<String>, markPromoted: Boolean = false): String? {
        attachedRemoteScreens
            .lastOrNull { att -> att.focusEpoch >= remoteScreenFocusEpoch && att.machineId in onlineIds }
            ?.machineId
            ?.let {
                if (markPromoted) activeRemoteScreenLaunchToken = null
                return it
            }
        relocalizedMountedRemoteScreens
            .asSequence()
            .filter { it.machineId in onlineIds }
            .maxByOrNull { it.id }
            ?.machineId
            ?.let {
                if (markPromoted) activeRemoteScreenLaunchToken = null
                return it
            }
        val winningPending = pendingRemoteScreenLaunches.entries
            .asSequence()
            .filter { (id, pending) -> id in onlineIds && pending.isNotEmpty() }
            .mapNotNull { (id, pending) -> pending.maxByOrNull { it.launchToken }?.let { id to it } }
            .maxByOrNull { (_, owner) -> owner.launchToken }
            ?: run {
                if (markPromoted) activeRemoteScreenLaunchToken = null
                return null
            }
        if (markPromoted) {
            activeRemoteScreenLaunchToken = winningPending.second.launchToken
        }
        return winningPending.first
    }

    /**
     * Caller MUST hold [hubStorageLock]. Restores active Remote Screen ownership after in-place Demo
     * relocalization, retaining an active pending launch token when it still identifies an online
     * surviving pending launch and falling back to mounted/relocalized/pending recency otherwise.
     */
    fun restoreActiveRemoteScreenAfterRelocalizationLocked(onlineIds: Set<String>): String? {
        val activeTok = activeRemoteScreenLaunchToken
        if (activeTok != null) {
            val preservedId = pendingRemoteScreenLaunches.entries.firstOrNull { (id, pending) ->
                id in onlineIds && pending.any { it.launchToken == activeTok }
            }?.key
            if (preservedId != null) {
                return preservedId
            }
        }
        return fallbackOnlineRemoteScreenIdLocked(onlineIds = onlineIds, markPromoted = true)
    }

    /**
     * Reconciles Remote Screen targets and active fallback against an authoritative [machines] list.
     * Caller MUST hold [hubStorageLock].
     */
    fun reconcileMachinesForRemoteScreenLocked(
        current: SpatialUiState,
        machines: List<persona.core.contracts.Machine>,
    ): SpatialUiState {
        val machinesById = LinkedHashMap<String, persona.core.contracts.Machine>(machines.size)
        val onlineIds = HashSet<String>(machines.size)
        for (machine in machines) {
            if (machinesById.putIfAbsent(machine.id, machine) == null && machine.online) {
                onlineIds.add(machine.id)
            }
        }
        pendingRemoteScreenLaunches.entries.removeIf { it.key !in machinesById }
        relocalizedMountedRemoteScreens.removeAll { it.machineId !in machinesById }
        val nextRemoteTargets = buildMap(current.remoteScreenTargets.size) {
            current.remoteScreenTargets.forEach { (id, target) ->
                val machine = machinesById[id] ?: return@forEach
                val freshName = machine.displayName
                val freshOs = RemoteScreenTargets.osOf(machine) ?: target.os
                val updated = if (target.machineName == freshName && target.os == freshOs) {
                    target
                } else {
                    target.copy(machineName = freshName, os = freshOs)
                }
                put(id, updated)
            }
        }
        val retained = current.activeRemoteScreenMachineId?.takeIf { it in onlineIds }
        // If the active Remote Screen computer went offline or disappeared, fall back to any other
        // eligible online mounted or pending-launched Remote Screen window (respecting Focus epochs).
        val nextActiveRemoteId = retained ?: fallbackOnlineRemoteScreenIdLocked(onlineIds, markPromoted = true)
        return current.copy(
            machines = machines,
            remoteScreenTargets = nextRemoteTargets,
            activeRemoteScreenMachineId = nextActiveRemoteId,
        )
    }

    /** Monotonic counter bumped on every live `MachinesEvent` under [hubStorageLock]. */
    var machinesEventSeq: Long = 0L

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

    /** Enriched or mutated Demo session overlays that survive `DemoHub` reconnect snapshots. */
    val demoSessionOverrides = LinkedHashMap<SessionKey, Session>()

    /**
     * Monotonic per-session generation bumped under [hubStorageLock] whenever a session is created or
     * converted into a read-only Swarm worker stub, fencing queued writes even across later row restoration.
     */
    val readOnlyStubGenerationBySession = HashMap<SessionKey, Long>()

    fun readOnlyStubGenerationLocked(sessionKey: SessionKey): Long =
        readOnlyStubGenerationBySession[sessionKey] ?: 0L

    fun bumpReadOnlyStubGenerationLocked(sessionKey: SessionKey): Long {
        val next = (readOnlyStubGenerationBySession[sessionKey] ?: 0L) + 1L
        readOnlyStubGenerationBySession[sessionKey] = next
        return next
    }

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
    fun clearHandlesForTeardownLocked(preserveFocusEpochs: Boolean = false): Pair<DemoHub?, OkHttpHubConnection?> {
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
        activeInboxActionsTransport = null
        activeTasksApi = null
        activeReviewApi = null
        activeExtensionManagement = null
        activeHubScope = null
        activeHubId = null
        activeHubUrl = null
        activeCandidates = emptyList()
        activeToken = null
        activeDeviceId = null
        activeFingerprint = null
        activeSystemOrigins = emptySet()
        if (preserveFocusEpochs) {
            attachedRemoteScreens.forEach { att ->
                if (att.focusEpoch >= remoteScreenFocusEpoch) {
                    relocalizedMountedRemoteScreens.add(
                        RelocalizedRemoteScreenAttachment(
                            id = att.id,
                            hubGen = att.hubGen,
                            machineId = att.machineId,
                            launchLayoutVersion = att.launchLayoutVersion,
                            launchToken = att.launchToken,
                        ),
                    )
                }
            }
            // Preserve independent pending direct launches across in-place Demo language refreshes while dropping preset claims.
            val pendingIter = pendingRemoteScreenLaunches.entries.iterator()
            while (pendingIter.hasNext()) {
                val entry = pendingIter.next()
                entry.value.removeAll { it.fromPreset }
                if (entry.value.isEmpty()) pendingIter.remove()
            }
            // Transfer a valid pending Overview recall/open across in-place Demo language refreshes.
            pendingOverviewLaunch = pendingOverviewLaunch?.takeIf {
                !overviewExcludedByFocus && it.focusEpoch >= overviewFocusEpoch
            }?.copy(hubGen = lifecycleGen)
        } else {
            relocalizedMountedRemoteScreens.clear()
            pendingRemoteScreenLaunches.clear()
            activeRemoteScreenLaunchToken = null
            pendingOverviewLaunch = null
        }
        attachedRemoteScreens.clear()
        attachedMachinesWorkbenches.clear()
        machinesPeriodicRefreshJob?.cancel()
        machinesPeriodicRefreshJob = null
        if (!preserveFocusEpochs) {
            overviewExcludedByFocus = false
            remoteScreenFocusEpoch += 1L
            remoteScreenRouteEpoch += 1L
        }
        sessionsEventSeq = 0L
        interactionsEventSeq = 0L
        recentSessionMutations.clear()
        recentInteractionMutations.clear()
        demoSyntheticItems.clear()
        demoSessionOverrides.clear()
        searchOpenedSessions.clear()
        readOnlyStubGenerationBySession.clear()
        return previousDemo to previousLive
    }

    companion object {
        private const val MAX_WAL_MUTATIONS = 64
    }
}
