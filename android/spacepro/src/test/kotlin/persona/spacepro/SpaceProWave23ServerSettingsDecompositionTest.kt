package persona.spacepro

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.DeviceNotificationPreferences
import persona.core.contracts.api.DeviceSettings
import persona.core.contracts.api.DoneNotification
import persona.core.contracts.api.HubUpdateRecord
import persona.core.contracts.api.HubUpdateStatus
import persona.core.contracts.api.HubUpdates
import persona.core.contracts.api.PairedDevice
import persona.core.contracts.api.PairedDevices
import persona.core.contracts.api.QuietHours
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.spacepro.state.HubUpdateSyncStaleException
import persona.spacepro.state.QuietHoursDraft
import persona.spacepro.state.SpatialNotificationsCoordinator
import persona.spacepro.state.SpatialPairedDevicesCoordinator
import persona.spacepro.state.SpatialServerSettingsCoordinator
import persona.spacepro.state.SpatialServerSettingsRuntime
import persona.spacepro.state.SpatialServerSettingsState
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.WorkspaceMode
import persona.spacepro.state.decodeDeviceNotificationPreferences

/**
 * Direct unit tests for the Wave 23 modular decomposition of [SpatialServerSettingsCoordinator]:
 * transport decoder/runtime helpers, [SpatialPairedDevicesCoordinator], [SpatialNotificationsCoordinator],
 * and atomic facade delegation.
 */
@OptIn(ExperimentalCoroutinesApi::class)
class SpaceProWave23ServerSettingsDecompositionTest {

    @Test
    fun decodeDeviceNotificationPreferencesHandlesValidFallbacksAndProtocolErrors() {
        val valid = buildJsonObject {
            put("input", true)
            put("done", "always")
            put("lock_details", true)
            put("long_turn_seconds", 90)
            put("done_delay_seconds", 15)
            put("live_activity", false)
            put("mute_while_desktop", true)
            put("muted_managers", JsonArray(listOf(JsonPrimitive("mgr-1"), JsonPrimitive(""))))
            put(
                "quiet",
                buildJsonObject {
                    put("enabled", true)
                    put("start", "23:15")
                    put("end", "bad-time")
                    put("tz", "Asia/Tokyo")
                },
            )
        }
        val decoded = decodeDeviceNotificationPreferences(valid)
        assertTrue(decoded.input)
        assertEquals(DoneNotification.Always, decoded.done)
        assertTrue(decoded.lockDetails)
        assertEquals(90, decoded.longTurnSeconds)
        assertEquals(15, decoded.doneDelaySeconds)
        assertFalse(decoded.liveActivity)
        assertEquals(true, decoded.muteWhileDesktop)
        assertEquals(listOf("mgr-1"), decoded.mutedManagers)
        assertEquals(QuietHours(enabled = true, start = "23:15", end = QuietHours.DEFAULT_END, tz = "Asia/Tokyo"), decoded.quiet)

        val nullManagers = buildJsonObject {
            put("input", false)
            put("done", "off")
            put("muted_managers", JsonNull)
        }
        assertEquals(emptyList<String>(), decodeDeviceNotificationPreferences(nullManagers).mutedManagers)

        val missingInput = buildJsonObject { put("done", "all") }
        try {
            decodeDeviceNotificationPreferences(missingInput)
            fail("Expected HubFailure(Protocol) when input field is missing")
        } catch (err: HubFailure) {
            assertEquals(HubError.Protocol, err.kind)
        }

        val unknownDone = buildJsonObject {
            put("input", true)
            put("done", "unknown-mode")
        }
        try {
            decodeDeviceNotificationPreferences(unknownDone)
            fail("Expected HubFailure(Protocol) when done mode is unrecognized")
        } catch (err: HubFailure) {
            assertEquals(HubError.Protocol, err.kind)
        }
    }

    @Test
    fun runtimeFormatsStaleAndUncertainErrorsAndDetectsUnavailableModes() = runTest {
        val lock = Any()
        val state = MutableStateFlow(SpatialUiState())
        val runtime = SpatialServerSettingsRuntime(
            hubStorageLock = lock,
            state = state,
            defaultScope = this,
            currentGenLocked = { 1L },
            isCurrentHubGen = { it == 1L },
            activeLiveConnectionLocked = { null },
            activeTokenLocked = { null },
            activeDeviceIdLocked = { null },
            activeScopeLocked = { this },
        )

        assertTrue(runtime.isUnavailableMode(WorkspaceMode.Unpaired))
        assertTrue(
            runtime.isUnavailableMode(
                WorkspaceMode.Live("https://hub.example", "hub-1", ConnectionState.Revoked),
            ),
        )
        assertFalse(runtime.isUnavailableMode(WorkspaceMode.Demo))
        assertFalse(
            runtime.isUnavailableMode(
                WorkspaceMode.Live("https://hub.example", "hub-1", ConnectionState.Online),
            ),
        )
        assertEquals(
            "server_update_sync_stale",
            runtime.formatSettingsError(HubUpdateSyncStaleException(), languageTag = "en", isWrite = true),
        )
        assertEquals(
            "settings_err_uncertain",
            runtime.formatSettingsError(
                HubFailure(HubError.Server, delivered = "unknown"),
                languageTag = "en",
                isWrite = true,
            ),
        )
    }

    @Test
    fun facadeWiresSharedRuntimeAndAllSubcoordinatorsWithIsolatedRouteImpacts() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val scope = TestScope(dispatcher)
        val lock = Any()
        val state = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example", "hub-1", ConnectionState.Online),
                serverSettings = SpatialServerSettingsState(hubGeneration = 7L),
            ),
        )
        var gen = 7L
        val facade = SpatialServerSettingsCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { gen },
            isCurrentHubGen = { it == gen },
            activeLiveConnectionLocked = { null },
            activeTokenLocked = { "tok" },
            activeDeviceIdLocked = { "dev-current" },
            activeScopeLocked = { scope },
            ioDispatcher = dispatcher,
        )

        val stubUpdates = object : HubUpdates {
            override suspend fun status() = HubUpdateStatus(version = "1.0.0", build = 1L)
            override suspend fun check() = status()
            override suspend fun start(now: Boolean) = status()
            override suspend fun settings(auto: Boolean?, noticeSeen: Boolean?) = status()
            override suspend fun cancel() = status()
            override suspend fun history(): List<HubUpdateRecord> = emptyList()
        }
        val stubDevices = object : DeviceSettings {
            var revokeCount = 0
            override suspend fun devices() = PairedDevices(
                currentId = "dev-current",
                devices = listOf(
                    PairedDevice(id = "dev-current", name = "Space Pro", kind = "headset", role = "full"),
                    PairedDevice(id = "dev-other", name = "MacBook", kind = "desktop", role = "full"),
                ),
            )
            override suspend fun revoke(credentialId: String) { revokeCount++ }
            override suspend fun preferences() = DeviceNotificationPreferences(
                input = true,
                done = DoneNotification.Always,
            )
            override suspend fun savePreferences(preferences: DeviceNotificationPreferences) = preferences
            override suspend fun lowDistraction() = false
            override suspend fun saveLowDistraction(on: Boolean) = on
        }

        facade.hubUpdatesOverride = stubUpdates
        facade.deviceSettingsOverride = stubDevices
        assertSame(stubUpdates, facade.runtime.hubUpdatesOverride)
        assertSame(stubDevices, facade.runtime.deviceSettingsOverride)
        assertNotNull(facade.updates)
        assertNotNull(facade.pairedDevices)
        assertNotNull(facade.notifications)

        // PairedDevices subcoordinator works end-to-end through the facade.
        facade.refreshPairedDevices(expectedHubGen = 7L)
        scope.advanceUntilIdle()
        assertEquals(2, state.value.serverSettings.pairedDevices?.devices?.size)
        facade.requestRevokeDevice("dev-other", expectedHubGen = 7L)
        assertEquals("dev-other", state.value.serverSettings.pendingRevokeDeviceId)
        facade.confirmRevokeDevice("dev-other", expectedHubGen = 7L)
        scope.advanceUntilIdle()
        assertEquals(1, stubDevices.revokeCount)
        assertNull(state.value.serverSettings.pendingRevokeDeviceId)

        // Notifications subcoordinator updates quiet-hours draft cleanly without disturbing updates/devices.
        val draft = QuietHoursDraft(enabled = true, start = "22:30", end = "07:00")
        facade.updateQuietHoursDraft(draft, expectedHubGen = 7L)
        assertEquals(draft, state.value.serverSettings.quietHoursDraft)

        // Route change on idle subcoordinators leaves unrelated subsystem flags intact.
        synchronized(lock) {
            facade.onHubRouteChangedLocked(7L)
        }
        assertFalse(state.value.serverSettings.devicePrefsFetchFailed)
        assertFalse(state.value.serverSettings.lowDistractionFetchFailed)
        assertFalse(state.value.serverSettings.quietHoursSaveFailed)
        assertEquals(draft, state.value.serverSettings.quietHoursDraft)

        // Direct standalone subcoordinator instances respect clearLocked() safely.
        val standaloneDevices = SpatialPairedDevicesCoordinator(facade.runtime)
        val standaloneNotifs = SpatialNotificationsCoordinator(facade.runtime)
        synchronized(lock) {
            standaloneDevices.clearLocked()
            standaloneNotifs.clearLocked()
            assertFalse(standaloneDevices.onHubRouteChangedLocked())
            val impact = standaloneNotifs.onHubRouteChangedLocked(7L)
            assertFalse(impact.affectedDevicePrefs)
            assertFalse(impact.affectedLowDistraction)
            assertFalse(impact.affectedQuietSave)
        }
    }

    private enum class ReentrantTarget { QuietHoursSave, DeviceRefresh, DeviceRevoke }

    @Test
    fun crossSubsystemFencesAdvanceBeforeAnyJobCancellationPreventsReentrantCommits() {
        val initialQuiet = QuietHours(enabled = false, start = "21:00", end = "07:00", tz = "UTC")
        val savedQuiet = QuietHours(enabled = true, start = "22:30", end = "06:30", tz = "UTC")
        val initialPrefs = DeviceNotificationPreferences(
            input = true,
            done = DoneNotification.Long,
            quiet = initialQuiet,
        )
        val updatedPrefs = initialPrefs.copy(quiet = savedQuiet)
        val sampleDevices = PairedDevices(
            currentId = "dev-current",
            devices = listOf(
                PairedDevice(id = "dev-current", name = "Space Pro", kind = "headset", role = "full"),
                PairedDevice(id = "dev-other", name = "MacBook", kind = "desktop", role = "full"),
            ),
        )

        for (isRouteChange in listOf(true, false)) {
            for (target in ReentrantTarget.entries) {
                val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
                try {
                    val lock = Any()
                    val draft = QuietHoursDraft(enabled = true, start = "22:30", end = "06:30")
                    val baseSettings = SpatialServerSettingsState(
                        hubGeneration = 9L,
                        devicePrefs = initialPrefs,
                        quietHoursDraft = if (target == ReentrantTarget.QuietHoursSave) draft else null,
                        pairedDevices = if (target == ReentrantTarget.DeviceRevoke) sampleDevices else null,
                        pendingRevokeDeviceId = if (target == ReentrantTarget.DeviceRevoke) "dev-other" else null,
                    )
                    val state = MutableStateFlow(
                        SpatialUiState(
                            workspaceMode = WorkspaceMode.Live("https://hub.example", "hub-1", ConnectionState.Online),
                            serverSettings = baseSettings,
                        ),
                    )
                    val facade = SpatialServerSettingsCoordinator(
                        hubStorageLock = lock,
                        state = state,
                        defaultScope = scope,
                        currentGenLocked = { 9L },
                        isCurrentHubGen = { it == 9L },
                        activeLiveConnectionLocked = { null },
                        activeTokenLocked = { "tok" },
                        activeDeviceIdLocked = { "dev-current" },
                        activeScopeLocked = { scope },
                        ioDispatcher = Dispatchers.Unconfined,
                    )

                    val updatesGate = CompletableDeferred<HubUpdateStatus>()
                    val targetGate = CompletableDeferred<Unit>()
                    var devicesFetchCount = 0
                    var inlineCallbackTriggered = 0

                    facade.hubUpdatesOverride = object : HubUpdates {
                        override suspend fun status(): HubUpdateStatus = try {
                            updatesGate.await()
                        } finally {
                            // Synchronously complete the sibling operation during updatesJob cancellation,
                            // exercising reentrant lock acquisition before sibling jobs are cancelled.
                            inlineCallbackTriggered += 1
                            targetGate.complete(Unit)
                        }
                        override suspend fun check() = status()
                        override suspend fun start(now: Boolean) = status()
                        override suspend fun settings(auto: Boolean?, noticeSeen: Boolean?) = status()
                        override suspend fun cancel() = status()
                        override suspend fun history(): List<HubUpdateRecord> = emptyList()
                    }
                    facade.deviceSettingsOverride = object : DeviceSettings {
                        override suspend fun devices(): PairedDevices {
                            devicesFetchCount += 1
                            if (target == ReentrantTarget.DeviceRefresh) targetGate.await()
                            return sampleDevices
                        }
                        override suspend fun revoke(credentialId: String) {
                            targetGate.await()
                        }
                        override suspend fun preferences() = initialPrefs
                        override suspend fun savePreferences(preferences: DeviceNotificationPreferences): DeviceNotificationPreferences =
                            updatedPrefs
                        override suspend fun saveQuietHours(quiet: QuietHours): QuietHours {
                            targetGate.await()
                            return savedQuiet
                        }
                        override suspend fun lowDistraction() = false
                        override suspend fun saveLowDistraction(on: Boolean) = on
                    }

                    // Launch in-flight updates refresh + target sibling operation simultaneously.
                    facade.refreshUpdates(expectedHubGen = 9L)
                    when (target) {
                        ReentrantTarget.QuietHoursSave -> facade.saveQuietHours(
                            enabled = true,
                            start = "22:30",
                            end = "06:30",
                            expectedHubGen = 9L,
                        )
                        ReentrantTarget.DeviceRefresh -> facade.refreshPairedDevices(expectedHubGen = 9L)
                        ReentrantTarget.DeviceRevoke -> facade.confirmRevokeDevice("dev-other", expectedHubGen = 9L)
                    }

                    val emissions = mutableListOf<SpatialServerSettingsState>()
                    val collector = scope.launch(Dispatchers.Unconfined) {
                        var first = true
                        state.collect { ui ->
                            if (first) {
                                first = false
                            } else {
                                emissions.add(ui.serverSettings)
                            }
                        }
                    }

                    synchronized(lock) {
                        if (isRouteChange) {
                            facade.onHubRouteChangedLocked(9L)
                        } else {
                            facade.clearLocked()
                        }
                    }
                    collector.cancel()

                    assertEquals("Reentrant cancel hook must fire for route=$isRouteChange target=$target", 1, inlineCallbackTriggered)
                    val expectedEmissions = if (isRouteChange) 1 else 0
                    assertEquals("Emission count mismatch for route=$isRouteChange target=$target", expectedEmissions, emissions.size)

                    val finalSettings = state.value.serverSettings
                    when (target) {
                        ReentrantTarget.QuietHoursSave -> {
                            assertEquals("Stale quiet-hours write must not commit", "21:00", finalSettings.devicePrefs?.quiet?.start)
                            assertEquals("Unsaved draft must be preserved", draft, finalSettings.quietHoursDraft)
                            assertEquals(isRouteChange, finalSettings.quietHoursSaveFailed)
                        }
                        ReentrantTarget.DeviceRefresh -> {
                            assertNull("Stale paired devices refresh must not commit", finalSettings.pairedDevices)
                            assertEquals(if (isRouteChange) "hub_err_transport" else null, finalSettings.devicesError)
                        }
                        ReentrantTarget.DeviceRevoke -> {
                            assertEquals("Interrupted revoke must not remove device", 2, finalSettings.pairedDevices?.devices?.size)
                            assertEquals("Interrupted revoke must not trigger follow-up refresh", 0, devicesFetchCount)
                            assertEquals(if (isRouteChange) "settings_err_uncertain" else null, finalSettings.devicesError)
                            assertEquals(
                                if (isRouteChange) "settings_err_uncertain" else null,
                                finalSettings.deviceRevokeErrors["dev-other"],
                            )
                        }
                    }
                } finally {
                    scope.cancel()
                }
            }
        }
    }
}
