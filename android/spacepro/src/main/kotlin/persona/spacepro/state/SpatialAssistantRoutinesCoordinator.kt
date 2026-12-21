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
import persona.core.contracts.ExternalWatch
import persona.core.contracts.ExternalWatchCounts
import persona.core.contracts.ExternalWatchList
import persona.core.contracts.ExternalWatchStatus
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.ExternalWatchesForbiddenException
import persona.core.contracts.api.ExternalWatchesUnsupportedException
import persona.core.contracts.api.Run
import persona.core.contracts.api.ScheduledTask
import persona.core.contracts.api.ScheduledTaskPatch
import persona.core.contracts.api.TaskStateNote
import persona.core.demo.DemoHub
import persona.core.hub.HttpAssistantManagement
import persona.core.hub.HubFailure
import persona.core.hub.OkHttpHubConnection

/**
 * Serialized, hub-generation-fenced coordinator for Wave 42 native Assistant Routines,
 * Scheduled Tasks, Cron Preview, Run History, and External Watches backed by [AssistantManagement].
 *
 * Concurrency & scoping invariants:
 * - All routes use `api.forManager(activeManager)` matching the active assistant session.
 * - Mutual exclusion between `refresh` and `mutationJob` (`mutationActive` + `refreshSeq` + `mutationSeq`);
 *   refresh requests during an active mutation are queued (`pendingRefreshAfterMutation`) and drained atomically.
 * - On manager switch, if a section refresh fails, previous-manager cached rows are cleared rather than carried
 *   under the new `loadedManager`.
 * - Cron preview runs on an independent `cronPreviewJob`/`cronPreviewSeq` lane so typing/previewing
 *   never interferes with mutations or snapshots.
 */
internal class SpatialAssistantRoutinesCoordinator(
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
    private val onOpenRunSession: (SessionKey, Long) -> Unit = { _, _ -> },
    private val ioDispatcher: CoroutineDispatcher = Dispatchers.IO,
    private val idGenerator: () -> String = { UUID.randomUUID().toString() },
) {
    @Volatile
    internal var assistantManagementOverride: AssistantManagement? = null

    private var refreshJob: Job? = null
    private var mutationJob: Job? = null
    private var cronPreviewJob: Job? = null
    private var mutationActive: Boolean = false
    private var pendingRefreshAfterMutation: Boolean = false
    private var refreshSeq: Long = 0L
    private var mutationSeq: Long = 0L
    private var cronPreviewSeq: Long = 0L
    private var feedbackCounter: Long = 0L

    /** Caller MUST hold `hubStorageLock`. Advances sequence fences and cancels all jobs. */
    fun clearLocked() {
        refreshSeq += 1L
        mutationSeq += 1L
        cronPreviewSeq += 1L
        mutationActive = false
        pendingRefreshAfterMutation = false
        refreshJob?.cancel()
        refreshJob = null
        mutationJob?.cancel()
        mutationJob = null
        cronPreviewJob?.cancel()
        cronPreviewJob = null
    }

    fun selectTagFilter(tag: String?, expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            val clean = tag?.trim()?.takeIf(String::isNotEmpty)
            state.update { cur ->
                cur.copy(assistantRoutines = cur.assistantRoutines.copy(selectedTagFilter = clean))
            }
        }
    }

    fun dismissFeedback(expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            state.update { cur ->
                cur.copy(
                    assistantRoutines = cur.assistantRoutines.copy(
                        feedbackKind = null,
                        feedbackErrorKind = null,
                        feedbackDetail = null,
                    ),
                )
            }
        }
    }

    fun clearCronPreview(expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            cronPreviewSeq += 1L
            cronPreviewJob?.cancel()
            cronPreviewJob = null
            state.update { cur ->
                cur.copy(assistantRoutines = cur.assistantRoutines.copy(cronPreview = SpatialCronPreviewState()))
            }
        }
    }

    fun refresh(expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            launchRefreshLocked(expectedHubGen = expectedHubGen, preserveErrorFeedback = false)
        }
    }

    fun previewCron(expression: String, expectedHubGen: Long? = null) {
        val clean = expression.trim()
        synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            cronPreviewSeq += 1L
            val seq = cronPreviewSeq
            cronPreviewJob?.cancel()
            if (clean.isEmpty()) {
                state.update { cur ->
                    cur.copy(assistantRoutines = cur.assistantRoutines.copy(cronPreview = SpatialCronPreviewState()))
                }
                return
            }
            if (!SpatialAssistantRoutinesModel.isValidCronExpression(clean)) {
                state.update { cur ->
                    cur.copy(
                        assistantRoutines = cur.assistantRoutines.copy(
                            cronPreview = SpatialCronPreviewState(
                                expression = clean,
                                loading = false,
                                preview = null,
                                errorDetail = "invalid_cron",
                            ),
                        ),
                    )
                }
                return
            }
            if (assistantManagementOverride == null && isDemoModeLocked()) {
                val preview = SpatialAssistantRoutinesModel.buildDemoCronPreview(clean)
                state.update { cur ->
                    cur.copy(
                        assistantRoutines = cur.assistantRoutines.copy(
                            cronPreview = SpatialCronPreviewState(
                                expression = clean,
                                loading = false,
                                preview = preview,
                                errorDetail = if (preview == null) "invalid_cron" else null,
                            ),
                        ),
                    )
                }
                return
            }
            val manager = resolveManagerLocked()
            val api = resolveApiLocked(hubGen, manager) ?: return
            val runScope = activeScopeLocked() ?: defaultScope
            state.update { cur ->
                cur.copy(
                    assistantRoutines = cur.assistantRoutines.copy(
                        cronPreview = SpatialCronPreviewState(expression = clean, loading = true),
                    ),
                )
            }
            val job = runScope.launch(ioDispatcher) {
                try {
                    val preview = api.previewCron(clean)
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() != hubGen || cronPreviewSeq != seq) return@launch
                        state.update { cur ->
                            cur.copy(
                                assistantRoutines = cur.assistantRoutines.copy(
                                    cronPreview = SpatialCronPreviewState(
                                        expression = clean,
                                        loading = false,
                                        preview = preview,
                                        errorDetail = null,
                                    ),
                                ),
                            )
                        }
                    }
                } catch (ce: CancellationException) {
                    throw ce
                } catch (error: Throwable) {
                    val detail = SpatialAssistantRoutinesModel.sanitizeDetail(error.message) ?: "invalid_cron"
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() != hubGen || cronPreviewSeq != seq) return@launch
                        state.update { cur ->
                            cur.copy(
                                assistantRoutines = cur.assistantRoutines.copy(
                                    cronPreview = SpatialCronPreviewState(
                                        expression = clean,
                                        loading = false,
                                        preview = null,
                                        errorDetail = detail,
                                    ),
                                ),
                            )
                        }
                    }
                }
            }
            cronPreviewJob = job
            job.invokeOnCompletion {
                synchronized(hubStorageLock) {
                    if (cronPreviewJob === job) cronPreviewJob = null
                }
            }
        }
    }

    fun saveRoutine(
        existingTaskId: String?,
        draft: SpatialRoutineDraft,
        expectedHubGen: Long? = null,
    ) {
        val cleanExistingId = existingTaskId?.trim()?.takeIf(String::isNotEmpty)
        val validation = synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val cur = state.value
            val existing = cleanExistingId?.let { id -> cur.assistantRoutines.tasks.firstOrNull { it.id == id } }
            if (cleanExistingId != null && existing == null) {
                emitValidationErrorLocked(SpatialAssistantRoutinesErrorKind.NotFound)
                return
            }
            SpatialAssistantRoutinesModel.validateDraft(
                existing = existing,
                draft = draft,
                hubFeatures = cur.hubFeatures,
                demoMode = assistantManagementOverride == null && isDemoModeLocked(),
            )
        }
        val taskToSave = when (validation) {
            is RoutineDraftValidation.Invalid -> {
                emitValidationError(expectedHubGen, validation.error)
                return
            }
            is RoutineDraftValidation.Valid -> validation.task
        }
        val notice = if (cleanExistingId == null) {
            SpatialAssistantRoutinesNoticeKind.TaskCreated
        } else {
            SpatialAssistantRoutinesNoticeKind.TaskUpdated
        }
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                if (!st.assistantRoutines.tasksSupported) SpatialAssistantRoutinesErrorKind.Unsupported else null
            },
        ) { ctx ->
            if (ctx.demoMode) {
                val nowIso = Instant.now().toString()
                val assignedId = taskToSave.id.ifBlank { "demo-task-${idGenerator().take(8)}" }
                val nextStateNote = when {
                    taskToSave.repeats == ScheduledTask.ONCE -> null
                    taskToSave.stateText != null -> if (taskToSave.stateText!!.isBlank()) {
                        null
                    } else {
                        TaskStateNote(
                            text = taskToSave.stateText!!,
                            revision = (taskToSave.stateRevision ?: 0L) + 1L,
                            updatedAt = nowIso,
                        )
                    }
                    else -> taskToSave.stateNote
                }
                val saved = taskToSave.copy(
                    id = assignedId,
                    stateNote = nextStateNote,
                    stateText = null,
                    stateRevision = null,
                    tagsPatch = null,
                    cronText = if (taskToSave.repeats == ScheduledTask.CRON && !taskToSave.cron.isNullOrBlank()) {
                        "Scheduled (${taskToSave.cron})"
                    } else {
                        null
                    },
                    nextRun = if (taskToSave.enabled) taskToSave.nextRun ?: "2026-12-22T09:00:00Z" else null,
                    canSkipNext = taskToSave.enabled && taskToSave.repeats != ScheduledTask.ONCE,
                )
                applyMutationResultAndFinish(ctx, notice) { r ->
                    val exists = r.tasks.any { it.id == assignedId }
                    val nextTasks = if (exists) r.tasks.map { if (it.id == assignedId) saved else it } else listOf(saved) + r.tasks
                    r.copy(tasks = nextTasks)
                }
                return@launchMutation
            }
            val api = ctx.api ?: run {
                finishError(ctx, SpatialAssistantRoutinesErrorKind.Unsupported, null)
                return@launchMutation
            }
            val saved = api.saveTask(taskToSave)
            applyMutationResultAndFinish(ctx, notice) { r ->
                val exists = r.tasks.any { it.id == saved.id }
                val nextTasks = if (exists) r.tasks.map { if (it.id == saved.id) saved else it } else listOf(saved) + r.tasks
                r.copy(tasks = nextTasks, tasksSupported = true)
            }
        }
    }

    fun toggleTaskEnabled(
        taskId: String,
        enabled: Boolean,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = SpatialAssistantRoutinesModel.normalizeEntityId(taskId)
        if (cleanId == null) {
            emitValidationError(expectedHubGen, SpatialAssistantRoutinesErrorKind.NotFound)
            return
        }
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                when {
                    !st.assistantRoutines.tasksSupported -> SpatialAssistantRoutinesErrorKind.Unsupported
                    st.assistantRoutines.tasks.none { it.id == cleanId } -> SpatialAssistantRoutinesErrorKind.NotFound
                    else -> null
                }
            },
        ) { ctx ->
            if (ctx.demoMode) {
                applyMutationResultAndFinish(ctx, SpatialAssistantRoutinesNoticeKind.TaskToggled) { r ->
                    r.copy(
                        tasks = r.tasks.map { task ->
                            if (task.id == cleanId) {
                                task.copy(
                                    enabled = enabled,
                                    nextRun = if (enabled) task.nextRun ?: "2026-12-22T09:00:00Z" else null,
                                    canSkipNext = enabled && task.repeats != ScheduledTask.ONCE,
                                )
                            } else {
                                task
                            }
                        },
                    )
                }
                return@launchMutation
            }
            val api = ctx.api ?: run {
                finishError(ctx, SpatialAssistantRoutinesErrorKind.Unsupported, null)
                return@launchMutation
            }
            val existing = synchronized(hubStorageLock) {
                state.value.assistantRoutines.tasks.firstOrNull { it.id == cleanId }
            }
            val updated = try {
                api.patchTask(cleanId, ScheduledTaskPatch(enabled = enabled))
            } catch (ce: CancellationException) {
                throw ce
            } catch (error: Throwable) {
                val shouldFallbackToPut = error is UnsupportedOperationException ||
                    (error is HubFailure && error.status in setOf(404, 405, 501))
                if (shouldFallbackToPut && existing != null) {
                    api.saveTask(existing.copy(enabled = enabled, tagsPatch = null))
                } else {
                    throw error
                }
            }
            applyMutationResultAndFinish(ctx, SpatialAssistantRoutinesNoticeKind.TaskToggled) { r ->
                r.copy(tasks = r.tasks.map { if (it.id == updated.id) updated else it })
            }
        }
    }

    fun deleteTask(
        taskId: String,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = SpatialAssistantRoutinesModel.normalizeEntityId(taskId)
        if (cleanId == null) {
            emitValidationError(expectedHubGen, SpatialAssistantRoutinesErrorKind.NotFound)
            return
        }
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                when {
                    !st.assistantRoutines.tasksSupported -> SpatialAssistantRoutinesErrorKind.Unsupported
                    st.assistantRoutines.tasks.none { it.id == cleanId } -> SpatialAssistantRoutinesErrorKind.NotFound
                    else -> null
                }
            },
        ) { ctx ->
            if (ctx.demoMode) {
                applyMutationResultAndFinish(ctx, SpatialAssistantRoutinesNoticeKind.TaskDeleted) { r ->
                    r.copy(tasks = r.tasks.filterNot { it.id == cleanId })
                }
                return@launchMutation
            }
            val api = ctx.api ?: run {
                finishError(ctx, SpatialAssistantRoutinesErrorKind.Unsupported, null)
                return@launchMutation
            }
            api.deleteTask(cleanId)
            applyMutationResultAndFinish(ctx, SpatialAssistantRoutinesNoticeKind.TaskDeleted) { r ->
                r.copy(tasks = r.tasks.filterNot { it.id == cleanId })
            }
        }
    }

    fun runTaskNow(
        taskId: String,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = SpatialAssistantRoutinesModel.normalizeEntityId(taskId)
        if (cleanId == null) {
            emitValidationError(expectedHubGen, SpatialAssistantRoutinesErrorKind.NotFound)
            return
        }
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                when {
                    !st.assistantRoutines.tasksSupported -> SpatialAssistantRoutinesErrorKind.Unsupported
                    st.assistantRoutines.tasks.none { it.id == cleanId } -> SpatialAssistantRoutinesErrorKind.NotFound
                    else -> null
                }
            },
        ) { ctx ->
            if (ctx.demoMode) {
                val nowIso = Instant.now().toString()
                val targetSessionKey = synchronized(hubStorageLock) {
                    state.value.activeAssistantSession?.key ?: state.value.sessions.firstOrNull { it.assistant }?.key
                }
                applyMutationResultAndFinish(ctx, SpatialAssistantRoutinesNoticeKind.TaskRunStarted) { r ->
                    val task = r.tasks.firstOrNull { it.id == cleanId }
                    val newRun = Run(
                        id = "demo-run-${idGenerator().take(8)}",
                        kind = "task",
                        title = task?.title.orEmpty(),
                        at = nowIso,
                        phase = "running",
                        manual = true,
                        refId = cleanId,
                        machineId = targetSessionKey?.machineId,
                        sessionId = targetSessionKey?.sessionId,
                    )
                    r.copy(
                        tasks = r.tasks.map { if (it.id == cleanId) it.copy(lastRun = nowIso, lastPhase = "running") else it },
                        runs = listOf(newRun) + r.runs,
                    )
                }
                if (targetSessionKey != null) {
                    try {
                        onOpenRunSession(targetSessionKey, ctx.hubGen)
                    } catch (ce: CancellationException) {
                        throw ce
                    } catch (_: Throwable) {
                        // Best-effort navigation; task start already succeeded.
                    }
                }
                return@launchMutation
            }
            val api = ctx.api ?: run {
                finishError(ctx, SpatialAssistantRoutinesErrorKind.Unsupported, null)
                return@launchMutation
            }
            val sessionKey = api.runTask(cleanId)
            val refreshedRuns = runCatching { api.runs() }
                .onFailure { if (it is CancellationException) throw it }
                .getOrNull()
            applyMutationResultAndFinish(ctx, SpatialAssistantRoutinesNoticeKind.TaskRunStarted) { r ->
                r.copy(runs = refreshedRuns ?: r.runs)
            }
            try {
                onOpenRunSession(sessionKey, ctx.hubGen)
            } catch (ce: CancellationException) {
                throw ce
            } catch (_: Throwable) {
                // Best-effort navigation; task start already succeeded.
            }
        }
    }

    fun armFreshNextRun(
        taskId: String,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = SpatialAssistantRoutinesModel.normalizeEntityId(taskId)
        if (cleanId == null) {
            emitValidationError(expectedHubGen, SpatialAssistantRoutinesErrorKind.NotFound)
            return
        }
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                val target = st.assistantRoutines.tasks.firstOrNull { it.id == cleanId }
                when {
                    !st.assistantRoutines.tasksSupported -> SpatialAssistantRoutinesErrorKind.Unsupported
                    target == null -> SpatialAssistantRoutinesErrorKind.NotFound
                    target.repeats == ScheduledTask.ONCE -> SpatialAssistantRoutinesErrorKind.Unsupported
                    else -> null
                }
            },
        ) { ctx ->
            if (ctx.demoMode) {
                applyMutationResultAndFinish(ctx, SpatialAssistantRoutinesNoticeKind.TaskFreshArmed) { r ->
                    r.copy(tasks = r.tasks.map { if (it.id == cleanId) it.copy(runSessionId = null) else it })
                }
                return@launchMutation
            }
            val api = ctx.api ?: run {
                finishError(ctx, SpatialAssistantRoutinesErrorKind.Unsupported, null)
                return@launchMutation
            }
            val updated = api.freshTask(cleanId)
            applyMutationResultAndFinish(ctx, SpatialAssistantRoutinesNoticeKind.TaskFreshArmed) { r ->
                r.copy(tasks = r.tasks.map { if (it.id == updated.id) updated else it })
            }
        }
    }

    fun skipNextRun(
        taskId: String,
        at: String,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = SpatialAssistantRoutinesModel.normalizeEntityId(taskId)
        val cleanAt = at.trim()
        if (cleanId == null || cleanAt.isEmpty()) {
            emitValidationError(expectedHubGen, SpatialAssistantRoutinesErrorKind.InvalidSchedule)
            return
        }
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                val target = st.assistantRoutines.tasks.firstOrNull { it.id == cleanId }
                when {
                    !st.assistantRoutines.tasksSupported -> SpatialAssistantRoutinesErrorKind.Unsupported
                    target == null -> SpatialAssistantRoutinesErrorKind.NotFound
                    !SpatialAssistantRoutinesModel.isTaskSkippable(target) -> SpatialAssistantRoutinesErrorKind.SkipConflict
                    else -> null
                }
            },
        ) { ctx ->
            if (ctx.demoMode) {
                applyMutationResultAndFinish(ctx, SpatialAssistantRoutinesNoticeKind.TaskSkipNextSet) { r ->
                    r.copy(
                        tasks = r.tasks.map { task ->
                            if (task.id == cleanId) {
                                task.copy(
                                    skipNextAt = cleanAt,
                                    skipNextToken = "demo-skip-${idGenerator().take(6)}",
                                )
                            } else {
                                task
                            }
                        },
                    )
                }
                return@launchMutation
            }
            val api = ctx.api ?: run {
                finishError(ctx, SpatialAssistantRoutinesErrorKind.Unsupported, null)
                return@launchMutation
            }
            val updated = api.skipNextTask(cleanId, cleanAt)
            applyMutationResultAndFinish(ctx, SpatialAssistantRoutinesNoticeKind.TaskSkipNextSet) { r ->
                r.copy(tasks = r.tasks.map { if (it.id == updated.id) updated else it })
            }
        }
    }

    fun clearSkipNextRun(
        taskId: String,
        at: String,
        token: String,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = SpatialAssistantRoutinesModel.normalizeEntityId(taskId)
        val cleanAt = at.trim()
        val cleanToken = token.trim()
        if (cleanId == null || cleanAt.isEmpty() || cleanToken.isEmpty()) {
            emitValidationError(expectedHubGen, SpatialAssistantRoutinesErrorKind.SkipConflict)
            return
        }
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                when {
                    !st.assistantRoutines.tasksSupported -> SpatialAssistantRoutinesErrorKind.Unsupported
                    st.assistantRoutines.tasks.none { it.id == cleanId } -> SpatialAssistantRoutinesErrorKind.NotFound
                    else -> null
                }
            },
        ) { ctx ->
            if (ctx.demoMode) {
                applyMutationResultAndFinish(ctx, SpatialAssistantRoutinesNoticeKind.TaskSkipNextCleared) { r ->
                    r.copy(
                        tasks = r.tasks.map { task ->
                            if (task.id == cleanId) task.copy(skipNextAt = null, skipNextToken = null) else task
                        },
                    )
                }
                return@launchMutation
            }
            val api = ctx.api ?: run {
                finishError(ctx, SpatialAssistantRoutinesErrorKind.Unsupported, null)
                return@launchMutation
            }
            val updated = api.clearSkipNextTask(cleanId, cleanAt, cleanToken)
            applyMutationResultAndFinish(ctx, SpatialAssistantRoutinesNoticeKind.TaskSkipNextCleared) { r ->
                r.copy(tasks = r.tasks.map { if (it.id == updated.id) updated else it })
            }
        }
    }

    fun revokeTaskStartGrant(
        taskId: String,
        kind: String? = null,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = SpatialAssistantRoutinesModel.normalizeEntityId(taskId)
        if (cleanId == null) {
            emitValidationError(expectedHubGen, SpatialAssistantRoutinesErrorKind.NotFound)
            return
        }
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                val target = st.assistantRoutines.tasks.firstOrNull { it.id == cleanId }
                when {
                    !st.assistantRoutines.tasksSupported -> SpatialAssistantRoutinesErrorKind.Unsupported
                    target == null -> SpatialAssistantRoutinesErrorKind.NotFound
                    target.startGrant == null || target.startGrant!!.kinds.isEmpty() -> SpatialAssistantRoutinesErrorKind.NotFound
                    else -> null
                }
            },
        ) { ctx ->
            if (ctx.demoMode) {
                applyMutationResultAndFinish(ctx, SpatialAssistantRoutinesNoticeKind.TaskStartGrantRevoked) { r ->
                    r.copy(
                        tasks = r.tasks.map { task ->
                            if (task.id == cleanId) task.copy(startGrant = null) else task
                        },
                    )
                }
                return@launchMutation
            }
            val api = ctx.api ?: run {
                finishError(ctx, SpatialAssistantRoutinesErrorKind.Unsupported, null)
                return@launchMutation
            }
            val updated = api.revokeTaskStartGrant(cleanId, kind)
            applyMutationResultAndFinish(ctx, SpatialAssistantRoutinesNoticeKind.TaskStartGrantRevoked) { r ->
                r.copy(tasks = r.tasks.map { if (it.id == updated.id) updated else it })
            }
        }
    }

    fun pauseWatch(
        watchId: String,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = SpatialAssistantRoutinesModel.normalizeEntityId(watchId)
        if (cleanId == null) {
            emitValidationError(expectedHubGen, SpatialAssistantRoutinesErrorKind.WatchNotFound)
            return
        }
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                val target = st.assistantRoutines.watches.firstOrNull { it.id == cleanId }
                when {
                    !st.assistantRoutines.watchesSupported -> SpatialAssistantRoutinesErrorKind.WatchesUnsupported
                    st.assistantRoutines.watchesForbidden -> SpatialAssistantRoutinesErrorKind.WatchesForbidden
                    target == null -> SpatialAssistantRoutinesErrorKind.WatchNotFound
                    target.status == ExternalWatchStatus.Completed -> SpatialAssistantRoutinesErrorKind.WatchAlreadyCompleted
                    !SpatialAssistantRoutinesModel.canPauseWatch(target) -> SpatialAssistantRoutinesErrorKind.Refused
                    else -> null
                }
            },
        ) { ctx ->
            if (ctx.demoMode) {
                applyMutationResultAndFinish(ctx, SpatialAssistantRoutinesNoticeKind.WatchPaused) { r ->
                    val next = r.watches.map { w ->
                        if (w.id == cleanId) w.copy(status = ExternalWatchStatus.Paused) else w
                    }
                    r.copy(watches = next, watchCounts = ExternalWatchCounts.of(next))
                }
                return@launchMutation
            }
            val api = ctx.api ?: run {
                finishError(ctx, SpatialAssistantRoutinesErrorKind.WatchesUnsupported, null)
                return@launchMutation
            }
            val updated = api.pauseWatch(cleanId)
            applyMutationResultAndFinish(ctx, SpatialAssistantRoutinesNoticeKind.WatchPaused) { r ->
                val next = r.watches.map { if (it.id == updated.id) updated else it }
                r.copy(watches = next, watchCounts = ExternalWatchCounts.of(next))
            }
        }
    }

    fun resumeWatch(
        watchId: String,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = SpatialAssistantRoutinesModel.normalizeEntityId(watchId)
        if (cleanId == null) {
            emitValidationError(expectedHubGen, SpatialAssistantRoutinesErrorKind.WatchNotFound)
            return
        }
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                val target = st.assistantRoutines.watches.firstOrNull { it.id == cleanId }
                when {
                    !st.assistantRoutines.watchesSupported -> SpatialAssistantRoutinesErrorKind.WatchesUnsupported
                    st.assistantRoutines.watchesForbidden -> SpatialAssistantRoutinesErrorKind.WatchesForbidden
                    target == null -> SpatialAssistantRoutinesErrorKind.WatchNotFound
                    !SpatialAssistantRoutinesModel.canResumeWatch(target) -> SpatialAssistantRoutinesErrorKind.Refused
                    else -> null
                }
            },
        ) { ctx ->
            if (ctx.demoMode) {
                applyMutationResultAndFinish(ctx, SpatialAssistantRoutinesNoticeKind.WatchResumed) { r ->
                    val next = r.watches.map { w ->
                        if (w.id == cleanId) w.copy(status = ExternalWatchStatus.Active) else w
                    }
                    r.copy(watches = next, watchCounts = ExternalWatchCounts.of(next))
                }
                return@launchMutation
            }
            val api = ctx.api ?: run {
                finishError(ctx, SpatialAssistantRoutinesErrorKind.WatchesUnsupported, null)
                return@launchMutation
            }
            val updated = api.resumeWatch(cleanId)
            applyMutationResultAndFinish(ctx, SpatialAssistantRoutinesNoticeKind.WatchResumed) { r ->
                val next = r.watches.map { if (it.id == updated.id) updated else it }
                r.copy(watches = next, watchCounts = ExternalWatchCounts.of(next))
            }
        }
    }

    fun deleteWatch(
        watchId: String,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = SpatialAssistantRoutinesModel.normalizeEntityId(watchId)
        if (cleanId == null) {
            emitValidationError(expectedHubGen, SpatialAssistantRoutinesErrorKind.WatchNotFound)
            return
        }
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                when {
                    !st.assistantRoutines.watchesSupported -> SpatialAssistantRoutinesErrorKind.WatchesUnsupported
                    st.assistantRoutines.watchesForbidden -> SpatialAssistantRoutinesErrorKind.WatchesForbidden
                    st.assistantRoutines.watches.none { it.id == cleanId } -> SpatialAssistantRoutinesErrorKind.WatchNotFound
                    else -> null
                }
            },
        ) { ctx ->
            if (ctx.demoMode) {
                applyMutationResultAndFinish(ctx, SpatialAssistantRoutinesNoticeKind.WatchDeleted) { r ->
                    val next = r.watches.filterNot { it.id == cleanId }
                    r.copy(watches = next, watchCounts = ExternalWatchCounts.of(next))
                }
                return@launchMutation
            }
            val api = ctx.api ?: run {
                finishError(ctx, SpatialAssistantRoutinesErrorKind.WatchesUnsupported, null)
                return@launchMutation
            }
            api.deleteWatch(cleanId)
            applyMutationResultAndFinish(ctx, SpatialAssistantRoutinesNoticeKind.WatchDeleted) { r ->
                val next = r.watches.filterNot { it.id == cleanId }
                r.copy(watches = next, watchCounts = ExternalWatchCounts.of(next))
            }
        }
    }

    private data class MutationContext(
        val hubGen: Long,
        val seq: Long,
        val manager: String?,
        val demoMode: Boolean,
        val api: AssistantManagement?,
    )

    private sealed interface SectionResult<out T> {
        data class Loaded<T>(val value: T) : SectionResult<T>
        data object Unsupported : SectionResult<Nothing>
        data object Forbidden : SectionResult<Nothing>
        data class Failed(val error: Throwable) : SectionResult<Nothing>
    }

    private data class SnapshotBundle(
        val tasks: SectionResult<List<ScheduledTask>>,
        val runs: SectionResult<List<Run>>,
        val watches: SectionResult<ExternalWatchList>,
    )

    private fun launchRefreshLocked(
        expectedHubGen: Long?,
        preserveErrorFeedback: Boolean,
    ) {
        val hubGen = currentGenLocked()
        if (expectedHubGen != null && hubGen != expectedHubGen) return
        if (mutationActive) {
            pendingRefreshAfterMutation = true
            return
        }
        if (assistantManagementOverride == null && isDemoModeLocked()) {
            val manager = resolveManagerLocked()
            state.update { cur ->
                cur.copy(
                    assistantRoutines = cur.assistantRoutines.copy(
                        hubGeneration = hubGen,
                        loadedManager = manager,
                        loaded = true,
                        loading = false,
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
                    assistantRoutines = cur.assistantRoutines.copy(
                        hubGeneration = hubGen,
                        loading = false,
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
                assistantRoutines = cur.assistantRoutines.copy(
                    hubGeneration = hubGen,
                    loading = true,
                ),
            )
        }
        val job = runScope.launch(ioDispatcher) {
            try {
                val bundle = fetchAllSections(api)
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || refreshSeq != seq || mutationSeq != capturedMutationSeq) {
                        return@launch
                    }
                    val firstFailure = listOf(bundle.tasks, bundle.runs, bundle.watches)
                        .filterIsInstance<SectionResult.Failed>()
                        .firstOrNull()?.error
                    val classified = firstFailure?.let(SpatialAssistantRoutinesModel::classifyFailure)
                    val nonce = if (!preserveErrorFeedback && classified != null) ++feedbackCounter else null
                    state.update { cur ->
                        val prev = cur.assistantRoutines
                        val managerChanged = prev.loadedManager != manager
                        val nextTasks = when (val r = bundle.tasks) {
                            is SectionResult.Loaded -> r.value to true
                            SectionResult.Unsupported, SectionResult.Forbidden -> emptyList<ScheduledTask>() to false
                            is SectionResult.Failed -> if (managerChanged) emptyList<ScheduledTask>() to prev.tasksSupported else prev.tasks to prev.tasksSupported
                        }
                        val nextRuns = when (val r = bundle.runs) {
                            is SectionResult.Loaded -> r.value to true
                            SectionResult.Unsupported, SectionResult.Forbidden -> emptyList<Run>() to false
                            is SectionResult.Failed -> if (managerChanged) emptyList<Run>() to prev.runsSupported else prev.runs to prev.runsSupported
                        }
                        val (nextWatches, nextCounts, watchesSupported, watchesForbidden) = when (val r = bundle.watches) {
                            is SectionResult.Loaded -> WatchSectionUpdate(
                                watches = r.value.watches,
                                counts = r.value.counts ?: ExternalWatchCounts.of(r.value.watches),
                                supported = true,
                                forbidden = false,
                            )
                            SectionResult.Unsupported -> WatchSectionUpdate(
                                watches = emptyList(),
                                counts = ExternalWatchCounts(),
                                supported = false,
                                forbidden = false,
                            )
                            SectionResult.Forbidden -> WatchSectionUpdate(
                                watches = emptyList(),
                                counts = ExternalWatchCounts(),
                                supported = true,
                                forbidden = true,
                            )
                            is SectionResult.Failed -> if (managerChanged) {
                                WatchSectionUpdate(emptyList(), ExternalWatchCounts(), prev.watchesSupported, false)
                            } else {
                                WatchSectionUpdate(prev.watches, prev.watchCounts, prev.watchesSupported, prev.watchesForbidden)
                            }
                        }
                        val survivingTags = persona.core.contracts.api.ScheduleTags.collectTags(nextTasks.first).toSet()
                        val keptTagFilter = prev.selectedTagFilter?.takeIf { it in survivingTags }
                        var nextState = prev.copy(
                            hubGeneration = hubGen,
                            loadedManager = manager,
                            loading = false,
                            loaded = true,
                            tasks = nextTasks.first,
                            tasksSupported = nextTasks.second,
                            selectedTagFilter = keptTagFilter,
                            runs = nextRuns.first,
                            runsSupported = nextRuns.second,
                            watches = nextWatches,
                            watchCounts = nextCounts,
                            watchesSupported = watchesSupported,
                            watchesForbidden = watchesForbidden,
                        )
                        if (nonce != null && classified != null) {
                            nextState = nextState.copy(
                                feedbackKind = null,
                                feedbackErrorKind = classified.first,
                                feedbackDetail = classified.second,
                                feedbackNonce = nonce,
                            )
                        }
                        cur.copy(assistantRoutines = nextState)
                    }
                }
            } catch (ce: CancellationException) {
                clearLoadingIfCurrent(hubGen, seq)
                throw ce
            } catch (error: Throwable) {
                val (errKind, detail) = SpatialAssistantRoutinesModel.classifyFailure(error)
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || refreshSeq != seq || mutationSeq != capturedMutationSeq) {
                        return@launch
                    }
                    if (preserveErrorFeedback) {
                        state.update { cur ->
                            cur.copy(assistantRoutines = cur.assistantRoutines.copy(loading = false))
                        }
                    } else {
                        val nonce = ++feedbackCounter
                        state.update { cur ->
                            cur.copy(
                                assistantRoutines = cur.assistantRoutines.copy(
                                    loading = false,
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

    private data class WatchSectionUpdate(
        val watches: List<ExternalWatch>,
        val counts: ExternalWatchCounts,
        val supported: Boolean,
        val forbidden: Boolean,
    )

    private suspend fun fetchAllSections(api: AssistantManagement): SnapshotBundle = coroutineScope {
        val tasksDef = async { fetchSection { api.tasks() } }
        val runsDef = async { fetchSection { api.runs() } }
        val watchesDef = async { fetchSection { api.watches() } }
        SnapshotBundle(
            tasks = tasksDef.await(),
            runs = runsDef.await(),
            watches = watchesDef.await(),
        )
    }

    private suspend inline fun <T> fetchSection(block: () -> T): SectionResult<T> = try {
        SectionResult.Loaded(block())
    } catch (ce: CancellationException) {
        throw ce
    } catch (_: ExternalWatchesUnsupportedException) {
        SectionResult.Unsupported
    } catch (_: ExternalWatchesForbiddenException) {
        SectionResult.Forbidden
    } catch (_: UnsupportedOperationException) {
        SectionResult.Unsupported
    } catch (failure: HubFailure) {
        when (failure.status) {
            403 -> SectionResult.Forbidden
            404, 405, 501 -> SectionResult.Unsupported
            else -> SectionResult.Failed(failure)
        }
    } catch (error: Throwable) {
        SectionResult.Failed(error)
    }

    private fun resolveManagerLocked(): String? {
        val active = state.value.activeAssistantSession
        return if (active != null) {
            SpatialAssistantRoutinesModel.normalizeManager(active.manager)
        } else {
            state.value.assistantRoutines.loadedManager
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

    private fun emitValidationErrorLocked(kind: SpatialAssistantRoutinesErrorKind) {
        val nonce = ++feedbackCounter
        state.update { cur ->
            cur.copy(
                assistantRoutines = cur.assistantRoutines.copy(
                    feedbackKind = null,
                    feedbackErrorKind = kind,
                    feedbackDetail = null,
                    feedbackNonce = nonce,
                ),
            )
        }
    }

    private fun emitValidationError(
        expectedHubGen: Long?,
        kind: SpatialAssistantRoutinesErrorKind,
    ) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            emitValidationErrorLocked(kind)
        }
    }

    private fun launchMutation(
        expectedHubGen: Long?,
        precondition: ((SpatialUiState) -> SpatialAssistantRoutinesErrorKind?)? = null,
        block: suspend (MutationContext) -> Unit,
    ) {
        synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (mutationActive) return
            val curState = state.value
            val preError = precondition?.invoke(curState)
            if (preError != null) {
                emitValidationErrorLocked(preError)
                return
            }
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
                demoMode = demoMode,
                api = api,
            )
            val runScope = activeScopeLocked() ?: defaultScope
            state.update { cur ->
                cur.copy(
                    assistantRoutines = cur.assistantRoutines.copy(
                        hubGeneration = hubGen,
                        loading = false,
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
                    val (errKind, detail) = SpatialAssistantRoutinesModel.classifyFailure(error)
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

    private fun drainPendingRefreshLocked(
        hubGen: Long,
        preserveErrorFeedback: Boolean,
    ) {
        if (!pendingRefreshAfterMutation) return
        pendingRefreshAfterMutation = false
        if (currentGenLocked() == hubGen && !mutationActive) {
            launchRefreshLocked(expectedHubGen = hubGen, preserveErrorFeedback = preserveErrorFeedback)
        }
    }

    private fun applyMutationResultAndFinish(
        ctx: MutationContext,
        notice: SpatialAssistantRoutinesNoticeKind,
        transform: (SpatialAssistantRoutinesState) -> SpatialAssistantRoutinesState,
    ) {
        synchronized(hubStorageLock) {
            if (currentGenLocked() != ctx.hubGen || mutationSeq != ctx.seq) return
            mutationActive = false
            val nonce = ++feedbackCounter
            state.update { cur ->
                val updated = transform(cur.assistantRoutines).copy(
                    busy = false,
                    feedbackKind = notice,
                    feedbackErrorKind = null,
                    feedbackDetail = null,
                    feedbackNonce = nonce,
                )
                cur.copy(assistantRoutines = updated)
            }
            drainPendingRefreshLocked(hubGen = ctx.hubGen, preserveErrorFeedback = false)
        }
    }

    private fun finishError(
        ctx: MutationContext,
        errKind: SpatialAssistantRoutinesErrorKind,
        detail: String?,
    ) {
        synchronized(hubStorageLock) {
            if (currentGenLocked() != ctx.hubGen || mutationSeq != ctx.seq) return
            mutationActive = false
            val nonce = ++feedbackCounter
            state.update { cur ->
                cur.copy(
                    assistantRoutines = cur.assistantRoutines.copy(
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

    private fun finishErrorAndRefresh(
        ctx: MutationContext,
        errKind: SpatialAssistantRoutinesErrorKind,
        detail: String?,
    ) {
        synchronized(hubStorageLock) {
            if (currentGenLocked() != ctx.hubGen || mutationSeq != ctx.seq) return
            mutationActive = false
            val nonce = ++feedbackCounter
            state.update { cur ->
                cur.copy(
                    assistantRoutines = cur.assistantRoutines.copy(
                        busy = false,
                        feedbackKind = null,
                        feedbackErrorKind = errKind,
                        feedbackDetail = detail,
                        feedbackNonce = nonce,
                    ),
                )
            }
            val shouldRefresh = errKind in AUTO_REFRESH_ON_ERROR_KINDS && !ctx.demoMode
            if (shouldRefresh) {
                pendingRefreshAfterMutation = false
                launchRefreshLocked(expectedHubGen = ctx.hubGen, preserveErrorFeedback = true)
            } else {
                drainPendingRefreshLocked(hubGen = ctx.hubGen, preserveErrorFeedback = true)
            }
        }
    }

    private fun clearBusyIfCurrent(ctx: MutationContext) {
        synchronized(hubStorageLock) {
            if (currentGenLocked() != ctx.hubGen || mutationSeq != ctx.seq) return
            mutationActive = false
            state.update { cur ->
                cur.copy(assistantRoutines = cur.assistantRoutines.copy(busy = false))
            }
            drainPendingRefreshLocked(hubGen = ctx.hubGen, preserveErrorFeedback = false)
        }
    }

    private fun clearLoadingIfCurrent(hubGen: Long, seq: Long) {
        synchronized(hubStorageLock) {
            if (currentGenLocked() != hubGen || refreshSeq != seq) return
            state.update { cur ->
                cur.copy(assistantRoutines = cur.assistantRoutines.copy(loading = false))
            }
        }
    }

    companion object {
        private val AUTO_REFRESH_ON_ERROR_KINDS = setOf(
            SpatialAssistantRoutinesErrorKind.SkipUnsupported,
            SpatialAssistantRoutinesErrorKind.SkipConflict,
            SpatialAssistantRoutinesErrorKind.WatchAlreadyCompleted,
            SpatialAssistantRoutinesErrorKind.WatchNotFound,
            SpatialAssistantRoutinesErrorKind.NotFound,
            SpatialAssistantRoutinesErrorKind.Refused,
            SpatialAssistantRoutinesErrorKind.Failed,
        )
    }
}
