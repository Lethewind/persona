package persona.spacepro.state

import java.time.Instant
import java.util.UUID
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.async
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import persona.core.contracts.Item
import persona.core.contracts.Session
import persona.core.contracts.SessionCompaction
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AssistantConfig
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.ConversationGroup
import persona.core.demo.DemoHub
import persona.core.domain.movedConversationGroupTags
import persona.core.domain.renamedConversationGroupTags
import persona.core.hub.HttpAssistantManagement
import persona.core.hub.HubFailure
import persona.core.hub.OkHttpHubConnection

/**
 * Serialized, hub-generation-fenced coordinator for Wave 40 native Assistant Thread & Group Management
 * backed by [AssistantManagement]:
 * - Active & archived assistant threads (`config()`, `archivedConversations()`, rename, pin/unpin,
 *   archive/unarchive, manual context compaction, 2-step permanent delete)
 * - Main conversation lifecycle (`newMainConversation(carrySummary, expect)`, `clearMainConversation(expect)`)
 * - Conditional sidebar conversation groups (`saveConversationGroups`, `setConversationGroup`,
 *   `renameConversationGroup`) with optimistic locking (`expected_conversation_groups`) and auto-refresh on 409/404.
 */
internal class SpatialAssistantThreadsCoordinator(
    private val hubStorageLock: Any,
    private val state: MutableStateFlow<SpatialUiState>,
    private val defaultScope: CoroutineScope,
    private val currentGenLocked: () -> Long,
    private val activeScopeLocked: () -> CoroutineScope?,
    private val activeLiveConnectionLocked: () -> OkHttpHubConnection?,
    private val activeTokenLocked: () -> String?,
    private val activeHubUrlLocked: () -> String?,
    private val activeDemoHubLocked: () -> DemoHub?,
    private val isDemoModeLocked: () -> Boolean = { activeDemoHubLocked() != null },
    private val demoSessionOverrides: MutableMap<SessionKey, Session>,
    private val demoSyntheticItems: MutableMap<SessionKey, MutableList<Item>>,
    private val onRefreshLiveSnapshot: (Long) -> Unit,
    private val ioDispatcher: CoroutineDispatcher = Dispatchers.IO,
    private val demoNewMainTitleProvider: () -> String = { "New main chat" },
    private val idGenerator: () -> String = { UUID.randomUUID().toString() },
) {
    /** Optional test override for deterministic JVM unit tests without live HTTP. */
    @Volatile
    internal var assistantManagementOverride: AssistantManagement? = null

    private var refreshJob: Job? = null
    private var mutationJob: Job? = null
    private var mutationActive: Boolean = false
    private var pendingRefreshAfterMutation: Boolean = false
    private var pendingRefreshIncludeArchived: Boolean = false
    private var refreshSeq: Long = 0L
    private var mutationSeq: Long = 0L
    private var feedbackCounter: Long = 0L

    /** Caller MUST hold `hubStorageLock`. Advances sequence fences before cancelling active jobs. */
    fun clearLocked() {
        refreshSeq += 1L
        mutationSeq += 1L
        mutationActive = false
        pendingRefreshAfterMutation = false
        pendingRefreshIncludeArchived = false
        refreshJob?.cancel()
        refreshJob = null
        mutationJob?.cancel()
        mutationJob = null
    }

    fun dismissFeedback(expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            state.update { cur ->
                cur.copy(
                    assistantThreads = cur.assistantThreads.copy(
                        feedbackKind = null,
                        feedbackErrorKind = null,
                        feedbackDetail = null,
                    ),
                )
            }
        }
    }

    fun refresh(
        includeArchived: Boolean = true,
        expectedHubGen: Long? = null,
    ) {
        synchronized(hubStorageLock) {
            launchRefreshLocked(
                includeArchived = includeArchived,
                expectedHubGen = expectedHubGen,
                preserveErrorFeedback = false,
            )
        }
    }

    private fun launchRefreshLocked(
        includeArchived: Boolean,
        expectedHubGen: Long?,
        preserveErrorFeedback: Boolean,
    ) {
        val hubGen = currentGenLocked()
        if (expectedHubGen != null && hubGen != expectedHubGen) return
        // Mutual exclusion with in-flight mutations: defer refresh until the mutation finishes.
        if (mutationActive) {
            pendingRefreshAfterMutation = true
            pendingRefreshIncludeArchived = pendingRefreshIncludeArchived || includeArchived
            return
        }
        if (assistantManagementOverride == null && isDemoModeLocked()) {
            state.update { cur ->
                cur.copy(
                    assistantThreads = cur.assistantThreads.copy(
                        hubGeneration = hubGen,
                        loaded = true,
                        loading = false,
                        archivedLoading = false,
                        archivedLoaded = true,
                    ),
                )
            }
            return
        }
        val manager = resolveManagerLocked()
        val api = resolveApiLocked(hubGen, manager)
        if (api == null) {
            state.update { cur ->
                cur.copy(
                    assistantThreads = cur.assistantThreads.copy(
                        hubGeneration = hubGen,
                        loading = false,
                        archivedLoading = false,
                    ),
                )
            }
            return
        }
        refreshSeq += 1L
        val seq = refreshSeq
        val capturedMutationSeq = mutationSeq
        refreshJob?.cancel()
        val runScope = activeScopeLocked() ?: defaultScope
        state.update { cur ->
            cur.copy(
                assistantThreads = cur.assistantThreads.copy(
                    hubGeneration = hubGen,
                    loading = true,
                    archivedLoading = includeArchived || cur.assistantThreads.archivedLoading,
                ),
            )
        }
        val job = runScope.launch(ioDispatcher) {
            try {
                val (config, archivedResult) = fetchSnapshot(api, includeArchived)
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || refreshSeq != seq || mutationSeq != capturedMutationSeq) {
                        return@launch
                    }
                    state.update { cur ->
                        var nextThreads = SpatialAssistantThreadsModel.applyConfig(
                            prev = cur.assistantThreads,
                            config = config,
                            manager = manager,
                            hubGen = hubGen,
                        )
                        if (archivedResult != null) {
                            nextThreads = when (archivedResult) {
                                is ArchivedFetchResult.Loaded -> nextThreads.copy(
                                    archivedLoading = false,
                                    archivedLoaded = true,
                                    archivedSupported = true,
                                    archivedSessions = archivedResult.sessions,
                                )
                                ArchivedFetchResult.Unsupported -> nextThreads.copy(
                                    archivedLoading = false,
                                    archivedLoaded = true,
                                    archivedSupported = false,
                                    archivedSessions = emptyList(),
                                )
                                ArchivedFetchResult.Failed -> nextThreads.copy(
                                    archivedLoading = false,
                                )
                            }
                        } else {
                            nextThreads = nextThreads.copy(archivedLoading = false)
                        }
                        cur.copy(
                            mainAssistantSessionId = nextThreads.mainSessionId,
                            assistantThreads = nextThreads,
                        )
                    }
                }
            } catch (ce: CancellationException) {
                clearLoadingIfCurrent(hubGen, seq)
                throw ce
            } catch (error: Throwable) {
                val (errKind, detail) = SpatialAssistantThreadsModel.classifyFailure(error)
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || refreshSeq != seq || mutationSeq != capturedMutationSeq) {
                        return@launch
                    }
                    if (preserveErrorFeedback) {
                        state.update { cur ->
                            cur.copy(
                                assistantThreads = cur.assistantThreads.copy(
                                    loading = false,
                                    archivedLoading = false,
                                ),
                            )
                        }
                    } else {
                        val nonce = ++feedbackCounter
                        state.update { cur ->
                            cur.copy(
                                assistantThreads = cur.assistantThreads.copy(
                                    loading = false,
                                    archivedLoading = false,
                                    feedbackKind = null,
                                    feedbackErrorKind = errKind,
                                    feedbackDetail = detail,
                                    feedbackNonce = nonce,
                                ),
                            )
                        }
                    }
                }
            }
        }
        refreshJob = job
        job.invokeOnCompletion {
            synchronized(hubStorageLock) {
                if (refreshJob === job) refreshJob = null
            }
        }
    }

    private fun drainPendingRefreshLocked(
        hubGen: Long,
        preserveErrorFeedback: Boolean,
    ) {
        if (!pendingRefreshAfterMutation) return
        val includeArchived = pendingRefreshIncludeArchived
        pendingRefreshAfterMutation = false
        pendingRefreshIncludeArchived = false
        if (currentGenLocked() == hubGen && !mutationActive) {
            launchRefreshLocked(
                includeArchived = includeArchived,
                expectedHubGen = hubGen,
                preserveErrorFeedback = preserveErrorFeedback,
            )
        }
    }

    fun renameThread(
        sessionKey: SessionKey,
        newTitle: String,
        expectedHubGen: Long? = null,
    ) {
        val normalized = SpatialAssistantThreadsModel.normalizeThreadTitle(newTitle)
        if (normalized == null) {
            emitValidationError(expectedHubGen, SpatialAssistantThreadsErrorKind.InvalidName)
            return
        }
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                val target = findThread(st, sessionKey)
                if (target == null) SpatialAssistantThreadsErrorKind.Gone else null
            },
        ) { ctx ->
            if (ctx.demoMode) {
                mutateDemoStateLocked(ctx) { cur ->
                    val updatedSessions = cur.sessions.map { s ->
                        if (s.key == sessionKey) {
                            s.copy(title = normalized).also { demoSessionOverrides[sessionKey] = it }
                        } else {
                            s
                        }
                    }
                    val updatedArchived = cur.assistantThreads.archivedSessions.map { s ->
                        if (s.key == sessionKey) {
                            s.copy(title = normalized).also { demoSessionOverrides[sessionKey] = it }
                        } else {
                            s
                        }
                    }
                    cur.copy(
                        sessions = updatedSessions,
                        assistantThreads = cur.assistantThreads.copy(archivedSessions = updatedArchived),
                    )
                }
                finishSuccess(ctx, SpatialAssistantThreadsNoticeKind.Renamed)
                return@launchMutation
            }
            val api = ctx.api ?: run {
                finishError(ctx, SpatialAssistantThreadsErrorKind.Unsupported, null)
                return@launchMutation
            }
            api.renameConversation(sessionKey, normalized)
            finishSuccessAfterSync(ctx, api, SpatialAssistantThreadsNoticeKind.Renamed, refreshArchived = false)
        }
    }

    fun togglePinThread(
        sessionKey: SessionKey,
        expectedHubGen: Long? = null,
    ) {
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                val target = findActiveAssistantThread(st, sessionKey)
                    ?: return@launchMutation SpatialAssistantThreadsErrorKind.Gone
                if (!SpatialAssistantThreadsModel.canPinThread(target, st.assistantThreads, st.mainAssistantSessionId)) {
                    if (!st.assistantThreads.pinsSupported) {
                        SpatialAssistantThreadsErrorKind.Unsupported
                    } else {
                        SpatialAssistantThreadsErrorKind.Refused
                    }
                } else {
                    null
                }
            },
        ) { ctx ->
            val currentlyPinned = ctx.threadsState.pinnedIds.contains(sessionKey.sessionId)
            val targetNotice = if (currentlyPinned) {
                SpatialAssistantThreadsNoticeKind.Unpinned
            } else {
                SpatialAssistantThreadsNoticeKind.Pinned
            }
            if (ctx.demoMode) {
                mutateDemoStateLocked(ctx) { cur ->
                    val nextPins = if (currentlyPinned) {
                        cur.assistantThreads.pinnedIds.filterNot { it == sessionKey.sessionId }
                    } else {
                        listOf(sessionKey.sessionId) + cur.assistantThreads.pinnedIds.filterNot { it == sessionKey.sessionId }
                    }
                    cur.copy(assistantThreads = cur.assistantThreads.copy(pinnedIds = nextPins))
                }
                finishSuccess(ctx, targetNotice)
                return@launchMutation
            }
            val api = ctx.api ?: run {
                finishError(ctx, SpatialAssistantThreadsErrorKind.Unsupported, null)
                return@launchMutation
            }
            val receipt = if (currentlyPinned) {
                api.unpinConversation(sessionKey)
            } else {
                api.pinConversation(sessionKey)
            }
            val finalNotice = if (receipt.pinned) {
                SpatialAssistantThreadsNoticeKind.Pinned
            } else {
                SpatialAssistantThreadsNoticeKind.Unpinned
            }
            finishSuccessAfterSync(ctx, api, finalNotice, refreshArchived = false)
        }
    }

    fun archiveThread(
        sessionKey: SessionKey,
        expectedHubGen: Long? = null,
    ) {
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                val target = findActiveAssistantThread(st, sessionKey)
                    ?: return@launchMutation SpatialAssistantThreadsErrorKind.Gone
                if (!SpatialAssistantThreadsModel.canArchiveThread(target, st.assistantThreads, st.mainAssistantSessionId)) {
                    SpatialAssistantThreadsErrorKind.Refused
                } else {
                    null
                }
            },
        ) { ctx ->
            if (ctx.demoMode) {
                mutateDemoStateLocked(ctx) { cur ->
                    val target = cur.sessions.firstOrNull { it.key == sessionKey } ?: return@mutateDemoStateLocked cur
                    val archivedRow = target.copy(
                        archived = true,
                        archiveChangedAt = Instant.now().toString(),
                    )
                    demoSessionOverrides[sessionKey] = archivedRow
                    val remaining = cur.sessions.filterNot { it.key == sessionKey }
                    val nextArchived = listOf(archivedRow) + cur.assistantThreads.archivedSessions.filterNot { it.key == sessionKey }
                    val nextPins = cur.assistantThreads.pinnedIds.filterNot { it == sessionKey.sessionId }
                    val nextSelected = if (cur.selectedAssistantSessionKey == sessionKey) {
                        val mainId = SpatialAssistantThreadsModel.effectiveMainId(cur.assistantThreads, cur.mainAssistantSessionId)
                        remaining.firstOrNull { it.assistant && it.sessionId == mainId }?.key
                            ?: remaining.firstOrNull { it.assistant }?.key
                    } else {
                        cur.selectedAssistantSessionKey
                    }
                    cur.copy(
                        sessions = remaining,
                        selectedAssistantSessionKey = nextSelected,
                        assistantThreads = cur.assistantThreads.copy(
                            pinnedIds = nextPins,
                            archivedSessions = nextArchived,
                        ),
                    )
                }
                finishSuccess(ctx, SpatialAssistantThreadsNoticeKind.Archived)
                return@launchMutation
            }
            val api = ctx.api ?: run {
                finishError(ctx, SpatialAssistantThreadsErrorKind.Unsupported, null)
                return@launchMutation
            }
            api.archiveConversation(sessionKey)
            finishSuccessAfterSync(ctx, api, SpatialAssistantThreadsNoticeKind.Archived, refreshArchived = true)
        }
    }

    fun unarchiveThread(
        sessionKey: SessionKey,
        expectedHubGen: Long? = null,
    ) {
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                if (st.assistantThreads.archivedSessions.none { it.key == sessionKey }) {
                    SpatialAssistantThreadsErrorKind.Gone
                } else {
                    null
                }
            },
        ) { ctx ->
            if (ctx.demoMode) {
                mutateDemoStateLocked(ctx) { cur ->
                    val archived = cur.assistantThreads.archivedSessions.firstOrNull { it.key == sessionKey }
                        ?: return@mutateDemoStateLocked cur
                    val restored = archived.copy(
                        archived = false,
                        deleted = false,
                        updatedAt = Instant.now().toString(),
                    )
                    demoSessionOverrides[sessionKey] = restored
                    val nextSessions = listOf(restored) + cur.sessions.filterNot { it.key == sessionKey }
                    val nextArchived = cur.assistantThreads.archivedSessions.filterNot { it.key == sessionKey }
                    cur.copy(
                        sessions = nextSessions,
                        assistantThreads = cur.assistantThreads.copy(archivedSessions = nextArchived),
                    )
                }
                finishSuccess(ctx, SpatialAssistantThreadsNoticeKind.Unarchived)
                return@launchMutation
            }
            val api = ctx.api ?: run {
                finishError(ctx, SpatialAssistantThreadsErrorKind.Unsupported, null)
                return@launchMutation
            }
            api.unarchiveConversation(sessionKey)
            finishSuccessAfterSync(ctx, api, SpatialAssistantThreadsNoticeKind.Unarchived, refreshArchived = true)
        }
    }

    fun compactThread(
        sessionKey: SessionKey,
        expectedHubGen: Long? = null,
    ) {
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                val target = findActiveAssistantThread(st, sessionKey)
                    ?: return@launchMutation SpatialAssistantThreadsErrorKind.Gone
                if (!SpatialAssistantThreadsModel.canCompactThread(target)) {
                    if (target.compaction?.running == true) {
                        SpatialAssistantThreadsErrorKind.Compacting
                    } else {
                        SpatialAssistantThreadsErrorKind.Busy
                    }
                } else {
                    null
                }
            },
        ) { ctx ->
            if (ctx.demoMode) {
                mutateDemoStateLocked(ctx) { cur ->
                    val nowIso = Instant.now().toString()
                    val nextSessions = cur.sessions.map { s ->
                        if (s.key == sessionKey) {
                            s.copy(
                                compaction = SessionCompaction(
                                    state = "done",
                                    startedAt = nowIso,
                                    finishedAt = nowIso,
                                ),
                            ).also { demoSessionOverrides[sessionKey] = it }
                        } else {
                            s
                        }
                    }
                    cur.copy(sessions = nextSessions)
                }
                finishSuccess(ctx, SpatialAssistantThreadsNoticeKind.Compacting)
                return@launchMutation
            }
            val api = ctx.api ?: run {
                finishError(ctx, SpatialAssistantThreadsErrorKind.Unsupported, null)
                return@launchMutation
            }
            api.compactConversation(sessionKey)
            finishSuccessAfterSync(ctx, api, SpatialAssistantThreadsNoticeKind.Compacting, refreshArchived = false)
        }
    }

    fun deleteThread(
        sessionKey: SessionKey,
        expectedHubGen: Long? = null,
    ) {
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                val target = findThread(st, sessionKey)
                    ?: return@launchMutation SpatialAssistantThreadsErrorKind.Gone
                if (!SpatialAssistantThreadsModel.canDeleteThread(target, st.assistantThreads, st.mainAssistantSessionId)) {
                    SpatialAssistantThreadsErrorKind.Refused
                } else {
                    null
                }
            },
        ) { ctx ->
            if (ctx.demoMode) {
                mutateDemoStateLocked(ctx) { cur ->
                    val existing = findThread(cur, sessionKey) ?: return@mutateDemoStateLocked cur
                    demoSessionOverrides[sessionKey] = existing.copy(deleted = true)
                    demoSyntheticItems.remove(sessionKey)
                    val remaining = cur.sessions.filterNot { it.key == sessionKey }
                    val nextArchived = cur.assistantThreads.archivedSessions.filterNot { it.key == sessionKey }
                    val nextPins = cur.assistantThreads.pinnedIds.filterNot { it == sessionKey.sessionId }
                    val nextSelected = if (cur.selectedAssistantSessionKey == sessionKey) {
                        val mainId = SpatialAssistantThreadsModel.effectiveMainId(cur.assistantThreads, cur.mainAssistantSessionId)
                        remaining.firstOrNull { it.assistant && it.sessionId == mainId }?.key
                            ?: remaining.firstOrNull { it.assistant }?.key
                    } else {
                        cur.selectedAssistantSessionKey
                    }
                    cur.copy(
                        sessions = remaining,
                        selectedAssistantSessionKey = nextSelected,
                        assistantThreads = cur.assistantThreads.copy(
                            pinnedIds = nextPins,
                            archivedSessions = nextArchived,
                        ),
                    )
                }
                finishSuccess(ctx, SpatialAssistantThreadsNoticeKind.Deleted)
                return@launchMutation
            }
            val api = ctx.api ?: run {
                finishError(ctx, SpatialAssistantThreadsErrorKind.Unsupported, null)
                return@launchMutation
            }
            api.deleteConversation(sessionKey)
            finishSuccessAfterSync(ctx, api, SpatialAssistantThreadsNoticeKind.Deleted, refreshArchived = true)
        }
    }

    fun startNewMainThread(
        carrySummary: Boolean,
        expectedHubGen: Long? = null,
    ) {
        launchMutation(expectedHubGen = expectedHubGen) { ctx ->
            val expectMain = SpatialAssistantThreadsModel.effectiveMainId(ctx.threadsState, ctx.fallbackMainId)
            if (ctx.demoMode) {
                val created = rotateDemoMainLocked(ctx, carrySummary = carrySummary)
                if (created != null) {
                    finishSuccess(ctx, SpatialAssistantThreadsNoticeKind.StartedNewMain)
                } else {
                    finishError(ctx, SpatialAssistantThreadsErrorKind.Failed, null)
                }
                return@launchMutation
            }
            val api = ctx.api ?: run {
                finishError(ctx, SpatialAssistantThreadsErrorKind.Unsupported, null)
                return@launchMutation
            }
            api.newMainConversation(carrySummary = carrySummary, expect = expectMain)
            finishSuccessAfterSync(ctx, api, SpatialAssistantThreadsNoticeKind.StartedNewMain, refreshArchived = true)
        }
    }

    fun clearMainThread(expectedHubGen: Long? = null) {
        launchMutation(expectedHubGen = expectedHubGen) { ctx ->
            val expectMain = SpatialAssistantThreadsModel.effectiveMainId(ctx.threadsState, ctx.fallbackMainId)
            if (ctx.demoMode) {
                val created = rotateDemoMainLocked(ctx, carrySummary = false)
                if (created != null) {
                    finishSuccess(ctx, SpatialAssistantThreadsNoticeKind.ClearedMain)
                } else {
                    finishError(ctx, SpatialAssistantThreadsErrorKind.Failed, null)
                }
                return@launchMutation
            }
            val api = ctx.api ?: run {
                finishError(ctx, SpatialAssistantThreadsErrorKind.Unsupported, null)
                return@launchMutation
            }
            api.clearMainConversation(expect = expectMain)
            finishSuccessAfterSync(ctx, api, SpatialAssistantThreadsNoticeKind.ClearedMain, refreshArchived = true)
        }
    }

    fun setThreadGroup(
        sessionKey: SessionKey,
        groupTag: String,
        expectedHubGen: Long? = null,
    ) {
        val targetTag = groupTag.trim()
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                if (!st.assistantThreads.groupsSupported) {
                    return@launchMutation SpatialAssistantThreadsErrorKind.Unsupported
                }
                val target = findActiveAssistantThread(st, sessionKey)
                    ?: return@launchMutation SpatialAssistantThreadsErrorKind.Gone
                if (movedConversationGroupTags(target.tags, st.assistantThreads.expectedGroups, targetTag) == null) {
                    SpatialAssistantThreadsErrorKind.TagsLimitReached
                } else {
                    null
                }
            },
        ) { ctx ->
            if (ctx.demoMode) {
                mutateDemoStateLocked(ctx) { cur ->
                    val nextSessions = cur.sessions.map { s ->
                        if (s.key == sessionKey) {
                            val nextTags = movedConversationGroupTags(s.tags, cur.assistantThreads.expectedGroups, targetTag) ?: s.tags
                            s.copy(tags = nextTags).also { demoSessionOverrides[sessionKey] = it }
                        } else {
                            s
                        }
                    }
                    cur.copy(sessions = nextSessions)
                }
                finishSuccess(ctx, SpatialAssistantThreadsNoticeKind.GroupUpdated)
                return@launchMutation
            }
            val api = ctx.api ?: run {
                finishError(ctx, SpatialAssistantThreadsErrorKind.Unsupported, null)
                return@launchMutation
            }
            val answer = api.setConversationGroup(
                session = sessionKey,
                group = targetTag,
                color = null,
                expected = if (ctx.threadsState.groupsEditable) ctx.threadsState.expectedGroups else null,
            )
            if (!answer.ok) {
                finishErrorAndRefresh(ctx, SpatialAssistantThreadsErrorKind.Unconfirmed, null)
                return@launchMutation
            }
            finishSuccessAfterSync(ctx, api, SpatialAssistantThreadsNoticeKind.GroupUpdated, refreshArchived = false)
        }
    }

    fun createGroup(
        name: String,
        color: String? = null,
        expectedHubGen: Long? = null,
    ) {
        val trimmed = name.trim()
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                if (!st.assistantThreads.groupsEditable) {
                    SpatialAssistantThreadsErrorKind.Unsupported
                } else {
                    SpatialAssistantThreadsModel.validateNewGroupName(trimmed, st.assistantThreads.expectedGroups)
                }
            },
        ) { ctx ->
            val baseGroups = ctx.threadsState.expectedGroups
            val normalizedColor = SpatialAssistantThreadsModel.normalizeGroupColor(color, baseGroups)
            val nextGroups = baseGroups + ConversationGroup(tag = trimmed, color = normalizedColor)
            if (ctx.demoMode) {
                mutateDemoStateLocked(ctx) { cur ->
                    cur.copy(
                        assistantThreads = cur.assistantThreads.copy(
                            groups = nextGroups,
                            expectedGroups = nextGroups,
                            groupsCustomized = true,
                        ),
                    )
                }
                finishSuccess(ctx, SpatialAssistantThreadsNoticeKind.GroupCreated)
                return@launchMutation
            }
            val api = ctx.api ?: run {
                finishError(ctx, SpatialAssistantThreadsErrorKind.Unsupported, null)
                return@launchMutation
            }
            val answer = api.saveConversationGroups(groups = nextGroups, expected = baseGroups)
            if (!answer.ok) {
                finishErrorAndRefresh(ctx, SpatialAssistantThreadsErrorKind.Unconfirmed, null)
                return@launchMutation
            }
            finishSuccessAfterSync(ctx, api, SpatialAssistantThreadsNoticeKind.GroupCreated, refreshArchived = false)
        }
    }

    fun renameGroup(
        fromTag: String,
        toName: String,
        expectedHubGen: Long? = null,
    ) {
        val trimmedTo = toName.trim()
        if (fromTag.isBlank() || fromTag == trimmedTo) return
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                val baseGroups = st.assistantThreads.expectedGroups
                if (!st.assistantThreads.groupsEditable) {
                    SpatialAssistantThreadsErrorKind.Unsupported
                } else if (baseGroups.none { it.tag == fromTag }) {
                    SpatialAssistantThreadsErrorKind.NotFound
                } else {
                    SpatialAssistantThreadsModel.validateRenameGroupName(trimmedTo, fromTag, baseGroups)
                }
            },
        ) { ctx ->
            if (ctx.demoMode) {
                mutateDemoStateLocked(ctx) { cur ->
                    val nextGroups = cur.assistantThreads.expectedGroups.map { g ->
                        if (g.tag == fromTag) g.copy(tag = trimmedTo) else g
                    }
                    val nextSessions = cur.sessions.map { s ->
                        val renamed = renamedConversationGroupTags(s.tags, fromTag, trimmedTo)
                        if (renamed != null) {
                            s.copy(tags = renamed).also { demoSessionOverrides[s.key] = it }
                        } else {
                            s
                        }
                    }
                    val nextArchived = cur.assistantThreads.archivedSessions.map { s ->
                        val renamed = renamedConversationGroupTags(s.tags, fromTag, trimmedTo)
                        if (renamed != null) s.copy(tags = renamed) else s
                    }
                    cur.copy(
                        sessions = nextSessions,
                        assistantThreads = cur.assistantThreads.copy(
                            groups = nextGroups,
                            expectedGroups = nextGroups,
                            groupsCustomized = true,
                            archivedSessions = nextArchived,
                        ),
                    )
                }
                finishSuccess(ctx, SpatialAssistantThreadsNoticeKind.GroupRenamed)
                return@launchMutation
            }
            val api = ctx.api ?: run {
                finishError(ctx, SpatialAssistantThreadsErrorKind.Unsupported, null)
                return@launchMutation
            }
            val answer = api.renameConversationGroup(
                from = fromTag,
                to = trimmedTo,
                expected = ctx.threadsState.expectedGroups,
            )
            if (!answer.ok) {
                finishErrorAndRefresh(ctx, SpatialAssistantThreadsErrorKind.Unconfirmed, null)
                return@launchMutation
            }
            finishSuccessAfterSync(ctx, api, SpatialAssistantThreadsNoticeKind.GroupRenamed, refreshArchived = false)
        }
    }

    fun reorderGroup(
        tag: String,
        delta: Int,
        expectedHubGen: Long? = null,
    ) {
        if (delta == 0) return
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                if (!st.assistantThreads.groupsEditable) {
                    return@launchMutation SpatialAssistantThreadsErrorKind.Unsupported
                }
                val baseGroups = st.assistantThreads.expectedGroups
                val reordered = SpatialAssistantThreadsModel.moveGroupByOffset(baseGroups, tag, delta)
                if (reordered == baseGroups) {
                    SpatialAssistantThreadsErrorKind.NotFound
                } else {
                    null
                }
            },
        ) { ctx ->
            val baseGroups = ctx.threadsState.expectedGroups
            val nextGroups = SpatialAssistantThreadsModel.moveGroupByOffset(baseGroups, tag, delta)
            if (ctx.demoMode) {
                mutateDemoStateLocked(ctx) { cur ->
                    cur.copy(
                        assistantThreads = cur.assistantThreads.copy(
                            groups = nextGroups,
                            expectedGroups = nextGroups,
                            groupsCustomized = true,
                        ),
                    )
                }
                finishSuccess(ctx, SpatialAssistantThreadsNoticeKind.GroupReordered)
                return@launchMutation
            }
            val api = ctx.api ?: run {
                finishError(ctx, SpatialAssistantThreadsErrorKind.Unsupported, null)
                return@launchMutation
            }
            val answer = api.saveConversationGroups(groups = nextGroups, expected = baseGroups)
            if (!answer.ok) {
                finishErrorAndRefresh(ctx, SpatialAssistantThreadsErrorKind.Unconfirmed, null)
                return@launchMutation
            }
            finishSuccessAfterSync(ctx, api, SpatialAssistantThreadsNoticeKind.GroupReordered, refreshArchived = false)
        }
    }

    fun recolorGroup(
        tag: String,
        color: String,
        expectedHubGen: Long? = null,
    ) {
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                val existing = st.assistantThreads.expectedGroups.firstOrNull { it.tag == tag }
                when {
                    !st.assistantThreads.groupsEditable -> SpatialAssistantThreadsErrorKind.Unsupported
                    existing == null -> SpatialAssistantThreadsErrorKind.NotFound
                    else -> null
                }
            },
        ) { ctx ->
            val baseGroups = ctx.threadsState.expectedGroups
            val normalizedColor = SpatialAssistantThreadsModel.normalizeGroupColor(color, baseGroups)
            val current = baseGroups.firstOrNull { it.tag == tag }
            if (current != null && current.color == normalizedColor) {
                clearBusyIfCurrent(ctx)
                return@launchMutation
            }
            val nextGroups = baseGroups.map { g ->
                if (g.tag == tag) g.copy(color = normalizedColor) else g
            }
            if (ctx.demoMode) {
                mutateDemoStateLocked(ctx) { cur ->
                    cur.copy(
                        assistantThreads = cur.assistantThreads.copy(
                            groups = nextGroups,
                            expectedGroups = nextGroups,
                            groupsCustomized = true,
                        ),
                    )
                }
                finishSuccess(ctx, SpatialAssistantThreadsNoticeKind.GroupRecolored)
                return@launchMutation
            }
            val api = ctx.api ?: run {
                finishError(ctx, SpatialAssistantThreadsErrorKind.Unsupported, null)
                return@launchMutation
            }
            val answer = api.saveConversationGroups(groups = nextGroups, expected = baseGroups)
            if (!answer.ok) {
                finishErrorAndRefresh(ctx, SpatialAssistantThreadsErrorKind.Unconfirmed, null)
                return@launchMutation
            }
            finishSuccessAfterSync(ctx, api, SpatialAssistantThreadsNoticeKind.GroupRecolored, refreshArchived = false)
        }
    }

    fun deleteGroup(
        tag: String,
        expectedHubGen: Long? = null,
    ) {
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                if (!st.assistantThreads.groupsEditable) {
                    SpatialAssistantThreadsErrorKind.Unsupported
                } else if (st.assistantThreads.expectedGroups.none { it.tag == tag }) {
                    SpatialAssistantThreadsErrorKind.NotFound
                } else {
                    null
                }
            },
        ) { ctx ->
            val baseGroups = ctx.threadsState.expectedGroups
            val nextGroups = baseGroups.filterNot { it.tag == tag }
            if (ctx.demoMode) {
                mutateDemoStateLocked(ctx) { cur ->
                    cur.copy(
                        assistantThreads = cur.assistantThreads.copy(
                            groups = nextGroups,
                            expectedGroups = nextGroups,
                            groupsCustomized = true,
                        ),
                    )
                }
                finishSuccess(ctx, SpatialAssistantThreadsNoticeKind.GroupDeleted)
                return@launchMutation
            }
            val api = ctx.api ?: run {
                finishError(ctx, SpatialAssistantThreadsErrorKind.Unsupported, null)
                return@launchMutation
            }
            val answer = api.saveConversationGroups(groups = nextGroups, expected = baseGroups)
            if (!answer.ok) {
                finishErrorAndRefresh(ctx, SpatialAssistantThreadsErrorKind.Unconfirmed, null)
                return@launchMutation
            }
            finishSuccessAfterSync(ctx, api, SpatialAssistantThreadsNoticeKind.GroupDeleted, refreshArchived = false)
        }
    }

    private sealed interface ArchivedFetchResult {
        data class Loaded(val sessions: List<Session>) : ArchivedFetchResult
        data object Unsupported : ArchivedFetchResult
        data object Failed : ArchivedFetchResult
    }

    private data class MutationContext(
        val hubGen: Long,
        val seq: Long,
        val manager: String?,
        val fallbackMainId: String?,
        val threadsState: SpatialAssistantThreadsState,
        val demoMode: Boolean,
        val api: AssistantManagement?,
    )

    private suspend fun fetchSnapshot(
        api: AssistantManagement,
        includeArchived: Boolean,
    ): Pair<AssistantConfig, ArchivedFetchResult?> = coroutineScope {
        val configDeferred = async { api.config() }
        val archivedDeferred = if (includeArchived) {
            async {
                try {
                    ArchivedFetchResult.Loaded(api.archivedConversations())
                } catch (ce: CancellationException) {
                    throw ce
                } catch (failure: HubFailure) {
                    if (failure.status == 404 || failure.status == 405 || failure.status == 501) {
                        ArchivedFetchResult.Unsupported
                    } else {
                        ArchivedFetchResult.Failed
                    }
                } catch (_: UnsupportedOperationException) {
                    ArchivedFetchResult.Unsupported
                } catch (_: Throwable) {
                    ArchivedFetchResult.Failed
                }
            }
        } else {
            null
        }
        configDeferred.await() to archivedDeferred?.await()
    }

    private fun resolveManagerLocked(): String? {
        val active = state.value.activeAssistantSession
        return if (active != null) {
            SpatialAssistantThreadsModel.normalizeManager(active.manager)
        } else {
            state.value.assistantThreads.loadedManager
        }
    }

    private fun resolveApiLocked(hubGen: Long, manager: String?): AssistantManagement? {
        assistantManagementOverride?.let { return it.forManager(manager) }
        val connection = activeLiveConnectionLocked() ?: return null
        val token = activeTokenLocked()?.takeIf(String::isNotBlank) ?: return null
        val baseUrl = connection.route.value?.endpoint?.url ?: activeHubUrlLocked() ?: return null
        return HttpAssistantManagement(
            baseUrl = baseUrl,
            token = token,
            client = connection.http.client,
            isCurrent = {
                synchronized(hubStorageLock) {
                    currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection
                }
            },
        ).forManager(manager)
    }

    private fun findActiveAssistantThread(st: SpatialUiState, sessionKey: SessionKey): Session? =
        st.sessions.firstOrNull { it.key == sessionKey && it.assistant && !it.archived && !it.deleted && it.space.isNullOrBlank() }

    private fun findThread(st: SpatialUiState, sessionKey: SessionKey): Session? =
        findActiveAssistantThread(st, sessionKey)
            ?: st.assistantThreads.archivedSessions.firstOrNull { it.key == sessionKey && it.assistant && !it.deleted && it.space.isNullOrBlank() }

    private fun emitValidationError(
        expectedHubGen: Long?,
        kind: SpatialAssistantThreadsErrorKind,
    ) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            val nonce = ++feedbackCounter
            state.update { cur ->
                cur.copy(
                    assistantThreads = cur.assistantThreads.copy(
                        feedbackKind = null,
                        feedbackErrorKind = kind,
                        feedbackDetail = null,
                        feedbackNonce = nonce,
                    ),
                )
            }
        }
    }

    private fun launchMutation(
        expectedHubGen: Long?,
        precondition: ((SpatialUiState) -> SpatialAssistantThreadsErrorKind?)? = null,
        block: suspend (MutationContext) -> Unit,
    ) {
        synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (mutationActive) return
            val curState = state.value
            val preError = precondition?.invoke(curState)
            if (preError != null) {
                val nonce = ++feedbackCounter
                state.update { cur ->
                    cur.copy(
                        assistantThreads = cur.assistantThreads.copy(
                            feedbackKind = null,
                            feedbackErrorKind = preError,
                            feedbackDetail = null,
                            feedbackNonce = nonce,
                        ),
                    )
                }
                return
            }
            // Cancel and fence any in-flight refresh so a pre-mutation snapshot cannot overwrite post-write state.
            mutationSeq += 1L
            refreshSeq += 1L
            refreshJob?.cancel()
            refreshJob = null
            mutationActive = true
            val seq = mutationSeq
            val manager = resolveManagerLocked()
            val demoMode = assistantManagementOverride == null && isDemoModeLocked()
            val api = if (demoMode) null else resolveApiLocked(hubGen, manager)
            val ctx = MutationContext(
                hubGen = hubGen,
                seq = seq,
                manager = manager,
                fallbackMainId = curState.mainAssistantSessionId,
                threadsState = curState.assistantThreads,
                demoMode = demoMode,
                api = api,
            )
            val runScope = activeScopeLocked() ?: defaultScope
            state.update { cur ->
                cur.copy(
                    assistantThreads = cur.assistantThreads.copy(
                        hubGeneration = hubGen,
                        loading = false,
                        archivedLoading = false,
                        busy = true,
                        feedbackKind = null,
                        feedbackErrorKind = null,
                        feedbackDetail = null,
                    ),
                )
            }
            val job = runScope.launch(ioDispatcher) {
                try {
                    block(ctx)
                } catch (ce: CancellationException) {
                    clearBusyIfCurrent(ctx)
                    throw ce
                } catch (error: Throwable) {
                    val (errKind, detail) = SpatialAssistantThreadsModel.classifyFailure(error)
                    finishErrorAndRefresh(ctx, errKind, detail)
                }
            }
            mutationJob = job
            job.invokeOnCompletion {
                synchronized(hubStorageLock) {
                    if (mutationJob === job) {
                        mutationJob = null
                        mutationActive = false
                        drainPendingRefreshLocked(hubGen = hubGen, preserveErrorFeedback = false)
                    }
                }
            }
        }
    }

    private fun finishErrorAndRefresh(
        ctx: MutationContext,
        errKind: SpatialAssistantThreadsErrorKind,
        detail: String?,
    ) {
        val triggerLiveRefresh: Boolean
        synchronized(hubStorageLock) {
            if (currentGenLocked() != ctx.hubGen || mutationSeq != ctx.seq) return
            mutationActive = false
            val nonce = ++feedbackCounter
            state.update { cur ->
                cur.copy(
                    assistantThreads = cur.assistantThreads.copy(
                        busy = false,
                        feedbackKind = null,
                        feedbackErrorKind = errKind,
                        feedbackDetail = detail,
                        feedbackNonce = nonce,
                    ),
                )
            }
            triggerLiveRefresh = errKind in AUTO_REFRESH_ON_ERROR_KINDS && !ctx.demoMode
            if (triggerLiveRefresh) {
                pendingRefreshAfterMutation = false
                pendingRefreshIncludeArchived = false
                launchRefreshLocked(
                    includeArchived = true,
                    expectedHubGen = ctx.hubGen,
                    preserveErrorFeedback = true,
                )
            } else {
                drainPendingRefreshLocked(hubGen = ctx.hubGen, preserveErrorFeedback = true)
            }
        }
        if (triggerLiveRefresh) {
            onRefreshLiveSnapshot(ctx.hubGen)
        }
    }

    private suspend fun finishSuccessAfterSync(
        ctx: MutationContext,
        api: AssistantManagement,
        notice: SpatialAssistantThreadsNoticeKind,
        refreshArchived: Boolean,
    ) {
        val synced = runCatching { fetchSnapshot(api, includeArchived = refreshArchived) }
            .onFailure { if (it is CancellationException) throw it }
            .getOrNull()
        if (synced == null) {
            finishErrorAndRefresh(ctx, SpatialAssistantThreadsErrorKind.Unconfirmed, null)
            return
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() != ctx.hubGen || mutationSeq != ctx.seq) return
            mutationActive = false
            val nonce = ++feedbackCounter
            state.update { cur ->
                var nextThreads = SpatialAssistantThreadsModel.applyConfig(
                    prev = cur.assistantThreads,
                    config = synced.first,
                    manager = ctx.manager,
                    hubGen = ctx.hubGen,
                )
                nextThreads = when (val arch = synced.second) {
                    is ArchivedFetchResult.Loaded -> nextThreads.copy(
                        archivedLoading = false,
                        archivedLoaded = true,
                        archivedSupported = true,
                        archivedSessions = arch.sessions,
                    )
                    ArchivedFetchResult.Unsupported -> nextThreads.copy(
                        archivedLoading = false,
                        archivedLoaded = true,
                        archivedSupported = false,
                        archivedSessions = emptyList(),
                    )
                    ArchivedFetchResult.Failed, null -> nextThreads.copy(
                        archivedLoading = false,
                    )
                }
                nextThreads = nextThreads.copy(
                    busy = false,
                    feedbackKind = notice,
                    feedbackErrorKind = null,
                    feedbackDetail = null,
                    feedbackNonce = nonce,
                )
                cur.copy(
                    mainAssistantSessionId = nextThreads.mainSessionId,
                    assistantThreads = nextThreads,
                )
            }
            drainPendingRefreshLocked(hubGen = ctx.hubGen, preserveErrorFeedback = false)
        }
        onRefreshLiveSnapshot(ctx.hubGen)
    }

    private fun finishSuccess(
        ctx: MutationContext,
        notice: SpatialAssistantThreadsNoticeKind,
    ) {
        synchronized(hubStorageLock) {
            if (currentGenLocked() != ctx.hubGen || mutationSeq != ctx.seq) return
            mutationActive = false
            val nonce = ++feedbackCounter
            state.update { cur ->
                cur.copy(
                    assistantThreads = cur.assistantThreads.copy(
                        busy = false,
                        feedbackKind = notice,
                        feedbackErrorKind = null,
                        feedbackDetail = null,
                        feedbackNonce = nonce,
                    ),
                )
            }
            drainPendingRefreshLocked(hubGen = ctx.hubGen, preserveErrorFeedback = false)
        }
    }

    private fun finishError(
        ctx: MutationContext,
        errKind: SpatialAssistantThreadsErrorKind,
        detail: String?,
    ) {
        synchronized(hubStorageLock) {
            if (currentGenLocked() != ctx.hubGen || mutationSeq != ctx.seq) return
            mutationActive = false
            val nonce = ++feedbackCounter
            state.update { cur ->
                cur.copy(
                    assistantThreads = cur.assistantThreads.copy(
                        busy = false,
                        feedbackKind = null,
                        feedbackErrorKind = errKind,
                        feedbackDetail = detail,
                        feedbackNonce = nonce,
                    ),
                )
            }
            drainPendingRefreshLocked(hubGen = ctx.hubGen, preserveErrorFeedback = true)
        }
    }

    private fun clearBusyIfCurrent(ctx: MutationContext) {
        synchronized(hubStorageLock) {
            if (currentGenLocked() != ctx.hubGen || mutationSeq != ctx.seq) return
            mutationActive = false
            state.update { cur ->
                cur.copy(assistantThreads = cur.assistantThreads.copy(busy = false))
            }
            drainPendingRefreshLocked(hubGen = ctx.hubGen, preserveErrorFeedback = false)
        }
    }

    private fun clearLoadingIfCurrent(hubGen: Long, seq: Long) {
        synchronized(hubStorageLock) {
            if (currentGenLocked() != hubGen || refreshSeq != seq) return
            state.update { cur ->
                cur.copy(
                    assistantThreads = cur.assistantThreads.copy(
                        loading = false,
                        archivedLoading = false,
                    ),
                )
            }
        }
    }

    private fun mutateDemoStateLocked(
        ctx: MutationContext,
        transform: (SpatialUiState) -> SpatialUiState,
    ) {
        synchronized(hubStorageLock) {
            if (currentGenLocked() != ctx.hubGen || mutationSeq != ctx.seq) return
            state.update(transform)
        }
    }

    private fun rotateDemoMainLocked(
        ctx: MutationContext,
        carrySummary: Boolean,
    ): SessionKey? {
        var createdKey: SessionKey? = null
        synchronized(hubStorageLock) {
            if (currentGenLocked() != ctx.hubGen || mutationSeq != ctx.seq) return null
            val cur = state.value
            val currentMainId = SpatialAssistantThreadsModel.effectiveMainId(cur.assistantThreads, cur.mainAssistantSessionId)
            val oldMain = cur.sessions.firstOrNull { it.assistant && it.sessionId == currentMainId }
                ?: cur.sessions.firstOrNull { it.assistant }
            val machineId = oldMain?.machineId?.takeIf(String::isNotBlank)
                ?: cur.machines.firstOrNull()?.id
                ?: return null
            val nowIso = Instant.now().toString()
            val newId = "demo-main-${idGenerator().take(8)}"
            val newMain = Session(
                machineId = machineId,
                sessionId = newId,
                title = demoNewMainTitleProvider(),
                cwd = oldMain?.cwd.orEmpty(),
                status = "idle",
                state = "idle",
                assistant = true,
                agent = oldMain?.agent ?: "claude",
                launcher = oldMain?.launcher ?: "claude",
                updatedAt = nowIso,
                startedByPersona = true,
                rev = 0,
            )
            createdKey = newMain.key
            demoSessionOverrides[newMain.key] = newMain
            demoSyntheticItems[newMain.key] = if (carrySummary && oldMain != null) {
                mutableListOf(
                    Item(
                        id = "$newId-summary#0",
                        seq = 1,
                        ts = nowIso,
                        role = "assistant",
                        kind = "notice",
                        text = oldMain.title.ifBlank { oldMain.sessionId },
                    ),
                )
            } else {
                mutableListOf()
            }
            val nextArchived = if (oldMain != null) {
                val archivedOld = oldMain.copy(archived = true, archiveChangedAt = nowIso)
                demoSessionOverrides[oldMain.key] = archivedOld
                listOf(archivedOld) + cur.assistantThreads.archivedSessions.filterNot { it.key == oldMain.key }
            } else {
                cur.assistantThreads.archivedSessions
            }
            val nextSessions = listOf(newMain) + cur.sessions.filterNot { oldMain != null && it.key == oldMain.key }
            val nextPins = cur.assistantThreads.pinnedIds.filterNot { oldMain != null && it == oldMain.sessionId }
            state.update { latest ->
                latest.copy(
                    sessions = nextSessions,
                    mainAssistantSessionId = newMain.sessionId,
                    selectedAssistantSessionKey = newMain.key,
                    itemsBySession = latest.itemsBySession + (newMain.key to demoSyntheticItems[newMain.key].orEmpty().toList()),
                    assistantThreads = latest.assistantThreads.copy(
                        mainSessionId = newMain.sessionId,
                        pinnedIds = nextPins,
                        archivedSessions = nextArchived,
                    ),
                )
            }
        }
        return createdKey
    }

    companion object {
        private val AUTO_REFRESH_ON_ERROR_KINDS = setOf(
            SpatialAssistantThreadsErrorKind.Conflict,
            SpatialAssistantThreadsErrorKind.NotFound,
            SpatialAssistantThreadsErrorKind.MainChanged,
            SpatialAssistantThreadsErrorKind.Gone,
            SpatialAssistantThreadsErrorKind.Unconfirmed,
            SpatialAssistantThreadsErrorKind.Failed,
        )
    }
}
