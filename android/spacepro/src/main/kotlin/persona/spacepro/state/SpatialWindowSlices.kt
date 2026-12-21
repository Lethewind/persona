package persona.spacepro.state

import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.Machine
import persona.core.contracts.MetricSample
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.Todo
import persona.spacepro.photo.PendingPhoto
import persona.spacepro.photo.PhotoFailure
import persona.spacepro.voice.VoiceOrbState as RecognitionState

/**
 * Narrow immutable projections for Space Pro companion windows (Wave 3).
 *
 * Companion windows collect `controller.state.map(::slice).distinctUntilChanged()` so high-frequency
 * terminal frames (15–30 Hz), composer keystrokes, or unrelated session updates never trigger recomposition
 * across sibling spatial windows.
 */
internal data class OverviewWindowSlice(
    val connected: Boolean,
    val machines: List<Machine>,
    /** 0-based indices of open to-dos currently in [TodoState.FollowUp], isolating Overview from unrelated session churn. */
    val openTodoFollowUpIndices: Set<Int> = emptySet(),
    val todos: List<Todo>,
    val tokenUsage: TokenUsageSummary,
    val machineLoads: Map<String, MetricSample>,
    val machineMetrics: Map<String, persona.core.contracts.MachineMetrics> = emptyMap(),
    val metricsUnsupported: Boolean = false,
    val needsYouCount: Int,
    val loading: Boolean,
    val selectedLanguageTag: String,
    val overviewFocusEpoch: Long = 0L,
    val focusExcluded: Boolean = false,
)

internal fun SpatialUiState.toOverviewWindowSlice(): OverviewWindowSlice =
    toOverviewWindowSlice(launchFocusEpoch = null)

internal fun SpatialUiState.toOverviewWindowSlice(launchFocusEpoch: Long?): OverviewWindowSlice {
    val excluded = overviewExcludedByFocus || (launchFocusEpoch != null && launchFocusEpoch < overviewFocusEpoch)
    return OverviewWindowSlice(
        connected = !excluded && workspaceMode != WorkspaceMode.Unpaired,
        machines = if (excluded) emptyList() else deduplicatedMachines,
        openTodoFollowUpIndices = if (excluded) emptySet() else openTodoFollowUpIndices,
        todos = if (excluded) emptyList() else hubParity.todos,
        tokenUsage = if (excluded) TokenUsageSummary() else hubParity.tokenUsage,
        machineLoads = if (excluded || machineTelemetry.metricsUnsupported) emptyMap() else hubParity.machineLoads,
        machineMetrics = if (excluded || machineTelemetry.metricsUnsupported) emptyMap() else hubParity.machineMetrics,
        metricsUnsupported = !excluded && machineTelemetry.metricsUnsupported,
        needsYouCount = if (excluded) 0 else needsYouCount,
        loading = !excluded && hubParity.loading,
        selectedLanguageTag = selectedLanguageTag,
        overviewFocusEpoch = overviewFocusEpoch,
        focusExcluded = excluded,
    )
}

internal data class RemoteScreenWindowSlice(
    val target: RemoteScreenTarget?,
    val hasCredentials: Boolean,
    val machinesEmpty: Boolean,
    val boundMachineOffline: Boolean = false,
    val selectedLanguageTag: String,
    val workspaceMode: WorkspaceMode = WorkspaceMode.Unpaired,
    val hubGeneration: Long = 0L,
    val demoSessionGens: Set<Long> = emptySet(),
    val remoteScreenFocusEpoch: Long = 0L,
    val remoteScreenRouteEpoch: Long = 0L,
    val focusExcluded: Boolean = false,
)

internal fun SpatialUiState.toRemoteScreenWindowSlice(
    boundMachineId: String?,
    launchFocusEpoch: Long? = null,
): RemoteScreenWindowSlice {
    val demo = workspaceMode == WorkspaceMode.Demo || remoteScreenCredentials?.demoMode == true
    val effectiveMachineId = boundMachineId ?: activeRemoteScreenMachineId
    val listedMachine = effectiveMachineId?.let { id -> machineById[id] }
    val offline = listedMachine != null && !demo && !listedMachine.online
    val excluded = launchFocusEpoch != null && launchFocusEpoch < remoteScreenFocusEpoch
    return RemoteScreenWindowSlice(
        target = if (excluded) null else if (boundMachineId != null) remoteScreenTargetFor(boundMachineId) else remoteScreenTarget,
        hasCredentials = remoteScreenCredentials != null,
        machinesEmpty = machines.isEmpty(),
        boundMachineOffline = offline,
        selectedLanguageTag = selectedLanguageTag,
        workspaceMode = workspaceMode,
        hubGeneration = machineTelemetry.hubGeneration,
        demoSessionGens = demoSessionGens,
        remoteScreenFocusEpoch = remoteScreenFocusEpoch,
        remoteScreenRouteEpoch = remoteScreenRouteEpoch,
        focusExcluded = excluded,
    )
}

internal data class VoiceOrbWindowSlice(
    val voiceState: VoiceOrbState,
    val voiceOrb: RecognitionState,
    val selectedLanguageTag: String,
)

internal fun SpatialUiState.toVoiceOrbWindowSlice(): VoiceOrbWindowSlice =
    if (activeDictationSessionKey != null) {
        // Inline composer dictation belongs exclusively to its session composer; never expose its transcript to the Orb.
        VoiceOrbWindowSlice(
            voiceState = VoiceOrbState(),
            voiceOrb = RecognitionState.Idle,
            selectedLanguageTag = selectedLanguageTag,
        )
    } else {
        VoiceOrbWindowSlice(
            voiceState = voiceState,
            voiceOrb = voiceOrb,
            selectedLanguageTag = selectedLanguageTag,
        )
    }

/**
 * Strictly session-scoped projection for a single detached Agent window (`persona_agent_window`).
 * Changes in any other session's terminal output, items, drafts, photos, or hub parity leave this slice equal.
 */
internal data class DetachedAgentWindowSlice(
    val targetKey: SessionKey?,
    val workspaceMode: WorkspaceMode,
    val selectedLanguageTag: String,
    val hubFeatures: Set<String>,
    val hubGeneration: Long = 0L,
    val demoSessionGens: Set<Long> = emptySet(),
    val detachedFocusEpoch: Long = 0L,
    val focusExcluded: Boolean = false,
    val session: Session?,
    val computer: Machine?,
    val bannerNotice: String?,
    val approvalReceipt: SpatialApprovalReceipt?,
    val pendingForSession: List<Interaction>,
    val reviewedPlanIds: Set<String>,
    val resolvingInteractionIds: Set<String>,
    val interactionAckResetGenerations: Map<String, Int>,
    val sessionReview: SpatialSessionReviewState?,
    val items: List<Item>,
    val itemsLoad: SessionItemsLoadState?,
    val optimisticMessages: List<OptimisticMessage>,
    val draft: String,
    val composerGen: Long = 0L,
    val pendingPhotos: List<PendingPhoto>,
    val sendingPhotos: List<PendingPhoto>,
    val photoNotice: PhotoFailure?,
    val expandedToolGroups: Set<String>,
    val activeDictationForSession: Boolean,
    val activeDictationOwner: SpatialDictationOwner? = null,
    val anyInlineDictationActive: Boolean = false,
    val voiceStateForSession: VoiceOrbState?,
    val starredMessages: SpatialStarredMessagesState = SpatialStarredMessagesState(),
    val highlightedTarget: HighlightedMessageTarget? = null,
    val isPinned: Boolean = false,
    val isMuted: Boolean = false,
    val archivesSupported: Boolean = false,
    val hasAnyPendingInteraction: Boolean = false,
    val lifecycleBusy: Boolean = false,
    val lifecycleError: String? = null,
    val lifecycleSuccessSeq: Long = 0L,
    val uncertainOpsForSession: Set<String> = emptySet(),
    val agentModes: SpatialAgentModesState = SpatialAgentModesState(),
    val swarmBoard: SpatialSwarmBoardState = SpatialSwarmBoardState(),
) {
    /** Builds a minimal [SpatialUiState] view containing strictly this window's scoped fields. */
    fun toScopedUiState(): SpatialUiState {
        val key = targetKey
        val scopedPins = if (key != null && isPinned) {
            persona.core.contracts.api.AgentOperationPreferences(sessions = listOf(key.path))
        } else {
            persona.core.contracts.api.AgentOperationPreferences()
        }
        val scopedMutes = if (key != null && isMuted) {
            persona.core.contracts.api.AgentOperationPreferences(sessions = listOf(key.path))
        } else {
            persona.core.contracts.api.AgentOperationPreferences()
        }
        val scopedPending = if (hasAnyPendingInteraction && pendingForSession.isEmpty() && key != null) {
            listOf(
                Interaction(
                    id = "held-${key.path}",
                    machineId = key.machineId,
                    sessionId = key.sessionId,
                    kind = "approval",
                    delegating = true,
                ),
            )
        } else {
            pendingForSession
        }
        return SpatialUiState(
            workspaceMode = workspaceMode,
            selectedLanguageTag = selectedLanguageTag,
            hubFeatures = hubFeatures,
            machines = listOfNotNull(computer),
            sessions = listOfNotNull(session),
            pendingInteractions = scopedPending,
            reviewedPlanIds = reviewedPlanIds,
            resolvingInteractionIds = resolvingInteractionIds,
            interactionAckResetGenerations = interactionAckResetGenerations,
            sessionReviews = if (key != null && sessionReview != null) mapOf(key to sessionReview) else emptyMap(),
            itemsBySession = if (key != null && items.isNotEmpty()) mapOf(key to items) else emptyMap(),
            itemsLoadBySession = if (key != null && itemsLoad != null) mapOf(key to itemsLoad) else emptyMap(),
            optimisticMessages = if (key != null && optimisticMessages.isNotEmpty()) mapOf(key to optimisticMessages) else emptyMap(),
            drafts = if (key != null && draft.isNotEmpty()) mapOf(key to draft) else emptyMap(),
            composerGenerations = if (key != null && composerGen != 0L) mapOf(key to composerGen) else emptyMap(),
            pendingPhotos = if (key != null && pendingPhotos.isNotEmpty()) mapOf(key to pendingPhotos) else emptyMap(),
            sendingPhotos = if (key != null && sendingPhotos.isNotEmpty()) mapOf(key to sendingPhotos) else emptyMap(),
            photoNotice = photoNotice,
            expandedToolGroups = expandedToolGroups,
            activeDictationSessionKey = if (activeDictationForSession) key else null,
            activeDictationOwner = if (activeDictationForSession) activeDictationOwner else null,
            voiceState = voiceStateForSession ?: VoiceOrbState(),
            starredMessages = starredMessages,
            highlightedMessageTarget = highlightedTarget,
            agentLifecycle = SpatialAgentLifecycleState(
                pins = scopedPins,
                mutes = scopedMutes,
                archivesSupported = archivesSupported,
                busySessionKeys = if (key != null && lifecycleBusy) setOf(key) else emptySet(),
                uncertainOperations = uncertainOpsForSession,
                errorsBySession = if (key != null && lifecycleError != null) mapOf(key to lifecycleError) else emptyMap(),
                successSeqBySession = if (key != null && lifecycleSuccessSeq > 0L) mapOf(key to lifecycleSuccessSeq) else emptyMap(),
            ),
            agentModes = agentModes,
            swarmBoard = swarmBoard,
            machineTelemetry = SpatialMachineTelemetryState(hubGeneration = hubGeneration),
            bannerNotice = bannerNotice,
            approvalReceipt = approvalReceipt,
        )
    }
}

internal fun SpatialUiState.toDetachedAgentWindowSlice(
    targetKey: SessionKey?,
    launchFocusEpoch: Long? = null,
): DetachedAgentWindowSlice {
    val excluded = launchFocusEpoch != null && launchFocusEpoch < detachedFocusEpoch
    val rawSession = if (excluded) {
        null
    } else {
        targetKey?.let { key -> sessionByKey[key] }
            ?.takeIf { !it.archived && it.key !in agentLifecycle.pendingRemovals }
    }
    val session = rawSession?.let(agentLifecycle::effectiveSession)
    val computer = session?.let { s -> machineById[s.machineId] }
    val pending = if (!excluded && targetKey != null) actionableBySession[targetKey].orEmpty() else emptyList()
    val hasAnyPending = !excluded && targetKey != null && targetKey in rawPendingSessionKeys
    val pendingIds = pending.mapTo(HashSet(pending.size)) { it.id }
    val pendingOccurrenceKeys = pending.mapTo(HashSet(pending.size)) {
        persona.core.domain.tasks.SessionReviewPresentation.occurrenceKey(it)
    }
    val dictatingHere = targetKey != null && activeDictationSessionKey == targetKey
    val scopedReceipt = approvalReceipt?.takeIf { targetKey != null && it.sessionKey == targetKey }
    val scopedUncertain = if (targetKey != null && agentLifecycle.uncertainOperations.isNotEmpty()) {
        val suffix = ":${targetKey.path}"
        agentLifecycle.uncertainOperations.filterTo(HashSet()) { it.endsWith(suffix) }
    } else {
        emptySet()
    }
    return DetachedAgentWindowSlice(
        targetKey = targetKey,
        workspaceMode = workspaceMode,
        selectedLanguageTag = selectedLanguageTag,
        hubFeatures = hubFeatures,
        hubGeneration = machineTelemetry.hubGeneration,
        demoSessionGens = demoSessionGens,
        detachedFocusEpoch = detachedFocusEpoch,
        focusExcluded = excluded,
        session = session,
        computer = computer,
        bannerNotice = bannerNotice,
        approvalReceipt = scopedReceipt,
        pendingForSession = pending,
        reviewedPlanIds = if (pendingIds.isEmpty()) emptySet() else reviewedPlanIds.intersect(pendingIds),
        resolvingInteractionIds = if (pendingIds.isEmpty()) {
            emptySet()
        } else {
            resolvingInteractionIds.filterTo(HashSet()) { key ->
                key in pendingOccurrenceKeys || key in pendingIds
            }
        },
        interactionAckResetGenerations = if (pendingIds.isEmpty()) {
            emptyMap()
        } else {
            interactionAckResetGenerations.filterKeys { key ->
                key in pendingOccurrenceKeys || key in pendingIds
            }
        },
        sessionReview = targetKey?.let { sessionReviews[it] },
        items = targetKey?.let { itemsBySession[it] }.orEmpty(),
        itemsLoad = targetKey?.let { itemsLoadBySession[it] },
        optimisticMessages = targetKey?.let { optimisticMessages[it] }.orEmpty(),
        draft = targetKey?.let { drafts[it] }.orEmpty(),
        composerGen = targetKey?.let { composerGenerations[it] } ?: 0L,
        pendingPhotos = targetKey?.let { pendingPhotos[it] }.orEmpty(),
        sendingPhotos = targetKey?.let { sendingPhotos[it] }.orEmpty(),
        photoNotice = photoNotice,
        expandedToolGroups = expandedToolGroups,
        activeDictationForSession = dictatingHere,
        activeDictationOwner = if (dictatingHere) activeDictationOwner else null,
        anyInlineDictationActive = activeDictationSessionKey != null,
        voiceStateForSession = if (dictatingHere) voiceState else null,
        starredMessages = starredMessages.copy(
            refs = if (targetKey != null) starredMessages.refs.filterKeys { it.sessionKey == targetKey } else emptyMap(),
            pendingSources = if (targetKey != null) starredMessages.pendingSources.filterTo(HashSet()) { it.sessionKey == targetKey } else emptySet(),
        ),
        highlightedTarget = highlightedMessageTarget?.takeIf { targetKey != null && it.sessionKey == targetKey },
        isPinned = session?.let(::isSessionPinned) ?: false,
        isMuted = session?.let(::isSessionMuted) ?: false,
        archivesSupported = agentLifecycle.archivesSupported,
        hasAnyPendingInteraction = hasAnyPending,
        lifecycleBusy = targetKey != null && targetKey in agentLifecycle.busySessionKeys,
        lifecycleError = agentLifecycle.errorFor(targetKey),
        lifecycleSuccessSeq = agentLifecycle.successSeqFor(targetKey),
        uncertainOpsForSession = scopedUncertain,
        agentModes = if (targetKey == null || session == null) {
            SpatialAgentModesState()
        } else {
            val host = persona.core.domain.models.AgentModelPanel.modelHost(session)
            val catalogKey = SpatialAgentModesModel.machineCatalogKey(session.machineId, host)
            val ownLauncher = persona.core.domain.models.AgentModelPanel.launcher(session)
            val modelKey = SpatialAgentModesModel.launcherModelKey(session.machineId, ownLauncher, host)
            val feedback = agentModes.feedbackBySession[targetKey]
            val error = agentModes.errorsBySession[targetKey]
            val partial = agentModes.partialNoticeBySession[targetKey] == true
            SpatialAgentModesState(
                launchersByMachine = agentModes.launchersByMachine[catalogKey]?.let { mapOf(catalogKey to it) } ?: emptyMap(),
                launchersLoadingMachines = if (catalogKey in agentModes.launchersLoadingMachines) setOf(catalogKey) else emptySet(),
                launchersErrorByMachine = agentModes.launchersErrorByMachine[catalogKey]?.let { mapOf(catalogKey to it) } ?: emptyMap(),
                modelsByLauncherKey = agentModes.modelsByLauncherKey[modelKey]?.let { mapOf(modelKey to it) } ?: emptyMap(),
                busySessionKeys = if (targetKey in agentModes.busySessionKeys) setOf(targetKey) else emptySet(),
                uncertainOperations = agentModes.uncertainOperations.filterTo(HashSet()) { it.endsWith(":${targetKey.path}") },
                feedbackBySession = if (feedback != null) mapOf(targetKey to feedback) else emptyMap(),
                errorsBySession = if (error != null) mapOf(targetKey to error) else emptyMap(),
                partialNoticeBySession = if (partial) mapOf(targetKey to true) else emptyMap(),
                feedbackCounter = feedback?.seq ?: 0L,
            )
        },
        swarmBoard = if (session == null) {
            SpatialSwarmBoardState()
        } else {
            val targetCacheKey = SpatialSwarmTarget.forSession(session).cacheKey
            val scopedSummary = swarmBoard.summariesByTarget[targetCacheKey]
            val scopedUnsupported = if (targetCacheKey in swarmBoard.unsupportedTargets) setOf(targetCacheKey) else emptySet()
            if (swarmBoard.openTarget?.cacheKey == targetCacheKey) {
                swarmBoard.copy(
                    summariesByTarget = if (scopedSummary != null) mapOf(targetCacheKey to scopedSummary) else emptyMap(),
                    unsupportedTargets = scopedUnsupported,
                )
            } else {
                SpatialSwarmBoardState(
                    hubGeneration = swarmBoard.hubGeneration,
                    summariesByTarget = if (scopedSummary != null) mapOf(targetCacheKey to scopedSummary) else emptyMap(),
                    unsupportedTargets = scopedUnsupported,
                    reconnectEpoch = swarmBoard.reconnectEpoch,
                )
            }
        },
    )
}
