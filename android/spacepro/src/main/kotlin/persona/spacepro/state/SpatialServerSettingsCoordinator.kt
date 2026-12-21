package persona.spacepro.state

import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.update
import persona.core.contracts.api.DeviceNotificationPreferences
import persona.core.contracts.api.DeviceSettings
import persona.core.contracts.api.DoneNotification
import persona.core.contracts.api.HubUpdateStatus
import persona.core.contracts.api.HubUpdates
import persona.core.hub.OkHttpHubConnection

/**
 * Generation-fenced facade coordinator backing Wave 19 native Settings sections:
 * Persona Server Updates ([SpatialServerUpdatesCoordinator]), Paired Devices
 * ([SpatialPairedDevicesCoordinator]), and Notifications / Low-Distraction / Quiet Hours
 * ([SpatialNotificationsCoordinator]).
 */
internal class SpatialServerSettingsCoordinator(
    hubStorageLock: Any,
    state: MutableStateFlow<SpatialUiState>,
    defaultScope: CoroutineScope,
    currentGenLocked: () -> Long,
    isCurrentHubGen: (Long) -> Boolean,
    activeLiveConnectionLocked: () -> OkHttpHubConnection?,
    activeTokenLocked: () -> String?,
    activeDeviceIdLocked: () -> String?,
    activeScopeLocked: () -> CoroutineScope?,
    ioDispatcher: CoroutineDispatcher = Dispatchers.IO,
) {
    internal val runtime = SpatialServerSettingsRuntime(
        hubStorageLock = hubStorageLock,
        state = state,
        defaultScope = defaultScope,
        currentGenLocked = currentGenLocked,
        isCurrentHubGen = isCurrentHubGen,
        activeLiveConnectionLocked = activeLiveConnectionLocked,
        activeTokenLocked = activeTokenLocked,
        activeDeviceIdLocked = activeDeviceIdLocked,
        activeScopeLocked = activeScopeLocked,
        ioDispatcher = ioDispatcher,
    )

    internal val updates = SpatialServerUpdatesCoordinator(runtime)
    internal val pairedDevices = SpatialPairedDevicesCoordinator(runtime)
    internal val notifications = SpatialNotificationsCoordinator(runtime)

    internal var hubUpdatesOverride: HubUpdates?
        get() = runtime.hubUpdatesOverride
        set(value) { runtime.hubUpdatesOverride = value }

    internal var deviceSettingsOverride: DeviceSettings?
        get() = runtime.deviceSettingsOverride
        set(value) { runtime.deviceSettingsOverride = value }

    internal var partialDevicePrefsSaveOverride: (suspend (input: Boolean?, done: DoneNotification?) -> DeviceNotificationPreferences)?
        get() = runtime.partialDevicePrefsSaveOverride
        set(value) { runtime.partialDevicePrefsSaveOverride = value }

    internal var beforeStartDispatchHookForTest: (() -> Unit)?
        get() = runtime.beforeStartDispatchHookForTest
        set(value) { runtime.beforeStartDispatchHookForTest = value }

    internal var beforeCancelDispatchHookForTest: (() -> Unit)?
        get() = runtime.beforeCancelDispatchHookForTest
        set(value) { runtime.beforeCancelDispatchHookForTest = value }

    internal var beforeAutoDispatchHookForTest: (() -> Unit)?
        get() = runtime.beforeAutoDispatchHookForTest
        set(value) { runtime.beforeAutoDispatchHookForTest = value }

    internal var beforeRefreshCommitLockHookForTest: (() -> Unit)?
        get() = runtime.beforeRefreshCommitLockHookForTest
        set(value) { runtime.beforeRefreshCommitLockHookForTest = value }

    internal var updatesRouteCurrentOverrideForTest: (() -> Boolean)?
        get() = runtime.updatesRouteCurrentOverrideForTest
        set(value) { runtime.updatesRouteCurrentOverrideForTest = value }

    /** Caller MUST hold `hubStorageLock`. Advances all subsystem fences before cancelling any job in original order. */
    fun clearLocked() {
        updates.advanceFencesLocked()
        pairedDevices.advanceFencesLocked()
        notifications.advanceFencesLocked()
        updates.resetStateBeforeCancelLocked()
        updates.cancelJobsLocked()
        pairedDevices.cancelRefreshJobLocked()
        notifications.cancelJobLocked()
        updates.resetActiveOpLocked()
        notifications.resetStateAfterCancelLocked()
        pairedDevices.cancelRevokeJobsLocked()
    }

    /** Caller MUST hold `hubStorageLock`. Fences update, device, and notification operations whenever the verified route changes or drops. */
    fun onHubRouteChangedLocked(hubGen: Long) {
        if (runtime.currentGenLocked() != hubGen) return
        val currentSettings = runtime.state.value.serverSettings
        val updatesSnapshot = updates.captureRouteChangeLocked(currentSettings)
        // Advance all five sequence/epoch fences before cancelling any job so synchronous cancellation
        // callbacks reentering the shared lock can never commit stale device or notification outcomes.
        updates.advanceFencesLocked()
        pairedDevices.advanceFencesLocked()
        notifications.advanceFencesLocked()
        val updatesImpact = updates.applyRouteChangeAfterFencesLocked(updatesSnapshot, currentSettings)
        val interruptedDevicesRefresh = pairedDevices.hasActiveRefreshJobLocked()
        pairedDevices.cancelRefreshJobLocked()
        val notifImpact = notifications.applyRouteChangeAfterFencesLocked(hubGen)
        pairedDevices.cancelRevokeJobsLocked()
        runtime.state.update { current ->
            val ss = current.serverSettings
            if (ss.hubGeneration != hubGen) {
                current
            } else {
                val interruptedDevices = interruptedDevicesRefresh || ss.devicesLoading
                val uncertainRevokes = ss.revokingDeviceIds.associateWith { "settings_err_uncertain" }
                current.copy(
                    serverSettings = ss.copy(
                        updatesLoading = if (updatesImpact.hadActiveUpdateOp) false else ss.updatesLoading,
                        updatesBusy = if (updatesImpact.hadActiveUpdateOp) false else ss.updatesBusy,
                        updatesChecking = if (updatesImpact.hadActiveUpdateOp) false else ss.updatesChecking,
                        updatesStatusStale = if (updatesImpact.hadActiveUpdateOp) true else ss.updatesStatusStale,
                        updateHistoryStale = if (updatesImpact.hadActiveUpdateOp || updatesImpact.hadActiveHistoryJob) true else ss.updateHistoryStale,
                        pendingCompatConfirmStatus = if (updatesImpact.hadActiveUpdateOp) null else ss.pendingCompatConfirmStatus,
                        pendingCompatNow = if (updatesImpact.hadActiveUpdateOp) false else ss.pendingCompatNow,
                        updatesError = if (updatesImpact.hadActiveUpdateOp) {
                            if (updatesImpact.interruptedDispatchedWrite) "settings_err_uncertain" else "hub_err_transport"
                        } else {
                            ss.updatesError
                        },
                        devicesLoading = false,
                        pendingRevokeDeviceId = null,
                        revokingDeviceIds = emptySet(),
                        devicesError = when {
                            uncertainRevokes.isNotEmpty() -> "settings_err_uncertain"
                            interruptedDevices -> "hub_err_transport"
                            else -> ss.devicesError
                        },
                        deviceRevokeErrors = ss.deviceRevokeErrors + uncertainRevokes,
                        notificationsLoading = false,
                        notificationsBusy = false,
                        devicePrefsFetchFailed = if (notifImpact.affectedDevicePrefs) true else ss.devicePrefsFetchFailed,
                        lowDistractionFetchFailed = if (notifImpact.affectedLowDistraction) true else ss.lowDistractionFetchFailed,
                        quietHoursSaveFailed = if (notifImpact.affectedQuietSave) true else ss.quietHoursSaveFailed,
                    ),
                )
            }
        }
    }

    // ---- 1. Persona Server Updates ----

    fun onHubUpdateEvent(
        update: HubUpdateStatus,
        redacted: Boolean = false,
        expectedHubGen: Long,
    ) = updates.onHubUpdateEvent(update = update, redacted = redacted, expectedHubGen = expectedHubGen)

    fun refreshUpdates(expectedHubGen: Long? = null) = updates.refreshUpdates(expectedHubGen = expectedHubGen)

    fun checkForUpdates(expectedHubGen: Long? = null) = updates.checkForUpdates(expectedHubGen = expectedHubGen)

    fun stopActiveUpdateCheck(expectedHubGen: Long? = null) = updates.stopActiveUpdateCheck(expectedHubGen = expectedHubGen)

    fun startServerUpdate(
        now: Boolean = false,
        expectedHubGen: Long? = null,
        expectedCandidate: UpdateCandidateFingerprint? = null,
    ) = updates.startServerUpdate(now = now, expectedHubGen = expectedHubGen, expectedCandidate = expectedCandidate)

    fun confirmClientCompatUpdate(
        expectedConfirmToken: String,
        expectedHubGen: Long? = null,
        expectedCandidate: UpdateCandidateFingerprint? = null,
    ) = updates.confirmClientCompatUpdate(
        expectedConfirmToken = expectedConfirmToken,
        expectedHubGen = expectedHubGen,
        expectedCandidate = expectedCandidate,
    )

    fun dismissClientCompatConfirmation(
        expectedHubGen: Long? = null,
        expectedConfirmToken: String? = null,
        expectedCandidate: UpdateCandidateFingerprint? = null,
    ) = updates.dismissClientCompatConfirmation(
        expectedHubGen = expectedHubGen,
        expectedConfirmToken = expectedConfirmToken,
        expectedCandidate = expectedCandidate,
    )

    fun setAutoUpdateEnabled(
        enabled: Boolean,
        expectedHubGen: Long? = null,
        expectedSource: String? = null,
    ) = updates.setAutoUpdateEnabled(
        enabled = enabled,
        expectedHubGen = expectedHubGen,
        expectedSource = expectedSource,
    )

    fun cancelServerUpdate(
        expectedHubGen: Long? = null,
        expectedTarget: UpdateCancelTarget? = null,
    ) = updates.cancelServerUpdate(expectedHubGen = expectedHubGen, expectedTarget = expectedTarget)

    // ---- 2. Paired Devices ----

    fun refreshPairedDevices(
        expectedHubGen: Long? = null,
        preserveRevokeErrors: Boolean = true,
    ) = pairedDevices.refreshPairedDevices(expectedHubGen = expectedHubGen, preserveRevokeErrors = preserveRevokeErrors)

    fun requestRevokeDevice(
        deviceId: String,
        expectedHubGen: Long? = null,
    ) = pairedDevices.requestRevokeDevice(deviceId = deviceId, expectedHubGen = expectedHubGen)

    fun dismissRevokeDeviceConfirmation(expectedHubGen: Long? = null) =
        pairedDevices.dismissRevokeDeviceConfirmation(expectedHubGen = expectedHubGen)

    fun confirmRevokeDevice(
        deviceId: String,
        expectedHubGen: Long? = null,
    ) = pairedDevices.confirmRevokeDevice(deviceId = deviceId, expectedHubGen = expectedHubGen)

    // ---- 3. Notifications, Low-Distraction & Quiet Hours ----

    fun updateQuietHoursDraft(
        draft: QuietHoursDraft?,
        expectedHubGen: Long? = null,
    ) = notifications.updateQuietHoursDraft(draft = draft, expectedHubGen = expectedHubGen)

    fun refreshNotifications(expectedHubGen: Long? = null) =
        notifications.refreshNotifications(expectedHubGen = expectedHubGen)

    fun setLowDistraction(
        enabled: Boolean,
        expectedHubGen: Long? = null,
    ) = notifications.setLowDistraction(enabled = enabled, expectedHubGen = expectedHubGen)

    fun saveQuietHours(
        enabled: Boolean,
        start: String,
        end: String,
        expectedHubGen: Long? = null,
    ) = notifications.saveQuietHours(enabled = enabled, start = start, end = end, expectedHubGen = expectedHubGen)

    fun updateNotificationPrefs(
        input: Boolean? = null,
        done: DoneNotification? = null,
        expectedHubGen: Long? = null,
    ) = notifications.updateNotificationPrefs(input = input, done = done, expectedHubGen = expectedHubGen)
}
