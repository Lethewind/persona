package persona.spacepro.state

import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import persona.core.contracts.CoreText
import persona.core.contracts.api.DeviceCredentialsUnavailable
import persona.core.hub.HubError
import persona.core.hub.HubFailure

/**
 * Generation- and route-fenced coordinator for Persona Server paired devices (list, refresh, and two-step revoke).
 */
internal class SpatialPairedDevicesCoordinator(
    private val runtime: SpatialServerSettingsRuntime,
) {
    private var devicesSeq: Long = 0L
    private var revokeEpoch: Long = 0L
    private var devicesJob: Job? = null
    private val revokingJobsByDevice = LinkedHashMap<String, Job>()

    /** Caller MUST hold `runtime.hubStorageLock`. Advances device/revoke fences before any cross-subsystem job cancellation. */
    fun advanceFencesLocked() {
        devicesSeq += 1L
        revokeEpoch += 1L
    }

    /** Caller MUST hold `runtime.hubStorageLock`. Captures whether a device refresh job is active before any job cancellation. */
    fun hasActiveRefreshJobLocked(): Boolean = devicesJob?.isActive == true

    /** Caller MUST hold `runtime.hubStorageLock`. Cancels the in-flight device refresh job (fences must already be advanced). */
    fun cancelRefreshJobLocked() {
        devicesJob?.cancel()
        devicesJob = null
    }

    /** Caller MUST hold `runtime.hubStorageLock`. Cancels all in-flight device revoke jobs (fences must already be advanced). */
    fun cancelRevokeJobsLocked() {
        revokingJobsByDevice.values.forEach { it.cancel() }
        revokingJobsByDevice.clear()
    }

    /** Caller MUST hold `runtime.hubStorageLock`. */
    fun clearLocked() {
        advanceFencesLocked()
        cancelRefreshJobLocked()
        cancelRevokeJobsLocked()
    }

    /**
     * Caller MUST hold `runtime.hubStorageLock`. Cancels in-flight device refreshes and revocations on route change
     * and returns whether a paired-devices refresh job was active when interrupted.
     */
    fun onHubRouteChangedLocked(): Boolean {
        val interruptedDevicesRefresh = hasActiveRefreshJobLocked()
        advanceFencesLocked()
        cancelRefreshJobLocked()
        cancelRevokeJobsLocked()
        return interruptedDevicesRefresh
    }

    fun refreshPairedDevices(
        expectedHubGen: Long? = null,
        preserveRevokeErrors: Boolean = true,
    ) {
        val hubGen: Long
        val seq: Long
        val activeScope: CoroutineScope
        val resolved: ResolvedDeviceApi?
        val isOverride: Boolean
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.currentGenLocked() != expectedHubGen) return
            val mode = runtime.state.value.workspaceMode
            if (runtime.isUnavailableMode(mode)) return
            hubGen = runtime.currentGenLocked()
            devicesSeq += 1L
            seq = devicesSeq
            devicesJob?.cancel()
            devicesJob = null
            if (mode == WorkspaceMode.Demo) {
                runtime.state.update { current ->
                    val existing = current.serverSettings
                    current.copy(
                        serverSettings = existing.copy(
                            hubGeneration = hubGen,
                            devicesLoaded = true,
                            devicesLoading = false,
                            devicesSupported = true,
                            devicesTemporarilyUnavailable = false,
                            devicesUnsupportedReason = null,
                            pairedDevices = existing.pairedDevices ?: SpatialServerSettingsModel.demoPairedDevices(),
                            localDeviceId = SpatialServerSettingsModel.DEMO_CURRENT_DEVICE_ID,
                            devicesError = null,
                            deviceRevokeErrors = if (preserveRevokeErrors) existing.deviceRevokeErrors else emptyMap(),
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
                            devicesLoading = false,
                            devicesError = "hub_err_unreachable",
                        ),
                    )
                }
                return
            }
            activeScope = runtime.activeScopeLocked() ?: runtime.defaultScope
            runtime.state.update { current ->
                current.copy(
                    serverSettings = current.serverSettings.copy(
                        hubGeneration = hubGen,
                        devicesLoading = true,
                        devicesError = null,
                        deviceRevokeErrors = if (preserveRevokeErrors) current.serverSettings.deviceRevokeErrors else emptyMap(),
                    ),
                )
            }
        }
        val apiBundle = resolved ?: return
        val job = activeScope.launch {
            val outcome = runCatching { runtime.runNetworkCall(isOverride) { apiBundle.api.devices() } }
            val err = outcome.exceptionOrNull()
            runtime.handlePairingExpired(err, hubGen, apiBundle.connection, apiBundle.isRouteCurrent)
            currentCoroutineContext().ensureActive()
            synchronized(runtime.hubStorageLock) {
                if (!runtime.isCurrentHubGen(hubGen) || devicesSeq != seq || runtime.isUnavailableMode(runtime.state.value.workspaceMode)) return@launch
                devicesJob = null
                if (!apiBundle.isRouteCurrent()) {
                    runtime.state.update { current ->
                        current.copy(
                            serverSettings = current.serverSettings.copy(
                                devicesLoading = false,
                                devicesError = current.serverSettings.devicesError ?: "hub_err_transport",
                            ),
                        )
                    }
                    return@launch
                }
                runtime.state.update { current ->
                    val ss = current.serverSettings
                    val next = when {
                        outcome.isSuccess -> {
                            val loaded = outcome.getOrThrow()
                            val knownLocalId = runtime.activeDeviceIdLocked()?.trim()?.takeIf(String::isNotEmpty)
                                ?: loaded.currentId?.trim()?.takeIf(String::isNotEmpty)
                                ?: ss.localDeviceId
                            val activeIds = loaded.devices.mapTo(HashSet()) { it.id }
                            val keepPending = ss.pendingRevokeDeviceId?.takeIf { pendingId ->
                                loaded.devices.any {
                                    it.id == pendingId &&
                                        SpatialServerSettingsModel.canRevokeDevice(loaded, it, knownLocalId)
                                }
                            }
                            val retainedRevokeErrors = ss.deviceRevokeErrors.filterKeys { it in activeIds }
                            ss.copy(
                                devicesLoaded = true,
                                devicesLoading = false,
                                devicesSupported = true,
                                devicesTemporarilyUnavailable = false,
                                devicesUnsupportedReason = null,
                                pairedDevices = loaded,
                                localDeviceId = knownLocalId,
                                pendingRevokeDeviceId = keepPending,
                                devicesError = null,
                                deviceRevokeErrors = retainedRevokeErrors,
                            )
                        }
                        err is DeviceCredentialsUnavailable -> {
                            val isTemporaryNoDb = err.text.key == CoreText.Key.DeviceCredentialsNoDatabase
                            ss.copy(
                                devicesLoaded = true,
                                devicesLoading = false,
                                devicesSupported = isTemporaryNoDb,
                                devicesTemporarilyUnavailable = isTemporaryNoDb,
                                devicesUnsupportedReason = null,
                                pairedDevices = null,
                                pendingRevokeDeviceId = null,
                                devicesError = null,
                            )
                        }
                        else -> ss.copy(
                            devicesLoaded = true,
                            devicesLoading = false,
                            devicesTemporarilyUnavailable = false,
                            devicesError = runtime.formatSettingsError(err!!, current.selectedLanguageTag),
                        )
                    }
                    current.copy(serverSettings = next)
                }
            }
        }
        synchronized(runtime.hubStorageLock) {
            if (runtime.isCurrentHubGen(hubGen) && devicesSeq == seq) {
                if (job.isActive) devicesJob = job
            } else {
                job.cancel()
            }
        }
    }

    fun requestRevokeDevice(
        deviceId: String,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = deviceId.trim()
        if (cleanId.isEmpty()) return
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.currentGenLocked() != expectedHubGen) return
            if (runtime.isUnavailableMode(runtime.state.value.workspaceMode)) return
            val ss = runtime.state.value.serverSettings
            val paired = ss.pairedDevices ?: return
            val target = paired.devices.firstOrNull { it.id == cleanId } ?: return
            val knownLocalId = runtime.activeDeviceIdLocked()?.trim()?.takeIf(String::isNotEmpty) ?: ss.localDeviceId
            if (!SpatialServerSettingsModel.canRevokeDevice(paired, target, knownLocalId)) return
            if (cleanId in ss.revokingDeviceIds) return
            runtime.state.update { ui ->
                ui.copy(
                    serverSettings = ui.serverSettings.copy(
                        pendingRevokeDeviceId = cleanId,
                    ),
                )
            }
        }
    }

    fun dismissRevokeDeviceConfirmation(expectedHubGen: Long? = null) {
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.currentGenLocked() != expectedHubGen) return
            runtime.state.update { ui ->
                ui.copy(serverSettings = ui.serverSettings.copy(pendingRevokeDeviceId = null))
            }
        }
    }

    fun confirmRevokeDevice(
        deviceId: String,
        expectedHubGen: Long? = null,
    ) {
        val cleanId = deviceId.trim()
        if (cleanId.isEmpty()) return
        val hubGen: Long
        val capturedRevokeEpoch: Long
        val activeScope: CoroutineScope
        val resolved: ResolvedDeviceApi?
        val isOverride: Boolean
        synchronized(runtime.hubStorageLock) {
            if (expectedHubGen != null && runtime.currentGenLocked() != expectedHubGen) return
            val current = runtime.state.value
            val mode = current.workspaceMode
            if (runtime.isUnavailableMode(mode)) return
            val ss = current.serverSettings
            if (ss.pendingRevokeDeviceId != cleanId) return
            val paired = ss.pairedDevices ?: return
            val target = paired.devices.firstOrNull { it.id == cleanId } ?: return
            val knownLocalId = runtime.activeDeviceIdLocked()?.trim()?.takeIf(String::isNotEmpty) ?: ss.localDeviceId
            if (!SpatialServerSettingsModel.canRevokeDevice(paired, target, knownLocalId)) return
            if (cleanId in ss.revokingDeviceIds) return
            hubGen = runtime.currentGenLocked()
            capturedRevokeEpoch = revokeEpoch
            if (mode == WorkspaceMode.Demo) {
                val revokedTarget = target.copy(revokedAt = "2026-12-18T10:05:00Z")
                val nextPaired = paired.copy(
                    devices = paired.devices.filterNot { it.id == cleanId },
                    revoked = listOf(revokedTarget) + paired.revoked,
                    onlineIds = paired.onlineIds - cleanId,
                )
                runtime.state.update { ui ->
                    ui.copy(
                        serverSettings = ui.serverSettings.copy(
                            pairedDevices = nextPaired,
                            pendingRevokeDeviceId = null,
                            deviceRevokeErrors = ui.serverSettings.deviceRevokeErrors - cleanId,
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
                            pendingRevokeDeviceId = null,
                            deviceRevokeErrors = ui.serverSettings.deviceRevokeErrors + (cleanId to "hub_err_unreachable"),
                        ),
                    )
                }
                return
            }
            activeScope = runtime.activeScopeLocked() ?: runtime.defaultScope
            runtime.state.update { ui ->
                ui.copy(
                    serverSettings = ui.serverSettings.copy(
                        revokingDeviceIds = ui.serverSettings.revokingDeviceIds + cleanId,
                        pendingRevokeDeviceId = null,
                        deviceRevokeErrors = ui.serverSettings.deviceRevokeErrors - cleanId,
                    ),
                )
            }
        }
        val apiBundle = resolved ?: return
        val job = activeScope.launch {
            val outcome = runCatching { runtime.runNetworkCall(isOverride) { apiBundle.api.revoke(cleanId) } }
            val err = outcome.exceptionOrNull()
            runtime.handlePairingExpired(err, hubGen, apiBundle.connection, apiBundle.isRouteCurrent)
            currentCoroutineContext().ensureActive()
            var shouldRefresh = false
            synchronized(runtime.hubStorageLock) {
                if (!runtime.isCurrentHubGen(hubGen) || revokeEpoch != capturedRevokeEpoch || runtime.isUnavailableMode(runtime.state.value.workspaceMode)) return@launch
                revokingJobsByDevice.remove(cleanId)
                if (!apiBundle.isRouteCurrent()) {
                    runtime.state.update { current ->
                        current.copy(
                            serverSettings = current.serverSettings.copy(
                                revokingDeviceIds = current.serverSettings.revokingDeviceIds - cleanId,
                                devicesError = "settings_err_uncertain",
                                deviceRevokeErrors = current.serverSettings.deviceRevokeErrors + (cleanId to "settings_err_uncertain"),
                            ),
                        )
                    }
                    return@launch
                }
                if (outcome.isSuccess) {
                    // Atomically invalidate any older in-flight paired-devices refresh before releasing the lock
                    // so a stale snapshot can never resurrect the device we just revoked.
                    devicesSeq += 1L
                    devicesJob?.cancel()
                    devicesJob = null
                }
                runtime.state.update { current ->
                    val ss = current.serverSettings
                    val remainingRevoking = ss.revokingDeviceIds - cleanId
                    val next = if (outcome.isSuccess) {
                        shouldRefresh = true
                        val updatedPaired = ss.pairedDevices?.let { p ->
                            p.copy(
                                devices = p.devices.filterNot { it.id == cleanId },
                                onlineIds = p.onlineIds - cleanId,
                            )
                        }
                        ss.copy(
                            pairedDevices = updatedPaired,
                            revokingDeviceIds = remainingRevoking,
                            deviceRevokeErrors = ss.deviceRevokeErrors - cleanId,
                        )
                    } else {
                        val formatted = runtime.formatSettingsError(
                            err = err!!,
                            languageTag = current.selectedLanguageTag,
                            isWrite = true,
                        )
                        ss.copy(
                            revokingDeviceIds = remainingRevoking,
                            deviceRevokeErrors = ss.deviceRevokeErrors + (cleanId to formatted),
                        )
                    }
                    current.copy(serverSettings = next)
                }
            }
            if (shouldRefresh) {
                refreshPairedDevices(expectedHubGen = hubGen, preserveRevokeErrors = true)
            }
        }
        synchronized(runtime.hubStorageLock) {
            if (runtime.isCurrentHubGen(hubGen) && revokeEpoch == capturedRevokeEpoch && !runtime.isUnavailableMode(runtime.state.value.workspaceMode)) {
                if (job.isActive) revokingJobsByDevice[cleanId] = job
            } else {
                job.cancel()
            }
        }
    }
}
