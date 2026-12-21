package persona.spacepro.state

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.async
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import persona.core.contracts.ModelPick
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AssistantLaunchers
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.AssistantReadiness
import persona.core.contracts.api.AssistantReadinessFeature
import persona.core.contracts.api.ConversationSwitchState
import persona.core.contracts.api.LastGoodSpec
import persona.core.contracts.api.LauncherModels
import persona.core.contracts.api.ModelRole
import persona.core.contracts.api.ModelRoleSave
import persona.core.contracts.api.ModelRolesUnavailable
import persona.core.contracts.api.ModelRolesView
import persona.core.contracts.api.ReadinessProbe
import persona.core.contracts.api.ResolvedBinding
import persona.core.contracts.api.SUPERVISE_ROLE
import persona.core.demo.DemoHub
import persona.core.domain.models.PersonaModelPanel
import persona.core.hub.HttpAssistantManagement
import persona.core.hub.HubFailure
import persona.core.hub.OkHttpHubConnection
import java.time.Instant
import java.util.UUID

/**
 * Coordinates Wave 43 native Assistant Model Picker, explicit cross-engine conversation switch,
 * Collaboration Model Roles, and Assistant Readiness Probe.
 *
 * Concurrency invariants:
 * - Every read and write checks [currentGenLocked] under [hubStorageLock] and drops stale hub generations.
 * - Independent monotonic fences ([refreshSeq], [modelsLoadSeq], [mutationSeq], [probeSeq]) isolate
 *   concurrent refreshes, launcher model lookups, mutations, and live probes.
 * - Manager-scoped routes bind `api.forManager(activeManager)` (or `forManager(null)` for default assistant).
 * - Explicit cross-engine switch preserves `operationId` and `expectedEpoch` across retries after uncertain failures.
 */
internal class SpatialAssistantModelsCoordinator(
    private val hubStorageLock: Any,
    private val state: MutableStateFlow<SpatialUiState>,
    private val defaultScope: CoroutineScope,
    private val currentGenLocked: () -> Long,
    private val activeScopeLocked: () -> CoroutineScope?,
    private val activeLiveConnectionLocked: () -> OkHttpHubConnection?,
    private val activeTokenLocked: () -> String?,
    private val activeHubUrlLocked: () -> String?,
    private val activeDemoHubLocked: () -> DemoHub?,
    private val idGenerator: () -> String = { UUID.randomUUID().toString() },
    private val nowIsoProvider: () -> String = { Instant.now().toString() },
) {
    @Volatile
    internal var assistantManagementOverride: AssistantManagement? = null

    private var refreshJob: Job? = null
    private var modelsLoadJob: Job? = null
    private var mutationJob: Job? = null
    private var probeJob: Job? = null
    private var refreshSeq: Long = 0L
    private var modelsLoadSeq: Long = 0L
    private var mutationSeq: Long = 0L
    private var probeSeq: Long = 0L

    private data class RequestContext(
        val hubGen: Long,
        val seq: Long,
        val scope: CoroutineScope,
        val demoMode: Boolean,
        val manager: String?,
        val activeSession: Session?,
        val isMainSession: Boolean,
        val machineId: String?,
        val hubFeatures: Set<String>,
        val api: AssistantManagement?,
    )

    private sealed interface SectionResult<out T> {
        data class Loaded<T>(val value: T) : SectionResult<T>
        data object Unsupported : SectionResult<Nothing>
        data object Forbidden : SectionResult<Nothing>
        data class Failed(val error: Throwable) : SectionResult<Nothing>
    }

    fun clearLocked() {
        refreshSeq++
        modelsLoadSeq++
        mutationSeq++
        probeSeq++
        refreshJob?.cancel()
        modelsLoadJob?.cancel()
        mutationJob?.cancel()
        probeJob?.cancel()
        refreshJob = null
        modelsLoadJob = null
        mutationJob = null
        probeJob = null
    }

    fun dismissFeedback(expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (!matchesGenLocked(expectedHubGen)) return
            state.update { cur ->
                cur.copy(
                    assistantModels = cur.assistantModels.copy(
                        feedbackKind = null,
                        feedbackErrorKind = null,
                        feedbackDetail = null,
                    ),
                )
            }
        }
    }

    fun cancelPendingSwitch(expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (!matchesGenLocked(expectedHubGen)) return
            state.update { cur ->
                cur.copy(
                    assistantModels = cur.assistantModels.copy(
                        pendingSwitch = null,
                        switchSubmitting = false,
                    ),
                )
            }
        }
    }

    fun refresh(
        expectedHubGen: Long? = null,
        refreshLaunchers: Boolean = false,
        preserveErrorFeedback: Boolean = false,
    ) {
        val ctx = synchronized(hubStorageLock) {
            if (!matchesGenLocked(expectedHubGen)) return
            val st = state.value
            if (st.workspaceMode == WorkspaceMode.Unpaired) return
            val hubGen = currentGenLocked()
            val demoMode = st.workspaceMode == WorkspaceMode.Demo || activeDemoHubLocked() != null
            val scope = activeScopeLocked() ?: defaultScope
            val activeSession = st.activeAssistantSession
            val manager = SpatialAssistantModelsModel.normalizeManager(activeSession?.manager)
            val machineId = resolveMachineId(st, activeSession)
            val isMain = isMainAssistantSession(st, activeSession)
            val api = if (demoMode) null else resolveApiLocked(hubGen, manager)
            refreshSeq++
            val seq = refreshSeq
            refreshJob?.cancel()
            modelsLoadSeq++
            modelsLoadJob?.cancel()
            modelsLoadJob = null
            state.update { cur ->
                val sessionChanged = cur.assistantModels.loadedSessionKey != activeSession?.key
                cur.copy(
                    assistantModels = cur.assistantModels.copy(
                        hubGeneration = hubGen,
                        loading = true,
                        pendingSwitch = if (sessionChanged) null else cur.assistantModels.pendingSwitch,
                        feedbackKind = if (preserveErrorFeedback) cur.assistantModels.feedbackKind else null,
                        feedbackErrorKind = if (preserveErrorFeedback) cur.assistantModels.feedbackErrorKind else null,
                        feedbackDetail = if (preserveErrorFeedback) cur.assistantModels.feedbackDetail else null,
                    ),
                )
            }
            RequestContext(
                hubGen = hubGen,
                seq = seq,
                scope = scope,
                demoMode = demoMode,
                manager = manager,
                activeSession = activeSession,
                isMainSession = isMain,
                machineId = machineId,
                hubFeatures = st.hubFeatures,
                api = api,
            )
        }

        val job = ctx.scope.launch {
            if (ctx.demoMode) {
                synchronized(hubStorageLock) {
                    if (!isCurrentRefreshLocked(ctx.hubGen, ctx.seq)) return@synchronized
                    state.update { cur ->
                        val prev = cur.assistantModels
                        val sel = prev.selectedLauncherName
                            ?: ctx.activeSession?.modelPick?.launcher?.takeIf(String::isNotBlank)
                            ?: ctx.activeSession?.launcher?.takeIf(String::isNotBlank)
                            ?: "claude"
                        cur.copy(
                            assistantModels = prev.copy(
                                hubGeneration = ctx.hubGen,
                                loadedManager = ctx.manager,
                                loadedSessionKey = ctx.activeSession?.key,
                                loadedMachineId = ctx.machineId,
                                loaded = true,
                                loading = false,
                                selectedLauncherName = sel,
                                selectedLauncherModels = prev.selectedLauncherModels
                                    ?: SpatialAssistantModelsModel.demoLauncherModels(sel),
                            ),
                        )
                    }
                }
                return@launch
            }

            val api = ctx.api
            if (api == null) {
                finishRefreshError(ctx, SpatialAssistantModelsErrorKind.NotSupported, null, preserveErrorFeedback)
                return@launch
            }

            try {
                val bundle = coroutineScope {
                    val launchersDeferred = async {
                        val mid = ctx.machineId
                        if (mid.isNullOrBlank()) {
                            SectionResult.Loaded(null)
                        } else {
                            fetchSection {
                                if (ctx.isMainSession) {
                                    api.mainAssistantLauncherList(mid, refresh = refreshLaunchers)
                                } else {
                                    api.assistantLauncherList(mid, refresh = refreshLaunchers)
                                }
                            }
                        }
                    }
                    val lastGoodDeferred = async {
                        val key = ctx.activeSession?.key
                        if (key == null) {
                            SectionResult.Loaded(null)
                        } else {
                            fetchSection { api.lastGoodModel(key) }
                        }
                    }
                    val rolesDeferred = async {
                        fetchRolesSection { api.modelRoles() }
                    }
                    val readinessDeferred = async {
                        if (AssistantReadinessFeature !in ctx.hubFeatures) {
                            SectionResult.Unsupported
                        } else {
                            fetchSection { api.readiness(probe = false) }
                        }
                    }
                    RefreshBundle(
                        launchers = launchersDeferred.await(),
                        lastGood = lastGoodDeferred.await(),
                        roles = rolesDeferred.await(),
                        readiness = readinessDeferred.await(),
                    )
                }

                val resolvedLaunchers = (bundle.launchers as? SectionResult.Loaded)?.value
                val desiredLauncher = pickInitialLauncher(
                    previous = state.value.assistantModels.selectedLauncherName,
                    session = ctx.activeSession,
                    launchers = resolvedLaunchers,
                )
                val modelsResult: SectionResult<LauncherModels?> =
                    if (!ctx.machineId.isNullOrBlank() && !desiredLauncher.isNullOrBlank()) {
                        fetchSection { api.launcherModels(ctx.machineId, desiredLauncher, refresh = refreshLaunchers) }
                    } else {
                        SectionResult.Loaded(null)
                    }

                synchronized(hubStorageLock) {
                    if (!isCurrentRefreshLocked(ctx.hubGen, ctx.seq)) return@synchronized
                    state.update { cur ->
                        val prev = cur.assistantModels
                        val managerChanged = prev.loadedManager != ctx.manager
                        val sessionChanged = prev.loadedSessionKey != ctx.activeSession?.key

                        val nextLaunchers = when (val r = bundle.launchers) {
                            is SectionResult.Loaded -> r.value
                            SectionResult.Unsupported -> null
                            SectionResult.Forbidden -> null
                            is SectionResult.Failed -> if (managerChanged || sessionChanged) null else prev.launcherList
                        }
                        val nextModels = when (val r = modelsResult) {
                            is SectionResult.Loaded -> r.value
                            SectionResult.Unsupported, SectionResult.Forbidden -> null
                            is SectionResult.Failed -> if (managerChanged || sessionChanged) null else prev.selectedLauncherModels
                        }
                        val nextLastGood = when (val r = bundle.lastGood) {
                            is SectionResult.Loaded -> r.value
                            SectionResult.Unsupported, SectionResult.Forbidden -> null
                            is SectionResult.Failed -> if (sessionChanged) null else prev.lastGood
                        }
                        val nextRolesSupported = when (bundle.roles) {
                            SectionResult.Unsupported -> false
                            is SectionResult.Loaded -> true
                            SectionResult.Forbidden -> true
                            is SectionResult.Failed -> prev.rolesSupported
                        }
                        val nextRolesForbidden = when (bundle.roles) {
                            SectionResult.Forbidden -> true
                            is SectionResult.Loaded, SectionResult.Unsupported -> false
                            is SectionResult.Failed -> if (managerChanged) false else prev.rolesForbidden
                        }
                        val nextRolesView = when (val r = bundle.roles) {
                            is SectionResult.Loaded -> r.value
                            SectionResult.Unsupported, SectionResult.Forbidden -> null
                            is SectionResult.Failed -> if (managerChanged) null else prev.rolesView
                        }
                        val nextReadinessSupported = when (bundle.readiness) {
                            SectionResult.Unsupported -> false
                            is SectionResult.Loaded -> true
                            SectionResult.Forbidden -> true
                            is SectionResult.Failed -> prev.readinessSupported
                        }
                        val nextReadinessForbidden = when (bundle.readiness) {
                            SectionResult.Forbidden -> true
                            is SectionResult.Loaded, SectionResult.Unsupported -> false
                            is SectionResult.Failed -> if (managerChanged) false else prev.readinessForbidden
                        }
                        val nextReadiness = when (val r = bundle.readiness) {
                            is SectionResult.Loaded -> r.value
                            SectionResult.Unsupported, SectionResult.Forbidden -> null
                            is SectionResult.Failed -> if (managerChanged) null else prev.readiness
                        }

                        val firstError = listOf(bundle.launchers, bundle.roles, bundle.readiness, bundle.lastGood, modelsResult)
                            .filterIsInstance<SectionResult.Failed>()
                            .firstOrNull()
                            ?.error
                        val classified = firstError?.let(SpatialAssistantModelsModel::classifyError)

                        cur.copy(
                            assistantModels = prev.copy(
                                hubGeneration = ctx.hubGen,
                                loadedManager = ctx.manager,
                                loadedSessionKey = ctx.activeSession?.key,
                                loadedMachineId = ctx.machineId,
                                loaded = true,
                                loading = false,
                                launcherList = nextLaunchers,
                                selectedLauncherName = desiredLauncher,
                                selectedLauncherModels = nextModels,
                                launcherModelsLoading = false,
                                lastGood = nextLastGood,
                                pendingSwitch = if (sessionChanged) null else prev.pendingSwitch,
                                rolesView = nextRolesView,
                                rolesSupported = nextRolesSupported,
                                rolesForbidden = nextRolesForbidden,
                                readiness = nextReadiness,
                                readinessSupported = nextReadinessSupported,
                                readinessForbidden = nextReadinessForbidden,
                                feedbackKind = if (preserveErrorFeedback) prev.feedbackKind else null,
                                feedbackErrorKind = if (preserveErrorFeedback) prev.feedbackErrorKind else classified?.first,
                                feedbackDetail = if (preserveErrorFeedback) prev.feedbackDetail else classified?.second,
                                feedbackNonce = if (!preserveErrorFeedback && classified != null) prev.feedbackNonce + 1L else prev.feedbackNonce,
                            ),
                        )
                    }
                }
            } catch (ce: CancellationException) {
                throw ce
            } catch (e: Throwable) {
                val (kind, detail) = SpatialAssistantModelsModel.classifyError(e)
                finishRefreshError(ctx, kind, detail, preserveErrorFeedback)
            }
        }
        synchronized(hubStorageLock) {
            if (isCurrentRefreshLocked(ctx.hubGen, ctx.seq)) {
                refreshJob = job
            }
        }
        job.invokeOnCompletion {
            synchronized(hubStorageLock) {
                if (refreshJob === job) {
                    refreshJob = null
                    if (isCurrentRefreshLocked(ctx.hubGen, ctx.seq) && state.value.assistantModels.loading) {
                        state.update { cur ->
                            cur.copy(assistantModels = cur.assistantModels.copy(loading = false))
                        }
                    }
                }
            }
        }
    }

    fun selectLauncher(
        launcherName: String,
        refresh: Boolean = false,
        expectedHubGen: Long? = null,
    ) {
        val cleanLauncher = launcherName.trim()
        if (cleanLauncher.isEmpty()) return
        val ctx = synchronized(hubStorageLock) {
            if (!matchesGenLocked(expectedHubGen)) return
            val st = state.value
            if (st.workspaceMode == WorkspaceMode.Unpaired) return
            val hubGen = currentGenLocked()
            val demoMode = st.workspaceMode == WorkspaceMode.Demo || activeDemoHubLocked() != null
            val scope = activeScopeLocked() ?: defaultScope
            val activeSession = st.activeAssistantSession
            val manager = SpatialAssistantModelsModel.normalizeManager(activeSession?.manager)
            val machineId = resolveMachineId(st, activeSession)
            val api = if (demoMode) null else resolveApiLocked(hubGen, manager)
            modelsLoadSeq++
            val seq = modelsLoadSeq
            modelsLoadJob?.cancel()
            state.update { cur ->
                val switched = cur.assistantModels.selectedLauncherName != cleanLauncher
                cur.copy(
                    assistantModels = cur.assistantModels.copy(
                        selectedLauncherName = cleanLauncher,
                        selectedLauncherModels = if (switched) null else cur.assistantModels.selectedLauncherModels,
                        launcherModelsLoading = !demoMode && !machineId.isNullOrBlank(),
                    ),
                )
            }
            RequestContext(
                hubGen = hubGen,
                seq = seq,
                scope = scope,
                demoMode = demoMode,
                manager = manager,
                activeSession = activeSession,
                isMainSession = isMainAssistantSession(st, activeSession),
                machineId = machineId,
                hubFeatures = st.hubFeatures,
                api = api,
            )
        }

        if (ctx.demoMode) {
            synchronized(hubStorageLock) {
                if (!isCurrentModelsLoadLocked(ctx.hubGen, ctx.seq)) return
                state.update { cur ->
                    cur.copy(
                        assistantModels = cur.assistantModels.copy(
                            selectedLauncherName = cleanLauncher,
                            selectedLauncherModels = SpatialAssistantModelsModel.demoLauncherModels(cleanLauncher),
                            launcherModelsLoading = false,
                        ),
                    )
                }
            }
            return
        }

        val api = ctx.api ?: return
        val mid = ctx.machineId?.takeIf(String::isNotBlank) ?: return
        val job = ctx.scope.launch {
            try {
                val models = api.launcherModels(mid, cleanLauncher, refresh = refresh)
                synchronized(hubStorageLock) {
                    if (!isCurrentModelsLoadLocked(ctx.hubGen, ctx.seq)) return@synchronized
                    state.update { cur ->
                        cur.copy(
                            assistantModels = cur.assistantModels.copy(
                                selectedLauncherName = cleanLauncher,
                                selectedLauncherModels = models,
                                launcherModelsLoading = false,
                            ),
                        )
                    }
                }
            } catch (ce: CancellationException) {
                throw ce
            } catch (e: Throwable) {
                val (kind, detail) = SpatialAssistantModelsModel.classifyError(e)
                synchronized(hubStorageLock) {
                    if (!isCurrentModelsLoadLocked(ctx.hubGen, ctx.seq)) return@synchronized
                    state.update { cur ->
                        cur.copy(
                            assistantModels = cur.assistantModels.copy(
                                launcherModelsLoading = false,
                                feedbackKind = null,
                                feedbackErrorKind = kind,
                                feedbackDetail = detail,
                                feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                            ),
                        )
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (isCurrentModelsLoadLocked(ctx.hubGen, ctx.seq)) {
                modelsLoadJob = job
            }
        }
        job.invokeOnCompletion {
            synchronized(hubStorageLock) {
                if (modelsLoadJob === job) {
                    modelsLoadJob = null
                    if (isCurrentModelsLoadLocked(ctx.hubGen, ctx.seq) && state.value.assistantModels.launcherModelsLoading) {
                        state.update { cur ->
                            cur.copy(assistantModels = cur.assistantModels.copy(launcherModelsLoading = false))
                        }
                    }
                }
            }
        }
    }

    fun applyModelPick(
        launcher: String,
        model: String?,
        effort: String?,
        expectedHubGen: Long? = null,
    ) {
        val cleanLauncher = launcher.trim()
        val cleanModel = model?.trim()?.takeIf(String::isNotEmpty)
        val cleanEffort = effort?.trim()?.takeIf(String::isNotEmpty)
        if (cleanLauncher.isEmpty() || !SpatialAssistantModelsModel.isValidProfileValue(cleanLauncher)) {
            emitValidationError(expectedHubGen, SpatialAssistantModelsErrorKind.InvalidLauncher)
            return
        }
        if (cleanModel != null && !SpatialAssistantModelsModel.isValidProfileValue(cleanModel)) {
            emitValidationError(expectedHubGen, SpatialAssistantModelsErrorKind.InvalidModel)
            return
        }

        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                val session = st.activeAssistantSession
                when {
                    session == null -> SpatialAssistantModelsErrorKind.NoActiveConversation
                    st.workspaceMode != WorkspaceMode.Demo &&
                        activeDemoHubLocked() == null &&
                        PersonaModelPanel.MODEL_PICK !in st.hubFeatures ->
                        SpatialAssistantModelsErrorKind.NotSupported
                    else -> null
                }
            },
        ) { ctx ->
            val session = ctx.activeSession ?: run {
                finishError(ctx, SpatialAssistantModelsErrorKind.NoActiveConversation, null)
                return@launchMutation
            }
            val targetLauncher = state.value.assistantModels.launcherList?.launchers
                ?.firstOrNull { it.name == cleanLauncher }
            val pick = ModelPick(
                launcher = cleanLauncher,
                model = cleanModel,
                effort = cleanEffort,
            )
            val needsSwitch = targetLauncher != null &&
                SpatialAssistantModelsModel.requiresExplicitSwitch(session, targetLauncher)

            if (needsSwitch) {
                val segmentsSupported = ctx.demoMode || PersonaModelPanel.SEGMENTS in ctx.hubFeatures
                if (!segmentsSupported) {
                    finishError(ctx, SpatialAssistantModelsErrorKind.SwitchUnsupported, null)
                    return@launchMutation
                }
                val switchState = if (ctx.demoMode) {
                    ConversationSwitchState(
                        enabled = true,
                        epoch = 1L,
                        supervisionRequired = ctx.isMainSession,
                    )
                } else {
                    val api = ctx.api ?: run {
                        finishError(ctx, SpatialAssistantModelsErrorKind.NotSupported, null)
                        return@launchMutation
                    }
                    api.conversationSwitchState(session.key)
                }
                if (switchState.supervisionRequired && !PersonaModelPanel.launcherSupervisionPolicy(targetLauncher)) {
                    finishError(ctx, SpatialAssistantModelsErrorKind.SupervisionNotAllowed, null)
                    return@launchMutation
                }
                val request = PersonaModelPanel.buildSwitchRequest(
                    session = session,
                    pick = pick,
                    state = switchState,
                    operationId = idGenerator(),
                )
                if (request == null) {
                    finishError(ctx, SpatialAssistantModelsErrorKind.SwitchUnsupported, null)
                    return@launchMutation
                }
                synchronized(hubStorageLock) {
                    if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return@synchronized
                    state.update { cur ->
                        cur.copy(
                            assistantModels = cur.assistantModels.copy(
                                busy = false,
                                pendingSwitch = SpatialPendingSwitch(
                                    sessionKey = session.key,
                                    targetPick = pick,
                                    targetLauncherTitle = targetLauncher.title,
                                    switchState = switchState,
                                    request = request,
                                ),
                                feedbackKind = null,
                                feedbackErrorKind = null,
                                feedbackDetail = null,
                            ),
                        )
                    }
                }
                return@launchMutation
            }

            if (ctx.demoMode) {
                applySessionModelPickAndFinish(
                    ctx = ctx,
                    sessionKey = session.key,
                    updatedPick = pick.copy(pinned = session.modelPick?.pinned == true),
                    notice = SpatialAssistantModelsNoticeKind.ModelPickSaved,
                )
                return@launchMutation
            }

            val api = ctx.api ?: run {
                finishError(ctx, SpatialAssistantModelsErrorKind.NotSupported, null)
                return@launchMutation
            }
            try {
                val kept = api.setModelPick(session.key, pick)
                applySessionModelPickAndFinish(
                    ctx = ctx,
                    sessionKey = session.key,
                    updatedPick = kept,
                    notice = SpatialAssistantModelsNoticeKind.ModelPickSaved,
                )
            } catch (ce: CancellationException) {
                throw ce
            } catch (e: Throwable) {
                if (SpatialAssistantModelsModel.isExplicitSwitchError(e) &&
                    PersonaModelPanel.SEGMENTS in ctx.hubFeatures
                ) {
                    val switchState = runCatching { api.conversationSwitchState(session.key) }
                        .onFailure { if (it is CancellationException) throw it }
                        .getOrNull()
                    if (switchState != null) {
                        if (switchState.supervisionRequired &&
                            targetLauncher != null &&
                            !PersonaModelPanel.launcherSupervisionPolicy(targetLauncher)
                        ) {
                            finishError(ctx, SpatialAssistantModelsErrorKind.SupervisionNotAllowed, null)
                            return@launchMutation
                        }
                        val req = PersonaModelPanel.buildSwitchRequest(
                            session = session,
                            pick = pick,
                            state = switchState,
                            operationId = idGenerator(),
                        )
                        if (req != null) {
                            synchronized(hubStorageLock) {
                                if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return@synchronized
                                state.update { cur ->
                                    cur.copy(
                                        assistantModels = cur.assistantModels.copy(
                                            busy = false,
                                            pendingSwitch = SpatialPendingSwitch(
                                                sessionKey = session.key,
                                                targetPick = pick,
                                                targetLauncherTitle = targetLauncher?.title ?: cleanLauncher,
                                                switchState = switchState,
                                                request = req,
                                            ),
                                            feedbackKind = null,
                                            feedbackErrorKind = null,
                                            feedbackDetail = null,
                                        ),
                                    )
                                }
                            }
                            return@launchMutation
                        }
                    }
                }
                throw e
            }
        }
    }

    fun confirmPendingSwitch(expectedHubGen: Long? = null) {
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                val pending = st.assistantModels.pendingSwitch
                when {
                    pending == null -> SpatialAssistantModelsErrorKind.Failed
                    st.activeAssistantSession?.key != pending.sessionKey ->
                        SpatialAssistantModelsErrorKind.Conflict
                    else -> null
                }
            },
            markSwitchSubmitting = true,
        ) { ctx ->
            val pending = state.value.assistantModels.pendingSwitch ?: run {
                finishError(ctx, SpatialAssistantModelsErrorKind.Failed, null)
                return@launchMutation
            }
            if (ctx.demoMode) {
                synchronized(hubStorageLock) {
                    if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return@synchronized
                    state.update { cur ->
                        val updatedSessions = cur.sessions.map { s ->
                            if (s.key == pending.sessionKey) {
                                s.copy(
                                    launcher = pending.targetPick.launcher,
                                    model = pending.targetPick.model ?: s.model,
                                    effort = pending.targetPick.effort ?: s.effort,
                                    modelPick = pending.targetPick,
                                )
                            } else {
                                s
                            }
                        }
                        cur.copy(
                            sessions = updatedSessions,
                            assistantModels = cur.assistantModels.copy(
                                busy = false,
                                switchSubmitting = false,
                                pendingSwitch = null,
                                selectedLauncherName = pending.targetPick.launcher,
                                selectedLauncherModels = SpatialAssistantModelsModel.demoLauncherModels(
                                    pending.targetPick.launcher,
                                ),
                                feedbackKind = SpatialAssistantModelsNoticeKind.SwitchSubmitted,
                                feedbackErrorKind = null,
                                feedbackDetail = null,
                                feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                            ),
                        )
                    }
                }
                return@launchMutation
            }

            val api = ctx.api ?: run {
                finishError(ctx, SpatialAssistantModelsErrorKind.NotSupported, null)
                return@launchMutation
            }
            try {
                api.submitConversationSwitch(pending.sessionKey, pending.request)
                synchronized(hubStorageLock) {
                    if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return@synchronized
                    state.update { cur ->
                        cur.copy(
                            assistantModels = cur.assistantModels.copy(
                                busy = false,
                                switchSubmitting = false,
                                pendingSwitch = null,
                                feedbackKind = SpatialAssistantModelsNoticeKind.SwitchSubmitted,
                                feedbackErrorKind = null,
                                feedbackDetail = null,
                                feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                            ),
                        )
                    }
                }
            } catch (ce: CancellationException) {
                throw ce
            } catch (e: Throwable) {
                // Retryable / uncertain failure preserves `pendingSwitch` with identical operationId & expectedEpoch!
                val keepPending = SpatialAssistantModelsModel.isRetryableSwitchError(e)
                val (kind, detail) = SpatialAssistantModelsModel.classifyError(e)
                synchronized(hubStorageLock) {
                    if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return@synchronized
                    state.update { cur ->
                        cur.copy(
                            assistantModels = cur.assistantModels.copy(
                                busy = false,
                                switchSubmitting = false,
                                pendingSwitch = if (keepPending) cur.assistantModels.pendingSwitch else null,
                                feedbackKind = null,
                                feedbackErrorKind = kind,
                                feedbackDetail = detail,
                                feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                            ),
                        )
                    }
                }
            }
        }
    }

    fun toggleModelPickPinned(
        pinned: Boolean,
        expectedHubGen: Long? = null,
    ) {
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                val session = st.activeAssistantSession
                when {
                    session == null -> SpatialAssistantModelsErrorKind.NoActiveConversation
                    session.modelPick?.launcher.isNullOrBlank() -> SpatialAssistantModelsErrorKind.Refused
                    st.workspaceMode != WorkspaceMode.Demo &&
                        activeDemoHubLocked() == null &&
                        PersonaModelPanel.PICK_PIN !in st.hubFeatures ->
                        SpatialAssistantModelsErrorKind.NotSupported
                    else -> null
                }
            },
        ) { ctx ->
            val session = ctx.activeSession ?: run {
                finishError(ctx, SpatialAssistantModelsErrorKind.NoActiveConversation, null)
                return@launchMutation
            }
            val notice = if (pinned) {
                SpatialAssistantModelsNoticeKind.ModelPickPinned
            } else {
                SpatialAssistantModelsNoticeKind.ModelPickUnpinned
            }
            if (ctx.demoMode) {
                val updated = session.modelPick?.copy(pinned = pinned) ?: run {
                    finishError(ctx, SpatialAssistantModelsErrorKind.Refused, null)
                    return@launchMutation
                }
                applySessionModelPickAndFinish(ctx, session.key, updated, notice)
                return@launchMutation
            }
            val api = ctx.api ?: run {
                finishError(ctx, SpatialAssistantModelsErrorKind.NotSupported, null)
                return@launchMutation
            }
            val kept = api.setModelPickPinned(session.key, pinned)
            applySessionModelPickAndFinish(ctx, session.key, kept, notice)
        }
    }

    fun clearModelPick(expectedHubGen: Long? = null) {
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                val session = st.activeAssistantSession
                when {
                    session == null -> SpatialAssistantModelsErrorKind.NoActiveConversation
                    st.workspaceMode != WorkspaceMode.Demo &&
                        activeDemoHubLocked() == null &&
                        PersonaModelPanel.MODEL_PICK !in st.hubFeatures ->
                        SpatialAssistantModelsErrorKind.NotSupported
                    else -> null
                }
            },
        ) { ctx ->
            val session = ctx.activeSession ?: run {
                finishError(ctx, SpatialAssistantModelsErrorKind.NoActiveConversation, null)
                return@launchMutation
            }
            if (ctx.demoMode) {
                applySessionModelPickAndFinish(ctx, session.key, null, SpatialAssistantModelsNoticeKind.ModelPickCleared)
                return@launchMutation
            }
            val api = ctx.api ?: run {
                finishError(ctx, SpatialAssistantModelsErrorKind.NotSupported, null)
                return@launchMutation
            }
            api.clearModelPick(session.key)
            applySessionModelPickAndFinish(ctx, session.key, null, SpatialAssistantModelsNoticeKind.ModelPickCleared)
        }
    }

    fun restoreLastGoodModel(expectedHubGen: Long? = null) {
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                val session = st.activeAssistantSession
                when {
                    session == null -> SpatialAssistantModelsErrorKind.NoActiveConversation
                    st.assistantModels.lastGood == null -> SpatialAssistantModelsErrorKind.NoLastGood
                    else -> null
                }
            },
        ) { ctx ->
            val session = ctx.activeSession ?: run {
                finishError(ctx, SpatialAssistantModelsErrorKind.NoActiveConversation, null)
                return@launchMutation
            }
            if (ctx.demoMode) {
                val lg = state.value.assistantModels.lastGood ?: run {
                    finishError(ctx, SpatialAssistantModelsErrorKind.NoLastGood, null)
                    return@launchMutation
                }
                val restoredPick = ModelPick(
                    launcher = lg.launcher.ifBlank { session.launcher ?: "claude" },
                    model = lg.spec.model,
                    effort = lg.spec.effort,
                    runtime = lg.spec.runtime,
                    channel = lg.spec.channel,
                )
                applySessionModelPickAndFinish(
                    ctx = ctx,
                    sessionKey = session.key,
                    updatedPick = restoredPick,
                    notice = SpatialAssistantModelsNoticeKind.LastGoodRestored,
                )
                return@launchMutation
            }
            val api = ctx.api ?: run {
                finishError(ctx, SpatialAssistantModelsErrorKind.NotSupported, null)
                return@launchMutation
            }
            val restored = api.restoreLastGoodModel(session.key)
            if (restored == null || !restored.ok) {
                finishError(ctx, SpatialAssistantModelsErrorKind.NoLastGood, null)
                return@launchMutation
            }
            synchronized(hubStorageLock) {
                if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return@synchronized
                state.update { cur ->
                    val updatedSessions = if (restored.modelPick != null) {
                        cur.sessions.map { s ->
                            if (s.key == session.key) s.copy(modelPick = restored.modelPick) else s
                        }
                    } else {
                        cur.sessions
                    }
                    cur.copy(
                        sessions = updatedSessions,
                        assistantModels = cur.assistantModels.copy(
                            busy = false,
                            lastGood = restored.lastGood ?: cur.assistantModels.lastGood,
                            selectedLauncherName = restored.modelPick?.launcher?.takeIf(String::isNotBlank)
                                ?: cur.assistantModels.selectedLauncherName,
                            feedbackKind = SpatialAssistantModelsNoticeKind.LastGoodRestored,
                            feedbackErrorKind = null,
                            feedbackDetail = null,
                            feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                        ),
                    )
                }
            }
        }
    }

    fun saveModelRole(
        existingId: String?,
        draft: SpatialModelRoleDraft,
        expectedHubGen: Long? = null,
    ) {
        val currentView = synchronized(hubStorageLock) {
            if (!matchesGenLocked(expectedHubGen)) return
            state.value.assistantModels.rolesView
        }
        if (currentView == null) {
            emitValidationError(expectedHubGen, SpatialAssistantModelsErrorKind.RolesUnavailable)
            return
        }
        val validated = SpatialAssistantModelsModel.validateRoleDraft(currentView, existingId, draft)
        if (validated is ModelRoleDraftValidation.Invalid) {
            emitValidationError(expectedHubGen, validated.error)
            return
        }
        val valid = validated as ModelRoleDraftValidation.Valid

        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                when {
                    st.assistantModels.rolesForbidden -> SpatialAssistantModelsErrorKind.Forbidden
                    !st.assistantModels.rolesSupported || st.assistantModels.rolesView == null ->
                        SpatialAssistantModelsErrorKind.RolesUnavailable
                    else -> null
                }
            },
        ) { ctx ->
            if (ctx.demoMode) {
                synchronized(hubStorageLock) {
                    if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return@synchronized
                    state.update { cur ->
                        val prev = cur.assistantModels.rolesView ?: ModelRolesView()
                        val mutable = prev.roles.toMutableMap()
                        val prevId = valid.input.previousId
                        if (prevId != null && prevId != valid.id) {
                            mutable.remove(prevId)
                        }
                        val isSys = valid.id == SUPERVISE_ROLE
                        val oldRole = mutable[valid.id]
                        mutable[valid.id] = ModelRole(
                            tier = valid.input.tier,
                            builtIn = oldRole?.builtIn == true || isSys,
                            inherit = isSys && valid.input.inherit,
                            roleKind = if (isSys) "system" else "worker",
                            resolved = if (isSys && valid.input.inherit) {
                                ResolvedBinding(provider = "claude", model = "claude-opus-4-6", effort = "high")
                            } else {
                                ResolvedBinding(
                                    provider = valid.input.tier.launcher,
                                    model = valid.input.tier.model,
                                    effort = valid.input.tier.effort,
                                )
                            },
                        )
                        val nextDefault = when {
                            valid.input.default == true -> valid.id
                            valid.input.default == false && prev.defaultRole == valid.id -> null
                            prevId != null && prev.defaultRole == prevId -> valid.id
                            else -> prev.defaultRole
                        }
                        val updatedView = prev.copy(
                            revision = prev.revision + 1L,
                            roles = mutable,
                            defaultRole = nextDefault,
                            effectiveDefaultRole = nextDefault ?: "",
                        )
                        cur.copy(
                            assistantModels = cur.assistantModels.copy(
                                busy = false,
                                rolesView = updatedView,
                                feedbackKind = SpatialAssistantModelsNoticeKind.RoleSaved,
                                feedbackErrorKind = null,
                                feedbackDetail = null,
                                feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                            ),
                        )
                    }
                }
                return@launchMutation
            }

            val api = ctx.api ?: run {
                finishError(ctx, SpatialAssistantModelsErrorKind.RolesUnavailable, null)
                return@launchMutation
            }
            when (val result = api.saveModelRole(valid.id, valid.input)) {
                is ModelRoleSave.Saved -> {
                    synchronized(hubStorageLock) {
                        if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return@synchronized
                        state.update { cur ->
                            cur.copy(
                                assistantModels = cur.assistantModels.copy(
                                    busy = false,
                                    rolesView = result.view,
                                    rolesSupported = true,
                                    rolesForbidden = false,
                                    feedbackKind = SpatialAssistantModelsNoticeKind.RoleSaved,
                                    feedbackErrorKind = null,
                                    feedbackDetail = null,
                                    feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                                ),
                            )
                        }
                    }
                }
                ModelRoleSave.Conflict -> {
                    finishErrorAndRefreshRoles(ctx, SpatialAssistantModelsErrorKind.Conflict, null)
                }
            }
        }
    }

    fun deleteModelRole(
        roleId: String,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = roleId.trim()
        if (cleanId.isEmpty() || cleanId == SUPERVISE_ROLE) {
            emitValidationError(expectedHubGen, SpatialAssistantModelsErrorKind.SystemRoleConstraint)
            return
        }
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                val view = st.assistantModels.rolesView
                val target = view?.roles?.get(cleanId)
                when {
                    st.assistantModels.rolesForbidden -> SpatialAssistantModelsErrorKind.Forbidden
                    !st.assistantModels.rolesSupported || view == null ->
                        SpatialAssistantModelsErrorKind.RolesUnavailable
                    target == null -> SpatialAssistantModelsErrorKind.Conflict
                    target.isSystem(cleanId) -> SpatialAssistantModelsErrorKind.SystemRoleConstraint
                    else -> null
                }
            },
        ) { ctx ->
            val currentView = state.value.assistantModels.rolesView ?: run {
                finishError(ctx, SpatialAssistantModelsErrorKind.RolesUnavailable, null)
                return@launchMutation
            }
            if (ctx.demoMode) {
                synchronized(hubStorageLock) {
                    if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return@synchronized
                    state.update { cur ->
                        val prev = cur.assistantModels.rolesView ?: return@update cur
                        val nextRoles = prev.roles - cleanId
                        val nextDefault = if (prev.defaultRole == cleanId) null else prev.defaultRole
                        cur.copy(
                            assistantModels = cur.assistantModels.copy(
                                busy = false,
                                rolesView = prev.copy(
                                    revision = prev.revision + 1L,
                                    roles = nextRoles,
                                    defaultRole = nextDefault,
                                    effectiveDefaultRole = nextDefault ?: "",
                                ),
                                feedbackKind = SpatialAssistantModelsNoticeKind.RoleDeleted,
                                feedbackErrorKind = null,
                                feedbackDetail = null,
                                feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                            ),
                        )
                    }
                }
                return@launchMutation
            }
            val api = ctx.api ?: run {
                finishError(ctx, SpatialAssistantModelsErrorKind.RolesUnavailable, null)
                return@launchMutation
            }
            when (val result = api.deleteModelRole(cleanId, currentView.revision)) {
                is ModelRoleSave.Saved -> {
                    synchronized(hubStorageLock) {
                        if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return@synchronized
                        state.update { cur ->
                            cur.copy(
                                assistantModels = cur.assistantModels.copy(
                                    busy = false,
                                    rolesView = result.view,
                                    feedbackKind = SpatialAssistantModelsNoticeKind.RoleDeleted,
                                    feedbackErrorKind = null,
                                    feedbackDetail = null,
                                    feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                                ),
                            )
                        }
                    }
                }
                ModelRoleSave.Conflict -> {
                    finishErrorAndRefreshRoles(ctx, SpatialAssistantModelsErrorKind.Conflict, null)
                }
            }
        }
    }

    fun probeReadiness(expectedHubGen: Long? = null) {
        val ctx = synchronized(hubStorageLock) {
            if (!matchesGenLocked(expectedHubGen)) return
            val st = state.value
            if (st.workspaceMode == WorkspaceMode.Unpaired) return
            if (st.assistantModels.readinessProbing) return
            val hubGen = currentGenLocked()
            val demoMode = st.workspaceMode == WorkspaceMode.Demo || activeDemoHubLocked() != null
            if (!demoMode && AssistantReadinessFeature !in st.hubFeatures) {
                emitValidationErrorLocked(SpatialAssistantModelsErrorKind.ReadinessUnavailable)
                return
            }
            val scope = activeScopeLocked() ?: defaultScope
            val activeSession = st.activeAssistantSession
            val manager = SpatialAssistantModelsModel.normalizeManager(activeSession?.manager)
            val api = if (demoMode) null else resolveApiLocked(hubGen, manager)
            probeSeq++
            val seq = probeSeq
            probeJob?.cancel()
            state.update { cur ->
                cur.copy(
                    assistantModels = cur.assistantModels.copy(
                        readinessProbing = true,
                        feedbackKind = null,
                        feedbackErrorKind = null,
                        feedbackDetail = null,
                    ),
                )
            }
            RequestContext(
                hubGen = hubGen,
                seq = seq,
                scope = scope,
                demoMode = demoMode,
                manager = manager,
                activeSession = activeSession,
                isMainSession = isMainAssistantSession(st, activeSession),
                machineId = resolveMachineId(st, activeSession),
                hubFeatures = st.hubFeatures,
                api = api,
            )
        }

        val job = ctx.scope.launch {
            if (ctx.demoMode) {
                synchronized(hubStorageLock) {
                    if (!isCurrentProbeLocked(ctx.hubGen, ctx.seq)) return@synchronized
                    state.update { cur ->
                        val prev = cur.assistantModels.readiness ?: AssistantReadiness()
                        val updated = prev.copy(
                            probe = ReadinessProbe(
                                ok = true,
                                agent = prev.launcher.ifBlank { "claude" },
                                model = cur.activeAssistantSession?.modelPick?.model
                                    ?: cur.activeAssistantSession?.model
                                    ?: "claude-opus-4-6",
                                answer = "ok",
                                millis = 520L,
                            ),
                            checkedAt = nowIsoProvider(),
                        )
                        cur.copy(
                            assistantModels = cur.assistantModels.copy(
                                readinessProbing = false,
                                readiness = updated,
                                readinessSupported = true,
                                feedbackKind = SpatialAssistantModelsNoticeKind.ReadinessProbed,
                                feedbackErrorKind = null,
                                feedbackDetail = null,
                                feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                            ),
                        )
                    }
                }
                return@launch
            }

            val api = ctx.api
            if (api == null) {
                finishProbeError(ctx, SpatialAssistantModelsErrorKind.ReadinessUnavailable, null)
                return@launch
            }
            try {
                val probed = api.readiness(probe = true)
                synchronized(hubStorageLock) {
                    if (!isCurrentProbeLocked(ctx.hubGen, ctx.seq)) return@synchronized
                    state.update { cur ->
                        cur.copy(
                            assistantModels = cur.assistantModels.copy(
                                readinessProbing = false,
                                readiness = probed,
                                readinessSupported = true,
                                feedbackKind = SpatialAssistantModelsNoticeKind.ReadinessProbed,
                                feedbackErrorKind = null,
                                feedbackDetail = null,
                                feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                            ),
                        )
                    }
                }
            } catch (ce: CancellationException) {
                throw ce
            } catch (e: Throwable) {
                val (kind, detail) = SpatialAssistantModelsModel.classifyError(e)
                val mapped = if (kind == SpatialAssistantModelsErrorKind.NotSupported) {
                    SpatialAssistantModelsErrorKind.ReadinessUnavailable
                } else {
                    kind
                }
                finishProbeError(ctx, mapped, detail)
            }
        }
        synchronized(hubStorageLock) {
            if (isCurrentProbeLocked(ctx.hubGen, ctx.seq)) {
                probeJob = job
            }
        }
        job.invokeOnCompletion {
            synchronized(hubStorageLock) {
                if (probeJob === job) {
                    probeJob = null
                    if (isCurrentProbeLocked(ctx.hubGen, ctx.seq) && state.value.assistantModels.readinessProbing) {
                        state.update { cur ->
                            cur.copy(assistantModels = cur.assistantModels.copy(readinessProbing = false))
                        }
                    }
                }
            }
        }
    }

    fun setReadinessDismissed(
        dismissed: Boolean,
        expectedHubGen: Long? = null,
    ) {
        launchMutation(
            expectedHubGen = expectedHubGen,
            precondition = { st ->
                val demo = st.workspaceMode == WorkspaceMode.Demo || activeDemoHubLocked() != null
                when {
                    !demo && (AssistantReadinessFeature !in st.hubFeatures || !st.assistantModels.readinessSupported) ->
                        SpatialAssistantModelsErrorKind.ReadinessUnavailable
                    else -> null
                }
            },
        ) { ctx ->
            val notice = if (dismissed) {
                SpatialAssistantModelsNoticeKind.ReadinessDismissed
            } else {
                SpatialAssistantModelsNoticeKind.ReadinessRestored
            }
            if (!ctx.demoMode) {
                val api = ctx.api ?: run {
                    finishError(ctx, SpatialAssistantModelsErrorKind.ReadinessUnavailable, null)
                    return@launchMutation
                }
                api.dismissReadiness(dismissed)
            }
            synchronized(hubStorageLock) {
                if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return@synchronized
                state.update { cur ->
                    cur.copy(
                        assistantModels = cur.assistantModels.copy(
                            busy = false,
                            readiness = cur.assistantModels.readiness?.copy(dismissed = dismissed),
                            feedbackKind = notice,
                            feedbackErrorKind = null,
                            feedbackDetail = null,
                            feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                        ),
                    )
                }
            }
        }
    }

    private fun launchMutation(
        expectedHubGen: Long?,
        precondition: (SpatialUiState) -> SpatialAssistantModelsErrorKind?,
        markSwitchSubmitting: Boolean = false,
        block: suspend (RequestContext) -> Unit,
    ) {
        val ctx = synchronized(hubStorageLock) {
            if (!matchesGenLocked(expectedHubGen)) return
            val st = state.value
            if (st.workspaceMode == WorkspaceMode.Unpaired) return
            if (st.assistantModels.busy) return
            val preconditionError = precondition(st)
            if (preconditionError != null) {
                emitValidationErrorLocked(preconditionError)
                return
            }
            val hubGen = currentGenLocked()
            val demoMode = st.workspaceMode == WorkspaceMode.Demo || activeDemoHubLocked() != null
            val scope = activeScopeLocked() ?: defaultScope
            val activeSession = st.activeAssistantSession
            val manager = SpatialAssistantModelsModel.normalizeManager(activeSession?.manager)
            val api = if (demoMode) null else resolveApiLocked(hubGen, manager)
            mutationSeq++
            val seq = mutationSeq
            mutationJob?.cancel()
            state.update { cur ->
                cur.copy(
                    assistantModels = cur.assistantModels.copy(
                        busy = true,
                        switchSubmitting = markSwitchSubmitting,
                        feedbackKind = null,
                        feedbackErrorKind = null,
                        feedbackDetail = null,
                    ),
                )
            }
            RequestContext(
                hubGen = hubGen,
                seq = seq,
                scope = scope,
                demoMode = demoMode,
                manager = manager,
                activeSession = activeSession,
                isMainSession = isMainAssistantSession(st, activeSession),
                machineId = resolveMachineId(st, activeSession),
                hubFeatures = st.hubFeatures,
                api = api,
            )
        }

        val job = ctx.scope.launch {
            try {
                block(ctx)
            } catch (ce: CancellationException) {
                throw ce
            } catch (e: Throwable) {
                val (kind, detail) = SpatialAssistantModelsModel.classifyError(e)
                finishError(ctx, kind, detail)
            }
        }
        synchronized(hubStorageLock) {
            if (isCurrentMutationLocked(ctx.hubGen, ctx.seq)) {
                mutationJob = job
            }
        }
        job.invokeOnCompletion {
            synchronized(hubStorageLock) {
                if (mutationJob === job) {
                    mutationJob = null
                    if (isCurrentMutationLocked(ctx.hubGen, ctx.seq) &&
                        (state.value.assistantModels.busy || state.value.assistantModels.switchSubmitting)
                    ) {
                        state.update { cur ->
                            cur.copy(
                                assistantModels = cur.assistantModels.copy(
                                    busy = false,
                                    switchSubmitting = false,
                                ),
                            )
                        }
                    }
                }
            }
        }
    }

    private fun applySessionModelPickAndFinish(
        ctx: RequestContext,
        sessionKey: SessionKey,
        updatedPick: ModelPick?,
        notice: SpatialAssistantModelsNoticeKind,
    ) {
        synchronized(hubStorageLock) {
            if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return
            state.update { cur ->
                val updatedSessions = cur.sessions.map { s ->
                    if (s.key == sessionKey) s.copy(modelPick = updatedPick) else s
                }
                cur.copy(
                    sessions = updatedSessions,
                    assistantModels = cur.assistantModels.copy(
                        busy = false,
                        switchSubmitting = false,
                        pendingSwitch = null,
                        selectedLauncherName = updatedPick?.launcher?.takeIf(String::isNotBlank)
                            ?: cur.assistantModels.selectedLauncherName,
                        feedbackKind = notice,
                        feedbackErrorKind = null,
                        feedbackDetail = null,
                        feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                    ),
                )
            }
        }
    }

    private suspend fun finishErrorAndRefreshRoles(
        ctx: RequestContext,
        kind: SpatialAssistantModelsErrorKind,
        detail: String?,
    ) {
        val refreshed = ctx.api?.let { api ->
            runCatching { api.modelRoles() }
                .onFailure { if (it is CancellationException) throw it }
                .getOrNull()
        }
        synchronized(hubStorageLock) {
            if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return
            state.update { cur ->
                cur.copy(
                    assistantModels = cur.assistantModels.copy(
                        busy = false,
                        switchSubmitting = false,
                        rolesView = refreshed ?: cur.assistantModels.rolesView,
                        feedbackKind = null,
                        feedbackErrorKind = kind,
                        feedbackDetail = detail,
                        feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                    ),
                )
            }
        }
    }

    private fun finishError(
        ctx: RequestContext,
        kind: SpatialAssistantModelsErrorKind,
        detail: String?,
    ) {
        synchronized(hubStorageLock) {
            if (!isCurrentMutationLocked(ctx.hubGen, ctx.seq)) return
            state.update { cur ->
                cur.copy(
                    assistantModels = cur.assistantModels.copy(
                        busy = false,
                        switchSubmitting = false,
                        feedbackKind = null,
                        feedbackErrorKind = kind,
                        feedbackDetail = detail,
                        feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                    ),
                )
            }
        }
    }

    private fun finishRefreshError(
        ctx: RequestContext,
        kind: SpatialAssistantModelsErrorKind,
        detail: String?,
        preserveErrorFeedback: Boolean,
    ) {
        synchronized(hubStorageLock) {
            if (!isCurrentRefreshLocked(ctx.hubGen, ctx.seq)) return
            state.update { cur ->
                cur.copy(
                    assistantModels = cur.assistantModels.copy(
                        loading = false,
                        feedbackKind = if (preserveErrorFeedback) cur.assistantModels.feedbackKind else null,
                        feedbackErrorKind = if (preserveErrorFeedback) cur.assistantModels.feedbackErrorKind else kind,
                        feedbackDetail = if (preserveErrorFeedback) cur.assistantModels.feedbackDetail else detail,
                        feedbackNonce = if (preserveErrorFeedback) cur.assistantModels.feedbackNonce else cur.assistantModels.feedbackNonce + 1L,
                    ),
                )
            }
        }
    }

    private fun finishProbeError(
        ctx: RequestContext,
        kind: SpatialAssistantModelsErrorKind,
        detail: String?,
    ) {
        synchronized(hubStorageLock) {
            if (!isCurrentProbeLocked(ctx.hubGen, ctx.seq)) return
            state.update { cur ->
                cur.copy(
                    assistantModels = cur.assistantModels.copy(
                        readinessProbing = false,
                        readinessSupported = if (kind == SpatialAssistantModelsErrorKind.ReadinessUnavailable) false else cur.assistantModels.readinessSupported,
                        feedbackKind = null,
                        feedbackErrorKind = kind,
                        feedbackDetail = detail,
                        feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                    ),
                )
            }
        }
    }

    private fun emitValidationError(expectedHubGen: Long?, kind: SpatialAssistantModelsErrorKind) {
        synchronized(hubStorageLock) {
            if (!matchesGenLocked(expectedHubGen)) return
            emitValidationErrorLocked(kind)
        }
    }

    private fun emitValidationErrorLocked(kind: SpatialAssistantModelsErrorKind) {
        state.update { cur ->
            cur.copy(
                assistantModels = cur.assistantModels.copy(
                    feedbackKind = null,
                    feedbackErrorKind = kind,
                    feedbackDetail = null,
                    feedbackNonce = cur.assistantModels.feedbackNonce + 1L,
                ),
            )
        }
    }

    private suspend fun <T> fetchSection(block: suspend () -> T): SectionResult<T> = try {
        SectionResult.Loaded(block())
    } catch (ce: CancellationException) {
        throw ce
    } catch (_: UnsupportedOperationException) {
        SectionResult.Unsupported
    } catch (f: HubFailure) {
        when (f.status) {
            403 -> SectionResult.Forbidden
            404, 405, 501 -> SectionResult.Unsupported
            else -> SectionResult.Failed(f)
        }
    } catch (e: Throwable) {
        SectionResult.Failed(e)
    }

    private suspend fun fetchRolesSection(block: suspend () -> ModelRolesView): SectionResult<ModelRolesView> = try {
        SectionResult.Loaded(block())
    } catch (ce: CancellationException) {
        throw ce
    } catch (_: ModelRolesUnavailable) {
        SectionResult.Unsupported
    } catch (_: UnsupportedOperationException) {
        SectionResult.Unsupported
    } catch (f: HubFailure) {
        when (f.status) {
            403 -> SectionResult.Forbidden
            404, 405, 501 -> SectionResult.Unsupported
            409 -> SectionResult.Unsupported // hub answers 409 when collaboration roles are disabled
            else -> SectionResult.Failed(f)
        }
    } catch (e: Throwable) {
        SectionResult.Failed(e)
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

    private fun resolveMachineId(st: SpatialUiState, activeSession: Session?): String? =
        activeSession?.machineId?.takeIf(String::isNotBlank)
            ?: st.machines.firstOrNull { it.online }?.id
            ?: st.machines.firstOrNull()?.id

    private fun isMainAssistantSession(st: SpatialUiState, activeSession: Session?): Boolean {
        val session = activeSession ?: return true
        val mainId = st.mainAssistantSessionId?.takeIf(String::isNotBlank) ?: return false
        return session.sessionId == mainId
    }

    private fun pickInitialLauncher(
        previous: String?,
        session: Session?,
        launchers: AssistantLaunchers?,
    ): String? {
        val offered = launchers?.launchers.orEmpty().map { it.name }.toSet()
        val candidates = listOfNotNull(
            previous?.takeIf(String::isNotBlank),
            session?.modelPick?.launcher?.takeIf(String::isNotBlank),
            session?.launcher?.takeIf(String::isNotBlank),
            launchers?.default?.provider?.takeIf(String::isNotBlank),
            launchers?.launchers?.firstOrNull()?.name,
        )
        return candidates.firstOrNull { offered.isEmpty() || it in offered }
            ?: launchers?.launchers?.firstOrNull()?.name
    }

    private fun matchesGenLocked(expectedHubGen: Long?): Boolean =
        expectedHubGen == null || expectedHubGen == currentGenLocked()

    private fun isCurrentRefreshLocked(hubGen: Long, seq: Long): Boolean =
        hubGen == currentGenLocked() && seq == refreshSeq

    private fun isCurrentModelsLoadLocked(hubGen: Long, seq: Long): Boolean =
        hubGen == currentGenLocked() && seq == modelsLoadSeq

    private fun isCurrentMutationLocked(hubGen: Long, seq: Long): Boolean =
        hubGen == currentGenLocked() && seq == mutationSeq

    private fun isCurrentProbeLocked(hubGen: Long, seq: Long): Boolean =
        hubGen == currentGenLocked() && seq == probeSeq

    private data class RefreshBundle(
        val launchers: SectionResult<AssistantLaunchers?>,
        val lastGood: SectionResult<LastGoodSpec?>,
        val roles: SectionResult<ModelRolesView>,
        val readiness: SectionResult<AssistantReadiness>,
    )
}
