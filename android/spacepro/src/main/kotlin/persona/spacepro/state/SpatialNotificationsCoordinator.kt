package persona.spacepro.state

import java.util.TimeZone
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.async
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import persona.core.contracts.api.DeviceCredentialsUnavailable
import persona.core.contracts.api.DeviceNotificationPreferences
import persona.core.contracts.api.DoneNotification
import persona.core.contracts.api.QuietHours
import persona.core.hub.HubError
import persona.core.hub.HubFailure

internal data class NotificationRouteChangeImpact(
    val affectedDevicePrefs: Boolean,
    val affectedLowDistraction: Boolean,
    val affectedQuietSave: Boolean,
)

/**
 * Generation- and route-fenced coordinator for Persona Server notification preferences,
 * low-distraction mode, and quiet-hours draft/save reconciliation.
 */
internal class SpatialNotificationsCoordinator(
    private val runtime: SpatialServerSettingsRuntime,
) {
    private enum class ActiveNotifOp { None, Refresh, LowDistractionWrite, DevicePrefsWrite, QuietHoursWrite }

    private var notificationsSeq: Long = 0L
    private var notificationsJob: Job? = null
    private var activeNotifOp: ActiveNotifOp = ActiveNotifOp.None
    private var quietHoursDraftRevision: Long = 0L
    private var failedQuietHoursDraftRevision: Long? = null
    /** Sticky draft revision protected across refreshes/pref writes after an ambiguous quiet-hours save. */
    private var protectedDraftRevisionAfterAmbiguousSave: Long? = null
    /** Active in-flight quiet-hours write target (`enabled, start, end`), recorded as ambiguous if interrupted by a route change. */
    private var inFlightQuietHoursTarget: Triple<Boolean, String, String>? = null
    /**
     * Targets (`enabled, start, end`) of unresolved ambiguous/timed-out quiet-hours writes within this hub
     * generation. Survives intermediate refreshes so a delayed server application landing later can NEVER
     * erase a newer unsaved draft edited after the refresh. Guarded by `runtime.hubStorageLock`.
     */
    private val pendingAmbiguousQuietTargets = HashSet<Triple<Boolean, String, String>>()

    /** Caller MUST hold `runtime.hubStorageLock`. Advances notification fence before any cross-subsystem job cancellation. */
    fun advanceFencesLocked() {
        notificationsSeq += 1L
    }

    /** Caller MUST hold `runtime.hubStorageLock`. Cancels the in-flight notification job (fence must already be advanced). */
    fun cancelJobLocked() {
        notificationsJob?.cancel()
        notificationsJob = null
    }

    /** Caller MUST hold `runtime.hubStorageLock`. Resets in-memory notification draft/op state after cancellation. */
    fun resetStateAfterCancelLocked() {
        activeNotifOp = ActiveNotifOp.None
        quietHoursDraftRevision = 0L
        failedQuietHoursDraftRevision = null
        protectedDraftRevisionAfterAmbiguousSave = null
        inFlightQuietHoursTarget = null
        pendingAmbiguousQuietTargets.clear()
    }

    /** Caller MUST hold `runtime.hubStorageLock`. */
    fun clearLocked() {
        advanceFencesLocked()
        cancelJobLocked()
        resetStateAfterCancelLocked()
    }

    /** Caller MUST hold `runtime.hubStorageLock`. Finalizes route-change state after fences are already advanced. */
    fun applyRouteChangeAfterFencesLocked(hubGen: Long): NotificationRouteChangeImpact {
        cancelJobLocked()
        val interruptedNotifOp = activeNotifOp
        activeNotifOp = ActiveNotifOp.None
        val affectedQuietSave = interruptedNotifOp == ActiveNotifOp.QuietHoursWrite
        if (affectedQuietSave && runtime.state.value.serverSettings.hubGeneration == hubGen) {
            failedQuietHoursDraftRevision = quietHoursDraftRevision
            inFlightQuietHoursTarget?.let(pendingAmbiguousQuietTargets::add)
        }
        inFlightQuietHoursTarget = null
        val affectedDevicePrefs = interruptedNotifOp == ActiveNotifOp.Refresh ||
            interruptedNotifOp == ActiveNotifOp.DevicePrefsWrite ||
            interruptedNotifOp == ActiveNotifOp.QuietHoursWrite
        val affectedLowDistraction = interruptedNotifOp == ActiveNotifOp.Refresh ||
            interruptedNotifOp == ActiveNotifOp.LowDistractionWrite
        return NotificationRouteChangeImpact(
            affectedDevicePrefs = affectedDevicePrefs,
            affectedLowDistraction = affectedLowDistraction,
            affectedQuietSave = affectedQuietSave,
        )
    }

    /** Caller MUST hold `runtime.hubStorageLock`. */
    fun onHubRouteChangedLocked(hubGen: Long): NotificationRouteChangeImpact {
        advanceFencesLocked()
        return applyRouteChangeAfterFencesLocked(hubGen)
    }

    fun updateQuietHoursDraft(
        draft: QuietHoursDraft?,
        expectedHubGen: Long? = null,
    ) {
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.currentGenLocked() != expectedHubGen) return
            val mode = runtime.state.value.workspaceMode
            if (runtime.isUnavailableMode(mode)) return
            quietHoursDraftRevision += 1L
            if (draft == null) {
                protectedDraftRevisionAfterAmbiguousSave = null
            } else if (runtime.state.value.serverSettings.quietHoursSaveFailed ||
                failedQuietHoursDraftRevision != null ||
                protectedDraftRevisionAfterAmbiguousSave != null
            ) {
                protectedDraftRevisionAfterAmbiguousSave = quietHoursDraftRevision
            }
            runtime.state.update { current ->
                current.copy(
                    serverSettings = current.serverSettings.copy(
                        quietHoursDraft = draft,
                    ),
                )
            }
        }
    }

    fun refreshNotifications(expectedHubGen: Long? = null) {
        val hubGen: Long
        val seq: Long
        val activeScope: CoroutineScope
        val resolved: ResolvedDeviceApi?
        val isOverride: Boolean
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.currentGenLocked() != expectedHubGen) return
            val current = runtime.state.value
            val mode = current.workspaceMode
            if (runtime.isUnavailableMode(mode)) return
            if (current.serverSettings.notificationsBusy) return
            hubGen = runtime.currentGenLocked()
            notificationsSeq += 1L
            seq = notificationsSeq
            notificationsJob?.cancel()
            notificationsJob = null
            activeNotifOp = ActiveNotifOp.None
            if (mode == WorkspaceMode.Demo) {
                runtime.state.update { current ->
                    val existing = current.serverSettings
                    val nextPrefs = existing.devicePrefs ?: SpatialServerSettingsModel.demoNotificationPrefs()
                    val resetDemoQuietDrafts = existing.quietHoursSaveFailed ||
                        existing.devicePrefs == null
                    current.copy(
                        serverSettings = existing.copy(
                            hubGeneration = hubGen,
                            notificationsLoaded = true,
                            notificationsLoading = false,
                            notificationsBusy = false,
                            notificationsRefreshVersion = if (resetDemoQuietDrafts) {
                                existing.notificationsRefreshVersion + 1L
                            } else {
                                existing.notificationsRefreshVersion
                            },
                            devicePrefsAvailable = true,
                            devicePrefs = nextPrefs,
                            devicePrefsFetchFailed = false,
                            devicePrefsFetchError = null,
                            devicePrefsError = null,
                            quietHoursSaveFailed = false,
                            quietHoursError = null,
                            quietHoursDraft = if (resetDemoQuietDrafts) null else existing.quietHoursDraft,
                            lowDistractionSupported = true,
                            lowDistractionFetchFailed = false,
                            lowDistractionFetchError = null,
                            lowDistractionError = null,
                        ),
                    )
                }
                return
            }
            isOverride = runtime.deviceSettingsOverride != null
            resolved = runtime.buildDeviceApiLocked(hubGen)
            if (resolved == null) {
                runtime.state.update { current ->
                    current.copy(
                        serverSettings = current.serverSettings.copy(
                            hubGeneration = hubGen,
                            notificationsLoading = false,
                            devicePrefsFetchFailed = true,
                            lowDistractionFetchFailed = true,
                            devicePrefsFetchError = "hub_err_unreachable",
                        ),
                    )
                }
                return
            }
            activeScope = runtime.activeScopeLocked() ?: runtime.defaultScope
            activeNotifOp = ActiveNotifOp.Refresh
            runtime.state.update { current ->
                val ss = current.serverSettings
                val supersededWrite = ss.notificationsBusy
                current.copy(
                    serverSettings = ss.copy(
                        hubGeneration = hubGen,
                        notificationsLoading = true,
                        notificationsBusy = false,
                        devicePrefsFetchFailed = if (supersededWrite) true else ss.devicePrefsFetchFailed,
                        lowDistractionFetchFailed = if (supersededWrite) true else ss.lowDistractionFetchFailed,
                        devicePrefsFetchError = null,
                        lowDistractionFetchError = null,
                    ),
                )
            }
        }
        val apiBundle = resolved ?: return
        val job = activeScope.launch {
            val (prefsResult, lowDistResult) = runtime.runNetworkCall(isOverride) {
                coroutineScope {
                    val prefsDeferred = async {
                        if (!apiBundle.hasDeviceId) {
                            Result.success<DeviceNotificationPreferences?>(null)
                        } else {
                            runCatching { apiBundle.api.preferences() }
                        }
                    }
                    val lowDistDeferred = async { runCatching { apiBundle.api.lowDistraction() } }
                    val pRes = runCatching { prefsDeferred.await() }.getOrElse { Result.failure(it) }
                    val lRes = runCatching { lowDistDeferred.await() }.getOrElse { Result.failure(it) }
                    pRes to lRes
                }
            }
            val prefsErr = prefsResult.exceptionOrNull()
            val lowErr = lowDistResult.exceptionOrNull()
            runtime.handlePairingExpired(prefsErr, hubGen, apiBundle.connection, apiBundle.isRouteCurrent)
            runtime.handlePairingExpired(lowErr, hubGen, apiBundle.connection, apiBundle.isRouteCurrent)
            currentCoroutineContext().ensureActive()
            synchronized(runtime.hubStorageLock) {
                if (!runtime.isCurrentHubGen(hubGen) || notificationsSeq != seq || runtime.isUnavailableMode(runtime.state.value.workspaceMode)) return@launch
                notificationsJob = null
                activeNotifOp = ActiveNotifOp.None
                if (!apiBundle.isRouteCurrent()) {
                    runtime.state.update { current ->
                        current.copy(
                            serverSettings = current.serverSettings.copy(
                                notificationsLoading = false,
                                notificationsBusy = false,
                                devicePrefsFetchFailed = true,
                                lowDistractionFetchFailed = true,
                            ),
                        )
                    }
                    return@launch
                }
                val capturedFailedDraftRev = failedQuietHoursDraftRevision
                val capturedCurrentDraftRev = quietHoursDraftRevision
                val capturedProtectedDraftRev = protectedDraftRevisionAfterAmbiguousSave
                var clearProtectedDraft = false
                val landedAmbiguousTarget = prefsResult.getOrNull()?.quiet?.let { q ->
                    Triple(q.enabled, q.start, q.end).takeIf { it in pendingAmbiguousQuietTargets }
                }
                runtime.state.update { current ->
                    val ss = current.serverSettings
                    val prefs = prefsResult.getOrNull()
                    val lowDist = lowDistResult.getOrNull()
                    val prefsAvailable = apiBundle.hasDeviceId
                    // Preserve newer unsaved drafts edited after an earlier failed/ambiguous quiet-hours save across
                    // any number of refreshes even if that timed-out save lands late on the server (whether edited
                    // before or after an intermediate refresh).
                    val failedDraftStillActive = ss.quietHoursSaveFailed &&
                        (capturedFailedDraftRev == null || capturedFailedDraftRev == capturedCurrentDraftRev)
                    val hasProtectedNewerDraft = ss.quietHoursDraft != null && (
                        landedAmbiguousTarget != null ||
                            (capturedProtectedDraftRev != null && capturedProtectedDraftRev == capturedCurrentDraftRev) ||
                            (ss.quietHoursSaveFailed &&
                                capturedFailedDraftRev != null &&
                                capturedCurrentDraftRev != capturedFailedDraftRev)
                        )
                    val authQuiet = prefs?.quiet
                    val draftMatchesAuthoritative = ss.quietHoursDraft != null &&
                        authQuiet != null &&
                        ss.quietHoursDraft.enabled == authQuiet.enabled &&
                        ss.quietHoursDraft.start == authQuiet.start &&
                        ss.quietHoursDraft.end == authQuiet.end &&
                        ss.quietHoursDraft.validationError == null
                    val resetQuietDrafts = prefsResult.isSuccess && (
                        failedDraftStillActive ||
                            draftMatchesAuthoritative ||
                            (!hasProtectedNewerDraft && prefs?.quiet != ss.devicePrefs?.quiet)
                        )
                    if (resetQuietDrafts) {
                        clearProtectedDraft = true
                    }
                    current.copy(
                        serverSettings = ss.copy(
                            notificationsLoaded = true,
                            notificationsLoading = false,
                            notificationsBusy = false,
                            notificationsRefreshVersion = if (resetQuietDrafts) {
                                ss.notificationsRefreshVersion + 1L
                            } else {
                                ss.notificationsRefreshVersion
                            },
                            devicePrefsAvailable = prefsAvailable,
                            devicePrefs = if (prefsResult.isSuccess) prefs else ss.devicePrefs,
                            devicePrefsFetchFailed = apiBundle.hasDeviceId && prefsResult.isFailure,
                            devicePrefsFetchError = if (prefsResult.isSuccess) {
                                null
                            } else {
                                prefsErr?.let { runtime.formatSettingsError(it, current.selectedLanguageTag) }
                            },
                            devicePrefsError = if (prefsResult.isSuccess) null else ss.devicePrefsError,
                            quietHoursSaveFailed = if (prefsResult.isSuccess) false else ss.quietHoursSaveFailed,
                            quietHoursError = if (prefsResult.isSuccess) null else ss.quietHoursError,
                            quietHoursDraft = if (resetQuietDrafts) null else ss.quietHoursDraft,
                            lowDistractionSupported = if (lowDistResult.isSuccess) lowDist != null else ss.lowDistractionSupported,
                            lowDistractionEnabled = if (lowDistResult.isSuccess) (lowDist ?: false) else ss.lowDistractionEnabled,
                            lowDistractionFetchFailed = lowDistResult.isFailure,
                            lowDistractionFetchError = if (lowDistResult.isSuccess) {
                                null
                            } else {
                                lowErr?.let { runtime.formatSettingsError(it, current.selectedLanguageTag) }
                            },
                            lowDistractionError = if (lowDistResult.isSuccess) null else ss.lowDistractionError,
                        ),
                    )
                }
                if (prefsResult.isSuccess) {
                    failedQuietHoursDraftRevision = null
                    if (clearProtectedDraft) {
                        protectedDraftRevisionAfterAmbiguousSave = null
                    }
                }
            }
        }
        synchronized(runtime.hubStorageLock) {
            if (runtime.isCurrentHubGen(hubGen) && notificationsSeq == seq) {
                if (job.isActive) notificationsJob = job
            } else {
                job.cancel()
            }
        }
    }

    fun setLowDistraction(
        enabled: Boolean,
        expectedHubGen: Long? = null,
    ) {
        val hubGen: Long
        val seq: Long
        val activeScope: CoroutineScope
        val resolved: ResolvedDeviceApi?
        val isOverride: Boolean
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.currentGenLocked() != expectedHubGen) return
            val current = runtime.state.value
            val mode = current.workspaceMode
            if (runtime.isUnavailableMode(mode)) return
            if (!current.serverSettings.lowDistractionSupported) return
            if (current.serverSettings.notificationsBusy || current.serverSettings.notificationsLoading) return
            hubGen = runtime.currentGenLocked()
            notificationsSeq += 1L
            seq = notificationsSeq
            notificationsJob?.cancel()
            notificationsJob = null
            if (mode == WorkspaceMode.Demo) {
                runtime.state.update { ui ->
                    ui.copy(
                        serverSettings = ui.serverSettings.copy(
                            lowDistractionEnabled = enabled,
                            lowDistractionError = null,
                        ),
                    )
                }
                return
            }
            isOverride = runtime.deviceSettingsOverride != null
            resolved = runtime.buildDeviceApiLocked(hubGen)
            if (resolved == null) {
                runtime.state.update { ui ->
                    ui.copy(
                        serverSettings = ui.serverSettings.copy(
                            lowDistractionError = "hub_err_unreachable",
                        ),
                    )
                }
                return
            }
            activeScope = runtime.activeScopeLocked() ?: runtime.defaultScope
            activeNotifOp = ActiveNotifOp.LowDistractionWrite
            runtime.state.update { ui ->
                ui.copy(
                    serverSettings = ui.serverSettings.copy(
                        notificationsLoading = false,
                        notificationsBusy = true,
                        lowDistractionError = null,
                    ),
                )
            }
        }
        val apiBundle = resolved ?: return
        val job = activeScope.launch {
            val outcome = runCatching { runtime.runNetworkCall(isOverride) { apiBundle.api.saveLowDistraction(enabled) } }
            val err = outcome.exceptionOrNull()
            runtime.handlePairingExpired(err, hubGen, apiBundle.connection, apiBundle.isRouteCurrent)
            currentCoroutineContext().ensureActive()
            synchronized(runtime.hubStorageLock) {
                if (!runtime.isCurrentHubGen(hubGen) || notificationsSeq != seq || runtime.isUnavailableMode(runtime.state.value.workspaceMode)) return@launch
                notificationsJob = null
                activeNotifOp = ActiveNotifOp.None
                if (!apiBundle.isRouteCurrent()) {
                    runtime.state.update { current ->
                        current.copy(
                            serverSettings = current.serverSettings.copy(
                                notificationsBusy = false,
                                lowDistractionFetchFailed = true,
                            ),
                        )
                    }
                    return@launch
                }
                runtime.state.update { current ->
                    val ss = current.serverSettings
                    val next = if (outcome.isSuccess) {
                        ss.copy(
                            notificationsBusy = false,
                            lowDistractionSupported = true,
                            lowDistractionEnabled = outcome.getOrThrow(),
                            lowDistractionFetchFailed = false,
                            lowDistractionFetchError = null,
                            lowDistractionError = null,
                        )
                    } else {
                        val ambiguousWrite = SpatialServerSettingsModel.isAmbiguousWriteError(err!!)
                        ss.copy(
                            notificationsBusy = false,
                            lowDistractionFetchFailed = if (ambiguousWrite) true else ss.lowDistractionFetchFailed,
                            lowDistractionError = runtime.formatSettingsError(
                                err = err,
                                languageTag = current.selectedLanguageTag,
                                isWrite = true,
                            ),
                        )
                    }
                    current.copy(serverSettings = next)
                }
            }
        }
        synchronized(runtime.hubStorageLock) {
            if (runtime.isCurrentHubGen(hubGen) && notificationsSeq == seq) {
                if (job.isActive) notificationsJob = job
            } else {
                job.cancel()
            }
        }
    }

    fun saveQuietHours(
        enabled: Boolean,
        start: String,
        end: String,
        expectedHubGen: Long? = null,
    ): QuietHoursValidation {
        val validation = SpatialServerSettingsModel.validateQuietHours(enabled, start, end)
        if (validation !is QuietHoursValidation.Valid) return validation
        val hubGen: Long
        val seq: Long
        val activeScope: CoroutineScope
        val resolved: ResolvedDeviceApi?
        val isOverride: Boolean
        val targetQuiet: QuietHours
        val saveDraftRevision: Long
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.currentGenLocked() != expectedHubGen) return validation
            val current = runtime.state.value
            val mode = current.workspaceMode
            if (runtime.isUnavailableMode(mode)) return validation
            if (current.serverSettings.notificationsBusy || current.serverSettings.notificationsLoading) return validation
            if (mode != WorkspaceMode.Demo && current.serverSettings.devicePrefs?.quiet == null) {
                return QuietHoursValidation.Unsupported
            }
            // Per docs/android/android.md: saving quiet hours always sends this headset's current time zone.
            val tz = TimeZone.getDefault().id
            targetQuiet = QuietHours(
                enabled = enabled,
                start = validation.start,
                end = validation.end,
                tz = tz,
            )
            hubGen = runtime.currentGenLocked()
            notificationsSeq += 1L
            seq = notificationsSeq
            notificationsJob?.cancel()
            notificationsJob = null
            if (mode == WorkspaceMode.Demo) {
                failedQuietHoursDraftRevision = null
                runtime.state.update { ui ->
                    val base = ui.serverSettings.devicePrefs ?: SpatialServerSettingsModel.demoNotificationPrefs()
                    ui.copy(
                        serverSettings = ui.serverSettings.copy(
                            devicePrefsAvailable = true,
                            devicePrefs = base.copy(quiet = targetQuiet),
                            quietHoursSaveFailed = false,
                            quietHoursError = null,
                            quietHoursDraft = null,
                        ),
                    )
                }
                return validation
            }
            val normalizedDraft = QuietHoursDraft(
                enabled = enabled,
                start = validation.start,
                end = validation.end,
                validationError = null,
            )
            quietHoursDraftRevision += 1L
            saveDraftRevision = quietHoursDraftRevision
            isOverride = runtime.deviceSettingsOverride != null
            resolved = runtime.buildDeviceApiLocked(hubGen)
            if (resolved == null) {
                failedQuietHoursDraftRevision = saveDraftRevision
                runtime.state.update { ui ->
                    ui.copy(
                        serverSettings = ui.serverSettings.copy(
                            quietHoursSaveFailed = true,
                            quietHoursError = "hub_err_unreachable",
                            quietHoursDraft = normalizedDraft,
                        ),
                    )
                }
                return validation
            }
            if (!resolved.hasDeviceId) {
                runtime.state.update { ui ->
                    ui.copy(serverSettings = ui.serverSettings.copy(devicePrefsAvailable = false))
                }
                return validation
            }
            activeScope = runtime.activeScopeLocked() ?: runtime.defaultScope
            activeNotifOp = ActiveNotifOp.QuietHoursWrite
            inFlightQuietHoursTarget = Triple(targetQuiet.enabled, targetQuiet.start, targetQuiet.end)
            runtime.state.update { ui ->
                ui.copy(
                    serverSettings = ui.serverSettings.copy(
                        notificationsLoading = false,
                        notificationsBusy = true,
                        quietHoursError = null,
                        quietHoursDraft = normalizedDraft,
                    ),
                )
            }
        }
        val apiBundle = resolved ?: return validation
        val job = activeScope.launch {
            val outcome = runCatching { runtime.runNetworkCall(isOverride) { apiBundle.api.saveQuietHours(targetQuiet) } }
            val err = outcome.exceptionOrNull()
            runtime.handlePairingExpired(err, hubGen, apiBundle.connection, apiBundle.isRouteCurrent)
            currentCoroutineContext().ensureActive()
            synchronized(runtime.hubStorageLock) {
                if (!runtime.isCurrentHubGen(hubGen) || notificationsSeq != seq || runtime.isUnavailableMode(runtime.state.value.workspaceMode)) return@launch
                notificationsJob = null
                activeNotifOp = ActiveNotifOp.None
                inFlightQuietHoursTarget = null
                val targetTriple = Triple(targetQuiet.enabled, targetQuiet.start, targetQuiet.end)
                if (!apiBundle.isRouteCurrent()) {
                    failedQuietHoursDraftRevision = saveDraftRevision
                    pendingAmbiguousQuietTargets += targetTriple
                    runtime.state.update { current ->
                        current.copy(
                            serverSettings = current.serverSettings.copy(
                                notificationsBusy = false,
                                quietHoursSaveFailed = true,
                            ),
                        )
                    }
                    return@launch
                }
                if (outcome.isSuccess) {
                    failedQuietHoursDraftRevision = null
                    protectedDraftRevisionAfterAmbiguousSave = null
                } else {
                    failedQuietHoursDraftRevision = saveDraftRevision
                    protectedDraftRevisionAfterAmbiguousSave = null
                    if (SpatialServerSettingsModel.isAmbiguousWriteError(err!!)) {
                        pendingAmbiguousQuietTargets += targetTriple
                    }
                }
                runtime.state.update { current ->
                    val ss = current.serverSettings
                    val next = if (outcome.isSuccess) {
                        val savedQuiet = outcome.getOrThrow()
                        val updatedPrefs = (ss.devicePrefs ?: DeviceNotificationPreferences()).copy(quiet = savedQuiet)
                        ss.copy(
                            notificationsBusy = false,
                            devicePrefsAvailable = true,
                            devicePrefs = updatedPrefs,
                            quietHoursSaveFailed = false,
                            quietHoursError = null,
                            quietHoursDraft = null,
                        )
                    } else {
                        ss.copy(
                            notificationsBusy = false,
                            quietHoursSaveFailed = true,
                            quietHoursError = runtime.formatSettingsError(
                                err = err!!,
                                languageTag = current.selectedLanguageTag,
                                isWrite = true,
                            ),
                        )
                    }
                    current.copy(serverSettings = next)
                }
            }
        }
        synchronized(runtime.hubStorageLock) {
            if (runtime.isCurrentHubGen(hubGen) && notificationsSeq == seq) {
                if (job.isActive) notificationsJob = job
            } else {
                job.cancel()
            }
        }
        return validation
    }

    fun updateNotificationPrefs(
        input: Boolean? = null,
        done: DoneNotification? = null,
        expectedHubGen: Long? = null,
    ) {
        if (input == null && done == null) return
        val hubGen: Long
        val seq: Long
        val activeScope: CoroutineScope
        val resolved: ResolvedDeviceApi?
        val isOverride: Boolean
        val nextPrefs: DeviceNotificationPreferences
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.currentGenLocked() != expectedHubGen) return
            val current = runtime.state.value
            val mode = current.workspaceMode
            if (runtime.isUnavailableMode(mode)) return
            if (current.serverSettings.notificationsBusy || current.serverSettings.notificationsLoading) return
            if (current.serverSettings.devicePrefsFetchFailed) return
            val base = current.serverSettings.devicePrefs ?: if (mode == WorkspaceMode.Demo) {
                SpatialServerSettingsModel.demoNotificationPrefs()
            } else {
                return
            }
            nextPrefs = base.copy(
                input = input ?: base.input,
                done = done ?: base.done,
            )
            hubGen = runtime.currentGenLocked()
            notificationsSeq += 1L
            seq = notificationsSeq
            notificationsJob?.cancel()
            notificationsJob = null
            if (mode == WorkspaceMode.Demo) {
                runtime.state.update { ui ->
                    ui.copy(
                        serverSettings = ui.serverSettings.copy(
                            devicePrefs = nextPrefs,
                            devicePrefsError = null,
                        ),
                    )
                }
                return
            }
            isOverride = runtime.deviceSettingsOverride != null
            resolved = runtime.buildDeviceApiLocked(hubGen)
            if (resolved == null) {
                runtime.state.update { ui ->
                    ui.copy(
                        serverSettings = ui.serverSettings.copy(
                            devicePrefsError = "hub_err_unreachable",
                        ),
                    )
                }
                return
            }
            if (!resolved.hasDeviceId) {
                runtime.state.update { ui ->
                    ui.copy(serverSettings = ui.serverSettings.copy(devicePrefsAvailable = false))
                }
                return
            }
            activeScope = runtime.activeScopeLocked() ?: runtime.defaultScope
            activeNotifOp = ActiveNotifOp.DevicePrefsWrite
            runtime.state.update { ui ->
                ui.copy(
                    serverSettings = ui.serverSettings.copy(
                        notificationsLoading = false,
                        notificationsBusy = true,
                        devicePrefsError = null,
                    ),
                )
            }
        }
        val apiBundle = resolved ?: return
        val job = activeScope.launch {
            val outcome = runCatching {
                runtime.runNetworkCall(isOverride) {
                    apiBundle.savePartialPreferences?.invoke(input, done)
                        ?: apiBundle.api.savePreferences(nextPrefs)
                }
            }
            val err = outcome.exceptionOrNull()
            runtime.handlePairingExpired(err, hubGen, apiBundle.connection, apiBundle.isRouteCurrent)
            currentCoroutineContext().ensureActive()
            synchronized(runtime.hubStorageLock) {
                if (!runtime.isCurrentHubGen(hubGen) || notificationsSeq != seq || runtime.isUnavailableMode(runtime.state.value.workspaceMode)) return@launch
                notificationsJob = null
                activeNotifOp = ActiveNotifOp.None
                if (!apiBundle.isRouteCurrent()) {
                    runtime.state.update { current ->
                        current.copy(
                            serverSettings = current.serverSettings.copy(
                                notificationsBusy = false,
                                devicePrefsFetchFailed = true,
                            ),
                        )
                    }
                    return@launch
                }
                val capturedFailedDraftRev = failedQuietHoursDraftRevision
                val capturedCurrentDraftRev = quietHoursDraftRevision
                val capturedProtectedDraftRev = protectedDraftRevisionAfterAmbiguousSave
                var clearProtectedDraft = false
                val landedAmbiguousTarget = outcome.getOrNull()?.quiet?.let { q ->
                    Triple(q.enabled, q.start, q.end).takeIf { it in pendingAmbiguousQuietTargets }
                }
                runtime.state.update { current ->
                    val ss = current.serverSettings
                    val next = if (outcome.isSuccess) {
                        val saved = outcome.getOrThrow()
                        val hasProtectedNewerDraft = ss.quietHoursDraft != null && (
                            landedAmbiguousTarget != null ||
                                (capturedProtectedDraftRev != null && capturedProtectedDraftRev == capturedCurrentDraftRev) ||
                                (ss.quietHoursSaveFailed &&
                                    capturedFailedDraftRev != null &&
                                    capturedCurrentDraftRev != capturedFailedDraftRev)
                            )
                        val savedQuiet = saved.quiet
                        val draftMatchesSaved = ss.quietHoursDraft != null &&
                            savedQuiet != null &&
                            ss.quietHoursDraft.enabled == savedQuiet.enabled &&
                            ss.quietHoursDraft.start == savedQuiet.start &&
                            ss.quietHoursDraft.end == savedQuiet.end &&
                            ss.quietHoursDraft.validationError == null
                        val quietChanged = saved.quiet != null && saved.quiet != ss.devicePrefs?.quiet
                        val clearQuietDraft = draftMatchesSaved || (!hasProtectedNewerDraft && quietChanged)
                        if (clearQuietDraft) {
                            clearProtectedDraft = true
                        }
                        val nextDevicePrefsFailed = if (saved.quiet != null) false else ss.devicePrefsFetchFailed
                        ss.copy(
                            notificationsBusy = false,
                            notificationsRefreshVersion = if (clearQuietDraft) {
                                ss.notificationsRefreshVersion + 1L
                            } else {
                                ss.notificationsRefreshVersion
                            },
                            devicePrefs = saved.copy(quiet = saved.quiet ?: ss.devicePrefs?.quiet),
                            devicePrefsFetchFailed = nextDevicePrefsFailed,
                            devicePrefsFetchError = if (!nextDevicePrefsFailed) null else ss.devicePrefsFetchError,
                            devicePrefsError = null,
                            quietHoursDraft = if (clearQuietDraft) null else ss.quietHoursDraft,
                        )
                    } else {
                        val ambiguousWrite = SpatialServerSettingsModel.isAmbiguousWriteError(err!!)
                        ss.copy(
                            notificationsBusy = false,
                            devicePrefsFetchFailed = if (ambiguousWrite) true else ss.devicePrefsFetchFailed,
                            devicePrefsError = runtime.formatSettingsError(
                                err = err,
                                languageTag = current.selectedLanguageTag,
                                isWrite = true,
                            ),
                        )
                    }
                    current.copy(serverSettings = next)
                }
                if (outcome.isSuccess && clearProtectedDraft) {
                    protectedDraftRevisionAfterAmbiguousSave = null
                }
            }
        }
        synchronized(runtime.hubStorageLock) {
            if (runtime.isCurrentHubGen(hubGen) && notificationsSeq == seq) {
                if (job.isActive) notificationsJob = job
            } else {
                job.cancel()
            }
        }
    }
}
