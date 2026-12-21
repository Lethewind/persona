package persona.spacepro.state

import android.content.Context
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import persona.core.contracts.Machine
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ConnectionState

/**
 * Coordinates PICO Space Pro spatial desk layouts: built-in Desk Presets (Focus, DualReview,
 * MultiAgentCommand), saved per-hub workspace snapshot capture/restore, and visibility-scoped
 * Machines workbench periodic telemetry refresh under `runtime.hubStorageLock`.
 */
internal class SpatialWorkspaceCoordinator(
    private val runtime: SpatialHubRuntime,
    private val state: MutableStateFlow<SpatialUiState>,
    private val defaultScope: CoroutineScope,
    private val sessionStreamCoordinator: SpatialSessionStreamCoordinator,
    private val companionWindows: SpatialCompanionWindowsCoordinator,
    private val onCloseSubwindow: (expectedHubGen: Long?, restoreReturnDestination: Boolean) -> Unit,
    private val onSelectAssistantSession: (sessionKey: SessionKey, expectedHubGen: Long?) -> Unit,
    private val onPopOutAgentWindow: (context: Context, sessionKey: SessionKey, expectedHubGen: Long?, expectedLayoutVersion: Long?) -> Unit,
    private val onRefreshHubParityAutomatic: () -> Unit,
    private val onReconcileSwarmVisibility: () -> Unit,
) {
    private val customPresetsPersistLock = Any()
    private var customPresetsVersion: Long = 0L

    fun restoreSavedWorkspace(
        context: Context?,
        expectedHubGen: Long? = null,
        requireCompanionTarget: Boolean = false,
    ): Boolean = restoreWorkspaceSnapshot(
        context = context,
        customPresetId = null,
        expectedHubGen = expectedHubGen,
        requireCompanionTarget = requireCompanionTarget,
        persistResolvedWorkspace = false,
    )

    private fun restoreWorkspaceSnapshot(
        context: Context?,
        customPresetId: String?,
        expectedHubGen: Long?,
        requireCompanionTarget: Boolean,
        persistResolvedWorkspace: Boolean,
    ): Boolean {
        val capturedHubGen: Long
        val capturedLayoutVersion: Long
        val capturedPresetVersion: Long
        val capturedHubId: String?
        val resolved: SpatialWorkspaceSnapshot
        val screenMachine: Machine?
        val overviewAlreadyOpen: Boolean
        val hadSubwindow: Boolean
        val isFocusRestore: Boolean
        val detachedToClose: Set<SessionKey>
        val screensToClose: Set<String>
        var focusCleanupDelta: SubscriptionWireDelta? = null
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return false
            val current = state.value
            if (current.workspaceMode == WorkspaceMode.Unpaired) return false
            val sourceSnapshot = if (customPresetId != null) {
                current.customDeskPresets.firstOrNull { it.id == customPresetId }?.snapshot?.copy(activePreset = null)
                    ?: return false
            } else {
                current.savedWorkspace
            }
            resolved = SpatialWorkspacePrefs.resolveAvailable(
                snapshot = sourceSnapshot,
                state = current,
                requireCompanionTarget = requireCompanionTarget,
            ) ?: return false
            capturedHubGen = runtime.lifecycleGen
            capturedHubId = runtime.currentWorkspaceHubIdLocked()
            runtime.workspaceLayoutVersion += 1L
            capturedLayoutVersion = runtime.workspaceLayoutVersion
            runtime.presetLayoutVersion += 1L
            capturedPresetVersion = runtime.presetLayoutVersion
            overviewAlreadyOpen = current.overviewWindowOpen
            hadSubwindow = current.subwindowMode != SubwindowMode.None
            screenMachine = resolved.remoteScreenMachineId?.let { id ->
                current.machineById[id]?.takeIf { it.online }
            }
            val restoredDestination = resolved.primaryDestination ?: when (resolved.activePreset) {
                SpatialDeskPresetKind.Focus -> PrimaryDestination.Assistant
                SpatialDeskPresetKind.MultiAgentCommand -> PrimaryDestination.Agents
                SpatialDeskPresetKind.DualReview ->
                    if (current.agentSessions.any(current::isSessionNeedsYou)) PrimaryDestination.Agents else PrimaryDestination.Assistant
                null -> null
            }
            isFocusRestore = customPresetId == null &&
                resolved.activePreset == SpatialDeskPresetKind.Focus &&
                !resolved.hasCompanionTarget
            val prunedPresetDetached: Set<SessionKey>
            val prunedPresetScreens: Set<String>
            if (isFocusRestore) {
                prunedPresetDetached = emptySet()
                prunedPresetScreens = emptySet()
                detachedToClose = buildSet {
                    addAll(sessionStreamCoordinator.collectAndMarkDetachedExcludedForFocusLocked())
                    current.poppedAgentWindowKey?.let(::add)
                }
                screensToClose = buildSet {
                    runtime.attachedRemoteScreens.forEach { add(it.machineId) }
                    current.activeRemoteScreenMachineId?.let(::add)
                    addAll(current.remoteScreenTargets.keys)
                }
                runtime.overviewExcludedByFocus = true
                runtime.overviewFocusEpoch += 1L
                runtime.pendingOverviewLaunch = null
                runtime.remoteScreenFocusEpoch += 1L
                runtime.pendingRemoteScreenLaunches.clear()
                runtime.activeRemoteScreenLaunchToken = null
                runtime.relocalizedMountedRemoteScreens.clear()
            } else {
                detachedToClose = emptySet()
                screensToClose = emptySet()
                prunedPresetDetached = sessionStreamCoordinator.pruneSupersededPresetLaunchesLocked(capturedPresetVersion)
                prunedPresetScreens = companionWindows.pruneSupersededPresetRemoteScreensLocked(capturedPresetVersion)
                if (resolved.overviewOpen) {
                    runtime.overviewExcludedByFocus = false
                } else {
                    runtime.pendingOverviewLaunch = null
                }
            }
            sessionStreamCoordinator.advanceTerminalNavigationTokenLocked()
            state.update {
                val nextActiveRemoteScreenId = when {
                    isFocusRestore -> null
                    it.activeRemoteScreenMachineId != null && it.activeRemoteScreenMachineId in prunedPresetScreens ->
                        companionWindows.fallbackOnlineRemoteScreenIdLocked(it, markPromoted = true)
                    else -> it.activeRemoteScreenMachineId
                }
                val nextPoppedAgentKey = when {
                    isFocusRestore -> null
                    it.poppedAgentWindowKey != null && it.poppedAgentWindowKey in prunedPresetDetached -> null
                    else -> it.poppedAgentWindowKey
                }
                it.copy(
                    primaryDestination = restoredDestination ?: it.primaryDestination,
                    sidebarCollapsed = resolved.sidebarCollapsed ?: it.sidebarCollapsed,
                    activeDeskPreset = if (customPresetId != null) null else (resolved.activePreset ?: it.activeDeskPreset),
                    activeCustomDeskPresetId = customPresetId,
                    savedWorkspace = if (persistResolvedWorkspace) resolved else it.savedWorkspace,
                    selectedMachineFilterId = if (customPresetId != null || resolved.activePreset != null || resolved.primaryDestination != null) {
                        resolved.selectedMachineId
                    } else {
                        resolved.selectedMachineId ?: it.selectedMachineFilterId
                    },
                    agentFilter = resolved.agentFilter ?: it.agentFilter,
                    settingsOpen = false,
                    activeWebDestination = null,
                    forceWebParity = false,
                    quickSwitcherOpen = false,
                    poppedAgentWindowKey = nextPoppedAgentKey,
                    detachedFocusEpoch = sessionStreamCoordinator.detachedFocusEpochLocked(),
                    activeRemoteScreenMachineId = nextActiveRemoteScreenId,
                    remoteScreenFocusEpoch = runtime.remoteScreenFocusEpoch,
                    overviewExcludedByFocus = runtime.overviewExcludedByFocus,
                    overviewFocusEpoch = runtime.overviewFocusEpoch,
                )
            }
            reconcileMachinesPeriodicRefreshLocked()
            if (isFocusRestore) {
                focusCleanupDelta = sessionStreamCoordinator.cleanupFocusExcludedDetachedLocked(detachedToClose)
            } else if (prunedPresetDetached.isNotEmpty()) {
                focusCleanupDelta = sessionStreamCoordinator.cleanupFocusExcludedDetachedLocked(prunedPresetDetached)
            }
        }
        focusCleanupDelta?.let(sessionStreamCoordinator::dispatchWireDelta)
        if (hadSubwindow && isCurrentWorkspaceLayout(capturedHubGen, capturedLayoutVersion)) {
            onCloseSubwindow(capturedHubGen, false)
        }
        resolved.activeAssistantSessionKey?.let { key ->
            if (isCurrentWorkspaceLayout(capturedHubGen, capturedLayoutVersion)) {
                onSelectAssistantSession(key, capturedHubGen)
            }
        }
        if (context != null) {
            resolved.normalizedDetachedKeys.forEach { key ->
                if (!isCurrentWorkspaceLayout(capturedHubGen, capturedLayoutVersion)) return true
                onPopOutAgentWindow(
                    context,
                    key,
                    capturedHubGen,
                    capturedPresetVersion,
                )
            }
            if (screenMachine != null && isCurrentWorkspaceLayout(capturedHubGen, capturedLayoutVersion)) {
                companionWindows.openRemoteScreenWindow(
                    context = context,
                    machine = screenMachine,
                    expectedHubGen = capturedHubGen,
                    expectedLayoutVersion = capturedPresetVersion,
                )
            }
            if (isFocusRestore && isCurrentWorkspaceLayout(capturedHubGen, capturedLayoutVersion)) {
                val (staleDetachedEpoch, staleScreenEpoch) = synchronized(runtime.hubStorageLock) {
                    (sessionStreamCoordinator.detachedFocusEpochLocked() - 1L).coerceAtLeast(0L) to
                        (runtime.remoteScreenFocusEpoch - 1L).coerceAtLeast(0L)
                }
                companionWindows.closeExcludedOverviewWindowIfStale(context)
                detachedToClose.forEach { key ->
                    if (isCurrentWorkspaceLayout(capturedHubGen, capturedLayoutVersion)) {
                        companionWindows.closeExcludedDetachedAgentWindowIfStale(context, key, excludedFocusEpoch = staleDetachedEpoch)
                    }
                }
                screensToClose.forEach { machineId ->
                    if (isCurrentWorkspaceLayout(capturedHubGen, capturedLayoutVersion)) {
                        companionWindows.closeExcludedRemoteScreenWindowIfStale(context, machineId, excludedFocusEpoch = staleScreenEpoch)
                    }
                }
            } else if (resolved.overviewOpen && isCurrentWorkspaceLayout(capturedHubGen, capturedLayoutVersion)) {
                companionWindows.triggerOverviewOpenOrRecall(
                    context = context,
                    alreadyOpen = overviewAlreadyOpen,
                    capturedHubGen = capturedHubGen,
                    capturedLayoutVersion = capturedLayoutVersion,
                )
            }
        }
        val targetContext = context ?: runtime.appContext
        if (persistResolvedWorkspace && targetContext != null && isCurrentWorkspaceLayout(capturedHubGen, capturedLayoutVersion)) {
            SpatialWorkspacePrefs.save(targetContext, resolved, hubId = capturedHubId)
        }
        if (runtime.isCurrentHubGen(capturedHubGen)) {
            onReconcileSwarmVisibility()
        }
        return true
    }

    fun isCurrentWorkspaceLayout(expectedHubGen: Long, expectedLayoutVersion: Long): Boolean =
        synchronized(runtime.hubStorageLock) {
            runtime.lifecycleGen == expectedHubGen && runtime.workspaceLayoutVersion == expectedLayoutVersion
        }

    fun attachMachinesWorkbench(expectedHubGen: Long? = null): Long? = synchronized(runtime.hubStorageLock) {
        if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return null
        val id = ++runtime.nextMachinesWorkbenchAttachmentId
        runtime.attachedMachinesWorkbenches += id
        reconcileMachinesPeriodicRefreshLocked()
        id
    }

    fun detachMachinesWorkbench(attachmentId: Long) {
        synchronized(runtime.hubStorageLock) {
            if (!runtime.attachedMachinesWorkbenches.remove(attachmentId)) return
            reconcileMachinesPeriodicRefreshLocked()
        }
    }

    internal fun isMachinesPeriodicRefreshEligibleForTest(): Boolean =
        synchronized(runtime.hubStorageLock) { shouldRunMachinesPeriodicRefreshLocked() }

    /** Caller MUST hold [runtime.hubStorageLock]. */
    internal fun shouldRunMachinesPeriodicRefreshLocked(): Boolean {
        val current = state.value
        val mode = current.workspaceMode
        val liveEligible = mode is WorkspaceMode.Live &&
            mode.connectionState != ConnectionState.Revoked
        if (!liveEligible) return false
        if (runtime.attachedMachinesWorkbenches.isEmpty()) return false
        if (current.activeWebDestination != HubWebDestination.Machines || current.settingsOpen || current.forceWebParity) {
            return false
        }
        val overviewDriving = !runtime.overviewExcludedByFocus &&
            runtime.attachedOverviews.any { it.focusEpoch >= runtime.overviewFocusEpoch }
        return !overviewDriving
    }

    /** Caller MUST hold [runtime.hubStorageLock]. */
    fun reconcileMachinesPeriodicRefreshLocked() {
        if (!shouldRunMachinesPeriodicRefreshLocked()) {
            runtime.machinesPeriodicRefreshJob?.cancel()
            runtime.machinesPeriodicRefreshJob = null
            return
        }
        if (runtime.machinesPeriodicRefreshJob?.isActive == true) return
        val capturedHubGen = runtime.lifecycleGen
        val activeScope = runtime.hubCoroutineScope ?: defaultScope
        runtime.machinesPeriodicRefreshJob = activeScope.launch {
            while (isActive) {
                delay(SpatialAppController.MACHINES_PERIODIC_REFRESH_MS)
                val stillEligible = synchronized(runtime.hubStorageLock) {
                    runtime.lifecycleGen == capturedHubGen && shouldRunMachinesPeriodicRefreshLocked()
                }
                if (!stillEligible) break
                onRefreshHubParityAutomatic()
            }
        }
    }

    fun applyDeskPreset(
        context: Context?,
        preset: SpatialDeskPresetKind,
        expectedHubGen: Long? = null,
    ): SpatialDeskPresetPlan? {
        val capturedHubGen: Long
        val capturedLayoutVersion: Long
        val capturedPresetVersion: Long
        val capturedHubId: String?
        val plan: SpatialDeskPresetPlan
        val hadSubwindow: Boolean
        val overviewAlreadyOpen: Boolean
        val isFocusPreset: Boolean
        val detachedToClose: Set<SessionKey>
        val screensToClose: Set<String>
        var focusCleanupDelta: SubscriptionWireDelta? = null
        var nextSavedSnapshot: SpatialWorkspaceSnapshot? = null
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return null
            val current = state.value
            if (current.workspaceMode == WorkspaceMode.Unpaired) return null
            capturedHubGen = runtime.lifecycleGen
            runtime.workspaceLayoutVersion += 1L
            capturedLayoutVersion = runtime.workspaceLayoutVersion
            runtime.presetLayoutVersion += 1L
            capturedPresetVersion = runtime.presetLayoutVersion
            capturedHubId = runtime.currentWorkspaceHubIdLocked()
            plan = SpatialDeskPresetsModel.planFor(preset, current)
            hadSubwindow = current.subwindowMode != SubwindowMode.None
            overviewAlreadyOpen = current.overviewWindowOpen
            isFocusPreset = preset == SpatialDeskPresetKind.Focus
            val prunedPresetDetached: Set<SessionKey>
            val prunedPresetScreens: Set<String>
            if (isFocusPreset) {
                prunedPresetDetached = emptySet()
                prunedPresetScreens = emptySet()
                detachedToClose = buildSet {
                    addAll(sessionStreamCoordinator.collectAndMarkDetachedExcludedForFocusLocked())
                    current.poppedAgentWindowKey?.let(::add)
                }
                screensToClose = buildSet {
                    runtime.attachedRemoteScreens.forEach { add(it.machineId) }
                    current.activeRemoteScreenMachineId?.let(::add)
                    addAll(current.remoteScreenTargets.keys)
                }
                runtime.overviewExcludedByFocus = true
                runtime.overviewFocusEpoch += 1L
                runtime.pendingOverviewLaunch = null
                runtime.remoteScreenFocusEpoch += 1L
                runtime.pendingRemoteScreenLaunches.clear()
                runtime.activeRemoteScreenLaunchToken = null
                runtime.relocalizedMountedRemoteScreens.clear()
            } else {
                detachedToClose = emptySet()
                screensToClose = emptySet()
                prunedPresetDetached = sessionStreamCoordinator.pruneSupersededPresetLaunchesLocked(capturedPresetVersion)
                prunedPresetScreens = companionWindows.pruneSupersededPresetRemoteScreensLocked(capturedPresetVersion)
                if (plan.openOverviewWindow) {
                    runtime.overviewExcludedByFocus = false
                } else {
                    runtime.pendingOverviewLaunch = null
                }
            }
            sessionStreamCoordinator.advanceTerminalNavigationTokenLocked()
            state.update { ui ->
                val updatedSnapshot = SpatialWorkspaceSnapshot(
                    detachedAgentKey = plan.detachedAgentKeys.firstOrNull(),
                    detachedAgentKeys = plan.detachedAgentKeys,
                    remoteScreenMachineId = plan.remoteScreenMachine?.id,
                    overviewOpen = plan.openOverviewWindow,
                    sidebarCollapsed = plan.sidebarCollapsed,
                    activeAssistantSessionKey = plan.focusAssistantKey,
                    selectedMachineId = plan.selectedMachineFilterId,
                    agentFilter = plan.agentFilter ?: ui.agentFilter,
                    activePreset = preset,
                    primaryDestination = plan.primaryDestination,
                ).takeIf { it.hasAnyPreference }
                nextSavedSnapshot = updatedSnapshot
                val nextActiveRemoteScreenId = when {
                    isFocusPreset -> null
                    ui.activeRemoteScreenMachineId != null && ui.activeRemoteScreenMachineId in prunedPresetScreens ->
                        companionWindows.fallbackOnlineRemoteScreenIdLocked(ui, markPromoted = true)
                    else -> ui.activeRemoteScreenMachineId
                }
                val nextPoppedAgentKey = when {
                    isFocusPreset -> null
                    ui.poppedAgentWindowKey != null && ui.poppedAgentWindowKey in prunedPresetDetached -> null
                    else -> ui.poppedAgentWindowKey
                }
                ui.copy(
                    primaryDestination = plan.primaryDestination,
                    sidebarCollapsed = plan.sidebarCollapsed,
                    settingsOpen = false,
                    activeWebDestination = null,
                    forceWebParity = false,
                    quickSwitcherOpen = false,
                    selectedMachineFilterId = plan.selectedMachineFilterId,
                    agentFilter = plan.agentFilter ?: ui.agentFilter,
                    activeDeskPreset = preset,
                    activeCustomDeskPresetId = null,
                    savedWorkspace = updatedSnapshot,
                    poppedAgentWindowKey = nextPoppedAgentKey,
                    detachedFocusEpoch = sessionStreamCoordinator.detachedFocusEpochLocked(),
                    activeRemoteScreenMachineId = nextActiveRemoteScreenId,
                    remoteScreenFocusEpoch = runtime.remoteScreenFocusEpoch,
                    overviewExcludedByFocus = runtime.overviewExcludedByFocus,
                    overviewFocusEpoch = runtime.overviewFocusEpoch,
                )
            }
            reconcileMachinesPeriodicRefreshLocked()
            if (isFocusPreset) {
                focusCleanupDelta = sessionStreamCoordinator.cleanupFocusExcludedDetachedLocked(detachedToClose)
            } else if (prunedPresetDetached.isNotEmpty()) {
                focusCleanupDelta = sessionStreamCoordinator.cleanupFocusExcludedDetachedLocked(prunedPresetDetached)
            }
        }
        focusCleanupDelta?.let(sessionStreamCoordinator::dispatchWireDelta)
        if (hadSubwindow && isCurrentWorkspaceLayout(capturedHubGen, capturedLayoutVersion)) {
            onCloseSubwindow(capturedHubGen, false)
        }
        plan.focusAssistantKey?.let { key ->
            if (isCurrentWorkspaceLayout(capturedHubGen, capturedLayoutVersion)) {
                onSelectAssistantSession(key, capturedHubGen)
            }
        }
        if (context != null && isCurrentWorkspaceLayout(capturedHubGen, capturedLayoutVersion)) {
            if (isFocusPreset) {
                val (staleDetachedEpoch, staleScreenEpoch) = synchronized(runtime.hubStorageLock) {
                    (sessionStreamCoordinator.detachedFocusEpochLocked() - 1L).coerceAtLeast(0L) to
                        (runtime.remoteScreenFocusEpoch - 1L).coerceAtLeast(0L)
                }
                companionWindows.closeExcludedOverviewWindowIfStale(context)
                detachedToClose.forEach { key ->
                    if (isCurrentWorkspaceLayout(capturedHubGen, capturedLayoutVersion)) {
                        companionWindows.closeExcludedDetachedAgentWindowIfStale(context, key, excludedFocusEpoch = staleDetachedEpoch)
                    }
                }
                screensToClose.forEach { machineId ->
                    if (isCurrentWorkspaceLayout(capturedHubGen, capturedLayoutVersion)) {
                        companionWindows.closeExcludedRemoteScreenWindowIfStale(context, machineId, excludedFocusEpoch = staleScreenEpoch)
                    }
                }
            } else if (plan.openOverviewWindow) {
                companionWindows.triggerOverviewOpenOrRecall(
                    context = context,
                    alreadyOpen = overviewAlreadyOpen,
                    capturedHubGen = capturedHubGen,
                    capturedLayoutVersion = capturedLayoutVersion,
                )
            }
            plan.detachedAgentKeys.forEach { key ->
                if (!isCurrentWorkspaceLayout(capturedHubGen, capturedLayoutVersion)) return plan
                onPopOutAgentWindow(
                    context,
                    key,
                    capturedHubGen,
                    capturedPresetVersion,
                )
            }
            plan.remoteScreenMachine?.let { machine ->
                if (isCurrentWorkspaceLayout(capturedHubGen, capturedLayoutVersion)) {
                    companionWindows.openRemoteScreenWindow(
                        context = context,
                        machine = machine,
                        expectedHubGen = capturedHubGen,
                        expectedLayoutVersion = capturedPresetVersion,
                    )
                }
            }
        }
        val targetContext = context ?: runtime.appContext
        if (targetContext != null && isCurrentWorkspaceLayout(capturedHubGen, capturedLayoutVersion)) {
            SpatialWorkspacePrefs.save(targetContext, nextSavedSnapshot ?: SpatialWorkspaceSnapshot(), hubId = capturedHubId)
        }
        if (runtime.isCurrentHubGen(capturedHubGen)) {
            onReconcileSwarmVisibility()
        }
        return plan
    }

    private fun captureCurrentSnapshotLocked(
        current: SpatialUiState,
        capturedHubGen: Long,
    ): SpatialWorkspaceSnapshot {
        val detachedKeys = sessionStreamCoordinator.saveableDetachedWindowKeysLocked(includePendingLaunches = true)
        val hasValidPendingOverview = runtime.pendingOverviewLaunch?.let { pending ->
            !runtime.overviewExcludedByFocus &&
                pending.hubGen == capturedHubGen &&
                pending.layoutVersion == runtime.workspaceLayoutVersion &&
                pending.focusEpoch >= runtime.overviewFocusEpoch
        } == true
        val saveableOverviewOpen = !runtime.overviewExcludedByFocus &&
            (current.overviewWindowOpen || hasValidPendingOverview)
        val effectiveActiveScreenId = current.activeRemoteScreenMachineId?.takeIf { id ->
            id in current.onlineMachineIds
        } ?: companionWindows.fallbackOnlineRemoteScreenIdLocked(current)
        return SpatialDeskPresetsModel.captureCurrentSnapshot(
            state = current.copy(activeRemoteScreenMachineId = effectiveActiveScreenId),
            attachedDetachedKeys = detachedKeys,
            overviewOpen = saveableOverviewOpen,
        )
    }

    fun saveCurrentDeskLayout(
        context: Context?,
        expectedHubGen: Long? = null,
    ): SpatialWorkspaceSnapshot? {
        val capturedHubGen: Long
        val capturedHubId: String?
        val captured: SpatialWorkspaceSnapshot
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return null
            val current = state.value
            if (current.workspaceMode == WorkspaceMode.Unpaired) return null
            capturedHubGen = runtime.lifecycleGen
            capturedHubId = runtime.currentWorkspaceHubIdLocked()
            captured = captureCurrentSnapshotLocked(current, capturedHubGen)
            state.update { ui ->
                ui.copy(
                    savedWorkspace = captured.takeIf { it.hasAnyPreference },
                    activeCustomDeskPresetId = null,
                )
            }
        }
        val targetContext = context ?: runtime.appContext
        if (targetContext != null && runtime.isCurrentHubGen(capturedHubGen)) {
            SpatialWorkspacePrefs.save(targetContext, captured, hubId = capturedHubId)
        }
        return captured
    }

    fun saveCustomDeskPreset(
        context: Context?,
        rawName: String,
        allowOverwrite: Boolean = false,
        expectedHubGen: Long? = null,
    ): SpatialCustomPresetUpsertResult {
        val capturedHubGen: Long
        val capturedHubId: String?
        val capturedPresetsVersion: Long
        val outcome: SpatialCustomPresetUpsertResult.Saved
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) {
                return SpatialCustomPresetUpsertResult.InvalidInput
            }
            val current = state.value
            if (current.workspaceMode == WorkspaceMode.Unpaired) {
                return SpatialCustomPresetUpsertResult.InvalidInput
            }
            capturedHubGen = runtime.lifecycleGen
            capturedHubId = runtime.currentWorkspaceHubIdLocked()
            val captured = captureCurrentSnapshotLocked(current, capturedHubGen)
            val result = SpatialWorkspacePrefs.upsertCustomPreset(
                existing = current.customDeskPresets,
                rawName = rawName,
                snapshot = captured,
                allowOverwrite = allowOverwrite,
            )
            if (result !is SpatialCustomPresetUpsertResult.Saved) return result
            outcome = result
            customPresetsVersion += 1L
            capturedPresetsVersion = customPresetsVersion
            state.update { ui ->
                ui.copy(
                    customDeskPresets = result.presets,
                    activeCustomDeskPresetId = result.preset.id,
                    activeDeskPreset = null,
                )
            }
        }
        persistCustomPresetsIfCurrent(
            context = context ?: runtime.appContext,
            presets = outcome.presets,
            hubId = capturedHubId,
            expectedHubGen = capturedHubGen,
            expectedPresetsVersion = capturedPresetsVersion,
        )
        return outcome
    }

    fun applyCustomDeskPreset(
        context: Context?,
        presetId: String,
        expectedHubGen: Long? = null,
    ): Boolean = restoreWorkspaceSnapshot(
        context = context,
        customPresetId = presetId,
        expectedHubGen = expectedHubGen,
        requireCompanionTarget = false,
        persistResolvedWorkspace = false,
    )

    fun deleteCustomDeskPreset(
        context: Context?,
        presetId: String,
        expectedHubGen: Long? = null,
    ): Boolean {
        val capturedHubGen: Long
        val capturedHubId: String?
        val capturedPresetsVersion: Long
        val updatedPresets: List<SpatialCustomDeskPreset>
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return false
            val current = state.value
            if (current.customDeskPresets.none { it.id == presetId }) return false
            capturedHubGen = runtime.lifecycleGen
            capturedHubId = runtime.currentWorkspaceHubIdLocked()
            updatedPresets = SpatialWorkspacePrefs.removeCustomPreset(current.customDeskPresets, presetId)
            customPresetsVersion += 1L
            capturedPresetsVersion = customPresetsVersion
            state.update { ui ->
                ui.copy(
                    customDeskPresets = updatedPresets,
                    activeCustomDeskPresetId = if (ui.activeCustomDeskPresetId == presetId) null else ui.activeCustomDeskPresetId,
                )
            }
        }
        persistCustomPresetsIfCurrent(
            context = context ?: runtime.appContext,
            presets = updatedPresets,
            hubId = capturedHubId,
            expectedHubGen = capturedHubGen,
            expectedPresetsVersion = capturedPresetsVersion,
        )
        return true
    }

    private fun persistCustomPresetsIfCurrent(
        context: Context?,
        presets: List<SpatialCustomDeskPreset>,
        hubId: String?,
        expectedHubGen: Long,
        expectedPresetsVersion: Long,
    ) {
        if (context == null) return
        synchronized(customPresetsPersistLock) {
            val stillCurrent = synchronized(runtime.hubStorageLock) {
                runtime.lifecycleGen == expectedHubGen && customPresetsVersion == expectedPresetsVersion
            }
            if (stillCurrent) {
                SpatialWorkspacePrefs.saveCustomPresets(context, presets, hubId = hubId)
            }
        }
    }

    fun clearSavedDeskLayout(
        context: Context?,
        expectedHubGen: Long? = null,
    ) {
        val capturedHubGen: Long
        val capturedHubId: String?
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return
            capturedHubGen = runtime.lifecycleGen
            capturedHubId = runtime.currentWorkspaceHubIdLocked()
            state.update { it.copy(savedWorkspace = null, activeDeskPreset = null, activeCustomDeskPresetId = null) }
        }
        val targetContext = context ?: runtime.appContext ?: return
        if (runtime.isCurrentHubGen(capturedHubGen)) {
            SpatialWorkspacePrefs.save(targetContext, SpatialWorkspaceSnapshot(), hubId = capturedHubId)
        }
    }
}
