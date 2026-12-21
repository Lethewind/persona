package persona.spacepro.state

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.async
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import persona.core.contracts.api.HubUpdateRecord
import persona.core.contracts.api.HubUpdateStatus
import persona.core.contracts.api.HubUpdates
import persona.core.contracts.api.HubUpdatesUnsupported
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.hub.OkHttpHubConnection

internal data class UpdatesRouteChangeImpact(
    val hadActiveUpdateOp: Boolean,
    val hadActiveHistoryJob: Boolean,
    val interruptedDispatchedWrite: Boolean,
)

/**
 * Generation- and route-fenced coordinator for Persona Server updates:
 * causal HTTP/push epoch & revision reconciliation, update history refresh, status refresh, and async check.
 * Write/preflight mutations live in `SpatialServerUpdatesMutations.kt`.
 */
internal class SpatialServerUpdatesCoordinator(
    internal val runtime: SpatialServerSettingsRuntime,
) {
    internal enum class ActiveUpdatesOp { None, Refresh, Check, Start, Cancel, AutoWrite }

    internal data class AutoWriteSnapshot(
        val epoch: String,
        val revision: Int,
        val auto: Boolean,
    )

    internal data class HttpCausalSnapshot(
        val retireCandidates: Set<String> = emptySet(),
        val unfamiliarBlockSeq: Long = 0L,
        val retireCandidateObservationSeqs: Map<String, Long> = emptyMap(),
    )

    internal var updatesSeq: Long = 0L
    internal var updateHistorySeq: Long = 0L
    internal var updatesJob: Job? = null
    internal var updateHistoryJob: Job? = null
    internal var activeUpdatesOp: ActiveUpdatesOp = ActiveUpdatesOp.None
    internal var activeUpdatesDispatchedWrite: Boolean = false

    /**
     * Authoritative upgrade [HubUpgradeStatus.epoch] established by the most recent accepted HTTP read/write
     * in this hub generation, plus every previously superseded epoch. Cleared ONLY on hub teardown (`clearLocked()`).
     */
    internal var authoritativeUpgradeEpoch: String? = null
    internal var observedControlledEpoch: String? = null
    internal val unconfirmedBroadcastEpochs = HashSet<String>()
    internal val supersededUpgradeEpochs = HashSet<String>()
    /**
     * Latest committed auto-update write snapshot, guarding against delayed same-revision pre-write broadcasts
     * on controlled-epoch hubs and against any opposite-polarity broadcast (redacted or unredacted) on
     * epochless hubs until authoritative HTTP confirms the new setting.
     */
    internal var lastCommittedAutoWrite: AutoWriteSnapshot? = null
    /**
     * Source epochs that were active when an unfamiliar broadcast triggered HTTP reconciliation, mapped
     * to the monotonic [unfamiliarEpochBlockSeq] at which the block was established. Only an authoritative
     * HTTP request started AT OR AFTER that sequence can clear the block, so an overlapping older HTTP
     * response can never drop replay protection for an unfamiliar broadcast that arrived while it was in flight.
     */
    internal var unfamiliarEpochBlockSeq: Long = 0L
    internal val pendingUnfamiliarSourceEpochs = HashMap<String, Long>()
    /**
     * Sequence value in [unfamiliarEpochBlockSeq] when a dispatched auto-update PUT terminated with an
     * ambiguous error (`SocketTimeoutException` / `IOException`). While non-null, ANY WebSocket broadcast
     * (either polarity and any buffered revision) requires a causally subsequent authoritative HTTP status
     * confirmation before clearing stale state or permitting another mutation, without overwriting any prior
     * [lastCommittedAutoWrite] snapshot. Cleared only by authoritative confirmation or hub teardown (`clearLocked()`).
     */
    internal var pendingAmbiguousAutoWriteBlockSeq: Long? = null
    /**
     * Monotonic per-hub-generation watermark of the highest observed [HubUpgradeStatus.revision] per non-blank
     * [HubUpgradeStatus.epoch] across ALL pushes, HTTP reads, preflights, and 409 conflicts. Cleared ONLY on
     * hub teardown (`clearLocked()`), so failed reconciliations or direct 409s can never regress to older revisions.
     */
    internal val maxUpgradeRevisionByEpoch = HashMap<String, Int>()
    /** Monotonic observation sequence bumped whenever a non-superseded epoch is newly seen or advances revision; guarded by `runtime.hubStorageLock`. */
    internal var epochObservationSeq: Long = 0L
    internal val latestEpochObservationSeqByEpoch = HashMap<String, Long>()
    internal var dismissedCompatToken: String? = null
    internal var dismissedCompatCandidate: UpdateCandidateFingerprint? = null
    internal var dismissedCompatUpgrade: persona.core.contracts.generated.HubUpgradeStatus? = null
    internal var deferredHubUpdatePush: HubUpdateStatus? = null
    /** All upgrade epochs (including `""` for epochless) observed across buffered pushes in the current round; guarded by `runtime.hubStorageLock`. */
    internal val deferredPushEpochs = HashSet<String>()
    internal var deferredHubUpdateInvalidatesHistory: Boolean = false
    internal var deferredSawInProgressPush: Boolean = false
    internal var deferredRedactedCompatWarningNeedsRefresh: Boolean = false
    internal var deferredPushArrivalCount: Int = 0
    internal var receivedAnyHubUpdatePushDuringOp: Boolean = false
    /** True when any non-behind HTTP status observed during the current op disagreed with [lastCommittedAutoWrite].auto; guarded by `runtime.hubStorageLock`. */
    internal var observedHttpAutoDisagreementDuringOp: Boolean = false
    /** Latest reconciled authoritative status while an update read/write is awaiting sequential history; guarded by `runtime.hubStorageLock`. */
    internal var activeReconcileBaselineStatus: HubUpdateStatus? = null
    /** Highest causal block sequence confirmed by [activeReconcileBaselineStatus]; guarded by `runtime.hubStorageLock`. */
    internal var activeReconcileConfirmedBlockSeq: Long = 0L
    /**
     * Monotonic per-hub-generation set of candidate fingerprints (`.tokenRequirementKey()`) for which
     * this hub session has ever observed a `confirmClientCompat` token. Cleared ONLY on hub teardown
     * (`clearLocked()`), so no intermediate status (`checking`, `staging`, `applying`, `latest.newer=false`,
     * `failed`, `canUpdate=false`, or another candidate) can strip token-loss protection for that candidate
     * + compatibility-warning impact within the same hub generation. Guarded by `runtime.hubStorageLock`.
     */
    internal val tokenRequiredCandidates = HashSet<UpdateCandidateFingerprint>()
    internal var activePreflightExpectedCandidate: UpdateCandidateFingerprint? = null

    /** Caller MUST hold `runtime.hubStorageLock`. Advances update & history fences before any cross-subsystem job cancellation. */
    fun advanceFencesLocked() {
        updatesSeq += 1L
        updateHistorySeq += 1L
    }

    /** Caller MUST hold `runtime.hubStorageLock`. Resets causal & compat tracking state prior to job cancellation. */
    fun resetStateBeforeCancelLocked() {
        dismissedCompatToken = null
        dismissedCompatCandidate = null
        dismissedCompatUpgrade = null
        resetPushBufferLocked()
        tokenRequiredCandidates.clear()
        authoritativeUpgradeEpoch = null
        observedControlledEpoch = null
        unconfirmedBroadcastEpochs.clear()
        supersededUpgradeEpochs.clear()
        unfamiliarEpochBlockSeq = 0L
        pendingUnfamiliarSourceEpochs.clear()
        pendingAmbiguousAutoWriteBlockSeq = null
        maxUpgradeRevisionByEpoch.clear()
        epochObservationSeq = 0L
        latestEpochObservationSeqByEpoch.clear()
        lastCommittedAutoWrite = null
        clearActivePreflightLocked()
    }

    /** Caller MUST hold `runtime.hubStorageLock`. Cancels update & history jobs (fences must already be advanced). */
    fun cancelJobsLocked() {
        updatesJob?.cancel()
        updatesJob = null
        updateHistoryJob?.cancel()
        updateHistoryJob = null
    }

    /** Caller MUST hold `runtime.hubStorageLock`. Clears active operation markers after jobs have been cancelled. */
    fun resetActiveOpLocked() {
        activeUpdatesOp = ActiveUpdatesOp.None
        activeUpdatesDispatchedWrite = false
    }

    /** Caller MUST hold `runtime.hubStorageLock`. */
    fun clearLocked() {
        advanceFencesLocked()
        resetStateBeforeCancelLocked()
        cancelJobsLocked()
        resetActiveOpLocked()
    }

    internal data class PreCancelRouteSnapshot(
        val hadActiveUpdateOp: Boolean,
        val hadActiveHistoryJob: Boolean,
        val interruptedUpdateOp: ActiveUpdatesOp,
        val interruptedDispatchedWrite: Boolean,
    )

    /** Caller MUST hold `runtime.hubStorageLock`. Captures active update flags before any job cancellation. */
    fun captureRouteChangeLocked(currentSettings: SpatialServerSettingsState): PreCancelRouteSnapshot =
        PreCancelRouteSnapshot(
            hadActiveUpdateOp = updatesJob?.isActive == true ||
                activeUpdatesOp != ActiveUpdatesOp.None ||
                currentSettings.updatesLoading ||
                currentSettings.updatesBusy ||
                currentSettings.updatesChecking,
            hadActiveHistoryJob = updateHistoryJob?.isActive == true,
            interruptedUpdateOp = activeUpdatesOp,
            interruptedDispatchedWrite = activeUpdatesDispatchedWrite,
        )

    /** Caller MUST hold `runtime.hubStorageLock`. Cancels update jobs and reconciles causal state after all fences are advanced. */
    fun applyRouteChangeAfterFencesLocked(
        snapshot: PreCancelRouteSnapshot,
        currentSettings: SpatialServerSettingsState,
    ): UpdatesRouteChangeImpact {
        cancelJobsLocked()
        resetActiveOpLocked()
        clearActivePreflightLocked()
        if (snapshot.hadActiveUpdateOp) {
            consumeResidualPushConflictLocked(
                committedStatus = null,
                previousStatus = currentSettings.updateStatus,
            )
            if (snapshot.interruptedUpdateOp == ActiveUpdatesOp.AutoWrite && snapshot.interruptedDispatchedWrite) {
                unfamiliarEpochBlockSeq += 1L
                pendingAmbiguousAutoWriteBlockSeq = unfamiliarEpochBlockSeq
            }
        }
        return UpdatesRouteChangeImpact(
            hadActiveUpdateOp = snapshot.hadActiveUpdateOp,
            hadActiveHistoryJob = snapshot.hadActiveHistoryJob,
            interruptedDispatchedWrite = snapshot.interruptedDispatchedWrite,
        )
    }

    /** Caller MUST hold `runtime.hubStorageLock`. */
    fun onHubRouteChangedLocked(currentSettings: SpatialServerSettingsState): UpdatesRouteChangeImpact {
        val snapshot = captureRouteChangeLocked(currentSettings)
        advanceFencesLocked()
        return applyRouteChangeAfterFencesLocked(snapshot, currentSettings)
    }

    /** Caller MUST hold [runtime.hubStorageLock]. */
    internal fun resetPushBufferLocked() {
        deferredHubUpdatePush = null
        deferredPushEpochs.clear()
        deferredHubUpdateInvalidatesHistory = false
        deferredSawInProgressPush = false
        deferredRedactedCompatWarningNeedsRefresh = false
        deferredPushArrivalCount = 0
        receivedAnyHubUpdatePushDuringOp = false
        observedHttpAutoDisagreementDuringOp = false
        activeReconcileBaselineStatus = null
        activeReconcileConfirmedBlockSeq = 0L
        activeUpdatesDispatchedWrite = false
    }

    /**
     * Caller MUST hold [runtime.hubStorageLock]. Captures known epochs and the unfamiliar-block sequence observed
     * BEFORE starting an HTTP call so only causally prior epochs and causally prior replay blocks (never
     * broadcasts arriving while the HTTP call is in flight) can be retired or cleared when it returns.
     */
    internal fun snapshotHttpCausalStateLocked(): HttpCausalSnapshot {
        val candidates = buildSet {
            establishedUpgradeEpochLocked()?.let(::add)
            addAll(unconfirmedBroadcastEpochs)
        }
        val seqs = HashMap<String, Long>(candidates.size)
        for (candidate in candidates) {
            seqs[candidate] = latestEpochObservationSeqByEpoch[candidate] ?: 0L
        }
        return HttpCausalSnapshot(
            retireCandidates = candidates,
            unfamiliarBlockSeq = unfamiliarEpochBlockSeq,
            retireCandidateObservationSeqs = seqs,
        )
    }

    /** Caller MUST hold [runtime.hubStorageLock]. Clears unfamiliar-source replay blocks established at or before [maxBlockSeq]. */
    internal fun clearCausallyPriorUnfamiliarBlocksLocked(epochs: Iterable<String>, maxBlockSeq: Long) {
        for (epoch in epochs) {
            val blockedAt = pendingUnfamiliarSourceEpochs[epoch] ?: continue
            if (blockedAt <= maxBlockSeq) {
                pendingUnfamiliarSourceEpochs.remove(epoch)
            }
        }
    }

    /** Caller MUST hold [runtime.hubStorageLock]. Establishes a sequenced replay block against the established controlled epoch when a non-authoritative unfamiliar response is withheld. */
    internal fun recordUnfamiliarSourceReplayBlockLocked(status: HubUpdateStatus?) {
        if (status != null && isUnfamiliarBroadcastEpochLocked(status)) {
            establishedUpgradeEpochLocked()?.let { sourceEpoch ->
                unfamiliarEpochBlockSeq += 1L
                pendingUnfamiliarSourceEpochs[sourceEpoch] = unfamiliarEpochBlockSeq
            }
        }
    }

    /**
     * Immediately records controlled epoch/revision watermarks, compatibility-token requirements, and
     * auto-update disagreements for any returned HTTP [status] under [runtime.hubStorageLock] before sibling awaits
     * or cancellation. Superseded responses (`updatesSeq != expectedSeq`) record protective evidence without
     * establishing a new authoritative epoch, retiring epochs, or clearing replay blocks, and immediately
     * invalidate any currently displayed status that conflicts with the newly recorded evidence.
     */
    internal fun observeHttpStatusForCurrentHubGen(
        hubGen: Long,
        expectedSeq: Long,
        status: HubUpdateStatus,
        causalSnapshot: HttpCausalSnapshot = HttpCausalSnapshot(),
        isAsyncCheckResponse: Boolean = false,
        isRouteCurrent: () -> Boolean = { true },
    ): HubUpdateStatus {
        synchronized(runtime.hubStorageLock) {
            if (runtime.isCurrentHubGen(hubGen) && isRouteCurrent()) {
                val isCurrentOp = updatesSeq == expectedSeq
                val behindWatermark = isBehindObservedRevisionLocked(status)
                val activeAutoWrite = lastCommittedAutoWrite
                val observedAutoDisagreement = !behindWatermark &&
                    activeAutoWrite != null &&
                    status.auto != activeAutoWrite.auto
                // An async check can return a server-cached snapshot predating a recent auto-update PUT
                // (or an unresolved ambiguous-write barrier whose local anchor still reflects the pre-write polarity).
                val blockedByCachedCheckAuto = isAsyncCheckResponse &&
                    (observedAutoDisagreement || pendingAmbiguousAutoWriteBlockSeq != null)
                val blockedByNewerUnfamiliar = isCurrentOp && (
                    hasNewerUnfamiliarBlockForStatusLocked(status, causalSnapshot) ||
                        blockedByCachedCheckAuto
                    )
                if (!behindWatermark) {
                    if (blockedByNewerUnfamiliar) {
                        // Preserve higher revision and unfamiliar-epoch replay protection from a blocked HTTP
                        // response without establishing an authoritative epoch, retiring prior epochs, or clearing replay blocks.
                        recordUnfamiliarSourceReplayBlockLocked(status)
                        recordObservedUpgradeRevisionLocked(
                            status = status,
                            authoritativeHttp = false,
                            causalSnapshot = HttpCausalSnapshot(),
                        )
                    } else {
                        if (!isCurrentOp) {
                            recordUnfamiliarSourceReplayBlockLocked(status)
                        }
                        recordObservedUpgradeRevisionLocked(
                            status = status,
                            authoritativeHttp = isCurrentOp,
                            causalSnapshot = if (isCurrentOp) causalSnapshot else HttpCausalSnapshot(),
                        )
                    }
                }
                if (!status.confirmClientCompat.isNullOrBlank()) {
                    SpatialServerSettingsModel.tokenRequirementKey(status)?.let(tokenRequiredCandidates::add)
                }
                if (observedAutoDisagreement) {
                    if (isCurrentOp) {
                        observedHttpAutoDisagreementDuringOp = true
                    } else {
                        unfamiliarEpochBlockSeq += 1L
                        pendingAmbiguousAutoWriteBlockSeq = unfamiliarEpochBlockSeq
                    }
                }
                if (!isCurrentOp) {
                    val displayed = runtime.state.value.serverSettings.updateStatus
                    val displayedEpoch = displayed?.upgrade?.epoch?.raw?.trim().orEmpty()
                    val displayedTokenKey = SpatialServerSettingsModel.tokenRequirementKey(displayed)
                    val contradictsDisplayed = displayed != null && (
                        observedAutoDisagreement ||
                            isBehindObservedRevisionLocked(displayed) ||
                            (displayedEpoch.isNotEmpty() && displayedEpoch in pendingUnfamiliarSourceEpochs) ||
                            (displayedEpoch.isEmpty() && hasUnresolvedControlledEpochLocked()) ||
                            unconfirmedBroadcastEpochs.any { ep -> ep != displayedEpoch && ep !in supersededUpgradeEpochs } ||
                            (displayedTokenKey != null &&
                                displayedTokenKey in tokenRequiredCandidates &&
                                displayed.confirmClientCompat.isNullOrBlank() &&
                                SpatialServerSettingsModel.canStartUpdate(displayed))
                        )
                    if (contradictsDisplayed) {
                        runtime.state.update { current ->
                            val curSs = current.serverSettings
                            current.copy(
                                serverSettings = curSs.copy(
                                    updatesStatusStale = true,
                                    pendingCompatConfirmStatus = null,
                                    pendingCompatNow = false,
                                    updatesError = curSs.updatesError ?: "server_update_sync_stale",
                                ),
                            )
                        }
                    }
                }
            }
        }
        return status
    }

    /** Caller MUST hold [runtime.hubStorageLock]. Records a committed (or provisional post-PUT) auto-update write. */
    internal fun recordCommittedAutoWriteLocked(
        writtenStatus: HubUpdateStatus,
    ) {
        val epoch = writtenStatus.upgrade?.epoch?.raw?.trim().orEmpty()
        val rev = writtenStatus.upgrade?.revision ?: 0
        if (epoch.isNotEmpty() && rev > 0) {
            lastCommittedAutoWrite = AutoWriteSnapshot(
                epoch = epoch,
                revision = rev,
                auto = writtenStatus.auto,
            )
        } else if (epoch.isEmpty() && rev == 0) {
            lastCommittedAutoWrite = AutoWriteSnapshot(
                epoch = "",
                revision = 0,
                auto = writtenStatus.auto,
            )
        }
    }

    /** Caller MUST hold [runtime.hubStorageLock]. True when a same-revision or epochless opposite-polarity broadcast contradicts our active auto-update anchor. */
    internal fun isConflictingSameRevisionAutoBroadcastLocked(update: HubUpdateStatus): Boolean {
        val lastWrite = lastCommittedAutoWrite ?: return false
        if (update.auto == lastWrite.auto) return false
        val upg = update.upgrade
        val epoch = upg?.epoch?.raw?.trim().orEmpty()
        val rev = upg?.revision ?: 0
        return if (lastWrite.epoch.isNotEmpty() && lastWrite.revision > 0) {
            epoch == lastWrite.epoch && rev == lastWrite.revision
        } else {
            lastWrite.epoch.isEmpty() && epoch.isEmpty() && rev == 0
        }
    }

    /** Caller MUST hold [runtime.hubStorageLock]. Updates auto-write replay guards once authoritative HTTP confirms [status]. */
    internal fun reconcileAutoWriteSnapshotWithHttpLocked(
        status: HubUpdateStatus,
    ) {
        val epoch = status.upgrade?.epoch?.raw?.trim().orEmpty()
        val rev = status.upgrade?.revision ?: 0
        val lastWrite = lastCommittedAutoWrite
        if (epoch.isNotEmpty() && rev > 0) {
            // Preserve/re-anchor authoritative controlled auto-update state across revision and epoch
            // advances so a delayed same-revision opposite-polarity broadcast requires HTTP verification.
            lastCommittedAutoWrite = AutoWriteSnapshot(
                epoch = epoch,
                revision = rev,
                auto = status.auto,
            )
            return
        }
        if (lastWrite == null) return
        lastCommittedAutoWrite = AutoWriteSnapshot(
            epoch = "",
            revision = 0,
            auto = status.auto,
        )
    }

    /** Caller MUST hold [runtime.hubStorageLock]. Records an epoch/revision watermark from an HTTP or push payload. */
    internal fun recordObservedUpgradeRevisionLocked(
        status: HubUpdateStatus?,
        authoritativeHttp: Boolean = false,
        causalSnapshot: HttpCausalSnapshot = HttpCausalSnapshot(),
    ) {
        if (status == null) return
        val upg = status.upgrade
        val epoch = upg?.epoch?.raw?.trim().orEmpty()
        val effectiveRetireCandidates = causalSnapshot.retireCandidates.filterTo(HashSet()) { candidate ->
            val observedSeq = latestEpochObservationSeqByEpoch[candidate] ?: 0L
            val snapshotSeq = causalSnapshot.retireCandidateObservationSeqs[candidate] ?: 0L
            observedSeq <= snapshotSeq
        }
        if (epoch.isEmpty()) {
            if (authoritativeHttp) {
                // Per docs/operations/hub-update.md: an authoritative read with no epoch / no `upgrade`
                // retires ONLY causally prior epochs observed before the HTTP call started (never a new
                // controlled epoch broadcast or higher revision that arrived while the HTTP call was still in flight).
                effectiveRetireCandidates.forEach { supersededUpgradeEpochs += it }
                unconfirmedBroadcastEpochs.removeAll(effectiveRetireCandidates)
                if (authoritativeUpgradeEpoch in effectiveRetireCandidates) {
                    authoritativeUpgradeEpoch = null
                }
                if (observedControlledEpoch in effectiveRetireCandidates) {
                    observedControlledEpoch = null
                }
                clearCausallyPriorUnfamiliarBlocksLocked(effectiveRetireCandidates, causalSnapshot.unfamiliarBlockSeq)
            }
            return
        }
        if (epoch in supersededUpgradeEpochs) return
        if (authoritativeHttp) {
            effectiveRetireCandidates.forEach { candidate ->
                if (candidate != epoch) {
                    supersededUpgradeEpochs += candidate
                }
            }
            unconfirmedBroadcastEpochs.removeAll(effectiveRetireCandidates)
            unconfirmedBroadcastEpochs.remove(epoch)
            authoritativeUpgradeEpoch = epoch
            if (observedControlledEpoch in effectiveRetireCandidates || observedControlledEpoch == epoch) {
                observedControlledEpoch = null
            }
            // Authoritative HTTP confirmed the live epoch: clear ONLY unfamiliar-epoch replay blocks
            // established before this HTTP call started so blocks from later in-flight broadcasts stay active.
            clearCausallyPriorUnfamiliarBlocksLocked(effectiveRetireCandidates + epoch, causalSnapshot.unfamiliarBlockSeq)
        } else {
            if (authoritativeUpgradeEpoch == null && observedControlledEpoch == null && !hasUnresolvedControlledEpochLocked()) {
                observedControlledEpoch = epoch
            }
            if (epoch != authoritativeUpgradeEpoch) {
                unconfirmedBroadcastEpochs += epoch
            }
        }
        val rev = upg?.revision ?: 0
        val prevRev = maxUpgradeRevisionByEpoch[epoch]
        if (rev > 0 && (prevRev == null || rev > prevRev)) {
            maxUpgradeRevisionByEpoch[epoch] = rev
            epochObservationSeq += 1L
            latestEpochObservationSeqByEpoch[epoch] = epochObservationSeq
        } else if (epoch !in latestEpochObservationSeqByEpoch) {
            epochObservationSeq += 1L
            latestEpochObservationSeqByEpoch[epoch] = epochObservationSeq
        }
    }

    /** Caller MUST hold [runtime.hubStorageLock]. True when a source-epoch replay block or unconfirmed epoch newer than [causalSnapshot] invalidates [status]. */
    internal fun hasNewerUnfamiliarBlockForStatusLocked(
        status: HubUpdateStatus?,
        causalSnapshot: HttpCausalSnapshot,
    ): Boolean {
        if (status == null) return false
        val epoch = status.upgrade?.epoch?.raw?.trim().orEmpty()
        val hasNewerOtherEpoch = unconfirmedBroadcastEpochs.any { ep ->
            if (ep == epoch || ep in supersededUpgradeEpochs) return@any false
            if (ep !in causalSnapshot.retireCandidates) return@any true
            val observedSeq = latestEpochObservationSeqByEpoch[ep] ?: 0L
            val snapshotSeq = causalSnapshot.retireCandidateObservationSeqs[ep] ?: 0L
            observedSeq > snapshotSeq
        } || causalSnapshot.retireCandidates.any { ep ->
            if (ep == epoch || ep in supersededUpgradeEpochs) return@any false
            val observedSeq = latestEpochObservationSeqByEpoch[ep] ?: 0L
            val snapshotSeq = causalSnapshot.retireCandidateObservationSeqs[ep] ?: 0L
            observedSeq > snapshotSeq
        }
        if (hasNewerOtherEpoch) return true
        val ambigSeq = pendingAmbiguousAutoWriteBlockSeq
        if (ambigSeq != null && ambigSeq > causalSnapshot.unfamiliarBlockSeq) return true
        return pendingUnfamiliarSourceEpochs.values.any { blockSeq ->
            blockSeq > causalSnapshot.unfamiliarBlockSeq
        }
    }

    /** Caller MUST hold [runtime.hubStorageLock]. True when stale UI state, higher revision watermarks, or newer replay/epoch evidence invalidates dispatching a mutation against [baseline]. */
    internal fun isMutationBaselineInvalidatedLocked(
        baseline: HubUpdateStatus?,
        causalSnapshot: HttpCausalSnapshot,
        requireMissingCompatTokenCheck: Boolean = false,
        providedConfirmClientCompat: String? = null,
    ): Boolean {
        if (runtime.state.value.serverSettings.updatesStatusStale) return true
        if (pendingAmbiguousAutoWriteBlockSeq != null) return true
        if (baseline == null) return false
        if (isBehindObservedRevisionLocked(baseline)) return true
        if (hasNewerUnfamiliarBlockForStatusLocked(baseline, causalSnapshot)) return true
        val epoch = baseline.upgrade?.epoch?.raw?.trim().orEmpty()
        if (epoch.isNotEmpty() && epoch in pendingUnfamiliarSourceEpochs) return true
        if (epoch.isEmpty() && hasUnresolvedControlledEpochLocked()) return true
        if (unconfirmedBroadcastEpochs.any { ep -> ep != epoch && ep !in supersededUpgradeEpochs }) return true
        if (requireMissingCompatTokenCheck && providedConfirmClientCompat.isNullOrBlank()) {
            val key = SpatialServerSettingsModel.tokenRequirementKey(baseline)
            if (key != null &&
                key in tokenRequiredCandidates &&
                baseline.confirmClientCompat.isNullOrBlank() &&
                SpatialServerSettingsModel.canStartUpdate(baseline)
            ) {
                return true
            }
        }
        return false
    }

    /** Caller MUST hold [runtime.hubStorageLock]. True when [status] belongs to a superseded epoch or an older same-epoch revision. */
    internal fun isBehindObservedRevisionLocked(status: HubUpdateStatus?): Boolean {
        val upg = status?.upgrade ?: return false
        val epoch = upg.epoch.raw.trim()
        if (epoch.isEmpty()) return false
        if (epoch in supersededUpgradeEpochs) return true
        val maxRev = maxUpgradeRevisionByEpoch[epoch] ?: return false
        return maxRev > 0 && upg.revision < maxRev
    }

    /**
     * Caller MUST hold [runtime.hubStorageLock]. Returns the currently active controlled upgrade epoch, preferring
     * the HTTP-established [authoritativeUpgradeEpoch] and falling back to an accepted controlled broadcast's
     * epoch so a delayed epochless broadcast can never clear a broadcast-delivered controlled hard block.
     */
    internal fun establishedUpgradeEpochLocked(): String? =
        authoritativeUpgradeEpoch
            ?: observedControlledEpoch
            ?: runtime.state.value.serverSettings.updateStatus?.upgrade?.epoch?.raw?.trim()?.takeIf(String::isNotEmpty)

    /** Caller MUST hold [runtime.hubStorageLock]. True when any non-superseded controlled broadcast epoch awaits HTTP confirmation. */
    internal fun hasUnresolvedControlledEpochLocked(): Boolean =
        unconfirmedBroadcastEpochs.any { it !in supersededUpgradeEpochs }

    /**
     * Caller MUST hold [runtime.hubStorageLock]. True when a WebSocket broadcast drops an established epoch
     * (`upgrade == null` / blank epoch), carries a different non-superseded epoch from [establishedUpgradeEpochLocked],
     * or arrives while an unresolved controlled broadcast epoch awaits HTTP reconciliation after an epochless read.
     * Legacy hubs with no established or unresolved controlled epoch return false.
     */
    internal fun isUnfamiliarBroadcastEpochLocked(status: HubUpdateStatus?): Boolean {
        if (status == null) return false
        val currentEpoch = establishedUpgradeEpochLocked()
        if (currentEpoch == null) return hasUnresolvedControlledEpochLocked()
        val epoch = status.upgrade?.epoch?.raw?.trim().orEmpty()
        if (epoch.isEmpty()) return true
        return epoch != currentEpoch && epoch !in supersededUpgradeEpochs
    }

    /** Caller MUST hold [runtime.hubStorageLock]. */
    internal fun recordTokenRequirementLocked(
        status: HubUpdateStatus?,
        authoritativeHttp: Boolean = false,
        causalSnapshot: HttpCausalSnapshot = HttpCausalSnapshot(),
    ) {
        recordObservedUpgradeRevisionLocked(
            status = status,
            authoritativeHttp = authoritativeHttp,
            causalSnapshot = causalSnapshot,
        )
        if (status != null && !status.confirmClientCompat.isNullOrBlank()) {
            SpatialServerSettingsModel.tokenRequirementKey(status)?.let(tokenRequiredCandidates::add)
        }
    }
    internal var activePreflightConfirmToken: String? = null
    internal var activePreflightExpectedUpgrade: persona.core.contracts.generated.HubUpgradeStatus? = null
    internal var activePreflightExpectedRawToken: String? = null
    internal var preflightInvalidatedByPush: Boolean = false
    internal var activeCancelExpectedTarget: UpdateCancelTarget? = null
    internal var cancelInvalidatedByPush: Boolean = false

    /** Caller MUST hold [runtime.hubStorageLock]. */
    internal fun clearActivePreflightLocked() {
        activePreflightExpectedCandidate = null
        activePreflightConfirmToken = null
        activePreflightExpectedUpgrade = null
        activePreflightExpectedRawToken = null
        preflightInvalidatedByPush = false
        activeCancelExpectedTarget = null
        cancelInvalidatedByPush = false
    }

    /** Caller MUST hold [runtime.hubStorageLock]. */
    internal fun isStatusCompatibleWithActiveCancelLocked(status: HubUpdateStatus): Boolean {
        val target = activeCancelExpectedTarget ?: return true
        return SpatialServerSettingsModel.canCancelUpdate(status) &&
            SpatialServerSettingsModel.cancelTarget(status) == target
    }

    /** Caller MUST hold [runtime.hubStorageLock]. */
    internal fun isStatusCompatibleWithActivePreflightLocked(status: HubUpdateStatus): Boolean {
        val expectedFp = activePreflightExpectedCandidate
        val confirmTok = activePreflightConfirmToken
        val statusFp = SpatialServerSettingsModel.candidateFingerprint(status)
        val statusTok = status.confirmClientCompat?.trim()?.takeIf(String::isNotEmpty)
        val sameReleaseMeta = statusFp != null &&
            expectedFp != null &&
            statusFp.releaseOnly() == expectedFp.releaseOnly() &&
            statusFp.bad == expectedFp.bad &&
            statusFp.held == expectedFp.held
        val compatMatch = SpatialServerSettingsModel.isMatchingCompatUpgrade(
            incoming = status.upgrade,
            authorized = activePreflightExpectedUpgrade,
            incomingHasToken = statusTok != null,
        )
        return if (confirmTok != null) {
            sameReleaseMeta &&
                status.canUpdate &&
                !status.isHardBlocked &&
                !SpatialServerSettingsModel.isInProgress(status) &&
                !SpatialServerSettingsModel.isFailedStatus(status) &&
                compatMatch &&
                (statusTok == null || statusTok == confirmTok)
        } else {
            sameReleaseMeta &&
                SpatialServerSettingsModel.canStartUpdate(status) &&
                compatMatch &&
                (statusTok == null || statusTok == activePreflightExpectedRawToken)
        }
    }

    internal fun pendingCompatFromStatusLocked(status: HubUpdateStatus): HubUpdateStatus? {
        if (!SpatialServerSettingsModel.canConfirmClientCompat(status)) {
            if (status.confirmClientCompat.isNullOrBlank()) {
                val sameCandidate = dismissedCompatCandidate != null &&
                    SpatialServerSettingsModel.candidateFingerprint(status)?.releaseOnly() == dismissedCompatCandidate?.releaseOnly()
                val sameImpact = status.isClientCompatWarning &&
                    (status.upgrade == null ||
                        SpatialServerSettingsModel.isMatchingCompatUpgrade(
                            incoming = status.upgrade,
                            authorized = dismissedCompatUpgrade,
                            incomingHasToken = false,
                        ))
                // Preserve dismissal across tokenless status refreshes for the exact same candidate & compat impact
                // so a subsequent check returning the original dismissed token does not reopen the banner.
                if (!sameCandidate || !sameImpact) {
                    dismissedCompatToken = null
                    dismissedCompatCandidate = null
                    dismissedCompatUpgrade = null
                }
            }
            return null
        }
        val token = status.confirmClientCompat?.trim()?.takeIf(String::isNotEmpty) ?: return null
        val fp = SpatialServerSettingsModel.candidateFingerprint(status)
        if (token == dismissedCompatToken &&
            fp?.releaseOnly() == dismissedCompatCandidate?.releaseOnly() &&
            status.upgrade == dismissedCompatUpgrade
        ) {
            return null
        }
        dismissedCompatToken = null
        dismissedCompatCandidate = null
        dismissedCompatUpgrade = null
        return status
    }

    /** Caller MUST hold [runtime.hubStorageLock]. Cancels any in-flight background history refresh and returns its fenced sequence. */
    internal fun invalidateUpdateHistoryLocked(): Long {
        updateHistorySeq += 1L
        updateHistoryJob?.cancel()
        updateHistoryJob = null
        return updateHistorySeq
    }

    internal fun shouldInvalidateHistoryOnPush(
        prev: HubUpdateStatus?,
        next: HubUpdateStatus,
    ): Boolean {
        val prevInProgress = SpatialServerSettingsModel.isInProgress(prev)
        val nextInProgress = SpatialServerSettingsModel.isInProgress(next)
        if (prevInProgress && !nextInProgress) return true
        if (prev != null && (prev.version != next.version || prev.build != next.build)) return true
        val prevAttempt = prev?.upgrade?.attempt?.id?.raw?.trim()?.takeIf(String::isNotEmpty)
        val nextAttempt = next.upgrade?.attempt?.id?.raw?.trim()?.takeIf(String::isNotEmpty)
        val prevCand = prev?.upgrade?.candidateId?.raw?.trim()?.takeIf(String::isNotEmpty)
        val nextCand = next.upgrade?.candidateId?.raw?.trim()?.takeIf(String::isNotEmpty)
        val prevLatest = prev?.latest?.let { it.version to it.build }
        val nextLatest = next.latest?.let { it.version to it.build }
        // A replacement download/install attempt (e.g. attempt A canceled and attempt B started) invalidates
        // history even though both statuses are in-progress on the same running version/build.
        if (prevInProgress && nextInProgress && (
                (prevAttempt != null && nextAttempt != null && prevAttempt != nextAttempt) ||
                    (prevCand != null && nextCand != null && prevCand != nextCand) ||
                    (prevLatest != null && nextLatest != null && prevLatest != nextLatest)
                )
        ) {
            return true
        }
        val nextState = next.state.trim().lowercase()
        val prevState = prev?.state?.trim()?.lowercase()
        val isTerminalOutcome = nextState == "updated" || nextState == "rolled_back" || nextState == "failed" || nextState == "held"
        if (!isTerminalOutcome) return false
        if (nextState != prevState) return true
        return prevAttempt != nextAttempt ||
            prevCand != nextCand ||
            prevLatest != nextLatest ||
            prev.error != next.error
    }

    internal fun needsAuthorizedCompatRefreshForPush(
        update: HubUpdateStatus,
        redacted: Boolean,
        resolvedPendingCompat: HubUpdateStatus? = null,
    ): Boolean = redacted &&
        update.isClientCompatWarning &&
        SpatialServerSettingsModel.canStartUpdate(update) &&
        (update.confirmClientCompat.isNullOrBlank() ||
            (resolvedPendingCompat == null && update.upgrade?.affectedClients.isNullOrEmpty()))

    /** Applies a live `hub_update` server push, queuing it if an update read/write is currently in flight. */
    fun onHubUpdateEvent(
        update: HubUpdateStatus,
        redacted: Boolean = false,
        expectedHubGen: Long,
    ) {
        var historyRefreshSeq: Long? = null
        var triggerAuthoritativeRefresh = false
        synchronized(runtime.hubStorageLock) {
            if (!runtime.isCurrentHubGen(expectedHubGen)) return
            val mode = runtime.state.value.workspaceMode
            if (mode !is WorkspaceMode.Live || runtime.isUnavailableMode(mode)) return
            val ss = runtime.state.value.serverSettings
            // Drop delayed replays from superseded epochs OR older same-epoch revisions so they can never
            // overwrite a newer hard block, clear stale protection, or arm a superseded confirmation.
            if (isBehindObservedRevisionLocked(update) ||
                SpatialServerSettingsModel.isOlderUpgradeRevision(ss.updateStatus, update) ||
                SpatialServerSettingsModel.isOlderUpgradeRevision(activeReconcileBaselineStatus, update) ||
                SpatialServerSettingsModel.isOlderUpgradeRevision(deferredHubUpdatePush, update)
            ) {
                return
            }
            val unfamiliarEpoch = isUnfamiliarBroadcastEpochLocked(update)
            val redactedNeedsCompatRefresh = needsAuthorizedCompatRefreshForPush(update, redacted)
            val updateEpoch = update.upgrade?.epoch?.raw?.trim().orEmpty()
            val sourceEpochBlocked = !unfamiliarEpoch &&
                updateEpoch.isNotEmpty() &&
                updateEpoch in pendingUnfamiliarSourceEpochs
            if (unfamiliarEpoch) {
                establishedUpgradeEpochLocked()?.let { sourceEpoch ->
                    unfamiliarEpochBlockSeq += 1L
                    pendingUnfamiliarSourceEpochs[sourceEpoch] = unfamiliarEpochBlockSeq
                }
                // Record the unfamiliar epoch's observed revision watermark (without establishing it as
                // authoritative or superseding the current epoch) so stale HTTP reads for that epoch are rejected.
                recordObservedUpgradeRevisionLocked(update, authoritativeHttp = false)
            } else if (sourceEpochBlocked) {
                // Always record any newer source-epoch revision watermark, opposite-auto conflict barrier,
                // and redacted compatibility-warning recovery need BEFORE suppressing replay application so
                // neither an active cached Check nor an active op loses conflict or compatibility evidence.
                recordObservedUpgradeRevisionLocked(update, authoritativeHttp = false)
                if (isConflictingSameRevisionAutoBroadcastLocked(update)) {
                    unfamiliarEpochBlockSeq += 1L
                    pendingAmbiguousAutoWriteBlockSeq = unfamiliarEpochBlockSeq
                }
                if (ss.updatesBusy || ss.updatesLoading) {
                    if (redactedNeedsCompatRefresh) {
                        deferredRedactedCompatWarningNeedsRefresh = true
                    }
                    return
                }
                if (pendingAmbiguousAutoWriteBlockSeq == null && !redactedNeedsCompatRefresh) {
                    return
                }
            } else {
                recordObservedUpgradeRevisionLocked(update, authoritativeHttp = false)
            }
            if (ss.updatesBusy || ss.updatesLoading) {
                if (!unfamiliarEpoch) {
                    recordTokenRequirementLocked(update, authoritativeHttp = false)
                }
                val reconciledBaseline = activeReconcileBaselineStatus
                val activeAmbigSeq = pendingAmbiguousAutoWriteBlockSeq
                if (!unfamiliarEpoch &&
                    !redactedNeedsCompatRefresh &&
                    reconciledBaseline != null &&
                    (activeAmbigSeq == null || activeReconcileConfirmedBlockSeq >= activeAmbigSeq) &&
                    deferredHubUpdatePush == null &&
                    SpatialServerSettingsModel.isEquivalentPushToStatus(update, reconciledBaseline)
                ) {
                    return
                }
                if (!unfamiliarEpoch && isConflictingSameRevisionAutoBroadcastLocked(update)) {
                    // Establish the reconciliation barrier BEFORE the active op's reconciliation consumes
                    // the push buffer so a failed recovery GET never loses buffered opposite-auto evidence,
                    // without letting a same-polarity push invalidate an already-causal recovery GET.
                    unfamiliarEpochBlockSeq += 1L
                    pendingAmbiguousAutoWriteBlockSeq = unfamiliarEpochBlockSeq
                }
                if (redactedNeedsCompatRefresh) {
                    deferredRedactedCompatWarningNeedsRefresh = true
                }
                receivedAnyHubUpdatePushDuringOp = true
                deferredPushArrivalCount += 1
                if (SpatialServerSettingsModel.isInProgress(update)) {
                    deferredSawInProgressPush = true
                }
                val comparisonPrev = deferredHubUpdatePush ?: activeReconcileBaselineStatus ?: ss.updateStatus
                if (unfamiliarEpoch || shouldInvalidateHistoryOnPush(comparisonPrev, update)) {
                    deferredHubUpdateInvalidatesHistory = true
                }
                if (activePreflightExpectedCandidate != null || activePreflightConfirmToken != null) {
                    if (unfamiliarEpoch || !isStatusCompatibleWithActivePreflightLocked(update)) {
                        preflightInvalidatedByPush = true
                    }
                }
                if (activeCancelExpectedTarget != null && (unfamiliarEpoch || !isStatusCompatibleWithActiveCancelLocked(update))) {
                    cancelInvalidatedByPush = true
                }
                deferredPushEpochs += updateEpoch
                deferredHubUpdatePush = update
                return
            }
            val idleConflictingAuto = !unfamiliarEpoch &&
                (pendingAmbiguousAutoWriteBlockSeq != null || isConflictingSameRevisionAutoBroadcastLocked(update))
            if (unfamiliarEpoch || idleConflictingAuto || (sourceEpochBlocked && redactedNeedsCompatRefresh)) {
                if (idleConflictingAuto) {
                    // Establish the reconciliation barrier BEFORE launching the recovery GET so if
                    // recovery fails (IOException / 404), replaying the older anchor cannot clear stale
                    // or re-enable mutations without authoritative HTTP confirmation.
                    unfamiliarEpochBlockSeq += 1L
                    pendingAmbiguousAutoWriteBlockSeq = unfamiliarEpochBlockSeq
                }
                // Reconcile unfamiliar epochs or delayed same-revision preference broadcasts via authoritative
                // HTTP before clearing hard blocks, reverting settings writes, or permitting mutations.
                runtime.state.update { ui ->
                    ui.copy(
                        serverSettings = ui.serverSettings.copy(
                            updatesStatusStale = true,
                            updateHistoryStale = if (unfamiliarEpoch) true else ui.serverSettings.updateHistoryStale,
                            pendingCompatConfirmStatus = null,
                            pendingCompatNow = false,
                            updatesError = "server_update_sync_stale",
                        ),
                    )
                }
                triggerAuthoritativeRefresh = true
            } else {
                val (histSeq, needsCompatRefresh) = applyHubUpdatePushLocked(
                    update = update,
                    redacted = redacted,
                    expectedHubGen = expectedHubGen,
                    forceInvalidateHistory = false,
                )
                historyRefreshSeq = histSeq
                triggerAuthoritativeRefresh = needsCompatRefresh
            }
        }
        if (triggerAuthoritativeRefresh) {
            refreshUpdates(expectedHubGen = expectedHubGen)
            return
        }
        historyRefreshSeq?.let { seq ->
            refreshUpdateHistoryAfterPush(expectedHubGen, seq)
        }
    }

    /** Caller MUST hold [runtime.hubStorageLock]. Returns `(historyRefreshSeq, needsAuthorizedCompatRefresh)`. */
    internal fun applyHubUpdatePushLocked(
        update: HubUpdateStatus,
        redacted: Boolean,
        expectedHubGen: Long,
        forceInvalidateHistory: Boolean,
    ): Pair<Long?, Boolean> {
        var invalidateHistory = forceInvalidateHistory
        var needsAuthorizedCompatRefresh = false
        runtime.state.update { ui ->
            val ss = ui.serverSettings
            if (ss.updateStatus == null || !ss.updatesSupported || shouldInvalidateHistoryOnPush(ss.updateStatus, update)) {
                invalidateHistory = true
            }
            val nextPendingCompat = when {
                SpatialServerSettingsModel.canConfirmClientCompat(update) -> pendingCompatFromStatusLocked(update)
                ss.pendingCompatConfirmStatus != null &&
                    update.canUpdate &&
                    !update.isHardBlocked &&
                    !SpatialServerSettingsModel.isInProgress(update) &&
                    !SpatialServerSettingsModel.isFailedStatus(update) &&
                    update.isClientCompatWarning &&
                    SpatialServerSettingsModel.matchesCandidateCompatProjection(update, ss.pendingCompatConfirmStatus) ->
                    ss.pendingCompatConfirmStatus
                else -> null
            }
            val effectiveUpdate = if (nextPendingCompat != null && update.confirmClientCompat.isNullOrBlank()) {
                update.copy(
                    confirmClientCompat = nextPendingCompat.confirmClientCompat,
                    upgrade = SpatialServerSettingsModel.mergeRedactedUpgrade(update.upgrade, nextPendingCompat.upgrade),
                )
            } else {
                update
            }
            val incomingTokenKey = SpatialServerSettingsModel.tokenRequirementKey(effectiveUpdate)
            val incomingFailed = SpatialServerSettingsModel.isFailedStatus(effectiveUpdate)
            val matchesProtectedCandidate = incomingTokenKey != null && incomingTokenKey in tokenRequiredCandidates
            val keepsTokenLostStale = matchesProtectedCandidate &&
                effectiveUpdate.confirmClientCompat.isNullOrBlank() &&
                SpatialServerSettingsModel.canStartUpdate(effectiveUpdate)
            // When a redacted push introduces an actionable compatibility warning without usable
            // confirmation details (e.g. mid-install preflight stopped with client_compat_warning),
            // fetch full authorized status immediately so the confirmation banner & affected-client list appear.
            needsAuthorizedCompatRefresh = needsAuthorizedCompatRefreshForPush(
                update = effectiveUpdate,
                redacted = redacted,
                resolvedPendingCompat = nextPendingCompat,
            )
            val nextStatusStale = incomingFailed || keepsTokenLostStale || needsAuthorizedCompatRefresh
            val recoveringStaleStatus = ss.updatesStatusStale && !nextStatusStale
            val retryingIdleStaleHistory = ss.updateHistoryStale && updateHistoryJob?.isActive != true
            if (recoveringStaleStatus || retryingIdleStaleHistory || needsAuthorizedCompatRefresh) {
                invalidateHistory = true
            }
            recordTokenRequirementLocked(effectiveUpdate)
            val effEpoch = effectiveUpdate.upgrade?.epoch?.raw?.trim().orEmpty()
            val effRev = effectiveUpdate.upgrade?.revision ?: 0
            lastCommittedAutoWrite?.let { lastWrite ->
                if (effEpoch.isNotEmpty() && effRev > 0) {
                    if (effEpoch != lastWrite.epoch || effRev > lastWrite.revision) {
                        lastCommittedAutoWrite = AutoWriteSnapshot(
                            epoch = effEpoch,
                            revision = effRev,
                            auto = effectiveUpdate.auto,
                        )
                    }
                } else if (effEpoch != lastWrite.epoch || effRev > lastWrite.revision) {
                    lastCommittedAutoWrite = null
                }
            }
            val nextUpdatesError = when {
                keepsTokenLostStale -> "server_update_sync_stale"
                !incomingFailed -> null
                ss.updatesError == "server_update_candidate_changed" ||
                    ss.updatesError == "server_update_source_changed" -> null
                else -> ss.updatesError
            }
            val committedPendingCompat = if (keepsTokenLostStale) null else nextPendingCompat
            ui.copy(
                serverSettings = ss.copy(
                    hubGeneration = expectedHubGen,
                    updatesLoaded = true,
                    updatesSupported = true,
                    updateStatus = effectiveUpdate,
                    updatesStatusStale = nextStatusStale,
                    updateHistoryStale = if (invalidateHistory) true else ss.updateHistoryStale,
                    pendingCompatConfirmStatus = committedPendingCompat,
                    pendingCompatNow = if (committedPendingCompat != null) ss.pendingCompatNow else false,
                    updatesHardBlocked = effectiveUpdate.isHardBlocked,
                    updatesError = nextUpdatesError,
                ),
            )
        }
        val histSeq = if (invalidateHistory && !needsAuthorizedCompatRefresh) invalidateUpdateHistoryLocked() else null
        return histSeq to needsAuthorizedCompatRefresh
    }

    internal data class ReconciledUpdateOutcome(
        val statusResult: Result<HubUpdateStatus>,
        val historyResult: Result<List<HubUpdateRecord>>?,
        val historyInvalidated: Boolean,
        val historyTrustworthy: Boolean,
        val confirmedUnfamiliarBlockSeq: Long = 0L,
    )

    /**
     * Reconciles a completed HTTP [initialStatus] whenever live `HubUpdateEvent` pushes arrived while the
     * operation was in flight and disagreed with [initialStatus] (or when [forceInitialRecheck] is set after
     * a multi-push preflight invalidation). When [fetchHistory] is true, also sequences post-transition
     * `api.history()` inside the bounded loop so late pushes arriving during history refetch are never dropped
     * and failed reconciliations never expose stale pre-completion parallel history.
     */
    internal fun matchesTokenCarrier(
        candidate: HubUpdateStatus,
        carrier: HubUpdateStatus,
    ): Boolean = SpatialServerSettingsModel.canConfirmClientCompat(carrier) &&
        candidate.canUpdate &&
        !candidate.isHardBlocked &&
        !SpatialServerSettingsModel.isInProgress(candidate) &&
        !SpatialServerSettingsModel.isFailedStatus(candidate) &&
        candidate.isClientCompatWarning &&
        SpatialServerSettingsModel.matchesCandidateCompatProjection(candidate, carrier)

    internal suspend fun reconcileStatusAgainstBufferedPushes(
        hubGen: Long,
        seq: Long,
        api: HubUpdates,
        conn: OkHttpHubConnection?,
        isOverride: Boolean,
        previousStatus: HubUpdateStatus?,
        initialStatus: HubUpdateStatus,
        initialHistoryRes: Result<List<HubUpdateRecord>>? = null,
        fetchHistory: Boolean = false,
        forceInitialRecheck: Boolean = false,
        forceFreshHistory: Boolean = false,
        preservedTokenStatus: HubUpdateStatus? = null,
        initialCausalSnapshot: HttpCausalSnapshot = HttpCausalSnapshot(),
        isRouteCurrent: () -> Boolean = { true },
    ): ReconciledUpdateOutcome? {
        var currentStatus = initialStatus
        var currentHistoryRes = initialHistoryRes
        var activeCausalSnapshot = initialCausalSnapshot
        var latestConfirmedBlockSeq = 0L
        var everInvalidatedHistory = forceFreshHistory || shouldInvalidateHistoryOnPush(previousStatus, initialStatus)
        var needFreshHistory = everInvalidatedHistory
        var historyTrustworthy = !everInvalidatedHistory && (initialHistoryRes?.isSuccess == true)
        var pendingForceRecheck = forceInitialRecheck ||
            SpatialServerSettingsModel.isOlderUpgradeRevision(previousStatus, initialStatus)
        var highestObservedStatus: HubUpdateStatus =
            if (previousStatus != null && SpatialServerSettingsModel.isOlderUpgradeRevision(previousStatus, initialStatus)) {
                previousStatus
            } else {
                initialStatus
            }
        var sawBufferedInProgress = false
        var latestValidTokenStatus: HubUpdateStatus? = when {
            SpatialServerSettingsModel.canConfirmClientCompat(initialStatus) -> initialStatus
            preservedTokenStatus != null && matchesTokenCarrier(initialStatus, preservedTokenStatus) -> preservedTokenStatus
            else -> null
        }
        synchronized(runtime.hubStorageLock) {
            if (runtime.isCurrentHubGen(hubGen) && updatesSeq == seq) {
                if (!isRouteCurrent()) {
                    return ReconciledUpdateOutcome(
                        statusResult = Result.failure(HubFailure(HubError.NoNetwork)),
                        historyResult = currentHistoryRes,
                        historyInvalidated = true,
                        historyTrustworthy = false,
                    )
                }
                val behindInitial = isBehindObservedRevisionLocked(initialStatus)
                val blockedInitial = hasNewerUnfamiliarBlockForStatusLocked(initialStatus, initialCausalSnapshot)
                if (forceInitialRecheck || behindInitial || blockedInitial) {
                    pendingForceRecheck = true
                    if (!forceInitialRecheck && !behindInitial) {
                        recordUnfamiliarSourceReplayBlockLocked(initialStatus)
                        recordObservedUpgradeRevisionLocked(
                            status = initialStatus,
                            authoritativeHttp = false,
                            causalSnapshot = HttpCausalSnapshot(),
                        )
                    }
                } else {
                    latestConfirmedBlockSeq = initialCausalSnapshot.unfamiliarBlockSeq
                    recordObservedUpgradeRevisionLocked(
                        status = initialStatus,
                        authoritativeHttp = true,
                        causalSnapshot = initialCausalSnapshot,
                    )
                }
                activeReconcileBaselineStatus = if (pendingForceRecheck) null else currentStatus
                activeReconcileConfirmedBlockSeq = latestConfirmedBlockSeq
                if (!initialStatus.confirmClientCompat.isNullOrBlank() ||
                    (preservedTokenStatus != null && !preservedTokenStatus.confirmClientCompat.isNullOrBlank())
                ) {
                    recordTokenRequirementLocked(
                        status = initialStatus,
                        authoritativeHttp = !pendingForceRecheck,
                        causalSnapshot = initialCausalSnapshot,
                    )
                    recordTokenRequirementLocked(preservedTokenStatus, authoritativeHttp = false)
                }
            }
        }
        try {
            for (round in 0..MAX_PUSH_RECONCILE_ROUNDS) {
                var recheckCausalSnapshot = HttpCausalSnapshot()
                var recheckCarriedRedactedCompat = false
                val (needsRecheck, bufferedForRecheck) = synchronized(runtime.hubStorageLock) {
                    if (!runtime.isCurrentHubGen(hubGen) || updatesSeq != seq || runtime.isUnavailableMode(runtime.state.value.workspaceMode)) {
                        return null
                    }
                    if (!isRouteCurrent()) {
                        return ReconciledUpdateOutcome(
                            statusResult = Result.failure(HubFailure(HubError.NoNetwork)),
                            historyResult = currentHistoryRes,
                            historyInvalidated = true,
                            historyTrustworthy = false,
                        )
                    }
                    val buffered = deferredHubUpdatePush
                    val establishedEpoch = establishedUpgradeEpochLocked()
                    val bufferedUnfamiliarEpoch = isUnfamiliarBroadcastEpochLocked(buffered) ||
                        if (establishedEpoch != null) {
                            deferredPushEpochs.any { ep ->
                                ep != establishedEpoch && (ep.isEmpty() || ep !in supersededUpgradeEpochs)
                            }
                        } else {
                            hasUnresolvedControlledEpochLocked() && deferredPushEpochs.isNotEmpty()
                        }
                    if (bufferedUnfamiliarEpoch) {
                        // A first-refresh conflict (including a multi-push burst whose later push overwrote
                        // deferredHubUpdatePush) still needs a sequenced source-epoch replay block before
                        // capturing the recheck snapshot so failed reconciliation never lets the older HTTP epoch replay.
                        establishedEpoch?.let { sourceEpoch ->
                            unfamiliarEpochBlockSeq += 1L
                            pendingUnfamiliarSourceEpochs[sourceEpoch] = unfamiliarEpochBlockSeq
                        }
                    } else {
                        recordObservedUpgradeRevisionLocked(buffered, authoritativeHttp = false)
                    }
                    if (buffered != null && !bufferedUnfamiliarEpoch && !SpatialServerSettingsModel.isOlderUpgradeRevision(highestObservedStatus, buffered)) {
                        highestObservedStatus = buffered
                    }
                    val bufferedInvalidates = deferredHubUpdateInvalidatesHistory
                    val bufferedSawInProgress = deferredSawInProgressPush || (buffered != null && SpatialServerSettingsModel.isInProgress(buffered))
                    val hasMultiPushBurst = deferredPushArrivalCount > 1
                    val bufferedAutoDisagrees = buffered != null && (
                        buffered.auto != currentStatus.auto ||
                            (lastCommittedAutoWrite != null && buffered.auto != lastCommittedAutoWrite!!.auto)
                        )
                    if (bufferedAutoDisagrees) {
                        unfamiliarEpochBlockSeq += 1L
                        pendingAmbiguousAutoWriteBlockSeq = unfamiliarEpochBlockSeq
                    }
                    val hasConflict = hasMultiPushBurst ||
                        bufferedUnfamiliarEpoch ||
                        deferredRedactedCompatWarningNeedsRefresh ||
                        isBehindObservedRevisionLocked(currentStatus) ||
                        hasNewerUnfamiliarBlockForStatusLocked(currentStatus, activeCausalSnapshot) ||
                        SpatialServerSettingsModel.isOlderUpgradeRevision(highestObservedStatus, currentStatus) ||
                        (buffered != null && !SpatialServerSettingsModel.isEquivalentPushToStatus(buffered, currentStatus))
                    val forced = pendingForceRecheck
                    val willRecheck = (forced || hasConflict) && round < MAX_PUSH_RECONCILE_ROUNDS
                    if (willRecheck) {
                        recheckCausalSnapshot = snapshotHttpCausalStateLocked()
                    }
                    if (bufferedSawInProgress) {
                        sawBufferedInProgress = true
                    }
                    if (bufferedInvalidates) {
                        everInvalidatedHistory = true
                        needFreshHistory = true
                        historyTrustworthy = false
                    }
                    if (buffered != null && shouldInvalidateHistoryOnPush(currentStatus, buffered)) {
                        everInvalidatedHistory = true
                        needFreshHistory = true
                        historyTrustworthy = false
                    }
                    if (!willRecheck && hasConflict && sawBufferedInProgress) {
                        everInvalidatedHistory = true
                        historyTrustworthy = false
                    }
                    // Fail-closed token hygiene: a multi-push burst, a replacement token, or any incompatible
                    // push invalidates any previously carried confirmation token so reconciliation can never
                    // resurrect a superseded token when a subsequent authoritative status() is tokenless.
                    if (hasMultiPushBurst) {
                        latestValidTokenStatus = null
                    } else if (buffered != null) {
                        val carry = latestValidTokenStatus
                        if (carry != null) {
                            val bufferedToken = buffered.confirmClientCompat?.trim()?.takeIf(String::isNotEmpty)
                            val carryToken = carry.confirmClientCompat?.trim()?.takeIf(String::isNotEmpty)
                            val compatibleWithCarry = (bufferedToken == null || bufferedToken == carryToken) &&
                                matchesTokenCarrier(buffered, carry)
                            if (!compatibleWithCarry) {
                                latestValidTokenStatus = null
                            }
                        }
                    }
                    if (willRecheck || !hasConflict) {
                        // Only clear the buffer when we are about to reconcile it (or it matches currentStatus);
                        // at exhaustion, retain a conflicting push/burst so the final commit fails closed instead of discarding it.
                        if (willRecheck) {
                            // Clear any prior baseline while a live recheck GET is in flight so incoming pushes
                            // can never be deduplicated against an unconfirmed or superseded snapshot.
                            activeReconcileBaselineStatus = null
                            activeReconcileConfirmedBlockSeq = 0L
                        }
                        recheckCarriedRedactedCompat = willRecheck && deferredRedactedCompatWarningNeedsRefresh
                        deferredHubUpdatePush = null
                        deferredPushEpochs.clear()
                        deferredHubUpdateInvalidatesHistory = false
                        deferredSawInProgressPush = false
                        deferredRedactedCompatWarningNeedsRefresh = false
                        deferredPushArrivalCount = 0
                    }
                    pendingForceRecheck = false
                    willRecheck to buffered
                }
                if (!needsRecheck) {
                    if (fetchHistory && needFreshHistory) {
                        val postHistory = runCatching { runtime.runNetworkCall(isOverride) { api.history() } }
                        runtime.handlePairingExpired(postHistory.exceptionOrNull(), hubGen, conn, isRouteCurrent)
                        currentCoroutineContext().ensureActive()
                        currentHistoryRes = postHistory
                        needFreshHistory = false
                        historyTrustworthy = postHistory.isSuccess
                        if (round < MAX_PUSH_RECONCILE_ROUNDS) continue
                    }
                    break
                }
                val recheck = runCatching {
                    runtime.runNetworkCall(isOverride) {
                        observeHttpStatusForCurrentHubGen(
                            hubGen = hubGen,
                            expectedSeq = seq,
                            status = api.status(),
                            causalSnapshot = recheckCausalSnapshot,
                            isRouteCurrent = isRouteCurrent,
                        )
                    }
                }
                runtime.handlePairingExpired(recheck.exceptionOrNull(), hubGen, conn, isRouteCurrent)
                currentCoroutineContext().ensureActive()
                if (recheck.isFailure) {
                    if (recheckCarriedRedactedCompat && recheck.exceptionOrNull() !is HubUpdatesUnsupported) {
                        synchronized(runtime.hubStorageLock) {
                            if (runtime.isCurrentHubGen(hubGen) && updatesSeq == seq) {
                                deferredRedactedCompatWarningNeedsRefresh = true
                            }
                        }
                    }
                    val failInvalidated = everInvalidatedHistory || sawBufferedInProgress
                    return ReconciledUpdateOutcome(
                        statusResult = recheck,
                        historyResult = currentHistoryRes,
                        historyInvalidated = failInvalidated,
                        historyTrustworthy = if (failInvalidated) false else historyTrustworthy,
                    )
                }
                val refreshed = recheck.getOrThrow()
                val behindWatermark = synchronized(runtime.hubStorageLock) {
                    if (!runtime.isCurrentHubGen(hubGen) || updatesSeq != seq) return null
                    if (!isRouteCurrent()) {
                        return ReconciledUpdateOutcome(
                            statusResult = Result.failure(HubFailure(HubError.NoNetwork)),
                            historyResult = currentHistoryRes,
                            historyInvalidated = true,
                            historyTrustworthy = false,
                        )
                    }
                    val behindRev = isBehindObservedRevisionLocked(refreshed)
                    val blockedRecheck = hasNewerUnfamiliarBlockForStatusLocked(refreshed, recheckCausalSnapshot)
                    val behind = behindRev || blockedRecheck
                    if (!behind) {
                        activeCausalSnapshot = recheckCausalSnapshot
                        latestConfirmedBlockSeq = recheckCausalSnapshot.unfamiliarBlockSeq
                        recordObservedUpgradeRevisionLocked(
                            status = refreshed,
                            authoritativeHttp = true,
                            causalSnapshot = recheckCausalSnapshot,
                        )
                    } else if (!behindRev) {
                        recordUnfamiliarSourceReplayBlockLocked(refreshed)
                        recordObservedUpgradeRevisionLocked(
                            status = refreshed,
                            authoritativeHttp = false,
                            causalSnapshot = HttpCausalSnapshot(),
                        )
                    }
                    behind
                }
                if (behindWatermark ||
                    SpatialServerSettingsModel.isOlderUpgradeRevision(highestObservedStatus, refreshed) ||
                    SpatialServerSettingsModel.isOlderUpgradeRevision(previousStatus, refreshed) ||
                    SpatialServerSettingsModel.isOlderUpgradeRevision(currentStatus, refreshed) ||
                    SpatialServerSettingsModel.isOlderUpgradeRevision(bufferedForRecheck, refreshed)
                ) {
                    if (recheckCarriedRedactedCompat) {
                        synchronized(runtime.hubStorageLock) {
                            if (runtime.isCurrentHubGen(hubGen) && updatesSeq == seq) {
                                deferredRedactedCompatWarningNeedsRefresh = true
                            }
                        }
                    }
                    if (round + 1 < MAX_PUSH_RECONCILE_ROUNDS) {
                        pendingForceRecheck = true
                        continue
                    }
                    val failInvalidated = everInvalidatedHistory || sawBufferedInProgress
                    return ReconciledUpdateOutcome(
                        statusResult = Result.failure(HubUpdateSyncStaleException()),
                        historyResult = currentHistoryRes,
                        historyInvalidated = failInvalidated,
                        historyTrustworthy = if (failInvalidated) false else historyTrustworthy,
                    )
                }
                highestObservedStatus = refreshed
                if ((!historyTrustworthy && shouldInvalidateHistoryOnPush(previousStatus, refreshed)) ||
                    shouldInvalidateHistoryOnPush(currentStatus, refreshed) ||
                    (bufferedForRecheck != null && shouldInvalidateHistoryOnPush(bufferedForRecheck, refreshed)) ||
                    (sawBufferedInProgress && !SpatialServerSettingsModel.isInProgress(refreshed))
                ) {
                    everInvalidatedHistory = true
                    needFreshHistory = true
                    historyTrustworthy = false
                }
                // Track the most recent matching authoritative confirmation token across rounds, clearing it
                // immediately if any round observes a candidate, eligibility, or compatibility-impact change.
                latestValidTokenStatus = when {
                    SpatialServerSettingsModel.canConfirmClientCompat(refreshed) -> refreshed
                    latestValidTokenStatus != null && matchesTokenCarrier(refreshed, latestValidTokenStatus) -> latestValidTokenStatus
                    else -> null
                }
                synchronized(runtime.hubStorageLock) {
                    if (runtime.isCurrentHubGen(hubGen) && updatesSeq == seq && isRouteCurrent()) {
                        activeReconcileBaselineStatus = refreshed
                        activeReconcileConfirmedBlockSeq = latestConfirmedBlockSeq
                        if (!refreshed.confirmClientCompat.isNullOrBlank()) {
                            recordTokenRequirementLocked(refreshed)
                        }
                    }
                }
                currentStatus = refreshed
            }
            val finalBehindWatermark = synchronized(runtime.hubStorageLock) {
                if (!runtime.isCurrentHubGen(hubGen) || updatesSeq != seq) return null
                if (!isRouteCurrent()) {
                    return ReconciledUpdateOutcome(
                        statusResult = Result.failure(HubFailure(HubError.NoNetwork)),
                        historyResult = currentHistoryRes,
                        historyInvalidated = true,
                        historyTrustworthy = false,
                    )
                }
                isBehindObservedRevisionLocked(currentStatus) ||
                    hasNewerUnfamiliarBlockForStatusLocked(currentStatus, activeCausalSnapshot)
            }
            if (finalBehindWatermark || SpatialServerSettingsModel.isOlderUpgradeRevision(highestObservedStatus, currentStatus)) {
                val failInvalidated = everInvalidatedHistory || sawBufferedInProgress
                return ReconciledUpdateOutcome(
                    statusResult = Result.failure(HubUpdateSyncStaleException()),
                    historyResult = currentHistoryRes,
                    historyInvalidated = failInvalidated,
                    historyTrustworthy = if (failInvalidated) false else historyTrustworthy,
                )
            }
            if (fetchHistory && needFreshHistory) {
                val postHistory = runCatching { runtime.runNetworkCall(isOverride) { api.history() } }
                runtime.handlePairingExpired(postHistory.exceptionOrNull(), hubGen, conn, isRouteCurrent)
                currentCoroutineContext().ensureActive()
                currentHistoryRes = postHistory
                historyTrustworthy = postHistory.isSuccess
            }
            val carryToken = latestValidTokenStatus
            if (carryToken != null &&
                currentStatus.confirmClientCompat.isNullOrBlank() &&
                matchesTokenCarrier(currentStatus, carryToken)
            ) {
                currentStatus = currentStatus.copy(
                    confirmClientCompat = carryToken.confirmClientCompat,
                    upgrade = SpatialServerSettingsModel.mergeRedactedUpgrade(currentStatus.upgrade, carryToken.upgrade),
                )
            }
            return ReconciledUpdateOutcome(
                statusResult = Result.success(currentStatus),
                historyResult = currentHistoryRes,
                historyInvalidated = everInvalidatedHistory,
                historyTrustworthy = historyTrustworthy,
                confirmedUnfamiliarBlockSeq = latestConfirmedBlockSeq,
            )
        } finally {
            synchronized(runtime.hubStorageLock) {
                if (updatesSeq == seq) {
                    activeReconcileBaselineStatus = null
                    activeReconcileConfirmedBlockSeq = 0L
                }
            }
        }
    }

    /** Caller MUST hold [runtime.hubStorageLock]. Checks & clears any residual un-reconciled push at commit time. */
    internal fun consumeResidualPushConflictLocked(
        committedStatus: HubUpdateStatus?,
        previousStatus: HubUpdateStatus?,
        authoritativeCommitSucceeded: Boolean = false,
        recordAutoWrite: Boolean = false,
        provisionalAutoWriteStatus: HubUpdateStatus? = null,
        confirmedUnfamiliarBlockSeq: Long = 0L,
    ): Pair<Boolean, Boolean> {
        val remaining = deferredHubUpdatePush
        val bufferedEpochs = deferredPushEpochs.toSet()
        val establishedEpoch = establishedUpgradeEpochLocked()
        val remainingUnfamiliar = (remaining != null && isUnfamiliarBroadcastEpochLocked(remaining)) ||
            if (establishedEpoch != null) {
                bufferedEpochs.any { ep ->
                    ep != establishedEpoch && (ep.isEmpty() || ep !in supersededUpgradeEpochs)
                }
            } else {
                hasUnresolvedControlledEpochLocked() && bufferedEpochs.isNotEmpty()
            }
        val remainingInvalidates = deferredHubUpdateInvalidatesHistory
        val remainingSawInProgress = deferredSawInProgressPush || (remaining != null && SpatialServerSettingsModel.isInProgress(remaining))
        val remainingRedactedCompat = deferredRedactedCompatWarningNeedsRefresh
        val remainingCount = deferredPushArrivalCount
        val hadHttpAutoDisagreement = observedHttpAutoDisagreementDuringOp
        resetPushBufferLocked()
        if (remainingUnfamiliar) {
            establishedEpoch?.let { sourceEpoch ->
                unfamiliarEpochBlockSeq += 1L
                pendingUnfamiliarSourceEpochs[sourceEpoch] = unfamiliarEpochBlockSeq
            }
        }
        val committedTokenKey = SpatialServerSettingsModel.tokenRequirementKey(committedStatus)
        val matchesProtectedCandidate = committedTokenKey != null && committedTokenKey in tokenRequiredCandidates
        val lostTokenOnActionableCandidate = matchesProtectedCandidate &&
            committedStatus != null &&
            committedStatus.confirmClientCompat.isNullOrBlank() &&
            SpatialServerSettingsModel.canStartUpdate(committedStatus)
        val committedEpoch = committedStatus?.upgrade?.epoch?.raw?.trim().orEmpty()
        val committedBehindWatermark = committedStatus != null && isBehindObservedRevisionLocked(committedStatus)
        val ambigSeq = pendingAmbiguousAutoWriteBlockSeq
        val committedBlockedByNewerUnfamiliar = committedStatus != null && (
            pendingUnfamiliarSourceEpochs.values.any { blockSeq -> blockSeq > confirmedUnfamiliarBlockSeq } ||
                (ambigSeq != null && ambigSeq > confirmedUnfamiliarBlockSeq) ||
                unconfirmedBroadcastEpochs.any { ep -> ep != committedEpoch && ep !in supersededUpgradeEpochs }
            )
        val statusConflict = remainingCount > 1 ||
            remainingUnfamiliar ||
            remainingRedactedCompat ||
            (remaining != null && remaining != committedStatus) ||
            lostTokenOnActionableCandidate ||
            committedBehindWatermark ||
            committedBlockedByNewerUnfamiliar
        if (authoritativeCommitSucceeded &&
            !statusConflict &&
            (committedStatus == null || !isBehindObservedRevisionLocked(committedStatus))
        ) {
            if (committedStatus != null) {
                pendingUnfamiliarSourceEpochs.entries.removeIf { it.value <= confirmedUnfamiliarBlockSeq }
                val resolvedAmbiguousAutoWrite = ambigSeq != null && ambigSeq <= confirmedUnfamiliarBlockSeq
                if (resolvedAmbiguousAutoWrite) {
                    pendingAmbiguousAutoWriteBlockSeq = null
                }
                if (recordAutoWrite || resolvedAmbiguousAutoWrite) {
                    recordCommittedAutoWriteLocked(writtenStatus = committedStatus)
                } else {
                    reconcileAutoWriteSnapshotWithHttpLocked(status = committedStatus)
                }
            } else {
                // Preserve pendingUnfamiliarSourceEpochs and lastCommittedAutoWrite across null-status
                // HubUpdatesUnsupported commits so a stale/overlapping 404 never unblocks replaying an older
                // source epoch or pre-write broadcast; also preserve any observed HTTP auto disagreement as
                // an explicit reconciliation barrier so replaying the old anchor cannot bypass HTTP recovery.
                val activeAutoWrite = lastCommittedAutoWrite
                val nullCommitAutoDisagreement = hadHttpAutoDisagreement ||
                    (activeAutoWrite != null && remaining != null && remaining.auto != activeAutoWrite.auto) ||
                    (provisionalAutoWriteStatus != null && remaining != null && remaining.auto != provisionalAutoWriteStatus.auto)
                if (nullCommitAutoDisagreement) {
                    unfamiliarEpochBlockSeq += 1L
                    pendingAmbiguousAutoWriteBlockSeq = unfamiliarEpochBlockSeq
                }
            }
        } else {
            if (provisionalAutoWriteStatus != null) {
                // Reconciliation failed, hit a residual conflict, or a dispatched PUT terminated with an
                // ambiguous network error: record the provisional auto-write guard so pre-write replays
                // require authoritative HTTP confirmation.
                recordCommittedAutoWriteLocked(writtenStatus = provisionalAutoWriteStatus)
            }
            val activeAutoWrite = lastCommittedAutoWrite
            val autoDisagreement = hadHttpAutoDisagreement ||
                (committedStatus != null && remaining != null && remaining.auto != committedStatus.auto) ||
                (activeAutoWrite != null && (
                    (committedStatus != null && committedStatus.auto != activeAutoWrite.auto) ||
                        (remaining != null && remaining.auto != activeAutoWrite.auto)
                    ))
            if (autoDisagreement) {
                // Keep a reconciliation-required barrier whenever a residual conflict or failed
                // action/reconciliation disagrees with the guarded auto preference so an older replay
                // matching the stale guard can never silently clear stale or flip the displayed toggle.
                unfamiliarEpochBlockSeq += 1L
                pendingAmbiguousAutoWriteBlockSeq = unfamiliarEpochBlockSeq
            }
        }
        recordTokenRequirementLocked(committedStatus)
        val historyConflict = remainingInvalidates ||
            remainingSawInProgress ||
            (remaining != null && (
                shouldInvalidateHistoryOnPush(previousStatus, remaining) ||
                    (committedStatus != null && shouldInvalidateHistoryOnPush(committedStatus, remaining))
                ))
        return statusConflict to historyConflict
    }

    private companion object {
        const val MAX_PUSH_RECONCILE_ROUNDS = 2
    }

    /** Refreshes server update history in the background after a terminal or version-changing live push. */
    internal fun refreshUpdateHistoryAfterPush(hubGen: Long, expectedHistorySeq: Long) {
        val activeScope: CoroutineScope
        val resolvedApi: ResolvedUpdatesApi?
        val isOverride: Boolean
        synchronized(runtime.hubStorageLock) {
            if (!runtime.isCurrentHubGen(hubGen) || updateHistorySeq != expectedHistorySeq) return
            val mode = runtime.state.value.workspaceMode
            if (mode !is WorkspaceMode.Live || runtime.isUnavailableMode(mode)) return
            isOverride = runtime.hubUpdatesOverride != null
            resolvedApi = runtime.buildUpdatesApiLocked(hubGen)
            if (resolvedApi == null) return
            updateHistoryJob?.cancel()
            updateHistoryJob = null
            activeScope = runtime.activeScopeLocked() ?: runtime.defaultScope
        }
        val (api, conn, isRouteCurrent) = resolvedApi ?: return
        val job = activeScope.launch {
            val historyRes = runCatching { runtime.runNetworkCall(isOverride) { api.history() } }
            val historyErr = historyRes.exceptionOrNull()
            runtime.handlePairingExpired(historyErr, hubGen, conn, isRouteCurrent)
            currentCoroutineContext().ensureActive()
            synchronized(runtime.hubStorageLock) {
                if (!runtime.isCurrentHubGen(hubGen) || updateHistorySeq != expectedHistorySeq || !isRouteCurrent() || runtime.isUnavailableMode(runtime.state.value.workspaceMode)) {
                    return@launch
                }
                updateHistoryJob = null
                if (historyRes.isSuccess) {
                    val history = historyRes.getOrThrow()
                    runtime.state.update { current ->
                        current.copy(
                            serverSettings = current.serverSettings.copy(
                                updateHistory = history,
                                updateHistoryStale = false,
                            ),
                        )
                    }
                }
            }
        }
        synchronized(runtime.hubStorageLock) {
            if (runtime.isCurrentHubGen(hubGen) && updateHistorySeq == expectedHistorySeq) {
                if (job.isActive) updateHistoryJob = job
            } else {
                job.cancel()
            }
        }
    }

    // ---- 1. Persona Server Updates ----

    fun refreshUpdates(expectedHubGen: Long? = null) {
        val hubGen: Long
        val seq: Long
        val activeScope: CoroutineScope
        val resolvedApi: ResolvedUpdatesApi?
        val isOverride: Boolean
        val previousStatus: HubUpdateStatus?
        val priorPendingCompat: HubUpdateStatus?
        val priorPendingCompatNow: Boolean
        val startedFromStale: Boolean
        val causalSnapshotAtStart: HttpCausalSnapshot
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.currentGenLocked() != expectedHubGen) return
            val current = runtime.state.value
            val mode = current.workspaceMode
            if (runtime.isUnavailableMode(mode)) return
            if (current.serverSettings.updatesLoading || current.serverSettings.updatesBusy) return
            previousStatus = current.serverSettings.updateStatus
            priorPendingCompat = current.serverSettings.pendingCompatConfirmStatus
            priorPendingCompatNow = current.serverSettings.pendingCompatNow
            startedFromStale = current.serverSettings.updatesStatusStale || current.serverSettings.updateHistoryStale
            hubGen = runtime.currentGenLocked()
            if (mode == WorkspaceMode.Demo) {
                updatesSeq += 1L
                updateHistorySeq += 1L
                resetPushBufferLocked()
                recordTokenRequirementLocked(priorPendingCompat)
                updatesJob?.cancel()
                updatesJob = null
                updateHistoryJob?.cancel()
                updateHistoryJob = null
                activeUpdatesOp = ActiveUpdatesOp.None
                runtime.state.update { ui ->
                    val existing = ui.serverSettings
                    val nextStatus = existing.updateStatus ?: SpatialServerSettingsModel.demoUpdateStatus()
                    val keptCompat = existing.pendingCompatConfirmStatus?.takeIf { matchesTokenCarrier(nextStatus, it) }
                    ui.copy(
                        serverSettings = existing.copy(
                            hubGeneration = hubGen,
                            updatesLoaded = true,
                            updatesLoading = false,
                            updatesBusy = false,
                            updatesSupported = true,
                            updateStatus = nextStatus,
                            updatesStatusStale = false,
                            updateHistory = existing.updateHistory.ifEmpty { SpatialServerSettingsModel.demoUpdateHistory() },
                            pendingCompatConfirmStatus = keptCompat,
                            pendingCompatNow = if (keptCompat != null) existing.pendingCompatNow else false,
                            updatesError = null,
                            updatesHardBlocked = nextStatus.isHardBlocked,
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
            updateHistorySeq += 1L
            seq = updatesSeq
            resetPushBufferLocked()
            recordTokenRequirementLocked(priorPendingCompat)
            updatesJob?.cancel()
            updatesJob = null
            updateHistoryJob?.cancel()
            updateHistoryJob = null
            activeUpdatesOp = ActiveUpdatesOp.Refresh
            val initialCausalSnapshot = snapshotHttpCausalStateLocked()
            activeScope = runtime.activeScopeLocked() ?: runtime.defaultScope
            runtime.state.update { ui ->
                ui.copy(
                    serverSettings = ui.serverSettings.copy(
                        hubGeneration = hubGen,
                        updatesLoading = true,
                        updatesBusy = false,
                        pendingCompatConfirmStatus = null,
                        pendingCompatNow = false,
                        updatesError = null,
                    ),
                )
            }
            causalSnapshotAtStart = initialCausalSnapshot
        }
        val (api, conn, isRouteCurrent) = resolvedApi ?: return
        val job = activeScope.launch {
            val (statusRes, historyRes) = if (startedFromStale) {
                // When recovering from stale status or stale history, fetch status FIRST and let
                // reconciliation fetch history sequentially afterward so pre-transition parallel
                // history can never overtake a recovery/cancellation transition.
                val sRes = runCatching {
                    runtime.runNetworkCall(isOverride) {
                        observeHttpStatusForCurrentHubGen(
                            hubGen = hubGen,
                            expectedSeq = seq,
                            status = api.status(),
                            causalSnapshot = causalSnapshotAtStart,
                            isRouteCurrent = isRouteCurrent,
                        )
                    }
                }
                sRes to Result.failure<List<HubUpdateRecord>>(IllegalStateException("deferred_post_stale_history"))
            } else {
                runtime.runNetworkCall(isOverride) {
                    coroutineScope {
                        val statusDeferred = async {
                            runCatching {
                                observeHttpStatusForCurrentHubGen(
                                    hubGen = hubGen,
                                    expectedSeq = seq,
                                    status = api.status(),
                                    causalSnapshot = causalSnapshotAtStart,
                                    isRouteCurrent = isRouteCurrent,
                                )
                            }
                        }
                        val historyDeferred = async { runCatching { api.history() } }
                        val sRes = runCatching { statusDeferred.await() }.getOrElse { Result.failure(it) }
                        val hRes = runCatching { historyDeferred.await() }.getOrElse { Result.failure(it) }
                        sRes to hRes
                    }
                }
            }
            val statusErr = statusRes.exceptionOrNull()
            val historyErr = if (startedFromStale) null else historyRes.exceptionOrNull()
            runtime.handlePairingExpired(statusErr, hubGen, conn, isRouteCurrent)
            runtime.handlePairingExpired(historyErr, hubGen, conn, isRouteCurrent)
            currentCoroutineContext().ensureActive()
            var finalStatusRes = statusRes
            var finalHistoryRes = historyRes
            var historyTrustworthy = !startedFromStale && historyRes.isSuccess
            var confirmedBlockSeq = 0L
            if (statusRes.isSuccess) {
                val reconciled = reconcileStatusAgainstBufferedPushes(
                    hubGen = hubGen,
                    seq = seq,
                    api = api,
                    conn = conn,
                    isOverride = isOverride,
                    previousStatus = previousStatus,
                    initialStatus = statusRes.getOrThrow(),
                    initialHistoryRes = if (startedFromStale) null else historyRes,
                    fetchHistory = true,
                    forceFreshHistory = startedFromStale,
                    preservedTokenStatus = priorPendingCompat,
                    initialCausalSnapshot = causalSnapshotAtStart,
                    isRouteCurrent = isRouteCurrent,
                ) ?: return@launch
                finalStatusRes = reconciled.statusResult
                finalHistoryRes = reconciled.historyResult ?: historyRes
                historyTrustworthy = reconciled.historyTrustworthy
                confirmedBlockSeq = reconciled.confirmedUnfamiliarBlockSeq
            }
            val finalStatusErr = finalStatusRes.exceptionOrNull()
            runtime.beforeRefreshCommitLockHookForTest?.invoke()
            var triggerDeferredCompatRefresh = false
            synchronized(runtime.hubStorageLock) {
                if (!runtime.isCurrentHubGen(hubGen) || updatesSeq != seq || runtime.isUnavailableMode(runtime.state.value.workspaceMode)) return@launch
                updatesJob = null
                activeUpdatesOp = ActiveUpdatesOp.None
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
                                updatesError = "hub_err_transport",
                            ),
                        )
                    }
                    return@launch
                }
                val hadDeferredRedactedCompat = deferredRedactedCompatWarningNeedsRefresh
                val (residualStatusConflict, residualHistoryConflict) = consumeResidualPushConflictLocked(
                    committedStatus = finalStatusRes.getOrNull(),
                    previousStatus = previousStatus,
                    authoritativeCommitSucceeded = finalStatusRes.isSuccess || finalStatusErr is HubUpdatesUnsupported,
                    confirmedUnfamiliarBlockSeq = confirmedBlockSeq,
                )
                triggerDeferredCompatRefresh = hadDeferredRedactedCompat &&
                    finalStatusErr !is HubUpdatesUnsupported &&
                    (finalStatusRes.isFailure || residualStatusConflict)
                val finalHistoryTrustworthy = historyTrustworthy && !residualHistoryConflict
                runtime.state.update { current ->
                    val ss = current.serverSettings
                    val next = when {
                        finalStatusRes.isSuccess -> {
                            val status = finalStatusRes.getOrThrow()
                            val history = if (finalHistoryTrustworthy && finalHistoryRes.isSuccess) {
                                finalHistoryRes.getOrThrow()
                            } else {
                                ss.updateHistory
                            }
                            val lateCompat = if (residualStatusConflict) null else pendingCompatFromStatusLocked(status)
                            val preservedCompatNow = lateCompat != null &&
                                priorPendingCompat != null &&
                                SpatialServerSettingsModel.candidateFingerprint(lateCompat)?.withoutToken() == SpatialServerSettingsModel.candidateFingerprint(priorPendingCompat)?.withoutToken() &&
                                lateCompat.upgrade == priorPendingCompat.upgrade &&
                                priorPendingCompatNow
                            ss.copy(
                                updatesLoaded = true,
                                updatesLoading = false,
                                updatesBusy = false,
                                updatesChecking = false,
                                updatesSupported = true,
                                updateStatus = status,
                                updatesStatusStale = SpatialServerSettingsModel.isFailedStatus(status) || residualStatusConflict,
                                updateHistory = history,
                                updateHistoryStale = !finalHistoryTrustworthy,
                                pendingCompatConfirmStatus = lateCompat,
                                pendingCompatNow = preservedCompatNow,
                                updatesError = if (residualStatusConflict) "server_update_sync_stale" else null,
                                updatesHardBlocked = status.isHardBlocked,
                            )
                        }
                        finalStatusErr is HubUpdatesUnsupported -> ss.copy(
                            updatesLoaded = true,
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
                        else -> {
                            val history = if (finalHistoryTrustworthy && finalHistoryRes.isSuccess) {
                                finalHistoryRes.getOrThrow()
                            } else {
                                ss.updateHistory
                            }
                            ss.copy(
                                updatesLoaded = true,
                                updatesLoading = false,
                                updatesBusy = false,
                                updatesChecking = false,
                                updatesStatusStale = true,
                                updateHistory = history,
                                updateHistoryStale = !finalHistoryTrustworthy,
                                updatesError = runtime.formatSettingsError(finalStatusErr!!, current.selectedLanguageTag),
                            )
                        }
                    }
                    current.copy(serverSettings = next)
                }
            }
            if (triggerDeferredCompatRefresh) {
                refreshUpdates(expectedHubGen = hubGen)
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

    fun checkForUpdates(expectedHubGen: Long? = null) {
        val hubGen: Long
        val seq: Long
        val activeScope: CoroutineScope
        val resolvedApi: ResolvedUpdatesApi?
        val isOverride: Boolean
        val previousStatus: HubUpdateStatus?
        val startedFromStale: Boolean
        val causalSnapshotAtStart: HttpCausalSnapshot
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.currentGenLocked() != expectedHubGen) return
            val current = runtime.state.value
            val mode = current.workspaceMode
            if (runtime.isUnavailableMode(mode)) return
            if (current.serverSettings.updatesLoading || current.serverSettings.updatesBusy) return
            previousStatus = current.serverSettings.updateStatus
            startedFromStale = current.serverSettings.updatesStatusStale || current.serverSettings.updateHistoryStale
            val priorPendingCompat = current.serverSettings.pendingCompatConfirmStatus
            hubGen = runtime.currentGenLocked()
            if (mode == WorkspaceMode.Demo) {
                updatesSeq += 1L
                updateHistorySeq += 1L
                resetPushBufferLocked()
                recordTokenRequirementLocked(priorPendingCompat)
                updatesJob?.cancel()
                updatesJob = null
                updateHistoryJob?.cancel()
                updateHistoryJob = null
                activeUpdatesOp = ActiveUpdatesOp.None
                runtime.state.update { ui ->
                    val base = ui.serverSettings.updateStatus ?: SpatialServerSettingsModel.demoUpdateStatus()
                    ui.copy(
                        serverSettings = ui.serverSettings.copy(
                            hubGeneration = hubGen,
                            updatesLoaded = true,
                            updatesLoading = false,
                            updatesBusy = false,
                            updatesSupported = true,
                            updateStatus = base,
                            updatesStatusStale = false,
                            updateHistoryStale = false,
                            pendingCompatConfirmStatus = null,
                            pendingCompatNow = false,
                            updatesError = null,
                            updatesHardBlocked = base.isHardBlocked,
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
            updateHistorySeq += 1L
            seq = updatesSeq
            resetPushBufferLocked()
            recordTokenRequirementLocked(priorPendingCompat)
            updatesJob?.cancel()
            updatesJob = null
            updateHistoryJob?.cancel()
            updateHistoryJob = null
            activeUpdatesOp = ActiveUpdatesOp.Check
            causalSnapshotAtStart = snapshotHttpCausalStateLocked()
            activeScope = runtime.activeScopeLocked() ?: runtime.defaultScope
            runtime.state.update { ui ->
                ui.copy(
                    serverSettings = ui.serverSettings.copy(
                        hubGeneration = hubGen,
                        updatesLoading = false,
                        updatesBusy = true,
                        updatesChecking = true,
                        pendingCompatConfirmStatus = null,
                        pendingCompatNow = false,
                        updatesError = null,
                    ),
                )
            }
        }
        val (api, conn, isRouteCurrent) = resolvedApi ?: return
        val job = activeScope.launch {
            val (checkRes, historyRes) = if (startedFromStale) {
                val cRes = runCatching {
                    runtime.runNetworkCall(isOverride) {
                        observeHttpStatusForCurrentHubGen(
                            hubGen = hubGen,
                            expectedSeq = seq,
                            status = api.check(preview = true),
                            causalSnapshot = causalSnapshotAtStart,
                            isAsyncCheckResponse = true,
                            isRouteCurrent = isRouteCurrent,
                        )
                    }
                }
                cRes to Result.failure<List<HubUpdateRecord>>(IllegalStateException("deferred_post_stale_history"))
            } else {
                runtime.runNetworkCall(isOverride) {
                    coroutineScope {
                        val checkDeferred = async {
                            runCatching {
                                observeHttpStatusForCurrentHubGen(
                                    hubGen = hubGen,
                                    expectedSeq = seq,
                                    status = api.check(preview = true),
                                    causalSnapshot = causalSnapshotAtStart,
                                    isAsyncCheckResponse = true,
                                    isRouteCurrent = isRouteCurrent,
                                )
                            }
                        }
                        val historyDeferred = async { runCatching { api.history() } }
                        val cRes = runCatching { checkDeferred.await() }.getOrElse { Result.failure(it) }
                        val hRes = runCatching { historyDeferred.await() }.getOrElse { Result.failure(it) }
                        cRes to hRes
                    }
                }
            }
            val err = checkRes.exceptionOrNull()
            val historyErr = if (startedFromStale) null else historyRes.exceptionOrNull()
            runtime.handlePairingExpired(err, hubGen, conn, isRouteCurrent)
            runtime.handlePairingExpired(historyErr, hubGen, conn, isRouteCurrent)
            currentCoroutineContext().ensureActive()
            var finalCheckRes = checkRes
            var finalHistoryRes = historyRes
            var historyTrustworthy = !startedFromStale && historyRes.isSuccess
            var confirmedBlockSeq = 0L
            if (checkRes.isSuccess) {
                val checkedStatus = checkRes.getOrThrow()
                // An async check can return a recently cached server snapshot whose `auto` field predates
                // a newer successful or ambiguous PUT on this headset. Require a fresh live GET /api/v1/hub/update
                // whenever an ambiguity barrier is active or the async check's `auto` contradicts our anchor.
                val checkRequiresLiveAutoRecheck = synchronized(runtime.hubStorageLock) {
                    if (!runtime.isCurrentHubGen(hubGen) || updatesSeq != seq || runtime.isUnavailableMode(runtime.state.value.workspaceMode)) return@launch
                    val activeAutoWrite = lastCommittedAutoWrite
                    pendingAmbiguousAutoWriteBlockSeq != null ||
                        (activeAutoWrite != null && checkedStatus.auto != activeAutoWrite.auto)
                }
                val reconciled = reconcileStatusAgainstBufferedPushes(
                    hubGen = hubGen,
                    seq = seq,
                    api = api,
                    conn = conn,
                    isOverride = isOverride,
                    previousStatus = previousStatus,
                    initialStatus = checkedStatus,
                    initialHistoryRes = if (startedFromStale) null else historyRes,
                    fetchHistory = true,
                    forceInitialRecheck = checkRequiresLiveAutoRecheck,
                    forceFreshHistory = startedFromStale,
                    initialCausalSnapshot = causalSnapshotAtStart,
                    isRouteCurrent = isRouteCurrent,
                ) ?: return@launch
                finalCheckRes = reconciled.statusResult
                finalHistoryRes = reconciled.historyResult ?: historyRes
                historyTrustworthy = reconciled.historyTrustworthy
                confirmedBlockSeq = reconciled.confirmedUnfamiliarBlockSeq
            }
            val finalErr = finalCheckRes.exceptionOrNull()
            var triggerDeferredCompatRefresh = false
            synchronized(runtime.hubStorageLock) {
                if (!runtime.isCurrentHubGen(hubGen) || updatesSeq != seq || runtime.isUnavailableMode(runtime.state.value.workspaceMode)) return@launch
                updatesJob = null
                activeUpdatesOp = ActiveUpdatesOp.None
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
                                updatesError = "hub_err_transport",
                            ),
                        )
                    }
                    return@launch
                }
                val hadDeferredRedactedCompat = deferredRedactedCompatWarningNeedsRefresh
                val (residualStatusConflict, residualHistoryConflict) = consumeResidualPushConflictLocked(
                    committedStatus = finalCheckRes.getOrNull(),
                    previousStatus = previousStatus,
                    authoritativeCommitSucceeded = finalCheckRes.isSuccess || finalErr is HubUpdatesUnsupported,
                    confirmedUnfamiliarBlockSeq = confirmedBlockSeq,
                )
                triggerDeferredCompatRefresh = hadDeferredRedactedCompat &&
                    finalErr !is HubUpdatesUnsupported &&
                    (finalCheckRes.isFailure || residualStatusConflict)
                val finalHistoryTrustworthy = historyTrustworthy && !residualHistoryConflict
                runtime.state.update { current ->
                    val ss = current.serverSettings
                    val next = when {
                        finalCheckRes.isSuccess -> {
                            val status = finalCheckRes.getOrThrow()
                            val history = if (finalHistoryTrustworthy && finalHistoryRes.isSuccess) {
                                finalHistoryRes.getOrThrow()
                            } else {
                                ss.updateHistory
                            }
                            val lateCompat = if (residualStatusConflict) null else pendingCompatFromStatusLocked(status)
                            ss.copy(
                                updatesLoaded = true,
                                updatesLoading = false,
                                updatesBusy = false,
                                updatesChecking = false,
                                updatesSupported = true,
                                updateStatus = status,
                                updatesStatusStale = SpatialServerSettingsModel.isFailedStatus(status) || residualStatusConflict,
                                updateHistory = history,
                                updateHistoryStale = !finalHistoryTrustworthy,
                                pendingCompatConfirmStatus = lateCompat,
                                pendingCompatNow = false,
                                updatesError = if (residualStatusConflict) "server_update_sync_stale" else null,
                                updatesHardBlocked = status.isHardBlocked,
                            )
                        }
                        finalErr is HubUpdatesUnsupported -> ss.copy(
                            updatesLoaded = true,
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
                        else -> {
                            val history = if (finalHistoryTrustworthy && finalHistoryRes.isSuccess) {
                                finalHistoryRes.getOrThrow()
                            } else {
                                ss.updateHistory
                            }
                            ss.copy(
                                updatesLoading = false,
                                updatesBusy = false,
                                updatesChecking = false,
                                updatesStatusStale = true,
                                updateHistory = history,
                                updateHistoryStale = !finalHistoryTrustworthy,
                                updatesError = runtime.formatSettingsError(finalErr!!, current.selectedLanguageTag),
                            )
                        }
                    }
                    current.copy(serverSettings = next)
                }
            }
            if (triggerDeferredCompatRefresh) {
                refreshUpdates(expectedHubGen = hubGen)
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

    /**
     * Stops client-side polling of an active asynchronous update check when leaving the Server Updates page
     * (`docs/operations/hub-update.md#L1629`). The Hub continues the check within its own deadline; reopening
     * the page reconciles fresh status via authoritative HTTP.
     */
    fun stopActiveUpdateCheck(expectedHubGen: Long? = null) {
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.currentGenLocked() != expectedHubGen) return
            val ss = runtime.state.value.serverSettings
            if (!ss.updatesChecking) return
            updatesSeq += 1L
            updatesJob?.cancel()
            updatesJob = null
            activeUpdatesOp = ActiveUpdatesOp.None
            consumeResidualPushConflictLocked(
                committedStatus = null,
                previousStatus = ss.updateStatus,
            )
            runtime.state.update { current ->
                current.copy(
                    serverSettings = current.serverSettings.copy(
                        updatesBusy = false,
                        updatesChecking = false,
                        updatesStatusStale = true,
                        updateHistoryStale = true,
                    ),
                )
            }
        }
    }
}
