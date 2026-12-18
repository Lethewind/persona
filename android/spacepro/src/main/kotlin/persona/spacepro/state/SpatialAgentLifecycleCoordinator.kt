package persona.spacepro.state

import android.content.Context
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import persona.core.contracts.HubScope
import persona.core.contracts.Item
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AgentArchives
import persona.core.contracts.api.AgentOperationFailure
import persona.core.contracts.api.AgentOperationPreferences
import persona.core.contracts.api.AgentOperations
import persona.core.contracts.parseTime
import persona.core.demo.DemoHub
import persona.core.domain.sort.AgentPreferences
import persona.core.domain.sort.SessionRename
import persona.core.domain.sort.canClose
import persona.core.domain.sort.canRename
import persona.core.domain.sort.toggleMute
import persona.core.domain.sort.togglePin
import persona.core.hub.HttpAgentArchives
import persona.core.hub.HttpAgentOperations
import persona.core.hub.HubFailure
import persona.core.hub.OkHttpHubConnection
import persona.spacepro.R
import java.io.IOException
import java.time.Instant

/**
 * Pure Kotlin capability gates, preference projections, and error formatting for Wave 14
 * Native Agent Session Lifecycle Operations (Pin, Mute, Rename, Fork, Archive/Restore, Close, Delete).
 */
object SpatialAgentLifecycleModel {
    private val ACTIVE_ARCHIVE_BLOCKED_STATUSES = setOf("working", "blocked")
    private val ACTIVE_ARCHIVE_BLOCKED_STATES = setOf("working", "needs_you")

    fun spacePreferenceKey(session: Session): String? =
        session.spaceName?.takeIf(String::isNotBlank)?.let { "${session.machineId}/$it" }

    fun isPinned(session: Session, pins: AgentOperationPreferences): Boolean =
        session.key.path in pins.sessions

    fun isMuted(session: Session, mutes: AgentOperationPreferences): Boolean =
        AgentPreferences(mutes.spaces, mutes.sessions, mutes.allowed)
            .mutes(session.key.path, spacePreferenceKey(session))

    fun togglePinPreferences(
        current: AgentOperationPreferences,
        session: Session,
    ): AgentOperationPreferences {
        val toggled = AgentPreferences(current.spaces, current.sessions, current.allowed)
            .togglePin(session.key.path, space = false)
        return AgentOperationPreferences(toggled.spaces, toggled.sessions, toggled.allowed)
    }

    fun toggleMutePreferences(
        current: AgentOperationPreferences,
        session: Session,
    ): AgentOperationPreferences {
        val toggled = AgentPreferences(current.spaces, current.sessions, current.allowed)
            .toggleMute(session.key.path, spacePreferenceKey(session))
        return AgentOperationPreferences(toggled.spaces, toggled.sessions, toggled.allowed)
    }

    fun canRename(session: Session): Boolean =
        !session.assistant && !session.archived && session.canRename

    fun canFork(session: Session): Boolean =
        !session.assistant && !session.archived && session.canFork

    fun canClose(session: Session): Boolean =
        !session.assistant && !session.archived && session.isLive && session.canClose

    fun canDelete(session: Session): Boolean =
        !session.assistant && !session.archived && session.canDelete

    /**
     * Exact parity with `AgentArchivesState.kt` `Session.canArchiveAgent` and `AgentsScreen.kt`:
     * active foreground/background work or ANY pending interaction blocks archiving.
     */
    fun canArchive(
        session: Session,
        archivesSupported: Boolean,
        hasPendingInteraction: Boolean = false,
    ): Boolean = archivesSupported &&
        !hasPendingInteraction &&
        !session.assistant &&
        !session.archived &&
        !session.starting &&
        session.status !in ACTIVE_ARCHIVE_BLOCKED_STATUSES &&
        session.state !in ACTIVE_ARCHIVE_BLOCKED_STATES &&
        !session.awaitsReply &&
        session.pendingInteractions == 0 &&
        session.backgroundWorking != true &&
        session.backgroundCount == 0 &&
        (session.runningWorkflowsCount ?: 0) == 0 &&
        (session.runningSubagents ?: 0) == 0 &&
        session.subagents.orEmpty().none { it.running }

    fun operationKey(kind: String, key: SessionKey): String = "$kind:${key.path}"

    /** Returns true when a write outcome is ambiguous (5xx, 408, or dropped connection). */
    fun isUncertainWriteError(err: Throwable): Boolean {
        if (err is AgentOperationFailure) return err.uncertain
        val failure = err as? HubFailure
        if (failure != null) {
            val status = failure.status
            return status == null || status >= 500 || status == 408
        }
        return err is IOException
    }

    fun sortArchivedSessions(sessions: List<Session>): List<Session> = sessions
        .filter { !it.assistant && it.archived }
        .sortedByDescending { session ->
            parseTime(session.archiveChangedAt ?: session.updatedAt)?.toEpochMilli() ?: 0L
        }

    fun formatOperationError(err: Throwable, languageTag: String): String {
        if (isUncertainWriteError(err)) {
            return UNCERTAIN_ERROR_CODE
        }
        val root = if (err is AgentOperationFailure) err.cause ?: err else err
        return SpatialErrorFormatting.formatUserFacingError(root, languageTag)
    }

    /** Minimal offline stub for a freshly branched Claude/Agent conversation until the hub pushes authoritative fields. */
    fun buildForkStub(source: Session, newSessionId: String, effectiveTitle: String): Session = Session(
        machineId = source.machineId,
        sessionId = newSessionId,
        title = effectiveTitle,
        cwd = source.cwd,
        repoRoot = source.repoRoot,
        worktree = source.worktree,
        branch = source.branch,
        agent = source.agent,
        status = "offline",
        state = "offline",
        updatedAt = Instant.now().toString(),
        canFork = false,
    )

    fun demoArchivedSessions(machines: List<Machine>, context: Context? = null): List<Session> {
        val machineId = machines.firstOrNull()?.id ?: "demo-mac"
        val now = Instant.now()
        val title = context?.let { runCatching { it.getString(R.string.spacepro_demo_archived_agent_title) }.getOrNull() }
            ?: "Refactor spatial shaders"
        return listOf(
            Session(
                machineId = machineId,
                sessionId = "demo-archived-shaders",
                title = title,
                cwd = "/Users/alex/workspace/space-ui",
                branch = "chore/shader-cleanup",
                agent = "claude",
                status = "done",
                state = "idle",
                archived = true,
                archiveChangedAt = now.minusSeconds(7_200L).toString(),
                updatedAt = now.minusSeconds(7_200L).toString(),
                lastText = "Completed shader pass cleanup and verified frame pacing.",
                canFork = true,
            ),
        )
    }

    const val UNCERTAIN_ERROR_CODE = "agent_op_uncertain"
    const val OP_RENAME = "rename"
    const val OP_FORK = "fork"
    const val OP_CLOSE = "close"
    const val OP_DELETE = "delete"
    const val OP_ARCHIVE = "archive"
    const val OP_RESTORE = "restore"
}

/**
 * Coordinates Agent session lifecycle operations (Pin/Mute, Rename, Fork, Archive/Restore, Close, Delete)
 * strictly for non-assistant Agent sessions (Super Rule 4), enforcing:
 * - hub generation fencing (`hubGen`) across ALL state transitions, archive refreshes, and navigation/cleanup callbacks,
 * - full serialization of preference refreshes, mutations, and publication under `prefsMutex` with independent
 *   pins/mutes mutation epochs so a concurrent Pin never discards an initial Mutes refresh,
 * - `AgentOperationFailure.uncertain` / ambiguous transport write locking for Rename, Fork, Close, Delete, Archive, and Restore,
 * - immediate reconciliation against events arriving before a timed-out HTTP response,
 * - per-session success & error maps for complete isolation across sibling spatial windows,
 * - capability gating (`AgentArchives.FEATURE`, `Session.canDelete`, `Session.canClose`, `Session.canFork`, `Session.canRename`),
 * - full local Demo parity.
 */
internal class SpatialAgentLifecycleCoordinator(
    private val hubStorageLock: Any,
    private val state: MutableStateFlow<SpatialUiState>,
    private val defaultScope: CoroutineScope,
    private val currentGenLocked: () -> Long,
    private val activeScopeLocked: () -> CoroutineScope?,
    private val activeLiveConnectionLocked: () -> OkHttpHubConnection?,
    private val activeDemoHubLocked: () -> DemoHub?,
    private val activeHubScopeLocked: () -> HubScope?,
    private val activeTokenLocked: () -> String?,
    private val activeHubUrlLocked: () -> String?,
    private val isCurrentHubGen: (Long) -> Boolean,
    private val onRequestSnapshotRefresh: (expectedHubGen: Long, onComplete: ((Boolean) -> Unit)?) -> Unit,
    private val onOpenForkedSession: (expectedHubGen: Long, key: SessionKey) -> Unit,
    private val onSessionRemoved: (expectedHubGen: Long, key: SessionKey) -> Unit,
    private val onClearPreservedSessionStubLocked: (SessionKey) -> Unit = {},
    private val isPreservedStubLocked: (SessionKey) -> Boolean = { false },
    private val onRegisterDemoSyntheticSessionLocked: (SessionKey, List<Item>) -> Unit = { _, _ -> },
) {
    internal var agentOperationsOverride: AgentOperations? = null
    internal var agentArchivesOverride: AgentArchives? = null

    private data class PendingRenameEntry(
        val targetTitle: String,
        val confirmedAtAuthSeq: Long? = null,
    )

    private sealed interface ExpectedEdit {
        val key: SessionKey
        val opKey: String
        val removes: Boolean
        fun matches(row: Session?, incoming: List<Session>): Boolean

        data class Rename(override val key: SessionKey, val title: String) : ExpectedEdit {
            override val opKey: String = SpatialAgentLifecycleModel.operationKey(SpatialAgentLifecycleModel.OP_RENAME, key)
            override val removes: Boolean = false
            override fun matches(row: Session?, incoming: List<Session>): Boolean = row != null && row.title == title
        }

        /**
         * Resolves automatically ONLY when a newly branched session explicitly declares [key] as its parent
         * (absent from [baselineSessionIds]); unrelated new Agent sessions on the same machine never unlock it.
         */
        data class Fork(override val key: SessionKey, val baselineSessionIds: Set<String>) : ExpectedEdit {
            override val opKey: String = SpatialAgentLifecycleModel.operationKey(SpatialAgentLifecycleModel.OP_FORK, key)
            override val removes: Boolean = false
            override fun matches(row: Session?, incoming: List<Session>): Boolean =
                incoming.any { it.parentKey == key && !it.assistant && it.sessionId !in baselineSessionIds }
        }

        data class Close(override val key: SessionKey) : ExpectedEdit {
            override val opKey: String = SpatialAgentLifecycleModel.operationKey(SpatialAgentLifecycleModel.OP_CLOSE, key)
            override val removes: Boolean = true
            override fun matches(row: Session?, incoming: List<Session>): Boolean = row == null || !row.isLive
        }

        data class Delete(override val key: SessionKey) : ExpectedEdit {
            override val opKey: String = SpatialAgentLifecycleModel.operationKey(SpatialAgentLifecycleModel.OP_DELETE, key)
            override val removes: Boolean = true
            override fun matches(row: Session?, incoming: List<Session>): Boolean = row == null
        }

        data class Archive(override val key: SessionKey) : ExpectedEdit {
            override val opKey: String = SpatialAgentLifecycleModel.operationKey(SpatialAgentLifecycleModel.OP_ARCHIVE, key)
            override val removes: Boolean = true
            override fun matches(row: Session?, incoming: List<Session>): Boolean = row == null || row.archived
        }

        data class Restore(override val key: SessionKey) : ExpectedEdit {
            override val opKey: String = SpatialAgentLifecycleModel.operationKey(SpatialAgentLifecycleModel.OP_RESTORE, key)
            override val removes: Boolean = false
            override fun matches(row: Session?, incoming: List<Session>): Boolean = row != null && !row.archived
        }
    }

    /** Serializes preference refreshes, mutations, AND publication (never acquired while holding [hubStorageLock]). */
    private val prefsMutex = Mutex()
    private var prefsLoadJob: Job? = null
    private var prefsLoadSeq: Long = 0L
    private var pinsMutationEpoch: Long = 0L
    private var mutesMutationEpoch: Long = 0L
    private var pinsLoaded: Boolean = false
    private var mutesLoaded: Boolean = false
    private var archivesLoadJob: Job? = null
    private var archivesLoadSeq: Long = 0L
    private var demoForkCounter: Long = 0L
    /** Monotonic counter incremented on every authoritative session snapshot/event for per-session ordering detection. */
    private var authoritativeSessionsSeq: Long = 0L
    private var completeSnapshotAuthSeq: Long = 0L
    private val machineAuthSeq = mutableMapOf<String, Long>()
    private val sessionAuthSeq = mutableMapOf<SessionKey, Long>()
    private val activeMutationJobs = mutableMapOf<SessionKey, Job>()
    private val expectedUncertain = mutableMapOf<String, ExpectedEdit>()
    private val pendingRemovalEdits = mutableMapOf<SessionKey, ExpectedEdit>()
    private val pendingRenameEntries = mutableMapOf<SessionKey, PendingRenameEntry>()

    private fun latestAuthSeqForLocked(key: SessionKey): Long = maxOf(
        completeSnapshotAuthSeq,
        machineAuthSeq[key.machineId] ?: 0L,
        sessionAuthSeq[key] ?: 0L,
    )

    /** Cancels all in-flight jobs and clears internal reconciliation maps; caller MUST hold [hubStorageLock]. */
    fun clearLocked() {
        prefsLoadJob?.cancel()
        prefsLoadJob = null
        prefsLoadSeq += 1L
        pinsMutationEpoch += 1L
        mutesMutationEpoch += 1L
        pinsLoaded = false
        mutesLoaded = false
        archivesLoadJob?.cancel()
        archivesLoadJob = null
        archivesLoadSeq += 1L
        authoritativeSessionsSeq += 1L
        completeSnapshotAuthSeq = 0L
        machineAuthSeq.clear()
        sessionAuthSeq.clear()
        activeMutationJobs.values.forEach { it.cancel() }
        activeMutationJobs.clear()
        expectedUncertain.clear()
        pendingRemovalEdits.clear()
        pendingRenameEntries.clear()
    }

    private fun isDemoModeLocked(): Boolean =
        activeDemoHubLocked() != null &&
            activeLiveConnectionLocked() == null &&
            agentOperationsOverride == null &&
            agentArchivesOverride == null

    private fun isArchivesSupportedLocked(features: Set<String> = state.value.hubFeatures): Boolean = when {
        agentArchivesOverride != null -> agentArchivesOverride!!.supported
        isDemoModeLocked() -> true
        else -> AgentArchives.FEATURE in features
    }

    private fun activeOperationsLocked(hubGen: Long): AgentOperations? {
        agentOperationsOverride?.let { return it }
        val conn = activeLiveConnectionLocked() ?: return null
        val url = (conn.route.value?.endpoint?.url ?: activeHubUrlLocked())?.takeIf(String::isNotBlank) ?: return null
        val token = activeTokenLocked()?.takeIf(String::isNotBlank) ?: return null
        val scope = activeHubScopeLocked()?.hubId ?: "spacepro"
        return HttpAgentOperations(
            scope = scope,
            baseUrl = url,
            token = token,
            client = conn.http.client,
            isCurrent = { isCurrentHubGen(hubGen) },
        )
    }

    private fun activeArchivesLocked(hubGen: Long): AgentArchives? {
        agentArchivesOverride?.let { return it }
        val conn = activeLiveConnectionLocked() ?: return null
        val url = (conn.route.value?.endpoint?.url ?: activeHubUrlLocked())?.takeIf(String::isNotBlank) ?: return null
        val token = activeTokenLocked()?.takeIf(String::isNotBlank) ?: return null
        return HttpAgentArchives(
            baseUrl = url,
            token = token,
            client = conn.http.client,
            available = { isArchivesSupportedLocked() },
            isCurrent = { isCurrentHubGen(hubGen) },
        )
    }

    private fun SpatialAgentLifecycleState.withSessionSuccess(sessionKey: SessionKey): SpatialAgentLifecycleState {
        val nextSeq = (successSeqBySession[sessionKey] ?: 0L) + 1L
        return copy(
            errorsBySession = errorsBySession - sessionKey,
            successSeqBySession = successSeqBySession + (sessionKey to nextSeq),
        )
    }

    private fun SpatialAgentLifecycleState.withSessionError(sessionKey: SessionKey, message: String): SpatialAgentLifecycleState =
        copy(errorsBySession = errorsBySession + (sessionKey to message))

    fun onHubFeaturesChanged(features: Set<String>, expectedHubGen: Long) {
        synchronized(hubStorageLock) {
            if (!isCurrentHubGen(expectedHubGen)) return
            val supported = isArchivesSupportedLocked(features)
            if (!supported) {
                archivesLoadJob?.cancel()
                archivesLoadJob = null
                archivesLoadSeq += 1L
                val droppedArchiveUncertain = expectedUncertain.filterValues {
                    it is ExpectedEdit.Archive || it is ExpectedEdit.Restore
                }.keys.toSet()
                expectedUncertain.keys.removeAll(droppedArchiveUncertain)
                state.update { current ->
                    current.copy(
                        agentLifecycle = current.agentLifecycle.copy(
                            archivesSupported = false,
                            archivedSessions = emptyList(),
                            archivesLoaded = false,
                            archivesLoading = false,
                            archivesError = null,
                            uncertainOperations = current.agentLifecycle.uncertainOperations - droppedArchiveUncertain,
                        ),
                    )
                }
            } else if (!state.value.agentLifecycle.archivesSupported) {
                state.update { current ->
                    current.copy(
                        agentLifecycle = current.agentLifecycle.copy(archivesSupported = true),
                    )
                }
            }
        }
    }

    /**
     * Reconciles optimistic renames, removals, archived inventory, and ambiguous (`uncertain`) one-shot operations
     * against RAW authoritative Hub sessions (never preserved Wave 13 search/starred stubs).
     * Returns any session keys whose uncertain removals were just confirmed so callers can close inspectors &
     * release subscriptions outside [hubStorageLock].
     * Caller MUST hold [hubStorageLock].
     */
    fun reconcileSessionsLocked(
        incoming: List<Session>,
        complete: Boolean,
        machineId: String? = null,
    ): List<SessionKey> {
        if (isDemoModeLocked()) return emptyList()
        authoritativeSessionsSeq += 1L
        val currentSeq = authoritativeSessionsSeq
        if (complete) {
            completeSnapshotAuthSeq = currentSeq
        } else if (machineId != null) {
            machineAuthSeq[machineId] = currentSeq
        }
        val byKey = incoming.associateBy { it.key }
        byKey.keys.forEach { sessionAuthSeq[it] = currentSeq }
        fun authoritativeFor(key: SessionKey): Boolean =
            complete || (machineId != null && key.machineId == machineId) || key in byKey

        val resolvedUncertainEntries = expectedUncertain.filter { (_, edit) ->
            val row = byKey[edit.key]
            authoritativeFor(edit.key) && edit.matches(row, incoming)
        }
        val resolvedUncertainKeys = resolvedUncertainEntries.keys.toSet()
        expectedUncertain.keys.removeAll(resolvedUncertainKeys)
        val confirmedRemovalKeys = resolvedUncertainEntries.values
            .filter { it.removes }
            .map { it.key }
            .distinct()

        val currentLifecycle = state.value.agentLifecycle
        val renameIterator = pendingRenameEntries.entries.iterator()
        while (renameIterator.hasNext()) {
            val (key, entry) = renameIterator.next()
            if (!authoritativeFor(key)) continue
            val row = byKey[key]
            // Clear optimistic rename once row disappears, matches targetTitle, OR an authoritative
            // update FOR THIS SESSION arrives after HTTP confirmation (so returning to the original title is never masked).
            val resolved = row == null ||
                row.title == entry.targetTitle ||
                (entry.confirmedAtAuthSeq != null && latestAuthSeqForLocked(key) > entry.confirmedAtAuthSeq)
            if (resolved) renameIterator.remove()
        }
        val nextPendingRenames = pendingRenameEntries.mapValues { it.value.targetTitle }

        val resolvedRemovals = pendingRemovalEdits.filter { (key, edit) ->
            authoritativeFor(key) && edit.matches(byKey[key], incoming)
        }.keys.toSet()
        pendingRemovalEdits.keys.removeAll(resolvedRemovals)
        val nextPendingRemovals = currentLifecycle.pendingRemovals - resolvedRemovals
        val nextUncertain = currentLifecycle.uncertainOperations - resolvedUncertainKeys

        // Prune any archived row that re-appeared as an active (non-archived) session in authoritative Hub state.
        val activeRestoredKeys = incoming.asSequence().filter { !it.archived }.map { it.key }.toHashSet()
        val prunedArchived = if (activeRestoredKeys.isEmpty() || currentLifecycle.archivedSessions.isEmpty()) {
            currentLifecycle.archivedSessions
        } else {
            currentLifecycle.archivedSessions.filterNot { it.key in activeRestoredKeys }
        }

        val nextErrors = if (resolvedUncertainKeys.isEmpty()) {
            currentLifecycle.errorsBySession
        } else {
            currentLifecycle.errorsBySession.filterNot { (errKey, errCode) ->
                errCode == SpatialAgentLifecycleModel.UNCERTAIN_ERROR_CODE &&
                    nextUncertain.none { it.endsWith(":${errKey.path}") }
            }
        }
        val clearArchivesUncertainError = currentLifecycle.archivesError == SpatialAgentLifecycleModel.UNCERTAIN_ERROR_CODE &&
            nextUncertain.none { it.startsWith("${SpatialAgentLifecycleModel.OP_RESTORE}:") }

        if (nextPendingRenames != currentLifecycle.pendingRenames ||
            nextPendingRemovals != currentLifecycle.pendingRemovals ||
            nextUncertain != currentLifecycle.uncertainOperations ||
            prunedArchived.size != currentLifecycle.archivedSessions.size ||
            nextErrors != currentLifecycle.errorsBySession ||
            clearArchivesUncertainError
        ) {
            state.update { current ->
                current.copy(
                    agentLifecycle = current.agentLifecycle.copy(
                        pendingRenames = nextPendingRenames,
                        pendingRemovals = nextPendingRemovals,
                        uncertainOperations = nextUncertain,
                        archivedSessions = prunedArchived,
                        errorsBySession = nextErrors,
                        archivesError = if (clearArchivesUncertainError) null else current.agentLifecycle.archivesError,
                    ),
                )
            }
        }
        return confirmedRemovalKeys
    }

    /**
     * Explicit user verification after an ambiguous Fork: refreshes snapshot first while keeping the
     * uncertain Fork lock intact, and releases the lock ONLY after an authoritative refresh succeeds.
     */
    fun verifyUncertainSession(sessionKey: SessionKey) {
        val hubGen: Long
        val forkKey = SpatialAgentLifecycleModel.operationKey(SpatialAgentLifecycleModel.OP_FORK, sessionKey)
        val hadUncertainFork: Boolean
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            hadUncertainFork = forkKey in expectedUncertain
            if (hadUncertainFork) {
                if (sessionKey in state.value.agentLifecycle.busySessionKeys) return
                state.update { current ->
                    current.copy(
                        agentLifecycle = current.agentLifecycle.copy(
                            busySessionKeys = current.agentLifecycle.busySessionKeys + sessionKey,
                        ),
                    )
                }
            }
        }
        onRequestSnapshotRefresh(hubGen) { succeeded ->
            if (!hadUncertainFork) return@onRequestSnapshotRefresh
            synchronized(hubStorageLock) {
                if (!isCurrentHubGen(hubGen)) return@onRequestSnapshotRefresh
                state.update { current ->
                    val lc = current.agentLifecycle
                    val nextBusy = lc.busySessionKeys - sessionKey
                    if (!succeeded) {
                        current.copy(agentLifecycle = lc.copy(busySessionKeys = nextBusy))
                    } else {
                        expectedUncertain.remove(forkKey)
                        val nextUncertain = lc.uncertainOperations - forkKey
                        val nextErrors = if (lc.errorsBySession[sessionKey] == SpatialAgentLifecycleModel.UNCERTAIN_ERROR_CODE &&
                            nextUncertain.none { it.endsWith(":${sessionKey.path}") }
                        ) {
                            lc.errorsBySession - sessionKey
                        } else {
                            lc.errorsBySession
                        }
                        current.copy(
                            agentLifecycle = lc.copy(
                                busySessionKeys = nextBusy,
                                uncertainOperations = nextUncertain,
                                errorsBySession = nextErrors,
                            ),
                        )
                    }
                }
            }
        }
    }

    fun dismissError(sessionKey: SessionKey? = null) {
        synchronized(hubStorageLock) {
            state.update { current ->
                val lc = current.agentLifecycle
                current.copy(
                    agentLifecycle = if (sessionKey != null) {
                        lc.copy(errorsBySession = lc.errorsBySession - sessionKey)
                    } else {
                        lc.copy(errorsBySession = emptyMap(), archivesError = null)
                    },
                )
            }
        }
    }

    fun refreshPreferences() {
        val hubGen: Long
        val ops: AgentOperations?
        val activeScope: CoroutineScope
        val seq: Long
        val startPinsEpoch: Long
        val startMutesEpoch: Long
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            val archivesSupported = isArchivesSupportedLocked()
            if (isDemoModeLocked()) {
                pinsLoaded = true
                mutesLoaded = true
                state.update { current ->
                    current.copy(
                        agentLifecycle = current.agentLifecycle.copy(
                            prefsLoaded = true,
                            prefsLoading = false,
                            archivesSupported = true,
                        ),
                    )
                }
                return
            }
            ops = activeOperationsLocked(hubGen) ?: return
            activeScope = activeScopeLocked() ?: defaultScope
            prefsLoadJob?.cancel()
            prefsLoadSeq += 1L
            seq = prefsLoadSeq
            startPinsEpoch = pinsMutationEpoch
            startMutesEpoch = mutesMutationEpoch
            state.update { current ->
                current.copy(
                    agentLifecycle = current.agentLifecycle.copy(
                        prefsLoading = true,
                        archivesSupported = archivesSupported,
                    ),
                )
            }
        }
        val liveOps = ops ?: return
        val job = activeScope.launch {
            prefsMutex.withLock {
                val (canPublishPinsBefore, canPublishMutesBefore) = synchronized(hubStorageLock) {
                    if (!isCurrentHubGen(hubGen) || prefsLoadSeq != seq) return@withLock
                    (pinsMutationEpoch == startPinsEpoch) to (mutesMutationEpoch == startMutesEpoch)
                }
                if (!canPublishPinsBefore && !canPublishMutesBefore) {
                    synchronized(hubStorageLock) {
                        if (isCurrentHubGen(hubGen) && prefsLoadSeq == seq) {
                            prefsLoadJob = null
                            state.update { it.copy(agentLifecycle = it.agentLifecycle.copy(prefsLoading = false)) }
                        }
                    }
                    return@withLock
                }
                val pinsResult = if (canPublishPinsBefore) runCatching { liveOps.pins() } else null
                val pinsErr = pinsResult?.exceptionOrNull()
                if (pinsErr is CancellationException) throw pinsErr
                val mutesResult = if (canPublishMutesBefore) runCatching { liveOps.mutes() } else null
                val mutesErr = mutesResult?.exceptionOrNull()
                if (mutesErr is CancellationException) throw mutesErr

                synchronized(hubStorageLock) {
                    if (!isCurrentHubGen(hubGen) || prefsLoadSeq != seq) return@withLock
                    prefsLoadJob = null
                    val appliedPins = if (pinsMutationEpoch == startPinsEpoch) pinsResult else null
                    val appliedMutes = if (mutesMutationEpoch == startMutesEpoch) mutesResult else null
                    state.update { current ->
                        var lc = current.agentLifecycle
                        if (appliedPins != null) {
                            if (appliedPins.isSuccess) {
                                pinsLoaded = true
                                lc = lc.copy(pins = appliedPins.getOrThrow())
                            } else if (((pinsErr as? AgentOperationFailure)?.cause ?: pinsErr).let { it is HubFailure && it.status == 404 }) {
                                pinsLoaded = true
                            }
                        }
                        if (appliedMutes != null) {
                            if (appliedMutes.isSuccess) {
                                mutesLoaded = true
                                lc = lc.copy(mutes = appliedMutes.getOrThrow())
                            } else if (((mutesErr as? AgentOperationFailure)?.cause ?: mutesErr).let { it is HubFailure && it.status == 404 }) {
                                mutesLoaded = true
                            }
                        }
                        current.copy(
                            agentLifecycle = lc.copy(
                                prefsLoaded = pinsLoaded && mutesLoaded,
                                prefsLoading = false,
                            ),
                        )
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (!isCurrentHubGen(hubGen) || prefsLoadSeq != seq) {
                job.cancel()
            } else if (job.isActive) {
                prefsLoadJob = job
            }
        }
    }

    fun refreshArchivedSessions(machineId: String? = null, expectedHubGen: Long? = null) {
        val hubGen: Long
        val archivesApi: AgentArchives?
        val activeScope: CoroutineScope
        val seq: Long
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && !isCurrentHubGen(expectedHubGen)) return
            hubGen = currentGenLocked()
            if (isDemoModeLocked()) {
                state.update { current ->
                    current.copy(
                        agentLifecycle = current.agentLifecycle.copy(
                            archivesSupported = true,
                            archivesLoaded = true,
                            archivesLoading = false,
                            archivesError = null,
                        ),
                    )
                }
                return
            }
            if (!isArchivesSupportedLocked()) return
            archivesApi = activeArchivesLocked(hubGen) ?: return
            activeScope = activeScopeLocked() ?: defaultScope
            archivesLoadJob?.cancel()
            archivesLoadSeq += 1L
            seq = archivesLoadSeq
            state.update { current ->
                val keepUncertainRestoreError = current.agentLifecycle.archivesError == SpatialAgentLifecycleModel.UNCERTAIN_ERROR_CODE &&
                    current.agentLifecycle.uncertainOperations.any { it.startsWith("${SpatialAgentLifecycleModel.OP_RESTORE}:") }
                current.copy(
                    agentLifecycle = current.agentLifecycle.copy(
                        archivesSupported = true,
                        archivesLoading = true,
                        archivesError = if (keepUncertainRestoreError) current.agentLifecycle.archivesError else null,
                    ),
                )
            }
        }
        val liveArchives = archivesApi ?: return
        val job = activeScope.launch {
            val result = runCatching {
                if (machineId.isNullOrBlank()) liveArchives.list() else liveArchives.list(machineId)
            }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            synchronized(hubStorageLock) {
                if (!isCurrentHubGen(hubGen) || archivesLoadSeq != seq || !isArchivesSupportedLocked()) return@launch
                archivesLoadJob = null
                state.update { current ->
                    val lc = current.agentLifecycle
                    if (result.isSuccess) {
                        val fetched = result.getOrThrow()
                        val fetchedKeys = fetched.mapTo(HashSet(fetched.size)) { it.key }
                        // Never resurrect an externally restored session that is already active in state.sessions,
                        // while never letting preserved Wave 13 Starred stubs mask genuinely archived sessions.
                        val activeKeys = current.sessions.asSequence()
                            .filter { !it.archived && it.key !in lc.pendingRemovals && !isPreservedStubLocked(it.key) }
                            .map { it.key }
                            .toHashSet()
                        val sorted = SpatialAgentLifecycleModel.sortArchivedSessions(
                            fetched.filterNot { it.key in activeKeys },
                        )
                        // Resolve any uncertain Restore whose session is no longer in the authoritative archive list (when unfiltered).
                        val resolvedRestoreKeys = if (machineId.isNullOrBlank()) {
                            expectedUncertain.filterValues { edit ->
                                edit is ExpectedEdit.Restore && edit.key !in fetchedKeys
                            }.keys.toSet()
                        } else {
                            emptySet()
                        }
                        expectedUncertain.keys.removeAll(resolvedRestoreKeys)
                        val nextUncertain = lc.uncertainOperations - resolvedRestoreKeys
                        val stillHasUncertainRestore = nextUncertain.any { it.startsWith("${SpatialAgentLifecycleModel.OP_RESTORE}:") }
                        current.copy(
                            agentLifecycle = lc.copy(
                                archivedSessions = sorted,
                                archivesLoaded = true,
                                archivesLoading = false,
                                uncertainOperations = nextUncertain,
                                archivesError = if (stillHasUncertainRestore && lc.archivesError == SpatialAgentLifecycleModel.UNCERTAIN_ERROR_CODE) {
                                    lc.archivesError
                                } else {
                                    null
                                },
                            ),
                        )
                    } else {
                        current.copy(
                            agentLifecycle = lc.copy(
                                archivesLoading = false,
                                archivesError = SpatialAgentLifecycleModel.formatOperationError(
                                    err!!,
                                    current.selectedLanguageTag,
                                ),
                            ),
                        )
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (!isCurrentHubGen(hubGen) || archivesLoadSeq != seq) {
                job.cancel()
            } else if (job.isActive) {
                archivesLoadJob = job
            }
        }
    }

    fun togglePin(sessionKey: SessionKey) = togglePreference(sessionKey, pin = true)

    fun toggleMute(sessionKey: SessionKey) = togglePreference(sessionKey, pin = false)

    private fun togglePreference(sessionKey: SessionKey, pin: Boolean) {
        val hubGen: Long
        val session: Session
        val ops: AgentOperations?
        val activeScope: CoroutineScope
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            val ui = state.value
            session = ui.sessions.firstOrNull { it.key == sessionKey && !it.assistant && !it.archived } ?: return
            if (sessionKey in ui.agentLifecycle.busySessionKeys) return
            if (isDemoModeLocked()) {
                state.update { current ->
                    val lc = current.agentLifecycle
                    val updated = if (pin) {
                        lc.copy(pins = SpatialAgentLifecycleModel.togglePinPreferences(lc.pins, session))
                    } else {
                        lc.copy(mutes = SpatialAgentLifecycleModel.toggleMutePreferences(lc.mutes, session))
                    }
                    current.copy(agentLifecycle = updated.withSessionSuccess(sessionKey))
                }
                return
            }
            ops = activeOperationsLocked(hubGen) ?: return
            activeScope = activeScopeLocked() ?: defaultScope
            // Bump ONLY the matching document's epoch so a concurrent Pin never discards initial Mutes refresh (P1-#1).
            if (pin) pinsMutationEpoch += 1L else mutesMutationEpoch += 1L
            state.update { current ->
                val lc = current.agentLifecycle
                current.copy(
                    agentLifecycle = lc.copy(
                        busySessionKeys = lc.busySessionKeys + sessionKey,
                        errorsBySession = lc.errorsBySession - sessionKey,
                    ),
                )
            }
        }
        val liveOps = ops ?: return
        val job = activeScope.launch {
            prefsMutex.withLock {
                if (!isCurrentHubGen(hubGen)) return@withLock
                // Step 1: fetch authoritative baseline before writing (no optimistic state mutated if GET fails).
                val freshResult = runCatching { if (pin) liveOps.pins() else liveOps.mutes() }
                val freshErr = freshResult.exceptionOrNull()
                if (freshErr is CancellationException) throw freshErr
                if (freshResult.isFailure) {
                    synchronized(hubStorageLock) {
                        if (!isCurrentHubGen(hubGen)) return@withLock
                        activeMutationJobs.remove(sessionKey)
                        state.update { current ->
                            val lc = current.agentLifecycle
                            current.copy(
                                agentLifecycle = lc.copy(
                                    busySessionKeys = lc.busySessionKeys - sessionKey,
                                ).withSessionError(
                                    sessionKey,
                                    SpatialAgentLifecycleModel.formatOperationError(freshErr!!, current.selectedLanguageTag),
                                ),
                            )
                        }
                    }
                    return@withLock
                }
                val baseline = freshResult.getOrThrow()
                val next = if (pin) {
                    SpatialAgentLifecycleModel.togglePinPreferences(baseline, session)
                } else {
                    SpatialAgentLifecycleModel.toggleMutePreferences(baseline, session)
                }
                // Step 2: publish optimistic next state while holding prefsMutex so concurrent ops never interleave.
                val publishedOptimistic = synchronized(hubStorageLock) {
                    if (!isCurrentHubGen(hubGen)) return@synchronized false
                    if (pin) pinsMutationEpoch += 1L else mutesMutationEpoch += 1L
                    state.update { current ->
                        val lc = current.agentLifecycle
                        val updated = if (pin) lc.copy(pins = next) else lc.copy(mutes = next)
                        current.copy(agentLifecycle = updated)
                    }
                    true
                }
                if (!publishedOptimistic) return@withLock

                // Step 3: save and atomically commit or roll back to the exact fetched baseline inside prefsMutex.
                val saveResult = runCatching { if (pin) liveOps.savePins(next) else liveOps.saveMutes(next) }
                val saveErr = saveResult.exceptionOrNull()
                if (saveErr is CancellationException) throw saveErr
                synchronized(hubStorageLock) {
                    if (!isCurrentHubGen(hubGen)) return@withLock
                    activeMutationJobs.remove(sessionKey)
                    if (pin) pinsMutationEpoch += 1L else mutesMutationEpoch += 1L
                    state.update { current ->
                        val lc = current.agentLifecycle
                        if (saveResult.isSuccess) {
                            if (pin) pinsLoaded = true else mutesLoaded = true
                            val updated = if (pin) lc.copy(pins = next) else lc.copy(mutes = next)
                            current.copy(
                                agentLifecycle = updated.copy(
                                    prefsLoaded = pinsLoaded && mutesLoaded,
                                    busySessionKeys = lc.busySessionKeys - sessionKey,
                                ).withSessionSuccess(sessionKey),
                            )
                        } else {
                            val rolledBack = if (pin) lc.copy(pins = baseline) else lc.copy(mutes = baseline)
                            current.copy(
                                agentLifecycle = rolledBack.copy(
                                    busySessionKeys = lc.busySessionKeys - sessionKey,
                                ).withSessionError(
                                    sessionKey,
                                    SpatialAgentLifecycleModel.formatOperationError(saveErr!!, current.selectedLanguageTag),
                                ),
                            )
                        }
                    }
                }
            }
        }
        registerMutationJob(hubGen, sessionKey, job)
    }

    fun renameAgentSession(sessionKey: SessionKey, rawTitle: String) {
        val hubGen: Long
        val session: Session
        val previousTitle: String
        val cleanTitle: String
        val ops: AgentOperations?
        val activeScope: CoroutineScope
        val startAuthSeq: Long
        val opKey = SpatialAgentLifecycleModel.operationKey(SpatialAgentLifecycleModel.OP_RENAME, sessionKey)
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            val ui = state.value
            session = ui.sessions.firstOrNull { it.key == sessionKey } ?: return
            if (!SpatialAgentLifecycleModel.canRename(session)) return
            if (sessionKey in ui.agentLifecycle.busySessionKeys) return
            if (opKey in ui.agentLifecycle.uncertainOperations) {
                state.update {
                    it.copy(
                        agentLifecycle = it.agentLifecycle.withSessionError(
                            sessionKey,
                            SpatialAgentLifecycleModel.UNCERTAIN_ERROR_CODE,
                        ),
                    )
                }
                return
            }
            previousTitle = ui.agentLifecycle.pendingRenames[sessionKey] ?: session.title
            val rename = SessionRename.changes(
                session = session.copy(title = previousTitle),
                title = rawTitle,
                tabName = null,
                unified = false,
                canRenameTab = false,
            )
            cleanTitle = rename.title ?: return
            if (isDemoModeLocked()) {
                state.update { current ->
                    current.copy(
                        sessions = current.sessions.map { if (it.key == sessionKey) it.copy(title = cleanTitle) else it },
                        agentLifecycle = current.agentLifecycle.copy(
                            pendingRenames = current.agentLifecycle.pendingRenames + (sessionKey to cleanTitle),
                        ).withSessionSuccess(sessionKey),
                    )
                }
                return
            }
            ops = activeOperationsLocked(hubGen) ?: return
            activeScope = activeScopeLocked() ?: defaultScope
            startAuthSeq = latestAuthSeqForLocked(sessionKey)
            pendingRenameEntries[sessionKey] = PendingRenameEntry(
                targetTitle = cleanTitle,
                confirmedAtAuthSeq = null,
            )
            state.update { current ->
                val lc = current.agentLifecycle
                current.copy(
                    agentLifecycle = lc.copy(
                        busySessionKeys = lc.busySessionKeys + sessionKey,
                        pendingRenames = pendingRenameEntries.mapValues { it.value.targetTitle },
                        errorsBySession = lc.errorsBySession - sessionKey,
                    ),
                )
            }
        }
        val liveOps = ops ?: return
        val job = activeScope.launch {
            val result = runCatching { liveOps.renameSession(sessionKey, cleanTitle, null) }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            var shouldRefresh = false
            synchronized(hubStorageLock) {
                if (!isCurrentHubGen(hubGen)) return@launch
                activeMutationJobs.remove(sessionKey)
                val currentRow = state.value.sessions.firstOrNull { it.key == sessionKey }
                val latestSessionSeq = latestAuthSeqForLocked(sessionKey)
                state.update { current ->
                    val lc = current.agentLifecycle
                    if (result.isSuccess) {
                        shouldRefresh = true
                        val sessionAdvanced = latestSessionSeq > startAuthSeq
                        if (sessionAdvanced || currentRow == null || currentRow.title == cleanTitle) {
                            pendingRenameEntries.remove(sessionKey)
                        } else {
                            pendingRenameEntries[sessionKey] = PendingRenameEntry(
                                targetTitle = cleanTitle,
                                confirmedAtAuthSeq = latestSessionSeq,
                            )
                        }
                        val nextSessions = if (sessionAdvanced) {
                            current.sessions
                        } else {
                            current.sessions.map { if (it.key == sessionKey) it.copy(title = cleanTitle) else it }
                        }
                        current.copy(
                            sessions = nextSessions,
                            agentLifecycle = lc.copy(
                                busySessionKeys = lc.busySessionKeys - sessionKey,
                                pendingRenames = pendingRenameEntries.mapValues { it.value.targetTitle },
                            ).withSessionSuccess(sessionKey),
                        )
                    } else {
                        pendingRenameEntries.remove(sessionKey)
                        val expected = ExpectedEdit.Rename(sessionKey, cleanTitle)
                        val uncertain = SpatialAgentLifecycleModel.isUncertainWriteError(err!!)
                        val alreadyConfirmed = uncertain &&
                            latestSessionSeq > startAuthSeq &&
                            expected.matches(currentRow, state.value.sessions)
                        if (alreadyConfirmed) {
                            current.copy(
                                agentLifecycle = lc.copy(
                                    busySessionKeys = lc.busySessionKeys - sessionKey,
                                    pendingRenames = pendingRenameEntries.mapValues { it.value.targetTitle },
                                ).withSessionSuccess(sessionKey),
                            )
                        } else {
                            if (uncertain) {
                                expectedUncertain[opKey] = expected
                                shouldRefresh = true
                            }
                            current.copy(
                                agentLifecycle = lc.copy(
                                    busySessionKeys = lc.busySessionKeys - sessionKey,
                                    pendingRenames = pendingRenameEntries.mapValues { it.value.targetTitle },
                                    uncertainOperations = if (uncertain) lc.uncertainOperations + opKey else lc.uncertainOperations,
                                ).withSessionError(
                                    sessionKey,
                                    SpatialAgentLifecycleModel.formatOperationError(err, current.selectedLanguageTag),
                                ),
                            )
                        }
                    }
                }
            }
            if (shouldRefresh) onRequestSnapshotRefresh(hubGen, null)
        }
        registerMutationJob(hubGen, sessionKey, job)
    }

    fun forkAgentSession(sessionKey: SessionKey) {
        val hubGen: Long
        val session: Session
        val effectiveTitle: String
        val baselineSessionIds: Set<String>
        val ops: AgentOperations?
        val activeScope: CoroutineScope
        val startAuthSeq: Long
        val opKey = SpatialAgentLifecycleModel.operationKey(SpatialAgentLifecycleModel.OP_FORK, sessionKey)
        var demoForkedKey: SessionKey? = null
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            val ui = state.value
            session = ui.sessions.firstOrNull { it.key == sessionKey } ?: return
            if (!SpatialAgentLifecycleModel.canFork(session)) return
            if (sessionKey in ui.agentLifecycle.busySessionKeys) return
            if (opKey in ui.agentLifecycle.uncertainOperations) {
                state.update {
                    it.copy(
                        agentLifecycle = it.agentLifecycle.withSessionError(
                            sessionKey,
                            SpatialAgentLifecycleModel.UNCERTAIN_ERROR_CODE,
                        ),
                    )
                }
                return
            }
            effectiveTitle = ui.agentLifecycle.pendingRenames[sessionKey] ?: session.displayTitle
            baselineSessionIds = ui.sessions.asSequence()
                .filter { it.machineId == session.machineId && !it.assistant }
                .map { it.sessionId }
                .toHashSet()
            if (isDemoModeLocked()) {
                demoForkCounter += 1L
                val newId = "${session.sessionId}-fork-$demoForkCounter"
                val forkedKey = SessionKey(session.machineId, newId)
                val forkedSession = SpatialAgentLifecycleModel.buildForkStub(
                    source = session,
                    newSessionId = newId,
                    effectiveTitle = "$effectiveTitle (Branch)",
                ).copy(canFork = true)
                val sourceItems = ui.itemsBySession[sessionKey].orEmpty()
                onRegisterDemoSyntheticSessionLocked(forkedKey, sourceItems)
                state.update { current ->
                    current.copy(
                        sessions = current.sessions + forkedSession,
                        itemsBySession = if (sourceItems.isNotEmpty()) {
                            current.itemsBySession + (forkedKey to sourceItems)
                        } else {
                            current.itemsBySession
                        },
                        agentLifecycle = current.agentLifecycle.withSessionSuccess(sessionKey),
                    )
                }
                demoForkedKey = forkedKey
                ops = null
                activeScope = defaultScope
                startAuthSeq = latestAuthSeqForLocked(sessionKey)
            } else {
                ops = activeOperationsLocked(hubGen) ?: return
                activeScope = activeScopeLocked() ?: defaultScope
                startAuthSeq = latestAuthSeqForLocked(sessionKey)
                state.update { current ->
                    val lc = current.agentLifecycle
                    current.copy(
                        agentLifecycle = lc.copy(
                            busySessionKeys = lc.busySessionKeys + sessionKey,
                            errorsBySession = lc.errorsBySession - sessionKey,
                        ),
                    )
                }
            }
        }
        demoForkedKey?.let {
            onOpenForkedSession(hubGen, it)
            return
        }
        val liveOps = ops ?: return
        val job = activeScope.launch {
            val result = runCatching { liveOps.forkSession(sessionKey) }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            var forkedKeyToOpen: SessionKey? = null
            var shouldRefresh = false
            synchronized(hubStorageLock) {
                if (!isCurrentHubGen(hubGen)) return@launch
                activeMutationJobs.remove(sessionKey)
                val latestMachineSeq = latestAuthSeqForLocked(sessionKey)
                state.update { current ->
                    val lc = current.agentLifecycle
                    if (result.isSuccess) {
                        val newSessionId = result.getOrThrow()
                        val forkedKey = SessionKey(session.machineId, newSessionId)
                        forkedKeyToOpen = forkedKey
                        shouldRefresh = true
                        val hasForkedRow = current.sessions.any { it.key == forkedKey }
                        val nextSessions = if (hasForkedRow) {
                            current.sessions
                        } else {
                            current.sessions + SpatialAgentLifecycleModel.buildForkStub(
                                source = session,
                                newSessionId = newSessionId,
                                effectiveTitle = effectiveTitle,
                            )
                        }
                        current.copy(
                            sessions = nextSessions,
                            agentLifecycle = lc.copy(
                                busySessionKeys = lc.busySessionKeys - sessionKey,
                            ).withSessionSuccess(sessionKey),
                        )
                    } else {
                        val expected = ExpectedEdit.Fork(sessionKey, baselineSessionIds)
                        val uncertain = SpatialAgentLifecycleModel.isUncertainWriteError(err!!)
                        val alreadyObservedBranch = uncertain &&
                            latestMachineSeq > startAuthSeq &&
                            expected.matches(null, current.sessions)
                        if (alreadyObservedBranch) {
                            current.copy(
                                agentLifecycle = lc.copy(
                                    busySessionKeys = lc.busySessionKeys - sessionKey,
                                ).withSessionSuccess(sessionKey),
                            )
                        } else {
                            if (uncertain) {
                                expectedUncertain[opKey] = expected
                                shouldRefresh = true
                            }
                            current.copy(
                                agentLifecycle = lc.copy(
                                    busySessionKeys = lc.busySessionKeys - sessionKey,
                                    uncertainOperations = if (uncertain) lc.uncertainOperations + opKey else lc.uncertainOperations,
                                ).withSessionError(
                                    sessionKey,
                                    SpatialAgentLifecycleModel.formatOperationError(err, current.selectedLanguageTag),
                                ),
                            )
                        }
                    }
                }
            }
            forkedKeyToOpen?.let { onOpenForkedSession(hubGen, it) }
            if (shouldRefresh) onRequestSnapshotRefresh(hubGen, null)
        }
        registerMutationJob(hubGen, sessionKey, job)
    }

    fun closeAgentSession(sessionKey: SessionKey) = removeAgentSession(sessionKey, delete = false)

    fun deleteAgentSession(sessionKey: SessionKey) = removeAgentSession(sessionKey, delete = true)

    private fun removeAgentSession(sessionKey: SessionKey, delete: Boolean) {
        val hubGen: Long
        val session: Session
        val ops: AgentOperations?
        val activeScope: CoroutineScope
        val startAuthSeq: Long
        val kind = if (delete) SpatialAgentLifecycleModel.OP_DELETE else SpatialAgentLifecycleModel.OP_CLOSE
        val opKey = SpatialAgentLifecycleModel.operationKey(kind, sessionKey)
        val expected: ExpectedEdit = if (delete) ExpectedEdit.Delete(sessionKey) else ExpectedEdit.Close(sessionKey)
        var demoRemoved = false
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            val ui = state.value
            session = ui.sessions.firstOrNull { it.key == sessionKey } ?: return
            val allowed = if (delete) {
                SpatialAgentLifecycleModel.canDelete(session)
            } else {
                SpatialAgentLifecycleModel.canClose(session)
            }
            if (!allowed) return
            if (sessionKey in ui.agentLifecycle.busySessionKeys) return
            if (opKey in ui.agentLifecycle.uncertainOperations) {
                state.update {
                    it.copy(
                        agentLifecycle = it.agentLifecycle.withSessionError(
                            sessionKey,
                            SpatialAgentLifecycleModel.UNCERTAIN_ERROR_CODE,
                        ),
                    )
                }
                return
            }
            if (isDemoModeLocked()) {
                onClearPreservedSessionStubLocked(sessionKey)
                state.update { current ->
                    current.copy(
                        sessions = current.sessions.filterNot { it.key == sessionKey },
                        agentLifecycle = current.agentLifecycle.copy(
                            pendingRenames = current.agentLifecycle.pendingRenames - sessionKey,
                            pendingRemovals = current.agentLifecycle.pendingRemovals + sessionKey,
                        ).withSessionSuccess(sessionKey),
                    )
                }
                demoRemoved = true
                ops = null
                activeScope = defaultScope
                startAuthSeq = latestAuthSeqForLocked(sessionKey)
            } else {
                ops = activeOperationsLocked(hubGen) ?: return
                activeScope = activeScopeLocked() ?: defaultScope
                startAuthSeq = latestAuthSeqForLocked(sessionKey)
                pendingRemovalEdits[sessionKey] = expected
                state.update { current ->
                    val lc = current.agentLifecycle
                    current.copy(
                        agentLifecycle = lc.copy(
                            busySessionKeys = lc.busySessionKeys + sessionKey,
                            pendingRemovals = lc.pendingRemovals + sessionKey,
                            errorsBySession = lc.errorsBySession - sessionKey,
                        ),
                    )
                }
            }
        }
        if (demoRemoved) {
            onSessionRemoved(hubGen, sessionKey)
            return
        }
        val liveOps = ops ?: return
        val job = activeScope.launch {
            val result = runCatching {
                if (delete) liveOps.deleteSession(sessionKey) else liveOps.closeSession(sessionKey)
            }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            var removedSucceeded = false
            var shouldRefresh = false
            synchronized(hubStorageLock) {
                if (!isCurrentHubGen(hubGen)) return@launch
                activeMutationJobs.remove(sessionKey)
                val currentRow = state.value.sessions.firstOrNull { it.key == sessionKey }
                val latestSessionSeq = latestAuthSeqForLocked(sessionKey)
                state.update { current ->
                    val lc = current.agentLifecycle
                    if (result.isSuccess) {
                        removedSucceeded = true
                        shouldRefresh = true
                        onClearPreservedSessionStubLocked(sessionKey)
                        pendingRenameEntries.remove(sessionKey)
                        val alreadyGone = latestSessionSeq > startAuthSeq && expected.matches(currentRow, current.sessions)
                        if (alreadyGone) pendingRemovalEdits.remove(sessionKey)
                        current.copy(
                            agentLifecycle = lc.copy(
                                busySessionKeys = lc.busySessionKeys - sessionKey,
                                pendingRenames = pendingRenameEntries.mapValues { it.value.targetTitle },
                                pendingRemovals = if (alreadyGone) lc.pendingRemovals - sessionKey else lc.pendingRemovals,
                            ).withSessionSuccess(sessionKey),
                        )
                    } else {
                        val uncertain = SpatialAgentLifecycleModel.isUncertainWriteError(err!!)
                        val alreadyConfirmed = uncertain &&
                            latestSessionSeq > startAuthSeq &&
                            expected.matches(currentRow, current.sessions)
                        pendingRemovalEdits.remove(sessionKey)
                        if (alreadyConfirmed) {
                            removedSucceeded = true
                            onClearPreservedSessionStubLocked(sessionKey)
                            pendingRenameEntries.remove(sessionKey)
                            current.copy(
                                agentLifecycle = lc.copy(
                                    busySessionKeys = lc.busySessionKeys - sessionKey,
                                    pendingRenames = pendingRenameEntries.mapValues { it.value.targetTitle },
                                    pendingRemovals = lc.pendingRemovals - sessionKey,
                                ).withSessionSuccess(sessionKey),
                            )
                        } else {
                            if (uncertain) {
                                expectedUncertain[opKey] = expected
                                shouldRefresh = true
                            }
                            current.copy(
                                agentLifecycle = lc.copy(
                                    busySessionKeys = lc.busySessionKeys - sessionKey,
                                    pendingRemovals = lc.pendingRemovals - sessionKey,
                                    uncertainOperations = if (uncertain) lc.uncertainOperations + opKey else lc.uncertainOperations,
                                ).withSessionError(
                                    sessionKey,
                                    SpatialAgentLifecycleModel.formatOperationError(err, current.selectedLanguageTag),
                                ),
                            )
                        }
                    }
                }
            }
            if (removedSucceeded) onSessionRemoved(hubGen, sessionKey)
            if (shouldRefresh) onRequestSnapshotRefresh(hubGen, null)
        }
        registerMutationJob(hubGen, sessionKey, job)
    }

    fun archiveAgentSession(sessionKey: SessionKey) {
        val hubGen: Long
        val session: Session
        val archivesApi: AgentArchives?
        val activeScope: CoroutineScope
        val startAuthSeq: Long
        val opKey = SpatialAgentLifecycleModel.operationKey(SpatialAgentLifecycleModel.OP_ARCHIVE, sessionKey)
        val expected = ExpectedEdit.Archive(sessionKey)
        var demoArchived = false
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            val ui = state.value
            session = ui.sessions.firstOrNull { it.key == sessionKey } ?: return
            val hasPending = ui.pendingInteractions.any { it.sessionKey == sessionKey }
            if (!SpatialAgentLifecycleModel.canArchive(session, isArchivesSupportedLocked(ui.hubFeatures), hasPending)) return
            if (sessionKey in ui.agentLifecycle.busySessionKeys) return
            if (opKey in ui.agentLifecycle.uncertainOperations) {
                state.update {
                    it.copy(
                        agentLifecycle = it.agentLifecycle.withSessionError(
                            sessionKey,
                            SpatialAgentLifecycleModel.UNCERTAIN_ERROR_CODE,
                        ),
                    )
                }
                return
            }
            val effectiveTitle = ui.agentLifecycle.pendingRenames[sessionKey] ?: session.title
            if (isDemoModeLocked()) {
                onClearPreservedSessionStubLocked(sessionKey)
                val archivedCopy = session.copy(
                    title = effectiveTitle,
                    archived = true,
                    archiveChangedAt = Instant.now().toString(),
                )
                state.update { current ->
                    val others = current.agentLifecycle.archivedSessions.filterNot { it.key == sessionKey }
                    current.copy(
                        sessions = current.sessions.filterNot { it.key == sessionKey },
                        agentLifecycle = current.agentLifecycle.copy(
                            archivedSessions = SpatialAgentLifecycleModel.sortArchivedSessions(others + archivedCopy),
                            pendingRenames = current.agentLifecycle.pendingRenames - sessionKey,
                            pendingRemovals = current.agentLifecycle.pendingRemovals + sessionKey,
                        ).withSessionSuccess(sessionKey),
                    )
                }
                demoArchived = true
                archivesApi = null
                activeScope = defaultScope
                startAuthSeq = latestAuthSeqForLocked(sessionKey)
            } else {
                archivesApi = activeArchivesLocked(hubGen) ?: return
                activeScope = activeScopeLocked() ?: defaultScope
                startAuthSeq = latestAuthSeqForLocked(sessionKey)
                pendingRemovalEdits[sessionKey] = expected
                state.update { current ->
                    val lc = current.agentLifecycle
                    current.copy(
                        agentLifecycle = lc.copy(
                            busySessionKeys = lc.busySessionKeys + sessionKey,
                            pendingRemovals = lc.pendingRemovals + sessionKey,
                            errorsBySession = lc.errorsBySession - sessionKey,
                        ),
                    )
                }
            }
        }
        if (demoArchived) {
            onSessionRemoved(hubGen, sessionKey)
            return
        }
        val liveArchives = archivesApi ?: return
        val job = activeScope.launch {
            val result = runCatching { liveArchives.archive(sessionKey) }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            var archivedSucceeded = false
            var refreshBoth = false
            synchronized(hubStorageLock) {
                if (!isCurrentHubGen(hubGen)) return@launch
                activeMutationJobs.remove(sessionKey)
                val currentRow = state.value.sessions.firstOrNull { it.key == sessionKey }
                val latestSessionSeq = latestAuthSeqForLocked(sessionKey)
                state.update { current ->
                    val lc = current.agentLifecycle
                    if (result.isSuccess) {
                        archivedSucceeded = true
                        refreshBoth = true
                        onClearPreservedSessionStubLocked(sessionKey)
                        val archivedCopy = session.copy(
                            title = lc.pendingRenames[sessionKey] ?: session.title,
                            archived = true,
                            archiveChangedAt = Instant.now().toString(),
                        )
                        pendingRenameEntries.remove(sessionKey)
                        val alreadyGone = latestSessionSeq > startAuthSeq && expected.matches(currentRow, current.sessions)
                        if (alreadyGone) pendingRemovalEdits.remove(sessionKey)
                        val others = lc.archivedSessions.filterNot { it.key == sessionKey }
                        current.copy(
                            agentLifecycle = lc.copy(
                                archivedSessions = SpatialAgentLifecycleModel.sortArchivedSessions(others + archivedCopy),
                                busySessionKeys = lc.busySessionKeys - sessionKey,
                                pendingRenames = pendingRenameEntries.mapValues { it.value.targetTitle },
                                pendingRemovals = if (alreadyGone) lc.pendingRemovals - sessionKey else lc.pendingRemovals,
                            ).withSessionSuccess(sessionKey),
                        )
                    } else {
                        val uncertain = SpatialAgentLifecycleModel.isUncertainWriteError(err!!)
                        val alreadyConfirmed = uncertain &&
                            latestSessionSeq > startAuthSeq &&
                            expected.matches(currentRow, current.sessions)
                        pendingRemovalEdits.remove(sessionKey)
                        if (alreadyConfirmed) {
                            archivedSucceeded = true
                            refreshBoth = true
                            onClearPreservedSessionStubLocked(sessionKey)
                            pendingRenameEntries.remove(sessionKey)
                            current.copy(
                                agentLifecycle = lc.copy(
                                    busySessionKeys = lc.busySessionKeys - sessionKey,
                                    pendingRenames = pendingRenameEntries.mapValues { it.value.targetTitle },
                                    pendingRemovals = lc.pendingRemovals - sessionKey,
                                ).withSessionSuccess(sessionKey),
                            )
                        } else {
                            if (uncertain) {
                                expectedUncertain[opKey] = expected
                                refreshBoth = true
                            }
                            current.copy(
                                agentLifecycle = lc.copy(
                                    busySessionKeys = lc.busySessionKeys - sessionKey,
                                    pendingRemovals = lc.pendingRemovals - sessionKey,
                                    uncertainOperations = if (uncertain) lc.uncertainOperations + opKey else lc.uncertainOperations,
                                ).withSessionError(
                                    sessionKey,
                                    SpatialAgentLifecycleModel.formatOperationError(err, current.selectedLanguageTag),
                                ),
                            )
                        }
                    }
                }
            }
            if (archivedSucceeded) onSessionRemoved(hubGen, sessionKey)
            if (refreshBoth) {
                onRequestSnapshotRefresh(hubGen, null)
                refreshArchivedSessions(expectedHubGen = hubGen)
            }
        }
        registerMutationJob(hubGen, sessionKey, job)
    }

    fun restoreArchivedSession(sessionKey: SessionKey) {
        val hubGen: Long
        val archived: Session
        val archivesApi: AgentArchives?
        val activeScope: CoroutineScope
        val startAuthSeq: Long
        val opKey = SpatialAgentLifecycleModel.operationKey(SpatialAgentLifecycleModel.OP_RESTORE, sessionKey)
        val expected = ExpectedEdit.Restore(sessionKey)
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            val ui = state.value
            if (!isArchivesSupportedLocked(ui.hubFeatures)) return
            archived = ui.agentLifecycle.archivedSessions.firstOrNull { it.key == sessionKey } ?: return
            if (sessionKey in ui.agentLifecycle.busySessionKeys) return
            if (opKey in ui.agentLifecycle.uncertainOperations) {
                state.update {
                    it.copy(
                        agentLifecycle = it.agentLifecycle.copy(
                            archivesError = SpatialAgentLifecycleModel.UNCERTAIN_ERROR_CODE,
                        ),
                    )
                }
                return
            }
            if (isDemoModeLocked()) {
                val restoredAt = Instant.now().toString()
                val restored = archived.copy(
                    archived = false,
                    archiveChangedAt = restoredAt,
                    updatedAt = restoredAt,
                )
                val isSyntheticDemo = sessionKey.sessionId.startsWith("demo-archived-") ||
                    sessionKey.sessionId.contains("-fork-")
                val seedItems = if (isSyntheticDemo) {
                    val existing = ui.itemsBySession[sessionKey].orEmpty()
                    existing.ifEmpty {
                        listOf(
                            Item(
                                id = "demo-restored-${archived.sessionId}",
                                seq = 1,
                                ts = restoredAt,
                                role = "assistant",
                                kind = "text",
                                text = archived.lastText?.takeIf(String::isNotBlank) ?: archived.displayTitle,
                            ),
                        )
                    }
                } else {
                    null
                }
                if (seedItems != null) {
                    onRegisterDemoSyntheticSessionLocked(sessionKey, seedItems)
                }
                state.update { current ->
                    val hasActiveRow = current.sessions.any { it.key == sessionKey && !it.archived }
                    val nextSessions = when {
                        hasActiveRow -> current.sessions
                        current.sessions.any { it.key == sessionKey } ->
                            current.sessions.map { if (it.key == sessionKey) restored else it }
                        else -> current.sessions + restored
                    }
                    current.copy(
                        sessions = nextSessions,
                        itemsBySession = if (seedItems != null) {
                            current.itemsBySession + (sessionKey to seedItems)
                        } else {
                            current.itemsBySession
                        },
                        agentLifecycle = current.agentLifecycle.copy(
                            archivedSessions = current.agentLifecycle.archivedSessions.filterNot { it.key == sessionKey },
                            pendingRemovals = current.agentLifecycle.pendingRemovals - sessionKey,
                            archivesError = null,
                        ).withSessionSuccess(sessionKey),
                    )
                }
                return
            }
            archivesApi = activeArchivesLocked(hubGen) ?: return
            activeScope = activeScopeLocked() ?: defaultScope
            startAuthSeq = latestAuthSeqForLocked(sessionKey)
            state.update { current ->
                val lc = current.agentLifecycle
                current.copy(
                    agentLifecycle = lc.copy(
                        busySessionKeys = lc.busySessionKeys + sessionKey,
                        archivesError = null,
                    ),
                )
            }
        }
        val liveArchives = archivesApi ?: return
        val job = activeScope.launch {
            val result = runCatching { liveArchives.restore(sessionKey) }
            val err = result.exceptionOrNull()
            if (err is CancellationException) throw err
            var refreshBoth = false
            synchronized(hubStorageLock) {
                if (!isCurrentHubGen(hubGen)) return@launch
                activeMutationJobs.remove(sessionKey)
                val currentRow = state.value.sessions.firstOrNull { it.key == sessionKey }
                val latestSessionSeq = latestAuthSeqForLocked(sessionKey)
                state.update { current ->
                    val lc = current.agentLifecycle
                    if (result.isSuccess) {
                        refreshBoth = true
                        pendingRemovalEdits.remove(sessionKey)
                        val hasActiveRow = current.sessions.any { it.key == sessionKey && !it.archived }
                        val restored = archived.copy(archived = false, updatedAt = Instant.now().toString())
                        val nextSessions = when {
                            hasActiveRow -> current.sessions
                            current.sessions.any { it.key == sessionKey } ->
                                current.sessions.map { if (it.key == sessionKey) restored else it }
                            else -> current.sessions + restored
                        }
                        current.copy(
                            sessions = nextSessions,
                            agentLifecycle = lc.copy(
                                archivedSessions = lc.archivedSessions.filterNot { it.key == sessionKey },
                                busySessionKeys = lc.busySessionKeys - sessionKey,
                                pendingRemovals = lc.pendingRemovals - sessionKey,
                                archivesError = null,
                            ).withSessionSuccess(sessionKey),
                        )
                    } else {
                        val uncertain = SpatialAgentLifecycleModel.isUncertainWriteError(err!!)
                        val alreadyConfirmed = uncertain &&
                            latestSessionSeq > startAuthSeq &&
                            expected.matches(currentRow, current.sessions)
                        if (alreadyConfirmed) {
                            refreshBoth = true
                            pendingRemovalEdits.remove(sessionKey)
                            current.copy(
                                agentLifecycle = lc.copy(
                                    archivedSessions = lc.archivedSessions.filterNot { it.key == sessionKey },
                                    busySessionKeys = lc.busySessionKeys - sessionKey,
                                    pendingRemovals = lc.pendingRemovals - sessionKey,
                                    archivesError = null,
                                ).withSessionSuccess(sessionKey),
                            )
                        } else {
                            if (uncertain) {
                                expectedUncertain[opKey] = expected
                                refreshBoth = true
                            }
                            current.copy(
                                agentLifecycle = lc.copy(
                                    busySessionKeys = lc.busySessionKeys - sessionKey,
                                    uncertainOperations = if (uncertain) lc.uncertainOperations + opKey else lc.uncertainOperations,
                                    archivesError = SpatialAgentLifecycleModel.formatOperationError(err, current.selectedLanguageTag),
                                ),
                            )
                        }
                    }
                }
            }
            if (refreshBoth) {
                onRequestSnapshotRefresh(hubGen, null)
                refreshArchivedSessions(expectedHubGen = hubGen)
            }
        }
        registerMutationJob(hubGen, sessionKey, job)
    }

    private fun registerMutationJob(hubGen: Long, sessionKey: SessionKey, job: Job) {
        synchronized(hubStorageLock) {
            if (!isCurrentHubGen(hubGen)) {
                job.cancel()
            } else if (job.isActive) {
                activeMutationJobs[sessionKey] = job
            }
        }
    }
}
