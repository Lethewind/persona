package persona.spacepro.state

import android.content.Context
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.update
import persona.core.contracts.Machine
import persona.core.contracts.SessionKey
import persona.spacepro.hooks.PicoOsHooks
import persona.spacepro.remote.ScreenPhase

/**
 * Coordinates PICO Space Pro companion window lifecycles (Overview Glance and Detached Remote Screen):
 * launch ownership, route-rehydrated targets, rollback/fallback reconciliation, Focus-epoch exclusion,
 * and stale companion window closure under `runtime.hubStorageLock`.
 */
internal class SpatialCompanionWindowsCoordinator(
    private val runtime: SpatialHubRuntime,
    private val state: MutableStateFlow<SpatialUiState>,
    private val sessionStreamCoordinator: SpatialSessionStreamCoordinator,
    private val onReconcileMachinesPeriodicRefreshLocked: () -> Unit,
) {
    fun retireUnattachedRemoteScreenLaunch(machineId: String, launchToken: Long) {
        val cleanId = machineId.trim()
        if (cleanId.isEmpty()) return
        synchronized(runtime.hubStorageLock) {
            val removed = runtime.removePendingRemoteScreenLaunchByTokenLocked(cleanId, launchToken) ?: return
            reconcileActiveRemoteScreenAfterRollbackLocked(cleanId, removed)
        }
    }

    fun triggerOverviewOpenOrRecall(
        context: Context,
        alreadyOpen: Boolean,
        capturedHubGen: Long,
        capturedLayoutVersion: Long,
    ) {
        val capturedFocusEpoch: Long
        val launchToken: Long
        synchronized(runtime.hubStorageLock) {
            if (runtime.lifecycleGen != capturedHubGen || runtime.workspaceLayoutVersion != capturedLayoutVersion) return
            capturedFocusEpoch = runtime.overviewFocusEpoch
            launchToken = ++runtime.nextOverviewLaunchToken
            runtime.pendingOverviewLaunch = SpatialHubRuntime.PendingOverviewLaunch(
                token = launchToken,
                hubGen = capturedHubGen,
                layoutVersion = capturedLayoutVersion,
                focusEpoch = capturedFocusEpoch,
                isRecall = alreadyOpen,
            )
        }
        if (alreadyOpen) {
            PicoOsHooks.recallOverviewWindow(
                context = context,
                focusEpoch = capturedFocusEpoch,
                shouldReopen = {
                    synchronized(runtime.hubStorageLock) {
                        val pending = runtime.pendingOverviewLaunch
                        pending != null &&
                            pending.token == launchToken &&
                            !runtime.overviewExcludedByFocus &&
                            pending.hubGen == runtime.lifecycleGen &&
                            runtime.workspaceLayoutVersion == capturedLayoutVersion &&
                            runtime.overviewFocusEpoch == capturedFocusEpoch
                    }
                },
                onReopenFinished = { opened ->
                    if (!opened) {
                        synchronized(runtime.hubStorageLock) {
                            if (runtime.pendingOverviewLaunch?.token == launchToken) {
                                runtime.pendingOverviewLaunch = null
                            }
                        }
                    }
                },
            )
        } else {
            val opened = PicoOsHooks.openOverviewWindow(context, focusEpoch = capturedFocusEpoch)
            if (!opened) {
                synchronized(runtime.hubStorageLock) {
                    if (runtime.pendingOverviewLaunch?.token == launchToken) {
                        runtime.pendingOverviewLaunch = null
                    }
                }
            }
        }
    }

    fun openOrRecallOverviewWindow(context: Context) {
        val capturedHubGen: Long
        val capturedLayoutVersion: Long
        val capturedFocusEpoch: Long
        val alreadyOpen: Boolean
        synchronized(runtime.hubStorageLock) {
            runtime.overviewExcludedByFocus = false
            capturedHubGen = runtime.lifecycleGen
            runtime.workspaceLayoutVersion += 1L
            capturedLayoutVersion = runtime.workspaceLayoutVersion
            capturedFocusEpoch = runtime.overviewFocusEpoch
            alreadyOpen = state.value.overviewWindowOpen || runtime.pendingOverviewLaunch?.isRecall == true
            state.update {
                if (!it.overviewExcludedByFocus &&
                    it.overviewFocusEpoch == capturedFocusEpoch &&
                    it.activeCustomDeskPresetId == null
                ) {
                    it
                } else {
                    it.copy(
                        overviewExcludedByFocus = false,
                        overviewFocusEpoch = capturedFocusEpoch,
                        activeCustomDeskPresetId = null,
                    )
                }
            }
        }
        triggerOverviewOpenOrRecall(
            context = context,
            alreadyOpen = alreadyOpen,
            capturedHubGen = capturedHubGen,
            capturedLayoutVersion = capturedLayoutVersion,
        )
    }

    /** Caller MUST hold [runtime.hubStorageLock]. Invalidates unattached preset/restore Remote Screen launches older than [newPresetVersion]. */
    fun pruneSupersededPresetRemoteScreensLocked(newPresetVersion: Long): Set<String> {
        val pruned = LinkedHashSet<String>()
        val minEpoch = runtime.remoteScreenFocusEpoch
        val activeToken = runtime.activeRemoteScreenLaunchToken
        val iter = runtime.pendingRemoteScreenLaunches.entries.iterator()
        while (iter.hasNext()) {
            val (machineId, owners) = iter.next()
            var removedActiveOwner = false
            owners.removeAll { owner ->
                val remove = owner.fromPreset && owner.layoutVersion < newPresetVersion
                if (remove && activeToken != null && owner.launchToken == activeToken) {
                    removedActiveOwner = true
                }
                remove
            }
            if (removedActiveOwner) {
                runtime.activeRemoteScreenLaunchToken = null
            }
            val listEmpty = owners.isEmpty()
            if (listEmpty) {
                iter.remove()
            }
            if (listEmpty || removedActiveOwner) {
                val hasMounted = runtime.attachedRemoteScreens.any {
                    it.machineId == machineId && it.focusEpoch >= minEpoch
                }
                val hasRelocalized = runtime.relocalizedMountedRemoteScreens.any { it.machineId == machineId }
                if (!hasMounted && !hasRelocalized) {
                    pruned += machineId
                }
            }
        }
        return pruned
    }

    /** Caller MUST hold [runtime.hubStorageLock]. Returns the most recent online mounted or direct-launched Remote Screen machine ID. */
    fun fallbackOnlineRemoteScreenIdLocked(
        current: SpatialUiState,
        markPromoted: Boolean = false,
    ): String? {
        return runtime.fallbackOnlineRemoteScreenIdLocked(current.onlineMachineIds, markPromoted = markPromoted)
    }

    /** Caller MUST hold [runtime.hubStorageLock]. Reconciles activeRemoteScreenMachineId after a failed or superseded launch rollback. */
    fun reconcileActiveRemoteScreenAfterRollbackLocked(
        machineId: String,
        rolledBackOwner: SpatialHubRuntime.RemoteScreenLaunchOwnership? = null,
    ) {
        val removedActiveOwner = rolledBackOwner != null &&
            runtime.activeRemoteScreenLaunchToken == rolledBackOwner.launchToken
        if (removedActiveOwner) {
            runtime.activeRemoteScreenLaunchToken = null
        }
        val minEpoch = runtime.remoteScreenFocusEpoch
        val stillMounted = runtime.attachedRemoteScreens.any {
            it.machineId == machineId && it.focusEpoch >= minEpoch
        }
        val stillRelocalized = runtime.relocalizedMountedRemoteScreens.any { it.machineId == machineId }
        if (stillMounted || stillRelocalized) return
        if (!removedActiveOwner && runtime.hasPendingRemoteScreenLaunchLocked(machineId)) return
        state.update { current ->
            if (current.activeRemoteScreenMachineId != machineId) {
                current
            } else {
                current.copy(activeRemoteScreenMachineId = fallbackOnlineRemoteScreenIdLocked(current, markPromoted = true))
            }
        }
    }

    fun openRemoteScreenWindow(
        context: Context?,
        machine: Machine,
        expectedHubGen: Long? = null,
        expectedLayoutVersion: Long? = null,
    ) {
        val capturedHubGen: Long
        val capturedFocusEpoch: Long
        val capturedLayoutVersion: Long
        val launchOwner: SpatialHubRuntime.RemoteScreenLaunchOwnership
        val target: RemoteScreenTarget
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return
            if (expectedLayoutVersion != null && runtime.presetLayoutVersion != expectedLayoutVersion) return
            val currentState = state.value
            val isDemo = currentState.workspaceMode == WorkspaceMode.Demo
            val currentMachine = currentState.machineById[machine.id] ?: machine
            if (!isDemo && machine.id !in currentState.onlineMachineIds) return
            capturedHubGen = runtime.lifecycleGen
            capturedFocusEpoch = runtime.remoteScreenFocusEpoch
            capturedLayoutVersion = runtime.presetLayoutVersion
            val alreadyMounted = runtime.attachedRemoteScreens.any {
                it.machineId == machine.id && it.focusEpoch >= capturedFocusEpoch
            }
            val token = ++runtime.nextRemoteScreenLaunchToken
            launchOwner = SpatialHubRuntime.RemoteScreenLaunchOwnership(
                layoutVersion = capturedLayoutVersion,
                fromPreset = expectedLayoutVersion != null,
                launchToken = token,
                hasBundleToken = context != null,
            )
            if (context != null || !alreadyMounted) {
                runtime.recordPendingRemoteScreenLaunchLocked(machine.id, launchOwner)
            }
            val existing = currentState.remoteScreenTargets[machine.id]
            val webAccess = runtime.resolveHubWebAccessLocked()
            val liveUrl = webAccess?.hubUrl ?: runtime.activeLiveConnection?.route?.value?.endpoint?.url ?: runtime.activeHubUrl
            val creds = if (isDemo) {
                RemoteScreenTargets.demoCredentials
            } else {
                RemoteScreenTargets.credentialsFor(
                    webAccess = webAccess,
                    fallbackUrl = liveUrl,
                    token = runtime.activeToken,
                    fingerprint = runtime.activeFingerprint,
                    systemOrigins = runtime.activeSystemOrigins,
                )
            }
            target = RemoteScreenTarget(
                machineId = machine.id,
                machineName = currentMachine.displayName,
                hubUrl = creds.hubUrl,
                bearerToken = creds.bearerToken,
                hubFingerprint = creds.hubFingerprint,
                systemTrusted = creds.systemTrusted,
                demoMode = isDemo,
                viewOnly = existing?.viewOnly ?: true,
                phase = if (alreadyMounted && existing != null) existing.phase else ScreenPhase.Unknown,
                os = RemoteScreenTargets.osOf(currentMachine) ?: existing?.os,
            )
            if (expectedLayoutVersion == null && currentState.activeCustomDeskPresetId != null) {
                state.update { it.copy(activeCustomDeskPresetId = null) }
            }
            if (context == null) {
                runtime.activeRemoteScreenLaunchToken = if (alreadyMounted) null else launchOwner.launchToken
                state.update { current ->
                    current.copy(
                        remoteScreenTargets = current.remoteScreenTargets + (machine.id to target),
                        activeRemoteScreenMachineId = machine.id,
                        activeCustomDeskPresetId = if (expectedLayoutVersion == null) null else current.activeCustomDeskPresetId,
                    )
                }
            }
        }
        if (context != null && runtime.isCurrentHubGen(capturedHubGen)) {
            val launched = PicoOsHooks.openDetachedRemoteScreenWindow(
                context = context,
                machineId = machine.id,
                expectedHubGen = capturedHubGen,
                focusEpoch = capturedFocusEpoch,
                expectedLayoutVersion = expectedLayoutVersion,
                launchToken = launchOwner.launchToken,
            )
            if (launched) {
                var closeStaleLaunch = false
                synchronized(runtime.hubStorageLock) {
                    val layoutMatches = expectedLayoutVersion == null || runtime.presetLayoutVersion == expectedLayoutVersion
                    if (runtime.lifecycleGen == capturedHubGen &&
                        runtime.remoteScreenFocusEpoch == capturedFocusEpoch &&
                        layoutMatches
                    ) {
                        val latestWebAccess = runtime.resolveHubWebAccessLocked()
                        val latestLiveUrl = latestWebAccess?.hubUrl
                            ?: runtime.activeLiveConnection?.route?.value?.endpoint?.url
                            ?: runtime.activeHubUrl
                        val latestCreds = RemoteScreenTargets.credentialsFor(
                            webAccess = latestWebAccess,
                            fallbackUrl = latestLiveUrl,
                            token = runtime.activeToken,
                            fingerprint = runtime.activeFingerprint,
                            systemOrigins = runtime.activeSystemOrigins,
                        )
                        state.update { current ->
                            // Revalidate online eligibility under lock so a concurrent MachinesEvent taking this
                            // computer offline while the OS window was launching never overwrites the online fallback.
                            val stillEligible = if (current.workspaceMode == WorkspaceMode.Demo) {
                                current.machines.isEmpty() || machine.id in current.onlineMachineIds
                            } else {
                                machine.id in current.onlineMachineIds
                            }
                            if (!stillEligible) {
                                current
                            } else {
                                // Rehydrate against the latest active credentials under lock so a same-generation
                                // route switch during openDetachedRemoteScreenWindow() is never overwritten by a stale target.
                                val currentCreds = if (current.workspaceMode == WorkspaceMode.Demo) {
                                    RemoteScreenTargets.demoCredentials
                                } else {
                                    current.remoteScreenCredentials ?: latestCreds
                                }
                                val existingNow = current.remoteScreenTargets[machine.id]
                                val latestMachine = current.machineById[machine.id]
                                val freshName = latestMachine?.displayName ?: existingNow?.machineName ?: target.machineName
                                val freshOs = latestMachine?.let(RemoteScreenTargets::osOf) ?: existingNow?.os ?: target.os
                                val freshTarget = RemoteScreenTargets.rehydrateTargetForRoute(
                                    target = target.copy(
                                        machineName = freshName,
                                        os = freshOs,
                                        viewOnly = existingNow?.viewOnly ?: target.viewOnly,
                                    ),
                                    credentials = currentCreds,
                                )
                                runtime.activeRemoteScreenLaunchToken = launchOwner.launchToken
                                current.copy(
                                    remoteScreenTargets = current.remoteScreenTargets + (machine.id to freshTarget),
                                    activeRemoteScreenMachineId = machine.id,
                                )
                            }
                        }
                    } else {
                        // Preserve a successful direct launch that survived an in-place Demo language relocalization
                        // within the same Focus epoch; only remove invalidated/preset owners.
                        val preservedDirectDemoLaunch = expectedLayoutVersion == null &&
                            runtime.remoteScreenFocusEpoch == capturedFocusEpoch &&
                            runtime.hasPendingRemoteScreenLaunchTokenLocked(machine.id, launchOwner.launchToken)
                        if (!preservedDirectDemoLaunch) {
                            val removed = runtime.removePendingRemoteScreenLaunchLocked(machine.id, launchOwner)
                            if (removed) {
                                reconcileActiveRemoteScreenAfterRollbackLocked(machine.id, launchOwner)
                            }
                            closeStaleLaunch = if (runtime.remoteScreenFocusEpoch != capturedFocusEpoch) {
                                canSafelyCloseExcludedRemoteScreenLocked(machine.id, capturedFocusEpoch)
                            } else {
                                runtime.lifecycleGen == capturedHubGen &&
                                    !runtime.hasPendingRemoteScreenLaunchLocked(machine.id) &&
                                    runtime.relocalizedMountedRemoteScreens.none { it.machineId == machine.id } &&
                                    runtime.attachedRemoteScreens.none {
                                        it.machineId == machine.id && it.focusEpoch >= runtime.remoteScreenFocusEpoch
                                    }
                            }
                        }
                    }
                }
                if (closeStaleLaunch) {
                    PicoOsHooks.closeDetachedRemoteScreenWindow(context, machine.id)
                }
            } else {
                synchronized(runtime.hubStorageLock) {
                    val removed = runtime.removePendingRemoteScreenLaunchLocked(machine.id, launchOwner)
                    if (removed) {
                        reconcileActiveRemoteScreenAfterRollbackLocked(machine.id, launchOwner)
                    }
                }
            }
        }
    }

    fun toggleRemoteScreenViewOnly(machineId: String? = null, expectedHubGen: Long? = null) {
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return
            state.update { current ->
                val target = if (machineId == null) current.remoteScreenTarget else current.remoteScreenTargetFor(machineId)
                if (target == null) return@update current
                val updated = target.copy(viewOnly = !target.viewOnly)
                current.copy(remoteScreenTargets = current.remoteScreenTargets + (target.machineId to updated))
            }
        }
    }

    fun setRemoteScreenPhase(
        machineId: String,
        phase: ScreenPhase,
        expectedHubGen: Long? = null,
        expectedFocusEpoch: Long? = null,
        attachmentId: Long? = null,
        expectedRouteEpoch: Long? = null,
    ) {
        val cleanId = machineId.trim()
        if (cleanId.isEmpty()) return
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return
            val minEpoch = runtime.remoteScreenFocusEpoch
            if (expectedFocusEpoch != null && expectedFocusEpoch < minEpoch) return
            if (expectedRouteEpoch != null && expectedRouteEpoch != runtime.remoteScreenRouteEpoch) return
            val effectivePhase = if (attachmentId != null) {
                val att = runtime.attachedRemoteScreens.firstOrNull {
                    it.id == attachmentId && it.machineId == cleanId && it.focusEpoch >= minEpoch
                } ?: return
                att.phase = phase
                runtime.effectiveRemoteScreenPhaseLocked(cleanId)
            } else {
                runtime.attachedRemoteScreens
                    .lastOrNull { it.machineId == cleanId && it.focusEpoch >= minEpoch }
                    ?.let { it.phase = phase }
                phase
            }
            state.update { current -> RemoteScreenTargets.withPhase(current, cleanId, effectivePhase) }
        }
    }

    fun resetRemoteScreenPhase(
        machineId: String,
        expectedHubGen: Long? = null,
        expectedFocusEpoch: Long? = null,
        attachmentId: Long? = null,
        expectedRouteEpoch: Long? = null,
    ) {
        val cleanId = machineId.trim()
        if (cleanId.isEmpty()) return
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return
            val minEpoch = runtime.remoteScreenFocusEpoch
            if (expectedFocusEpoch != null && expectedFocusEpoch < minEpoch) return
            if (expectedRouteEpoch != null && expectedRouteEpoch != runtime.remoteScreenRouteEpoch) return
            val effectivePhase = if (attachmentId != null) {
                val att = runtime.attachedRemoteScreens.firstOrNull {
                    it.id == attachmentId && it.machineId == cleanId && it.focusEpoch >= minEpoch
                } ?: return
                att.phase = ScreenPhase.Unknown
                runtime.effectiveRemoteScreenPhaseLocked(cleanId)
            } else {
                runtime.attachedRemoteScreens
                    .filter { it.machineId == cleanId && it.focusEpoch >= minEpoch }
                    .forEach { it.phase = ScreenPhase.Unknown }
                ScreenPhase.Unknown
            }
            state.update { current ->
                val existing = current.remoteScreenTargets[cleanId] ?: return@update current
                if (existing.phase == effectivePhase) current
                else current.copy(remoteScreenTargets = current.remoteScreenTargets + (cleanId to existing.copy(phase = effectivePhase)))
            }
        }
    }

    fun attachRemoteScreenWindow(
        machineId: String,
        expectedHubGen: Long? = null,
        launchFocusEpoch: Long? = null,
        launchLayoutVersion: Long? = null,
        launchToken: Long? = null,
    ): Long? {
        val cleanId = machineId.trim()
        if (cleanId.isEmpty()) return null
        return synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) return null
            val matchesPendingToken = launchToken != null &&
                runtime.hasPendingRemoteScreenLaunchTokenLocked(cleanId, launchToken)
            val relocIdx = if (matchesPendingToken) {
                -1
            } else {
                runtime.relocalizedMountedRemoteScreens.indexOfFirst { entry ->
                    entry.machineId == cleanId &&
                        entry.launchLayoutVersion == launchLayoutVersion &&
                        entry.launchToken == launchToken
                }
            }
            val allowedByRelocalization = relocIdx >= 0
            if (launchLayoutVersion != null && launchLayoutVersion != runtime.presetLayoutVersion && !allowedByRelocalization) {
                return null
            }
            if (allowedByRelocalization) {
                runtime.relocalizedMountedRemoteScreens.removeAt(relocIdx)
            }
            val id = ++runtime.nextRemoteScreenAttachmentId
            val epoch = launchFocusEpoch ?: runtime.remoteScreenFocusEpoch
            if (epoch >= runtime.remoteScreenFocusEpoch && !allowedByRelocalization) {
                runtime.consumePendingRemoteScreenLaunchLocked(
                    machineId = cleanId,
                    launchToken = launchToken,
                    launchLayoutVersion = launchLayoutVersion,
                )
            }
            runtime.attachedRemoteScreens.add(
                SpatialHubRuntime.RemoteScreenAttachment(
                    id = id,
                    hubGen = runtime.lifecycleGen,
                    machineId = cleanId,
                    focusEpoch = epoch,
                    launchLayoutVersion = launchLayoutVersion,
                    launchToken = launchToken,
                ),
            )
            if (epoch >= runtime.remoteScreenFocusEpoch) {
                state.update { current ->
                    val isOnline = cleanId in current.onlineMachineIds
                    when {
                        current.activeRemoteScreenMachineId == null && isOnline -> {
                            runtime.activeRemoteScreenLaunchToken = null
                            current.copy(activeRemoteScreenMachineId = cleanId)
                        }
                        current.activeRemoteScreenMachineId == cleanId -> {
                            val activeTok = runtime.activeRemoteScreenLaunchToken
                            if (activeTok != null && !runtime.hasPendingRemoteScreenLaunchTokenLocked(cleanId, activeTok)) {
                                runtime.activeRemoteScreenLaunchToken = null
                            }
                            current
                        }
                        else -> current
                    }
                }
            }
            id
        }
    }

    fun detachRemoteScreenWindow(
        machineId: String,
        expectedHubGen: Long? = null,
        attachmentId: Long? = null,
        finalContainerDispose: Boolean = false,
    ) {
        val cleanId = machineId.trim()
        if (cleanId.isEmpty()) return
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.lifecycleGen != expectedHubGen) {
                if (!finalContainerDispose) return
                val relocIdx = if (attachmentId != null) {
                    runtime.relocalizedMountedRemoteScreens.indexOfFirst {
                        it.machineId == cleanId && it.hubGen == expectedHubGen && it.id == attachmentId
                    }
                } else {
                    runtime.relocalizedMountedRemoteScreens.indexOfLast {
                        it.machineId == cleanId && it.hubGen == expectedHubGen
                    }
                }
                if (relocIdx < 0) return
                runtime.relocalizedMountedRemoteScreens.removeAt(relocIdx)
                val minEpoch = runtime.remoteScreenFocusEpoch
                val hasSaveable = runtime.attachedRemoteScreens.any {
                    it.machineId == cleanId && it.focusEpoch >= minEpoch
                }
                val hasReloc = runtime.relocalizedMountedRemoteScreens.any { it.machineId == cleanId }
                val hasActivePendingOwner = runtime.activeRemoteScreenLaunchToken?.let {
                    runtime.hasPendingRemoteScreenLaunchTokenLocked(cleanId, it)
                } == true
                if (!hasSaveable && !hasReloc && !hasActivePendingOwner) {
                    state.update { current ->
                        if (current.activeRemoteScreenMachineId != cleanId) {
                            current
                        } else {
                            current.copy(activeRemoteScreenMachineId = fallbackOnlineRemoteScreenIdLocked(current, markPromoted = true))
                        }
                    }
                }
                return
            }
            val idx = if (attachmentId != null) {
                runtime.attachedRemoteScreens.indexOfFirst { it.id == attachmentId }
            } else {
                runtime.attachedRemoteScreens.indexOfLast { it.machineId == cleanId }
            }
            val removedAttachment = if (idx >= 0) {
                runtime.attachedRemoteScreens.removeAt(idx)
            } else {
                null
            }
            val minEpoch = runtime.remoteScreenFocusEpoch
            val removedWasCurrentEpoch = removedAttachment != null && removedAttachment.focusEpoch >= minEpoch
            val hasSaveableForMachine = runtime.attachedRemoteScreens.any {
                it.machineId == cleanId && it.focusEpoch >= minEpoch
            }
            // Preserve an explicit active pending launch token (e.g., newer direct A3 launched while older A2
            // was mounted), but recompute fallback if no valid active pending owner remains for this machine.
            val hasActivePendingOwner = runtime.activeRemoteScreenLaunchToken?.let {
                runtime.hasPendingRemoteScreenLaunchTokenLocked(cleanId, it)
            } == true
            val hasRelocalizedForMachine = runtime.relocalizedMountedRemoteScreens.any { it.machineId == cleanId }
            state.update { current ->
                var next = current
                if (!hasSaveableForMachine && !hasActivePendingOwner && !hasRelocalizedForMachine) {
                    if (next.activeRemoteScreenMachineId == cleanId) {
                        val fallbackId = runtime.fallbackOnlineRemoteScreenIdLocked(current.onlineMachineIds, markPromoted = true)
                        next = next.copy(activeRemoteScreenMachineId = fallbackId)
                    }
                    if (removedWasCurrentEpoch) {
                        val activePresetMatchesMachine = next.activeCustomDeskPresetId?.let { activeId ->
                            next.customDeskPresets.firstOrNull { it.id == activeId }
                                ?.snapshot?.remoteScreenMachineId == cleanId
                        } == true
                        if (activePresetMatchesMachine) {
                            next = next.copy(activeCustomDeskPresetId = null)
                        }
                    }
                }
                val existingTarget = next.remoteScreenTargets[cleanId]
                if (existingTarget != null) {
                    val nextPhase = runtime.effectiveRemoteScreenPhaseLocked(cleanId)
                    if (existingTarget.phase != nextPhase) {
                        next = next.copy(
                            remoteScreenTargets = next.remoteScreenTargets + (cleanId to existingTarget.copy(phase = nextPhase)),
                        )
                    }
                }
                next
            }
        }
    }

    /** Caller MUST hold [runtime.hubStorageLock]. */
    fun canSafelyCloseExcludedOverviewLocked(): Boolean =
        runtime.overviewExcludedByFocus &&
            runtime.attachedOverviews.none { it.focusEpoch >= runtime.overviewFocusEpoch }

    /** Caller MUST hold [runtime.hubStorageLock]. */
    fun canSafelyCloseExcludedRemoteScreenLocked(
        machineId: String,
        excludedFocusEpoch: Long?,
    ): Boolean {
        val staleEpoch = excludedFocusEpoch == null || excludedFocusEpoch < runtime.remoteScreenFocusEpoch
        if (!staleEpoch) return false
        if (runtime.hasPendingRemoteScreenLaunchLocked(machineId)) return false
        if (runtime.relocalizedMountedRemoteScreens.any { it.machineId == machineId }) return false
        return runtime.attachedRemoteScreens.none {
            it.machineId == machineId && it.focusEpoch >= runtime.remoteScreenFocusEpoch
        }
    }

    fun closeExcludedOverviewWindowIfStale(context: Context) {
        val shouldClose = synchronized(runtime.hubStorageLock) { canSafelyCloseExcludedOverviewLocked() }
        if (shouldClose) PicoOsHooks.closeOverviewWindow(context)
    }

    fun closeExcludedDetachedAgentWindowIfStale(
        context: Context,
        sessionKey: SessionKey,
        excludedFocusEpoch: Long?,
    ) {
        val shouldClose = synchronized(runtime.hubStorageLock) {
            sessionStreamCoordinator.canSafelyCloseExcludedDetachedLocked(sessionKey, excludedFocusEpoch)
        }
        if (shouldClose) PicoOsHooks.closeDetachedAgentWindow(context, sessionKey.machineId, sessionKey.sessionId)
    }

    fun closeExcludedRemoteScreenWindowIfStale(
        context: Context,
        machineId: String,
        excludedFocusEpoch: Long?,
    ) {
        val shouldClose = synchronized(runtime.hubStorageLock) {
            canSafelyCloseExcludedRemoteScreenLocked(machineId, excludedFocusEpoch)
        }
        if (shouldClose) PicoOsHooks.closeDetachedRemoteScreenWindow(context, machineId)
    }

    fun closeRevokedDetachedAgentWindowIfStale(
        context: Context,
        sessionKey: SessionKey,
    ) {
        val shouldClose = synchronized(runtime.hubStorageLock) {
            sessionStreamCoordinator.canSafelyCloseRevokedDetachedLocked(sessionKey)
        }
        if (shouldClose) PicoOsHooks.closeDetachedAgentWindow(context, sessionKey.machineId, sessionKey.sessionId)
    }

    fun closeRevokedRemoteScreenWindowIfStale(
        context: Context,
        machineId: String,
    ) {
        val shouldClose = synchronized(runtime.hubStorageLock) {
            !runtime.hasPendingRemoteScreenLaunchLocked(machineId) &&
                runtime.relocalizedMountedRemoteScreens.none { it.machineId == machineId } &&
                runtime.attachedRemoteScreens.none {
                    it.machineId == machineId && it.focusEpoch >= runtime.remoteScreenFocusEpoch
                }
        }
        if (shouldClose) PicoOsHooks.closeDetachedRemoteScreenWindow(context, machineId)
    }

    fun attachOverviewWindow(
        launchFocusEpoch: Long? = null,
        context: Context? = null,
    ): Long? {
        var closeStale = false
        val attachmentId = synchronized(runtime.hubStorageLock) {
            val focusExcluded = runtime.overviewExcludedByFocus ||
                (launchFocusEpoch != null && launchFocusEpoch < runtime.overviewFocusEpoch)
            if (focusExcluded) {
                closeStale = canSafelyCloseExcludedOverviewLocked()
                return@synchronized null
            }
            runtime.nextOverviewAttachmentId += 1L
            val id = runtime.nextOverviewAttachmentId
            val effectiveEpoch = launchFocusEpoch ?: runtime.overviewFocusEpoch
            runtime.attachedOverviews += SpatialHubRuntime.OverviewAttachment(id = id, focusEpoch = effectiveEpoch)
            runtime.pendingOverviewLaunch = null
            state.update { if (it.overviewWindowOpen) it else it.copy(overviewWindowOpen = true) }
            onReconcileMachinesPeriodicRefreshLocked()
            id
        }
        if (closeStale && context != null) {
            PicoOsHooks.closeOverviewWindow(context)
        }
        return attachmentId
    }

    fun detachOverviewWindow(attachmentId: Long? = null) {
        synchronized(runtime.hubStorageLock) {
            val minEpoch = runtime.overviewFocusEpoch
            val removedWasCurrentEpoch: Boolean
            if (attachmentId != null) {
                val idx = runtime.attachedOverviews.indexOfFirst { it.id == attachmentId }
                if (idx < 0) return
                val removed = runtime.attachedOverviews.removeAt(idx)
                removedWasCurrentEpoch = removed.focusEpoch >= minEpoch
            } else {
                removedWasCurrentEpoch = runtime.attachedOverviews.any { it.focusEpoch >= minEpoch }
                runtime.attachedOverviews.clear()
            }
            val stillOpen = runtime.attachedOverviews.any { it.focusEpoch >= minEpoch }
            state.update { current ->
                val clearPreset = removedWasCurrentEpoch && !stillOpen &&
                    current.activeCustomDeskPresetId?.let { activeId ->
                        current.customDeskPresets.firstOrNull { it.id == activeId }
                            ?.snapshot?.overviewOpen == true
                    } == true
                if (current.overviewWindowOpen == stillOpen && !clearPreset) {
                    current
                } else {
                    current.copy(
                        overviewWindowOpen = stillOpen,
                        activeCustomDeskPresetId = if (clearPreset) null else current.activeCustomDeskPresetId,
                    )
                }
            }
            onReconcileMachinesPeriodicRefreshLocked()
        }
    }

    fun setOverviewWindowOpen(
        open: Boolean,
        launchFocusEpoch: Long? = null,
        context: Context? = null,
    ): Boolean = if (open) {
        attachOverviewWindow(launchFocusEpoch = launchFocusEpoch, context = context) != null
    } else {
        detachOverviewWindow(attachmentId = null)
        true
    }

    fun handleOpenRemoteScreenIntent(context: Context, requestedMachineId: String?) {
        val requestedId = requestedMachineId?.trim()?.takeIf(String::isNotEmpty)
        var resolvedMachine: Machine? = null
        var fallbackTargetId: String? = null
        var capturedGen: Long? = null
        var capturedFocusEpoch: Long? = null
        var fallbackHubGen = 0L
        var fallbackEpoch = 0L
        var fallbackLaunchOwner: SpatialHubRuntime.RemoteScreenLaunchOwnership? = null
        synchronized(runtime.hubStorageLock) {
            val current = state.value
            val machine = RemoteScreenTargets.machineForRequest(current, requestedId)
            val boundId = requestedId ?: machine?.id ?: current.activeRemoteScreenMachineId
            val isDemo = current.workspaceMode == WorkspaceMode.Demo
            val isUnpaired = current.workspaceMode == WorkspaceMode.Unpaired
            when {
                machine != null && (isDemo || machine.online) -> {
                    resolvedMachine = machine
                    capturedGen = runtime.lifecycleGen
                }
                boundId != null -> {
                    fallbackTargetId = boundId
                    fallbackHubGen = runtime.lifecycleGen
                    fallbackEpoch = runtime.remoteScreenFocusEpoch
                    val owner = SpatialHubRuntime.RemoteScreenLaunchOwnership(
                        layoutVersion = runtime.presetLayoutVersion,
                        fromPreset = false,
                        launchToken = ++runtime.nextRemoteScreenLaunchToken,
                    )
                    fallbackLaunchOwner = owner
                    capturedGen = if (isUnpaired) null else fallbackHubGen
                    capturedFocusEpoch = if (isUnpaired) null else fallbackEpoch
                    runtime.recordPendingRemoteScreenLaunchLocked(boundId, owner)
                }
            }
        }
        val machineToOpen = resolvedMachine
        val fallbackId = fallbackTargetId
        when {
            machineToOpen != null -> openRemoteScreenWindow(context, machineToOpen, expectedHubGen = capturedGen)
            fallbackId != null -> {
                val launched = PicoOsHooks.openDetachedRemoteScreenWindow(
                    context = context,
                    machineId = fallbackId,
                    expectedHubGen = capturedGen,
                    focusEpoch = capturedFocusEpoch,
                    launchToken = fallbackLaunchOwner?.launchToken,
                )
                var closeStaleFallback = false
                synchronized(runtime.hubStorageLock) {
                    if (!launched) {
                        val owner = fallbackLaunchOwner
                        if (owner != null && runtime.removePendingRemoteScreenLaunchLocked(fallbackId, owner)) {
                            reconcileActiveRemoteScreenAfterRollbackLocked(fallbackId, owner)
                        }
                    } else if (capturedFocusEpoch != null &&
                        (runtime.lifecycleGen != fallbackHubGen || runtime.remoteScreenFocusEpoch != fallbackEpoch)
                    ) {
                        closeStaleFallback = canSafelyCloseExcludedRemoteScreenLocked(fallbackId, capturedFocusEpoch)
                    }
                }
                if (closeStaleFallback) {
                    PicoOsHooks.closeDetachedRemoteScreenWindow(context, fallbackId)
                }
            }
        }
    }
}
