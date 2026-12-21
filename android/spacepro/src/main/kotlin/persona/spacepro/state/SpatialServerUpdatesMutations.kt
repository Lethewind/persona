package persona.spacepro.state

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import persona.core.contracts.api.HubUpdateActionUnsupportedException
import persona.core.contracts.api.HubUpdateConflictException
import persona.core.contracts.api.HubUpdateRecord
import persona.core.contracts.api.HubUpdateStatus
import persona.core.contracts.api.HubUpdates
import persona.core.contracts.api.HubUpdatesUnsupported
import persona.core.hub.OkHttpHubConnection
import persona.spacepro.state.SpatialServerUpdatesCoordinator.HttpCausalSnapshot

internal fun SpatialServerUpdatesCoordinator.startServerUpdate(
    now: Boolean = false,
    expectedHubGen: Long? = null,
    expectedCandidate: UpdateCandidateFingerprint? = null,
) {
    val hubGen: Long
    val seq: Long
    val activeScope: CoroutineScope
    val resolvedApi: ResolvedUpdatesApi?
    val isOverride: Boolean
    val candidateToStart: UpdateCandidateFingerprint
    synchronized(runtime.hubStorageLock) {
        if (expectedHubGen != null && runtime.currentGenLocked() != expectedHubGen) return
        val current = runtime.state.value
        val mode = current.workspaceMode
        if (runtime.isUnavailableMode(mode)) return
        if (current.serverSettings.updatesLoading || current.serverSettings.updatesBusy) return
        if (current.serverSettings.updatesStatusStale) return
        val existingStatus = current.serverSettings.updateStatus
        val currentFingerprint = SpatialServerSettingsModel.candidateFingerprint(existingStatus)
        if (expectedCandidate != null && currentFingerprint != expectedCandidate) {
            if (currentFingerprint != null && SpatialServerSettingsModel.canStartUpdate(existingStatus)) {
                runtime.state.update { ui ->
                    ui.copy(
                        serverSettings = ui.serverSettings.copy(
                            updatesError = "server_update_candidate_changed",
                        ),
                    )
                }
            }
            return
        }
        if (!SpatialServerSettingsModel.canStartUpdate(existingStatus)) return
        candidateToStart = currentFingerprint ?: return
        hubGen = runtime.currentGenLocked()
        if (mode == WorkspaceMode.Demo) {
            updatesSeq += 1L
            resetPushBufferLocked()
            clearActivePreflightLocked()
            updatesJob?.cancel()
            updatesJob = null
            activeUpdatesOp = SpatialServerUpdatesCoordinator.ActiveUpdatesOp.None
            val nextVersion = existingStatus?.latest?.version?.takeIf(String::isNotBlank) ?: "1.14.2"
            val nextBuild = existingStatus?.latest?.build ?: 1402L
            val updated = existingStatus!!.copy(
                version = nextVersion,
                build = nextBuild,
                latest = existingStatus.latest?.copy(newer = false),
                state = "updated",
                error = null,
            )
            val record = HubUpdateRecord(
                fromVersion = existingStatus.version,
                toVersion = nextVersion,
                toBuild = nextBuild,
                result = "updated",
                auto = false,
            )
            runtime.state.update { ui ->
                ui.copy(
                    serverSettings = ui.serverSettings.copy(
                        updatesBusy = false,
                        updateStatus = updated,
                        updateHistory = listOf(record) + ui.serverSettings.updateHistory,
                        pendingCompatConfirmStatus = null,
                        pendingCompatNow = false,
                        updatesError = null,
                        updatesHardBlocked = false,
                    ),
                )
            }
            return
        }
        isOverride = runtime.hubUpdatesOverride != null
        resolvedApi = runtime.buildUpdatesApiLocked(hubGen)
        if (resolvedApi == null) {
            runtime.state.update { ui ->
                ui.copy(
                    serverSettings = ui.serverSettings.copy(
                        updatesError = "hub_err_unreachable",
                    ),
                )
            }
            return
        }
        updatesSeq += 1L
        seq = updatesSeq
        resetPushBufferLocked()
        clearActivePreflightLocked()
        updatesJob?.cancel()
        updatesJob = null
        activeUpdatesOp = SpatialServerUpdatesCoordinator.ActiveUpdatesOp.Start
        dismissedCompatToken = null
        dismissedCompatCandidate = null
        dismissedCompatUpgrade = null
        activePreflightExpectedCandidate = candidateToStart
        activePreflightConfirmToken = null
        activePreflightExpectedUpgrade = existingStatus?.upgrade
        activePreflightExpectedRawToken = existingStatus?.confirmClientCompat?.trim()?.takeIf(String::isNotEmpty)
        preflightInvalidatedByPush = false
        activeScope = runtime.activeScopeLocked() ?: runtime.defaultScope
        runtime.state.update { ui ->
            ui.copy(
                serverSettings = ui.serverSettings.copy(
                    updatesLoading = false,
                    updatesBusy = true,
                    updatesChecking = false,
                    pendingCompatConfirmStatus = null,
                    pendingCompatNow = false,
                    updatesError = null,
                    updatesHardBlocked = false,
                ),
            )
        }
    }
    val (api, conn, isRouteCurrent) = resolvedApi ?: return
    launchStartUpdate(
        hubGen = hubGen,
        seq = seq,
        activeScope = activeScope,
        api = api,
        conn = conn,
        isRouteCurrent = isRouteCurrent,
        isOverride = isOverride,
        now = now,
        confirmClientCompat = null,
        expectedCandidate = candidateToStart,
    )
}

internal fun SpatialServerUpdatesCoordinator.confirmClientCompatUpdate(
    expectedConfirmToken: String,
    expectedHubGen: Long? = null,
    expectedCandidate: UpdateCandidateFingerprint? = null,
) {
    val requiredToken = expectedConfirmToken.trim()
    if (requiredToken.isEmpty()) return
    val hubGen: Long
    val seq: Long
    val activeScope: CoroutineScope
    val resolvedApi: ResolvedUpdatesApi?
    val isOverride: Boolean
    val confirmToken: String
    val confirmPendingStatus: HubUpdateStatus
    val confirmCandidate: UpdateCandidateFingerprint?
    val now: Boolean
    synchronized(runtime.hubStorageLock) {
        if (expectedHubGen != null && runtime.currentGenLocked() != expectedHubGen) return
        val current = runtime.state.value
        val mode = current.workspaceMode
        if (mode !is WorkspaceMode.Live || runtime.isUnavailableMode(mode)) return
        val ss = current.serverSettings
        if (ss.updatesLoading || ss.updatesBusy || ss.updatesStatusStale) return
        if (ss.updatesHardBlocked || ss.updateStatus?.isHardBlocked == true || ss.updateStatus?.canUpdate == false) return
        if (SpatialServerSettingsModel.isFailedStatus(ss.updateStatus)) return
        if (SpatialServerSettingsModel.isInProgress(ss.updateStatus)) return
        val pending = ss.pendingCompatConfirmStatus ?: return
        if (!SpatialServerSettingsModel.canConfirmClientCompat(pending)) return
        confirmToken = pending.confirmClientCompat ?: return
        if (confirmToken != requiredToken) return
        confirmPendingStatus = pending
        confirmCandidate = SpatialServerSettingsModel.candidateFingerprint(pending)
        if (expectedCandidate != null && expectedCandidate != confirmCandidate) return
        now = ss.pendingCompatNow
        hubGen = runtime.currentGenLocked()
        isOverride = runtime.hubUpdatesOverride != null
        resolvedApi = runtime.buildUpdatesApiLocked(hubGen)
        if (resolvedApi == null) {
            runtime.state.update { ui ->
                ui.copy(
                    serverSettings = ui.serverSettings.copy(
                        updatesError = "hub_err_unreachable",
                    ),
                )
            }
            return
        }
        updatesSeq += 1L
        seq = updatesSeq
        resetPushBufferLocked()
        activePreflightExpectedCandidate = confirmCandidate
        activePreflightConfirmToken = confirmToken
        activePreflightExpectedUpgrade = pending.upgrade
        activePreflightExpectedRawToken = confirmToken
        preflightInvalidatedByPush = false
        updatesJob?.cancel()
        updatesJob = null
        activeUpdatesOp = SpatialServerUpdatesCoordinator.ActiveUpdatesOp.Start
        activeScope = runtime.activeScopeLocked() ?: runtime.defaultScope
        runtime.state.update { ui ->
            ui.copy(
                serverSettings = ui.serverSettings.copy(
                    updatesLoading = false,
                    updatesBusy = true,
                    pendingCompatConfirmStatus = null,
                    pendingCompatNow = false,
                    updatesError = null,
                ),
            )
        }
    }
    val (api, conn, isRouteCurrent) = resolvedApi ?: return
    launchStartUpdate(
        hubGen = hubGen,
        seq = seq,
        activeScope = activeScope,
        api = api,
        conn = conn,
        isRouteCurrent = isRouteCurrent,
        isOverride = isOverride,
        now = now,
        confirmClientCompat = confirmToken,
        expectedCandidate = confirmCandidate,
        confirmPendingStatus = confirmPendingStatus,
    )
}

internal fun SpatialServerUpdatesCoordinator.dismissClientCompatConfirmation(
    expectedHubGen: Long? = null,
    expectedConfirmToken: String? = null,
    expectedCandidate: UpdateCandidateFingerprint? = null,
) {
    synchronized(runtime.hubStorageLock) {
        if (expectedHubGen != null && runtime.currentGenLocked() != expectedHubGen) return
        val pending = runtime.state.value.serverSettings.pendingCompatConfirmStatus ?: return
        val pendingToken = pending.confirmClientCompat?.trim()?.takeIf(String::isNotEmpty)
        if (expectedConfirmToken != null) {
            val requiredToken = expectedConfirmToken.trim()
            if (requiredToken.isEmpty() || pendingToken != requiredToken) return
        }
        val pendingFp = SpatialServerSettingsModel.candidateFingerprint(pending)
        if (expectedCandidate != null && expectedCandidate != pendingFp) return
        dismissedCompatToken = pendingToken
        dismissedCompatCandidate = if (dismissedCompatToken != null) pendingFp else null
        dismissedCompatUpgrade = if (dismissedCompatToken != null) pending.upgrade else null
        runtime.state.update { ui ->
            ui.copy(
                serverSettings = ui.serverSettings.copy(
                    pendingCompatConfirmStatus = null,
                    pendingCompatNow = false,
                ),
            )
        }
    }
}

private fun SpatialServerUpdatesCoordinator.launchStartUpdate(
    hubGen: Long,
    seq: Long,
    activeScope: CoroutineScope,
    api: HubUpdates,
    conn: OkHttpHubConnection?,
    isRouteCurrent: () -> Boolean,
    isOverride: Boolean,
    now: Boolean,
    confirmClientCompat: String?,
    expectedCandidate: UpdateCandidateFingerprint? = null,
    confirmPendingStatus: HubUpdateStatus? = null,
) {
    val job = activeScope.launch {
        val previousStatus = synchronized(runtime.hubStorageLock) { runtime.state.value.serverSettings.updateStatus }
        var preflightStatus: HubUpdateStatus? = null
        suspend fun abortBeforeStart(
            baselineStatus: HubUpdateStatus,
            forceRecheck: Boolean,
            baselineCausalSnapshot: HttpCausalSnapshot = HttpCausalSnapshot(),
        ) {
            val reconciled = reconcileStatusAgainstBufferedPushes(
                hubGen = hubGen,
                seq = seq,
                api = api,
                conn = conn,
                isOverride = isOverride,
                previousStatus = previousStatus,
                initialStatus = baselineStatus,
                forceInitialRecheck = forceRecheck,
                initialCausalSnapshot = baselineCausalSnapshot,
                isRouteCurrent = isRouteCurrent,
            ) ?: return
            var historyRefreshSeq: Long? = null
            var triggerDeferredCompatRefresh = false
            synchronized(runtime.hubStorageLock) {
                if (!runtime.isCurrentHubGen(hubGen) || updatesSeq != seq || runtime.isUnavailableMode(runtime.state.value.workspaceMode)) return
                val dispatchedWrite = activeUpdatesDispatchedWrite
                updatesJob = null
                activeUpdatesOp = SpatialServerUpdatesCoordinator.ActiveUpdatesOp.None
                if (!isRouteCurrent()) {
                    consumeResidualPushConflictLocked(
                        committedStatus = null,
                        previousStatus = previousStatus,
                    )
                    runtime.state.update { current ->
                        current.copy(
                            serverSettings = current.serverSettings.copy(
                                updatesLoading = false,
                                updatesBusy = false,
                                updatesChecking = false,
                                updatesStatusStale = true,
                                updateHistoryStale = true,
                                pendingCompatConfirmStatus = null,
                                pendingCompatNow = false,
                                updatesError = if (dispatchedWrite) "settings_err_uncertain" else "hub_err_transport",
                            ),
                        )
                    }
                    return
                }
                val hadDeferredRedactedCompat = deferredRedactedCompatWarningNeedsRefresh
                val abortCommitted = when {
                    reconciled.statusResult.isSuccess -> reconciled.statusResult.getOrNull()
                    reconciled.statusResult.exceptionOrNull() is HubUpdatesUnsupported -> null
                    else -> baselineStatus.takeUnless(::isBehindObservedRevisionLocked)
                }
                val (residualStatusConflict, residualHistoryConflict) = consumeResidualPushConflictLocked(
                    committedStatus = abortCommitted,
                    previousStatus = previousStatus,
                    authoritativeCommitSucceeded = reconciled.statusResult.isSuccess ||
                        reconciled.statusResult.exceptionOrNull() is HubUpdatesUnsupported,
                    confirmedUnfamiliarBlockSeq = reconciled.confirmedUnfamiliarBlockSeq,
                )
                triggerDeferredCompatRefresh = hadDeferredRedactedCompat &&
                    reconciled.statusResult.exceptionOrNull() !is HubUpdatesUnsupported &&
                    (reconciled.statusResult.isFailure || residualStatusConflict)
                if (reconciled.statusResult.isSuccess) {
                    val resolved = reconciled.statusResult.getOrThrow()
                    val actionableCandidate = SpatialServerSettingsModel.canStartUpdate(resolved) &&
                        SpatialServerSettingsModel.candidateFingerprint(resolved) != null
                    val needsHistoryRefresh = reconciled.historyInvalidated || residualHistoryConflict
                    if (needsHistoryRefresh) {
                        historyRefreshSeq = invalidateUpdateHistoryLocked()
                    }
                    runtime.state.update { current ->
                        val ss = current.serverSettings
                        val lateCompat = if (residualStatusConflict) null else pendingCompatFromStatusLocked(resolved)
                        current.copy(
                            serverSettings = ss.copy(
                                updatesLoading = false,
                                updatesBusy = false,
                                updatesChecking = false,
                                updateStatus = resolved,
                                updatesStatusStale = SpatialServerSettingsModel.isFailedStatus(resolved) || residualStatusConflict,
                                updateHistoryStale = if (needsHistoryRefresh) true else ss.updateHistoryStale,
                                pendingCompatConfirmStatus = lateCompat,
                                pendingCompatNow = false,
                                updatesHardBlocked = resolved.isHardBlocked,
                                updatesError = when {
                                    residualStatusConflict -> "server_update_sync_stale"
                                    actionableCandidate -> "server_update_candidate_changed"
                                    else -> null
                                },
                            ),
                        )
                    }
                } else {
                    val recErr = reconciled.statusResult.exceptionOrNull()!!
                    if (recErr is HubUpdatesUnsupported) {
                        val _ = invalidateUpdateHistoryLocked()
                        runtime.state.update { current ->
                            current.copy(
                                serverSettings = current.serverSettings.copy(
                                    updatesLoading = false,
                                    updatesBusy = false,
                                    updatesChecking = false,
                                    updatesSupported = false,
                                    updateStatus = null,
                                    updatesStatusStale = false,
                                    updateHistory = emptyList(),
                                    updateHistoryStale = false,
                                    pendingCompatConfirmStatus = null,
                                    pendingCompatNow = false,
                                    updatesError = null,
                                    updatesHardBlocked = false,
                                ),
                            )
                        }
                    } else {
                        val needsHistoryRefresh = reconciled.historyInvalidated || residualHistoryConflict
                        if (needsHistoryRefresh) {
                            historyRefreshSeq = invalidateUpdateHistoryLocked()
                        }
                        runtime.state.update { current ->
                            val ss = current.serverSettings
                            current.copy(
                                serverSettings = ss.copy(
                                    updatesLoading = false,
                                    updatesBusy = false,
                                    updatesChecking = false,
                                    updatesStatusStale = true,
                                    updateHistoryStale = if (needsHistoryRefresh) true else ss.updateHistoryStale,
                                    pendingCompatConfirmStatus = null,
                                    pendingCompatNow = false,
                                    updatesError = runtime.formatSettingsError(recErr, current.selectedLanguageTag),
                                ),
                            )
                        }
                    }
                }
            }
            if (triggerDeferredCompatRefresh) {
                refreshUpdates(expectedHubGen = hubGen)
            } else {
                historyRefreshSeq?.let { hSeq ->
                    refreshUpdateHistoryAfterPush(hubGen, hSeq)
                }
            }
        }
        var preflightCausalSnapshot = HttpCausalSnapshot()
        var startCausalSnapshot = HttpCausalSnapshot()
        val outcome: Result<HubUpdateStatus> = try {
            // Revalidate the live candidate before issuing any start request (both unscoped Install and
            // confirmed client-compat Install) so a release or compatibility impact changed on the server
            // before a live push arrives can never be installed without renewed user review.
            if (expectedCandidate != null || confirmClientCompat != null) {
                preflightCausalSnapshot = synchronized(runtime.hubStorageLock) { snapshotHttpCausalStateLocked() }
                val precheck = runCatching {
                    runtime.runNetworkCall(isOverride) {
                        observeHttpStatusForCurrentHubGen(
                            hubGen = hubGen,
                            expectedSeq = seq,
                            status = api.status(),
                            causalSnapshot = preflightCausalSnapshot,
                            isRouteCurrent = isRouteCurrent,
                        )
                    }
                }
                val preErr = precheck.exceptionOrNull()
                runtime.handlePairingExpired(preErr, hubGen, conn, isRouteCurrent)
                currentCoroutineContext().ensureActive()
                if (precheck.isFailure) {
                    var historyRefreshSeq: Long? = null
                    var triggerPreflightCompatRefresh = false
                    synchronized(runtime.hubStorageLock) {
                        if (!runtime.isCurrentHubGen(hubGen) || updatesSeq != seq || runtime.isUnavailableMode(runtime.state.value.workspaceMode)) return@launch
                        updatesJob = null
                        activeUpdatesOp = SpatialServerUpdatesCoordinator.ActiveUpdatesOp.None
                        if (!isRouteCurrent()) {
                            consumeResidualPushConflictLocked(
                                committedStatus = null,
                                previousStatus = previousStatus,
                            )
                            clearActivePreflightLocked()
                            runtime.state.update { current ->
                                current.copy(
                                    serverSettings = current.serverSettings.copy(
                                        updatesLoading = false,
                                        updatesBusy = false,
                                        updatesChecking = false,
                                        updatesStatusStale = true,
                                        updateHistoryStale = true,
                                        pendingCompatConfirmStatus = null,
                                        pendingCompatNow = false,
                                        updatesError = "hub_err_transport",
                                    ),
                                )
                            }
                            return@launch
                        }
                        val hadDeferredRedactedCompat = deferredRedactedCompatWarningNeedsRefresh
                        val (_, residualHistoryConflict) = consumeResidualPushConflictLocked(
                            committedStatus = null,
                            previousStatus = previousStatus,
                        )
                        triggerPreflightCompatRefresh = hadDeferredRedactedCompat && preErr !is HubUpdatesUnsupported
                        clearActivePreflightLocked()
                        if (preErr is HubUpdatesUnsupported) {
                            val _ = invalidateUpdateHistoryLocked()
                        } else if (residualHistoryConflict) {
                            historyRefreshSeq = invalidateUpdateHistoryLocked()
                        }
                        runtime.state.update { current ->
                            val ss = current.serverSettings
                            val next = if (preErr is HubUpdatesUnsupported) {
                                ss.copy(
                                    updatesLoading = false,
                                    updatesBusy = false,
                                    updatesChecking = false,
                                    updatesSupported = false,
                                    updateStatus = null,
                                    updatesStatusStale = false,
                                    updateHistory = emptyList(),
                                    updateHistoryStale = false,
                                    pendingCompatConfirmStatus = null,
                                    pendingCompatNow = false,
                                    updatesError = null,
                                    updatesHardBlocked = false,
                                )
                            } else {
                                ss.copy(
                                    updatesLoading = false,
                                    updatesBusy = false,
                                    updatesChecking = false,
                                    updatesStatusStale = true,
                                    updateHistoryStale = ss.updateHistoryStale || residualHistoryConflict,
                                    pendingCompatConfirmStatus = null,
                                    pendingCompatNow = false,
                                    updatesError = runtime.formatSettingsError(preErr!!, current.selectedLanguageTag),
                                )
                            }
                            current.copy(serverSettings = next)
                        }
                    }
                    if (triggerPreflightCompatRefresh) {
                        refreshUpdates(expectedHubGen = hubGen)
                    } else {
                        historyRefreshSeq?.let { hSeq ->
                            refreshUpdateHistoryAfterPush(hubGen, hSeq)
                        }
                    }
                    return@launch
                }
                val freshStatus = precheck.getOrThrow()
                val (freshCompatible, invalidatedDuringPreflight) = synchronized(runtime.hubStorageLock) {
                    if (!runtime.isCurrentHubGen(hubGen) || updatesSeq != seq || runtime.isUnavailableMode(runtime.state.value.workspaceMode)) return@launch
                    if (!isRouteCurrent()) {
                        updatesJob = null
                        activeUpdatesOp = SpatialServerUpdatesCoordinator.ActiveUpdatesOp.None
                        consumeResidualPushConflictLocked(
                            committedStatus = null,
                            previousStatus = previousStatus,
                        )
                        clearActivePreflightLocked()
                        runtime.state.update { current ->
                            current.copy(
                                serverSettings = current.serverSettings.copy(
                                    updatesLoading = false,
                                    updatesBusy = false,
                                    updatesChecking = false,
                                    updatesStatusStale = true,
                                    updateHistoryStale = true,
                                    pendingCompatConfirmStatus = null,
                                    pendingCompatNow = false,
                                    updatesError = "hub_err_transport",
                                ),
                            )
                        }
                        return@launch
                    }
                    val behindWatermark = isBehindObservedRevisionLocked(freshStatus) ||
                        hasNewerUnfamiliarBlockForStatusLocked(freshStatus, preflightCausalSnapshot)
                    if (!behindWatermark) {
                        preflightStatus = freshStatus
                        recordTokenRequirementLocked(
                            status = freshStatus,
                            authoritativeHttp = true,
                            causalSnapshot = preflightCausalSnapshot,
                        )
                    }
                    val buffered = deferredHubUpdatePush
                    val freshOk = !behindWatermark &&
                        !runtime.state.value.serverSettings.updatesStatusStale &&
                        isStatusCompatibleWithActivePreflightLocked(freshStatus)
                    val invalidated = behindWatermark ||
                        runtime.state.value.serverSettings.updatesStatusStale ||
                        preflightInvalidatedByPush ||
                        (buffered != null && !isStatusCompatibleWithActivePreflightLocked(buffered))
                    if (!freshOk || invalidated) {
                        clearActivePreflightLocked()
                    } else {
                        // Keep any active auto-write replay guard aligned with the authoritative preflight
                        // status so if api.start() fails definitively and publishes safePreflight, both the
                        // auto anchor and visible stale state stay reconciled without leaving a hidden block.
                        reconcileAutoWriteSnapshotWithHttpLocked(status = freshStatus)
                        observedHttpAutoDisagreementDuringOp = false
                    }
                    // Keep activePreflightExpectedCandidate armed across the transition into runtime.runNetworkCall()
                    // until the final atomic pre-dispatch gate right before api.start().
                    freshOk to invalidated
                }
                if (!freshCompatible || invalidatedDuringPreflight) {
                    abortBeforeStart(
                        baselineStatus = freshStatus,
                        forceRecheck = invalidatedDuringPreflight,
                        baselineCausalSnapshot = preflightCausalSnapshot,
                    )
                    return@launch
                }
            }

            var latePreflightAbort = false
            runtime.beforeStartDispatchHookForTest?.invoke()
            val dispatchResult = runCatching {
                runtime.runNetworkCall(isOverride) {
                    synchronized(runtime.hubStorageLock) {
                        if (!runtime.isCurrentHubGen(hubGen) ||
                            updatesSeq != seq ||
                            !isRouteCurrent() ||
                            runtime.isUnavailableMode(runtime.state.value.workspaceMode)
                        ) {
                            throw CancellationException("Server update superseded before dispatch")
                        }
                        val dispatchBaseline = preflightStatus ?: confirmPendingStatus ?: previousStatus
                        val baselineInvalidated = isMutationBaselineInvalidatedLocked(
                            baseline = dispatchBaseline,
                            causalSnapshot = preflightCausalSnapshot,
                            requireMissingCompatTokenCheck = true,
                            providedConfirmClientCompat = confirmClientCompat,
                        )
                        val pushInvalidated = if (expectedCandidate != null || confirmClientCompat != null) {
                            val buffered = deferredHubUpdatePush
                            preflightInvalidatedByPush ||
                                (buffered != null && !isStatusCompatibleWithActivePreflightLocked(buffered))
                        } else {
                            false
                        }
                        clearActivePreflightLocked()
                        if (baselineInvalidated || pushInvalidated) {
                            latePreflightAbort = true
                            return@runNetworkCall null
                        }
                        activeUpdatesDispatchedWrite = true
                        startCausalSnapshot = snapshotHttpCausalStateLocked()
                    }
                    observeHttpStatusForCurrentHubGen(
                        hubGen = hubGen,
                        expectedSeq = seq,
                        status = api.start(now = now, confirmClientCompat = confirmClientCompat),
                        causalSnapshot = startCausalSnapshot,
                        isRouteCurrent = isRouteCurrent,
                    )
                }
            }
            if (latePreflightAbort) {
                abortBeforeStart(
                    baselineStatus = preflightStatus ?: confirmPendingStatus ?: previousStatus!!,
                    forceRecheck = true,
                    baselineCausalSnapshot = preflightCausalSnapshot,
                )
                return@launch
            }
            dispatchResult.map { it!! }
        } finally {
            synchronized(runtime.hubStorageLock) {
                if (updatesSeq == seq) {
                    clearActivePreflightLocked()
                }
            }
        }
        val err = outcome.exceptionOrNull()
        runtime.handlePairingExpired(err, hubGen, conn, isRouteCurrent)
        currentCoroutineContext().ensureActive()
        var finalOutcome = outcome
        var historyInvalidated = preflightStatus != null && shouldInvalidateHistoryOnPush(previousStatus, preflightStatus)
        var conflictAbortedStart = false
        var reconciliationFailed = false
        var reconciledConflictStatus: HubUpdateStatus? = null
        var confirmedBlockSeq = 0L
        if (outcome.isSuccess) {
            val reconciled = reconcileStatusAgainstBufferedPushes(
                hubGen = hubGen,
                seq = seq,
                api = api,
                conn = conn,
                isOverride = isOverride,
                previousStatus = previousStatus,
                initialStatus = outcome.getOrThrow(),
                initialCausalSnapshot = startCausalSnapshot,
                isRouteCurrent = isRouteCurrent,
            ) ?: return@launch
            finalOutcome = reconciled.statusResult
            reconciliationFailed = reconciled.statusResult.isFailure
            historyInvalidated = historyInvalidated || reconciled.historyInvalidated
            confirmedBlockSeq = reconciled.confirmedUnfamiliarBlockSeq
        } else if (err is HubUpdateConflictException) {
            val conflictStatus = err.status.copy(error = null, whyNot = null)
            historyInvalidated = historyInvalidated ||
                shouldInvalidateHistoryOnPush(previousStatus, err.status) ||
                shouldInvalidateHistoryOnPush(previousStatus, conflictStatus)
            var supersededConflict = false
            val conflictNeedsReconcile = synchronized(runtime.hubStorageLock) {
                if (!runtime.isCurrentHubGen(hubGen) || runtime.isUnavailableMode(runtime.state.value.workspaceMode)) return@launch
                if (!isRouteCurrent()) {
                    false
                } else if (updatesSeq != seq) {
                    supersededConflict = true
                    false
                } else {
                    val behindWatermark = isBehindObservedRevisionLocked(conflictStatus) ||
                        SpatialServerSettingsModel.isOlderUpgradeRevision(previousStatus, conflictStatus)
                    val blockedByUnfamiliar = hasNewerUnfamiliarBlockForStatusLocked(conflictStatus, startCausalSnapshot)
                    val hasBufferedPush = receivedAnyHubUpdatePushDuringOp || deferredHubUpdatePush != null
                    if (!behindWatermark) {
                        val activeAutoWrite = lastCommittedAutoWrite
                        if (activeAutoWrite != null && conflictStatus.auto != activeAutoWrite.auto) {
                            observedHttpAutoDisagreementDuringOp = true
                        }
                    }
                    if (!behindWatermark && !blockedByUnfamiliar && !hasBufferedPush) {
                        confirmedBlockSeq = startCausalSnapshot.unfamiliarBlockSeq
                        recordTokenRequirementLocked(
                            status = conflictStatus,
                            authoritativeHttp = true,
                            causalSnapshot = startCausalSnapshot,
                        )
                    } else {
                        if (!behindWatermark) {
                            recordUnfamiliarSourceReplayBlockLocked(conflictStatus)
                        }
                        recordTokenRequirementLocked(conflictStatus, authoritativeHttp = false)
                    }
                    // Reconcile whenever ANY push arrived during start, a newer competing epoch/block arrived,
                    // or the 409 response predates the committed/observed revision watermark so a stale or
                    // blocked 409 can never prematurely retire epochs, regress revision, or arm a superseded banner.
                    hasBufferedPush || behindWatermark || blockedByUnfamiliar
                }
            }
            if (supersededConflict) {
                observeHttpStatusForCurrentHubGen(
                    hubGen = hubGen,
                    expectedSeq = seq,
                    status = conflictStatus,
                    causalSnapshot = startCausalSnapshot,
                    isRouteCurrent = isRouteCurrent,
                )
                return@launch
            }
            if (conflictNeedsReconcile) {
                val reconciled = reconcileStatusAgainstBufferedPushes(
                    hubGen = hubGen,
                    seq = seq,
                    api = api,
                    conn = conn,
                    isOverride = isOverride,
                    previousStatus = previousStatus,
                    initialStatus = conflictStatus,
                    forceInitialRecheck = true,
                    initialCausalSnapshot = startCausalSnapshot,
                    isRouteCurrent = isRouteCurrent,
                ) ?: return@launch
                historyInvalidated = historyInvalidated || reconciled.historyInvalidated
                confirmedBlockSeq = reconciled.confirmedUnfamiliarBlockSeq
                if (reconciled.statusResult.isSuccess) {
                    val resolved = reconciled.statusResult.getOrThrow()
                    val conflictStillMatches =
                        SpatialServerSettingsModel.candidateFingerprint(resolved) == SpatialServerSettingsModel.candidateFingerprint(conflictStatus) &&
                            resolved.canUpdate &&
                            !resolved.isHardBlocked &&
                            !SpatialServerSettingsModel.isInProgress(resolved) &&
                            !SpatialServerSettingsModel.isFailedStatus(resolved) &&
                            resolved.upgrade == conflictStatus.upgrade &&
                            resolved.confirmClientCompat == conflictStatus.confirmClientCompat
                    if (conflictStillMatches) {
                        // Keep newer server settings (e.g. auto-update toggle) from the authoritative recheck
                        // while preserving the verified 409 confirmation token only when it survived every round.
                        reconciledConflictStatus = resolved
                    } else {
                        conflictAbortedStart = true
                        finalOutcome = Result.success(resolved)
                    }
                } else {
                    reconciliationFailed = true
                    finalOutcome = reconciled.statusResult
                }
            }
        }
        val finalErr = finalOutcome.exceptionOrNull()
        var historyRefreshSeq: Long? = null
        var triggerDeferredCompatRefresh = false
        synchronized(runtime.hubStorageLock) {
            if (!runtime.isCurrentHubGen(hubGen) || updatesSeq != seq || runtime.isUnavailableMode(runtime.state.value.workspaceMode)) return@launch
            val dispatchedWrite = activeUpdatesDispatchedWrite
            updatesJob = null
            activeUpdatesOp = SpatialServerUpdatesCoordinator.ActiveUpdatesOp.None
            if (!isRouteCurrent()) {
                consumeResidualPushConflictLocked(
                    committedStatus = null,
                    previousStatus = previousStatus,
                )
                runtime.state.update { current ->
                    current.copy(
                        serverSettings = current.serverSettings.copy(
                            updatesLoading = false,
                            updatesBusy = false,
                            updatesChecking = false,
                            updatesStatusStale = true,
                            updateHistoryStale = true,
                            pendingCompatConfirmStatus = null,
                            pendingCompatNow = false,
                            updatesError = if (dispatchedWrite) "settings_err_uncertain" else "hub_err_transport",
                        ),
                    )
                }
                return@launch
            }
            val hadDeferredRedactedCompat = deferredRedactedCompatWarningNeedsRefresh
            val committedForConflict = when {
                finalOutcome.isSuccess -> finalOutcome.getOrNull()
                finalErr is HubUpdateConflictException -> reconciledConflictStatus ?: finalErr.status.copy(error = null, whyNot = null)
                finalErr is HubUpdatesUnsupported -> null
                else -> preflightStatus
            }
            val (residualStatusConflict, residualHistoryConflict) = consumeResidualPushConflictLocked(
                committedStatus = committedForConflict,
                previousStatus = previousStatus,
                authoritativeCommitSucceeded = finalOutcome.isSuccess ||
                    finalErr is HubUpdatesUnsupported ||
                    (finalErr is HubUpdateConflictException &&
                        !reconciliationFailed &&
                        !isBehindObservedRevisionLocked(reconciledConflictStatus ?: finalErr.status)),
                confirmedUnfamiliarBlockSeq = confirmedBlockSeq,
            )
            triggerDeferredCompatRefresh = hadDeferredRedactedCompat &&
                finalErr !is HubUpdatesUnsupported &&
                (finalOutcome.isFailure || residualStatusConflict) &&
                !(finalErr is HubUpdateConflictException && !reconciliationFailed && !residualStatusConflict)
            val effectiveHistoryInvalidated = historyInvalidated || residualHistoryConflict
            if (finalErr is HubUpdatesUnsupported) {
                val _ = invalidateUpdateHistoryLocked()
            } else if (effectiveHistoryInvalidated) {
                historyRefreshSeq = invalidateUpdateHistoryLocked()
            }
            runtime.state.update { current ->
                val ss = current.serverSettings
                val next = when {
                    finalOutcome.isSuccess -> {
                        val status = finalOutcome.getOrThrow()
                        val lateCompat = if (residualStatusConflict) null else pendingCompatFromStatusLocked(status)
                        val silentConflictAbort = conflictAbortedStart &&
                            lateCompat == null &&
                            SpatialServerSettingsModel.canStartUpdate(status)
                        ss.copy(
                            updatesLoading = false,
                            updatesBusy = false,
                            updatesChecking = false,
                            updateStatus = status,
                            updatesStatusStale = SpatialServerSettingsModel.isFailedStatus(status) || residualStatusConflict,
                            updateHistoryStale = if (effectiveHistoryInvalidated) true else ss.updateHistoryStale,
                            pendingCompatConfirmStatus = lateCompat,
                            pendingCompatNow = if (lateCompat != null) now else false,
                            updatesError = when {
                                silentConflictAbort -> "server_update_candidate_changed"
                                residualStatusConflict -> "server_update_sync_stale"
                                else -> null
                            },
                            updatesHardBlocked = status.isHardBlocked,
                        )
                    }
                    finalErr is HubUpdateConflictException -> {
                        val rawFailed = SpatialServerSettingsModel.isFailedStatus(finalErr.status)
                        val conflictStatus = reconciledConflictStatus ?: finalErr.status.copy(error = null, whyNot = null)
                        when {
                            residualStatusConflict -> ss.copy(
                                updatesLoading = false,
                                updatesBusy = false,
                                updateStatus = conflictStatus,
                                updatesStatusStale = true,
                                updateHistoryStale = if (effectiveHistoryInvalidated) true else ss.updateHistoryStale,
                                pendingCompatConfirmStatus = null,
                                pendingCompatNow = false,
                                updatesHardBlocked = conflictStatus.isHardBlocked,
                                updatesError = "server_update_sync_stale",
                            )
                            conflictStatus.isHardBlocked -> ss.copy(
                                updatesLoading = false,
                                updatesBusy = false,
                                updateStatus = conflictStatus,
                                updatesStatusStale = rawFailed,
                                updateHistoryStale = if (effectiveHistoryInvalidated) true else ss.updateHistoryStale,
                                pendingCompatConfirmStatus = null,
                                pendingCompatNow = false,
                                updatesHardBlocked = true,
                                updatesError = null,
                            )
                            !rawFailed && SpatialServerSettingsModel.canConfirmClientCompat(conflictStatus) -> ss.copy(
                                updatesLoading = false,
                                updatesBusy = false,
                                updateStatus = conflictStatus,
                                updatesStatusStale = false,
                                updateHistoryStale = if (effectiveHistoryInvalidated) true else ss.updateHistoryStale,
                                pendingCompatConfirmStatus = conflictStatus,
                                pendingCompatNow = now,
                                updatesHardBlocked = false,
                                updatesError = null,
                            )
                            else -> ss.copy(
                                updatesLoading = false,
                                updatesBusy = false,
                                updateStatus = conflictStatus,
                                updatesStatusStale = rawFailed,
                                updateHistoryStale = if (effectiveHistoryInvalidated) true else ss.updateHistoryStale,
                                pendingCompatConfirmStatus = null,
                                pendingCompatNow = false,
                                updatesHardBlocked = false,
                                updatesError = "hub_err_server",
                            )
                        }
                    }
                    finalErr is HubUpdatesUnsupported -> ss.copy(
                        updatesLoading = false,
                        updatesBusy = false,
                        updatesSupported = false,
                        updateStatus = null,
                        updatesStatusStale = false,
                        updateHistory = emptyList(),
                        updateHistoryStale = false,
                        pendingCompatConfirmStatus = null,
                        pendingCompatNow = false,
                        updatesError = null,
                        updatesHardBlocked = false,
                    )
                    else -> {
                        val safePreflight = preflightStatus?.takeUnless(::isBehindObservedRevisionLocked)
                        val preflightBehindWatermark = preflightStatus != null && safePreflight == null
                        ss.copy(
                            updatesLoading = false,
                            updatesBusy = false,
                            updateStatus = safePreflight ?: ss.updateStatus,
                            updatesStatusStale = ss.updatesStatusStale ||
                                preflightBehindWatermark ||
                                reconciliationFailed ||
                                residualStatusConflict ||
                                pendingAmbiguousAutoWriteBlockSeq != null ||
                                SpatialServerSettingsModel.isAmbiguousWriteError(finalErr!!),
                            updateHistoryStale = ss.updateHistoryStale || effectiveHistoryInvalidated,
                            pendingCompatConfirmStatus = null,
                            pendingCompatNow = false,
                            updatesError = runtime.formatSettingsError(
                                err = finalErr!!,
                                languageTag = current.selectedLanguageTag,
                                isWrite = !reconciliationFailed,
                            ),
                        )
                    }
                }
                current.copy(serverSettings = next)
            }
        }
        if (triggerDeferredCompatRefresh) {
            refreshUpdates(expectedHubGen = hubGen)
        } else {
            historyRefreshSeq?.let { hSeq ->
                refreshUpdateHistoryAfterPush(hubGen, hSeq)
            }
        }
    }
    synchronized(runtime.hubStorageLock) {
        if (runtime.isCurrentHubGen(hubGen) && updatesSeq == seq) {
            if (job.isActive) updatesJob = job
        } else {
            job.cancel()
        }
    }
}

internal fun SpatialServerUpdatesCoordinator.setAutoUpdateEnabled(
    enabled: Boolean,
    expectedHubGen: Long? = null,
    expectedSource: String? = null,
) {
    val hubGen: Long
    val seq: Long
    val activeScope: CoroutineScope
    val resolvedApi: ResolvedUpdatesApi?
    val isOverride: Boolean
    val previousStatus: HubUpdateStatus?
    val priorPendingCompat: HubUpdateStatus?
    val priorPendingCompatNow: Boolean
    val boundSource: String?
    val preflightCausalSnapshot: HttpCausalSnapshot
    synchronized(runtime.hubStorageLock) {
        if (expectedHubGen != null && runtime.currentGenLocked() != expectedHubGen) return
        val current = runtime.state.value
        val mode = current.workspaceMode
        if (runtime.isUnavailableMode(mode)) return
        if (current.serverSettings.updatesLoading || current.serverSettings.updatesBusy) return
        previousStatus = current.serverSettings.updateStatus
        priorPendingCompat = current.serverSettings.pendingCompatConfirmStatus
        priorPendingCompatNow = current.serverSettings.pendingCompatNow
        if (current.serverSettings.updatesStatusStale) return
        if (mode is WorkspaceMode.Live && current.serverSettings.updateStatus?.canUpdate != true) return
        val normalizedExpectedSource = expectedSource?.trim()?.lowercase()?.takeIf(String::isNotEmpty)
        val displayedSource = SpatialServerSettingsModel.effectiveUpdateSource(previousStatus)
        if (normalizedExpectedSource != null && displayedSource != null && normalizedExpectedSource != displayedSource) {
            runtime.state.update { ui ->
                ui.copy(
                    serverSettings = ui.serverSettings.copy(
                        updatesError = "server_update_source_changed",
                    ),
                )
            }
            return
        }
        boundSource = normalizedExpectedSource ?: displayedSource
        hubGen = runtime.currentGenLocked()
        if (mode == WorkspaceMode.Demo) {
            val base = current.serverSettings.updateStatus ?: SpatialServerSettingsModel.demoUpdateStatus()
            if (!base.canUpdate) return
            updatesSeq += 1L
            resetPushBufferLocked()
            recordTokenRequirementLocked(priorPendingCompat)
            clearActivePreflightLocked()
            updatesJob?.cancel()
            updatesJob = null
            activeUpdatesOp = SpatialServerUpdatesCoordinator.ActiveUpdatesOp.None
            runtime.state.update { ui ->
                val status = base.copy(auto = enabled)
                ui.copy(
                    serverSettings = ui.serverSettings.copy(
                        updateStatus = status,
                        updatesStatusStale = false,
                        pendingCompatConfirmStatus = null,
                        pendingCompatNow = false,
                        updatesError = null,
                        updatesHardBlocked = status.isHardBlocked,
                    ),
                )
            }
            return
        }
        isOverride = runtime.hubUpdatesOverride != null
        resolvedApi = runtime.buildUpdatesApiLocked(hubGen)
        if (resolvedApi == null) {
            runtime.state.update { ui ->
                ui.copy(
                    serverSettings = ui.serverSettings.copy(
                        updatesError = "hub_err_unreachable",
                    ),
                )
            }
            return
        }
        updatesSeq += 1L
        seq = updatesSeq
        resetPushBufferLocked()
        recordTokenRequirementLocked(priorPendingCompat)
        clearActivePreflightLocked()
        updatesJob?.cancel()
        updatesJob = null
        activeUpdatesOp = SpatialServerUpdatesCoordinator.ActiveUpdatesOp.AutoWrite
        preflightCausalSnapshot = snapshotHttpCausalStateLocked()
        activeScope = runtime.activeScopeLocked() ?: runtime.defaultScope
        runtime.state.update { ui ->
            ui.copy(
                serverSettings = ui.serverSettings.copy(
                    updatesLoading = false,
                    updatesBusy = true,
                    pendingCompatConfirmStatus = null,
                    pendingCompatNow = false,
                    updatesError = null,
                ),
            )
        }
    }
    val (api, conn, isRouteCurrent) = resolvedApi ?: return
    val job = activeScope.launch {
        // Revalidate the live update source via route-pinned HTTP preflight before issuing
        // PUT /api/v1/hub/update/settings so a silent release -> web-dev channel switch by another
        // client can never enable development automatic adoption without user review.
        val precheck = runCatching {
            runtime.runNetworkCall(isOverride) {
                observeHttpStatusForCurrentHubGen(
                    hubGen = hubGen,
                    expectedSeq = seq,
                    status = api.status(),
                    causalSnapshot = preflightCausalSnapshot,
                    isRouteCurrent = isRouteCurrent,
                )
            }
        }
        val preErr = precheck.exceptionOrNull()
        runtime.handlePairingExpired(preErr, hubGen, conn, isRouteCurrent)
        currentCoroutineContext().ensureActive()
        if (precheck.isFailure) {
            var historyRefreshSeq: Long? = null
            var triggerPreflightCompatRefresh = false
            synchronized(runtime.hubStorageLock) {
                if (!runtime.isCurrentHubGen(hubGen) || updatesSeq != seq || runtime.isUnavailableMode(runtime.state.value.workspaceMode)) return@launch
                updatesJob = null
                activeUpdatesOp = SpatialServerUpdatesCoordinator.ActiveUpdatesOp.None
                if (!isRouteCurrent()) {
                    consumeResidualPushConflictLocked(
                        committedStatus = null,
                        previousStatus = previousStatus,
                    )
                    runtime.state.update { current ->
                        current.copy(
                            serverSettings = current.serverSettings.copy(
                                updatesLoading = false,
                                updatesBusy = false,
                                updatesChecking = false,
                                updatesStatusStale = true,
                                updateHistoryStale = true,
                                pendingCompatConfirmStatus = null,
                                pendingCompatNow = false,
                                updatesError = "hub_err_transport",
                            ),
                        )
                    }
                    return@launch
                }
                val hadDeferredRedactedCompat = deferredRedactedCompatWarningNeedsRefresh
                val (_, residualHistoryConflict) = consumeResidualPushConflictLocked(
                    committedStatus = null,
                    previousStatus = previousStatus,
                )
                triggerPreflightCompatRefresh = hadDeferredRedactedCompat && preErr !is HubUpdatesUnsupported
                if (preErr is HubUpdatesUnsupported) {
                    val _ = invalidateUpdateHistoryLocked()
                } else if (residualHistoryConflict) {
                    historyRefreshSeq = invalidateUpdateHistoryLocked()
                }
                runtime.state.update { current ->
                    val ss = current.serverSettings
                    val next = if (preErr is HubUpdatesUnsupported) {
                        ss.copy(
                            updatesLoading = false,
                            updatesBusy = false,
                            updatesChecking = false,
                            updatesSupported = false,
                            updateStatus = null,
                            updatesStatusStale = false,
                            updateHistory = emptyList(),
                            updateHistoryStale = false,
                            pendingCompatConfirmStatus = null,
                            pendingCompatNow = false,
                            updatesError = null,
                            updatesHardBlocked = false,
                        )
                    } else {
                        ss.copy(
                            updatesLoading = false,
                            updatesBusy = false,
                            updatesChecking = false,
                            updatesStatusStale = true,
                            updateHistoryStale = ss.updateHistoryStale || residualHistoryConflict,
                            pendingCompatConfirmStatus = null,
                            pendingCompatNow = false,
                            updatesError = runtime.formatSettingsError(preErr!!, current.selectedLanguageTag, isWrite = false),
                        )
                    }
                    current.copy(serverSettings = next)
                }
            }
            if (triggerPreflightCompatRefresh) {
                refreshUpdates(expectedHubGen = hubGen)
            } else {
                historyRefreshSeq?.let { hSeq ->
                    refreshUpdateHistoryAfterPush(hubGen, hSeq)
                }
            }
            return@launch
        }
        val freshStatus = precheck.getOrThrow()
        var preflightStatus: HubUpdateStatus? = null
        var abortedBeforePut = false
        var abortedDueToSourceChange = false
        var abortedNeedsRecheck = false
        var abortedBaseline: HubUpdateStatus? = null
        var dispatchCausalSnapshot = preflightCausalSnapshot
        val preflightAccepted = synchronized(runtime.hubStorageLock) {
            if (!runtime.isCurrentHubGen(hubGen) || updatesSeq != seq || runtime.isUnavailableMode(runtime.state.value.workspaceMode)) return@launch
            if (!isRouteCurrent()) {
                updatesJob = null
                activeUpdatesOp = SpatialServerUpdatesCoordinator.ActiveUpdatesOp.None
                consumeResidualPushConflictLocked(
                    committedStatus = null,
                    previousStatus = previousStatus,
                )
                runtime.state.update { current ->
                    current.copy(
                        serverSettings = current.serverSettings.copy(
                            updatesLoading = false,
                            updatesBusy = false,
                            updatesChecking = false,
                            updatesStatusStale = true,
                            updateHistoryStale = true,
                            pendingCompatConfirmStatus = null,
                            pendingCompatNow = false,
                            updatesError = "hub_err_transport",
                        ),
                    )
                }
                return@launch
            }
            val behindWatermark = isBehindObservedRevisionLocked(freshStatus) ||
                hasNewerUnfamiliarBlockForStatusLocked(freshStatus, preflightCausalSnapshot)
            if (!behindWatermark) {
                preflightStatus = freshStatus
                recordTokenRequirementLocked(
                    status = freshStatus,
                    authoritativeHttp = true,
                    causalSnapshot = preflightCausalSnapshot,
                )
            }
            val sourceChanged = boundSource != null &&
                SpatialServerSettingsModel.effectiveUpdateSource(freshStatus) != boundSource
            val buffered = deferredHubUpdatePush
            val bufferedSourceChanged = buffered != null &&
                boundSource != null &&
                SpatialServerSettingsModel.effectiveUpdateSource(buffered) != boundSource
            val pushInvalidated = deferredPushArrivalCount > 1 ||
                (buffered != null && (
                    isUnfamiliarBroadcastEpochLocked(buffered) ||
                        bufferedSourceChanged ||
                        !buffered.canUpdate ||
                        !SpatialServerSettingsModel.isEquivalentPushToStatus(buffered, freshStatus)
                    ))
            val freshOk = !behindWatermark &&
                !runtime.state.value.serverSettings.updatesStatusStale &&
                freshStatus.canUpdate &&
                !sourceChanged &&
                isRouteCurrent()
            if (!freshOk || pushInvalidated) {
                abortedBeforePut = true
                abortedDueToSourceChange = sourceChanged || bufferedSourceChanged
                abortedNeedsRecheck = behindWatermark || pushInvalidated
                abortedBaseline = freshStatus
                false
            } else {
                reconcileAutoWriteSnapshotWithHttpLocked(status = freshStatus)
                observedHttpAutoDisagreementDuringOp = false
                true
            }
        }
        val outcome: Result<HubUpdateStatus?> = if (!preflightAccepted) {
            Result.success(abortedBaseline)
        } else {
            runtime.beforeAutoDispatchHookForTest?.invoke()
            runCatching {
                runtime.runNetworkCall(isOverride) {
                    synchronized(runtime.hubStorageLock) {
                        if (!runtime.isCurrentHubGen(hubGen) ||
                            updatesSeq != seq ||
                            !isRouteCurrent() ||
                            runtime.isUnavailableMode(runtime.state.value.workspaceMode)
                        ) {
                            throw CancellationException("Server auto-update superseded before dispatch")
                        }
                        val baseline = preflightStatus ?: previousStatus ?: runtime.state.value.serverSettings.updateStatus
                        val buffered = deferredHubUpdatePush
                        val bufferedSourceChanged = buffered != null &&
                            boundSource != null &&
                            SpatialServerSettingsModel.effectiveUpdateSource(buffered) != boundSource
                        val invalidated = isMutationBaselineInvalidatedLocked(
                            baseline = baseline,
                            causalSnapshot = preflightCausalSnapshot,
                        ) || deferredPushArrivalCount > 1 ||
                            (buffered != null && (
                                isUnfamiliarBroadcastEpochLocked(buffered) ||
                                    bufferedSourceChanged ||
                                    !buffered.canUpdate ||
                                    (baseline != null && !SpatialServerSettingsModel.isEquivalentPushToStatus(buffered, baseline))
                                ))
                        if (invalidated) {
                            abortedBeforePut = true
                            abortedDueToSourceChange = bufferedSourceChanged
                            abortedNeedsRecheck = true
                            abortedBaseline = baseline
                            return@runNetworkCall null
                        }
                        activeUpdatesDispatchedWrite = true
                        dispatchCausalSnapshot = snapshotHttpCausalStateLocked()
                    }
                    observeHttpStatusForCurrentHubGen(
                        hubGen = hubGen,
                        expectedSeq = seq,
                        status = api.settings(auto = enabled),
                        causalSnapshot = dispatchCausalSnapshot,
                        isRouteCurrent = isRouteCurrent,
                    )
                }
            }
        }
        val err = outcome.exceptionOrNull()
        runtime.handlePairingExpired(err, hubGen, conn, isRouteCurrent)
        currentCoroutineContext().ensureActive()
        var finalOutcome: Result<HubUpdateStatus> = if (abortedBeforePut) {
            abortedBaseline?.let { Result.success(it) } ?: Result.failure(HubUpdateSyncStaleException())
        } else {
            outcome.map { it!! }
        }
        var historyInvalidated = preflightStatus != null && shouldInvalidateHistoryOnPush(previousStatus, preflightStatus)
        var reconciliationFailed = abortedBeforePut && abortedBaseline == null
        var confirmedBlockSeq = 0L
        var committedPutStatus: HubUpdateStatus? = null
        var provisionalAutoStatus: HubUpdateStatus? = null
        if (abortedBeforePut) {
            val baseline = abortedBaseline
            if (baseline != null) {
                val reconciled = reconcileStatusAgainstBufferedPushes(
                    hubGen = hubGen,
                    seq = seq,
                    api = api,
                    conn = conn,
                    isOverride = isOverride,
                    previousStatus = previousStatus,
                    initialStatus = baseline,
                    forceInitialRecheck = abortedNeedsRecheck,
                    preservedTokenStatus = priorPendingCompat,
                    initialCausalSnapshot = preflightCausalSnapshot,
                    isRouteCurrent = isRouteCurrent,
                ) ?: return@launch
                finalOutcome = reconciled.statusResult
                reconciliationFailed = reconciled.statusResult.isFailure
                historyInvalidated = historyInvalidated || reconciled.historyInvalidated
                confirmedBlockSeq = reconciled.confirmedUnfamiliarBlockSeq
            }
        } else if (finalOutcome.isSuccess) {
            val putStatus = finalOutcome.getOrThrow()
            committedPutStatus = putStatus
            synchronized(runtime.hubStorageLock) {
                if (!runtime.isCurrentHubGen(hubGen) || updatesSeq != seq || runtime.isUnavailableMode(runtime.state.value.workspaceMode)) return@launch
                if (isRouteCurrent() && !isBehindObservedRevisionLocked(putStatus)) {
                    provisionalAutoStatus = putStatus
                    // Record a provisional auto-write guard immediately upon PUT success (independent of any
                    // concurrent unfamiliar-epoch block) so even if reconciliation returns 404 or fails and a
                    // later authoritative GET confirms this epoch/revision, pre-write replays still reconcile.
                    recordCommittedAutoWriteLocked(writtenStatus = putStatus)
                }
            }
            val reconciled = reconcileStatusAgainstBufferedPushes(
                hubGen = hubGen,
                seq = seq,
                api = api,
                conn = conn,
                isOverride = isOverride,
                previousStatus = previousStatus,
                initialStatus = putStatus,
                preservedTokenStatus = priorPendingCompat,
                initialCausalSnapshot = dispatchCausalSnapshot,
                isRouteCurrent = isRouteCurrent,
            ) ?: return@launch
            finalOutcome = reconciled.statusResult
            reconciliationFailed = reconciled.statusResult.isFailure
            historyInvalidated = historyInvalidated || reconciled.historyInvalidated
            confirmedBlockSeq = reconciled.confirmedUnfamiliarBlockSeq
        }
        val finalErr = finalOutcome.exceptionOrNull()
        var historyRefreshSeq: Long? = null
        var triggerDeferredCompatRefresh = false
        synchronized(runtime.hubStorageLock) {
            if (!runtime.isCurrentHubGen(hubGen) || updatesSeq != seq || runtime.isUnavailableMode(runtime.state.value.workspaceMode)) return@launch
            val dispatchedWrite = activeUpdatesDispatchedWrite
            updatesJob = null
            activeUpdatesOp = SpatialServerUpdatesCoordinator.ActiveUpdatesOp.None
            if (!isRouteCurrent()) {
                consumeResidualPushConflictLocked(
                    committedStatus = null,
                    previousStatus = previousStatus,
                )
                if (dispatchedWrite) {
                    unfamiliarEpochBlockSeq += 1L
                    pendingAmbiguousAutoWriteBlockSeq = unfamiliarEpochBlockSeq
                }
                runtime.state.update { current ->
                    current.copy(
                        serverSettings = current.serverSettings.copy(
                            updatesLoading = false,
                            updatesBusy = false,
                            updatesChecking = false,
                            updatesStatusStale = true,
                            updateHistoryStale = true,
                            pendingCompatConfirmStatus = null,
                            pendingCompatNow = false,
                            updatesError = if (dispatchedWrite) "settings_err_uncertain" else "hub_err_transport",
                        ),
                    )
                }
                return@launch
            }
            val hadDeferredRedactedCompat = deferredRedactedCompatWarningNeedsRefresh
            val finalStatus = finalOutcome.getOrNull()
            if (!abortedBeforePut &&
                provisionalAutoStatus == null &&
                finalErr != null &&
                SpatialServerSettingsModel.isAmbiguousWriteError(finalErr)
            ) {
                // Record ambiguous-write uncertainty independently of prior snapshots and revision
                // watermarks so neither polarity nor a buffered higher revision can clear stale without HTTP.
                unfamiliarEpochBlockSeq += 1L
                pendingAmbiguousAutoWriteBlockSeq = unfamiliarEpochBlockSeq
            }
            val committedForConflict = when {
                finalOutcome.isSuccess -> finalStatus
                finalErr is HubUpdatesUnsupported -> null
                else -> preflightStatus
            }
            val (residualStatusConflict, residualHistoryConflict) = consumeResidualPushConflictLocked(
                committedStatus = committedForConflict,
                previousStatus = previousStatus,
                authoritativeCommitSucceeded = finalOutcome.isSuccess || finalErr is HubUpdatesUnsupported,
                recordAutoWrite = finalStatus != null && committedPutStatus != null,
                provisionalAutoWriteStatus = provisionalAutoStatus,
                confirmedUnfamiliarBlockSeq = confirmedBlockSeq,
            )
            triggerDeferredCompatRefresh = hadDeferredRedactedCompat &&
                finalErr !is HubUpdatesUnsupported &&
                (finalOutcome.isFailure || residualStatusConflict)
            val effectiveHistoryInvalidated = historyInvalidated || residualHistoryConflict
            if (finalErr is HubUpdatesUnsupported) {
                val _ = invalidateUpdateHistoryLocked()
            } else if (effectiveHistoryInvalidated) {
                historyRefreshSeq = invalidateUpdateHistoryLocked()
            }
            runtime.state.update { current ->
                val ss = current.serverSettings
                val next = when {
                    finalOutcome.isSuccess -> {
                        val status = finalOutcome.getOrThrow()
                        val lateCompat = if (residualStatusConflict) null else pendingCompatFromStatusLocked(status)
                        val preservedCompatNow = lateCompat != null &&
                            priorPendingCompat != null &&
                            SpatialServerSettingsModel.candidateFingerprint(lateCompat)?.withoutToken() == SpatialServerSettingsModel.candidateFingerprint(priorPendingCompat)?.withoutToken() &&
                            lateCompat.upgrade == priorPendingCompat.upgrade &&
                            priorPendingCompatNow
                        ss.copy(
                            updatesLoading = false,
                            updatesBusy = false,
                            updatesChecking = false,
                            updateStatus = status,
                            updatesStatusStale = SpatialServerSettingsModel.isFailedStatus(status) || residualStatusConflict,
                            updateHistoryStale = if (effectiveHistoryInvalidated) true else ss.updateHistoryStale,
                            pendingCompatConfirmStatus = lateCompat,
                            pendingCompatNow = preservedCompatNow,
                            updatesError = when {
                                residualStatusConflict -> "server_update_sync_stale"
                                abortedDueToSourceChange -> "server_update_source_changed"
                                else -> null
                            },
                            updatesHardBlocked = status.isHardBlocked,
                        )
                    }
                    finalErr is HubUpdatesUnsupported -> ss.copy(
                        updatesLoading = false,
                        updatesBusy = false,
                        updatesSupported = false,
                        updateStatus = null,
                        updatesStatusStale = false,
                        updateHistory = emptyList(),
                        updateHistoryStale = false,
                        pendingCompatConfirmStatus = null,
                        pendingCompatNow = false,
                        updatesError = null,
                        updatesHardBlocked = false,
                    )
                    finalErr is HubUpdateActionUnsupportedException -> {
                        val safePreflight = preflightStatus?.takeUnless(::isBehindObservedRevisionLocked)
                        val preflightBehindWatermark = preflightStatus != null && safePreflight == null
                        ss.copy(
                            updatesLoading = false,
                            updatesBusy = false,
                            updateStatus = safePreflight ?: ss.updateStatus,
                            updatesStatusStale = ss.updatesStatusStale ||
                                preflightBehindWatermark ||
                                reconciliationFailed ||
                                residualStatusConflict ||
                                pendingAmbiguousAutoWriteBlockSeq != null,
                            updateHistoryStale = ss.updateHistoryStale || effectiveHistoryInvalidated,
                            pendingCompatConfirmStatus = null,
                            pendingCompatNow = false,
                            updatesError = runtime.formatSettingsError(finalErr, current.selectedLanguageTag),
                        )
                    }
                    else -> {
                        val safePreflight = preflightStatus?.takeUnless(::isBehindObservedRevisionLocked)
                        val preflightBehindWatermark = preflightStatus != null && safePreflight == null
                        ss.copy(
                            updatesLoading = false,
                            updatesBusy = false,
                            updateStatus = safePreflight ?: ss.updateStatus,
                            updatesStatusStale = ss.updatesStatusStale ||
                                preflightBehindWatermark ||
                                reconciliationFailed ||
                                residualStatusConflict ||
                                pendingAmbiguousAutoWriteBlockSeq != null ||
                                SpatialServerSettingsModel.isAmbiguousWriteError(finalErr!!),
                            updateHistoryStale = ss.updateHistoryStale || effectiveHistoryInvalidated,
                            pendingCompatConfirmStatus = null,
                            pendingCompatNow = false,
                            updatesError = runtime.formatSettingsError(
                                err = finalErr!!,
                                languageTag = current.selectedLanguageTag,
                                isWrite = !reconciliationFailed,
                            ),
                        )
                    }
                }
                current.copy(serverSettings = next)
            }
        }
        if (triggerDeferredCompatRefresh) {
            refreshUpdates(expectedHubGen = hubGen)
        } else {
            historyRefreshSeq?.let { hSeq ->
                refreshUpdateHistoryAfterPush(hubGen, hSeq)
            }
        }
    }
    synchronized(runtime.hubStorageLock) {
        if (runtime.isCurrentHubGen(hubGen) && updatesSeq == seq) {
            if (job.isActive) updatesJob = job
        } else {
            job.cancel()
        }
    }
}

internal fun SpatialServerUpdatesCoordinator.cancelServerUpdate(
    expectedHubGen: Long? = null,
    expectedTarget: UpdateCancelTarget? = null,
) {
    val hubGen: Long
    val seq: Long
    val activeScope: CoroutineScope
    val resolvedApi: ResolvedUpdatesApi?
    val isOverride: Boolean
    val previousStatus: HubUpdateStatus?
    val priorPendingCompat: HubUpdateStatus?
    synchronized(runtime.hubStorageLock) {
        if (expectedHubGen != null && runtime.currentGenLocked() != expectedHubGen) return
        val current = runtime.state.value
        val mode = current.workspaceMode
        if (mode !is WorkspaceMode.Live || runtime.isUnavailableMode(mode)) return
        if (current.serverSettings.updatesLoading || current.serverSettings.updatesBusy) return
        if (current.serverSettings.updatesStatusStale) return
        if (!SpatialServerSettingsModel.canCancelUpdate(current.serverSettings.updateStatus)) return
        val liveTarget = SpatialServerSettingsModel.cancelTarget(current.serverSettings.updateStatus)
        if (expectedTarget != null && expectedTarget != liveTarget) return
        previousStatus = current.serverSettings.updateStatus
        priorPendingCompat = current.serverSettings.pendingCompatConfirmStatus
        hubGen = runtime.currentGenLocked()
        isOverride = runtime.hubUpdatesOverride != null
        resolvedApi = runtime.buildUpdatesApiLocked(hubGen)
        if (resolvedApi == null) {
            runtime.state.update { ui ->
                ui.copy(
                    serverSettings = ui.serverSettings.copy(
                        updatesError = "hub_err_unreachable",
                    ),
                )
            }
            return
        }
        updatesSeq += 1L
        seq = updatesSeq
        resetPushBufferLocked()
        recordTokenRequirementLocked(priorPendingCompat)
        clearActivePreflightLocked()
        activeCancelExpectedTarget = liveTarget
        cancelInvalidatedByPush = false
        updatesJob?.cancel()
        updatesJob = null
        activeUpdatesOp = SpatialServerUpdatesCoordinator.ActiveUpdatesOp.Cancel
        activeScope = runtime.activeScopeLocked() ?: runtime.defaultScope
        runtime.state.update { ui ->
            ui.copy(
                serverSettings = ui.serverSettings.copy(
                    updatesLoading = false,
                    updatesBusy = true,
                    pendingCompatConfirmStatus = null,
                    pendingCompatNow = false,
                    updatesError = null,
                ),
            )
        }
    }
    val (api, conn, isRouteCurrent) = resolvedApi ?: return
    val job = activeScope.launch {
        var abortedBeforeCancel = false
        var abortedNeedsRecheck = false
        var abortedBaseline: HubUpdateStatus? = null
        var preflightStatus: HubUpdateStatus? = null
        val cancelPreflightCausalSnapshot = synchronized(runtime.hubStorageLock) { snapshotHttpCausalStateLocked() }
        var cancelDispatchCausalSnapshot = cancelPreflightCausalSnapshot
        val outcome: Result<HubUpdateStatus> = try {
            // Revalidate the live in-progress update before issuing api.cancel() so a replacement release
            // or attempt started on the server before a push arrives is never canceled by a stale tap.
            val precheck = runCatching {
                runtime.runNetworkCall(isOverride) {
                    observeHttpStatusForCurrentHubGen(
                        hubGen = hubGen,
                        expectedSeq = seq,
                        status = api.status(),
                        causalSnapshot = cancelPreflightCausalSnapshot,
                        isRouteCurrent = isRouteCurrent,
                    )
                }
            }
            val preErr = precheck.exceptionOrNull()
            runtime.handlePairingExpired(preErr, hubGen, conn, isRouteCurrent)
            currentCoroutineContext().ensureActive()
            if (precheck.isFailure) {
                var historyRefreshSeq: Long? = null
                var triggerPreflightCompatRefresh = false
                synchronized(runtime.hubStorageLock) {
                    if (!runtime.isCurrentHubGen(hubGen) || updatesSeq != seq || runtime.isUnavailableMode(runtime.state.value.workspaceMode)) return@launch
                    updatesJob = null
                    activeUpdatesOp = SpatialServerUpdatesCoordinator.ActiveUpdatesOp.None
                    if (!isRouteCurrent()) {
                        consumeResidualPushConflictLocked(
                            committedStatus = null,
                            previousStatus = previousStatus,
                        )
                        clearActivePreflightLocked()
                        runtime.state.update { current ->
                            current.copy(
                                serverSettings = current.serverSettings.copy(
                                    updatesLoading = false,
                                    updatesBusy = false,
                                    updatesChecking = false,
                                    updatesStatusStale = true,
                                    updateHistoryStale = true,
                                    pendingCompatConfirmStatus = null,
                                    pendingCompatNow = false,
                                    updatesError = "hub_err_transport",
                                ),
                            )
                        }
                        return@launch
                    }
                    val hadDeferredRedactedCompat = deferredRedactedCompatWarningNeedsRefresh
                    val (_, residualHistoryConflict) = consumeResidualPushConflictLocked(
                        committedStatus = null,
                        previousStatus = previousStatus,
                    )
                    triggerPreflightCompatRefresh = hadDeferredRedactedCompat && preErr !is HubUpdatesUnsupported
                    clearActivePreflightLocked()
                    if (preErr is HubUpdatesUnsupported) {
                        val _ = invalidateUpdateHistoryLocked()
                    } else if (residualHistoryConflict) {
                        historyRefreshSeq = invalidateUpdateHistoryLocked()
                    }
                    runtime.state.update { current ->
                        val ss = current.serverSettings
                        val next = if (preErr is HubUpdatesUnsupported) {
                            ss.copy(
                                updatesLoading = false,
                                updatesBusy = false,
                                updatesChecking = false,
                                updatesSupported = false,
                                updateStatus = null,
                                updatesStatusStale = false,
                                updateHistory = emptyList(),
                                updateHistoryStale = false,
                                pendingCompatConfirmStatus = null,
                                pendingCompatNow = false,
                                updatesError = null,
                                updatesHardBlocked = false,
                            )
                        } else {
                            ss.copy(
                                updatesLoading = false,
                                updatesBusy = false,
                                updatesChecking = false,
                                updatesStatusStale = true,
                                updateHistoryStale = ss.updateHistoryStale || residualHistoryConflict,
                                updatesError = runtime.formatSettingsError(preErr!!, current.selectedLanguageTag),
                            )
                        }
                        current.copy(serverSettings = next)
                    }
                }
                if (triggerPreflightCompatRefresh) {
                    refreshUpdates(expectedHubGen = hubGen)
                } else {
                    historyRefreshSeq?.let { hSeq ->
                        refreshUpdateHistoryAfterPush(hubGen, hSeq)
                    }
                }
                return@launch
            }
            val freshStatus = precheck.getOrThrow()
            val (freshCompatible, invalidatedDuringPreflight) = synchronized(runtime.hubStorageLock) {
                if (!runtime.isCurrentHubGen(hubGen) || updatesSeq != seq || runtime.isUnavailableMode(runtime.state.value.workspaceMode)) return@launch
                if (!isRouteCurrent()) {
                    updatesJob = null
                    activeUpdatesOp = SpatialServerUpdatesCoordinator.ActiveUpdatesOp.None
                    consumeResidualPushConflictLocked(
                        committedStatus = null,
                        previousStatus = previousStatus,
                    )
                    clearActivePreflightLocked()
                    runtime.state.update { current ->
                        current.copy(
                            serverSettings = current.serverSettings.copy(
                                updatesLoading = false,
                                updatesBusy = false,
                                updatesChecking = false,
                                updatesStatusStale = true,
                                updateHistoryStale = true,
                                pendingCompatConfirmStatus = null,
                                pendingCompatNow = false,
                                updatesError = "hub_err_transport",
                            ),
                        )
                    }
                    return@launch
                }
                val behindWatermark = isBehindObservedRevisionLocked(freshStatus) ||
                    hasNewerUnfamiliarBlockForStatusLocked(freshStatus, cancelPreflightCausalSnapshot)
                if (!behindWatermark) {
                    preflightStatus = freshStatus
                    recordTokenRequirementLocked(
                        status = freshStatus,
                        authoritativeHttp = true,
                        causalSnapshot = cancelPreflightCausalSnapshot,
                    )
                }
                val buffered = deferredHubUpdatePush
                val freshOk = !behindWatermark &&
                    !runtime.state.value.serverSettings.updatesStatusStale &&
                    isStatusCompatibleWithActiveCancelLocked(freshStatus)
                val invalidated = behindWatermark ||
                    runtime.state.value.serverSettings.updatesStatusStale ||
                    cancelInvalidatedByPush ||
                    (buffered != null && !isStatusCompatibleWithActiveCancelLocked(buffered))
                if (!freshOk || invalidated) {
                    clearActivePreflightLocked()
                } else {
                    // Keep any active auto-write replay guard aligned with the authoritative preflight
                    // status so if api.cancel() fails definitively and publishes safePreflight, both the
                    // auto anchor and visible stale state stay reconciled without leaving a hidden block.
                    reconcileAutoWriteSnapshotWithHttpLocked(status = freshStatus)
                    observedHttpAutoDisagreementDuringOp = false
                }
                freshOk to invalidated
            }
            if (!freshCompatible || invalidatedDuringPreflight) {
                abortedBeforeCancel = true
                abortedNeedsRecheck = invalidatedDuringPreflight
                abortedBaseline = freshStatus
                Result.success(freshStatus)
            } else {
                runtime.beforeCancelDispatchHookForTest?.invoke()
                runCatching {
                    runtime.runNetworkCall(isOverride) {
                        synchronized(runtime.hubStorageLock) {
                            if (!runtime.isCurrentHubGen(hubGen) ||
                                updatesSeq != seq ||
                                !isRouteCurrent() ||
                                runtime.isUnavailableMode(runtime.state.value.workspaceMode)
                            ) {
                                throw CancellationException("Server update cancel superseded before dispatch")
                            }
                            val buffered = deferredHubUpdatePush
                            val invalidated = cancelInvalidatedByPush ||
                                isMutationBaselineInvalidatedLocked(
                                    baseline = freshStatus,
                                    causalSnapshot = cancelPreflightCausalSnapshot,
                                ) ||
                                (buffered != null && !isStatusCompatibleWithActiveCancelLocked(buffered))
                            clearActivePreflightLocked()
                            if (invalidated) {
                                abortedBeforeCancel = true
                                abortedNeedsRecheck = true
                                // Keep the authoritative HTTP preflight response as baseline; retain the
                                // broadcast strictly in the reconciliation buffer so it can never establish an epoch.
                                abortedBaseline = freshStatus
                                return@runNetworkCall null
                            }
                            activeUpdatesDispatchedWrite = true
                            cancelDispatchCausalSnapshot = snapshotHttpCausalStateLocked()
                        }
                        observeHttpStatusForCurrentHubGen(
                            hubGen = hubGen,
                            expectedSeq = seq,
                            status = api.cancel(),
                            causalSnapshot = cancelDispatchCausalSnapshot,
                            isRouteCurrent = isRouteCurrent,
                        )
                    }
                }.mapCatching { it ?: abortedBaseline!! }
            }
        } finally {
            synchronized(runtime.hubStorageLock) {
                if (updatesSeq == seq) {
                    clearActivePreflightLocked()
                }
            }
        }
        val err = outcome.exceptionOrNull()
        runtime.handlePairingExpired(err, hubGen, conn, isRouteCurrent)
        currentCoroutineContext().ensureActive()
        var finalOutcome = outcome
        var historyInvalidated = preflightStatus != null && shouldInvalidateHistoryOnPush(previousStatus, preflightStatus)
        var reconciliationFailed = false
        var confirmedBlockSeq = 0L
        if (outcome.isSuccess) {
            val reconciled = reconcileStatusAgainstBufferedPushes(
                hubGen = hubGen,
                seq = seq,
                api = api,
                conn = conn,
                isOverride = isOverride,
                previousStatus = previousStatus,
                initialStatus = outcome.getOrThrow(),
                forceInitialRecheck = abortedNeedsRecheck,
                preservedTokenStatus = priorPendingCompat,
                initialCausalSnapshot = cancelDispatchCausalSnapshot,
                isRouteCurrent = isRouteCurrent,
            ) ?: return@launch
            finalOutcome = reconciled.statusResult
            reconciliationFailed = reconciled.statusResult.isFailure
            historyInvalidated = historyInvalidated || reconciled.historyInvalidated
            confirmedBlockSeq = reconciled.confirmedUnfamiliarBlockSeq
        }
        val finalErr = finalOutcome.exceptionOrNull()
        var historyRefreshSeq: Long? = null
        var triggerDeferredCompatRefresh = false
        synchronized(runtime.hubStorageLock) {
            if (!runtime.isCurrentHubGen(hubGen) || updatesSeq != seq || runtime.isUnavailableMode(runtime.state.value.workspaceMode)) return@launch
            val dispatchedWrite = activeUpdatesDispatchedWrite
            updatesJob = null
            activeUpdatesOp = SpatialServerUpdatesCoordinator.ActiveUpdatesOp.None
            if (!isRouteCurrent()) {
                consumeResidualPushConflictLocked(
                    committedStatus = null,
                    previousStatus = previousStatus,
                )
                runtime.state.update { current ->
                    current.copy(
                        serverSettings = current.serverSettings.copy(
                            updatesLoading = false,
                            updatesBusy = false,
                            updatesChecking = false,
                            updatesStatusStale = true,
                            updateHistoryStale = true,
                            pendingCompatConfirmStatus = null,
                            pendingCompatNow = false,
                            updatesError = if (dispatchedWrite) "settings_err_uncertain" else "hub_err_transport",
                        ),
                    )
                }
                return@launch
            }
            val hadDeferredRedactedCompat = deferredRedactedCompatWarningNeedsRefresh
            val cancelCommitted = when {
                finalOutcome.isSuccess -> finalOutcome.getOrNull()
                finalErr is HubUpdatesUnsupported -> null
                else -> preflightStatus
            }
            val (residualStatusConflict, residualHistoryConflict) = consumeResidualPushConflictLocked(
                committedStatus = cancelCommitted,
                previousStatus = previousStatus,
                authoritativeCommitSucceeded = finalOutcome.isSuccess || finalErr is HubUpdatesUnsupported,
                confirmedUnfamiliarBlockSeq = confirmedBlockSeq,
            )
            triggerDeferredCompatRefresh = hadDeferredRedactedCompat &&
                finalErr !is HubUpdatesUnsupported &&
                (finalOutcome.isFailure || residualStatusConflict)
            val effectiveHistoryInvalidated = historyInvalidated || residualHistoryConflict
            if (finalErr is HubUpdatesUnsupported) {
                val _ = invalidateUpdateHistoryLocked()
            } else if (effectiveHistoryInvalidated) {
                historyRefreshSeq = invalidateUpdateHistoryLocked()
            }
            runtime.state.update { current ->
                val ss = current.serverSettings
                val next = if (finalOutcome.isSuccess) {
                    val status = finalOutcome.getOrThrow()
                    val lateCompat = if (residualStatusConflict) null else pendingCompatFromStatusLocked(status)
                    ss.copy(
                        updatesLoading = false,
                        updatesBusy = false,
                        updatesChecking = false,
                        updateStatus = status,
                        updatesStatusStale = SpatialServerSettingsModel.isFailedStatus(status) || residualStatusConflict,
                        updateHistoryStale = if (effectiveHistoryInvalidated) true else ss.updateHistoryStale,
                        pendingCompatConfirmStatus = lateCompat,
                        pendingCompatNow = false,
                        updatesError = if (residualStatusConflict) "server_update_sync_stale" else null,
                        updatesHardBlocked = status.isHardBlocked,
                    )
                } else if (finalErr is HubUpdatesUnsupported) {
                    ss.copy(
                        updatesLoading = false,
                        updatesBusy = false,
                        updatesChecking = false,
                        updatesSupported = false,
                        updateStatus = null,
                        updatesStatusStale = false,
                        updateHistory = emptyList(),
                        updateHistoryStale = false,
                        pendingCompatConfirmStatus = null,
                        pendingCompatNow = false,
                        updatesError = null,
                        updatesHardBlocked = false,
                    )
                } else {
                    val safePreflight = preflightStatus?.takeUnless(::isBehindObservedRevisionLocked)
                    val preflightBehindWatermark = preflightStatus != null && safePreflight == null
                    ss.copy(
                        updatesLoading = false,
                        updatesBusy = false,
                        updateStatus = safePreflight ?: ss.updateStatus,
                        updatesStatusStale = ss.updatesStatusStale ||
                            preflightBehindWatermark ||
                            reconciliationFailed ||
                            residualStatusConflict ||
                            pendingAmbiguousAutoWriteBlockSeq != null ||
                            SpatialServerSettingsModel.isAmbiguousWriteError(finalErr!!),
                        updateHistoryStale = ss.updateHistoryStale || effectiveHistoryInvalidated,
                        updatesError = runtime.formatSettingsError(
                            err = finalErr!!,
                            languageTag = current.selectedLanguageTag,
                            isWrite = !reconciliationFailed,
                        ),
                    )
                }
                current.copy(serverSettings = next)
            }
        }
        if (triggerDeferredCompatRefresh) {
            refreshUpdates(expectedHubGen = hubGen)
        } else {
            historyRefreshSeq?.let { hSeq ->
                refreshUpdateHistoryAfterPush(hubGen, hSeq)
            }
        }
    }
    synchronized(runtime.hubStorageLock) {
        if (runtime.isCurrentHubGen(hubGen) && updatesSeq == seq) {
            if (job.isActive) updatesJob = job
        } else {
            job.cancel()
        }
    }
}
